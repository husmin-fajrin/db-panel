package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Final review, panel core I-1: a Cancel whose check read a promote job
// not sent, while the job's goroutine stores "sent" and sends mysql.promote
// before the cancel reaches it.

// gatedCatchUp makes the candidate's mysql.waitSynced wait until the
// returned func is called, then answer synced.
func gatedCatchUp(g *promoteRig) func() {
	gate := make(chan struct{})
	g.c.on("mysql.waitSynced", func(json.RawMessage) (any, error) {
		<-gate
		return proto.WaitSyncedResult{Synced: true, Executed: masterGTID,
			Status: proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes"}}, nil
	})
	var once sync.Once
	return func() { once.Do(func() { close(gate) }) }
}

// TestPromoteCancelRacingSendEndsAsSent: Cancel reads the job not sent
// while it catches up; before the cancel reaches the goroutine, the
// catch-up ends and mysql.promote is stored sent and sent. The job does
// not end canceled: it ends as a failed step of a sent promote does (the
// candidate's agent job still runs: partial, the lock kept, the agent job
// not canceled), and its Ulangi then reads the candidate as for any sent
// job: the candidate opened writes, so the job goes on and the promotion
// is done, which no longer refuses a later promote of the topology.
func TestPromoteCancelRacingSendEndsAsSent(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	open := gatedCatchUp(g)
	t.Cleanup(open)
	sent := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	g.c.job("mysql.promote", func(*jobs.Job, json.RawMessage) (any, error) {
		close(sent)
		<-release
		return nil, errors.New("promote dihentikan")
	})
	// Between Cancel's check and its cancel: the catch-up ends and the
	// goroutine stores "sent" and sends.
	e.r.cancelChecked = func(string) {
		open()
		<-sent
	}
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	e.waitFor("catch-up", func() bool { return g.c.count("mysql.waitSynced") >= 1 })
	if err := e.r.Cancel(id); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	e.r.cancelChecked = nil
	e.waitIdle(id)

	j, _, err := e.st.GetJob(id)
	if err != nil {
		t.Fatal(err)
	}
	if j.Status != store.JobPartial {
		t.Fatalf("job = %s (%s), want partial: a sent promote is never ended canceled", j.Status, j.Error)
	}
	if st := e.storedState(id); !st.PromoteSent {
		t.Fatalf("job state = %+v, want sent", st)
	}
	if p := g.promotion(); p.Status != promotionPartial {
		t.Fatalf("promotion = %s, want partial", p.Status)
	}
	if n := g.m.count("mysql.unlockPromote"); n != 0 {
		t.Fatalf("master unlocked %d times while the promote may run", n)
	}
	if n := g.c.count("job.cancel"); n != 0 {
		t.Fatalf("candidate's promote job canceled %d times", n)
	}

	// The candidate's agent opened writes and its job ended: Ulangi goes
	// on as for any sent job.
	releaseOnce.Do(func() { close(release) })
	e.waitFor("agent job ended", func() bool {
		s, ok := g.c.jobs.Status(g.c.lastJob())
		return ok && s.State != "running"
	})
	candStatus(g.c, false, new(false))
	g.c.job("mysql.promote", func(*jobs.Job, json.RawMessage) (any, error) {
		return proto.PromoteResult{GTIDExecuted: masterGTID, ServerUUID: targetUUID, Resumed: true, Mode: proto.PromotePlanned}, nil
	})
	if err := e.r.Retry(id, JobAck{}); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
	if st := e.storedState(id); !st.PastPoint {
		t.Fatalf("job state = %+v, want past the point (recorded from the job's result)", st)
	}
	if p := g.promotion(); p.Status != promotionDone {
		t.Fatalf("promotion = %s, want done", p.Status)
	}
}

// TestPromoteCancelRacingSendAgentRefused: as above, but the candidate's
// agent refused the promote (nothing opened) before the cancel reached the
// goroutine. Whichever ends the job, the failed step or cancelJob, the
// candidate's evidence says it is over: stored not sent, failed, the lock
// lifted, the promotion failed; never canceled.
func TestPromoteCancelRacingSendAgentRefused(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	open := gatedCatchUp(g)
	t.Cleanup(open)
	candStatus(g.c, true, new(false))
	sent := make(chan struct{})
	g.c.job("mysql.promote", func(*jobs.Job, json.RawMessage) (any, error) {
		close(sent)
		return nil, errors.New("master lama tidak read-only")
	})
	e.r.cancelChecked = func(string) {
		open()
		<-sent
		e.waitFor("agent job ended", func() bool {
			s, ok := g.c.jobs.Status(g.c.lastJob())
			return ok && s.State != "running"
		})
	}
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	e.waitFor("catch-up", func() bool { return g.c.count("mysql.waitSynced") >= 1 })
	if err := e.r.Cancel(id); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	e.r.cancelChecked = nil
	e.waitIdle(id)
	j, _, err := e.st.GetJob(id)
	if err != nil {
		t.Fatal(err)
	}
	if j.Status != store.JobFailed {
		t.Fatalf("job = %s (%s), want failed", j.Status, j.Error)
	}
	if st := e.storedState(id); st.PromoteSent || st.PastPoint {
		t.Fatalf("job state = %+v, want stored not sent", st)
	}
	if p := g.promotion(); p.Status != promotionFailed {
		t.Fatalf("promotion = %s, want failed", p.Status)
	}
	if n := g.m.count("mysql.unlockPromote"); n != 1 {
		t.Fatalf("master unlocked %d times, want once", n)
	}
}

// TestPromoteCancelRacingSendKeepsTheChosenText: as above, with the candidate
// reading held after the agent's refusal: promoteFailed chooses P186, and a
// Cancel that lost the race ends the job with that text, not with P44.
func TestPromoteCancelRacingSendKeepsTheChosenText(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	open := gatedCatchUp(g)
	t.Cleanup(open)
	g.c.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID, ReadOnly: true,
		SuperReadOnly: true, TLSAvailable: true, PromoteRequest: new(false), HeldSince: time.Now().Unix()})
	sent := make(chan struct{})
	g.c.job("mysql.promote", func(*jobs.Job, json.RawMessage) (any, error) {
		close(sent)
		return nil, errors.New("master lama tidak read-only")
	})
	e.r.cancelChecked = func(string) {
		open()
		<-sent
		e.waitFor("agent job ended", func() bool {
			s, ok := g.c.jobs.Status(g.c.lastJob())
			return ok && s.State != "running"
		})
	}
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	e.waitFor("catch-up", func() bool { return g.c.count("mysql.waitSynced") >= 1 })
	if err := e.r.Cancel(id); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	e.r.cancelChecked = nil
	e.waitIdle(id)
	j, _, err := e.st.GetJob(id)
	if err != nil {
		t.Fatal(err)
	}
	want := (&PromoteSentError{Code: PromoteSentOverHeld, Candidate: "cand", Master: "db-master"}).Error()
	if j.Status != store.JobFailed || j.Error != want {
		t.Fatalf("job = %s %q, want failed with P186 %q", j.Status, j.Error, want)
	}
}

