package mysql

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
	fresh   func() (Layout, error) // nil: the layout read again is layout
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
	f.probe.layout = func(context.Context, Layout) (Layout, error) {
		if f.fresh != nil {
			return f.fresh()
		}
		return f.layout, nil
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
	f.cmdline(pid, "/usr/sbin/mysqld", "--defaults-file=/elsewhere/my.cnf")
}

func (f *fakeProc) parent(pid, parent int) {
	f.t.Helper()
	line := fmt.Sprintf("%d (a b) S %d 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 7000 0 0\n", pid, parent)
	f.must(os.WriteFile(filepath.Join(f.dir(pid), "stat"), []byte(line), 0o644))
}

func (f *fakeProc) cmdline(pid int, args ...string) {
	f.t.Helper()
	f.must(os.WriteFile(filepath.Join(f.dir(pid), "cmdline"), []byte(strings.Join(args, "\x00")+"\x00"), 0o644))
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
	// I2a: the data directory moved since the agent read the layout.
	t.Run("moved data directory", func(t *testing.T) {
		f := newFakeProc(t)
		moved := f.layout
		moved.DataDir = f.other
		f.fresh = func() (Layout, error) { return moved, nil }
		f.process(100, "mysqld", f.other)
		f.want(fakeUnix, proto.ProcessSame, proto.ProcessReasonDataDir)
		f.must(os.RemoveAll(f.dataDir)) // the old folder gone too
		f.want(fakeUnix, proto.ProcessSame, proto.ProcessReasonDataDir)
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
	// With systemd's main process read, the pid file is not asked.
	t.Run("the pid file beside a main process", func(t *testing.T) {
		f := newFakeProc(t)
		f.layout.ServiceKind = ServiceSystemd
		f.probe.mainPID = func(context.Context, Layout) (int, error) { return 4242, nil }
		f.process(100, "mysqld", f.other)
		f.must(os.WriteFile(f.pidFile, []byte("100\n"), 0o644))
		f.want(fakeUnix, proto.ProcessDifferent, proto.ProcessReasonOtherDataDir)
		f.must(os.WriteFile(f.pidFile, []byte("garbage"), 0o644))
		f.want(fakeUnix, proto.ProcessDifferent, proto.ProcessReasonOtherDataDir)
	})
	// The service is down (MainPID 0): a mysqld that wrote its pid file is
	// still not it.
	t.Run("pid file of a service that is down", func(t *testing.T) {
		f := newFakeProc(t)
		f.layout.ServiceKind = ServiceSystemd
		f.process(100, "mysqld", f.other)
		f.must(os.WriteFile(f.pidFile, []byte("100\n"), 0o644))
		f.want(fakeUnix, proto.ProcessDifferent, proto.ProcessReasonOtherDataDir)
	})
	// Where MainPID was read, the process's own start options are not asked:
	// a second mysqld run by hand, the service alive or dead.
	t.Run("hand-run under systemd", func(t *testing.T) {
		for _, main := range []int{0, 4242} {
			f := newFakeProc(t)
			f.layout.ServiceKind = ServiceSystemd
			f.probe.mainPID = func(context.Context, Layout) (int, error) { return main, nil }
			f.process(100, "mysqld", f.other)
			f.parent(100, 1)
			if main > 0 {
				f.process(main, "mysqld", f.dataDir)
			}
			f.cmdline(100, "mysqld", "--datadir="+f.other)
			f.want(fakeUnix, proto.ProcessDifferent, proto.ProcessReasonOtherDataDir)
		}
	})
	// A second instance with its own option file, whatever else it says.
	t.Run("own option file and data directory", func(t *testing.T) {
		f := newFakeProc(t)
		f.process(100, "mysqld", f.other)
		f.cmdline(100, "mysqld", "--defaults-file="+f.other+"/my.cnf", "--datadir="+f.other)
		f.want(fakeUnix, proto.ProcessDifferent, proto.ProcessReasonOtherDataDir)
		f.cmdline(100, "mysqld", "--no-defaults", "--datadir="+f.other)
		f.want(fakeUnix, proto.ProcessDifferent, proto.ProcessReasonOtherDataDir)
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
	// I1: the pid file never says same. A mysqld started by hand from the
	// service's option file writes it.
	with("only the pid file names it", fakeUnix, proto.ProcessReasonPIDFileOnly, func(f *fakeProc) {
		f.must(os.WriteFile(f.pidFile, []byte("100\n"), 0o644))
	})
	with("only the pid file of the layout read again names it", fakeUnix, proto.ProcessReasonPIDFileOnly, func(f *fakeProc) {
		moved := f.layout
		moved.PIDFile = f.pidFile + "-new"
		f.must(os.WriteFile(moved.PIDFile, []byte("100\n"), 0o644))
		f.fresh = func() (Layout, error) { return moved, nil }
	})
	with("pid file names it, no data directory", fakeUnix, proto.ProcessReasonNoDataDir, func(f *fakeProc) {
		f.must(os.WriteFile(f.pidFile, []byte("100\n"), 0o644))
		f.layout.DataDir = ""
	})
	// A descendant of the service's main process (mysqld_safe's mysqld) is
	// never "different".
	for name, chain := range map[string][]int{"child": {50}, "grandchild": {60, 50}} {
		with(name+" of the service's main process", fakeUnix, proto.ProcessReasonStartOptions, func(f *fakeProc) {
			f.layout.ServiceKind = ServiceSystemd
			f.probe.mainPID = func(context.Context, Layout) (int, error) { return 50, nil }
			pid := 100
			for _, up := range chain {
				f.process(up, "mysqld_safe", f.other)
				f.parent(pid, up)
				pid = up
			}
		})
	}
	// I2: a command line that names the directory itself, on the service's
	// option files, is not proof of another MySQL.
	with("data directory given on the command line", fakeUnix, proto.ProcessReasonStartOptions, func(f *fakeProc) {
		f.cmdline(100, "/usr/sbin/mysqld", "--user=mysql", "--datadir="+f.other)
	})
	with("an extra option file", fakeUnix, proto.ProcessReasonStartOptions, func(f *fakeProc) {
		f.cmdline(100, "mysqld", "--defaults-extra-file=/x.cnf")
	})
	with("the service's option file and a data directory of its own", fakeUnix, proto.ProcessReasonStartOptions, func(f *fakeProc) {
		cnf := filepath.Join(f.other, "my.cnf")
		f.must(os.WriteFile(cnf, nil, 0o644))
		f.layout.ConfigFiles = []string{cnf}
		f.cmdline(100, "mysqld", "--defaults-file="+cnf, "--datadir", f.other)
	})
	with("a relative data directory", fakeUnix, proto.ProcessReasonStartOptions, func(f *fakeProc) {
		f.cmdline(100, "mysqld", "--datadir=data")
	})
	with("no command line", fakeUnix, proto.ProcessReasonStartOptions, func(f *fakeProc) {
		f.must(os.WriteFile(filepath.Join(f.dir(100), "cmdline"), nil, 0o644))
	})
	with("command line too long", fakeUnix, proto.ProcessReasonUnreadable, func(f *fakeProc) {
		f.cmdline(100, "mysqld", strings.Repeat("x", maxCmdline))
	})
	with("the layout cannot be read again", fakeUnix, proto.ProcessReasonNoDataDir, func(f *fakeProc) {
		f.fresh = func() (Layout, error) { return Layout{}, errors.New("no mysqld") }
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
	runProcessCheck = func(context.Context, *Driver, Layout, net.Conn, *processSeen) (string, string) { panic("boom") }
	if r, why := d.processCheck(context.Background(), Layout{}, nil); r != proto.ProcessUnknown || why != proto.ProcessReasonError {
		t.Errorf("after a panic: %q, %q", r, why)
	}

	release, started := make(chan struct{}), make(chan struct{}, 2)
	runProcessCheck = func(context.Context, *Driver, Layout, net.Conn, *processSeen) (string, string) {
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

// The answer is logged once for each change of it, with what decided, and
// never with the process's command line.
func TestProcessCheckLoggedOncePerChange(t *testing.T) {
	oldRun := runProcessCheck
	defer func() { runProcessCheck = oldRun }()
	var out strings.Builder
	d := &Driver{Logger: slog.New(slog.NewTextHandler(&out, nil))}
	f := newFakeProc(t)
	f.process(100, "mysqld", f.other, "555")
	f.cmdline(100, "mysqld", "--defaults-file=/x", "--password=rahasia")
	runProcessCheck = func(ctx context.Context, _ *Driver, l Layout, c net.Conn, seen *processSeen) (string, string) {
		p := f.probe
		p.seen = seen
		return p.check(ctx, l, c)
	}
	for range 3 {
		d.processCheck(context.Background(), f.layout, fakeUnix)
	}
	line := out.String()
	if n := strings.Count(line, "\n"); n != 1 {
		t.Fatalf("lines after three equal answers = %d:\n%s", n, line)
	}
	for _, want := range []string{"level=WARN", "answer=different", "reason=other_data_dir", "source=holder",
		"pid=100", "comm=mysqld", f.other, f.dataDir, "cwd_id=", "datadir_id=", "main_pid=0", "pid_file_pid=0"} {
		if !strings.Contains(line, want) {
			t.Errorf("line lacks %q: %s", want, line)
		}
	}
	if strings.Contains(line, "rahasia") {
		t.Errorf("the command line is in the log: %s", line)
	}
	// A name made to forge a line stays inside its value.
	f.must(os.WriteFile(filepath.Join(f.dir(100), "comm"), []byte("x\nanswer=same\n"), 0o644))
	out.Reset()
	d.procLogged.Store("")
	d.processCheck(context.Background(), f.layout, fakeUnix)
	if n := strings.Count(out.String(), "\n"); n != 1 || !strings.Contains(out.String(), `comm="x\nanswer=same"`) {
		t.Errorf("hostile name:\n%s", out.String())
	}
	out.Reset()
	d.procLogged.Store("different/not_mysqld")
	f.must(os.WriteFile(filepath.Join(f.dir(100), "comm"), []byte("mysqld\n"), 0o644))
	f.layout.DataDir = f.other
	d.processCheck(context.Background(), f.layout, fakeUnix)
	d.processCheck(context.Background(), f.layout, fakeUnix)
	if n := strings.Count(out.String(), "\n"); n != 1 || !strings.Contains(out.String(), "answer=same") {
		t.Errorf("lines after the change = %d:\n%s", n, out.String())
	}
}

// The second reading is made once for what was observed, not on every
// report: again only when the process, its directory or an option file
// changes.
func TestProcessCheckRereadOnce(t *testing.T) {
	f := newFakeProc(t)
	etc := t.TempDir()
	inc := filepath.Join(etc, "conf.d")
	f.must(os.Mkdir(inc, 0o755))
	cnf, part := filepath.Join(etc, "my.cnf"), filepath.Join(inc, "mysqld.cnf")
	f.must(os.WriteFile(cnf, []byte("!includedir "+inc+"/\n"), 0o644))
	f.must(os.WriteFile(part, []byte("[mysqld]\n"), 0o644))
	f.layout.ConfigFile, f.layout.ConfigFiles = cnf, []string{cnf}
	reads, fail := 0, false
	f.fresh = func() (Layout, error) {
		reads++
		if fail {
			return Layout{}, errors.New("bad option file")
		}
		return f.layout, nil
	}
	f.probe.reread = &rereadCache{}
	f.process(100, "mysqld", f.other)
	check := func(want int, reason string) {
		t.Helper()
		result := proto.ProcessDifferent
		if reason != proto.ProcessReasonOtherDataDir {
			result = proto.ProcessUnknown
		}
		for range 3 {
			f.want(fakeUnix, result, reason)
		}
		if reads != want {
			t.Errorf("readings = %d, want %d", reads, want)
		}
	}
	check(1, proto.ProcessReasonOtherDataDir)
	// An edit of an included file in place.
	f.must(os.WriteFile(part, []byte("[mysqld]\nport=3307\n"), 0o644))
	check(2, proto.ProcessReasonOtherDataDir)
	// Another directory for the process.
	third := t.TempDir()
	f.must(os.Remove(filepath.Join(f.probe.procDir, "100", "cwd")))
	f.must(os.Symlink(third, filepath.Join(f.probe.procDir, "100", "cwd")))
	check(3, proto.ProcessReasonOtherDataDir)
	// A failed reading is kept too, for its back-off.
	fail = true
	f.must(os.WriteFile(part, []byte("x\n"), 0o644))
	check(4, proto.ProcessReasonNoDataDir)
}

// A failed second reading is not kept for good: it is made again after a
// back-off that doubles up to a bound, and one that succeeds opens the
// answer it held back.
func TestProcessCheckRereadRetriesFailure(t *testing.T) {
	f := newFakeProc(t)
	reads, fail := 0, true
	f.fresh = func() (Layout, error) {
		reads++
		if fail {
			return Layout{}, errors.New("bad option file")
		}
		return f.layout, nil
	}
	now := time.Unix(1_000_000, 0)
	f.probe.reread = &rereadCache{now: func() time.Time { return now }}
	f.process(100, "mysqld", f.other)
	// after lets d pass, then asks twice: want readings in all.
	after := func(d time.Duration, want int) {
		t.Helper()
		now = now.Add(d)
		for range 2 {
			f.want(fakeUnix, proto.ProcessUnknown, proto.ProcessReasonNoDataDir)
		}
		if reads != want {
			t.Errorf("after %v: readings = %d, want %d", d, reads, want)
		}
	}
	after(0, 1)
	wait := rereadRetryMin
	for n := 2; wait < rereadRetryMax; n++ {
		after(wait-time.Second, n-1)
		after(time.Second, n)
		wait = min(2*wait, rereadRetryMax)
	}
	// At the bound it stays there.
	n := reads
	after(rereadRetryMax-time.Second, n)
	after(time.Second, n+1)
	after(rereadRetryMax, n+2)

	fail = false
	now = now.Add(rereadRetryMax)
	for range 3 {
		f.want(fakeUnix, proto.ProcessDifferent, proto.ProcessReasonOtherDataDir)
	}
	if reads != n+3 {
		t.Errorf("readings = %d, want %d: a good reading is kept", reads, n+3)
	}
	// What failed before does not lengthen the next failure's back-off.
	fail = true
	f.process(101, "mysqld", f.other)
	f.probe.peerPID = func(net.Conn) (int, error) { return 101, nil }
	after(0, n+4)
	after(rereadRetryMin, n+5)
}

func TestProcessCheckLayoutWithOptions(t *testing.T) {
	l := Layout{DataDir: "/var/lib/mysql", PIDFile: "/var/lib/mysql/h.pid"}
	for _, c := range []struct{ dataDir, pidFile, wantData, wantPID string }{
		{"", "", "/var/lib/mysql", "/var/lib/mysql/h.pid"},
		{"/srv/db/", "", "/srv/db", "/srv/db/h.pid"},
		{"/srv/db", "/run/m.pid", "/srv/db", "/run/m.pid"},
		{"/srv/db", "m.pid", "/srv/db", "/srv/db/m.pid"},
		{"data", "", "", "/var/lib/mysql/h.pid"},
	} {
		got := withOptions(l, c.dataDir, c.pidFile)
		if got.DataDir != c.wantData || got.PIDFile != c.wantPID {
			t.Errorf("withOptions(%q, %q) = %q, %q; want %q, %q", c.dataDir, c.pidFile, got.DataDir, got.PIDFile, c.wantData, c.wantPID)
		}
	}
}
