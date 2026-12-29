package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/hub"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const (
	configureTimeout = 30 * time.Second
	checkNowEvery    = 10 * time.Second // per server
	defaultTickEvery = 5 * time.Second
)

// checkNowTimeout bounds "Periksa sekarang" (Task 9 N1): an agent that
// never answers ends the request with an error instead of a spinner held
// until the client gives up. Well under the UI server's WriteTimeout. A
// variable for tests.
var checkNowTimeout = configureTimeout

// ErrCheckTooSoon answers a CheckNow within 10 s of the previous one.
var ErrCheckTooSoon = errors.New("tunggu 10 detik sebelum memeriksa lagi")

// errNeedsUpgrade answers a CheckNow to an agent without monitor.*.
var errNeedsUpgrade = errors.New("versi agent perlu dimutakhirkan untuk pemeriksaan ini")

// Deps are what a Monitor works with.
type Deps struct {
	Store   *store.Store
	Hub     *hub.Hub
	Publish func(event string, data any) // SSE; nil publishes nothing
	Logger  *slog.Logger                 // nil means slog.Default()
	Now     func() time.Time             // nil means time.Now
	// TickEvery paces the re-evaluation of time-based statuses; 0 means 5 s.
	TickEvery time.Duration
	// OnAlertsChanged is called, without the Monitor's lock, after alerts
	// were opened or closed (the notifier's wake-up); nil means none.
	OnAlertsChanged func()
	// SendWeekly delivers the weekly summary text (spec 5.3); nil disables
	// the weekly summary.
	SendWeekly func(ctx context.Context, text string) error
	// WebCert reports the panel's HTTPS certificate in use: the server its
	// tls_expiring alert belongs to (the panel's own host) and its expiry;
	// ok false skips the check. nil means none.
	WebCert func() (serverID int64, notAfter time.Time, ok bool)
	// Version is the panel's version: tls_verified follows the health
	// reports only of agents of this version (syncTLSVerified); "" never.
	Version string
	// CopyStarted reports whether a rebuild of the old master serverID
	// began to change its data (orchestrator.RebuildCopyState is
	// CopyStarted): master_start_late then says the writes can no longer
	// be checked and closes (spec 5.2). nil means never.
	CopyStarted func(serverID int64) (bool, error)
}

// View is what the panel knows of one server's health.
type View struct {
	ServerID int64
	// Role is store.RoleMaster or store.RoleReplica; "" when the server is
	// in no topology and so not monitored (Status is then zero).
	Role       string
	Status     Status
	Since      time.Time // when Status.Code took its current value
	ReceivedAt time.Time // when the last report was taken, by the panel's clock
	// ArrivedAt: when the panel received the last report taken, by its own
	// clock (ReceivedAt is that less the age the agent states); zero when
	// none arrived since the panel started.
	ArrivedAt time.Time
	Snap      *proto.HealthSnapshot // shared with the Monitor: read only
	Backlog   bool                  // Snap came from the agent's backlog, not a live report
	// Restored: Snap was loaded from the store at startup and no report
	// has been taken since (in memory only; no migration).
	Restored     bool
	NeedsUpgrade bool // the agent does not know monitor.*
	SnoozeUntil  *time.Time
	// QuarantinePending: an old master (Role store.RoleQuarantined) whose
	// quarantine was not delivered yet.
	QuarantinePending bool
	// ReportsDropped: health reports the hub dropped over its rate limit
	// in the last hour (spec 5.12, Detail teknis).
	ReportsDropped int
	// LastServerUUID: the last well-formed server uuid the agent reported
	// (ServerUUIDForm), lower case; kept through reports without one (MySQL
	// did not answer) and across a panel restart; "" when none ever came.
	LastServerUUID string
}

// Live reports whether v holds a live report (spec 5.7, "laporan
// langsung"): its agent is online (online), the snapshot is neither from
// the agent's backlog nor restored at startup, and it was taken no longer
// than staleAfter (Settings.StaleAfter) before now. An age below zero (the
// panel's clock went back) is not live (K8).
func Live(v View, online bool, now time.Time, staleAfter time.Duration) bool {
	if !online || v.Snap == nil || v.Backlog || v.Restored || v.ReceivedAt.IsZero() {
		return false
	}
	age := now.Sub(v.ReceivedAt)
	return age >= 0 && age <= staleAfter
}

