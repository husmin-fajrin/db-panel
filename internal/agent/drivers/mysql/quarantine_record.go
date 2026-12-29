package mysql

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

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

// releaseSlack covers the whole seconds the two sides of an age comparison
// are kept in (allowAutomaticQuarantine).
const releaseSlack = 5

// readRecord reads one of the two records: "" when absent. The release is
// "<id>@<Unix seconds>", at 0 when it names no time. A file that cannot be
// trusted or does not hold this is an error, never "absent".
func (p *Pins) readRecord(name string) (id string, at int64, err error) {
	v, ok, err := readPinFile(p.path(name))
	if err != nil || !ok {
		return "", 0, err
	}
	id, when, timed := strings.Cut(v, "@")
	if timed && name == RootReleaseFile {
		at, err = strconv.ParseInt(when, 10, 64)
	} else if timed {
		id = v
	}
	if err != nil || !promotionIDRe.MatchString(id) {
		return "", 0, fmt.Errorf("%s does not hold a promotion id", p.path(name))
	}
	return id, at, nil
}

// QuarantineRecords is what the health reports say of the two records
// (proto.HealthSnapshot.QuarantineRecords and the two fields beside it).
func (p *Pins) QuarantineRecords() (state, known, released string, releasedAt int64) {
	if p == nil {
		return "", "", "", 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	known, _, kerr := p.readRecord(QuarantinePromotionFile)
	released, releasedAt, rerr := p.readRecord(RootReleaseFile)
	if kerr != nil || rerr != nil {
		return proto.QuarantineRecordsUnreadable, "", "", 0
	}
	return proto.QuarantineRecordsOK, known, released, releasedAt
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
	id, _, err := p.readRecord(QuarantinePromotionFile)
	if err != nil || id == "" {
		id = proto.RootReleaseUnknown
	}
	return writePin(p.path(RootReleaseFile), fmt.Sprintf("%s@%d", id, time.Now().Unix()))
}

// textPendingRefused is P850: a pending quarantine refused over a release.
// The panel shows at most 300 characters of it, so it stays short.
const textPendingRefused = "karantina ditolak: root membuka server ini atau mengubah perannya sesudah promote itu, " +
	"dan pengiriman ini bukan atas tombol operator; server tidak diubah. " + textPendingRefusedExit

// textPendingRefusedAhead is P949: the same over a release dated after this
// server's clock, whose age cannot be told.
const textPendingRefusedAhead = "karantina ditolak: waktu pelepasan oleh root yang tercatat lebih baru daripada jam " +
	"server ini, jadi umurnya tidak diketahui; server tidak diubah. " + textPendingRefusedExit

// textPendingRefusedExit ends both: what locks the server when that is wanted.
const textPendingRefusedExit = "Bila harus dikunci, jalankan di sini: sudo dbpanel agent set-role quarantined, lalu " +
	"sudo dbpanel agent set-source <host:port master baru>"

// allowPendingQuarantine refuses a pending quarantine the operator did not
// ask for (proto.QuarantineParams.HoldReleaseSec) when root released this
// server within the last within seconds: taking it would lock a server
// opened on purpose and erase the record of that. Anything unreadable or of
// unknown time refuses nothing.
func (p *Pins) allowPendingQuarantine(within int64) error {
	if within <= 0 {
		return nil
	}
	state, _, released, at := p.QuarantineRecords()
	if now := time.Now().Unix(); state == proto.QuarantineRecordsOK && released != "" && at != 0 && now-at < within {
		if at > now {
			return &commands.ParamError{Msg: textPendingRefusedAhead}
		}
		return &commands.ParamError{Msg: textPendingRefused}
	}
	return nil
}

// textAutomaticRefused is P801: the panel's own re-send refused because
// this agent cannot prove the server is back as it was before the
// promotion; why.
const textAutomaticRefused = "karantina otomatis ditolak karena agent tidak bisa memastikan server ini kembali ke keadaan " +
	"sebelum promote: %s"

// allowAutomaticQuarantine is the agent's own check of a quarantine the
// panel sends by itself (proto.QuarantineParams.Automatic): only a server
// pinned master, with no release on record since the promotion began (ago
// seconds before now; 0 unknown) and no knowledge of that promotion.
// Anything unreadable refuses.
func (p *Pins) allowAutomaticQuarantine(id string, ago int64) error {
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
	state, known, released, at := p.QuarantineRecords()
	switch {
	case state != proto.QuarantineRecordsOK:
		return refuse("catatan karantina di server ini tidak bisa dibaca")
	case released != "" && (released == id || at == 0 || ago <= 0 || time.Now().Unix()-at <= ago+releaseSlack):
		return refuse("ada catatan bahwa root membuka server ini")
	case id == "" || known == id:
		return refuse("agent masih mengenal promote itu")
	}
	return nil
}
