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

const debtSource = "10.0.0.1:3306" // readyMaster's source address

var detachCmds = []string{"mysql.stopReplica", "mysql.resetReplica", "mysql.releaseRole"}

type detachRig struct {
	e    *env
	m, r *fakeAgent
	topo store.Topology
	acc  store.ReplicaAccount
}

// newDetachRig is a ready full replica of a ready master, holding an active
// account on it.
func newDetachRig(t *testing.T, dbs ...string) *detachRig {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	r := e.followingReplica(topo, dbs...)
	for _, cmd := range detachCmds {
		r.reply(cmd, nil)
	}
	r.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", TLSAvailable: true, ReadOnly: true, SuperReadOnly: true})
	m.reply("mysql.dropReplicaAccount", proto.DropReplicaAccountResult{})
	return &detachRig{e: e, m: m, r: r, topo: topo, acc: e.oldAccount(topo, r.id)}
}

func (g *detachRig) account(t *testing.T) store.ReplicaAccount {
	t.Helper()
	rows := g.e.accounts(g.topo.ID, g.r.id)
	if len(rows) != 1 {
		t.Fatalf("accounts = %+v", rows)
	}
	return rows[0]
}

func (g *detachRig) debt(t *testing.T) string {
	t.Helper()
	srv, err := g.e.st.GetServer(g.r.id)
	if err != nil {
		t.Fatal(err)
	}
	return srv.ReleaseDebt
}

func (g *detachRig) detach(t *testing.T) DetachResult {
	t.Helper()
	res, err := g.e.r.DetachReplica(context.Background(), g.r.id)
	if err != nil {
		t.Fatalf("DetachReplica: %v", err)
	}
	if _, err := g.e.st.GetReplicaByServer(g.r.id); err == nil {
		t.Fatal("the replica row stands after the detach")
	}
	return res
}

// view sets the replica's health report.
func (g *detachRig) view(s proto.HealthSnapshot) {
	g.e.health.set(g.r.id, monitor.View{ReceivedAt: time.Now(), Snap: &s})
}

func pinnedReport() proto.HealthSnapshot {
	return proto.HealthSnapshot{MySQLOK: true, RolePin: store.RoleReplica, SourcePin: debtSource,
		Replica: &proto.ReplicaStatus{SourceHost: "10.0.0.1", SourcePort: 3306}}
}

