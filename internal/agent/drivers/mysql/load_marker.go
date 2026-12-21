package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// The promote lock marker after a load of a server that was never
// quarantined (spec 5.3 item 5, extended; C7b). A full dump or a clone copies
// the donor's dbpanel_repl grants, the donor's marker with them, onto the
// loaded server, which would then show a lock marker its own agent never
// wrote. Three places make sure it ends with dbp-nobody or no marker, all
// through the same step (checkLoadMarker): it reads the marker first; dbp-nobody,
// none, and a server with no replication account are left alone (no write,
// no lift); a lock marker or an unreadable one (orphan privilege rows
// included) is replaced with dbp-nobody under the lock file's flock, through
// the lift gate, so the server is never writable because of it.
//
//   - the end of the snapshot job (snapshot.go), when the stored login still
//     works: a failure fails the job (P341);
//   - mysql.configureReplication, the step after the load in every install
//     and resync of a replica, once the login works again after a load that
//     replaced the accounts: a failure fails the command (P341), so the job
//     cannot report success before the marker is settled;
//   - the replica's regular guard round, for as long as the record the job
//     wrote before the load (Pins.SetLoadMarkerPending) stands: it repairs a
//     job that died between the load and the step, with a back-off of 1, 2,
//     4, 8, then 10 minutes after a failure.
//
// The record is removed only by a step that read the marker (or root's
// set-role, which makes the same step).

// textLoadMarkerKept (P341, not in the spec): the step after a load found the
// promote lock marker a lock marker, or unreadable, and could not replace it
// with dbp-nobody. Argument: why.
const textLoadMarkerKept = `Setelah salinan data, tanda kunci promote di MySQL server ini masih tanda kunci atau tidak terbaca, dan agent tidak berhasil menggantinya dengan dbp-nobody (%v). Perbaiki sebabnya, lalu ulangi pekerjaan yang tadi gagal: tekan "Ulangi dari tahap ini" di halaman pekerjaan itu. Agent juga mencoba lagi sendiri tiap beberapa menit. Jangan jadikan server ini master sebelum tanda itu beres`

// textLoadPinsUnread (P368, not in the spec): the step after a load could not
// tell whether this server is a master because its pins cannot be read; it
// did not read the marker and changed nothing, record included. Argument: why.
const textLoadPinsUnread = `Setelah salinan data, agent belum bisa memeriksa tanda kunci promote di MySQL server ini karena pin peran agent tidak bisa dibaca (%v); tanda itu dan catatan pemeriksaannya dibiarkan. Perbaiki sebabnya, lalu ulangi pekerjaan yang tadi gagal: tekan "Ulangi dari tahap ini" di halaman pekerjaan itu. Jangan jadikan server ini master sebelum tanda itu beres`

// loadPinsUnreadError is checkLoadMarker's refusal when the role pin cannot be
// read: nothing was read or written.
type loadPinsUnreadError struct{ cause error }

func (e *loadPinsUnreadError) Error() string { return e.cause.Error() }
func (e *loadPinsUnreadError) Unwrap() error { return e.cause }

// loadMarkerKept is the operator text for a failed step after a load: P368
// when the pins could not be read, else P341.
func loadMarkerKept(err error) error {
	var u *loadPinsUnreadError
	if errors.As(err, &u) {
		return fmt.Errorf(textLoadPinsUnread, cutText(err.Error(), maxPeerErr))
	}
	return fmt.Errorf(textLoadMarkerKept, cutText(err.Error(), maxPeerErr))
}

// textLoadRecordNotWritten (P342, not in the spec): a load did not start because
// the record that makes the marker check certain could not be written
// first; nothing was changed. Argument: why.
const textLoadRecordNotWritten = `Catatan "pemeriksaan tanda kunci promote setelah salinan" tidak bisa ditulis di direktori agent (%v); tidak ada yang diubah di server ini. Perbaiki sebabnya, lalu tekan "Ulangi dari tahap ini"`

// loadMarkerTimeout bounds one run of the step outside the guard.
var loadMarkerTimeout = lockFlockWait + markerBudget + markerStartTimeBudget + 30*time.Second

