package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
)

// The note of a leftover -u marker (rulings R278, R280).
//
// A -u marker with no lock file, found on a read-only M, may be the trace of
// a candidate that opened writes: an honest panel always sends
// lockForPromote first, but a faked one can promote the candidate named by a
// marker M kept (or root SQL left). dbp-nobody replaces such a marker, and
// without more nothing would remember that the candidate may be the master
// by then: "Buka kunci master" would open M beside it, and a new promote lock
// would let a second candidate open beside it.
//
// So before dbp-nobody is written for such a marker on a read-only M (and
// after it, when M reads read-only only then), the agent adds the marker's
// server_uuid to LeftoverNoteFile (synced, in the pin directory). The note is
// a list, one server_uuid per line, only ever added to: a second candidate
// never replaces the first. While it stands every path that can make M
// writable refuses (P462 on a master, P466 elsewhere) and no new promote
// lock is taken (P465). Only root's unlock-master (after naming the servers
// and asking) and the end of a rebuild remove it.
//
// A note that cannot be read whole counts as present, and its readable
// entries are kept: it is never added to or rewritten then. The note is read
// and written under Pins.mu; its writers hold the lock file's flock.

// LeftoverNoteFile is the note's name in the pin directory.
const LeftoverNoteFile = "leftover-candidate"

// maxLeftoverNoteBytes and maxLeftoverNoteUUIDs bound the note: a file
// larger than that cannot be read, and no server_uuid is added past it.
const (
	maxLeftoverNoteBytes = 4096
	maxLeftoverNoteUUIDs = 100
)

// noteUUIDRe is one entry: a marker's server_uuid, 32 hex.
var noteUUIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// textNoteUnknownUUID stands where a text names the noted server_uuid and
// the note names none.
const textNoteUnknownUUID = "tidak diketahui"

// textNoteUnreadFmt (ruling R280, M-3) stands in the list of noted
// server_uuids where the note cannot be read; %v is why, with the fix the
// read names (chmod, chown) when there is one.
const textNoteUnreadFmt = "catatan tidak bisa dibaca (%v)"

// textLeftoverNoteFmt is P462 (ruling R278); both %s are the noted
// server_uuid(s).
const textLeftoverNoteFmt = "master ini terkunci dengan tanda kunci promote untuk kandidat dengan server_uuid %s, tetapi tanpa berkas kunci di server ini, jadi kandidat itu mungkin sudah membuka tulis; panel tidak boleh membuka master ini. Bila server dengan server_uuid %s bisa ditulis, server itu kini master: jangan buka server ini. Bila Anda sudah memastikan server itu tidak bisa ditulis, jalankan di server ini sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu"

// textLeftoverNoteLockFmt is P465 (ruling R280): the first %s is what was
// refused ("promote ke <server>" or "lock-master"), the second the noted
// server_uuid(s).
const textLeftoverNoteLockFmt = `%s ditolak: server ini masih memegang catatan bahwa kandidat dengan server_uuid %s mungkin sudah membuka tulis tanpa berkas kunci di server ini, jadi master ini tidak dikunci untuk kandidat lain: dua server bisa menjadi master. Bila server dengan server_uuid itu bisa ditulis, server itu kini master: jangan promote server lain dari master ini. Bila Anda sudah memastikan server itu tidak bisa ditulis, jalankan di server ini sudo dbpanel agent unlock-master (perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu), lalu ulangi langkah ini`

// textLeftoverNoteNonMasterFmt is P466 (ruling R280): the opening of a
// server that is not pinned master while the note stands; %s is the noted
// server_uuid(s).
const textLeftoverNoteNonMasterFmt = `server ini memegang catatan bahwa kandidat dengan server_uuid %s mungkin sudah membuka tulis saat server ini masih master, jadi panel tidak boleh membukanya. Bila server dengan server_uuid itu bisa ditulis, server itu kini master: jangan buka server ini. Bila Anda sudah memastikan server itu tidak bisa ditulis, jalankan di server ini sudo dbpanel agent unlock-master (perintah itu menyebut server mana yang harus diperiksa, bertanya dulu, dan hanya menghapus catatan ini), lalu ulangi langkah ini`

// LeftoverNoteLockMaster is P465's first %s for root's lock-master.
const LeftoverNoteLockMaster = "lock-master"

// LeftoverNoteLockPromote is P465's first %s for a promote lock for the
// candidate key (host:port).
func LeftoverNoteLockPromote(key string) string { return "promote ke " + key }

