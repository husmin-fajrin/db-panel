package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/hub"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The decision box of a planned promote that was not sent while its master
// stays locked beside a candidate holding transactions of its own (design
// item 5), and "Buka master": the operator's choice to open the master and
// leave those transactions on the candidate. The agents enforce it (the
// candidate's agent holds the server and answers its set; the master's
// agent opens only for exactly that set); the panel reads, asks for the
// operator's password, the token and the tick, and never picks the set
// from anywhere but the hold command's answer.

// Texts of the box and of "Buka master".
const (
	// textBoxLead is P149 (D28): the master, the candidate, the count and
	// the evidence sentence.
	textBoxLead = "Master %s tetap terkunci: kandidat %s memuat %d transaksi yang tidak ada di master. " +
		"Panel tidak memilih sendiri dan tidak mengubah apa pun. %s"
	// textBoxHasAll is P149a (D28a); %s is the candidate, twice.
	textBoxHasAll = `%s sudah memuat semua isi master: "Teruskan promote" tidak meninggalkan data; ` +
		`"Buka master" meninggalkan transaksi itu di %s.`
	// textBoxHasNotAll is P149b (D28b); %s is the candidate, twice.
	textBoxHasNotAll = `%s belum memuat semua isi master, jadi promote ke sana belum bisa dituntaskan. ` +
		`"Buka master" meninggalkan transaksi itu di %s. Bila transaksi itu mungkin diperlukan, hubungi ` +
		`administrator MySQL sebelum memilih.`
	// textOpenButton is the button of P150 (D29): the master, the candidate.
	textOpenButton = "Buka master %s; tinggalkan transaksi %s"
	// textOpenConfirm is the dialog of P150: the master, the count, the
	// candidate three times.
	textOpenConfirm = "Buka master %s lagi? Aplikasi bisa menulis ke sana lagi. %d transaksi yang hanya ada di %s " +
		"tidak ikut ke master: tetap tersimpan di %s sampai server itu di-Resync. Sesudah master dibuka, promote " +
		"ke %s tidak bisa lagi dituntaskan, dan replikasinya ditahan."
	// textOpenTick is the tick of P150: the count.
	textOpenTick = "Saya mengerti %d transaksi itu tidak ada di master."
	// textOpenedLog is P152 (D31), the job log line when "Buka master" worked:
	// the master, the operator, the count, the candidate three times.
	textOpenedLog = "Kunci master %s dibuka atas pilihan %s. %d transaksi yang hanya ada di %s tidak ikut ke master " +
		"dan tetap tersimpan di sana; replikasi %s ditahan. Langkah berikutnya untuk %s ada di halaman replikanya."
	// textUndoOwn is P156 (D35), the job log line when the lock was not
	// opened because of the candidate's own transactions: the candidate.
	textUndoOwn = "Kunci master tidak dibuka: kandidat %s memuat transaksi yang tidak ada di master. " +
		"Master tetap terkunci, juga sesudah tenggat kunci. Pilihannya ada di halaman pekerjaan ini."
	// textBoxOldAgent is P157 (D36): the candidate, the server whose agent is too old.
	textBoxOldAgent = "Kandidat %s memuat transaksi yang tidak ada di master, dan agent %s terlalu lama untuk membuka " +
		"master dari panel. Perbarui agent itu lalu buka pekerjaan ini lagi; atau hubungi administrator MySQL: " +
		"master dibuka di servernya dengan sudo dbpanel agent unlock-master, hanya sesudah memastikan transaksi " +
		"kandidat itu tidak diperlukan dan MySQL kandidat terbaca baca-saja di servernya sendiri."
	// textOpenRefusedTail is P165 (D44), the tail of the master's agent's
	// refusal: the master, the candidate.
	textOpenRefusedTail = "Master %s tetap terkunci dan %s tetap ditahan. Pilihan di halaman ini masih berlaku."
	// textBoxPointer is P166 (D45), the end of T12c and T15b in the box's
	// state: the promote job.
	textBoxPointer = "Buka pekerjaan promote %s dan pilih salah satu tindakan di sana dulu."
	// textBoxUnknownPointer is P256 (not in the spec), the end of T12c and
	// T15b when the panel does not know whether the job's page shows the
	// box (nothing read it since the panel started, or a read failed):
	// true in both states, it names no button. The promote job.
	textBoxUnknownPointer = "Buka pekerjaan promote %s: tindakan yang tersedia ada di sana."
	// textRootClause is the last clause of P157 as P252, P253 and P257
	// carry it: the root command, with what must be sure before it.
	textRootClause = "Atau hubungi administrator MySQL: master dibuka di servernya dengan sudo dbpanel agent unlock-master, " +
		"hanya sesudah memastikan transaksi kandidat itu tidak diperlukan dan MySQL kandidat terbaca baca-saja di servernya sendiri."
	// textHoldExits are the exits after a hold that was not answered (end
	// of P252 and P257): press again; a table lock of another session on the
	// candidate's MySQL (the hold's super_read_only waits for it); the root
	// command.
	textHoldExits = `Tekan "Buka master" lagi; bila berulang, mungkin ada sesi lain di MySQL kandidat yang memegang kunci tabel ` +
		"(misalnya cadangan): tunggu sampai sesi itu berakhir. " + textRootClause
	// textHoldUnanswered is P252 (not in the spec): the candidate's agent
	// gave no usable answer to the hold command (or could not be read
	// first); the master was not opened. The candidate, the master.
	textHoldUnanswered = "Agent kandidat %s tidak memberi jawaban yang bisa dipakai, jadi panel tidak tahu apakah server itu " +
		"sudah ditahan. Master %s tidak dibuka. Pilihan di halaman ini masih berlaku. " + textHoldExits
	// textHoldRefusedAfter is P257 (not in the spec), the tail after the
	// candidate's agent's own words when a hold of this job was not answered
	// before (that hold may still wait on the candidate, and a second one is
	// refused while it does, P130): the master.
	textHoldRefusedAfter = "Penahanan dari penekanan sebelumnya tidak dijawab dan mungkin masih berjalan di kandidat. " +
		"Master %s tidak dibuka. Pilihan di halaman ini masih berlaku. " + textHoldExits
	// textOpenUnanswered is P253 (not in the spec): the master's agent did not
	// answer the unlock. The master, the candidate. The next press holds
	// again and sends the unlock; "tidak dikunci untuk promosi" from the
	// master is stored as opened (UnlockNotLocked, storeLockOpened).
	textOpenUnanswered = "Agent master %s tidak menjawab, jadi panel tidak tahu apakah master itu sudah dibuka. %s tetap " +
		`ditahan. Sambungkan agent itu bila terputus lalu tekan "Buka master" lagi di halaman ini; bila master sudah ` +
		"terbuka, tekanan itu mencatatnya sebagai terbuka dan kotak ini hilang. " + textRootClause
	// textCountChanged is P258 (not in the spec): the held candidate holds
	// another number of transactions the master lacks than the operator
	// consented to, more than none: the candidate, the new count, the
	// consented count, the master, the candidate.
	textCountChanged = "Kandidat %s sesudah ditahan memuat %d transaksi yang tidak ada di master, bukan %d yang Anda setujui. " +
		"Master %s tidak dibuka dan %s tetap ditahan. Kotak keputusan dengan angka yang baru masih berlaku: muat ulang halaman pekerjaan ini."
	// textCountGone is P259 (not in the spec): the same when none is left:
	// the candidate, the consented count, the master, the candidate.
	textCountGone = "Kandidat %s sesudah ditahan tidak lagi memuat transaksi yang tidak ada di master (tadi %d yang Anda setujui). " +
		"Master %s tidak dibuka dan %s tetap ditahan. Muat ulang halaman pekerjaan ini: tindakan yang tersedia ada di sana."
	// textContinueButton is the button of P151 (D30): the candidate.
	textContinueButton = "Teruskan promote ke %s"
	// textContinueConfirm is the dialog of P151: the candidate, the
	// candidate, its own transactions, the master.
	textContinueConfirm = "Teruskan promote ke %s? %s menjadi master beserta %d transaksinya sendiri; %s menjadi " +
		"master lama. Tidak ada data yang ditinggalkan."
	// textContinuedLog is P260 (not in the spec), the job log line when
	// "Teruskan promote" started the attempt: the operator, the candidate,
	// its own transactions, the master.
	textContinuedLog = "Promote diteruskan atas pilihan %s: %s menjadi master beserta %d transaksinya sendiri, dengan kunci " +
		"master %s sebagaimana adanya (tanpa mengunci lagi dan tanpa menunggu replika)."
	// textContinueSkipped is P261 (not in the spec), the message of the
	// steps "Kunci master" and "Replika mengejar" that "Teruskan promote"
	// does not run (a step that was done is left as it is).
	textContinueSkipped = "dilewati: master sudah terkunci dan kandidat sudah memuat semua isi master"
	// textBoxGone is P254 (not in the spec): "Buka master" was asked while
	// the box's state could not be read or no longer holds. The master.
	textBoxGone = "Keadaan yang ditunjukkan kotak keputusan ini tidak terbaca atau sudah berubah, jadi master %s tidak " +
		"dibuka dan tidak ada yang berubah. Muat ulang halaman pekerjaan ini."
)

