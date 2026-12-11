package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// wantP168 is P168 (design D47), word for word, %s the names of the other
// registered replicas.
const wantP168 = `Ditahan sesudah promote batal, dan replika %s masih terdaftar di panel dan bisa memuat data yang lebih baru. ` +
	`Promosikan replika itu; bila belum bisa, alasannya ada di barisnya. Bila server itu sudah tidak ada atau tidak bisa ` +
	`diperbaiki, lepaskan dulu dari panel dengan "Lepas replika" di halamannya, lalu buka halaman ini lagi.`

// heldWithOwn is heldReplica with n transactions of its own: executed and
// received sets that hold the master's set and otherUUID:1-n.
func heldWithOwn(n int) monitor.View {
	v := heldReplica("")
	exec := masterGTID
	if n > 0 {
		exec = fmt.Sprintf("%s,%s:1-%d", masterGTID, otherUUID, n)
	}
	s := *v.Snap
	s.GTIDExecuted = exec
	rs := *s.Replica
	rs.ExecutedGTID, rs.RetrievedGTID = exec, exec
	s.Replica = &rs
	v.Snap = &s
	return v
}

// heldAloneRig is the rig with the master gone (an emergency), rep-b held
// and cand and rep-d no rows of the topology: the held server is its only
// replica row. The master's last report is on file.
func heldAloneRig(t *testing.T) *promoteRig {
	t.Helper()
	g := emergencyRigFrom(newPromoteRig(t))
	for _, fa := range []*fakeAgent{g.c, g.d} {
		if err := g.e.st.RemoveReplica(fa.id); err != nil {
			t.Fatal(err)
		}
	}
	g.h.set(g.m.id, monitor.View{Status: monitor.Status{Code: monitor.StatusDown}, ReceivedAt: time.Now(),
		Snap: &proto.HealthSnapshot{MySQLOK: false, GTIDExecuted: masterGTID, ServerUUID: masterUUID}})
	g.h.set(g.b.id, heldReplica(""))
	return g
}

func (g *promoteRig) candidateView(id int64) Candidate {
	g.e.t.Helper()
	v, err := g.e.r.PromoteView(context.Background(), g.m.id)
	if err != nil {
		g.e.t.Fatal(err)
	}
	for _, c := range v.Candidates {
		if c.ServerID == id {
			return c
		}
	}
	g.e.t.Fatalf("server %d is no candidate", id)
	return Candidate{}
}

// TestEmergencyHeldOnlyRowEligible: a held server that is the only replica
// row is eligible in an emergency promote, with and without transactions of
// its own; it is the one the screen offers.
func TestEmergencyHeldOnlyRowEligible(t *testing.T) {
	for _, own := range []int{0, 3} {
		t.Run(fmt.Sprintf("own %d", own), func(t *testing.T) {
			g := heldAloneRig(t)
			g.h.set(g.b.id, heldWithOwn(own))
			c := g.candidateView(g.b.id)
			if !c.Eligible || c.Reason != "" {
				t.Fatalf("held only row: eligible %v, reason %q", c.Eligible, c.Reason)
			}
			if !c.Held || !c.HeldSince.Equal(heldSince) || c.OwnCount != own || len(c.Others) != 0 {
				t.Errorf("Held %v HeldSince %v OwnCount %d Others %v; want true, %v, %d, none", c.Held, c.HeldSince, c.OwnCount, c.Others, heldSince, own)
			}
		})
	}
}

