package mysql

import (
	"context"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// TestValidateConfigClean: mysqld --validate-config runs in the clean
// environment (System.OutputAs).
func TestValidateConfigClean(t *testing.T) {
	key := "/usr/sbin/mysqld --defaults-file=/etc/mysql/my.cnf --validate-config"
	sys := &fakeSystem{outputs: map[string]string{key: ""}}
	h := newHost(Layout{MysqldPath: "/usr/sbin/mysqld", ConfigFile: "/etc/mysql/my.cnf", DataDir: ownedDir(t, 1234, 1234)}, nil, sys, nil)
	if err := h.ValidateConfig(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sys.clean, []string{key}) {
		t.Errorf("clean runs %q, want only %q", sys.clean, key)
	}
}

// TestDiscoverLayoutVerboseHelpClean: the layout's mysqld --verbose --help
// runs in the clean environment, so a MYSQL_HOME of the agent's never adds
// an option file to Layout.ConfigFiles.
func TestDiscoverLayoutVerboseHelpClean(t *testing.T) {
	key := "/usr/sbin/mysqld --verbose --help"
	sys := &fakeSystem{
		bins:    map[string]string{"mysqld": "/usr/sbin/mysqld"},
		outputs: map[string]string{key: mysqldHelp("/etc/my.cnf /etc/mysql/my.cnf ~/.my.cnf", "3306", "/run/mysqld/mysqld.sock", "/var/lib/mysql/", "/run/mysqld/mysqld.pid")},
	}
	if _, err := DiscoverLayout(context.Background(), sys); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(sys.clean, key) {
		t.Errorf("clean runs %q, want %q among them", sys.clean, key)
	}
}

// TestServiceStartKeepsEnv: starting the MySQL service keeps the caller's
// environment (spec 5.6, R-201): systemctl, an init script and
// mysqld_safe all run through System.Output.
func TestServiceStartKeepsEnv(t *testing.T) {
	ok := func(context.Context) error { return nil }
	for _, l := range []Layout{
		{ServiceKind: ServiceSystemd, ServiceName: "mysql"},
		{ServiceKind: ServiceInitScript, ServiceName: "/etc/init.d/mysql"},
		{ServiceKind: ServiceMysqldSafe, ServiceName: "mysqld_safe", MysqldPath: "/usr/sbin/mysqld", ConfigFile: "/etc/mysql/my.cnf"},
	} {
		sys := &fakeSystem{
			exists:  map[string]bool{"/usr/sbin/mysqld_safe": true},
			outputs: map[string]string{},
		}
		for _, k := range []string{
			"systemctl start mysql",
			"/etc/init.d/mysql start",
			`sh -c nohup "$0" --defaults-file="$1" >/dev/null 2>&1 & /usr/sbin/mysqld_safe /etc/mysql/my.cnf`,
		} {
			sys.outputs[k] = ""
		}
		if err := NewServiceController(l, sys, ok).Start(context.Background()); err != nil {
			t.Fatalf("%s: %v", l.ServiceKind, err)
		}
		if len(sys.ran) != 1 || len(sys.clean) != 0 {
			t.Errorf("%s: ran %q, of them clean %q; want one run with the caller's environment", l.ServiceKind, sys.ran, sys.clean)
		}
	}
}

// countingPrintHost answers mysqld --print-defaults and counts the runs.
type countingPrintHost struct {
	Host
	l    Layout
	runs atomic.Int32
}

func (h *countingPrintHost) Layout() Layout { return h.l }

func (h *countingPrintHost) ExecEnv(ctx context.Context, env []string, stdin io.Reader, stdout io.Writer, name string, args ...string) error {
	return h.ExecEnvAs(ctx, nil, env, stdin, stdout, name, args...)
}

func (h *countingPrintHost) ExecEnvAs(_ context.Context, _ *syscall.Credential, _ []string, _ io.Reader, stdout io.Writer, name string, _ ...string) error {
	h.runs.Add(1)
	_, err := io.WriteString(stdout, name+" would have been started with the following arguments:\n--user=mysql --read_only=ON\n")
	return err
}

// TestPrintDefaultsCachedTenMinutes (M-9): the health reports read the
// option files at most once per printDefaultsTTL, and again at once when
// the managed config changed (dbpanel's own writes, from this process or
// the CLI's).
func TestPrintDefaultsCachedTenMinutes(t *testing.T) {
	if printDefaultsTTL != 10*time.Minute {
		t.Fatalf("printDefaultsTTL = %v, want 10m", printDefaultsTTL)
	}
	dir := t.TempDir()
	cnf := filepath.Join(dir, "my.cnf")
	if err := os.WriteFile(cnf, []byte("[mysqld]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := &countingPrintHost{l: Layout{MysqldPath: "/usr/sbin/mysqld", ConfigFile: cnf, ConfigFiles: []string{cnf}}}
	d := &Driver{}
	ctx := context.Background()
	t0 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	for _, at := range []time.Duration{0, time.Minute, 30 * time.Second, 9*time.Minute + 59*time.Second} {
		if f := d.optionFileFlags(ctx, h, t0.Add(at)); len(f) != 1 || f[0].ReadOnly != "ON" {
			t.Fatalf("flags at +%v: %+v", at, f)
		}
	}
	if n := h.runs.Load(); n != 1 {
		t.Errorf("runs within ten minutes = %d, want 1", n)
	}
	d.optionFileFlags(ctx, h, t0.Add(10*time.Minute))
	if n := h.runs.Load(); n != 2 {
		t.Errorf("runs at ten minutes = %d, want 2", n)
	}
	// The managed config written again: read again at once.
	if err := os.WriteFile(cnf, []byte("[mysqld]\nread_only=OFF\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d.optionFileFlags(ctx, h, t0.Add(11*time.Minute))
	if n := h.runs.Load(); n != 3 {
		t.Errorf("runs after the managed config changed = %d, want 3", n)
	}
	d.optionFileFlags(ctx, h, t0.Add(12*time.Minute))
	if n := h.runs.Load(); n != 3 {
		t.Errorf("runs with the config unchanged = %d, want 3", n)
	}
	// A clock that went back reads again.
	d.optionFileFlags(ctx, h, t0)
	if n := h.runs.Load(); n != 4 {
		t.Errorf("runs after the clock went back = %d, want 4", n)
	}
}

// TestDiscoverLayoutInitScriptKeepsMySQLHome (ruling R86): the agent
// starts an init script in its own environment, and mysqld_safe there
// keeps an inherited MYSQL_HOME, so for the initscript kind the layout's
// --verbose --help gets the agent's MYSQL_HOME (and no other MySQL
// variable) and Layout.ConfigFiles lists $MYSQL_HOME/my.cnf. The service
// kind is found first. Other kinds, and no MYSQL_HOME, stay clean.
func TestDiscoverLayoutInitScriptKeepsMySQLHome(t *testing.T) {
	const help = "/usr/sbin/mysqld --verbose --help"
	plain := mysqldHelp("/etc/my.cnf /etc/mysql/my.cnf ~/.my.cnf", "3306", "/run/mysqld/mysqld.sock", "/var/lib/mysql/", "/run/mysqld/mysqld.pid")
	withHome := mysqldHelp("/etc/my.cnf /etc/mysql/my.cnf /srv/home/my.cnf ~/.my.cnf", "3306", "/run/mysqld/mysqld.sock", "/var/lib/mysql/", "/run/mysqld/mysqld.pid")
	units := "mysql.service enabled enabled\n"
	t.Setenv("MYSQL_PWD", "rahasia")
	t.Setenv("LIBMYSQL_PLUGIN_DIR", "/tmp/plugins")
	for _, c := range []struct {
		name, home, kind string
		systemd          bool
		wantSet          []string
		wantFiles        int
	}{
		{"initscript with MYSQL_HOME", "/srv/home", ServiceInitScript, false, []string{"MYSQL_HOME=/srv/home"}, 4},
		{"initscript without MYSQL_HOME", "", ServiceInitScript, false, nil, 3},
		{"systemd with MYSQL_HOME", "/srv/home", ServiceSystemd, true, nil, 3},
		{"unknown with MYSQL_HOME", "/srv/home", ServiceUnknown, false, nil, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			setMySQLHome(t, c.home)
			sys := &fakeSystem{
				bins:    map[string]string{"mysqld": "/usr/sbin/mysqld"},
				exists:  map[string]bool{},
				outputs: map[string]string{help: plain, help + " MYSQL_HOME=/srv/home": withHome},
			}
			if c.kind == ServiceInitScript {
				sys.exists["/etc/init.d/mysql"] = true
			}
			if c.systemd {
				sys.outputs["systemctl list-unit-files --type=service --no-legend"] = units
			}
			l, err := DiscoverLayout(context.Background(), sys)
			if err != nil {
				t.Fatal(err)
			}
			if l.ServiceKind != c.kind {
				t.Fatalf("kind %q, want %q", l.ServiceKind, c.kind)
			}
			i := slices.Index(sys.clean, help)
			if i < 0 {
				t.Fatalf("clean runs %q, want %q", sys.clean, help)
			}
			if !slices.Equal(sys.sets[i], c.wantSet) {
				t.Errorf("--verbose --help set %q, want %q", sys.sets[i], c.wantSet)
			}
			if len(l.ConfigFiles) != c.wantFiles {
				t.Errorf("ConfigFiles %q, want %d entries", l.ConfigFiles, c.wantFiles)
			}
		})
	}
}

// envPrintHost runs `env` through the real host with the environment
// printDefaults asks for, keeps what it printed, and answers
// --print-defaults with out.
type envPrintHost struct {
	Host
	l    Layout
	envs []string // what env printed, per run
}

func (h *envPrintHost) Layout() Layout { return h.l }

func (h *envPrintHost) ExecEnv(ctx context.Context, env []string, stdin io.Reader, stdout io.Writer, name string, args ...string) error {
	return h.ExecEnvAs(ctx, nil, env, stdin, stdout, name, args...)
}

func (h *envPrintHost) ExecEnvAs(ctx context.Context, _ *syscall.Credential, env []string, stdin io.Reader, stdout io.Writer, name string, _ ...string) error {
	var b strings.Builder
	if err := h.Host.ExecEnvAs(ctx, nil, env, stdin, &b, "env"); err != nil {
		return err
	}
	h.envs = append(h.envs, b.String())
	_, err := io.WriteString(stdout, name+" would have been started with the following arguments:\n--user=root\n")
	return err
}

// TestPrintDefaultsInitScriptOnlyMySQLHome (ruling R86): for the
// initscript kind both --print-defaults runs get the agent's MYSQL_HOME
// and still none of its other MYSQL_* or LIBMYSQL_* variables; without a
// MYSQL_HOME, and for every other kind, nothing is added.
func TestPrintDefaultsInitScriptOnlyMySQLHome(t *testing.T) {
	t.Setenv("MYSQL_PWD", "rahasia")
	t.Setenv("LIBMYSQL_PLUGIN_DIR", "/tmp/plugins")
	home := t.TempDir()
	t.Cleanup(SetLookupUser(func(name string) (*user.User, error) {
		return &user.User{Username: name, Uid: strconv.Itoa(os.Getuid()), Gid: strconv.Itoa(os.Getgid()), HomeDir: home}, nil
	}))
	t.Cleanup(SetLookupGroupIDs(func(*user.User) ([]string, error) { return nil, nil }))
	for _, c := range []struct {
		kind, home string
		want       bool
	}{
		{ServiceInitScript, "/srv/home", true},
		{ServiceInitScript, "", false},
		{ServiceSystemd, "/srv/home", false},
		{ServiceMysqldSafe, "/srv/home", false},
		{ServiceUnknown, "/srv/home", false},
	} {
		setMySQLHome(t, c.home)
		h := &envPrintHost{
			Host: newHost(Layout{}, nil, nil, nil),
			l:    Layout{MysqldPath: "/usr/sbin/mysqld", ServiceKind: c.kind, ConfigFiles: []string{"/etc/my.cnf", "/etc/mysql/my.cnf", "~/.my.cnf"}},
		}
		if _, err := readEffectiveOptions(context.Background(), h); err != nil && os.Geteuid() == 0 {
			t.Fatalf("%s: %v", c.kind, err)
		}
		if len(h.envs) == 0 {
			t.Fatalf("%s: no run", c.kind)
		}
		for i, env := range h.envs {
			lines := strings.Split(strings.TrimSpace(env), "\n")
			if got := slices.Contains(lines, "MYSQL_HOME=/srv/home"); got != c.want {
				t.Errorf("%s (MYSQL_HOME %q) run %d: MYSQL_HOME passed %v, want %v", c.kind, c.home, i, got, c.want)
			}
			for _, l := range lines {
				if strings.HasPrefix(l, "MYSQL_PWD=") || strings.HasPrefix(l, "LIBMYSQL_") {
					t.Errorf("%s run %d: %s passed", c.kind, i, l)
				}
			}
		}
	}
}

// setMySQLHome gives the agent's environment MYSQL_HOME=home, or none for
// "", until the test ends.
func setMySQLHome(t *testing.T, home string) {
	t.Helper()
	t.Setenv("MYSQL_HOME", home) // restores the old value at the end
	if home == "" {
		os.Unsetenv("MYSQL_HOME")
	}
}
