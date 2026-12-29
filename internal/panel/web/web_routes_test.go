package web_test

// SEC-123: every state-changing route the router registers is guarded. The
// routes come from the router itself, so one added later is tested without
// any list here being edited.

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/notify"
	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/secrets"
)

// publicPosts are the only routes a request without a session may reach.
var publicPosts = map[string]bool{
	// Logging in is how a session starts.
	"POST /login": true,
	// Logging out without a session ends nothing; the cookie is cleared.
	"POST /logout": true,
}

// auditExempt are the routes that write no audit entry, with why.
var auditExempt = map[string]string{
	"POST /settings/cert-notice-close": "hides the banner that says to install the changed certificate; " +
		"it records only when it was closed and changes nothing the panel does",
}

const routeJob = "7777777777777777777777777777777a"

// routeValues fill the path parameters of a pattern: controlEnv's master is
// server 1, its replica server 2, and routeEnv adds a quarantined old master
// as server 3, which the /servers/ routes act on. A parameter not named here
// fails the test.
var routeValues = map[string]func(pattern string) string{
	"{id}": func(p string) string {
		switch {
		case strings.Contains(p, "/masters/"):
			return "1"
		case strings.Contains(p, "/jobs/"):
			return routeJob
		case strings.Contains(p, "/servers/"):
			return "3"
		}
		return "2"
	},
	"{name}": func(string) string { return "20261101T000000Z-1.sql" },
}

// routeForm is one form for every route: enough for each to get as far as
// its audit entry, whether it then acts or refuses.
func routeForm() url.Values {
	return url.Values{
		"name": {"db-baru"}, "confirm_name": {"db-replika"}, "username": {"admin"}, "password": {"salah"},
		"action": {web.ActResync}, "target_kind": {"replica"}, "target_id": {"2"},
	}
}

// stateChanging are the registered patterns of the methods that change
// state. A pattern without a method takes them all, so it fails the test.
func stateChanging(t *testing.T) []string {
	t.Helper()
	e := newEnv(t)
	_, patterns := web.RouterPatterns(web.Deps{Store: e.st, Sessions: e.sessions, Events: e.broker})
	var out []string
	for _, p := range patterns {
		method, _, ok := strings.Cut(p, " ")
		if !ok {
			t.Errorf("route %q is registered without a method", p)
			continue
		}
		switch method {
		case "GET", "HEAD":
		default:
			out = append(out, p)
		}
	}
	if len(out) < 40 {
		t.Fatalf("only %d state-changing routes found: the walk is stale", len(out))
	}
	return out
}

