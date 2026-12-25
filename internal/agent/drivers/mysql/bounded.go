package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	drv "github.com/go-sql-driver/mysql"
)

// Rule S, the statement half (spec 6.10): every statement that can queue
// behind a MySQL lock (a backup lock, a queued GRANT, the global read lock)
// is sent through boundedExec, which gives it a bound on the server (S1),
// never abandons it when its client gives up (S2) and says what it could
// not confirm (S3). No path sends LockWrites, OpenWrites or a marker
// GRANT/REVOKE outside a lift itself.

// The bounds of rule S1, in seconds on the server (lock_wait_timeout).
const (
	waitMarker        = 10 * time.Second // GRANT/REVOKE of a marker without a lift
	waitMarkerLifted  = 2 * time.Second  // under any lift (used by Task 3c)
	waitLift          = 10 * time.Second // SET GLOBAL super_read_only = OFF (Task 3c); 2 s in quarantine and at rebuild end
	waitPutBack       = 5 * time.Second  // one put-back round (Task 3c)
	waitRelock        = 2 * time.Second  // ensureLocked
	waitLockWrites    = 10 * time.Second
	waitHoldCandidate = 20 * time.Second
	waitOpenWrites    = 10 * time.Second
	waitSetting       = 10 * time.Second // SET GLOBAL clone_*, SET PERSIST_ONLY, configure's SET PERSIST (Task 3c)
	clientMargin      = 5 * time.Second  // client context = wait + clientMargin
)

// killConfirmEvery is how often KILL QUERY and the process list read are
// repeated, killConfirmFor for how long, before KILL of the connection
// itself (S2). Tests shorten them.
var killConfirmEvery, killConfirmFor = time.Second, 15 * time.Second

// boundedLog writes the one line S3 asks for; tests replace it.
var boundedLog = func(msg string, args ...any) { slog.Warn(msg, args...) }

// secretFrom is where a statement starts to carry a password: IDENTIFIED of
// an account statement, SOURCE_PASSWORD of CHANGE REPLICATION SOURCE.
var secretFrom = regexp.MustCompile(`(?i)\s(IDENTIFIED\s|SOURCE_PASSWORD\s*=)`)

// loggedStmt is q as a log line may hold it: cut at the first place that
// carries a password, whatever the password holds.
func loggedStmt(q string) string {
	m := secretFrom.FindStringSubmatchIndex(q)
	if m == nil {
		return q
	}
	word := "IDENTIFIED"
	if !strings.HasPrefix(strings.ToUpper(q[m[2]:]), word) {
		word = "SOURCE_PASSWORD"
	}
	return q[:m[0]] + " " + word + " ..."
}

// errNoAdminSession: no session was available to end a statement with.
var errNoAdminSession = errors.New("no admin session to end the statement with")

// adminSession is a MySQL session of its own that ends other sessions'
// statements (KILL QUERY, KILL) and reads the process list and the flags
// for them. It is opened before the statement it may have to end and kept
// open until the path ends (S2 step 1, Mn6): a spare CONNECTION_ADMIN slot
// above max_connections may be gone by the time it is needed. It is never
// the statement's own connection.
//
// The agent has one, owned by the Driver (killSession), reopened when it
// is lost. The CLI opens one next to its work session (openCLIAdminSession).
type adminSession struct {
	mu     sync.Mutex
	conn   *sql.Conn
	db     *sql.DB // closed with the session when it is owned (CLI, agent)
	reopen func(ctx context.Context) (*sql.Conn, error)
}

// newAdminSession is an admin session on conn (tests; reopen may be nil).
func newAdminSession(conn *sql.Conn, reopen func(ctx context.Context) (*sql.Conn, error)) *adminSession {
	return &adminSession{conn: conn, reopen: reopen}
}

// openWritesClientBound is what a client context that opens a server (two
// statements of waitOpenWrites on the server, each with the client margin)
// needs beyond the time it already allows (S1: the client's bound is longer
// than the server's by the margin).
const openWritesClientBound = 2 * (waitOpenWrites + clientMargin)

