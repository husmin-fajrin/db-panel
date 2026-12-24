package agent

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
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
		"Jangan lanjutkan bila ada server dengan server_uuid %[1]s yang menjawab 0 di salah satu angka, atau yang tidak bisa Anda periksa dan tidak bisa Anda pastikan mati. " +
		"Sesudah server ini dibuka atau Anda memutuskan tidak membukanya, nyalakan lagi agent yang Anda hentikan (sudo systemctl start dbpanel-agent)."
	// setRoleEvidenceP496 is P496, added to the claimed form when this server
	// was a replica of %[1]s as well (the source pin, else the record's).
	setRoleEvidenceP496 = "Server ini juga tercatat sebagai replika %[1]s. " +
		"Bila server itu masih dipakai aplikasi, Anda juga akan punya dua server yang menerima tulisan. " +
		"Jangan lanjutkan sebelum memastikan %[1]s tidak lagi dipakai aplikasi, atau server ini sengaja dipisah sebagai server mandiri."
	// setRoleEvidenceP512 is P512, the same for a source pin that could not
	// be read when it was removed or replaced.
	setRoleEvidenceP512 = "Server ini juga pernah dipin mengikuti server lain yang alamatnya tidak terbaca. " +
		"Bila server itu masih dipakai aplikasi, Anda juga akan punya dua server yang menerima tulisan. " +
		"Jangan lanjutkan sebelum memastikan semua master yang pernah diikuti server ini tidak lagi dipakai aplikasi, atau server ini sengaja dipisah sebagai server mandiri."
	// setRoleEvidenceP518 is P518, P394 for an old master that was
	// quarantined and never rebuilt; %[1]s is the server that became master.
	setRoleEvidenceP518 = "Server ini bekas master; sesudah itu server %[1]s menjadi master. " +
		"Keduanya mungkin masing-masing memuat data yang tidak ada di yang lain: jangan membuang data salah satunya, " +
		"dan jangan membuka server ini untuk ditulis, sebelum data keduanya diperiksa. " +
		"Setelah perintah ini: server ini dipin sebagai master dan panel boleh membukanya untuk ditulis. " +
		"Bila server %[1]s masih dipakai aplikasi, Anda akan punya dua server yang menerima tulisan, dan datanya bercabang tanpa bisa disatukan lagi. " +
		"Lanjutkan hanya bila server %[1]s tidak lagi dipakai aplikasi, atau server ini sengaja dipisah sebagai server mandiri. " +
		"Perintah ini tidak menghentikan replikasi."
	// setRoleEvidenceP519 is P519, P394 for a record that does not say
	// whether this server was a replica or an old master; %s is its source.
	setRoleEvidenceP519 = "Agent tidak bisa memastikan server ini bekas replika atau bekas master: catatannya (sumber %s) tidak menyebutnya. " +
		"Bila bekas master, server ini dan master penggantinya mungkin masing-masing memuat data yang tidak ada di yang lain: jangan membuang data server ini, " +
		"dan jangan membukanya untuk ditulis, sebelum data kedua server diperiksa. " +
		"Setelah perintah ini: server ini dipin sebagai master dan panel boleh membukanya untuk ditulis. " +
		"Bila server lain itu masih dipakai aplikasi, Anda akan punya dua server yang menerima tulisan, dan datanya bercabang tanpa bisa disatukan lagi. " +
		"Lanjutkan hanya bila server lain itu tidak lagi dipakai aplikasi, atau server ini sengaja dipisah sebagai server mandiri. " +
		"Perintah ini tidak menghentikan replikasi."
	// setRoleTailOtherServer ends P524 and P525, as P519 ends.
	setRoleTailOtherServer = "Setelah perintah ini: server ini dipin sebagai master dan panel boleh membukanya untuk ditulis. " +
		"Bila server lain itu masih dipakai aplikasi, Anda akan punya dua server yang menerima tulisan, dan datanya bercabang tanpa bisa disatukan lagi. " +
		"Lanjutkan hanya bila server lain itu tidak lagi dipakai aplikasi, atau server ini sengaja dipisah sebagai server mandiri. " +
		"Perintah ini tidak menghentikan replikasi."
	// setRoleEvidenceP524 is P524, P394 for foreign GTIDs without any pin or
	// record (E4).
	setRoleEvidenceP524 = "Agent tidak bisa memastikan data server ini hanya salinan: MySQL baca-saja dan memuat transaksi dari server lain, " +
		"tetapi bekas master pun bisa begitu, dan bekas master bisa memuat data yang tidak ada di server lain. " +
		"Jangan membuang data server ini, dan jangan membukanya untuk ditulis, sebelum datanya dibandingkan dengan data server lain itu. " + setRoleTailOtherServer
	// setRoleEvidenceP525 is P525, P394 for a replication channel that proves
	// no copy; P412 follows it.
	setRoleEvidenceP525 = "Replikasi masih dikonfigurasi di server ini, tetapi agent tidak bisa memastikan datanya hanya salinan: " +
		"replikasi bisa diatur juga di bekas master, yang bisa memuat data yang tidak ada di server lain. " +
		"Jangan membuang data server ini, dan jangan membukanya untuk ditulis, sebelum datanya dibandingkan dengan data server lain itu. " + setRoleTailOtherServer
	// setRoleEvidenceP520 is P520, added to P518 and P519 when MySQL could
	// not be read beside the files; %v is the error.
	setRoleEvidenceP520 = "MySQL di server ini tidak bisa diperiksa (%v)."
	// setRoleEvidenceP521 is P521, P496 when nothing says that this server
	// was a replica of %[1]s.
	setRoleEvidenceP521 = "Server ini juga tercatat dengan sumber %[1]s. " +
		"Bila server itu masih dipakai aplikasi, Anda juga akan punya dua server yang menerima tulisan. " +
		"Jangan lanjutkan sebelum memastikan %[1]s tidak lagi dipakai aplikasi, atau server ini sengaja dipisah sebagai server mandiri."
	// setRoleEvidenceP522 is P522, P411 when nothing says that %s was this
	// server's master.
	setRoleEvidenceP522 = "Perhatian: server %s masih menjawab di port MySQL saat ini diperiksa. Pastikan aplikasi tidak lagi menulis ke sana sebelum menjawab ya."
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
	// setRoleCauseOpen is P439 (not in the spec): the cause inside the
	// unreadable form of P394 when MySQL cannot be opened (stopped, no
	// answer in time, a refused login). %v is the error.
	setRoleCauseOpen = "MySQL tidak bisa dibuka: %w"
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
// sentence, or the P392d form [+ P496]) [+ P412]; "" without evidence. answered is
// whether the source pin (ev.Source, set for the kinds that have one)
// answered the greeting; it only matters for the kinds that name a master.
func setRoleEvidenceText(ev mysql.ReplicaEvidence, answered bool) string {
	var text string
	switch ev.Kind {
	case mysql.EvidenceNone:
		return ""
	case mysql.EvidenceClaimedLock:
		text = fmt.Sprintf(setRoleEvidenceP394Claimed, ev.CandidateUUID)
		if ev.Source != "" {
			text += " " + fmt.Sprintf(setRoleAlsoRecorded(ev.Origin == ""), ev.Source)
		}
	case mysql.EvidenceUnreadable:
		text = fmt.Sprintf(setRoleEvidenceP394Unreadable, mysql.EvidenceCause(ev))
	case mysql.EvidenceChannel:
		text = fmt.Sprintf(setRoleEvidenceP394, setRoleCauseChannel)
		if ev.Origin != "" {
			text = setRoleEvidenceP525
		}
		text += " " + setRoleEvidenceP412
	case mysql.EvidenceForeignGTID:
		text = setRoleEvidenceP524
	default:
		if ev.Origin != "" {
			if ev.Origin == mysql.OriginOldMaster {
				text = fmt.Sprintf(setRoleEvidenceP518, ev.ReplacedBy)
			} else {
				text = fmt.Sprintf(setRoleEvidenceP519, ev.SourceShown())
			}
			if ev.Err != nil {
				text += " " + fmt.Sprintf(setRoleEvidenceP520, ev.Err)
			}
			break
		}
		cause := mysql.EvidenceCause(ev)
		if ev.Err != nil {
			// File evidence found beside a MySQL that could not be read.
			cause += "; " + ev.Err.Error()
		}
		text = fmt.Sprintf(setRoleEvidenceP394, cause)
	}
	if answered && ev.Source != "" && evidenceNamesSourcePin(ev.Kind) {
		p411 := setRoleEvidenceP411
		if ev.Origin != "" {
			p411 = setRoleEvidenceP522
		}
		text = fmt.Sprintf(p411, ev.Source) + "\n" + text
	}
	return text
}

