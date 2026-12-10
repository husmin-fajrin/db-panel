package web_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
)

// "Batalkan promote" of a sent promote's box (Task D17): the operator's
// password every time, a token of the action and the job, an audit entry.

const (
	cancelURLPart = "/cancel-sent"
	actCancel     = "promote_cancel_sent"
	// P281 as the page shows it.
	wantP281Web = `Keadaan yang ditunjukkan kotak ini tidak terbaca atau sudah berubah, jadi promote ini tidak dibatalkan dan tidak ada yang diubah. Muat ulang halaman pekerjaan ini: tindakan yang tersedia ada di sana.`
)

func cancelForm(t *testing.T, e *env) url.Values {
	t.Helper()
	return withToken(t, e, url.Values{}, "job_cancel_promote:"+plannedJob, "job", 1)
}

func cancelCalls(f *fakeOrch) []string {
	var out []string
	for _, c := range f.callList() {
		if strings.HasPrefix(c, "cancel-sent") {
			out = append(out, c)
		}
	}
	return out
}

// TestCancelSentNeedsPasswordAndToken: no token, a token of another
// action or another job, and a token from the password window (a light
// one is not issued for this heavy action) never reach the orchestrator;
// the right token does, once, with the operator's name.
func TestCancelSentNeedsPasswordAndToken(t *testing.T) {
	e, f, c := sentEnv(t, sentView("P143"))
	path := "/jobs/" + plannedJob + cancelURLPart
	rec := e.do("POST", path, url.Values{}, c)
	wantCode(t, rec, http.StatusForbidden)
	for name, tok := range map[string]string{
		"other action": confirmToken(t, e, "job_continue_promote:"+plannedJob, "job", 1),
		"other job":    confirmToken(t, e, "job_cancel_promote:"+newerJob, "job", 1),
	} {
		rec = e.do("POST", path, url.Values{"confirm_token": {tok}}, c)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: status %d, want 403", name, rec.Code)
		}
	}
	if calls := cancelCalls(f); len(calls) != 0 {
		t.Fatalf("the orchestrator was called without every check: %q", calls)
	}
	form := cancelForm(t, e)
	rec = e.do("POST", path, form, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/jobs/"+plannedJob)
	if calls := cancelCalls(f); len(calls) != 1 || calls[0] != "cancel-sent "+plannedJob+" by admin" {
		t.Fatalf("calls %q, want one with the operator's name", calls)
	}
	// The token is spent.
	rec = e.do("POST", path, form, c)
	wantCode(t, rec, http.StatusForbidden)
	if len(cancelCalls(f)) != 1 {
		t.Fatal("a spent token went through")
	}
}

// TestCancelSentAudited: promote_cancel_sent names the operator, the job,
// the candidate and the result; a refusal is audited with its code and shown.
func TestCancelSentAudited(t *testing.T) {
	e, f, c := sentEnv(t, sentView("P143"))
	path := "/jobs/" + plannedJob + cancelURLPart
	rec := e.do("POST", path, cancelForm(t, e), c)
	wantCode(t, rec, http.StatusSeeOther)
	f.mu.Lock()
	f.cancelSentErr = &orchestrator.PromoteSentError{Code: orchestrator.PromoteSentCancelChanged, Master: "db-master"}
	f.mu.Unlock()
	rec = e.do("POST", path, cancelForm(t, e), c)
	wantCode(t, rec, http.StatusConflict)
	wantBody(t, rec, esc(wantP281Web))
	f.mu.Lock()
	f.cancelSentErr = &orchestrator.PromoteCancelError{Code: orchestrator.PromoteCancelHoldUnanswered, Candidate: "db-replika", Master: "db-master"}
	f.mu.Unlock()
	rec = e.do("POST", path, cancelForm(t, e), c)
	wantCode(t, rec, http.StatusConflict)
	var got []store.AuditEntry
	for _, a := range withoutConfirms(auditEntries(t, e.st)) {
		if a.Action == actCancel {
			got = append(got, a)
		}
	}
	if len(got) != 3 {
		t.Fatalf("audit entries %+v, want three %s", got, actCancel)
	}
	for i, want := range []string{`"result":"cancelled"`, `"result":"cancel_changed"`, `"result":"hold_unanswered"`} {
		a := got[i]
		if a.Username != "admin" || a.TargetKind != "job" || a.TargetID != 1 || !strings.Contains(a.DetailJSON, want) ||
			!strings.Contains(a.DetailJSON, `"candidate":2`) {
			t.Fatalf("audit entry %d = %+v", i, a)
		}
	}
	if got[0].Outcome != "ok" || got[1].Outcome == "ok" || got[2].Outcome == "ok" {
		t.Fatalf("outcomes %q %q %q", got[0].Outcome, got[1].Outcome, got[2].Outcome)
	}
}