// adminOpenTimeout bounds the opening of an admin session.
const adminOpenTimeout = 5 * time.Second

// openCLIAdminSession opens a second session of db next to the CLI's work
// session. db must allow a second connection.
func openCLIAdminSession(ctx context.Context, db *sql.DB) (*adminSession, error) {
	octx, cancel := context.WithTimeout(ctx, adminOpenTimeout)
	defer cancel()
	conn, err := db.Conn(octx)
	if err != nil {
		return nil, fmt.Errorf("buka sesi admin MySQL: %w", err)
	}
	return &adminSession{conn: conn, reopen: func(ctx context.Context) (*sql.Conn, error) { return db.Conn(ctx) }}, nil
}

// Close ends the session (and its pool when the session owns it).
func (a *adminSession) Close() {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.conn != nil {
		a.conn.Close()
		a.conn = nil
	}
	if a.db != nil {
		a.db.Close()
		a.db = nil
	}
}

// run calls f on the session's connection. A connection that is lost (an
// error that is not an answer of the server) is replaced once, when the
// session can reopen, and f is called again.
func (a *adminSession) run(ctx context.Context, f func(*sql.Conn) error) error {
	if a == nil {
		return errNoAdminSession
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for attempt := 0; ; attempt++ {
		if a.conn == nil {
			if a.reopen == nil {
				return errNoAdminSession
			}
			rctx, cancel := context.WithTimeout(ctx, adminOpenTimeout)
			c, err := a.reopen(rctx)
			cancel()
			if err != nil {
				return fmt.Errorf("sesi admin tidak bisa dibuka lagi: %w", err)
			}
			a.conn = c
		}
		err := f(a.conn)
		if err == nil || answered(err) || attempt > 0 || ctx.Err() != nil {
			return err
		}
		// Lost: drop it and try a fresh one once.
		a.conn.Close()
		a.conn = nil
	}
}

// exec sends q on the session.
func (a *adminSession) exec(ctx context.Context, q string) error {
	return a.run(ctx, func(c *sql.Conn) error { _, err := c.ExecContext(ctx, q); return err })
}

// queryRow runs a one-row query on the session.
func (a *adminSession) queryRow(ctx context.Context, q string, args []any, dest ...any) error {
	return a.run(ctx, func(c *sql.Conn) error { return c.QueryRowContext(ctx, q, args...).Scan(dest...) })
}

// answered reports whether err is an answer of the server (an error packet).
func answered(err error) bool {
	_, ok := errors.AsType[*drv.MySQLError](err)
	return ok
}

// killSession is the admin session the Driver keeps for rule S2 (the
// guard's session): opened on first use and reopened when it is lost. The
// session is another connection than any statement's.
func (d *Driver) killSession(ctx context.Context) (*adminSession, error) {
	h, err := d.host()
	if err != nil {
		return nil, err
	}
	d.adminMu.Lock()
	defer d.adminMu.Unlock()
	if a := d.adminSess; a != nil && d.adminHost == h {
		pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := a.run(pctx, func(c *sql.Conn) error { return c.PingContext(pctx) })
		cancel()
		if err == nil {
			return a, nil
		}
	}
	d.adminSess.Close()
	d.adminSess, d.adminHost = nil, nil
	octx, cancel := context.WithTimeout(ctx, adminOpenTimeout)
	defer cancel()
	db, err := h.Open(octx)
	if err != nil {
		return nil, fmt.Errorf("buka sesi admin MySQL: %w", err)
	}
	conn, err := db.Conn(octx)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("buka sesi admin MySQL: %w", err)
	}
	a := &adminSession{conn: conn, db: db, reopen: func(ctx context.Context) (*sql.Conn, error) { return db.Conn(ctx) }}
	d.adminSess, d.adminHost = a, h
	return a, nil
}

