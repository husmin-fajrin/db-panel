package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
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
func LockMasterMarker(ctx context.Context, db *sql.DB, pins *Pins, liftLock string) (cur PromoteLock, stands bool, readErr, err error) {
	mctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lockFlockWait+markerBudget+markerStartTimeBudget)
	defer cancel()
	return markNobodyIfUnlockedFlock(mctx, db, pins, cliGate(liftLock, pins), cliLogf, false, true)
}

// UnlockMasterMarker is the marker step of root's unlock-master on a master,
// run after the writes were opened and the lock file removed: under the lock
// file's flock, dbp-nobody, only when no lock file stands then (a lock that
// appeared meanwhile keeps its marker), as LockMasterMarker. Its error, and
// an unreadable lock file, never change what unlock-master did.
func UnlockMasterMarker(ctx context.Context, db *sql.DB, pins *Pins, liftLock string) error {
	_, _, readErr, err := LockMasterMarker(ctx, db, pins, liftLock)
	if readErr != nil {
		return fmt.Errorf("berkas kunci promosi tidak terbaca, dbp-nobody tidak ditulis: %w", readErr)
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
	cur, written, err = pins.WriteLockIfNoneMarked(l, func(*PromoteLock) (func(), error) {
		markErr = ensureNobodyCLI(mctx, db, g, logf, false)
		return nil, nil
	})
	return cur, written, markErr, err
}

// cliGate is the lift gate of root's CLI on liftLock: P426 says the agent
// puts read-only back too while a promote lock file of pins stands.
func cliGate(liftLock string, pins *Pins) *liftGate {
	g := newLiftGate(liftLock)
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
	return markNobodyCLI(ctx, db, g, logf, noLift)
}

// readOwnMarkerFn is readOwnMarker; tests replace it.
var readOwnMarkerFn = readOwnMarker
