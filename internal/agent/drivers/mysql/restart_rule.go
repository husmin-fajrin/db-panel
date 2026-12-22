package mysql

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"
)

// Rule R (ruling R284 section 2): whether mysql.restart is covered by the
// release rule on a server that may hold, or be beside, a candidate that has
// opened. It replaces the leftover-marker check of R282 N-2.

// The causes of a covered restart, in the order P432's words are chosen
// after the role causes (ruling R284 section 5).
const (
	restartCauseNone = iota
	restartCauseRole
	restartCauseNote
	restartCauseArmedUnread
	restartCauseLockFile
	restartCauseU
	restartCauseArmed
)

// P432's second %s per cause (ruling R284 section 5): the master form and
// the form of an unassigned (or other non-replica) server.
const (
	textReleaseWordsNotedFormer       = "bekas master yang memegang catatan bahwa kandidat promote mungkin sudah membuka tulis"
	textReleaseWordsArmedUnread       = "master yang daftar tanda kunci promote-nya di direktori agent tidak bisa dibaca"
	textReleaseWordsArmedUnreadFormer = "bekas master yang daftar tanda kunci promote-nya di direktori agent tidak bisa dibaca"
	textReleaseWordsLockFile          = "master yang sedang dikunci untuk promote"
	textReleaseWordsU                 = "master yang memegang tanda kunci kandidat promote tanpa berkas kunci"
	textReleaseWordsArmed             = "master yang tanda kunci kandidat promote-nya belum dipastikan sudah diganti"
	textReleaseWordsArmedFormer       = "bekas master yang tanda kunci kandidat promote-nya belum dipastikan sudah diganti"
)

// P431's last clause per cause (ruling R284 section 5; replaces
// textLoadLockedWhyMaster).
const (
	textLoadLockedWhyNote        = "karena server ini memegang catatan bahwa kandidat promote mungkin sudah membuka tulis"
	textLoadLockedWhyArmed       = "karena tanda kunci kandidat promote di server ini belum dipastikan sudah diganti"
	textLoadLockedWhyArmedUnread = "karena daftar tanda kunci promote di direktori agent tidak bisa dibaca"
	textLoadLockedWhyLockFile    = "karena server ini sedang dikunci untuk promote"
	textLoadLockedWhyU           = "karena server ini memegang tanda kunci kandidat promote tanpa berkas kunci"
	textLoadLockedWhyMarker      = "karena tanda kunci promote server ini tidak bisa dibaca"
)

// releaseScope is what the release rule decided for a command.
type releaseScope struct {
	role, words string
	applies     bool
	// cause is the restartCause that decided; why is P431's clause.
	cause int
	why   string
	// candidate: the server is covered because of the note, an armed entry
	// or a lock file (P472 replaces the unread exit); uuids are the
	// server_uuids known for P472.
	candidate bool
	uuids     []string
	// refresh are the armed nonces whose armedAt is rewritten to MySQL's new
	// start time after a restart that was not covered (ruling R284 1.5).
	refresh []string
}

// whyFor is P431's clause for cause (the replica clause for a role cause).
func whyFor(cause int, markerUnread bool) string {
	switch cause {
	case restartCauseNote:
		return textLoadLockedWhyNote
	case restartCauseArmedUnread:
		return textLoadLockedWhyArmedUnread
	case restartCauseLockFile:
		return textLoadLockedWhyLockFile
	case restartCauseU:
		return textLoadLockedWhyU
	case restartCauseArmed:
		if markerUnread {
			return textLoadLockedWhyMarker
		}
		return textLoadLockedWhyArmed
	}
	return textLoadLockedWhyReplica
}

// evidenceUUIDs are the server_uuids the note and the armed record name, in
// that order, each once.
func evidenceUUIDs(n LeftoverNote, a Armed, extra ...string) []string {
	var out []string
	add := func(u string) {
		if u != "" && !slices.Contains(out, u) {
			out = append(out, u)
		}
	}
	for _, u := range n.UUIDs {
		add(u)
	}
	for _, e := range a.Entries {
		add(e.UUID)
	}
	for _, u := range extra {
		add(markerUUID(u)) // lower case, as the files hold them
	}
	return out
}

