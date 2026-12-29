package mysql

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	drv "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// mysql.quarantine (spec 5.1) makes the old master of a promotion
// read-only for good and pins it quarantined under the new master. The
// panel asks; the agent verifies, so that a compromised panel can never
// lock a healthy master:
//
//   - the new master answers (ReadPeer with the given account) and is
//     writable (super_read_only off);
//   - with MySQL up, the new master's gtid_executed holds a transaction of
//     this server's server_uuid: it replicated from this server;
//   - unless this server is under a promote lock (mysql.lockForPromote)
//     for that same host:port, which checked it was a connected replica,
//     one address of the new master's host is in the replicas-seen file
//     (seenAddr), and the new master is read at that address; with MySQL
//     down, which leaves the GTID check out, this is required whatever
//     the lock.
//
// The new master is read at the address that check matched. The source
// pin keeps the name (host:port, what the panel sends and certificates
// carry; rebuild commands match it), and that address is recorded beside
// it (SourceAddrFile) for the agent's own later reads of the source.
//
// With MySQL up it then runs selfQuarantine (PERSIST read_only and
// super_read_only ON, pin quarantined, remove the lock, monitor.
// quarantined, the start lock). With MySQL down the pins are written
// first, then the start lock (startlock.go), so that MySQL starts
// read-only (Applied false); the guard (GuardTick, guardQuarantined)
// reports monitor.quarantined once MySQL answers again. On a server
// already quarantined under the same new master it only makes sure
// read-only is on and the start lock written (Already). Every answer
// says whether the start lock holds (StartLocked); a start lock that
// could not be written never undoes the quarantine.

func (d *Driver) registerQuarantine(reg *commands.Registry) {
	reg.Register("mysql.quarantine", func(ctx context.Context, params json.RawMessage) (any, error) {
		var p proto.QuarantineParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &commands.ParamError{Msg: "parameter tidak valid: " + err.Error()}
		}
		if err := validatePeer(&p.NewMaster, "mysql.quarantine", "master baru:"); err != nil {
			return nil, err
		}
		if d.pins == nil {
			return nil, &commands.ParamError{Msg: "agent ini tidak punya pin peran; karantina ditolak"}
		}
		if err := d.allow("mysql.quarantine", p); err != nil {
			return nil, err
		}
		h, err := d.host()
		if err != nil {
			return nil, err
		}
		if err := d.checkCA(p.NewMaster.SSLCA); err != nil {
			return nil, err
		}
		if p.PromotionID != "" && !promotionIDRe.MatchString(p.PromotionID) {
			return nil, &commands.ParamError{Msg: "parameter tidak valid: promotion_id"}
		}
		res, err := d.lockedQuarantine(ctx, h, p)
		if err != nil {
			// The outcome stands. Only a failure of the agent's account
			// gets a remedy; a refusal for safety stays as it is (R-137).
			var account *accountFailure
			if errors.As(err, &account) {
				return nil, noted(err, d.refusalGrantsNote(ctx, h, account))
			}
			return nil, err
		}
		// After the quarantine and outside promoteMu: the check only adds a
		// report (R-137).
		res.GrantsNote = quarantineGrantsNote(ctx, h)
		d.log("mysql quarantine", "new_source", peerKey(p.NewMaster), "applied", res.Applied, "already", res.Already,
			"start_locked", res.StartLocked)
		return res, nil
	})
}

// lockedQuarantine is mysql.quarantine under promoteMu.
func (d *Driver) lockedQuarantine(ctx context.Context, h Host, p proto.QuarantineParams) (proto.QuarantineResult, error) {
	var res proto.QuarantineResult
	d.promoteMu.Lock()
	defer d.promoteMu.Unlock()
	if p.Automatic {
		if err := d.pins.allowAutomaticQuarantine(p.PromotionID, p.PromotedAgoSec); err != nil {
			return res, err
		}
	}
	if err := d.pins.allowPendingQuarantine(p.HoldReleaseSec); err != nil {
		return res, err
	}
	res, err := d.quarantine(ctx, h, p.NewMaster)
	if err != nil {
		return res, err
	}
	// The quarantine stands whatever the record does: without it the
	// panel only never sends one by itself.
	if err := d.pins.RecordQuarantine(p.PromotionID); err != nil {
		d.warn("quarantine taken but its promotion could not be recorded", "err", err)
	} else {
		res.Recorded = p.PromotionID != ""
	}
	return res, nil
}

// quarantine runs mysql.quarantine. The caller holds promoteMu.
func (d *Driver) quarantine(ctx context.Context, h Host, nm proto.PeerCred) (proto.QuarantineResult, error) {
	var res proto.QuarantineResult
	key := peerKey(nm)
	up := localGreeting(ctx, h.Layout()) == nil
	switch role := d.pins.Role(); role {
	case roleQuarantined:
		return d.requarantine(ctx, h, nm, up)
	case roleMaster:
	default:
		// Allow refused it already; the role changed in between.
		return res, roleRefusal(role, "mysql.quarantine", nil)
	}

	l, locked, err := d.pins.ReadLock()
	if err != nil {
		return res, &commands.ParamError{Msg: fmt.Sprintf("kunci promosi tidak bisa dibaca, karantina ditolak: %v", err)}
	}
	lockedFor := locked && l.Candidate != CLILockCandidate && strings.EqualFold(l.Candidate, key) && lockAddr(l) != ""

	// The new master is read at the very address a check matched (the
	// lock's recorded address, or the seen check's, each resolved once),
	// never at whatever its name resolves to next; that address is also
	// what the source pin holds.
	dial := nm
	if lockedFor {
		dial = dialAt(nm, lockAddr(l))
	}
	if !lockedFor || !up {
		ip, seen, err := seenAddr(ctx, d.seenPath(), nm.Host)
		if err != nil {
			return res, fmt.Errorf("berkas replika yang pernah tersambung tidak bisa dibaca, karantina ditolak: %w", err)
		}
		if !seen {
			why := "server ini tidak dikunci untuk promosi kandidat itu"
			if lockedFor {
				why = "MySQL server ini mati sehingga transaksinya tidak bisa dicocokkan"
			}
			return res, &commands.ParamError{Msg: fmt.Sprintf(
				"%s tidak pernah tercatat sebagai replika server ini, dan %s; karantina ditolak", nm.Host, why)}
		}
		dial = dialAt(nm, ip)
	}
	// The pin keeps the name (what the panel and certificates know); the
	// verified address is recorded beside it for the agent's own reads.
	addr := ""
	if dial.Host != nm.Host {
		addr = dial.Host
	}

	st := readPeer(ctx, dial, peerTimeout)
	if err := newMasterRefusal(key, st, "karantina ditolak"); err != nil {
		return res, err
	}
	if up {
		uuid, err := localServerUUID(ctx, h)
		if err != nil {
			return res, err
		}
		if !gtidHasUUID(st.GTIDExecuted, uuid) {
			return res, &commands.ParamError{Msg: fmt.Sprintf(
				"gtid_executed master baru %s tidak memuat transaksi server ini (%s); ia bukan replika server ini yang dipromosikan, karantina ditolak", key, uuid)}
		}
	}

	if up {
		// The marker is kept only on this agent's own read of the lock's
		// candidate: lockedFor (the lock names this new master) and st, read
		// just now at the lock's recorded address (up skips the seen
		// check), writable with the lock's server_uuid. The panel supplies
		// nothing that counts here.
		lock, err := d.selfQuarantine(ctx, key, addr, lockedFor && keepsMarker(l, st))
		if err != nil {
			return res, err
		}
		res.Applied = true
		return withStartLock(res, lock), nil
	}
	// MySQL is down: the pins now, then the start lock that makes MySQL
	// start read-only; guardQuarantined reports once MySQL answers.
	if err := d.setQuarantined(key, addr); err != nil {
		return res, fmt.Errorf("pin quarantined gagal ditulis: %w", err)
	}
	// Read-only is proved again once MySQL answers (guardQuarantined).
	d.startLockProved = false
	if err := clearLock(d.pins); err != nil {
		d.lockStart(ctx, h)
		return res, fmt.Errorf("server sudah dipin quarantined, tetapi kunci promosi gagal dihapus: %w", err)
	}
	d.guard.reset(nil)
	d.guard.up, d.quarantinePending = false, true
	d.warn("server pinned quarantined while MySQL is down; read-only follows once MySQL answers", "new_source", key, "verified_addr", addr)
	return withStartLock(res, d.lockStart(ctx, h)), nil
}

