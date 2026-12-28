package mysql

import (
	"fmt"
	"regexp"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The two records beside the pins that tell an old master restored from a
// copy taken before its promotion from one root opened on purpose. A
// restored copy has neither; an opened server has the release. Both are
// written like a pin file (writePin: atomic, directory synced).
//
// Writers put the release on disk before the role it releases, and a reader
// reads the role before the records (health.go), so a report that shows the
// released role also shows the release.
const (
	// QuarantinePromotionFile names the promotion (the panel's id, sent in
	// mysql.quarantine) of the last quarantine this agent took. No role
	// change removes it: only a later quarantine replaces it.
	QuarantinePromotionFile = "quarantine-promotion"
	// RootReleaseFile stands after root opened the server by a local command
	// (set-role other than quarantined, unlock-master). It holds the
	// promotion then known, or proto.RootReleaseUnknown. A quarantine taken
	// later, by the panel or by root, removes it.
	RootReleaseFile = "root-release"
)

// promotionIDRe is a promotion id as the panel makes it.
var promotionIDRe = regexp.MustCompile(`^[0-9a-z-]{1,64}$`)

// readRecord reads one of the two records: "" when absent. A file that
// cannot be trusted or does not hold an id is an error, never "absent".
func (p *Pins) readRecord(name string) (string, error) {
	v, ok, err := readPinFile(p.path(name))
	if err != nil || !ok {
		return "", err
	}
	if !promotionIDRe.MatchString(v) {
		return "", fmt.Errorf("%s does not hold a promotion id", p.path(name))
	}
	return v, nil
}

// QuarantineRecords is what the health reports say of the two records
// (proto.HealthSnapshot.QuarantineRecords and the two fields beside it).
func (p *Pins) QuarantineRecords() (state, known, released string) {
	if p == nil {
		return "", "", ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	known, kerr := p.readRecord(QuarantinePromotionFile)
	released, rerr := p.readRecord(RootReleaseFile)
	if kerr != nil || rerr != nil {
		return proto.QuarantineRecordsUnreadable, "", ""
	}
	return proto.QuarantineRecordsOK, known, released
}

// RecordQuarantine records that the quarantine of promotion id ("" from a
// panel that sends none) was taken, and takes back a release recorded
// before it.
func (p *Pins) RecordQuarantine(id string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if id != "" {
		if !promotionIDRe.MatchString(id) {
			return fmt.Errorf("invalid promotion id %q", id)
		}
		if err := writePin(p.path(QuarantinePromotionFile), id); err != nil {
			return err
		}
	}
	return removeFile(p.path(RootReleaseFile))
}

// RecordRootRelease records that root is about to open this server.
func (p *Pins) RecordRootRelease() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.recordRootReleaseLocked()
}

func (p *Pins) recordRootReleaseLocked() error {
	id, err := p.readRecord(QuarantinePromotionFile)
	if err != nil || id == "" {
		id = proto.RootReleaseUnknown
	}
	return writePin(p.path(RootReleaseFile), id)
}

// textAutomaticRefused is P801: the panel's own re-send refused because
// this agent cannot prove the server is back as it was before the
// promotion; why.
const textAutomaticRefused = "karantina otomatis ditolak karena agent tidak bisa memastikan server ini kembali ke keadaan " +
	"sebelum promote: %s"

// allowAutomaticQuarantine is the agent's own check of a quarantine the
// panel sends by itself (proto.QuarantineParams.Automatic): only a server
// pinned master, with no release on record and no knowledge of that
// promotion. Anything unreadable refuses.
func (p *Pins) allowAutomaticQuarantine(id string) error {
	refuse := func(why string) error {
		return &commands.ParamError{Msg: fmt.Sprintf(textAutomaticRefused, why)}
	}
	role, err := p.roleErr()
	if err != nil {
		return refuse("pin peran tidak bisa dibaca")
	}
	if role != roleMaster {
		return refuse("peran yang dipin bukan master")
	}
	state, known, released := p.QuarantineRecords()
	switch {
	case state != proto.QuarantineRecordsOK:
		return refuse("catatan karantina di server ini tidak bisa dibaca")
	case released != "":
		return refuse("ada catatan bahwa root membuka server ini")
	case id == "" || known == id:
		return refuse("agent masih mengenal promote itu")
	}
	return nil
}