// restartScope is Rule R for mysql.restart, called with muatBukaMu held.
func (d *Driver) restartScope(ctx context.Context, h Host) releaseScope {
	// Step 1: armed first, then the note, in one Pins.mu hold.
	a, _, n, noted := d.pins.ReadCandidateEvidence()
	role, rerr := d.pins.roleErr()
	armedAny := a.Err != nil || len(a.Entries) > 0
	evidence := noted || armedAny
	sc := releaseScope{role: role, uuids: evidenceUUIDs(n, a), candidate: evidence}
	cover := func(cause int, words string) releaseScope {
		sc.cause, sc.words, sc.applies = cause, words, true
		sc.why = whyFor(cause, false)
		return sc
	}
	// Step 2: role causes first (as today), then the note, then armed.
	switch {
	case rerr != nil:
		sc.role = roleUnassigned
		return cover(restartCauseRole, textReleaseWordsMaybe)
	case role == roleReplica:
		return cover(restartCauseRole, textReleaseWordsReplica)
	case role == roleQuarantined:
		return cover(restartCauseRole, textReleaseWordsQuarantined)
	case role == roleUnassigned || role == "":
		ev := ReadReplicaEvidence(ctx, h, d.pins)
		switch {
		case evidenceRefusal(ev) == nil:
		case ev.Kind == EvidenceUnreadable:
			return cover(restartCauseRole, textReleaseWordsMaybe)
		default:
			return cover(restartCauseRole, textReleaseWordsFormer)
		}
	}
	master := role == roleMaster
	switch {
	case noted && master:
		return cover(restartCauseNote, textReleaseWordsNoted)
	case noted:
		return cover(restartCauseNote, textReleaseWordsNotedFormer)
	case a.Err != nil && master:
		return cover(restartCauseArmedUnread, textReleaseWordsArmedUnread)
	case a.Err != nil:
		return cover(restartCauseArmedUnread, textReleaseWordsArmedUnreadFormer)
	case armedAny && !master:
		return cover(restartCauseArmed, textReleaseWordsArmedFormer)
	case !master:
		// Unassigned without evidence and no files: as today.
		return sc
	case !armedAny:
		// Step 3: a master with no files; the tripwire only ever covers.
		if d.restartTripwire(ctx, h) {
			sc.candidate = true
			return cover(restartCauseU, textReleaseWordsU)
		}
		return sc
	}
	// Step 4: D-SQL, a master with armed entries.
	return d.restartDSQL(ctx, h, sc, cover)
}

// restartTripwire is Rule R's step 3 on a master with no armed entry and no
// note: a -u read whole with no lock file of its nonce, on a master that
// reads read-only or whose flags cannot be read, covers. Any failure (MySQL,
// a read, a busy flock) adds nothing.
func (d *Driver) restartTripwire(ctx context.Context, h Host) bool {
	db, err := openAdmin(ctx, h)
	if err != nil {
		return false
	}
	defer db.Close()
	unlock, ok, ferr := d.pins.tryFlockLock()
	if ferr != nil || !ok {
		return false
	}
	defer unlock()
	us, whole := readUMarkers(ctx, db)
	if !whole || len(us) == 0 {
		return false
	}
	l, locked, lerr := d.pins.ReadLock()
	if lerr != nil {
		return false
	}
	left := false
	for _, u := range us {
		if !locked || l.Nonce != u.Nonce {
			left = true
		}
	}
	if !left {
		return false
	}
	ro, err := readFlagsRO(ctx, db)
	return err != nil || ro
}

// readUMarkers reads the marker whole: the -u markers among its rows, and
// whether it was read whole (no account counts as whole, with none).
func readUMarkers(ctx context.Context, db *sql.DB) (us []promoteMarker, whole bool) {
	rctx, cancel := context.WithTimeout(ctx, markerStartTimeBudget)
	m, err := readOwnMarkerFn(rctx, db)
	cancel()
	return uMarkersOf(m, err)
}

// uMarkersOf is readUMarkers for a marker read as m and err.
func uMarkersOf(m promoteMarker, err error) (us []promoteMarker, whole bool) {
	if _, none := err.(errNoReplAccount); none {
		return nil, true
	}
	shape, isShape := errors.AsType[*errMarkerShape](err)
	switch {
	case err == nil:
		if m.Kind == markerLock && m.Lease {
			us = []promoteMarker{m}
		}
		return us, true
	case isShape && shape.whole:
		return shape.leaseMarkers(), true
	}
	return nil, false
}

