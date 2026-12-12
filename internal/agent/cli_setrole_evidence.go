package agent

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// Texts of set-role master with evidence of a former replica (spec 5.3).
const (
	// setRoleEvidenceP394 is P394: %s is the cause (P392a to P392c, or
	// setRoleCauseChannel).
	setRoleEvidenceP394 = "Server ini bekas replika (%s): datanya salinan master lain. " + setRoleEvidenceTail
	// setRoleEvidenceP394Unreadable is P394 with the first sentence of P392e
	// for evidence that could not be read; %v is the error of the read.
	setRoleEvidenceP394Unreadable = "Agent tidak bisa memastikan server ini bukan bekas replika (%v). " + setRoleEvidenceTail
	// setRoleEvidenceTail is what P394 says after its first sentence.
	setRoleEvidenceTail = "Setelah perintah ini: server ini dipin sebagai master dan panel boleh membukanya untuk ditulis. " +
		"Bila master lama itu masih dipakai aplikasi, Anda akan punya dua server yang menerima tulisan, dan datanya bercabang tanpa bisa disatukan lagi. " +
		"Lanjutkan hanya bila master lama itu tidak lagi dipakai aplikasi, atau server ini sengaja dipisah sebagai server mandiri. " +
		"Perintah ini tidak menghentikan replikasi."
	// setRoleEvidenceP394Claimed is P394's own form for a candidate's lock
	// that root released (N3); %[1]s is the candidate's server_uuid.
	setRoleEvidenceP394Claimed = "Kunci promote server ini pernah diklaim kandidat dengan server_uuid %[1]s, lalu dilepas root; kandidat itu mungkin sudah menjadi master. " +
		"Setelah perintah ini: server ini dipin sebagai master dan panel boleh membukanya untuk ditulis. " +
		"Bila server dengan server_uuid %[1]s bisa ditulis, Anda akan punya dua master dan datanya bercabang tanpa bisa disatukan lagi. " +
		"Sebelum itu, masuklah sendiri ke setiap server yang mungkin menjadi kandidat, hentikan agent di sana (sudo systemctl stop dbpanel-agent), " +
		"lalu jalankan SELECT @@GLOBAL.server_uuid, @@GLOBAL.read_only, @@GLOBAL.super_read_only; " +
		"Jangan lanjutkan bila ada server dengan server_uuid %[1]s yang menjawab 0 di salah satu angka, atau yang tidak bisa Anda periksa dan tidak bisa Anda pastikan mati."
	// setRoleEvidenceP411 is P411, printed before P394 when the source pin
	// answered the greeting; %s is the pinned address.
	setRoleEvidenceP411 = "Perhatian: master lama %s masih menjawab di port MySQL saat ini diperiksa. Pastikan aplikasi tidak lagi menulis ke sana sebelum menjawab ya."
	// setRoleEvidenceP412 is P412, added to P394 when the replication
	// channel still exists.
	setRoleEvidenceP412 = "Replikasi masih dikonfigurasi di server ini. Sesudah perintah ini panel boleh membuka server ini untuk ditulis walau replikasi masih dikonfigurasi; " +
		"tulisan dari aplikasi dan dari master lama lalu bercampur. " +
		"Hentikan dulu replikasinya (STOP REPLICA; RESET REPLICA ALL; sebagai root MySQL) kecuali Anda tahu mengapa tidak."
	// setRoleCauseChannel is P438 (not in the spec): the cause that fills
	// P394's parentheses for a replication channel, which has none of its
	// own in P392.
	setRoleCauseChannel = "replikasi masih dikonfigurasi di server ini"
)

// setRoleGreetingWait bounds the greeting probe of the source pin.
const setRoleGreetingWait = 5 * time.Second

// probeSourceGreeting sends one TCP connection without a login to the
// pinned source and reports nil when a MySQL server greets or refuses (P411).
// Tests replace it.
var probeSourceGreeting = func(ctx context.Context, host string, port int) error {
	return mysql.ProbePeer(ctx, host, port, setRoleGreetingWait)
}

// setRoleEvidenceText is what set-role master asks in place of C5 when ev is
// evidence of a former replica: [P411 +] P394 (or its unreadable first
// sentence, or the P392d form) [+ P412]; "" without evidence. answered is
// whether the source pin (ev.Source, set for the kinds that have one)
// answered the greeting; it only matters for the kinds that name a master.
func setRoleEvidenceText(ev mysql.ReplicaEvidence, answered bool) string {
	var text string
	switch ev.Kind {
	case mysql.EvidenceNone:
		return ""
	case mysql.EvidenceClaimedLock:
		return fmt.Sprintf(setRoleEvidenceP394Claimed, ev.CandidateUUID)
	case mysql.EvidenceUnreadable:
		text = fmt.Sprintf(setRoleEvidenceP394Unreadable, mysql.EvidenceCause(ev))
	case mysql.EvidenceChannel:
		text = fmt.Sprintf(setRoleEvidenceP394, setRoleCauseChannel) + " " + setRoleEvidenceP412
	default:
		text = fmt.Sprintf(setRoleEvidenceP394, mysql.EvidenceCause(ev))
	}
	if answered && ev.Source != "" && evidenceNamesSourcePin(ev.Kind) {
		text = fmt.Sprintf(setRoleEvidenceP411, ev.Source) + "\n" + text
	}
	return text
}

