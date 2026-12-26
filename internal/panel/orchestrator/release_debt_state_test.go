package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

func (e *env) server(id int64) store.Server {
	e.t.Helper()
	srv, err := e.st.GetServer(id)
	if err != nil {
		e.t.Fatal(err)
	}
	return srv
}

func wantText(t *testing.T, text string, has, lacks []string) {
	t.Helper()
	for _, w := range has {
		if !strings.Contains(text, w) {
			t.Errorf("text lacks %q:\n%s", w, text)
		}
	}
	for _, w := range lacks {
		if strings.Contains(text, w) {
			t.Errorf("text has %q:\n%s", w, text)
		}
	}
}

// The debt records the source the replica itself follows, not the one the
// topology has moved on to.
func TestDetachDebtRecordsTheSourceFollowed(t *testing.T) {
	// d is gone when its planned promote repoints it, so it waits in
	// needs_repoint with the old master still pinned.
	for _, reported := range []bool{true, false} {
		name := map[bool]string{true: "promoted first, pin reported", false: "promoted first, never reported"}[reported]
		t.Run(name, func(t *testing.T) {
			g := newPromoteRig(t)
			e := g.e
			old := g.topo.SourceHost
			g.d.fail("mysql.probeSource", "tidak terjangkau")
			g.offlineAtLock(g.d)
			id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id,
				AcceptUnreachable: []int64{g.d.id}})
			if err != nil {
				t.Fatalf("StartPromote: %v", err)
			}
			e.waitJob(id, store.JobSucceeded)
			topo, err := e.st.GetTopology(g.topo.ID)
			if err != nil || topo.SourceHost == old || e.replica(g.d.id).State != store.ReplicaNeedsRepoint {
				t.Fatalf("topology %+v (old source %s), d %+v, %v", topo, old, e.replica(g.d.id), err)
			}
			// What a second promote-less change would leave: the pin wins.
			want := old + ":3306"
			if reported {
				want = "10.0.0.77:3306"
				g.h.set(g.d.id, monitor.View{Snap: &proto.HealthSnapshot{RolePin: store.RoleReplica, SourcePin: want}})
			} else {
				g.h.set(g.d.id, monitor.View{})
			}
			if _, err := e.r.DetachReplica(context.Background(), g.d.id); err != nil {
				t.Fatalf("DetachReplica: %v", err)
			}
			if got := e.server(g.d.id).ReleaseDebt; got != want {
				t.Fatalf("debt = %q, want %q", got, want)
			}
		})
	}
	t.Run("master address changed, then paid", func(t *testing.T) {
		g := newDetachRig(t)
		g.e.exec("UPDATE topologies SET source_host = 'db.baru.lan'")
		g.view(pinnedReport())
		g.r.detach()
		g.detach(t)
		if d := g.debt(t); d != debtSource {
			t.Fatalf("debt = %q, want %q", d, debtSource)
		}
		g.r.attach()
		if err := g.e.r.PayReleaseDebt(context.Background(), g.r.id); err != nil {
			t.Fatal(err)
		}
		wantCmds(t, "replica", g.r.cmds(0), detachCmds)
		if g.e.audits("release_debt_closed") != 0 {
			t.Fatal("the debt was closed unsent")
		}
	})
}

// An unreachable candidate of a sent promote that is not proven over may be
// a writable master: the detach says so and records it.
func TestDetachUnreadableSentCandidate(t *testing.T) {
	ctx := context.Background()
	g := newPromoteRig(t)
	e := g.e
	if e.r.PromoteCandidateUnproven(g.c.id) {
		t.Fatal("unproven before any promote")
	}
	g.sentUnanswered(t, false)
	if !e.r.PromoteCandidateUnproven(g.c.id) || e.r.PromoteCandidateUnproven(g.d.id) {
		t.Fatalf("unproven: c %v, d %v", e.r.PromoteCandidateUnproven(g.c.id), e.r.PromoteCandidateUnproven(g.d.id))
	}
	e.oldAccount(g.topo, g.c.id)
	g.m.reply("mysql.dropReplicaAccount", proto.DropReplicaAccountResult{})
	g.offline(g.c)
	res, err := e.r.DetachReplica(ctx, g.c.id)
	if err != nil {
		t.Fatalf("DetachReplica: %v", err)
	}
	wantText(t, res.Notice, []string{"mungkin sudah menjadi master yang bisa ditulisi", "SHOW GLOBAL VARIABLES LIKE '%read_only';",
		"jangan buka kunci master lama db-master", "atau host-nya mati.", "Akun replikasinya di master db-master"},
		[]string{"tetap baca-saja", "sama sekali", "%!"})
	srv := e.server(g.c.id)
	if srv.ReleaseDebt == "" || srv.ReleaseDebtMaster != g.m.id {
		t.Fatalf("debt = %q, master %d", srv.ReleaseDebt, srv.ReleaseDebtMaster)
	}

	// Another replica of the same topology is an ordinary one.
	g.offline(g.d)
	res, err = e.r.DetachReplica(ctx, g.d.id)
	if err != nil {
		t.Fatalf("DetachReplica of d: %v", err)
	}
	wantText(t, res.Notice, nil, []string{"mungkin sudah menjadi master"})
	if res.Notice == "" {
		t.Fatal("d: no notice")
	}
	if m := e.server(g.d.id).ReleaseDebtMaster; m != 0 {
		t.Fatalf("d: master %d", m)
	}
}

