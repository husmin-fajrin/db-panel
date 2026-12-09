package web_test

import (
	"html/template"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/grants"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestServerPageGrantAdviceOnLockedServer: a server locked for everyone
// (read_only and super_read_only both ON in its last report) gets the
// locked-session recipe instead of the plain GRANT, which MySQL refuses
// there with error 1290; in the other three flag states, and without a
// report, the plain GRANT stays.
func TestServerPageGrantAdviceOnLockedServer(t *testing.T) {
	mon := &fakeMonitor{}
	e := newEnv(t, func(d *web.Deps) {
		d.Orchestrator = &fakeOrch{nextID: "0123456789abcdef0123456789abcdef", st: d.Store}
		d.Monitor = mon
	})
	c := e.cookie()
	srv := e.pairedOnline(t, "db-terkunci")
	const grant = "GRANT RELOAD ON *.* TO 'admin'@'localhost'"
	if err := e.st.SetInventory(store.Inventory{ServerID: srv.ID, Connected: true, Version: "8.4.2", Series: "8.4",
		Databases: shopDatabases, MissingGrants: []string{grant}, Account: "admin@localhost", UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	esc := template.HTMLEscapeString
	page := func(snap *proto.HealthSnapshot) string {
		t.Helper()
		mon.setView(monitor.View{ServerID: srv.ID, Role: store.RoleUnassigned, Snap: snap})
		rec := e.do("GET", "/servers/1", nil, c)
		wantCode(t, rec, http.StatusOK)
		return rec.Body.String()
	}

	body := page(&proto.HealthSnapshot{ReadOnly: true, SuperReadOnly: true})
	for _, want := range []string{
		"SET SESSION sql_log_bin = 0",
		"SELECT @@global.read_only, @@global.super_read_only;",
		"SET GLOBAL super_read_only = OFF;",
		esc(grant) + ";",
		"SET GLOBAL super_read_only = @dbpanel_sro;",
		"SET GLOBAL read_only = @dbpanel_ro;",
		esc(grants.LockedHalfway),
		"galat 1290",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("locked server: page lacks %q", want)
		}
	}
	if strings.Index(body, "SET GLOBAL super_read_only = OFF;") > strings.Index(body, esc(grant)+";") {
		t.Error("locked server: the GRANT comes before the lock is lifted")
	}

	for _, snap := range []*proto.HealthSnapshot{
		nil,
		{},
		{ReadOnly: true},
		{SuperReadOnly: true},
	} {
		body := page(snap)
		if !strings.Contains(body, esc(grant)+";") {
			t.Errorf("snap %+v: plain GRANT missing", snap)
		}
		for _, bad := range []string{"sql_log_bin", "dbpanel_sro", "galat 1290"} {
			if strings.Contains(body, bad) {
				t.Errorf("snap %+v: page shows %q outside the locked state", snap, bad)
			}
		}
	}
}
