package monitor

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

var (
	now = time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	th  = Thresholds{
		Lag:             60 * time.Second,
		DisconnectAlert: 3 * time.Minute,
		DownAfter:       30 * time.Second,
		StaleAfter:      90 * time.Second,
	}
)

func i64(v int64) *int64 { return &v }

// healthyReplica is an input that derives to Sinkron; each case mutates it.
func healthyReplica() ReplicaInput {
	return ReplicaInput{
		State:       "ready",
		AgentOnline: true,
		ReceivedAt:  now.Add(-5 * time.Second),
		Now:         now,
		Snap: &proto.HealthSnapshot{
			MySQLOK:       true,
			ReadOnly:      true,
			SuperReadOnly: true,
			Replica: &proto.ReplicaStatus{
				IORunning: "Yes", SQLRunning: "Yes", SecondsBehind: i64(0),
			},
		},
	}
}

func TestDeriveReplicaPriority(t *testing.T) {
	cases := []struct {
		name     string
		mutate   func(in *ReplicaInput)
		wantCode string
		wantSev  Severity
	}{
		{"synced", func(in *ReplicaInput) {}, StatusSynced, SevOK},
		{"state creating", func(in *ReplicaInput) { in.State = "creating" }, StatusNotReady, SevNeutral},
		{"state resyncing", func(in *ReplicaInput) { in.State = "resyncing" }, StatusNotReady, SevNeutral},
		{"state failed", func(in *ReplicaInput) { in.State = "failed" }, StatusNotReady, SevNeutral},
		{"state changing", func(in *ReplicaInput) { in.State = "changing" }, StatusNotReady, SevNeutral},
		{"state attention is judged on health", func(in *ReplicaInput) { in.State = "attention" }, StatusSynced, SevOK},
		{"not ready beats offline", func(in *ReplicaInput) {
			in.State = "creating"
			in.AgentOnline = false
			in.OfflineSince = now.Add(-time.Hour)
		}, StatusNotReady, SevNeutral},
		{"offline over 30s", func(in *ReplicaInput) {
			in.AgentOnline = false
			in.OfflineSince = now.Add(-31 * time.Second)
		}, StatusAgentOffline, SevCrit},
		{"offline under 30s is not yet offline", func(in *ReplicaInput) {
			in.AgentOnline = false
			in.OfflineSince = now.Add(-10 * time.Second)
		}, StatusSynced, SevOK},
		{"offline beats needs upgrade", func(in *ReplicaInput) {
			in.AgentOnline = false
			in.OfflineSince = now.Add(-time.Minute)
			in.NeedsUpgrade = true
		}, StatusAgentOffline, SevCrit},
		{"needs upgrade", func(in *ReplicaInput) { in.NeedsUpgrade = true }, StatusNeedsUpgrade, SevNeutral},
		{"needs upgrade beats unreachable", func(in *ReplicaInput) {
			in.NeedsUpgrade = true
			in.Snap = &proto.HealthSnapshot{MySQLOK: false}
		}, StatusNeedsUpgrade, SevNeutral},
		{"no snapshot", func(in *ReplicaInput) { in.Snap = nil }, StatusUnreachable, SevCrit},
		{"mysql down", func(in *ReplicaInput) {
			in.Snap = &proto.HealthSnapshot{MySQLOK: false, MySQLError: "Error 1045: Access denied"}
		}, StatusUnreachable, SevCrit},
		{"sql stopped with errno", func(in *ReplicaInput) {
			in.Snap.Replica.SQLRunning = "No"
			in.Snap.Replica.LastSQLErrno = 1062
		}, StatusStopped, SevCrit},
		{"io stopped with errno", func(in *ReplicaInput) {
			in.Snap.Replica.IORunning = "No"
			in.Snap.Replica.LastIOErrno = 1045
		}, StatusStopped, SevCrit},
		{"paused through panel", func(in *ReplicaInput) {
			in.Paused = true
			in.Snap.Replica.SQLRunning = "No"
			in.Snap.Replica.IORunning = "No"
		}, StatusPaused, SevWarn},
		{"stopped with errno even when paused", func(in *ReplicaInput) {
			in.Paused = true
			in.Snap.Replica.SQLRunning = "No"
			in.Snap.Replica.LastSQLErrno = 1032
		}, StatusStopped, SevCrit},
		{"io connecting", func(in *ReplicaInput) { in.Snap.Replica.IORunning = "Connecting" }, StatusDisconnected, SevWarn},
		{"io no without errno while sql yes, for long", func(in *ReplicaInput) {
			in.Snap.Replica.IORunning = "No"
			in.DisconnectedSince = now.Add(-5 * time.Minute)
		}, StatusStoppedOutside, SevCrit},
		{"stopped beats disconnected", func(in *ReplicaInput) {
			in.Snap.Replica.SQLRunning = "No"
			in.Snap.Replica.IORunning = "Connecting"
			in.Snap.Replica.LastSQLErrno = 1062
		}, StatusStopped, SevCrit},
		{"lag at threshold", func(in *ReplicaInput) { in.Snap.Replica.SecondsBehind = i64(60) }, StatusLagging, SevWarn},
		{"lag below threshold", func(in *ReplicaInput) { in.Snap.Replica.SecondsBehind = i64(59) }, StatusSynced, SevOK},
		{"lag unknown while both threads yes", func(in *ReplicaInput) { in.Snap.Replica.SecondsBehind = nil }, StatusLagging, SevWarn},
		{"disconnected beats lagging", func(in *ReplicaInput) {
			in.Snap.Replica.IORunning = "Connecting"
			in.Snap.Replica.SecondsBehind = i64(500)
		}, StatusDisconnected, SevWarn},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := healthyReplica()
			c.mutate(&in)
			got := DeriveReplica(in, th)
			if got.Code != c.wantCode || got.Severity != c.wantSev {
				t.Errorf("got %q/%v (%s), want %q/%v", got.Code, got.Severity, got.Detail, c.wantCode, c.wantSev)
			}
			if got.Detail == "" {
				t.Errorf("Detail is empty for %q", got.Code)
			}
		})
	}
}

