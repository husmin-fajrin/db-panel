package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// lockedStatus is the old master's mysql.status as a locked master reads;
// claimed nil is what an agent before the field (and every agent until the
// claim rule is on) sends.
func lockedStatus(claimed *bool, why string) proto.MySQLStatus {
	return proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID, ReadOnly: true, SuperReadOnly: true,
		TLSAvailable: true, PromoteLockClaimed: claimed, PromoteLockClaimedWhy: why}
}

func boolp(b bool) *bool { return &b }

// plantClaimedJob plants a failed planned promote whose lock record stands
// with its deadline long past, and the old master reporting the lock claimed.
func plantClaimedJob(t *testing.T) (*promoteRig, string) {
	t.Helper()
	g := newPromoteRig(t)
	tried := time.Now().Add(-2 * time.Hour)
	id, _ := g.plantPlanned(`{"master_server_id":%d,"candidate_server_id":%d,"promotion_id":%d,"lock_tried":true,`+
		`"candidate_port":3306,"old_source_host":"10.0.0.1","old_source_port":3306,`+
		`"lock_tried_at":"`+tried.UTC().Format(time.RFC3339Nano)+`","lock_deadline":"`+
		tried.Add(30*time.Minute).UTC().Format(time.RFC3339Nano)+`"}`, nil)
	g.m.reply("mysql.status", lockedStatus(boolp(true), "sesi sewa terputus pada 10:00:00"))
	// Both flags ON past the deadline: the record stands (a report that read
	// them OFF would prove it gone).
	g.h.set(g.m.id, lockedMasterView())
	return g, id
}

// TestPromoteRetryClaimedNoRelockNoDeadline (spec 6.2, C2): Ulangi of a job
// whose old master reports the lock claimed is not refused for the lock's
// record, never asks the master to lock again, never waits for the candidate
// to catch up, and sends mysql.promote without LockRemainingSec and
// LockDeadline, although the lock's deadline is long past.
func TestPromoteRetryClaimedNoRelockNoDeadline(t *testing.T) {
	g, id := plantClaimedJob(t)
	e := g.e
	if why := e.r.RetryRefused(id); why != "" {
		t.Fatalf("RetryRefused of a claimed lock = %q, want none", why)
	}
	if err := e.r.Retry(id, JobAck{Confirmed: true}); err != nil {
		t.Fatalf("Retry of a claimed lock: %v", err)
	}
	_, steps := e.waitJob(id, store.JobSucceeded)
	if n := g.m.count("mysql.lockForPromote"); n != 0 {
		t.Errorf("the master was asked to lock %d times over a claimed lock", n)
	}
	if n := g.c.count("mysql.waitSynced"); n != 0 {
		t.Errorf("the candidate was asked to catch up %d times", n)
	}
	if n := g.c.count("mysql.promote"); n != 1 {
		t.Fatalf("mysql.promote sent %d times, want 1", n)
	}
	var pp proto.PromoteParams
	g.c.params("mysql.promote", &pp)
	if pp.LockDeadline != nil || pp.LockRemainingSec != nil {
		t.Errorf("mysql.promote carries LockDeadline %v and LockRemainingSec %v, want neither", pp.LockDeadline, pp.LockRemainingSec)
	}
	// Each skipped step says why in the job log.
	for _, line := range []string{textSkipLockClaimed, textSkipCatchUpClaimed} {
		if log := e.jobLog(id); strings.Count(log, line) != 1 {
			t.Errorf("the job log does not say %q once:\n%s", line, log)
		}
	}
	if steps[1].Status != store.StepSkipped || steps[2].Status != store.StepSkipped {
		t.Errorf("steps Kunci master and Replika mengejar are %s and %s, want skipped", steps[1].Status, steps[2].Status)
	}
}

