package mysql

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/x509"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// foreignUID is the uid the fake server's sockets belong to when the test
// runs as root; otherwise they belong to the test's own uid, which is no
// MySQL account either.
const foreignUID = 54321

// fakeServer plays a MySQL server a local user put on the port while MySQL
// was down. It asks for the password in one of the ways a server can and
// keeps every byte a client sends.
type fakeServer struct {
	ln   net.Listener
	salt []byte // 20 bytes
	mode string // rsa, sha256, native, clear, old, ec

	key *rsa.PrivateKey
	ec  *ecdsa.PrivateKey

	mu       sync.Mutex
	conns    int
	got      []byte // everything clients sent
	password string // what the fake recovered
}

func startFakeServer(t *testing.T, mode string) *fakeServer {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeServer{ln: ln, salt: []byte("abcdefghijklmnopqrst"), mode: mode}
	if f.key, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
		t.Fatal(err)
	}
	if f.ec, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if os.Geteuid() == 0 {
			// An accepted socket belongs to the file system uid of the
			// thread that accepts it. The thread is not unlocked, so it
			// ends with this goroutine.
			runtime.LockOSThread()
			syscall.RawSyscall(syscall.SYS_SETFSUID, foreignUID, 0, 0)
		}
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	t.Cleanup(func() { ln.Close(); <-done })
	return f
}

func (f *fakeServer) port() int { return f.ln.Addr().(*net.TCPAddr).Port }

func (f *fakeServer) seen() (conns int, got []byte, password string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.conns, bytes.Clone(f.got), f.password
}

func (f *fakeServer) serve(c net.Conn) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	f.mu.Lock()
	f.conns++
	f.mu.Unlock()
	var g bytes.Buffer
	g.WriteByte(10)
	g.WriteString("8.0.46\x00")
	g.Write([]byte{9, 0, 0, 0})
	g.Write(f.salt[:8])
	g.WriteByte(0)
	const caps = uint32(1 | 4 | 8 | 0x200 | 0x2000 | 0x8000 | 0x20000 | 0x80000 | 0x100000 | 0x200000)
	g.Write([]byte{byte(caps & 0xff), byte(caps >> 8 & 0xff), 255, 2, 0, byte(caps >> 16 & 0xff), byte(caps >> 24), 21})
	g.Write(make([]byte, 10))
	g.Write(f.salt[8:])
	g.WriteByte(0)
	g.WriteString("caching_sha2_password\x00")
	f.send(c, 0, g.Bytes())
	seq, login := f.read(c)
	if login == nil {
		return
	}
	pemOf := func(pub any) []byte {
		der, _ := x509.MarshalPKIXPublicKey(pub)
		return append([]byte{1}, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})...)
	}
	switchTo := func(plugin string) []byte {
		f.send(c, seq+1, append(append(append([]byte{0xfe}, plugin...), 0), append(bytes.Clone(f.salt), 0)...))
		var b []byte
		seq, b = f.read(c)
		return b
	}
	switch f.mode {
	case "rsa", "ec":
		f.send(c, seq+1, []byte{1, 4}) // perform full authentication
		seq, _ = f.read(c)
		if f.mode == "ec" {
			f.send(c, seq+1, pemOf(&f.ec.PublicKey))
			f.read(c)
			return
		}
		f.send(c, seq+1, pemOf(&f.key.PublicKey))
		_, enc := f.read(c)
		f.recover(enc)
	case "sha256":
		if switchTo("sha256_password") == nil {
			return
		}
		f.send(c, seq+1, pemOf(&f.key.PublicKey))
		_, enc := f.read(c)
		f.recover(enc)
	case "clear":
		switchTo("mysql_clear_password")
	case "old":
		switchTo("mysql_old_password")
	case "native":
		switchTo("mysql_native_password")
	}
}

func (f *fakeServer) send(c net.Conn, seq byte, b []byte) {
	c.Write(append([]byte{byte(len(b)), byte(len(b) >> 8), 0, seq}, b...))
}

