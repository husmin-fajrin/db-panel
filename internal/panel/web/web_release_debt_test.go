package web_test

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
)

// A server whose detach could not reach it says so on its page (P561) and in
// its delete dialog (P563).
func TestServerPageReleaseDebt(t *testing.T) {
	e, _, _ := controlEnv(t)
	c := e.cookie()
	wantNoBody(t, e.do("GET", "/servers/2", nil, c), "sudah dilepas sebagai replika", "STOP REPLICA; RESET REPLICA ALL;")
	if err := e.st.DetachReplicaRow(2, "10.0.0.1:3306", time.Now()); err != nil {
		t.Fatal(err)
	}
	rec := e.do("GET", "/servers/2", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "Server ini sudah dilepas sebagai replika, tetapi pengaturan replikasi di dalamnya belum dihapus karena "+
		"MySQL-nya tidak terjangkau. Panel menyelesaikannya sendiri begitu agent dan MySQL di server ini menyala. Server ini "+
		"tetap baca-saja.")
	dialog := between(rec.Body.String(), `<dialog id="modal-hapus"`, "</dialog>")
	for _, want := range []string{"Server ini tidak terjangkau, jadi peran replika dan pengaturan replikasi di dalamnya tidak bisa " +
		"dihapus oleh panel.", "sudo dbpanel agent set-role unassigned, lalu tambahkan servernya lagi.",
		"STOP REPLICA; RESET REPLICA ALL; lalu ikuti Panduan"} {
		if !strings.Contains(dialog, want) {
			t.Errorf("delete dialog lacks %q:\n%s", want, dialog)
		}
	}
}

// Deleting a master whose agent is away names the accounts left in its MySQL
// (P548); with the agent there, or nothing left, it says nothing.
func TestDeleteDialogNamesAccountsLeft(t *testing.T) {
	const p548 = "Akun replikasi buatan panel di server ini tidak bisa dihapus karena agentnya tidak tersambung."
	e, _, _ := controlEnv(t)
	c := e.cookie()
	// A master without replicas: its delete is offered.
	srv, err := e.st.CreateServer("db-kosong")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.MarkPaired(srv.ID, "serial-kosong", "10.0.0.9"); err != nil {
		t.Fatal(err)
	}
	topo := e.makeMaster(t, srv)
	page := "/servers/" + strconv.FormatInt(srv.ID, 10)
	wantNoBody(t, e.do("GET", page, nil, c), p548)
	for _, name := range []string{"dbpanel_r2_0a0a0a0a", "dbpanel_r2_0b0b0b0b"} {
		acc, err := e.st.AddReplicaAccount(store.ReplicaAccount{TopologyID: topo.ID, ServerID: 2, ServerName: "db-replika",
			Name: name, Host: "10.0.0.2", PasswordEnc: []byte("x"), CreatedAt: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		if err := e.st.MarkAccountDrop(acc.ID, time.Now()); err != nil {
			t.Fatal(err)
		}
		if name == "dbpanel_r2_0b0b0b0b" { // already gone there
			if err := e.st.SetAccountDropped(acc.ID, srv.ID, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
	}
	rec := e.do("GET", page, nil, c)
	dialog := between(rec.Body.String(), `<dialog id="modal-hapus"`, "</dialog>")
	if !strings.Contains(dialog, p548+" Bila MySQL di server ini masih akan dipakai, jalankan sebagai root MySQL: "+
		"DROP USER IF EXISTS &#39;dbpanel_r2_0a0a0a0a&#39;@&#39;10.0.0.2&#39;;") || strings.Contains(dialog, "0b0b0b0b") {
		t.Errorf("delete dialog:\n%s", dialog)
	}
	e.hub.Attach(srv.ID, fakeConn{})
	wantNoBody(t, e.do("GET", page, nil, c), p548)
}
