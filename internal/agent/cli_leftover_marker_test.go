package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// P418 (spec section 9), character for character; %s is the cause.
const wantP418 = "tanda kunci promote lama masih ada di MySQL server ini (%s); agent mencoba menggantinya setiap 30 detik. Selama itu server ini tidak dikunci lagi (mengunci dari panel dan sudo dbpanel agent lock-master ditolak). Bila ini bertahan, periksa sambungan yang memegang kunci backup atau hak dbpanel_repl (lihat log agent)"

// rigLeftoverU is a marker of the -u form (64 characters).
const rigLeftoverU = rigLockMarker + "-u"

// TestLockPathsWriteNobodyFirstCLILockMaster: lock-master over a leftover -u
// marker writes dbp-nobody before it locks and refuses with P418, locking
// nothing, when it cannot; with the marker replaced it locks as before.
func TestLockPathsWriteNobodyFirstCLILockMaster(t *testing.T) {
	t.Run("nobody cannot be written: P418, nothing locked", func(t *testing.T) {
		r := newMarkerRig(t, markerRigOpts{marker: rigLeftoverU, role: "master", flagsOn: true})
		// The lift nobody needs cannot be had: its lock file is in a
		// directory that is a file.
		blocker := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(blocker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		setVar(t, &cliLiftLock, filepath.Join(blocker, "lift.lock"))
		code, out, errOut := runMain("lock-master", "--dir", r.dir)
		if code != 1 || out != "" {
			t.Fatalf("lock-master = %d, %q, %q; want 1 and no output", code, out, errOut)
		}
		cause := between(errOut, "tanda kunci promote lama masih ada di MySQL server ini (", "); agent mencoba")
		if want := fmt.Sprintf(wantP418, cause) + "\n"; errOut != want {
			t.Errorf("stderr = %q; want %q", errOut, want)
		}
		if cause == "" {
			t.Errorf("P418 names no cause: %q", errOut)
		}
		if _, ok, err := r.p.ReadLock(); ok || err != nil {
			t.Errorf("a lock file stands after the refusal: %v, %v", ok, err)
		}
		r.wantFlags(t, true, true)
		r.wantMarker(t, rigLeftoverU)
	})
	t.Run("nobody written: the lock is taken as before", func(t *testing.T) {
		r := newMarkerRig(t, markerRigOpts{marker: rigLeftoverU, role: "master"})
		code, out, errOut := runMain("lock-master", "--dir", r.dir)
		if code != 0 || !strings.Contains(out, "dikunci (super_read_only") || errOut != "" {
			t.Fatalf("lock-master = %d, %q, %q; want 0", code, out, errOut)
		}
		r.wantMarker(t, "dbp-nobody")
		r.wantFlags(t, true, true)
		if l, ok, err := r.p.ReadLock(); err != nil || !ok || l.Candidate != mysql.CLILockCandidate {
			t.Errorf("lock = %+v, %v, %v; want the lock-master lock", l, ok, err)
		}
	})
}
