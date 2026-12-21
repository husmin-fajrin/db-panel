package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// unlock-master under the note of fix round 1 (ruling R280): a lock file
// beside the note (a candidate's or lock-master's) shows P404 for every
// noted server_uuid as well, asks, and clears the note only after the
// opening; --ya is refused under the note for every kind; the note holds a
// list and only what root was shown is removed.

const noteOtherUUID = "1111111122223333444455555555555f"

// p404Beside is P404 for the noted server_uuid(s) when a lock file stands
// beside the note.
func p404Beside(uuids string, master bool) string {
	if master {
		return wantP404Text(uuids, wantP404LeaseLost, "tidak ada", "tidak ada")
	}
	return wantP404NonMasterText(uuids, wantP404LeaseLost, "tidak ada", "tidak ada")
}

// Two noted server_uuids are named together, in P404 and P463.
func TestUnlockNoteTwoUUIDsNamedTogether(t *testing.T) {
	r := newUnlockRig(t, "master", mysql.PromoteLock{})
	putNote(t, r, noteTestUUID+"\n"+noteOtherUUID+"\n")
	both := noteTestUUID + ", " + noteOtherUUID
	code, out, errOut := r.run("ya\n")
	want := p404Note(both) + "\n" + fmt.Sprintf(wantP463, both)
	if code != 0 || !strings.HasPrefix(out, want) || errOut != "" || !r.fs.opened || noteStands(t, r) {
		t.Errorf("code %d, stdout %q, stderr %q, opened %v, note %v", code, out, errOut, r.fs.opened, noteStands(t, r))
	}
}

// A server_uuid added to the note while root read the question is not
// removed with the ones root was shown: P464, and it stays.
func TestUnlockNoteKeepsUUIDAddedMeanwhile(t *testing.T) {
	r := newUnlockRig(t, "master", mysql.PromoteLock{})
	putNote(t, r, noteTestUUID+"\n")
	r.fs.probe = func(call string) {
		if call == "OpenWrites" {
			putNote(t, r, noteTestUUID+"\n"+noteOtherUUID+"\n")
		}
	}
	code, _, errOut := r.run("ya\n")
	if code != 1 || !strings.Contains(errOut, "MySQL server ini sudah bisa ditulis, tetapi catatan kandidat promote di server ini tidak bisa dihapus (") ||
		!strings.Contains(errOut, noteOtherUUID) {
		t.Errorf("code %d, stderr %q; want 1 and P464 naming the added server_uuid", code, errOut)
	}
	n, stands := r.p.ReadLeftoverNote()
	if !stands || n.Err != nil || strings.Join(n.UUIDs, ",") != noteOtherUUID {
		t.Errorf("note = %+v, %v; want only the added server_uuid", n, stands)
	}
}

// A candidate's lock beside the note on a master: P404 for the noted
// candidate, then the lock's own question; ya opens and clears the note,
// anything else keeps everything, and --ya is refused.
func TestUnlockCandidateLockBesideNote(t *testing.T) {
	t.Run("ya", func(t *testing.T) {
		l := claimRuleLock()
		r := newUnlockRig(t, "master", l)
		putNote(t, r, noteTestUUID+"\n")
		code, out, errOut := r.run("ya\n")
		want := p404Beside(noteTestUUID, true) + "\n" + askC9(l) + unlockC7 + "\n"
		if code != 0 || out != want || errOut != "" {
			t.Fatalf("code %d, stdout %q, stderr %q; want 0 and %q", code, out, errOut, want)
		}
		if !r.fs.opened || noteStands(t, r) {
			t.Errorf("opened %v, note %v; want opened and the note gone", r.fs.opened, noteStands(t, r))
		}
	})
	t.Run("other answer", func(t *testing.T) {
		l := claimRuleLock()
		r := newUnlockRig(t, "master", l)
		putNote(t, r, noteTestUUID+"\n")
		code, _, _ := r.run("tidak\n")
		if _, ok := r.lock(); code != 1 || r.fs.opened || !noteStands(t, r) || !ok {
			t.Errorf("code %d, opened %v, note %v, lock %v", code, r.fs.opened, noteStands(t, r), ok)
		}
	})
	t.Run("--ya", func(t *testing.T) {
		l := claimRuleLock()
		r := newUnlockRig(t, "master", l)
		putNote(t, r, noteTestUUID+"\n")
		code, out, errOut := r.run("", "--ya")
		if code != 1 || out != "" || errOut != fmt.Sprintf(wantP462, noteTestUUID, noteTestUUID)+"\n" {
			t.Errorf("code %d, stdout %q, stderr %q; want 1 and P462", code, out, errOut)
		}
		if _, ok := r.lock(); r.fs.opened || r.fs.called("NobodyFirst") || !noteStands(t, r) || !ok {
			t.Errorf("--ya went on: calls %q, note %v, lock %v", r.fs.calls, noteStands(t, r), ok)
		}
	})
	t.Run("opening fails: the note stays", func(t *testing.T) {
		l := claimRuleLock()
		r := newUnlockRig(t, "master", l)
		putNote(t, r, noteTestUUID+"\n")
		r.fs.openErr = errors.New("MySQL menolak (test)")
		code, _, _ := r.run("ya\n")
		if code != 1 || r.fs.opened || !noteStands(t, r) {
			t.Errorf("code %d, opened %v, note %v; want 1, note kept", code, r.fs.opened, noteStands(t, r))
		}
	})
}

