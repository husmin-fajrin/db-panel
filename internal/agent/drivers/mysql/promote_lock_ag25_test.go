package mysql_test

import (
	"context"
	"crypto/x509"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	drv "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// p405Head and p405Mid are P405 (spec 9) around its two host fields and
// its cause.
const (
	p405Head = "replika "
	p405Mid1 = " menjawab di port MySQL tetapi menolak dibaca ("
	p405Mid2 = "), jadi agent tidak bisa memastikan replika itu tidak dibuka saat promote; master ini tidak dikunci dan tetap bisa ditulis, " +
		"promote dibatalkan. Bila server itu masih dipakai dan Anda tahu mengapa login dbpanel_cek ke sana ditolak (sandi atau TLS), " +
		"perbaiki, lalu tekan Promote lagi. Bila server itu tidak lagi dipakai: jalankan di server ini sudo dbpanel agent forget-replica "
	p405Tail = ", lalu tekan Promote lagi"
)

// TestAnsweredClassification is the U-D5 table: 1045, 1044, 2061 and a TLS
// failure after the greeting are answers; a refused connection, a timeout,
// a name that does not resolve and a peer that is not MySQL are not; an
// error nobody classified counts as an answer.
func TestAnsweredClassification(t *testing.T) {
	timeout := &net.OpError{Op: "read", Err: timeoutErr{}}
	refused := &net.OpError{Op: "dial", Err: &os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED}}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"1045 access denied", &drv.MySQLError{Number: 1045, Message: "Access denied"}, true},
		{"1044 database denied", &drv.MySQLError{Number: 1044}, true},
		{"2061 caching_sha2 needs TLS", &drv.MySQLError{Number: 2061}, true},
		{"1698 auth socket", &drv.MySQLError{Number: 1698}, true},
		{"1130 host not allowed", &drv.MySQLError{Number: 1130}, true},
		{"any other error packet", &drv.MySQLError{Number: 1234}, true},
		{"wrapped error packet", fmt.Errorf("x: %w", &drv.MySQLError{Number: 1045}), true},
		{"TLS: unknown authority", x509.UnknownAuthorityError{}, true},
		{"TLS: wrong host name", x509.HostnameError{Host: "a"}, true},
		{"TLS: server offers none", drv.ErrNoTLS, true},
		{"TLS: connection closed after the greeting", io.EOF, true},
		{"unclassifiable", errors.New("something nobody classified"), true},
		{"connection refused", refused, false},
		{"connection refused (bare)", syscall.ECONNREFUSED, false},
		{"no route to host", &net.OpError{Op: "dial", Err: syscall.EHOSTUNREACH}, false},
		{"network unreachable", &net.OpError{Op: "dial", Err: syscall.ENETUNREACH}, false},
		{"dial timeout", &net.OpError{Op: "dial", Err: timeoutErr{}}, false},
		{"read timeout (no greeting, or a TLS handshake that never ends)", timeout, false},
		{"deadline exceeded", context.DeadlineExceeded, false},
		{"canceled", fmt.Errorf("x: %w", context.Canceled), false},
		{"DNS failure", &net.DNSError{Err: "no such host", Name: "x", IsNotFound: true}, false},
		{"closed before any greeting", drv.ErrInvalidConn, false},
		{"bad conn", driver.ErrBadConn, false},
		{"malformed greeting (not MySQL)", drv.ErrMalformPkt, false},
		{"old protocol (not MySQL 4.1+)", drv.ErrOldProtocol, false},
	}
	for _, c := range cases {
		if got := mysql.AnsweredError(c.err); got != c.want {
			t.Errorf("%s: answered = %v, want %v", c.name, got, c.want)
		}
	}
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

