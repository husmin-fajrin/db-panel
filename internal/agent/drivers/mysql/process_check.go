package mysql

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Is the MySQL that answered the stored account this server's own MySQL?
//
// The agent knows MySQL by its address, but takes the start lock, the
// certificate files and the service from the installed mysqld's layout. So
// once per health report the process on the other end of the report's own
// connection is found, and judged:
//
//   - same: its working directory is the layout's data directory (device and
//     inode, never the path), or its pid is the service's (the layout's pid
//     file, or systemd's MainPID);
//   - different: a process was found and could be read, and it is neither;
//   - unknown: everything else. Unreadable is never same and never different.
//
// The answer is only reported (proto.HealthSnapshot.ProcessCheck): no login,
// command or job depends on it, and the check takes no lock.

const (
	// processCheckWaitMax bounds one check.
	processCheckWaitMax = 3 * time.Second
	mainPIDTimeout      = 2 * time.Second
	// maxPIDFile and maxProcFile bound what is read of one file.
	maxPIDFile  = 32
	maxProcFile = 4096
)

var processCheckWait = processCheckWaitMax // tests shorten it

// runProcessCheck is the check processCheck runs; tests replace it.
var runProcessCheck = func(ctx context.Context, d *Driver, l Layout, c net.Conn) (string, string) {
	return d.processProbe().check(ctx, l, c)
}

// dialled keeps the network connection the last login through a context
// carrying it was made on (dialledKey): the connection the check judges.
type dialled struct {
	mu   sync.Mutex
	conn net.Conn
}

type dialledKey struct{}

func (d *dialled) set(c net.Conn) { d.mu.Lock(); d.conn = c; d.mu.Unlock() }
func (d *dialled) get() net.Conn  { d.mu.Lock(); defer d.mu.Unlock(); return d.conn }

// noteDialled records c for whoever asked through ctx.
func noteDialled(ctx context.Context, c net.Conn) {
	if d, ok := ctx.Value(dialledKey{}).(*dialled); ok {
		d.set(c)
	}
}

// processCheck judges c against l. It always answers: a panic is unknown,
// and so is a check that does not end in time; while one hangs, no other is
// started.
func (d *Driver) processCheck(ctx context.Context, l Layout, c net.Conn) (result, reason string) {
	if d.procStuck.Load() > 0 {
		return proto.ProcessUnknown, proto.ProcessReasonTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, processCheckWait)
	defer cancel()
	type answer struct{ result, reason string }
	done := make(chan answer, 1)
	// ended is set by whichever comes first, the check or its deadline.
	var ended atomic.Bool
	run := runProcessCheck
	go func() {
		a := answer{proto.ProcessUnknown, proto.ProcessReasonError}
		defer func() {
			if p := recover(); p != nil {
				d.warnLimited("MySQL process check panicked", "err", fmt.Errorf("%v", p))
			}
			done <- a
			if !ended.CompareAndSwap(false, true) {
				d.procStuck.Add(-1)
			}
		}()
		a.result, a.reason = run(ctx, d, l, c)
	}()
	select {
	case a := <-done:
		return a.result, a.reason
	case <-ctx.Done():
	}
	d.procStuck.Add(1)
	if !ended.CompareAndSwap(false, true) {
		d.procStuck.Add(-1)
		a := <-done
		return a.result, a.reason
	}
	return proto.ProcessUnknown, proto.ProcessReasonTimeout
}

// processProbe is what the check reads; tests replace its parts.
type processProbe struct {
	procDir string // /proc
	// peerPID is SO_PEERCRED's pid on a unix socket connection.
	peerPID func(net.Conn) (int, error)
	// inode is the socket at the other end of a TCP connection.
	inode func(net.Conn) (string, error)
	// open reports that the other end has not closed the connection.
	open func(net.Conn) bool
	// mainPID is systemd's MainPID of the service, 0 when it has none.
	mainPID   func(context.Context, Layout) (int, error)
	afterRead func() // tests: runs before the process is checked again
}

func (d *Driver) processProbe() processProbe {
	return processProbe{procDir: "/proc", peerPID: peerPID, inode: peerSocketInode, open: connOpen,
		mainPID: func(ctx context.Context, l Layout) (int, error) { return d.mainPID(ctx, l) }}
}

// verdict is what one process says about the connection.
type verdict struct {
	pid            int
	start          string // its start time, to know it again
	result, reason string
}

func unknown(reason string) (string, string) { return proto.ProcessUnknown, reason }

