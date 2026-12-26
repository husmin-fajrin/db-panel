package web_test

import (
	"encoding/json"
	"html/template"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The server page's MySQL card (design spec 5.6, 5.8 #3).

// TestServiceLineOf: the Layanan row says what was checked; red only when
// MySQL does not answer.
func TestServiceLineOf(t *testing.T) {
	for _, tc := range []struct {
		name             string
		active, mysqlOK  bool
		wantText, wantTn string
	}{
		{"mysql", true, true, "MySQL menjawab · layanan systemd mysql aktif", "success"},
		{"mysql", false, true, "MySQL menjawab · layanan systemd tidak terdeteksi (mungkin bukan systemd)", "neutral"},
		{"mysqld", true, false, "MySQL tidak menjawab", "error"},
		{"mysqld", false, false, "MySQL tidak menjawab", "error"},
	} {
		got := web.ServiceLineOf(tc.name, tc.active, tc.mysqlOK, false)
		if got.Text != tc.wantText || got.Tone != tc.wantTn {
			t.Errorf("serviceLineOf(%q, %v, %v) = %+v, want {%q %q}", tc.name, tc.active, tc.mysqlOK, got, tc.wantText, tc.wantTn)
		}
	}
}

func TestServiceLineOfRefusedListener(t *testing.T) {
	if got := web.ServiceLineOf("mysql", true, false, true); strings.Contains(got.Text, "tidak menjawab") || got.Tone != "error" {
		t.Errorf("serviceLineOf of a refused listener = %+v", got)
	}
}

// TestServerPageServiceLine: a MySQL that answers while systemd knows no
// unit is not shown as stopped.
func TestServerPageServiceLine(t *testing.T) {
	e, _, mon := controlEnv(t)
	if err := e.st.UpdateProbe(1, proto.ProbeResult{MySQL: proto.MySQLInfo{Installed: true, Version: "8.0.39",
		ServiceName: "mysql", ServiceActive: false, Port: 3306, DataDir: "/var/lib/mysql"}}, "v-test", time.Now()); err != nil {
		t.Fatal(err)
	}
	mon.setView(monitorViewOK(1))
	rec := e.do("GET", "/servers/1", nil, e.cookie())
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "MySQL menjawab · layanan systemd tidak terdeteksi (mungkin bukan systemd)")
	wantNoBody(t, rec, ">berhenti<")
}

// TestPrepareAgainUnderAdvanced: on a master, Siapkan sebagai master sits
// in the folded Tindakan lanjutan with its caption; elsewhere it is the
// primary button it always was.
func TestPrepareAgainUnderAdvanced(t *testing.T) {
	e, _, _ := newMySQLEnv(t)
	c := e.cookie()
	master := e.pairedOnline(t, "db-master")
	e.makeMaster(t, master, shopDatabases...)
	other := e.pairedOnline(t, "db-lain")
	if err := e.st.SetInventory(storeInventory(other.ID)); err != nil {
		t.Fatal(err)
	}

	body := e.do("GET", "/servers/1", nil, c).Body.String()
	adv := regexp.MustCompile(`(?s)<details[^>]*data-advanced[^>]*>.*?</details>`).FindString(body)
	if adv == "" {
		t.Fatalf("master page has no Tindakan lanjutan:\n%s", body)
	}
	for _, s := range []string{"Tindakan lanjutan", "Siapkan ulang (login pemeriksaan, pengaturan binlog)",
		`action="/servers/1/prepare-master"`, `data-confirm-action="prepare_master_again"`, "Siapkan sebagai master"} {
		if !strings.Contains(adv, s) {
			t.Errorf("Tindakan lanjutan lacks %q:\n%s", s, adv)
		}
	}
	if n := strings.Count(body, `action="/servers/1/prepare-master"`); n != 1 {
		t.Errorf("prepare-master forms on the master's page = %d, want 1", n)
	}

	body = e.do("GET", "/servers/2", nil, c).Body.String()
	if strings.Contains(body, "data-advanced") {
		t.Errorf("non-master page folds Siapkan sebagai master away:\n%s", body)
	}
	if !regexp.MustCompile(`<button type="submit" class="[^"]*btn-primary[^"]*"[^>]*>Siapkan sebagai master</button>`).MatchString(body) {
		t.Errorf("non-master page has no primary Siapkan sebagai master:\n%s", body)
	}
}