// newMasterRefusal refuses to follow, or quarantine under, a new master
// whose read st does not show it promoted: applications must be able to
// write there (AppsWrite). read_only ON with super_read_only OFF is not
// promoted. refused ends the text ("karantina ditolak").
func newMasterRefusal(key string, st PeerState, refused string) error {
	switch {
	case !st.Reachable:
		return &commands.ParamError{Msg: fmt.Sprintf("master baru %s tidak bisa dibaca (%s); %s", key, st.Err, refused)}
	case NoWrites(st.ReadOnly, st.SuperReadOnly):
		return &commands.ParamError{Msg: fmt.Sprintf(
			"master baru %s masih read-only (super_read_only=ON), belum dipromosikan; %s", key, refused)}
	case !AppsWrite(st.ReadOnly):
		return &commands.ParamError{Msg: fmt.Sprintf("master baru %s %s, belum dipromosikan; %s", key, appsOnlyLocked, refused)}
	}
	return nil
}

// requarantine is mysql.quarantine on a server already quarantined: it
// makes sure read-only is on when MySQL is up and the start lock is
// written. A new master other than the pinned source is refused (only
// root moves that pin). It leaves the promote lock file alone.
func (d *Driver) requarantine(ctx context.Context, h Host, nm proto.PeerCred, up bool) (proto.QuarantineResult, error) {
	res := proto.QuarantineResult{Already: true}
	host, port, ok := d.pins.Source()
	if !ok || port != nm.Port || !strings.EqualFold(host, nm.Host) {
		pinned := "(tidak ada)"
		if ok {
			pinned = net.JoinHostPort(host, fmt.Sprint(port))
		}
		return res, &pinError{kind: ErrSourcePinned, pe: &commands.ParamError{Msg: fmt.Sprintf(
			"server ini sudah dikarantina mengikuti sumber %s; karantina di bawah %s ditolak. Untuk mengubah sumber jalankan di server ini: sudo dbpanel agent set-source <host:port>",
			pinned, peerKey(nm))}}
	}
	// A candidate's promote lock left from when this server was a master
	// stays (R113): nothing here reads the new master, so nothing proves
	// the lock stale. settleRebuilt, PromoteToMaster and unlock-master
	// (after asking) remove it.
	if up {
		db, err := openForQuarantine(ctx, h)
		if err == nil {
			defer db.Close()
			err = accountError(d.persistReadOnlyBounded(ctx, db))
		}
		if err != nil {
			d.lockStart(ctx, h)
			return res, err
		}
		d.startLockProved = true
		res.Applied = true
	}
	return withStartLock(res, d.lockStart(ctx, h)), nil
}

// waitQuarantine is the server-side bound of one quarantine lock statement
// (R228): long, because while the statement waits the old master takes no
// new write (it queues behind the pending lock), and a bound that gave up
// would let writes resume next to the new master. The client context is
// this plus the margin, inside the panel's 2 min call.
const waitQuarantine = 100 * time.Second

// quarantineWait is waitQuarantine as a variable: the tests shorten it.
var quarantineWait = waitQuarantine

// persistReadOnlyBounded is persistReadOnly for a server that may still be
// writable (selfQuarantine, requarantine). Each statement can queue behind a
// MySQL lock, so it goes through boundedExec (spec 6.10, S1-S3) on a session
// of db of its own, read_only first: nothing is ever abandoned. When a
// statement's bound ends without the lock (1205, or the client's give-up
// after the kill and re-read), it is sent again at once, with no pause: the
// gap in which no lock statement is queued is the kill-free round trips of
// the next SET SESSION, SELECT CONNECTION_ID() and statement (milliseconds).
// It goes on until both flags are ON, the request ends, or an error that is
// not a lock wait comes back. promoteMu is held by the caller all that
// time, so the guard skips its rounds; the lock statement it would send
// is already queued.
func (d *Driver) persistReadOnlyBounded(ctx context.Context, db *sql.DB) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("karantina: %w", err)
	}
	defer discardConn(conn)
	// The flag statements follow the S5 order: while they wait, every
	// writer outside the exclusion list is sent KILL QUERY every killEvery,
	// so a long write ends instead of holding the lock up (R229 item b).
	// The bound, the re-sending and the left-queued statement are as before.
	env := d.liftEnv(ctx, d.drvPlace(ctx))
	admin := env.admin
	return withWriterKills(ctx, env, &killedSet{ids: map[uint64]bool{}}, func() error {
		for _, s := range []struct{ q, name string }{{lockROStmt, "read_only"}, {lockSuperStmt, "super_read_only"}} {
			for attempt := 1; ; attempt++ {
				start := time.Now()
				err := d.quarantineExec(ctx, conn, admin, s.q, s.name)
				if err == nil {
					break
				}
				// Only a statement that waited its whole bound is sent
				// again: any other failure (a lost session, a refusal) is
				// the answer.
				if ctx.Err() != nil {
					return fmt.Errorf("karantina (%s): %w", s.q, err)
				}
				if !lockWaitEnded(err) || time.Since(start) < quarantineWait/2 {
					return fmt.Errorf("karantina (%s): %w", s.q, err)
				}
				d.warn("quarantine lock statement did not get the lock within its bound; sent again", "statement", s.q, "attempt", attempt)
			}
		}
		d.sawOnOn()
		return nil
	})
}