// routeRequest is pattern's request with form; origin "" sends none.
func routeRequest(t *testing.T, pattern, origin string, form url.Values) *http.Request {
	t.Helper()
	method, path, _ := strings.Cut(pattern, " ")
	for param, value := range routeValues {
		path = strings.ReplaceAll(path, param, value(pattern))
	}
	if strings.ContainsAny(path, "{}") {
		t.Fatalf("%s: path parameter without a value in routeValues", pattern)
	}
	req := httptest.NewRequest(method, tlsTarget+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	return req
}

func routeEnv(t *testing.T) (*env, *fakeOrch) {
	t.Helper()
	box, err := secrets.LoadOrCreate(filepath.Join(t.TempDir(), "panel.key"))
	if err != nil {
		t.Fatal(err)
	}
	e, f, _ := controlEnv(t, func(d *web.Deps) {
		d.Settings = &fakeSettings{st: d.Store}
		d.Telegram = testTelegram{st: d.Store, box: box,
			n: notify.New(notify.Deps{Store: d.Store, Box: box, Sender: &fakeSender{}})}
	})
	old := e.pairedOnline(t, "db-lama")
	if err := e.st.SetServerRole(old.ID, store.RoleQuarantined); err != nil {
		t.Fatal(err)
	}
	// An http:// address for links, so that /settings/base-url-https has
	// something to change.
	if err := e.st.SetSetting(store.SettingPanelBaseURL, "http://panel.lan:8080"); err != nil {
		t.Fatal(err)
	}
	// A job with a list of databases, so that "read them again" reads.
	storeJob(t, e.st, routeJob, orchestrator.KindResyncReplica, 2,
		`{"master_server_id":1,"resync":true,"wipe_list":["toko"]}`, store.JobFailed, "Periksa master")
	return e, f
}

func serve(e *env, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

// untouched fails when a refused request acted or wrote an audit entry.
func untouched(t *testing.T, e *env, f *fakeOrch) {
	t.Helper()
	wantCalls(t, f)
	if got := auditEntries(t, e.st); len(got) != 0 {
		t.Errorf("audit entries for a refused request: %+v", got)
	}
}

func TestEveryStateChangingRouteNeedsLogin(t *testing.T) {
	for _, pattern := range stateChanging(t) {
		if publicPosts[pattern] {
			continue
		}
		t.Run(pattern, func(t *testing.T) {
			e, f := routeEnv(t)
			rec := serve(e, routeRequest(t, pattern, testOrigin, routeForm()))
			if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
				t.Errorf("without login: status %d, Location %q", rec.Code, rec.Header().Get("Location"))
			}
			untouched(t, e, f)
		})
	}
}

func TestEveryStateChangingRouteRefusesCrossOrigin(t *testing.T) {
	for _, pattern := range stateChanging(t) {
		t.Run(pattern, func(t *testing.T) {
			e, f := routeEnv(t)
			c := e.cookie()
			for _, origin := range []string{"", "https://evil.example", plainOrigin} {
				req := routeRequest(t, pattern, origin, routeForm())
				req.AddCookie(c)
				if rec := serve(e, req); rec.Code != http.StatusForbidden {
					t.Errorf("origin %q: status %d, want 403", origin, rec.Code)
				}
			}
			untouched(t, e, f)
		})
	}
}

// The audit rule of TestEveryPostWritesAudit: each request writes exactly
// one entry (the token's confirm_issued aside) with who, from where, what
// and how it ended, and no secret. A route that asks for a confirmation
// token is posted again with one, so its own entry is checked too.
func TestEveryStateChangingRouteWritesAudit(t *testing.T) {
	for _, pattern := range stateChanging(t) {
		if auditExempt[pattern] != "" {
			continue
		}
		t.Run(pattern, func(t *testing.T) {
			e, _ := routeEnv(t)
			c := e.cookie()
			post := func(form url.Values, want int) store.AuditEntry {
				t.Helper()
				req := routeRequest(t, pattern, testOrigin, form)
				req.AddCookie(c)
				rec := serve(e, req)
				// A proved password renews the session's token.
				for _, k := range rec.Result().Cookies() {
					if k.Name == c.Name && k.Value != "" {
						c.Value = k.Value
					}
				}
				got := withoutConfirms(auditEntries(t, e.st))
				if len(got) != want {
					t.Fatalf("status %d, %d audit entries, want %d: %+v", rec.Code, len(got), want, got)
				}
				a := got[want-1]
				if a.Action == "" || a.TargetKind == "" || a.Username != "admin" || a.IP == "" || a.Outcome == "" ||
					a.TS.Equal(time.Time{}) {
					t.Errorf("audit %+v", a)
				}
				// The word "token" names actions here (repair_token), so
				// the values are checked, not the words.
				if !json.Valid([]byte(a.DetailJSON)) {
					t.Errorf("detail %q is not JSON", a.DetailJSON)
				}
				for _, secret := range []string{form.Get("password"), form.Get("confirm_token"), mysqlSecret} {
					if secret != "" && strings.Contains(a.DetailJSON, secret) {
						t.Errorf("%s: detail %q holds a secret", a.Action, a.DetailJSON)
					}
				}
				return a
			}
			first := post(routeForm(), 1)
			if first.Action != "confirm_rejected" {
				return
			}
			var d struct {
				Action string `json:"action"`
				Kind   string `json:"target_kind"`
				ID     int64  `json:"target_id"`
			}
			// A refused entry keeps the action and the kind (auditKeptKeys)
			// and the numbers.
			if err := json.Unmarshal([]byte(first.DetailJSON), &d); err != nil || d.Action == "" {
				t.Fatalf("confirm_rejected detail %q: %v", first.DetailJSON, err)
			}
			form := withToken(t, e, routeForm(), d.Action, d.Kind, d.ID)
			if a := post(form, 2); a.Action == "confirm_rejected" || a.Action == "confirm_issued" {
				t.Errorf("with a token: audit %+v", a)
			}
		})
	}
}

// The walk above sees what handle registers, so nothing else may register on
// the router's mux, or be given it.
func TestRoutesAreRegisteredThroughHandleOnly(t *testing.T) {
	fset := token.NewFileSet()
	pkgs, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, path := range pkgs {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(src), "\n")
		ast.Inspect(f, func(n ast.Node) bool {
			use := false
			switch n := n.(type) {
			case *ast.SelectorExpr:
				use = n.Sel.Name == "Handle" || n.Sel.Name == "HandleFunc" || n.Sel.Name == "NewServeMux" ||
					n.Sel.Name == "DefaultServeMux"
			case *ast.Ident:
				use = n.Name == "mux"
			}
			if use {
				line := strings.TrimSpace(lines[fset.Position(n.Pos()).Line-1])
				if at := path + ": " + line; !slices.Contains(found, at) {
					found = append(found, at)
				}
			}
			return true
		})
	}
	want := []string{
		"router.go: mux := http.NewServeMux()",
		"router.go: mux.Handle(pattern, h)", // inside handle
		"router.go: return SecurityHeaders(mux), patterns",
	}
	if !slices.Equal(found, want) {
		t.Errorf("uses of the mux = %q, want %q: register every route with handle", found, want)
	}
}
