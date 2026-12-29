package mysql

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/recovered"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The promote lock on a master (spec 5.1): mysql.lockForPromote makes the
// master read-only for the promotion of one connected replica, the guard
// (GuardTick, run by the monitor's guard loop every monitor.GuardEvery)
// ends the lock
// at its deadline, and mysql.unlockPromote cancels it before then. The
// guard never opens writes while the candidate may already be a master:
// it opens them only after reading the candidate read-only twice, a grace
// apart, and then reading, with the same account, every other replica the
// lock lists as readable when it was set (PromoteLock.Readable,
// readableAtLock). One that is writable and holds this server's
// transactions was promoted instead of the candidate (an emergency
// promotion while the lock stood), and the guard quarantines this server
// under it rather than open it. One that cannot be read now may be such a
// master out of reach: the lock stays, and is read again every
// lockRecheck, until every listed replica reads read-only or "dbpanel agent
// forget-replica" drops it. It quarantines this server too once the
// candidate is writable and holds this server's transactions; otherwise
// the lock stays. The replicas that did not answer when the lock was set
// are read once more too (promote_unanswered.go). "Read-only" is both flags ON (NoWrites) and "writable"
// is read_only OFF (AppsWrite, whatever super_read_only says); a server
// with read_only ON and super_read_only OFF is neither, and keeps the
// lock. A lock set by the local CLI (CLILockCandidate) is never touched.

const (
	// minLockSec and maxLockSec bound mysql.lockForPromote's timeout.
	minLockSec = 60
	maxLockSec = 3600
	// lockGrace is how long the guard waits, after reading the candidate
	// read-only at or past the deadline, before reading it again and
	// opening the master.
	lockGrace = proto.PromoteLockGrace
	// lockRecheck is how often the guard reads a candidate that is
	// unreachable (or writable without this server's transactions).
	lockRecheck = time.Minute
	// keptEvery is how often, at most, the guard reports a lock it keeps.
	keptEvery = time.Hour
	// unlockTimeout bounds the guard's unlock (MySQL opened, lock file
	// removed), which runs on its own context: never on what the replica
	// reads left of the tick's.
	unlockTimeout = 10 * time.Second
	// signRoundBudget bounds the guard's hold of the master's unlock sign:
	// the sign, the candidate's read, the listed replicas' reads (up to
	// maxLockReads, maxPeerReads at a time, peerTimeout each) and the
	// opening (unlockTimeout).
	signRoundBudget = time.Minute
	// maxPeerReads is how many replicas are read at once (readPeers).
	maxPeerReads = 16
	// maxLockReads is how many host:port reads lockForPromote makes at
	// most (recorded hosts × recorded ports); past it the lock is
	// refused at once (SA-4).
	maxLockReads = 64
)

const maxAddrsPerName = 8 // addresses kept per replica name at lock time (Task 20 M4)

// Emitter sends an event to the panel (the agent's connection).
type Emitter interface {
	Emit(ev proto.Event) error
}

// promoteGuard is the guard's state. The caller holds Driver.promoteMu.
type promoteGuard struct {
	// cred is the candidate's account, given by mysql.lockForPromote and
	// kept in memory only: after an agent restart the guard cannot check
	// the candidate and keeps the lock.
	cred *proto.PeerCred
	// graceAt is when the candidate was read read-only past the deadline;
	// zero when no grace runs.
	graceAt time.Time
	// nextRead is when the candidate is read next.
	nextRead time.Time
	// keptAt is when a kept lock was last reported; zero when never.
	// keptHosts are the unreadable hosts that report carried (sorted).
	// keptClaim is the claim state of the lock that report was made for
	// (Claimed, ClaimRule): a change of it sends the new reason at once.
	keptAt    time.Time
	keptHosts []string
	keptClaim string
	claimNow  string
	// up is whether MySQL answered the guard's last tick.
	up bool
	// refusedAt is when a refusal of the claim gate (or of the opening order)
	// was last logged; zero when never.
	refusedAt time.Time
}

// reset starts the guard over for a lock whose candidate's account is
// cred (nil: none). Whether MySQL was up is kept.
func (g *promoteGuard) reset(cred *proto.PeerCred) {
	*g = promoteGuard{cred: cred, up: g.up}
}

// armGuard gives the guard the candidate's account for the current lock.
func (d *Driver) armGuard(c proto.PeerCred) {
	d.promoteMu.Lock()
	defer d.promoteMu.Unlock()
	d.guard.reset(&c)
}

func (d *Driver) registerPromote(reg *commands.Registry) {
	reg.Register("mysql.lockForPromote", func(ctx context.Context, params json.RawMessage) (any, error) {
		var p proto.LockForPromoteParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &commands.ParamError{Msg: "parameter tidak valid: " + err.Error()}
		}
		if err := validatePeer(&p.Candidate, "mysql.lockForPromote", "kandidat:"); err != nil {
			return nil, err
		}
		if p.TimeoutSec < minLockSec || p.TimeoutSec > maxLockSec {
			return nil, &commands.ParamError{Msg: fmt.Sprintf("batas waktu kunci harus antara %d dan %d detik", minLockSec, maxLockSec)}
		}
		if err := d.allow("mysql.lockForPromote", p); err != nil {
			return nil, err
		}
		if err := d.requireMaster("mysql.lockForPromote"); err != nil {
			return nil, err
		}
		h, err := d.host()
		if err != nil {
			return nil, err
		}
		if err := d.checkCA(p.Candidate.SSLCA); err != nil {
			return nil, err
		}
		d.promoteMu.Lock()
		defer d.promoteMu.Unlock()
		res, err := d.lockForPromote(ctx, h, p)
		if err != nil {
			return nil, err
		}
		d.log("mysql locked for promotion", "candidate", peerKey(p.Candidate), "deadline", res.Deadline)
		return res, nil
	})

	reg.Register("mysql.holdCandidate", func(ctx context.Context, _ json.RawMessage) (any, error) {
		if err := d.allow("mysql.holdCandidate", nil); err != nil {
			return nil, err
		}
		h, err := d.host()
		if err != nil {
			return nil, err
		}
		d.promoteMu.Lock()
		defer d.promoteMu.Unlock()
		res, err := d.holdCandidate(ctx, h)
		if err != nil {
			return nil, err
		}
		d.log("mysql candidate held", "held_since", res.HeldSince)
		return res, nil
	})

	reg.Register("mysql.unlockPromote", func(ctx context.Context, params json.RawMessage) (any, error) {
		var p proto.UnlockPromoteParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &commands.ParamError{Msg: "parameter tidak valid: " + err.Error()}
		}
		if err := validatePeer(&p.Candidate, "mysql.unlockPromote", "kandidat:"); err != nil {
			return nil, err
		}
		// A field that is sent empty is not the same as no field.
		var sent map[string]json.RawMessage
		_ = json.Unmarshal(params, &sent)
		var approved *string
		if _, ok := sent["candidate_gtid"]; ok {
			if err := validApprovedSet(p.CandidateGTID); err != nil {
				return nil, err
			}
			approved = &p.CandidateGTID
		}
		if err := d.allow("mysql.unlockPromote", p); err != nil {
			return nil, err
		}
		if err := d.requireMaster("mysql.unlockPromote"); err != nil {
			return nil, err
		}
		h, err := d.host()
		if err != nil {
			return nil, err
		}
		if err := d.checkCA(p.Candidate.SSLCA); err != nil {
			return nil, err
		}
		d.promoteMu.Lock()
		defer d.promoteMu.Unlock()
		if err := d.unlockPromote(ctx, h, p.Candidate, approved); err != nil {
			return nil, err
		}
		d.log("mysql promotion lock cancelled", "candidate", peerKey(p.Candidate))
		return nil, nil
	})
}

// requireMaster refuses cmd unless this server is pinned master.
func (d *Driver) requireMaster(cmd string) error {
	role := "unassigned"
	if d.pins != nil {
		role = d.pins.Role()
	}
	if role == roleMaster {
		return nil
	}
	return &commands.ParamError{Msg: fmt.Sprintf("perintah %s hanya untuk server yang dipin sebagai master; server ini dipin sebagai %s", cmd, role)}
}

// lockForPromote locks the master for p's candidate, which must have a
// Binlog Dump thread on it now and accept p's credential (read with
// ReadPeer at the matched address). The caller holds promoteMu.
func (d *Driver) lockForPromote(ctx context.Context, h Host, p proto.LockForPromoteParams) (proto.LockForPromoteResult, error) {
	var res proto.LockForPromoteResult
	key := peerKey(p.Candidate)
	// Under a note (R278, R280) no new lock is taken: a second candidate
	// could open beside the one that may have opened (P465). Read again under
	// the flock by the preflight.
	if pe := d.refuseLockUnderNote(LeftoverNoteLockPromote(key)); pe != nil {
		return res, pe
	}
	if l, locked, err := d.pins.ReadLock(); err != nil {
		// P58 (not in the spec): MySQL may be locked already (a lock-master lock whose file
		// broke since); what is certain is that no new lock is taken.
		return res, &commands.ParamError{Msg: fmt.Sprintf("kunci promosi tidak bisa dibaca, jadi kunci baru tidak dipasang: %v", err)}
	} else if locked {
		return res, lockStandsRefusal(l)
	}
	db, err := openAdmin(ctx, h)
	if err != nil {
		return res, err
	}
	defer db.Close()
	addr, ok, err := candidateConnected(ctx, db, p.Candidate.Host)
	if err != nil {
		return res, err
	}
	if !ok {
		return res, &commands.ParamError{Msg: fmt.Sprintf(
			"kandidat %s tidak sedang tersambung ke master ini sebagai replika (tidak ada thread Binlog Dump dari alamatnya); master tidak dikunci", key)}
	}
	// The candidate is a replica from now on whatever the monitor has seen:
	// record every replica connected now (hosts and ports), and the
	// candidate's matched address even when its thread is gone by now,
	// before the lock is written. A failed record never fails the lock.
	beforeLockRecord()
	seenHosts, seenPorts, err := d.observeReplicas(ctx, db, d.now(), addr)
	if err != nil && d.Logger != nil {
		d.Logger.Warn("replicas seen not recorded at promote lock", "err", err)
	}
	// The credential must log in to the candidate now: unlockPromote, the
	// guard, the quarantine and the repoints all read it with this
	// account, and a wrong one would only show after writes moved.
	cst := readPeer(ctx, dialAt(p.Candidate, addr), peerTimeout)
	if !cst.Reachable {
		return res, &commands.ParamError{Msg: fmt.Sprintf(
			"kandidat %s tidak bisa dibaca dengan login pemeriksaan (%s); periksa akun %s dan sandinya di kandidat. Master tidak dikunci",
			key, cst.Err, p.Candidate.User)}
	}
	ports, fullAt := d.recordedPorts(seenPorts)
	if !fullAt.IsZero() {
		// A replica's port was not recorded: the reads below would miss
		// it, and the guard would open writes past it.
		return res, &commands.ParamError{Msg: fmt.Sprintf("daftar port replika %s penuh (%d port; port lain tidak masuk daftar sejak %s), "+
			"jadi tidak semua replika bisa dibaca; master tidak dikunci. Periksa berkas itu, lalu jalankan di server ini: "+
			"sudo dbpanel agent forget-replica-port semua (port replika yang tersambung masuk daftar lagi dalam beberapa detik). "+
			textLockPortsFullAgain,
			d.seenPortsPath(), maxSeenPorts, fullAt.Local().Format(time.RFC3339))}
	}
	targets := lockReadTargets(p.Candidate, addr, p.Candidate.Port, d.recordedHosts(seenHosts), ports)
	if len(targets) > maxLockReads {
		return res, &commands.ParamError{Msg: fmt.Sprintf("terlalu banyak replika di daftar untuk dibaca sebelum master dikunci "+
			"(%d pembacaan host:port, paling banyak %d); master tidak dikunci. Hapus replika yang sudah tidak dipakai dengan: "+
			"sudo dbpanel agent forget-replica <host> (daftar replika %s) dan port yang tidak dipakai dengan: "+
			"sudo dbpanel agent forget-replica-port <port> (daftar port replika %s)",
			len(targets), maxLockReads, d.seenPath(), d.seenPortsPath())}
	}
	rctx, cancel := context.WithTimeout(ctx, lockReadBudget)
	readable, readableAt, refused, unanswered := readReachableAt(rctx, targets, net.JoinHostPort(addr, strconv.Itoa(p.Candidate.Port)))
	rerr := rctx.Err()
	cancel()
	if err := ctx.Err(); err != nil {
		// The reads did not all finish: a list cut short would let the
		// guard open writes past a replica it never tried.
		return res, fmt.Errorf("replika lain belum selesai dibaca (%w); master tidak dikunci", err)
	}
	if rerr != nil {
		return res, &commands.ParamError{Msg: fmt.Sprintf("replika lain belum selesai dibaca dalam %s; master tidak dikunci. "+
			"Replika yang terdaftar ada di %s dan %s; hapus yang sudah tidak dipakai dengan: sudo dbpanel agent forget-replica <host>",
			lockReadBudget, d.seenPath(), d.seenPortsPath())}
	}
	if len(refused) > 0 {
		// AG2-5 (P405): a listed replica answered and refused the read, so
		// the agent cannot tell it from a replica opened by a promote.
		// Refused here, before the lock file, the marker and LockWrites:
		// nothing written, nothing sent, the master stays writable.
		if connectedRefused(ctx, refused[0], seenHosts, seenPorts) {
			return res, &commands.ParamError{Msg: textListedReplicaConnected(refused[0].Host, refused[0].Cause)}
		}
		return res, &commands.ParamError{Msg: textListedReplicaRefused(refused[0].Host, refused[0].Cause)}
	}
	// The panel reads a bad_params (or unknown_command) answer to
	// mysql.lockForPromote as "refused before the lock was written"
	// (orchestrator lockRefused) and then takes the master as never
	// locked. Every refusal above returns before the lock file is
	// written and before a lock statement is sent, and so does the one
	// for a lock found standing at the write (nothing written, nothing
	// sent); every other error from the write on goes through
	// notRefusal, so none of them can ever answer bad_params.
	res, err = d.takeLock(ctx, h, db, p, key, addr, cst.ServerUUID, readable, readableAt, unanswered)
	if stands, ok := errors.AsType[*lockStandsError](err); ok {
		return res, stands.pe
	}
	return res, notRefusal(err)
}

