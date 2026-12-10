package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Task D17: "Batalkan promote", "Kunci kembali" on the candidate of a sent
// promote, and the refusal texts of loads onto such a candidate. The texts
// are written out here, letter for letter, not taken from the code.

// lastReadOnly is the last mysql.setReadOnly parameter fa received.
func lastReadOnly(t *testing.T, fa *fakeAgent) (proto.ReadOnlyParams, bool) {
	t.Helper()
	if fa.count("mysql.setReadOnly") == 0 {
		return proto.ReadOnlyParams{}, false
	}
	var ro proto.ReadOnlyParams
	fa.params("mysql.setReadOnly", &ro)
	return ro, true
}

// TestRelockOnHalfLockedSentCandidateAccepted (U15): the candidate reads
// read_only ON with super_read_only OFF (the state the agent's refusal
// textPromoteAppsLocked sends the operator out of through "Kunci kembali"):
// the panel accepts the relock and sends it, with the promote's old master
// untouched. Stays green after the change.
func TestRelockOnHalfLockedSentCandidateAccepted(t *testing.T) {
	s := newSentRig(t, false)
	s.reads(reads{masterRO: true, masterSRO: true, candReq: no(), candProved: yes()})
	s.c.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID, ReadOnly: true,
		SuperReadOnly: false, TLSAvailable: true, PromoteRequest: no(), OpenProved: yes()})
	s.c.reply("mysql.setReadOnly", nil)
	mc := s.m.mark()
	if err := s.e.r.Relock(context.Background(), s.c.id); err != nil {
		t.Fatalf("Relock refused: %v", err)
	}
	if ro, ok := lastReadOnly(t, s.c); !ok || !ro.On {
		t.Fatalf("setReadOnly sent to the candidate = %+v, %v; want on", ro, ok)
	}
	for _, cmd := range s.m.cmds(mc) {
		if cmd == "mysql.setReadOnly" || cmd == "mysql.unlockPromote" {
			t.Fatalf("the old master got %s from a relock of the candidate", cmd)
		}
	}
}

// ---- "Batalkan promote" (CancelSent) ---------------------------------------

const (
	// P146, the job log line: the operator, the candidate, the master, the candidate.
	wantP146Fmt = `Promote ini dibatalkan atas pilihan %s: kandidat %s dikunci lagi dan ditahan. Master tetap %s. Langkah berikutnya untuk %s ada di halaman replikanya.`
	// P281: the state the box showed is gone.
	wantP281 = `Keadaan yang ditunjukkan kotak ini tidak terbaca atau sudah berubah, jadi promote ini tidak dibatalkan dan tidak ada yang diubah. Muat ulang halaman pekerjaan ini: tindakan yang tersedia ada di sana.`
	// P283: the hold was not answered.
	wantP283 = `Agent kandidat cand tidak memberi jawaban yang bisa dipakai, jadi panel tidak tahu apakah server itu sudah dikunci dan ditahan. Promote ini belum dibatalkan dan tidak diteruskan, dan master db-master tidak disentuh. Bila kandidat itu terbaca terkunci dan ditahan, tekan "Ulangi dari tahap ini": promote ini lalu diakhiri sebagai dibatalkan. Bila ia masih bisa ditulis, kotak di halaman ini tampil lagi dan pilihannya masih berlaku.`
)

// cancelRig is a sent promote (planned) whose box offers "Batalkan promote":
// the master reads writable with no promote lock standing, the candidate is
// the replica of a master that holds ten transactions more (P143a).
func cancelRig(t *testing.T) *sentRig {
	t.Helper()
	s := newSentRig(t, false)
	s.reads(reads{masterGTID: extraGTID, masterRO: false, candProved: yes(), candReq: no(), lock: no()})
	s.c.reply("mysql.holdCandidate", proto.HoldCandidateResult{ReadOnly: true, SuperReadOnly: true, GTIDExecuted: masterGTID,
		HeldSince: time.Now().Unix()})
	if v := s.box(); v.Box != "P143" || !v.Cancel {
		t.Fatalf("box %+v: no Batalkan promote offered", v)
	}
	return s
}

