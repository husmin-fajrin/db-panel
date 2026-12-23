package agent

import (
	"bufio"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net"
	"os"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	drv "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// portHost is a MySQL whose stored TCP address is answered by another
// program: the refusal is the real one, from a listener under another uid.
type portHost struct {
	mysql.Host
	name  string
	err   error
	opens *[]string
}

func (h portHost) Open(context.Context) (*sql.DB, error) {
	*h.opens = append(*h.opens, h.name)
	if h.err != nil {
		return nil, h.err
	}
	return sql.OpenDB(noConnector{}), nil
}
func (h portHost) Layout() mysql.Layout { return mysql.Layout{Socket: "/run/mysqld/mysqld.sock"} }

// noConnector is a pool that never connects.
type noConnector struct{}

func (noConnector) Connect(context.Context) (driver.Conn, error) { return nil, errors.New("no server") }
func (noConnector) Driver() driver.Driver                        { return nil }

// listenerRefusal is the error of a login refused by the listener check.
func listenerRefusal(t *testing.T) error {
	t.Helper()
	port := foreignForwarder(t, "")
	h := mysql.NewHost(mysql.Layout{DataDir: "/"}, nil,
		fixedCreds{proto.ConnectParams{User: "u", Password: "x", Host: "127.0.0.1", Port: port}}, nil, nil)
	db, err := h.Open(context.Background())
	if err == nil {
		db.Close()
	}
	if !mysql.ListenerRefused(err) {
		t.Fatalf("login = %v, want the listener's refusal", err)
	}
	return err
}

type fixedCreds struct{ p proto.ConnectParams }

func (c fixedCreds) Load() (proto.ConnectParams, bool, error) { return c.p, true, nil }
func (c fixedCreds) Save(proto.ConnectParams) error           { return errors.New("not saved") }
func (c fixedCreds) Clear() error                             { return errors.New("not cleared") }

// foreignForwarder answers on a port of 127.0.0.1 under a uid that is not
// MySQL's: with a MySQL greeting of its own, or, with a socket, as a
// forwarder to the MySQL on it. It answers its port.
func foreignForwarder(t *testing.T, socket string) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if os.Geteuid() == 0 {
			// The accepted socket belongs to the thread's file system uid;
			// the thread ends with this goroutine.
			runtime.LockOSThread()
			syscall.RawSyscall(syscall.SYS_SETFSUID, 54321, 0, 0)
		}
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				if socket == "" {
					c.SetDeadline(time.Now().Add(5 * time.Second))
					c.Write([]byte("\x4a\x00\x00\x00\x0a8.0.46\x00\x09\x00\x00\x00abcdefgh\x00\xff\xf7\xff\x02\x00\xff\xdf\x15" +
						"\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00ijklmnopqrst\x00caching_sha2_password\x00"))
					c.Read(make([]byte, 1))
					return
				}
				s, err := net.Dial("unix", socket)
				if err != nil {
					return
				}
				defer s.Close()
				go func() { copyConn(s, c) }()
				copyConn(c, s)
			}()
		}
	}()
	t.Cleanup(func() { ln.Close(); <-done })
	return ln.Addr().(*net.TCPAddr).Port
}

