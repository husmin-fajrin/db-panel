package orchestrator

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/redact"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
)

// textApprovalStale is P753: an approve form that showed another request
// than the one the job waits for now.
const textApprovalStale = "Tidak ada yang disetujui: permintaan persetujuan pekerjaan ini sudah berubah sejak halaman Anda dibuka, " +
	"atau halaman itu dibuka sebelum panel diperbarui. Halaman yang tampil sekarang memuat keadaan terbaru: " +
	"baca permintaannya, lalu setujui dari halaman ini bila sesuai dan tombol Setujui masih ada."

// ErrApprovalStale refuses an Approve of a request the form did not show.
var ErrApprovalStale = errors.New(textApprovalStale)

// textApprovalUnused is P754: the job log line of an approval that was
// queued behind the running step and then not used; the reason follows.
const textApprovalUnused = "Persetujuan tidak dipakai, jadi tidak ada yang dijalankan atas persetujuan itu: "

// textApprovalChanged is P755: the reason in P754 when the request changed.
const textApprovalChanged = "permintaan persetujuan pekerjaan ini sudah berubah."

// approveWait bounds how long Approve waits for the job's goroutine to take
// an approval.
const approveWait = 5 * time.Second

// awaitApproval returns whether the approval of jobID queued with done was
// used. One the goroutine does not take in time is withdrawn (errBusy), so
// no approval is reported as given and then dropped. Why one was not used
// goes into the job log.
func (r *Runner) awaitApproval(jobID string, done <-chan error) error {
	wait := r.approveWait
	if wait == 0 {
		wait = approveWait
	}
	var err error
	select {
	case err = <-done:
	case <-time.After(wait):
		if r.withdrawApproval(jobID, done) {
			err = errBusy
		} else {
			err = <-done // taken: the answer follows at once
		}
	}
	if err != nil {
		reason := err.Error()
		if errors.Is(err, ErrApprovalStale) {
			reason = textApprovalChanged
		}
		r.log.Warn("approval not used", "job", jobID, "err", err)
		r.publishLogLine(jobID, "warn", textApprovalUnused+reason)
	}
	return err
}

// withdrawApproval removes the approval answering on done while it is
// still queued.
func (r *Runner) withdrawApproval(jobID string, done <-chan error) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	lj := r.live[jobID]
	if lj == nil || lj.pending == nil || lj.pending.done == nil || (<-chan error)(lj.pending.done) != done {
		return false
	}
	lj.pending = nil
	return true
}

// publishLogLine appends a panel line to jobID's log and shows it to the
// pages that follow the job.
func (r *Runner) publishLogLine(jobID, level, msg string) {
	msg, now := redact.Quotes(msg), r.now()
	id, err := r.d.Store.AppendJobLog(jobID, level, msg, now)
	if err != nil {
		r.log.Warn("job log", "job", jobID, "err", err)
		return
	}
	r.d.Publish("job_log", map[string]any{"job_id": jobID, "id": id, "ts": now, "level": level, "message": msg})
}

// ApprovalFingerprint names what the waiting job j with steps asks the user
// to approve: the step, why it waits, the step's message and what the
// approval acts on. The job page puts it in its approve forms (computed from
// what it renders) and Approve compares it with the job as stored (JobAck.Shown).
// Fields a confirmation itself writes are not part of it.
func ApprovalFingerprint(j store.Job, steps []store.JobStep) string {
	var shown struct {
		MasterServerID   int64    `json:"master_server_id"`
		Databases        []string `json:"databases"`
		Change           []string `json:"change_databases"`
		DropData         bool     `json:"drop_data"`
		Resync           bool     `json:"resync"`
		RebuildOldMaster bool     `json:"rebuild_old_master"`
		Method           string   `json:"method"`
		WaitReason       string   `json:"wait_reason"`
		WaitList         []string `json:"wait_list"`
		WipeHash         string   `json:"wipe_hash"`
		WipeList         []string `json:"wipe_list"`
		AddExisting      []string `json:"add_existing"`
		AddExistingHash  string   `json:"add_existing_hash"`
		RestartReasons   []string `json:"restart_reasons"`
	}
	params := ""
	if err := json.Unmarshal([]byte(j.ParamsJSON), &shown); err != nil {
		params = j.ParamsJSON
	}
	message := ""
	if j.CurrentStep >= 0 && j.CurrentStep < len(steps) {
		message = steps[j.CurrentStep].Message
	}
	// Strings, numbers and lists only: Marshal cannot fail.
	b, _ := json.Marshal([]any{j.ID, j.CurrentStep, message, shown, params})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
