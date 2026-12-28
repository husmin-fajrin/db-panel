package web_test

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/auth"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
)

const msgConfirmInvalid = "Konfirmasi tidak berlaku; ulangi konfirmasi."

// confirmForm is the form the confirmation modal posts to /confirm.
func confirmForm(action, kind string, id int64, password string) url.Values {
	return url.Values{"action": {action}, "target_kind": {kind}, "target_id": {strconv.FormatInt(id, 10)},
		"password": {password}}
}

// postConfirm posts the confirmation form as the session of c.
func (e *env) postConfirm(action, kind string, id int64, password string, c *http.Cookie) (int, string) {
	rec := e.do("POST", "/confirm", confirmForm(action, kind, id, password), c)
	var body struct {
		Token string `json:"token"`
	}
	if rec.Code == http.StatusOK {
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
	}
	return rec.Code, body.Token
}

// confirmToken obtains a confirmation token for admin through POST
// /confirm, as the modal does before a destructive post.
func confirmToken(t *testing.T, e *env, action, kind string, id int64) string {
	t.Helper()
	code, tok := e.postConfirm(action, kind, id, testPassword, e.cookie())
	if code != http.StatusOK || tok == "" {
		t.Fatalf("POST /confirm %s %s %d: status %d, token %q", action, kind, id, code, tok)
	}
	return tok
}

// withToken is form plus a confirm_token for action on target.
func withToken(t *testing.T, e *env, form url.Values, action, kind string, id int64) url.Values {
	t.Helper()
	out := url.Values{}
	for k, v := range form {
		out[k] = append([]string(nil), v...)
	}
	out.Set("confirm_token", confirmToken(t, e, action, kind, id))
	if jobID, ok := strings.CutPrefix(action, "job_approve:"); ok {
		out = withShown(e, jobID, out)
	}
	return out
}

// withShown is form plus what the approve form of job id's page, as the job
// is now, carries; unchanged for an unknown job.
func withShown(e *env, id string, form url.Values) url.Values {
	out := url.Values{}
	for k, v := range form {
		out[k] = append([]string(nil), v...)
	}
	if j, steps, err := e.st.GetJob(id); err == nil {
		out.Set("approval", orchestrator.ApprovalFingerprint(j, steps))
	}
	return out
}

