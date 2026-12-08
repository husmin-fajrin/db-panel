package mysql

import (
	"fmt"
	"strings"
)

// RebuildUsedFile holds the id of the approval a protected command
// already passed under; a file of its own: approve may be writing the
// approval file.
const RebuildUsedFile = "rebuild-approval-used"

// usedMarkRefusal refuses a protected command whose approval cannot be
// marked used: an approval the agent could not mark would outlive a
// restart of the agent.
//
// P195 (not in the spec)
const usedMarkRefusal = "server ini dikarantina (quarantined); perintah %s ditolak karena persetujuan root tidak bisa dicatat sebagai sudah dipakai: %v"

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
// approval is removed alone. A mark that cannot be read removes the
// approval too.
//
// It runs when the agent starts, before any request is read: an agent's
// jobs do not outlive the agent (jobs.Runner keeps them in memory), so
// the attempt that used the approval has ended. An approval no protected
// command passed under yet stays, whatever the role.
func (p *Pins) dropUsedApprovalAtStart() (dropped bool, err error) {
	used, ok, err := p.ReadRebuildApprovalUsed()
	if err != nil {
		// Which approval was used cannot be told: none stays.
		return true, p.ClearRebuild()
	}
	if !ok {
		return false, nil
	}
	a, has, err := p.ReadRebuildApproval()
	if err != nil {
		return false, err
	}
	if has && idOfApproval(a) == used {
		return true, p.ClearRebuild()
	}
	return false, removeFile(p.path(RebuildUsedFile))
}

// markApprovalUsed records that cmd passed strict mode under a: the
// first time for a writes its id to RebuildUsedFile. A mark that cannot
// be written refuses cmd.
func (d *Driver) markApprovalUsed(cmd string, a RebuildApproval) error {
	d.approvalMu.Lock()
	err := d.pins.MarkRebuildApprovalUsed(idOfApproval(a))
	d.approvalMu.Unlock()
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
	dropped, err := d.pins.dropUsedApprovalAtStart()
	d.approvalMu.Unlock()
	switch {
	case err != nil:
		if d.Logger != nil {
			d.Logger.Error("used rebuild approval not removed at start", "err", err)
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
