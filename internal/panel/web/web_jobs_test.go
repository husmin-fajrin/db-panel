package web_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestJobDetailTimeline: the job's steps are a vertical timeline, each
// step with a status icon in its tone; the running step is highlighted;
// the log is a Space Mono block and the list's times are Space Mono.
func TestJobDetailTimeline(t *testing.T) {
	e, _, _ := newMySQLEnv(t)
	c := e.cookie()
	e.pairedOnline(t, "db-utama")
	now := time.Now()
	newTestJob(t, e.st, waitingJob, orchestrator.KindPrepareMaster, "Periksa master", "Mulai ulang MySQL", "Verifikasi", "Lewat")
	e.st.SetStep(waitingJob, 0, store.StepDone, "", now)
	e.st.SetStep(waitingJob, 1, store.StepRunning, "", now)
	e.st.SetStep(waitingJob, 3, store.StepSkipped, "", now)
	if err := e.st.UpdateJob(waitingJob, store.JobRunning, 1, "", now); err != nil {
		t.Fatal(err)
	}
	rec := e.do("GET", "/jobs/"+waitingJob, nil, c)
	wantCode(t, rec, http.StatusOK)
	body := rec.Body.String()
	list := between(body, `<ol class="timeline`, "</ol>")
	if list == "" {
		t.Fatalf("steps are not an <ol class=\"timeline\">")
	}
	for i, want := range []struct{ status, tone string }{
		{store.StepDone, "success"}, {store.StepRunning, "primary"}, {store.StepPending, "neutral"}, {store.StepSkipped, "neutral"},
	} {
		li := between(list, `data-step="`+string(rune('0'+i))+`"`, "</li>")
		if !strings.Contains(li, `data-langkah="`+want.status+`"`) {
			t.Errorf("step %d = %q, want status %s", i, li, want.status)
		}
		if !strings.Contains(li, `langkah-ikon"`) || !strings.Contains(li, "<svg") {
			t.Errorf("step %d has no status icon: %q", i, li)
		}
	}
	// The icon's tone follows the status (CSS on data-langkah), for
	// every status a step can take.
	css := readCSS(t)
	for status, tone := range map[string]string{store.StepDone: "success", store.StepRunning: "primary",
		store.StepWaiting: "warning", store.StepFailed: "error", store.StepPending: "neutral", store.StepSkipped: "neutral"} {
		if !strings.Contains(css, `[data-langkah=`+status+`]`) {
			t.Errorf("app.css has no rule for step status %s (%s)", status, tone)
		}
	}
	// The running step is highlighted.
	if li := between(list, `data-step="1"`, "</li>"); !strings.Contains(li, "bg-primary/5") {
		t.Errorf("running step not highlighted: %q", li)
	}
	if li := between(list, `data-step="0"`, "</li>"); strings.Contains(li, "bg-primary/5") {
		t.Errorf("done step highlighted: %q", li)
	}
	// Log in a Space Mono block.
	if box := between(body, "Log</h2>", "data-job-log "); !strings.Contains(box, "mono") {
		t.Errorf("log block is not Space Mono: %q", box)
	}
	// The list's times in Space Mono 12 px.
	rec = e.do("GET", "/jobs", nil, c)
	wantCode(t, rec, http.StatusOK)
	if row := between(rec.Body.String(), `href="/jobs/`+waitingJob+`"`, "</tr>"); strings.Count(row, `<td class="mono text-xs whitespace-nowrap`) != 2 {
		t.Errorf("Dibuat/Selesai not in Space Mono 12 px: %q", row)
	}
	// At 390 px: Status is the second column and Selesai shows only from md.
	head := between(rec.Body.String(), "<thead>", "</thead>")
	if !strings.Contains(head, `<th>Pekerjaan</th><th>Status</th><th>Server</th><th>Dibuat</th><th class="hidden md:table-cell">Selesai</th>`) {
		t.Errorf("job table head is not Pekerjaan, Status, Server, Dibuat, Selesai (md+): %q", head)
	}
	row := between(rec.Body.String(), `href="/jobs/`+waitingJob+`"`, "</tr>")
	if i, j := strings.Index(row, "lencana"), strings.Index(row, `href="/servers/`); i < 0 || j < 0 || i > j {
		t.Errorf("status badge is not before the server: %q", row)
	}
	if !strings.Contains(row, `<td class="mono text-xs whitespace-nowrap hidden md:table-cell">`) {
		t.Errorf("Selesai cell is not hidden below md: %q", row)
	}
}

// readCSS is the built web/static/app.css without quotes, so selectors
// read the same minified or not.
func readCSS(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../../web/static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(b), `"`, "")
}

// storeJob stores a job of kind on serverID with params, at status at its
// last step.
func storeJob(t *testing.T, st *store.Store, id, kind string, serverID int64, params, status string, steps ...string) {
	t.Helper()
	if err := st.CreateJob(store.Job{ID: id, Kind: kind, ServerID: serverID, ParamsJSON: params, CreatedAt: time.Now()},
		steps); err != nil {
		t.Fatal(err)
	}
	last := len(steps) - 1
	stepStatus := map[string]string{store.JobFailed: store.StepFailed, store.JobWaiting: store.StepWaiting}[status]
	if err := st.SetStep(id, last, stepStatus, "pesan tahap", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateJob(id, status, last, "gagal menyalin", time.Now()); err != nil {
		t.Fatal(err)
	}
}

// jobStatus is the stored status of job id.
func jobStatus(t *testing.T, st *store.Store, id string) string {
	t.Helper()
	j, _, err := st.GetJob(id)
	if err != nil {
		t.Fatal(err)
	}
	return j.Status
}

// lastAck is the JobAck of the last Approve or Retry.
func (f *fakeOrch) lastAck(t *testing.T) orchestrator.JobAck {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.acks) == 0 {
		t.Fatal("no Approve or Retry reached the orchestrator")
	}
	return f.acks[len(f.acks)-1]
}

const (
	resyncJob  = "1111111111111111111111111111111a"
	resyncJob2 = "1111111111111111111111111111111b"
)

// failedResyncJob stores a resync of the replica (server 2) that failed at
// Salin data, dropping wipe; the orchestrator calls it a dropping job.
func failedResyncJob(t *testing.T, e *env, f *fakeOrch, id string, wipe ...string) {
	t.Helper()
	resyncJobIn(t, e, f, id, store.JobFailed, wipe...)
}

// resyncJobIn is failedResyncJob's job stored with status.
func resyncJobIn(t *testing.T, e *env, f *fakeOrch, id, status string, wipe ...string) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"master_server_id": 1, "resync": true, "wipe_list": wipe})
	storeJob(t, e.st, id, orchestrator.KindResyncReplica, 2, string(b), status,
		"Periksa master", "Periksa server tujuan", "Siapkan replika", "Salin data")
	f.mu.Lock()
	if f.drops == nil {
		f.drops = map[string]bool{}
	}
	f.drops[id] = true
	f.mu.Unlock()
}

// retryButton is the confirming button of the retry dialog of job id on
// serverID.
func retryButton(id string, serverID int) string {
	return fmt.Sprintf(`data-confirm-action="job_retry:%s" data-confirm-kind="job" data-confirm-id="%d" data-confirm-danger="1"`,
		id, serverID)
}

