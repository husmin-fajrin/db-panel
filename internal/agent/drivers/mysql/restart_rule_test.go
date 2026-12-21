package mysql_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Rule R (ruling R284 section 2): mysql.restart on a server that holds, or
// may be beside, a candidate that has opened stores read-only ON/ON first or
// is refused (P432) before MySQL stops. Against the scripted MySQL of
// load_rule_test.go: no mysqld.

// The texts of ruling R284 section 5, typed here on their own.
const (
	wantWordsNotedMaster        = "master yang memegang catatan bahwa kandidat promote mungkin sudah membuka tulis"
	wantWordsNotedFormer        = "bekas master yang memegang catatan bahwa kandidat promote mungkin sudah membuka tulis"
	wantWordsArmedUnreadMaster  = "master yang daftar tanda kunci promote-nya di direktori agent tidak bisa dibaca"
	wantWordsArmedUnreadFormer  = "bekas master yang daftar tanda kunci promote-nya di direktori agent tidak bisa dibaca"
	wantWordsLockFile           = "master yang sedang dikunci untuk promote"
	wantWordsU                  = "master yang memegang tanda kunci kandidat promote tanpa berkas kunci"
	wantWordsArmedMaster        = "master yang tanda kunci kandidat promote-nya belum dipastikan sudah diganti"
	wantWordsArmedFormer        = "bekas master yang tanda kunci kandidat promote-nya belum dipastikan sudah diganti"
	wantWhyNote                 = "karena server ini memegang catatan bahwa kandidat promote mungkin sudah membuka tulis"
	wantWhyArmed                = "karena tanda kunci kandidat promote di server ini belum dipastikan sudah diganti"
	wantWhyArmedUnread          = "karena daftar tanda kunci promote di direktori agent tidak bisa dibaca"
	wantWhyLockFile             = "karena server ini sedang dikunci untuk promote"
	wantWhyU                    = "karena server ini memegang tanda kunci kandidat promote tanpa berkas kunci"
	wantWhyMarker               = "karena tanda kunci promote server ini tidak bisa dibaca"
	wantP472Format              = "Jangan nyalakan MySQL server ini dengan tangan sebelum memastikan bahwa setiap server dengan server_uuid %s mati atau tidak bisa ditulis (SELECT @@GLOBAL.server_uuid, @@GLOBAL.read_only, @@GLOBAL.super_read_only; di server itu menjawab 1 1): tanpa agent, MySQL server ini bisa menyala bisa ditulis di samping server itu. Bila MySQL server ini berjalan tetapi agent tidak bisa masuk, perbaiki sebab yang disebut (misalnya terlalu banyak sambungan), atau di panel: buka halaman server ini, buka Hubungkan ulang di kartu MySQL (bila tidak ada tombol itu, formulir Hubungkan MySQL sudah terbuka), isi Pengguna MySQL dan Kata sandi dengan akun admin MySQL yang bisa masuk (misalnya panel_admin; cara membuatnya ada di Panduan, bagian Memperbaiki baris merah), lalu tekan Hubungkan MySQL, lalu ulangi langkah ini. Bila MySQL server ini mati, nyalakan sesudah pemeriksaan itu, lalu ulangi langkah ini."
	wantP472FormatQuarantined   = "Jangan nyalakan MySQL server ini dengan tangan sebelum memastikan bahwa setiap server dengan server_uuid %s mati atau tidak bisa ditulis (SELECT @@GLOBAL.server_uuid, @@GLOBAL.read_only, @@GLOBAL.super_read_only; di server itu menjawab 1 1): tanpa agent, MySQL server ini bisa menyala bisa ditulis di samping server itu. Bila MySQL server ini berjalan tetapi agent tidak bisa masuk, perbaiki sebab yang disebut (misalnya terlalu banyak sambungan), atau jalankan di server ini sudo dbpanel agent reset-admin, lalu ulangi langkah ini. Bila MySQL server ini mati, nyalakan sesudah pemeriksaan itu, lalu ulangi langkah ini."
	wantP432RestartPrefixFormat = "perintah mysql.restart ditolak: server ini %s, "
)