// beginLoad is called before a snapshot job that marks no rebuild changes
// anything: it counts the load (the guard's step waits for it) and writes
// the record. A record that cannot be written refuses the load.
func (d *Driver) beginLoad() (gen string, err error) {
	d.loadsRunning.Add(1)
	gen, err = d.pins.SetLoadMarkerPending()
	if err != nil {
		d.loadsRunning.Add(-1)
		return "", fmt.Errorf(textLoadRecordNotWritten, cutText(err.Error(), maxPeerErr))
	}
	return gen, nil
}

// endLoad ends what beginLoad counted.
func (d *Driver) endLoad() { d.loadsRunning.Add(-1) }

// checkLoadMarker is the step: it reads the marker of the server db is
// connected to and resets a lock marker or an unreadable one to dbp-nobody;
// on success it removes the record for gen (an empty gen removes whatever
// stands). No marker at all is reset as well on a master with no lock file,
// and for a set-role record (SetRoleMarkerPending) on any role (reviews W5
// I-1, W6 rr1-1). The caller holds promoteMu. A master that holds a promote lock
// file is left alone, record and marker (the lock's own marker is the
// agent's); the lock file is read under the same flock the write takes.
func (d *Driver) checkLoadMarker(ctx context.Context, db *sql.DB, gen string) error {
	// Pins that cannot be read are not "not a master": the step stops with
	// the error and the record stays (an over-refusal, never a reset of the
	// marker of a master that holds a lock).
	role, rerr := d.pins.roleErr()
	if rerr != nil {
		return &loadPinsUnreadError{cause: rerr}
	}
	master := role == roleMaster
	if master {
		if _, locked, err := d.pins.ReadLock(); err != nil {
			return fmt.Errorf("berkas kunci promosi tidak terbaca: %w", err)
		} else if locked {
			return nil
		}
	}
	rctx, cancel := context.WithTimeout(ctx, markerStartTimeBudget)
	m, rerr := readOwnMarkerFn(rctx, db)
	cancel()
	_, noAccount := rerr.(errNoReplAccount)
	// An absent marker is written over too on a master with no lock file
	// (review W5 I-1: beside a live record of a candidate it lets that
	// candidate finish) and, whatever the role, for a set-role record (W6
	// rr1-1): the step then does what root's set-role away from quarantined
	// does itself (ResetMarkerBeforeRoleChange), so P343's retry ends with
	// dbp-nobody. A load's record keeps the after-load rule (task C7b): an
	// absent marker is left alone.
	overAbsent := master || IsRoleMarkerRecord(gen)
	settled := rerr == nil && (m.Kind == markerNobody || m.Kind == markerAbsent && !overAbsent)
	if !noAccount && !settled {
		var err error
		if master {
			// A leftover -u marker on a read-only master writes the note
			// first (R280 I-1).
			err = d.markNobodyIfUnlockedNoted(ctx, db)
		} else {
			err = d.markNobodyQuarantined(ctx, db)
		}
		if _, gone := err.(errNoReplAccount); err != nil && !gone {
			return err
		}
	}
	return d.pins.ClearLoadMarkerPending(gen)
}

// settleLoadedMarker is the step at the end of a snapshot job, on a
// connection of its own with the stored login; gen is the job's record. A
// failure is P341.
func (d *Driver) settleLoadedMarker(ctx context.Context, gen string) error {
	d.promoteMu.Lock()
	defer d.promoteMu.Unlock()
	if err := d.checkLoadMarkerOpen(ctx, gen); err != nil {
		return loadMarkerKept(err)
	}
	return nil
}

// checkLoadMarkerOpen opens the admin login and runs the step on it. The
// caller holds promoteMu.
func (d *Driver) checkLoadMarkerOpen(ctx context.Context, gen string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), loadMarkerTimeout)
	defer cancel()
	h, err := d.host()
	if err != nil {
		return err
	}
	db, err := openAdmin(ctx, h)
	if err != nil {
		return err
	}
	defer db.Close()
	return d.checkLoadMarker(ctx, db, gen)
}

