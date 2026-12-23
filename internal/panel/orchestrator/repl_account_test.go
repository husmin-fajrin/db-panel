package orchestrator

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
	"github.com/husmin-fajrin/db-panel/internal/secrets"
)

// seqIndex is the place of the first "<agent> <cmd>" in e.seq, or -1.
func seqIndex(e *env, agent, cmd string) int {
	e.seqMu.Lock()
	defer e.seqMu.Unlock()
	return slices.Index(e.seq, agent+" "+cmd)
}

func wantReplAccount(t *testing.T, fa *fakeAgent) {
	t.Helper()
	var ru proto.ReplUserParams
	fa.params("mysql.createReplUser", &ru)
	if ru.User != "dbpanel_repl" || ru.Password != replPW || ru.FromHost != "%" || !ru.RequireSSL {
		t.Fatalf("%s: createReplUser params = %+v", fa.name, ru)
	}
}

// A selective replica gets the replication account right after it is made
// read-only (and pinned replica); a full replica gets none, the copy of the
// mysql schema brings it.
func TestCreateReplicaSelectiveMakesReplAccount(t *testing.T) {
	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "dump")
	r.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Series: "8.4", ServerID: 77, ServerUUID: targetUUID, TLSAvailable: true})
	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
		MasterServerID: m.id, TargetServerID: r.id, Databases: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	wantReplAccount(t, r)
	if n := r.count("mysql.createReplUser"); n != 1 {
		t.Fatalf("createReplUser sent %d times", n)
	}
	cmds := r.cmds(0)
	if a, b := slices.Index(cmds, "mysql.setReadOnly"), slices.Index(cmds, "mysql.createReplUser"); a < 0 || b < a ||
		b > slices.Index(cmds, "mysql.dumpFrom") {
		t.Fatalf("createReplUser not between the lock and the copy: %v", cmds)
	}
	if strings.Contains(e.jobLog(id), replPW) {
		t.Fatal("job log holds the replication password")
	}
}

func TestCreateReplicaFullGetsNoReplAccount(t *testing.T) {
	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "clone")
	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{MasterServerID: m.id, TargetServerID: r.id, ConfirmWipe: true})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	if n := r.count("mysql.createReplUser"); n != 0 {
		t.Fatalf("a full replica got createReplUser %d times", n)
	}
}

// A selective replica's account is made first, in both modes, while the
// agent still pins it replica; an ordinary failure does not stop the detach
// and leaves a warning for the page.
func TestDetachSelectiveMakesReplAccountFirst(t *testing.T) {
	for _, stop := range []bool{true, false} {
		e := newEnv(t)
		m, topo := e.readyMaster("db-master")
		r := e.followingReplica(topo, "a")
		r.reply("mysql.resetReplica", nil)
		r.reply("mysql.releaseRole", nil)
		r.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", TLSAvailable: true, ReadOnly: true, SuperReadOnly: true})
		m.detach()
		if err := e.r.DetachReplica(context.Background(), r.id, stop); err != nil {
			t.Fatalf("stop=%v: DetachReplica: %v", stop, err)
		}
		want := []string{"mysql.status", "mysql.createReplUser"}
		if stop {
			want = append(want, "mysql.stopReplica", "mysql.resetReplica", "mysql.releaseRole")
		}
		wantCmds(t, "replica", r.cmds(0), want)
		wantReplAccount(t, r)
		if w := e.r.TakeControlWarning(r.id); w != "" {
			t.Fatalf("stop=%v: warning after a good account: %q", stop, w)
		}
	}
}

// replicaAddress is the address the master's agent stores for the replica.
func replicaAddress(t *testing.T, e *env, id int64) string {
	t.Helper()
	srv, err := e.st.GetServer(id)
	if err != nil || srv.Address == "" {
		t.Fatalf("server %d address %q: %v", id, srv.Address, err)
	}
	return srv.Address
}

