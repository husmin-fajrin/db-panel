package mysql

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Rule S, the lift half (spec 6.10): every lift of super_read_only, in the
// agent and the CLI, goes through liftedWrite, in a fixed order:
//
//  1. admin session; the lift lock;
//  2. both flags read; not ON/ON: no put-back, steps 6 and 7 skipped;
//  3. for a marker: a backup lock seen means no lift, an error naming its
//     holder (S4);
//  4. the lift through boundedExec (waitLift; 2 s where the candidate is
//     already master);
//  5. the work's statements (a marker through boundedExec, waitMarkerLifted);
//  6. the put-back sent first on a session of its own (lock_wait_timeout 5,
//     not awaited), then every 100 ms KILL QUERY of the kill set (S5);
//  7. the flags read; not 1 1: P425 (P425a where the candidate is already
//     master, with the escalation P427 there), the lift lock kept, 6 and 7
//     again;
//  8. every error joined into the result (S6).
//
// The long jobs (a load, a clone) hold the lift across their whole work, so
// liftedWriteHold gives the work the hold itself; liftedWrite gives it the
// lift's session.

type liftKind string

const (
	liftMarker    liftKind = "marker"
	liftLoad      liftKind = "load"
	liftClone     liftKind = "clone"
	liftDropDB    liftKind = "dropdb"
	liftAccount   liftKind = "account"
	liftConfigure liftKind = "configure"
	liftRootCLI   liftKind = "root"
)

// liftPlace is where a lift happens: the latter two are servers whose
// candidate is already master (2 s lift, P425a, escalation P427).
type liftPlace int

const (
	placeOrdinary liftPlace = iota
	placeQuarantine
	placeRebuildEnd
)

// candidateMaster reports whether the place is a server whose candidate is
// already master.
func (p liftPlace) candidateMaster() bool { return p != placeOrdinary }

// Mn-2 and P426.
const (
	rebuildNobodyEvery, rebuildNobodyFor = 30 * time.Second, 10 * time.Minute
	cliPutBackFor                        = 60 * time.Second
)

// killEvery is the kill loop's period (S5 step 2).
const killEvery = 100 * time.Millisecond

// Seams: tests shorten them. maxPutBackRounds 0 means no bound.
var (
	rebuildNobodyEveryV = rebuildNobodyEvery
	rebuildNobodyForV   = rebuildNobodyFor
	cliPutBackForV      = cliPutBackFor
	putBackRoundEvery   = waitPutBack
	maxPutBackRounds    = 0
	waitPutBackV        = waitPutBack
)

// liftWait is the bound of the lift statement at place (S1).
func liftWait(place liftPlace) time.Duration {
	if place.candidateMaster() {
		return 2 * time.Second
	}
	return waitLift
}

// liftEnv is what one lift needs beside its statements.
type liftEnv struct {
	gate  *liftGate // nil: the caller holds the lift lock itself (the CLI's runLifted)
	db    *sql.DB   // the lift's session (unless conn) and the put-back's
	conn  *sql.Conn // the lift's session when the caller has one (the CLI's root session)
	admin *adminSession
	place liftPlace
	logf  func(level, format string, args ...any)
	// report is the status line: P425/P425a while not 1 1, "" once back.
	report func(pending string)
	// escalated is the status line of the last P427.
	escalated func(text string)
	// background (the agent, Mn-4): after the first failed round the
	// caller is answered with P425/P425a and the rounds go on, the lift
	// lock held.
	background bool
	// cli: the rounds go on for at most cliPutBackFor, then P426.
	cli            bool
	lockFileStands func() bool
	closeAdmin     bool // admin was opened for this lift
	// adminLazy: admin is opened from db once the lift's own session is
	// open (withAdmin), so that a pool of one connection gives it to the
	// lift and runs the statements bounded on the server only.
	adminLazy bool
	// skipWhenOn: a lift's end sends no put-back to a server already at 1 1.
	skipWhenOn bool
	// openDB (the agent's): a pool of its own for each background round,
	// since the caller's db is closed once the caller is answered (Mn-4).
	openDB func(ctx context.Context) (*sql.DB, error)
	// openedSince judges a server whose read_only reads OFF at a put-back
	// round (see openedJudge); nil: such a server is made read-only again.
	openedSince openedJudge
}

// openedJudge judges a server found with read_only OFF when a lift's
// put-back is due. A lift never turns read_only OFF, so somebody opened the
// server since. stop is true unless the server is quarantined: nothing is
// sent, and where the server must be read-only (a promote lock, a note) the
// guard locks it itself. clear is true when nothing asks for a read-only
// server any more, so the put-back record goes too. An error: the role
// cannot be read; nothing is sent, the record stays, and it is asked again.
type openedJudge func() (stop, clear bool, err error)

// openedJudgeOf is the openedJudge on the pin files p.
func openedJudgeOf(p *Pins) openedJudge {
	return func() (stop, clear bool, err error) {
		role, err := p.roleErr()
		if err != nil {
			return false, false, err
		}
		if role == roleQuarantined {
			return false, false, nil
		}
		_, locked, lerr := p.ReadLock()
		_, armed, _, noted := p.ReadCandidateEvidence()
		return true, lerr == nil && !locked && !armed && !noted, nil
	}
}

// withAdmin opens the lazy admin session of e.
func (e liftEnv) withAdmin(ctx context.Context) liftEnv {
	if e.adminLazy && e.admin == nil && e.db != nil {
		e.admin = dbAdminOrNil(ctx, e.db)
		e.adminLazy = false
	}
	return e
}

func (e liftEnv) log(level, format string, args ...any) {
	if e.logf != nil {
		e.logf(level, format, args...)
	}
}

func (e liftEnv) reportPending(text string) {
	if e.report != nil {
		e.report(text)
	}
}

// liftHooks connect a Driver's gate to the Driver: its admin session, its
// place, its status.
type liftHooks struct{ d *Driver }

// liftPlaceKey carries a place a caller sets (the end of a rebuild).
type liftPlaceKey struct{}

