package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	drv "github.com/go-sql-driver/mysql"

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
	// textHoldLockHeld is P262 (not in the spec): the sign's session waited
	// for a lock another session of this MySQL holds (a table lock, as a
	// backup takes it) and gave up; %d is the seconds it waited. Only the
	// statements of LockWrites wait on lock_wait_timeout, and they wait only
	// on a candidate that is writable (a flag that changes nothing takes no
	// lock): the panel sends the command after it read both flags ON, so
	// this is a direct call on a writable replica. STOP REPLICA is not
	// bounded by it (measured), see P263. The other
	// session is not ended. Replication was stopped before, and is not
	// started again; the next press does the rest.
	textHoldLockHeld = "sesi lain di MySQL server ini memegang kunci, jadi penguncian server ini menunggu %d detik lalu " +
		"dibatalkan. Replikasi server ini sudah dihentikan. Tunggu sampai sesi itu berakhir (misalnya cadangan) lalu " +
		"tekan lagi, atau minta administrator MySQL mengakhiri sesi itu"
)

// textHoldStopWaits is P263 (not in the spec): STOP REPLICA did not return
// within holdLockWait seconds because another session of this MySQL holds
// a lock the applier waits for (FLUSH TABLES WITH READ LOCK, LOCK TABLES
// ... READ, as a backup takes them). The statement is abandoned on the
// client side only: on the server it keeps waiting, holds the sign, and
// ends the replication by itself when the other session lets go
// (measured). %d is the seconds waited.
const textHoldStopWaits = "replikasi server ini belum berhenti: perintah berhentinya menunggu sesi lain di MySQL server ini yang " +
	"memegang kunci (misalnya cadangan), dan sesudah %d detik tidak ditunggu lagi. Perintah itu tetap menunggu di server ini " +
	"dan selesai sendiri begitu sesi itu berakhir; sebelum itu, penekanan lagi dijawab bahwa tanda pembuka tulis masih " +
	"dipegang. Tunggu sampai sesi itu berakhir lalu tekan lagi, atau minta administrator MySQL mengakhiri sesi itu"

// holdLockWait is the seconds the command waits for a lock another session
// holds: SET SESSION lock_wait_timeout for the statements of LockWrites (a
// year by default), a deadline on STOP REPLICA (which ignores it: its wait
// is rpl_stop_replica_timeout, a global of a year). It is well inside the
// two minutes the panel waits for the answer; tests shorten it.
var holdLockWait = int(waitHoldCandidate / time.Second)

// holdRefusal is P154 with cause.
func holdRefusal(cause string) error {
	return &commands.ParamError{Msg: fmt.Sprintf(textHoldRefused, cause)}
}

// textHoldSkipWarning is P294 (not in the spec; R181): the warning of
// mysql.holdCandidate's OK answer when skip_replica_start could not be
// stored. %s is the cause. True whatever the cause: the guard stops
// replication found running on a held replica at each of its rounds
// (guardHeld) whether or not the value is stored.
const textHoldSkipWarning = "server ini sudah ditahan: replikasi dihentikan dan kunci baca-saja terpasang. Pengaman agar replikasi " +
	"tidak berjalan sendiri sesudah MySQL dinyalakan ulang (skip_replica_start) tidak bisa disimpan: %s. Bila MySQL di server " +
	"ini dinyalakan ulang, replikasinya berjalan lagi sampai penjaga agent menghentikannya pada putaran berikutnya"

// textRelockSkipWarning is P295 (not in the spec; R181): the same for
// mysql.setReadOnly on over a promote record, which holds the server but
// leaves stopping a running replication to the guard. %s is the cause.
const textRelockSkipWarning = "server ini sudah dikunci baca-saja dan ditahan: penjaga agent menghentikan replikasinya bila berjalan. " +
	"Pengaman agar replikasi tidak berjalan sendiri sesudah MySQL dinyalakan ulang (skip_replica_start) tidak bisa disimpan: %s. " +
	"Bila MySQL di server ini dinyalakan ulang, replikasinya berjalan lagi sampai penjaga agent menghentikannya pada putaran berikutnya"

