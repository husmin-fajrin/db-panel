package orchestrator

import (
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// returnedRig is pendingRig after the pending quarantine was delivered: m
// is quarantined, its agent connected, the round's passes run by hand on
// clk.
func returnedRig(t *testing.T) (*promoteRig, *retryClock) {
	t.Helper()
	clk := &retryClock{}
	g := pendingRig(t, clk)
	g.m.attach()
	g.e.r.OnOnline(g.m.id)
	g.e.waitFor("quarantine delivered", func() bool { return !g.pending() })
	return g, clk
}

// pass is one look of the round, waited out.
func pass(e *env) {
	e.r.quarantineRetryPass()
	e.waitFor("round idle", func() bool {
		e.r.retryMu.Lock()
		defer e.r.retryMu.Unlock()
		for _, d := range e.r.retries {
			if d.inflight {
				return false
			}
		}
		for _, d := range e.r.again {
			if d.inflight {
				return false
			}
		}
		return true
	})
}

// reports sets id's live report on clk.
func (g *promoteRig) reports(clk *retryClock, id int64, snap proto.HealthSnapshot) {
	g.h.set(id, monitor.View{Status: monitor.Status{Code: monitor.StatusHealthy}, ReceivedAt: clk.Now(), Snap: &snap})
}

var (
	restoredSnap = proto.HealthSnapshot{MySQLOK: true, RolePin: "master"}
	lockedSnap   = proto.HealthSnapshot{MySQLOK: true, RolePin: "quarantined", ReadOnly: true, SuperReadOnly: true,
		StartLock: &proto.StartLockState{Present: true, Locked: true}}
)

func TestQuarantineSentAgainToReturnedOldMaster(t *testing.T) {
	for name, snap := range map[string]proto.HealthSnapshot{
		"pinned master":   restoredSnap,
		"MySQL down":      {RolePin: "master"},
		"writable":        {MySQLOK: true, RolePin: "quarantined", ReadOnly: true},
		"no start lock":   {MySQLOK: true, RolePin: "quarantined", ReadOnly: true, SuperReadOnly: true, StartLock: &proto.StartLockState{}},
		"pins unreadable": {MySQLOK: true, PinError: "role: rusak"},
		"agent sans pins": {MySQLOK: true},
	} {
		t.Run(name, func(t *testing.T) {
			g, clk := returnedRig(t)
			e := g.e
			before := g.m.count("mysql.quarantine")
			g.reports(clk, g.m.id, snap)
			pass(e)
			pass(e)
			if n := g.m.count("mysql.quarantine") - before; n != 1 {
				t.Fatalf("mysql.quarantine sent %d times, want once", n)
			}
			var p proto.QuarantineParams
			g.m.params("mysql.quarantine", &p)
			if p.NewMaster.Host != "10.0.0.2" {
				t.Fatalf("new master sent = %q, want the current one (10.0.0.2)", p.NewMaster.Host)
			}
			msg := e.alerts.lastReturned()
			for _, want := range []string{"db-master", textReturnedLocked, textReturnedWrites, textReturnedCheck} {
				if !strings.Contains(msg, want) {
					t.Fatalf("alert %q lacks %q", msg, want)
				}
			}
		})
	}
}

// TestQuarantineSentAgainBacksOff: a refused re-send leaves the quarantine
// pending, the alert says it is not locked, and the pending round tries
// again only after its interval.
func TestQuarantineSentAgainBacksOff(t *testing.T) {
	g, clk := returnedRig(t)
	e := g.e
	g.m.fail("mysql.quarantine", "master baru tidak bisa dibaca")
	before := g.m.count("mysql.quarantine")
	sent := func() int { return g.m.count("mysql.quarantine") - before }
	g.reports(clk, g.m.id, restoredSnap)
	pass(e)
	if sent() != 1 || !g.pending() {
		t.Fatalf("sent %d, pending %v; want 1, true", sent(), g.pending())
	}
	if msg := e.alerts.lastReturned(); !strings.Contains(msg, textReturnedNotLocked) || strings.Contains(msg, textReturnedLocked) {
		t.Fatalf("alert after a refusal = %q", msg)
	}
	for range 3 {
		clk.advance(time.Minute)
		g.reports(clk, g.m.id, restoredSnap)
		pass(e)
	}
	if sent() != 1 {
		t.Fatalf("sent %d times within the refusal's interval", sent())
	}
	g.m.reply("mysql.quarantine", proto.QuarantineResult{Applied: true})
	clk.advance(quarantineRetryMax)
	g.reports(clk, g.m.id, restoredSnap)
	pass(e)
	if sent() != 2 || g.pending() {
		t.Fatalf("sent %d, pending %v; want 2, false", sent(), g.pending())
	}
}

// TestQuarantineSentAgainNotInALoop: a server that keeps reporting itself
// unlocked after a landed quarantine is sent it at doubling intervals.
func TestQuarantineSentAgainNotInALoop(t *testing.T) {
	g, clk := returnedRig(t)
	e := g.e
	before := g.m.count("mysql.quarantine")
	// 0s, 60s, +120s, +240s, +300s, +300s: 6 sends in 17 minutes of
	// reports every 10 s.
	for range 103 {
		g.reports(clk, g.m.id, restoredSnap)
		pass(e)
		clk.advance(10 * time.Second)
	}
	if n := g.m.count("mysql.quarantine") - before; n != 6 {
		t.Fatalf("sent %d times in 17 minutes, want 6", n)
	}
}

// TestQuarantineNotSentOnUnreadReport: no live report, or one that says
// nothing either way, sends nothing and claims nothing.
func TestQuarantineNotSentOnUnreadReport(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(g *promoteRig, clk *retryClock)
	}{
		{"no report", func(g *promoteRig, clk *retryClock) { g.h.set(g.m.id, monitor.View{}) }},
		{"stale report", func(g *promoteRig, clk *retryClock) {
			g.reports(clk, g.m.id, restoredSnap)
			clk.advance(24 * time.Hour)
		}},
		{"MySQL down, pins quarantined", func(g *promoteRig, clk *retryClock) {
			g.reports(clk, g.m.id, proto.HealthSnapshot{RolePin: "quarantined"})
		}},
		{"nothing readable", func(g *promoteRig, clk *retryClock) {
			g.reports(clk, g.m.id, proto.HealthSnapshot{PinError: "rusak"})
		}},
		{"locked", func(g *promoteRig, clk *retryClock) { g.reports(clk, g.m.id, lockedSnap) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			g, clk := returnedRig(t)
			before := g.m.count("mysql.quarantine")
			c.set(g, clk)
			pass(g.e)
			if n := g.m.count("mysql.quarantine") - before; n != 0 {
				t.Fatalf("mysql.quarantine sent %d times", n)
			}
			if msg := g.e.alerts.lastReturned(); msg != "" {
				t.Fatalf("alert = %q", msg)
			}
		})
	}
}

