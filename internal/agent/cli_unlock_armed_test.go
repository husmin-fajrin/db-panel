package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// root's unlock-master over the armed record (ruling R284 3.5, A8): the
// entries with no lock file become the note before anything else, under the
// flock; a note write that fails is P471; an unreadable record stands in the
// list as P476's phrase and is removed after success. Fake MySQL session, no
// mysqld.

const (
	armedTestNonce = "0a1b2c3d4e5f6071"
	// wantP471Start and wantP471End are P471 around its directory and why.
	wantP471Start = "server ini menyimpan tanda bahwa kandidat promote dengan server_uuid %s mungkin sudah membuka tulis saat server ini masih master, tetapi catatannya tidak bisa ditulis di direktori agent %s ("
	wantP471End   = "). Sampai catatan itu tertulis, agent tidak membuka server ini, tidak mengunci server ini untuk promote atau lock-master, dan menyalakan ulang MySQL-nya dari panel hanya sesudah menguncinya baca-saja; agent mencoba menulis catatan itu lagi setiap 30 detik. Bila server dengan server_uuid itu bisa ditulis, server itu kini master: jangan buka server ini. Perbaiki direktori itu (ruang disk, pemilik root, izin tulis); sesudah catatan tertulis, jalan keluarnya sudo dbpanel agent unlock-master di server ini (perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu).\n"
	// wantArmedUnreadPhrase is P476's phrase in a uuid list, before its why.
	wantArmedUnreadPhrase = "tidak diketahui (daftar tanda kunci promote tidak bisa dibaca: "
	// wantP473 and wantP474 are the texts of ruling R284 section 5.
	wantP473 = "Sesudah ya pada setiap pertanyaan berikut, perintah ini hanya menghapus catatan itu dan berkas kunci promote; MySQL server ini tetap baca-saja dan tidak dibuka, dan tanda kunci di MySQL-nya tidak diubah. Membuka server ini kelak tetap menuntut tanda itu diganti lebih dulu."
	wantP474 = "Server ini dipin sebagai %s dan memegang catatan bahwa kandidat dengan server_uuid %s mungkin sudah membuka tulis saat server ini masih master. Sesudah ya di sini dan di pertanyaan berikutnya, perintah ini menghapus catatan itu dan berkas kunci promote server ini; MySQL server ini tidak dibuka. Bila server dengan server_uuid itu bisa ditulis, server itu kini master: jangan jadikan server ini master lagi. Ketik ya untuk melanjutkan, atau apa saja untuk membatalkan: "
)

