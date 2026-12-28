package web_test

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/auth"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
)

// sessionCookie is the session cookie rec sets, or nil.
func sessionCookie(rec interface{ Result() *http.Response }) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.SecureCookieName {
			return c
		}
	}
	return nil
}

// copyCookie is c as it is now: what a second tab's request in flight, or a
// thief, still holds after the browser's cookie changed.
func copyCookie(c *http.Cookie) *http.Cookie {
	return &http.Cookie{Name: c.Name, Value: c.Value}
}

// wantRetry checks the answer to a request that carries a token replaced a
// moment ago: the same request again, nothing done.
func wantRetry(t *testing.T, e *env, method, path string, form url.Values, c *http.Cookie) {
	t.Helper()
	rec := e.do(method, path, form, c)
	if rec.Code != http.StatusTemporaryRedirect || rec.Header().Get("Location") != path {
		t.Fatalf("%s %s with the replaced token: %d to %q, want 307 to itself", method, path, rec.Code,
			rec.Header().Get("Location"))
	}
	if k := sessionCookie(rec); k != nil {
		t.Fatalf("%s %s with the replaced token sets a cookie", method, path)
	}
}

// TestConfirmRenewsSessionToken: a proved password replaces the session's
// token; the old one authenticates nothing and the new cookie has the flags
// of the login cookie.
func TestConfirmRenewsSessionToken(t *testing.T) {
	e, _, clock := windowEnv(t)
	login := e.loginFrom("10.0.0.1", "admin", testPassword)
	wantCode(t, login, http.StatusSeeOther)
	c := sessionCookie(login)
	old := copyCookie(c)
	clock.Add(11 * time.Minute)

	rec := e.do("POST", "/confirm", confirmForm(web.ActResync, "replica", 2, testPassword), c)
	wantCode(t, rec, http.StatusOK)
	k := sessionCookie(rec)
	if k == nil || k.Value == "" || k.Value == old.Value {
		t.Fatalf("no new session cookie after the password: %v", k)
	}
	if k.Path != "/" || !k.Secure || !k.HttpOnly || k.SameSite != http.SameSiteLaxMode || k.MaxAge != 0 ||
		!k.Expires.IsZero() || k.Domain != "" {
		t.Fatalf("cookie flags: %+v", k)
	}
	c.Value = k.Value

	if _, ok := e.sessions.Peek(old.Value); ok {
		t.Fatal("old token still names a session")
	}
	if e.sessions.WindowOpen(old.Value, 10*time.Minute) || !e.sessions.WindowOpen(c.Value, 10*time.Minute) {
		t.Fatal("the window must move to the new token")
	}
	// The window came along, and state-changing posts with the new cookie
	// pass the origin check as before.
	windowToken(t, e, web.ActStopReplica, "replica", 2, c)

	clock.Add(time.Minute)
	rec = e.do("GET", "/servers", nil, old)
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
		t.Fatalf("old token a minute later: %d to %q", rec.Code, rec.Header().Get("Location"))
	}
}

// TestConfirmWrongPasswordKeepsToken: only a proved password renews.
func TestConfirmWrongPasswordKeepsToken(t *testing.T) {
	e, _, _ := windowEnv(t)
	c := e.cookie()
	before := c.Value
	rec := e.do("POST", "/confirm", confirmForm(web.ActResync, "replica", 2, "salah"), c)
	wantCode(t, rec, http.StatusUnauthorized)
	if sessionCookie(rec) != nil {
		t.Fatal("a wrong password set a cookie")
	}
	if _, ok := e.sessions.Peek(before); !ok {
		t.Fatal("a wrong password ended the session")
	}
}

// TestRequestsInFlightAtRenewal: a second tab's requests that left before
// the browser had the new cookie are not sent to the login page and are not
// executed: the browser is told to send them again.
func TestRequestsInFlightAtRenewal(t *testing.T) {
	e, _, clock := windowEnv(t)
	c := e.cookie()
	old := copyCookie(c)
	if code, _ := e.postConfirm(web.ActResync, "replica", 2, testPassword, c); code != http.StatusOK {
		t.Fatalf("confirm: %d", code)
	}
	wantRetry(t, e, "GET", "/servers", nil, old)
	wantRetry(t, e, "GET", "/alerts/count", nil, old)
	wantRetry(t, e, "GET", "/events", nil, old)
	before, _ := confirmRows(t, e)
	// Neither the window nor the password path answers the old token.
	wantRetry(t, e, "POST", "/confirm", confirmForm(web.ActStopReplica, "replica", 2, ""), old)
	wantRetry(t, e, "POST", "/confirm", confirmForm(web.ActResync, "replica", 2, testPassword), old)
	if after, _ := confirmRows(t, e); after != before {
		t.Fatalf("the replaced token issued %d confirmation(s)", after-before)
	}
	// A logout in flight must not clear the cookie the browser just got
	// while its session stays alive.
	wantRetry(t, e, "POST", "/logout", noForm, old)

	// Sent again, with the cookie the browser holds now.
	wantCode(t, e.do("GET", "/servers", nil, c), http.StatusOK)

	clock.Add(time.Minute)
	rec := e.do("GET", "/servers", nil, old)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("old token a minute later: %d", rec.Code)
	}
}

// TestLogoutEndsRenewedSession: logout ends the session under its new token.
func TestLogoutEndsRenewedSession(t *testing.T) {
	e, _, _ := windowEnv(t)
	c := e.cookie()
	if code, _ := e.postConfirm(web.ActResync, "replica", 2, testPassword, c); code != http.StatusOK {
		t.Fatalf("confirm: %d", code)
	}
	wantCode(t, e.do("POST", "/logout", noForm, c), http.StatusSeeOther)
	if _, ok := e.sessions.Peek(c.Value); ok {
		t.Fatal("session alive after logout")
	}
}