// LeftoverNote is what the note holds: the server_uuids read, in the order
// they were added, and Err when the file (or a part of it) cannot be read.
type LeftoverNote struct {
	UUIDs []string
	Err   error
	// ArmedErr is set by root's unlock-master when the armed record cannot be
	// read (ruling R284 3.5): it stands in the list as P476's phrase.
	ArmedErr error
	// ArmedOnly are the server_uuids in UUIDs that root's unlock-master read
	// from the armed record and that the note does not hold (ruling R292):
	// its texts that say the server holds the note then take their armed form.
	ArmedOnly []string
}

// UUIDText is the noted server_uuids for a text, joined with ", ": an
// unreadable note adds "catatan tidak bisa dibaca (...)" in place of what it
// cannot name, and an unreadable armed record P476's phrase.
func (n LeftoverNote) UUIDText() string {
	parts := append([]string(nil), n.UUIDs...)
	if n.Err != nil {
		parts = append(parts, fmt.Sprintf(textNoteUnreadFmt, n.Err))
	}
	if n.ArmedErr != nil {
		parts = append(parts, fmt.Sprintf(textArmedUnreadUUIDFmt, n.ArmedErr))
	}
	if len(parts) == 0 {
		return textNoteUnknownUUID
	}
	return strings.Join(parts, ", ")
}

// LeftoverNoteText is P462 for the note n.
func LeftoverNoteText(n LeftoverNote) string {
	u := n.UUIDText()
	return fmt.Sprintf(textLeftoverNoteFmt, u, u)
}

// LeftoverNoteLockText is P465 for what (LeftoverNoteLockMaster or
// LeftoverNoteLockPromote) under the note n.
func LeftoverNoteLockText(what string, n LeftoverNote) string {
	return fmt.Sprintf(textLeftoverNoteLockFmt, what, n.UUIDText())
}

// LeftoverNoteNonMasterText is P466 for the note n.
func LeftoverNoteNonMasterText(n LeftoverNote) string {
	return fmt.Sprintf(textLeftoverNoteNonMasterFmt, n.UUIDText())
}

// LeftoverNoteStands is a lock refused because the note stands (P465).
type LeftoverNoteStands struct {
	What string
	Note LeftoverNote
}

func (e *LeftoverNoteStands) Error() string { return LeftoverNoteLockText(e.What, e.Note) }

// ReadLeftoverNote reads the note: stands is true when it exists or cannot
// be read (never "none" for evidence that cannot be read).
func (p *Pins) ReadLeftoverNote() (n LeftoverNote, stands bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.readLeftoverNoteLocked()
}

// ReadLeftoverNoteArmed is ReadLeftoverNote for root's unlock-master, which
// reads before its question and writes nothing then (ruling R292): what the
// note holds, and the server_uuid of every armed entry with no lock file of
// its nonce, which its conversion after "ya" would note (in UUIDs after the
// note's own, and in ArmedOnly when the note does not hold it). An armed
// record that cannot be read stands too, as ArmedErr (P476's phrase in the
// list, ruling R284 3.5). Both files are read in one hold of Pins.mu, the
// armed record first (ruling R284, rule R step 1): an entry the agent moves
// to the note meanwhile is seen in one or the other.
func (p *Pins) ReadLeftoverNoteArmed() (n LeftoverNote, stands bool) {
	l, locked, lerr := p.ReadLock()
	p.mu.Lock()
	defer p.mu.Unlock()
	a, exists := p.readArmedLocked()
	n, stands = p.readLeftoverNoteLocked()
	switch {
	case exists && a.Err != nil:
		n.ArmedErr = a.Err
		stands = true
	default:
		for _, e := range openArmed(a, l, locked, lerr) {
			stands = true
			if !slices.Contains(n.UUIDs, e.UUID) {
				n.UUIDs = append(n.UUIDs, e.UUID)
				n.ArmedOnly = append(n.ArmedOnly, e.UUID)
			}
		}
	}
	return n, stands
}

// readLeftoverNoteLocked is ReadLeftoverNote with Pins.mu held. Every line
// must be a server_uuid: a line that is not one makes the note unreadable
// (Err) while the lines that are stay in UUIDs.
func (p *Pins) readLeftoverNoteLocked() (n LeftoverNote, stands bool) {
	path := p.path(LeftoverNoteFile)
	content, ok, err := readTrustedFile(path, maxLeftoverNoteBytes)
	if err != nil {
		return LeftoverNote{Err: err}, true
	}
	if !ok {
		return LeftoverNote{}, false
	}
	if content == "" {
		return LeftoverNote{Err: fmt.Errorf("%s kosong", path)}, true
	}
	var bad []string
	for line := range strings.SplitSeq(content, "\n") {
		line = strings.TrimSpace(line)
		if !noteUUIDRe.MatchString(line) {
			bad = append(bad, line)
			continue
		}
		if !slices.Contains(n.UUIDs, line) {
			n.UUIDs = append(n.UUIDs, line)
		}
	}
	if len(bad) > 0 {
		n.Err = fmt.Errorf("%s memuat %d baris yang bukan server_uuid (yang pertama: %q)", path, len(bad), cutText(bad[0], 40))
	}
	return n, true
}

