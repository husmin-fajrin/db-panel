package mysql

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The process check against a made-up /proc. None of these tests starts a
// mysqld; run them by name.

type fakeProc struct {
	t       *testing.T
	root    string // the fake /proc
	dataDir string
	other   string // another directory
	pidFile string
	layout  Layout
	probe   processProbe
}

func newFakeProc(t *testing.T) *fakeProc {
	t.Helper()
	dir := t.TempDir()
	f := &fakeProc{t: t, root: filepath.Join(dir, "proc"), dataDir: filepath.Join(dir, "data"),
		other: filepath.Join(dir, "other"), pidFile: filepath.Join(dir, "mysqld.pid")}
	for _, d := range []string{f.root, f.dataDir, f.other} {
		f.must(os.Mkdir(d, 0o755))
	}
	f.layout = Layout{DataDir: f.dataDir, PIDFile: f.pidFile}
	f.probe = processProbe{
		procDir: f.root,
		peerPID: func(net.Conn) (int, error) { return 100, nil },
		inode:   func(net.Conn) (string, error) { return "555", nil },
		open:    func(net.Conn) bool { return true },
		mainPID: func(context.Context, Layout) (int, error) { return 0, nil },
	}
	return f
}

func (f *fakeProc) must(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeProc) dir(pid int) string { return filepath.Join(f.root, strconv.Itoa(pid)) }

func (f *fakeProc) stat(pid int, start string) {
	f.t.Helper()
	line := strconv.Itoa(pid) + " (a) b) S 1 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 " + start + " 0 0\n"
	f.must(os.WriteFile(filepath.Join(f.dir(pid), "stat"), []byte(line), 0o644))
}

// unreadable adds pid named comm whose descriptors cannot be listed.
func (f *fakeProc) unreadable(pid int, comm string) {
	f.t.Helper()
	f.must(os.MkdirAll(f.dir(pid), 0o755))
	f.must(os.WriteFile(filepath.Join(f.dir(pid), "comm"), []byte(comm+"\n"), 0o644))
	f.must(os.WriteFile(filepath.Join(f.dir(pid), "fd"), nil, 0o644)) // ENOTDIR
}

// process adds pid named comm in cwd, holding the sockets.
func (f *fakeProc) process(pid int, comm, cwd string, inodes ...string) {
	f.t.Helper()
	f.must(os.MkdirAll(filepath.Join(f.dir(pid), "fd"), 0o755))
	f.must(os.WriteFile(filepath.Join(f.dir(pid), "comm"), []byte(comm+"\n"), 0o644))
	f.must(os.Symlink(cwd, filepath.Join(f.dir(pid), "cwd")))
	f.must(os.Symlink("/dev/null", filepath.Join(f.dir(pid), "fd", "0")))
	for i, n := range inodes {
		f.must(os.Symlink("socket:["+n+"]", filepath.Join(f.dir(pid), "fd", strconv.Itoa(i+3))))
	}
	f.stat(pid, "7000")
}

func (f *fakeProc) want(c net.Conn, result, reason string) {
	f.t.Helper()
	got, why := f.probe.check(context.Background(), f.layout, c)
	if got != result || why != reason {
		f.t.Errorf("check = %q, %q; want %q, %q", got, why, result, reason)
	}
}

var (
	fakeUnix = &net.UnixConn{}
	fakeTCP  = &net.TCPConn{}
)