// putArmedCLI writes the armed record's lines as they are.
func putArmedCLI(t *testing.T, dir string, lines ...string) string {
	t.Helper()
	path := filepath.Join(dir, mysql.ArmedMarkerFile)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// armedLineCLI is one entry, armed an hour ago.
func armedLineCLI(nonce, uuid string) string {
	return fmt.Sprintf("%s %s %d", nonce, uuid, time.Now().Add(-time.Hour).Unix())
}

func armedExists(t *testing.T, dir string) bool {
	t.Helper()
	_, err := os.Lstat(filepath.Join(dir, mysql.ArmedMarkerFile))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return err == nil
}

// blockNoteCLI puts a directory where the note goes: its write fails.
func blockNoteCLI(t *testing.T, dir string) {
	t.Helper()
	if err := os.Mkdir(filepath.Join(dir, mysql.LeftoverNoteFile), 0o755); err != nil {
		t.Fatal(err)
	}
}

func wantP471CLI(t *testing.T, errOut, uuid, dir string) {
	t.Helper()
	start := fmt.Sprintf(wantP471Start, uuid, dir)
	if !strings.HasPrefix(errOut, start) || !strings.HasSuffix(errOut, wantP471End) || strings.Count(errOut, "\n") != 1 {
		t.Errorf("stderr %q; want P471 for %s", errOut, uuid)
	}
}

// TestUnlockMasterConvertsArmedFirst: an entry with no lock file becomes the
// note before anything else, and the note paths follow (P463 on a master,
// P468 elsewhere); after ya both are gone.
func TestUnlockMasterConvertsArmedFirst(t *testing.T) {
	t.Run("master", func(t *testing.T) {
		r := newUnlockRig(t, "master", mysql.PromoteLock{})
		putArmedCLI(t, r.dir, armedLineCLI(armedTestNonce, noteTestUUID))
		code, out, errOut := r.run("ya\n")
		want := p404Note(noteTestUUID) + "\n" + fmt.Sprintf(wantP463, noteTestUUID)
		if code != 0 || !strings.HasPrefix(out, want) || !strings.HasSuffix(out, unlockC7+"\n") || errOut != "" {
			t.Fatalf("code %d, stdout %q, stderr %q; want 0, P404 and P463 for the armed uuid, C7", code, out, errOut)
		}
		if !r.fs.opened || noteStands(t, r) || armedExists(t, r.dir) {
			t.Errorf("opened %v, note %v, armed %v; want opened, both gone", r.fs.opened, noteStands(t, r), armedExists(t, r.dir))
		}
	})
	t.Run("master, cancelled: the note stays, the entry is gone", func(t *testing.T) {
		r := newUnlockRig(t, "master", mysql.PromoteLock{})
		putArmedCLI(t, r.dir, armedLineCLI(armedTestNonce, noteTestUUID))
		code, _, _ := r.run("tidak\n")
		if code != 1 || r.fs.opened || !noteStands(t, r) || armedExists(t, r.dir) {
			t.Errorf("code %d, opened %v, note %v, armed %v", code, r.fs.opened, noteStands(t, r), armedExists(t, r.dir))
		}
	})
	t.Run("replica", func(t *testing.T) {
		r := newUnlockRig(t, "replica", mysql.PromoteLock{})
		putArmedCLI(t, r.dir, armedLineCLI(armedTestNonce, noteTestUUID))
		code, out, errOut := r.run("ya\n")
		want := p404NoteOnly(noteTestUUID, "tidak ada (berkas kunci tidak ada)", false) + "\n" + fmt.Sprintf(wantP468, "replica", noteTestUUID) + wantP469 + "\n"
		if code != 0 || out != want || errOut != "" {
			t.Fatalf("code %d, stdout %q, stderr %q; want %q", code, out, errOut, want)
		}
		if noteStands(t, r) || armedExists(t, r.dir) || len(r.fs.calls) != 0 {
			t.Errorf("note %v, armed %v, calls %q", noteStands(t, r), armedExists(t, r.dir), r.fs.calls)
		}
	})
}

// TestUnlockMasterArmedNoteFailsP471: the conversion cannot write the note:
// P471, nothing opened, the entry stays.
func TestUnlockMasterArmedNoteFailsP471(t *testing.T) {
	r := newUnlockRig(t, "master", mysql.PromoteLock{})
	putArmedCLI(t, r.dir, armedLineCLI(armedTestNonce, noteTestUUID))
	blockNoteCLI(t, r.dir)
	code, out, errOut := r.run("ya\n")
	if code != 1 || out != "" {
		t.Errorf("code %d, stdout %q; want 1, nothing asked", code, out)
	}
	wantP471CLI(t, errOut, noteTestUUID, r.dir)
	if r.fs.opened || len(r.fs.calls) != 0 || !armedExists(t, r.dir) {
		t.Errorf("opened %v, calls %q, armed %v; want nothing reached, entry kept", r.fs.opened, r.fs.calls, armedExists(t, r.dir))
	}
}

// TestCLINoteFailKeepsArmed: the same on a role that is not master, and with
// --ya.
func TestCLINoteFailKeepsArmed(t *testing.T) {
	for _, args := range [][]string{nil, {"--ya"}} {
		t.Run(fmt.Sprint(args), func(t *testing.T) {
			r := newUnlockRig(t, "replica", mysql.PromoteLock{})
			putArmedCLI(t, r.dir, armedLineCLI(armedTestNonce, noteTestUUID))
			blockNoteCLI(t, r.dir)
			code, out, errOut := r.run("ya\n", args...)
			if code != 1 || out != "" {
				t.Errorf("code %d, stdout %q", code, out)
			}
			wantP471CLI(t, errOut, noteTestUUID, r.dir)
			if !armedExists(t, r.dir) {
				t.Error("the armed entry was removed although its note was not written")
			}
		})
	}
}

// TestUnlockMasterArmedUnreadable: a record that cannot be read stands in the
// uuid list as P476's phrase; after ya and the success it is removed (A8).
func TestUnlockMasterArmedUnreadable(t *testing.T) {
	t.Run("master", func(t *testing.T) {
		r := newUnlockRig(t, "master", mysql.PromoteLock{})
		putArmedCLI(t, r.dir, "bukan baris")
		code, out, errOut := r.run("ya\n")
		if code != 0 || errOut != "" || !r.fs.opened {
			t.Fatalf("code %d, stdout %q, stderr %q, opened %v", code, out, errOut, r.fs.opened)
		}
		i := strings.Index(out, "Server ini tidak punya berkas kunci promote, tetapi agent mencatat bahwa kandidat dengan server_uuid "+wantArmedUnreadPhrase)
		if i < 0 {
			t.Errorf("stdout %q; want P463 with P476's phrase", out)
		}
		if armedExists(t, r.dir) || noteStands(t, r) {
			t.Errorf("armed %v, note %v; want both gone", armedExists(t, r.dir), noteStands(t, r))
		}
	})
	t.Run("master, cancelled: kept", func(t *testing.T) {
		r := newUnlockRig(t, "master", mysql.PromoteLock{})
		putArmedCLI(t, r.dir, "bukan baris")
		if code, _, _ := r.run("tidak\n"); code != 1 || r.fs.opened || !armedExists(t, r.dir) {
			t.Errorf("code %d, opened %v, armed %v", code, r.fs.opened, armedExists(t, r.dir))
		}
	})
	t.Run("replica", func(t *testing.T) {
		r := newUnlockRig(t, "replica", mysql.PromoteLock{})
		putArmedCLI(t, r.dir, "bukan baris")
		code, out, errOut := r.run("ya\n")
		if code != 0 || errOut != "" || !strings.Contains(out, "Server ini dipin sebagai replica dan memegang catatan bahwa kandidat dengan server_uuid "+wantArmedUnreadPhrase) {
			t.Fatalf("code %d, stdout %q, stderr %q; want P468 with P476's phrase", code, out, errOut)
		}
		if armedExists(t, r.dir) || len(r.fs.calls) != 0 {
			t.Errorf("armed %v, calls %q", armedExists(t, r.dir), r.fs.calls)
		}
	})
}

// TestUnlockMasterClearsFullArmedList: the exit P310 names for a full list
// (ruling R290): with 100 entries, unlock-master asks, and after ya the list
// and the note are gone, so the next lock can arm again.
func TestUnlockMasterClearsFullArmedList(t *testing.T) {
	r := newUnlockRig(t, "master", mysql.PromoteLock{})
	var lines []string
	for i := range 100 {
		lines = append(lines, armedLineCLI(fmt.Sprintf("%016x", 0x1000+i), noteTestUUID))
	}
	putArmedCLI(t, r.dir, lines...)
	code, out, errOut := r.run("ya\n")
	if code != 0 || errOut != "" || !strings.Contains(out, noteTestUUID) {
		t.Fatalf("code %d, stdout %q, stderr %q; want 0 and the server_uuid shown", code, out, errOut)
	}
	if armedExists(t, r.dir) || noteStands(t, r) {
		t.Errorf("armed %v, note %v; want both gone", armedExists(t, r.dir), noteStands(t, r))
	}
}

// TestUnlockMasterYaRefusedUnderArmed: --ya is refused under ArmedOpen as
// under a note: P462 on a master, P466 elsewhere; nothing opened.
func TestUnlockMasterYaRefusedUnderArmed(t *testing.T) {
	t.Run("master", func(t *testing.T) {
		r := newUnlockRig(t, "master", mysql.PromoteLock{})
		putArmedCLI(t, r.dir, armedLineCLI(armedTestNonce, noteTestUUID))
		code, out, errOut := r.run("", "--ya")
		if code != 1 || out != "" || errOut != fmt.Sprintf(wantP462, noteTestUUID, noteTestUUID)+"\n" {
			t.Errorf("code %d, stdout %q, stderr %q; want P462", code, out, errOut)
		}
		if r.fs.opened || r.fs.called("NobodyFirst") {
			t.Errorf("--ya went on: %q", r.fs.calls)
		}
	})
	t.Run("master, unreadable record", func(t *testing.T) {
		r := newUnlockRig(t, "master", mysql.PromoteLock{})
		putArmedCLI(t, r.dir, "bukan baris")
		code, _, errOut := r.run("", "--ya")
		if code != 1 || !strings.HasPrefix(errOut, "master ini terkunci dengan tanda kunci promote untuk kandidat dengan server_uuid "+wantArmedUnreadPhrase) || r.fs.opened {
			t.Errorf("code %d, stderr %q, opened %v; want P462 with P476's phrase", code, errOut, r.fs.opened)
		}
		if !armedExists(t, r.dir) {
			t.Error("the unreadable record was removed on a refusal")
		}
	})
	t.Run("replica", func(t *testing.T) {
		r := newUnlockRig(t, "replica", mysql.PromoteLock{})
		putArmedCLI(t, r.dir, armedLineCLI(armedTestNonce, noteTestUUID))
		code, _, errOut := r.run("", "--ya")
		if code != 1 || errOut != fmt.Sprintf(wantP466, noteTestUUID)+"\n" {
			t.Errorf("code %d, stderr %q; want P466", code, errOut)
		}
	})
}

// TestUnlockMasterDisarmsRemovedLock: the entry of the lock unlock-master
// removed goes with it (A8), on a master after the opening with dbp-nobody
// written, and on a replica after the lock file was removed.
func TestUnlockMasterDisarmsRemovedLock(t *testing.T) {
	for _, role := range []string{"master", "replica"} {
		t.Run(role, func(t *testing.T) {
			l := claimRuleLock()
			r := newUnlockRig(t, role, l)
			putArmedCLI(t, r.dir, armedLineCLI(l.Nonce, noteTestUUID))
			code, out, errOut := r.run("ya\n")
			if code != 0 {
				t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
			}
			if _, ok := r.lock(); ok || armedExists(t, r.dir) || noteStands(t, r) {
				t.Errorf("lock %v, armed %v, note %v; want the lock and its entry gone, no note", ok, armedExists(t, r.dir), noteStands(t, r))
			}
		})
	}
}

// TestUnlockMasterClearsNoteInsideOpeningFlock: on a master the note goes
// inside the flock hold that covers OpenWrites (ruling R284 section 4), so a
// guard round that tries the flock never reads it beside an opened master.
func TestUnlockMasterClearsNoteInsideOpeningFlock(t *testing.T) {
	r := newUnlockRig(t, "master", mysql.PromoteLock{})
	putNote(t, r, noteTestUUID+"\n")
	reached := false
	restore := SetUnlockCrashHook(func(point string) bool {
		if point == "after-flock" {
			reached = true
			if noteStands(t, r) {
				t.Error("the note still stands when the opening's flock is let go")
			}
			if !r.flockFree() {
				t.Error("the flock is still held at after-flock")
			}
		}
		return false
	})
	defer restore()
	code, out, errOut := r.run("ya\n")
	if code != 0 || !reached {
		t.Fatalf("code %d, reached %v, stdout %q, stderr %q", code, reached, out, errOut)
	}
	if noteStands(t, r) {
		t.Error("the note stands after the opening")
	}
}

// TestUnlockMasterNoteKeptWhenRelockedInsideFlock: flags that read ON again
// inside the hold keep the note (the success is not there).
func TestUnlockMasterNoteKeptWhenRelockedInsideFlock(t *testing.T) {
	r := newUnlockRig(t, "master", mysql.PromoteLock{})
	putNote(t, r, noteTestUUID+"\n")
	r.fs.probe = func(call string) {
		if call == "Flags" {
			r.fs.ro, r.fs.sro = true, true
		}
	}
	code, _, errOut := r.run("ya\n")
	if code != 1 || !noteStands(t, r) {
		t.Errorf("code %d, stderr %q, note %v; want 1 and the note kept", code, errOut, noteStands(t, r))
	}
}

// TestUnlockNoteLockTooTexts: P473 and P474 where a lock file goes too (m-2),
// and the empty-role form of P468 and P474 (m-4).
func TestUnlockNoteLockTooTexts(t *testing.T) {
	t.Run("candidate lock on a replica", func(t *testing.T) {
		l := claimRuleLock()
		r := newUnlockRig(t, "replica", l)
		putNote(t, r, noteTestUUID+"\n")
		code, out, errOut := r.run("ya\nya\n")
		want := p404NoteOnly(noteTestUUID, "tidak ada", false)
		want = strings.TrimSuffix(want, wantP467) + wantP473 + "\n" + fmt.Sprintf(wantP474, "replica", noteTestUUID) +
			fmt.Sprintf(unlockStaleLockAsk, "replica", l.Candidate, l.Deadline.Local().Format(time.RFC3339)) +
			unlockStaleLockDone + "\n" + wantP469 + "\n"
		if code != 0 || out != want || errOut != "" {
			t.Fatalf("code %d, stdout %q, stderr %q; want %q", code, out, errOut, want)
		}
	})
	t.Run("empty role", func(t *testing.T) {
		for _, c := range []struct {
			lockToo bool
			want    string
		}{
			{false, "Server ini tidak dipin ke peran apa pun dan memegang catatan bahwa kandidat dengan server_uuid " + noteTestUUID + " mungkin sudah membuka tulis saat server ini masih master. Perintah ini hanya menghapus catatan itu"},
			{true, "Server ini tidak dipin ke peran apa pun dan memegang catatan bahwa kandidat dengan server_uuid " + noteTestUUID + " mungkin sudah membuka tulis saat server ini masih master. Sesudah ya di sini"},
		} {
			if got := noteQuestion("", noteTestUUID, c.lockToo); !strings.HasPrefix(got, c.want) {
				t.Errorf("lockToo %v: %q; want the empty-role form", c.lockToo, got)
			}
		}
		if got := noteQuestion("replica", noteTestUUID, true); got != fmt.Sprintf(wantP474, "replica", noteTestUUID) {
			t.Errorf("P474 = %q", got)
		}
		if got := noteQuestion("replica", noteTestUUID, false); got != fmt.Sprintf(wantP468, "replica", noteTestUUID) {
			t.Errorf("P468 = %q", got)
		}
	})
}