// adminOrNil is killSession for a path that goes on without one: a
// session that cannot be opened is logged, and the statement keeps its
// bound on the server (S1) but cannot be ended from here (S3).
func (d *Driver) adminOrNil(ctx context.Context) *adminSession {
	a, err := d.killSession(ctx)
	if err != nil {
		d.warn("admin session for ending a statement not opened; the statement is bounded on the server only", "err", err)
		return nil
	}
	return a
}

// stoppedError is the error of a statement whose client gave up: its text
// is the cause's, followed by the failure of the re-read when there was one
// (S6); only the cause is in its chain, so a failed re-read never makes the
// outcome look like an answer of the server. Unconfirmed is true when the
// statement could not be confirmed stopped (S3).
type stoppedError struct {
	err         error
	reread      error
	unconfirmed bool
}

func (e *stoppedError) Error() string {
	if e.reread != nil {
		return e.err.Error() + "; " + e.reread.Error()
	}
	return e.err.Error()
}
func (e *stoppedError) Unwrap() error { return e.err }

// threadStopped reads the process list for id: stopped is true when the
// thread is gone or idle (Sleep).
func (a *adminSession) threadStopped(ctx context.Context, id uint64) (stopped bool, err error) {
	var cmd string
	err = a.queryRow(ctx, "SELECT COMMAND FROM information_schema.PROCESSLIST WHERE ID = ?", []any{id}, &cmd)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return strings.EqualFold(cmd, "Sleep"), nil
}

// killed sends kill (KILL QUERY <id> or KILL <id>): a thread MySQL does not
// have any more (1094) is what it is after.
func (a *adminSession) killed(ctx context.Context, kill string) error {
	err := a.exec(ctx, kill)
	if me, ok := errors.AsType[*drv.MySQLError](err); ok && me.Number == errUnknownThread {
		return nil
	}
	return err
}

