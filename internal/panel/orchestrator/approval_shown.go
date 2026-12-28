package orchestrator

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
)

// textApprovalStale is P753: an approve form that showed another request
// than the one the job waits for now.
const textApprovalStale = "Permintaan persetujuan pekerjaan ini sudah berubah sejak halaman dibuka, jadi tidak ada yang disetujui. " +
	"Baca permintaan yang sekarang di halaman pekerjaan ini (muat ulang halaman bila perlu), lalu setujui lagi bila sesuai."

// ErrApprovalStale refuses an Approve of a request the form did not show.
var ErrApprovalStale = errors.New(textApprovalStale)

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