// UnsentBox is the decision box of a planned promote that failed or was
// canceled, was not sent, whose lock record stands, and whose candidate
// the panel just read with both flags ON holding transactions the master
// lacks.
type UnsentBox struct {
	// RootOnly, when set, is all the job page shows: the candidate is
	// detached and the panel cannot open the master.
	RootOnly        string
	Show            bool
	JobID           string
	Master          string
	Candidate       string
	OwnCount        int    // candidate's transactions the master lacks
	CandidateHasAll bool   // the master holds nothing the candidate lacks: P149a, else P149b
	OldAgent        string // set: P157 replaces the box (that server's agent is too old)
	CandidateGTID   string // the set the numbers were computed from
}

// Text is P149 with its evidence sentence (P149a or P149b).
func (b UnsentBox) Text() string {
	ev := textBoxHasNotAll
	if b.CandidateHasAll {
		ev = textBoxHasAll
	}
	return fmt.Sprintf(textBoxLead, b.Master, b.Candidate, b.OwnCount, fmt.Sprintf(ev, b.Candidate, b.Candidate))
}

// OldAgentText is P157, shown in place of the box when OldAgent is set.
func (b UnsentBox) OldAgentText() string {
	return fmt.Sprintf(textBoxOldAgent, b.Candidate, b.OldAgent)
}

// ButtonText is the button of P150.
func (b UnsentBox) ButtonText() string { return fmt.Sprintf(textOpenButton, b.Master, b.Candidate) }

// ContinueButtonText is the button of P151.
func (b UnsentBox) ContinueButtonText() string { return fmt.Sprintf(textContinueButton, b.Candidate) }

// ContinueConfirmText is the dialog of P151.
func (b UnsentBox) ContinueConfirmText() string {
	return fmt.Sprintf(textContinueConfirm, b.Candidate, b.Candidate, b.OwnCount, b.Master)
}

