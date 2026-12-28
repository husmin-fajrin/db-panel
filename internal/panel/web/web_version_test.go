package web_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

func (e *env) setVersion(t *testing.T, id int64, version, state string) {
	t.Helper()
	inv, err := e.st.GetInventory(id)
	if err != nil {
		inv = store.Inventory{ServerID: id}
	}
	inv.Connected, inv.Version, inv.VersionState, inv.UpdatedAt = true, version, state, time.Now()
	if err := e.st.SetInventory(inv); err != nil {
		t.Fatal(err)
	}
}

const untestedWords = "belum diuji"

// TestConnectUntestedShowsTick: a refused connect shows the warning with
// the version the agent answered and the statement to tick; the accepted
// post records the version in the audit record.
func TestConnectUntestedShowsTick(t *testing.T) {
	e, f, _ := newMySQLEnv(t)
	c := e.cookie()
	srv := e.pairedOnline(t, "db-1")
	f.err = &orchestrator.UntestedVersionError{Version: "8.4.3<b>"}
	rec := e.do("POST", "/servers/1/mysql/connect", url.Values{"user": {"adm"}, "password": {"pw"}}, c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, "MySQL di db-1 versi 8.4.3&lt;b&gt; belum diuji dengan panel", "MySQL 8.0 dan 9.7",
		`name="accept_untested" value="1"`, `name="accept_version" value="8.4.3&lt;b&gt;"`,
		"Panel belum menerima akun ini")
	wantNoBody(t, rec, "8.4.3<b>", "belum diperbarui ke versi panel")
	if len(f.connects) != 1 || !f.connects[0].ConsentRequired || f.connects[0].AcceptUntested {
		t.Fatalf("connects = %+v", f.connects)
	}

	f.err = nil
	no := false
	f.result = proto.ConnectResult{Status: proto.MySQLStatus{Version: "8.4.3", VersionTested: &no}}
	rec = e.do("POST", "/servers/1/mysql/connect", url.Values{"user": {"adm"}, "password": {"pw"},
		"accept_untested": {"1"}, "accept_version": {"8.4.3"}}, c)
	wantCode(t, rec, http.StatusSeeOther)
	if got := f.connects[1]; !got.AcceptUntested || got.AcceptedVersion != "8.4.3" {
		t.Errorf("connect params = %+v", got)
	}
	entries, err := e.st.ListAudit(0, time.Time{}, 20)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, a := range entries {
		if a.Action == "mysql_connect" && a.TargetID == srv.ID && a.Username != "" &&
			strings.Contains(a.DetailJSON, `"accepted_untested_version":"8.4.3"`) {
			found = true
		}
	}
	if !found {
		t.Errorf("no audit row with the accepted version: %+v", entries)
	}
}