// A candidate of a promote that was never sent is an ordinary replica.
func TestDetachUnsentCandidateIsOrdinary(t *testing.T) {
	g := newPromoteRig(t)
	g.failedAtCatchUp(t)
	if g.e.r.PromoteCandidateUnproven(g.c.id) {
		t.Fatal("unproven for an unsent promote")
	}
}

const recordRefusal = "server ini masih menyimpan catatan promote; jalankan sudo dbpanel agent set-role quarantined"

// A refused payment keeps its cause on the debt; only a payment the server
// answered does.
func TestReleaseDebtKeepsLastError(t *testing.T) {
	ctx := context.Background()
	g := newDetachRig(t)
	g.owe(t)
	g.view(pinnedReport())
	g.r.fail("mysql.resetReplica", recordRefusal)
	if err := g.e.r.PayReleaseDebt(ctx, g.r.id); err == nil {
		t.Fatal("paid although refused")
	}
	if got := g.e.server(g.r.id).ReleaseDebtError; !strings.Contains(got, "set-role quarantined") {
		t.Fatalf("error = %q", got)
	}
	g.r.reply("mysql.resetReplica", nil)
	if err := g.e.r.PayReleaseDebt(ctx, g.r.id); err != nil {
		t.Fatal(err)
	}
	if got := g.e.server(g.r.id).ReleaseDebtError; got != "" {
		t.Fatalf("error after payment = %q", got)
	}

	g = newDetachRig(t)
	g.owe(t)
	g.r.detach()
	if err := g.e.r.PayReleaseDebt(ctx, g.r.id); err == nil {
		t.Fatal("paid offline")
	}
	if got := g.e.server(g.r.id).ReleaseDebtError; got != "" {
		t.Fatalf("error of an unsent payment = %q", got)
	}
}

// A failed payment is tried again on a later report once the interval has
// passed, without a reconnect or a MySQL restart.
func TestOnHealthRetriesAfterInterval(t *testing.T) {
	g := newDetachRig(t)
	clock := useClock(g.e.r)
	view := func() {
		s := pinnedReport()
		g.e.health.set(g.r.id, monitor.View{ReceivedAt: clock.now(), Snap: &s})
	}
	g.owe(t)
	view()
	g.r.fail("mysql.releaseRole", "tidak bisa")
	g.e.r.OnHealth(g.r.id, pinnedReport())
	g.e.waitFor("the first try", func() bool { return g.r.count("mysql.releaseRole") == 1 })
	time.Sleep(100 * time.Millisecond)
	g.r.reply("mysql.releaseRole", nil)
	clock.advance(time.Minute)
	view()
	g.e.r.OnHealth(g.r.id, pinnedReport())
	time.Sleep(100 * time.Millisecond)
	if n := g.r.count("mysql.releaseRole"); n != 1 {
		t.Fatalf("retried after a minute: %d sends", n)
	}
	clock.advance(5 * time.Minute)
	view()
	g.e.r.OnHealth(g.r.id, pinnedReport())
	g.e.waitFor("the retry", func() bool { return g.debt(t) == "" })
}

