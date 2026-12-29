package web_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const (
	notCopiedLegend = ">ada di master tetapi tidak dipilih, tidak disalin lagi: isinya di server ini hilang</legend>"
	notCopiedText   = "Pekerjaan ini hanya menyalin database yang dipilih. Database ini dibuang dari server ini dan tidak " +
		"disalin lagi oleh pekerjaan ini; salinannya di master tidak disentuh."
)

// wantNotCopied: b (on the master, not selected) is in its own group with its
// hidden wipe_list[], a (selected) is the only one called copied again.
func wantNotCopied(t *testing.T, body, copiedLegend string) {
	t.Helper()
	i := strings.Index(body, copiedLegend)
	j := strings.Index(body, notCopiedLegend)
	if i < 0 || j < i || !strings.Contains(body, notCopiedText) {
		t.Fatalf("groups %q then %q not found:\n%s", copiedLegend, notCopiedLegend, body)
	}
	if first := body[i:j]; !strings.Contains(first, `name="wipe_list[]" value="a"`) || strings.Contains(first, `value="b"`) {
		t.Errorf("copied group = %s", first)
	}
	group, _, _ := strings.Cut(body[j:], "</fieldset>")
	if !strings.Contains(group, `name="wipe_list[]" value="b"`) || strings.Contains(group, `value="a"`) {
		t.Errorf("not copied group = %s", group)
	}
}