// stop ends the statement of connection id and confirms it (S2): KILL
// QUERY and the process list read, repeated every killConfirmEvery for at
// most killConfirmFor; then KILL of the connection and its absence. The
// last failure is returned with confirmed false.
func (a *adminSession) stop(ctx context.Context, id uint64) (confirmed bool, err error) {
	if a == nil {
		return false, errNoAdminSession
	}
	idText := strconv.FormatUint(id, 10)
	deadline := time.Now().Add(killConfirmFor)
	for {
		kerr := a.killed(ctx, "KILL QUERY "+idText)
		stopped, cerr := a.threadStopped(ctx, id)
		if cerr == nil && stopped {
			return true, nil
		}
		if kerr != nil {
			err = kerr
		}
		if cerr != nil {
			err = cerr
		}
		if kerr != nil && cerr != nil && !answered(kerr) && !answered(cerr) {
			// The session is lost for both: nothing more can be done with it.
			break
		}
		if !time.Now().Before(deadline) {
			break
		}
		select {
		case <-time.After(killConfirmEvery):
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	if kerr := a.killed(ctx, "KILL "+idText); kerr != nil {
		err = kerr
	}
	step := max(killConfirmEvery/10, time.Millisecond)
	end := time.Now().Add(killConfirmEvery)
	for {
		cerr := a.threadGone(ctx, id)
		if cerr == nil {
			return true, nil
		}
		err = cerr
		if !time.Now().Before(end) {
			return false, err
		}
		select {
		case <-time.After(step):
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
}

// threadGone is nil when the process list has no row for id.
func (a *adminSession) threadGone(ctx context.Context, id uint64) error {
	var cmd string
	err := a.queryRow(ctx, "SELECT COMMAND FROM information_schema.PROCESSLIST WHERE ID = ?", []any{id}, &cmd)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("connection %d is still in the process list after KILL (%s)", id, cmd)
}

// boundedExec sends q on conn with a bound on the server and never
// abandons it (spec 6.10, S1 to S3):
//
//  1. SET SESSION lock_wait_timeout = wait on conn, and CONNECTION_ID()
//     read, both before the statement;
//  2. the statement with a client context of wait + clientMargin, so the
//     server ends it first;
//  3. when the client gives up (the context ends, the connection is lost;
//     not when the server answers, an error packet ends the statement):
//     KILL QUERY on admin, confirmed through the process list (gone or
//     Sleep) every killConfirmEvery for at most killConfirmFor, then KILL
//     of the connection and its absence (S2). Still unconfirmed: the
//     failure as it was, and one log line (S3);
//  4. settle re-reads the real state; done counts the statement as having
//     succeeded (S2, Mn2).
//
// It returns only after all of this, so a caller that releases a flock,
// promoteMu or the lift lock does so only once the statement is confirmed
// stopped. The error of a statement whose client gave up keeps the text
// of its cause. settle may be nil. admin may be nil: the statement then
// has its bound on the server only (S3).
func boundedExec(ctx context.Context, conn *sql.Conn, admin *adminSession, q string, wait time.Duration,
	settle func(ctx context.Context) (done bool, err error)) error {
	return boundedExecOn(ctx, conn, conn, admin, q, wait, settle)
}

// boundedExecOn is boundedExec sending the statement itself through ex (the
// lock and unlock paths' flagExec seam); conn is the session it runs on.
func boundedExecOn(ctx context.Context, ex execer, conn *sql.Conn, admin *adminSession, q string, wait time.Duration,
	settle func(ctx context.Context) (done bool, err error)) error {
	_, err := boundedExecKeep(ctx, ex, conn, admin, q, wait, settle, false)
	return err
}

// boundedExecKeep is boundedExecOn; with keep, a statement that succeeded
// leaves its session in the own-session registry until release is called
// (the lift's own session, which the job's statements run on).
func boundedExecKeep(ctx context.Context, ex execer, conn *sql.Conn, admin *adminSession, q string, wait time.Duration,
	settle func(ctx context.Context) (done bool, err error), keep bool) (release func(), err error) {
	secs := int((wait + time.Second - 1) / time.Second)
	if _, err := conn.ExecContext(ctx, "SET SESSION lock_wait_timeout = "+strconv.Itoa(secs)); err != nil {
		return nil, fmt.Errorf("SET SESSION lock_wait_timeout: %w", err)
	}
	var id uint64
	var run serverRun
	if err := conn.QueryRowContext(ctx, ownIDQuery).Scan(&id, &run.uuid, &run.boot); err != nil {
		return nil, fmt.Errorf("baca CONNECTION_ID(): %w", err)
	}
	// The agent's own statement is never in a put-back's kill set (S5): it
	// is in the registry before it is sent.
	ownSessions.add(id, run)
	kept := false
	defer func() {
		if !kept {
			ownSessions.remove(id, run)
		}
	}()
	sctx, cancel := context.WithTimeout(ctx, wait+clientMargin)
	_, err = ex.ExecContext(sctx, q)
	cancel()
	keepIt := func() func() {
		if !keep {
			return nil
		}
		kept = true
		var once sync.Once
		return func() { once.Do(func() { ownSessions.remove(id, run) }) }
	}
	if err == nil {
		return keepIt(), nil
	}
	if answered(err) {
		// An answer: the statement has ended.
		return nil, err
	}

	// The client gave up. The statement may still be queued on the server:
	// it is ended and confirmed before anything is reported or released.
	kctx, kcancel := context.WithTimeout(context.WithoutCancel(ctx), killConfirmFor+killConfirmEvery+3*adminOpenTimeout+time.Minute)
	defer kcancel()
	confirmed, kerr := admin.stop(kctx, id)
	var serr error
	if settle != nil {
		sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), adminOpenTimeout+10*time.Second)
		var done bool
		done, serr = settle(sctx)
		scancel()
		if serr == nil && done {
			// It landed just before the KILL (or by itself): it counts,
			// but only once its thread is confirmed stopped; otherwise it
			// is reported as a failure (S3) and the caller re-reads.
			if confirmed {
				return keepIt(), nil
			}
			boundedLog("statement read as done but its thread was not confirmed stopped; reported as failed", "statement", loggedStmt(q), "connection", id, "kill_error", kerr)
			return nil, &stoppedError{err: err, unconfirmed: true}
		}
	}
	if !confirmed {
		boundedLog("statement not confirmed stopped; it ends on the server at its lock_wait_timeout", "statement", loggedStmt(q), "connection", id,
			"wait_seconds", secs, "kill_error", kerr, "reread_error", serr)
	}
	if errors.Is(serr, errNoAdminSession) {
		serr = nil
	}
	return nil, &stoppedError{err: err, reread: serr, unconfirmed: !confirmed}
}

// flagSettle reads, on the admin session, whether the flag name (read_only
// or super_read_only) is now at on at runtime and in the persisted set: the
// state a SET PERSIST of it leaves.
func flagSettle(admin *adminSession, name string, on bool) func(ctx context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		var runtime int
		var persisted string
		q := "SELECT @@global." + name + ", IFNULL((SELECT VARIABLE_VALUE FROM performance_schema.persisted_variables WHERE VARIABLE_NAME = '" +
			name + "'), '')"
		if err := admin.queryRow(ctx, q, nil, &runtime, &persisted); err != nil {
			return false, fmt.Errorf("baca %s: %w", name, err)
		}
		want := "OFF"
		if on {
			want = "ON"
		}
		return (runtime == 1) == on && strings.EqualFold(persisted, want), nil
	}
}

// holderAccount is "user@host" of connection id, from the process list (the
// host without its port); sql.ErrNoRows when the connection is gone.
func holderAccount(ctx context.Context, q rowQuerier, id uint64) (string, error) {
	var user, host string
	if err := q.QueryRowContext(ctx, "SELECT USER, HOST FROM information_schema.PROCESSLIST WHERE ID = ?", id).Scan(&user, &host); err != nil {
		return "", err
	}
	if i := strings.LastIndexByte(host, ':'); i > 0 {
		if _, err := strconv.Atoi(host[i+1:]); err == nil {
			host = host[:i]
		}
	}
	return user + "@" + host, nil
}

// BackupLockHolder is the session that holds the MySQL backup lock
// (LOCK INSTANCE FOR BACKUP), from performance_schema.metadata_locks
// (OBJECT_TYPE = 'BACKUP LOCK', LOCK_STATUS = 'GRANTED', not the
// INTENTION_EXCLUSIVE a DDL takes, as the put-back's blocker query) joined to
// threads.PROCESSLIST_ID; ok is false when none holds it. An error means
// it could not be read (performance_schema off, no privilege, a lost
// connection): callers go on with the S1 and S2 bounds only (S4: the exit
// may never depend on this). With the holder found and its account not
// readable, id and ok are set and err says why.
func BackupLockHolder(ctx context.Context, q rowQuerier) (id uint64, account string, ok bool, err error) {
	err = q.QueryRowContext(ctx, `SELECT t.PROCESSLIST_ID FROM performance_schema.metadata_locks l
		JOIN performance_schema.threads t ON t.THREAD_ID = l.OWNER_THREAD_ID
		WHERE l.OBJECT_TYPE = 'BACKUP LOCK' AND l.LOCK_STATUS = 'GRANTED' AND l.LOCK_TYPE <> 'INTENTION_EXCLUSIVE'
		AND t.PROCESSLIST_ID IS NOT NULL
		ORDER BY t.PROCESSLIST_ID LIMIT 1`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", false, nil
	}
	if err != nil {
		return 0, "", false, fmt.Errorf("baca pemegang kunci backup: %w", err)
	}
	account, err = holderAccount(ctx, q, id)
	if err != nil {
		return id, "", true, fmt.Errorf("baca akun pemegang kunci backup: %w", err)
	}
	return id, account, true, nil
}

// CLILockWrites is LockWrites for the CLI (spec 6.10: the CLI opens a second
// session next to its work session): on a session of db of its own, ended by
// a second session of db when its client gives up, with the 10 s bound.
func CLILockWrites(ctx context.Context, db *sql.DB) (locked bool, err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return false, fmt.Errorf("buka sambungan MySQL: %w", err)
	}
	defer discardConn(conn)
	admin := dbAdminOrNil(ctx, db)
	defer admin.Close()
	return LockWrites(ctx, conn, admin, waitLockWrites)
}