// TestEmergencyHeldWithOtherRegisteredNotEligible: any other registered
// replica, healthy, agent gone or report stale, keeps the held server from
// being chosen, with P168 and its name; two of them, both names.
func TestEmergencyHeldWithOtherRegisteredNotEligible(t *testing.T) {
	restore := func(t *testing.T, g *promoteRig, fa *fakeAgent) {
		if _, err := g.e.st.AddReplica(g.topo.ID, fa.id, nil); err != nil {
			t.Fatal(err)
		}
		if err := g.e.st.SetReplicaState(fa.id, store.ReplicaReady, ""); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name  string
		setup func(t *testing.T, g *promoteRig)
		names string
	}{
		{"healthy", func(t *testing.T, g *promoteRig) { restore(t, g, g.c) }, "cand"},
		{"agent offline", func(t *testing.T, g *promoteRig) { restore(t, g, g.c); g.offline(g.c) }, "cand"},
		{"stale report", func(t *testing.T, g *promoteRig) {
			restore(t, g, g.c)
			v := replicaView(masterGTID, masterGTID)
			v.ReceivedAt = time.Now().Add(-3 * time.Hour)
			g.h.set(g.c.id, v)
		}, "cand"},
		{"two others", func(t *testing.T, g *promoteRig) { restore(t, g, g.c); restore(t, g, g.d) }, "cand, rep-d"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := heldAloneRig(t)
			tc.setup(t, g)
			c := g.candidateView(g.b.id)
			if c.Eligible {
				t.Fatal("held server with another registered replica is eligible")
			}
			if want := fmt.Sprintf(wantP168, tc.names); c.Reason != want {
				t.Errorf("reason %q, want P168 %q", c.Reason, want)
			}
			if strings.Join(c.Others, ", ") != tc.names {
				t.Errorf("Others = %v, want %q", c.Others, tc.names)
			}
		})
	}
}

// TestEmergencyHeldOtherNeedsRebuildOrQuarantinedNotCounted: a row in
// "Perlu dibangun ulang" and an old master still quarantined with a row are
// not other replicas.
func TestEmergencyHeldOtherNeedsRebuildOrQuarantinedNotCounted(t *testing.T) {
	g := heldAloneRig(t)
	if _, err := g.e.st.AddReplica(g.topo.ID, g.c.id, nil); err != nil {
		t.Fatal(err)
	}
	if err := g.e.st.SetReplicaState(g.c.id, store.ReplicaNeedsRebuild, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := g.e.st.AddReplica(g.topo.ID, g.d.id, nil); err != nil {
		t.Fatal(err)
	}
	if err := g.e.st.SetServerRole(g.d.id, store.RoleQuarantined); err != nil {
		t.Fatal(err)
	}
	if err := g.e.st.SetReplicaState(g.d.id, store.ReplicaCreating, ""); err != nil {
		t.Fatal(err)
	}
	if c := g.candidateView(g.b.id); !c.Eligible || len(c.Others) != 0 {
		t.Fatalf("eligible %v, reason %q, others %v; want eligible with the two rows not counted", c.Eligible, c.Reason, c.Others)
	}
}

// TestOtherRegisteredReplicasUnit: the rule on its own, on rows.
func TestOtherRegisteredReplicasUnit(t *testing.T) {
	reps := []store.Replica{{ServerID: 1, State: store.ReplicaReady}, {ServerID: 2, State: store.ReplicaFailed},
		{ServerID: 3, State: store.ReplicaNeedsRebuild}, {ServerID: 4, State: store.ReplicaCreating},
		{ServerID: 5, State: store.ReplicaNeedsRepoint}, {ServerID: 6, State: store.ReplicaReady}}
	srvs := []store.Server{{ID: 1, Name: "self"}, {ID: 2, Name: "failed"}, {ID: 3, Name: "rebuild"}, {ID: 4, Name: "creating"},
		{ID: 5, Name: "repoint"}, {ID: 6, Name: "old"}}
	got := otherRegisteredReplicas(reps, srvs, []store.Server{{ID: 6, Name: "old"}}, 1)
	if want := "failed,creating,repoint"; strings.Join(got, ",") != want {
		t.Errorf("others = %v, want %s", got, want)
	}
}

// TestEmergencyHeldKeepsOtherRules: the held server that is alone keeps
// every other rule; each reason is today's.
func TestEmergencyHeldKeepsOtherRules(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, g *promoteRig)
		want  string
	}{
		{"agent offline", func(t *testing.T, g *promoteRig) { g.offline(g.b) }, reasonAgentOffline},
		{"other version", func(t *testing.T, g *promoteRig) { g.e.r.d.Version = "9.9.9" }, reasonAgentOutdated},
		{"stale report", func(t *testing.T, g *promoteRig) {
			v := heldReplica("")
			v.ReceivedAt = time.Now().Add(-3 * time.Hour)
			g.h.set(g.b.id, v)
		}, "Data tidak segar"},
		{"MySQL silent", func(t *testing.T, g *promoteRig) {
			v := heldReplica("")
			s := *v.Snap
			s.MySQLOK = false
			v.Snap = &s
			g.h.set(g.b.id, v)
		}, "MySQL replika tidak menjawab"},
		{"start lock", func(t *testing.T, g *promoteRig) {
			v := heldReplica("")
			s := *v.Snap
			s.StartLock = &proto.StartLockState{Present: true}
			v.Snap = &s
			g.h.set(g.b.id, v)
		}, reasonStartLock},
		{"no report", func(t *testing.T, g *promoteRig) {
			v := heldReplica("")
			v.ReceivedAt = time.Time{}
			g.h.set(g.b.id, v)
		}, "Belum ada laporan kesehatan"},
		{"row needs rebuild", func(t *testing.T, g *promoteRig) {
			if err := g.e.st.SetReplicaState(g.b.id, store.ReplicaNeedsRebuild, ""); err != nil {
				t.Fatal(err)
			}
		}, "Replika " + replicaStateText(store.ReplicaNeedsRebuild)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := heldAloneRig(t)
			tc.setup(t, g)
			c := g.candidateView(g.b.id)
			if c.Eligible || !strings.HasPrefix(c.Reason, tc.want) {
				t.Errorf("eligible %v, reason %q; want not eligible, %q", c.Eligible, c.Reason, tc.want)
			}
		})
	}
}