// quarantineExec is one bounded quarantine flag statement on conn. When the
// request ends while it waits (point 3c), the lock statement is first left
// queued on a session of its own (leaveLockQueued), and only then is the
// request's own statement ended: the old master is never without a lock
// statement queued in between.
func (d *Driver) quarantineExec(ctx context.Context, conn *sql.Conn, admin *adminSession, q, name string) error {
	sctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	stop, watched := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(watched)
		select {
		case <-ctx.Done():
			d.leaveLockQueued(q)
			cancel()
		case <-stop:
		}
	}()
	err := boundedExec(sctx, conn, admin, q, quarantineWait, flagSettle(admin, name, true))
	close(stop)
	<-watched
	return err
}

// leaveLockQueued is the one deliberate exception to "a statement is
// confirmed gone before it is reported" (spec 6.10, S2), local to the
// quarantine's flag statements: a queued SET PERSIST read_only = ON is what
// keeps new writes of a busy old master blocked (they queue behind it), so
// when the request ends it is not left killed. A session of its own, with
// the server's default lock_wait_timeout, sends first (the statement the
// request ended on) and then the flags after it, and goes when they have
// landed or failed. It only turns a flag ON, so a late landing is the safe
// direction (S3). At most one such session exists per agent (leftQueued):
// further requests that end the same way leave nothing more, so repeated
// requests cannot pile statements up; an agent restart ends it. It returns
// once the statement is seen on the server (or after leftSeenFor), so that
// the caller ends its own statement only after; false when nothing was left.
// The session is listed in leftConn while it waits, so that a deliberate
// opening ends it first (point 3d).
func (d *Driver) leaveLockQueued(from string) bool {
	d.leftMu.Lock()
	if d.leftQueued {
		d.leftMu.Unlock()
		return true
	}
	d.leftQueued = true
	d.leftMu.Unlock()
	var rest []string
	for i, q := range quarantineStatements {
		if q == from {
			rest = quarantineStatements[i:]
		}
	}
	h, err := d.host()
	if err != nil {
		d.leftDone()
		d.warn("quarantine lock statement not left queued", "err", err)
		return false
	}
	octx, cancel := context.WithTimeout(context.Background(), 2*adminOpenTimeout)
	db, err := leaveOpen(octx, h)
	cancel()
	if err != nil {
		d.leftDone()
		d.warn("quarantine lock statement not left queued", "err", err)
		return false
	}
	octx, cancel = context.WithTimeout(context.Background(), 2*adminOpenTimeout)
	conn, err := db.Conn(octx)
	var id uint64
	var run serverRun
	if err == nil {
		err = conn.QueryRowContext(octx, ownIDQuery).Scan(&id, &run.uuid, &run.boot)
		if err != nil {
			conn.Close()
		}
	}
	cancel()
	if err != nil {
		db.Close()
		d.leftDone()
		d.warn("quarantine lock statement not left queued", "err", err)
		return false
	}
	// Recorded by connection id (and server run) before it is sent: an
	// opening in this process or the CLI ends exactly this statement.
	leftLocks.add(id, run)
	d.leftMu.Lock()
	d.leftConn, d.leftRun = id, run
	d.leftMu.Unlock()
	d.warn("the request ended while the quarantine waited for its lock; the lock statement is left queued", "statement", from, "connection", id)
	ended := make(chan struct{})
	go func() {
		defer d.leftDone()
		defer close(ended)
		defer db.Close()
		defer discardConn(conn)
		for _, q := range rest {
			if _, err := conn.ExecContext(context.Background(), q); err != nil {
				d.warn("the quarantine lock statement left queued ended with an error", "statement", q, "err", err)
				return
			}
		}
	}()
	// Seen on the server (waiting), or already ended.
	deadline := time.Now().Add(leftSeenFor)
	for time.Now().Before(deadline) {
		select {
		case <-ended:
			return true
		default:
		}
		var info sql.NullString
		qctx, qcancel := context.WithTimeout(context.Background(), time.Second)
		err := db.QueryRowContext(qctx, "SELECT INFO FROM information_schema.PROCESSLIST WHERE ID = ?", id).Scan(&info)
		qcancel()
		if err == nil && slices.Contains(rest, info.String) {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	d.warn("the quarantine lock statement left queued was not seen on the server in time", "connection", id)
	return true
}

// leaveOpen opens the left-queued statement's pool (a test seam).
var leaveOpen = openAdmin

// leftSeenFor bounds the wait for the left-queued statement to show.
const leftSeenFor = 2 * time.Second

func (d *Driver) leftDone() {
	d.leftMu.Lock()
	if d.leftConn != 0 {
		leftLocks.remove(d.leftConn, d.leftRun)
	}
	d.leftQueued, d.leftConn, d.leftRun = false, 0, serverRun{}
	d.leftMu.Unlock()
}

// quarantineStatements are the flag statements of a quarantine, in order.
var quarantineStatements = []string{lockROStmt, lockSuperStmt}

// lockWaitEnded reports whether err is a statement that waited out its
// bound: the server's lock wait timeout, or the client giving up on the
// deadline (after the statement was ended and confirmed).
func lockWaitEnded(err error) bool {
	var me *drv.MySQLError
	if errors.As(err, &me) {
		return me.Number == 1205
	}
	return errors.Is(err, context.DeadlineExceeded)
}

// localServerUUID is this server's @@global.server_uuid.
func localServerUUID(ctx context.Context, h Host) (string, error) {
	db, err := openForQuarantine(ctx, h)
	if err != nil {
		return "", err
	}
	defer db.Close()
	var uuid string
	if err := db.QueryRowContext(ctx, "SELECT @@global.server_uuid").Scan(&uuid); err != nil {
		return "", fmt.Errorf("baca server_uuid: %w", err)
	}
	return uuid, nil
}

// mysqlUptimeSlack is how many seconds Uptime may fall short of what the
// last reading plus the time since predicts within one run of mysqld.
const mysqlUptimeSlack = 2

// guardQuarantined is GuardTick on a quarantined server at now (the
// driver's clock, for its relock reports), after the start lock's guard
// (spec 5.2). Every round with MySQL answering it reads super_read_only,
// read_only and init_file on one connection whose lock_wait_timeout bounds
// its statements on the server (X4: a client's cancel does not). It writes
// super_read_only, reports a start, or reports a relock only while it holds
// the lift lock itself (tryGuard) and no load mark is active:
//
//  1. Transitions as before: MySQL answers after the guard last saw it
//     down (agent start, MySQL back after a restart or after a quarantine
//     written while it was down), it restarted since the last reading (its
//     Uptime fell short), or a rebuild load ended (takeRecheck; a restart
//     the load made is no start to report).
//  2. Both flags on and no transition: done, the lock file untouched.
//  3. Otherwise it tries the lift lock without waiting and looks at the
//     load mark.
//     A lock file it cannot open, with no lift of this agent open, is no
//     legitimate lift: the round goes on as with the lock free, the open
//     error logged at most once per unverifiedRepeat, and it ends no
//     streak of rounds that could not check (ruling D54).
//  4. Lock held elsewhere or a load marked: a legitimate lift may be open,
//     so super_read_only is left alone; read_only off is put back (SET
//     GLOBAL read_only = ON leaves super_read_only as it is), reported and
//     recorded as writable since the load. A pending start is judged on
//     the first round after the lift ended.
//  5. Lock held by the guard and no load marked: both flags are PERSISTed
//     on under the lock (which proves the start lock may go once the
//     server is a replica: startLockProved); then a pending start is
//     reported (monitor.quarantineStart: reportQuarantineStart), else a
//     relock when a flag was read off. monitor.quarantined (under the
//     pinned source) is reported once a quarantine written while MySQL was
//     down takes effect, and whenever the flags had to be put back.
//  6. A round that could not check (a login the server refused with any
//     error of its own, the flags not read, or a flag off and its relock
//     failed under the lock, error 1205 included) counts; three in a row
//     are reported as unverified (unverifiedRound).
//  7. A round that ended with both flags on (steps 2 and 5) ends with the
//     promote lock marker step (guardQuarantineMarker): without a keep bit
//     it resets a lock marker, or one it cannot read, to dbp-nobody.
//
// The caller holds promoteMu.
func (d *Driver) guardQuarantined(ctx context.Context, h Host, now time.Time) error {
	db, err := h.Open(ctx)
	if err != nil {
		d.guard.up, d.qUp = false, false
		if serverRefusedLogin(err) && !d.expectingRefusal() {
			d.unverifiedRound(h, now)
		} else {
			// MySQL not answering at all, or refused while a load's new
			// accounts are expected: no round that could not check.
			d.checkedRound()
		}
		return nil
	}
	defer db.Close()
	d.loggedIn()
	// MySQL answers after it did not (or at agent start): a start to
	// report, unless it ends a rebuild load.
	if !d.qUp {
		d.qStartPending = true
	}
	d.qUp = true
	// A load just ended: write the flags again (its restore may have
	// failed), whether or not a round saw it. A restart the load made is
	// not a start to report (cleared below, after the Uptime reading).
	afterLoad := d.takeRecheck()
	if afterLoad {
		d.guard.up = false
	}
	// Every statement of the round runs on one connection, bounded on the
	// server by its lock_wait_timeout.
	conn, err := db.Conn(ctx)
	if err != nil {
		d.unverifiedRound(h, now)
		return fmt.Errorf("buka sambungan MySQL: %w", err)
	}
	defer conn.Close()
	// Every round that could check and (when needed) put the flags on ends
	// with the promote lock marker step (spec 5.3 item 4), after the flags and
	// the lift lock of the round are done with.
	markerDue := false
	defer func() {
		if markerDue {
			d.guardQuarantineMarker(ctx, db, now)
		}
	}()
	if _, err := conn.ExecContext(ctx, "SET SESSION lock_wait_timeout = "+strconv.Itoa(guardLockWaitTimeout)); err != nil {
		d.unverifiedRound(h, now)
		return fmt.Errorf("SET SESSION lock_wait_timeout: %w", err)
	}
	// A restart between two rounds is a transition too.
	var name string
	var uptime int64
	if err := conn.QueryRowContext(ctx, "SHOW GLOBAL STATUS LIKE 'Uptime'").Scan(&name, &uptime); err != nil {
		d.unverifiedRound(h, now)
		return fmt.Errorf("baca Uptime: %w", err)
	}
	// Same run of mysqld: Uptime grew by the (monotonic) time since the
	// last reading, give or take a second of rounding each way.
	at := time.Now()
	expected := d.qUptime + int64(at.Sub(d.qUptimeAt)/time.Second)
	sameRun := uptime >= expected-mysqlUptimeSlack
	// Without an earlier reading (the first round after this agent run
	// quarantined a live server) a short Uptime is no start.
	if !sameRun && !d.qUptimeAt.IsZero() {
		d.qStartPending = true
	}
	if afterLoad {
		d.qStartPending = false
	}
	d.qUptime, d.qUptimeAt = uptime, at
	var sro, ro bool
	var initFile sql.NullString
	if err := conn.QueryRowContext(ctx, "SELECT @@global.super_read_only, @@global.read_only, @@global.init_file").Scan(&sro, &ro, &initFile); err != nil {
		d.unverifiedRound(h, now)
		return fmt.Errorf("baca super_read_only: %w", err)
	}
	off := !NoWrites(ro, sro)
	if !off && d.guard.up && sameRun {
		d.checkedRound()
		markerDue = true
		return nil
	}

	release, free, openErr := d.liftGate().tryGuard()
	if openErr != nil {
		// No lift of this agent is open and the lock file cannot be
		// opened: no legitimate lift is proved, so the round goes on as
		// with the lock free; it ends no streak of rounds that could not
		// check (checked).
		d.guardLockUnopenable(now, openErr)
		free = true
	}
	checked := func() {
		if openErr == nil {
			d.checkedRound()
		}
	}
	loading := false
	if src, first, ok := d.deferringToRebuild(); ok {
		loading = true
		if first {
			d.log("quarantine guard deferring: a rebuild load from the pinned source is running", "source", src)
		}
	}
	if !free || loading {
		// A legitimate lift may be open: super_read_only is its own;
		// read_only stays on throughout any lift.
		release()
		checked()
		d.guard.up = false
		if !AppsWrite(ro) {
			return nil
		}
		d.noteWritableAfterLoad()
		// Bounded (rule S): it can queue behind a MySQL lock. No writer is
		// killed: the lift it repairs is a legitimate one.
		admin := d.adminOrNil(ctx)
		if err := boundedExec(ctx, conn, admin, lockROGlobalStmt, time.Duration(guardLockWaitTimeout)*time.Second,
			flagSettle(admin, "read_only", true)); err != nil {
			return fmt.Errorf("pasang lagi read_only selagi baca-saja dibuka: %w", err)
		}
		d.warn("quarantined server: read_only was off during a lift of read-only; put back on")
		d.relock(h, now, proto.QuarantineWhileRunning)
		return nil
	}
	// The guard's put-back in the S5 order (spec 6.10), bounded on the
	// server by the round's lock_wait_timeout and ended if its client gives
	// up (S2).
	err = d.relockS5(ctx, conn, persistStatements, time.Duration(guardLockWaitTimeout)*time.Second)
	release()
	if err != nil {
		if off {
			// Read off and not locked again: the server may be writable.
			d.noteWritableAfterLoad()
			d.unverifiedRound(h, now)
		} else {
			// Both read on: retried next round, it costs nothing.
			checked()
		}
		return err
	}
	checked()
	d.startLockProved = true
	d.guard.up = true
	markerDue = true
	if off {
		d.noteWritableAfterLoad()
	}
	if d.qStartPending {
		d.qStartPending = false
		d.reportQuarantineStart(h, at, off, initFile.String, uptime)
		// The start lock's answer follows the start just judged (and kept)
		// in this round, not a minute later.
		d.checkStartLock(ctx, h, now, true)
	} else if off {
		d.warn("quarantined server was writable while MySQL ran; read-only put back on")
		d.relock(h, now, proto.QuarantineWhileRunning)
	}
	if !off && !d.quarantinePending {
		return nil
	}
	d.quarantinePending = false
	src := ""
	if host, port, ok := d.pins.Source(); ok {
		src = net.JoinHostPort(host, fmt.Sprint(port))
	}
	d.warn("quarantine in effect: read-only on", "new_source", src, "flags_put_back", off)
	d.qNotice = &proto.QuarantinedEvent{NewSource: src}
	return nil
}

// guardQuarantineMarker is the marker step of a quarantine guard round that
// found MySQL answering and both flags on (spec 5.3 item 4). A keep bit that
// reads true leaves the marker alone. A bit that is missing (an older agent's
// pin included) or unreadable keeps nothing: the marker is read first, and
// only a lock marker, or a marker that cannot be read, is replaced by
// dbp-nobody (through the lift gate, under the lock file's flock); dbp-nobody
// and no marker are left, so a normal round neither writes nor lifts. A round
// that finds a lift open, or a rebuild load running (its end writes
// dbp-nobody itself), leaves it to the next one. Nothing here fails the round:
// an error is logged and the next round asks again. The caller holds
// promoteMu.
func (d *Driver) guardQuarantineMarker(ctx context.Context, db *sql.DB, now time.Time) {
	keep, err := d.pins.QuarantineKeepsMarker()
	if err != nil {
		d.warnLimited("quarantine guard cannot read the keep bit; the promote lock marker is not kept", "err", err)
		keep = false
	}
	if keep {
		d.qMarkFails, d.qMarkNext = 0, time.Time{}
		return
	}
	rctx, cancel := context.WithTimeout(ctx, markerStartTimeBudget)
	m, rerr := readOwnMarker(rctx, db)
	cancel()
	if _, noAccount := rerr.(errNoReplAccount); noAccount {
		// No dbpanel_cek account: no marker can exist and none can be
		// written; nothing to reset, nothing to lift for.
		d.qMarkFails, d.qMarkNext = 0, time.Time{}
		return
	}
	if rerr == nil && m.Kind != markerLock {
		d.qMarkFails, d.qMarkNext = 0, time.Time{}
		return
	}
	if d.rebuildMarked() {
		return
	}
	if now.Before(d.qMarkNext) {
		// A write that failed is asked again only after its back-off, so
		// that a cause that cannot be cured by itself costs a read, not a
		// lift, every round.
		return
	}
	release, free, openErr := d.liftGate().tryGuard()
	release()
	if openErr == nil && !free {
		return
	}
	if err := d.markNobodyQuarantined(ctx, db); err != nil {
		d.qMarkFails++
		d.qMarkNext = now.Add(markerBackoff(d.qMarkFails))
		d.warnLimited("quarantine guard: promote lock marker not reset to dbp-nobody; asking again later",
			"marker_read_err", rerr, "err", err, "retry_at", d.qMarkNext)
		return
	}
	d.qMarkFails, d.qMarkNext = 0, time.Time{}
	d.warnLimited("quarantine guard: promote lock marker reset to dbp-nobody", "marker_read_err", rerr)
}

// markerBackoff is the wait before the guard asks again after its nth failed
// marker write in a row: one minute, doubling, at most unverifiedRepeat (ten
// minutes). A stale lock marker is therefore tried again at least every ten
// minutes for as long as it stands, whenever its cause has been fixed.
func markerBackoff(fails int) time.Duration {
	w := time.Minute
	for i := 1; i < fails && w < unverifiedRepeat; i++ {
		w *= 2
	}
	return min(w, unverifiedRepeat)
}

// Rounds of the guard that could not check the flags (guardQuarantined,
// step 6): reported once unverifiedRounds come in a row, then at most once
// per unverifiedRepeat while it lasts.
const (
	unverifiedRounds = 3
	unverifiedRepeat = 10 * time.Minute
)

// unverifiedRound counts a round that could not check the flags; at
// unverifiedRounds in a row, with the lift lock free, no load mark and no
// refused logins expected, it reports unverified and records the server as
// writable since the load. The caller holds promoteMu.
func (d *Driver) unverifiedRound(h Host, now time.Time) {
	d.qUnverified++
	if d.qUnverified < unverifiedRounds {
		return
	}
	if !d.qUnverifiedAt.IsZero() && now.Sub(d.qUnverifiedAt) < unverifiedRepeat {
		return
	}
	release, free, openErr := d.liftGate().tryGuard()
	release()
	if openErr != nil {
		// No lift of this agent is open: an unopenable lock file proves
		// no legitimate lift (ruling D54).
		d.guardLockUnopenable(now, openErr)
		free = true
	}
	if !free || d.rebuildMarked() || d.expectingRefusal() {
		return
	}
	d.qUnverifiedAt = now
	d.noteWritableAfterLoad()
	d.warn("quarantine guard could not check read-only for several rounds", "rounds", d.qUnverified)
	d.relock(h, now, proto.QuarantineWhileUnverified)
}

// serverRefusedLogin reports whether the MySQL server itself answered a
// login with an error (a refused password, a locked account, too many
// connections, …): for the guard's three-round rule that is a login
// refused (ruling D24). Only transport failures (nothing listening, a
// timeout, no socket) mean MySQL did not answer at all. LoginRefused is
// narrower (1045, 1698) and has other callers.
func serverRefusedLogin(err error) bool {
	var me *drv.MySQLError
	return errors.As(err, &me)
}

// guardLockUnopenable logs that the guard could not open the lift lock
// file, at most once per unverifiedRepeat so a broken disk does not flood
// the journal. The caller holds promoteMu.
func (d *Driver) guardLockUnopenable(now time.Time, err error) {
	if !d.qLockOpenAt.IsZero() && now.Sub(d.qLockOpenAt) < unverifiedRepeat {
		return
	}
	d.qLockOpenAt = now
	if d.Logger != nil {
		d.Logger.Error("quarantine guard cannot open the lift lock file; read-only is put back as if no lift were open",
			"file", d.liftLockPath(), "err", err)
	}
}

// checkedRound ends a streak of rounds that could not check the flags.
func (d *Driver) checkedRound() {
	d.qUnverified, d.qUnverifiedAt = 0, time.Time{}
}

// relock reports a relock (relocked); nil reports nothing.
func (d *Driver) relock(h Host, now time.Time, while string) {
	if d.relocked != nil {
		d.relocked(h, now, while)
	}
}

// Resolver lookups of the seen check; tests replace them.
var (
	lookupIP = func(ctx context.Context, host string) ([]net.IP, error) {
		return net.DefaultResolver.LookupIP(ctx, "ip", host)
	}
	lookupAddr = func(ctx context.Context, addr string) ([]string, error) {
		return net.DefaultResolver.LookupAddr(ctx, addr)
	}
)

// seenAddr resolves host once (an IP address is itself) and returns the
// first of its addresses the replicas-seen file at path holds in a form
// the processlist of this server shows a replica's host in (a Binlog Dump
// thread's HOST without its port, as RecordReplicas stores it): the
// address itself (skip_name_resolve), else a name the address resolves
// back to and that resolves forward to the same address again (MySQL's
// own forward-confirmed reverse lookup, e.g. localhost for 127.0.0.1).
// The caller reads the new master at that address, so a name that also
// resolves to another server, or resolves differently on the next
// lookup, is never read there; an unconfirmed reverse name never
// matches. Names compare case-insensitively. The port is not checked: a
// dump thread's processlist port is the replica's ephemeral client port.
func seenAddr(ctx context.Context, path, host string) (string, bool, error) {
	seen, err := readSeen(path)
	if err != nil || len(seen) == 0 {
		return "", false, err
	}
	hosts := make([]string, 0, len(seen))
	for h := range seen {
		hosts = append(hosts, h)
	}
	ip, ok := matchAddr(ctx, host, hosts)
	return ip, ok, nil
}

// matchAddr resolves host once (an IP address is itself) and returns the
// first of its addresses that one of shown (processlist host forms)
// names: the address itself, else a forward-confirmed reverse name of it
// (confirmedNames). Names compare case-insensitively.
func matchAddr(ctx context.Context, host string, shown []string) (string, bool) {
	ip, ok, _ := matchAddrChecked(ctx, host, shown)
	return ip, ok
}

// matchAddrChecked is matchAddr that, without a match, also reports the
// lookup that failed when "no match" rests on it: host's own forward
// lookup, or, with a name among shown, a reverse or confirming lookup.
func matchAddrChecked(ctx context.Context, host string, shown []string) (string, bool, error) {
	has := func(s string) bool {
		for _, e := range shown {
			if strings.EqualFold(e, s) {
				return true
			}
		}
		return false
	}
	ips := []net.IP{net.ParseIP(host)}
	var forward, reverse error
	if ips[0] == nil {
		rctx, cancel := context.WithTimeout(ctx, peerTimeout)
		ips, forward = lookupIP(rctx, host)
		cancel()
	}
	for _, ip := range ips {
		if has(ip.String()) {
			return ip.String(), true, nil
		}
	}
	for _, ip := range ips {
		names, err := confirmedNames(ctx, ip)
		if err != nil {
			reverse = err
		}
		for _, n := range names {
			if has(n) {
				return ip.String(), true, nil
			}
		}
	}
	if forward != nil {
		return "", false, forward
	}
	if slices.ContainsFunc(shown, func(s string) bool { return net.ParseIP(s) == nil }) {
		return "", false, reverse
	}
	return "", false, nil
}

// dialAt is c read at addr (a verified address of c.Host), the name kept
// for TLS verification.
func dialAt(c proto.PeerCred, addr string) proto.PeerCred {
	if addr != "" && addr != c.Host {
		c.Host, c.ServerName = addr, c.Host
	}
	return c
}

// confirmedNames are the reverse names of ip that resolve back to ip; the
// error is a lookup that could not be made. An answer that there is no such
// name (IsNotFound) is an answer, not an error.
func confirmedNames(ctx context.Context, ip net.IP) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, peerTimeout)
	defer cancel()
	var failed error
	note := func(err error) {
		if de, ok := errors.AsType[*net.DNSError](err); err != nil && (!ok || !de.IsNotFound) {
			failed = err
		}
	}
	names, err := lookupAddr(ctx, ip.String())
	note(err)
	var out []string
	for _, n := range names {
		n = strings.TrimSuffix(n, ".")
		fwd, err := lookupIP(ctx, n)
		note(err)
		if slices.ContainsFunc(fwd, ip.Equal) {
			out = append(out, n)
		}
	}
	return out, failed
}

