package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
)

// The leftover -u marker (spec 6.4, "Tanda tertinggal sesudah buka paksa atau
// nobody yang gagal" and "Tanda -u tanpa berkas kunci, apa pun benderanya").
//
// A marker of the -u form that stands on this server while no lock file
// carries its nonce is left over: a late LockWrites of a failed
// lockForPromote (S3), or an opening whose nobody did not land. The agent
// writes dbp-nobody for it every leftoverMarkerEvery, through the same
// helper as every marker write (markPromoteFn: boundedExec on a writable M,
// liftedWrite with S4 on a read-only one), and every path that locks M or
// makes it a replica writes nobody first and refuses when it cannot. The
// opening paths refuse with P418a while the marker stands on a read-only M.
//
// Nothing in production writes a -u marker before Task 15, so every check
// here acts only on a server whose own marker is -u.

// leftoverMarkerEvery is how often the guard looks for, and retries to
// replace, a leftover -u marker.
const leftoverMarkerEvery = 30 * time.Second

// textMarkerLeftFmt is P418, the cause being why dbp-nobody was not written.
const textMarkerLeftFmt = "tanda kunci promote lama masih ada di MySQL server ini (%v); agent mencoba menggantinya setiap 30 detik. Selama itu server ini tidak dikunci lagi (mengunci dari panel dan sudo dbpanel agent lock-master ditolak). Bila ini bertahan, periksa sambungan yang memegang kunci backup atau hak dbpanel_repl (lihat log agent)"

// textLeftoverRefusesOpenFmt is P418a.
const textLeftoverRefusesOpenFmt = "server ini tidak dibuka: tanda kunci promote lama masih ada di MySQL server ini (%v), dan selama tanda itu ada, kandidat promote lama bisa menerima server ini sebagai master yang terkunci. Agent mencoba menggantinya setiap 30 detik. Bila ini bertahan, periksa sambungan yang memegang kunci backup atau hak dbpanel_repl (lihat log agent), atau jalankan di server ini sudo dbpanel agent unlock-master tanpa --ya: ia menawarkan jalan terakhir \"buka paksa\" dengan syaratnya"

// textFlockBusyForMarker is P449 (not in the spec): a path that must write
// dbp-nobody first found a -u marker and could not check it against the lock
// file, because the lock file's flock was busy or a read failed. %v is why.
const textFlockBusyForMarker = "server ini tidak dikunci dan tidak dijadikan replika karena tanda kunci promote di MySQL-nya atau berkas kunci promote belum bisa diperiksa (%v). Ulangi beberapa saat lagi; bila ini bertahan, lihat log agent"

// textOpenUnchecked is P450 (not in the spec): an opening path could not
// check the promote lock marker or lock file on a master that reads
// read-only (or whose flags it could not read), and opened nothing. %v is why.
const textOpenUncheckedFmt = "master ini tidak dibuka: tanda kunci promote atau berkas kunci promote di server ini belum bisa diperiksa (%v), jadi tidak ada yang dibuka. Ulangi beberapa saat lagi; bila ini bertahan, lihat log agent atau jalankan di server ini sudo dbpanel agent unlock-master"

// textMarkerLeftNoRetryFmt is P451 (not in the spec): P418 for a server
// whose role has no guard round that retries, so the exit is the command.
const textMarkerLeftNoRetryFmt = "tanda kunci promote lama masih ada di MySQL server ini (%v), jadi server ini tidak dikunci atau dijadikan replika. Ulangi perintah ini untuk mencoba menggantinya lagi. Bila ini bertahan, periksa sambungan yang memegang kunci backup atau hak dbpanel_repl (lihat log agent)"

func textOpenUnchecked(err error) string { return fmt.Sprintf(textOpenUncheckedFmt, err) }

func textMarkerLeftNoRetry(err error) string { return fmt.Sprintf(textMarkerLeftNoRetryFmt, err) }

// errMarkerNotTried is the cause P418a shows before any round of the guard
// has tried to replace the marker.
var errMarkerNotTried = errors.New("belum diganti")

// textMarkerLeft is P418; a nil cause reads as not tried yet.
func textMarkerLeft(err error) string {
	if err == nil {
		err = errMarkerNotTried
	}
	return fmt.Sprintf(textMarkerLeftFmt, err)
}

