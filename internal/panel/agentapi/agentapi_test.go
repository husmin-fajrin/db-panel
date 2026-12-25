package agentapi_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent"
	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/config"
	"github.com/husmin-fajrin/db-panel/internal/panel/agentapi"
	"github.com/husmin-fajrin/db-panel/internal/panel/ca"
	"github.com/husmin-fajrin/db-panel/internal/panel/hub"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/pki"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const wait = 5 * time.Second

type serverEvent struct {
	serverID int64
	ev       proto.Event
}

// fakeListener records hub notifications on buffered channels.
type fakeListener struct {
	online  chan int64
	offline chan int64
	events  chan serverEvent
	// offlineDelay, set before any agent connects, slows OnOffline down.
	offlineDelay time.Duration
	onOnline     func(int64) // set before the agent starts
}

func newFakeListener() *fakeListener {
	return &fakeListener{
		online:  make(chan int64, 64),
		offline: make(chan int64, 64),
		events:  make(chan serverEvent, 64),
	}
}

func (l *fakeListener) OnOnline(id int64) {
	if l.onOnline != nil {
		l.onOnline(id)
	}
	l.online <- id
}
func (l *fakeListener) OnOffline(id int64) {
	time.Sleep(l.offlineDelay)
	l.offline <- id
}
func (l *fakeListener) OnEvent(id int64, ev proto.Event) {
	l.events <- serverEvent{id, ev}
}

// testEnv is a panel: store, CA, hub, the plain-HTTP pair endpoint and the
// mTLS agent listener, all on 127.0.0.1.
type testEnv struct {
	st        *store.Store
	hub       *hub.Hub
	l         *fakeListener
	pairURL   string
	agentAddr string
	attached  chan *hub.WSConn
	wsHits    atomic.Int64 // requests reaching the agent listener's handler
	logs      *syncBuffer  // the panel side's log output
	// remoteAddr, when set, replaces the agent listener requests'
	// RemoteAddr: connections from addresses a test cannot dial from.
	remoteAddr atomic.Value
	// stopPanel cancels the agent listener and returns ServeAgents' result;
	// later calls return the same result.
	stopPanel func() error
}

func newEnv(t *testing.T, mods ...func(*agentapi.Deps)) *testEnv {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	authority, err := ca.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	e := &testEnv{
		st:        st,
		l:         newFakeListener(),
		agentAddr: ln.Addr().String(),
		attached:  make(chan *hub.WSConn, 16),
		logs:      new(syncBuffer),
	}
	e.hub = hub.New(e.l)
	deps := agentapi.Deps{
		Store:        st,
		CA:           authority,
		Hub:          e.hub,
		AgentAddr:    func() string { return e.agentAddr },
		AgentVersion: "test",
		Now:          time.Now,
		Logger:       slog.New(slog.NewTextHandler(e.logs, nil)),
		OnAttach:     func(_ int64, c *hub.WSConn) { e.attached <- c },
	}
	for _, m := range mods {
		m(&deps)
	}

	tlsCfg, err := authority.AgentListenerTLS()
	if err != nil {
		t.Fatal(err)
	}
	ws := agentapi.WSHandler(deps)
	counted := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.wsHits.Add(1)
		if addr, _ := e.remoteAddr.Load().(string); addr != "" {
			r.RemoteAddr = addr
		}
		ws.ServeHTTP(w, r)
	})
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- agentapi.ServeAgents(ctx, ln, tlsCfg, counted, nil) }()
	e.stopPanel = sync.OnceValue(func() error {
		cancel()
		return <-served
	})
	t.Cleanup(func() {
		if err := e.stopPanel(); err != nil {
			t.Errorf("ServeAgents: %v", err)
		}
	})

	pairSrv := httptest.NewServer(agentapi.PairHandler(deps))
	t.Cleanup(pairSrv.Close)
	e.pairURL = pairSrv.URL
	return e
}