// setRoleAlsoRecorded is P496 for a server that was a replica, else P521.
func setRoleAlsoRecorded(replica bool) string {
	if replica {
		return setRoleEvidenceP496
	}
	return setRoleEvidenceP521
}

// setRoleRecordText is what the former-replica record holds that ev's text
// does not say (P496, P512, P394's claimed form): every master this server
// followed is named before root makes it one. The zero ev is a server that is
// quarantined, or whose pins cannot be read, whose text names only the pin.
func setRoleRecordText(p *mysql.Pins, ev mysql.ReplicaEvidence) string {
	fr, ok, err := p.ReadFormerReplica()
	if err != nil {
		if ev.Kind == mysql.EvidenceUnreadable {
			return "" // said already
		}
		return fmt.Sprintf(setRoleEvidenceP394Unreadable, err)
	}
	if !ok {
		return ""
	}
	said := ev.Source
	switch ev.Kind {
	case mysql.EvidenceNone:
		if host, port, has := p.Source(); has {
			said = net.JoinHostPort(host, strconv.Itoa(port))
		}
	case mysql.EvidenceChannel, mysql.EvidenceForeignGTID, mysql.EvidenceUnreadable:
		said = "" // their text names no address
	}
	more := append(fr.Older, fr.Source)
	if ev.Origin == mysql.OriginOldMaster && (ev.Kind == mysql.EvidenceSourcePin || ev.Kind == mysql.EvidenceRecord) {
		// P518 names the server that replaced this one, not a source that
		// root pinned since.
		said, more = ev.ReplacedBy, append(fr.Older, ev.Source)
	}
	var parts, names []string
	if fr.CandidateUUID != "" && ev.Kind != mysql.EvidenceClaimedLock {
		parts = append(parts, fmt.Sprintf(setRoleEvidenceP394Claimed, fr.CandidateUUID))
	}
	for _, src := range more {
		if src != "" && !strings.EqualFold(src, said) {
			names = append(names, src)
		}
	}
	if len(names) > 0 {
		parts = append(parts, fmt.Sprintf(setRoleAlsoRecorded(fr.Origin == mysql.OriginReplica), strings.Join(names, " dan ")))
	}
	if fr.SourceUnknown {
		parts = append(parts, setRoleEvidenceP512)
	}
	return strings.Join(parts, " ")
}

