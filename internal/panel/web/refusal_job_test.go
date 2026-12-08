package web

import (
	"fmt"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
)

// TestRefusalJobLinksCandidateLoad: P110 and P111 name the promote job;
// the flash links it (K13), also when the refusal is wrapped.
func TestRefusalJobLinksCandidateLoad(t *testing.T) {
	const job = "0123456789abcdef0123456789abcdef"
	for _, sup := range []bool{false, true} {
		err := fmt.Errorf("start: %w", &orchestrator.CandidateLoadError{JobID: job, What: "Resync ulang", Superseded: sup})
		if got := refusalJob(err); got != job {
			t.Errorf("refusalJob(superseded %v) = %q, want %q", sup, got, job)
		}
	}
}
