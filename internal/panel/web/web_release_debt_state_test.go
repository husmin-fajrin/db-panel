package web_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// A released server that was the unproven candidate of a sent promote may be
// a writable master: its page and delete dialog say so, never read-only.
func TestServerPageReleaseDebtCandidate(t *testing.T) {
	e, _, _ := controlEnv(t)
	c := e.cookie()
	if err := e.st.DetachUnprovenCandidateRow(2, "10.0.0.1:3306", 1, time.Now()); err != nil {
		t.Fatal(err)
	}
	page := e.do("GET", "/servers/2", nil, c)
	wantCode(t, page, http.StatusOK)
	wantBody(t, page, "mungkin sudah menjadi master yang bisa ditulisi", "SHOW GLOBAL VARIABLES LIKE &#39;%read_only&#39;;",
		"jangan buka kunci master lama db-master", "atau host-nya mati.", "panel menyelesaikan pelepasannya")
	wantNoBody(t, page, "Server ini tetap baca-saja.", "MySQL-nya tetap baca-saja", "%!", "Percobaan terakhir")
	dialog := between(page.Body.String(), `<dialog id="modal-hapus"`, "</dialog>")
	for _, want := range []string{"mungkin sudah menjadi master yang bisa ditulisi", "membuka kunci master lama db-master", "atau host-nya mati.",
		"sudo dbpanel agent set-role unassigned"} {
		if !strings.Contains(strings.ToLower(dialog), strings.ToLower(want)) {
			t.Errorf("delete dialog lacks %q:\n%s", want, dialog)
		}
	}

}

// The unproven candidate is back and refuses the payment over its promote
// record: no promise that the panel finishes, and the exits that exist.
func TestServerPageReleaseDebtCandidateRefused(t *testing.T) {
	pins, err := mysql.LoadPins(t.TempDir())
	if err == nil {
		err = pins.SetRole("replica")
	}
	if err == nil {
		err = pins.WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: "10.0.0.1:3306", At: time.Now(), Opened: true})
	}
	if err != nil {
		t.Fatal(err)
	}
	refusal := pins.Allow("mysql.resetReplica", nil)
	if refusal == nil || !strings.Contains(refusal.Error(), "catatan promote") {
		t.Fatalf("refusal = %v", refusal)
	}
	e, _, mon := controlEnv(t)
	c := e.cookie()
	if err := e.st.DetachUnprovenCandidateRow(2, "10.0.0.1:3306", 1, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetReleaseDebtError(2, refusal.Error()); err != nil {
		t.Fatal(err)
	}
	mon.setView(monitor.View{ServerID: 2, Snap: &proto.HealthSnapshot{MySQLOK: true}})
	page := e.do("GET", "/servers/2", nil, c)
	wantBody(t, page, "mungkin sudah menjadi master", "Percobaan terakhir panel gagal: server ini menyimpan catatan promote",
		"Pekerjaan promote itu tidak bisa diulangi lagi", "sudo dbpanel agent set-role quarantined", "Buat replika dari halaman master db-master",
		"sudo dbpanel agent approve", "karantina dulu master lama db-master", "STOP REPLICA; RESET REPLICA ALL;",
		"sudo dbpanel agent set-role master", "sudo dbpanel agent unlock-master", "atau host-nya mati.")
	wantNoBody(t, page, "panel menyelesaikan pelepasannya", "%!")
	// Keep as master: the relay log is applied before the channel goes.
	body := page.Body.String()
	at := strings.Index(body, "karantina dulu master lama db-master")
	if at < 0 {
		t.Fatal("no keep-as-master branch")
	}
	rest := body[at:]
	for _, want := range []string{"SHOW REPLICA STATUS", "Retrieved_Gtid_Set", "Executed_Gtid_Set", "START REPLICA SQL_THREAD;",
		"jangan jalankan RESET REPLICA ALL", "STOP REPLICA; RESET REPLICA ALL;"} {
		i := strings.Index(rest, want)
		if i < 0 {
			t.Fatalf("keep-as-master branch lacks %q, or has it out of order:\n%s", want, body[at:])
		}
		rest = rest[i+len(want):]
	}
}

// The candidate reported master after the release: the debt is gone, the
// notice stays.
func TestServerPageReleasedBecameMaster(t *testing.T) {
	const notice = "Server ini sudah menjadi master"
	e, _, mon := controlEnv(t)
	c := e.cookie()
	if err := e.st.DetachUnprovenCandidateRow(2, "10.0.0.1:3306", 1, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := e.st.CloseReleaseDebtKeepMaster(2); err != nil {
		t.Fatal(err)
	}
	mon.setView(monitor.View{ServerID: 2, Snap: &proto.HealthSnapshot{MySQLOK: true, RolePin: store.RoleMaster}})
	page := e.do("GET", "/servers/2", nil, c)
	wantBody(t, page, notice, "Jangan buka kunci master lama db-master")
	wantNoBody(t, page, "sudah dilepas sebagai replika, tetapi", "%!")
	if dialog := between(page.Body.String(), `<dialog id="modal-hapus"`, "</dialog>"); !strings.Contains(dialog, notice) {
		t.Errorf("delete dialog:\n%s", dialog)
	}
	// Root gave it another role since: the notice is over.
	mon.setView(monitor.View{ServerID: 2, Snap: &proto.HealthSnapshot{MySQLOK: true, RolePin: store.RoleQuarantined}})
	wantNoBody(t, e.do("GET", "/servers/2", nil, c), notice)
}

// The Panduan section on using a former replica names the exception.
func TestGuideExceptsUnprovenCandidate(t *testing.T) {
	e, _, _ := controlEnv(t)
	wantBody(t, e.do("GET", "/panduan", nil, e.cookie()), "server itu mungkin sudah menjadi master yang bisa ditulisi, jadi jangan anggap ia baca-saja")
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
		"membuka kunci master lama db-master", "atau host-nya mati."} {
		if !strings.Contains(dialog, want) {
			t.Errorf("detach dialog lacks %q:\n%s", want, dialog)
		}
	}
	if strings.Contains(dialog, "tetap baca-saja") {
		t.Errorf("detach dialog promises read-only:\n%s", dialog)
	}
}