// TestDeferredOpenedKeepsTheLatestReport: reports of a writable old master
// that come while the promote job is active are kept in memory; the latest
// one is applied when the job ends, not the first.
func TestDeferredOpenedKeepsTheLatestReport(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	open := gatedCatchUp(g)
	t.Cleanup(open)
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	e.waitFor("catch-up", func() bool { return g.c.count("mysql.waitSynced") >= 1 })
	first := time.Now()
	later := first.Add(time.Minute)
	for _, at := range []time.Time{first, later, first.Add(30 * time.Second)} {
		if err := e.r.noteOldMaster(id, false, at); err != nil {
			t.Fatalf("noteOldMaster: %v", err)
		}
	}
	e.r.retryMu.Lock()
	got := e.r.deferredOpened[id]
	e.r.retryMu.Unlock()
	if !got.Equal(later) {
		t.Fatalf("deferred report time = %v, want the latest %v", got, later)
	}
}

// TestPromoteCancelBeforeSendUnchanged: a Cancel while the candidate
// catches up, with nothing sent, ends the job canceled as before: the
// promotion failed, the master's lock lifted, mysql.promote never sent.
func TestPromoteCancelBeforeSendUnchanged(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	open := gatedCatchUp(g)
	t.Cleanup(open)
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	e.waitFor("catch-up", func() bool { return g.c.count("mysql.waitSynced") >= 1 })
	if err := e.r.Cancel(id); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	open()
	e.waitJob(id, store.JobCanceled)
	e.waitIdle(id)
	if st := e.storedState(id); st.PromoteSent || st.PastPoint {
		t.Fatalf("job state = %+v, want not sent", st)
	}
	if p := g.promotion(); p.Status != promotionFailed {
		t.Fatalf("promotion = %s, want failed", p.Status)
	}
	if n := g.m.count("mysql.unlockPromote"); n != 1 {
		t.Fatalf("master unlocked %d times, want once", n)
	}
	if n := g.c.count("mysql.promote"); n != 0 {
		t.Fatalf("mysql.promote sent %d times", n)
	}
}
