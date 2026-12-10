package web_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
)

// The job page of a sent, unfinished promote whose candidate reads writable
// (Task D16b): the box, "Teruskan promote", the notice P181, P199. The
// texts are written out here, not taken from the code.

const (
	sentURLPart    = "/continue-sent"
	actSent        = "promote_continue_sent"
	wantP181Web    = `Master lama db-master hidup lagi dan bisa ditulis. "Ulangi dari tahap ini" menuntaskan promote ke db-replika, lalu mengkarantina db-master: tulisan yang masuk ke db-master sejak ia hidup lagi tidak ada di master baru, dan sesudahnya hanya bisa diambil lewat kotak "Master lama". Bila agent db-master menolak karantina itu, pekerjaan ini berhenti "selesai sebagian" dan kedua server tetap bisa ditulis sampai karantina itu berhasil; panel mengirimnya lagi saat agent itu tersambung ulang, atau tekan "Ulangi dari tahap ini".`
	wantP143Web    = `Dua server sekarang bisa ditulis: db-master (master, dibuka lagi sesudah promote ini dikirim) dan db-replika (kandidat, dibuka oleh promote ini). Hanya db-master yang memuat transaksi yang tidak ada di server satunya: "Batalkan promote" tidak meninggalkan data. Panel tidak memilih sendiri dan tidak mengubah apa pun. Pilih tindakan di bawah.`
	wantP145Dlg    = `Teruskan promote ke db-replika? db-master dikarantina dan berhenti menerima tulisan. Tulisan yang masuk ke db-master sejak dibuka lagi tidak ada di master baru; sesudahnya hanya bisa diambil lewat kotak "Master lama".`
	wantP145Tick   = `Saya mengerti aplikasi yang masih menulis ke db-master akan terhenti.`
	wantP199Web    = `Panel tidak bisa menentukan keadaan master db-master dari pembacaannya sendiri, jadi promote ini tidak diteruskan: tidak ada yang dikirim dan tidak ada yang diubah. Tekan "Ulangi dari tahap ini" lagi. Bila kalimat ini tetap tampil, itu kesalahan di panel: hubungi administrator MySQL dan bacakan kalimat ini.`
	wantP144BtnWeb = `Batalkan promote: kunci lagi db-replika`
	wantP144DlgWeb = `Kunci lagi db-replika dan batalkan promote ini? db-replika menjadi baca-saja dan replikasinya ditahan. Master tetap db-master. Tulisan yang hanya ada di db-replika tidak ikut ke master, dan hilang bila server itu kemudian di-Resync.`
	wantP280       = `Centang kotak persetujuan di bawah tombol "Teruskan promote" untuk melanjutkan.`
)

func sentView(box string) orchestrator.SentBoxView {
	return orchestrator.SentBoxView{JobID: plannedJob, Show: true, Box: box, Text: wantP143Web, Continue: true, Cancel: true,
		ContinueButton: "Teruskan promote ke db-replika", ContinueConfirm: wantP145Dlg, ContinueTick: wantP145Tick,
		CancelButton: wantP144BtnWeb, CancelConfirm: wantP144DlgWeb, OnlyMasterHas: 3, Master: "db-master", Candidate: "db-replika"}
}

// sentEnv is the page of a partial planned promote that was sent.
func sentEnv(t *testing.T, v orchestrator.SentBoxView) (*env, *fakeOrch, *http.Cookie) {
	t.Helper()
	e, f, _ := controlEnv(t)
	storeJob(t, e.st, plannedJob, orchestrator.KindPromotePlanned, 1,
		`{"master_server_id":1,"candidate_server_id":2,"promotion_id":1,"promote_sent":true}`, store.JobPartial,
		"Kunci master", "Jadikan master baru")
	f.sentBox = map[string]orchestrator.SentBoxView{plannedJob: v}
	return e, f, e.cookie()
}

func sentCalls(f *fakeOrch) []string {
	var out []string
	for _, c := range f.callList() {
		if strings.HasPrefix(c, "continue-sent") {
			out = append(out, c)
		}
	}
	return out
}

func sentForm(t *testing.T, e *env, tick bool) url.Values {
	t.Helper()
	v := url.Values{"box": {"P143"}}
	if tick {
		v.Set("ack_sent", "1")
	}
	return withToken(t, e, v, "job_continue_promote:"+plannedJob, "job", 1)
}