// TestTestedVersionSeesNothingNew: no notice on the server page or the list
// of a tested server, and nothing recorded as accepted.
func TestTestedVersionSeesNothingNew(t *testing.T) {
	e, f, _ := newMySQLEnv(t)
	c := e.cookie()
	e.pairedOnline(t, "db-1")
	e.setVersion(t, 1, "8.0.46", store.VersionTested)
	for _, path := range []string{"/servers/1", "/servers"} {
		rec := e.do("GET", path, nil, c)
		wantCode(t, rec, http.StatusOK)
		wantNoBody(t, rec, untestedWords, "accept_untested")
	}
	yes := true
	f.result = proto.ConnectResult{Status: proto.MySQLStatus{Version: "8.0.46", VersionTested: &yes}}
	e2, f2, _ := newMySQLEnv(t)
	e2.pairedOnline(t, "db-1")
	f2.result = f.result
	rec := e2.do("POST", "/servers/1/mysql/connect", url.Values{"user": {"adm"}}, e2.cookie())
	wantCode(t, rec, http.StatusSeeOther)
	entries, err := e2.st.ListAudit(0, time.Time{}, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range entries {
		if strings.Contains(a.DetailJSON, "accepted_untested_version") {
			t.Errorf("audit of a tested connect: %s", a.DetailJSON)
		}
	}
}

// TestUntestedMark: the mark is on the server page and in the list, also
// for a tested-looking version the agent calls untested.
func TestUntestedMark(t *testing.T) {
	e, _, _ := newMySQLEnv(t)
	c := e.cookie()
	e.pairedOnline(t, "db-1")
	e.setVersion(t, 1, "8.0.36-28", store.VersionUntested)
	for _, path := range []string{"/servers/1", "/servers"} {
		rec := e.do("GET", path, nil, c)
		wantBody(t, rec, "versi belum diuji")
		wantNoBody(t, rec, "belum diperbarui")
	}
}

// TestUnconfirmedVersionWording: an agent that does not say never makes a
// tested release read "belum diuji", asks no tick, and names the exit.
func TestUnconfirmedVersionWording(t *testing.T) {
	e, f, _ := promoteEnv(t)
	f.setView(plannedView())
	c := e.cookie()
	e.setVersion(t, 2, "8.0.46", store.VersionUnknown)
	for _, path := range []string{"/servers/2", "/servers", "/masters/1/promote"} {
		rec := e.do("GET", path, nil, c)
		wantCode(t, rec, http.StatusOK)
		wantNoBody(t, rec, "belum diuji dengan panel", "versi belum diuji", "accept_untested")
		if path == "/servers" {
			wantBody(t, rec, "versi belum bisa dipastikan")
		} else {
			wantBody(t, rec, "belum diperbarui, jadi panel belum bisa memastikan", "8.0.46", "Pasang ulang agent")
		}
	}
}

// TestForkNotice: a fork is told what is refused, with no tick and no
// "you decide".
func TestForkNotice(t *testing.T) {
	e, f, _ := promoteEnv(t)
	f.setView(plannedView())
	c := e.cookie()
	e.setVersion(t, 2, "8.0.36-28", store.VersionForked)
	for _, path := range []string{"/servers/2", "/masters/1/promote"} {
		rec := e.do("GET", path, nil, c)
		wantCode(t, rec, http.StatusOK)
		wantBody(t, rec, "bukan MySQL dari Oracle", "Siapkan sebagai master", "Resync ulang", "akan ditolak")
		wantNoBody(t, rec, "Anda yang memutuskan", "accept_untested")
	}
}

// TestConnectFormWarnsBeforeTheFirstPost: an untested series the probe
// shows is warned of, with a required tick, before anything is typed; a
// tested one is not, whatever the agent's version, and neither is a server
// the agent already called tested.
func TestConnectFormWarnsBeforeTheFirstPost(t *testing.T) {
	const tick = `name="accept_untested" value="1" required`
	e, _, _ := newMySQLEnv(t)
	c := e.cookie()
	e.pairedOnline(t, "db-1")
	probe := func(version string) {
		t.Helper()
		if err := e.st.UpdateProbe(1, proto.ProbeResult{MySQL: proto.MySQLInfo{Installed: true, Version: version}},
			"v-lama", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	probe("8.4.3")
	rec := e.do("GET", "/servers/1", nil, c)
	wantBody(t, rec, "versi 8.4.3 belum diuji", tick, `name="accept_version" value="8.4.3"`)
	probe("8.0.46-0ubuntu0.24.04.4")
	rec = e.do("GET", "/servers/1", nil, c)
	wantNoBody(t, rec, "belum diuji", "accept_untested", "belum diperbarui")
	e.setVersion(t, 1, "8.0.46", store.VersionTested)
	probe("8.4.3") // upgraded on disk, the running server not yet read
	rec = e.do("GET", "/servers/1", nil, c)
	wantNoBody(t, rec, "belum diuji", "accept_untested")
}

// TestConfirmPagesWarnOfUntested: planned promote, emergency promote and
// create replica carry the warning only when a server involved is untested.
func TestConfirmPagesWarnOfUntested(t *testing.T) {
	const master = "MySQL di db-master versi 8.4.3 belum diuji"
	for mode, view := range map[string]orchestrator.PromoteView{"planned": plannedView(), "emergency": emergencyView()} {
		e, f, _ := promoteEnv(t)
		f.setView(view)
		c := e.cookie()
		e.setVersion(t, 1, "8.0.46", store.VersionTested)
		rec := e.do("GET", "/masters/1/promote", nil, c)
		wantCode(t, rec, http.StatusOK)
		wantNoBody(t, rec, untestedWords)
		e.setVersion(t, 2, "8.4.3", store.VersionUntested)
		rec = e.do("GET", "/masters/1/promote", nil, c)
		wantCode(t, rec, http.StatusOK)
		wantBody(t, rec, "belum diuji dengan panel", "8.4.3")
		if n := strings.Count(rec.Body.String(), "data-version-warning"); n != 1 {
			t.Errorf("%s: %d warnings, want 1", mode, n)
		}
		wantNoBody(t, rec, "accept_untested")
	}

	e, _, _ := newMySQLEnv(t)
	c := e.cookie()
	m := e.pairedOnline(t, "db-master")
	e.makeMaster(t, m, shopDatabases...)
	e.pairedOnline(t, "db-2")
	e.setVersion(t, m.ID, "8.0.46", store.VersionTested)
	rec := e.do("GET", "/masters/1/replicas/new", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantNoBody(t, rec, untestedWords)
	e.setVersion(t, m.ID, "8.4.3", store.VersionUntested)
	rec = e.do("GET", "/masters/1/replicas/new", nil, c)
	wantBody(t, rec, master)
	wantNoBody(t, rec, "accept_untested")
	// Only the target untested: its warning follows the choice.
	e.setVersion(t, m.ID, "8.0.46", store.VersionTested)
	e.setVersion(t, 2, "8.4.3", store.VersionUntested)
	rec = e.do("GET", "/masters/1/replicas/new", nil, c)
	wantBody(t, rec, "MySQL di db-2 versi 8.4.3 belum diuji", `data-gate-for="2"`)
}
