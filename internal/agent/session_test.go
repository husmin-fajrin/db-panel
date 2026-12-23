package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/config"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// sizedRequest encodes a request envelope of exactly size bytes (its
// params are a JSON string padded to fit).
func sizedRequest(t *testing.T, id string, size int) []byte {
	t.Helper()
	enc := func(pad int) []byte {
		req := proto.Request{ID: id, Cmd: "echo", Params: json.RawMessage(`"` + strings.Repeat("x", pad) + `"`)}
		b, err := proto.Encode(proto.Envelope{Kind: proto.KindRequest, Request: &req})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	b := enc(size - len(enc(0)))
	if len(b) != size {
		t.Fatalf("request is %d bytes, want %d", len(b), size)
	}
	return b
}

// TestAgentReadLimitOneMiB (SEC-34): the agent answers a request of 1 MiB
// from the panel and drops the session on one byte more.
func TestAgentReadLimitOneMiB(t *testing.T) {
	if readLimit != 1<<20 {
		t.Fatalf("readLimit = %d, want 1 MiB", readLimit)
	}
	answered := make(chan string, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("accept: %v", err)
			return
		}
		defer ws.CloseNow()
		ws.SetReadLimit(4 << 20)
		ctx := r.Context()
		// waitAnswer reads until a response arrives (the hello event first).
		waitAnswer := func() bool {
			for {
				_, data, err := ws.Read(ctx)
				if err != nil {
					return false
				}
				if env, err := proto.Decode(data); err == nil && env.Kind == proto.KindResponse {
					answered <- env.Response.ID
					return true
				}
			}
		}
		if ws.Write(ctx, websocket.MessageText, sizedRequest(t, "fits", 1<<20)) != nil || !waitAnswer() {
			return
		}
		if ws.Write(ctx, websocket.MessageText, sizedRequest(t, "over", 1<<20+1)) != nil {
			return
		}
		waitAnswer()
	}))
	defer srv.Close()

	reg := commands.NewRegistry()
	reg.Register("echo", func(context.Context, json.RawMessage) (any, error) { return "ok", nil })
	a := New(config.Config{}, reg, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- a.serve(ctx, ws) }()

	select {
	case err := <-ended:
		if ctx.Err() != nil {
			t.Fatal("session did not end on the message over 1 MiB")
		}
		if err == nil {
			t.Fatal("serve returned nil after a message over 1 MiB")
		}
	case <-ctx.Done():
		t.Fatal("session kept after a message over 1 MiB")
	}
	var ids []string
	for len(answered) > 0 {
		ids = append(ids, <-answered)
	}
	if strings.Join(ids, ",") != "fits" {
		t.Fatalf("answered %v, want only the 1 MiB request", ids)
	}
}

// fakePanel accepts agent sessions; each one is handed to the test as a
// panelConn and kept open until the test closes it.
type fakePanel struct {
	srv   *httptest.Server
	conns chan *panelConn
}

type panelConn struct {
	t     *testing.T
	ws    *websocket.Conn
	ended chan struct{}
}

func newFakePanel(t *testing.T) *fakePanel {
	p := &fakePanel{conns: make(chan *panelConn, 4)}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("accept: %v", err)
			return
		}
		c := &panelConn{t: t, ws: ws, ended: make(chan struct{})}
		p.conns <- c
		<-c.ended
		ws.CloseNow()
	}))
	t.Cleanup(p.srv.Close)
	return p
}

// connect starts one agent session to the panel; the returned channel
// gets serve's error when the session ends.
func (p *fakePanel) connect(t *testing.T, ctx context.Context, a *Agent) (*panelConn, <-chan error) {
	t.Helper()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(p.srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- a.serve(ctx, ws) }()
	select {
	case c := <-p.conns:
		return c, ended
	case <-ctx.Done():
		t.Fatal("no session")
	}
	return nil, nil
}

// send writes one request.
func (c *panelConn) send(id, cmd string, params any) {
	c.t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		c.t.Fatal(err)
	}
	b, err := proto.Encode(proto.Envelope{Kind: proto.KindRequest, Request: &proto.Request{ID: id, Cmd: cmd, Params: raw}})
	if err != nil {
		c.t.Fatal(err)
	}
	if err := c.ws.Write(context.Background(), websocket.MessageText, b); err != nil {
		c.t.Fatal(err)
	}
}