// TestJobPageShowsSentBox: the box text, its button with the dialog of
// P145 and the tick; "Batalkan promote" (P144) with its own form, token
// and dialog, and no tick.
func TestJobPageShowsSentBox(t *testing.T) {
	e, f, c := sentEnv(t, sentView("P143"))
	rec := e.do("GET", "/jobs/"+plannedJob, nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, esc(wantP143Web), esc("Teruskan promote ke db-replika"), esc(wantP145Dlg), esc(wantP145Tick),
		`action="/jobs/`+plannedJob+sentURLPart+`"`, `data-confirm-action="job_continue_promote:`+plannedJob+`"`,
		`name="ack_sent"`, `data-cancel-promote`, ">"+esc(wantP144BtnWeb)+"<", esc(wantP144DlgWeb),
		`action="/jobs/`+plannedJob+`/cancel-sent"`, `data-confirm-action="job_cancel_promote:`+plannedJob+`"`)
	wantNoBody(t, rec, `name="own_count"`)

	// A box with a count posts it back; one without an action has no form.
	v := sentView("P143k")
	f.mu.Lock()
	f.sentBox[plannedJob] = v
	f.mu.Unlock()
	rec = e.do("GET", "/jobs/"+plannedJob, nil, c)
	wantBody(t, rec, `<input type="hidden" name="own_count" value="3">`)
	none := sentView("P143t")
	none.Continue, none.Cancel = false, false
	f.mu.Lock()
	f.sentBox[plannedJob] = none
	f.mu.Unlock()
	rec = e.do("GET", "/jobs/"+plannedJob, nil, c)
	wantBody(t, rec, esc(wantP143Web))
	wantNoBody(t, rec, sentURLPart, "data-cancel-promote")
}

// TestJobPageSentNoticeAndInvalid: P181 as a notice before Ulangi is
// pressed, nothing else of the box; P199 when the panel could not decide;
// nothing for a job with no box.
func TestJobPageSentNoticeAndInvalid(t *testing.T) {
	e, f, c := sentEnv(t, orchestrator.SentBoxView{JobID: plannedJob, Notice: wantP181Web})
	rec := e.do("GET", "/jobs/"+plannedJob, nil, c)
	wantBody(t, rec, esc(wantP181Web), "data-sent-notice")
	wantNoBody(t, rec, "data-sent-box", sentURLPart)

	f.mu.Lock()
	f.sentBox = nil
	f.sentBoxErr = &orchestrator.PromoteSentError{Code: orchestrator.PromoteSentInvalid, Master: "db-master"}
	f.mu.Unlock()
	rec = e.do("GET", "/jobs/"+plannedJob, nil, c)
	wantBody(t, rec, esc(wantP199Web), "data-sent-error")
	wantNoBody(t, rec, "data-sent-box", "data-sent-notice")

	f.mu.Lock()
	f.sentBoxErr = nil
	f.mu.Unlock()
	rec = e.do("GET", "/jobs/"+plannedJob, nil, c)
	wantNoBody(t, rec, "data-sent-box", "data-sent-notice", "data-sent-error")
}

// TestContinueSentNeedsPasswordTokenTick: the tick first (P280), then the
// heavy token of the action and the job; only then the orchestrator.
func TestContinueSentNeedsPasswordTokenTick(t *testing.T) {
	e, f, c := sentEnv(t, sentView("P143"))
	path := "/jobs/" + plannedJob + sentURLPart
	// No tick: refused with P280, the token unused, nothing sent.
	form := sentForm(t, e, false)
	rec := e.do("POST", path, form, c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, esc(wantP280))
	// No token; a token of another action, of another job.
	rec = e.do("POST", path, url.Values{"ack_sent": {"1"}, "box": {"P143"}}, c)
	wantCode(t, rec, http.StatusForbidden)
	for name, tok := range map[string]string{
		"other action": confirmToken(t, e, "job_open_master:"+plannedJob, "job", 1),
		"other job":    confirmToken(t, e, "job_continue_promote:"+newerJob, "job", 1),
	} {
		rec = e.do("POST", path, url.Values{"ack_sent": {"1"}, "box": {"P143"}, "confirm_token": {tok}}, c)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: status %d, want 403", name, rec.Code)
		}
	}
	if calls := sentCalls(f); len(calls) != 0 {
		t.Fatalf("the orchestrator was called without every check: %q", calls)
	}
	// Tick, password and token: once, with the box and no count.
	form = sentForm(t, e, true)
	rec = e.do("POST", path, form, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/jobs/"+plannedJob)
	if calls := sentCalls(f); len(calls) != 1 || calls[0] != "continue-sent "+plannedJob+" by admin" {
		t.Fatalf("calls %q, want one with the operator's name", calls)
	}
	f.mu.Lock()
	box, cnt := f.contSentBox, f.contSentCnt
	f.mu.Unlock()
	if box != "P143" || cnt != orchestrator.NoConsent {
		t.Fatalf("box %q count %d, want P143 and no count", box, cnt)
	}
	// The token is spent.
	rec = e.do("POST", path, form, c)
	wantCode(t, rec, http.StatusForbidden)
	if len(sentCalls(f)) != 1 {
		t.Fatal("a spent token went through")
	}
	// A posted count reaches the orchestrator; junk matches no count.
	for posted, want := range map[string]int{"3": 3, "tiga": orchestrator.NoConsent - 1} {
		form := withToken(t, e, url.Values{"box": {"P143k"}, "ack_sent": {"1"}, "own_count": {posted}},
			"job_continue_promote:"+plannedJob, "job", 1)
		rec = e.do("POST", path, form, c)
		wantCode(t, rec, http.StatusSeeOther)
		f.mu.Lock()
		cnt = f.contSentCnt
		f.mu.Unlock()
		if cnt != want {
			t.Fatalf("post %q reached the orchestrator as %d, want %d", posted, cnt, want)
		}
	}
}

