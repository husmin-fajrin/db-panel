package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/config"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// markerStepRig stubs the marker step of set-role: it records each call with
// the role pinned at that time (the step runs before the role changes).
type markerStepRig struct {
	calls     int
	roleAtRun string
	err       error
}

func newMarkerStepRig(t *testing.T, dir string) *markerStepRig {
	t.Helper()
	r := &markerStepRig{}
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return noMysqldHost(t.TempDir()), nil })
	setVar(t, &cliMySQLHost, func(string) (mysql.Host, error) { return lazyHost{}, nil })
	setVar(t, &resetMarkerStep, func(context.Context, mysql.Host, *mysql.Pins, string) error {
		r.calls++
		r.roleAtRun = pinnedRole(t, dir)
		return r.err
	})
	return r
}

// TestSetRoleMasterRunsMarkerStep: every set-role master, from every source
// role, makes the marker step before the role changes (dbp-nobody, or no
// replication account), as set-role away from quarantined does; no other
// target role does for a role that is not quarantined.
func TestSetRoleMasterRunsMarkerStep(t *testing.T) {
	for _, c := range []struct {
		was, to string
		want    int
	}{
		{"replica", "master", 1}, {"unassigned", "master", 1}, {"master", "master", 1}, {"quarantined", "master", 1},
		{"replica", "unassigned", 0}, {"master", "replica", 0}, {"replica", "quarantined", 0},
	} {
		t.Run(c.was+" to "+c.to, func(t *testing.T) {
			dir := roleDir(t, c.was)
			r := newMarkerStepRig(t, dir)
			code, out, errOut := runSetRole("ya\n", "set-role", c.to, "--dir", dir)
			if code != 0 || pinnedRole(t, dir) != c.to {
				t.Fatalf("code %d, role %q, stdout %q, stderr %q", code, pinnedRole(t, dir), out, errOut)
			}
			if r.calls != c.want {
				t.Fatalf("marker step ran %d times, want %d", r.calls, c.want)
			}
			if c.want == 1 && r.roleAtRun != c.was {
				t.Errorf("marker step ran with role %q pinned, want %q (before the change)", r.roleAtRun, c.was)
			}
			if strings.Contains(errOut, "tanda kunci promote") {
				t.Errorf("stderr %q after a step that worked", errOut)
			}
			if _, err := os.Stat(filepath.Join(dir, mysql.LoadMarkerPendingFile)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("record left after a step that worked: %v", err)
			}
		})
	}
}

// TestSetRoleMasterMarkerFailureSameAsQuarantined: when the step fails the
// record is written first (a set-role record), the role still changes and P343
// is printed, whatever the source role; a record that cannot be written
// keeps the role and prints P344.
func TestSetRoleMasterMarkerFailureSameAsQuarantined(t *testing.T) {
	for _, was := range []string{"replica", "unassigned", "master", "quarantined"} {
		t.Run(was+": step fails", func(t *testing.T) {
			dir := roleDir(t, was)
			r := newMarkerStepRig(t, dir)
			r.err = errors.New("tidak ada akun admin (test)")
			code, out, errOut := runSetRole("ya\n", "set-role", "master", "--dir", dir)
			if code != 0 || pinnedRole(t, dir) != "master" {
				t.Fatalf("code %d, role %q, stdout %q, stderr %q", code, pinnedRole(t, dir), out, errOut)
			}
			for _, want := range []string{"Peran sudah diubah, tetapi tanda kunci promote di MySQL server ini tidak bisa diperiksa atau diganti dengan dbp-nobody",
				"tidak ada akun admin (test)"} {
				if !strings.Contains(errOut, want) {
					t.Errorf("stderr lacks %q: %q", want, errOut)
				}
			}
			p, err := mysql.LoadPins(dir)
			if err != nil {
				t.Fatal(err)
			}
			if gen, pending, err := p.LoadMarkerPending(); !pending || err != nil || !mysql.IsRoleMarkerRecord(gen) {
				t.Errorf("record %q pending %v err %v; want a set-role record", gen, pending, err)
			}
		})
		t.Run(was+": record cannot be written", func(t *testing.T) {
			dir := roleDir(t, was)
			r := newMarkerStepRig(t, dir)
			r.err = errors.New("tidak ada akun admin (test)")
			if err := os.Mkdir(filepath.Join(dir, mysql.LoadMarkerPendingFile), 0o755); err != nil {
				t.Fatal(err)
			}
			code, _, errOut := runSetRole("ya\n", "set-role", "master", "--dir", dir)
			if code != 1 || pinnedRole(t, dir) != was || !strings.Contains(errOut, "Peran tidak diubah: catatan pemeriksaan tanda kunci promote tidak bisa ditulis") {
				t.Errorf("code %d, role %q, stderr %q; want 1, %s and P344", code, pinnedRole(t, dir), errOut, was)
			}
		})
	}
}

// TestSetRoleMasterKeepsLockMarker: a promote lock that stands on a server
// that is not being left from quarantine is the agent's, with its marker: the
// step does not replace that marker with dbp-nobody (the lock comes back with
// the master pin and is guarded again).
func TestSetRoleMasterKeepsLockMarker(t *testing.T) {
	for _, was := range []string{"replica", "unassigned", "master"} {
		t.Run(was, func(t *testing.T) {
			dir := roleDir(t, was)
			r := newMarkerStepRig(t, dir)
			p, err := mysql.LoadPins(dir)
			if err != nil {
				t.Fatal(err)
			}
			if err := p.WriteLock(mysql.PromoteLock{Candidate: "10.0.0.9:3306", Deadline: time.Now().Add(time.Hour)}); err != nil {
				t.Fatal(err)
			}
			code, out, errOut := runSetRole("ya\n", "set-role", "master", "--dir", dir)
			if code != 0 || pinnedRole(t, dir) != "master" {
				t.Fatalf("code %d, role %q, stdout %q, stderr %q", code, pinnedRole(t, dir), out, errOut)
			}
			if r.calls != 0 {
				t.Errorf("marker step ran %d times beside a standing lock, want 0", r.calls)
			}
		})
	}
}

// TestSetRoleMasterNoMysqldNoStep: a server with no MySQL installed has no
// marker: no step, no warning, as for set-role away from quarantined.
func TestSetRoleMasterNoMysqldNoStep(t *testing.T) {
	dir := roleDir(t, "replica")
	r := newMarkerStepRig(t, dir)
	setVar(t, &cliMySQLHost, func(string) (mysql.Host, error) { return nil, mysql.ErrNoMysqld })
	code, out, errOut := runSetRole("ya\n", "set-role", "master", "--dir", dir)
	if code != 0 || pinnedRole(t, dir) != "master" || r.calls != 0 || strings.Contains(errOut, "tanda kunci promote") {
		t.Errorf("code %d, role %q, steps %d, stdout %q, stderr %q", code, pinnedRole(t, dir), r.calls, out, errOut)
	}
}
