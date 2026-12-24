package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
)

// The refusals of spec 5.2, spec section 9 verbatim. Every one names the
// root command that is the way out: set-role master, which exists and
// clears the evidence (SetRole removes the record and the source pin).
const (
	// textEvidenceRefusal is P392; %s is the cause (P392a to P392c).
	textEvidenceRefusal = "server ini bekas replika (%s): datanya salinan master lain, jadi panel tidak boleh menjadikannya master atau membukanya untuk ditulis; " +
		"tidak ada yang diubah. Bila master lama itu masih dipakai aplikasi, jangan jadikan server ini master: dua server yang sama-sama ditulis menyimpan data yang berbeda. " +
		"Bila server ini memang akan menjadi master, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel"
	// textEvidenceClaimed is P392d, P392's own form for a candidate's lock
	// that root released; %[1]s is the candidate's server_uuid, twice.
	textEvidenceClaimed = "server ini bekas master yang kunci promotenya diklaim kandidat dengan server_uuid %[1]s lalu dilepas root, jadi kandidat itu mungkin sudah menjadi master; " +
		"panel tidak boleh menjadikan server ini master atau membukanya untuk ditulis; tidak ada yang diubah. " +
		"Jangan jadikan server ini master bila server dengan server_uuid %[1]s bisa ditulis: Anda akan punya dua master. " +
		"Bila server ini memang akan menjadi master lagi, jalankan di server ini: sudo dbpanel agent set-role master (perintah itu menyebut pemeriksaannya), lalu ulangi langkah ini dari panel"
	// textEvidenceClaimedSource is P497, P392d for a server that was a
	// replica of %[2]s as well; %[1]s is the candidate's server_uuid.
	textEvidenceClaimedSource = "server ini bekas master yang kunci promotenya diklaim kandidat dengan server_uuid %[1]s lalu dilepas root, dan juga tercatat sebagai replika %[2]s; " +
		"panel tidak boleh menjadikan server ini master atau membukanya untuk ditulis; tidak ada yang diubah. " +
		"Jangan jadikan server ini master bila salah satu dari kedua server itu bisa ditulis: Anda akan punya dua master. " +
		"Bila server ini memang akan menjadi master lagi, jalankan di server ini: sudo dbpanel agent set-role master (perintah itu menyebut pemeriksaannya), lalu ulangi langkah ini dari panel"
	// textEvidenceOldMaster is P514, P392 for an old master that was
	// quarantined and never rebuilt; %s is the server that became master.
	textEvidenceOldMaster = "server ini bekas master; sesudah itu server %s menjadi master. " +
		"Keduanya mungkin masing-masing memuat data yang tidak ada di yang lain, jadi panel tidak boleh menjadikan server ini master atau membukanya untuk ditulis; " +
		"tidak ada yang diubah. Jangan membuang data salah satunya, dan jangan membuka server ini untuk ditulis, sebelum data keduanya diperiksa. " +
		"Bila server ini memang akan menjadi master, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel"
	// textEvidenceForeign is P523, P392 for foreign GTIDs without any pin or
	// record (E4).
	textEvidenceForeign = "agent tidak bisa memastikan data server ini hanya salinan: MySQL baca-saja dan memuat transaksi dari server lain, " +
		"tetapi bekas master pun bisa begitu, dan bekas master bisa memuat data yang tidak ada di server lain. " +
		"Panel tidak boleh menjadikan server ini master atau membukanya untuk ditulis; tidak ada yang diubah. " +
		"Jangan membuang data server ini, dan jangan membukanya untuk ditulis, sebelum datanya dibandingkan dengan data server lain itu. " +
		"Bila server ini memang akan menjadi master, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel"
	// textEvidenceUnclear is P515, P392 for a record that does not say
	// which of the two this server was; %s is its source.
	textEvidenceUnclear = "agent tidak bisa memastikan server ini bekas replika atau bekas master: catatannya (sumber %s) tidak menyebutnya. " +
		"Bila bekas master, server ini dan master penggantinya mungkin masing-masing memuat data yang tidak ada di yang lain. " +
		"Panel tidak boleh menjadikan server ini master atau membukanya untuk ditulis; tidak ada yang diubah. " +
		"Jangan membuang data server ini, dan jangan membukanya untuk ditulis, sebelum data kedua server diperiksa. " +
		"Bila server ini memang akan menjadi master, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel"
	// textEvidenceClaimedRecorded is P516, P497 when nothing says that this
	// server was a replica of %[2]s.
	textEvidenceClaimedRecorded = "server ini bekas master yang kunci promotenya diklaim kandidat dengan server_uuid %[1]s lalu dilepas root, dan juga tercatat dengan sumber %[2]s; " +
		"panel tidak boleh menjadikan server ini master atau membukanya untuk ditulis; tidak ada yang diubah. " +
		"Jangan jadikan server ini master bila salah satu dari kedua server itu bisa ditulis: Anda akan punya dua master. " +
		"Bila server ini memang akan menjadi master lagi, jalankan di server ini: sudo dbpanel agent set-role master (perintah itu menyebut pemeriksaannya), lalu ulangi langkah ini dari panel"
	// textEvidenceUnreadable is P392e; %v is the error of the read.
	textEvidenceUnreadable = "agent tidak bisa memastikan server ini bukan bekas replika (%v), jadi panel tidak boleh menjadikannya master atau membukanya untuk ditulis; tidak ada yang diubah. " +
		"Bila ini hanya gangguan sesaat, ulangi langkah ini dari panel. " +
		"Bila server ini memang akan menjadi master dan tidak menerima replikasi dari master lain yang masih dipakai aplikasi, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel"
	// textEvidenceChannel is P393 (E3).
	textEvidenceChannel = "replikasi masih dikonfigurasi di server ini, jadi panel tidak boleh menjadikannya master atau membukanya untuk ditulis; tidak ada yang diubah. " +
		"Bila server ini memang akan menjadi master dan master lamanya tidak lagi dipakai aplikasi: hentikan dan hapus replikasinya sebagai root MySQL (STOP REPLICA; RESET REPLICA ALL;), " +
		"lalu jalankan di server ini sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel"
)