// fakeGreeting is a MySQL protocol-10 greeting that offers TLS.
func fakeGreeting() []byte {
	var p []byte
	p = append(p, 10)
	p = append(p, "8.0.46\x00"...)
	p = append(p, 1, 0, 0, 0)                     // connection id
	p = append(p, "abcdefgh"...)                  // auth data 1
	p = append(p, 0)                              // filler
	p = append(p, 0x00, 0x8a)                     // capabilities low: PROTOCOL_41, SSL, SECURE_CONNECTION
	p = append(p, 45, 2, 0)                       // charset, status
	p = append(p, 0x08, 0x00)                     // capabilities high: PLUGIN_AUTH
	p = append(p, 21)                             // auth data length
	p = append(p, make([]byte, 10)...)            // reserved
	p = append(p, "ijklmnopqrst\x00"...)          // auth data 2
	p = append(p, "caching_sha2_password\x00"...) // plugin
	return append([]byte{byte(len(p)), byte(len(p) >> 8), 0, 0}, p...)
}

// fakeServer listens on a free loopback port and runs serve on each
// connection; it returns the port.
func fakeServer(t *testing.T, serve func(net.Conn)) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); serve(c) }()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port
}

func freeClosedPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	return port
}

// TestAnsweredFromRealPeers reads real sockets: what ReadPeer reports as
// Answered for a closed port, a silent server, a server that hangs up, a
// server that talks no MySQL, a greeting followed by a TLS handshake that
// never ends, and a greeting followed by a broken TLS handshake.
func TestAnsweredFromRealPeers(t *testing.T) {
	ca := testmysql.PanelCAFile(t, mysql.Layout{DataDir: t.TempDir()})
	read := func(port int) mysql.PeerState {
		return mysql.ReadPeer(context.Background(), proto.PeerCred{Host: "127.0.0.1", Port: port, User: "dbpanel_cek",
			Password: replPassword, Verify: true, SSLCA: ca}, time.Second)
	}
	silent := make(chan struct{})
	t.Cleanup(func() { close(silent) })
	cases := []struct {
		name string
		port int
		want bool
	}{
		{"nothing listens", freeClosedPort(t), false},
		{"accepts and says nothing", fakeServer(t, func(net.Conn) { <-silent }), false},
		{"accepts and hangs up", fakeServer(t, func(net.Conn) {}), false},
		{"talks something else", fakeServer(t, func(c net.Conn) {
			c.Write([]byte("HTTP/1.1 400 Bad Request\r\n\r\n"))
			time.Sleep(200 * time.Millisecond)
		}), false},
		{"greeting, then a TLS handshake that never ends (it answered: a MySQL greeting came)", fakeServer(t, func(c net.Conn) { c.Write(fakeGreeting()); <-silent }), true},
		{"binary peer, first payload byte below 10 (not MySQL)", fakeServer(t, func(c net.Conn) { c.Write([]byte{1, 0, 0, 0, 5}); time.Sleep(200 * time.Millisecond) }), false},
		{"greeting, then a broken TLS handshake", fakeServer(t, func(c net.Conn) {
			c.Write(fakeGreeting())
			io.CopyN(io.Discard, c, 4)
			c.Write([]byte("this is not a TLS record at all, not even close"))
			time.Sleep(200 * time.Millisecond)
		}), true},
	}
	for _, c := range cases {
		st := read(c.port)
		if st.Reachable || st.Answered != c.want {
			t.Errorf("%s: Reachable=%v Answered=%v (%s), want Answered=%v", c.name, st.Reachable, st.Answered, st.Err, c.want)
		}
		if strings.Contains(st.Err+st.Cause, replPassword) {
			t.Errorf("%s: the password is in %q %q", c.name, st.Err, st.Cause)
		}
	}
}

// p405World is a master with a real candidate that follows it and a third
// server c with no dbpanel_cek (it answers and refuses the login), the
// agent's replica list holding host 127.0.0.1 and the port of c.
type p405World struct {
	r              *pinRig
	master, cand   *testmysql.Instance
	c              *testmysql.Instance
	params         proto.LockForPromoteParams
	seenPath       string
	portsPath      string
	dir            string
	readOnlyNow    func() (sro, ro bool)
	markers, lease func() int
}

