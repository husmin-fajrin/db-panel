package mysql

import (
	"bufio"
	"context"
	"database/sql/driver"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	drv "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Who answers on MySQL's TCP port. The agent's MySQL is on this machine
// (localMySQL), but a stored host such as 127.0.0.1 or the server's own
// address is reached over TCP without TLS, and while MySQL is down any
// local user can listen on its port. A login there would give the account
// away: the driver encrypts the password with whatever RSA key the listener
// sends, and answers challenges the listener chooses.
//
// So nothing is sent before the listener is known to be MySQL's: once the
// server spoke (a MySQL server always speaks first, so the connection has
// been accepted by then), the kernel's own table of sockets
// (/proc/net/tcp, tcp6) names the uid that holds the other end. It must be
// root's or the MySQL service account's (mysqlUIDs). Another program cannot
// give its socket their uid. Nothing is stored and nothing of MySQL's
// configuration, keys or version is relied on, so a restart, an upgrade or a
// rebuilt data directory changes nothing.

// textForeignListener (P491) and textUnknownListener (P492) refuse a
// connection before anything was sent. The first %s is the address, the
// second the system account, or why the owner is not known. The way out
// stands first: some places that show an agent's words cut them.
const (
	textForeignListener = "Pakai Hubungkan MySQL di halaman server ini: kosongkan Host dan Port; bila itu gagal, isi keduanya dengan alamat dan port " +
		"mysqld (bukan port 33060) di sudo ss -ltnp. Port MySQL %s dijawab program milik akun sistem %s, bukan MySQL. Bila mysqld tidak ada " +
		"di daftar itu, mungkin MySQL mati: hentikan program itu, lalu nyalakan MySQL sesudah mengikuti peringatan di halaman server ini, " +
		"bila ada. Agent tidak mengirim kata sandi akun MySQL ke program itu."
	textUnknownListener = "Bila pesan ini tidak hilang sendiri, pakai Hubungkan MySQL di halaman server ini: kosongkan Host dan Port; bila itu gagal, " +
		"isi keduanya dengan alamat dan port mysqld (bukan port 33060) di sudo ss -ltnp. Pemilik program yang menjawab port MySQL %s " +
		"tidak bisa dipastikan (%s); ini bisa terjadi sesaat ketika MySQL mati atau menyala ulang. " +
		"Agent tidak mengirim kata sandi akun MySQL ke program itu."
)

// errListenerRefused is wrapped by both refusals.
var errListenerRefused = errors.New("listener refused")

// listenerRefusedParam is the refusal as openAdmin answers it: a ParamError
// that errors.Is still knows as errListenerRefused.
type listenerRefusedParam struct{ *commands.ParamError }

func (e listenerRefusedParam) Unwrap() []error { return []error{e.ParamError, errListenerRefused} }

type listenerError struct{ text string }

func (e *listenerError) Error() string { return e.text }
func (e *listenerError) Unwrap() error { return errListenerRefused }

const (
	// ownerTries is how often the socket table is read for one connection:
	// the kernel may skip an entry while the table changes under the reader.
	ownerTries = 5
	ownerPause = 20 * time.Millisecond
)

// socketTables are the kernel's TCP socket tables of this network
// namespace; tests replace it.
var socketTables = []string{"/proc/net/tcp", "/proc/net/tcp6"}

// errNoSocketEntry: no process of this machine's network holds the socket.
var errNoSocketEntry = errors.New("soketnya tidak ada di daftar soket server ini")

// checkListener refuses c unless its other end belongs to root or the
// MySQL service account of l. The server must have spoken on c: before it
// is accepted a connection has no owner.
func checkListener(l Layout, c net.Conn) error {
	addr := c.RemoteAddr().String()
	uid, err := peerSocketUID(c)
	if err != nil {
		return &listenerError{fmt.Sprintf(textUnknownListener, addr, err)}
	}
	if uid == 0 || slices.Contains(mysqlUIDs(l), uid) {
		return nil
	}
	return &listenerError{fmt.Sprintf(textForeignListener, addr, accountName(uid))}
}

// SocketOwner is the account that listens on l's unix socket, and whether it
// is one checkListener trusts on a port: root or MySQL's.
func SocketOwner(l Layout) (account string, trusted bool, err error) {
	c, err := net.DialTimeout("unix", l.Socket, 5*time.Second)
	if err != nil {
		return "", false, err
	}
	defer c.Close()
	uid, err := socketPeer(c)
	if err != nil {
		return "", false, err
	}
	return accountName(uid), uid == 0 || slices.Contains(mysqlUIDs(l), uid), nil
}

// accountName is uid's account name, "uid N" when it has none.
func accountName(uid uint32) string {
	id := strconv.FormatUint(uint64(uid), 10)
	if u, err := user.LookupId(id); err == nil && u.Username != "" {
		return u.Username
	}
	return "uid " + id
}

// peerSocketUID is the uid holding the other end of c, a TCP connection
// within this machine.
func peerSocketUID(c net.Conn) (uint32, error) {
	uid, _, err := peerSocket(c)
	return uid, err
}

// peerSocket is the uid and inode of the socket at the other end of c.
func peerSocket(c net.Conn) (uid uint32, inode string, err error) {
	local, ok1 := c.LocalAddr().(*net.TCPAddr)
	remote, ok2 := c.RemoteAddr().(*net.TCPAddr)
	if !ok1 || !ok2 {
		return 0, "", errors.New("bukan sambungan TCP")
	}
	// The other end's own address is our remote one.
	own, peer := plainAddr(remote.AddrPort()), plainAddr(local.AddrPort())
	for try := range ownerTries {
		if try > 0 {
			time.Sleep(ownerPause)
		}
		if uid, inode, err = socketRow(own, peer); err == nil {
			return uid, inode, nil
		}
	}
	return 0, "", err
}

// plainAddr drops what the tables do not show: an IPv4 address in its
// IPv6 form and a zone.
func plainAddr(a netip.AddrPort) netip.AddrPort {
	return netip.AddrPortFrom(a.Addr().Unmap().WithZone(""), a.Port())
}

// socketRow is the uid and inode of the open socket from local to remote. A
// table that cannot be read is an error only when the others lack the socket.
func socketRow(local, remote netip.AddrPort) (uint32, string, error) {
	var rerr error
	for _, table := range socketTables {
		uid, inode, found, err := findSocket(table, local, remote)
		if found {
			return uid, inode, nil
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) { // no tcp6 without IPv6
			rerr = err
		}
	}
	if rerr != nil {
		return 0, "", rerr
	}
	return 0, "", errNoSocketEntry
}

func findSocket(table string, local, remote netip.AddrPort) (uid uint32, inode string, found bool, err error) {
	f, err := os.Open(table)
	if err != nil {
		return 0, "", false, err
	}
	defer f.Close()
	sc := bufio.NewScanner(bufio.NewReaderSize(f, 256<<10))
	for sc.Scan() {
		// sl local rem st tx:rx tr:when retrnsmt uid timeout inode ...
		v := strings.Fields(sc.Text())
		if len(v) < 10 {
			continue
		}
		// Without an inode no process holds the socket: not accepted yet,
		// closed already, or in TIME_WAIT. Its uid column says nothing.
		if v[9] == "0" {
			continue
		}
		if a, ok := tableAddr(v[1]); !ok || a != local {
			continue
		}
		if a, ok := tableAddr(v[2]); !ok || a != remote {
			continue
		}
		n, err := strconv.ParseUint(v[7], 10, 32)
		if err != nil {
			return 0, "", false, fmt.Errorf("%s: %w", table, err)
		}
		return uint32(n), v[9], true, nil
	}
	return 0, "", false, sc.Err()
}

// tableAddr reads an address of the socket tables: hex 32-bit words in
// the machine's byte order, a colon, the port in hex.
func tableAddr(s string) (netip.AddrPort, bool) {
	host, port, ok := strings.Cut(s, ":")
	if !ok {
		return netip.AddrPort{}, false
	}
	p, err := strconv.ParseUint(port, 16, 16)
	if err != nil {
		return netip.AddrPort{}, false
	}
	b, err := hex.DecodeString(host)
	if err != nil || len(b)%4 != 0 {
		return netip.AddrPort{}, false
	}
	for i := 0; i < len(b); i += 4 {
		binary.NativeEndian.PutUint32(b[i:], binary.BigEndian.Uint32(b[i:]))
	}
	a, ok := netip.AddrFromSlice(b)
	return netip.AddrPortFrom(a.Unmap(), uint16(p)), ok
}

// mysqlUIDs are the uids the MySQL of l may run under: the owner of its
// data directory, the account "mysql" and the option user of its option
// files. The files are root's; ~/.my.cnf is not read.
func mysqlUIDs(l Layout) []uint32 {
	var uids []uint32
	if l.DataDir != "" {
		if fi, err := os.Stat(l.DataDir); err == nil {
			if st, ok := fi.Sys().(*syscall.Stat_t); ok {
				uids = append(uids, st.Uid)
			}
		}
	}
	files := slices.Clone(l.ConfigFiles)
	if l.IncludeDir != "" {
		inc, _ := filepath.Glob(filepath.Join(l.IncludeDir, "*.cnf"))
		files = append(files, inc...)
	}
	names := []string{"mysql"}
	for _, f := range files {
		if b, err := os.ReadFile(f); err == nil {
			names = append(names, serverUserOptions(string(b))...)
		}
	}
	for _, name := range names {
		id := name // mysqld takes a uid as well
		if u, err := user.Lookup(name); err == nil {
			id = u.Uid
		}
		if n, err := strconv.ParseUint(id, 10, 32); err == nil {
			uids = append(uids, uint32(n))
		}
	}
	return uids
}

// serverUserOptions are the values of user in the server's groups of an
// option file ([mysqld], [mysqld-8.0], [mysqld_safe], [mysqld1], [server]).
// In a client's group, and in mysqld_multi's, user is a MySQL account, which
// may share its name with any system account.
func serverUserOptions(content string) []string {
	var out []string
	server := false
	for ln := range strings.Lines(content) {
		ln = strings.TrimSpace(ln)
		if strings.HasPrefix(ln, "[") {
			g := strings.Trim(ln, "[] \t")
			server = g == "server" || (strings.HasPrefix(g, "mysqld") && g != "mysqld_multi")
			continue
		}
		k, v, ok := strings.Cut(ln, "=")
		if server && ok && strings.TrimSpace(k) == "user" {
			v, _, _ = strings.Cut(v, "#")
			out = append(out, strings.Trim(strings.TrimSpace(v), `"'`))
		}
	}
	return out
}

// checkedConn is a TCP connection whose first write waits for
// checkListener. The MySQL protocol starts with the server's greeting, so
// by the client's first write the server has accepted the connection.
type checkedConn struct {
	*net.TCPConn
	layout Layout
	refuse func(error) // told the refusal; the driver hides a write's error

	once sync.Once
	err  error
}

func (c *checkedConn) check() error {
	c.once.Do(func() {
		if err := checkListener(c.layout, c.TCPConn); err != nil {
			// The driver logs what a write returns: the short form. The
			// caller closes the connection.
			c.err = errListenerRefused
			c.refuse(err)
		}
	})
	return c.err
}

func (c *checkedConn) Write(p []byte) (int, error) {
	if err := c.check(); err != nil {
		return 0, err
	}
	return c.TCPConn.Write(p)
}

// ReadFrom keeps io.Copy from writing past check.
func (c *checkedConn) ReadFrom(r io.Reader) (int64, error) {
	return io.Copy(struct{ io.Writer }{c}, r)
}

// dialChecked connects to addr; refuse is told when the listener is
// refused.
func dialChecked(ctx context.Context, l Layout, network, addr string, refuse func(error)) (*checkedConn, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	tc, ok := c.(*net.TCPConn)
	if !ok {
		c.Close()
		return nil, fmt.Errorf("bukan sambungan TCP: %s", network)
	}
	return &checkedConn{TCPConn: tc, layout: l, refuse: refuse}, nil
}

// safeConnector connects with base and turns what the driver does badly
// into the error of the connect: a refusal of the listener, which the
// driver replaces by its own error, and a panic on what a server sent (the
// driver does not check the kind of key it is given), which would end the
// agent, also from a goroutine of database/sql.
type safeConnector struct{ base driver.Connector }

type refusalKey struct{}

// refusal is what checkListener said about the connection being made.
type refusal struct {
	mu  sync.Mutex
	err error
}

func (r *refusal) set(err error) { r.mu.Lock(); r.err = err; r.mu.Unlock() }
func (r *refusal) get() error    { r.mu.Lock(); defer r.mu.Unlock(); return r.err }

func (s safeConnector) Driver() driver.Driver { return s.base.Driver() }

func (s safeConnector) Connect(ctx context.Context) (c driver.Conn, err error) {
	r := &refusal{}
	defer func() {
		if p := recover(); p != nil {
			// The value may quote what the server sent; its type is enough.
			c, err = nil, fmt.Errorf("jawaban server MySQL saat login tidak bisa dibaca (%T)", p)
		}
	}()
	c, err = s.base.Connect(context.WithValue(ctx, refusalKey{}, r))
	if err != nil {
		if rerr := r.get(); rerr != nil {
			err = rerr
		}
	}
	return c, err
}

// localConnector connects to this machine's MySQL as p: over the socket,
// or over TCP to a listener checkListener accepts. The connection made is
// noted for the process check (noteDialled).
func localConnector(l Layout, p proto.ConnectParams) (driver.Connector, error) {
	cfg := driverConfig(p, l.Socket)
	if cfg.Net == "tcp" {
		cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
			refuse := func(error) {}
			if r, ok := ctx.Value(refusalKey{}).(*refusal); ok {
				refuse = r.set
			}
			c, err := dialChecked(ctx, l, network, addr, refuse)
			if err != nil {
				return nil, err
			}
			noteDialled(ctx, c.TCPConn)
			return c, nil
		}
	} else {
		cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
			var d net.Dialer
			c, err := d.DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			noteDialled(ctx, c)
			return c, nil
		}
	}
	return newSafeConnector(cfg)
}