// settleRebuilt is Pins.settleRebuilt under promoteMu (the guard reads the
// role under it): after a successful mysql.configureReplication toward the
// pinned source, a quarantined server becomes a replica. From then on the
// guard's quarantine branch (read-only put back on every MySQL restart)
// stops applying and the replica's rules do; a quarantine report still
// waiting for MySQL is dropped. The data must have been replaced first: a
// dumpFrom or cloneFrom from that source succeeded in this agent run
// (loadedFrom); without it the pin stays quarantined, the agent logs why
// and the command fails (errNoLoadRecord), so a configureReplication alone
// never ends a quarantine with the leftover data unchecked. After a dump the agent also lists the
// databases on the server now: one that was not copied from the source
// (loadCopy.notCopied) keeps the quarantine and the approval, and the
// command answers errNotReplaced. The quarantine is kept with T7
// (errWritableSinceLoad) when the guard found the server writable, or could
// not check it, since the load began (writableAfterLoad), or when the
// flags, read under the lift lock right before the end, are not both on
// (a read that could not be made answers errFlagsUnread instead, and so does
// a marker step that could not open MySQL to check the lock marker);
// while a dbpanel agent command holds that lock it answers T12
// (ErrLiftHeldByCommand), and when the lock file cannot be opened it names
// the file and the cause (errLiftLockUnopenable). Once settled, the rebuild request and approval
// are removed, and so is the leftover set (forgetLeftover).
func (d *Driver) settleRebuilt(ctx context.Context, host string, port int) error {
	d.promoteMu.Lock()
	defer d.promoteMu.Unlock()
	if !d.pins.quarantinedUnder(host, port) {
		return nil
	}
	source := net.JoinHostPort(host, fmt.Sprint(port))
	copied, ok := d.loadedFrom(host, port)
	if !ok {
		if d.Logger != nil {
			d.Logger.Warn("quarantine kept: replication points at the pinned source, but no dump or clone from it "+
				"succeeded in this agent run", "source", source)
		}
		return errNoLoadRecord
	}
	// The guard found the server writable, or could not check it, since
	// the load began: what the load copied proves nothing any more.
	if d.writableAfterLoad() {
		if d.Logger != nil {
			d.Logger.Warn("quarantine kept: the server was writable or unchecked since the load", "source", source)
		}
		return errWritableSinceLoad
	}
	if !copied.whole {
		left, err := d.databasesNotCopied(ctx, copied)
		var incomplete *errListIncomplete
		if errors.As(err, &incomplete) {
			if d.Logger != nil {
				d.Logger.Warn("quarantine kept: the database listing cannot be proved complete", "source", source,
					"err", incomplete.cause)
			}
			return incomplete
		}
		if err != nil {
			return fmt.Errorf("sumber replikasi sudah diatur, tetapi daftar database di server ini tidak bisa dibaca; "+
				"karantina tidak diakhiri: %w", err)
		}
		if len(left) > 0 {
			if d.Logger != nil {
				d.Logger.Warn("quarantine kept: databases not copied from the pinned source remain", "source", source,
					"databases", left)
			}
			return notReplaced(source, copied, left)
		}
	}
	// The copy may have brought a lock marker (or left this server's own):
	// it is dbp-nobody, or no marker can exist, before the quarantine ends
	// and the guard stops looking (spec 5.3 item 5).
	if err := d.settleMarkerStep(ctx); err != nil {
		var unread *errFlagsUnread
		if errors.As(err, &unread) {
			if d.Logger != nil {
				d.Logger.Warn("quarantine kept: the settle cannot check the promote lock marker", "source", source,
					"err", unread.cause)
			}
			return unread
		}
		if d.Logger != nil {
			d.Logger.Warn("quarantine kept: the promote lock marker cannot be reset to dbp-nobody", "source", source, "err", err)
		}
		return err
	}
	// Read the flags under the lift lock, right before the quarantine
	// ends: a lift by a dbpanel agent command is waited for (T12, retried
	// by the operator); flags read and not both on are T7, a read that
	// could not be made is F2 (retried by the operator).
	release, free, openErr := d.liftGate().tryGuard()
	defer release()
	if openErr != nil {
		if d.Logger != nil {
			d.Logger.Warn("quarantine kept: the lift lock file cannot be opened", "source", source, "err", openErr)
		}
		return errLiftLockUnopenable(d.liftLockPath(), openErr)
	}
	if !free {
		return ErrLiftHeldByCommand
	}
	if err := d.flagsOnNow(ctx); err != nil {
		var unread *errFlagsUnread
		if errors.As(err, &unread) {
			if d.Logger != nil {
				d.Logger.Warn("quarantine kept: the settle cannot read the read-only flags", "source", source,
					"err", unread.cause)
			}
			return unread
		}
		if d.Logger != nil {
			d.Logger.Warn("quarantine kept: read-only is not on as the settle reads it", "source", source, "err", err)
		}
		return errWritableSinceLoad
	}
	// A named exception to the binding lock order (ruling R286): here the
	// lift lock is held before the lock file's flock (then Pins.mu), where
	// the order puts the flock first. It predates that order and stays:
	// promoteMu, held here, does not keep every flock holder out (root's CLI,
	// refuseArmedOpen and nobodyBeforeLock take the flock without it), so the
	// worst case, against one that holds the flock and waits for the lift
	// lock, is a mutual wait of at most lockFlockWait (10 s), after which this
	// call fails closed: the server stays quarantined and read-only, and "Ulangi dari
	// tahap ini" retries the rebuild end.
	settled, err := d.pins.settleRebuilt(host, port)
	if err != nil {
		var kept *PromoteRecordKeptError
		if errors.As(err, &kept) {
			return err
		}
		return fmt.Errorf("sumber replikasi sudah diatur, tetapi pin peran replica gagal ditulis: %w", err)
	}
	if !settled {
		return nil
	}
	d.quarantinePending = false
	// The marker step above read the marker settled: a record of an earlier
	// load of this server is satisfied too.
	if d.loadsRunning.Load() == 0 {
		if err := d.pins.ClearLoadMarkerPending(""); err != nil && d.Logger != nil {
			d.Logger.Warn("load marker record not removed after the rebuild", "err", err)
		}
	}
	// The rebuild replaced what a hold kept only in memory was about
	// (settleRebuilt removed the records): the guard must not write it back.
	d.pendingHold.Store(nil)
	d.log("quarantine ended: rebuilt as a replica of its pinned source", "source", source)
	d.clearStartResult()
	// The note of a candidate that may have opened while this server was
	// master (R280 I-2): the data now comes from the new master, and the
	// Claimed lock files went with the role write. A note that cannot be
	// removed is logged and still stands (P466 names the exit).
	if err := d.pins.removeLeftoverNote(); err != nil && d.Logger != nil {
		d.Logger.Error("leftover-candidate note not removed after the rebuild", "err", err)
	}
	// The approval was for this rebuild; the quarantine ends whether or
	// not its files go (a replica never asks for them).
	if err := d.pins.ClearRebuild(); err != nil && d.Logger != nil {
		d.Logger.Error("rebuild approval files not removed after the rebuild", "err", err)
	}
	// What the old master held was replaced: the leftover set bounds no
	// salvage any more. A file left behind is logged, not a failure: a
	// replica refuses mysql.salvage, and the role write above removed the
	// quarantine id the file carries, so no later quarantine takes it
	// (lastLeftover).
	if _, err := d.forgetLeftover(); err != nil && d.Logger != nil {
		d.Logger.Error("leftover set file not removed after the rebuild", "err", err)
	}
	return nil
}