// textLeftoverRefusesOpen is P418a.
func textLeftoverRefusesOpen(err error) string {
	if err == nil {
		err = errMarkerNotTried
	}
	return fmt.Sprintf(textLeftoverRefusesOpenFmt, err)
}

// leftoverMarker reports whether this server's own marker is a -u marker and
// no lock file stands with its nonce, whatever the flags (I2), and whether M
// reads read-only (either flag). The caller holds the lock file's flock
// (Mn-e): lockForPromote and CLI lock-master hold it from the marker's write
// to the lock file's, so that state is never read here. Quarantine is not
// checked. A marker or lock file that cannot be read is err and never "not
// left"; a server with no dbpanel_repl account has no marker.
func (d *Driver) leftoverMarker(ctx context.Context, db *sql.DB) (left, readOnly bool, err error) {
	if d.pins == nil {
		return false, false, nil
	}
	rctx, cancel := context.WithTimeout(ctx, markerStartTimeBudget)
	m, err := readOwnMarkerFn(rctx, db)
	cancel()
	if _, none := err.(errNoReplAccount); none {
		return false, false, nil
	}
	if err != nil {
		return false, false, &errMarkerUnread{err: err}
	}
	if m.Kind != markerLock || !m.Lease {
		return false, false, nil
	}
	l, standing, err := d.pins.ReadLock()
	if err != nil {
		return false, false, err
	}
	if standing && l.Nonce == m.Nonce {
		return false, false, nil
	}
	var ro, sro bool
	fctx, cancel := context.WithTimeout(ctx, markerStartTimeBudget)
	defer cancel()
	if err := db.QueryRowContext(fctx, "SELECT @@global.read_only, @@global.super_read_only").Scan(&ro, &sro); err != nil {
		return false, false, fmt.Errorf("baca read_only/super_read_only: %w", err)
	}
	return true, ro || sro, nil
}

// errMarkerUnread is leftoverMarker's error when the marker itself cannot be
// read (any other error comes after a -u marker was read).
type errMarkerUnread struct{ err error }

func (e *errMarkerUnread) Error() string { return e.err.Error() }
func (e *errMarkerUnread) Unwrap() error { return e.err }

// guardLeftoverMarker is the guard's part of the rule, run from GuardTick
// under promoteMu on a pinned master, at most every leftoverMarkerEvery. It
// takes the lock file's flock without waiting (a round that cannot is
// skipped and does not count), reads the marker and the lock file under it,
// and writes dbp-nobody when the marker is left over: on a writable M
// through boundedExec (10 s, no lift), on a read-only one through liftedWrite
// with S4 (markPromoteFn decides by super_read_only). Once nobody is
// written, a lease kept for it is released. A failure is P418 (writable M)
// or P418a (read-only M) in the log and the status, and the next try comes
// after leftoverMarkerEvery.
func (d *Driver) guardLeftoverMarker(ctx context.Context, h Host, now time.Time) {
	if d.pins == nil {
		return
	}
	d.markerLeftMu.Lock()
	next := d.markerLeftNext
	d.markerLeftMu.Unlock()
	if now.Before(next) {
		return
	}
	// A context of its own: a cancelled round never leaves a lift half done.
	mctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), markerBudget+markerStartTimeBudget)
	defer cancel()
	// Without the flock first: an honest marker (absent, nobody, the
	// 62-character form) never makes this guard hold it, so root's
	// lock-master and unlock-master never wait on a slow read here (R251).
	octx, ocancel := context.WithTimeout(mctx, markerStartTimeBudget)
	db, err := openAdmin(octx, h)
	ocancel()
	if err != nil {
		// MySQL is down: the next round tries again.
		return
	}
	defer db.Close()
	rctx, rcancel := context.WithTimeout(mctx, markerStartTimeBudget)
	m, err := readOwnMarkerFn(rctx, db)
	rcancel()
	if _, none := err.(errNoReplAccount); none {
		err = nil
		m = promoteMarker{}
	}
	if err != nil {
		d.setMarkerLeftNext(now)
		d.warnLimited("leftover marker: marker cannot be read", "err", err)
		return
	}
	if m.Kind != markerLock || !m.Lease {
		d.setMarkerLeftNext(now)
		d.setMarkerLeft("")
		return
	}
	// A -u marker: the decision is made under the flock (Mn-e, F11), tried
	// and never waited for; a busy round does not count.
	unlock, ok, err := d.pins.tryFlockLock()
	if err != nil {
		d.warnLimited("leftover marker: lock file flock cannot be tried", "err", err)
		return
	}
	if !ok {
		return
	}
	defer unlock()
	left, ro, err := d.leftoverMarker(mctx, db)
	d.setMarkerLeftNext(now)
	if err != nil {
		d.warnLimited("leftover marker: marker or lock file cannot be read", "err", err)
		return
	}
	if !left {
		d.setMarkerLeft("")
		return
	}
	if err := d.writeNobodyForLeftover(mctx, db); err != nil {
		d.setMarkerLeft(err.Error())
		if ro {
			d.warnLimited(textLeftoverRefusesOpen(err))
		} else {
			d.warnLimited(textMarkerLeft(err))
		}
		return
	}
	d.warn("leftover promote lock marker replaced by dbp-nobody")
}