// The warning is true in both modes: after a stop the master's agent can be
// told to forget the replica (its real address in the command); a replica
// that stays connected is listed again at every lock, so there forget-replica
// alone is not offered.
func TestDetachReplAccountFailureWarns(t *testing.T) {
	for _, stop := range []bool{true, false} {
		e := newEnv(t)
		m, topo := e.readyMaster("db-master")
		r := e.followingReplica(topo, "a")
		r.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", ReadOnly: true, SuperReadOnly: true})
		r.reply("mysql.resetReplica", nil)
		r.reply("mysql.releaseRole", nil)
		r.fail("mysql.createReplUser", "tidak bisa")
		m.detach()
		if err := e.r.DetachReplica(context.Background(), r.id, stop); err != nil {
			t.Fatalf("stop=%v: DetachReplica: %v", stop, err)
		}
		if _, err := e.st.GetReplicaByServer(r.id); err == nil {
			t.Fatalf("stop=%v: the row stands after the detach", stop)
		}
		w := e.r.TakeControlWarning(r.id)
		addr := replicaAddress(t, e, r.id)
		if !strings.Contains(w, "dbpanel_repl") || strings.Contains(w, "Pesan dari agent") || strings.Contains(w, "<") {
			t.Fatalf("stop=%v: warning = %q", stop, w)
		}
		if stop {
			if w != textDetachNoReplAccountStopped(addr) || !strings.Contains(w, "satu menit sesudah pelepasan ini") || !strings.Contains(w, "sudo dbpanel agent forget-replica "+addr) {
				t.Fatalf("stop: warning = %q", w)
			}
		} else {
			if w != textDetachNoReplAccountConnected(addr) || !strings.Contains(w, "tunggu satu menit, lalu jalankan di master") || strings.Contains(w, "sampai root menjalankan forget-replica") ||
				!strings.Contains(w, "STOP REPLICA; RESET REPLICA ALL;") {
				t.Fatalf("keep: warning = %q", w)
			}
		}
		// The address is the panel's; the master's list may hold another.
		if !strings.Contains(w, "pakai alamat replika ini yang tertulis di pesan penolakan promote") {
			t.Fatalf("stop=%v: no way on when the address is not in the master's list: %q", stop, w)
		}
		if e.r.TakeControlWarning(r.id) != "" {
			t.Fatalf("stop=%v: the warning is shown twice", stop)
		}
	}
}

// The first status read failing (agent online, MySQL down) cannot have lifted
// anything: the detach goes on with the warning, in both modes. The later
// steps of stop mode are as before.
func TestDetachReplAccountStatusFailureGoesOn(t *testing.T) {
	for _, stop := range []bool{true, false} {
		e := newEnv(t)
		m, topo := e.readyMaster("db-master")
		r := e.followingReplica(topo, "a")
		r.fail("mysql.status", "MySQL tidak menjawab")
		r.reply("mysql.resetReplica", nil)
		r.reply("mysql.releaseRole", nil)
		m.detach()
		if err := e.r.DetachReplica(context.Background(), r.id, stop); err != nil {
			t.Fatalf("stop=%v: DetachReplica: %v", stop, err)
		}
		if _, err := e.st.GetReplicaByServer(r.id); err == nil {
			t.Fatalf("stop=%v: the row stands after the detach", stop)
		}
		want := []string{"mysql.status"}
		if stop {
			want = append(want, "mysql.stopReplica", "mysql.resetReplica", "mysql.releaseRole")
		}
		wantCmds(t, "replica", r.cmds(0), want)
		w := e.r.TakeControlWarning(r.id)
		if !strings.Contains(w, "dbpanel_repl") || strings.Contains(w, "<") {
			t.Fatalf("stop=%v: warning = %q", stop, w)
		}
	}
}

// The warning is kept only once the detach has succeeded: a later step that
// refuses leaves the replica registered and no warning behind.
func TestDetachReplAccountWarningNotKeptWhenDetachFails(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	r := e.followingReplica(topo, "a")
	r.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", ReadOnly: true, SuperReadOnly: true})
	r.fail("mysql.createReplUser", "tidak bisa")
	r.fail("mysql.resetReplica", "RESET REPLICA gagal")
	m.detach()
	if err := e.r.DetachReplica(context.Background(), r.id, true); err == nil {
		t.Fatal("DetachReplica succeeded with a failing reset")
	}
	if _, err := e.st.GetReplicaByServer(r.id); err != nil {
		t.Fatalf("the row went: %v", err)
	}
	if w := e.r.TakeControlWarning(r.id); w != "" {
		t.Fatalf("warning kept for a detach that failed: %q", w)
	}
}