// AgentAway reports whether the view's status comes from the agent's
// absence: Agent offline, a master presumed down because its agent is
// away, or connected again and awaiting its first report.
func (v View) AgentAway() bool {
	return offlineStatus(v.Status) || v.Status.Code == StatusAwaitingReport
}

// ClockSkew is how far the agent's clock was ahead of the panel's (behind
// when negative) when its last report was taken: the agent's clock
// against ReceivedAt. false when unknown: no report, an agent that does
// not send its clock, or a last report from the agent's backlog.
func ClockSkew(v View) (time.Duration, bool) {
	if v.Snap == nil || v.Snap.ClockUnixMS == 0 || v.Backlog {
		return 0, false
	}
	return time.UnixMilli(v.Snap.ClockUnixMS).Sub(v.ReceivedAt), true
}

// Monitor ingests the agents' health reports, derives each server's status,
// records the timeline (status_events) and tells browsers (health_update).
// Report handlers, the tick and the background monitor.configure calls
// share the per-server state under one mutex, which is never held across
// a Hub.Call.
type Monitor struct {
	// openFault, when set, is asked before an alert is inserted and makes
	// the insert fail with its error (tests only).
	openFault func() error
	// closeFault, when set, is asked before an alert is closed by
	// closeAlertOKLocked and makes the close fail with its error (tests
	// only).
	closeFault func() error
	st         *store.Store
	hub        *hub.Hub
	publish    func(event string, data any)
	log        *slog.Logger
	now        func() time.Time
	tickEvery  time.Duration
	startedAt  time.Time

	ctx    context.Context // background calls; canceled by Close
	cancel context.CancelFunc
	bg     sync.WaitGroup

	mu        sync.Mutex
	closed    bool
	settings  Settings
	servers   map[int64]*serverState
	lastCheck map[int64]time.Time // last CheckNow per server
	// configMu holds one lock per server, taken by configure across
	// reading the server row, the agent's call and taking its answer, so
	// two configures of one server reach its agent in turn (the agent
	// does not keep the order of requests). Lock order: a configMu lock,
	// then mu; mu is never held while waiting for one (a tick only tries
	// one, forgetLocked). Forget and the tick drop a deleted server's.
	configMu map[int64]*sync.Mutex
	// ageClamped: servers whose report age was clamped (SEC-81), logged
	// once per server; Forget and the tick drop a deleted server's.
	ageClamped map[int64]bool
	// weeklyRetryAt holds back the next try of the weekly summary after a
	// failed send.
	weeklyRetryAt time.Time

	onAlertsChanged func() // set once by New
	sendWeekly      func(ctx context.Context, text string) error
	webCert         func() (int64, time.Time, bool)
	version         string
	copyStarted     func(serverID int64) (bool, error) // Deps.CopyStarted; nil never
	// promoteLocked, set by SetPromoteLocked (under mu), reports which
	// promote's lock record of a master the panel holds (master_locked's
	// advice P53, P117, P118); nil: none.
	promoteLocked func(serverID int64) PromoteLock
	// jobsFault, when set, fails the read of the running promote job (tests).
	jobsFault func() error
	// writableReport, set by SetWritableReport (under mu), is told of each
	// live report that reads MySQL up with read_only OFF; nil: none.
	writableReport func(serverID int64, at time.Time)

	sampleMu    sync.Mutex            // guards the two maps below; never held with mu
	lastSample  map[int64]time.Time   // when each server's last sample was taken in
	sampleDrops map[int64]sampleDrops // samples dropped per server (samples.go)
}