// CLIOpenWrites is OpenWrites for the CLI on a session of db, with the same
// second session and the 10 s bound.
func CLIOpenWrites(ctx context.Context, db *sql.DB) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("buka sambungan MySQL: %w", err)
	}
	defer discardConn(conn)
	admin := dbAdminOrNil(ctx, db)
	defer admin.Close()
	return OpenWrites(ctx, conn, admin, waitOpenWrites)
}

// dbAdminOrNil is openCLIAdminSession for a path that has a pool and goes on
// without a session when it cannot open one (S3): a failure is logged.
func dbAdminOrNil(ctx context.Context, db *sql.DB) *adminSession {
	if st := db.Stats(); st.MaxOpenConnections > 0 && st.InUse >= st.MaxOpenConnections {
		boundedLog("admin session for ending a statement not opened: the pool has no connection to spare; the statement is bounded on the server only")
		return nil
	}
	a, err := openCLIAdminSession(ctx, db)
	if err != nil {
		boundedLog("admin session for ending a statement not opened; the statement is bounded on the server only", "err", err)
		return nil
	}
	return a
}

// lockWritesOn is LockWrites on a session of db of its own (discarded
// afterwards, so no session variable returns to the pool), ended through the
// guard's admin session when its client gives up.
func (d *Driver) lockWritesOn(ctx context.Context, db *sql.DB, wait time.Duration) (locked bool, err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return false, fmt.Errorf("buka sambungan MySQL: %w", err)
	}
	defer discardConn(conn)
	return LockWrites(ctx, conn, d.adminOrNil(ctx), wait)
}