// onlyStatus fails when fa received anything but mysql.status since mark.
func onlyStatus(t *testing.T, fa *fakeAgent, mark int) {
	t.Helper()
	for _, cmd := range fa.cmds(mark) {
		if cmd != "mysql.status" {
			t.Fatalf("%s got %s", fa.name, cmd)
		}
	}
}

// jobLogText is every log line of job id, joined.
func jobLogText(t *testing.T, s *sentRig) string {
	t.Helper()
	lines, err := s.e.st.JobLog(s.id, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l.Message + "\n")
	}
	return b.String()
}

// TestCancelSentRecordsNotSentAndLogsP146: the hold is answered with both
// flags ON: the job and its promotion fail, recorded "not sent", the box
// evidence and the choice are gone, the log has P146, a new promote of the
// topology is not refused as unfinished and the candidate's loads are no
// longer held back.
func TestCancelSentRecordsNotSentAndLogsP146(t *testing.T) {
	s := cancelRig(t)
	s.evidence()
	s.e.setState(s.id, func(st *jobState) { st.ContinueChosen = true })
	if err := s.e.r.CancelSent(context.Background(), s.id, "admin"); err != nil {
		t.Fatalf("CancelSent: %v", err)
	}
	j, st := s.job()
	if j.Status != store.JobFailed || st.PromoteSent || st.ContinueChosen || st.CancelChosen || st.OldMasterOpenedAt != nil {
		t.Fatalf("job = %s %+v, want failed, not sent, no evidence and no choice", j.Status, st)
	}
	if p := s.promotion(); p.Status != promotionFailed {
		t.Fatalf("promotion = %s, want failed", p.Status)
	}
	want := fmt.Sprintf(wantP146Fmt, "admin", "cand", "db-master", "cand")
	if !strings.Contains(jobLogText(t, s), want) {
		t.Fatalf("job log lacks P146:\n%s", jobLogText(t, s))
	}
	if j.Error != want {
		t.Fatalf("job error = %q, want P146", j.Error)
	}
	if s.c.count("mysql.holdCandidate") != 1 {
		t.Fatalf("holdCandidate sent %d times", s.c.count("mysql.holdCandidate"))
	}
	// Nothing holds the topology or the candidate back any more.
	s.e.r.startMu.Lock()
	err := s.e.r.refuseCandidateLoad(s.c.id, "Resync ulang")
	s.e.r.startMu.Unlock()
	if err != nil {
		t.Fatalf("refuseCandidateLoad after the cancel = %v", err)
	}
	if v := s.box(); v.Show {
		t.Fatalf("a box after the cancel: %+v", v)
	}
	// A new promote of the topology is not refused as an unfinished one.
	_, err = s.e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: s.m.id, CandidateServerID: s.b.id})
	if err != nil && strings.Contains(err.Error(), "belum tuntas") {
		t.Fatalf("a new promote after the cancel is refused as unfinished: %v", err)
	}
}

// TestCancelSentMarksLockRecordGone: the box offered "Batalkan promote" only
// because the old master's agent reported no promote lock standing. After the
// cancel the job's lock record must not stand any more: a record that stood
// would make the candidate's page say the master is still locked by the
// promote (P134b) and the failed job offer "Buka kunci promote" on a master
// that is open (found end to end).
func TestCancelSentMarksLockRecordGone(t *testing.T) {
	s := cancelRig(t)
	s.e.setState(s.id, func(st *jobState) { st.LockTried = true })
	if recs, err := s.e.r.LockRecords(s.m.id); err != nil || len(recs) != 1 {
		t.Fatalf("lock records before the cancel = %+v, %v; want the promote's record", recs, err)
	}
	if err := s.e.r.CancelSent(context.Background(), s.id, "admin"); err != nil {
		t.Fatalf("CancelSent: %v", err)
	}
	if _, st := s.job(); !st.LockUnlocked {
		t.Fatalf("job state after the cancel = %+v; want the lock record settled", st)
	}
	if recs, err := s.e.r.LockRecords(s.m.id); err != nil || len(recs) != 0 {
		t.Fatalf("lock records after the cancel = %+v, %v; want none", recs, err)
	}
}