// On a role that is not master a candidate's lock beside the note: P404 for
// the noted candidate in the non-master form, the lock's question; ya removes
// only the lock file (as both texts say) and the note stays.
func TestUnlockCandidateLockBesideNoteNonMaster(t *testing.T) {
	l := claimRuleLock()
	r := newUnlockRig(t, "replica", l)
	putNote(t, r, noteTestUUID+"\n")
	code, out, errOut := r.run("ya\n")
	if code != 0 || !strings.HasPrefix(out, p404Beside(noteTestUUID, false)+"\n") || errOut != "" {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	if _, ok := r.lock(); ok || r.fs.opened || !noteStands(t, r) {
		t.Errorf("lock %v, opened %v, note %v; want the lock file gone, nothing opened, the note kept", ok, r.fs.opened, noteStands(t, r))
	}
}

// A lock-master lock beside the note: P404 for the noted candidate and the
// question before anything opens; ya opens and clears the note; --ya is
// refused.
func TestUnlockCLILockBesideNote(t *testing.T) {
	t.Run("ya", func(t *testing.T) {
		r := markerPathRig(t, "master", "cli")
		putNote(t, r, noteTestUUID+"\n")
		code, out, errOut := r.run("ya\n")
		if code != 0 || !strings.HasPrefix(out, p404Beside(noteTestUUID, true)+"\n") || errOut != "" {
			t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
		}
		if !r.fs.opened || noteStands(t, r) {
			t.Errorf("opened %v, note %v", r.fs.opened, noteStands(t, r))
		}
	})
	t.Run("other answer", func(t *testing.T) {
		r := markerPathRig(t, "master", "cli")
		putNote(t, r, noteTestUUID+"\n")
		code, _, _ := r.run("tidak\n")
		if code != 1 || r.fs.opened || r.fs.called("NobodyFirst") || !noteStands(t, r) {
			t.Errorf("code %d, calls %q, note %v", code, r.fs.calls, noteStands(t, r))
		}
	})
	t.Run("--ya", func(t *testing.T) {
		r := markerPathRig(t, "master", "cli")
		putNote(t, r, noteTestUUID+"\n")
		code, _, errOut := r.run("", "--ya")
		if code != 1 || errOut != fmt.Sprintf(wantP462, noteTestUUID, noteTestUUID)+"\n" || r.fs.opened || !noteStands(t, r) {
			t.Errorf("code %d, stderr %q, opened %v, note %v", code, errOut, r.fs.opened, noteStands(t, r))
		}
	})
}

// M-2: an unreadable lock file and the note: --ya is refused, nothing opens.
func TestUnlockUnreadableLockBesideNoteYaRefused(t *testing.T) {
	r := markerPathRig(t, "master", "unreadable")
	putNote(t, r, noteTestUUID+"\n")
	code, _, errOut := r.run("", "--ya")
	if code != 1 || !strings.HasSuffix(errOut, fmt.Sprintf(wantP462, noteTestUUID, noteTestUUID)+"\n") {
		t.Errorf("code %d, stderr %q; want 1 ending with P462", code, errOut)
	}
	if r.fs.opened || r.fs.called("NobodyFirst") || !noteStands(t, r) {
		t.Errorf("--ya went on: calls %q, note %v", r.fs.calls, noteStands(t, r))
	}
	if _, err := os.Stat(filepath.Join(r.dir, mysql.LockFile)); err != nil {
		t.Errorf("the lock file was removed: %v", err)
	}
}
