package web_test

// R-125: the audit of a job started through a confirmation dialog records
// what the dialog showed and what the operator acknowledged.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// listHash is the hash the audit carries for an approved list.
func listHash(names ...string) string {
	s := slices.Clone(names)
	slices.Sort(s)
	sum := sha256.Sum256([]byte(strings.Join(s, "\n")))
	return hex.EncodeToString(sum[:])
}

// newestAudit is the newest entry of action and its detail.
func newestAudit(t *testing.T, e *env, action string) (store.AuditEntry, map[string]any) {
	t.Helper()
	entries := auditEntries(t, e.st)
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Action != action {
			continue
		}
		var d map[string]any
		if err := json.Unmarshal([]byte(entries[i].DetailJSON), &d); err != nil {
			t.Fatal(err)
		}
		return entries[i], d
	}
	t.Fatalf("no audit entry %q", action)
	return store.AuditEntry{}, nil
}

// wantDetail checks the fields of want in the newest entry of action
// (numbers as float64, as JSON reads them).
func wantDetail(t *testing.T, e *env, action string, want map[string]any) {
	t.Helper()
	entry, d := newestAudit(t, e, action)
	for k, v := range want {
		got := d[k]
		if l, ok := v.([]string); ok {
			b, _ := json.Marshal(l)
			g, _ := json.Marshal(got)
			if string(g) != string(b) {
				t.Errorf("%s: %s = %s, want %s (detail %s)", action, k, g, b, entry.DetailJSON)
			}
			continue
		}
		if got != v {
			t.Errorf("%s: %s = %v, want %v (detail %s)", action, k, got, v, entry.DetailJSON)
		}
	}
}

// approved is the detail of an approved list of names out of shown.
func approved(shown int, names ...string) map[string]any {
	return map[string]any{"shown_databases": float64(shown), "approved_count": float64(len(names)),
		"approved_sha256": listHash(names...)}
}

func plus(m map[string]any, kv ...any) map[string]any {
	for i := 0; i < len(kv); i += 2 {
		m[kv[i].(string)] = kv[i+1]
	}
	return m
}

