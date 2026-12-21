package orchestrator

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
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

// A selective replica's account is made while the agent still pins it
// replica, before the role is released; a full one needs none; a failure
// does not stop the detach.
func TestDetachSelectiveMakesReplAccountBeforeRelease(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	r := e.followingReplica(topo, "a")
	r.reply("mysql.resetReplica", nil)
	r.reply("mysql.releaseRole", nil)
	r.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", TLSAvailable: true})
	r.fail("mysql.createReplUser", "tidak bisa")
	m.detach()
	if err := e.r.DetachReplica(context.Background(), r.id, true); err != nil {
		t.Fatalf("DetachReplica: %v", err)
	}
	wantCmds(t, "replica", r.cmds(0), []string{"mysql.stopReplica", "mysql.resetReplica", "mysql.status", "mysql.createReplUser",
		"mysql.releaseRole"})
	if _, err := e.st.GetReplicaByServer(r.id); err == nil {
		t.Fatal("the replica row stands after the detach")
	}
	wantReplAccount(t, r)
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
	e.waitJob(startPlanned(t, g), store.JobSucceeded)
	wantReplAccount(t, g.b)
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
