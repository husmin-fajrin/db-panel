package mysql

import (
	"context"
	"database/sql"
	"fmt"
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
	textCauseSourcePin   = "sumber yang dipin %s"
	textCauseRecord      = "dilepas dari replika %s pada %s"
	textCauseForeignGTID = "MySQL baca-saja dan memuat transaksi dari server lain"
	textCauseClaimedLock = "kunci promote yang diklaim kandidat dengan server_uuid %s dilepas root"
)

// openNeedsRootMax is the length OpenNeedsRoot is cut to (spec 5.5).
const openNeedsRootMax = 300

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
		return &commands.ParamError{Msg: fmt.Sprintf(textEvidenceClaimed, ev.CandidateUUID)}
	case EvidenceUnreadable:
		return &commands.ParamError{Msg: fmt.Sprintf(textEvidenceUnreadable, evidenceCause(ev))}
	}
	return &commands.ParamError{Msg: fmt.Sprintf(textEvidenceRefusal, evidenceCause(ev))}
}

// evidenceCause is the cause text of ev: P392a to P392d, the error of the
// read for P392e, and "" for E3 (P393 has none).
func evidenceCause(ev ReplicaEvidence) string {
	switch ev.Kind {
	case EvidenceSourcePin:
		return fmt.Sprintf(textCauseSourcePin, ev.Source)
	case EvidenceRecord:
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
// E1, E2 and E4, "channel" for E3, "claimed" for P392d, "unreadable" for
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
// would print for ev (cut to 300 bytes) and its kind; "" and "" without
// evidence.
func openNeedsRoot(ev ReplicaEvidence) (text, kind string) {
	ref := evidenceRefusal(ev)
	if ref == nil {
		return "", ""
	}
	return cutUTF8(ref.Error(), openNeedsRootMax), evidenceKindName(ev.Kind)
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
	d.log("refused: this server may be a former replica", "kind", evidenceKindName(ev.Kind), "cause", evidenceCause(ev))
	return ref
}

// logBootstrapRefused logs why Bootstrap did not pin master, once for each
// cause. The caller holds mu.
func (p *Pins) logBootstrapRefused(ev ReplicaEvidence) {
	cause := evidenceCause(ev)
	if cause == "" {
		cause = evidenceKindName(ev.Kind)
	}
	if p.logger == nil || p.bootstrapRefused == cause {
		return
	}
	p.bootstrapRefused = cause
	p.logger.Warn("role not pinned master: this server may be a former replica; root's set-role master pins it",
		"kind", evidenceKindName(ev.Kind), "cause", cause)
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
