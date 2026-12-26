package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The master's side of the intent signs (design item 1, D8): the guard
// and mysql.unlockPromote open the master's promote lock only through
// openUnderSign. Lock order: promoteMu, then the sign, then the lock
// file's flock; nothing that holds the flock waits for a sign (a sign is
// only ever taken with GET_LOCK(sign, 0)).

// textSetReadOnlySignHeld is P311 (design AG-2): mysql.setReadOnly{on:false}
// on a master found the unlock sign held by another connection (%s: its id, or
// "tidak diketahui" when the holder could not be read; owner ruling, spec text
// had "id %d").
const textSetReadOnlySignHeld = `tanda "sedang membuka kunci" di MySQL server ini dipegang sambungan lain (id %s): agent sedang membuka kunci promote-nya sendiri, atau sambungan lain memakai nama itu; MySQL tidak dibuka. Coba lagi sebentar lagi; bila tetap ditolak, jalankan di server ini: sudo dbpanel agent unlock-master`

// takeUnlockSign is takeSign for the unlock sign of openMasterWrites; tests
// replace it to stand for a holder that cannot be read.
var takeUnlockSign = takeSign

// openMasterWrites is mysql.setReadOnly{on:false} on a pinned master: in
// the lock order of openUnderSign it takes promoteMu, the unlock sign
// (never waiting; held by another connection is P311), the lock file's
// flock, reads the lock again (a lock that stands is the existing lock
// refusal) and opens on the session that holds the sign. With no lock and
// the sign free it opens as it always did.
func (d *Driver) openMasterWrites(ctx context.Context, h Host) error {
	d.promoteMu.Lock()
	defer d.promoteMu.Unlock()
	s, err := takeUnlockSign(ctx, h, signPromoteUnlock)
	if held, ok := errors.AsType[signHeldError](err); ok {
		return &commands.ParamError{Msg: fmt.Sprintf(textSetReadOnlySignHeld, holderText(held.Holder))}
	}
	if err != nil {
		return err
	}
	defer s.Close()
	guardRaceHook("setro-before-flock")
	unflock, err := d.pins.flockLock()
	if err != nil {
		return err
	}
	defer unflock()
	// The role was checked in Allow, before promoteMu: a root set-role may
	// have changed it since (AG2-7). Read again under the flock, as the
	// lock is, and refuse with the role refusal Allow itself uses.
	role, err := d.pins.roleErr()
	if err != nil {
		return &commands.ParamError{Msg: fmt.Sprintf("pin peran/sumber agent tidak bisa dipakai, perintah mysql.setReadOnly ditolak: %v", err)}
	}
	if role != roleMaster {
		return roleRefusal(role, "mysql.setReadOnly", proto.ReadOnlyParams{On: false})
	}
	// An armed entry with no lock file is noted first (ruling R284 3.1); a
	// young one on a writable master not started since, with no -u of its
	// nonce, is left for the guard (ruling R286).
	if err := d.refuseArmed(ctx, h, true, true); err != nil {
		return err
	}
	// A note of a candidate that may have opened (R278): P462, whatever else
	// stands. Read under the flock the guard writes it under.
	if err := d.refuseUnderNote(); err != nil {
		return err
	}
	l, locked, err := d.pins.ReadLock()
	if err != nil {
		return &commands.ParamError{Msg: fmt.Sprintf("kunci promosi tidak bisa dibaca, perintah mysql.setReadOnly ditolak: %v", err)}
	}
	if locked {
		// A lock for a candidate is judged first (P401, P400, P402); the lock
		// refusal is what is left (spec 6.4, path 3).
		if err := d.offRefusalUnderLock(ctx, h, l, lockRefusal(l)); err != nil || l.OpenDone.IsZero() {
			return err
		}
		// A file with OpenDone was finished and is gone (m-2): M may still be
		// read-only (root turned it on by hand after the crash), so the
		// request goes on to the ordinary opening it asked for.
	}
	// A -u marker left over on a read-only M: no opening (P418a).
	if err := d.refuseLeftoverOpen(ctx, h); err != nil {
		return err
	}
	// On its own context, as openAndRemove: a cancel never stops the
	// opening half way.
	// The admin session is opened first, and the client context is longer
	// than the server's bound of both statements plus the margin (S1).
	admin := d.adminOrNil(ctx)
	uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), unlockTimeout+openWritesClientBound)
	defer cancel()
	if err := OpenWrites(uctx, s.Conn(), admin, waitOpenWrites); err != nil {
		return err
	}
	ClearPutBackRecord(d.liftLockPath())
	return nil
}