func TestConfirmIssuesTokenAndHandlerConsumesIt(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	rec := e.do("POST", "/confirm", confirmForm(web.ActResync, "replica", 2, testPassword), c)
	wantCode(t, rec, http.StatusOK)
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q", ct)
	}
	var body struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	// 32 random bytes, base64url without padding.
	if len(body.Token) != 43 || strings.ContainsAny(body.Token, "+/=") {
		t.Fatalf("token = %q", body.Token)
	}

	form := url.Values{"confirm_name": {"db-replika"}, "confirm_token": {body.Token}}
	rec = e.do("POST", "/replicas/2/resync", form, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/jobs/"+f.nextID)
	wantCalls(t, f, "resync 2  force=false")

	// confirm_issued names the action and target, never the password or
	// token.
	entries, err := e.st.ListAudit(0, time.Time{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	var issued *store.AuditEntry
	for i := range entries {
		if entries[i].Action == "confirm_issued" {
			issued = &entries[i]
		}
	}
	if issued == nil {
		t.Fatalf("no confirm_issued entry: %+v", entries)
	}
	if issued.Outcome != "ok" || issued.Username != "admin" || issued.TargetKind != "replica" || issued.TargetID != 2 {
		t.Errorf("confirm_issued = %+v", *issued)
	}
	if want := `{"action":"resync","target_id":2,"target_kind":"replica"}`; issued.DetailJSON != want {
		t.Errorf("detail = %s, want %s", issued.DetailJSON, want)
	}
	for _, en := range entries {
		if strings.Contains(en.DetailJSON+en.Outcome, testPassword) || strings.Contains(en.DetailJSON+en.Outcome, body.Token) {
			t.Errorf("audit entry leaks the password or token: %+v", en)
		}
	}
}

func TestConfirmWrongPasswordAudited(t *testing.T) {
	e, f, _ := controlEnv(t)
	rec := e.do("POST", "/confirm", confirmForm(web.ActDetach, "replica", 2, "salah"), e.cookie())
	wantCode(t, rec, http.StatusUnauthorized)
	wantNoBody(t, rec, `"token"`)
	entries, err := e.st.ListAudit(0, time.Time{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("audit = %+v, want one confirm_failed", entries)
	}
	en := entries[0]
	if en.Action != "confirm_failed" || en.Username != "admin" || en.TargetKind != "replica" || en.TargetID != 2 ||
		en.Outcome == "ok" || en.Outcome == "rate_limited" {
		t.Errorf("confirm_failed = %+v", en)
	}
	if want := `{"action":"detach","target_id":2,"target_kind":"replica"}`; en.DetailJSON != want {
		t.Errorf("detail = %s, want %s", en.DetailJSON, want)
	}
	wantCalls(t, f)
}

func TestConfirmRateLimited(t *testing.T) {
	// The router's own limiter: 5 per minute per user.
	e := newEnv(t, func(d *web.Deps) { d.ConfirmLimiter = nil })
	c := e.cookie()
	for i := 1; i <= 5; i++ {
		code, _ := e.postConfirm(web.ActDeleteServer, "server", 1, "salah", c)
		if code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: status %d, want 401", i, code)
		}
	}
	rec := e.do("POST", "/confirm", confirmForm(web.ActDeleteServer, "server", 1, testPassword), c)
	wantCode(t, rec, http.StatusTooManyRequests)
	wantNoBody(t, rec, `"token"`)
	entries, err := e.st.ListAudit(0, time.Time{}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Action != "confirm_failed" || entries[0].Outcome != "rate_limited" {
		t.Errorf("last audit = %+v, want confirm_failed rate_limited", entries)
	}
}

func TestConfirmUnknownAction400(t *testing.T) {
	e := newEnv(t)
	c := e.cookie()
	for _, form := range []url.Values{
		confirmForm("drop_everything", "server", 1, testPassword),
		confirmForm("", "server", 1, testPassword),
		confirmForm(web.ActResync, "", 1, testPassword),
		{"action": {web.ActResync}, "target_kind": {"replica"}, "target_id": {"x"}, "password": {testPassword}},
	} {
		rec := e.do("POST", "/confirm", form, c)
		wantCode(t, rec, http.StatusBadRequest)
		wantNoBody(t, rec, `"token"`)
	}
	// Without a session: the login page.
	rec := e.do("POST", "/confirm", confirmForm(web.ActResync, "replica", 2, testPassword), nil)
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
		t.Errorf("without login: status %d, Location %q", rec.Code, rec.Header().Get("Location"))
	}
}

// fakeClock is a settable Now.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func TestHandlerRefusesMissingOrForeignToken(t *testing.T) {
	clock := &fakeClock{t: time.Now()}
	e, f, _ := controlEnv(t, func(d *web.Deps) { d.Now = clock.Now })
	c := e.cookie()
	if err := e.st.CreateUser("operator", adminHash()); err != nil {
		t.Fatal(err)
	}
	other := &http.Cookie{Name: auth.SecureCookieName, Value: e.sessions.Create("operator")}
	_, otherTok := e.postConfirm(web.ActResync, "replica", 2, testPassword, other)
	if otherTok == "" {
		t.Fatal("no token for operator")
	}
	used := confirmToken(t, e, web.ActResync, "replica", 2)
	resync := func(tok string) url.Values {
		return url.Values{"confirm_name": {"db-replika"}, "confirm_token": {tok}}
	}
	wantCode(t, e.do("POST", "/replicas/2/resync", resync(used), c), http.StatusSeeOther)
	wantCalls(t, f, "resync 2  force=false")

	expired := confirmToken(t, e, web.ActResync, "replica", 2)
	clock.Add(2*time.Minute + time.Second)
	cases := map[string]url.Values{
		"no token":     {"confirm_name": {"db-replika"}},
		"garbage":      resync("bukan-token"),
		"other action": resync(confirmToken(t, e, web.ActDetach, "replica", 2)),
		"other target": resync(confirmToken(t, e, web.ActResync, "replica", 1)),
		"other kind":   resync(confirmToken(t, e, web.ActResync, "server", 2)),
		"other user":   resync(otherTok),
		"used twice":   resync(used),
		"expired":      resync(expired),
	}
	for name, form := range cases {
		rec := e.do("POST", "/replicas/2/resync", form, c)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", name, rec.Code)
		}
		wantBody(t, rec, msgConfirmInvalid, "db-replika")
	}
	wantCalls(t, f, "resync 2  force=false")

	// Each destructive post refuses without a token, on its own page.
	for _, p := range []struct{ path, page string }{
		{"/replicas/2/detach", "Replika db-replika"},
		{"/servers/2/delete", "db-replika"},
		{"/masters/1/unlock", "Master db-master"},
		{"/servers/1/prepare-master", "db-master"},
	} {
		form := url.Values{"confirm_name": {"db-replika"}}
		if strings.Contains(p.path, "/1/") {
			form.Set("confirm_name", "db-master")
		}
		rec := e.do("POST", p.path, form, c)
		if rec.Code != http.StatusForbidden {
			t.Errorf("POST %s: status %d, want 403", p.path, rec.Code)
		}
		wantBody(t, rec, msgConfirmInvalid, p.page)
	}
	wantCalls(t, f, "resync 2  force=false")

	// Every refusal is in the audit log (SEC-60), never the token.
	entries, err := e.st.ListAudit(0, time.Time{}, 200)
	if err != nil {
		t.Fatal(err)
	}
	rejected := 0
	for _, en := range entries {
		if en.Action != "confirm_rejected" {
			continue
		}
		rejected++
		if en.Outcome != "token_invalid" || en.Username != "admin" || !strings.Contains(en.DetailJSON, `"action":`) {
			t.Errorf("confirm_rejected = %+v", en)
		}
		if strings.Contains(en.DetailJSON, used) || strings.Contains(en.DetailJSON, otherTok) {
			t.Errorf("confirm_rejected holds a token: %+v", en)
		}
	}
	if want := len(cases) + 4; rejected != want {
		t.Errorf("confirm_rejected entries = %d, want %d", rejected, want)
	}
}

