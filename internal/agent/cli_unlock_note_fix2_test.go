package agent

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// unlock-master on a server that is not master and holds the note (ruling
// R282, I-2): the exit P466 names. P404 for the noted server_uuid(s) with
// P467 as its last sentence, the question P468, and after ya only the note
// goes (a lock file stands: what the existing non-master rules do with it).
// MySQL is never reached.

const (
	wantP467 = "Sesudah ya, perintah ini hanya menghapus catatan itu; MySQL server ini tidak dibuka dan tidak diubah. Sesudah catatan dihapus, server ini bisa dibuka dari panel menurut aturan yang biasa. Sesudah perintah ini selesai, nyalakan lagi agent yang Anda hentikan (sudo systemctl start dbpanel-agent)."
	wantP468 = "Server ini dipin sebagai %s dan memegang catatan bahwa kandidat dengan server_uuid %s mungkin sudah membuka tulis saat server ini masih master. Perintah ini hanya menghapus catatan itu dan tidak membuka MySQL server ini; bila server dengan server_uuid itu bisa ditulis, server itu kini master: jangan jadikan server ini master lagi. Ketik ya untuk menghapus catatan, atau apa saja untuk membatalkan: "
	wantP469 = "Catatan kandidat promote dihapus. MySQL server ini tidak diubah."
	wantP470 = "Catatan kandidat promote di server ini tidak bisa dihapus (%v). Perbaiki sebabnya lalu jalankan perintah ini lagi."
	wantP466 = "server ini memegang catatan bahwa kandidat dengan server_uuid %s mungkin sudah membuka tulis saat server ini masih master, jadi panel tidak boleh membukanya. Bila server dengan server_uuid itu bisa ditulis, server itu kini master: jangan buka server ini. Bila Anda sudah memastikan server itu tidak bisa ditulis, jalankan di server ini sudo dbpanel agent unlock-master (perintah itu menyebut server mana yang harus diperiksa, bertanya dulu, dan hanya menghapus catatan ini), lalu ulangi langkah ini"
)

// p404NoteOnly is P404 for the noted server_uuid(s) on a server that is not
// master: P467 in place of the last sentence (only the note goes), or P473
// (a lock file goes too, ruling R284 m-2). panel is what P404 says of the
// panel's address.
func p404NoteOnly(uuids, panel string, lockToo bool) string {
	t := wantP404Text(uuids, wantP404LeaseLost, panel, "tidak ada")
	i := strings.Index(t, "Sesudah ya, perintah ini mengganti")
	if lockToo {
		return t[:i] + wantP473
	}
	return t[:i] + wantP467
}

func TestUnlockNoteNonMasterNoteOnly(t *testing.T) {
	for _, role := range []string{"replica", "quarantined", "unassigned"} {
		t.Run(role+"/ya", func(t *testing.T) {
			r := newUnlockRig(t, role, mysql.PromoteLock{})
			putNote(t, r, noteTestUUID+"\n")
			code, out, errOut := r.run("ya\n")
			want := p404NoteOnly(noteTestUUID, "tidak ada (berkas kunci tidak ada)", false) + "\n" + fmt.Sprintf(wantP468, role, noteTestUUID) + wantP469 + "\n"
			if code != 0 || out != want || errOut != "" {
				t.Fatalf("code %d, stdout %q, stderr %q; want 0 and %q", code, out, errOut, want)
			}
			if noteStands(t, r) {
				t.Error("the note stands after ya")
			}
			if len(r.fs.calls) != 0 {
				t.Errorf("MySQL was reached: %q", r.fs.calls)
			}
		})
	}
	t.Run("other answer keeps the note", func(t *testing.T) {
		r := newUnlockRig(t, "replica", mysql.PromoteLock{})
		putNote(t, r, noteTestUUID+"\n")
		code, out, _ := r.run("tidak\n")
		if code != 1 || !strings.HasSuffix(out, unlockMasterCancelled+"\n") || !noteStands(t, r) {
			t.Errorf("code %d, stdout %q, note %v; want 1, cancelled, note kept", code, out, noteStands(t, r))
		}
	})
	t.Run("--ya is refused", func(t *testing.T) {
		r := newUnlockRig(t, "replica", mysql.PromoteLock{})
		putNote(t, r, noteTestUUID+"\n")
		code, out, errOut := r.run("", "--ya")
		if code != 1 || out != "" || errOut != fmt.Sprintf(wantP466, noteTestUUID)+"\n" || !noteStands(t, r) {
			t.Errorf("code %d, stdout %q, stderr %q, note %v; want 1 and P466, note kept", code, out, errOut, noteStands(t, r))
		}
	})
	t.Run("two noted server_uuids", func(t *testing.T) {
		r := newUnlockRig(t, "replica", mysql.PromoteLock{})
		putNote(t, r, noteTestUUID+"\n"+noteOtherUUID+"\n")
		both := noteTestUUID + ", " + noteOtherUUID
		code, out, _ := r.run("ya\n")
		if code != 0 || !strings.Contains(out, fmt.Sprintf(wantP468, "replica", both)) || noteStands(t, r) {
			t.Errorf("code %d, stdout %q, note %v", code, out, noteStands(t, r))
		}
	})
}