// textSettleMarkerKept (P339, not in the spec): the settle of a rebuilt server
// found its promote lock marker a lock marker, or unreadable, and could not
// replace it with dbp-nobody. The pin stays quarantined. Argument: why.
const textSettleMarkerKept = `Data server ini sudah disalin ulang, tetapi tanda kunci promote di MySQL server ini masih tanda kunci atau tidak terbaca, dan agent tidak berhasil menggantinya dengan dbp-nobody (%v), jadi server ini tetap dikarantina. Perbaiki sebabnya, lalu ulangi pekerjaan yang tadi gagal: tekan "Ulangi dari tahap ini" di halaman pekerjaan itu, atau mulai lagi dari halaman server ini dengan tombol yang tadi dipakai ("Bangun ulang sebagai replika" atau "Resync ulang")`

// textLoadKeepBitKept (P340, not in the spec): a rebuild's load did not start
// because the keep bit could not be removed first; nothing was changed.
// Argument: why.
const textLoadKeepBitKept = `bit tanda kunci promote di server ini tidak bisa dihapus sebelum salinan dimuat (%v); tidak ada yang diubah di server ini. Perbaiki sebabnya, lalu tekan "Ulangi dari tahap ini"`

// settleMarkerStep makes sure the promote lock marker of the rebuilt server
// is dbp-nobody or that none can exist, before settleRebuilt ends the
// quarantine. It reads the marker first: dbp-nobody, none, and a server with
// no replication account are left alone (no write, no lift). A server whose
// login cannot be made here, or that has no host, was not checked: the step
// answers F2 (*errFlagsUnread: nothing ended, nothing changed, retry) and the
// quarantine does not end in that round, even if a later open would work. The
// caller holds promoteMu.
func (d *Driver) settleMarkerStep(ctx context.Context) error {
	h, err := d.host()
	if err != nil {
		return &errFlagsUnread{cause: err}
	}
	db, err := openAdmin(ctx, h)
	if err != nil {
		return &errFlagsUnread{cause: err}
	}
	defer db.Close()
	rctx, cancel := context.WithTimeout(ctx, markerStartTimeBudget)
	m, rerr := readOwnMarker(rctx, db)
	cancel()
	if _, noAccount := rerr.(errNoReplAccount); noAccount || (rerr == nil && m.Kind != markerLock) {
		return nil
	}
	if err := d.markNobodyQuarantined(ctx, db); err != nil {
		return fmt.Errorf(textSettleMarkerKept, cutText(err.Error(), maxPeerErr))
	}
	return nil
}