// wantP431Why is P431's first form with its last clause why.
func wantP431Why(cmd, ro, sro string, storedToo bool, why string) string {
	tail := ""
	if storedToo {
		tail = "; juga sesudah MySQL dinyalakan ulang"
	}
	return fmt.Sprintf("server ini dikunci baca-saja penuh sebelum %s (sebelumnya read_only=%s, super_read_only=%s%s). "+
		"Akun MySQL dengan hak SUPER tidak lagi bisa menulis di server ini, %s", cmd, ro, sro, tail, why)
}

// downHost is an ldHost whose MySQL login fails (err).
type downHost struct {
	*ldHost
	err error
}

func (h *downHost) Open(context.Context) (*sql.DB, error) { return nil, h.err }

// rrRig is an ldRig of role over f, granted its restart.
func rrRig(t *testing.T, role string, f *ldFake) *ldRig {
	t.Helper()
	r := newLdRig(t, role, f)
	r.d.Pins().GrantRestart(role == "master")
	return r
}

// rrRestarted reports whether the service restarted MySQL.
func rrRestarted(f *ldFake) bool { return firstOf(f.logged(), restartMarker) >= 0 }

// lockedFirst fails the test unless ON/ON was stored before the restart.
func lockedFirst(t *testing.T, f *ldFake) {
	t.Helper()
	log := f.logged()
	lock, rs := firstOf(log, "SET PERSIST super_read_only = ON"), firstOf(log, restartMarker)
	if lock < 0 || rs < 0 || lock > rs {
		t.Errorf("the lock does not come before the restart: %q", log)
	}
}

// armedAtT is the arming time of the tests: MySQL started at it reads as
// "not started since".
var armedAtT = time.Unix(armBootSec, 0)

// bootBeforeAfter answers MySQL's start time: before until the restart,
// after it once the service restarted MySQL.
func bootBeforeAfter(t *testing.T, f *ldFake, before, after int64) {
	t.Helper()
	t.Cleanup(mysql.SetReadBootDB(func(context.Context, *sql.DB) (int64, error) {
		if rrRestarted(f) {
			return after, nil
		}
		return before, nil
	}))
}

// MySQL cannot be logged into, armed(K) with no lock file: covered, and the
// lock cannot be stored: P432 with P472 as its exit, MySQL not restarted.
func TestRestartMasterArmedLoginFailsP432(t *testing.T) {
	f := newLdFake(true, true, "OFF", "OFF")
	r := rrRig(t, "master", f)
	putArmed(t, r.dir, armLine(leftoverNonce, armUUID, armedAtT))
	r.d.Host = &downHost{ldHost: r.h, err: &mysql.LoginError{Err: errors.New("Error 1040: Too many connections")}}
	resp := r.dispatch("mysql.restart", nil)
	if resp.OK {
		t.Fatal("restart answered OK")
	}
	msg := resp.Error.Message
	if want := fmt.Sprintf(wantP432RestartPrefixFormat, wantWordsArmedMaster); !strings.HasPrefix(msg, want) {
		t.Errorf("restart = %q, want it to start with %q", msg, want)
	}
	if want := fmt.Sprintf(wantP472Format, armUUID); !strings.HasSuffix(msg, want) {
		t.Errorf("restart = %q, want P472 as its exit", msg)
	}
	if strings.Contains(msg, wantExitUnread) {
		t.Errorf("restart = %q still names the unread exit", msg)
	}
	if rrRestarted(f) {
		t.Error("MySQL was restarted")
	}
}