func TestProcessCheckSame(t *testing.T) {
	for name, c := range map[string]net.Conn{"unix": fakeUnix, "tcp": fakeTCP} {
		t.Run(name, func(t *testing.T) {
			f := newFakeProc(t)
			f.process(100, "mysqld", f.dataDir, "555")
			f.want(c, proto.ProcessSame, proto.ProcessReasonDataDir)
		})
	}
	t.Run("symlinked data directory", func(t *testing.T) {
		f := newFakeProc(t)
		link := f.dataDir + "-link"
		f.must(os.Symlink(f.dataDir, link))
		f.layout.DataDir = link
		f.process(100, "mysqld", f.dataDir)
		f.want(fakeUnix, proto.ProcessSame, proto.ProcessReasonDataDir)
	})
	t.Run("pid file", func(t *testing.T) {
		f := newFakeProc(t)
		f.process(100, "mysqld", f.other)
		f.must(os.WriteFile(f.pidFile, []byte("100\n"), 0o644))
		f.want(fakeUnix, proto.ProcessSame, proto.ProcessReasonServicePID)
	})
	t.Run("systemd MainPID", func(t *testing.T) {
		f := newFakeProc(t)
		f.layout.ServiceKind = ServiceSystemd
		f.probe.mainPID = func(context.Context, Layout) (int, error) { return 100, nil }
		f.process(100, "mysqld", f.other)
		f.want(fakeUnix, proto.ProcessSame, proto.ProcessReasonServicePID)
	})
	t.Run("one of two holders", func(t *testing.T) {
		f := newFakeProc(t)
		f.process(99, "helper", f.other, "555")
		f.process(100, "mysqld", f.dataDir, "555")
		f.want(fakeTCP, proto.ProcessSame, proto.ProcessReasonDataDir)
	})
}

func TestProcessCheckDifferent(t *testing.T) {
	t.Run("another mysqld", func(t *testing.T) {
		f := newFakeProc(t)
		f.process(100, "mysqld", f.other, "555")
		f.want(fakeUnix, proto.ProcessDifferent, proto.ProcessReasonOtherDataDir)
		f.want(fakeTCP, proto.ProcessDifferent, proto.ProcessReasonOtherDataDir)
		// A pid file that names another process changes nothing.
		f.must(os.WriteFile(f.pidFile, []byte("4242\n"), 0o644))
		f.want(fakeUnix, proto.ProcessDifferent, proto.ProcessReasonOtherDataDir)
	})
	// A process root cannot look into (a protected init) that is no mysqld
	// does not take back what the holder shows.
	t.Run("an unrelated process unreadable", func(t *testing.T) {
		f := newFakeProc(t)
		f.process(100, "docker-proxy", f.other, "555")
		f.unreadable(1, "init")
		f.want(fakeTCP, proto.ProcessDifferent, proto.ProcessReasonNotMysqld)
	})
	t.Run("holder is not mysqld", func(t *testing.T) {
		f := newFakeProc(t)
		f.process(100, "docker-proxy", f.other, "555")
		f.want(fakeTCP, proto.ProcessDifferent, proto.ProcessReasonNotMysqld)
	})
}

