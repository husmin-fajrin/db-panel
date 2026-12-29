package monitor

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/husmin-fajrin/db-panel/internal/mysqlversion"
	"github.com/husmin-fajrin/db-panel/internal/panel/redact"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Alert kinds (spec 5.3); at most one alert of a kind is open per server.
const (
	KindReplicaStopped      = "replica_stopped"
	KindReplicaDisconnected = "replica_disconnected"
	KindReplicaLagging      = "replica_lagging"
	KindReplicaUnlocked     = "replica_unlocked"
	KindMasterLocked        = "master_locked"
	KindMasterDown          = "master_down"
	KindMySQLUnreachable    = "mysql_unreachable"
	KindAgentOffline        = "agent_offline"
	KindDiskWarn            = "disk_warn"
	KindDiskCrit            = "disk_crit"
	KindConnectionsHigh     = "connections_high"
	KindBinlogDeadline      = "binlog_deadline"
	KindJobFailed           = "job_failed"
	KindTLSExpiring         = "tls_expiring" // a MySQL certificate from the panel expires soon
	// KindWebTLSExpiring: the panel's own HTTPS certificate in use expires
	// soon (spec 5.14, "sertifikat MySQL/web"); a kind of its own, on the
	// panel's host, since a host has one open alert per kind.
	KindWebTLSExpiring = "web_tls_expiring"

	// After a promotion (spec 5.14). promote_cutover and promote_partial
	// belong to a topology and sit on its new master (CheckPromotions);
	// the replica kinds follow the replica's state (rules);
	// master_quarantined and master_lock_expired are one-time notices
	// from the agent's events (HandleEvent), closed after noticeFor.
	KindPromoteCutover      = "promote_cutover"
	KindPromotePartial      = "promote_partial"
	KindReplicaNeedsRepoint = "replica_needs_repoint"
	KindReplicaNeedsRebuild = "replica_needs_rebuild"
	KindMasterQuarantined   = "master_quarantined"
	KindMasterLockExpired   = "master_lock_expired"

	// KindMasterUnpinned: a topology's master whose agent reports a role
	// pin other than master (spec 5.12, 5.14).
	KindMasterUnpinned = "master_unpinned"

	// Plan 5a: the start lock of a quarantined old master and the promote
	// lock kept for a replica that cannot be read. All are critical.
	// master_start_unguarded follows the agent's report (rules); the
	// others are opened from the agent's events (HandleEvent) and closed
	// by the rules in closeStartAlerts and closeNotices.
	KindMasterStartUnguarded = "master_start_unguarded"
	KindMasterStartLate      = "master_start_late"
	KindMasterStartBypassed  = "master_start_bypassed"
	KindMasterStartBlocked   = "master_start_blocked"
	KindMasterLockKept       = "master_lock_kept"

	// KindBackupStale: the newest file in a master's backup folder is
	// older than its limit or empty, or the folder holds no file or cannot
	// be read (plan 5b-2b); follows the agent's report (rules).
	KindBackupStale = "backup_stale"

	// KindReportTooLarge: the server's periodic health reports are over
	// proto.MaxHealthPayload, so the panel keeps its last report (Ruling
	// R92); opened by the agent's stand-in or the hub's drop, closed by
	// the next periodic report taken (a command answer does not close it,
	// Ruling R95).
	KindReportTooLarge = "report_too_large"

	// KindMySQLRefused: the agent does not log in to the program that
	// answers MySQL's stored address (StatusRefused), so nothing says
	// whether MySQL is up.
	KindMySQLRefused = "mysql_refused"

	// KindStartLogUnwatched: the agent of a quarantined old master cannot
	// watch MySQL's error log, so a failed start is not seen (R-122);
	// follows the agent's report (rules).
	KindStartLogUnwatched = "start_log_unwatched"

	// KindMySQLOtherInstance: the agent's login was answered by a process
	// that is not the MySQL of the server's service (HealthSnapshot's
	// ProcessCheck); follows the agent's report (rules).
	KindMySQLOtherInstance = "mysql_other_instance"
)

// AllKinds returns every alert kind, in the order of spec 5.3.
func AllKinds() []string {
	return []string{KindReplicaStopped, KindReplicaDisconnected, KindReplicaLagging, KindReplicaUnlocked,
		KindMasterLocked, KindMasterDown, KindMySQLUnreachable, KindAgentOffline, KindDiskWarn, KindDiskCrit,
		KindConnectionsHigh, KindBinlogDeadline, KindJobFailed, KindTLSExpiring, KindWebTLSExpiring,
		KindPromoteCutover, KindPromotePartial, KindReplicaNeedsRepoint, KindReplicaNeedsRebuild,
		KindMasterQuarantined, KindMasterLockExpired, KindMasterUnpinned,
		KindMasterStartUnguarded, KindMasterStartLate, KindMasterStartBypassed, KindMasterStartBlocked,
		KindMasterLockKept, KindMasterReturned, KindBackupStale, KindReportTooLarge, KindMySQLRefused, KindVersionUntested,
		KindQuarantineGrants, KindStartLogUnwatched, KindMySQLOtherInstance, KindMasterDataChanged}
}

// Fixed delays and hysteresis of the rules (plan 3, Global Constraints);
// the configurable ones live in Settings.
const (
	unreachableAlertAfter = 30 * time.Second // a replica's MySQL not answering
	refusedHold           = 2 * time.Minute  // mysql_refused stays open this long after the last refusal
	connHighFor           = 5 * time.Minute  // connections at or over ConnPct
	connCloseMargin       = 10               // connections_high closes under ConnPct − 10
	diskCloseMargin       = 5                // disk alerts close under their threshold − 5
	lagRecoveredFor       = time.Minute      // Sinkron this long closes replica_lagging
	binlogDeadlinePct     = 80               // of the master's binlog_expire_logs_seconds
	unpinnedAfterReports  = 2                // master_unpinned from the 3rd report in a row (spec 5.12)
	tlsExpiringWithin     = 14 * 24 * time.Hour
)

// ruleCtx is what a rule sees besides the server's view.
type ruleCtx struct {
	now time.Time
	set Settings
	// master is the view of a replica's master; nil for a master, or when
	// the Monitor does not know it.
	master *View
	// diskCrit: disk_crit is open, or opens, after this evaluation; it
	// replaces disk_warn, so one condition is one alert.
	diskCrit bool
	// Condition clocks of the server; zero while the condition is absent.
	unusableSince time.Time // serverState.unusableSince
	refusedAt     time.Time // serverState.refusedAt
	connHighSince time.Time // connections at or over ConnPct
	syncedSince   time.Time // status Sinkron
	outSince      time.Time // not following the master (Terputus, Berhenti, Dihentikan)
	// repState is a replica's store.Replica.State; "" for a master.
	repState string
	// unpinnedReports: reports in a row whose role pin is not master
	// (serverState.unpinnedReports).
	unpinnedReports int
	// server is a master's row in the store (its name, backup folder and
	// limit); nil for any other server, or when it could not be read.
	server *store.Server
	// online: the server's agent is connected now.
	online bool
	// reportSize: serverState.reportSize.
	reportSize reportSize
	// versionAlert is set when the server's MySQL changed from a tested
	// version to an untested one; versionKnown is false when that could
	// not be read.
	versionAlert *store.VersionAlert
	versionKnown bool
	// promoteLocked: the promote lock record the panel holds of a master
	// reading Terkunci (Monitor.promoteLocked).
	promoteLocked PromoteLock
	// masterData is the record of a topology's master; nil for any other
	// server. masterDataKnown is false when it could not be read.
	masterData      *store.MasterData
	masterDataKnown bool
	// storedMaster: a topology names the server as its master, read with a
	// master that has no record (the view's role may be older).
	storedMaster bool
}

// reportSize is what the panel last heard of the size of a server's
// health reports (serverState.reportSize).
type reportSize int

const (
	sizeUnknown reportSize = iota
	sizeTooLarge
	sizeFits
)

// reportTooLargeMessage is report_too_large's message (P75). It holds
// for both sources: the hub's own drop and the agent's stand-in (whose
// size the panel did not see, hence "atau dilaporkan oleh agent").
const reportTooLargeMessage = "Laporan kesehatan berkala dari server ini tidak diterima panel karena terlalu besar " +
	"(diukur oleh panel atau dilaporkan oleh agent), jadi status server ini di panel tidak diperbarui dengan sendirinya. " +
	"Status masih bisa diperbarui saat panel meminta laporan, misalnya ketika agent tersambung ke panel " +
	"atau ketika pemeriksaan diminta dari halaman server ini. " +
	"Penyebab yang biasa: daftar GTID MySQL di server ini sangat panjang."

// alertRule opens an alert of kind when open holds (with its message) and
// closes it when close holds; between the two an open alert stays open.
type alertRule struct {
	kind  string
	open  func(v View, ctx ruleCtx) (bool, string /* pesan */)
	close func(v View, ctx ruleCtx) bool
	// closeReason, when set, words why a closing is no recovery ("" for
	// one).
	closeReason func(v View, ctx ruleCtx) string
	// refresh, when set, is the message of an open alert whose open does not
	// hold now ("" keeps it).
	refresh func(v View, ctx ruleCtx) string
	// judgedWhile, when set, keeps the rule judged while the server is
	// not (a replica being resynced), so its alert stays open through it.
	judgedWhile func(v View, ctx ruleCtx) bool
}

