package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// acctEnv is a ready master and one replica of it, whose fake agents answer
// the account commands with success.
type acctEnv struct {
	*env
	m, rep *fakeAgent
	topo   store.Topology

	mu    sync.Mutex
	lines []string // the job log lines of logf
	slog  bytes.Buffer
}

type lockedWriter struct{ a *acctEnv }

func (w lockedWriter) Write(p []byte) (int, error) {
	w.a.mu.Lock()
	defer w.a.mu.Unlock()
	return w.a.slog.Write(p)
}

func newAcctEnv(t *testing.T) *acctEnv {
	t.Helper()
	a := &acctEnv{env: newEnv(t)}
	a.r.log = slog.New(slog.NewTextHandler(lockedWriter{a}, nil))
	a.m, a.topo = a.readyMaster("master")
	a.rep = a.agent("replika", "10.0.0.2")
	if _, err := a.st.AddReplica(a.topo.ID, a.rep.id, nil); err != nil {
		t.Fatal(err)
	}
	a.setUUID(a.m.id, masterUUID)
	a.seen(a.rep, "10.0.0.2", "10.0.0.2")
	scriptAccounts(a.m)
	return a
}

// scriptAccounts scripts a master's account commands with success.
func scriptAccounts(fa *fakeAgent) {
	fa.reply("mysql.ensureReplicaAccount", proto.EnsureReplicaAccountResult{Created: true})
	fa.reply("mysql.dropReplicaAccount", proto.DropReplicaAccountResult{})
}

func (a *acctEnv) setUUID(id int64, uuid string) {
	a.health.mu.Lock()
	defer a.health.mu.Unlock()
	a.health.views[id] = monitor.View{ServerID: id, LastServerUUID: uuid}
}

// seen scripts fa's login test: the master sees seen, the connection leaves
// from local, and the test account logs in.
func (a *acctEnv) seen(fa *fakeAgent, seen, local string) {
	a.login(fa, proto.TestSourceLoginResult{SeenHost: seen, LocalAddr: local, ServerUUID: masterUUID, TestOK: true})
}

func (a *acctEnv) login(fa *fakeAgent, res proto.TestSourceLoginResult) {
	fa.on("mysql.testSourceLogin", func(raw json.RawMessage) (any, error) {
		var p proto.TestSourceLoginParams
		json.Unmarshal(raw, &p)
		out := res
		if p.TestUser == "" {
			out.TestOK, out.TestErrno, out.TestError = false, 0, ""
		}
		return out, nil
	})
}

func (a *acctEnv) logf(level, format string, args ...any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.lines = append(a.lines, level+" "+fmt.Sprintf(format, args...))
}

func (a *acctEnv) logged() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.lines...)
}

func (a *acctEnv) view() (sourceView, error) {
	return a.r.findSourceView(context.Background(), a.r.directCallInto, a.topo, a.rep.id)
}

func (a *acctEnv) make(v sourceView) (store.ReplicaAccount, func(), error) {
	return a.r.makeReplicaAccount(context.Background(), a.r.directCallInto, a.topo, a.rep.id, v,
		reasonCreate, actor{JobID: "job1"}, a.logf)
}

var okView = sourceView{IP: "10.0.0.2", Local: "10.0.0.2", Seen: "10.0.0.2"}

// made is an account made and released, activated when active.
func (a *acctEnv) made(active bool) store.ReplicaAccount {
	a.t.Helper()
	acc, release, err := a.make(okView)
	if err != nil {
		a.t.Fatal(err)
	}
	if active {
		if err := a.st.ActivateReplicaAccount(acc.ID, time.Now()); err != nil {
			a.t.Fatal(err)
		}
	}
	release()
	return a.row(acc.ID)
}

func (a *acctEnv) rows() []store.ReplicaAccount {
	a.t.Helper()
	rows, err := a.st.ReplicaAccounts(a.topo.ID)
	if err != nil {
		a.t.Fatal(err)
	}
	return rows
}

func (a *acctEnv) row(id int64) store.ReplicaAccount {
	a.t.Helper()
	for _, r := range a.rows() {
		if r.ID == id {
			return r
		}
	}
	a.t.Fatalf("no account row %d", id)
	return store.ReplicaAccount{}
}

func (a *acctEnv) pay() { a.r.payAccountDebts(context.Background(), a.topo.ID) }

func (a *acctEnv) job(id, status string, serverID, accountID int64) store.Job {
	a.t.Helper()
	raw, _ := json.Marshal(jobState{AccountID: accountID})
	j := store.Job{ID: id, Kind: KindCreateReplica, ServerID: serverID, TopologyID: a.topo.ID,
		ParamsJSON: string(raw), CreatedAt: time.Now()}
	if err := a.st.CreateJob(j, []string{"x"}); err != nil {
		a.t.Fatal(err)
	}
	if status != store.JobQueued {
		if err := a.st.UpdateJob(id, status, 0, "", time.Now()); err != nil {
			a.t.Fatal(err)
		}
	}
	j, _, err := a.st.GetJob(id)
	if err != nil {
		a.t.Fatal(err)
	}
	return j
}

func (a *acctEnv) audits(action string) []store.AuditEntry {
	a.t.Helper()
	all, err := a.st.ListAudit(0, time.Time{}, 1000)
	if err != nil {
		a.t.Fatal(err)
	}
	var out []store.AuditEntry
	for _, e := range all {
		if e.Action == action {
			out = append(out, e)
		}
	}
	return out
}

func wantContains(t *testing.T, got string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(got, p) {
			t.Errorf("%q lacks %q", got, p)
		}
	}
}

