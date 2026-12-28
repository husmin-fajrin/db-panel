// Package monitor derives the status shown for each server from its latest
// health report. This file holds only pure functions; the stateful part
// (last reports, change detection) lives next to it.
package monitor

import (
	"fmt"
	"strings"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Status codes. They are also the text the UI shows.
const (
	StatusNotReady     = "Belum siap"
	StatusAgentOffline = "Agent offline"
	StatusNeedsUpgrade = "Agent perlu dimutakhirkan"
	StatusUnreachable  = "Tidak terjangkau"
	// StatusRefused: the agent did not log in to the program that answers
	// MySQL's stored address (proto.HealthSnapshot.MySQLRefused). MySQL may
	// be up or down: it is never read as either.
	StatusRefused = "Agent tidak masuk ke MySQL"
	StatusStopped = "Berhenti"
	// StatusHeld: the agent holds this replica's replication after a
	// promote that did not finish (design item 2, P134); it takes the place
	// of Berhenti and Berhenti (di luar panel) while its report says so.
	StatusHeld   = "Ditahan sesudah promote batal"
	StatusPaused = "Dihentikan"
	// StatusStoppedOutside: stopped without the panel's doing.
	StatusStoppedOutside = "Berhenti (di luar panel)"
	StatusDisconnected   = "Terputus"
	StatusLagging        = "Ketinggalan"
	StatusSynced         = "Sinkron"
	StatusDown           = "Diduga tumbang"
	StatusLocked         = "Terkunci"
	StatusHealthy        = "Sehat"
	// After a promotion (spec 5.4, 5.6): the old master, held out of
	// service, and the other replicas still to be moved to the new master.
	StatusQuarantined  = "Master lama (dikarantina)"
	StatusNeedsRepoint = "Perlu diarahkan ulang"
	StatusNeedsRebuild = "Perlu dibangun ulang"
	// StatusAwaitingReport: the agent connected again after its server
	// went Agent offline, and no live report has arrived since (spec
	// 5.12); neutral, nothing is judged from the report before.
	StatusAwaitingReport = "Menunggu laporan pertama"
)

type Severity int

const (
	SevOK Severity = iota
	SevWarn
	SevCrit
	SevNeutral // grey: nothing to judge yet
)

// SeverityOf is the usual severity of a status code. Terputus is SevWarn
// here; DeriveReplica raises it to SevCrit after Thresholds.DisconnectAlert.
func SeverityOf(code string) Severity {
	switch code {
	case StatusAgentOffline, StatusUnreachable, StatusStopped, StatusStoppedOutside, StatusHeld, StatusDown, StatusLocked, StatusRefused,
		StatusNeedsRebuild:
		return SevCrit
	case StatusPaused, StatusDisconnected, StatusLagging, StatusNeedsRepoint:
		return SevWarn
	case StatusSynced, StatusHealthy:
		return SevOK
	}
	return SevNeutral
}

type Status struct {
	Code     string
	Severity Severity
	Detail   string
	// LockLost: a replica that can take writes (not both read_only and
	// super_read_only ON). Shown next to any status.
	LockLost bool
	// LockLostReadOnly: LockLost with read_only ON (super_read_only OFF):
	// only accounts with SUPER can write (P48, P49 word it).
	LockLostReadOnly bool
	LagSec           *int64
	// HeldSince: the agent holds this replica's replication since this time
	// (its report's HeldSince); zero when not held, and zero when the
	// report's role pin reads quarantined: there the hold is not enforced
	// and the status is the one the report would have without it (R117/R2).
	HeldSince time.Time
	// GTIDGap: transactions of the master that the replica has not received.
	GTIDGap int
	// GTIDGapKnown: GTIDGap was computed (a judged replica whose MySQL
	// answered, against a known master GTID set); a zero GTIDGap means
	// nothing missing only then.
	GTIDGapKnown bool
}

type Thresholds struct {
	Lag             time.Duration // seconds_behind (or a GTID gap) from which a replica lags
	DisconnectAlert time.Duration // Terputus turns critical after this
	DownAfter       time.Duration // a silent master is "Diduga tumbang" after this
	StaleAfter      time.Duration // a report older than this counts as agent offline
	DiskWarn        int           // percent used
	DiskCrit        int
	ConnPct         int
}

// Replica lifecycle states of store.Replica.State that the monitor judges.
// Kept as literals so this package does not depend on the store.
const (
	replicaReady        = "ready"
	replicaAttention    = "attention"
	replicaNeedsRepoint = "needs_repoint"
	replicaFailed       = "failed"
	replicaNeedsRebuild = "needs_rebuild"
)

// detailHeld is the detail of StatusHeld (P231). The page's own sentence
// (P134) says since when and the way out.
const detailHeld = "Replikasi ditahan agent sesudah promote yang dibatalkan; jalan keluarnya ada di halaman replika di panel"

// detailRefused (P499) is the detail of StatusRefused. It holds for both of
// the agent's refusals (P491, P492) and claims nothing about MySQL.
const detailRefused = "Agent tidak masuk ke MySQL karena port MySQL yang tersimpan dijawab program yang bukan MySQL atau yang pemiliknya " +
	"tidak bisa dipastikan. Panel jadi tidak tahu apakah MySQL server ini hidup atau mati."

// detailDownAfterRefusal is P509: the detail of StatusDown when the port was
// refused as well since the last login: how long the agent has not logged in,
// and the replicas.
const detailDownAfterRefusal = "Diduga tumbang (MySQL tidak menjawab): agent tidak bisa masuk ke MySQL %s; portnya sempat dijawab program lain, dan sekarang tidak menjawab%s"

// downAgentOffline starts the detail of a master presumed down because its
// agent is offline (the alternative is MySQL not answering).
const downAgentOffline = "Diduga tumbang (agent offline)"

// offlineGrace is how long the hub may report an agent offline before the
// status becomes Agent offline.
const offlineGrace = 30 * time.Second

type ReplicaInput struct {
	State        string // store.Replica.State
	Paused       bool   // stopped through the panel
	AgentOnline  bool
	OfflineSince time.Time
	ReceivedAt   time.Time // when the last report arrived; zero when none yet
	NeedsUpgrade bool
	Snap         *proto.HealthSnapshot
	// MasterGTIDExecuted is the master's gtid_executed in its last report.
	MasterGTIDExecuted string
	// GapSince is when the GTID gap became non-zero; zero when unknown.
	GapSince time.Time
	// DisconnectedSince is when the IO thread stopped being connected; zero
	// when unknown (then Terputus never turns critical).
	DisconnectedSince time.Time
	// PromoteRunning: this replica is the candidate of a promote job whose
	// relay-log step is running now (promoteRelayStepRunning); that step
	// stops only the candidate's IO thread.
	PromoteRunning bool
	// AlreadyStopped: the replica was already judged Berhenti (di luar
	// panel); the confirmation window does not start again, so a stop that
	// stands does not flap.
	AlreadyStopped bool
	Now            time.Time
}

// ioStopConfirm is how long a receiver read as No with no error is judged
// a transient before it reads as stopped from outside: four reports at the
// default 15 s. On the real MySQL 8.0.46 no such state shows after START
// REPLICA or a restart (replication is already running when the server
// first answers), so the only transient is a panel job's own IO-only step.
const ioStopConfirm = time.Minute

// The relay-log step of a promote is bounded by the agent's
// WAIT_FOR_EXECUTED_GTID_SET timeout (relayWaitSec, 600 s). A receiver
// read as stopped is masked at most relayWaitBound + relayMargin after the
// start of the step "Jadikan master baru" (the panel records the step's
// start, not its progress); the margin covers the steps the agent runs
// around the wait and the report interval.
const (
	relayWaitBound = 600 * time.Second
	relayMargin    = 2 * time.Minute
	// stepNewMaster is the title of the job step that sends mysql.promote
	// (orchestrator.stepPromoteNewMaster; the monitor cannot import it).
	stepNewMaster = "Jadikan master baru"
)

type MasterInput struct {
	AgentOnline  bool
	OfflineSince time.Time
	ReceivedAt   time.Time
	NeedsUpgrade bool
	Snap         *proto.HealthSnapshot
	// UnreachableSince is when MySQL stopped answering; zero when unknown
	// (then the master is not yet presumed down).
	UnreachableSince time.Time
	// Refused: the agent refused the port at least once since its last login,
	// UnusableSince ago or later: the time without a login was not all
	// silence.
	Refused              bool
	UnusableSince        time.Time
	ReplicasDisconnected int // replicas of the topology whose IO thread is not Yes
	Now                  time.Time
}

func DeriveReplica(in ReplicaInput, th Thresholds) Status {
	var st Status
	snap := in.Snap
	usable := snap != nil && snap.MySQLOK
	set := func(code, detail string) Status {
		st.Code, st.Detail, st.Severity = code, detail, SeverityOf(code)
		return st
	}

	// After a promotion the store's state is the status, whatever the
	// agent reports: the replica still follows the old master, and an
	// absent agent is what a repoint waits for.
	switch in.State {
	case replicaNeedsRepoint:
		return set(StatusNeedsRepoint, "Perlu diarahkan ulang ke master baru; akan dilakukan saat tersambung"+offlineNote(in, th))
	case replicaNeedsRebuild:
		return set(StatusNeedsRebuild, "Perlu dibangun ulang: replika ini punya transaksi yang tidak ada di master baru"+
			offlineNote(in, th))
	case replicaReady, replicaAttention:
	default:
		// A refused Resync marks the row failed, and the agent's hold
		// still stands (P188, P236): the report is judged as for a ready
		// row, so a held replica reads Ditahan. Any other failed or
		// unfinished row, and a hold the agent does not enforce
		// (quarantined pin), stays "Belum siap".
		if !(in.State == replicaFailed && snap != nil && snap.MySQLOK && snap.HeldSince > 0 && snap.RolePin != "quarantined") {
			return set(StatusNotReady, "Replika belum siap dipantau")
		}
	}
	if detail, off := agentOffline(in.AgentOnline, in.OfflineSince, in.ReceivedAt, in.Now, th.StaleAfter); off {
		return set(StatusAgentOffline, detail)
	}
	if in.NeedsUpgrade {
		return set(StatusNeedsUpgrade, "Versi agent perlu dimutakhirkan untuk pemantauan")
	}
	if refused(snap) {
		return set(StatusRefused, detailRefused)
	}
	if !usable {
		detail := "MySQL tidak menjawab"
		if snap != nil && snap.MySQLError != "" {
			detail = snap.MySQLError
		}
		return set(StatusUnreachable, detail)
	}

	// Only a replica that is judged (ready/attention, agent up and current,
	// MySQL answering) carries these; a replica being created or resynced
	// has no lock to lose yet. The lock holds only while both flags are ON.
	st.LockLost = !NoWrites(snap.ReadOnly, snap.SuperReadOnly)
	st.LockLostReadOnly = st.LockLost && snap.ReadOnly
	// The agent's hold (D3) counts only where the agent enforces it: a
	// quarantined pin does not (R117/R2), so there the report reads as it
	// would without HeldSince.
	held := snap.HeldSince > 0 && snap.RolePin != "quarantined"
	if held {
		st.HeldSince = time.Unix(snap.HeldSince, 0)
	}
	// stoppedOrHeld is Berhenti or Berhenti (di luar panel) as the report reads;
	// a held replica reads Ditahan instead, and its alert stays the
	// replica_stopped one (stopped in alerts.go counts it).
	stoppedOrHeld := func(code, detail string) Status {
		if held {
			return set(StatusHeld, detailHeld)
		}
		return set(code, detail)
	}
	rs := snap.Replica
	if rs == nil {
		// MySQL answered, but no replication source is configured.
		return stoppedOrHeld(StatusStoppedOutside, "konfigurasi replikasi tidak ditemukan di MySQL")
	}
	st.LagSec = rs.SecondsBehind
	// A transaction the replica applied was received once, so the executed
	// set counts as received too.
	st.GTIDGap = GTIDGap(in.MasterGTIDExecuted, joinGTIDSets(rs.RetrievedGTID, rs.ExecutedGTID))
	st.GTIDGapKnown = in.MasterGTIDExecuted != ""
	hasErrno := rs.LastSQLErrno != 0 || rs.LastIOErrno != 0
	if rs.SQLRunning == "No" || (rs.IORunning == "No" && rs.LastIOErrno != 0) {
		switch {
		case hasErrno:
			return stoppedOrHeld(StatusStopped, fmt.Sprintf("Replikasi berhenti karena error %d", firstNonZero(rs.LastSQLErrno, rs.LastIOErrno)))
		case in.Paused:
			return set(StatusPaused, "Replikasi dihentikan lewat panel")
		default:
			return stoppedOrHeld(StatusStoppedOutside, "Replikasi berhenti tanpa lewat panel")
		}
	}
	if rs.IORunning == "No" && in.Paused {
		// IO thread stopped through the panel, no error (spec 5.2: Dihentikan).
		return set(StatusPaused, "Replikasi dihentikan lewat panel")
	}
	if rs.IORunning == "No" {
		// A receiver shown as No with no error is stopped: MySQL retries a
		// lost connection with the thread shown as Connecting, and does not
		// start a stopped IO thread again by itself. Not paused through the
		// panel (that case returned above), so it was stopped from outside.
		//
		// A panel job's own IO-only step (a promote's relay-log step) reads
		// the same while it runs, so for the first ioStopConfirm of reports,
		// and while this replica's relay-log step runs, the status
		// is Terputus with a detail that claims nothing about a reconnect.
		// A held replica is the agent's own condition and does not wait.
		if !held && !in.AlreadyStopped &&
			(in.PromoteRunning || in.DisconnectedSince.IsZero() || in.Now.Sub(in.DisconnectedSince) < ioStopConfirm) {
			return set(StatusDisconnected, "Penerima replikasi (thread IO) belum berjalan; diperiksa lagi")
		}
		return stoppedOrHeld(StatusStoppedOutside, "Penerima replikasi (thread IO) berhenti tanpa lewat panel")
	}
	if rs.IORunning == "Connecting" {
		detail := "Terputus"
		if !in.DisconnectedSince.IsZero() {
			detail += " " + formatDuration(in.Now.Sub(in.DisconnectedSince))
		}
		detail += "; MySQL akan menyambung sendiri"
		set(StatusDisconnected, detail)
		if !in.DisconnectedSince.IsZero() && in.Now.Sub(in.DisconnectedSince) >= th.DisconnectAlert {
			st.Severity = SevCrit
		}
		return st
	}

	switch {
	case rs.SecondsBehind != nil && time.Duration(*rs.SecondsBehind)*time.Second >= th.Lag:
		return set(StatusLagging, fmt.Sprintf("Tertinggal %d detik", *rs.SecondsBehind))
	case rs.SecondsBehind == nil && rs.SQLRunning == "Yes" && rs.IORunning == "Yes":
		return set(StatusLagging, "Tertinggal; jeda belum bisa diukur")
	case st.GTIDGap > 0 && !in.GapSince.IsZero() && in.Now.Sub(in.GapSince) >= th.Lag:
		return set(StatusLagging, fmt.Sprintf("Tertinggal %d transaksi selama %s", st.GTIDGap, formatDuration(in.Now.Sub(in.GapSince))))
	}
	return set(StatusSynced, "Replikasi berjalan dan mengikuti master")
}

func DeriveMaster(in MasterInput, th Thresholds) Status {
	var st Status
	set := func(code, detail string) Status {
		st.Code, st.Detail, st.Severity = code, detail, SeverityOf(code)
		return st
	}
	lost := func(n int) string {
		if n <= 0 {
			return ""
		}
		return fmt.Sprintf(" dan %d replika kehilangan koneksi", n)
	}

	if detail, off := agentOffline(in.AgentOnline, in.OfflineSince, in.ReceivedAt, in.Now, th.StaleAfter); off {
		since := in.OfflineSince
		if in.AgentOnline { // silent rather than disconnected
			since = in.ReceivedAt
		}
		if !since.IsZero() && in.Now.Sub(since) >= th.DownAfter {
			return set(StatusDown, fmt.Sprintf("%s: agent tidak terhubung %s%s", downAgentOffline,
				formatDuration(in.Now.Sub(since)), lost(in.ReplicasDisconnected)))
		}
		return set(StatusAgentOffline, detail)
	}
	if in.NeedsUpgrade {
		return set(StatusNeedsUpgrade, "Versi agent perlu dimutakhirkan untuk pemantauan")
	}
	if refused(in.Snap) {
		return set(StatusRefused, detailRefused)
	}
	if in.Snap == nil || !in.Snap.MySQLOK {
		if !in.UnreachableSince.IsZero() && in.Now.Sub(in.UnreachableSince) >= th.DownAfter {
			if in.Refused {
				return set(StatusDown, fmt.Sprintf(detailDownAfterRefusal,
					formatDuration(in.Now.Sub(in.UnusableSince)), lost(in.ReplicasDisconnected)))
			}
			return set(StatusDown, fmt.Sprintf("Diduga tumbang (MySQL tidak menjawab): MySQL tidak menjawab %s%s",
				formatDuration(in.Now.Sub(in.UnreachableSince)), lost(in.ReplicasDisconnected)))
		}
		detail := "MySQL tidak menjawab"
		if in.Snap != nil && in.Snap.MySQLError != "" {
			detail = in.Snap.MySQLError
		}
		return set(StatusUnreachable, detail)
	}
	// Both MySQL read-only flags count (spec 5.4): read_only alone refuses
	// every application write without SUPER (ERROR 1290). super_read_only
	// ON with read_only OFF (left by an older agent's unlock after a
	// restart) also reads as locked, so the page offers "Buka kunci master",
	// which stores both OFF; its text claims nothing about writes.
	switch {
	case in.Snap.SuperReadOnly && in.Snap.ReadOnly:
		return set(StatusLocked, "Master dikunci (super_read_only aktif); aplikasi tidak bisa menulis")
	case in.Snap.SuperReadOnly:
		return set(StatusLocked, "Pengaturan hanya-baca MySQL master ini tidak sejalan: super_read_only ON tetapi read_only OFF. "+
			"Tekan Buka kunci master untuk membereskannya.")
	case in.Snap.ReadOnly:
		return set(StatusLocked, "Master dikunci (read_only aktif, super_read_only mati): akun aplikasi tanpa hak SUPER tidak bisa menulis")
	}
	return set(StatusHealthy, "Master menjawab dan bisa ditulisi")
}

// refused reports whether snap says the agent did not log in to the program
// on MySQL's address: whether MySQL answers is then not known.
func refused(snap *proto.HealthSnapshot) bool {
	return snap != nil && !snap.MySQLOK && snap.MySQLRefused
}

// NoWrites reports whether MySQL refuses writes from every account: both
// read_only and super_read_only ON. Anything else may take writes from
// someone: read_only ON alone lets accounts with SUPER or CONNECTION_ADMIN
// write, and read_only OFF with super_read_only ON (left by a restart)
// takes writes from every account. It is the panel's one meaning of "this
// server cannot take writes".
func NoWrites(readOnly, superReadOnly bool) bool { return readOnly && superReadOnly }

// offlineNote tells, on a status the store's state decides, that the
// agent is away (why a repoint has not happened yet); "" when it is not.
func offlineNote(in ReplicaInput, th Thresholds) string {
	if _, off := agentOffline(in.AgentOnline, in.OfflineSince, in.ReceivedAt, in.Now, th.StaleAfter); !off {
		return ""
	}
	switch {
	case !in.AgentOnline && !in.OfflineSince.IsZero():
		return " (agent offline sejak " + formatDuration(in.Now.Sub(in.OfflineSince)) + " lalu)"
	case in.AgentOnline && !in.ReceivedAt.IsZero():
		return " (agent tidak melapor sejak " + formatDuration(in.Now.Sub(in.ReceivedAt)) + " lalu)"
	}
	return " (agent offline)"
}

// DeriveQuarantined is the status of an old master after a promotion
// (servers.role quarantined): it comes from the store, not from the
// agent's reports. pending: the quarantine was not delivered yet (its
// agent was unreachable or refused it), which needs care before MySQL there starts.
func DeriveQuarantined(pending bool) Status {
	if pending {
		return Status{Code: StatusQuarantined, Severity: SevWarn,
			// P808.
			Detail: "Master lama setelah promote, tetapi belum dikarantina karena agent-nya belum terjangkau atau menolak " +
				"karantina; pastikan tidak ada aplikasi yang menulis ke sini"}
	}
	return Status{Code: StatusQuarantined, Severity: SevNeutral,
		Detail: "Master lama setelah promote; dikarantina (hanya-baca) agar aplikasi tidak menulis ke sini"}
}

// agentOffline reports whether the agent counts as offline: the hub has
// seen it gone for over offlineGrace, or its last report is older than
// staleAfter (a zero ReceivedAt means no report yet, not a stale one).
func agentOffline(online bool, offlineSince, receivedAt, now time.Time, staleAfter time.Duration) (detail string, off bool) {
	if !online && (offlineSince.IsZero() || now.Sub(offlineSince) >= offlineGrace) {
		if offlineSince.IsZero() {
			return "Agent tidak terhubung", true
		}
		return "Agent tidak terhubung " + formatDuration(now.Sub(offlineSince)), true
	}
	if staleAfter > 0 && !receivedAt.IsZero() && now.Sub(receivedAt) > staleAfter {
		return "Laporan terakhir dari agent " + formatDuration(now.Sub(receivedAt)) + " lalu", true
	}
	return "", false
}

// formatDuration words a duration for people: minutes from 60 s, else seconds.
func formatDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d >= time.Minute {
		return fmt.Sprintf("%d menit", int(d/time.Minute))
	}
	return fmt.Sprintf("%d detik", int(d/time.Second))
}

func firstNonZero(a, b int) int {
	if a != 0 {
		return a
	}
	return b
}

// joinGTIDSets concatenates GTID sets; parsing merges equal uuids.
func joinGTIDSets(a, b string) string {
	switch {
	case strings.TrimSpace(a) == "":
		return b
	case strings.TrimSpace(b) == "":
		return a
	}
	return a + "," + b
}