// textCandidateOpening is P132 (design D3): the candidate's (or a listed
// replica's) open sign reads held. who is "kandidat" or "replika", key
// its host:port, readAt where it was read, holder the connection id that
// holds the sign.
func textCandidateOpening(who, key, readAt string, holder uint64) string {
	return fmt.Sprintf("%s %s (dibaca di %s) sedang membuka tulis, atau sambungan lain di MySQL-nya memegang tanda itu (id %d); kunci tidak dibuka",
		who, key, readAt, holder)
}

// textCandidateOtherUUID is P248 (not in the spec): the server that
// answered at the candidate's recorded address is not the one the lock
// recorded. The first %s is the answering server_uuid, the second the
// recorded one. It is the Err of a read counted as not made.
const textCandidateOtherUUID = "server di alamat kandidat ber-server_uuid %s, bukan %s yang tercatat saat kunci dipasang"

// textCandidateElsewhere is P251 (not in the spec): what the guard's
// reason for a kept lock starts with when P248 is the cause. The usual
// start, "kandidat tidak terjangkau", is false there: a server did answer,
// it is another one.
const textCandidateElsewhere = "kandidat tidak ditemukan di alamatnya: "

// maxServerUUIDText bounds the server_uuid of whatever answered at the
// candidate's address when it goes into a text (a real one has 36 bytes).
const maxServerUUIDText = 80

// candidateUnreachableReason is the guard's kept reason for a candidate
// read st that did not answer as the candidate.
func candidateUnreachableReason(st PeerState) string {
	if st.OtherServer {
		return textCandidateElsewhere + st.Err
	}
	return "kandidat tidak terjangkau: " + st.Err
}

// textLockChanged is P247 (not in the spec): the promote lock file was
// removed or replaced between the check and the opening.
const textLockChanged = "kunci promosi berubah selagi diperiksa; kunci tidak dibuka"

// candidateAtLock is st, unless the lock records the candidate's
// server_uuid and another server answered: then it is a read that was
// not made.
func candidateAtLock(l PromoteLock, st PeerState) PeerState {
	if st.Reachable && l.CandidateUUID != "" && st.ServerUUID != l.CandidateUUID {
		return PeerState{OtherServer: true, Err: fmt.Sprintf(textCandidateOtherUUID, cutText(st.ServerUUID, maxServerUUIDText), l.CandidateUUID)}
	}
	return st
}

// keepReason is a decision to leave the lock this round, with the
// operator's reason (and the hosts the reason is about, when it is that
// they could not be read).
type keepReason struct {
	Reason string
	Hosts  []string
}

func (e *keepReason) Error() string { return e.Reason }

// candidatePromoted is the candidate reading writable under the sign:
// not a reason to open, and the caller handles it as it handles a
// promoted candidate.
type candidatePromoted struct{ St PeerState }

func (e *candidatePromoted) Error() string { return "kandidat bisa ditulis" }

// quarantineNeeded is a listed replica found writable with this server's
// transactions: this server is quarantined under it, never opened.
type quarantineNeeded struct{ NewSource string }

func (e *quarantineNeeded) Error() string { return "replika " + e.NewSource + " bisa ditulis" }

// heldReplica is a listed replica whose open sign read held.
type heldReplica struct {
	Key, ReadAt string
	Holder      uint64
}

// listedKept is the listed replicas' read under the sign keeping the
// lock: replicas not read, locked for applications only, or holding
// their open sign.
type listedKept struct {
	Unreadable, AppsLocked, NoOwn []string
	Held                          *heldReplica
	// Unanswered are the replicas silent at lock time that now keep it.
	Unanswered []unansweredVerdict
}

func (e *listedKept) Error() string { return "replika dalam daftar belum siap; kunci tidak dibuka" }

// errLockChanged: the lock file was removed or replaced since the round
// read it; nothing was sent and the next round decides.
var errLockChanged = errors.New(textLockChanged)

