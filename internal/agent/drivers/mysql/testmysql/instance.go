// Package testmysql starts throwaway mysqld instances for tests. It is a
// regular package so tests in any package can use it; production code must
// not import it.
package testmysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/probe"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Environment variables that adjust the harness.
const (
	// EnvDir is the base directory for instances (default /var/tmp). Every
	// parent of it must be traversable by EnvUser.
	EnvDir = "DBPANEL_TEST_MYSQL_DIR"
	// EnvUser is the account mysqld runs as when the tests run as root
	// (mysqld refuses to run as root); default "nobody".
	EnvUser = "DBPANEL_TEST_MYSQL_USER"
)

const (
	startTimeout = 2 * time.Minute
	readyTimeout = time.Minute
	stopTimeout  = time.Minute
)

// Options configure an instance.
type Options struct {
	// ServerID is server_id; 0 picks a distinct one per instance.
	ServerID uint32
	// ExtraArgs are mysqld options such as "--gtid-mode=OFF" or
	// "--skip-log-bin". They are written to my.cnf after the baseline (so
	// they override it) and before the dbpanel block (which overrides them
	// on the next restart), not passed on the command line.
	ExtraArgs []string
	// ServerUUID, when set, is written to the fresh datadir's auto.cnf
	// before the first normal start, so the instance has this server_uuid
	// (a lookalike of another server, for tests of a fake peer).
	ServerUUID string
	// BindHostIP makes the server also listen on HostIP (bind-address
	// 127.0.0.1,<HostIP>), so that a client can reach it on an address
	// that is not loopback.
	BindHostIP bool
}

// Instance is a running mysqld with its own directory, port and socket.
type Instance struct {
	Dir        string
	DataDir    string
	ConfigFile string // <Dir>/my.cnf: the instance's only option file
	Socket     string
	PIDFile    string
	ErrorLog   string
	Port       int
	ServerID   uint32
	cert       panelCert

	mysqld   string
	bind     string // bind-address in my.cnf
	uid, gid int    // owner of Dir; -1 when not running as root
	svc      *supervisor
}

var seq atomic.Int64

// Start initialises and starts a mysqld instance with binary logging and GTID
// on, bound to 127.0.0.1 (see Options.BindHostIP), and stops and removes it when the test ends. It
// skips the test when mysqld is not installed.
func Start(t testing.TB, o Options) *Instance {
	t.Helper()
	mysqld, err := mysql.FindMysqld(probe.RealSystem())
	if err != nil {
		t.Skip("mysqld not installed: " + err.Error())
	}

	n := seq.Add(1)
	i := &Instance{mysqld: mysqld, bind: "127.0.0.1", uid: -1, gid: -1, ServerID: o.ServerID}
	if o.BindHostIP {
		i.bind += "," + HostIP(t)
	}
	if i.ServerID == 0 {
		i.ServerID = uint32(1000 + n)
	}
	runAs := ""
	if os.Geteuid() == 0 {
		runAs = os.Getenv(EnvUser)
		if runAs == "" {
			runAs = "nobody"
		}
		u, err := user.Lookup(runAs)
		if err != nil {
			t.Fatalf("testmysql: user %q: %v", runAs, err)
		}
		i.uid, _ = strconv.Atoi(u.Uid)
		i.gid, _ = strconv.Atoi(u.Gid)
	}

	base := baseDir()
	sweepOnce(t, base)
	// The port reservations are released after the teardown below has
	// stopped the server (cleanups run last registered first).
	var held []func()
	t.Cleanup(func() {
		for _, release := range held {
			release()
		}
	})
	i.Dir = makeDir(t, base, n)
	i.svc = &supervisor{inst: i}
	t.Cleanup(func() { i.teardown(t, stopTimeout) })

	i.DataDir = filepath.Join(i.Dir, "data")
	i.ConfigFile = filepath.Join(i.Dir, "my.cnf")
	i.Socket = filepath.Join(i.Dir, "mysql.sock")
	i.PIDFile = filepath.Join(i.Dir, "mysqld.pid")
	i.ErrorLog = filepath.Join(i.Dir, "error.log")
	if i.uid >= 0 {
		t.Cleanup(mysql.TrustHarnessDir(i.Dir, i.uid))
	}
	files := filepath.Join(i.Dir, "files")
	if err := os.Mkdir(files, 0o755); err != nil {
		t.Fatal(err)
	}
	if i.uid >= 0 {
		for _, p := range []string{i.Dir, files} {
			if err := os.Chown(p, i.uid, i.gid); err != nil {
				t.Fatal(err)
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()
	initErr := filepath.Join(i.Dir, "init.err")
	args := []string{"--no-defaults", "--initialize-insecure", "--datadir=" + i.DataDir, "--log-error=" + initErr}
	if runAs != "" {
		args = append(args, "--user="+runAs)
	}
	cmd := exec.CommandContext(ctx, mysqld, args...)
	cmd.Dir = i.Dir
	if out, err := cmd.CombinedOutput(); err != nil {
		log, _ := os.ReadFile(initErr)
		t.Fatalf("testmysql: initialize: %v\n%s\n%s", err, out, log)
	}

	if o.ServerUUID != "" {
		if err := i.writeAutoCnf(o.ServerUUID); err != nil {
			t.Fatalf("testmysql: %v", err)
		}
	}

	// The port is chosen only now that --initialize (which can take most
	// of startTimeout) is done, so it is free for as short a time as can be.
	hold := func(release func()) { held = append(held, release) }
	i.Port, err = startOnReservedPort(base, i.ErrorLog, hold, func(port int) error {
		if err := i.writeConfig(port, runAs, files, o.ExtraArgs); err != nil {
			return err
		}
		return i.svc.Start(ctx)
	})
	if err != nil {
		t.Fatalf("testmysql: %v", err)
	}
	if err := i.svc.WaitReady(ctx, readyTimeout); err != nil {
		t.Fatalf("testmysql: %v\n%s", err, i.logTail())
	}
	register(t, i)
	return i
}

// HostIP is the first non-loopback IPv4 address of an interface that is up.
// A test that needs one fails without it; it is never skipped.
func HostIP(t testing.TB) string {
	t.Helper()
	ifs, err := net.Interfaces()
	if err != nil {
		t.Fatalf("testmysql: list interfaces: %v", err)
	}
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			if ip := n.IP.To4(); ip != nil && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
				return ip.String()
			}
		}
	}
	t.Fatal("this test needs a non-loopback IPv4 address")
	return ""
}