// owe records the release debt of an unreachable detach.
func (g *detachRig) owe(t *testing.T) {
	t.Helper()
	if err := g.e.st.DetachReplicaRow(g.r.id, debtSource, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func (e *env) audits(action string) (n int) {
	e.t.Helper()
	entries, err := e.st.ListAudit(0, time.Time{}, 200)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, a := range entries {
		if a.Action == action {
			n++
		}
	}
	return n
}

func TestDetachReachable(t *testing.T) {
	g := newDetachRig(t)
	res := g.detach(t)
	if res != (DetachResult{}) {
		t.Fatalf("result = %+v", res)
	}
	wantCmds(t, "replica", g.r.cmds(0), detachCmds)
	if n := g.m.count("mysql.dropReplicaAccount"); n != 1 {
		t.Fatalf("dropReplicaAccount sent %d times", n)
	}
	if a := g.account(t); a.State != store.AccountDrop || a.DroppedOn != g.m.id {
		t.Fatalf("account = %+v", a)
	}
	if d := g.debt(t); d != "" {
		t.Fatalf("debt = %q", d)
	}
	for _, failing := range detachCmds {
		t.Run(failing+" fails", func(t *testing.T) {
			g := newDetachRig(t)
			g.r.fail(failing, "tidak bisa")
			if _, err := g.e.r.DetachReplica(context.Background(), g.r.id); err == nil || !strings.Contains(err.Error(), "tidak bisa") {
				t.Fatalf("DetachReplica = %v", err)
			}
			g.e.replica(g.r.id)
			if a := g.account(t); a.State != store.AccountActive || g.m.count("mysql.dropReplicaAccount") != 0 || g.debt(t) != "" {
				t.Fatalf("account %+v, debt %q after a refused detach", a, g.debt(t))
			}
		})
	}
}

// A quarantined server keeps its quarantine: the release it refuses does not
// cancel the detach.
func TestDetachQuarantinedKeepsRole(t *testing.T) {
	g := newDetachRig(t)
	g.view(proto.HealthSnapshot{MySQLOK: true, RolePin: store.RoleQuarantined})
	g.r.fail("mysql.releaseRole", "server ini dikarantina (quarantined); perintah mysql.releaseRole ditolak")
	if res := g.detach(t); res.Notice != "" {
		t.Fatalf("result = %+v", res)
	}
	wantCmds(t, "replica", g.r.cmds(0), detachCmds)
}

func TestDetachReplicaDead(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*detachRig)
	}{
		{"agent offline", func(g *detachRig) { g.r.detach() }},
		{"MySQL down", func(g *detachRig) {
			g.view(proto.HealthSnapshot{})
			g.r.fail("mysql.status", "MySQL tidak menjawab")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newDetachRig(t)
			tc.setup(g)
			res := g.detach(t)
			name := g.e.r.nameOf(g.r.id)
			if want := fmt.Sprintf(textDetachDeadDropped, name); res.Notice != want || !res.Unreachable {
				t.Fatalf("result = %+v, want %q", res, want)
			}
			if w := g.e.r.TakeControlWarning(g.r.id); w != res.Notice {
				t.Fatalf("warning = %q", w)
			}
			if d := g.debt(t); d != debtSource {
				t.Fatalf("debt = %q", d)
			}
			for _, cmd := range detachCmds {
				if n := g.r.count(cmd); n != 0 {
					t.Fatalf("%s sent to an unreachable replica", cmd)
				}
			}
			if a := g.account(t); a.State != store.AccountDrop || a.DroppedOn != g.m.id {
				t.Fatalf("account = %+v", a)
			}
			if n := g.e.audits("release_debt_recorded"); n != 1 {
				t.Fatalf("release_debt_recorded audited %d times", n)
			}
		})
	}
	// A MySQL that is up and refuses the login is not dead: the detach is
	// refused with the agent's words, its exit is Hubungkan MySQL.
	for _, tc := range []struct {
		name string
		view proto.HealthSnapshot
	}{
		{"MySQL refuses the agent", proto.HealthSnapshot{MySQLRefused: true}},
		{"login error on the fresh read", proto.HealthSnapshot{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newDetachRig(t)
			g.view(tc.view)
			const msg = "login MySQL gagal: Error 1045 (28000): Access denied"
			for _, cmd := range append([]string{"mysql.status"}, detachCmds...) {
				g.r.fail(cmd, msg)
			}
			if _, err := g.e.r.DetachReplica(context.Background(), g.r.id); err == nil || !strings.Contains(err.Error(), "Access denied") {
				t.Fatalf("DetachReplica = %v", err)
			}
			g.e.replica(g.r.id)
			if a := g.account(t); a.State != store.AccountActive || g.debt(t) != "" {
				t.Fatalf("account %+v, debt %q", a, g.debt(t))
			}
		})
	}
}

func TestDetachMasterDead(t *testing.T) {
	g := newDetachRig(t)
	g.m.detach()
	res := g.detach(t)
	if want := fmt.Sprintf(textDetachAccountKept, g.e.r.nameOf(g.r.id), "db-master"); res.Notice != want || res.Unreachable {
		t.Fatalf("result = %+v, want %q", res, want)
	}
	if a := g.account(t); a.State != store.AccountDrop || a.DroppedOn != 0 {
		t.Fatalf("account = %+v", a)
	}
	g.m.attach()
	g.e.r.payAccountDebts(context.Background(), g.topo.ID)
	if a := g.account(t); a.DroppedOn != g.m.id || g.m.count("mysql.dropReplicaAccount") != 1 {
		t.Fatalf("account = %+v, drops = %d", a, g.m.count("mysql.dropReplicaAccount"))
	}
}