// P472 names the exit that exists on the server's role (ruling R289): on a
// quarantined server the root command reset-admin, which refuses on every
// other role; on any other role, or when the pinned role cannot be read, the
// panel's Hubungkan MySQL, which stores a working account on every role.
func TestP472ExitPerRole(t *testing.T) {
	for _, c := range []struct {
		name, role string
		want       string
	}{
		{"master", "master", wantP472Format},
		{"unassigned", "unassigned", wantP472Format},
		{"replica", "replica", wantP472Format},
		{"quarantined", "quarantined", wantP472FormatQuarantined},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newLdFake(true, true, "OFF", "OFF")
			r := rrRig(t, c.role, f)
			putNoteLd(t, r.dir, armUUID)
			r.d.Host = &downHost{ldHost: r.h, err: &mysql.LoginError{Err: errors.New("Error 1040: Too many connections")}}
			resp := r.dispatch("mysql.restart", nil)
			if resp.OK {
				t.Fatal("restart answered OK")
			}
			msg := resp.Error.Message
			if want := fmt.Sprintf(c.want, armUUID); !strings.HasSuffix(msg, want) {
				t.Errorf("restart = %q\nwant it to end with %q", msg, want)
			}
			if c.want == wantP472Format && strings.Contains(msg, "reset-admin") {
				t.Errorf("restart = %q names reset-admin, which refuses on this role", msg)
			}
			if rrRestarted(f) {
				t.Error("MySQL was restarted")
			}
		})
	}
}

// The role P472 is built for is the agent's own pinned role: only the exact
// role "quarantined" gets reset-admin; an empty, unknown or unreadable role
// (restartScope reports it as unassigned) gets the panel form, never a
// command that may refuse.
func TestP472BuilderRoleForms(t *testing.T) {
	for role, want := range map[string]string{
		"quarantined": wantP472FormatQuarantined, "master": wantP472Format, "replica": wantP472Format,
		"unassigned": wantP472Format, "": wantP472Format, "Quarantined": wantP472Format, "bogus": wantP472Format,
	} {
		if got, want := mysql.TextP472([]string{armUUID}, role), fmt.Sprintf(want, armUUID); got != want {
			t.Errorf("role %q: P472 = %q, want %q", role, got, want)
		}
	}
	if got := mysql.TextP472(nil, "master"); !strings.Contains(got, "server_uuid tidak diketahui mati") {
		t.Errorf("no uuid known: %q", got)
	}
}

// No files and MySQL down: the honest crashed-master case restarts as today,
// with nothing sent and no warning.
func TestRestartMasterNoEvidenceMySQLDown(t *testing.T) {
	f := newLdFake(false, false, "OFF", "OFF")
	r := rrRig(t, "master", f)
	r.d.Host = &downHost{ldHost: r.h, err: errors.New("dial tcp 127.0.0.1:3306: connect: connection refused")}
	resp := r.dispatch("mysql.restart", nil)
	if !resp.OK {
		t.Fatalf("restart = %+v", resp.Error)
	}
	if got := f.logged(); len(got) != 1 || got[0] != restartMarker {
		t.Errorf("sent %q, want the restart only", got)
	}
	if w := decode[proto.RestartResult](t, resp).Warning; w != "" {
		t.Errorf("warning = %q, want none", w)
	}
}

// The tripwire never decides "not covered" and a failure in it adds nothing:
// a marker that cannot be read, or a busy flock, on a master with no files
// restarts as today.
func TestRestartTripwireFailureAddsNothing(t *testing.T) {
	for _, form := range []string{"marker unreadable", "flock busy"} {
		t.Run(form, func(t *testing.T) {
			f := newLdFake(true, true, "OFF", "OFF")
			r := rrRig(t, "master", f)
			s := newLeftSeam(t, leftoverU())
			if form == "marker unreadable" {
				s.readErr = errors.New("read timeout (test)")
			} else {
				release, err := mysql.HoldLockFlock(r.d.Pins())
				if err != nil {
					t.Fatal(err)
				}
				defer release()
			}
			resp := r.dispatch("mysql.restart", nil)
			if !resp.OK {
				t.Fatalf("restart = %+v", resp.Error)
			}
			if p := f.persists(); len(p) != 0 {
				t.Errorf("stored %q, want nothing", p)
			}
			if !rrRestarted(f) {
				t.Error("MySQL was not restarted")
			}
		})
	}
}

