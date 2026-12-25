package testmysql_test

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
)

func variable(t *testing.T, db *sql.DB, name string) string {
	t.Helper()
	var v string
	if err := db.QueryRow("SELECT @@global." + name).Scan(&v); err != nil {
		t.Fatalf("@@%s: %v", name, err)
	}
	return v
}

// TestHostConfigRestartAndStart: ExtraArgs override the baseline, the
// managed block written through Host is validated and read on restart, and
// a stopped server (as after CLONE) comes back with Start.
func TestHostConfigRestartAndStart(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{ExtraArgs: []string{"--gtid-mode=OFF", "--enforce-gtid-consistency=OFF"}})
	ctx := context.Background()
	h := inst.Host()
	db, err := h.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if v := variable(t, db, "gtid_mode"); v != "OFF" {
		t.Fatalf("gtid_mode = %s, want OFF from ExtraArgs", v)
	}

	if _, err := h.WriteConfig("[mysqld]\nno_such_option=1\n"); err != nil {
		t.Fatal(err)
	}
	if err := h.ValidateConfig(ctx); err == nil || !strings.Contains(err.Error(), "no_such_option") {
		t.Fatalf("ValidateConfig with a bad option = %v", err)
	}
	path, err := h.WriteConfig("[mysqld]\ngtid_mode=ON\nenforce_gtid_consistency=ON\nsuper_read_only=ON\n")
	if err != nil {
		t.Fatal(err)
	}
	if path != inst.ConfigFile {
		t.Errorf("WriteConfig path = %q, want %q", path, inst.ConfigFile)
	}
	if err := h.ValidateConfig(ctx); err != nil {
		t.Fatal(err)
	}

	svc := h.Service()
	if err := svc.Restart(ctx); err != nil {
		t.Fatal(err)
	}
	if err := svc.WaitReady(ctx, time.Minute); err != nil {
		t.Fatal(err)
	}
	if v := variable(t, db, "gtid_mode"); v != "ON" {
		t.Errorf("gtid_mode after restart = %s, want ON from the managed block", v)
	}
	if v := variable(t, db, "super_read_only"); v != "1" {
		t.Errorf("super_read_only after restart = %s, want 1", v)
	}

	if err := svc.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if active, _ := svc.IsActive(ctx); active {
		t.Fatal("IsActive after Stop")
	}
	if err := svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := svc.WaitReady(ctx, time.Minute); err != nil {
		t.Fatal(err)
	}
	if active, _ := svc.IsActive(ctx); !active {
		t.Error("not active after Start")
	}
	if err := svc.Start(ctx); err != nil { // already running: no-op
		t.Fatal(err)
	}
}

// envKillChild marks the child process TestRestartRightAfterKill runs in.
const envKillChild = "TESTMYSQL_KILL_CHILD"

// TestRestartRightAfterKill: a server killed with SIGKILL comes back with
// Restart as soon as its cmdline is gone, while it is still an unreaped
// zombie whose pid is in mysql.sock.lock (mysqld counts that pid as a live
// server). The test runs again in a child process that makes itself a
// child subreaper, so the daemonised mysqld is reparented to that process,
// not to the host's init, and stays a zombie until the test reaps it: the
// state holds on every host, however fast its init reaps. A subreaper is
// process-wide, hence the child process.
func TestRestartRightAfterKill(t *testing.T) {
	if os.Getenv(envKillChild) == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestRestartRightAfterKill$", "-test.count=1", "-test.v", "-test.timeout=5m")
		cmd.Env = append(os.Environ(), envKillChild+"=1")
		out, err := cmd.CombinedOutput()
		t.Logf("child process:\n%s", out)
		if err != nil {
			t.Fatalf("child process: %v", err)
		}
		if strings.Contains(string(out), "--- SKIP: TestRestartRightAfterKill") {
			t.Skip("skipped in the child process")
		}
		if !strings.Contains(string(out), "--- PASS: TestRestartRightAfterKill") {
			t.Fatal("the child process did not run the test")
		}
		return
	}
	if err := testmysql.SetChildSubreaper(); err != nil {
		t.Fatalf("prctl(PR_SET_CHILD_SUBREAPER): %v", err)
	}
	// Reap what is left of this process's mysqlds once the instance is
	// gone (registered first, so it runs last).
	t.Cleanup(func() {
		for {
			if pid, err := syscall.Wait4(-1, nil, syscall.WNOHANG, nil); pid <= 0 || err != nil {
				return
			}
		}
	})
	inst := testmysql.Start(t, testmysql.Options{})
	b, err := os.ReadFile(inst.PIDFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	proc := "/proc/" + strconv.Itoa(pid)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		cmdline, err := os.ReadFile(proc + "/cmdline")
		if err != nil || !strings.Contains(string(cmdline), "--defaults-file="+inst.ConfigFile+"\x00") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("mysqld %d still running after SIGKILL", pid)
		}
	}
	// What this test is about: the killed server is a zombie of this
	// process, not reaped, and its pid is still in the socket lock.
	status, err := os.ReadFile(proc + "/status")
	if err != nil || !strings.Contains(string(status), "\nState:\tZ") ||
		!strings.Contains(string(status), "\nPPid:\t"+strconv.Itoa(os.Getpid())+"\n") {
		t.Fatalf("mysqld %d before the restart is not an unreaped zombie of this process (pid %d): %v\n%s", pid, os.Getpid(), err, status)
	}
	t.Logf("mysqld %d before the restart:\n%s", pid, status)
	if lock, err := os.ReadFile(inst.Socket + ".lock"); err != nil || strings.TrimSpace(string(lock)) != strconv.Itoa(pid) {
		t.Fatalf("socket lock before the restart: %q, %v; want pid %d", lock, err, pid)
	}
	inst.Restart(t)
	db, err := sql.Open("mysql", inst.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Ping(); err != nil {
		t.Fatalf("after the restart: %v", err)
	}
}

