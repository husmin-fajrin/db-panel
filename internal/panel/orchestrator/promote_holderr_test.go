package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The agent's hold command and its relock can answer an error while the
// server IS held and locked (P286, P287). Each panel caller reads the
// candidate again in the same request and follows the read; it never parses
// the agent's sentence.

const holdNoSkipWords = "server ini sudah ditahan (replikasi dihentikan, kedua bendera ON, catatan tahan tertulis), tetapi pengaman " +
	"skip_replica_start tidak bisa dipasang: disk penuh"

// heldStatus is the candidate's mysql.status once the hold is on: both flags
// ON, a hold on record.
func heldStatus(gtid string) proto.MySQLStatus {
	return proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: gtid, ReadOnly: true, SuperReadOnly: true,
		TLSAvailable: true, HeldSince: time.Now().Unix()}
}

// holdsThenFails scripts cmd on fa to put the server in st (its status read)
// and then answer words as an error. With st nil the status stays as it was.
func holdsThenFails(fa *fakeAgent, cmd string, st *proto.MySQLStatus, words string) {
	fa.on(cmd, func(json.RawMessage) (any, error) {
		if st != nil {
			fa.reply("mysql.status", *st)
		}
		return nil, &commands.ParamError{Msg: words}
	})
}

func TestCancelSentHoldErrorWhileHeldCountsAsDone(t *testing.T) {
	s := cancelRig(t)
	hs := heldStatus(masterGTID)
	holdsThenFails(s.c, "mysql.holdCandidate", &hs, holdNoSkipWords)
	if err := s.e.r.CancelSent(context.Background(), s.id, "admin"); err != nil {
		t.Fatalf("CancelSent after a hold error on a held, locked candidate: %v", err)
	}
	j, st := s.job()
	if j.Status != store.JobFailed || st.PromoteSent {
		t.Fatalf("job = %s %+v, want failed and not sent", j.Status, st)
	}
	log := jobLogText(t, s)
	if !strings.Contains(log, "Promote ini dibatalkan atas pilihan admin") {
		t.Fatalf("job log lacks P146:\n%s", log)
	}
	if !strings.Contains(log, "Agent menjawab dengan galat, tetapi server itu terbaca ditahan dan terkunci") ||
		!strings.Contains(log, "(bukan dari panel): "+holdNoSkipWords) {
		t.Fatalf("job log lacks the warning with the agent's words:\n%s", log)
	}
}

func TestCancelSentHoldErrorNotHeldIsRefusedAsBefore(t *testing.T) {
	s := cancelRig(t)
	holdsThenFails(s.c, "mysql.holdCandidate", nil, holdNoSkipWords) // the read still says writable
	err := s.e.r.CancelSent(context.Background(), s.id, "admin")
	if ce, ok := errors.AsType[*PromoteCancelError](err); !ok || ce.Code != PromoteCancelHoldRefused {
		t.Fatalf("CancelSent = %v, want the agent's refusal", err)
	}
	if j, st := s.job(); j.Status == store.JobFailed || !st.PromoteSent {
		t.Fatalf("job = %s %+v, want it untouched", j.Status, st)
	}
}

func TestOpenMasterHoldErrorWhileHeldGoesOn(t *testing.T) {
	o := newOpenRig(t)
	if !o.decision().Show {
		t.Fatal("no box")
	}
	hs := heldStatus(heldCandidateGTID)
	holdsThenFails(o.c, "mysql.holdCandidate", &hs, holdNoSkipWords)
	var carried string
	o.m.on("mysql.unlockPromote", func(raw json.RawMessage) (any, error) {
		var p proto.UnlockPromoteParams
		json.Unmarshal(raw, &p)
		carried = p.CandidateGTID
		return nil, nil
	})
	out, err := o.e.r.OpenMaster(context.Background(), o.id, "admin", 1)
	if err != nil || out != UnlockOpened {
		t.Fatalf("OpenMaster = %v, %v; want opened", out, err)
	}
	if carried != heldCandidateGTID {
		t.Fatalf("the unlock carried %q, want the set the re-read gave", carried)
	}
	if log := o.e.jobLog(o.id); !strings.Contains(log, "(bukan dari panel): "+holdNoSkipWords) {
		t.Fatalf("job log lacks the agent's words as a warning:\n%s", log)
	}
}

func TestOpenMasterHoldErrorNotHeldChangesNothing(t *testing.T) {
	o := newOpenRig(t)
	if !o.decision().Show {
		t.Fatal("no box")
	}
	holdsThenFails(o.c, "mysql.holdCandidate", nil, holdNoSkipWords)
	_, err := o.e.r.OpenMaster(context.Background(), o.id, "admin", 1)
	if ue, ok := errors.AsType[*UnlockLockError](err); !ok || ue.Code != UnlockHoldRefused {
		t.Fatalf("OpenMaster = %v, want the hold refusal", err)
	}
	if n := o.m.count("mysql.unlockPromote"); n != 0 {
		t.Fatalf("mysql.unlockPromote sent %d times", n)
	}
}

