package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
)

// wantP110 is P110 naming the promote job and the load.
func wantP110(job, what string) string {
	return "Server ini kandidat promote (pekerjaan " + job + ") yang sudah dikirim dan belum tuntas, dan mungkin sudah " +
		"menerima tulisan sendiri sebagai master baru. " + what + " ditolak agar tulisan itu tidak hilang. Buka pekerjaan " +
		`itu dan tekan "Ulangi dari tahap ini" sampai pekerjaan itu berhasil atau digagalkan.`
}

// wantP111 is P111 naming the superseded promote job and the load.
func wantP111(job, what string) string {
	return "Server ini kandidat promote (pekerjaan " + job + ") yang sudah dikirim dan tidak pernah tuntas, dan mungkin " +
		"sudah menerima tulisan sendiri sebagai master baru. " + what + " ditolak agar tulisan itu tidak hilang. Promote " +
		"itu tidak bisa diulangi lagi, dan panel tidak punya tombol untuk menuntaskan atau membersihkannya. Hubungi " +
		"pengembang dbpanel."
}

// wantCandidateLoad fails unless err is ErrCandidateLoad with text want,
// nothing was sent to fa since mark, and fa has no unfinished job.
func wantCandidateLoad(t *testing.T, e *env, what string, err error, want string, fa *fakeAgent, mark int) {
	t.Helper()
	if !errors.Is(err, ErrCandidateLoad) || err.Error() != want {
		t.Fatalf("%s = %v\nwant %q", what, err, want)
	}
	if got := fa.cmds(mark); len(got) != 0 {
		t.Fatalf("%s: sent %v to the candidate after the refusal", what, got)
	}
	if j, busy, err := e.st.ActiveJobForServer(fa.id); err != nil || busy {
		t.Fatalf("%s: left job %+v (%v)", what, j, err)
	}
}

// oldMasterBack brings g's master back: connected, pinned master,
// reporting healthy, every gate row of g's servers green (the T1 state).
func (g *promoteRig) oldMasterBack(t *testing.T) {
	t.Helper()
	g.m.attach()
	g.h.set(g.m.id, healthyView(monitor.StatusHealthy, masterGTID, nil))
	greenGate(t, g.e, g.m.id, g.c.id, g.b.id)
	// A load let through ends at its first agent call.
	for _, fa := range []*fakeAgent{g.c, g.b} {
		fa.fail("probe", "uji: tidak dijalankan")
	}
}

