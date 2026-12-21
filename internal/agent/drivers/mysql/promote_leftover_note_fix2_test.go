package mysql_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Fix round 2 of the leftover-candidate note (ruling R282): a marker that
// cannot be read is never replaced without the note on a server not known to
// be writable (N-1); rows that do not make one marker note every -u marker
// among them (N-1); a note that cannot be written after dbp-nobody landed is
// kept and retried (N-7); and the restart rule keys on the marker itself
// (N-2), with P431's master form (N-4).

// wantNoteUnread is the start of the cause when the marker cannot be read on
// a server not known to be writable.
const wantNoteUnread = "tanda kunci promote tidak terbaca untuk dicatat: "

// countingRead installs a marker read that answers m for the first ok reads
// and err after them; it returns how many reads were made.
func countingRead(t *testing.T, m mysql.PromoteMarker, ok int, err error) func() int {
	t.Helper()
	var mu sync.Mutex
	n := 0
	t.Cleanup(mysql.SetReadOwnMarker(func(context.Context, *sql.DB) (mysql.PromoteMarker, error) {
		mu.Lock()
		defer mu.Unlock()
		n++
		if n > ok {
			return mysql.PromoteMarker{}, err
		}
		return m, nil
	}))
	return func() int {
		mu.Lock()
		defer mu.Unlock()
		return n
	}
}

// markerWriters are the writers that go through the note helper on a pinned
// master with no lock file; each returns what it returned for the marker.
func markerWriters(t *testing.T) []struct {
	name string
	run  func(t *testing.T, r *lgRig, db *sql.DB) error
} {
	ctx := context.Background()
	liftLock := func(t *testing.T) string { return filepath.Join(t.TempDir(), "lift.lock") }
	return []struct {
		name string
		run  func(t *testing.T, r *lgRig, db *sql.DB) error
	}{
		{"load step", func(t *testing.T, r *lgRig, db *sql.DB) error {
			gen, err := r.d.Pins().SetLoadMarkerPending()
			if err != nil {
				t.Fatal(err)
			}
			return r.d.CheckLoadMarker(ctx, db, gen)
		}},
		{"set-role", func(t *testing.T, r *lgRig, db *sql.DB) error {
			return mysql.ResetMarkerBeforeRoleChange(ctx, r.h, r.d.Pins(), liftLock(t))
		}},
		{"lock-master marker", func(t *testing.T, r *lgRig, db *sql.DB) error {
			_, _, readErr, err := mysql.LockMasterMarker(ctx, db, r.d.Pins(), liftLock(t))
			return errors.Join(readErr, err)
		}},
	}
}

// N-1: on a read-only master (or one whose flags cannot be read) a marker
// read that fails in the helper writes neither dbp-nobody nor the note, and
// is an error; on a writable master the write goes on.
func TestNoteMarkerUnreadOnReadOnlyWritesNothing(t *testing.T) {
	readErr := errors.New("read timeout (test)")
	for _, w := range markerWriters(t) {
		for _, flags := range []string{"read-only", "unreadable", "writable"} {
			t.Run(w.name+"/"+flags, func(t *testing.T) {
				r := newLGRig(t, nil)
				switch flags {
				case "read-only":
					r.f.ro, r.f.sro = true, true
				case "unreadable":
					r.f.flagsErr = errors.New("flags timeout (test)")
				}
				s := newLeftSeam(t, mysql.PromoteMarker{})
				s.readErr = readErr
				db, _ := r.h.Open(context.Background())
				defer db.Close()
				err := w.run(t, r, db)
				wantNoteUUIDs(t, r.dir)
				if flags == "writable" {
					if got := s.writes(); len(got) != 1 || got[0] != mysql.NobodyMarker {
						t.Errorf("writes %q on a writable master, want dbp-nobody", got)
					}
					return
				}
				if got := s.writes(); len(got) != 0 {
					t.Errorf("dbp-nobody sent over a marker that cannot be read: %q", got)
				}
				if err == nil || !strings.Contains(err.Error(), wantNoteUnread) || !strings.Contains(err.Error(), "read timeout (test)") {
					t.Errorf("error = %v, want the marker's read error", err)
				}
			})
		}
	}
}

