package agent

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// unlock-master on a server that is not pinned master and holds the note of
// a candidate that may have opened writes (ruling R282, I-2): the exit P466
// names. MySQL is never reached and the marker never changed here.

const (
	// textP467 is P467 (ruling R282): P404's last sentence on a server that
	// is not master and holds the note; it replaces textP404NonMaster where
	// only the note goes, and follows it where a lock file goes too.
	textP467 = "Sesudah ya, perintah ini hanya menghapus catatan itu; MySQL server ini tidak dibuka dan tidak diubah. Sesudah catatan dihapus, server ini bisa dibuka dari panel menurut aturan yang biasa. " + textStartAgain
	// textP468 is P468 (ruling R282), the question: the pinned role and the
	// noted server_uuid(s).
	textP468 = "Server ini dipin sebagai %s dan memegang catatan bahwa kandidat dengan server_uuid %s mungkin sudah membuka tulis saat server ini masih master. Perintah ini hanya menghapus catatan itu dan tidak membuka MySQL server ini; bila server dengan server_uuid itu bisa ditulis, server itu kini master: jangan jadikan server ini master lagi. Ketik ya untuk menghapus catatan, atau apa saja untuk membatalkan: "
	// textP473 is P473 (ruling R284): P404's last part where the note and a
	// lock file both go; it replaces textP404NonMaster + " " + textP467.
	textP473 = "Sesudah ya pada setiap pertanyaan berikut, perintah ini hanya menghapus catatan itu dan berkas kunci promote; MySQL server ini tidak dibuka dan tidak diubah, termasuk tanda kunci di dalamnya. Membuka server ini kelak tetap menuntut tanda itu diganti lebih dulu. " + textStartAgain
	// textP474 is P474 (ruling R284), the question in place of P468 when a
	// lock file goes too: the pinned role and the noted server_uuid(s).
	textP474 = "Server ini dipin sebagai %s dan memegang catatan bahwa kandidat dengan server_uuid %s mungkin sudah membuka tulis saat server ini masih master. Sesudah ya di sini dan di pertanyaan berikutnya, perintah ini menghapus catatan itu dan berkas kunci promote server ini; MySQL server ini tidak dibuka. Bila server dengan server_uuid itu bisa ditulis, server itu kini master: jangan jadikan server ini master lagi. Ketik ya untuk melanjutkan, atau apa saja untuk membatalkan: "
	// textPinnedAs and textPinnedNone are the role part of P468 and P474;
	// the second is the empty-role form (ruling R284, m-4).
	textPinnedAs   = "dipin sebagai %s"
	textPinnedNone = "tidak dipin ke peran apa pun"
	// textP469 is P469 (ruling R282): the note was removed.
	textP469 = "Catatan kandidat promote dihapus. MySQL server ini tidak diubah."
	// textP470 is P470 (ruling R282): the note could not be removed; %v is
	// why.
	textP470 = "Catatan kandidat promote di server ini tidak bisa dihapus (%v). Perbaiki sebabnya lalu jalankan perintah ini lagi."
)

