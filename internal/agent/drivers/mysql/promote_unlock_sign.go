package mysql

import (
	"context"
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
	l, locked, err := d.pins.ReadLock()
	if err != nil {
		return &commands.ParamError{Msg: fmt.Sprintf("kunci promosi tidak bisa dibaca, perintah mysql.setReadOnly ditolak: %v", err)}
	}
	if locked {
		return lockRefusal(l)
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
	return OpenWrites(uctx, s.Conn(), admin, waitOpenWrites)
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
}

func (e *listedKept) Error() string { return "replika dalam daftar belum siap; kunci tidak dibuka" }

// errLockChanged: the lock file was removed or replaced since the round
// read it; nothing was sent and the next round decides.
var errLockChanged = errors.New(textLockChanged)

// openUnderSign opens the master's promote lock l the one way the guard
// and mysql.unlockPromote do: it takes the unlock sign (never waiting),
// reads the candidate (its open sign first) and the listed replicas under
// it, sends both opening statements on the sign's own session, removes
// the lock file, and only then gives the sign up.
//
// check decides on the candidate's read, the guard's and the unlock's
// rules differing: a non-nil error from it leaves the lock. kept is true
// whenever the lock was deliberately left (the sign not available, the
// candidate's or a replica's sign held, check, the listed replicas, a
// lock file that changed); err then says why (keepReason, candidatePromoted,
// quarantineNeeded, listedKept, errLockChanged, or check's own error).
// kept is false with an error when something failed (a statement, the
// lock file): the lock file stays unless both statements are known done.
// A failure past the first statement leaves the lock file, and the guard
// locks again on its next round.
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

	at := dialAt(cred, addr)
	st := candidateAtLock(l, readPeerSign(ctx, at, peerTimeout, signPromoteOpen))
	if st.Reachable && st.SignHeld {
		return true, &keepReason{Reason: textCandidateOpening("kandidat", l.Candidate, peerKey(at), st.SignHolder)}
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
	unreadable, writable, appsLocked, noOwn, held := readListedSign(ctx, cred, l.Readable, l.ReadableAt, uuid, ownTx, signPromoteOpen)
	switch {
	case writable != "":
		return true, &quarantineNeeded{NewSource: writable}
	case held != nil || len(unreadable) > 0 || len(appsLocked) > 0 || len(noOwn) > 0:
		return true, &listedKept{Unreadable: unreadable, AppsLocked: appsLocked, NoOwn: noOwn, Held: held}
	}

	kept, err = d.openAndRemove(ctx, s, l)
	if kept || err != nil {
		return kept, err
	}
	// Opened and the lock file gone, the sign still held (released by the
	// deferred Close): dbp-nobody, unless a lock file was written since.
	// A failure only costs the marker: the lock marker of the lock just
	// opened stays, and what refuses a candidate beside this writable master
	// is its own check that the old master reads locked, not the marker.
	// The opening stands.
	guardRaceHook("before-nobody")
	d.markNobodyAfterOpen(ctx, h)
	return false, nil
}

// openAndRemove is the critical section of openUnderSign: the re-read, the
// opening and the removal of the lock file l under the lock file's flock
// (released on return), on the session s that holds the sign.
func (d *Driver) openAndRemove(ctx context.Context, s *signConn, l PromoteLock) (kept bool, err error) {
	// The re-read, the opening and the removal are one critical section
	// under the lock file's flock (Task 20a M2): no other writer's lock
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
	// On its own context: what the reads left of the caller's never cuts
	// the opening short, and a cancel never stops it half way.
	admin := d.adminOrNil(ctx)
	uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), unlockTimeout+openWritesClientBound)
	defer cancel()
	// Both flags stored OFF, on the session that holds the sign; on an
	// error the lock file stays and the next round locks again.
	if err := OpenWrites(uctx, s.Conn(), admin, waitOpenWrites); err != nil {
		return false, err
	}
	guardRaceHook("open-window")
	if err := d.pins.removeLockFile(); err != nil {
		return false, fmt.Errorf("MySQL sudah bisa ditulis, tetapi kunci promosi gagal dihapus: %w", err)
	}
	guardRaceHook("opened")
	return false, nil
}

// markNobodyAfterOpen is markNobodyIfUnlocked after an opening, on a pool of
// its own and a context of its own (a cancelled caller never skips it); its
// error is only logged.
func (d *Driver) markNobodyAfterOpen(ctx context.Context, h Host) {
	mctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lockFlockWait+markerBudget)
	defer cancel()
	db, err := openAdmin(mctx, h)
	if err == nil {
		defer db.Close()
		// No lift (spec 5.3 item 2): a server that is read-only again here
		// is left alone and the skip is logged.
		err = d.markNobodyIfUnlockedOpt(mctx, db, true)
	}
	if err != nil {
		d.warn("promote lock marker dbp-nobody not written after the opening", "err", err)
	}
}