// N-1 (i): the guard read the -u marker twice and decided it is left over;
// the helper's own read then fails on a read-only master: nothing is
// written, the status says why, and a later round that reads it replaces it
// with the note first.
func TestNoteGuardThirdReadFailsWritesNothing(t *testing.T) {
	r := newLGRig(t, nil)
	r.f.ro, r.f.sro = true, true
	s := newLeftSeam(t, leftoverU())
	reads := countingRead(t, leftoverU(), 2, errors.New("read timeout (test)"))
	_ = r.d.GuardTick(context.Background(), lgNow)
	if reads() != 3 {
		t.Fatalf("marker reads = %d, want 3", reads())
	}
	if got := s.writes(); len(got) != 0 {
		t.Errorf("dbp-nobody sent over a marker that cannot be read: %q", got)
	}
	wantNoteUUIDs(t, r.dir)
	if st := r.d.LeftoverStatus(true, true); !strings.Contains(st, "read timeout (test)") {
		t.Errorf("status %q does not carry the read's error", st)
	}
	countingRead(t, leftoverU(), 100, nil)
	_ = r.d.GuardTick(context.Background(), lgNow.Add(time.Hour))
	wantNoteUUIDs(t, r.dir, leftoverUUID)
	if got := s.writes(); len(got) != 1 || got[0] != mysql.NobodyMarker {
		t.Errorf("writes %q on the later round, want dbp-nobody", got)
	}
}

// N-1 (iii): the preflight refuses (P416c) when the marker cannot be read on
// a read-only master or one whose flags cannot be read: no marker written,
// no lock. A writable master goes on as before.
func TestLockPreflightMarkerUnread(t *testing.T) {
	ctx := context.Background()
	for _, flags := range []string{"read-only", "unreadable", "writable"} {
		t.Run(flags, func(t *testing.T) {
			r := newLGRig(t, nil)
			preflightReads(t, r)
			s := newLeftSeam(t, mysql.PromoteMarker{})
			s.readErr = errors.New("read timeout (test)")
			switch flags {
			case "read-only":
				r.f.ro, r.f.sro = true, true
			case "unreadable":
				r.f.flagsErr = errors.New("flags timeout (test)")
			}
			db, _ := r.h.Open(ctx)
			defer db.Close()
			err := r.d.LockPreflight(ctx, db, fix1Key)
			if got := s.writes(); len(got) != 0 {
				t.Errorf("marker writes %q, want none", got)
			}
			if flags == "writable" {
				if err != nil {
					t.Errorf("preflight = %v on a writable master, want nil", err)
				}
				return
			}
			const head = "master ini tidak dikunci dan tetap bisa ditulis; promote dibatalkan: tanda kunci promote di MySQL server ini tidak bisa ditulis ("
			if err == nil || !strings.HasPrefix(err.Error(), head) || !strings.Contains(err.Error(), "read timeout (test)") {
				t.Errorf("preflight = %v, want P416c with the read's error", err)
			}
			wantNoteUUIDs(t, r.dir)
		})
	}
}