func TestProcessCheckUnknown(t *testing.T) {
	with := func(name string, c net.Conn, reason string, setup func(f *fakeProc)) {
		t.Run(name, func(t *testing.T) {
			f := newFakeProc(t)
			f.process(100, "mysqld", f.other, "555")
			setup(f)
			f.want(c, proto.ProcessUnknown, reason)
		})
	}
	with("no connection", nil, proto.ProcessReasonNoConnection, func(*fakeProc) {})
	with("closed", fakeUnix, proto.ProcessReasonNoConnection, func(f *fakeProc) {
		f.probe.open = func(net.Conn) bool { return false }
	})
	with("no socket row", fakeTCP, proto.ProcessReasonNoProcess, func(f *fakeProc) {
		f.probe.inode = func(net.Conn) (string, error) { return "", errNoSocketEntry }
	})
	with("socket table unreadable", fakeTCP, proto.ProcessReasonUnreadable, func(f *fakeProc) {
		f.probe.inode = func(net.Conn) (string, error) { return "", os.ErrPermission }
	})
	with("no holder", fakeTCP, proto.ProcessReasonNoProcess, func(f *fakeProc) {
		f.probe.inode = func(net.Conn) (string, error) { return "999", nil }
	})
	with("peer pid unreadable", fakeUnix, proto.ProcessReasonNoProcess, func(f *fakeProc) {
		f.probe.peerPID = func(net.Conn) (int, error) { return 0, errors.New("no") }
	})
	with("peer outside our pid namespace", fakeUnix, proto.ProcessReasonNoProcess, func(f *fakeProc) {
		f.probe.peerPID = func(net.Conn) (int, error) { return 0, nil }
	})
	with("no such process", fakeUnix, proto.ProcessReasonGone, func(f *fakeProc) {
		f.must(os.RemoveAll(f.dir(100)))
	})
	with("cwd unreadable", fakeUnix, proto.ProcessReasonUnreadable, func(f *fakeProc) {
		cwd := filepath.Join(f.dir(100), "cwd")
		f.must(os.Remove(cwd))
		f.must(os.Symlink("cwd", cwd)) // ELOOP
	})
	with("a mysqld's descriptors unreadable", fakeTCP, proto.ProcessReasonUnreadable, func(f *fakeProc) {
		f.unreadable(101, "mysqld")
	})
	with("an unreadable process and no holder", fakeTCP, proto.ProcessReasonUnreadable, func(f *fakeProc) {
		f.unreadable(101, "init")
		f.probe.inode = func(net.Conn) (string, error) { return "999", nil }
	})
	with("pid dies mid-check", fakeUnix, proto.ProcessReasonGone, func(f *fakeProc) {
		f.probe.afterRead = func() { f.must(os.RemoveAll(f.dir(100))) }
	})
	with("pid reused mid-check", fakeUnix, proto.ProcessReasonGone, func(f *fakeProc) {
		f.probe.afterRead = func() { f.stat(100, "9000") }
	})
	with("socket closed mid-check", fakeTCP, proto.ProcessReasonGone, func(f *fakeProc) {
		f.probe.afterRead = func() { f.must(os.Remove(filepath.Join(f.dir(100), "fd", "3"))) }
	})
	with("connection closed mid-check", fakeUnix, proto.ProcessReasonNoConnection, func(f *fakeProc) {
		closed := false
		f.probe.open = func(net.Conn) bool { return !closed }
		f.probe.afterRead = func() { closed = true }
	})
	with("data directory not set", fakeUnix, proto.ProcessReasonNoDataDir, func(f *fakeProc) {
		f.layout.DataDir = ""
	})
	with("data directory missing", fakeUnix, proto.ProcessReasonNoDataDir, func(f *fakeProc) {
		f.layout.DataDir = f.other + "-missing"
	})
	with("pid file unreadable", fakeUnix, proto.ProcessReasonServiceUnset, func(f *fakeProc) {
		f.must(os.WriteFile(f.pidFile, []byte("not a pid"), 0o644))
	})
	with("pid file is a FIFO", fakeUnix, proto.ProcessReasonServiceUnset, func(f *fakeProc) {
		f.must(syscall.Mkfifo(f.pidFile, 0o644))
	})
	with("MainPID unreadable", fakeUnix, proto.ProcessReasonServiceUnset, func(f *fakeProc) {
		f.layout.ServiceKind = ServiceSystemd
		f.probe.mainPID = func(context.Context, Layout) (int, error) { return 0, errors.New("no bus") }
	})
}

// A check that panics or hangs answers unknown; while one hangs, no other
// is started.
func TestProcessCheckBounded(t *testing.T) {
	oldRun, oldWait := runProcessCheck, processCheckWait
	defer func() { runProcessCheck, processCheckWait = oldRun, oldWait }()

	d := &Driver{}
	runProcessCheck = func(context.Context, *Driver, Layout, net.Conn) (string, string) { panic("boom") }
	if r, why := d.processCheck(context.Background(), Layout{}, nil); r != proto.ProcessUnknown || why != proto.ProcessReasonError {
		t.Errorf("after a panic: %q, %q", r, why)
	}

	release, started := make(chan struct{}), make(chan struct{}, 2)
	runProcessCheck = func(context.Context, *Driver, Layout, net.Conn) (string, string) {
		started <- struct{}{}
		<-release
		return proto.ProcessSame, proto.ProcessReasonDataDir
	}
	processCheckWait = 50 * time.Millisecond
	for range 2 {
		if r, why := d.processCheck(context.Background(), Layout{}, nil); r != proto.ProcessUnknown || why != proto.ProcessReasonTimeout {
			t.Errorf("while hung: %q, %q", r, why)
		}
	}
	close(release)
	if n := len(started); n != 1 {
		t.Errorf("checks started while one hung = %d, want 1", n)
	}
}