// relockWritesOn is lockWritesOn for a guard's put-back (ensureLocked): in
// the S5 order, the waiters ahead of the lock statement killed every 100 ms
// while it waits (spec 6.10 S5: "Penjaga ... juga memasang ulang di setiap
// putarannya"). The agent's own sessions are never killed.
func (d *Driver) relockWritesOn(ctx context.Context, db *sql.DB, wait time.Duration) (locked bool, err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return false, fmt.Errorf("buka sambungan MySQL: %w", err)
	}
	defer discardConn(conn)
	env := d.liftEnv(ctx, d.drvPlace(ctx))
	withWriterKills(ctx, env, &killedSet{ids: map[uint64]bool{}}, func() error {
		locked, err = LockWrites(ctx, conn, env.admin, wait)
		return nil
	})
	if err == nil {
		d.sawOnOn()
	}
	return locked, err
}

// relockS5 sends stmts on conn, each through boundedExec with wait, in the
// S5 order (the quarantine guard's put-back): the waiters ahead of it are
// killed every 100 ms while it waits.
func (d *Driver) relockS5(ctx context.Context, conn *sql.Conn, stmts []string, wait time.Duration) error {
	env := d.liftEnv(ctx, d.drvPlace(ctx))
	return withWriterKills(ctx, env, &killedSet{ids: map[uint64]bool{}}, func() error {
		for _, q := range stmts {
			name := strings.TrimSuffix(strings.TrimPrefix(q, "SET PERSIST "), " = ON")
			if err := boundedExec(ctx, conn, env.admin, q, wait, flagSettle(env.admin, name, true)); err != nil {
				return fmt.Errorf("karantina (%s): %w", q, err)
			}
		}
		d.sawOnOn()
		return nil
	})
}

