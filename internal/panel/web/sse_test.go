package web_test

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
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
	e := newEnv(t, func(d *web.Deps) { d.WriteTimeout = testWriteTimeout })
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
// their time) arrives whole: every write moves the deadline on.
func TestSalvageDownloadOutlivesWriteTimeout(t *testing.T) {
	e, f, _ := promotedEnv(t, func(d *web.Deps) { d.WriteTimeout = testWriteTimeout })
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

// stalledGet sends GET path with cookie c to srv over a connection with a
// small receive buffer and never reads the answer: a client that stopped
// reading.
func stalledGet(t *testing.T, srv *httptest.Server, path string, c *http.Cookie) net.Conn {
	t.Helper()
	d := net.Dialer{Control: func(_, _ string, rc syscall.RawConn) error {
		return rc.Control(func(fd uintptr) { syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, 4096) })
	}}
	conn, err := d.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: example.com\r\nCookie: %s=%s\r\n\r\n", path, c.Name, c.Value)
	return conn
}

// TestEventsStalledClientEndsAfterLogout: a stream whose client stopped
// reading cannot outlive its session. The client reads nothing, but the
// stream's small pings still fit the socket buffers, so no write blocks
// and the WriteTimeout (one minute here) never cuts it: only the session
// check at a ping ends the stream, its subscription and its connection
// after the logout (final review web M8). A client whose writes block is
// cut by the WriteTimeout, session or not (TestEventsStalledClientCut).
func TestEventsStalledClientEndsAfterLogout(t *testing.T) {
	e := newEnv(t, func(d *web.Deps) { d.WriteTimeout = time.Minute })
	web.SetPingInterval(e.broker, 50*time.Millisecond)
	srv := serveWithWriteTimeout(t, e.h, 0)
	c := e.cookie()
	stalledGet(t, srv, "/events", c)
	waitFor(t, func() bool { return web.SubscriberCount(e.broker) == 1 })
	// A few pings go out unread, and the stream stays.
	time.Sleep(300 * time.Millisecond)
	if n := web.SubscriberCount(e.broker); n != 1 {
		t.Fatalf("stream of a logged-in stalled client ended before the logout (%d subscribers)", n)
	}
	wantCode(t, e.do("POST", "/logout", nil, c), http.StatusSeeOther)
	deadline := time.Now().Add(10 * time.Second)
	for web.SubscriberCount(e.broker) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("stream of a stalled client still open 10 s after logout")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestEventsStalledClientCut: a client that stops reading is cut within
// the WriteTimeout of the write that blocks, session or not.
func TestEventsStalledClientCut(t *testing.T) {
	e := newEnv(t, func(d *web.Deps) { d.WriteTimeout = testWriteTimeout })
	srv := serveWithWriteTimeout(t, e.h, 0)
	stalledGet(t, srv, "/events", e.cookie())
	waitFor(t, func() bool { return web.SubscriberCount(e.broker) == 1 })
	big := strings.Repeat("x", 64<<10)
	deadline := time.Now().Add(10 * time.Second)
	for web.SubscriberCount(e.broker) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("stream of a stalled client still open after 10 s (WriteTimeout 300 ms)")
		}
		e.broker.Publish("job_log", map[string]string{"line": big})
		time.Sleep(5 * time.Millisecond)
	}
}

// TestEventsEndSetsShortDeadline: when the session is gone the stream
// gives its last write (the end of the response) a short deadline.
func TestEventsEndSetsShortDeadline(t *testing.T) {
	e := newEnv(t)
	web.SetPingInterval(e.broker, 20*time.Millisecond)
	c := e.cookie()
	req := httptest.NewRequest("GET", "/events", nil)
	req.AddCookie(c)
	rec := &deadlineRec{ResponseRecorder: httptest.NewRecorder()}
	done := make(chan struct{})
	go func() {
		e.h.ServeHTTP(rec, req)
		close(done)
	}()
	waitFor(t, func() bool { return web.SubscriberCount(e.broker) == 1 })
	e.sessions.Delete(c.Value)
	var ended time.Time
	select {
	case <-done:
		ended = time.Now()
	case <-time.After(3 * time.Second):
		t.Fatal("stream did not end after the session")
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.deadlines) == 0 {
		t.Fatal("no write deadline set")
	}
	if last := rec.deadlines[len(rec.deadlines)-1]; last.After(ended.Add(web.SSEEndWait)) {
		t.Fatalf("last deadline %v after the end, want at most %v", last.Sub(ended), web.SSEEndWait)
	}
}

// TestSalvageStalledReaderCut: a salvage download whose client stopped
// reading ends within the WriteTimeout of the write that blocks.
func TestSalvageStalledReaderCut(t *testing.T) {
	e, f, _ := promotedEnv(t, func(d *web.Deps) { d.WriteTimeout = testWriteTimeout })
	f.chunks = [][]byte{bytes.Repeat([]byte("x"), 64<<10)}
	f.endless = true
	tok := confirmToken(t, e, salvageAct(web.ActSalvageDownload, salvageName), "server", 1)
	done := make(chan struct{})
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.h.ServeHTTP(w, r)
		if strings.Contains(r.URL.Path, "/salvage/") {
			close(done)
		}
	})
	srv := serveWithWriteTimeout(t, h, 0)
	stalledGet(t, srv, downloadURL(salvageName, tok), e.cookie())
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("salvage download to a stalled client still running after 10 s (WriteTimeout 300 ms)")
	}
}

// TestEventsReconnectAfterRenewal: a proved password ends the stream opened
// with the replaced token; the reconnect with the browser's new cookie gets
// events again.
func TestEventsReconnectAfterRenewal(t *testing.T) {
	e, _, _ := controlEnv(t)
	web.SetPingInterval(e.broker, 50*time.Millisecond)
	srv := serveWithWriteTimeout(t, e.h, 0)
	c := e.cookie()
	old := copyCookie(c)
	lines := openStream(t, srv, old)
	waitLine(t, lines, ": ping", 3*time.Second)
	if code, _ := e.postConfirm(web.ActResync, "replica", 2, testPassword, c); code != http.StatusOK {
		t.Fatalf("confirm: %d", code)
	}
	timeout := time.After(3 * time.Second)
	for ended := false; !ended; {
		select {
		case _, ok := <-lines:
			ended = !ok
		case <-timeout:
			t.Fatal("the replaced token's stream still open 3 s after the renewal")
		}
	}
	lines = openStream(t, srv, c)
	e.broker.Publish("job_update", map[string]any{"id": "x", "status": "success"})
	waitLine(t, lines, "event: job_update", 3*time.Second)
}