// withLiftPlace marks ctx's lifts as happening at place.
func withLiftPlace(ctx context.Context, place liftPlace) context.Context {
	return context.WithValue(ctx, liftPlaceKey{}, place)
}

// ctxPlace is the place ctx carries.
func ctxPlace(ctx context.Context) (liftPlace, bool) {
	p, ok := ctx.Value(liftPlaceKey{}).(liftPlace)
	return p, ok
}

// liftEnv is the Driver's environment for a lift at place: its admin
// session, its status lines, the rounds in the background (Mn-4).
func (d *Driver) liftEnv(ctx context.Context, place liftPlace) liftEnv {
	var judge openedJudge
	if d.pins != nil && place != placeRebuildEnd {
		judge = openedJudgeOf(d.pins)
	}
	return liftEnv{
		openedSince: judge,
		gate:        d.liftGate(),
		admin:       d.adminOrNil(ctx),
		place:       place,
		logf:        d.markLogf,
		report:      d.setPutBackPending,
		escalated:   d.setLiftEscalated,
		background:  true,
		openDB: func(ctx context.Context) (*sql.DB, error) {
			h, err := d.host()
			if err != nil {
				return nil, err
			}
			octx, cancel := context.WithTimeout(ctx, 2*adminOpenTimeout)
			defer cancel()
			return openAdmin(octx, h)
		},
	}
}

// drvPlace is the place of a lift on this Driver's server: quarantined,
// unless the caller said otherwise.
func (d *Driver) drvPlace(ctx context.Context) liftPlace {
	if p, ok := ctxPlace(ctx); ok {
		return p
	}
	if d.pins != nil && d.pins.Role() == roleQuarantined {
		return placeQuarantine
	}
	return placeOrdinary
}

// cliLiftEnv is the environment of a lift without a Driver (root's CLI, and
// the package's standalone DumpFrom/CloneFrom): an admin session of db's own,
// the rounds bounded by cliPutBackFor (P426).
func cliLiftEnv(ctx context.Context, g *liftGate, db *sql.DB, logf func(level, format string, args ...any)) liftEnv {
	place := placeOrdinary
	if p, ok := ctxPlace(ctx); ok {
		place = p
	}
	return liftEnv{gate: g, db: db, adminLazy: true, closeAdmin: true, place: place, logf: logf, cli: true,
		lockFileStands: g.cliStands, openedSince: g.cliOpened}
}

// envFor is the environment of a lift through g on db: the Driver's when g
// is a Driver's gate, else the CLI's.
func (g *liftGate) envFor(ctx context.Context, db *sql.DB, logf func(level, format string, args ...any)) liftEnv {
	if g.hooks == nil {
		return cliLiftEnv(ctx, g, db, logf)
	}
	d := g.hooks.d
	env := d.liftEnv(ctx, d.drvPlace(ctx))
	env.db = db
	if logf != nil {
		env.logf = logf
	}
	return env
}

// backupHeldError is S4: a marker was not written because a backup lock is
// visible; nothing was lifted.
type backupHeldError struct {
	ID      uint64
	Account string
	// liftOpen: other work holds a lift (super_read_only is off, not by
	// this write).
	liftOpen bool
}

func (e *backupHeldError) Error() string {
	if e.liftOpen {
		return fmt.Sprintf(textMarkerBackupHeldLiftedFmt, strconv.FormatUint(e.ID, 10), e.Account)
	}
	return fmt.Sprintf(textMarkerBackupHeldFmt, strconv.FormatUint(e.ID, 10), e.Account)
}

// putBackPendingError is the answer of a lift whose put-back has not landed
// (P425, P425a, P426): its text is the operator's.
type putBackPendingError struct {
	text  string
	cause error // the last round's put-back statement error, if any
}

func (e *putBackPendingError) Error() string { return e.text }

func (e *putBackPendingError) Unwrap() error { return e.cause }

// liftedWrite runs stmts on the lift's session under a lift of
// super_read_only, in the order of spec 6.10 (steps 1-8).
func liftedWrite(ctx context.Context, env liftEnv, kind liftKind, stmts func(ctx context.Context, c *sql.Conn) error) error {
	return liftedWriteHold(ctx, env, kind, func(ctx context.Context, h *liftHold) error { return stmts(ctx, h.conn) })
}

// liftedWriteHold is liftedWrite for a job that needs the hold (a load's
// trailer, a clone that abandons the lift past its data phase).
func liftedWriteHold(ctx context.Context, env liftEnv, kind liftKind, work func(ctx context.Context, h *liftHold) error) (err error) {
	g := env.gate
	if g == nil {
		g = &liftGate{} // the caller holds the lift lock (the CLI's runLifted)
	}
	h, err := g.beginEnv(ctx, env, kind)
	if err != nil {
		return err
	}
	defer func() {
		if eerr := h.end(); eerr != nil {
			err = errors.Join(err, eerr)
		}
	}()
	return work(ctx, h)
}

// liftedHook, when set (tests), runs right after a lift landed, before the
// work: what a session arriving in the lift window does.
var liftedHook func(kind liftKind)

// escalatedHook, when set (tests), runs after a P427 kill, before the next
// round's put-back is sent.
var escalatedHook func()

// SetCLIPutBackFor sets how long the CLI's put-back rounds go on before
// P426 and returns what undoes it. It is for tests of other packages (the
// root CLI's); nothing sets it in the agent or the CLI.
func SetCLIPutBackFor(d time.Duration) (restore func()) {
	old := cliPutBackForV
	cliPutBackForV = d
	return func() { cliPutBackForV = old }
}

// SetLiftedHook sets the function called right after a lift landed, with
// the lift's kind, and returns what undoes it. It is for tests, including
// those of other packages that drive a real agent in process (the panel's
// end-to-end tests); nothing sets it in the agent, so it does nothing in a
// running agent.
func SetLiftedHook(f func(kind string)) (restore func()) {
	old := liftedHook
	if f == nil {
		liftedHook = nil
	} else {
		liftedHook = func(k liftKind) { f(string(k)) }
	}
	return func() { liftedHook = old }
}