// D-SQL: armed(K) and -u(K) with no lock file, M writable and not started
// since the arming: not covered, nothing stored, and armedAt(K) follows
// MySQL's new start (ruling R284 1.5).
func TestRestartArmedWritableNotRestartedNotCovered(t *testing.T) {
	f := newLdFake(false, false, "OFF", "OFF")
	r := rrRig(t, "master", f)
	putArmed(t, r.dir, armLine(leftoverNonce, armUUID, armedAtT))
	newLeftSeam(t, leftoverU())
	newStart := armBootSec + 900
	bootBeforeAfter(t, f, armBootSec+5, newStart)
	resp := r.dispatch("mysql.restart", nil)
	if !resp.OK {
		t.Fatalf("restart = %+v", resp.Error)
	}
	if p := f.persists(); len(p) != 0 {
		t.Errorf("stored %q, want nothing", p)
	}
	if !rrRestarted(f) {
		t.Error("MySQL was not restarted")
	}
	p, _ := mysql.LoadPins(r.dir)
	a := p.ReadArmed()
	if a.Err != nil || len(a.Entries) != 1 || a.Entries[0].At.Unix() != newStart {
		t.Errorf("armed = %+v, want armedAt %d", a, newStart)
	}
}

// MySQL started after the arming: covered, locked first, P431 with the armed
// clause.
func TestRestartArmedBootAfterCovered(t *testing.T) {
	f := newLdFake(false, false, "OFF", "OFF")
	r := rrRig(t, "master", f)
	putArmed(t, r.dir, armLine(leftoverNonce, armUUID, armedAtT))
	newLeftSeam(t, mysql.PromoteMarker{Kind: mysql.MarkerNobody})
	bootIs(t, armBootSec+60)
	resp := r.dispatch("mysql.restart", nil)
	if !resp.OK {
		t.Fatalf("restart = %+v", resp.Error)
	}
	lockedFirst(t, f)
	if got, want := decode[proto.RestartResult](t, resp).Warning, wantP431Why("mysql.restart", "OFF", "OFF", true, wantWhyArmed); !strings.HasPrefix(got, want) {
		t.Errorf("warning = %q, want it to start with %q", got, want)
	}
	wantArmed(t, r.dir, leftoverNonce)
}

// A read-only master with armed(K): covered, ON/ON stored before the restart.
func TestRestartArmedReadOnlyCovered(t *testing.T) {
	f := newLdFake(true, true, "OFF", "OFF")
	r := rrRig(t, "master", f)
	putArmed(t, r.dir, armLine(leftoverNonce, armUUID, armedAtT))
	newLeftSeam(t, mysql.PromoteMarker{Kind: mysql.MarkerNobody})
	bootIs(t, armBootSec)
	if resp := r.dispatch("mysql.restart", nil); !resp.OK {
		t.Fatalf("restart = %+v", resp.Error)
	}
	lockedFirst(t, f)
	if ro, sro, stRO, stSRO := f.flags(); !ro || !sro || stRO != "ON" || stSRO != "ON" {
		t.Errorf("flags = %v/%v stored %q/%q, want ON/ON stored ON/ON", ro, sro, stRO, stSRO)
	}
}

// The flock busy in D-SQL: covered.
func TestRestartArmedFlockBusyCovered(t *testing.T) {
	f := newLdFake(false, false, "OFF", "OFF")
	r := rrRig(t, "master", f)
	putArmed(t, r.dir, armLine(leftoverNonce, armUUID, armedAtT))
	newLeftSeam(t, mysql.PromoteMarker{Kind: mysql.MarkerNobody})
	bootIs(t, armBootSec)
	release, err := mysql.HoldLockFlock(r.d.Pins())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if resp := r.dispatch("mysql.restart", nil); !resp.OK {
		t.Fatalf("restart = %+v", resp.Error)
	}
	lockedFirst(t, f)
}