// N-1: rows read whole that do not make one marker (two markers, rows that
// differ) with a -u marker among them, on a read-only master: its
// server_uuid is noted before dbp-nobody. Rows that cannot all be named are
// the unread case: nothing is written.
func TestNoteMarkerShapeNotesEveryU(t *testing.T) {
	uName := mysql.LockMarkerNameU(leftoverUUID, leftoverNonce, 1700000000)
	u2Name := mysql.LockMarkerNameU(noteUUID2, "1a2b3c4d5e6f7081", 1700000000)
	cases := []struct {
		name  string
		shape error
		want  []string
	}{
		{"two markers in one account", mysql.NewMarkerShape(errors.New("2 tanda kunci promote di satu akun"), []string{mysql.NobodyMarker, uName}, true), []string{leftoverUUID}},
		{"rows that differ, two -u", mysql.NewMarkerShape(errors.New("tanda kunci berbeda"), []string{uName, u2Name}, true), []string{leftoverUUID, noteUUID2}},
		{"no -u among them", mysql.NewMarkerShape(errors.New("tanda kunci berbeda"), []string{mysql.NobodyMarker, "dbp-zz"}, true), nil},
		{"cannot all be named", mysql.NewMarkerShape(errors.New("2 tanda kunci promote di satu akun"), []string{mysql.NobodyMarker}, false), nil},
	}
	for _, w := range markerWriters(t) {
		for _, c := range cases {
			t.Run(w.name+"/"+c.name, func(t *testing.T) {
				r := newLGRig(t, nil)
				r.f.ro, r.f.sro = true, true
				s := newLeftSeam(t, mysql.PromoteMarker{})
				s.readErr = c.shape
				var noteAtWrite []string
				restore := mysql.SetMarkPromoteOpt(func(_ context.Context, _ *sql.DB, name string, _ bool) error {
					if name == mysql.NobodyMarker {
						n, _ := readNote(t, r.dir)
						noteAtWrite = n.UUIDs
						s.mu.Lock()
						s.calls = append(s.calls, name)
						s.readErr = nil
						s.marker = mysql.PromoteMarker{Kind: mysql.MarkerNobody}
						s.mu.Unlock()
					}
					return nil
				})
				defer restore()
				db, _ := r.h.Open(context.Background())
				defer db.Close()
				err := w.run(t, r, db)
				if c.name == "cannot all be named" {
					if got := s.writes(); len(got) != 0 {
						t.Errorf("dbp-nobody sent over rows that cannot all be named: %q", got)
					}
					if err == nil || !strings.Contains(err.Error(), wantNoteUnread) {
						t.Errorf("error = %v, want the unread case", err)
					}
					wantNoteUUIDs(t, r.dir)
					return
				}
				if got := s.writes(); len(got) != 1 {
					t.Fatalf("writes %q, want dbp-nobody once", got)
				}
				if strings.Join(noteAtWrite, ",") != strings.Join(c.want, ",") {
					t.Errorf("note when dbp-nobody was written = %q, want %q", noteAtWrite, c.want)
				}
				wantNoteUUIDs(t, r.dir, c.want...)
				if w.name == "lock-master marker" && len(c.want) > 0 {
					if err == nil || err.Error() != p465("lock-master", strings.Join(c.want, ", ")) {
						t.Errorf("lock-master = %v, want P465", err)
					}
				}
			})
		}
	}
}