// backupHolderRead is S4's read of the backup lock holder; tests replace it.
var backupHolderRead = BackupLockHolder

// beginEnv is steps 1 to 4 for one opener.
func (g *liftGate) beginEnv(ctx context.Context, env liftEnv, kind liftKind) (h *liftHold, err error) {
	closeAdmin := func() {
		if env.closeAdmin {
			env.admin.Close()
		}
	}
	conn, owned := env.conn, false
	if conn == nil {
		if conn, err = env.db.Conn(ctx); err != nil {
			closeAdmin()
			return nil, fmt.Errorf("buka sambungan MySQL: %w", err)
		}
		owned = true
		if _, err := conn.ExecContext(ctx, "SET SESSION wait_timeout = "+strconv.Itoa(liftSessionWaitTimeout)); err != nil {
			conn.Close()
			closeAdmin()
			return nil, fmt.Errorf("SET SESSION wait_timeout: %w", err)
		}
	}
	env = env.withAdmin(ctx)
	fail := func(err error) (*liftHold, error) {
		if owned {
			conn.Close()
		}
		closeAdmin()
		return nil, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.putting {
		return fail(g.pendingErr())
	}
	first := g.holders == 0
	if first {
		if env.gate != nil {
			f, err := g.acquire(ctx)
			if err != nil {
				return fail(err)
			}
			g.lock = f
		}
		var ro, sro bool
		if err := conn.QueryRowContext(ctx, "SELECT @@GLOBAL.read_only, @@GLOBAL.super_read_only").Scan(&ro, &sro); err != nil {
			g.closeLock()
			return fail(fmt.Errorf("baca read_only/super_read_only: %w", err))
		}
		g.superOn = NoWrites(ro, sro)
		if !g.superOn && env.gate != nil && ro && !sro {
			// M1: a put-back recorded in the lift lock file (Mn-3) that
			// the start resume did not do: this lift is the one to do it,
			// rather than erase the record at its end.
			if rec, rerr := readPutBackPending(g.path); rerr != nil || rec != nil {
				env.log("warn", "a put-back of super_read_only recorded in the lift lock file was never done (%+v, %v); this lift puts it back at its end",
					rec, rerr)
				g.superOn = true
			}
		}
	}
	release := func() {
		if first {
			g.closeLock()
			g.superOn = false
		}
	}
	// S4: a marker write that a visible backup lock would make wait is
	// never lifted for. An unreadable performance_schema goes on (S1, S2).
	if kind == liftMarker {
		id, account, held, herr := backupHolderRead(ctx, conn)
		if held {
			release()
			return fail(&backupHeldError{ID: id, Account: account, liftOpen: !first && g.superOn})
		}
		if herr != nil {
			env.log("warn", "backup lock holder not readable before a lift for a marker; going on with the statement bounds only: %v", herr)
		}
	}
	if first && g.superOn && env.gate != nil {
		// Mn-3: written before the lift, removed at 1 1, so that an agent
		// that stops anywhere in between puts it back when it starts.
		if err := g.setPutBackPending(kind, time.Now()); err != nil {
			env.log("warn", "pending put-back record not written to the lift lock file: %v", err)
		}
	}
	g.sends.Add(1)
	// The lift's own session stays in the own-session registry while the
	// hold lasts: the job's statements run on it (S5 step 2).
	unregister, lerr := boundedExecKeep(ctx, conn, conn, env.admin, "SET GLOBAL super_read_only = OFF", liftWait(env.place),
		superSettle(env.admin, false), true)
	if lerr != nil {
		var perr error
		if first {
			// The OFF may have landed before it failed: put back what the
			// first opener read, in the S5 order, under the lock.
			continuing := false
			if g.superOn {
				perr, continuing = g.putBack(ctx, env, kind, putBackStatements)
			} else {
				g.clearPutBackPendingLogged(env)
			}
			if !continuing {
				g.closeLock()
				g.superOn = false
			}
		}
		// The agent's lift has always named the statement; the root CLI's
		// texts quote the server's own answer in their brackets.
		lift := lerr
		if !env.cli {
			lift = fmt.Errorf("SET GLOBAL super_read_only = OFF: %w", lerr)
		}
		if owned {
			conn.Close()
		}
		if perr == nil || !g.putting {
			closeAdmin()
		}
		return nil, errors.Join(lift, perr)
	}
	g.holders++
	if first && g.superOn {
		// The line every lift has logged (the panel's tests read it).
		env.log("info", "read_only lifted for the load")
	}
	if liftedHook != nil {
		liftedHook(kind)
	}
	return &liftHold{g: g, ctx: ctx, conn: conn, ownConn: owned, unregister: unregister, logf: env.logf, superOn: g.superOn, first: first,
		env: env, kind: kind}, nil
}

// putBackStatements is the put-back of a lift; persistStatements the
// put-back that also stores the flags (the end of a clone, the start lock's
// release, the quarantine guard).
var (
	putBackStatements = []string{"SET GLOBAL super_read_only = ON"}
	persistStatements = []string{"SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON"}
)

// putBackS5 is a put-back that is not a lift's own end, in the S5 order:
// the statements first, the waiters killed behind them; a further round at
// once while the escalation asks for one. Not 1 1 (or the statements
// failed): the round's P425/P425a, also reported and logged.
func putBackS5(ctx context.Context, env liftEnv, stmts []string) error {
	for {
		res, again := (*liftGate)(nil).putBackRound(ctx, env, stmts)
		if res.ok {
			env.reportPending("")
			return res.stmtErr
		}
		if !again {
			return &putBackPendingError{text: res.text, cause: res.stmtErr}
		}
	}
}

// superSettle reads on admin whether super_read_only is now on (or off).
func superSettle(admin *adminSession, on bool) func(ctx context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		var sro bool
		if err := admin.queryRow(ctx, "SELECT @@GLOBAL.super_read_only", nil, &sro); err != nil {
			return false, fmt.Errorf("baca super_read_only: %w", err)
		}
		return sro == on, nil
	}
}

