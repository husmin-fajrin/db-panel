package panel

import (
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"time"
)

// limitListener closes, right after Accept, a connection over either
// limit; IPv6 addresses count per /64.
//
// A connection counts from Accept until its first Close, whoever closes it
// (the HTTP/HTTPS split, the HTTP server, a shutdown). Loopback
// connections keep the limit per address but do not count in the total,
// so an SSH tunnel to the panel host gets in while outside clients fill
// it. The limits stop one address from taking every connection; they do
// not stop many addresses that each hold their share open (see serveUI).
func limitListener(l net.Listener, perAddr, total int) net.Listener {
	return newConnLimiter(l, perAddr, total, nil, time.Now)
}

// refusalLogEvery is how often a refusal is logged per reason; the line
// carries how many were refused since the last one.
const refusalLogEvery = time.Minute

// Refusal reasons, as logged.
const (
	refusedPerAddr = "per_address"
	refusedTotal   = "total"
)

// newConnLimiter is limitListener logging its refusals to log (nil: not
// logged) on the clock now.
func newConnLimiter(l net.Listener, perAddr, total int, log *slog.Logger, now func() time.Time) *connLimiter {
	return &connLimiter{Listener: l, perAddr: perAddr, total: total, log: log, now: now,
		byAddr: map[string]int{}, refusals: map[string]*refusalLog{}}
}

type connLimiter struct {
	net.Listener
	perAddr, total int
	log            *slog.Logger
	now            func() time.Time

	mu       sync.Mutex
	n        int // connections counted in the total (not loopback)
	byAddr   map[string]int
	refusals map[string]*refusalLog // per reason
}

// refusalLog throttles the log lines of one refusal reason.
type refusalLog struct {
	logged time.Time // when the last line was written
	count  int       // refusals since then, not logged yet
}

func (l *connLimiter) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		key, loopback := addrKey(c.RemoteAddr()), isLoopback(c.RemoteAddr())
		if !l.acquire(key, loopback) {
			c.Close()
			continue
		}
		return &limitedConn{Conn: c, l: l, key: key, loopback: loopback}, nil
	}
}

func (l *connLimiter) acquire(key string, loopback bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	reason, limit := "", 0
	switch {
	case l.byAddr[key] >= l.perAddr:
		reason, limit = refusedPerAddr, l.perAddr
	case !loopback && l.n >= l.total:
		reason, limit = refusedTotal, l.total
	}
	if reason != "" {
		l.refused(reason, key, limit)
		return false
	}
	if !loopback {
		l.n++
	}
	l.byAddr[key]++
	return true
}

// refused logs a refusal at most once per reason per refusalLogEvery,
// with the address key of the refusal that is logged and how many were
// refused since the last line. Callers hold l.mu.
func (l *connLimiter) refused(reason, key string, limit int) {
	if l.log == nil {
		return
	}
	r := l.refusals[reason]
	if r == nil {
		r = &refusalLog{}
		l.refusals[reason] = r
	}
	r.count++
	now := l.now()
	if !r.logged.IsZero() && now.Sub(r.logged) < refusalLogEvery {
		return
	}
	l.log.Warn("UI connections refused: connection limit reached", "reason", reason, "addr", key,
		"refused", r.count, "limit", limit)
	r.logged, r.count = now, 0
}

func (l *connLimiter) release(key string, loopback bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !loopback {
		l.n--
	}
	if l.byAddr[key]--; l.byAddr[key] <= 0 {
		delete(l.byAddr, key)
	}
}

// addrKey is the per-address key of a peer: its IPv4 address (an
// IPv4-mapped IPv6 address included); a loopback or link-local IPv6
// address in full, with its zone (link-local addresses on different
// links, or different hosts on one link, are not one client); any other
// IPv6 address's /64; the address as a string for anything that is not
// TCP.
func addrKey(a net.Addr) string {
	ta, ok := a.(*net.TCPAddr)
	if !ok {
		return a.String()
	}
	if ip4 := ta.IP.To4(); ip4 != nil {
		return ip4.String()
	}
	if ta.IP.IsLoopback() || ta.IP.IsLinkLocalUnicast() {
		if ta.Zone != "" {
			return ta.IP.String() + "%" + ta.Zone
		}
		return ta.IP.String()
	}
	return ta.IP.Mask(net.CIDRMask(64, 128)).String() + "/64"
}

// remoteAddrKey is addrKey of an http.Request's RemoteAddr ("ip:port",
// "[ip%zone]:port"); a RemoteAddr that is not an address and port is its
// own key.
func remoteAddrKey(remote string) string {
	ap, err := netip.ParseAddrPort(remote)
	if err != nil {
		return remote
	}
	return addrKey(net.TCPAddrFromAddrPort(ap))
}

func isLoopback(a net.Addr) bool {
	ta, ok := a.(*net.TCPAddr)
	return ok && ta.IP.IsLoopback()
}

// limitedConn gives its slot back on its first Close.
type limitedConn struct {
	net.Conn
	l        *connLimiter
	key      string
	loopback bool
	once     sync.Once
}

func (c *limitedConn) Close() error {
	c.once.Do(func() { c.l.release(c.key, c.loopback) })
	return c.Conn.Close()
}
