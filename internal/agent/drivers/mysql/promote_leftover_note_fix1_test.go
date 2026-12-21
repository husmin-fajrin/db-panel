package mysql_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Fix round 1 of the leftover-candidate note (ruling R280): the note is a
// list only ever added to; no new promote lock beside it (P465); a server
// that is not master answers P466; the flags are read around dbp-nobody; and
// every writer that replaces a leftover -u marker writes it.

const (
	// P465 and P466 as the ruling gives them.
	wantP465 = `%s ditolak: server ini masih memegang catatan bahwa kandidat dengan server_uuid %s mungkin sudah membuka tulis tanpa berkas kunci di server ini, jadi master ini tidak dikunci untuk kandidat lain: dua server bisa menjadi master. Bila server dengan server_uuid itu bisa ditulis, server itu kini master: jangan promote server lain dari master ini. Bila Anda sudah memastikan server itu tidak bisa ditulis, jalankan di server ini sudo dbpanel agent unlock-master (perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu), lalu ulangi langkah ini`
	wantP466 = `server ini memegang catatan bahwa kandidat dengan server_uuid %s mungkin sudah membuka tulis saat server ini masih master, jadi panel tidak boleh membukanya. Bila server dengan server_uuid itu bisa ditulis, server itu kini master: jangan buka server ini. Bila Anda sudah memastikan server itu tidak bisa ditulis, jalankan di server ini sudo dbpanel agent unlock-master (perintah itu menyebut server mana yang harus diperiksa, bertanya dulu, dan hanya menghapus catatan ini), lalu ulangi langkah ini`

	noteUUID2 = "1111111122223333444455555555555f"
	fix1Key   = "10.0.0.7:3306"
)

func p465(what, uuids string) string { return fmt.Sprintf(wantP465, what, uuids) }
func p466(uuids string) string       { return fmt.Sprintf(wantP466, uuids) }

func noteFile(r *lgRig) string { return filepath.Join(r.dir, mysql.LeftoverNoteFile) }

func readNote(t *testing.T, dir string) (mysql.LeftoverNote, bool) {
	t.Helper()
	p, _ := mysql.LoadPins(dir)
	return p.ReadLeftoverNote()
}

func wantNoteUUIDs(t *testing.T, dir string, want ...string) {
	t.Helper()
	n, stands := readNote(t, dir)
	if len(want) == 0 {
		if stands {
			t.Errorf("a note stands (%+v), want none", n)
		}
		return
	}
	if !stands || n.Err != nil || strings.Join(n.UUIDs, ",") != strings.Join(want, ",") {
		t.Errorf("note = %+v (stands %v), want exactly %q", n, stands, want)
	}
}