// DialFrom is a dial function for mysql.RegisterDialContext that connects
// over TCP from the source address localIP.
func DialFrom(localIP string) func(ctx context.Context, addr string) (net.Conn, error) {
	return func(ctx context.Context, addr string) (net.Conn, error) {
		ip := net.ParseIP(localIP)
		if ip == nil {
			return nil, fmt.Errorf("testmysql: source address %q is not an IP address", localIP)
		}
		d := net.Dialer{LocalAddr: &net.TCPAddr{IP: ip}}
		return d.DialContext(ctx, "tcp", addr)
	}
}

// writeAutoCnf replaces the server_uuid --initialize generated in the
// datadir's auto.cnf with uuid (the form mysqld writes: 36 characters).
func (i *Instance) writeAutoCnf(uuid string) error {
	if !uuidForm.MatchString(uuid) {
		return fmt.Errorf("server uuid %q is not a UUID", uuid)
	}
	path := filepath.Join(i.DataDir, "auto.cnf")
	if err := os.WriteFile(path, []byte("[auto]\nserver-uuid="+uuid+"\n"), 0o640); err != nil {
		return err
	}
	if i.uid >= 0 {
		return os.Chown(path, i.uid, i.gid)
	}
	return nil
}

var uuidForm = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// writeConfig writes the instance's my.cnf for port.
func (i *Instance) writeConfig(port int, runAs, files string, extra []string) error {
	cnf := []string{
		"[mysqld]",
		"datadir=" + i.DataDir,
		"port=" + strconv.Itoa(port),
		"bind-address=" + i.bind,
		"socket=" + i.Socket,
		"mysqlx=OFF",
		"server-id=" + strconv.FormatUint(uint64(i.ServerID), 10),
		"log-bin=binlog",
		"gtid-mode=ON",
		"enforce-gtid-consistency=ON",
		"secure-file-priv=" + files,
		"log-error=" + i.ErrorLog,
		"pid-file=" + i.PIDFile,
	}
	if runAs != "" {
		cnf = append(cnf, "user="+runAs)
	}
	for _, a := range extra {
		cnf = append(cnf, strings.TrimPrefix(a, "--"))
	}
	return os.WriteFile(i.ConfigFile, []byte(strings.Join(cnf, "\n")+"\n"), 0o644)
}

