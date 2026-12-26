package mysql

import (
	"context"
	"database/sql"
	"os"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Internals of the armed record (promote_armed.go, ruling R284).

const (
	ArmedClearAge  = armedClearAge
	ArmedBootSlack = armedBootSlack
)

// SetReadBootDB replaces how MySQL's start time is read on a pool.
func SetReadBootDB(f func(ctx context.Context, db *sql.DB) (int64, error)) (restore func()) {
	old := readBootDBFn
	readBootDBFn = f
	return func() { readBootDBFn = old }
}

// SetEvidenceBetweenReads runs f between the armed record's read and the
// note's in ReadCandidateEvidence.
func SetEvidenceBetweenReads(f func()) (restore func()) {
	old := evidenceBetweenReads
	evidenceBetweenReads = f
	return func() { evidenceBetweenReads = old }
}

// SetSyncFileErr makes writePin's fsync of a temporary file fail with
// fail(path) when that is not nil; the file is then never renamed into place.
func SetSyncFileErr(fail func(path string) error) (restore func()) {
	old := syncFileFn
	syncFileFn = func(f *os.File) error {
		if err := fail(f.Name()); err != nil {
			return err
		}
		return old(f)
	}
	return func() { syncFileFn = old }
}

// SetSyncDirErr makes the fsync of a directory after a rename or removal
// fail with fail(dir) when that is not nil.
func SetSyncDirErr(fail func(dir string) error) (restore func()) {
	old := syncDirFn
	syncDirFn = func(dir string) error {
		if err := fail(dir); err != nil {
			return err
		}
		return old(dir)
	}
	return func() { syncDirFn = old }
}

// ConvertArmedFlocked is convertArmed for an agent path (the lock helper of
// the driver) under the lock file's flock, with the marker read on db.
func (d *Driver) ConvertArmedFlocked(ctx context.Context, db *sql.DB, exemptYoung bool) error {
	unlock, err := d.pins.flockLock()
	if err != nil {
		return err
	}
	defer unlock()
	return convertArmed(ctx, d.pins, d.armedConvFor(db, exemptYoung))
}

// ArmEntry arms e under the lock file's flock, as writeLockMarker does.
func (p *Pins) ArmEntry(e ArmedEntry) error {
	unlock, err := p.flockLock()
	if err != nil {
		return err
	}
	defer unlock()
	return p.arm(e)
}

// TakeLockForTest is takeLock for cand (server_uuid candUUID) at its host,
// with no other replica.
func (d *Driver) TakeLockForTest(ctx context.Context, db *sql.DB, cand proto.PeerCred, candUUID string) (proto.LockForPromoteResult, error) {
	h, err := d.host()
	if err != nil {
		return proto.LockForPromoteResult{}, err
	}
	return d.takeLock(ctx, h, db, proto.LockForPromoteParams{Candidate: cand, TimeoutSec: 600}, peerKey(cand), cand.Host, candUUID, nil, nil, nil)
}

// FinishOpeningFlocked is finishOpeningSteps for lock l under the flock.
func (d *Driver) FinishOpeningFlocked(ctx context.Context, db *sql.DB, l PromoteLock) (removed bool, err error) {
	unlock, err := d.pins.flockLock()
	if err != nil {
		return false, err
	}
	defer unlock()
	return d.finishOpeningSteps(ctx, db, l)
}

// GuardArmedRound is the guard's observation round of the armed record and
// Rule K at now.
func (d *Driver) GuardArmedRound(ctx context.Context, now time.Time) {
	h, err := d.host()
	if err != nil {
		return
	}
	d.guardArmedRound(ctx, h, now)
}

// NewUnconfirmedStop is the error of a statement whose stop could not be
// confirmed (S3).
func NewUnconfirmedStop(err error) error { return &stoppedError{err: err, unconfirmed: true} }

// MarkPromoteReal is the product's marker writer (markPromoteOpt) on db with
// the driver's lift gate: a seam installed by a test calls it to send the
// real statements to its scripted MySQL.
func (d *Driver) MarkPromoteReal(ctx context.Context, db *sql.DB, name string, noLift bool) error {
	return markPromoteOpt(ctx, db, d.liftGate(), name, d.markLogf, noLift)
}

// NewConfirmedStop is the error of a statement stopped for certain (S2).
func NewConfirmedStop(err error) error { return &stoppedError{err: err} }
