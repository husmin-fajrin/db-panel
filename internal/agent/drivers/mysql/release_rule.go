package mysql

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The release rule (spec 5.2b, R225). A server that is a replica, is
// quarantined, or is unassigned with evidence of a former replica (5.1; E3
// counts, unreadable evidence counts) is made to start read-only before
// mysql.resetReplica, mysql.releaseRole or mysql.restart: a replica locked
// with SET GLOBAL alone would otherwise start writable, with the master's
// data, after the reset, the release and a restart. The agent stores
// read_only and super_read_only ON first (through the bounded LockWrites,
// the steps of the load rule) or refuses with P432 before anything
// happens. After the start, mysql.restart reads the flags and locks again
// when they are not ON (P433).
//
// Lock order (R235): muatBukaMu first, never while holding promoteMu. The
// three handlers take muatBukaMu at their top and hold it until E2 and the
// pin are written (restart: until step 4 is done).

// The role words of P432's second %s.
const (
	textReleaseWordsReplica     = "berperan replika"
	textReleaseWordsQuarantined = "dikarantina"
	textReleaseWordsFormer      = "bekas replika"
	textReleaseWordsMaybe       = "mungkin bekas replika (buktinya tidak bisa dibaca)"
	// textReleaseWordsNoted is P432's second %s for a pinned master that
	// holds the note of a candidate that may have opened (R280).
	textReleaseWordsNoted = "master yang memegang catatan bahwa kandidat promote mungkin sudah membuka tulis"
	// textReleaseWordsLeftover is P432's second %s for a pinned master whose
	// own marker is a leftover -u marker, or cannot be read, while it reads
	// read-only (R282, N-2).
	textReleaseWordsLeftover = "master yang memegang catatan atau tanda kunci kandidat promote"
)

// What the command does not do, P432's fourth %s.
const (
	textReleaseNotDoneRestart = "MySQL tidak dinyalakan ulang."
	textReleaseNotDoneReset   = "Pengaturan replikasi tidak dihapus."
	textReleaseNotDoneRelease = "Peran replika tidak dilepas."
)

// releaseNotDone is the sentence of what cmd did not do.
func releaseNotDone(cmd string) string {
	switch cmd {
	case "mysql.restart":
		return textReleaseNotDoneRestart
	case "mysql.resetReplica":
		return textReleaseNotDoneReset
	}
	return textReleaseNotDoneRelease
}

// textReleaseRefused is P432. roleSentence is the sixth %s whole: the role
// sentence (when the state is read-only) followed by the exit of the cause.
func textReleaseRefused(cmd, roleWords, cause, notDone, state, roleSentence string) string {
	return fmt.Sprintf("perintah %s ditolak: server ini %s, dan agent tidak bisa memastikan MySQL di server ini tetap baca-saja "+
		"sesudah dinyalakan ulang (%s). %s %s %s", cmd, roleWords, cause, notDone, state, roleSentence)
}

// textRestartedWritable is P433: MySQL came up writable (ro, sro as read)
// although the read-only values were stored. relockErr nil: the agent
// locked it again relockedAfter after MySQL was ready (OK with a warning);
// otherwise the lock failed (an error).
func textRestartedWritable(ro, sro bool, relockedAfter time.Duration, relockErr error) string {
	head := fmt.Sprintf("MySQL di server ini menyala bisa ditulis (read_only=%s, super_read_only=%s) walau nilai baca-saja sudah disimpan, "+
		"jadi ada pengaturan MySQL yang menimpanya (misalnya read_only=OFF di baris perintah mysqld atau di berkas konfigurasi yang dibaca sesudahnya). ",
		flagWord(flagInt(ro)), flagWord(flagInt(sro)))
	if relockErr != nil {
		return head + fmt.Sprintf("Penguncian ulang gagal: %v. "+
			"Kunci server ini sebagai root MySQL di server ini: SET PERSIST read_only = ON; SET PERSIST super_read_only = ON; lalu hapus pengaturan itu.", relockErr)
	}
	return head + fmt.Sprintf("Agent menguncinya lagi %d ms sesudah MySQL siap. Hapus pengaturan itu agar server ini menyala baca-saja.",
		relockedAfter.Milliseconds())
}