// TestConfirmLimiterCountsWrongPasswords: only wrong passwords count and a
// right one resets the count. Wrong confirmations still count against the
// login's per-username limit, but that limit no longer refuses a
// confirmation (R-181; TestConfirmWrongStillCountsForLogin).
func TestConfirmLimiterCountsWrongPasswords(t *testing.T) {
	e := newEnv(t, func(d *web.Deps) { d.ConfirmLimiter = nil })
	c := e.cookie()
	for i := 0; i < 8; i++ {
		if code, _ := e.postConfirm(web.ActDeleteServer, "server", 1, testPassword, c); code != http.StatusOK {
			t.Fatalf("right password %d: status %d", i, code)
		}
	}
	for round := 0; round < 2; round++ {
		for i := 0; i < 4; i++ {
			if code, _ := e.postConfirm(web.ActDeleteServer, "server", 1, "salah", c); code != http.StatusUnauthorized {
				t.Fatalf("wrong password: status %d", code)
			}
		}
		if code, _ := e.postConfirm(web.ActDeleteServer, "server", 1, testPassword, c); code != http.StatusOK {
			t.Fatalf("round %d: right password after 4 wrong: status %d, want 200 (count reset)", round, code)
		}
	}

	// Wrong confirmations hold off the login of that user, not the
	// session's own right password.
	e = newEnv(t, func(d *web.Deps) {
		d.UserLimiter = auth.NewRateLimiter(3, 15*time.Minute, time.Now)
	})
	c = e.cookie()
	for i := 0; i < 3; i++ {
		e.postConfirm(web.ActDeleteServer, "server", 1, "salah", c)
	}
	rec := e.do("POST", "/login", url.Values{"username": {"admin"}, "password": {testPassword}}, nil)
	wantCode(t, rec, http.StatusTooManyRequests)
	if code, _ := e.postConfirm(web.ActDeleteServer, "server", 1, testPassword, c); code != http.StatusOK {
		t.Fatalf("confirm with the username limit full: status %d, want 200", code)
	}
}

// TestConfirmLimiterConcurrent (N1): concurrent wrong confirmations from
// one session cannot all pass either per-session budget before any is
// counted. With the password checks held open, only the budget's worth
// reach CheckPassword; the rest are refused at once, and the user's login
// is then blocked too.
func TestConfirmLimiterConcurrent(t *testing.T) {
	for _, tc := range []struct {
		name    string
		confirm *auth.RateLimiter // nil: the router's 5 per minute
		long    *auth.RateLimiter // nil: the router's 20 per 15 minutes
		user    *auth.RateLimiter
		limit   int
	}{
		{"confirm budget", nil, nil, auth.NewRateLimiter(5, 15*time.Minute, time.Now), 5},
		{"15-minute budget", auth.NewRateLimiter(1000, time.Minute, time.Now),
			auth.NewRateLimiter(3, 15*time.Minute, time.Now), auth.NewRateLimiter(3, 15*time.Minute, time.Now), 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const n = 20
			var (
				checks  atomic.Int32
				refused atomic.Int32
				release = make(chan struct{})
			)
			e := newEnv(t, func(d *web.Deps) {
				d.ConfirmLimiter = tc.confirm
				d.ConfirmLongLimiter = tc.long
				d.UserLimiter = tc.user
				d.CheckPassword = func(_, pw string) bool {
					checks.Add(1)
					<-release
					return pw == testPassword
				}
			})
			c := e.cookie()
			codes := make([]int, n)
			var wg sync.WaitGroup
			for i := range n {
				wg.Go(func() {
					codes[i], _ = e.postConfirm(web.ActDeleteServer, "server", 1, "salah", c)
					if codes[i] == http.StatusTooManyRequests {
						refused.Add(1)
					}
				})
			}
			// Every request is either in the password check or refused.
			waitFor(t, func() bool { return int(checks.Load()+refused.Load()) == n })
			if got := int(checks.Load()); got != tc.limit {
				close(release)
				wg.Wait()
				t.Fatalf("password checks started = %d, want %d", got, tc.limit)
			}
			close(release)
			wg.Wait()
			var wrong int
			for _, code := range codes {
				switch code {
				case http.StatusUnauthorized:
					wrong++
				case http.StatusTooManyRequests:
				default:
					t.Errorf("unexpected status %d", code)
				}
			}
			if wrong != tc.limit {
				t.Errorf("401 answers = %d, want %d", wrong, tc.limit)
			}
			// The right password is refused now, here and at the login.
			if code, _ := e.postConfirm(web.ActDeleteServer, "server", 1, testPassword, c); code != http.StatusTooManyRequests {
				t.Errorf("confirm after the burst: status %d, want 429", code)
			}
			rec := e.do("POST", "/login", url.Values{"username": {"admin"}, "password": {testPassword}}, nil)
			wantCode(t, rec, http.StatusTooManyRequests)
			if got := int(checks.Load()); got != tc.limit {
				t.Errorf("password checks after the burst = %d, want %d", got, tc.limit)
			}
		})
	}
}