// appendLeftoverNote adds uuid to the note (atomic: a new file, synced,
// renamed, the directory synced), keeping every server_uuid it holds. A note
// that cannot be read whole is never rewritten: that is an error, as is a
// note that is full.
func (p *Pins) appendLeftoverNote(uuid string) error {
	if !noteUUIDRe.MatchString(uuid) {
		return fmt.Errorf("server_uuid %q tidak valid untuk catatan kandidat", uuid)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	cur, stands := p.readLeftoverNoteLocked()
	if stands && cur.Err != nil {
		return fmt.Errorf("catatan yang ada tidak bisa dibaca (%v), jadi server_uuid %s tidak ditambahkan", cur.Err, uuid)
	}
	if slices.Contains(cur.UUIDs, uuid) {
		return nil
	}
	if len(cur.UUIDs) >= maxLeftoverNoteUUIDs {
		return fmt.Errorf("catatan sudah memuat %d server_uuid, jadi server_uuid %s tidak ditambahkan", len(cur.UUIDs), uuid)
	}
	// A directory or anything else in the way is not replaced by rename.
	return writePin(p.path(LeftoverNoteFile), strings.Join(append(cur.UUIDs, uuid), "\n"))
}

// ClearLeftoverNote removes from the note what root was shown (shown, as it
// was read before the question) once the opening succeeded: the file goes
// when nothing else is left in it; a server_uuid added since stays (the
// file is rewritten with it, and the error says so). A note that cannot be
// read now is removed only when root was told it could not be read. No note
// is not an error.
func (p *Pins) ClearLeftoverNote(shown LeftoverNote) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	cur, stands := p.readLeftoverNoteLocked()
	if !stands {
		return nil
	}
	if cur.Err != nil && shown.Err == nil {
		return fmt.Errorf("catatan berubah sesudah pertanyaan tadi dan kini tidak bisa dibaca (%v)", cur.Err)
	}
	var left []string
	if cur.Err == nil {
		for _, u := range cur.UUIDs {
			if !slices.Contains(shown.UUIDs, u) {
				left = append(left, u)
			}
		}
	}
	if len(left) > 0 {
		if err := writePin(p.path(LeftoverNoteFile), strings.Join(left, "\n")); err != nil {
			return err
		}
		return fmt.Errorf("kandidat dengan server_uuid %s dicatat sesudah pertanyaan tadi dan tetap di catatan", strings.Join(left, ", "))
	}
	return p.removeLeftoverNoteLocked()
}

// removeLeftoverNote removes the note whatever it holds: the end of a
// rebuild (the data now comes from the new master). No note is not an error.
func (p *Pins) removeLeftoverNote() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.removeLeftoverNoteLocked()
}

func (p *Pins) removeLeftoverNoteLocked() error {
	if err := removeFile(p.path(LeftoverNoteFile)); err != nil {
		return err
	}
	return syncDirFn(p.dir)
}

// refuseUnderNote is the refusal of a path that can make this server
// writable: P462 on a pinned master, P466 on any other role; nil when no
// note stands. It never reads MySQL.
func (d *Driver) refuseUnderNote() error {
	if d.pins == nil {
		return nil
	}
	n, stands := d.pins.ReadLeftoverNote()
	if !stands {
		return nil
	}
	if role, err := d.pins.roleErr(); err == nil && role != roleMaster {
		return &commands.ParamError{Msg: LeftoverNoteNonMasterText(n)}
	}
	return &commands.ParamError{Msg: LeftoverNoteText(n)}
}

// refuseLockUnderNote is P465 for a new promote lock for what; nil when no
// note stands. It never reads MySQL.
func (d *Driver) refuseLockUnderNote(what string) *commands.ParamError {
	if d.pins == nil {
		return nil
	}
	return noteLockRefusal(d.pins, what)
}