// flagsOnNow reads read_only and super_read_only; nil only when both are
// on. A read that could not be made (no host, no login, a failed query)
// is an *errFlagsUnread: it says nothing about the flags.
func (d *Driver) flagsOnNow(ctx context.Context) error {
	h, err := d.host()
	if err != nil {
		return &errFlagsUnread{cause: err}
	}
	ctx, cancel := context.WithTimeout(ctx, settleListTimeout)
	defer cancel()
	db, err := openAdmin(ctx, h)
	if err != nil {
		return &errFlagsUnread{cause: err}
	}
	defer db.Close()
	var sro, ro bool
	if err := db.QueryRowContext(ctx, "SELECT @@global.super_read_only, @@global.read_only").Scan(&sro, &ro); err != nil {
		return &errFlagsUnread{cause: fmt.Errorf("baca super_read_only: %w", err)}
	}
	if !NoWrites(ro, sro) {
		return fmt.Errorf("read_only=%v super_read_only=%v", ro, sro)
	}
	return nil
}

// errFlagsUnread is the settle's answer (F2) when it could not read the
// flags right before the end, or could not open MySQL in its marker step to
// check the lock marker: unlike T7 it proves nothing about the
// server, nothing is recorded, and "Ulangi dari tahap ini" works once
// MySQL answers again.
type errFlagsUnread struct{ cause error }