// The causes of P392: P392a, P392b, P392c and P392d's own.
const (
	textCauseSourcePin = "sumber yang dipin %s"
	textCauseRecord    = "dilepas dari replika %s pada %s"
	// textCauseRecordNoSource is textCauseRecord for a record that names no
	// source.
	textCauseRecordNoSource = "dilepas dari replika pada %s"
	textCauseForeignGTID    = "MySQL baca-saja dan memuat transaksi dari server lain"
	textCauseClaimedLock    = "kunci promote yang diklaim kandidat dengan server_uuid %s dilepas root"
)

// textSourceNone fills the source of a record that names none.
const textSourceNone = "tidak tercatat"

// SourceShown is ev's source for the texts that say "sumber %s".
func (e ReplicaEvidence) SourceShown() string {
	if e.Source == "" {
		return textSourceNone
	}
	return e.Source
}

// openNeedsRootMax is the most OpenNeedsRoot is long (spec 5.5, R222).
const openNeedsRootMax = 650

// evidenceRefusal is the refusal the agent gives to making a server master
// or opening it for writes when ev is evidence of a former replica: P392
// with its cause, P392d's own form, P392e or P393. nil without evidence.
func evidenceRefusal(ev ReplicaEvidence) *commands.ParamError {
	switch ev.Kind {
	case EvidenceNone:
		return nil
	case EvidenceChannel:
		return &commands.ParamError{Msg: textEvidenceChannel}
	case EvidenceClaimedLock:
		if ev.Source != "" {
			text := textEvidenceClaimedSource
			if ev.Origin != "" {
				text = textEvidenceClaimedRecorded
			}
			return &commands.ParamError{Msg: fmt.Sprintf(text, ev.CandidateUUID, ev.Source)}
		}
		return &commands.ParamError{Msg: fmt.Sprintf(textEvidenceClaimed, ev.CandidateUUID)}
	case EvidenceUnreadable:
		return &commands.ParamError{Msg: fmt.Sprintf(textEvidenceUnreadable, evidenceCause(ev))}
	case EvidenceForeignGTID:
		return &commands.ParamError{Msg: textEvidenceForeign}
	}
	switch ev.Origin {
	case OriginOldMaster:
		return &commands.ParamError{Msg: fmt.Sprintf(textEvidenceOldMaster, ev.ReplacedBy)}
	case OriginUnclear:
		return &commands.ParamError{Msg: fmt.Sprintf(textEvidenceUnclear, ev.SourceShown())}
	}
	return &commands.ParamError{Msg: fmt.Sprintf(textEvidenceRefusal, evidenceCause(ev))}
}

