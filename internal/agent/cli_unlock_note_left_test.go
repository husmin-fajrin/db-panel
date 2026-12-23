package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// What unlock-master leaves behind when it ends after "ya" without its
// success: the note (P482), or nothing (no P479). Fake MySQL session, no
// mysqld.

const (
	wantP479 = "MySQL server ini sudah bisa ditulis, tetapi tanda kandidat promote di daftar tanda kunci promote server ini tidak bisa dihapus (%v). Perbaiki sebabnya lalu jalankan perintah ini lagi. Bila MySQL server ini dikunci lagi atau menyala ulang selama tanda itu ada, agent menganggap kandidat itu mungkin sudah membuka tulis: ia menjaga MySQL server ini baca-saja, dan server ini tidak bisa dibuka dari panel."
	wantP482 = "Di server ini tersimpan catatan bahwa kandidat promote dengan server_uuid %s mungkin sudah membuka tulis. Selama catatan itu ada, agent server ini (bila berjalan) menjaga MySQL server ini baca-saja: bila sekarang bisa ditulis, agent menguncinya dalam sekitar 30 detik; panel tidak bisa membukanya. Bila server dengan server_uuid itu bisa ditulis, server itu kini master: jangan buka server ini. Bila Anda sudah memastikan server itu tidak bisa ditulis, jalankan lagi di server ini: sudo dbpanel agent unlock-master"
)

// TestUnlockStopAfterYaSaysNoteLeft: after ya the armed entry became the
// note; a stop from there says that the note stands and what the agent does
// under it, before P417 is asked, and once more when the last resort fails
// too. With no note standing nothing is said.
func TestUnlockStopAfterYaSaysNoteLeft(t *testing.T) {
	p482 := fmt.Sprintf(wantP482, noteTestUUID) + "\n"
	failing := &nobodyFailure{Cause: errors.New("lift lock busy")}
	t.Run("dbp-nobody fails, P417 declined", func(t *testing.T) {
		r := newUnlockRig(t, "master", mysql.PromoteLock{})
		putArmedCLI(t, r.dir, armedLineCLI(armedTestNonce, noteTestUUID))
		r.fs.nobody = failing
		code, _, errOut := r.run("ya\n\n")
		if code != 1 || r.fs.opened || !noteStands(t, r) {
			t.Fatalf("code %d, opened %v, note %v; want 1, not opened, the note written", code, r.fs.opened, noteStands(t, r))
		}
		if strings.Count(errOut, p482) != 1 || !strings.HasSuffix(errOut, p482) || !strings.HasPrefix(errOut, "tanda kunci promote di MySQL server ini tidak bisa diganti (lift lock busy)") {
			t.Errorf("stderr %q; want P413, then P482 once", errOut)
		}
	})
	t.Run("the last resort fails too", func(t *testing.T) {
		r := newUnlockRig(t, "master", mysql.PromoteLock{})
		putArmedCLI(t, r.dir, armedLineCLI(armedTestNonce, noteTestUUID))
		r.fs.nobody, r.fs.claimTaken, r.fs.openErr = failing, true, errors.New("refused")
		code, _, errOut := r.run("ya\nbuka paksa\n")
		if code != 1 || r.fs.opened || strings.Count(errOut, p482) != 2 || !strings.HasSuffix(errOut, "gagal membuka kunci MySQL: refused\n"+p482) {
			t.Errorf("code %d, opened %v, stderr %q; want P482 last", code, r.fs.opened, errOut)
		}
	})
	t.Run("the opening fails", func(t *testing.T) {
		r := newUnlockRig(t, "master", mysql.PromoteLock{})
		putNote(t, r, noteTestUUID+"\n")
		r.fs.openErr, r.fs.flagErr = errors.New("refused"), errors.New("no answer")
		code, _, errOut := r.run("ya\n")
		if code != 1 || errOut != "gagal membuka kunci MySQL: refused\n"+p482 {
			t.Errorf("code %d, stderr %q", code, errOut)
		}
	})
	t.Run("a candidate lock beside the armed entry", func(t *testing.T) {
		r := newUnlockRig(t, "master", claimRuleLock())
		putArmedCLI(t, r.dir, armedLineCLI(armedTestNonce, noteTestUUID))
		r.fs.openErr = errors.New("refused")
		code, _, errOut := r.run("ya\n")
		if code != 1 || !strings.HasSuffix(errOut, p482) {
			t.Errorf("code %d, stderr %q; want P482 last", code, errOut)
		}
	})
	t.Run("no note: nothing said", func(t *testing.T) {
		r := newUnlockRig(t, "master", mysql.PromoteLock{})
		r.fs.marker = markerState{Leftover: true, UUID: noteTestUUID}
		r.fs.nobody = failing
		code, _, errOut := r.run("ya\n\n")
		if code != 1 || strings.Contains(errOut, "tersimpan catatan") {
			t.Errorf("code %d, stderr %q", code, errOut)
		}
	})
	t.Run("declined: nothing said", func(t *testing.T) {
		r := newUnlockRig(t, "master", mysql.PromoteLock{})
		putNote(t, r, noteTestUUID+"\n")
		if code, _, errOut := r.run("tidak\n"); code != 1 || errOut != "" {
			t.Errorf("code %d, stderr %q", code, errOut)
		}
	})
	t.Run("P464 names it itself", func(t *testing.T) {
		r := newUnlockRig(t, "master", mysql.PromoteLock{})
		putNote(t, r, noteTestUUID+"\n")
		n := 0
		r.fs.probe = func(call string) {
			if call == "Flags" {
				n++
				r.fs.ro, r.fs.sro = n == 1, n == 1
			}
		}
		code, _, errOut := r.run("ya\n")
		want := fmt.Sprintf(wantP464, "MySQL terbaca baca-saja lagi sebelum catatan dihapus (read_only ON, super_read_only ON)") + "\n"
		if code != 1 || errOut != want || !noteStands(t, r) {
			t.Errorf("code %d, stderr %q; want %q", code, errOut, want)
		}
	})
	t.Run("not master, the lock file changed after ya", func(t *testing.T) {
		l := claimRuleLock()
		r := newUnlockRig(t, "replica", l)
		putArmedCLI(t, r.dir, armedLineCLI(armedTestNonce, noteTestUUID))
		r.claimed("x")
		// E2 cannot be written: a directory stands in its place.
		if err := os.Mkdir(filepath.Join(r.dir, "former-replica"), 0o755); err != nil {
			t.Fatal(err)
		}
		code, _, errOut := r.run("ya\nya\n")
		if code != 1 || !strings.HasSuffix(errOut, p482) || strings.Count(errOut, "\n") != 2 {
			t.Errorf("code %d, stderr %q; want why, then P482", code, errOut)
		}
	})
}

