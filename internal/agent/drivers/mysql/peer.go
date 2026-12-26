package mysql

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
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
	// Answered: a MySQL greeting or a MySQL error packet came back (spec
	// 12, U-D5): the server is there and refused the login, the TLS or a
	// read. A refused connection, a timeout or a peer that is not MySQL is
	// not; an error that cannot be classified counts as answered. Cause
	// says why, in words for the operator and never with a credential.
	Answered bool
	Cause    string
	// ErrNumber is the MySQL error number of an Answered failure (0: not an
	// error packet); CertRefused is a certificate that was not accepted.
	ErrNumber   uint16
	CertRefused bool
	// Silent: the server was dialled and nothing answered at the network
	// level (timeout, refused or unreachable connection, a connection
	// dropped before any MySQL greeting). A read that never dialled, or
	// failed for a local reason, is not Silent: its outcome is unknown.
	// Refused: the silence is a refused connection.
	Silent  bool
	Refused bool
	// OtherServer: not Reachable because the server that answered is not
	// the one the promote lock recorded (candidateAtLock); Err says so.
	OtherServer bool
	// SignHeld: the sign ReadPeerSign was asked about is held on the
	// peer (IS_USED_LOCK not NULL); SignHolder is the holder's
	// connection id. Never set by ReadPeer.
	SignHeld   bool
	SignHolder uint64

	// Set by readPeerMarked only, all on the one connection the flags came
	// from. MarkerA and MarkerC are the marker read before and after the
	// flags; MarkerUser is CURRENT_USER() as read; InitFile is
	// @@global.init_file ("" when NULL); BootEpoch is UNIX_TIMESTAMP() minus
	// Uptime. MarkerErr non-nil: the marker or the start time could not be
	// read, which is never the same as an absent marker (markerReadable).
	MarkerA, MarkerC promoteMarker
	MarkerUser       string
	InitFile         string
	BootEpoch        int64
	MarkerErr        error

	// Set by readMarkedOn only when MarkerA is a -u marker: the lease lock
	// dbp-sewa-<MarkerA.Nonce>, read right after the first marker read and
	// before the flags, on the same connection. LeaseRead: both statements
	// answered; LeaseFree: IS_FREE_LOCK answered 1 (NULL, an error or no
	// answer is never free); LeaseHolder: the connection id IS_USED_LOCK
	// named, 0 when none.
	LeaseRead   bool
	LeaseFree   bool
	LeaseHolder uint64
}

// readPeer and probePeer are ReadPeer and ProbePeer; tests replace them.
var (
	readPeer         = ReadPeer
	readPeerSign     = ReadPeerSign
	readPeerMarkedFn = readPeerMarked
	probePeer        = ProbePeer
)

// ReadPeer logs in to c's server and reads @@global.super_read_only,
// read_only, gtid_executed and server_uuid, which need no privilege, all
// within timeout. The server's certificate is verified against c.SSLCA
// (chain and the address dialled); a c that does not ask for that is
// refused before anything is dialled.
func ReadPeer(ctx context.Context, c proto.PeerCred, timeout time.Duration) PeerState {
	return readPeerWith(ctx, c, timeout, "")
}

// readPeerWith is ReadPeer; with a sign it reads IS_USED_LOCK(sign) first.
func readPeerWith(ctx context.Context, c proto.PeerCred, timeout time.Duration, sign string) PeerState {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	wire := &peerWire{}
	fail := func(err error) PeerState { return peerFail(c, err, wire) }
	pc, db, err := openPeerConnWire(ctx, c, timeout, wire)
	if err != nil {
		return fail(err)
	}
	defer db.Close()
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

// openPeerConn logs in to c's server (verified, see ReadPeer) and
// returns the one connection every statement of a peer read runs on, and the
// pool that holds it; the caller closes both. ctx bounds the login.
func openPeerConn(ctx context.Context, c proto.PeerCred, timeout time.Duration) (*sql.Conn, *sql.DB, error) {
	return openPeerConnWire(ctx, c, timeout, &peerWire{})
}

// openPeerConnWire is openPeerConn that notes in wire what the connection
// showed (the address dialled, the server's first packet).
func openPeerConnWire(ctx context.Context, c proto.PeerCred, timeout time.Duration, wire *peerWire) (*sql.Conn, *sql.DB, error) {
	return openPeerConnSecured(ctx, c, timeout, wire, func(cfg *drv.Config) error {
		if refuseUnverified("baca server", c.Verify, c.SSLCA) != nil {
			return errUnverifiedPeerRead
		}
		// The path is the panel's (AG2-3): never os.ReadFile on it.
		pem, err := readCAFile(c.SSLCA)
		if err != nil {
			return err
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return errors.New("berkas CA tidak berisi sertifikat")
		}
		verifyPeerTLS(cfg, pool, wire)
		return nil
	})
}

// verifyPeerTLS makes cfg require TLS with a certificate of pool that
// identifies the address dialled, as wire notes it.
func verifyPeerTLS(cfg *drv.Config, pool *x509.CertPool, wire *peerWire) {
	// The peer is identified by the address dialled, not by the name it
	// is listed under (peerIdentity). InsecureSkipVerify only switches
	// off the library's name-bound check; VerifyConnection does the
	// whole verification, and its error fails the handshake.
	cfg.TLS = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12,
		InsecureSkipVerify: true, VerifyConnection: peerIdentity(pool, wire)}
}

