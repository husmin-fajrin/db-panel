package panel

import (
	"net"
	"sync"
)

// limitListener closes, right after Accept, a connection over either
// limit; IPv6 addresses count per /64.
//
// A connection counts from Accept until its first Close, whoever closes it
// (the HTTP/HTTPS split, the HTTP server, a shutdown). The limits only stop
// one address, or a flood, from taking every connection; what frees a held
// connection are the servers' timeouts (see serveUI).
func limitListener(l net.Listener, perAddr, total int) net.Listener {
	return &connLimiter{Listener: l, perAddr: perAddr, total: total, byAddr: map[string]int{}}
}

type connLimiter struct {
	net.Listener
	perAddr, total int

	mu     sync.Mutex
	n      int
	byAddr map[string]int
}

func (l *connLimiter) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		key := addrKey(c.RemoteAddr())
		if !l.acquire(key) {
			c.Close()
			continue
		}
		return &limitedConn{Conn: c, l: l, key: key}, nil
	}
}

func (l *connLimiter) acquire(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.n >= l.total || l.byAddr[key] >= l.perAddr {
		return false
	}
	l.n++
	l.byAddr[key]++
	return true
}

func (l *connLimiter) release(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.n--
	if l.byAddr[key]--; l.byAddr[key] <= 0 {
		delete(l.byAddr, key)
	}
}

// addrKey is the per-address key of a peer: its IPv4 address (an
// IPv4-mapped IPv6 address included), the /64 of an IPv6 address, or the
// address as a string for anything that is not TCP.
func addrKey(a net.Addr) string {
	ta, ok := a.(*net.TCPAddr)
	if !ok {
		return a.String()
	}
	if ip4 := ta.IP.To4(); ip4 != nil {
		return ip4.String()
	}
	return ta.IP.Mask(net.CIDRMask(64, 128)).String() + "/64"
}

// limitedConn gives its slot back on its first Close.
type limitedConn struct {
	net.Conn
	l    *connLimiter
	key  string
	once sync.Once
}

func (c *limitedConn) Close() error {
	c.once.Do(func() { c.l.release(c.key) })
	return c.Conn.Close()
}