// newToken creates a server (when id is 0) and a fresh pairing token for it.
func (e *testEnv) newToken(t *testing.T, id int64) (int64, string) {
	t.Helper()
	if id == 0 {
		srv, err := e.st.CreateServer(fmt.Sprintf("db-%d", time.Now().UnixNano()))
		if err != nil {
			t.Fatal(err)
		}
		id = srv.ID
	}
	pt, err := e.st.CreatePairToken(id, time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return id, pt.Token
}

func (e *testEnv) pair(t *testing.T, token, dir string) config.Config {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	cfg, err := agent.Pair(ctx, e.pairURL, token, dir, nil, agent.PairOptions{})
	if err != nil {
		t.Fatalf("pair: %v", err)
	}
	return cfg
}

// startAgent runs an agent until the returned stop func (also run at cleanup).
func startAgent(t *testing.T, cfg config.Config, reg *commands.Registry) (*agent.Agent, func()) {
	t.Helper()
	a := agent.New(cfg, reg, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	var stopped atomic.Bool
	stop := func() {
		if stopped.Swap(true) {
			return
		}
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Run: %v", err)
			}
		case <-time.After(wait):
			t.Errorf("Run did not stop after cancel")
		}
	}
	t.Cleanup(stop)
	return a, stop
}

type stubProbe struct {
	Hostname string `json:"hostname"`
}

func stubRegistry() *commands.Registry {
	reg := commands.NewRegistry()
	reg.Register("probe", func(context.Context, json.RawMessage) (any, error) {
		return stubProbe{Hostname: "stub-host"}, nil
	})
	return reg
}

func waitID(t *testing.T, ch <-chan int64, what string) int64 {
	t.Helper()
	select {
	case id := <-ch:
		return id
	case <-time.After(wait):
		t.Fatalf("timed out waiting for %s", what)
		return 0
	}
}

func certSerial(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(b)
	if block == nil {
		t.Fatalf("%s: no PEM", path)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%032x", cert.SerialNumber)
}

func TestPairThenConnectThenProbe(t *testing.T) {
	e := newEnv(t)
	id, token := e.newToken(t, 0)
	dir := filepath.Join(t.TempDir(), "agent")
	cfg := e.pair(t, token, dir)

	if cfg.ServerID != id || cfg.PanelAddr != e.agentAddr {
		t.Fatalf("config = %+v, want server %d at %s", cfg, id, e.agentAddr)
	}
	for _, name := range []string{"agent.key", "agent.crt", "ca.crt", "agent.yaml"} {
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode = %o, want 600", name, fi.Mode().Perm())
		}
	}
	srv, err := e.st.GetServer(id)
	if err != nil {
		t.Fatal(err)
	}
	if !srv.Paired || srv.CertSerial != certSerial(t, cfg.CertFile) || srv.Address != "127.0.0.1" {
		t.Fatalf("server after pairing = %+v", srv)
	}

	a, _ := startAgent(t, cfg, stubRegistry())
	if got := waitID(t, e.l.online, "OnOnline"); got != id {
		t.Fatalf("online id = %d, want %d", got, id)
	}

	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	var res stubProbe
	if err := e.hub.Call(ctx, id, "probe", nil, &res); err != nil {
		t.Fatalf("call probe: %v", err)
	}
	if res.Hostname != "stub-host" {
		t.Fatalf("probe result = %+v", res)
	}
	var perr *proto.Error
	if err := e.hub.Call(ctx, id, "rm -rf /", nil, nil); !errors.As(err, &perr) || perr.Code != proto.CodeUnknownCommand {
		t.Fatalf("unregistered command: err = %v", err)
	}

	select {
	case se := <-e.l.events:
		var p map[string]string
		if se.serverID != id || se.ev.Type != "hello" || json.Unmarshal(se.ev.Payload, &p) != nil || p["agent_version"] == "" {
			t.Fatalf("first event = %d %+v %s", se.serverID, se.ev, se.ev.Payload)
		}
	case <-time.After(wait):
		t.Fatal("no hello event")
	}

	if err := a.Emit(proto.Event{Type: "job.log", JobID: "j1"}); err != nil {
		t.Fatalf("emit: %v", err)
	}
	select {
	case se := <-e.l.events:
		if se.ev.Type != "job.log" || se.ev.JobID != "j1" {
			t.Fatalf("emitted event = %+v", se.ev)
		}
	case <-time.After(wait):
		t.Fatal("emitted event not received")
	}
}

