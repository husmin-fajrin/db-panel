package mysql

import (
	"context"
	"database/sql"
	"os"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Internals of the lease and claim primitives (promote_lease.go) and of the
// -u marker form (promote_marker.go) that the external tests exercise.

const (
	ClaimLockName     = claimLockName
	LegacyMarkerGloss = legacyMarkerGloss
)

var (
	LockMarkerNameU = lockMarkerNameU
	ParseMarkerName = parseMarkerName
	LockMarkerRe    = lockMarkerRe
	MarkerDescr     = markerDescr
	MarkerSchemas   = markerSchemas
	LeaseLockName   = leaseLockName
	LockFree        = lockFree
	LockHolder      = lockHolder

	ErrClaimLost     = errClaimLost
	ErrMarkerChanged = errMarkerChanged
	ErrFlagsNotOn    = errFlagsNotOn
	ErrLeaseHeld     = errLeaseHeld
	ErrMarkerBroken  = errMarkerBroken
)

func OwnsLock(ctx context.Context, c *sql.Conn, name string) (bool, error) {
	return ownsLock(ctx, c, name)
}

type LeaseSession = leaseSession
type ClaimSession = claimSession
type ClaimHeldError = claimHeldError

func OpenLease(ctx context.Context, h Host, nonce string) (*LeaseSession, error) {
	return openLease(ctx, h, nonce)
}

func OpenClaim(ctx context.Context, old proto.PeerCred) (*ClaimSession, error) {
	return openClaim(ctx, old)
}

// NewClaimOn is a claim session over a connection a test made (a scripted
// driver); it does not take the claim.
func NewClaimOn(conn *sql.Conn) *ClaimSession { return &claimSession{conn: conn} }

// MarkerReadableAny is markerReadableAny.
func (st PeerState) MarkerReadableAny() (PromoteMarker, error) { return st.markerReadableAny() }

// ClaimConn is the claim session's connection, for a test that releases the
// claim from the inside.
func (c *claimSession) ClaimConn() *sql.Conn { return c.conn }

// OwnRegistered reports whether this process's registry of own sessions
// holds a session with connection id id (whatever server run).
func OwnRegistered(id uint64) bool {
	for e := range ownSessions.snapshot() {
		if e.id == id {
			return true
		}
	}
	return false
}

// ---- the old master's side of the lease (Task 9) ----

const (
	ClaimCauseClaimed   = claimCauseClaimed
	ClaimCauseLeaseLost = claimCauseLeaseLost
	ClaimCauseRestart   = claimCauseRestart
)

// SetHost sets the driver's host after Register, for a test that registers
// without one.
func (d *Driver) SetHost(h Host) {
	d.mu.Lock()
	d.Host = h
	d.mu.Unlock()
}

func (d *Driver) SetLease(s *LeaseSession)            { d.setLease(s) }
func (d *Driver) LeaseFor(nonce string) *LeaseSession { return d.leaseFor(nonce) }
func (d *Driver) DropLease()                          { d.dropLease() }
func (d *Driver) KeepLeaseUntilNobody(nonce string)   { d.keepLeaseUntilNobody(nonce) }
func (d *Driver) LeaseKeptForNobody() (string, bool)  { return d.leaseKeptForNobody() }
func (d *Driver) LeaseTick(ctx context.Context) error { return d.leaseTick(ctx) }
func (d *Driver) SettleLeaseAtStart() error           { return d.settleLeaseAtStart() }
func (d *Driver) ArmGuardUp(up bool)                  { d.guard.up = up }
func (d *Driver) LockClaimed() (*bool, string)        { return d.lockClaimed() }
func (d *Driver) LeaseReallyGone(ctx context.Context, l PromoteLock) (gone, decided bool) {
	return d.leaseReallyGone(ctx, l)
}
func (d *Driver) FinishOpening(ctx context.Context, db *sql.DB, l PromoteLock) error {
	return d.finishOpening(ctx, db, l)
}

// SettleOpeningFlocked is settleOpening under the lock file's flock, which
// its callers hold.
func (d *Driver) SettleOpeningFlocked(ctx context.Context, db *sql.DB, l PromoteLock) (bool, error) {
	unlock, err := d.pins.flockLock()
	if err != nil {
		return false, err
	}
	defer unlock()
	return d.settleOpening(ctx, db, l)
}

func (p *Pins) TryFlockLock() (func(), bool, error) { return p.tryFlockLock() }
func (p *Pins) FlockLock() (func(), error)          { return p.flockLock() }
func (p *Pins) MarkClaimedLocked(nonce, cause, holder string, at time.Time) (bool, error) {
	return p.markClaimedLocked(nonce, cause, holder, at)
}
func (p *Pins) SetOpenedAtLocked(nonce string, at time.Time) error {
	return p.setOpenedAtLocked(nonce, at)
}
func (p *Pins) SetOpenDoneLocked(nonce string, at time.Time) error {
	return p.setOpenDoneLocked(nonce, at)
}
func (p *Pins) ClearOpenedAtLocked(nonce string) error { return p.clearOpenedAtLocked(nonce) }

// ClaimWhy is the second %s of P400 for l.
func ClaimWhy(l PromoteLock) string { return claimWhy(l) }

// TextP400 is P400 for a candidate server_uuid and a why.
func TextP400(uuid, why string) string { return textP400(uuid, why) }

// ErrNoReplAccountValue is the error markPromote gives on a server without
// the replication account.
func ErrNoReplAccountValue() error { return errNoReplAccount{} }

// SetLeaseGuardEvery replaces leaseGuardEvery until restore is called.
func SetLeaseGuardEvery(every time.Duration) (restore func()) {
	old := leaseGuardEvery
	leaseGuardEvery = every
	return func() { leaseGuardEvery = old }
}

// SetLeaseTickHook replaces leaseTickHook (stages "flocked") until restore.
func SetLeaseTickHook(f func(stage string)) (restore func()) {
	old := leaseTickHook
	leaseTickHook = f
	return func() { leaseTickHook = old }
}

// SetSyncHooks replaces the fsync of a lock file's temporary file and of its
// directory (writePin) until restore is called.
func SetSyncHooks(file func(path string), dir func(path string)) (restore func()) {
	of, od := syncFileFn, syncDirFn
	syncFileFn = func(f *os.File) error { file(f.Name()); return f.Sync() }
	syncDirFn = func(p string) error { dir(p); return syncDir(p) }
	return func() { syncFileFn, syncDirFn = of, od }
}

// SetMarkPromoteOpt replaces the marker writer and shows it noLift.
func SetMarkPromoteOpt(f func(ctx context.Context, db *sql.DB, name string, noLift bool) error) (restore func()) {
	old := markPromoteFn
	markPromoteFn = func(ctx context.Context, db *sql.DB, g *liftGate, name string, logf func(level, format string, args ...any), noLift bool) error {
		return f(ctx, db, name, noLift)
	}
	return func() { markPromoteFn = old }
}

// SetOpenCrashHook replaces openCrashHook (the points of the opening order:
// "before1", "after1", "mid2", "after2", "after3", "after5") until restore.
func SetOpenCrashHook(f func(point string)) (restore func()) {
	old := openCrashHook
	openCrashHook = f
	return func() { openCrashHook = old }
}

// MarkerLeftCause is the cause of the leftover-marker rule's last failed write
// ("" when none): what P418 and P418a show.
func (d *Driver) MarkerLeftCause() string {
	d.markerLeftMu.Lock()
	defer d.markerLeftMu.Unlock()
	return d.markerLeftCause
}
