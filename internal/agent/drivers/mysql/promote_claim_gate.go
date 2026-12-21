package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
)

// The old master's side of the claim (spec 6.4, rules (a) to (c)): before any
// path opens this server by itself (the guard at the deadline, mysql.unlockPromote,
// mysql.setReadOnly{off} under a candidate lock) the lock is judged by claimGate,
// inside the lock file's flock that also holds OpenWrites. The opening order
// itself is in openAndRemove (promote_unlock_sign.go).

// textP401 is P401: the lock was written by an agent that does not know the
// lease. Argument: the candidate (host:port) of the lock.
const textP401 = "kunci promote untuk %s dipasang agent versi lama, jadi master ini tidak bisa memastikan kandidat itu belum diberi izin membuka tulis. " +
	"Master ini tetap terkunci dan tidak membuka dirinya sendiri. Untuk keluar: " + textP400Cancel

// textP402Held is P402's held form up to its exit sentences. Arguments: the
// holder's connection id and its account.
const textP402Held = "tanda klaim promote di MySQL server ini dipegang sambungan id %s (%s): kandidat promote sedang membuka tulis, atau sambungan lain memakai nama itu. " +
	"Master ini melepas kunci sewanya, tetap terkunci, dan tidak membuka dirinya sendiri lagi. " + textP400Exit

// textP402Unread is P402's unreadable form. Argument: the cause.
const textP402Unread = "tanda klaim promote di MySQL server ini tidak bisa dibaca (%s); master ini tetap terkunci dan tidak dibuka kali ini. Bila ini berulang: " + textP400Cancel

// textP402NoRepl is what P402's unreadable form adds when the cause is that the
// dbpanel_repl account does not exist on this server (m5).
const textP402NoRepl = "akun replikasi dbpanel_repl tidak ada di server ini, jadi tidak ada kandidat yang bisa mengklaim"

// textP423 is P423: OpenedAt could not be written; nothing was changed.
const textP423 = "kunci promote tidak dibuka: berkas kunci di server ini tidak bisa ditulis (%v), jadi tidak ada yang diubah dan master ini tetap terkunci. " +
	"Kosongkan disk atau perbaiki sistem berkas /etc/dbpanel, lalu ulangi langkah ini"

// textP424 is P424: OpenDone and the removal of the lock file both failed after
// OpenWrites; the path locked the master again.
const textP424 = "kunci promote dibuka lalu dipasang lagi: berkas kunci di server ini tidak bisa diubah atau dihapus (%v), jadi pembukaan tidak bisa dicatat dengan aman. " +
	"Master ini terkunci seperti sebelumnya. Kosongkan disk atau perbaiki sistem berkas /etc/dbpanel, lalu ulangi langkah ini"

// textP460 is P460 (spec ruling R267): OpenDone and the removal both failed
// after OpenWrites and this path's own LockWrites failed too. Arguments: the
// file error, the lock error. The promise of its second sentence is the guard's:
// every round locks a master whose lock file has OpenedAt and no OpenDone, also
// when no write to the file succeeds.
const textP460 = "kunci promote dibuka, tetapi berkas kunci di server ini tidak bisa diubah atau dihapus (%v) dan master ini tidak bisa dikunci lagi (%v): " +
	"master ini sekarang bisa ditulis, dan pembukaan ini tidak tercatat. Selama agent di server ini berjalan, ia mengunci master ini lagi dalam beberapa detik. " +
	"Kosongkan disk atau perbaiki sistem berkas /etc/dbpanel, lalu ulangi langkah ini. " +
	"Bila master ini masih bisa ditulis sesudah satu menit, kunci sebagai root MySQL di server ini: SET PERSIST read_only = ON; SET PERSIST super_read_only = ON;"

// textLeaseGone is P400 for the candidate with server_uuid candUUID; why is
// claimWhy's text of the claimed lock: "diklaim sambungan %s pada %s", "sesi
// sewa terputus pada %s" or "agent menyala ulang pada %s".
func textLeaseGone(candUUID, why string) string { return textP400(candUUID, why) }

// textOldAgentLock is P401 for the lock of candidate key.
func textOldAgentLock(key string) string { return fmt.Sprintf(textP401, key) }