func newSafeConnector(cfg *drv.Config) (driver.Connector, error) {
	base, err := drv.NewConnector(cfg)
	if err != nil {
		return nil, err
	}
	return safeConnector{base}, nil
}

// overTCP reports whether p is reached over TCP (DSN, clientDefaults).
func overTCP(p proto.ConnectParams) bool {
	return p.Port > 0 || (p.Host != "" && p.Host != "localhost")
}

// relayDialTimeout bounds a relayed connection's connect.
const relayDialTimeout = 5 * time.Second

// relayLocal lets a MySQL client program log in as p without meeting a
// listener that is not MySQL: the program connects to a port the agent
// holds, and the agent carries the bytes to p's address over a connection of
// its own that checkListener accepted. The result is p with that port; stop
// ends the relay. An account over the socket is returned as it is.
func relayLocal(l Layout, p proto.ConnectParams, refuse func(error)) (relayed proto.ConnectParams, stop func(), err error) {
	if !overTCP(p) {
		return p, func() {}, nil
	}
	target := driverConfig(p, "").Addr
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return p, nil, fmt.Errorf("siapkan sambungan MySQL lokal: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				relayConn(ctx, l, c.(*net.TCPConn), target, refuse)
			}()
		}
	}()
	p.Host, p.Port = "127.0.0.1", ln.Addr().(*net.TCPAddr).Port
	return p, func() { cancel(); ln.Close(); wg.Wait() }, nil
}

func relayConn(ctx context.Context, l Layout, client *net.TCPConn, target string, refuse func(error)) {
	defer client.Close()
	// Only a program the agent started uses the relay.
	if uid, err := peerSocketUID(client); err != nil || uid != uint32(os.Geteuid()) {
		return
	}
	dctx, cancel := context.WithTimeout(ctx, relayDialTimeout)
	server, err := dialChecked(dctx, l, "tcp", target, refuse)
	cancel()
	if err != nil {
		return
	}
	defer server.Close()
	unwatch := context.AfterFunc(ctx, func() { client.Close(); server.Close() })
	defer unwatch()
	up := make(chan struct{})
	go func() {
		defer close(up)
		if _, err := io.Copy(server, client); err != nil {
			client.Close()
			server.Close()
			return
		}
		server.CloseWrite()
	}()
	io.Copy(client, server)
	// The server is done: whatever the client still sends goes nowhere.
	client.Close()
	server.Close()
	<-up
}