func TestStoppedOutsidePanel(t *testing.T) {
	in := healthyReplica()
	in.Snap.Replica.SQLRunning = "No"
	in.Snap.Replica.IORunning = "No"
	got := DeriveReplica(in, th)
	if got.Code != StatusStoppedOutside || got.Severity != SevCrit {
		t.Errorf("got %q/%v, want %q/crit", got.Code, got.Severity, StatusStoppedOutside)
	}
}

func TestUnreachableDetailIsMySQLError(t *testing.T) {
	in := healthyReplica()
	in.Snap = &proto.HealthSnapshot{MySQLOK: false, MySQLError: "Error 1227: Access denied; you need the SUPER privilege"}
	got := DeriveReplica(in, th)
	if got.Detail != in.Snap.MySQLError {
		t.Errorf("Detail = %q, want the MySQL error verbatim", got.Detail)
	}
}

func TestDisconnectedTurnsCritAfter3Min(t *testing.T) {
	cases := []struct {
		name       string
		since      time.Time
		wantSev    Severity
		wantDetail string
	}{
		{"just started", now.Add(-20 * time.Second), SevWarn, "Terputus 20 detik; MySQL akan menyambung sendiri"},
		{"2 minutes", now.Add(-2 * time.Minute), SevWarn, "Terputus 2 menit"},
		{"exactly 3 minutes", now.Add(-3 * time.Minute), SevCrit, "Terputus 3 menit"},
		{"4 minutes", now.Add(-4 * time.Minute), SevCrit, "Terputus 4 menit; MySQL akan menyambung sendiri"},
		{"since unknown", time.Time{}, SevWarn, "Terputus"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := healthyReplica()
			in.Snap.Replica.IORunning = "Connecting"
			in.DisconnectedSince = c.since
			got := DeriveReplica(in, th)
			if got.Code != StatusDisconnected || got.Severity != c.wantSev {
				t.Errorf("got %q/%v, want %q/%v", got.Code, got.Severity, StatusDisconnected, c.wantSev)
			}
			if !strings.HasPrefix(got.Detail, c.wantDetail) {
				t.Errorf("Detail = %q, want prefix %q", got.Detail, c.wantDetail)
			}
		})
	}
}

// TestGTIDGapKnownOnlyWhenComputed: without the master's GTID set, or
// for a replica not judged, the gap is unknown (not zero transactions).
func TestGTIDGapKnownOnlyWhenComputed(t *testing.T) {
	if got := DeriveReplica(healthyReplica(), th); got.GTIDGapKnown {
		t.Errorf("gap known without the master's GTID set: %+v", got)
	}
	in := healthyReplica()
	in.MasterGTIDExecuted = "aaaa:1-5"
	in.Snap.Replica.RetrievedGTID = "aaaa:1-5"
	if got := DeriveReplica(in, th); !got.GTIDGapKnown || got.GTIDGap != 0 {
		t.Errorf("gap against the master = %d known %v, want 0 known", got.GTIDGap, got.GTIDGapKnown)
	}
	in.State = "resyncing"
	if got := DeriveReplica(in, th); got.GTIDGapKnown {
		t.Errorf("gap known for a replica being resynced: %+v", got)
	}
}

