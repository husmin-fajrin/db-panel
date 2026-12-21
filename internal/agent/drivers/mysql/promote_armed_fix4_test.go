package mysql_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// Ruling R285: the conversion of an armed entry with no lock file by an
// opening or lock path applies Rule A-boot at once (m-c) and clears by A5 on a
// master proven writable and not restarted, instead of noting it (m-d).

// lockRecorder flips the fake to read-only at the first lock statement and
// records, at that moment, whether the note stands in dir.
type lockRecorder struct {
	mu    sync.Mutex
	order []string
}

func recordLock(t *testing.T, f *lgFake, dir string) *lockRecorder {
	t.Helper()
	rec := &lockRecorder{}
	f.execHook = func(_ int64, q string) error {
		if q == "SET PERSIST super_read_only = ON" {
			_, stands := readNote(t, dir)
			rec.mu.Lock()
			rec.order = append(rec.order, fmt.Sprintf("lock(note=%v)", stands))
			rec.mu.Unlock()
			f.mu.Lock()
			f.ro, f.sro = true, true
			f.mu.Unlock()
		}
		return nil
	}
	return rec
}

func (rec *lockRecorder) got() string {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return strings.Join(rec.order, " ")
}

func readOnlyNow(f *lgFake) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ro && f.sro
}

// m-c: an opening or a new lock that notes an entry on a master that reads
// writable and whose MySQL started after armedAt locks the master in the same
// step: read-only before the path returns its refusal.
func TestConvertArmedRestartedWritableLocksNow(t *testing.T) {
	armedAt := lgNow.Add(-time.Hour)
	restarted := armedAt.Add(10 * time.Minute).Unix()
	t.Run("setReadOnly{off}", func(t *testing.T) {
		r := newOGRig(t)
		r.f.ro, r.f.sro = false, false
		markerReads(t)
		armedOld(t, r.dir)
		bootIs(t, restarted)
		rec := recordLock(t, r.f, r.dir)
		r.wantError(r.setRO(), p462(armUUID))
		if !readOnlyNow(r.f) {
			t.Error("the master is still writable after the refusal")
		}
		if got := rec.got(); got != "lock(note=true)" {
			t.Errorf("order = %q, want the note, then LockWrites", got)
		}
		wantNoteUUIDs(t, r.dir, armUUID)
		wantArmed(t, r.dir)
	})
	t.Run("lock preflight", func(t *testing.T) {
		ctx := context.Background()
		r := newLGRig(t, nil)
		r.f.ro, r.f.sro = false, false
		preflightReads(t, r)
		markerReads(t)
		armedOld(t, r.dir)
		bootIs(t, restarted)
		rec := recordLock(t, r.f, r.dir)
		db, _ := r.h.Open(ctx)
		defer db.Close()
		if err := r.d.LockPreflight(ctx, db, fix1Key); err == nil || err.Error() != p465("promote ke "+fix1Key, armUUID) {
			t.Errorf("preflight = %v, want P465", err)
		}
		if !readOnlyNow(r.f) {
			t.Error("the master is still writable after the refusal")
		}
		if got := rec.got(); got != "lock(note=true)" {
			t.Errorf("order = %q, want the note, then LockWrites", got)
		}
		wantNoteUUIDs(t, r.dir, armUUID)
		wantArmed(t, r.dir)
	})
	// A master not started since the arming is not locked by the
	// conversion (A5 below), and a read-only one needs no lock.
	t.Run("read-only master: no lock statement", func(t *testing.T) {
		r := newOGRig(t)
		markerReads(t)
		armedOld(t, r.dir)
		bootIs(t, restarted)
		r.wantError(r.setRO(), p462(armUUID))
		wantNoFlagWrite(t, r.f)
	})
}

// failDirWrites makes every pin write in dir fail at the fsync of its
// temporary file (a full disk): nothing is renamed into place, and every read
// still succeeds. restore lifts it.
func failDirWrites(t *testing.T, dir string) (restore func()) {
	t.Helper()
	full := errors.New("no space left on device")
	restore = mysql.SetSyncFileErr(func(path string) error {
		if filepath.Dir(path) == dir {
			return full
		}
		return nil
	})
	t.Cleanup(restore)
	return restore
}