// lifting reports whether a lift of this gate is open.
func (g *liftGate) lifting() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.holders > 0
}

// closeLock drops the gate's flock. The caller holds g.mu.
func (g *liftGate) closeLock() {
	if g.lock != nil {
		g.lock.Close()
		g.lock = nil
	}
}

// pendingErr is the answer of a lift refused while a put-back is pending.
// The caller holds g.mu.
func (g *liftGate) pendingErr() error {
	if g.pendingText != "" {
		return &putBackPendingError{text: g.pendingText}
	}
	return ErrLiftBusy
}

// putBack is steps 6 and 7 until 1 1: rounds of the put-back sent first and
// the kill loop behind it (S5). The caller holds g.mu and the gate's lock.
// When the agent's first round fails (env.background), the rounds go on in
// the background holding the lock (g.putting), continuing is true and the
// caller leaves the lock to them; the answer is then P425 or P425a (Mn-4).
// The CLI's rounds end after cliPutBackFor with P426.
func (g *liftGate) putBack(ctx context.Context, env liftEnv, kind liftKind, stmts []string) (err error, continuing bool) {
	start := time.Now()
	for round := 1; ; round++ {
		res, again := g.putBackRound(ctx, env, stmts)
		if res.ok {
			g.endPutBackRecord(env, res)
			g.pendingText = ""
			env.reportPending("")
			return nil, false
		}
		text := res.text
		g.pendingText = text
		if env.cli && !again && time.Since(start) >= cliPutBackForV {
			stands := env.lockFileStands != nil && env.lockFileStands()
			return &putBackPendingError{text: textPutBackCLIWith(res.blockersPart, stands), cause: res.stmtErr}, false
		}
		if maxPutBackRounds > 0 && round >= maxPutBackRounds {
			return &putBackPendingError{text: text, cause: res.stmtErr}, false
		}
		// The first round that failed without asking for another (an
		// escalation's round is followed at once) answers the caller.
		if env.background && !again {
			g.putting = true
			go g.continuePutBack(env, kind, stmts)
			return &putBackPendingError{text: text, cause: res.stmtErr}, true
		}
		if !again {
			if !sleepCtx(context.WithoutCancel(ctx), time.Until(res.started.Add(putBackRoundEvery))) {
				return &putBackPendingError{text: text, cause: res.stmtErr}, false
			}
		}
	}
}

// continuePutBack is the background half of putBack (Mn-4): rounds until 1
// 1, the lift lock held; then the lock is released.
func (g *liftGate) continuePutBack(env liftEnv, kind liftKind, stmts []string) {
	ctx := context.Background()
	defer func() {
		g.mu.Lock()
		g.putting = false
		g.closeLock()
		g.superOn = false
		g.mu.Unlock()
		if env.closeAdmin {
			env.admin.Close()
		}
	}()
	for {
		renv := env
		var db *sql.DB
		if env.openDB != nil {
			var err error
			if db, err = env.openDB(ctx); err != nil {
				env.log("warn", "no MySQL session for a background put-back round: %v", err)
				sleepCtx(ctx, putBackRoundEvery)
				continue
			}
			renv.db = db
		}
		res, again := g.putBackRound(ctx, renv, stmts)
		if db != nil {
			db.Close()
		}
		g.mu.Lock()
		g.pendingText = res.text
		g.mu.Unlock()
		if res.ok {
			g.endPutBackRecord(env, res)
			env.reportPending("")
			if !res.opened {
				env.log("info", "super_read_only put back after a lift (%s)", kind)
			}
			return
		}
		if !again {
			sleepCtx(ctx, time.Until(res.started.Add(putBackRoundEvery)))
		}
	}
}

// sleepCtx waits d, false when ctx ended first.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// roundResult is one put-back round's outcome.
type roundResult struct {
	ok           bool // back at 1 1, or opened
	opened       bool // read_only was turned OFF meanwhile: no put-back is due
	clearRecord  bool // with opened: the put-back record goes too
	started      time.Time
	text         string // P425 or P425a when not ok
	blockersPart string // P425's first %s
	stmtErr      error  // the put-back statements' own error
}

// putBackRound is one round (S5 steps 1 to 4, and the "belum 1 1" rule):
// the put-back on a session of its own first, the kill loop while it waits,
// the flags read; not 1 1: P425/P425a logged and reported, and where the
// candidate is already master and a blocker waits for a backup lock, its
// holder's connection killed (P427): again is true, the next round at once.
// A server whose read_only reads OFF was opened since the lift: nothing is
// sent to it (openedSince), before the statement and when it did not land.
// The caller holds the lift lock.
func (g *liftGate) putBackRound(ctx context.Context, env liftEnv, stmts []string) (res roundResult, again bool) {
	res.started = time.Now()
	ctx = context.WithoutCancel(ctx)
	killed := &killedSet{ids: map[uint64]bool{}}
	liftEnd := slices.Equal(stmts, putBackStatements)
	judged := liftEnd && env.openedSince != nil
	var stmtErr error
	if liftEnd && (env.skipWhenOn || judged) {
		ro, sro, ferr := readFlagsAdmin(ctx, env)
		switch {
		case ferr == nil && env.skipWhenOn && NoWrites(ro, sro):
			// A lift's end sends nothing on a server already back at 1 1.
			res.ok = true
			return res, false
		case ferr == nil && judged && AppsWrite(ro):
			stop, jerr := res.judgeOpened(env)
			if stop {
				return res, false
			}
			stmtErr = jerr
		case ferr != nil && judged:
			// Unknown is not read-only: nothing is sent this round.
			stmtErr = fmt.Errorf("baca read_only: %w", ferr)
		}
	}
	if stmtErr == nil {
		stmtErr = putBackSend(ctx, env, stmts, killed)
	}
	res.stmtErr = stmtErr
	ro, sro, ferr := readFlagsAdmin(ctx, env)
	if ferr == nil && NoWrites(ro, sro) {
		res.ok = true
		return res, false
	}
	if ferr == nil && judged && AppsWrite(ro) {
		// Opened while the statement waited (the opening ended it).
		if stop, _ := res.judgeOpened(env); stop {
			return res, false
		}
	}
	bs, berr := readBlockers(ctx, env.admin, killed.snapshot())
	adminLost := env.admin == nil || (berr != nil && !answered(berr))
	res.blockersPart = blockersText(bs, berr)
	action := putBackAction(bs, adminLost)
	if env.place.candidateMaster() {
		res.text = fmt.Sprintf(textPutBackPendingQuarantineFmt, res.blockersPart, action)
	} else {
		res.text = fmt.Sprintf(textPutBackPendingFmt, res.blockersPart, action)
	}
	env.log("error", "%s (put-back: %v; flags read: %v)", res.text, stmtErr, ferr)
	env.reportPending(res.text)
	if env.place.candidateMaster() && !adminLost {
		var holder *blocker
		waits := false
		for i := range bs {
			switch bs[i].State {
			case stateHoldsBackup:
				holder = &bs[i]
			case stateWaitsBackup:
				waits = true
			}
		}
		if waits && holder != nil {
			idText := strconv.FormatUint(holder.ID, 10)
			if kerr := env.admin.killed(ctx, "KILL "+idText); kerr != nil {
				env.log("error", "the backup lock holder %s could not be killed: %v", idText, kerr)
				return res, false
			}
			t := textBackupHolderKilled(idText, holder.Account, env.place)
			env.log("error", "%s", t)
			if env.escalated != nil {
				env.escalated(t)
			}
			if escalatedHook != nil {
				escalatedHook()
			}
			return res, true
		}
	}
	return res, false
}