// CanContinue reports whether "Teruskan promote" is offered with this box:
// the candidate holds everything the master holds (P149a) and no agent
// is too old (P157 replaces the box).
func (b UnsentBox) CanContinue() bool { return b.Show && b.CandidateHasAll && b.OldAgent == "" }

// ConfirmText is the dialog of P150.
func (b UnsentBox) ConfirmText() string {
	return fmt.Sprintf(textOpenConfirm, b.Master, b.OwnCount, b.Candidate, b.Candidate, b.Candidate)
}

// TickText is the tick of P150.
func (b UnsentBox) TickText() string { return fmt.Sprintf(textOpenTick, b.OwnCount) }

// ownRead is what the panel read of the candidate and of the master.
type ownRead struct {
	BothOn bool // the candidate reads read_only and super_read_only ON
	// MasterBothOn: the master reads both flags ON as well (its status was
	// read in the same call).
	MasterBothOn bool
	Own          int    // the candidate's transactions the master lacks
	HasAll       bool   // the master holds nothing the candidate lacks
	CandSet      string // the candidate's gtid_executed as read
	MasterSet    string
}

// readOwn reads mysql.status of the candidate and of the master (each
// bounded by unlockCandidateRead) and compares their sets. An error: a
// read failed or a set could not be read.
func (r *Runner) readOwn(ctx context.Context, masterID, candID int64) (ownRead, error) {
	var cs, ms proto.MySQLStatus
	cctx, cancel := context.WithTimeout(ctx, unlockCandidateRead)
	err := r.d.Hub.Call(cctx, candID, "mysql.status", nil, &cs)
	cancel()
	if err != nil {
		return ownRead{}, fmt.Errorf("candidate status: %w", err)
	}
	mctx, cancel := context.WithTimeout(ctx, unlockCandidateRead)
	err = r.d.Hub.Call(mctx, masterID, "mysql.status", nil, &ms)
	cancel()
	if err != nil {
		return ownRead{}, fmt.Errorf("master status: %w", err)
	}
	out := ownRead{BothOn: noWrites(cs.ReadOnly, cs.SuperReadOnly), MasterBothOn: noWrites(ms.ReadOnly, ms.SuperReadOnly),
		CandSet: cs.GTIDExecuted, MasterSet: ms.GTIDExecuted}
	out.Own, out.HasAll, err = compareSets(cs.GTIDExecuted, ms.GTIDExecuted)
	return out, err
}

// compareSets counts the transactions of cand that master lacks, and
// whether master holds nothing that cand lacks.
func compareSets(cand, master string) (own int, hasAll bool, err error) {
	cs, ok1 := parseGTIDSet(cand)
	ms, ok2 := parseGTIDSet(master)
	if !ok1 || !ok2 {
		return 0, false, errors.New("gtid set not readable")
	}
	return cs.minusCount(ms, ""), ms.minusCount(cs, "") == 0, nil
}

// masterLacks reads the master's gtid_executed and counts the transactions
// of cand the master lacks; ok is false when it could not be read.
func (r *Runner) masterLacks(ctx context.Context, masterID int64, cand string) (own int, hasAll, ok bool) {
	var ms proto.MySQLStatus
	mctx, cancel := context.WithTimeout(ctx, unlockCandidateRead)
	defer cancel()
	if err := r.d.Hub.Call(mctx, masterID, "mysql.status", nil, &ms); err != nil {
		return 0, false, false
	}
	own, hasAll, err := compareSets(cand, ms.GTIDExecuted)
	return own, hasAll, err == nil
}

// candidateHoldsOwn reports, from the panel's own reads, whether the
// candidate reads both flags ON and holds transactions the master lacks.
func (r *Runner) candidateHoldsOwn(ctx context.Context, masterID, candID int64) bool {
	box, known := r.readBoxState(ctx, masterID, candID)
	return known && box
}

// readBoxState reads both servers and says whether the candidate is in
// the box's state (both flags ON, transactions the master lacks); known
// is false when a read failed.
func (r *Runner) readBoxState(ctx context.Context, masterID, candID int64) (box, known bool) {
	o, err := r.readOwn(ctx, masterID, candID)
	if err != nil {
		return false, false
	}
	return o.BothOn && o.Own > 0, true
}

// unsentCall is one UnsentDecision read of a job, running or done (the
// counterpart of sentCall).
type unsentCall struct {
	done chan struct{}
	at   time.Time // when it ended; read after done is closed
	box  UnsentBox
	// known: the read answered; an unanswered read is never kept.
	known bool
}