// alertRules are the status rules, in AllKinds order; job_failed is
// opened and closed by the orchestrator, tls_expiring by CheckTLSExpiry,
// and the event alerts of the start lock (late, bypassed, blocked) and
// the kept promote lock by HandleEvent, closeStartAlerts and
// closeNotices, not by a rule.
var alertRules = []alertRule{
	{
		kind: KindReplicaStopped,
		open: func(v View, _ ruleCtx) (bool, string) {
			if !isReplica(v) || !stopped(v.Status.Code) {
				return false, ""
			}
			return true, stoppedMessage(v)
		},
		close: func(v View, _ ruleCtx) bool {
			return !isReplica(v) || (lockJudged(v.Status.Code) && !stopped(v.Status.Code))
		},
	},
	{
		kind: KindReplicaDisconnected,
		open: func(v View, ctx ruleCtx) (bool, string) {
			if !isReplica(v) || v.Status.Code != StatusDisconnected || ctx.now.Sub(v.Since) < ctx.set.DisconnectAlert {
				return false, ""
			}
			// Its text says MySQL reconnects by itself: true of Connecting
			// only. A receiver reading No is a stopped one (replica_stopped
			// when it lasts), whatever the status reads meanwhile.
			if v.Snap != nil && v.Snap.Replica != nil && v.Snap.Replica.IORunning == "No" {
				return false, ""
			}
			return true, fmt.Sprintf("Replika terputus dari master lebih dari %s; MySQL akan menyambung sendiri.",
				formatDuration(ctx.set.DisconnectAlert))
		},
		close: func(v View, _ ruleCtx) bool {
			// The IO thread runs again, the replica was stopped through
			// the panel on purpose, or the receiver is stopped (shown as
			// No): MySQL does not reconnect that by itself, and
			// replica_stopped says so.
			return !isReplica(v) || ioRunning(v.Snap) || v.Status.Code == StatusPaused || stopped(v.Status.Code)
		},
	},
	{
		kind: KindReplicaLagging,
		open: func(v View, ctx ruleCtx) (bool, string) {
			if !isReplica(v) || v.Status.Code != StatusLagging || ctx.now.Sub(v.Since) < ctx.set.LaggingAlert {
				return false, ""
			}
			return true, fmt.Sprintf("Replika tertinggal dari master lebih dari %s.", formatDuration(ctx.set.LaggingAlert))
		},
		close: func(v View, ctx ruleCtx) bool {
			return !isReplica(v) || (!ctx.syncedSince.IsZero() && ctx.now.Sub(ctx.syncedSince) >= lagRecoveredFor)
		},
	},
	{
		kind: KindReplicaUnlocked,
		open: func(v View, _ ruleCtx) (bool, string) {
			if !isReplica(v) || !v.Status.LockLost {
				return false, ""
			}
			return true, replicaUnlockedMessage(v)
		},
		close: func(v View, _ ruleCtx) bool {
			return !isReplica(v) || (lockJudged(v.Status.Code) && !v.Status.LockLost)
		},
	},
	{
		kind: KindMasterLocked,
		open: func(v View, ctx ruleCtx) (bool, string) {
			if !isMaster(v) || v.Status.Code != StatusLocked {
				return false, ""
			}
			// The detail may end with its own full stop (P13).
			advice := masterLockedAdvice
			switch pl := ctx.promoteLocked; {
			case pl.ActiveJob != "":
				advice = fmt.Sprintf(masterLockedByRunningPromote, pl.ActiveJob)
			case v.Snap != nil && v.Snap.PromoteLockClaimed:
				// After the running-promote case (P179: its own run decides, no
				// Ulangi, unlock-master forbidden). A claimed lock cannot be lifted by "Buka kunci promote":
				// P420 or P486 names the exits that exist (spec 6.2, 9).
				name := "ini"
				if ctx.server != nil {
					name = ctx.server.Name
				}
				return true, strings.TrimSuffix(redact.Quotes(v.Status.Detail), ".") + ". " + textLockKeptFor(pl, name, v.Snap.PromoteLockClaimedWhy)
			case pl.Held:
				advice = masterLockedByPromote
			case pl.SentJob != "" && pl.Superseded:
				advice = fmt.Sprintf(masterLockedBySupersededPromote, pl.SentJob)
			case pl.SentJob != "":
				advice = fmt.Sprintf(masterLockedBySentPromote, pl.SentJob)
			}
			return true, strings.TrimSuffix(redact.Quotes(v.Status.Detail), ".") + ". " + advice
		},
		close: func(v View, _ ruleCtx) bool {
			return !isMaster(v) || v.Status.Code == StatusHealthy
		},
	},
	{
		kind: KindMasterDown,
		open: func(v View, _ ruleCtx) (bool, string) {
			if !isMaster(v) || v.Status.Code != StatusDown {
				return false, ""
			}
			// From the derived status, like every rule, not from the
			// connection now: the two differ until the status is re-derived.
			if strings.HasPrefix(v.Status.Detail, downAgentOffline) {
				return true, "Master diduga tumbang: agent tidak terhubung ke panel."
			}
			return true, "Master diduga tumbang: MySQL tidak menjawab."
		},
		close: func(v View, _ ruleCtx) bool {
			// MySQL answers again (a locked master is not down). A refused
			// port says nothing of MySQL and closes nothing.
			return !isMaster(v) || v.Status.Code == StatusHealthy || v.Status.Code == StatusLocked
		},
		refresh: func(v View, _ ruleCtx) string {
			if v.Status.Code == StatusRefused {
				return masterDownRefused + " Saran: " + refusedAdvice + "."
			}
			return ""
		},
	},
	{
		kind: KindMySQLUnreachable,
		open: func(v View, ctx ruleCtx) (bool, string) {
			if !isReplica(v) || v.Status.Code != StatusUnreachable || ctx.now.Sub(v.Since) < unreachableAlertAfter {
				return false, ""
			}
			return true, fmt.Sprintf("MySQL di replika tidak menjawab lebih dari %s.", formatDuration(unreachableAlertAfter))
		},
		close: func(v View, _ ruleCtx) bool {
			return !isReplica(v) || lockJudged(v.Status.Code) || v.Status.Code == StatusRefused
		},
		closeReason: refusedCloseReason,
	},
	{
		// The agent does not log in because it refused the port, now or since
		// its last login. MySQL may be alive, so a refusal opens neither of
		// the two above; the time counts from the last login, so that a port
		// that alternates between refused and silent raises this within the
		// time a silent one takes.
		kind: KindMySQLRefused,
		open: func(v View, ctx ruleCtx) (bool, string) {
			after := unreachableAlertAfter
			if isMaster(v) {
				after = min(after, ctx.set.DownAfter)
			}
			if ctx.refusedAt.IsZero() || ctx.now.Sub(ctx.unusableSince) < after {
				return false, ""
			}
			switch v.Status.Code {
			case StatusRefused:
				return true, detailRefused + " Saran: " + refusedAdvice + "."
			case StatusUnreachable:
				if !isMaster(v) && ctx.now.Sub(ctx.refusedAt) >= refusedHold {
					return false, "" // mysql_unreachable says it
				}
				return true, detailRefusedBefore + " Saran: " + refusedAdvice + "."
			}
			return false, ""
		},
		refresh: func(v View, _ ruleCtx) string {
			if v.Status.Code == StatusDown && !strings.HasPrefix(v.Status.Detail, downAgentOffline) {
				return detailRefusedBefore + " Saran: " + refusedAdvice + "."
			}
			return ""
		},
		// A login ends it, and a port that stays silent for refusedHold once
		// the alert about a silent MySQL is due; an absent agent does not.
		close: func(v View, ctx ruleCtx) bool {
			silent := ctx.now.Sub(ctx.refusedAt) >= refusedHold
			switch v.Status.Code {
			case StatusRefused, StatusAgentOffline, StatusAwaitingReport, StatusNeedsUpgrade:
				return false
			case StatusUnreachable:
				return silent && !isMaster(v) // a master is presumed down first
			case StatusDown:
				return silent && !strings.HasPrefix(v.Status.Detail, downAgentOffline)
			}
			return true
		},
		closeReason: func(v View, _ ruleCtx) string {
			if v.Status.Code == StatusUnreachable || v.Status.Code == StatusDown {
				return refusedGoneReason
			}
			return ""
		},
	},
	{
		kind: KindAgentOffline,
		open: func(v View, _ ruleCtx) (bool, string) {
			// The status already waits out the 30 s grace.
			if v.Status.Code != StatusAgentOffline {
				return false, ""
			}
			return true, "Agent tidak terhubung ke panel atau laporannya terlambat."
		},
		// Opened and closed on the derived status only. A reconnected agent
		// shows Menunggu laporan pertama at once (OnOnline), which keeps it
		// open: only a report closes it, so a connection that drops and
		// comes back is one alert, and no "pulih" goes out before the
		// agent reports.
		close: func(v View, _ ruleCtx) bool {
			return v.Status.Code != StatusAgentOffline && v.Status.Code != StatusAwaitingReport
		},
	},
	{
		kind: KindDiskWarn,
		open: func(v View, ctx ruleCtx) (bool, string) {
			pct, ok := DiskPercent(v.Snap)
			if !ok || pct < ctx.set.DiskWarn || ctx.diskCrit {
				return false, ""
			}
			return true, diskMessage(pct)
		},
		close: func(v View, ctx ruleCtx) bool {
			pct, ok := DiskPercent(v.Snap)
			return ctx.diskCrit || (ok && pct < ctx.set.DiskWarn-diskCloseMargin)
		},
	},
	{
		kind: KindDiskCrit,
		open: func(v View, ctx ruleCtx) (bool, string) {
			pct, ok := DiskPercent(v.Snap)
			if !ok || pct < ctx.set.DiskCrit {
				return false, ""
			}
			return true, diskMessage(pct)
		},
		close: func(v View, ctx ruleCtx) bool {
			pct, ok := DiskPercent(v.Snap)
			return ok && pct < ctx.set.DiskCrit-diskCloseMargin
		},
	},
	{
		kind: KindConnectionsHigh,
		open: func(_ View, ctx ruleCtx) (bool, string) {
			if ctx.connHighSince.IsZero() || ctx.now.Sub(ctx.connHighSince) < connHighFor {
				return false, ""
			}
			return true, fmt.Sprintf("Koneksi MySQL %d%% atau lebih dari max_connections selama %s.",
				ctx.set.ConnPct, formatDuration(connHighFor))
		},
		close: func(v View, ctx ruleCtx) bool {
			pct, ok := connPercent(v.Snap)
			return ok && pct < ctx.set.ConnPct-connCloseMargin
		},
	},
	{
		kind: KindReplicaNeedsRepoint,
		open: func(v View, ctx ruleCtx) (bool, string) {
			if !isReplica(v) || ctx.repState != store.ReplicaNeedsRepoint {
				return false, ""
			}
			return true, "Setelah promote, replika masih mengikuti master lama dan perlu diarahkan ulang ke master baru; " +
				"panel melakukannya saat agent-nya tersambung."
		},
		close: func(v View, ctx ruleCtx) bool { return !isReplica(v) || ctx.repState != store.ReplicaNeedsRepoint },
		closeReason: func(_ View, ctx ruleCtx) string {
			if ctx.repState == store.ReplicaNeedsRebuild {
				return "replika ternyata perlu dibangun ulang"
			}
			return ""
		},
	},
	{
		kind: KindReplicaNeedsRebuild,
		open: func(v View, ctx ruleCtx) (bool, string) {
			if !isReplica(v) || ctx.repState != store.ReplicaNeedsRebuild {
				return false, ""
			}
			return true, "Replika punya transaksi yang tidak ada di master baru, jadi tidak bisa diarahkan ulang. " +
				"Saran: Resync ulang dari master baru."
		},
		close: func(v View, ctx ruleCtx) bool { return !isReplica(v) || !rebuildPending(ctx.repState) },
		// Open through the resync, and after a failed one: it closes when
		// the replica is ready again.
		judgedWhile: func(v View, ctx ruleCtx) bool { return isReplica(v) && rebuildPending(ctx.repState) },
	},
	{
		kind: KindMasterUnpinned,
		open: func(v View, ctx ruleCtx) (bool, string) {
			if !isMaster(v) || ctx.unpinnedReports <= unpinnedAfterReports || v.Snap == nil {
				return false, ""
			}
			return true, unpinnedMessage(v.Snap)
		},
		close: func(v View, _ ruleCtx) bool {
			return !isMaster(v) || (v.Snap != nil && v.Snap.RolePin == pinMaster)
		},
	},
	{
		kind: KindBinlogDeadline,
		open: func(v View, ctx ruleCtx) (bool, string) {
			if !isReplica(v) || !notFollowing(v.Status.Code) || ctx.outSince.IsZero() ||
				ctx.master == nil || ctx.master.Snap == nil || ctx.master.Snap.BinlogExpireSec <= 0 {
				return false, ""
			}
			limit := time.Duration(ctx.master.Snap.BinlogExpireSec) * time.Second * binlogDeadlinePct / 100
			if ctx.now.Sub(ctx.outSince) <= limit {
				return false, ""
			}
			return true, fmt.Sprintf("Replika sudah lama tidak mengikuti master: lewat %d%% dari umur binlog master. "+
				"Bila binlog yang dibutuhkan terhapus, replika harus disync ulang. Saran: jalankan lagi replikasinya.",
				binlogDeadlinePct)
		},
		close: func(v View, _ ruleCtx) bool {
			return !isReplica(v) || v.Status.Code == StatusSynced || v.Status.Code == StatusLagging
		},
	},
	{
		// The last report of a quarantined old master says its start lock
		// is not in place (Locked false), or says nothing of one (an agent
		// too old to know it): MySQL could start writable. A server with
		// no report yet is not judged. It is judged whatever the role, so
		// that leaving quarantine closes it here with a reason of its own
		// (ruleApplies would close it as "master lama").
		kind: KindMasterStartUnguarded,
		open: func(v View, _ ruleCtx) (bool, string) {
			if v.Role != store.RoleQuarantined || v.Snap == nil || startLocked(v.Snap) {
				return false, ""
			}
			return true, startUnguardedMessage(v.Snap.StartLock)
		},
		close: func(v View, _ ruleCtx) bool {
			return v.Role != store.RoleQuarantined || (v.Snap != nil && startLocked(v.Snap))
		},
		closeReason: func(v View, _ ruleCtx) string {
			if v.Role != store.RoleQuarantined {
				return notQuarantinedReason
			}
			return ""
		},
		judgedWhile: func(View, ruleCtx) bool { return true },
	},
	{
		// A master's backup (plan 5b-2b): open on a stale or empty newest
		// file, an empty folder or one the agent cannot read; closed when
		// the backup is fresh or no folder is set; nothing known (no
		// report, a scan pending, or a report that is not current: the
		// agent away or silent longer than StaleAfter, Ruling R41) leaves
		// it as it is.
		kind: KindBackupStale,
		open: func(v View, ctx ruleCtx) (bool, string) {
			if !isMaster(v) || ctx.server == nil || !backupReportCurrent(v, ctx) {
				return false, ""
			}
			b := JudgeBackup(v, *ctx.server, ctx.now)
			if !backupAlerting(b.Status) {
				return false, ""
			}
			return true, BackupMessage(b, ctx.server.Name, backupMaxAgeHours(*ctx.server))
		},
		close: func(v View, ctx ruleCtx) bool {
			if !isMaster(v) {
				return true
			}
			if ctx.server == nil {
				return false
			}
			st := JudgeBackup(v, *ctx.server, ctx.now).Status
			if st == BackupStatusUnset {
				return true
			}
			return st == BackupStatusOK && backupReportCurrent(v, ctx)
		},
	},
	{
		// Any server, whatever its role or state: its status and every
		// rule above go on reading the last report taken, which ages.
		kind: KindReportTooLarge,
		open: func(_ View, ctx ruleCtx) (bool, string) {
			return ctx.reportSize == sizeTooLarge, reportTooLargeMessage
		},
		close:       func(_ View, ctx ruleCtx) bool { return ctx.reportSize == sizeFits },
		judgedWhile: func(View, ruleCtx) bool { return true },
	},
	{
		// Any server: its MySQL was changed (upgraded) from a tested
		// version to an untested one. Nothing is refused for it.
		kind: KindVersionUntested,
		open: func(_ View, ctx ruleCtx) (bool, string) {
			if ctx.versionAlert == nil {
				return false, ""
			}
			if ctx.versionAlert.Fork {
				return true, fmt.Sprintf(TextVersionChangedFork, ctx.versionAlert.Server,
					ShownVersion(ctx.versionAlert.Version))
			}
			return true, fmt.Sprintf(TextVersionChanged, ctx.versionAlert.Server,
				ShownVersion(ctx.versionAlert.Version), mysqlversion.TestedText())
		},
		close:       func(_ View, ctx ruleCtx) bool { return ctx.versionKnown && ctx.versionAlert == nil },
		judgedWhile: func(View, ruleCtx) bool { return true },
	},
	{
		// A quarantined old master whose agent cannot watch MySQL's error
		// log. Closed only by a report that says there is nothing to
		// report (the agent looked), by MySQL answering, or by leaving
		// quarantine: the first report of a restarted agent has not looked
		// yet. Judged whatever the role, as master_start_unguarded is.
		kind: KindStartLogUnwatched,
		open: func(v View, _ ruleCtx) (bool, string) {
			if v.Role != store.RoleQuarantined || v.Snap == nil || v.Snap.StartLogUnread == "" {
				return false, ""
			}
			return true, fmt.Sprintf(textStartLogAlert, AgentText(v.Snap.StartLogUnread, MaxStartLogWords))
		},
		close: func(v View, _ ruleCtx) bool {
			return v.Role != store.RoleQuarantined || (v.Snap != nil && v.Snap.StartLogUnread == "" &&
				(v.Snap.StartLogChecked || v.Snap.MySQLOK))
		},
		closeReason: func(v View, _ ruleCtx) string {
			if v.Role != store.RoleQuarantined {
				return notQuarantinedReason
			}
			return ""
		},
		judgedWhile: func(View, ruleCtx) bool { return true },
	},
	{
		// Any server: another MySQL answers the agent. Only a report that
		// says "same" closes it: "unknown", or no answer at all (an older
		// agent, MySQL not answering), leaves the last positive answer
		// standing, whose time the message keeps.
		kind: KindMySQLOtherInstance,
		open: func(v View, _ ruleCtx) (bool, string) {
			if v.Snap == nil || v.Snap.ProcessCheck != proto.ProcessDifferent {
				return false, ""
			}
			text := textOtherInstance
			if v.Snap.ProcessReason == proto.ProcessReasonNotMysqld {
				text = textOtherNotMySQL
			}
			return true, fmt.Sprintf(text, v.ReceivedAt.Local().Format("02-01 15:04"))
		},
		close: func(v View, _ ruleCtx) bool {
			return v.Snap != nil && v.Snap.ProcessCheck == proto.ProcessSame
		},
		judgedWhile: func(View, ruleCtx) bool { return true },
	},
	{
		// The latch is in the record (master_data.go), so this closes only
		// when the record was replaced; an unreadable one closes nothing.
		kind: KindMasterDataChanged,
		open: func(_ View, ctx ruleCtx) (bool, string) {
			if ctx.masterData == nil || ctx.masterData.Alarm == "" {
				return false, ""
			}
			return true, masterDataMessage(*ctx.masterData)
		},
		close: func(_ View, ctx ruleCtx) bool {
			return ctx.masterDataKnown && (ctx.masterData == nil || ctx.masterData.Alarm == "")
		},
		closeReason: func(_ View, ctx ruleCtx) string {
			if !ctx.storedMaster {
				return textDataNotMaster
			}
			return textDataRecorded
		},
		judgedWhile: func(View, ruleCtx) bool { return true },
	},
}