// TestContinueSentAudited: promote_continue_sent names the operator, the
// job, the candidate and the result; a refusal is audited with its code
// and shown (P279).
func TestContinueSentAudited(t *testing.T) {
	e, f, c := sentEnv(t, sentView("P143"))
	path := "/jobs/" + plannedJob + sentURLPart
	rec := e.do("POST", path, sentForm(t, e, false), c)
	wantCode(t, rec, http.StatusBadRequest)
	rec = e.do("POST", path, sentForm(t, e, true), c)
	wantCode(t, rec, http.StatusSeeOther)
	f.contSentErr = &orchestrator.PromoteSentError{Code: orchestrator.PromoteSentBoxChanged, Master: "db-master"}
	rec = e.do("POST", path, sentForm(t, e, true), c)
	wantCode(t, rec, http.StatusConflict)
	wantBody(t, rec, esc("Keadaan yang ditunjukkan kotak ini tidak terbaca atau sudah berubah, jadi promote ini tidak "+
		"diteruskan dan tidak ada yang diubah. Muat ulang halaman pekerjaan ini: tindakan yang tersedia ada di sana."))
	var got []store.AuditEntry
	for _, a := range withoutConfirms(auditEntries(t, e.st)) {
		if a.Action == actSent {
			got = append(got, a)
		}
	}
	if len(got) != 3 {
		t.Fatalf("audit entries %+v, want three %s", got, actSent)
	}
	for i, want := range []string{`"result":"no_tick"`, `"result":"started"`, `"result":"box_changed"`} {
		a := got[i]
		job := `"job_id_len":32` // a refused entry keeps the job id out of the audit text
		if i == 1 {
			job = `"job_id":"` + plannedJob + `"`
		}
		if a.Username != "admin" || a.TargetKind != "job" || a.TargetID != 1 || !strings.Contains(a.DetailJSON, want) ||
			!strings.Contains(a.DetailJSON, job) || !strings.Contains(a.DetailJSON, `"candidate":2`) {
			t.Fatalf("audit entry %d = %+v", i, a)
		}
	}
	if got[1].Outcome != "ok" || got[0].Outcome == "ok" || got[2].Outcome == "ok" {
		t.Fatalf("outcomes %q %q %q", got[0].Outcome, got[1].Outcome, got[2].Outcome)
	}
}

// TestJobPageSentBoxNotShownWithoutUlangi (M5a): where the page hides
// "Ulangi" (RetryRefused, or a superseded job), P181 and the box, whose
// exits are that button, are not shown as if it were there; the refusal's
// own words are.
func TestJobPageSentBoxNotShownWithoutUlangi(t *testing.T) {
	const refused = "Ulangi ditolak karena alasan uji."
	for _, c := range []struct {
		name string
		view orchestrator.SentBoxView
	}{
		{"notice P181", orchestrator.SentBoxView{JobID: plannedJob, Notice: wantP181Web}},
		{"box P143", sentView("P143")},
	} {
		e, f, cookie := sentEnv(t, c.view)
		f.mu.Lock()
		f.retryRefused = map[string]string{plannedJob: refused}
		f.mu.Unlock()
		rec := e.do("GET", "/jobs/"+plannedJob, nil, cookie)
		wantCode(t, rec, http.StatusOK)
		wantBody(t, rec, esc(refused))
		wantNoBody(t, rec, "data-sent-box", "data-sent-notice", sentURLPart, esc(wantP181Web), esc(wantP143Web))
		f.mu.Lock()
		f.retryRefused = nil
		f.mu.Unlock()
		wantBody(t, e.do("GET", "/jobs/"+plannedJob, nil, cookie), "data-sent-")
	}
}
