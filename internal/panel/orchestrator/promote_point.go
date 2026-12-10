package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The evidence that the old master was opened after a promote was sent
// (Perilaku 3): while mysql.promote may still open the candidate, an old
// master that reads writable means two servers may take writes. The panel
// keeps it in the job's state (OldMasterOpenedAt) from the first read
// after the send, so that it survives a panel restart and shows on the
// job's page and the old master's page (P142) for as long as the job is
// partial.

// textOldMasterWritable is P160 (design D39), the job log line of a
// pending quarantine whose old master reads writable when its agent is
// connected again.
const textOldMasterWritable = "Master lama %s terbaca bisa ditulis saat agent-nya tersambung lagi; karantina dikirim sekarang. " +
	`Tulisan yang masuk ke sana sesudah promote ini tidak ada di master %s; ambil lewat kotak "Master lama" di halaman server itu.`

// markOpened stores at on st as the evidence that the old master was
// opened, when j (state st) is a promote whose mysql.promote was sent, not
// past the point of no return, and at is after the send; an emergency
// promote needs SawOldMasterRelocked first (its old master was away, so a
// writable read before T14u's tail proves nothing). It reports whether st
// changed.
func markOpened(j store.Job, st *jobState, at time.Time) bool {
	if !isPromote(j.Kind) || !st.PromoteSent || st.PastPoint || st.OldMasterOpenedAt != nil {
		return false
	}
	if j.Kind == KindPromoteEmergency && !st.SawOldMasterRelocked {
		return false
	}
	if !at.After(promoteSentAt(j, *st)) {
		return false
	}
	st.OldMasterOpenedAt = &at
	return true
}

// noteOldMaster stores the evidence from one read of the old master of
// job jobID (a live report or a direct read) taken at at: nothing when it
// read read-only, when the job is active (its own run saves its state),
// finished, not sent or past the point of no return, or when at is not
// after the send. It takes startMu, as every writer of a job's state
// between its runs does.
func (r *Runner) noteOldMaster(jobID string, readOnly bool, at time.Time) error {
	if readOnly {
		return nil
	}
	r.startMu.Lock()
	defer r.startMu.Unlock()
	j, _, err := r.d.Store.GetJob(jobID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	switch j.Status {
	case store.JobFailed, store.JobPartial:
	default:
		return nil
	}
	var st jobState
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil {
		return fmt.Errorf("catatan promote ini tidak terbaca: %w", err)
	}
	if !markOpened(j, &st, at) {
		return nil
	}
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if err := r.d.Store.SetJobParams(jobID, string(b)); err != nil {
		return err
	}
	r.log.Warn("old master opened after the promote was sent", "job", jobID, "master", j.ServerID)
	return nil
}

// OldMasterOpened reports the evidence for the job's page and the old
// master's page (P142): it is stored, and the job is partial, sent and not
// past the point of no return. While it is not stored, the old master is
// read directly (mysql.status within sentStatusRead) and a read of it
// writable after the send is stored.
func (r *Runner) OldMasterOpened(jobID string) (bool, error) {
	j, _, err := r.d.Store.GetJob(jobID)
	if err != nil {
		return false, err
	}
	var st jobState
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil {
		return false, err
	}
	if j.Status != store.JobPartial || !isPromote(j.Kind) || !st.PromoteSent || st.PastPoint {
		return false, nil
	}
	if st.OldMasterOpenedAt != nil {
		return true, nil
	}
	master := st.MasterServerID
	if master == 0 {
		master = j.ServerID
	}
	if !r.d.Hub.IsOnline(master) {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(r.base, sentStatusRead)
	defer cancel()
	var ms proto.MySQLStatus
	if err := r.d.Hub.Call(ctx, master, "mysql.status", nil, &ms); err != nil {
		return false, nil
	}
	if err := r.noteOldMaster(jobID, ms.ReadOnly, r.now()); err != nil {
		return false, err
	}
	j, _, err = r.d.Store.GetJob(jobID)
	if err != nil {
		return false, err
	}
	st = jobState{}
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil {
		return false, err
	}
	return j.Status == store.JobPartial && st.OldMasterOpenedAt != nil && !st.PastPoint, nil
}

// reportedWritable is the Monitor's hook: serverID's live report, taken at
// at, reads MySQL up with read_only OFF. It runs on a goroutine of its
// own (the Monitor's report path does not wait for the store or startMu)
// and only reads what that server is the old master of.
func (r *Runner) reportedWritable(serverID int64, at time.Time) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.wg.Add(1)
	r.mu.Unlock()
	go func() {
		defer r.wg.Done()
		r.onWritableReport(serverID, at)
	}()
}

// onWritableReport notes a live report of serverID that reads it writable,
// taken at at: as evidence for the newest promote it is the old master of,
// and, while that promotion's quarantine is still pending, as the P160 line
// of its job.
func (r *Runner) onWritableReport(serverID int64, at time.Time) {
	prom, err := r.d.Store.PromotionByOldMaster(serverID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			r.log.Warn("old master report: promotion unreadable", "server_id", serverID, "err", err)
		}
		return
	}
	if prom.JobID == "" {
		return
	}
	if err := r.noteOldMaster(prom.JobID, false, at); err != nil {
		r.log.Warn("old master evidence not stored", "job", prom.JobID, "err", err)
	}
	if QuarantinePending(prom) {
		r.noteOldMasterWritable(serverID, prom, at)
	}
}

// noteOldMasterWritable writes P160 to the job log of prom, once for each
// promotion, when serverID, its old master, read writable in a report
// taken at at after the promotion began (a report from before it says
// nothing of what came after).
func (r *Runner) noteOldMasterWritable(serverID int64, prom store.Promotion, at time.Time) {
	if prom.JobID == "" || !at.After(prom.StartedAt) {
		return
	}
	r.retryMu.Lock()
	if r.writableNoted == nil {
		r.writableNoted = map[int64]bool{}
	}
	done := r.writableNoted[prom.ID]
	r.writableNoted[prom.ID] = true
	r.retryMu.Unlock()
	if done {
		return
	}
	r.appendJobLog(prom.JobID, "warn", fmt.Sprintf(textOldMasterWritable, r.nameOf(serverID), r.nameOf(prom.NewMasterServerID)))
}