func TestAuditResyncRecordsApprovedList(t *testing.T) {
	e, _, _ := controlEnv(t)
	c := e.cookie()
	if err := e.st.SetInventory(store.Inventory{ServerID: 2, Connected: true, Version: "8.0.39",
		Databases: shopDatabases, UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	post := func(list ...string) {
		form := url.Values{"confirm_name": {"db-replika"}, "wipe_list[]": list}
		wantCode(t, e.do("POST", "/replicas/2/resync", withToken(t, e, form, web.ActResync, "replica", 2), c),
			http.StatusSeeOther)
	}
	post("toko", "gudang")
	wantDetail(t, e, "replica_resync", approved(2, "gudang", "toko"))
	_, first := newestAudit(t, e, "replica_resync")
	post("toko")
	wantDetail(t, e, "replica_resync", approved(1, "toko"))
	if _, second := newestAudit(t, e, "replica_resync"); first["approved_sha256"] == second["approved_sha256"] {
		t.Errorf("a changed list keeps the hash %v", second["approved_sha256"])
	}
}

func TestAuditCreateReplicaRecordsAcknowledgements(t *testing.T) {
	e, _, _ := newMySQLEnv(t)
	c := e.cookie()
	master := e.pairedOnline(t, "db-master")
	e.pairedOnline(t, "db-calon")
	e.makeMaster(t, master, shopDatabases...)
	form := url.Values{"target": {"2"}, "databases": {"toko"}, "confirm_wipe": {"1"}, "shown_databases": {"2"},
		// Never recorded.
		"password": {mysqlSecret}, "token": {mysqlSecret}}
	form = withToken(t, e, form, web.ActCreateReplica, "master", 1)
	wantCode(t, e.do("POST", "/masters/1/replicas", form, c), http.StatusSeeOther)
	wantDetail(t, e, "create_replica", plus(approved(2, "toko"), "confirm_wipe", true))
	entry, _ := newestAudit(t, e, "create_replica")
	wantNoSecretInDetail(t, entry)
	if strings.Contains(entry.DetailJSON, form.Get("confirm_token")) {
		t.Errorf("the audit holds the confirmation token: %s", entry.DetailJSON)
	}
	// Database names and sizes only: nothing of what they hold.
	if strings.Contains(entry.DetailJSON, "bytes") || strings.Contains(entry.DetailJSON, "tables") {
		t.Errorf("the audit holds inventory contents: %s", entry.DetailJSON)
	}
}

func TestAuditRebuildRecordsConnectionAcknowledgement(t *testing.T) {
	e, f, topo := promotedEnv(t)
	c := e.cookie()
	if err := e.st.SetCutoverPending(topo.ID, false); err != nil {
		t.Fatal(err)
	}
	f.setConnections(1, proto.ConnectionRow{Host: "10.0.0.50", User: "app", DB: "simrs", Count: 3, Kind: "sql"})
	setLeftover(t, e, topo, threeLeftover())
	form := withToken(t, e, rebuildForm("accept_connections", "1", "shown_databases", "2"), web.ActRebuildOldMaster, "server", 1)
	wantCode(t, e.do("POST", "/masters/2/replicas", form, c), http.StatusSeeOther)
	wantDetail(t, e, "create_replica", plus(approved(2, "toko", "gudang"),
		"accept_connections", true, "confirm_wipe", true))
}

func TestAuditDatabaseChangesRecordApprovedList(t *testing.T) {
	e, _, _ := newMySQLEnv(t)
	c := e.cookie()
	e.subsetReplica(t, []string{"gudang", "toko"}, archiveDatabases...)
	form := withToken(t, e, url.Values{"databases": {"arsip"}, "shown_databases": {"1"}}, web.ActAddDatabases, "replica", 2)
	wantCode(t, e.do("POST", "/replicas/2/databases/add", form, c), http.StatusSeeOther)
	wantDetail(t, e, "add_databases", approved(1, "arsip"))
	form = withToken(t, e, url.Values{"databases": {"gudang"}, "drop_data": {"1"}, "confirm_name": {"db-replika"},
		"shown_databases": {"2"}},
		web.ActRemoveDatabases, "replica", 2)
	wantCode(t, e.do("POST", "/replicas/2/databases/remove", form, c), http.StatusSeeOther)
	wantDetail(t, e, "remove_databases", plus(approved(2, "gudang"), "drop_data", true))
}

func TestAuditJobApproveRecordsWhatWasShown(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	f.connections = map[int64]proto.ConnectionsResult{1: {Typed: true, TakenAt: time.Now(),
		Rows: []proto.ConnectionRow{{Host: "10.0.0.9", User: "app", Count: 2, Kind: "sql"}}}}
	f.drops = map[string]bool{}
	approve := func(id, params string, form url.Values) {
		storeJob(t, e.st, id, orchestrator.KindCreateReplica, 1, params, store.JobWaiting, "Periksa master")
		f.drops[id] = true
		wantCode(t, e.do("POST", "/jobs/"+id+"/approve",
			withToken(t, e, form, "job_approve:"+id, "job", 1), c), http.StatusSeeOther)
	}
	approve("5555555555555555555555555555555a",
		`{"master_server_id":2,"wait_reason":"wipe","wait_list":["b","a"]}`, url.Values{})
	wantDetail(t, e, "job_approve", approved(2, "a", "b"))
	approve("5555555555555555555555555555555b",
		`{"master_server_id":2,"wait_reason":"add_existing","add_existing":["rekap"]}`,
		url.Values{"confirm_db[]": {"rekap"}})
	wantDetail(t, e, "job_approve", approved(1, "rekap"))
	approve("5555555555555555555555555555555c",
		`{"master_server_id":2,"rebuild_old_master":true,"wait_reason":"wipe","wait_list":["a"]}`,
		url.Values{"accept_connections": {"1"}})
	wantDetail(t, e, "job_approve", plus(approved(1, "a"), "accept_connections", true))
}

func TestAuditJobRetryRecordsAcknowledgements(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	f.results = map[int64]proto.ConnectResult{
		1: {Databases: shopDatabases},
		2: {Databases: append(slices.Clone(shopDatabases), proto.DatabaseInfo{Name: "arsip"})},
	}
	failedResyncJob(t, e, f, resyncJob, "arsip", "gudang", "toko")
	wantCode(t, e.do("POST", "/jobs/"+resyncJob+"/retry/prepare", url.Values{}, c), http.StatusSeeOther)
	form := withToken(t, e, url.Values{"wipe_only[]": {"arsip"}}, "job_retry:"+resyncJob, "job", 2)
	wantCode(t, e.do("POST", "/jobs/"+resyncJob+"/retry", form, c), http.StatusSeeOther)
	wantDetail(t, e, "job_retry", plus(approved(3, "arsip", "gudang", "toko"), "wipe_only", []string{"arsip"}))
}

// The ticks of the buttons that resume a promote job.
func TestAuditPromoteButtonsRecordTicks(t *testing.T) {
	e, _, _ := controlEnv(t)
	c := e.cookie()
	storeJob(t, e.st, plannedJob, orchestrator.KindPromotePlanned, 1,
		`{"master_server_id":1,"candidate_server_id":2,"promotion_id":1,"promote_sent":true}`, store.JobPartial,
		"Kunci master", "Jadikan master baru")
	post := func(path, action string, form url.Values) {
		e.do("POST", "/jobs/"+plannedJob+path, withToken(t, e, form, action+":"+plannedJob, "job", 1), c)
	}
	post("/open-master", web.ActJobOpenMaster, url.Values{"ack_own": {"1"}, "own_count": {"4"}})
	wantDetail(t, e, "promote_open_master", map[string]any{"ack_own": true, "shown_own_count": float64(4)})
	post("/continue-sent", web.ActJobContinue, url.Values{"ack_sent": {"1"}, "own_count": {"5"}, "box": {"P143"}})
	wantDetail(t, e, "promote_continue_sent", map[string]any{"ack_sent": true, "shown_own_count": float64(5)})
	post("/continue-promote", web.ActJobContinue, url.Values{"own_count": {"6"}})
	wantDetail(t, e, "promote_continue", map[string]any{"shown_own_count": float64(6)})
}

// TestAuditAcknowledgementSummary: the audit page words the new fields,
// the hash whole, and cuts anything that is not one.
func TestAuditAcknowledgementSummary(t *testing.T) {
	h := listHash("a")
	got := web.AuditDetailSummary("job_retry", `{"shown_databases":3,"approved_count":2,"approved_sha256":"`+h+`",`+
		`"accept_connections":true,"confirm_wipe":true,"ack_own":true,"ack_sent":true,"shown_own_count":4}`)
	want := "database ditampilkan: 3; database disetujui: 2; sidik daftar disetujui (SHA-256): " + h +
		"; koneksi tersisa disetujui: ya; penghapusan data disetujui: ya; pernyataan Buka master dicentang: ya" +
		"; pernyataan Teruskan promote dicentang: ya; transaksi hanya di master yang ditampilkan: 4"
	if got != want {
		t.Errorf("summary = %q\nwant      %q", got, want)
	}
	long := web.AuditDetailSummary("job_retry", `{"approved_sha256":"<b>`+strings.Repeat("x", 500)+`"}`)
	if len([]rune(long)) > 120 {
		t.Errorf("a value that is no hash is not cut: %d runes", len([]rune(long)))
	}
}

// The number of databases shown is the one the form carried, not one counted
// again at the post.
func TestAuditShownCountComesFromTheForm(t *testing.T) {
	e, _, _ := newMySQLEnv(t)
	c := e.cookie()
	e.subsetReplica(t, []string{"gudang", "toko"}, archiveDatabases...)
	hidden := func(n int) string {
		return fmt.Sprintf(`<input type="hidden" name="shown_databases" value="%d">`, n)
	}
	page := e.do("GET", "/replicas/2/databases", nil, c).Body.String()
	add, remove, _ := strings.Cut(page, `action="/replicas/2/databases/remove"`)
	if !strings.Contains(add, hidden(1)) || !strings.Contains(remove, hidden(2)) {
		t.Fatalf("the forms do not carry what they show:\n%s", page)
	}
	post := func(path, action string, form url.Values) {
		wantCode(t, e.do("POST", path, withToken(t, e, form, action, "replica", 2), c), http.StatusSeeOther)
	}
	// As seen before the inventory changed under the open page.
	post("/replicas/2/databases/add", web.ActAddDatabases,
		url.Values{"databases": {"arsip"}, "shown_databases": {"7"}})
	wantDetail(t, e, "add_databases", map[string]any{"shown_databases": float64(7)})
	// Missing or not a count: unknown, and the action is not refused.
	for _, bad := range []string{"", "-1", "abc", "1.5", "1000001", "99999999999999999999"} {
		form := url.Values{"databases": {"arsip"}}
		if bad != "" {
			form.Set("shown_databases", bad)
		}
		post("/replicas/2/databases/add", web.ActAddDatabases, form)
		wantDetail(t, e, "add_databases", map[string]any{"shown_databases": "tidak diketahui"})
		post("/replicas/2/databases/remove", web.ActRemoveDatabases, url.Values{"databases": {"gudang"},
			"shown_databases": {bad}})
		wantDetail(t, e, "remove_databases", map[string]any{"shown_databases": "tidak diketahui"})
	}
}

// The create and rebuild forms carry the count they show.
func TestAuditReplicaFormCarriesShownCount(t *testing.T) {
	e, _, _ := controlEnv(t)
	e.pairedOnline(t, "db-calon")
	rec := e.do("GET", "/masters/1/replicas/new", nil, e.cookie())
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `<input type="hidden" name="shown_databases" value="2">`)
}

// An unknown count of the master's own transactions (box P197 posts -1) is
// never recorded as a number.
func TestAuditUnknownOwnCount(t *testing.T) {
	e, _, _ := controlEnv(t)
	c := e.cookie()
	storeJob(t, e.st, plannedJob, orchestrator.KindPromotePlanned, 1,
		`{"master_server_id":1,"candidate_server_id":2,"promotion_id":1,"promote_sent":true}`, store.JobPartial,
		"Kunci master", "Jadikan master baru")
	post := func(path, action string, form url.Values) {
		e.do("POST", "/jobs/"+plannedJob+path, withToken(t, e, form, action+":"+plannedJob, "job", 1), c)
	}
	const unknown = "tidak diketahui"
	post("/continue-sent", web.ActJobContinue, url.Values{"ack_sent": {"1"}, "own_count": {"-1"}, "box": {"P197"}})
	wantDetail(t, e, "promote_continue_sent", map[string]any{"shown_own_count": unknown})
	post("/continue-sent", web.ActJobContinue, url.Values{"ack_sent": {"1"}, "box": {"P197"}})
	wantDetail(t, e, "promote_continue_sent", map[string]any{"shown_own_count": unknown})
	// A box without a count showed none: nothing is recorded.
	post("/continue-sent", web.ActJobContinue, url.Values{"ack_sent": {"1"}, "box": {"P143"}})
	if _, d := newestAudit(t, e, "promote_continue_sent"); d["shown_own_count"] != nil {
		t.Errorf("shown_own_count = %v for a box that showed none", d["shown_own_count"])
	}
	post("/open-master", web.ActJobOpenMaster, url.Values{"ack_own": {"1"}, "own_count": {"x"}})
	wantDetail(t, e, "promote_open_master", map[string]any{"shown_own_count": unknown})
	post("/continue-promote", web.ActJobContinue, url.Values{})
	wantDetail(t, e, "promote_continue", map[string]any{"shown_own_count": unknown})
	// Words stay words in a refused action's entry too, which keeps only
	// the lengths of other strings.
	e.do("POST", "/jobs/"+plannedJob+"/open-master", url.Values{"own_count": {"-1"}}, c)
	wantDetail(t, e, "promote_open_master", map[string]any{"shown_own_count": unknown})
}
