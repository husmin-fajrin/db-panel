package panel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/pki"
)

// TestWriteTimeoutSet: the UI server has a 2-minute WriteTimeout; an
// ordinary page held 2 min 5 s (scaled down through p.writeTimeout) is cut
// while one answered in time is served.
func TestWriteTimeoutSet(t *testing.T) {
	t.Parallel()
	p := newPanel(t, testOptions(t))
	if writeTimeout != 2*time.Minute || p.writeTimeout != writeTimeout {
		t.Fatalf("writeTimeout = %v, panel's %v; want 2m0s", writeTimeout, p.writeTimeout)
	}
	if got := p.uiServer(http.NotFoundHandler(), nil).WriteTimeout; got != 2*time.Minute {
		t.Fatalf("UI server WriteTimeout = %v, want 2m0s", got)
	}

	p.writeTimeout = time.Second
	hold := p.writeTimeout * 125 / 120 // 2 min 5 s at full scale
	mux := http.NewServeMux()
	mux.HandleFunc("/lambat", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(hold)
		io.WriteString(w, "terlambat")
	})
	mux.HandleFunc("/cepat", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "tepat waktu") })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := p.uiServer(mux, func(net.Listener) context.Context { return context.Background() })
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	base := "http://" + ln.Addr().String()

	resp, err := http.Get(base + "/cepat")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "tepat waktu" {
		t.Fatalf("fast page = %q", b)
	}

	start := time.Now()
	resp, err = http.Get(base + "/lambat")
	if err == nil {
		b, err = io.ReadAll(resp.Body)
		resp.Body.Close()
	}
	if err == nil {
		t.Fatalf("page held %v answered %q after %v, want the connection cut (WriteTimeout %v)",
			hold, b, time.Since(start), p.writeTimeout)
	}
}

// TestAgentBinaryOutlivesWriteTimeout: an agent binary read by a slow
// client for longer than the UI server's WriteTimeout arrives whole; the
// install script is served under the same rule.
func TestAgentBinaryOutlivesWriteTimeout(t *testing.T) {
	t.Parallel()
	o := testOptions(t)
	p := newPanel(t, o)
	p.writeTimeout = 300 * time.Millisecond
	uiAddr, _ := startPanel(t, p)
	base := "https://" + uiAddr

	// 32 MiB: more than the socket buffers hold, so the server is still
	// writing when the WriteTimeout passes.
	bin := bytes.Repeat([]byte("dbpanel arm64 "), (32<<20)/14)
	binDir := filepath.Join(o.DataDir, "bin")
	if err := os.MkdirAll(binDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "dbpanel_linux_arm64"), bin, 0o644); err != nil {
		t.Fatal(err)
	}
	srv, err := p.Store.CreateServer("db-baru")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := p.Store.CreatePairToken(srv.ID, time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if script := getBody(t, base+"/agent/install?token="+tok.Token); len(script) == 0 {
		t.Fatal("empty install script")
	}

	start := time.Now()
	resp, err := testClient.Get(base + "/agent/bin/arm64?token=" + tok.Token)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agent/bin/arm64 = %d", resp.StatusCode)
	}
	h := sha256.New()
	buf := make([]byte, 1<<20)
	var got int
	for {
		n, err := io.ReadFull(resp.Body, buf)
		h.Write(buf[:n])
		got += n
		if err == io.EOF || err == io.ErrUnexpectedEOF && got == len(bin) {
			break
		}
		if err != nil {
			t.Fatalf("binary cut after %d of %d bytes, %v (WriteTimeout %v): %v",
				got, len(bin), time.Since(start), p.writeTimeout, err)
		}
		time.Sleep(40 * time.Millisecond) // a slow link
	}
	took := time.Since(start)
	if want := sha256.Sum256(bin); got != len(bin) || !bytes.Equal(h.Sum(nil), want[:]) {
		t.Fatalf("got %d bytes (hash differs or short), want %d", got, len(bin))
	}
	if took <= 2*p.writeTimeout {
		t.Fatalf("download took %v, not well past the %v WriteTimeout: the test proves nothing", took, p.writeTimeout)
	}
}

// TestAgentBinaryStalledReaderCut: a client that stops reading the agent
// binary is cut within the WriteTimeout of the write that blocks; it
// cannot hold the response, and its connection slot, any longer.
func TestAgentBinaryStalledReaderCut(t *testing.T) {
	t.Parallel()
	o := testOptions(t)
	p := newPanel(t, o)
	p.writeTimeout = 300 * time.Millisecond
	uiAddr, _ := startPanel(t, p)
	bin := bytes.Repeat([]byte("dbpanel arm64 "), (32<<20)/14)
	binDir := filepath.Join(o.DataDir, "bin")
	if err := os.MkdirAll(binDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "dbpanel_linux_arm64"), bin, 0o644); err != nil {
		t.Fatal(err)
	}
	srv, err := p.Store.CreateServer("db-baru")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := p.Store.CreatePairToken(srv.ID, time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	c, err := tls.Dial("tcp", uiAddr, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "GET /agent/bin/arm64?token=%s HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n", tok.Token)
	time.Sleep(10 * p.writeTimeout) // the client stops reading
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	n, err := io.Copy(io.Discard, c)
	if errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("connection still open 10 s after the client resumed reading (%d bytes)", n)
	}
	if n >= int64(len(bin)) {
		t.Fatalf("got %d bytes, the whole binary: the stalled response was not cut", n)
	}
}