// addingReader answers "ya" and, as the answer is read, adds another
// server_uuid to the note: a candidate the agent noted while root read.
type addingReader struct {
	t    *testing.T
	r    *unlockRig
	done bool
}

func (a *addingReader) Read(b []byte) (int, error) {
	if a.done {
		return 0, io.EOF
	}
	a.done = true
	putNote(a.t, a.r, noteTestUUID+"\n"+noteOtherUUID+"\n")
	return copy(b, "ya\n"), nil
}

// A server_uuid added after the question stays (P470 names it).
func TestUnlockNoteNonMasterKeepsUUIDAddedMeanwhile(t *testing.T) {
	r := newUnlockRig(t, "replica", mysql.PromoteLock{})
	putNote(t, r, noteTestUUID+"\n")
	var stdout, stderr bytes.Buffer
	code := mainUnlockMaster([]string{"--dir", r.dir}, &addingReader{t: t, r: r}, &stdout, &stderr)
	if code != 1 || !strings.HasPrefix(stderr.String(), "Catatan kandidat promote di server ini tidak bisa dihapus (") || !strings.Contains(stderr.String(), noteOtherUUID) {
		t.Errorf("code %d, stderr %q; want 1 and P470 naming the added server_uuid", code, stderr.String())
	}
	n, stands := r.p.ReadLeftoverNote()
	if !stands || n.Err != nil || strings.Join(n.UUIDs, ",") != noteOtherUUID {
		t.Errorf("note = %+v, %v; want only the added server_uuid", n, stands)
	}
}

// An unassigned server held by lock-master with the note: no longer P466
// (a text naming the command itself); only the note goes, the lock-master
// lock stays for the next unlock-master, and MySQL is not reached.
func TestUnlockNoteUnassignedCLILock(t *testing.T) {
	r := markerPathRig(t, "unassigned", "cli")
	putNote(t, r, noteTestUUID+"\n")
	code, out, errOut := r.run("ya\n")
	want := p404NoteOnly(noteTestUUID, "tidak ada", false) + "\n" + fmt.Sprintf(wantP468, "unassigned", noteTestUUID) + wantP469 + "\n"
	if code != 0 || out != want || errOut != "" {
		t.Fatalf("code %d, stdout %q, stderr %q; want 0 and %q", code, out, errOut, want)
	}
	if noteStands(t, r) || len(r.fs.calls) != 0 {
		t.Errorf("note %v, calls %q; want the note gone and MySQL not reached", noteStands(t, r), r.fs.calls)
	}
	if l, ok := r.lock(); !ok || l.Candidate != mysql.CLILockCandidate {
		t.Errorf("lock = %+v, %v; want the lock-master lock kept", l, ok)
	}
}

// An unassigned server held by lock-master with an armed entry and no note,
// or with an armed record that cannot be read: like the note, it takes the
// note-only exit before the lock-master path, so openMaster's early return
// for a role that is not master never runs with a note or an armed entry to
// remove (a lock-master lock stands, so no new entry can be armed after
// that first read). MySQL is not reached and the open text never prints.
func TestUnlockArmedUnassignedCLILockNeverOpens(t *testing.T) {
	for _, c := range []struct {
		name string
		line string
	}{
		{"armed entry", armedLineCLI(armedTestNonce, noteTestUUID)},
		{"armed record unreadable", "bukan baris"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := markerPathRig(t, "unassigned", "cli")
			putArmedCLI(t, r.dir, c.line)
			_, out, errOut := r.run("ya\n")
			if strings.Contains(out+errOut, unlockMasterDone) || r.fs.opened || len(r.fs.calls) != 0 {
				t.Errorf("stdout %q, stderr %q, opened %v, calls %q; want the note-only exit, MySQL not reached",
					out, errOut, r.fs.opened, r.fs.calls)
			}
			if !strings.Contains(out, "Server ini dipin sebagai unassigned dan ") {
				t.Errorf("stdout %q; want the note-only question", out)
			}
			if l, ok := r.lock(); !ok || l.Candidate != mysql.CLILockCandidate {
				t.Errorf("lock = %+v, %v; want the lock-master lock kept", l, ok)
			}
		})
	}
}

