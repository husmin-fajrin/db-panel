package monitor

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/redact"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Kinds of status_events rows.
const (
	kindStatus      = "status"
	kindLock        = "lock"
	kindRestart     = "restart"
	kindDisk        = "disk"
	kindConnections = "connections"
	kindAgent       = "agent"
)

// The agent connection events (kindAgent) of a server are recorded at
// most maxStatusEvents per statusEventsWindow (spec 5.8, K49): the next
// one in the window records textStatusEventsCut instead, and the rest of
// the window is skipped. The connection itself is never refused or held
// up.
const (
	maxStatusEvents    = 20
	statusEventsWindow = 10 * time.Minute
)

// textStatusEventsCut is P37 (not in the spec); %s is the time the window
// ends ("15:04", the panel's local time).
const textStatusEventsCut = "Sambungan agent putus-sambung terlalu sering; perubahan berikutnya sampai pukul %s tidak dicatat satu per satu."

// serverState is what the Monitor keeps per server; Monitor.mu guards it.
type serverState struct {
	// From the store, refreshed by resolve.
	role       string // store.RoleMaster, store.RoleReplica or "" (not monitored)
	topoID     int64
	masterID   int64 // the topology's master
	repState   string
	repPaused  bool
	snooze     *time.Time
	resolvedOK bool // role fields hold a successful resolve
	// gone: the last resolve found no server row (deleted; Forget or the
	// next tick drops this state).
	gone bool
	// quarantinePending: an old master (role store.RoleQuarantined) whose
	// quarantine was not delivered yet, by its latest promotion's record.
	quarantinePending bool
	// quarantinedAt: when the quarantine on record was last sent; a report
	// taken before it says nothing about the quarantine. Zero: unknown.
	quarantinedAt time.Time
	// promotion is the one that quarantined the server (ReleasedSince).
	promotion store.Promotion
	// awaitFresh is when the store last changed how this replica is
	// judged (its state became ready or attention, or paused flipped):
	// until a report taken at or after it arrives, or freshBound passes,
	// the status judged before the change stands, except that Agent
	// offline, Tidak terjangkau and Agent perlu dimutakhirkan are judged
	// as usual (heldThrough). Zero when not waiting.
	awaitFresh time.Time

	// From the agent.
	online       bool
	offlineSince time.Time
	needsUpgrade bool
	lastSeq      uint64
	snap         *proto.HealthSnapshot // never modified once stored
	receivedAt   time.Time
	arrivedAt    time.Time // when the panel received snap (View.ArrivedAt)
	snapBacklog  bool      // snap came from the agent's backlog
	// snapRestored: snap was loaded from the store at startup and no
	// report has been taken since (View.Restored).
	snapRestored bool
	// lastUUID: the last well-formed server uuid a report carried
	// (View.LastServerUUID), kept through reports without one and stored
	// with the health row.
	lastUUID string
	// marks: the start marks of the store (start_marks), loaded on first
	// use; nil until then.
	marks map[string]string
	// overDone: per alert kind, the id of the over entry of the start
	// state already dealt with (its alert closed or none open); in memory
	// only, so a panel restart deals with it once more.
	overDone map[string]string
	// startPin: the last readable role pin of a report taken ("" not known
	// yet), cut to maxStartPin bytes, and only while the server exists
	// (gone); the role-pin close of start alerts acts on its change.
	startPin string
	// startOpens: per alert kind, the limit on the start alerts the start
	// state opens (allowStartOpen); in memory only.
	startOpens map[string]*startOpenBucket
	// graceUntil: the report was loaded from the store at startup and does
	// not count as stale before this time (one StaleAfter after startup);
	// zero once a report arrives.
	graceUntil time.Time
	// awaitingSince: the agent connected again at this time while the
	// server was Agent offline (offlineStatus), and no live report has
	// arrived since; the status is Menunggu laporan pertama until one does
	// or StaleAfter passes (awaitingReport). Zero when not waiting.
	awaitingSince time.Time
	// unpinnedReports counts the live reports in a row, while the server
	// is a topology's master, whose role pin is not master
	// (master_unpinned); backlog reports leave it as it is.
	unpinnedReports int
	// agentEventsFrom and agentEventsN: the window of the agent connection
	// events (agentEvent), when it started and how many events came in it
	// (counted up to maxStatusEvents+2 only); in memory only, so a panel
	// restart starts a new window.
	agentEventsFrom time.Time
	agentEventsN    int
	// reportSize: whether the agent's last periodic health report was
	// over proto.MaxHealthPayload (sizeTooLarge: a stand-in came, or the
	// hub dropped it) or was taken (sizeFits; a command answer taken does
	// not count, Ruling R95); sizeUnknown until either, so a panel restart
	// neither opens nor closes report_too_large on its own.
	reportSize reportSize

	// Derived.
	status   Status
	since    time.Time
	lockLost bool // last judged state of a replica's lock

	// When a condition first appeared; zero while it is absent.
	unreachableSince  time.Time // first silent report since the last login
	unusableSince     time.Time // first report without a login since the last login, silent or refused
	refusedAt         time.Time // last refused report since the last login
	disconnectedSince time.Time
	gapSince          time.Time
	// Clocks of the alert rules, moved by evaluate.
	connHighSince time.Time
	syncedSince   time.Time
	outSince      time.Time

	// Baselines of the snapshot events; -1 while unknown.
	lastUptime int64
	diskLevel  int
	connLevel  int

	dirty bool // changed since last persisted and published
}

