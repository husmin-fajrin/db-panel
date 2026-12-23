package panel

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent"
	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/probe"
)

// fakeLn hands out queued fake connections; Accept fails with
// net.ErrClosed once the queue is empty, so a test sees exactly which
// connections the limit let through.
type fakeLn struct {
	mu    sync.Mutex
	queue []*fakeConn
}

func (l *fakeLn) push(addrs ...string) []*fakeConn {
	l.mu.Lock()
	defer l.mu.Unlock()
	var cs []*fakeConn
	for _, a := range addrs {
		ap, err := net.ResolveTCPAddr("tcp", a)
		if err != nil {
			panic(err)
		}
		c := &fakeConn{remote: ap}
		l.queue = append(l.queue, c)
		cs = append(cs, c)
	}
	return cs
}

func (l *fakeLn) Accept() (net.Conn, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.queue) == 0 {
		return nil, net.ErrClosed
	}
	c := l.queue[0]
	l.queue = l.queue[1:]
	return c, nil
}

func (l *fakeLn) Close() error   { return nil }
func (l *fakeLn) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1} }

type fakeConn struct {
	net.Conn // nil: only the methods below are used
	remote   net.Addr
	mu       sync.Mutex
	closes   int
}

func (c *fakeConn) RemoteAddr() net.Addr { return c.remote }
func (c *fakeConn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closes++
	return nil
}
func (c *fakeConn) closed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closes > 0
}

// acceptAll accepts until the fake queue is empty and returns what came
// through.
func acceptAll(t *testing.T, l net.Listener) []net.Conn {
	t.Helper()
	var got []net.Conn
	for {
		c, err := l.Accept()
		if err != nil {
			return got
		}
		got = append(got, c)
	}
}

func repeatAddr(a string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = a
	}
	return out
}

// TestConnLimitPerAddr: the 65th connection from one address is closed
// right after Accept; another address still gets in; a closed connection
// (closed twice, too) frees exactly one slot.
func TestConnLimitPerAddr(t *testing.T) {
	fl := &fakeLn{}
	l := limitListener(fl, maxConnsPerAddr, maxConnsTotal)
	if maxConnsPerAddr != 64 || maxConnsTotal != 512 {
		t.Fatalf("limits = %d per address, %d total; want 64 and 512", maxConnsPerAddr, maxConnsTotal)
	}

	cs := fl.push(repeatAddr("10.0.0.1:1000", 65)...)
	other := fl.push("10.0.0.2:1000")[0]
	got := acceptAll(t, l)
	if len(got) != 65 {
		t.Fatalf("accepted %d, want 64 from 10.0.0.1 and 1 from 10.0.0.2", len(got))
	}
	for i, c := range cs[:64] {
		if c.closed() {
			t.Fatalf("connection %d from 10.0.0.1 closed, want served", i+1)
		}
	}
	if !cs[64].closed() {
		t.Fatal("65th connection from 10.0.0.1 not closed")
	}
	if other.closed() || got[64].RemoteAddr().String() != "10.0.0.2:1000" {
		t.Fatal("the connection from 10.0.0.2 was not served")
	}

	// Closing one (twice) frees one slot, not two.
	got[0].Close()
	got[0].Close()
	more := fl.push(repeatAddr("10.0.0.1:1001", 2)...)
	if n := len(acceptAll(t, l)); n != 1 {
		t.Fatalf("after one close accepted %d from 10.0.0.1, want 1", n)
	}
	if more[0].closed() || !more[1].closed() {
		t.Fatal("after one close: want the first new connection served, the second closed")
	}
}

// TestConnLimitTotal: past the total limit any address is refused, until a
// connection closes.
func TestConnLimitTotal(t *testing.T) {
	fl := &fakeLn{}
	l := limitListener(fl, 2, 5)
	var addrs []string
	for i := range 6 {
		addrs = append(addrs, fmt.Sprintf("10.0.%d.1:1000", i))
	}
	cs := fl.push(addrs...)
	got := acceptAll(t, l)
	if len(got) != 5 || !cs[5].closed() {
		t.Fatalf("accepted %d (6th closed: %v), want 5 and the 6th closed", len(got), cs[5].closed())
	}
	got[2].Close()
	if n := len(acceptAll(t, l)); n != 0 {
		t.Fatalf("accepted %d with an empty queue", n)
	}
	fl.push("10.0.9.1:1000")
	if n := len(acceptAll(t, l)); n != 1 {
		t.Fatalf("after a close accepted %d, want 1", n)
	}
}

