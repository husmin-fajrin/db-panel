package orchestrator

import (
	"context"
	"fmt"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
)

// Final review, panel core I-2: a promote job's server is the old master,
// on which other jobs run while the promotion is partial. Only a newer
// promote job of the same topology supersedes a promote job; any other
// kind on that server does not.

// partialPastPoint is a planned promote job of g past the point of no
// return, cut off by a restart: partial.
func (g *promoteRig) partialPastPoint(t *testing.T) string {
	t.Helper()
	id, _ := g.cutOffPromote(jobState{PromoteSent: true, PastPoint: true, LockTried: true, CandidatePort: 3306,
		OldSourceHost: "10.0.0.1", OldSourcePort: 3306}, 3)
	g.e.r.Resume(context.Background())
	if j, _, _ := g.e.st.GetJob(id); j.Status != store.JobPartial {
		t.Fatalf("job = %s, want partial", j.Status)
	}
	return id
}

// TestPartialPromoteNotSupersededByOtherJobsOnOldMaster: a partial promote
// job, then a finished job of each kind the review names on the old
// master: the promote job is not superseded, and its Ulangi runs it to its
// end.
func TestPartialPromoteNotSupersededByOtherJobsOnOldMaster(t *testing.T) {
	for i, kind := range []string{KindLeftover, KindSalvage, KindCreateReplica, KindPrepareMaster, KindMySQLTLS, KindTightenTLS} {
		t.Run(kind, func(t *testing.T) {
			g := newPromoteRig(t)
			e := g.e
			id := g.partialPastPoint(t)
			e.storeOldJob(fmt.Sprintf("%032x", 9000+i), kind, g.m.id, g.topo.ID, []string{"x"}, jobState{}, 0, store.JobFailed)
			if reason := e.r.Superseded(id); reason != "" {
				t.Fatalf("Superseded = %q, want none", reason)
			}
			if err := e.r.Retry(id, JobAck{}); err != nil {
				t.Fatalf("Retry: %v", err)
			}
			e.waitJob(id, store.JobSucceeded)
			if p := g.promotion(); p.Status != promotionDone {
				t.Fatalf("promotion = %s, want done", p.Status)
			}
		})
	}
}

// TestPartialPromoteSupersededByNewerPromote: a newer promote job of the
// same topology, on any server, supersedes a partial promote job.
func TestPartialPromoteSupersededByNewerPromote(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id := g.partialPastPoint(t)
	e.storeOldJob(fmt.Sprintf("%032x", 9100), KindPromoteEmergency, g.c.id, g.topo.ID, []string{"x"}, jobState{}, 0, store.JobFailed)
	const want = "topologi ini sudah punya promote yang lebih baru"
	if reason := e.r.Superseded(id); reason != want {
		t.Fatalf("Superseded = %q, want %q", reason, want)
	}
	if err := e.r.Retry(id, JobAck{}); err == nil {
		t.Fatal("Retry of a superseded promote job ran")
	}
}

// TestNonPromoteJobSupersededByAnyNewerJob: the rule of every other kind is
// unchanged: any newer job on its server supersedes it.
func TestNonPromoteJobSupersededByAnyNewerJob(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id := fmt.Sprintf("%032x", 9200)
	e.storeOldJob(id, KindResyncReplica, g.b.id, g.topo.ID, []string{"x"}, jobState{MasterServerID: g.m.id}, 0, store.JobFailed)
	e.storeOldJob(fmt.Sprintf("%032x", 9201), KindMySQLTLS, g.b.id, g.topo.ID, []string{"x"}, jobState{}, 0, store.JobFailed)
	const want = "server ini sudah punya pekerjaan yang lebih baru"
	if reason := e.r.Superseded(id); reason != want {
		t.Fatalf("Superseded = %q, want %q", reason, want)
	}
}
