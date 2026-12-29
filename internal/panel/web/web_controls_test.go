package web_test

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/hub"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/notify"
	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// fakeMonitor serves views set by the test and records CheckNow and Snooze.
type fakeMonitor struct {
	mu      sync.Mutex
	views   map[int64]monitor.View
	checks  []int64
	snoozes []snoozeCall
	// configures lists the servers ConfigureServer was called for.
	configures []int64
	err        error // returned by CheckNow and Snooze when set
}

type snoozeCall struct {
	id    int64
	until *time.Time
}

func (m *fakeMonitor) View(id int64) (monitor.View, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.views[id]
	return v, ok
}

func (m *fakeMonitor) Views() map[int64]monitor.View {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[int64]monitor.View, len(m.views))
	for id, v := range m.views {
		out[id] = v
	}
	return out
}

func (m *fakeMonitor) CheckNow(_ context.Context, id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.checks = append(m.checks, id)
	return m.err
}

func (m *fakeMonitor) Snooze(id int64, until *time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.snoozes = append(m.snoozes, snoozeCall{id, until})
	return m.err
}

// ConfigureServer records the call and, like the Monitor (Ruling R22),
// forgets the server's last backup report: its view's snapshot is
// replaced by a copy without it.
func (m *fakeMonitor) ConfigureServer(_ context.Context, id int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.configures = append(m.configures, id)
	if v, ok := m.views[id]; ok && v.Snap != nil && v.Snap.Backup != nil {
		snap := *v.Snap
		snap.Backup = nil
		v.Snap = &snap
		m.views[id] = v
	}
}

func (m *fakeMonitor) setView(v monitor.View) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.views == nil {
		m.views = map[int64]monitor.View{}
	}
	m.views[v.ServerID] = v
}

// controlEnv is a master (server 1, db-master) with a ready replica
// (server 2, db-replika) following toko and gudang, a fake orchestrator
// and a fake monitor; mods adjust its Deps after those.
func controlEnv(t *testing.T, mods ...func(*web.Deps)) (*env, *fakeOrch, *fakeMonitor) {
	t.Helper()
	mon := &fakeMonitor{}
	f := &fakeOrch{nextID: "0123456789abcdef0123456789abcdef"}
	e := newEnv(t, append([]func(*web.Deps){func(d *web.Deps) {
		f.st = d.Store
		d.Orchestrator = f
		d.Monitor = mon
	}}, mods...)...)
	master := e.pairedOnline(t, "db-master")
	rep := e.pairedOnline(t, "db-replika")
	topo := e.makeMaster(t, master, shopDatabases...)
	if _, err := e.st.AddReplica(topo.ID, rep.ID, []string{"toko", "gudang"}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetReplicaState(rep.ID, store.ReplicaReady, ""); err != nil {
		t.Fatal(err)
	}
	return e, f, mon
}

var noForm = url.Values{}

func TestStopStartButtonsCallOrchestrator(t *testing.T) {
	e, f, mon := controlEnv(t)
	c := e.cookie()
	mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster,
		Snap: &proto.HealthSnapshot{BinlogExpireSec: 7 * 86400}})
	mon.setView(monitor.View{ServerID: 2, Role: store.RoleReplica, Status: monitor.Status{Code: monitor.StatusSynced}})

	// Running: Stop (with the binlog warning), no Start, no Kunci kembali.
	rec := e.do("GET", "/replicas/2", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `action="/replicas/2/stop"`, "Stop replika",
		"Lag akan membesar selama replika berhenti. Master menyimpan binlog 7 hari; lebih dari itu replika harus disync ulang.",
		`action="/replicas/2/resync"`, `action="/replicas/2/detach"`,
		`action="/servers/2/check"`, `action="/servers/2/snooze"`)
	wantNoBody(t, rec, `action="/replicas/2/start"`, `action="/replicas/2/relock"`)

	rec = e.do("POST", "/replicas/2/stop", withToken(t, e, noForm, web.ActStopReplica, "replica", 2), c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/replicas/2?pesan=dihentikan")
	wantBody(t, e.do("GET", "/replicas/2?pesan=dihentikan", nil, c), "Replikasi dihentikan")

	// Paused through the panel: Start, no Stop.
	if err := e.st.SetReplicaPaused(2, true); err != nil {
		t.Fatal(err)
	}
	rec = e.do("GET", "/replicas/2", nil, c)
	wantBody(t, rec, `action="/replicas/2/start"`, "Start replika")
	wantNoBody(t, rec, `action="/replicas/2/stop"`)
	rec = e.do("POST", "/replicas/2/start", noForm, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/replicas/2?pesan=dijalankan")

	// Stopped outside the panel (not paused): Start too.
	if err := e.st.SetReplicaPaused(2, false); err != nil {
		t.Fatal(err)
	}
	mon.setView(monitor.View{ServerID: 2, Role: store.RoleReplica,
		Status: monitor.Status{Code: monitor.StatusStoppedOutside, LockLost: true}})
	rec = e.do("GET", "/replicas/2", nil, c)
	wantBody(t, rec, `action="/replicas/2/start"`, `action="/replicas/2/relock"`, "Kunci kembali",
		"Bila ada yang sempat menulis ke replika, isinya bisa berbeda dari master; pertimbangkan Resync ulang.")
	wantNoBody(t, rec, `action="/replicas/2/stop"`)
	rec = e.do("POST", "/replicas/2/relock", noForm, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/replicas/2?pesan=dikunci")

	// A refusal is shown on the replica page.
	f.err = errors.New("server ini masih punya pekerjaan yang belum selesai")
	rec = e.do("POST", "/replicas/2/stop", withToken(t, e, noForm, web.ActStopReplica, "replica", 2), c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, "server ini masih punya pekerjaan yang belum selesai", "Replika db-replika")
	wantCalls(t, f, "stop-replica 2", "start-replica 2", "relock 2", "stop-replica 2")

	// Unknown binlog retention: the sentence about it is left out.
	mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster, Snap: &proto.HealthSnapshot{}})
	mon.setView(monitor.View{ServerID: 2, Role: store.RoleReplica})
	rec = e.do("GET", "/replicas/2", nil, c)
	wantBody(t, rec, "Lag akan membesar selama replika berhenti.")
	wantNoBody(t, rec, "Master menyimpan binlog")

	// Not a replica: 404, nothing called.
	f.err = nil
	wantCode(t, e.do("POST", "/replicas/1/stop", noForm, c), http.StatusNotFound)
	wantCalls(t, f, "stop-replica 2", "start-replica 2", "relock 2", "stop-replica 2")
}

func TestResyncRequiresTypedName(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	for _, name := range []string{"", "db-master", "DB-REPLIKA", "db-replika "} {
		form := withToken(t, e, url.Values{"confirm_name": {name}, "wipe_list[]": {"toko"}}, web.ActResync, "replica", 2)
		rec := e.do("POST", "/replicas/2/resync", form, c)
		wantCode(t, rec, http.StatusBadRequest)
		wantBody(t, rec, "Nama server tidak cocok")
	}
	wantCalls(t, f)
}

