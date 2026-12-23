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
	return &connLimiter{Listener: l, name: "UI", perAddr: perAddr, total: total, log: log, now: now,
		byAddr: map[string]int{}, refusals: map[string]*refusalLog{}}
}

// newAgentConnLimiter limits the agents' mTLS listener. A connection counts
// only until its agent is authenticated (authenticated), so the limits bound
// connections that have proved nothing and never the number of servers.
// Addresses an agent is known at (known, and every one authenticated since)
// may hold perKnown such connections and stay outside the total, so strangers
// who fill it do not keep a paired agent out.
func newAgentConnLimiter(l net.Listener, perAddr, perKnown, total int, known []string, log *slog.Logger, now func() time.Time) *connLimiter {
	cl := newConnLimiter(l, perAddr, total, log, now)
	cl.name, cl.perKnown = "agent", perKnown
	cl.known, cl.open = map[string]bool{}, map[string]*limitedConn{}
	for _, k := range known {
		cl.known[k] = true
	}
	return cl
}

type connLimiter struct {
	net.Listener
	name           string // of the listener, in the log line
	perAddr, total int
	log            *slog.Logger
	now            func() time.Time

	mu       sync.Mutex
	n        int // connections counted in the total (not loopback)
	byAddr   map[string]int
	refusals map[string]*refusalLog // per reason

	// Of newAgentConnLimiter only (open is nil otherwise).
	perKnown int
	known    map[string]bool         // address keys of paired agents
	open     map[string]*limitedConn // by remote address: not authenticated yet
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
		lc := &limitedConn{Conn: c, l: l, key: addrKey(c.RemoteAddr()), outside: isLoopback(c.RemoteAddr())}
		if !l.acquire(lc) {
			c.Close()
			continue
		}
		return lc, nil
	}
}

func (l *connLimiter) acquire(c *limitedConn) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	perAddr := l.perAddr
	if l.known[c.key] {
		perAddr, c.outside = l.perKnown, true
	}
	reason, limit := "", 0
	switch {
	case l.byAddr[c.key] >= perAddr:
		reason, limit = refusedPerAddr, perAddr
	case !c.outside && l.n >= l.total:
		reason, limit = refusedTotal, l.total
	}
	if reason != "" {
		l.refused(reason, c.key, limit)
		return false
	}
	if !c.outside {
		l.n++
	}
	l.byAddr[c.key]++
	if l.open != nil {
		l.open[c.RemoteAddr().String()] = c
	}
	return true
}

// authenticated says a paired agent proved itself on the connection from
// remote (a request's RemoteAddr): its slot comes back now, and its address
// is known from here on.
func (l *connLimiter) authenticated(remote string) {
	l.mu.Lock()
	c := l.open[remote]
	if c != nil {
		l.known[c.key] = true
	}
	l.mu.Unlock()
	if c != nil {
		c.free()
	}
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
	l.log.Warn(l.name+" connections refused: connection limit reached", "reason", reason, "addr", key,
		"refused", r.count, "limit", limit)
	r.logged, r.count = now, 0
}

func (l *connLimiter) release(c *limitedConn) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !c.outside {
		l.n--
	}
	if l.byAddr[c.key]--; l.byAddr[c.key] <= 0 {
		delete(l.byAddr, c.key)
	}
	// The client may already have a new connection from the same port.
	if remote := c.RemoteAddr().String(); l.open[remote] == c {
		delete(l.open, remote)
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

// limitedConn gives its slot back once: on its first Close, or earlier when
// its agent is authenticated.
type limitedConn struct {
	net.Conn
	l       *connLimiter
	key     string
	outside bool // not counted in the total
	once    sync.Once
}

func (c *limitedConn) free() { c.once.Do(func() { c.l.release(c) }) }

func (c *limitedConn) Close() error {
	c.free()
	return c.Conn.Close()
}