func newP405World(t *testing.T) *p405World {
	t.Helper()
	master := testmysql.Start(t, testmysql.Options{})
	cand := testmysql.Start(t, testmysql.Options{})
	c := testmysql.Start(t, testmysql.Options{})
	replUser(t, master)
	replUser(t, cand)
	mdb := rootDB(t, master)
	follow(t, master, cand)
	deadline := time.Now().Add(time.Minute)
	for count(t, mdb, "SELECT COUNT(*) FROM information_schema.processlist WHERE COMMAND IN ('Binlog Dump GTID', 'Binlog Dump')") == 0 {
		if time.Now().After(deadline) {
			t.Fatal("replica never connected")
		}
		time.Sleep(200 * time.Millisecond)
	}
	dir := pinDir(t, "master", "")
	r := newPinRig(t, master.Host(), dir)
	w := &p405World{r: r, master: master, cand: cand, c: c, dir: dir, seenPath: r.d.SeenPath,
		portsPath: filepath.Join(filepath.Dir(r.d.SeenPath), "replica-ports-seen")}
	// c is read at the lock: it must get as far as refusing the login.
	testmysql.WithPanelCert(t, c, "127.0.0.1")
	w.params = proto.LockForPromoteParams{Candidate: proto.PeerCred{Host: "127.0.0.1", Port: cand.Port, User: "dbpanel_cek", Password: replPassword}, TimeoutSec: 600}
	if err := mysql.RecordReplicasSeen(w.seenPath, []string{"127.0.0.1"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	w.listPort(t, c.Port)
	w.readOnlyNow = func() (bool, bool) { return readOnly(t, mdb) }
	w.markers = func() int { return count(t, mdb, "SELECT COUNT(*) FROM mysql.db WHERE Db LIKE 'dbp-%'") }
	w.lease = func() int {
		return count(t, mdb, "SELECT COUNT(*) FROM performance_schema.metadata_locks WHERE OBJECT_TYPE = 'USER LEVEL LOCK' AND OBJECT_NAME LIKE 'dbp-sewa-%'")
	}
	return w
}

// listPort adds port to the agent's replica-port list.
func (w *p405World) listPort(t *testing.T, port int) {
	t.Helper()
	if err := mysql.RecordReplicaPortsSeen(w.portsPath, []int{port}, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func (w *p405World) lockFileStands() bool {
	_, err := os.Lstat(filepath.Join(w.dir, mysql.LockFile))
	return err == nil
}

// TestLockForPromoteRefusedReplicaP405 (AG2-5): a listed replica that
// answers and refuses the login makes the lock refuse with P405, before
// anything is written or sent: no lock file, no marker, no lease, the
// master writable. The exit that fixes the login works.
func TestLockForPromoteRefusedReplicaP405(t *testing.T) {
	w := newP405World(t)
	markersBefore := w.markers()
	if sro, ro := w.readOnlyNow(); sro || ro {
		t.Fatalf("master read-only before: %v %v", sro, ro)
	}
	resp := w.r.dispatch("mysql.lockForPromote", w.params)
	if resp.OK || resp.Error == nil {
		t.Fatalf("lockForPromote = %+v, want a refusal", resp)
	}
	if resp.Error.Code != proto.CodeBadParams {
		t.Errorf("code = %q, want %q (the panel reads it as refused before the lock)", resp.Error.Code, proto.CodeBadParams)
	}
	cause := fmt.Sprintf("127.0.0.1:%d, galat MySQL 1045", w.c.Port)
	want := p405Head + "127.0.0.1" + p405Mid1 + cause + p405Mid2 + "127.0.0.1" + p405Tail
	if !strings.Contains(resp.Error.Message, want) {
		t.Errorf("message = %q\nwant it to hold %q", resp.Error.Message, want)
	}
	if strings.Contains(resp.Error.Message, replPassword) {
		t.Error("the password is in the refusal")
	}
	if w.lockFileStands() {
		t.Error("a lock file stands after P405")
	}
	if _, ok, err := w.r.d.Pins().ReadLock(); ok || err != nil {
		t.Errorf("ReadLock = %v, %v; want none", ok, err)
	}
	if got := w.markers(); got != markersBefore {
		t.Errorf("markers: %d before, %d after", markersBefore, got)
	}
	if n := w.lease(); n != 0 {
		t.Errorf("%d lease locks held after P405", n)
	}
	if sro, ro := w.readOnlyNow(); sro || ro {
		t.Errorf("read-only after P405: super_read_only=%v read_only=%v, want writable", sro, ro)
	}

	// The exit: fix the login, Promote again.
	replUser(t, w.c)
	res := decode[proto.LockForPromoteResult](t, w.r.dispatch("mysql.lockForPromote", w.params))
	if res.ServerUUID == "" {
		t.Errorf("second lock = %+v", res)
	}
	l, ok, err := w.r.d.Pins().ReadLock()
	if !ok || err != nil || !strings.Contains(strings.Join(l.Readable, ","), "127.0.0.1:"+strconv.Itoa(w.c.Port)) {
		t.Errorf("lock after the fix = %+v, %v, %v; want the fixed replica readable", l, ok, err)
	}
}

// TestUnreachableReplicaDroppedAsToday: a listed replica that does not
// answer at all (nothing listens) is dropped from the list as today, and
// the lock is taken; a listed replica that is readable stays in the list.
func TestUnreachableReplicaDroppedAsToday(t *testing.T) {
	w := newP405World(t)
	replUser(t, w.c)
	dead := freeClosedPort(t)
	w.listPort(t, dead)
	res := decode[proto.LockForPromoteResult](t, w.r.dispatch("mysql.lockForPromote", w.params))
	if res.ServerUUID == "" {
		t.Errorf("lock = %+v", res)
	}
	l, ok, err := w.r.d.Pins().ReadLock()
	if !ok || err != nil {
		t.Fatalf("ReadLock = %v, %v", ok, err)
	}
	var hasC bool
	for _, k := range l.Readable {
		hasC = hasC || k == "127.0.0.1:"+strconv.Itoa(w.c.Port)
		if strings.HasSuffix(k, ":"+strconv.Itoa(dead)) {
			t.Errorf("Readable %v holds the dead port %d", l.Readable, dead)
		}
	}
	if !hasC {
		t.Errorf("Readable = %v, want the readable replica 127.0.0.1:%d", l.Readable, w.c.Port)
	}
	if sro, _ := w.readOnlyNow(); !sro {
		t.Error("master not locked")
	}
}

// TestP405HostTypedAsStored: the host P405 ends with is the host as the
// agent's list stores it, and "forget-replica" takes exactly that string
// (what the CLI does with its argument: a host:port is cut, a bare host
// stays, so an IPv6 address is not cut at a colon); it leaves both the
// replica list and the lock's readable replicas.
func TestP405HostTypedAsStored(t *testing.T) {
	for _, host := range []string{"10.9.9.7", "fd00::7", "2001:db8:0:0:0:0:0:1", "::1"} {
		t.Run(host, func(t *testing.T) {
			t.Cleanup(mysql.SetReadPeer(func(_ context.Context, c proto.PeerCred, _ time.Duration) mysql.PeerState {
				return mysql.PeerState{Answered: true, Cause: "galat MySQL 1045", Err: "refused"}
			}))
			seen := filepath.Join(t.TempDir(), "replicas-seen")
			if err := mysql.RecordReplicasSeen(seen, []string{host}, time.Now()); err != nil {
				t.Fatal(err)
			}
			stored, err := mysql.ReadSeenHosts(seen)
			if err != nil || len(stored) != 1 {
				t.Fatalf("stored hosts = %v, %v", stored, err)
			}
			cand := proto.PeerCred{Host: "10.0.0.2", Port: 3306, User: "dbpanel_cek", Password: replPassword}
			list, refused := mysql.ReadRefusedAtLock(context.Background(), cand, "10.0.0.2", 3306, stored, []int{3306})
			if len(list) != 0 || len(refused) != 1 || refused[0].Host != stored[0] {
				t.Fatalf("list = %v, refused = %+v; want the one stored host %q refused", list, refused, stored[0])
			}
			text := mysql.TextListedReplicaRefused(refused[0].Host, refused[0].Cause)
			if !strings.HasPrefix(text, p405Head+stored[0]+p405Mid1+refused[0].Cause+p405Mid2) || !strings.HasSuffix(text, stored[0]+p405Tail) {
				t.Fatalf("P405 = %q", text)
			}
			typed := strings.TrimSuffix(text[strings.LastIndex(text, "forget-replica ")+len("forget-replica "):], p405Tail)
			if typed != stored[0] {
				t.Fatalf("the typed host is %q, stored %q", typed, stored[0])
			}
			if h, _, err := net.SplitHostPort(typed); err == nil && h != "" {
				typed = h // mainForgetReplica's own cut of a host:port
			}
			if typed != stored[0] {
				t.Fatalf("the CLI reads %q from the typed host, stored %q", typed, stored[0])
			}
			p, err := mysql.LoadPins(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			key := net.JoinHostPort(stored[0], "3306")
			if err := p.WriteLock(mysql.PromoteLock{Candidate: "10.0.0.2:3306", Deadline: time.Now().Add(time.Hour).UTC().Truncate(time.Second),
				Readable: []string{key}, ReadableAt: map[string]string{key: stored[0]}}); err != nil {
				t.Fatal(err)
			}
			if n, err := p.ForgetLockHost(typed); n != 1 || err != nil {
				t.Errorf("ForgetLockHost(%q) = %d, %v; want 1", typed, n, err)
			}
			if ok, err := mysql.ForgetReplica(seen, typed); !ok || err != nil {
				t.Errorf("ForgetReplica(%q) = %v, %v; want true", typed, ok, err)
			}
		})
	}
}

// TestRefusedNotWhenSameServerReadable: a server recorded under an address
// and under a name that resolves to it, read at the address, is read: the
// name's entry failing the certificate's name check at the same address is
// dropped as today (the honest flow of a replica seen by its host name),
// not refused. The same name at an address that was not read is refused.
func TestRefusedNotWhenSameServerReadable(t *testing.T) {
	t.Cleanup(mysql.SetResolver(func(_ context.Context, h string) ([]net.IP, error) {
		switch h {
		case "db-r1.example":
			return []net.IP{net.ParseIP("10.9.9.7")}, nil
		case "db-r2.example":
			return []net.IP{net.ParseIP("10.9.9.8")}, nil
		}
		return nil, errors.New("no such host")
	}, nil))
	t.Cleanup(mysql.SetReadPeer(func(_ context.Context, c proto.PeerCred, _ time.Duration) mysql.PeerState {
		if c.ServerName != "" || c.Host == "10.9.9.8" {
			return mysql.PeerState{Answered: true, Cause: "sertifikat TLS ditolak", Err: "x509"}
		}
		return mysql.PeerState{Reachable: true, SuperReadOnly: true}
	}))
	cand := proto.PeerCred{Host: "10.0.0.2", Port: 3306, User: "dbpanel_cek", Password: replPassword}
	list, refused := mysql.ReadRefusedAtLock(context.Background(), cand, "10.0.0.2", 3306, []string{"10.9.9.7", "db-r1.example"}, nil)
	if strings.Join(list, ",") != "10.9.9.7:3306" || len(refused) != 0 {
		t.Errorf("list = %v, refused = %+v; want only 10.9.9.7:3306 and none refused", list, refused)
	}
	list, refused = mysql.ReadRefusedAtLock(context.Background(), cand, "10.0.0.2", 3306, []string{"10.9.9.7", "db-r2.example"}, nil)
	if len(refused) != 1 || refused[0].Host != "db-r2.example" {
		t.Errorf("list = %v, refused = %+v; want db-r2.example refused", list, refused)
	}
}

// p459 is P459 (R260), copied from the ruling: three fields.
const p459 = "replika %s masih tersambung ke master ini dan membaca binary log-nya, tetapi menolak dibaca agent (%s), jadi agent tidak bisa memastikan replika itu tidak dibuka saat promote; master ini tidak dikunci dan tetap bisa ditulis, promote dibatalkan. forget-replica tidak menolong selama replika itu tersambung, karena agent mencatatnya lagi. Bila server itu masih dipakai: perbaiki login dbpanel_cek ke sana (sandi, atau sertifikat TLS yang berlaku untuk alamatnya), lalu tekan Promote lagi. Bila tidak lagi dipakai: hentikan dulu replikasinya (Lepas replika di panel, atau sebagai root MySQL di server itu: STOP REPLICA; RESET REPLICA ALL;), lalu jalankan di server ini sudo dbpanel agent forget-replica %s, lalu tekan Promote lagi. Bila replika itu baru dilepas dari panel, tunggu satu menit lalu tekan Promote lagi."

// TestLockForPromoteRefusedConnectedP459 (I1): the refused replica still
// reads this master's binary log: P459, not P405 (forget-replica alone
// would be undone at the next lock). Once it is not connected, P405.
func TestLockForPromoteRefusedConnectedP459(t *testing.T) {
	w := newP405World(t)
	follow(t, w.master, w.c)
	mdb := rootDB(t, w.master)
	deadline := time.Now().Add(time.Minute)
	for count(t, mdb, "SELECT COUNT(*) FROM information_schema.processlist WHERE COMMAND IN ('Binlog Dump GTID', 'Binlog Dump')") < 2 {
		if time.Now().After(deadline) {
			t.Fatal("second replica never connected")
		}
		time.Sleep(200 * time.Millisecond)
	}
	// c has no dbpanel_cek of its own (not logged): it answers at its port
	// and refuses the login, while it replicates from this master.
	synced(t, w.master, w.c)
	cdb := rootDB(t, w.c)
	conn, err := cdb.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF", "SET SESSION sql_log_bin = 0",
		"DROP USER IF EXISTS 'dbpanel_cek'@''", "DROP USER IF EXISTS 'dbpanel_cek'@'%'", "DROP USER IF EXISTS 'dbpanel_cek'@'127.0.0.1'", "DROP USER IF EXISTS 'dbpanel_cek'@'localhost'",
		"SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON"} {
		if _, err := conn.ExecContext(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	conn.Close()
	resp := w.r.dispatch("mysql.lockForPromote", w.params)
	if resp.OK || resp.Error == nil {
		t.Fatalf("lockForPromote = %+v, want a refusal", resp)
	}
	cause := fmt.Sprintf("127.0.0.1:%d, galat MySQL 1045", w.c.Port)
	if want := fmt.Sprintf(p459, "127.0.0.1", cause, "127.0.0.1"); !strings.Contains(resp.Error.Message, want) {
		t.Errorf("message = %q\nwant it to hold P459 %q", resp.Error.Message, want)
	}
	if w.lockFileStands() {
		t.Error("a lock file stands after P459")
	}
	if sro, ro := w.readOnlyNow(); sro || ro {
		t.Errorf("read-only after P459: %v %v", sro, ro)
	}
	// Not connected any more: P405, verbatim.
	execAll(t, cdb, "STOP REPLICA")
	for count(t, mdb, "SELECT COUNT(*) FROM information_schema.processlist WHERE COMMAND IN ('Binlog Dump GTID', 'Binlog Dump')") > 1 {
		if time.Now().After(deadline.Add(2 * time.Minute)) {
			t.Fatal("the dump thread of c never ended")
		}
		time.Sleep(500 * time.Millisecond)
	}
	resp = w.r.dispatch("mysql.lockForPromote", w.params)
	want := p405Head + "127.0.0.1" + p405Mid1 + cause + p405Mid2 + "127.0.0.1" + p405Tail
	if resp.OK || resp.Error == nil || !strings.Contains(resp.Error.Message, want) {
		t.Errorf("after STOP REPLICA: %+v, want P405 %q", resp, want)
	}
}