// textOtherInstance is P956: the message of mysql_other_instance; %s is
// the time of the last report that said so.
const textOtherInstance = "Agent di server ini tersambung ke MySQL yang bukan MySQL layanan server ini (folder datanya " +
	"bukan folder data layanan), " + textOtherRest

// textOtherNotMySQL is P967: that message when what answers is not mysqld.
const textOtherNotMySQL = "Yang menjawab di alamat MySQL yang dipakai agent di server ini bukan MySQL (misalnya " +
	"proxy atau penerus port milik container), " + textOtherRest

// textOtherRest is what P956 and P967 share. The panel cannot know which
// MySQL the applications use, so it promises no fix of its own.
const textOtherRest = "jadi kunci dan pemeriksaan panel di server ini bisa berlaku pada MySQL yang berbeda dari " +
	"yang dipakai aplikasi. Panel tidak punya tombol untuk memperbaiki ini. Langkah pertama dikerjakan di luar " +
	"panel: pastikan MySQL mana yang sebenarnya dipakai aplikasi di server ini. Sesudah itu, sesudah mengikuti " +
	"peringatan lain di halaman server ini, bila ada, jadikan MySQL itu layanan MySQL server ini (atau " +
	"hentikan yang lain lalu nyalakan layanan), dan baru kemudian pakai " +
	"Hubungkan MySQL lagi. Yang didukung: satu server, satu layanan MySQL. Laporan terakhir yang menyatakan " +
	"ini: %s."

