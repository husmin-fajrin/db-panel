package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// LockMasterMarker is the marker step of root's lock-master, on the server
// db is connected to (an admin pool that allows two connections), in one
// hold of the lock file's flock of pins: it reads the lock file; a lock that
// stands (a planned promotion's, or an earlier lock-master's) is returned
// with stands true and the marker, the flags and the lock are not touched;
// a lock file that cannot be read is readErr, also untouched; else the
// marker is read (ensureNobodyCLI): dbp-nobody, or a server with no account,
// costs no write and no lift; any other marker, an absent one included,
// becomes dbp-nobody, lifting
// super_read_only through a lift gate on liftLock only when the server reads
// it ON (read_only stays ON). err is why
// the marker could not be replaced: the caller still locks. A server with no
// dbpanel_repl account has no marker: err is nil (orphan privilege rows for a
// dbp- schema are removed first; rows that cannot be, are an error).
// It runs on a context of its own, so that an interrupt never leaves a lift
// half done.
//
// Under the same flock it reads the note of a candidate that may have opened
// (R280): one that stands, before the marker step or after it (a leftover -u
// marker on a read-only master writes it, through nobodyForLeftover), is err
// *LeftoverNoteStands (P465), and the caller locks nothing.
func LockMasterMarker(ctx context.Context, db *sql.DB, pins *Pins, liftLock string) (cur PromoteLock, stands bool, readErr, err error) {
	mctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lockFlockWait+markerBudget+markerStartTimeBudget)
	defer cancel()
	return markNobodyIfUnlockedFlock(mctx, db, pins, cliGate(liftLock, pins), cliLogf, false, true, nobodyForLockMaster)
}

// UnlockMasterMarker is the marker step of root's unlock-master on a master,
// run after the writes were opened and the lock file removed: under the lock
// file's flock, dbp-nobody, only when no lock file stands then (a lock that
// appeared meanwhile keeps its marker). M is writable and root answered the
// question, so no note is written (R280). Its error, and an unreadable lock
// file, never change what unlock-master did.
func UnlockMasterMarker(ctx context.Context, db *sql.DB, pins *Pins, liftLock string) error {
	mctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lockFlockWait+markerBudget+markerStartTimeBudget)
	defer cancel()
	_, _, readErr, err := markNobodyIfUnlockedFlock(mctx, db, pins, cliGate(liftLock, pins), cliLogf, false, true, nobodyPlain)
	if readErr != nil {
		return fmt.Errorf("berkas kunci promosi tidak terbaca, dbp-nobody tidak ditulis: %w", readErr)
	}
	// P418 speaks of refusing to lock: here nothing is refused, the cause is.
	if left, ok := errors.AsType[*MarkerLeftError](err); ok {
		return left.Cause
	}
	return err
}

// LockMasterWriteLock writes root's lock-master lock l only when no lock
// stands, in one hold of the lock file's flock that also reads the marker:
// whatever the agent did between lock-master's first hold and this one (a
// candidate's lock written and removed again leaves its marker with no lock
// file, because the agent removes a lock file and writes dbp-nobody in two
// holds), the marker is dbp-nobody (or the server has no dbpanel_repl
// account) when this lock file is written, or markErr says why it could not
// be made so; an absent marker is written as dbp-nobody. A marker that is
// dbp-nobody costs no write and no lift. markErr never stops the
// lock: the lock file is written all the same. A lock that stands is cur with
// written false, and its marker is not read. db must allow two connections.
func LockMasterWriteLock(ctx context.Context, db *sql.DB, pins *Pins, liftLock string, l PromoteLock) (cur PromoteLock, written bool, markErr, err error) {
	mctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lockFlockWait+markerBudget+markerStartTimeBudget)
	defer cancel()
	g := cliGate(liftLock, pins)
	logf := cliLogf
	noteStands := func() error {
		if n, stands := pins.ReadLeftoverNote(); stands {
			return &LeftoverNoteStands{What: LeftoverNoteLockMaster, Note: n}
		}
		return nil
	}
	cur, written, err = pins.WriteLockIfNoneMarked(l, func(*PromoteLock) (func(), error) {
		// The armed entries with no lock file become the note (ruling R284
		// 3.2: P471, P476), then the note of a candidate that may have opened
		// (R280), read under this flock: no lock file beside it, before or
		// after the marker.
		if err := convertArmed(mctx, pins, armedConv{db: db, exemptYoung: true, now: time.Now()}); err != nil {
			return nil, err
		}
		if err := noteStands(); err != nil {
			return nil, err
		}
		markErr = nobodyForLeftover(mctx, db, pins, func() error { return ensureNobodyCLI(mctx, db, g, logf, false) }, nil, nil)
		if err := noteStands(); err != nil {
			markErr = nil
			return nil, err
		}
		// The lock is written all the same here, so P418's "no lock" would
		// be false: the cause is the warning.
		if left, ok := errors.AsType[*MarkerLeftError](markErr); ok {
			markErr = left.Cause
		}
		return nil, nil
	})
	return cur, written, markErr, err
}