// An agent that is away cannot have lifted anything: the detach goes on
// with the warning.
func TestDetachReplAccountAgentAwayWarns(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	r := e.followingReplica(topo, "a")
	r.detach()
	m.detach()
	if err := e.r.DetachReplica(context.Background(), r.id, false); err != nil {
		t.Fatalf("DetachReplica: %v", err)
	}
	if w := e.r.TakeControlWarning(r.id); !strings.Contains(w, "dbpanel_repl") {
		t.Fatalf("warning = %q", w)
	}
}

// A failure that leaves the server writable (here the put-back text, and
// super_read_only reading OFF) fails the detach with the agent's text,
// before anything is stopped and before the row goes.
func TestDetachReplAccountPutBackFailureFailsDetach(t *testing.T) {
	const text = "akun replikasi dibuat, tetapi read_only server ini gagal dipasang kembali (x); jalankan: SET GLOBAL super_read_only = ON"
	for _, stop := range []bool{true, false} {
		e := newEnv(t)
		m, topo := e.readyMaster("db-master")
		r := e.followingReplica(topo, "a")
		r.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", ReadOnly: true, SuperReadOnly: false})
		r.fail("mysql.createReplUser", text)
		m.detach()
		err := e.r.DetachReplica(context.Background(), r.id, stop)
		if err == nil || !strings.Contains(err.Error(), "SET GLOBAL super_read_only = ON") || !strings.Contains(err.Error(), "Pesan dari agent") {
			t.Fatalf("stop=%v: DetachReplica = %v, want the agent's labelled text", stop, err)
		}
		// The panel names the server and the way on, before the agent's words.
		if want := textDetachMaybeWritable(e.r.nameOf(r.id)); !strings.HasPrefix(err.Error(), want) ||
			!strings.Contains(want, "tekan Lepas replika lagi") {
			t.Fatalf("stop=%v: DetachReplica = %v, want it to start with %q", stop, err, want)
		}
		if _, err := e.st.GetReplicaByServer(r.id); err != nil {
			t.Fatalf("stop=%v: the row went: %v", stop, err)
		}
		wantCmds(t, "replica", r.cmds(0), []string{"mysql.status", "mysql.createReplUser", "mysql.status"})
	}
}

func TestDetachFullGetsNoReplAccount(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	r := e.followingReplica(topo)
	r.reply("mysql.resetReplica", nil)
	r.reply("mysql.releaseRole", nil)
	m.detach()
	if err := e.r.DetachReplica(context.Background(), r.id, true); err != nil {
		t.Fatalf("DetachReplica: %v", err)
	}
	wantCmds(t, "replica", r.cmds(0), []string{"mysql.stopReplica", "mysql.resetReplica", "mysql.releaseRole"})
}

func startPlanned(t *testing.T, g *promoteRig) string {
	t.Helper()
	id, err := g.e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	return id
}

// Every other selective replica gets the account before the master is
// locked; the candidate (full) and a full replica get none.
func TestPromotePlannedMakesReplAccountOnSelectiveReplicas(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	if err := e.st.SetReplicaDatabases(g.b.id, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	g.b.reply("mysql.createReplUser", nil)
	id := startPlanned(t, g)
	e.waitJob(id, store.JobSucceeded)
	wantReplAccount(t, g.b)
	// A step that sent a command is not shown as skipped.
	if _, steps, err := e.st.GetJob(id); err != nil || steps[0].Status != store.StepDone ||
		steps[0].Message != "akun replikasi tersedia di replika lain: rep-b" {
		t.Fatalf("account step = %+v, %v", steps[0], err)
	}
	if g.c.count("mysql.createReplUser") != 0 || g.d.count("mysql.createReplUser") != 0 {
		t.Fatal("a full replica got createReplUser")
	}
	acc, lock := seqIndex(e, "rep-b", "mysql.createReplUser"), seqIndex(e, "db-master", "mysql.lockForPromote")
	if acc < 0 || lock < 0 || acc > lock {
		t.Fatalf("createReplUser at %d, lockForPromote at %d: the account must come first", acc, lock)
	}
}

// A partial candidate and another selective replica: both get it, the
// candidate first, and all before the lock.
func TestPromotePlannedPartialCandidateAndOtherSelective(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	for _, id := range []int64{g.c.id, g.b.id} {
		if err := e.st.SetReplicaDatabases(id, []string{"a"}); err != nil {
			t.Fatal(err)
		}
	}
	g.b.reply("mysql.createReplUser", nil)
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id, AcceptPartial: true})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	c, b, lock := seqIndex(e, "cand", "mysql.createReplUser"), seqIndex(e, "rep-b", "mysql.createReplUser"),
		seqIndex(e, "db-master", "mysql.lockForPromote")
	if c < 0 || b < c || lock < b {
		t.Fatalf("candidate %d, rep-b %d, lock %d: want candidate, other replica, lock", c, b, lock)
	}
}