// lockStandsRefusal refuses a new promote lock while lock l stands.
func lockStandsRefusal(l PromoteLock) *commands.ParamError {
	return &commands.ParamError{Msg: fmt.Sprintf("server ini sudah dikunci untuk promosi (kandidat %s, sampai %s); kunci baru ditolak",
		l.Candidate, l.Deadline.UTC().Format(time.RFC3339))}
}

// lockStandsError is takeLock refusing with nothing written to the lock
// file and no lock statement sent: a lock found written since
// lockForPromote read none (lock-master during the replica reads), or the
// lock marker (P310) that could not be written. It is answered as the
// refusal pe.
type lockStandsError struct{ pe *commands.ParamError }

func (e *lockStandsError) Error() string { return e.pe.Error() }

// takeLock writes the promote lock file for p's candidate (key, matched
// at addr, candUUID: its server_uuid as read, readable: the other replicas read, readableAt: the address
// each answered at) and then locks MySQL (LockWrites). The caller holds
// promoteMu.
//
// The preflight (lockPreflight), the lease, the lock marker (promote_marker.go)
// and the lock file are written inside one hold of the lock file's flock
// (WriteLockIfNoneMarked), in this order: the preflight (claim free,
// persisted_globals_load ON, no backup lock visible, a leftover -u marker
// replaced), the nonce, the lease session with the lease taken (P415 when it
// cannot be), the -u marker (64 characters, spec 6.1), then the lock file that
// keeps the nonce, the start time, the lease's connection id and ClaimRule 1
// (every lock this version writes is under the lease and the claim rule). A
// refusal before the marker (P416, P415) or a marker that cannot be written
// refuses the lock with nothing written and nothing locked, the lease closed
// (kept only while dbp-nobody could not be written back over a -u marker).
//
// The file is written only when no lock stands (WriteLockIfNoneMarked, M-5): a
// lock-master lock written during lockForPromote's reads is never
// replaced, and the lock is refused (lockStandsError) with nothing written
// or sent. When the first lock statement fails, the file is removed only
// when nothing was locked for certain (firstLockFailed, M-4); the lease is
// closed after the file is gone and the marker is back, never before (m6).
func (d *Driver) takeLock(ctx context.Context, h Host, db *sql.DB, p proto.LockForPromoteParams, key, addr, candUUID string, readable []string,
	readableAt map[string]string, unanswered []UnansweredPeer) (proto.LockForPromoteResult, error) {
	var res proto.LockForPromoteResult
	// The lock file first: a failure or a crash after it leaves a lock
	// the guard turns into super_read_only on its next tick, never a
	// read-only master without a lock nothing automatic would open. The
	// lock file keeps whole seconds.
	res.LockedAt = d.now().UTC().Truncate(time.Second)
	res.Deadline = res.LockedAt.Add(time.Duration(p.TimeoutSec) * time.Second)
	var lease *leaseSession
	nonce := ""
	cur, written, err := writeLock(d.pins, PromoteLock{Candidate: key, Addr: addr, Deadline: res.Deadline, Readable: readable, ReadableAt: readableAt,
		Unanswered: unanswered, CandidateUUID: candUUID}, func(l *PromoteLock) (func(), error) {
		undo, s, err := d.markWithLease(ctx, h, db, key, candUUID, l)
		lease, nonce = s, l.Nonce
		return undo, err
	})
	if refused, ok := errors.AsType[*lockStandsError](err); ok {
		// P310, P415 or P416: nothing is written and nothing is sent (see
		// markWithLease); the lease, if one was taken, goes last, and only
		// once the marker is back (closeLeaseAfterFailedLock).
		if lease != nil {
			d.closeLeaseAfterFailedLock(lease)
		}
		return res, refused
	}
	if err != nil {
		if lease != nil {
			d.closeLeaseAfterFailedLock(lease)
		}
		if stands := (*LockStandsUnsyncedError)(nil); errors.As(err, &stands) {
			return res, stands
		}
		return res, fmt.Errorf("kunci promosi gagal ditulis, master tidak dikunci: %w", err)
	}
	if !written {
		return res, &lockStandsError{pe: lockStandsRefusal(cur)}
	}
	d.guard.reset(&p.Candidate)
	for _, u := range unanswered {
		res.Unanswered = append(res.Unanswered, u.Key)
	}
	if lease != nil {
		d.setLease(lease)
	}
	// PERSIST, both flags: a MySQL restart never opens writes, not even
	// for a moment, whatever the option file says.
	locked, err := d.lockWritesOn(ctx, db, waitLockWrites)
	if !locked {
		cleared, nobodyFailed, ferr := d.firstLockFailed(ctx, db, nonce, err)
		if cleared {
			// The lock file is gone and the marker is back as far as it could
			// be: the lease goes last (m6). A -u marker that dbp-nobody could
			// not replace keeps the lease held until it is written (the
			// leftover-marker rule, spec 6.4); the lease guard then releases
			// it.
			if nobodyFailed && nonce != "" {
				d.keepLeaseUntilNobody(nonce)
			} else {
				d.dropLease()
			}
		}
		return res, ferr
	}
	if err != nil {
		// super_read_only is ON and persisted: the master is locked, now
		// and after a restart; only read_only is not stored. The lock
		// stands and is reported taken: the agent never reports "not
		// locked" while super_read_only is ON.
		d.warn("promote lock taken, but read_only not persisted", "err", err)
	}
	if err := db.QueryRowContext(ctx, "SELECT @@global.server_uuid, @@global.gtid_executed").Scan(&res.ServerUUID, &res.GTIDExecuted); err != nil {
		return res, fmt.Errorf("master sudah dikunci (kunci promosi tetap), tetapi server_uuid/gtid_executed gagal dibaca: %w", err)
	}
	return res, nil
}

// markWithLease is the mark step of takeLock, run inside the lock file's
// flock once it is known that no lock stands: the preflight, a new nonce,
// the lease session (the lease dbp-sewa-<nonce> taken with GET_LOCK, 0), the
// start time read on it, then the -u lock marker (writeLockMarker),
// and it fills l.LeaseConn and l.LeaseStart. Every refusal is a
// lockStandsError (bad_params) before anything is written or locked. The
// lease s is returned whenever one was taken and not yet handed over, also
// with an error: the caller closes it after the marker is repaired and no
// lock file stands (m6); undo does the same when the lock file cannot be
// written.
func (d *Driver) markWithLease(ctx context.Context, h Host, db *sql.DB, key, candUUID string, l *PromoteLock) (undo func(), s *leaseSession, err error) {
	if pe := d.lockPreflight(ctx, db, key); pe != nil {
		return nil, nil, &lockStandsError{pe: pe}
	}
	notTaken := func(cause string) (func(), *leaseSession, error) {
		return nil, nil, &lockStandsError{pe: &commands.ParamError{Msg: textLeaseNotTaken(cause)}}
	}
	nonce, err := newLockNonce()
	if err != nil {
		return notTaken(err.Error())
	}
	lctx, cancel := context.WithTimeout(ctx, markerStartTimeBudget)
	s, err = openLease(lctx, h, nonce)
	cancel()
	if err != nil {
		d.warn("promote lock lease not taken; no lock taken", "candidate", key, "err", err)
		return notTaken(cutText(err.Error(), maxPeerErr))
	}
	sctx, cancel := context.WithTimeout(ctx, markerStartTimeBudget)
	start, err := readLeaseStartFn(sctx, s.Conn())
	cancel()
	if err != nil {
		// The lease session is open and holds the lease: it goes before
		// the refusal, or it would hold dbp-sewa-<nonce> until a restart.
		s.Close()
		d.warn("promote lock lease start time not read; no lock taken", "candidate", key, "err", err)
		return notTaken(cutText(err.Error(), maxPeerErr))
	}
	inner, err := d.writeLockMarker(ctx, db, key, candUUID, nonce, l, s)
	if err != nil {
		// writeLockMarker repaired the marker already; the lease goes last.
		return nil, s, err
	}
	// ClaimRule 1: every lock this version writes is under the lease and the
	// claim rule (spec 6.1); a lock file without it is an older agent's and is
	// never opened by this master by itself (P401).
	l.ClaimRule, l.LeaseConn, l.LeaseStart = 1, s.ConnID, start
	return func() {
		inner()
		d.closeLeaseAfterFailedLock(s)
	}, s, nil
}

// closeLeaseAfterFailedLock ends the lease session s of a lock that did not
// stand (m6), after its marker repair: closed at once, unless the repair could
// not write dbp-nobody back (nobodyPending) while the -u marker may stand; the
// lease then stays held until nobody is written (keepLeaseUntilNobody, which
// the leftover-marker guard finishes), as for any -u marker without a lock
// file.
func (d *Driver) closeLeaseAfterFailedLock(s *leaseSession) {
	if s.nobodyPending.Load() {
		d.setLease(s)
		d.keepLeaseUntilNobody(strings.TrimPrefix(s.Name, leasePrefix))
		return
	}
	s.Close()
}

// readLeaseStartFn is readLeaseStart; tests replace it.
var readLeaseStartFn = readLeaseStart

// readLeaseStart is MySQL's start time (now minus Uptime) read on the lease
// session, the value the CLI compares with (readBootEpoch of the same
// server): a lease taken before a restart of MySQL reads differently.
func readLeaseStart(ctx context.Context, c *sql.Conn) (time.Time, error) {
	boot, err := readBootEpoch(ctx, c)
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(boot, 0).UTC(), nil
}

// firstLockReadTimeout bounds firstLockFailed's read of the flags.
const firstLockReadTimeout = 10 * time.Second

// firstLockFailed handles LockWrites failing at its first statement (err)
// after the lock file was written (M-4). The lock file is removed, and
// the guard disarmed, only when nothing was locked for certain: MySQL
// answered (an error packet ends the statement) and both flags then read
// OFF. With no answer (a timeout, a lost connection) the statement may
// still be applied by mysqld later, and after an error packet a flag that
// reads ON (or flags that cannot be read) may be its doing: the lock file
// stays and the guard locks the master on its next round, so the master
// is never left read-only without a lock. Either way the answer is an
// error that is not a refusal: the panel keeps its lock record, and with
// it "Buka kunci promote". cleared is true when the lock file is gone (and
// the marker returned as far as it could be): the caller then closes the
// lease, unless nobodyFailed (dbp-nobody could not replace the -u marker: the
// lease is kept until it is written, spec 6.4); a lock file that stays keeps
// the lease.
func (d *Driver) firstLockFailed(ctx context.Context, db *sql.DB, nonce string, err error) (cleared, nobodyFailed bool, rerr error) {
	if knownOutcome(err) {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), firstLockReadTimeout)
		var ro, sro bool
		rerr := db.QueryRowContext(rctx, "SELECT @@global.read_only, @@global.super_read_only").Scan(&ro, &sro)
		cancel()
		if rerr == nil && !ro && !sro {
			if cerr := d.pins.ClearLock(); cerr != nil {
				return false, false, fmt.Errorf("%w; berkas kunci promosi juga gagal dihapus (%v), hapus dengan: sudo dbpanel agent unlock-master", err, cerr)
			}
			d.guard.reset(nil)
			// Nothing was locked and no lock file stands: the lock marker
			// written with it goes back to nobody (spec 5.3, one rule).
			// Best effort; the answer is the statement's own error.
			if merr := d.nobodyAfterFirstLock(context.WithoutCancel(ctx), db, nonce); merr != nil {
				d.warn("promote lock marker not returned to dbp-nobody after a lock that was not taken", "err", merr)
				nobodyFailed = true
			}
			return true, nobodyFailed, err
		}
	}
	d.warn("first promote lock statement failed and the master may be locked; lock file kept", "err", err)
	return false, false, fmt.Errorf("%w; master mungkin sudah dikunci, jadi kunci promosi dibiarkan berdiri", err)
}

