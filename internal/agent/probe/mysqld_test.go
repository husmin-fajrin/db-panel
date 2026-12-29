package probe

import (
	"context"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
)

const printedHead = "/usr/sbin/mysqld would have been started with the following arguments:\n"

// TestHelpArgs: of what the option files set, the help run is given only the
// values the agent reads, the last one of each, spelled as mysqld takes them;
// nothing else reaches its command line.
func TestHelpArgs(t *testing.T) {
	got, err := helpArgs([]byte(printedHead + "--datadir=/a --report-password=rahasia --port=3306 --loose_pid_file=rel.pid " +
		"--datadir=/srv/data dua --skip-port=1 --socket=/run/x.sock --basedir=/opt/m --log-error=/l --loose-port=3399 \n"))
	want := []string{"--no-defaults", "--verbose", "--help",
		"--datadir=/srv/data dua", "--port=3399", "--pid-file=rel.pid", "--socket=/run/x.sock", "--basedir=/opt/m"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("helpArgs = %q, %v\nwant %q", got, err, want)
	}
	if got, err := helpArgs([]byte(printedHead + "\n")); err != nil || !slices.Equal(got, []string{"--no-defaults", "--verbose", "--help"}) {
		t.Errorf("nothing set: %q, %v", got, err)
	}
	if _, err := helpArgs([]byte("rahasia\nx")); err == nil || strings.Contains(err.Error(), "rahasia") {
		t.Errorf("unknown output: err %v", err)
	}
}

// TestMysqldHelpIDs: run by root, the help run gets a uid and gid no account
// has, never the same as root's or mysql's, without supplementary groups.
func TestMysqldHelpIDs(t *testing.T) {
	for range 50 {
		c, err := spareCredential()
		if err != nil {
			t.Fatal(err)
		}
		if c.Uid < firstSpareID || c.Uid > lastSpareID || c.Gid != c.Uid || len(c.Groups) != 0 || c.NoSetGroups {
			t.Fatalf("spareCredential = %+v", c)
		}
	}
}

// TestOutputAsNeverRoot: run by root, the real System refuses a run without
// ids or with root's, and gives a run exactly the ids it was handed.
func TestOutputAsNeverRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	for _, c := range []*syscall.Credential{nil, {Uid: 0, Gid: 5}, {Uid: 5, Gid: 0}} {
		if _, _, err := RealSystem().OutputAs(context.Background(), c, nil, "true"); err == nil {
			t.Errorf("%+v: ran", c)
		}
	}
	out, _, err := RealSystem().OutputAs(context.Background(), &syscall.Credential{Uid: 61200, Gid: 61201}, nil, "id")
	if err != nil || strings.TrimSpace(string(out)) != "uid=61200 gid=61201 groups=61201" {
		t.Errorf("id = %q, %v", out, err)
	}
}

type helpSystem struct {
	*fakeSystem
	printErr error
}

func (s helpSystem) OutputCleanEnv(ctx context.Context, set []string, name string, args ...string) ([]byte, error) {
	if s.printErr != nil {
		return nil, s.printErr
	}
	return s.fakeSystem.OutputCleanEnv(ctx, set, name, args...)
}

// TestMysqldHelpNoFallback: when the option files cannot be read, or the
// run without root's ids gives nothing, that is an error: nothing else is
// run.
func TestMysqldHelpNoFallback(t *testing.T) {
	sys := &fakeSystem{}
	if _, err := MysqldHelp(context.Background(), helpSystem{sys, os.ErrPermission}, "mysqld", nil); err == nil || len(sys.clean) != 0 || len(sys.plain) != 0 {
		t.Errorf("print-defaults failed: err %v, ran %q %q", err, sys.clean, sys.plain)
	}
	if _, err := MysqldHelp(context.Background(), sys, "mysqld", nil); err == nil || len(sys.clean) != 1 || len(sys.plain) != 0 {
		t.Errorf("help failed: err %v, ran %q %q", err, sys.clean, sys.plain)
	}
	if os.Geteuid() == 0 && (len(sys.creds) != 1 || sys.creds[0] == nil || sys.creds[0].Uid == 0) {
		t.Errorf("ids %+v", sys.creds)
	}
}
