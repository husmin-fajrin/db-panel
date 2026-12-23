package web_test

import (
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The decision box and "Buka master" on the job page (Task D11). The texts
// are written out here, not taken from the code.

const (
	actOpenMaster = "promote_open_master"
	wantP149Lead  = "Master db-master tetap terkunci: kandidat db-replika memuat 3 transaksi yang tidak ada di master. " +
		"Panel tidak memilih sendiri dan tidak mengubah apa pun. "
	wantP149aWeb = `db-replika sudah memuat semua isi master: "Teruskan promote" tidak meninggalkan data; "Buka master" meninggalkan transaksi itu di db-replika.`
	wantP149bWeb = `db-replika belum memuat semua isi master, jadi promote ke sana belum bisa dituntaskan. "Buka master" meninggalkan transaksi itu di db-replika. Bila transaksi itu mungkin diperlukan, hubungi administrator MySQL sebelum memilih.`
	wantP150Btn  = "Buka master db-master; tinggalkan transaksi db-replika"
	wantP150Dlg  = "Buka master db-master lagi? Aplikasi bisa menulis ke sana lagi. 3 transaksi yang hanya ada di db-replika tidak ikut ke master: tetap tersimpan di db-replika sampai server itu di-Resync. Sesudah master dibuka, promote ke db-replika tidak bisa lagi dituntaskan, dan replikasinya ditahan."
	wantP150Tick = "Saya mengerti 3 transaksi itu tidak ada di master."
	wantP157Web  = "Kandidat db-replika memuat transaksi yang tidak ada di master, dan agent db-master terlalu lama untuk membuka master dari panel. Perbarui agent itu lalu buka pekerjaan ini lagi; atau hubungi administrator MySQL: master dibuka di servernya dengan sudo dbpanel agent unlock-master, hanya sesudah memastikan transaksi kandidat itu tidak diperlukan dan MySQL kandidat terbaca baca-saja di servernya sendiri."
	wantP155Own  = "Server ini memuat 2 transaksi yang tidak ada di master; Resync menghapusnya."
	wantP155May  = "Server ini mungkin memuat transaksi yang tidak ada di master; Resync menghapusnya."
)

func esc(s string) string { return template.HTMLEscapeString(s) }

func theBox(hasAll bool) orchestrator.UnsentBox {
	return orchestrator.UnsentBox{Show: true, JobID: plannedJob, Master: "db-master", Candidate: "db-replika",
		OwnCount: 3, CandidateHasAll: hasAll, CandidateGTID: "u:1-3"}
}

// boxEnv is a job page of a failed planned promote in the box's state.
func boxEnv(t *testing.T, box orchestrator.UnsentBox) (*env, *fakeOrch, *http.Cookie) {
	t.Helper()
	e, f, _ := controlEnv(t)
	failedPlanned(t, e, plannedJob)
	f.unlockOffered = map[string]bool{plannedJob: true}
	f.unsentBox = map[string]orchestrator.UnsentBox{plannedJob: box}
	f.retryRefused = map[string]string{plannedJob: "Master db-master mungkin masih terkunci oleh promote ini. Tekan \"Buka kunci promote\" dulu"}
	return e, f, e.cookie()
}

// TestJobPageShowsUnsentBox: P149 with P149a or P149b, the button, the
// dialog text and the tick of P150; the box replaces "Buka kunci promote"
// (and T9) and T12b.
func TestJobPageShowsUnsentBox(t *testing.T) {
	e, f, c := boxEnv(t, theBox(true))
	rec := e.do("GET", "/jobs/"+plannedJob, nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, esc(wantP149Lead+wantP149aWeb), esc(wantP150Btn), esc(wantP150Dlg), esc(wantP150Tick),
		`action="/jobs/`+plannedJob+`/open-master"`, `name="ack_own"`, `data-confirm-action="job_open_master:`+plannedJob+`"`,
		`<input type="hidden" name="own_count" value="3">`)
	wantNoBody(t, rec, `action="/jobs/`+plannedJob+`/unlock-lock"`, ">Buka kunci promote<", "mungkin masih terkunci oleh promote ini")

	f.mu.Lock()
	f.unsentBox[plannedJob] = theBox(false)
	f.mu.Unlock()
	rec = e.do("GET", "/jobs/"+plannedJob, nil, c)
	wantBody(t, rec, esc(wantP149Lead+wantP149bWeb))
	wantNoBody(t, rec, esc(wantP149aWeb))

	// The live read shows no box: the page is as before it.
	f.mu.Lock()
	f.unsentBox = nil
	f.mu.Unlock()
	rec = e.do("GET", "/jobs/"+plannedJob, nil, c)
	wantBody(t, rec, `action="/jobs/`+plannedJob+`/unlock-lock"`, ">Buka kunci promote<", "mungkin masih terkunci oleh promote ini")
	wantNoBody(t, rec, "open-master", esc(wantP150Btn))
}

// TestJobPageUnsentBoxOldAgent: P157 in place of the box, no button.
func TestJobPageUnsentBoxOldAgent(t *testing.T) {
	box := theBox(true)
	box.OldAgent = "db-master"
	e, _, c := boxEnv(t, box)
	rec := e.do("GET", "/jobs/"+plannedJob, nil, c)
	wantBody(t, rec, esc(wantP157Web))
	wantNoBody(t, rec, "open-master", "unlock-lock", esc(wantP150Btn))
}

func openMasterForm(t *testing.T, e *env, tick bool) url.Values {
	t.Helper()
	form := url.Values{}
	if tick {
		form.Set("ack_own", "1")
	}
	return withToken(t, e, form, "job_open_master:"+plannedJob, "job", 1)
}

// TestOpenMasterPostsTheShownCount: the count of the dialog travels with the
// post and reaches the orchestrator untouched (it is only compared there); a
// post without it or with junk goes on as 0, which the orchestrator refuses.
func TestOpenMasterPostsTheShownCount(t *testing.T) {
	for name, posted := range map[string]string{"shown": "3", "missing": "", "junk": "tiga"} {
		t.Run(name, func(t *testing.T) {
			e, f, c := boxEnv(t, theBox(true))
			form := openMasterForm(t, e, true)
			if posted != "" {
				form.Set("own_count", posted)
			}
			rec := e.do("POST", "/jobs/"+plannedJob+"/open-master", form, c)
			wantCode(t, rec, http.StatusSeeOther)
			want := 0
			if posted == "3" {
				want = 3
			}
			f.mu.Lock()
			got := f.openCount
			f.mu.Unlock()
			if got != want {
				t.Fatalf("OpenMaster got count %d, want %d", got, want)
			}
		})
	}
}

func openMasterCalls(f *fakeOrch) []string {
	var out []string
	for _, c := range f.callList() {
		if strings.HasPrefix(c, "open-master") {
			out = append(out, c)
		}
	}
	return out
}

// TestOpenMasterNeedsPasswordTokenAndTick: every check is the handler's.
func TestOpenMasterNeedsPasswordTokenAndTick(t *testing.T) {
	e, f, c := boxEnv(t, theBox(true))
	// No token.
	rec := e.do("POST", "/jobs/"+plannedJob+"/open-master", url.Values{"ack_own": {"1"}}, c)
	wantCode(t, rec, http.StatusForbidden)
	wantBody(t, rec, "Konfirmasi tidak berlaku")
	// A token without the tick: refused with the tick's message, nothing sent.
	form := openMasterForm(t, e, false)
	rec = e.do("POST", "/jobs/"+plannedJob+"/open-master", form, c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, esc(`Centang kotak persetujuan di bawah tombol "Buka master" untuk melanjutkan.`))
	// A token of another action or another job.
	for name, tok := range map[string]string{
		"other action": confirmToken(t, e, "job_retry:"+plannedJob, "job", 1),
		"other job":    confirmToken(t, e, "job_open_master:"+newerJob, "job", 1),
	} {
		rec = e.do("POST", "/jobs/"+plannedJob+"/open-master", url.Values{"ack_own": {"1"}, "confirm_token": {tok}}, c)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: status %d, want 403", name, rec.Code)
		}
	}
	// A token without the password (the session's window) is refused: this
	// action asks the password every time.
	rec = e.do("POST", "/confirm", confirmForm("job_open_master:"+plannedJob, "job", 1, ""), c)
	if rec.Code == http.StatusOK { // the window may be open: the heavy consumer refuses its token
		var tok struct{ Token string }
		_ = json.Unmarshal(rec.Body.Bytes(), &tok)
		rec = e.do("POST", "/jobs/"+plannedJob+"/open-master", url.Values{"ack_own": {"1"}, "confirm_token": {tok.Token}}, c)
		wantCode(t, rec, http.StatusForbidden)
	}
	if calls := openMasterCalls(f); len(calls) != 0 {
		t.Fatalf("the orchestrator was called without every check: %q", calls)
	}
	// Password, token and tick: it goes through, once.
	form = openMasterForm(t, e, true)
	rec = e.do("POST", "/jobs/"+plannedJob+"/open-master", form, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/jobs/"+plannedJob+"?pesan=kunci-promote-dibuka")
	if calls := openMasterCalls(f); len(calls) != 1 || calls[0] != "open-master "+plannedJob+" by admin" {
		t.Fatalf("calls %q, want one with the operator's name", calls)
	}
	// The token is spent.
	rec = e.do("POST", "/jobs/"+plannedJob+"/open-master", form, c)
	wantCode(t, rec, http.StatusForbidden)
	if len(openMasterCalls(f)) != 1 {
		t.Fatal("a spent token went through")
	}
}

// TestOpenMasterAudited: the entry names the operator, the job, the
// candidate and the result; a refusal is audited with its code.
func TestOpenMasterAudited(t *testing.T) {
	e, f, c := boxEnv(t, theBox(true))
	rec := e.do("POST", "/jobs/"+plannedJob+"/open-master", openMasterForm(t, e, true), c)
	wantCode(t, rec, http.StatusSeeOther)
	f.openErr = &orchestrator.UnlockLockError{Code: orchestrator.UnlockOpenRefused, Master: "db-master", Candidate: "db-replika",
		AgentText: "Pesan dari agent db-master (bukan dari panel): isi kandidat berubah"}
	rec = e.do("POST", "/jobs/"+plannedJob+"/open-master", openMasterForm(t, e, true), c)
	wantCode(t, rec, http.StatusConflict)
	wantBody(t, rec, esc("Agent master db-master tidak membuka kunci. Pesan dari agent db-master (bukan dari panel): isi kandidat berubah. "+
		"Master db-master tetap terkunci dan db-replika tetap ditahan. Pilihan di halaman ini masih berlaku."))
	var got []store.AuditEntry
	for _, a := range withoutConfirms(auditEntries(t, e.st)) {
		if a.Action == actOpenMaster {
			got = append(got, a)
		}
	}
	if len(got) != 2 {
		t.Fatalf("audit entries %+v, want two %s", got, actOpenMaster)
	}
	// A refused action's strings are kept as lengths (job_id_len).
	for i, want := range []struct{ outcome, result, job string }{{"ok", `"result":"opened"`, `"job_id":"` + plannedJob + `"`},
		{"", `"result":"open_refused"`, `"job_id_len":32`}} {
		a := got[i]
		if a.Username != "admin" || a.TargetKind != "job" || a.TargetID != 1 || !strings.Contains(a.DetailJSON, want.result) ||
			!strings.Contains(a.DetailJSON, want.job) || !strings.Contains(a.DetailJSON, `"candidate":2`) ||
			(want.outcome != "" && a.Outcome != want.outcome) || (want.outcome == "" && a.Outcome == "ok") {
			t.Fatalf("audit entry %d = %+v", i, a)
		}
	}
}

// TestResyncDialogP155: the Resync dialog of a held server says how many
// transactions it holds that the master lacks (from the last reports), or
// that it may hold some when the sets cannot be read.
func TestResyncDialogP155(t *testing.T) {
	e, f, mon := controlEnv(t)
	c := e.cookie()
	const m = "3e11fa47-71ca-11e1-9e33-c80aa9429562"
	view := heldReplicaView()
	view.Snap.GTIDExecuted = m + ":1-120,5a33bc69-93ec-33a3-b0e1-e02cc1641784:1-2"
	mon.setView(view)
	mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster, Snap: &proto.HealthSnapshot{MySQLOK: true, GTIDExecuted: m + ":1-120"}})
	f.held = map[int64]orchestrator.HeldView{2: {Held: true, Since: heldAt, Exit: orchestrator.HeldExitStart}}
	rec := e.do("GET", "/replicas/2", nil, c)
	wantBody(t, rec, esc(wantP155Own))
	wantNoBody(t, rec, esc(wantP155May))

	// A set that cannot be read: the second form.
	view.Snap.GTIDExecuted = "not a set"
	mon.setView(view)
	rec = e.do("GET", "/replicas/2", nil, c)
	wantBody(t, rec, esc(wantP155May))
	wantNoBody(t, rec, esc(wantP155Own))

	// A server that is not held: no such line.
	f.held = nil
	rec = e.do("GET", "/replicas/2", nil, c)
	wantNoBody(t, rec, "Resync menghapusnya")
}