// nobodyAfterFirstLock is markNobodyIfUnlocked for firstLockFailed, whose
// lock N was removed while lease N is held: in the same flock hold as
// dbp-nobody, once it is written, armed(N) is removed (ruling R284 A2; the
// -u GRANT of lock N succeeded, as its lock file was written after it). A
// lock file that stands keeps the marker and the entry.
func (d *Driver) nobodyAfterFirstLock(ctx context.Context, db *sql.DB, nonce string) error {
	unflock, err := d.pins.flockLock()
	if err != nil {
		return err
	}
	defer unflock()
	_, stands, rerr := d.pins.ReadLock()
	if rerr != nil {
		return fmt.Errorf("berkas kunci promosi tidak terbaca, dbp-nobody tidak ditulis: %w", rerr)
	}
	if stands {
		return nil
	}
	if err := markPromoteFn(ctx, db, d.liftGate(), nobodyMarkerName, d.markLogf, false); err != nil {
		return err
	}
	if nonce != "" {
		// A2: only while this process still holds lease N. A lease that
		// reads as lost (or cannot be read) keeps armed(N); the guard's
		// observation round judges it later (A5 or the note).
		held := false
		if s := d.leaseFor(nonce); s != nil {
			hctx, hcancel := context.WithTimeout(ctx, markerStartTimeBudget)
			held, _ = s.Holds(hctx)
			hcancel()
		}
		if !held {
			d.warn("promote armed entry kept after dbp-nobody: the lease is no longer held", "nonce", nonce)
			return nil
		}
		if derr := d.pins.disarm(nonce); derr != nil {
			d.warn("promote armed entry not removed after the lock marker was returned to dbp-nobody", "err", derr)
		}
	}
	return nil
}

// notRefusal is err with no ParamError left in its chain (its text
// kept): an answer that cannot be bad_params.
func notRefusal(err error) error {
	if _, ok := errors.AsType[*commands.ParamError](err); ok {
		return errors.New(err.Error())
	}
	return err
}

// writeLock is Pins.WriteLockIfNoneMarked; tests replace it.
var writeLock = (*Pins).WriteLockIfNoneMarked

// textLockPortsFullAgain is P882.
const textLockPortsFullAgain = "Bila daftarnya penuh lagi: pilih port yang boleh dibuang; bila port itu dipakai replika yang masih tersambung, lepas dulu replika itu (Lepas replika di panel; untuk replika di luar panel, hentikan replikasinya di server itu), karena port replika yang tersambung masuk daftar lagi; hapus port itu dengan sudo dbpanel agent forget-replica-port <port>, lalu jalankan lagi sudo dbpanel agent forget-replica-port semua (menghapus satu port saja tidak menghapus tanda penuh)."

// lockReadBudget bounds lockForPromote's reads of the other replicas,
// well under the panel's two-minute call timeout, so a lock is never set
// after the panel gave up on it (SA-4); past it the lock is refused.
// Tests shorten it.
var lockReadBudget = 60 * time.Second

// beforeLockRecord runs in lockForPromote between matching the candidate's
// Binlog Dump thread and recording the replicas; tests replace it.
var beforeLockRecord = func() {}

// recordedHosts is every host of the replicas-seen file, with also (just
// observed) added: a file that cannot be read is logged and only also is
// used.
func (d *Driver) recordedHosts(also []string) []string {
	seen, err := readSeen(d.seenPath())
	if err != nil {
		d.warn("replicas seen not read at promote lock; reading the connected replicas only", "err", err)
	}
	hosts := slices.Collect(maps.Keys(seen))
	return append(hosts, also...)
}

// recordedPorts is every port of the replica-ports file, with also (just
// observed) added, and when the file was marked full (zero: not full): a
// file that cannot be read is logged and only also is used.
func (d *Driver) recordedPorts(also []int) ([]int, time.Time) {
	seen, fullAt, err := readSeenPortsFull(d.seenPortsPath())
	if err != nil {
		d.warn("replica ports seen not read at promote lock; reading the connected replicas' ports only", "err", err)
	}
	ports := slices.Collect(maps.Keys(seen))
	return append(ports, also...), fullAt
}

// readableAtLock is readReachableAt of lockReadTargets.
func readableAtLock(ctx context.Context, cred proto.PeerCred, candAddr string, candPort int, hosts []string, ports []int) ([]string, map[string]string) {
	list, at, _, _ := readReachableAt(ctx, lockReadTargets(cred, candAddr, candPort, hosts, ports), net.JoinHostPort(candAddr, strconv.Itoa(candPort)))
	return list, at
}

// readReachableAt resolves the host of every cred once (lockAddrs) and
// reads cred at each of its addresses (dialAt: the name stays what a
// certificate is verified against). list is, as sorted host:port, every
// cred read at one address at least; at maps each of them to the address
// that answered, the first in the resolver's order when more did (R-202).
// A host that does not resolve is not read. unanswered is, as sorted
// host:port, every pair that neither was read nor answered (with the
// addresses tried; see unansweredAtLock).
func readReachableAt(ctx context.Context, creds []proto.PeerCred, candDial string) (list []string, at map[string]string, refused []refusedReplica,
	unanswered []UnansweredPeer) {
	addrs := lockAddrs(ctx, creds)
	var dial []proto.PeerCred
	var of []int // of[j]: the index in creds of dial[j]
	for i, c := range creds {
		for _, a := range addrs[c.Host] {
			dial, of = append(dial, dialAt(c, a)), append(of, i)
		}
	}
	at = map[string]string{}
	sts := readPeers(ctx, dial)
	for j, st := range sts {
		key := peerKey(creds[of[j]])
		if _, done := at[key]; st.Reachable && !done {
			at[key] = dial[j].Host
			list = append(list, key)
		}
	}
	slices.Sort(list)
	// A replica that answered as MySQL and was not readable at any of its
	// addresses is refused, not dropped (AG2-5); one that did not answer is
	// not in the list but is returned in unanswered. Host is the one the
	// list stores (creds), not the address that was dialled.
	// A server recorded under two names (an address and the name its
	// connection showed) that was read at its address is read: the entry
	// whose name fails the TLS name check at that same address and port is
	// dropped as today, not refused.
	// The candidate was read at candDial: its own name in the list, read at
	// that address, is not another replica.
	readAt := map[string]bool{}
	if candDial != "" {
		readAt[candDial] = true
	}
	for j, st := range sts {
		if st.Reachable {
			readAt[net.JoinHostPort(dial[j].Host, strconv.Itoa(dial[j].Port))] = true
		}
	}
	seen := map[string]bool{}
	for j, st := range sts {
		key := peerKey(creds[of[j]])
		if _, readable := at[key]; readable || seen[key] || st.Reachable || !st.Answered ||
			readAt[net.JoinHostPort(dial[j].Host, strconv.Itoa(dial[j].Port))] {
			continue
		}
		seen[key] = true
		refused = append(refused, refusedReplica{Host: creds[of[j]].Host, Cause: key + ", " + st.Cause,
			Addr: net.JoinHostPort(dial[j].Host, strconv.Itoa(dial[j].Port))})
	}
	return list, at, refused, unansweredAtLock(creds, dial, of, sts, candDial)
}

// refusedReplica is a listed replica that answered as MySQL and refused
// the read (AG2-5). Host is as stored in the agent's replica list.
type refusedReplica struct {
	Host  string
	Cause string
	// Addr is the address:port that was dialled (not stored anywhere).
	Addr string
}

// textListedReplicaRefused is P405.
func textListedReplicaRefused(host, cause string) string {
	return fmt.Sprintf("replika %s menjawab di port MySQL tetapi menolak dibaca (%s), jadi agent tidak bisa memastikan replika itu tidak dibuka saat promote; "+
		"master ini tidak dikunci dan tetap bisa ditulis, promote dibatalkan. Bila server itu masih dipakai dan Anda tahu mengapa login dbpanel_cek ke sana "+
		"ditolak (sandi atau TLS), perbaiki, lalu tekan Promote lagi. Bila server itu tidak lagi dipakai: jalankan di server ini "+
		"sudo dbpanel agent forget-replica %s, lalu tekan Promote lagi", host, cause, host)
}

// textListedReplicaConnected is P459 (not P405): the refused replica still
// reads this master's binary log, so forget-replica alone cannot help (the
// agent lists it again at every lock).
func textListedReplicaConnected(host, cause string) string {
	return fmt.Sprintf("replika %s masih tersambung ke master ini dan membaca binary log-nya, tetapi menolak dibaca agent (%s), jadi agent tidak bisa memastikan "+
		"replika itu tidak dibuka saat promote; master ini tidak dikunci dan tetap bisa ditulis, promote dibatalkan. forget-replica tidak menolong selama "+
		"replika itu tersambung, karena agent mencatatnya lagi. Bila server itu masih dipakai: perbaiki login dbpanel_cek ke sana (sandi, atau sertifikat TLS "+
		"yang berlaku untuk alamatnya), lalu tekan Promote lagi. Bila tidak lagi dipakai: hentikan dulu replikasinya (Lepas replika di panel, atau sebagai "+
		"root MySQL di server itu: STOP REPLICA; RESET REPLICA ALL;), lalu jalankan di server ini sudo dbpanel agent forget-replica %s, lalu tekan Promote lagi. Bila replika itu baru dilepas dari panel, tunggu satu menit lalu tekan Promote lagi.",
		host, cause, host)
}

// connectedRefused reports whether the refused replica r has a Binlog Dump
// thread on this master now: its host is one of the processlist's hosts
// (seen, as read at this lock), or one of them is, or resolves to, the
// address that was dialled, and its port is one a connected replica
// reported (ports; when none could be read, the host alone decides).
func connectedRefused(ctx context.Context, r refusedReplica, seen []string, ports []int) bool {
	dialIP := ""
	if h, p, err := net.SplitHostPort(r.Addr); err == nil {
		dialIP = h
		if n, err := strconv.Atoi(p); err == nil && len(ports) > 0 && !slices.Contains(ports, n) {
			return false
		}
	}
	for _, h := range seen {
		if strings.EqualFold(h, r.Host) || (dialIP != "" && strings.EqualFold(h, dialIP)) {
			return true
		}
		if dialIP == "" || net.ParseIP(h) != nil {
			continue
		}
		lctx, cancel := context.WithTimeout(ctx, peerTimeout)
		ips, _ := lookupIP(lctx, h)
		cancel()
		for _, ip := range ips {
			if ip != nil && ip.String() == dialIP {
				return true
			}
		}
	}
	return false
}

// lockAddrs resolves every host of creds once, at most maxPeerReads at a
// time, each within peerTimeout: an IP address is itself, a name its
// addresses (lookupIP) without repeats, the first maxAddrsPerName in the
// resolver's order (so that a name with many addresses cannot use up the
// lock's read budget, nor be offered the credential at each). A name that
// does not resolve has none.
func lockAddrs(ctx context.Context, creds []proto.PeerCred) map[string][]string {
	addrs := map[string][]string{}
	var names []string
	for _, c := range creds {
		switch _, done := addrs[c.Host]; {
		case done:
		case net.ParseIP(c.Host) != nil:
			addrs[c.Host] = []string{c.Host}
		default:
			addrs[c.Host] = nil
			names = append(names, c.Host)
		}
	}
	resolved := make([][]string, len(names))
	sem := make(chan struct{}, maxPeerReads)
	var wg sync.WaitGroup
	for i, h := range names {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			lctx, cancel := context.WithTimeout(ctx, peerTimeout)
			ips, _ := lookupIP(lctx, h)
			cancel()
			for _, ip := range ips {
				if len(resolved[i]) == maxAddrsPerName {
					break
				}
				if ip != nil && !slices.Contains(resolved[i], ip.String()) {
					resolved[i] = append(resolved[i], ip.String())
				}
			}
		})
	}
	wg.Wait()
	for i, h := range names {
		addrs[h] = resolved[i]
	}
	return addrs
}

// lockReadTargets is what lockForPromote reads with the candidate's
// account cred: every host of hosts at the candidate's port candPort and
// at every port of ports, except the candidate itself (candAddr at
// candPort, just read). Those that answer are the lock's Readable, as
// sorted host:port, each read at the addresses its host resolves to
// (readReachableAt). With certificate verification the host as recorded
// is the name verified. A replica that answers but cannot be read refuses
// the lock. One that does not answer is left out of Readable, recorded as
// unanswered, and read once more before the master opens.
func lockReadTargets(cred proto.PeerCred, candAddr string, candPort int, hosts []string, ports []int) []proto.PeerCred {
	portSet := slices.Compact(slices.Sorted(slices.Values(append([]int{candPort}, ports...))))
	hostSet := slices.Compact(slices.Sorted(slices.Values(hosts)))
	var creds []proto.PeerCred
	for _, h := range hostSet {
		if !validSeenHost(h) {
			continue
		}
		for _, port := range portSet {
			if !validSeenPort(port) || (port == candPort && strings.EqualFold(h, candAddr)) {
				continue
			}
			c := cred
			c.Host, c.Port, c.ServerName = h, port, ""
			creds = append(creds, c)
		}
	}
	return creds
}

// readListed reads every entry (host:port) of list with the candidate's
// account cred (readPeers), at the address at records for it (dialAt: the
// name stays what a certificate is verified against), else by its name
// (an older agent's lock). unreadable is, in list order, every entry not
// read: unreachable (at its recorded address too), refused, not a
// host:port, or not started before ctx ended. writable is the first entry, in list order, that is writable
// (listedVerdict) and whose gtid_executed holds a transaction of uuid,
// this server's: a replica of this server promoted to master. appsLocked
// is, in list order, every other entry holding this server's transactions
// that is locked for applications only (read_only ON, super_read_only
// OFF): not proved a replica, so this server is not opened past it. noOwn
// is, in list order, every entry that is writable while this server holds
// no transactions of its own (ownTx false): not proved a replica either.
func readListed(ctx context.Context, cred proto.PeerCred, list []string, at map[string]string, uuid string, ownTx bool) (unreadable []string, writable string, appsLocked, noOwn []string) {
	unreadable, writable, appsLocked, noOwn, _ = readListedSign(ctx, cred, list, at, uuid, ownTx, "")
	return unreadable, writable, appsLocked, noOwn
}