// recordingTB is a testing.TB that keeps what Errorf and Logf were given
// instead of failing the test.
type recordingTB struct {
	testing.TB
	mu         sync.Mutex
	errs, logs []string
}

func (r *recordingTB) Helper() {}

func (r *recordingTB) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}

func (r *recordingTB) Logf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logs = append(r.logs, fmt.Sprintf(format, args...))
}

// TestStopFailureNamesInstanceAndKeepsLogTail: a "mysqld" that ignores
// SIGTERM (a shell started with the instance's --defaults-file) is killed
// after the stop's wait; the error names the pid, the directory, the port
// and the server id (F5), and before the directory goes the cleanup logs
// what it read before the stop (processlist, clone_status: here the reads
// failed, which is noted, not fatal) and the end of the error log.
func TestStopFailureNamesInstanceAndKeepsLogTail(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "inst")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	i := testmysql.NewStopped(dir, 33999, 4242)
	if err := os.WriteFile(i.ErrorLog, []byte("[Note] [MY-010067] Giving 3 client threads a chance to die gracefully\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The shell writes trapped once SIGTERM is ignored; the stop waits
	// for that file, so the signal never lands before the trap.
	trapped := filepath.Join(t.TempDir(), "trapped")
	cmd := exec.Command("/bin/sh", "-c", `trap '' TERM; : > "$1"; while :; do sleep 1; done`, "sh", trapped,
		"--defaults-file="+i.ConfigFile)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	pid := cmd.Process.Pid
	// Reap the shell once killed, so it does not stay a zombie.
	go cmd.Wait()
	if err := os.WriteFile(i.PIDFile, []byte(strconv.Itoa(pid)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(trapped); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the fake mysqld never wrote %s: its SIGTERM trap is not known to be set", trapped)
		}
	}

	rec := &recordingTB{TB: t}
	i.Teardown(rec, time.Second)
	want := fmt.Sprintf("mysqld %d (dir %s, port %d, server id %d) killed after shutdown timeout", pid, dir, 33999, 4242)
	if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], want) {
		t.Errorf("errors %q, want one holding %q", rec.errs, want)
	}
	logs := strings.Join(rec.logs, "\n")
	for _, part := range []string{"processlist", "clone_status", "Giving 3 client threads a chance to die gracefully", dir} {
		if !strings.Contains(logs, part) {
			t.Errorf("logs miss %q:\n%s", part, logs)
		}
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("instance directory after the cleanup: %v, want removed", err)
	}
}