func TestEmitOfflineBeforeRun(t *testing.T) {
	a := agent.New(config.Config{PanelAddr: "127.0.0.1:1", ServerID: 1}, commands.NewRegistry(), slog.New(slog.DiscardHandler))
	err := a.Emit(proto.Event{Type: "x"})
	if !errors.Is(err, agent.ErrOffline) {
		t.Fatalf("err = %v, want ErrOffline", err)
	}
	if !errors.Is(err, proto.ErrOffline) || !errors.Is(err, hub.ErrOffline) {
		t.Fatalf("err = %v, want proto.ErrOffline (the offline error shared with the panel)", err)
	}
}

func TestPairRejectsUsedToken(t *testing.T) {
	e := newEnv(t)
	_, token := e.newToken(t, 0)
	e.pair(t, token, t.TempDir())

	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	dir := t.TempDir()
	_, err := agent.Pair(ctx, e.pairURL, token, dir, nil, agent.PairOptions{})
	if err == nil || !strings.Contains(err.Error(), "token ditolak") {
		t.Fatalf("second pair: err = %v, want token ditolak", err)
	}
	if _, err := config.Load(dir); !errors.Is(err, config.ErrNotPaired) {
		t.Fatalf("rejected pairing wrote a config: %v", err)
	}

	_, csrPEM, err := pki.NewAgentKeyAndCSR("h")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(proto.PairRequest{Token: token, Hostname: "h", Arch: "amd64", CSRPEM: string(csrPEM)})
	resp, err := http.Post(e.pairURL+"/agent/pair", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]string
	if resp.StatusCode != http.StatusForbidden || json.NewDecoder(resp.Body).Decode(&out) != nil || out["error"] != "token ditolak" {
		t.Fatalf("raw reuse: status %d body %v", resp.StatusCode, out)
	}
}

// TestPairLocalServerRecordsPublicHost: the panel host's own agent pairs
// from 127.0.0.1 like any agent, but its server keeps the panel's public
// host as address (replicas reach its MySQL there), and the panel hears
// about the pairing (to delete its token file). Other servers keep the
// caller's IP.
func TestPairLocalServerRecordsPublicHost(t *testing.T) {
	var paired []int64
	e := newEnv(t, func(d *agentapi.Deps) {
		d.LocalServerID = 1
		d.PublicHost = "192.0.2.7"
		d.OnPaired = func(id int64) { paired = append(paired, id) }
	})
	local, err := e.st.CreateServer("host-panel")
	if err != nil {
		t.Fatal(err)
	}
	remote, err := e.st.CreateServer("db-2")
	if err != nil {
		t.Fatal(err)
	}
	if local.ID != 1 {
		t.Fatalf("local server id = %d, want 1", local.ID)
	}
	for _, srv := range []store.Server{local, remote} {
		_, token := e.newToken(t, srv.ID)
		ctx, cancel := context.WithTimeout(context.Background(), wait)
		_, err := agent.Pair(ctx, e.pairURL, token, t.TempDir(), nil, agent.PairOptions{})
		cancel()
		if err != nil {
			t.Fatalf("pair %s: %v", srv.Name, err)
		}
	}
	for _, c := range []struct {
		id   int64
		addr string
	}{{local.ID, "192.0.2.7"}, {remote.ID, "127.0.0.1"}} {
		got, err := e.st.GetServer(c.id)
		if err != nil {
			t.Fatal(err)
		}
		if !got.Paired || got.CertSerial == "" || got.CertSerial == "local" || got.Address != c.addr {
			t.Errorf("server %d after pairing = %+v, want paired at %s", c.id, got, c.addr)
		}
	}
	if len(paired) != 2 || paired[0] != local.ID || paired[1] != remote.ID {
		t.Fatalf("OnPaired calls = %v, want [%d %d]", paired, local.ID, remote.ID)
	}
}

func TestPairHandlerMethodAndSize(t *testing.T) {
	e := newEnv(t)
	resp, err := http.Get(e.pairURL + "/agent/pair")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET status = %d, want 405", resp.StatusCode)
	}

	big := `{"token":"` + strings.Repeat("A", 70<<10) + `"}`
	resp, err = http.Post(e.pairURL+"/agent/pair", "application/json", strings.NewReader(big))
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized status = %d, want 413", resp.StatusCode)
	}
}