func TestDetachBothDead(t *testing.T) {
	dead := func(t *testing.T) *detachRig {
		g := newDetachRig(t)
		g.m.detach()
		g.r.detach()
		res := g.detach(t)
		if want := fmt.Sprintf(textDetachDeadKept, g.e.r.nameOf(g.r.id), "db-master"); res.Notice != want {
			t.Fatalf("notice = %q, want %q", res.Notice, want)
		}
		return g
	}
	t.Run("master connects again", func(t *testing.T) {
		g := dead(t)
		g.m.attach()
		g.e.r.payAccountDebts(context.Background(), g.topo.ID)
		if a := g.account(t); a.DroppedOn != g.m.id {
			t.Fatalf("account = %+v", a)
		}
		g.r.attach()
		g.view(pinnedReport())
		if err := g.e.r.PayReleaseDebt(context.Background(), g.r.id); err != nil {
			t.Fatal(err)
		}
		wantCmds(t, "replica", g.r.cmds(0), detachCmds)
		if d := g.debt(t); d != "" {
			t.Fatalf("debt = %q", d)
		}
	})
	t.Run("another replica is promoted first", func(t *testing.T) {
		g := dead(t)
		n := g.e.agent("db-baru", "10.0.0.3")
		n.reply("mysql.dropReplicaAccount", proto.DropReplicaAccountResult{})
		n.reply("mysql.ensureCheckAccount", proto.EnsureCheckAccountResult{Created: true, LoginOK: true})
		g.e.exec(fmt.Sprintf("UPDATE topologies SET master_server_id = %d WHERE id = %d", n.id, g.topo.ID))
		g.e.r.payAccountDebts(context.Background(), g.topo.ID)
		if a := g.account(t); a.DroppedOn != n.id || n.count("mysql.dropReplicaAccount") != 1 {
			t.Fatalf("account = %+v", a)
		}
	})
}

func TestDetachDeadWithoutAccount(t *testing.T) {
	g := newDetachRig(t)
	g.e.exec("DELETE FROM replica_accounts")
	g.r.detach()
	res := g.detach(t)
	if want := fmt.Sprintf(textDetachDeadNoAccount, g.e.r.nameOf(g.r.id), "db-master"); res.Notice != want {
		t.Fatalf("notice = %q, want %q", res.Notice, want)
	}
}

func TestReleaseDebtPaid(t *testing.T) {
	following, idle := pinnedReport(), pinnedReport()
	idle.Replica = nil
	for _, tc := range []struct {
		name string
		view proto.HealthSnapshot
		want []string
	}{
		{"following the source", following, detachCmds},
		{"following nobody", idle, []string{"mysql.releaseRole"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newDetachRig(t)
			g.owe(t)
			g.view(tc.view)
			last := tc.want[len(tc.want)-1]
			g.r.fail(last, "tidak bisa")
			if err := g.e.r.PayReleaseDebt(context.Background(), g.r.id); err == nil {
				t.Fatal("paid although the last command failed")
			}
			if d := g.debt(t); d != debtSource {
				t.Fatalf("debt = %q after a failed payment", d)
			}
			g.r.reply(last, nil)
			from := g.r.mark()
			if err := g.e.r.PayReleaseDebt(context.Background(), g.r.id); err != nil {
				t.Fatal(err)
			}
			wantCmds(t, "replica", g.r.cmds(from), tc.want)
			if d := g.debt(t); d != "" || g.e.audits("release_debt_paid") != 1 {
				t.Fatalf("debt = %q", d)
			}
		})
	}
}

func TestReleaseDebtNeverTouchesAnotherRole(t *testing.T) {
	with := func(f func(*proto.HealthSnapshot)) proto.HealthSnapshot {
		s := pinnedReport()
		f(&s)
		return s
	}
	for _, tc := range []struct {
		name   string
		view   *proto.HealthSnapshot
		closed bool
	}{
		{"pin master", ptr(with(func(s *proto.HealthSnapshot) { s.RolePin = store.RoleMaster })), true},
		{"pin unassigned", ptr(with(func(s *proto.HealthSnapshot) { s.RolePin = store.RoleUnassigned })), true},
		{"pin quarantined", ptr(with(func(s *proto.HealthSnapshot) { s.RolePin = store.RoleQuarantined })), true},
		{"another source pinned", ptr(with(func(s *proto.HealthSnapshot) { s.SourcePin = "10.0.0.9:3306" })), true},
		{"following another source", ptr(with(func(s *proto.HealthSnapshot) { s.Replica.SourceHost = "10.0.0.9" })), true},
		{"pin unreadable", ptr(with(func(s *proto.HealthSnapshot) { s.PinError = "rusak" })), false},
		{"no role reported", ptr(with(func(s *proto.HealthSnapshot) { s.RolePin = "" })), false},
		{"MySQL down", ptr(with(func(s *proto.HealthSnapshot) { s.MySQLOK, s.Replica = false, nil })), false},
		{"no report yet", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newDetachRig(t)
			g.owe(t)
			if tc.view != nil {
				g.view(*tc.view)
			}
			err := g.e.r.PayReleaseDebt(context.Background(), g.r.id)
			if (err == nil) != tc.closed {
				t.Fatalf("PayReleaseDebt = %v", err)
			}
			if cmds := g.r.cmds(0); len(cmds) != 0 {
				t.Fatalf("sent %v", cmds)
			}
			if d := g.debt(t); (d == "") != tc.closed {
				t.Fatalf("debt = %q", d)
			}
			if n := g.e.audits("release_debt_closed"); (n == 1) != tc.closed {
				t.Fatalf("release_debt_closed audited %d times", n)
			}
		})
	}
}

