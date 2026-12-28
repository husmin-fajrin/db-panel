package mysql_test

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/probe"
)

// dirLockHost is a locked layout with the option files under
// <openDir>/etc/mysql/<sub>, root:root 0755 as a stock Ubuntu install.
func dirLockHost(t *testing.T, sub string) (h *printDefaultsHost, root, lock string) {
	t.Helper()
	root = openDir(t)
	mysqlDir := filepath.Join(root, "etc", "mysql")
	confd := filepath.Join(mysqlDir, sub)
	for _, d := range []string{filepath.Join(root, "etc"), mysqlDir, confd} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cnf := filepath.Join(mysqlDir, "my.cnf")
	l := mysql.Layout{MysqldPath: "/nonexistent/mysqld", ConfigFile: cnf, ConfigFiles: []string{cnf},
		IncludeDir: confd, DataDir: filepath.Join(root, "data")}
	lock, err := mysql.StartLockPath(l)
	if err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		cnf: "[mysqld]\nuser=nobody\n", lock: mysql.StartLockContent,
		filepath.Join(confd, "zz-dbpanel.cnf"): "# BEGIN dbpanel\n[mysqld]\ninit_file=" + lock + "\n# END dbpanel\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	h = &printDefaultsHost{Host: mysql.NewHost(l, nil, nil, probe.RealSystem(), nil)}
	h.out = "--user=nobody --init_file=" + lock
	return h, root, lock
}

// TestStartLockDirectoryMustBeRootOnly (R-115): a lock file whose directory,
// or a parent of it, another user can change does not count as locked; the
// reason names that path and the fix. A stock layout stays locked.
func TestStartLockDirectoryMustBeRootOnly(t *testing.T) {
	t.Cleanup(mysql.SetMACConfinement(func(mysql.Layout) string { return "" }))
	ctx := context.Background()
	for _, sub := range []string{"mysql.conf.d", "conf.d"} {
		h, root, lock := dirLockHost(t, sub)
		if st := mysql.StartLockStatus(ctx, h, false); !st.Locked || st.Reason != "" {
			t.Fatalf("%s, stock modes: %+v", sub, st)
		}
		etc := filepath.Join(root, "etc")
		confd := filepath.Dir(lock)
		for name, c := range map[string]struct {
			path     string
			mode     os.FileMode
			uid, gid int
		}{
			"directory world-writable": {confd, 0o777, 0, 0},
			"sticky directory":         {confd, 0o777 | os.ModeSticky, 0, 0},
			"parent group-writable":    {etc, 0o775, 0, 65534},
			"directory not root's":     {confd, 0o755, 65534, 0},
			"parent not root's":        {etc, 0o755, 65534, 0},
		} {
			if err := os.Chown(c.path, c.uid, c.gid); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(c.path, c.mode); err != nil {
				t.Fatal(err)
			}
			st := mysql.StartLockStatus(ctx, h, false)
			if st.Locked || !st.Present {
				t.Errorf("%s: %+v, want present and not locked", name, st)
			}
			for _, want := range []string{"sudo chown -h root:root '" + c.path + "'", "sudo chmod go-w '" + c.path + "'", "bisa diubah selain root", "bila dikarantina"} {
				if !strings.Contains(st.Reason, want) {
					t.Errorf("%s: reason lacks %q: %q", name, want, st.Reason)
				}
			}
			if len(st.Reason) > mysql.MaxStartLockReason {
				t.Errorf("%s: reason is %d bytes", name, len(st.Reason))
			}
			if err := os.Chown(c.path, 0, 0); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(c.path, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if st := mysql.StartLockStatus(ctx, h, false); !st.Locked {
			t.Errorf("%s, put back: %+v", sub, st)
		}
	}
}

// TestStockOptionDirectoriesTrusted (R-115): this machine's own Ubuntu
// directories pass the check.
func TestStockOptionDirectoriesTrusted(t *testing.T) {
	for _, dir := range []string{"/etc/mysql", "/etc/mysql/mysql.conf.d", "/etc/mysql/conf.d"} {
		if _, err := os.Stat(dir); err != nil {
			t.Logf("%s: %v", dir, err)
			continue
		}
		if bad, err := mysql.LockDirProblem(dir); bad != "" || err != nil {
			t.Errorf("%s: %q, %v", dir, bad, err)
		}
	}
}

// TestStartLockDirectoryLongPathKeepsTheFix (R-115): a path too long to be
// said twice still comes with both commands, within the reason's bound.
func TestStartLockDirectoryLongPathKeepsTheFix(t *testing.T) {
	t.Cleanup(mysql.SetMACConfinement(func(mysql.Layout) string { return "" }))
	h, _, lock := dirLockHost(t, strings.Repeat("panjang-", 6)+"conf.d")
	if err := os.Chmod(filepath.Dir(lock), 0o777); err != nil {
		t.Fatal(err)
	}
	st := mysql.StartLockStatus(context.Background(), h, false)
	if st.Locked || len(st.Reason) > mysql.MaxStartLockReason || !strings.Contains(st.Reason, "sudo chown -h root:root") ||
		!strings.Contains(st.Reason, "sudo chmod go-w") || !strings.Contains(st.Reason, filepath.Dir(lock)) {
		t.Errorf("%d bytes: %+v", len(st.Reason), st)
	}
}

// TestTrustHarnessDirOnlyInTestHarness: TrustHarnessDir exempts a directory
// from the start lock's owner check, so nothing but testmysql may call it.
func TestTrustHarnessDirOnlyInTestHarness(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..")
	callers := 0
	for _, top := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, top), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
				return err
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			n := strings.Count(string(b), "TrustHarnessDir(")
			switch {
			case n == 0 || filepath.Base(path) == "startlock_dir_test.go":
			case filepath.Base(path) == "startlock.go":
				n-- // its declaration
				if n != 0 {
					t.Errorf("%s calls TrustHarnessDir", path)
				}
			case filepath.Base(filepath.Dir(path)) == "testmysql":
				callers += n
			default:
				t.Errorf("%s calls TrustHarnessDir: only testmysql may", path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if callers == 0 {
		t.Error("no caller found in testmysql: the scan is not looking where it should")
	}
}