func TestLaggingByGTIDGap(t *testing.T) {
	const master = "aaaa:1-110"
	mk := func(gapSince time.Time) ReplicaInput {
		in := healthyReplica()
		in.MasterGTIDExecuted = master
		in.Snap.Replica.RetrievedGTID = "aaaa:1-98" // 12 missing, seconds_behind stays 0
		in.GapSince = gapSince
		return in
	}
	t.Run("gap longer than threshold", func(t *testing.T) {
		got := DeriveReplica(mk(now.Add(-3*time.Minute)), th)
		if got.Code != StatusLagging || got.Severity != SevWarn {
			t.Fatalf("got %q/%v, want Ketinggalan", got.Code, got.Severity)
		}
		if got.GTIDGap != 12 || !got.GTIDGapKnown {
			t.Errorf("GTIDGap = %d (known %v), want 12", got.GTIDGap, got.GTIDGapKnown)
		}
		if want := "Tertinggal 12 transaksi selama 3 menit"; got.Detail != want {
			t.Errorf("Detail = %q, want %q", got.Detail, want)
		}
	})
	t.Run("gap younger than threshold", func(t *testing.T) {
		got := DeriveReplica(mk(now.Add(-10*time.Second)), th)
		if got.Code != StatusSynced {
			t.Errorf("got %q, want Sinkron", got.Code)
		}
		if got.GTIDGap != 12 {
			t.Errorf("GTIDGap = %d, want 12 (reported even when not lagging)", got.GTIDGap)
		}
	})
	t.Run("executed GTIDs count as received", func(t *testing.T) {
		in := mk(now.Add(-3 * time.Minute))
		in.Snap.Replica.RetrievedGTID = "aaaa:90-98"
		in.Snap.Replica.ExecutedGTID = "aaaa:1-89"
		got := DeriveReplica(in, th)
		if got.GTIDGap != 12 {
			t.Errorf("GTIDGap = %d, want 12", got.GTIDGap)
		}
	})
	t.Run("no master reading means no gap", func(t *testing.T) {
		in := mk(now.Add(-3 * time.Minute))
		in.MasterGTIDExecuted = ""
		got := DeriveReplica(in, th)
		if got.Code != StatusSynced || got.GTIDGap != 0 {
			t.Errorf("got %q gap %d, want Sinkron/0", got.Code, got.GTIDGap)
		}
	})
}

func TestLagDetailAndLagSec(t *testing.T) {
	in := healthyReplica()
	in.Snap.Replica.SecondsBehind = i64(97)
	got := DeriveReplica(in, th)
	if got.Detail != "Tertinggal 97 detik" {
		t.Errorf("Detail = %q", got.Detail)
	}
	if got.LagSec == nil || *got.LagSec != 97 {
		t.Errorf("LagSec = %v, want 97", got.LagSec)
	}
}

func TestLockLost(t *testing.T) {
	in := healthyReplica()
	in.Snap.SuperReadOnly = false
	got := DeriveReplica(in, th)
	if !got.LockLost || got.Code != StatusSynced {
		t.Errorf("got lockLost=%v code=%q, want true/Sinkron", got.LockLost, got.Code)
	}
	// Independent of the status: also shown next to Berhenti.
	in.Snap.Replica.SQLRunning = "No"
	in.Snap.Replica.LastSQLErrno = 1062
	if got := DeriveReplica(in, th); !got.LockLost || got.Code != StatusStopped {
		t.Errorf("got lockLost=%v code=%q, want true/Berhenti", got.LockLost, got.Code)
	}
	// Not claimed when MySQL does not answer.
	in.Snap = &proto.HealthSnapshot{MySQLOK: false}
	if got := DeriveReplica(in, th); got.LockLost {
		t.Error("LockLost true although MySQL does not answer")
	}
	if got := DeriveReplica(healthyReplica(), th); got.LockLost {
		t.Error("LockLost true although super_read_only is on")
	}
}

func TestStaleReportIsAgentOffline(t *testing.T) {
	in := healthyReplica()
	in.ReceivedAt = now.Add(-2 * time.Minute) // agent still "online" but silent
	got := DeriveReplica(in, th)
	if got.Code != StatusAgentOffline || got.Severity != SevCrit {
		t.Errorf("got %q/%v, want Agent offline/crit", got.Code, got.Severity)
	}
	in.ReceivedAt = now.Add(-30 * time.Second)
	if got := DeriveReplica(in, th); got.Code != StatusSynced {
		t.Errorf("fresh report: got %q, want Sinkron", got.Code)
	}
}