// TestConnLimitIPv6Per64: IPv6 addresses in one /64 share the per-address
// limit (a host picks any address in its /64); an IPv4-mapped address
// counts as its IPv4 address.
func TestConnLimitIPv6Per64(t *testing.T) {
	fl := &fakeLn{}
	l := limitListener(fl, 2, 100)
	cs := fl.push(
		"[2001:db8:0:1::1]:1000",
		"[2001:db8:0:1:ffff:ffff:ffff:ffff]:1000",
		"[2001:db8:0:1:abcd::9]:1000", // same /64: refused
		"[2001:db8:0:2::1]:1000",      // next /64: served
		"10.0.0.1:1000",
		"[::ffff:10.0.0.1]:1000",
		"10.0.0.1:1001", // third from 10.0.0.1: refused
	)
	acceptAll(t, l)
	want := []bool{false, false, true, false, false, false, true}
	for i, c := range cs {
		if c.closed() != want[i] {
			t.Errorf("%s: closed = %v, want %v", c.remote, c.closed(), want[i])
		}
	}
}

// TestConnLimitServedReleases: on the panel's UI port the limit holds and
// a slot comes back on each way a connection ends: the client leaves
// before its first byte (closed by the HTTP/HTTPS split) and the client
// closes a served keep-alive connection (closed by the HTTP server).
func TestConnLimitServedReleases(t *testing.T) {
	t.Parallel()
	p := newPanel(t, testOptions(t))
	p.connsPerAddr = 4
	uiAddr, _ := startPanel(t, p)

	// Silent connections closed by the client before the first byte.
	for range 3 {
		var silent []net.Conn
		for range 4 {
			c, err := net.Dial("tcp", uiAddr)
			if err != nil {
				t.Fatal(err)
			}
			silent = append(silent, c)
		}
		for _, c := range silent {
			c.Close()
		}
	}

	// Four served keep-alive connections fill the slots of 127.0.0.1;
	// waitFor gives the closes above time to reach the server.
	var held []*tls.Conn
	waitFor(t, "4 HTTPS connections from 127.0.0.1", func() bool {
		for _, c := range held {
			c.Close()
		}
		held = held[:0]
		for range 4 {
			c, ok := servedConn(t, nil, uiAddr)
			if !ok {
				return false
			}
			held = append(held, c)
		}
		return true
	})
	if c, ok := servedConn(t, nil, uiAddr); ok {
		c.Close()
		t.Fatal("a 5th connection from 127.0.0.1 was served, want it closed")
	}
	// Another address is not affected.
	if c, ok := servedConn(t, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 2)}, uiAddr); !ok {
		t.Fatal("a connection from 127.0.0.2 was refused")
	} else {
		c.Close()
	}

	// The client closes served connections: their slots come back.
	for _, c := range held {
		c.Close()
	}
	waitFor(t, "4 HTTPS connections again after closing", func() bool {
		var cs []*tls.Conn
		defer func() {
			for _, c := range cs {
				c.Close()
			}
		}()
		for range 4 {
			c, ok := servedConn(t, nil, uiAddr)
			if !ok {
				return false
			}
			cs = append(cs, c)
		}
		return true
	})
}

// servedConn opens an HTTPS connection to addr (from local, when set),
// gets /login over it and leaves it open; ok is false when the server
// closed it instead.
func servedConn(t *testing.T, local net.Addr, addr string) (*tls.Conn, bool) {
	t.Helper()
	d := &net.Dialer{LocalAddr: local, Timeout: 5 * time.Second}
	raw, err := d.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	c := tls.Client(raw, &tls.Config{InsecureSkipVerify: true})
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := fmt.Fprint(c, "GET /login HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n"); err != nil {
		c.Close()
		return nil, false
	}
	var status [12]byte
	if _, err := io.ReadFull(c, status[:]); err != nil || string(status[:]) != "HTTP/1.1 200" {
		c.Close()
		return nil, false
	}
	c.SetDeadline(time.Time{})
	return c, true
}