// TestRetryResyncFailedAtCopyNeedsToken (spec 5.10): "Ulangi" of a resync
// that failed while copying opens a dialog; a post without a token is
// refused with 403 on the job page and the job stays failed; with a token
// the orchestrator gets a confirmed Retry.
func TestRetryResyncFailedAtCopyNeedsToken(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	failedResyncJob(t, e, f, resyncJob, "gudang", "toko")

	rec := e.do("GET", "/jobs/"+resyncJob, nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `action="/jobs/`+resyncJob+`/retry/prepare"`, "Ulangi dari tahap ini", `x-data="openDialog"`,
		`data-open="false"`, retryButton(resyncJob, 2))

	rec = e.do("POST", "/jobs/"+resyncJob+"/retry", url.Values{}, c)
	wantCode(t, rec, http.StatusForbidden)
	wantBody(t, rec, msgConfirmInvalid, "Resync ulang", "Salin data")
	wantCalls(t, f)
	if s := jobStatus(t, e.st, resyncJob); s != store.JobFailed {
		t.Fatalf("job status after a refused retry = %s", s)
	}

	form := withToken(t, e, url.Values{}, "job_retry:"+resyncJob, "job", 2)
	rec = e.do("POST", "/jobs/"+resyncJob+"/retry", form, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/jobs/"+resyncJob)
	wantCalls(t, f, "retry "+resyncJob)
	if ack := f.lastAck(t); !ack.Confirmed || len(ack.WipeOnly) != 0 || ack.AcceptConnections {
		t.Fatalf("ack = %+v", ack)
	}
}

// TestRetryDialogRegroupsAndAsksWipeOnly (spec 5.6): /retry/prepare reads
// the replica's and the master's databases again; the dialog groups the
// job's wipe list on them and asks for each replica-only database; the
// retry needs every one acknowledged, and only those of the list.
func TestRetryDialogRegroupsAndAsksWipeOnly(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	f.results = map[int64]proto.ConnectResult{
		1: {Databases: shopDatabases},
		2: {Databases: append(slices.Clone(shopDatabases), proto.DatabaseInfo{Name: "arsip <lama>"})},
	}
	failedResyncJob(t, e, f, resyncJob, "arsip <lama>", "gudang", "toko")

	rec := e.do("POST", "/jobs/"+resyncJob+"/retry/prepare", url.Values{}, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/jobs/"+resyncJob+"?buka=ulangi")
	wantCalls(t, f, "refresh 2", "refresh 1")

	rec = e.follow("/jobs/"+resyncJob+"?buka=ulangi", c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `data-open="true"`, "ada di master, disalin ulang", "hanya di replika, isinya hilang permanen",
		`<input type="checkbox" name="wipe_only[]" value="arsip &lt;lama&gt;" class="checkbox checkbox-sm" required>`,
		`action="/jobs/`+resyncJob+`/retry"`, retryButton(resyncJob, 2))
	wantNoBody(t, rec, `name="wipe_only[]" value="toko"`, `name="wipe_only[]" value="gudang"`, "arsip <lama>")

	retry := func(only ...string) *httptest.ResponseRecorder {
		form := withToken(t, e, url.Values{"wipe_only[]": only}, "job_retry:"+resyncJob, "job", 2)
		return e.do("POST", "/jobs/"+resyncJob+"/retry", form, c)
	}
	for _, only := range [][]string{nil, {"gudang"}, {"arsip <lama>", "lain"}, {"arsip <lama>", "arsip <lama>"}} {
		rec = retry(only...)
		wantCode(t, rec, http.StatusBadRequest)
		wantBody(t, rec, "Daftar database tidak sesuai dengan inventaris")
	}
	wantCalls(t, f, "refresh 2", "refresh 1")
	rec = retry("arsip <lama>")
	wantCode(t, rec, http.StatusSeeOther)
	if ack := f.lastAck(t); !ack.Confirmed || !slices.Equal(ack.WipeOnly, []string{"arsip <lama>"}) {
		t.Fatalf("ack = %+v", ack)
	}

	// A refresh that fails opens nothing and says why.
	f.refreshErr = map[int64]error{1: errors.New("agent master tidak terhubung")}
	rec = e.do("POST", "/jobs/"+resyncJob+"/retry/prepare", url.Values{}, c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, "agent master tidak terhubung", `data-open="false"`)
}

// TestApproveLeftoverNeedsToken: approving the drop of an earlier
// attempt's leftovers needs a job_approve token for that job.
func TestApproveLeftoverNeedsToken(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	const id = "2222222222222222222222222222222a"
	waitingJobFor(t, e.st, id, orchestrator.KindCreateReplica, orchestrator.WaitWipe)
	f.drops = map[string]bool{id: true}

	rec := e.do("GET", "/jobs/"+id, nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `x-data="confirmApproval"`, `action="/jobs/`+id+`/approve"`,
		`data-confirm-action="job_approve:`+id+`" data-confirm-kind="job" data-confirm-id="1" data-confirm-danger="1"`)

	rec = e.do("POST", "/jobs/"+id+"/approve", withShown(e, id, url.Values{}), c)
	wantCode(t, rec, http.StatusForbidden)
	wantBody(t, rec, msgConfirmInvalid, "Ya, hapus dan salin ulang")
	wantCalls(t, f)
	// A retry token does not approve.
	rec = e.do("POST", "/jobs/"+id+"/approve", withShown(e, id, withToken(t, e, url.Values{}, "job_retry:"+id, "job", 1)), c)
	wantCode(t, rec, http.StatusForbidden)
	wantCalls(t, f)

	rec = e.do("POST", "/jobs/"+id+"/approve", withToken(t, e, url.Values{}, "job_approve:"+id, "job", 1), c)
	wantCode(t, rec, http.StatusSeeOther)
	wantCalls(t, f, "approve "+id)
	if ack := f.lastAck(t); !ack.Confirmed {
		t.Fatalf("ack = %+v", ack)
	}
}

// TestRetryRebuildRechecksConnections: the retry dialog of the old master's
// rebuild reads its connections and asks for the acknowledgement while any
// remain; the orchestrator's refusal comes back as 400.
func TestRetryRebuildRechecksConnections(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	const id = "3333333333333333333333333333333a"
	storeJob(t, e.st, id, orchestrator.KindCreateReplica, 1, `{"master_server_id":2,"rebuild_old_master":true}`,
		store.JobFailed, "Periksa master", "Periksa server tujuan")
	f.drops = map[string]bool{id: true}
	f.connections = map[int64]proto.ConnectionsResult{1: {Typed: true, TakenAt: time.Now(),
		Rows: []proto.ConnectionRow{{Host: "10.0.0.9", User: "app", Count: 2, Kind: "sql"}}}}

	rec := e.do("GET", "/jobs/"+id, nil, c)
	wantCode(t, rec, http.StatusOK)
	if f.connCalls[1] != 0 {
		t.Fatal("the job page read the connections without the retry dialog")
	}
	wantNoBody(t, rec, `name="accept_connections"`)

	rec = e.follow("/jobs/"+id+"?buka=ulangi", c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `name="accept_connections" value="1" required`, "Saya paham 2 koneksi masih ada dan tulisannya hilang",
		retryButton(id, 1))

	// A complete, empty list asks for nothing.
	f.connections[1] = proto.ConnectionsResult{Typed: true, TakenAt: time.Now()}
	rec = e.follow("/jobs/"+id+"?buka=ulangi", c)
	wantNoBody(t, rec, `name="accept_connections"`)

	f.err = orchestrator.ErrConnectionsRemain
	rec = e.do("POST", "/jobs/"+id+"/retry", withToken(t, e, url.Values{}, "job_retry:"+id, "job", 1), c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, orchestrator.ErrConnectionsRemain.Error())
	if ack := f.lastAck(t); !ack.Confirmed || ack.AcceptConnections {
		t.Fatalf("ack = %+v", ack)
	}
	f.err = nil
	form := withToken(t, e, url.Values{"accept_connections": {"1"}}, "job_retry:"+id, "job", 1)
	wantCode(t, e.do("POST", "/jobs/"+id+"/retry", form, c), http.StatusSeeOther)
	if ack := f.lastAck(t); !ack.Confirmed || !ack.AcceptConnections {
		t.Fatalf("ack = %+v", ack)
	}
}

// TestApproveRebuildRechecksConnections (SP-1): the approve dialog of the
// old master's rebuild reads its connections and asks for the
// acknowledgement while any remain, tied to the approve form; the
// approval forwards it, and the orchestrator's refusal comes back as 400.
func TestApproveRebuildRechecksConnections(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	const id = "3333333333333333333333333333333b"
	storeJob(t, e.st, id, orchestrator.KindCreateReplica, 1, `{"master_server_id":2,"rebuild_old_master":true,"wait_reason":"wipe"}`,
		store.JobWaiting, "Periksa master", "Periksa server tujuan")
	f.drops = map[string]bool{id: true}
	f.connections = map[int64]proto.ConnectionsResult{1: {Typed: true, TakenAt: time.Now(),
		Rows: []proto.ConnectionRow{{Host: "10.0.0.9", User: "app", Count: 2, Kind: "sql"}}}}

	rec := e.do("GET", "/jobs/"+id, nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `name="accept_connections" value="1" form="form-setujui" required`,
		"Saya paham 2 koneksi masih ada dan tulisannya hilang")

	// A complete, empty list asks for nothing.
	f.connections[1] = proto.ConnectionsResult{Typed: true, TakenAt: time.Now()}
	rec = e.do("GET", "/jobs/"+id, nil, c)
	wantNoBody(t, rec, `name="accept_connections"`)

	f.err = orchestrator.ErrConnectionsRemain
	rec = e.do("POST", "/jobs/"+id+"/approve", withToken(t, e, url.Values{}, "job_approve:"+id, "job", 1), c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, orchestrator.ErrConnectionsRemain.Error())
	if ack := f.lastAck(t); !ack.Confirmed || ack.AcceptConnections {
		t.Fatalf("ack = %+v", ack)
	}
	f.err = nil
	form := withToken(t, e, url.Values{"accept_connections": {"1"}}, "job_approve:"+id, "job", 1)
	wantCode(t, e.do("POST", "/jobs/"+id+"/approve", form, c), http.StatusSeeOther)
	if ack := f.lastAck(t); !ack.Confirmed || !ack.AcceptConnections {
		t.Fatalf("ack = %+v", ack)
	}
}

// TestWipeApprovalListsEveryName (SP-5): the approve dialog of a WaitWipe
// wait lists every database it drops from the job's state, also when the
// step message was cut.
func TestWipeApprovalListsEveryName(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	const id = "3333333333333333333333333333333c"
	var names []string
	for i := range 300 {
		names = append(names, fmt.Sprintf("database_rumah_sakit_%04d", i))
	}
	b, _ := json.Marshal(map[string]any{"master_server_id": 2, "wait_reason": "wipe", "wait_list": names})
	storeJob(t, e.st, id, orchestrator.KindCreateReplica, 1, string(b), store.JobWaiting, "Periksa master", "Periksa server tujuan")
	f.drops = map[string]bool{id: true}
	rec := e.do("GET", "/jobs/"+id, nil, c)
	wantCode(t, rec, http.StatusOK)
	for _, n := range []string{names[0], names[150], names[299]} {
		wantBody(t, rec, ">"+n+"<")
	}
	wantBody(t, rec, "Semua 300 database yang dihapus")
}

// TestPromoteRetryStillTokenless: jobs that drop nothing keep their plain buttons and need no token: a planned
// promote once mysql.promote was sent (a planned one before it needs a
// token, TestGateRefusesPlannedRetryBeforeTokenIsConsumed), and a promote
// of either kind past the point of no return (an emergency one that failed before it offers no Ulangi,
// TestPromoteRetryRefusedHidesButton).
func TestPromoteRetryStillTokenless(t *testing.T) {
	tokenlessRetry(t, orchestrator.KindPromotePlanned, `{"promote_sent":true}`)
	tokenlessRetry(t, orchestrator.KindPromotePlanned, `{"promote_sent":true,"past_point":true}`)
	tokenlessRetry(t, orchestrator.KindPromoteEmergency, `{"promote_sent":true}`)
}

// TestPromoteRetryRefusedHidesButton (PC-1): an emergency promote job that
// failed before the master was replaced offers no Ulangi; the page says why
// and where to start a new promote. Past the point (tokenlessRetry) it does.
func TestPromoteRetryRefusedHidesButton(t *testing.T) {
	e, f, _ := controlEnv(t)
	const id = "4444444444444444444444444444444b"
	storeJob(t, e.st, id, orchestrator.KindPromoteEmergency, 1, `{}`, store.JobFailed, "Tahap")
	f.retryRefused = map[string]string{id: orchestrator.ErrPromoteRetryBeforePoint.Error()}
	rec := e.do("GET", "/jobs/"+id, nil, e.cookie())
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "Promote ini gagal sebelum master diganti. &#34;Ulangi dari tahap ini&#34; tidak tersedia untuk keadaan ini: "+
		"mulai promote baru dari halaman master.")
	wantNoBody(t, rec, `action="/jobs/`+id+`/retry"`, "/retry/prepare", ">Ulangi dari tahap ini<")
}

func tokenlessRetry(t *testing.T, kind, params string) {
	t.Helper()
	e, f, _ := controlEnv(t)
	c := e.cookie()
	const id = "4444444444444444444444444444444a"
	storeJob(t, e.st, id, kind, 1, params, store.JobFailed, "Tahap")
	rec := e.do("GET", "/jobs/"+id, nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `<form method="post" action="/jobs/`+id+`/retry"><button type="submit" class="btn btn-primary">Ulangi dari tahap ini</button></form>`)
	wantNoBody(t, rec, "data-confirm-action=\"job_", "/retry/prepare")
	rec = e.do("POST", "/jobs/"+id+"/retry", url.Values{}, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantCalls(t, f, "retry "+id)
	if ack := f.lastAck(t); ack.Confirmed {
		t.Fatalf("ack = %+v", ack)
	}
}

// TestApproveLoadRefusalLinksJob (review C1, K13): an approval of a
// waiting load the orchestrator refuses with T15b shows that text on the
// job page with the promote job it names as a link.
func TestApproveLoadRefusalLinksJob(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	const id, promote = "2222222222222222222222222222222b", "44444444444444444444444444444444"
	waitingJobFor(t, e.st, id, orchestrator.KindResyncReplica, orchestrator.WaitWipe)
	f.err = &orchestrator.LockStandsError{Code: "load", Master: "db-master", What: "Resync ulang", JobID: promote}
	rec := e.do("POST", "/jobs/"+id+"/approve", withToken(t, e, url.Values{}, "job_approve:"+id, "job", 1), c)
	wantCode(t, rec, http.StatusConflict)
	wantBody(t, rec, "Master db-master mungkin masih terkunci oleh promote terencana sebelumnya. Resync ulang tidak "+
		"dijalankan selama itu: memuat data membuat replika bisa ditulis sebentar, dan penjaga kunci master bisa "+
		"mengkarantina master. Tekan &#34;Buka kunci promote&#34; pada pekerjaan promote "+
		`<a class="link mono" href="/jobs/`+promote+`">`+promote+`</a> dulu.`)
	wantCalls(t, f, "approve "+id)
}

// plannedRetryJob is a planned promote of master 1 to its replica 2 that
// failed in "Replika mengejar" before mysql.promote was sent, having
// accepted that db-mati (4) is repointed later; the orchestrator says it
// needs a confirmation.
const plannedRetryJob = "5555555555555555555555555555555a"

func failedPlannedPromote(t *testing.T, e *env, f *fakeOrch) {
	t.Helper()
	storeJob(t, e.st, plannedRetryJob, orchestrator.KindPromotePlanned, 1,
		`{"master_server_id":1,"candidate_server_id":2,"promotion_id":1,"accept_unreachable":[4],"lock_tried":true,"lock_unlocked":true}`,
		store.JobFailed, "Buat login pemeriksaan di replika", "Kunci master", "Replika mengejar")
	f.mu.Lock()
	f.confirms = map[string]bool{plannedRetryJob: true}
	f.mu.Unlock()
}

// TestGateRefusesPlannedRetryBeforeTokenIsConsumed (spec 5.1, 5.2 row 1):
// "Ulangi" of a planned promote not sent posted with a valid token while
// a row is red is refused with 409 and G14 before the token is used; a
// backup row that asks for the tick refuses without it (G15); once green
// and ticked the same token is accepted and the orchestrator gets a
// confirmed Retry with the tick. Without a token it is refused (403).
func TestGateRefusesPlannedRetryBeforeTokenIsConsumed(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	failedPlannedPromote(t, e, f)
	path := "/jobs/" + plannedRetryJob + "/retry"

	rec := e.do("POST", path, url.Values{}, c)
	wantCode(t, rec, http.StatusForbidden)
	wantCalls(t, f)

	f.setGate(redDisk)
	form := withToken(t, e, url.Values{}, "job_retry:"+plannedRetryJob, "job", 1)
	rec = e.do("POST", path, form, c)
	wantCode(t, rec, http.StatusConflict)
	wantBody(t, rec, wantG14Disk)
	wantCalls(t, f)
	if got := f.gateInputs(); len(got) == 0 || got[0] != (orchestrator.GateInput{Action: orchestrator.GatePromotePlanned,
		MasterID: 1, TargetID: 2}) {
		t.Fatalf("gate inputs = %+v", got)
	}
	if s := jobStatus(t, e.st, plannedRetryJob); s != store.JobFailed {
		t.Fatalf("job status after a refused retry = %s", s)
	}

	f.setGate(backupUnset)
	rec = e.do("POST", path, form, c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, wantG15)
	wantCalls(t, f)

	form.Set("backup_ack", "1")
	rec = e.do("POST", path, form, c) // the same token
	wantCode(t, rec, http.StatusSeeOther)
	wantCalls(t, f, "retry "+plannedRetryJob)
	if ack := f.lastAck(t); !ack.Confirmed || !ack.BackupAck {
		t.Fatalf("ack = %+v", ack)
	}
}

// TestRetryPlannedPromoteAudit (spec 5.2): Ulangi of a planned promote not
// sent is audited with the fields of its start; Ulangi of a promote past
// the point of no return as a continuation.
func TestRetryPlannedPromoteAudit(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	failedPlannedPromote(t, e, f)
	form := withToken(t, e, url.Values{"backup_ack": {"1"}}, "job_retry:"+plannedRetryJob, "job", 1)
	wantCode(t, e.do("POST", "/jobs/"+plannedRetryJob+"/retry", form, c), http.StatusSeeOther)
	entries := withoutConfirms(auditEntries(t, e.st))
	last := entries[len(entries)-1]
	var detail map[string]any
	if err := json.Unmarshal([]byte(last.DetailJSON), &detail); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"job_id": plannedRetryJob, "kind": orchestrator.KindPromotePlanned, "candidate": float64(2),
		"mode": proto.PromotePlanned, "accept_partial": false, "accept_unreachable": []any{float64(4)},
		"accept_branched": false, "backup_ack": true}
	if last.Action != "job_retry" || last.TargetID != 1 || fmt.Sprint(detail) != fmt.Sprint(want) {
		t.Fatalf("audit = %+v\ndetail %v\nwant   %v", last, detail, want)
	}
	wantNoSecretInDetail(t, last)

	const past = "5555555555555555555555555555555b"
	storeJob(t, e.st, past, orchestrator.KindPromotePlanned, 1, `{"candidate_server_id":2,"promote_sent":true,"past_point":true}`,
		store.JobPartial, "Karantina master lama")
	wantCode(t, e.do("POST", "/jobs/"+past+"/retry", url.Values{}, c), http.StatusSeeOther)
	entries = withoutConfirms(auditEntries(t, e.st))
	last = entries[len(entries)-1]
	detail = nil
	if err := json.Unmarshal([]byte(last.DetailJSON), &detail); err != nil {
		t.Fatal(err)
	}
	if last.Action != "job_retry" || detail["continuation"] != true || detail["job_id"] != past || detail["candidate"] != nil {
		t.Fatalf("audit of the continuation = %+v", last)
	}
}

// TestJobPagePlannedRetryIsConfirmButton: the job page of a planned
// promote not sent lists the gate's red rows, the backup tick when asked,
// and "Ulangi dari tahap ini" as a confirmed button (job_retry), disabled
// while a row is red.
func TestJobPagePlannedRetryIsConfirmButton(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	failedPlannedPromote(t, e, f)
	button := `data-confirm-action="job_retry:` + plannedRetryJob + `"`
	rec := e.do("GET", "/jobs/"+plannedRetryJob, nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `action="/jobs/`+plannedRetryJob+`/retry"`, "data-promote-retry", button,
		`data-confirm-kind="job" data-confirm-id="1" data-confirm-danger="1"`,
		`data-confirm-text="Promote terencana db-replika menjadi master baru menggantikan db-master."`, ">Ulangi dari tahap ini<")
	wantNoBody(t, rec, "/retry/prepare", `name="backup_ack"`, "data-gate-list")
	wantOn(t, rec.Body.String(), button)

	f.setGate(redDisk)
	rec = e.do("GET", "/jobs/"+plannedRetryJob, nil, c)
	body := rec.Body.String()
	wantOff(t, body, button)
	wantBody(t, rec, wantD2, "Belum terpenuhi", "Ruang disk", "Kosongkan ruang")

	f.setGate(backupUnset)
	rec = e.do("GET", "/jobs/"+plannedRetryJob, nil, c)
	wantBody(t, rec, `name="backup_ack" value="1" required`)
	form := between(rec.Body.String(), "data-promote-retry", "</form>")
	if !strings.Contains(form, `name="backup_ack"`) || !strings.Contains(form, button) {
		t.Fatalf("the tick is not in the retry's form:\n%s", form)
	}
}

// TestMasterPageShowsT14ForSentJob (spec 5.2): the Terkunci master's
// planned promote job whose lock record stands sent mysql.promote: no
// "Buka kunci promote", but P46 with its tail T14t and a link to the job;
// "Buka kunci master" stays.
func TestMasterPageShowsT14ForSentJob(t *testing.T) {
	e, f, mon := controlEnv(t)
	c := e.cookie()
	const sentJob = "5555555555555555555555555555555c"
	storeJob(t, e.st, sentJob, orchestrator.KindPromotePlanned, 1,
		`{"master_server_id":1,"candidate_server_id":2,"lock_tried":true,"promote_sent":true}`, store.JobPartial,
		"Kunci master", "Jadikan master baru")
	f.unlockJob, f.unlockSent = sentJob, true
	mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster, Status: monitor.Status{Code: monitor.StatusLocked}})
	// P46 with its tail T14t (the text pass replaced T14 here).
	t14 := fmt.Sprintf(textP46, "db-replika") + " " + fmt.Sprintf(textT14t, "db-master")
	rec := e.do("GET", "/masters/1", nil, c)
	wantBody(t, rec, template.HTMLEscapeString(t14), `href="/jobs/`+sentJob+`"`, "data-promote-sent",
		`action="/masters/1/unlock"`, "Buka kunci master")
	wantNoBody(t, rec, `action="/jobs/`+sentJob+`/unlock-lock"`, ">Buka kunci promote<")
}