// New returns a Monitor holding the health rows the store kept from the
// last run, so views have data before the first report arrives.
func New(d Deps) *Monitor {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.TickEvery <= 0 {
		d.TickEvery = defaultTickEvery
	}
	if d.Publish == nil {
		d.Publish = func(string, any) {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	m := &Monitor{
		st: d.Store, hub: d.Hub, publish: d.Publish, log: d.Logger, now: d.Now,
		tickEvery: d.TickEvery, startedAt: d.Now(), ctx: ctx, cancel: cancel,
		servers: make(map[int64]*serverState), lastCheck: make(map[int64]time.Time),
		configMu:        make(map[int64]*sync.Mutex),
		ageClamped:      make(map[int64]bool),
		onAlertsChanged: d.OnAlertsChanged,
		sendWeekly:      d.SendWeekly,
		webCert:         d.WebCert,
		version:         d.Version,
		copyStarted:     d.CopyStarted,
		lastSample:      make(map[int64]time.Time),
		sampleDrops:     make(map[int64]sampleDrops),
	}
	set, err := LoadSettings(d.Store)
	if err != nil {
		m.log.Warn("load monitor settings; using the defaults", "err", err)
		set = DefaultSettings()
	}
	m.settings = set
	m.load()
	return m
}

// PromoteLock is what the panel holds of a planned promote's lock record
// of a master that reads Terkunci, as master_locked's advice words it.
type PromoteLock struct {
	// Held: the record's job offers "Buka kunci promote" (P53).
	Held bool
	// SentJob: the record's job sent mysql.promote, so it offers
	// "Ulangi dari tahap ini" instead (P117); "" for none.
	SentJob string
	// Superseded: that sent job is superseded, its Ulangi hidden and
	// refused (P118).
	Superseded bool
	// Retry: that job offers "Ulangi dari tahap ini" while the lock is
	// claimed (failed or partial, not superseded). Without it only root's
	// command opens a claimed lock (P486).
	Retry bool
	// ActiveJob: the lock record's promote job is queued, running or
	// waiting: its own run decides about the lock (P179); "" for none.
	ActiveJob string
}

// SetPromoteLocked installs the check master_locked's advice asks for a
// master that reads Terkunci: which promote's lock record of it the panel
// holds (PromoteLock). The Runner installs it (this package cannot import
// the orchestrator). f is called with mu held, so it must not call the
// Monitor.
func (m *Monitor) SetPromoteLocked(f func(serverID int64) PromoteLock) {
	m.mu.Lock()
	m.promoteLocked = f
	m.mu.Unlock()
}

// SetWritableReport installs f, which the Monitor calls, outside its lock,
// for each live report of a server that reads MySQL up with read_only OFF,
// with the time the report was taken (the panel's clock). The Runner
// installs it: an old master read writable after a promote was sent is
// evidence of two servers that may take writes. f must not block.
func (m *Monitor) SetWritableReport(f func(serverID int64, at time.Time)) {
	m.mu.Lock()
	m.writableReport = f
	m.mu.Unlock()
}

// Close cancels the background monitor.configure calls and waits for them.
// It is safe to call more than once.
func (m *Monitor) Close() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.cancel()
	m.bg.Wait()
}

// goBg runs fn in the background until Close; after Close it does nothing.
func (m *Monitor) goBg(fn func(ctx context.Context)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.goBgLocked(fn)
}

// goBgLocked is goBg with mu held.
func (m *Monitor) goBgLocked(fn func(ctx context.Context)) {
	if m.closed {
		return
	}
	m.bg.Go(func() { fn(m.ctx) })
}

// fetchFreshLocked asks the agent of id for a fresh report in the background
// and takes it (not rate-limited like CheckNow). The caller holds mu.
func (m *Monitor) fetchFreshLocked(id int64) {
	m.goBgLocked(func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(ctx, configureTimeout)
		defer cancel()
		var he proto.HealthEvent
		if err := m.hub.Call(ctx, id, "monitor.snapshot", nil, &he); err != nil {
			if m.ctx.Err() == nil {
				m.log.Debug("fresh health report after a replica change failed", "server_id", id, "err", err)
			}
			return
		}
		m.report(id, he, false)
	})
}

