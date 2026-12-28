package web_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/auth"
	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestAgentWaitRoutes lists the routes whose handler waits on agents
// inside the request for so long that the UI server's 2-minute
// WriteTimeout would cut its answer; each moves its own write deadline to
// its wait plus the margin. A route added to the table, or one whose wait
// changes, must change this list too.
func TestAgentWaitRoutes(t *testing.T) {
	want := map[string]time.Duration{
		"POST /servers/{id}/mysql/connect":         orchestrator.WaitCall,
		"POST /servers/{id}/mysql/refresh":         orchestrator.WaitCall,
		"POST /servers/{id}/salvage/{name}/delete": orchestrator.WaitCall,
		"POST /masters/{id}/unlock":                orchestrator.WaitCall,
		"POST /servers/{id}/requarantine":          2 * orchestrator.WaitCall,
		"POST /servers/{id}/ack-open":              2 * orchestrator.WaitCall,
		"POST /masters/{id}/promote":               2 * orchestrator.WaitPromoteView,
		"POST /masters/{id}/replicas":              orchestrator.WaitStartCreateReplica + 3*web.PageCallTimeout,
		"POST /replicas/{id}/stop":                 orchestrator.WaitCall,
		"POST /replicas/{id}/start":                orchestrator.WaitCall,
		"POST /replicas/{id}/relock":               orchestrator.WaitCall,
		"POST /replicas/{id}/resync/prepare":       2 * orchestrator.WaitCall,
		"POST /replicas/{id}/detach":               orchestrator.WaitDetachStop,
		"POST /replicas/{id}/repoint":              orchestrator.WaitRepoint,
		"POST /jobs/{id}/approve":                  orchestrator.WaitApprove,
		"POST /jobs/{id}/retry":                    orchestrator.WaitRetry,
		"POST /jobs/{id}/continue-sent":            orchestrator.WaitRetry,
		"POST /jobs/{id}/cancel-sent":              orchestrator.WaitRetry,
		"POST /jobs/{id}/retry/prepare":            2 * orchestrator.WaitCall,
		"POST /jobs/{id}/unlock-lock":              orchestrator.WaitUnlockPromote,
		"POST /jobs/{id}/open-master":              orchestrator.WaitOpenMaster,
	}
	got := web.AgentWaitRoutes()
	for p, w := range want {
		if g, ok := got[p]; !ok {
			t.Errorf("%s: not in the table, want a wait of %v", p, w)
		} else if g != w {
			t.Errorf("%s: wait %v, want %v", p, g, w)
		}
		if w+web.AgentWaitMargin < 2*time.Minute {
			t.Errorf("%s: wait %v plus the margin stays under the 2-minute WriteTimeout; it does not belong here", p, w)
		}
	}
	for p := range got {
		if _, ok := want[p]; !ok {
			t.Errorf("%s: in the table but not in this test's list", p)
		}
	}
	// Every route in the table exists.
	_, patterns := web.RouterPatterns(controlDeps(t))
	for p := range got {
		if !slicesContains(patterns, p) {
			t.Errorf("%s: no such route", p)
		}
	}
}

func slicesContains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// controlDeps are the Deps controlEnv builds its router with.
func controlDeps(t *testing.T) web.Deps {
	t.Helper()
	var d web.Deps
	controlEnv(t, func(dd *web.Deps) { d = *dd })
	return d
}

// deadlineRec records the write deadlines a handler sets.
type deadlineRec struct {
	*httptest.ResponseRecorder
	mu        sync.Mutex
	deadlines []time.Time
}

func (r *deadlineRec) SetWriteDeadline(t time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.deadlines = append(r.deadlines, t)
	return nil
}

