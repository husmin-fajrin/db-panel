package mysql_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// Root's last resort ("buka paksa") while dbp-nobody cannot be written, with
// root's real CLI and the guard's rounds on a scripted MySQL; on a real
// mysqld: forced_unlock_real_test.go.

// wantP480Mid and wantP480End are P480 (not in the spec) around its why.
const (
	wantP480Mid = "MySQL server ini sudah bisa ditulis, tetapi pembukaan paksa ini tidak bisa dicatat di daftar tanda kunci promote di direktori agent "
	wantP480End = "), jadi agent bisa mengunci server ini baca-saja lagi dalam sekitar 30 detik. Perbaiki sebabnya, lalu jalankan lagi di server ini: sudo dbpanel agent unlock-master\n"
)

// forcedRig is a read-only master whose -u marker of leftoverNonce cannot be
// replaced and whose MySQL started at boot.
func forcedRig(t *testing.T, boot time.Time) (*lgRig, *leftSeam) {
	t.Helper()
	r := newLGRig(t, time.Now)
	armRig(t, r)
	s := newLeftSeam(t, leftoverU())
	s.fail = -1
	bootIs(t, boot.Unix())
	r.f.mu.Lock()
	r.f.ro, r.f.sro = true, true
	r.f.execHook = func(_ int64, q string) error {
		r.f.mu.Lock()
		defer r.f.mu.Unlock()
		switch q {
		case "SET PERSIST super_read_only = OFF":
			r.f.sro = false
		case "SET PERSIST read_only = OFF":
			r.f.ro, r.f.sro = false, false
		case "SET PERSIST super_read_only = ON":
			r.f.ro, r.f.sro = true, true
		case "SET PERSIST read_only = ON":
			r.f.ro = true
		}
		return nil
	}
	r.f.mu.Unlock()
	return r, s
}

// round is one guard round of the leftover marker, the armed record and
// Rule K.
func (r *lgRig) guardRound(at time.Time) {
	r.t.Helper()
	r.d.GuardArmedRound(context.Background(), at)
	r.d.GuardLeftoverMarker(context.Background(), r.h, at)
}

func (r *lgRig) wantOpen(what string) {
	r.t.Helper()
	r.f.mu.Lock()
	ro, sro := r.f.ro, r.f.sro
	r.f.mu.Unlock()
	if ro || sro {
		r.t.Errorf("%s: flags %v %v; want the master root opened still writable", what, ro, sro)
	}
	wantNoteUUIDs(r.t, r.dir)
}

func TestForcedUnlockNotUndoneByGuard(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		name string
		boot time.Time
		set  func(t *testing.T, r *lgRig)
	}{
		{"the guard turned the entry into the note", now.Add(-2 * time.Hour), func(t *testing.T, r *lgRig) { putNoteLd(t, r.dir, armUUID) }},
		{"entry without a lock file", now.Add(-2 * time.Hour), func(t *testing.T, r *lgRig) {
			putArmed(t, r.dir, armLine(leftoverNonce, armUUID, now.Add(-time.Hour)))
		}},
		{"no entry and no note", now.Add(-2 * time.Hour), func(*testing.T, *lgRig) {}},
		{"lock file, MySQL started after the arming", now.Add(-time.Hour), func(t *testing.T, r *lgRig) {
			putArmed(t, r.dir, armLine(leftoverNonce, armUUID, now.Add(-3*time.Hour)))
			r.writeLock(lgLock(leftoverNonce, func(l *mysql.PromoteLock) { l.Deadline = now.Add(time.Hour) }))
		}},
		{"lock file, entry gone", now.Add(-time.Hour), func(t *testing.T, r *lgRig) {
			r.writeLock(lgLock(leftoverNonce, func(l *mysql.PromoteLock) { l.Deadline = now.Add(time.Hour) }))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, _ := forcedRig(t, c.boot)
			c.set(t, r)
			code, out, errOut := runUnlockCLI(t, r.dir, r.h, "ya\nbuka paksa\n")
			if code != 0 || !strings.Contains(out, "JALAN TERAKHIR: buka paksa") {
				t.Fatalf("unlock-master = %d, stdout %q, stderr %q; want 0 through the last resort", code, out, errOut)
			}
			r.wantOpen("after the forced opening")
			wantArmed(t, r.dir, leftoverNonce)
			at := now
			for range 3 {
				at = at.Add(mysql.LeftoverMarkerEvery + time.Second)
				r.guardRound(at)
				r.wantOpen("after a guard round")
			}
			if st := r.leftoverStatus(); !strings.HasPrefix(st, "tanda kunci promote lama masih ada di MySQL server ini (") {
				t.Errorf("status %q; want P418", st)
			}
			// A later start of MySQL is Rule A-boot's again: the candidate is
			// never ignored for good.
			restore := mysql.SetReadBootDB(func(context.Context, *sql.DB) (int64, error) { return now.Add(time.Hour).Unix(), nil })
			at = at.Add(mysql.LeftoverMarkerEvery + time.Second)
			r.guardRound(at)
			restore()
			r.f.mu.Lock()
			ro := r.f.ro
			r.f.mu.Unlock()
			if !ro {
				t.Error("MySQL started after the forced opening beside the -u marker, and the guard left it writable")
			}
			wantNoteUUIDs(t, r.dir, armUUID)
		})
	}
}

