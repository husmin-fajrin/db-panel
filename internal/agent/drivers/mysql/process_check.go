package mysql

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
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
//     inode, never the path), or its pid is systemd's MainPID of the service;
//   - different: a process was found and could be read, it is neither, and
//     still neither against a layout read again now, and neither the pid file
//     nor its own start options leave room for it being the service's;
//   - unknown: everything else. Unreadable is never same and never different.
//
// The layout's pid file and the process's command line can be written by the
// MySQL account (or by whoever starts a mysqld from the service's option
// file), so neither ever says "same": they only take "different" back.
//
// The answer is only reported (proto.HealthSnapshot.ProcessCheck) and logged
// when it changes: no login, command or job depends on it, and the check
// takes no lock.

const (
	// processCheckWaitMax bounds one check, the second reading of the
	// layout of a mismatch included.
	processCheckWaitMax = 3 * time.Second
	mainPIDTimeout      = 2 * time.Second
	// maxPIDFile, maxProcFile and maxCmdline bound what is read of one file.
	maxPIDFile  = 32
	maxProcFile = 4096
	maxCmdline  = 16 << 10
	// maxLogValue bounds one value of the process check's log line.
	maxLogValue = 200
)

var processCheckWait = processCheckWaitMax // tests shorten it

// runProcessCheck is the check processCheck runs; tests replace it.
var runProcessCheck = func(ctx context.Context, d *Driver, l Layout, c net.Conn, seen *processSeen) (string, string) {
	p := d.processProbe()
	p.seen = seen
	return p.check(ctx, l, c)
}

// rediscoverLayout reads the layout again; tests replace it. The Host keeps
// the one of the agent's start (or MySQL's installation), and MySQL's option
// files may have changed since.
var rediscoverLayout = func(ctx context.Context, d *Driver) (Layout, error) {
	if d.Sys == nil {
		return Layout{}, errors.New("no system to ask")
	}
	return DiscoverLayout(ctx, d.Sys)
}