// ReplicaChanged tells the Monitor that the orchestrator just changed a
// replica's state or paused flag (and MySQL with it): the status judged
// before stays until a report taken after the change arrives, which is
// fetched now, and the alerts are evaluated against the new store state.
func (m *Monitor) ReplicaChanged(serverID int64) {
	now := m.now()
	m.mu.Lock()
	s := m.state(serverID)
	var ups []healthUpdate
	if err := m.resolve(serverID, s, time.Time{}); err != nil {
		m.log.Warn("monitor: resolve role", "server_id", serverID, "err", err)
	} else {
		m.derive(serverID, s, now, false)
		ups = m.commit(serverID, s, nil)
	}
	alerts := m.evaluate(now)
	m.mu.Unlock()
	m.emit(ups)
	m.emitAlerts(alerts)
}

// Run re-evaluates the time-based statuses every TickEvery until ctx is
// done; once a day it prunes status events older than 90 days, and it sends
// the weekly summary when it is due.
func (m *Monitor) Run(ctx context.Context) {
	t := time.NewTicker(m.tickEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.tick()
			m.scheduleWeekly(ctx)
		}
	}
}

// HandleEvent takes an agent's health report, its lag sample
// (monitor.sample, stored for the chart only) and the promote lock
// guard's events (monitor.quarantined, monitor.lockExpired: one-time
// notices, and a kept lock's hosts) and the start lock guard's
// (monitor.quarantineStart, monitor.quarantineStartFailed). It reports whether ev was one of them (handled, possibly by
// ignoring it).
func (m *Monitor) HandleEvent(serverID int64, ev proto.Event) bool {
	if m.handlePromoteEvent(serverID, ev) || m.handleStartEvent(serverID, ev) {
		return true
	}
	if ev.Type == proto.EventSample {
		m.handleSample(serverID, ev.Payload)
		return true
	}
	if ev.Type == proto.EventReportTooLarge {
		var p proto.ReportTooLargeEvent
		if json.Unmarshal(ev.Payload, &p) != nil {
			p = proto.ReportTooLargeEvent{} // the size is only logged
		}
		m.reportTooLarge(serverID, p.Bytes)
		return true
	}
	if ev.Type != proto.EventHealth {
		return false
	}
	if len(ev.Payload) > proto.MaxHealthPayload {
		// The hub hands on a stand-in instead; kept for a caller
		// without the hub.
		m.reportTooLarge(serverID, int64(len(ev.Payload)))
		return true
	}
	var he proto.HealthEvent
	if err := json.Unmarshal(ev.Payload, &he); err != nil {
		m.log.Warn("health report unreadable; ignored", "server_id", serverID, "err", err)
		return true
	}
	m.report(serverID, he, true)
	return true
}

// reportTooLarge takes the word that a health report of the server was
// over proto.MaxHealthPayload, from the agent's stand-in or the hub's
// drop: the report last taken stays as it is and ages as usual, and
// report_too_large opens until the next report is taken (Ruling R92).
func (m *Monitor) reportTooLarge(serverID int64, size int64) {
	now := m.now()
	m.mu.Lock()
	s := m.state(serverID)
	if !s.resolvedOK {
		if err := m.resolve(serverID, s, time.Time{}); err != nil {
			m.log.Warn("monitor: resolve role", "server_id", serverID, "err", err)
		}
	}
	first := s.reportSize != sizeTooLarge
	s.reportSize = sizeTooLarge
	alerts := m.evaluate(now)
	m.mu.Unlock()
	m.emitAlerts(alerts)
	if first {
		m.log.Warn("health report too large; the last report taken is kept", "server_id", serverID,
			"bytes", size, "limit", proto.MaxHealthPayload)
	}
}

// OnOnline records the agent as connected and, in the background, sends it
// the settings with monitor.configure; the answer is its first report. A
// server that was Agent offline shows Menunggu laporan pertama at once,
// until a live report arrives (whether or not monitor.configure answers).
// It runs under the hub's lifecycle lock, so it never calls the hub
// itself.
func (m *Monitor) OnOnline(serverID int64) {
	now := m.now()
	m.mu.Lock()
	s := m.state(serverID)
	s.online, s.offlineSince = true, time.Time{}
	s.lastSeq = 0 // a restarted agent counts from 1 again
	m.agentEvent(serverID, s, now, "Agent terhubung")
	var ups []healthUpdate
	if offlineStatus(s.status) {
		s.awaitingSince = now
		if s.resolvedOK {
			m.derive(serverID, s, now, false)
			ups = m.commit(serverID, s, nil)
		}
	}
	m.mu.Unlock()
	m.emit(ups)
	m.goBg(func(ctx context.Context) { m.configure(ctx, serverID) })
}

