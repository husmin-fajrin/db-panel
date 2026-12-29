package mysql_test

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/probe"
)

// scratchSystem is the real system pinned to one test instance: mysqld is
// that build's, and a run that would read the host's option files reads the
// instance's instead, so nothing of the host's MySQL is read or written.
type scratchSystem struct {
	probe.System
	mysqld, cnf string
}

func (s scratchSystem) LookPath(file string) (string, error) {
	if file == "mysqld" {
		return s.mysqld, nil
	}
	return s.System.LookPath(file)
}

func (s scratchSystem) pin(name string, args []string) (string, []string) {
	if name != "mysqld" && name != s.mysqld {
		return name, args
	}
	if len(args) > 0 && (strings.HasPrefix(args[0], "--defaults-file=") || args[0] == "--no-defaults") {
		return s.mysqld, args
	}
	return s.mysqld, append([]string{"--defaults-file=" + s.cnf}, args...)
}

func (s scratchSystem) Output(ctx context.Context, name string, args ...string) ([]byte, error) {
	name, args = s.pin(name, args)
	return s.System.Output(ctx, name, args...)
}

func (s scratchSystem) OutputCleanEnv(ctx context.Context, set []string, name string, args ...string) ([]byte, error) {
	name, args = s.pin(name, args)
	return s.System.OutputCleanEnv(ctx, set, name, args...)
}

func (s scratchSystem) OutputClean(ctx context.Context, name string, args ...string) ([]byte, error) {
	return s.OutputCleanEnv(ctx, nil, name, args...)
}

func scratch(t *testing.T, i *testmysql.Instance) scratchSystem {
	t.Helper()
	mysqld, err := exec.LookPath("mysqld")
	if err != nil {
		t.Fatal(err)
	}
	return scratchSystem{System: probe.RealSystem(), mysqld: mysqld, cnf: i.ConfigFile}
}

// tmpTestFile is the file mysqld creates and deletes in the data directory
// to learn whether its file system tells names apart by case.
const tmpTestFile = "mysqld_tmp_file_case_insensitive_test.lower-test"