// TestRetrySentRefusalShownOnJobPage: "Ulangi" of a sent promote refused
// with T14b: the job page shows the text, with the job as it was.
func TestRetrySentRefusalShownOnJobPage(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	const sentJob = "5555555555555555555555555555555d"
	storeJob(t, e.st, sentJob, orchestrator.KindPromoteEmergency, 1,
		`{"master_server_id":1,"candidate_server_id":2,"promote_sent":true}`, store.JobPartial, "Jadikan master baru")
	over := time.Date(2026, 11, 28, 22, 47, 20, 0, time.Local)
	f.err = &orchestrator.PromoteSentError{Code: orchestrator.PromoteSentRunning, Candidate: "db-replika", Over: over}
	rec := e.do("POST", "/jobs/"+sentJob+"/retry", noForm, c)
	wantCode(t, rec, http.StatusConflict)
	const t14b = `Pekerjaan promote di kandidat db-replika masih berjalan, atau belum terbukti berakhir. Tidak ada yang ` +
		`diubah. Tunggu sebentar, lalu tekan "Ulangi dari tahap ini" lagi. Bila agent kandidat tidak melaporkannya, ` +
		`panel menganggapnya berakhir pukul 28-11-2026 22:47:20.`
	wantBody(t, rec, template.HTMLEscapeString(t14b))
	wantCalls(t, f, "retry "+sentJob)
}