// TestResyncDialogSelectedDatabases (E12b): the replica follows only a, so b,
// which the master has too, is dropped and not copied.
func TestResyncDialogSelectedDatabases(t *testing.T) {
	e, _, c := resyncGroupEnv(t, "a", "b", "laporan")
	if err := e.st.SetReplicaDatabases(2, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	rec := e.follow("/replicas/2?buka=resync", c)
	wantCode(t, rec, http.StatusOK)
	wantNotCopied(t, rec.Body.String(), ">ada di master, disalin ulang</legend>")
	wantBody(t, rec, "Database berikut DIBUANG dari db-replika:</p>",
		`data-confirm-text="Resync ulang db-replika: database yang dipilih disalin ulang dari master; yang tidak dipilih `+
			`dibuang dan tidak disalin lagi."`, `name="wipe_only[]" value="laporan"`)
	wantNoBody(t, rec, "lalu disalin ulang dari master", "data replika ini disalin ulang dari master")
}

// TestResyncDialogWholeCopy: a replica that follows every database keeps the
// confirm text, and no group says a database is not copied.
func TestResyncDialogWholeCopy(t *testing.T) {
	e, _, c := resyncGroupEnv(t, "a", "b", "laporan")
	if err := e.st.SetReplicaDatabases(2, nil); err != nil {
		t.Fatal(err)
	}
	rec := e.follow("/replicas/2?buka=resync", c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "Database berikut DIBUANG dari db-replika:</p>",
		`data-confirm-text="Resync ulang db-replika: data replika ini disalin ulang dari master."`)
	wantNoBody(t, rec, "tidak dipilih", "lalu disalin ulang dari master")
}

// TestRetryDialogSelectedDatabases (E12b): the same in the Ulangi dialog,
// before and after the copy.
func TestRetryDialogSelectedDatabases(t *testing.T) {
	for _, tc := range []struct {
		name   string
		step   int
		copied string
		want   []string
	}{
		{"copy not done", 3, ">ada di master, disalin ulang</legend>", []string{notCopiedLegend, notCopiedText}},
		{"copy done", 4, ">ada di master</legend>", []string{notCopiedLegend, notCopiedText}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, f, _ := controlEnv(t)
			const id = "3333333333333333333333333333333a"
			storeJob(t, e.st, id, orchestrator.KindResyncReplica, 2,
				`{"master_server_id":1,"resync":true,"databases":["a"],"wipe_list":["a","b"]}`, store.JobFailed,
				"Periksa master", "Periksa server tujuan", "Buat akun replikasi", "Siapkan replika", "Salin data",
				"Pasang sertifikat", "Sambungkan replikasi", "Verifikasi")
			if err := e.st.ReopenJob(id, time.Now()); err != nil {
				t.Fatal(err)
			}
			step := tc.step + 1 // Salin data is 4; 5 is past it
			if err := e.st.UpdateJob(id, store.JobFailed, step, "gagal", time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := e.st.SetInventory(store.Inventory{ServerID: 1, Connected: true, Version: "8.0.39",
				Databases: []proto.DatabaseInfo{{Name: "a"}, {Name: "b"}}}); err != nil {
				t.Fatal(err)
			}
			f.drops = map[string]bool{id: true}
			rec := e.follow("/jobs/"+id+"?buka=ulangi", e.cookie())
			wantCode(t, rec, http.StatusOK)
			wantNotCopied(t, rec.Body.String(), tc.copied)
			wantBody(t, rec, tc.want...)
			t.Log(dialogText(rec.Body.String(), "modal-ulangi"))
		})
	}
}

// TestRebuildStartSaysOnlySelectedIsCopied (E12b): the rebuild's form, its
// confirm text and the server page do not say all data is replaced by a copy.
func TestRebuildStartSaysOnlySelectedIsCopied(t *testing.T) {
	e, _, topo := promotedEnv(t)
	c := e.cookie()
	if err := e.st.SetCutoverPending(topo.ID, false); err != nil {
		t.Fatal(err)
	}
	rec := e.do("GET", "/masters/2/replicas/new?bangun-ulang=1", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "Semua data MySQL-nya dibuang, dan yang disalin dari master baru db-replika hanya database yang dipilih "+
		"untuk direplikasi (bila semua dicentang: semuanya), lalu ia mengikuti master baru sebagai replika.",
		"semua data MySQL di db-master dibuang; dari master baru hanya database yang dipilih yang disalin.")
	wantNoBody(t, rec, "diganti salinan dari master baru")
	rec = e.do("GET", "/servers/1", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "Isi MySQL server ini dibuang dan diganti salinan database yang Anda pilih dari master baru, lalu")
	wantNoBody(t, rec, "Isi MySQL server ini diganti salinan dari master baru")
}

// TestCreateReplicaStartSaysOnlySelectedIsCopied (E12b): the confirm text of
// Buat replika holds with every database ticked and with a selection.
func TestCreateReplicaStartSaysOnlySelectedIsCopied(t *testing.T) {
	e, f, _ := newMySQLEnv(t)
	c := e.cookie()
	master := e.pairedOnline(t, "db-master")
	e.pairedOnline(t, "db-calon")
	e.makeMaster(t, master, shopDatabases...)
	const confirm = `data-confirm-text="Buat replika dari master db-master: semua database lama di server tujuan dibuang; ` +
		`dari master ini hanya database yang dipilih yang disalin (bila semua dicentang: semuanya)."`
	check := func(rec *httptest.ResponseRecorder, ticked ...string) {
		t.Helper()
		wantBody(t, rec, confirm)
		wantBody(t, rec, ticked...)
		wantNoBody(t, rec, "diganti salinan dari master ini")
	}
	rec := e.do("GET", "/masters/1/replicas/new", nil, c)
	wantCode(t, rec, http.StatusOK)
	check(rec, `name="databases" value="toko" checked`, `name="databases" value="gudang" checked`)
	// The form shown again keeps the selection (no "Saya mengerti").
	rec = e.do("POST", "/masters/1/replicas", withToken(t, e, url.Values{"target": {"2"}, "databases": {"toko"},
		"shown_databases": {"2"}}, web.ActCreateReplica, "master", 1), c)
	wantCode(t, rec, http.StatusBadRequest)
	check(rec, `name="databases" value="toko" checked`)
	wantNoBody(t, rec, `name="databases" value="gudang" checked`)
	wantCalls(t, f)
}

// TestApproveWipeSelectedDatabases (E12b): the approval of the leftovers says
// which of them are not copied again.
func TestApproveWipeSelectedDatabases(t *testing.T) {
	for _, tc := range []struct {
		name, params string
		selected     bool
	}{
		{"selected", `{"wait_reason":"wipe","databases":["a"],"wait_list":["a","b"]}`, true},
		{"all", `{"wait_reason":"wipe","wait_list":["a","b"]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, f, _ := controlEnv(t)
			const id = "4444444444444444444444444444444a"
			storeJob(t, e.st, id, orchestrator.KindCreateReplica, 1, tc.params, store.JobWaiting, "Periksa server tujuan")
			f.drops = map[string]bool{id: true}
			rec := e.do("GET", "/jobs/"+id, nil, e.cookie())
			wantCode(t, rec, http.StatusOK)
			const notCopied = "Tidak dipilih, jadi dihapus dan tidak disalin lagi (isinya di server ini hilang; salinannya " +
				"di master tidak disentuh):"
			if !tc.selected {
				wantBody(t, rec, "Ya, hapus dan salin ulang", "lalu disalin ulang dari master.")
				wantNoBody(t, rec, "Tidak dipilih")
				return
			}
			wantBody(t, rec, "Ya, hapus dan salin yang dipilih?", `data-confirm-text="Ya, hapus dan salin yang dipilih: db-master."`,
				"Yang disalin ulang dari master hanya yang dipilih untuk pekerjaan ini.", notCopied)
			wantNoBody(t, rec, "Ya, hapus dan salin ulang", "lalu disalin ulang dari master")
			_, list, _ := strings.Cut(rec.Body.String(), notCopied)
			list, _, _ = strings.Cut(list, "</ul>")
			if !strings.Contains(list, ">b</li>") || strings.Contains(list, ">a</li>") {
				t.Errorf("not copied list = %s", list)
			}
		})
	}
}
