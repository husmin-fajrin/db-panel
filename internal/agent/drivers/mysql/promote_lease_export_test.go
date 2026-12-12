package mysql

import (
	"context"
	"database/sql"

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