func copyConn(dst, src net.Conn) {
	b := make([]byte, 32<<10)
	for {
		n, err := src.Read(b)
		if n > 0 {
			if _, werr := dst.Write(b[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// TestUnlockReachMySQL: only a refused listener makes unlock-master try the
// socket: with the stored account, with root without a password, then with
// the password root types; with --ya nothing is asked. Every failure names
// one command, and the login found serves the rest of the command only.
func TestUnlockReachMySQL(t *testing.T) {
	refusal := listenerRefusal(t)
	denied := &drv.MySQLError{Number: 1045, Message: "Access denied"}
	down := errors.New("dial unix /run/mysqld/mysqld.sock: connect: no such file or directory")
	const cmd = "sudo dbpanel agent unlock-master"
	for _, tc := range []struct {
		name           string
		tcp            error
		stored, root   error
		typed          error
		yes            bool
		in             string
		ok             bool
		opens          string
		stdout, stderr string
	}{
		{name: "the stored address works", ok: true, opens: "tcp"},
		{name: "MySQL does not answer: the old flow", tcp: down, ok: true, opens: "tcp"},
		{name: "stored account", tcp: refusal, ok: true, opens: "tcp stored", stdout: "lewat soket"},
		{name: "root without a password", tcp: refusal, stored: denied, ok: true, opens: "tcp stored root", stdout: "lewat soket"},
		{name: "root's password", tcp: refusal, stored: denied, root: denied, in: "rahasia\n", ok: true,
			opens: "tcp stored root root:rahasia", stdout: "Kata sandi root MySQL: "},
		{name: "wrong password", tcp: refusal, stored: denied, root: denied, typed: denied, in: "salah\n",
			opens: "tcp stored root root:salah", stderr: "jalankan lagi: " + cmd},
		{name: "--ya never asks", tcp: refusal, stored: denied, root: denied, yes: true, in: "rahasia\n",
			opens: "tcp stored root", stderr: "tanpa --ya: " + cmd},
		{name: "socket unreachable", tcp: refusal, stored: down, opens: "tcp stored", stderr: "jalankan lagi: " + cmd},
		{name: "socket of another program", tcp: refusal, stored: &mysql.SocketOwnerError{Account: "ops"}, in: "rahasia\n",
			opens: "tcp stored", stderr: "sudo ss -xlp"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var opens []string
			h := portHost{name: "tcp", err: tc.tcp, opens: &opens}
			setVar(t, &cliMySQLHost, func(string) (mysql.Host, error) { return h, nil })
			setVar(t, &unlockSocketHost, func(_ mysql.Host, root bool, pw string) (mysql.Host, bool, error) {
				switch {
				case !root:
					return portHost{name: "stored", err: tc.stored, opens: &opens}, true, nil
				case pw == "":
					return portHost{name: "root", err: tc.root, opens: &opens}, true, nil
				}
				return portHost{name: "root:" + pw, err: tc.typed, opens: &opens}, true, nil
			})
			var out, errOut strings.Builder
			in := strings.NewReader(tc.in)
			restore, ok := unlockReachMySQL("x", tc.yes, in, bufio.NewReader(in), &out, &errOut)
			if ok != tc.ok || strings.Join(opens, " ") != tc.opens {
				t.Fatalf("ok %v opens %q, want %v %q; stdout %q stderr %q", ok, opens, tc.ok, tc.opens, out.String(), errOut.String())
			}
			if !strings.Contains(out.String(), tc.stdout) || !strings.Contains(errOut.String(), tc.stderr) {
				t.Errorf("stdout %q (want %q), stderr %q (want %q)", out.String(), tc.stdout, errOut.String(), tc.stderr)
			}
			if tc.ok != (errOut.Len() == 0) || strings.Contains(out.String()+errOut.String(), "rahasia") {
				t.Errorf("stdout %q stderr %q", out.String(), errOut.String())
			}
			if !tc.ok && strings.Count(errOut.String(), cmd) != 1 {
				t.Errorf("stderr does not name one command: %q", errOut.String())
			}
			// The rest of the command logs in with the host that worked.
			last := opens[len(opens)-1]
			if got, _ := cliMySQLHost("x"); tc.ok && tc.tcp != down && got.(portHost).name != last {
				t.Errorf("the command goes on with %q, want %q", got.(portHost).name, last)
			}
			restore()
			if got, _ := cliMySQLHost("x"); got.(portHost).name != "tcp" {
				t.Errorf("after the command cliMySQLHost is %q", got.(portHost).name)
			}
		})
	}
}

// TestUnlockMasterPastForeignPortReal: a locked master whose agent account
// goes through a forwarder under its own account: unlock-master opens it over
// the server's socket, with --ya and without a password.
func TestUnlockMasterPastForeignPortReal(t *testing.T) {
	r := newMarkerRig(t, markerRigOpts{marker: "dbp-nobody", role: "master"})
	if code, out, errOut := runMain("lock-master", "--dir", r.dir); code != 0 {
		t.Fatalf("lock-master = %d, %q, %q", code, out, errOut)
	}
	r.wantFlags(t, true, true)
	rigExec(t, r.db, "SET GLOBAL super_read_only = OFF", "CREATE USER 'adm'@'localhost' IDENTIFIED BY 'Sandi-Adm-1'",
		"GRANT ALL ON *.* TO 'adm'@'localhost' WITH GRANT OPTION", "SET GLOBAL super_read_only = ON")
	port := foreignForwarder(t, r.inst.Socket)
	h := r.inst.HostWith(fixedCreds{proto.ConnectParams{User: "adm", Password: "Sandi-Adm-1", Host: "127.0.0.1", Port: port}})
	setVar(t, &cliMySQLHost, func(string) (mysql.Host, error) { return h, nil })
	if _, err := h.Open(context.Background()); !mysql.ListenerRefused(err) {
		t.Fatalf("the stored address = %v, want refused: the test proves nothing", err)
	}
	code, out, errOut := runMain("unlock-master", "--ya", "--dir", r.dir)
	if code != 0 || !strings.Contains(out, "lewat soket "+r.inst.Socket) {
		t.Fatalf("unlock-master = %d, %q, %q; want 0 through the socket", code, out, errOut)
	}
	r.wantFlags(t, false, false)
	if _, locked, err := r.p.ReadLock(); locked || err != nil {
		t.Errorf("lock file after unlock-master: %v, %v", locked, err)
	}
	if got, err := cliMySQLHost(r.dir); err != nil || got != h {
		t.Errorf("cliMySQLHost not restored: %v, %v", got, err)
	}
}