// TestConnLimitLoopbackOutsideTotal: loopback connections do not count in
// the total (an SSH tunnel to the panel host always gets in once outside
// clients fill it), but keep the limit per address.
func TestConnLimitLoopbackOutsideTotal(t *testing.T) {
	fl := &fakeLn{}
	l := limitListener(fl, 2, 2)
	cs := fl.push(
		"10.0.0.1:1000", "10.0.0.2:1000",
		"10.0.0.3:1000", // over the total: refused
		"127.0.0.1:1000", "127.0.0.1:1001",
		"127.0.0.1:1002", // third from 127.0.0.1: refused
		"[::1]:1000", "[::1]:1001",
		"10.0.0.4:1000", // still over the total
	)
	acceptAll(t, l)
	want := []bool{false, false, true, false, false, true, false, false, true}
	for i, c := range cs {
		if c.closed() != want[i] {
			t.Errorf("%s (#%d): closed = %v, want %v", c.remote, i+1, c.closed(), want[i])
		}
	}
}

// TestConnLimitIPv6ZoneKeys: link-local IPv6 peers count by their full
// address and zone, not per /64, so peers on other links or other hosts
// on the link have buckets of their own.
func TestConnLimitIPv6ZoneKeys(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		same bool
	}{
		{"[fe80::1%eth0]:1", "[fe80::1%eth0]:2", true},
		{"[fe80::1%eth0]:1", "[fe80::2%eth0]:1", false},
		{"[fe80::1%eth0]:1", "[fe80::1%eth1]:1", false},
		{"[2001:db8::1]:1", "[2001:db8::2]:1", true},
	} {
		a, _ := net.ResolveTCPAddr("tcp", tc.a)
		b, _ := net.ResolveTCPAddr("tcp", tc.b)
		if a == nil || b == nil {
			// Resolving a zone needs the interface; build the address by hand.
			a, b = zoned(t, tc.a), zoned(t, tc.b)
		}
		if got := addrKey(a) == addrKey(b); got != tc.same {
			t.Errorf("%s and %s share a key: %v, want %v (keys %q, %q)", tc.a, tc.b, got, tc.same, addrKey(a), addrKey(b))
		}
	}
}

// TestRemoteAddrKeyMatchesConnKey: the agent routes' rate limit keys a
// request's RemoteAddr exactly as the connection limit keys the
// connection's address, so the two never disagree on who a client is.
func TestRemoteAddrKeyMatchesConnKey(t *testing.T) {
	for _, s := range []string{"192.0.2.1:5", "[::ffff:192.0.2.1]:5", "127.0.0.1:5", "[::1]:5",
		"[fe80::1%eth0]:5", "[fe80::1]:5", "[2001:db8:1:2::3]:5"} {
		if got, want := remoteAddrKey(s), addrKey(zoned(t, s)); got != want {
			t.Errorf("remoteAddrKey(%q) = %q, addrKey = %q", s, got, want)
		}
	}
	if got := remoteAddrKey("@"); got != "@" {
		t.Errorf("remoteAddrKey(%q) = %q", "@", got)
	}
}

// zoned parses "[ip%zone]:port" without looking the zone up.
func zoned(t *testing.T, s string) *net.TCPAddr {
	t.Helper()
	host, _, err := net.SplitHostPort(s)
	if err != nil {
		t.Fatal(err)
	}
	ip, zone, _ := strings.Cut(host, "%")
	return &net.TCPAddr{IP: net.ParseIP(ip), Zone: zone, Port: 1}
}

// syncBuf is a bytes.Buffer safe for the logger and the test.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) lines() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(s.b.String()), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			panic(err)
		}
		out = append(out, m)
	}
	return out
}