func TestUnlockMasterNeedsToken(t *testing.T) {
	e, f, mon := controlEnv(t)
	c := e.cookie()
	mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster, Status: monitor.Status{Code: monitor.StatusLocked}})
	rec := e.do("POST", "/masters/1/unlock", url.Values{"confirm_name": {"db-master"}}, c)
	wantCode(t, rec, http.StatusForbidden)
	wantBody(t, rec, msgConfirmInvalid, "Master db-master")
	wantCalls(t, f)

	form := withToken(t, e, url.Values{"confirm_name": {"db-master"}}, web.ActUnlockMaster, "master", 1)
	rec = e.do("POST", "/masters/1/unlock", form, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/masters/1?pesan=kunci-dibuka")
	wantCalls(t, f, "unlock-master 1")

	// The modal asks for it: the button carries the confirm attributes.
	rec = e.do("GET", "/masters/1", nil, c)
	wantBody(t, rec, `data-confirm-action="unlock_master"`, `data-confirm-kind="master"`, `data-confirm-id="1"`,
		`data-confirm-name="db-master"`, `x-data="confirmModal"`)
	// SEC-84: unlocking can leave two writable masters, so its confirm is
	// the destructive (pink) one; the button keeps its label.
	wantBody(t, rec, `data-confirm-action="unlock_master" data-confirm-danger="1"`, ">Ya, buka kunci</button>")
}

func TestPrepareMasterAgainNeedsTokenOnlyWithTopology(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	// Server 3 is no master yet: a light token (TestFirstPrepareMasterNeedsConfirm).
	fresh := e.pairedOnline(t, "db-baru")
	rec := e.do("POST", "/servers/"+strconv.FormatInt(fresh.ID, 10)+"/prepare-master",
		withToken(t, e, noForm, web.ActPrepareMaster, "server", fresh.ID), c)
	wantCode(t, rec, http.StatusSeeOther)
	wantCalls(t, f, "prepare 3")

	// Server 1 already has a topology: preparing it again needs one.
	rec = e.do("POST", "/servers/1/prepare-master", noForm, c)
	wantCode(t, rec, http.StatusForbidden)
	wantBody(t, rec, msgConfirmInvalid)
	wantCalls(t, f, "prepare 3")
	form := withToken(t, e, noForm, web.ActPrepareMasterAgain, "server", 1)
	rec = e.do("POST", "/servers/1/prepare-master", form, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantCalls(t, f, "prepare 3", "prepare 1")
}

func TestRemoveDatabasesNeedsToken(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	form := url.Values{"databases": {"gudang"}, "drop_data": {"1"}, "confirm_name": {"db-replika"}}
	rec := e.do("POST", "/replicas/2/databases/remove", form, c)
	wantCode(t, rec, http.StatusForbidden)
	wantBody(t, rec, msgConfirmInvalid, "Lepas database")
	wantCalls(t, f)
	rec = e.do("POST", "/replicas/2/databases/remove", withToken(t, e, form, web.ActRemoveDatabases, "replica", 2), c)
	wantCode(t, rec, http.StatusSeeOther)
	wantCalls(t, f, "remove-databases 2 gudang drop=true")
}

// TestCreateReplicaAndAddDatabasesNeedPassword (owner decision, S2-1):
// "Buat replika" and "Tambah database" start nothing without a token issued
// for the admin's panel password: not from a hand-made request without one,
// not after a wrong password, not with the token of another action or target,
// and not inside the password window. A right password starts them once.
func TestCreateReplicaAndAddDatabasesNeedPassword(t *testing.T) {
	createForm := url.Values{"target": {"3"}, "databases": {"toko"}, "force_dump": {"1"}, "confirm_wipe": {"1"}}
	addForm := url.Values{"databases": {"arsip"}}
	for _, tc := range []struct {
		name, path, page, action, kind string
		id                             int64
		form                           url.Values
		env                            func(t *testing.T) (*env, *fakeOrch)
		keeps, call                    string
	}{
		{"create", "/masters/1/replicas", "/masters/1/replicas/new", "create_replica", "master", 1, createForm,
			func(t *testing.T) (*env, *fakeOrch) {
				e, f, _ := controlEnv(t)
				e.pairedOnline(t, "db-calon")
				return e, f
			}, `name="force_dump" value="1" checked`, "create-replica 1->3"},
		{"add", "/replicas/2/databases/add", "/replicas/2/databases", "add_databases", "replica", 2, addForm,
			func(t *testing.T) (*env, *fakeOrch) {
				e, f, _ := newMySQLEnv(t)
				e.subsetReplica(t, []string{"gudang", "toko"}, archiveDatabases...)
				return e, f
			}, `action="/replicas/2/databases/add"`, "add-databases 2 arsip"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, f := tc.env(t)
			c := e.cookie()
			rec := e.do("GET", tc.page, nil, c)
			wantBody(t, rec, `data-confirm-action="`+tc.action+`"`, `data-confirm-kind="`+tc.kind+`"`, fmt.Sprintf(`data-confirm-id="%d"`, tc.id))

			refused := func(what string, form url.Values) {
				t.Helper()
				rec := e.do("POST", tc.path, form, c)
				if rec.Code != http.StatusForbidden {
					t.Fatalf("%s: %d, want 403", what, rec.Code)
				}
				wantBody(t, rec, msgConfirmInvalid, tc.keeps)
				if calls := f.callList(); len(calls) != 0 {
					t.Fatalf("%s: started %q", what, calls)
				}
			}
			refused("no token", tc.form)
			// The password window does not spare it.
			wantCode(t, e.do("POST", "/confirm", confirmForm(tc.action, tc.kind, tc.id, testPassword), c), http.StatusOK)
			wantCode(t, e.do("POST", "/confirm", confirmForm(tc.action, tc.kind, tc.id, ""), c), http.StatusUnauthorized)
			// A wrong password gives no token.
			rec = e.do("POST", "/confirm", confirmForm(tc.action, tc.kind, tc.id, "salah"), c)
			wantCode(t, rec, http.StatusUnauthorized)
			wantBody(t, rec, "Kata sandi salah.")
			forged := url.Values{"confirm_token": {"salah"}}
			for k, v := range tc.form {
				forged[k] = v
			}
			refused("forged token", forged)
			refused("token of another action", withToken(t, e, tc.form, web.ActResync, "replica", 2))
			refused("token of another target", withToken(t, e, tc.form, tc.action, tc.kind, tc.id+1))

			form := withToken(t, e, tc.form, tc.action, tc.kind, tc.id)
			wantCode(t, e.do("POST", tc.path, form, c), http.StatusSeeOther)
			calls := f.callList()
			if len(calls) != 1 || !strings.HasPrefix(calls[0], tc.call) {
				t.Fatalf("calls = %q, want one %q", calls, tc.call)
			}
			wantCode(t, e.do("POST", tc.path, form, c), http.StatusForbidden) // the same token
			if n := len(f.callList()); n != 1 {
				t.Fatalf("a used token started again: %d calls", n)
			}
		})
	}
}