// textClaimHeld is P402's held form: the claim is held by connection id of
// account (user@host).
func textClaimHeld(id, account string) string { return fmt.Sprintf(textP402Held, id, account) }

// textClaimUnread is P402's unreadable form for the cause cause; noRepl adds
// the sentence of m5 (the replication account is not on this server).
func textClaimUnread(cause string, noRepl bool) string {
	t := fmt.Sprintf(textP402Unread, cause)
	if noRepl {
		t += "; " + textP402NoRepl
	}
	return t
}

// textOpenedAtUnwritable is P423 for the error of the lock file's write.
func textOpenedAtUnwritable(err error) string { return fmt.Sprintf(textP423, err) }

// textOpenDoneUnwritable is P424 for the errors of the lock file's write and
// removal.
func textOpenDoneUnwritable(err error) string { return fmt.Sprintf(textP424, err) }

// openRefusal is an opening that was not made, with the operator text of why:
// gate is true for the claim gate's P400, P401 and P402 (the lock is Claimed or
// kept as the text says), false for P423 and P424 (the lock file could not be
// written).
type openRefusal struct {
	Msg  string
	Gate bool
}

func (e *openRefusal) Error() string { return e.Msg }

// openCrashHook is called at the points of the opening order where a crash is
// tested: "before1", "after1", "mid2" (inside OpenWrites, between its two
// statements), "after2", "after3", "after5". Nil-equivalent in production.
var openCrashHook = func(point string) {}

// claimGate is rules (a) to (c) of spec 6.4 on the lock l, as read under the
// lock file's flock, which the caller holds, with db a pool of this server:
//
//	(a) a lock without ClaimRule: P401;
//	(b) Claimed, or the lease session this process holds is not alive: Claimed
//	    is written when it is not yet, P400;
//	(c) the claim is held: Claimed is written (the holder noted), the lease is
//	    released, P402; the claim cannot be read: P402's unreadable form, the
//	    lease stays held.
//
// nil lets the opening go on. A refusal is an *openRefusal with Gate set; any
// other error is a failure to decide (the caller's context ended): nothing was
// written and nothing opens. The claim is read after the lease (the candidate
// reads the lease free before it reads anything else).
func (d *Driver) claimGate(ctx context.Context, db *sql.DB, l PromoteLock) error {
	if l.ClaimRule != 1 {
		return &openRefusal{Msg: textOldAgentLock(l.Candidate), Gate: true}
	}
	if !l.Claimed {
		gone, decided := d.leaseReallyGone(ctx, l)
		if !decided {
			return fmt.Errorf("tidak bisa dipastikan apakah kunci sewa masih dipegang: %w", ctx.Err())
		}
		if gone {
			cause := claimCauseLeaseLost
			if d.leaseFor(l.Nonce) == nil {
				cause = claimCauseRestart
			}
			l = d.markClaimedGate(l, cause, "")
		}
	}
	if l.Claimed {
		return &openRefusal{Msg: textLeaseGone(l.CandidateUUID, claimWhy(l)), Gate: true}
	}
	id, held, err := lockHolder(ctx, db, claimLockName)
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("tidak bisa dipastikan apakah tanda klaim dipegang: %w", ctx.Err())
		}
		return &openRefusal{Msg: textClaimUnread(cutText(err.Error(), maxPeerErr), d.noReplAccount(ctx, db)), Gate: true}
	}
	if !held {
		return nil
	}
	account := "tidak terbaca"
	if a, aerr := holderAccount(ctx, db, id); aerr == nil {
		account = a
	}
	d.markClaimedGate(l, claimCauseClaimed, strconv.FormatUint(id, 10)+" "+account)
	// The file says Claimed (or could not be written, which the log tells): the
	// lease goes now, so that this master never opens itself again.
	if s := d.leaseFor(l.Nonce); s != nil {
		d.dropLeaseOf(s)
	}
	return &openRefusal{Msg: textClaimHeld(strconv.FormatUint(id, 10), account), Gate: true}
}