// cliGate is the lift gate of root's CLI on liftLock: P426 says the agent
// puts read-only back too while a promote lock file of pins stands.
func cliGate(liftLock string, pins *Pins) *liftGate {
	g := newLiftGate(liftLock)
	g.cliOpened = openedJudgeOf(pins)
	g.cliStands = func() bool {
		_, stands, err := pins.ReadLock()
		return stands || err != nil
	}
	return g
}

// cliLogf logs a lift's errors of root's CLI (S6: a put-back that did not
// land is logged on root's paths too).
func cliLogf(level, format string, args ...any) {
	if level == "error" {
		slog.Error(fmt.Sprintf(format, args...))
	}
}

// ensureNobodyCLI reads the marker and writes dbp-nobody unless it is that,
// or the server has no dbpanel_repl account (nothing to clear), under the
// caller's flock. An absent marker (an account with no dbp- grant) is
// written: the finishing rule lets a live record that is not re-keyed pass
// beside it, never beside dbp-nobody. A marker that cannot be read is
// written over, as a lock marker is; privilege rows left without an account
// (errOrphanMarker) are removed by markNobodyCLI.
func ensureNobodyCLI(ctx context.Context, db *sql.DB, g *liftGate, logf func(level, format string, args ...any), noLift bool) error {
	rctx, cancel := context.WithTimeout(ctx, markerStartTimeBudget)
	m, err := readOwnMarkerFn(rctx, db)
	cancel()
	if _, none := err.(errNoReplAccount); none || (err == nil && m.Kind == markerNobody) {
		return nil
	}
	werr := markNobodyCLI(ctx, db, g, logf, noLift)
	if werr != nil && err == nil && m.Kind == markerLock && m.Lease {
		// A -u marker that cannot be replaced: lock-master does not lock
		// over it (P418).
		return &MarkerLeftError{Cause: werr}
	}
	return werr
}

// readOwnMarkerFn is readOwnMarker; tests replace it.
var readOwnMarkerFn = readOwnMarker

// MarkerLeftError is a failure to replace a leftover -u marker where a path
// must do so before it locks: its text is P418 (textMarkerLeft) and Cause is
// why dbp-nobody was not written.
type MarkerLeftError struct{ Cause error }

func (e *MarkerLeftError) Error() string { return textMarkerLeft(e.Cause) }
func (e *MarkerLeftError) Unwrap() error { return e.Cause }

// WriteNobodyFirst writes dbp-nobody on the server db is connected to, for a
// root command that must clear the marker before it acts (lock-master's
// leftover rule, unlock-master, Tasks 11 and 14): through the same helper as
// every marker write, so a lift goes through liftedWrite with S4 first (a
// visible backup lock means no lift and an error naming the holder) and a
// write on a writable M goes through boundedExec. A server with no
// dbpanel_repl account has no marker: done. The caller holds the lock file's
// flock; pins and liftLock make the CLI's lift gate.
func WriteNobodyFirst(ctx context.Context, db *sql.DB, pins *Pins, liftLock string) error {
	return writeNobodyFirst(ctx, db, cliGate(liftLock, pins), cliLogf, false)
}

// writeNobodyFirst is WriteNobodyFirst through gate g; with noLift a marker
// that needs a lift is not written (errMarkerNoLift).
func writeNobodyFirst(ctx context.Context, db *sql.DB, g *liftGate, logf func(level, format string, args ...any), noLift bool) error {
	err := markPromoteFn(ctx, db, g, nobodyMarkerName, logf, noLift)
	if _, none := err.(errNoReplAccount); none {
		return nil
	}
	return err
}

// NobodyBeforeLockCLI is WriteNobodyFirst for lock-master: a failure is a
// *MarkerLeftError (P418), and the command does not lock.
func NobodyBeforeLockCLI(ctx context.Context, db *sql.DB, pins *Pins, liftLock string) error {
	if err := WriteNobodyFirst(ctx, db, pins, liftLock); err != nil {
		return &MarkerLeftError{Cause: err}
	}
	return nil
}