// TestStoppedNotHeldNeverCandidate: a replica that stopped (with an error or
// outside the panel) without a hold is no candidate in either mode, even
// when it is the only replica.
func TestStoppedNotHeldNeverCandidate(t *testing.T) {
	for _, mode := range []string{proto.PromotePlanned, proto.PromoteEmergency} {
		for code, want := range map[string]string{monitor.StatusStopped: "Berhenti dengan error",
			monitor.StatusStoppedOutside: "Dihentikan di luar panel"} {
			t.Run(mode+" "+code, func(t *testing.T) {
				g := newPromoteRig(t)
				if mode == proto.PromoteEmergency {
					g = heldAloneRig(t)
				} else {
					for _, fa := range []*fakeAgent{g.c, g.d} {
						if err := g.e.st.RemoveReplica(fa.id); err != nil {
							t.Fatal(err)
						}
					}
				}
				v := replicaView(masterGTID, masterGTID)
				v.Status = monitor.Status{Code: code}
				g.h.set(g.b.id, v)
				c := g.candidateView(g.b.id)
				if c.Eligible || c.Reason != want || c.Held {
					t.Errorf("eligible %v, reason %q, held %v; want refused with %q", c.Eligible, c.Reason, c.Held, want)
				}
			})
		}
	}
}

// TestPlannedHeldNeverEligible: a planned promote never takes a held
// server, whatever else is registered.
func TestPlannedHeldNeverEligible(t *testing.T) {
	for _, alone := range []bool{true, false} {
		t.Run(fmt.Sprintf("alone %v", alone), func(t *testing.T) {
			g := newPromoteRig(t)
			if alone {
				for _, fa := range []*fakeAgent{g.c, g.d} {
					if err := g.e.st.RemoveReplica(fa.id); err != nil {
						t.Fatal(err)
					}
				}
			}
			g.h.set(g.b.id, heldReplica(""))
			if c := g.candidateView(g.b.id); c.Eligible || c.Reason == "" {
				t.Errorf("planned promote: held candidate eligible %v, reason %q", c.Eligible, c.Reason)
			}
		})
	}
}