// OnOffline records the agent as disconnected; the tick turns that into
// Agent offline after the grace period.
func (m *Monitor) OnOffline(serverID int64) {
	if _, err := m.st.GetServer(serverID); errors.Is(err, store.ErrNotFound) {
		m.mu.Lock()
		delete(m.servers, serverID) // deleted from the UI
		m.mu.Unlock()
		return
	}
	now := m.now()
	m.mu.Lock()
	s := m.state(serverID)
	s.online, s.offlineSince, s.awaitingSince = false, now, time.Time{}
	m.agentEvent(serverID, s, now, "Agent terputus")
	m.mu.Unlock()
}

// Reconfigure re-reads the settings and sends them to every online agent;
// call it after SaveSettings.
func (m *Monitor) Reconfigure() {
	set, err := LoadSettings(m.st)
	if err != nil {
		m.log.Warn("reload monitor settings", "err", err)
		return
	}
	m.mu.Lock()
	m.settings = set
	m.mu.Unlock()
	for _, id := range m.hub.OnlineIDs() {
		m.goBg(func(ctx context.Context) { m.configure(ctx, id) })
	}
}

// ConfigureServer sends monitor.configure to the agent of id alone, with
// the folder and settings stored now (call it after the server's backup
// folder changed). Like OnOnline it sends in the background, so a slow or
// offline agent never holds up the caller, and the caller's context,
// which may end with its request, does not bound the call (the Monitor's
// own does); an agent that is offline gets the folder with the
// monitor.configure of its next connect.
//
// First, at once and online or not, it forgets the server's last backup
// report (Ruling R22), which described the folder before the change: the
// view's snapshot loses its backup state, every other field kept, in
// memory and in the stored health row, so the backup card, JudgeBackup
// and backup_stale read unknown (an open alert stays open) until the
// agent's next report: the answer to this monitor.configure, or for an
// offline agent the one of its next connect.
//
// A save of the same folder keeps the generation (store.SetServerBackup):
// a last backup state under the server's current generation is about the
// folder still set and is kept (ruling R100); one without a generation
// (an agent 0.2.0, or a report from before the upgrade) is forgotten as
// before.
func (m *Monitor) ConfigureServer(_ context.Context, id int64) {
	keep := ""
	if srv, err := m.st.GetServer(id); err == nil {
		keep = strconv.FormatInt(srv.BackupGen, 10)
	}
	m.forgetBackup(id, keep)
	if !m.hub.IsOnline(id) {
		return
	}
	m.goBg(func(ctx context.Context) { m.configure(ctx, id) })
}

// CheckNow asks the agent for a fresh report and takes it; at most once
// per 10 s per server.
func (m *Monitor) CheckNow(ctx context.Context, serverID int64) error {
	now := m.now()
	m.mu.Lock()
	if last, ok := m.lastCheck[serverID]; ok && now.Sub(last) < checkNowEvery {
		m.mu.Unlock()
		return ErrCheckTooSoon
	}
	m.lastCheck[serverID] = now
	m.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, checkNowTimeout)
	defer cancel()
	var he proto.HealthEvent
	if err := m.hub.Call(ctx, serverID, "monitor.snapshot", nil, &he); err != nil {
		if unknownCommand(err) {
			m.markNeedsUpgrade(serverID)
			return errNeedsUpgrade
		}
		return err
	}
	m.report(serverID, he, false)
	return nil
}

