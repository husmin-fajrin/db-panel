package orchestrator

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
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
	case store.JobQueued, store.JobRunning, store.JobWaiting:
		// Its own run saves its state: the report is kept in memory and
		// applied when the job ends (applyDeferredOpened).
		r.retryMu.Lock()
		if r.deferredOpened == nil {
			r.deferredOpened = map[string]time.Time{}
		}
		// The latest report counts: markOpened rejects one taken before the
		// job's new send, and the evidence then waits for the next report.
		if prev, ok := r.deferredOpened[jobID]; !ok || at.After(prev) {
			r.deferredOpened[jobID] = at
		}
		r.retryMu.Unlock()
		return nil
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
// past the point of no return. It only reads the store: a page view calls
// no agent and writes nothing; the evidence comes from live reports
// (reportedWritable) and from lock records they proved gone.
func (r *Runner) OldMasterOpened(jobID string) (bool, error) {
	j, _, err := r.d.Store.GetJob(jobID)
	if err != nil {
		return false, err
	}
	var st jobState
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil {
		return false, err
	}
	return j.Status == store.JobPartial && isPromote(j.Kind) && st.PromoteSent && !st.PastPoint &&
		st.OldMasterOpenedAt != nil, nil
}

// applyDeferredOpened applies the report that came while job jobID was
// active, now that it has ended.
func (r *Runner) applyDeferredOpened(jobID string) {
	r.retryMu.Lock()
	at, ok := r.deferredOpened[jobID]
	delete(r.deferredOpened, jobID)
	r.retryMu.Unlock()
	if !ok {
		return
	}
	if err := r.noteOldMaster(jobID, false, at); err != nil {
		r.log.Warn("old master evidence not stored", "job", jobID, "err", err)
	}
}

// watchPromote notes the old master of job jobID when the job is a promote
// that failed or is partial with mysql.promote sent and the point of no
// return not recorded: the only masters whose live reports are looked at.
func (r *Runner) watchPromote(jobID string) {
	j, _, err := r.d.Store.GetJob(jobID)
	if err != nil || !watchable(j) {
		return
	}
	var st jobState
	_ = json.Unmarshal([]byte(j.ParamsJSON), &st)
	master := st.MasterServerID
	if master == 0 {
		master = j.ServerID
	}
	r.retryMu.Lock()
	if r.watch == nil {
		r.watch = map[int64]bool{}
	}
	r.watch[master] = true
	r.retryMu.Unlock()
}

// watchable: j is a promote job that failed or is partial, mysql.promote
// sent, not past the point of no return, without evidence yet.
func watchable(j store.Job) bool {
	if !isPromote(j.Kind) || (j.Status != store.JobFailed && j.Status != store.JobPartial) {
		return false
	}
	var st jobState
	if json.Unmarshal([]byte(j.ParamsJSON), &st) != nil {
		return false
	}
	return st.PromoteSent && !st.PastPoint && st.OldMasterOpenedAt == nil
}

// watching reports whether serverID is the old master of a partly done
// promote, from memory; the store is read once, at the first report.
func (r *Runner) watching(serverID int64) bool {
	r.retryMu.Lock()
	loaded := r.watchLoaded
	r.retryMu.Unlock()
	if !loaded {
		all, err := r.d.Store.ListJobs(0)
		if err != nil {
			r.log.Warn("list jobs for the old master watch", "err", err)
			return false
		}
		r.retryMu.Lock()
		if !r.watchLoaded {
			r.watchLoaded = true
			if r.watch == nil {
				r.watch = map[int64]bool{}
			}
			for _, j := range all {
				if watchable(j) {
					var st jobState
					_ = json.Unmarshal([]byte(j.ParamsJSON), &st)
					m := st.MasterServerID
					if m == 0 {
						m = j.ServerID
					}
					r.watch[m] = true
				}
			}
		}
		r.retryMu.Unlock()
	}
	r.retryMu.Lock()
	defer r.retryMu.Unlock()
	return r.watch[serverID]
}

// reportedWritable is the Monitor's hook: serverID's live report, taken at
// at, reads MySQL up with read_only OFF. It starts nothing for a server
// that is no old master of a partly done promote (decided from memory),
// and at most one note runs at a time (a report that finds one running
// starts nothing: the next one does), so a stalled store holds one
// goroutine, not one per report.
func (r *Runner) reportedWritable(serverID int64, at time.Time) {
	if !r.watching(serverID) {
		return
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.retryMu.Lock()
	if r.noteBusy {
		r.retryMu.Unlock()
		r.mu.Unlock()
		return
	}
	r.noteBusy = true
	r.retryMu.Unlock()
	r.wg.Add(1)
	r.mu.Unlock()
	go func() {
		defer r.wg.Done()
		defer func() {
			r.retryMu.Lock()
			r.noteBusy = false
			r.retryMu.Unlock()
		}()
		r.onWritableReport(serverID, at)
	}()
}

// onWritableReport notes a live report of serverID that reads it writable,
// taken at at, as evidence for the newest promote it is the old master of.
func (r *Runner) onWritableReport(serverID int64, at time.Time) {
	if r.reportLookupHook != nil {
		r.reportLookupHook(serverID)
	}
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
		return
	}
	// Nothing more to learn once the job is no longer watchable.
	if j, _, err := r.d.Store.GetJob(prom.JobID); err == nil && j.Status != store.JobQueued && j.Status != store.JobRunning &&
		j.Status != store.JobWaiting && !watchable(j) {
		r.retryMu.Lock()
		delete(r.watch, serverID)
		r.retryMu.Unlock()
	}
}

// noteOldMasterWritable writes P160 to the job log of prom, once for each
// promotion, by the step that sends its pending quarantine, when serverID, its old master, read writable in a report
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
