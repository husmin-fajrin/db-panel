package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// The one pair of statements every path that opens or locks a master
// sends (spec 5.4 item 2): mysql.unlockPromote, the guard at the deadline,
// mysql.setReadOnly{on:false} and "dbpanel agent unlock-master" open with
// OpenWrites; mysql.lockForPromote, the guard's ensureLocked and "dbpanel
// agent lock-master" lock with LockWrites. Both flags are always stored
// explicitly (SET PERSIST) and never taken out of the persisted set: a
// flag left out lets the option file or an older persisted value decide
// at the next MySQL start, which is how a master once opened came back
// read-only, or writable while super_read_only read ON, after a restart
// (R-188).
//
// The quarantine (persistReadOnly), setReadOnly(true), the start lock and
// a promotion's own write-opening (promote_open.go) keep their own
// statements.

// Statements of OpenWrites and LockWrites, in the order they are sent.
const (
	openSuperStmt = "SET PERSIST super_read_only = OFF"
	openROStmt    = "SET PERSIST read_only = OFF"
	lockSuperStmt = "SET PERSIST super_read_only = ON"
	lockROStmt    = "SET PERSIST read_only = ON"
	// lockROGlobalStmt is the quarantine guard's repair of read_only while
	// a legitimate lift of super_read_only is open.
	lockROGlobalStmt = "SET GLOBAL read_only = ON"
)

// OpenWrites: SET PERSIST super_read_only = OFF, then SET PERSIST
// read_only = OFF. super_read_only goes first: read_only = OFF alone
// turns super_read_only off at runtime but leaves a persisted
// super_read_only=ON for the next start. Any error means the server may
// still be read-only, now or after a restart, or may be writable already
// (the connection was lost after the statement took effect): the caller
// reports the error and keeps its promote lock file, so the guard locks
// the server again on its next round.
//
// Each statement goes through boundedExec (spec 6.10, rule S): conn is the
// session it runs on (never a pool: lock_wait_timeout is a session
// variable), admin the session that ends it when its client gives up, wait
// its bound on the server. An OpenWrites whose statement landed just before
// the KILL counts as done.
func OpenWrites(ctx context.Context, conn *sql.Conn, admin *adminSession, wait time.Duration) error {
	// A quarantine lock statement left queued (leaveLockQueued) would land
	// after this deliberate opening and lock the server again: it is ended
	// first (point 3d).
	endLeftLockStatements(ctx, conn, admin)
	// So would a lift's put-back that still waits; one that was sent between
	// this and the last statement is ended after it.
	endQueuedPutBacks(ctx, conn, admin)
	if err := openFlags(ctx, conn, admin, wait); err != nil {
		return err
	}
	if endQueuedPutBacks(ctx, conn, admin) {
		var ro bool
		if err := conn.QueryRowContext(ctx, "SELECT @@GLOBAL.read_only").Scan(&ro); err != nil {
			return fmt.Errorf("baca read_only: %w", err)
		}
		if ro { // it landed just before it was ended
			return openFlags(ctx, conn, admin, wait)
		}
	}
	return nil
}

// openFlags sends the two statements of OpenWrites.
func openFlags(ctx context.Context, conn *sql.Conn, admin *adminSession, wait time.Duration) error {
	ex := flagExec(conn)
	for i, s := range []struct {
		q    string
		name string
	}{{openSuperStmt, "super_read_only"}, {openROStmt, "read_only"}} {
		if i == 1 {
			openCrashHook("mid2")
		}
		if err := boundedExecOn(ctx, ex, conn, admin, s.q, wait, flagSettle(admin, s.name, false)); err != nil {
			return fmt.Errorf("buka kunci master (%s): %w", s.q, err)
		}
	}
	return nil
}

// LockWrites: SET PERSIST super_read_only = ON, then SET PERSIST
// read_only = ON. locked is true once the first statement succeeded:
// MySQL then runs with both flags on (super_read_only turns read_only on).
// An error with locked true is the second statement's: the server is
// locked now, and read_only=ON is not stored. What it starts with after a
// restart then depends on what else is stored: with no stored read_only,
// or a stored ON, the stored super_read_only=ON locks it again; with an
// older stored read_only=OFF it starts ON/ON or OFF/OFF depending on the
// order the two were stored in, which persisted_variables does not show
// (restart_readonly.go). While a promote lock stands the guard locks such
// a server again within a round (ensureLocked); it does not send the
// second statement again while both flags read ON. The caller logs the
// error and reports locked.
//
// Each statement goes through boundedExec (spec 6.10, rule S): conn is the
// session it runs on (never a pool), admin the session that ends it when its
// client gives up, wait its bound on the server. A statement that landed
// just before the KILL counts as done.
func LockWrites(ctx context.Context, conn *sql.Conn, admin *adminSession, wait time.Duration) (locked bool, err error) {
	ex := flagExec(conn)
	if err := boundedExecOn(ctx, ex, conn, admin, lockSuperStmt, wait, flagSettle(admin, "super_read_only", true)); err != nil {
		return false, fmt.Errorf("kunci master (%s): %w", lockSuperStmt, err)
	}
	if err := boundedExecOn(ctx, ex, conn, admin, lockROStmt, wait, flagSettle(admin, "read_only", true)); err != nil {
		return true, fmt.Errorf("master sudah dikunci (super_read_only ON, juga sesudah restart), tetapi %s gagal: %w", lockROStmt, err)
	}
	return true, nil
}

// flagExec is the execer the driver's lock and unlock paths send
// (a pool, or the session that holds the master's unlock sign)
// OpenWrites and LockWrites on; tests replace it to fail one statement.
var flagExec = func(db execer) execer { return db }