// openUnderSign opens the master's promote lock l the one way the guard
// and mysql.unlockPromote do: it takes the unlock sign (never waiting), and
// then, under the lock file's flock (openAndRemove), judges the lock (the claim
// gate), reads the candidate (its open sign first) and the listed replicas,
// and opens by the opening order of spec 6.4 on the lease session. The sign is
// given up last: the lock file is gone (or kept for good) before.
//
// check decides on the candidate's read, the guard's and the unlock's
// rules differing: a non-nil error from it leaves the lock. kept is true
// whenever the lock was deliberately left (the sign not available, the
// candidate's or a replica's sign held, check, the listed replicas, a
// lock file that changed, the claim gate); err then says why (keepReason,
// candidatePromoted, quarantineNeeded, listedKept, errLockChanged,
// *openRefusal, or check's own error). kept is false with an error when
// something failed (a statement, the lock file): the lock file stays unless
// the opening is known done. A failure past the first statement leaves the
// lock file, and the guard locks again on its next round.
func (d *Driver) openUnderSign(ctx context.Context, h Host, l PromoteLock, cred proto.PeerCred,
	check func(st PeerState) error) (kept bool, err error) {
	addr := lockAddr(l)
	if addr == "" {
		return true, &keepReason{Reason: "alamat kandidat tidak tercatat di kunci promosi, kandidat tidak bisa diperiksa"}
	}
	s, err := takeSign(ctx, h, signPromoteUnlock)
	if held, ok := errors.AsType[signHeldError](err); ok {
		return true, &keepReason{Reason: held.Error()}
	}
	if err != nil {
		return false, err
	}
	// Released last: the lock file is gone (or kept for good) before.
	defer s.Close()
	db, err := openAdmin(ctx, h)
	if err != nil {
		return false, err
	}
	defer db.Close()
	return d.openAndRemove(ctx, db, s, l, cred, addr, check)
}