func TestResyncPassesWipeListAndForceDump(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	// The replica's MySQL holds toko, gudang and an extra database.
	f.result = proto.ConnectResult{Databases: append(shopDatabases, proto.DatabaseInfo{Name: "sisa-lama", Bytes: 1 << 20})}
	if err := f.storeInventory(2); err != nil {
		t.Fatal(err)
	}

	// A GET never reads the inventory again, whatever its query; the
	// dialog opens only when asked.
	for _, q := range []string{"", "?segarkan=1", "?buka=resync", "?segarkan=1&buka=resync"} {
		wantCode(t, e.follow("/replicas/2"+q, c), http.StatusOK)
	}
	wantCalls(t, f)
	rec := e.do("GET", "/replicas/2", nil, c)
	wantBody(t, rec, `action="/replicas/2/resync/prepare"`, "Resync ulang", `data-open="false"`)
	wantNoBody(t, rec, `data-open="true"`)

	// Resync ulang reads the replica's databases first (a POST), then opens
	// the dialog on the fresh list.
	f.result.Databases = shopDatabases
	rec = e.do("POST", "/replicas/2/resync/prepare", noForm, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/replicas/2?buka=resync")
	rec = e.follow("/replicas/2?buka=resync", c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `id="modal-resync" class="modal" x-data="openDialog" data-open="true"`,
		`data-confirm-action="resync"`, `data-confirm-name="db-replika"`,
		`name="wipe_list[]" value="toko"`, `name="wipe_list[]" value="gudang"`,
		`name="force_dump"`, "1.8 GB", "luar jam sibuk", "MySQL di replika bisa dimulai ulang (restart)")
	wantNoBody(t, rec, `value="sisa-lama"`)

	// A refresh that fails says so and does not open the dialog.
	f.err = errors.New("agent db-replika tidak terhubung")
	rec = e.do("POST", "/replicas/2/resync/prepare", noForm, c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, "Daftar database replika tidak bisa disegarkan", "agent db-replika tidak terhubung")
	wantNoBody(t, rec, `data-open="true"`)
	f.err = nil

	form := url.Values{"confirm_name": {"db-replika"}, "force_dump": {"1"}, "wipe_list[]": {"toko", "gudang"}}
	rec = e.do("POST", "/replicas/2/resync", withToken(t, e, form, web.ActResync, "replica", 2), c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/jobs/"+f.nextID)

	form.Del("force_dump")
	form.Del("wipe_list[]")
	wantCode(t, e.do("POST", "/replicas/2/resync", withToken(t, e, form, web.ActResync, "replica", 2), c), http.StatusSeeOther)

	// Only databases of the stored inventory, each once: a stale or crafted
	// list is refused before the orchestrator.
	for _, list := range [][]string{{"sisa-lama"}, {"toko", "toko"}, {"toko", "tidak-ada"}, {""}} {
		form["wipe_list[]"] = list
		rec = e.do("POST", "/replicas/2/resync", withToken(t, e, form, web.ActResync, "replica", 2), c)
		wantCode(t, rec, http.StatusBadRequest)
		wantBody(t, rec, "Daftar database tidak sesuai dengan inventaris; segarkan daftar lalu coba lagi")
	}

	f.err = errors.New("replika sedang diubah; Resync ulang hanya bisa saat replika siap, perlu perhatian, atau gagal")
	form.Set("wipe_list[]", "toko")
	rec = e.do("POST", "/replicas/2/resync", withToken(t, e, form, web.ActResync, "replica", 2), c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, "Resync ulang hanya bisa saat replika siap")
	wantCalls(t, f, "refresh 2", "refresh 1", "refresh 2", "resync 2 toko,gudang force=true", "resync 2  force=false",
		"resync 2 toko force=false")
}

// resyncGroupEnv is controlEnv where the master has a and b and the replica
// a and laporan (and the extra databases), both read by Resync ulang.
func resyncGroupEnv(t *testing.T, replicaDBs ...string) (*env, *fakeOrch, *http.Cookie) {
	t.Helper()
	e, f, _ := controlEnv(t)
	var master, replica []proto.DatabaseInfo
	for _, n := range []string{"a", "b"} {
		master = append(master, proto.DatabaseInfo{Name: n, Bytes: 1 << 20})
	}
	for _, n := range replicaDBs {
		replica = append(replica, proto.DatabaseInfo{Name: n, Bytes: 1 << 20})
	}
	f.results = map[int64]proto.ConnectResult{1: {Databases: master}, 2: {Databases: replica}}
	c := e.cookie()
	wantCode(t, e.do("POST", "/replicas/2/resync/prepare", noForm, c), http.StatusSeeOther)
	return e, f, c
}

func TestPrepareResyncRefreshesMasterToo(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	f.result = proto.ConnectResult{Databases: shopDatabases}

	rec := e.do("POST", "/replicas/2/resync/prepare", noForm, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/replicas/2?buka=resync")
	wantCalls(t, f, "refresh 2", "refresh 1")

	// The master cannot be read: said on the page, no dialog.
	f.refreshErr = map[int64]error{1: errors.New("agent db-master tidak terhubung")}
	rec = e.do("POST", "/replicas/2/resync/prepare", noForm, c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, "Daftar database replika tidak bisa disegarkan", "agent db-master tidak terhubung")
	wantNoBody(t, rec, `data-open="true"`)

	// The replica cannot be read: the same, and the master is not asked.
	f.refreshErr = map[int64]error{2: errors.New("agent db-replika tidak terhubung")}
	rec = e.do("POST", "/replicas/2/resync/prepare", noForm, c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, "Daftar database replika tidak bisa disegarkan", "agent db-replika tidak terhubung")
	wantNoBody(t, rec, `data-open="true"`)
	wantCalls(t, f, "refresh 2", "refresh 1", "refresh 2", "refresh 1", "refresh 2")
}

func TestResyncModalGroups(t *testing.T) {
	// Names are data: markup, quotes, case and spaces stay text.
	e, _, c := resyncGroupEnv(t, "a", "laporan", `x"><script>alert(1)</script>`, "A", "my db")
	// The replica follows every database: a is copied again.
	if err := e.st.SetReplicaDatabases(2, nil); err != nil {
		t.Fatal(err)
	}
	rec := e.follow("/replicas/2?buka=resync", c)
	wantCode(t, rec, http.StatusOK)
	body := rec.Body.String()
	const onMaster, replicaOnly = "ada di master, disalin ulang", "hanya di replika, isinya hilang permanen"
	i, j := strings.Index(body, onMaster), strings.Index(body, replicaOnly)
	if i < 0 || j < i {
		t.Fatalf("groups %q then %q not found in order:\n%s", onMaster, replicaOnly, body)
	}
	first, second := body[i:j], body[j:strings.Index(body, "Ukuran data master")]
	if !strings.Contains(first, `name="wipe_list[]" value="a"`) || strings.Contains(first, "laporan") ||
		strings.Contains(first, "wipe_only[]") {
		t.Errorf("group %q = %s", onMaster, first)
	}
	shownResync := map[string]string{"laporan": "laporan", "A": "A", "my db": "&#34;my db&#34; (nama tidak lazim)",
		"x&#34;&gt;&lt;script&gt;alert(1)&lt;/script&gt;": `&#34;x\&#34;&gt;&lt;script&gt;alert(1)&lt;/script&gt;&#34; (nama tidak lazim)`}
	// Exact comparison: A is not the master's a.
	for _, name := range []string{"laporan", "A", "my db", "x&#34;&gt;&lt;script&gt;alert(1)&lt;/script&gt;"} {
		raw := name
		if !strings.Contains(second, `name="wipe_list[]" value="`+raw+`"`) ||
			!regexp.MustCompile(`<input type="checkbox" name="wipe_only\[\]" value="`+regexp.QuoteMeta(raw)+`"[^>]* required>`).MatchString(second) ||
			// A name outside the agent's rule is shown escaped and marked.
			!strings.Contains(second, "<span>"+shownResync[name]+"</span>") {
			t.Errorf("group %q lacks %q with its hidden wipe_list[] and required wipe_only[]:\n%s", replicaOnly, name, second)
		}
	}
	wantNoBody(t, rec, "<script>alert(1)", `x"><script>`)
	wantBody(t, rec, `data-confirm-action="resync"`, `data-confirm-name="db-replika"`)
}

func TestResyncRequiresEveryReplicaOnlyTicked(t *testing.T) {
	e, f, c := resyncGroupEnv(t, "a", "laporan", "A")
	post := func(form url.Values) *httptest.ResponseRecorder {
		form.Set("confirm_name", "db-replika")
		return e.do("POST", "/replicas/2/resync", withToken(t, e, form, web.ActResync, "replica", 2), c)
	}
	refused := func(name string, form url.Values) {
		t.Helper()
		rec := post(form)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Daftar database tidak sesuai dengan inventaris; segarkan daftar lalu coba lagi") {
			t.Errorf("%s: code %d, body %s", name, rec.Code, rec.Body.String())
		}
	}
	// A crafted POST: laporan is replica-only and not acknowledged.
	refused("no wipe_only", url.Values{"wipe_list[]": {"a", "laporan"}})
	refused("other name acknowledged", url.Values{"wipe_list[]": {"a", "laporan"}, "wipe_only[]": {"a"}})
	refused("one of two replica-only missing", url.Values{"wipe_list[]": {"laporan", "A"}, "wipe_only[]": {"laporan"}})
	refused("case differs: A is replica-only", url.Values{"wipe_list[]": {"A"}, "wipe_only[]": {"a"}})
	// An acknowledgement of something not in the list, or unknown, is no subset.
	refused("wipe_only outside wipe_list", url.Values{"wipe_list[]": {"a"}, "wipe_only[]": {"laporan"}})
	refused("wipe_only unknown", url.Values{"wipe_list[]": {"laporan"}, "wipe_only[]": {"laporan", "tidak-ada"}})
	wantCalls(t, f, "refresh 2", "refresh 1")

	// Every replica-only database ticked (a stale tick for a database the
	// master has is harmless).
	rec := post(url.Values{"wipe_list[]": {"a", "laporan", "A"}, "wipe_only[]": {"laporan", "A", "a"}})
	wantCode(t, rec, http.StatusSeeOther)
	rec = post(url.Values{"wipe_list[]": {"a"}})
	wantCode(t, rec, http.StatusSeeOther)
	if len(f.resyncs) != 2 || !reflect.DeepEqual(f.resyncs[0].WipeOnly, []string{"laporan", "A", "a"}) ||
		len(f.resyncs[1].WipeOnly) != 0 {
		t.Fatalf("StartResync params = %+v", f.resyncs)
	}
}

// TestReplicaDetailDetachTextP397a (spec 9, P397a): the Lepas replika dialog
// says that making the server a master, or opening it for
// writes, takes root at that server (opening it takes two commands), and sends the operator to
// the guide; the older sentence is gone.
func TestReplicaDetailDetachTextP397a(t *testing.T) {
	e, _, _ := controlEnv(t)
	rec := e.do("GET", "/replicas/2", nil, e.cookie())
	wantCode(t, rec, http.StatusOK)
	choice := between(rec.Body.String(), `<dialog id="modal-detach"`, "</dialog>")
	const p397a = "Membuka server ini untuk ditulis, atau menjadikannya master, hanya bisa dengan perintah root di server itu; caranya, dan kapan " +
		"aman, ada di Panduan: \"" + `<a class="link" href="/panduan#bekas-replika-mandiri">Memakai bekas replika sebagai server mandiri</a>` + "\"."
	if !strings.Contains(choice, p397a) {
		t.Errorf("the detach choice lacks P397a:\n%s", choice)
	}
	for _, old := range []string{"hanya-baca", "Kapan aman membukanya, dan caranya"} {
		if strings.Contains(choice, old) {
			t.Errorf("the detach choice still says %q:\n%s", old, choice)
		}
	}
}

// TestReplicaDetailShowsControlWarning: the warning an agent gave when a
// control without a job finished shows once on the replica's page, in a
// warning banner, as the agent's words.
func TestReplicaDetailShowsControlWarning(t *testing.T) {
	e, f, _ := controlEnv(t)
	const w = "Pesan dari agent replika1 (bukan dari panel): server ini dikunci baca-saja penuh sebelum startReplica"
	f.mu.Lock()
	f.ctlWarn = map[int64]string{2: w}
	f.mu.Unlock()
	rec := e.do("GET", "/replicas/2?pesan=dijalankan", nil, e.cookie())
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "banner-warning", w)
	rec = e.do("GET", "/replicas/2?pesan=dijalankan", nil, e.cookie())
	if strings.Contains(rec.Body.String(), w) {
		t.Error("the warning shows a second time")
	}
}

// Lepas replika has one way: P544, no choice. A form that still carries
// "mode" comes from an older panel's page, whose operator may have chosen to
// keep replication running: refused with P569.
func TestDetachDialogOneOption(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	rec := e.do("GET", "/replicas/2", nil, c)
	dialog := between(rec.Body.String(), `<dialog id="modal-detach"`, "</dialog>")
	wantBody(t, rec, `action="/replicas/2/detach"`, "Replikasi di db-replika dihentikan, dan akun replikasinya di master "+
		"db-master dihapus. MySQL di server ini tetap baca-saja dan datanya tidak dihapus. Untuk mengikuti master lagi, "+
		"server ini harus dibuat ulang dengan Buat replika.")
	for _, gone := range []string{`name="mode"`, "biarkan replikasi berjalan", "tidak disentuh"} {
		if strings.Contains(dialog, gone) {
			t.Errorf("detach dialog still has %q:\n%s", gone, dialog)
		}
	}
	wantNoBody(t, rec, "super_read_only=OFF", "SET PERSIST", "SET GLOBAL super_read_only")

	post := func(form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		return e.do("POST", "/replicas/2/detach", withToken(t, e, form, web.ActDetach, "replica", 2), c)
	}
	wantCode(t, post(url.Values{"confirm_name": {"db-master"}}), http.StatusBadRequest)
	for _, mode := range []string{"keep", "stop", ""} {
		rec = post(url.Values{"confirm_name": {"db-replika"}, "mode": {mode}})
		wantCode(t, rec, http.StatusBadRequest)
		wantBody(t, rec, "Halaman ini masih dari versi panel yang lama. Belum ada yang diubah. Muat ulang halaman, lalu tekan Lepas replika lagi.")
	}
	wantCalls(t, f)

	rec = post(url.Values{"confirm_name": {"db-replika"}})
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/servers/2?pesan=dilepas-henti")

	// The orchestrator's notice shows through the control warning; of a
	// replica that was sent nothing, no notice says its replication stopped.
	const notice = "MySQL di server db-replika tidak terjangkau, jadi pengaturan replikasi di dalamnya belum dihapus."
	f.mu.Lock()
	f.detached = orchestrator.DetachResult{Notice: notice, Unreachable: true}
	f.ctlWarn = map[int64]string{2: notice}
	f.mu.Unlock()
	rec = post(url.Values{"confirm_name": {"db-replika"}})
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/servers/2")
	page := e.do("GET", "/servers/2", nil, c)
	wantBody(t, page, "banner-warning", notice)
	wantNoBody(t, page, "replikasinya dihentikan")
	f.detached = orchestrator.DetachResult{}

	f.err = errors.New("server ini masih punya pekerjaan yang belum selesai")
	rec = post(url.Values{"confirm_name": {"db-replika"}})
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, "server ini masih punya pekerjaan yang belum selesai")
	// P86: the candidate of a sent, unfinished promote is shown its
	// refusal, which names the job.
	p86 := &orchestrator.PromoteUnfinishedError{JobID: "0123456789abcdef0123456789abcdef", Candidate: true, Detach: true}
	f.err = p86
	rec = post(url.Values{"confirm_name": {"db-replika"}})
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, linkedJob(p86.Error(), p86.JobID))
	wantCalls(t, f, "detach 2", "detach 2", "detach 2", "detach 2")
}