// teardown stops the server, waiting at most timeout for a clean
// shutdown, and removes its directory. What the server was running is
// read first (after SIGTERM it takes no new connection); when the stop
// fails, that and the end of the error log are logged before the
// directory, error log included, goes.
func (i *Instance) teardown(t testing.TB, timeout time.Duration) {
	processes, clone := i.serverState()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := i.svc.Stop(ctx); err != nil {
		t.Errorf("testmysql: stop: %v", err)
		t.Logf("testmysql: instance %s before the stop\ninformation_schema.processlist:\n%s\n"+
			"performance_schema.clone_status:\n%s\nerror log (end):\n%s", i.Dir, processes, clone, i.logTail())
	}
	if err := os.RemoveAll(i.Dir); err != nil {
		t.Errorf("testmysql: remove %s: %v", i.Dir, err)
	}
}

// stateWait bounds serverState.
const stateWait = 2 * time.Second

// serverState reads, as root over the socket within stateWait, the
// server's threads (information_schema.processlist) and its clone state
// (performance_schema.clone_status), one row per line. A read that fails
// says so in its text; nothing here fails the test.
func (i *Instance) serverState() (processes, clone string) {
	ctx, cancel := context.WithTimeout(context.Background(), stateWait)
	defer cancel()
	db, err := sql.Open("mysql", i.DSN())
	if err != nil {
		return "(" + err.Error() + ")", "(" + err.Error() + ")"
	}
	defer db.Close()
	return queryText(ctx, db, "SELECT ID, USER, COMMAND, TIME, STATE, LEFT(INFO, 200) AS INFO FROM information_schema.processlist"),
		queryText(ctx, db, "SELECT * FROM performance_schema.clone_status")
}