// state returns the state of id, creating it; the caller holds mu. A new
// server counts as offline since the Monitor started, so the agent gets
// the usual grace to connect.
func (m *Monitor) state(id int64) *serverState {
	s, ok := m.servers[id]
	if !ok {
		s = &serverState{offlineSince: m.startedAt, lastUptime: -1, diskLevel: -1, connLevel: -1}
		m.servers[id] = s
	}
	return s
}

func (s *serverState) view(id int64) View {
	v := View{ServerID: id, Role: s.role, Status: s.status, Since: s.since, ReceivedAt: s.receivedAt, ArrivedAt: s.arrivedAt,
		Snap: s.snap, Backlog: s.snapBacklog, Restored: s.snapRestored, NeedsUpgrade: s.needsUpgrade, QuarantinePending: s.quarantinePending,
		LastServerUUID: s.lastUUID}
	if s.snooze != nil {
		t := *s.snooze
		v.SnoozeUntil = &t
	}
	return v
}

// load fills the state of every server from the store: role, snooze and
// the health row kept from the last run.
func (m *Monitor) load() {
	servers, err := m.st.ListServers()
	if err != nil {
		m.log.Warn("monitor: list servers", "err", err)
		return
	}
	rows, err := m.st.ListHealth()
	if err != nil {
		m.log.Warn("monitor: load health", "err", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, srv := range servers {
		s := m.state(srv.ID)
		s.snooze = srv.SnoozeUntil
		if err := m.resolve(srv.ID, s, time.Time{}); err != nil {
			m.log.Warn("monitor: resolve role", "server_id", srv.ID, "err", err)
		}
	}
	for _, h := range rows {
		s, ok := m.servers[h.ServerID]
		if !ok {
			continue
		}
		if h.SnapshotJSON != "" {
			var snap proto.HealthSnapshot
			if err := json.Unmarshal([]byte(h.SnapshotJSON), &snap); err != nil {
				m.log.Warn("monitor: stored snapshot unreadable", "server_id", h.ServerID, "err", err)
			} else {
				snap = redactSnapshot(snap) // stored before the panel censored them
				s.snap, s.snapRestored = &snap, true
				m.snapshotEvents(h.ServerID, s, &snap, h.ReceivedAt, false)
				if u, ok := ServerUUIDForm(snap.ServerUUID); ok {
					s.lastUUID = u
				}
			}
		}
		if u, ok := ServerUUIDForm(h.ServerUUID); ok {
			s.lastUUID = u // the row keeps the last one; the snapshot may have none
		}
		s.receivedAt = h.ReceivedAt
		s.graceUntil = m.startedAt.Add(m.settings.StaleAfter)
		if h.Status != "" && s.role != "" {
			s.status = Status{Code: h.Status, Severity: SeverityOf(h.Status)}
			s.since = h.StatusSince
		}
		s.lockLost = s.role == store.RoleReplica && !h.LockOK
	}
}

// ingest takes one report placed at at, also as a lag sample; the caller
// holds mu. Reports older (by Seq) than the last one taken since the
// agent connected are ignored; taken is false for them. A backlog report
// is not committed: the end of its batch is.
func (m *Monitor) ingest(id int64, he proto.HealthEvent, at time.Time) ([]healthUpdate, bool) {
	s := m.state(id)
	if he.Seq < s.lastSeq {
		m.log.Debug("health report older than the last one; ignored", "server_id", id, "seq", he.Seq, "last", s.lastSeq)
		return nil, false
	}
	s.lastSeq = he.Seq
	snap := redactSnapshot(he.Snapshot)
	m.reportSample(id, &snap, at)
	s.snap, s.receivedAt, s.snapBacklog, s.graceUntil = &snap, at, he.Backlog, time.Time{}
	s.snapRestored = false
	if u, ok := ServerUUIDForm(snap.ServerUUID); ok {
		s.lastUUID = u
	}
	s.needsUpgrade = false // only a current agent reports
	s.dirty = true
	if !he.Backlog {
		s.awaitingSince = time.Time{} // a live report: fresh
	}
	if err := m.resolve(id, s, at); err != nil {
		m.log.Warn("monitor: resolve role", "server_id", id, "err", err)
	}
	if !he.Backlog {
		// Live reports only: a backlog flushed after a reconnect is one
		// stretch of time, not reports in a row now.
		s.unpinnedReports = unpinnedCount(s.unpinnedReports, s.role, &snap)
	}
	m.snapshotEvents(id, s, &snap, at, true)
	if snap.MySQLOK {
		s.unreachableSince, s.unusableSince, s.refusedAt = time.Time{}, time.Time{}, time.Time{}
		if snap.Replica != nil && snap.Replica.IORunning != "Yes" {
			s.disconnectedSince = firstTime(s.disconnectedSince, at)
		} else {
			s.disconnectedSince = time.Time{}
		}
	} else {
		s.unusableSince = firstTime(s.unusableSince, at)
		if refused(&snap) {
			// Not known to be silent: it starts no presumed-down time, and
			// ends none (only a login does), or a program that comes and
			// goes on a dead master's port would keep it from ever counting.
			s.refusedAt = at
		} else {
			s.unreachableSince = firstTime(s.unreachableSince, at)
		}
	}
	if s.resolvedOK {
		m.derive(id, s, at, true)
	}
	if he.Backlog {
		return nil, true
	}
	return m.commit(id, s, nil), true
}

// ServerUUIDForm is s, lower-cased, when it has the form of a MySQL
// server uuid (8-4-4-4-12 hexadecimal digits); ok is false (and "" is
// returned) otherwise. An agent's report is untrusted text: only a uuid of
// this form is kept or compared.
func ServerUUIDForm(s string) (string, bool) {
	if len(s) != 36 {
		return "", false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return "", false
			}
			continue
		}
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F') {
			return "", false
		}
	}
	return strings.ToLower(s), true
}

