package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestUnlockMasterOpensWithUnreadableMarker: P450's exit. A read-only master
// with no lock file whose marker is unreadable (two marker grants, as the S3
// case leaves) is opened by "sudo dbpanel agent unlock-master" as typed, and
// its marker ends dbp-nobody.
func TestUnlockMasterOpensWithUnreadableMarker(t *testing.T) {
	r := newMarkerRig(t, markerRigOpts{marker: rigLeftoverU, role: "master"})
	rigExec(t, r.db, "GRANT SELECT ON `dbp-99999999888877776666555555555555-fedcba9876543210-6553f100`.* TO "+rigAccount(t, r.db))
	rigExec(t, r.db, "SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON")
	r.wantFlags(t, true, true)
	// The order is the point (spec 6.4 CLI item 3): dbp-nobody is written
	// while MySQL is still read-only; the writes open only after it.
	var atNobody bool
	setVar(t, &unlockStepHook, func(point string) bool {
		if point == "after-nobody" {
			atNobody = true
			r.wantFlags(t, true, true)
			r.wantMarker(t, "dbp-nobody")
		}
		return false
	})
	code, out, errOut := runRoot("ya\n", "unlock-master", "--dir", r.dir)
	if code != 0 {
		t.Fatalf("unlock-master = %d, %q, %q; want 0", code, out, errOut)
	}
	if !atNobody {
		t.Errorf("the opening did not pass the point after dbp-nobody was written")
	}
	r.wantFlags(t, false, false)
	r.wantMarker(t, "dbp-nobody")
	if strings.Contains(errOut, "Perhatian: tanda kunci promote") {
		t.Errorf("marker warning present: %s", errOut)
	}
}

// TestUnlockMasterUnreadableMarkerNobodyFailsOpensNothing (the carry of Task
// 10): with no lock file and a marker that cannot be read, when dbp-nobody
// cannot be written nothing is opened: P413 then P417, and only the typed
// last resort opens.
func TestUnlockMasterUnreadableMarkerNobodyFailsOpensNothing(t *testing.T) {
	r := newMarkerRig(t, markerRigOpts{marker: rigLeftoverU, role: "master"})
	rigExec(t, r.db, "GRANT SELECT ON `dbp-99999999888877776666555555555555-fedcba9876543210-6553f100`.* TO "+rigAccount(t, r.db))
	rigExec(t, r.db, "SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON")
	// The lift the write needs cannot be had: its lock file is in a directory
	// that is a file.
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	setVar(t, &cliLiftLock, filepath.Join(blocker, "lift.lock"))
	var opened bool
	setVar(t, &unlockAfterOpen, func() { opened = true })
	code, out, errOut := runRoot("\n", "unlock-master", "--dir", r.dir)
	if code != 1 || opened || !strings.Contains(errOut, "jadi server ini tidak dibuka") || !strings.Contains(out, "JALAN TERAKHIR: buka paksa.") {
		t.Fatalf("unlock-master = %d, %q, %q; want 1, P413 and P417, nothing opened", code, out, errOut)
	}
	r.wantFlags(t, true, true)
	// --ya never offers the last resort.
	code, out, errOut = runRoot("", "unlock-master", "--ya", "--dir", r.dir)
	if code != 1 || opened || strings.Contains(out, "JALAN TERAKHIR") || !strings.Contains(errOut, "jadi server ini tidak dibuka") {
		t.Fatalf("unlock-master --ya = %d, %q, %q; want 1, P413 and no last resort", code, out, errOut)
	}
	r.wantFlags(t, true, true)
	// The typed last resort opens, without dbp-nobody, and says so.
	code, out, errOut = runRoot("buka paksa\n", "unlock-master", "--dir", r.dir)
	if code != 0 || !opened || !strings.HasSuffix(out, unlockC7+"\n") || !strings.Contains(errOut, "Perhatian") {
		t.Fatalf("unlock-master, buka paksa = %d, %q, %q; want 0", code, out, errOut)
	}
	r.wantFlags(t, false, false)
}