// TestEmergencyHeldEligibleAfterDetachOfOther: a held server refused for
// another replica (P168) is eligible once that replica is detached with
// Lepas replika.
func TestEmergencyHeldEligibleAfterDetachOfOther(t *testing.T) {
	g := heldAloneRig(t)
	if _, err := g.e.st.AddReplica(g.topo.ID, g.d.id, nil); err != nil {
		t.Fatal(err)
	}
	if err := g.e.st.SetReplicaState(g.d.id, store.ReplicaReady, ""); err != nil {
		t.Fatal(err)
	}
	g.offline(g.d)
	if c := g.candidateView(g.b.id); c.Eligible {
		t.Fatal("eligible while rep-d is registered")
	}
	mark := g.d.mark()
	if err := g.e.r.DetachReplica(context.Background(), g.d.id, false); err != nil {
		t.Fatalf("DetachReplica: %v", err)
	}
	wantCmds(t, "detached replica", g.d.cmds(mark), nil)
	if c := g.candidateView(g.b.id); !c.Eligible {
		t.Fatalf("not eligible after the detach: %q", c.Reason)
	}
}

// TestEmergencyHeldRecheckedAtSend (review focus 4): the dialog is opened
// while the held server is the only row; a replica registered after that
// refuses the send with P168 and no mysql.promote goes out.
func TestEmergencyHeldRecheckedAtSend(t *testing.T) {
	g := heldAloneRig(t)
	ctx := context.Background()
	opened, err := g.e.r.PromoteView(ctx, g.m.id)
	if err != nil {
		t.Fatal(err)
	}
	if c := opened.Candidates[0]; c.ServerID != g.b.id || !c.Eligible {
		t.Fatalf("opened view: %+v", c)
	}
	// A replica is registered after the dialog was opened.
	if _, err := g.e.st.AddReplica(g.topo.ID, g.d.id, nil); err != nil {
		t.Fatal(err)
	}
	if err := g.e.st.SetReplicaState(g.d.id, store.ReplicaReady, ""); err != nil {
		t.Fatal(err)
	}
	p := PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.b.id, Mode: proto.PromoteEmergency, OldMasterDeadAck: true}
	topo, err := g.e.st.GetTopology(g.topo.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The opened view is stale: the refusal under startMu reads the rows again.
	g.e.r.startMu.Lock()
	_, _, err = g.e.r.promoteRefusals(p, opened, topo, 0)
	g.e.r.startMu.Unlock()
	if want := fmt.Sprintf(wantP168, "rep-d"); err == nil || err.Error() != want {
		t.Fatalf("promoteRefusals with a stale view = %v, want P168 %q", err, want)
	}
	// And StartPromote end to end sends nothing to the candidate.
	mark := g.b.mark()
	if _, err := g.e.r.StartPromote(ctx, p); err == nil || !strings.Contains(err.Error(), fmt.Sprintf(wantP168, "rep-d")) {
		t.Fatalf("StartPromote = %v, want P168", err)
	}
	for _, c := range g.b.cmds(mark) {
		if c == "mysql.promote" {
			t.Fatal("mysql.promote was sent")
		}
	}
}

// TestEmergencyHeldPausedAloneIsOffered (B-L227, B-L240): a held replica
// that is also marked stopped through the panel, with no other replica
// registered and the master down, is the one candidate an emergency promote
// can take; the held rule comes before "Dihentikan". A planned promote
// keeps refusing it.
func TestEmergencyHeldPausedAloneIsOffered(t *testing.T) {
	for _, how := range []string{"paused row, held status", "paused status, held report"} {
		t.Run(how, func(t *testing.T) {
			g := heldAloneRig(t)
			if err := g.e.st.SetReplicaPaused(g.b.id, true); err != nil {
				t.Fatal(err)
			}
			if how == "paused status, held report" {
				v := heldReplica("")
				v.Status.Code = monitor.StatusPaused
				g.h.set(g.b.id, v)
			}
			c := g.candidateView(g.b.id)
			if !c.Eligible || c.Reason != "" || !c.Held {
				t.Fatalf("eligible %v, reason %q, held %v; want an eligible held candidate", c.Eligible, c.Reason, c.Held)
			}
		})
	}
	t.Run("not held stays Dihentikan", func(t *testing.T) {
		g := heldAloneRig(t)
		if err := g.e.st.SetReplicaPaused(g.b.id, true); err != nil {
			t.Fatal(err)
		}
		v := replicaView(masterGTID, masterGTID)
		v.Status = monitor.Status{Code: monitor.StatusPaused}
		g.h.set(g.b.id, v)
		if c := g.candidateView(g.b.id); c.Eligible || c.Reason != "Dihentikan" {
			t.Errorf("eligible %v, reason %q; want Dihentikan", c.Eligible, c.Reason)
		}
	})
	t.Run("planned stays Dihentikan", func(t *testing.T) {
		g := newPromoteRig(t)
		for _, fa := range []*fakeAgent{g.c, g.d} {
			if err := g.e.st.RemoveReplica(fa.id); err != nil {
				t.Fatal(err)
			}
		}
		g.h.set(g.b.id, heldReplica(""))
		if err := g.e.st.SetReplicaPaused(g.b.id, true); err != nil {
			t.Fatal(err)
		}
		if c := g.candidateView(g.b.id); c.Eligible || c.Reason != "Dihentikan" {
			t.Errorf("eligible %v, reason %q; want Dihentikan", c.Eligible, c.Reason)
		}
	})
}