// judgeOpened asks env's openedSince about a server read with read_only
// OFF; stop: the round ends the put-back, and res says so.
func (res *roundResult) judgeOpened(env liftEnv) (stop bool, err error) {
	stop, clearRecord, err := env.openedSince()
	if err != nil {
		return false, fmt.Errorf("baca peran server: %w", err)
	}
	if stop {
		res.ok, res.opened, res.clearRecord, res.stmtErr = true, true, clearRecord, nil
		env.log("warn", "read_only is OFF: the server was opened after the lift; super_read_only is not put back (put-back record removed: %t)", clearRecord)
	}
	return stop, err
}

// endPutBackRecord removes the put-back record after the round res ended the
// put-back; it stays on an opened server something still asks to be
// read-only (or that could not be read), for the next start to judge.
func (g *liftGate) endPutBackRecord(env liftEnv, res roundResult) {
	if !res.opened || res.clearRecord {
		g.clearPutBackPendingLogged(env)
	}
}

// ClearPutBackRecord removes the put-back record of the lift lock file at
// path after a deliberate opening: the put-back it stands for is not due any
// more. It never waits: while a lift or a put-back holds the lock, that
// one's next round sees read_only OFF and ends itself. A failure is logged;
// the start resume judges the record again.
func ClearPutBackRecord(path string) {
	if rec, err := readPutBackPending(path); rec == nil && err == nil {
		return
	}
	f, err := openLiftLock(path, false)
	if err != nil {
		boundedLog("put-back record not removed after an opening", "err", err)
		return
	}
	defer f.Close()
	if held, err := tryFlock(f); err != nil || held {
		boundedLog("put-back record not removed after an opening: the lift lock is not free", "err", err)
		return
	}
	if err := (&liftGate{path: path, lock: f}).clearPutBackPending(); err != nil {
		boundedLog("put-back record not removed after an opening", "err", err)
	}
}

// putBackSend sends the put-back statements on a session of their own,
// bounded at waitPutBack each, and while they wait sends KILL QUERY every
// killEvery to the kill set (S5 steps 1 to 3). The first KILL comes one
// period after the put-back was sent, so the put-back is queued first.
func putBackSend(ctx context.Context, env liftEnv, stmts []string, killed *killedSet) error {
	cctx, cancel := context.WithTimeout(ctx, adminOpenTimeout)
	pc, err := env.db.Conn(cctx)
	cancel()
	if err != nil {
		return fmt.Errorf("buka sambungan MySQL: %w", err)
	}
	defer discardConn(pc)
	return withWriterKills(ctx, env, killed, func() error {
		for _, q := range stmts {
			if err := boundedExec(ctx, pc, env.admin, q, waitPutBackV, nil); err != nil {
				return fmt.Errorf("%s: %w", q, err)
			}
		}
		return nil
	})
}

// withWriterKills runs f and, while it runs, every killEvery sends KILL
// QUERY on env's admin session to every session of the kill set (S5 step
// 2). The first kill comes one period after f started.
func withWriterKills(ctx context.Context, env liftEnv, killed *killedSet, f func() error) error {
	done := make(chan struct{})
	var wg sync.WaitGroup
	if env.admin != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			t := time.NewTicker(killEvery)
			defer t.Stop()
			for {
				select {
				case <-done:
					return
				case <-t.C:
				}
				ids, err := killSet(ctx, env)
				if err != nil {
					continue
				}
				for _, id := range ids {
					select {
					case <-done:
						return
					default:
					}
					if env.admin.killed(ctx, "KILL QUERY "+strconv.FormatUint(id, 10)) == nil {
						killed.add(id)
					}
				}
			}
		}()
	}
	err := f()
	close(done)
	wg.Wait()
	return err
}

// killedSet are the sessions a round sent KILL QUERY to.
type killedSet struct {
	mu  sync.Mutex
	ids map[uint64]bool
}

func (k *killedSet) add(id uint64) {
	k.mu.Lock()
	k.ids[id] = true
	k.mu.Unlock()
}

func (k *killedSet) snapshot() map[uint64]bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := make(map[uint64]bool, len(k.ids))
	for id := range k.ids {
		out[id] = true
	}
	return out
}

