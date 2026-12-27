package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
)

// deferPasses keeps the scheduled passes for fire; the clock stays real, as
// the start of a job needs.
func deferPasses(r *Runner) *fakeClock {
	c := &fakeClock{t: time.Now()}
	r.accountAfter = func(d time.Duration, f func()) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.waits = append(c.waits, d)
		c.later = append(c.later, f)
	}
	return c
}

// paidAfterPass fires the scheduled passes and requires that no account of
// the replica is still owed on the master.
func paidAfterPass(t *testing.T, e *env, clock *fakeClock, m *fakeAgent, topologyID int64) {
	t.Helper()
	before := m.count("mysql.dropReplicaAccount")
	clock.fire()
	if n := m.count("mysql.dropReplicaAccount"); n != before+1 {
		t.Fatalf("dropReplicaAccount after the pass: %d, had %d (scheduled %v)", n, before, clock.scheduled())
	}
	rows, err := e.st.ReplicaAccounts(topologyID)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.State == store.AccountDrop && row.DroppedOn == 0 {
			t.Fatalf("account still owed: %+v", row)
		}
	}
}

// TestFailedJobAccountIsDroppedSoon: a job that ends failed with its account
// still "membuat" has the drop paid by a pass of its own, not only when the
// master connects again or the day ends.
func TestFailedJobAccountIsDroppedSoon(t *testing.T) {
	e := newEnv(t)
	clock := deferPasses(e.r)
	m, topo := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "dump")
	masterAccounts(m)
	r.fail("mysql.configure", "disk penuh")
	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
		MasterServerID: m.id, TargetServerID: r.id, Databases: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobFailed)
	e.waitIdle(id)
	paidAfterPass(t, e, clock, m, topo.ID)
}

// interruptedJob is a job of a new replica that a stop left with an account
// "membuat" on the master.
func interruptedJob(t *testing.T, e *env, kind, status string, masterID, replicaID, topologyID int64) store.Job {
	t.Helper()
	acc, err := e.st.AddReplicaAccount(store.ReplicaAccount{TopologyID: topologyID, ServerID: replicaID,
		ServerName: "replica1", Name: "dbpanel_r2_0000000a", Host: "10.0.0.2", PasswordEnc: []byte("x"),
		CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	params, err := json.Marshal(jobState{MasterServerID: masterID, AccountID: acc.ID, Resync: kind == KindResyncReplica})
	if err != nil {
		t.Fatal(err)
	}
	j := store.Job{ID: "job-cut", Kind: kind, ServerID: replicaID, TopologyID: topologyID,
		ParamsJSON: string(params), CreatedAt: time.Now()}
	if err := e.st.CreateJob(j, createReplicaStepNames()); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpdateJob(j.ID, status, 0, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if j, _, err = e.st.GetJob(j.ID); err != nil {
		t.Fatal(err)
	}
	return j
}

// TestCutOffAndCanceledJobAccountsAreDroppedSoon: the same for a job failed
// on resume, one that cannot be resumed, and a canceled Resync ulang.
func TestCutOffAndCanceledJobAccountsAreDroppedSoon(t *testing.T) {
	cases := []struct {
		name, kind, status, end string
		run                     func(t *testing.T, e *env, j store.Job)
	}{
		{"resume", KindCreateReplica, store.JobRunning, store.JobFailed, func(t *testing.T, e *env, j store.Job) {
			e.r.Resume(context.Background())
		}},
		{"cannot be resumed", KindCreateReplica, store.JobRunning, store.JobFailed, func(t *testing.T, e *env, j store.Job) {
			e.r.failUnrunnable(j, nil, errors.New("langkah tidak dikenal"))
		}},
		{"canceled resync", KindResyncReplica, store.JobWaiting, store.JobCanceled, func(t *testing.T, e *env, j store.Job) {
			if err := e.r.Cancel(j.ID); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			clock := deferPasses(e.r)
			m, topo := e.readyMaster("db-master")
			r := e.replicaAgent("replica1", "dump")
			masterAccounts(m)
			j := interruptedJob(t, e, c.kind, c.status, m.id, r.id, topo.ID)
			c.run(t, e, j)
			e.waitJob(j.ID, c.end)
			e.waitIdle(j.ID)
			paidAfterPass(t, e, clock, m, topo.ID)
		})
	}
}