// hostAdminOrNil opens an admin session on a pool of its own from h, for a
// holder that has no pool (the CLI's unlock sign). A failure is logged and
// the path goes on without one (S3).
func hostAdminOrNil(ctx context.Context, h Host) *adminSession {
	octx, cancel := context.WithTimeout(ctx, adminOpenTimeout)
	defer cancel()
	db, err := h.Open(octx)
	if err != nil {
		boundedLog("admin session for ending a statement not opened; the statement is bounded on the server only", "err", err)
		return nil
	}
	a, err := openCLIAdminSession(octx, db)
	if err != nil {
		db.Close()
		boundedLog("admin session for ending a statement not opened; the statement is bounded on the server only", "err", err)
		return nil
	}
	a.db = db
	return a
}

// boundedDBExec is boundedExec of q on a session of db of its own
// (discarded afterwards), ended through an admin session of db when its
// client gives up: for settings that can queue behind a MySQL lock (SET
// GLOBAL clone_*, SET PERSIST_ONLY, configure's SET PERSIST).
func boundedDBExec(ctx context.Context, db *sql.DB, q string, wait time.Duration) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("buka sambungan MySQL: %w", err)
	}
	defer discardConn(conn)
	admin := dbAdminOrNil(ctx, db)
	defer admin.Close()
	return boundedExec(ctx, conn, admin, q, wait, nil)
}

// endLeftLockStatements ends, before a deliberate opening, the quarantine
// lock statement an agent left queued (leaveLockQueued), found by the
// connection id it recorded in the leftLocks registry for this run of the
// server (never by a client-settable mark, R231), and only while that
// connection still runs one of the quarantine's flag statements. It ends
// it through admin (KILL QUERY, confirmed gone; on conn when there is no
// admin session). What it cannot read or end is logged: the opening goes
// on, and a statement that lands after it is the safe direction (S3) the
// guard or the operator sees.
func endLeftLockStatements(ctx context.Context, conn *sql.Conn, admin *adminSession) {
	endRegistered(ctx, conn, admin, leftLocks, "quarantine lock statement left queued", lockROStmt, lockSuperStmt)
}

// endQueuedPutBacks ends, around a deliberate opening, a lift's put-back of
// super_read_only that still waits on the server: it would land after the
// opening and lock the server again. It is found in the own-session registry
// (this process's and the other's), as endLeftLockStatements finds its own.
// ended is true when one was found running.
func endQueuedPutBacks(ctx context.Context, conn *sql.Conn, admin *adminSession) (ended bool) {
	return endRegistered(ctx, conn, admin, ownSessions, "queued put-back of super_read_only", putBackStatements...)
}

// endRegistered ends the sessions of reg that run one of stmts on this run
// of the server; found is true when there was one.
func endRegistered(ctx context.Context, conn *sql.Conn, admin *adminSession, reg *ownRegistry, what string, stmts ...string) (found bool) {
	addRegistryDir(filepath.Dir(DefaultLiftLock)) // a CLI that took no lift lock yet
	entries := reg.snapshot()
	if len(entries) == 0 {
		return false
	}
	var run serverRun
	if err := conn.QueryRowContext(ctx, "SELECT "+serverRunCols).Scan(&run.uuid, &run.boot); err != nil {
		boundedLog(what+": not readable at an opening", "err", err)
		return false
	}
	for e := range entries {
		if !e.run.same(run) {
			continue
		}
		var info sql.NullString
		err := conn.QueryRowContext(ctx, "SELECT INFO FROM information_schema.PROCESSLIST WHERE ID = ?", e.id).Scan(&info)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && !slices.Contains(stmts, info.String)) {
			continue // gone, or between its statements
		}
		if err != nil {
			boundedLog(what+": not readable at an opening", "connection", e.id, "err", err)
			continue
		}
		found = true
		var kerr error
		if admin != nil {
			var confirmed bool
			confirmed, kerr = admin.stop(ctx, e.id)
			if kerr == nil && !confirmed {
				kerr = errors.New("not confirmed stopped")
			}
		} else {
			_, kerr = conn.ExecContext(ctx, "KILL QUERY "+strconv.FormatUint(e.id, 10))
		}
		boundedLog(what+": ended at an opening", "connection", e.id, "err", kerr)
	}
	return found
}
