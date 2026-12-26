package web_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// A released server that was the unproven candidate of a sent promote may be
// a writable master: its page and delete dialog say so, never read-only.
func TestServerPageReleaseDebtCandidate(t *testing.T) {
	e, _, mon := controlEnv(t)
	c := e.cookie()
	if err := e.st.DetachUnprovenCandidateRow(2, "10.0.0.1:3306", 1, time.Now()); err != nil {
		t.Fatal(err)
	}
	page := e.do("GET", "/servers/2", nil, c)
	wantCode(t, page, http.StatusOK)
	wantBody(t, page, "mungkin sudah menjadi master yang bisa ditulisi", "SHOW GLOBAL VARIABLES LIKE &#39;%read_only&#39;;",
		"jangan buka kunci master lama db-master")
	wantNoBody(t, page, "Server ini tetap baca-saja.", "MySQL-nya tetap baca-saja", "%!", "Percobaan terakhir")
	dialog := between(page.Body.String(), `<dialog id="modal-hapus"`, "</dialog>")
	for _, want := range []string{"mungkin sudah menjadi master yang bisa ditulisi", "sebelum siapa pun membuka kunci master lama db-master",
		"sudo dbpanel agent set-role unassigned"} {
		if !strings.Contains(strings.ToLower(dialog), strings.ToLower(want)) {
			t.Errorf("delete dialog lacks %q:\n%s", want, dialog)
		}
	}

	// Back, and refused: the warning stays and the cause is shown.
	if err := e.st.SetReleaseDebtError(2, "catatan promote masih ada"); err != nil {
		t.Fatal(err)
	}
	mon.setView(monitor.View{ServerID: 2, Snap: &proto.HealthSnapshot{MySQLOK: true}})
	wantBody(t, e.do("GET", "/servers/2", nil, c), "mungkin sudah menjadi master", "Percobaan terakhir panel gagal: catatan promote masih ada.")
}

// A server that is back and refuses the payment shows the cause and the
// exit, not "not reachable, the panel finishes by itself".
func TestServerPageReleaseDebtRefused(t *testing.T) {
	const cause = "Pesan dari agent db-replika (bukan dari panel): jalankan sudo dbpanel agent set-role quarantined"
	e, _, mon := controlEnv(t)
	c := e.cookie()
	if err := e.st.DetachReplicaRow(2, "10.0.0.1:3306", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetReleaseDebtError(2, cause); err != nil {
		t.Fatal(err)
	}
	// MySQL still down: the old cause holds.
	mon.setView(monitor.View{ServerID: 2, Snap: &proto.HealthSnapshot{}})
	wantBody(t, e.do("GET", "/servers/2", nil, c), "karena MySQL-nya tidak terjangkau")

	mon.setView(monitor.View{ServerID: 2, Snap: &proto.HealthSnapshot{MySQLOK: true}})
	page := e.do("GET", "/servers/2", nil, c)
	wantBody(t, page, "Percobaan terakhir panel gagal: "+cause+".", "Panel mencobanya lagi secara berkala")
	wantNoBody(t, page, "tidak terjangkau", "Panel menyelesaikannya sendiri begitu", "%!")
	dialog := between(page.Body.String(), `<dialog id="modal-hapus"`, "</dialog>")
	for _, want := range []string{"Percobaan terakhir gagal: " + cause + ".", "sudo dbpanel agent set-role unassigned",
		"STOP REPLICA; RESET REPLICA ALL;"} {
		if !strings.Contains(dialog, want) {
			t.Errorf("delete dialog lacks %q:\n%s", want, dialog)
		}
	}
}

// The detach dialog of an unproven candidate does not promise read-only.
func TestDetachDialogCandidate(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	f.mu.Lock()
	f.unproven = map[int64]bool{2: true}
	f.mu.Unlock()
	rec := e.do("GET", "/replicas/2", nil, c)
	dialog := between(rec.Body.String(), `<dialog id="modal-detach"`, "</dialog>")
	for _, want := range []string{"mungkin sudah menjadi master yang bisa ditulisi", "SHOW GLOBAL VARIABLES LIKE",
		"membuka kunci master lama db-master"} {
		if !strings.Contains(dialog, want) {
			t.Errorf("detach dialog lacks %q:\n%s", want, dialog)
		}
	}
	if strings.Contains(dialog, "tetap baca-saja") {
		t.Errorf("detach dialog promises read-only:\n%s", dialog)
	}
}
