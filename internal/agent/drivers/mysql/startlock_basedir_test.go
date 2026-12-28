package mysql_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/probe"
)

// helpBaseDir is the basedir row of mysqld --no-defaults --verbose --help,
// trailing slashes trimmed.
func helpBaseDir(t *testing.T, mysqld string) string {
	t.Helper()
	out, _ := exec.Command(mysqld, "--no-defaults", "--verbose", "--help").Output()
	for _, ln := range strings.Split(string(out), "\n") {
		if f := strings.Fields(ln); len(f) == 2 && f[0] == "basedir" {
			if d := strings.TrimRight(f[1], "/"); d != "" {
				return d
			}
			return "/"
		}
	}
	return ""
}

// firstOptionUser is the first user option the host's system option files
// give mysqld ("" when none).
func firstOptionUser(t *testing.T, mysqld string) string {
	t.Helper()
	cmd := exec.Command(mysqld, "--print-defaults")
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/nonexistent"}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("--print-defaults: %v", err)
	}
	for _, w := range strings.Fields(string(out)) {
		if v, ok := strings.CutPrefix(w, "--user="); ok {
			return v
		}
	}
	return ""
}

// printDefaultsInitFiles runs mysqld --print-defaults with env, as cred
// when it is not nil, and returns the init_file values it prints, in order.
func printDefaultsInitFiles(t *testing.T, mysqld string, cred *syscall.Credential, env []string) []string {
	t.Helper()
	cmd := exec.Command(mysqld, "--print-defaults")
	cmd.Env = env
	cmd.Dir = "/"
	if cred != nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: cred}
	}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("--print-defaults %q: %v", env, err)
	}
	var files []string
	for _, w := range strings.Fields(string(out)) {
		k, v, _ := strings.Cut(strings.TrimPrefix(w, "--"), "=")
		if strings.ReplaceAll(k, "-", "_") == "init_file" {
			files = append(files, v)
		}
	}
	return files
}

