package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// fakeClock is the Runner's clock and the timer of deferred passes.
type fakeClock struct {
	mu    sync.Mutex
	t     time.Time
	later []func()
	waits []time.Duration
}

func useClock(r *Runner) *fakeClock {
	c := &fakeClock{t: time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)}
	r.now = c.now
	r.accountAfter = func(d time.Duration, f func()) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.waits = append(c.waits, d)
		c.later = append(c.later, f)
	}
	return c
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// fire runs the scheduled passes.
func (c *fakeClock) fire() {
	c.mu.Lock()
	later := c.later
	c.later = nil
	c.mu.Unlock()
	for _, f := range later {
		f()
	}
}

func (c *fakeClock) scheduled() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.waits...)
}

// masterAccounts scripts a master that holds the accounts it was told to.
func masterAccounts(fa *fakeAgent) (names func() []string) {
	var mu sync.Mutex
	held := map[string]bool{}
	fa.on("mysql.ensureReplicaAccount", func(raw json.RawMessage) (any, error) {
		var p proto.EnsureReplicaAccountParams
		json.Unmarshal(raw, &p)
		mu.Lock()
		defer mu.Unlock()
		held[p.Name] = true
		return proto.EnsureReplicaAccountResult{Created: true}, nil
	})
	fa.on("mysql.dropReplicaAccount", func(raw json.RawMessage) (any, error) {
		var p proto.DropReplicaAccountParams
		json.Unmarshal(raw, &p)
		mu.Lock()
		defer mu.Unlock()
		delete(held, p.Name)
		return proto.DropReplicaAccountResult{}, nil
	})
	return func() (out []string) {
		mu.Lock()
		defer mu.Unlock()
		for n := range held {
			out = append(out, n)
		}
		return out
	}
}

// lostEnsure is a call whose ensure is not answered: the request is kept, to
// land later (land), as on an agent still busy with it.
func (a *acctEnv) lostEnsure() (call agentCall, land func()) {
	var pending proto.EnsureReplicaAccountParams
	call = func(ctx context.Context, id int64, cmd string, params, result any) error {
		if cmd == "mysql.ensureReplicaAccount" {
			pending = params.(proto.EnsureReplicaAccountParams)
			return &proto.Error{Code: proto.CodeTimeout, Message: "batas waktu perintah habis"}
		}
		return a.r.directCallInto(ctx, id, cmd, params, result)
	}
	return call, func() {
		a.t.Helper()
		if err := a.r.directCallInto(context.Background(), a.m.id, "mysql.ensureReplicaAccount", pending, nil); err != nil {
			a.t.Fatal(err)
		}
	}
}

func (a *acctEnv) makeWith(call agentCall) (store.ReplicaAccount, error) {
	_, release, err := a.r.makeReplicaAccount(context.Background(), call, a.topo, a.rep.id, okView, reasonCreate,
		actor{JobID: "job1"}, a.logf)
	release()
	rows := a.rows()
	return rows[len(rows)-1], err
}

// The drop is answered first and the lost ensure lands after it: the account
// is dropped again once the agent's request limit has passed, and only then
// recorded paid.
func TestAccountLateEnsureDroppedAgain(t *testing.T) {
	a := newAcctEnv(t)
	clock := useClock(a.r)
	names := masterAccounts(a.m)
	call, land := a.lostEnsure()
	row, err := a.makeWith(call)
	if err == nil || row.State != store.AccountDrop {
		t.Fatal(err, row)
	}
	c := a.audits("replica_account_create")
	if len(c) != 1 || !strings.HasPrefix(c[0].Outcome, "hasil tidak diketahui") {
		t.Errorf("create audit of an unknown outcome = %+v", c)
	}
	a.pay()
	got := a.row(row.ID)
	if a.m.count("mysql.dropReplicaAccount") != 1 || got.DroppedOn != 0 || !strings.Contains(got.LastError, "mungkin masih berjalan") {
		t.Fatalf("the drop is not sent at once or already recorded: %+v", got)
	}
	land()
	if len(names()) != 1 {
		t.Fatal("the late ensure did not create")
	}
	if w := clock.scheduled(); len(w) != 1 || w[0] <= agentRequestLimit {
		t.Fatalf("scheduled = %v", w)
	}
	// Before the window ends the debt stays, however often it is sent.
	clock.advance(agentRequestLimit)
	a.pay()
	if a.row(row.ID).DroppedOn != 0 {
		t.Fatal("recorded paid inside the window")
	}
	land()
	clock.advance(accountSettleMargin)
	clock.fire()
	if got := a.row(row.ID); got.DroppedOn != a.m.id || got.LastError != "" || len(names()) != 0 {
		t.Errorf("after the window: %+v, accounts %v", got, names())
	}
	if d, p := a.audits("replica_account_drop_delayed"), a.audits("replica_account_drop_paid"); len(d) != 1 || len(p) != 1 {
		t.Errorf("audit delayed %v paid %v", d, p)
	}
}