func TestConfirmModalOnEveryPage(t *testing.T) {
	e, _, mon := controlEnv(t)
	c := e.cookie()
	mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster, Status: monitor.Status{Code: monitor.StatusLocked}})
	for _, p := range []struct {
		path  string
		attrs []string
	}{
		{"/replicas/2?buka=resync", []string{`data-confirm-action="resync"`, `data-confirm-action="detach"`,
			`data-confirm-kind="replica"`, `data-confirm-id="2"`, `data-confirm-name="db-replika"`}},
		{"/servers/2", []string{`data-confirm-action="delete_server"`, `data-confirm-kind="server"`,
			`data-confirm-name="db-replika"`}},
		{"/replicas/2/databases", []string{`data-confirm-action="remove_databases"`, `data-confirm-kind="replica"`}},
	} {
		rec := e.do("GET", p.path, nil, c)
		wantCode(t, rec, http.StatusOK)
		wantBody(t, rec, append(p.attrs, `x-data="confirmModal"`, `name="password"`)...)
	}
}

// P34 (not in the spec): the confirmation dialog's heading while it asks
// no password (a light action inside the password window).
const textConfirmHeadingWindow = "Konfirmasi tindakan"

// TestLightDialogHeadingP34: the dialog's heading comes from its state
// (x-text): P34 while a light action's dialog shows no password field,
// "Konfirmasi dengan kata sandi" whenever it asks for the password (a
// heavy action, or a light one the panel answered need_password).
func TestLightDialogHeadingP34(t *testing.T) {
	e, _, _ := controlEnv(t)
	rec := e.do("GET", "/servers/2", nil, e.cookie())
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `<h2 x-text="heading">Konfirmasi dengan kata sandi</h2>`)
	if web.TextConfirmHeadingWindow != textConfirmHeadingWindow {
		t.Errorf("P34 in the code = %q, want %q", web.TextConfirmHeadingWindow, textConfirmHeadingWindow)
	}
	js, err := os.ReadFile("../../../web/static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	want := `get heading() {
        return this.light && !this.askPassword ? "` + textConfirmHeadingWindow + `" : "Konfirmasi dengan kata sandi";
      },`
	if !strings.Contains(string(js), want) {
		t.Errorf("app.js lacks the dialog heading getter:\n%s", want)
	}
}

// TestJobTokenBoundToJob (Review Focus 5): a job_retry token works once,
// for its job and its server only, and only for a retry; a refusal changes
// nothing and consumes no other job's token.
func TestJobTokenBoundToJob(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	failedResyncJob(t, e, f, resyncJob, "gudang", "toko")
	failedResyncJob(t, e, f, resyncJob2, "gudang", "toko")
	retry := func(id, tok string) *httptest.ResponseRecorder {
		return e.do("POST", "/jobs/"+id+"/retry", url.Values{"confirm_token": {tok}}, c)
	}

	tokA := confirmToken(t, e, "job_retry:"+resyncJob, "job", 2)
	rec := retry(resyncJob2, tokA)
	wantCode(t, rec, http.StatusForbidden)
	wantBody(t, rec, msgConfirmInvalid, `data-job-id="`+resyncJob2+`"`)
	for name, tok := range map[string]string{
		"other server":  confirmToken(t, e, "job_retry:"+resyncJob, "job", 1),
		"approve token": confirmToken(t, e, "job_approve:"+resyncJob, "job", 2),
		"replica kind":  confirmToken(t, e, web.ActResync, "replica", 2),
	} {
		if rec := retry(resyncJob, tok); rec.Code != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", name, rec.Code)
		}
	}
	wantCalls(t, f)
	for _, id := range []string{resyncJob, resyncJob2} {
		if s := jobStatus(t, e.st, id); s != store.JobFailed {
			t.Fatalf("job %s after refusals = %s", id, s)
		}
	}

	// The token tried on job B is still good for job A, once.
	wantCode(t, retry(resyncJob, tokA), http.StatusSeeOther)
	wantCalls(t, f, "retry "+resyncJob)
	wantCode(t, retry(resyncJob, tokA), http.StatusForbidden)
	wantCalls(t, f, "retry "+resyncJob)

	// /confirm issues job tokens only for a well-formed job id and kind job.
	for _, form := range []url.Values{
		confirmForm("job_retry", "job", 2, testPassword),
		confirmForm("job_retry:", "job", 2, testPassword),
		confirmForm("job_retry:"+strings.ToUpper(resyncJob), "job", 2, testPassword),
		confirmForm("job_retry:"+resyncJob+"0", "job", 2, testPassword),
		confirmForm("job_retry:../"+resyncJob, "job", 2, testPassword),
		confirmForm("job_cancel:"+resyncJob, "job", 2, testPassword),
		confirmForm("job_retry:"+resyncJob, "job", 0, testPassword),
		confirmForm(web.ActResync+":"+resyncJob, "replica", 2, testPassword),
	} {
		rec := e.do("POST", "/confirm", form, c)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("POST /confirm %v: status %d, want 400", form, rec.Code)
		}
	}

	// The audit names the action and the server, never the token.
	entries, err := e.st.ListAudit(0, time.Time{}, 200)
	if err != nil {
		t.Fatal(err)
	}
	issued, rejected := 0, 0
	for _, en := range entries {
		if strings.Contains(en.DetailJSON+en.Outcome, tokA) {
			t.Errorf("audit entry holds the token: %+v", en)
		}
		switch en.Action {
		case "confirm_issued":
			if en.TargetKind == "job" {
				issued++
			}
		case "confirm_rejected":
			if en.TargetKind != "job" || !strings.Contains(en.DetailJSON, `"action":"job_retry:`) {
				t.Errorf("confirm_rejected = %+v", en)
			}
			rejected++
		}
	}
	if issued != 3 || rejected != 5 {
		t.Errorf("job confirmations issued %d, rejected %d; want 3 and 5", issued, rejected)
	}
}