// readListedSign is readListed that, with a sign, reads each entry with
// readPeerSign: an entry whose sign reads held is not counted in the
// other results; the first such entry, in list order, is held (the lock
// is kept for it, its sign being a statement of its own that may open
// writes there).
func readListedSign(ctx context.Context, cred proto.PeerCred, list []string, at map[string]string, uuid string, ownTx bool, sign string) (unreadable []string,
	writable string, appsLocked, noOwn []string, held *heldReplica) {
	var creds []proto.PeerCred
	var idx []int // idx[i]: the index in list of creds[i]
	bad := make([]bool, len(list))
	readAt := make([]string, len(list))
	for i, e := range list {
		h, ps, err := net.SplitHostPort(e)
		port, perr := strconv.Atoi(ps)
		if err != nil || perr != nil || !validSeenHost(h) || !validSeenPort(port) {
			bad[i] = true
			continue
		}
		c := cred
		c.Host, c.Port, c.ServerName = h, port, ""
		if a, ok := at[e]; ok {
			c = dialAt(c, a)
		}
		readAt[i] = peerKey(c)
		creds, idx = append(creds, c), append(idx, i)
	}
	sts := make([]PeerState, len(list))
	for j, st := range readPeersSign(ctx, creds, sign) {
		sts[idx[j]] = st
	}
	for i, e := range list {
		st := sts[i]
		if bad[i] {
			st = PeerState{}
		}
		if sign != "" && st.Reachable && st.SignHeld {
			if held == nil {
				held = &heldReplica{Key: e, ReadAt: readAt[i], Holder: st.SignHolder}
			}
			continue
		}
		switch listedVerdict(st, uuid, ownTx) {
		case listedUnread:
			unreadable = append(unreadable, e)
		case listedMaster:
			if writable == "" {
				writable = e
			}
		case listedAppsLocked:
			appsLocked = append(appsLocked, e)
		case listedWritableNoOwn:
			noOwn = append(noOwn, e)
		}
	}
	return unreadable, writable, appsLocked, noOwn, held
}

// listed is what one listed replica's read says to this server
// (listedVerdict).
type listed int

const (
	listedUnread        listed = iota // not read: the lock stays
	listedReplica                     // read-only for every account, or not this server's successor
	listedMaster                      // writable with this server's transactions: quarantine
	listedAppsLocked                  // read_only ON, super_read_only OFF, with this server's transactions: the lock stays
	listedWritableNoOwn               // writable, and this server holds no transactions of its own to find in it: the lock stays
)

// listedVerdict is what the read st of one listed replica says to a
// server whose server_uuid is uuid: its successor only when applications
// can write there (AppsWrite), a replica only when it refuses writes from
// every account (NoWrites) or does not hold uuid's transactions. ownTx is
// whether this server holds transactions of its own (masterOwnTx): without
// them a replica cannot be told from a successor by holding uuid's
// transactions, so a writable one is not proved a replica
// (listedWritableNoOwn).
func listedVerdict(st PeerState, uuid string, ownTx bool) listed {
	switch {
	case !st.Reachable:
		return listedUnread
	case !ownTx && AppsWrite(st.ReadOnly):
		return listedWritableNoOwn
	case !gtidHasUUID(st.GTIDExecuted, uuid):
		return listedReplica
	case AppsWrite(st.ReadOnly):
		return listedMaster
	case !NoWrites(st.ReadOnly, st.SuperReadOnly):
		return listedAppsLocked
	}
	return listedReplica
}

// masterOwnTxRead is masterOwnTx; tests replace it to fail the read.
var masterOwnTxRead = masterOwnTx

// masterOwnTx reports whether the server q asks has transactions of its own
// (of uuid, its server_uuid) in its gtid_executed. A read that fails is an
// error, never "none".
func masterOwnTx(ctx context.Context, q rowQuerier, uuid string) (bool, error) {
	var set string
	if err := q.QueryRowContext(ctx, "SELECT @@global.gtid_executed").Scan(&set); err != nil {
		return false, fmt.Errorf("baca gtid_executed master: %w", err)
	}
	return gtidHasUUID(set, uuid), nil
}

// rowQuerier is a *sql.DB or a *sql.Conn.
type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// readPeers reads every cred with readPeer, each within peerTimeout, at
// most maxPeerReads at a time, and returns the states in creds' order. A
// read not started before ctx ends is not made: its state is unreachable.
// Every read has ended when it returns.
func readPeers(ctx context.Context, creds []proto.PeerCred) []PeerState {
	return readPeersSign(ctx, creds, "")
}

// readPeersSign is readPeers that, with a sign, reads each cred with
// readPeerSign.
func readPeersSign(ctx context.Context, creds []proto.PeerCred, sign string) []PeerState {
	return readPeersSignLimit(ctx, creds, sign, maxPeerReads)
}

// readPeersSignLimit is readPeersSign with at most limit reads at a time.
func readPeersSignLimit(ctx context.Context, creds []proto.PeerCred, sign string, limit int) []PeerState {
	sts := make([]PeerState, len(creds))
	sem := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for i, c := range creds {
		acquired := false
		if ctx.Err() == nil {
			select {
			case sem <- struct{}{}:
				acquired = true
			case <-ctx.Done():
			}
		}
		if err := ctx.Err(); err != nil {
			if acquired {
				<-sem
			}
			sts[i] = PeerState{Err: fmt.Sprintf("%s: tidak dibaca: %v", peerKey(c), err)}
			continue
		}
		wg.Go(func() {
			defer func() { <-sem }()
			if sign != "" {
				sts[i] = readPeerSign(ctx, c, peerTimeout, sign)
			} else {
				sts[i] = readPeer(ctx, c, peerTimeout)
			}
		})
	}
	wg.Wait()
	return sts
}

// now is Now, or time.Now when it is nil.
func (d *Driver) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// unlockPromote cancels the lock while its candidate c is reachable and
// still read-only, and every replica the lock lists (Readable) is read
// with c's account, all under this server's unlock sign (openUnderSign): one that cannot be read keeps the lock; one that is a
// writable master holding this server's transactions quarantines this
// server, as the guard does. The caller holds promoteMu.
//
// approved, when not nil, is the candidate's gtid_executed the
// administrator approved (mysql.holdCandidate's answer): the candidate may
// then hold transactions of its own, but only while its set is exactly
// that one (P153 otherwise); the checks of its set that refuse a candidate
// with own transactions (P91, unlockOwnText) are not made. Its flags, its
// open sign and every listed replica are checked as without it.
func (d *Driver) unlockPromote(ctx context.Context, h Host, c proto.PeerCred, approved *string) error {
	key := peerKey(c)
	// A note of a candidate that may have opened (R278) is P462 before any
	// other answer, with a lock file or without.
	if err := d.refuseUnderNote(); err != nil {
		return err
	}
	l, locked, err := d.pins.ReadLock()
	switch {
	case err != nil:
		return &commands.ParamError{Msg: fmt.Sprintf("kunci promosi tidak bisa dibaca: %v", err)}
	case !locked:
		// No lock file: a -u marker left over on a read-only M is P418a.
		if err := d.refuseLeftoverOpenFlocked(ctx, h); err != nil {
			return err
		}
		return &commands.ParamError{Msg: "server ini tidak dikunci untuk promosi"}
	case l.Candidate == CLILockCandidate:
		return &commands.ParamError{Msg: "kunci ini dipasang dengan dbpanel agent lock-master; hanya bisa dibuka di server ini dengan: sudo dbpanel agent unlock-master"}
	case !strings.EqualFold(l.Candidate, key):
		return &commands.ParamError{Msg: fmt.Sprintf("kunci promosi ini untuk kandidat %s, bukan %s; kunci tidak dibuka", l.Candidate, key)}
	}
	addr := lockAddr(l)
	if addr == "" {
		return &commands.ParamError{Msg: fmt.Sprintf(
			"alamat kandidat %s tidak tercatat di kunci promosi, kandidat tidak bisa diperiksa; buka kunci di server ini dengan: sudo dbpanel agent unlock-master", key)}
	}
	at := dialAt(c, addr)
	db, err := openAdmin(ctx, h)
	if err != nil {
		return err
	}
	defer db.Close()
	// The candidate is read, and the listed replicas, under this server's
	// own unlock sign (openUnderSign); check is what this command asks of
	// the candidate's read.
	check := func(cst PeerState) error {
		if !cst.Reachable || AppsWrite(cst.ReadOnly) {
			return unlockCandidateRefusal(key, peerKey(at), cst, l.Deadline)
		}
		if approved != nil {
			// Both flags ON first (the candidate may not be writable for
			// anyone), then the set: exactly the approved one.
			if err := unlockCandidateRefusal(key, peerKey(at), cst, l.Deadline); err != nil {
				return err
			}
			same, err := sameGTIDSet(ctx, db, cst.GTIDExecuted, *approved)
			if err != nil {
				return fmt.Errorf("%w; kunci tidak dibuka", err)
			}
			if !same {
				return &commands.ParamError{Msg: fmt.Sprintf(textCandidateChanged, key)}
			}
			return nil
		}
		// A candidate whose set says nothing of its transactions may hold
		// writes of its own: unknown, never "nothing own" (P91).
		if candidateSetUnknown(cst.GTIDExecuted) {
			return &commands.ParamError{Msg: candidateSetUnknownText(key, peerKey(at), "tidak dibuka")}
		}
		// A candidate not writable for applications that holds
		// transactions this server lacks took writes of its own: this
		// master stays locked, and the way out is the administrator's
		// (unlockOwnText).
		own, err := peerOwnWrites(ctx, db, cst.GTIDExecuted)
		if err != nil {
			return fmt.Errorf("%w; kunci tidak dibuka", err)
		}
		if own != "" {
			return &commands.ParamError{Msg: unlockOwnText(key, peerKey(at), own)}
		}
		return unlockCandidateRefusal(key, peerKey(at), cst, l.Deadline)
	}
	// Another replica may have been promoted meanwhile (an emergency
	// promote with this server out of reach): every replica readable when
	// the lock was set is read as well, as the guard does (spec 5.4).
	// Both flags are stored OFF; on an error the lock file stays and the
	// guard locks again on its next round (fail closed).
	_, err = d.openUnderSign(ctx, h, l, c, check)
	if err != nil {
		return d.unlockOpenRefusal(ctx, l, key, err)
	}
	d.guard.reset(nil)
	return nil
}

// unlockOpenRefusal is mysql.unlockPromote's answer to openUnderSign's
// error err: the refusal each reason stands for.
func (d *Driver) unlockOpenRefusal(ctx context.Context, l PromoteLock, key string, err error) error {
	if kr, ok := errors.AsType[*keepReason](err); ok {
		return &commands.ParamError{Msg: kr.Reason}
	}
	// The claim gate's P400, P401, P402, and the opening order's P423, P424.
	if or, ok := errors.AsType[*openRefusal](err); ok {
		return &commands.ParamError{Msg: or.Msg}
	}
	if errors.Is(err, errLockChanged) {
		return &commands.ParamError{Msg: textLockChanged}
	}
	if qn, ok := errors.AsType[*quarantineNeeded](err); ok {
		d.warn("unlock refused: another replica is a writable master with this server's transactions; quarantining",
			"candidate", key, "new_source", qn.NewSource)
		if _, err := d.selfQuarantine(ctx, qn.NewSource, l.ReadableAt[qn.NewSource], false); err != nil {
			return fmt.Errorf("replika %s sudah menjadi master yang bisa ditulis dengan transaksi server ini; karantina gagal: %w", qn.NewSource, err)
		}
		return &commands.ParamError{Msg: fmt.Sprintf("replika %s sudah menjadi master yang bisa ditulis dengan transaksi server ini; "+
			"server ini dikarantina, kunci tidak dibuka", qn.NewSource)}
	}
	if lk, ok := errors.AsType[*listedKept](err); ok {
		switch {
		case lk.Held != nil:
			return &commands.ParamError{Msg: textCandidateOpening("replika", lk.Held.Key, lk.Held.ReadAt, lk.Held.Holder)}
		case len(lk.Unreadable) > 0:
			return &commands.ParamError{Msg: fmt.Sprintf("replika yang terbaca saat kunci dipasang tidak bisa dibaca sekarang (%s); "+
				"kunci tidak dibuka", strings.Join(lk.Unreadable, ", "))}
		case len(lk.NoOwn) > 0:
			return &commands.ParamError{Msg: listedWritableNoOwnText(lk.NoOwn, len(lk.NoOwn), "tidak dibuka") + textListedWritableUnlockTail}
		case len(lk.Unanswered) > 0:
			d.warnUnanswered(lk.Unanswered)
			return &commands.ParamError{Msg: unansweredKeptText(lk.Unanswered)}
		}
		return &commands.ParamError{Msg: listedAppsLockedText(lk.AppsLocked, len(lk.AppsLocked)) +
			`; kunci tidak dibuka. Tekan "Buka kunci promote" lagi sesudah replika itu terkunci penuh. ` + unlockBySelfText(l.Deadline)}
	}
	return err
}