// What is open survives a panel restart: it is stored before the send.
func TestAccountUnsettledSurvivesRestart(t *testing.T) {
	a := newAcctEnv(t)
	clock := useClock(a.r)
	masterAccounts(a.m)
	sent := false
	call := func(ctx context.Context, id int64, cmd string, params, result any) error {
		if cmd == "mysql.ensureReplicaAccount" {
			sent = true
			if until := a.rows()[0].UnsettledUntil; until.Sub(clock.now()) <= agentRequestLimit {
				t.Errorf("unsettled_until while the command is out = %v", until)
			}
			return &proto.Error{Code: proto.CodeTimeout, Message: "batas waktu perintah habis"}
		}
		return a.r.directCallInto(ctx, id, cmd, params, result)
	}
	row, _ := a.makeWith(call)
	if !sent {
		t.Fatal("no ensure")
	}
	// A new Runner on the same store: nothing in memory.
	r2 := New(a.r.d)
	defer r2.Close()
	later := useClock(r2)
	later.advance(time.Minute)
	r2.payAccountDebts(context.Background(), a.topo.ID)
	if a.row(row.ID).DroppedOn != 0 || len(later.scheduled()) != 1 {
		t.Fatalf("after the restart: %+v, scheduled %v", a.row(row.ID), later.scheduled())
	}
	later.advance(agentRequestLimit + accountSettleMargin + callTimeout)
	later.fire()
	if a.row(row.ID).DroppedOn != a.m.id {
		t.Errorf("not paid after the window: %+v", a.row(row.ID))
	}
}

// An answered ensure settles its own send only, not an earlier lost one.
func TestAccountAnsweredEnsureKeepsEarlierWindow(t *testing.T) {
	a := newAcctEnv(t)
	useClock(a.r)
	acc := a.made(true)
	if !a.row(acc.ID).UnsettledUntil.IsZero() {
		t.Fatal("an answered ensure left a window")
	}
	call, _ := a.lostEnsure()
	a.r.ensureReplicaAccount(context.Background(), call, a.topo, acc, nil)
	lost := a.row(acc.ID).UnsettledUntil
	if lost.IsZero() {
		t.Fatal("no window after a lost answer")
	}
	if err := a.r.ensureReplicaAccount(context.Background(), a.r.directCallInto, a.topo, acc, nil); err != nil {
		t.Fatal(err)
	}
	if got := a.row(acc.ID).UnsettledUntil; !got.Equal(lost) {
		t.Errorf("window %v, want the lost send's %v", got, lost)
	}
}