// msgDetachMasterDown is T26 (spec 5.11).
const msgDetachMasterDown = "Master %s sedang diduga tumbang. Bila replika ini harus menggantikannya, jangan lepas: " +
	"jalankan Promote darurat dari halaman master, yang juga mengkarantina master lama. Replika yang dilepas lalu " +
	"dibuka dengan tangan menjadi master kedua saat master lama hidup lagi."

// TestDetachDialogWarnsWhenMasterDown (spec 5.9, R-190): while the
// master is "Diduga tumbang" the Lepas replika dialog shows T26 with the
// master's name; not while it is healthy. The warning does not block: the
// dialog asks for nothing new and the same form still detaches.
func TestDetachDialogWarnsWhenMasterDown(t *testing.T) {
	e, f, mon := controlEnv(t)
	c := e.cookie()
	warn := fmt.Sprintf(msgDetachMasterDown, "db-master")

	mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster, Status: monitor.Status{Code: monitor.StatusSynced}})
	rec := e.do("GET", "/replicas/2", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantNoBody(t, rec, "sedang diduga tumbang")
	healthy := between(rec.Body.String(), `<dialog id="modal-detach"`, "</dialog>")

	mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster,
		Status: monitor.Status{Code: monitor.StatusDown, Severity: monitor.SevCrit, Detail: "Diduga tumbang (agent offline)"}})
	rec = e.do("GET", "/replicas/2", nil, c)
	wantCode(t, rec, http.StatusOK)
	dialog := between(rec.Body.String(), `<dialog id="modal-detach"`, "</dialog>")
	if !strings.Contains(dialog, warn) {
		t.Fatalf("detach dialog lacks T26:\n%s", dialog)
	}
	if n := strings.Count(rec.Body.String(), "sedang diduga tumbang"); n != 1 {
		t.Errorf("T26 shown %d times, want once (in the dialog)", n)
	}
	// Nothing new to fill in: the same inputs as while healthy.
	inputRe := regexp.MustCompile(`<(input|select|textarea)\b[^>]*>`)
	if a, b := inputRe.FindAllString(dialog, -1), inputRe.FindAllString(healthy, -1); !reflect.DeepEqual(a, b) {
		t.Errorf("detach dialog inputs while the master is down = %q, want those while healthy %q", a, b)
	}
	rec = e.do("POST", "/replicas/2/detach", withToken(t, e, url.Values{"confirm_name": {"db-replika"}},
		web.ActDetach, "replica", 2), c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/servers/2?pesan=dilepas-henti")
	wantCalls(t, f, "detach 2")
}