// unlockCandidateRefusal refuses unlockPromote on the candidate's read
// st (made at readAt, host:port) unless the candidate refuses writes from
// every account (NoWrites): only a candidate still read-only for everyone
// is proved not promoted. read_only ON with super_read_only OFF says so
// and names the way out: the button that sent this request (the panel
// sends mysql.unlockPromote only for "Buka kunci promote"), and when the
// guard opens the lock by itself (unlockBySelfText, with the lock's
// deadline).
func unlockCandidateRefusal(key, readAt string, st PeerState, deadline time.Time) error {
	switch {
	case !st.Reachable:
		return &commands.ParamError{Msg: fmt.Sprintf("kandidat %s tidak bisa dibaca (%s); kunci tidak dibuka", key, st.Err)}
	case !AppsWrite(st.ReadOnly) && !NoWrites(st.ReadOnly, st.SuperReadOnly):
		return &commands.ParamError{Msg: candidateAppsLockedText(key, readAt) +
			`; kunci tidak dibuka. Tekan "Buka kunci promote" lagi sesudah kandidat itu terkunci penuh. ` + unlockBySelfText(deadline)}
	case !NoWrites(st.ReadOnly, st.SuperReadOnly):
		return &commands.ParamError{Msg: fmt.Sprintf(
			"kandidat %s bisa ditulis (%s) dan mungkin sudah menjadi master; kunci tidak dibuka", key, writableFlags(st))}
	}
	return nil
}

// unlockBySelfText ends mysql.unlockPromote's refusals that wait for a
// server to be locked fully. The guard does nothing before the lock's
// deadline (GuardTick), and after an agent restart it holds no candidate
// account and keeps the lock (guardExpired): the sentence names both
// conditions and promises no time.
func unlockBySelfText(deadline time.Time) string {
	return fmt.Sprintf("Agent di server master ini membuka kuncinya sendiri hanya sesudah tenggat kunci (%s), dan hanya bila "+
		"agent itu tidak dimulai ulang sejak kunci dipasang", deadline.UTC().Format(time.RFC3339))
}

// candidateAppsLockedText says that the candidate key, read at readAt,
// is locked for applications only, and how to lock it fully.
func candidateAppsLockedText(key, readAt string) string {
	return fmt.Sprintf("kandidat %s (dibaca di %s) %s, jadi belum pasti masih replika; %s", key, readAt, appsOnlyLocked,
		strings.ReplaceAll(relockThere, "server itu", "kandidat itu"))
}

// The texts of AG-4: textListedWritableNoOwn is P312 (the guard, with
// "dipertahankan" and textListedWritableGuardTail) and, with "tidak dibuka" and
// textListedWritableUnlockTail, P313 (mysql.unlockPromote).
const (
	textListedWritableNoOwn = "replika %s terbaca bisa ditulis, dan master ini belum memuat transaksi sendiri, jadi tidak bisa dipastikan " +
		"replika itu bukan master baru; kunci %s. Bila replika itu menjadi master lewat promote darurat, biarkan master ini terkunci " +
		"dan karantina di server ini dengan: sudo dbpanel agent set-role quarantined. Bila bukan, kunci penuh replika itu " +
		`("Kunci kembali" di halaman replikanya bila terdaftar di panel), atau, bila server itu sudah tidak dipakai, hapus dari daftar ` +
		"di server ini dengan: %s"
	textListedWritableGuardTail  = "; sesudah itu master ini membuka kuncinya sendiri pada pemeriksaan berikutnya (tiap menit)"
	textListedWritableUnlockTail = `; sesudah itu tekan "Buka kunci promote" lagi`
	// textListedAppsGuardTail ends the guard's reason for listed replicas locked
	// for applications only.
	textListedAppsGuardTail = "; sesudah itu master ini membuka kuncinya sendiri pada pemeriksaan berikutnya (tiap menit)"
)

// guardTail is the tail of a kept lock's reason that says what the master does
// next: selfOpening when the claim gate would let it open itself, and otherwise
// the gate's own text (P401 for a lock of an older agent, P400 for a Claimed
// lock), because every round of the guard ends in that refusal and no sentence
// may promise an opening that will not happen.
func guardTail(l PromoteLock, selfOpening string) string {
	switch {
	case l.ClaimRule != 1:
		return "; " + textOldAgentLock(l.Candidate)
	case l.Claimed:
		return "; " + textLeaseGone(l.CandidateUUID, claimWhy(l))
	}
	return selfOpening
}

// listedWritableNoOwnText fills textListedWritableNoOwn: hosts (host:port, as
// read; at most n named) are listed replicas read writable while this server
// holds no transactions of its own; kept is "dipertahankan" or "tidak dibuka".
// The spec's placeholder <host> is each replica's host, so that every command
// named is typed as it stands.
func listedWritableNoOwnText(hosts []string, n int, kept string) string {
	return fmt.Sprintf(textListedWritableNoOwn, listHosts(hosts, n), kept, forgetCommands(hosts, n))
}

// listedAppsLockedText says that the listed replicas hosts (host:port,
// as read; at most n named) are locked for applications only, and how to
// lock them fully.
func listedAppsLockedText(hosts []string, n int) string {
	return fmt.Sprintf("replika %s (terbaca saat kunci dipasang) %s, jadi belum pasti masih replika; %s; bila server itu "+
		"tidak punya halaman replika di panel (bukan replika yang dikelola panel), jalankan di server master ini: "+
		"%s untuk mengeluarkannya dari daftar", listHosts(hosts, n),
		appsOnlyLocked, strings.ReplaceAll(relockThere, "server itu", "replika itu"), forgetCommands(hosts, n))
}

// candidateConnected reports whether a Binlog Dump thread on this server
// comes from host, and from which of its addresses: host is resolved once
// (an IP address is itself) and one of its addresses must be a thread's
// processlist host, or have a forward-confirmed reverse name that is
// (MySQL shows a name unless skip_name_resolve is on); see matchAddr.
// That address is what the candidate is read at from then on.
func candidateConnected(ctx context.Context, db *sql.DB, host string) (string, bool, error) {
	hosts, err := binlogDumpHosts(ctx, db)
	if err != nil {
		return "", false, err
	}
	if len(hosts) == 0 {
		return "", false, nil
	}
	addr, ok := matchAddr(ctx, host, hosts)
	return addr, ok, nil
}

// GuardTick is the guard, run by the monitor's guard loop every
// monitor.GuardEvery (monitor.PromoteGuard) at now. On a quarantined
// server it keeps read_only and super_read_only on (guardQuarantined) and
// then keeps the start lock (guardStartLock); on any other role it keeps
// or releases the start lock first. While the promote lock exists on a pinned master it
// first makes sure super_read_only is on (again after a MySQL restart,
// before anything else). At or past the deadline of a lock with a
// candidate it reads the candidate (see the package comment above); it
// never acts on a lock-master lock. The round never sends to the panel:
// its events are queued (enqueue) in the order they are decided, and the
// one sender (RunEvents) sends them outside promoteMu, so a panel
// connection that does not drain cannot delay a round (R-117).
// guardQuarantined's quarantine notice is queued at the end of the round
// (sendRoundEvents), on every path of a round that ran.
func (d *Driver) GuardTick(ctx context.Context, now time.Time) error {
	if d.pins == nil {
		return nil
	}
	h, err := d.host()
	if err != nil {
		return nil
	}
	// A promote command (a repoint probes for up to a minute) holds the
	// lock: this tick is skipped rather than stall the guard loop; its
	// next round runs the guard again.
	if !d.promoteMu.TryLock() {
		if d.Logger != nil {
			d.Logger.Debug("promote guard tick skipped: a promote command is running")
		}
		return nil
	}
	defer d.promoteMu.Unlock()
	// What comes before the locking may panic on an answer of a broken
	// server without keeping the round from locking.
	broken := false
	part := func(name string, fn func()) { broken = d.guardPart(name, fn) || broken }
	// The quarantine notice is queued last, on every path.
	defer d.sendRoundEvents()
	// The armed record's observation round and Rule K (ruling R284
	// section 4), on every role.
	part("armed record", func() { d.guardArmedRound(ctx, h, now) })
	// skip_replica_start follows the promote record on every pin and
	// every path of the round: on a quarantined server after
	// guardQuarantined, on a master after the lock (D0c rules 4, 5).
	defer d.guardReplicaStart(ctx, h)
	// Replication running on a held replica pin is stopped (D4), after the
	// hold part below, which may write the hold record in this round.
	defer d.guardHeld(ctx, h)
	// The hold record (hold.go, rule 4) on every path of the round, before
	// guardReplicaStart, so that a hold written now has skip_replica_start
	// made sure of in the same round.
	defer d.guardHold(ctx, h)
	// A quarantined server is read-only before anything else, lock or
	// not; the start lock's housekeeping (which may run --print-defaults)
	// comes after it, whatever it answered (FR-13 b).
	if d.pins.Role() == roleQuarantined {
		err := d.guardQuarantined(ctx, h, now)
		d.guardStartLock(ctx, h, now)
		return err
	}
	part("start lock", func() { d.guardStartLock(ctx, h, now) })
	// A load that began and whose marker was not seen to be settled
	// (load_marker.go).
	part("load marker", func() { d.guardLoadMarker(ctx, h, now) })
	// A -u marker left with no lock file of its nonce (promote_leftover_marker.go).
	if d.pins.Role() == roleMaster {
		part("leftover marker", func() { d.guardLeftoverMarker(ctx, h, now) })
	}
	l, locked, err := d.pins.ReadLock()
	if err != nil {
		// A lock file that cannot be read keeps a pinned master locked,
		// as at ensureLocked's re-read (M-2): it may hold a candidate's
		// lock, and it never leads to an open.
		if d.pins.Role() == roleMaster {
			if db, oerr := h.Open(ctx); oerr == nil {
				_, lerr := d.ensureLocked(ctx, db)
				db.Close()
				if lerr != nil {
					return errors.Join(err, lerr)
				}
			} else {
				d.guard.up = false
			}
		}
		return err
	}
	if !locked {
		d.guard.reset(nil)
		return nil
	}
	if d.pins.Role() != roleMaster {
		return nil
	}
	guardRaceHook("lock-read")
	db, err := h.Open(ctx)
	if err != nil {
		// MySQL is down (or refuses the account): the lock is put back
		// once it answers again.
		d.guard.up = false
		return nil
	}
	defer db.Close()
	gone, err := d.ensureLocked(ctx, db)
	if err != nil {
		return err
	}
	if gone {
		// Removed since the round read it (unlock-master): nothing more
		// to guard.
		d.guard.reset(nil)
		return nil
	}
	if broken {
		// Locked; whether the lock may end is for a round that read all.
		return nil
	}
	if l.Candidate == CLILockCandidate || now.Before(l.Deadline) || now.Before(d.guard.nextRead) {
		return nil
	}
	return d.guardExpired(ctx, db, l, now)
}

// guardPart runs fn and reports whether it panicked: logged, and the guard
// goes on.
func (d *Driver) guardPart(name string, fn func()) (panicked bool) {
	return recovered.Run(func(args ...any) {
		d.warnLimited("part of the guard panicked; the agent goes on: "+name, args...)
	}, fn)
}

// guardRaceHook runs at the guard's stages "lock-read", "before-lock"
// (ensureLocked, under the lock file's flock), "before-open",
// "before-release" (guardReplicaStart decided to release skip_replica_start),
// "found-read" (foundHold read both records) and "before-hold" (foundHold
// read both flags ON); tests replace it to cross the guard with a command
// run meanwhile.
var guardRaceHook = func(stage string) {}

// ensureLocked locks MySQL (LockWrites: both flags ON and persisted) when
// the guard did not see it up before, or reads read_only or
// super_read_only off: super_read_only ON with read_only OFF, which only a
// start can produce, is writable for every client. A lock whose second
// statement failed is logged and counts as locked (super_read_only ON and
// persisted). The caller holds promoteMu.
//
// The lock file is read again right before LockWrites (M-6): an
// unlock-master that opened MySQL and removed the file after the round
// read it is not undone; gone is true then and nothing is sent. A file
// that cannot be read now keeps the lock. Another lock written meanwhile
// is locked for like the round's (lock-master locks MySQL before it
// writes its file; mysql.lockForPromote waits for promoteMu).
func (d *Driver) ensureLocked(ctx context.Context, db *sql.DB) (gone bool, err error) {
	// A lock file that stands with an opening on it (OpenDone: M was opened
	// by this path, never locked again) or under the claim rule is settled
	// before anything reads the flags (spec 6.4; promote_opening.go).
	if handled, gone, err := d.settleStanding(ctx, db); handled {
		return gone, err
	}
	var ro, sro bool
	if d.guard.up {
		if err := db.QueryRowContext(ctx, "SELECT @@global.read_only, @@global.super_read_only").Scan(&ro, &sro); err != nil {
			return false, fmt.Errorf("baca read_only/super_read_only: %w", err)
		}
		if NoWrites(ro, sro) {
			return false, nil
		}
	}
	// The re-read and the lock are one critical section under the lock
	// file's flock (Task 20a M1): unlock-master removes the file under the
	// same flock after it opened MySQL, so a round that read the file
	// before the removal has locked before it, and unlock-master's read of
	// the flags after the removal sees that lock (never C7 over a
	// read-only master). A flock that cannot be had keeps the lock as
	// before: the file is read and MySQL locked without it.
	flocked := false
	if unlock, ferr := d.pins.flockLock(); ferr == nil {
		defer unlock()
		flocked = true
	} else {
		d.warnLimited("promote lock file flock not taken; locking without it", "err", ferr)
	}
	if cur, locked, err := d.pins.ReadLock(); err == nil && !locked {
		return true, nil
	} else if err == nil && standingRelevant(cur) {
		// Written since the settling above (an opening that began meanwhile).
		if !cur.OpenDone.IsZero() && !flocked {
			return false, errors.New("berkas kunci promosi menyatakan M sudah dibuka; tidak dikunci lagi tanpa flock")
		}
		if flocked {
			if finished, serr := d.settleOpening(ctx, db, cur); finished {
				if serr != nil {
					d.warnLimited("promote lock opening finished with an error", "err", serr)
				}
				return true, nil
			} else if !cur.OpenDone.IsZero() {
				return false, serr
			}
		}
	}
	guardRaceHook("before-lock")
	if d.guard.up {
		d.warnLimited("promote lock present but read_only or super_read_only was off; locking again", "read_only", ro, "super_read_only", sro)
	}
	// The guard's put-back follows the S5 order (spec 6.10): the lock
	// statement first, the waiters ahead of it killed every 100 ms.
	locked, err := d.relockWritesOn(ctx, db, waitRelock)
	if !locked {
		return false, fmt.Errorf("pasang lagi kunci promosi: %w", err)
	}
	if err != nil {
		d.warnLimited("promote lock put back, but read_only not persisted", "err", err)
	}
	d.guard.up = true
	return false, nil
}