// queryText is the rows of q as "column=value" lines, or the error in
// parentheses.
func queryText(ctx context.Context, db *sql.DB, q string) string {
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		return "(" + err.Error() + ")"
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return "(" + err.Error() + ")"
	}
	var b strings.Builder
	vals := make([]sql.NullString, len(cols))
	ptrs := make([]any, len(cols))
	for k := range vals {
		ptrs[k] = &vals[k]
	}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return b.String() + "(" + err.Error() + ")"
		}
		for k, c := range cols {
			if k > 0 {
				b.WriteByte(' ')
			}
			v := "NULL"
			if vals[k].Valid {
				v = strconv.Quote(vals[k].String)
			}
			b.WriteString(c + "=" + v)
		}
		b.WriteByte('\n')
	}
	if err := rows.Err(); err != nil {
		return b.String() + "(" + err.Error() + ")"
	}
	if b.Len() == 0 {
		return "(no rows)"
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// baseDir is where instances, and the port reservations, live: EnvDir,
// default /var/tmp.
func baseDir() string {
	if base := os.Getenv(EnvDir); base != "" {
		return base
	}
	return "/var/tmp"
}

// makeDir creates a directory every parent of which the unprivileged mysqld
// user can traverse (t.TempDir may live under a 0700 directory). Its removal
// is registered as soon as it exists.
func makeDir(t testing.TB, base string, n int64) string {
	for k := 0; ; k++ {
		dir := filepath.Join(base, fmt.Sprintf("%s%d-%d", testDirPrefix, os.Getpid(), n))
		if k > 0 {
			dir += "-" + strconv.Itoa(k)
		}
		err := os.Mkdir(dir, 0o755)
		if err == nil {
			t.Cleanup(func() { os.RemoveAll(dir) })
			// Mkdir is subject to the umask.
			if err := os.Chmod(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			return dir
		}
		if !os.IsExist(err) {
			t.Fatalf("testmysql: %v", err)
		}
	}
}

// testDirPrefix names every directory a test makes; it does not start
// with "dbpanel" (spec 5.10), so a host's real dbpanel directories are
// never matched by the cleanup below.
const testDirPrefix = "mysqltest-"

// TestDirPrefix is testDirPrefix, exported for the check of its value.
const TestDirPrefix = testDirPrefix

// Prefixes of other packages' test directories (os.MkdirTemp patterns),
// so that SweepTestDirs removes what a killed run left.
const (
	BackupTestDirPrefix    = testDirPrefix + "backup-"     // monitor backup tests
	E2EBackupTestDirPrefix = testDirPrefix + "e2e-backup-" // panel e2e backup test
)

// testDirName matches only the names test directories are given:
// makeDir's mysqltest-<pid>-<n>[-<k>] and os.MkdirTemp's
// <prefix><random digits> for the two prefixes above. A directory a
// person named mysqltest-something (mysqltest is also MySQL's test
// client) never matches.
var testDirName = regexp.MustCompile(`^` + regexp.QuoteMeta(testDirPrefix) +
	`(?:[0-9]+-[0-9]+(?:-[0-9]+)?|backup-[0-9]+|e2e-backup-[0-9]+)$`)

// testDirMaxAge is how old a test directory is before a sweep removes it:
// no test run lasts that long, so it is a killed run's.
const testDirMaxAge = 24 * time.Hour

// sweepOldTestDirs removes testDirPrefix directories under base older
// than maxAge (one day); it runs once per process before the first Start.
// Only directories directly under base named as tests name them
// (testDirName) whose own modification time is older than maxAge go;
// files, symlinks and every other name stay.
func sweepOldTestDirs(base string, maxAge time.Duration, now time.Time) error {
	entries, err := os.ReadDir(base)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if !testDirName.MatchString(e.Name()) || !e.IsDir() {
			continue
		}
		info, err := e.Info() // lstat: a symlink is not a directory here
		if err != nil || !info.IsDir() || now.Sub(info.ModTime()) <= maxAge {
			continue
		}
		if err := os.RemoveAll(filepath.Join(base, e.Name())); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

var swept sync.Map // base -> *sync.Once

// SweepTestDirs removes, once per process for each base, the TestDirPrefix
// directories under base older than a day: what killed test runs left.
// Call it before making a test directory under base.
func SweepTestDirs(base string) error {
	once, _ := swept.LoadOrStore(base, new(sync.Once))
	var err error
	once.(*sync.Once).Do(func() { err = sweepOldTestDirs(base, testDirMaxAge, time.Now()) })
	return err
}

// sweepOnce is SweepTestDirs for Start: what it cannot remove is logged,
// not fatal (it may belong to another user).
func sweepOnce(t testing.TB, base string) {
	if err := SweepTestDirs(base); err != nil {
		t.Logf("testmysql: removing old test directories under %s: %v", base, err)
	}
}

// portRangeFile holds the kernel's ephemeral port range; tests replace it.
var portRangeFile = "/proc/sys/net/ipv4/ip_local_port_range"

// reservePort picks a port outside the kernel's ephemeral range
// (/proc/sys/net/ipv4/ip_local_port_range) and holds an flock'ed file
// for it under base until release is called.
//
// Outside that range the kernel never hands the port to a connection or a
// listener on port 0, and the flock keeps every other test process (and
// every other instance in this one) using the same base off it; the port
// is also free on 127.0.0.1 when picked. Something else binding it
// explicitly before mysqld does is left to startOnReservedPort's retry.
func reservePort(base string) (port int, release func(), err error) {
	lo, hi, err := ephemeralRange()
	if err != nil {
		return 0, nil, err
	}
	candidates := portCandidates(lo, hi)
	rand.Shuffle(len(candidates), func(a, b int) { candidates[a], candidates[b] = candidates[b], candidates[a] })
	var lastErr error
	for _, p := range candidates {
		release, err := lockPort(base, p)
		if err != nil {
			if !errors.Is(err, errPortHeld) {
				lastErr = err
			}
			continue
		}
		l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(p))
		if err != nil {
			release()
			continue
		}
		l.Close()
		return p, release, nil
	}
	if lastErr != nil {
		return 0, nil, fmt.Errorf("no free port outside the ephemeral range %d-%d (reservations under %s; last error: %v)", lo, hi, base, lastErr)
	}
	return 0, nil, fmt.Errorf("no free port outside the ephemeral range %d-%d (reservations under %s)", lo, hi, base)
}

// defaultPorts are MySQL's own ports (classic and X protocol), the
// product's defaults: a test instance never uses them, so no test can
// pass because its instance happens to sit on the default.
var defaultPorts = map[int]bool{3306: true, 33060: true}

// portCandidates are the unprivileged ports outside the ephemeral range
// lo-hi, without defaultPorts.
func portCandidates(lo, hi int) []int {
	var c []int
	for p := 1024; p <= 65535; p++ {
		if (p < lo || p > hi) && !defaultPorts[p] {
			c = append(c, p)
		}
	}
	return c
}

// ephemeralRange reads portRangeFile ("lo<tab>hi").
func ephemeralRange() (lo, hi int, err error) {
	b, err := os.ReadFile(portRangeFile)
	if err != nil {
		return 0, 0, err
	}
	f := strings.Fields(string(b))
	if len(f) == 2 {
		lo, err1 := strconv.Atoi(f[0])
		hi, err2 := strconv.Atoi(f[1])
		if err1 == nil && err2 == nil && lo <= hi {
			return lo, hi, nil
		}
	}
	return 0, 0, fmt.Errorf("%s: cannot read %q as a port range", portRangeFile, b)
}

// errPortHeld is lockPort's answer when another holder has the port.
var errPortHeld = errors.New("port reserved by another holder")

// lockPort takes the flock of base/mysqltest-port-<port>.lock without
// waiting. Release unlinks the file while still holding the lock, so a
// process that opened it before then sees, once it gets the lock, that its
// file is no longer the one at the path and does not count the port as its
// own. Any error means the port is not ours: errPortHeld when another
// holder has it, otherwise the path is unusable (a symlink, which is never
// followed, something other than a regular file, or a file this user
// cannot open, such as a mode 0600 one left by another user's killed run).
func lockPort(base string, port int) (release func(), err error) {
	path := filepath.Join(base, testDirPrefix+"port-"+strconv.Itoa(port)+".lock")
	// Open read-only and create only a missing file: a lock file left by
	// another user stays usable (flock needs no write access, and
	// fs.protected_regular refuses O_CREAT on another user's file in a
	// sticky directory).
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, fs.ErrNotExist) {
		f, err = os.OpenFile(path, os.O_RDONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o644)
		if errors.Is(err, fs.ErrExist) {
			return nil, errPortHeld // someone else is creating it
		}
		if err == nil {
			// The umask may have narrowed the mode; other users' runs
			// must be able to open it.
			err = f.Chmod(0o644)
		}
	}
	if err != nil {
		if f != nil {
			f.Close()
		}
		return nil, fmt.Errorf("port reservation: %v", err)
	}
	held, err := f.Stat()
	if err != nil || !held.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("port reservation: %s is not a regular file", path)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errPortHeld
		}
		return nil, fmt.Errorf("port reservation: flock %s: %v", path, err)
	}
	now, err := os.Lstat(path)
	if err != nil || !os.SameFile(held, now) {
		f.Close() // unlinked by its last holder after this open
		return nil, errPortHeld
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			os.Remove(path) // fails harmlessly on another user's file
			f.Close()
		})
	}, nil
}