// TestMysqldRunsMakeNoRootFile: the MySQL account plants a symlink under
// the test file's name in its data directory. After layout discovery, probe
// and validation the link's target was not created by root, and nothing in
// the data directory belongs to root.
func TestMysqldRunsMakeNoRootFile(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	account, err := user.Lookup("mysql")
	if err != nil {
		t.Skip("no mysql account: " + err.Error())
	}
	uid, _ := strconv.Atoi(account.Uid)
	gid, _ := strconv.Atoi(account.Gid)
	t.Setenv(testmysql.EnvUser, "mysql")
	i := testmysql.Start(t, testmysql.Options{})
	sys := scratch(t, i)
	ctx := context.Background()

	// A directory only root may write, inside the instance's own.
	dir := filepath.Join(i.Dir, "rootdir")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(i.DataDir, tmpTestFile)
	for _, c := range []struct {
		name string
		run  func() error
	}{
		{"layout", func() error {
			l, err := mysql.DiscoverLayout(ctx, sys)
			if err == nil && l.DataDir != i.DataDir {
				t.Errorf("layout datadir %q, want %q", l.DataDir, i.DataDir)
			}
			return err
		}},
		{"probe", func() error {
			res, err := probe.Collect(ctx, sys, "test")
			if res.MySQL.DataDir != i.DataDir || res.MySQL.Port != i.Port {
				t.Errorf("probe %+v, want datadir %q port %d", res.MySQL, i.DataDir, i.Port)
			}
			return err
		}},
		{"validate", func() error { return i.Host().ValidateConfig(ctx) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			target := filepath.Join(dir, c.name)
			os.Remove(link)
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			if err := os.Lchown(link, uid, gid); err != nil {
				t.Fatal(err)
			}
			if err := c.run(); err != nil {
				t.Fatal(err)
			}
			switch fi, err := os.Lstat(target); {
			case os.IsNotExist(err):
			case err != nil:
				t.Fatal(err)
			default:
				if st := fi.Sys().(*syscall.Stat_t); int(st.Uid) != uid {
					t.Errorf("the link's target was created by uid %d", st.Uid)
				}
			}
			os.Remove(link)
			err := filepath.WalkDir(i.DataDir, func(path string, _ fs.DirEntry, err error) error {
				if err != nil {
					return nil // a file the running server removed
				}
				fi, err := os.Lstat(path)
				if err == nil && fi.Sys().(*syscall.Stat_t).Uid == 0 {
					t.Errorf("%s belongs to root", path)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

// rootHelpLayout is the layout as it was read before: from mysqld --verbose
// --help run with the agent's own ids, reading the option files itself. It
// runs only against a scratch instance.
func rootHelpLayout(t *testing.T, sys scratchSystem, l mysql.Layout) mysql.Layout {
	t.Helper()
	out, err := sys.OutputCleanEnv(context.Background(), nil, "mysqld", "--verbose", "--help")
	if len(out) == 0 {
		t.Fatalf("mysqld --verbose --help: %v", err)
	}
	old := mysql.Layout{MysqldPath: l.MysqldPath, ServiceKind: l.ServiceKind, ServiceName: l.ServiceName}
	mysql.LayoutFromHelp(sys, out, &old)
	return old
}

// TestLayoutSameAsRootRun: the layout and the probe's port and data
// directory are what the run with the agent's own ids gave, for the option
// files as they are and for other spellings of them.
func TestLayoutSameAsRootRun(t *testing.T) {
	i := testmysql.Start(t, testmysql.Options{})
	sys := scratch(t, i)
	cnf, err := os.ReadFile(i.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, c := range []struct{ name, add string }{
		{"as installed", ""},
		{"relative pid file and socket", "pid-file=rel.pid\nsocket=rel.sock\n"},
		{"loose names and last value", "loose_port=3311\nloose-pid_file=" + i.Dir + "/x.pid\nport=3312\n"},
		{"basedir and spelled paths", "basedir=/usr/./\ndatadir=" + i.Dir + "//./data/\n"},
		{"another data directory, default pid file", "!include " + i.Dir + "/other.cnf\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			// A data directory and no pid file: its default moves along.
			text := string(cnf)
			if strings.Contains(c.add, "other.cnf") {
				text = strings.ReplaceAll(text, "pid-file="+i.PIDFile+"\n", "")
				if err := os.WriteFile(i.Dir+"/other.cnf", []byte("[mysqld]\ndatadir="+i.Dir+"/other\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(i.ConfigFile, []byte(text+c.add), 0o644); err != nil {
				t.Fatal(err)
			}
			defer os.WriteFile(i.ConfigFile, cnf, 0o644)
			got, err := mysql.DiscoverLayout(ctx, sys)
			if err != nil {
				t.Fatal(err)
			}
			want := rootHelpLayout(t, sys, got)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("layout\n got %+v\nwant %+v", got, want)
			}
			if want.DataDir == "" || want.Port == 0 || want.Socket == "" || want.PIDFile == "" || want.BaseDir == "" || len(want.ConfigFiles) == 0 {
				t.Errorf("the old method read too little: %+v", want)
			}
			res, err := probe.Collect(ctx, sys, "test")
			if err != nil || res.MySQL.Port != want.Port || res.MySQL.DataDir != want.DataDir {
				t.Errorf("probe %+v, %v; want port %d datadir %q", res.MySQL, err, want.Port, want.DataDir)
			}
			t.Logf("datadir %s pid %s socket %s port %d basedir %s files %q", got.DataDir, got.PIDFile, got.Socket, got.Port, got.BaseDir, got.ConfigFiles)
		})
	}
}

// TestRootOnlyOptionFile: what a root-only option file sets is still in the
// layout and the probe. A validation, which runs as the data directory's
// owner and cannot read it, is refused rather than done in part.
func TestRootOnlyOptionFile(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	i := testmysql.Start(t, testmysql.Options{})
	sys := scratch(t, i)
	ctx := context.Background()
	cnf, err := os.ReadFile(i.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	defer os.WriteFile(i.ConfigFile, cnf, 0o644)
	secret := filepath.Join(i.Dir, "secret.cnf")
	if err := os.WriteFile(secret, []byte("[mysqld]\nport=3391\ndatadir="+i.Dir+"/hidden\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(i.ConfigFile, append(cnf, "!include "+secret+"\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	l, err := mysql.DiscoverLayout(ctx, sys)
	if err != nil || l.Port != 3391 || l.DataDir != i.Dir+"/hidden" {
		t.Errorf("layout port %d datadir %q, %v", l.Port, l.DataDir, err)
	}
	res, err := probe.Collect(ctx, sys, "test")
	if err != nil || res.MySQL.Port != 3391 || res.MySQL.DataDir != i.Dir+"/hidden" {
		t.Errorf("probe %+v, %v", res.MySQL, err)
	}
	err = i.Host().ValidateConfig(ctx)
	if err == nil || !strings.Contains(err.Error(), "tidak bisa divalidasi penuh") || !strings.Contains(err.Error(), "secret.cnf") {
		t.Errorf("validate = %v", err)
	}
}