// evidenceCause is the cause text of ev: P392a to P392d, the error of the
// read for P392e, and "" for E3 (P393 has none). For an old master and for an
// unclear record it is the server their text names.
func evidenceCause(ev ReplicaEvidence) string {
	if ev.Kind == EvidenceSourcePin || ev.Kind == EvidenceRecord {
		switch ev.Origin {
		case OriginOldMaster:
			return ev.ReplacedBy
		case OriginUnclear:
			return ev.SourceShown()
		}
	}
	switch ev.Kind {
	case EvidenceSourcePin:
		return fmt.Sprintf(textCauseSourcePin, ev.Source)
	case EvidenceRecord:
		if ev.Source == "" {
			return fmt.Sprintf(textCauseRecordNoSource, ev.At.UTC().Format(time.RFC3339))
		}
		return fmt.Sprintf(textCauseRecord, ev.Source, ev.At.UTC().Format(time.RFC3339))
	case EvidenceForeignGTID:
		return textCauseForeignGTID
	case EvidenceClaimedLock:
		return fmt.Sprintf(textCauseClaimedLock, ev.CandidateUUID)
	case EvidenceUnreadable:
		if ev.Err == nil {
			return "sebab tidak diketahui"
		}
		return ev.Err.Error()
	}
	return ""
}

// evidenceKindName is the kind the panel is told (spec 5.5): "replica" for
// E1, E2 and E4 (evidenceKindOf narrows it), "channel" for E3, "claimed" for P392d, "unreadable" for
// P392e, "" for none.
func evidenceKindName(k EvidenceKind) string {
	switch k {
	case EvidenceSourcePin, EvidenceRecord, EvidenceForeignGTID:
		return "replica"
	case EvidenceChannel:
		return "channel"
	case EvidenceClaimedLock:
		return "claimed"
	case EvidenceUnreadable:
		return "unreadable"
	}
	return ""
}

// evidenceKindOf is evidenceKindName, with a kind of its own for an old master
// and for evidence that cannot tell (E4 among it): the panel has its own sentence for
// "replica" only, and shows the agent's text for every other kind.
func evidenceKindOf(ev ReplicaEvidence) string {
	if ev.Kind == EvidenceForeignGTID {
		return "unclear"
	}
	if ev.Kind == EvidenceSourcePin || ev.Kind == EvidenceRecord {
		switch ev.Origin {
		case OriginOldMaster:
			return "old_master"
		case OriginUnclear:
			return "unclear"
		}
	}
	return evidenceKindName(ev.Kind)
}

// cutUTF8 is s cut to at most n bytes on a character boundary.
func cutUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// openNeedsRoot is what mysql.status tells the panel: the text the agent
// would print for ev and its kind; "" and "" without evidence. A text over
// openNeedsRootMax bytes is shortened in its cause only (cut on a UTF-8 boundary and
// marked with an ellipsis), never in its exit sentence (R222); in P497 what
// is cut is the source.
func openNeedsRoot(ev ReplicaEvidence) (text, kind string) {
	ref := evidenceRefusal(ev)
	if ref == nil {
		return "", ""
	}
	text = ref.Error()
	cause := evidenceCause(ev)
	if ev.Kind == EvidenceClaimedLock {
		cause = ev.Source
	}
	if len(text) > openNeedsRootMax && cause != "" {
		if at := strings.Index(text, cause); at >= 0 {
			room := openNeedsRootMax - (len(text) - len(cause)) - len("…")
			if room < 0 {
				room = 0
			}
			text = text[:at] + cutUTF8(cause, room) + "…" + text[at+len(cause):]
		}
	}
	return text, evidenceKindOf(ev)
}

// unassigned reports whether the role pin is unassigned. Pins that cannot
// be read are not "unassigned": Allow refuses every command then.
func (d *Driver) unassigned() bool {
	if d.pins == nil {
		return false
	}
	role, err := d.pins.roleErr()
	return err == nil && role == roleUnassigned
}

// refuseFormerReplica is mysql.configure{master}'s check: on an unassigned
// server it reads the evidence (MySQL first, then the files) and refuses
// with its text. The caller has been through Allow.
func (d *Driver) refuseFormerReplica(ctx context.Context, h Host) error {
	if !d.unassigned() {
		return nil
	}
	return d.evidenceRefused(ReadReplicaEvidence(ctx, h, d.pins))
}

// refuseFormerReplicaOn is setReadOnly{off}'s check, on the connection that
// then runs OpenWrites.
func (d *Driver) refuseFormerReplicaOn(ctx context.Context, conn *sql.Conn) error {
	return d.evidenceRefused(readEvidence(ctx, conn, d.pins))
}

