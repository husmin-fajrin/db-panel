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
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	drv "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/probe"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// openDir is a new directory every account can traverse (t.TempDir is
// 0700), removed when the test ends.
func openDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/var/tmp", "dbpanel-startlock-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestStartLockPathRule(t *testing.T) {
	got, err := mysql.StartLockPath(mysql.Layout{IncludeDir: "/x/conf.d", ConfigFile: "/x/my.cnf", DataDir: "/var/lib/mysql"})
	if err != nil || got != "/x/conf.d/dbpanel-start-lock.sql" {
		t.Errorf("with IncludeDir = %q, %v", got, err)
	}

	// Without one: beside the main option file, symlinks followed.
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(dir, "b", "real.cnf")
	if err := os.WriteFile(real, []byte("[mysqld]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "a", "my.cnf")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	got, err = mysql.StartLockPath(mysql.Layout{ConfigFile: link, DataDir: filepath.Join(dir, "data")})
	if want := filepath.Join(dir, "b", mysql.StartLockFile); err != nil || got != want {
		t.Errorf("through a symlink = %q, %v; want %s", got, err, want)
	}

	// Never inside the data directory.
	for _, l := range []mysql.Layout{
		{IncludeDir: "/var/lib/mysql/conf.d", ConfigFile: "/etc/my.cnf", DataDir: "/var/lib/mysql"},
		{ConfigFile: filepath.Join(dir, "b", "real.cnf"), DataDir: filepath.Join(dir, "b")},
		{ConfigFile: filepath.Join(dir, "b", "real.cnf"), DataDir: dir},
		{ConfigFile: link, DataDir: filepath.Join(dir, "b") + "/"},
	} {
		if got, err := mysql.StartLockPath(l); err == nil {
			t.Errorf("%+v: %q, want an error (inside the data directory)", l, got)
		}
	}
	if got, err := mysql.StartLockPath(mysql.Layout{}); err == nil {
		t.Errorf("no config file: %q, want an error", got)
	}
	// SA-12: never a directory whose name the option-file syntax would
	// cut (comment, quotes, backslash, control characters).
	for _, d := range []string{"/etc/my#sql", "/etc/my'sql", `/etc/my"sql`, `/etc/my\sql`, "/etc/my\nsql"} {
		if got, err := mysql.StartLockPath(mysql.Layout{IncludeDir: d}); err == nil {
			t.Errorf("IncludeDir %q: %q, want an error", d, got)
		}
	}
	if strings.HasSuffix(mysql.StartLockFile, ".cnf") {
		t.Errorf("lock file %s would be read as an option file", mysql.StartLockFile)
	}
	if mysql.StartLockContent != "SET GLOBAL super_read_only=ON;\nSET PERSIST read_only=ON;\nSET PERSIST super_read_only=ON;\n" {
		t.Errorf("lock content = %q", mysql.StartLockContent)
	}
}

func TestStartLockLineInsertedWithoutTouchingOtherLines(t *testing.T) {
	const p = "/etc/mysql/conf.d/dbpanel-start-lock.sql"
	block := "[mysqld]\n# komentar operator\n  log_bin = binlog\t\n\nserver_id=7\r\nread_only=ON\ninit_file=/op/own.sql\n;lain\n"
	with := mysql.WithStartLockLine(block, p)
	if with != block+"init_file="+p+"\n" {
		t.Errorf("with line =\n%q", with)
	}
	if back := mysql.WithoutStartLockLine(with, p); back != block {
		t.Errorf("without(with(c)) =\n%q\nwant\n%q", back, block)
	}
	// Idempotent; an existing line is kept in place.
	if again := mysql.WithStartLockLine(with, p); again != with {
		t.Errorf("with twice =\n%q", again)
	}
	mid := "[mysqld]\ninit-file = " + p + "\nread_only=ON\n"
	if got := mysql.WithStartLockLine(mid, p); got != "[mysqld]\ninit_file="+p+"\nread_only=ON\n" {
		t.Errorf("existing line replaced = %q", got)
	}
	if got := mysql.WithoutStartLockLine(mid, p); got != "[mysqld]\nread_only=ON\n" {
		t.Errorf("existing line removed = %q", got)
	}
	// The operator's own init_file is never touched.
	if got := mysql.WithoutStartLockLine(block, p); got != block {
		t.Errorf("without on a block with only the operator's init_file =\n%q", got)
	}
	// Empty content; content without a final newline.
	if got := mysql.WithStartLockLine("", p); got != "[mysqld]\ninit_file="+p+"\n" {
		t.Errorf("empty = %q", got)
	}
	noNL := "[mysqld]\nread_only=ON"
	if got := mysql.WithStartLockLine(noNL, p); mysql.WithoutStartLockLine(got, p) != noNL ||
		!strings.HasSuffix(got, "\ninit_file="+p) {
		t.Errorf("no final newline: with = %q", got)
	}
	// The last group is not mysqld's: the line gets one of its own.
	client := "[mysqld]\nread_only=ON\n[client]\nport=3306\n"
	if got := mysql.WithStartLockLine(client, p); got != client+"[mysqld]\ninit_file="+p+"\n" {
		t.Errorf("after [client] = %q", got)
	}
}

func TestPrintDefaultsArgsExact(t *testing.T) {
	one := mysql.Layout{ConfigFile: "/etc/my.cnf", ConfigFiles: []string{"/etc/my.cnf"}}
	if got := mysql.PrintDefaultsArgs(one); !reflect.DeepEqual(got, []string{"--defaults-file=/etc/my.cnf", "--print-defaults"}) {
		t.Errorf("one config file: %q", got)
	}
	three := mysql.Layout{ConfigFile: "/etc/my.cnf", ConfigFiles: []string{"/etc/my.cnf", "/etc/mysql/my.cnf", "/root/.my.cnf"}}
	if got := mysql.PrintDefaultsArgs(three); !reflect.DeepEqual(got, []string{"--print-defaults"}) {
		t.Errorf("three config files: %q", got)
	}
}

// printDefaultsHost answers mysqld --print-defaults with out (or
// outByHome's entry for the HOME it runs with) and records every command
// it is asked to run, the environment it is given and the ids it runs as.
type printDefaultsHost struct {
	mysql.Host
	mu        sync.Mutex
	out       string
	outByHome map[string]string
	runs      [][]string
	envs      [][]string
	failHome  string                // a HOME whose run fails
	creds     []*syscall.Credential // the ids of each run; nil: as the agent
}

func (h *printDefaultsHost) Exec(ctx context.Context, stdin io.Reader, stdout io.Writer, name string, args ...string) error {
	return h.ExecEnv(ctx, nil, stdin, stdout, name, args...)
}

func (h *printDefaultsHost) ExecEnv(ctx context.Context, env []string, stdin io.Reader, stdout io.Writer, name string, args ...string) error {
	return h.ExecEnvAs(ctx, nil, env, stdin, stdout, name, args...)
}

func (h *printDefaultsHost) ExecEnvAs(_ context.Context, cred *syscall.Credential, env []string, _ io.Reader, stdout io.Writer, name string, args ...string) error {
	h.mu.Lock()
	h.creds = append(h.creds, cred)
	h.runs = append(h.runs, append([]string{name}, args...))
	h.envs = append(h.envs, append([]string(nil), env...))
	out := h.out
	fail := false
	for _, e := range env {
		if home, ok := strings.CutPrefix(e, "HOME="); ok {
			if o, ok := h.outByHome[home]; ok {
				out = o
			}
			fail = h.failHome != "" && home == h.failHome
		}
	}
	h.mu.Unlock()
	if fail {
		return errors.New("mysqld gagal (test)")
	}
	_, err := io.WriteString(stdout, "/usr/sbin/mysqld would have been started with the following arguments:\n"+out+" \n")
	return err
}

// fakeLockHost is a layout with a my.cnf holding the agent's init_file
// line and the lock file beside it, in directories everyone can traverse.
func fakeLockHost(t *testing.T) (*printDefaultsHost, string) {
	t.Helper()
	dir := openDir(t)
	cnf := filepath.Join(dir, "my.cnf")
	l := mysql.Layout{MysqldPath: "/nonexistent/mysqld", ConfigFile: cnf, ConfigFiles: []string{cnf}, DataDir: filepath.Join(dir, "data")}
	lock, err := mysql.StartLockPath(l)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cnf, []byte("[mysqld]\nuser=nobody\n# BEGIN dbpanel\n[mysqld]\ninit_file="+lock+"\n# END dbpanel\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lock, []byte(mysql.StartLockContent), 0o644); err != nil {
		t.Fatal(err)
	}
	return &printDefaultsHost{Host: mysql.NewHost(l, nil, nil, probe.RealSystem(), nil)}, lock
}

func TestEffectiveInitFileOrder(t *testing.T) {
	t.Cleanup(mysql.SetMACConfinement(func(mysql.Layout) string { return "" }))
	h, lock := fakeLockHost(t)
	ctx := context.Background()

	h.out = "--init_file=/op/a.sql --user=nobody --init_file=" + lock
	st := mysql.StartLockStatus(ctx, h, false)
	if !st.Present || !st.Locked || st.Reason != "" || st.File != lock || !reflect.DeepEqual(st.OperatorInitFiles, []string{"/op/a.sql"}) {
		t.Errorf("agent's line last: %+v", st)
	}
	for _, run := range h.runs {
		if want := append([]string{"/nonexistent/mysqld"}, mysql.PrintDefaultsArgs(h.Layout())...); !reflect.DeepEqual(run, want) {
			t.Errorf("ran %q, want %q", run, want)
		}
	}

	h.out = "--init-file=" + lock + " --user=nobody --init_file=/op/a.sql"
	st = mysql.StartLockStatus(ctx, h, false)
	if st.Locked || !strings.Contains(st.Reason, "init_file lain dibaca sesudah baris agent: /op/a.sql") {
		t.Errorf("operator's line last: %+v", st)
	}

	// The line alone, the file alone.
	h.out = "--user=nobody"
	if st := mysql.StartLockStatus(ctx, h, false); st.Locked || st.Reason == "" {
		t.Errorf("init_file not read by mysqld: %+v", st)
	}
	h.out = "--init_file=" + lock
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if st := mysql.StartLockStatus(ctx, h, false); st.Locked || st.Reason != "berkas kunci "+lock+" tidak ada" {
		t.Errorf("no lock file: %+v", st)
	}
	if err := os.WriteFile(h.Layout().ConfigFile, []byte("[mysqld]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if st := mysql.StartLockStatus(ctx, h, false); st.Present || st.Locked || st.Reason != "baris init_file belum ada di konfigurasi MySQL" {
		t.Errorf("no line: %+v", st)
	}
}

func TestOptionNamePrefixes(t *testing.T) {
	for _, c := range []struct{ arg, name, prefix string }{
		{"--init-file", "init_file", ""},
		{"--init_file", "init_file", ""},
		{"--loose-init-file", "init_file", "loose"},
		{"--loose_init_file", "init_file", "loose"},
		{"--skip-init-file", "init_file", "skip"},
		{"--disable-init-file", "init_file", "disable"},
		{"--enable-init-file", "init_file", "enable"},
		{"--maximum-init-file", "init_file", "maximum"},
		{"--loose-skip-init-file", "init_file", "loose_skip"},
		{"--loose_user", "user", "loose"},
		{"--init-file-x", "init_file_x", ""},
	} {
		if name, prefix := mysql.OptionName(c.arg); name != c.name || prefix != c.prefix {
			t.Errorf("OptionName(%q) = (%q, %q), want (%q, %q)", c.arg, name, prefix, c.name, c.prefix)
		}
	}
}

func TestStartLockPrefixedInitFileNotLocked(t *testing.T) {
	t.Cleanup(mysql.SetMACConfinement(func(mysql.Layout) string { return "" }))
	h, lock := fakeLockHost(t)
	ctx := context.Background()
	for _, c := range []struct {
		out       string
		locked    bool
		reason    string
		operators []string
	}{
		{out: "--init_file=" + lock, locked: true},
		{out: "--init_file=" + lock + " --skip-init-file", reason: "opsi --skip-init-file dibaca sesudah baris agent; kunci start tidak terjamin"},
		{out: "--init_file=" + lock + " --loose-init-file=/op/x.sql", reason: "opsi --loose-init-file=/op/x.sql dibaca sesudah baris agent"},
		// The lock is named, only not by the agent's own line.
		{out: "--loose-init-file=" + lock, reason: "baris init_file agent tidak dibaca mysqld; --print-defaults hanya memuat --loose-init-file=" + lock + ", yang ditulis di luar agent"},
		{out: "--skip-init-file=" + lock + " --init_file=/op/b.sql", reason: "--print-defaults hanya memuat --skip-init-file=" + lock + ", yang ditulis di luar agent"},
		{out: "--init_file=" + lock + " --maximum-init-file=/op/y.sql", reason: "opsi --maximum-init-file=/op/y.sql membuat MySQL menolak menyala; kunci start tidak terjamin"},
		{out: "--maximum-init-file=/op/y.sql --init_file=" + lock, reason: "opsi --maximum-init-file=/op/y.sql membuat MySQL menolak menyala; kunci start tidak terjamin"},
		{out: "--loose-maximum-init-file=/op/y.sql --init_file=" + lock, reason: "opsi --loose-maximum-init-file=/op/y.sql membuat MySQL menolak menyala"},
		{out: "--loose-init-file=/op/a.sql --init_file=" + lock, locked: true, operators: []string{"/op/a.sql"}},
	} {
		h.out = "--user=nobody " + c.out
		st := mysql.StartLockStatus(ctx, h, false)
		if st.Locked != c.locked || !strings.Contains(st.Reason, c.reason) || (!c.locked && st.Reason == "") ||
			!reflect.DeepEqual(st.OperatorInitFiles, c.operators) {
			t.Errorf("%s: %+v", c.out, st)
		}
	}
}

// serviceAccounts makes lookupUser answer for the names in homes (each
// with nobody's ids, so the lock file's mode bits decide readableBy) and
// fail for every other name.
func serviceAccounts(t *testing.T, homes map[string]string) {
	t.Helper()
	t.Cleanup(mysql.SetLookupUser(func(name string) (*user.User, error) {
		home, ok := homes[name]
		if !ok {
			return nil, user.UnknownUserError(name)
		}
		return &user.User{Username: name, Uid: "65534", Gid: "65534", HomeDir: home}, nil
	}))
}

// homeEnv is the HOME in env, or "" without one.
func homeEnv(env []string) string {
	for _, e := range env {
		if home, ok := strings.CutPrefix(e, "HOME="); ok {
			return home
		}
	}
	return ""
}

func TestPrintDefaultsRunsWithServiceHome(t *testing.T) {
	t.Cleanup(mysql.SetMACConfinement(func(mysql.Layout) string { return "" }))
	fake, lock := fakeLockHost(t)
	// The layout of a real host: no --defaults-file, so ~/.my.cnf counts.
	l := fake.Layout()
	l.ConfigFiles = []string{"/etc/my.cnf", "/etc/mysql/my.cnf", "~/.my.cnf"}
	newHost := func(out string) *printDefaultsHost {
		return &printDefaultsHost{Host: mysql.NewHost(l, nil, nil, probe.RealSystem(), nil), out: out}
	}
	ctx := context.Background()
	serviceAccounts(t, map[string]string{"mysql": "/var/lib/mysql", "app": "/home/app", "root": "/root", "nohome": ""})
	// listing is what listHome answers per home; listed records the calls.
	type answer struct {
		names []string
		err   error
	}
	listing := map[string]answer{}
	var listed []string
	t.Cleanup(mysql.SetListHome(func(path string) ([]string, error) {
		listed = append(listed, path)
		a, ok := listing[path]
		if !ok {
			return nil, &os.PathError{Op: "open", Path: path, Err: syscall.ENOENT}
		}
		return a.names, a.err
	}))

	h := newHost("--user=mysql --init_file=" + lock)
	if st := mysql.StartLockStatus(ctx, h, false); !st.Locked {
		t.Errorf("--user=mysql: %+v", st)
	}
	if len(h.envs) != 2 || homeEnv(h.envs[0]) != "/nonexistent" || homeEnv(h.envs[1]) != "/var/lib/mysql" {
		t.Errorf("--user=mysql: envs %q, want HOME=/nonexistent then HOME=/var/lib/mysql", h.envs)
	}
	if len(listed) != 0 {
		t.Errorf("--user=mysql: listed %q; a home outside the protected prefixes is never listed", listed)
	}
	for _, run := range h.runs {
		if want := append([]string{"/nonexistent/mysqld"}, mysql.PrintDefaultsArgs(l)...); !reflect.DeepEqual(run, want) {
			t.Errorf("ran %q, want %q", run, want)
		}
	}

	// Hidden: the listing fails, or finds an empty directory (ProtectHome's
	// mount point, which still stats).
	for _, c := range []struct {
		account, home string
		answer        answer
	}{
		{"app", "/home/app", answer{err: &os.PathError{Op: "open", Path: "/home/app", Err: syscall.ENOENT}}},
		{"app", "/home/app", answer{}},
		{"root", "/root", answer{}},
	} {
		listing[c.home] = c.answer
		h = newHost("--user=" + c.account + " --init_file=" + lock)
		st := mysql.StartLockStatus(ctx, h, false)
		if st.Locked || !strings.Contains(st.Reason, "("+c.home+")") || !strings.Contains(st.Reason, "ProtectHome") {
			t.Errorf("%s, listing %+v: %+v", c.home, c.answer, st)
		}
		if len(h.envs) != 1 {
			t.Errorf("%s, listing %+v: ran %d times, want once", c.home, c.answer, len(h.envs))
		}
	}

	// Visible: the listing has an entry.
	for _, c := range []struct{ account, home string }{{"app", "/home/app"}, {"root", "/root"}} {
		listing[c.home] = answer{names: []string{".profile"}}
		h = newHost("--user=" + c.account + " --init_file=" + lock)
		if st := mysql.StartLockStatus(ctx, h, false); !st.Locked {
			t.Errorf("%s visible: %+v", c.home, st)
		}
		if n := len(h.envs); n != 2 || homeEnv(h.envs[n-1]) != c.home {
			t.Errorf("%s visible: envs %q", c.home, h.envs)
		}
	}

	h = newHost("--user=nohome --init_file=" + lock)
	if st := mysql.StartLockStatus(ctx, h, false); st.Locked || !strings.Contains(st.Reason, "konfigurasi efektif MySQL tidak bisa dibaca: akun layanan MySQL nohome tidak punya direktori home; ~/.my.cnf tidak bisa diperiksa") {
		t.Errorf("account without a home: %+v", st)
	}

	// The second run fails.
	h = newHost("--user=mysql --init_file=" + lock)
	h.failHome = "/var/lib/mysql"
	if st := mysql.StartLockStatus(ctx, h, false); st.Locked || !strings.Contains(st.Reason, "mysqld gagal (test)") {
		t.Errorf("second run fails: %+v", st)
	}

	h = newHost("--user=ghost --init_file=" + lock)
	if st := mysql.StartLockStatus(ctx, h, false); st.Locked || !strings.Contains(st.Reason, "akun layanan MySQL ghost tidak ditemukan") {
		t.Errorf("no such account: %+v", st)
	}

	// ~/.my.cnf names another account than the first run found.
	h = newHost("--user=mysql --init_file=" + lock)
	h.outByHome = map[string]string{"/var/lib/mysql": "--user=app --init_file=" + lock}
	if st := mysql.StartLockStatus(ctx, h, false); st.Locked || !strings.Contains(st.Reason, "opsi user di ~/.my.cnf akun layanan MySQL berbeda (app, bukan mysql); kunci start tidak bisa dipastikan") {
		t.Errorf("user changed by ~/.my.cnf: %+v", st)
	}
	// What the second run reads is what counts.
	h = newHost("--user=mysql --init_file=" + lock)
	h.outByHome = map[string]string{"/var/lib/mysql": "--user=mysql --init_file=" + lock + " --init-file=/op/y.sql"}
	if st := mysql.StartLockStatus(ctx, h, false); st.Locked || !strings.Contains(st.Reason, "init_file lain dibaca sesudah baris agent: /op/y.sql") {
		t.Errorf("~/.my.cnf init-file: %+v", st)
	}
}

// TestDefaultsFileIgnoresServiceHome: with --defaults-file mysqld reads
// that file only (plan 5b-1 evidence), so the service account's home is
// neither looked up nor used: one run with HOME=/nonexistent.
func TestDefaultsFileIgnoresServiceHome(t *testing.T) {
	t.Cleanup(mysql.SetMACConfinement(func(mysql.Layout) string { return "" }))
	h, lock := fakeLockHost(t)
	if args := mysql.PrintDefaultsArgs(h.Layout()); !strings.HasPrefix(args[0], "--defaults-file=") {
		t.Fatalf("fake layout runs %q, want --defaults-file", args)
	}
	serviceAccounts(t, map[string]string{"app": "/home/app"})
	t.Cleanup(mysql.SetListHome(func(path string) ([]string, error) {
		t.Errorf("listed %s with --defaults-file", path)
		return nil, &os.PathError{Op: "open", Path: path, Err: syscall.ENOENT}
	}))
	h.out = "--user=app --init_file=" + lock
	if st := mysql.StartLockStatus(context.Background(), h, false); !st.Locked {
		t.Errorf("--defaults-file, hidden home: %+v", st)
	}
	if len(h.envs) != 1 || !reflect.DeepEqual(h.envs[0], []string{"HOME=/nonexistent"}) {
		t.Errorf("envs %q, want one run with HOME=/nonexistent", h.envs)
	}
}

// TestServiceAccountMyCnfBreaksStartLock: a real mysqld reads the service
// account's ~/.my.cnf when no --defaults-file is given, and an init-file
// there after the agent's line breaks the start lock.
func TestServiceAccountMyCnfBreaksStartLock(t *testing.T) {
	for _, f := range []string{"/etc/my.cnf", "/etc/mysql/my.cnf"} {
		if _, err := os.Stat(f); err == nil {
			t.Skipf("%s exists: --print-defaults without --defaults-file would read this machine's MySQL config", f)
		}
	}
	t.Cleanup(mysql.SetMACConfinement(func(mysql.Layout) string { return "" }))
	inst := testmysql.Start(t, testmysql.Options{})
	ctx := context.Background()
	if err := mysql.WriteStartLock(ctx, inst.Host()); err != nil {
		t.Fatal(err)
	}
	// The system option files: $MYSQL_HOME/my.cnf (a global file mysqld
	// searches like /etc/my.cnf, which a test may not write) brings the
	// instance's config, with the agent's line and its user=, which the
	// first run (as root) settles on. The agent's own MYSQL_HOME never
	// reaches mysqld (CleanEnv), so mysqlHomeHost hands it to both runs.
	sys := openDir(t)
	if err := os.WriteFile(filepath.Join(sys, "my.cnf"), []byte("!include "+inst.ConfigFile+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	account := "nobody" // the instance's mysqld user
	if os.Geteuid() != 0 {
		u, err := user.Current()
		if err != nil {
			t.Fatal(err)
		}
		account = u.Username
	}
	real, err := user.Lookup(account)
	if err != nil {
		t.Fatal(err)
	}
	home := openDir(t)
	t.Cleanup(mysql.SetLookupUser(func(name string) (*user.User, error) {
		if name != account {
			return user.Lookup(name)
		}
		u := *real
		u.HomeDir = home
		return &u, nil
	}))
	myCnf := filepath.Join(home, ".my.cnf")
	op := filepath.Join(home, "op.sql")

	l := inst.Layout()
	l.ConfigFiles = []string{"/etc/my.cnf", "/etc/mysql/my.cnf", "~/.my.cnf"}
	h := mysqlHomeHost{mysql.NewHost(l, inst.Service(), nil, probe.RealSystem(), nil), sys}
	if err := os.WriteFile(myCnf, []byte("[mysqld]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if st := mysql.StartLockStatus(ctx, h, false); !st.Locked {
		t.Errorf(".my.cnf without init-file: %+v", st)
	}
	if err := os.WriteFile(myCnf, []byte("[mysqld]\ninit-file="+op+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if st := mysql.StartLockStatus(ctx, h, false); st.Locked || st.Reason != "init_file lain dibaca sesudah baris agent: "+op {
		t.Errorf(".my.cnf with init-file: %+v", st)
	}
	if os.Geteuid() == 0 {
		// The home's run is the account's own: a file only root can read,
		// named by the account's .my.cnf, is never opened (mysqld skips
		// the include), so its init-file does not count.
		secret := filepath.Join(sys, "root-only.cnf")
		if err := os.WriteFile(secret, []byte("[mysqld]\ninit-file="+op+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(myCnf, []byte("!include "+secret+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if st := mysql.StartLockStatus(ctx, h, false); !st.Locked {
			t.Errorf(".my.cnf including a root-only file: %+v; the run as %s cannot read it", st, account)
		}
	}

	// With --defaults-file (the instance's own layout) mysqld does not read
	// ~/.my.cnf at all: the same .my.cnf changes nothing.
	if err := os.WriteFile(myCnf, []byte("[mysqld]\ninit-file="+op+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := inst.Host().ExecEnv(ctx, []string{"HOME=" + home}, nil, &out, inst.Layout().MysqldPath, mysql.PrintDefaultsArgs(inst.Layout())...); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), op) {
		t.Errorf("mysqld --defaults-file read ~/.my.cnf: %s", out.String())
	}
	if st := mysql.StartLockStatus(ctx, inst.Host(), false); !st.Locked {
		t.Errorf("--defaults-file with a .my.cnf in the service home: %+v", st)
	}
}

func TestMACAllowedPath(t *testing.T) {
	if !mysql.MACAllows("apparmor", "/etc/mysql/mysql.conf.d/x.sql") {
		t.Error("apparmor refuses /etc/mysql/mysql.conf.d/x.sql")
	}
	if mysql.MACAllows("apparmor", "/etc/x.sql") {
		t.Error("apparmor allows /etc/x.sql")
	}

	h, lock := fakeLockHost(t)
	h.out = "--user=nobody --init_file=" + lock
	ctx := context.Background()
	// AppArmor: the lock under /var/tmp is not in the mysqld profile.
	restore := mysql.SetMACConfinement(func(mysql.Layout) string { return "apparmor" })
	st := mysql.StartLockStatus(ctx, h, false)
	restore()
	if st.Locked || !st.MACConfined || !strings.Contains(st.Reason, "mungkin ditolak profil AppArmor/SELinux mysqld") {
		t.Errorf("apparmor, lock outside /etc/mysql: %+v", st)
	}

	t.Cleanup(mysql.SetMACConfinement(func(mysql.Layout) string { return "selinux" }))
	label := "system_u:object_r:mysqld_etc_t:s0"
	t.Cleanup(mysql.SetReadXattr(func(path, name string) (string, error) {
		if path != lock || name != "security.selinux" {
			return "", fmt.Errorf("unexpected xattr %s %s", path, name)
		}
		return label + "\x00", nil
	}))
	if st := mysql.StartLockStatus(ctx, h, false); !st.Locked || !st.MACConfined {
		t.Errorf("selinux, mysqld_etc_t: %+v", st)
	}
	label = "system_u:object_r:etc_t:s0"
	if st := mysql.StartLockStatus(ctx, h, false); st.Locked || !st.MACConfined || !strings.Contains(st.Reason, "AppArmor/SELinux") {
		t.Errorf("selinux, etc_t: %+v", st)
	}
}

// orderHost fails the test when the managed config is written naming the
// lock file while that file does not exist.
type orderHost struct {
	mysql.Host
	t    *testing.T
	lock string
}

func (h orderHost) WriteConfig(content string) (string, error) {
	if strings.Contains(content, h.lock) {
		if _, err := os.Stat(h.lock); err != nil {
			h.t.Errorf("config written naming %s before the file: %v", h.lock, err)
		}
	}
	return h.Host.WriteConfig(content)
}

// lineAndFile reports whether the agent's line is in the managed config
// and the lock file exists, failing on a line without its file.
func lineAndFile(t *testing.T, h mysql.Host, lock string) (line, file bool) {
	t.Helper()
	line, err := mysql.StartLockLinePresent(h.Layout())
	if err != nil {
		t.Fatal(err)
	}
	_, err = os.Stat(lock)
	file = err == nil
	if line && !file {
		t.Errorf("init_file line names %s, which does not exist", lock)
	}
	return line, file
}

func TestStartLockFileBeforeLine(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	lock, err := mysql.StartLockPath(inst.Layout())
	if err != nil {
		t.Fatal(err)
	}
	h := orderHost{Host: inst.Host(), t: t, lock: lock}
	ctx := context.Background()
	good, err := os.ReadFile(inst.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	// An option mysqld does not know, before where the block goes.
	if err := os.WriteFile(inst.ConfigFile, append(append([]byte{}, good...), "dbpanel_no_such_option=1\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := mysql.WriteStartLock(ctx, h); err == nil {
		t.Fatal("writeStartLock with a config mysqld refuses succeeded")
	}
	if line, file := lineAndFile(t, h, lock); line || !file {
		t.Errorf("after a refused config: line=%v file=%v; want the file only", line, file)
	}

	if err := os.WriteFile(inst.ConfigFile, good, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := mysql.WriteStartLock(ctx, h); err != nil {
		t.Fatalf("writeStartLock: %v", err)
	}
	if line, file := lineAndFile(t, h, lock); !line || !file {
		t.Errorf("after writeStartLock: line=%v file=%v", line, file)
	}
	b, err := os.ReadFile(lock)
	if err != nil || string(b) != mysql.StartLockContent {
		t.Errorf("lock file = %q, %v", b, err)
	}
	if fi, err := os.Stat(lock); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("lock file mode = %v, %v", fi.Mode(), err)
	} else if uid, gid := fileOwner(fi); os.Geteuid() == 0 && (uid != 0 || gid != 0) {
		t.Errorf("lock file owner = %d:%d, want root", uid, gid)
	}
	// Idempotent: the config does not change again.
	before, _ := os.ReadFile(inst.ConfigFile)
	if err := mysql.WriteStartLock(ctx, h); err != nil {
		t.Fatalf("writeStartLock again: %v", err)
	}
	if after, _ := os.ReadFile(inst.ConfigFile); !bytes.Equal(before, after) {
		t.Errorf("second writeStartLock changed my.cnf:\n%s", after)
	}
	if st := mysql.StartLockStatus(ctx, h, false); !st.Present || !st.Locked {
		t.Errorf("status after writeStartLock: %+v", st)
	}
}

func TestStartLockedFalseWhenUnreadableByMysqlUser(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root: mysqld runs as nobody only then")
	}
	inst := testmysql.Start(t, testmysql.Options{})
	h := inst.Host()
	ctx := context.Background()
	if err := mysql.WriteStartLock(ctx, h); err != nil {
		t.Fatal(err)
	}
	lock, _ := mysql.StartLockPath(h.Layout())
	if err := os.Chmod(lock, 0o600); err != nil {
		t.Fatal(err)
	}
	if st := mysql.StartLockStatus(ctx, h, false); st.Locked || !strings.Contains(st.Reason, "tidak bisa dibaca pengguna nobody") {
		t.Errorf("lock file 0600: %+v", st)
	}
}

// TestQuarantinedWhileDownStartsReadOnlyUnderWrites: a once-promoted
// master (read-only OFF persisted) quarantined while its MySQL is down
// starts read-only: an application writing over TCP from before the
// start until well after it is ready never gets a row in, with no guard
// tick at all.
func TestQuarantinedWhileDownStartsReadOnlyUnderWrites(t *testing.T) {
	r := newQuarantineRig(t)
	execAll(t, r.db,
		"CREATE DATABASE w", "CREATE TABLE w.t (id INT AUTO_INCREMENT PRIMARY KEY, at DATETIME(3))",
		"CREATE USER 'app'@'127.0.0.1' IDENTIFIED BY 'app-pass'", "GRANT INSERT, SELECT ON w.* TO 'app'@'127.0.0.1'",
		"SET PERSIST read_only = OFF", "SET PERSIST super_read_only = OFF")
	r.inst.Stop(t)
	r.seenHosts("10.9.9.9")
	r.promoted()
	res := decode[proto.QuarantineResult](t, r.quarantine(quarantineParams))
	if res.Applied || !res.StartLocked || res.StartLockReason != "" {
		t.Fatalf("quarantine while down = %+v, want not applied, start locked", res)
	}

	cfg := drv.NewConfig()
	cfg.User, cfg.Passwd, cfg.Net, cfg.Addr = "app", "app-pass", "tcp", fmt.Sprintf("127.0.0.1:%d", r.inst.Port)
	cfg.Timeout, cfg.ReadTimeout, cfg.WriteTimeout = time.Second, time.Second, time.Second
	app, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	app.SetMaxIdleConns(0) // every attempt is a new connection
	var (
		phase          atomic.Int32 // 0 before ready, 1 after
		attempts       [2]atomic.Int64
		refused        [2]atomic.Int64 // answered with a read-only refusal
		inserted       atomic.Int64
		stop, finished = make(chan struct{}), make(chan struct{})
	)
	go func() {
		defer close(finished)
		for {
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
			}
			ph := phase.Load()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, err := app.ExecContext(ctx, "INSERT INTO w.t (at) VALUES (NOW(3))")
			cancel()
			attempts[ph].Add(1)
			var me *drv.MySQLError
			switch {
			case err == nil:
				inserted.Add(1)
			case errors.As(err, &me) && me.Number == 1290:
				refused[ph].Add(1)
			}
		}
	}()
	// Writes are attempted against the stopped server before it starts.
	time.Sleep(300 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := r.inst.Service().Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.inst.Service().WaitReady(ctx, time.Minute); err != nil {
		t.Fatal(err)
	}
	phase.Store(1)
	time.Sleep(3 * time.Second)
	close(stop)
	<-finished

	t.Logf("writes attempted: %d before ready, %d after (%d refused read-only after, %d before; %d inserted)",
		attempts[0].Load(), attempts[1].Load(), refused[1].Load(), refused[0].Load(), inserted.Load())
	if n := inserted.Load(); n != 0 {
		t.Errorf("%d INSERTs succeeded on the quarantined master", n)
	}
	// Writes reached the server from before it started until after it
	// was ready, and those after were refused for read-only (not lost to
	// connection errors), or the test proves nothing.
	if attempts[0].Load() == 0 || attempts[1].Load() < 10 || (inserted.Load() == 0 && refused[1].Load() == 0) {
		t.Fatalf("writes attempted before ready %d, after %d (refused read-only %d): the test proves nothing",
			attempts[0].Load(), attempts[1].Load(), refused[1].Load())
	}
	var rows int
	if err := r.db.QueryRow("SELECT COUNT(*) FROM w.t").Scan(&rows); err != nil || rows != 0 {
		t.Errorf("rows in w.t = %d, %v; want 0", rows, err)
	}
	if sro, ro := readOnly(t, r.db); !sro || !ro {
		t.Errorf("after start: super_read_only=%v read_only=%v", sro, ro)
	}
	if s, ro := persisted(t, r.db, "super_read_only"), persisted(t, r.db, "read_only"); s != "ON" || ro != "ON" {
		t.Errorf("persisted super_read_only=%q read_only=%q", s, ro)
	}
	r.wantEvents() // no guard tick ran
}

func TestQuarantineUpWritesStartLock(t *testing.T) {
	r := newQuarantineRig(t)
	r.seenHosts("10.9.9.9")
	r.promoted()
	res := decode[proto.QuarantineResult](t, r.quarantine(quarantineParams))
	if !res.Applied || res.Already || !res.StartLocked || res.StartLockReason != "" {
		t.Fatalf("quarantine = %+v, want applied and start locked", res)
	}
	h := r.inst.Host()
	lock, _ := mysql.StartLockPath(h.Layout())
	if line, file := lineAndFile(t, h, lock); !line || !file {
		t.Errorf("after quarantine: line=%v file=%v", line, file)
	}
	before, err := os.ReadFile(r.inst.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	res = decode[proto.QuarantineResult](t, r.quarantine(quarantineParams))
	if !res.Already || !res.Applied || !res.StartLocked {
		t.Errorf("quarantine again = %+v", res)
	}
	if after, _ := os.ReadFile(r.inst.ConfigFile); !bytes.Equal(before, after) {
		t.Errorf("requarantine changed my.cnf:\n%s\nwas\n%s", after, before)
	}
}

func TestConfigureKeepsPresentStartLockLine(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	h := inst.Host()
	if err := mysql.WriteStartLock(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	lock, _ := mysql.StartLockPath(h.Layout())
	// Even with its file gone, the line kept by configure has its file.
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	configure(t, h, proto.ConfigureParams{Role: "replica"})
	if line, file := lineAndFile(t, h, lock); !line || !file {
		t.Errorf("after configure: line=%v file=%v", line, file)
	}
	content, _, err := mysql.ReadManagedContent(h.Layout())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(content, "\ninit_file="+lock+"\n") || !strings.Contains(content, "read_only=ON") {
		t.Errorf("block after configure replica:\n%s", content)
	}
}

func fileOwner(fi os.FileInfo) (uid, gid int) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return -1, -1
	}
	return int(st.Uid), int(st.Gid)
}

// TestConfigLockExcludesAcrossOpens: the managed config's cross-process
// lock is a flock, so two holders exclude each other even within one
// process (each open is its own open file description); a release waiting
// on it touches neither line nor file until it is free, and gives up with
// the lock's error when its context ends first.
func TestConfigLockExcludesAcrossOpens(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	h := inst.Host()
	ctx := context.Background()
	if err := mysql.WriteStartLock(ctx, h); err != nil {
		t.Fatal(err)
	}
	lock, _ := mysql.StartLockPath(h.Layout())
	path, err := mysql.ConfigLockPath(h.Layout())
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasSuffix(path, ".cnf") || strings.HasPrefix(path, inst.DataDir) {
		t.Errorf("config lock path %s", path)
	}
	unlock, err := mysql.FlockConfig(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("config lock file: %v, %v; want mode 0600", fi, err)
	}
	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	if u, err := mysql.FlockConfig(short, path); err == nil {
		u()
		t.Error("a second holder took the lock while the first held it")
	}
	if _, err := mysql.ReleaseStartLock(short, h); err == nil {
		t.Error("release succeeded while another holder had the lock")
	}
	cancel()
	if line, file := lineAndFile(t, h, lock); !line || !file {
		t.Errorf("after a release refused by the lock: line=%v file=%v", line, file)
	}

	done := make(chan error, 1)
	go func() { _, err := mysql.ReleaseStartLock(ctx, h); done <- err }()
	time.Sleep(300 * time.Millisecond)
	if line, file := lineAndFile(t, h, lock); !line || !file {
		t.Errorf("while the release waits for the lock: line=%v file=%v", line, file)
	}
	unlock()
	if err := <-done; err != nil {
		t.Fatalf("release once the lock is free: %v", err)
	}
	if line, file := lineAndFile(t, h, lock); line || file {
		t.Errorf("after the release: line=%v file=%v", line, file)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("config lock file removed: %v", err)
	}
}

// TestStartLockFileKeptWhenIntact: a lock file with the right content is
// not rewritten (its mtime is what tells a start that bypassed it), by a
// repeated quarantine nor by configure; one whose content changed is.
func TestStartLockFileKeptWhenIntact(t *testing.T) {
	r := newQuarantineRig(t)
	r.seenHosts("10.9.9.9")
	r.promoted()
	if res := decode[proto.QuarantineResult](t, r.quarantine(quarantineParams)); !res.StartLocked {
		t.Fatalf("quarantine = %+v", res)
	}
	h := r.inst.Host()
	lock, _ := mysql.StartLockPath(h.Layout())
	hourAgo := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(lock, hourAgo, hourAgo); err != nil {
		t.Fatal(err)
	}
	mtime := func() time.Time {
		t.Helper()
		fi, err := os.Stat(lock)
		if err != nil {
			t.Fatal(err)
		}
		return fi.ModTime()
	}
	if res := decode[proto.QuarantineResult](t, r.quarantine(quarantineParams)); !res.Already || !res.StartLocked {
		t.Fatalf("quarantine again = %+v", res)
	}
	if got := mtime(); !got.Equal(hourAgo) {
		t.Errorf("lock file mtime after a repeated quarantine = %v, want %v", got, hourAgo)
	}
	configure(t, h, proto.ConfigureParams{Role: "replica"})
	if got := mtime(); !got.Equal(hourAgo) {
		t.Errorf("lock file mtime after configure = %v, want %v", got, hourAgo)
	}

	if err := os.WriteFile(lock, []byte("SELECT 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(lock, hourAgo, hourAgo); err != nil {
		t.Fatal(err)
	}
	configure(t, h, proto.ConfigureParams{Role: "replica"})
	if b, err := os.ReadFile(lock); err != nil || string(b) != mysql.StartLockContent {
		t.Errorf("changed lock file after configure = %q, %v", b, err)
	}
	if got := mtime(); got.Equal(hourAgo) {
		t.Error("changed lock file not rewritten by configure")
	}
}

func TestConfigLockPath(t *testing.T) {
	for _, c := range []struct {
		name string
		l    mysql.Layout
		want string // "" = refused
	}{
		{"config dir", mysql.Layout{ConfigFile: "/etc/mysql/my.cnf", IncludeDir: "/etc/mysql/conf.d", DataDir: "/var/lib/mysql"},
			"/etc/mysql/" + mysql.ConfigLockFile},
		{"config in the datadir", mysql.Layout{ConfigFile: "/var/lib/mysql/my.cnf", DataDir: "/var/lib/mysql"},
			"/var/lib/" + mysql.ConfigLockFile},
		{"config below the datadir", mysql.Layout{ConfigFile: "/data/mysql/etc/my.cnf", DataDir: "/data/mysql"},
			"/data/" + mysql.ConfigLockFile},
		{"config in the include dir", mysql.Layout{ConfigFile: "/etc/mysql/conf.d/my.cnf", IncludeDir: "/etc/mysql/conf.d", DataDir: "/var/lib/mysql"},
			"/etc/mysql/" + mysql.ConfigLockFile},
		{"relative", mysql.Layout{ConfigFile: "my.cnf"}, ""},
		{"no config", mysql.Layout{DataDir: "/var/lib/mysql"}, ""},
		{"everything in the datadir", mysql.Layout{ConfigFile: "/my.cnf", DataDir: "/"}, ""},
	} {
		got, err := mysql.ConfigLockPath(c.l)
		if c.want == "" {
			if err == nil {
				t.Errorf("%s: = %q, want refused", c.name, got)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%s: = %q, %v; want %q", c.name, got, err, c.want)
		}
	}
}

// mysqlHomeHost hands MYSQL_HOME=home to every program h runs: the
// --print-defaults runs then read home/my.cnf as a system option file
// (a global file mysqld searches like /etc/my.cnf, which a test may not
// write). The agent's own MYSQL_HOME never reaches them (CleanEnv), but a
// value the caller sets does.
type mysqlHomeHost struct {
	mysql.Host
	home string
}

func (h mysqlHomeHost) Exec(ctx context.Context, stdin io.Reader, stdout io.Writer, name string, args ...string) error {
	return h.ExecEnvAs(ctx, nil, nil, stdin, stdout, name, args...)
}

func (h mysqlHomeHost) ExecEnv(ctx context.Context, env []string, stdin io.Reader, stdout io.Writer, name string, args ...string) error {
	return h.ExecEnvAs(ctx, nil, env, stdin, stdout, name, args...)
}

func (h mysqlHomeHost) ExecEnvAs(ctx context.Context, cred *syscall.Credential, env []string, stdin io.Reader, stdout io.Writer, name string, args ...string) error {
	return h.Host.ExecEnvAs(ctx, cred, append(slices.Clone(env), "MYSQL_HOME="+h.home), stdin, stdout, name, args...)
}

// TestStartLockMySQLHomeClean pins rulings R79 and R86 (spec 5.6, R-201)
// on the real mysqld, without a server: the agent's MYSQL_HOME names a
// my.cnf that brings the managed config (with the agent's init_file line)
// and then another init_file. An init script starts mysqld_safe in the
// agent's environment and mysqld_safe keeps an inherited MYSQL_HOME, so
// for the initscript kind both --print-defaults runs read that file and
// the check says not locked, as that start would be. systemd (its own
// environment), the mysqld_safe kind (--defaults-file) and unknown (the
// agent cannot start MySQL) read it in neither run. The layout's
// --verbose --help follows the kind DiscoverLayout finds on this host.
func TestStartLockMySQLHomeClean(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("runs mysqld as the service account")
	}
	const mysqld = "/usr/sbin/mysqld"
	if _, err := os.Stat(mysqld); err != nil {
		t.Skip("no " + mysqld)
	}
	t.Cleanup(mysql.SetMACConfinement(func(mysql.Layout) string { return "" }))
	base := openDir(t)
	cnf := filepath.Join(base, "managed.cnf")
	l := mysql.Layout{MysqldPath: mysqld, ConfigFile: cnf, DataDir: filepath.Join(base, "data"),
		ConfigFiles: []string{"/etc/my.cnf", "/etc/mysql/my.cnf", "~/.my.cnf"}}
	lock, err := mysql.StartLockPath(l)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cnf, []byte("[mysqld]\nuser=mysql\n# BEGIN dbpanel\n[mysqld]\ninit_file="+lock+"\n# END dbpanel\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lock, []byte(mysql.StartLockContent), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := openDir(t)
	marker := "/var/tmp/dbpanel-mysql-home-marker.sql"
	if err := os.WriteFile(filepath.Join(dir, "my.cnf"), []byte("!include "+cnf+"\n[mysqld]\ninit_file="+marker+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	home := openDir(t)
	t.Cleanup(mysql.SetLookupUser(func(name string) (*user.User, error) {
		u, err := user.Lookup(name)
		if err != nil {
			return nil, err
		}
		c := *u
		c.HomeDir = home
		return &c, nil
	}))
	t.Setenv("MYSQL_HOME", dir)
	t.Setenv("MYSQL_PWD", "rahasia")
	ctx := context.Background()
	seen := func(runs [][]string) []bool {
		var out []bool
		for _, r := range runs {
			out = append(out, slices.ContainsFunc(r, func(a string) bool { return strings.Contains(a, marker) }))
		}
		return out
	}
	for _, c := range []struct {
		kind string
		want []bool
	}{
		{mysql.ServiceInitScript, []bool{true, true}},
		{mysql.ServiceSystemd, []bool{false, false}},
		{mysql.ServiceMysqldSafe, []bool{false, false}},
		{mysql.ServiceUnknown, []bool{false, false}},
	} {
		lk := l
		lk.ServiceKind = c.kind
		h := mysql.NewHost(lk, nil, nil, probe.RealSystem(), nil)
		runs, err := mysql.EffectiveInitFiles(ctx, h)
		if err != nil {
			t.Fatalf("%s: %v", c.kind, err)
		}
		if got := seen(runs); !slices.Equal(got, c.want) {
			t.Errorf("%s: runs reading the agent's $MYSQL_HOME/my.cnf: %v, want %v; init_file args %q", c.kind, got, c.want, runs)
		}
		if c.kind == mysql.ServiceInitScript {
			st := mysql.StartLockStatus(ctx, h, false)
			if st.Locked || !strings.Contains(st.Reason, "init_file lain dibaca sesudah baris agent: "+marker) {
				t.Errorf("initscript: %+v; want not locked, the agent's line overridden by %s", st, marker)
			}
		}
	}

	// The layout: mysqld --verbose --help lists $MYSQL_HOME/my.cnf when it
	// gets MYSQL_HOME (the control); DiscoverLayout passes it only for the
	// initscript kind.
	mh := filepath.Join(dir, "my.cnf")
	// A scratch data directory: the run creates and deletes a file there.
	help, _ := exec.Command(mysqld, "--verbose", "--help", "--datadir="+t.TempDir()).Output()
	if !strings.Contains(string(help), mh) {
		t.Fatalf("control: mysqld --verbose --help with MYSQL_HOME does not list %s", mh)
	}
	found, err := mysql.DiscoverLayout(ctx, probe.RealSystem())
	if err != nil {
		t.Fatal(err)
	}
	if want := found.ServiceKind == mysql.ServiceInitScript; slices.Contains(found.ConfigFiles, mh) != want {
		t.Errorf("kind %s: layout config files %q; want $MYSQL_HOME/my.cnf listed: %v", found.ServiceKind, found.ConfigFiles, want)
	}
}