// msgNeedPassword is P8: /confirm's answer without a password outside
// the window or for a heavy action.
const msgNeedPassword = "Kata sandi panel diperlukan."

// windowDeps gives the router a session store and Now on one fake clock,
// so the password window can be moved past. The caller sets e.sessions to
// the returned store.
func windowDeps() (*fakeClock, *auth.Sessions, func(*web.Deps)) {
	clock := &fakeClock{t: time.Now()}
	s := auth.NewSessions(time.Hour, clock.Now)
	return clock, s, func(d *web.Deps) {
		d.Sessions = s
		d.Now = clock.Now
	}
}

// windowEnv is controlEnv on windowDeps.
func windowEnv(t *testing.T) (*env, *fakeOrch, *fakeClock) {
	t.Helper()
	clock, s, mod := windowDeps()
	e, f, _ := controlEnv(t, mod)
	e.sessions = s
	return e, f, clock
}

// wantNeedPassword checks /confirm's 401 need_password answer (P8),
// without a token.
func wantNeedPassword(t *testing.T, rec *httptest.ResponseRecorder, what string) {
	t.Helper()
	var body struct {
		Error        string `json:"error"`
		NeedPassword bool   `json:"need_password"`
		Token        string `json:"token"`
	}
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("%s: status %d, want 401: %s", what, rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Error != msgNeedPassword || !body.NeedPassword ||
		body.Token != "" {
		t.Fatalf("%s: body %s (%v), want P8 with need_password", what, rec.Body, err)
	}
}

// confirmRows counts the stored confirmations: all, and the window tokens
// still unused.
func confirmRows(t *testing.T, e *env) (all, unusedWindow int) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+e.dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.QueryRow(`SELECT COUNT(*), COUNT(CASE WHEN via_window = 1 AND used_at IS NULL THEN 1 END)
		FROM confirmations`).Scan(&all, &unusedWindow); err != nil {
		t.Fatal(err)
	}
	return all, unusedWindow
}

// windowToken obtains a token without a password, through the window.
func windowToken(t *testing.T, e *env, action, kind string, id int64, c *http.Cookie) string {
	t.Helper()
	code, tok := e.postConfirm(action, kind, id, "", c)
	if code != http.StatusOK || tok == "" {
		t.Fatalf("window token for %s: status %d", action, code)
	}
	return tok
}

// lightTargets are the light actions with a target each may be bound to
// in controlEnv.
var lightTargets = []struct {
	action, kind string
	id           int64
}{
	{web.ActRepairToken, "server", 2},
	{web.ActMasterSource, "master", 1},
	{web.ActPrepareMaster, "server", 1},
	{web.ActConnectMySQL, "server", 2},
	{web.ActStopReplica, "replica", 2},
	{web.ActTelegram, "settings", 0},
	{web.ActAckOpen, "server", 2},
}