// TestAgentHTTPRateLimit (spec 5.8, R-194): the three routes agents use on
// the UI port share one limit of 30 requests a minute per address (IPv6
// per /64). The 31st is answered 429 with P39 as plain text, Retry-After
// and the security headers, before its token is looked at: a valid token
// sent then is neither used up nor checked. Another address, and the same
// address a minute later, are served.
func TestAgentHTTPRateLimit(t *testing.T) {
	t.Parallel()
	p := newPanel(t, testOptions(t))
	var clock atomic.Int64
	clock.Store(time.Now().UnixNano())
	p.now = func() time.Time { return time.Unix(0, clock.Load()) }
	h := p.uiHandler(p.agentDeps())

	srv, err := p.Store.CreateServer("db-baru")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := p.Store.CreatePairToken(srv.ID, p.now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_, csrPEM, err := pki.NewAgentKeyAndCSR("db-baru")
	if err != nil {
		t.Fatal(err)
	}
	pairBody, err := json.Marshal(map[string]string{"token": tok.Token, "hostname": "db-baru", "arch": "amd64",
		"csr_pem": string(csrPEM), "agent_version": "test"})
	if err != nil {
		t.Fatal(err)
	}

	do := func(method, path, remote string, body []byte) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Host = "127.0.0.1"
		req.RemoteAddr = remote
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	routes := []struct{ method, path string }{
		{http.MethodGet, "/agent/install?token=x"},
		{http.MethodGet, "/agent/bin/amd64?token=x"},
		{http.MethodPost, "/agent/pair"},
	}
	use := func(remote string, n int) {
		t.Helper()
		for i := range n {
			rt := routes[i%len(routes)]
			var body []byte
			if rt.method == http.MethodPost {
				body = []byte(`{"token":"x"}`)
			}
			if rec := do(rt.method, rt.path, remote, body); rec.Code == http.StatusTooManyRequests {
				t.Fatalf("%s %s from %s: request %d of %d refused", rt.method, rt.path, remote, i+1, n)
			}
		}
	}
	wantLimited := func(rec *httptest.ResponseRecorder, what string) {
		t.Helper()
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("%s = %d, want 429", what, rec.Code)
		}
		if got := rec.Body.String(); got != textAgentHTTPLimited {
			t.Errorf("%s body = %q, want %q", what, got, textAgentHTTPLimited)
		}
		if got := rec.Header().Get("Retry-After"); got != "60" {
			t.Errorf("%s Retry-After = %q, want 60", what, got)
		}
		if got := rec.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
			t.Errorf("%s Content-Type = %q", what, got)
		}
		wantSecurityHeaders(t, what, rec.Header())
	}

	if agentHTTPPerMinute != 30 {
		t.Fatalf("agentHTTPPerMinute = %d, want 30", agentHTTPPerMinute)
	}
	const a = "192.0.2.10:40000"
	use(a, agentHTTPPerMinute)
	// The 31st: the valid token is not looked at, on any of the routes.
	wantLimited(do(http.MethodPost, "/agent/pair", a, pairBody), "31st POST /agent/pair")
	wantLimited(do(http.MethodGet, "/agent/install?token="+tok.Token, "192.0.2.10:40001", nil), "GET /agent/install over the limit")
	wantLimited(do(http.MethodGet, "/agent/bin/amd64?token="+tok.Token, a, nil), "GET /agent/bin/amd64 over the limit")
	// Other routes are not limited by it.
	if rec := do(http.MethodGet, "/login", a, nil); rec.Code == http.StatusTooManyRequests {
		t.Fatalf("GET /login refused by the agent limit")
	}

	// Another address is served; an IPv6 address shares its /64.
	use("192.0.2.11:40000", 1)
	use("[2001:db8:1:2::1]:40000", agentHTTPPerMinute)
	wantLimited(do(http.MethodGet, "/agent/install?token=x", "[2001:db8:1:2::ffff]:40000", nil), "same /64")
	use("[2001:db8:1:3::1]:40000", 1)

	// A minute later the address is served again, and the token refused
	// meanwhile is still unused.
	clock.Add(int64(time.Minute))
	if rec := do(http.MethodPost, "/agent/pair", a, pairBody); rec.Code != http.StatusOK {
		t.Fatalf("POST /agent/pair a minute later = %d %s, want 200 (the token was used up while limited?)", rec.Code, rec.Body)
	}
}
