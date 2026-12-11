package web_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
)

// "Teruskan promote" on the job page (Task D12). The texts are written out
// here, not taken from the code.

const (
	actContinue     = "promote_continue"
	wantP151WebBtn  = "Teruskan promote ke db-replika"
	wantP151WebDlg  = "Teruskan promote ke db-replika? db-replika menjadi master beserta 3 transaksinya sendiri; db-master menjadi master lama. Tidak ada data yang ditinggalkan."
	continueURLPart = "/continue-promote"
)

func continueForm(t *testing.T, e *env) url.Values {
	t.Helper()
	return withToken(t, e, url.Values{"own_count": {"3"}}, "job_continue_promote:"+plannedJob, "job", 1)
}

func continueCalls(f *fakeOrch) []string {
	var out []string
	for _, c := range f.callList() {
		if strings.HasPrefix(c, "continue-promote") {
			out = append(out, c)
		}
	}
	return out
}

// TestContinueUnsentOfferedOnlyWithP149a: the button, its dialog (P151) and
// the count it carries are on the page while the candidate holds all of the
// master (P149a); not with P149b, nor in place of P157.
func TestContinueUnsentOfferedOnlyWithP149a(t *testing.T) {
	e, f, c := boxEnv(t, theBox(true))
	rec := e.do("GET", "/jobs/"+plannedJob, nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, esc(wantP151WebBtn), esc(wantP151WebDlg), `action="/jobs/`+plannedJob+continueURLPart+`"`,
		`data-confirm-action="job_continue_promote:`+plannedJob+`"`, `<input type="hidden" name="own_count" value="3">`)
	// The box's other button stays.
	wantBody(t, rec, `action="/jobs/`+plannedJob+`/open-master"`)

	f.mu.Lock()
	f.unsentBox[plannedJob] = theBox(false)
	f.mu.Unlock()
	rec = e.do("GET", "/jobs/"+plannedJob, nil, c)
	wantBody(t, rec, esc(wantP149Lead+wantP149bWeb))
	wantNoBody(t, rec, continueURLPart, esc(wantP151WebBtn))

	old := theBox(true)
	old.OldAgent = "db-master"
	f.mu.Lock()
	f.unsentBox[plannedJob] = old
	f.mu.Unlock()
	rec = e.do("GET", "/jobs/"+plannedJob, nil, c)
	wantNoBody(t, rec, continueURLPart, esc(wantP151WebBtn))

	// No box: no button.
	f.mu.Lock()
	f.unsentBox = nil
	f.mu.Unlock()
	rec = e.do("GET", "/jobs/"+plannedJob, nil, c)
	wantNoBody(t, rec, continueURLPart, esc(wantP151WebBtn))
}

// TestContinueUnsentShowsBackupTickWhenGateAsks: the backup tick of the
// promote's start is on the box's form when the gate's backup row asks for
// it, and posted with the token it reaches the orchestrator; without it
// nothing is sent.
func TestContinueUnsentShowsBackupTickWhenGateAsks(t *testing.T) {
	e, f, c := boxEnv(t, theBox(true))
	f.setGate(backupUnset)
	rec := e.do("GET", "/jobs/"+plannedJob, nil, c)
	wantBody(t, rec, `name="backup_ack"`)
	// Without the tick: refused, nothing sent.
	rec = e.do("POST", "/jobs/"+plannedJob+continueURLPart, continueForm(t, e), c)
	wantCode(t, rec, http.StatusBadRequest)
	if len(continueCalls(f)) != 0 {
		t.Fatalf("the orchestrator was called without the tick: %q", continueCalls(f))
	}
	form := continueForm(t, e)
	form.Set("backup_ack", "1")
	rec = e.do("POST", "/jobs/"+plannedJob+continueURLPart, form, c)
	wantCode(t, rec, http.StatusSeeOther)
	f.mu.Lock()
	got := f.contBackup
	f.mu.Unlock()
	if !got {
		t.Fatal("the backup tick did not reach the orchestrator")
	}
}