// readFlagsAdmin reads both flags on env's admin session, else on a session
// of env.db.
func readFlagsAdmin(ctx context.Context, env liftEnv) (ro, sro bool, err error) {
	rctx, cancel := context.WithTimeout(ctx, adminOpenTimeout+5*time.Second)
	defer cancel()
	const q = "SELECT @@GLOBAL.read_only, @@GLOBAL.super_read_only"
	if env.admin != nil {
		if err = env.admin.queryRow(rctx, q, nil, &ro, &sro); err == nil {
			return ro, sro, nil
		}
	}
	err = env.db.QueryRowContext(rctx, q).Scan(&ro, &sro)
	return ro, sro, err
}

// blocker is a session that holds or waits for the global or commit lock in
// intention-exclusive mode (a writer), or holds the backup lock, while a
// put-back waits (P425). Verb is the first word of its statement; State
// one of the four P425 states.
type blocker struct {
	ID                   uint64
	Account, Verb, State string
	killable             bool // in the kill set
}

// lockSession is what the lock tables show of one session.
type lockSession struct {
	id                   uint64
	typ, name            string
	user, host           string
	command, state, info string
	writer               bool // GLOBAL or COMMIT, INTENTION_EXCLUSIVE, GRANTED or PENDING
	holdsBackup          bool // BACKUP LOCK granted, not as a DDL's intention
	waitsBackup          bool // BACKUP LOCK pending, or its state says so
	// own: the agent's or root CLI's own session, by its id in the
	// registry (own_sessions.go) for this run of the server; self: this
	// process's (never named as a blocker: its statements are the lift's
	// own work and the put-back).
	own, self bool
}

// lockSessionsQuery joins the metadata locks to their threads.
const lockSessionsQuery = `SELECT t.PROCESSLIST_ID, IFNULL(t.TYPE, ''), IFNULL(t.NAME, ''), l.OBJECT_TYPE, l.LOCK_TYPE, l.LOCK_STATUS,
	IFNULL(t.PROCESSLIST_USER, ''), IFNULL(t.PROCESSLIST_HOST, ''), IFNULL(t.PROCESSLIST_COMMAND, ''), IFNULL(t.PROCESSLIST_STATE, ''),
	IFNULL(LEFT(t.PROCESSLIST_INFO, 64), ''),
	` + serverRunCols + `
	FROM performance_schema.metadata_locks l JOIN performance_schema.threads t ON t.THREAD_ID = l.OWNER_THREAD_ID
	WHERE l.OBJECT_TYPE IN ('GLOBAL', 'COMMIT', 'BACKUP LOCK') AND t.PROCESSLIST_ID IS NOT NULL`

// lockSessions reads the sessions of the lock tables on admin.
func lockSessions(ctx context.Context, admin *adminSession) ([]*lockSession, error) {
	var out []*lockSession
	err := admin.run(ctx, func(c *sql.Conn) error {
		out = nil
		rows, err := c.QueryContext(ctx, lockSessionsQuery)
		if err != nil {
			return err
		}
		defer rows.Close()
		by := map[uint64]*lockSession{}
		var own ownSet
		for rows.Next() {
			var s lockSession
			var obj, ltype, status string
			var run serverRun
			if err := rows.Scan(&s.id, &s.typ, &s.name, &obj, &ltype, &status, &s.user, &s.host, &s.command, &s.state, &s.info,
				&run.uuid, &run.boot); err != nil {
				return err
			}
			if own == nil {
				own = ownSessions.snapshot()
			}
			s.own, s.self = own.has(s.id, run)
			cur := by[s.id]
			if cur == nil {
				cur = &s
				by[s.id] = cur
				out = append(out, cur)
			}
			switch {
			case (obj == "GLOBAL" || obj == "COMMIT") && ltype == "INTENTION_EXCLUSIVE" && (status == "GRANTED" || status == "PENDING"):
				cur.writer = true
			case obj == "BACKUP LOCK" && status == "GRANTED" && ltype != "INTENTION_EXCLUSIVE":
				cur.holdsBackup = true
			case obj == "BACKUP LOCK" && status == "PENDING":
				cur.waitsBackup = true
			}
			if strings.EqualFold(cur.state, "Waiting for backup lock") {
				cur.waitsBackup = true
			}
		}
		return rows.Err()
	})
	return out, err
}

// excluded reports whether s is on the exclusion list of S5 step 2, exactly:
// the agent's or CLI's own sessions (by connection id in the registry, this
// process's and the other's), background threads, replication channel
// threads, and the backup lock holder's session.
func (s *lockSession) excluded() bool {
	return s.own || strings.EqualFold(s.typ, "BACKGROUND") || replicationThread(s.name) || s.holdsBackup
}

// replicationThread reports whether a thread name is a replication
// channel's (receiver, applier, worker).
func replicationThread(name string) bool {
	return strings.HasPrefix(name, "thread/sql/replica_") || strings.HasPrefix(name, "thread/sql/slave_")
}

// killSet is every writer session (GLOBAL or COMMIT intention-exclusive,
// granted or pending) minus exactly the exclusion list (S5 step 2; settled
// against the U-D9h gate, R221).
func killSet(ctx context.Context, env liftEnv) ([]uint64, error) {
	ss, err := lockSessions(ctx, env.admin)
	if err != nil {
		return nil, err
	}
	var ids []uint64
	for _, s := range ss {
		if s.writer && !s.excluded() {
			ids = append(ids, s.id)
		}
	}
	return ids, nil
}

// putBackBlockers names the sessions that hold the put-back up (P425):
// every writer not the agent's own, and the backup lock holder when a
// writer waits for the backup lock.
func putBackBlockers(ctx context.Context, admin *adminSession) ([]blocker, error) {
	return readBlockers(ctx, admin, nil)
}

