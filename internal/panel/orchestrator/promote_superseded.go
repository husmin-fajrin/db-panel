package orchestrator

import (
	"encoding/json"
	"slices"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
)

// supersededFailure is a failed promote job whose server's job_failed a
// succeeding promote closes (supersededPromoteFailures).
type supersededFailure struct {
	ServerID int64
	JobID    string
}

// supersededPromoteFailures are the failed promote jobs, on servers other
// than j's own, whose job_failed the promote job j closes when it
// succeeds (K54): the promote jobs of j's topology that failed before
// mysql.promote was sent, while j's promotion is the topology's latest,
// so promoteSupersededBy names each of them superseded ("topologi ini
// sudah punya promote yang lebih baru"; implied, not read again). Such a
// job can no longer run again, so its alert would stay open with nothing
// left to do. A failed promote that was sent, one canceled, and one whose
// server had a job since (the server's alert may be that job's now) keep
// theirs; so does a server whose check fails to read. j's own server is
// closed by its own JobEnded. The caller reads it before j's final state
// is stored and tells the Monitor after, through endSuperseded, which
// makes the newer-job check again.
func (r *Runner) supersededPromoteFailures(j store.Job) []supersededFailure {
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
	var out []supersededFailure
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
			f.ServerID == j.ServerID || slices.ContainsFunc(out, func(s supersededFailure) bool { return s.ServerID == f.ServerID }) {
			continue
		}
		var st jobState
		if json.Unmarshal([]byte(f.ParamsJSON), &st) != nil || st.PromoteSent || st.PastPoint {
			continue
		}
		if !r.noNewerJob(f.ID, f.ServerID) {
			continue
		}
		out = append(out, supersededFailure{ServerID: f.ServerID, JobID: f.ID})
	}
	return out
}

// noNewerJob reports whether server serverID has had no job since jobID;
// false when that cannot be read.
func (r *Runner) noNewerJob(jobID string, serverID int64) bool {
	newer, err := r.d.Store.NewerJobExists(jobID, serverID)
	return err == nil && !newer
}

// endSuperseded tells the Monitor that promote job jobID closed the
// job_failed of each of failures whose server has still had no job since
// (Task 19: one may have started and failed after the list was read, and
// its fresh job_failed stays).
func (r *Runner) endSuperseded(jobID string, failures []supersededFailure) {
	for _, f := range failures {
		if r.noNewerJob(f.JobID, f.ServerID) {
			r.jobEnded(f.ServerID, jobID)
		}
	}
}