func (p processProbe) check(ctx context.Context, l Layout, c net.Conn) (string, string) {
	if c == nil || !p.open(c) {
		return unknown(proto.ProcessReasonNoConnection)
	}
	var pids []int
	var inode string // set over TCP: the socket its holder is found by
	partial := false // a mysqld could not be looked into
	switch c.(type) {
	case *net.UnixConn:
		// The process that listens on the socket. 0: it is not in this
		// pid namespace.
		pid, err := p.peerPID(c)
		if err != nil || pid <= 0 {
			return unknown(proto.ProcessReasonNoProcess)
		}
		pids = []int{pid}
	case *net.TCPConn:
		var err error
		switch inode, err = p.inode(c); {
		case errors.Is(err, errNoSocketEntry):
			return unknown(proto.ProcessReasonNoProcess)
		case err != nil:
			return unknown(proto.ProcessReasonUnreadable)
		}
		var blind bool
		pids, partial, blind = p.holders(inode)
		switch {
		case len(pids) > 0:
		case blind:
			return unknown(proto.ProcessReasonUnreadable)
		default:
			return unknown(proto.ProcessReasonNoProcess)
		}
	default:
		return unknown(proto.ProcessReasonNoConnection)
	}

	// Same if any holder is; different only if every holder is.
	service := p.serviceReader(ctx, l)
	var chosen *verdict
	for _, pid := range pids {
		v := p.judge(l, pid, service)
		if chosen == nil || v.result == proto.ProcessSame ||
			(v.result == proto.ProcessUnknown && chosen.result == proto.ProcessDifferent) {
			chosen = &v
		}
		if v.result == proto.ProcessSame {
			break
		}
	}
	if partial && chosen.result != proto.ProcessSame {
		return unknown(proto.ProcessReasonUnreadable)
	}
	if chosen.result == proto.ProcessUnknown {
		return chosen.result, chosen.reason
	}

	// What was read belongs to the connection only while the same process
	// is still there and holds it: a pid can die and be given out again.
	if p.afterRead != nil {
		p.afterRead()
	}
	if !p.open(c) {
		return unknown(proto.ProcessReasonNoConnection)
	}
	if start, err := p.startTime(chosen.pid); err != nil || start != chosen.start {
		return unknown(proto.ProcessReasonGone)
	}
	if inode != "" {
		if held, err := p.holds(chosen.pid, inode); err != nil || !held {
			return unknown(proto.ProcessReasonGone)
		}
	}
	return chosen.result, chosen.reason
}

// servicePID is the service's own pids, and whether a source of them could
// not be read.
type servicePID struct {
	pids   []int
	unread bool
}

// serviceReader reads them once, when first needed.
func (p processProbe) serviceReader(ctx context.Context, l Layout) func() servicePID {
	return sync.OnceValue(func() (s servicePID) {
		add := func(pid int, err error) {
			switch {
			case err != nil:
				s.unread = true
			case pid > 0:
				s.pids = append(s.pids, pid)
			}
		}
		add(readPIDFile(l.PIDFile))
		if l.ServiceKind == ServiceSystemd {
			add(p.mainPID(ctx, l))
		}
		return s
	})
}

// judge says what pid is to l.
func (p processProbe) judge(l Layout, pid int, service func() servicePID) verdict {
	v := verdict{pid: pid, result: proto.ProcessUnknown}
	failed := func(err error) verdict {
		v.reason = proto.ProcessReasonUnreadable
		if gone(err) {
			v.reason = proto.ProcessReasonGone
		}
		return v
	}
	start, err := p.startTime(pid)
	if err != nil {
		return failed(err)
	}
	v.start = start

	// The kernel's own link to the directory: stat follows it, and the
	// layout's path, to the directory itself.
	cwd, cwdErr := os.Stat(p.path(pid, "cwd"))
	var data fs.FileInfo
	if l.DataDir != "" {
		if fi, err := os.Stat(l.DataDir); err == nil && fi.IsDir() {
			data = fi
		}
	}
	if cwdErr == nil && data != nil && os.SameFile(cwd, data) {
		v.result, v.reason = proto.ProcessSame, proto.ProcessReasonDataDir
		return v
	}
	s := service()
	if slices.Contains(s.pids, pid) {
		v.result, v.reason = proto.ProcessSame, proto.ProcessReasonServicePID
		return v
	}
	switch {
	case cwdErr != nil:
		return failed(cwdErr)
	case data == nil:
		v.reason = proto.ProcessReasonNoDataDir
		return v
	case s.unread:
		v.reason = proto.ProcessReasonServiceUnset
		return v
	}
	comm, err := readBounded(p.path(pid, "comm"), maxProcFile)
	if err != nil {
		return failed(err)
	}
	v.result, v.reason = proto.ProcessDifferent, proto.ProcessReasonNotMysqld
	if strings.TrimSpace(string(comm)) == "mysqld" {
		v.reason = proto.ProcessReasonOtherDataDir
	}
	return v
}

