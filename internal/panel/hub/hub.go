// Package hub keeps the panel's registry of live agent connections and routes
// commands to them. A connection is either a WebSocket from a remote agent
// (WSConn) or an in-process command registry (NewLocalConn, used by tests).
package hub

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// ErrOffline is returned by Hub.Call when the server has no live connection;
// a connection that drops mid-call fails with an error errors.Is matches to
// it as well.
var ErrOffline = proto.ErrOffline

// Conn is one live connection to an agent.
type Conn interface {
	// Call runs cmd on the agent. params is marshalled as JSON (nil sends
	// none); the result is unmarshalled into result unless result is nil.
	// When the agent answers with a failure, the error is an *AgentError;
	// when the connection times out or drops, a plain *proto.Error.
	Call(ctx context.Context, cmd string, params any, result any) error
	Close() error
}

// Listener is notified about connection changes and agent events (the
// latter through Hub.OnEvent).
// OnOnline and OnOffline are delivered in the order the hub applied the
// changes, under the hub's lifecycle lock: a listener may call Call, IsOnline
// and OnlineIDs, but must not call Attach or Detach.
type Listener interface {
	OnOnline(serverID int64)
	OnOffline(serverID int64)
	OnEvent(serverID int64, ev proto.Event)
}

// The health reports (proto.EventHealth) of one server pass through a token
// bucket of reportBurst tokens refilled with one every reportRefill (spec
// 5.12); a report finding it empty is dropped and counted. The connection
// is never closed for it. A sound agent reports once per check interval
// (10 s or more); only the backlog it flushes after a reconnect (its ring
// holds 200 reports) comes faster. So each connection also gets a backlog
// allowance: once the bucket is empty, a report marked backlog still
// passes while the allowance lasts. Attach grants it at most once per
// server per backlogGrantEvery, so reconnecting does not mint more.
const (
	reportBurst  = 10
	reportRefill = 2 * time.Second
	// backlogAllowance matches the agent's backlog ring
	// (internal/agent/monitor ringCapacity).
	backlogAllowance  = 200
	backlogGrantEvery = 10 * time.Minute
	// droppedWindow is how far back Dropped counts.
	droppedWindow = time.Hour
	// dropLogEvery is the minimum time between two log lines about one
	// server's dropped reports.
	dropLogEvery = time.Minute
	// eventBurst and eventRefill limit one server's start lock and
	// promote lock events (limitedEvent, SP-3): an honest agent sends one
	// per MySQL start, per lock decision, and at most one a minute while
	// a lock is kept. firstEvery: the first event of each kind
	// (eventKind) in that time passes even over the limit.
	eventBurst  = 10
	eventRefill = 5 * time.Second
	firstEvery  = 10 * time.Minute
)

// Hub maps server IDs to their active connection.
type Hub struct {
	// lifeMu serialises Attach and Detach together with their listener
	// callbacks, so the listener sees lifecycle changes in order.
	lifeMu sync.Mutex

	mu    sync.Mutex // guards conns
	conns map[int64]Conn
	l     Listener

	now func() time.Time
	log *slog.Logger

	rateMu  sync.Mutex // guards buckets
	buckets map[int64]*reportBucket
}

// reportBucket is one server's report rate limit and its dropped reports
// per minute over the last droppedWindow.
type reportBucket struct {
	tokens   float64
	last     time.Time // when tokens was last refilled
	drops    []dropMinute
	loggedAt time.Time // last log line about drops
	// backlogLeft is what remains of the backlog allowance granted at
	// grantedAt.
	backlogLeft int
	grantedAt   time.Time
	// The event limit (allowEvent): its tokens, when they were last
	// refilled, and when each kind of event last passed over the limit.
	evTokens float64
	evLast   time.Time
	firstAt  map[string]time.Time
}

type dropMinute struct {
	minute time.Time
	n      int
}

// Option configures a Hub.
type Option func(*Hub)

// WithNow sets the clock of the report rate limit; the default is
// time.Now.
func WithNow(now func() time.Time) Option { return func(h *Hub) { h.now = now } }

