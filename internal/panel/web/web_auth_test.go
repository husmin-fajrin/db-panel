package web_test

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/auth"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
)

// deviceRenewAfter is how old a device cookie is when a login with it
// issues it again (web.deviceCookieRenewAfter).
const deviceRenewAfter = 30 * 24 * time.Hour

// wantDeviceAttrs checks that c has the attributes every device cookie
// has (TestDeviceCookieSetOnLogin).
func wantDeviceAttrs(t *testing.T, c *http.Cookie) {
	t.Helper()
	if c.Name != "__Host-dbpanel_device" || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode ||
		c.Path != "/" || c.MaxAge != 31536000 || c.Domain != "" {
		t.Errorf("device cookie = %+v", c)
	}
}

// parseDevice parses a device cookie set by the panel of limitEnv.
func parseDevice(t *testing.T, c *http.Cookie, now time.Time) auth.Device {
	t.Helper()
	d, ok := auth.ParseDevice(testDeviceKey, c.Value, now)
	if !ok {
		t.Fatalf("device cookie %q does not parse", c.Value)
	}
	return d
}

// TestDeviceCookieRenewedSameID (spec 5.1): a login with a valid device
// cookie issued 30 days ago or more issues it again with the same id, now,
// with the same attributes, so a browser in use keeps its own budget past
// the cookie's year. A younger one is left as it is.
func TestDeviceCookieRenewedSameID(t *testing.T) {
	e, l := limitEnv(t)
	first := loginDevice(t, e, "10.0.0.9")
	d0 := parseDevice(t, first, l.clock.Now())

	l.clock.Add(deviceRenewAfter - time.Second)
	rec := e.loginAt("10.0.0.9", "admin", testPassword, first)
	wantCode(t, rec, http.StatusSeeOther)
	if c := deviceCookie(rec); c != nil {
		t.Fatalf("a device cookie younger than 30 days was issued again: %+v", c)
	}

	l.clock.Add(time.Second)
	rec = e.loginAt("10.0.0.9", "admin", testPassword, first)
	wantCode(t, rec, http.StatusSeeOther)
	c := deviceCookie(rec)
	if c == nil {
		t.Fatal("a 30-day-old device cookie was not issued again")
	}
	wantDeviceAttrs(t, c)
	d1 := parseDevice(t, c, l.clock.Now())
	if d1.ID != d0.ID || d1.Username != d0.Username {
		t.Errorf("renewed device = %+v, want the id and name of %+v", d1, d0)
	}
	if !d1.Issued.Equal(time.Unix(l.clock.Now().Unix(), 0)) {
		t.Errorf("renewed device issued %v, want now (%v)", d1.Issued, l.clock.Now())
	}
	// The renewed cookie is a valid device cookie: past the old one's
	// year it still gets its own budget.
	l.clock.Add(auth.DeviceCookieMaxAge - deviceRenewAfter + time.Hour)
	fillUserLimit(t, e, l)
	wantCode(t, e.loginAt("10.0.0.9", "admin", testPassword, &http.Cookie{Name: c.Name, Value: c.Value}),
		http.StatusSeeOther)
}

// TestDeviceCookieRenewedNotOnWrongPassword: a wrong password with an old
// valid device cookie issues nothing.
func TestDeviceCookieRenewedNotOnWrongPassword(t *testing.T) {
	e, l := limitEnv(t)
	old := loginDevice(t, e, "10.0.0.9")
	l.clock.Add(deviceRenewAfter + time.Hour)
	rec := e.loginAt("10.0.0.9", "admin", "salah", old)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, msgLoginFailed)
	if c := deviceCookie(rec); c != nil {
		t.Errorf("a wrong password issued a device cookie: %+v", c)
	}
}

// TestDeviceCookieRenewedNotWithoutLogin: requests that are not a login
// never issue the device cookie again, nor a session cookie: neither the
// login page, nor a logged-in page carrying an old device cookie (whose
// session is not renewed either).
func TestDeviceCookieRenewedNotWithoutLogin(t *testing.T) {
	e, l := limitEnv(t)
	old := loginDevice(t, e, "10.0.0.9")
	l.clock.Add(deviceRenewAfter + time.Hour)
	session := e.cookie()
	for _, tc := range []struct {
		path    string
		cookies []*http.Cookie
	}{
		{"/login", []*http.Cookie{old}},
		{"/", []*http.Cookie{old}},
		{"/", []*http.Cookie{session, old}},
		{"/servers", []*http.Cookie{session, old}},
	} {
		req := httptest.NewRequest("GET", tc.path, nil)
		for _, c := range tc.cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		e.h.ServeHTTP(rec, req)
		for _, c := range rec.Result().Cookies() {
			if c.Name == auth.DeviceCookieName || c.Name == auth.SecureCookieName {
				t.Errorf("GET %s with %d cookies set %s", tc.path, len(tc.cookies), c.Name)
			}
		}
	}
}

// TestDeviceCookieRenewedNotForInvalidCookie: a cookie that is no valid
// device cookie for the login (past its year, signed with another key,
// issued for another name, or before the last password reset) is never
// issued again: the login (outside any device budget) gets a new device
// with a new id.
func TestDeviceCookieRenewedNotForInvalidCookie(t *testing.T) {
	var resetAt atomic.Int64
	e, l := limitEnv(t, func(d *web.Deps) {
		d.IssuedValid = func(issued time.Time) bool { return issued.Unix() > resetAt.Load() }
	})
	now := l.clock.Now()
	expired, dExpired := auth.NewDevice(testDeviceKey, "admin", now.Add(-auth.DeviceCookieMaxAge-time.Hour))
	forged, dForged := auth.NewDevice([]byte("kunci lain sama sekali, bukan panel"), "admin", now.Add(-deviceRenewAfter-time.Hour))
	other, dOther := auth.NewDevice(testDeviceKey, "operator", now.Add(-deviceRenewAfter-time.Hour))
	beforeReset, dReset := auth.NewDevice(testDeviceKey, "admin", now.Add(-deviceRenewAfter-2*time.Hour))
	resetAt.Store(now.Add(-deviceRenewAfter - time.Hour - time.Minute).Unix())
	for i, tc := range []struct {
		what  string
		value string
		id    string
	}{
		{"expired", expired, dExpired.ID},
		{"forged", forged, dForged.ID},
		{"another name's", other, dOther.ID},
		{"from before the reset", beforeReset, dReset.ID},
	} {
		ip := "198.51.100." + string(rune('1'+i))
		rec := e.loginAt(ip, "admin", testPassword, &http.Cookie{Name: auth.DeviceCookieName, Value: tc.value})
		wantCode(t, rec, http.StatusSeeOther)
		c := deviceCookie(rec)
		if c == nil {
			t.Fatalf("%s cookie: the login set no device cookie", tc.what)
		}
		d := parseDevice(t, c, l.clock.Now())
		if d.ID == tc.id || c.Value == tc.value {
			t.Errorf("%s cookie: the login issued its id %s again", tc.what, tc.id)
		}
	}
}
