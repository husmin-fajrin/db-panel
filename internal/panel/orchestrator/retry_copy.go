package orchestrator

import (
	"encoding/json"
	"slices"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
)

// RetrySkipsCopy reports whether Ulangi of j drops and copies no data: the
// copy step will not run again (Retry resumes at j.CurrentStep), or it only
// checks the finished copy (AdminReplaced, replicaSnapshot). false whenever
// that cannot be proven. SnapshotGTID proves nothing: a job that stopped in
// the copy step after storing it runs the whole step again.
func RetrySkipsCopy(j store.Job, steps []store.JobStep) bool {
	if !copiesData(j.Kind) {
		return false
	}
	var st jobState
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil {
		return false
	}
	if st.AdminReplaced {
		return true
	}
	i := copyStepOf(j.Kind, steps)
	return i >= 0 && j.CurrentStep > i
}

// CopyMayHaveDropped reports whether, for a job whose copy is not done
// (RetrySkipsCopy false), an earlier attempt may already have dropped the
// target's databases: it reached the copy step, or that cannot be told.
func CopyMayHaveDropped(j store.Job, steps []store.JobStep) bool {
	if !copiesData(j.Kind) || RetrySkipsCopy(j, steps) {
		return false
	}
	i := copyStepOf(j.Kind, steps)
	return i < 0 || j.CurrentStep >= i
}

// copiesData reports whether a job of kind has the copy step of a replica.
func copiesData(kind string) bool {
	return kind == KindCreateReplica || kind == KindResyncReplica
}

// copyStepOf is the index of stepCopyName in the stored steps of a job of
// kind; -1 when they are not this panel's list, which the runner never runs
// (newRun).
func copyStepOf(kind string, steps []store.JobStep) int {
	want := len(createReplicaStepNames())
	if kind == KindResyncReplica {
		want-- // resyncReplicaSteps: no install step
	}
	if len(steps) != want {
		return -1
	}
	return slices.IndexFunc(steps, func(s store.JobStep) bool { return s.Name == stepCopyName })
}