// detachErr is DetachReplica's error alone.
func detachErr(r *Runner, ctx context.Context, serverID int64) error {
	_, err := r.DetachReplica(ctx, serverID)
	return err
}

func ptr[T any](v T) *T { return &v }

func TestOnHealthPaysReleaseDebt(t *testing.T) {
	g := newDetachRig(t)
	g.owe(t)
	g.view(pinnedReport())
	g.r.fail("mysql.releaseRole", "tidak bisa")
	g.e.r.OnHealth(g.r.id, proto.HealthSnapshot{}) // MySQL down: nothing
	if n := len(g.r.cmds(0)); n != 0 {
		t.Fatalf("sent %d commands with MySQL down", n)
	}
	g.e.r.OnHealth(g.r.id, pinnedReport())
	g.e.waitFor("the first try", func() bool { return g.r.count("mysql.releaseRole") == 1 })
	// A healthy report within releaseDebtRetry leaves a failed payment alone.
	g.e.r.OnHealth(g.r.id, pinnedReport())
	time.Sleep(100 * time.Millisecond)
	if n := g.r.count("mysql.releaseRole"); n != 1 {
		t.Fatalf("releaseRole sent %d times", n)
	}
	g.r.reply("mysql.releaseRole", nil)
	g.e.r.PayDebts(context.Background())
	if d := g.debt(t); d != "" {
		t.Fatalf("debt = %q after the daily pass", d)
	}
}

func TestReconnectPaysReleaseDebt(t *testing.T) {
	g := newDetachRig(t)
	g.owe(t)
	g.view(pinnedReport())
	g.e.r.OnOnline(g.r.id)
	g.e.waitFor("the debt paid on connect", func() bool { return g.debt(t) == "" })
}

func TestJobsPayReleaseDebtFirst(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start func(*detachRig) (string, error)
	}{
		{"Buat replika", func(g *detachRig) (string, error) {
			return g.e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
				MasterServerID: g.m.id, TargetServerID: g.r.id, ConfirmWipe: true})
		}},
		{"Siapkan master", func(g *detachRig) (string, error) {
			return g.e.r.StartPrepareMaster(context.Background(), g.r.id)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newDetachRig(t)
			g.owe(t)
			if err := g.e.st.SetInventory(store.Inventory{ServerID: g.r.id, Connected: true, Version: "8.4.3", Series: "8.4"}); err != nil {
				t.Fatal(err)
			}
			report := pinnedReport()
			report.OpenNeedsRoot = str("") // the gate's "Bekas replika" row stays green
			g.view(report)
			g.r.fail("mysql.releaseRole", "tidak bisa")
			id, err := tc.start(g)
			if err != nil {
				t.Fatal(err)
			}
			g.e.waitJob(id, store.JobFailed)
			if log := g.e.jobLog(id); !strings.Contains(log, "belum selesai dilepas dari peran replikanya") {
				t.Fatalf("job log:\n%s", log)
			}
			wantCmds(t, "replica", g.r.cmds(0), detachCmds)

			g.r.reply("mysql.releaseRole", nil)
			from := g.r.mark()
			if err := g.e.r.Retry(id, JobAck{Confirmed: true, BackupAck: true}); err != nil {
				t.Fatal(err)
			}
			g.e.waitFor("the debt paid and the job going on", func() bool { return len(g.r.cmds(from)) > len(detachCmds) })
			wantCmds(t, "replica", g.r.cmds(from)[:len(detachCmds)], detachCmds)
			if d := g.debt(t); d != "" {
				t.Fatalf("debt = %q", d)
			}
		})
	}
}

