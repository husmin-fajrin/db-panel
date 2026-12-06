package panel

import (
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"sync"
	"testing"
	"time"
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