func healthyMaster() MasterInput {
	return MasterInput{
		AgentOnline: true,
		ReceivedAt:  now.Add(-5 * time.Second),
		Now:         now,
		Snap:        &proto.HealthSnapshot{MySQLOK: true},
	}
}

func TestDeriveMasterDownAfterThreshold(t *testing.T) {
	t.Run("agent offline before DownAfter", func(t *testing.T) {
		in := healthyMaster()
		in.AgentOnline = false
		in.OfflineSince = now.Add(-31 * time.Second)
		th2 := th
		th2.DownAfter = time.Minute
		got := DeriveMaster(in, th2)
		if got.Code != StatusAgentOffline || got.Severity != SevCrit {
			t.Errorf("got %q/%v, want Agent offline/crit", got.Code, got.Severity)
		}
	})
	t.Run("agent offline past DownAfter", func(t *testing.T) {
		in := healthyMaster()
		in.AgentOnline = false
		in.OfflineSince = now.Add(-3 * time.Minute)
		in.ReplicasDisconnected = 2
		got := DeriveMaster(in, th)
		if got.Code != StatusDown || got.Severity != SevCrit {
			t.Fatalf("got %q/%v, want Diduga tumbang/crit", got.Code, got.Severity)
		}
		for _, w := range []string{"(agent offline)", "agent tidak terhubung 3 menit", "dan 2 replika kehilangan koneksi"} {
			if !strings.Contains(got.Detail, w) {
				t.Errorf("Detail %q lacks %q", got.Detail, w)
			}
		}
	})
	t.Run("agent offline past DownAfter without replicas", func(t *testing.T) {
		in := healthyMaster()
		in.AgentOnline = false
		in.OfflineSince = now.Add(-3 * time.Minute)
		got := DeriveMaster(in, th)
		if got.Code != StatusDown || strings.Contains(got.Detail, "replika") {
			t.Errorf("got %q %q, want Diduga tumbang without replica mention", got.Code, got.Detail)
		}
	})
	t.Run("mysql down before DownAfter", func(t *testing.T) {
		in := healthyMaster()
		in.Snap = &proto.HealthSnapshot{MySQLOK: false, MySQLError: "connection refused"}
		in.UnreachableSince = now.Add(-10 * time.Second)
		got := DeriveMaster(in, th)
		if got.Code != StatusUnreachable || got.Severity != SevCrit || got.Detail != "connection refused" {
			t.Errorf("got %q/%v %q", got.Code, got.Severity, got.Detail)
		}
	})
	t.Run("mysql down past DownAfter", func(t *testing.T) {
		in := healthyMaster()
		in.Snap = &proto.HealthSnapshot{MySQLOK: false, MySQLError: "connection refused"}
		in.UnreachableSince = now.Add(-2 * time.Minute)
		in.ReplicasDisconnected = 1
		got := DeriveMaster(in, th)
		if got.Code != StatusDown || got.Severity != SevCrit {
			t.Fatalf("got %q/%v", got.Code, got.Severity)
		}
		for _, w := range []string{"(MySQL tidak menjawab)", "1 replika kehilangan koneksi"} {
			if !strings.Contains(got.Detail, w) {
				t.Errorf("Detail %q lacks %q", got.Detail, w)
			}
		}
	})
	t.Run("stale report", func(t *testing.T) {
		in := healthyMaster()
		in.ReceivedAt = now.Add(-5 * time.Minute)
		got := DeriveMaster(in, th)
		if got.Code != StatusDown {
			t.Errorf("got %q, want Diduga tumbang (silent agent past DownAfter)", got.Code)
		}
	})
	t.Run("needs upgrade", func(t *testing.T) {
		in := healthyMaster()
		in.NeedsUpgrade = true
		got := DeriveMaster(in, th)
		if got.Code != StatusNeedsUpgrade || got.Severity != SevNeutral {
			t.Errorf("got %q/%v", got.Code, got.Severity)
		}
	})
	t.Run("healthy", func(t *testing.T) {
		got := DeriveMaster(healthyMaster(), th)
		if got.Code != StatusHealthy || got.Severity != SevOK {
			t.Errorf("got %q/%v", got.Code, got.Severity)
		}
	})
}

func TestMasterLocked(t *testing.T) {
	in := healthyMaster()
	in.Snap.SuperReadOnly = true
	got := DeriveMaster(in, th)
	if got.Code != StatusLocked || got.Severity != SevCrit {
		t.Errorf("got %q/%v, want Terkunci/crit", got.Code, got.Severity)
	}
}