// TestServersListLocalLabel: the panel's own server is "server panel",
// never "Belum dipasangkan"; names do not wrap.
func TestServersListLocalLabel(t *testing.T) {
	e := newEnv(t, func(d *web.Deps) { d.LocalServerID = 1 })
	e.st.CreateServer("vm")
	e.st.CreateServer("db-baru")
	rec := e.do("GET", "/servers", nil, e.cookie())
	wantCode(t, rec, http.StatusOK)
	body := rec.Body.String()
	row := between(body, `href="/servers/1"`, "</tr>")
	if !strings.Contains(row, ">server panel<") || strings.Contains(row, "Belum dipasangkan") {
		t.Errorf("local server row:\n%s", row)
	}
	if row2 := between(body, `href="/servers/2"`, "</tr>"); !strings.Contains(row2, ">Belum dipasangkan<") {
		t.Errorf("unpaired server row:\n%s", row2)
	}
	if !regexp.MustCompile(`<td class="[^"]*whitespace-nowrap[^"]*"><a href="/servers/1"`).MatchString(body) {
		t.Errorf("server name cell may wrap:\n%s", body)
	}
	if strings.Contains(body[strings.Index(body, "<main"):], `class="badge`) {
		t.Errorf("raw daisyUI badge on the server list:\n%s", body)
	}
}

// monitorViewOK is a healthy master's view: MySQL answers.
func monitorViewOK(id int64) monitor.View {
	return monitor.View{ServerID: id, Role: store.RoleMaster, ReceivedAt: time.Now(),
		Status: monitor.Status{Code: monitor.StatusHealthy, Severity: monitor.SevOK, Detail: "Master menjawab dan bisa ditulisi"},
		Snap:   &proto.HealthSnapshot{MySQLOK: true}}
}

// storeInventory is a connected inventory with every grant.
func storeInventory(id int64) store.Inventory {
	return store.Inventory{ServerID: id, Connected: true, Version: "8.0.39", Series: "8.0",
		Databases: shopDatabases, UpdatedAt: time.Now()}
}

// TestDatabasesPageNotes (spec 5.6, R-058): Tambah and Lepas without
// dropping the data both say that a database added again has its content
// on the replica dropped first.
func TestDatabasesPageNotes(t *testing.T) {
	e, _, _ := newMySQLEnv(t)
	c := e.cookie()
	e.subsetReplica(t, []string{"gudang", "toko"}, archiveDatabases...)
	rec := e.do("GET", "/replicas/2/databases", nil, c)
	wantCode(t, rec, http.StatusOK)
	const note = "bila ditambahkan lagi, isi di replika dibuang lebih dulu"
	body := rec.Body.String()
	addForm, removeForm, ok := strings.Cut(body, `action="/replicas/2/databases/remove"`)
	if !ok {
		t.Fatalf("no remove form:\n%s", body)
	}
	addForm = addForm[strings.Index(addForm, `action="/replicas/2/databases/add"`):]
	if !strings.Contains(addForm, note) {
		t.Errorf("Tambah lacks the note:\n%s", addForm)
	}
	_, keep, _ := strings.Cut(removeForm, "Hapus datanya juga di replika")
	if keep, _, _ = strings.Cut(keep, "</form>"); !strings.Contains(keep, note) {
		t.Errorf("Lepas without dropping the data lacks the note:\n%s", keep)
	}
}

// The address for replicas on the master page (spec 5.1, "Alamat master").

// msgMasterSourceConfirm is T4, with the typed address left for the
// browser to fill in (data-confirm-value-from).
const msgMasterSourceConfirm = "Ubah alamat master untuk replika menjadi %s? Replika baru dan Resync ulang akan menyalin dari alamat itu."

