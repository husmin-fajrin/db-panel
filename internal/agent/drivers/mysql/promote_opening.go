package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// The opening order on the old master as primitives (spec 6.4, "Urutan
// pembukaan") and what the guard and ensureLocked do with a lock file that
// stands. The paths that write OpenedAt and OpenDone (the agent's opening
// paths, the CLI's unlock-master) come later; until one does, no lock file
// carries them and nothing here acts on a production lock file.
//
// The order, under one hold of the lock file's flock:
//
//  1. OpenedAt to the lock file (atomic, fsynced): "the opening started",
//     which proves nothing;
//  2. OpenWrites;
//  3. OpenDone to the lock file (atomic, fsynced), only after OpenWrites
//     succeeded: the only proof that this path opened M;
//  4. nobody (finishOpening);
//  5. the lock file removed, whatever nobody did (finishOpening);
//  6. the lease released, only once nobody is written (finishOpening).

// errLockNotThis is the refusal of a write to a lock file that is no longer
// the lock the writer meant (gone, or another nonce).
var errLockNotThis = errors.New("berkas kunci promosi bukan lagi kunci yang dimaksud")

// updateLockLocked reads the lock file and, when it is the lock of nonce,
// applies change and writes the result through writeLockFile (atomic and
// fsynced, file and directory). changed is whether change asked for a write.
// The caller holds the lock file's flock.
func (p *Pins) updateLockLocked(nonce string, change func(*PromoteLock) bool) (changed bool, err error) {
	if nonce == "" {
		return false, errLockNotThis
	}
	l, ok, err := p.ReadLock()
	if err != nil {
		return false, err
	}
	if !ok || l.Nonce != nonce {
		return false, errLockNotThis
	}
	if !change(&l) {
		return false, nil
	}
	if err := p.writeLockFile(l); err != nil {
		return false, err
	}
	return true, nil
}

// markClaimedLocked writes Claimed, with its cause, holder and time, to the
// lock of nonce; a lock that is Claimed already is left as it is (changed
// false). The caller holds the flock.
func (p *Pins) markClaimedLocked(nonce, cause, holder string, at time.Time) (changed bool, err error) {
	if !validClaimCause(cause) || cause == "" {
		return false, fmt.Errorf("sebab klaim %q tidak sah", cause)
	}
	return p.updateLockLocked(nonce, func(l *PromoteLock) bool {
		if l.Claimed {
			return false
		}
		l.Claimed, l.ClaimedAt, l.ClaimCause, l.ClaimHolder = true, at, cause, holder
		return true
	})
}

// setOpenedAtLocked is step 1: OpenedAt, "the opening started".
func (p *Pins) setOpenedAtLocked(nonce string, at time.Time) error {
	_, err := p.updateLockLocked(nonce, func(l *PromoteLock) bool { l.OpenedAt = at; return true })
	return err
}

// setOpenDoneLocked is step 3: OpenDone. Callers call it only after
// OpenWrites returned nil.
func (p *Pins) setOpenDoneLocked(nonce string, at time.Time) error {
	_, err := p.updateLockLocked(nonce, func(l *PromoteLock) bool { l.OpenDone = at; return true })
	return err
}

// clearOpenedAtLocked removes OpenedAt (an opening that did not finish).
func (p *Pins) clearOpenedAtLocked(nonce string) error {
	_, err := p.updateLockLocked(nonce, func(l *PromoteLock) bool {
		if l.OpenedAt.IsZero() {
			return false
		}
		l.OpenedAt = time.Time{}
		return true
	})
	return err
}

// The CLI is another process: it takes the flock itself (LockFlockCLI) and
// writes the same fields through the same writer.

// SetOpenedAtCLI is setOpenedAtLocked for the lock l the CLI read; the caller
// holds LockFlockCLI.
func (p *Pins) SetOpenedAtCLI(l PromoteLock, at time.Time) error {
	return p.setOpenedAtLocked(l.Nonce, at)
}

// SetOpenDoneCLI is setOpenDoneLocked for the CLI, after OpenWrites succeeded.
func (p *Pins) SetOpenDoneCLI(l PromoteLock, at time.Time) error {
	return p.setOpenDoneLocked(l.Nonce, at)
}

// ClearOpenedAtCLI is clearOpenedAtLocked for the CLI.
func (p *Pins) ClearOpenedAtCLI(l PromoteLock) error { return p.clearOpenedAtLocked(l.Nonce) }

// ---- the standing-file rule ----

// standingRelevant reports whether a lock file has anything for settleOpening
// to do: an opening that started or finished, or a lock under the claim rule
// that is not Claimed. A lock file of an older agent, or any lock before an
// opening path writes these fields, has none of them.
func standingRelevant(l PromoteLock) bool {
	return !l.OpenDone.IsZero() || !l.OpenedAt.IsZero() || (l.ClaimRule == 1 && !l.Claimed)
}

// finishOpening is steps 4 to 6 of the opening order, never OpenWrites: it
// writes nobody (without a lift: M is writable), removes the lock file
// whatever nobody did, and releases the lease only once nobody is written;
// otherwise the lease stays held (keepLeaseUntilNobody) and the leftover
// marker rule finishes it. The caller holds the lock file's flock. The error
// joins the failure of nobody and of the removal.
func (d *Driver) finishOpening(ctx context.Context, db *sql.DB, l PromoteLock) error {
	_, err := d.finishOpeningSteps(ctx, db, l)
	return err
}

