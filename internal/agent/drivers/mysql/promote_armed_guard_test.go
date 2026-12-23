package mysql_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// Ruling R284 section 4: the guard's observation of the armed record (every
// role, every 30 s, the flock tried) and Rule K, which keeps a noted server
// read-only now and at its next start. Fake MySQL (ldFake), no mysqld.

// wantP475Fmt is P475 as the ruling gives it: the noted server_uuid(s), why.
const wantP475Fmt = "server ini memegang catatan bahwa kandidat dengan server_uuid %s mungkin sudah membuka tulis, tetapi agent tidak bisa memastikan MySQL server ini baca-saja sekarang dan sesudah dinyalakan ulang (%v); agent mencoba lagi setiap 30 detik. Bila server dengan server_uuid itu bisa ditulis, server itu kini master: kunci server ini sebagai root MySQL di server ini: SET PERSIST super_read_only = ON; SET PERSIST read_only = ON; Perintah itu mengunci MySQL sekarang; perbaiki juga sebab di atas, karena tanpa itu MySQL bisa menyala lagi dalam keadaan bisa ditulis. Bila Anda sudah memastikan server itu tidak bisa ditulis, jalankan di server ini sudo dbpanel agent unlock-master."

// armedGuardRig is an ldRig of role whose marker reads nobody and whose MySQL
// started at boot (unix seconds).
func armedGuardRig(t *testing.T, role string, f *ldFake, boot int64) (*ldRig, interface{ Load() int64 }) {
	t.Helper()
	r := newLdRig(t, role, f)
	n := markerReads(t)
	bootIs(t, boot)
	return r, n
}

func (r *ldRig) round(now time.Time) {
	r.t.Helper()
	r.d.GuardArmedRound(context.Background(), now)
}

func (r *ldRig) status() string {
	ro, sro, _, _ := r.f.flags()
	return r.d.LeftoverStatus(ro, sro)
}

