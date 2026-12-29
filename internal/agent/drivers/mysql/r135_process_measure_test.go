package mysql_test

// Measurements U1 and U2 of the R-135 design: what /proc says about the
// mysqld that answers, for the ways of starting it that can run here. The
// results are in docs/superpowers/ledgers/2026-12-29-r135-measurements.md.
// One top-level test per process. U4 (Docker) is in r135_docker_measure_test.go.

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
)

// r135Series is the MySQL series of inst ("8.0", "9.7"), logged with the
// full version. Every fact here was measured on those two only, so another
// series fails: its behaviour has to be measured first.
func r135Series(t *testing.T, inst *testmysql.Instance) string {
	t.Helper()
	version, series := instanceVersion(t, inst)
	t.Logf("mysqld %s", version)
	if series != "8.0" && series != "9.7" {
		t.Errorf("MySQL series %s was not measured (ledger 2026-12-29 has 8.0 and 9.7)", series)
	}
	return series
}

// r135PeerPID is SO_PEERCRED's pid on a fresh connection to the unix socket,
// read after the server's first bytes.
func r135PeerPID(t *testing.T, socket string) int {
	t.Helper()
	c, err := net.DialTimeout("unix", socket, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Read(make([]byte, 4)); err != nil {
		t.Fatal(err)
	}
	raw, err := c.(*net.UnixConn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var cred *syscall.Ucred
	var cerr error
	if err := raw.Control(func(fd uintptr) {
		cred, cerr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil || cerr != nil {
		t.Fatal(err, cerr)
	}
	return int(cred.Pid)
}

// Socket states of /proc/net/tcp.
const (
	r135Established = "01"
	r135Listen      = "0A"
)

// r135Inode is the inode and uid of the socket in state whose local port is
// local and, unless remote is 0, whose other port is remote.
func r135Inode(local, remote int, state string) (inode string, uid int, found bool) {
	for _, table := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		f, err := os.Open(table)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(bufio.NewReaderSize(f, 256<<10))
		for sc.Scan() {
			v := strings.Fields(sc.Text())
			if len(v) < 10 || v[3] != state || v[9] == "0" || !strings.HasSuffix(v[1], fmt.Sprintf(":%04X", local)) {
				continue
			}
			if remote != 0 && !strings.HasSuffix(v[2], fmt.Sprintf(":%04X", remote)) {
				continue
			}
			f.Close()
			uid, _ = strconv.Atoi(v[7])
			return v[9], uid, true
		}
		f.Close()
	}
	return "", 0, false
}

// r135Pids are the pids of /proc.
func r135Pids() []int {
	entries, _ := os.ReadDir("/proc")
	var out []int
	for _, e := range entries {
		if n, err := strconv.Atoi(e.Name()); err == nil {
			out = append(out, n)
		}
	}
	return out
}

func r135Comm(pid int) string {
	b, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/comm")
	return strings.TrimSpace(string(b))
}

// r135Holds reports whether pid has socket inode open.
func r135Holds(pid int, inode string) bool {
	dir := "/proc/" + strconv.Itoa(pid) + "/fd"
	fds, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	want := "socket:[" + inode + "]"
	for _, fd := range fds {
		if l, err := os.Readlink(dir + "/" + fd.Name()); err == nil && l == want {
			return true
		}
	}
	return false
}

// r135Holders are all processes that hold socket inode.
func r135Holders(inode string) []int {
	var out []int
	for _, pid := range r135Pids() {
		if r135Holds(pid, inode) {
			out = append(out, pid)
		}
	}
	return out
}

// r135Handshake reads the start of the server's first packet, which has to
// be a handshake (protocol 10), not a refusal of the client's address: after
// that the server has accepted the connection and keeps it open.
func r135Handshake(c net.Conn) error {
	c.SetDeadline(time.Now().Add(10 * time.Second))
	b := make([]byte, 5)
	if _, err := io.ReadFull(c, b); err != nil {
		return err
	}
	if b[4] != 10 {
		return fmt.Errorf("first packet is no handshake (byte %#x)", b[4])
	}
	return nil
}

// r135Conn is an open connection that has had the server's first bytes.
type r135Conn struct {
	local, remote int
	close         func() error
}

func r135Greeting(addr string) (r135Conn, error) {
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return r135Conn{}, err
	}
	if err := r135Handshake(c); err != nil {
		c.Close()
		return r135Conn{}, err
	}
	return r135Conn{local: c.LocalAddr().(*net.TCPAddr).Port, remote: c.RemoteAddr().(*net.TCPAddr).Port, close: c.Close}, nil
}

// r135TCPServer connects to addr, waits for the server's handshake and
// returns the holders and uid of the server's end of that connection.
func r135TCPServer(t *testing.T, addr string) (holders []int, uid int, found bool) {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := r135Handshake(c); err != nil {
		t.Fatalf("%s: %v", addr, err)
	}
	var inode string
	for range 10 {
		inode, uid, found = r135Inode(c.RemoteAddr().(*net.TCPAddr).Port, c.LocalAddr().(*net.TCPAddr).Port, r135Established)
		if found {
			return r135Holders(inode), uid, true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return nil, 0, false
}

func r135PPid(pid int) int {
	b, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "PPid:"); ok {
			n, _ := strconv.Atoi(strings.TrimSpace(v))
			return n
		}
	}
	return 0
}

// r135SameDir reports whether pid's working directory is dir, by device and
// inode.
func r135SameDir(t *testing.T, pid int, dir string) bool {
	t.Helper()
	cwd, err := os.Stat("/proc/" + strconv.Itoa(pid) + "/cwd")
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	return os.SameFile(cwd, fi)
}

// r135Facts are U1 and U2 for the running server of inst, started as how:
// which process SO_PEERCRED names, which holds the TCP listener and an
// accepted connection, what the pid file says, and where its cwd is. It
// asserts that all of them are one mysqld whose cwd is datadir, and returns
// its pid.
func r135Facts(t *testing.T, how string, inst *testmysql.Instance, datadir string) int {
	t.Helper()
	pid := r135PeerPID(t, inst.Socket)
	var parents []string
	for p := r135PPid(pid); p > 0; p = r135PPid(p) {
		parents = append(parents, fmt.Sprintf("%d(%s)", p, r135Comm(p)))
		if p == os.Getpid() {
			break
		}
	}
	linode, _, ok := r135Inode(inst.Port, 0, r135Listen)
	if !ok {
		t.Fatalf("%s: no listening socket on port %d", how, inst.Port)
	}
	listeners := r135Holders(linode)
	accepted, _, _ := r135TCPServer(t, "127.0.0.1:"+strconv.Itoa(inst.Port))
	pidFile, _ := os.ReadFile(inst.PIDFile)
	cwd, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/cwd")
	if err != nil {
		t.Fatal(err)
	}
	var reported string
	if err := rootDB(t, inst).QueryRow("SELECT @@datadir").Scan(&reported); err != nil {
		t.Fatal(err)
	}
	same := r135SameDir(t, pid, datadir)
	t.Logf("%s: SO_PEERCRED pid=%d comm=%s parents=%v listener=%v accepted=%v pidfile=%s cwd=%q same-inode-as-%s=%v @@datadir=%q",
		how, pid, r135Comm(pid), parents, listeners, accepted, strings.TrimSpace(string(pidFile)), cwd, datadir, same, reported)
	if r135Comm(pid) != "mysqld" {
		t.Errorf("%s: SO_PEERCRED names %s, want mysqld", how, r135Comm(pid))
	}
	if fmt.Sprint(listeners) != fmt.Sprint([]int{pid}) || fmt.Sprint(accepted) != fmt.Sprint([]int{pid}) {
		t.Errorf("%s: TCP listener %v, accepted %v; want the SO_PEERCRED process %d alone", how, listeners, accepted, pid)
	}
	if strings.TrimSpace(string(pidFile)) != strconv.Itoa(pid) {
		t.Errorf("%s: pid file %q, want %d", how, pidFile, pid)
	}
	if !same {
		t.Errorf("%s: cwd %q is not %s", how, cwd, datadir)
	}
	return pid
}

// r135WaitPing waits until inst answers on its socket.
func r135WaitPing(t *testing.T, inst *testmysql.Instance) {
	t.Helper()
	db := rootDB(t, inst)
	for deadline := time.Now().Add(time.Minute); db.Ping() != nil; time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			b, _ := os.ReadFile(inst.ErrorLog)
			t.Fatalf("mysqld did not answer:\n%s", b)
		}
	}
}

