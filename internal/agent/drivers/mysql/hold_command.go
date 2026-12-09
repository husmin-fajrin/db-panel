package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// mysql.holdCandidate (design item 5, behaviour 2, agent side): the
// candidate of a promote is held, so that the administrator can read what
// it holds and approve exactly that: replication stopped, both flags ON
// and stored, and the hold record (HoldCauseCommand) written, all under
// the candidate's open sign so that no mysql.promote can take it between.

// textHoldRefused is P154 (design D33): mysql.holdCandidate refused, with
// nothing changed. %s is one of the two causes below.
const textHoldRefused = "server ini tidak ditahan: %s"

const (
	// textHoldPromoteRunning is P154's first cause.
	textHoldPromoteRunning = "pekerjaan promote masih berjalan di server ini; tunggu sampai berakhir, lalu tekan lagi"
	// textHoldNotReplica is P154's second cause; %s is the pinned role.
	textHoldNotReplica = "server ini dipin sebagai %s, bukan replika"
)

// holdRefusal is P154 with cause.
func holdRefusal(cause string) error {
	return &commands.ParamError{Msg: fmt.Sprintf(textHoldRefused, cause)}
}

// holdCandidate is mysql.holdCandidate; it holds promoteMu itself (the
// caller does: it is the handler's). In order, the first that fails
// refuses and changes nothing:
//
//  1. the pin is not a replica, or a promote request is pending (P154);
//  2. the candidate's open sign is taken (P130 when it is held);
//  3. STOP REPLICA, always, on the sign's session;
//  4. both flags ON and stored (LockWrites), unless both read ON;
//  5. the hold record, unless this server is held already (it keeps its
//     time, cause and old source);
//  6. the flags and gtid_executed are read on the sign's session, then the
//     sign is given up.
//
// A statement that fails in 3 or 4 answers an error with no hold record
// written; what was stopped is not started again.
func (d *Driver) holdCandidate(ctx context.Context, h Host) (proto.HoldCandidateResult, error) {
	var res proto.HoldCandidateResult
	role := roleUnassigned
	if d.pins != nil {
		role = d.pins.Role()
	}
	if role != roleReplica {
		return res, holdRefusal(fmt.Sprintf(textHoldNotReplica, role))
	}
	if d.PromoteRequestPending() {
		return res, holdRefusal(textHoldPromoteRunning)
	}
	s, err := takeSign(ctx, h, signPromoteOpen)
	if held, ok := errors.AsType[signHeldError](err); ok {
		return res, &commands.ParamError{Msg: held.Error()}
	}
	if err != nil {
		return res, err
	}
	defer s.Close()
	// A promote request read between the first check and the sign is
	// pending still: it takes the sign after this command gave it up.
	if d.PromoteRequestPending() {
		return res, holdRefusal(textHoldPromoteRunning)
	}

	// What the hold record will say, read before anything is changed: the
	// promote record's old master when there is one, else the pinned source.
	oldSource := ""
	m, marked, err := d.pins.ReadPromoting()
	switch {
	case err != nil:
		return res, fmt.Errorf("catatan promote tidak bisa dibaca: %w", err)
	case marked:
		oldSource = m.OldSource
	default:
		if host, port, ok := d.pins.Source(); ok {
			oldSource = net.JoinHostPort(host, strconv.Itoa(port))
		}
	}

	conn := s.Conn()
	ex := flagExec(conn)
	if _, err := ex.ExecContext(ctx, "STOP REPLICA"); err != nil {
		return res, fmt.Errorf("STOP REPLICA: %w", err)
	}
	var ro, sro bool
	if err := conn.QueryRowContext(ctx, "SELECT @@global.read_only, @@global.super_read_only").Scan(&ro, &sro); err != nil {
		return res, fmt.Errorf("baca read_only dan super_read_only: %w", err)
	}
	if !ro || !sro {
		if _, err := LockWrites(ctx, ex); err != nil {
			return res, err
		}
	}
	// A hold on file, or one this agent keeps in memory, is left as it is;
	// one that cannot be read is replaced.
	if held, herr := d.held(); !held || herr != nil {
		if err := d.pins.WriteHold(Hold{OldSource: oldSource, At: d.now(), Cause: HoldCauseCommand}); err != nil {
			return res, fmt.Errorf("catatan tahan gagal ditulis: %w", err)
		}
	}
	var gtid string
	if err := conn.QueryRowContext(ctx, "SELECT @@global.read_only, @@global.super_read_only, @@global.gtid_executed").
		Scan(&res.ReadOnly, &res.SuperReadOnly, &gtid); err != nil {
		return res, fmt.Errorf("server sudah ditahan, tetapi bendera dan gtid_executed gagal dibaca: %w", err)
	}
	res.GTIDExecuted = strings.ReplaceAll(gtid, "\n", "")
	res.HeldSince = d.heldSince()
	if res.HeldSince == 0 {
		res.HeldSince = d.now().Unix()
	}
	s.Close()
	return res, nil
}

// textCandidateChanged is P153 (design D32): mysql.unlockPromote with an
// approved set, the candidate's set read now is another one. %s is the
// candidate's host:port.
const textCandidateChanged = "isi kandidat %s berubah sejak tindakan ini disetujui (set GTID-nya tidak lagi sama); kunci tidak dibuka. " +
	"Buka pekerjaan promote itu lagi dan periksa angkanya"

// textApprovedSetInvalid is P250 (not in the spec): the candidate_gtid
// of mysql.unlockPromote is empty or not a GTID set. The panel sends the
// set it read from the agent, so an operator meets this text only when
// something else sent the command.
const textApprovedSetInvalid = "set GTID kandidat yang disetujui tidak sah; kunci tidak dibuka"

// maxApprovedSet bounds candidate_gtid (bytes).
const maxApprovedSet = 16 << 10

// validApprovedSet refuses a candidate_gtid that is not a GTID set with at
// least one transaction.
func validApprovedSet(set string) error {
	n, err := gtidCount(set)
	if len(set) > maxApprovedSet || err != nil || n == 0 {
		return &commands.ParamError{Msg: textApprovedSetInvalid}
	}
	return nil
}

// sameGTIDSet reports whether a and b are the same GTID set, computed in
// this server's MySQL: GTID_SUBTRACT both ways is empty.
func sameGTIDSet(ctx context.Context, db *sql.DB, a, b string) (bool, error) {
	var ab, ba string
	if err := db.QueryRowContext(ctx, "SELECT GTID_SUBTRACT(?, ?), GTID_SUBTRACT(?, ?)", a, b, b, a).Scan(&ab, &ba); err != nil {
		return false, fmt.Errorf("bandingkan set GTID: %w", err)
	}
	return strings.TrimSpace(ab) == "" && strings.TrimSpace(ba) == "", nil
}