// TestPromoteRetryUnknownClaimSafe (Review Focus 5): a claim state that
// cannot be read is never "not claimed". The step fails with the call's own
// retryable error, the master is not asked to lock, and nothing is sent to
// the candidate; the lock record keeps refusing Ulangi as before.
func TestPromoteRetryUnknownClaimSafe(t *testing.T) {
	g, id := plantClaimedJob(t)
	e := g.e
	g.m.fail("mysql.status", "tidak terbaca")
	if err := e.r.Retry(id, JobAck{Confirmed: true}); !errors.Is(err, ErrPromoteLockStands) {
		t.Fatalf("Retry with the claim unreadable = %v, want the lock's refusal (T12b)", err)
	}
	if st := e.r.OldMasterClaim(context.Background(), g.m.id); st.Known || st.Claimed {
		t.Fatalf("OldMasterClaim of an unreadable status = %+v, want unknown", st)
	}
	// The step itself: the old master's read fails, so it fails before it
	// sends anything.
	j, _, err := e.st.GetJob(id)
	if err != nil {
		t.Fatal(err)
	}
	jr := &jobRun{r: e.r, job: j, st: e.storedState(id)}
	if _, err := jr.promoteNewMaster(context.Background(), false); err == nil {
		t.Fatal("promoteNewMaster over an unreadable claim succeeded")
	}
	if n := g.c.count("mysql.promote"); n != 0 {
		t.Errorf("mysql.promote sent %d times over an unreadable claim", n)
	}
	if n := g.m.count("mysql.lockForPromote"); n != 0 {
		t.Errorf("the master was asked to lock %d times over an unreadable claim", n)
	}
	// The relock of a catch-up whose lock ran out reads the claim too.
	jr2 := &jobRun{r: e.r, job: j, st: e.storedState(id)}
	if _, err := jr2.relock(context.Background()); err == nil {
		t.Fatal("relock over an unreadable claim succeeded")
	}
	if n := g.m.count("mysql.lockForPromote"); n != 0 {
		t.Errorf("relock asked the master to lock %d times over an unreadable claim", n)
	}
}

// TestPromoteRetryNilClaimAsToday: with the field nil (this agent until the
// claim rule is on, and older agents) the panel behaves as today: Ulangi of a
// job whose lock record stands is refused (T12b) and the page's refusal is
// the same; the claim read is "not claimed".
func TestPromoteRetryNilClaimAsToday(t *testing.T) {
	g, id := plantClaimedJob(t)
	e := g.e
	g.m.reply("mysql.status", lockedStatus(nil, ""))
	if st := e.r.OldMasterClaim(context.Background(), g.m.id); !st.Known || st.Claimed {
		t.Fatalf("OldMasterClaim with the field nil = %+v, want known and not claimed", st)
	}
	if why := e.r.RetryRefused(id); !strings.Contains(why, "Buka kunci promote") {
		t.Fatalf("RetryRefused with the field nil = %q, want T12b", why)
	}
	if err := e.r.Retry(id, JobAck{Confirmed: true}); !errors.Is(err, ErrPromoteLockStands) {
		t.Fatalf("Retry with the field nil = %v, want ErrPromoteLockStands", err)
	}
	// false is as nil.
	g.m.reply("mysql.status", lockedStatus(boolp(false), ""))
	if err := e.r.Retry(id, JobAck{Confirmed: true}); !errors.Is(err, ErrPromoteLockStands) {
		t.Fatalf("Retry with the field false = %v, want ErrPromoteLockStands", err)
	}
	if n := g.c.count("mysql.promote") + g.m.count("mysql.lockForPromote"); n != 0 {
		t.Errorf("a refused Ulangi sent %d commands", n)
	}
}