// WithLogger sets where dropped reports are logged; the default discards.
func WithLogger(l *slog.Logger) Option { return func(h *Hub) { h.log = l } }

// New returns an empty hub that reports to l.
func New(l Listener, opts ...Option) *Hub {
	h := &Hub{conns: make(map[int64]Conn), l: l, now: time.Now, log: slog.New(slog.DiscardHandler),
		buckets: make(map[int64]*reportBucket)}
	for _, o := range opts {
		o(h)
	}
	return h
}

// Attach makes c the active connection for serverID. An existing connection
// is replaced without an OnOffline and closed in the background, so a slow
// close handshake does not delay c; OnOnline is reported for c. It reports
// whether an existing connection was replaced.
func (h *Hub) Attach(serverID int64, c Conn) (replaced bool) {
	h.lifeMu.Lock()
	defer h.lifeMu.Unlock()

	h.mu.Lock()
	old := h.conns[serverID]
	h.conns[serverID] = c
	h.mu.Unlock()

	replaced = old != nil && old != c
	if replaced {
		go old.Close()
	}
	h.grantBacklog(serverID)
	h.l.OnOnline(serverID)
	return replaced
}

// grantBacklog gives serverID's new connection the backlog allowance,
// unless one was granted within backlogGrantEvery.
func (h *Hub) grantBacklog(serverID int64) {
	now := h.now()
	h.rateMu.Lock()
	defer h.rateMu.Unlock()
	b := h.bucket(serverID, now)
	if b.grantedAt.IsZero() || now.Sub(b.grantedAt) >= backlogGrantEvery {
		b.backlogLeft, b.grantedAt = backlogAllowance, now
	}
}

// bucket returns serverID's bucket, a full new one when it has none. The
// caller holds rateMu.
func (h *Hub) bucket(serverID int64, now time.Time) *reportBucket {
	b, ok := h.buckets[serverID]
	if !ok {
		b = &reportBucket{tokens: reportBurst, last: now, evTokens: eventBurst, evLast: now}
		h.buckets[serverID] = b
	}
	return b
}

// Disconnect removes the active connection of serverID, if any, closes it in
// the background and reports OnOffline. It is used when the server is deleted.
func (h *Hub) Disconnect(serverID int64) {
	h.lifeMu.Lock()
	defer h.lifeMu.Unlock()

	h.mu.Lock()
	c, ok := h.conns[serverID]
	delete(h.conns, serverID)
	h.mu.Unlock()
	// Also for a server deleted while offline.
	h.rateMu.Lock()
	delete(h.buckets, serverID)
	h.rateMu.Unlock()
	if !ok {
		return
	}
	go c.Close()
	h.l.OnOffline(serverID)
}

// Detach removes c if it is still the active connection for serverID and
// reports OnOffline. Detaching a connection that was already replaced is a
// no-op.
func (h *Hub) Detach(serverID int64, c Conn) {
	h.lifeMu.Lock()
	defer h.lifeMu.Unlock()

	h.mu.Lock()
	cur, ok := h.conns[serverID]
	if !ok || cur != c {
		h.mu.Unlock()
		return
	}
	delete(h.conns, serverID)
	h.mu.Unlock()

	h.l.OnOffline(serverID)
}

// Call runs cmd on the agent of serverID, or returns ErrOffline when it has
// no live connection. A failure the agent reported is an *AgentError
// naming serverID.
func (h *Hub) Call(ctx context.Context, serverID int64, cmd string, params any, result any) error {
	h.mu.Lock()
	c, ok := h.conns[serverID]
	h.mu.Unlock()
	if !ok {
		return notSentError{offlineError()}
	}
	err := c.Call(ctx, cmd, params, result)
	if ae, ok := errors.AsType[*AgentError](err); ok {
		ae.Server = serverID
	}
	return err
}