// writeNobodyForLeftover writes dbp-nobody (a server with no replication
// account has no marker: done) and, once it is written, clears the status
// and releases a lease kept for it (spec 6.4, step 6). The caller holds the
// lock file's flock.
func (d *Driver) writeNobodyForLeftover(ctx context.Context, db *sql.DB) error {
	// Through the one helper that writes the note (R278, R280): durable
	// before dbp-nobody can land on a read-only M, after it when M reads
	// read-only only then; flags that cannot be read write neither.
	err := nobodyForLeftover(ctx, db, d.pins, func() error {
		return markPromoteFn(ctx, db, d.liftGate(), nobodyMarkerName, d.markLogf, false)
	}, d.warn)
	if _, none := err.(errNoReplAccount); none {
		err = nil
	}
	if err != nil {
		return err
	}
	d.setMarkerLeft("")
	if _, kept := d.leaseKeptForNobody(); kept {
		d.dropLease()
	}
	return nil
}

// guardPendingNote is the guard's retry of the note (R282, N-7): every round
// while server_uuids are kept for it, under the lock file's flock, tried and
// never waited for. A round that cannot take the flock does nothing.
func (d *Driver) guardPendingNote() {
	if d.pins == nil || len(d.pins.PendingNote()) == 0 {
		return
	}
	unlock, ok, err := d.pins.tryFlockLock()
	if err != nil || !ok {
		return
	}
	defer unlock()
	if err := d.pins.retryPendingNote(); err != nil {
		d.warnLimited("leftover promote lock marker replaced, but its candidate is not noted yet", "err", err)
		return
	}
	// The failure the status quoted was this note's: dbp-nobody stands since.
	d.setMarkerLeft("")
	d.warn("leftover promote lock marker's candidate noted on a later round")
}

func (d *Driver) setMarkerLeftNext(now time.Time) {
	d.markerLeftMu.Lock()
	d.markerLeftNext = now.Add(leftoverMarkerEvery)
	d.markerLeftMu.Unlock()
}

func (d *Driver) setMarkerLeft(cause string) {
	d.markerLeftMu.Lock()
	d.markerLeftCause = cause
	d.markerLeftMu.Unlock()
}

// leftoverStatus is the status line of the rule: P418 while the marker
// stands on a writable M, P418a while it stands on a read-only one; "" when
// the guard has no failed write to report. While a candidate is kept for the
// note because the note could not be written (R282, N-7), the cause names
// it, the agent directory and why.
func (d *Driver) leftoverStatus(ro, sro bool) string {
	d.markerLeftMu.Lock()
	cause := d.markerLeftCause
	d.markerLeftMu.Unlock()
	if d.pins != nil {
		if pc := d.pins.pendingNoteCause(); pc != "" {
			cause = pc
		}
	}
	if cause == "" {
		return ""
	}
	if ro || sro {
		return textLeftoverRefusesOpen(errors.New(cause))
	}
	return textMarkerLeft(errors.New(cause))
}

// leftoverCauseErr is the cause the opening refusals quote: the guard's last
// failure, or "not tried" when it has none.
func (d *Driver) leftoverCauseErr() error {
	d.markerLeftMu.Lock()
	defer d.markerLeftMu.Unlock()
	if d.markerLeftCause == "" {
		return nil
	}
	return errors.New(d.markerLeftCause)
}