// TestCancelSentRereadsInSameRequest: the box is read again in the request.
// Nothing is sent to the candidate (not even the hold) when the old master
// can no longer be written, is quarantined, or the candidate's pin is not
// replica; a pin that is no replica shows P196.
func TestCancelSentRereadsInSameRequest(t *testing.T) {
	ctx := context.Background()
	t.Run("old master no longer writable", func(t *testing.T) {
		s := cancelRig(t)
		s.reads(reads{masterGTID: extraGTID, masterRO: true, masterSRO: true, candProved: yes(), candReq: no(), lock: no()})
		cc := s.c.mark()
		sentRefusal(t, s.e.r.CancelSent(ctx, s.id, "admin"), PromoteSentCancelChanged, wantP281)
		if s.c.count("mysql.holdCandidate") != 0 {
			t.Fatal("the hold was sent")
		}
		onlyStatus(t, s.c, cc)
	})
	t.Run("old master quarantined", func(t *testing.T) {
		s := cancelRig(t)
		s.pin(s.m, "quarantined", "10.0.0.2:3306", "")
		sentRefusal(t, s.e.r.CancelSent(ctx, s.id, "admin"), PromoteSentCancelChanged, wantP281)
		if s.c.count("mysql.holdCandidate") != 0 {
			t.Fatal("the hold was sent")
		}
	})
	t.Run("candidate pinned master", func(t *testing.T) {
		s := cancelRig(t)
		s.pin(s.c, "master", "", "")
		sentRefusal(t, s.e.r.CancelSent(ctx, s.id, "admin"), PromoteSentCancelChanged, wantP281)
		if s.c.count("mysql.holdCandidate") != 0 {
			t.Fatal("the hold was sent")
		}
	})
	for _, c := range []struct{ name, role, pinErr string }{{"unassigned", "unassigned", ""}, {"quarantined", "quarantined", ""}, {"unreadable", "replica", "berkas rusak"}} {
		t.Run("candidate pin "+c.name, func(t *testing.T) {
			s := cancelRig(t)
			s.pin(s.c, c.role, "", c.pinErr)
			sentRefusal(t, s.e.r.CancelSent(ctx, s.id, "admin"), PromoteSentCancelChanged, wantP281)
			if s.c.count("mysql.holdCandidate") != 0 {
				t.Fatal("the hold was sent")
			}
			v := s.box()
			if !v.Show || v.Cancel || !strings.Contains(v.Text, "Tidak ada tindakan yang ditawarkan di sini") {
				t.Fatalf("the page after the refusal = %+v, want P196", v)
			}
		})
	}
	t.Run("no live report: the agent decides", func(t *testing.T) {
		s := cancelRig(t)
		s.c.fail("mysql.holdCandidate", "server ini dipin quarantined")
		err := s.e.r.CancelSent(ctx, s.id, "admin")
		ce, ok := errors.AsType[*PromoteCancelError](err)
		if !ok || ce.Code != PromoteCancelHoldRefused {
			t.Fatalf("CancelSent = %v, want the agent's refusal", err)
		}
		if s.c.count("mysql.holdCandidate") != 1 {
			t.Fatalf("holdCandidate sent %d times, want 1", s.c.count("mysql.holdCandidate"))
		}
	})
	t.Run("not a sent promote", func(t *testing.T) {
		g := newPromoteRig(t)
		id, err := g.e.r.StartPromote(ctx, PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
		if err != nil {
			t.Fatal(err)
		}
		g.e.waitJob(id, store.JobSucceeded)
		sentRefusal(t, g.e.r.CancelSent(ctx, id, "admin"), PromoteSentCancelChanged, wantP281)
		if g.c.count("mysql.holdCandidate") != 0 {
			t.Fatal("the hold was sent")
		}
	})
}

// TestCancelSentNotSentWhenLockStandingAtReread (Review Focus 2): the box
// was drawn with no promote lock standing; between the render and the
// press the old master's agent reports a standing lock (true), or nothing
// (nil): the hold is not sent and the page shows P143w.
func TestCancelSentNotSentWhenLockStandingAtReread(t *testing.T) {
	for _, c := range []struct {
		name string
		lock *bool
		want string
	}{{"standing", yes(), wantW1}, {"not reported", nil, wantW2}} {
		t.Run(c.name, func(t *testing.T) {
			s := cancelRig(t)
			s.reads(reads{masterGTID: extraGTID, candProved: yes(), candReq: no(), lock: c.lock})
			mc, cc := s.m.mark(), s.c.mark()
			sentRefusal(t, s.e.r.CancelSent(context.Background(), s.id, "admin"), PromoteSentCancelChanged, wantP281)
			if s.c.count("mysql.holdCandidate") != 0 {
				t.Fatal("mysql.holdCandidate was sent")
			}
			onlyStatus(t, s.c, cc)
			onlyStatus(t, s.m, mc)
			v := s.box()
			if v.Cancel || !strings.Contains(v.Text+" ", c.want) {
				t.Fatalf("the page after the refusal = %+v, want P143w", v)
			}
		})
	}
}

// TestCancelSentNeverUsesReusedView (carried from R169): a view of the box
// that SentBox reuses says "Batalkan promote" is offered; the fresh read of
// the request says the lock stands: nothing is sent.
func TestCancelSentNeverUsesReusedView(t *testing.T) {
	s := cancelRig(t)
	s.e.r.sentReuse = time.Minute
	s.e.r.sentCalls = nil
	if v := s.box(); !v.Cancel {
		t.Fatalf("box %+v", v)
	}
	s.reads(reads{masterGTID: extraGTID, candProved: yes(), candReq: no(), lock: yes()})
	if v := s.box(); !v.Cancel {
		t.Fatal("the reused view changed: the test does not show a reused view")
	}
	sentRefusal(t, s.e.r.CancelSent(context.Background(), s.id, "admin"), PromoteSentCancelChanged, wantP281)
	if s.c.count("mysql.holdCandidate") != 0 {
		t.Fatal("mysql.holdCandidate was sent on a reused view")
	}
}

// TestCancelSentSendsNothingToOldMaster: in every branch (done, refused,
// unanswered, box gone) the old master's agent receives mysql.status reads
// and nothing else.
func TestCancelSentSendsNothingToOldMaster(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name  string
		setup func(s *sentRig)
	}{
		{"done", func(s *sentRig) {}},
		{"refused", func(s *sentRig) { s.c.fail("mysql.holdCandidate", "ditolak") }},
		{"unanswered", func(s *sentRig) { s.c.silence("mysql.holdCandidate") }},
		{"box gone", func(s *sentRig) { s.reads(reads{masterRO: true, masterSRO: true, candReq: no()}) }},
		{"old agent", func(s *sentRig) { s.c.oldAgent("mysql.holdCandidate") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := cancelRig(t)
			s.e.r.unlockTimeout = 300 * time.Millisecond
			c.setup(s)
			mc := s.m.mark()
			_ = s.e.r.CancelSent(ctx, s.id, "admin")
			onlyStatus(t, s.m, mc)
		})
	}
}

