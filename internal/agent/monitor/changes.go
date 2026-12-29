package monitor

import (
	"time"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Thresholds whose crossing is a change worth reporting at once.
const (
	diskWarnPct = 85 // percent of the data directory's file system in use
	diskCritPct = 95
	connWarnPct = 80 // threads_connected as a percent of max_connections
)

// changed reports whether cur differs from prev, the last reported
// snapshot, in a way the panel must hear about at once (spec 5.1 "Kapan
// melapor"): MySQL reachability, the read-only locks, the replication
// threads, their errors and source, RestartReadOnly (M-2), the pins
// (spec 5.12: a master pinned at last closes master_unpinned at once), lag
// crossing lagThreshold (an unknown lag is a state of its own), the binlog
// dump threads, disk use crossing diskWarn or diskCrit percent,
// connections crossing connPct percent of max_connections, a restart (uptime went down), the start lock's state
// (startLockChanged) and the state of the quarantine's starts
// (startResultChanged), performance_schema (by value, not pointer) and
// the backup folder's state (backupChanged) and the hold of a replica
// after a promote that did not finish (HeldSince: appeared, went or
// began anew), and the lift status lines (PutBackPending appeared or
// went; its blockers move on every reading; LiftEscalated by its text) and
// the recorded replica ports (their number, and the full mark) and the
// answer of the process check.
// The agent's clock
// (ClockUnixMS) moves on every reading and is not a change. An empty prev
// is always a change.
func changed(prev, cur proto.HealthSnapshot, lagThreshold time.Duration, diskWarn, diskCrit, connPct int) bool {
	if prev == (proto.HealthSnapshot{}) {
		return true
	}
	switch {
	case prev.MySQLOK != cur.MySQLOK,
		prev.MySQLRefused != cur.MySQLRefused,
		(prev.MySQLError == "") != (cur.MySQLError == ""),
		prev.ReadOnly != cur.ReadOnly,
		prev.SuperReadOnly != cur.SuperReadOnly,
		prev.RestartReadOnly != cur.RestartReadOnly,
		prev.BinlogDumpThreads != cur.BinlogDumpThreads,
		prev.RolePin != cur.RolePin, prev.SourcePin != cur.SourcePin,
		(prev.PinError == "") != (cur.PinError == ""),
		prev.QuarantineRecords != cur.QuarantineRecords,
		prev.QuarantinePromotion != cur.QuarantinePromotion, prev.RootRelease != cur.RootRelease,
		prev.RootReleaseAt != cur.RootReleaseAt,
		diskLevel(prev, diskWarn, diskCrit) != diskLevel(cur, diskWarn, diskCrit),
		connHigh(prev, connPct) != connHigh(cur, connPct),
		prev.MySQLOK && cur.MySQLOK && cur.UptimeSec < prev.UptimeSec,
		startLockChanged(prev.StartLock, cur.StartLock),
		startResultChanged(prev.StartResult, cur.StartResult),
		prev.StartLogUnread != cur.StartLogUnread, prev.StartLogChecked != cur.StartLogChecked,
		boolPtrChanged(prev.PerfSchema, cur.PerfSchema),
		backupChanged(prev.Backup, cur.Backup),
		prev.HeldSince != cur.HeldSince,
		prev.ReplicaPorts != cur.ReplicaPorts, prev.ReplicaPortsFullSince != cur.ReplicaPortsFullSince,
		(prev.PutBackPending == "") != (cur.PutBackPending == ""),
		prev.LiftEscalated != cur.LiftEscalated,
		prev.PromoteLockClaimed != cur.PromoteLockClaimed,
		prev.ProcessCheck != cur.ProcessCheck, prev.ProcessReason != cur.ProcessReason,
		stringPtrChanged(prev.OpenNeedsRoot, cur.OpenNeedsRoot),
		prev.OpenNeedsRootKind != cur.OpenNeedsRootKind:
		return true
	}
	return replicaChanged(prev.Replica, cur.Replica, lagThreshold)
}

// stringPtrChanged: the value appeared, went, or changed.
func stringPtrChanged(prev, cur *string) bool {
	if (prev == nil) != (cur == nil) {
		return true
	}
	return prev != nil && *prev != *cur
}

// boolPtrChanged: the value appeared, went, or changed; two pointers to
// the same value are not a change.
func boolPtrChanged(prev, cur *bool) bool {
	if (prev == nil) != (cur == nil) {
		return true
	}
	return prev != nil && *prev != *cur
}

// backupChanged: the backup state appeared or went, or its Status or
// Reason changed. The age, size, Truncated and ScanAgoSec alone are not a
// change, or every reading would be one.
func backupChanged(prev, cur *proto.BackupState) bool {
	if (prev == nil) != (cur == nil) {
		return true
	}
	return prev != nil && (prev.Status != cur.Status || prev.Reason != cur.Reason)
}

// startLockChanged: the start lock appeared or went, or its Present,
// Locked or Reason changed; master_start_unguarded follows it.
func startLockChanged(prev, cur *proto.StartLockState) bool {
	if (prev == nil) != (cur == nil) {
		return true
	}
	if prev == nil {
		return false
	}
	return prev.Present != cur.Present || prev.Locked != cur.Locked || prev.Reason != cur.Reason
}

// startResultChanged: the start state appeared or went, or its worst
// result, the worst start's id, or any kind's id or over flag changed;
// the panel's start alerts follow it. The ages are not compared.
func startResultChanged(prev, cur *proto.StartResultState) bool {
	if (prev == nil) != (cur == nil) {
		return true
	}
	if prev == nil {
		return false
	}
	if prev.Result != cur.Result || prev.StartID != cur.StartID || len(prev.Kinds) != len(cur.Kinds) {
		return true
	}
	for i, k := range prev.Kinds {
		c := cur.Kinds[i]
		if k.Kind != c.Kind || k.StartID != c.StartID || k.Over != c.Over {
			return true
		}
	}
	return false
}

// replicaChanged compares the replication fields that are reported at once.
func replicaChanged(prev, cur *proto.ReplicaStatus, lagThreshold time.Duration) bool {
	if (prev == nil) != (cur == nil) {
		return true
	}
	if prev == nil {
		return false
	}
	return prev.IORunning != cur.IORunning ||
		prev.SQLRunning != cur.SQLRunning ||
		prev.LastIOErrno != cur.LastIOErrno ||
		prev.LastSQLErrno != cur.LastSQLErrno ||
		prev.SourceHost != cur.SourceHost ||
		prev.SourcePort != cur.SourcePort ||
		lagState(prev, lagThreshold) != lagState(cur, lagThreshold)
}

// Lag states.
const (
	lagUnknown = iota
	lagBelow
	lagAtOrAbove
)

func lagState(r *proto.ReplicaStatus, threshold time.Duration) int {
	switch {
	case r.SecondsBehind == nil:
		return lagUnknown
	case time.Duration(*r.SecondsBehind)*time.Second >= threshold:
		return lagAtOrAbove
	default:
		return lagBelow
	}
}

// diskLevel is 0 below warn percent used (or when the size is unknown), 1
// from warn and 2 from crit.
func diskLevel(s proto.HealthSnapshot, warn, crit int) int {
	if s.DiskTotal == 0 {
		return 0
	}
	used := s.DiskTotal - min(s.DiskFree, s.DiskTotal)
	switch {
	case used*100 >= uint64(crit)*s.DiskTotal:
		return 2
	case used*100 >= uint64(warn)*s.DiskTotal:
		return 1
	default:
		return 0
	}
}

// connHigh reports whether threads_connected is at least pct percent of
// max_connections.
func connHigh(s proto.HealthSnapshot, pct int) bool {
	return s.MaxConnections > 0 && s.ThreadsConnected*100 >= pct*s.MaxConnections
}
