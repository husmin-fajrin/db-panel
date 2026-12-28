package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

var (
	masterSnap = proto.HealthSnapshot{MySQLOK: true, RolePin: "master"}
	// backSnap: an old master back as before the promote, from an agent
	// that records and knows neither a release nor that promote.
	backSnap   = proto.HealthSnapshot{MySQLOK: true, RolePin: "master", QuarantineRecords: proto.QuarantineRecordsOK}
	lockedSnap = proto.HealthSnapshot{MySQLOK: true, RolePin: "quarantined", ReadOnly: true, SuperReadOnly: true,
		QuarantineRecords: proto.QuarantineRecordsOK, StartLock: &proto.StartLockState{Present: true, Locked: true}}
)

// returnedRig is pendingRig after the quarantine was delivered to m by an
// agent that answers recorded: m quarantined and connected, the round's
// passes run by hand on clk.
func returnedRig(t *testing.T, recorded bool) (*promoteRig, *retryClock) {
	t.Helper()
	clk := &retryClock{}
	g := pendingRig(t, clk)
	g.e.alerts.st = g.e.st
	// The new master is seen alive and writable.
	g.h.answer(g.c.id, &masterSnap)
	g.m.reply("mysql.quarantine", proto.QuarantineResult{Applied: true, StartLocked: true, Recorded: recorded})
	g.m.attach()
	g.e.r.OnOnline(g.m.id)
	g.e.waitFor("quarantine delivered", func() bool { return !g.pending() })
	if got := g.oldMasterRecord().Recorded; got != recorded {
		t.Fatalf("record Recorded = %v, want %v", got, recorded)
	}
	return g, clk
}