// assertNeverOnline fails if any OnOnline arrives within d.
func assertNeverOnline(t *testing.T, e *testEnv, d time.Duration) {
	t.Helper()
	select {
	case id := <-e.l.online:
		t.Fatalf("server %d went online, want rejected", id)
	case <-time.After(d):
	}
}

func TestWSRejectsDeletedServer(t *testing.T) {
	e := newEnv(t)
	id, token := e.newToken(t, 0)
	cfg := e.pair(t, token, t.TempDir())
	if err := e.st.DeleteServer(id); err != nil {
		t.Fatal(err)
	}

	_, stop := startAgent(t, cfg, stubRegistry())
	assertNeverOnline(t, e, 2*time.Second)
	if n := e.wsHits.Load(); n < 1 {
		t.Fatalf("agent made no connection attempt in 2 s")
	}
	stop()
}

func TestWSRejectsStaleCert(t *testing.T) {
	e := newEnv(t)
	id, token1 := e.newToken(t, 0)
	cfg1 := e.pair(t, token1, filepath.Join(t.TempDir(), "first"))
	_, token2 := e.newToken(t, id)
	cfg2 := e.pair(t, token2, filepath.Join(t.TempDir(), "second"))

	srv, err := e.st.GetServer(id)
	if err != nil {
		t.Fatal(err)
	}
	if srv.CertSerial != certSerial(t, cfg2.CertFile) {
		t.Fatalf("stored serial %s is not the second cert's", srv.CertSerial)
	}

	_, stop1 := startAgent(t, cfg1, stubRegistry())
	deadline := time.Now().Add(wait)
	for e.wsHits.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if e.wsHits.Load() == 0 {
		t.Fatal("first agent never reached the listener")
	}
	assertNeverOnline(t, e, 500*time.Millisecond)
	stop1()

	startAgent(t, cfg2, stubRegistry())
	if got := waitID(t, e.l.online, "OnOnline with second cert"); got != id {
		t.Fatalf("online id = %d, want %d", got, id)
	}
}

// An agent whose certificate is replaced between the check of its serial and
// its attaching does not stay connected (S2-8).
func TestWSRechecksSerialAfterAttach(t *testing.T) {
	var st *store.Store
	var id int64
	var replaced atomic.Bool
	e := newEnv(t, func(d *agentapi.Deps) {
		st = d.Store
		d.OnAuthenticated = func(string) {
			if replaced.CompareAndSwap(false, true) {
				if err := st.MarkPaired(id, "00000000000000000000000000000abc", "192.0.2.9"); err != nil {
					t.Error(err)
				}
			}
		}
	})
	var token string
	id, token = e.newToken(t, 0)
	cfg := e.pair(t, token, t.TempDir())
	startAgent(t, cfg, stubRegistry())
	for deadline := time.Now().Add(wait); !replaced.Load(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the agent never reached the listener")
		}
	}
	for deadline := time.Now().Add(wait); !strings.Contains(e.logs.String(), "replaced while it connected"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the agent with the replaced certificate stayed connected")
		}
	}
	if e.hub.IsOnline(id) {
		t.Error("the replaced agent is still online")
	}
}

