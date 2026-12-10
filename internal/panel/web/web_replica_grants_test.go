package web_test

import (
	"html/template"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestServerPageGrantRecipeOnPinnedReplica (P11): the agent's grants check
// on a server pinned replica gives a recipe that starts with SET SESSION
// sql_log_bin = 0 (P289). The server page gives the same recipe for the same
// server, in one block; on a master it is the plain statements, and on a
// server locked for everyone the locked session (which already holds the
// statement, once).
func TestServerPageGrantRecipeOnPinnedReplica(t *testing.T) {
	e, _, mon := controlEnv(t)
	c := e.cookie()
	const grant = "GRANT RELOAD, REPLICATION CLIENT ON *.* TO 'admin'@'localhost'"
	setInv := func(id int64) {
		if err := e.st.SetInventory(store.Inventory{ServerID: id, Connected: true, Version: "8.4.2", Series: "8.4",
			Databases: shopDatabases, MissingGrants: []string{grant}, Account: "admin@localhost", UpdatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	page := func(id int64, role string, ro, sro bool) string {
		t.Helper()
		setInv(id)
		mon.setView(monitor.View{ServerID: id, Role: role, Status: monitor.Status{Code: monitor.StatusHealthy},
			Snap: &proto.HealthSnapshot{MySQLOK: true, RolePin: role, ReadOnly: ro, SuperReadOnly: sro}})
		rec := e.do("GET", "/servers/"+itoa(id), nil, c)
		wantCode(t, rec, http.StatusOK)
		return rec.Body.String()
	}
	const sql = "SET SESSION sql_log_bin = 0;"
	const recipe = "Jalankan pernyataan berikut di MySQL server ini (sebagai root), semuanya dalam satu sesi " +
		"(SET SESSION sql_log_bin = 0 menjaga GRANT itu di luar log biner, supaya tidak menjadi transaksi milik replika ini sendiri), lalu klik Segarkan:"

	body := page(2, "replica", false, false)
	if !strings.Contains(body, recipe) {
		t.Fatalf("a pinned replica's page lacks the recipe sentence:\n%s", between(body, "Akun admin MySQL ini", "Segarkan</button>"))
	}
	if i, j := strings.Index(body, sql), strings.Index(body, template.HTMLEscapeString(grant)); i < 0 || j < 0 || i > j {
		t.Fatalf("the recipe is not SET SESSION first, then the GRANT: %d, %d", i, j)
	}
	if n := strings.Count(body, sql); n != 1 {
		t.Fatalf("SET SESSION shown %d times, want 1", n)
	}

	body = page(1, "master", false, false)
	if strings.Contains(body, "sql_log_bin") || !strings.Contains(body, template.HTMLEscapeString(grant)) {
		t.Fatalf("a master's page changed:\n%s", between(body, "Akun admin MySQL ini", "Segarkan</button>"))
	}

	body = page(2, "replica", true, true)
	if n := strings.Count(body, sql); n != 1 || strings.Contains(body, recipe) {
		t.Fatalf("a locked replica shows SET SESSION %d times (want 1, in the locked session) or the replica sentence", n)
	}
}