// lockK writes lock file K (leftoverNonce), with OpenDone when done.
func lockK(t *testing.T, r *ldRig, done bool) {
	t.Helper()
	l := mysql.PromoteLock{Candidate: fix1Key, Nonce: leftoverNonce, Deadline: time.Now().Add(time.Hour), CandidateUUID: lgUUID}
	if done {
		l.OpenedAt = time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
		l.OpenDone = l.OpenedAt
	}
	if err := r.d.Pins().WriteLock(l); err != nil {
		t.Fatal(err)
	}
}

// A lock file without OpenDone: covered, P431 with the lock-file clause.
func TestRestartLockFileWithoutOpenDoneCovered(t *testing.T) {
	f := newLdFake(false, false, "OFF", "OFF")
	r := rrRig(t, "master", f)
	putArmed(t, r.dir, armLine(leftoverNonce, armUUID, armedAtT))
	lockK(t, r, false)
	newLeftSeam(t, leftoverU())
	bootIs(t, armBootSec)
	resp := r.dispatch("mysql.restart", nil)
	if !resp.OK {
		t.Fatalf("restart = %+v", resp.Error)
	}
	lockedFirst(t, f)
	if got, want := decode[proto.RestartResult](t, resp).Warning, wantP431Why("mysql.restart", "OFF", "OFF", true, wantWhyLockFile); !strings.HasPrefix(got, want) {
		t.Errorf("warning = %q, want it to start with %q", got, want)
	}
}

// Lock file K with OpenDone, M writable, not started since: not covered.
func TestRestartLockFileOpenDoneWritableNotCovered(t *testing.T) {
	f := newLdFake(false, false, "OFF", "OFF")
	r := rrRig(t, "master", f)
	putArmed(t, r.dir, armLine(leftoverNonce, armUUID, armedAtT))
	lockK(t, r, true)
	newLeftSeam(t, leftoverU())
	bootIs(t, armBootSec)
	if resp := r.dispatch("mysql.restart", nil); !resp.OK {
		t.Fatalf("restart = %+v", resp.Error)
	}
	if p := f.persists(); len(p) != 0 {
		t.Errorf("stored %q, want nothing", p)
	}
}

// I-B: between D-SQL's marker read and its re-read a noting writer writes the
// note, dbp-nobody and clears armed: the re-read sees the note, covered.
func TestRestartNoteWrittenBetweenMarkerAndReread(t *testing.T) {
	f := newLdFake(false, false, "OFF", "OFF")
	r := rrRig(t, "master", f)
	putArmed(t, r.dir, armLine(leftoverNonce, armUUID, armedAtT))
	bootIs(t, armBootSec)
	t.Cleanup(mysql.SetReadOwnMarker(func(context.Context, *sql.DB) (mysql.PromoteMarker, error) {
		putRawNote(t, r.dir, armUUID+"\n")
		if err := os.Remove(armedFile(r.dir)); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Error(err)
		}
		return mysql.PromoteMarker{Kind: mysql.MarkerNobody}, nil
	}))
	resp := r.dispatch("mysql.restart", nil)
	if !resp.OK {
		t.Fatalf("restart = %+v", resp.Error)
	}
	lockedFirst(t, f)
	if got, want := decode[proto.RestartResult](t, resp).Warning, wantP431Why("mysql.restart", "OFF", "OFF", true, wantWhyNote); !strings.HasPrefix(got, want) {
		t.Errorf("warning = %q, want it to start with %q", got, want)
	}
}