func TestFindSourceViewAddress(t *testing.T) {
	for _, c := range []struct{ name, seen, local, want string }{
		{"seen address", "10.0.0.5", "192.168.1.5", "10.0.0.5"},
		{"seen name", "db2.lan", "10.0.0.5", "10.0.0.5"},
		{"seen name, local loopback", "db2.lan", "127.0.0.1", ""},
		{"both loopback", "127.0.0.1", "127.0.0.1", ""},
		{"seen loopback", "127.0.0.1", "10.0.0.5", "10.0.0.5"},
		{"mapped", "::ffff:10.0.0.5", "10.0.0.9", "10.0.0.5"},
		{"blanked", "***", "127.0.0.1", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := newAcctEnv(t)
			a.seen(a.rep, c.seen, c.local)
			// The agent's address never chooses the account's host.
			if err := a.st.SetAgentIP(a.rep.id, "10.7.7.7"); err != nil {
				t.Fatal(err)
			}
			v, err := a.view()
			if c.want == "" {
				if err == nil {
					t.Fatalf("view = %+v, want P536", v)
				}
				wantContains(t, err.Error(), "Alamat IP replika replika menurut master tidak bisa dipastikan",
					"master melihat: "+c.seen+"; replika menyambung dari: "+c.local)
				return
			}
			if err != nil || v != (sourceView{IP: c.want, Local: c.local, Seen: c.seen}) {
				t.Fatalf("view = %+v, %v; want %s", v, err, c.want)
			}
		})
	}
	t.Run("another server", func(t *testing.T) {
		a := newAcctEnv(t)
		a.login(a.rep, proto.TestSourceLoginResult{SeenHost: "10.0.0.2", LocalAddr: "10.0.0.2", ServerUUID: targetUUID})
		_, err := a.view()
		if err == nil {
			t.Fatal("accepted another server")
		}
		wantContains(t, err.Error(), "Server replika tidak bisa menghubungi MySQL master master di 10.0.0.1:3306.",
			"Sebab: server MySQL di alamat itu bukan master ini.")
		if ae, ok := errors.AsType[*accountError](err); !ok || ae.Short != "server MySQL di alamat itu bukan master ini" {
			t.Errorf("short = %+v", ae)
		}
	})
	t.Run("uuid not known yet is read from the master", func(t *testing.T) {
		a := newAcctEnv(t)
		a.setUUID(a.m.id, "")
		a.m.reply("mysql.status", masterStatus())
		if _, err := a.view(); err != nil {
			t.Fatal(err)
		}
		a.m.fail("mysql.status", "MySQL tidak menjawab")
		_, err := a.view()
		if err == nil {
			t.Fatal("accepted an unchecked server")
		}
		wantContains(t, err.Error(), "server_uuid master itu belum diketahui panel", "MySQL tidak menjawab")
	})
	t.Run("agent refusal", func(t *testing.T) {
		a := newAcctEnv(t)
		a.rep.fail("mysql.testSourceLogin", "10.0.0.1:3306: koneksi ditolak.")
		_, err := a.view()
		wantContains(t, fmt.Sprint(err), "Sebab: Pesan dari agent", "koneksi ditolak", "Periksa jaringan dan firewall")
	})
	t.Run("old agent", func(t *testing.T) {
		a := newAcctEnv(t)
		a.rep.oldAgent("mysql.testSourceLogin")
		_, err := a.view()
		if err == nil {
			t.Fatal("no error")
		}
		wantContains(t, err.Error(), "Agent di replika versi lama dan belum mengenal akun per replika.", "Klik Pasang ulang agent")
		if got := a.alerts.needsUpgrade(); len(got) != 1 || got[0] != a.rep.id {
			t.Errorf("AgentNeedsUpgrade = %v", got)
		}
	})
	t.Run("no CA", func(t *testing.T) {
		a := newAcctEnv(t)
		a.r.d.MySQLCA = nil
		_, err := a.view()
		if err == nil {
			t.Fatal("no error")
		}
		wantContains(t, err.Error(), "Sertifikat CA MySQL panel tidak bisa dibaca")
		if _, _, err := a.make(okView); err == nil || len(a.rows()) != 0 {
			t.Errorf("make without a CA: %v, rows %v", err, a.rows())
		}
		if n := a.rep.count("mysql.testSourceLogin") + a.m.count("mysql.ensureReplicaAccount"); n != 0 {
			t.Errorf("%d commands sent without a CA", n)
		}
	})
}

func TestSourceCredentialSaysVerify(t *testing.T) {
	a := newAcctEnv(t)
	check := func(testUser bool) {
		t.Helper()
		var p proto.TestSourceLoginParams
		a.rep.params("mysql.testSourceLogin", &p)
		want := proto.PeerCred{Host: "10.0.0.1", Port: 3306, User: "dbpanel_cek", Password: replPW, Verify: true}
		if p.Source != want || p.CAPEM != string(a.mysqlCA.CAPEM()) || p.CAPEM == "" || (p.TestUser != "") != testUser {
			t.Fatalf("params = %+v", p)
		}
	}
	if _, err := a.view(); err != nil {
		t.Fatal(err)
	}
	check(false)
	a.made(true)
	check(true)
}

func TestAccountRowBeforeCommand(t *testing.T) {
	a := newAcctEnv(t)
	if err := a.st.SetAgentIP(a.rep.id, "10.7.7.7"); err != nil {
		t.Fatal(err)
	}
	var sent proto.EnsureReplicaAccountParams
	a.m.on("mysql.ensureReplicaAccount", func(raw json.RawMessage) (any, error) {
		json.Unmarshal(raw, &sent)
		rows := a.rows()
		if len(rows) != 1 || rows[0].State != store.AccountCreating || rows[0].Name != sent.Name || rows[0].Host != sent.Host {
			t.Errorf("row when the command arrived = %+v, command %s@%s", rows, sent.Name, sent.Host)
		}
		return proto.EnsureReplicaAccountResult{Created: true}, nil
	})
	acc, release, err := a.make(okView)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if !regexp.MustCompile(fmt.Sprintf(`^dbpanel_r%d_[0-9a-f]{8}$`, a.rep.id)).MatchString(acc.Name) || sent.Host != "10.0.0.2" {
		t.Errorf("name %q host %q", acc.Name, sent.Host)
	}
	got := a.row(acc.ID)
	pw, err := a.r.accountPassword(got)
	if err != nil || pw != sent.Password || len(pw) != replPasswordLen {
		t.Errorf("stored password does not open to the one sent: %v", err)
	}
	if got.State != store.AccountCreating || got.EnsuredOn != a.m.id || got.AgentIP != "10.7.7.7" || got.ServerName != "replika" {
		t.Errorf("row = %+v", got)
	}
}