// answer reads until the response to id arrives.
func (c *panelConn) answer(id string) proto.Response {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for {
		_, data, err := c.ws.Read(ctx)
		if err != nil {
			c.t.Fatalf("waiting for %s: %v", id, err)
		}
		if env, err := proto.Decode(data); err == nil && env.Kind == proto.KindResponse && env.Response.ID == id {
			return *env.Response
		}
	}
}

// promoteRequest is mysql.status's promote_request asked as id.
func (c *panelConn) promoteRequest(id string) bool {
	c.t.Helper()
	c.send(id, "mysql.status", nil)
	resp := c.answer(id)
	var st proto.MySQLStatus
	if !resp.OK || json.Unmarshal(resp.Result, &st) != nil || st.PromoteRequest == nil {
		c.t.Fatalf("mysql.status = %+v %s; want a promote_request", resp.Error, resp.Result)
	}
	return *st.PromoteRequest
}

// promoteSessionAgent is an agent whose MySQL driver is pinned replica of
// another source than the requests name (so a promote that gets past the
// gate is refused), with a gate that holds mysql.promote until release
// is closed.
func promoteSessionAgent(t *testing.T) (a *Agent, held <-chan struct{}, release chan struct{}) {
	t.Helper()
	inst := testmysql.Start(t, testmysql.Options{})
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, mysql.RoleFile), []byte("replica\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, mysql.SourceFile), []byte("127.0.0.1:3398\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	reg := commands.NewRegistry()
	runner := jobs.NewRunner(nil, slog.New(slog.DiscardHandler))
	runner.Register(reg)
	(&mysql.Driver{Host: inst.Host(), PinDir: dir, Jobs: runner}).Register(reg)
	h, release := make(chan struct{}, 4), make(chan struct{})
	reg.SetGate(func(_ context.Context, cmd string) error {
		if cmd == "mysql.promote" {
			h <- struct{}{}
			<-release
		}
		return nil
	})
	return New(config.Config{}, reg, slog.New(slog.DiscardHandler)), h, release
}

var promoteSessionParams = proto.PromoteParams{Mode: proto.PromoteEmergency,
	OldSource:    proto.PeerCred{Host: "127.0.0.1", Port: 3399, User: "dbpanel_repl", Password: "Repl-pw-1"},
	ReplPassword: "Baru-repl-pw-1"}