// TestMasterSourceNeedsConfirm: changing the address needs a light
// confirmation before any other check; without one the answer is 403 and
// the stored address is unchanged, whatever was posted. A token through
// the session's window will do; the save button opens the light dialog
// with T4.
func TestMasterSourceNeedsConfirm(t *testing.T) {
	e, _, _ := windowEnv(t)
	c := e.cookie()
	wantBody(t, e.do("GET", "/masters/1", nil, c), `data-confirm-action="master_source"`, `data-confirm-kind="master"`,
		`data-confirm-id="1"`, `data-confirm-light="1"`, `data-confirm-value-from="source_host source_port"`,
		`data-confirm-text="`+msgMasterSourceConfirm+`"`)
	good := url.Values{"source_host": {"192.168.5.9"}, "source_port": {"3307"}}
	bad := url.Values{"source_host": {"10.0.0.9 --x"}, "source_port": {"0"}}
	unchanged := func(what string) {
		t.Helper()
		got, err := e.st.GetTopologyByMaster(1)
		if err != nil || got.SourceHost != "10.0.0.1" || got.SourcePort != 3306 || got.SourceChangedBy != "" {
			t.Fatalf("%s: topology = %+v, %v; want 10.0.0.1:3306 unchanged", what, got, err)
		}
	}
	for _, form := range []url.Values{good, bad} {
		for _, tok := range []string{"", "salah"} {
			f := url.Values{"source_host": form["source_host"], "source_port": form["source_port"]}
			if tok != "" {
				f.Set("confirm_token", tok)
			}
			rec := e.do("POST", "/masters/1/source", f, c)
			wantCode(t, rec, http.StatusForbidden)
			wantBody(t, rec, msgConfirmInvalid)
			wantNoBody(t, rec, msgSourceHostBad)
			unchanged("post without a confirmation")
		}
	}
	// A token for another action does not do either.
	f := url.Values{"source_host": good["source_host"], "source_port": good["source_port"],
		"confirm_token": {windowToken(t, e, web.ActRepairToken, "server", 1, c)}}
	wantCode(t, e.do("POST", "/masters/1/source", f, c), http.StatusForbidden)
	unchanged("post with another action's confirmation")

	f.Set("confirm_token", windowToken(t, e, web.ActMasterSource, "master", 1, c))
	rec := e.do("POST", "/masters/1/source", f, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/masters/1?pesan=sumber")
	if got, _ := e.st.GetTopologyByMaster(1); got.SourceHost != "192.168.5.9" || got.SourcePort != 3307 {
		t.Fatalf("topology after a confirmed post = %+v", got)
	}
}

// msgSourceHostBad is the refusal of an address that is not a host.
const msgSourceHostBad = "Alamat master tidak valid: isi alamat IP atau nama host saja."

// TestMasterSourceAuditOldAndNew: the master_source entry holds the
// address before and after the change; a refused change is audited too.
func TestMasterSourceAuditOldAndNew(t *testing.T) {
	e, _, _ := windowEnv(t)
	c := e.cookie()
	post := func(host, port string) {
		t.Helper()
		f := url.Values{"source_host": {host}, "source_port": {port},
			"confirm_token": {windowToken(t, e, web.ActMasterSource, "master", 1, c)}}
		if rec := e.do("POST", "/masters/1/source", f, c); rec.Code >= 500 {
			t.Fatalf("POST source: %d", rec.Code)
		}
	}
	post("192.168.5.9", "3307")
	post("db baru", "3306")
	var got []string
	for _, en := range auditEntries(t, e.st) {
		if en.Action == "master_source" {
			if en.TargetKind != "master" || en.TargetID != 1 {
				t.Fatalf("master_source entry = %+v", en)
			}
			got = append(got, en.Outcome+" "+en.DetailJSON)
		}
	}
	want := []string{
		`ok {"old_source_host":"10.0.0.1","old_source_port":3306,"source_host":"192.168.5.9","source_port":"3307"}`,
		// A refused post's text values are kept as lengths only (the
		// audit log's rule for refused input); nothing changed.
		msgSourceHostBad + ` {"old_source_host_len":11,"old_source_port":3307,"source_host_len":7,"source_port_len":4}`,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("master_source entries =\n%q\nwant\n%q", got, want)
	}
}

// TestMasterSourceBanner: the "Arahkan agent replika" banner says who set
// the address and when: T5 for a user, T5b for a promote job; a topology
// without that record (older installs) shows the banner without either.
func TestMasterSourceBanner(t *testing.T) {
	e, _, clock := windowEnv(t)
	c := e.cookie()
	const t5 = "Alamat ini diubah oleh"
	const t5b = "Alamat ini dipasang panel saat promote"
	rec := e.do("GET", "/masters/1?pesan=sumber", nil, c)
	wantBody(t, rec, "data-set-source", "Arahkan agent replika")
	wantNoBody(t, rec, t5, t5b)

	f := url.Values{"source_host": {"192.168.5.9"}, "source_port": {"3307"},
		"confirm_token": {windowToken(t, e, web.ActMasterSource, "master", 1, c)}}
	wantCode(t, e.do("POST", "/masters/1/source", f, c), http.StatusSeeOther)
	at := clock.Now().Local().Format("02-01-2006 15:04")
	rec = e.do("GET", "/masters/1?pesan=sumber", nil, c)
	wantBody(t, rec, "data-set-source", "Alamat ini diubah oleh admin pada "+at+
		". Pastikan itu memang alamat server db-master sebelum menjalankan perintah di bawah.")
	wantNoBody(t, rec, t5b)

	// After a promote: the address is the job's.
	third := e.pairedOnline(t, "db-tiga")
	topo, err := e.st.GetTopologyByMaster(1)
	if err != nil {
		t.Fatal(err)
	}
	const jobID = "0123456789abcdef0123456789abcdef"
	swapped := time.Date(2026, 11, 28, 9, 15, 0, 0, time.UTC)
	if err := e.st.SwapMaster(topo.ID, 1, 2, "10.0.0.2", 3306, "job:"+jobID, swapped); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.AddReplica(topo.ID, third.ID, nil); err != nil {
		t.Fatal(err)
	}
	rec = e.do("GET", "/masters/2?pesan=sumber", nil, c)
	wantBody(t, rec, "data-set-source", "Alamat ini dipasang panel saat promote (pekerjaan "+jobID+") pada "+
		swapped.Local().Format("02-01-2006 15:04")+".")
	wantNoBody(t, rec, t5)
}

// TestFirstPrepareMasterNeedsConfirm (spec 5.1): "Siapkan sebagai master"
// of a server without a topology is a light action (ActPrepareMaster):
// without a token 403 and no job; a window token starts it. A light token
// never prepares a master again (ActPrepareMasterAgain stays heavy).
func TestFirstPrepareMasterNeedsConfirm(t *testing.T) {
	e, f, _ := windowEnv(t)
	c := e.cookie()
	fresh := e.pairedOnline(t, "db-baru") // server 3, connected, no topology
	if err := e.st.SetInventory(store.Inventory{ServerID: fresh.ID, Connected: true, Version: "8.0.39", Series: "8.0",
		UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	path := "/servers/3/prepare-master"
	wantBody(t, e.do("GET", "/servers/3", nil, c), `action="`+path+`"`,
		`data-confirm-action="prepare_master" data-confirm-kind="server" data-confirm-id="3" data-confirm-light="1"`)
	for _, tok := range []string{"", "salah"} {
		form := url.Values{}
		if tok != "" {
			form.Set("confirm_token", tok)
		}
		rec := e.do("POST", path, form, c)
		wantCode(t, rec, http.StatusForbidden)
		wantBody(t, rec, msgConfirmInvalid)
	}
	wantCalls(t, f)
	rec := e.do("POST", path, url.Values{"confirm_token": {windowToken(t, e, web.ActPrepareMaster, "server", fresh.ID, c)}}, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantCalls(t, f, "prepare 3")

	// Server 1 is a master already: a light token does not prepare it again.
	rec = e.do("POST", "/servers/1/prepare-master", url.Values{"confirm_token": {windowToken(t, e, web.ActPrepareMaster, "server", 1, c)}}, c)
	wantCode(t, rec, http.StatusForbidden)
	wantCalls(t, f, "prepare 3")
}

// TestReconnectMySQLNeedsConfirmOnlyWithStoredAccount (spec 5.1):
// "Hubungkan MySQL" on a server whose account is stored (inventory
// Connected) is a light action (ActConnectMySQL), asked before any other
// check; the first connection of a server needs no token.
func TestReconnectMySQLNeedsConfirmOnlyWithStoredAccount(t *testing.T) {
	e, f, _ := windowEnv(t)
	c := e.cookie()
	form := url.Values{"user": {"admin"}, "password": {mysqlSecret}}
	wantBody(t, e.do("GET", "/servers/1", nil, c), `action="/servers/1/mysql/connect"`,
		`data-confirm-action="connect_mysql" data-confirm-kind="server" data-confirm-id="1" data-confirm-light="1"`)
	for _, post := range []url.Values{form, {"user": {""}}, {"user": {"admin"}, "confirm_token": {"salah"}}} {
		rec := e.do("POST", "/servers/1/mysql/connect", post, c)
		wantCode(t, rec, http.StatusForbidden)
		wantBody(t, rec, msgConfirmInvalid)
		wantNoBody(t, rec, "Nama pengguna MySQL wajib diisi")
	}
	wantCalls(t, f)
	confirmed := url.Values{"user": form["user"], "password": form["password"],
		"confirm_token": {windowToken(t, e, web.ActConnectMySQL, "server", 1, c)}}
	rec := e.do("POST", "/servers/1/mysql/connect", confirmed, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/servers/1?pesan=terhubung")
	wantCalls(t, f, "connect 1")

	// Server 3 has never been connected: no token, and its form asks for none.
	e.pairedOnline(t, "db-baru")
	wantNoBody(t, e.do("GET", "/servers/3", nil, c), `data-confirm-action="connect_mysql"`)
	rec = e.do("POST", "/servers/3/mysql/connect", form, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantCalls(t, f, "connect 1", "connect 3")
}

// T20 and T20b (spec 5.11), copied from the spec.
const (
	msgRestartReadOnlyT20 = `MySQL di master ini akan menjadi baca-saja sesudah restart berikutnya, karena pengaturan baca-saja lama masih tersimpan. ` +
		`Sekarang aplikasi tetap bisa menulis. Tekan "Perbaiki pengaturan tersimpan": tidak ada restart dan tidak ada gangguan.`
	msgStoredRepairedT20b = "Pengaturan tersimpan di master %s sudah dibetulkan; master tetap bisa ditulis sesudah restart."
)

// repairForm is the "Perbaiki pengaturan tersimpan" dialog's form on a
// master page body ("" when there is none).
func repairForm(body string) string {
	if !strings.Contains(body, `<dialog id="modal-repair"`) {
		return ""
	}
	return between(body, `<dialog id="modal-repair"`, "</dialog>")
}

// TestMasterPageShowsRestartWarning (spec 5.4 item 4, K30): T20 and the
// "Perbaiki pengaturan tersimpan" button show on the master page while
// the agent reports restart_read_only and the master is not "Terkunci";
// the button is the "Buka kunci master" action (same route, heavy
// unlock_master token, typed name) with repair=1.
func TestMasterPageShowsRestartWarning(t *testing.T) {
	e, _, mon := controlEnv(t)
	c := e.cookie()
	t20 := template.HTMLEscapeString(msgRestartReadOnlyT20)

	mon.setView(restartView(monitor.StatusHealthy))
	rec := e.do("GET", "/masters/1", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, t20, `data-open-modal="modal-repair"`, "Perbaiki pengaturan tersimpan")
	form := repairForm(rec.Body.String())
	for _, want := range []string{`action="/masters/1/unlock"`, `name="repair" value="1"`, `data-confirm-action="unlock_master"`,
		`data-confirm-danger="1"`, `data-confirm-kind="master"`, `data-confirm-id="1"`, `data-confirm-name="db-master"`} {
		if !strings.Contains(form, want) {
			t.Errorf("repair dialog lacks %s:\n%s", want, form)
		}
	}
	if n := strings.Count(rec.Body.String(), t20); n != 1 {
		t.Errorf("T20 shown %d times, want once", n)
	}
	// Not locked: no "Buka kunci master".
	wantNoBody(t, rec, `data-open-modal="modal-unlock"`)

	// "Terkunci" (read-only now): Buka kunci master and its texts, no T20.
	mon.setView(restartView(monitor.StatusLocked))
	rec = e.do("GET", "/masters/1", nil, c)
	wantBody(t, rec, `data-open-modal="modal-unlock"`)
	wantNoBody(t, rec, t20, "modal-repair", "Perbaiki pengaturan tersimpan")

	// The field false: nothing.
	v := restartView(monitor.StatusHealthy)
	v.Snap = &proto.HealthSnapshot{MySQLOK: true, RolePin: "master"}
	mon.setView(v)
	wantNoBody(t, e.do("GET", "/masters/1", nil, c), t20, "modal-repair", "Perbaiki pengaturan tersimpan")
}

// restartView is master 1 with status code, its live report (just
// received) carrying restart_read_only.
func restartView(code string) monitor.View {
	return monitor.View{ServerID: 1, Role: store.RoleMaster, Status: monitor.Status{Code: code},
		ReceivedAt: time.Now(), Snap: &proto.HealthSnapshot{MySQLOK: true, RolePin: "master", RestartReadOnly: true}}
}

// TestNoRestartWarningFromStaleSnapshot: T20 says the applications can
// write now, so it shows only from a live report (monitor.Live) of a
// master whose status is "Sehat": not from a report of the agent's
// backlog, one restored at the panel's start, one older than StaleAfter,
// one from an agent that is offline now, nor beside any other status
// ("Diduga tumbang", "Agent offline", "Tidak terjangkau", ...).
func TestNoRestartWarningFromStaleSnapshot(t *testing.T) {
	e, _, mon := controlEnv(t)
	c := e.cookie()
	t20 := template.HTMLEscapeString(msgRestartReadOnlyT20)
	show := func(v monitor.View) string {
		t.Helper()
		mon.setView(v)
		rec := e.do("GET", "/masters/1", nil, c)
		wantCode(t, rec, http.StatusOK)
		return rec.Body.String()
	}
	if body := show(restartView(monitor.StatusHealthy)); !strings.Contains(body, t20) {
		t.Fatal("no T20 from a live report of a healthy master")
	}
	cases := map[string]func(v *monitor.View){
		"backlog":        func(v *monitor.View) { v.Backlog = true },
		"restored":       func(v *monitor.View) { v.Restored = true },
		"stale":          func(v *monitor.View) { v.ReceivedAt = time.Now().Add(-24 * time.Hour) },
		"never-received": func(v *monitor.View) { v.ReceivedAt = time.Time{} },
		"down": func(v *monitor.View) {
			v.Status = monitor.Status{Code: monitor.StatusDown, Severity: monitor.SevCrit, Detail: "Diduga tumbang (agent offline)"}
		},
		"agent-offline-status": func(v *monitor.View) { v.Status = monitor.Status{Code: monitor.StatusAgentOffline} },
		"unreachable":          func(v *monitor.View) { v.Status = monitor.Status{Code: monitor.StatusUnreachable} },
		"awaiting-report":      func(v *monitor.View) { v.Status = monitor.Status{Code: monitor.StatusAwaitingReport} },
	}
	for name, mod := range cases {
		v := restartView(monitor.StatusHealthy)
		mod(&v)
		if body := show(v); strings.Contains(body, t20) || strings.Contains(body, "modal-repair") {
			t.Errorf("%s: T20 or the repair button shown", name)
		}
	}
	// The agent offline now (its connection gone), the report otherwise
	// live and healthy.
	e.hub.Detach(1, fakeConn{})
	if body := show(restartView(monitor.StatusHealthy)); strings.Contains(body, t20) || strings.Contains(body, "modal-repair") {
		t.Error("agent offline: T20 or the repair button shown")
	}
}

// TestNoRestartWarningFromOldAgent: a report without restart_read_only
// (an agent before the field) means not known: no warning, no button.
func TestNoRestartWarningFromOldAgent(t *testing.T) {
	e, _, mon := controlEnv(t)
	var snap proto.HealthSnapshot
	old := `{"mysql_ok":true,"version":"8.0.46","read_only":false,"super_read_only":false,"agent_version":"0.2.0","role_pin":"master"}`
	if err := json.Unmarshal([]byte(old), &snap); err != nil {
		t.Fatal(err)
	}
	// A live report of a healthy master: only the field is missing.
	mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster, Status: monitor.Status{Code: monitor.StatusHealthy},
		ReceivedAt: time.Now(), Snap: &snap})
	rec := e.do("GET", "/masters/1", nil, e.cookie())
	wantCode(t, rec, http.StatusOK)
	wantNoBody(t, rec, template.HTMLEscapeString(msgRestartReadOnlyT20), "modal-repair", "Perbaiki pengaturan tersimpan")
}

// The way out for an account MySQL does not know at localhost, or a socket
// the agent cannot reach: MySQL's own address and port.
func TestConnectMySQLWithPort(t *testing.T) {
	e, f, _ := newMySQLEnv(t)
	c := e.cookie()
	e.pairedOnline(t, "db-utama")
	post := func(host, port string) int {
		return e.do("POST", "/servers/1/mysql/connect",
			url.Values{"user": {"admin"}, "password": {"x"}, "host": {host}, "port": {port}}, c).Code
	}
	rec := e.do("GET", "/servers/1", nil, c)
	wantBody(t, rec, `name="port"`)
	for _, bad := range []string{"0", "65536", "-1", "abc"} {
		if code := post("127.0.0.1", bad); code != http.StatusBadRequest {
			t.Errorf("port %q: code %d", bad, code)
		}
	}
	if len(f.connects) != 0 {
		t.Fatalf("a bad port reached the agent: %+v", f.connects)
	}
	post("127.0.0.1", "3307")
	if len(f.connects) != 1 || f.connects[0].Host != "127.0.0.1" || f.connects[0].Port != 3307 {
		t.Errorf("connect params = %+v, want 127.0.0.1 port 3307", f.connects)
	}
}