func TestAgentReconnects(t *testing.T) {
	e := newEnv(t)
	_, token := e.newToken(t, 0)
	cfg := e.pair(t, token, t.TempDir())
	startAgent(t, cfg, stubRegistry())

	id := waitID(t, e.l.online, "first OnOnline")
	var conn *hub.WSConn
	select {
	case conn = <-e.attached:
	case <-time.After(wait):
		t.Fatal("no attached conn")
	}
	conn.Close()

	if got := waitID(t, e.l.offline, "OnOffline"); got != id {
		t.Fatalf("offline id = %d, want %d", got, id)
	}
	if got := waitID(t, e.l.online, "OnOnline after reconnect"); got != id {
		t.Fatalf("online id = %d, want %d", got, id)
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	var res stubProbe
	if err := e.hub.Call(ctx, id, "probe", nil, &res); err != nil || res.Hostname != "stub-host" {
		t.Fatalf("call after reconnect: %+v %v", res, err)
	}
}

func TestWSLogsReplacedConnection(t *testing.T) {
	e := newEnv(t)
	id, token := e.newToken(t, 0)
	cfg := e.pair(t, token, t.TempDir())
	startAgent(t, cfg, stubRegistry())
	waitID(t, e.l.online, "first OnOnline")
	// The connection's own log line, not any line with the word: the
	// pairing's audit row carries a "replaced" field of its own.
	const replacedLine = `msg="agent connection replaced an existing one`
	if strings.Contains(e.logs.String(), replacedLine) {
		t.Fatalf("first connection logged as a replacement:\n%s", e.logs.String())
	}

	startAgent(t, cfg, stubRegistry()) // a cloned server with the same certificate
	if got := waitID(t, e.l.online, "second OnOnline"); got != id {
		t.Fatalf("online id = %d, want %d", got, id)
	}
	// The hub reports the connection online inside Attach; the handler
	// logs the replacement after Attach returns, so wait for the line.
	replaced := func(out string) bool {
		return strings.Contains(out, `level=WARN `+replacedLine) &&
			strings.Contains(out, "remote=127.0.0.1:")
	}
	deadline := time.Now().Add(wait)
	for !replaced(e.logs.String()) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if out := e.logs.String(); !replaced(out) {
		t.Fatalf("replacement not logged at Warn with the remote address:\n%s", out)
	}
}

func TestPairRejectsMalformedCSRWithoutConsumingToken(t *testing.T) {
	e := newEnv(t)
	id, token := e.newToken(t, 0)

	body, _ := json.Marshal(proto.PairRequest{Token: token, Hostname: "h", Arch: "amd64",
		CSRPEM: "-----BEGIN CERTIFICATE REQUEST-----\nAAAA\n-----END CERTIFICATE REQUEST-----\n"})
	resp, err := http.Post(e.pairURL+"/agent/pair", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]string
	if resp.StatusCode != http.StatusBadRequest || json.NewDecoder(resp.Body).Decode(&out) != nil || out["error"] != "csr tidak valid" {
		t.Fatalf("malformed csr: status %d body %v", resp.StatusCode, out)
	}

	cfg := e.pair(t, token, t.TempDir())
	if cfg.ServerID != id {
		t.Fatalf("pair after malformed csr: server %d, want %d", cfg.ServerID, id)
	}
}

func TestServeAgentsWaitsForAgentHandlers(t *testing.T) {
	e := newEnv(t)
	e.l.offlineDelay = 300 * time.Millisecond // a slow listener, e.g. a store write
	_, token := e.newToken(t, 0)
	cfg := e.pair(t, token, t.TempDir())
	startAgent(t, cfg, stubRegistry())
	id := waitID(t, e.l.online, "OnOnline")

	if err := e.stopPanel(); err != nil {
		t.Fatalf("ServeAgents: %v", err)
	}
	select {
	case got := <-e.l.offline:
		if got != id {
			t.Fatalf("offline id = %d, want %d", got, id)
		}
	default:
		t.Fatal("ServeAgents returned before the agent handler reported OnOffline")
	}
}

func TestAgentStopsDespiteCommandIgnoringCtx(t *testing.T) {
	e := newEnv(t)
	_, token := e.newToken(t, 0)
	cfg := e.pair(t, token, t.TempDir())

	release := make(chan struct{})
	t.Cleanup(func() { close(release) }) // runs after the agent is stopped
	started := make(chan struct{}, 1)
	reg := commands.NewRegistry()
	reg.Register("hang", func(context.Context, json.RawMessage) (any, error) {
		started <- struct{}{}
		<-release // deliberately ignores ctx
		return nil, nil
	})
	_, stop := startAgent(t, cfg, reg)
	id := waitID(t, e.l.online, "OnOnline")

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	go e.hub.Call(ctx, id, "hang", nil, nil)
	select {
	case <-started:
	case <-time.After(wait):
		t.Fatal("hang command never started")
	}

	begin := time.Now()
	stop()
	if d := time.Since(begin); d > 4*time.Second {
		t.Fatalf("Run took %v to stop with a command ignoring ctx", d)
	}
}

// TestAgentListenerRefusesHTTP2 (SEC-20): agents only speak HTTP/1.1, so a
// client offering h2 must not get it.
func TestAgentListenerRefusesHTTP2(t *testing.T) {
	e := newEnv(t)
	_, token := e.newToken(t, 0)
	cfg := e.pair(t, token, t.TempDir())
	read := func(p string) []byte {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	tlsCfg, err := pki.AgentClientTLS(read(cfg.CertFile), read(cfg.KeyFile), read(cfg.CAFile))
	if err != nil {
		t.Fatal(err)
	}
	tlsCfg.NextProtos = []string{"h2", "http/1.1"}
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: wait}, "tcp", e.agentAddr, tlsCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if p := conn.ConnectionState().NegotiatedProtocol; p == "h2" {
		t.Fatalf("NegotiatedProtocol = %q, want HTTP/1.1 only", p)
	}
}

// TestRepairDisconnectsOldAgent (SEC-03): once a new agent pairs for a
// server, the connection made with the old certificate is cut at once (it
// does not wait for the new agent), the old certificate cannot reconnect,
// and the new agent is accepted.
func TestRepairDisconnectsOldAgent(t *testing.T) {
	e := newEnv(t)
	id, token1 := e.newToken(t, 0)
	cfg1 := e.pair(t, token1, filepath.Join(t.TempDir(), "old"))
	startAgent(t, cfg1, stubRegistry())
	if got := waitID(t, e.l.online, "old agent online"); got != id {
		t.Fatalf("online id = %d, want %d", got, id)
	}

	_, token2 := e.newToken(t, id)
	cfg2 := e.pair(t, token2, filepath.Join(t.TempDir(), "new"))
	if got := waitID(t, e.l.offline, "old agent cut after re-pairing"); got != id {
		t.Fatalf("offline id = %d, want %d", got, id)
	}
	if e.hub.IsOnline(id) {
		t.Fatal("server still online through the old agent after re-pairing")
	}
	// The old agent keeps retrying with its certificate and is refused.
	hits := e.wsHits.Load()
	deadline := time.Now().Add(wait)
	for e.wsHits.Load() == hits && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	assertNeverOnline(t, e, 500*time.Millisecond)

	startAgent(t, cfg2, stubRegistry())
	if got := waitID(t, e.l.online, "new agent online"); got != id {
		t.Fatalf("online id = %d, want %d", got, id)
	}
}

// TestPairRejectsNonP256KeyWithoutConsumingToken (SEC-18).
func TestPairRejectsNonP256KeyWithoutConsumingToken(t *testing.T) {
	e := newEnv(t)
	_, token := e.newToken(t, 0)
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		t.Fatal(err)
	}
	csr := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
	body, _ := json.Marshal(proto.PairRequest{Token: token, Hostname: "h", Arch: "amd64", CSRPEM: string(csr)})
	resp, err := http.Post(e.pairURL+"/agent/pair", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(b), "kunci CSR harus ECDSA P-256") {
		t.Fatalf("status %d body %s, want 400 with the key policy message", resp.StatusCode, b)
	}
	if _, err := e.st.PeekPairToken(token, time.Now()); err != nil {
		t.Fatalf("token consumed by a rejected CSR: %v", err)
	}
}