// openAndRemove is the critical section of openUnderSign, all of it under one
// hold of the lock file's flock (released on return) and on the session s that
// holds the sign (spec 6.4, planner question 2):
//
//  1. the lock file is read again (it must still be the lock l);
//  2. the claim gate, rules (a) to (c) (claimGate);
//  3. rule (d): the candidate's read and its open sign, the listed replicas'
//     reads (the sign's own session, as before);
//  4. the claim gate again, right before the opening: a claim taken while the
//     reads ran is caught here, inside the flock that holds OpenWrites
//     (spec 15, mistake 5);
//  5. the opening order: OpenedAt, the ownership check of the lease and
//     OpenWrites on the lease session only, OpenDone, dbp-nobody, the lock file
//     removed whatever nobody did, the lease released only once nobody is
//     written (finishOpening).
//
// A lock file that cannot be written is P423 (OpenedAt: nothing changed) or
// P424 (OpenDone and the removal: the master is locked again).
func (d *Driver) openAndRemove(ctx context.Context, db *sql.DB, s *signConn, l PromoteLock, cred proto.PeerCred, addr string,
	check func(st PeerState) error) (kept bool, err error) {
	// The re-read, the reads, the opening and the removal are one critical
	// section under the lock file's flock (Task 20a M2): no other writer's lock
	// written in between is removed.
	unflock, err := d.pins.flockLock()
	if err != nil {
		return false, err
	}
	defer unflock()
	cur, ok, err := d.pins.ReadLock()
	if err != nil {
		return false, err
	}
	if !ok || cur.Candidate != l.Candidate || !cur.Deadline.Equal(l.Deadline) {
		return true, errLockChanged
	}
	// A file with OpenDone says M was opened by this path (spec 6.4, the
	// standing-file rule): steps 4 to 6 only. Never the gate (it would call a
	// writable master locked and write Claimed), never a new OpenedAt, never
	// OpenWrites.
	if !cur.OpenDone.IsZero() {
		return d.finishAlreadyOpened(ctx, db, cur)
	}
	// An armed entry of another nonce with no lock file is noted first
	// (ruling R284 3.1); this lock's own entry stands beside its file. A
	// young one on a writable master not started since, with no -u of its
	// nonce, is left for the guard (ruling R286): this path removes only this
	// lock's own entry, file and -u, and the unlock sign it holds keeps every
	// candidate's opening out until it is done.
	h, herr := d.host()
	if herr != nil {
		h = nil
	}
	if err := d.refuseArmed(ctx, h, true, true); err != nil {
		return true, &keepReason{Reason: err.Error()}
	}
	// A note of a candidate that may have opened (R278): this server stays
	// locked, under the guard as under the panel's button.
	if err := d.refuseUnderNote(); err != nil {
		return true, &keepReason{Reason: err.Error()}
	}
	if err := d.claimGate(ctx, db, cur); err != nil {
		return d.gateOutcome(err)
	}

	at := dialAt(cred, addr)
	st := candidateAtLock(cur, readPeerSign(ctx, at, peerTimeout, signPromoteOpen))
	if st.Reachable && st.SignHeld {
		return true, &keepReason{Reason: textCandidateOpening("kandidat", cur.Candidate, peerKey(at), st.SignHolder)}
	}
	if err := check(st); err != nil {
		return true, err
	}
	var uuid string
	if err := s.Conn().QueryRowContext(ctx, "SELECT @@global.server_uuid").Scan(&uuid); err != nil {
		return false, fmt.Errorf("baca server_uuid: %w", err)
	}
	ownTx, err := masterOwnTxRead(ctx, s.Conn(), uuid)
	if err != nil {
		return false, err
	}
	unreadable, writable, appsLocked, noOwn, held := readListedSign(ctx, cred, cur.Readable, cur.ReadableAt, uuid, ownTx, signPromoteOpen)
	switch {
	case writable != "":
		return true, &quarantineNeeded{NewSource: writable}
	case held != nil || len(unreadable) > 0 || len(appsLocked) > 0 || len(noOwn) > 0:
		return true, &listedKept{Unreadable: unreadable, AppsLocked: appsLocked, NoOwn: noOwn, Held: held}
	}

	verdicts, uheld, err := readUnanswered(ctx, cred, cur.Unanswered, db, signPromoteOpen)
	if err != nil {
		return false, fmt.Errorf("%w; kunci tidak dibuka", err)
	}
	var blocked []unansweredVerdict
	for _, v := range verdicts {
		if v.Fill != "" {
			blocked = append(blocked, v)
		}
	}
	if uheld != nil || len(blocked) > 0 {
		return true, &listedKept{Unanswered: blocked, Held: uheld}
	}

	// The claim may have been taken while the reads ran, and the lock may have
	// been Claimed by the lease guard (it never waits for the flock, so it could
	// not): judged again, with the flock still held.
	if err := d.claimGate(ctx, db, cur); err != nil {
		return d.gateOutcome(err)
	}
	kept, err = d.openByOrder(ctx, db, cur)
	if silent := silentAgain(verdicts); err == nil && !kept && len(silent) > 0 {
		d.warn("promote lock opened; replicas that did not answer when it was set are still silent", "hosts", silent,
			"name_not_resolved", unresolvedAgain(verdicts))
	}
	return kept, err
}

// finishAlreadyOpened is steps 4 to 6 of the opening order for a lock file that
// carries OpenDone, on a context of its own (what the caller's reads left never
// cuts the removal short). The caller holds the flock. A nil error means the
// file is gone.
func (d *Driver) finishAlreadyOpened(ctx context.Context, db *sql.DB, cur PromoteLock) (kept bool, err error) {
	fctx, fcancel := context.WithTimeout(context.WithoutCancel(ctx), lockFlockWait+markerBudget)
	defer fcancel()
	removed, ferr := d.finishOpeningSteps(fctx, db, cur)
	if !removed {
		return false, fmt.Errorf("MySQL sudah bisa ditulis, tetapi kunci promosi gagal dihapus: %w", ferr)
	}
	return false, nil
}

// gateOutcome turns claimGate's error into openAndRemove's answer: a refusal
// leaves the lock (kept); an error that is no refusal is a failure to decide.
func (d *Driver) gateOutcome(err error) (kept bool, rerr error) {
	if _, ok := errors.AsType[*openRefusal](err); ok {
		return true, err
	}
	return false, err
}