// redactSnapshot is snap with MySQL's error texts censored (spec 5.12):
// they quote row data, which the panel neither stores (server_health,
// status_events, alerts) nor sends. The replica status is copied, not
// changed in place.
// The agent's forms of OpenNeedsRoot that carry a free cause (P392, P392e):
// the fixed words before the cause and all the fixed words after it.
var evidenceForms = []struct{ head, tail string }{
	{"server ini bekas replika (", "): datanya salinan master lain, jadi panel tidak boleh menjadikannya master atau membukanya untuk ditulis; " +
		"tidak ada yang diubah. Bila master lama itu masih dipakai aplikasi, jangan jadikan server ini master: dua server yang sama-sama ditulis menyimpan data yang berbeda. " +
		"Bila server ini memang akan menjadi master, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel"},
	{"agent tidak bisa memastikan server ini bukan bekas replika (", "), jadi panel tidak boleh menjadikannya master atau membukanya untuk ditulis; tidak ada yang diubah. " +
		"Bila ini hanya gangguan sesaat, ulangi langkah ini dari panel. " +
		"Bila server ini memang akan menjadi master dan tidak menerima replikasi dari master lain yang masih dipakai aplikasi, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel"},
}

// censorEvidence censors the quoted literals of an agent's evidence text
// (a MySQL error text may quote row data) in its cause only: the fixed words
// around the cause, the exit sentence above all, stay whole whatever quotes
// the cause holds, a stray one or one the agent's cut ended inside of. A text
// whose cause cannot be found is censored as a whole, which still keeps its
// exit sentence (redact.Quotes).
func censorEvidence(text string) string {
	for _, f := range evidenceForms {
		if !strings.HasPrefix(text, f.head) {
			continue
		}
		rest := text[len(f.head):]
		// Only at the very end: an early copy of the ending must not carry
		// what follows it past the censor (S2-5).
		cause, ok := strings.CutSuffix(rest, f.tail)
		if !ok {
			break
		}
		return f.head + redact.Quotes(cause) + f.tail
	}
	return redact.Quotes(text)
}