func putRawNote(t *testing.T, dir, content string) {
	t.Helper()
	path := filepath.Join(dir, mysql.LeftoverNoteFile)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestP465P466AreVerbatim(t *testing.T) {
	n := mysql.LeftoverNote{UUIDs: []string{leftoverUUID, noteUUID2}}
	joined := leftoverUUID + ", " + noteUUID2
	if got := mysql.LeftoverNoteLockText(mysql.LeftoverNoteLockPromote(fix1Key), n); got != p465("promote ke "+fix1Key, joined) {
		t.Errorf("P465 = %q", got)
	}
	if got := mysql.LeftoverNoteLockText(mysql.LeftoverNoteLockMaster, n); got != p465("lock-master", joined) {
		t.Errorf("P465 lock-master = %q", got)
	}
	if got := mysql.LeftoverNoteNonMasterText(n); got != p466(joined) {
		t.Errorf("P466 = %q", got)
	}
	if got := mysql.LeftoverNoteText(n); got != fmt.Sprintf(wantP462, joined, joined) {
		t.Errorf("P462 = %q", got)
	}
}

// The file of the first implementation (one server_uuid) reads as a list of
// one.
func TestNoteOldFormatReadsAsOneEntry(t *testing.T) {
	r := newLGRig(t, nil)
	putRawNote(t, r.dir, leftoverUUID+"\n")
	wantNoteUUIDs(t, r.dir, leftoverUUID)
}

// Two different leftover markers, one after the other: both server_uuids are
// kept, in order, in a root-owned file nobody else can write.
func TestNoteTwoUUIDsBothKept(t *testing.T) {
	ctx := context.Background()
	r := newLGRig(t, nil)
	r.f.ro, r.f.sro = true, true
	s := newLeftSeam(t, leftoverU())
	if err := r.d.GuardTick(ctx, lgNow); err != nil {
		t.Fatal(err)
	}
	wantNoteUUIDs(t, r.dir, leftoverUUID)
	s.mu.Lock()
	s.marker = mysql.PromoteMarker{Kind: mysql.MarkerLock, UUID: noteUUID2, Nonce: "1a2b3c4d5e6f7081", Boot: 1700000000, Lease: true}
	s.mu.Unlock()
	if err := r.d.GuardTick(ctx, lgNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	wantNoteUUIDs(t, r.dir, leftoverUUID, noteUUID2)
	fi, err := os.Lstat(noteFile(r))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		t.Errorf("note mode %v: group or others can write it", fi.Mode())
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Geteuid() {
		t.Errorf("note owned by %d, want %d", st.Uid, os.Geteuid())
	}
	if s.kind() != int(mysql.MarkerNobody) {
		t.Error("dbp-nobody not written for the second marker")
	}
}

// Every form of a note that cannot be read stands, carries why (with the
// fix the read names), and is never rewritten: a partly readable note keeps
// its entries, and dbp-nobody is not written for a new marker over it.
func TestNoteUnreadableFormsKeepEntries(t *testing.T) {
	type form struct {
		name    string
		mk      func(t *testing.T, path string)
		keeps   []string
		errPart string
	}
	forms := []form{
		{"garbage", func(t *testing.T, p string) { os.WriteFile(p, []byte("not a uuid\n"), 0o644) }, nil, "bukan server_uuid"},
		{"partly readable", func(t *testing.T, p string) {
			os.WriteFile(p, []byte(leftoverUUID+"\nnot a uuid\n"), 0o644)
		}, []string{leftoverUUID}, "bukan server_uuid"},
		{"empty", func(t *testing.T, p string) { os.WriteFile(p, nil, 0o644) }, nil, "kosong"},
		{"group write", func(t *testing.T, p string) {
			os.WriteFile(p, []byte(leftoverUUID+"\n"), 0o666)
			os.Chmod(p, 0o666)
		}, nil, "chmod 0644"},
		{"directory", func(t *testing.T, p string) { os.Mkdir(p, 0o755) }, nil, "berkas biasa"},
		{"symlink", func(t *testing.T, p string) {
			target := filepath.Join(t.TempDir(), "elsewhere")
			os.WriteFile(target, []byte(leftoverUUID+"\n"), 0o644)
			os.Symlink(target, p)
		}, nil, "berkas biasa"},
	}
	if os.Geteuid() == 0 {
		forms = append(forms, form{"wrong owner", func(t *testing.T, p string) {
			os.WriteFile(p, []byte(leftoverUUID+"\n"), 0o644)
			os.Chown(p, 65534, 65534)
		}, nil, "chown root:root"})
	}
	for _, f := range forms {
		t.Run(f.name, func(t *testing.T) {
			r := newLGRig(t, nil)
			r.f.ro, r.f.sro = true, true
			path := noteFile(r)
			f.mk(t, path)
			n, stands := readNote(t, r.dir)
			if !stands || n.Err == nil || !strings.Contains(n.Err.Error(), f.errPart) || strings.Join(n.UUIDs, ",") != strings.Join(f.keeps, ",") {
				t.Fatalf("note = %+v, stands %v; want present, unreadable (%q), keeping %q", n, stands, f.errPart, f.keeps)
			}
			// M-3: the text carries why, in place of what it cannot name.
			if want := "catatan tidak bisa dibaca (" + n.Err.Error() + ")"; !strings.Contains(mysql.LeftoverNoteText(n), want) {
				t.Errorf("P462 = %q, want it to carry %q", mysql.LeftoverNoteText(n), want)
			}
			before, _ := os.ReadFile(path)
			s := newLeftSeam(t, mysql.PromoteMarker{Kind: mysql.MarkerLock, UUID: noteUUID2, Nonce: "1a2b3c4d5e6f7081", Boot: 1700000000, Lease: true})
			_ = r.d.GuardTick(context.Background(), lgNow)
			if got := s.writes(); len(got) != 0 {
				t.Errorf("dbp-nobody was sent over a note that cannot be added to: %q", got)
			}
			if after, _ := os.ReadFile(path); string(after) != string(before) {
				t.Errorf("the note was rewritten: %q -> %q", before, after)
			}
		})
	}
}

// I-3: flags that cannot be read before dbp-nobody write neither the note nor
// dbp-nobody; the next round tries again.
func TestNoteFlagsUnreadableBeforeNobodyWritesNothing(t *testing.T) {
	r := newLGRig(t, nil)
	r.f.ro, r.f.sro = false, false
	s := newLeftSeam(t, leftoverU())
	armLeftover(t, r.dir)
	// The guard's own read of the flags (leftoverMarker) works; every later
	// one fails.
	reads := 0
	r.f.queryHook = func(_ int64, q string) {
		if q != "SELECT @@global.read_only, @@global.super_read_only" {
			return
		}
		r.f.mu.Lock()
		defer r.f.mu.Unlock()
		reads++
		if reads > 1 {
			r.f.flagsErr = fmt.Errorf("read timeout (test)")
		}
	}
	_ = r.d.GuardTick(context.Background(), lgNow)
	if got := s.writes(); len(got) != 0 {
		t.Errorf("dbp-nobody was sent with the flags unread: %q", got)
	}
	wantNoteUUIDs(t, r.dir)
	if st := r.d.LeftoverStatus(false, false); !strings.Contains(st, "read timeout (test)") {
		t.Errorf("status %q does not carry the read's error", st)
	}
	// The next round, with the flags readable and M writable: dbp-nobody, no note.
	r.f.mu.Lock()
	r.f.flagsErr = nil
	r.f.mu.Unlock()
	r.f.queryHook = nil
	_ = r.d.GuardTick(context.Background(), lgNow.Add(time.Hour))
	if s.kind() != int(mysql.MarkerNobody) {
		t.Error("dbp-nobody not written on the next round")
	}
	wantNoteUUIDs(t, r.dir)
}

// M-4: writable when read, read-only once dbp-nobody landed (or the read
// after it fails): the note is written then.
func TestNoteWritableToReadOnlyAcrossNobody(t *testing.T) {
	for _, after := range []string{"read-only", "unreadable"} {
		t.Run(after, func(t *testing.T) {
			r := newLGRig(t, nil)
			r.f.ro, r.f.sro = false, false
			newLeftSeam(t, leftoverU())
			restore := mysql.SetMarkPromoteOpt(func(_ context.Context, _ *sql.DB, name string, _ bool) error {
				if name == mysql.NobodyMarker {
					r.f.mu.Lock()
					if after == "read-only" {
						r.f.ro, r.f.sro = true, true
					} else {
						r.f.flagsErr = fmt.Errorf("read timeout (test)")
					}
					r.f.mu.Unlock()
				}
				return nil
			})
			defer restore()
			_ = r.d.GuardTick(context.Background(), lgNow)
			wantNoteUUIDs(t, r.dir, leftoverUUID)
		})
	}
}

// preflightReads answers the preflight's reads before the leftover step on
// r's fake: the claim is free, persisted_globals_load is ON, no backup lock.
func preflightReads(t *testing.T, r *lgRig) {
	t.Helper()
	r.f.extra = func(_ int64, q string, _ []driver.NamedValue) (driver.Rows, bool) {
		switch q {
		case "SELECT IS_FREE_LOCK(?)", "SELECT @@global.persisted_globals_load":
			return &fakeRows{cols: []string{"v"}, rows: [][]driver.Value{{int64(1)}}}, true
		}
		return nil, false
	}
	t.Cleanup(mysql.SetBackupHolderRead(func(context.Context, mysql.RowQuerier) (uint64, string, bool, error) {
		return 0, "", false, nil
	}))
}

// C-1: the preflight checks the note under the flock before and after the
// leftover step: a note that stands before (the guard wrote it after
// lockForPromote's first check) and one the step writes are P465, and the
// lock goes no further. A leftover on a writable M writes no note and the
// lock goes on.
func TestLockPreflightUnderNote(t *testing.T) {
	ctx := context.Background()
	what := "promote ke " + fix1Key
	t.Run("standing before the flock", func(t *testing.T) {
		r := newLGRig(t, nil)
		putRawNote(t, r.dir, leftoverUUID+"\n")
		s := newLeftSeam(t, mysql.PromoteMarker{Kind: mysql.MarkerNobody})
		db, _ := r.h.Open(ctx)
		defer db.Close()
		err := r.d.LockPreflight(ctx, db, fix1Key)
		if err == nil || err.Error() != p465(what, leftoverUUID) {
			t.Errorf("preflight = %v, want P465", err)
		}
		if got := s.writes(); len(got) != 0 {
			t.Errorf("marker writes %q, want none", got)
		}
	})
	t.Run("written inside it by the leftover step", func(t *testing.T) {
		r := newLGRig(t, nil)
		preflightReads(t, r)
		r.f.ro, r.f.sro = true, true
		s := newLeftSeam(t, leftoverU())
		db, _ := r.h.Open(ctx)
		defer db.Close()
		err := r.d.LockPreflight(ctx, db, fix1Key)
		if err == nil || err.Error() != p465(what, leftoverUUID) {
			t.Errorf("preflight = %v, want P465", err)
		}
		wantNoteUUIDs(t, r.dir, leftoverUUID)
		if s.kind() != int(mysql.MarkerNobody) {
			t.Error("the leftover marker was not replaced")
		}
	})
	t.Run("leftover on a writable master: no note, the lock goes on", func(t *testing.T) {
		r := newLGRig(t, nil)
		preflightReads(t, r)
		newLeftSeam(t, leftoverU())
		// The -u was armed before its GRANT (Invariant A, ruling R284 §7),
		// and MySQL was not started since: A4, not Rule A-boot.
		armLeftover(t, r.dir)
		db, _ := r.h.Open(ctx)
		defer db.Close()
		if err := r.d.LockPreflight(ctx, db, fix1Key); err != nil {
			t.Errorf("preflight = %v, want nil", err)
		}
		wantNoteUUIDs(t, r.dir)
		wantArmed(t, r.dir)
	})
	t.Run("lockForPromote's first check", func(t *testing.T) {
		r := newLGRig(t, nil)
		putRawNote(t, r.dir, leftoverUUID+"\n"+noteUUID2+"\n")
		resp := dispatchOn(t, r.reg, "mysql.lockForPromote", proto.LockForPromoteParams{Candidate: proto.PeerCred{Host: "10.0.0.7", Port: 3306, User: "dbpanel_repl", Password: "x"}, TimeoutSec: 60})
		if resp.OK || resp.Error.Message != p465(what, leftoverUUID+", "+noteUUID2) {
			t.Errorf("lockForPromote = %+v, want P465 with both uuids", resp.Error)
		}
	})
}

// I-1: every writer that replaces a leftover -u marker on a read-only master
// with no lock file writes the note first: the load-marker step, the
// lock/replica paths' nobody first, root's lock-master marker step and
// set-role's marker step.
func TestEveryLeftoverWriterWritesNote(t *testing.T) {
	ctx := context.Background()
	liftLock := func(t *testing.T) string { return filepath.Join(t.TempDir(), "lift.lock") }
	cases := []struct {
		name string
		run  func(t *testing.T, r *lgRig, db *sql.DB) error
	}{
		{"checkLoadMarker (master branch)", func(t *testing.T, r *lgRig, db *sql.DB) error {
			gen, err := r.d.Pins().SetLoadMarkerPending()
			if err != nil {
				t.Fatal(err)
			}
			return r.d.CheckLoadMarker(ctx, db, gen)
		}},
		{"nobodyBeforeLock", func(t *testing.T, r *lgRig, db *sql.DB) error { return r.d.NobodyBeforeLock(ctx, db) }},
		{"LockMasterMarker", func(t *testing.T, r *lgRig, db *sql.DB) error {
			_, _, readErr, err := mysql.LockMasterMarker(ctx, db, r.d.Pins(), liftLock(t))
			if readErr != nil {
				t.Fatal(readErr)
			}
			// The note it wrote refuses the lock (P465).
			if err == nil || err.Error() != p465("lock-master", leftoverUUID) {
				t.Errorf("LockMasterMarker = %v, want P465", err)
			}
			return nil
		}},
		{"ResetMarkerBeforeRoleChange", func(t *testing.T, r *lgRig, db *sql.DB) error {
			return mysql.ResetMarkerBeforeRoleChange(ctx, r.h, r.d.Pins(), liftLock(t))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newLGRig(t, nil)
			r.f.ro, r.f.sro = true, true
			s := newLeftSeam(t, leftoverU())
			var noteAtWrite bool
			restore := mysql.SetMarkPromoteOpt(func(_ context.Context, _ *sql.DB, name string, _ bool) error {
				if name == mysql.NobodyMarker {
					_, noteAtWrite = readNote(t, r.dir)
					s.mu.Lock()
					s.marker = mysql.PromoteMarker{Kind: mysql.MarkerNobody}
					s.mu.Unlock()
				}
				return nil
			})
			defer restore()
			db, _ := r.h.Open(ctx)
			defer db.Close()
			if err := tc.run(t, r, db); err != nil {
				t.Fatalf("run: %v", err)
			}
			if s.kind() != int(mysql.MarkerNobody) {
				t.Fatal("dbp-nobody not written")
			}
			if !noteAtWrite {
				t.Error("the note did not stand when dbp-nobody was written")
			}
			wantNoteUUIDs(t, r.dir, leftoverUUID)
		})
	}
}

// lock-master's second hold reads the note again: one written between the
// holds leaves no lock file.
func TestLockMasterWriteLockRefusesUnderNote(t *testing.T) {
	ctx := context.Background()
	r := newLGRig(t, nil)
	newLeftSeam(t, mysql.PromoteMarker{Kind: mysql.MarkerNobody})
	putRawNote(t, r.dir, leftoverUUID+"\n")
	db, _ := r.h.Open(ctx)
	defer db.Close()
	_, written, _, err := mysql.LockMasterWriteLock(ctx, db, r.d.Pins(), filepath.Join(t.TempDir(), "lift.lock"),
		mysql.PromoteLock{Candidate: mysql.CLILockCandidate, Deadline: lgNow.Add(time.Hour)})
	if written || err == nil || err.Error() != p465("lock-master", leftoverUUID) {
		t.Errorf("LockMasterWriteLock = written %v, %v; want P465 and no lock file", written, err)
	}
	if _, ok := r.lock(); ok {
		t.Error("a lock file was written beside the note")
	}
}

// I-2: a server that is not master answers P466 to mysql.setReadOnly{off};
// a master answers P462.
func TestSetReadOnlyOffUnderNoteByRole(t *testing.T) {
	for _, role := range []string{"master", "unassigned", "replica", "quarantined"} {
		t.Run(role, func(t *testing.T) {
			r := newOGRigRole(t, role, "")
			putRawNote(t, r.dir, leftoverUUID+"\n")
			want := p466(leftoverUUID)
			if role == "master" {
				want = fmt.Sprintf(wantP462, leftoverUUID, leftoverUUID)
			}
			r.wantError(r.setRO(), want)
			r.wantNothingOpened(role)
		})
	}
}

// The deadline guard and openAndRemove (mysql.unlockPromote) under a note,
// with a candidate's lock file standing beside it: nothing opens, the lock
// stays.
func TestDeadlineGuardAndOpenAndRemoveUnderNote(t *testing.T) {
	r := newOGRig(t)
	r.lockFor(nil)
	putRawNote(t, r.dir, leftoverUUID+"\n")
	if err := r.d.GuardTick(context.Background(), lgNow); err != nil {
		t.Fatalf("GuardTick: %v", err)
	}
	r.wantNothingOpened("deadline guard")
	if _, ok := r.lock(); !ok {
		t.Error("the deadline guard removed the lock file")
	}
	resp := r.unlock()
	if resp.OK || !strings.Contains(errText(resp), leftoverUUID) {
		t.Errorf("unlockPromote = %+v, want the note's refusal", resp)
	}
	r.wantNothingOpened("unlockPromote")
	if _, ok := r.lock(); !ok {
		t.Error("unlockPromote removed the lock file")
	}
	wantNoteUUIDs(t, r.dir, leftoverUUID)
}

// The restart rule under a note (R280): a pinned master holding the note
// with OFF stored from an earlier opening is locked ON/ON, stored, before
// MySQL is restarted, and checked again after the start (P433). Without a
// note a master is not touched.
func TestRestartMasterUnderNoteLocksFirst(t *testing.T) {
	t.Run("note: stored ON/ON before the restart", func(t *testing.T) {
		f := newLdFake(true, true, "OFF", "OFF")
		r := newLdRig(t, "master", f)
		putRawNote(t, r.dir, leftoverUUID+"\n")
		r.d.Pins().GrantRestart(true)
		resp := r.dispatch("mysql.restart", nil)
		if !resp.OK {
			t.Fatalf("restart = %+v", resp.Error)
		}
		log := f.logged()
		lock, rs := firstOf(log, "SET PERSIST super_read_only = ON"), firstOf(log, restartMarker)
		if lock < 0 || rs < 0 || lock > rs {
			t.Errorf("the lock does not come before the restart: %q", log)
		}
		if ro, sro, stRO, stSRO := f.flags(); !ro || !sro || stRO != "ON" || stSRO != "ON" {
			t.Errorf("flags = %v/%v stored %q/%q, want ON/ON stored ON/ON", ro, sro, stRO, stSRO)
		}
	})
	t.Run("note: writable after the start is locked again", func(t *testing.T) {
		f := newLdFake(true, true, "ON", "ON")
		r := newLdRig(t, "master", f)
		putRawNote(t, r.dir, leftoverUUID+"\n")
		r.d.Pins().GrantRestart(true)
		r.h.onRestart = func() { f.setFlags(false, false) }
		resp := r.dispatch("mysql.restart", nil)
		if !resp.OK {
			t.Fatalf("restart = %+v", resp.Error)
		}
		if ro, sro, _, _ := f.flags(); !ro || !sro {
			t.Errorf("flags after the answer = %v/%v, want ON/ON", ro, sro)
		}
	})
	t.Run("note: cannot be locked, P432 and no restart", func(t *testing.T) {
		f := newLdFake(true, true, "OFF", "OFF")
		f.failStmt["SET PERSIST super_read_only = ON"] = fmt.Errorf("kunci gagal")
		r := newLdRig(t, "master", f)
		putRawNote(t, r.dir, leftoverUUID+"\n")
		r.d.Pins().GrantRestart(true)
		resp := r.dispatch("mysql.restart", nil)
		if resp.OK || !strings.HasPrefix(resp.Error.Message, "perintah mysql.restart ditolak: server ini master yang memegang catatan bahwa kandidat promote mungkin sudah membuka tulis, dan agent tidak bisa memastikan") {
			t.Errorf("restart = %+v, want P432", resp.Error)
		}
		if firstOf(f.logged(), restartMarker) >= 0 {
			t.Error("MySQL was restarted")
		}
	})
	t.Run("no note: a master is not touched", func(t *testing.T) {
		f := newLdFake(true, true, "OFF", "OFF")
		r := newLdRig(t, "master", f)
		r.d.Pins().GrantRestart(true)
		if resp := r.dispatch("mysql.restart", nil); !resp.OK {
			t.Fatalf("restart = %+v", resp.Error)
		}
		if len(f.persists()) != 0 {
			t.Errorf("a master with no note was locked: %q", f.persists())
		}
	})
}
