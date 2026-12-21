package mysql

import (
	"context"
	"database/sql"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Internals of the leftover -u marker rule (promote_leftover_marker.go).

const LeftoverMarkerEvery = leftoverMarkerEvery

var (
	TextMarkerLeft          = textMarkerLeft
	TextLeftoverRefusesOpen = textLeftoverRefusesOpen
	TextOpenUnchecked       = textOpenUnchecked
	TextMarkerLeftNoRetry   = textMarkerLeftNoRetry
)

func (d *Driver) GuardLeftoverMarker(ctx context.Context, h Host, now time.Time) {
	d.guardLeftoverMarker(ctx, h, now)
}

func (d *Driver) LeftoverMarker(ctx context.Context, db *sql.DB) (left, readOnly bool, err error) {
	return d.leftoverMarker(ctx, db)
}

func (d *Driver) NobodyBeforeLock(ctx context.Context, db *sql.DB) error {
	return d.nobodyBeforeLock(ctx, db)
}

func (d *Driver) LeftoverStatus(ro, sro bool) string { return d.leftoverStatus(ro, sro) }

func (d *Driver) RefuseLeftoverOpen(ctx context.Context, h Host) error {
	return d.refuseLeftoverOpen(ctx, h)
}

func (d *Driver) OpenMasterWrites(ctx context.Context, h Host) error {
	return d.openMasterWrites(ctx, h)
}

func (d *Driver) UnlockPromote(ctx context.Context, h Host, c proto.PeerCred) error {
	return d.unlockPromote(ctx, h, c, nil)
}

// SetReadOwnMarker replaces how the own marker is read.
func SetReadOwnMarker(f func(ctx context.Context, db *sql.DB) (promoteMarker, error)) (restore func()) {
	old := readOwnMarkerFn
	readOwnMarkerFn = f
	return func() { readOwnMarkerFn = old }
}

// SetBackupHolderRead replaces S4's read of the backup lock holder.
func SetBackupHolderRead(f func(ctx context.Context, q rowQuerier) (id uint64, account string, ok bool, err error)) (restore func()) {
	old := backupHolderRead
	backupHolderRead = f
	return func() { backupHolderRead = old }
}

// RowQuerier is the reader S4's holder read takes.
type RowQuerier = rowQuerier

// SetMarkerLeft sets the cause the status and the opening refusals quote.
func (d *Driver) SetMarkerLeft(cause string) { d.setMarkerLeft(cause) }

// LockPreflight is lockForPromote's preflight for the candidate key, on db,
// under the lock file's flock as markWithLease runs it.
func (d *Driver) LockPreflight(ctx context.Context, db *sql.DB, key string) error {
	unlock, err := d.pins.flockLock()
	if err != nil {
		return err
	}
	defer unlock()
	if pe := d.lockPreflight(ctx, db, key); pe != nil {
		return pe
	}
	return nil
}

// NewMarkerShape is readOwnMarker's error for rows read whole that do not
// make one marker (errMarkerShape): names are the dbp- schemas, whole false
// when some grant's schema could not be named.
func NewMarkerShape(cause error, names []string, whole bool) error {
	return &errMarkerShape{err: cause, names: names, whole: whole}
}