// r135Term sends SIGTERM to the server of inst and waits until it is gone,
// for the starts whose process the harness does not know.
func r135Term(t *testing.T, inst *testmysql.Instance) {
	t.Helper()
	b, err := os.ReadFile(inst.PIDFile)
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		return
	}
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(100 * time.Millisecond) {
		cmdline, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
		if err != nil || len(cmdline) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("mysqld %d did not stop on SIGTERM", pid)
		}
	}
}

// r135Safe runs inst under mysqld_safe (the host's script; ledir, when set,
// is the directory of another build's mysqld), checks r135Facts and stops it.
func r135Safe(t *testing.T, how, safe, ledir string, inst *testmysql.Instance) {
	t.Helper()
	args := []string{"--defaults-file=" + inst.ConfigFile}
	if ledir != "" {
		args = append(args, "--ledir="+ledir, "--basedir="+filepath.Dir(filepath.Dir(ledir)))
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, safe, args...)
	cmd.Dir = inst.Dir
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	defer func() {
		r135Term(t, inst)
		select {
		case <-done:
		case <-time.After(time.Minute):
			cancel()
			<-done
			t.Errorf("%s: mysqld_safe did not exit:\n%s", how, out.String())
		}
		cancel()
	}()
	r135WaitPing(t, inst)
	pid := r135Facts(t, how, inst, inst.DataDir)
	exe, _ := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
	t.Logf("%s: mysqld binary %s, parent %s", how, exe, r135Comm(r135PPid(pid)))
	if want, err := filepath.EvalSymlinks(inst.Layout().MysqldPath); err != nil || exe != want {
		t.Errorf("%s: mysqld binary %s, want %s (%v)", how, exe, want, err)
	}
	if got := r135Comm(r135PPid(pid)); got != "mysqld_safe" {
		t.Errorf("%s: parent is %s, want mysqld_safe", how, got)
	}
	// Under mysqld_safe RESTART starts a new process.
	if _, err := rootDB(t, inst).Exec("RESTART"); err != nil {
		t.Fatalf("%s: RESTART: %v", how, err)
	}
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(200 * time.Millisecond) {
		b, _ := os.ReadFile(inst.PIDFile)
		if p, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && p != pid {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: RESTART: the pid did not change", how)
		}
	}
	r135WaitPing(t, inst)
	second := r135Facts(t, how+", after RESTART", inst, inst.DataDir)
	t.Logf("%s: RESTART: pid %d -> %d, parent now %s", how, pid, second, r135Comm(r135PPid(second)))
	if got := r135Comm(r135PPid(second)); got != "mysqld_safe" {
		t.Errorf("%s: after RESTART the parent is %s, want mysqld_safe", how, got)
	}
}