// restartJob is a prepare_master of the master (server 1) waiting for the
// approval of its MySQL restart.
const restartJob = "4444444444444444444444444444444a"

// restartButton is the light confirming button of the restart approval of
// restartJob.
const restartButton = `data-confirm-action="job_approve:` + restartJob + `" data-confirm-kind="job" data-confirm-id="1" data-confirm-light="1"`

// TestApproveMasterRestartNeedsConfirm (spec 5.1): "Restart MySQL di master
// sekarang" is a light action: without a token it is refused with 403 and
// the orchestrator is not called; a window token for job_approve:<id> lets
// it through, and the orchestrator is not told the approval was confirmed
// with the password. "Sudah saya restart — periksa lagi" stays without one.
func TestApproveMasterRestartNeedsConfirm(t *testing.T) {
	e, f, _ := windowEnv(t)
	c := e.cookie()
	waitingJobFor(t, e.st, restartJob, orchestrator.KindPrepareMaster, orchestrator.WaitRestart)
	approve := "/jobs/" + restartJob + "/approve"

	rec := e.do("GET", "/jobs/"+restartJob, nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, restartButton, "Restart MySQL di master sekarang")

	for _, tok := range []string{"", "salah"} {
		form := url.Values{}
		if tok != "" {
			form.Set("confirm_token", tok)
		}
		rec = e.do("POST", approve, withShown(e, restartJob, form), c)
		wantCode(t, rec, http.StatusForbidden)
		wantBody(t, rec, msgConfirmInvalid)
	}
	// A token for another job's approval does not do either.
	waitingJobFor(t, e.st, restartJob2, orchestrator.KindPrepareMaster, orchestrator.WaitRestart)
	wantCode(t, e.do("POST", approve, withShown(e, restartJob, url.Values{"confirm_token": {windowToken(t, e, "job_approve:"+restartJob2, "job", 1, c)}}), c),
		http.StatusForbidden)
	wantCalls(t, f)
	if st := jobStatus(t, e.st, restartJob); st != store.JobWaiting {
		t.Fatalf("job after a refused approval = %s", st)
	}

	// The recheck (Ulangi of the waiting job) restarts nothing: no token.
	wantCode(t, e.do("POST", "/jobs/"+restartJob+"/retry", noForm, c), http.StatusSeeOther)
	wantCalls(t, f, "retry "+restartJob)

	rec = e.do("POST", approve, withShown(e, restartJob, url.Values{"confirm_token": {windowToken(t, e, "job_approve:"+restartJob, "job", 1, c)}}), c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/jobs/"+restartJob)
	wantCalls(t, f, "retry "+restartJob, "approve "+restartJob)
	if ack := f.lastAck(t); ack.Confirmed {
		t.Fatalf("ack of a restart approval = %+v; a light token must not confirm a heavy approval", ack)
	}
	// A password token does too, still without Confirmed.
	rec = e.do("POST", approve, withToken(t, e, noForm, "job_approve:"+restartJob, "job", 1), c)
	wantCode(t, rec, http.StatusSeeOther)
	if ack := f.lastAck(t); ack.Confirmed {
		t.Fatalf("ack of a restart approval with the password = %+v", ack)
	}
}

const restartJob2 = "4444444444444444444444444444444b"

// TestApproveHeavyJobRefusesWindowToken (spec 5.1): whether an approval is
// heavy is decided from the job when it is approved. A job that needs a
// heavy confirmation (here a prepare_master the orchestrator now calls
// heavy, and a waiting load that drops data) approved with a window token
// is refused with 403, the orchestrator is not called, the job stays
// waiting and the token unused; the same approval with the password
// reaches the orchestrator confirmed.
func TestApproveHeavyJobRefusesWindowToken(t *testing.T) {
	e, f, _ := windowEnv(t)
	c := e.cookie()
	waitingJobFor(t, e.st, restartJob, orchestrator.KindPrepareMaster, orchestrator.WaitRestart)
	const dropping = "4444444444444444444444444444444c"
	waitingJobFor(t, e.st, dropping, orchestrator.KindCreateReplica, orchestrator.WaitClone)
	f.mu.Lock()
	f.confirms = map[string]bool{restartJob: true}
	f.drops = map[string]bool{dropping: true}
	f.mu.Unlock()
	for _, id := range []string{restartJob, dropping} {
		tok := windowToken(t, e, "job_approve:"+id, "job", 1, c)
		rec := e.do("POST", "/jobs/"+id+"/approve", withShown(e, id, url.Values{"confirm_token": {tok}}), c)
		wantCode(t, rec, http.StatusForbidden)
		wantBody(t, rec, msgConfirmInvalid)
		wantCalls(t, f)
		if st := jobStatus(t, e.st, id); st != store.JobWaiting {
			t.Fatalf("job %s after a window token = %s", id, st)
		}
	}
	if _, unused := confirmRows(t, e); unused != 2 {
		t.Fatalf("unused window tokens = %d, want 2 (not burnt)", unused)
	}
	rec := e.do("POST", "/jobs/"+restartJob+"/approve", withToken(t, e, noForm, "job_approve:"+restartJob, "job", 1), c)
	wantCode(t, rec, http.StatusSeeOther)
	wantCalls(t, f, "approve "+restartJob)
	if ack := f.lastAck(t); !ack.Confirmed {
		t.Fatalf("ack of a heavy approval with the password = %+v", ack)
	}
}

// TestJobPageSupersededBeforeGate: Ulangi of a job the orchestrator calls
// superseded is refused as superseded before its gate is judged or its
// token used: the page says why (the superseded banner), not G14 with a
// fix for a job that may not run again.
func TestJobPageSupersededBeforeGate(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	failedResyncJob(t, e, f, resyncJob, "gudang", "toko")
	f.setGate(redDisk)
	f.mu.Lock()
	f.superseded = map[string]string{resyncJob: "server ini sudah punya pekerjaan yang lebih baru"}
	f.mu.Unlock()

	form := withToken(t, e, url.Values{}, "job_retry:"+resyncJob, "job", 2)
	rec := e.do("POST", "/jobs/"+resyncJob+"/retry", form, c)
	wantCode(t, rec, http.StatusConflict)
	wantBody(t, rec, "tidak bisa diulang atau disetujui lagi: server ini sudah punya pekerjaan yang lebih baru")
	wantNoBody(t, rec, wantG14Disk, "Kosongkan ruang")
	wantCalls(t, f)
	if got := f.gateInputs(); len(got) != 0 {
		t.Fatalf("gate judged for a superseded job: %+v", got)
	}
	entries, err := e.st.ListAudit(0, time.Time{}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Action != "job_retry" ||
		!strings.Contains(entries[0].Outcome, "server ini sudah punya pekerjaan yang lebih baru") {
		t.Fatalf("audit = %+v", entries)
	}

	// Once it is not superseded, the same token goes on through the gate.
	f.mu.Lock()
	f.superseded = nil
	f.mu.Unlock()
	f.setGate(nil)
	rec = e.do("POST", "/jobs/"+resyncJob+"/retry", form, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantCalls(t, f, "retry "+resyncJob)
}

// TestJobPageRetryRefusedBeforeGate (final review web M5, Task 18 M-A):
// Ulangi of a job whose Ulangi the orchestrator refuses whatever is acked
// (RetryRefused) is refused with those words before its gate is judged or
// its token used; once it is not refused, the same token goes on.
func TestJobPageRetryRefusedBeforeGate(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	failedResyncJob(t, e, f, resyncJob, "gudang", "toko")
	f.setGate(redDisk)
	refusal := orchestrator.ErrPromoteRetryBeforePoint.Error()
	f.mu.Lock()
	f.retryRefused = map[string]string{resyncJob: refusal}
	f.mu.Unlock()

	form := withToken(t, e, url.Values{}, "job_retry:"+resyncJob, "job", 2)
	rec := e.do("POST", "/jobs/"+resyncJob+"/retry", form, c)
	wantCode(t, rec, http.StatusConflict)
	wantBody(t, rec, template.HTMLEscapeString(refusal))
	wantNoBody(t, rec, wantG14Disk, "Kosongkan ruang")
	wantCalls(t, f)
	if got := f.gateInputs(); len(got) != 0 {
		t.Fatalf("gate judged for a refused Ulangi: %+v", got)
	}

	// The token was not spent: the same one goes on once not refused.
	f.mu.Lock()
	f.retryRefused = nil
	f.mu.Unlock()
	f.setGate(nil)
	rec = e.do("POST", "/jobs/"+resyncJob+"/retry", form, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantCalls(t, f, "retry "+resyncJob)
}

// TestRetryPrepareNoRefreshOnStaleRed: /retry/prepare reads no inventory
// while the job's gate is held by the master-pin row of a master whose
// report is not live (monitor.Live, as the gate judges it): no read can
// make that row green, so the job page is shown again with G14. A red row
// with a live report still reads both inventories.
func TestRetryPrepareNoRefreshOnStaleRed(t *testing.T) {
	e, f, mon := controlEnv(t)
	c := e.cookie()
	failedResyncJob(t, e, f, resyncJob, "gudang", "toko")
	f.setGate(func(orchestrator.GateInput) (orchestrator.GateResult, error) {
		return orchestrator.GateResult{Rows: []orchestrator.GateRow{
			{Key: "master_pin", Label: "Pin master", Status: orchestrator.GateRed,
				Detail: "Pin master belum terbaca dari laporan baru (laporan terakhir 5 menit lalu). Muat ulang halaman ini sebentar lagi."},
		}}, nil
	})
	mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster, ReceivedAt: time.Now().Add(-time.Hour),
		Snap: &proto.HealthSnapshot{RolePin: "master"}})

	rec := e.do("POST", "/jobs/"+resyncJob+"/retry/prepare", url.Values{}, c)
	wantCode(t, rec, http.StatusConflict)
	wantBody(t, rec, "Tindakan ini ditolak karena ada prasyarat yang belum terpenuhi: Pin master.",
		"Pin master belum terbaca dari laporan baru", `data-open="false"`)
	wantCalls(t, f)

	// A live report: the row is red for another reason, the reads go on.
	mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster, ReceivedAt: time.Now(),
		Snap: &proto.HealthSnapshot{RolePin: "replica"}})
	rec = e.do("POST", "/jobs/"+resyncJob+"/retry/prepare", url.Values{}, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/jobs/"+resyncJob+"?buka=ulangi")
	wantCalls(t, f, "refresh 2", "refresh 1")
}

// staleMasterPin sets a gate held by the master-pin row and a master
// report an hour old (not live): what makes /retry/prepare skip its reads.
func staleMasterPin(f *fakeOrch, mon *fakeMonitor) {
	f.setGate(func(orchestrator.GateInput) (orchestrator.GateResult, error) {
		return orchestrator.GateResult{Rows: []orchestrator.GateRow{
			{Key: "master_pin", Label: "Pin master", Status: orchestrator.GateRed,
				Detail: "Pin master belum terbaca dari laporan baru (laporan terakhir 1 jam lalu). Muat ulang halaman ini sebentar lagi."},
		}}, nil
	})
	mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster, ReceivedAt: time.Now().Add(-time.Hour),
		Snap: &proto.HealthSnapshot{RolePin: "master"}})
}

