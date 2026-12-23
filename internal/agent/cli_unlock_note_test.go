package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// root's unlock-master under the note of a leftover -u marker (ruling R278):
// the only exit. Fake MySQL session, no mysqld.

const (
	noteTestUUID = "aaaaaaaabbbbccccddddeeeeeeeeeeee"

	// P463 (not in the ruling): the question when the note stands.
	wantP463 = "Agent server ini mencatat bahwa kandidat dengan server_uuid %s mungkin sudah membuka tulis. Perintah ini mengganti tanda kunci promote di MySQL-nya bila masih ada, lalu membuka MySQL server ini untuk ditulis tanpa memeriksa kandidat atau replika mana pun; bila server itu sudah menjadi master, Anda akan punya dua master yang bisa ditulis. Bila perintah ini berhenti sesudah ya sebelum selesai, catatan itu bisa tetap ada; selama catatan itu ada, agent (bila berjalan) mengunci MySQL server ini baca-saja, juga bila sekarang bisa ditulis, dan jalan keluarnya menjalankan perintah ini lagi. Ketik ya untuk melanjutkan, atau apa saja untuk membatalkan: "
	// P464 (not in the ruling): opened, but the note could not be removed.
	wantP464 = "MySQL server ini sudah bisa ditulis, tetapi catatan kandidat promote di server ini tidak bisa dihapus (%v). Selama catatan itu ada, agent server ini (bila berjalan) mengunci MySQL server ini baca-saja lagi dalam sekitar 30 detik, server ini tidak bisa dibuka dari panel, dan promote terencana dan lock-master ditolak. Perbaiki sebabnya lalu jalankan perintah ini lagi."
	// P465 (ruling R280).
	wantP465 = `%s ditolak: server ini masih memegang catatan bahwa kandidat dengan server_uuid %s mungkin sudah membuka tulis, jadi master ini tidak dikunci untuk kandidat lain: dua server bisa menjadi master. Bila server dengan server_uuid itu bisa ditulis, server itu kini master: jangan promote server lain dari master ini. Bila Anda sudah memastikan server itu tidak bisa ditulis, jalankan di server ini sudo dbpanel agent unlock-master (perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu), lalu ulangi langkah ini`
	// P462, as the ruling gives it.
	wantP462 = "master ini memegang catatan bahwa kandidat dengan server_uuid %s mungkin sudah membuka tulis, jadi panel tidak boleh membuka master ini. Bila server dengan server_uuid %s bisa ditulis, server itu kini master: jangan buka server ini. Bila Anda sudah memastikan server itu tidak bisa ditulis, jalankan di server ini sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu"
)