// N-7: writable when read, read-only once dbp-nobody landed, and the note
// cannot be written then: MySQL is left as it is, the error and the status
// name the candidate and the agent directory, and the next guard round
// writes the note.
func TestNoteWriteFailsAfterNobodyRetried(t *testing.T) {
	r := newLGRig(t, nil)
	r.f.ro, r.f.sro = false, false
	s := newLeftSeam(t, leftoverU())
	restore := mysql.SetMarkPromoteOpt(func(_ context.Context, _ *sql.DB, name string, _ bool) error {
		if name == mysql.NobodyMarker {
			s.mu.Lock()
			s.calls = append(s.calls, name)
			s.marker = mysql.PromoteMarker{Kind: mysql.MarkerNobody}
			s.mu.Unlock()
			r.f.mu.Lock()
			r.f.ro, r.f.sro = true, true
			r.f.mu.Unlock()
		}
		return nil
	})
	defer restore()
	// The note cannot be written: a directory stands in its place.
	if err := os.Mkdir(noteFile(r), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = r.d.GuardTick(context.Background(), lgNow)
	if got := s.writes(); len(got) != 1 {
		t.Fatalf("writes %q, want dbp-nobody once", got)
	}
	if got := r.d.Pins().PendingNote(); strings.Join(got, ",") != leftoverUUID {
		t.Errorf("pending = %q, want the candidate kept", got)
	}
	st := r.d.LeftoverStatus(true, true)
	if !strings.Contains(st, leftoverUUID) || !strings.Contains(st, r.dir) {
		t.Errorf("status %q does not name the candidate and the agent directory", st)
	}
	// The next round, with the note writable again.
	if err := os.Remove(noteFile(r)); err != nil {
		t.Fatal(err)
	}
	_ = r.d.GuardTick(context.Background(), lgNow.Add(time.Second))
	wantNoteUUIDs(t, r.dir, leftoverUUID)
	if got := r.d.Pins().PendingNote(); len(got) != 0 {
		t.Errorf("pending = %q after the note was written", got)
	}
	if got := s.writes(); len(got) != 1 {
		t.Errorf("writes %q, want no new marker write", got)
	}
	if st := r.d.LeftoverStatus(true, true); strings.Contains(st, leftoverUUID) {
		t.Errorf("status %q still names the candidate once noted", st)
	}
}

// wantP431Master is P431's first form on a master locked first because of
// the note or the leftover marker (R282, N-4).
func wantP431Master(cmd, ro, sro string, storedToo bool) string {
	tail := ""
	if storedToo {
		tail = "; juga sesudah MySQL dinyalakan ulang"
	}
	return fmt.Sprintf("server ini dikunci baca-saja penuh sebelum %s (sebelumnya read_only=%s, super_read_only=%s%s). "+
		"Akun MySQL dengan hak SUPER tidak lagi bisa menulis di server ini, karena server ini memegang catatan atau tanda kunci kandidat promote", cmd, ro, sro, tail)
}

// N-2: the restart rule on a pinned master keys on the marker itself, as
// the opening paths do: a leftover -u marker with no lock file of its nonce,
// or a marker that cannot be read, on a master that reads read-only (or whose
// flags cannot be read) is locked ON/ON, stored, before the restart, or
// refused (P432). The honest states are untouched.
func TestRestartMasterLeftoverMarkerLocksFirst(t *testing.T) {
	for _, form := range []string{"leftover -u", "marker unreadable"} {
		seam := func(t *testing.T) {
			s := newLeftSeam(t, leftoverU())
			if form == "marker unreadable" {
				s.readErr = errors.New("read timeout (test)")
			}
		}
		t.Run(form+": stored ON/ON before the restart", func(t *testing.T) {
			f := newLdFake(true, true, "OFF", "OFF")
			r := newLdRig(t, "master", f)
			seam(t)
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
		t.Run(form+": cannot be locked, P432 and no restart", func(t *testing.T) {
			f := newLdFake(true, true, "OFF", "OFF")
			f.failStmt["SET PERSIST super_read_only = ON"] = fmt.Errorf("kunci gagal")
			r := newLdRig(t, "master", f)
			seam(t)
			r.d.Pins().GrantRestart(true)
			resp := r.dispatch("mysql.restart", nil)
			if resp.OK || !strings.HasPrefix(resp.Error.Message, "perintah mysql.restart ditolak: server ini master yang memegang catatan atau tanda kunci kandidat promote") {
				t.Errorf("restart = %+v, want P432", resp.Error)
			}
			if firstOf(f.logged(), restartMarker) >= 0 {
				t.Error("MySQL was restarted")
			}
		})
	}
	honest := []struct {
		name string
		set  func(t *testing.T, r *ldRig)
		f    func() *ldFake
	}{
		{"marker dbp-nobody", func(t *testing.T, r *ldRig) { newLeftSeam(t, mysql.PromoteMarker{Kind: mysql.MarkerNobody}) },
			func() *ldFake { return newLdFake(true, true, "OFF", "OFF") }},
		{"the standing lock's own -u", func(t *testing.T, r *ldRig) {
			newLeftSeam(t, leftoverU())
			if err := r.d.Pins().WriteLock(mysql.PromoteLock{Candidate: fix1Key, Nonce: leftoverNonce, Deadline: time.Now().Add(time.Hour)}); err != nil {
				t.Fatal(err)
			}
		}, func() *ldFake { return newLdFake(true, true, "OFF", "OFF") }},
		{"leftover -u on a writable master", func(t *testing.T, r *ldRig) { newLeftSeam(t, leftoverU()) },
			func() *ldFake { return newLdFake(false, false, "OFF", "OFF") }},
	}
	for _, h := range honest {
		t.Run("untouched: "+h.name, func(t *testing.T) {
			f := h.f()
			r := newLdRig(t, "master", f)
			h.set(t, r)
			r.d.Pins().GrantRestart(true)
			if resp := r.dispatch("mysql.restart", nil); !resp.OK {
				t.Fatalf("restart = %+v", resp.Error)
			}
			if len(f.persists()) != 0 {
				t.Errorf("an honest master was locked: %q", f.persists())
			}
		})
	}
}

// N-4: a writable master locked before a restart because of the note says
// why in P431's master form, never "seperti seharusnya di replika".
func TestRestartMasterUnderNoteP431MasterForm(t *testing.T) {
	f := newLdFake(false, false, "OFF", "OFF")
	r := newLdRig(t, "master", f)
	newLeftSeam(t, mysql.PromoteMarker{Kind: mysql.MarkerNobody})
	putRawNote(t, r.dir, leftoverUUID+"\n")
	r.d.Pins().GrantRestart(true)
	resp := r.dispatch("mysql.restart", nil)
	if !resp.OK {
		t.Fatalf("restart = %+v", resp.Error)
	}
	if got, want := decode[proto.RestartResult](t, resp).Warning, wantP431Master("mysql.restart", "OFF", "OFF", true); !strings.HasPrefix(got, want) {
		t.Errorf("warning = %q, want it to start with %q", got, want)
	}
}
