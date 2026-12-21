package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
)

// The note of a leftover -u marker (ruling R278).
//
// A -u marker with no lock file, found on a read-only M, may be the trace of
// a candidate that opened writes: an honest panel always sends
// lockForPromote first, but a faked one can promote the candidate named by a
// marker M kept (or root SQL left). The guard replaces such a marker with
// dbp-nobody, and without more nothing would remember that the candidate may
// be the master by then: "Buka kunci master" would open M beside it.
//
// So before dbp-nobody is written for such a marker on a read-only M, the
// agent records the marker's server_uuid in LeftoverNoteFile (synced, in the
// pin directory). While the note stands every path that can make M writable
// refuses with P462, also after dbp-nobody landed. The only exit is root's
// unlock-master on its no-lock-file path (P404 with that server_uuid, then
// the question), which removes the note after the opening succeeded.
//
// An unreadable note counts as present. The note is read and written under
// Pins.mu; the guard writes it under the lock file's flock.

// LeftoverNoteFile is the note's name in the pin directory.
const LeftoverNoteFile = "leftover-candidate"

// noteUUIDRe is what the note holds: the marker's server_uuid, 32 hex.
var noteUUIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// textNoteUnknownUUID stands where P462 names the server_uuid and the note
// cannot be read.
const textNoteUnknownUUID = "tidak diketahui"

// textLeftoverNoteFmt is P462 (ruling R278); both %s are the noted
// server_uuid.
const textLeftoverNoteFmt = "master ini terkunci dengan tanda kunci promote untuk kandidat dengan server_uuid %s, tetapi tanpa berkas kunci di server ini, jadi kandidat itu mungkin sudah membuka tulis; panel tidak boleh membuka master ini. Bila server dengan server_uuid %s bisa ditulis, server itu kini master: jangan buka server ini. Bila Anda sudah memastikan server itu tidak bisa ditulis, jalankan di server ini sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu"

// LeftoverNoteText is P462 for the noted server_uuid ("" when the note
// cannot be read).
func LeftoverNoteText(uuid string) string {
	if uuid == "" {
		uuid = textNoteUnknownUUID
	}
	return fmt.Sprintf(textLeftoverNoteFmt, uuid, uuid)
}

// LeftoverNote reads the note: stands is true when it exists or cannot be
// read (never "none" for evidence that cannot be read), uuid is the noted
// server_uuid, "" when it cannot be read.
func (p *Pins) LeftoverNote() (uuid string, stands bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	content, ok, err := readTrustedFile(p.path(LeftoverNoteFile), 64)
	if err != nil {
		return "", true
	}
	if !ok {
		return "", false
	}
	if !noteUUIDRe.MatchString(content) {
		return "", true
	}
	return content, true
}

// writeLeftoverNote writes the note (atomic and synced, with the directory)
// unless it already names uuid.
func (p *Pins) writeLeftoverNote(uuid string) error {
	if !noteUUIDRe.MatchString(uuid) {
		return fmt.Errorf("server_uuid %q tidak valid untuk catatan kandidat", uuid)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if cur, ok, err := readTrustedFile(p.path(LeftoverNoteFile), 64); err == nil && ok && cur == uuid {
		return nil
	}
	// A directory or anything else in the way is not replaced by rename.
	return writePin(p.path(LeftoverNoteFile), uuid)
}

// ClearLeftoverNote removes the note; none is not an error. Only root's
// unlock-master calls it, after the opening succeeded.
func (p *Pins) ClearLeftoverNote() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := removeFile(p.path(LeftoverNoteFile)); err != nil {
		return err
	}
	return syncDirFn(p.dir)
}

// refuseUnderNote is P462 for a path that can make M writable: nil when no
// note stands. It never reads MySQL.
func (d *Driver) refuseUnderNote() error {
	if d.pins == nil {
		return nil
	}
	uuid, stands := d.pins.LeftoverNote()
	if !stands {
		return nil
	}
	return &commands.ParamError{Msg: LeftoverNoteText(uuid)}
}

// noteLeftoverCandidate runs before dbp-nobody replaces a leftover -u marker
// (the caller holds the lock file's flock): on a pinned master that reads
// read-only, or whose flags cannot be read, the marker's server_uuid is
// recorded first. A writable M gets no note, and neither does a server that
// is not pinned master (no path of it opens a locked master). An error means
// dbp-nobody must not be written.
func (d *Driver) noteLeftoverCandidate(ctx context.Context, db *sql.DB) error {
	if d.pins == nil || d.pins.Role() != roleMaster {
		return nil
	}
	rctx, cancel := context.WithTimeout(ctx, markerStartTimeBudget)
	m, err := readOwnMarkerFn(rctx, db)
	cancel()
	if _, none := err.(errNoReplAccount); none {
		return nil
	}
	if err != nil {
		return fmt.Errorf("tanda kunci promote tidak terbaca untuk dicatat: %w", err)
	}
	if m.Kind != markerLock || !m.Lease {
		return nil
	}
	var ro, sro bool
	fctx, cancel := context.WithTimeout(ctx, markerStartTimeBudget)
	defer cancel()
	if err := db.QueryRowContext(fctx, "SELECT @@global.read_only, @@global.super_read_only").Scan(&ro, &sro); err == nil && !ro && !sro {
		return nil
	}
	// Read-only, or the flags cannot be read (counts as read-only).
	if err := d.pins.writeLeftoverNote(m.UUID); err != nil {
		return fmt.Errorf("catatan kandidat tidak bisa ditulis: %w", err)
	}
	d.warn("leftover promote lock marker on a read-only master: candidate noted", "candidate_uuid", m.UUID)
	return nil
}