// openPeerConnSecured is openPeerConnWire with the TLS rule set by secure.
func openPeerConnSecured(ctx context.Context, c proto.PeerCred, timeout time.Duration, wire *peerWire, secure func(*drv.Config) error) (*sql.Conn, *sql.DB, error) {
	cfg := drv.NewConfig()
	cfg.User, cfg.Passwd = c.User, c.Password
	cfg.Net, cfg.Addr = "tcp", net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
	cfg.Timeout, cfg.ReadTimeout, cfg.WriteTimeout = timeout, timeout, timeout
	// What a peer can send is bounded too (a squatter at a recorded
	// address could stream for the whole timeout).
	cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		wire.setDialed()
		conn, err := (&net.Dialer{Timeout: timeout}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		wire.setRemote(conn.RemoteAddr())
		wire.setLocal(conn.LocalAddr())
		return &limitedConn{Conn: conn, left: maxPeerAnswer, wire: wire}, nil
	}
	tagAgent(cfg)
	if err := secure(cfg); err != nil {
		return nil, nil, err
	}
	conn, err := drv.NewConnector(cfg)
	if err != nil {
		return nil, nil, err
	}
	db := sql.OpenDB(safeConnector{conn})
	db.SetMaxOpenConns(1)
	// One connection for every statement: a sign read on one session and
	// flags read on another would not be read in order.
	pc, err := db.Conn(ctx)
	if err != nil {
		db.Close()
		return nil, nil, err
	}
	return pc, db, nil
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

// readPeerMarked is ReadPeerSign that also reads the old master's promote
// lock marker (spec 5.2), on the one connection the flags come from, so that
// the marker, flags, GTID set, init_file and start time all describe one
// server at one moment. Order on that connection: the session settings that
// make SHOW GRANTS print backtick quotes (U-AG1-1), the sign (when sign is
// not empty), the marker (a), then flags, GTID set, init_file,
// UNIX_TIMESTAMP() and Uptime, then the marker again (c). One timeout bounds
// the whole read; the connection is discarded afterwards so the session
// settings go nowhere.
//
// A marker that cannot be read leaves the state reachable (its flags are
// real) with MarkerErr set; markerReadable turns that into the refusal.
func readPeerMarked(ctx context.Context, c proto.PeerCred, timeout time.Duration, sign string) PeerState {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	fail := func(err error) PeerState {
		return PeerState{Err: cutText(fmt.Sprintf("%s: %v", net.JoinHostPort(c.Host, strconv.Itoa(c.Port)), err), maxPeerErr)}
	}
	pc, db, err := openPeerConn(ctx, c, timeout)
	if err != nil {
		return fail(err)
	}
	defer db.Close()
	defer discardConn(pc)
	st, err := readMarkedOn(ctx, pc, sign)
	if err != nil {
		return fail(err)
	}
	return st
}

// The causes markerReadable gives (spec 5.2, P307).
var (
	errMarkerMany   = errors.New("lebih dari satu tanda")
	errMarkerBroken = errors.New("tanda rusak")
	errMarkerDiffer = errors.New("dua pembacaan berbeda")
	errBootUnread   = errors.New("waktu nyala MySQL tidak bisa dibaca")
)

// readMarkedOn is the marked read on pc, which must be one dedicated
// connection. An error is a failure of the sign or of the flags: the state
// is then not trustworthy at all. A failure of the marker or the start time
// is MarkerErr.
func readMarkedOn(ctx context.Context, pc *sql.Conn, sign string) (PeerState, error) {
	var st PeerState
	setErr := setReadQuoting(ctx, pc)
	if setErr != nil {
		// A server that squats the address may answer with any length.
		st.MarkerErr = errors.New(cutText(setErr.Error(), maxPeerErr))
	}
	if sign != "" {
		var holder sql.NullInt64
		if err := pc.QueryRowContext(ctx, "SELECT IS_USED_LOCK(?)", sign).Scan(&holder); err != nil {
			return PeerState{}, err
		}
		if holder.Valid {
			st.SignHeld, st.SignHolder = true, uint64(holder.Int64)
		}
	}
	if setErr == nil {
		if st.MarkerUser, st.MarkerA, st.MarkerErr = readConnMarker(ctx, pc); st.MarkerErr != nil {
			st.MarkerUser = ""
		}
	}
	if st.MarkerErr == nil && st.MarkerA.Kind == markerLock && st.MarkerA.Lease {
		// The lease is read after the first marker and before the flags:
		// a lease read free is older than every flag read below. An
		// answer that is NULL or an error is "not free" (U-D16).
		lease := leaseLockName(st.MarkerA.Nonce)
		free, ferr := lockFree(ctx, pc, lease)
		holder, held, herr := lockHolder(ctx, pc, lease)
		st.LeaseRead = ferr == nil && herr == nil
		st.LeaseFree = ferr == nil && free && herr == nil && !held
		if held {
			st.LeaseHolder = holder
		}
	}
	var initFile sql.NullString
	if err := pc.QueryRowContext(ctx, `SELECT @@global.super_read_only, @@global.read_only,
		@@global.gtid_executed, @@global.server_uuid, @@global.init_file`).Scan(
		&st.SuperReadOnly, &st.ReadOnly, &st.GTIDExecuted, &st.ServerUUID, &initFile); err != nil {
		return PeerState{}, err
	}
	st.InitFile = initFile.String
	boot, err := readBootEpoch(ctx, pc)
	if err != nil {
		if st.MarkerErr == nil {
			st.MarkerErr = errBootUnread
		}
	} else {
		st.BootEpoch = boot
	}
	if st.MarkerErr == nil {
		var user string
		user, st.MarkerC, st.MarkerErr = readConnMarker(ctx, pc)
		if st.MarkerErr == nil && user != st.MarkerUser {
			st.MarkerErr = errMarkerDiffer
		}
	}
	st.Reachable = true
	return st, nil
}

// readConnMarker is CURRENT_USER() and the marker in that account's grants,
// on pc, which has had setReadQuoting. Every failure is an error: two markers
// and a name that matches no form are told apart, an absent marker is not an
// error.
func readConnMarker(ctx context.Context, pc *sql.Conn) (string, promoteMarker, error) {
	var user string
	if err := pc.QueryRowContext(ctx, "SELECT CURRENT_USER()").Scan(&user); err != nil {
		return "", promoteMarker{}, fmt.Errorf("baca CURRENT_USER(): %s", cutText(err.Error(), maxPeerErr))
	}
	rows, err := pc.QueryContext(ctx, "SHOW GRANTS FOR CURRENT_USER()")
	if err != nil {
		return "", promoteMarker{}, fmt.Errorf("SHOW GRANTS: %s", cutText(err.Error(), maxPeerErr))
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var l string
		if err := rows.Scan(&l); err != nil {
			return "", promoteMarker{}, fmt.Errorf("SHOW GRANTS: %s", cutText(err.Error(), maxPeerErr))
		}
		lines = append(lines, l)
	}
	if err := rows.Err(); err != nil {
		return "", promoteMarker{}, fmt.Errorf("SHOW GRANTS: %s", cutText(err.Error(), maxPeerErr))
	}
	m, err := parseMarkerGrants(lines)
	if err != nil {
		if len(markerSchemas(lines)) > 1 {
			return "", promoteMarker{}, errMarkerMany
		}
		return "", promoteMarker{}, errMarkerBroken
	}
	return user, m, nil
}

// markerReadable is the marker a marked read found, or the reason it cannot
// be trusted: an unreached peer, a failed read, a read with an account other
// than dbpanel_cek, or two readings (a) and (c) that differ. An absent
// marker is a marker (Kind markerAbsent) and no error; nothing unreadable
// ever comes back as that.
//
// A -u marker (the lease form) is refused as a broken one, which is how an
// agent without the lease rules reads it (spec 6.1, 6.6): nothing writes it
// yet and every rule of the candidate reads through here. The claim rules
// (Task 8) read through markerReadableAny.
func (st PeerState) markerReadable() (promoteMarker, error) {
	m, err := st.markerReadableAny()
	if err == nil && m.Lease {
		return promoteMarker{}, errMarkerBroken
	}
	return m, err
}

// markerReadableAny is markerReadable that accepts the -u form.
func (st PeerState) markerReadableAny() (promoteMarker, error) {
	switch {
	case !st.Reachable:
		return promoteMarker{}, errors.New(cutText(st.Err, maxPeerErr))
	case st.MarkerErr != nil:
		return promoteMarker{}, st.MarkerErr
	}
	if name, _, ok := strings.Cut(st.MarkerUser, "@"); !ok || name != checkUserName {
		return promoteMarker{}, fmt.Errorf("dibaca dengan akun %s, bukan dbpanel_cek", st.MarkerUser)
	}
	if st.MarkerA != st.MarkerC {
		return promoteMarker{}, errMarkerDiffer
	}
	return st.MarkerA, nil
}

// startLockInitFile reports whether init_file names the start lock file.
func startLockInitFile(initFile string) bool {
	return initFile != "" && filepath.Base(initFile) == StartLockFile
}

// textSourceVerifyRequired is P529: a command that carries credentials to
// the replication source was not asked to verify its certificate.
const textSourceVerifyRequired = "perintah %s ditolak: sertifikat MySQL server sumber wajib diperiksa, dan permintaan ini tidak memintanya; tidak ada yang diubah. Perbarui panel ke versi yang sama dengan agent ini, lalu ulangi"

// refuseUnverified is P529 for cmd unless the request asks for the server's
// certificate to be verified and names the CA file to verify it against.
func refuseUnverified(cmd string, verify bool, ca string) error {
	if !verify || ca == "" {
		return &commands.ParamError{Msg: fmt.Sprintf(textSourceVerifyRequired, cmd)}
	}
	return nil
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
	wire *peerWire
}

func (c *limitedConn) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, fmt.Errorf("jawaban server lebih dari %d KiB; berhenti dibaca", maxPeerAnswer>>10)
	}
	if len(p) > c.left {
		p = p[:c.left]
	}
	n, err := c.Conn.Read(p)
	if c.wire != nil {
		c.wire.note(p[:n])
	}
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