func (d *Driver) evidenceRefused(ev ReplicaEvidence) error {
	ref := evidenceRefusal(ev)
	if ref == nil {
		return nil
	}
	d.log("refused: this server may be a former replica", "kind", evidenceKindOf(ev), "cause", evidenceCause(ev))
	return ref
}

// logBootstrapRefused logs why Bootstrap did not pin master, once for each
// cause. The caller holds mu.
func (p *Pins) logBootstrapRefused(ev ReplicaEvidence) {
	cause := evidenceCause(ev)
	if cause == "" {
		cause = evidenceKindOf(ev)
	}
	if p.logger == nil || p.bootstrapRefused == cause {
		return
	}
	p.bootstrapRefused = cause
	p.logger.Warn("role not pinned master: this server may be a former replica; root's set-role master pins it",
		"kind", evidenceKindOf(ev), "cause", cause)
}

// openNeedsRootOf is mysql.status's OpenNeedsRoot and its kind: only an
// unassigned server has any; pins that cannot be read are unreadable
// evidence.
func (d *Driver) openNeedsRootOf(ctx context.Context, db *sql.DB) (string, string) {
	if d.pins == nil {
		return "", ""
	}
	role, err := d.pins.roleErr()
	if err != nil {
		return openNeedsRoot(unreadableEvidence(err))
	}
	if role != roleUnassigned {
		return "", ""
	}
	return openNeedsRoot(readEvidence(ctx, db, d.pins))
}

// claimEvidenceError is claimRole's refusal for evidence of a former
// replica; it is a *commands.ParamError with P392's (or P393's) text and
// carries the evidence for the handler's P429.
type claimEvidenceError struct {
	*commands.ParamError
	ev ReplicaEvidence
}

func (e *claimEvidenceError) Unwrap() error { return e.ParamError }

// The texts of P429 (spec section 9, revision 16): configure{master} wrote
// the config, then claimRole refused. %s1 and %s3 follow the kind of
// evidence claimRole read again (only E1, E2 and their files), %s2 is the
// read-only state read now.
const (
	textClaimRefused = "MySQL sudah dikonfigurasi sebagai master, tetapi peran tidak dipin karena %s; MySQL di server ini %s. %s"

	textClaimReplica1 = "server ini ternyata bekas replika (%s)"
	textClaimReplica3 = "Bila server ini memang akan menjadi master, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel"

	textClaimClaimed1 = "server ini bekas master yang kunci promotenya diklaim kandidat dengan server_uuid %s lalu dilepas root, jadi kandidat itu mungkin sudah menjadi master"
	textClaimClaimed3 = "Jangan jadikan server ini master bila server dengan server_uuid %s bisa ditulis. " +
		"Bila server ini memang akan menjadi master lagi, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel"

	// textClaimClaimed3Source is P498: textClaimClaimed3 for a server that
	// was a replica of the second %s as well.
	textClaimClaimed3Source = "Jangan jadikan server ini master bila server dengan server_uuid %s atau %s bisa ditulis. " +
		"Bila server ini memang akan menjadi master lagi, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel"

	// P517: P429 for an old master (P514's %s) and for an unclear record
	// (P515's); both end alike.
	textClaimOldMaster1 = "server ini ternyata bekas master; sesudah itu server %s menjadi master, dan keduanya mungkin masing-masing memuat data yang tidak ada di yang lain"
	textClaimUnclear1   = "agent tidak bisa memastikan server ini bekas replika atau bekas master: catatannya (sumber %s) tidak menyebutnya"
	textClaimOldMaster3 = "Jangan membuang data server ini, dan jangan memakainya untuk aplikasi, sebelum data kedua server diperiksa. " + textClaimReplica3

	textClaimUnreadable1 = "agent tidak bisa memastikan server ini bukan bekas replika (%v)"
	textClaimUnreadable3 = "Bila ini hanya gangguan sesaat, ulangi langkah ini dari panel. " +
		"Bila server ini memang akan menjadi master, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel"

	textStateWritable             = "bisa ditulis sekarang (read_only=%s, super_read_only=%s)"
	textStateWritableAfterRestart = "baca-saja sekarang, tetapi akan bisa ditulis sesudah MySQL dinyalakan ulang (%s)"
	textStateReadOnly             = "baca-saja, juga sesudah MySQL dinyalakan ulang"
	textStateUnknown              = "tidak bisa dipastikan (%v)"
	// The sources of form 2 (R225).
	textSourceStored   = "nilai tersimpan read_only=%s, super_read_only=%s; konfigurasi MySQL read_only=%s, super_read_only=%s"
	textSourceNoStored = "persisted_globals_load OFF; konfigurasi MySQL read_only=%s, super_read_only=%s"
)