func (f *fakeServer) read(c net.Conn) (seq byte, b []byte) {
	h := make([]byte, 4)
	if _, err := io.ReadFull(c, h); err != nil {
		return 0, nil
	}
	b = make([]byte, int(binary.LittleEndian.Uint32(append(h[:3:3], 0))))
	n, err := io.ReadFull(c, b)
	f.mu.Lock()
	f.got = append(append(f.got, h...), b[:n]...)
	f.mu.Unlock()
	if err != nil {
		return 0, nil
	}
	return h[3], b
}

// recover decrypts what a client encrypted to the fake's own key.
func (f *fakeServer) recover(enc []byte) {
	plain, err := rsa.DecryptOAEP(sha1.New(), rand.Reader, f.key, enc, nil)
	if err != nil {
		return
	}
	for i := range plain {
		plain[i] ^= f.salt[i%len(f.salt)]
	}
	f.mu.Lock()
	f.password = strings.TrimRight(string(plain), "\x00")
	f.mu.Unlock()
}

// storedCreds is a CredentialStore that holds one account.
type storedCreds struct{ p proto.ConnectParams }

func (s *storedCreds) Load() (proto.ConnectParams, bool, error) { return s.p, true, nil }
func (s *storedCreds) Save(p proto.ConnectParams) error         { s.p = p; return nil }
func (s *storedCreds) Clear() error                             { return nil }

const fakeTestPassword = "Sandi-Admin-Rahasia-24x"

// A local user who takes MySQL's port while MySQL is down gets nothing from
// the agent: no password, no answer to a challenge of his choosing, not
// even the account's name, whatever way he asks.
func TestForeignListenerGetsNothing(t *testing.T) {
	for _, mode := range []string{"rsa", "sha256", "native", "clear", "old"} {
		t.Run(mode, func(t *testing.T) {
			f := startFakeServer(t, mode)
			creds := &storedCreds{proto.ConnectParams{User: "panel_admin", Password: fakeTestPassword, Host: "127.0.0.1", Port: f.port()}}
			h := NewHost(Layout{DataDir: "/", Socket: "/nonexistent/mysql.sock"}, nil, creds, nil, nil)
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			db, err := h.Open(ctx)
			if err == nil {
				db.Close()
				t.Fatal("logged in to the fake server")
			}
			conns, got, password := f.seen()
			if conns == 0 {
				t.Fatal("the fake server was never reached: the test proves nothing")
			}
			if password != "" {
				t.Errorf("the fake server recovered the password %q", password)
			}
			if len(got) != 0 {
				t.Errorf("the fake server received %d bytes: %q", len(got), got)
			}
			if strings.Contains(err.Error(), fakeTestPassword) {
				t.Errorf("the error names the password: %v", err)
			}
		})
	}
}

// A server that sends a key of a kind the driver does not expect makes the
// driver panic; the agent gets an error instead.
func TestForeignListenerCannotCrashTheAgent(t *testing.T) {
	f := startFakeServer(t, "ec")
	creds := &storedCreds{proto.ConnectParams{User: "panel_admin", Password: fakeTestPassword, Host: "127.0.0.1", Port: f.port()}}
	h := NewHost(Layout{DataDir: "/", Socket: "/nonexistent/mysql.sock"}, nil, creds, nil, nil)
	defer func() {
		if p := recover(); p != nil {
			t.Fatalf("the driver's panic reached the caller: %v", p)
		}
	}()
	if db, err := h.Open(context.Background()); err == nil {
		db.Close()
		t.Fatal("logged in to the fake server")
	}
}

