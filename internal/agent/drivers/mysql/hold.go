package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"time"
)

// The hold record (design item 2, behaviour 1): after a promote that did
// not finish, a replica that must not replicate again by itself carries
// it. This file writes, removes and reports it; enforcing it is not here.
//
// It is written in four places: a restore that held (ownWritesHeld, rule
// 1), mysql.setReadOnly on over a promote record on a writable replica
// (rule 2), the hold command (Task D10), and the agent itself, at start
// and at every guard round, on a locked replica pin holding a promote
// record (rule 4, guardHold). It is removed with the promote record by
// finishPromote, by a restore that starts replication again, by
// settleRebuilt and by root's set-role master; on a pinned master the
// guard removes it alone. Quarantine and unassigned keep both records.
//
// Pins.recMu orders every write and removal of the promote record and of
// the hold record in this process. It is a leaf: nothing else is taken
// under it. Pins.mu may be held when it is taken (SetRole,
// settleRebuilt); recMu is never held when Pins.mu is taken.

// HoldFile is the hold record in the pin directory (synced on write).
const HoldFile = "promote-hold"

// Hold: replication on this replica is held after a promote that did
// not finish. Cause is one of the HoldCause constants.
type Hold struct {
	OldSource string    // host:port of the master the promote was from
	At        time.Time // when the hold began (kept on a rewrite)
	Cause     string
}

const (
	HoldCauseRestore = "restore" // promote undone, own writes not excluded
	HoldCauseCommand = "command" // mysql.holdCandidate (Task D10)
	HoldCauseRelock  = "relock"  // mysql.setReadOnly on over a promote record
	HoldCauseFound   = "found"   // the agent found a locked replica holding a promote record
)

// holdCauses is every cause a hold record may carry; any other is a
// record that cannot be read.
var holdCauses = map[string]bool{HoldCauseRestore: true, HoldCauseCommand: true, HoldCauseRelock: true, HoldCauseFound: true}

type holdJSON struct {
	OldSource string `json:"old_source"`
	At        string `json:"at"`
	Cause     string `json:"cause"`
}

// writeHoldFile writes the hold record's JSON (writeJSON: synced, as the
// pins); tests wrap it.
var writeHoldFile = writeJSON

// WriteHold writes the record; one already on file keeps its At. It also
// removes the "opened" mark from the promote record on file (writeHold).
func (p *Pins) WriteHold(h Hold) error {
	p.recMu.Lock()
	defer p.recMu.Unlock()
	return p.writeHold(h)
}

// writeHold is the one place the hold record is written: WriteHold and
// WriteFoundHold both come here. A record already on file keeps its At;
// one that cannot be read is replaced. A zero At is now. The caller holds
// recMu.
//
// Every write of the hold record removes the "opened" mark from the
// promote record on file (design: a held server proves itself again
// through the verified path, never by an old mark), first: when the mark
// cannot be removed nothing is written and the error is returned. A
// promote record that is absent or cannot be read is left alone.
func (p *Pins) writeHold(h Hold) error {
	if err := p.clearOpenedMark(); err != nil {
		return err
	}
	if cur, ok, err := p.ReadHold(); err == nil && ok {
		h.At = cur.At
	}
	if h.At.IsZero() {
		h.At = time.Now()
	}
	return writeHoldFile(p.path(HoldFile), holdJSON{OldSource: h.OldSource, At: h.At.UTC().Format(time.RFC3339), Cause: h.Cause})
}

// clearOpenedMark rewrites the promote record without the mark when it has
// one; the caller holds recMu.
func (p *Pins) clearOpenedMark() error {
	m, ok, err := p.ReadPromoting()
	if err != nil || !ok || !m.Opened {
		return nil
	}
	m.Opened = false
	if err := p.writePromoting(m); err != nil {
		return fmt.Errorf("tanda terbuka pada catatan promote gagal dihapus: %w", err)
	}
	return nil
}