// TestPromoteScreenT12cPointerInBoxState: the promote screen shows the same
// T12c the start refuses with.
func TestPromoteScreenT12cPointerInBoxState(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	failedPlanned(t, e, plannedJob)
	f.lockRecords = []orchestrator.LockRecord{{JobID: plannedJob, MasterID: 1, CandidateID: 2}}
	f.boxState = map[string]bool{plannedJob: true}
	f.setView(plannedView())
	rec := e.do("GET", "/masters/1/promote", nil, c)
	wantBody(t, rec, esc(fmt.Sprintf("Buka pekerjaan promote %s dan pilih salah satu tindakan di sana dulu.", plannedJob)))
	wantNoBody(t, rec, esc(`Tekan "Buka kunci promote" pada pekerjaan promote`))
	// Known not to be the box: today's ending.
	f.boxState = map[string]bool{plannedJob: false}
	rec = e.do("GET", "/masters/1/promote", nil, c)
	wantBody(t, rec, esc(`Tekan "Buka kunci promote" pada pekerjaan promote `+plannedJob))
	// Unknown (nothing read it): P256, which names no button.
	f.boxState = nil
	rec = e.do("GET", "/masters/1/promote", nil, c)
	wantBody(t, rec, esc(fmt.Sprintf("Buka pekerjaan promote %s: tindakan yang tersedia ada di sana.", plannedJob)))
	wantNoBody(t, rec, esc(`Tekan "Buka kunci promote" pada pekerjaan promote`))
}