// textRestartUnread is P437, not in the spec: MySQL is up again but its
// read-only flags cannot be read, so the agent cannot say whether it is
// writable.
const textRestartUnread = "MySQL sudah dinyalakan ulang, tetapi keadaan baca-saja-nya tidak bisa dibaca (%v), jadi agent tidak bisa memastikan server ini baca-saja. " +
	"Kunci server ini sebagai root MySQL di server ini: SET PERSIST read_only = ON; SET PERSIST super_read_only = ON;"

// releaseScopeFor says whether the release rule covers this server for cmd
// and how P432 names it. It reads the evidence of a former replica only on an
// unassigned server. A role that cannot be read counts as unreadable
// evidence.
//
// For cmd mysql.restart a pinned master that holds the note of a candidate that may have opened (R280) is covered
// too, so that a persisted OFF from an earlier opening never brings M back
// writable beside that candidate; so is one whose own marker would make an
// opening refuse (leftoverBeforeRestart, R282 N-2), before the note is
// written or when it cannot be.
func (d *Driver) releaseScopeFor(ctx context.Context, h Host, cmd string) (role, words string, applies bool) {
	if d.pins == nil {
		return "", "", false
	}
	role, err := d.pins.roleErr()
	if err == nil && role == roleMaster && cmd == "mysql.restart" {
		if _, noted := d.pins.ReadLeftoverNote(); noted {
			return role, textReleaseWordsNoted, true
		}
		if d.leftoverBeforeRestart(ctx, h) {
			return role, textReleaseWordsLeftover, true
		}
	}
	switch {
	case err != nil:
		return roleUnassigned, textReleaseWordsMaybe, true
	case role == roleReplica:
		return role, textReleaseWordsReplica, true
	case role == roleQuarantined:
		return role, textReleaseWordsQuarantined, true
	case role == roleUnassigned || role == "":
		ev := ReadReplicaEvidence(ctx, h, d.pins)
		switch {
		case evidenceRefusal(ev) == nil:
			return role, "", false
		case ev.Kind == EvidenceUnreadable:
			return role, textReleaseWordsMaybe, true
		}
		return role, textReleaseWordsFormer, true
	}
	return role, "", false
}

// leftoverBeforeRestart reports whether a pinned master's own marker, read
// as refuseLeftoverOpen reads it, makes a restart lock first (R282, N-2): a
// -u marker with no lock file of its nonce, a marker or lock file that cannot
// be read, on a master that reads read-only or whose flags cannot be read. A
// writable master is open already and a restart does not change that; a
// MySQL that cannot be reached has no marker to read and is started as it
// always was. It takes the lock file's flock without waiting (lock order
// muatBukaMu -> flock) and reads without it when the flock is busy: a lock
// being placed reads as a leftover only once that lock has made M read-only,
// and then storing ON/ON is what the lock does anyway.
func (d *Driver) leftoverBeforeRestart(ctx context.Context, h Host) bool {
	db, err := openAdmin(ctx, h)
	if err != nil {
		return false
	}
	defer db.Close()
	if unlock, ok, ferr := d.pins.tryFlockLock(); ferr == nil && ok {
		defer unlock()
	}
	left, ro, err := d.leftoverMarker(ctx, db)
	if err == nil {
		return left && ro
	}
	fro, ferr := readFlagsRO(ctx, db)
	return ferr != nil || fro
}

