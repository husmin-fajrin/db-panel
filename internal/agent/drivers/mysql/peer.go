package mysql

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	drv "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// peerTimeout bounds one ReadPeer or ProbePeer.
const peerTimeout = 5 * time.Second

// PeerState is what ReadPeer read from another server: its read-only
// state, gtid_executed and server_uuid. Reachable is false when the
// server could not be reached, refused the login or did not answer the
// query; Err then says why (never with the password).
type PeerState struct {
	Reachable               bool
	SuperReadOnly, ReadOnly bool
	GTIDExecuted            string
	ServerUUID              string
	Err                     string
	// OtherServer: not Reachable because the server that answered is not
	// the one the promote lock recorded (candidateAtLock); Err says so.
	OtherServer bool
	// SignHeld: the sign ReadPeerSign was asked about is held on the
	// peer (IS_USED_LOCK not NULL); SignHolder is the holder's
	// connection id. Never set by ReadPeer.
	SignHeld   bool
	SignHolder uint64
}

// readPeer and probePeer are ReadPeer and ProbePeer; tests replace them.
var (
	readPeer     = ReadPeer
	readPeerSign = ReadPeerSign
	probePeer    = ProbePeer
)

// ReadPeer logs in to c's server and reads @@global.super_read_only,
// read_only, gtid_executed and server_uuid, which need no privilege, all
// within timeout. With c.Verify the server's certificate is verified
// against c.SSLCA (chain and host name); otherwise TLS is still required,
// without verification (as the replication channel's SOURCE_SSL=1): a
// server, or someone in between, that offers no TLS is refused rather
// than read in the clear.
func ReadPeer(ctx context.Context, c proto.PeerCred, timeout time.Duration) PeerState {
	return readPeerWith(ctx, c, timeout, "")
}

// readPeerWith is ReadPeer; with a sign it reads IS_USED_LOCK(sign) first.
func readPeerWith(ctx context.Context, c proto.PeerCred, timeout time.Duration, sign string) PeerState {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	fail := func(err error) PeerState {
		// The driver's error carries the server's own text: bounded, as
		// it goes to the logs and into the kept event (SA-10).
		return PeerState{Err: cutText(fmt.Sprintf("%s: %v", net.JoinHostPort(c.Host, strconv.Itoa(c.Port)), err), maxPeerErr)}
	}
	cfg := drv.NewConfig()
	cfg.User, cfg.Passwd = c.User, c.Password
	cfg.Net, cfg.Addr = "tcp", net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
	cfg.Timeout, cfg.ReadTimeout, cfg.WriteTimeout = timeout, timeout, timeout
	// What a peer can send is bounded too (a squatter at a recorded
	// address could stream for the whole timeout).
	cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := (&net.Dialer{Timeout: timeout}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &limitedConn{Conn: conn, left: maxPeerAnswer}, nil
	}
	tagAgent(cfg)
	if c.Verify {
		pem, err := os.ReadFile(c.SSLCA)
		if err != nil {
			return fail(fmt.Errorf("baca berkas CA: %w", err))
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return fail(fmt.Errorf("berkas CA %s tidak berisi sertifikat", c.SSLCA))
		}
		name := c.Host
		if c.ServerName != "" {
			name = c.ServerName
		}
		cfg.TLS = &tls.Config{RootCAs: pool, ServerName: name, MinVersion: tls.VersionTLS12}
	} else {
		cfg.TLSConfig = "skip-verify"
	}
	conn, err := drv.NewConnector(cfg)
	if err != nil {
		return fail(err)
	}
	db := sql.OpenDB(conn)
	defer db.Close()
	db.SetMaxOpenConns(1)
	// One connection for every statement: a sign read on one session and
	// flags read on another would not be read in order.
	pc, err := db.Conn(ctx)
	if err != nil {
		return fail(err)
	}
	defer pc.Close()
	var st PeerState
	readSign := func() error {
		if sign == "" {
			return nil
		}
		var holder sql.NullInt64
		if err := pc.QueryRowContext(ctx, "SELECT IS_USED_LOCK(?)", sign).Scan(&holder); err != nil {
			return err
		}
		if holder.Valid {
			st.SignHeld, st.SignHolder = true, uint64(holder.Int64)
		}
		return nil
	}
	readFlags := func() error {
		return pc.QueryRowContext(ctx, `SELECT @@global.super_read_only, @@global.read_only,
		@@global.gtid_executed, @@global.server_uuid`).Scan(&st.SuperReadOnly, &st.ReadOnly, &st.GTIDExecuted, &st.ServerUUID)
	}
	first, second := readSign, readFlags
	if peerFlagsFirst {
		first, second = readFlags, readSign
	}
	if err := first(); err != nil {
		return fail(err)
	}
	if peerBetween != nil {
		peerBetween()
	}
	if err := second(); err != nil {
		return fail(err)
	}
	st.Reachable = true
	return st
}

// peerFlagsFirst and peerBetween are seams of ReadPeerSign for tests:
// peerBetween runs between the statement that reads the sign and the one
// that reads the flags; peerFlagsFirst reverses the two (the mutation
// that shows a test depends on the order). Never set outside tests.
var (
	peerFlagsFirst bool
	peerBetween    func()
)