// processSeen is what a check read, for the log line.
type processSeen struct {
	pid             int
	comm, cwd       string
	cwdID           string // device:inode
	dataDir, dataID string
	freshDir, fresh string // the layout read again: data directory and device:inode
	mainPID         int
	pidFilePID      int
	source          string // what decided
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

// processCheck judges c against l and logs the answer when it changes. It
// always answers: a panic is unknown, and so is a check that does not end in
// time; while one hangs, no other is started.
func (d *Driver) processCheck(ctx context.Context, l Layout, c net.Conn) (result, reason string) {
	result, reason, seen := d.boundedProcessCheck(ctx, l, c)
	d.logProcessCheck(result, reason, seen)
	return result, reason
}

// logProcessCheck writes one line when the answer or its reason changes.
// The process's name and the paths are another program's words: cut, and
// escaped by slog. Its command line, which may hold a password, is never written.
func (d *Driver) logProcessCheck(result, reason string, seen processSeen) {
	answer := result + "/" + reason
	if last, _ := d.procLogged.Swap(answer).(string); last == answer {
		return
	}
	logger := d.Logger
	if logger == nil {
		logger = slog.Default()
	}
	// slog escapes what would break the line.
	cut := func(s string) string { return s[:min(len(s), maxLogValue)] }
	level := slog.LevelInfo
	if result == proto.ProcessDifferent {
		level = slog.LevelWarn
	}
	logger.Log(context.Background(), level, "MySQL process check changed",
		"answer", result, "reason", reason, "source", seen.source,
		"pid", seen.pid, "comm", cut(seen.comm),
		"cwd", cut(seen.cwd), "cwd_id", seen.cwdID,
		"datadir", cut(seen.dataDir), "datadir_id", seen.dataID,
		"reread_datadir", cut(seen.freshDir), "reread_datadir_id", seen.fresh,
		"main_pid", seen.mainPID, "pid_file_pid", seen.pidFilePID)
}

func (d *Driver) boundedProcessCheck(ctx context.Context, l Layout, c net.Conn) (string, string, processSeen) {
	if d.procStuck.Load() > 0 {
		return proto.ProcessUnknown, proto.ProcessReasonTimeout, processSeen{}
	}
	ctx, cancel := context.WithTimeout(ctx, processCheckWait)
	defer cancel()
	// seen is the check's own until it sends its answer.
	type answer struct {
		result, reason string
		seen           processSeen
	}
	done := make(chan answer, 1)
	// ended is set by whichever comes first, the check or its deadline.
	var ended atomic.Bool
	run := runProcessCheck
	go func() {
		a := answer{result: proto.ProcessUnknown, reason: proto.ProcessReasonError}
		defer func() {
			if p := recover(); p != nil {
				d.warnLimited("MySQL process check panicked", "err", fmt.Errorf("%v", p))
			}
			done <- a
			if !ended.CompareAndSwap(false, true) {
				d.procStuck.Add(-1)
			}
		}()
		a.result, a.reason = run(ctx, d, l, c, &a.seen)
	}()
	select {
	case a := <-done:
		return a.result, a.reason, a.seen
	case <-ctx.Done():
	}
	d.procStuck.Add(1)
	if !ended.CompareAndSwap(false, true) {
		d.procStuck.Add(-1)
		a := <-done
		return a.result, a.reason, a.seen
	}
	return proto.ProcessUnknown, proto.ProcessReasonTimeout, processSeen{}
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
	mainPID func(context.Context, Layout) (int, error)
	// layout is the layout read again now.
	layout    func(context.Context) (Layout, error)
	afterRead func()       // tests: runs before the process is checked again
	seen      *processSeen // nil: not kept
}

func (d *Driver) processProbe() processProbe {
	return processProbe{procDir: "/proc", peerPID: peerPID, inode: peerSocketInode, open: connOpen,
		mainPID: func(ctx context.Context, l Layout) (int, error) { return d.mainPID(ctx, l) },
		layout:  func(ctx context.Context) (Layout, error) { return rediscoverLayout(ctx, d) }}
}

// verdict is what one process says about the connection.
type verdict struct {
	pid            int
	start          string // its start time, to know it again
	result, reason string
	seen           processSeen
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
	cached := p.facts(ctx, l)
	// The layout is read again once, and only for a mismatch.
	fresh := sync.OnceValues(func() (serviceFacts, error) {
		l, err := p.layout(ctx)
		if err != nil {
			return serviceFacts{}, err
		}
		return p.facts(ctx, l)(), nil
	})
	var chosen *verdict
	for _, pid := range pids {
		v := p.judge(l, pid, cached, fresh)
		if chosen == nil || v.result == proto.ProcessSame ||
			(v.result == proto.ProcessUnknown && chosen.result == proto.ProcessDifferent) {
			chosen = &v
		}
		if v.result == proto.ProcessSame {
			break
		}
	}
	if p.seen != nil {
		*p.seen = chosen.seen
	}
	if partial && chosen.result != proto.ProcessSame {
		return unknown(proto.ProcessReasonUnreadable)
	}
	if chosen.result == proto.ProcessUnknown {
		return chosen.result, chosen.reason
	}

	// What was read belongs to the connection only while the same process
	// is still there and holds it: a pid can die and be given out again.
	// Over the socket there is no socket to find again, only the connection
	// still open and the same start time: that does not rule out a listener
	// that handed its socket to a child and exited, which mysqld does not.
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

// serviceFacts are what a layout says of the service's process. The pids
// are 0 when there is none; unread means a source could not be read.
type serviceFacts struct {
	layout              Layout
	mainPID             int // systemd's MainPID
	filePID             int // the pid file's
	mainUnread, pidLost bool
}

// facts reads them once, when first needed.
func (p processProbe) facts(ctx context.Context, l Layout) func() serviceFacts {
	return sync.OnceValue(func() serviceFacts {
		s := serviceFacts{layout: l}
		var err error
		if l.ServiceKind == ServiceSystemd {
			if s.mainPID, err = p.mainPID(ctx, l); err != nil {
				s.mainPID, s.mainUnread = 0, true
			}
		}
		if s.filePID, err = readPIDFile(l.PIDFile); err != nil {
			s.filePID, s.pidLost = 0, true
		}
		return s
	})
}

// dirID is the directory at path and its device:inode; nil and "" when it
// cannot be read.
func dirID(path string) (fs.FileInfo, string) {
	if path == "" {
		return nil, ""
	}
	fi, err := os.Stat(path)
	if err != nil || !fi.IsDir() {
		return nil, ""
	}
	return fi, fileID(fi)
}

func fileID(fi fs.FileInfo) string {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%d:%d", st.Dev, st.Ino)
}

// judge says what pid is to the service. cached are the facts of the Host's
// layout l, fresh those of the layout read again now.
func (p processProbe) judge(l Layout, pid int, cached func() serviceFacts, fresh func() (serviceFacts, error)) (v verdict) {
	v = verdict{pid: pid, result: proto.ProcessUnknown, seen: processSeen{pid: pid, dataDir: l.DataDir}}
	is := func(result, reason, source string) verdict {
		v.result, v.reason, v.seen.source = result, reason, source
		return v
	}
	failed := func(err error) verdict {
		if gone(err) {
			return is(proto.ProcessUnknown, proto.ProcessReasonGone, "proc")
		}
		return is(proto.ProcessUnknown, proto.ProcessReasonUnreadable, "proc")
	}
	start, err := p.startTime(pid)
	if err != nil {
		return failed(err)
	}
	v.start = start
	if b, err := readBounded(p.path(pid, "comm"), maxProcFile); err == nil {
		v.seen.comm = strings.TrimSpace(string(b))
	}
	v.seen.cwd, _ = os.Readlink(p.path(pid, "cwd"))

	// The kernel's own link to the directory: stat follows it, and the
	// layout's path, to the directory itself.
	cwd, cwdErr := os.Stat(p.path(pid, "cwd"))
	if cwdErr == nil {
		v.seen.cwdID = fileID(cwd)
	}
	holds := func(dir fs.FileInfo) bool { return cwdErr == nil && dir != nil && os.SameFile(cwd, dir) }
	data, id := dirID(l.DataDir)
	v.seen.dataID = id
	if holds(data) {
		return is(proto.ProcessSame, proto.ProcessReasonDataDir, "data_dir")
	}
	was := cached()
	v.seen.mainPID, v.seen.pidFilePID = was.mainPID, was.filePID
	if was.mainPID == pid {
		return is(proto.ProcessSame, proto.ProcessReasonServicePID, "main_pid")
	}
	if cwdErr != nil {
		return failed(cwdErr)
	}

	// Not the service's by what the agent holds. Is that still so now?
	now, err := fresh()
	if err != nil {
		return is(proto.ProcessUnknown, proto.ProcessReasonNoDataDir, "reread_failed")
	}
	newData, newID := dirID(now.layout.DataDir)
	v.seen.freshDir, v.seen.fresh = now.layout.DataDir, newID
	v.seen.mainPID, v.seen.pidFilePID = now.mainPID, now.filePID
	switch {
	case holds(newData):
		return is(proto.ProcessSame, proto.ProcessReasonDataDir, "reread_data_dir")
	case now.mainPID == pid:
		return is(proto.ProcessSame, proto.ProcessReasonServicePID, "reread_main_pid")
	case newData == nil:
		return is(proto.ProcessUnknown, proto.ProcessReasonNoDataDir, "reread_data_dir")
	case was.mainUnread || now.mainUnread:
		return is(proto.ProcessUnknown, proto.ProcessReasonServiceUnset, "main_pid")
	}
	// Where systemd's main process was read, it alone names the service:
	// the pid file is not asked.
	if now.layout.ServiceKind != ServiceSystemd || now.mainUnread {
		switch {
		case pid == was.filePID || pid == now.filePID:
			return is(proto.ProcessUnknown, proto.ProcessReasonPIDFileOnly, "pid_file")
		case was.pidLost || now.pidLost:
			return is(proto.ProcessUnknown, proto.ProcessReasonServiceUnset, "pid_file")
		}
	}
	if v.seen.comm == "" {
		return is(proto.ProcessUnknown, proto.ProcessReasonUnreadable, "proc")
	}
	if v.seen.comm != "mysqld" {
		return is(proto.ProcessDifferent, proto.ProcessReasonNotMysqld, "holder")
	}
	b, err := readBounded(p.path(pid, "cmdline"), maxCmdline)
	if err != nil {
		return failed(err)
	}
	if startOptionsExplain(b, now.layout.ConfigFiles, cwd) {
		return is(proto.ProcessUnknown, proto.ProcessReasonStartOptions, "start_options")
	}
	return is(proto.ProcessDifferent, proto.ProcessReasonOtherDataDir, "holder")
}

// startOptionsExplain reports that a mysqld's command line leaves room for
// it being the service's MySQL with cwd as data directory: it reads the
// service's option files (configFiles) and names that directory, or one that
// cannot be resolved, itself. A command line is the word of whoever started
// the process, so it only ever takes "different" back.
func startOptionsExplain(cmdline []byte, configFiles []string, cwd fs.FileInfo) bool {
	args := strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")
	if len(args) == 1 && args[0] == "" {
		return true // no command line to judge
	}
	dataDir, given := "", false
	for i, a := range args[1:] {
		next := func() string {
			if i+2 < len(args) {
				return args[i+2]
			}
			return ""
		}
		switch {
		case strings.HasPrefix(a, "--defaults-extra-file="):
			return true // one more file that may name the directory
		case a == "--no-defaults":
			return false
		case strings.HasPrefix(a, "--defaults-file="):
			file := strings.TrimPrefix(a, "--defaults-file=")
			if !filepath.IsAbs(file) {
				return true
			}
			if !sameAsOne(file, configFiles) {
				return false
			}
		case strings.HasPrefix(a, "--datadir="):
			dataDir, given = strings.TrimPrefix(a, "--datadir="), true
		case a == "--datadir" || a == "-h":
			dataDir, given = next(), true
		case strings.HasPrefix(a, "-h"):
			dataDir, given = strings.TrimPrefix(a, "-h"), true
		}
	}
	if !given {
		return false
	}
	if !filepath.IsAbs(dataDir) {
		return true
	}
	fi, _ := dirID(dataDir)
	return fi != nil && os.SameFile(fi, cwd)
}

// sameAsOne reports that path is one of the files.
func sameAsOne(path string, files []string) bool {
	fi, err := os.Stat(path)
	if err != nil {
		return false
	}
	for _, f := range files {
		if other, err := os.Stat(f); err == nil && os.SameFile(fi, other) {
			return true
		}
	}
	return false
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
// there is none (not set, or no such file). The MySQL account writes that
// file, and so does any mysqld started from the option file that names it.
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