// TestP403P420VerbatimAndNoCandidateAddress: P403 and P420 are the spec's
// words, and neither names the candidate's address nor a replica page (C3,
// Mn3).
func TestP403P420VerbatimAndNoCandidateAddress(t *testing.T) {
	p403 := textClaimedBox("db-master", true)
	for _, want := range []string{
		`Master lama db-master tetap terkunci dan aman (tidak bisa ditulis). Kunci sewa promote-nya sudah dilepas (diklaim, sambungan pemegangnya terputus, atau agent atau MySQL di sana menyala ulang), jadi panel tidak bisa membuka kunci itu lagi.`,
		`Untuk menuntaskan promote: tekan "Ulangi dari tahap ini" di halaman pekerjaan ini; bila kandidat menolak, pakai jalan pembatalan.`,
		`Untuk membatalkan promote: di master lama jalankan sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu. Jangan memakai alamat kandidat dari panel untuk pemeriksaan itu.`,
	} {
		if !strings.Contains(p403, want) {
			t.Errorf("P403 lacks %q:\n%s", want, p403)
		}
	}
	p420 := textLockKeptClaimed("db-master", "sesi sewa terputus pada 10:00:00")
	if !strings.HasPrefix(p420, `Master db-master tetap dikunci dan aplikasi belum bisa menulis: kunci sewa promote-nya sudah dilepas (sesi sewa terputus pada 10:00:00), jadi kandidat promote mungkin sudah membuka tulis`) ||
		!strings.HasSuffix(p420, `Jangan Resync kandidat selama master masih terkunci.`) {
		t.Errorf("P420 = %s", p420)
	}
	for _, text := range []string{p403, p420} {
		for _, bad := range []string{"halaman replika", "10.0.0.2", "Buka kunci promote", "Buka kunci master"} {
			if strings.Contains(text, bad) {
				t.Errorf("a claimed-lock text contains %q:\n%s", bad, text)
			}
		}
	}
}