// openByOrder is the opening order of spec 6.4, steps 1 to 6, on the lock cur
// the claim gate has just passed. The caller holds the flock.
func (d *Driver) openByOrder(ctx context.Context, db *sql.DB, cur PromoteLock) (kept bool, err error) {
	lease := d.leaseFor(cur.Nonce)
	if lease == nil {
		// The gate said the lease is held, so a session exists; if it is gone
		// now, it is gone: Claimed, P400.
		l2 := d.markClaimedGate(cur, claimCauseRestart, "")
		return true, &openRefusal{Msg: textLeaseGone(l2.CandidateUUID, claimWhy(l2)), Gate: true}
	}
	openCrashHook("before1")
	// Step 1: OpenedAt. Nothing has changed if it cannot be written.
	if err := d.pins.setOpenedAtLocked(cur.Nonce, d.now()); err != nil {
		return true, &openRefusal{Msg: textOpenedAtUnwritable(err)}
	}
	openCrashHook("after1")
	// On its own context: what the reads left of the caller's never cuts the
	// opening short, and a cancel never stops it half way.
	uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), unlockTimeout+openWritesClientBound)
	defer cancel()
	// Step 2: the lease session must still hold the lease (U-D14: a statement on
	// a session that was dropped and made again would hold nothing); NULL, an
	// error or 0 opens nothing.
	owns, oerr := ownsLock(uctx, lease.Conn(), lease.Name)
	if oerr != nil || !owns {
		if cerr := d.pins.clearOpenedAtLocked(cur.Nonce); cerr != nil {
			d.warnLimited("promote lock: OpenedAt not cleared", "err", cerr)
		}
		l2 := d.markClaimedGate(cur, claimCauseLeaseLost, "")
		return true, &openRefusal{Msg: textLeaseGone(l2.CandidateUUID, claimWhy(l2)), Gate: true}
	}
	admin := d.adminOrNil(ctx)
	// Both flags stored OFF, on the lease session and on it only; on an error
	// the lock file stays (without OpenDone: not opened by this path) and the
	// next round locks again.
	if err := OpenWrites(uctx, lease.Conn(), admin, waitOpenWrites); err != nil {
		if cerr := d.pins.clearOpenedAtLocked(cur.Nonce); cerr != nil {
			d.warnLimited("promote lock: OpenedAt not cleared", "err", cerr)
		}
		return false, err
	}
	openCrashHook("after2")
	guardRaceHook("open-window")
	// Step 3: OpenDone, the only proof that this path opened M.
	doneErr := d.pins.setOpenDoneLocked(cur.Nonce, d.now())
	if doneErr != nil {
		d.warn("promote lock: OpenDone not written; the opening goes on to nobody and the removal", "err", doneErr)
	}
	openCrashHook("after3")
	// Steps 4 to 6, on a context of their own: the reads may have used the
	// caller's up, and the file must go whatever nobody did.
	fctx, fcancel := context.WithTimeout(context.WithoutCancel(ctx), lockFlockWait+markerBudget)
	defer fcancel()
	guardRaceHook("before-nobody")
	removed, ferr := d.finishOpeningSteps(fctx, db, cur)
	if !removed {
		if doneErr != nil {
			// Neither the proof nor the removal: this path locks M again (the
			// safe direction), reports no success and says why.
			return false, d.relockAfterOpenDoneFailed(fctx, db, errors.Join(doneErr, ferr))
		}
		return false, fmt.Errorf("MySQL sudah bisa ditulis, tetapi kunci promosi gagal dihapus: %w", ferr)
	}
	ClearPutBackRecord(d.liftLockPath())
	guardRaceHook("opened")
	return false, nil
}

// relockAfterOpenDoneFailed is P424's path: M was opened but neither OpenDone
// nor the removal of the lock file could be written, so nothing could ever
// relock M from the file: LockWrites runs here, bounded as ensureLocked's. The
// lease this agent holds stays held. P424 says the master is locked, and is
// returned only when it is; when the path's own LockWrites fails too, the answer
// is P460, which says M is writable and that the guard locks it again.
func (d *Driver) relockAfterOpenDoneFailed(ctx context.Context, db *sql.DB, cause error) error {
	locked, err := d.relockWritesOn(ctx, db, waitRelock)
	if !locked {
		return &openRefusal{Msg: fmt.Sprintf(textP460, cause, err)}
	}
	if err != nil {
		d.warnLimited("promote lock put back, but read_only not persisted", "err", err)
	}
	return &openRefusal{Msg: textOpenDoneUnwritable(cause)}
}