// TestRetryPrepareStaleRedOnlyForRetryableJob: /retry/prepare judges the
// gate only for a job its page still offers Ulangi for (failed or partial,
// not superseded, not refused); from an older page of a job that runs
// again, is superseded or is refused, it goes the way it went before the
// gate was read there (both reads, then the page): no G14 pointing at a
// Prasyarat list the page does not show, and no gate judged.
func TestRetryPrepareStaleRedOnlyForRetryableJob(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status string
		set    func(t *testing.T, e *env, f *fakeOrch)
	}{
		// Retried from another tab: the job runs again.
		{"running", store.JobRunning, func(t *testing.T, e *env, f *fakeOrch) {}},
		{"superseded", store.JobFailed, func(t *testing.T, e *env, f *fakeOrch) {
			f.mu.Lock()
			f.superseded = map[string]string{resyncJob: "server ini sudah punya pekerjaan yang lebih baru"}
			f.mu.Unlock()
		}},
		{"retry refused", store.JobFailed, func(t *testing.T, e *env, f *fakeOrch) {
			f.mu.Lock()
			f.retryRefused = map[string]string{resyncJob: "tidak tersedia"}
			f.mu.Unlock()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, f, mon := controlEnv(t)
			c := e.cookie()
			resyncJobIn(t, e, f, resyncJob, tc.status, "gudang", "toko")
			staleMasterPin(f, mon)
			tc.set(t, e, f)
			rec := e.do("POST", "/jobs/"+resyncJob+"/retry/prepare", url.Values{}, c)
			wantCode(t, rec, http.StatusSeeOther)
			wantLocation(t, rec, "/jobs/"+resyncJob+"?buka=ulangi")
			wantNoBody(t, rec, "Tindakan ini ditolak karena ada prasyarat")
			wantCalls(t, f, "refresh 2", "refresh 1")
			if got := f.gateInputs(); len(got) != 0 {
				t.Fatalf("gate judged: %+v", got)
			}
		})
	}
}

// TestRetryFinishedSupersededJobSaysWhy: Ulangi posted from a page loaded
// while the job was failed, after it succeeded (its replica now ready, so
// also superseded), is refused with words: the orchestrator's answer for a
// finished job, as before the superseded check, not an empty 409.
func TestRetryFinishedSupersededJobSaysWhy(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	resyncJobIn(t, e, f, resyncJob, store.JobSucceeded, "gudang", "toko")
	form := withToken(t, e, url.Values{}, "job_retry:"+resyncJob, "job", 2)
	f.mu.Lock()
	f.superseded = map[string]string{resyncJob: "replika di server ini sudah siap"}
	f.err = store.ErrJobFinished
	f.mu.Unlock()
	rec := e.do("POST", "/jobs/"+resyncJob+"/retry", form, c)
	wantCode(t, rec, http.StatusConflict)
	wantBody(t, rec, "pekerjaan sudah selesai")
	wantCalls(t, f, "retry "+resyncJob)
}

// TestRebuildRetryAsksBackupTickBeforeDestruction (task 24): Ulangi of a
// rebuild whose attempt failed before it destroyed data on the old master
// asks the backup tick of its start while the backup row asks for it: the
// dialog shows it, a post without it is refused with G15 before any call,
// and with it the orchestrator gets a confirmed Retry with the tick. Past
// destruction (the copy began) nothing new is asked.
func TestRebuildRetryAsksBackupTickBeforeDestruction(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	const id = "3333333333333333333333333333334a"
	storeJob(t, e.st, id, orchestrator.KindCreateReplica, 1, `{"master_server_id":2,"rebuild_old_master":true}`,
		store.JobFailed, "Periksa master", "Periksa server tujuan")
	f.drops = map[string]bool{id: true}
	f.setGate(backupUnset)

	rec := e.follow("/jobs/"+id+"?buka=ulangi", c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `name="backup_ack" value="1" required`, retryButton(id, 1))

	path := "/jobs/" + id + "/retry"
	form := withToken(t, e, url.Values{}, "job_retry:"+id, "job", 1)
	rec = e.do("POST", path, form, c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, wantG15)
	wantCalls(t, f)

	form.Set("backup_ack", "1")
	wantCode(t, e.do("POST", path, form, c), http.StatusSeeOther) // the same token
	wantCalls(t, f, "retry "+id)
	if ack := f.lastAck(t); !ack.Confirmed || !ack.BackupAck {
		t.Fatalf("ack = %+v", ack)
	}

	const past = "3333333333333333333333333333334b"
	storeJob(t, e.st, past, orchestrator.KindCreateReplica, 1, `{"master_server_id":2,"rebuild_old_master":true,"copy_began":true}`,
		store.JobFailed, "Periksa master", "Periksa server tujuan", "Pasang MySQL", "Siapkan replika", "Salin data")
	f.drops[past] = true
	rec = e.follow("/jobs/"+past+"?buka=ulangi", c)
	wantCode(t, rec, http.StatusOK)
	wantNoBody(t, rec, `name="backup_ack"`)
	wantCode(t, e.do("POST", "/jobs/"+past+"/retry", withToken(t, e, url.Values{}, "job_retry:"+past, "job", 1), c),
		http.StatusSeeOther)
	if ack := f.lastAck(t); !ack.Confirmed || ack.BackupAck {
		t.Fatalf("ack past destruction = %+v", ack)
	}
}