func redactSnapshot(snap proto.HealthSnapshot) proto.HealthSnapshot {
	snap.MySQLError = redact.Quotes(snap.MySQLError)
	if snap.OpenNeedsRoot != nil {
		text := censorEvidence(*snap.OpenNeedsRoot)
		snap.OpenNeedsRoot = &text
	}
	if snap.Replica != nil {
		rs := *snap.Replica
		rs.LastIOError = redact.Quotes(rs.LastIOError)
		rs.LastSQLError = redact.Quotes(rs.LastSQLError)
		snap.Replica = &rs
	}
	return snap
}

// unpinnedCount is the count of reports in a row whose role pin is not
// master, after snap: only a topology's master counts; the master pin, or
// a report that says nothing of the pins (an agent too old, or without
// pins), starts it again. A pin file the agent cannot trust (PinError, no
// RolePin) counts: such a master refuses every guarded command.
func unpinnedCount(n int, role string, snap *proto.HealthSnapshot) int {
	if role != store.RoleMaster || snap.RolePin == pinMaster || (snap.RolePin == "" && snap.PinError == "") {
		return 0
	}
	return n + 1
}

// pinMaster is the role pin of a master (proto.HealthSnapshot.RolePin).
const pinMaster = "master"

// pinQuarantined is the role pin of an old master.
const pinQuarantined = "quarantined"

func firstTime(cur, at time.Time) time.Time {
	if cur.IsZero() {
		return at
	}
	return cur
}

