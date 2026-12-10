package monitor

import (
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

var heldAt = now.Add(-2 * time.Hour)

// heldInput is a replica whose report carries HeldSince, with replication
// stopped the way the agent's hold leaves it (no error).
func heldInput(mutate func(in *ReplicaInput)) ReplicaInput {
	in := healthyReplica()
	in.Snap.HeldSince = heldAt.Unix()
	in.Snap.RolePin = "replica"
	in.Snap.Replica.IORunning, in.Snap.Replica.SQLRunning = "No", "No"
	if mutate != nil {
		mutate(&in)
	}
	return in
}

// TestStatusHeldReplacesStopped (design item 2, P134): a report carrying
// HeldSince reads Ditahan sesudah promote batal where it would read Berhenti
// or Berhenti (di luar panel), whatever the stop's cause.
func TestStatusHeldReplacesStopped(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(in *ReplicaInput)
		plain  string // what the same report reads without HeldSince
	}{
		{"stopped without an error", nil, StatusStoppedOutside},
		{"stopped by an error", func(in *ReplicaInput) { in.Snap.Replica.LastSQLErrno = 1062 }, StatusStopped},
		{"io stopped by an io error", func(in *ReplicaInput) {
			in.Snap.Replica.SQLRunning = "Yes"
			in.Snap.Replica.LastIOErrno = 2003
		}, StatusStopped},
		{"no replication channel", func(in *ReplicaInput) { in.Snap.Replica = nil }, StatusStoppedOutside},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			plain := heldInput(c.mutate)
			plain.Snap.HeldSince = 0
			if got := DeriveReplica(plain, th); got.Code != c.plain {
				t.Fatalf("without HeldSince: %q, want %q", got.Code, c.plain)
			}
			got := DeriveReplica(heldInput(c.mutate), th)
			if got.Code != StatusHeld || got.Severity != SevCrit {
				t.Fatalf("got %q/%v, want %q/crit", got.Code, got.Severity, StatusHeld)
			}
			if !got.HeldSince.Equal(heldAt) {
				t.Errorf("Status.HeldSince = %v, want %v", got.HeldSince, heldAt)
			}
			if got.Detail == "" {
				t.Error("Detail is empty")
			}
		})
	}
	if StatusHeld != "Ditahan sesudah promote batal" {
		t.Errorf("StatusHeld = %q", StatusHeld)
	}
}

// TestStatusHeldOnlyWhereJudged: the hold never hides a status that says
// something else: the operator's stop (Dihentikan), an agent that is gone,
// MySQL that does not answer.
func TestStatusHeldOnlyWhereJudged(t *testing.T) {
	in := heldInput(nil)
	in.Paused = true
	if got := DeriveReplica(in, th); got.Code != StatusPaused {
		t.Errorf("paused and held: %q", got.Code)
	}
	in = heldInput(nil)
	in.AgentOnline = false
	in.OfflineSince = now.Add(-time.Minute)
	if got := DeriveReplica(in, th); got.Code != StatusAgentOffline || !got.HeldSince.IsZero() {
		t.Errorf("held, agent offline: %q, HeldSince %v", got.Code, got.HeldSince)
	}
	in = heldInput(nil)
	in.Snap = &proto.HealthSnapshot{MySQLOK: false, HeldSince: heldAt.Unix(), RolePin: "replica"}
	if got := DeriveReplica(in, th); got.Code != StatusUnreachable || !got.HeldSince.IsZero() {
		t.Errorf("held, MySQL down: %q, HeldSince %v", got.Code, got.HeldSince)
	}
}

// TestStatusHeldKeepsReplicaStoppedAlert: Ditahan opens the same
// replica_stopped alert, under the same key, as Berhenti does.
func TestStatusHeldKeepsReplicaStoppedAlert(t *testing.T) {
	r := newRig(t)
	_, topo := r.master("db-master")
	rID := r.replica("db-replica", topo)
	ra := r.agent(rID, true, replicaSnap(srcUUID+":1-100")).attach()

	ra.setSnap(func(s *proto.HealthSnapshot) {
		s.Replica.SQLRunning, s.Replica.IORunning = "No", "No"
		s.HeldSince = heldAt.Unix()
		s.RolePin = "replica"
	})
	ra.send()
	if v := r.view(rID); v.Status.Code != StatusHeld {
		t.Fatalf("status %q, want %q", v.Status.Code, StatusHeld)
	}
	a := r.openAlert(rID, KindReplicaStopped)
	if a.TopologyID != topo.ID || a.ClosedAt != nil {
		t.Errorf("alert = %+v, want open in topology %d", a, topo.ID)
	}
	if !strings.Contains(a.Message, "ditahan") {
		t.Errorf("alert message %q does not say the replica is held", a.Message)
	}
	// Released: replication runs again, the alert closes.
	r.clk.Add(time.Minute)
	ra.setSnap(func(s *proto.HealthSnapshot) {
		running(s)
		s.HeldSince = 0
	})
	ra.send()
	if r.isOpen(rID, KindReplicaStopped) {
		t.Fatal("replica_stopped still open after the hold ended and replication runs")
	}
}