func TestR135Measure_U1U2(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	series := r135Series(t, inst)

	// The harness starts with --daemonize. No process of the start stays
	// behind, so the server cannot restart itself.
	first := r135Facts(t, "daemonize", inst, inst.DataDir)
	if got := r135Comm(r135PPid(first)); got == "mysqld" || got == "mysqld_safe" {
		t.Errorf("daemonize: parent of the server is %s", got)
	}
	_, err := rootDB(t, inst).Exec("RESTART")
	t.Logf("daemonize: RESTART: %v", err)
	if n := mysqlErrNumber(err); n != 3707 {
		t.Errorf("daemonize: RESTART errno %d, want 3707", n)
	}

	// Direct start in the foreground, the test as its parent.
	t.Run("Direct", func(t *testing.T) {
		amRunAs(t, inst, nil)
		pid := r135Facts(t, "direct", inst, inst.DataDir)
		if r135PPid(pid) != os.Getpid() {
			t.Errorf("direct: parent is %d, want the test", r135PPid(pid))
		}
	})

	safe := "/usr/bin/mysqld_safe"
	t.Run("MysqldSafe", func(t *testing.T) {
		if _, err := os.Stat(safe); err != nil {
			t.Skip("no " + safe)
		}
		inst.Stop(t)
		ledir := ""
		if series != "8.0" {
			// The 9.7.4 build here has no mysqld_safe: the host's 8.0
			// script runs that build's mysqld.
			exe, err := filepath.EvalSymlinks(inst.Layout().MysqldPath)
			if err != nil {
				t.Fatal(err)
			}
			ledir = filepath.Dir(exe)
		}
		r135Safe(t, "mysqld_safe", safe, ledir, inst)
	})

	// The data directory given as a symlink to the real one.
	inst.Stop(t)
	link := filepath.Join(inst.Dir, "data-link")
	if err := os.Symlink(inst.DataDir, link); err != nil {
		t.Fatal(err)
	}
	cnf, err := os.ReadFile(inst.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	with := strings.Replace(string(cnf), "datadir="+inst.DataDir+"\n", "datadir="+link+"\n", 1)
	if with == string(cnf) {
		t.Fatal("datadir line not found")
	}
	if err := os.WriteFile(inst.ConfigFile, []byte(with), 0o644); err != nil {
		t.Fatal(err)
	}
	inst.Restart(t)
	pid := r135Facts(t, "symlinked datadir, daemonize", inst, link)
	cwd, _ := os.Readlink("/proc/" + strconv.Itoa(pid) + "/cwd")
	if cwd != inst.DataDir {
		t.Errorf("symlinked datadir: cwd reads %q, want the real directory %q", cwd, inst.DataDir)
	}
	var reported string
	if err := rootDB(t, inst).QueryRow("SELECT @@datadir").Scan(&reported); err != nil {
		t.Fatal(err)
	}
	if reported != link+"/" {
		t.Errorf("symlinked datadir: @@datadir = %q, want the link %q as given", reported, link+"/")
	}
	lfi, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	cfi, err := os.Stat("/proc/" + strconv.Itoa(pid) + "/cwd")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("symlinked datadir: same inode as the link itself (lstat)=%v", os.SameFile(lfi, cfi))
	if os.SameFile(lfi, cfi) {
		t.Error("symlinked datadir: cwd matches the link's own inode; want only the directory behind it")
	}
}

// r135Namespaces turns on the two measurements that start programs in
// namespaces of their own (the init script and Docker). The ordinary run of
// this package starts neither.
const r135Namespaces = "DBPANEL_TEST_MYSQL_NAMESPACES"

// r135InitChild marks the run of the init script measurement inside its own
// namespaces.
const r135InitChild = "DBPANEL_R135_INIT_CHILD"

// r135OptIn skips unless the namespaced measurements were asked for.
func r135OptIn(t *testing.T) {
	t.Helper()
	if os.Getenv(r135Namespaces) == "" {
		t.Skip("set " + r135Namespaces + "=1 to run this measurement in namespaces of its own")
	}
}

// r135Reexec runs the current test again under unshare with flags, with env
// set, and reports its output. The run has a PID namespace of its own, whose
// first process it is: when it ends, however it ends, the kernel kills every
// process it started. It dies with this process too.
func r135Reexec(t *testing.T, env string, flags ...string) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("needs root for unshare")
	}
	ns := append(append([]string{}, flags...), "--pid", "--fork", "--kill-child", "--mount-proc", "--propagation", "private")
	if out, err := exec.Command("unshare", append(append([]string{}, ns...), "true")...).CombinedOutput(); err != nil {
		t.Skipf("unshare cannot make the namespaces: %v %s", err, out)
	}
	cmd := exec.Command("unshare", append(ns, os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v", "-test.timeout=8m")...)
	cmd.Env = append(os.Environ(), env+"=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	// Pdeathsig follows the thread that started the process.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	out, err := cmd.CombinedOutput()
	t.Logf("in its own namespaces:\n%s", out)
	if err != nil {
		t.Fatalf("the run in its own namespaces failed: %v", err)
	}
	if strings.Contains(string(out), "--- SKIP: "+t.Name()) {
		t.Skip("skipped in its own namespaces, see above")
	}
}

// r135PrivateDirs hides each of dirs that exists behind an empty tmpfs, in
// the mount namespace of the run.
func r135PrivateDirs(t *testing.T, dirs ...string) {
	t.Helper()
	for _, dir := range dirs {
		if _, err := os.Stat(dir); err != nil {
			continue
		}
		if err := syscall.Mount("tmpfs", dir, "tmpfs", 0, ""); err != nil {
			t.Skipf("cannot mount a tmpfs on %s: %v", dir, err)
		}
	}
}

// The distribution's init script, /etc/init.d/mysql, with a throwaway
// /etc/mysql mounted over the real one in a private mount namespace. The
// script belongs to the host's 8.0 package.
func TestR135Measure_U1U2InitScript(t *testing.T) {
	const script = "/etc/init.d/mysql"
	r135OptIn(t)
	for _, need := range []string{script, "/usr/bin/mysqld_safe", "/etc/mysql"} {
		if _, err := os.Stat(need); err != nil {
			t.Skip("no " + need)
		}
	}
	if _, err := user.Lookup("mysql"); err != nil {
		t.Skip(err)
	}
	if os.Getenv(testmysql.EnvPath) != "" {
		t.Skip("the init script runs /usr/sbin/mysqld, not another build")
	}
	if os.Getenv(r135InitChild) == "" {
		r135Reexec(t, r135InitChild, "-m")
		return
	}
	// The script makes /var/run/mysqld when it is missing: not on the host.
	r135PrivateDirs(t, "/run")
	inst := testmysql.Start(t, testmysql.Options{})
	if series := r135Series(t, inst); series != "8.0" {
		t.Fatalf("the host's init script measured with series %s", series)
	}
	inst.Stop(t)
	if out, err := exec.Command("chown", "-R", "mysql:mysql", inst.Dir).CombinedOutput(); err != nil {
		t.Fatalf("chown: %v %s", err, out)
	}
	cnf, err := os.ReadFile(inst.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	conf := strings.Replace(string(cnf), "user=nobody\n", "user=mysql\n", 1)
	etc := filepath.Join(inst.Dir, "etc-mysql")
	if err := os.Mkdir(etc, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]struct {
		body string
		mode os.FileMode
	}{
		"my.cnf":       {conf, 0o644},
		"debian.cnf":   {"[client]\nuser=root\nsocket=" + inst.Socket + "\n", 0o600},
		"debian-start": {"#!/bin/sh\nexit 0\n", 0o755},
	} {
		if err := os.WriteFile(filepath.Join(etc, name), []byte(f.body), f.mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mount(etc, "/etc/mysql", "", syscall.MS_BIND, ""); err != nil {
		t.Skipf("cannot mount over /etc/mysql: %v", err)
	}
	t.Cleanup(func() { syscall.Unmount("/etc/mysql", syscall.MNT_DETACH) })
	// Set once the server runs: mysqld_safe writes its last log lines after
	// mysqld has gone, into the directory the harness removes.
	safe := 0
	t.Cleanup(func() {
		r135Term(t, inst)
		for deadline := time.Now().Add(time.Minute); safe > 0; time.Sleep(100 * time.Millisecond) {
			if b, err := os.ReadFile("/proc/" + strconv.Itoa(safe) + "/cmdline"); err != nil || len(b) == 0 {
				return
			}
			if time.Now().After(deadline) {
				t.Errorf("mysqld_safe %d did not exit", safe)
				return
			}
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	start := exec.CommandContext(ctx, script, "start")
	// The script leaves mysqld_safe running: give it a file, not a pipe.
	log, err := os.Create(filepath.Join(inst.Dir, "init.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	start.Stdout, start.Stderr = log, log
	err = start.Run()
	out, _ := os.ReadFile(log.Name())
	t.Logf("%s start: %v\n%s", script, err, out)
	if err != nil {
		t.Skipf("%s could not start MySQL here: %v", script, err)
	}
	db := rootDB(t, inst)
	for deadline := time.Now().Add(time.Minute); db.Ping() != nil; time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			b, _ := os.ReadFile(inst.ErrorLog)
			t.Skipf("%s could not start MySQL here:\n%s", script, b)
		}
	}
	pid := r135Facts(t, "init script", inst, inst.DataDir)
	safe = r135PPid(pid)
	if got := r135Comm(safe); got != "mysqld_safe" {
		t.Errorf("init script: parent is %s, want mysqld_safe", got)
	}
}