// validatePeer checks a peer account that cmd takes from the panel: the
// account itself (validatePeerAccount), and that its server's certificate
// is to be verified against a CA file. what names the peer in a refusal.
func validatePeer(c *proto.PeerCred, cmd, what string) error {
	if err := validatePeerAccount(c, what); err != nil {
		return err
	}
	if err := refuseUnverified(cmd, c.Verify, c.SSLCA); err != nil {
		return err
	}
	if err := validateVerify(true, &c.SSLCA); err != nil {
		var pe *commands.ParamError
		if errors.As(err, &pe) {
			return &commands.ParamError{Msg: what + " " + pe.Msg}
		}
		return err
	}
	return nil
}

// validatePeerAccount checks host, port, user and password of a peer, which
// pass the same rules as a replication source. The password is never part
// of an error. Alone it is for mysql.testSourceLogin, whose CA travels in
// the request.
func validatePeerAccount(c *proto.PeerCred, what string) error {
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

// errUnverifiedPeerRead is a peer read that does not ask for verification,
// refused before anything is dialled. Every command refuses such an account
// itself (refuseUnverified), so this is a caller's mistake: it has P529's
// first sentence and no exit of the operator's.
var errUnverifiedPeerRead = errors.New("perintah baca server ditolak: sertifikat MySQL server sumber wajib diperiksa, " +
	"dan permintaan ini tidak memintanya; tidak ada yang diubah. Ini galat internal agent: server itu tidak dihubungi")

// answeredError reports whether err, from a peer read, is an answer from a
// MySQL server (spec 12, U-D5). An error packet is one (1045, 1044, 2061 and
// the rest), and so is a TLS failure after the greeting. A refused or
// unreachable connection, a name that does not resolve, a timeout (also in
// the middle of a TLS handshake), a connection that closes before a greeting
// and a peer that does not speak MySQL are not, and neither is a read that
// was never dialled (errUnverifiedPeerRead). An error that none of these
// names counts as an answer: a planned promote then refuses (P405), the
// master stays writable, and nothing is lost.
func answeredError(err error) bool {
	if err == nil {
		return true
	}
	var me *drv.MySQLError
	if errors.As(err, &me) {
		return true
	}
	if errors.Is(err, errUnverifiedPeerRead) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return false
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return false
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return false
	}
	var oe *net.OpError
	if errors.As(err, &oe) && oe.Op == "dial" {
		return false
	}
	for _, no := range []error{syscall.ECONNREFUSED, syscall.EHOSTUNREACH, syscall.ENETUNREACH,
		drv.ErrInvalidConn, driver.ErrBadConn, drv.ErrMalformPkt, drv.ErrOldProtocol} {
		if errors.Is(err, no) {
			return false
		}
	}
	return true
}

