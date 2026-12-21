package agent

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// root's unlock-master over the armed record (ruling R292): before the
// question it only reads. The armed entries with no lock file of their nonce
// are shown with the note's server_uuids (Pins.ReadLeftoverNoteArmed) and
// become the note only after "ya", under the lock file's flock, before
// dbp-nobody (unlockConvertAfterYa).

// The armed forms of the texts printed before the question (ruling R292
// point 3, not in the spec): where root is shown a server_uuid that only the
// armed record holds, the server does not hold the note yet, so each clause
// that says it does is replaced, and only that clause.
const (
	// P466, P468 and P474: what the server holds.
	textNoteHolds  = "memegang catatan bahwa kandidat"
	textArmedHolds = "menyimpan tanda bahwa kandidat"
	// P467, P468, P473 and P474: what goes after ya.
	textNoteGoes  = "menghapus catatan itu"
	textArmedGoes = "menghapus tanda itu"
	// P467: after it went.
	textNoteGone  = "Sesudah catatan dihapus"
	textArmedGone = "Sesudah tanda itu dihapus"
	// P468: the question's last words.
	textNoteAsk  = "Ketik ya untuk menghapus catatan,"
	textArmedAsk = "Ketik ya untuk menghapus tanda itu,"
	// P466: what the command it names removes.
	textNoteGoesThis  = "hanya menghapus catatan ini"
	textArmedGoesThis = "hanya menghapus tanda ini"
	// P462 (--ya on a master): its first clause, around the server_uuid(s).
	textP462Locked   = "master ini terkunci dengan tanda kunci promote untuk kandidat dengan server_uuid "
	textP462Armed    = "master ini menyimpan tanda bahwa kandidat promote dengan server_uuid "
	textP462Why      = ", tetapi tanpa berkas kunci di server ini, jadi kandidat itu mungkin sudah membuka tulis;"
	textP462ArmedWhy = " mungkin sudah membuka tulis, tanpa berkas kunci di server ini;"
)

// textP477 is P477 (ruling R292 point 4, not in the spec): unlock-master
// stopped after "ya" because the agent directory could not be written, on a
// master whose MySQL it could not read whole (where P471's clauses about the
// agent are not known to hold): the cause (textP477Note, or the armed
// record's write error), the agent directory.
const textP477 = "perintah ini berhenti sebelum membuka apa pun: %v. Perintah ini tidak mengubah MySQL server ini. Perbaiki direktori agent %s (ruang disk, pemilik root, izin tulis), lalu jalankan lagi di server ini: sudo dbpanel agent unlock-master"

// textP477Note is P477's cause for a note that could not be written: the
// server_uuid(s), why.
const textP477Note = "catatan kandidat promote dengan server_uuid %s tidak bisa ditulis (%v)"

// armedForm is s with each pair (old, new) of the armed forms replaced once,
// when root is shown a server_uuid that only the armed record holds; s as it
// is otherwise.
func armedForm(n mysql.LeftoverNote, s string, pairs ...string) string {
	if len(n.ArmedOnly) == 0 {
		return s
	}
	for i := 0; i+1 < len(pairs); i += 2 {
		s = strings.Replace(s, pairs[i], pairs[i+1], 1)
	}
	return s
}

// p467For and p473For are P467 and P473 for the note n as unlock-master read
// it.
func p467For(n mysql.LeftoverNote) string {
	return armedForm(n, textP467, textNoteGoes, textArmedGoes, textNoteGone, textArmedGone)
}

func p473For(n mysql.LeftoverNote) string {
	return armedForm(n, textP473, textNoteGoes, textArmedGoes)
}

// noteQuestionFor is noteQuestion (P468 or P474) for the note n as root's
// unlock-master read it.
func noteQuestionFor(n mysql.LeftoverNote, role string, lockToo bool) string {
	q := textP468
	if lockToo {
		q = textP474
	}
	q = armedForm(n, q, textNoteHolds, textArmedHolds, textNoteGoes, textArmedGoes, textNoteAsk, textArmedAsk)
	return noteQuestionText(q, role, n.UUIDText())
}

// noteYaRefusal is unlock-master's refusal of --ya under the note n (as it
// read it): P462 on a master, P466 elsewhere, each in its armed form.
func noteYaRefusal(n mysql.LeftoverNote, master bool) string {
	if master {
		return armedForm(n, mysql.LeftoverNoteText(n), textP462Locked, textP462Armed, textP462Why, textP462ArmedWhy)
	}
	return armedForm(n, mysql.LeftoverNoteNonMasterText(n), textNoteHolds, textArmedHolds, textNoteGoesThis, textArmedGoesThis)
}

// unlockConvertAfterYa is unlock-master's conversion of the armed record into
// the note (ruling R284 3.5), run only after "ya" and under the lock file's
// flock the caller holds, before dbp-nobody and the opening (ruling R292
// point 2). db is this server's MySQL when the command reads it (nil: none).
// A note that could not be written stops the command, nothing opened, with
// P471 where its clauses hold (role is not master, where the agent never
// exempts an entry, or MySQL was read whole), P477 otherwise; an armed
// record that could not be written, P477. An armed record that cannot be
// read is left for the note paths (root was shown P476's phrase).
func unlockConvertAfterYa(ctx context.Context, p *mysql.Pins, db *sql.DB, role string, stderr io.Writer) bool {
	err := mysql.ConvertArmedUnlockCLI(ctx, p, db)
	if _, unread := errors.AsType[*mysql.ArmedUnreadError](err); err == nil || unread {
		return true
	}
	if ne, ok := errors.AsType[*mysql.ArmedNoteError](err); ok {
		if role == "master" && !ne.Read {
			fmt.Fprintf(stderr, textP477+"\n", fmt.Sprintf(textP477Note, strings.Join(ne.UUIDs, ", "), ne.Err), ne.Dir)
			return false
		}
		fmt.Fprintln(stderr, err.Error())
		return false
	}
	fmt.Fprintf(stderr, textP477+"\n", err, p.Dir())
	return false
}
