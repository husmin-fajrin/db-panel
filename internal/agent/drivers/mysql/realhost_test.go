//go:build linux

package mysql_test

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/probe"
)

// recordCommands collects the child processes the agent builds until the
// test ends.
func recordCommands(t *testing.T) *[]*exec.Cmd {
	t.Helper()
	var cmds []*exec.Cmd
	t.Cleanup(mysql.SetCommandHook(func(c *exec.Cmd) { cmds = append(cmds, c) }))
	return &cmds
}

// wantPdeathsig fails unless every command in cmds (at least one) gets
// SIGTERM when the agent dies, so a dump pipeline or an apt run does not
// outlive an agent restart (Plan 2 residual 4).
func wantPdeathsig(t *testing.T, cmds []*exec.Cmd) {
	t.Helper()
	if len(cmds) == 0 {
		t.Fatal("no command was built through the hook")
	}
	for _, c := range cmds {
		if c.SysProcAttr == nil || c.SysProcAttr.Pdeathsig != syscall.SIGTERM {
			t.Errorf("%v: SysProcAttr = %+v, want Pdeathsig SIGTERM", c.Args, c.SysProcAttr)
		}
	}
}

func TestExecSetsPdeathsig(t *testing.T) {
	cmds := recordCommands(t)
	h := mysql.NewHost(mysql.Layout{}, nil, nil, probe.RealSystem(), nil)
	if err := h.Exec(context.Background(), nil, io.Discard, "true"); err != nil {
		t.Fatal(err)
	}
	wantPdeathsig(t, *cmds)
}

func TestInstallRunSetsPdeathsig(t *testing.T) {
	cmds := recordCommands(t)
	ins := mysql.NewRealInstaller(probe.RealSystem(), nil)
	if err := ins.Run(context.Background(), nil, nil, func(string) {}, "true"); err != nil {
		t.Fatal(err)
	}
	wantPdeathsig(t, *cmds)
}

// TestExecEnvAsClean: every program the host runs (Exec, ExecEnv,
// ExecEnvAs, as root or as an account) gets the clean environment: no
// MYSQL_* or LIBMYSQL_* of the agent's, the login file /dev/null, and the
// caller's own values on top.
func TestExecEnvAsClean(t *testing.T) {
	for _, kv := range [][2]string{
		{"MYSQL_PWD", "rahasia"}, {"MYSQL_HOST", "10.0.0.9"}, {"MYSQL_HOME", "/srv/lain"},
		{"LIBMYSQL_PLUGIN_DIR", "/tmp/plugins"}, {"MYSQL_TEST_LOGIN_FILE", "/root/.mylogin.cnf"},
		{"DBPANEL_KEEP", "ya"},
	} {
		t.Setenv(kv[0], kv[1])
	}
	h := mysql.NewHost(mysql.Layout{}, nil, nil, probe.RealSystem(), nil)
	ctx := context.Background()
	runs := map[string]func(io.Writer) error{
		"Exec":    func(w io.Writer) error { return h.Exec(ctx, nil, w, "env") },
		"ExecEnv": func(w io.Writer) error { return h.ExecEnv(ctx, []string{"HOME=/nonexistent"}, nil, w, "env") },
		"ExecEnvAs set": func(w io.Writer) error {
			return h.ExecEnvAs(ctx, nil, []string{"HOME=/nonexistent", "MYSQL_UNIX_PORT=/run/x.sock"}, nil, w, "env")
		},
	}
	if os.Geteuid() == 0 {
		runs["ExecEnvAs cred"] = func(w io.Writer) error {
			return h.ExecEnvAs(ctx, &syscall.Credential{Uid: 65534, Gid: 65534}, []string{"HOME=/nonexistent"}, nil, w, "env")
		}
	}
	for name, run := range runs {
		var out bytes.Buffer
		if err := run(&out); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		env := strings.Split(strings.TrimSpace(out.String()), "\n")
		for _, e := range env {
			k, _, _ := strings.Cut(e, "=")
			if (strings.HasPrefix(k, "MYSQL_") || strings.HasPrefix(k, "LIBMYSQL_")) && e != "MYSQL_TEST_LOGIN_FILE=/dev/null" && e != "MYSQL_UNIX_PORT=/run/x.sock" {
				t.Errorf("%s: %s reached the program", name, e)
			}
		}
		if !slices.Contains(env, "MYSQL_TEST_LOGIN_FILE=/dev/null") || !slices.Contains(env, "DBPANEL_KEEP=ya") {
			t.Errorf("%s: MYSQL_TEST_LOGIN_FILE=/dev/null or DBPANEL_KEEP=ya missing", name)
		}
		if name != "Exec" && !slices.Contains(env, "HOME=/nonexistent") {
			t.Errorf("%s: the caller's HOME is missing", name)
		}
		if name == "ExecEnvAs set" && !slices.Contains(env, "MYSQL_UNIX_PORT=/run/x.sock") {
			t.Errorf("%s: a MySQL variable the caller sets is missing", name)
		}
	}
}