// configure sends the settings, and the server's backup folder ("" turns
// the agent's scan off), to the agent of id and takes its answer as a
// report. An agent that does not know the command needs an upgrade.
func (m *Monitor) configure(ctx context.Context, id int64) {
	// One configure of id at a time, from reading its row to taking the
	// answer: the last to run reads the last folder saved. The call is
	// bounded by configureTimeout and by Close, so a waiter is not held
	// for longer.
	lock := m.configLock(id)
	lock.Lock()
	defer lock.Unlock()
	ctx, cancel := context.WithTimeout(ctx, configureTimeout)
	defer cancel()
	srv, err := m.st.GetServer(id)
	if err != nil {
		m.log.Warn("monitor.configure: read server", "server_id", id, "err", err)
		return
	}
	// The hint only lets an agent pin a role it has none for (Bootstrap):
	// "" pins nothing. A quarantined server gets "" too, which every agent
	// version accepts (an older one refuses "quarantined").
	hint := srv.Role
	if hint == store.RoleUnassigned || hint == store.RoleQuarantined {
		hint = ""
	}
	m.mu.Lock()
	set := m.settings
	m.mu.Unlock()
	params := proto.MonitorConfigureParams{
		CheckEverySec:   int(set.CheckEvery / time.Second),
		SummaryEverySec: int(set.SummaryEvery / time.Second),
		LagThresholdSec: int(set.Lag / time.Second),
		RoleHint:        hint,
		BackupFolder:    srv.BackupDir,
		BackupGen:       strconv.FormatInt(srv.BackupGen, 10), // read in the same row as the folder (spec 5.10)
	}
	var he proto.HealthEvent
	err = m.hub.Call(ctx, id, "monitor.configure", params, &he)
	switch {
	case unknownCommand(err):
		m.log.Info("agent does not know monitor.configure; it needs an upgrade", "server_id", id)
		m.markNeedsUpgrade(id)
	case err != nil:
		if m.ctx.Err() == nil { // not shutting down
			m.log.Warn("monitor.configure failed", "server_id", id, "err", err)
		}
	default:
		m.report(id, he, false)
	}
}

// configLock is the configure lock of server id (configMu).
func (m *Monitor) configLock(id int64) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.configMu[id]
	if !ok {
		l = &sync.Mutex{}
		m.configMu[id] = l
	}
	return l
}

// Forget drops a deleted server's configMu, ageClamped and startPin entries.
// With them go the rest the Monitor keeps of it in memory: its state
// (the start pin and the report size among it), its last CheckNow and
// its samples' records. Its alerts are the store's: they go with the
// server's row, as before. The panel calls it once the server is
// deleted; a tick drops the same for a server deleted without it.
func (m *Monitor) Forget(serverID int64) {
	m.mu.Lock()
	m.forgetLocked(serverID, true)
	m.mu.Unlock()
	m.forgetSamples(func(id int64) bool { return id != serverID })
}

// forgetLocked drops what the Monitor keeps under mu of server id. With
// always false (a tick, which may race with a server added after it
// listed them) the configure lock goes only when no configure holds it.
// The caller holds mu.
func (m *Monitor) forgetLocked(id int64, always bool) {
	delete(m.servers, id)
	delete(m.lastCheck, id)
	delete(m.ageClamped, id)
	if l, ok := m.configMu[id]; ok && (always || l.TryLock()) {
		delete(m.configMu, id)
		if !always {
			l.Unlock()
		}
	}
}

func unknownCommand(err error) bool {
	return errors.Is(err, &proto.Error{Code: proto.CodeUnknownCommand})
}

// View returns the health view of serverID; false when the Monitor does
// not know the server.
func (m *Monitor) View(serverID int64) (View, bool) {
	m.mu.Lock()
	s, ok := m.servers[serverID]
	if !ok {
		m.mu.Unlock()
		return View{}, false
	}
	v := s.view(serverID)
	m.mu.Unlock()
	v.ReportsDropped = m.dropped(serverID)
	return v, true
}

// Views returns the health view of every server the Monitor knows.
func (m *Monitor) Views() map[int64]View {
	m.mu.Lock()
	out := make(map[int64]View, len(m.servers))
	for id, s := range m.servers {
		out[id] = s.view(id)
	}
	m.mu.Unlock()
	for id, v := range out {
		v.ReportsDropped = m.dropped(id)
		out[id] = v
	}
	return out
}