// guardExpired handles lock l past its deadline when a read is due. The
// candidate is read at the lock's recorded address (lockAddr) only. The
// caller holds promoteMu.
func (d *Driver) guardExpired(ctx context.Context, db *sql.DB, l PromoteLock, now time.Time) error {
	d.guard.claimNow = claimState(l)
	g := &d.guard
	key := l.Candidate
	if g.cred == nil || !strings.EqualFold(peerKey(*g.cred), key) {
		g.nextRead = now.Add(lockRecheck)
		d.keepLock(now, key, "akun kandidat tidak ada di agent ini (agent dimulai ulang setelah kunci dipasang), kandidat tidak bisa diperiksa")
		return nil
	}
	addr := lockAddr(l)
	if addr == "" {
		g.nextRead = now.Add(lockRecheck)
		d.keepLock(now, key, "alamat kandidat tidak tercatat di kunci promosi, kandidat tidak bisa diperiksa")
		return nil
	}
	st := candidateAtLock(l, readPeerSign(ctx, dialAt(*g.cred, addr), peerTimeout, signPromoteOpen))
	if st.Reachable && st.SignHeld {
		// The candidate is opening writes now (or another session of its
		// MySQL holds the sign): not a read-only read, the grace starts
		// over and the lock is read again after lockRecheck.
		g.graceAt, g.nextRead = time.Time{}, now.Add(lockRecheck)
		d.keepLock(now, key, textCandidateOpening("kandidat", key, peerKey(dialAt(*g.cred, addr)), st.SignHolder))
		return nil
	}
	step := guardCandidateStep(st, !g.graceAt.IsZero())
	if step != guardUnreachable && step != guardPromoted {
		// Whatever its flags read, a candidate holding transactions this
		// server lacks took writes of its own: this master is never opened
		// beside it. A comparison that fails keeps the lock too (the
		// round's error; the next round reads again). A set that says
		// nothing of its transactions is unknown and keeps it as well.
		if candidateSetUnknown(st.GTIDExecuted) {
			g.graceAt, g.nextRead = time.Time{}, now.Add(lockRecheck)
			d.keepLock(now, key, candidateSetUnknownText(key, peerKey(dialAt(*g.cred, addr)), "dipertahankan"))
			return nil
		}
		own, err := peerOwnWrites(ctx, db, st.GTIDExecuted)
		if err != nil {
			return err
		}
		if own != "" {
			g.graceAt, g.nextRead = time.Time{}, now.Add(lockRecheck)
			d.keepLock(now, key, keptOwnText(key, peerKey(dialAt(*g.cred, addr)), own))
			return nil
		}
	}
	switch step {
	case guardUnreachable:
		g.graceAt, g.nextRead = time.Time{}, now.Add(lockRecheck)
		d.keepLock(now, key, candidateUnreachableReason(st))
	case guardPromoted:
		return d.guardPromotedStep(ctx, db, l, now, st)
	case guardAppsLocked:
		// Neither promoted nor proved a replica: the master is not opened
		// on it; the grace starts over once it reads read-only.
		g.graceAt, g.nextRead = time.Time{}, now.Add(lockRecheck)
		d.keepLock(now, key, candidateAppsLockedText(key, peerKey(dialAt(*g.cred, addr)))+guardTail(l, keptAppsLockedTail(l)))
	case guardGraceStart:
		// Read-only: still a replica. Read again after the grace.
		g.graceAt, g.nextRead = now, now.Add(lockGrace)
	default:
		// Read-only at both reads, a grace apart: the promotion to the
		// candidate did not happen. Another replica may have been
		// promoted instead (emergency, with this server out of the
		// panel's reach): every replica readable when the lock was set is
		// read before writes open here.
		uuid, err := serverUUID(ctx, db)
		if err != nil {
			return err
		}
		ownTx, err := masterOwnTxRead(ctx, db, uuid)
		if err != nil {
			return err
		}
		unreadable, writable, appsLocked, noOwn := readListed(ctx, *g.cred, l.Readable, l.ReadableAt, uuid, ownTx)
		switch {
		case writable != "":
			d.warnLimited("promote lock expired but another replica is a writable master with this server's transactions; quarantining",
				"candidate", key, "new_source", writable)
			_, err := d.selfQuarantine(ctx, writable, l.ReadableAt[writable], false)
			return err
		case len(unreadable) > 0:
			g.graceAt, g.nextRead = time.Time{}, now.Add(lockRecheck)
			// The hosts travel in the event's Hosts only, not again in its
			// reason (SP-9: an event over the panel's size is not judged).
			d.keepLock(now, key, "replika yang terbaca saat kunci dipasang tidak bisa dibaca sekarang", unreadable...)
			return nil
		case len(noOwn) > 0:
			// Writable, and this master holds nothing of its own to find in
			// it: not proved a replica. The grace stays, as for the
			// replicas locked for applications only.
			g.nextRead = now.Add(lockRecheck)
			d.warnLimited("promote lock expired but a listed replica is writable and this server holds no transactions of its own; lock kept",
				"candidate", key, "hosts", noOwn)
			d.keepLock(now, key, listedWritableNoOwnText(noOwn, maxReasonHosts, "dipertahankan")+guardTail(l, textListedWritableGuardTail+silentStillHolds(l)))
			return nil
		case len(appsLocked) > 0:
			// The candidate read read-only at both reads: the grace stays,
			// so the next read (lockRecheck) opens once the candidate still
			// reads read-only and these replicas read both ON. Not in the
			// event's Hosts: the panel words those as replicas that cannot
			// be read.
			g.nextRead = now.Add(lockRecheck)
			d.warnLimited("promote lock expired but a listed replica is locked for applications only; lock kept",
				"candidate", key, "hosts", appsLocked)
			d.keepLock(now, key, listedAppsLockedText(appsLocked, maxReasonHosts)+guardTail(l, textListedAppsGuardTail+silentStillHolds(l)))
			return nil
		}
		// The replicas silent when the lock was set are read as well.
		verdicts, _, err := readUnanswered(ctx, *g.cred, l.Unanswered, db, "")
		if err != nil {
			return err
		}
		if blocked := blockingVerdicts(verdicts); len(blocked) > 0 {
			d.keepUnanswered(now, key, blocked)
			return nil
		}
		// Every listed replica read read-only (or writable without this
		// server's transactions): open, under this server's own sign
		// (openUnderSign reads the candidate and the replicas once more
		// under it).
		guardRaceHook("before-open")
		h, err := d.host()
		if err != nil {
			return err
		}
		// On a context of its own, bounded: what the reads above left of
		// the tick's never cuts the opening short, and the sign is held
		// for one round at most.
		octx, cancel := context.WithTimeout(context.WithoutCancel(ctx), signRoundBudget)
		defer cancel()
		check := func(st PeerState) error { return d.guardUnderSignCheck(octx, db, l, st) }
		_, err = d.openUnderSign(octx, h, l, *g.cred, check)
		return d.guardOpenResult(ctx, db, l, now, err)
	}
	return nil
}

// guardPromotedStep is guardExpired on a candidate read writable: it
// holds this server's transactions (this server is quarantined under it)
// or it does not (the lock stays).
func (d *Driver) guardPromotedStep(ctx context.Context, db *sql.DB, l PromoteLock, now time.Time, st PeerState) error {
	g := &d.guard
	key, addr := l.Candidate, lockAddr(l)
	uuid, err := serverUUID(ctx, db)
	if err != nil {
		return err
	}
	if gtidHasUUID(st.GTIDExecuted, uuid) {
		// This agent's own read of the lock's candidate, writable at the
		// lock's address with the lock's server_uuid, is what keeps the
		// marker for it (keepsMarker).
		_, err := d.selfQuarantine(ctx, key, addr, keepsMarker(l, st))
		return err
	}
	g.graceAt, g.nextRead = time.Time{}, now.Add(lockRecheck)
	d.keepLock(now, key, "kandidat bisa ditulis tetapi gtid_executed-nya tidak memuat transaksi server ini")
	return nil
}

// guardUnderSignCheck is the guard's rule for the candidate's read st
// under the master's unlock sign: the same as at the second read (it must
// read read-only for every account, hold nothing of its own), and
// anything else leaves the lock, as the rounds before did.
func (d *Driver) guardUnderSignCheck(ctx context.Context, db *sql.DB, l PromoteLock, st PeerState) error {
	g := &d.guard
	key := l.Candidate
	readAt := peerKey(dialAt(*g.cred, lockAddr(l)))
	step := guardCandidateStep(st, true)
	if step != guardUnreachable && step != guardPromoted {
		if candidateSetUnknown(st.GTIDExecuted) {
			return &keepReason{Reason: candidateSetUnknownText(key, readAt, "dipertahankan")}
		}
		own, err := peerOwnWrites(ctx, db, st.GTIDExecuted)
		if err != nil {
			return err
		}
		if own != "" {
			return &keepReason{Reason: keptOwnText(key, readAt, own)}
		}
	}
	switch step {
	case guardUnreachable:
		return &keepReason{Reason: candidateUnreachableReason(st)}
	case guardPromoted:
		return &candidatePromoted{St: st}
	case guardAppsLocked:
		return &keepReason{Reason: candidateAppsLockedText(key, readAt) + keptAppsLockedTail(l)}
	}
	return nil
}

// guardOpenResult is guardExpired's handling of what openUnderSign
// answered: opened (nil), or the lock left for a reason, which is
// reported the way every other kept lock is.
func (d *Driver) guardOpenResult(ctx context.Context, db *sql.DB, l PromoteLock, now time.Time, err error) error {
	d.guard.claimNow = claimState(l)
	g := &d.guard
	key := l.Candidate
	restart := func() { g.graceAt, g.nextRead = time.Time{}, now.Add(lockRecheck) }
	if err == nil {
		g.reset(nil)
		d.warn("promote lock expired with the candidate still a replica; master unlocked", "candidate", key)
		d.enqueue(proto.EventLockExpired, proto.LockExpiredEvent{Action: "unlocked", Candidate: key})
		return nil
	}
	if errors.Is(err, errLockChanged) {
		// Removed (unlock-master) or replaced since the round read it:
		// left to the next round.
		return nil
	}
	if or, ok := errors.AsType[*openRefusal](err); ok {
		// The claim gate refused (P400, P401, P402) or the lock file could not
		// be written (P423, P424): the master stays locked and the next read
		// is a lockRecheck away, which reads the candidate first and
		// quarantines this server when it reads writable (guardExpired). The
		// text goes to the log, once an hour (a claimed lock stays refused).
		restart()
		if g.refusedAt.IsZero() || now.Sub(g.refusedAt) >= keptEvery {
			g.refusedAt = now
			d.warn(or.Msg)
		}
		return nil
	}
	if kr, ok := errors.AsType[*keepReason](err); ok {
		restart()
		d.keepLock(now, key, kr.Reason, kr.Hosts...)
		return nil
	}
	if cp, ok := errors.AsType[*candidatePromoted](err); ok {
		restart()
		return d.guardPromotedStep(ctx, db, l, now, cp.St)
	}
	if qn, ok := errors.AsType[*quarantineNeeded](err); ok {
		d.warnLimited("promote lock expired but another replica is a writable master with this server's transactions; quarantining",
			"candidate", key, "new_source", qn.NewSource)
		_, err := d.selfQuarantine(ctx, qn.NewSource, l.ReadableAt[qn.NewSource], false)
		return err
	}
	if lk, ok := errors.AsType[*listedKept](err); ok {
		switch {
		case lk.Held != nil:
			restart()
			d.keepLock(now, key, textCandidateOpening("replika", lk.Held.Key, lk.Held.ReadAt, lk.Held.Holder))
		case len(lk.Unreadable) > 0:
			restart()
			d.keepLock(now, key, "replika yang terbaca saat kunci dipasang tidak bisa dibaca sekarang", lk.Unreadable...)
		case len(lk.Unanswered) > 0:
			// The candidate read read-only at the reads: the grace stays.
			d.keepUnanswered(now, key, lk.Unanswered)
		case len(lk.NoOwn) > 0:
			// The candidate read read-only at the reads: the grace stays.
			g.nextRead = now.Add(lockRecheck)
			d.warnLimited("promote lock expired but a listed replica is writable and this server holds no transactions of its own; lock kept",
				"candidate", key, "hosts", lk.NoOwn)
			d.keepLock(now, key, listedWritableNoOwnText(lk.NoOwn, maxReasonHosts, "dipertahankan")+guardTail(l, textListedWritableGuardTail+silentStillHolds(l)))
		default:
			// The candidate read read-only at the reads: the grace stays,
			// as at the reads before.
			g.nextRead = now.Add(lockRecheck)
			d.warnLimited("promote lock expired but a listed replica is locked for applications only; lock kept",
				"candidate", key, "hosts", lk.AppsLocked)
			d.keepLock(now, key, listedAppsLockedText(lk.AppsLocked, maxReasonHosts)+guardTail(l, textListedAppsGuardTail+silentStillHolds(l)))
		}
		return nil
	}
	return err
}

