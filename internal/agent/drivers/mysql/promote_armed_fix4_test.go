package mysql_test

import (
	"context"
	"errors"
	"fmt"
	"os"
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

// ---- m-j: pins the mutation run showed missing ----

// observeArmed's own Rule A-boot lock: on a noted, restarted, writable master
// the lock statement comes between the durable note and the removal of the
// entry, inside observeArmed; Rule K, later in the same round, would lock only
// after the entry is gone.
func TestObserveArmedRestartedLocksBeforeDisarm(t *testing.T) {
	armedAt := lgNow.Add(-time.Hour)
	r, _ := armedGuardRig(t, "master", newLdFake(false, false, "OFF", "OFF"), armedAt.Add(30*time.Minute).Unix())
	armedOld(t, r.dir)
	var mu sync.Mutex
	var at []string
	r.f.onExec = func(q string) {
		if q != "SET PERSIST super_read_only = ON" {
			return
		}
		p, err := mysql.LoadPins(r.dir)
		if err != nil {
			t.Error(err)
			return
		}
		a := p.ReadArmed()
		_, noted := readNote(t, r.dir)
		mu.Lock()
		at = append(at, fmt.Sprintf("armed=%d note=%v", len(a.Entries), noted))
		mu.Unlock()
	}
	r.round(lgNow)
	mu.Lock()
	defer mu.Unlock()
	if len(at) == 0 || at[0] != "armed=1 note=true" {
		t.Errorf("state at the lock statements = %q, want the first with the note written and the entry still armed", at)
	}
	wantNoteUUIDs(t, r.dir, armUUID)
	wantArmed(t, r.dir)
}

// Rule A-boot's "armed entry missing" branch: a -u(K) with no lock file on a
// master that reads writable and was not started since any arming, but with
// no armed(K) (Invariant A broken, e.g. after root's removal of the entry):
// counted as read-only: the note, then LockWrites, then nobody.
func TestBootArmedEntryMissingNotesAndLocks(t *testing.T) {
	r := newLGRig(t, nil)
	r.f.ro, r.f.sro = false, false
	// The record is readable and holds another, young entry only.
	putArmed(t, r.dir, armLine(lgOtherNonce, lgUUID32(), lgNow.Add(-10*time.Second)))
	bootIs(t, armBootSec)
	t.Cleanup(mysql.SetKillConfirm(10*time.Millisecond, 100*time.Millisecond))
	s := newLeftSeam(t, leftoverU())
	rec := recordLock(t, r.f, r.dir)
	_ = r.d.GuardTick(context.Background(), lgNow)
	if got := rec.got(); got != "lock(note=true)" {
		t.Errorf("locks = %q, want one, after the note", got)
	}
	if got := s.writes(); len(got) != 1 || got[0] != mysql.NobodyMarker {
		t.Errorf("marker writes = %q, want dbp-nobody once", got)
	}
	wantNoteUUIDs(t, r.dir, leftoverUUID)
	wantArmed(t, r.dir, lgOtherNonce)
}

// noteDurable reads the note back: a write that does not show the
// candidate's server_uuid afterwards is a failed note (P471), and the armed
// entry stays.
func TestNoteDurableReadBackRequired(t *testing.T) {
	r := newOGRig(t)
	markerReads(t)
	armedOld(t, r.dir)
	note := filepath.Join(r.dir, mysql.LeftoverNoteFile)
	// Right after each rename in the pin directory, a note that names the
	// candidate is replaced by one that does not (a write lost on the way).
	t.Cleanup(mysql.SetSyncHooks(func(string) {}, func(dir string) {
		if dir != r.dir {
			return
		}
		if b, err := os.ReadFile(note); err == nil && strings.Contains(string(b), armUUID) {
			if err := os.WriteFile(note, []byte(noteUUID2+"\n"), 0o644); err != nil {
				t.Error(err)
			}
		}
	}))
	resp := r.setRO()
	if resp.OK {
		t.Fatal("setReadOnly{off} answered OK")
	}
	wantP471(t, "setReadOnly", resp.Error.Message, armUUID, r.dir)
	if !strings.Contains(resp.Error.Message, "server_uuid "+armUUID+" tidak terbaca kembali di catatan") {
		t.Errorf("setReadOnly = %q, want the read-back as the cause", resp.Error.Message)
	}
	r.wantNothingOpened("setReadOnly")
	wantArmed(t, r.dir, leftoverNonce)
}