// skipWarning is format (P294 or P295) with the cause err, cut.
func skipWarning(format string, err error) string {
	return fmt.Sprintf(format, cutText(err.Error(), maxPeerErr))
}

// persistSkipForHold makes MySQL's next start leave replication stopped
// (ensureReplicaStartOff, on a connection of its own), for a hold this
// agent has just written.
func (d *Driver) persistSkipForHold(ctx context.Context, h Host) error {
	db, err := h.Open(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	return d.ensureReplicaStartOff(ctx, db, true)
}

// lockWaitTimedOut reports MySQL error 1205 (ER_LOCK_WAIT_TIMEOUT) in err.
func lockWaitTimedOut(err error) bool {
	me, ok := errors.AsType[*drv.MySQLError](err)
	return ok && me.Number == 1205
}

// holdCandidate is mysql.holdCandidate; it holds promoteMu itself (the
// caller does: it is the handler's). In order, the first that fails
// refuses and changes nothing:
//
//  1. the pin is not a replica, or a promote request is pending (P154);
//  2. the candidate's open sign is taken (P130 when it is held);
//  3. STOP REPLICA, always, on the sign's session (waited for holdLockWait
//     seconds when another session's lock holds the applier, then P263);
//  4. both flags ON and stored (LockWrites), every time (a lock another
//     session holds is waited for holdLockWait seconds, then P262);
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
	// Every statement below waits for a lock another session holds at most
	// holdLockWait seconds, on the server: the other session is left alone;
	// LockWrites may end this session's own statement through the admin
	// session when its client gives up (spec 6.10, S2).
	if _, err := conn.ExecContext(ctx, "SET SESSION lock_wait_timeout = "+strconv.Itoa(holdLockWait)); err != nil {
		return res, fmt.Errorf("SET SESSION lock_wait_timeout: %w", err)
	}
	// STOP REPLICA waits for the applier, which waits for a lock another
	// session holds; neither lock_wait_timeout nor KILL QUERY ends that
	// wait. The client gives up after holdLockWait seconds: the session is
	// then closed with the statement still running on the server, which
	// ends the replication when the lock goes and keeps the sign till then.
	stopCtx, stopCancel := context.WithTimeout(ctx, time.Duration(holdLockWait)*time.Second)
	_, err = ex.ExecContext(stopCtx, "STOP REPLICA")
	stopWaited := stopCtx.Err() != nil
	stopCancel()
	if err != nil {
		if stopWaited && ctx.Err() == nil {
			return res, holdRefusal(fmt.Sprintf(textHoldStopWaits, holdLockWait))
		}
		return res, fmt.Errorf("STOP REPLICA: %w", err)
	}
	// Always sent, also when both flags read ON: running ON/ON says nothing
	// of what is stored (a first try may have failed after its first
	// statement), and a restart must never bring the candidate up writable.
	if _, err := LockWrites(ctx, conn, d.adminOrNil(ctx), time.Duration(holdLockWait)*time.Second); err != nil {
		if lockWaitTimedOut(err) {
			return res, holdRefusal(fmt.Sprintf(textHoldLockHeld, holdLockWait))
		}
		return res, err
	}
	// A hold on file, or one this agent keeps in memory, is left as it is;
	// one that cannot be read is replaced.
	if held, herr := d.held(); !held || herr != nil {
		if err := d.pins.WriteHold(Hold{OldSource: oldSource, At: d.now(), Cause: HoldCauseCommand}); err != nil {
			return res, fmt.Errorf("catatan tahan gagal ditulis: %w", err)
		}
	}
	// skip_replica_start is persisted before the command answers: a MySQL
	// restart in the window before the guard's next round would start the
	// channel this command stopped (review M2). A failure is a warning in the
	// OK answer (R181): the server is held either way.
	if err := d.persistSkipForHold(ctx, h); err != nil {
		res.Warning = skipWarning(textHoldSkipWarning, err)
		d.warn("candidate held, but skip_replica_start could not be stored", "err", err)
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