// TestUnlockP479OnlyWhereSomethingStands: a flags read that failed inside the
// flock reports the armed entries as kept only while one stands.
func TestUnlockP479OnlyWhereSomethingStands(t *testing.T) {
	run := func(t *testing.T, armed bool) (*unlockRig, int, string) {
		r := newUnlockRig(t, "master", mysql.PromoteLock{})
		r.fs.marker = markerState{Leftover: true, UUID: noteTestUUID}
		// Young on a writable master not restarted since: exempt after ya, so
		// it does not become the note.
		r.fs.pool = armedPool(t, false, time.Now().Add(-2*time.Hour))
		if armed {
			putArmedCLI(t, r.dir, fmt.Sprintf("%s %s %d", armedTestNonce, noteTestUUID, time.Now().Unix()))
		}
		n := 0
		r.fs.probe = func(call string) {
			if call == "Flags" {
				n++
				r.fs.flagErr = nil
				if n == 1 {
					r.fs.flagErr = errors.New("no answer")
				}
			}
		}
		code, _, errOut := r.run("ya\n")
		return r, code, errOut
	}
	t.Run("nothing stands", func(t *testing.T) {
		r, code, errOut := run(t, false)
		if code != 0 || errOut != "" || !r.fs.opened {
			t.Errorf("code %d, stderr %q, opened %v; want 0 and no text", code, errOut, r.fs.opened)
		}
	})
	t.Run("the entry stands", func(t *testing.T) {
		r, code, errOut := run(t, true)
		if want := fmt.Sprintf(wantP479, "no answer") + "\n"; code != 1 || errOut != want || !armedExists(t, r.dir) || noteStands(t, r) {
			t.Errorf("code %d, stderr %q, armed %v, note %v; want P479", code, errOut, armedExists(t, r.dir), noteStands(t, r))
		}
	})
}

// TestUnlockNamesMarkerUUIDBesideUnreadableNote: the server_uuid of the -u
// marker is shown also where the note stands and does not hold it, or cannot
// be read, with no lock file and with one that cannot be read.
func TestUnlockNamesMarkerUUIDBesideUnreadableNote(t *testing.T) {
	for _, kind := range []string{"", "unreadable"} {
		r := markerPathRig(t, "master", kind)
		r.fs.marker = markerState{Leftover: true, UUID: noteTestUUID}
		putNote(t, r, "bukan uuid\n")
		_, out, _ := r.run("tidak\n")
		i := strings.Index(out, "Bila server itu sudah bisa")
		if i < 0 || !strings.Contains(out[:i], noteTestUUID) || !strings.Contains(out[:i], "catatan tidak bisa dibaca") {
			t.Errorf("%q: stdout %q; want the marker's server_uuid and the note's read error", kind, out)
		}
	}
}

// TestUnlockNoteNonMasterRoleReadUnderFlock: a role changed while the command
// waits for the flock removes nothing.
func TestUnlockNoteNonMasterRoleReadUnderFlock(t *testing.T) {
	r := newUnlockRig(t, "replica", mysql.PromoteLock{})
	putNote(t, r, noteTestUUID+"\n")
	unlock, err := r.p.LockFlockCLI()
	if err != nil {
		t.Fatal(err)
	}
	type res struct {
		code   int
		errOut string
	}
	done := make(chan res, 1)
	go func() {
		code, _, errOut := r.run("ya\n")
		done <- res{code, errOut}
	}()
	time.Sleep(time.Second) // past the question and the first role read
	if err := r.p.SetRole("quarantined"); err != nil {
		t.Fatal(err)
	}
	unlock()
	got := <-done
	if want := setRoleChanged + "\n" + fmt.Sprintf(wantP482, noteTestUUID) + "\n"; got.code != 1 || got.errOut != want || !noteStands(t, r) {
		t.Errorf("code %d, stderr %q, note %v; want %q and the note kept", got.code, got.errOut, noteStands(t, r), want)
	}
}