// OnEvent is the single entry for events sent by agents, remote or embedded:
// it passes ev to the listener, except a health report or its stand-in
// (proto.EventReportTooLarge) over the server's rate limit, or a start
// lock or promote lock event over its own (allowEvent), which is dropped
// and counted (Dropped). A health report over proto.MaxHealthPayload is
// dropped and counted unread, and the listener gets a stand-in for it in
// its place, as from an agent that does not send one, while the rate
// limit has a token for it. It runs on the sending connection's
// goroutine, so the listener's OnEvent must not block.
func (h *Hub) OnEvent(serverID int64, ev proto.Event) {
	switch ev.Type {
	case proto.EventHealth:
		if len(ev.Payload) > proto.MaxHealthPayload {
			h.drop(serverID, "payload over 64 KiB")
			// The report is counted once: a stand-in without a token
			// goes without another count.
			stand, ok := reportTooLarge(len(ev.Payload))
			if !ok || !h.admitReport(serverID, stand.Payload) {
				return
			}
			ev = stand
		} else if !h.allowReport(serverID, ev.Payload) {
			return
		}
	case proto.EventReportTooLarge:
		if !h.allowReport(serverID, ev.Payload) {
			return
		}
	}
	if limitedEvent(ev.Type) && !h.allowEvent(serverID, ev) {
		return
	}
	h.l.OnEvent(serverID, ev)
}

// limitedEvent: the events that open and close alerts at the agent's word
// (spec 5.2, 5.4), which a faulty or compromised agent could send in a
// loop (SP-3).
func limitedEvent(typ string) bool {
	switch typ {
	case proto.EventQuarantineStart, proto.EventQuarantineStartFailed, proto.EventLockExpired, proto.EventQuarantined:
		return true
	}
	return false
}

// eventKind is what makes two limited events the same kind: the type, and
// the result (start) or action (lock). A payload that cannot be read is a
// kind of its own.
func eventKind(ev proto.Event) string {
	var p struct {
		Result   string `json:"result"`
		Bypassed bool   `json:"bypassed"`
		Action   string `json:"action"`
	}
	if len(ev.Payload) > maxEventKindPayload || json.Unmarshal(ev.Payload, &p) != nil {
		return ev.Type + " ?"
	}
	// Only known words make kinds: an agent cannot mint new ones.
	known := func(v string, words ...string) string {
		if slices.Contains(words, v) {
			return v
		}
		return "?"
	}
	return fmt.Sprintf("%s %s %v %s", ev.Type, known(p.Result, proto.QuarantineStartOK, proto.QuarantineStartLate,
		proto.QuarantineStartBypassed), p.Bypassed, known(p.Action, "kept", "unlocked"))
}

// maxEventKindPayload: a larger payload is not decoded for its kind (the
// monitor ignores those anyway).
const maxEventKindPayload = 4 << 10

// allowEvent takes a token from serverID's event bucket; without one the
// event still passes when no event of its kind passed over the limit in
// the last firstEvery, so a flood of one kind never hides the first
// report of another (a Critical alert's first event is never dropped for
// another's flood). Otherwise it is dropped and counted.
func (h *Hub) allowEvent(serverID int64, ev proto.Event) bool {
	kind := eventKind(ev) // outside rateMu
	now := h.now()
	h.rateMu.Lock()
	b := h.bucket(serverID, now)
	if elapsed := now.Sub(b.evLast); elapsed > 0 {
		b.evTokens = min(eventBurst, b.evTokens+float64(elapsed)/float64(eventRefill))
		b.evLast = now
	}
	if b.evTokens >= 1 {
		b.evTokens--
		h.rateMu.Unlock()
		return true
	}
	if at, ok := b.firstAt[kind]; !ok || now.Sub(at) >= firstEvery {
		if b.firstAt == nil {
			b.firstAt = map[string]time.Time{}
		}
		maps.DeleteFunc(b.firstAt, func(_ string, at time.Time) bool { return now.Sub(at) >= firstEvery })
		b.firstAt[kind] = now
		h.rateMu.Unlock()
		return true
	}
	h.rateMu.Unlock()
	h.drop(serverID, "agent event over the rate limit")
	return false
}