// TestPromoteRequestMarkedInReadLoop: a mysql.promote read by the session
// is reported by mysql.status asked right after it on the same session,
// while its handler has not even started; once it is answered it is not.
func TestPromoteRequestMarkedInReadLoop(t *testing.T) {
	a, held, release := promoteSessionAgent(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c, _ := newFakePanel(t).connect(t, ctx, a)
	defer close(c.ended)

	if c.promoteRequest("s0") {
		t.Fatal("promote_request true before any promote")
	}
	c.send("p1", "mysql.promote", promoteSessionParams)
	if !c.promoteRequest("s1") {
		t.Error("promote_request false right after the promote was sent")
	}
	<-held
	if !c.promoteRequest("s2") {
		t.Error("promote_request false while the promote is held before its handler")
	}
	close(release)
	if resp := c.answer("p1"); resp.OK {
		t.Fatal("promote from another source = ok")
	}
	if c.promoteRequest("s3") {
		t.Error("promote_request true after the promote was refused")
	}
}

// TestPromoteRequestMarkSurvivesReconnect: a mysql.promote read on a
// session that then closed, its handler still held, is reported by
// mysql.status on the next session.
func TestPromoteRequestMarkSurvivesReconnect(t *testing.T) {
	a, held, release := promoteSessionAgent(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	p := newFakePanel(t)

	first, ended := p.connect(t, ctx, a)
	first.send("p1", "mysql.promote", promoteSessionParams)
	<-held
	close(first.ended) // the panel drops the first session
	select {
	case <-ended:
	case <-ctx.Done():
		t.Fatal("first session did not end")
	}

	second, _ := p.connect(t, ctx, a)
	defer close(second.ended)
	if !second.promoteRequest("s1") {
		t.Error("promote_request false on the next session while the promote read on the first is held")
	}
	close(release)
	deadline := time.Now().Add(time.Minute)
	for second.promoteRequest("s2") {
		if time.Now().After(deadline) {
			t.Fatal("promote_request still true after the held promote was released")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// slotRig is an agent whose "hold" command runs until the test lets it
// return (ignoring ctx, as a stuck command would), whose "echo" answers at
// once and whose "boom" panics. NoteRead and NoteAnswered of "hold" are
// counted.
type slotRig struct {
	a        *Agent
	started  chan struct{} // one per hold handler that started
	release  chan struct{} // each receive lets one hold handler return
	done     chan struct{} // closed on cleanup: every hold handler returns
	reads    atomic.Int64
	answered atomic.Int64
	// fastDone counts the "fast" handlers that returned; "fast" answers
	// at once like "echo".
	fastDone atomic.Int64
}

func newSlotRig(t *testing.T) *slotRig {
	t.Helper()
	r := &slotRig{started: make(chan struct{}, 4*maxRequests), release: make(chan struct{}), done: make(chan struct{})}
	reg := commands.NewRegistry()
	reg.Register("hold", func(context.Context, json.RawMessage) (any, error) {
		r.started <- struct{}{}
		select {
		case <-r.release:
		case <-r.done:
		}
		return "held", nil
	})
	reg.Register("echo", func(context.Context, json.RawMessage) (any, error) { return "ok", nil })
	reg.Register("boom", func(context.Context, json.RawMessage) (any, error) { panic("boom") })
	reg.Register("fast", func(context.Context, json.RawMessage) (any, error) { return "ok", nil })
	reg.Track("hold", func() { r.reads.Add(1) }, func(bool) { r.answered.Add(1) })
	reg.Track("fast", func() {}, func(bool) { r.fastDone.Add(1) })
	r.a = New(config.Config{}, reg, slog.New(slog.DiscardHandler))
	t.Cleanup(func() { close(r.done) })
	return r
}

// waitStarted waits until n more hold handlers have started.
func (r *slotRig) waitStarted(t *testing.T, n int) {
	t.Helper()
	timeout := time.After(30 * time.Second)
	for i := range n {
		select {
		case <-r.started:
		case <-timeout:
			t.Fatalf("%d of %d hold handlers started", i, n)
		}
	}
}

// noneStarted fails if a hold handler starts within a short while.
func (r *slotRig) noneStarted(t *testing.T) {
	t.Helper()
	select {
	case <-r.started:
		t.Fatal("a hold handler started beyond the slots")
	case <-time.After(100 * time.Millisecond):
	}
}

// let lets n held handlers return.
func (r *slotRig) let(n int) {
	for range n {
		r.release <- struct{}{}
	}
}

// sendN sends n requests for cmd, with ids prefix0, prefix1, ...
func (c *panelConn) sendN(prefix, cmd string, n int) {
	c.t.Helper()
	for i := range n {
		c.send(fmt.Sprintf("%s%d", prefix, i), cmd, nil)
	}
}

// responses reads until n responses have arrived and returns them by id;
// events in between are skipped.
func (c *panelConn) responses(n int) map[string]proto.Response {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	got := make(map[string]proto.Response, n)
	for len(got) < n {
		_, data, err := c.ws.Read(ctx)
		if err != nil {
			c.t.Fatalf("after %d of %d responses: %v", len(got), n, err)
		}
		if env, err := proto.Decode(data); err == nil && env.Kind == proto.KindResponse {
			got[env.Response.ID] = *env.Response
		}
	}
	return got
}

// a2 is text A2 of the spec (5.11), copied here so that a change to
// textBusy fails the test.
const a2 = "agent sedang sibuk (terlalu banyak perintah berjalan); coba lagi sebentar"

// isBusy reports whether resp is the busy answer.
func isBusy(resp proto.Response) bool {
	return !resp.OK && resp.Error != nil && resp.Error.Code == proto.CodeInternal && resp.Error.Message == a2
}

// fillSlots sends maxRequests hold requests on c and waits until all run.
func (r *slotRig) fillSlots(t *testing.T, c *panelConn, prefix string) {
	t.Helper()
	c.sendN(prefix, "hold", maxRequests)
	r.waitStarted(t, maxRequests)
}

// TestRequestSlotsLimit: of 74 requests whose handlers wait, exactly 64 run
// and the other 10 are answered at once with A2 as an internal error,
// without being noted as read.
func TestRequestSlotsLimit(t *testing.T) {
	if maxRequests != 64 {
		t.Fatalf("maxRequests = %d, want 64", maxRequests)
	}
	r := newSlotRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c, _ := newFakePanel(t).connect(t, ctx, r.a)
	defer close(c.ended)

	c.sendN("h", "hold", maxRequests+10)
	r.waitStarted(t, maxRequests)
	busy := c.responses(10) // nothing else can answer while all hold
	for i := maxRequests; i < maxRequests+10; i++ {
		id := fmt.Sprintf("h%d", i)
		resp, ok := busy[id]
		if !ok {
			t.Fatalf("no answer to %s; got %v", id, busy)
		}
		if !isBusy(resp) {
			t.Fatalf("answer to %s = %+v %+v, want %s %q", id, resp, resp.Error, proto.CodeInternal, a2)
		}
	}
	r.noneStarted(t)
	if n := r.reads.Load(); n != maxRequests {
		t.Fatalf("NoteRead called %d times, want %d (not for the busy ones)", n, maxRequests)
	}
	if n := r.answered.Load(); n != 0 {
		t.Fatalf("NoteAnswered called %d times while all hold", n)
	}

	r.let(maxRequests)
	for id, resp := range c.responses(maxRequests) {
		if !resp.OK {
			t.Fatalf("held %s answered %+v", id, resp.Error)
		}
	}
	if n := r.answered.Load(); n != maxRequests {
		t.Fatalf("NoteAnswered called %d times, want %d", n, maxRequests)
	}
}

// TestRequestSlotsFreedAfterHandler: once the 64 handlers have returned,
// 64 new requests run.
func TestRequestSlotsFreedAfterHandler(t *testing.T) {
	r := newSlotRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c, _ := newFakePanel(t).connect(t, ctx, r.a)
	defer close(c.ended)

	r.fillSlots(t, c, "a")
	c.send("full", "echo", nil)
	if resp := c.responses(1)["full"]; !isBusy(resp) {
		t.Fatalf("request with every slot taken = %+v %+v, want busy", resp, resp.Error)
	}
	r.let(maxRequests)
	c.responses(maxRequests)
	r.waitFree(t)

	r.fillSlots(t, c, "b")
	c.send("full2", "echo", nil)
	if resp := c.responses(1)["full2"]; !isBusy(resp) {
		t.Fatalf("request with every slot taken again = %+v %+v, want busy", resp, resp.Error)
	}
	r.let(maxRequests)
	c.responses(maxRequests)
}

// TestRequestSlotsFreedAfterPanic: a handler that panics gives its slot
// back.
func TestRequestSlotsFreedAfterPanic(t *testing.T) {
	r := newSlotRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c, _ := newFakePanel(t).connect(t, ctx, r.a)
	defer close(c.ended)

	c.sendN("p", "boom", maxRequests)
	for id, resp := range c.responses(maxRequests) {
		if resp.OK || resp.Error.Code != proto.CodeInternal || isBusy(resp) {
			t.Fatalf("panicking %s answered %+v %+v", id, resp, resp.Error)
		}
	}
	r.waitFree(t)
	r.fillSlots(t, c, "h")
	r.let(maxRequests)
	c.responses(maxRequests)
}

// TestRequestSlotsFreedAfterReconnect: the handlers of a session that
// ended keep their slots: the next session is answered busy until they
// return, and then its requests run.
func TestRequestSlotsFreedAfterReconnect(t *testing.T) {
	r := newSlotRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	p := newFakePanel(t)

	first, ended := p.connect(t, ctx, r.a)
	r.fillSlots(t, first, "a")
	close(first.ended) // the panel drops the first session
	select {
	case <-ended:
	case <-ctx.Done():
		t.Fatal("first session did not end")
	}

	second, _ := p.connect(t, ctx, r.a)
	defer close(second.ended)
	second.send("e0", "echo", nil)
	if resp := second.responses(1)["e0"]; !isBusy(resp) {
		t.Fatalf("request while the old session's handlers hold every slot = %+v %+v, want busy", resp, resp.Error)
	}
	r.noneStarted(t)

	r.let(maxRequests) // their answers have no session to go to
	for i := 1; ; i++ {
		id := fmt.Sprintf("e%d", i)
		second.send(id, "echo", nil)
		resp := second.responses(1)[id]
		if resp.OK {
			break
		}
		if !isBusy(resp) {
			t.Fatalf("echo answered %+v", resp.Error)
		}
		if ctx.Err() != nil {
			t.Fatal("slots of the old session's handlers never came back")
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.fillSlots(t, second, "b") // all 64 came back
	r.let(maxRequests)
	second.responses(maxRequests)
}

// TestBusyAnswerIsDefiniteRefusalForOldPanel: the busy answer decodes as
// an error with code "internal", which every panel (0.2.0 included) takes
// as a definite refusal: it is neither "timeout" nor "offline".
func TestBusyAnswerIsDefiniteRefusalForOldPanel(t *testing.T) {
	if textBusy != a2 {
		t.Fatalf("textBusy = %q, want A2 %q", textBusy, a2)
	}
	req := proto.Request{ID: "r-7", Cmd: "mysql.promote", Params: json.RawMessage(`{"mode":"emergency"}`)}
	resp := busyResponse(req)
	b, err := proto.Encode(proto.Envelope{Kind: proto.KindResponse, Response: &resp})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "emergency") {
		t.Fatalf("busy answer carries the params: %s", b)
	}
	env, err := proto.Decode(b)
	if err != nil {
		t.Fatal(err)
	}
	got := env.Response
	if env.Kind != proto.KindResponse || got == nil || got.ID != "r-7" || got.OK || got.Error == nil {
		t.Fatalf("busy answer decodes as %+v", env)
	}
	if got.Error.Code != "internal" || got.Error.Code == proto.CodeTimeout || got.Error.Code == proto.CodeOffline {
		t.Fatalf("busy answer code = %q, want \"internal\"", got.Error.Code)
	}
	if got.Error.Message != a2 || len(got.Result) != 0 {
		t.Fatalf("busy answer = %q %s, want A2 and no result", got.Error.Message, got.Result)
	}
}

// TestEmitDoesNotTakeSlots: with every slot taken, events sent through
// Emit (a health report and a guard's notice) still reach the panel. It
// calls Emit only; the guard loop itself is not run.
func TestEmitDoesNotTakeSlots(t *testing.T) {
	r := newSlotRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c, _ := newFakePanel(t).connect(t, ctx, r.a)
	defer close(c.ended)
	r.fillSlots(t, c, "h")

	health, _ := json.Marshal(proto.HealthEvent{Seq: 1})
	for _, ev := range []proto.Event{{Type: proto.EventHealth, Payload: health}, {Type: proto.EventLockExpired}} {
		done := make(chan error, 1)
		go func() { done <- r.a.Emit(ev) }()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("Emit %s with every slot taken: %v", ev.Type, err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("Emit %s waited for a slot", ev.Type)
		}
		rctx, rcancel := context.WithTimeout(ctx, 10*time.Second)
		for {
			_, data, err := c.ws.Read(rctx)
			if err != nil {
				t.Fatalf("event %s not received: %v", ev.Type, err)
			}
			if env, err := proto.Decode(data); err == nil && env.Kind == proto.KindEvent && env.Event.Type == ev.Type {
				break
			}
		}
		rcancel()
	}
	r.let(maxRequests)
	c.responses(maxRequests)
}

// waitFree waits until every slot is free: a slot is given back just after
// its answer is written, which can be a moment after the panel has read it.
func (r *slotRig) waitFree(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for len(r.a.slots) != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("%d slots still taken", len(r.a.slots))
		}
		time.Sleep(time.Millisecond)
	}
}

// holdWrites takes the current session's writer lock, so that no answer
// can be written until the returned func is called.
func (r *slotRig) holdWrites(t *testing.T) (release func()) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		r.a.mu.Lock()
		s := r.a.cur
		r.a.mu.Unlock()
		if s != nil {
			s.writeMu.Lock()
			return s.writeMu.Unlock
		}
		if time.Now().After(deadline) {
			t.Fatal("no current session")
		}
		time.Sleep(time.Millisecond)
	}
}

// waitFastDone waits until n "fast" handlers have returned in all.
func (r *slotRig) waitFastDone(t *testing.T, n int64) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for r.fastDone.Load() < n {
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d fast handlers returned", r.fastDone.Load(), n)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestRequestSlotsHeldUntilAnswerWritten: a request whose handler has
// returned but whose answer is not written yet keeps its slot, so answers
// waiting to be written are bounded by the slots too: with 64 of them the
// next request is answered busy, and the slots come back once the answers
// are written.
func TestRequestSlotsHeldUntilAnswerWritten(t *testing.T) {
	r := newSlotRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c, _ := newFakePanel(t).connect(t, ctx, r.a)
	defer close(c.ended)

	release := r.holdWrites(t)
	c.sendN("f", "fast", maxRequests)
	r.waitFastDone(t, maxRequests) // every handler returned, no answer written
	c.send("over", "hold", nil)
	r.noneStarted(t) // a 65th request does not run while 64 answers wait
	if n := r.reads.Load(); n != 0 {
		t.Fatalf("request over the slots noted as read (%d)", n)
	}
	release()
	got := c.responses(maxRequests + 1)
	for id, resp := range got {
		if id == "over" {
			if !isBusy(resp) {
				t.Fatalf("request over the slots = %+v %+v, want busy", resp, resp.Error)
			}
		} else if !resp.OK {
			t.Fatalf("%s answered %+v", id, resp.Error)
		}
	}
	r.waitFree(t)
	r.fillSlots(t, c, "h")
	r.let(maxRequests)
	c.responses(maxRequests)
}

// TestRequestSlotsFreedWhenAnswerCannotBeWritten: answers whose session
// ended before they could be written give their slots back (their write
// fails), and the next session runs 64 requests.
func TestRequestSlotsFreedWhenAnswerCannotBeWritten(t *testing.T) {
	r := newSlotRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	p := newFakePanel(t)

	first, ended := p.connect(t, ctx, r.a)
	release := r.holdWrites(t)
	first.sendN("f", "fast", maxRequests)
	r.waitFastDone(t, maxRequests)
	if n := len(r.a.slots); n != maxRequests {
		t.Fatalf("%d slots taken while 64 answers wait to be written, want %d", n, maxRequests)
	}
	close(first.ended) // the panel drops the session
	select {
	case <-ended:
	case <-ctx.Done():
		t.Fatal("first session did not end")
	}
	release() // the waiting writes now fail on the closed connection
	r.waitFree(t)

	second, _ := p.connect(t, ctx, r.a)
	defer close(second.ended)
	r.fillSlots(t, second, "h")
	second.send("over", "echo", nil)
	if resp := second.responses(1)["over"]; !isBusy(resp) {
		t.Fatalf("request over the slots = %+v %+v, want busy", resp, resp.Error)
	}
	r.let(maxRequests)
	second.responses(maxRequests)
}

// countHandler counts the warnings logged with a given message.
type countHandler struct {
	slog.Handler
	n *atomic.Int32
}

func (h countHandler) Handle(_ context.Context, r slog.Record) error {
	if r.Level == slog.LevelWarn && r.Message == "dropping malformed message from panel" {
		h.n.Add(1)
	}
	return nil
}
func (h countHandler) Enabled(context.Context, slog.Level) bool { return true }

// TestMalformedWarningRateLimited (AG-8): a flood of malformed frames costs
// one warning per busyWarnEvery, like the busy warning, and the session
// keeps reading.
func TestMalformedWarningRateLimited(t *testing.T) {
	var warned atomic.Int32
	reg := commands.NewRegistry()
	reg.Register("echo", func(context.Context, json.RawMessage) (any, error) { return "ok", nil })
	a := New(config.Config{}, reg, slog.New(countHandler{slog.DiscardHandler, &warned}))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c, _ := newFakePanel(t).connect(t, ctx, a)
	defer close(c.ended)
	for range 50 {
		if err := c.ws.Write(ctx, websocket.MessageText, []byte("{not json")); err != nil {
			t.Fatal(err)
		}
	}
	c.send("sync", "echo", nil)
	if resp := c.answer("sync"); resp.Error != nil {
		t.Fatalf("echo after the flood: %+v", resp)
	}
	if n := warned.Load(); n != 1 {
		t.Fatalf("%d malformed-message warnings for 50 frames, want 1", n)
	}
}

// The busy warning cuts the command name and the request id, both the
// panel's words.
func TestBusyWarningCutsPanelWords(t *testing.T) {
	r := newSlotRig(t)
	logs := new(syncLog)
	r.a.logger = slog.New(slog.NewTextHandler(logs, nil))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c, _ := newFakePanel(t).connect(t, ctx, r.a)
	defer close(c.ended)
	r.fillSlots(t, c, "h")
	id := strings.Repeat("i", 10_000)
	c.send(id, strings.Repeat("c", 10_000), nil)
	if resp, ok := c.responses(1)[id]; !ok || !isBusy(resp) {
		t.Fatalf("busy answer = %+v, %v", resp, ok)
	}
	for deadline := time.Now().Add(30 * time.Second); !strings.Contains(logs.String(), "too many commands"); {
		if time.Now().After(deadline) {
			t.Fatal("no busy warning")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if n := len(logs.String()); n > 2000 {
		t.Errorf("the log is %d bytes", n)
	}
}

type syncLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *syncLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *syncLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