// TestStatusHeldNotOnQuarantinedPin (R117/R2): a report with HeldSince and
// a quarantined pin reads and alerts as the same report without HeldSince.
func TestStatusHeldNotOnQuarantinedPin(t *testing.T) {
	for _, name := range []string{"stopped", "error", "no channel"} {
		mutate := map[string]func(in *ReplicaInput){
			"stopped":    nil,
			"error":      func(in *ReplicaInput) { in.Snap.Replica.LastSQLErrno = 1062 },
			"no channel": func(in *ReplicaInput) { in.Snap.Replica = nil },
		}[name]
		withHold := heldInput(mutate)
		withHold.Snap.RolePin = "quarantined"
		without := heldInput(mutate)
		without.Snap.RolePin = "quarantined"
		without.Snap.HeldSince = 0
		got, want := DeriveReplica(withHold, th), DeriveReplica(without, th)
		got.LagSec, want.LagSec = nil, nil // pointers into two inputs
		if got != want {
			t.Errorf("%s: with HeldSince %+v, without %+v; want the same", name, got, want)
		}
		if got.Code == StatusHeld || !got.HeldSince.IsZero() {
			t.Errorf("%s: %q, HeldSince %v on a quarantined pin", name, got.Code, got.HeldSince)
		}
	}

	r := newRig(t)
	_, topo := r.master("db-master")
	rID := r.replica("db-replica", topo)
	ra := r.agent(rID, true, replicaSnap(srcUUID+":1-100")).attach()
	ra.setSnap(func(s *proto.HealthSnapshot) {
		s.Replica.SQLRunning, s.Replica.IORunning = "No", "No"
		s.HeldSince = heldAt.Unix()
		s.RolePin = "quarantined"
	})
	ra.send()
	if v := r.view(rID); v.Status.Code != StatusStoppedOutside || !v.Status.HeldSince.IsZero() {
		t.Fatalf("status %q, HeldSince %v; want %q and zero", v.Status.Code, v.Status.HeldSince, StatusStoppedOutside)
	}
	if a := r.openAlert(rID, KindReplicaStopped); !strings.Contains(a.Message, "tanpa lewat panel") {
		t.Errorf("alert message %q, want today's", a.Message)
	}
}

// TestHeldFieldAbsentBehavesAsToday: a report from an agent 0.2.0 (no
// held_since, no role_pin) reads as before.
func TestHeldFieldAbsentBehavesAsToday(t *testing.T) {
	in := healthyReplica()
	in.Snap.Replica.IORunning, in.Snap.Replica.SQLRunning = "No", "No"
	if got := DeriveReplica(in, th); got.Code != StatusStoppedOutside || !got.HeldSince.IsZero() {
		t.Errorf("got %q, HeldSince %v", got.Code, got.HeldSince)
	}
}

// TestStatusHeldWinsOverFailedRow (task D17 fix round 1, M1): the row of a
// held server that a refused Resync marked failed reads Ditahan, as P188
// and P236 promise; a failed row with no hold, or whose hold is not
// enforced (quarantined pin), keeps reading "Belum siap".
func TestStatusHeldWinsOverFailedRow(t *testing.T) {
	in := heldInput(func(in *ReplicaInput) { in.State = "failed" })
	if got := DeriveReplica(in, th); got.Code != StatusHeld {
		t.Errorf("failed and held: %q, want %q", got.Code, StatusHeld)
	}
	in = heldInput(func(in *ReplicaInput) { in.State = "failed" })
	in.Snap.HeldSince = 0
	if got := DeriveReplica(in, th); got.Code != StatusNotReady {
		t.Errorf("failed, not held: %q, want %q", got.Code, StatusNotReady)
	}
	in = heldInput(func(in *ReplicaInput) { in.State = "failed" })
	in.Snap.RolePin = "quarantined"
	if got := DeriveReplica(in, th); got.Code != StatusNotReady {
		t.Errorf("failed, held but quarantined: %q, want %q", got.Code, StatusNotReady)
	}
	in = heldInput(func(in *ReplicaInput) { in.State = "creating" })
	if got := DeriveReplica(in, th); got.Code != StatusNotReady {
		t.Errorf("creating and held: %q, want %q", got.Code, StatusNotReady)
	}
}