// ReadPeerSign is ReadPeer that first reads IS_USED_LOCK(sign) as a
// statement of its own, then the flags and the GTID set, on the same
// connection.
//
// The order is the point: whatever the peer does with its sign after
// the first statement, the flags read next are not older than the sign
// read (a peer holding the sign when it was read has not yet opened what
// it is about to open; one that is read free has finished or not begun).
// It is the only function that reads another server's sign.
func ReadPeerSign(ctx context.Context, c proto.PeerCred, timeout time.Duration, sign string) PeerState {
	return readPeerWith(ctx, c, timeout, sign)
}

// maxPeerAnswer bounds what one ReadPeer reads from the peer (TLS
// included); maxPeerErr bounds its error text.
const (
	maxPeerAnswer = 256 << 10
	maxPeerErr    = 300
)

// limitedConn fails a read once left bytes were read.
type limitedConn struct {
	net.Conn
	left int
}

func (c *limitedConn) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, fmt.Errorf("jawaban server lebih dari %d KiB; berhenti dibaca", maxPeerAnswer>>10)
	}
	if len(p) > c.left {
		p = p[:c.left]
	}
	n, err := c.Conn.Read(p)
	c.left -= n
	return n, err
}

// cutText is s cut to at most n bytes on a rune boundary, marked.
func cutText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	const mark = " …(dipotong)"
	cut := n - len(mark)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + mark
}

// mysqlProtocolV10 is the first payload byte of a MySQL server greeting;
// mysqlErrPacket starts the error packet a server sends instead when it
// refuses the connection (too many connections, blocked host).
const (
	mysqlProtocolV10 = 0x0a
	mysqlErrPacket   = 0xff
)

// ProbePeer connects to host:port and reads the first packet the server
// sends, without logging in, within timeout. A MySQL greeting (protocol
// 10), or the error packet a MySQL server sends when it refuses the
// connection, means a MySQL server answered: nil. Anything else, or no
// packet in time, is an error.
func ProbePeer(ctx context.Context, host string, port int, timeout time.Duration) error {
	return probeGreeting(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)), timeout)
}

// probeGreeting is ProbePeer over network ("tcp" or "unix") to addr.
func probeGreeting(ctx context.Context, network, addr string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		conn.SetDeadline(dl)
	}
	stop := context.AfterFunc(ctx, func() { conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	// Header: 3-byte little-endian payload length, sequence id; then the
	// payload's first byte.
	var b [5]byte
	if _, err := io.ReadFull(conn, b[:]); err != nil {
		return fmt.Errorf("%s: salam MySQL tidak diterima: %w", addr, err)
	}
	n := uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16
	if n == 0 || b[3] != 0 || (b[4] != mysqlProtocolV10 && b[4] != mysqlErrPacket) {
		return fmt.Errorf("%s: yang menjawab bukan server MySQL", addr)
	}
	return nil
}

// validatePeer checks a peer account taken from the panel; what names the
// peer (host, port, user, CA path) passes the same rules as a replication
// source. The password is never part of an error.
func validatePeer(c *proto.PeerCred, what string) error {
	c.Host, c.User = strings.TrimSpace(c.Host), strings.TrimSpace(c.User)
	bad := func(format string, args ...any) error {
		return &commands.ParamError{Msg: what + " " + fmt.Sprintf(format, args...)}
	}
	switch {
	case !sourceHostRe.MatchString(c.Host), strings.Contains(c.Host, ":") && net.ParseIP(c.Host) == nil:
		return bad("alamat tidak valid: %q", c.Host)
	case c.Port < 1 || c.Port > 65535:
		return bad("port harus antara 1 dan 65535")
	case !userNameRe.MatchString(c.User):
		return bad("nama user tidak valid: %q", c.User)
	case c.Password == "":
		return bad("password wajib diisi")
	case strings.ContainsFunc(c.Password, unicode.IsControl), utf8.RuneCountInString(c.Password) > maxSourcePasswordLen:
		return bad("password tidak valid")
	}
	if err := validateVerify(c.Verify, true, &c.SSLCA); err != nil {
		var pe *commands.ParamError
		if errors.As(err, &pe) {
			return bad("%s", pe.Msg)
		}
		return err
	}
	return nil
}

// peerKey is the host:port a peer is named by in the lock and the pins.
func peerKey(c proto.PeerCred) string { return net.JoinHostPort(c.Host, strconv.Itoa(c.Port)) }

// gtidHasUUID reports whether the GTID set holds at least one transaction
// of uuid (any interval, any tag). It is computed here in Go rather than
// with GTID_SUBTRACT on this server, so that it needs no connection: an
// entry is "uuid:..." with at least one part after the UUID.
func gtidHasUUID(set, uuid string) bool {
	for _, entry := range strings.Split(set, ",") {
		u, rest, ok := strings.Cut(strings.TrimSpace(entry), ":")
		if ok && rest != "" && strings.EqualFold(u, uuid) {
			return true
		}
	}
	return false
}