func TestUnlockMasterRequiresTypedName(t *testing.T) {
	e, f, mon := controlEnv(t)
	c := e.cookie()
	// Not locked: no button.
	wantNoBody(t, e.do("GET", "/masters/1", nil, c), `action="/masters/1/unlock"`)
	mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster, Status: monitor.Status{Code: monitor.StatusLocked}})
	rec := e.do("GET", "/masters/1", nil, c)
	wantBody(t, rec, `action="/masters/1/unlock"`, "Buka kunci master", `data-confirm-name="db-master"`,
		`action="/servers/1/check"`, `action="/servers/1/snooze"`)

	rec = e.do("POST", "/masters/1/unlock", withToken(t, e, url.Values{"confirm_name": {"db-replika"}}, web.ActUnlockMaster, "master", 1), c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, "Nama server tidak cocok")
	wantCalls(t, f)

	rec = e.do("POST", "/masters/1/unlock", withToken(t, e, url.Values{"confirm_name": {"db-master"}}, web.ActUnlockMaster, "master", 1), c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/masters/1?pesan=kunci-dibuka")
	wantCalls(t, f, "unlock-master 1")
}

func TestDeleteRefusalMessageShown(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	rec := e.do("GET", "/servers/1", nil, c)
	wantBody(t, rec, `action="/servers/1/delete"`, `data-confirm-action="delete_server"`, `data-confirm-name="db-master"`)

	rec = e.do("POST", "/servers/1/delete", withToken(t, e, url.Values{"confirm_name": {"db-replika"}}, web.ActDeleteServer, "server", 1), c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, "Nama server tidak cocok")
	wantCalls(t, f)

	// The orchestrator's refusals are shown on the server page.
	for _, refusal := range []error{orchestrator.ErrServerIsMaster, orchestrator.ErrServerIsReplica,
		orchestrator.ErrLocalServer, fmt.Errorf("server ini %w", orchestrator.ErrBusy),
		&orchestrator.PromoteUnfinishedError{JobID: "0123456789abcdef0123456789abcdef"},
		&orchestrator.PromoteUnfinishedError{JobID: "0123456789abcdef0123456789abcdef", Candidate: true}} {
		f.err = refusal
		rec = e.do("POST", "/servers/1/delete", withToken(t, e, url.Values{"confirm_name": {"db-master"}}, web.ActDeleteServer, "server", 1), c)
		wantCode(t, rec, http.StatusBadRequest)
		// P61, P87 (Task 23 M6): the promote job the refusal names is a
		// link (K13); the whole text around it.
		want := template.HTMLEscapeString(refusal.Error())
		if e, ok := errors.AsType[*orchestrator.PromoteUnfinishedError](refusal); ok {
			want = linkedJob(refusal.Error(), e.JobID)
		}
		wantBody(t, rec, want, "db-master")
	}
	// Any other failure is the panel's: a generic 500, its text only in
	// the log.
	f.err = fmt.Errorf("delete server: %w", errors.New("database is locked (SQLITE_BUSY)"))
	rec = e.do("POST", "/servers/1/delete", withToken(t, e, url.Values{"confirm_name": {"db-master"}}, web.ActDeleteServer, "server", 1), c)
	wantCode(t, rec, http.StatusInternalServerError)
	wantBody(t, rec, "Terjadi kesalahan pada panel")
	wantNoBody(t, rec, "SQLITE_BUSY")

	if _, err := e.st.GetServer(1); err != nil {
		t.Fatalf("server gone after a refused delete: %v", err)
	}
	wantCalls(t, f, "delete-server 1", "delete-server 1", "delete-server 1", "delete-server 1", "delete-server 1", "delete-server 1",
		"delete-server 1")
}