// portTaken reports whether an error log says mysqld could not bind its
// TCP port.
func portTaken(log string) bool {
	return strings.Contains(log, "Address already in use") ||
		strings.Contains(log, "Do you already have another mysqld server running on port")
}

// startOnReservedPort runs start on a port from reservePort and, when the
// part of errorLog written during that try says the port was taken, once
// more on another port. Every reservation is handed to hold, which keeps
// it until the instance is gone (so the retry cannot pick the first port
// again). It returns the port start succeeded on.
func startOnReservedPort(base, errorLog string, hold func(release func()), start func(port int) error) (int, error) {
	var tried []int
	for {
		port, release, err := reservePort(base)
		if err != nil {
			return 0, err
		}
		hold(release)
		var from int64
		if fi, err := os.Stat(errorLog); err == nil {
			from = fi.Size()
		}
		err = start(port)
		if err == nil {
			return port, nil
		}
		taken := portTaken(readFrom(errorLog, from))
		switch {
		case len(tried) == 1 && taken:
			return 0, fmt.Errorf("port %d and then port %d already in use: %w", tried[0], port, err)
		case len(tried) == 1:
			return 0, fmt.Errorf("port %d already in use, then on port %d: %w", tried[0], port, err)
		case !taken:
			return 0, fmt.Errorf("port %d: %w", port, err)
		}
		tried = append(tried, port)
	}
}

// readFrom returns path from offset on ("" when it cannot be read).
func readFrom(path string, offset int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	b, _ := io.ReadAll(io.NewSectionReader(f, offset, 1<<30))
	return string(b)
}

// Restart stops and starts the server and waits until it accepts connections.
func (i *Instance) Restart(t testing.TB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()
	if err := i.svc.Restart(ctx); err != nil {
		t.Fatalf("testmysql: restart: %v", err)
	}
	if err := i.svc.WaitReady(ctx, readyTimeout); err != nil {
		t.Fatalf("testmysql: %v\n%s", err, i.logTail())
	}
}

// DSN is a go-sql-driver DSN for root (no password) over the socket.
func (i *Instance) DSN() string {
	return mysql.DSN(proto.ConnectParams{User: "root"}, i.Socket)
}

// logTail returns the end of the error log for failure messages.
func (i *Instance) logTail() string {
	b, _ := os.ReadFile(i.ErrorLog)
	const max = 4096
	if len(b) > max {
		b = b[len(b)-max:]
	}
	return string(b)
}

// Stop shuts the server down (SIGTERM, a clean shutdown) and waits for it
// to exit; Restart or the end of the test starts or removes it.
func (i *Instance) Stop(t testing.TB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
	defer cancel()
	if err := i.svc.Stop(ctx); err != nil {
		t.Fatalf("testmysql: stop: %v", err)
	}
}
