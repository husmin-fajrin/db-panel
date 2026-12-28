package agent

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

const noteUUID = "aaaaaaaabbbbccccddddeeeeeeeeeeee"

// unsyncedRemovalRig is an unlockRig with a lock, its armed entry and a
// note, where no directory sync works once the lock file is gone.
func unsyncedRemovalRig(t *testing.T, role string) *unlockRig {
	t.Helper()
	l := claimRuleLock()
	r := newUnlockRig(t, role, l)
	armed := filepath.Join(r.dir, mysql.ArmedMarkerFile)
	if err := os.WriteFile(armed, []byte(testNonce+" "+noteUUID+" "+strconv.FormatInt(time.Now().Unix(), 10)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(armed, 0o644); err != nil {
		t.Fatal(err)
	}
	failSyncOnceLockGone(t, r)
	return r
}

// wantCleanedUp checks that nothing of the removed lock is left and that the
// unsynced removal is reported (P768) with exit 1.
func wantCleanedUp(t *testing.T, r *unlockRig, code int, out, errOut string) {
	t.Helper()
	if code != 1 || !strings.Contains(errOut, "belum tentu tersimpan ke disk") {
		t.Errorf("code %d, stdout %q, stderr %q; want 1 and P768", code, out, errOut)
	}
	if _, ok := r.lock(); ok {
		t.Errorf("the lock file stands")
	}
	if a := r.p.ReadArmed(); len(a.Entries) != 0 {
		t.Errorf("armed entries = %+v; want none", a.Entries)
	}
	if noteStands(t, r) {
		t.Errorf("the note stands")
	}
}

func TestUnlockMasterFinishesPastUnsyncedRemoval(t *testing.T) {
	r := unsyncedRemovalRig(t, "master")
	putNote(t, r, noteUUID+"\n")
	code, out, errOut := r.run("ya\nya\n")
	if !r.fs.opened {
		t.Errorf("not opened")
	}
	wantCleanedUp(t, r, code, out, errOut)
}

func TestUnlockReplicaFinishesPastUnsyncedRemoval(t *testing.T) {
	r := unsyncedRemovalRig(t, "replica")
	code, out, errOut := r.run("ya\nya\n")
	wantCleanedUp(t, r, code, out, errOut)
}

func failSyncOnceLockGone(t *testing.T, r *unlockRig) {
	t.Helper()
	t.Cleanup(mysql.SetDirSyncHook(func(string) error {
		if _, err := os.Lstat(filepath.Join(r.dir, mysql.LockFile)); errors.Is(err, os.ErrNotExist) {
			return errors.New("sync gagal (test)")
		}
		return nil
	}))
}

// The opening cannot be recorded and the removal is not synced: the file is
// gone, so MySQL is not locked again under a lock that does not stand.
func TestUnlockMasterUnsyncedWithoutOpenDoneStaysOpen(t *testing.T) {
	r := unsyncedRemovalRig(t, "master")
	t.Cleanup(mysql.SetLockFileHooks(func(_, openDone bool) error {
		if openDone {
			return errors.New("disk penuh (test)")
		}
		return nil
	}, nil))
	code, out, errOut := r.run("ya\nya\n")
	wantCleanedUp(t, r, code, out, errOut)
	if r.fs.ro || r.fs.sro {
		t.Errorf("locked again: %q", r.fs.calls)
	}
}

// The other paths of unlock-master that remove a lock file: each finishes
// and then says the removal is not surely on disk.
func TestUnlockOtherRemovalsReportUnsynced(t *testing.T) {
	cliLock := mysql.PromoteLock{Candidate: mysql.CLILockCandidate, Deadline: time.Now().Add(time.Hour).UTC().Truncate(time.Second)}
	for _, c := range []struct {
		name, role string
		lock       mysql.PromoteLock
		note       bool
	}{
		{name: "lock-master lock on a replica", role: "replica", lock: cliLock},
		{name: "lock-master lock on a quarantined server", role: "quarantined", lock: cliLock},
		{name: "note beside a candidate lock", role: "replica", lock: claimRuleLock(), note: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newUnlockRig(t, c.role, c.lock)
			if c.note {
				putNote(t, r, noteUUID+"\n")
			}
			failSyncOnceLockGone(t, r)
			code, out, errOut := r.run("ya\nya\n")
			wantCleanedUp(t, r, code, out, errOut)
		})
	}
}

// Only the lock file's removal is not synced; the note's removal then syncs.
// What was said (P768) still ends the command with exit 1.
func TestUnlockNoteBesideCandidateLockOneUnsyncedRemoval(t *testing.T) {
	r := newUnlockRig(t, "replica", claimRuleLock())
	putNote(t, r, noteUUID+"\n")
	failed := false
	t.Cleanup(mysql.SetDirSyncHook(func(string) error {
		if _, err := os.Lstat(filepath.Join(r.dir, mysql.LockFile)); errors.Is(err, os.ErrNotExist) && !failed {
			failed = true
			return errors.New("sync gagal (test)")
		}
		return nil
	}))
	code, out, errOut := r.run("ya\nya\n")
	if !failed {
		t.Fatal("no sync failed")
	}
	wantCleanedUp(t, r, code, out, errOut)
}