// WriteFoundHold is rule 4's write. Under recMu (the lock every write
// and removal of the promote record and of the hold record takes in
// this process) it reads both records again and writes the hold, with
// HoldCauseFound and seen.OldSource, only when the promote record on
// file equals seen and no hold record is on file. written is false,
// with a nil error, when it wrote nothing.
func (p *Pins) WriteFoundHold(seen Promoting, at time.Time) (written bool, err error) {
	p.recMu.Lock()
	defer p.recMu.Unlock()
	m, ok, err := p.ReadPromoting()
	if err != nil {
		return false, err
	}
	if !ok || !samePromoting(m, seen) {
		return false, nil
	}
	_, held, err := p.ReadHold()
	if err != nil {
		return false, err
	}
	if held {
		return false, nil
	}
	if err := p.writeHold(Hold{OldSource: seen.OldSource, At: at, Cause: HoldCauseFound}); err != nil {
		return false, err
	}
	return true, nil
}

// samePromoting reports whether two promote records are the same, field
// by field (At by Equal). The "opened" mark counts: a record marked since
// the guard read it is not the one it read, and no hold is written over it
// (a running promote's mark is never removed by the guard).
func samePromoting(a, b Promoting) bool {
	return a.Mode == b.Mode && a.OldSource == b.OldSource && a.At.Equal(b.At) && a.ConnID == b.ConnID && a.Boot == b.Boot &&
		a.Opened == b.Opened
}

// ReadHold reads the hold record; ok is false when there is none.
func (p *Pins) ReadHold() (Hold, bool, error) {
	var v holdJSON
	ok, err := readJSON(p.path(HoldFile), &v)
	if err != nil || !ok {
		return Hold{}, false, err
	}
	at, err := time.Parse(time.RFC3339, v.At)
	if err != nil {
		return Hold{}, false, fmt.Errorf("%s tidak valid: %v", p.path(HoldFile), err)
	}
	if !holdCauses[v.Cause] {
		return Hold{}, false, fmt.Errorf("%s tidak valid: sebab %q tidak dikenal", p.path(HoldFile), v.Cause)
	}
	return Hold{OldSource: v.OldSource, At: at, Cause: v.Cause}, true, nil
}

// ClearHold removes the hold record; none is not an error.
func (p *Pins) ClearHold() error {
	p.recMu.Lock()
	defer p.recMu.Unlock()
	return p.clearHold()
}

// clearHold is ClearHold; the caller holds recMu.
func (p *Pins) clearHold() error {
	if err := os.Remove(p.path(HoldFile)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("hapus %s: %w", p.path(HoldFile), err)
	}
	if err := syncDir(p.dir); err != nil {
		return fmt.Errorf("hapus %s: %w", p.path(HoldFile), err)
	}
	return nil
}

// ClearHoldAndPromoting removes the hold record, then the promote record:
// an end in between leaves a promote record without a hold, which the
// guard holds again on a locked replica, never a hold without its cause
// gone.
//
// A record that carries a lock nonce has it moved to the used-nonce list
// first; when that fails (or the record cannot be read) the error comes back
// and nothing is deleted.
func (p *Pins) ClearHoldAndPromoting() error {
	p.recMu.Lock()
	defer p.recMu.Unlock()
	return p.clearHoldAndPromotingLocked()
}

// clearHoldAndPromotingLocked is ClearHoldAndPromoting; the caller holds recMu.
func (p *Pins) clearHoldAndPromotingLocked() error { return p.clearHoldAndPromotingSpend(true) }

// ClearHoldAndPromotingKeepKey is ClearHoldAndPromoting that leaves the record's
// key off the used-nonce list (R266: a restore after a claim, with no opening
// statement sent, keeps the key so that Ulangi can finish).
func (p *Pins) ClearHoldAndPromotingKeepKey() error {
	p.recMu.Lock()
	defer p.recMu.Unlock()
	return p.clearHoldAndPromotingSpend(false)
}