// backupReportCurrent: the master's last report may be judged as now (its
// newest file's age extrapolated from it): the agent is connected and the
// report is at most StaleAfter old, within which a connected agent
// reports again. Otherwise the age the panel would add is a guess. A
// backup state under another folder generation is about an earlier
// folder setting and is not judged either (spec 5.10); without a server
// row nothing is judged.
func backupReportCurrent(v View, ctx ruleCtx) bool {
	if v.Snap != nil && v.Snap.Backup != nil && (ctx.server == nil || !BackupGenCurrent(v.Snap.Backup, *ctx.server)) {
		return false
	}
	return ctx.online && ctx.now.Sub(v.ReceivedAt) <= ctx.set.StaleAfter
}

// BackupGenCurrent reports whether the backup state b of a report is
// about the folder setting stored now: its generation is "" (an agent, or
// the panel that configured it, before the folder generation: spec 5.12)
// or srv's current one. The agent's string is compared as it came, never
// parsed: "02" is not 2. No state (nil) is about no setting.
func BackupGenCurrent(b *proto.BackupState, srv store.Server) bool {
	return b != nil && (b.Gen == "" || b.Gen == strconv.FormatInt(srv.BackupGen, 10))
}

// notQuarantinedReason closes the start alerts of a server that is no
// longer an old master.
const notQuarantinedReason = "server tidak lagi menjadi master lama (dikarantina)"

// startLocked: the report says the start lock holds.
func startLocked(snap *proto.HealthSnapshot) bool {
	return snap.StartLock != nil && snap.StartLock.Locked
}

// textStartLogAlert is P934: the message of start_log_unwatched, the
// agent's sentence (P932 or P936) labelled as its words.
const textStartLogAlert = "Pesan dari agent: %s"

// MaxStartLogWords holds the agent's whole sentence: its path and reason
// are bounded by the agent (500 and 300 bytes) around the fixed words.
const MaxStartLogWords = 1100

// Texts of plan 5a (spec 5.2), word for word.
const (
	// startUnguardedText is P770: spec 5.2's advice did not fit a server
	// whose MySQL runs with its agent connected.
	startUnguardedText = "master lama belum terjamin terkunci saat MySQL menyala. Selama agent-nya tidak tersambung, jangan " +
		"nyalakan MySQL-nya; bila MySQL-nya sedang menyala, pastikan tidak ada aplikasi yang menulis ke server itu"
	startLateText     = "master lama sempat bisa ditulis saat menyala; jalankan Periksa data tertinggal"
	startBypassedText = "kunci start tidak dipakai MySQL; periksa opsi layanan"
	startBlockedText  = "MySQL master lama gagal menyala karena berkas kunci tidak terbaca"
)

// Texts of master_start_late of plan 5b-2a (spec 5.2, 5.8), word for
// word: T1, T1b, T2b, T25 open it; T2 and T26 close it.
const (
	startRelockedText = "MySQL master lama sempat tidak terkunci selagi berjalan; agent sudah menguncinya lagi. " +
		"Tulisan yang masuk selama itu tidak ada di master baru: jalankan Periksa data tertinggal"
	startUnverifiedText = "Agent tidak bisa memeriksa atau memasang lagi kunci baca-saja master lama ini (login atau hak akun " +
		"MySQL agent ditolak, atau MySQL tidak menjawab perintahnya); master lama mungkin bisa ditulis. Jalankan di server " +
		"itu: sudo dbpanel agent reset-admin. Sesudah itu jalankan Periksa data tertinggal"
	startLateCopiedText = "master lama sempat bisa ditulis; bangun ulang sudah mulai mengganti data server ini, jadi tulisan " +
		"itu tidak bisa diperiksa lagi. Bila agent lalu menolak mengakhiri karantina, mulai lagi Bangun ulang sebagai " +
		"replika; atau hapus server ini"
	startLateNoTopologyText = "master lama sempat bisa ditulis; topologi ini sudah promote lagi, jadi tulisan itu tidak bisa " +
		"diperiksa lagi dari panel. Hapus server ini"
	copyStartedCloseReason = "bangun ulang sudah mulai mengganti data server ini; tulisan itu tidak bisa diperiksa lagi"
	noTopologyCloseReason  = "topologi ini sudah promote lagi; tulisan itu tidak bisa diperiksa lagi dari panel"
	// F7 replaces T25 and T26 when the topology itself was deleted.
	startLateTopologyGoneText = "master lama sempat bisa ditulis; topologinya sudah dihapus dari panel, jadi tulisan itu " +
		"tidak bisa diperiksa lagi dari panel. Hapus server ini"
	topologyGoneCloseReason = "topologinya sudah dihapus dari panel; tulisan itu tidak bisa diperiksa lagi dari panel"
)

// Bounds on the agent's own words in an alert message (they end up in
// Telegram texts too).
const (
	maxAgentReason = 300 // StartLockState.Reason
	maxAgentFile   = 300 // a file name
	maxAgentHost   = 120 // a host:port
	maxKeptHosts   = 10  // hosts named in master_lock_kept; the rest are counted
)

// AgentText is agentText for the web pages' agent strings (SP-11).
func AgentText(s string, limit int) string { return agentText(s, limit) }