// failedLoadJob stores a failed load job of kind on fa, as one that
// failed before its destructive step.
func failedLoadJob(t *testing.T, g *promoteRig, fa *fakeAgent, kind, id string) {
	t.Helper()
	e := g.e
	now := time.Now()
	if err := e.st.CreateJob(store.Job{ID: id, Kind: kind, ServerID: fa.id, TopologyID: g.topo.ID,
		ParamsJSON: fmt.Sprintf(`{"master_server_id":%d}`, g.m.id), CreatedAt: now}, []string{"Periksa", "Salin"}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpdateJob(id, store.JobFailed, 0, "uji", now); err != nil {
		t.Fatal(err)
	}
}

// TestCandidateLoadRefusedWhilePromoteUnfinished (T1, ruling R111): on
// the candidate of a sent, partial EMERGENCY promote (no lock record, the
// old master back and pinned master, the gate green), Resync ulang,
// Tambah database, Lepas database with its data, and Ulangi of a failed
// load are refused with P110 before anything is sent to the candidate;
// so are Setujui of a waiting load and the loads once the job is past the
// point of no return (D0b). The same loads on another replica of the
// topology are not.
func TestCandidateLoadRefusedWhilePromoteUnfinished(t *testing.T) {
	ctx := context.Background()
	g := newPromoteRig(t)
	e := g.e
	id, _, _ := g.sentUnanswered(t, true)
	g.oldMasterBack(t)
	if recs, err := e.r.LockRecords(g.m.id); err != nil || len(recs) != 0 {
		t.Fatalf("lock records = %v, %v; want none (emergency)", recs, err)
	}
	for _, fa := range []*fakeAgent{g.c, g.b} {
		if err := e.st.SetReplicaDatabases(fa.id, []string{"a"}); err != nil {
			t.Fatal(err)
		}
	}

	mark := g.c.mark()
	_, err := e.r.StartResync(ctx, ResyncParams{ServerID: g.c.id})
	wantCandidateLoad(t, e, "Resync ulang", err, wantP110(id, "Resync ulang"), g.c, mark)
	if rep, err := e.st.GetReplicaByServer(g.c.id); err != nil || rep.State != store.ReplicaReady {
		t.Fatalf("candidate replica = %+v, %v; want ready", rep, err)
	}
	_, err = e.r.StartAddDatabases(ctx, g.c.id, []string{"b"})
	wantCandidateLoad(t, e, "Tambah database", err, wantP110(id, "Tambah database"), g.c, mark)
	if err := e.st.SetReplicaDatabases(g.c.id, []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	_, err = e.r.StartRemoveDatabases(ctx, g.c.id, []string{"b"}, true)
	wantCandidateLoad(t, e, "Lepas database", err, wantP110(id, "Lepas database"), g.c, mark)

	const resyncJob = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
	failedLoadJob(t, g, g.c, KindResyncReplica, resyncJob)
	wantCandidateLoad(t, e, "Ulangi of a failed resync", e.r.Retry(resyncJob, JobAck{}),
		wantP110(id, "Resync ulang"), g.c, mark)

	// Setujui of a waiting load (review gap, D0b): refused alike, the job
	// still waiting.
	const waitingJob = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
	e.storeOldJob(waitingJob, KindResyncReplica, g.c.id, g.topo.ID, []string{"Periksa", "Salin"},
		jobState{MasterServerID: g.m.id}, 0, store.JobWaiting)
	err = e.r.Approve(waitingJob, JobAck{})
	if !errors.Is(err, ErrCandidateLoad) || err.Error() != wantP110(id, "Resync ulang") {
		t.Fatalf("Setujui of a waiting resync = %v\nwant %q", err, wantP110(id, "Resync ulang"))
	}
	if got := g.c.cmds(mark); len(got) != 0 {
		t.Fatalf("Setujui: sent %v to the candidate after the refusal", got)
	}
	if j, _, err := e.st.GetJob(waitingJob); err != nil || j.Status != store.JobWaiting {
		t.Fatalf("waiting job after the refusal = %+v, %v", j, err)
	}
	if err := e.st.UpdateJob(waitingJob, store.JobCanceled, 0, "uji", time.Now()); err != nil {
		t.Fatal(err)
	}

	// Past the point of no return (review gap, D0b): held as well.
	e.setState(id, func(st *jobState) { st.PastPoint = true })
	_, err = e.r.StartResync(ctx, ResyncParams{ServerID: g.c.id})
	wantCandidateLoad(t, e, "Resync ulang past the point", err, wantP110(id, "Resync ulang"), g.c, mark)
	_, err = e.r.StartRemoveDatabases(ctx, g.c.id, []string{"b"}, true)
	wantCandidateLoad(t, e, "Lepas database past the point", err, wantP110(id, "Lepas database"), g.c, mark)

	// Another replica of the topology: as before.
	rid, err := e.r.StartResync(ctx, ResyncParams{ServerID: g.b.id})
	if err != nil {
		t.Fatalf("Resync ulang of another replica: %v", err)
	}
	e.waitIdle(rid)
	aid, err := e.r.StartAddDatabases(ctx, g.b.id, []string{"b"})
	if errors.Is(err, ErrCandidateLoad) {
		t.Fatalf("Tambah database of another replica = %v", err)
	}
	if err == nil {
		e.waitIdle(aid)
	}
}

// TestCandidateLoadAfterPromoteSuperseded: a candidate detached after the
// send (its promote superseded: Ulangi hidden and refused) is still held
// back, with P111, from Buat replika; nothing is sent to it.
func TestCandidateLoadAfterPromoteSuperseded(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id, _, _ := g.sentUnanswered(t, true)
	g.oldMasterBack(t)
	if err := e.st.RemoveReplica(g.c.id); err != nil {
		t.Fatal(err)
	}
	if r := e.r.Superseded(id); r == "" {
		t.Fatal("promote not superseded after the candidate was detached")
	}
	mark := g.c.mark()
	_, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{MasterServerID: g.m.id,
		TargetServerID: g.c.id, ConfirmWipe: true})
	wantCandidateLoad(t, e, "Buat replika", err, wantP111(id, "Buat replika"), g.c, mark)
}

// TestCandidateLoadAfterPromoteOver: once Ulangi proves the promote over
// (the candidate read-only, its agent job ended), the candidate's loads
// follow the rules they followed before: Resync ulang starts.
func TestCandidateLoadAfterPromoteOver(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id, sent, _ := g.sentUnanswered(t, true)
	e.r.now = func() time.Time { return sent.Add(promoteUnansweredBound) }
	sentRefusal(t, e.r.Retry(id, JobAck{}), PromoteSentOverEmergency, fmt.Sprintf(wantT13, "cand"))
	e.r.now = time.Now
	g.oldMasterBack(t)
	rid, err := e.r.StartResync(context.Background(), ResyncParams{ServerID: g.c.id})
	if err != nil {
		t.Fatalf("Resync ulang of the candidate after the promote was proven over: %v", err)
	}
	e.waitIdle(rid)
}

// TestCandidateLoadAfterPromoteSucceeded: a promote that finished made the
// candidate the master: Resync ulang of it is refused as of any master.
func TestCandidateLoadAfterPromoteSucceeded(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
	e.waitIdle(id)
	if _, err := e.r.StartResync(context.Background(), ResyncParams{ServerID: g.c.id}); err == nil ||
		errors.Is(err, ErrCandidateLoad) || err.Error() != "server ini bukan replika" {
		t.Fatalf("Resync ulang of the new master = %v, want \"server ini bukan replika\"", err)
	}
}