// TestContinueUnsentNeedsPasswordAndToken: the heavy token of its own
// action and job, checked by the handler before the orchestrator is asked;
// the count of the dialog travels with the post.
func TestContinueUnsentNeedsPasswordAndToken(t *testing.T) {
	e, f, c := boxEnv(t, theBox(true))
	path := "/jobs/" + plannedJob + continueURLPart
	// No token.
	rec := e.do("POST", path, url.Values{"own_count": {"3"}}, c)
	wantCode(t, rec, http.StatusForbidden)
	wantBody(t, rec, "Konfirmasi tidak berlaku")
	// A token of another action or another job.
	for name, tok := range map[string]string{
		"other action": confirmToken(t, e, "job_open_master:"+plannedJob, "job", 1),
		"retry":        confirmToken(t, e, "job_retry:"+plannedJob, "job", 1),
		"other job":    confirmToken(t, e, "job_continue_promote:"+newerJob, "job", 1),
	} {
		rec = e.do("POST", path, url.Values{"own_count": {"3"}, "confirm_token": {tok}}, c)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: status %d, want 403", name, rec.Code)
		}
	}
	// A window token (no password) is refused for this heavy action.
	rec = e.do("POST", "/confirm", confirmForm("job_continue_promote:"+plannedJob, "job", 1, ""), c)
	if rec.Code == http.StatusOK { // the window may be open: the heavy consumer refuses its token
		var tok struct{ Token string }
		_ = json.Unmarshal(rec.Body.Bytes(), &tok)
		rec = e.do("POST", path, url.Values{"own_count": {"3"}, "confirm_token": {tok.Token}}, c)
		wantCode(t, rec, http.StatusForbidden)
	}
	if calls := continueCalls(f); len(calls) != 0 {
		t.Fatalf("the orchestrator was called without every check: %q", calls)
	}
	// Password and token: it goes through, once, with the posted count.
	form := continueForm(t, e)
	rec = e.do("POST", path, form, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/jobs/"+plannedJob)
	if calls := continueCalls(f); len(calls) != 1 || calls[0] != "continue-promote "+plannedJob+" by admin" {
		t.Fatalf("calls %q, want one with the operator's name", calls)
	}
	f.mu.Lock()
	count := f.contCount
	f.mu.Unlock()
	if count != 3 {
		t.Fatalf("the orchestrator got the count %d, want the posted 3", count)
	}
	// The token is spent.
	rec = e.do("POST", path, form, c)
	wantCode(t, rec, http.StatusForbidden)
	if len(continueCalls(f)) != 1 {
		t.Fatal("a spent token went through")
	}
	// A count missing or junk goes on as 0: the orchestrator refuses it.
	for _, posted := range []string{"", "tiga"} {
		form := withToken(t, e, url.Values{"own_count": {posted}}, "job_continue_promote:"+plannedJob, "job", 1)
		rec = e.do("POST", path, form, c)
		wantCode(t, rec, http.StatusSeeOther)
		f.mu.Lock()
		count = f.contCount
		f.mu.Unlock()
		if count != 0 {
			t.Fatalf("post %q reached the orchestrator as %d, want 0", posted, count)
		}
	}
}

// TestContinueUnsentGateRefusesBeforeToken: a red gate row refuses before
// the token is spent, as for Ulangi.
func TestContinueUnsentGateRefusesBeforeToken(t *testing.T) {
	e, f, c := boxEnv(t, theBox(true))
	f.setGate(allRed)
	form := continueForm(t, e)
	rec := e.do("POST", "/jobs/"+plannedJob+continueURLPart, form, c)
	wantCode(t, rec, http.StatusConflict)
	if len(continueCalls(f)) != 0 {
		t.Fatal("the orchestrator was called with a red gate")
	}
	f.setGate(nil)
	rec = e.do("POST", "/jobs/"+plannedJob+continueURLPart, form, c)
	wantCode(t, rec, http.StatusSeeOther)
}

// TestContinueUnsentAudited: the entry names the operator, the job, the
// candidate and the result; a refusal is audited with its code and shown.
func TestContinueUnsentAudited(t *testing.T) {
	e, f, c := boxEnv(t, theBox(true))
	rec := e.do("POST", "/jobs/"+plannedJob+continueURLPart, continueForm(t, e), c)
	wantCode(t, rec, http.StatusSeeOther)
	f.contErr = &orchestrator.UnlockLockError{Code: orchestrator.UnlockNotBox, Master: "db-master"}
	rec = e.do("POST", "/jobs/"+plannedJob+continueURLPart, continueForm(t, e), c)
	wantCode(t, rec, http.StatusConflict)
	wantBody(t, rec, esc("Keadaan yang ditunjukkan kotak keputusan ini tidak terbaca atau sudah berubah, jadi master db-master tidak "+
		"dibuka dan tidak ada yang berubah. Muat ulang halaman pekerjaan ini."))
	var got []store.AuditEntry
	for _, a := range withoutConfirms(auditEntries(t, e.st)) {
		if a.Action == actContinue {
			got = append(got, a)
		}
	}
	if len(got) != 2 {
		t.Fatalf("audit entries %+v, want two %s", got, actContinue)
	}
	for i, want := range []struct{ outcome, result, job string }{{"ok", `"result":"started"`, `"job_id":"` + plannedJob + `"`},
		{"", `"result":"not_box"`, `"job_id_len":32`}} {
		a := got[i]
		if a.Username != "admin" || a.TargetKind != "job" || a.TargetID != 1 || !strings.Contains(a.DetailJSON, want.result) ||
			!strings.Contains(a.DetailJSON, want.job) || !strings.Contains(a.DetailJSON, `"candidate":2`) ||
			(want.outcome != "" && a.Outcome != want.outcome) || (want.outcome == "" && a.Outcome == "ok") {
			t.Fatalf("audit entry %d = %+v", i, a)
		}
	}
}