// TestBaseDirMyCnfReadByMysqldSafeStart measures U19 (b) on the real
// mysqld and mysqld_safe (design item 6, Behaviour 2): mysqld_safe started
// without an inherited MYSQL_HOME sets MYSQL_HOME to the basedir it finds
// from its own location, so mysqld reads <basedir>/my.cnf after the system
// option files. (i) An init_file there after the agent's line is the one
// mysqld runs; (ii) both --print-defaults runs with MYSQL_HOME=<basedir>
// (root with HOME=/nonexistent, the service account with its home) print
// the init_file arguments in that order; (iii) a <basedir>/my.cnf without
// init_file leaves the lock file the one mysqld runs. mysqld_safe does not
// follow a basedir option in an option file for MYSQL_HOME (U19 (a)), so
// the host's real basedir is used. Every mysqld test on the host would
// read that file, so it carries testCnfMark, exists only while its case
// runs, is removed again by the next run when a timeout or a kill left it,
// and the test skips when the host has a <basedir>/my.cnf of its own. The agent's line sits in
// the instance's own my.cnf, which <basedir>/my.cnf includes first (the
// host's system option files cannot be touched by a test).
func TestBaseDirMyCnfReadByMysqldSafeStart(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("starts mysqld_safe as root")
	}
	safe, err := exec.LookPath("mysqld_safe")
	if err != nil {
		t.Skip("no mysqld_safe")
	}
	mysqld, err := mysql.FindMysqld(probe.RealSystem())
	if err != nil {
		t.Skip("no mysqld")
	}
	base := helpBaseDir(t, mysqld)
	if base == "" {
		t.Fatal("mysqld --verbose --help prints no basedir row")
	}
	// mysqld_safe's MYSQL_HOME is the parent of its own directory when a
	// mysqld lies below it (U19 (a)).
	if d := filepath.Dir(filepath.Dir(safe)); d != base {
		t.Skipf("mysqld_safe's basedir %s is not mysqld's %s", d, base)
	}
	cnf := filepath.Join(base, "my.cnf")
	// A leftover of this test's own (a timeout or a killed run skips
	// t.Cleanup) is removed; the host's own file is never touched.
	if ok, err := claimTestCnf(cnf); err != nil {
		t.Fatalf("%s: %v", cnf, err)
	} else if !ok {
		t.Skipf("%s exists on this host and is not this test's", cnf)
	}
	// The test's own deadline, well inside -timeout: each mysqld_safe
	// start below needs at most mysqldSafeWait to answer and to stop.
	if dl, ok := t.Deadline(); ok && time.Until(dl) < 7*time.Minute {
		t.Skipf("needs 7 minutes, -timeout leaves %v", time.Until(dl).Round(time.Second))
	}
	started := time.Now()

	// mysqld keeps the first --user it reads and mysqld_safe's start reads
	// the host's system option files first, so the instance runs as the
	// account those name (Debian: mysql).
	runAs := firstOptionUser(t, mysqld)
	if runAs == "" {
		runAs = "nobody"
	}
	t.Setenv(testmysql.EnvUser, runAs)
	inst := testmysql.Start(t, testmysql.Options{})
	inst.Stop(t)
	acct, err := user.Lookup(runAs)
	if err != nil {
		t.Fatal(err)
	}
	uid, _ := strconv.ParseUint(acct.Uid, 10, 32)
	gid, _ := strconv.ParseUint(acct.Gid, 10, 32)
	cred := &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}

	lock, err := mysql.StartLockPath(inst.Layout())
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(inst.Dir, "other-init.sql")
	for p, b := range map[string]string{lock: mysql.StartLockContent, other: "SET @dbpanel_other_init = 1;\n"} {
		if err := os.WriteFile(p, []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	main, err := os.ReadFile(inst.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	block := "# BEGIN dbpanel\n" + mysql.WithStartLockLine("", lock) + "# END dbpanel\n"
	if err := os.WriteFile(inst.ConfigFile, append(main, block...), 0o644); err != nil {
		t.Fatal(err)
	}

	// The agent's view: an init-script layout whose basedir row is base.
	// The instance has one option file, so today's check reads it with
	// --defaults-file (and says locked); the extra judgement reads the
	// system option files and <basedir>/my.cnf.
	t.Cleanup(mysql.SetMACConfinement(func(mysql.Layout) string { return "" }))
	t.Setenv("MYSQL_HOME", "")
	l := inst.Layout()
	l.ServiceKind = mysql.ServiceInitScript
	l.BaseDir = base
	h := mysql.NewHost(l, nil, nil, probe.RealSystem(), nil)
	ctx := context.Background()

	t.Cleanup(func() {
		if ok, err := claimTestCnf(cnf); !ok || err != nil {
			t.Errorf("remove %s: ok %v, %v", cnf, ok, err)
		}
	})
	if st := mysql.StartLockStatus(ctx, h, false); !st.Locked {
		t.Errorf("no %s: %+v, want locked", cnf, st)
	}
	for _, c := range []struct {
		name, body, want, reason string
	}{
		{"init_file after the agent's line", "!include " + inst.ConfigFile + "\n[mysqld]\ninit_file=" + other + "\n", other,
			"init_file lain dibaca sesudah baris agent: " + other + "; pemeriksaan ini ikut membaca '" + cnf +
				"', yang bisa dibaca mysqld saat dijalankan mysqld_safe (misalnya saat boot)"},
		{"no init_file", "!include " + inst.ConfigFile + "\n[mysqld]\nmax_connections=50\n", lock, ""},
	} {
		// Each case's mysqld_safe start needs up to mysqldSafeWait to answer
		// and again to stop; stop before writing the file when that would
		// pass the 7 minutes.
		if left := 7*time.Minute - time.Since(started); left < 2*mysqldSafeWait {
			t.Fatalf("%s: only %v left of the test's 7 minutes", c.name, left.Round(time.Second))
		}
		if err := writeTestCnf(cnf, c.body); err != nil {
			t.Fatal(err)
		}
		measureBaseDirCase(t, baseDirCase{c.name, c.want, c.reason}, base, mysqld, runAs, cred, acct.HomeDir, safe, inst, h)
		// The file is on the host only while its case runs.
		if err := os.Remove(cnf); err != nil {
			t.Fatal(err)
		}
	}
}

// mysqldSafeWait bounds how long a mysqld_safe start may take to answer,
// and again to stop.
const mysqldSafeWait = 75 * time.Second

// measureBaseDirCase is one case of TestBaseDirMyCnfReadByMysqldSafeStart
// with <basedir>/my.cnf in place.
func measureBaseDirCase(t *testing.T, c baseDirCase, base, mysqld, runAs string, cred *syscall.Credential, home, safe string, inst *testmysql.Instance, h mysql.Host) {
	t.Helper()
	ctx := context.Background()
	env := []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "MYSQL_HOME=" + base}
	for _, run := range []struct {
		who  string
		cred *syscall.Credential
		home string
	}{{"root", nil, "/nonexistent"}, {runAs, cred, home}} {
		files := printDefaultsInitFiles(t, mysqld, run.cred, append(env, "HOME="+run.home))
		if len(files) == 0 || files[len(files)-1] != c.want {
			t.Errorf("%s: --print-defaults as %s with MYSQL_HOME=%s: init_file %q, want %s last", c.name, run.who, base, files, c.want)
		} else {
			t.Logf("%s: --print-defaults as %s: init_file %q", c.name, run.who, files)
		}
	}
	if st := mysql.CheckStartLock(ctx, h); !st.Locked {
		t.Errorf("%s: today's check: %+v, want locked", c.name, st)
	}
	st := mysql.StartLockStatus(ctx, h, false)
	t.Logf("%s: start lock state %+v", c.name, st)
	if st.Locked != (c.reason == "") || st.Reason != c.reason {
		t.Errorf("%s: start lock state %+v, want reason %q", c.name, st, c.reason)
	}
	got := initFileOfMysqldSafeStart(t, safe, inst)
	t.Logf("%s: mysqld_safe start: @@init_file = %s", c.name, got)
	if got != c.want {
		t.Errorf("%s: @@init_file = %q, want %q", c.name, got, c.want)
	}
}

// baseDirCase is one case of TestBaseDirMyCnfReadByMysqldSafeStart: the
// init_file mysqld runs and the start lock reason ("" for locked).
type baseDirCase struct{ name, want, reason string }

// initFileOfMysqldSafeStart starts inst's server through mysqld_safe with
// no arguments and no MYSQL_HOME (as an init script's su - does), reads
// @@init_file and shuts the server down again.
func initFileOfMysqldSafeStart(t *testing.T, safe string, inst *testmysql.Instance) string {
	t.Helper()
	logf, err := os.CreateTemp(t.TempDir(), "mysqld_safe-*.log")
	if err != nil {
		t.Fatal(err)
	}
	defer logf.Close()
	cmd := exec.Command(safe)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/nonexistent", "USER=root"}
	cmd.Dir = "/"
	cmd.Stdout, cmd.Stderr = logf, logf
	// Its own process group: mysqld_safe and the mysqld it runs are killed
	// together on every path that leaves them running, so no mysqld_safe
	// is left to restart mysqld on a later run's (or the host's) my.cnf.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var waitErr error
	exited := make(chan struct{})
	go func() { waitErr = cmd.Wait(); close(exited) }()
	kill := func() {
		select {
		case <-exited:
			return
		default:
		}
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		select {
		case <-exited:
		case <-time.After(30 * time.Second):
			t.Errorf("mysqld_safe (pid %d) still runs after SIGKILL to its group", cmd.Process.Pid)
		}
	}
	t.Cleanup(kill)
	shutdown := func() {
		var out bytes.Buffer
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		sd := exec.CommandContext(ctx, "mysqladmin", "-uroot", "-S", inst.Socket, "shutdown")
		sd.Stdout, sd.Stderr = &out, &out
		_ = sd.Run()
		select {
		case <-exited:
		case <-time.After(mysqldSafeWait):
			t.Errorf("mysqld_safe did not exit after shutdown: %s", out.String())
			kill()
		}
	}

	db, err := sql.Open("mysql", inst.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	deadline := time.Now().Add(mysqldSafeWait)
	var initFile sql.NullString
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err = db.QueryRowContext(ctx, "SELECT @@init_file").Scan(&initFile)
		cancel()
		if err == nil {
			break
		}
		select {
		case <-exited:
			werr := waitErr
			log, _ := os.ReadFile(logf.Name())
			elog, _ := os.ReadFile(inst.ErrorLog)
			if len(elog) > 4096 {
				elog = elog[len(elog)-4096:]
			}
			t.Fatalf("mysqld_safe exited (%v) before MySQL answered: %v\n%s\nerror log:\n%s", werr, err, log, elog)
		default:
		}
		if time.Now().After(deadline) {
			shutdown()
			kill()
			t.Fatalf("MySQL started by mysqld_safe does not answer: %v", err)
		}
		time.Sleep(500 * time.Millisecond)
	}
	shutdown()
	return initFile.String
}

// baseDirFakeHost answers mysqld --print-defaults with today (runs without
// MYSQL_HOME=<basedir>) or extra (runs with it), and records the
// environment and ids of every run.
type baseDirFakeHost struct {
	mysql.Host
	mu        sync.Mutex
	today     string
	extra     string
	extraFail bool
	todayFail bool
	// extraAccount, when set, answers the extra runs as the service
	// account in place of extra.
	extraAccount string
	envs         [][]string
	creds        []*syscall.Credential
	// unit answers systemctl show ("" for the stock unit of the layout's
	// mysqld, User=nobody) and unitEnv systemctl show-environment;
	// unitFail and unitEnvFail make each fail.
	unit, unitEnv         string
	unitFail, unitEnvFail bool
}

func (h *baseDirFakeHost) Exec(ctx context.Context, stdin io.Reader, stdout io.Writer, name string, args ...string) error {
	return h.ExecEnvAs(ctx, nil, nil, stdin, stdout, name, args...)
}

func (h *baseDirFakeHost) ExecEnv(ctx context.Context, env []string, stdin io.Reader, stdout io.Writer, name string, args ...string) error {
	return h.ExecEnvAs(ctx, nil, env, stdin, stdout, name, args...)
}

func (h *baseDirFakeHost) ExecEnvAs(_ context.Context, cred *syscall.Credential, env []string, _ io.Reader, stdout io.Writer, name string, args ...string) error {
	if name == "systemctl" {
		return h.systemctl(stdout, args)
	}
	h.mu.Lock()
	h.envs = append(h.envs, slices.Clone(env))
	h.creds = append(h.creds, cred)
	out := h.today
	extra := h.isExtra(env)
	if extra {
		out = h.extra
		if cred != nil && h.extraAccount != "" {
			out = h.extraAccount
		}
	}
	// The unit's other defaults file holds no lock.
	if len(args) > 0 && strings.HasSuffix(args[0], "/other.cnf") {
		out = "--user=mysql"
	}
	fail := extra && h.extraFail || !extra && h.todayFail
	h.mu.Unlock()
	if fail {
		return errors.New("mysqld gagal (test)")
	}
	_, err := io.WriteString(stdout, "/usr/sbin/mysqld would have been started with the following arguments:\n"+out+" \n")
	return err
}

// systemctl answers the start lock check's two systemctl questions.
func (h *baseDirFakeHost) systemctl(stdout io.Writer, args []string) error {
	h.mu.Lock()
	out, fail := h.unit, h.unitFail
	if len(args) > 0 && args[0] == "show-environment" {
		out, fail = h.unitEnv, h.unitEnvFail
	} else if out == "" {
		out = unitShow("nobody", h.Layout().MysqldPath, h.Layout().MysqldPath)
	}
	h.mu.Unlock()
	if fail {
		return errors.New("Failed to connect to bus")
	}
	_, err := io.WriteString(stdout, out)
	return err
}

// unitShow is what systemctl show prints for a loaded unit of the stock
// layout (User=, one ExecStart of argv, MYSQLD_PARENT_PID), with extra
// property lines.
func unitShow(user, path, argv string, extra ...string) string {
	return "LoadState=loaded\nNeedDaemonReload=no\nUser=" + user + "\nRootDirectory=\nRootImage=\n" +
		"ExecStart={ path=" + path + " ; argv[]=" + argv + " ; ignore_errors=no ; start_time=[n/a] ; stop_time=[n/a] ; pid=0 ; code=(null) ; status=0/0 }\n" +
		"Environment=MYSQLD_PARENT_PID=1\n" + strings.Join(extra, "\n") + "\n"
}

func (h *baseDirFakeHost) isExtra(env []string) bool {
	b := h.Layout().BaseDir
	return b != "" && slices.Contains(env, "MYSQL_HOME="+filepath.Clean(b))
}

// counts are the runs recorded so far: all, extra as root, extra as the
// service account.
func (h *baseDirFakeHost) counts() (all, extraRoot, extraAccount int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, env := range h.envs {
		if h.isExtra(env) {
			if h.creds[i] == nil {
				extraRoot++
			} else {
				extraAccount++
			}
		}
	}
	return len(h.envs), extraRoot, extraAccount
}

func (h *baseDirFakeHost) reset() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.envs, h.creds = nil, nil
}

