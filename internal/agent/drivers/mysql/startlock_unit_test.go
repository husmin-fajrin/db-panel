package mysql_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/probe"
)

// unitHost is a locked systemd layout whose mysqld is mysqld and whose
// option files name user as mysqld's user.
func unitHost(t *testing.T, mysqld, user string) (*baseDirFakeHost, string) {
	t.Helper()
	h, lock := newBaseDirHost(t, mysql.ServiceSystemd, t.TempDir(), false)
	l := h.Layout()
	l.ServiceName, l.MysqldPath = "mysql.service", mysqld
	h.Host = mysql.NewHost(l, nil, nil, probe.RealSystem(), nil)
	h.today = "--user=" + user + " --init_file=" + lock
	h.extra = h.today
	return h, lock
}

// TestStartLockStockSystemdUnitsLocked: the unit layouts MySQL's packages
// ship read the start lock, with no reason at all.
func TestStartLockStockSystemdUnitsLocked(t *testing.T) {
	env := filepath.Join(t.TempDir(), "mysql-default")
	if err := os.WriteFile(env, []byte("# MySQLd options\n\n#MYSQLD_OPTS=\"--init-file=/x\"\n; MYSQL_HOME=/x\nLD_PRELOAD=\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, mysqld, show, environ string }{
		// Ubuntu 24.04 mysql-server-8.0, /usr/lib/systemd/system/mysql.service.
		{"ubuntu", "/usr/sbin/mysqld", unitShow("mysql", "/usr/sbin/mysqld", "/usr/sbin/mysqld"), "LANG=C.UTF-8\nPATH=/usr/local/sbin:/usr/bin\n"},
		// Oracle's RPM and APT units: $MYSQLD_OPTS from an EnvironmentFile
		// that is absent or holds comments only.
		{"oracle, no env file", "/usr/sbin/mysqld", unitShow("mysql", "/usr/sbin/mysqld", "/usr/sbin/mysqld $MYSQLD_OPTS",
			"EnvironmentFiles=/etc/sysconfig/mysql (ignore_errors=yes)", "EnvironmentFiles=/etc/mysql/mysqld (ignore_errors=yes)"), ""},
		// A readable file that sets nothing that matters.
		{"other env file", "/usr/sbin/mysqld", unitShow("mysql", "/usr/sbin/mysqld", "/usr/sbin/mysqld $MYSQLD_OPTS",
			"EnvironmentFiles=/etc/os-release (ignore_errors=yes)"), ""},
		{"oracle, comment-only env file", "/usr/sbin/mysqld", unitShow("mysql", "/usr/sbin/mysqld", "/usr/sbin/mysqld $MYSQLD_OPTS",
			"EnvironmentFiles="+env+" (ignore_errors=yes)"), ""},
		// RHEL's own mysql-server.
		{"rhel", "/usr/libexec/mysqld", unitShow("mysql", "/usr/libexec/mysqld", "/usr/libexec/mysqld --basedir=/usr"), ""},
		{"harmless options", "/usr/sbin/mysqld", unitShow("mysql", "/usr/sbin/mysqld", "/usr/sbin/mysqld $MYSQLD_OPTS --user=mysql ${EXTRA}",
			`Environment="MYSQLD_OPTS=--skip-name-resolve --max-connections=500" MYSQLD_PARENT_PID=1`), ""},
		{"no User=", "/usr/sbin/mysqld", unitShow("", "/usr/sbin/mysqld", "/usr/sbin/mysqld"), ""},
	} {
		h, _ := unitHost(t, c.mysqld, "mysql")
		h.unit, h.unitEnv = c.show, c.environ
		if st := mysql.StartLockStatus(context.Background(), h, false); !st.Locked || st.Reason != "" {
			t.Errorf("%s: %+v, want locked with no reason", c.name, st)
		}
	}
}

// TestStartLockSystemdUnitNotShownLocked: a service configuration that can
// start mysqld without the lock, or one that cannot be read, is not locked,
// and the reason names what was found and the way out, uncut.
func TestStartLockSystemdUnitNotShownLocked(t *testing.T) {
	const bin = "/usr/sbin/mysqld"
	const unitExit = "Kembalikan unit atau drop-in itu (lihat `systemctl cat mysql.service`), lalu jalankan `sudo systemctl daemon-reload`"
	const tail = "jadi belum pasti MySQL membaca kunci start saat menyala. "
	const unread = "; minta administrator server memeriksa `systemctl show mysql.service`"
	dir := t.TempDir()
	envFile := filepath.Join(dir, "env")
	if err := os.WriteFile(envFile, []byte("MYSQLD_OPTS=\"--init-file=/root/x.sql\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	homeFile := filepath.Join(dir, "home")
	if err := os.WriteFile(homeFile, []byte("MYSQL_HOME=/srv/other\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	with := func(argv string, extra ...string) string { return unitShow("mysql", bin, argv, extra...) }
	for _, c := range []struct {
		name, show, environ string
		showFail, envFail   bool
		want                []string
	}{
		{name: "User=", show: unitShow("root", bin, bin), want: []string{"layanan mysql.service memakai User=root, bukan mysql", tail + unitExit}},
		{name: "--init-file", show: with(bin + " --init-file=/root/x.sql"), want: []string{"memberi mysqld opsi --init-file=/root/x.sql", tail + unitExit}},
		{name: "--skip-init-file", show: with(bin + " --skip-init-file"), want: []string{"--skip-init-file", unitExit}},
		{name: "--defaults-file", show: with(bin + " --defaults-file=/nonexistent/other.cnf"), want: []string{"--defaults-file=/nonexistent/other.cnf", unitExit}},
		{name: "--no-defaults", show: with(bin + " --no-defaults"), want: []string{"--no-defaults", unitExit}},
		{name: "--defaults-extra-file", show: with(bin + " --defaults-extra-file=/e"), want: []string{"--defaults-extra-file=/e", unitExit}},
		{name: "--defaults-group-suffix", show: with(bin + " --defaults-group-suffix=_a"), want: []string{"--defaults-group-suffix=_a", unitExit}},
		{name: "--user", show: with(bin + " --user root"), want: []string{"--user root", unitExit}},
		{name: "-u", show: with(bin + " -uroot"), want: []string{"-uroot", unitExit}},
		{name: "other program", show: unitShow("mysql", "/usr/local/bin/start.sh", "/usr/local/bin/start.sh"), want: []string{"menjalankan /usr/local/bin/start.sh, bukan mysqld", unitExit}},
		{name: "two ExecStart", show: with(bin, "ExecStart={ path="+bin+" ; argv[]="+bin+" ; ignore_errors=no ; pid=0 }"), want: []string{"tidak punya tepat satu ExecStart", unitExit}},
		{name: "MYSQL_HOME", show: with(bin, "Environment=MYSQL_HOME=/srv/other"), want: []string{"menyetel MYSQL_HOME", tail + unitExit}},
		{name: "HOME", show: with(bin, "Environment=HOME=/srv/other"), want: []string{"menyetel HOME", unitExit}},
		{name: "group suffix env", show: with(bin, "Environment=MYSQL_GROUP_SUFFIX=_a"), want: []string{"menyetel MYSQL_GROUP_SUFFIX", unitExit}},
		{name: "variable in ExecStart", show: with(bin+" $MYSQLD_OPTS", `Environment="MYSQLD_OPTS=--a --init-file=/x.sql"`), want: []string{"--init-file=/x.sql", unitExit}},
		{name: "env file", show: with(bin+" $MYSQLD_OPTS", "EnvironmentFiles="+envFile+" (ignore_errors=yes)"), want: []string{"--init-file=/root/x.sql", "Hapus setelan MYSQLD_OPTS dari " + envFile}},
		{name: "env file MYSQL_HOME", show: with(bin, "EnvironmentFiles="+homeFile+" (ignore_errors=no)"), want: []string{"menyetel MYSQL_HOME", "Hapus setelan MYSQL_HOME dari " + homeFile}},
		{name: "RootDirectory", show: strings.Replace(with(bin), "RootDirectory=", "RootDirectory=/srv/jail", 1), want: []string{"RootDirectory=/srv/jail", unitExit}},
		{name: "manager variable in ExecStart", show: with(bin + " $MYSQLD_OPTS"), environ: "MYSQLD_OPTS=$'--init-file=/tmp/r.sql'\n",
			want: []string{"--init-file=/tmp/r.sql", "Jalankan `sudo systemctl unset-environment MYSQLD_OPTS`"}},
		{name: "manager MYSQL_HOME", show: with(bin), environ: "MYSQL_HOME=/srv/other\n",
			want: []string{"menyetel MYSQL_HOME", "Jalankan `sudo systemctl unset-environment MYSQL_HOME`"}},
		{name: "not reloaded", show: strings.Replace(with(bin), "NeedDaemonReload=no", "NeedDaemonReload=yes", 1),
			want: []string{"unit mysql.service sudah berubah di disk tetapi belum dimuat systemd", "Jalankan `sudo systemctl daemon-reload`"}},
		{name: "show fails", showFail: true, want: []string{"cara systemd menyalakan mysql.service tidak bisa diperiksa (", "Failed to connect to bus", unread}},
		{name: "show-environment fails", envFail: true, want: []string{"tidak bisa diperiksa", unread}},
		{name: "masked", show: "LoadState=masked\nNeedDaemonReload=no\nUser=\n", want: []string{"LoadState=masked", unread}},
		{name: "no ExecStart property", show: "LoadState=loaded\nNeedDaemonReload=no\nUser=mysql\n", want: []string{"tidak bisa diperiksa", unread}},
		{name: "unparsable ExecStart", show: "LoadState=loaded\nNeedDaemonReload=no\nUser=mysql\nExecStart=what\n", want: []string{"tidak bisa diperiksa", unread}},
		{name: "unreadable env file", show: with(bin, "EnvironmentFiles="+dir+" (ignore_errors=yes)"), want: []string{"tidak bisa diperiksa", unread}},
		{name: "missing required env file", show: with(bin, "EnvironmentFiles="+dir+"/no (ignore_errors=no)"), want: []string{"tidak bisa diperiksa", unread}},
		{name: "long option", show: with(bin + " --init-file=/" + strings.Repeat("panjang/", 60)), want: []string{"memberi mysqld opsi --init-file=/panjang", tail + unitExit}},
	} {
		h, _ := unitHost(t, bin, "mysql")
		h.unit, h.unitEnv, h.unitFail, h.unitEnvFail = c.show, c.environ, c.showFail, c.envFail
		st := mysql.StartLockStatus(context.Background(), h, false)
		if st.Locked || len(st.Reason) > mysql.MaxStartLockReason {
			t.Errorf("%s: locked=%v, %d bytes: %s", c.name, st.Locked, len(st.Reason), st.Reason)
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(st.Reason, w) {
				t.Errorf("%s: reason lacks %q:\n%s", c.name, w, st.Reason)
			}
		}
		if !strings.HasSuffix(st.Reason, c.want[len(c.want)-1]) {
			t.Errorf("%s: reason does not end with the way out:\n%s", c.name, st.Reason)
		}
	}
}

// TestStartLockUnitDefaultsFileRead: a unit that names its own
// --defaults-file (MySQL's generic binary layout) is locked when mysqld
// reads the lock from that file, as --print-defaults says.
func TestStartLockUnitDefaultsFileRead(t *testing.T) {
	const bin = "/usr/local/mysql/bin/mysqld"
	h, _ := unitHost(t, bin, "mysql")
	h.unit = unitShow("mysql", bin, bin+" --defaults-file=/etc/my.cnf $MYSQLD_OPTS")
	if st := mysql.StartLockStatus(context.Background(), h, false); !st.Locked || st.Reason != "" {
		t.Errorf("%+v, want locked", st)
	}
}

// TestStartLockUnitHiddenEnvFileNotLocked: an optional EnvironmentFile the
// agent's own sandbox hides is not "absent": systemd may read it.
func TestStartLockUnitHiddenEnvFileNotLocked(t *testing.T) {
	const bin = "/usr/sbin/mysqld"
	check := func(file, ignore string) {
		t.Helper()
		h, _ := unitHost(t, bin, "mysql")
		h.unit = unitShow("mysql", bin, bin+" $MYSQLD_OPTS", "EnvironmentFiles="+file+" (ignore_errors="+ignore+")")
		st := mysql.StartLockStatus(context.Background(), h, false)
		if st.Locked || !strings.Contains(st.Reason, "tidak bisa diperiksa ("+file+" tidak terlihat oleh agent") ||
			!strings.HasSuffix(st.Reason, "memeriksa `systemctl show mysql.service`") {
			t.Errorf("%s: %+v", file, st)
		}
	}
	for _, dir := range []string{"/root", "/home/x", "/run/user/0", "/var/run/user/0", "/tmp", "/var/tmp"} {
		check(dir+"/dbpanel-absent.env", "yes")
	}
	check("/root/dbpanel-absent.env", "no")
	// A link from a place the agent sees into one it does not.
	dir := t.TempDir()
	t.Cleanup(mysql.SetHiddenFromAgent([]string{filepath.Join(dir, "hidden")}))
	if err := os.Symlink(filepath.Join(dir, "hidden"), filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	check(filepath.Join(dir, "link", "mysql.env"), "yes")
}

// TestHiddenFromAgentMatchesUnit: the list of what the agent cannot see is
// what its own unit's hardening hides. A change there must change the list.
func TestHiddenFromAgentMatchesUnit(t *testing.T) {
	b, err := os.ReadFile("../../../../scripts/systemd/dbpanel-agent.service")
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	set := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok && !strings.HasPrefix(line, "#") {
			set[k] = v
		}
	}
	if set["ProtectHome"] != "yes" || set["PrivateTmp"] != "yes" {
		t.Errorf("ProtectHome=%q PrivateTmp=%q; hiddenFromAgent assumes yes and yes", set["ProtectHome"], set["PrivateTmp"])
	}
	want = []string{"/home", "/root", "/run/user", "/tmp", "/var/tmp"}
	for _, k := range []string{"InaccessiblePaths", "TemporaryFileSystem", "BindPaths", "BindReadOnlyPaths", "RootDirectory", "RootImage"} {
		if v, ok := set[k]; ok {
			t.Errorf("%s=%s hides or replaces files from the agent; teach hiddenFromAgent", k, v)
		}
	}
	if got := mysql.HiddenFromAgent(); !slices.Equal(got, want) {
		t.Errorf("hidden = %q, want %q", got, want)
	}
}