// pinMasterGate is a gate whose "Pin master" row is red unless the input
// asks for the continuation of a recorded promote (ContinueSent), as the
// orchestrator's row is for a live quarantined pin.
func pinMasterGate(in orchestrator.GateInput) (orchestrator.GateResult, error) {
	row := orchestrator.GateRow{Key: "master_pin", Label: "Pin master"}
	if !in.ContinueSent {
		row.Status = orchestrator.GateRed
	}
	return orchestrator.GateResult{Rows: []orchestrator.GateRow{row}}, nil
}

const wantGateRedPinMaster = "Tindakan ini ditolak karena ada prasyarat yang belum terpenuhi: Pin master. " +
	"Cara memperbaikinya ada di daftar Prasyarat di halaman ini."

// TestContinuePassesPinMasterRowOnlyForRecordedPromote (C9b-m4): the
// handler's pre-check sets ContinueSent (the Pin master row reads a live
// quarantined pin as green) only for "Teruskan promote" of a job whose
// "Buka kunci promote" is offered (recorded, not sent, lock record
// standing). Without the offer, and for a fresh promote from the promote
// page, the row stays strict.
func TestContinuePassesPinMasterRowOnlyForRecordedPromote(t *testing.T) {
	t.Run("recorded promote, offered", func(t *testing.T) {
		e, f, c := boxEnv(t, theBox(true))
		f.setGate(pinMasterGate)
		rec := e.do("POST", "/jobs/"+plannedJob+continueURLPart, continueForm(t, e), c)
		wantCode(t, rec, http.StatusSeeOther)
		got := f.gateInputs()
		if len(got) == 0 || !got[0].ContinueSent || got[0].Action != orchestrator.GatePromotePlanned {
			t.Fatalf("gate inputs = %+v, want ContinueSent for a planned promote", got)
		}
	})
	t.Run("recorded promote, not offered", func(t *testing.T) {
		e, f, c := boxEnv(t, theBox(true))
		f.mu.Lock()
		f.unlockOffered[plannedJob] = false
		f.mu.Unlock()
		f.setGate(pinMasterGate)
		rec := e.do("POST", "/jobs/"+plannedJob+continueURLPart, continueForm(t, e), c)
		wantCode(t, rec, http.StatusConflict)
		wantBody(t, rec, wantGateRedPinMaster)
		if got := f.gateInputs(); len(got) == 0 || got[0].ContinueSent {
			t.Fatalf("gate inputs = %+v, want no ContinueSent", got)
		}
		if len(continueCalls(f)) != 0 {
			t.Fatalf("the orchestrator was called: %q", continueCalls(f))
		}
	})
	t.Run("fresh promote from the promote page", func(t *testing.T) {
		e, f, _ := promoteEnv(t)
		c := e.cookie()
		f.setView(plannedView())
		// Even with a recorded job on offer for this master, a fresh promote
		// is judged strictly.
		failedPlanned(t, e, plannedJob)
		f.mu.Lock()
		f.unlockOffered = map[string]bool{plannedJob: true}
		f.mu.Unlock()
		f.setGate(pinMasterGate)
		form := withToken(t, e, promoteForm("2", "planned", "accept_unreachable", "4"), web.ActPromote, "master", 1)
		rec := e.do("POST", "/masters/1/promote", form, c)
		wantCode(t, rec, http.StatusConflict)
		wantBody(t, rec, wantGateRedPinMaster)
		for _, in := range f.gateInputs() {
			if in.ContinueSent {
				t.Fatalf("a fresh promote asked for the continuation row: %+v", in)
			}
		}
		if len(f.promoteList()) != 0 {
			t.Fatal("a fresh promote started past a red Pin master row")
		}
	})
}