// TestCancelSentRefusedByAgentChangesNothing: the candidate's agent refuses
// the hold (P154, P130): its words reach the page, labelled, one line and
// bounded; the job, the promotion and the box stay as they were.
func TestCancelSentRefusedByAgentChangesNothing(t *testing.T) {
	s := cancelRig(t)
	long := strings.Repeat("sangat panjang ", 400)
	s.c.fail("mysql.holdCandidate", "server ini tidak ditahan: promote berjalan\n<script>alert(1)</script>\x1b[31m"+long)
	j0, _ := s.job()
	err := s.e.r.CancelSent(context.Background(), s.id, "admin")
	ce, ok := errors.AsType[*PromoteCancelError](err)
	if !ok || ce.Code != PromoteCancelHoldRefused {
		t.Fatalf("CancelSent = %v, want an agent refusal", err)
	}
	text := err.Error()
	if !strings.HasPrefix(text, "Pesan dari agent cand (bukan dari panel): server ini tidak ditahan: promote berjalan") {
		t.Fatalf("the refusal is not the agent's labelled words: %q", text)
	}
	if strings.ContainsAny(text, "\n\x1b") || len(text) > maxLogLine+600 {
		t.Fatalf("the agent's words are not one bounded line (%d bytes): %q", len(text), text)
	}
	if !strings.Contains(text, "tidak ada yang diubah") {
		t.Fatalf("the refusal does not say nothing changed: %q", text)
	}
	if j1, st := s.job(); j1.ParamsJSON != j0.ParamsJSON || j1.Status != store.JobPartial || st.CancelChosen {
		t.Fatalf("the job changed: %s %s", j1.Status, j1.ParamsJSON)
	}
	if p := s.promotion(); p.Status != promotionPartial {
		t.Fatalf("promotion = %s", p.Status)
	}
	if v := s.box(); !v.Cancel {
		t.Fatal("the box is gone after a refusal")
	}
	// The same refusal after a hold that was not answered says so (P130).
	s.e.setState(s.id, func(st *jobState) { st.CancelChosen, st.CancelBy = true, "admin" })
	err = s.e.r.CancelSent(context.Background(), s.id, "admin")
	if ce, ok := errors.AsType[*PromoteCancelError](err); !ok || !ce.AfterUnanswered ||
		!strings.Contains(err.Error(), "tidak dijawab dan mungkin masih berjalan") {
		t.Fatalf("CancelSent after an unanswered hold = %v", err)
	}
}