// unlockNoteNonMaster is unlock-master on a server pinned role (not master)
// that holds note n, whatever lock file stands (l when locked, lerr when it
// cannot be read):
//
//   - --ya is refused (P466), as under a note on a master;
//   - P404 for the noted server_uuid(s), P467 its last sentence, then P468;
//   - a candidate's lock: its state is read and its own P404 and question
//     (P174) follow, as on any other role; a lock-master lock on a replica or
//     quarantined server: its question (P347). After ya to both, that lock
//     file is removed as those rules do, then the note;
//   - no lock file, one that cannot be read, or a lock-master lock on an
//     unassigned server (the existing rule for it opens MySQL, which is not
//     done here): only the note goes; the lock file is left as it is.
//
// The note is removed under the lock file's flock, never while a question
// waits, and only what root was shown: a server_uuid added since stays
// (P470 names it).
func unlockNoteNonMaster(p *mysql.Pins, role string, n mysql.LeftoverNote, l mysql.PromoteLock, locked bool, lerr error,
	yes bool, rd *bufio.Reader, stdout, stderr io.Writer) (code int) {
	if yes {
		fmt.Fprintln(stderr, noteYaRefusal(n, false))
		return 1
	}
	candidate := lerr == nil && locked && l.Candidate != mysql.CLILockCandidate
	cliElsewhere := lerr == nil && locked && l.Candidate == mysql.CLILockCandidate && (role == "replica" || role == "quarantined")
	lockToo := candidate || cliElsewhere

	u := &unlockRun{p: p, dir: p.Dir(), role: role, rd: rd, stdout: stdout, stderr: stderr, l: l}
	if candidate {
		u.uuid, u.panel = l.CandidateUUID, l.Candidate
		if code, ok := u.readState(); !ok {
			return code
		}
	}
	panel := "tidak ada"
	switch {
	case lerr != nil:
		panel = "tidak ada (berkas kunci tidak bisa dibaca)"
	case !locked:
		panel = "tidak ada (berkas kunci tidak ada)"
	}
	if u.seen == "" {
		u.setSeen()
	}
	last := p467For(n)
	if lockToo {
		last = p473For(n)
	}
	i := strings.Index(textP404, "Sesudah ya, perintah ini mengganti")
	nt := n.UUIDText()
	fmt.Fprintf(stdout, textP404[:i]+last+"\n", nt, causeLeaseLostText, panel, u.seen, nt)
	if candidate {
		u.printP404()
	}
	ask := func(q string) bool {
		fmt.Fprint(stdout, q)
		line, _ := rd.ReadString('\n')
		if strings.TrimSpace(line) != "ya" {
			fmt.Fprintln(stdout, unlockMasterCancelled)
			return false
		}
		return true
	}
	if !ask(noteQuestionFor(n, role, lockToo)) {
		return 1
	}
	switch {
	case candidate:
		if !ask(fmt.Sprintf(unlockStaleLockAsk, role, l.Candidate, l.Deadline.Local().Format(time.RFC3339))) {
			return 1
		}
	case cliElsewhere:
		if !ask(fmt.Sprintf(unlockCLILockAsk, role)) {
			return 1
		}
	}
	// After ya the armed record may have become the note: a stop from here on
	// says what the note that stands does (P482).
	defer func() {
		if code != 0 {
			u.sayNoteLeft(code)
		}
	}()
	// Nothing is removed on what was shown unless the role is the same; it is
	// read again under the flock before anything goes.
	roleSame := func() bool {
		now, err := p.RoleErr()
		if err != nil || now != role {
			fmt.Fprintln(stderr, setRoleChanged)
			return false
		}
		return true
	}
	if !roleSame() {
		return 1
	}
	switch {
	case candidate:
		// The lock file goes under the flock as on any other role (item 5),
		// and the note in the same hold; enter converts the armed record
		// first (ruling R292).
		// enterCode, not code: the deferred P768 below sets the result.
		o, enterCode := u.enter()
		if o == nil {
			return enterCode
		}
		defer o.release()
		removeCode, unsynced := u.removeOnly(o)
		if unsynced != nil {
			// The file is gone: the note goes all the same, then this is said.
			defer func() {
				fmt.Fprintf(stderr, unlockRemovedUnsynced+"\n", unsynced)
				code = 1
			}()
		}
		if removeCode != 0 {
			return removeCode
		}
		return clearNoteNonMaster(p, n, stdout, stderr)
	case cliElsewhere:
		// The armed record is converted before anything goes (ruling R292),
		// in a hold of its own: ClearCLILockOf takes the flock itself.
		unlock, err := p.LockFlockCLI()
		if err != nil {
			fmt.Fprintf(stderr, textArmedFlockFailed+"\n", err)
			return 1
		}
		ok := roleSame() && unlockConvertAfterYa(context.Background(), p, nil, role, stderr)
		unlock()
		if !ok {
			return 1
		}
		removed, err := p.ClearCLILockOf(l)
		if errors.Is(err, mysql.ErrUnsynced) {
			// The file is gone: the note goes all the same, then this is said.
			defer func(err error) {
				fmt.Fprintf(stderr, unlockRemovedUnsynced+"\n", err)
				code = 1
			}(err)
			removed, err = true, nil
		}
		if err != nil {
			fmt.Fprintf(stderr, unlockCLILockFailed+"\n", err)
			return 1
		}
		if !removed {
			fmt.Fprintln(stderr, unlockMasterLockChanged)
			return 1
		}
		fmt.Fprintln(stdout, unlockCLILockDone)
	}
	unlock, err := p.LockFlockCLI()
	if err != nil {
		fmt.Fprintf(stderr, armedForm(n, textP470, textNoteSubject, textArmedSubject)+"\n", err)
		return 1
	}
	defer unlock()
	if !roleSame() {
		return 1
	}
	if !cliElsewhere && !unlockConvertAfterYa(context.Background(), p, nil, role, stderr) {
		// Only the note goes: the armed record is converted in the same hold
		// first (ruling R292).
		return 1
	}
	return clearNoteNonMaster(p, n, stdout, stderr)
}

// noteQuestion is the question on a server pinned role that holds the note
// nt.
// nt: P468, or P474 when a lock file goes too; an empty role takes the
// empty-role form.
func noteQuestion(role, nt string, lockToo bool) string {
	q := textP468
	if lockToo {
		q = textP474
	}
	return noteQuestionText(q, role, nt)
}

// noteQuestionText is the question q (P468 or P474, in either form) for the
// pinned role and the noted server_uuid(s) nt.
func noteQuestionText(q, role, nt string) string {
	if role == "" {
		return fmt.Sprintf(strings.Replace(q, textPinnedAs, textPinnedNone, 1), nt)
	}
	return fmt.Sprintf(q, role, nt)
}

// clearNoteNonMaster removes what root was shown of the note (the caller
// holds the lock file's flock): P469, or P470 with why.
func clearNoteNonMaster(p *mysql.Pins, shown mysql.LeftoverNote, stdout, stderr io.Writer) int {
	failed := armedForm(shown, textP470, textNoteSubject, textArmedSubject)
	if err := p.ClearLeftoverNote(shown); err != nil {
		fmt.Fprintf(stderr, failed+"\n", err)
		return 1
	}
	// A8: the armed entries root was shown (and an unreadable record, when
	// that was shown) go with the note.
	if err := p.ClearArmedShown(shown, ""); err != nil {
		fmt.Fprintf(stderr, failed+"\n", err)
		return 1
	}
	fmt.Fprintln(stdout, armedForm(shown, textP469, textNoteSubject, textArmedSubject))
	return 0
}