// P562 says nothing was changed only when nothing was.
func TestReleaseDebtStepNamesWhatChanged(t *testing.T) {
	const unchanged, stopped = "Belum ada yang diubah.", "Replikasinya sudah dihentikan, tetapi pelepasannya belum selesai."
	for _, tc := range []struct {
		failing, has, lacks string
	}{
		{"mysql.stopReplica", unchanged, stopped},
		{"mysql.resetReplica", stopped, unchanged},
		{"mysql.releaseRole", stopped, unchanged},
	} {
		t.Run(tc.failing, func(t *testing.T) {
			g := newDetachRig(t)
			g.owe(t)
			if err := g.e.st.SetInventory(store.Inventory{ServerID: g.r.id, Connected: true, Version: "8.4.3", Series: "8.4"}); err != nil {
				t.Fatal(err)
			}
			report := pinnedReport()
			report.OpenNeedsRoot = str("")
			g.view(report)
			g.r.fail(tc.failing, "tidak bisa")
			id, err := g.e.r.StartPrepareMaster(context.Background(), g.r.id)
			if err != nil {
				t.Fatal(err)
			}
			g.e.waitJob(id, store.JobFailed)
			wantText(t, g.e.jobLog(id), []string{tc.has}, []string{tc.lacks})
		})
	}
}

// promoteRecordRefusal is the agent's own refusal of cmd on a server pinned
// replica that holds an unfinished promote's record (P182).
func promoteRecordRefusal(t *testing.T, cmd string) string {
	t.Helper()
	pins, err := mysql.LoadPins(t.TempDir())
	if err == nil {
		err = pins.SetRole("replica")
	}
	if err == nil {
		err = pins.SetSource("10.0.0.1", 3306)
	}
	if err == nil {
		err = pins.WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: "10.0.0.1:3306", At: time.Now(), Opened: true})
	}
	if err != nil {
		t.Fatal(err)
	}
	refusal := pins.Allow(cmd, nil)
	if refusal == nil || !strings.Contains(refusal.Error(), "catatan promote") {
		t.Fatalf("refusal = %v", refusal)
	}
	return refusal.Error()
}

// The candidate comes back and its agent refuses the payment over the promote
// record: the cause is kept, and root's set-role quarantined there is what
// lets Buat replika load it again.
func TestUnprovenCandidateBackRefusedByItsRecord(t *testing.T) {
	ctx := context.Background()
	g := newPromoteRig(t)
	e := g.e
	g.sentUnanswered(t, false)
	g.offline(g.c)
	if _, err := e.r.DetachReplica(ctx, g.c.id); err != nil {
		t.Fatalf("DetachReplica: %v", err)
	}
	debt := e.server(g.c.id).ReleaseDebt
	host, _, _ := strings.Cut(debt, ":")
	report := func(pin string) {
		e.health.set(g.c.id, monitor.View{ReceivedAt: time.Now(), Snap: &proto.HealthSnapshot{MySQLOK: true, RolePin: pin,
			SourcePin: debt, Replica: &proto.ReplicaStatus{SourceHost: host, SourcePort: 3306}}})
	}
	g.c.attach()
	report(store.RoleReplica)
	g.c.reply("mysql.stopReplica", nil)
	g.c.fail("mysql.resetReplica", promoteRecordRefusal(t, "mysql.resetReplica"))
	if err := e.r.PayReleaseDebt(ctx, g.c.id); err == nil {
		t.Fatal("paid although refused")
	}
	srv := e.server(g.c.id)
	if srv.ReleaseDebtMaster != g.m.id || !strings.Contains(srv.ReleaseDebtError, "catatan promote") {
		t.Fatalf("server = %+v", srv)
	}
	load := func() error {
		e.r.startMu.Lock()
		defer e.r.startMu.Unlock()
		return e.r.refuseCandidateLoad(g.c.id, "Buat replika")
	}
	if load() == nil {
		t.Fatal("Buat replika allowed before set-role quarantined")
	}
	report(store.RoleQuarantined)
	if err := load(); err != nil {
		t.Fatalf("Buat replika after set-role quarantined: %v", err)
	}
}

// The candidate comes back pinned master: the debt closes unsent and what the
// server page says of it stays.
func TestUnprovenCandidateBackAsMaster(t *testing.T) {
	for _, flagged := range []bool{true, false} {
		g := newDetachRig(t)
		var master int64
		if flagged {
			master = g.m.id
			if err := g.e.st.DetachUnprovenCandidateRow(g.r.id, debtSource, master, time.Now()); err != nil {
				t.Fatal(err)
			}
		} else {
			g.owe(t)
		}
		g.view(proto.HealthSnapshot{MySQLOK: true, RolePin: store.RoleMaster})
		if err := g.e.r.PayReleaseDebt(context.Background(), g.r.id); err != nil {
			t.Fatal(err)
		}
		srv := g.e.server(g.r.id)
		if srv.ReleaseDebt != "" || srv.ReleaseDebtMaster != master || len(g.r.cmds(0)) != 0 {
			t.Fatalf("flagged %v: %+v, sent %v", flagged, srv, g.r.cmds(0))
		}
	}
}