// TestRebuildApproveAsksBackupTickBeforeDestruction (task 24): Setujui of a
// waiting rebuild before destruction asks the same tick, tied to the
// approve form.
func TestRebuildApproveAsksBackupTickBeforeDestruction(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	const id = "3333333333333333333333333333334c"
	storeJob(t, e.st, id, orchestrator.KindCreateReplica, 1, `{"master_server_id":2,"rebuild_old_master":true,"wait_reason":"wipe"}`,
		store.JobWaiting, "Periksa master", "Periksa server tujuan")
	f.drops = map[string]bool{id: true}
	f.setGate(backupUnset)

	rec := e.do("GET", "/jobs/"+id, nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `name="backup_ack" value="1" form="form-setujui" required`)

	path := "/jobs/" + id + "/approve"
	form := withToken(t, e, url.Values{}, "job_approve:"+id, "job", 1)
	rec = e.do("POST", path, form, c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, wantG15)
	wantCalls(t, f)

	form.Set("backup_ack", "1")
	wantCode(t, e.do("POST", path, form, c), http.StatusSeeOther)
	wantCalls(t, f, "approve "+id)
	if ack := f.lastAck(t); !ack.Confirmed || !ack.BackupAck {
		t.Fatalf("ack = %+v", ack)
	}
}

// The texts of a claimed promote lock, spelled out (spec 9, P403 as the
// master page words it, P420).
const (
	wantP403Job = `Master lama db-master tetap terkunci dan aman (tidak bisa ditulis). Kunci sewa promote-nya sudah dilepas ` +
		`(diklaim, sambungan pemegangnya terputus, atau agent atau MySQL di sana menyala ulang), jadi panel tidak bisa membuka ` +
		`kunci itu lagi. Untuk menuntaskan promote: tekan "Ulangi dari tahap ini" di halaman pekerjaan ini; bila kandidat ` +
		`menolak, pakai jalan pembatalan. Untuk membatalkan promote: di master lama jalankan sudo dbpanel agent ` +
		`unlock-master; perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu. Jangan memakai alamat ` +
		`kandidat dari panel untuk pemeriksaan itu.`
	wantP403Master = `Master lama db-master tetap terkunci dan aman (tidak bisa ditulis). Kunci sewa promote-nya sudah dilepas ` +
		`(diklaim, sambungan pemegangnya terputus, atau agent atau MySQL di sana menyala ulang), jadi panel tidak bisa membuka ` +
		`kunci itu lagi. Untuk menuntaskan promote: buka pekerjaan promote itu dan pakai tindakan yang tersedia di sana; bila kandidat ` +
		`menolak, pakai jalan pembatalan. Untuk membatalkan promote: di master lama jalankan sudo dbpanel agent unlock-master; ` +
		`perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu. Jangan memakai alamat kandidat dari panel ` +
		`untuk pemeriksaan itu.`
	wantP420Master = `Master db-master tetap dikunci dan aplikasi belum bisa menulis: kunci sewa promote-nya sudah dilepas ` +
		`(diklaim sambungan 41 pada 10:00:00), jadi kandidat promote mungkin sudah membuka tulis dan master ini tidak lagi ` +
		`membuka dirinya sendiri. Untuk menuntaskan promote: buka pekerjaan promote itu dan pakai tindakan yang tersedia di sana; bila ` +
		`kandidat menolak, pakai jalan pembatalan. Untuk membatalkan promote: di master ini jalankan sudo dbpanel agent ` +
		`unlock-master; perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu. Jangan memakai alamat ` +
		`kandidat dari panel untuk pemeriksaan itu. Jangan Resync kandidat selama master masih terkunci.`
	claimedJob = "5555555555555555555555555555555e"
)

// claimedPlannedJob plants a failed planned promote of the master (server 1)
// whose lock record stands, with the old master reporting the lock claimed.
func claimedPlannedJob(t *testing.T, e *env, f *fakeOrch) {
	t.Helper()
	storeJob(t, e.st, claimedJob, orchestrator.KindPromotePlanned, 1,
		`{"master_server_id":1,"candidate_server_id":2,"promotion_id":1,"lock_tried":true}`,
		store.JobFailed, "Buat login pemeriksaan di replika", "Kunci master", "Replika mengejar")
	f.mu.Lock()
	f.confirms = map[string]bool{claimedJob: true}
	f.unlockOffered = map[string]bool{claimedJob: true}
	f.unlockJob = claimedJob
	f.lockRecords = []orchestrator.LockRecord{{JobID: claimedJob}}
	f.claims = map[int64]orchestrator.ClaimState{1: {Known: true, Claimed: true, Why: "diklaim sambungan 41 pada 10:00:00"}}
	f.mu.Unlock()
}

// TestJobPageClaimedShowsP403NoUnlockButton (spec 8): while the old master
// reports its lock claimed the job page shows P403 in place of "Buka kunci
// promote", and "Ulangi dari tahap ini" stays.
func TestJobPageClaimedShowsP403NoUnlockButton(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	claimedPlannedJob(t, e, f)
	rec := e.do("GET", "/jobs/"+claimedJob, nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "data-claimed-box",
		template.HTMLEscapeString(wantP403Job), ">Ulangi dari tahap ini<")
	wantNoBody(t, rec, "data-unlock-lock", ">Buka kunci promote<", `/unlock-lock"`, "halaman replika")

	// The field nil (an agent without the claim rule): as today, the button.
	f.mu.Lock()
	f.claims = map[int64]orchestrator.ClaimState{1: {Known: true}}
	f.mu.Unlock()
	rec = e.do("GET", "/jobs/"+claimedJob, nil, c)
	wantBody(t, rec, "data-unlock-lock", ">Buka kunci promote<")
	wantNoBody(t, rec, "data-claimed-box")

	// A claim state that cannot be read is never "not claimed" for the
	// panel's own words, but changes nothing on the page either.
	f.mu.Lock()
	f.claims = nil
	f.mu.Unlock()
	rec = e.do("GET", "/jobs/"+claimedJob, nil, c)
	wantBody(t, rec, "data-unlock-lock")
	wantNoBody(t, rec, "data-claimed-box")
}

// TestJobPageOfClaimedCancelShowsP403AndRetry: the page of a promote that a
// Cancel ended failed after the claim (the orchestrator's
// TestCancelAfterClaimShowsP403AndRetry runs that Cancel), whose master
// reports the lock claimed, shows P403 with "Ulangi dari tahap ini" offered,
// never "Buka kunci promote".
func TestJobPageOfClaimedCancelShowsP403AndRetry(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	claimedPlannedJob(t, e, f)
	rec := e.do("GET", "/jobs/"+claimedJob, nil, c)
	wantBody(t, rec, "data-claimed-box", `action="/jobs/`+claimedJob+`/retry"`, ">Ulangi dari tahap ini<")
	wantNoBody(t, rec, ">Buka kunci promote<", "data-unlock-lock")
	// The retry itself is the ordinary one: it reaches the orchestrator.
	f.mu.Lock()
	f.confirms = nil
	f.mu.Unlock()
	rec = e.do("POST", "/jobs/"+claimedJob+"/retry", noForm, c)
	if rec.Code >= 500 {
		t.Fatalf("retry = %d", rec.Code)
	}
	wantCalls(t, f, "retry "+claimedJob)
}

// TestMasterPageClaimedShowsP403: the old master's page shows P403 in place of
// "Buka kunci promote", linked to the job whose Ulangi finishes the promote.
func TestMasterPageClaimedShowsP403(t *testing.T) {
	e, f, mon := controlEnv(t)
	c := e.cookie()
	claimedPlannedJob(t, e, f)
	mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster, Status: monitor.Status{Code: monitor.StatusLocked}})
	rec := e.do("GET", "/masters/1", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "data-claimed-box", template.HTMLEscapeString(wantP403Master), `href="/jobs/`+claimedJob+`"`)
	wantNoBody(t, rec, `data-open-modal="modal-unlock"`, `action="/jobs/`+claimedJob+`/unlock-lock"`, ">Buka kunci promote<", "data-promote-sent")

	// Not reported claimed: the button, as today.
	f.mu.Lock()
	f.claims = map[int64]orchestrator.ClaimState{1: {Known: true}}
	f.mu.Unlock()
	rec = e.do("GET", "/masters/1", nil, c)
	wantBody(t, rec, `action="/jobs/`+claimedJob+`/unlock-lock"`, ">Buka kunci promote<")
	wantNoBody(t, rec, "data-claimed-box", "data-lock-claimed-warn")
}

// TestLockKeptNoticeClaimedP420: the "master terkunci" warning of the old
// master's page is P420 while its lock is claimed, with the master and the
// agent's why, and it carries neither the lock-kept advice of the notice
// (T16, which names "Buka kunci promote") nor an address of the candidate.
func TestLockKeptNoticeClaimedP420(t *testing.T) {
	e, f, mon := controlEnv(t)
	c := e.cookie()
	claimedPlannedJob(t, e, f)
	mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster, Status: monitor.Status{Code: monitor.StatusLocked}})
	rec := e.do("GET", "/masters/1", nil, c)
	wantBody(t, rec, "data-lock-claimed-warn", template.HTMLEscapeString(wantP420Master))
	wantNoBody(t, rec, `Bila promote tidak dilanjutkan, tekan "Buka kunci promote"`, "halaman replika")
	if warn := between(rec.Body.String(), "data-lock-claimed-warn", "</div>"); strings.Contains(warn, "10.0.0.") ||
		strings.Contains(warn, ":3306") {
		t.Errorf("P420 names an address: %q", warn)
	}

	// A hostile why does not stand in the panel's sentence at all.
	f.mu.Lock()
	f.claims = map[int64]orchestrator.ClaimState{1: {Known: true, Claimed: true, Why: "<b>diklaim</b>"}}
	f.mu.Unlock()
	rec = e.do("GET", "/masters/1", nil, c)
	wantBody(t, rec, "(alasan tidak dikenal)")
	wantNoBody(t, rec, "<b>diklaim</b>", "&lt;b&gt;diklaim")
}

