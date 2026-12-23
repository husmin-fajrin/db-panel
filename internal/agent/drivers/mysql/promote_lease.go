package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"sync"
	"sync/atomic"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The lease and the claim of a planned promote (spec 6.1, 6.2, 6.3): two
// MySQL named locks on the old master, both taken with timeout 0 and never
// waited on at the server.
//
//   - The lease dbp-sewa-<nonce> is held by the old master's agent on one
//     pinned admin connection of its own (the lease session) from before the
//     marker is written until it opens itself or the promote ends.
//   - The claim dbpanel_promote_claim is taken by the candidate, as
//     dbpanel_repl, on one connection to the old master (the claim session)
//     and held until its opening statement has finished.
//
// Nothing here is used by a path yet: these are the primitives.

const (
	// claimLockName is the claim's name (spec 6.1).
	claimLockName = "dbpanel_promote_claim"
	// leasePrefix starts the lease's name: leasePrefix + the 16 hex digits of
	// the marker's nonce, 25 characters.
	leasePrefix = "dbp-sewa-"
	// leaseWaitTimeout is the lease session's wait_timeout (seconds): a year,
	// so that an idle session of the agent is not ended by the server.
	leaseWaitTimeout = 31536000
	// leaseReleaseFor bounds the best-effort RELEASE_LOCK of a closing session.
	leaseReleaseFor = 2 * time.Second
)

var (
	nonceRe     = regexp.MustCompile(`^[0-9a-f]{16}$`)
	leaseNameRe = regexp.MustCompile(`^dbp-sewa-[0-9a-f]{16}$`)
	uuidHexRe   = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// leaseLockName is the lease's name for a marker nonce, or "" when nonce is
// not 16 lowercase hex digits: no name is ever built from anything else, and
// "" is refused by every lock helper.
func leaseLockName(nonce string) string {
	if !nonceRe.MatchString(nonce) {
		return ""
	}
	return leasePrefix + nonce
}

// errBadLockName is the refusal of a name that is neither the claim's nor a
// lease's.
var errBadLockName = errors.New("nama kunci MySQL tidak sah")

// validLockName reports whether name is one of the two names the agent
// builds. Every lock helper checks it before it sends a statement.
func validLockName(name string) bool {
	return name == claimLockName || leaseNameRe.MatchString(name)
}

// rowQuerier (promote_lock.go) is a *sql.DB or a *sql.Conn. The names below
// travel only as bound arguments.

// lockFree reports IS_FREE_LOCK(name) = 1. 0, NULL and an error are not
// free (U-D16): the name is checked first, and an unreadable answer never
// reads as free.
func lockFree(ctx context.Context, q rowQuerier, name string) (bool, error) {
	if !validLockName(name) {
		return false, errBadLockName
	}
	var v sql.NullInt64
	if err := q.QueryRowContext(ctx, "SELECT IS_FREE_LOCK(?)", name).Scan(&v); err != nil {
		return false, err
	}
	return v.Valid && v.Int64 == 1, nil
}

// lockHolder is IS_USED_LOCK(name): the id of the connection that holds it.
// NULL (no holder, or an error) is "not held" with held false, never an id.
func lockHolder(ctx context.Context, q rowQuerier, name string) (id uint64, held bool, err error) {
	if !validLockName(name) {
		return 0, false, errBadLockName
	}
	var v sql.NullInt64
	if err := q.QueryRowContext(ctx, "SELECT IS_USED_LOCK(?)", name).Scan(&v); err != nil {
		return 0, false, err
	}
	if !v.Valid || v.Int64 <= 0 {
		return 0, false, nil
	}
	return uint64(v.Int64), true, nil
}

// ownsLock reports IS_USED_LOCK(name) = CONNECTION_ID() on c. NULL (nobody
// holds it, or an error) is false; so is an error (U-D14, U-D16).
func ownsLock(ctx context.Context, c *sql.Conn, name string) (bool, error) {
	if !validLockName(name) {
		return false, errBadLockName
	}
	var v sql.NullBool
	if err := c.QueryRowContext(ctx, "SELECT IS_USED_LOCK(?) = CONNECTION_ID()", name).Scan(&v); err != nil {
		return false, err
	}
	return v.Valid && v.Bool, nil
}

// takeLock is GET_LOCK(name, 0) on c; held is false when it answered 0 (held
// by another session) and an error when it answered NULL or failed.
func takeLock(ctx context.Context, c *sql.Conn, name string) (taken bool, err error) {
	if !validLockName(name) {
		return false, errBadLockName
	}
	var v sql.NullInt64
	if err := c.QueryRowContext(ctx, "SELECT GET_LOCK(?, 0)", name).Scan(&v); err != nil {
		return false, err
	}
	if !v.Valid {
		return false, errors.New("GET_LOCK menjawab NULL")
	}
	return v.Int64 == 1, nil
}

// releaseLock is a best-effort RELEASE_LOCK(name) on c, bounded.
func releaseLock(c *sql.Conn, name string) {
	if c == nil || !validLockName(name) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), leaseReleaseFor)
	defer cancel()
	var v sql.NullInt64
	c.QueryRowContext(ctx, "SELECT RELEASE_LOCK(?)", name).Scan(&v)
}