// TestCancelSentUnansweredConcludesNothing: the hold is not answered:
// CancelChosen is stored, mysql.promote is not sent and the job is not failed.
func TestCancelSentUnansweredConcludesNothing(t *testing.T) {
	s := cancelRig(t)
	s.e.r.unlockTimeout = 300 * time.Millisecond
	s.c.silence("mysql.holdCandidate")
	sent := s.c.count("mysql.promote")
	err := s.e.r.CancelSent(context.Background(), s.id, "admin")
	ce, ok := errors.AsType[*PromoteCancelError](err)
	if !ok || ce.Code != PromoteCancelHoldUnanswered || err.Error() != wantP283 {
		t.Fatalf("CancelSent = %v\nwant %q", err, wantP283)
	}
	j, st := s.job()
	if !st.CancelChosen || st.CancelBy != "admin" || !st.PromoteSent || j.Status != store.JobPartial {
		t.Fatalf("job = %s %+v, want partial, sent, CancelChosen", j.Status, st)
	}
	if n := s.c.count("mysql.promote"); n != sent {
		t.Fatalf("mysql.promote sent %d times, want %d", n, sent)
	}
	if p := s.promotion(); p.Status != promotionPartial {
		t.Fatalf("promotion = %s", p.Status)
	}
	// The candidate still reads writable: the box is shown again.
	if v := s.box(); !v.Cancel {
		t.Fatalf("the box after an unanswered hold: %+v", v)
	}
}

// TestCancelChosenFinishedWhenCandidateReadsHeld: after an unanswered hold
// the candidate reads both flags ON holding the hold record: Ulangi ends the
// job as cancelled (P146), not as P186, and without CancelChosen it is P186.
func TestCancelChosenFinishedWhenCandidateReadsHeld(t *testing.T) {
	for _, chosen := range []bool{true, false} {
		t.Run(fmt.Sprintf("chosen=%v", chosen), func(t *testing.T) {
			s := cancelRig(t)
			if chosen {
				s.e.setState(s.id, func(st *jobState) { st.CancelChosen, st.CancelBy = true, "admin" })
			}
			s.c.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID, ReadOnly: true,
				SuperReadOnly: true, TLSAvailable: true, PromoteRequest: no(), HeldSince: time.Now().Unix(),
				PromoteOldSource: "10.0.0.1:3306"})
			mc := s.m.mark()
			err := s.e.r.Retry(s.id, JobAck{})
			j, st := s.job()
			if j.Status != store.JobFailed || st.PromoteSent || st.CancelChosen {
				t.Fatalf("after Ulangi: %s %+v (err %v), want failed and not sent", j.Status, st, err)
			}
			want := fmt.Sprintf(wantP146Fmt, "admin", "cand", "db-master", "cand")
			if chosen {
				if j.Error != want || !strings.Contains(jobLogText(t, s), want) {
					t.Fatalf("job error %q, want P146", j.Error)
				}
			} else if j.Error == want || !strings.Contains(j.Error, "Promote") {
				t.Fatalf("job error %q without a cancel choice", j.Error)
			}
			for _, cmd := range s.m.cmds(mc) {
				// A cancel never lifts the lock; Ulangi's own ending does (T13b).
				if chosen && (cmd == "mysql.unlockPromote" || cmd == "mysql.setReadOnly") {
					t.Fatalf("the old master got %s", cmd)
				}
			}
		})
	}
	t.Run("hold record absent", func(t *testing.T) {
		// Both flags ON but no hold: nothing is concluded as a cancel.
		s := cancelRig(t)
		s.e.setState(s.id, func(st *jobState) { st.CancelChosen, st.CancelBy = true, "admin" })
		s.c.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID, ReadOnly: true,
			SuperReadOnly: true, TLSAvailable: true, PromoteRequest: no(), PromoteOldSource: "10.0.0.1:3306"})
		_ = s.e.r.Retry(s.id, JobAck{})
		if j, _ := s.job(); strings.Contains(j.Error, "dibatalkan atas pilihan") {
			t.Fatalf("job error %q: cancelled without a hold", j.Error)
		}
	})
}

