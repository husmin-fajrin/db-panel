package orchestrator

import (
	"encoding/json"
	"slices"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
)

// supersededPromoteFailures are the servers, other than j's own, whose
// job_failed the promote job j closes when it succeeds (K54): those of
// the promote jobs of j's topology that failed before mysql.promote was
// sent and that promoteSupersededBy now names superseded by j (the
// topology's latest promotion is j's). Such a job can no longer run
// again, so its alert would stay open with nothing left to do. A failed
// promote that was sent, one of another topology, one canceled, one not
// superseded, and one whose server had a job since (the server's alert
// may be that job's now) keep theirs; so does a server whose check fails
// to read. j's own server is closed by its own JobEnded. The caller
// reads it before j's final state is stored and tells the Monitor after.
func (r *Runner) supersededPromoteFailures(j store.Job) []int64 {
	if !isPromote(j.Kind) {
		return nil
	}
	latest, err := r.d.Store.LatestPromotion(j.TopologyID)
	if err != nil || latest.JobID != j.ID {
		if err != nil {
			r.log.Warn("superseded promote failures: latest promotion", "job", j.ID, "err", err)
		}
		return nil
	}
	proms, err := r.d.Store.ListPromotions(j.TopologyID)
	if err != nil {
		r.log.Warn("superseded promote failures: list promotions", "job", j.ID, "err", err)
		return nil
	}
	var out []int64
	for _, p := range proms {
		if p.ID == latest.ID || p.JobID == "" {
			continue
		}
		f, _, err := r.d.Store.GetJob(p.JobID)
		if err != nil {
			r.log.Warn("superseded promote failures: read job", "job", p.JobID, "err", err)
			continue
		}
		if !isPromote(f.Kind) || f.Status != store.JobFailed || f.TopologyID != j.TopologyID ||
			f.ServerID == j.ServerID || slices.Contains(out, f.ServerID) {
			continue
		}
		var st jobState
		if json.Unmarshal([]byte(f.ParamsJSON), &st) != nil || st.PromoteSent || st.PastPoint {
			continue
		}
		if reason, err := r.promoteSupersededBy(f); err != nil || reason == "" {
			continue
		}
		if newer, err := r.d.Store.NewerJobExists(f.ID, f.ServerID); err != nil || newer {
			continue
		}
		out = append(out, f.ServerID)
	}
	return out
}