// leaseSession is the old master agent's own session that holds the lease:
// its own pool and one pinned connection, which is never replaced. A
// statement on it after the connection broke fails (database/sql does not
// retry on a pinned Conn, U-D14); nothing reconnects it silently.
type leaseSession struct {
	// Name is the lease's lock name; ConnID the session's connection id.
	Name   string
	ConnID uint64

	db   *sql.DB
	conn *sql.Conn
	run  serverRun
	once sync.Once
	// nobodyPending is set by a lock that failed after its -u marker may have
	// landed while dbp-nobody could not be written back: the lease then stays
	// held until nobody is written (spec 6.4, "tanda tertinggal"), see
	// Driver.closeLeaseAfterFailedLock.
	nobodyPending atomic.Bool
}

// openLease opens the lease session on h's MySQL and takes the lease
// dbp-sewa-<nonce> with GET_LOCK(name, 0); anything but 1 is an error and
// nothing stays open. The session is the agent's own (own_sessions.go): it
// is in the registry from before its first statement until Close, so the
// put-back's kill loop never ends it. It sets wait_timeout to a year; the
// caller pings it every 10 seconds (Ping).
func openLease(ctx context.Context, h Host, nonce string) (*leaseSession, error) {
	name := leaseLockName(nonce)
	if name == "" {
		return nil, errors.New("kunci sewa: nonce tidak sah")
	}
	db, err := h.Open(ctx)
	if err != nil {
		return nil, fmt.Errorf("buka sambungan MySQL untuk sewa: %w", err)
	}
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("buka sesi sewa: %w", err)
	}
	s := &leaseSession{Name: name, db: db, conn: conn}
	fail := func(err error) (*leaseSession, error) {
		s.Close()
		return nil, err
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("SET SESSION wait_timeout = %d", leaseWaitTimeout)); err != nil {
		return fail(fmt.Errorf("SET SESSION wait_timeout: %w", err))
	}
	if err := conn.QueryRowContext(ctx, ownIDQuery).Scan(&s.ConnID, &s.run.uuid, &s.run.boot); err != nil {
		return fail(fmt.Errorf("baca CONNECTION_ID(): %w", err))
	}
	// The registry entry stands before the session sends anything that can
	// queue (the opening later runs on it) and goes at Close.
	ownSessions.add(s.ConnID, s.run)
	taken, err := takeLock(ctx, conn, name)
	if err != nil {
		return fail(fmt.Errorf("GET_LOCK(%s): %w", name, err))
	}
	if !taken {
		return fail(fmt.Errorf("kunci sewa %s sudah dipegang sambungan lain", name))
	}
	return s, nil
}

// Ping is one statement on the session, to keep it from idling out and to
// show it is still alive: the error says it is not.
func (s *leaseSession) Ping(ctx context.Context) error {
	var one int
	return s.conn.QueryRowContext(ctx, "SELECT 1").Scan(&one)
}

// Holds reports whether the lease is still this session's: IS_USED_LOCK of
// its name equals CONNECTION_ID() on its own connection. NULL, an error and
// a closed connection are false.
func (s *leaseSession) Holds(ctx context.Context) (bool, error) {
	return ownsLock(ctx, s.conn, s.Name)
}

// Conn is the pinned connection, for the statements that must run on the
// lease session (the opening, after Holds).
func (s *leaseSession) Conn() *sql.Conn { return s.conn }

// Close releases the lease (best effort: ending the connection frees it
// anyway), takes the session out of the registry and closes the connection
// and the pool. It is safe to call twice.
func (s *leaseSession) Close() {
	s.once.Do(func() {
		releaseLock(s.conn, s.Name)
		if s.ConnID != 0 {
			ownSessions.remove(s.ConnID, s.run)
		}
		if s.conn != nil {
			s.conn.Close()
		}
		if s.db != nil {
			s.db.Close()
		}
	})
}