// allowReport drops a payload over proto.MaxHealthPayload unread;
// otherwise it admits it by admitReport. A dropped report is counted
// and logged, at most once per dropLogEvery. The payload is decoded
// outside rateMu, so one server's flood holds no other server's
// admission behind a JSON scan. Only monitor.snapshot reports and their
// stand-ins (monitor.reportTooLarge) come here:
// the agent's lag sample (proto.EventSample, one per check) passes to the
// listener as is, and the panel's monitor limits it instead (one per 5 s
// per server, its drops counted with these in View.ReportsDropped).
func (h *Hub) allowReport(serverID int64, payload json.RawMessage) bool {
	if len(payload) > proto.MaxHealthPayload {
		h.drop(serverID, "payload over 64 KiB")
		return false
	}
	if h.admitReport(serverID, payload) {
		return true
	}
	h.drop(serverID, "over the rate limit")
	return false
}

// reportTooLarge is the stand-in the hub hands on for a health report of
// size bytes that it dropped unread.
func reportTooLarge(size int) (proto.Event, bool) {
	b, err := json.Marshal(proto.ReportTooLargeEvent{Bytes: int64(size)})
	if err != nil {
		return proto.Event{}, false
	}
	return proto.Event{Type: proto.EventReportTooLarge, Payload: b}, true
}

// admitReport takes a token from serverID's bucket for a report or its
// stand-in and, without one, lets a backlog payload take from the backlog
// allowance. It counts nothing.
func (h *Hub) admitReport(serverID int64, payload json.RawMessage) bool {
	h.rateMu.Lock()
	b := h.bucket(serverID, h.now())
	if h.takeToken(b) {
		h.rateMu.Unlock()
		return true
	}
	mayBacklog := b.backlogLeft > 0
	h.rateMu.Unlock()
	if mayBacklog && backlogOf(payload) {
		h.rateMu.Lock()
		b := h.bucket(serverID, h.now())
		// A token may have come back while the payload was read.
		if h.takeToken(b) {
			h.rateMu.Unlock()
			return true
		}
		if b.backlogLeft > 0 {
			b.backlogLeft--
			h.rateMu.Unlock()
			return true
		}
		h.rateMu.Unlock()
	}
	return false
}

// takeToken refills b and takes one token from it if it has one. The
// caller holds rateMu.
func (h *Hub) takeToken(b *reportBucket) bool {
	now := h.now()
	if elapsed := now.Sub(b.last); elapsed > 0 {
		b.tokens = min(reportBurst, b.tokens+float64(elapsed)/float64(reportRefill))
		b.last = now
	}
	if b.tokens >= 1 {
		b.tokens--
		return true
	}
	return false
}

// drop counts one dropped report of serverID and logs it with reason, at
// most once per dropLogEvery.
func (h *Hub) drop(serverID int64, reason string) {
	now := h.now()
	h.rateMu.Lock()
	b := h.bucket(serverID, now)
	minute := now.Truncate(time.Minute)
	if n := len(b.drops); n > 0 && b.drops[n-1].minute.Equal(minute) {
		b.drops[n-1].n++
	} else {
		b.drops = append(b.drops, dropMinute{minute: minute, n: 1})
	}
	b.prune(now)
	logIt := now.Sub(b.loggedAt) >= dropLogEvery
	dropped := 0
	if logIt {
		b.loggedAt = now
		dropped = b.count(now)
	}
	h.rateMu.Unlock()
	if logIt {
		h.log.Warn("agent health reports dropped", "server_id", serverID, "reason", reason,
			"dropped_last_hour", dropped)
	}
}

// backlogOf is isBacklog; a test swaps it to see rateMu is not held.
var backlogOf = isBacklog

// isBacklog reports whether a health report payload is marked as backlog
// (proto.HealthEvent.Backlog); read only once the bucket is empty.
func isBacklog(payload json.RawMessage) bool {
	var he struct {
		Backlog bool `json:"backlog"`
	}
	return json.Unmarshal(payload, &he) == nil && he.Backlog
}

// prune forgets the minutes outside droppedWindow.
func (b *reportBucket) prune(now time.Time) {
	i := 0
	for i < len(b.drops) && !b.drops[i].minute.After(now.Add(-droppedWindow)) {
		i++
	}
	b.drops = b.drops[i:]
}