// TestWindowIssuesLightTokenWithoutPassword (spec 5.1): right after login
// a light action's token is issued without a password, and its
// confirm_issued says it came through the window.
func TestWindowIssuesLightTokenWithoutPassword(t *testing.T) {
	e, _, _ := windowEnv(t)
	rec := e.loginFrom("10.0.0.1", "admin", testPassword)
	wantCode(t, rec, http.StatusSeeOther)
	var c *http.Cookie
	for _, k := range rec.Result().Cookies() {
		if k.Name == auth.SecureCookieName {
			c = k
		}
	}
	if c == nil {
		t.Fatal("no session cookie after login")
	}
	windowToken(t, e, web.ActStopReplica, "replica", 2, c)
	var issued *store.AuditEntry
	for _, en := range auditEntries(t, e.st) {
		if en.Action == "confirm_issued" {
			issued = &en
		}
	}
	if issued == nil {
		t.Fatal("no confirm_issued entry")
	}
	if want := `{"action":"stop_replica","target_id":2,"target_kind":"replica","window":true}`; issued.DetailJSON != want ||
		issued.Outcome != "ok" {
		t.Errorf("confirm_issued = %+v, want detail %s", *issued, want)
	}
	if got := len(web.LightActions()); got != len(lightTargets) {
		t.Fatalf("light actions = %d, want %d", got, len(lightTargets))
	}
	for _, l := range lightTargets {
		windowToken(t, e, l.action, l.kind, l.id, c)
	}
	if all, unused := confirmRows(t, e); all != 8 || unused != 8 {
		t.Fatalf("confirmations = %d, unused window tokens %d; want 8 and 8", all, unused)
	}
}

// TestWindowClosedAsksPassword: ten minutes after the login the window is
// closed and /confirm asks for the password; the right one is a token and
// opens the window again.
func TestWindowClosedAsksPassword(t *testing.T) {
	e, _, clock := windowEnv(t)
	c := e.cookie()
	clock.Add(10 * time.Minute)
	wantNeedPassword(t, e.do("POST", "/confirm", confirmForm(web.ActStopReplica, "replica", 2, ""), c), "window closed")
	if code, tok := e.postConfirm(web.ActStopReplica, "replica", 2, testPassword, c); code != http.StatusOK || tok == "" {
		t.Fatalf("with the password: status %d", code)
	}
	windowToken(t, e, web.ActStopReplica, "replica", 2, c)
	if all, unused := confirmRows(t, e); all != 2 || unused != 1 {
		t.Fatalf("confirmations = %d, unused window tokens %d; want 2 and 1", all, unused)
	}
}

// TestWindowNotExtendedByUse: a token through the window at minute 9 does
// not move the window's end.
func TestWindowNotExtendedByUse(t *testing.T) {
	e, _, clock := windowEnv(t)
	c := e.cookie()
	clock.Add(9 * time.Minute)
	windowToken(t, e, web.ActStopReplica, "replica", 2, c)
	clock.Add(time.Minute)
	wantNeedPassword(t, e.do("POST", "/confirm", confirmForm(web.ActStopReplica, "replica", 2, ""), c), "minute 10")
}

// TestHeavyNeverIssuedWithoutPassword: inside the window a heavy action
// without a password is 401 need_password and stores nothing.
func TestHeavyNeverIssuedWithoutPassword(t *testing.T) {
	e, _, _ := windowEnv(t)
	c := e.cookie()
	for _, h := range []struct {
		action, kind string
		id           int64
	}{
		{web.ActPromote, "master", 1},
		{web.ActResync, "replica", 2},
		{web.ActUnlockMaster, "master", 1},
		{web.ActCertUpload, "settings", 0},
	} {
		wantNeedPassword(t, e.do("POST", "/confirm", confirmForm(h.action, h.kind, h.id, ""), c), h.action)
	}
	if all, _ := confirmRows(t, e); all != 0 {
		t.Fatalf("confirmations = %d, want none", all)
	}
}

