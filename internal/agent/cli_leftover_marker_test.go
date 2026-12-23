package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// P418 (spec section 9), character for character; %s is the cause.
const wantP418 = "tanda kunci promote lama masih ada di MySQL server ini (%s); agent mencoba menggantinya setiap 30 detik. Selama itu server ini tidak dikunci lagi (mengunci dari panel dan sudo dbpanel agent lock-master ditolak). Bila ini bertahan, periksa sambungan yang memegang kunci backup atau hak dbpanel_repl (lihat log agent)"

// rigLeftoverU is a marker of the -u form (64 characters).
const rigLeftoverU = rigLockMarker + "-u"

// TestLockPathsWriteNobodyFirstCLILockMaster: lock-master over a leftover -u
// marker on a read-only master notes its candidate before dbp-nobody (R280
// I-1); when dbp-nobody cannot be written it refuses with P465 for that note,
// locking nothing; with the marker replaced on a writable master it locks as
// before.
func TestLockPathsWriteNobodyFirstCLILockMaster(t *testing.T) {
	t.Run("nobody cannot be written: P465, nothing locked", func(t *testing.T) {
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
		const uuid = "99999999888877776666555555555555"
		if want := fmt.Sprintf(wantP465, "lock-master", uuid) + "\n"; errOut != want {
			t.Errorf("stderr = %q; want %q", errOut, want)
		}
		if n, stands := r.p.ReadLeftoverNote(); !stands || strings.Join(n.UUIDs, ",") != uuid {
			t.Errorf("note = %+v (stands %v), want %s", n, stands, uuid)
		}
		if _, ok, err := r.p.ReadLock(); ok || err != nil {
			t.Errorf("a lock file stands after the refusal: %v, %v", ok, err)
		}
		r.wantFlags(t, true, true)
		r.wantMarker(t, rigLeftoverU)
	})
	t.Run("nobody written: the lock is taken as before", func(t *testing.T) {
		r := newMarkerRig(t, markerRigOpts{marker: rigLeftoverU, role: "master"})
		// The agent arms the -u marker's nonce before its GRANT (ruling R284
		// invariant A): armed now, MySQL not started since.
		putArmedCLI(t, r.dir, fmt.Sprintf("0123456789abcdef 99999999888877776666555555555555 %d", time.Now().Unix()))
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

// TestLockMasterNoteBetweenHoldsSaysReadOnly: a note (P465) or an armed
// record that cannot be read (P476) found only in lock-master's second hold
// refuses the lock file, and says that MySQL is read-only by now.
func TestLockMasterNoteBetweenHoldsSaysReadOnly(t *testing.T) {
	const head = "MySQL sudah read-only, tetapi kunci promosi gagal ditulis: "
	r := newMarkerRig(t, markerRigOpts{marker: "dbp-nobody", role: "master"})
	setVar(t, &lockMasterBetweenHolds, func() {
		if err := os.WriteFile(filepath.Join(r.dir, mysql.LeftoverNoteFile), []byte(noteTestUUID+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	code, out, errOut := runMain("lock-master", "--dir", r.dir)
	if want := head + fmt.Sprintf(wantP465, "lock-master", noteTestUUID) + "\n"; code != 1 || out != "" || errOut != want {
		t.Fatalf("lock-master = %d, %q, %q; want 1 and %q", code, out, errOut, want)
	}
	r.wantFlags(t, true, true)
	if _, ok, err := r.p.ReadLock(); ok || err != nil {
		t.Errorf("lock file %v, %v; want none", ok, err)
	}
	if err := os.Remove(filepath.Join(r.dir, mysql.LeftoverNoteFile)); err != nil {
		t.Fatal(err)
	}
	setVar(t, &lockMasterBetweenHolds, func() { putArmedCLI(t, r.dir, "bukan baris") })
	code, _, errOut = runMain("lock-master", "--dir", r.dir)
	if code != 1 || !strings.HasPrefix(errOut, head+"daftar tanda kunci promote di ") {
		t.Errorf("lock-master = %d, %q; want 1 and P476 after %q", code, errOut, head)
	}
}
