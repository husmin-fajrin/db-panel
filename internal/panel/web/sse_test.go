package web_test

import (
	"bufio"
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/web"
)

// testWriteTimeout stands in for the panel's 2-minute WriteTimeout, so the
// tests below take a second instead of minutes.
const testWriteTimeout = 300 * time.Millisecond

// serveWithWriteTimeout serves h over real HTTP with the given
// WriteTimeout, as the panel's UI server does.
func serveWithWriteTimeout(t *testing.T, h http.Handler, wt time.Duration) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.Config.WriteTimeout = wt
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

// openStream opens GET /events on srv with cookie c and returns the
// response and a channel of its lines; the channel closes when the
// stream ends.
func openStream(t *testing.T, srv *httptest.Server, c *http.Cookie) <-chan string {
	t.Helper()
	req, err := http.NewRequest("GET", srv.URL+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(c)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("GET /events = %d %q, want 200 text/event-stream", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	lines := make(chan string, 64)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()
	return lines
}

// waitLine waits up to max for a line with prefix; it fails the test if
// the stream ends first or nothing comes.
func waitLine(t *testing.T, lines <-chan string, prefix string, max time.Duration) {
	t.Helper()
	timeout := time.After(max)
	for {
		select {
		case l, ok := <-lines:
			if !ok {
				t.Fatalf("stream ended before a line %q", prefix)
			}
			if strings.HasPrefix(l, prefix) {
				return
			}
		case <-timeout:
			t.Fatalf("no line %q within %v", prefix, max)
		}
	}
}

// TestEventsNotCutByWriteTimeout: the event stream stays open past the
// UI server's WriteTimeout.
func TestEventsNotCutByWriteTimeout(t *testing.T) {
	e := newEnv(t)
	srv := serveWithWriteTimeout(t, e.h, testWriteTimeout)
	lines := openStream(t, srv, e.cookie())
	time.Sleep(3 * testWriteTimeout)
	e.broker.Publish("server_status", map[string]any{"id": 7, "online": true})
	waitLine(t, lines, "event: server_status", 3*time.Second)
}

// TestEventsClosedWhenSessionEnds: at each ping the stream checks the
// session that opened it; once the user logs out the stream ends at the
// next ping, while a live session's stream keeps going.
func TestEventsClosedWhenSessionEnds(t *testing.T) {
	e := newEnv(t)
	web.SetPingInterval(e.broker, 50*time.Millisecond)
	srv := serveWithWriteTimeout(t, e.h, 0)
	c := e.cookie()
	lines := openStream(t, srv, c)
	for range 3 {
		waitLine(t, lines, ": ping", 3*time.Second)
	}
	wantCode(t, e.do("POST", "/logout", nil, c), http.StatusSeeOther)

	timeout := time.After(3 * time.Second)
	for {
		select {
		case _, ok := <-lines:
			if !ok {
				if n := web.SubscriberCount(e.broker); n != 0 {
					t.Errorf("subscribers after the stream ended = %d, want 0", n)
				}
				return
			}
		case <-timeout:
			t.Fatal("event stream still open 3 s after logout (ping every 50 ms)")
		}
	}
}

// TestSalvageDownloadOutlivesWriteTimeout: a salvage download that takes
// longer than the UI server's WriteTimeout (here: agent reads that take
// their time) arrives whole.
func TestSalvageDownloadOutlivesWriteTimeout(t *testing.T) {
	e, f, _ := promotedEnv(t)
	for i := range 8 {
		f.chunks = append(f.chunks, bytes.Repeat([]byte{byte('a' + i)}, 1024))
	}
	f.onRead = func(int64) { time.Sleep(testWriteTimeout / 3) }
	tok := confirmToken(t, e, salvageAct(web.ActSalvageDownload, salvageName), "server", 1)
	srv := serveWithWriteTimeout(t, e.h, testWriteTimeout)

	req, err := http.NewRequest("GET", srv.URL+downloadURL(salvageName, tok), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(e.cookie())
	start := time.Now()
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	took := time.Since(start)
	if err != nil {
		t.Fatalf("download cut after %v (WriteTimeout %v): %v", took, testWriteTimeout, err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if want := bytes.Join(f.chunks, nil); !bytes.Equal(body, want) {
		t.Fatalf("got %d bytes after %v, want %d", len(body), took, len(want))
	}
	if took <= testWriteTimeout {
		t.Fatalf("download took %v, not past the %v WriteTimeout: the test proves nothing", took, testWriteTimeout)
	}
}