// TestConnLimitRefusalsLogged: refusals are logged at most once per
// reason per minute, with the count since the last line and the address
// key only (no port).
func TestConnLimitRefusalsLogged(t *testing.T) {
	var buf syncBuf
	now := time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC)
	fl := &fakeLn{}
	l := newConnLimiter(fl, 1, 3, slog.New(slog.NewJSONHandler(&buf, nil)), func() time.Time { return now })
	fl.push("10.0.0.1:1000", "10.0.0.1:1001", "10.0.0.1:1002", "10.0.0.2:1000", "10.0.0.3:1000",
		"10.0.0.4:1000", "10.0.0.5:1000")
	acceptAll(t, l)
	lines := buf.lines()
	if len(lines) != 2 {
		t.Fatalf("log lines = %v, want one per reason", lines)
	}
	if lines[0]["reason"] != "per_address" || lines[0]["addr"] != "10.0.0.1" || lines[0]["refused"] != 1.0 ||
		lines[1]["reason"] != "total" || lines[1]["addr"] != "10.0.0.4" || lines[1]["refused"] != 1.0 {
		t.Fatalf("log lines = %v", lines)
	}
	for _, m := range lines {
		for k, v := range m {
			if s, ok := v.(string); ok && strings.Contains(s, ":100") {
				t.Errorf("field %s = %q carries a port", k, s)
			}
		}
	}

	// Within the minute: counted, not logged; after it: one line with the
	// count since the last line (the second and third of the first batch,
	// two more, and this one).
	fl.push("10.0.0.1:2000", "10.0.0.1:2001")
	acceptAll(t, l)
	if n := len(buf.lines()); n != 2 {
		t.Fatalf("%d lines within the minute, want 2", n)
	}
	now = now.Add(time.Minute)
	fl.push("10.0.0.1:3000")
	acceptAll(t, l)
	lines = buf.lines()
	if len(lines) != 3 || lines[2]["reason"] != "per_address" || lines[2]["refused"] != 4.0 {
		t.Fatalf("after a minute: lines = %v, want a third with refused=4", lines)
	}
}

// TestConnLimitConcurrent: accepts and closes from many goroutines leave
// the counts at zero (run with -race).
func TestConnLimitConcurrent(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cl := newConnLimiter(ln, 8, 16, nil, time.Now)
	defer cl.Close()
	var served sync.WaitGroup
	go func() {
		for {
			c, err := cl.Accept()
			if err != nil {
				return
			}
			served.Add(1)
			go func() {
				defer served.Done()
				c.Read(make([]byte, 1)) // until the client closes
				var wg sync.WaitGroup
				for range 3 { // closed from several goroutines at once
					wg.Go(func() { c.Close() })
				}
				wg.Wait()
			}()
		}
	}()
	var clients sync.WaitGroup
	for range 16 {
		clients.Go(func() {
			for range 20 {
				c, err := net.Dial("tcp", ln.Addr().String())
				if err != nil {
					t.Error(err)
					return
				}
				c.Close()
			}
		})
	}
	clients.Wait()
	waitFor(t, "every connection released", func() bool {
		cl.mu.Lock()
		defer cl.mu.Unlock()
		return cl.n == 0 && len(cl.byAddr) == 0
	})
	served.Wait()
}

// TestAgentConnLimit: on the agents' listener a connection holds a slot only
// until its agent is authenticated; strangers over a limit are refused, and
// who fills the total keeps no paired agent out.
func TestAgentConnLimit(t *testing.T) {
	fl := &fakeLn{}
	l := newAgentConnLimiter(fl, 2, 3, 4, []string{"10.0.0.9"}, nil, time.Now)

	// Many servers behind one address: each authenticated one frees its slot.
	for i := range 40 {
		addr := fmt.Sprintf("10.0.0.1:%d", 1000+i)
		c := fl.push(addr)[0]
		if acceptAll(t, l); c.closed() {
			t.Fatalf("agent %d behind one address was refused", i+1)
		}
		l.authenticated(addr)
	}
	if l.n != 0 || len(l.byAddr) != 0 || len(l.open) != 0 {
		t.Fatalf("after authentication: total %d, byAddr %v, open %d; want none counted", l.n, l.byAddr, len(l.open))
	}

	// Strangers fill the total; one address holds at most two.
	var strangers []string
	for i := range 3 {
		strangers = append(strangers, repeatAddr(fmt.Sprintf("192.0.2.%d:1000", i+1), 3)...)
	}
	cs := fl.push(strangers...)
	for i := range cs {
		cs[i].remote.(*net.TCPAddr).Port += i
	}
	acceptAll(t, l)
	want := []bool{false, false, true, false, false, true, true, true, true}
	for i, c := range cs {
		if c.closed() != want[i] {
			t.Errorf("stranger %s (#%d): closed = %v, want %v", c.remote, i+1, c.closed(), want[i])
		}
	}
	// A stored address and one learned above still get in, up to their limit.
	for _, ip := range []string{"10.0.0.9", "10.0.0.1"} {
		cs := fl.push(ip+":2000", ip+":2001", ip+":2002", ip+":2003")
		acceptAll(t, l)
		for i, c := range cs {
			if c.closed() != (i == 3) {
				t.Errorf("paired address %s #%d: closed = %v", ip, i+1, c.closed())
			}
		}
	}
	if l.n != 4 {
		t.Errorf("total = %d, want the 4 strangers", l.n)
	}
}