// TestForcedUnlockEntryClearedOnceNobodyLands: the entry of a forced opening
// goes by A4 when the guard's dbp-nobody lands.
func TestForcedUnlockEntryClearedOnceNobodyLands(t *testing.T) {
	now := time.Now()
	r, s := forcedRig(t, now.Add(-time.Hour))
	putNoteLd(t, r.dir, armUUID)
	if code, out, errOut := runUnlockCLI(t, r.dir, r.h, "ya\nbuka paksa\n"); code != 0 {
		t.Fatalf("unlock-master = %d, stdout %q, stderr %q", code, out, errOut)
	}
	wantArmed(t, r.dir, leftoverNonce)
	s.mu.Lock()
	s.fail = 0
	s.mu.Unlock()
	r.guardRound(now.Add(mysql.LeftoverMarkerEvery + time.Second))
	r.wantOpen("after dbp-nobody")
	wantArmed(t, r.dir)
	if s.kind() != int(mysql.MarkerNobody) {
		t.Error("dbp-nobody was not written")
	}
}

// TestForcedUnlockEntryNotWritten: the opened master's entry cannot be
// written: P480, exit 1, and the note stays (the -u is never left with
// neither).
func TestForcedUnlockEntryNotWritten(t *testing.T) {
	r, _ := forcedRig(t, time.Now().Add(-time.Hour))
	putNoteLd(t, r.dir, armUUID)
	blocked := errors.New("no space left on device")
	t.Cleanup(mysql.SetSyncFileErr(func(p string) error {
		if strings.Contains(p, mysql.ArmedMarkerFile) {
			return blocked
		}
		return nil
	}))
	code, out, errOut := runUnlockCLI(t, r.dir, r.h, "ya\nbuka paksa\n")
	if code != 1 || !strings.Contains(errOut, wantP480Mid+r.dir+" (") || !strings.HasSuffix(errOut, wantP480End) || !strings.Contains(errOut, blocked.Error()) {
		t.Errorf("unlock-master = %d, stdout %q, stderr %q; want 1 and P480", code, out, errOut)
	}
	wantNoteUUIDs(t, r.dir, armUUID)
	if b := fileBytes(t, r.dir, mysql.PromoteForcedFile); b == "absent" {
		t.Error("the forced opening left no record")
	}
}

// TestRecordForcedOpening is the record's one write: standing -u markers
// dated now, the shown entries gone, others kept; a marker that cannot be
// read whole removes nothing.
func TestRecordForcedOpening(t *testing.T) {
	const other, otherUUID = "ffffffffffffffff", "11111111222233334444555555555555"
	old := time.Now().Add(-time.Hour)
	r := newLGRig(t, nil)
	s := newLeftSeam(t, leftoverU())
	db, err := r.h.Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	shown := mysql.LeftoverNote{UUIDs: []string{armUUID, otherUUID}}
	read := func() map[string]mysql.ArmedEntry {
		out := map[string]mysql.ArmedEntry{}
		for _, e := range r.d.Pins().ReadArmed().Entries {
			out[e.Nonce] = e
		}
		return out
	}
	putArmed(t, r.dir, armLine(leftoverNonce, armUUID, old), armLine(other, otherUUID, old), armLine("eeeeeeeeeeeeeeee", strings.Repeat("2", 32), old))
	if err := mysql.RecordForcedOpening(context.Background(), r.d.Pins(), db, shown, mysql.PromoteLock{}); err != nil {
		t.Fatal(err)
	}
	got := read()
	if len(got) != 2 || time.Since(got[leftoverNonce].At) > time.Minute || time.Since(got["eeeeeeeeeeeeeeee"].At) < time.Minute {
		t.Errorf("entries %+v; want the standing -u dated now, the shown one gone, the one not shown as it was", got)
	}
	// Unreadable marker: nothing removed, all dated now, the lock's added.
	s.mu.Lock()
	s.readErr = errors.New("connection lost")
	s.mu.Unlock()
	putArmed(t, r.dir, armLine(other, otherUUID, old))
	l := lgLock(leftoverNonce, nil)
	if err := mysql.RecordForcedOpening(context.Background(), r.d.Pins(), db, shown, l); err == nil || !strings.Contains(err.Error(), "connection lost") {
		t.Errorf("err = %v; want the marker's read error", err)
	}
	got = read()
	if len(got) != 2 || time.Since(got[other].At) > time.Minute || got[leftoverNonce].UUID != armUUID {
		t.Errorf("entries %+v; want both, dated now", got)
	}
	// A record root was not told is unreadable stays as it is.
	putArmed(t, r.dir, "broken")
	if err := mysql.RecordForcedOpening(context.Background(), r.d.Pins(), db, shown, l); err == nil {
		t.Error("an unreadable record not shown to root was written over")
	}
	if b := fileBytes(t, r.dir, mysql.ArmedMarkerFile); !strings.HasPrefix(b, "broken") {
		t.Errorf("record %q; want it as it was", b)
	}
}