// silentError reports whether err, of a connection that was attempted and
// not answered, is the network's silence: a timeout, a refused or
// unreachable peer, or a connection dropped. Anything else (no file
// descriptor, no local address, a local firewall's refusal) says nothing
// about the peer.
func silentError(err error) bool {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	for _, yes := range []error{context.DeadlineExceeded, syscall.ECONNREFUSED, syscall.EHOSTUNREACH, syscall.ENETUNREACH,
		syscall.EHOSTDOWN, syscall.ENETDOWN, syscall.ECONNRESET, syscall.ECONNABORTED, syscall.EPIPE, io.EOF, io.ErrUnexpectedEOF,
		drv.ErrInvalidConn, driver.ErrBadConn, drv.ErrMalformPkt, drv.ErrOldProtocol} {
		if errors.Is(err, yes) {
			return true
		}
	}
	return false
}

// peerFail is the state of a peer read that failed with err at c: Err for
// the logs, and, when the server answered, Answered and the cause P405 shows.
// A peer that sent a MySQL greeting (or error packet) has answered, whatever
// failed after it (login, TLS, a timeout, a lost connection, a read); one
// whose first packet is something else is not MySQL; with no packet seen the
// error decides (answeredError, the U-D5 table). The cause (without the
// host:port, which the caller adds) is the error number for an error packet,
// a fixed phrase for a certificate or TLS failure (what a peer's certificate
// says is never printed), else the cut error text of the driver or the
// network: never an account, a host or a password.
func peerFail(c proto.PeerCred, err error, wire *peerWire) PeerState {
	// The driver's error carries the server's own text: bounded, as
	// it goes to the logs and into the kept event (SA-10).
	st := PeerState{Err: cutText(fmt.Sprintf("%s: %v", net.JoinHostPort(c.Host, strconv.Itoa(c.Port)), err), maxPeerErr)}
	var me *drv.MySQLError
	asMySQL := errors.As(err, &me)
	switch {
	case asMySQL:
	case wire != nil && wire.notMySQL():
		st.Silent = wire.wasDialed()
		return st
	case wire != nil && wire.greeted():
	case !answeredError(err):
		st.Silent = wire != nil && wire.wasDialed() && silentError(err)
		st.Refused = st.Silent && errors.Is(err, syscall.ECONNREFUSED)
		return st
	}
	st.Answered = true
	cert, tlsFail := isCertError(err)
	st.CertRefused = cert && !asMySQL
	if asMySQL {
		st.ErrNumber = me.Number
	}
	switch {
	case asMySQL:
		st.Cause = fmt.Sprintf("galat MySQL %d", me.Number)
	case cert:
		st.Cause = "sertifikat TLS ditolak: bukan dari CA panel, atau tidak berlaku untuk alamat server itu"
	case tlsFail:
		st.Cause = "TLS gagal"
	default:
		st.Cause = cutText(err.Error(), maxPeerCause)
	}
	return st
}

// maxPeerCause bounds the error text a P405 cause carries.
const maxPeerCause = 160