func TestBackgroundPayerSkipsBusyServer(t *testing.T) {
	g := newDetachRig(t)
	if err := g.e.st.DetachReplicaRow(g.r.id, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	g.r.blockingJob("mysql.dumpFrom")
	id, err := g.e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
		MasterServerID: g.m.id, TargetServerID: g.r.id, ConfirmWipe: true})
	if err != nil {
		t.Fatal(err)
	}
	g.e.waitFor("the copy running", func() bool { return g.r.count("mysql.dumpFrom")+g.r.count("mysql.cloneFrom") > 0 })
	if err := g.e.st.SetReleaseDebt(g.r.id, debtSource); err != nil {
		t.Fatal(err)
	}
	g.view(pinnedReport())
	from := g.r.mark()
	if err := g.e.r.PayReleaseDebt(context.Background(), g.r.id); err != nil {
		t.Fatal(err)
	}
	if cmds := g.r.cmds(from); len(cmds) != 0 || g.debt(t) == "" {
		t.Fatalf("sent %v while a job of the server is unfinished", cmds)
	}
	if err := g.e.r.Cancel(id); err != nil {
		t.Fatal(err)
	}
	g.e.waitJob(id, store.JobCanceled)
	if err := g.e.r.PayReleaseDebt(context.Background(), g.r.id); err != nil {
		t.Fatal(err)
	}
	if d := g.debt(t); d != "" {
		t.Fatalf("debt = %q after the job ended", d)
	}
}

func TestDetachCheckLoginOnPartialReplica(t *testing.T) {
	t.Run("reachable", func(t *testing.T) {
		g := newDetachRig(t, "a")
		g.m.detach()
		g.detach(t)
		wantCmds(t, "replica", g.r.cmds(0), append([]string{"mysql.status", "mysql.ensureCheckAccount"}, detachCmds...))
	})
	t.Run("unreachable", func(t *testing.T) {
		g := newDetachRig(t, "a")
		g.r.detach()
		res := g.detach(t)
		if w := g.e.r.TakeControlWarning(g.r.id); w != res.Notice || strings.Contains(w, "dbpanel_cek") {
			t.Fatalf("warning = %q", w)
		}
		if n := g.r.count("mysql.ensureCheckAccount"); n != 0 {
			t.Fatalf("createReplUser sent %d times", n)
		}
	})
}

// A master deleted while its agent answers is first cleared of the accounts
// the panel has not dropped there.
func TestDeleteMasterDropsAccounts(t *testing.T) {
	g := newDetachRig(t)
	g.m.detach()
	g.detach(t)
	g.m.attach()
	g.m.reply("mysql.releaseRole", nil)
	if err := g.e.r.DeleteServer(context.Background(), g.m.id); err != nil {
		t.Fatal(err)
	}
	if n := g.m.count("mysql.dropReplicaAccount"); n != 1 {
		t.Fatalf("dropReplicaAccount sent %d times", n)
	}
}

func TestDeleteServerWithDebt(t *testing.T) {
	g := newDetachRig(t)
	g.r.detach()
	g.detach(t)
	if err := g.e.r.DeleteServer(context.Background(), g.r.id); err != nil {
		t.Fatal(err)
	}
	if _, err := g.e.st.GetTopology(g.topo.ID); err != nil {
		t.Fatalf("master topology: %v", err)
	}
}

// An active account of a server that is no replica (a Buat replika canceled
// after its connect step) is dropped, but only once the server shows no
// replication channel.
func TestOwnerlessActiveAccountDropped(t *testing.T) {
	orphan := func(t *testing.T) *detachRig {
		g := newDetachRig(t)
		if err := g.e.st.RemoveReplica(g.r.id); err != nil {
			t.Fatal(err)
		}
		return g
	}
	for _, tc := range []struct {
		name    string
		setup   func(*detachRig)
		dropped bool
	}{
		{"no channel", func(*detachRig) {}, true},
		{"still replicating", func(g *detachRig) {
			g.r.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Replica: &proto.ReplicaStatus{SourceHost: "10.0.0.1"}})
		}, false},
		{"agent away", func(g *detachRig) { g.r.detach() }, false},
		{"status unreadable", func(g *detachRig) { g.r.fail("mysql.status", "tidak bisa") }, false},
		{"server deleted", func(g *detachRig) {
			g.r.detach()
			if err := g.e.st.DeleteServer(g.r.id); err != nil {
				g.e.t.Fatal(err)
			}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := orphan(t)
			tc.setup(g)
			g.e.r.payAccountDebts(context.Background(), g.topo.ID)
			a := g.account(t)
			if dropped := a.State == store.AccountDrop && g.m.count("mysql.dropReplicaAccount") == 1; dropped != tc.dropped {
				t.Fatalf("account = %+v, want dropped %v", a, tc.dropped)
			}
		})
	}
}