// The evidence is read armed first, note second: a writer that notes and
// then clears armed between the two reads is seen either way, covered.
func TestRestartEvidenceReadOrder(t *testing.T) {
	f := newLdFake(false, false, "OFF", "OFF")
	r := rrRig(t, "master", f)
	putArmed(t, r.dir, armLine(leftoverNonce, armUUID, armedAtT))
	newLeftSeam(t, mysql.PromoteMarker{Kind: mysql.MarkerNobody})
	bootIs(t, armBootSec)
	once := false
	t.Cleanup(mysql.SetEvidenceBetweenReads(func() {
		if once {
			return
		}
		once = true
		putRawNote(t, r.dir, armUUID+"\n")
		if err := os.Remove(armedFile(r.dir)); err != nil {
			t.Error(err)
		}
	}))
	if resp := r.dispatch("mysql.restart", nil); !resp.OK {
		t.Fatalf("restart = %+v", resp.Error)
	}
	if !once {
		t.Fatal("the seam between the reads did not run")
	}
	lockedFirst(t, f)
}

// I-C: an unassigned former master with the note, or with armed, is covered;
// the P432 form names it a former master, with no role sentence.
func TestRestartUnassignedNotedCovered(t *testing.T) {
	testRestartUnassignedCovered(t, func(t *testing.T, dir string) { putRawNote(t, dir, armUUID+"\n") }, wantWordsNotedFormer, wantWhyNote)
}

func TestRestartUnassignedArmedCovered(t *testing.T) {
	testRestartUnassignedCovered(t, func(t *testing.T, dir string) { putArmed(t, dir, armLine(leftoverNonce, armUUID, armedAtT)) }, wantWordsArmedFormer, wantWhyArmed)
}

func testRestartUnassignedCovered(t *testing.T, put func(*testing.T, string), words, why string) {
	t.Run("locked first", func(t *testing.T) {
		f := newLdFake(false, false, "OFF", "OFF")
		r := rrRig(t, "unassigned", f)
		put(t, r.dir)
		resp := r.dispatch("mysql.restart", nil)
		if !resp.OK {
			t.Fatalf("restart = %+v", resp.Error)
		}
		lockedFirst(t, f)
		if got, want := decode[proto.RestartResult](t, resp).Warning, wantP431Why("mysql.restart", "OFF", "OFF", true, why); !strings.HasPrefix(got, want) {
			t.Errorf("warning = %q, want it to start with %q", got, want)
		}
	})
	t.Run("cannot be locked", func(t *testing.T) {
		f := newLdFake(true, true, "OFF", "OFF")
		f.failStmt["SET PERSIST super_read_only = ON"] = errors.New("kunci gagal")
		r := rrRig(t, "unassigned", f)
		put(t, r.dir)
		resp := r.dispatch("mysql.restart", nil)
		if resp.OK {
			t.Fatal("restart answered OK")
		}
		want := p432("mysql.restart", words, fmt.Sprintf(wantCauseLock, "kunci master (SET PERSIST super_read_only = ON): kunci gagal"),
			fmt.Sprintf(wantStateRestart, "ON", "ON"), wantExitLock)
		if resp.Error.Message != want {
			t.Errorf("restart = %q\nwant %q", resp.Error.Message, want)
		}
		if rrRestarted(f) {
			t.Error("MySQL was restarted")
		}
	})
}

// An unassigned server with no evidence and no files restarts as today.
func TestRestartPlainUnassignedUnchanged(t *testing.T) {
	f := newLdFake(false, false, "OFF", "OFF")
	r := rrRig(t, "unassigned", f)
	if resp := r.dispatch("mysql.restart", nil); !resp.OK {
		t.Fatalf("restart = %+v", resp.Error)
	}
	if got := f.logged(); firstOf(got, "SET PERSIST") >= 0 || !rrRestarted(f) {
		t.Errorf("sent %q, want the restart and no lock", got)
	}
}

