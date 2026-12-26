package web_test

import (
	"html/template"
	"net/http"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
)

const (
	detachedJob  = "77777777777777777777777777777777"
	detachedText = "Promote sebelumnya ke server db-replika sudah dikirim, <teks P683>."
)

// detachedEnv plants a partial promotion whose job the orchestrator words as
// left by a detached candidate.
func detachedEnv(t *testing.T) (*env, *fakeOrch) {
	t.Helper()
	e, f, _ := promoteEnv(t)
	f.setView(plannedView())
	topo, err := e.st.GetTopologyByMaster(1)
	if err != nil {
		t.Fatal(err)
	}
	storeJob(t, e.st, detachedJob, orchestrator.KindPromotePlanned, 1,
		`{"master_server_id":1,"candidate_server_id":2,"promotion_id":1,"promote_sent":true}`,
		store.JobPartial, "Jadikan master baru")
	if _, err := e.st.AddPromotion(store.Promotion{TopologyID: topo.ID, Mode: "planned", OldMasterServerID: 1,
		NewMasterServerID: 2, StartedAt: time.Now(), Status: "partial", JobID: detachedJob}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.unprovenText = map[string]string{detachedJob: detachedText}
	f.superseded = map[string]string{detachedJob: "kandidat tidak lagi replika topologi ini"}
	f.mu.Unlock()
	return e, f
}

func TestPromoteScreenDetachedCandidate(t *testing.T) {
	e, f := detachedEnv(t)
	rec := e.do("GET", "/masters/1/promote", nil, e.cookie())
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "data-promote-blocked", template.HTMLEscapeString(detachedText), `href="/jobs/`+detachedJob+`"`)
	wantNoBody(t, rec, "tekan Ulangi", `data-confirm-action="promote"`)
	// Opening the page lets the candidate's proof settle the promote first.
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.settled) == 0 || f.settled[0] != 1 {
		t.Fatalf("SettleDetachedPromote calls = %v, want master 1", f.settled)
	}
}

func TestJobPageDetachedCandidate(t *testing.T) {
	e, _ := detachedEnv(t)
	rec := e.do("GET", "/jobs/"+detachedJob, nil, e.cookie())
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, template.HTMLEscapeString(detachedText))
	wantNoBody(t, rec, "Mulai pekerjaan baru", ">Ulangi dari tahap ini<")
}

// The page's lock refusal of a sent job names no "Buka kunci promote".
func TestPromoteScreenSentLockRefusal(t *testing.T) {
	const job = "88888888888888888888888888888888"
	for _, superseded := range []bool{false, true} {
		e, f, _ := promoteEnv(t)
		f.setView(plannedView())
		until := time.Date(2026, 12, 26, 10, 0, 0, 0, time.Local)
		f.setLockRecords(orchestrator.LockRecord{JobID: job, MasterID: 1, CandidateID: 2, Sent: true, Until: until})
		if superseded {
			f.mu.Lock()
			f.superseded = map[string]string{job: "kandidat tidak lagi replika topologi ini"}
			f.mu.Unlock()
		}
		rec := e.do("GET", "/masters/1/promote", nil, e.cookie())
		wantCode(t, rec, http.StatusOK)
		want := (&orchestrator.LockStandsError{Code: "planned", Master: "db-master", JobID: job, Sent: true,
			Superseded: superseded, Until: until}).Error()
		wantBody(t, rec, "data-promote-blocked", template.HTMLEscapeString(want))
		wantNoBody(t, rec, "Buka kunci promote")
	}
}