// TestAgentConnectionOutlivesReadTimeout (SEC-10): the agent listener's
// ReadTimeout does not touch an upgraded WebSocket.
func TestAgentConnectionOutlivesReadTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("waits past the read timeout")
	}
	t.Cleanup(agentapi.SetReadTimeout(time.Second))
	e := newEnv(t)
	id, token := e.newToken(t, 0)
	cfg := e.pair(t, token, t.TempDir())
	startAgent(t, cfg, stubRegistry())
	waitID(t, e.l.online, "agent online")
	time.Sleep(2500 * time.Millisecond)
	select {
	case got := <-e.l.offline:
		t.Fatalf("server %d went offline within the read timeout", got)
	default:
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	var res stubProbe
	if err := e.hub.Call(ctx, id, "probe", nil, &res); err != nil || res.Hostname != "stub-host" {
		t.Fatalf("call after the read timeout: %+v %v", res, err)
	}
}

func TestAgentIPRecorded(t *testing.T) {
	for _, c := range []struct{ name, remote, want string }{
		{"address", "10.0.0.5:4711", "10.0.0.5"},
		{"loopback", "", ""}, // the test's real connection, from 127.0.0.1
		{"IPv6 loopback", "[::1]:4711", ""},
		{"mapped loopback", "[::ffff:127.0.0.1]:4711", ""},
		{"mapped", "[::ffff:10.0.0.5]:4711", "10.0.0.5"},
		{"IPv6", "[2001:DB8::0:5]:4711", "2001:db8::5"},
		{"zone", "[fe80::1%eth0]:4711", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			id, token := e.newToken(t, 0)
			cfg := e.pair(t, token, t.TempDir())
			if err := e.st.SetAgentIP(id, "10.9.9.9"); err != nil {
				t.Fatal(err)
			}
			e.remoteAddr.Store(c.remote)
			startAgent(t, cfg, stubRegistry())
			e.waitLog(t, `msg="agent connected"`)
			srv, err := e.st.GetServer(id)
			if err != nil || srv.AgentIP != c.want {
				t.Fatalf("agent_ip = %q, %v; want %q", srv.AgentIP, err, c.want)
			}
		})
	}
}