var _ = web.ActJobOpenMaster

// TestJobPageClaimedKeepsTeruskanPromote: with the lock claimed the decision
// box still offers "Teruskan promote", which finishes a claimed promote, also
// of a canceled job; "Buka master", "Buka kunci promote" and Ulangi, which
// would all be refused, are not there.
func TestJobPageClaimedKeepsTeruskanPromote(t *testing.T) {
	const (
		wantP487 = `Kandidat db-replika memuat 3 transaksi yang tidak ada di master dan sudah memuat semua isi master: "Teruskan promote" menuntaskan promote ini tanpa meninggalkan data.`
		wantP488 = `Kandidat db-replika memuat 3 transaksi yang tidak ada di master, dan master memuat transaksi yang belum ada di kandidat, jadi panel tidak bisa menuntaskan promote ini. Membuka master meninggalkan transaksi kandidat itu: hubungi administrator MySQL sebelum memilih.`
		wantP489 = `Kandidat db-replika memuat 3 transaksi yang tidak ada di master, dan agent db-master terlalu lama untuk "Teruskan promote". Perbarui agent itu lalu buka pekerjaan ini lagi.`
	)
	claim := func(f *fakeOrch) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.retryRefused = nil // Ulangi of a claimed lock passes T12b
		f.lockRecords = []orchestrator.LockRecord{{JobID: plannedJob}}
		f.claims = map[int64]orchestrator.ClaimState{1: {Known: true, Claimed: true, Why: "sesi sewa terputus"}}
	}
	refused := []string{"/open-master", "/unlock-lock", ">Buka kunci promote<", ">Ulangi dari tahap ini<", esc(wantP149Lead)}
	continueForm := `action="/jobs/` + plannedJob + `/continue-promote"`

	e, f, c := boxEnv(t, theBox(true))
	claim(f)
	rec := e.do("GET", "/jobs/"+plannedJob, nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, esc(wantP487), continueForm, `<input type="hidden" name="own_count" value="3">`, "data-claimed-box", esc(wantP485))
	wantNoBody(t, rec, refused...)

	// Canceled: the same, "Teruskan promote" reopens the job.
	if err := e.st.ReopenJob(plannedJob, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpdateJob(plannedJob, store.JobCanceled, 0, "dibatalkan", time.Now()); err != nil {
		t.Fatal(err)
	}
	rec = e.do("GET", "/jobs/"+plannedJob, nil, c)
	wantBody(t, rec, esc(wantP487), continueForm, esc(wantP485))
	wantNoBody(t, rec, refused...)

	old := theBox(true)
	old.OldAgent = "db-master"
	for want, box := range map[string]orchestrator.UnsentBox{wantP488: theBox(false), wantP489: old} {
		e, f, c := boxEnv(t, box)
		claim(f)
		rec := e.do("GET", "/jobs/"+plannedJob, nil, c)
		wantBody(t, rec, esc(want), esc(wantP485))
		wantNoBody(t, rec, append(refused, continueForm)...)
	}
}
