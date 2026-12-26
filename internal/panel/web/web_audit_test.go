package web_test

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// testRemoteIP is the client address httptest.NewRequest uses.
const testRemoteIP = "192.0.2.1"

// auditEntries returns the audit log, oldest first.
func auditEntries(t *testing.T, st *store.Store) []store.AuditEntry {
	t.Helper()
	got, err := st.ListAudit(0, time.Time{}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	for i, j := 0, len(got)-1; i < j; i, j = i+1, j-1 {
		got[i], got[j] = got[j], got[i]
	}
	return got
}

// withoutConfirms drops the confirm_issued entries of the tokens a test
// obtained.
func withoutConfirms(entries []store.AuditEntry) []store.AuditEntry {
	return slices.DeleteFunc(entries, func(a store.AuditEntry) bool { return a.Action == "confirm_issued" })
}

// wantNoSecretInDetail fails when an entry's detail is not a JSON object
// or names a password, token or secret, or carries the MySQL password.
func wantNoSecretInDetail(t *testing.T, e store.AuditEntry) {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal([]byte(e.DetailJSON), &obj); err != nil {
		t.Errorf("%s: detail %q is not a JSON object: %v", e.Action, e.DetailJSON, err)
	}
	low := strings.ToLower(e.DetailJSON)
	for _, s := range []string{"password", "token", "secret", strings.ToLower(mysqlSecret)} {
		if strings.Contains(low, s) {
			t.Errorf("%s: detail %q contains %q", e.Action, e.DetailJSON, s)
		}
	}
}

func TestEveryPostWritesAudit(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	e.pairedOnline(t, "db-calon") // 3: a replica target
	// Connecting server 2 below stores these as its inventory (the resync's
	// wipe list is checked against it).
	f.result.Databases = shopDatabases
	const jobID = "fedcba9876543210fedcba9876543210"
	if err := e.st.CreateJob(store.Job{ID: jobID, Kind: orchestrator.KindResyncReplica, ServerID: 2, ParamsJSON: "{}",
		CreatedAt: time.Now()}, []string{"Tahap"}); err != nil {
		t.Fatal(err)
	}

	routes := []struct {
		path       string
		form       url.Values
		action     string
		targetKind string
		targetID   int64
	}{
		{"/servers", url.Values{"name": {"db-baru"}}, "server_create", "server", 4},
		{"/servers/2/token", noForm, "server_token", "server", 2},
		{"/servers/2/mysql/connect", url.Values{"user": {"admin"}, "password": {mysqlSecret}, "host": {"10.1.1.5"}},
			"mysql_connect", "server", 2},
		{"/servers/2/mysql/refresh", noForm, "mysql_refresh", "server", 2},
		{"/servers/2/prepare-master", noForm, "prepare_master", "server", 2},
		{"/masters/1/source", url.Values{"source_host": {"10.9.9.9"}, "source_port": {"3306"}}, "master_source", "master", 1},
		{"/masters/1/replicas", url.Values{"target": {"3"}, "databases": {"toko"}, "confirm_wipe": {"1"}},
			"create_replica", "replica", 3},
		// Refused (already followed): audited with the refusal as outcome.
		{"/replicas/2/databases/add", url.Values{"databases": {"gudang"}}, "add_databases", "replica", 2},
		{"/replicas/2/databases/remove", url.Values{"databases": {"gudang"}, "drop_data": {"1"}, "confirm_name": {"db-replika"}},
			"remove_databases", "replica", 2},
		{"/jobs/" + jobID + "/approve", noForm, "job_approve", "job", 2},
		{"/jobs/" + jobID + "/retry", noForm, "job_retry", "job", 2},
		{"/jobs/" + jobID + "/cancel", noForm, "job_cancel", "job", 2},
		{"/replicas/2/stop", noForm, "replica_stop", "replica", 2},
		{"/replicas/2/start", noForm, "replica_start", "replica", 2},
		{"/replicas/2/relock", noForm, "replica_relock", "replica", 2},
		{"/replicas/2/resync/prepare", noForm, "mysql_refresh", "replica", 2},
		{"/replicas/2/resync", url.Values{"confirm_name": {"db-replika"}, "wipe_list[]": {"toko"}}, "replica_resync", "replica", 2},
		// Refused (wrong name): audited too.
		{"/replicas/2/resync", url.Values{"confirm_name": {"salah"}}, "replica_resync", "replica", 2},
		{"/replicas/2/detach", url.Values{"confirm_name": {"db-replika"}}, "replica_detach", "replica", 2},
		{"/masters/1/unlock", url.Values{"confirm_name": {"db-master"}}, "master_unlock", "master", 1},
		{"/servers/2/check", noForm, "server_check", "server", 2},
		{"/servers/2/snooze", url.Values{"hours": {"24"}}, "server_snooze", "server", 2},
		{"/servers/2/delete", url.Values{"confirm_name": {"db-replika"}}, "server_delete", "server", 2},
		{"/logout", noForm, "logout", "session", 0},
	}
	// The destructive posts carry a confirmation token; its confirm_issued
	// entries are left out of the count.
	needsToken := map[string]string{
		"/replicas/2/databases/add":    web.ActAddDatabases,
		"/replicas/2/databases/remove": web.ActRemoveDatabases,
		"/replicas/2/resync":           web.ActResync,
		"/replicas/2/detach":           web.ActDetach,
		"/masters/1/unlock":            web.ActUnlockMaster,
		"/servers/2/delete":            web.ActDeleteServer,
	}
	// Light actions: their token comes through the session's window.
	needsLightToken := map[string]string{
		"/servers/2/token":          web.ActRepairToken,
		"/masters/1/source":         web.ActMasterSource,
		"/servers/2/prepare-master": web.ActPrepareMaster,
		"/replicas/2/stop":          web.ActStopReplica,
	}
	for i, rt := range routes {
		form := rt.form
		if action, ok := needsToken[rt.path]; ok {
			form = withToken(t, e, form, action, rt.targetKind, rt.targetID)
		} else if rt.path == "/masters/1/replicas" {
			// Its token is the master's; the audit entry is the replica's.
			form = withToken(t, e, form, web.ActCreateReplica, "master", 1)
		}
		if action, ok := needsLightToken[rt.path]; ok {
			light := url.Values{}
			for k, v := range form {
				light[k] = v
			}
			light.Set("confirm_token", windowToken(t, e, action, rt.targetKind, rt.targetID, c))
			form = light
		}
		rec := e.do("POST", rt.path, form, c)
		if rec.Code >= 500 {
			t.Fatalf("POST %s: status %d", rt.path, rec.Code)
		}
		got := withoutConfirms(auditEntries(t, e.st))
		if len(got) != i+1 {
			t.Fatalf("POST %s: %d audit entries, want %d", rt.path, len(got), i+1)
		}
		a := got[i]
		if a.Action != rt.action || a.TargetKind != rt.targetKind || a.TargetID != rt.targetID {
			t.Errorf("POST %s: audit %s %s/%d, want %s %s/%d", rt.path,
				a.Action, a.TargetKind, a.TargetID, rt.action, rt.targetKind, rt.targetID)
		}
		if a.Username != "admin" || a.IP != testRemoteIP || a.Outcome == "" || a.TS.IsZero() {
			t.Errorf("POST %s: audit %+v", rt.path, a)
		}
		wantNoSecretInDetail(t, a)
	}

	got := withoutConfirms(auditEntries(t, e.st))
	byPath := func(i int) store.AuditEntry { return got[i] }
	if a := byPath(2); a.Outcome != "ok" || !strings.Contains(a.DetailJSON, `"mysql_user":"admin"`) {
		t.Errorf("mysql_connect audit = %+v", a)
	}
	if a := byPath(7); a.Outcome != "Database gudang sudah diikuti replika ini" {
		t.Errorf("refused add_databases outcome = %q", a.Outcome)
	}
	if a := byPath(9); !strings.Contains(a.DetailJSON, jobID) {
		t.Errorf("job_approve detail %q lacks the job id", a.DetailJSON)
	}
	if a := byPath(15); a.Outcome != "ok" || a.DetailJSON != `{"reason":"resync"}` {
		t.Errorf("resync prepare audit = %+v", a)
	}
	if a := byPath(16); a.Outcome != "ok" || !strings.Contains(a.DetailJSON, f.nextID) ||
		!strings.Contains(a.DetailJSON, `"wipe_list":["toko"]`) {
		t.Errorf("replica_resync audit = %+v", a)
	}
	if a := byPath(17); a.Outcome != "Nama server tidak cocok" {
		t.Errorf("refused replica_resync outcome = %q", a.Outcome)
	}
	if a := byPath(21); !strings.Contains(a.DetailJSON, `"hours":24`) {
		t.Errorf("server_snooze detail = %q", a.DetailJSON)
	}
}

func TestAuditOutcomeTruncatedAndForwardedForIgnored(t *testing.T) {
	e, f, _ := controlEnv(t)
	f.err = errors.New(strings.Repeat("é", 600))
	req := httptest.NewRequest("POST", "/replicas/2/start", strings.NewReader(""))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", testOrigin)
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	req.AddCookie(e.cookie())
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	wantCode(t, rec, http.StatusBadRequest)
	got := auditEntries(t, e.st)
	if len(got) != 1 {
		t.Fatalf("audit entries = %d", len(got))
	}
	if n := len([]rune(got[0].Outcome)); n != 500 {
		t.Errorf("outcome length = %d runes, want 500", n)
	}
	if got[0].IP != testRemoteIP {
		t.Errorf("IP = %q, want %q", got[0].IP, testRemoteIP)
	}
}

func TestAuditLoginFailed(t *testing.T) {
	e := newEnv(t, func(d *web.Deps) { d.CheckPassword = fastCheck })
	wantCode(t, e.do("POST", "/login", loginForm("admin", "salah", ""), nil), http.StatusOK)
	wantCode(t, e.do("POST", "/login", loginForm("maling", testPassword, ""), nil), http.StatusOK)
	rec := e.do("POST", "/login", loginForm("admin", testPassword, ""), nil)
	wantCode(t, rec, http.StatusSeeOther)
	var session *http.Cookie
	for _, ck := range rec.Result().Cookies() {
		session = ck
	}
	wantCode(t, e.do("POST", "/logout", noForm, session), http.StatusSeeOther)

	got := auditEntries(t, e.st)
	want := []struct{ action, user, outcome string }{
		{"login_failed", "admin", "Nama pengguna atau kata sandi salah"},
		// No such account: what was typed (maybe a password) is not kept
		// (SEC-44), only a short hash of it.
		{"login_failed", "(tidak dikenal) 52488226", "Nama pengguna atau kata sandi salah"},
		{"login", "admin", "ok"},
		{"logout", "admin", "ok"},
	}
	if len(got) != len(want) {
		t.Fatalf("audit entries = %+v, want %d", got, len(want))
	}
	for i, w := range want {
		a := got[i]
		if a.Action != w.action || a.Username != w.user || a.Outcome != w.outcome ||
			a.TargetKind != "session" || a.IP != testRemoteIP {
			t.Errorf("entry %d = %+v, want %+v", i, a, w)
		}
		wantNoSecretInDetail(t, a)
		if strings.Contains(a.DetailJSON, testPassword) || strings.Contains(a.DetailJSON, "salah") {
			t.Errorf("entry %d detail %q carries a password", i, a.DetailJSON)
		}
		if strings.Contains(a.DetailJSON+a.Username, "maling") {
			t.Errorf("entry %d keeps the unknown username: %+v", i, a)
		}
	}
}

// TestAuditRejectedInputIsBounded (SEC-44): a wipe list as large as a form
// may be (64 KiB) refused by validation leaves a detail of at most 2 KiB
// without the names.
func TestAuditRejectedInputIsBounded(t *testing.T) {
	e, _, _ := controlEnv(t)
	c := e.cookie()
	form := url.Values{"confirm_name": {"db-replika"}}
	for i := 0; ; i++ {
		name := fmt.Sprintf("sisa_%05d_%s", i, strings.Repeat("q", 40))
		if len(form.Encode())+len(name)+20 > 63<<10 {
			break
		}
		form.Add("wipe_list[]", name)
	}
	form.Set("confirm_token", confirmToken(t, e, web.ActResync, "replica", 2))
	rec := e.do("POST", "/replicas/2/resync", form, c)
	if rec.Code == http.StatusSeeOther {
		t.Fatalf("resync with an unknown wipe list accepted")
	}
	var entry *store.AuditEntry
	for _, a := range auditEntries(t, e.st) {
		if a.Action == "replica_resync" {
			entry = &a
		}
	}
	if entry == nil {
		t.Fatal("no replica_resync entry")
	}
	if len(entry.DetailJSON) > 2048 || strings.Contains(entry.DetailJSON, "sisa_") {
		t.Fatalf("detail of a refused resync = %d bytes: %.300s", len(entry.DetailJSON), entry.DetailJSON)
	}
	if !strings.Contains(entry.DetailJSON, `"wipe_list_count":`) {
		t.Errorf("detail %s does not count the wipe list", entry.DetailJSON)
	}
}

func TestScrubDetail(t *testing.T) {
	type inner struct {
		Name          string
		MySQLPassword string
	}
	detail := map[string]any{
		"user":         "admin",
		"password":     "x",
		"API_Token":    "x",
		"clientSecret": "x",
		"nested":       map[string]any{"db": "toko", "repl_password": "x"},
		"list":         []any{map[string]any{"secret_key": "x", "ok": 1}},
		"struct":       inner{Name: "n", MySQLPassword: "x"},
		"big":          int64(1) << 60,
	}
	got := web.ScrubDetail(detail, false)
	want := `{"big":1152921504606846976,"list":[{"ok":1}],"nested":{"db":"toko"},"struct":{"Name":"n"},"user":"admin"}`
	if got != want {
		t.Errorf("ScrubDetail = %s\nwant          %s", got, want)
	}
	if got := web.ScrubDetail(nil, false); got != "{}" {
		t.Errorf("ScrubDetail(nil) = %q", got)
	}

	// SEC-44: strings and lists are cut, the whole is at most 16 KiB.
	long := strings.Repeat("é", 300)
	many := make([]string, 100)
	for i := range many {
		many[i] = fmt.Sprintf("db%d", i)
	}
	got = web.ScrubDetail(map[string]any{"name": long, "wipe_list": many}, false)
	var back struct {
		Name     string   `json:"name"`
		WipeList []string `json:"wipe_list"`
	}
	if err := json.Unmarshal([]byte(got), &back); err != nil {
		t.Fatalf("cut detail %s: %v", got, err)
	}
	if back.Name != strings.Repeat("é", 128)+"…(dipotong)" || len(back.WipeList) != 65 ||
		back.WipeList[63] != "db63" || back.WipeList[64] != "…(36 lagi)" {
		t.Errorf("cut detail = %s", got)
	}
	huge := map[string]any{}
	for i := range 160 {
		huge[fmt.Sprintf("k%03d", i)] = strings.Repeat("x", 128)
	}
	if got := web.ScrubDetail(huge, false); len(got) > 16<<10 || !strings.Contains(got, `"dipotong":true`) {
		t.Errorf("detail over 16 KiB = %d bytes: %.200s", len(got), got)
	}
	// Under a key kept whole, a string and the strings of an object stay
	// whole (spec 5.1: a folder, a base URL old and new); other values
	// there are still cut.
	folder := "/srv/" + strings.Repeat("<", 1019)
	got = web.ScrubDetail(map[string]any{"backup_dir": folder, "old_backup_dir": folder,
		"changes": map[string]any{"panel_base_url": map[string]any{"old": long, "new": long, "list": many}}}, false)
	var kept struct {
		Dir     string `json:"backup_dir"`
		OldDir  string `json:"old_backup_dir"`
		Changes map[string]struct {
			Old, New string
			List     []string
		} `json:"changes"`
	}
	if err := json.Unmarshal([]byte(got), &kept); err != nil {
		t.Fatalf("detail %.200s: %v", got, err)
	}
	if c := kept.Changes["panel_base_url"]; kept.Dir != folder || kept.OldDir != folder || c.Old != long || c.New != long ||
		len(c.List) != 65 {
		t.Errorf("kept detail = %.300s (%d bytes)", got, len(got))
	}
	// A refused or failed action keeps names and lengths only.
	got = web.ScrubDetail(map[string]any{"confirm_name": "rahasia", "wipe_list": []string{"a", "b", "c"},
		"force_dump": true, "password": "x"}, true)
	if want := `{"confirm_name_len":7,"force_dump":true,"wipe_list_count":3}`; got != want {
		t.Errorf("refused detail = %s, want %s", got, want)
	}
}

func TestAuditPageFilters(t *testing.T) {
	e := newEnv(t)
	c := e.cookie()
	a := e.pairedOnline(t, "db-satu")
	b := e.pairedOnline(t, "db-dua")
	now := time.Now()
	long := `{"catatan":"` + strings.Repeat("x", 200) + `"}`
	for _, en := range []store.AuditEntry{
		{TS: now.Add(-24 * time.Hour), Username: "admin", IP: "10.1.1.1", Action: "server_snooze",
			TargetKind: "server", TargetID: a.ID, DetailJSON: long, Outcome: "ok"},
		{TS: now.Add(-48 * time.Hour), Username: "operator", IP: "10.1.1.2", Action: "replica_stop",
			TargetKind: "replica", TargetID: b.ID, DetailJSON: "{}", Outcome: "replika sedang dipakai pekerjaan lain"},
		{TS: now.Add(-50 * time.Hour), Username: "admin", IP: "10.1.1.3", Action: "settings_update",
			TargetKind: "settings", TargetID: 0, DetailJSON: `{"changed":["monitor_check_every"]}`, Outcome: "ok"},
		{TS: now.Add(-10 * 24 * time.Hour), Username: "admin", IP: "10.1.1.4", Action: "server_delete",
			TargetKind: "server", TargetID: a.ID, DetailJSON: "{}", Outcome: "ok"},
	} {
		if _, err := e.st.AddAudit(en); err != nil {
			t.Fatal(err)
		}
	}
	rows := func(rec *httptest.ResponseRecorder) string { return between(rec.Body.String(), "<tbody>", "</tbody>") }

	// Default: the last 7 days, every server.
	rec := e.do("GET", "/audit", nil, c)
	wantCode(t, rec, http.StatusOK)
	// Waktu, Aksi and Hasil first, so a 390 px screen shows them (UX4).
	wantBody(t, rec, "<th>Waktu</th><th>Aksi</th><th>Hasil</th><th>Pengguna</th><th>IP</th><th>Target</th><th>Detail</th>")
	got := rows(rec)
	if row := between(got, "<tr>", "</tr>"); !(strings.Index(row, "Jangan ganggu") < strings.Index(row, "Berhasil") &&
		strings.Index(row, "Berhasil") < strings.Index(row, "10.1.1.1")) {
		t.Errorf("row cells not in Waktu, Aksi, Hasil, Pengguna, IP order: %q", row)
	}
	for _, s := range []string{"Jangan ganggu", "Server db-satu", "10.1.1.1", "Berhasil",
		"Stop replika", "Replika db-dua", "operator", "replika sedang dipakai pekerjaan lain",
		"Ubah pengaturan", "monitor_check_every"} {
		if !strings.Contains(got, s) {
			t.Errorf("default audit page does not show %q:\n%s", s, got)
		}
	}
	if strings.Contains(got, "10.1.1.4") {
		t.Errorf("default audit page shows an entry older than 7 days:\n%s", got)
	}
	// The summary cuts a long value to 60 characters; the <details> holds
	// the stored JSON in full.
	if !strings.Contains(got, "catatan: "+strings.Repeat("x", 60)+"…") ||
		strings.Contains(got, "catatan: "+strings.Repeat("x", 61)) {
		t.Errorf("long value in the summary not cut to 60 characters:\n%s", got)
	}
	if !strings.Contains(got, `{&#34;catatan&#34;:&#34;`+strings.Repeat("x", 200)+`&#34;}`) {
		t.Errorf("<details> does not hold the full detail:\n%s", got)
	}
	wantBody(t, rec, `name="sejak" value="`+now.AddDate(0, 0, -7).Format("2006-01-02")+`"`,
		`<option value="`+itoa(a.ID)+`">db-satu</option>`)

	// One server.
	rec = e.do("GET", "/audit?server="+itoa(b.ID), nil, c)
	wantCode(t, rec, http.StatusOK)
	got = rows(rec)
	if !strings.Contains(got, "10.1.1.2") || strings.Contains(got, "10.1.1.1") || strings.Contains(got, "10.1.1.3") {
		t.Errorf("server filter rows:\n%s", got)
	}
	wantBody(t, rec, `<option value="`+itoa(b.ID)+`" selected>db-dua</option>`)

	// From an earlier day.
	since := now.AddDate(0, 0, -12).Format("2006-01-02")
	rec = e.do("GET", "/audit?sejak="+since+"&server="+itoa(a.ID), nil, c)
	wantCode(t, rec, http.StatusOK)
	got = rows(rec)
	if !strings.Contains(got, "10.1.1.4") || !strings.Contains(got, "Hapus server") || strings.Contains(got, "10.1.1.2") {
		t.Errorf("since filter rows:\n%s", got)
	}
	wantBody(t, rec, `name="sejak" value="`+since+`"`)

	// Malformed filters.
	for _, q := range []string{"sejak=kemarin", "server=abc", "server=-1"} {
		rec := e.do("GET", "/audit?"+q, nil, c)
		wantCode(t, rec, http.StatusBadRequest)
		wantBody(t, rec, "Filter tidak valid")
	}
}

// TestAuditPageShowsChainStatus (SEC-45): /audit shows whether the hash
// chain is intact, worked out at most once a minute; a row changed
// directly in SQLite shows as the first broken row once the minute is up.
func TestAuditPageShowsChainStatus(t *testing.T) {
	clock := &fakeClock{t: time.Now()}
	e := newEnv(t, func(d *web.Deps) { d.Now = clock.Now })
	c := e.cookie()
	for i := range 3 {
		if _, err := e.st.AddAudit(store.AuditEntry{TS: clock.Now(), Username: "admin", IP: "10.1.1.1",
			Action: "server_check", TargetKind: "server", TargetID: int64(i), DetailJSON: "{}", Outcome: "ok"}); err != nil {
			t.Fatal(err)
		}
	}
	rec := e.do("GET", "/audit", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `Rantai utuh sampai <span class="mono">#3</span>`)
	// SEC-80: the green line says what the check cannot see.
	wantBody(t, rec, "tidak dapat mendeteksi penulisan ulang seluruh catatan atau penghapusan baris terakhir")
	wantBody(t, rec, "bandingkan dengan salinan di journald")

	db, err := sql.Open("sqlite", "file:"+e.dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{`DROP TRIGGER audit_log_no_update`, `UPDATE audit_log SET ip = '10.9.9.9' WHERE id = 2`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	// Within the minute the page shows the cached status.
	clock.Add(30 * time.Second)
	rec = e.do("GET", "/audit", nil, c)
	wantBody(t, rec, `Rantai utuh sampai <span class="mono">#3</span>`)
	clock.Add(31 * time.Second)
	rec = e.do("GET", "/audit", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `Rantai putus di <span class="mono">#2</span>`)
	// SEC-80: the command as the dbpanel user (root is refused).
	wantBody(t, rec, "<code>sudo -u dbpanel dbpanel panel audit-verify</code>")
	if strings.Contains(rec.Body.String(), "Rantai utuh") {
		t.Error("page still says the chain is intact")
	}
}

// TestAuditPageCachesFailedCheck: a chain walk that fails is shown and
// kept for the minute too, so page views do not re-walk the log each time.
func TestAuditPageCachesFailedCheck(t *testing.T) {
	clock := &fakeClock{t: time.Now()}
	e := newEnv(t, func(d *web.Deps) { d.Now = clock.Now })
	c := e.cookie()
	db, err := sql.Open("sqlite", "file:"+e.dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// A row the walk cannot read (target_id not a number), dated outside
	// the page's window so the list itself still loads.
	if _, err := db.Exec(`INSERT INTO audit_log (ts, action, target_id) VALUES ('2000-01-01T00:00:00Z', 'x', 'bukan-angka')`); err != nil {
		t.Fatal(err)
	}
	rec := e.do("GET", "/audit", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "tidak dapat diperiksa")

	for _, q := range []string{`DROP TRIGGER audit_log_no_delete`, `DELETE FROM audit_log`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	clock.Add(30 * time.Second)
	wantBody(t, e.do("GET", "/audit", nil, c), "tidak dapat diperiksa")
	clock.Add(31 * time.Second)
	wantBody(t, e.do("GET", "/audit", nil, c), `Rantai utuh sampai <span class="mono">#0</span>`)
}

// TestAuditInsertLogged (SEC-45): every audit entry is also written to the
// panel's log (journald under systemd) with its fields, a second copy that
// outlives a tampered database; the copy carries no more than the entry,
// so no password typed into a form, and no hash of an unknown username
// (SEC-78); it carries the stored ts text and the row's hash (SEC-77).
func TestAuditInsertLogged(t *testing.T) {
	logs := &syncBuffer{}
	e, _, _ := controlEnv(t, func(d *web.Deps) {
		d.Logger = slog.New(slog.NewJSONHandler(logs, nil))
		d.CheckPassword = fastCheck
	})
	c := e.cookie()
	wantCode(t, e.do("POST", "/login", loginForm("maling", testPassword, ""), nil), http.StatusOK)
	e.do("POST", "/servers/2/mysql/connect", url.Values{"user": {"admin"}, "password": {mysqlSecret}, "host": {"10.1.1.5"}}, c)
	e.do("POST", "/servers/2/snooze", url.Values{"hours": {"24"}}, c)

	entries := auditEntries(t, e.st)
	var lines []map[string]any
	sc := bufio.NewScanner(strings.NewReader(logs.String()))
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("log line %q: %v", sc.Text(), err)
		}
		if m["msg"] == "audit" {
			lines = append(lines, m)
		}
	}
	if len(lines) != len(entries) || len(entries) < 3 {
		t.Fatalf("audit log lines = %d, entries = %d:\n%s", len(lines), len(entries), logs.String())
	}
	db, err := sql.Open("sqlite", "file:"+e.dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var typedHash string
	for i, en := range entries {
		l := lines[i]
		// SEC-77: the stored ts text and the row's hash anchor the chain.
		var ts, hash string
		if err := db.QueryRow(`SELECT ts, hash FROM audit_log WHERE id = ?`, en.ID).Scan(&ts, &hash); err != nil {
			t.Fatal(err)
		}
		// SEC-78: the typed unknown username's hash stays in the row.
		username := en.Username
		if rest, ok := strings.CutPrefix(username, "(tidak dikenal) "); ok {
			typedHash, username = rest, "(tidak dikenal)"
		}
		want := map[string]any{"id": float64(en.ID), "ts": ts, "hash": hash, "username": username,
			"ip": en.IP, "action": en.Action, "target_kind": en.TargetKind, "target_id": float64(en.TargetID),
			"detail_json": en.DetailJSON, "outcome": en.Outcome}
		if hash == "" {
			t.Errorf("entry #%d has no hash", en.ID)
		}
		for k, v := range want {
			if l[k] != v {
				t.Errorf("entry #%d log %s = %v, want %v", en.ID, k, l[k], v)
			}
		}
	}
	for _, l := range lines {
		if l["stored"] != true {
			t.Errorf("audit log line %v: stored = %v, want true", l, l["stored"])
		}
	}
	// No log line at all, audit or not, carries what was typed: an unknown
	// username may be a password typed in the wrong field.
	if out := logs.String(); strings.Contains(out, mysqlSecret) || strings.Contains(out, "maling") || strings.Contains(out, testPassword) {
		t.Errorf("log carries typed secrets:\n%s", out)
	}
	if typedHash == "" {
		t.Fatal("no login_failed entry with an unknown username")
	}
	if out := logs.String(); strings.Contains(out, typedHash) {
		t.Errorf("log carries the typed username's hash %s:\n%s", typedHash, out)
	}
}

// TestAuditLogCopyWhenNotStored: when the database refuses the entry, the
// journald copy is still written and says it was not stored.
func TestAuditLogCopyWhenNotStored(t *testing.T) {
	logs := &syncBuffer{}
	e := newEnv(t, func(d *web.Deps) { d.Logger = slog.New(slog.NewJSONHandler(logs, nil)) })
	c := e.cookie()
	db, err := sql.Open("sqlite", "file:"+e.dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER test_refuse BEFORE INSERT ON audit_log BEGIN SELECT RAISE(ABORT, 'disk penuh'); END`); err != nil {
		t.Fatal(err)
	}
	wantCode(t, e.do("POST", "/logout", noForm, c), http.StatusSeeOther)
	var found bool
	sc := bufio.NewScanner(strings.NewReader(logs.String()))
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		if m["msg"] == "audit" {
			found = true
			if m["stored"] != false || m["id"] != float64(0) || m["action"] != "logout" {
				t.Errorf("audit copy of a refused insert = %v, want stored=false id=0 action=logout", m)
			}
		}
	}
	if !found {
		t.Fatalf("no audit log line:\n%s", logs.String())
	}
}

// TestAuditOutcomeNewlinesFlattened: a multi-line error is stored on one
// line, so no field of the hash input holds the "\n" separator.
func TestAuditOutcomeNewlinesFlattened(t *testing.T) {
	e, f, _ := controlEnv(t)
	f.err = errors.New("baris satu\nbaris dua\r\nbaris tiga")
	e.do("POST", "/replicas/2/start", noForm, e.cookie())
	got := auditEntries(t, e.st)
	if len(got) != 1 {
		t.Fatalf("audit entries = %+v", got)
	}
	if o := got[0].Outcome; strings.ContainsAny(o, "\r\n") || !strings.Contains(o, "baris satu baris dua") {
		t.Errorf("outcome = %q, want one line", o)
	}
}

// TestOutcomeOfRedactsAgentErrors: an agent's error quoting MySQL's row
// data is stored in the audit outcome only censored; the panel's own
// refusals keep their quotes.
func TestOutcomeOfRedactsAgentErrors(t *testing.T) {
	agentErr := fmt.Errorf("jalankan replikasi: %w",
		&proto.Error{Code: proto.CodeInternal, Message: "Error 1062: Duplicate entry 'Budi' for key 'nama'"})
	if got, want := web.OutcomeOf(agentErr), "jalankan replikasi: Error 1062: Duplicate entry '…' for key '…'"; got != want {
		t.Errorf("web.OutcomeOf(agent error) = %q, want %q", got, want)
	}
	own := errors.New(`tekan "Sudah saya alihkan" dulu`)
	if got := web.OutcomeOf(own); got != own.Error() {
		t.Errorf("web.OutcomeOf(panel refusal) = %q", got)
	}
}

// auditActionPatterns find the action strings the panel's code writes to
// the audit log through helpers that pass their action on to audit.
var auditActionPatterns = []*regexp.Regexp{
	regexp.MustCompile(`\.(?:replicaControl|confirmedJobAction|startOldMasterJob|changeReplicaDatabases)\(\s*\w+,\s*\w+,\s*"([a-z_]+)"`),
	regexp.MustCompile(`\.jobAction\(\s*\w+,\s*\w+,\s*\w+,\s*"([a-z_]+)"`),
	regexp.MustCompile(`\.setMark\(\s*\w+,\s*\w+,\s*"([a-z_]+)"`),
	// The orchestrator's automatic inventory read (auditAutoInventory).
	regexp.MustCompile(`\bauditInventoryAuto\s*=\s*"([a-z_]+)"`),
	// The replica account rows (auditAccount).
	regexp.MustCompile(`\.auditAccount\("([a-z_]+)"`),
}

// auditCallStart finds every place that writes to the audit log: a call
// of audit or auditAs, or an AuditEntry built directly.
var auditCallStart = regexp.MustCompile(`\.audit\(|\.auditAs\(|AuditEntry\{`)

// What follows auditCallStart: the action as a literal or as a variable
// (any request variable, arguments over several lines).
var (
	auditLiteral = []*regexp.Regexp{
		regexp.MustCompile(`^\.audit\(\s*\w+,\s*"([a-z_]+)"`),
		regexp.MustCompile(`^\.auditAs\(\s*\w+,\s*[^,]+,\s*"([a-z_]+)"`),
		regexp.MustCompile(`^AuditEntry\{[^}]*?\bAction:\s*"([a-z_]+)"`),
	}
	auditVariable = []*regexp.Regexp{
		regexp.MustCompile(`^\.audit\(\s*\w+,\s*([A-Za-z_]\w*),`),
		regexp.MustCompile(`^\.auditAs\(\s*\w+,\s*[^,]+,\s*([A-Za-z_]\w*),`),
		regexp.MustCompile(`^AuditEntry\{[^}]*?\bAction:\s*([A-Za-z_]\w*)`),
	}
)

// auditVariableActionsKnown are the audit writes with a variable action
// whose callers auditActionPatterns cover (file:variable).
var auditVariableActionsKnown = map[string]bool{
	"audit.go:action":               true, // audit → auditAs → AuditEntry
	"handlers_jobs.go:name":         true, // jobAction, confirmedJobAction
	"handlers_controls.go:action":   true, // replicaControl
	"handlers_mysql.go:action":      true, // changeReplicaDatabases
	"handlers_oldmaster.go:action":  true, // startOldMasterJob
	"handlers_settings.go:action":   true, // setMark
	"promote.go:auditInventoryAuto": true, // its constant, in auditActionPatterns
	"accounts.go:action":            true, // auditAccount
}

// TestAuditActionLabelsComplete (design spec 5.6, 5.8 #5): every action
// the panel writes to the audit log has an Indonesian label on the audit
// page and in the timelines.
func TestAuditActionLabelsComplete(t *testing.T) {
	for a := range auditActionsInCode(t) {
		if got := web.AuditActionLabel(a); got == a || got == "" {
			t.Errorf("audit action %q has no label (shows %q)", a, got)
		}
	}
}

// auditActionsInCode are the actions the panel's code writes to the audit
// log, read from its source (auditActionPatterns, auditCallStart).
func auditActionsInCode(t *testing.T) map[string]bool {
	t.Helper()
	actions := map[string]bool{}
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, re := range auditActionPatterns {
			for _, m := range re.FindAllStringSubmatch(string(src), -1) {
				actions[m[1]] = true
			}
		}
	calls:
		for _, loc := range auditCallStart.FindAllIndex(src, -1) {
			rest := string(src[loc[0]:])
			for _, re := range auditLiteral {
				if m := re.FindStringSubmatch(rest); m != nil {
					actions[m[1]] = true
					continue calls
				}
			}
			for _, re := range auditVariable {
				if m := re.FindStringSubmatch(rest); m != nil {
					if !auditVariableActionsKnown[filepath.Base(path)+":"+m[1]] {
						t.Errorf("%s: audit write with the variable action %s: add its callers to auditActionPatterns and auditVariableActionsKnown", path, m[1])
					}
					continue calls
				}
			}
			line := strings.SplitN(rest, "\n", 2)[0]
			t.Errorf("%s: audit write whose action the test cannot tell: %s", path, line)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"login", "logout", "login_failed", "promote", "cutover_confirmed", "salvage_download",
		"salvage_delete", "leftover_check", "salvage", "replica_repoint", "agent_pair", "replica_stop", "job_approve",
		"add_databases", "settings_update", "confirm_rejected", "inventory_auto", "password_reset_cli", "local_agent_reset_cli"} {
		if !actions[want] {
			t.Errorf("the source scan did not find the action %q: the patterns are stale", want)
		}
	}
	return actions
}

func TestAuditDetailSummaryPromote(t *testing.T) {
	if got, want := web.AuditDetailSummary("promote", `{"candidate_id":3,"accept_partial":true}`),
		"kandidat: #3; terima sebagian: ya"; got != want {
		t.Errorf("summary = %q, want %q", got, want)
	}
	// What the promote handler writes: false acceptances are left out.
	got := web.AuditDetailSummary("promote", `{"candidate":7,"mode":"planned","accept_partial":false,`+
		`"accept_unreachable":false,"accept_branched":true,"job_id":"0123456789abcdef"}`)
	for _, s := range []string{"kandidat: #7", "mode: terencana", "terima replika bercabang: ya", "pekerjaan: 01234567"} {
		if !strings.Contains(got, s) {
			t.Errorf("summary %q lacks %q", got, s)
		}
	}
	if strings.Contains(got, "sebagian") || strings.Contains(got, "accept") {
		t.Errorf("summary %q shows a false acceptance or a raw key", got)
	}
	// The promote mode in Indonesian; an unknown value passes through.
	if got := web.AuditDetailSummary("promote", `{"mode":"emergency"}`); got != "mode: darurat" {
		t.Errorf("summary = %q, want mode: darurat", got)
	}
	if got := web.AuditDetailSummary("promote", `{"mode":"lain"}`); got != "mode: lain" {
		t.Errorf("summary = %q, want mode: lain", got)
	}
	for _, c := range []struct{ action, detail, want string }{
		{"server_delete", "{}", ""},
		{"server_delete", "", ""},
		{"settings_update", `{"changed":["monitor_check_every","lag_threshold"]}`, "diubah: monitor_check_every, lag_threshold"},
		{"settings_update", `{"changes":{"disk_crit_pct":{"old":92,"new":99},"telegram_bot":"diubah"}}`,
			"perubahan: disk_crit_pct 92 → 99, telegram_bot diubah"},
		{"settings_update", `{"changes":{"nama_instansi":{"old":"","new":"RS"}}}`, "perubahan: nama_instansi (kosong) → RS"},
		{"server_snooze", `{"hours":24}`, "lama: 24 jam"},
		{"remove_databases", `{"databases":["a","b"],"drop_data":true}`, "database: a, b; hapus data: ya"},
		{"mysql_connect", `{"mysql_user_len":5,"host_len":9}`, "pengguna MySQL: 5 karakter; host: 9 karakter"},
		{"x", `bukan json`, "bukan json"},
		{"https_cert_upload", `{"names":["panel.local","10.0.0.5"]}`, "nama sertifikat: panel.local, 10.0.0.5"},
		{"x", `{"lain":{"a":1,"b":"c"}}`, `lain: {"a":1,"b":"c"}`},
		{"x", `{"wipe_list_len":3,"wipe_list_count":2}`, "kosongkan: 3 karakter; kosongkan: 2 item"},
	} {
		if got := web.AuditDetailSummary(c.action, c.detail); got != c.want {
			t.Errorf("AuditDetailSummary(%q, %q) = %q, want %q", c.action, c.detail, got, c.want)
		}
	}
}

// TestAuditDateInputs (design spec 5.6, 5.8 #5): the date filter is a
// date input and the page shows dates as dd-mm-yyyy HH:MM; the detail is
// a summary with the raw JSON in a <details>.
func TestAuditDateInputs(t *testing.T) {
	e := newEnv(t)
	c := e.cookie()
	ts := time.Now().Add(-time.Hour).Truncate(time.Minute)
	rep := e.pairedOnline(t, "replika-a")
	for _, detail := range []string{`{"candidate":3,"accept_partial":true}`,
		`{"candidate":` + itoa(rep.ID) + `,"accept_branched":true}`} {
		if _, err := e.st.AddAudit(store.AuditEntry{TS: ts, Username: "admin", IP: "10.1.1.1", Action: "promote",
			TargetKind: "master", DetailJSON: detail, Outcome: "ok"}); err != nil {
			t.Fatal(err)
		}
	}
	rec := e.do("GET", "/audit", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `type="date" id="sejak" name="sejak"`)
	rows := between(rec.Body.String(), "<tbody>", "</tbody>")
	for _, s := range []string{ts.Local().Format("02-01-2006 15:04"), "Promote replika",
		"kandidat: #3; terima sebagian: ya", "kandidat: replika-a; terima replika bercabang: ya", "<details", "{&#34;candidate&#34;:3,&#34;accept_partial&#34;:true}"} {
		if !strings.Contains(rows, s) {
			t.Errorf("audit rows lack %q:\n%s", s, rows)
		}
	}
	if strings.Contains(rows, ts.Local().Format("2006-01-02")) {
		t.Errorf("audit rows still show the date as yyyy-mm-dd:\n%s", rows)
	}
	if strings.Contains(rows, `class="badge`) {
		t.Errorf("audit rows use a raw daisyUI badge, not the badge partial:\n%s", rows)
	}
}

func TestAuditLabelUnknownReplicaAccount(t *testing.T) {
	e := newEnv(t)
	if _, err := e.st.AddAuditRecord(store.AuditEntry{TS: time.Now(), Username: store.AuditUserAgent,
		Action: "replica_account_unknown", TargetKind: "server", TargetID: 1, DetailJSON: "{}", Outcome: "ok"}); err != nil {
		t.Fatal(err)
	}
	rec := e.do("GET", "/audit", nil, e.cookie())
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "Akun replika tidak dikenal terlihat")
}