func TestRelockErrorWhileHeldAndLockedIsDone(t *testing.T) {
	s := newSentRig(t, false)
	s.reads(reads{masterRO: true, masterSRO: true, candReq: no(), candProved: yes()})
	half := proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID, ReadOnly: true, SuperReadOnly: false,
		TLSAvailable: true, PromoteRequest: no(), OpenProved: yes()}
	s.c.reply("mysql.status", half)
	hs := heldStatus(masterGTID)
	holdsThenFails(s.c, "mysql.setReadOnly", &hs, "server ini sudah dikunci baca-saja dan ditahan, tetapi pengaman skip_replica_start tidak bisa dipasang: disk penuh")
	if err := s.e.r.Relock(context.Background(), s.c.id); err != nil {
		t.Fatalf("Relock after an error on a held, locked server: %v", err)
	}
	if log := jobLogText(t, s); !strings.Contains(log, "Agent menjawab dengan galat, tetapi server itu terbaca ditahan dan terkunci") {
		t.Fatalf("the promote job's log lacks the warning:\n%s", log)
	}
}

func TestRelockErrorNotHeldIsRefusedAsBefore(t *testing.T) {
	s := newSentRig(t, false)
	s.reads(reads{masterRO: true, masterSRO: true, candReq: no(), candProved: yes()})
	s.c.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID, ReadOnly: true,
		SuperReadOnly: false, TLSAvailable: true, PromoteRequest: no(), OpenProved: yes()})
	holdsThenFails(s.c, "mysql.setReadOnly", nil, "ditolak")
	if err := s.e.r.Relock(context.Background(), s.c.id); err == nil {
		t.Fatal("Relock = nil, want the agent's refusal")
	}
}

// ---- UnsentDecision is shared and bounded like SentBox (P1) ----------------

// TestUnsentDecisionSilentServerOneReadForManyViews: many page views of a
// planned promote whose candidate's agent never answers make one read in
// flight, not one pair of reads each.
func TestUnsentDecisionSilentServerOneReadForManyViews(t *testing.T) {
	o := newOpenRig(t)
	o.e.r.sentReuse = time.Minute
	o.c.silence("mysql.status")
	before := o.c.count("mysql.status")
	const views = 40
	var wg sync.WaitGroup
	for i := 0; i < views; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			if box, err := o.e.r.UnsentDecision(ctx, o.id); err != nil || box.Show {
				t.Errorf("UnsentDecision = %+v, %v; want no box and no error", box, err)
			}
		}()
	}
	wg.Wait()
	if n := o.c.count("mysql.status") - before; n != 1 {
		t.Fatalf("the candidate's agent got %d mysql.status reads from %d views, want 1", n, views)
	}
	if n := o.m.count("mysql.status"); n != 0 {
		t.Fatalf("the master's agent got %d reads while the candidate's read was in flight", n)
	}
}

// TestUnsentDecisionReusesAndDoesNotKeepAFailedRead: a read that answered is
// reused for sentReuse; one that failed is read again by the next view; and
// "Buka master" reads fresh whatever a page kept.
func TestUnsentDecisionReusesAndDoesNotKeepAFailedRead(t *testing.T) {
	o := newOpenRig(t)
	o.e.r.sentReuse = time.Minute
	ctx := context.Background()
	start := o.c.count("mysql.status")
	for i := 0; i < 3; i++ {
		if !o.decision().Show {
			t.Fatal("no box")
		}
	}
	if n := o.c.count("mysql.status") - start; n != 1 {
		t.Fatalf("three views made %d candidate reads, want 1", n)
	}

	// A failed read is not kept.
	o2 := newOpenRig(t)
	o2.e.r.sentReuse = time.Minute
	o2.c.fail("mysql.status", "MySQL mati")
	s2 := o2.c.count("mysql.status")
	for i := 0; i < 3; i++ {
		if box, _ := o2.e.r.UnsentDecision(ctx, o2.id); box.Show {
			t.Fatal("a box from a failed read")
		}
	}
	if n := o2.c.count("mysql.status") - s2; n != 3 {
		t.Fatalf("three views of a failing read made %d reads, want 3 (a failed read is not cached)", n)
	}

	// The action reads fresh although the page's view is reused, and it
	// makes the page read again.
	o3 := newOpenRig(t)
	o3.e.r.sentReuse = time.Minute
	if !o3.decision().Show {
		t.Fatal("no box")
	}
	o3.c.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: ownCandidateGTID, ReadOnly: false,
		SuperReadOnly: false, TLSAvailable: true})
	if _, err := o3.e.r.OpenMaster(ctx, o3.id, "admin", 1); err == nil {
		t.Fatal("OpenMaster went on a reused view of a candidate that now reads writable")
	}
	if box := o3.decision(); box.Show {
		t.Fatalf("the page still shows a box the action found gone: %+v", box)
	}
}