// TestP403NamesNoReplicaPage (C3): the page's P403 names no "halaman
// replika" and no candidate address, on the job page and the master page.
func TestP403NamesNoReplicaPage(t *testing.T) {
	e, f, mon := controlEnv(t)
	c := e.cookie()
	claimedPlannedJob(t, e, f)
	mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster, Status: monitor.Status{Code: monitor.StatusLocked}})
	for _, path := range []string{"/jobs/" + claimedJob, "/masters/1"} {
		rec := e.do("GET", path, nil, c)
		box := between(rec.Body.String(), "data-claimed-box", "</div>")
		if box == "" || strings.Contains(box, "halaman replika") || strings.Contains(box, "/replicas/") {
			t.Errorf("%s: the P403 box = %q", path, box)
		}
	}
}

// p418, p418a are the agent's words for the leftover marker (spec 9).
const (
	p418  = "tanda kunci promote lama masih ada di MySQL server ini (gagal); agent mencoba menggantinya setiap 30 detik. Selama itu server ini tidak dikunci lagi"
	p418a = "server ini tidak dibuka: tanda kunci promote lama masih ada di MySQL server ini (gagal), dan selama tanda itu ada, kandidat promote lama bisa menerima server ini sebagai master yang terkunci"
)

// TestServerPageShowsP418: P418 of the agent's status is on the master's
// server page with the agent's label.
func TestServerPageShowsP418(t *testing.T) {
	e, f, mon := controlEnv(t)
	c := e.cookie()
	mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster, ReceivedAt: time.Now(),
		Status: monitor.Status{Code: monitor.StatusHealthy}, Snap: &proto.HealthSnapshot{MySQLOK: true}})
	f.mu.Lock()
	f.claims = map[int64]orchestrator.ClaimState{1: {Known: true, MarkerLeft: p418}}
	f.mu.Unlock()
	rec := e.do("GET", "/servers/1", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "data-marker-left", "Pesan dari agent db-master (bukan dari panel): "+p418)

	f.mu.Lock()
	f.claims = map[int64]orchestrator.ClaimState{1: {Known: true}}
	f.mu.Unlock()
	rec = e.do("GET", "/servers/1", nil, c)
	wantNoBody(t, rec, "data-marker-left")
}

// TestServerPageShowsP418a: P418a is on the page with the agent's label, the
// put-back line of the same server stays beside it, and the old master's
// page offers no "Buka kunci master" and no "Buka kunci promote" while it
// stands.
func TestServerPageShowsP418a(t *testing.T) {
	e, f, mon := controlEnv(t)
	c := e.cookie()
	claimedPlannedJob(t, e, f)
	f.mu.Lock()
	f.claims = map[int64]orchestrator.ClaimState{1: {Known: true, MarkerLeft: p418a, MarkerRefusesOpen: true}}
	f.mu.Unlock()
	const p425 = "kunci baca-saja penuh di MySQL server ini belum terpasang lagi"
	mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster, ReceivedAt: time.Now(),
		Status: monitor.Status{Code: monitor.StatusLocked},
		Snap:   &proto.HealthSnapshot{MySQLOK: true, ReadOnly: true, SuperReadOnly: true, PutBackPending: p425}})
	rec := e.do("GET", "/servers/1", nil, c)
	wantBody(t, rec, "data-marker-left", "Pesan dari agent db-master (bukan dari panel): "+p418a, "data-lift-line", p425)

	rec = e.do("GET", "/masters/1", nil, c)
	wantBody(t, rec, "data-marker-left", p418a)
	wantNoBody(t, rec, `data-open-modal="modal-unlock"`, ">Buka kunci promote<", `/unlock-lock"`)
}

// TestUnlockRefusedP418aShownWithAgentLabel: "Buka kunci promote" refused by
// the agent with P418a is shown on the job page with the agent's label, in
// the agent's words.
func TestUnlockRefusedP418aShownWithAgentLabel(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	failedPlannedPromote(t, e, f)
	refusal := "Agent master db-master tidak membuka kunci. " + orchestrator.AgentQuoteN("db-master", p418a, 1200) + ". "
	f.mu.Lock()
	f.unlockErr = &orchestrator.UnlockLockError{Code: orchestrator.UnlockRefused, Master: "db-master", Candidate: "db-replika",
		AgentText: orchestrator.AgentQuoteN("db-master", p418a, 1200)}
	f.mu.Unlock()
	rec := e.do("POST", "/jobs/"+plannedRetryJob+"/unlock-lock", noForm, c)
	body := rec.Body.String()
	for _, want := range []string{"Pesan dari agent db-master (bukan dari panel): ", "tanda kunci promote lama masih ada di MySQL server ini"} {
		if !strings.Contains(body, want) {
			t.Errorf("the refusal page lacks %q (refusal %q)", want, refusal)
		}
	}
}

// TestJobPageClaimFromHealthReport (R261): a live health report that carries
// the claim shows P403 on the job page without a live status read; a report
// that does not carry it falls back to the one live read, as before.
func TestJobPageClaimFromHealthReport(t *testing.T) {
	e, f, mon := controlEnv(t)
	c := e.cookie()
	claimedPlannedJob(t, e, f)
	// The live read says nothing (unreadable); the report says claimed.
	f.mu.Lock()
	f.claims = nil
	f.mu.Unlock()
	mon.mu.Lock()
	mon.views = map[int64]monitor.View{1: {Snap: &proto.HealthSnapshot{MySQLOK: true, PromoteLockClaimed: true,
		PromoteLockClaimedWhy: "sesi sewa terputus"}, ReceivedAt: time.Now()}}
	mon.mu.Unlock()
	rec := e.do("GET", "/jobs/"+claimedJob, nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "data-claimed-box", ">Ulangi dari tahap ini<")
	wantNoBody(t, rec, "data-unlock-lock", ">Buka kunci promote<")
	// A report without the field and no live read: the page is as it was.
	mon.mu.Lock()
	mon.views = map[int64]monitor.View{1: {Snap: &proto.HealthSnapshot{MySQLOK: true}, ReceivedAt: time.Now()}}
	mon.mu.Unlock()
	rec = e.do("GET", "/jobs/"+claimedJob, nil, c)
	wantBody(t, rec, "data-unlock-lock")
	wantNoBody(t, rec, "data-claimed-box")
}

// wantP485, wantP486: a claimed lock whose promote job offers no "Ulangi dari
// tahap ini": root's command is the only exit named.
const (
	wantP485 = `Master db-master tetap terkunci dan aman (tidak bisa ditulis). Kunci sewa promote-nya sudah dilepas (diklaim, ` +
		`sambungan pemegangnya terputus, atau agent atau MySQL di sana menyala ulang), jadi panel tidak bisa membuka kunci itu ` +
		`lagi. Untuk membuka master ini: di server master itu jalankan sudo dbpanel agent unlock-master; perintah itu menyebut ` +
		`server mana yang harus diperiksa dan bertanya dulu. Jangan memakai alamat kandidat dari panel untuk pemeriksaan itu.`
	wantP486 = `Master db-master tetap dikunci dan aplikasi belum bisa menulis: kunci sewa promote-nya sudah dilepas ` +
		`(diklaim sambungan 41 pada 10:00:00), jadi kandidat promote mungkin sudah membuka tulis dan master ini tidak lagi ` +
		`membuka dirinya sendiri. Untuk membuka master ini: di server master itu jalankan sudo dbpanel agent unlock-master; ` +
		`perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu. Jangan memakai alamat kandidat dari panel ` +
		`untuk pemeriksaan itu. Jangan Resync kandidat selama master masih terkunci.`
)

// TestClaimedLockWithoutUlangiNamesOnlyRoot: a planned promote canceled while
// the master's agent was away, whose lock is claimed when the agent is back,
// has no "Ulangi dari tahap ini"; nor has a superseded one. Neither the job
// page nor the master page names it, and neither offers a button the agent
// refuses ("Buka kunci promote", "Buka kunci master").
func TestClaimedLockWithoutUlangiNamesOnlyRoot(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(e *env, f *fakeOrch)
	}{
		{"canceled", func(e *env, _ *fakeOrch) {
			if err := e.st.ReopenJob(claimedJob, time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := e.st.UpdateJob(claimedJob, store.JobCanceled, 1, "dibatalkan", time.Now()); err != nil {
				t.Fatal(err)
			}
		}},
		{"superseded", func(_ *env, f *fakeOrch) {
			f.superseded = map[string]string{claimedJob: "topologi ini sudah promote lagi"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, f, mon := controlEnv(t)
			c := e.cookie()
			claimedPlannedJob(t, e, f)
			f.mu.Lock()
			tc.set(e, f)
			f.mu.Unlock()
			refused := []string{">Buka kunci promote<", `/unlock-lock"`, "Ulangi dari tahap ini", "data-unlock-lock"}
			rec := e.do("GET", "/jobs/"+claimedJob, nil, c)
			wantCode(t, rec, http.StatusOK)
			wantBody(t, rec, "data-claimed-box", esc(wantP485))
			wantNoBody(t, rec, refused...)

			mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster, Status: monitor.Status{Code: monitor.StatusLocked}})
			rec = e.do("GET", "/masters/1", nil, c)
			wantCode(t, rec, http.StatusOK)
			wantBody(t, rec, "data-claimed-box", esc(wantP485), "data-lock-claimed-warn", esc(wantP486), `href="/jobs/`+claimedJob+`"`)
			wantNoBody(t, rec, append(refused, `data-open-modal="modal-unlock"`)...)
		})
	}
}