// keptAppsLockedTail (P102, not in the spec; P722 in it) ends the guard's reason for
// a candidate read locked for applications only. It appears only at or
// past the deadline (GuardTick reads no candidate before it). It names the
// conditions under which the master then opens itself, not a time: the
// grace (two read-only reads in a row), a candidate set that says nothing
// or holds transactions this master lacks, a listed replica not read or
// not locked fully, and an agent restart (no candidate account) each keep
// the lock for as long as they hold. It names no retry of the promote: the
// panel refuses Ulangi of a planned promote not sent while its lock record
// stands; a sent one is followed on its job page.
func keptAppsLockedTail(l PromoteLock) string {
	return keptAppsLockedOpens + silentStillHolds(l) + keptAppsLockedJob
}

const (
	keptAppsLockedOpens = "; sesudah itu master ini membuka kuncinya sendiri bila kandidat itu terbaca terkunci penuh pada dua " +
		"pemeriksaan berturut-turut, gtid_executed-nya memuat GTID dan tidak memuat transaksi yang tidak ada di master ini, setiap " +
		"replika yang terbaca saat kunci dipasang terbaca lagi dan terkunci penuh, dan agent master ini tidak dimulai ulang sejak " +
		"kunci dipasang"
	keptAppsLockedJob = ". Bila halaman Pekerjaan menampilkan promote ke kandidat itu yang masih menunggu jawaban, ikuti petunjuk " +
		"pada pekerjaan itu dulu"
)

// maxReasonHosts is how many hosts a kept lock's reason names.
const maxReasonHosts = 5

// guardStep is what the guard does with the candidate's read at the
// lock's deadline.
type guardStep int

const (
	guardUnreachable guardStep = iota // keep the lock, read again
	guardPromoted                     // applications can write: the candidate took over (quarantine, or keep)
	guardAppsLocked                   // read_only ON, super_read_only OFF: keep the lock, read again
	guardGraceStart                   // read-only for every account: still a replica, read again after the grace
	guardGraceDone                    // read-only for every account at both reads: the listed replicas, then open
)

// guardCandidateStep is guardExpired's decision on the candidate's read
// st; inGrace is whether the grace started at an earlier read-only read.
// Only a candidate that refuses writes from every account (NoWrites) is
// still a replica; one whose applications can write (AppsWrite) is taken
// for promoted; read_only ON with super_read_only OFF is neither, and the
// master is never opened on it.
func guardCandidateStep(st PeerState, inGrace bool) guardStep {
	switch {
	case !st.Reachable:
		return guardUnreachable
	case AppsWrite(st.ReadOnly):
		return guardPromoted
	case !NoWrites(st.ReadOnly, st.SuperReadOnly):
		return guardAppsLocked
	case !inGrace:
		return guardGraceStart
	}
	return guardGraceDone
}

// serverUUID is db's @@global.server_uuid.
func serverUUID(ctx context.Context, db *sql.DB) (string, error) {
	var uuid string
	if err := db.QueryRowContext(ctx, "SELECT @@global.server_uuid").Scan(&uuid); err != nil {
		return "", fmt.Errorf("baca server_uuid: %w", err)
	}
	return uuid, nil
}

// keepLock records that the lock stays past its deadline, reporting it
// the first time, at once whenever the set of unreadable hosts differs
// from the last one reported (another keep reason came first, or the set
// changed: the hosts are what the operator acts on), and otherwise at
// most every keptEvery; hosts are the listed replicas (host:port) that
// could not be read, when that is why. A report is queued (enqueue) and
// stays queued until it is sent. The caller holds promoteMu.
func (d *Driver) keepLock(now time.Time, key, reason string, hosts ...string) (reported bool) {
	g := &d.guard
	hosts = slices.Clone(hosts)
	slices.Sort(hosts)
	if !g.keptAt.IsZero() && now.Sub(g.keptAt) < keptEvery && slices.Equal(hosts, g.keptHosts) && g.keptClaim == g.claimNow {
		return false
	}
	d.warn("promote lock expired but kept", "candidate", key, "reason", reason, "hosts", hosts)
	d.enqueue(proto.EventLockExpired, proto.LockExpiredEvent{Action: "kept", Candidate: key, Reason: reason, Hosts: hosts})
	g.keptAt, g.keptHosts, g.keptClaim = now, hosts, g.claimNow
	return true
}

// claimState is the part of a lock a kept reason depends on besides its hosts.
func claimState(l PromoteLock) string {
	return fmt.Sprintf("%v/%d", l.Claimed, l.ClaimRule)
}

// selfQuarantine makes this server read-only for good (PERSIST, both
// flags) and pins it quarantined under newSource (host:port, as the
// panel names its new master, which rebuild commands match), recording
// addr, the address that host was verified at, for the agent's own reads
// of it (Pins.SourceDial); it removes the promote lock. Last it writes
// the start lock (startlock.go), then queues the quarantine notice for
// the panel, and returns the start lock's state; a start lock that
// cannot be written leaves the quarantine in place. Once the pin is
// written the start lock is written even when removing the promote lock
// fails. The caller holds promoteMu.
//
// The promote lock marker (spec 5.3 items 3 and 4). keepMarker is true only
// when this server's own agent, with MySQL up, read the standing lock's
// candidate writable at the lock's recorded address with the lock's
// server_uuid (keepsMarker): then the marker is the candidate's to finish
// with, and the order is the role pin, then the keep bit, with no marker
// write and no lift. Otherwise the marker becomes dbp-nobody, decided by what
// the flags read now: a server that is not read-only for every account is
// marked first, with no lift, and then made read-only; a server that reads
// read-only (or whose flags cannot be read) is made read-only for good and
// pinned first, and marked last through the lift gate. A marker error is
// logged and never fails the quarantine: the pin stands without the bit, and
// the quarantine guard resets a lock marker (or one it cannot read) on each of
// its rounds.
//
// A crash after each step. keepMarker: before the pin, this server is
// still the locked master and the guard asks again; after the pin and before
// the bit, it is quarantined with no bit, so the guard resets the marker (the
// candidate is then refused and finishes by root's way, P264 or P308); after
// the bit, the lock file may remain (R113) and stays harmless, and the bit
// keeps the marker. Without keepMarker: a crash anywhere leaves no bit, and
// the guard resets whatever lock marker is left.
func (d *Driver) selfQuarantine(ctx context.Context, newSource, addr string, keepMarker bool) (proto.StartLockState, error) {
	var lock proto.StartLockState
	if d.pins == nil {
		return lock, fmt.Errorf("karantina butuh pin peran")
	}
	h, err := d.host()
	if err != nil {
		return lock, err
	}
	db, err := openForQuarantine(ctx, h)
	if err != nil {
		return lock, err
	}
	defer db.Close()
	markLast := !keepMarker
	if !keepMarker && !flagsLocked(ctx, db) {
		// Not read-only for every account: nothing to lift, so the marker
		// goes first and the flags after it; unless a backup lock is
		// visible, behind which the marker would wait its whole bound
		// while new writes go on: the flags' lock statement is then queued
		// at once and the marker comes after the pin (S4 there; the guard
		// writes it once the backup lock is gone).
		if id, account, held, _ := BackupLockHolder(ctx, db); held {
			d.warn("backup lock held during the quarantine: the flags are locked first, the promote lock marker after them",
				"holder", id, "account", account)
		} else {
			d.quarantineMarkNobody(ctx, db, "before the flags")
			markLast = false
		}
	}
	if err := d.persistReadOnlyBounded(ctx, db); err != nil {
		return lock, accountError(err)
	}
	if err := d.setQuarantined(newSource, addr); err != nil {
		return lock, fmt.Errorf("MySQL sudah read-only, tetapi pin quarantined gagal ditulis: %w", err)
	}
	if keepMarker {
		// After the role pin: the bit is never written under another role.
		if err := d.pins.SetQuarantineKeepsMarker(); err != nil {
			d.warn("quarantine written without the keep bit; the guard resets the promote lock marker", "err", err)
		}
	}
	// MySQL is up and was not quarantined: there is no start to report.
	d.startLockProved, d.qUp = true, true
	clearErr := clearLock(d.pins)
	if markLast {
		d.quarantineMarkNobody(ctx, db, "after the pin")
	}
	if clearErr != nil {
		d.lockStart(ctx, h)
		return lock, fmt.Errorf("server sudah dikarantina, tetapi kunci promosi gagal dihapus: %w", clearErr)
	}
	d.guard.reset(nil)
	d.warn("server quarantined under its new master", "new_source", newSource, "verified_addr", addr, "marker_kept", keepMarker)
	// The start lock first, then the notice for the panel.
	lock = d.lockStart(ctx, h)
	d.enqueue(proto.EventQuarantined, proto.QuarantinedEvent{NewSource: newSource})
	return lock, nil
}

// keepsMarker reports whether st, this server's own read of the standing
// lock l's candidate at the lock's recorded address, shows the candidate
// writable for applications with the server_uuid the lock recorded: the one
// read that lets a quarantine keep the promote lock marker. A lock that
// records no server_uuid (an older agent's) never does.
func keepsMarker(l PromoteLock, st PeerState) bool {
	return st.Reachable && AppsWrite(st.ReadOnly) && l.CandidateUUID != "" && strings.EqualFold(st.ServerUUID, l.CandidateUUID)
}

// flagsLocked reports whether db's server reads read-only for every account
// (both flags ON). A read that fails says nothing and counts as locked, the
// order that never writes the marker before the flags are on.
func flagsLocked(ctx context.Context, db *sql.DB) bool {
	var sro, ro bool
	if err := db.QueryRowContext(ctx, "SELECT @@global.super_read_only, @@global.read_only").Scan(&sro, &ro); err != nil {
		return true
	}
	return NoWrites(ro, sro)
}

// markNobodyQuarantined writes dbp-nobody on the server db is connected to
// for a quarantine, under the lock file's flock (spec 5.3 one rule: the
// quarantine removes the lock file and writes dbp-nobody, never a lock
// marker; the flock is taken before the lift gate); markPromote lifts
// super_read_only through the lift gate only when it reads ON. It runs
// on a context of its own so that a cancelled caller never leaves it half
// done; a lift that is open is never left open by it. The error is the
// caller's to log: it never fails a quarantine.
func (d *Driver) markNobodyQuarantined(ctx context.Context, db *sql.DB) error {
	return markNobodyUnderFlock(ctx, db, d.pins, d.liftGate(), d.markLogf)
}

// markNobodyUnderFlock is the body of markNobodyQuarantined, for a caller
// that has no Driver (the CLI's set-role): dbp-nobody under the lock file's
// flock of pins, through the lift gate g. When the server has no
// dbpanel_cek account it removes the privilege rows left for a dbp- schema
// without one (errOrphanMarker) and returns nil if there were some; with
// none it returns errNoReplAccount as markPromote does.
func markNobodyUnderFlock(ctx context.Context, db *sql.DB, pins *Pins, g *liftGate, logf func(level, format string, args ...any)) error {
	return markNobodyUnderFlockMode(ctx, db, pins, g, logf, false)
}

// markNobodyUnderFlockNoted is markNobodyUnderFlock for root's set-role
// (ResetMarkerBeforeRoleChange): on a pinned master a leftover -u marker
// goes through nobodyForLeftover, which writes the note first (R280 I-1).
func markNobodyUnderFlockNoted(ctx context.Context, db *sql.DB, pins *Pins, g *liftGate, logf func(level, format string, args ...any)) error {
	return markNobodyUnderFlockMode(ctx, db, pins, g, logf, true)
}

func markNobodyUnderFlockMode(ctx context.Context, db *sql.DB, pins *Pins, g *liftGate, logf func(level, format string, args ...any), noted bool) error {
	mctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lockFlockWait+markerBudget)
	defer cancel()
	unflock, err := pins.flockLock()
	if err != nil {
		return err
	}
	defer unflock()
	write := func() error { return markPromoteFn(mctx, db, g, nobodyMarkerName, logf, false) }
	if noted {
		err = nobodyForLeftover(mctx, db, pins, write, nil, nil)
	} else {
		err = write()
	}
	if _, noAccount := err.(errNoReplAccount); noAccount {
		return clearOrphanMarkerRows(mctx, db, g, logf)
	}
	return err
}