// A canceled job does not cut an ensure: the answer is waited for.
func TestAccountCancelDuringEnsure(t *testing.T) {
	a := newAcctEnv(t)
	useClock(a.r)
	names := masterAccounts(a.m)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	call := func(cctx context.Context, id int64, cmd string, params, result any) error {
		if cmd == "mysql.ensureReplicaAccount" {
			cancel()
			if d, ok := cctx.Deadline(); cctx.Err() != nil || !ok || time.Until(d) > callTimeout {
				t.Errorf("the ensure's context ends with the job: err %v, deadline %v", cctx.Err(), ok)
			}
		}
		return a.r.directCallInto(cctx, id, cmd, params, result)
	}
	_, release, err := a.r.makeReplicaAccount(ctx, call, a.topo, a.rep.id, okView, reasonCreate, actor{JobID: "j"}, a.logf)
	release()
	row := a.rows()[0]
	if err == nil || row.State != store.AccountDrop || row.EnsuredOn != a.m.id || !row.UnsettledUntil.IsZero() {
		t.Fatalf("err %v row %+v", err, row)
	}
	a.pay()
	if a.row(row.ID).DroppedOn != a.m.id || len(names()) != 0 {
		t.Errorf("an answered ensure's account is dropped at once: %+v %v", a.row(row.ID), names())
	}
}

// Once the account exists, no text says that nothing was changed.
func TestAccountSecondLoginTestFails(t *testing.T) {
	for _, mode := range []string{"refused check", "another server", "errno 0", "errno 1040"} {
		for _, how := range []string{"make", "ensure"} {
			t.Run(mode+" "+how, func(t *testing.T) {
				a := newAcctEnv(t)
				var acc store.ReplicaAccount
				if how == "ensure" {
					acc = a.made(true)
				}
				cause := map[string]string{"refused check": "koneksi ditolak", "another server": "bukan master ini",
					"errno 0": "i/o timeout", "errno 1040": "Too many connections"}[mode]
				a.rep.on("mysql.testSourceLogin", func(json.RawMessage) (any, error) {
					res := proto.TestSourceLoginResult{SeenHost: "10.0.0.2", LocalAddr: "10.0.0.2", ServerUUID: masterUUID}
					switch mode {
					case "refused check":
						return nil, errors.New("10.0.0.1:3306: koneksi ditolak")
					case "another server":
						res.ServerUUID = targetUUID
					case "errno 1040":
						res.TestErrno, res.TestError = 1040, cause
					default:
						res.TestError = cause
					}
					return res, nil
				})
				var err error
				if how == "make" {
					_, err = a.makeWith(a.r.directCallInto)
				} else {
					err = a.r.ensureReplicaAccount(context.Background(), a.r.directCallInto, a.topo, acc, nil)
				}
				ae, ok := errors.AsType[*accountError](err)
				if !ok {
					t.Fatal(err)
				}
				wantContains(t, ae.Msg, a.rows()[0].Name, "di master master", "uji masuk dari replika replika tidak selesai", cause)
				wantContains(t, ae.Short, cause)
				for _, no := range []string{"Belum ada yang diubah", "menolak akun", "NAT"} {
					if strings.Contains(ae.Msg+ae.Short, no) {
						t.Errorf("%q in %q", no, ae.Msg)
					}
				}
				if how == "make" {
					wantContains(t, ae.Msg, "dibuat di master", "ditandai untuk dihapus")
				} else if a.rows()[0].State != store.AccountActive {
					t.Error("ensure changed the state")
				}
			})
		}
	}
}

// 1045 and 1130 are refusals: P534 with what this test saw.
func TestAccountRefusalUsesFailingTest(t *testing.T) {
	for _, errno := range []int{1045, 1130} {
		a := newAcctEnv(t)
		a.login(a.rep, proto.TestSourceLoginResult{SeenHost: "10.0.0.8", LocalAddr: "10.0.0.9", ServerUUID: masterUUID,
			TestErrno: errno, TestError: "ditolak"})
		_, err := a.makeWith(a.r.directCallInto)
		wantContains(t, fmt.Sprint(err), "Master melihat replika ini dari alamat 10.0.0.8, sedangkan replika menyambung dari alamat 10.0.0.9.")
		ae, _ := errors.AsType[*accountError](err)
		wantContains(t, ae.Short, "master menolak akun baru replika ini")
	}
}

// jobCall is a job's jr.call.
func (a *acctEnv) jobCall() agentCall {
	j := a.job("jc", store.JobRunning, a.rep.id, 0)
	jr := &jobRun{r: a.r, lj: &liveJob{id: j.ID, ctx: context.Background()}, job: j,
		steps: []step{{title: "Buat akun"}}, connect: -1}
	return jr.call
}