// TestMasterPageClaimedWithoutJob: a claimed lock of which the panel knows no
// job names root's command and offers no button.
func TestMasterPageClaimedWithoutJob(t *testing.T) {
	e, f, mon := controlEnv(t)
	c := e.cookie()
	claimedPlannedJob(t, e, f)
	f.mu.Lock()
	f.unlockJob, f.lockRecords = "", nil
	f.mu.Unlock()
	mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster, Status: monitor.Status{Code: monitor.StatusLocked}})
	rec := e.do("GET", "/masters/1", nil, c)
	wantBody(t, rec, esc(wantP485), esc(wantP486))
	wantNoBody(t, rec, "Ulangi dari tahap ini", `data-open-modal="modal-unlock"`, ">Buka kunci promote<")

	// While a promote runs its lock is claimed as an ordinary step: nothing
	// tells the operator to run unlock-master.
	topo, err := e.st.GetTopologyByMaster(1)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.CreateJob(store.Job{ID: "5555555555555555555555555555555f", Kind: orchestrator.KindPromotePlanned, ServerID: 1,
		TopologyID: topo.ID, ParamsJSON: `{"master_server_id":1}`, CreatedAt: time.Now()}, []string{"Kunci master"}); err != nil {
		t.Fatal(err)
	}
	rec = e.do("GET", "/masters/1", nil, c)
	wantNoBody(t, rec, "unlock-master", "data-claimed-box", "data-lock-claimed-warn")
}

// TestApproveAfterCopyAsksNoConnectionTick (A5a:280): once the copy is done
// and only reconnecting MySQL is left, nothing of the old master's data is
// dropped, so the approval neither warns of it nor asks the tick. Every
// other wait of the rebuild still asks.
func TestApproveAfterCopyAsksNoConnectionTick(t *testing.T) {
	for i, c := range []struct {
		name, state string
		asks        bool
	}{
		{"reconnect after copy", `"wait_reason":"reconnect","admin_replaced":true`, false},
		{"reconnect before copy", `"wait_reason":"reconnect"`, true},
		{"wipe", `"wait_reason":"wipe"`, true},
		{"wipe, admin replaced", `"wait_reason":"wipe","admin_replaced":true`, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, f, _ := controlEnv(t)
			cookie := e.cookie()
			id := strings.Repeat(fmt.Sprintf("%x", i+10), 32)
			storeJob(t, e.st, id, orchestrator.KindCreateReplica, 1,
				`{"master_server_id":2,"rebuild_old_master":true,`+c.state+`}`, store.JobWaiting, "Periksa master", "Periksa server tujuan")
			f.drops = map[string]bool{id: true}
			f.connections = map[int64]proto.ConnectionsResult{1: {Typed: true, TakenAt: time.Now(),
				Rows: []proto.ConnectionRow{{Host: "10.0.0.9", User: "app", Count: 2, Kind: "sql"}}}}
			rec := e.do("GET", "/jobs/"+id, nil, cookie)
			wantCode(t, rec, http.StatusOK)
			if c.asks {
				wantBody(t, rec, `name="accept_connections"`, "akan kehilangan semua yang ditulisnya")
			} else {
				wantNoBody(t, rec, `name="accept_connections"`, "akan kehilangan semua yang ditulisnya")
				wantBody(t, rec, "Sudah saya hubungkan ulang")
			}
		})
	}
}

// TestRetryAfterCopySaysNothingIsCopiedAgain (E12, E12b): the Ulangi dialog
// of a failed rebuild says Retry drops or copies data unless the copy step
// will not run again (orchestrator.RetrySkipsCopy), keeps every
// acknowledgement in every state, and after an attempt that reached the copy
// step says the listed databases may already be gone.
func TestRetryAfterCopySaysNothingIsCopiedAgain(t *testing.T) {
	steps := []string{"Periksa master", "Periksa server tujuan", "Buat akun replikasi", "Pasang MySQL", "Siapkan replika",
		"Salin data", "Pasang sertifikat", "Sambungkan replikasi", "Verifikasi"}
	const maybeGone = "Percobaan sebelumnya mungkin sudah membuang sebagian atau semua database berikut dari db-master, " +
		"jadi jangan mengandalkan isinya masih bisa diambil dari server ini."
	drops := []string{"akan kehilangan semua yang ditulisnya", "Pekerjaan ini membuang data di db-master. Sebelum ada yang dibuang, panel memeriksa server itu lagi.",
		"Ulangi Buat replika di db-master: data di server itu dibuang lagi.",
		"Database berikut DIBUANG dari db-master:", ">ada di master, disalin ulang</legend>",
		">hanya di replika, isinya hilang permanen</legend>",
		"Master tidak punya database ini, jadi isinya tidak bisa disalin ulang. Centang setiap database untuk mengakui bahwa isinya hilang permanen."}
	kept := []string{"Salinan data sudah selesai dan tidak diulang.", "tulisannya tidak sampai ke master baru.",
		"Salinan data ke db-master sudah selesai; Ulangi melanjutkan pekerjaan dari tahap yang berhenti, tanpa membuang atau menyalin data lagi.",
		"Ulangi Buat replika di db-master: dilanjutkan tanpa membuang atau menyalin data lagi.",
		"Database berikut sudah dibuang dari db-master sebelum salinan itu:", ">ada di master</legend>",
		">tidak ada di master, isinya yang lama hilang permanen</legend>",
		"Master tidak punya database ini. Centang setiap database untuk mengakui bahwa isinya yang lama hilang permanen."}
	for i, c := range []struct {
		name, state     string
		step            int
		done, maybeGone bool
	}{
		{"failed before the copy step", ``, 1, false, false},
		{"failed past the drop, copy not finished", `,"copy_sent":true,"wipe_dropped":true`, 5, false, true},
		{"copy done, accounts replaced", `,"copy_began":true,"snapshot_gtid":"u:1-5","admin_replaced":true`, 5, true, false},
		{"copy done, selected databases, connect failed", `,"databases":["simrs"],"copy_began":true,"snapshot_gtid":"u:1-5"`, 7, true, false},
		{"accounts replaced, reconnected, later step failed", `,"method":"clone","copy_began":true,"snapshot_gtid":"u:1-5"`, 6, true, false},
		{"stopped in the copy step after the GTID was stored", `,"copy_began":true,"snapshot_gtid":"u:1-5"`, 5, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, f, _ := promotedEnv(t)
			prom, err := e.st.PromotionByOldMaster(1)
			if err != nil {
				t.Fatal(err)
			}
			id := strings.Repeat(fmt.Sprintf("%x", i+10), 32)
			storeJob(t, e.st, id, orchestrator.KindCreateReplica, 1,
				`{"master_server_id":2,"rebuild_old_master":true,"rebuild_promotion_id":`+strconv.FormatInt(prom.ID, 10)+
					`,"wipe_list":["simrs","lama_saja"]`+c.state+`}`, store.JobFailed, steps...)
			if err := e.st.ReopenJob(id, time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := e.st.UpdateJob(id, store.JobFailed, c.step, "gagal", time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := e.st.SetInventory(store.Inventory{ServerID: 2, Connected: true, Version: "8.0.39",
				Databases: []proto.DatabaseInfo{{Name: "simrs"}}}); err != nil {
				t.Fatal(err)
			}
			f.drops = map[string]bool{id: true}
			f.connections = map[int64]proto.ConnectionsResult{1: {Typed: true, TakenAt: time.Now(),
				Rows: []proto.ConnectionRow{{Host: "10.0.0.9", User: "app", Count: 2, Kind: "sql"}}}}
			rec := e.follow("/jobs/"+id+"?buka=ulangi", e.cookie())
			wantCode(t, rec, http.StatusOK)
			say, not := drops, kept
			// The old master's leftovers were not checked: said until a copy began.
			if !strings.Contains(c.state, `"copy_began"`) {
				wantBody(t, rec, "Data tertinggal belum diperiksa")
			}
			if c.done {
				say, not = kept, drops
				wantBody(t, rec, "Bangun ulang sebelumnya sudah mulai menyalin data ke server ini")
				wantNoBody(t, rec, "hanya di replika", "Pekerjaan ini membuang data", "data di server itu dibuang lagi",
					"DIBUANG dari", "ada di master, disalin ulang")
			}
			if !c.done {
				wantNoBody(t, rec, "sudah dibuang dari")
			}
			wantBody(t, rec, append(say, `name="accept_connections"`, `name="wipe_list[]" value="simrs"`,
				`name="wipe_only[]" value="lama_saja" class="checkbox checkbox-sm" required`)...)
			wantNoBody(t, rec, not...)
			// Never in the heading above both groups: the second is not copied.
			wantNoBody(t, rec, "lalu disalin ulang dari master")
			if c.maybeGone {
				wantBody(t, rec, maybeGone)
			} else {
				wantNoBody(t, rec, "Percobaan sebelumnya mungkin sudah membuang")
			}
			t.Log(dialogText(rec.Body.String(), "modal-ulangi"))
		})
	}
}

// dialogText is the text a dialog shows, for reading it whole with -v.
func dialogText(body, id string) string {
	_, rest, _ := strings.Cut(body, `<dialog id="`+id+`"`)
	d, _, _ := strings.Cut(rest, "</dialog>")
	confirm := regexp.MustCompile(`data-confirm-text="([^"]*)"`).FindStringSubmatch(d)
	text := strings.Join(strings.Fields(regexp.MustCompile(`(?s)<!--.*?-->|<[^>]*>`).ReplaceAllString("<"+d, " ")), " ")
	if confirm != nil {
		text += " | confirm: " + confirm[1]
	}
	return text
}