// The conditions the last check before the opening (spec 6.2 item 8) can
// fail on. They are sentinels for the caller to tell apart; the operator text
// of every one of them is P398f (promote_claim.go), which the spec words for
// all three, so none of them carries wording of its own.
var (
	errClaimLost     = errors.New("klaim terlepas sebelum tulis dibuka")
	errMarkerChanged = errors.New("tanda kunci berubah")
	errFlagsNotOn    = errors.New("kedua bendera read-only master lama tidak lagi ON")
	// errLeaseHeld ends WaitLeaseFree when the budget ran out with the lease
	// still held (or unreadable: not free).
	errLeaseHeld = errors.New("kunci sewa di master lama masih dipegang")
)

// claimReadError is a read on the claim session that failed: the session is
// gone or the old master did not answer. It is never a changed marker or a
// lost claim (P398b, not P398f): the caller cannot say what the old master
// holds now, only that it cannot read it.
type claimReadError struct{ err error }

func (e *claimReadError) Error() string { return e.err.Error() }
func (e *claimReadError) Unwrap() error { return e.err }

// Is makes a dropped session still a lost claim to a caller that only asks
// errors.Is(err, errClaimLost); the opening path asks errors.As first.
func (e *claimReadError) Is(target error) bool { return target == errClaimLost }

// claimHeldError: the claim is held by another session (P398d); Holder is the
// connection id IS_USED_LOCK named, 0 when it could not be read.
type claimHeldError struct{ Holder uint64 }

func (e *claimHeldError) Error() string {
	if e.Holder == 0 {
		return "tanda klaim di master lama dipegang sambungan lain"
	}
	return fmt.Sprintf("tanda klaim di master lama dipegang sambungan id %d", e.Holder)
}

// claimSession is the candidate's one connection to the old master, which
// holds the claim. It is another server's session: the old master's
// registry of own sessions is not this process's, and the claim holds no
// writer lock the put-back's kill set looks at, so it is not registered.
type claimSession struct {
	// ConnID is the session's connection id on the old master.
	ConnID uint64

	db   *sql.DB
	conn *sql.Conn
	once sync.Once
}

// openClaim dials the old master as readPeerMarked does (same login, TLS
// rules and bounds) and takes the claim with GET_LOCK(claim, 0). Held by
// another session: *claimHeldError; any other failure its error. Nothing
// stays open on an error.
func openClaim(ctx context.Context, old proto.PeerCred) (*claimSession, error) {
	conn, db, err := openPeerConn(ctx, old, markedReadTimeout)
	if err != nil {
		return nil, err
	}
	c := &claimSession{db: db, conn: conn}
	if err := conn.QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&c.ConnID); err != nil {
		c.Close()
		return nil, fmt.Errorf("baca CONNECTION_ID(): %s", cutText(err.Error(), maxPeerErr))
	}
	taken, err := takeLock(ctx, conn, claimLockName)
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("GET_LOCK(%s): %s", claimLockName, cutText(err.Error(), maxPeerErr))
	}
	if !taken {
		held := &claimHeldError{}
		if id, ok, _ := lockHolder(ctx, conn, claimLockName); ok {
			held.Holder = id
		}
		c.Close()
		return nil, held
	}
	return c, nil
}

// WaitLeaseFree polls IS_FREE_LOCK(lease) on the claim session every `every`
// until it reads 1 or budget has passed. NULL, 0 and an answer that cannot
// be read as free are "not free"; a statement that fails ends the wait with
// its error (the session is gone). lastHolder is the connection id
// IS_USED_LOCK named at the last poll that found it held (0 when none did).
// The budget bounds the whole wait, statements included; at its end the
// error is errLeaseHeld.
func (c *claimSession) WaitLeaseFree(ctx context.Context, lease string, every, budget time.Duration) (lastHolder uint64, err error) {
	if !leaseNameRe.MatchString(lease) {
		return 0, errBadLockName
	}
	// The budget is a real bound: every statement runs under a context that
	// ends with it, so a slow-answering old master cannot stretch the wait to
	// the connection's own read timeout per statement.
	bctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	out := func(err error) (uint64, error) {
		if ctx.Err() == nil && bctx.Err() != nil {
			return lastHolder, errLeaseHeld
		}
		return lastHolder, err
	}
	for {
		free, err := lockFree(bctx, c.conn, lease)
		if err != nil {
			return out(err)
		}
		if free {
			return lastHolder, nil
		}
		id, held, err := lockHolder(bctx, c.conn, lease)
		if err != nil {
			return out(err)
		}
		if held {
			lastHolder = id
		}
		wait := time.NewTimer(every)
		select {
		case <-bctx.Done():
			wait.Stop()
			return out(bctx.Err())
		case <-wait.C:
		}
	}
}

