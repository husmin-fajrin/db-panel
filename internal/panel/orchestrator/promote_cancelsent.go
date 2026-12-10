package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// "Batalkan promote" of the boxes P143 and P143t (design item 3, Perilaku 6;
// task D17): the operator ends a sent promote that has not finished by
// locking its candidate again and holding it (the agent's hold command, D10),
// so the old master stays the master. Nothing is ever sent to the old master:
// its agent receives status reads and nothing else.

// Texts of the action. One constant per id, the id in its comment.
const (
	// P146 (design D17), the job's log line and the error the job ends with:
	// the operator, the candidate, the master, the candidate.
	textCancelLog = "Promote ini dibatalkan atas pilihan %s: kandidat %s dikunci lagi dan ditahan. Master tetap %s. " +
		"Langkah berikutnya untuk %s ada di halaman replikanya."
	// P281 (not in the design): the box's state is gone or could not be read
	// by the request's own reads; nothing was sent.
	textCancelChanged = "Keadaan yang ditunjukkan kotak ini tidak terbaca atau sudah berubah, jadi promote ini tidak " +
		"dibatalkan dan tidak ada yang diubah. Muat ulang halaman pekerjaan ini: tindakan yang tersedia ada di sana."
	// P282 (not in the design), after the agent's own words when it refused the hold.
	textCancelRefusedTail = "Promote ini tidak dibatalkan dan tidak ada yang diubah. Pilihan di kotak halaman ini masih berlaku."
	// P283 (not in the design): the hold was not answered; the candidate, the master.
	textCancelUnanswered = "Agent kandidat %s tidak memberi jawaban yang bisa dipakai, jadi panel tidak tahu apakah server itu " +
		"sudah dikunci dan ditahan. Promote ini belum dibatalkan dan tidak diteruskan, dan master %s tidak disentuh. " +
		`Bila kandidat itu terbaca terkunci dan ditahan, tekan "Ulangi dari tahap ini": promote ini lalu diakhiri ` +
		"sebagai dibatalkan. Bila ia masih bisa ditulis, kotak di halaman ini tampil lagi dan pilihannya masih berlaku."
	// P284 (not in the design): the candidate's agent does not know the hold command; the candidate.
	textCancelOldAgent = "Agent %s terlalu lama untuk menahan kandidat dari panel, jadi promote ini tidak dibatalkan dan " +
		"tidak ada yang diubah. Perbarui agent itu lalu buka halaman ini lagi."
	// P285 (not in the design), after the agent's own words when a hold of this job
	// was not answered before (that hold may still wait on the candidate, and a
	// second one is refused while it does).
	textCancelRefusedAfter = "Penahanan dari penekanan sebelumnya tidak dijawab dan mungkin masih berjalan di kandidat. " +
		"Promote ini tidak dibatalkan dan penekanan ini tidak mengubah apa pun. Pilihan di kotak halaman ini masih berlaku."
)

// Codes of PromoteCancelError.
const (
	PromoteCancelHoldRefused    = "hold_refused"    // the candidate's agent refused the hold (P154, P130)
	PromoteCancelHoldUnanswered = "hold_unanswered" // P283
	PromoteCancelOldAgent       = "old_agent"       // P284
)

// PromoteCancelError is a refusal of CancelSent that came from the
// candidate's agent or its silence. Nothing was concluded from it.
type PromoteCancelError struct {
	Code      string
	Candidate string
	Master    string
	// AgentText is the agent's refusal as it is shown: labelled, one line,
	// bounded (AgentQuoteN). Panel logic never reads it.
	AgentText string
	// AfterUnanswered: an earlier press of this job's "Batalkan promote"
	// went unanswered.
	AfterUnanswered bool
}

func (e *PromoteCancelError) Error() string {
	switch e.Code {
	case PromoteCancelHoldRefused:
		if e.AfterUnanswered {
			return strings.TrimRight(e.AgentText, ". ") + ". " + textCancelRefusedAfter
		}
		return strings.TrimRight(e.AgentText, ". ") + ". " + textCancelRefusedTail
	case PromoteCancelHoldUnanswered:
		return fmt.Sprintf(textCancelUnanswered, e.Candidate, e.Master)
	case PromoteCancelOldAgent:
		return fmt.Sprintf(textCancelOldAgent, e.Candidate)
	}
	return textCancelChanged
}