// The address is stored before the connection is attached and usable, so
// work started by the server coming online never reads the previous one.
func TestAgentIPStoredBeforeAttach(t *testing.T) {
	e := newEnv(t)
	id, token := e.newToken(t, 0)
	cfg := e.pair(t, token, t.TempDir())
	if err := e.st.SetAgentIP(id, "10.9.9.9"); err != nil {
		t.Fatal(err)
	}
	e.remoteAddr.Store("10.0.0.5:4711")
	seen := make(chan string, 1)
	e.l.onOnline = func(int64) {
		srv, err := e.st.GetServer(id)
		if err != nil {
			t.Error(err)
		}
		seen <- srv.AgentIP
	}
	startAgent(t, cfg, stubRegistry())
	select {
	case got := <-seen:
		if got != "10.0.0.5" {
			t.Fatalf("agent_ip when the server came online = %q, want 10.0.0.5", got)
		}
	case <-time.After(wait):
		t.Fatal("the server never came online")
	}
}

// A connection whose certificate was replaced after it was checked (the
// server was paired again meanwhile) does not overwrite the address.
func TestAgentIPNotFromStaleCertificate(t *testing.T) {
	e := newEnv(t)
	id, token := e.newToken(t, 0)
	cfg := e.pair(t, token, t.TempDir())
	e.remoteAddr.Store("10.0.0.5:4711")
	defer agentapi.BeforeSetAgentIP(func() {
		if err := e.st.MarkPaired(id, "newer-serial", "10.0.0.9"); err != nil {
			t.Error(err)
		}
		if err := e.st.SetAgentIP(id, "10.9.9.9"); err != nil {
			t.Error(err)
		}
	})()
	startAgent(t, cfg, stubRegistry())
	e.waitLog(t, `msg="agent disconnected: its certificate replaced while it connected, or not readable"`)
	srv, err := e.st.GetServer(id)
	if err != nil || srv.AgentIP != "10.9.9.9" {
		t.Fatalf("agent_ip = %q, %v; want the new pairing's 10.9.9.9", srv.AgentIP, err)
	}
	if out := e.logs.String(); strings.Contains(out, `msg="record agent address"`) {
		t.Errorf("an unchanged row is not an error:\n%s", out)
	}
}

// A store that cannot record the address is logged; the agent stays.
func TestAgentIPStoreErrorKeepsConnection(t *testing.T) {
	defer agentapi.SetAgentIPErr(errors.New("disk full"))()
	e := newEnv(t)
	id, token := e.newToken(t, 0)
	cfg := e.pair(t, token, t.TempDir())
	startAgent(t, cfg, stubRegistry())
	e.waitLog(t, `msg="agent connected"`)
	if out := e.logs.String(); !strings.Contains(out, `level=ERROR msg="record agent address"`) || !strings.Contains(out, "disk full") {
		t.Fatalf("store error not logged:\n%s", out)
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	var res stubProbe
	if err := e.hub.Call(ctx, id, "probe", nil, &res); err != nil || res.Hostname != "stub-host" {
		t.Fatalf("call after the store error: %+v %v", res, err)
	}
}

// waitLog waits for the panel to log a line containing sub.
func (e *testEnv) waitLog(t *testing.T, sub string) {
	t.Helper()
	deadline := time.Now().Add(wait)
	for !strings.Contains(e.logs.String(), sub) {
		if time.Now().After(deadline) {
			t.Fatalf("%s not logged:\n%s", sub, e.logs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}