// trustedDir is a new directory whose path is owned by root and writable
// by no one else up to /, so <dir>/my.cnf is judged with both runs.
func trustedDir(t *testing.T) string {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("needs root-owned directories")
	}
	for _, parent := range []string{"/var/lib", "/opt", "/root"} {
		dir, err := os.MkdirTemp(parent, "dbpanel-basedir-")
		if err != nil {
			continue
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "my.cnf"), []byte("[mysqld]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, accountOnly, ok := mysql.BaseDirOptionFile(mysql.Layout{ServiceKind: mysql.ServiceInitScript, BaseDir: dir})
		if err := os.Remove(filepath.Join(dir, "my.cnf")); err != nil {
			t.Fatal(err)
		}
		if ok && !accountOnly {
			return dir
		}
	}
	t.Skip("no root-owned directory that only root can write")
	return ""
}

// newBaseDirHost is a locked layout (the agent's line in my.cnf, the lock
// file beside it, three option files so today's check runs as root and as
// the service account) of kind with basedir base; with cnf, base/my.cnf
// exists. today's runs read the agent's line last.
func newBaseDirHost(t *testing.T, kind, base string, cnf bool) (*baseDirFakeHost, string) {
	t.Helper()
	t.Cleanup(mysql.SetMACConfinement(func(mysql.Layout) string { return "" }))
	t.Setenv("MYSQL_HOME", "")
	dir := openDir(t)
	main := filepath.Join(dir, "my.cnf")
	l := mysql.Layout{MysqldPath: "/nonexistent/mysqld", ConfigFile: main,
		ConfigFiles: []string{main, "/etc/mysql/my.cnf", "~/.my.cnf"}, DataDir: filepath.Join(dir, "data"),
		ServiceKind: kind, BaseDir: base}
	lock, err := mysql.StartLockPath(l)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(main, []byte("[mysqld]\nuser=nobody\n# BEGIN dbpanel\n[mysqld]\ninit_file="+lock+"\n# END dbpanel\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lock, []byte(mysql.StartLockContent), 0o644); err != nil {
		t.Fatal(err)
	}
	if cnf {
		if err := os.WriteFile(filepath.Join(base, "my.cnf"), []byte("[mysqld]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	h := &baseDirFakeHost{Host: mysql.NewHost(l, nil, nil, probe.RealSystem(), nil),
		today: "--user=nobody --init_file=" + lock, extra: "--user=nobody --init_file=" + lock}
	return h, lock
}

// p170 is the P170 tail for path.
func p170(path string) string {
	return "; pemeriksaan ini ikut membaca '" + path + "', yang bisa dibaca mysqld saat dijalankan mysqld_safe (misalnya saat boot)"
}

var allServiceKinds = []string{mysql.ServiceSystemd, mysql.ServiceInitScript, mysql.ServiceMysqldSafe, mysql.ServiceUnknown}

// notLockedTodayRows are the states in which today's check says not
// locked, each set up on a locked newBaseDirHost.
var notLockedTodayRows = []struct {
	name  string
	setup func(t *testing.T, h *baseDirFakeHost, lock string) mysql.Host
}{
	{"no config file known", func(t *testing.T, h *baseDirFakeHost, lock string) mysql.Host {
		l := h.Layout()
		l.ConfigFile = ""
		return &baseDirFakeHost{Host: mysql.NewHost(l, nil, nil, probe.RealSystem(), nil), today: h.today, extra: h.extra}
	}},
	{"lock directory inside datadir", func(t *testing.T, h *baseDirFakeHost, lock string) mysql.Host {
		l := h.Layout()
		l.DataDir = filepath.Dir(l.ConfigFile)
		return &baseDirFakeHost{Host: mysql.NewHost(l, nil, nil, probe.RealSystem(), nil), today: h.today, extra: h.extra}
	}},
	{"no line", func(t *testing.T, h *baseDirFakeHost, lock string) mysql.Host {
		if err := os.WriteFile(h.Layout().ConfigFile, []byte("[mysqld]\nuser=nobody\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return h
	}},
	{"no lock file", func(t *testing.T, h *baseDirFakeHost, lock string) mysql.Host {
		if err := os.Remove(lock); err != nil {
			t.Fatal(err)
		}
		return h
	}},
	{"wrong lock content", func(t *testing.T, h *baseDirFakeHost, lock string) mysql.Host {
		if err := os.WriteFile(lock, []byte("SELECT 1;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return h
	}},
	{"--print-defaults fails", func(t *testing.T, h *baseDirFakeHost, lock string) mysql.Host {
		h.todayFail = true
		return h
	}},
	{"service account unknown", func(t *testing.T, h *baseDirFakeHost, lock string) mysql.Host {
		h.today = "--user=dbpanel-no-such-user --init_file=" + lock
		return h
	}},
	{"maximum- prefix", func(t *testing.T, h *baseDirFakeHost, lock string) mysql.Host {
		h.today = "--user=nobody --maximum-init_file=/op/m.sql --init_file=" + lock
		return h
	}},
	{"agent's line not read", func(t *testing.T, h *baseDirFakeHost, lock string) mysql.Host {
		h.today = "--user=nobody"
		return h
	}},
	{"prefixed option after the line", func(t *testing.T, h *baseDirFakeHost, lock string) mysql.Host {
		h.today = "--user=nobody --init_file=" + lock + " --loose-init_file=/op/l.sql"
		return h
	}},
	{"other init_file after the line", func(t *testing.T, h *baseDirFakeHost, lock string) mysql.Host {
		h.today = "--user=nobody --init_file=/op/a.sql --init_file=" + lock + " --init_file=/op/b.sql"
		return h
	}},
	{"lock file unreadable by the account", func(t *testing.T, h *baseDirFakeHost, lock string) mysql.Host {
		if err := os.Chmod(lock, 0o600); err != nil {
			t.Fatal(err)
		}
		return h
	}},
	{"AppArmor", func(t *testing.T, h *baseDirFakeHost, lock string) mysql.Host {
		t.Cleanup(mysql.SetMACConfinement(func(mysql.Layout) string { return "apparmor" }))
		return h
	}},
}

// TestStartLockNeverLooserThanToday is Behaviour 1's acceptance test:
// wherever today's check says not locked, the new check says the same,
// reason included, for every kind, with and without <basedir>/my.cnf.
func TestStartLockNeverLooserThanToday(t *testing.T) {
	base := trustedDir(t)
	ctx := context.Background()
	for _, row := range notLockedTodayRows {
		for _, kind := range allServiceKinds {
			for _, cnf := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/cnf=%v", row.name, kind, cnf), func(t *testing.T) {
					h, lock := newBaseDirHost(t, kind, base, cnf)
					if cnf {
						t.Cleanup(func() { os.Remove(filepath.Join(base, "my.cnf")) })
					}
					// The extra runs, were they made, would say not locked.
					h.extra = "--user=nobody --init_file=" + lock + " --init_file=/op/extra.sql"
					hh := row.setup(t, h, lock)
					today := mysql.CheckStartLock(ctx, hh)
					if today.Locked || today.Reason == "" {
						t.Fatalf("row is not a not-locked state today: %+v", today)
					}
					if got := mysql.StartLockStatus(ctx, hh, false); !reflect.DeepEqual(got, today) {
						t.Errorf("new check %+v, today %+v", got, today)
					}
				})
			}
		}
	}
}

func TestBaseDirJudgedOnlyForInitScript(t *testing.T) {
	base := trustedDir(t)
	ctx := context.Background()
	for _, kind := range allServiceKinds {
		h, lock := newBaseDirHost(t, kind, base, true)
		h.extra = "--user=nobody --init_file=" + lock + " --init_file=/op/extra.sql"
		st := mysql.StartLockStatus(ctx, h, false)
		all, er, ea := h.counts()
		if kind == mysql.ServiceInitScript {
			if all != 4 || er != 1 || ea != 1 || st.Locked {
				t.Errorf("%s: runs %d (extra root %d, account %d), state %+v; want 4 runs, one extra each, not locked", kind, all, er, ea, st)
			}
			continue
		}
		if all != 2 || er+ea != 0 || !st.Locked {
			t.Errorf("%s: runs %d (extra root %d, account %d), state %+v; want today's 2 runs only, locked", kind, all, er, ea, st)
		}
	}
}

func TestBaseDirJudgedOnlyWhenFileExists(t *testing.T) {
	base := trustedDir(t)
	ctx := context.Background()
	h, lock := newBaseDirHost(t, mysql.ServiceInitScript, base, false)
	h.extra = "--user=nobody --init_file=" + lock + " --init_file=/op/extra.sql"
	if st := mysql.StartLockStatus(ctx, h, false); !st.Locked {
		t.Errorf("no my.cnf: %+v, want locked", st)
	}
	if all, er, ea := h.counts(); all != 2 || er+ea != 0 {
		t.Errorf("no my.cnf: runs %d (extra %d, %d), want 2, none extra", all, er, ea)
	}
	// Checked on every check, not remembered.
	cnf := filepath.Join(base, "my.cnf")
	if err := os.WriteFile(cnf, []byte("[mysqld]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(cnf) })
	h.reset()
	if st := mysql.StartLockStatus(ctx, h, false); st.Locked {
		t.Errorf("my.cnf: %+v, want not locked", st)
	}
	if all, er, ea := h.counts(); all != 4 || er != 1 || ea != 1 {
		t.Errorf("my.cnf: runs %d (extra %d, %d), want 4, two extra", all, er, ea)
	}
	if err := os.Remove(cnf); err != nil {
		t.Fatal(err)
	}
	h.reset()
	if st := mysql.StartLockStatus(ctx, h, false); !st.Locked {
		t.Errorf("my.cnf gone: %+v, want locked", st)
	}
	if all, _, _ := h.counts(); all != 2 {
		t.Errorf("my.cnf gone: runs %d, want 2", all)
	}
}

func TestBaseDirSkippedWhenAgentMySQLHomeIsBaseDir(t *testing.T) {
	base := trustedDir(t)
	h, lock := newBaseDirHost(t, mysql.ServiceInitScript, base, true)
	t.Cleanup(func() { os.Remove(filepath.Join(base, "my.cnf")) })
	h.extra = "--user=nobody --init_file=" + lock + " --init_file=/op/extra.sql"
	t.Setenv("MYSQL_HOME", base+"/")
	if st := mysql.StartLockStatus(context.Background(), h, false); !st.Locked {
		t.Errorf("%+v, want today's answer (locked)", st)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.envs) != 2 {
		t.Errorf("runs %d, want today's 2", len(h.envs))
	}
	for _, env := range h.envs {
		if !slices.Equal(env[1:], []string{"MYSQL_HOME=" + base + "/"}) {
			t.Errorf("env %q, want the agent's MYSQL_HOME only", env)
		}
	}
}

func TestBaseDirSkippedWithoutBasedirRow(t *testing.T) {
	base := trustedDir(t)
	h, lock := newBaseDirHost(t, mysql.ServiceInitScript, base, true)
	t.Cleanup(func() { os.Remove(filepath.Join(base, "my.cnf")) })
	l := h.Layout()
	l.BaseDir = ""
	h2 := &baseDirFakeHost{Host: mysql.NewHost(l, nil, nil, probe.RealSystem(), nil), today: h.today,
		extra: "--user=nobody --init_file=" + lock + " --init_file=/op/extra.sql"}
	if st := mysql.StartLockStatus(context.Background(), h2, false); !st.Locked {
		t.Errorf("%+v, want locked", st)
	}
	if all, _, _ := h2.counts(); all != 2 {
		t.Errorf("runs %d, want today's 2", all)
	}
	if _, _, ok := mysql.BaseDirOptionFile(l); ok {
		t.Error("BaseDirOptionFile ok without a basedir")
	}
}

func TestBaseDirRunReplacesMySQLHome(t *testing.T) {
	base := trustedDir(t)
	h, _ := newBaseDirHost(t, mysql.ServiceInitScript, base, true)
	t.Cleanup(func() { os.Remove(filepath.Join(base, "my.cnf")) })
	t.Setenv("MYSQL_HOME", "/srv/agent-mysql-home")
	if st := mysql.StartLockStatus(context.Background(), h, false); !st.Locked {
		t.Errorf("%+v, want locked", st)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	extra := 0
	for _, env := range h.envs {
		var homes []string
		for _, e := range env {
			if v, ok := strings.CutPrefix(e, "MYSQL_HOME="); ok {
				homes = append(homes, v)
			}
		}
		if len(homes) != 1 {
			t.Errorf("env %q: MYSQL_HOME %d times, want once", env, len(homes))
			continue
		}
		if homes[0] == base {
			extra++
		} else if homes[0] != "/srv/agent-mysql-home" {
			t.Errorf("env %q", env)
		}
	}
	if extra != 2 {
		t.Errorf("extra runs %d, want 2 (root, account)", extra)
	}
}

// accountOnlyCheck asserts that the extra judgement of h ran as the
// service account only and still judged it.
func accountOnlyCheck(t *testing.T, h *baseDirFakeHost, lock, path string) {
	t.Helper()
	h.extra = "--user=nobody --init_file=" + lock + " --init_file=/op/extra.sql"
	st := mysql.StartLockStatus(context.Background(), h, false)
	if _, er, ea := h.counts(); er != 0 || ea != 1 {
		t.Errorf("extra runs as root %d, as the account %d; want 0 and 1", er, ea)
	}
	if want := "init_file lain dibaca sesudah baris agent: /op/extra.sql" + p170(path); st.Locked || st.Reason != want {
		t.Errorf("%+v, want reason %q", st, want)
	}
}

func TestBaseDirNotRootOwnedAccountRunOnly(t *testing.T) {
	base := trustedDir(t)
	nobody, err := user.Lookup("nobody")
	if err != nil {
		t.Skip("no nobody account")
	}
	uid, _ := strconv.Atoi(nobody.Uid)
	cnf := filepath.Join(base, "my.cnf")
	for _, c := range []struct {
		name  string
		setup func(t *testing.T)
	}{
		{"file owned by nobody", func(t *testing.T) {
			if err := os.Chown(cnf, uid, -1); err != nil {
				t.Fatal(err)
			}
		}},
		{"file writable by others", func(t *testing.T) {
			if err := os.Chmod(cnf, 0o646); err != nil {
				t.Fatal(err)
			}
		}},
		{"file writable by its group", func(t *testing.T) {
			if err := os.Chmod(cnf, 0o664); err != nil {
				t.Fatal(err)
			}
		}},
		{"directory owned by nobody", func(t *testing.T) {
			if err := os.Chown(base, uid, -1); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chown(base, 0, -1) })
		}},
		{"directory writable by its group", func(t *testing.T) {
			if err := os.Chmod(base, 0o775); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(base, 0o755) })
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, lock := newBaseDirHost(t, mysql.ServiceInitScript, base, true)
			t.Cleanup(func() { os.Remove(cnf) })
			c.setup(t)
			if _, accountOnly, ok := mysql.BaseDirOptionFile(h.Layout()); !ok || !accountOnly {
				t.Errorf("BaseDirOptionFile: accountOnly %v ok %v, want both true", accountOnly, ok)
			}
			accountOnlyCheck(t, h, lock, cnf)
		})
	}
}

func TestBaseDirSymlinkToForeignDirAccountRunOnly(t *testing.T) {
	base := trustedDir(t)
	nobody, err := user.Lookup("nobody")
	if err != nil {
		t.Skip("no nobody account")
	}
	uid, _ := strconv.Atoi(nobody.Uid)
	foreign := filepath.Join(base, "foreign")
	if err := os.Mkdir(foreign, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(foreign, uid, -1); err != nil {
		t.Fatal(err)
	}
	// The file itself is root's and writable by no one else; the directory
	// it really lies in is not root's.
	if err := os.WriteFile(filepath.Join(foreign, "my.cnf"), []byte("[mysqld]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(foreign, link); err != nil {
		t.Fatal(err)
	}
	h, lock := newBaseDirHost(t, mysql.ServiceInitScript, link, false)
	path, accountOnly, ok := mysql.BaseDirOptionFile(h.Layout())
	if !ok || !accountOnly || path != filepath.Join(link, "my.cnf") {
		t.Errorf("BaseDirOptionFile = %q accountOnly %v ok %v; want %s/my.cnf, account only", path, accountOnly, ok, link)
	}
	accountOnlyCheck(t, h, lock, filepath.Join(link, "my.cnf"))
}

func TestBaseDirInitFileAfterAgentLineNotLocked(t *testing.T) {
	base := trustedDir(t)
	h, lock := newBaseDirHost(t, mysql.ServiceInitScript, base, true)
	cnf := filepath.Join(base, "my.cnf")
	t.Cleanup(func() { os.Remove(cnf) })
	h.extra = "--user=nobody --init_file=/op/a.sql --init_file=" + lock + " --init_file=/op/b.sql"
	st := mysql.StartLockStatus(context.Background(), h, false)
	want := "init_file lain dibaca sesudah baris agent: /op/b.sql; pemeriksaan ini ikut membaca '" + cnf +
		"', yang bisa dibaca mysqld saat dijalankan mysqld_safe (misalnya saat boot)"
	if st.Locked || st.Reason != want || !st.Present || st.File != lock {
		t.Errorf("%+v\nwant reason %q", st, want)
	}
	if !slices.Equal(st.OperatorInitFiles, []string{"/op/a.sql"}) {
		t.Errorf("operator init files %q, want the extra run's /op/a.sql", st.OperatorInitFiles)
	}
	// A prefixed option after the line: today's text, with the tail.
	h.extra = "--user=nobody --init_file=" + lock + " --loose-init-file=/op/c.sql"
	st = mysql.StartLockStatus(context.Background(), h, false)
	if want := "opsi --loose-init-file=/op/c.sql dibaca sesudah baris agent; kunci start tidak terjamin" + p170(cnf); st.Locked || st.Reason != want {
		t.Errorf("%+v\nwant reason %q", st, want)
	}
}

func TestBaseDirTailWholeAtLongestReason(t *testing.T) {
	path80 := "/" + strings.Repeat("d", 72) + "/my.cnf"
	if len(path80) != 80 {
		t.Fatalf("path is %d bytes", len(path80))
	}
	tail := mysql.BaseDirTail(path80)
	if tail != p170(path80) || len(tail) != 187 {
		t.Fatalf("tail %q (%d bytes), want P170 with the path, 187 bytes", tail, len(tail))
	}
	// Today's longest reasons carry values from option files: cut there,
	// never in the tail, on a rune boundary.
	for _, reason := range []string{
		"init_file lain dibaca sesudah baris agent: /" + strings.Repeat("é", 400),
		"konfigurasi efektif MySQL tidak bisa dibaca: " + strings.Repeat("ü", 300),
		strings.Repeat("a", 112) + "€€",
	} {
		got := mysql.ReasonWithTail(reason, tail)
		if len(got) > mysql.MaxStartLockReason || !strings.HasSuffix(got, tail) || !utf8.ValidString(got) ||
			!strings.HasPrefix(reason, strings.TrimSuffix(got, tail)) {
			t.Errorf("ReasonWithTail = %q (%d bytes)", got, len(got))
		}
		if head := strings.TrimSuffix(got, tail); len(reason) > mysql.MaxStartLockReason-len(tail) && len(head) < mysql.MaxStartLockReason-len(tail)-utf8.UTFMax {
			t.Errorf("reason cut to %d bytes, want close to %d", len(head), mysql.MaxStartLockReason-len(tail))
		}
	}
	if got := mysql.ReasonWithTail("pendek", tail); got != "pendek"+tail {
		t.Errorf("short reason: %q", got)
	}

	// Through the check: an operator's init_file value of 1000 bytes.
	base := trustedDir(t)
	h, lock := newBaseDirHost(t, mysql.ServiceInitScript, base, true)
	cnf := filepath.Join(base, "my.cnf")
	t.Cleanup(func() { os.Remove(cnf) })
	h.extra = "--user=nobody --init_file=" + lock + " --init_file=/" + strings.Repeat("ö", 500)
	st := mysql.StartLockStatus(context.Background(), h, false)
	if st.Locked || len(st.Reason) > mysql.MaxStartLockReason || !strings.HasSuffix(st.Reason, p170(cnf)) || !utf8.ValidString(st.Reason) ||
		!strings.HasPrefix(st.Reason, "init_file lain dibaca sesudah baris agent: /ö") {
		t.Errorf("%q (%d bytes)", st.Reason, len(st.Reason))
	}
}

func TestBaseDirTailPathReplaced(t *testing.T) {
	const words = "my.cnf di direktori dasar MySQL"
	for _, path := range []string{
		"/usr/lokal/é/my.cnf",
		"/usr/x'y/my.cnf",
		"/usr/x\"y/my.cnf",
		"/usr/x\ty/my.cnf",
		"/" + strings.Repeat("d", 73) + "/my.cnf",
	} {
		if got, want := mysql.BaseDirTail(path), p170(words); got != want {
			t.Errorf("%q: tail %q, want %q", path, got, want)
		}
	}
	if got := mysql.BaseDirTail("/usr/my.cnf"); got != p170("/usr/my.cnf") {
		t.Errorf("plain path: %q", got)
	}
}

func TestBaseDirRunErrorNotLocked(t *testing.T) {
	base := trustedDir(t)
	cnf := filepath.Join(base, "my.cnf")
	ctx := context.Background()

	h, _ := newBaseDirHost(t, mysql.ServiceInitScript, base, true)
	t.Cleanup(func() { os.Remove(cnf) })
	h.extraFail = true
	st := mysql.StartLockStatus(ctx, h, false)
	if want := "konfigurasi efektif MySQL tidak bisa dibaca: mysqld gagal (test)" + p170(cnf); st.Locked || st.Reason != want {
		t.Errorf("run fails: %+v\nwant reason %q", st, want)
	}

	// <basedir>/my.cnf names an account without a home.
	t.Cleanup(mysql.SetLookupUser(func(name string) (*user.User, error) {
		if name == "dbpanel-nohome" {
			return &user.User{Username: name, Uid: "65534", Gid: "65534"}, nil
		}
		return user.Lookup(name)
	}))
	h2, lock := newBaseDirHost(t, mysql.ServiceInitScript, base, true)
	h2.extra = "--user=dbpanel-nohome --init_file=" + lock
	st = mysql.StartLockStatus(ctx, h2, false)
	if want := "konfigurasi efektif MySQL tidak bisa dibaca: akun layanan MySQL dbpanel-nohome tidak punya direktori home; ~/.my.cnf tidak bisa diperiksa" + p170(cnf); st.Locked || st.Reason != want {
		t.Errorf("account without a home: %+v\nwant reason %q", st, want)
	}
}

// TestBaseDirAccountOnlyUserDiffers: with the root run left out, the
// account comes from today's root run; an account run that reads another
// user is not vouched for (P189).
func TestBaseDirAccountOnlyUserDiffers(t *testing.T) {
	base := trustedDir(t)
	cnf := filepath.Join(base, "my.cnf")
	h, lock := newBaseDirHost(t, mysql.ServiceInitScript, base, true)
	t.Cleanup(func() { os.Remove(cnf) })
	if err := os.Chmod(cnf, 0o666); err != nil {
		t.Fatal(err)
	}
	h.extra = "--user=root --init_file=" + lock
	st := mysql.StartLockStatus(context.Background(), h, false)
	want := "konfigurasi efektif MySQL tidak bisa dibaca: opsi user yang dibaca akun layanan MySQL berbeda (root, bukan nobody); kunci start tidak bisa dipastikan" + p170(cnf)
	if st.Locked || st.Reason != want {
		t.Errorf("%+v\nwant reason %q", st, want)
	}
	if _, er, ea := h.counts(); er != 0 || ea != 1 {
		t.Errorf("extra runs as root %d, as the account %d; want 0 and 1", er, ea)
	}
}

// TestBaseDirSymlinkInForeignDirAccountRunOnly (review I-1): mysqld opens
// <basedir>/my.cnf as written, so a link the account can swap gives the
// account's run only, even when it points at a root-owned file now.
func TestBaseDirSymlinkInForeignDirAccountRunOnly(t *testing.T) {
	base := trustedDir(t)
	nobody, err := user.Lookup("nobody")
	if err != nil {
		t.Skip("no nobody account")
	}
	uid, _ := strconv.Atoi(nobody.Uid)
	target := filepath.Join(base, "root-only.cnf")
	if err := os.WriteFile(target, []byte("[mysqld]\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// A directory nobody owns holding a link to the root-owned file.
	foreign := filepath.Join(base, "foreign")
	if err := os.Mkdir(foreign, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(foreign, uid, -1); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(foreign, "my.cnf")); err != nil {
		t.Fatal(err)
	}
	h, lock := newBaseDirHost(t, mysql.ServiceInitScript, foreign, false)
	if _, accountOnly, ok := mysql.BaseDirOptionFile(h.Layout()); !ok || !accountOnly {
		t.Errorf("link in a foreign directory: accountOnly %v ok %v, want both true", accountOnly, ok)
	}
	accountOnlyCheck(t, h, lock, filepath.Join(foreign, "my.cnf"))

	// A link nobody owns in a root directory.
	own := filepath.Join(base, "own")
	if err := os.Mkdir(own, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(own, "my.cnf")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Lchown(link, uid, -1); err != nil {
		t.Fatal(err)
	}
	if _, accountOnly, ok := mysql.BaseDirOptionFile(mysql.Layout{ServiceKind: mysql.ServiceInitScript, BaseDir: own}); !ok || !accountOnly {
		t.Errorf("link owned by nobody: accountOnly %v ok %v, want both true", accountOnly, ok)
	}

	// The control: root's link in root's directory to root's file.
	if err := os.Lchown(link, 0, -1); err != nil {
		t.Fatal(err)
	}
	if _, accountOnly, ok := mysql.BaseDirOptionFile(mysql.Layout{ServiceKind: mysql.ServiceInitScript, BaseDir: own}); !ok || accountOnly {
		t.Errorf("root's link: accountOnly %v ok %v, want ok, both runs", accountOnly, ok)
	}
}

// TestBaseDirUnreadableByAccountNotLocked (review I-2): with the root run
// left out, a <basedir>/my.cnf the account cannot read would be skipped by
// its run without a word, while root reads it at boot: not locked (P192).
func TestBaseDirUnreadableByAccountNotLocked(t *testing.T) {
	base := trustedDir(t)
	cnf := filepath.Join(base, "my.cnf")
	h, lock := newBaseDirHost(t, mysql.ServiceInitScript, base, true)
	t.Cleanup(func() { os.Remove(cnf) })
	if err := os.Chmod(cnf, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(base, 0o775); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(base, 0o755) })
	h.extra = "--user=nobody --init_file=" + lock
	st := mysql.StartLockStatus(context.Background(), h, false)
	want := "akun layanan MySQL nobody tidak bisa membaca my.cnf di direktori dasar MySQL; kunci start tidak terjamin" + p170(cnf)
	if st.Locked || st.Reason != want {
		t.Errorf("%+v\nwant reason %q", st, want)
	}
	if _, er, _ := h.counts(); er != 0 {
		t.Errorf("extra runs as root %d, want 0", er)
	}

	// Readable by the account: judged by its run as before.
	if err := os.Chmod(cnf, 0o644); err != nil {
		t.Fatal(err)
	}
	h.reset()
	if st := mysql.StartLockStatus(context.Background(), h, false); !st.Locked {
		t.Errorf("readable: %+v, want locked", st)
	}
	if _, er, ea := h.counts(); er != 0 || ea != 1 {
		t.Errorf("readable: extra runs as root %d, as the account %d; want 0 and 1", er, ea)
	}
}

// TestBaseDirBothRunsUserDiffers (review I-3): with both runs, the user
// can differ because of <basedir>/my.cnf, not ~/.my.cnf: P189.
func TestBaseDirBothRunsUserDiffers(t *testing.T) {
	base := trustedDir(t)
	cnf := filepath.Join(base, "my.cnf")
	h, lock := newBaseDirHost(t, mysql.ServiceInitScript, base, true)
	t.Cleanup(func() { os.Remove(cnf) })
	h.extra = "--user=nobody --init_file=" + lock
	h.extraAccount = "--user=root --init_file=" + lock
	st := mysql.StartLockStatus(context.Background(), h, false)
	want := "konfigurasi efektif MySQL tidak bisa dibaca: opsi user yang dibaca akun layanan MySQL berbeda (root, bukan nobody); kunci start tidak bisa dipastikan" + p170(cnf)
	if st.Locked || st.Reason != want {
		t.Errorf("%+v\nwant reason %q", st, want)
	}
	if _, er, ea := h.counts(); er != 1 || ea != 1 {
		t.Errorf("extra runs as root %d, as the account %d; want 1 and 1", er, ea)
	}
}

// testCnfMark is the first line of every <basedir>/my.cnf the real-mysqld
// test writes, so a leftover of its own (a timeout or a killed run skips
// t.Cleanup) is told from the host's file.
const testCnfMark = "# dbpanel test TestBaseDirMyCnfReadByMysqldSafeStart: safe to remove"

// claimTestCnf makes path free for the test: absent, or a leftover with
// testCnfMark, which it removes. Any other file is the host's: ok false.
func claimTestCnf(path string) (ok bool, err error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if _, lerr := os.Lstat(path); lerr == nil {
			return false, nil // a dangling link is not ours
		}
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if fi, lerr := os.Lstat(path); lerr != nil || !fi.Mode().IsRegular() {
		return false, nil
	}
	first, _, _ := strings.Cut(string(b), "\n")
	if first != testCnfMark {
		return false, nil
	}
	return true, os.Remove(path)
}

// writeTestCnf writes body to path behind testCnfMark.
func writeTestCnf(path, body string) error {
	return os.WriteFile(path, []byte(testCnfMark+"\n"+body), 0o644)
}

// TestBaseDirTestCnfClaim (review M-3): the real-mysqld test removes its
// own leftover <basedir>/my.cnf and never touches another.
func TestBaseDirTestCnfClaim(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "my.cnf")
	if ok, err := claimTestCnf(p); !ok || err != nil {
		t.Errorf("absent: ok %v err %v", ok, err)
	}
	if err := writeTestCnf(p, "[mysqld]\n"); err != nil {
		t.Fatal(err)
	}
	if ok, err := claimTestCnf(p); !ok || err != nil {
		t.Errorf("own leftover: ok %v err %v", ok, err)
	}
	if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("own leftover not removed: %v", err)
	}
	host := "[mysqld]\n" + testCnfMark + "\n"
	if err := os.WriteFile(p, []byte(host), 0o644); err != nil {
		t.Fatal(err)
	}
	if ok, err := claimTestCnf(p); ok || err != nil {
		t.Errorf("host's file: ok %v err %v", ok, err)
	}
	if b, _ := os.ReadFile(p); string(b) != host {
		t.Errorf("host's file changed: %q", b)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "none"), p); err != nil {
		t.Fatal(err)
	}
	if ok, err := claimTestCnf(p); ok || err != nil {
		t.Errorf("dangling link: ok %v err %v", ok, err)
	}
}

// TestBaseDirTwoHopLinkAccountRunOnly (re-review N-1): root's link to an
// entry in a directory another user owns, that entry a link to a
// root-only file. The other user can swap the middle link, so root must
// not open the path: account run only.
func TestBaseDirTwoHopLinkAccountRunOnly(t *testing.T) {
	base := trustedDir(t)
	nobody, err := user.Lookup("nobody")
	if err != nil {
		t.Skip("no nobody account")
	}
	uid, _ := strconv.Atoi(nobody.Uid)
	target := filepath.Join(base, "root-only.cnf")
	if err := os.WriteFile(target, []byte("[mysqld]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	deploy := filepath.Join(base, "srv")
	if err := os.Mkdir(deploy, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(deploy, uid, -1); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(deploy, "my.cnf")); err != nil {
		t.Fatal(err)
	}
	b := filepath.Join(base, "b")
	if err := os.Mkdir(b, 0o755); err != nil {
		t.Fatal(err)
	}
	// Relative, so the hop is resolved against the link's own directory.
	if err := os.Symlink("../srv/my.cnf", filepath.Join(b, "my.cnf")); err != nil {
		t.Fatal(err)
	}
	h, lock := newBaseDirHost(t, mysql.ServiceInitScript, b, false)
	if _, accountOnly, ok := mysql.BaseDirOptionFile(h.Layout()); !ok || !accountOnly {
		t.Errorf("two hops through a foreign directory: accountOnly %v ok %v, want both true", accountOnly, ok)
	}
	accountOnlyCheck(t, h, lock, filepath.Join(b, "my.cnf"))

	// The control: the middle directory root's again.
	if err := os.Chown(deploy, 0, -1); err != nil {
		t.Fatal(err)
	}
	if !mysql.RootOnlyPath(filepath.Join(b, "my.cnf")) {
		t.Error("two hops, all root's: not root-only")
	}
	// A directory reached through a link (not the leaf) counts too.
	if err := os.Chown(deploy, uid, -1); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deploy, "real.cnf"), []byte("[mysqld]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(deploy, filepath.Join(base, "via")); err != nil {
		t.Fatal(err)
	}
	if mysql.RootOnlyPath(filepath.Join(base, "via", "real.cnf")) {
		t.Error("through a link to a foreign directory: root-only")
	}
}

// TestBaseDirRootOnlyPathLoop: a link loop, or a chain past the hop
// bound, is not root-only.
func TestBaseDirRootOnlyPathLoop(t *testing.T) {
	base := trustedDir(t)
	a, b := filepath.Join(base, "a"), filepath.Join(base, "b")
	if err := os.Symlink(b, a); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(a, b); err != nil {
		t.Fatal(err)
	}
	if mysql.RootOnlyPath(a) {
		t.Error("loop: root-only")
	}
	if mysql.RootOnlyPath(filepath.Join(base, "self", "my.cnf")) {
		t.Error("missing path: root-only")
	}
	// 41 links in a row to a root file: past the bound.
	prev := filepath.Join(base, "end.cnf")
	if err := os.WriteFile(prev, []byte("[mysqld]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 41; i++ {
		l := filepath.Join(base, fmt.Sprintf("l%02d", i))
		if err := os.Symlink(prev, l); err != nil {
			t.Fatal(err)
		}
		prev = l
		if i == 2 && !mysql.RootOnlyPath(l) {
			t.Error("three hops, all root's: not root-only")
		}
	}
	if mysql.RootOnlyPath(prev) {
		t.Error("41 hops: root-only")
	}
}

// TestBaseDirRootServiceAccountNoRun (re-review, outside the diff): with
// the root run left out and a service account that is root, the account
// run would be root's own run of the file: no run at all, not locked (P193).
func TestBaseDirRootServiceAccountNoRun(t *testing.T) {
	base := trustedDir(t)
	cnf := filepath.Join(base, "my.cnf")
	t.Cleanup(mysql.SetListHome(func(string) ([]string, error) { return []string{"x"}, nil }))
	h, lock := newBaseDirHost(t, mysql.ServiceInitScript, base, true)
	t.Cleanup(func() { os.Remove(cnf) })
	if err := os.Chmod(cnf, 0o666); err != nil {
		t.Fatal(err)
	}
	h.today = "--user=root --init_file=" + lock
	h.extra = h.today
	if st := mysql.CheckStartLock(context.Background(), h); !st.Locked {
		t.Fatalf("today: %+v, want locked", st)
	}
	h.reset()
	st := mysql.StartLockStatus(context.Background(), h, false)
	want := "akun layanan MySQL root adalah root; my.cnf di direktori dasar MySQL tidak diperiksa; kunci start tidak terjamin" + p170(cnf)
	if st.Locked || st.Reason != want {
		t.Errorf("%+v\nwant reason %q", st, want)
	}
	if _, er, ea := h.counts(); er != 0 || ea != 0 {
		t.Errorf("extra runs as root %d, as the account %d; want none", er, ea)
	}
}