// TestCancelChosenReplacedByOtherChoice: "Teruskan promote" after an
// unanswered hold replaces the choice: CancelChosen is gone, ContinueChosen
// stored.
func TestCancelChosenReplacedByOtherChoice(t *testing.T) {
	s := cancelRig(t)
	s.e.setState(s.id, func(st *jobState) { st.CancelChosen, st.CancelBy = true, "admin" })
	hold := s.blockedPromote()
	sent := s.c.count("mysql.promote")
	if err := s.e.r.ContinueSentConsent(context.Background(), s.id, "admin", NoConsent, "P143"); err != nil {
		// P143's evidence is the master's ten transactions: it is a box P143 without a count.
		t.Fatalf("ContinueSent: %v", err)
	}
	s.e.waitFor("mysql.promote sent", func() bool { return s.c.count("mysql.promote") > sent })
	if _, st := s.job(); st.CancelChosen || st.CancelBy != "" || !st.ContinueChosen {
		t.Fatalf("state %+v, want the choice replaced", st)
	}
	close(hold)
	s.e.waitJob(s.id, store.JobSucceeded)
	s.e.waitIdle(s.id)
}

// ---- "Kunci kembali" on the candidate of an unfinished promote -------------

// wantP167 is P167: the promote job.
func wantP167(job string) string {
	return "Server ini kandidat promote " + job + " yang belum tuntas. Menguncinya dari sini bisa berarti tidak ada server " +
		"yang menerima tulisan. Buka pekerjaan promote itu; langkah berikutnya ada di sana."
}

// TestRelockWritableSentCandidateP167 turns the U15 measurement
// TestRelockOnWritableSentCandidateAcceptedToday (the relock was accepted
// there, and with the old master quarantined no server accepted writes):
// the candidate of a sent, unfinished, not superseded promote that reads
// read_only OFF is not locked from the replica page: P167, nothing sent,
// whatever the agent's version.
func TestRelockWritableSentCandidateP167(t *testing.T) {
	for _, c := range []struct {
		name string
		req  *bool // PromoteRequest: nil is an agent of 0.2.0
	}{{"current agent", no()}, {"0.2.0 agent", nil}} {
		t.Run(c.name, func(t *testing.T) {
			s := newSentRig(t, false)
			s.reads(reads{masterRO: true, masterSRO: true, candReq: c.req, candProved: yes()})
			s.c.reply("mysql.setReadOnly", nil)
			cc := s.c.mark()
			err := s.e.r.Relock(context.Background(), s.c.id)
			re, ok := errors.AsType[*RelockRefusedError](err)
			if !ok || re.JobID != s.id || err.Error() != wantP167(s.id) {
				t.Fatalf("Relock = %v, want P167 for %s", err, s.id)
			}
			onlyStatus(t, s.c, cc)
		})
	}
	t.Run("past the point of no return", func(t *testing.T) {
		s := newSentRig(t, false)
		s.reads(reads{masterRO: true, masterSRO: true, candReq: no(), candProved: yes()})
		s.e.setState(s.id, func(st *jobState) { st.PastPoint = true })
		if _, ok := errors.AsType[*RelockRefusedError](s.e.r.Relock(context.Background(), s.c.id)); !ok {
			t.Fatal("a candidate of a promote past the point is relocked from the replica page")
		}
	})
}