// agentText is text from an agent as data for a message: invalid UTF-8,
// control and format characters (newlines, bidi overrides) become single
// spaces, and it is cut at limit characters. The words are otherwise
// shown as given. Escaping for HTML and Telegram is left to the templates
// and the notifier.
func agentText(s string, limit int) string {
	var b strings.Builder
	n, gap := 0, false
	for _, r := range strings.ToValidUTF8(s, "") {
		if unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			gap = b.Len() > 0
			continue
		}
		if n == limit {
			b.WriteString("…")
			break
		}
		if gap {
			b.WriteByte(' ')
			gap = false
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// startUnguardedMessage words master_start_unguarded: spec 5.2's text and,
// when the agent gave one, its reason in parentheses.
func startUnguardedMessage(sl *proto.StartLockState) string {
	if sl != nil {
		if reason := agentText(sl.Reason, maxAgentReason); reason != "" {
			return startUnguardedText + " (" + reason + ")"
		}
	}
	return startUnguardedText
}

// startBlockedMessage words master_start_blocked: spec 5.2's text, the
// lock file and what to do.
func startBlockedMessage(file string) string {
	where := ""
	if f := agentText(file, maxAgentFile); f != "" {
		where = " (" + f + ")"
	}
	return startBlockedText + where + ". Pastikan berkas itu ada dan boleh dibaca pengguna mysql (juga oleh AppArmor/SELinux), " +
		"lalu pastikan agent berjalan: agent menulis ulang berkas itu dalam beberapa detik. " +
		"Jangan menghapus baris init_file dari konfigurasi MySQL."
}

// keptHosts are the hosts a kept promote lock names, cleaned, without
// duplicates and in a fixed order (so the same set in another order is
// no change).
func keptHosts(hosts []string) []string {
	var out []string
	for _, h := range hosts {
		if h = agentText(h, maxAgentHost); h != "" && !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	slices.Sort(out)
	return out
}

// lockKeptMessage words master_lock_kept for hosts (keptHosts, not
// empty).
func lockKeptMessage(hosts []string) string {
	list := strings.Join(hosts[:min(len(hosts), maxKeptHosts)], ", ")
	if len(hosts) > maxKeptHosts {
		list += fmt.Sprintf(", dan %d lainnya", len(hosts)-maxKeptHosts)
	}
	return lockKeptPrefix + "replika berikut tidak terbaca: " + list + ". " +
		"Kunci terbuka sendiri setelah semua replika itu terbaca dan masih hanya-baca, " +
		"dan tidak ada server yang tidak menjawab saat kunci dipasang yang masih menahannya. " +
		"Bila replika itu sudah tidak dipakai, jalankan di server master: sudo dbpanel agent forget-replica <host>. " +
		"Untuk membuka kunci sekarang (pastikan dulu replika itu tidak sedang menjadi master di sisi jaringan lain: " +
		"unlock-master membuka master tanpa memeriksanya): sudo dbpanel agent unlock-master"
}

func diskMessage(pct int) string { return fmt.Sprintf("Disk data terpakai %d%%.", pct) }

// unpinnedMessage words master_unpinned for the master's report snap:
// the role it is pinned as, or that its pin files cannot be read (the
// agent's own text stays in Detail teknis).
func unpinnedMessage(snap *proto.HealthSnapshot) string {
	const advice = " Agent tidak menjaga server ini sebagai master (perintah yang bisa merusak replikasi tidak ditolak). "
	if snap.RolePin == "" {
		return "Master tidak dipin: berkas pin di server ini tidak bisa dibaca." + advice +
			"Saran: perbaiki berkas pin (lihat Detail teknis di halaman server), lalu jalankan ulang Siapkan master."
	}
	if snap.RolePin == "unassigned" {
		return "Master tidak dipin: peran yang dipin di server ini belum ada, bukan master." + advice +
			"Saran: jalankan ulang Siapkan master."
	}
	// Siapkan master never changes a pinned role (replica, quarantined):
	// only the local CLI does. Any other value is named unknown, as on the
	// server page, with nothing of the agent's value (R-192).
	pin := snap.RolePin
	if pin != "replica" && pin != "quarantined" {
		pin = "tidak dikenal"
	}
	return "Master tidak dipin: peran yang dipin di server ini " + pin + ", bukan master." + advice +
		"Saran: bila server ini memang master, jalankan di server ini: sudo dbpanel agent set-role master, " +
		"lalu jalankan ulang Siapkan master."
}

// diskCritActive reports whether disk_crit is open after this evaluation:
// usage at or over DiskCrit, or open and not yet under DiskCrit − 5.
func diskCritActive(snap *proto.HealthSnapshot, set Settings, open bool) bool {
	pct, ok := DiskPercent(snap)
	if !ok {
		return open
	}
	return pct >= set.DiskCrit || (open && pct >= set.DiskCrit-diskCloseMargin)
}

// rebuildPending: a needs_rebuild replica not rebuilt yet (its resync
// runs or failed).
func rebuildPending(state string) bool {
	return state == store.ReplicaNeedsRebuild || state == store.ReplicaResyncing || state == store.ReplicaFailed
}

// afterPromotion: a replica's status says only that a promotion left it
// to be moved; what it does under the old master is not judged.
func afterPromotion(code string) bool {
	return code == StatusNeedsRepoint || code == StatusNeedsRebuild
}

// Why the alert about a replica's silent MySQL closes when its agent refuses the port
// (P501), and why the refusal's closes when nothing answers the port any more
// (P502): neither is a recovery.
const (
	refusedReason     = "port MySQL sekarang dijawab program yang tidak dikenali agent sebagai MySQL, jadi keadaan MySQL tidak diketahui"
	refusedGoneReason = "program di port MySQL itu sudah tidak menjawab; sekarang panel membaca MySQL tidak menjawab"
	// masterDownRefused is P510: master_down while the port is refused.
	masterDownRefused = "Master diduga tumbang: agent tidak bisa masuk ke MySQL master ini. Port MySQL-nya sekarang dijawab program yang tidak dikenali " +
		"agent sebagai MySQL, jadi panel tidak tahu apakah MySQL master ini hidup atau mati."
	// detailRefusedBefore is P511: mysql_refused while the port that was
	// refused is silent.
	detailRefusedBefore = "Agent tidak bisa masuk ke MySQL: port MySQL yang tersimpan tidak menjawab, dan sebelumnya dijawab program yang tidak dikenali " +
		"agent sebagai MySQL. MySQL server ini mungkin mati."
)

func refusedCloseReason(v View, _ ruleCtx) string {
	if v.Status.Code == StatusRefused {
		return refusedReason
	}
	return ""
}

// ruleApplies reports whether a judged server's rule of kind is judged:
// an old master keeps no status alert; a replica left by a promotion
// keeps its own kinds and the host's disk and connections.
func ruleApplies(kind string, v View) bool {
	switch {
	case v.Role == store.RoleQuarantined:
		return false
	case afterPromotion(v.Status.Code):
		switch kind {
		case KindReplicaNeedsRepoint, KindReplicaNeedsRebuild, KindDiskWarn, KindDiskCrit, KindConnectionsHigh:
			return true
		}
		return false
	}
	return true
}

func isReplica(v View) bool { return v.Role == store.RoleReplica }
func isMaster(v View) bool  { return v.Role == store.RoleMaster }

// stopped: the replica stopped without the panel (never Dihentikan); a
// replica the agent holds after an unfinished promote is one of them.
func stopped(code string) bool {
	return code == StatusStopped || code == StatusStoppedOutside || code == StatusHeld
}

// notFollowing: the replica does not take the master's binlog.
func notFollowing(code string) bool {
	return code == StatusDisconnected || stopped(code) || code == StatusPaused
}

func ioRunning(snap *proto.HealthSnapshot) bool {
	return snap != nil && snap.MySQLOK && snap.Replica != nil && snap.Replica.IORunning == "Yes"
}

// DiskPercent is the data directory's used share, rounded down as the
// disk alerts judge it; false when unknown. The dashboard shows the same
// number, so it never shows a percent the alerts do not see.
func DiskPercent(snap *proto.HealthSnapshot) (int, bool) {
	if snap == nil || snap.DiskTotal == 0 || snap.DiskFree > snap.DiskTotal {
		return 0, false
	}
	return int((snap.DiskTotal - snap.DiskFree) * 100 / snap.DiskTotal), true
}

// connPercent is threads_connected as a share of max_connections; false
// when unknown.
func connPercent(snap *proto.HealthSnapshot) (int, bool) {
	if snap == nil || !snap.MySQLOK || snap.MaxConnections <= 0 {
		return 0, false
	}
	return snap.ThreadsConnected * 100 / snap.MaxConnections, true
}

// stoppedMessage words a stopped replica: the status detail (errno, never
// MySQL's text) and, for a known error, its plain explanation and advice.
// A status detail may hold MySQL's error text (Tidak terjangkau): alert
// messages, and the Telegram texts built from them, take it censored
// (redact.Quotes; ingest already censored the snapshot, so this only
// guards a detail built from another source).
func stoppedMessage(v View) string {
	msg := redact.Quotes(v.Status.Detail) + "."
	if v.Status.Code == StatusHeld {
		// Not an error of MySQL's: the last errno, if any, is not the cause.
		return msg
	}
	if v.Snap == nil || v.Snap.Replica == nil {
		return msg
	}
	rs := v.Snap.Replica
	if rs.LastSQLErrno == 0 && rs.LastIOErrno == 0 {
		return msg
	}
	exp := Explain(rs.LastSQLErrno, rs.LastIOErrno)
	msg += " " + exp.Text
	if exp.Advice != "" {
		msg += " Saran: " + exp.Advice + "."
	}
	return msg
}

// jobKindNames are the job kinds in words for people.
var jobKindNames = map[string]string{
	"prepare_master":    "Siapkan master",
	"create_replica":    "Buat replika",
	"add_databases":     "Tambah database",
	"remove_databases":  "Lepas database",
	"resync_replica":    "Resync ulang",
	"repair_link":       "Perbaiki sambungan replikasi",
	"mysql_tls":         "Pasang sertifikat MySQL",
	"tighten_tls":       "Wajibkan pemeriksaan sertifikat TLS",
	"promote_planned":   "Promote terencana",
	"promote_emergency": "Promote darurat",
	"leftover":          "Periksa data tertinggal",
	"salvage":           "Amankan data tertinggal",
}

// alertUpdate is one alert_update to publish once the lock is released.
type alertUpdate struct {
	id       int64
	kind     string
	serverID int64
	open     bool
}

// emitAlerts publishes alert_update for each update and, when there is
// any, wakes whoever sends the alerts.
func (m *Monitor) emitAlerts(ups []alertUpdate) {
	for _, u := range ups {
		m.publish("alert_update", map[string]any{"id": u.id, "kind": u.kind, "server_id": u.serverID, "open": u.open})
	}
	if len(ups) > 0 && m.onAlertsChanged != nil {
		m.onAlertsChanged()
	}
}

// alertReopenWindow: an alert of a kind that closed for the same server
// and topology less than this long ago is reopened rather than opened
// anew (spec 5.8, K48), so a flapping condition keeps one row.
const alertReopenWindow = 10 * time.Minute

// openAlert opens a on every path of the Monitor that opens an alert: it
// reopens the server's last alert of a.Kind (store.ReopenAlert) when that
// closed within alertReopenWindow before a.OpenedAt in the same topology,
// and opens a new one otherwise. Either way the alert is open, pending,
// with a.Message, and the notifier sends it as a new alert. It fails with
// store.ErrAlertOpen when one of the kind is already open for the server.
func (m *Monitor) openAlert(a store.Alert) (int64, error) {
	id, ok, err := m.st.ReopenAlert(a.Kind, a.ServerID, a.TopologyID, a.OpenedAt, alertReopenWindow, a.Message)
	if err != nil {
		return 0, err
	}
	if ok {
		m.log.Debug("alert reopened", "alert_id", id, "server_id", a.ServerID, "kind", a.Kind)
		return id, nil
	}
	return m.st.OpenAlert(a)
}

// Evaluate opens and closes the status alerts of every server by the
// rules of spec 5.3 at now. The report handlers and the tick run it
// themselves; a backlog batch is evaluated once, when it ends.
func (m *Monitor) Evaluate(now time.Time) {
	m.mu.Lock()
	ups := m.evaluate(now)
	m.mu.Unlock()
	m.emitAlerts(ups)
}

// evaluate is Evaluate with mu held; it returns the alerts it opened or
// closed.
func (m *Monitor) evaluate(now time.Time) []alertUpdate {
	open, err := m.st.ListOpenAlerts()
	if err != nil {
		m.log.Warn("evaluate alerts: list open alerts", "err", err)
		return nil
	}
	type key struct {
		kind string
		id   int64
	}
	byKey := make(map[key]store.Alert, len(open))
	for _, a := range open {
		byKey[key{a.Kind, a.ServerID}] = a
	}
	versions, verr := m.st.VersionAlerts()
	if verr != nil {
		m.log.Warn("evaluate alerts: version alerts", "err", verr)
	}
	var ups []alertUpdate
	for _, id := range slices.Sorted(maps.Keys(m.servers)) {
		s := m.servers[id]
		if s.snapBacklog && s.dirty {
			continue // a backlog batch not yet committed: judged at its end
		}
		v := s.view(id)
		// Only ready replicas and masters are judged; a server outside any
		// topology, or a replica being created, changed or resynced, keeps
		// no status alert open.
		active := v.Role != "" && v.Status.Code != StatusNotReady
		if active && v.Status.Code == "" {
			continue // nothing judged yet
		}
		ctx := m.ruleCtx(id, s, v, now)
		ctx.versionKnown = verr == nil
		if a, ok := versions[id]; ok {
			ctx.versionAlert = &a
		}
		m.refreshClaimedNotices(id, v, func(kind string) (store.Alert, bool) {
			a, ok := byKey[key{kind, id}]
			return a, ok
		})
		_, critOpen := byKey[key{KindDiskCrit, id}]
		ctx.diskCrit = diskCritActive(v.Snap, m.settings, critOpen)
		for _, r := range alertRules {
			a, isOpen := byKey[key{r.kind, id}]
			judged := (active && ruleApplies(r.kind, v)) || (r.judgedWhile != nil && r.judgedWhile(v, ctx))
			switch {
			case isOpen && (!judged || r.close(v, ctx)):
				reason := ""
				switch {
				case !judged:
					reason = inactiveReason(v, s.repState)
				case r.closeReason != nil:
					reason = r.closeReason(v, ctx)
				}
				if err := m.st.CloseAlertWithReason(a.ID, now, reason); err != nil {
					m.log.Warn("close alert", "server_id", id, "kind", r.kind, "err", err)
					continue
				}
				ups = append(ups, alertUpdate{a.ID, r.kind, id, false})
			case !judged:
			case isOpen:
				ok, msg := r.open(v, ctx)
				if !ok && r.refresh != nil {
					msg = r.refresh(v, ctx)
					ok = msg != ""
				}
				if ok && msg != a.Message {
					if err := m.st.SetAlertMessage(a.ID, msg); err != nil {
						m.log.Warn("update alert message", "server_id", id, "kind", r.kind, "err", err)
					}
				}
			default:
				ok, msg := r.open(v, ctx)
				if !ok {
					continue
				}
				aid, err := m.openAlert(store.Alert{Kind: r.kind, ServerID: id, TopologyID: s.topoID, OpenedAt: now, Message: msg})
				if err != nil {
					m.log.Warn("open alert", "server_id", id, "kind", r.kind, "err", err)
					continue
				}
				ups = append(ups, alertUpdate{aid, r.kind, id, true})
			}
		}
	}
	return ups
}

// inactiveReason words why the status alerts of a server that is no
// longer judged close without recovering (no "pulih" is due).
func inactiveReason(v View, repState string) string {
	switch {
	case v.Role == "":
		return "replika dilepas dari panel"
	case v.Role == store.RoleQuarantined:
		return "server menjadi master lama (dikarantina) setelah promote"
	case repState == store.ReplicaNeedsRepoint:
		return "replika perlu diarahkan ulang ke master baru setelah promote"
	case repState == store.ReplicaNeedsRebuild:
		return "replika perlu dibangun ulang setelah promote"
	case repState == store.ReplicaResyncing:
		return "Resync ulang dimulai"
	case repState == store.ReplicaCreating:
		return "replika sedang dibuat ulang"
	}
	return "replika belum siap dipantau"
}

// ruleCtx moves the server's condition clocks to now and returns what the
// rules see. The caller holds mu.
func (m *Monitor) ruleCtx(id int64, s *serverState, v View, now time.Time) ruleCtx {
	_, agentOff := agentOffline(s.online, s.offlineSince, m.staleBase(s, now), now, m.settings.StaleAfter)
	if pct, ok := connPercent(v.Snap); ok && !agentOff && pct >= m.settings.ConnPct {
		s.connHighSince = firstTime(s.connHighSince, now)
	} else {
		s.connHighSince = time.Time{}
	}
	if v.Status.Code == StatusSynced {
		s.syncedSince = firstTime(s.syncedSince, now)
	} else {
		s.syncedSince = time.Time{}
	}
	switch code := v.Status.Code; {
	case notFollowing(code):
		s.outSince = firstTime(s.outSince, v.Since)
	case code == StatusSynced || code == StatusLagging || code == StatusNotReady || v.Role != store.RoleReplica:
		s.outSince = time.Time{}
	} // otherwise (agent offline, MySQL not answering) unknown: the clock runs on

	ctx := ruleCtx{now: now, set: m.settings, unusableSince: s.unusableSince, refusedAt: s.refusedAt,
		connHighSince: s.connHighSince, syncedSince: s.syncedSince, outSince: s.outSince, repState: s.repState,
		unpinnedReports: s.unpinnedReports, online: s.online, reportSize: s.reportSize}
	switch d, err := m.st.GetMasterData(id); {
	case err == nil:
		ctx.masterData, ctx.masterDataKnown, ctx.storedMaster = &d, true, true
	case errors.Is(err, store.ErrNotFound):
		_, terr := m.st.GetTopologyByMaster(id)
		ctx.storedMaster = terr == nil
		ctx.masterDataKnown = terr == nil || errors.Is(terr, store.ErrNotFound)
	default:
		m.log.Warn("evaluate alerts: read master data", "server_id", id, "err", err)
	}
	if v.Role == store.RoleMaster && v.Status.Code == StatusLocked && m.promoteLocked != nil {
		ctx.promoteLocked = m.promoteLocked(id)
	}
	if v.Role == store.RoleMaster {
		if srv, err := m.st.GetServer(id); err == nil {
			ctx.server = &srv
		} else {
			m.log.Warn("evaluate alerts: read server", "server_id", id, "err", err)
		}
	}
	if v.Role == store.RoleReplica {
		if ms, ok := m.servers[s.masterID]; ok && s.masterID != id {
			mv := ms.view(s.masterID)
			ctx.master = &mv
		}
	}
	return ctx
}

// JobFailed opens job_failed for the server, or updates the open one's
// message for this job. The message names the kind of job and the step that failed
// (its title; "" when unknown). errText is not used at all: it may carry
// MySQL's raw error, which stays out of alerts and of the panel's log (the
// job keeps it).
func (m *Monitor) JobFailed(serverID int64, jobID, kind, step, errText string) {
	_ = errText
	name, ok := jobKindNames[kind]
	if !ok {
		name = kind
	}
	msg := "Pekerjaan " + name + " gagal"
	if step != "" {
		msg += " pada tahap " + step
	}
	msg += "."
	now := m.now()
	var ups []alertUpdate
	m.mu.Lock()
	a, err := m.st.GetOpenAlert(KindJobFailed, serverID)
	switch {
	case err == nil:
		if a.Message != msg {
			if err := m.st.SetAlertMessage(a.ID, msg); err != nil {
				m.log.Warn("update alert message", "server_id", serverID, "kind", KindJobFailed, "err", err)
			}
		}
	case errors.Is(err, store.ErrNotFound):
		s := m.state(serverID)
		if !s.resolvedOK {
			if err := m.resolve(serverID, s, time.Time{}); err != nil {
				m.log.Warn("job_failed: resolve role", "server_id", serverID, "err", err)
			}
		}
		id, err := m.openAlert(store.Alert{Kind: KindJobFailed, ServerID: serverID, TopologyID: s.topoID, OpenedAt: now, Message: msg})
		if err != nil {
			m.log.Warn("open alert", "server_id", serverID, "kind", KindJobFailed, "err", err)
			break
		}
		ups = append(ups, alertUpdate{id, KindJobFailed, serverID, true})
	default:
		m.log.Warn("read open alert", "server_id", serverID, "kind", KindJobFailed, "err", err)
	}
	m.mu.Unlock()
	m.emitAlerts(ups)
}

// JobEnded closes the server's job_failed: any job of the server that
// ends after the failure, succeeded or canceled, closes it, whichever job
// failed (a retry that succeeds, a new job that succeeds, a cancel). The
// panel also calls it when a replica is detached or a server deleted.
// jobID is only logged.
func (m *Monitor) JobEnded(serverID int64, jobID string) {
	now := m.now()
	var ups []alertUpdate
	m.mu.Lock()
	a, err := m.st.GetOpenAlert(KindJobFailed, serverID)
	switch {
	case err == nil:
		if err := m.st.CloseAlert(a.ID, now); err != nil {
			m.log.Warn("close alert", "server_id", serverID, "kind", KindJobFailed, "job", jobID, "err", err)
			break
		}
		ups = append(ups, alertUpdate{a.ID, KindJobFailed, serverID, false})
	case !errors.Is(err, store.ErrNotFound):
		m.log.Warn("read open alert", "server_id", serverID, "kind", KindJobFailed, "err", err)
	}
	m.mu.Unlock()
	m.emitAlerts(ups)
}

// Snooze mutes the server's alert notifications until until (nil ends a
// running snooze now). Alerts still open and close; only their sending
// waits, and the critical kinds the notifier never silences still go out.
func (m *Monitor) Snooze(serverID int64, until *time.Time) error {
	if err := m.st.SetSnooze(serverID, until, m.now()); err != nil {
		return err
	}
	m.mu.Lock()
	if s, ok := m.servers[serverID]; ok {
		s.snooze = nil
		if until != nil {
			t := *until
			s.snooze = &t
		}
	}
	m.mu.Unlock()
	return nil
}

// CheckTLSExpiry opens tls_expiring for every server whose MySQL
// certificate from the panel (server_tls) expires within 14 days, keeps
// its message's day count current, and closes it once the certificate was
// renewed past that (or the record is gone). The tick runs it.
func (m *Monitor) CheckTLSExpiry(now time.Time) {
	m.mu.Lock()
	ups := m.checkTLSExpiry(now)
	m.mu.Unlock()
	m.emitAlerts(ups)
}

// checkTLSExpiry is CheckTLSExpiry with mu held.
func (m *Monitor) checkTLSExpiry(now time.Time) []alertUpdate {
	expiring, err := m.st.ListServerTLSExpiring(now.Add(tlsExpiringWithin))
	if err != nil {
		m.log.Warn("tls_expiring: list certificates", "err", err)
		return nil
	}
	open, err := m.st.ListOpenAlerts()
	if err != nil {
		m.log.Warn("tls_expiring: list open alerts", "err", err)
		return nil
	}
	isOpen := map[int64]store.Alert{}
	var webOpen *store.Alert
	for _, a := range open {
		switch a.Kind {
		case KindTLSExpiring:
			isOpen[a.ServerID] = a
		case KindWebTLSExpiring:
			webOpen = &a
		}
	}
	ups := m.checkWebCertExpiry(now, webOpen)
	soon := map[int64]bool{}
	for _, rec := range expiring {
		srv, err := m.st.GetServer(rec.ServerID)
		if err != nil {
			continue // deleted: its alert closes below
		}
		soon[rec.ServerID] = true
		msg := tlsExpiringMessage(srv.Name, rec.NotAfter.Sub(now))
		if a, ok := isOpen[rec.ServerID]; ok {
			if a.Message != msg {
				if err := m.st.SetAlertMessage(a.ID, msg); err != nil {
					m.log.Warn("update alert message", "server_id", rec.ServerID, "kind", KindTLSExpiring, "err", err)
				}
			}
			continue
		}
		var topoID int64
		if s, ok := m.servers[rec.ServerID]; ok {
			topoID = s.topoID
		}
		id, err := m.openAlert(store.Alert{Kind: KindTLSExpiring, ServerID: rec.ServerID, TopologyID: topoID, OpenedAt: now, Message: msg})
		if err != nil {
			m.log.Warn("open alert", "server_id", rec.ServerID, "kind", KindTLSExpiring, "err", err)
			continue
		}
		ups = append(ups, alertUpdate{id, KindTLSExpiring, rec.ServerID, true})
	}
	for serverID, a := range isOpen {
		if soon[serverID] {
			continue
		}
		if err := m.st.CloseAlert(a.ID, now); err != nil {
			m.log.Warn("close alert", "server_id", serverID, "kind", KindTLSExpiring, "err", err)
			continue
		}
		ups = append(ups, alertUpdate{a.ID, KindTLSExpiring, serverID, false})
	}
	return ups
}

// webCertMessagePrefix starts the message of web_tls_expiring.
const webCertMessagePrefix = "Sertifikat keamanan panel"

// checkWebCertExpiry opens web_tls_expiring for the panel's HTTPS certificate
// in use when it expires within 14 days (in practice an uploaded one; the
// panel renews its own 30 days before), keeps its day count, and closes it
// once the certificate in use is good for longer. open is its open alert.
func (m *Monitor) checkWebCertExpiry(now time.Time, open *store.Alert) []alertUpdate {
	if m.webCert == nil {
		return nil
	}
	serverID, notAfter, ok := m.webCert()
	soon := ok && serverID != 0 && notAfter.Before(now.Add(tlsExpiringWithin))
	switch {
	case soon && open != nil:
		if msg := webCertExpiringMessage(notAfter.Sub(now)); open.Message != msg {
			if err := m.st.SetAlertMessage(open.ID, msg); err != nil {
				m.log.Warn("update alert message", "server_id", open.ServerID, "kind", KindWebTLSExpiring, "err", err)
			}
		}
	case soon:
		id, err := m.openAlert(store.Alert{Kind: KindWebTLSExpiring, ServerID: serverID, OpenedAt: now,
			Message: webCertExpiringMessage(notAfter.Sub(now))})
		if err != nil {
			m.log.Warn("open alert", "server_id", serverID, "kind", KindWebTLSExpiring, "err", err)
			return nil
		}
		return []alertUpdate{{id, KindWebTLSExpiring, serverID, true}}
	case open != nil && ok:
		if err := m.st.CloseAlert(open.ID, now); err != nil {
			m.log.Warn("close alert", "server_id", open.ServerID, "kind", KindWebTLSExpiring, "err", err)
			return nil
		}
		return []alertUpdate{{open.ID, KindWebTLSExpiring, open.ServerID, false}}
	}
	return nil
}

// webCertExpiringMessage words the panel's HTTPS certificate expiring in
// left.
func webCertExpiringMessage(left time.Duration) string {
	if left <= 0 {
		return webCertMessagePrefix + " sudah kedaluwarsa."
	}
	days := int(left / (24 * time.Hour))
	if days == 0 {
		return webCertMessagePrefix + " kedaluwarsa kurang dari sehari lagi."
	}
	return fmt.Sprintf("%s kedaluwarsa dalam %d hari.", webCertMessagePrefix, days)
}

// tlsExpiringMessage words a certificate that expires in left.
func tlsExpiringMessage(server string, left time.Duration) string {
	if left <= 0 {
		return "Sertifikat MySQL " + server + " sudah kedaluwarsa."
	}
	days := int(left / (24 * time.Hour))
	if days == 0 {
		return "Sertifikat MySQL " + server + " kedaluwarsa kurang dari sehari lagi."
	}
	return fmt.Sprintf("Sertifikat MySQL %s kedaluwarsa dalam %d hari.", server, days)
}

// masterLockedByPromote is P53: master_locked's advice while the panel
// holds a promote's lock record of the master whose job offers "Buka
// kunci promote".
const masterLockedByPromote = `Master ini dikunci oleh promote: buka pekerjaan promote itu dan tekan "Buka kunci ` +
	`promote"; agent memeriksa kandidat lebih dulu.`

// masterLockedBySentPromote is P117 (not in the spec): master_locked's
// advice while the panel holds the lock record of a planned promote job
// (%s) that sent mysql.promote, whose candidate may already be master:
// that job's Ulangi first, and root's unlock-master, which reads no
// candidate, only with the condition the panel uses for it (T14t, P47).
const masterLockedBySentPromote = `Master ini dikunci oleh promote terencana (pekerjaan %s) yang sudah dikirim ke ` +
	`kandidat. Buka pekerjaan itu dan tekan "Ulangi dari tahap ini": panel membaca kandidat lebih dulu. Jalankan sudo ` +
	`dbpanel agent unlock-master di server master hanya sesudah Anda memastikan kandidat promote itu bukan master dan ` +
	`tidak akan menjadi master: MySQL-nya terbaca baca-saja di server kandidat itu sendiri, atau host-nya mati.`

// masterLockedByRunningPromote is P179 (D0b): master_locked's advice while
// the lock record of the master belongs to a promote job (%s) that is
// still queued, running or waiting (its "Kunci master" step until its
// end). Its own run decides about the lock, so it says to wait and not to
// run unlock-master meanwhile. The notifier sends the message an alert
// opens with and no new one when the message changes, so its last
// sentence stays true once the job has ended (P53, P117, P118 or T12b on
// the job's page).
const masterLockedByRunningPromote = `Master ini dikunci oleh promote yang sedang berjalan (pekerjaan %s). Tunggu ` +
	`sampai pekerjaan itu berakhir, dan jangan jalankan sudo dbpanel agent unlock-master selama itu. Bila sesudah ` +
	`pekerjaan itu berakhir master masih terkunci, buka pekerjaan itu di panel dan ikuti petunjuknya.`

// masterLockedBySupersededPromote is P118 (not in the spec): P117 for a
// job that is superseded (no Ulangi): root's command with its condition
// alone.
const masterLockedBySupersededPromote = `Master ini dikunci oleh promote terencana (pekerjaan %s) yang sudah dikirim ` +
	`ke kandidat dan tidak bisa diulangi lagi. Bila master masih terkunci, buka di server master: sudo dbpanel agent ` +
	`unlock-master, hanya sesudah Anda memastikan kandidat promote itu bukan master dan tidak akan menjadi master: ` +
	`MySQL-nya terbaca baca-saja di server kandidat itu sendiri, atau host-nya mati.`

// Messages of replica_unlocked by the flags the replica reads: both OFF
// (the text from before the text pass), read_only ON alone (P49),
// super_read_only ON alone (P95; only a MySQL start leaves it).
const (
	replicaUnlockedBothOff  = "Kunci replika terlepas (super_read_only mati); aplikasi bisa menulis langsung ke replika."
	replicaUnlockedReadOnly = "Kunci replika terlepas sebagian (read_only ON, super_read_only OFF); akun dengan hak SUPER " +
		"bisa menulis langsung ke replika."
	replicaUnlockedSuperOnly = "Kunci replika terlepas (read_only OFF, super_read_only ON); aplikasi bisa menulis langsung " +
		"ke replika."
)

// replicaUnlockedMessage is replica_unlocked's message for v, a replica
// whose lock is lost.
func replicaUnlockedMessage(v View) string {
	switch {
	case v.Status.LockLostReadOnly:
		return replicaUnlockedReadOnly
	case v.Snap != nil && v.Snap.SuperReadOnly:
		return replicaUnlockedSuperOnly
	}
	return replicaUnlockedBothOff
}

// masterLockedAdvice ends the master_locked alert (spec 5.1): a master
// left under the promote lock (its candidate gone, or lock-master) is
// opened only by root on the master itself.
const masterLockedAdvice = "Bila master dikunci untuk promosi dan kandidatnya hilang, atau dikunci dengan lock-master, " +
	"buka kuncinya dengan menjalankan di server master: sudo dbpanel agent unlock-master"

// Statuses of a BackupVerdict.
const (
	BackupStatusUnset      = "unset"      // no backup folder set for the server
	BackupStatusUnknown    = "unknown"    // nothing known of the folder yet
	BackupStatusOK         = "ok"         // the newest file is fresh and not empty
	BackupStatusStale      = "stale"      // the newest file is older than the limit
	BackupStatusEmptyFile  = "empty_file" // the newest file has 0 bytes
	BackupStatusNone       = "none"       // the folder holds no file
	BackupStatusUnreadable = "unreadable" // the agent cannot read the folder (Reason)
)

// BackupVerdict is the panel's judgement of a server's backup folder:
// Status (BackupStatus...), the newest file's age now and its size (with
// ok, stale and empty_file), and the agent's reason (with unreadable).
type BackupVerdict struct {
	Status       string
	AgeSec, Size int64
	Reason       string
	// Truncated: the entry limit ended the scan after a file was found
	// (ok, stale, empty_file), so a newer file may not have been seen.
	Truncated bool
}

// JudgeBackup judges the backup folder of srv from the last report in v,
// at now, in this order (Ruling R15): no folder on the row is unset; no
// report, no backup state (an agent before it, or its scan off) or a scan
// pending is unknown; then the agent's status: unreadable, none, or, for
// ok, stale when the newest file's age (its age when the report was taken
// plus the time since) is over the row's limit, else empty_file when it
// has 0 bytes, else ok. A status the panel does not know is unknown.
func JudgeBackup(v View, srv store.Server, now time.Time) BackupVerdict {
	if srv.BackupDir == "" {
		return BackupVerdict{Status: BackupStatusUnset}
	}
	if v.Snap == nil || v.Snap.Backup == nil {
		return BackupVerdict{Status: BackupStatusUnknown}
	}
	b := v.Snap.Backup
	switch b.Status {
	case proto.BackupUnreadable:
		return BackupVerdict{Status: BackupStatusUnreadable, Reason: b.Reason}
	case proto.BackupNone:
		return BackupVerdict{Status: BackupStatusNone}
	case proto.BackupOK:
	default: // pending, or a status the panel does not know
		return BackupVerdict{Status: BackupStatusUnknown}
	}
	// The agent's numbers are not trusted (an honest agent sends neither
	// a negative nor a huge age): a negative age counts as 0, the sum
	// saturates instead of wrapping, and a size of 0 or less is empty.
	age := max(b.NewestAgeSec, 0)
	if since := int64(max(now.Sub(v.ReceivedAt), 0) / time.Second); age > math.MaxInt64-since {
		age = math.MaxInt64
	} else {
		age += since
	}
	out := BackupVerdict{Status: BackupStatusOK, AgeSec: age, Size: max(b.NewestSize, 0), Truncated: b.Truncated}
	switch {
	case age > int64(backupMaxAgeHours(srv))*3600:
		out.Status = BackupStatusStale
	case out.Size == 0:
		out.Status = BackupStatusEmptyFile
	}
	return out
}

// backupAlerting: a verdict that opens backup_stale.
func backupAlerting(status string) bool {
	switch status {
	case BackupStatusStale, BackupStatusEmptyFile, BackupStatusNone, BackupStatusUnreadable:
		return true
	}
	return false
}

// backupMaxAgeHours is the limit of srv's newest backup file, in hours;
// DefaultBackupMaxAgeHours for a row without one.
func backupMaxAgeHours(srv store.Server) int {
	if srv.BackupMaxAgeHours <= 0 {
		return DefaultBackupMaxAgeHours
	}
	return srv.BackupMaxAgeHours
}

// Backup texts of plan 5b-2b (G8a-G8d), word for word once the first %s
// is "master <name>" (or, on a server that is not a master, "server
// <name>": Ruling R19).
const (
	backupStaleText      = "Berkas terbaru di folder cadangan %s berumur %s (batas %d jam)."
	backupEmptyFileText  = "Berkas terbaru di folder cadangan %s kosong (0 byte)."
	backupNoneText       = "Folder cadangan %s tidak berisi berkas."
	backupUnreadableText = "Folder cadangan %s tidak bisa dibaca agent: %s."
)

// BackupTruncatedText follows the words of a verdict judged from a scan
// the agent's entry limit (10,000) ended after a file was found (Ruling
// R39): the judgement stands, and the operator learns why it may be
// wrong.
const BackupTruncatedText = "Folder ini berisi lebih dari 10.000 berkas, jadi agent hanya memeriksa sebagian dan berkas yang " +
	"lebih baru bisa terlewat. Arahkan folder cadangan ke subfolder yang berisi lebih sedikit berkas."

// withTruncated is text followed by BackupTruncatedText when b was judged
// from a scan cut short.
func withTruncated(text string, b BackupVerdict) string {
	if b.Truncated {
		return text + " " + BackupTruncatedText
	}
	return text
}

// backupReasonWords words why the agent cannot read a backup folder (G8d);
// any reason not listed reads as backupReasonOther.
var backupReasonWords = map[string]string{
	proto.BackupReasonMissing: "folder itu tidak ada",
	proto.BackupReasonNotDir:  "itu bukan folder",
	proto.BackupReasonDenied:  "izin ditolak",
	proto.BackupReasonHidden:  "folder itu tidak terlihat oleh layanan agent",
	proto.BackupReasonInvalid: "path-nya tidak sah",
	proto.BackupReasonTimeout: "pemindaian tidak selesai dalam 10 detik",
	proto.BackupReasonLimit:   "lebih dari 10.000 entri dan belum ada berkas yang ditemukan",
}

const backupReasonOther = "galat lain; lihat log agent"

// BackupMessage words a backup verdict of the master named master, whose
// limit is maxAgeHours (G8a-G8d): for backup_stale, the backup card and
// the gate's row. "" for unset, unknown and ok, which need no words.
func BackupMessage(b BackupVerdict, master string, maxAgeHours int) string {
	return BackupMessageAs(b, "master "+master, maxAgeHours)
}

// BackupMessageAs is BackupMessage with subject, the words that name the
// server ("master db1", or "server db2" on the backup card of a server
// that is not a master), in place of "master <name>".
func BackupMessageAs(b BackupVerdict, subject string, maxAgeHours int) string {
	switch b.Status {
	case BackupStatusStale:
		return withTruncated(fmt.Sprintf(backupStaleText, subject, staleAge(b.AgeSec, maxAgeHours), maxAgeHours), b)
	case BackupStatusEmptyFile:
		return withTruncated(fmt.Sprintf(backupEmptyFileText, subject), b)
	case BackupStatusNone:
		return fmt.Sprintf(backupNoneText, subject)
	case BackupStatusUnreadable:
		words, ok := backupReasonWords[b.Reason]
		if !ok {
			words = backupReasonOther
		}
		return fmt.Sprintf(backupUnreadableText, subject, words)
	}
	return ""
}

// staleAge is the age in G8a (Ruling R18): within the first hour past the
// limit, BackupAge (rounded down) would read as the limit itself, so it
// is "lebih dari <limit> jam"; otherwise BackupAge. Never rounded up (an
// age the file does not have) and no minutes (the text of an open alert
// would change every minute).
func staleAge(sec int64, maxAgeHours int) string {
	if sec/3600 <= int64(maxAgeHours) {
		return fmt.Sprintf("lebih dari %d jam", maxAgeHours)
	}
	return BackupAge(sec)
}

// BackupAge words the age of a backup file in whole units, rounded down
// so a message changes at most once an hour: minutes under an hour, hours
// under three days, then days and hours ("3 hari 2 jam", "4 hari"): the
// plain age, as the backup card writes it.
func BackupAge(sec int64) string {
	sec = max(sec, 0)
	hours := sec / 3600
	switch {
	case hours < 1:
		return fmt.Sprintf("%d menit", sec/60)
	case hours < 72:
		return fmt.Sprintf("%d jam", hours)
	case hours%24 == 0:
		return fmt.Sprintf("%d hari", hours/24)
	}
	return fmt.Sprintf("%d hari %d jam", hours/24, hours%24)
}