func (p processProbe) path(pid int, name string) string {
	return filepath.Join(p.procDir, strconv.Itoa(pid), name)
}

// gone reports that err means the process (or descriptor) no longer exists.
func gone(err error) bool { return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) }

// startTime is field 22 of /proc/<pid>/stat.
func (p processProbe) startTime(pid int) (string, error) {
	b, err := readBounded(p.path(pid, "stat"), maxProcFile)
	if err != nil {
		return "", err
	}
	// The name in parentheses may hold spaces and parentheses.
	f := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+1:]))
	if len(f) < 20 {
		return "", errors.New("unreadable process status")
	}
	return f[19], nil
}

// holds reports whether pid has the socket inode open. An error other than
// a process or descriptor that went away means it cannot be known.
func (p processProbe) holds(pid int, inode string) (bool, error) {
	dir := p.path(pid, "fd")
	fds, err := os.ReadDir(dir)
	if err != nil {
		if gone(err) {
			return false, nil
		}
		return false, err
	}
	want := "socket:[" + inode + "]"
	var unread error
	for _, fd := range fds {
		switch link, err := os.Readlink(filepath.Join(dir, fd.Name())); {
		case err == nil && link == want:
			return true, nil
		case err != nil && !gone(err):
			unread = err
		}
	}
	return false, unread
}

// holders are the processes that have the socket inode open, in one pass
// over /proc. blind: some process could not be looked into. partial: one of
// those is a mysqld, or may be, so it may hold the socket too. Another
// program root cannot look into (a protected init) says nothing against
// the holder that was found.
func (p processProbe) holders(inode string) (pids []int, partial, blind bool) {
	entries, err := os.ReadDir(p.procDir)
	if err != nil {
		return nil, true, true
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		held, err := p.holds(pid, inode)
		if err != nil {
			blind = true
			comm, cerr := readBounded(p.path(pid, "comm"), maxProcFile)
			if (cerr != nil && !gone(cerr)) || strings.TrimSpace(string(comm)) == "mysqld" {
				partial = true
			}
		}
		if held {
			pids = append(pids, pid)
		}
	}
	return pids, partial, blind
}

// readBounded reads at most max bytes of a regular file; a longer one is an
// error. It does not wait on a FIFO and does not follow a link at the path's
// end.
func readBounded(path string, max int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err == nil && int64(len(b)) > max {
		err = fmt.Errorf("%s: too long", path)
	}
	return b, err
}

// readPIDFile is the pid in the layout's pid file; 0 and no error when
// there is none (not set, or no such file: MySQL is not running as the
// service). The MySQL account writes that file.
func readPIDFile(path string) (int, error) {
	if path == "" {
		return 0, nil
	}
	if !filepath.IsAbs(path) {
		return 0, fmt.Errorf("pid file %q is not an absolute path", path)
	}
	b, err := readBounded(path, maxPIDFile)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return parsePID(b)
}

// parsePID reads the content of a pid file.
func parsePID(b []byte) (int, error) {
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return 0, errors.New("no pid in the pid file")
	}
	return pid, nil
}

// mainPID asks systemd for the service's main process.
func (d *Driver) mainPID(ctx context.Context, l Layout) (int, error) {
	if d.Sys == nil {
		return 0, errors.New("no system to ask")
	}
	ctx, cancel := context.WithTimeout(ctx, mainPIDTimeout)
	defer cancel()
	out, err := d.Sys.Output(ctx, "systemctl", "show", "-p", "MainPID", "--value", l.ServiceName)
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || pid < 0 {
		return 0, errors.New("systemctl gave no MainPID")
	}
	return pid, nil
}

// peerSocketInode is the inode of the socket at the other end of c.
func peerSocketInode(c net.Conn) (string, error) {
	_, inode, err := peerSocket(c)
	return inode, err
}

// connOpen reports that c is open and its other end has not closed it.
// Nothing is consumed.
func connOpen(c net.Conn) bool {
	sc, ok := c.(syscall.Conn)
	if !ok {
		return false
	}
	raw, err := sc.SyscallConn()
	if err != nil {
		return false
	}
	open := false
	err = raw.Control(func(fd uintptr) {
		var b [1]byte
		n, _, err := syscall.Recvfrom(int(fd), b[:], syscall.MSG_PEEK|syscall.MSG_DONTWAIT)
		open = n > 0 || err == syscall.EAGAIN
	})
	return err == nil && open
}