// evidenceNamesSourcePin reports whether ev.Source of this kind is the
// pinned source (E1, or the pin beside an E3, E4 or unreadable evidence),
// not an E2 record's.
func evidenceNamesSourcePin(k mysql.EvidenceKind) bool {
	switch k {
	case mysql.EvidenceSourcePin, mysql.EvidenceChannel, mysql.EvidenceForeignGTID, mysql.EvidenceUnreadable:
		return true
	}
	return false
}

// cliSetRoleEvidence reads what set-role master asks about on this server:
// the evidence of a former replica (MySQL first, then the files; a MySQL that
// is not installed, not running or does not answer in setRoleMySQLWait has
// none to give, so the files alone count), whether MySQL follows (as
// cliMySQLFollowsHost) and the host error P314 is about. Evidence is read
// first and the follow check only runs when MySQL answered, so a hung MySQL
// holds the command up for setRoleMySQLWait once.
func cliSetRoleEvidence(dir string, p *mysql.Pins) (ev mysql.ReplicaEvidence, follows bool, hostErr error) {
	h, err := cliMySQLHost(dir)
	if err != nil {
		if !errors.Is(err, mysql.ErrNoMysqld) {
			hostErr = err
		}
		return withSourcePin(mysql.ReadFileEvidence(p), p), false, hostErr
	}
	ctx, cancel := context.WithTimeout(context.Background(), setRoleMySQLWait)
	defer cancel()
	db, err := h.Open(ctx)
	if err != nil {
		if mysql.ServerAnswered(err) {
			// A refused login or statement: what MySQL holds cannot be
			// read, so it counts as evidence (P392e) and it may follow.
			return withSourcePin(mysql.ReplicaEvidence{Kind: mysql.EvidenceUnreadable, Err: fmt.Errorf("MySQL tidak bisa dibuka: %w", err)}, p), true, nil
		}
		// MySQL is not running or did not answer in time: the files alone.
		return withSourcePin(mysql.ReadFileEvidence(p), p), false, nil
	}
	defer db.Close()
	ev = mysql.ReadReplicaEvidenceDB(ctx, db, p)
	if mysqlSilent(ev) {
		// MySQL stopped answering mid-read; unless the files cannot be read
		// either, there is nothing but the files to go by.
		if files := mysql.ReadFileEvidence(p); files.Kind != mysql.EvidenceUnreadable {
			ev = files
		}
		return withSourcePin(ev, p), false, nil
	}
	f, err := mysql.FollowsOrLocked(ctx, db)
	if err != nil {
		f = mysql.ServerAnswered(err)
	}
	return withSourcePin(ev, p), f, nil
}

// withSourcePin fills ev.Source with the pinned source for the kinds that do
// not carry it (E3, E4, unreadable), for the greeting probe and P411.
func withSourcePin(ev mysql.ReplicaEvidence, p *mysql.Pins) mysql.ReplicaEvidence {
	if host, port, ok := p.Source(); ok && ev.Source == "" && evidenceNamesSourcePin(ev.Kind) {
		ev.Source = net.JoinHostPort(host, strconv.Itoa(port))
	}
	return ev
}

// cliSetRoleGreeted probes the pinned source of ev once and reports whether
// a MySQL server answered. Only the kinds that name a master are probed.
func cliSetRoleGreeted(ev mysql.ReplicaEvidence) bool {
	if ev.Source == "" || !evidenceNamesSourcePin(ev.Kind) {
		return false
	}
	host, port, err := mysql.ParseSource(ev.Source)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), setRoleGreetingWait+time.Second)
	defer cancel()
	return probeSourceGreeting(ctx, host, port) == nil
}

// mysqlSilent reports whether ev is unreadable because MySQL went past the
// bound mid-read, as against a MySQL that answered with an error or a value
// that cannot be judged: those count as evidence (P392e).
func mysqlSilent(ev mysql.ReplicaEvidence) bool {
	return ev.Kind == mysql.EvidenceUnreadable && ev.Err != nil && !mysql.ServerAnswered(ev.Err) &&
		errors.Is(ev.Err, context.DeadlineExceeded)
}