func TestAccountDiffersUsesNewNameOnce(t *testing.T) {
	differs := "akun 'dbpanel_r2_0000000a'@'10.0.0.2' " + proto.PhraseAccountDiffers + "; agent tidak mengubah akun yang sudah ada"
	a := newAcctEnv(t)
	var names []string
	a.m.on("mysql.ensureReplicaAccount", func(raw json.RawMessage) (any, error) {
		var p proto.EnsureReplicaAccountParams
		json.Unmarshal(raw, &p)
		names = append(names, p.Name)
		if len(names) == 1 {
			return nil, errors.New(differs)
		}
		return proto.EnsureReplicaAccountResult{Created: true}, nil
	})
	acc, release, err := a.make(okView)
	if err != nil {
		t.Fatal(err)
	}
	release()
	rows := a.rows()
	if len(names) != 2 || names[0] == names[1] || len(rows) != 2 || rows[0].State != store.AccountDrop ||
		rows[1].ID != acc.ID || rows[1].State != store.AccountCreating || acc.Name != names[1] {
		t.Fatalf("names %v rows %+v", names, rows)
	}
	if l := a.logged(); len(l) != 1 || !strings.Contains(l[0], names[0]) {
		t.Errorf("job log = %v", l)
	}

	a = newAcctEnv(t)
	a.m.fail("mysql.ensureReplicaAccount", differs)
	_, release, err = a.make(okView)
	release()
	if err == nil {
		t.Fatal("no error after two refusals")
	}
	wantContains(t, err.Error(), "Pesan dari agent", proto.PhraseAccountDiffers)
	rows = a.rows()
	if a.m.count("mysql.ensureReplicaAccount") != 2 || len(rows) != 2 || rows[0].State != store.AccountDrop || rows[1].State != store.AccountDrop {
		t.Errorf("rows %+v", rows)
	}
}

func TestAccountLoginTestFails(t *testing.T) {
	for _, errno := range []int{1045, 1130} {
		a := newAcctEnv(t)
		a.login(a.rep, proto.TestSourceLoginResult{SeenHost: "10.0.0.2", LocalAddr: "192.168.1.2", ServerUUID: masterUUID,
			TestErrno: errno, TestError: fmt.Sprintf("Error %d: ditolak", errno)})
		_, release, err := a.make(sourceView{IP: "10.0.0.2", Seen: "10.0.0.2", Local: "192.168.1.2"})
		release()
		if err == nil {
			t.Fatal("no error")
		}
		wantContains(t, err.Error(), "Replika replika belum bisa masuk ke master master dengan akun barunya. "+
			"Master melihat replika ini dari alamat 10.0.0.2, sedangkan replika menyambung dari alamat 192.168.1.2.")
		if rows := a.rows(); len(rows) != 1 || rows[0].State != store.AccountDrop || rows[0].DroppedOn != 0 {
			t.Errorf("rows %+v", rows)
		}
		wantContains(t, strings.Join(a.logged(), "\n"), fmt.Sprintf("Error %d: ditolak", errno))
		if len(a.audits("replica_account_create")) != 1 {
			t.Error("the account that was created has no audit row")
		}
	}
}

func TestAccountBlockedByBackup(t *testing.T) {
	a := newAcctEnv(t)
	a.m.fail("mysql.ensureReplicaAccount", proto.PhraseAccountBlocked+", biasanya karena cadangan sedang berjalan")
	_, release, err := a.make(okView)
	release()
	if err == nil {
		t.Fatal("no error")
	}
	wantContains(t, err.Error(), "Akun replikasi belum bisa dibuat di master master: MySQL menahan perubahan akun")
	if rows := a.rows(); len(rows) != 1 || rows[0].State != store.AccountDrop {
		t.Errorf("rows %+v", rows)
	}
}

// The master creates the account but its answer is lost: the account is
// treated as existing, and the next pass drops it.
func TestAccountLostEnsureAnswer(t *testing.T) {
	a := newAcctEnv(t)
	clock := useClock(a.r)
	a.m.mu.Lock()
	a.m.dropReply = map[string]bool{"mysql.ensureReplicaAccount": true}
	a.m.mu.Unlock()
	_, release, err := a.make(okView)
	release()
	if err == nil {
		t.Fatal("no error")
	}
	rows := a.rows()
	if a.m.count("mysql.ensureReplicaAccount") != 1 || len(rows) != 1 || rows[0].State != store.AccountDrop || rows[0].DroppedOn != 0 {
		t.Fatalf("rows %+v", rows)
	}
	a.pay()
	var p proto.DropReplicaAccountParams
	a.m.params("mysql.dropReplicaAccount", &p)
	clock.advance(agentRequestLimit + accountSettleMargin)
	clock.fire()
	if p.Name != rows[0].Name || a.row(rows[0].ID).DroppedOn != a.m.id {
		t.Errorf("drop %q, row %+v", p.Name, a.row(rows[0].ID))
	}
}