func TestSnoozeHours(t *testing.T) {
	e, _, mon := controlEnv(t)
	c := e.cookie()
	for _, p := range []string{"/servers/2", "/replicas/2", "/masters/1"} {
		rec := e.do("GET", p, nil, c)
		wantBody(t, rec, "Periksa sekarang", "Jangan ganggu", `name="hours"`)
	}

	before := time.Now()
	rec := e.do("POST", "/servers/2/snooze", url.Values{"hours": {"8"}}, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/replicas/2?pesan=senyap")
	rec = e.do("POST", "/servers/1/snooze", url.Values{"hours": {"0"}}, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/masters/1?pesan=senyap-batal")
	for _, h := range []string{"", "3", "-1", "abc", "1000"} {
		wantCode(t, e.do("POST", "/servers/2/snooze", url.Values{"hours": {h}}, c), http.StatusBadRequest)
	}
	mon.mu.Lock()
	snoozes := append([]snoozeCall(nil), mon.snoozes...)
	mon.mu.Unlock()
	if len(snoozes) != 2 {
		t.Fatalf("snoozes = %+v, want 2", snoozes)
	}
	if s := snoozes[0]; s.id != 2 || s.until == nil ||
		s.until.Before(before.Add(8*time.Hour)) || s.until.After(time.Now().Add(8*time.Hour)) {
		t.Errorf("snooze 8h = %+v", s)
	}
	if s := snoozes[1]; s.id != 1 || s.until != nil {
		t.Errorf("snooze cancel = %+v", s)
	}

	// The server page names an active snooze.
	until := time.Now().Add(2 * time.Hour)
	if err := e.st.SetSnooze(2, &until, time.Now()); err != nil {
		t.Fatal(err)
	}
	wantBody(t, e.do("GET", "/servers/2", nil, c), "Jangan ganggu sampai")

	// Periksa sekarang: the monitor's refusal is shown.
	rec = e.do("POST", "/servers/2/check", noForm, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/replicas/2?pesan=diperiksa")
	mon.err = monitor.ErrCheckTooSoon
	rec = e.do("POST", "/servers/2/check", noForm, c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, monitor.ErrCheckTooSoon.Error(), "Replika db-replika")
	rec = e.do("POST", "/servers/1/check", noForm, c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, monitor.ErrCheckTooSoon.Error(), "Master db-master")
	mon.mu.Lock()
	checks := append([]int64(nil), mon.checks...)
	mon.mu.Unlock()
	if !reflect.DeepEqual(checks, []int64{2, 2, 1}) {
		t.Errorf("checks = %v", checks)
	}
}

// newRoutes are the posts this task adds, with a form that passes their
// checks.
var newRoutes = []struct {
	path string
	form url.Values
}{
	{"/replicas/2/stop", noForm},
	{"/replicas/2/start", noForm},
	{"/replicas/2/relock", noForm},
	{"/replicas/2/repair-link", noForm},
	{"/replicas/2/resync/prepare", noForm},
	{"/replicas/2/resync", url.Values{"confirm_name": {"db-replika"}}},
	{"/replicas/2/detach", url.Values{"confirm_name": {"db-replika"}}},
	{"/masters/1/unlock", url.Values{"confirm_name": {"db-master"}}},
	{"/servers/2/check", noForm},
	{"/servers/2/snooze", url.Values{"hours": {"1"}}},
	{"/servers/2/delete", url.Values{"confirm_name": {"db-replika"}}},
}

func TestCSRFOnNewRoutes(t *testing.T) {
	e, f, mon := controlEnv(t)
	for _, p := range newRoutes {
		for _, origin := range []string{"", "http://evil.example", plainOrigin} {
			req := httptest.NewRequest("POST", tlsTarget+p.path, strings.NewReader(p.form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if origin != "" {
				req.Header.Set("Origin", origin)
			}
			req.AddCookie(e.cookie())
			rec := httptest.NewRecorder()
			e.h.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Errorf("POST %s origin=%q: status %d, want 403", p.path, origin, rec.Code)
			}
		}
		// Without a session: the login page, nothing done.
		rec := e.do("POST", p.path, p.form, nil)
		if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
			t.Errorf("POST %s without login: status %d, Location %q", p.path, rec.Code, rec.Header().Get("Location"))
		}
	}
	wantCalls(t, f)
	if len(mon.checks) != 0 || len(mon.snoozes) != 0 {
		t.Errorf("monitor called: checks %v, snoozes %v", mon.checks, mon.snoozes)
	}
	if got, _ := e.st.ListAudit(0, time.Time{}, 10); len(got) != 0 {
		t.Errorf("audit entries for refused posts: %+v", got)
	}
}

func TestControlPagesHaveNoInlineScript(t *testing.T) {
	e, _, mon := controlEnv(t)
	c := e.cookie()
	mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster, Status: monitor.Status{Code: monitor.StatusLocked},
		Snap: &proto.HealthSnapshot{BinlogExpireSec: 86400}})
	mon.setView(monitor.View{ServerID: 2, Role: store.RoleReplica, Status: monitor.Status{LockLost: true}})
	inline := regexp.MustCompile(`(?i)<script(?:\s[^>]*)?>[^<]|\son[a-z]+=|javascript:|\sstyle=`)
	for _, p := range []string{"/servers/1", "/servers/2", "/masters/1", "/replicas/2", "/replicas/2?buka=resync"} {
		rec := e.follow(p, c)
		wantCode(t, rec, http.StatusOK)
		if m := inline.FindString(rec.Body.String()); m != "" {
			t.Errorf("GET %s has inline script/handler/style %q", p, m)
		}
	}
}

// TestControlRefusalLogCensored: a refused replica control logs the
// agent's error to the panel's log (journald) only censored.
func TestControlRefusalLogCensored(t *testing.T) {
	logs := &syncBuffer{}
	e, f, _ := controlEnv(t, func(d *web.Deps) { d.Logger = slog.New(slog.NewTextHandler(logs, nil)) })
	c := e.cookie()
	f.err = fmt.Errorf("jalankan replikasi: %w",
		&proto.Error{Code: proto.CodeInternal, Message: "Error 1062: Duplicate entry 'Budi' for key 'nama'"})
	stop := withToken(t, e, noForm, web.ActStopReplica, "replica", 2)
	for path, form := range map[string]url.Values{"/replicas/2/stop": stop, "/replicas/2/start": noForm, "/replicas/2/relock": noForm} {
		wantCode(t, e.do("POST", path, form, c), http.StatusBadRequest)
	}
	out := logs.String()
	if !strings.Contains(out, "replica control refused") || strings.Contains(out, "Budi") {
		t.Errorf("panel log:\n%s", out)
	}
}

// snoozeKindLabels are the labels the snooze dialog lists: the kinds a
// snooze never silences (spec 5.7), in AllKinds order.
var snoozeKindLabels = []string{
	"Kunci replika terlepas", "Master diduga tumbang", "Disk kritis", "Promote selesai sebagian",
	"Batas waktu kunci promote", "Master lama dikarantina", "Master tidak dipin",
	"Master lama belum terjamin terkunci saat menyala", "Master lama sempat bisa ditulis",
	"Kunci start master lama tidak dipakai MySQL", "MySQL master lama gagal menyala karena kunci start",
	"Kunci promote master dipertahankan", "Master lama terbuka kembali", "Agent tidak masuk ke MySQL",
	"Hak akun MySQL master lama", "Agent tersambung ke MySQL lain", "Data master berubah atau mundur",
}

// TestSnoozeDialogListsKinds: the pages with a Jangan ganggu button carry
// the confirmation dialog with every kind that is never silenced; the
// button opens it (Alpine component, no inline script) and the form stays
// a plain POST with no per-command token. Cancelling a snooze opens no
// dialog.
func TestSnoozeDialogListsKinds(t *testing.T) {
	e, _, _ := controlEnv(t)
	c := e.cookie()
	if got := notify.UnsnoozableKinds(); len(got) != len(snoozeKindLabels) {
		t.Fatalf("UnsnoozableKinds has %d kinds, the test lists %d labels", len(got), len(snoozeKindLabels))
	}
	until := time.Now().Add(2 * time.Hour)
	if err := e.st.SetSnooze(2, &until, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, p := range []struct{ path, server string }{
		{"/servers/2", "db-replika"}, {"/replicas/2", "db-replika"}, {"/masters/1", "db-master"},
	} {
		rec := e.do("GET", p.path, nil, c)
		wantCode(t, rec, http.StatusOK)
		body := rec.Body.String()
		wantBody(t, rec,
			`x-data="confirmSnooze"`, `<dialog class="modal" x-ref="dialog">`,
			"Jangan ganggu "+p.server+"?",
			"Pemberitahuan Telegram untuk server ini ditunda selama waktu yang dipilih, kecuali peringatan berikut yang tetap dikirim sekali saat muncul dan saat pulih:",
			"Saat senyap berakhir, panel mengirim ringkasan.")
		form := between(body, `x-data="confirmSnooze"`, "</form>")
		for _, l := range snoozeKindLabels {
			if !strings.Contains(form, "<li>"+l+"</li>") {
				t.Errorf("%s: the dialog lacks %q", p.path, l)
			}
		}
		if !strings.Contains(form, `@click="open"`) || !strings.Contains(form, `<button type="submit" class="btn btn-primary">Jangan ganggu</button>`) {
			t.Errorf("%s: no button that opens the dialog, or no submit in it:\n%s", p.path, form)
		}
		if strings.Contains(form, "confirm_token") || strings.Contains(form, "confirm_name") || strings.Contains(form, "onclick") {
			t.Errorf("%s: the snooze form carries a token or an inline handler:\n%s", p.path, form)
		}
		if !strings.Contains(body, `action="/servers/`+strings.TrimPrefix(p.path[strings.LastIndex(p.path, "/"):], "/")+`/snooze"`) {
			t.Errorf("%s: the snooze form does not post to /servers/<id>/snooze", p.path)
		}
	}

	// The cancel button of a running snooze is a plain form: no dialog.
	body := e.do("GET", "/servers/2", nil, c).Body.String()
	cancel := between(body, `<input type="hidden" name="hours" value="0">`, "</form>")
	if !strings.Contains(cancel, "Batalkan") || strings.Contains(cancel, "dialog") || strings.Contains(cancel, "x-data") {
		t.Errorf("cancel form = %q", cancel)
	}
	if n := strings.Count(strings.Split(body, `value="0"`)[0], `x-data="confirmSnooze"`); n != 1 {
		t.Errorf("confirmSnooze components before the cancel form = %d, want 1", n)
	}
}

// TestDeleteNewMasterRefusedNamesOldMasterRow (P-M4): the orchestrator's
// refusal F8 is shown on the server page with 400, as ErrServerIsMaster.
func TestDeleteNewMasterRefusedNamesOldMasterRow(t *testing.T) {
	const f8 = "server ini masih menjadi master dan master lamanya masih tercatat di topologi ini; selesaikan bangun ulang " +
		"master lama itu atau hapus master lama itu dari panel dulu"
	e, f, _ := controlEnv(t)
	f.err = orchestrator.ErrMasterHasOldMaster
	rec := e.do("POST", "/servers/1/delete", withToken(t, e, url.Values{"confirm_name": {"db-master"}}, web.ActDeleteServer, "server", 1),
		e.cookie())
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, template.HTMLEscapeString(f8))
	if _, err := e.st.GetServer(1); err != nil {
		t.Fatalf("server gone after a refused delete: %v", err)
	}
}

// msgStopReplicaConfirm is T30 (spec 5.11).
const msgStopReplicaConfirm = "Hentikan replikasi di %s? Lag membesar sampai replikasi dijalankan lagi; data yang masuk ke master sesudah ini tidak ada di replika ini."

// TestStopReplicaNeedsConfirm (spec 5.1): Stop replika is a light action
// (ActStopReplica on the replica): without a token 403 and the
// orchestrator is not called; a window token stops it.
func TestStopReplicaNeedsConfirm(t *testing.T) {
	e, f, _ := windowEnv(t)
	c := e.cookie()
	for _, tok := range []string{"", "salah"} {
		form := url.Values{}
		if tok != "" {
			form.Set("confirm_token", tok)
		}
		rec := e.do("POST", "/replicas/2/stop", form, c)
		wantCode(t, rec, http.StatusForbidden)
		wantBody(t, rec, msgConfirmInvalid)
	}
	// A token for another replica action does not do either.
	wantCode(t, e.do("POST", "/replicas/2/stop", withToken(t, e, noForm, web.ActResync, "replica", 2), c), http.StatusForbidden)
	wantCalls(t, f)
	rec := e.do("POST", "/replicas/2/stop", url.Values{"confirm_token": {windowToken(t, e, web.ActStopReplica, "replica", 2, c)}}, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/replicas/2?pesan=dihentikan")
	wantCalls(t, f, "stop-replica 2")
}

// TestOutagePathStaysTokenless (spec 5.1 table, K23): what an operator
// needs during an outage asks for no password: Jangan ganggu, Batalkan,
// Sudah saya alihkan, Start replika and Kunci kembali, approving a job that
// drops no data, and the settings other than the Telegram ones.
func TestOutagePathStaysTokenless(t *testing.T) {
	e, f, mon := controlEnv(t)
	c := e.cookie()
	const running = "5555555555555555555555555555555a"
	storeJob(t, e.st, running, orchestrator.KindCreateReplica, 2, `{"master_server_id":1}`, store.JobRunning, "Periksa master")
	const reconnect = "5555555555555555555555555555555b"
	waitingJobFor(t, e.st, reconnect, orchestrator.KindCreateReplica, orchestrator.WaitReconnect)
	for _, p := range []struct {
		path string
		form url.Values
	}{
		{"/servers/2/snooze", url.Values{"hours": {"2"}}},
		{"/servers/2/snooze", url.Values{"hours": {"0"}}},
		{"/jobs/" + running + "/cancel", noForm},
		{"/replicas/2/start", noForm},
		{"/replicas/2/relock", noForm},
		{"/jobs/" + reconnect + "/approve", withShown(e, reconnect, noForm)},
	} {
		rec := e.do("POST", p.path, p.form, c)
		if rec.Code != http.StatusSeeOther {
			t.Errorf("POST %s %v without a token: status %d, want 303: %s", p.path, p.form, rec.Code, rec.Body)
		}
	}
	wantCalls(t, f, "cancel "+running, "start-replica 2", "relock 2", "approve "+reconnect)
	if n := len(mon.snoozes); n != 2 {
		t.Errorf("snoozes = %d, want 2", n)
	}

	p, pf, topo := promotedEnv(t)
	rec := p.do("POST", "/masters/2/cutover/done", noForm, p.cookie())
	wantCode(t, rec, http.StatusSeeOther)
	wantCalls(t, pf, "confirm-cutover "+itoa(topo.ID))

	s := settingsEnv(t)
	form := with(validSettings(), "chat_id", "", "base_url", "")
	form["kinds"] = monitor.AllKinds()
	wantCode(t, s.do("POST", "/settings", form, s.cookie()), http.StatusSeeOther)
	wantCode(t, s.do("POST", "/settings", with(form, "disk_warn", "70"), s.cookie()), http.StatusSeeOther)
}

// TestLightButtonsCarryDialogTexts: Stop replika carries T30 with the
// replica's name and Simpan pengaturan T31, both as light confirming
// buttons; Simpan pengaturan opens its dialog only when a Telegram field
// changed (data-confirm-when-changed), and always on a form shown again
// whose Telegram fields differ from the stored ones.
func TestLightButtonsCarryDialogTexts(t *testing.T) {
	e, _, mon := controlEnv(t)
	mon.setView(monitor.View{ServerID: 2, Role: store.RoleReplica, Status: monitor.Status{Code: monitor.StatusSynced}})
	rec := e.do("GET", "/replicas/2", nil, e.cookie())
	wantBody(t, rec, `<form method="post" action="/replicas/2/stop"><button type="submit" class="btn btn-warning" `+
		`data-confirm-action="stop_replica" data-confirm-kind="replica" data-confirm-id="2" data-confirm-light="1" `+
		`data-confirm-text="`+fmt.Sprintf(msgStopReplicaConfirm, "db-replika")+`">Ya, stop</button></form>`)

	s := settingsEnv(t)
	save := `<button type="submit" class="btn btn-primary" data-confirm-action="telegram_settings" data-confirm-kind="settings" ` +
		`data-confirm-id="0" data-confirm-light="1" data-confirm-text="` + msgTelegramConfirm + `"`
	rec = s.do("GET", "/settings", nil, s.cookie())
	wantBody(t, rec, save+` data-confirm-when-changed="token chat_id kinds base_url">Simpan pengaturan</button>`)
	// Shown again after a refused range with a new chat id: the stored
	// one differs, so the dialog always opens.
	rec = s.do("POST", "/settings", withToken(t, s.env, with(validSettings(), "check_every", "5"), web.ActTelegram, "settings", 0),
		s.cookie())
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, save+`>Simpan pengaturan</button>`)

	// app.js lets the form go without the dialog only when no named field
	// changed; a box ticked on is no change.
	js, err := os.ReadFile("../../../web/static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`btn.dataset.confirmWhenChanged !== undefined && btn.form && !berubah(btn)`,
		`return el.defaultChecked && !el.checked;`, `el.value.trim() !== (el.defaultValue || "").trim()`} {
		if !strings.Contains(string(js), want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
}

// lastAudit is the newest audit entry of action.
func lastAudit(t *testing.T, e *env, action string) store.AuditEntry {
	t.Helper()
	entries, err := e.st.ListAudit(0, time.Time{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, en := range entries {
		if en.Action == action {
			return en
		}
	}
	t.Fatalf("no %s audit entry: %+v", action, entries)
	return store.AuditEntry{}
}

// TestRepairStoredSettings (K30): "Perbaiki pengaturan tersimpan" posts
// to /masters/{id}/unlock with repair=1: without the unlock_master token
// it is refused; with the token and the typed name it is UnlockMaster,
// audited master_unlock with repair: true, and the page then shows T20b.
func TestRepairStoredSettings(t *testing.T) {
	e, f, mon := controlEnv(t)
	c := e.cookie()
	mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster, Status: monitor.Status{Code: monitor.StatusHealthy},
		Snap: &proto.HealthSnapshot{MySQLOK: true, RolePin: "master", RestartReadOnly: true}})

	rec := e.do("POST", "/masters/1/unlock", url.Values{"confirm_name": {"db-master"}, "repair": {"1"}}, c)
	wantCode(t, rec, http.StatusForbidden)
	wantCalls(t, f)
	// Another action's token does not do.
	rec = e.do("POST", "/masters/1/unlock", withToken(t, e, url.Values{"confirm_name": {"db-master"}, "repair": {"1"}},
		web.ActMySQLTLS, "server", 1), c)
	wantCode(t, rec, http.StatusForbidden)
	wantCalls(t, f)

	rec = e.do("POST", "/masters/1/unlock", withToken(t, e, url.Values{"confirm_name": {"db-replika"}, "repair": {"1"}},
		web.ActUnlockMaster, "master", 1), c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, "Nama server tidak cocok")
	wantCalls(t, f)
	if en := lastAudit(t, e, "master_unlock"); en.DetailJSON != `{"repair":true}` || en.Outcome == "ok" {
		t.Errorf("refused repair audited %+v, want detail {\"repair\":true} and a refusal", en)
	}

	rec = e.do("POST", "/masters/1/unlock", withToken(t, e, url.Values{"confirm_name": {"db-master"}, "repair": {"1"}},
		web.ActUnlockMaster, "master", 1), c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/masters/1?pesan=tersimpan-dibetulkan")
	wantCalls(t, f, "unlock-master 1")
	if en := lastAudit(t, e, "master_unlock"); en.DetailJSON != `{"repair":true}` || en.Outcome != "ok" {
		t.Errorf("repair audited %+v, want detail {\"repair\":true}, outcome ok", en)
	}
	mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster, Status: monitor.Status{Code: monitor.StatusHealthy},
		Snap: &proto.HealthSnapshot{MySQLOK: true, RolePin: "master"}})
	wantBody(t, e.do("GET", "/masters/1?pesan=tersimpan-dibetulkan", nil, c),
		template.HTMLEscapeString(fmt.Sprintf(msgStoredRepairedT20b, "db-master")))

	// "Buka kunci master" itself is unchanged: no repair in its audit, its
	// own notice.
	rec = e.do("POST", "/masters/1/unlock", withToken(t, e, url.Values{"confirm_name": {"db-master"}}, web.ActUnlockMaster, "master", 1), c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/masters/1?pesan=kunci-dibuka")
	if en := lastAudit(t, e, "master_unlock"); en.DetailJSON != "" && en.DetailJSON != "null" && en.DetailJSON != "{}" {
		t.Errorf("unlock audited with detail %s, want none", en.DetailJSON)
	}
}

// TestRepairRefusedUnderPromoteLock: the agent refuses the repair as it
// refuses "Buka kunci master" under a promote lock; its words are shown
// labelled and escaped, and T20b is not.
func TestRepairRefusedUnderPromoteLock(t *testing.T) {
	e, f, mon := controlEnv(t)
	c := e.cookie()
	mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster, Status: monitor.Status{Code: monitor.StatusHealthy},
		Snap: &proto.HealthSnapshot{MySQLOK: true, RolePin: "master", RestartReadOnly: true}})
	const refusal = "server ini dikunci untuk promosi (kandidat 10.0.0.2:3306, sampai 2026-12-02T10:00:00Z); " +
		"perintah mysql.setReadOnly{off} ditolak. <b>Untuk</b> membuka kunci jalankan di server ini: sudo dbpanel agent unlock-master"
	f.err = &hub.AgentError{Server: 1, Err: &proto.Error{Code: proto.CodeBadParams, Message: refusal}}
	rec := e.do("POST", "/masters/1/unlock", withToken(t, e, url.Values{"confirm_name": {"db-master"}, "repair": {"1"}},
		web.ActUnlockMaster, "master", 1), c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, template.HTMLEscapeString("Pesan dari agent db-master (bukan dari panel): "+refusal))
	wantNoBody(t, rec, "<b>Untuk</b>", template.HTMLEscapeString(fmt.Sprintf(msgStoredRepairedT20b, "db-master")))
	wantCalls(t, f, "unlock-master 1")
	if en := lastAudit(t, e, "master_unlock"); en.DetailJSON != `{"repair":true}` || en.Outcome == "ok" {
		t.Errorf("refused repair audited %+v, want detail {\"repair\":true} and a refusal", en)
	}
}

// linkedJob is a flash text as the page shows it with the job id it names
// as a link (K13): escaped, the id cut out at its last occurrence.
func linkedJob(text, jobID string) string {
	i := strings.LastIndex(text, jobID)
	return template.HTMLEscapeString(text[:i]) + `<a class="link mono" href="/jobs/` + jobID + `">` + jobID + `</a>` +
		template.HTMLEscapeString(text[i+len(jobID):])
}

// TestDetachOfflineReplicaWhileMasterDown (U14, design D6 step 1): while the
// master reads down, the page of a replica whose agent is offline offers
// Lepas replika, and the keep mode (replication left running) detaches it.
func TestDetachOfflineReplicaWhileMasterDown(t *testing.T) {
	e, f, mon := controlEnv(t)
	c := e.cookie()
	mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster,
		Status: monitor.Status{Code: monitor.StatusDown, Severity: monitor.SevCrit}})
	mon.setView(monitor.View{ServerID: 2, Role: store.RoleReplica,
		Status: monitor.Status{Code: monitor.StatusAgentOffline, Severity: monitor.SevCrit}})

	rec := e.do("GET", "/replicas/2", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `data-open-modal="modal-detach"`, `action="/replicas/2/detach"`)
	rec = e.do("POST", "/replicas/2/detach", withToken(t, e, url.Values{"confirm_name": {"db-replika"}},
		web.ActDetach, "replica", 2), c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/servers/2?pesan=dilepas-henti")
	wantCalls(t, f, "detach 2")
}

