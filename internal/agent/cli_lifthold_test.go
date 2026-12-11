package agent

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// textP355 is the cause a root command prints when the lift lock is held by
// another holder: an agent job or another dbpanel agent command. It names no
// action: the agent job's text (T12) names a panel button, which does
// nothing for a root command, and a holder that may be the agent itself.
const textP355 = "kunci baca-saja server ini sedang dibuka pekerjaan atau perintah lain"

// TestCLILiftCauseMapsHeldByCommand (M2): the agent job's lift-lock text is
// replaced with P355 in root's command texts, also when wrapped; other
// errors pass unchanged.
func TestCLILiftCauseMapsHeldByCommand(t *testing.T) {
	for _, err := range []error{mysql.ErrLiftHeldByCommand, fmt.Errorf("tulis tanda: %w", mysql.ErrLiftHeldByCommand),
		errors.Join(mysql.ErrLiftHeldByCommand, errors.New("lain"))} {
		if got := cliLiftCause(err); got.Error() != textP355 {
			t.Errorf("cliLiftCause(%q) = %q; want P355", err, got)
		}
	}
	other := errors.New("boom")
	if got := cliLiftCause(other); got != other {
		t.Errorf("cliLiftCause(other) = %v; want it unchanged", got)
	}
}

// TestSetRoleP343LiftHeldNamesNoPanelButton (M2, C7b-m4): set-role away
// from quarantined whose marker step finds the lift lock held says P343 with
// P355 as its cause, never the agent job's "Ulangi dari tahap ini".
func TestSetRoleP343LiftHeldNamesNoPanelButton(t *testing.T) {
	setVar(t, &cliMySQLHost, func(string) (mysql.Host, error) { return noMysqldHost(t.TempDir()), nil })
	setVar(t, &resetMarkerStep, func(context.Context, mysql.Host, *mysql.Pins, string) error {
		return mysql.ErrLiftHeldByCommand
	})
	dir := roleDir(t, "quarantined")
	code, _, errOut := runSetRole("", "set-role", "replica", "--ya", "--dir", dir)
	want := fmt.Sprintf(setRoleMarkerKept, textP355) + "\n"
	if code != 0 || errOut != want || strings.Contains(errOut, "Ulangi dari tahap ini") {
		t.Errorf("set-role = %d, stderr %q; want 0 and %q", code, errOut, want)
	}
	if got := pinnedRole(t, dir); got != "replica" {
		t.Errorf("role %q, want replica", got)
	}
}

// holdLiftLock takes the flock of the lift lock file at path (created as
// the agent creates it: 0700 directory, 0600 file) until the test ends.
func holdLiftLock(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
}

// TestLockMasterLiftHeldP317NamesNoPanelButton (M2, C7b-m4): lock-master on
// a master whose lock marker needs a lift while another holder keeps the
// lift lock (real gate, real mysqld): the lock is taken, and P317 carries
// P355 as its cause, never "Ulangi dari tahap ini". unlock-master's marker
// step (P316) is said the same way.
func TestLockMasterLiftHeldP317NamesNoPanelButton(t *testing.T) {
	r := newMarkerRig(t, markerRigOpts{marker: rigLockMarker, role: "master", flagsOn: true})
	holdLiftLock(t, r.lift)
	code, out, errOut := runMain("lock-master", "--dir", r.dir)
	want := fmt.Sprintf(wantP317, textP355) + "\n"
	if code != 0 || out != lockDoneMaster+"\n" || errOut != want {
		t.Errorf("lock-master = %d, stdout %q, stderr %q; want 0 and %q", code, out, errOut, want)
	}
	r.wantMarker(t, rigLockMarker)
	setVar(t, &unlockMarkerStep, func(context.Context, *sql.DB, *mysql.Pins, string) error {
		return mysql.ErrLiftHeldByCommand
	})
	code, _, errOut = runRoot("", "unlock-master", "--dir", r.dir)
	if want := fmt.Sprintf(wantP316, textP355) + "\n"; code != 0 || errOut != want {
		t.Errorf("unlock-master = %d, stderr %q; want 0 and %q", code, errOut, want)
	}
}