// A MySQL client program the agent starts never meets the listener either:
// through the relay the fake server receives nothing, while the option file
// alone hands it the login.
func TestForeignListenerGetsNothingFromAClientProgram(t *testing.T) {
	bin, err := exec.LookPath("mysql")
	if err != nil {
		t.Skip("no mysql client")
	}
	run := func(t *testing.T, f *fakeServer, relay bool) {
		p := proto.ConnectParams{User: "panel_admin", Password: fakeTestPassword, Host: "127.0.0.1", Port: f.port()}
		l := Layout{DataDir: "/"}
		refused := make(chan error, 8)
		if relay {
			var stop func()
			var err error
			if p, stop, err = relayLocal(l, p, func(err error) { refused <- err }); err != nil {
				t.Fatal(err)
			}
			defer stop()
		}
		h := NewHost(l, nil, nil, nil, nil)
		file, err := writeDefaultsFile(h, p, "", 0, clientTLS{})
		if err != nil {
			t.Fatal(err)
		}
		defer os.Remove(file)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := h.Exec(ctx, nil, io.Discard, bin, "--defaults-file="+file, "-e", "SELECT 1"); err == nil {
			t.Fatal("the client logged in to the fake server")
		}
		if relay {
			select {
			case err := <-refused:
				if !errors.Is(err, errListenerRefused) {
					t.Errorf("refusal: %v", err)
				}
			default:
				t.Error("the refusal was not reported")
			}
		}
	}
	t.Run("without the relay", func(t *testing.T) {
		f := startFakeServer(t, "rsa")
		run(t, f, false)
		if _, _, password := f.seen(); password != fakeTestPassword {
			t.Fatalf("the fake server recovered %q: the test's attack does not work", password)
		}
	})
	t.Run("relay", func(t *testing.T) {
		f := startFakeServer(t, "rsa")
		run(t, f, true)
		conns, got, password := f.seen()
		if conns == 0 {
			t.Fatal("the fake server was never reached: the test proves nothing")
		}
		if len(got) != 0 || password != "" {
			t.Errorf("the fake server received %d bytes, password %q", len(got), password)
		}
	})
}

