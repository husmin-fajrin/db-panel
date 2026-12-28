package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestRotate: the old token names nothing at once; the session, its ID and
// its absolute lifetime go on under the new token.
func TestRotate(t *testing.T) {
	c := newClock()
	s := NewSessions(time.Hour, c.now, WithMaxAge(2*time.Hour))
	old := s.Create("admin")
	before, _ := s.Look(old)
	c.advance(50 * time.Minute)
	fresh, ok := s.Rotate(old)
	if !ok || fresh == old || len(fresh) != len(old) {
		t.Fatalf("Rotate = %q, %v", fresh, ok)
	}
	if _, ok := s.Get(old); ok {
		t.Fatal("old token still valid")
	}
	if s.Alive(old) || s.WindowOpen(old, time.Hour) {
		t.Fatal("old token alive or with a window")
	}
	if _, ok := s.Rotate(old); ok {
		t.Fatal("old token rotated again")
	}
	after, ok := s.Look(fresh)
	if !ok || after != before || after.Username != "admin" || after.ID == "" || after.ID == fresh {
		t.Fatalf("session = %+v, want %+v", after, before)
	}
	c.advance(59 * time.Minute)
	if !s.Alive(fresh) {
		t.Fatal("session ended early")
	}
	c.advance(11 * time.Minute)
	if s.Alive(fresh) {
		t.Fatal("rotation extended the absolute lifetime")
	}
	other := s.Create("admin")
	if o, _ := s.Look(other); o.ID == before.ID {
		t.Fatal("two sessions share an ID")
	}
}

// TestRotateRefused: an expired or invalidated session is not renewed.
func TestRotateRefused(t *testing.T) {
	c := newClock()
	valid := true
	s := NewSessions(time.Hour, c.now, WithValidator(func(time.Time) bool { return valid }))
	tok := s.Create("admin")
	valid = false
	if _, ok := s.Rotate(tok); ok || s.Replaced(tok) {
		t.Fatal("invalidated session rotated")
	}
	valid = true
	tok = s.Create("admin")
	c.advance(time.Hour)
	if _, ok := s.Rotate(tok); ok {
		t.Fatal("expired session rotated")
	}
}

// TestReplaced: only a rotated token is recognised, for replacedFor; a
// logged-out or unknown one is not.
func TestReplaced(t *testing.T) {
	c := newClock()
	s := NewSessions(time.Hour, c.now)
	old := s.Create("admin")
	fresh, _ := s.Rotate(old)
	gone := s.Create("admin")
	s.Delete(gone)
	if !s.Replaced(old) || s.Replaced(fresh) || s.Replaced(gone) || s.Replaced("unknown") {
		t.Fatal("Replaced is wrong right after Rotate")
	}
	c.advance(replacedFor)
	if s.Replaced(old) {
		t.Fatal("still recognised after replacedFor")
	}
	s.Create("admin") // sweeps
	if len(s.replaced) != 0 {
		t.Fatalf("replaced tokens kept: %d", len(s.replaced))
	}
}

// TestRequireLoginReplaced: a replaced token never reaches the handler; it
// is sent again while recognised, then sent to the login page.
func TestRequireLoginReplaced(t *testing.T) {
	c := newClock()
	s := NewSessions(time.Hour, c.now)
	old := s.Create("admin")
	s.Rotate(old)
	for _, mw := range []func(*Sessions, string) func(http.Handler) http.Handler{RequireLogin, RequireLoginQuiet} {
		h := mw(s, "/login")(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			t.Fatal("handler reached with a replaced token")
		}))
		for _, method := range []string{"GET", "POST"} {
			req := httptest.NewRequest(method, "/servers/1/x?a=b", nil)
			req.AddCookie(&http.Cookie{Name: SecureCookieName, Value: old})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusTemporaryRedirect || rec.Header().Get("Location") != "/servers/1/x?a=b" ||
				len(rec.Result().Cookies()) != 0 {
				t.Fatalf("%s: %d to %q", method, rec.Code, rec.Header().Get("Location"))
			}
		}
	}
	c.advance(replacedFor)
	req := httptest.NewRequest("GET", "/servers", nil)
	req.AddCookie(&http.Cookie{Name: SecureCookieName, Value: old})
	rec := httptest.NewRecorder()
	RequireLogin(s, "/login")(http.NotFoundHandler()).ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("later: %d, want 303 to the login page", rec.Code)
	}
}
