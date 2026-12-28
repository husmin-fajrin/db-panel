package web_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// WB-5: what a page fetches by itself (status fragment, connections
// fragment, alert count, job log and state) does not extend the session; a real
// navigation does. The store's idle limit is the fake clock's one hour.
func TestBackgroundFetchesDoNotExtendTheSession(t *testing.T) {
	for _, path := range []string{"/servers/1/status-fragment", "/servers/1/connections-fragment", "/alerts/count",
		"/jobs/00000000000000000000000000000000/log", "/jobs/00000000000000000000000000000000/state"} {
		t.Run(path, func(t *testing.T) {
			e, _, clock := windowEnv(t)
			c := e.cookie()
			clock.Add(50 * time.Minute)
			if rec := e.do("GET", path, nil, c); rec.Code == http.StatusSeeOther {
				t.Fatalf("GET %s of a live session redirected", path)
			}
			clock.Add(20 * time.Minute) // 70 minutes since login
			if rec := e.do("GET", "/", nil, c); rec.Code != http.StatusSeeOther {
				t.Fatalf("the dashboard after 70 idle minutes: %d, want 303 to login", rec.Code)
			}
		})
	}
	// Nor does a reconnect of the event stream (S2-7).
	t.Run("/events", func(t *testing.T) {
		e, _, clock := windowEnv(t)
		c := e.cookie()
		clock.Add(50 * time.Minute)
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		req := httptest.NewRequest("GET", "/events", nil).WithContext(ctx)
		req.AddCookie(c)
		rec := httptest.NewRecorder()
		e.h.ServeHTTP(rec, req)
		wantCode(t, rec, http.StatusOK)
		clock.Add(20 * time.Minute)
		wantCode(t, e.do("GET", "/", nil, c), http.StatusSeeOther)
	})
	// A navigation does extend it.
	e, _, clock := windowEnv(t)
	c := e.cookie()
	clock.Add(50 * time.Minute)
	wantCode(t, e.do("GET", "/", nil, c), http.StatusOK)
	clock.Add(20 * time.Minute)
	wantCode(t, e.do("GET", "/", nil, c), http.StatusOK)
}