// A replica that cannot get the account fails the promote at the first
// step, naming it, with nothing locked.
func TestPromotePlannedReplAccountFailureFailsBeforeLock(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	if err := e.st.SetReplicaDatabases(g.b.id, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	g.b.fail("mysql.createReplUser", "akun tidak bisa dibuat")
	id := startPlanned(t, g)
	j, _ := e.waitJob(id, store.JobFailed)
	e.waitIdle(id)
	if j.CurrentStep != 0 || !strings.Contains(j.Error, "rep-b") {
		t.Fatalf("job = step %d, error %q; want step 0 naming rep-b", j.CurrentStep, j.Error)
	}
	if g.m.count("mysql.lockForPromote") != 0 {
		t.Fatal("the master was locked")
	}
}

// An account that is already there is used as it is.
func TestPromotePlannedExistingReplAccountIsKept(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	if err := e.st.SetReplicaDatabases(g.b.id, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	g.b.fail("mysql.createReplUser", "akun 'dbpanel_repl'@'%' sudah ada di master yang dipin; agent tidak mengubah akun yang sudah ada")
	e.waitJob(startPlanned(t, g), store.JobSucceeded)
}

// A selective replica the user accepted as unreachable is skipped (nothing is
// sent to it) with a line in the job log; the promote goes on.
func TestPromotePlannedAcceptedUnreachableSelectiveSkipped(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	if err := e.st.SetReplicaDatabases(g.d.id, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	g.d.fail("mysql.probeSource", "tidak terjangkau")
	g.d.fail("mysql.createReplUser", "MySQL mati")
	g.offlineAtLock(g.d)
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id,
		AcceptUnreachable: []int64{g.d.id}})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	if n := g.d.count("mysql.createReplUser"); n != 0 {
		t.Fatalf("createReplUser sent %d times to the accepted unreachable replica", n)
	}
	if log := e.jobLog(id); !strings.Contains(log, "rep-d") || !strings.Contains(log, "tidak terjangkau") {
		t.Fatalf("job log does not name the skipped replica:\n%s", log)
	}
}

// A stored password the panel cannot open stops the account step before the
// agent is asked anything, so nothing can have been lifted: the detach goes
// on with the warning, whatever the server's flags read.
func TestDetachReplAccountPasswordUnreadableGoesOn(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	r := e.followingReplica(topo, "a")
	r.fail("mysql.status", "MySQL tidak menjawab")
	m.detach()
	box, err := secrets.LoadOrCreate(filepath.Join(t.TempDir(), "other.key"))
	if err != nil {
		t.Fatal(err)
	}
	e.r.d.Secrets = box // another key: the stored password does not open
	if err := e.r.DetachReplica(context.Background(), r.id, false); err != nil {
		t.Fatalf("DetachReplica: %v", err)
	}
	wantCmds(t, "replica", r.cmds(0), nil)
	if w := e.r.TakeControlWarning(r.id); !strings.Contains(w, "dbpanel_repl") {
		t.Fatalf("warning = %q", w)
	}
}

// The request's write deadline covers the account step's three calls too.
func TestWaitDetachStopCoversAccountStep(t *testing.T) {
	if want := 2*sentStatusRead + 6*callTimeout; WaitDetachStop != want {
		t.Fatalf("WaitDetachStop = %v, want %v", WaitDetachStop, want)
	}
}