// finishOpeningSteps is finishOpening with whether the file was removed.
func (d *Driver) finishOpeningSteps(ctx context.Context, db *sql.DB, l PromoteLock) (removed bool, err error) {
	merr := markPromoteFn(ctx, db, d.liftGate(), nobodyMarkerName, d.markLogf, true)
	if _, none := merr.(errNoReplAccount); none {
		// No replication account: no marker can exist, so nobody is as
		// written as it can be (spec 6.4, m2).
		merr = nil
	}
	if merr == nil && l.Nonce != "" {
		// A1 (ruling R284): nobody replaced the -u marker of lock N, under
		// the flock, before the lock file goes. A failed nobody keeps
		// armed(N).
		if derr := d.pins.disarm(l.Nonce); derr != nil {
			d.warn("promote armed entry not removed after the opening wrote dbp-nobody", "err", derr)
		}
	}
	rerr := d.pins.removeLockFile()
	// A file that is gone but not yet durably (errUnsynced) no longer holds
	// the lease; the error is still reported.
	removed = rerr == nil || errors.Is(rerr, errUnsynced)
	if removed {
		openCrashHook("after5")
	}
	s := d.leaseFor(l.Nonce)
	switch {
	case s == nil:
	case merr != nil:
		d.keepLeaseUntilNobody(l.Nonce)
	case removed:
		d.dropLeaseOf(s)
	}
	if merr != nil {
		d.warn("opening finished but dbp-nobody not written; the lease stays held until it is", "err", merr)
	}
	return removed, errors.Join(merr, rerr)
}

// settleOpening is the standing-file rule (spec 6.4), the first thing
// ensureLocked does. The caller holds the lock file's flock and l is the file
// as read under it.
//
//   - OpenDone set: this path opened M. Never LockWrites, whatever read_only
//     reads (also when someone turned it ON by hand): steps 4 to 6 only.
//     finished is whether the file is gone; err is nobody's or the removal's.
//   - OpenDone absent, with or without OpenedAt: "not opened by this path".
//     OpenedAt is cleared, and the caller goes on as 5b-3c did (read_only OFF
//     is locked again; the quarantine branch still runs). A lock with
//     ClaimRule 1 that is not Claimed becomes Claimed, with P400 in the log,
//     only when the lease is really gone; while this agent still holds it the
//     lock stays "not claimed" with today's texts (Mn1).
func (d *Driver) settleOpening(ctx context.Context, db *sql.DB, l PromoteLock) (finished bool, err error) {
	if !l.OpenDone.IsZero() {
		return d.finishOpeningSteps(ctx, db, l)
	}
	d.settleNotOpened(ctx, l, true)
	return false, nil
}

// settleNotOpened is the part of the rule for a file that was not opened by
// this path. The caller holds the flock. clearOpenedAt is false for the start
// settle of a file that has OpenDone (that file is finished by the guard).
func (d *Driver) settleNotOpened(ctx context.Context, l PromoteLock, clearOpenedAt bool) {
	if clearOpenedAt && !l.OpenedAt.IsZero() {
		if err := d.pins.clearOpenedAtLocked(l.Nonce); err != nil {
			d.warnLimited("promote lock: OpenedAt not cleared", "err", err)
		}
	}
	if l.ClaimRule != 1 || l.Claimed || !l.OpenDone.IsZero() {
		return
	}
	// Not decided (the caller's context ended) writes nothing: the next
	// round decides.
	if gone, decided := d.leaseReallyGone(ctx, l); !gone || !decided {
		return
	}
	cause := claimCauseLeaseLost
	if d.leaseFor(l.Nonce) == nil {
		cause = claimCauseRestart
	}
	changed, err := d.pins.markClaimedLocked(l.Nonce, cause, "", d.now())
	if err != nil {
		d.warnLimited("promote lock: Claimed not written", "err", err)
		return
	}
	if !changed {
		return
	}
	if cur, ok, err := d.pins.ReadLock(); err == nil && ok {
		d.warn(textP400(cur.CandidateUUID, claimWhy(cur)))
	}
}

// settleStanding is settleOpening for ensureLocked's start, before it reads
// the flags: the lock file is read without the flock first (the common case
// has nothing to settle and takes none); when there is something, the flock
// is taken and the file read again. handled is true when ensureLocked is done
// (gone: the file is finished and removed; err: it must not go on).
func (d *Driver) settleStanding(ctx context.Context, db *sql.DB) (handled, gone bool, err error) {
	l, ok, rerr := d.pins.ReadLock()
	if rerr != nil || !ok || !standingRelevant(l) {
		return false, false, nil
	}
	unlock, ferr := d.pins.flockLock()
	if ferr != nil {
		if !l.OpenDone.IsZero() {
			// Never locked again, and not finished without the flock.
			return true, false, fmt.Errorf("berkas kunci promosi menyatakan M sudah dibuka, tetapi flock-nya tidak didapat: %w", ferr)
		}
		d.warnLimited("promote lock file flock not taken; settling without it is skipped", "err", ferr)
		return false, false, nil
	}
	defer unlock()
	l, ok, rerr = d.pins.ReadLock()
	switch {
	case rerr != nil:
		return false, false, nil
	case !ok:
		return true, true, nil
	}
	finished, serr := d.settleOpening(ctx, db, l)
	if finished {
		if serr != nil {
			d.warnLimited("promote lock opening finished with an error", "err", serr)
		}
		return true, true, nil
	}
	if !l.OpenDone.IsZero() {
		return true, false, serr
	}
	return false, false, nil
}