// m-d: an entry at least armedClearAge old, with no -u of its nonce, on a
// master that reads writable and was not restarted since armedAt is cleared by
// A5 in the conversion, never noted: with the agent directory unwritable the
// answer is the write error, never P471; once the directory is writable the
// entry goes and the path goes on.
func TestConvertArmedWritableNotRestartedClearsA5(t *testing.T) {
	ctx := context.Background()
	armedAt := lgNow.Add(-time.Hour)
	notRestarted := armedAt.Add(-time.Hour).Unix()
	two := func(t *testing.T, dir string) {
		putArmed(t, dir, armLine(leftoverNonce, armUUID, armedAt), armLine(lgOtherNonce, lgUUID32(), armedAt))
	}
	t.Run("lock preflight", func(t *testing.T) {
		r := newLGRig(t, nil)
		r.f.ro, r.f.sro = false, false
		preflightReads(t, r)
		markerReads(t)
		two(t, r.dir)
		bootIs(t, notRestarted)
		db, _ := r.h.Open(ctx)
		defer db.Close()
		restore := failDirWrites(t, r.dir)
		err := r.d.LockPreflight(ctx, db, fix1Key)
		const head = "daftar tanda kunci promote tidak bisa ditulis: tulis "
		if err == nil || !strings.HasPrefix(err.Error(), head) || strings.Contains(err.Error(), "catatannya tidak bisa ditulis") {
			t.Errorf("preflight = %v, want the write error %q..., not P471", err, head)
		}
		wantNoteUUIDs(t, r.dir)
		wantArmed(t, r.dir, leftoverNonce, lgOtherNonce)
		if st := r.leftoverStatus(); strings.Contains(st, "catatannya tidak bisa ditulis") {
			t.Errorf("status = %q, want no P471", st)
		}
		restore()
		if err := r.d.LockPreflight(ctx, db, fix1Key); err != nil {
			t.Errorf("preflight with the directory writable = %v, want it to go on", err)
		}
		wantNoteUUIDs(t, r.dir)
		wantArmed(t, r.dir)
		wantNoFlagWrite(t, r.f)
	})
	t.Run("setReadOnly{off}", func(t *testing.T) {
		r := newOGRig(t)
		r.f.ro, r.f.sro = false, false
		markerReads(t)
		two(t, r.dir)
		bootIs(t, notRestarted)
		restore := failDirWrites(t, r.dir)
		resp := r.setRO()
		if resp.OK || resp.Error == nil || !strings.HasPrefix(resp.Error.Message, "daftar tanda kunci promote tidak bisa ditulis: tulis ") {
			t.Errorf("setReadOnly{off} = %+v, want the write error, not P471", resp)
		}
		wantNoteUUIDs(t, r.dir)
		wantArmed(t, r.dir, leftoverNonce, lgOtherNonce)
		restore()
		db, _ := r.h.Open(ctx)
		defer db.Close()
		if err := r.d.ConvertArmedFlocked(ctx, db, false); err != nil {
			t.Errorf("conversion with the directory writable = %v, want nil", err)
		}
		wantNoteUUIDs(t, r.dir)
		wantArmed(t, r.dir)
		wantNoFlagWrite(t, r.f)
	})
	// The young-entry exemption of the lock preflight is unchanged
	// (TestLockPreflightYoungArmedWritableProceeds); a young entry is never
	// cleared by A5.
	t.Run("young entry kept by the preflight", func(t *testing.T) {
		r := newLGRig(t, nil)
		r.f.ro, r.f.sro = false, false
		preflightReads(t, r)
		markerReads(t)
		at := lgNow.Add(-10 * time.Second)
		putArmed(t, r.dir, armLine(leftoverNonce, armUUID, at))
		bootIs(t, at.Unix()-100)
		db, _ := r.h.Open(ctx)
		defer db.Close()
		if err := r.d.LockPreflight(ctx, db, fix1Key); err != nil {
			t.Errorf("preflight = %v, want it to go on", err)
		}
		wantArmed(t, r.dir, leftoverNonce)
	})
}