// FinalRead is the last read before the opening (spec 6.2 item 6), on the
// claim session: IS_FREE_LOCK(lease) as a statement of its own first, then
// the marked read (sign, marker, flags, GTID set, start time, marker again).
// The lease is read free before the marker and the flags, so a flag read ON
// is not older than the lease read free. In the state, LeaseRead says the
// first statement answered; LeaseFree is true only when it answered 1 and, if
// the marker is a -u marker of this lease, the read inside the marked read
// also found the lease free. A marker of another nonce is not free.
func (c *claimSession) FinalRead(ctx context.Context, sign, lease string) (PeerState, error) {
	if !leaseNameRe.MatchString(lease) {
		return PeerState{}, errBadLockName
	}
	free, ferr := lockFree(ctx, c.conn, lease)
	st, err := readMarkedOn(ctx, c.conn, sign)
	if err != nil {
		return PeerState{}, err
	}
	switch {
	case st.MarkerA.Kind == markerLock && st.MarkerA.Lease:
		// readMarkedOn read the lease of the marker's own nonce.
		same := leaseLockName(st.MarkerA.Nonce) == lease
		st.LeaseRead = ferr == nil && st.LeaseRead && same
		st.LeaseFree = ferr == nil && free && st.LeaseFree && same
		if !same {
			// The holder readMarkedOn named belongs to the other nonce's
			// lease, not to the one asked about: it must never be reported
			// as the holder of this one.
			st.LeaseHolder = 0
		}
	default:
		st.LeaseRead = ferr == nil
		st.LeaseFree = ferr == nil && free
		if ferr == nil && !free {
			if id, held, err := lockHolder(ctx, c.conn, lease); err == nil && held {
				st.LeaseHolder = id
			}
		}
	}
	return st, nil
}

// RecheckBeforeOpen is the last check, on the claim session, right before the
// opening statement (the barrier N1, spec 6.2 item 8): the claim is still this
// session's, the marker is still a -u marker for selfUUID with nonce, and both
// flags are ON. The first that fails gives its sentinel (errClaimLost,
// errMarkerChanged, errFlagsNotOn). A read that fails, or a session that is
// gone, is a *claimReadError: it is not a changed marker. NULL for the claim's
// owner is errClaimLost (nobody holds it).
func (c *claimSession) RecheckBeforeOpen(ctx context.Context, nonce, selfUUID string) error {
	uuid := markerUUID(selfUUID)
	if !nonceRe.MatchString(nonce) || !uuidHexRe.MatchString(uuid) {
		return errors.New("pemeriksaan ulang: nonce atau server_uuid tidak sah")
	}
	own, err := ownsLock(ctx, c.conn, claimLockName)
	if err != nil {
		return &claimReadError{fmt.Errorf("%s", cutText(err.Error(), maxPeerErr))}
	}
	if !own {
		return errClaimLost
	}
	st, err := readMarkedOn(ctx, c.conn, "")
	if err != nil {
		return &claimReadError{fmt.Errorf("%s", cutText(err.Error(), maxPeerErr))}
	}
	m, err := st.markerReadableAny()
	switch {
	case errors.Is(err, errMarkerDiffer):
		// Two readings that disagree: the marker moved while it was read.
		return errMarkerChanged
	case errors.Is(err, errMarkerBroken), errors.Is(err, errMarkerMany):
		// Read, and no longer a marker: the one read at the start changed.
		return errMarkerChanged
	case err != nil:
		return &claimReadError{fmt.Errorf("%s", cutText(err.Error(), maxPeerErr))}
	}
	if m.Kind != markerLock || !m.Lease || m.UUID != uuid || m.Nonce != nonce {
		return errMarkerChanged
	}
	if !st.SuperReadOnly || !st.ReadOnly {
		return errFlagsNotOn
	}
	return nil
}

// Close releases the claim (best effort: ending the connection frees it) and
// closes the connection, discarding it so the session settings the marked
// read made go nowhere. Safe to call twice.
func (c *claimSession) Close() {
	c.once.Do(func() {
		if c.conn != nil {
			releaseLock(c.conn, claimLockName)
			discardConn(c.conn)
		}
		if c.db != nil {
			c.db.Close()
		}
	})
}