// dropped is the count of serverID's reports dropped in the last hour:
// the hub's (health reports over its rate limit) plus the Monitor's (lag
// samples over theirs); read without the Monitor's lock.
func (m *Monitor) dropped(serverID int64) int {
	n := m.samplesDropped(serverID)
	if m.hub != nil {
		n += m.hub.Dropped(serverID)
	}
	return n
}

// String names a severity for browsers: ok, warn, crit or neutral.
func (s Severity) String() string {
	switch s {
	case SevOK:
		return "ok"
	case SevWarn:
		return "warn"
	case SevCrit:
		return "crit"
	}
	return "neutral"
}

// healthUpdate is one health_update to publish once the lock is released.
type healthUpdate struct {
	id       int64
	status   string
	severity Severity
}

// emit publishes health_update for each update: ids, status and severity
// only, never error text. A server without a status is neutral.
func (m *Monitor) emit(ups []healthUpdate) {
	for _, u := range ups {
		sev := u.severity
		if u.status == "" {
			sev = SevNeutral
		}
		m.publish("health_update", map[string]any{
			"server_id": u.id, "status": u.status, "severity": sev.String(),
		})
	}
}

// report takes one health report of serverID, placed at the panel's now
// minus its age, and evaluates the alerts. A backlog report is published
// and evaluated with the end of its batch: the next live report or tick.
// periodic: the report came as an event (proto.EventHealth), not as a
// command's answer; only such a report closes report_too_large.
func (m *Monitor) report(serverID int64, he proto.HealthEvent, periodic bool) {
	now := m.now()
	m.mu.Lock()
	at := now.Add(-m.reportAge(serverID, he.TakenAgoMS))
	ups, taken := m.ingest(serverID, he, at)
	told := m.writableReport
	var alerts []alertUpdate
	if taken {
		m.state(serverID).arrivedAt = now
		if periodic {
			m.state(serverID).reportSize = sizeFits
		}
		if !he.Backlog {
			m.judgeMasterData(serverID, &he.Snapshot, at, now)
		}
		// The start state of a report older than one already taken (a
		// forced-check reply overtaken by the event stream) is stale.
		alerts = m.startResultFromSnapshot(serverID, &he.Snapshot, at)
		alerts = append(alerts, m.closeStartAlertsLeftQuarantine(serverID, &he.Snapshot)...)
	}
	if !he.Backlog {
		alerts = append(alerts, m.evaluate(now)...)
	}
	m.mu.Unlock()
	m.emit(ups)
	m.emitAlerts(alerts)
	if told != nil && taken && !he.Backlog && he.Snapshot.MySQLOK && !he.Snapshot.ReadOnly {
		told(serverID, at)
	}
	if !he.Backlog {
		m.syncTLSVerified(serverID, he.Snapshot.Replica, he.Snapshot.MySQLOK)
	}
}

// reportAge is a report's age as the agent gave it (taken_ago_ms), bound
// before it is turned into a Duration (SEC-81): a negative age is zero,
// and one beyond the events' retention, which no backlog can reach and
// whose product could overflow into a future time, is clamped to that
// retention, logged once per server. The caller holds mu.
func (m *Monitor) reportAge(serverID int64, takenAgoMS int64) time.Duration {
	days := int64(m.settings.EventsRetentionDays)
	if days <= 0 {
		days = 7
	}
	limit := days * 24 * int64(time.Hour/time.Millisecond)
	ms := max(takenAgoMS, 0)
	if ms > limit {
		ms = limit
		if !m.ageClamped[serverID] {
			m.ageClamped[serverID] = true
			m.log.Warn("health report age beyond the events' retention; clamped",
				"server_id", serverID, "taken_ago_ms", takenAgoMS, "limit_ms", limit)
		}
	}
	return time.Duration(ms) * time.Millisecond
}