// TestWindowTokenRefusedByHeavyAction (spec 5.13): a window token is
// refused when a heavy action uses it, which leaves the job or master as
// it was and the token unused; the same post with a password token passes.
func TestWindowTokenRefusedByHeavyAction(t *testing.T) {
	clock, s, mod := windowDeps()
	_ = clock
	e, f, _ := promoteEnv(t, mod)
	e.sessions = s
	c := e.cookie()

	// Ulangi of a resync that drops data.
	failedResyncJob(t, e, f, resyncJob, "gudang", "toko")
	retry := "/jobs/" + resyncJob + "/retry"
	tok := windowToken(t, e, "job_retry:"+resyncJob, "job", 2, c)
	rec := e.do("POST", retry, url.Values{"confirm_token": {tok}}, c)
	wantCode(t, rec, http.StatusForbidden)
	wantBody(t, rec, msgConfirmInvalid)
	wantCalls(t, f)
	if st := jobStatus(t, e.st, resyncJob); st != store.JobFailed {
		t.Fatalf("resync job after a window token = %s", st)
	}
	if _, unused := confirmRows(t, e); unused != 1 {
		t.Fatalf("unused window tokens = %d, want 1 (not burnt)", unused)
	}
	wantCode(t, e.do("POST", retry, withToken(t, e, url.Values{}, "job_retry:"+resyncJob, "job", 2), c), http.StatusSeeOther)
	wantCalls(t, f, "retry "+resyncJob)

	// Setujui of a rebuild that drops data.
	const approveJob = "3333333333333333333333333333333c"
	storeJob(t, e.st, approveJob, orchestrator.KindCreateReplica, 1,
		`{"master_server_id":2,"rebuild_old_master":true,"wait_reason":"wipe"}`, store.JobWaiting,
		"Periksa master", "Periksa server tujuan")
	f.mu.Lock()
	f.drops[approveJob] = true
	f.mu.Unlock()
	approve := "/jobs/" + approveJob + "/approve"
	tok = windowToken(t, e, "job_approve:"+approveJob, "job", 1, c)
	wantCode(t, e.do("POST", approve, withShown(e, approveJob, url.Values{"confirm_token": {tok}}), c), http.StatusForbidden)
	wantCalls(t, f, "retry "+resyncJob)
	if st := jobStatus(t, e.st, approveJob); st != store.JobWaiting {
		t.Fatalf("approve job after a window token = %s", st)
	}

	// Ulangi of a planned promote before mysql.promote was sent.
	failedPlannedPromote(t, e, f)
	planned := "/jobs/" + plannedRetryJob + "/retry"
	tok = windowToken(t, e, "job_retry:"+plannedRetryJob, "job", 1, c)
	wantCode(t, e.do("POST", planned, url.Values{"confirm_token": {tok}, "backup_ack": {"1"}}, c), http.StatusForbidden)
	wantCalls(t, f, "retry "+resyncJob)
	if st := jobStatus(t, e.st, plannedRetryJob); st != store.JobFailed {
		t.Fatalf("planned promote after a window token = %s", st)
	}

	// A window token planted for promote (the panel never issues one).
	f.setView(plannedView())
	const planted = "ditanam-lewat-jendela"
	sum := sha256.Sum256([]byte(planted))
	if err := e.st.AddConfirmation(store.Confirmation{TokenHash: hex.EncodeToString(sum[:]), Username: "admin",
		Action: web.ActPromote, TargetKind: "master", TargetID: 1, ExpiresAt: clock.Now().Add(time.Minute),
		ViaWindow: true}); err != nil {
		t.Fatal(err)
	}
	form := promoteForm("2", "planned", "accept_unreachable", "4")
	form.Set("confirm_token", planted)
	rec = e.do("POST", "/masters/1/promote", form, c)
	wantCode(t, rec, http.StatusForbidden)
	wantBody(t, rec, msgConfirmInvalid)
	if len(f.promoteList()) != 0 {
		t.Fatal("promote started with a window token")
	}
	if _, unused := confirmRows(t, e); unused != 4 {
		t.Fatalf("unused window tokens = %d, want 4 (none burnt)", unused)
	}
	wantCode(t, e.do("POST", "/masters/1/promote", withToken(t, e, promoteForm("2", "planned", "accept_unreachable", "4"),
		web.ActPromote, "master", 1), c), http.StatusSeeOther)
}

// TestWindowIsPerSession: the window belongs to the session that proved
// the password, not to the user.
func TestWindowIsPerSession(t *testing.T) {
	e, _, clock := windowEnv(t)
	b := e.newCookie()
	clock.Add(11 * time.Minute)
	a := e.newCookie()
	wantNeedPassword(t, e.do("POST", "/confirm", confirmForm(web.ActStopReplica, "replica", 2, ""), b), "session B")
	windowToken(t, e, web.ActStopReplica, "replica", 2, a)

	// A password typed in A opens nothing in B.
	clock.Add(11 * time.Minute)
	if code, _ := e.postConfirm(web.ActResync, "replica", 2, testPassword, a); code != http.StatusOK {
		t.Fatalf("A with the password: status %d", code)
	}
	windowToken(t, e, web.ActStopReplica, "replica", 2, a)
	wantNeedPassword(t, e.do("POST", "/confirm", confirmForm(web.ActStopReplica, "replica", 2, ""), b), "session B later")
}

// TestWindowGoneAfterLogout: logout ends the session and its window.
func TestWindowGoneAfterLogout(t *testing.T) {
	e, _, _ := windowEnv(t)
	c := e.cookie()
	windowToken(t, e, web.ActStopReplica, "replica", 2, c)
	wantCode(t, e.do("POST", "/logout", noForm, c), http.StatusSeeOther)
	if e.sessions.WindowOpen(c.Value, 10*time.Minute) {
		t.Fatal("window open after logout")
	}
	rec := e.do("POST", "/confirm", confirmForm(web.ActStopReplica, "replica", 2, ""), c)
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
		t.Fatalf("after logout: status %d, Location %q", rec.Code, rec.Header().Get("Location"))
	}
	if all, _ := confirmRows(t, e); all != 1 {
		t.Fatalf("confirmations = %d, want only the one before logout", all)
	}
}

// TestNeedPasswordDoesNotUseBudget: need_password answers use none of the
// session's attempts (the router's own 5 per minute).
func TestNeedPasswordDoesNotUseBudget(t *testing.T) {
	clock, s, mod := windowDeps()
	e := newEnv(t, mod, func(d *web.Deps) { d.ConfirmLimiter = nil })
	e.sessions = s
	c := e.cookie()
	clock.Add(10 * time.Minute)
	for i := range 6 {
		wantNeedPassword(t, e.do("POST", "/confirm", confirmForm(web.ActStopReplica, "replica", 2, ""), c),
			fmt.Sprintf("answer %d", i+1))
	}
	if code, tok := e.postConfirm(web.ActStopReplica, "replica", 2, testPassword, c); code != http.StatusOK || tok == "" {
		t.Fatalf("right password after six need_password answers: status %d", code)
	}
}