// TestRelockHalfLockedOrSupersededAsToday: read_only ON with
// super_read_only OFF, or a superseded promote, keeps the relock as it was:
// the command is sent.
func TestRelockHalfLockedOrSupersededAsToday(t *testing.T) {
	t.Run("half locked", func(t *testing.T) {
		s := newSentRig(t, false)
		s.reads(reads{masterRO: true, masterSRO: true, candReq: no(), candProved: yes()})
		s.c.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID, ReadOnly: true,
			SuperReadOnly: false, TLSAvailable: true, PromoteRequest: no(), OpenProved: yes()})
		s.c.reply("mysql.setReadOnly", nil)
		if err := s.e.r.Relock(context.Background(), s.c.id); err != nil {
			t.Fatalf("Relock = %v", err)
		}
		if ro, ok := lastReadOnly(t, s.c); !ok || !ro.On {
			t.Fatalf("setReadOnly = %+v, %v; want on", ro, ok)
		}
	})
	t.Run("superseded and writable", func(t *testing.T) {
		s := newSentRig(t, false)
		s.reads(reads{masterRO: true, masterSRO: true, candReq: no(), candProved: yes()})
		if _, err := s.e.st.AddPromotion(store.Promotion{TopologyID: s.topo.ID, Mode: proto.PromotePlanned,
			OldMasterServerID: s.m.id, NewMasterServerID: s.b.id, StartedAt: time.Now(), Status: promotionDone}); err != nil {
			t.Fatal(err)
		}
		if s.e.r.Superseded(s.id) == "" {
			t.Fatal("the promote is not superseded")
		}
		s.c.reply("mysql.setReadOnly", nil)
		if err := s.e.r.Relock(context.Background(), s.c.id); err != nil {
			t.Fatalf("Relock = %v", err)
		}
		if ro, ok := lastReadOnly(t, s.c); !ok || !ro.On {
			t.Fatalf("setReadOnly = %+v, %v; want on", ro, ok)
		}
	})
	t.Run("read-only candidate of a sent promote", func(t *testing.T) {
		s := newSentRig(t, false)
		s.reads(reads{masterRO: true, masterSRO: true, candReq: no(), candProved: yes()})
		candStatus(s.c, true, no())
		s.c.reply("mysql.setReadOnly", nil)
		if err := s.e.r.Relock(context.Background(), s.c.id); err != nil {
			t.Fatalf("Relock = %v", err)
		}
	})
}

// ---- Loads onto the candidate (P173, P185) ----------------------------------

// wantP173 is P173 naming the promote job and the load.
func wantP173(job, what string) string {
	return "Server ini kandidat promote (pekerjaan " + job + ") yang sudah dikirim dan belum tuntas, dan mungkin sudah " +
		"menerima tulisan sendiri sebagai master baru. " + what + " ditolak agar tulisan itu tidak hilang. Buka pekerjaan " +
		`itu dan tekan "Ulangi dari tahap ini" sampai pekerjaan itu berhasil atau digagalkan; bila halaman itu ` +
		"menampilkan pilihan, pilih di sana."
}

// wantP185 is P185 naming the superseded promote job and the load.
func wantP185(job, what string) string {
	return "Server ini kandidat promote (pekerjaan " + job + ") yang sudah dikirim dan tidak pernah tuntas, dan mungkin " +
		"sudah menerima tulisan sendiri sebagai master baru. " + what + " ditolak agar tulisan itu tidak hilang. Promote " +
		`itu tidak bisa diulangi lagi. Bila tulisan di server itu memang hendak dibuang: bila ia masih bisa ditulis, tekan ` +
		`"Kunci kembali" di halaman replikanya; lalu jalankan di server itu sudo dbpanel agent set-role quarantined, ` +
		"ulangi " + what + " dari panel, dan setujui di server itu dengan perintah sudo dbpanel agent approve yang " +
		"ditampilkan panel. Bila agent server itu menolak karena server itu masih dipin mengikuti master lama, jalankan " +
		"di server itu perintah sudo dbpanel agent set-source yang disebut penolakan itu, dengan alamat master sekarang, " +
		"lalu ulangi."
}

// supersededCandidateRig is an emergency promote of g's candidate, sent
// and never finished, whose promote a newer promotion supersedes.
func supersededCandidateRig(t *testing.T) (*promoteRig, string) {
	t.Helper()
	g := newPromoteRig(t)
	id, _, _ := g.sentUnanswered(t, true)
	g.oldMasterBack(t)
	if _, err := g.e.st.AddPromotion(store.Promotion{TopologyID: g.topo.ID, Mode: proto.PromotePlanned,
		OldMasterServerID: g.m.id, NewMasterServerID: g.b.id, StartedAt: time.Now(), Status: promotionDone}); err != nil {
		t.Fatal(err)
	}
	if g.e.r.Superseded(id) == "" {
		t.Fatal("the promote is not superseded")
	}
	return g, id
}