// TestStartReplicaOfferedForStoppedReceiver (M5): a receiver shown as No
// with no error reads Berhenti (di luar panel) with the stopped-receiver
// detail, and the page offers Start replika (not Stop replika) and does not
// say MySQL will reconnect by itself.
func TestStartReplicaOfferedForStoppedReceiver(t *testing.T) {
	e, _, mon := controlEnv(t)
	c := e.cookie()
	mon.setView(monitor.View{ServerID: 2, Role: store.RoleReplica,
		Status: monitor.Status{Code: monitor.StatusStoppedOutside, Severity: monitor.SevCrit,
			Detail: "Penerima replikasi (thread IO) berhenti tanpa lewat panel"}})
	rec := e.do("GET", "/replicas/2", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `action="/replicas/2/start"`, "Start replika", "Penerima replikasi (thread IO) berhenti tanpa lewat panel")
	wantNoBody(t, rec, `action="/replicas/2/stop"`, "menyambung sendiri")
}

// TestServerListShowsDeleteWarning (R240): the warning an agent gave while
// its server was deleted shows once on the list the delete returns to, in a
// warning banner, as the agent's words.
func TestServerListShowsDeleteWarning(t *testing.T) {
	e, f, _ := controlEnv(t)
	const w = "Pesan dari agent replika1 (bukan dari panel): server ini dikunci baca-saja penuh sebelum releaseRole"
	f.mu.Lock()
	f.ctlWarn = map[int64]string{7: w}
	f.mu.Unlock()
	rec := e.do("GET", "/servers?pesan=dihapus&server=7", nil, e.cookie())
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "banner-warning", w)
	rec = e.do("GET", "/servers?pesan=dihapus&server=7", nil, e.cookie())
	if strings.Contains(rec.Body.String(), w) {
		t.Error("the warning shows a second time")
	}
	// Another page with the same query shows nothing of it.
	f.mu.Lock()
	f.ctlWarn = map[int64]string{7: w}
	f.mu.Unlock()
	if rec := e.do("GET", "/servers?server=7", nil, e.cookie()); strings.Contains(rec.Body.String(), w) {
		t.Error("the warning shows without the delete notice")
	}
}

// The master page shows each account note in its own warning box above
// Replika, as text: a name from an agent cannot add markup.
func TestMasterPageAccountNotes(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	rec := e.do("GET", "/masters/1", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantNoBody(t, rec, "data-account-owed", "data-account-unknown")

	owed := []string{"utang pertama", "utang kedua"}
	unknown := `tidak dikenal 'x"<script>y'@'10.0.0.9'`
	f.mu.Lock()
	f.owedNotes, f.unknownNotes = owed, []string{unknown}
	f.mu.Unlock()
	rec = e.do("GET", "/masters/1", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantNoBody(t, rec, "<script>y")
	body := rec.Body.String()
	above, _, _ := strings.Cut(body, "<h2>Replika</h2>")
	if n := strings.Count(above, "data-account-owed"); n != 2 {
		t.Errorf("%d owed boxes above Replika", n)
	}
	for _, s := range []string{`class="banner banner-warning" data-account-owed`, `class="banner banner-warning" data-account-unknown`,
		"utang pertama", "utang kedua", esc(unknown)} {
		if !strings.Contains(above, s) {
			t.Errorf("above Replika lacks %q", s)
		}
	}
}