func (b *reportBucket) count(now time.Time) int {
	n := 0
	for _, d := range b.drops {
		if d.minute.After(now.Add(-droppedWindow)) {
			n += d.n
		}
	}
	return n
}

// Dropped is how many health reports of serverID were dropped over the
// rate limit in the last hour.
func (h *Hub) Dropped(serverID int64) int {
	now := h.now()
	h.rateMu.Lock()
	defer h.rateMu.Unlock()
	b, ok := h.buckets[serverID]
	if !ok {
		return 0
	}
	return b.count(now)
}

// IsOnline reports whether serverID has a live connection.
func (h *Hub) IsOnline(serverID int64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.conns[serverID]
	return ok
}

// OnlineIDs returns the IDs of connected servers in ascending order.
func (h *Hub) OnlineIDs() []int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Sorted(maps.Keys(h.conns))
}

// newRequest builds a request with a fresh random ID and the marshalled params.
func newRequest(cmd string, params any) (proto.Request, error) {
	var id [16]byte
	rand.Read(id[:])
	req := proto.Request{ID: hex.EncodeToString(id[:]), Cmd: cmd}
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return proto.Request{}, fmt.Errorf("hub: marshal params for %s: %w", cmd, err)
		}
		req.Params = b
	}
	return req, nil
}

// readResponse turns an agent response into Call's result: an *AgentError
// when the agent reported failure (whatever its code), otherwise Result
// unmarshalled into result. Only an answer the agent sent comes here: the
// hub's own failures never pass through it.
func readResponse(resp proto.Response, result any) error {
	if !resp.OK {
		if resp.Error == nil {
			return &AgentError{Err: &proto.Error{Code: proto.CodeInternal, Message: "agent menolak perintah tanpa keterangan"}}
		}
		return &AgentError{Err: resp.Error}
	}
	if result == nil || len(resp.Result) == 0 {
		return nil
	}
	if err := json.Unmarshal(resp.Result, result); err != nil {
		return fmt.Errorf("hub: decode result: %w", err)
	}
	return nil
}

func timeoutError() *proto.Error {
	return &proto.Error{Code: proto.CodeTimeout, Message: "batas waktu perintah habis"}
}

// notSentError is the hub's offline failure of a call that never left the
// panel (no live connection, or one closed before the request was
// written): the agent did not see the command. It unwraps to the
// *proto.Error, so errors.Is(err, ErrOffline) still holds.
type notSentError struct{ err *proto.Error }

func (e notSentError) Error() string { return e.err.Error() }
func (e notSentError) Unwrap() error { return e.err }

// NotSent reports whether err is the failure of a call that never reached
// the agent. A call that fails otherwise (a timeout, a write that failed,
// a link that dropped while it waited) may have reached it.
func NotSent(err error) bool {
	_, ok := errors.AsType[notSentError](err)
	return ok
}

// offlineError is a copy of proto.ErrOffline, so a caller that edits the
// error it got cannot change the shared value.
func offlineError() *proto.Error {
	e := *proto.ErrOffline
	return &e
}

// AgentError is a failure an agent reported in its answer, whatever code
// it chose (spec 5.6): its origin is this type, never its code. Server is
// the agent's server (Hub.Call fills it in). The hub's own failures (a
// timeout, no connection, a link that dropped during the call) are plain
// *proto.Error values, never wrapped in it. Unwrap gives the agent's
// *proto.Error, so errors.Is and errors.As on codes keep working.
type AgentError struct {
	Server int64
	Err    *proto.Error
}

// Error is the agent's message as it sent it.
func (e *AgentError) Error() string { return e.Err.Message }

// Unwrap is the agent's *proto.Error.
func (e *AgentError) Unwrap() error { return e.Err }

// SentByAgent reports whether err's chain holds an *AgentError: the agent
// answered with it, whatever its code (a code such as offline does not
// make it the hub's own failure).
func SentByAgent(err error) bool {
	_, ok := errors.AsType[*AgentError](err)
	return ok
}