func (e *errFlagsUnread) Error() string {
	return fmt.Sprintf(`kunci baca-saja server ini tidak bisa diperiksa sebelum karantina diakhiri (%v); karantina `+
		`tidak diakhiri dan tidak ada yang diubah. Tekan "Ulangi dari tahap ini"`, e.cause)
}

// databasesNotCopied lists the local MySQL's non-system databases and
// returns those copied does not account for.
func (d *Driver) databasesNotCopied(ctx context.Context, copied loadCopy) ([]string, error) {
	h, err := d.host()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, settleListTimeout)
	defer cancel()
	db, err := openAdmin(ctx, h)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	present, err := completeUserDatabases(ctx, db)
	if err != nil {
		return nil, err
	}
	return copied.notCopied(present), nil
}

// errNoLoadRecord fails a configureReplication that could not end the
// quarantine for want of a copy from the source in this agent run, so the
// panel's job does not look finished (role and approval are unchanged).
var errNoLoadRecord = errors.New("sumber replikasi sudah diatur, tetapi server ini tetap dikarantina: agent tidak punya " +
	"catatan salinan data dari bangun ulang ini (misalnya karena agent dimulai ulang di tengah jalan). Mulai lagi Bangun " +
	"ulang sebagai replika dari panel; tombol \"Ulangi dari tahap ini\" pada pekerjaan ini tidak cukup, karena salinan " +
	"data harus diulang.")

// errWritableSinceLoad (T7) keeps the quarantine when the server was
// writable, or could not be checked, since the last load began, or its
// flags are not both on as the settle reads them.
var errWritableSinceLoad = errors.New("server ini sempat tidak terkunci selama atau sesudah salinan data; karantina " +
	"tidak diakhiri. Mulai lagi Bangun ulang sebagai replika dari panel; tombol \"Ulangi dari tahap ini\" tidak " +
	"cukup, karena salinan data harus diulang.")

// guardLockWaitTimeout is the guard's session lock_wait_timeout in seconds:
// its statements wait behind LOCK TABLES … WRITE or a running write at
// most this long, on the server (X4); tests shorten it.
var guardLockWaitTimeout = 10

// settleListTimeout bounds the database listing settleRebuilt does under
// promoteMu.
const settleListTimeout = 30 * time.Second
