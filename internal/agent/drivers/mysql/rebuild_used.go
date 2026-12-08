package mysql

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// RebuildUsedFile holds the id of the approval a protected command
// already passed under; a file of its own: approve may be writing the
// approval file.
const RebuildUsedFile = "rebuild-approval-used"

const (
	// usedMarkRefusal refuses a protected command whose approval cannot be
	// marked used: an approval the agent could not mark would outlive a
	// restart of the agent.
	//
	// P200 (not in the spec)
	usedMarkRefusal = "server ini dikarantina (quarantined); perintah %s ditolak karena persetujuan root tidak bisa dicatat sebagai sudah dipakai: %v. " +
		"Perbaiki folder pin agent di server ini (disk atau izin), lalu ulangi dari panel; " +
		"bila panel menampilkan kode persetujuan, jalankan di server ini perintah approve dengan kode itu."
	// usedAtStartInvalid is why an approval the drop at start could not
	// remove does not hold (the agent's words beside InvalidFile).
	//
	// P201 (not in the spec)
	usedAtStartInvalid = "persetujuan ini dianggap sudah dipakai karena agent tidak bisa menghapusnya saat dimulai; " +
		"root perlu memberi persetujuan baru di server ini dengan kode yang ditampilkan panel"
	// approvalChangedRefusal refuses a protected command whose approval
	// was replaced or ended between the gate's check and its used mark.
	//
	// P202 (not in the spec)
	approvalChangedRefusal = "server ini dikarantina (quarantined); perintah %s ditolak karena persetujuan root di server ini berubah atau berakhir selagi perintah itu diperiksa. " +
		"Ulangi dari panel; bila panel menampilkan kode persetujuan, jalankan di server ini perintah approve dengan kode itu."
)

// MarkRebuildApprovalUsed writes id once (synced); a second call with
// the same id writes nothing.
func (p *Pins) MarkRebuildApprovalUsed(id string) error {
	if cur, ok, err := p.ReadRebuildApprovalUsed(); err == nil && ok && cur == id {
		return nil
	}
	// A mark that cannot be read is replaced (the write fails when it
	// cannot be).
	return writePin(p.path(RebuildUsedFile), id)
}

// ReadRebuildApprovalUsed reads the used mark; ok is false when there is
// none.
func (p *Pins) ReadRebuildApprovalUsed() (id string, ok bool, err error) {
	content, ok, err := readTrustedFile(p.path(RebuildUsedFile), maxPinSize)
	if err != nil || !ok {
		return "", false, err
	}
	return strings.TrimSpace(content), true, nil
}

// dropUsedApprovalAtStart removes the approval whose id equals the
// used mark, with its request and the mark; a mark without a matching
// approval is removed alone. A mark or an approval that cannot be read
// removes the approval too.
//
// It runs when the agent starts (now), before any request is read: an
// agent's jobs do not outlive the agent (jobs.Runner keeps them in
// memory), so the attempt that used the approval has ended. An approval no
// protected command passed under yet stays, whatever the role.
//
// When the removal fails, the approval it was for never holds in this
// process (usedAtStart): by its id when the mark or the approval could be
// read, else every approval given at or before now.
func (p *Pins) dropUsedApprovalAtStart(now time.Time) (dropped bool, err error) {
	used, ok, markErr := p.ReadRebuildApprovalUsed()
	if markErr == nil && !ok {
		return false, nil
	}
	a, has, readErr := p.ReadRebuildApproval()
	if markErr == nil && readErr == nil && (!has || idOfApproval(a) != used) {
		return false, removeFile(p.path(RebuildUsedFile))
	}
	// The approval is the used one, or which one was used cannot be told:
	// none stays.
	if err := p.ClearRebuild(); err != nil {
		var ids []string
		if markErr == nil {
			ids = append(ids, used)
		}
		if readErr == nil && has {
			ids = append(ids, idOfApproval(a))
		}
		p.mu.Lock()
		p.usedStuckIDs = ids
		if len(ids) == 0 {
			p.usedStuckBefore = now
		}
		p.mu.Unlock()
		return false, err
	}
	return true, nil
}

// usedAtStart reports whether a is an approval the drop at start could
// not remove (dropUsedApprovalAtStart).
func (p *Pins) usedAtStart(a RebuildApproval) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if slices.Contains(p.usedStuckIDs, idOfApproval(a)) {
		return true
	}
	return !p.usedStuckBefore.IsZero() && !a.Approved.After(p.usedStuckBefore)
}

// errUsedAtStart is why an approval usedAtStart does not hold.
var errUsedAtStart = invalid(InvalidFile, errors.New(usedAtStartInvalid))

// markApprovalUsed records that cmd passed strict mode under a: the
// first time for a writes its id to RebuildUsedFile. cmd is refused when
// the approval on file is no longer a (replaced or ended while the gate
// checked it, so the mark never names an older approval than the one
// used), or the mark cannot be written.
func (d *Driver) markApprovalUsed(cmd string, a RebuildApproval) error {
	d.approvalMu.Lock()
	defer d.approvalMu.Unlock()
	cur, ok, err := d.pins.ReadRebuildApproval()
	if err == nil && (!ok || idOfApproval(cur) != idOfApproval(a)) {
		d.warn("protected command refused: the rebuild approval changed while it was checked", "cmd", cmd)
		return fmt.Errorf(approvalChangedRefusal, cmd)
	}
	if err == nil {
		err = d.pins.MarkRebuildApprovalUsed(idOfApproval(a))
	}
	if err != nil {
		if d.Logger != nil {
			d.Logger.Error("protected command refused: the rebuild approval cannot be marked used", "cmd", cmd, "err", err)
		}
		return fmt.Errorf(usedMarkRefusal, cmd, err)
	}
	return nil
}

// dropUsedApprovalAtStart is Pins.dropUsedApprovalAtStart, logged; called
// by Register.
func (d *Driver) dropUsedApprovalAtStart() {
	if d.pins == nil {
		return
	}
	d.approvalMu.Lock()
	dropped, err := d.pins.dropUsedApprovalAtStart(d.now())
	d.approvalMu.Unlock()
	switch {
	case err != nil:
		if d.Logger != nil {
			d.Logger.Error("used rebuild approval not removed at start; it is refused until the agent starts again", "err", err)
		}
	case dropped:
		d.log("rebuild approval removed at start: a protected command already passed under it")
	}
}

// clearRebuildIfSame ends root's approval, its request and the used mark
// (ClearRebuild) only while the approval on file is id; ended is false
// when another approval, or none, is on file. The caller checks the role.
func (d *Driver) clearRebuildIfSame(id string) (ended bool, err error) {
	d.approvalMu.Lock()
	defer d.approvalMu.Unlock()
	a, ok, err := d.pins.ReadRebuildApproval()
	if err != nil || !ok || idOfApproval(a) != id {
		return false, nil
	}
	if err := d.pins.ClearRebuild(); err != nil {
		return false, err
	}
	return true, nil
}