// evidenceNamesSourcePin reports whether ev.Source of this kind is probed: the
// pinned source (E1, or the pin beside an E3, E4 or unreadable evidence) and
// the server a claimed lock's P496 names, not a plain E2 record's.
func evidenceNamesSourcePin(k mysql.EvidenceKind) bool {
	switch k {
	case mysql.EvidenceSourcePin, mysql.EvidenceChannel, mysql.EvidenceForeignGTID, mysql.EvidenceUnreadable, mysql.EvidenceClaimedLock:
		return true
	}
	return false
}

// cliSetRoleEvidence reads what set-role master asks about on this server:
// the evidence of a former replica (MySQL first, then the files), whether
// MySQL follows and the host error P314 is about. A MySQL that resolved but
// is stopped, does not answer in setRoleMySQLWait, answers with an error or
// goes silent mid-read is unreadable evidence (P392e: unreadable is never
// none), so the command asks. Only a server with no MySQL installed
// (mysql.ErrNoMysqld) is judged by the files alone. The wait is one
// setRoleMySQLWait for the whole read.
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
		// P439: the cause of the unreadable evidence.
		unread := mysql.ReplicaEvidence{Kind: mysql.EvidenceUnreadable, Err: fmt.Errorf(setRoleCauseOpen, err)}
		return withSourcePin(withFileEvidence(unread, p), p), mysql.ServerAnswered(err), nil
	}
	defer db.Close()
	ev = mysql.ReadReplicaEvidenceDB(ctx, db, p)
	if ev.Kind == mysql.EvidenceUnreadable {
		return withSourcePin(withFileEvidence(ev, p), p), true, nil
	}
	if ev.Kind == mysql.EvidenceChannel && !p.ChannelProves() {
		ev.Origin = mysql.OriginUnclear
	}
	f, err := mysql.FollowsOrLocked(ctx, db)
	if err != nil {
		f = mysql.ServerAnswered(err)
	}
	return withSourcePin(ev, p), f, nil
}

// withFileEvidence is unread, evidence that MySQL could not be read, joined
// with what the files hold, which is never dropped: a claimed lock (P392d) is
// returned as it is; a source pin, a record or foreign GTIDs are returned
// with Err set to the cause of the unreadable read, which the text adds to
// its parentheses; without file evidence, or when the files cannot be read
// either, the unreadable evidence stays.
func withFileEvidence(unread mysql.ReplicaEvidence, p *mysql.Pins) mysql.ReplicaEvidence {
	files := mysql.ReadFileEvidence(p)
	switch files.Kind {
	case mysql.EvidenceClaimedLock:
		return files
	case mysql.EvidenceSourcePin, mysql.EvidenceRecord:
		files.Err = unread.Err
		return files
	}
	return unread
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