// TestMasterStatusFlagCombinations: the master status reads both MySQL
// read-only flags (spec 5.4 step 3). A master with only read_only ON
// refuses every application write (ERROR 1290) and must not read as
// healthy; super_read_only ON with read_only OFF (left by an older agent's
// unlock after a restart) reads as locked so "Buka kunci master" is offered,
// with its own explanation.
func TestMasterStatusFlagCombinations(t *testing.T) {
	cases := []struct {
		readOnly, superReadOnly bool
		code, detail            string
	}{
		{false, false, StatusHealthy, "Master menjawab dan bisa ditulisi"},
		{true, true, StatusLocked, "Master dikunci (super_read_only aktif); aplikasi tidak bisa menulis"},
		{false, true, StatusLocked, "Pengaturan hanya-baca MySQL master ini tidak sejalan: super_read_only ON tetapi read_only OFF. Tekan Buka kunci master untuk membereskannya."},
		{true, false, StatusLocked, "Master dikunci (read_only aktif, super_read_only mati): akun aplikasi tanpa hak SUPER tidak bisa menulis"},
	}
	for _, c := range cases {
		in := healthyMaster()
		in.Snap.ReadOnly, in.Snap.SuperReadOnly = c.readOnly, c.superReadOnly
		got := DeriveMaster(in, th)
		if got.Code != c.code || got.Detail != c.detail {
			t.Errorf("read_only=%v super_read_only=%v: got %q/%q, want %q/%q",
				c.readOnly, c.superReadOnly, got.Code, got.Detail, c.code, c.detail)
		}
	}
}

func TestSeverityOf(t *testing.T) {
	cases := map[string]Severity{
		StatusNotReady: SevNeutral, StatusNeedsUpgrade: SevNeutral,
		StatusAgentOffline: SevCrit, StatusUnreachable: SevCrit, StatusStopped: SevCrit,
		StatusStoppedOutside: SevCrit, StatusDown: SevCrit,
		StatusPaused: SevWarn, StatusDisconnected: SevWarn, StatusLagging: SevWarn, StatusLocked: SevCrit,
		StatusSynced: SevOK, StatusHealthy: SevOK,
		"tidak dikenal": SevNeutral,
	}
	for code, want := range cases {
		if got := SeverityOf(code); got != want {
			t.Errorf("SeverityOf(%q) = %v, want %v", code, got, want)
		}
	}
}

func TestGTIDGapParsing(t *testing.T) {
	cases := []struct {
		name            string
		master, replica string
		want            int
	}{
		{"identical", "aaaa:1-10", "aaaa:1-10", 0},
		{"replica behind", "aaaa:1-110", "aaaa:1-98", 12},
		{"replica ahead", "aaaa:1-10", "aaaa:1-20", 0},
		{"single numbers", "aaaa:5", "aaaa:4", 1},
		{"multiple intervals", "aaaa:1-5:7-9", "aaaa:1-5", 3},
		{"hole in replica", "aaaa:1-10", "aaaa:1-3:6-10", 2},
		{"multiple uuids", "aaaa:1-5,bbbb:1-3", "aaaa:1-5,bbbb:1", 2},
		{"uuid unknown to replica", "aaaa:1-5,bbbb:1-3", "aaaa:1-5", 3},
		{"newlines and spaces", "aaaa:1-5,\nbbbb:1-3", " aaaa:1-5,\n bbbb:1-3 ", 0},
		{"case insensitive uuid", "AAAA:1-5", "aaaa:1-3", 2},
		{"replica spread over two sets", "aaaa:1-10", "aaaa:1-5,aaaa:6-8", 2},
		{"empty master", "", "aaaa:1-5", 0},
		{"empty replica", "aaaa:1-5", "", 0},
		{"both empty", "", "", 0},
		{"whitespace only", "  \n", "aaaa:1", 0},
		{"unparsable master", "aaaa:x-5", "aaaa:1-3", 0},
		{"unparsable replica", "aaaa:1-5", "garbage", 0},
		{"reversed range", "aaaa:9-5", "aaaa:1", 0},
		{"zero start", "aaaa:0-5", "aaaa:1", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := GTIDGap(c.master, c.replica); got != c.want {
				t.Errorf("GTIDGap(%q, %q) = %d, want %d", c.master, c.replica, got, c.want)
			}
		})
	}
}

func TestMasterNeedsUpgradeBeatsUnreachable(t *testing.T) {
	// A pre-Plan-3 agent never sends snapshots: neutral, never a false crit.
	in := healthyMaster()
	in.NeedsUpgrade = true
	in.Snap = nil
	in.UnreachableSince = now.Add(-time.Hour)
	got := DeriveMaster(in, th)
	if got.Code != StatusNeedsUpgrade || got.Severity != SevNeutral {
		t.Errorf("got %q/%v, want Agent perlu dimutakhirkan/neutral", got.Code, got.Severity)
	}
}