// fakePortRange writes an ip_local_port_range file holding lo and hi and
// has reservePort read it for the rest of t.
func fakePortRange(t *testing.T, lo, hi int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ip_local_port_range")
	if err := os.WriteFile(path, []byte(fmt.Sprintf("%d\t%d\n", lo, hi)), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(testmysql.SetPortRangeFile(path))
	return path
}

// TestPortOutsideEphemeralRange: with the kernel's ephemeral range
// 32768-60999, fifty reservations held at once are fifty distinct ports,
// none in that range and none privileged.
func TestPortOutsideEphemeralRange(t *testing.T) {
	fakePortRange(t, 32768, 60999)
	base := t.TempDir()
	seen := map[int]bool{}
	for k := 0; k < 50; k++ {
		port, release, err := testmysql.ReservePort(base)
		if err != nil {
			t.Fatalf("reservation %d: %v", k, err)
		}
		t.Cleanup(release)
		if port >= 32768 && port <= 60999 || port < 1024 || port > 65535 {
			t.Errorf("port %d is in the ephemeral range or not a usable port", port)
		}
		if seen[port] {
			t.Errorf("port %d reserved twice while held", port)
		}
		seen[port] = true
	}
}

// Environment of TestPortReservedAcrossInstances's child processes.
const (
	envPortChildBase  = "TESTMYSQL_PORT_CHILD_BASE"
	envPortChildRange = "TESTMYSQL_PORT_CHILD_RANGE"
)

// TestPortReservedAcrossInstances: two processes (this test run again)
// reserving at the same time, with only three ports outside the ephemeral
// range, never get the same port while both hold theirs; once they
// release, all three ports can be reserved again.
func TestPortReservedAcrossInstances(t *testing.T) {
	if base := os.Getenv(envPortChildBase); base != "" {
		restore := testmysql.SetPortRangeFile(os.Getenv(envPortChildRange))
		defer restore()
		port, release, err := testmysql.ReservePort(base)
		if err != nil {
			fmt.Println("reserve error:", err)
			os.Exit(1)
		}
		fmt.Printf("reserved port %d\n", port)
		io.Copy(io.Discard, os.Stdin) // held until the parent closes stdin
		release()
		return
	}
	rangeFile := fakePortRange(t, 1024, 65532)
	base := t.TempDir()
	type child struct {
		cmd   *exec.Cmd
		stdin io.WriteCloser
		line  chan string
	}
	spawn := func() *child {
		cmd := exec.Command(os.Args[0], "-test.run=^TestPortReservedAcrossInstances$", "-test.count=1")
		cmd.Env = append(os.Environ(), envPortChildBase+"="+base, envPortChildRange+"="+rangeFile)
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		c := &child{cmd: cmd, stdin: stdin, line: make(chan string, 1)}
		go func() {
			r := bufio.NewReader(stdout)
			line, _ := r.ReadString('\n')
			c.line <- strings.TrimSpace(line)
			io.Copy(io.Discard, r)
		}()
		return c
	}
	// Each child prints its port while it holds it and holds it until its
	// stdin is closed, so both lines read means both ports held at once.
	for round := 0; round < 5; round++ {
		a, b := spawn(), spawn()
		var lines [2]string
		for k, c := range []*child{a, b} {
			select {
			case lines[k] = <-c.line:
			case <-time.After(time.Minute):
				t.Fatalf("round %d: child %d printed nothing", round, k)
			}
		}
		for _, c := range []*child{a, b} {
			c.stdin.Close()
			if err := c.cmd.Wait(); err != nil {
				t.Fatalf("round %d: child: %v (it said %q)", round, err, lines)
			}
		}
		if !strings.HasPrefix(lines[0], "reserved port ") || !strings.HasPrefix(lines[1], "reserved port ") {
			t.Fatalf("round %d: children said %q", round, lines)
		}
		if lines[0] == lines[1] {
			t.Fatalf("round %d: both processes got %s", round, lines[0])
		}
	}
	got := map[int]bool{}
	for k := 0; k < 3; k++ {
		port, release, err := testmysql.ReservePort(base)
		if err != nil {
			t.Fatalf("after the children released, reservation %d: %v", k, err)
		}
		t.Cleanup(release)
		got[port] = true
	}
	if !got[65533] || !got[65534] || !got[65535] {
		t.Errorf("after release reserved %v, want 65533, 65534 and 65535", got)
	}
	if port, _, err := testmysql.ReservePort(base); err == nil {
		t.Errorf("a fourth reservation with all three ports held got %d", port)
	}
}

// TestPortRetryOnAddressInUse: a start whose error log (the part written
// during that try) says the port was taken is tried once more on another
// port, both reservations held until the test ends; a second such failure
// ends it with an error naming both ports; any other failure is not
// retried.
func TestPortRetryOnAddressInUse(t *testing.T) {
	fakePortRange(t, 32768, 60999)
	inUse := []string{
		"2026-12-06T10:00:00.000000Z 0 [ERROR] [MY-010262] [Server] Can't start server: Bind on TCP/IP port: Address already in use\n",
		"2026-12-06T10:00:00.000000Z 0 [ERROR] [MY-010257] [Server] Do you already have another mysqld server running on port: 40000 ?\n",
	}
	for _, line := range inUse {
		base := t.TempDir()
		errorLog := filepath.Join(t.TempDir(), "error.log")
		var held []func()
		hold := func(release func()) { held = append(held, release) }
		var tried []int
		port, err := testmysql.StartOnReservedPort(base, errorLog, hold, func(port int) error {
			tried = append(tried, port)
			if len(tried) == 1 {
				appendFile(t, errorLog, line)
				return errors.New("start mysqld: exit status 1")
			}
			// The first try's lines stay in the log; they do not count again.
			appendFile(t, errorLog, "[System] [MY-010931] [Server] ready for connections\n")
			return nil
		})
		if err != nil || len(tried) != 2 || tried[0] == tried[1] || port != tried[1] {
			t.Fatalf("log %q: port %d, err %v, tried %v; want the second try on another port", line, port, err, tried)
		}
		if len(held) != 2 {
			t.Errorf("%d reservations handed over to be held, want 2", len(held))
		}
		for _, release := range held {
			release()
		}
	}

	base := t.TempDir()
	errorLog := filepath.Join(t.TempDir(), "error.log")
	var tried []int
	_, err := testmysql.StartOnReservedPort(base, errorLog, func(r func()) { t.Cleanup(r) }, func(port int) error {
		tried = append(tried, port)
		appendFile(t, errorLog, inUse[0])
		return errors.New("start mysqld: exit status 1")
	})
	if err == nil || len(tried) != 2 {
		t.Fatalf("two tries in use: err %v, tried %v", err, tried)
	}
	for _, p := range tried {
		if !strings.Contains(err.Error(), strconv.Itoa(p)) {
			t.Errorf("error %q does not name port %d", err, p)
		}
	}

	errorLog = filepath.Join(t.TempDir(), "error.log")
	tried = nil
	_, err = testmysql.StartOnReservedPort(t.TempDir(), errorLog, func(r func()) { t.Cleanup(r) }, func(port int) error {
		tried = append(tried, port)
		appendFile(t, errorLog, "[ERROR] [MY-010119] [Server] Aborting\n")
		return errors.New("start mysqld: exit status 1")
	})
	if err == nil || len(tried) != 1 || !strings.Contains(err.Error(), strconv.Itoa(tried[0])) {
		t.Errorf("other failure: err %v, tried %v; want one try and an error naming its port", err, tried)
	}
}

func appendFile(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

// TestSweepOldTestDirs: test directories (mysqltest-…) older than the
// limit go; a younger one, a dbpanel-… directory of any age, a mysqltest-…
// file and a mysqltest-… symlink (and what it points to) stay.
func TestSweepOldTestDirs(t *testing.T) {
	base := t.TempDir()
	now := time.Now()
	mk := func(name string, age time.Duration) string {
		p := filepath.Join(base, name)
		if err := os.MkdirAll(filepath.Join(p, "data"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
		return p
	}
	old := mk("mysqltest-123-4", 25*time.Hour)
	oldRetry := mk("mysqltest-123-4-1", 25*time.Hour)
	oldBackup := mk("mysqltest-backup-99", 25*time.Hour)
	oldE2E := mk("mysqltest-e2e-backup-1234567", 25*time.Hour)
	// Named like the rig's prefix but not a shape the rig makes, as a
	// person may name an installation (mysqltest is also MySQL's test
	// client).
	human := []string{mk("mysqltest-8.0", 25*time.Hour), mk("mysqltest-backup-old", 25*time.Hour),
		mk("mysqltest-1-2-3-4", 25*time.Hour), mk("mysqltest-", 25*time.Hour), mk("mysqltest-e2e-backup-", 25*time.Hour)}
	young := mk("mysqltest-123-5", 23*time.Hour)
	product := mk("dbpanel-backup-test-1", 25*time.Hour)
	productState := mk("dbpanel", 25*time.Hour)
	target := mk("elsewhere", 25*time.Hour)
	link := filepath.Join(base, "mysqltest-link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(base, "mysqltest-port-40000.lock")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{link, file} {
		if err := os.Chtimes(p, now.Add(-25*time.Hour), now.Add(-25*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}

	if err := testmysql.SweepOldTestDirs(base, 24*time.Hour, now); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{old, oldRetry, oldBackup, oldE2E} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: %v, want removed", p, err)
		}
	}
	for _, p := range append([]string{young, product, productState, target, link, file}, human...) {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("%s: %v, want kept", p, err)
		}
	}
	if testmysql.TestDirPrefix != "mysqltest-" || testmysql.BackupTestDirPrefix != "mysqltest-backup-" ||
		testmysql.E2EBackupTestDirPrefix != "mysqltest-e2e-backup-" {
		t.Errorf("prefixes %q %q %q", testmysql.TestDirPrefix, testmysql.BackupTestDirPrefix, testmysql.E2EBackupTestDirPrefix)
	}
	if err := testmysql.SweepOldTestDirs(filepath.Join(base, "missing"), 24*time.Hour, now); err != nil {
		t.Errorf("missing base: %v", err)
	}
}

// TestPortCandidatesSkipDefaultPorts: the candidates are the ports from
// 1024 up outside the ephemeral range, without MySQL's default ports 3306
// and 33060, the product's own defaults.
func TestPortCandidatesSkipDefaultPorts(t *testing.T) {
	c := map[int]bool{}
	for _, p := range testmysql.PortCandidates(40000, 40010) {
		c[p] = true
	}
	for _, p := range []int{3306, 33060, 1023, 40000, 40005, 40010} {
		if c[p] {
			t.Errorf("port %d is a candidate", p)
		}
	}
	for _, p := range []int{1024, 3305, 3307, 33059, 33061, 39999, 40011, 65535} {
		if !c[p] {
			t.Errorf("port %d is not a candidate", p)
		}
	}
}

// TestPortSkipsUnusableLockFiles: a reservation path that is a symlink
// (never followed) or not a regular file is someone else's: the port is
// skipped, not the reservation failed, and the symlink's target is never
// locked.
func TestPortSkipsUnusableLockFiles(t *testing.T) {
	fakePortRange(t, 1024, 65532)
	base := t.TempDir()
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(base, "mysqltest-port-65533.lock")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "mysqltest-port-65534.lock", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	for k := 0; k < 5; k++ {
		port, release, err := testmysql.ReservePort(base)
		if err != nil || port != 65535 {
			t.Fatalf("reservation %d: port %d, %v; want 65535", k, port, err)
		}
		if _, _, err := testmysql.ReservePort(base); err == nil || !strings.Contains(err.Error(), "no free port") {
			t.Errorf("with 65535 held: %v, want no free port", err)
		}
		release()
	}
	f, err := os.Open(target)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Errorf("the symlink's target is locked: %v", err)
	}
	if fi, err := os.Lstat(filepath.Join(base, "mysqltest-port-65533.lock")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the planted symlink: %v, %v", fi, err)
	}
}

// TestStartServerUUID: Options.ServerUUID gives a fresh instance that
// server_uuid from its first start on.
func TestStartServerUUID(t *testing.T) {
	const uuid = "0b7c5a3e-9f21-4d6a-8c41-5e2f7a90b1d3"
	inst := testmysql.Start(t, testmysql.Options{ServerUUID: uuid})
	db, err := inst.Host().Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if got := variable(t, db, "server_uuid"); got != uuid {
		t.Fatalf("server_uuid = %s, want %s", got, uuid)
	}
}

// TestBindHostIP: the instance answers on 127.0.0.1 and on the machine's own
// non-loopback address, and a client can choose its source address.
func TestBindHostIP(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{BindHostIP: true,
		ExtraArgs: []string{"--skip-name-resolve=ON"}})
	host := testmysql.HostIP(t)
	if ip := net.ParseIP(host); ip == nil || ip.To4() == nil || ip.IsLoopback() {
		t.Fatalf("HostIP = %q, want a non-loopback IPv4 address", host)
	}
	port := strconv.Itoa(inst.Port)
	for _, a := range []string{"127.0.0.1", host} {
		c, err := net.DialTimeout("tcp", net.JoinHostPort(a, port), 5*time.Second)
		if err != nil {
			t.Fatalf("dial %s: %v", a, err)
		}
		c.Close()
	}

	root, err := sql.Open("mysql", inst.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, err := root.Exec("CREATE USER bind_probe@'%' IDENTIFIED BY 'Bind-probe-1'"); err != nil {
		t.Fatal(err)
	}
	gomysql.RegisterDialContext("bindprobe", testmysql.DialFrom("127.0.0.2"))
	defer gomysql.DeregisterDialContext("bindprobe")
	db, err := sql.Open("mysql", "bind_probe:Bind-probe-1@bindprobe("+net.JoinHostPort(host, port)+")/?tls=skip-verify")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var user string
	if err := db.QueryRow("SELECT USER()").Scan(&user); err != nil {
		t.Fatal(err)
	}
	if user != "bind_probe@127.0.0.2" {
		t.Fatalf("USER() = %q, want bind_probe@127.0.0.2", user)
	}
}
