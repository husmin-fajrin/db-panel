package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

var (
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
	const none, alert, send = "nothing", "alert", "alert and send"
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
			g.reports(clk, g.m.id, c.snap(promotionID(g.promotion())))
			pass(e)
			pass(e)
			want := 0
			if c.want == send {
				want = 1
			}
			if n := g.sends() - before; n != want {
				t.Fatalf("mysql.quarantine sent %d times, want %d", n, want)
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
			for _, part := range []string{"db-master", textReturnedWrites, "hapus server itu dari panel"} {
				if !strings.Contains(msg, part) && !(c.want == send && part == "hapus server itu dari panel") {
					t.Fatalf("alert %q lacks %q", msg, part)
				}
			}
			if c.want == send {
				var p proto.QuarantineParams
				g.m.params("mysql.quarantine", &p)
				if !p.Automatic || p.PromotionID != promotionID(g.promotion()) || p.NewMaster.Host != "10.0.0.2" {
					t.Fatalf("sent %+v, want automatic, this promotion, the current master", p)
				}
				if !slices.ContainsFunc(e.alerts.returned, func(m string) bool { return strings.Contains(m, textReturnedAuto) }) {
					t.Fatalf("alerts %q do not say the panel locked it itself", e.alerts.returned)
				}
				return
			}
			released := c.snap("").RootRelease != ""
			if got := strings.Contains(msg, textReturnedReleased); got != released {
				t.Fatalf("alert %q; says root opened it = %v, want %v", msg, got, released)
			}
		})
	}
}

// TestReturnedRefusedSendKeepsRecordAndBacksOff: a refused automatic send
// leaves the delivery on record, shows the agent's words and is tried again
// only after its pause.
func TestReturnedRefusedSendKeepsRecordAndBacksOff(t *testing.T) {
	g, clk := returnedRig(t, true)
	e := g.e
	record := g.oldMasterRecord()
	g.m.fail("mysql.quarantine", "server ini sudah dikarantina mengikuti sumber lain")
	before := g.sends()
	for i, want := range []int{1, 1, 2, 2, 3} {
		g.reports(clk, g.m.id, backSnap)
		pass(e)
		if n := g.sends() - before; n != want {
			t.Fatalf("after pass %d: %d sends, want %d", i, n, want)
		}
		// Nothing, then past the pause of the last send.
		if i%2 == 1 {
			clk.advance(time.Duration(i) * (time.Minute + time.Second))
		}
	}
	if got := g.oldMasterRecord(); got.State != record.State || got.Detail != record.Detail || got.Refused != record.Refused ||
		!got.Recorded {
		t.Fatalf("record = %+v, want unchanged %+v", got, record)
	}
	msg := e.alerts.lastReturned()
	for _, part := range []string{"mengikuti sumber lain", "set-role quarantined", "set-source 10.0.0.2:3306"} {
		if !strings.Contains(msg, part) {
			t.Fatalf("alert %q lacks %q", msg, part)
		}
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
	snap.QuarantinePromotion = promotionID(g.promotion())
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
	if p.Automatic || p.PromotionID != promotionID(g.promotion()) || g.sends()-before != 1 {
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