// pass is one look of the round, waited out.
func pass(e *env) {
	e.r.quarantineRetryPass()
	e.waitFor("round idle", func() bool {
		e.r.retryMu.Lock()
		defer e.r.retryMu.Unlock()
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
	g.h.answer(id, &snap)
	g.h.set(id, monitor.View{Status: monitor.Status{Code: monitor.StatusHealthy}, ReceivedAt: clk.Now(), Snap: &snap})
}

func (g *promoteRig) sends() int { return g.m.count("mysql.quarantine") }

// TestReturnedOldMasterSentOnlyOnProof: the panel sends the quarantine by
// itself only on a report pinned master from an agent that says it records,
// has no release on record and does not know the promotion. Every other
// open report only raises the alert, and no report here ever downgrades the
// delivered record.
func TestReturnedOldMasterSentOnlyOnProof(t *testing.T) {
	with := func(f func(s *proto.HealthSnapshot)) proto.HealthSnapshot {
		s := backSnap
		f(&s)
		return s
	}
	const none, alert, send = "nothing", "alert", "alert, restored"
	for name, c := range map[string]struct {
		snap     func(promotion string) proto.HealthSnapshot
		recorded bool
		want     string
	}{
		"proof":            {func(string) proto.HealthSnapshot { return backSnap }, true, send},
		"proof MySQL down": {func(string) proto.HealthSnapshot { return with(func(s *proto.HealthSnapshot) { s.MySQLOK = false }) }, true, send},
		"knows another promote": {func(string) proto.HealthSnapshot {
			return with(func(s *proto.HealthSnapshot) { s.QuarantinePromotion = "1-1" })
		}, true, send},
		"released": {func(string) proto.HealthSnapshot {
			return with(func(s *proto.HealthSnapshot) { s.RootRelease = "1-1" })
		}, true, alert},
		"released, promote unknown": {func(string) proto.HealthSnapshot {
			return with(func(s *proto.HealthSnapshot) { s.RootRelease = proto.RootReleaseUnknown })
		}, true, alert},
		"knows this promote": {func(p string) proto.HealthSnapshot {
			return with(func(s *proto.HealthSnapshot) { s.QuarantinePromotion = p })
		}, true, alert},
		"records unreadable": {func(string) proto.HealthSnapshot {
			return with(func(s *proto.HealthSnapshot) { s.QuarantineRecords = proto.QuarantineRecordsUnreadable })
		}, true, alert},
		"old agent":             {func(string) proto.HealthSnapshot { return proto.HealthSnapshot{MySQLOK: true, RolePin: "master"} }, true, alert},
		"delivery not recorded": {func(string) proto.HealthSnapshot { return backSnap }, false, alert},
		"pin quarantined, writable": {func(string) proto.HealthSnapshot {
			return with(func(s *proto.HealthSnapshot) { s.RolePin, s.ReadOnly = "quarantined", true })
		}, true, alert},
		"pin unassigned, writable": {func(string) proto.HealthSnapshot {
			return with(func(s *proto.HealthSnapshot) { s.RolePin = "unassigned" })
		}, true, alert},
		"pins unreadable, writable": {func(string) proto.HealthSnapshot {
			return with(func(s *proto.HealthSnapshot) { s.RolePin, s.PinError = "", "role: rusak" })
		}, true, alert},
		"pins unreadable, read-only": {func(string) proto.HealthSnapshot {
			return with(func(s *proto.HealthSnapshot) { s.PinError, s.ReadOnly, s.SuperReadOnly = "role: rusak", true, true })
		}, true, none},
		"locked": {func(string) proto.HealthSnapshot { return lockedSnap }, true, none},
		"no start lock": {func(string) proto.HealthSnapshot {
			s := lockedSnap
			s.StartLock = &proto.StartLockState{Reason: "x"}
			return s
		}, true, none},
		"MySQL down, pin quarantined": {func(string) proto.HealthSnapshot {
			return with(func(s *proto.HealthSnapshot) { s.RolePin, s.MySQLOK = "quarantined", false })
		}, true, none},
	} {
		t.Run(name, func(t *testing.T) {
			g, clk := returnedRig(t, c.recorded)
			e := g.e
			before := g.sends()
			g.reports(clk, g.m.id, c.snap(monitor.PromotionID(g.promotion())))
			pass(e)
			pass(e)
			if n := g.sends() - before; n != 0 {
				t.Fatalf("mysql.quarantine sent %d times, want never", n)
			}
			if g.pending() {
				t.Fatal("the delivered record was downgraded")
			}
			msg := e.alerts.lastReturned()
			if c.want == none {
				if msg != "" {
					t.Fatalf("alert %q, want none", msg)
				}
				return
			}
			for _, part := range []string{"db-master", textReturnedWrites, "jangan kunci"} {
				if !strings.Contains(msg, part) {
					t.Fatalf("alert %q lacks %q", msg, part)
				}
			}
			if got := strings.Contains(msg, textReturnedRestored); got != (c.want == send) {
				t.Fatalf("alert %q; says restored = %v, want %v", msg, got, c.want == send)
			}
			released := c.snap("").RootRelease != ""
			if got := strings.Contains(msg, textReturnedReleased); got != released {
				t.Fatalf("alert %q; says root opened it = %v, want %v", msg, got, released)
			}
		})
	}
}

// restart drops what the Runner keeps in memory of returned servers.
func restart(e *env) {
	e.r.retryMu.Lock()
	defer e.r.retryMu.Unlock()
	clear(e.r.again)
}

// looks reports snap for m and runs the round, several times over hours.
func (g *promoteRig) looks(clk *retryClock, snap proto.HealthSnapshot) {
	for range 4 {
		g.reports(clk, g.m.id, snap)
		pass(g.e)
		clk.advance(time.Hour)
		restart(g.e)
	}
}

// endEpisode closes the open alert, as the Monitor does once the server
// reads locked.
func (g *promoteRig) endEpisode() {
	g.e.t.Helper()
	a, err := g.e.st.GetOpenAlert(monitor.KindMasterReturned, g.m.id)
	if err != nil {
		g.e.t.Fatal(err)
	}
	if err := g.e.st.CloseAlert(a.ID, time.Now()); err != nil {
		g.e.t.Fatal(err)
	}
}

// TestReturnedNeverSentByItself: the panel never sends the quarantine of a
// returned master by itself: not on proof, not when the new master is seen
// alive, not after a restart, and not when the panel first sees the return
// after the new master is back. It spends and records no attempt, and says
// that it only warns.
func TestReturnedNeverSentByItself(t *testing.T) {
	for name, newMaster := range map[string]func(g *promoteRig){
		"new master alive at the first sight": func(*promoteRig) {},
		"new master dead":                     func(g *promoteRig) { g.h.answer(g.c.id, nil) },
	} {
		t.Run(name, func(t *testing.T) {
			g, clk := returnedRig(t, true)
			before := g.sends()
			newMaster(g)
			restart(g.e)
			g.looks(clk, backSnap)
			g.h.answer(g.c.id, &masterSnap)
			g.looks(clk, backSnap)
			if n := g.sends() - before; n != 0 {
				t.Fatalf("sent %d times, want never", n)
			}
			if rec := g.oldMasterRecord(); rec.AutoEpisode != "" || rec.AutoOutcome != "" {
				t.Fatalf("an attempt is on record: %+v", rec)
			}
			msg := g.e.alerts.lastReturned()
			for _, part := range []string{textReturnedNeverAuto, textReturnedRestored, textReturnedButton, "jangan kunci"} {
				if !strings.Contains(msg, part) {
					t.Fatalf("alert %q lacks %q", msg, part)
				}
			}
			for _, part := range []string{textReturnedAuto, "mencoba", textReturnedReleased} {
				if strings.Contains(msg, part) {
					t.Fatalf("alert %q has %q", msg, part)
				}
			}
		})
	}
}

// TestReturnedAlertLockedWording: once the report reads locked again an
// open alert says so; with no alert open nothing is said.
func TestReturnedAlertLockedWording(t *testing.T) {
	g, clk := returnedRig(t, true)
	e := g.e
	g.reports(clk, g.m.id, lockedSnap)
	pass(e)
	if msg := e.alerts.lastReturned(); msg != "" {
		t.Fatalf("alert without a return: %q", msg)
	}
	if _, err := e.st.OpenAlert(store.Alert{ServerID: g.m.id, Kind: monitor.KindMasterReturned, Message: "x", OpenedAt: clk.Now()}); err != nil {
		t.Fatal(err)
	}
	pass(e)
	msg := e.alerts.lastReturned()
	if !strings.Contains(msg, textReturnedLocked) || strings.Contains(msg, "hapus server itu") || strings.Contains(msg, textReturnedAuto) {
		t.Fatalf("alert %q", msg)
	}
}

// TestReturnedNotSentWhileJobOrPromote: while a job runs or waits on the
// server nothing is sent by itself, but the alert still appears; a rebuild
// that is loading under the quarantined pin is not a return.
func TestReturnedNotSentWhileJobOrPromote(t *testing.T) {
	for name, c := range map[string]struct {
		kind, status string
	}{
		"rebuild queued":  {KindCreateReplica, store.JobQueued},
		"rebuild running": {KindCreateReplica, store.JobRunning},
		"rebuild waiting": {KindCreateReplica, store.JobWaiting},
		"resync waiting":  {KindResyncReplica, store.JobWaiting},
		"tls running":     {KindMySQLTLS, store.JobRunning},
	} {
		t.Run(name, func(t *testing.T) {
			g, clk := returnedRig(t, true)
			e := g.e
			if err := e.st.CreateJob(store.Job{ID: "busy", Kind: c.kind, ServerID: g.m.id, ParamsJSON: "{}", CreatedAt: time.Now()},
				[]string{"a"}); err != nil {
				t.Fatal(err)
			}
			if c.status != store.JobQueued {
				if err := e.st.UpdateJob("busy", c.status, 0, "", time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			before := g.sends()
			g.reports(clk, g.m.id, backSnap)
			pass(e)
			if n := g.sends() - before; n != 0 {
				t.Fatalf("sent %d with a job %s", n, c.status)
			}
			if e.alerts.lastReturned() == "" {
				t.Fatal("no alert while the job stands")
			}
			said := len(e.alerts.returned)
			loading := backSnap
			loading.RolePin = "quarantined"
			g.reports(clk, g.m.id, loading)
			pass(e)
			silent := c.status != store.JobWaiting && seedsReplica(c.kind)
			if got := len(e.alerts.returned) == said; got != silent {
				t.Fatalf("writable under the quarantined pin: silent = %v, want %v", got, silent)
			}
		})
	}
}

// TestReturnedDeliveryLearnedFromReport: a pending quarantine whose answer
// was lost is recorded as delivered once the agent reports that promotion,
// and nothing more is sent, not even after root released it.
func TestReturnedDeliveryLearnedFromReport(t *testing.T) {
	clk := &retryClock{}
	g := pendingRig(t, clk)
	g.m.attach()
	snap := lockedSnap
	snap.QuarantinePromotion = monitor.PromotionID(g.promotion())
	snap.RootRelease = snap.QuarantinePromotion
	snap.RolePin, snap.ReadOnly, snap.SuperReadOnly = "master", false, false
	g.reports(clk, g.m.id, snap)
	before := g.sends()
	g.e.r.OnOnline(g.m.id)
	g.e.waitFor("delivery learned", func() bool { return !g.pending() })
	if rec := g.oldMasterRecord(); !rec.Recorded {
		t.Fatalf("record = %+v, want recorded", rec)
	}
	pass(g.e)
	if n := g.sends() - before; n != 0 {
		t.Fatalf("sent %d", n)
	}
}

// TestRequarantineOldMaster: the button sends the quarantine, not marked
// automatic, also over a release; it is refused with a job running, for a
// quarantine never delivered, and for a server not quarantined.
func TestRequarantineOldMaster(t *testing.T) {
	g, clk := returnedRig(t, false)
	e := g.e
	released := backSnap
	released.RootRelease = proto.RootReleaseUnknown
	g.reports(clk, g.m.id, released)
	before := g.sends()
	res, err := e.r.RequarantineOldMaster(context.Background(), g.m.id)
	if err != nil || !res.Applied {
		t.Fatalf("Requarantine = %+v, %v", res, err)
	}
	var p proto.QuarantineParams
	g.m.params("mysql.quarantine", &p)
	if p.Automatic || p.PromotionID != monitor.PromotionID(g.promotion()) || g.sends()-before != 1 {
		t.Fatalf("sent %+v (%d)", p, g.sends()-before)
	}

	// A job that waits does not hold the button; a running one does.
	if err := e.st.CreateJob(store.Job{ID: "busy", Kind: KindCreateReplica, ServerID: g.m.id, ParamsJSON: "{}", CreatedAt: time.Now()},
		[]string{"a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.r.RequarantineOldMaster(context.Background(), g.m.id); !errors.Is(err, ErrRequarantineBusy) {
		t.Fatalf("queued job: %v", err)
	}
	if err := e.st.UpdateJob("busy", store.JobWaiting, 0, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.r.RequarantineOldMaster(context.Background(), g.m.id); err != nil {
		t.Fatalf("waiting job: %v", err)
	}

	if _, err := e.r.RequarantineOldMaster(context.Background(), g.c.id); !errors.Is(err, ErrRequarantineNotApplicable) {
		t.Fatalf("the new master: %v", err)
	}
	// A refusal is returned and leaves the record.
	g.m.fail("mysql.quarantine", "sibuk")
	if _, err := e.r.RequarantineOldMaster(context.Background(), g.m.id); err == nil || g.pending() {
		t.Fatalf("refusal: err %v, pending %v", err, g.pending())
	}

	pg := pendingRig(t, nil)
	if _, err := pg.e.r.RequarantineOldMaster(context.Background(), pg.m.id); !errors.Is(err, ErrRequarantineNotApplicable) {
		t.Fatalf("never delivered: %v", err)
	}
}

// TestDeleteWaitsForTheSendLock: deleting a quarantined server waits for a
// send that is under way.
func TestDeleteWaitsForTheSendLock(t *testing.T) {
	g, _ := returnedRig(t, true)
	e := g.e
	if _, err := e.r.ConfirmCutover(g.topo.ID); err != nil {
		t.Fatal(err)
	}
	unlock := e.r.lockTarget(g.m.id)
	defer unlock()
	done := make(chan error, 1)
	go func() { done <- e.r.DeleteServer(context.Background(), g.m.id) }()
	select {
	case err := <-done:
		t.Fatalf("delete did not wait for the send: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	unlock()
	if err := <-done; err != nil {
		t.Fatalf("delete: %v", err)
	}
}

// TestRebuildWaitsForTheSendLock: the job that rebuilds an old master runs
// no step while a send to that server is under way.
func TestRebuildWaitsForTheSendLock(t *testing.T) {
	g := rebuildRig(t)
	e := g.e
	g.m.reply("mysql.rebuildApproval", proto.RebuildApprovalResult{})
	unlock := e.r.lockTarget(g.m.id)
	defer unlock()
	id, err := g.startRebuild()
	if err != nil {
		t.Fatalf("StartCreateReplica: %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	if j, _, err := e.st.GetJob(id); err != nil || j.Status != store.JobQueued {
		t.Fatalf("job under a send = %+v, %v; want queued", j, err)
	}
	unlock()
	e.waitFor("the job to run", func() bool {
		j, _, err := e.st.GetJob(id)
		return err == nil && j.Status != store.JobQueued
	})
}

// TestReturnedAlertOffersCheckOnlyWhereItRuns: the locked alert names
// "Periksa data tertinggal" only while the panel offers it: not after a
// rebuild began its copy, not once no topology names the old master.
func TestReturnedAlertOffersCheckOnlyWhereItRuns(t *testing.T) {
	for name, c := range map[string]struct {
		change func(t *testing.T, g *promoteRig)
		check  bool
	}{
		"offered": {func(*testing.T, *promoteRig) {}, true},
		"rebuild began its copy": {func(t *testing.T, g *promoteRig) {
			params := fmt.Sprintf(`{"master_server_id":%d,"rebuild_old_master":true,"rebuild_promotion_id":%d}`, g.c.id, g.promotion().ID)
			if err := g.e.st.CreateJob(store.Job{ID: "copied", Kind: KindCreateReplica, ServerID: g.m.id, ParamsJSON: params,
				CreatedAt: time.Now()}, []string{"a", stepCopyName, "c"}); err != nil {
				t.Fatal(err)
			}
			if err := g.e.st.UpdateJob("copied", store.JobFailed, 2, "x", time.Now()); err != nil {
				t.Fatal(err)
			}
		}, false},
		"promoted again": {func(t *testing.T, g *promoteRig) {
			if err := g.e.st.SwapMaster(g.topo.ID, g.c.id, g.b.id, "10.0.0.3", 3306, "job:test", time.Now()); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			g, clk := returnedRig(t, true)
			e := g.e
			c.change(t, g)
			// The alert is already open, as after a panel restart.
			if _, err := e.st.OpenAlert(store.Alert{ServerID: g.m.id, Kind: monitor.KindMasterReturned, Message: "x",
				OpenedAt: clk.Now()}); err != nil {
				t.Fatal(err)
			}
			g.reports(clk, g.m.id, lockedSnap)
			pass(e)
			msg := e.alerts.lastReturned()
			if !strings.Contains(msg, textReturnedLocked) || strings.Contains(msg, textReturnedCheck) != c.check {
				t.Fatalf("alert %q; names the check = %v, want %v", msg, !c.check, c.check)
			}
		})
	}
}

// releasedSnap: opened by root ago before the report.
func releasedSnap(clk *retryClock, ago time.Duration) proto.HealthSnapshot {
	s := backSnap
	s.ClockUnixMS = clk.Now().UnixMilli()
	s.RootRelease, s.RootReleaseAt = proto.RootReleaseUnknown, clk.Now().Add(-ago).Unix()
	return s
}

// pendingAt is pendingRig with a promote that ran from 50 to 10 minutes ago.
func pendingAt(t *testing.T) (*promoteRig, *retryClock) {
	t.Helper()
	clk := &retryClock{}
	g := pendingRig(t, clk)
	clk.advance(time.Hour)
	p := g.promotion()
	finished := clk.Now().Add(-10 * time.Minute)
	p.StartedAt, p.FinishedAt, p.WritableAt = clk.Now().Add(-50*time.Minute), &finished, &finished
	if err := g.e.st.UpdatePromotion(p); err != nil {
		t.Fatal(err)
	}
	g.e.alerts.st = g.e.st
	g.m.reply("mysql.quarantine", proto.QuarantineResult{Applied: true, StartLocked: true, Recorded: true})
	return g, clk
}

func (g *promoteRig) checksOf(id int64) int {
	g.h.mu.Lock()
	defer g.h.mu.Unlock()
	n := 0
	for _, c := range g.h.checks {
		if c == id {
			n++
		}
	}
	return n
}

// TestPendingQuarantineSentAtEveryConnect (N1, N2): a quarantine never
// delivered goes out at once when the agent connects, without asking for a
// report, whatever the reports say short of a release after the promote.
func TestPendingQuarantineSentAtEveryConnect(t *testing.T) {
	released := func(ago time.Duration) func(*retryClock) *proto.HealthSnapshot {
		return func(clk *retryClock) *proto.HealthSnapshot { s := releasedSnap(clk, ago); return &s }
	}
	for name, snap := range map[string]func(*retryClock) *proto.HealthSnapshot{
		// CheckNow refused: a reconnect within 10 s, "Periksa sekarang".
		"no report, CheckNow refused": func(*retryClock) *proto.HealthSnapshot { return nil },
		"old agent":                   func(*retryClock) *proto.HealthSnapshot { return &masterSnap },
		"records unreadable": func(clk *retryClock) *proto.HealthSnapshot {
			s := releasedSnap(clk, 0)
			s.QuarantineRecords = proto.QuarantineRecordsUnreadable
			return &s
		},
		"released during the unfinished promote": released(30 * time.Minute),
		"released, time unknown": func(clk *retryClock) *proto.HealthSnapshot {
			s := releasedSnap(clk, 0)
			s.RootReleaseAt = 0
			return &s
		},
	} {
		t.Run(name, func(t *testing.T) {
			g, clk := pendingAt(t)
			if s := snap(clk); s != nil {
				g.reports(clk, g.m.id, *s)
			} else {
				g.h.answer(g.m.id, nil)
			}
			before, checks := g.sends(), g.checksOf(g.m.id)
			g.m.attach()
			g.e.r.OnOnline(g.m.id)
			g.e.waitFor("sent", func() bool { return g.sends() == before+1 && !g.pending() })
			if n := g.checksOf(g.m.id) - checks; n != 0 {
				t.Fatalf("asked for %d reports before the send", n)
			}
		})
	}
}

// TestPendingQuarantineHeldAfterRelease (N1): root opened the server after
// the promote finished: the pending quarantine is not sent, the alert says
// so and offers the button, which sends it.
func TestPendingQuarantineHeldAfterRelease(t *testing.T) {
	g, clk := pendingAt(t)
	e, ctx := g.e, context.Background()
	g.reports(clk, g.m.id, releasedSnap(clk, time.Minute))
	before := g.sends()
	g.m.attach()
	g.e.r.OnOnline(g.m.id)
	pass(e)
	clk.advance(time.Hour)
	pass(e)
	time.Sleep(50 * time.Millisecond)
	if n := g.sends() - before; n != 0 || !g.pending() {
		t.Fatalf("sent %d times, pending %v", n, g.pending())
	}
	msg := e.alerts.lastReturned()
	for _, part := range []string{"belum dikarantina", textReturnedReleased, "Pasang karantina lagi", "jangan kunci"} {
		if !strings.Contains(msg, part) {
			t.Fatalf("alert %q lacks %q", msg, part)
		}
	}
	if strings.Contains(msg, "sudah dikarantina") || strings.Contains(msg, textReturnedNeverAuto) {
		t.Fatalf("alert %q is false for a pending quarantine", msg)
	}
	if err := e.r.AcknowledgeOpen(ctx, g.m.id); err != nil {
		t.Fatal(err)
	}
	n := len(e.alerts.returned)
	pass(e)
	if len(e.alerts.returned) != n {
		t.Fatalf("alert back after the acknowledgement: %q", e.alerts.lastReturned())
	}
	if _, err := e.r.RequarantineOldMaster(ctx, g.m.id); err != nil {
		t.Fatal(err)
	}
	if g.sends()-before != 1 || g.pending() {
		t.Fatalf("the button: %d sends, pending %v", g.sends()-before, g.pending())
	}
}

// TestAcknowledgeOpen (I2): a server root released is acknowledged; the
// alert ends and returns when the state changes again.
func TestAcknowledgeOpen(t *testing.T) {
	g, clk := returnedRig(t, true)
	e, ctx := g.e, context.Background()
	open := func() bool {
		_, err := e.st.GetOpenAlert(monitor.KindMasterReturned, g.m.id)
		return err == nil
	}
	g.reports(clk, g.m.id, backSnap)
	g.h.answer(g.c.id, nil)
	pass(e)
	if err := e.r.AcknowledgeOpen(ctx, g.m.id); !errors.Is(err, ErrNotReleased) || !open() {
		t.Fatalf("not released: %v, open %v", err, open())
	}
	released := releasedSnap(clk, 0)
	g.reports(clk, g.m.id, released)
	pass(e)
	if msg := e.alerts.lastReturned(); !strings.Contains(msg, "Server ini memang dibuka dengan sengaja") {
		t.Fatalf("alert %q does not name the acknowledgement", msg)
	}
	if err := e.r.AcknowledgeOpen(ctx, g.m.id); err != nil || open() {
		t.Fatalf("acknowledge: %v, open %v", err, open())
	}
	n := len(e.alerts.returned)
	restart(e)
	g.reports(clk, g.m.id, released)
	pass(e)
	if len(e.alerts.returned) != n || open() {
		t.Fatalf("alert back after the acknowledgement: %q", e.alerts.lastReturned())
	}
	// Released again later: a new state.
	clk.advance(time.Hour)
	g.reports(clk, g.m.id, releasedSnap(clk, 0))
	pass(e)
	if !open() {
		t.Fatal("no alert after a new release")
	}
	if err := e.r.AcknowledgeOpen(ctx, g.m.id); err != nil {
		t.Fatal(err)
	}
	// Locked, then open again with the same record: a new state too.
	g.reports(clk, g.m.id, lockedSnap)
	pass(e)
	g.reports(clk, g.m.id, releasedSnap(clk, 0))
	pass(e)
	if !open() {
		t.Fatal("no alert after locked and open again")
	}
}

// TestReturnedExitsNamed (I3): the alert names deleting the server only
// where the panel would delete it.
func TestReturnedExitsNamed(t *testing.T) {
	for name, c := range map[string]struct {
		local, confirmed bool
		deletes          bool
	}{
		"cutover not confirmed": {false, false, false},
		"panel host":            {true, true, false},
		"deletable":             {false, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			g, clk := returnedRig(t, false)
			if c.confirmed {
				if _, err := g.e.r.ConfirmCutover(g.promotion().TopologyID); err != nil {
					t.Fatal(err)
				}
			}
			if c.local {
				g.e.r.d.LocalServerID = g.m.id
			}
			g.reports(clk, g.m.id, backSnap)
			pass(g.e)
			msg := g.e.alerts.lastReturned()
			if got := strings.Contains(msg, "hapus server itu dari panel"); got != c.deletes {
				t.Fatalf("alert %q names delete = %v, want %v", msg, got, c.deletes)
			}
		})
	}
}

// TestPendingQuarantineHeldTexts: what the delete refusal and the cutover
// warning say of a pending quarantine held back is true.
func TestPendingQuarantineHeldTexts(t *testing.T) {
	g, clk := pendingAt(t)
	e, ctx := g.e, context.Background()
	g.reports(clk, g.m.id, releasedSnap(clk, time.Minute))
	warning, err := e.r.ConfirmCutover(g.promotion().TopologyID)
	if err != nil {
		t.Fatal(err)
	}
	err = e.r.DeleteServer(ctx, g.m.id)
	if !errors.Is(err, ErrQuarantinePending) {
		t.Fatalf("delete = %v", err)
	}
	for _, text := range []string{warning, err.Error()} {
		if strings.Contains(text, "terjangkau") || !strings.Contains(text, "root membuka") {
			t.Fatalf("text %q blames the agent or does not say root opened it", text)
		}
	}
}

// writableAt backdates when the new master became writable.
func (g *promoteRig) writableAt(clk *retryClock, ago time.Duration) {
	g.e.t.Helper()
	p := g.promotion()
	at := clk.Now().Add(-ago)
	p.WritableAt = &at
	if err := g.e.st.UpdatePromotion(p); err != nil {
		g.e.t.Fatal(err)
	}
}

// partialRig is a promote left partial: its quarantine failed and b was not
// repointed.
func partialRig(t *testing.T) (*promoteRig, *retryClock, string) {
	t.Helper()
	g := newPromoteRig(t)
	e := g.e
	e.alerts.st = e.st
	e.r.connectWait = 50 * time.Millisecond
	g.m.fail("mysql.quarantine", "master lama tidak menjawab")
	g.b.fail("mysql.repoint", "replika menolak")
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	e.waitJob(id, store.JobPartial)
	if g.promotion().WritableAt == nil {
		t.Fatal("the moment the new master became writable is not kept")
	}
	g.m.reply("mysql.quarantine", proto.QuarantineResult{Applied: true, StartLocked: true, Recorded: true})
	g.b.reply("mysql.repoint", proto.RepointResult{})
	return g, &retryClock{}, id
}

// retried runs "Ulangi dari tahap ini" and waits for the job to succeed.
func (g *promoteRig) retried(id string) {
	g.e.t.Helper()
	if err := g.e.r.Retry(id, JobAck{}); err != nil {
		g.e.t.Fatalf("Retry: %v", err)
	}
	g.e.waitJob(id, store.JobSucceeded)
}

// TestRetryObeysHoldAndKeepsIt (R1): Ulangi does not send to a server root
// opened; repairing a replica moves neither the hold nor the
// acknowledgement.
func TestRetryObeysHoldAndKeepsIt(t *testing.T) {
	g, clk, id := partialRig(t)
	e, ctx := g.e, context.Background()
	g.writableAt(clk, 10*time.Minute)
	writable := *g.promotion().WritableAt
	g.reports(clk, g.m.id, releasedSnap(clk, 5*time.Minute))
	pass(e)
	if err := e.r.AcknowledgeOpen(ctx, g.m.id); err != nil {
		t.Fatal(err)
	}
	before, told := g.sends(), len(e.alerts.returned)
	g.retried(id)
	pass(e)
	if n := g.sends() - before; n != 0 || !g.pending() {
		t.Fatalf("Ulangi: %d sends, pending %v", n, g.pending())
	}
	if got := g.promotion().WritableAt; got == nil || !got.Equal(writable) {
		t.Fatalf("WritableAt = %v, want %v", got, writable)
	}
	if len(e.alerts.returned) != told {
		t.Fatalf("alert back after Ulangi: %q", e.alerts.lastReturned())
	}
}

// TestRetryRaisesTheHeldAlert: an unacknowledged hold met by Ulangi has its
// alert.
func TestRetryRaisesTheHeldAlert(t *testing.T) {
	g, clk, id := partialRig(t)
	g.writableAt(clk, 10*time.Minute)
	g.reports(clk, g.m.id, releasedSnap(clk, 5*time.Minute))
	before := g.sends()
	g.retried(id)
	if n := g.sends() - before; n != 0 {
		t.Fatalf("Ulangi sent %d times", n)
	}
	if msg := g.e.alerts.lastReturned(); !strings.Contains(msg, "belum dikarantina") {
		t.Fatalf("alert %q", msg)
	}
}

// TestRetryNeverSendsDelivered (R1): a delivered quarantine is not sent by
// Ulangi, and stays delivered.
func TestRetryNeverSendsDelivered(t *testing.T) {
	for name, offline := range map[string]bool{"agent online": false, "agent offline": true} {
		t.Run(name, func(t *testing.T) {
			g, _, id := partialRig(t)
			g.h.answer(g.m.id, &masterSnap)
			g.e.r.sendPendingQuarantine(g.m.id)
			if g.pending() {
				t.Fatal("not delivered")
			}
			g.m.fail("mysql.quarantine", "menolak")
			if offline {
				g.offline(g.m)
			}
			before := g.sends()
			g.retried(id)
			if n := g.sends() - before; n != 0 || g.pending() {
				t.Fatalf("Ulangi: %d sends, pending %v", n, g.pending())
			}
		})
	}
}

// TestHeldNotOpenNamesOnlyWhatWorks (R2): a held server that is not open is
// not called open, and only exits offered for it are named.
func TestHeldNotOpenNamesOnlyWhatWorks(t *testing.T) {
	for name, pin := range map[string]string{"replica": "replica", "unassigned": "unassigned"} {
		t.Run(name, func(t *testing.T) {
			g, clk := pendingAt(t)
			e, ctx := g.e, context.Background()
			s := releasedSnap(clk, time.Minute)
			s.RolePin, s.ReadOnly, s.SuperReadOnly = pin, true, true
			g.reports(clk, g.m.id, s)
			g.m.attach()
			pass(e)
			msg := e.alerts.lastReturned()
			for _, part := range []string{"belum dikarantina", "set-role quarantined", "set-source 10.0.0.2:3306"} {
				if !strings.Contains(msg, part) {
					t.Fatalf("alert %q lacks %q", msg, part)
				}
			}
			warning, err := e.r.ConfirmCutover(g.promotion().TopologyID)
			if err != nil {
				t.Fatal(err)
			}
			err = e.r.DeleteServer(ctx, g.m.id)
			if !errors.Is(err, ErrQuarantinePending) {
				t.Fatalf("delete = %v", err)
			}
			for _, text := range []string{msg, warning, err.Error()} {
				for _, bad := range []string{"melapor terbuka", "membuka", "memang dibuka", `tekan "Pasang`} {
					if strings.Contains(text, bad) {
						t.Fatalf("%q in %q", bad, text)
					}
				}
				if !strings.Contains(text, "set-role quarantined") {
					t.Fatalf("no working exit in %q", text)
				}
			}
		})
	}
}

// TestHeldOfflineNamesTheCommand (R2): with the agent offline no button is
// shown, so the delete refusal names the command.
func TestHeldOfflineNamesTheCommand(t *testing.T) {
	g, clk := pendingAt(t)
	g.reports(clk, g.m.id, releasedSnap(clk, time.Minute))
	warning, err := g.e.r.ConfirmCutover(g.promotion().TopologyID)
	if err != nil {
		t.Fatal(err)
	}
	err = g.e.r.DeleteServer(context.Background(), g.m.id)
	for _, text := range []string{warning, fmt.Sprint(err)} {
		if strings.Contains(text, `tekan "Pasang`) || !strings.Contains(text, "set-role quarantined") {
			t.Fatalf("offline: %q", text)
		}
	}
}

// TestPendingSendWaitsForTheConnectReport: at connect the send waits a short
// while for the report the connect brings, and goes when none comes.
func TestPendingSendWaitsForTheConnectReport(t *testing.T) {
	for name, c := range map[string]struct {
		report string
		sent   int
	}{"released while away": {"released", 0}, "no release": {"plain", 1}, "no report": {"", 1}} {
		t.Run(name, func(t *testing.T) {
			g, clk := pendingAt(t)
			e := g.e
			e.r.connectWait = time.Second
			g.h.answer(g.m.id, nil)
			before := g.sends()
			g.m.attach()
			start := time.Now()
			e.r.OnOnline(g.m.id)
			time.Sleep(200 * time.Millisecond)
			if n := g.sends() - before; n != 0 {
				t.Fatalf("sent %d times before any report", n)
			}
			if c.report != "" {
				s := backSnap
				if c.report == "released" {
					s = releasedSnap(clk, time.Minute)
				}
				g.h.set(g.m.id, monitor.View{ReceivedAt: clk.Now(), ArrivedAt: clk.Now(), Snap: &s})
			}
			e.waitFor("decided", func() bool { return g.sends()-before == c.sent && (c.sent == 1 || e.alerts.lastReturned() != "") })
			if c.report == "" && time.Since(start) < time.Second {
				t.Fatal("sent before the wait ended")
			}
			if c.report == "plain" && time.Since(start) >= time.Second {
				t.Fatal("waited out the bound although the report came")
			}
			if n := g.sends() - before; n != c.sent {
				t.Fatalf("sent %d times, want %d", n, c.sent)
			}
		})
	}
}

// TestOnlyTheButtonMayForgetTheRelease: a pending send the operator did not
// ask for tells the agent to refuse over a release; the button does not.
func TestOnlyTheButtonMayForgetTheRelease(t *testing.T) {
	g, clk := pendingAt(t)
	g.h.answer(g.m.id, &masterSnap)
	g.m.attach()
	g.e.r.connectWait = 50 * time.Millisecond
	g.e.r.OnOnline(g.m.id)
	g.e.waitFor("sent", func() bool { return !g.pending() })
	var p proto.QuarantineParams
	g.m.params("mysql.quarantine", &p)
	if p.HoldReleaseSec <= 0 || p.HoldReleaseSec > 600 {
		t.Fatalf("pending send: HoldReleaseSec %d", p.HoldReleaseSec)
	}

	g, clk = pendingAt(t)
	g.reports(clk, g.m.id, releasedSnap(clk, time.Minute))
	g.m.attach()
	if _, err := g.e.r.RequarantineOldMaster(context.Background(), g.m.id); err != nil {
		t.Fatal(err)
	}
	p = proto.QuarantineParams{}
	g.m.params("mysql.quarantine", &p)
	if p.HoldReleaseSec != 0 {
		t.Fatalf("button: HoldReleaseSec %d", p.HoldReleaseSec)
	}
}