// claimRefused is P429 for ev, with the read-only state read now.
func (d *Driver) claimRefused(ctx context.Context, h Host, ev ReplicaEvidence) error {
	state := d.readOnlyStateNow(ctx, h)
	d.log("refused: evidence of a former replica appeared while the config was written", "kind", evidenceKindOf(ev), "cause", evidenceCause(ev))
	var first, third string
	switch ev.Kind {
	case EvidenceClaimedLock:
		first, third = fmt.Sprintf(textClaimClaimed1, ev.CandidateUUID), fmt.Sprintf(textClaimClaimed3, ev.CandidateUUID)
		if ev.Source != "" {
			third = fmt.Sprintf(textClaimClaimed3Source, ev.CandidateUUID, ev.Source)
		}
	case EvidenceUnreadable:
		first, third = fmt.Sprintf(textClaimUnreadable1, evidenceCause(ev)), textClaimUnreadable3
	default:
		switch ev.Origin {
		case OriginOldMaster:
			first, third = fmt.Sprintf(textClaimOldMaster1, ev.ReplacedBy), textClaimOldMaster3
		case OriginUnclear:
			first, third = fmt.Sprintf(textClaimUnclear1, ev.SourceShown()), textClaimOldMaster3
		default:
			first, third = fmt.Sprintf(textClaimReplica1, evidenceCause(ev)), textClaimReplica3
		}
	}
	return &commands.ParamError{Msg: fmt.Sprintf(textClaimRefused, first, state, third)}
}

func flagWord(v int64) string {
	if v != 0 {
		return "ON"
	}
	return "OFF"
}

// readOnlyStateNow says, from MySQL, whether the server takes writes now and
// whether it would after a restart: the stored values (only while
// persisted_globals_load is ON, in the order they were stored) over the
// option files, as restartReadOnly judges them.
func (d *Driver) readOnlyStateNow(ctx context.Context, h Host) string {
	db, err := openAdmin(ctx, h)
	if err != nil {
		return fmt.Sprintf(textStateUnknown, err)
	}
	defer db.Close()
	var ro, sro int64
	if err := db.QueryRowContext(ctx, "SELECT @@global.read_only, @@global.super_read_only").Scan(&ro, &sro); err != nil {
		return fmt.Sprintf(textStateUnknown, err)
	}
	if ro == 0 || sro == 0 {
		return fmt.Sprintf(textStateWritable, flagWord(ro), flagWord(sro))
	}
	var globalsLoad int64
	if err := db.QueryRowContext(ctx, "SELECT @@global.persisted_globals_load").Scan(&globalsLoad); err != nil {
		return fmt.Sprintf(textStateUnknown, err)
	}
	var persisted flagValues
	if globalsLoad != 0 {
		if persisted, err = readPersistedFlags(ctx, db); err != nil {
			return fmt.Sprintf(textStateUnknown, err)
		}
		storedOrder(ctx, db, &persisted)
	}
	files := d.optionFileFlags(ctx, h, d.now())
	if len(files) == 0 {
		files = []flagValues{{}}
	}
	shown := func(v string) string {
		if v == "" {
			return "tidak ada"
		}
		return v
	}
	for _, of := range files {
		if restartReadOnly(persisted, of) {
			continue
		}
		if globalsLoad == 0 {
			return fmt.Sprintf(textStateWritableAfterRestart, fmt.Sprintf(textSourceNoStored, shown(of.ReadOnly), shown(of.SuperReadOnly)))
		}
		return fmt.Sprintf(textStateWritableAfterRestart, fmt.Sprintf(textSourceStored,
			shown(persisted.ReadOnly), shown(persisted.SuperReadOnly), shown(of.ReadOnly), shown(of.SuperReadOnly)))
	}
	return textStateReadOnly
}

// EvidenceCause is the cause text of ev (P392a to P392d, the error of the
// read for unreadable evidence, "" for a channel): what the CLI puts in the
// parentheses of its own question.
func EvidenceCause(ev ReplicaEvidence) string { return evidenceCause(ev) }