// restartDSQL is Rule R's step 4 (D-SQL) on a master with armed entries: not
// covered only when everything is read and shows no candidate can have
// opened; covered otherwise. The flock is tried, never waited for, and
// released before lockCore.
func (d *Driver) restartDSQL(ctx context.Context, h Host, sc releaseScope, cover func(int, string) releaseScope) releaseScope {
	armedCover := func(markerUnread bool) releaseScope {
		r := cover(restartCauseArmed, textReleaseWordsArmed)
		r.why = whyFor(restartCauseArmed, markerUnread)
		return r
	}
	unlock, ok, ferr := d.pins.tryFlockLock()
	if ferr != nil || !ok {
		return armedCover(false)
	}
	defer unlock()
	l, locked, lerr := d.pins.ReadLock()
	db, err := openAdmin(ctx, h)
	if err != nil {
		return armedCover(false)
	}
	defer db.Close()
	us, whole := readUMarkers(ctx, db)
	ro, flagsErr := readFlagsRO(ctx, db)
	boot, bootErr := readBootDBFn(ctx, db)
	// Again after the marker read: a note written with dbp-nobody since is
	// seen here.
	a, _, n, noted := d.pins.ReadCandidateEvidence()
	if lerr == nil && locked {
		sc.uuids = evidenceUUIDs(n, a, l.CandidateUUID)
	} else {
		sc.uuids = evidenceUUIDs(n, a)
	}
	switch {
	case noted:
		return cover(restartCauseNote, textReleaseWordsNoted)
	case a.Err != nil:
		return cover(restartCauseArmedUnread, textReleaseWordsArmedUnread)
	case lerr != nil || (locked && (l.OpenDone.IsZero() || l.Candidate == CLILockCandidate)):
		return cover(restartCauseLockFile, textReleaseWordsLockFile)
	}
	if !whole {
		return armedCover(true)
	}
	// A -u without its lock file is named before the armed entry.
	uLeft := func() bool {
		for _, u := range us {
			if !locked || l.Nonce != u.Nonce {
				return true
			}
		}
		return false
	}
	covered := func() releaseScope {
		if uLeft() {
			return cover(restartCauseU, textReleaseWordsU)
		}
		return armedCover(false)
	}
	if flagsErr != nil || bootErr != nil || ro {
		return covered()
	}
	var open []string
	for _, e := range a.Entries {
		if locked && l.Nonce == e.Nonce {
			// Lock file K stands with OpenDone (checked above).
			continue
		}
		if bootAfterArmed(boot, e) {
			return covered()
		}
		open = append(open, e.Nonce)
	}
	for _, u := range us {
		if (!locked || l.Nonce != u.Nonce) && !slices.Contains(open, u.Nonce) {
			return cover(restartCauseU, textReleaseWordsU)
		}
	}
	// Not covered: M is writable, not started since any arming, with no
	// note and no lock file but one that opened.
	sc.refresh = open
	return sc
}

// refreshArmedAfterRestart is ruling R284 1.5: after the agent's own restart
// of a master Rule R did not cover, armedAt of nonces is rewritten to MySQL's
// new start time, under the flock (tried). A failure is only logged: the
// guard then notes and locks.
func (d *Driver) refreshArmedAfterRestart(ctx context.Context, h Host, nonces []string) {
	if len(nonces) == 0 || d.pins == nil {
		return
	}
	unlock, ok, err := d.pins.tryFlockLock()
	if err != nil || !ok {
		d.warn("promote armed entries not refreshed after the restart: lock file flock busy", "err", err)
		return
	}
	defer unlock()
	db, err := openAdmin(ctx, h)
	if err != nil {
		d.warn("promote armed entries not refreshed after the restart", "err", err)
		return
	}
	defer db.Close()
	boot, err := readBootDBFn(ctx, db)
	if err != nil {
		d.warn("promote armed entries not refreshed after the restart", "err", err)
		return
	}
	for _, n := range nonces {
		if err := d.pins.refreshArmedAt(n, time.Unix(boot, 0)); err != nil {
			d.warn("promote armed entry not refreshed after the restart", "nonce", n, "err", err)
		}
	}
}