// TestOpenMasterAgentRefusalMakesThePageReadAgain: the master's agent refuses
// Buka master because the candidate changed after the page's view was taken;
// the next view reads the servers again instead of reusing the old one.
func TestOpenMasterAgentRefusalMakesThePageReadAgain(t *testing.T) {
	o := newOpenRig(t)
	o.e.r.sentReuse = time.Minute
	if !o.decision().Show {
		t.Fatal("no box")
	}
	o.m.fail("mysql.unlockPromote", "isi kandidat berubah sejak tindakan ini disetujui")
	if _, err := o.e.r.OpenMaster(context.Background(), o.id, "admin", 1); err == nil {
		t.Fatal("OpenMaster = nil, want the agent's refusal")
	}
	before := o.c.count("mysql.status")
	o.decision()
	if o.c.count("mysql.status") == before {
		t.Fatal("the page reused a view taken before the agent's refusal")
	}
}

// ---- the agent's OK answers carry a warning (P294, P295) ------------------

const skipWarnWords = "server ini sudah ditahan: replikasi dihentikan dan kunci baca-saja terpasang. Pengaman skip_replica_start " +
	"tidak bisa disimpan: disk penuh"

// TestCancelSentHoldWarningReachesTheJobLog: the hold's OK answer with a
// warning is done as before, and the job log carries the agent's sentence
// labelled as the agent's.
func TestCancelSentHoldWarningReachesTheJobLog(t *testing.T) {
	s := cancelRig(t)
	s.c.reply("mysql.holdCandidate", proto.HoldCandidateResult{ReadOnly: true, SuperReadOnly: true, GTIDExecuted: masterGTID,
		HeldSince: time.Now().Unix(), Warning: skipWarnWords})
	if err := s.e.r.CancelSent(context.Background(), s.id, "admin"); err != nil {
		t.Fatalf("CancelSent with a hold warning: %v", err)
	}
	if j, _ := s.job(); j.Status != store.JobFailed {
		t.Fatalf("job = %s, want failed (cancelled)", j.Status)
	}
	if log := jobLogText(t, s); !strings.Contains(log, "(bukan dari panel): "+skipWarnWords) {
		t.Fatalf("job log lacks the agent's warning:\n%s", log)
	}
}

// TestOpenMasterHoldWarningReachesTheJobLog is the same for Buka master.
func TestOpenMasterHoldWarningReachesTheJobLog(t *testing.T) {
	o := newOpenRig(t)
	if !o.decision().Show {
		t.Fatal("no box")
	}
	o.c.reply("mysql.holdCandidate", proto.HoldCandidateResult{ReadOnly: true, SuperReadOnly: true,
		GTIDExecuted: heldCandidateGTID, HeldSince: time.Now().Unix(), Warning: skipWarnWords})
	o.m.reply("mysql.unlockPromote", nil)
	if _, err := o.e.r.OpenMaster(context.Background(), o.id, "admin", 1); err != nil {
		t.Fatalf("OpenMaster with a hold warning: %v", err)
	}
	if log := o.e.jobLog(o.id); !strings.Contains(log, "(bukan dari panel): "+skipWarnWords) {
		t.Fatalf("job log lacks the agent's warning:\n%s", log)
	}
}

// TestRelockWarningReachesThePromoteJobLog: "Kunci kembali" answered OK with
// a warning: done, and the unfinished promote's log carries the sentence.
func TestRelockWarningReachesThePromoteJobLog(t *testing.T) {
	s := newSentRig(t, false)
	s.reads(reads{masterRO: true, masterSRO: true, candReq: no(), candProved: yes()})
	s.c.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID, ReadOnly: true,
		SuperReadOnly: false, TLSAvailable: true, PromoteRequest: no(), OpenProved: yes()})
	s.c.reply("mysql.setReadOnly", proto.ReadOnlyResult{Warning: skipWarnWords})
	if err := s.e.r.Relock(context.Background(), s.c.id); err != nil {
		t.Fatalf("Relock with a warning: %v", err)
	}
	if log := jobLogText(t, s); !strings.Contains(log, "(bukan dari panel): "+skipWarnWords) {
		t.Fatalf("the promote job's log lacks the agent's warning:\n%s", log)
	}
}

// TestRelockWarningWithoutPromoteJobGoesToThePanelLog: no unfinished promote
// to carry the sentence, so the panel log has it, labelled as the agent's.
func TestRelockWarningWithoutPromoteJobGoesToThePanelLog(t *testing.T) {
	e := newEnv(t)
	_, topo := e.readyMaster("db-master")
	r := e.followingReplica(topo, "a")
	var logs bytes.Buffer
	e.r.log = slog.New(slog.NewTextHandler(&logs, nil))
	r.reply("mysql.setReadOnly", proto.ReadOnlyResult{Warning: skipWarnWords})
	if err := e.r.Relock(context.Background(), r.id); err != nil {
		t.Fatalf("Relock with a warning: %v", err)
	}
	if !strings.Contains(logs.String(), "(bukan dari panel)") || !strings.Contains(logs.String(), "skip_replica_start") {
		t.Fatalf("panel log lacks the agent's labelled sentence:\n%s", logs.String())
	}
}