// A drop is never sent, so never recorded, while an ensure of the topology
// is on its way.
func TestAccountDropWaitsForEnsureInFlight(t *testing.T) {
	a := newAcctEnv(t)
	acc := a.made(true)
	if err := a.st.SetAccountEnsured(acc.ID, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	entered, hold := make(chan struct{}), make(chan struct{})
	a.m.on("mysql.ensureReplicaAccount", func(json.RawMessage) (any, error) {
		close(entered)
		<-hold
		return proto.EnsureReplicaAccountResult{}, nil
	})
	first := make(chan struct{})
	go func() { a.pay(); close(first) }()
	<-entered
	if err := a.st.MarkAccountDrop(acc.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	second := make(chan struct{})
	go func() { a.pay(); close(second) }()
	direct := make(chan struct{})
	go func() { a.r.dropReplicaAccount(context.Background(), a.topo, a.row(acc.ID)); close(direct) }()
	time.Sleep(100 * time.Millisecond)
	if a.m.count("mysql.dropReplicaAccount") != 0 || a.row(acc.ID).DroppedOn != 0 {
		t.Error("drop sent while the ensure was in flight")
	}
	close(hold)
	<-first
	<-second
	<-direct
	if a.m.count("mysql.dropReplicaAccount") == 0 || a.row(acc.ID).DroppedOn != a.m.id {
		t.Errorf("drop not paid afterwards: %+v", a.row(acc.ID))
	}
}

func TestDebtsReviveAfterSwapMaster(t *testing.T) {
	a := newAcctEnv(t)
	cand := a.agent("kandidat", "10.0.0.3")
	if _, err := a.st.AddReplica(a.topo.ID, cand.id, nil); err != nil {
		t.Fatal(err)
	}
	gone := a.made(true)
	if err := a.st.MarkAccountDrop(gone.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	kept := a.made(true)
	a.pay()
	if a.row(gone.ID).DroppedOn != a.m.id {
		t.Fatalf("not dropped on the old master: %+v", a.row(gone.ID))
	}
	if err := a.st.SwapMaster(a.topo.ID, a.m.id, cand.id, "10.0.0.3", 3306, "job:x", time.Now()); err != nil {
		t.Fatal(err)
	}
	scriptAccounts(cand)
	a.pay()
	var ens proto.EnsureReplicaAccountParams
	cand.params("mysql.ensureReplicaAccount", &ens)
	var drop proto.DropReplicaAccountParams
	cand.params("mysql.dropReplicaAccount", &drop)
	pw, _ := a.r.accountPassword(kept)
	if ens.Name != kept.Name || ens.Host != kept.Host || ens.Password != pw || drop.Name != gone.Name {
		t.Errorf("ensure %s@%s drop %s", ens.Name, ens.Host, drop.Name)
	}
	if k, g := a.row(kept.ID), a.row(gone.ID); k.EnsuredOn != cand.id || g.DroppedOn != cand.id {
		t.Errorf("rows %+v %+v", k, g)
	}
	mark := cand.mark()
	a.pay()
	if got := cand.cmds(mark); len(got) != 0 {
		t.Errorf("second pass sent %v", got)
	}
	// Panel start and reconnect: OnOnline of a master pays its debts.
	if err := a.st.SetAccountEnsured(kept.ID, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	a.r.OnOnline(cand.id)
	a.waitFor("the debt paid on connect", func() bool { return a.row(kept.ID).EnsuredOn == cand.id })
	// The daily pass.
	if err := a.st.SetAccountEnsured(kept.ID, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	a.r.PayDebts(context.Background())
	if a.row(kept.ID).EnsuredOn != cand.id {
		t.Error("PayDebts left the debt")
	}
}

func TestDropDebtStaysWhenSessionsRemain(t *testing.T) {
	a := newAcctEnv(t)
	acc := a.made(true)
	if err := a.st.MarkAccountDrop(acc.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	a.m.reply("mysql.dropReplicaAccount", proto.DropReplicaAccountResult{Killed: 1, Remaining: 1})
	a.pay()
	a.pay()
	got := a.row(acc.ID)
	if got.DroppedOn != 0 || got.LastError != "1 sambungan akun itu belum terputus" || a.m.count("mysql.dropReplicaAccount") != 2 {
		t.Fatalf("row %+v, %d drops", got, a.m.count("mysql.dropReplicaAccount"))
	}
	if d := a.audits("replica_account_drop_delayed"); len(d) != 1 || !strings.Contains(d[0].Outcome, "belum terputus") {
		t.Errorf("delayed audit = %+v", d)
	}
	a.m.reply("mysql.dropReplicaAccount", proto.DropReplicaAccountResult{Killed: 2})
	a.pay()
	if got := a.row(acc.ID); got.DroppedOn != a.m.id || got.LastError != "" {
		t.Errorf("row %+v", got)
	}
	p := a.audits("replica_account_drop_paid")
	if len(p) != 1 || !strings.Contains(p[0].DetailJSON, `"delay_reason":"1 sambungan akun itu belum terputus"`) ||
		!strings.Contains(p[0].DetailJSON, `"sessions_killed":2`) || len(a.audits("replica_account_drop")) != 0 {
		t.Errorf("paid audit = %+v", p)
	}
}

// Unreadable or unreachable is never "clean": a master offline or
// quarantined is not asked, and nothing is recorded.
func TestAccountDebtsSkipMaster(t *testing.T) {
	a := newAcctEnv(t)
	acc := a.made(true)
	if err := a.st.MarkAccountDrop(acc.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	a.m.detach()
	a.pay()
	a.m.attach()
	if err := a.st.SetServerRole(a.m.id, store.RoleQuarantined); err != nil {
		t.Fatal(err)
	}
	a.pay()
	if a.m.count("mysql.dropReplicaAccount") != 0 || a.row(acc.ID).DroppedOn != 0 {
		t.Errorf("row %+v", a.row(acc.ID))
	}
}

func TestPanelDiedWithCreatingRow(t *testing.T) {
	a := newAcctEnv(t)
	other := a.agent("lain", "10.0.0.4")
	add := func(serverID int64, name string) store.ReplicaAccount {
		acc, err := a.st.AddReplicaAccount(store.ReplicaAccount{TopologyID: a.topo.ID, ServerID: serverID,
			ServerName: name, Name: "dbpanel_r9_" + name, Host: "10.0.0.2", PasswordEnc: []byte("x")})
		if err != nil {
			t.Fatal(err)
		}
		return acc
	}
	cut := add(a.rep.id, "0000000a")
	busy := add(other.id, "0000000b")
	a.job("running", store.JobRunning, a.rep.id, cut.ID)
	a.job("waiting", store.JobWaiting, other.id, 0)
	a.r.Resume(context.Background())
	if got := a.row(cut.ID).State; got != store.AccountDrop {
		t.Fatalf("after Resume: %s", got)
	}
	a.pay()
	var p proto.DropReplicaAccountParams
	a.m.params("mysql.dropReplicaAccount", &p)
	if p.Name != cut.Name || a.row(cut.ID).DroppedOn != a.m.id || a.row(busy.ID).State != store.AccountCreating {
		t.Errorf("drop %s, rows %+v", p.Name, a.rows())
	}
	// A row no hook marked (the job ended some other way): the pass takes it.
	left := add(a.rep.id, "0000000c")
	a.pay()
	if got := a.row(left.ID); got.State != store.AccountDrop || got.DroppedOn != a.m.id {
		t.Errorf("orphan %+v", got)
	}
}

func TestOrphanPassSkipsAccountInProgress(t *testing.T) {
	a := newAcctEnv(t)
	entered, hold := make(chan struct{}), make(chan struct{})
	a.m.on("mysql.ensureReplicaAccount", func(json.RawMessage) (any, error) {
		close(entered)
		<-hold
		return proto.EnsureReplicaAccountResult{Created: true}, nil
	})
	entered2, hold2 := make(chan struct{}), make(chan struct{})
	a.rep.on("mysql.testSourceLogin", func(json.RawMessage) (any, error) {
		close(entered2)
		<-hold2
		return proto.TestSourceLoginResult{SeenHost: "10.0.0.2", LocalAddr: "10.0.0.2", ServerUUID: masterUUID, TestOK: true}, nil
	})
	type made struct {
		acc     store.ReplicaAccount
		release func()
		err     error
	}
	done := make(chan made, 1)
	go func() {
		acc, release, err := a.make(okView)
		done <- made{acc, release, err}
	}()
	<-entered
	paid := make(chan struct{})
	go func() { a.pay(); close(paid) }()
	close(hold)
	<-entered2
	<-paid
	a.pay()
	check := func() {
		t.Helper()
		if rows := a.rows(); len(rows) != 1 || rows[0].State != store.AccountCreating || a.m.count("mysql.dropReplicaAccount") != 0 {
			t.Fatalf("an account in progress was touched: %+v", rows)
		}
	}
	check()
	close(hold2)
	got := <-done
	if got.err != nil {
		t.Fatal(got.err)
	}
	a.pay()
	check()
	got.release()
	a.pay()
	if r := a.row(got.acc.ID); r.State != store.AccountDrop || a.m.count("mysql.dropReplicaAccount") != 1 {
		t.Errorf("after release: %+v", r)
	}
}

func TestFailedOrCanceledJobDropsItsAccount(t *testing.T) {
	for _, active := range []bool{false, true} {
		want := store.AccountDrop
		if active {
			want = store.AccountActive
		}
		a := newAcctEnv(t)
		scriptReplicaTarget(a.rep, "replika", "dump")
		acc := a.made(active)
		j := a.job("failing", store.JobRunning, a.rep.id, acc.ID)
		jr := &jobRun{r: a.r, lj: &liveJob{id: j.ID, ctx: context.Background()}, job: j,
			st: jobState{AccountID: acc.ID}, steps: []step{{title: "x"}}, connect: -1}
		jr.fail(errors.New("gagal"))
		if got := a.row(acc.ID).State; got != want {
			t.Errorf("active %v: after fail %s", active, got)
		}

		acc = a.made(active)
		a.job("waiting", store.JobWaiting, a.rep.id, acc.ID)
		if err := a.r.Cancel("waiting"); err != nil {
			t.Fatal(err)
		}
		a.waitJob("waiting", store.JobCanceled)
		if got := a.row(acc.ID).State; got != want {
			t.Errorf("active %v: after cancel %s", active, got)
		}
		if a.m.count("mysql.dropReplicaAccount") != 0 {
			t.Error("a hook sent a drop")
		}
	}
}

func TestAccountEnsure(t *testing.T) {
	a := newAcctEnv(t)
	acc := a.made(true)
	ensure := func() error {
		return a.r.ensureReplicaAccount(context.Background(), a.r.directCallInto, a.topo, acc, nil)
	}
	if err := ensure(); err != nil {
		t.Fatal(err)
	}
	var p proto.TestSourceLoginParams
	a.rep.params("mysql.testSourceLogin", &p)
	pw, _ := a.r.accountPassword(acc)
	if p.TestUser != acc.Name || p.TestPassword != pw {
		t.Errorf("login test as %q", p.TestUser)
	}
	for _, errno := range []int{1045, 1130} {
		a.login(a.rep, proto.TestSourceLoginResult{SeenHost: "10.0.0.9", LocalAddr: "10.0.0.2", ServerUUID: masterUUID, TestErrno: errno})
		wantContains(t, fmt.Sprint(ensure()), "belum bisa masuk ke master master", "dari alamat 10.0.0.9")
		if a.row(acc.ID).State != store.AccountActive {
			t.Error("ensure changed the row's state")
		}
	}
	a.m.oldAgent("mysql.ensureReplicaAccount")
	wantContains(t, fmt.Sprint(ensure()), "Agent di master versi lama")
	if err := a.st.MarkAccountDrop(acc.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	wantContains(t, fmt.Sprint(ensure()), "sudah ditandai untuk dihapus")
}

func TestAccountAudit(t *testing.T) {
	a := newAcctEnv(t)
	var password string
	a.m.on("mysql.ensureReplicaAccount", func(raw json.RawMessage) (any, error) {
		var p proto.EnsureReplicaAccountParams
		json.Unmarshal(raw, &p)
		password = p.Password
		return proto.EnsureReplicaAccountResult{Created: true}, nil
	})
	acc := a.made(true)
	secrets := []string{password, replPW}
	c := a.audits("replica_account_create")
	if len(c) != 1 || c[0].Username != store.AuditUserAgent || c[0].TargetID != a.rep.id || c[0].Outcome != "ok" {
		t.Fatalf("create audit = %+v", c)
	}
	wantContains(t, c[0].DetailJSON, `"replica":"replika"`, `"master":"master"`, `"account":"`+acc.Name+`"`,
		`"host":"10.0.0.2"`, `"reason":"buat"`, `"job_id":"job1"`, `"topology_id":`)

	// A user's name is the actor when there is one.
	_, release, err := a.r.makeReplicaAccount(context.Background(), a.r.directCallInto, a.topo, a.rep.id, okView,
		reasonRepair, actor{User: "ana"}, a.logf)
	if err != nil {
		t.Fatal(err)
	}
	release()
	found := false
	for _, e := range a.audits("replica_account_create") {
		found = found || e.Username == "ana" && strings.Contains(e.DetailJSON, `"reason":"perbaikan"`)
	}
	if !found {
		t.Error("no create row of the user")
	}

	// A hostile or careless agent says the passwords back.
	echo := func() string { return "gagal: " + strings.Join(secrets, " ") }
	a.login(a.rep, proto.TestSourceLoginResult{SeenHost: password, LocalAddr: "10.0.0.2", ServerUUID: masterUUID,
		TestErrno: 1045, TestError: echo()})
	err = a.r.ensureReplicaAccount(context.Background(), a.r.directCallInto, a.topo, acc, nil)
	a.logf("error", "%s", fmt.Sprint(err))
	// This call sends the topology's password only.
	a.rep.fail("mysql.testSourceLogin", "gagal: "+replPW)
	_, err = a.view()
	a.logf("error", "%s", fmt.Sprint(err))
	a.m.fail("mysql.ensureReplicaAccount", echo())
	err = a.r.ensureReplicaAccount(context.Background(), a.r.directCallInto, a.topo, acc, nil)
	a.logf("error", "%s", fmt.Sprint(err))
	if err := a.st.SetAccountEnsured(acc.ID, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	a.pay()
	wantContains(t, a.row(acc.ID).LastError, "Akun belum bisa dipasang di master:")
	a.logf("info", "%s", a.row(acc.ID).LastError)

	// Dropped, delayed, paid. An ensure's error is not a delayed drop.
	if err := a.st.MarkAccountDrop(acc.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	// A drop sends no password and the account's is forgotten by then:
	// only the topology's can be kept out of the answer.
	a.m.fail("mysql.dropReplicaAccount", "gagal: "+replPW)
	a.pay()
	a.logf("info", "%s", a.row(acc.ID).LastError)
	a.m.reply("mysql.dropReplicaAccount", proto.DropReplicaAccountResult{Killed: 3})
	a.pay()
	var actions []string
	all, _ := a.st.ListAudit(0, time.Time{}, 1000)
	for _, e := range all {
		actions = append(actions, e.Action)
		for _, s := range secrets {
			if strings.Contains(e.DetailJSON+e.Outcome, s) {
				t.Errorf("password in audit row %+v", e)
			}
		}
	}
	if len(a.audits("replica_account_drop_delayed")) != 1 || len(a.audits("replica_account_drop_paid")) != 1 {
		t.Errorf("actions = %v", actions)
	}
	a.mu.Lock()
	out := a.slog.String() + strings.Join(a.lines, "\n")
	a.mu.Unlock()
	for _, s := range secrets {
		if strings.Contains(out, s) {
			t.Errorf("password %q in the job log or slog", s)
		}
	}

	// A drop paid at once says how many sessions it ended.
	scriptAccounts(a.m)
	a.seen(a.rep, "10.0.0.2", "10.0.0.2")
	other := a.made(true)
	if err := a.st.MarkAccountDrop(other.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	a.m.reply("mysql.dropReplicaAccount", proto.DropReplicaAccountResult{Killed: 4})
	if paid, cause := a.r.dropReplicaAccount(context.Background(), a.topo, a.row(other.ID)); !paid || cause != nil {
		t.Fatal(paid, cause)
	}
	d := a.audits("replica_account_drop")
	if len(d) == 0 || !strings.Contains(d[0].DetailJSON, `"sessions_killed":4`) || !strings.Contains(d[0].DetailJSON, other.Name) {
		t.Errorf("drop audit = %+v", d)
	}
}

// listed scripts fa's account list.
func listed(fa *fakeAgent, accounts ...proto.ReplicaAccount) {
	fa.reply("mysql.replicaAccounts", proto.ReplicaAccountsResult{Accounts: accounts})
}

func (a *acctEnv) read() {
	a.t.Helper()
	if err := a.r.ReadMasterAccounts(context.Background(), a.m.id); err != nil {
		a.t.Fatal(err)
	}
}

func (a *acctEnv) notes() (owed, unknown []string) { return a.r.MasterAccountNotes(a.topo.ID) }

// p549 is P549 written out, for the accounts list and its sessions.
func p549(list, sessions string) string {
	return "Ada akun replikasi yang tidak dikenal panel di master ini: " + list + " (" + sessions + " sambungan aktif). " +
		"Bila panel baru dipulihkan dari cadangan, buka halaman replika itu dan tekan Perbaiki sambungan replikasi. Bila " +
		"server yang memakainya bukan replika di panel, daftarkan lagi lewat Buat replika di halaman master ini (server " +
		"yang belum ada di panel ditambahkan dulu lewat Tambah server): database di server itu dibuang sesudah Anda " +
		"menyetujuinya, lalu dari master disalin hanya database yang Anda pilih untuk replika itu, jadi disknya harus punya ruang kosong untuk salinan baru. Bila " +
		"tidak ada server yang memakainya, hapus sebagai root MySQL di master: DROP USER " + list + ";"
}

func p546(name, cause string) string {
	return "Akun replika yang sudah dilepas masih ada di master ini: " + name + ". Panel terus mencoba menghapusnya. " +
		"Sebab terakhir: " + cause + "."
}

func TestUnknownAccountReported(t *testing.T) {
	a := newAcctEnv(t)
	active := a.made(true)
	creating := a.made(false)
	listed(a.m,
		proto.ReplicaAccount{Name: "dbpanel_r9_0000abcd", Host: "10.0.0.9", Sessions: 1},
		proto.ReplicaAccount{Name: active.Name, Host: active.Host, Sessions: 1},
		proto.ReplicaAccount{Name: creating.Name, Host: creating.Host},
		proto.ReplicaAccount{Name: a.topo.ReplUser, Host: "%", Sessions: 1},
		proto.ReplicaAccount{Name: cloneUserPrefix + "0000abcd", Host: "10.0.0.2"})
	a.read()
	owed, unknown := a.notes()
	if want := []string{p549("'dbpanel_r9_0000abcd'@'10.0.0.9'", "1")}; !slices.Equal(unknown, want) || len(owed) != 0 {
		t.Fatalf("owed %q\nunknown %q", owed, unknown)
	}
	a.read()
	if n := a.m.count("mysql.dropReplicaAccount"); n != 0 {
		t.Errorf("%d drops", n)
	}
	au := a.audits("replica_account_unknown")
	if len(au) != 1 || au[0].TargetID != a.m.id || !strings.Contains(au[0].DetailJSON, "dbpanel_r9_0000abcd") {
		t.Errorf("audit = %+v", au)
	}

	// A hostile name or host stays inside its quotes in the command, and on
	// one line; rows of one name are one account.
	listed(a.m, proto.ReplicaAccount{Name: "x'; DROP USER root; -- ", Host: "a\\'b\n", Sessions: 2},
		proto.ReplicaAccount{Name: "x'; DROP USER root; -- ", Host: "10.0.0.8", Sessions: 2})
	a.read()
	if _, unknown = a.notes(); !slices.Equal(unknown, []string{p549(
		`'x''; DROP USER root; --'@'a\\''b', 'x''; DROP USER root; --'@'10.0.0.8'`, "2")}) {
		t.Errorf("unknown %q", unknown)
	}
}

func TestOwedAccountShown(t *testing.T) {
	a := newAcctEnv(t)
	acc := a.made(true)
	name := "'" + acc.Name + "'@'" + acc.Host + "'"
	if err := a.st.MarkAccountDrop(acc.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	want := func(cause string) {
		t.Helper()
		if owed, _ := a.notes(); !slices.Equal(owed, []string{p546(name, cause)}) {
			t.Errorf("owed %q, want cause %q", owed, cause)
		}
	}
	a.m.detach()
	want("agent master belum tersambung")
	// An ensure's error left on the row is not why the drop is owed.
	if err := a.st.SetAccountError(acc.ID, textEnsureFailed+"x"); err != nil {
		t.Fatal(err)
	}
	want("agent master belum tersambung")
	a.m.attach()
	want("belum ada sebab kegagalan yang tercatat")
	if err := a.st.SetAccountError(acc.ID, "1 sambungan akun itu belum terputus."); err != nil {
		t.Fatal(err)
	}
	want("1 sambungan akun itu belum terputus")

	if err := a.st.SetAccountDropped(acc.ID, a.m.id, time.Now()); err != nil {
		t.Fatal(err)
	}
	listed(a.m)
	a.read()
	if owed, unknown := a.notes(); len(owed)+len(unknown) != 0 {
		t.Fatalf("after the drop: %q %q", owed, unknown)
	}
	// Recorded dropped, yet the master lists it: it is owed again, not
	// unknown.
	listed(a.m, proto.ReplicaAccount{Name: acc.Name, Host: acc.Host})
	a.read()
	want("belum ada sebab kegagalan yang tercatat")
	if _, unknown := a.notes(); len(unknown) != 0 || a.row(acc.ID).DroppedOn != 0 {
		t.Errorf("unknown %q, row %+v", unknown, a.row(acc.ID))
	}
}

func TestAccountListUnreadable(t *testing.T) {
	a := newAcctEnv(t)
	listed(a.m, proto.ReplicaAccount{Name: "dbpanel_r9_0000abcd", Host: "10.0.0.9"})
	a.read()
	_, before := a.notes()
	if len(before) != 1 {
		t.Fatalf("unknown %q", before)
	}
	same := func(when string) {
		t.Helper()
		if owed, unknown := a.notes(); !slices.Equal(unknown, before) || len(owed) != 0 {
			t.Errorf("%s: owed %q unknown %q", when, owed, unknown)
		}
	}
	a.m.fail("mysql.replicaAccounts", "baca mysql.user gagal")
	if err := a.r.ReadMasterAccounts(context.Background(), a.m.id); err == nil {
		t.Error("unreadable list read as success")
	}
	same("error")
	a.m.detach()
	if err := a.r.ReadMasterAccounts(context.Background(), a.m.id); err == nil {
		t.Error("offline master read as success")
	}
	same("offline")
	a.m.attach()

	// An unfinished promote: the master being replaced is sent nothing.
	listed(a.m)
	j := store.Job{ID: "p1", Kind: KindPromotePlanned, ServerID: a.m.id, TopologyID: a.topo.ID, ParamsJSON: "{}",
		CreatedAt: time.Now()}
	if err := a.st.CreateJob(j, []string{"x"}); err != nil {
		t.Fatal(err)
	}
	n := a.m.count("mysql.replicaAccounts")
	a.read()
	if got := a.m.count("mysql.replicaAccounts"); got != n {
		t.Errorf("read sent during a promote (%d calls, was %d)", got, n)
	}
	same("promote")
}

func TestUnknownAfterRepairShowsNoSessions(t *testing.T) {
	g := newRepairRig(t)
	listed(g.m, proto.ReplicaAccount{Name: "dbpanel_r9_0000abcd", Host: "10.0.0.3"})
	g.finish(store.JobSucceeded)
	g.e.waitFor("the list read after the repair", func() bool {
		_, unknown := g.e.r.MasterAccountNotes(g.topo.ID)
		return len(unknown) == 1
	})
	_, unknown := g.e.r.MasterAccountNotes(g.topo.ID)
	if unknown[0] != p549("'dbpanel_r9_0000abcd'@'10.0.0.3'", "0") {
		t.Errorf("unknown %q", unknown)
	}
}

func TestAccountsReadWhen(t *testing.T) {
	reads := func(e *env, fa *fakeAgent, what string, f func()) {
		t.Helper()
		n := fa.count("mysql.replicaAccounts")
		f()
		e.waitFor("the account list read "+what, func() bool { return fa.count("mysql.replicaAccounts") > n })
	}

	a := newAcctEnv(t)
	listed(a.m)
	reads(a.env, a.m, "on connect", func() { a.r.OnOnline(a.m.id) })
	reads(a.env, a.m, "daily", func() { a.r.PayDebts(context.Background()) })
	acc := a.made(true)
	if err := a.st.MarkAccountDrop(acc.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	reads(a.env, a.m, "after a delayed drop's pass", func() { a.r.payDebtsPass(context.Background(), a.topo.ID) })
	for _, cmd := range []string{"mysql.stopReplica", "mysql.resetReplica", "mysql.releaseRole"} {
		a.rep.reply(cmd, nil)
	}
	reads(a.env, a.m, "after Lepas replika", func() {
		if _, err := a.r.DetachReplica(context.Background(), a.rep.id); err != nil {
			t.Fatal(err)
		}
	})
	// A page view reads nothing.
	n := a.m.count("mysql.replicaAccounts")
	a.notes()
	time.Sleep(50 * time.Millisecond)
	if got := a.m.count("mysql.replicaAccounts"); got != n {
		t.Errorf("notes asked the agent (%d calls, was %d)", got, n)
	}

	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "dump")
	listed(m)
	reads(e, m, "after create", func() {
		id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{MasterServerID: m.id, TargetServerID: r.id})
		if err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, store.JobSucceeded)
	})

	rg := newRepairRig(t)
	listed(rg.m)
	reads(rg.e, rg.m, "after repair", func() { rg.finish(store.JobSucceeded) })

	g := newPromoteRig(t)
	listed(g.c)
	listed(g.m)
	old := g.m.count("mysql.replicaAccounts")
	reads(g.e, g.c, "on the new master after promote", func() {
		id, err := g.e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
		if err != nil {
			t.Fatal(err)
		}
		g.e.waitJob(id, store.JobSucceeded)
	})
	if got := g.m.count("mysql.replicaAccounts"); got != old {
		t.Errorf("the replaced master was read %d times", got-old)
	}
}

// A full replica made a master of its own still holds its siblings'
// accounts, which its old topology records: they are not unknown there.
func TestAccountOfAnotherTopologyIsKnown(t *testing.T) {
	a := newAcctEnv(t)
	second, topo2 := a.readyMaster("master-2")
	name := fmt.Sprintf("dbpanel_r%d_0000abcd", a.rep.id)
	sibling := proto.ReplicaAccount{Name: name, Host: "10.0.0.2", Sessions: 1}
	listed(second, sibling)
	read := func() {
		t.Helper()
		if err := a.r.ReadMasterAccounts(context.Background(), second.id); err != nil {
			t.Fatal(err)
		}
	}
	none := func(when string) {
		t.Helper()
		if owed, unknown := a.r.MasterAccountNotes(topo2.ID); len(owed)+len(unknown) != 0 {
			t.Errorf("%s: owed %q unknown %q", when, owed, unknown)
		}
		if a.r.unknownAccountInUse(topo2, a.rep.id) {
			t.Errorf("%s: offers the repair", when)
		}
	}

	// Read before the first topology records it: unknown. Once it does,
	// the notes and the repair cause drop it without another read.
	read()
	if !a.r.unknownAccountInUse(topo2, a.rep.id) {
		t.Fatal("an account no row holds is not reported")
	}
	acc, err := a.st.AddReplicaAccount(store.ReplicaAccount{TopologyID: a.topo.ID, ServerID: a.rep.id, ServerName: "replika",
		Name: name, Host: "10.0.0.2", PasswordEnc: []byte("x"), CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	none("membuat")
	if err := a.st.ActivateReplicaAccount(acc.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	none("aktif")

	// A first read with the row there: no audit row either.
	audits := len(a.audits("replica_account_unknown"))
	a.r.accountsMu.Lock()
	delete(a.r.accountsFound, second.id)
	a.r.accountsMu.Unlock()
	read()
	none("read again")
	if got := len(a.audits("replica_account_unknown")); got != audits {
		t.Errorf("%d new audit rows", got-audits)
	}
}