// syncTLSVerified keeps a replica's tls_verified in step with what its
// live health report shows (SEC-63c, Task 6 fix round 1), for a ready or
// attention replica whose agent is of the panel's version: true when the
// receiver is connected (IO Yes, no error) with
// SOURCE_SSL_VERIFY_SERVER_CERT=1 to the topology's source and the master
// has the panel's certificate; false whenever the report shows the
// verification off; unchanged otherwise (no replica status, MySQL
// unreachable, still connecting, another source).
func (m *Monitor) syncTLSVerified(serverID int64, rs *proto.ReplicaStatus, mysqlOK bool) {
	if m.version == "" || rs == nil || !mysqlOK {
		return
	}
	srv, err := m.st.GetServer(serverID)
	if err != nil || srv.AgentVersion != m.version {
		return
	}
	rep, err := m.st.GetReplicaByServer(serverID)
	if err != nil || (rep.State != store.ReplicaReady && rep.State != store.ReplicaAttention) {
		return
	}
	want := rep.TLSVerified
	switch {
	case !rs.SSLVerifyServerCert:
		want = false
	case rs.IORunning == "Yes" && rs.LastIOErrno == 0:
		topo, err := m.st.GetTopology(rep.TopologyID)
		if err != nil || rs.SourceHost != topo.SourceHost || rs.SourcePort != topo.SourcePort {
			return
		}
		if _, err := m.st.GetServerTLS(topo.MasterServerID); err != nil {
			return
		}
		want = true
	}
	if want == rep.TLSVerified {
		return
	}
	if err := m.st.SetReplicaTLSVerified(serverID, want); err != nil {
		m.log.Warn("tls_verified from health report", "server_id", serverID, "err", err)
		return
	}
	m.log.Info("tls_verified follows the health report", "server_id", serverID, "verified", want)
}

// AgentNeedsUpgrade flags the agent of id as needing an update: a job found
// it does not know a command this panel sends (the orchestrator's Alerts).
func (m *Monitor) AgentNeedsUpgrade(id int64) { m.markNeedsUpgrade(id) }

// markNeedsUpgrade flags the agent of id as too old for monitoring until a
// report from it arrives.
func (m *Monitor) markNeedsUpgrade(id int64) {
	now := m.now()
	m.mu.Lock()
	s := m.state(id)
	s.needsUpgrade = true
	var ups []healthUpdate
	if m.resolve(id, s, time.Time{}) == nil {
		m.derive(id, s, now, false)
		ups = m.commit(id, s, nil)
	}
	m.mu.Unlock()
	m.emit(ups)
}

// tick re-derives every server's status at now, so statuses that change
// with time alone (agent offline, presumed down, stale reports,
// disconnected for long, lagging by a GTID gap) do; it publishes what
// changed and the end of backlog batches, evaluates the alerts (with
// tls_expiring, the promotions' alerts and the notices' 24 h), and prunes
// old events daily.
func (m *Monitor) tick() {
	now := m.now()
	servers, err := m.st.ListServers()
	if err != nil {
		m.log.Warn("monitor tick: list servers", "err", err)
		return
	}
	m.mu.Lock()
	seen := make(map[int64]bool, len(servers))
	for _, srv := range servers {
		seen[srv.ID] = true
		m.state(srv.ID).snooze = srv.SnoozeUntil
	}
	gone := func(id int64) {
		if !seen[id] {
			m.forgetLocked(id, false)
		}
	}
	for id := range m.servers {
		gone(id)
	}
	for id := range m.configMu {
		gone(id)
	}
	for id := range m.ageClamped {
		gone(id)
	}
	for id := range m.lastCheck {
		gone(id)
	}
	var ups []healthUpdate
	for _, srv := range servers {
		s := m.servers[srv.ID]
		if err := m.resolve(srv.ID, s, time.Time{}); err != nil {
			m.log.Warn("monitor tick: resolve role", "server_id", srv.ID, "err", err)
			continue
		}
		m.derive(srv.ID, s, now, false)
		ups = m.commit(srv.ID, s, ups)
	}
	alerts := m.evaluate(now)
	alerts = append(alerts, m.checkTLSExpiry(now)...)
	alerts = append(alerts, m.checkPromotions(now)...)
	alerts = append(alerts, m.closeNotices(now)...)
	alerts = append(alerts, m.closeStartAlerts(now)...)
	m.mu.Unlock()
	m.forgetSamples(func(id int64) bool { return seen[id] })
	m.emit(ups)
	m.emitAlerts(alerts)
}