// The refusal says who holds the port, and an owner that cannot be read is
// never taken for MySQL's.
func TestListenerRefusalTexts(t *testing.T) {
	f := startFakeServer(t, "rsa")
	open := func() error {
		creds := &storedCreds{proto.ConnectParams{User: "u", Password: fakeTestPassword, Host: "127.0.0.1", Port: f.port()}}
		db, err := NewHost(Layout{DataDir: "/"}, nil, creds, nil, nil).Open(context.Background())
		if err == nil {
			db.Close()
			t.Fatal("logged in to the fake server")
		}
		return err
	}
	owner := uint32(os.Geteuid())
	if owner == 0 {
		owner = foreignUID
	}
	want := fmt.Sprintf(textForeignListener, f.ln.Addr(), accountName(owner))
	if err := open(); !errors.Is(err, errListenerRefused) || !strings.Contains(err.Error(), want) {
		t.Errorf("foreign listener: %v\nwant %s", err, want)
	}

	old := socketTables
	defer func() { socketTables = old }()
	for name, tables := range map[string][]string{
		"no entry":   {"/dev/null"},
		"unreadable": {t.TempDir()},
	} {
		socketTables = tables
		err := open()
		if !errors.Is(err, errListenerRefused) || !strings.Contains(err.Error(), "tidak bisa dipastikan") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, got, _ := f.seen(); len(got) != 0 {
		t.Errorf("the fake server received %d bytes", len(got))
	}
}

func TestSocketTableAddresses(t *testing.T) {
	if binary.NativeEndian.Uint16([]byte{1, 0}) != 1 {
		t.Skip("the samples are from a little-endian machine")
	}
	for in, want := range map[string]string{
		"0100007F:0CEA":                         "127.0.0.1:3306",
		"0000000000000000FFFF00000100007F:0CEA": "127.0.0.1:3306",
		"00000000000000000000000001000000:0CEA": "[::1]:3306",
		"0500000A:D431":                         "10.0.0.5:54321",
	} {
		if a, ok := tableAddr(in); !ok || a.String() != want {
			t.Errorf("%s: %v %v, want %s", in, a, ok, want)
		}
	}
	for _, in := range []string{"", "local_address", "0100007F", "01:1", "zz00007F:0CEA"} {
		if a, ok := tableAddr(in); ok {
			t.Errorf("%q read as %v", in, a)
		}
	}
}

// Only the server's groups name the account mysqld runs under.
func TestServerUserOptions(t *testing.T) {
	got := serverUserOptions("[client]\nuser=ops\n[mysqld]\nuser = mysqldb # akun\n#user=x\n[mysqld_multi]\nuser=multi\n" +
		"[mysqld_safe]\nuser=\"safe\"\n[mysql]\nuser=ops2\n[mysqld-8.0]\nuser=mysql8\n")
	if want := []string{"mysqldb", "safe", "mysql8"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// A connection in IPv6 form and one to an address of the machine's own
// are found in the tables like one to 127.0.0.1.
func TestPeerSocketUID(t *testing.T) {
	for _, c := range []struct{ listen, dial string }{{"127.0.0.1", "127.0.0.1"}, {"::", "127.0.0.1"}, {"::1", "::1"}} {
		ln, err := net.Listen("tcp", net.JoinHostPort(c.listen, "0"))
		if err != nil {
			t.Logf("%s: %v (skipped)", c.listen, err)
			continue
		}
		cl, err := net.Dial("tcp", net.JoinHostPort(c.dial, strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := peerSocketUID(cl); !errors.Is(err, errNoSocketEntry) {
			t.Errorf("%s: a connection nobody accepted has an owner: %v", c.listen, err)
		}
		sc, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		if uid, err := peerSocketUID(cl); err != nil || uid != uint32(os.Geteuid()) {
			t.Errorf("%s: uid %d, %v", c.listen, uid, err)
		}
		t.Logf("%s: owner read in %v", c.listen, time.Since(start))
		sc.Close()
		cl.Close()
		ln.Close()
	}
}

// The health report says the agent did not log in: neither that MySQL does
// not answer, nor anything the panel reads as a dead master.
func TestSnapshotOfRefusedListener(t *testing.T) {
	f := startFakeServer(t, "rsa")
	creds := &storedCreds{proto.ConnectParams{User: "u", Password: fakeTestPassword, Host: "127.0.0.1", Port: f.port()}}
	h := NewHost(Layout{DataDir: "/", Socket: "/nonexistent/mysql.sock"}, nil, creds, nil, nil)
	d := &Driver{Host: h, Creds: creds}
	s := d.Snapshot(context.Background())
	if s.MySQLOK || !s.MySQLRefused || strings.Contains(s.MySQLError, "tidak menjawab") || !strings.Contains(s.MySQLError, "Hubungkan MySQL") {
		t.Errorf("refused listener: ok %v refused %v error %q", s.MySQLOK, s.MySQLRefused, s.MySQLError)
	}
	p, err := LoadPins(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if ev := evidenceFromSnapshotLocked(s, p); ev.Kind != EvidenceUnreadable || strings.Contains(ev.Err.Error(), "tidak menjawab") {
		t.Errorf("evidence = %+v", ev)
	}
	if ev := ReadReplicaEvidence(context.Background(), h, p); ev.Kind != EvidenceUnreadable || strings.Contains(ev.Err.Error(), "tidak menjawab") {
		t.Errorf("CLI evidence = %+v", ev)
	}
	// Nobody listens: MySQL does not answer, as before.
	f.ln.Close()
	if s := d.Snapshot(context.Background()); s.MySQLRefused || !strings.HasPrefix(s.MySQLError, "MySQL tidak menjawab: ") {
		t.Errorf("closed port: refused %v error %q", s.MySQLRefused, s.MySQLError)
	}
}

// Every place that shows a refusal cuts it at 300 characters after a label
// at the most: the way out stands before that, for the longest addresses and
// account names.
func TestListenerRefusalNamesTheExitFirst(t *testing.T) {
	addr := "[2001:db8:aaaa:bbbb:cccc:dddd:eeee:ffff]:33060"
	for name, text := range map[string]string{
		"P491": fmt.Sprintf(textForeignListener, addr, "proxysql-monitor"),
		"P492": fmt.Sprintf(textUnknownListener, addr, errNoSocketEntry),
	} {
		for _, exit := range []string{"Hubungkan MySQL", "Host dan Port", "sudo ss -ltnp"} {
			if i := strings.Index(text, exit); i < 0 || i+len(exit) > 240 || strings.Index(text, addr) < i {
				t.Errorf("%s: %q ends at %d, want within 240: %s", name, exit, i+len(exit), text)
			}
		}
	}
}