// clearHoldAndPromotingSpend is the body of both; spend says whether a nonce in
// the record goes to the used list first. The caller holds recMu.
func (p *Pins) clearHoldAndPromotingSpend(spend bool) error {
	m, ok, err := p.ReadPromoting()
	if err != nil {
		return &errPromoteRecordUnreadable{cause: err}
	}
	if spend && ok && m.Nonce != "" {
		if err := p.addUsedNonceUpTo(m.Nonce, maxUsedNoncesHard); err != nil {
			return err
		}
	}
	if err := p.clearHold(); err != nil {
		return err
	}
	return p.clearPromoting()
}

// clearHoldAndPromotingUnread removes the hold record, then the promote
// record, for a record that could not be read (clearAfterPromote is the only
// caller, after it learned from the old master's marker that nothing can
// replay the record's nonce). spend is the nonce the marker carried ("" for
// none): it is added to the used-nonce list first, and when that fails
// nothing is removed. The record is read once more under the lock: one that
// has become readable meanwhile goes the ordinary way (its own nonce is
// spent too), so a record written since is never dropped unread.
func (p *Pins) clearHoldAndPromotingUnread(spend string) error {
	p.recMu.Lock()
	defer p.recMu.Unlock()
	if spend != "" {
		if err := p.addUsedNonceUpTo(spend, maxUsedNoncesHard); err != nil {
			return err
		}
	}
	if _, _, err := p.ReadPromoting(); err == nil {
		return p.clearHoldAndPromotingLocked()
	}
	if err := p.clearHold(); err != nil {
		return err
	}
	return p.clearPromoting()
}

// relockHold is rule 2, run by mysql.setReadOnly on, on a replica pin,
// before the lock statements: read_only read OFF and a readable promote
// record on file write the hold record (HoldCauseRelock, the record's old
// master). Without a promote record nothing is written (the load steps
// send the same command). A promote record or read_only that cannot be
// read writes nothing and is logged; the command runs as before, and a
// hold record that cannot be written is logged too: the guard's next
// round holds a locked replica with a promote record (foundHold).
func (d *Driver) relockHold(ctx context.Context, db *sql.DB) error {
	ro, err := replicaStartDB.readOnly(ctx, db)
	if err != nil {
		d.warn("mysql.setReadOnly on: read_only cannot be read; no hold record is written", "err", err)
		return nil
	}
	if ro {
		return nil
	}
	m, ok, err := d.pins.ReadPromoting()
	if err != nil {
		d.warn("mysql.setReadOnly on: promote record cannot be read; no hold record is written",
			"file", d.pins.path(PromotingFile), "err", err)
		return nil
	}
	if !ok {
		return nil
	}
	if err := d.pins.WriteHold(Hold{OldSource: m.OldSource, At: d.now(), Cause: HoldCauseRelock}); err != nil {
		d.warn("mysql.setReadOnly on: hold record not written", "err", err)
		return nil
	}
	d.warn("replication of this replica is held: locked again over a promote record", "old_source", m.OldSource)
	// skip_replica_start goes with the hold, not at the guard's next
	// round: a MySQL restart in between would start the channel the hold
	// stopped (review M2). The caller locks first and then answers P287.
	if err := d.ensureReplicaStartOff(ctx, db, true); err != nil {
		d.warn("mysql.setReadOnly on: skip_replica_start not persisted after the hold record", "err", err)
		return err
	}
	return nil
}

// heldSince is the hold record's time as unix seconds for mysql.status
// and the health report; 0 without one. A record that cannot be read
// gives 0 and is logged (the hold's enforcement reads it itself).
func (d *Driver) heldSince() int64 {
	if d.pins == nil {
		return 0
	}
	if p := d.pendingHold.Load(); p != nil {
		return p.h.At.Unix()
	}
	h, ok, err := d.pins.ReadHold()
	if err != nil {
		d.warnLimited("hold record cannot be read; held_since not reported", "file", d.pins.path(HoldFile), "err", err)
		return 0
	}
	if !ok {
		return 0
	}
	return h.At.Unix()
}