// P535 is for the agent's own answer about the login only.
func TestAccountSourceErrorsThroughJobCall(t *testing.T) {
	a := newAcctEnv(t)
	call := a.jobCall()
	view := func() string {
		_, err := a.r.findSourceView(context.Background(), call, a.topo, a.rep.id)
		return fmt.Sprint(err)
	}
	a.rep.fail("mysql.testSourceLogin", "10.0.0.1:3306: koneksi ditolak")
	wantContains(t, view(), "tidak bisa menghubungi MySQL master", "koneksi ditolak")
	a.rep.detach()
	if got := view(); got != "agent replika terputus saat Buat akun" {
		t.Errorf("offline = %q", got)
	}
	a.rep.attach()
	a.rep.mu.Lock()
	a.rep.dropReply = map[string]bool{"mysql.testSourceLogin": true}
	a.rep.mu.Unlock()
	a.seen(a.rep, "10.0.0.2", "10.0.0.2")
	if got := view(); got != "batas waktu perintah habis" {
		t.Errorf("timeout = %q", got)
	}
}

func TestAccountMasterUnknownText(t *testing.T) {
	a := newAcctEnv(t)
	a.setUUID(a.m.id, "")
	a.m.fail("mysql.status", "MySQL tidak menjawab")
	_, err := a.view()
	wantContains(t, fmt.Sprint(err), "belum diketahui panel", "MySQL tidak menjawab",
		"Pastikan agent di master tersambung dan MySQL di sana menjawab, lalu tekan Ulangi.")
	for _, no := range []string{"tidak bisa menghubungi", "firewall", "diubah"} {
		if strings.Contains(err.Error(), no) {
			t.Errorf("%q in %q", no, err)
		}
	}
}