// A candidate's lock beside the note on a role that is not master (replaces
// fix round 1's TestUnlockCandidateLockBesideNoteNonMaster, where the note
// stayed): P404 for the noted candidate with both last sentences, P468, the
// lock's own question (P174); ya to both removes the lock file and the note.
func TestUnlockCandidateLockBesideNoteNonMaster(t *testing.T) {
	t.Run("ya, ya", func(t *testing.T) {
		l := claimRuleLock()
		r := newUnlockRig(t, "replica", l)
		putNote(t, r, noteTestUUID+"\n")
		code, out, errOut := r.run("ya\nya\n")
		want := p404NoteOnly(noteTestUUID, "tidak ada", true) + "\n" + fmt.Sprintf(wantP474, "replica", noteTestUUID) +
			fmt.Sprintf(unlockStaleLockAsk, "replica", l.Candidate, l.Deadline.Local().Format(time.RFC3339)) +
			unlockStaleLockDone + "\n" + wantP469 + "\n"
		if code != 0 || out != want || errOut != "" {
			t.Fatalf("code %d, stdout %q, stderr %q; want 0 and %q", code, out, errOut, want)
		}
		if _, ok := r.lock(); ok || noteStands(t, r) || r.fs.opened {
			t.Errorf("lock %v, note %v, opened %v; want both gone, nothing opened", ok, noteStands(t, r), r.fs.opened)
		}
	})
	t.Run("ya, then no to the lock: nothing removed", func(t *testing.T) {
		r := newUnlockRig(t, "replica", claimRuleLock())
		putNote(t, r, noteTestUUID+"\n")
		code, _, _ := r.run("ya\ntidak\n")
		if _, ok := r.lock(); code != 1 || !ok || !noteStands(t, r) {
			t.Errorf("code %d, lock %v, note %v; want 1, both kept", code, ok, noteStands(t, r))
		}
	})
	t.Run("--ya is refused", func(t *testing.T) {
		r := newUnlockRig(t, "replica", claimRuleLock())
		putNote(t, r, noteTestUUID+"\n")
		code, _, errOut := r.run("", "--ya")
		if _, ok := r.lock(); code != 1 || errOut != fmt.Sprintf(wantP466, noteTestUUID)+"\n" || !ok || !noteStands(t, r) {
			t.Errorf("code %d, stderr %q, lock %v, note %v", code, errOut, ok, noteStands(t, r))
		}
	})
}

// A lock-master lock on a replica beside the note: P468, then the existing
// question for that lock (P347); ya to both removes the lock file and the
// note.
func TestUnlockNoteReplicaCLILock(t *testing.T) {
	r := markerPathRig(t, "replica", "cli")
	putNote(t, r, noteTestUUID+"\n")
	code, out, errOut := r.run("ya\nya\n")
	want := p404NoteOnly(noteTestUUID, "tidak ada", true) + "\n" + fmt.Sprintf(wantP474, "replica", noteTestUUID) +
		fmt.Sprintf(unlockCLILockAsk, "replica") + unlockCLILockDone + "\n" + wantP469 + "\n"
	if code != 0 || out != want || errOut != "" {
		t.Fatalf("code %d, stdout %q, stderr %q; want 0 and %q", code, out, errOut, want)
	}
	if _, ok := r.lock(); ok || noteStands(t, r) || len(r.fs.calls) != 0 {
		t.Errorf("lock %v, note %v, calls %q", ok, noteStands(t, r), r.fs.calls)
	}
}

// An unreadable lock file on a role that is not master beside the note: only
// the note goes; the lock file is left as it is.
func TestUnlockNoteNonMasterUnreadableLock(t *testing.T) {
	r := markerPathRig(t, "replica", "unreadable")
	putNote(t, r, noteTestUUID+"\n")
	code, out, errOut := r.run("ya\n")
	if code != 0 || !strings.HasPrefix(out, p404NoteOnly(noteTestUUID, "tidak ada (berkas kunci tidak bisa dibaca)", false)+"\n") ||
		!strings.HasSuffix(out, wantP469+"\n") || errOut != "" {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	if noteStands(t, r) {
		t.Error("the note stands")
	}
	if _, err := os.Stat(filepath.Join(r.dir, mysql.LockFile)); err != nil {
		t.Errorf("the lock file was removed: %v", err)
	}
}