// TestAgentConnLimitUnknownRemote: a report for a connection that is gone, or
// never was, frees nothing.
func TestAgentConnLimitUnknownRemote(t *testing.T) {
	fl := &fakeLn{}
	l := newAgentConnLimiter(fl, 2, 3, 4, nil, nil, time.Now)
	fl.push("192.0.2.1:1000")
	got := acceptAll(t, l)
	l.authenticated("192.0.2.1:9999")
	if l.n != 1 || len(l.known) != 0 {
		t.Fatalf("total %d, known %v; want 1 and none", l.n, l.known)
	}
	got[0].Close()
	l.authenticated("192.0.2.1:1000")
	if l.n != 0 || len(l.known) != 0 {
		t.Fatalf("after the close: total %d, known %v; want 0 and none", l.n, l.known)
	}
}

// TestAgentListenerLimitsConnections: the running panel refuses the
// connection over the limit on the agents' port and serves the ones under it.
func TestAgentListenerLimitsConnections(t *testing.T) {
	t.Parallel()
	p := newPanel(t, testOptions(t))
	p.agentConnsPerAddr = 2
	startPanel(t, p)
	dial := func() net.Conn {
		c, err := net.Dial("tcp", p.AgentListenAddr())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	closed := func(c net.Conn) bool {
		c.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		_, err := c.Read(make([]byte, 1))
		var ne net.Error
		return !(errors.As(err, &ne) && ne.Timeout())
	}
	a, b, over := dial(), dial(), dial()
	if closed(a) || closed(b) {
		t.Fatal("a connection under the limit was closed")
	}
	if !closed(over) {
		t.Fatal("the connection over the limit was not closed")
	}
}

// TestAgentLimitLetsPairedAgentsIn: with one unproved connection allowed per
// address, three paired agents behind the same address are all connected at
// once, beside a stranger that holds its connection open.
func TestAgentLimitLetsPairedAgentsIn(t *testing.T) {
	t.Parallel()
	p := newPanel(t, testOptions(t))
	p.agentConnsPerAddr = 1
	startPanel(t, p)
	ctx, cancel := context.WithCancel(context.Background())
	var agents sync.WaitGroup
	t.Cleanup(func() {
		cancel()
		agents.Wait()
	})
	for i := range 3 {
		srv, err := p.Store.CreateServer(fmt.Sprintf("remote-%d", i+1))
		if err != nil {
			t.Fatal(err)
		}
		tok, err := p.Store.CreatePairToken(srv.ID, time.Now(), time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := agent.Pair(ctx, p.PublicURL(), tok.Token, t.TempDir(), nil, agent.PairOptions{WebPin: p.certInfo().Pin})
		if err != nil {
			t.Fatalf("Pair: %v", err)
		}
		reg := commands.NewRegistry()
		probe.Register(reg, probe.RealSystem(), "remote-test")
		agents.Go(func() { agent.New(cfg, reg, slog.New(slog.DiscardHandler)).Run(ctx) })
		waitFor(t, srv.Name+" to connect", func() bool { return p.Hub.IsOnline(srv.ID) })
		if i == 0 {
			c, err := net.Dial("tcp", p.AgentListenAddr())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { c.Close() })
		}
	}
	for _, id := range []int64{2, 3, 4} {
		if !p.Hub.IsOnline(id) {
			t.Errorf("agent %d is not connected any more", id)
		}
	}
}