// TestLoginEndsPreviousSession: a login ends the session of the cookie the
// browser sent; a failed one does not.
func TestLoginEndsPreviousSession(t *testing.T) {
	e, _, _ := windowEnv(t)
	c := e.newCookie()
	other := e.newCookie()
	login := func(pw string) int {
		return e.do("POST", "/login", url.Values{"username": {"admin"}, "password": {pw}}, c).Code
	}
	before := c.Value
	login("salah")
	if _, ok := e.sessions.Peek(before); !ok {
		t.Fatal("a failed login ended the session")
	}
	if code := login(testPassword); code != http.StatusSeeOther {
		t.Fatalf("login: %d", code)
	}
	if _, ok := e.sessions.Peek(before); ok {
		t.Fatal("previous session alive after a new login")
	}
	if _, ok := e.sessions.Peek(other.Value); !ok {
		t.Fatal("another browser's session was ended")
	}
}

// TestConfirmTokenBoundToSession: a token works only in the session that
// got it, also after that session's token was renewed by another tab.
func TestConfirmTokenBoundToSession(t *testing.T) {
	e, _, _ := windowEnv(t)
	a, b := e.newCookie(), e.newCookie()
	code, tok := e.postConfirm(web.ActDetach, "replica", 2, testPassword, a)
	if code != http.StatusOK {
		t.Fatalf("confirm: %d", code)
	}
	form := url.Values{"confirm_token": {tok}, "confirm_name": {"db-replika"}}
	rec := e.do("POST", "/replicas/2/detach", form, b)
	wantCode(t, rec, http.StatusForbidden)
	if !strings.Contains(rec.Body.String(), msgConfirmInvalid) {
		t.Fatalf("other session: %s", rec.Body)
	}
	// A second confirmation in session a renews its token; the first
	// confirmation is still that session's.
	if code, _ := e.postConfirm(web.ActResync, "replica", 2, testPassword, a); code != http.StatusOK {
		t.Fatalf("second confirm: %d", code)
	}
	rec = e.do("POST", "/replicas/2/detach", form, a)
	if rec.Code == http.StatusForbidden {
		t.Fatalf("issuing session refused: %s", rec.Body)
	}
}

// TestConfirmTokenWithoutSessionRefused: a token stored before tokens were
// bound to a session is refused; the operator confirms again.
func TestConfirmTokenWithoutSessionRefused(t *testing.T) {
	e, _, _ := windowEnv(t)
	c := e.newCookie()
	code, tok := e.postConfirm(web.ActDetach, "replica", 2, testPassword, c)
	if code != http.StatusOK {
		t.Fatalf("confirm: %d", code)
	}
	db, err := sql.Open("sqlite", "file:"+e.dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE confirmations SET session_hash = ''`); err != nil {
		t.Fatal(err)
	}
	rec := e.do("POST", "/replicas/2/detach", url.Values{"confirm_token": {tok}, "confirm_name": {"db-replika"}}, c)
	wantCode(t, rec, http.StatusForbidden)
	if !strings.Contains(rec.Body.String(), msgConfirmInvalid) {
		t.Fatalf("body: %s", rec.Body)
	}
}

// TestConcurrentConfirmsOneRenews: two confirmations of one session checked
// at once: one gets a token and renews, the other is told to send again.
func TestConcurrentConfirmsOneRenews(t *testing.T) {
	arrived, release := make(chan struct{}, 2), make(chan struct{})
	e, _, _ := controlEnv(t, func(d *web.Deps) {
		d.CheckPassword = func(_, _ string) bool {
			arrived <- struct{}{}
			<-release
			return true
		}
	})
	c := e.cookie()
	codes := make(chan int, 2)
	for range 2 {
		k := copyCookie(c)
		go func() {
			codes <- e.do("POST", "/confirm", confirmForm(web.ActResync, "replica", 2, testPassword), k).Code
		}()
	}
	<-arrived
	<-arrived
	close(release)
	got := []int{<-codes, <-codes}
	slices.Sort(got)
	if !slices.Equal(got, []int{http.StatusOK, http.StatusTemporaryRedirect}) {
		t.Fatalf("statuses %v, want one 200 and one 307", got)
	}
	if all, _ := confirmRows(t, e); all != 1 {
		t.Fatalf("confirmations = %d, want 1", all)
	}
}

// TestConfirmFromAGoneClientDoesNotRenew: a browser that left while its
// password was checked would never get the new cookie, so the token stays.
func TestConfirmFromAGoneClientDoesNotRenew(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e, _, _ := controlEnv(t, func(d *web.Deps) {
		d.CheckPassword = func(_, _ string) bool { cancel(); return true }
	})
	c := e.cookie()
	before := c.Value
	req := httptest.NewRequestWithContext(ctx, "POST", "/confirm",
		strings.NewReader(confirmForm(web.ActResync, "replica", 2, testPassword).Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", testOrigin)
	req.AddCookie(c)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if k := sessionCookie(rec); k != nil {
		t.Fatalf("a cookie for a client that left: %v", k)
	}
	if _, ok := e.sessions.Peek(before); !ok || e.sessions.Replaced(before) {
		t.Fatal("the token was replaced for a client that left")
	}
	if all, _ := confirmRows(t, e); all != 0 {
		t.Fatalf("confirmations = %d, want none", all)
	}
}
