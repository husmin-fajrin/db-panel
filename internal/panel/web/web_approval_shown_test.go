package web_test

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
)

// P753.
const msgApprovalStale = "Tidak ada yang disetujui: permintaan persetujuan pekerjaan ini sudah berubah sejak halaman Anda dibuka, " +
	"atau halaman itu dibuka sebelum panel diperbarui. Halaman yang tampil sekarang memuat keadaan terbaru: " +
	"baca permintaannya, lalu setujui dari halaman ini bila sesuai dan tombol Setujui masih ada."

var reApprovalField = regexp.MustCompile(`<input type="hidden" name="approval" value="([0-9a-f]{64})"`)

// shownForm is form plus what the job page of id, as it is now, puts in its
// approve form.
func shownForm(t *testing.T, e *env, id string, form url.Values) url.Values {
	t.Helper()
	m := reApprovalField.FindStringSubmatch(e.do("GET", "/jobs/"+id, nil, e.cookie()).Body.String())
	if m == nil {
		t.Fatalf("job page of %s has no approval field", id)
	}
	form.Set("approval", m[1])
	return form
}

// TestStaleApproveFormRefused: a page that showed a shorter drop list cannot
// approve the longer one; the confirmation is kept and nothing reaches the
// orchestrator. The redrawn page approves it.
func TestStaleApproveFormRefused(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	const id = "5555555555555555555555555555555a"
	storeJob(t, e.st, id, orchestrator.KindAddDatabases, 2,
		`{"wait_reason":"add_existing","add_existing":["rekap"]}`, store.JobWaiting, "Siapkan", "Salin")
	f.drops = map[string]bool{id: true}
	old := shownForm(t, e, id, url.Values{"confirm_db[]": {"rekap"}})
	if err := e.st.SetJobParams(id, `{"wait_reason":"add_existing","add_existing":["rekap","arsip"]}`); err != nil {
		t.Fatal(err)
	}
	code, tok := e.postConfirm("job_approve:"+id, "job", 2, testPassword, c)
	if code != http.StatusOK {
		t.Fatalf("confirm: %d", code)
	}
	old.Set("confirm_token", tok)
	for _, form := range []url.Values{old, {"confirm_token": {tok}}} {
		rec := e.do("POST", "/jobs/"+id+"/approve", form, c)
		wantCode(t, rec, http.StatusConflict)
		wantBody(t, rec, msgApprovalStale, "Ketik nama database arsip")
	}
	wantCalls(t, f)
	form := shownForm(t, e, id, url.Values{"confirm_db[]": {"rekap", "arsip"}, "confirm_token": {tok}})
	wantCode(t, e.do("POST", "/jobs/"+id+"/approve", form, c), http.StatusSeeOther)
	wantCalls(t, f, "approve "+id)
	if got := f.acks[0]; got.Shown != form.Get("approval") || strings.Join(got.TypedDatabases, ",") != "rekap,arsip" {
		t.Fatalf("ack = %+v", got)
	}
}

// TestApproveFormsCarryWhatTheyShow: every approval kind's button posts the
// request's fingerprint.
func TestApproveFormsCarryWhatTheyShow(t *testing.T) {
	for _, reason := range []string{orchestrator.WaitRestart, orchestrator.WaitWipe, orchestrator.WaitForeignSource,
		orchestrator.WaitClone, orchestrator.WaitReconnect, orchestrator.WaitAddExisting} {
		t.Run(reason, func(t *testing.T) {
			e, _, _ := controlEnv(t)
			const id = "6666666666666666666666666666666a"
			kind := orchestrator.KindCreateReplica
			switch reason {
			case orchestrator.WaitRestart:
				kind = orchestrator.KindPrepareMaster
			case orchestrator.WaitAddExisting:
				kind = orchestrator.KindAddDatabases
			}
			storeJob(t, e.st, id, kind, 2, `{"wait_reason":"`+reason+`"}`, store.JobWaiting, "Siapkan", "Salin")
			page := e.do("GET", "/jobs/"+id, nil, e.cookie()).Body.String()
			if n, forms := len(reApprovalField.FindAllString(page, -1)), strings.Count(page, `/approve"`); n != 1 || forms != 1 {
				t.Fatalf("%d approval fields, %d approve forms", n, forms)
			}
			j, steps, err := e.st.GetJob(id)
			if err != nil {
				t.Fatal(err)
			}
			if got := reApprovalField.FindStringSubmatch(page)[1]; got != orchestrator.ApprovalFingerprint(j, steps) {
				t.Fatal("the field is not the fingerprint of the stored job")
			}
		})
	}
}
