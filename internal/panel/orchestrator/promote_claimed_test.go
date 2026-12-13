package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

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
	p403 := textClaimedBox("db-master")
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
