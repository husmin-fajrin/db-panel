package agent

import (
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
	code, out, errOut := runRoot("ya\n", "unlock-master", "--dir", r.dir)
	t.Logf("unlock-master = %d, out %q, err %q", code, out, errOut)
	if code != 0 {
		t.Fatalf("unlock-master = %d, %q, %q; want 0", code, out, errOut)
	}
	r.wantFlags(t, false, false)
	r.wantMarker(t, "dbp-nobody")
	if strings.Contains(errOut, "Perhatian: tanda kunci promote") {
		t.Logf("marker warning present: %s", errOut)
	}
}