// promoteRequestsSeen counts every unit ever added to promoteReqs and
// never goes down (promoteReqs itself goes up and down). Rule 4 reads
// it before the records and requires it unchanged at the write.
func (d *Driver) promoteRequestsSeen() uint64 { return d.promoteSeen.Load() }

// holdStartTimeout bounds the hold check at agent start (Register): a
// MySQL that does not answer by then is checked again at the guard's
// next round.
const holdStartTimeout = 5 * time.Second

// holdAtStart is guardHold when the agent starts (Register, after
// settleLeftOpenAtStart): it never fails, and a MySQL that does not
// answer leaves it to the guard's rounds.
func (d *Driver) holdAtStart() {
	if d.pins == nil {
		return
	}
	h, err := d.host()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), holdStartTimeout)
	defer cancel()
	d.promoteMu.Lock()
	defer d.promoteMu.Unlock()
	d.guardHold(ctx, h)
}

// guardHold is the hold part of a guard round (rule 4), at agent start
// and in every round; the caller holds promoteMu. On a replica pin it
// writes the hold record the agent finds (foundHold); on a master pin a
// hold record is removed; on a quarantined or unassigned pin both
// records are left as they are.
func (d *Driver) guardHold(ctx context.Context, h Host) {
	if d.pins == nil {
		return
	}
	role, err := d.pins.roleErr()
	if err != nil {
		return
	}
	d.holdPendingWrite(ctx, h, role)
	switch role {
	case roleMaster:
		if _, held, err := d.pins.ReadHold(); held || err != nil {
			if err := d.pins.ClearHold(); err != nil {
				d.errorLimited("hold record on a master pin could not be removed; retried next round", "err", err)
				return
			}
			d.log("hold record removed: this server is pinned master", "file", d.pins.path(HoldFile))
		}
	case roleReplica:
		d.foundHold(ctx, h)
	}
}

// foundHold is rule 4 on a replica pin (R115/B3, R117/R3), in a fixed
// order, so that a mysql.promote (which does not hold promoteMu) crossing
// it never gets a hold record it did not have before it began:
//
//  1. a promote request pending: nothing; else n is promoteRequestsSeen;
//  2. the hold record and the promote record from file: a hold record on
//     file, none to hold for, or either unreadable: done, MySQL not asked;
//  3. both flags from MySQL: not both ON, or no answer: done (a server
//     that can be written to is the promote's to finish);
//  4. the write only while no request is pending and none was added
//     since 1, through WriteFoundHold, which writes only over the same
//     promote record and with no hold record on file.
//
// Whatever replication does (running, connecting, stopped, no channel)
// does not count.
func (d *Driver) foundHold(ctx context.Context, h Host) {
	if d.PromoteRequestPending() {
		return
	}
	n := d.promoteRequestsSeen()
	_, held, err := d.pins.ReadHold()
	if err != nil {
		// Read as held by everything that asks (replicaStartOffWanted):
		// never replaced blindly.
		d.errorLimited("hold record cannot be read; it is left as it is", "file", d.pins.path(HoldFile), "err", err)
		return
	}
	if held {
		return
	}
	m, ok, err := d.pins.ReadPromoting()
	if err != nil {
		d.errorLimited("promote record cannot be read; no hold record is written", "file", d.pins.path(PromotingFile), "err", err)
		return
	}
	if !ok {
		return
	}
	guardRaceHook("found-read")
	db, err := h.Open(ctx)
	if err != nil {
		return
	}
	defer db.Close()
	ro, sro, err := replicaStartDB.flags(ctx, db)
	if err != nil || !NoWrites(ro, sro) {
		return
	}
	guardRaceHook("before-hold")
	if d.PromoteRequestPending() || d.promoteRequestsSeen() != n {
		return
	}
	written, err := d.pins.WriteFoundHold(m, d.now())
	if err != nil {
		d.errorLimited("hold record could not be written; retried next round", "err", err)
		return
	}
	if written {
		d.warn("replication of this replica is held: it holds a promote record and is locked read-only",
			"old_source", m.OldSource, "promote_record_at", m.At)
	}
}