// quarantineMarkNobody is markNobodyQuarantined for selfQuarantine: a failure
// is only logged.
func (d *Driver) quarantineMarkNobody(ctx context.Context, db *sql.DB, when string) {
	if err := d.markNobodyQuarantined(ctx, db); err != nil {
		d.warn("quarantine: promote lock marker dbp-nobody not written; the guard tries again", "when", when, "err", err)
	}
}

func (d *Driver) warn(msg string, args ...any) {
	if d.Logger != nil {
		d.Logger.Warn(msg, args...)
	}
}

// warnEvery is how often warnLimited logs the same message at most.
const warnEvery = time.Minute

// warnLimited is warn at most once per warnEvery for the same msg: for
// the guard's warnings that repeat every round while a fault lasts or
// flaps (FR-11; the monitor limits its own the same way).
func (d *Driver) warnLimited(msg string, args ...any) {
	now := time.Now()
	d.warnMu.Lock()
	last, seen := d.warnAt[msg]
	if seen && now.Sub(last) < warnEvery {
		d.warnMu.Unlock()
		return
	}
	if d.warnAt == nil {
		d.warnAt = map[string]time.Time{}
	}
	d.warnAt[msg] = now
	d.warnMu.Unlock()
	d.warn(msg, args...)
}

// textLockMarkerFailed (P310) refuses a lock whose marker could not be
// written: the master is not locked and no lock file stands. The cause is
// the marker's own error, bounded.
const textLockMarkerFailed = "tanda kunci promote untuk kandidat %s tidak bisa dipasang di MySQL server ini (%s); master tidak dikunci"

// markerStartTimeBudget bounds the read of the MySQL start time for a lock
// marker.
const markerStartTimeBudget = 10 * time.Second

// writeLockMarker is the marker step of markWithLease, run inside the lock file's
// flock after every other refusal: with the nonce it is given, the start time read on the
// same server the marker is written to (db), then the lock marker for the
// candidate with server_uuid candUUID. It sets l.Nonce and l.Boot.
//
// Any error is P310 (a lockStandsError) and the caller then writes no lock
// file and sends no lock statement. After such an error the state of the
// marker on the server is unknown: it may be the old one (absent or
// dbp-nobody), a lock marker already granted (the new one, with the old
// one's revoke not done or not reported) or two markers. All of these are
// safe: there is no lock file and the master is not locked, two markers
// read as unreadable (a candidate refuses on them, never reads "none"), and
// a lock marker beside a master that is not locked opens nothing by itself:
// the candidate still requires the old master to read locked (lockedVerdict)
// and the marker only adds a condition. The next lock or opening replaces
// the marker (markPromote revokes every other dbp- grant it reads). The pool
// db allows several connections (openAdmin: four), as markPromote needs two.
func (d *Driver) writeLockMarker(ctx context.Context, db *sql.DB, key, candUUID, nonce string, l *PromoteLock, lease *leaseSession) (undo func(), err error) {
	refuse := func(err error) (func(), error) {
		d.warn("promote lock marker not written; no lock taken", "candidate", key, "err", err)
		cause := cutText(err.Error(), maxPeerErr)
		if ae, ok := errors.AsType[*armedError](err); ok {
			cause += ae.exit // after the cut: the exit is never cut away
		}
		return nil, &lockStandsError{pe: &commands.ParamError{Msg: fmt.Sprintf(textLockMarkerFailed, key, cause)}}
	}
	bctx, cancel := context.WithTimeout(ctx, markerStartTimeBudget)
	conn, err := db.Conn(bctx)
	if err != nil {
		cancel()
		return refuse(fmt.Errorf("buka sambungan MySQL: %w", err))
	}
	boot, err := readBootEpoch(bctx, conn)
	conn.Close()
	cancel()
	if err != nil {
		return refuse(err)
	}
	// The lease rule applies from this version on: the marker is the -u form
	// (64 characters, spec 6.1); an agent of this version never writes the
	// 62-character one.
	// markerUUID also folds case: MySQL may report a server_uuid in
	// capitals, and the candidate compares the lower-case form.
	uuid32 := markerUUID(candUUID)
	name := lockMarkerNameU(uuid32, nonce, boot)
	// Invariant A (ruling R284 1.2): armed(N) is on disk, read back, before
	// the -u GRANT is sent, in this flock hold. A failed arm sends nothing.
	if err := d.pins.arm(ArmedEntry{Nonce: nonce, UUID: uuid32, At: d.now()}); err != nil {
		return refuse(err)
	}
	repair := func(grantErr error) {
		err := d.repairMarker(ctx, db)
		if err != nil && lease != nil {
			// The -u marker may stand with no lock file behind it: the lease
			// is kept until dbp-nobody is written (closeLeaseAfterFailedLock).
			lease.nobodyPending.Store(true)
		}
		switch {
		case err == nil && markerStatementsEnded(grantErr):
			// A2: dbp-nobody is written while lease N is held and the -u
			// statement ended for certain (an answer or a confirmed stop); an
			// unconfirmed stop (S3) may still land, so armed(N) stays.
			if derr := d.pins.disarm(nonce); derr != nil {
				d.warn("promote armed entry not removed after the lock marker was returned to dbp-nobody", "err", derr)
			}
		case markerProvenUnwritten(grantErr):
			// A9 (ruling R288): no -u GRANT was sent, or the server refused
			// the only one: no -u(N) was set, whatever dbp-nobody's write
			// did.
			if derr := d.pins.disarm(nonce); derr != nil {
				d.warn("promote armed entry not removed after the server refused the lock marker", "err", derr)
			}
		}
	}
	if err := markPromoteFn(ctx, db, d.liftGate(), name, d.markLogf, false); err != nil {
		// The GRANT may have been applied before the error: a lock marker
		// would then stand with no lock file (spec 5.3, one rule). Still
		// inside the flock, put it back to nobody; the refusal is the same
		// whether or not that works.
		repair(err)
		return refuse(err)
	}
	l.Nonce, l.Boot = nonce, boot
	return func() { repair(nil) }, nil
}

// markerStatementsEnded reports whether the -u statements that ended with err
// cannot land later (ruling R284 A2): no error, an answer of the server, or a
// stop confirmed (S2). Any other error, an unconfirmed stop (S3) among them,
// keeps armed(N).
func markerStatementsEnded(err error) bool {
	if se, ok := errors.AsType[*stoppedError](err); ok {
		return !se.unconfirmed
	}
	return knownOutcome(err)
}

// repairMarker returns the marker to dbp-nobody after a lock whose lock file
// did not follow it (spec 5.3: a lock marker stands only with its lock
// file). The caller holds the lock file's flock when it must be one hold with
// the marker's write. Best effort on a context of its own: a failure is
// logged and never changes the answer of the lock.
func (d *Driver) repairMarker(ctx context.Context, db *sql.DB) error {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), markerBudget+markerStartTimeBudget)
	defer cancel()
	err := markPromoteFn(rctx, db, d.liftGate(), nobodyMarkerName, d.markLogf, false)
	if err != nil {
		d.warn("promote lock marker not returned to dbp-nobody after a lock that was not taken", "err", err)
	}
	return err
}

// markPromoteFn is markPromoteOpt; tests replace it.
var markPromoteFn = markPromoteOpt

// markLogf is markPromote's log function: the driver's logger.
func (d *Driver) markLogf(level, format string, args ...any) {
	if d.Logger == nil {
		return
	}
	msg := fmt.Sprintf(format, args...)
	switch level {
	case "error":
		d.Logger.Error(msg)
	case "warn":
		d.Logger.Warn(msg)
	default:
		d.Logger.Info(msg)
	}
}

// markNobodyIfUnlocked writes dbp-nobody on the server db is connected to,
// under the lock file's flock and only when no lock file stands: a lock file
// (a promote lock, a lock-master lock, or one that cannot be read) keeps the
// marker as it is. The marker and the lock file are written under the same
// flock (WriteLockIfNoneMarked), so this cannot run between them. The lift
// of super_read_only, when the master is read-only, goes through the lift
// gate inside markPromote. db must allow two connections.
func (d *Driver) markNobodyIfUnlocked(ctx context.Context, db *sql.DB) error {
	return d.markNobodyIfUnlockedOpt(ctx, db, false)
}

// markNobodyIfUnlockedOpt is markNobodyIfUnlocked; with noLift it never
// lifts super_read_only (the write fails with errMarkerNoLift when it is ON).
func (d *Driver) markNobodyIfUnlockedOpt(ctx context.Context, db *sql.DB, noLift bool) error {
	_, _, readErr, err := markNobodyIfUnlockedFlock(ctx, db, d.pins, d.liftGate(), d.markLogf, noLift, false, nobodyPlain)
	if readErr != nil {
		return fmt.Errorf("berkas kunci promosi tidak terbaca, dbp-nobody tidak ditulis: %w", readErr)
	}
	return err
}

// markNobodyIfUnlockedNoted is markNobodyIfUnlocked for a path that may meet
// a leftover -u marker on a read-only master (the load-marker step, R280
// I-1): the write goes through nobodyForLeftover, which writes the note.
func (d *Driver) markNobodyIfUnlockedNoted(ctx context.Context, db *sql.DB) error {
	_, _, readErr, err := markNobodyIfUnlockedFlock(ctx, db, d.pins, d.liftGate(), d.markLogf, false, false, nobodyNoted)
	if readErr != nil {
		return fmt.Errorf("berkas kunci promosi tidak terbaca, dbp-nobody tidak ditulis: %w", readErr)
	}
	return err
}

// The modes of markNobodyIfUnlockedFlock.
const (
	// nobodyPlain writes dbp-nobody as it is: the paths whose marker is the
	// lock's own, or that open M (no note, R280).
	nobodyPlain = iota
	// nobodyNoted writes through nobodyForLeftover (the note first).
	nobodyNoted
	// nobodyForLockMaster is nobodyNoted for root's lock-master: a note that
	// stands, read under the flock before and after the write, is the
	// refusal (*LeftoverNoteStands, P465) and nothing is written before it.
	nobodyForLockMaster
)

// markNobodyIfUnlockedFlock is the body of markNobodyIfUnlockedOpt for a
// caller that has no Driver (root's lock-master and unlock-master): under
// pins' flock it reads the lock file; a lock that stands is returned with
// stands true and nothing written; a lock file that cannot be read is
// readErr and nothing is written; else dbp-nobody is written through gate g
// (with cli, only after reading the marker: ensureNobodyCLI).
// err is the flock's or the write's. With cli, a server with no dbpanel_cek
// account is the "nothing to clear" state: the privilege rows left for a dbp-
// schema without an account are removed (clearOrphanMarkerRows), and when
// there are none err is nil; rows that cannot be read or removed stay an
// error, never "none".
func markNobodyIfUnlockedFlock(ctx context.Context, db *sql.DB, pins *Pins, g *liftGate, logf func(level, format string, args ...any),
	noLift, cli bool, mode int) (cur PromoteLock, stands bool, readErr, err error) {
	unflock, err := pins.flockLock()
	if err != nil {
		return PromoteLock{}, false, nil, err
	}
	defer unflock()
	noteStands := func() error {
		if n, stands := pins.ReadLeftoverNote(); stands {
			return &LeftoverNoteStands{What: LeftoverNoteLockMaster, Note: n}
		}
		return nil
	}
	if mode == nobodyForLockMaster {
		// Ruling R284 3.2: every ArmedOpen entry is converted into the note
		// first (P471, P476), then the note refuses (P465).
		if err := convertArmed(ctx, pins, armedConv{db: db, exemptYoung: true, now: time.Now()}); err != nil {
			return PromoteLock{}, false, nil, err
		}
		if err := noteStands(); err != nil {
			return PromoteLock{}, false, nil, err
		}
	}
	cur, stands, rerr := pins.ReadLock()
	if rerr != nil {
		return PromoteLock{}, false, rerr, nil
	}
	if stands {
		return cur, true, nil, nil
	}
	write := func() error {
		if cli {
			return ensureNobodyCLI(ctx, db, g, logf, noLift)
		}
		return markPromoteFn(ctx, db, g, nobodyMarkerName, logf, noLift)
	}
	if mode == nobodyPlain {
		return PromoteLock{}, false, nil, write()
	}
	err = nobodyForLeftover(ctx, db, pins, write, nil, nil)
	if mode == nobodyForLockMaster {
		if nerr := noteStands(); nerr != nil {
			return PromoteLock{}, false, nil, nerr
		}
	}
	return PromoteLock{}, false, nil, err
}

// markNobodyCLI writes dbp-nobody for root's CLI (the caller holds the lock
// file's flock): a server with no dbpanel_cek account is "nothing to clear"
// after the privilege rows left for a dbp- schema were removed (none found
// is nil; rows that cannot be read or removed are an error, never "none").
func markNobodyCLI(ctx context.Context, db *sql.DB, g *liftGate, logf func(level, format string, args ...any), noLift bool) error {
	err := markPromoteFn(ctx, db, g, nobodyMarkerName, logf, noLift)
	if _, none := err.(errNoReplAccount); none {
		if err = clearOrphanMarkerRows(ctx, db, g, logf); err != nil {
			if _, none := err.(errNoReplAccount); none {
				err = nil
			}
		}
	}
	return err
}