func putNoteLd(t *testing.T, dir string, uuids ...string) {
	t.Helper()
	path := filepath.Join(dir, mysql.LeftoverNoteFile)
	if err := os.WriteFile(path, []byte(strings.Join(uuids, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
}

// statements are the statements sent that change MySQL (SET, FLUSH, ...).
func (f *ldFake) statements() []string {
	var out []string
	for _, q := range f.logged() {
		if !strings.HasPrefix(q, "SELECT") && !strings.HasPrefix(q, "SHOW") {
			out = append(out, q)
		}
	}
	return out
}

func TestObserveArmedReadOnlyNotes(t *testing.T) {
	r, _ := armedGuardRig(t, "master", newLdFake(true, true, "ON", "ON"), lgNow.Add(-2*time.Hour).Unix())
	armedOld(t, r.dir)
	r.round(lgNow)
	wantNoteUUIDs(t, r.dir, armUUID)
	wantArmed(t, r.dir)
	if got := r.f.statements(); len(got) != 0 {
		t.Errorf("statements %q, want none: MySQL is read-only now and at its start", got)
	}
	if st := r.status(); st != "" {
		t.Errorf("status %q, want none", st)
	}
}

// A5: a master that reads writable and was not started since the arming:
// no candidate can have opened; the entry goes, nothing is noted.
func TestObserveArmedWritableClears(t *testing.T) {
	r, _ := armedGuardRig(t, "master", newLdFake(false, false, "OFF", "OFF"), lgNow.Add(-2*time.Hour).Unix())
	armedOld(t, r.dir)
	r.round(lgNow)
	wantNoteUUIDs(t, r.dir)
	wantArmed(t, r.dir)
	if got := r.f.statements(); len(got) != 0 {
		t.Errorf("statements %q, want none", got)
	}
}

// Rule A-boot: a writable master started after armedAt + 5 s: the note, then
// MySQL locked (both flags, persisted), then the entry goes.
func TestObserveArmedRestartedNotesAndLocks(t *testing.T) {
	armedAt := lgNow.Add(-time.Hour)
	for _, c := range []struct {
		name string
		boot int64
		lock bool
	}{
		{"started after the slack", armedAt.Add(mysql.ArmedBootSlack + time.Second).Unix(), true},
		{"started within the slack", armedAt.Add(mysql.ArmedBootSlack).Unix(), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, _ := armedGuardRig(t, "master", newLdFake(false, false, "OFF", "OFF"), c.boot)
			armedOld(t, r.dir)
			r.round(lgNow)
			wantArmed(t, r.dir)
			ro, sro, stRO, stSRO := r.f.flags()
			if c.lock {
				wantNoteUUIDs(t, r.dir, armUUID)
				if !ro || !sro || stRO != "ON" || stSRO != "ON" {
					t.Errorf("flags %v %v stored %q %q, want ON ON persisted", ro, sro, stRO, stSRO)
				}
				return
			}
			wantNoteUUIDs(t, r.dir)
			if got := r.f.statements(); len(got) != 0 {
				t.Errorf("statements %q, want none", got)
			}
		})
	}
}

// An entry younger than 60 s is not looked at: nothing is read.
func TestObserveArmedYoungUntouched(t *testing.T) {
	for _, role := range []string{"master", "replica"} {
		t.Run(role, func(t *testing.T) {
			r, reads := armedGuardRig(t, role, newLdFake(false, false, "OFF", "OFF"), lgNow.Unix())
			putArmed(t, r.dir, armLine(leftoverNonce, armUUID, lgNow.Add(-mysql.ArmedClearAge+time.Second)))
			r.round(lgNow)
			wantArmed(t, r.dir, leftoverNonce)
			wantNoteUUIDs(t, r.dir)
			if reads.Load() != 0 || len(r.f.logged()) != 0 {
				t.Errorf("marker reads %d, MySQL %q; want nothing read", reads.Load(), r.f.logged())
			}
		})
	}
}

// Another role: the note, then the entry goes; the marker is not read and
// nothing is sent but Rule K's reads.
func TestObserveArmedNonMasterNotes(t *testing.T) {
	for _, role := range []string{"replica", "quarantined", "unassigned"} {
		t.Run(role, func(t *testing.T) {
			r, reads := armedGuardRig(t, role, newLdFake(true, true, "ON", "ON"), lgNow.Unix())
			armedOld(t, r.dir)
			r.round(lgNow)
			wantNoteUUIDs(t, r.dir, armUUID)
			wantArmed(t, r.dir)
			if reads.Load() != 0 {
				t.Errorf("marker read %d times on a %s", reads.Load(), role)
			}
			if got := r.f.statements(); len(got) != 0 {
				t.Errorf("statements %q, want none", got)
			}
		})
	}
}

// Rule K: a noted server read-only now but not at its next start (persisted
// OFF) is locked with both flags persisted, on every role.
func TestRuleKLocksNotedServerPersistedOff(t *testing.T) {
	for _, role := range []string{"master", "replica", "unassigned"} {
		t.Run(role, func(t *testing.T) {
			r, _ := armedGuardRig(t, role, newLdFake(true, true, "OFF", "OFF"), lgNow.Unix())
			putNoteLd(t, r.dir, armUUID)
			r.round(lgNow)
			ro, sro, stRO, stSRO := r.f.flags()
			if !ro || !sro || stRO != "ON" || stSRO != "ON" {
				t.Errorf("flags %v %v stored %q %q, want ON ON persisted", ro, sro, stRO, stSRO)
			}
			if st := r.status(); st != "" {
				t.Errorf("status %q, want none", st)
			}
			// Kept so: the next round sends nothing.
			n := len(r.f.statements())
			r.round(lgNow.Add(mysql.LeftoverMarkerEvery))
			if got := r.f.statements(); len(got) != n {
				t.Errorf("statements after the second round %q, want none new", got[n:])
			}
		})
	}
}

// Another lift held: the round is skipped, nothing is sent, no P475.
func TestRuleKSkipsUnderLift(t *testing.T) {
	r, _ := armedGuardRig(t, "master", newLdFake(true, true, "OFF", "OFF"), lgNow.Unix())
	putNoteLd(t, r.dir, armUUID)
	f, err := os.OpenFile(r.lift, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	r.round(lgNow)
	if got := r.f.statements(); len(got) != 0 {
		t.Errorf("statements %q under another lift, want none", got)
	}
	if st := r.status(); st != "" {
		t.Errorf("status %q, want none (the round was skipped)", st)
	}
	// The lift let go: the next round locks.
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	r.round(lgNow.Add(mysql.LeftoverMarkerEvery))
	if _, _, stRO, stSRO := r.f.flags(); stRO != "ON" || stSRO != "ON" {
		t.Errorf("stored %q %q after the lift was let go, want ON ON", stRO, stSRO)
	}
}

// A lock that fails is P475 with why, retried each round; once it lands the
// line goes.
func TestRuleKFailureP475(t *testing.T) {
	f := newLdFake(true, true, "OFF", "OFF")
	r, _ := armedGuardRig(t, "replica", f, lgNow.Unix())
	putNoteLd(t, r.dir, armUUID)
	why := errors.New("ditolak (test)")
	f.mu.Lock()
	f.failStmt["SET PERSIST super_read_only = ON"] = why
	f.mu.Unlock()
	r.round(lgNow)
	st := r.status()
	head := fmt.Sprintf(wantP475Fmt[:strings.Index(wantP475Fmt, "(%v)")], armUUID)
	tail := wantP475Fmt[strings.Index(wantP475Fmt, "(%v)")+len("(%v)"):]
	if !strings.HasPrefix(st, head) || !strings.HasSuffix(st, tail) || !strings.Contains(st, why.Error()) {
		t.Errorf("status %q, want P475 with %q", st, why)
	}
	f.mu.Lock()
	delete(f.failStmt, "SET PERSIST super_read_only = ON")
	f.mu.Unlock()
	r.round(lgNow.Add(mysql.LeftoverMarkerEvery))
	if st := r.status(); st != "" {
		t.Errorf("status %q after the lock landed, want none", st)
	}
}