// refuseLeftoverOpen is P418a for an opening path: a marker of the -u form
// stands with no lock file of its nonce on a read-only M. The caller holds
// the lock file's flock. Whatever cannot be read leaves the path as it was
// (it acts only on a -u marker).
func (d *Driver) refuseLeftoverOpen(ctx context.Context, h Host) error {
	// The note of a candidate that may have opened (P462) comes first, with
	// the marker still standing or already replaced.
	if err := d.refuseUnderNote(); err != nil {
		return err
	}
	unchecked := func(err error) error {
		return &commands.ParamError{Msg: textOpenUnchecked(err)}
	}
	db, err := openAdmin(ctx, h)
	if err != nil {
		// Neither the marker nor the flags can be read: closed (I-2).
		return unchecked(err)
	}
	defer db.Close()
	left, ro, err := d.leftoverMarker(ctx, db)
	if err != nil {
		// Closed when M reads read-only or its flags cannot be read; a
		// writable M is opened as it always was.
		var fro, fsro bool
		fctx, cancel := context.WithTimeout(ctx, markerStartTimeBudget)
		ferr := db.QueryRowContext(fctx, "SELECT @@global.read_only, @@global.super_read_only").Scan(&fro, &fsro)
		cancel()
		if ferr != nil || fro || fsro {
			return unchecked(err)
		}
		return nil
	}
	if !left {
		d.setMarkerLeft("")
		return nil
	}
	if !ro {
		return nil
	}
	return &commands.ParamError{Msg: textLeftoverRefusesOpen(d.leftoverCauseErr())}
}

// refuseLeftoverOpenFlocked is refuseLeftoverOpen for a path that holds no
// flock: it takes it, for a refusal path only, and goes on as it was when it
// cannot.
func (d *Driver) refuseLeftoverOpenFlocked(ctx context.Context, h Host) error {
	if d.pins == nil {
		return nil
	}
	unlock, ok, err := d.pins.tryFlockLock()
	if err != nil || !ok {
		return nil
	}
	defer unlock()
	return d.refuseLeftoverOpen(ctx, h)
}

// nobodyFirst is nobodyBeforeLock for a command handler: it opens a pool of
// its own; a server it cannot reach is the command's own to report.
func (d *Driver) nobodyFirst(ctx context.Context, h Host) error {
	db, err := openAdmin(ctx, h)
	if err != nil {
		return nil
	}
	defer db.Close()
	return d.nobodyBeforeLock(ctx, db)
}

// nobodyBeforeLock is the agent's "nobody first" rule for the paths that make
// M read-only or a replica (mysql.setReadOnly{on}, mysql.configure{replica},
// mysql.dumpFrom, mysql.cloneFrom): when this server's own marker is a -u
// marker with no lock file of its nonce it writes dbp-nobody first, and
// refuses with P418 when it cannot. A server whose marker is anything else
// costs one read of the marker and nothing more. The check that counts is
// made under the lock file's flock (Mn-e), so a lock being placed by
// lockForPromote is never mistaken for a leftover; a flock that stays busy,
// or a read that fails, is P449. The caller holds neither promoteMu nor the
// flock.
func (d *Driver) nobodyBeforeLock(ctx context.Context, db *sql.DB) error {
	if d.pins == nil {
		return nil
	}
	rctx, cancel := context.WithTimeout(ctx, markerStartTimeBudget)
	m, err := readOwnMarkerFn(rctx, db)
	cancel()
	if err == nil && (m.Kind != markerLock || !m.Lease) {
		d.setMarkerLeft("")
		return nil
	}
	if err != nil {
		if _, none := err.(errNoReplAccount); none {
			d.setMarkerLeft("")
		}
		return nil
	}
	mctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lockFlockWait+markerBudget+markerStartTimeBudget)
	defer cancel()
	unlock, err := d.pins.flockLock()
	if err != nil {
		return &commands.ParamError{Msg: fmt.Sprintf(textFlockBusyForMarker, err)}
	}
	defer unlock()
	left, _, err := d.leftoverMarker(mctx, db)
	if err != nil {
		return &commands.ParamError{Msg: fmt.Sprintf(textFlockBusyForMarker, err)}
	}
	if !left {
		d.setMarkerLeft("")
		return nil
	}
	if err := d.writeNobodyForLeftover(mctx, db); err != nil {
		if d.pins.Role() != roleMaster {
			// No guard round retries on this role, and no status line is
			// kept for it: the exit is the command (P451, R253).
			return &commands.ParamError{Msg: textMarkerLeftNoRetry(err)}
		}
		d.setMarkerLeft(err.Error())
		return &commands.ParamError{Msg: textMarkerLeft(err)}
	}
	return nil
}
