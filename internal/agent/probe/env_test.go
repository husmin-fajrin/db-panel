package probe

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// TestCleanEnv: the MySQL client variables of the agent's environment are
// gone, the login file reads as empty, a set value wins (also over the
// login file and a MySQL variable), and everything else is kept.
func TestCleanEnv(t *testing.T) {
	base := []string{
		"PATH=/usr/sbin:/usr/bin",
		"MYSQL_PWD=rahasia",
		"MYSQL_HOST=10.0.0.9",
		"MYSQL_HOME=/srv/lain",
		"LIBMYSQL_PLUGIN_DIR=/tmp/plugins",
		"LIBMYSQL_ENABLE_CLEARTEXT_PLUGIN=1",
		"MYSQL_TEST_LOGIN_FILE=/root/.mylogin.cnf",
		"HOME=/root",
		"LANG=C.UTF-8",
	}
	got := CleanEnv(base)
	want := []string{"PATH=/usr/sbin:/usr/bin", "HOME=/root", "LANG=C.UTF-8", "MYSQL_TEST_LOGIN_FILE=/dev/null"}
	if !slices.Equal(got, want) {
		t.Errorf("CleanEnv(base) = %q, want %q", got, want)
	}

	got = CleanEnv(base, "HOME=/nonexistent", "TZ=UTC", "TZ=Asia/Jakarta", "MYSQL_UNIX_PORT=/run/x.sock")
	want = []string{"PATH=/usr/sbin:/usr/bin", "HOME=/nonexistent", "LANG=C.UTF-8", "MYSQL_TEST_LOGIN_FILE=/dev/null", "TZ=Asia/Jakarta", "MYSQL_UNIX_PORT=/run/x.sock"}
	if !slices.Equal(got, want) {
		t.Errorf("CleanEnv(base, set...) = %q, want %q", got, want)
	}

	got = CleanEnv(nil, "MYSQL_TEST_LOGIN_FILE=/etc/login.cnf")
	if !slices.Equal(got, []string{"MYSQL_TEST_LOGIN_FILE=/etc/login.cnf"}) {
		t.Errorf("set login file: %q", got)
	}
	if base[1] != "MYSQL_PWD=rahasia" {
		t.Error("CleanEnv changed its base")
	}
}

// TestVerboseHelpClean: probe's mysqld --verbose --help runs in the clean
// environment (System.OutputAs), not the agent's.
func TestVerboseHelpClean(t *testing.T) {
	sys := ubuntuSystem(t)
	if _, err := Collect(context.Background(), sys, "1"); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(sys.clean, "mysqld --verbose --help") {
		t.Errorf("clean runs %q, want mysqld --verbose --help among them", sys.clean)
	}
	for _, c := range sys.plain {
		if c == "mysqld --verbose --help" {
			t.Error("mysqld --verbose --help ran with the agent's environment")
		}
	}
}

// TestRealOutputClean: the real System's OutputCleanEnv hands the program
// the clean environment.
func TestRealOutputClean(t *testing.T) {
	t.Setenv("MYSQL_PWD", "rahasia")
	t.Setenv("LIBMYSQL_PLUGIN_DIR", "/tmp/plugins")
	t.Setenv("DBPANEL_PROBE_KEEP", "ya")
	out, err := RealSystem().OutputCleanEnv(context.Background(), nil, "env")
	if err != nil {
		t.Fatal(err)
	}
	env := strings.Split(strings.TrimSpace(string(out)), "\n")
	for _, bad := range []string{"MYSQL_PWD=", "LIBMYSQL_PLUGIN_DIR="} {
		if slices.ContainsFunc(env, func(l string) bool { return strings.HasPrefix(l, bad) }) {
			t.Errorf("%s reached the program", bad)
		}
	}
	if !slices.Contains(env, "MYSQL_TEST_LOGIN_FILE=/dev/null") || !slices.Contains(env, "DBPANEL_PROBE_KEEP=ya") {
		t.Errorf("MYSQL_TEST_LOGIN_FILE=/dev/null or DBPANEL_PROBE_KEEP=ya missing")
	}
}