// P432's words and P431's clause follow the first matching cause (ruling
// R284 section 5).
func TestP432WordsPerCause(t *testing.T) {
	cases := []struct {
		name, role string
		set        func(t *testing.T, r *ldRig)
		marker     mysql.PromoteMarker
		markerErr  error
		words, why string
		ro         bool
		boot       int64
	}{
		{"master note", "master", func(t *testing.T, r *ldRig) { putRawNote(t, r.dir, armUUID+"\n") }, nobodyM, nil, wantWordsNotedMaster, wantWhyNote, false, 0},
		{"master armed unreadable", "master", func(t *testing.T, r *ldRig) { putArmed(t, r.dir, "not a line") }, nobodyM, nil, wantWordsArmedUnreadMaster, wantWhyArmedUnread, false, 0},
		{"master lock file", "master", func(t *testing.T, r *ldRig) {
			putArmed(t, r.dir, armLine(leftoverNonce, armUUID, armedAtT))
			lockK(t, r, false)
		}, leftoverU(), nil, wantWordsLockFile, wantWhyLockFile, false, 0},
		{"master -u (tripwire)", "master", func(*testing.T, *ldRig) {}, leftoverU(), nil, wantWordsU, wantWhyU, true, 0},
		{"master -u with armed", "master", func(t *testing.T, r *ldRig) { putArmed(t, r.dir, armLine(leftoverNonce, armUUID, armedAtT)) }, leftoverU(), nil, wantWordsU, wantWhyU, false, armBootSec + 60},
		{"master armed", "master", func(t *testing.T, r *ldRig) { putArmed(t, r.dir, armLine(leftoverNonce, armUUID, armedAtT)) }, nobodyM, nil, wantWordsArmedMaster, wantWhyArmed, false, armBootSec + 60},
		{"master armed, marker unreadable", "master", func(t *testing.T, r *ldRig) { putArmed(t, r.dir, armLine(leftoverNonce, armUUID, armedAtT)) }, nobodyM, errors.New("read timeout (test)"), wantWordsArmedMaster, wantWhyMarker, false, 0},
		{"unassigned note", "unassigned", func(t *testing.T, r *ldRig) { putRawNote(t, r.dir, armUUID+"\n") }, nobodyM, nil, wantWordsNotedFormer, wantWhyNote, false, 0},
		{"unassigned armed unreadable", "unassigned", func(t *testing.T, r *ldRig) { putArmed(t, r.dir, "not a line") }, nobodyM, nil, wantWordsArmedUnreadFormer, wantWhyArmedUnread, false, 0},
		{"unassigned armed", "unassigned", func(t *testing.T, r *ldRig) { putArmed(t, r.dir, armLine(leftoverNonce, armUUID, armedAtT)) }, nobodyM, nil, wantWordsArmedFormer, wantWhyArmed, false, 0},
	}
	for _, c := range cases {
		run := func(t *testing.T, fail bool) *ldFake {
			f := newLdFake(c.ro, c.ro, "OFF", "OFF")
			if fail {
				f.failStmt["SET PERSIST super_read_only = ON"] = errors.New("kunci gagal")
			}
			r := rrRig(t, c.role, f)
			s := newLeftSeam(t, c.marker)
			s.readErr = c.markerErr
			boot := c.boot
			if boot == 0 {
				boot = armBootSec
			}
			bootIs(t, boot)
			c.set(t, r)
			resp := r.dispatch("mysql.restart", nil)
			if fail {
				if resp.OK {
					t.Fatal("restart answered OK")
				}
				if want := fmt.Sprintf(wantP432RestartPrefixFormat, c.words); !strings.HasPrefix(resp.Error.Message, want) {
					t.Errorf("restart = %q, want it to start with %q", resp.Error.Message, want)
				}
				return f
			}
			if !resp.OK {
				t.Fatalf("restart = %+v", resp.Error)
			}
			ro := "OFF"
			if c.ro {
				ro = "ON"
			}
			if got, want := decode[proto.RestartResult](t, resp).Warning, wantP431Why("mysql.restart", ro, ro, true, c.why); !strings.HasPrefix(got, want) {
				t.Errorf("warning = %q, want it to start with %q", got, want)
			}
			return f
		}
		t.Run(c.name+": P432", func(t *testing.T) { run(t, true) })
		if !c.ro {
			// P431's first form is the answer of a writable server locked.
			t.Run(c.name+": P431", func(t *testing.T) { run(t, false) })
		}
	}
}

var nobodyM = mysql.PromoteMarker{Kind: mysql.MarkerNobody}