// TestEmergencyHeldPausedWithOthersStaysDihentikan: the held rule comes
// before "Dihentikan" only for a held replica that is alone; with other
// replicas registered a held, paused one stays refused as Dihentikan.
func TestEmergencyHeldPausedWithOthersStaysDihentikan(t *testing.T) {
	g := emergencyRigFrom(newPromoteRig(t))
	g.h.set(g.b.id, heldReplica(""))
	if err := g.e.st.SetReplicaPaused(g.b.id, true); err != nil {
		t.Fatal(err)
	}
	c := g.candidateView(g.b.id)
	if c.Eligible || c.Reason != "Dihentikan" || !c.Held || len(c.Others) == 0 {
		t.Fatalf("eligible %v, reason %q, held %v, others %v; want refused as Dihentikan with other replicas", c.Eligible, c.Reason, c.Held, c.Others)
	}
}

// receiverView is a replica's view as the monitor shows it in the first
// minute of a stopped receiver (or after a panel restart, when its clock is
// empty): status Terputus, IO thread reading io, no error.
func receiverView(io string) monitor.View {
	v := replicaView(masterGTID, masterGTID)
	v.Status = monitor.Status{Code: monitor.StatusDisconnected}
	s := *v.Snap
	rs := *s.Replica
	rs.IORunning = io
	s.Replica = &rs
	v.Snap = &s
	return v
}

// TestStoppedReceiverIsNoCandidateWhateverTheStatusReads: a receiver reading
// No with no error is a stopped one, judged from the raw report: the view
// and the start check refuse it as stopped outside the panel (planned and
// emergency), also while the monitor's window still reads Terputus. A
// receiver reading Connecting is a real disconnect and is still offered.
func TestStoppedReceiverIsNoCandidateWhateverTheStatusReads(t *testing.T) {
	const want = "Dihentikan di luar panel"
	for _, mode := range []string{proto.PromotePlanned, proto.PromoteEmergency} {
		t.Run(mode, func(t *testing.T) {
			rig := func() *promoteRig {
				g := newPromoteRig(t)
				if mode == proto.PromoteEmergency {
					g = emergencyRigFrom(g)
				}
				return g
			}
			g := rig()
			g.h.set(g.b.id, receiverView("No"))
			c := g.candidateView(g.b.id)
			if c.Eligible || c.Reason != want {
				t.Fatalf("view: eligible %v, reason %q; want refused as %q", c.Eligible, c.Reason, want)
			}
			p := PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.b.id, Mode: mode, OldMasterDeadAck: true}
			mark := g.b.mark()
			_, err := g.e.r.StartPromote(context.Background(), p)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("StartPromote = %v, want a refusal with %q", err, want)
			}
			for _, cmd := range g.b.cmds(mark) {
				if cmd == "mysql.promote" {
					t.Fatal("mysql.promote was sent")
				}
			}

			g = rig()
			g.h.set(g.b.id, receiverView("Connecting"))
			if c := g.candidateView(g.b.id); !c.Eligible {
				t.Fatalf("a Connecting candidate: eligible %v, reason %q", c.Eligible, c.Reason)
			}
		})
	}
}