// resolve reads the server's role from the store: a master when a
// topology names it, then an old master when the server's role is
// quarantined (with a replica row or without: a rebuild running, or failed
// before its settle, spec 5.1), a replica when it has a replica row,
// otherwise not monitored. On error s keeps what it had. The caller holds
// mu.
//
// When a replica already resolved changes how it is judged (its state
// becomes ready or attention, or its paused flag flips: a job or a
// control just changed MySQL), the last report predates the change: the
// status judged before it is kept (awaitFresh) and a fresh report is
// fetched in the background, unless reportAt, the time of the report
// being ingested (zero otherwise), is already after the change.
func (m *Monitor) resolve(id int64, s *serverState, reportAt time.Time) error {
	topo, err := m.st.GetTopologyByMaster(id)
	switch {
	case err == nil:
		s.role, s.topoID, s.masterID, s.repState, s.repPaused = store.RoleMaster, topo.ID, id, "", false
		s.quarantinePending, s.gone = false, false
		s.resolvedOK, s.awaitFresh = true, time.Time{}
		return nil
	case !errors.Is(err, store.ErrNotFound):
		return err
	}
	srv, err := m.st.GetServer(id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	s.gone = err != nil
	if err == nil && srv.Role == store.RoleQuarantined {
		s.role, s.topoID, s.masterID, s.repState, s.repPaused = "", 0, 0, "", false
		s.quarantinePending = false
		if err := m.resolveQuarantined(id, s); err != nil {
			return err
		}
		s.resolvedOK, s.awaitFresh = true, time.Time{}
		return nil
	}
	rep, err := m.st.GetReplicaByServer(id)
	if errors.Is(err, store.ErrNotFound) {
		s.role, s.topoID, s.masterID, s.repState, s.repPaused = "", 0, 0, "", false
		s.quarantinePending = false
		s.resolvedOK, s.awaitFresh = true, time.Time{}
		return nil
	}
	if err != nil {
		return err
	}
	topo, err = m.st.GetTopology(rep.TopologyID)
	if err != nil {
		return err
	}
	changed := s.resolvedOK && s.role == store.RoleReplica && (rep.State != s.repState || rep.Paused != s.repPaused)
	s.role, s.topoID, s.masterID, s.repState, s.repPaused = store.RoleReplica, topo.ID, topo.MasterServerID, rep.State, rep.Paused
	s.quarantinePending = false
	s.resolvedOK = true
	switch {
	case !judgedState(rep.State):
		s.awaitFresh = time.Time{} // Belum siap whatever the reports say
	case changed:
		now := m.now()
		s.awaitFresh = now
		if reportAt.IsZero() || reportAt.Before(now) {
			m.fetchFreshLocked(id)
		}
	}
	return nil
}

// resolveQuarantined fills s for the old master id: its topology, if one
// still names it as the previous master (topoID stays 0 when none does:
// the topology promoted again), and whether its latest promotion still has
// its quarantine pending. The caller holds mu.
func (m *Monitor) resolveQuarantined(id int64, s *serverState) error {
	s.role = store.RoleQuarantined
	topo, err := m.st.GetTopologyByOldMaster(id)
	switch {
	case err == nil:
		s.topoID, s.masterID = topo.ID, topo.MasterServerID
	case !errors.Is(err, store.ErrNotFound):
		return err
	}
	p, err := m.st.PromotionByOldMaster(id)
	switch {
	case err == nil:
		s.quarantinePending = oldMasterState(p) == quarantineStatePending
		s.quarantinedAt = oldMasterTriedAt(p)
		s.promotion = p
	case !errors.Is(err, store.ErrNotFound):
		return err
	}
	return nil
}

// judgedState reports whether a replica in state is judged by its reports
// (DeriveReplica); in any other state it is Belum siap.
func judgedState(state string) bool { return state == replicaReady || state == replicaAttention }

// freshBound is how long a replica's status waits for a report taken
// after a change in the store before the usual rules take over: two agent
// checks, at least minFreshBound and at most maxFreshBound (so a long
// check interval does not keep a stale status for hours). The caller
// holds mu.
func (m *Monitor) freshBound() time.Duration {
	return min(max(minFreshBound, 2*m.settings.CheckEvery), maxFreshBound)
}

const (
	minFreshBound = time.Minute
	maxFreshBound = 10 * time.Minute
)

// heldThrough reports whether a status with code replaces a held one: the
// agent's own condition (offline, too old, MySQL not answering, connected
// again and not reported yet) is judged as usual while a replica waits for
// a fresh report.
func heldThrough(code string) bool {
	return code == StatusAgentOffline || code == StatusUnreachable || code == StatusRefused || code == StatusNeedsUpgrade ||
		code == StatusAwaitingReport
}

// offlineStatus reports whether st comes from the agent's absence: Agent
// offline, or a master presumed down because its agent is away.
func offlineStatus(st Status) bool {
	return st.Code == StatusAgentOffline || (st.Code == StatusDown && strings.HasPrefix(st.Detail, downAgentOffline))
}

// storeDecided reports whether code comes from the store's state, not
// from the agent's reports; waiting for a report does not change it.
func storeDecided(code string) bool {
	return code == StatusNotReady || code == StatusNeedsRepoint || code == StatusNeedsRebuild
}

// awaitingReport reports whether s, its agent connected (online), still
// waits for its first live report since it connected again; the wait ends
// after StaleAfter, as long as any report may be late. The caller holds
// mu.
func (m *Monitor) awaitingReport(s *serverState, online bool, now time.Time) bool {
	if s.awaitingSince.IsZero() || !online || s.needsUpgrade {
		return false
	}
	if now.Sub(s.awaitingSince) > m.settings.StaleAfter {
		s.awaitingSince = time.Time{}
		return false
	}
	return true
}

// awaitingStatus is the status of a server whose agent connected again
// and has not reported since.
func awaitingStatus() Status {
	return Status{Code: StatusAwaitingReport, Severity: SevNeutral,
		Detail: "Agent tersambung lagi; menunggu laporan pertamanya"}
}

// derive computes the status of a resolved server at now and records a
// change; fromReport means a report taken at now is being ingested, so
// the agent was online then. The caller holds mu.
func (m *Monitor) derive(id int64, s *serverState, now time.Time, fromReport bool) {
	switch s.role {
	case "":
		if s.status != (Status{}) {
			s.status, s.since, s.dirty = Status{}, time.Time{}, true
		}
		return
	case store.RoleQuarantined:
		m.apply(id, s, m.quarantinedStatus(id, s, now, fromReport), now)
		return
	}
	online := s.online || fromReport
	if online && s.snap == nil && !s.needsUpgrade {
		// Connected, first report not here yet: waiting once it went
		// Agent offline, and Agent offline again when it stays silent
		// longer than a report may be late.
		connectedAt := s.awaitingSince
		switch {
		case m.awaitingReport(s, online, now):
			m.apply(id, s, awaitingStatus(), now)
		case s.status.Code == StatusAwaitingReport || (offlineStatus(s.status) && !connectedAt.IsZero()):
			m.apply(id, s, Status{Code: StatusAgentOffline, Severity: SeverityOf(StatusAgentOffline),
				Detail: "Agent tersambung tetapi belum mengirim laporan"}, now)
		}
		return
	}
	var offlineSince time.Time
	if !online {
		offlineSince = s.offlineSince
	}
	held := false
	if !s.awaitFresh.IsZero() {
		switch {
		case !s.receivedAt.Before(s.awaitFresh) || now.Sub(s.awaitFresh) > m.freshBound():
			s.awaitFresh = time.Time{}
		case s.status.Code != "":
			// The last report predates the change: judging it now would
			// read the old MySQL state with the new store state (a false
			// "Berhenti" right after Start replika or a resync). Only the
			// agent's own condition is judged (heldThrough).
			held = true
		}
	}
	th := m.settings.Thresholds
	var st Status
	switch s.role {
	case store.RoleMaster:
		st = DeriveMaster(MasterInput{
			AgentOnline: online, OfflineSince: offlineSince, ReceivedAt: m.staleBase(s, now),
			NeedsUpgrade: s.needsUpgrade, Snap: s.snap, UnreachableSince: s.unreachableSince,
			UnusableSince: s.unusableSince, Refused: !s.refusedAt.IsZero(),
			ReplicasDisconnected: m.replicasDisconnected(s.topoID, now), Now: now,
		}, th)
	case store.RoleReplica:
		masterGTID := ""
		ms := m.servers[s.masterID]
		if ms != nil && ms.snap != nil && ms.snap.MySQLOK {
			masterGTID = ms.snap.GTIDExecuted
		}
		// Agents report GTID movement only with their summaries, so the
		// gap clock moves only when the replica's report is at least as
		// new as the master's it is compared with; a backlog report is
		// never compared.
		if !held && masterGTID != "" && !s.snapBacklog && !s.receivedAt.Before(ms.receivedAt) &&
			s.snap != nil && s.snap.MySQLOK && s.snap.Replica != nil {
			rs := s.snap.Replica
			if GTIDGap(masterGTID, joinGTIDSets(rs.RetrievedGTID, rs.ExecutedGTID)) > 0 {
				s.gapSince = firstTime(s.gapSince, now)
			} else {
				s.gapSince = time.Time{}
			}
		}
		promoteRunning := false
		if s.snap != nil && s.snap.Replica != nil && s.snap.Replica.IORunning == "No" {
			promoteRunning = m.promoteRelayStepRunning(s.topoID, id, now)
		}
		st = DeriveReplica(ReplicaInput{
			State: s.repState, Paused: s.repPaused, AgentOnline: online, OfflineSince: offlineSince,
			ReceivedAt: m.staleBase(s, now), NeedsUpgrade: s.needsUpgrade, Snap: s.snap,
			MasterGTIDExecuted: masterGTID, GapSince: s.gapSince, DisconnectedSince: s.disconnectedSince, PromoteRunning: promoteRunning,
			AlreadyStopped: s.status.Code == StatusStoppedOutside, Now: now,
		}, th)
	}
	// Connected again after Agent offline: the report before says nothing
	// of now (spec 5.12), so wait for a live one.
	if m.awaitingReport(s, online, now) && !storeDecided(st.Code) {
		st = awaitingStatus()
	}
	if held && !heldThrough(st.Code) {
		return
	}
	m.apply(id, s, st, now)
}

// staleBase is the report time the staleness check measures from: the
// report's own, except that a report loaded at startup counts from
// startup until its grace ends. The caller holds mu.
func (m *Monitor) staleBase(s *serverState, now time.Time) time.Time {
	if now.Before(s.graceUntil) && s.receivedAt.Before(m.startedAt) {
		return m.startedAt
	}
	return s.receivedAt
}

// replicasDisconnected counts the topology's replicas whose agent is
// online, whose last report is not stale, and which shows the IO thread
// not running. The caller holds mu.
func (m *Monitor) replicasDisconnected(topoID int64, now time.Time) int {
	reps, err := m.st.ListReplicas(topoID)
	if err != nil {
		m.log.Warn("monitor: list replicas", "topology_id", topoID, "err", err)
		return 0
	}
	n := 0
	for _, rep := range reps {
		rs := m.servers[rep.ServerID]
		if rs == nil || !rs.online || rs.snap == nil || now.Sub(m.staleBase(rs, now)) > m.settings.StaleAfter {
			continue
		}
		if rs.role == store.RoleQuarantined {
			continue // an old master's row (its rebuild) is no replica that lost the master
		}
		if rs.snap.MySQLOK && rs.snap.Replica != nil && rs.snap.Replica.IORunning != "Yes" {
			n++
		}
	}
	return n
}

// apply makes st the server's status, writing a status event when the
// code changes and a lock event when a judged replica's lock flips. The
// caller holds mu.
func (m *Monitor) apply(id int64, s *serverState, st Status, now time.Time) {
	old := s.status
	if st.Code != old.Code {
		m.addEvent(id, s, now, kindStatus, old.Code, st.Code, eventDetail(st))
		s.since = now
		s.dirty = true
	}
	if st.Severity != old.Severity || st.LockLost != old.LockLost || st.LockLostReadOnly != old.LockLostReadOnly {
		s.dirty = true
	}
	if s.role == store.RoleReplica && lockJudged(st.Code) && st.LockLost != s.lockLost {
		detail := "Kunci kembali"
		if st.LockLost {
			detail = "Kunci terlepas"
		}
		m.addEvent(id, s, now, kindLock, "", "", detail)
		s.lockLost = st.LockLost
		s.dirty = true
	}
	s.status = st
}

// eventDetail is the detail of a status event: the status's own detail,
// except MySQL's raw error text, which stays out of the timeline (it may
// name users and hosts, and the timeline feeds notifications).
func eventDetail(st Status) string {
	if st.Code == StatusUnreachable {
		return "MySQL tidak menjawab"
	}
	return st.Detail
}

// lockJudged reports whether DeriveReplica looked at the lock to reach
// code: the replica was ready, its agent current and MySQL answering.
func lockJudged(code string) bool {
	switch code {
	case StatusNotReady, StatusAgentOffline, StatusNeedsUpgrade, StatusUnreachable, StatusRefused, StatusAwaitingReport:
		return false
	}
	return true
}

// snapshotEvents records restarts and threshold crossings of disk and
// connections against the previous readings, and moves the baselines to
// snap; with record false it only sets the baselines. The caller holds mu.
func (m *Monitor) snapshotEvents(id int64, s *serverState, snap *proto.HealthSnapshot, at time.Time, record bool) {
	th := m.settings.Thresholds
	if snap.MySQLOK {
		if record && s.lastUptime >= 0 && snap.UptimeSec < s.lastUptime {
			m.addEvent(id, s, at, kindRestart, "", "", "MySQL dimulai ulang")
		}
		s.lastUptime = snap.UptimeSec
		if pct, ok := connPercent(snap); ok {
			lvl := 0
			if pct >= th.ConnPct {
				lvl = 1
			}
			if record && s.connLevel >= 0 && lvl != s.connLevel {
				m.addEvent(id, s, at, kindConnections, "", "", fmt.Sprintf("Koneksi MySQL %d%% dari batas", pct))
			}
			s.connLevel = lvl
		}
	}
	if pct, ok := DiskPercent(snap); ok {
		lvl := 0
		switch {
		case pct >= th.DiskCrit:
			lvl = 2
		case pct >= th.DiskWarn:
			lvl = 1
		}
		if record && s.diskLevel >= 0 && lvl != s.diskLevel {
			m.addEvent(id, s, at, kindDisk, "", "", fmt.Sprintf("Disk data terpakai %d%%", pct))
		}
		s.diskLevel = lvl
	}
}

// agentEvent records an agent connection event (connected or dropped)
// within the limit of maxStatusEvents per statusEventsWindow: the first
// one over it records P37, the others are skipped. Only the record is
// limited: the caller sets online and offlineSince whatever happens here,
// and the status and the alerts are judged from those, never from the
// events. A window starts at the first event after the last window
// ended; the clock set back before a window's start starts a new one at
// once. The caller holds mu.
func (m *Monitor) agentEvent(id int64, s *serverState, at time.Time, detail string) {
	if s.agentEventsFrom.IsZero() || at.Before(s.agentEventsFrom) || !at.Before(s.agentEventsFrom.Add(statusEventsWindow)) {
		s.agentEventsFrom, s.agentEventsN = at, 0
	}
	s.agentEventsN = min(s.agentEventsN+1, maxStatusEvents+2)
	switch s.agentEventsN {
	case maxStatusEvents + 1:
		end := s.agentEventsFrom.Add(statusEventsWindow).Local().Format("15:04")
		m.addEvent(id, s, at, kindAgent, "", "", fmt.Sprintf(textStatusEventsCut, end))
	case maxStatusEvents + 2:
		// skipped
	default:
		m.addEvent(id, s, at, kindAgent, "", "", detail)
	}
}

// addEvent writes a status_events row; a failure is logged. The caller
// holds mu.
func (m *Monitor) addEvent(id int64, s *serverState, at time.Time, kind, from, to, detail string) {
	if _, err := m.st.AddStatusEvent(store.StatusEvent{ServerID: id, TopologyID: s.topoID, TS: at,
		Kind: kind, FromStatus: from, ToStatus: to, Detail: detail}); err != nil {
		m.log.Warn("record status event", "server_id", id, "kind", kind, "err", err)
	}
}

// commit persists a dirty state as the server's health row and appends
// its health_update to ups. The caller holds mu.
func (m *Monitor) commit(id int64, s *serverState, ups []healthUpdate) []healthUpdate {
	if !s.dirty {
		return ups
	}
	s.dirty = false
	m.storeHealth(id, s)
	return append(ups, healthUpdate{id: id, status: s.status.Code, severity: s.status.Severity})
}

// storeHealth writes s as the server's health row (when it holds a report
// or a status); a failure is logged. The caller holds mu.
func (m *Monitor) storeHealth(id int64, s *serverState) {
	if s.snap == nil && s.status.Code == "" {
		return
	}
	h := store.Health{ServerID: id, ReceivedAt: s.receivedAt, Status: s.status.Code,
		StatusSince: s.since, LockOK: !s.lockLost}
	if s.snap != nil {
		b, err := json.Marshal(s.snap)
		if err == nil {
			h.SnapshotJSON = string(b)
		}
		h.AgentVersion = s.snap.AgentVersion
	}
	h.ServerUUID = s.lastUUID
	if err := m.st.SetHealth(h); err != nil {
		m.log.Warn("store server health", "server_id", id, "err", err)
	}
}

// forgetBackup drops the backup state from the server's last report: the
// snapshot is replaced by a copy without it (a stored snapshot is never
// modified: views handed out may hold it), and the stored health row is
// rewritten so a panel restart does not bring it back. Nothing else
// changes; alerts are not judged here (unknown neither opens nor closes
// backup_stale). A backup state whose generation is keepGen (not "") is
// kept: it is about the folder setting stored now (ruling R100).
func (m *Monitor) forgetBackup(id int64, keepGen string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.servers[id]
	if !ok || s.snap == nil || s.snap.Backup == nil {
		return
	}
	if keepGen != "" && s.snap.Backup.Gen == keepGen {
		return
	}
	snap := *s.snap
	snap.Backup = nil
	s.snap = &snap
	// A state not yet committed (a backlog batch) is written whole at its
	// commit, which now carries the copy; the row is rewritten here only
	// for a committed state.
	if !s.dirty {
		m.storeHealth(id, s)
	}
}

// promoteRelayStepRunning reports whether serverID is the candidate of a
// promote job of the topology that is Running (not queued, not waiting for
// a decision) at the step that sends mysql.promote, which started less than
// relayWaitBound + relayMargin ago. A read that fails, or a job whose
// parameters cannot be read, is not a yes: the receiver then reads as it
// would without a job.
func (m *Monitor) promoteRelayStepRunning(topoID, serverID int64, now time.Time) bool {
	if m.jobsFault != nil && m.jobsFault() != nil {
		return false
	}
	job, busy, err := m.st.ActiveJobForTopology(topoID, "promote_planned", "promote_emergency")
	if err != nil || !busy || job.Status != store.JobRunning {
		return false
	}
	var p struct {
		Candidate int64 `json:"candidate_server_id"`
	}
	if json.Unmarshal([]byte(job.ParamsJSON), &p) != nil || p.Candidate != serverID {
		return false
	}
	_, steps, err := m.st.GetJob(job.ID)
	if err != nil {
		return false
	}
	for _, st := range steps {
		if st.Idx == job.CurrentStep && st.Name == stepNewMaster && st.Status == store.StepRunning && st.StartedAt != nil {
			return now.Sub(*st.StartedAt) <= relayWaitBound+relayMargin
		}
	}
	return false
}