func TestPausedIOOnlyWithoutErrnoIsDihentikan(t *testing.T) {
	in := healthyReplica()
	in.Paused = true
	in.Snap.Replica.IORunning = "No" // SQL thread still Yes, no errno
	got := DeriveReplica(in, th)
	if got.Code != StatusPaused || got.Severity != SevWarn {
		t.Errorf("got %q/%v, want Dihentikan/warn", got.Code, got.Severity)
	}
	in.Paused = false // not paused: stopped from outside, never "Terputus"
	in.DisconnectedSince = now.Add(-5 * time.Minute)
	if got := DeriveReplica(in, th); got.Code != StatusStoppedOutside {
		t.Errorf("unpaused: got %q, want %q", got.Code, StatusStoppedOutside)
	}
}

// TestStoppedReceiverIsNotSelfReconnecting (M5): MySQL retries a lost
// connection with the IO thread shown as Connecting; a receiver shown as No
// without an error is stopped, and MySQL does not start it again. Its
// status and detail must not promise a reconnect.
func TestStoppedReceiverIsNotSelfReconnecting(t *testing.T) {
	in := healthyReplica()
	in.Snap.Replica.IORunning = "No" // SQL thread Yes, no errno
	in.DisconnectedSince = now.Add(-5 * time.Minute)
	got := DeriveReplica(in, th)
	if got.Code != StatusStoppedOutside || got.Severity != SevCrit {
		t.Fatalf("got %q/%v, want %q/crit", got.Code, got.Severity, StatusStoppedOutside)
	}
	if want := "Penerima replikasi (thread IO) berhenti tanpa lewat panel"; got.Detail != want {
		t.Errorf("Detail = %q, want %q", got.Detail, want)
	}
	if strings.Contains(got.Detail, "menyambung") {
		t.Errorf("Detail promises a reconnect: %q", got.Detail)
	}
	// Held: the agent's hold reads Ditahan, as for any other stop.
	in.Snap.HeldSince = now.Unix()
	if got := DeriveReplica(in, th); got.Code != StatusHeld {
		t.Errorf("held: got %q, want %q", got.Code, StatusHeld)
	}
	// Connecting stays what it was: MySQL is retrying.
	in = healthyReplica()
	in.Snap.Replica.IORunning = "Connecting"
	if got := DeriveReplica(in, th); got.Code != StatusDisconnected || !strings.Contains(got.Detail, "MySQL akan menyambung sendiri") {
		t.Errorf("connecting: got %q (%s)", got.Code, got.Detail)
	}
}

func TestMissingReplicationConfig(t *testing.T) {
	in := healthyReplica()
	in.Snap.Replica = nil
	got := DeriveReplica(in, th)
	if got.Code != StatusStoppedOutside || got.Severity != SevCrit {
		t.Fatalf("got %q/%v, want Berhenti (di luar panel)/crit", got.Code, got.Severity)
	}
	if want := "konfigurasi replikasi tidak ditemukan di MySQL"; got.Detail != want {
		t.Errorf("Detail = %q, want %q", got.Detail, want)
	}
}

func TestLockLostOnlyForJudgedReplicas(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(in *ReplicaInput)
	}{
		{"creating", func(in *ReplicaInput) { in.State = "creating" }},
		{"resyncing", func(in *ReplicaInput) { in.State = "resyncing" }},
		{"agent offline", func(in *ReplicaInput) {
			in.AgentOnline = false
			in.OfflineSince = now.Add(-time.Minute)
		}},
		{"needs upgrade", func(in *ReplicaInput) { in.NeedsUpgrade = true }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := healthyReplica()
			in.Snap.SuperReadOnly = false
			in.Snap.Replica.SecondsBehind = i64(500)
			in.MasterGTIDExecuted = "aaaa:1-10"
			c.mutate(&in)
			got := DeriveReplica(in, th)
			if got.LockLost || got.LagSec != nil || got.GTIDGap != 0 {
				t.Errorf("%s: LockLost=%v LagSec=%v GTIDGap=%d, want zero values", got.Code, got.LockLost, got.LagSec, got.GTIDGap)
			}
		})
	}
}