// markClaimedGate writes Claimed to the lock l (cause, holder) when it is not
// Claimed yet, and returns the lock as written (l itself when the write failed:
// the failure is logged, and the lease is gone or about to be, so the text that
// follows is true). The caller holds the flock.
func (d *Driver) markClaimedGate(l PromoteLock, cause, holder string) PromoteLock {
	changed, err := d.pins.markClaimedLocked(l.Nonce, cause, holder, d.now())
	if err != nil {
		d.warnLimited("promote lock: Claimed not written", "err", err)
		l.Claimed, l.ClaimedAt, l.ClaimCause, l.ClaimHolder = true, d.now(), cause, holder
		return l
	}
	if !changed {
		return l
	}
	if cur, ok, rerr := d.pins.ReadLock(); rerr == nil && ok {
		return cur
	}
	l.Claimed, l.ClaimedAt, l.ClaimCause, l.ClaimHolder = true, d.now(), cause, holder
	return l
}

// noReplAccount reports whether this server has no dbpanel_repl account (the
// cause m5 adds a sentence for): an account that cannot be read is not "none".
func (d *Driver) noReplAccount(ctx context.Context, db *sql.DB) bool {
	conn, err := db.Conn(ctx)
	if err != nil {
		return false
	}
	defer conn.Close()
	hosts, err := accountHosts(ctx, conn, replUserName)
	return err == nil && len(hosts) == 0
}

// offRefusalUnderLock is the answer of mysql.setReadOnly{off} to the promote
// lock l that stands (spec 6.4, paths 3 and 5), the caller holding the lock
// file's flock: a lock for a candidate is judged by the claim gate (P401, P400,
// P402); otherwise, and for a lock-master lock, orig, the refusal that
// existed. An error that is no refusal (the pool, the context) is orig too:
// the server stays closed either way.
func (d *Driver) offRefusalUnderLock(ctx context.Context, h Host, l PromoteLock, orig error) error {
	if l.Candidate == CLILockCandidate {
		return orig
	}
	db, err := openAdmin(ctx, h)
	if err != nil {
		if !l.OpenDone.IsZero() {
			return fmt.Errorf("MySQL sudah bisa ditulis, tetapi kunci promosi gagal dihapus: %w", err)
		}
		return orig
	}
	defer db.Close()
	// OpenDone: M is already opened; the path only finishes (steps 4 to 6), and
	// the gate never sees the file.
	if !l.OpenDone.IsZero() {
		_, ferr := d.finishAlreadyOpened(ctx, db, l)
		return ferr
	}
	if or, ok := errors.AsType[*openRefusal](d.claimGate(ctx, db, l)); ok {
		return &commands.ParamError{Msg: or.Msg}
	}
	return orig
}

// offRefusalFlocked is offRefusalUnderLock for a caller that holds no flock:
// it takes the lock file's flock, reads the lock again and judges it. A lock
// gone since Allow read it answers orig (nothing opens here; the operator
// presses the button again).
func (d *Driver) offRefusalFlocked(ctx context.Context, h Host, orig error) error {
	unflock, err := d.pins.flockLock()
	if err != nil {
		return orig
	}
	defer unflock()
	l, locked, err := d.pins.ReadLock()
	if err != nil || !locked {
		return orig
	}
	return d.offRefusalUnderLock(ctx, h, l, orig)
}

// offRefusalNonMaster is mysql.setReadOnly{off} on a server that is not pinned
// master: with a promote lock for a candidate standing it is refused (P401,
// P400, P402, or the lock refusal), whatever its role; with no lock, or a
// lock-master lock, as before. A lock file that cannot be read never leads to
// an opening.
func (d *Driver) offRefusalNonMaster(ctx context.Context, h Host) error {
	unflock, err := d.pins.flockLock()
	if err != nil {
		return err
	}
	defer unflock()
	// An armed entry with no lock file is noted first, the marker not read
	// (ruling R284 3.1); a note is P466.
	if err := d.refuseArmed(ctx, h, false, false); err != nil {
		return err
	}
	if err := d.refuseUnderNote(); err != nil {
		return err
	}
	l, locked, err := d.pins.ReadLock()
	if err != nil {
		return &commands.ParamError{Msg: fmt.Sprintf("kunci promosi tidak bisa dibaca, perintah mysql.setReadOnly ditolak: %v", err)}
	}
	if !locked || l.Candidate == CLILockCandidate {
		return nil
	}
	return d.offRefusalUnderLock(ctx, h, l, lockRefusal(l))
}