// UnsentDecision reads the candidate and the master live (10 s each). Show
// is false whenever a read fails or the state is another one: the page is
// then as it was without the box.
//
// It is a page view, so it is bounded like SentBox: nothing is read unless
// the job is in the state the box exists for (a lock record is offered and
// the unlock checks pass: store only), one read per job is in flight at a
// time (concurrent views share it), its result is reused for sentReuse and
// a read that failed is not kept. The actions ("Buka master", "Teruskan
// promote") never come through here: they read both servers themselves.
func (r *Runner) UnsentDecision(ctx context.Context, jobID string) (UnsentBox, error) {
	box := UnsentBox{JobID: jobID}
	if !r.UnlockLockOffered(jobID) {
		r.noteBoxState(jobID, false, false)
		return box, nil
	}
	t, err := r.unlockChecks(jobID)
	if err != nil {
		r.noteBoxState(jobID, false, false)
		return box, nil
	}
	// A detached candidate gets no box: the hold of "Buka master" and the
	// send of "Teruskan promote" would both be refused.
	if detached, err := r.candidateDetached(t); err != nil || detached {
		return r.detachedDecision(ctx, t), nil
	}
	r.sentMu.Lock()
	c := r.unsentCalls[jobID]
	running := false
	if c != nil {
		select {
		case <-c.done:
		default:
			running = true
		}
	}
	if c == nil || (!running && r.now().Sub(c.at) >= r.sentReuse) {
		c = &unsentCall{done: make(chan struct{})}
		if r.unsentCalls == nil {
			r.unsentCalls = make(map[string]*unsentCall)
		}
		r.unsentCalls[jobID] = c
		r.mu.Lock()
		if r.closed {
			r.mu.Unlock()
			delete(r.unsentCalls, jobID)
			r.sentMu.Unlock()
			return box, errors.New("panel sedang berhenti")
		}
		r.wg.Add(1)
		r.mu.Unlock()
		go func() {
			defer r.wg.Done()
			rctx, cancel := context.WithTimeout(r.base, 2*unlockCandidateRead+time.Second)
			defer cancel()
			b, known := r.readUnsentBox(rctx, jobID, t)
			r.sentMu.Lock()
			c.box, c.known, c.at = b, known, r.now()
			if !known && r.unsentCalls[jobID] == c {
				delete(r.unsentCalls, jobID) // the next view reads again
			}
			r.sentMu.Unlock()
			close(c.done)
		}()
	}
	r.sentMu.Unlock()
	wait := time.NewTimer(2*unlockCandidateRead + 2*time.Second)
	defer wait.Stop()
	select {
	case <-c.done:
		r.sentMu.Lock()
		defer r.sentMu.Unlock()
		return c.box, nil
	case <-wait.C:
		return box, nil
	case <-ctx.Done():
		return box, nil
	}
}

// readUnsentBox is one read of UnsentDecision. known is false when a read
// failed; the state it read is noted as the page's.
func (r *Runner) readUnsentBox(ctx context.Context, jobID string, t unlockTarget) (box UnsentBox, known bool) {
	box = UnsentBox{JobID: jobID}
	defer func() { r.setBoxState(jobID, box.Show, known) }()
	o, err := r.readOwn(ctx, t.master, t.candidate)
	if err != nil {
		r.log.Info("decision box: read failed", "job", jobID, "err", logErr(err))
		return box, false
	}
	known = true
	if !o.BothOn || o.Own == 0 {
		return box, true
	}
	box.Show, box.Master, box.Candidate = true, r.nameOf(t.master), r.nameOf(t.candidate)
	box.OwnCount, box.CandidateHasAll, box.CandidateGTID = o.Own, o.HasAll, o.CandSet
	box.OldAgent = r.oldBoxAgent(t)
	return box, true
}