// settleMarkerAfterConfigure is the step of mysql.configureReplication: when a
// record stands (a load began and no step has read the marker since) it
// makes the step now, before the command answers. A quarantined server is
// left to settleRebuilt, and a load running now to its own end. A failure is
// P341.
func (d *Driver) settleMarkerAfterConfigure(ctx context.Context) error {
	d.promoteMu.Lock()
	defer d.promoteMu.Unlock()
	if d.pins.Role() == roleQuarantined || d.loadsRunning.Load() > 0 {
		return nil
	}
	gen, pending, _ := d.pins.LoadMarkerPending()
	if !pending {
		return nil
	}
	if err := d.checkLoadMarkerOpen(ctx, gen); err != nil {
		return loadMarkerKept(err)
	}
	return nil
}

// guardLoadMarker is the guard round's part of the step: with a record
// standing, no load running, the server not quarantined (the quarantine
// guard has its own marker step) and the back-off over, it makes the step. A
// login that is refused is expected after a load that replaced the accounts
// (the step runs again when the account works); any other failure is logged
// and asked again after markerBackoff. Nothing here fails the round. The
// caller holds promoteMu.
func (d *Driver) guardLoadMarker(ctx context.Context, h Host, now time.Time) {
	if d.pins == nil || d.loadsRunning.Load() > 0 {
		return
	}
	gen, pending, perr := d.pins.LoadMarkerPending()
	if !pending {
		return
	}
	if perr != nil {
		d.warnLimited("load marker record cannot be read; the promote lock marker is checked anyway", "err", perr)
	}
	if now.Before(d.lmNext) {
		return
	}
	db, err := h.Open(ctx)
	if err != nil {
		if !LoginRefused(err) {
			d.warnLimited("promote lock marker after a load not checked: MySQL not reachable", "err", err)
		}
		return
	}
	defer db.Close()
	if err := d.checkLoadMarker(ctx, db, gen); err != nil {
		d.lmFails++
		d.lmNext = now.Add(markerBackoff(d.lmFails))
		d.warnLimited("promote lock marker after a load not reset to dbp-nobody; asking again later",
			"err", err, "retry_at", d.lmNext)
		return
	}
	d.lmFails, d.lmNext = 0, time.Time{}
}

// errNoLoadMarkerStep is returned by ResetMarkerBeforeRoleChange's seam when
// there is no pin directory.
var errNoLoadMarkerStep = errors.New("pin direktori tidak ada")

// ResetMarkerBeforeRoleChange is the step for root's set-role away from
// quarantined: on h (a logged-in admin host) it reads the marker and replaces
// a lock marker, no marker at all, or an unreadable one with dbp-nobody under
// pins' flock, through a lift gate on liftLock. dbp-nobody and no replication
// account are left alone with no write and no lift. No marker is written over
// for every role root picks (review W5 I-1): a candidate's live record that
// is not re-keyed passes the finishing rule beside an absent marker on its
// old master, whatever that server's new role, while dbp-nobody refuses it
// (P324), as after a quarantine that kept a lock marker. The returned error
// is why the marker could not be read or replaced.
func ResetMarkerBeforeRoleChange(ctx context.Context, h Host, pins *Pins, liftLock string) error {
	if pins == nil {
		return errNoLoadMarkerStep
	}
	ctx, cancel := context.WithTimeout(ctx, loadMarkerTimeout)
	defer cancel()
	// A MySQL that hangs at the login is cut like its marker read: set-role
	// master on a server whose MySQL hangs must not be held for the whole
	// step (the failure is P343 and the agent's retry).
	lctx, lcancel := context.WithTimeout(ctx, markerStartTimeBudget)
	db, err := h.Open(lctx)
	lcancel()
	if err != nil {
		return err
	}
	defer db.Close()
	rctx, rcancel := context.WithTimeout(ctx, markerStartTimeBudget)
	m, rerr := readOwnMarkerFn(rctx, db)
	rcancel()
	if _, noAccount := rerr.(errNoReplAccount); noAccount || (rerr == nil && m.Kind == markerNobody) {
		return nil
	}
	err = markNobodyUnderFlockNoted(ctx, db, pins, cliGate(liftLock, pins), cliLogf)
	if _, gone := err.(errNoReplAccount); gone {
		return nil
	}
	return err
}