func putNote(t *testing.T, r *unlockRig, content string) string {
	t.Helper()
	path := filepath.Join(r.dir, mysql.LeftoverNoteFile)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func noteStands(t *testing.T, r *unlockRig) bool {
	t.Helper()
	_, ok := r.p.ReadLeftoverNote()
	return ok
}

func p404Note(uuid string) string {
	return wantP404Text(uuid, wantP404LeaseLost, "tidak ada (berkas kunci tidak ada)", "tidak ada")
}

func TestUnlockNoteP404AskThenOpensAndClears(t *testing.T) {
	for _, tc := range []struct {
		name   string
		marker markerState
	}{
		{"marker already nobody", markerState{}},
		{"marker still -u", markerState{Leftover: true, UUID: noteTestUUID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newUnlockRig(t, "master", mysql.PromoteLock{})
			r.fs.marker = tc.marker
			putNote(t, r, noteTestUUID+"\n")
			code, out, errOut := r.run("ya\n")
			want := p404Note(noteTestUUID) + "\n" + fmt.Sprintf(wantP463, noteTestUUID)
			if code != 0 || !strings.HasPrefix(out, want) || !strings.HasSuffix(out, unlockC7+"\n") || errOut != "" {
				t.Fatalf("code %d, stdout %q, stderr %q; want 0, P404 with the noted uuid, P463, C7", code, out, errOut)
			}
			if !r.fs.opened {
				t.Error("not opened after ya")
			}
			if noteStands(t, r) {
				t.Error("the note stands after a successful opening")
			}
		})
	}
}

func TestUnlockNoteAnswerOtherThanYaKeepsNote(t *testing.T) {
	r := newUnlockRig(t, "master", mysql.PromoteLock{})
	putNote(t, r, noteTestUUID+"\n")
	code, out, _ := r.run("tidak\n")
	if code != 1 || !strings.Contains(out, unlockMasterCancelled) || r.fs.opened || !noteStands(t, r) {
		t.Errorf("code %d, stdout %q, opened %v, note %v; want cancelled, note kept", code, out, r.fs.opened, noteStands(t, r))
	}
}

// --ya follows the leftover-marker path (P418a, nothing opened): here P462.
func TestUnlockNoteYaRefusesP462(t *testing.T) {
	r := newUnlockRig(t, "master", mysql.PromoteLock{})
	putNote(t, r, noteTestUUID+"\n")
	code, out, errOut := r.run("ya\n", "--ya")
	if code != 1 || out != "" || errOut != fmt.Sprintf(wantP462, noteTestUUID, noteTestUUID)+"\n" {
		t.Errorf("code %d, stdout %q, stderr %q; want 1 and P462", code, out, errOut)
	}
	if r.fs.opened || r.fs.called("NobodyFirst") || !noteStands(t, r) {
		t.Errorf("--ya went on: %q, note %v", r.fs.calls, noteStands(t, r))
	}
}

func TestUnlockNoteKeptWhenOpeningFails(t *testing.T) {
	r := newUnlockRig(t, "master", mysql.PromoteLock{})
	putNote(t, r, noteTestUUID+"\n")
	r.fs.openErr = errors.New("MySQL menolak (test)")
	code, _, errOut := r.run("ya\n")
	if code != 1 || r.fs.opened || !noteStands(t, r) || !strings.Contains(errOut, "MySQL menolak (test)") {
		t.Errorf("code %d, stderr %q, opened %v, note %v; want 1, note kept", code, errOut, r.fs.opened, noteStands(t, r))
	}
}

func TestUnlockNoteNobodyFailureKeepsNote(t *testing.T) {
	r := newUnlockRig(t, "master", mysql.PromoteLock{})
	putNote(t, r, noteTestUUID+"\n")
	r.fs.nobody = &nobodyFailure{Cause: errors.New("lift lock busy")}
	code, _, _ := r.run("ya\n\n")
	if code != 1 || r.fs.opened || !noteStands(t, r) {
		t.Errorf("code %d, opened %v, note %v; want 1, nothing opened, note kept", code, r.fs.opened, noteStands(t, r))
	}
}

// A note that cannot be read: P404 and P463 carry why in place of the
// server_uuid (M-3), the question is asked, and ya opens and removes it.
func TestUnlockUnreadableNote(t *testing.T) {
	r := newUnlockRig(t, "master", mysql.PromoteLock{})
	path := putNote(t, r, "bukan uuid\n")
	code, out, errOut := r.run("ya\n")
	why := "catatan tidak bisa dibaca (" + path + ` memuat 1 baris yang bukan server_uuid (yang pertama: "bukan uuid"))`
	want := p404Note(why) + "\n" + fmt.Sprintf(wantP463, why)
	if code != 0 || !strings.HasPrefix(out, want) || errOut != "" || !r.fs.opened || noteStands(t, r) {
		t.Errorf("code %d, stdout %q, stderr %q, opened %v, note %v", code, out, errOut, r.fs.opened, noteStands(t, r))
	}
}

// lock-master takes no new lock under the note: P465.
func TestLockMasterRefusesUnderNote(t *testing.T) {
	r := newUnlockRig(t, "master", mysql.PromoteLock{})
	putNote(t, r, noteTestUUID+"\n")
	var stdout, stderr strings.Builder
	code := mainLockMaster([]string{"--dir", r.dir}, &stdout, &stderr)
	if code != 1 || stderr.String() != fmt.Sprintf(wantP465, "lock-master", noteTestUUID)+"\n" {
		t.Errorf("code %d, stderr %q; want 1 and P465", code, stderr.String())
	}
}