// readBlockers is putBackBlockers with the sessions this round killed (a
// killed one still there is being rolled back).
func readBlockers(ctx context.Context, admin *adminSession, killed map[uint64]bool) ([]blocker, error) {
	if admin == nil {
		return nil, errNoAdminSession
	}
	rctx, cancel := context.WithTimeout(ctx, adminOpenTimeout+5*time.Second)
	defer cancel()
	ss, err := lockSessions(rctx, admin)
	if err != nil {
		return nil, err
	}
	var out []blocker
	waiting := false
	for _, s := range ss {
		if !s.writer || s.self || s.holdsBackup {
			continue
		}
		// An idle session (Sleep) holds its lock between statements: KILL
		// QUERY does not end it, so it is neither killable nor rolling back.
		idle := strings.EqualFold(s.command, "Sleep")
		b := blocker{ID: s.id, Account: accountOf(s.user, s.host), Verb: firstWord(s.info), State: stateRunning, killable: !s.excluded() && !idle}
		switch {
		case (killed[s.id] && !idle) || strings.EqualFold(s.command, "Killed"):
			b.State = stateRollingBack
		case s.waitsBackup:
			b.State = stateWaitsBackup
			waiting = true
		case idle:
			b.State = stateIdleTableLock
		}
		out = append(out, b)
	}
	if waiting {
		for _, s := range ss {
			if s.holdsBackup {
				out = append(out, blocker{ID: s.id, Account: accountOf(s.user, s.host), Verb: firstWord(s.info), State: stateHoldsBackup})
			}
		}
	}
	return out, nil
}

// accountOf is user@host, the host without its port.
func accountOf(user, host string) string {
	if i := strings.LastIndexByte(host, ':'); i >= 0 {
		if _, err := strconv.Atoi(host[i+1:]); err == nil {
			host = host[:i]
		}
	}
	return user + "@" + host
}

// firstWord is the statement's first word, upper case ("-" for none).
func firstWord(info string) string {
	f := strings.Fields(info)
	if len(f) == 0 {
		return "-"
	}
	w := strings.ToUpper(f[0])
	if len(w) > 32 {
		w = w[:32]
	}
	return printableWord(w)
}

// printableWord keeps letters, digits and underscores only.
func printableWord(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == '_' || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "-"
	}
	return b.String()
}

// The pending put-back record (Mn-3), in the lift lock file.
type putBackRecord struct {
	PutBackPending *pendingPutBack `json:"put_back_pending,omitempty"`
}

type pendingPutBack struct {
	Kind liftKind  `json:"kind"`
	At   time.Time `json:"at"`
}

// setPutBackPending writes the record into the lift lock file the gate
// holds (atomic enough: one small write, then fsync). The caller holds g.mu
// and the lock.
func (g *liftGate) setPutBackPending(kind liftKind, at time.Time) error {
	if g.lock == nil {
		return errors.New("lift lock not held")
	}
	data, err := json.Marshal(putBackRecord{PutBackPending: &pendingPutBack{Kind: kind, At: at.UTC()}})
	if err != nil {
		return err
	}
	if err := g.writeLockFile(data); err != nil {
		return err
	}
	// The record is only as durable as the lock file's own name.
	if err := syncDirFn(filepath.Dir(g.path)); err != nil {
		return fmt.Errorf("%s: %w: %w", g.path, ErrUnsynced, err)
	}
	return nil
}

// clearPutBackPending empties the lift lock file. The caller holds the lock.
func (g *liftGate) clearPutBackPending() error {
	if g.lock == nil {
		return nil
	}
	return g.writeLockFile(nil)
}

func (g *liftGate) clearPutBackPendingLogged(env liftEnv) {
	if err := g.clearPutBackPending(); err != nil {
		env.log("warn", "pending put-back record not removed from the lift lock file: %v", err)
	}
}

// writeLockFile replaces the content of the lock file g holds with data.
func (g *liftGate) writeLockFile(data []byte) error {
	f, err := os.OpenFile(g.path, os.O_WRONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	held, err1 := g.lock.Stat()
	this, err2 := f.Stat()
	if err1 != nil || err2 != nil || !os.SameFile(held, this) {
		return fmt.Errorf("berkas kunci %s berubah selagi dipegang", g.path)
	}
	if err := f.Truncate(0); err != nil {
		return err
	}
	if len(data) > 0 {
		if _, err := f.WriteAt(data, 0); err != nil {
			return err
		}
	}
	return f.Sync()
}

// readPutBackPending reads the record of the lift lock file at path: nil
// when there is none (no file, an empty one).
func readPutBackPending(path string) (*pendingPutBack, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return nil, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil, nil
	}
	var r putBackRecord
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("catatan berkas kunci %s tidak terbaca: %w", path, err)
	}
	return r.PutBackPending, nil
}

// resumePutBackAtStart (Mn-3): an agent that starts with a pending put-back
// record runs the rounds (steps 6 and 7, and "belum 1 1") before any lift:
// the gate is marked putting until 1 1, so every lift waits for it (refused
// with P425 meanwhile). It returns once the rounds are started; they go on
// in the background until MySQL answers and the flags are back, or read_only
// reads OFF: the server was opened since, and nothing is sent (openedSince).
func (d *Driver) resumePutBackAtStart(ctx context.Context) error {
	g := d.liftGate()
	rec, err := readPutBackPending(g.path)
	if err != nil {
		d.warn("pending put-back record not readable at start; nothing is lifted on its account", "err", err)
		return err
	}
	if rec == nil {
		return nil
	}
	g.mu.Lock()
	if g.holders > 0 || g.putting {
		g.mu.Unlock()
		return nil
	}
	f, err := g.acquire(ctx)
	if err != nil {
		g.mu.Unlock()
		d.warn("pending put-back record found at start but the lift lock is not free", "err", err)
		return err
	}
	g.lock, g.superOn, g.putting = f, true, true
	g.mu.Unlock()
	d.warn("a put-back of super_read_only was pending when the agent stopped; putting it back before any lift", "kind", rec.Kind, "since", rec.At)
	go d.resumePutBack(g, rec.Kind)
	return nil
}

