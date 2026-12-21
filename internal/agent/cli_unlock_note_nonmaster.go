package agent

import (
	"bufio"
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
	textP467 = "Sesudah ya, perintah ini hanya menghapus catatan itu; MySQL server ini tetap baca-saja dan tidak dibuka. Sesudah catatan dihapus, server ini bisa dibuka dari panel menurut aturan yang biasa."
	// textP468 is P468 (ruling R282), the question: the pinned role and the
	// noted server_uuid(s).
	textP468 = "Server ini dipin sebagai %s dan memegang catatan bahwa kandidat dengan server_uuid %s mungkin sudah membuka tulis saat server ini masih master. Perintah ini hanya menghapus catatan itu dan tidak membuka MySQL server ini; bila server dengan server_uuid itu bisa ditulis, server itu kini master: jangan jadikan server ini master lagi. Ketik ya untuk menghapus catatan, atau apa saja untuk membatalkan: "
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
	yes bool, rd *bufio.Reader, stdout, stderr io.Writer) int {
	if yes {
		fmt.Fprintln(stderr, mysql.LeftoverNoteNonMasterText(n))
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
	last := textP467
	if lockToo {
		last = textP404NonMaster + " " + textP467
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
	if !ask(fmt.Sprintf(textP468, role, nt)) {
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
	// Nothing is removed on what was shown unless the role is the same.
	if now, err := p.RoleErr(); err != nil || now != role {
		fmt.Fprintln(stderr, setRoleChanged)
		return 1
	}
	switch {
	case candidate:
		// The lock file goes under the flock as on any other role (item 5),
		// and the note in the same hold.
		o, code := u.enter()
		if o == nil {
			return code
		}
		defer o.release()
		if code := u.removeOnly(o); code != 0 {
			return code
		}
		return clearNoteNonMaster(p, n, stdout, stderr)
	case cliElsewhere:
		removed, err := p.ClearCLILockOf(l)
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
		fmt.Fprintf(stderr, textP470+"\n", err)
		return 1
	}
	defer unlock()
	return clearNoteNonMaster(p, n, stdout, stderr)
}

// clearNoteNonMaster removes what root was shown of the note (the caller
// holds the lock file's flock): P469, or P470 with why.
func clearNoteNonMaster(p *mysql.Pins, shown mysql.LeftoverNote, stdout, stderr io.Writer) int {
	if err := p.ClearLeftoverNote(shown); err != nil {
		fmt.Fprintf(stderr, textP470+"\n", err)
		return 1
	}
	fmt.Fprintln(stdout, textP469)
	return 0
}