// loadRefusal is what a load onto g's candidate answers, with startMu held
// as its callers hold it.
func loadRefusal(g *promoteRig) error {
	g.e.r.startMu.Lock()
	defer g.e.r.startMu.Unlock()
	return g.e.r.refuseCandidateLoad(g.c.id, "Resync ulang")
}

// TestCandidateLoadTexts: P173 for a promote not superseded, P185 for a
// superseded one, word for word.
func TestCandidateLoadTexts(t *testing.T) {
	g := newPromoteRig(t)
	id, _, _ := g.sentUnanswered(t, true)
	err := loadRefusal(g)
	if !errors.Is(err, ErrCandidateLoad) || err.Error() != wantP173(id, "Resync ulang") {
		t.Fatalf("not superseded: %v\nwant %q", err, wantP173(id, "Resync ulang"))
	}
	if !strings.Contains(wantP185(id, "Resync ulang"), "sudo dbpanel agent set-source") {
		t.Fatal("the P185 of this test lacks the set-source sentence")
	}
	sg, sid := supersededCandidateRig(t)
	err = loadRefusal(sg)
	if !errors.Is(err, ErrCandidateLoad) || err.Error() != wantP185(sid, "Resync ulang") {
		t.Fatalf("superseded: %v\nwant %q", err, wantP185(sid, "Resync ulang"))
	}
}

// pinReport sets the candidate's live report: its pin and pin error.
func (g *promoteRig) pinReport(role, pinErr string) {
	v := replicaView(masterGTID, masterGTID)
	v.Snap.RolePin, v.Snap.PinError = role, pinErr
	g.h.set(g.c.id, v)
}

// TestSupersededCandidateLoadPassesWhenPinQuarantined: a superseded
// promote's candidate whose live report reads the pin quarantined is let
// through (the agent then asks root); a replica pin, an unreadable pin, a
// report that is not live and an agent that is gone get P185.
func TestSupersededCandidateLoadPassesWhenPinQuarantined(t *testing.T) {
	g, id := supersededCandidateRig(t)
	g.pinReport("quarantined", "")
	if err := loadRefusal(g); err != nil {
		t.Fatalf("a quarantined candidate of a superseded promote: %v", err)
	}
	for _, c := range []struct{ name, role, pinErr string }{
		{"replica", "replica", ""}, {"unassigned", "unassigned", ""}, {"pin unreadable", "quarantined", "berkas rusak"}, {"no pin", "", ""},
	} {
		g.pinReport(c.role, c.pinErr)
		if err := loadRefusal(g); err == nil || err.Error() != wantP185(id, "Resync ulang") {
			t.Fatalf("%s: %v, want P185", c.name, err)
		}
	}
	// Quarantined, but the agent is disconnected: the report is not live.
	g.pinReport("quarantined", "")
	g.c.detach()
	if err := loadRefusal(g); err == nil || err.Error() != wantP185(id, "Resync ulang") {
		t.Fatalf("agent disconnected: %v, want P185", err)
	}
	g.c.attach()
	// A report older than the Monitor's bound is not live either.
	v := replicaView(masterGTID, masterGTID)
	v.Snap.RolePin = "quarantined"
	v.ReceivedAt = time.Now().Add(-24 * time.Hour)
	g.h.set(g.c.id, v)
	if err := loadRefusal(g); err == nil || err.Error() != wantP185(id, "Resync ulang") {
		t.Fatalf("stale report: %v, want P185", err)
	}
}

// TestUnsupersededCandidateLoadNoPinException: a promote that is not
// superseded is held whatever the pin reads: P173.
func TestUnsupersededCandidateLoadNoPinException(t *testing.T) {
	g := newPromoteRig(t)
	id, _, _ := g.sentUnanswered(t, true)
	g.oldMasterBack(t)
	g.pinReport("quarantined", "")
	if err := loadRefusal(g); err == nil || err.Error() != wantP173(id, "Resync ulang") {
		t.Fatalf("not superseded, pin quarantined: %v, want P173", err)
	}
}