// TestQuarantineNeverSentToOtherRoles: a replica and the master reporting
// the same are never sent a quarantine.
func TestQuarantineNeverSentToOtherRoles(t *testing.T) {
	g, clk := returnedRig(t)
	for _, fa := range []*fakeAgent{g.c, g.b} {
		g.reports(clk, fa.id, restoredSnap)
	}
	g.reports(clk, g.m.id, lockedSnap)
	pass(g.e)
	for _, id := range []int64{g.c.id, g.b.id} {
		if g.e.r.quarantineAgain(id) {
			t.Fatalf("server %d: a re-send was due", id)
		}
	}
	if n := g.c.count("mysql.quarantine") + g.b.count("mysql.quarantine"); n != 0 {
		t.Fatalf("mysql.quarantine sent %d times to servers not quarantined", n)
	}
}

// TestQuarantineNotSentWhileRoleJobRuns: a rebuild (queued, running or
// waiting) or a promote of the topology holds the re-send back; a server
// pinned master is still reported.
func TestQuarantineNotSentWhileRoleJobRuns(t *testing.T) {
	for _, kind := range []string{KindCreateReplica, KindPromotePlanned} {
		t.Run(kind, func(t *testing.T) {
			g, clk := returnedRig(t)
			e := g.e
			server := g.m.id
			if kind == KindPromotePlanned {
				server = g.c.id
			}
			if err := e.st.CreateJob(store.Job{ID: "held", Kind: kind, ServerID: server, TopologyID: g.topo.ID,
				Status: store.JobWaiting, CreatedAt: time.Now(), ParamsJSON: "{}"}, nil); err != nil {
				t.Fatal(err)
			}
			before := g.m.count("mysql.quarantine")
			g.reports(clk, g.m.id, proto.HealthSnapshot{MySQLOK: true, RolePin: "quarantined"})
			pass(e)
			if msg := e.alerts.lastReturned(); msg != "" {
				t.Fatalf("alert for a server a job holds open = %q", msg)
			}
			clk.advance(againSkipped)
			g.reports(clk, g.m.id, restoredSnap)
			pass(e)
			if n := g.m.count("mysql.quarantine") - before; n != 0 {
				t.Fatalf("mysql.quarantine sent %d times while the job runs", n)
			}
			if msg := e.alerts.lastReturned(); !strings.Contains(msg, textReturnedNotLocked) {
				t.Fatalf("alert for a server pinned master = %q", msg)
			}
			if err := e.st.UpdateJob("held", store.JobFailed, 0, "", time.Now()); err != nil {
				t.Fatal(err)
			}
			clk.advance(againSkipped)
			g.reports(clk, g.m.id, restoredSnap)
			pass(e)
			if n := g.m.count("mysql.quarantine") - before; n != 1 {
				t.Fatalf("mysql.quarantine sent %d times after the job ended, want 1", n)
			}
		})
	}
}

// TestRebuildWaitsForQuarantineBeingSent: a rebuild started while a
// quarantine is going out to its server runs no step before that send ends.
func TestRebuildWaitsForQuarantineBeingSent(t *testing.T) {
	g := rebuildRig(t)
	e := g.e
	unlock := e.r.lockTarget(g.m.id)
	id, err := g.startRebuild()
	if err != nil {
		unlock()
		t.Fatal(err)
	}
	begun := func() bool {
		_, steps, err := e.st.GetJob(id)
		if err != nil {
			t.Fatal(err)
		}
		return steps[0].StartedAt != nil
	}
	time.Sleep(300 * time.Millisecond)
	early := begun()
	unlock()
	if early {
		t.Fatal("the rebuild began a step while its server's lock was held")
	}
	e.waitFor("rebuild goes on", begun)
	e.waitIdle(id)
}