// noteLockRefusal is P465 for pins' note, nil when none stands.
func noteLockRefusal(pins *Pins, what string) *commands.ParamError {
	n, stands := pins.ReadLeftoverNote()
	if !stands {
		return nil
	}
	return &commands.ParamError{Msg: LeftoverNoteLockText(what, n)}
}

// errFlagsBeforeNobody wraps a flags read that failed before dbp-nobody: the
// marker stays as it is and the next round tries again (ruling R280, I-3).
type errFlagsBeforeNobody struct{ err error }

func (e *errFlagsBeforeNobody) Error() string {
	return fmt.Sprintf("baca read_only/super_read_only sebelum dbp-nobody: %v", e.err)
}
func (e *errFlagsBeforeNobody) Unwrap() error { return e.err }

// readFlagsRO reads whether M is read-only (either flag), bounded.
func readFlagsRO(ctx context.Context, db *sql.DB) (bool, error) {
	var ro, sro bool
	fctx, cancel := context.WithTimeout(ctx, markerStartTimeBudget)
	defer cancel()
	if err := db.QueryRowContext(fctx, "SELECT @@global.read_only, @@global.super_read_only").Scan(&ro, &sro); err != nil {
		return false, err
	}
	return ro || sro, nil
}

// errMarkerUnreadNoted is nobodyForLeftover's error when the marker cannot be
// read on a server that is not known to be writable (ruling R282, N-1):
// nothing was written, and the next round or press tries again.
func errMarkerUnreadNoted(err, ferr error) error {
	if ferr != nil {
		return fmt.Errorf("tanda kunci promote tidak terbaca untuk dicatat: %w (%v)", err, &errFlagsBeforeNobody{err: ferr})
	}
	return fmt.Errorf("tanda kunci promote tidak terbaca untuk dicatat: %w", err)
}

// noteWriteErr is a note that cannot be written (ruling R280, M-5): it names
// the server_uuid and the agent directory.
func noteWriteErr(pins *Pins, uuid string, err error) error {
	return &noteWriteError{uuid: uuid, dir: pins.dir, err: err}
}

// noteWriteError is a note write that failed: the server_uuid(s), the agent
// directory and why.
type noteWriteError struct {
	uuid, dir string
	err       error
}

func (e *noteWriteError) Error() string {
	return fmt.Sprintf("catatan kandidat dengan server_uuid %s di direktori agent %s tidak bisa ditulis (%v); periksa direktori itu", e.uuid, e.dir, e.err)
}
func (e *noteWriteError) Unwrap() error { return e.err }