// TestOnlyListedRoutesMoveWriteDeadline sends a request to every route of
// the router: the routes of the agent-wait table move their write
// deadline past their wait, the event stream and the salvage download
// move it by at most the WriteTimeout per write, and every other route
// leaves the server's deadline alone.
func TestOnlyListedRoutesMoveWriteDeadline(t *testing.T) {
	var d web.Deps
	e, _, _ := controlEnv(t, func(dd *web.Deps) { d = *dd })
	h, patterns := web.RouterPatterns(d)
	waits := web.AgentWaitRoutes()
	progress := map[string]bool{"GET /events": true, "GET /servers/{id}/salvage/{name}": true}
	if len(patterns) < 50 {
		t.Fatalf("only %d routes registered", len(patterns))
	}
	for _, p := range patterns {
		method, path, _ := strings.Cut(p, " ")
		path = strings.NewReplacer("{id}", "2", "{name}", salvageName, "{$}", "").Replace(path)
		if path == "/static/" {
			path = "/static/app.css"
		}
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		req := httptest.NewRequest(method, path, strings.NewReader("")).WithContext(ctx)
		if method == http.MethodPost {
			req.Header.Set("Origin", testOrigin)
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		req.AddCookie(&http.Cookie{Name: auth.SecureCookieName, Value: e.sessions.Create("admin")})
		rec := &deadlineRec{ResponseRecorder: httptest.NewRecorder()}
		start := time.Now()
		func() {
			defer func() { recover() }() // a handler whose deps this env lacks; what it set before is kept
			h.ServeHTTP(rec, req)
		}()
		cancel()
		rec.mu.Lock()
		ds := rec.deadlines
		rec.mu.Unlock()
		switch w, listed := waits[p]; {
		case listed:
			if len(ds) == 0 || ds[0].Before(start.Add(w+web.AgentWaitMargin)) {
				t.Errorf("%s: deadlines %v, want the first at least %v after the request", p, ds, w+web.AgentWaitMargin)
			}
		case progress[p]:
			for _, dl := range ds {
				if dl.After(time.Now().Add(2 * time.Minute)) {
					t.Errorf("%s: deadline %v more than the WriteTimeout ahead", p, dl)
				}
			}
		default:
			if len(ds) != 0 {
				t.Errorf("%s: an ordinary route set write deadlines %v", p, ds)
			}
		}
	}
}

// TestAgentWaitAnswerOutlivesWriteTimeout: a listed route whose agent
// takes longer than the UI server's WriteTimeout still gets its refusal
// page to the browser.
func TestAgentWaitAnswerOutlivesWriteTimeout(t *testing.T) {
	e, f, _ := controlEnv(t)
	f.delay = 3 * testWriteTimeout
	f.err = &proto.Error{Code: proto.CodeTimeout, Message: "batas waktu perintah habis"}
	srv := serveWithWriteTimeout(t, e.h, testWriteTimeout)
	code, body, took, err := postVia(t, srv, "/replicas/2/start", e.cookie())
	if err != nil {
		t.Fatalf("refusal cut after %v (WriteTimeout %v): %v", took, testWriteTimeout, err)
	}
	if code < 400 || !strings.Contains(body, "</html>") {
		t.Fatalf("status %d, body %q; want the refusal page", code, body)
	}
	if took <= testWriteTimeout {
		t.Fatalf("answer after %v, not past the %v WriteTimeout: the test proves nothing", took, testWriteTimeout)
	}
}

// TestOrdinaryRouteCutAtWriteTimeout: a route outside the table is still
// cut by the UI server's WriteTimeout.
func TestOrdinaryRouteCutAtWriteTimeout(t *testing.T) {
	e, f, _ := promotedEnv(t)
	f.delay = 3 * testWriteTimeout
	srv := serveWithWriteTimeout(t, e.h, testWriteTimeout)
	code, body, took, err := postVia(t, srv, "/servers/1/leftover", e.cookie())
	if err == nil {
		t.Fatalf("POST /servers/1/leftover answered %d %q after %v, want it cut by the %v WriteTimeout",
			code, body, took, testWriteTimeout)
	}
}

// postVia posts an empty form to path on srv with cookie c, as the
// browser of the panel's own page would.
func postVia(t *testing.T, srv *httptest.Server, path string, c *http.Cookie) (int, string, time.Duration, error) {
	t.Helper()
	req, err := http.NewRequest("POST", srv.URL+path, strings.NewReader(url.Values{}.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "example.com" // testOrigin's host
	req.Header.Set("Origin", testOrigin)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(c)
	client := srv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", time.Since(start), err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), time.Since(start), err
}
