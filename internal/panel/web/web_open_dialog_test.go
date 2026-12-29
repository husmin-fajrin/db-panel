package web_test

// R-128: ?buka= opens a destructive dialog only on a same-origin request.

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDialogOpensOnSameOriginOnly(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	failedResyncJob(t, e, f, resyncJob, "gudang", "toko")
	get := func(path string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", tlsTarget+path, nil)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		req.AddCookie(c)
		rec := httptest.NewRecorder()
		e.h.ServeHTTP(rec, req)
		return rec
	}
	cases := []struct {
		name    string
		headers map[string]string
		open    bool
	}{
		{"same-origin", map[string]string{"Sec-Fetch-Site": "same-origin"}, true},
		{"cross-site", map[string]string{"Sec-Fetch-Site": "cross-site"}, false},
		// The browser's own word wins over the Referer.
		{"cross-site with this referer", map[string]string{"Sec-Fetch-Site": "cross-site", "Referer": testOrigin + "/jobs"}, false},
		{"same-site", map[string]string{"Sec-Fetch-Site": "same-site"}, false},
		{"typed or bookmarked", map[string]string{"Sec-Fetch-Site": "none"}, false},
		// Without the header: the rule posts are judged by.
		{"no header, referer of the panel", map[string]string{"Referer": testOrigin + "/replicas/2"}, true},
		{"no header, origin of the panel", map[string]string{"Origin": testOrigin}, true},
		{"no header, referer of another site", map[string]string{"Referer": "https://evil.example/x"}, false},
		{"no header, plain http referer", map[string]string{"Referer": plainOrigin + "/replicas/2"}, false},
		{"no header at all", nil, false},
	}
	for _, path := range []string{"/replicas/2?buka=resync", "/jobs/" + resyncJob + "?buka=ulangi"} {
		for _, tc := range cases {
			t.Run(path+" "+tc.name, func(t *testing.T) {
				rec := get(path, tc.headers)
				// Never an error page: the page as without ?buka=.
				wantCode(t, rec, http.StatusOK)
				if tc.open {
					wantBody(t, rec, `data-open="true"`)
				} else {
					wantNoBody(t, rec, `data-open="true"`)
					wantBody(t, rec, `data-open="false"`)
				}
			})
		}
	}
}

// A link followed while logged out must not open a dialog after the login,
// whose redirect is same-origin.
func TestLoginDropsDialogFromNext(t *testing.T) {
	for next, want := range map[string]string{
		"/replicas/2?buka=resync":                "/replicas/2",
		"/jobs/abc?buka=ulangi":                  "/jobs/abc",
		"/jobs/abc?pesan=x&buka=ulangi":          "/jobs/abc?pesan=x",
		"/replicas/2?b%75ka=resync":              "/replicas/2",
		"/masters/2/replicas/new?bangun-ulang=1": "/masters/2/replicas/new?bangun-ulang=1",
	} {
		e := newEnv(t)
		rec := e.do("POST", "/login", loginForm("admin", testPassword, next), nil)
		wantCode(t, rec, http.StatusSeeOther)
		wantLocation(t, rec, want)
	}
}