// TestUndoRefusedWhileClaimedFinishesByUlangi (Review Focus 4, panel side):
// a promote that fails after the lock was claimed (the undo's unlock is
// refused, P400) ends failed with its lock record standing; the job's Ulangi
// is not refused for the record and finishes the promote without a second
// lock and without a lock deadline.
func TestUndoRefusedWhileClaimedFinishesByUlangi(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	g.c.fail("mysql.waitSynced", "replikasi kandidat berhenti")
	g.m.fail("mysql.unlockPromote", "kunci sewa promote sudah dilepas; master ini tidak membuka dirinya sendiri (P400)")
	g.m.reply("mysql.status", lockedStatus(boolp(true), "agent menyala ulang pada 10:00:00"))
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	e.waitJob(id, store.JobFailed)
	// The master now reads locked, both flags ON.
	g.h.set(g.m.id, lockedMasterView())
	if !e.r.UnlockLockOffered(id) {
		t.Fatal("the record of the failed job does not stand")
	}
	if cs := e.r.OldMasterClaim(context.Background(), g.m.id); !cs.Claimed || cs.Why != "agent menyala ulang pada 10:00:00" {
		t.Fatalf("OldMasterClaim = %+v", cs)
	}
	if why := e.r.RetryRefused(id); why != "" {
		t.Fatalf("RetryRefused = %q, want none while the lock is claimed", why)
	}
	g.c.reply("mysql.waitSynced", proto.WaitSyncedResult{Synced: true, Executed: masterGTID,
		Status: proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes"}})
	lockedBefore := g.m.count("mysql.lockForPromote")
	if err := e.r.Retry(id, JobAck{Confirmed: true}); err != nil {
		t.Fatalf("Retry of a claimed lock: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
	if n := g.m.count("mysql.lockForPromote"); n != lockedBefore {
		t.Errorf("Ulangi asked the master to lock again (%d -> %d)", lockedBefore, n)
	}
	var pp proto.PromoteParams
	g.c.params("mysql.promote", &pp)
	if pp.LockDeadline != nil || pp.LockRemainingSec != nil {
		t.Errorf("mysql.promote carries a lock deadline: %+v", pp)
	}
}

// TestSentPromoteResumesWithoutOldMaster (R262): a promote that was sent is
// not a relock and sends no lock time, so neither Ulangi nor Teruskan reads
// the old master's claim: both go on as today with the old master
// unreachable.
func TestSentPromoteResumesWithoutOldMaster(t *testing.T) {
	t.Run("Ulangi", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		id, _, release := g.sentUnanswered(t, false)
		close(release)
		e.waitFor("agent job ended", func() bool {
			s, ok := g.c.jobs.Status(g.c.lastJob())
			return ok && s.State != "running"
		})
		candStatus(g.c, false, new(false))
		g.c.job("mysql.promote", func(*jobs.Job, json.RawMessage) (any, error) {
			return proto.PromoteResult{GTIDExecuted: masterGTID, ServerUUID: targetUUID, Resumed: true, Mode: proto.PromotePlanned}, nil
		})
		redEverything(t, g)
		g.m.detach()
		before := g.m.count("mysql.status")
		if err := e.r.Retry(id, JobAck{}); err != nil {
			t.Fatalf("Retry with the old master unreachable: %v", err)
		}
		e.waitFor("job past the point", func() bool { return e.storedState(id).PastPoint })
		if n := g.m.count("mysql.status") - before; n != 0 {
			t.Errorf("the old master's status was read %d times by a sent promote's Ulangi", n)
		}
	})
	t.Run("Teruskan", func(t *testing.T) {
		c := newContinueRig(t)
		e := c.e
		c.c.job("mysql.promote", func(j *jobs.Job, raw json.RawMessage) (any, error) {
			return proto.PromoteResult{GTIDExecuted: ownCandidateGTID, ServerUUID: targetUUID, Mode: proto.PromotePlanned}, nil
		})
		// The claim is readable and claimed: it must not change the send.
		// (Teruskan itself needs the old master connected, as today; what
		// matters is that the claim does not change what it sends.)
		c.m.reply("mysql.status", lockedStatus(boolp(true), "x"))
		if err := c.cont(1); err != nil {
			t.Fatalf("ContinueUnsent: %v", err)
		}
		e.waitJob(c.id, store.JobSucceeded)
		var pp proto.PromoteParams
		c.c.params("mysql.promote", &pp)
		if pp.LockRemainingSec == nil || *pp.LockRemainingSec != 0 {
			t.Errorf("Teruskan sent LockRemainingSec %v, want 0 as today", pp.LockRemainingSec)
		}
	})
}

// TestClaimedRetryNotStale (R263): T12 (a confirmation older than 24 h) is
// not applied to a job whose lock the old master reports claimed; with the
// lock not claimed, T12 is as today. An unreadable claim is not claimed.
func TestClaimedRetryNotStale(t *testing.T) {
	old := time.Now().Add(-25 * time.Hour)
	t.Run("claimed", func(t *testing.T) {
		g, id := plantClaimedJob(t)
		g.e.setState(id, func(st *jobState) { st.ConfirmedAt = old })
		if why := g.e.r.RetryRefused(id); why != "" {
			t.Fatalf("RetryRefused of a claimed, old confirmation = %q, want none", why)
		}
		if err := g.e.r.Retry(id, JobAck{Confirmed: true}); err != nil {
			t.Fatalf("Retry of a claimed lock confirmed 25 h ago: %v", err)
		}
		g.e.waitJob(id, store.JobSucceeded)
	})
	t.Run("not claimed", func(t *testing.T) {
		g, id := plantClaimedJob(t)
		g.e.setState(id, func(st *jobState) { st.ConfirmedAt = old })
		g.m.reply("mysql.status", lockedStatus(boolp(false), ""))
		// Both flags OFF past the deadline: the record is gone, T12 is what
		// stops Ulangi.
		g.h.set(g.m.id, healthyView(monitor.StatusHealthy, masterGTID, nil))
		err := g.e.r.Retry(id, JobAck{Confirmed: true})
		if !errors.Is(err, ErrPromoteRetryStale) {
			t.Fatalf("Retry, not claimed, confirmed 25 h ago = %v, want T12", err)
		}
	})
	t.Run("unreadable", func(t *testing.T) {
		g, id := plantClaimedJob(t)
		g.e.setState(id, func(st *jobState) { st.ConfirmedAt = old })
		g.m.fail("mysql.status", "tidak terbaca")
		if err := g.e.r.Retry(id, JobAck{Confirmed: true}); err == nil {
			t.Fatal("Retry with the claim unreadable and a stale confirmation succeeded")
		}
		if n := g.c.count("mysql.promote"); n != 0 {
			t.Errorf("mysql.promote sent %d times", n)
		}
	})
}

// TestCancelAfterClaimShowsP403AndRetry (I4): a Cancel whose lift the old
// master's agent answers with P400 while it reports the lock claimed ends
// the job failed, not canceled (a canceled job offers no Ulangi), and its
// Ulangi finishes the promote without a relock or a lock time.
func TestCancelAfterClaimShowsP403AndRetry(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	open := gatedCatchUp(g)
	t.Cleanup(open)
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	e.waitFor("catch-up", func() bool { return g.c.count("mysql.waitSynced") >= 1 })
	// The agent answers the lift with P400 and reports the lock claimed.
	g.m.fail("mysql.unlockPromote", "kunci promote diklaim")
	g.m.reply("mysql.status", lockedStatus(boolp(true), "sesi sewa terputus"))
	if err := e.r.Cancel(id); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	open()
	j, _ := e.waitJob(id, store.JobFailed)
	e.waitIdle(id)
	if j.Status != store.JobFailed {
		t.Fatalf("job = %s, want failed", j.Status)
	}
	g.h.set(g.m.id, lockedMasterView())
	if why := e.r.RetryRefused(id); why != "" {
		t.Fatalf("RetryRefused after a claimed cancel = %q, want none", why)
	}
	if err := e.r.Retry(id, JobAck{Confirmed: true}); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
	if n := g.m.count("mysql.lockForPromote"); n != 1 {
		t.Errorf("the master was asked to lock %d times, want only the first", n)
	}
	var pp proto.PromoteParams
	g.c.params("mysql.promote", &pp)
	if pp.LockDeadline != nil || pp.LockRemainingSec != nil {
		t.Errorf("mysql.promote carries a lock time: %v %v", pp.LockDeadline, pp.LockRemainingSec)
	}
}

// namesUnlockButton reports whether text names "Buka kunci promote" or "Buka
// kunci master", in any case: the agent refuses both for a claimed lock.
func namesUnlockButton(text string) bool {
	l := strings.ToLower(text)
	return strings.Contains(l, "buka kunci promote") || strings.Contains(l, "buka kunci master")
}

// claimedMasterView is lockedMasterView reporting the promote lock claimed.
func claimedMasterView() monitor.View {
	v := lockedMasterView()
	v.Snap.PromoteLockClaimed, v.Snap.PromoteLockClaimedWhy = true, "sesi sewa terputus pada 2026-12-22 10:00:00 UTC"
	return v
}

// TestClaimedLockTextsNameNoRefusedButton: no text written or shown while the
// old master's lock is claimed sends the operator to a button the agent
// refuses there (T17, T13b, T15, T12c, T15b, T12d).
func TestClaimedLockTextsNameNoRefusedButton(t *testing.T) {
	t.Run("job log of a failed promote", func(t *testing.T) {
		g := newPromoteRig(t)
		g.m.reply("mysql.status", lockedStatus(boolp(true), "x"))
		id, _ := g.keptLock(t)
		log := g.e.jobLog(id)
		want := "Kunci master tidak bisa dibuka (Pesan dari agent db-master (bukan dari panel): " + keptRefusal + "). " +
			"Kunci sewa promote-nya sudah dilepas, jadi master tetap terkunci, juga sesudah tenggat kunci. Tindakan yang tersedia " +
			"ada di halaman pekerjaan ini. Jangan Resync kandidat selama master masih terkunci."
		if namesUnlockButton(log) || !strings.Contains(log, want) {
			t.Fatalf("job log = %s\nwant %s", log, want)
		}
	})
	t.Run("Ulangi of a sent promote that changed nothing", func(t *testing.T) {
		g := newPromoteRig(t)
		id, sent, _ := g.sentUnanswered(t, false)
		g.m.reply("mysql.status", lockedStatus(boolp(true), "x"))
		g.h.set(g.m.id, claimedMasterView())
		g.e.r.now = func() time.Time { return sent.Add(promoteUnansweredBound) }
		err := g.e.r.Retry(id, JobAck{})
		sentRefusal(t, err, PromoteSentOverPlanned, err.Error())
		j, _, gerr := g.e.st.GetJob(id)
		if gerr != nil {
			t.Fatal(gerr)
		}
		if namesUnlockButton(err.Error()) || namesUnlockButton(j.Error) {
			t.Fatalf("Ulangi = %v\njob error %q", err, j.Error)
		}
	})
	t.Run("refusals of an emergency, a load and a new planned promote", func(t *testing.T) {
		g := newPromoteRig(t)
		g.failedOwnPromote(t, masterGTID, keptRefusal)
		id := g.jobForBox
		if box, known := g.e.r.unsentBoxState(id); box || !known {
			t.Fatalf("state = %v, %v; want known, not the box", box, known)
		}
		g.h.set(g.m.id, claimedMasterView())
		emergency := g.e.r.refuseWhileLockMayStand(g.m.id, verbEmergency)
		if emergency == nil || namesUnlockButton(emergency.Error()) || strings.Contains(emergency.Error(), "membuka kunci itu sendiri") ||
			!strings.Contains(emergency.Error(), "Sebelum itu, buka pekerjaan promote terencana "+id+": tindakan yang tersedia ada di sana.") {
			t.Errorf("emergency refusal = %v", emergency)
		}
		for _, boxed := range []bool{false, true} {
			g.e.r.noteUnsentBox(id, boxed)
			load, planned := g.lockStandsEndings(t)
			for _, got := range []string{load, planned} {
				if namesUnlockButton(got) || !strings.HasSuffix(got, fmt.Sprintf(wantP256, id)) {
					t.Errorf("box %v: refusal = %s", boxed, got)
				}
			}
		}
	})
	t.Run("a new planned promote with no lock record", func(t *testing.T) {
		g := newPromoteRig(t)
		g.h.set(g.m.id, claimedMasterView())
		err := g.e.r.refusePlannedWhileLockStands(g.m.id)
		if err == nil || namesUnlockButton(err.Error()) || !strings.Contains(err.Error(), "sudo dbpanel agent unlock-master") {
			t.Errorf("planned refusal = %v", err)
		}
	})
}

// TestOldMasterClaimSharesOneRead (S2-3): pages opened together make one
// mysql.status between them and all get its answer; a caller that leaves does
// not end it, and the job's own read is made on its own.
func TestOldMasterClaimSharesOneRead(t *testing.T) {
	g, id := plantClaimedJob(t)
	e := g.e
	claimed := true
	g.m.mu.Lock()
	g.m.abandonOnCancel = true // as a real connection
	g.m.mu.Unlock()
	release, asked := make(chan struct{}), make(chan struct{}, 32)
	g.m.on("mysql.status", func(json.RawMessage) (any, error) {
		asked <- struct{}{}
		<-release
		return lockedStatus(&claimed, "agent menyala ulang pada 10:00:00"), nil
	})
	before := g.m.count("mysql.status")
	ctx, leave := context.WithCancel(context.Background())
	first := make(chan ClaimState, 1)
	go func() { first <- e.r.OldMasterClaim(ctx, g.m.id) }()
	<-asked
	leave()
	if cs := <-first; cs.Known {
		t.Fatalf("a caller that left got %+v", cs)
	}
	answers := make(chan ClaimState, 8)
	for range 8 {
		go func() { answers <- e.r.OldMasterClaim(context.Background(), g.m.id) }()
	}
	job := make(chan bool, 1)
	go func() {
		j, _, err := e.st.GetJob(id)
		if err != nil {
			t.Error(err)
		}
		jr := &jobRun{r: e.r, job: j, st: e.storedState(id)}
		c, known := jr.oldMasterClaimed(context.Background())
		job <- c && known
	}()
	<-asked // the job's own
	time.Sleep(50 * time.Millisecond)
	if n := g.m.count("mysql.status") - before; n != 2 {
		t.Errorf("%d reads in flight, want one for the pages and the job's own", n)
	}
	close(release)
	for range 8 {
		if cs := <-answers; !cs.Known || !cs.Claimed {
			t.Errorf("a waiting page got %+v", cs)
		}
	}
	if !<-job {
		t.Error("the job's own read gave no claim")
	}
	if cs := e.r.OldMasterClaim(context.Background(), g.m.id); !cs.Claimed {
		t.Errorf("a read after the shared one = %+v", cs)
	}
	if n := g.m.count("mysql.status") - before; n != 3 {
		t.Errorf("%d reads, want a new one after the shared one ended", n)
	}
}