// lockBeforeRelease is the release rule for cmd (mysql.resetReplica,
// mysql.releaseRole, mysql.restart), called with muatBukaMu held and the
// role checked. resetReplica and releaseRole judge the state now and after a
// restart; restart only the state after one (MySQL is about to be stopped),
// so a replica whose block is ON sends nothing. A refusal (P432) comes
// before E2, before any replication statement, before the pin is released
// and before MySQL stops. On a server the rule does not cover (a master;
// unassigned without evidence) nothing is read or sent.
func (d *Driver) lockBeforeRelease(ctx context.Context, h Host, cmd string) (loadLockResult, error) {
	role, words, applies := d.releaseScopeFor(ctx, h, cmd)
	if !applies {
		return loadLockResult{}, nil
	}
	res, ref := d.lockCore(ctx, h, cmd, role, cmd == "mysql.restart")
	res.Applies = true
	if ref == nil {
		if res.Changed {
			d.log("mysql server locked read-only before a command that changes how it starts", "cmd", cmd,
				"read_only_before", res.FlagsBefore[0], "super_read_only_before", res.FlagsBefore[1], "stored_only", res.StoredOnly)
		}
		return res, nil
	}
	// The role sentence of a read-only state: P430's for a replica and a
	// quarantined server; P432's own for an unassigned server, whose open
	// is refused by the evidence (R238).
	sentence := ""
	if ref.readOnly && role != roleMaster {
		sentence = textLoadRoleReplica
		if role == roleUnassigned || role == "" {
			sentence = textLoadRoleFormerReplica
		}
	}
	rest := ref.exit
	if sentence != "" {
		rest = sentence + " " + ref.exit
	}
	d.log("refused: this server cannot be made read-only before a command that changes how it starts", "cmd", cmd, "cause", ref.cause)
	return res, &commands.ParamError{Msg: textReleaseRefused(cmd, words, ref.cause, releaseNotDone(cmd), ref.state, rest)}
}

// warningResult is the answer of resetReplica and releaseRole: nothing,
// or the warning.
func warningResult(w string) any {
	if w == "" {
		return nil
	}
	return proto.WarningResult{Warning: w}
}

// relockAfterRestart is step 4 of 5.2b: MySQL is ready (readyAt); read the
// flags and, when they are not ON, lock again. It answers P433 (OK with a
// warning), or the error of P433 when the lock failed, or of P437 when the
// flags cannot be read. "" and nil when MySQL came up read-only.
func (d *Driver) relockAfterRestart(ctx context.Context, h Host, readyAt time.Time) (string, error) {
	db, err := openAdmin(ctx, h)
	if err != nil {
		return "", fmt.Errorf(textRestartUnread, err)
	}
	defer db.Close()
	f, err := d.readLoadFlags(ctx, h, db)
	if err != nil {
		return "", fmt.Errorf(textRestartUnread, err)
	}
	if f.lockedNow() {
		return "", nil
	}
	// Writable after a restart on a quarantined server: writable since the
	// copy, and the relock below is too quick for the guard to see (T7).
	if d.pins != nil && d.pins.Role() == roleQuarantined {
		d.noteWritableAfterLoad()
	}
	var lockErr error
	release, free, openErr := d.liftGate().tryGuard()
	defer release()
	switch {
	case openErr != nil:
		lockErr = openErr
	case !free:
		lockErr = errors.New(textLoadCauseOther)
	default:
		_, lockErr = d.lockWritesOn(ctx, db, waitLockWrites)
		if lockErr == nil {
			// The statement is confirmed; the reading says what it did.
			if now, err := d.lockedNow(ctx, h); err != nil {
				lockErr = err
			} else if !now {
				lockErr = errors.New("MySQL tidak menyalakan read_only dan super_read_only")
			}
		}
	}
	took := time.Since(readyAt)
	d.warn("mysql came up writable after a restart although read-only was stored", "read_only", f.ro,
		"super_read_only", f.sro, "relock_error", lockErr, "after_ms", took.Milliseconds())
	text := textRestartedWritable(f.ro, f.sro, took, lockErr)
	if lockErr != nil {
		return "", errors.New(text)
	}
	return text, nil
}