func TestQuarantinedStatusAndExplain(t *testing.T) {
	if StatusQuarantined != "Master lama (dikarantina)" {
		t.Fatalf("StatusQuarantined = %q", StatusQuarantined)
	}
	done := DeriveQuarantined(false)
	if done.Code != StatusQuarantined || done.Severity != SevNeutral || !strings.Contains(done.Detail, "dikarantina") {
		t.Fatalf("quarantined = %+v", done)
	}
	pending := DeriveQuarantined(true)
	if pending.Code != StatusQuarantined || pending.Severity != SevWarn || !strings.Contains(pending.Detail, "belum dikarantina") {
		t.Fatalf("quarantine pending = %+v", pending)
	}
	exp, ok := ExplainStatus(StatusQuarantined, false)
	if !ok || exp.Text == "" || exp.Advice == "" || !strings.Contains(exp.Text, "master lama") {
		t.Fatalf("ExplainStatus(quarantined) = %+v, %v", exp, ok)
	}
	if _, ok := ExplainStatus(StatusSynced, false); ok {
		t.Fatal("ExplainStatus(Sinkron) explains, want nothing")
	}

	// The Monitor reads the role from the store: after a promotion the old
	// master is quarantined, whatever its agent reports, and its master
	// alerts close without a recovery.
	r := newRig(t)
	mID, topo := r.master("db-master")
	rID := r.replica("db-replica", topo)
	ma := r.agent(mID, true, masterSnap(srcUUID+":1-100")).attach()
	r.agent(rID, true, replicaSnap(srcUUID+":1-100")).attach()
	ma.setSnap(func(s *proto.HealthSnapshot) { s.MySQLOK = false })
	for range 3 {
		ma.send()
		r.clk.Add(20 * time.Second)
		r.m.tick()
	}
	if !r.isOpen(mID, KindMasterDown) {
		t.Fatal("master_down not open before the promotion")
	}
	if err := r.st.SwapMaster(topo.ID, mID, rID, "10.0.0.2", 3306, "job:test", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.AddPromotion(store.Promotion{TopologyID: topo.ID, Mode: "emergency", OldMasterServerID: mID,
		NewMasterServerID: rID, StartedAt: r.clk.Now(), Status: "done",
		ReplicasJSON: `[{"server_id":` + itoa(mID) + `,"role":"old_master","state":"quarantined"}]`}); err != nil {
		t.Fatal(err)
	}
	r.m.tick()
	v := r.view(mID)
	if v.Role != store.RoleQuarantined || v.Status.Code != StatusQuarantined || v.Status.Severity != SevNeutral {
		t.Fatalf("old master view = role %q status %+v", v.Role, v.Status)
	}
	as := r.alerts(mID, KindMasterDown)
	if len(as) != 1 || as[0].ClosedAt == nil || as[0].CloseReason == "" {
		t.Fatalf("master_down after the promotion = %+v, want closed with a reason", as)
	}
	if v := r.view(rID); v.Role != store.RoleMaster {
		t.Fatalf("new master role = %q", v.Role)
	}

	// A quarantine still pending (the agent was away) is a warning.
	if _, err := r.st.AddPromotion(store.Promotion{TopologyID: topo.ID, Mode: "emergency", OldMasterServerID: mID,
		NewMasterServerID: rID, StartedAt: r.clk.Now(), Status: "done",
		ReplicasJSON: `[{"server_id":` + itoa(mID) + `,"role":"old_master","state":"quarantine_pending"}]`}); err != nil {
		t.Fatal(err)
	}
	r.m.tick()
	v = r.view(mID)
	if v.Status.Severity != SevWarn || !strings.Contains(v.Status.Detail, "belum dikarantina") || !v.QuarantinePending {
		t.Fatalf("pending quarantine view = %+v", v)
	}
	// Its explanation says it is not protected, never that it is locked.
	exp, ok = ExplainStatus(v.Status.Code, v.QuarantinePending)
	if !ok || !strings.Contains(exp.Text, "belum bisa mengarantinanya") || strings.Contains(exp.Text, "Panel mengunci") ||
		!strings.Contains(exp.Advice, "Jangan hidupkan") || exp.Primary != "" {
		t.Fatalf("pending quarantine explanation = %+v", exp)
	}
	if exp, _ := ExplainStatus(StatusQuarantined, false); !strings.Contains(exp.Advice, `"Periksa data tertinggal"`) ||
		!strings.Contains(exp.Advice, `"Bangun ulang sebagai replika"`) || !strings.Contains(exp.Advice, `"Sudah saya alihkan"`) {
		t.Fatalf("quarantined advice = %q", exp.Advice)
	}
}

func TestNeedsRepointRebuildStatus(t *testing.T) {
	if StatusNeedsRepoint != "Perlu diarahkan ulang" || StatusNeedsRebuild != "Perlu dibangun ulang" {
		t.Fatalf("codes = %q, %q", StatusNeedsRepoint, StatusNeedsRebuild)
	}
	cases := []struct {
		state, code, detail string
		sev                 Severity
		primary             string
	}{
		{"needs_repoint", StatusNeedsRepoint, "akan dilakukan saat tersambung", SevWarn, "repoint"},
		{"needs_rebuild", StatusNeedsRebuild, "transaksi yang tidak ada di master baru", SevCrit, "resync"},
	}
	for _, c := range cases {
		in := healthyReplica()
		in.State = c.state
		got := DeriveReplica(in, th)
		if got.Code != c.code || got.Severity != c.sev || !strings.Contains(got.Detail, c.detail) || got.LockLost {
			t.Errorf("%s: status = %+v", c.state, got)
		}
		// The state wins over an absent agent (waiting for it is the
		// point), and the detail says it is away.
		in.AgentOnline, in.OfflineSince = false, now.Add(-time.Hour)
		if got := DeriveReplica(in, th); got.Code != c.code || !strings.HasSuffix(got.Detail, "(agent offline sejak 60 menit lalu)") {
			t.Errorf("%s offline: status = %+v", c.state, got)
		}
		in.AgentOnline, in.ReceivedAt = true, now.Add(-10*time.Minute)
		if got := DeriveReplica(in, th); !strings.HasSuffix(got.Detail, "(agent tidak melapor sejak 10 menit lalu)") {
			t.Errorf("%s stale: detail = %q", c.state, got.Detail)
		}
		if SeverityOf(c.code) != c.sev {
			t.Errorf("SeverityOf(%q) = %v", c.code, SeverityOf(c.code))
		}
		exp, ok := ExplainStatus(c.code, false)
		if !ok || exp.Text == "" || !strings.HasPrefix(exp.Advice, "Tekan ") || exp.Primary != c.primary {
			t.Errorf("ExplainStatus(%q) = %+v, %v", c.code, exp, ok)
		}
	}
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }

// TestStoppedReceiverIsConfirmedBeforeItReadsStopped: a receiver that reads
// No with no error is a stopped one, but a panel job's own step (a promote's
// relay-log step stops only the IO thread) shows the same for a while, so
// the first minute reads Terputus with a detail that promises nothing; a
// held replica and a long stop do not wait.
func TestStoppedReceiverIsConfirmedBeforeItReadsStopped(t *testing.T) {
	cases := []struct {
		name  string
		since time.Time
		step  bool
		held  bool
		was   bool // already judged Berhenti (di luar panel)
		want  string
	}{
		{"first report", time.Time{}, false, false, false, StatusDisconnected},
		{"30 seconds", now.Add(-30 * time.Second), false, false, false, StatusDisconnected},
		{"just under the confirmation", now.Add(-ioStopConfirm + time.Second), false, false, false, StatusDisconnected},
		{"confirmed", now.Add(-ioStopConfirm), false, false, false, StatusStoppedOutside},
		{"long, but the candidate's relay step runs", now.Add(-10 * time.Minute), true, false, false, StatusDisconnected},
		{"held does not wait", now.Add(-time.Second), false, true, false, StatusHeld},
		{"already stopped stays stopped inside the window", now.Add(-time.Second), false, false, true, StatusStoppedOutside},
		{"already stopped stays stopped during the relay step", now.Add(-time.Second), true, false, true, StatusStoppedOutside},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := healthyReplica()
			in.Snap.Replica.IORunning = "No"
			in.DisconnectedSince, in.PromoteRunning, in.AlreadyStopped = c.since, c.step, c.was
			if c.held {
				in.Snap.HeldSince = now.Unix()
			}
			got := DeriveReplica(in, th)
			if got.Code != c.want {
				t.Fatalf("got %q (%s), want %q", got.Code, got.Detail, c.want)
			}
			if strings.Contains(got.Detail, "menyambung") {
				t.Errorf("Detail promises a reconnect: %q", got.Detail)
			}
			if got.Code == StatusDisconnected && (got.Severity != SevWarn || !strings.HasPrefix(got.Detail, "Penerima replikasi (thread IO) belum berjalan")) {
				t.Errorf("provisional status = %v / %q", got.Severity, got.Detail)
			}
		})
	}
}

// TestPausedAndHeldIOStopReadsPaused: IO stopped with no error on a replica
// the agent holds that was also stopped through the panel reads Dihentikan
// (the panel's own stop), as before the receiver rule.
func TestPausedAndHeldIOStopReadsPaused(t *testing.T) {
	in := healthyReplica()
	in.Paused = true
	in.Snap.Replica.IORunning = "No"
	in.Snap.HeldSince = now.Unix()
	if got := DeriveReplica(in, th); got.Code != StatusPaused {
		t.Errorf("got %q (%s), want %q", got.Code, got.Detail, StatusPaused)
	}
}