// candidateDetached reports whether t's candidate is no replica of its
// job's topology.
func (r *Runner) candidateDetached(t unlockTarget) (bool, error) {
	rep, err := r.d.Store.GetReplicaByServer(t.candidate)
	if errors.Is(err, store.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return rep.TopologyID != t.job.TopologyID, nil
}

// detachedDecision is UnsentDecision for a detached candidate: nothing to
// add to "Buka kunci promote" when both servers read now say its unlock can
// work (the candidate read-only with nothing of its own), else root's
// command alone (RootOnly).
func (r *Runner) detachedDecision(ctx context.Context, t unlockTarget) UnsentBox {
	box := UnsentBox{JobID: t.job.ID}
	o, err := r.readOwn(ctx, t.master, t.candidate)
	works := err == nil && o.BothOn && o.Own == 0 && o.CandSet != ""
	// A refusal names "Buka kunci promote" only while it works.
	r.noteBoxState(t.job.ID, false, works)
	if !works {
		box.RootOnly = fmt.Sprintf(textDetachedRootUnlock, r.nameOf(t.candidate), r.nameOf(t.master))
	}
	return box
}

// oldBoxAgent is the name of the master's agent, else the candidate's,
// when it is too old to open the master from the panel; "" when neither is.
func (r *Runner) oldBoxAgent(t unlockTarget) string {
	for _, id := range []int64{t.master, t.candidate} {
		if srv, err := r.d.Store.GetServer(id); err == nil && r.agentOutdated(srv) {
			return srv.Name
		}
	}
	return ""
}

// noteHoldUnanswered records that a hold of jobID was not answered (or that
// one was, when false): until one is, a refusal of a later hold carries P257.
func (r *Runner) noteHoldUnanswered(jobID string, unanswered bool) {
	r.boxMu.Lock()
	defer r.boxMu.Unlock()
	if !unanswered {
		delete(r.holdSilent, jobID)
		return
	}
	if r.holdSilent == nil {
		r.holdSilent = make(map[string]bool)
	}
	r.holdSilent[jobID] = true
}

func (r *Runner) holdWasUnanswered(jobID string) bool {
	r.boxMu.Lock()
	defer r.boxMu.Unlock()
	return r.holdSilent[jobID]
}

// noteUnsentBox records that the box of jobID is (or is not) shown now.
func (r *Runner) noteUnsentBox(jobID string, shown bool) { r.noteBoxState(jobID, shown, true) }

// noteBoxState records the box state of jobID, or forgets it (known
// false): an unknown state is the absence of an entry.
//
// An action (or a read of its own) that notes the state makes the page's
// reused view stale, so it is dropped: the next view reads again.
func (r *Runner) noteBoxState(jobID string, shown, known bool) {
	r.dropUnsentView(jobID)
	r.setBoxState(jobID, shown, known)
}

// dropUnsentView forgets the reused view of UnsentDecision for jobID.
func (r *Runner) dropUnsentView(jobID string) {
	r.sentMu.Lock()
	delete(r.unsentCalls, jobID)
	r.sentMu.Unlock()
}

// setBoxState is noteBoxState without dropping the reused view (the read
// that makes it).
func (r *Runner) setBoxState(jobID string, shown, known bool) {
	r.boxMu.Lock()
	defer r.boxMu.Unlock()
	if !known {
		delete(r.boxSeen, jobID)
		return
	}
	if r.boxSeen == nil {
		r.boxSeen = make(map[string]bool)
	}
	r.boxSeen[jobID] = shown
}

// unsentBoxState reports, from records only (no agent call), whether jobID
// is in the box state as last read or noted, and whether anything was.
func (r *Runner) unsentBoxState(jobID string) (box, known bool) {
	r.boxMu.Lock()
	defer r.boxMu.Unlock()
	box, known = r.boxSeen[jobID]
	return box, known
}

// UnsentBoxState is unsentBoxState for the promote screen.
func (r *Runner) UnsentBoxState(jobID string) (box, known bool) { return r.unsentBoxState(jobID) }

// ContinueUnsent is "Teruskan promote" of the decision box: it sends the
// job's mysql.promote with the master's lock as it stands, without the
// steps "Kunci master" and "Replika mengejar", to the candidate that
// holds everything the master holds besides transactions of its own. The
// candidate's agent proves that itself (the master is locked and refuses
// every write, the candidate holds all of its transactions, the sign and
// the master read again under it); the lock's time left plays no part.
//
// consented is the count of the candidate's own transactions the operator
// saw in the dialog (P151); it is compared with the live reads in the same
// request as the guard below, and a mismatch sends nothing (P254; the page
// shows the box with the new count). backupAck is the backup tick the
// gate's backup row asks for, as an Ulangi of a planned promote takes it.
//
// Under startMu, with nothing sent before: the checks of "Buka kunci
// promote" (unlockChecks: not sent, not running, not superseded by a newer
// promotion, P11); the master online, read live pinned master with both
// flags ON; this job's lock record standing; the candidate read both
// flags ON holding exactly consented transactions the master lacks and
// nothing the master holds more; no agent too old; then the rules of a
// planned promote's start (promoteRefusals with ContinueJobID) and its
// gate and backup tick. Only these are passed, and only here: T12b for
// this job's own record, the confirmation's age, and in the candidate's
// eligibility the rules "memuat transaksi di luar master" and "ditahan
// atau berhenti"; a candidate whose agent is offline, of another version,
// whose report is stale or that has a start lock still refuses. The
// password and the confirmation token are the web layer's (ActJobContinue).
// The attempt runs from "Jadikan master baru" with ContinueStanding.
func (r *Runner) ContinueUnsent(ctx context.Context, jobID, actor string, consented int, backupAck bool) error {
	t, err := r.unlockFirstChecks(jobID, false)
	if err != nil {
		return err
	}
	masterName, candName := r.nameOf(t.master), r.nameOf(t.candidate)
	notBox := &UnlockLockError{Code: UnlockNotBox, Master: masterName}
	if !r.d.Hub.IsOnline(t.master) {
		return &UnlockLockError{Code: UnlockAgentOffline, Master: masterName}
	}
	if !r.UnlockLockOffered(jobID) {
		return notBox
	}
	// The master read live: pinned master (a report that is live), both
	// flags ON. The candidate read live as the box reads it.
	// A master pinned quarantined is the state this promote itself leaves
	// the old master in (its quarantine step, or the master's own guard);
	// the candidate's agent judges it when it finishes the promote.
	if v, live := r.liveView(t.master); !live || !(pinnedMasterOrUnreported(v) || pinnedQuarantined(v)) {
		r.log.Info("continue unsent: the master is not read live pinned master", "job", jobID)
		return notBox
	}
	o, err := r.readOwn(ctx, t.master, t.candidate)
	if err != nil || !o.BothOn || !o.MasterBothOn || o.Own == 0 || !o.HasAll || o.Own != consented {
		if err != nil {
			r.log.Info("continue unsent: read failed", "job", jobID, "err", logErr(err))
		}
		// Also when the count read now is not the one the operator was
		// shown: nothing is sent.
		return notBox
	}
	if old := r.oldBoxAgent(t); old != "" {
		return &UnlockLockError{Code: UnlockOldAgent, Master: masterName, Candidate: candName, OldAgent: old}
	}
	view, err := r.PromoteView(ctx, t.master)
	if err != nil {
		return err
	}

	r.startMu.Lock()
	defer r.startMu.Unlock()
	t2, err := r.unlockChecks(jobID)
	if err != nil {
		return err
	}
	if t2.job.ParamsJSON != t.job.ParamsJSON || t2.job.Status != t.job.Status || t2.job.CurrentStep != t.job.CurrentStep {
		return notBox // the job changed while the panel read the servers
	}
	if err := r.refuseUnlockInFlight(t2.master); err != nil {
		return err
	}
	st, j := t2.st, t2.job
	topo, err := r.d.Store.GetTopologyByMaster(t2.master)
	if errors.Is(err, store.ErrNotFound) {
		return errors.New("server ini bukan master")
	}
	if err != nil {
		return err
	}
	p := PromoteParams{MasterServerID: t2.master, CandidateServerID: t2.candidate, Mode: proto.PromotePlanned,
		AcceptPartial: st.PartialCandidate, AcceptUnreachable: st.AcceptUnreachable, AcceptBranched: st.AcceptBranched,
		BackupAck: backupAck, ContinueJobID: jobID}
	if _, _, err := r.promoteRefusals(p, view, topo, st.PromotionID); err != nil {
		return err
	}
	res, err := r.refuseRedGate(GateInput{Action: GatePromotePlanned, MasterID: t2.master, TargetID: t2.candidate,
		ContinueSent: true})
	if err != nil {
		return err
	}
	if res.NeedsBackupAck() && !backupAck {
		return ErrBackupAck
	}
	if err := r.launchRefused(jobID); err != nil {
		return err
	}
	_, steps, err := r.d.Store.GetJob(jobID)
	if err != nil {
		return err
	}
	from := slices.IndexFunc(steps, func(s store.JobStep) bool { return s.Name == stepPromoteNewMaster })
	if from < 0 {
		return notBox // a step list this panel does not know
	}
	now := r.now()
	origParams := j.ParamsJSON
	st.ContinueStanding, st.ConfirmedAt = true, now
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	// Whatever fails from here on leaves the job as it was before the
	// press: its params (the continue flag and the confirmation age), its
	// steps and its status.
	var marked []store.JobStep
	restore := func() {
		if uerr := r.d.Store.UpdateJob(jobID, j.Status, j.CurrentStep, j.Error, r.now()); uerr != nil {
			r.log.Warn("re-end unlaunched continue", "job", jobID, "err", uerr)
		}
		for _, s := range marked {
			if serr := r.d.Store.SetStep(jobID, s.Idx, s.Status, s.Message, r.now()); serr != nil {
				r.log.Warn("restore step of unlaunched continue", "job", jobID, "step", s.Idx, "err", serr)
			}
		}
		if perr := r.d.Store.SetJobParams(jobID, origParams); perr != nil {
			r.log.Warn("restore params of unlaunched continue", "job", jobID, "err", perr)
		}
	}
	if err := r.d.Store.SetJobParams(jobID, string(b)); err != nil {
		return err
	}
	if j.Status == store.JobCanceled {
		err = r.d.Store.ReopenCanceledJob(jobID, now)
	} else {
		err = r.d.Store.ReopenJob(jobID, now)
	}
	if err != nil {
		if perr := r.d.Store.SetJobParams(jobID, origParams); perr != nil {
			r.log.Warn("restore params of refused continue", "job", jobID, "err", perr)
		}
		return err
	}
	// The steps before the send that this attempt does not run: not done
	// ones are marked skipped, so the page does not show a failed step on
	// a job that goes on.
	for i := 0; i < from; i++ {
		if steps[i].Status == store.StepDone || steps[i].Status == store.StepSkipped {
			continue
		}
		if err := r.d.Store.SetStep(jobID, i, store.StepSkipped, textContinueSkipped, now); err != nil {
			r.log.Warn("skip step of continued promote", "job", jobID, "step", i, "err", err)
		}
		marked = append(marked, steps[i])
	}
	if err := r.d.Store.UpdateJob(jobID, store.JobRunning, from, "", now); err != nil {
		restore()
		return err
	}
	if r.afterReopen != nil {
		r.afterReopen(jobID)
	}
	if err := r.launch(jobID, action{kind: actRetry, step: from}); err != nil {
		restore()
		return err
	}
	r.appendJobLog(jobID, "info", fmt.Sprintf(textContinuedLog, actor, candName, o.Own, masterName))
	r.log.Info("planned promote continued with the lock standing", "job", jobID, "master", t2.master,
		"candidate", t2.candidate, "by", actor)
	return nil
}

// unsentBoxHolds reports whether the decision box applies to the planned
// promote job jobID once it is recorded "not sent": its lock record
// stands, no newer promotion supersedes it, and the panel reads the
// candidate with both flags ON holding transactions the master lacks (the
// reads of UnsentDecision: readBoxState). failSentOver then answers P172
// whatever the candidate's agent reports (a hold that "Buka master" put
// on it included). The job may still be stored sent: the sent flags are
// the very thing the evidence is about. The state read is noted as the
// page's (noteBoxState). An error (a record or a read that fails) means
// the state is not known: the caller answers as it did without the box.
func (r *Runner) unsentBoxHolds(jobID string) (bool, error) {
	j, _, err := r.d.Store.GetJob(jobID)
	if err != nil {
		return false, err
	}
	var st jobState
	if j.Kind != KindPromotePlanned || json.Unmarshal([]byte(j.ParamsJSON), &st) != nil {
		return false, nil
	}
	master := st.MasterServerID
	if master == 0 {
		master = j.ServerID
	}
	recs, err := r.LockRecords(master)
	if err != nil {
		return false, err
	}
	if !slices.ContainsFunc(recs, func(rec LockRecord) bool { return rec.JobID == jobID }) {
		return false, nil
	}
	t := unlockTarget{job: j, st: st, master: master, candidate: st.CandidateServerID}
	if err := r.unlockSuperseded(t); err != nil {
		var ue *UnlockLockError
		if errors.As(err, &ue) {
			return false, nil
		}
		return false, err
	}
	ctx, cancel := context.WithTimeout(r.base, 2*unlockCandidateRead)
	defer cancel()
	box, known := r.readBoxState(ctx, master, st.CandidateServerID)
	r.noteBoxState(jobID, box, known)
	if !known {
		return false, errors.New("decision box state not readable")
	}
	return box, nil
}

// OpenMasterLeaving is "Buka master": hold command to the candidate, then
// mysql.unlockPromote with the candidate's set from its answer.
func (r *Runner) OpenMasterLeaving(ctx context.Context, jobID, actor string, consented int) error {
	_, err := r.OpenMaster(ctx, jobID, actor, consented)
	return err
}

// OpenMaster is OpenMasterLeaving telling how the master's agent answered
// (UnlockOpened, or UnlockNotLocked when it was not locked any more); it:
//
//   - runs the checks of "Buka kunci promote" (unlockChecks: not sent, not
//     superseded, the master not busy, P11 while one runs) and refuses
//     unless the box's state holds now (P254), reading both servers;
//   - refuses P157 when an agent is too old;
//   - sends mysql.holdCandidate to the candidate: its refusal (P154, P130)
//     is shown in the agent's words and nothing changes; no usable answer
//     leaves the master locked (P252);
//   - sends mysql.unlockPromote with the set from that answer, never the
//     one the box read: the master's agent refusal is its words and P165,
//     the candidate staying held; no answer is P253; "lifted" stores the
//     record opened with the line P152.
//
// The master is marked in flight from before the hold to the end.
func (r *Runner) OpenMaster(ctx context.Context, jobID, actor string, consented int) (UnlockOutcome, error) {
	t, err := r.unlockFirstChecks(jobID, false)
	if err != nil {
		return 0, err
	}
	masterName, candName := r.nameOf(t.master), r.nameOf(t.candidate)
	if !r.d.Hub.IsOnline(t.master) {
		return 0, &UnlockLockError{Code: UnlockAgentOffline, Master: masterName}
	}
	if offered := r.UnlockLockOffered(jobID); !offered {
		return 0, &UnlockLockError{Code: UnlockNotBox, Master: masterName}
	}
	o, err := r.readOwn(ctx, t.master, t.candidate)
	if err != nil || !o.BothOn || o.Own == 0 || o.Own != consented {
		if err != nil {
			r.log.Info("open master: read failed", "job", jobID, "err", logErr(err))
		}
		// Also when the count read now is not the one the operator was shown
		// and ticked: nothing is sent. What a page kept of the box is stale.
		r.dropUnsentView(jobID)
		return 0, &UnlockLockError{Code: UnlockNotBox, Master: masterName}
	}
	if old := r.oldBoxAgent(t); old != "" {
		return 0, &UnlockLockError{Code: UnlockOldAgent, Master: masterName, Candidate: candName, OldAgent: old}
	}
	cred, err := r.promoteUnlockCred(ctx, t.job.TopologyID, t.st)
	if err != nil {
		r.log.Warn("open master: candidate credential", "job", jobID, "err", logErr(err))
		return 0, &UnlockLockError{Code: UnlockNoCredential, Master: masterName, Candidate: candName,
			Cause: r.agentErrText(err)}
	}
	if t, err = r.unlockFirstChecks(jobID, true); err != nil {
		return 0, err
	}
	defer r.clearUnlocking(t.master)

	hold, holdWarn, err := r.holdCandidate(ctx, t.candidate)
	if err != nil {
		r.log.Warn("open master: hold refused", "job", jobID, "candidate", t.candidate, "err", logErr(err))
		var herr *UnlockLockError
		words, fromAgentOK := fromAgent(err)
		switch {
		case errors.Is(err, &proto.Error{Code: proto.CodeUnknownCommand}):
			// An agent that does not know the command is too old (P157).
			if r.d.Alerts != nil {
				r.d.Alerts.AgentNeedsUpgrade(t.candidate)
			}
			herr = &UnlockLockError{Code: UnlockOldAgent, Master: masterName, Candidate: candName, OldAgent: candName}
		case fromAgentOK:
			herr = &UnlockLockError{Code: UnlockHoldRefused, Master: masterName, Candidate: candName,
				AgentText: unlockRefusalQuote(candName, words)}
		default:
			herr = &UnlockLockError{Code: UnlockHoldUnanswered, Master: masterName, Candidate: candName}
		}
		// What the panel knows of its own earlier press picks the tail, never
		// the agent's words: a hold not answered may still wait.
		if herr.Code == UnlockHoldRefused {
			herr.AfterUnanswered = r.holdWasUnanswered(jobID)
		}
		// Only an unanswered hold sets the note; a refusal never clears it
		// (the first hold may still stall): an answered hold does, below.
		if herr.Code == UnlockHoldUnanswered {
			r.noteHoldUnanswered(jobID, true)
		}
		r.logUnlockRefusal(jobID, herr)
		return 0, herr
	}
	r.noteHoldUnanswered(jobID, false)
	if holdWarn != "" {
		r.appendJobLog(jobID, "warn", holdWarn)
	}
	// The count of the answered set against the master's, which must be
	// the one consented to; else nothing is sent and the candidate stays held.
	own, _, err := compareSets(hold.GTIDExecuted, o.MasterSet)
	if err != nil || own != consented {
		r.log.Warn("open master: the held candidate's count is not the consented one", "job", jobID,
			"consented", consented, "own", own, "err", logErr(err))
		cerr := &UnlockLockError{Code: UnlockCountChanged, Master: masterName, Candidate: candName, OwnCount: own,
			Consented: consented}
		if err != nil {
			cerr.Code = UnlockHoldUnanswered
		}
		r.logUnlockRefusal(jobID, cerr)
		return 0, cerr
	}
	line := func(out UnlockOutcome) string {
		if out == UnlockNotLocked {
			return UnlockOutcomeText(out, masterName)
		}
		return fmt.Sprintf(textOpenedLog, masterName, actor, own, candName, candName, candName)
	}
	out, sendErr, err := r.unlockSend(ctx, t, cred, hold.GTIDExecuted, line)
	// Whatever the answer, the servers were read after the page's view was
	// taken (the agent may refuse because the candidate changed): the next
	// page reads them again.
	r.dropUnsentView(jobID)
	if sendErr != nil {
		r.log.Warn("open master refused", "job", jobID, "master", t.master, "err", logErr(sendErr))
		if !hub.SentByAgent(sendErr) {
			return 0, &UnlockLockError{Code: UnlockOpenUnanswered, Master: masterName, Candidate: candName}
		}
		words, _ := fromAgent(sendErr)
		rerr := &UnlockLockError{Code: UnlockOpenRefused, Master: masterName, Candidate: candName,
			AgentText: unlockRefusalQuote(masterName, words)}
		r.logUnlockRefusal(jobID, rerr)
		return 0, rerr
	}
	if err != nil {
		return 0, err
	}
	r.noteUnsentBox(jobID, false)
	r.log.Info("master opened beside a candidate with transactions of its own", "job", jobID, "master", t.master,
		"candidate", t.candidate, "by", actor)
	return out, nil
}

// holdCandidate sends mysql.holdCandidate to the candidate (bounded by
// unlockTimeout, as the unlock is) and checks that
// the answer says both flags ON and a readable, non-empty set; anything
// else is an error that is not the agent's refusal.
//
// The agent can answer an error while the server IS held and locked (P286:
// the hold is written, replication stopped, both flags ON, only the
// skip_replica_start guard could not be stored). The panel never reads the
// agent's words to tell: after an error the agent sent, it reads the
// candidate again in this request (heldAfterAgentError). Both flags ON and a
// hold on record count as the hold done; the answer then carries the set that
// read gave and warn is the agent's sentence, labelled, for the job log.
func (r *Runner) holdCandidate(ctx context.Context, candID int64) (res proto.HoldCandidateResult, warn string, err error) {
	hctx, cancel := context.WithTimeout(ctx, r.unlockTimeout)
	defer cancel()
	err = r.d.Hub.Call(hctx, candID, "mysql.holdCandidate", nil, &res)
	if err != nil {
		cs, w, held := r.heldAfterAgentError(ctx, candID, err)
		if !held {
			return res, "", err
		}
		res = proto.HoldCandidateResult{ReadOnly: cs.ReadOnly, SuperReadOnly: cs.SuperReadOnly, GTIDExecuted: cs.GTIDExecuted}
		warn = w
	}
	set, ok := parseGTIDSet(res.GTIDExecuted)
	if !res.ReadOnly || !res.SuperReadOnly || !ok || len(set) == 0 {
		return res, "", errors.New("the hold answer does not prove both flags ON and a readable set")
	}
	if res.Warning != "" {
		// The agent held the server and said something (P294): its words,
		// labelled, for the job log.
		warn = fmt.Sprintf(textHeldWarning, AgentQuoteN(r.nameOf(candID), res.Warning, maxLogLine))
	}
	return res, warn, nil
}

// heldAfterAgentError reads the candidate again (mysql.status) after err, an
// error answer the candidate's agent sent to a command that holds or locks it
// (mysql.holdCandidate, the relock of mysql.setReadOnly: P286, P287). When
// the read says read_only and super_read_only ON and a hold on record
// (HeldSince), the server is held whatever the agent's sentence says: it
// returns that status, the sentence as the job log shows it, and true. Any
// other read, a read that fails, an old agent that does not know the command
// and an error that did not come from the agent give false, and the caller
// goes on as it did before. The agent's words are quoted, never parsed.
func (r *Runner) heldAfterAgentError(ctx context.Context, candID int64, err error) (cs proto.MySQLStatus, warn string, held bool) {
	words, fromAgentOK := fromAgent(err)
	if !fromAgentOK || errors.Is(err, &proto.Error{Code: proto.CodeUnknownCommand}) {
		return cs, "", false
	}
	cs, rerr := r.readCandidate(ctx, candID)
	if rerr != nil || !cs.ReadOnly || !cs.SuperReadOnly || cs.HeldSince == 0 {
		return cs, "", false
	}
	r.log.Warn("agent answered an error but the candidate reads held and locked", "candidate", candID, "err", logErr(err))
	return cs, fmt.Sprintf(textHeldDespiteError, AgentQuoteN(r.nameOf(candID), words, maxLogLine)), true
}

// textHeldDespiteError is P290 (not in the design; review P10): the job log
// line when the candidate's agent answered an error to the hold (or the
// relock) and the panel's own read of the candidate, in the same request,
// reads it locked (both flags ON) and held. The %s is the agent's sentence,
// labelled.
const textHeldDespiteError = "Agent menjawab dengan galat, tetapi server itu terbaca ditahan dan terkunci (kedua bendera ON, catatan " +
	"tahan ada), jadi langkah ini dianggap selesai. Jawaban agent: %s"

// textHeldWarning is P297 (not in the design; review F4): the job log line
// when the agent held and locked the server and answered OK with a warning
// (P294 for the hold, P295 for the relock). The %s is the agent's sentence,
// labelled.
const textHeldWarning = "Agent menahan dan mengunci server itu, tetapi memberi peringatan. Peringatan agent: %s"

// GTIDOwnCount counts the transactions of replica's set that master's set
// lacks, for the Resync dialog's P155 from the servers' last reports; ok
// is false when either set cannot be read.
func GTIDOwnCount(replica, master string) (n int, ok bool) {
	n, _, err := compareSets(replica, master)
	return n, err == nil
}