func TestAccountQuarantinedMaster(t *testing.T) {
	a := newAcctEnv(t)
	acc := a.made(true)
	gone := a.made(true)
	if err := a.st.MarkAccountDrop(gone.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := a.st.SetServerRole(a.m.id, store.RoleQuarantined); err != nil {
		t.Fatal(err)
	}
	mark := a.m.mark()
	paid, cause := a.r.dropReplicaAccount(context.Background(), a.topo, a.row(gone.ID))
	if paid || cause == nil {
		t.Fatal(paid, cause)
	}
	wantContains(t, cause.Error(), "server master master dikarantina")
	if a.row(gone.ID).LastError != cause.Error() || len(a.audits("replica_account_drop_delayed")) != 1 {
		t.Errorf("row %+v", a.row(gone.ID))
	}
	err := a.r.ensureReplicaAccount(context.Background(), a.r.directCallInto, a.topo, acc, nil)
	wantContains(t, fmt.Sprint(err), "dikarantina")
	if _, err := a.makeWith(a.r.directCallInto); err == nil || len(a.rows()) != 2 {
		t.Errorf("make on a quarantined master: %v, %d rows", err, len(a.rows()))
	}
	if got := a.m.cmds(mark); len(got) != 0 {
		t.Errorf("sent %v", got)
	}
	_, cause = a.r.dropReplicaAccount(context.Background(), a.topo, acc)
	wantContains(t, fmt.Sprint(cause), "tidak ditandai untuk dihapus")
}

// One unanswered or unreachable call ends the pass.
func TestAccountPassStopsOnHubFailure(t *testing.T) {
	for _, cmd := range []string{"mysql.ensureReplicaAccount", "mysql.dropReplicaAccount"} {
		a := newAcctEnv(t)
		for range 3 {
			acc := a.made(true)
			if err := a.st.SetAccountEnsured(acc.ID, 0, time.Now()); err != nil {
				t.Fatal(err)
			}
			if cmd == "mysql.dropReplicaAccount" {
				if err := a.st.MarkAccountDrop(acc.ID, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
		}
		before := a.m.count(cmd)
		a.m.mu.Lock()
		a.m.dropReply = map[string]bool{cmd: true}
		a.m.mu.Unlock()
		a.pay()
		if n := a.m.count(cmd) - before; n != 1 {
			t.Errorf("%s sent %d times after a timeout", cmd, n)
		}
	}
}

// A drop cut off by the panel stopping is not a delayed drop.
func TestAccountCanceledDropNotRecorded(t *testing.T) {
	a := newAcctEnv(t)
	acc := a.made(true)
	if err := a.st.MarkAccountDrop(acc.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.m.on("mysql.dropReplicaAccount", func(json.RawMessage) (any, error) {
		cancel()
		return nil, context.Canceled
	})
	a.r.dropReplicaAccount(ctx, a.topo, a.row(acc.ID))
	if got := a.row(acc.ID); got.LastError != "" || len(a.audits("replica_account_drop_delayed")) != 0 {
		t.Errorf("row %+v", got)
	}
}

// A password lying across the cut of an agent's text leaves no part behind.
// The full copies before it shrink when scrubbed, so a part left by cutting
// first would come into view.
func TestAccountScrubBeforeCut(t *testing.T) {
	a := newAcctEnv(t)
	copies := strings.Repeat(replPW+",", 3) // no spaces: the agent text cut counts none
	text := copies + strings.Repeat("x", maxLogLine-len(copies)-22) + replPW
	for name, err := range map[string]error{"plain": errors.New(text), "labelled": agentTextError{server: "master", text: text}} {
		if got := a.r.causeText(err, replPW); strings.Contains(got, replPW[:6]) {
			t.Errorf("%s: part of the password in %q", name, got)
		}
	}
}

// An ensure that never left the panel opens no window and leaves no
// "unknown outcome".
func TestAccountUnsentEnsureOpensNoWindow(t *testing.T) {
	a := newAcctEnv(t)
	useClock(a.r)
	call := a.jobCall()
	a.m.detach()
	row, err := a.makeWith(call)
	if err == nil || !row.UnsettledUntil.IsZero() {
		t.Errorf("err %v row %+v", err, row)
	}
	if got := a.audits("replica_account_create"); len(got) != 0 {
		t.Errorf("audit rows %+v", got)
	}
}

// P599's cause is an agent's words too: the topology password is taken out.
func TestAccountMasterUnknownScrubbed(t *testing.T) {
	a := newAcctEnv(t)
	a.setUUID(a.m.id, "")
	a.m.fail("mysql.status", "gagal dengan sandi "+replPW)
	_, err := a.view()
	wantContains(t, fmt.Sprint(err), "belum diketahui panel", "gagal dengan sandi ***")
	if strings.Contains(err.Error(), replPW) {
		t.Errorf("password in %q", err)
	}
}

// A scheduled pass that stops on a lost ensure leaves the drop waiting for
// its window a new timer.
func TestAccountLostPassReschedules(t *testing.T) {
	a := newAcctEnv(t)
	clock := useClock(a.r)
	masterAccounts(a.m)
	other := a.made(true)
	call, _ := a.lostEnsure()
	row, err := a.makeWith(call)
	if err == nil {
		t.Fatal("lost ensure answered")
	}
	a.pay() // answered inside the window: delayed, one timer
	if n := len(clock.scheduled()); n != 1 || a.row(row.ID).DroppedOn != 0 {
		t.Fatalf("%d timers, row %+v", n, a.row(row.ID))
	}
	if err := a.st.SetAccountEnsured(other.ID, 0, clock.now()); err != nil {
		t.Fatal(err)
	}
	a.m.mu.Lock()
	a.m.dropReply = map[string]bool{"mysql.ensureReplicaAccount": true}
	a.m.mu.Unlock()
	clock.advance(agentRequestLimit + accountSettleMargin + time.Minute)
	clock.fire()
	if waits := clock.scheduled(); len(waits) != 2 || waits[1] <= 0 {
		t.Fatalf("no new timer: %v", waits)
	}
	a.m.mu.Lock()
	a.m.dropReply = nil
	a.m.mu.Unlock()
	clock.advance(agentRequestLimit + accountSettleMargin)
	clock.fire()
	if got := a.row(row.ID); got.DroppedOn != a.m.id {
		t.Errorf("not dropped by the new timer: %+v", got)
	}
}

// A canceled job that waits for the answer about an account says so (P608).
func TestAccountCancelDuringEnsureSaysWaiting(t *testing.T) {
	a := newAcctEnv(t)
	useClock(a.r)
	masterAccounts(a.m)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	call := func(cctx context.Context, id int64, cmd string, params, result any) error {
		if cmd == "mysql.ensureReplicaAccount" {
			cancel()
		}
		return a.r.directCallInto(cctx, id, cmd, params, result)
	}
	a.made(true)
	for _, l := range a.logged() {
		if strings.Contains(l, "masih menunggu jawaban") {
			t.Errorf("said without a cancel: %q", l)
		}
	}
	_, release, _ := a.r.makeReplicaAccount(ctx, call, a.topo, a.rep.id, okView, reasonCreate, actor{JobID: "j"}, a.logf)
	release()
	name := a.rows()[1].Name
	wantContains(t, strings.Join(a.logged(), "\n"), "Pekerjaan dibatalkan, tetapi panel masih menunggu jawaban agent master master tentang akun "+name)
}

// A quarantined master and one whose record cannot be read each name their
// own exit (P606, P609).
func TestAccountUntouchableExits(t *testing.T) {
	a := newAcctEnv(t)
	gone := a.made(true)
	if err := a.st.MarkAccountDrop(gone.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	topo := a.topo
	topo.MasterServerID = 999
	_, cause := a.r.dropReplicaAccount(context.Background(), topo, a.row(gone.ID))
	wantContains(t, fmt.Sprint(cause), "catatan server master", "tidak bisa dibaca panel", "sudo systemctl restart dbpanel-panel")
	if strings.Contains(fmt.Sprint(cause), "dikarantina") {
		t.Errorf("unreadable: %v", cause)
	}
	if err := a.st.SetServerRole(a.m.id, store.RoleQuarantined); err != nil {
		t.Fatal(err)
	}
	_, cause = a.r.dropReplicaAccount(context.Background(), a.topo, a.row(gone.ID))
	wantContains(t, fmt.Sprint(cause), "server master master dikarantina", "di halaman server master")
}

func (a *acctEnv) jobCallFor(id string) agentCall {
	j := a.job("j"+id, store.JobRunning, a.rep.id, 0)
	jr := &jobRun{r: a.r, lj: &liveJob{id: j.ID, ctx: context.Background()}, job: j,
		steps: []step{{title: "x"}}, connect: -1}
	return jr.call
}

func TestUnrunnableAndSentCancelDropTheirAccount(t *testing.T) {
	a := newAcctEnv(t)
	acc := a.made(false)
	j := a.job("unrunnable", store.JobRunning, a.rep.id, acc.ID)
	a.r.failUnrunnable(j, nil, errors.New("x"))
	if got := a.row(acc.ID).State; got != store.AccountDrop {
		t.Errorf("after failUnrunnable %s", got)
	}

	acc = a.made(false)
	j = a.job("sent", store.JobRunning, a.rep.id, acc.ID)
	j.Kind = KindPromotePlanned
	st := jobState{AccountID: acc.ID, PromoteSent: true}
	a.r.endSentPromoteOnCancel(&liveJob{id: j.ID, ctx: context.Background()}, j, []store.JobStep{{Name: "x"}}, st)
	if got := a.row(acc.ID).State; got != store.AccountDrop {
		t.Errorf("after a sent promote's cancel %s", got)
	}
}

// The panel's window covers the agent's limit for one request.
func TestAgentRequestLimitMatchesAgent(t *testing.T) {
	src, err := os.ReadFile("../../agent/session.go")
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("requestTimeout = %d * time.Minute", int(agentRequestLimit/time.Minute)); !strings.Contains(string(src), want) {
		t.Errorf("agent/session.go has no %q", want)
	}
}