// CancelSent is "Batalkan promote" of P143 and P143t. The caller checked the
// password and the token. It touches the candidate only: nothing is ever
// sent to the old master.
//
// Everything is decided in this request, from its own reads (never from
// SentBox's shared or reused view):
//  1. both servers are read again (readSentFacts) and decideSent must still
//     offer the cancel; if not, P281 and nothing is sent;
//  2. mysql.holdCandidate goes to the candidate; its refusal (P154, P130) is
//     shown in the agent's words and nothing changes;
//  3. answered with both flags ON: the job and its promotion fail, recorded
//     "not sent", the box's evidence and the choices are cleared and P146 is
//     logged;
//  4. not answered: CancelChosen is stored and nothing is concluded; the
//     next read of the candidate (Ulangi) ends the promote when it reads
//     locked and holding, and a box shown again replaces the choice.
func (r *Runner) CancelSent(ctx context.Context, jobID, actor string) error {
	r.log.Info("cancel sent promote asked", "job", jobID, "by", actor)
	if err := r.cancelChecks(jobID); err != nil {
		return err
	}
	j, st, sent := r.sentJobState(jobID)
	if !sent {
		return &PromoteSentError{Code: PromoteSentCancelChanged}
	}
	f, ok, _ := r.readSentFacts(ctx, jobID)
	if !ok || f.dec.Invalid || f.dec.Superseded || !f.dec.Cancel {
		return &PromoteSentError{Code: PromoteSentCancelChanged, Master: r.nameOf(sentMaster(j, st))}
	}
	candName, masterName := f.candName, f.masterName
	_, holdWarn, err := r.holdCandidate(ctx, st.CandidateServerID)
	if err != nil {
		r.log.Warn("cancel sent promote: hold", "job", jobID, "candidate", st.CandidateServerID, "err", logErr(err))
		words, fromAgentOK := fromAgent(err)
		switch {
		case errors.Is(err, &proto.Error{Code: proto.CodeUnknownCommand}):
			if r.d.Alerts != nil {
				r.d.Alerts.AgentNeedsUpgrade(st.CandidateServerID)
			}
			return &PromoteCancelError{Code: PromoteCancelOldAgent, Candidate: candName, Master: masterName}
		case fromAgentOK:
			return &PromoteCancelError{Code: PromoteCancelHoldRefused, Candidate: candName, Master: masterName,
				AgentText: AgentQuoteN(candName, words, maxLogLine), AfterUnanswered: st.CancelChosen}
		}
		if err := r.storeCancelChosen(jobID, actor); err != nil {
			return err
		}
		return &PromoteCancelError{Code: PromoteCancelHoldUnanswered, Candidate: candName, Master: masterName}
	}
	if holdWarn != "" {
		r.appendJobLog(jobID, "warn", holdWarn)
	}
	r.startMu.Lock()
	defer r.startMu.Unlock()
	j, st, sent = r.sentJobState(jobID)
	if !sent {
		return &PromoteSentError{Code: PromoteSentChanged}
	}
	_, err = r.failSentCancelled(j, st, actor)
	return err
}

// cancelChecks are the refusals of "Batalkan promote" that read only the
// store, under startMu: another job of the master's server running, a promote
// a newer one supersedes.
func (r *Runner) cancelChecks(jobID string) error {
	r.startMu.Lock()
	defer r.startMu.Unlock()
	j, _, err := r.d.Store.GetJob(jobID)
	if err != nil {
		return err
	}
	if !isPromote(j.Kind) {
		return &PromoteSentError{Code: PromoteSentCancelChanged}
	}
	if other, busy, err := r.d.Store.ActiveJobForServer(j.ServerID); err != nil {
		return err
	} else if busy && other.ID != jobID {
		return errors.New("server ini sudah menjalankan pekerjaan lain")
	}
	if j.Status == store.JobFailed || j.Status == store.JobPartial {
		return r.refuseSuperseded(j)
	}
	return nil
}