// nobodyForLeftover is the one way dbp-nobody (write) replaces a marker that
// may be a leftover -u marker on a pinned master (rulings R278, R280, R282):
// every writer that can replace one goes through it, and the caller holds the
// lock file's flock. On a server not pinned master (pins that cannot be read
// count as master) it only writes. Otherwise the marker is read:
//
//   - no account, a marker that is not a -u marker, or the -u marker of a
//     lock file that stands with its nonce: it only writes;
//   - a marker that cannot be read (a failed read, or rows whose dbp- grants
//     cannot all be named): the flags are read; read-only or unreadable
//     writes nothing and is an error (the next round or press tries again),
//     writable writes;
//   - rows read whole that do not make one marker (two markers, rows that
//     differ, rows with no account): every -u marker among them is a
//     leftover as a readable one is (N-1).
//
// For the leftover -u marker(s):
//
//   - the flags are read first: when they cannot be, neither the note nor
//     dbp-nobody is written and the error says why (the next round tries
//     again);
//   - read-only: every such server_uuid is added to the note, durably,
//     before dbp-nobody; a note that cannot be written stops dbp-nobody;
//   - writable, but MySQL started after armedAt(K) + 5 s, or armed(K)
//     missing or unreadable, or MySQL's start time unreadable (Rule A-boot,
//     ruling R284): the note first, then M is locked (lock), then
//     dbp-nobody; a note or a lock that fails stops what follows;
//   - writable otherwise: dbp-nobody, then the flags read again under the
//     same flock: still writable removes armed(K) (A4); read-only, or not
//     readable, adds the server_uuid(s) to the note then; a note that cannot
//     be written then is the error, MySQL stays as it is, and armed(K) stays
//     on disk for the guard's observation round (ruling R284 1.6).
//
// Every note that is durable removes the armed entries of its markers (A3).
// lock is the bounded LockWrites of the caller; nil is CLILockWrites (root's
// CLI). A lock file that cannot be read is an error and nothing is written.
func nobodyForLeftover(ctx context.Context, db *sql.DB, pins *Pins, write func() error, lock func(context.Context) error, warn func(msg string, args ...any)) error {
	if pins == nil {
		return write()
	}
	if role, err := pins.roleErr(); err == nil && role != roleMaster {
		return write()
	}
	rctx, cancel := context.WithTimeout(ctx, markerStartTimeBudget)
	m, err := readOwnMarkerFn(rctx, db)
	cancel()
	if _, none := err.(errNoReplAccount); none {
		return write()
	}
	var leases []promoteMarker
	shape, isShape := errors.AsType[*errMarkerShape](err)
	switch {
	case err == nil:
		if m.Kind == markerLock && m.Lease {
			leases = []promoteMarker{m}
		}
	case isShape && shape.whole:
		leases = shape.leaseMarkers()
	default:
		// Nothing can be said about a -u grant: never replaced without the
		// note on a server not known to be writable.
		ro, ferr := readFlagsRO(ctx, db)
		if ferr != nil || ro {
			return errMarkerUnreadNoted(err, ferr)
		}
		return write()
	}
	if len(leases) == 0 {
		return write()
	}
	l, locked, err := pins.ReadLock()
	if err != nil {
		return fmt.Errorf("berkas kunci promosi tidak terbaca, dbp-nobody tidak ditulis: %w", err)
	}
	var uuids, nonces []string
	for _, lm := range leases {
		// The marker of a lock that stands is not left over.
		if locked && l.Nonce == lm.Nonce {
			continue
		}
		if !slices.Contains(uuids, lm.UUID) {
			uuids = append(uuids, lm.UUID)
		}
		nonces = append(nonces, lm.Nonce)
	}
	if len(uuids) == 0 {
		return write()
	}
	note := func(when string) error {
		for _, u := range uuids {
			if err := pins.noteDurable(u); err != nil {
				return noteWriteErr(pins, u, err)
			}
			if warn != nil {
				warn("leftover promote lock marker on a read-only master: candidate noted", "candidate_uuid", u, "when", when)
			}
		}
		// A3: every candidate of these markers is noted durably.
		if err := pins.disarm(nonces...); err != nil && warn != nil {
			warn("armed promote lock marker entries not removed after the note", "err", err)
		}
		return nil
	}
	ro, err := readFlagsRO(ctx, db)
	if err != nil {
		return &errFlagsBeforeNobody{err: err}
	}
	aboot := false
	if !ro {
		aboot = bootAfterArming(ctx, db, pins, nonces)
	}
	if ro || aboot {
		// Note first (N-7): a note with no marker change is the safe side.
		if err := note("before dbp-nobody"); err != nil {
			return err
		}
	}
	if aboot {
		// Rule A-boot: MySQL may have started writable beside a candidate
		// that opened while it was read-only: locked before dbp-nobody.
		if lock == nil {
			lock = func(ctx context.Context) error { _, err := CLILockWrites(ctx, db); return err }
		}
		if err := lock(ctx); err != nil {
			return fmt.Errorf("master dinyalakan sesudah tanda kunci promote dipasang, dan gagal dikunci baca-saja: %w", err)
		}
		if warn != nil {
			warn("leftover promote lock marker on a master started after the marker was armed: candidate noted and master locked")
		}
	}
	if err := write(); err != nil {
		return err
	}
	if ro || aboot {
		return nil
	}
	// Writable when read: read again now that dbp-nobody landed (M-4).
	if ro2, err := readFlagsRO(ctx, db); err != nil || ro2 {
		// A note that fails leaves armed(K) on disk: the guard's
		// observation round notes it (ruling R284 1.6).
		return note("after dbp-nobody")
	}
	// A4: writable before and after dbp-nobody, not started since arming.
	if err := pins.disarm(nonces...); err != nil && warn != nil {
		warn("armed promote lock marker entries not removed after dbp-nobody", "err", err)
	}
	return nil
}

// bootAfterArming is Rule A-boot's test (ruling R284 1.4) for the leftover
// markers of nonces on a master that reads writable: true when an armed entry
// is missing, the record cannot be read, MySQL's start time cannot be read,
// or MySQL started after armedAt + armedBootSlack of any of them.
func bootAfterArming(ctx context.Context, db *sql.DB, pins *Pins, nonces []string) bool {
	a := pins.ReadArmed()
	if a.Err != nil {
		return true
	}
	boot, err := readBootDBFn(ctx, db)
	if err != nil {
		return true
	}
	for _, n := range nonces {
		e, ok := a.entry(n)
		if !ok || bootAfterArmed(boot, e) {
			return true
		}
	}
	return false
}
