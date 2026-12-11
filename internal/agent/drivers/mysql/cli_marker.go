package mysql

import (
	"context"
	"database/sql"
	"fmt"
)

// LockMasterMarker is the marker step of root's lock-master, on the server
// db is connected to (an admin pool that allows two connections), in one
// hold of the lock file's flock of pins: it reads the lock file; a lock that
// stands (a planned promotion's, or an earlier lock-master's) is returned
// with stands true and the marker, the flags and the lock are not touched;
// a lock file that cannot be read is readErr, also untouched; else the
// marker becomes dbp-nobody, lifting super_read_only through a lift gate on
// liftLock only when the server reads it ON (read_only stays ON). err is why
// the marker could not be replaced: the caller still locks. A server with no
// dbpanel_repl account has no marker: err is nil (orphan privilege rows for a
// dbp- schema are removed first; rows that cannot be, are an error).
// It runs on a context of its own, so that an interrupt never leaves a lift
// half done.
func LockMasterMarker(ctx context.Context, db *sql.DB, pins *Pins, liftLock string) (cur PromoteLock, stands bool, readErr, err error) {
	mctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lockFlockWait+markerBudget)
	defer cancel()
	return markNobodyIfUnlockedFlock(mctx, db, pins, newLiftGate(liftLock), func(string, string, ...any) {}, false, true)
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