// storeCancelChosen stores CancelChosen (and the operator) on jobID when it
// is still a sent promote; it changes nothing else.
func (r *Runner) storeCancelChosen(jobID, actor string) error {
	r.startMu.Lock()
	defer r.startMu.Unlock()
	j, st, sent := r.sentJobState(jobID)
	if !sent {
		return &PromoteSentError{Code: PromoteSentChanged}
	}
	st.CancelChosen, st.CancelBy = true, actor
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if err := r.d.Store.SetJobParams(j.ID, string(b)); err != nil {
		return err
	}
	return nil
}

// failSentCancelled ends j, a sent promote the operator cancelled and whose
// candidate is held, as failed and "not sent" with P146, and its promotion
// failed (storeSentFailed). The old master is not touched: no lock is lifted.
// The box was offered only while its agent, read in this request, reported no
// promote lock standing: that is the master's own proof that the job's lock
// record is gone, so it is settled (LockUnlocked) with the failure; left
// standing it would make the candidate's page and the failed job's page say
// the master is still locked by this promote. Callers hold startMu.
func (r *Runner) failSentCancelled(j store.Job, st jobState, by string) (store.Job, error) {
	text := fmt.Sprintf(textCancelLog, by, r.nameOf(st.CandidateServerID), r.nameOf(sentMaster(j, st)),
		r.nameOf(st.CandidateServerID))
	st.LockUnlocked = true
	j, _, err := r.storeSentFailed(j, st, text, "info")
	if err != nil {
		return j, err
	}
	r.log.Info("sent promote cancelled", "job", j.ID, "by", by)
	return j, nil
}

// clearCancelChosen stores CancelChosen false on a sent promote whose send
// goes on (another choice, or no box), before the send. Callers hold startMu.
func (r *Runner) clearCancelChosen(j store.Job, st jobState) (store.Job, jobState, error) {
	if !st.CancelChosen && st.CancelBy == "" {
		return j, st, nil
	}
	st.CancelChosen, st.CancelBy = false, ""
	b, err := json.Marshal(st)
	if err != nil {
		return j, st, err
	}
	if err := r.d.Store.SetJobParams(j.ID, string(b)); err != nil {
		return j, st, err
	}
	j.ParamsJSON = string(b)
	return j, st, nil
}

// RelockRefusedError is P167: "Kunci kembali" on the candidate of a sent,
// unfinished, not superseded promote that reads read_only OFF. Locking it
// from the replica page could leave no server that takes writes; the way
// out is the promote job.
type RelockRefusedError struct{ JobID string }

// textRelockRefused is P167 (design D46): the promote job.
const textRelockRefused = "Server ini kandidat promote %s yang belum tuntas. Menguncinya dari sini bisa berarti tidak " +
	"ada server yang menerima tulisan. Buka pekerjaan promote itu; langkah berikutnya ada di sana."

func (e *RelockRefusedError) Error() string { return fmt.Sprintf(textRelockRefused, e.JobID) }

// refuseRelockOfOpenCandidate refuses "Kunci kembali" (P167) on serverID
// when it is the candidate of a sent, unfinished, not superseded promote and
// its own mysql.status reads read_only OFF. Nothing is sent. A candidate
// that does not answer, reads read_only ON (half-locked included), or whose
// promote is superseded or over, is as it was.
func (r *Runner) refuseRelockOfOpenCandidate(ctx context.Context, serverID int64) error {
	r.startMu.Lock()
	j, st, ok, err := r.unfinishedPromote(serverID)
	r.startMu.Unlock()
	if err != nil {
		return err
	}
	if !ok || st.CandidateServerID != serverID {
		return nil
	}
	cs, err := r.readCandidate(ctx, serverID)
	if err != nil || !appsWrite(cs.ReadOnly) {
		return nil
	}
	return &RelockRefusedError{JobID: j.ID}
}