// resumePutBack is the background of resumePutBackAtStart.
func (d *Driver) resumePutBack(g *liftGate, kind liftKind) {
	ctx := context.Background()
	defer func() {
		g.mu.Lock()
		g.putting = false
		g.closeLock()
		g.superOn = false
		g.mu.Unlock()
	}()
	for {
		h, err := d.host()
		var db *sql.DB
		if err == nil {
			octx, cancel := context.WithTimeout(ctx, 2*adminOpenTimeout)
			db, err = openAdmin(octx, h)
			cancel()
		}
		if err != nil {
			sleepCtx(ctx, putBackRoundEvery)
			continue
		}
		env := d.liftEnv(ctx, d.drvPlace(ctx))
		env.db = db
		env.openDB = nil
		res, again := g.putBackRound(ctx, env, putBackStatements)
		db.Close()
		g.mu.Lock()
		g.pendingText = res.text
		g.mu.Unlock()
		if res.ok {
			g.endPutBackRecord(env, res)
			d.setPutBackPending("")
			if !res.opened {
				d.warn("pending put-back of super_read_only done after the start", "kind", kind)
			}
			return
		}
		if !again {
			sleepCtx(ctx, time.Until(res.started.Add(putBackRoundEvery)))
		}
	}
}

// setPutBackPending is the status line P425/P425a ("" once back).
func (d *Driver) setPutBackPending(text string) {
	d.liftStatusMu.Lock()
	d.putBackPending = text
	d.liftStatusMu.Unlock()
}

// setLiftEscalated is the status line of the last P427.
func (d *Driver) setLiftEscalated(text string) {
	d.liftStatusMu.Lock()
	d.liftEscalated = text
	d.liftStatusMu.Unlock()
}

// sawOnOn is a reading of both flags ON, by any path (the health
// snapshot, the status, the guard's put-back, ensureLocked): a P425/P425a
// from a put-back that failed earlier is no longer true and is cleared.
func (d *Driver) sawOnOn() { d.setPutBackPending("") }

// liftStatusAt is liftStatus for a reading of the flags (ok: they were
// read): both ON clears the put-back line first.
func (d *Driver) liftStatusAt(ok, ro, sro bool) (pending, escalated string) {
	if ok && NoWrites(ro, sro) {
		d.sawOnOn()
	}
	return d.liftStatus()
}

// liftStatus is the status lines of the lifts.
func (d *Driver) liftStatus() (pending, escalated string) {
	d.liftStatusMu.Lock()
	defer d.liftStatusMu.Unlock()
	return d.putBackPending, d.liftEscalated
}

// LiftedCLI is liftedWrite for root's commands on a quarantined server (the
// CLI's runLifted, which holds the lift lock itself): the lift on conn, the
// put-back on sessions of db, an admin session of db's own; each round is
// bounded at 5 s, at most cliPutBackFor in all, with the escalation of a
// quarantined server (P427), then P426. lockFileStands decides P426's agent
// sentence.
func LiftedCLI(ctx context.Context, db *sql.DB, conn *sql.Conn, lockFileStands func() bool, logf func(level, format string, args ...any),
	work func(ctx context.Context, c *sql.Conn) error) error {
	env := liftEnv{db: db, conn: conn, admin: dbAdminOrNil(ctx, db), closeAdmin: true, place: placeQuarantine, logf: logf,
		cli: true, lockFileStands: lockFileStands}
	return liftedWrite(ctx, env, liftRootCLI, work)
}

// IsPutBackPending reports whether err carries a put-back that did not land
// (P425, P425a, P426); its text is the operator's.
func IsPutBackPending(err error) (text string, ok bool) {
	var pe *putBackPendingError
	if errors.As(err, &pe) {
		return pe.text, true
	}
	return "", false
}

// writeMarker writes the marker name on every dbpanel_cek host row of
// conn's server, each GRANT and REVOKE through boundedExec with wait, and
// reads them back. tr, when not nil, records the GRANTs of name begun and how
// the last of them ended (ruling R288, A9).
func writeMarker(ctx context.Context, conn *sql.Conn, db *sql.DB, admin *adminSession, name string, wait time.Duration, tr *markerTrace) error {
	send := func(q, host, schema string, present bool) error {
		return boundedExec(ctx, conn, admin, q, wait, markerSettle(db, host, schema, present))
	}
	hosts, err := accountHosts(ctx, conn, checkUserName)
	if err != nil {
		return fmt.Errorf("baca baris akun %s: %w", checkUserName, err)
	}
	if len(hosts) == 0 {
		return errNoReplAccount{}
	}
	// GRANT first, REVOKE after: a failure between the two leaves two
	// markers (unreadable, refused), never none (which reads as absent).
	// GRANT of a name already present changes nothing.
	for _, h := range hosts {
		q := "GRANT SELECT ON " + quoteIdent(name) + ".* TO " + replAccount(h)
		err := send(q, h, name, true)
		tr.grantEnded(err)
		if err != nil {
			return fmt.Errorf("tulis tanda kunci untuk %s@%s: %w", checkUserName, h, err)
		}
	}
	for _, h := range hosts {
		lines, err := hostGrants(ctx, conn, h)
		if err != nil {
			return err
		}
		for _, old := range markerSchemas(lines) {
			if old == name {
				continue
			}
			if strings.HasPrefix(old, oddMarkerPrefix) {
				return &oddGrantError{host: h, line: strings.TrimPrefix(old, oddMarkerPrefix)}
			}
			q := "REVOKE ALL PRIVILEGES ON " + quoteIdent(old) + ".* FROM " + replAccount(h)
			if err := send(q, h, old, false); err != nil {
				return fmt.Errorf("cabut tanda kunci lama untuk %s@%s: %w", checkUserName, h, err)
			}
		}
	}
	for _, h := range hosts {
		lines, err := hostGrants(ctx, conn, h)
		if err != nil {
			return err
		}
		names := markerSchemas(lines)
		if len(names) != 1 || names[0] != name {
			return fmt.Errorf("tanda kunci pada %s@%s tidak sama dengan yang ditulis (terbaca %q)", checkUserName, h, names)
		}
	}
	return nil
}
