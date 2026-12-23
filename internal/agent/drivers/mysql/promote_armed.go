package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
)

// The armed record (ruling R284, Invariant A).
//
// writeLockMarker, the only writer of a new -u marker, adds the entry
// armed(N) = <nonce16> <uuid32> <armedAt> to ArmedMarkerFile and reads it
// back before it sends the -u GRANT, in the same hold of the lock file's
// flock. A crash anywhere after that leaves the entry, so the evidence that a
// -u marker may stand never depends on MySQL. Whenever a -u(N) grant may
// exist in this server's grant tables, armed(N) or note(uuid_N) is on disk
// (or the armed file reads as unreadable, which counts as present).
//
// An entry is removed only in the cases A1 to A8 of the ruling, each under
// the flock and in the hold of the step that justifies it:
//
//	A1 the agent opening of lock K, once its nobody is confirmed;
//	A2 writeLockMarker's repair or undo, and firstLockFailed, once nobody is
//	   confirmed while lease K is held and every -u(K) statement ended for
//	   certain;
//	A3 any path, right after note(uuid_K) is durable;
//	A4 nobodyForLeftover's writable branch, not restarted since arming;
//	A5 the guard's observation round, the same proof after 60 s;
//	A6 settleRebuilt (every entry);
//	A7 PromoteToMaster's ClearCandidateLock (the removed lock's nonce);
//	A8 root's unlock-master after "ya" and its success.
//
// Root's forced opening ("buka paksa" with dbp-nobody not written) is the one
// path that leaves the -u marker standing on a master it opened: it writes
// the entry of every -u that stands again, dated now, before the note goes
// (RecordForcedOpening). The guard then reads a master writable and not
// started since, tries dbp-nobody and clears the entry by A4 or A5; a later
// start of MySQL is Rule A-boot's again.
//
// The file is read and written under Pins.mu with readTrustedFile and
// writePin; its writers hold the lock file's flock. A file that cannot be
// read, or that holds a line that does not parse, is never rewritten (only
// A6 and A8 remove it).

// ArmedMarkerFile is the armed record's name in the pin directory.
const ArmedMarkerFile = "promote-marker-armed"

// The armed record's bounds.
const (
	maxArmedBytes   = 8192
	maxArmedEntries = 100
)

// armedClearAge is how old an entry with no lock file must be before the
// guard's observation round acts on it: more than a lock statement's whole
// bound (10 s on the server, 5 s client margin, 15 s kill loop of 6.10), so a
// late landing of a failed lock's -u GRANT is seen first.
const armedClearAge = 60 * time.Second

// armedBootSlack is how much later than armedAt MySQL's start time may read
// and still count as "not started since the arming": the start time is read
// as UNIX_TIMESTAMP() - Uptime, whole seconds, on the server's clock.
const armedBootSlack = 5 * time.Second

// ArmedEntry is one line of the armed record.
type ArmedEntry struct {
	Nonce string
	UUID  string // the candidate's server_uuid, 32 lowercase hex, no dashes
	At    time.Time
}

// Armed is the armed record as read: its entries, and Err when the file (or
// a line of it) cannot be read.
type Armed struct {
	Entries []ArmedEntry
	Err     error
}

func (a Armed) entry(nonce string) (ArmedEntry, bool) {
	for _, e := range a.Entries {
		if e.Nonce == nonce {
			return e, true
		}
	}
	return ArmedEntry{}, false
}

// textArmedUnwritable and textArmedFull are P310's causes for a lock whose
// entry could not be armed (ruling R284). Each is followed by its exit
// (ruling R290): the exit is added after the cause is cut to its bound, so a
// long error never cuts the exit away.
const (
	textArmedUnwritable = "daftar tanda kunci promote tidak bisa ditulis: %v"
	textArmedFull       = "daftar tanda kunci promote sudah penuh (100)"

	textArmedUnwritableExit = ". Perbaiki direktori agent: ruang disk, pemilik root, izin tulis, lalu ulangi langkah ini; bila daftar itu sendiri rusak, jalankan di server ini sudo dbpanel agent unlock-master, yang menyebut server mana yang harus diperiksa dan bertanya dulu"
	textArmedFullExit       = "; jalankan di server ini sudo dbpanel agent unlock-master, yang menyebut server mana yang harus diperiksa lalu bertanya dulu, dan hanya sesudah ya mengosongkan daftar itu (jawaban lain tidak mengubah apa pun); sesudah itu ulangi langkah ini"

	// textArmedBadUUID is P478 (not in the spec): P310's cause for a
	// candidate whose server_uuid, without dashes, is not in the form the
	// armed record keeps (ruling R292 point 5). Neither the agent directory nor
	// unlock-master changes the candidate's server_uuid: its exit is another
	// candidate, or that server_uuid itself.
	textArmedBadUUID     = "server_uuid kandidat itu (%q tanpa tanda hubung) bukan 32 angka heksadesimal huruf kecil, jadi kandidat itu tidak bisa dicatat di daftar tanda kunci promote"
	textArmedBadUUIDExit = "; pilih replika lain sebagai master baru, atau periksa server_uuid di MySQL server kandidat itu (SELECT @@GLOBAL.server_uuid;) dan ulangi langkah ini hanya bila bentuknya sudah benar"
)

// armedError is an arm failure: its message is the cause; exit is what the
// operator does about it, appended by P310 after the cause is cut.
type armedError struct{ msg, exit string }

func (e *armedError) Error() string { return e.msg }

// armedUnwritable is the arm failure for why.
func armedUnwritable(why error) error {
	return &armedError{msg: fmt.Sprintf(textArmedUnwritable, why), exit: textArmedUnwritableExit}
}

// errArmedFull is Arm's error when the record holds maxArmedEntries.
var errArmedFull error = &armedError{msg: textArmedFull, exit: textArmedFullExit}

// evidenceBetweenReads runs in ReadCandidateEvidence between the read of the
// armed record and the read of the note; tests replace it.
var evidenceBetweenReads = func() {}

// readArmedLocked reads the armed record; the caller holds Pins.mu. exists is
// false when there is no file.
func (p *Pins) readArmedLocked() (a Armed, exists bool) {
	path := p.path(ArmedMarkerFile)
	content, ok, err := readTrustedFile(path, maxArmedBytes)
	if err != nil {
		return Armed{Err: err}, true
	}
	if !ok {
		return Armed{}, false
	}
	if content == "" {
		return Armed{Err: fmt.Errorf("%s kosong", path)}, true
	}
	var bad []string
	for line := range strings.SplitSeq(content, "\n") {
		line = strings.TrimSpace(line)
		e, ok := parseArmedLine(line)
		if !ok {
			bad = append(bad, line)
			continue
		}
		if _, dup := a.entry(e.Nonce); !dup {
			a.Entries = append(a.Entries, e)
		}
	}
	switch {
	case len(bad) > 0:
		a.Err = fmt.Errorf("%s memuat %d baris yang tidak bisa dibaca (yang pertama: %q)", path, len(bad), cutText(bad[0], 60))
	case len(a.Entries) > maxArmedEntries:
		a.Err = fmt.Errorf("%s memuat lebih dari %d baris", path, maxArmedEntries)
	}
	return a, true
}

// parseArmedLine reads "<nonce16> <uuid32> <armedAt>".
func parseArmedLine(line string) (ArmedEntry, bool) {
	f := strings.Fields(line)
	if len(f) != 3 || !validNonce(f[0]) || !noteUUIDRe.MatchString(f[1]) {
		return ArmedEntry{}, false
	}
	at, err := strconv.ParseInt(f[2], 10, 64)
	if err != nil || at <= 0 {
		return ArmedEntry{}, false
	}
	return ArmedEntry{Nonce: f[0], UUID: f[1], At: time.Unix(at, 0).UTC()}, true
}

// writeArmedLocked replaces the record with entries (atomic, synced); none
// removes the file. The caller holds Pins.mu and the flock.
func (p *Pins) writeArmedLocked(entries []ArmedEntry) error {
	if len(entries) == 0 {
		if err := removeFile(p.path(ArmedMarkerFile)); err != nil {
			return err
		}
		return syncDirFn(p.dir)
	}
	lines := make([]string, 0, len(entries))
	for _, e := range entries {
		lines = append(lines, fmt.Sprintf("%s %s %d", e.Nonce, e.UUID, e.At.Unix()))
	}
	return writePin(p.path(ArmedMarkerFile), strings.Join(lines, "\n"))
}

// ReadArmed reads the armed record; a record that is absent is Armed{}.
func (p *Pins) ReadArmed() Armed {
	p.mu.Lock()
	defer p.mu.Unlock()
	a, _ := p.readArmedLocked()
	return a
}

// ReadCandidateEvidence reads the armed record first and the note second, in
// one hold of Pins.mu (ruling R284, rule R step 1). The order is binding: a
// CLI process writes the files without Pins.mu, and every path removes
// armed(K) only after note(uuid_K) is durable or where no candidate can have
// opened; a reader that reads armed first either sees armed(K) or reads the
// note written before its removal.
func (p *Pins) ReadCandidateEvidence() (a Armed, armedExists bool, n LeftoverNote, noted bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	a, armedExists = p.readArmedLocked()
	evidenceBetweenReads()
	n, noted = p.readLeftoverNoteLocked()
	return a, armedExists, n, noted
}

// arm adds e to the record and reads it back (writeLockMarker, before the -u
// GRANT). A record that cannot be read is never rewritten: that, a full
// record and a read-back that does not show e are errors. The caller holds
// the flock.
func (p *Pins) arm(e ArmedEntry) error {
	if !noteUUIDRe.MatchString(e.UUID) {
		return &armedError{msg: fmt.Sprintf(textArmedBadUUID, e.UUID), exit: textArmedBadUUIDExit}
	}
	if !validNonce(e.Nonce) {
		return armedUnwritable(fmt.Errorf("nonce %q atau server_uuid %q tidak valid", e.Nonce, e.UUID))
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	cur, _ := p.readArmedLocked()
	if cur.Err != nil {
		return armedUnwritable(cur.Err)
	}
	entries := slices.DeleteFunc(slices.Clone(cur.Entries), func(o ArmedEntry) bool { return o.Nonce == e.Nonce })
	if len(entries) >= maxArmedEntries {
		return errArmedFull
	}
	e.At = time.Unix(e.At.Unix(), 0).UTC()
	if err := p.writeArmedLocked(append(entries, e)); err != nil {
		return armedUnwritable(err)
	}
	back, _ := p.readArmedLocked()
	if got, ok := back.entry(e.Nonce); back.Err != nil || !ok || got != e {
		why := back.Err
		if why == nil {
			why = errors.New("baris yang ditulis tidak terbaca kembali")
		}
		return armedUnwritable(why)
	}
	return nil
}

// noteDurable adds uuid to the note and reads it back (ruling R284 A3: an
// armed entry goes only once its note is durable). The caller holds the flock.
func (p *Pins) noteDurable(uuid string) error {
	if err := p.appendLeftoverNote(uuid); err != nil {
		return err
	}
	n, stands := p.ReadLeftoverNote()
	switch {
	case !stands:
		return errors.New("catatan tidak terbaca kembali sesudah ditulis")
	case n.Err != nil:
		return fmt.Errorf("catatan tidak terbaca kembali sesudah ditulis: %w", n.Err)
	case !slices.Contains(n.UUIDs, uuid):
		return fmt.Errorf("server_uuid %s tidak terbaca kembali di catatan", uuid)
	}
	return nil
}

// disarm removes the entries of nonces (cases A1 to A5, A7). A record that
// cannot be read is left as it is, and that is the error. The caller holds
// the flock.
func (p *Pins) disarm(nonces ...string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.disarmLocked(nonces...)
}

// disarmLocked is disarm with Pins.mu held.
func (p *Pins) disarmLocked(nonces ...string) error {
	cur, exists := p.readArmedLocked()
	if !exists {
		return nil
	}
	if cur.Err != nil {
		return fmt.Errorf("daftar tanda kunci promote tidak diubah karena tidak bisa dibaca: %w", cur.Err)
	}
	kept := slices.DeleteFunc(slices.Clone(cur.Entries), func(e ArmedEntry) bool { return slices.Contains(nonces, e.Nonce) })
	if len(kept) == len(cur.Entries) {
		return nil
	}
	return p.writeArmedLocked(kept)
}

// clearArmedAllLocked removes the record whatever it holds (A6: the data was
// replaced). The caller holds Pins.mu.
func (p *Pins) clearArmedAllLocked() error {
	if err := removeFile(p.path(ArmedMarkerFile)); err != nil {
		return err
	}
	return syncDirFn(p.dir)
}

// refreshArmedAt rewrites armedAt of nonce to at (ruling R284 1.5: the agent's
// own restart of a master not covered). The caller holds the flock.
func (p *Pins) refreshArmedAt(nonce string, at time.Time) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	cur, exists := p.readArmedLocked()
	if !exists {
		return nil
	}
	if cur.Err != nil {
		return fmt.Errorf("daftar tanda kunci promote tidak diubah karena tidak bisa dibaca: %w", cur.Err)
	}
	changed := false
	for i := range cur.Entries {
		if cur.Entries[i].Nonce == nonce {
			cur.Entries[i].At = time.Unix(at.Unix(), 0).UTC()
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return p.writeArmedLocked(cur.Entries)
}

// ClearArmedShown is A8: root's unlock-master, after "ya" and its success,
// removes the entries whose server_uuid root was shown (shown.UUIDs) and the
// entry of the lock it removed (lockNonce, "" for none). A record that
// cannot be read is removed only when root was shown that (shown.ArmedErr).
// The caller holds the flock.
func (p *Pins) ClearArmedShown(shown LeftoverNote, lockNonce string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	cur, exists := p.readArmedLocked()
	if !exists {
		return nil
	}
	if cur.Err != nil {
		if shown.ArmedErr == nil {
			return fmt.Errorf("daftar tanda kunci promote berubah sesudah pertanyaan tadi dan kini tidak bisa dibaca (%v)", cur.Err)
		}
		return p.clearArmedAllLocked()
	}
	kept := slices.DeleteFunc(slices.Clone(cur.Entries), func(e ArmedEntry) bool {
		return slices.Contains(shown.UUIDs, e.UUID) || (lockNonce != "" && e.Nonce == lockNonce)
	})
	if len(kept) == len(cur.Entries) {
		return nil
	}
	return p.writeArmedLocked(kept)
}

// DisarmCLI removes the entry of nonce for root's CLI after it removed lock
// nonce under the flock (A8). The caller holds the flock.
func (p *Pins) DisarmCLI(nonce string) error {
	if nonce == "" {
		return nil
	}
	return p.disarm(nonce)
}

// RecordForcedOpening is root's unlock-master right after it opened this
// master by the last resort, dbp-nobody not written (db is this server): in
// one write, the entry of every -u marker that stands is armed again as of
// now, so that Rule A-boot does not read the opened master as one started
// beside a candidate, and the other entries root was shown (shown.UUIDs) go
// as in A8. The entry of the removed lock l (the zero lock: none) is kept and
// dated now whether or not its -u is read. A marker that cannot be read whole
// removes nothing: every entry is dated now, l's is added, and the read's
// error is returned, since a -u may stand that no entry covers. The caller
// holds the flock, has the "buka paksa" answer and calls this before it
// removes the note, which it keeps on an error.
func RecordForcedOpening(ctx context.Context, pins *Pins, db *sql.DB, shown LeftoverNote, l PromoteLock) error {
	rctx, cancel := context.WithTimeout(ctx, markerStartTimeBudget)
	m, merr := readOwnMarkerFn(rctx, db)
	cancel()
	us, whole := uMarkersOf(m, merr)
	at := time.Unix(time.Now().Unix(), 0).UTC()
	standing := make([]ArmedEntry, 0, len(us)+1)
	for _, u := range us {
		standing = append(standing, ArmedEntry{Nonce: u.Nonce, UUID: u.UUID, At: at})
	}
	if err := pins.armForced(standing, whole, shown, l, at); err != nil {
		return err
	}
	if !whole {
		return fmt.Errorf("tanda kunci promote tidak terbaca: %w", merr)
	}
	return nil
}

// armForced is RecordForcedOpening's one write of the record, read back.
func (p *Pins) armForced(standing []ArmedEntry, whole bool, shown LeftoverNote, l PromoteLock, at time.Time) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	cur, _ := p.readArmedLocked()
	if cur.Err != nil && shown.ArmedErr == nil {
		return fmt.Errorf("daftar tanda kunci promote tidak bisa dibaca: %w", cur.Err)
	}
	out := standing
	add := func(e ArmedEntry) {
		if _, dup := (Armed{Entries: out}).entry(e.Nonce); !dup {
			out = append(out, e)
		}
	}
	if !whole {
		if u := markerUUID(l.CandidateUUID); validNonce(l.Nonce) && noteUUIDRe.MatchString(u) {
			add(ArmedEntry{Nonce: l.Nonce, UUID: u, At: at})
		}
	}
	if cur.Err == nil {
		for _, e := range cur.Entries {
			switch {
			case !whole || (l.Nonce != "" && e.Nonce == l.Nonce):
				e.At = at
				add(e)
			case !slices.Contains(shown.UUIDs, e.UUID):
				add(e)
			}
		}
	}
	if len(out) > maxArmedEntries {
		return errArmedFull
	}
	if err := p.writeArmedLocked(out); err != nil {
		return err
	}
	back, _ := p.readArmedLocked()
	if back.Err != nil || !slices.Equal(back.Entries, out) {
		return errors.Join(errors.New("daftar yang ditulis tidak terbaca kembali"), back.Err)
	}
	return nil
}

// openArmed are a's entries that no lock file of their nonce stands beside
// (lerr: the lock file cannot be read, which never proves one stands).
func openArmed(a Armed, l PromoteLock, locked bool, lerr error) []ArmedEntry {
	var out []ArmedEntry
	for _, e := range a.Entries {
		if lerr == nil && locked && l.Nonce == e.Nonce {
			continue
		}
		out = append(out, e)
	}
	return out
}

// ---- texts (ruling R284 section 5; not in the spec) ----

// textP471Fmt is P471: the server_uuid(s), the agent directory, why the note
// write failed.
const textP471Fmt = "server ini menyimpan tanda bahwa kandidat promote dengan server_uuid %s mungkin sudah membuka tulis saat server ini masih master, tetapi catatannya tidak bisa ditulis di direktori agent %s (%v). Sampai catatan itu tertulis, agent tidak membuka server ini, tidak mengunci server ini untuk promote atau lock-master, dan menyalakan ulang MySQL-nya dari panel hanya sesudah menguncinya baca-saja; agent mencoba menulis catatan itu lagi setiap 30 detik. Bila server dengan server_uuid itu bisa ditulis, server itu kini master: jangan buka server ini. Perbaiki direktori itu (ruang disk, pemilik root, izin tulis); sesudah catatan tertulis, jalan keluarnya sudo dbpanel agent unlock-master di server ini (perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu)."

// P472 is the exit of P432 on a server covered by the note, an armed entry
// or a lock file whose read-only state could not be read: the server_uuid(s),
// or "tidak diketahui". Its last clause for "MySQL runs but the agent cannot
// log in" names the exit that exists on the server's role (ruling R289):
// root's reset-admin works only on a quarantined server; on every other
// role the panel's Hubungkan MySQL stores a working account.
const (
	textP472Head = "Jangan nyalakan MySQL server ini dengan tangan sebelum memastikan bahwa setiap server dengan server_uuid %s mati atau tidak bisa ditulis (SELECT @@GLOBAL.server_uuid, @@GLOBAL.read_only, @@GLOBAL.super_read_only; di server itu menjawab 1 1): tanpa agent, MySQL server ini bisa menyala bisa ditulis di samping server itu. Bila MySQL server ini berjalan tetapi agent tidak bisa masuk, perbaiki sebab yang disebut (misalnya terlalu banyak sambungan), atau "
	textP472Tail = ", lalu ulangi langkah ini. Bila MySQL server ini mati, nyalakan sesudah pemeriksaan itu, lalu ulangi langkah ini."

	textP472ExitPanel       = "di panel: buka halaman server ini, buka Hubungkan ulang di kartu MySQL (bila tidak ada tombol itu, formulir Hubungkan MySQL sudah terbuka), isi Pengguna MySQL dan Kata sandi dengan akun admin MySQL yang bisa masuk (misalnya panel_admin; cara membuatnya ada di Panduan, bagian Memperbaiki baris merah), lalu tekan Hubungkan MySQL"
	textP472ExitQuarantined = "jalankan di server ini sudo dbpanel agent reset-admin"

	// textP472Fmt is P472 on every role but quarantined; the role is the
	// agent's own pinned role, and one that cannot be read is not quarantined.
	textP472Fmt = textP472Head + textP472ExitPanel + textP472Tail
	// textP472QuarantinedFmt is P472 on a quarantined server.
	textP472QuarantinedFmt = textP472Head + textP472ExitQuarantined + textP472Tail
)

// textP475Fmt is P475: the noted server_uuid(s), why Rule K cannot keep the
// server read-only.
const textP475Fmt = "server ini memegang catatan bahwa kandidat dengan server_uuid %s mungkin sudah membuka tulis, tetapi agent tidak bisa memastikan MySQL server ini baca-saja sekarang dan sesudah dinyalakan ulang (%v); agent mencoba lagi setiap 30 detik. Bila server dengan server_uuid itu bisa ditulis, server itu kini master: kunci server ini sebagai root MySQL di server ini: SET PERSIST super_read_only = ON; SET PERSIST read_only = ON; Perintah itu mengunci MySQL sekarang; perbaiki juga sebab di atas, karena tanpa itu MySQL bisa menyala lagi dalam keadaan bisa ditulis. Bila Anda sudah memastikan server itu tidak bisa ditulis, jalankan di server ini sudo dbpanel agent unlock-master."

// textP476Fmt is P476: the armed record's path, the read error.
const textP476Fmt = "daftar tanda kunci promote di %s tidak bisa dibaca (%v), jadi agent tidak tahu apakah ada kandidat promote yang mungkin sudah membuka tulis saat server ini master. Sampai daftar itu bisa dibaca, agent tidak membuka server ini, tidak mengunci server ini untuk promote atau lock-master, dan menyalakan ulang MySQL-nya dari panel hanya sesudah menguncinya baca-saja. Perbaiki berkas itu (pemilik root, izin baca), atau jalankan di server ini sudo dbpanel agent unlock-master (perintah itu bertanya dulu)."

// textArmedUnreadUUIDFmt stands in the list of noted server_uuids that root's
// unlock-master shows while the armed record cannot be read (P476's phrase).
const textArmedUnreadUUIDFmt = "tidak diketahui (daftar tanda kunci promote tidak bisa dibaca: %v)"

// TextP471 is P471 for uuids, dir and why.
func TextP471(uuids []string, dir string, why error) string {
	return fmt.Sprintf(textP471Fmt, strings.Join(uuids, ", "), dir, why)
}

// TextP476 is P476 for the record at path and its read error.
func TextP476(path string, err error) string { return fmt.Sprintf(textP476Fmt, path, err) }

// textP472 is P472 for uuids ("tidak diketahui" when none is known) and the
// pinned role of the server.
func textP472(uuids []string, role string) string {
	u := textNoteUnknownUUID
	if len(uuids) > 0 {
		u = strings.Join(uuids, ", ")
	}
	if role == roleQuarantined {
		return fmt.Sprintf(textP472QuarantinedFmt, u)
	}
	return fmt.Sprintf(textP472Fmt, u)
}

// ArmedNoteError is a conversion whose note write failed (P471): armed(K)
// stays on disk, the durable candidate.
type ArmedNoteError struct {
	UUIDs []string
	Dir   string
	Err   error
	// Read: the conversion read this server's marker, flags and MySQL start
	// time whole, so an entry it tried to note was not one an agent path on
	// a master exempts (young) or clears (A5): M read read-only or started
	// since the arming (ruling R292 point 4).
	Read bool
}

func (e *ArmedNoteError) Error() string { return TextP471(e.UUIDs, e.Dir, e.Err) }
func (e *ArmedNoteError) Unwrap() error { return e.Err }

// ArmedUnreadError is an armed record that cannot be read (P476).
type ArmedUnreadError struct {
	Path string
	Err  error
}

func (e *ArmedUnreadError) Error() string { return TextP476(e.Path, e.Err) }

// ---- the conversion (ruling R284 section 3) ----

// armedConv says how convertArmed treats the entries with no lock file.
type armedConv struct {
	// db: a pinned master's MySQL; the marker is read and an entry whose -u
	// stands is left to the leftover path. nil: no MySQL is read (another
	// role, root's unlock-master, the candidate side).
	db *sql.DB
	// exemptYoung: an entry younger than armedClearAge on an M that reads
	// writable, not restarted since, with no -u of its nonce, is left for the
	// guard (a new lock's preflight, root's lock-master and, by ruling R286,
	// every agent opening path). Each of those conditions must be read; a read
	// that fails is never exempt. Without db nothing is read and nothing is
	// exempt.
	exemptYoung bool
	now         time.Time
	warn        func(msg string, args ...any)
	// lock is Rule A-boot's bounded LockWrites on db (the driver's
	// lockWritesOn, as the observation round); nil is CLILockWrites (root's
	// CLI).
	lock func(context.Context, *sql.DB) error
	// noBootLock: Rule A-boot's lock is not sent (root's unlock-master after
	// "ya", ruling R292, which opens the server next and whose note keeps it
	// locked through Rule K when it stops before that). The marker, the flags
	// and the start time are still read.
	noBootLock bool
}

// convertArmed turns every entry with no lock file of its nonce into the note
// (note(uuid_K), then armed(K) removed: A3), as ruling R284 3.1 orders. The
// caller holds the lock file's flock. It returns *ArmedUnreadError (P476)
// when the record cannot be read and *ArmedNoteError (P471) when a note write
// failed (that entry stays); nil otherwise, also when a note now stands (the
// caller's existing refusal says so).
func convertArmed(ctx context.Context, pins *Pins, c armedConv) error {
	if pins == nil {
		return nil
	}
	a := pins.ReadArmed()
	if a.Err != nil {
		return &ArmedUnreadError{Path: pins.path(ArmedMarkerFile), Err: a.Err}
	}
	if len(a.Entries) == 0 {
		return nil
	}
	l, locked, lerr := pins.ReadLock()
	open := openArmed(a, l, locked, lerr)
	if len(open) == 0 {
		return nil
	}
	var uNonces []string
	markerRead := false
	var fro bool
	var ferr, berr error
	var boot int64
	if c.db != nil {
		rctx, cancel := context.WithTimeout(ctx, markerStartTimeBudget)
		m, err := readOwnMarkerFn(rctx, c.db)
		cancel()
		shape, isShape := errors.AsType[*errMarkerShape](err)
		switch _, none := err.(errNoReplAccount); {
		case none:
			markerRead = true
		case err == nil:
			markerRead = true
			if m.Kind == markerLock && m.Lease {
				uNonces = append(uNonces, m.Nonce)
			}
		case isShape && shape.whole:
			markerRead = true
			for _, lm := range shape.leaseMarkers() {
				uNonces = append(uNonces, lm.Nonce)
			}
		}
		fro, ferr = readFlagsRO(ctx, c.db)
		boot, berr = readBootDBFn(ctx, c.db)
	}
	var failed []string
	var firstErr, clearErr error
	for _, e := range open {
		if markerRead && slices.Contains(uNonces, e.Nonce) {
			// The -u of this entry stands: the leftover path (P418a).
			continue
		}
		writableNotRestarted := markerRead && ferr == nil && !fro && berr == nil && !bootAfterArmed(boot, e)
		young := c.now.Sub(e.At) < armedClearAge
		if c.exemptYoung && young && writableNotRestarted {
			// A failed lock's unconfirmed stop, younger than its whole bound:
			// left for the guard. A late -u landing beside a new lock's marker
			// reads as two markers, which every candidate refuses. An opening
			// path (ruling R286) goes on as with no entry: the entry stays on
			// disk and keeps covering a late -u (Invariant A), with the guard's
			// observation, Rule A-boot and the restart rule as the backstop.
			continue
		}
		if !young && writableNotRestarted {
			// A5 (ruling R285 m-d): old enough, no -u of its nonce, M writable
			// and not started since the arming: no candidate can have opened.
			// Cleared, never noted; a clear that cannot be written is the
			// write error, and the entry stays.
			if err := pins.disarm(e.Nonce); err != nil {
				if clearErr == nil {
					clearErr = fmt.Errorf(textArmedUnwritable, err)
				}
				continue
			}
			if c.warn != nil {
				c.warn("armed promote lock marker entry removed: the master stayed writable", "nonce", e.Nonce)
			}
			continue
		}
		if err := pins.noteDurable(e.UUID); err != nil {
			if !slices.Contains(failed, e.UUID) {
				failed = append(failed, e.UUID)
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if c.warn != nil {
			c.warn("promote lock marker armed with no lock file: candidate noted", "candidate_uuid", e.UUID, "nonce", e.Nonce)
		}
		if c.db != nil && !c.noBootLock && ferr == nil && !fro && (berr != nil || bootAfterArmed(boot, e)) {
			// Rule A-boot (ruling R285 m-c): MySQL started after the arming
			// (or its start time cannot be read) and reads writable, beside a
			// candidate that may have opened: locked now, in this step, as the
			// observation round does; Rule K retries a failure.
			lock := c.lock
			if lock == nil {
				lock = func(ctx context.Context, db *sql.DB) error { _, err := CLILockWrites(ctx, db); return err }
			}
			if err := lock(ctx, c.db); err != nil {
				if c.warn != nil {
					c.warn("master restarted after a promote lock marker was armed: not locked", "err", err)
				}
			} else {
				fro = true
				if c.warn != nil {
					c.warn("master restarted after a promote lock marker was armed: candidate noted and master locked", "nonce", e.Nonce)
				}
			}
		}
		// A3: the note is durable, the entry goes.
		if err := pins.disarm(e.Nonce); err != nil && c.warn != nil {
			c.warn("armed promote lock marker entry not removed after the note", "nonce", e.Nonce, "err", err)
		}
	}
	if len(failed) > 0 {
		return &ArmedNoteError{UUIDs: failed, Dir: pins.dir, Err: firstErr,
			Read: c.db != nil && markerRead && ferr == nil && berr == nil}
	}
	return clearErr
}

// readBootDBFn is MySQL's start time (UNIX_TIMESTAMP() - Uptime) read on a
// session of db; tests replace it.
var readBootDBFn = func(ctx context.Context, db *sql.DB) (int64, error) {
	bctx, cancel := context.WithTimeout(ctx, markerStartTimeBudget)
	defer cancel()
	conn, err := db.Conn(bctx)
	if err != nil {
		return 0, fmt.Errorf("buka sambungan MySQL: %w", err)
	}
	defer conn.Close()
	return readBootEpoch(bctx, conn)
}

// bootAfterArmed reports whether MySQL's start time boot (unix seconds) is
// later than armedAt + armedBootSlack.
func bootAfterArmed(boot int64, e ArmedEntry) bool {
	return time.Unix(boot, 0).After(e.At.Add(armedBootSlack))
}

// refuseArmed is the conversion for an agent path that would make this
// server writable or lock it for another candidate (ruling R284 3.1, 3.2):
// P476 or P471 as refusals, nil otherwise (the caller's note refusal
// follows). master reads the marker (h); the caller holds the flock.
func (d *Driver) refuseArmed(ctx context.Context, h Host, master, exemptYoung bool) error {
	if d.pins == nil {
		return nil
	}
	if a := d.pins.ReadArmed(); a.Err == nil && len(a.Entries) == 0 {
		return nil
	}
	var db *sql.DB
	if master && h != nil {
		if odb, err := openAdmin(ctx, h); err == nil {
			defer odb.Close()
			db = odb
		}
	}
	return armedRefusal(convertArmed(ctx, d.pins, d.armedConvFor(db, exemptYoung)))
}

// armedConvFor is the conversion of an agent path: the marker read on db
// (nil: none), the driver's clock and log.
func (d *Driver) armedConvFor(db *sql.DB, exemptYoung bool) armedConv {
	return armedConv{db: db, exemptYoung: exemptYoung, now: d.now(), warn: d.warn,
		lock: func(ctx context.Context, db *sql.DB) error {
			_, err := d.lockWritesOn(ctx, db, waitLockWrites)
			return err
		}}
}

// refuseArmedOpen is the conversion and the note's refusal for a handler that
// holds no lock yet (mysql.setReadOnly{off} at its top, mysql.promote on the
// candidate): when an armed record or a note is on disk it takes the lock
// file's flock (never under muatBukaMu or promoteMu), converts every entry
// with no lock file (a pinned master's marker is read through h, when not
// nil), and answers P471, P476, then P462 or P466. Nothing on disk: nil, no
// flock.
func (d *Driver) refuseArmedOpen(ctx context.Context, h Host) error {
	if d.pins == nil {
		return nil
	}
	a, armedExists, _, noted := d.pins.ReadCandidateEvidence()
	if !noted && (!armedExists || (a.Err == nil && len(a.Entries) == 0)) {
		return nil
	}
	unflock, err := d.pins.flockLock()
	if err != nil {
		return &commands.ParamError{Msg: fmt.Sprintf("berkas kunci promosi tidak bisa dikunci untuk membaca daftar tanda kunci promote: %v", err)}
	}
	defer unflock()
	role, rerr := d.pins.roleErr()
	if err := d.refuseArmed(ctx, h, rerr != nil || role == roleMaster, true); err != nil {
		return err
	}
	return d.refuseUnderNote()
}

// armedRefusal is err as a refusal (bad_params): P471 and P476 as they are.
func armedRefusal(err error) error {
	if err == nil {
		return nil
	}
	return &commands.ParamError{Msg: err.Error()}
}

// ConvertArmedUnlockCLI is the conversion of root's unlock-master, after
// "ya" and under the flock the caller holds (ruling R292). db is this
// server's MySQL when the command reads it (a master, or a server held by
// lock-master): the marker, the flags and the start time are read there and
// the young-entry exemption applies as for lock-master (point 4); nil reads
// nothing and exempts nothing. Rule A-boot's lock is never sent here.
func ConvertArmedUnlockCLI(ctx context.Context, pins *Pins, db *sql.DB) error {
	return convertArmed(ctx, pins, armedConv{db: db, exemptYoung: db != nil, now: time.Now(), noBootLock: true})
}

// ---- the guard's observation round and Rule K (ruling R284 section 4) ----

// guardArmedRound is the guard's observation of the armed record and Rule K,
// every leftoverMarkerEvery on every role, from GuardTick under promoteMu,
// under the lock file's flock tried and never waited for (a busy round does
// not count).
func (d *Driver) guardArmedRound(ctx context.Context, h Host, now time.Time) {
	if d.pins == nil {
		return
	}
	d.markerLeftMu.Lock()
	next := d.armedNext
	d.markerLeftMu.Unlock()
	if now.Before(next) {
		return
	}
	unlock, ok, err := d.pins.tryFlockLock()
	if err != nil {
		d.warnLimited("armed promote lock markers: lock file flock cannot be tried", "err", err)
		return
	}
	if !ok {
		return
	}
	defer unlock()
	d.markerLeftMu.Lock()
	d.armedNext = now.Add(leftoverMarkerEvery)
	d.markerLeftMu.Unlock()
	mctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), markerBudget+markerStartTimeBudget+waitLockWrites+clientMargin)
	defer cancel()
	d.observeArmed(mctx, h, now)
	d.ruleK(mctx, h)
}

// observeArmed is section 4.1 for each entry with no lock file of its nonce.
// The caller holds the flock.
func (d *Driver) observeArmed(ctx context.Context, h Host, now time.Time) {
	a := d.pins.ReadArmed()
	if a.Err != nil || len(a.Entries) == 0 {
		// Unreadable: kept, said by the status (P476).
		d.setArmedNoteErr(nil)
		return
	}
	l, locked, lerr := d.pins.ReadLock()
	open := openArmed(a, l, locked, lerr)
	if len(open) == 0 {
		d.setArmedNoteErr(nil)
		return
	}
	// Only the entries old enough are looked at; nothing is read otherwise.
	var due []ArmedEntry
	for _, e := range open {
		if now.Sub(e.At) >= armedClearAge {
			due = append(due, e)
		}
	}
	if len(due) == 0 {
		return
	}
	open = due
	role, rerr := d.pins.roleErr()
	master := rerr != nil || role == roleMaster
	var db *sql.DB
	var uNonces []string
	markerOK, flagsOK, bootOK := false, false, false
	var ro bool
	var boot int64
	if master {
		var err error
		db, err = openAdmin(ctx, h)
		if err != nil {
			// MySQL cannot be reached: kept, the next round tries again.
			return
		}
		defer db.Close()
		rctx, rcancel := context.WithTimeout(ctx, markerStartTimeBudget)
		m, merr := readOwnMarkerFn(rctx, db)
		rcancel()
		shape, isShape := errors.AsType[*errMarkerShape](merr)
		switch _, none := merr.(errNoReplAccount); {
		case none:
			markerOK = true
		case merr == nil:
			markerOK = true
			if m.Kind == markerLock && m.Lease {
				uNonces = append(uNonces, m.Nonce)
			}
		case isShape && shape.whole:
			markerOK = true
			for _, lm := range shape.leaseMarkers() {
				uNonces = append(uNonces, lm.Nonce)
			}
		}
		// The flags and the start time only for an entry whose -u does not
		// stand (the leftover round handles the others).
		needed := false
		for _, e := range open {
			if !slices.Contains(uNonces, e.Nonce) {
				needed = true
			}
		}
		if markerOK && needed {
			if r, err := readFlagsRO(ctx, db); err == nil {
				ro, flagsOK = r, true
			}
			if b, err := readBootDBFn(ctx, db); err == nil {
				boot, bootOK = b, true
			}
		}
	}
	var noteErr error
	var failed []string
	for _, e := range open {
		if master {
			if !markerOK {
				// A marker that cannot be read: kept, retried.
				continue
			}
			if slices.Contains(uNonces, e.Nonce) {
				// Its -u stands: the leftover round (with Rule A-boot).
				continue
			}
			if flagsOK && !ro && bootOK && !bootAfterArmed(boot, e) {
				// A5: writable and not started since the arming: no
				// candidate can have opened.
				if err := d.pins.disarm(e.Nonce); err != nil {
					d.warnLimited("armed promote lock marker entry not removed", "nonce", e.Nonce, "err", err)
				} else {
					d.warn("armed promote lock marker entry removed: the master stayed writable", "nonce", e.Nonce)
				}
				continue
			}
		}
		if err := d.pins.noteDurable(e.UUID); err != nil {
			noteErr = err
			failed = append(failed, e.UUID)
			continue
		}
		d.warn("promote lock marker armed with no lock file: candidate noted", "candidate_uuid", e.UUID, "nonce", e.Nonce)
		if master && flagsOK && !ro {
			// Rule A-boot: MySQL started after the arming beside a candidate
			// that may have opened: locked now; Rule K retries a failure.
			if _, err := d.lockWritesOn(ctx, db, waitLockWrites); err != nil {
				d.warnLimited("master restarted after a promote lock marker was armed: not locked", "err", err)
			}
		}
		if err := d.pins.disarm(e.Nonce); err != nil {
			d.warnLimited("armed promote lock marker entry not removed after the note", "nonce", e.Nonce, "err", err)
		}
	}
	if noteErr != nil {
		d.setArmedNoteErr(noteErr)
		d.warnLimited("promote lock marker armed with no lock file: candidate not noted", "candidate_uuid", strings.Join(failed, ", "), "err", noteErr)
		return
	}
	d.setArmedNoteErr(nil)
}

// ruleK is Rule K (ruling R284 4.2): while the note stands, on every role,
// MySQL is kept read-only now and at its next start. The caller holds the
// flock, so a note that root's unlock-master removes inside its opening's hold
// is never read here after that opening.
func (d *Driver) ruleK(ctx context.Context, h Host) {
	if _, noted := d.pins.ReadLeftoverNote(); !noted {
		d.setRuleKErr(nil)
		return
	}
	db, err := openAdmin(ctx, h)
	if err != nil {
		d.setRuleKErr(err)
		return
	}
	defer db.Close()
	f, err := d.readLoadFlags(ctx, h, db)
	if err != nil {
		d.setRuleKErr(err)
		return
	}
	if f.lockedNow() && f.boots {
		d.setRuleKErr(nil)
		return
	}
	release, free, oerr := d.liftGate().tryGuard()
	defer release()
	switch {
	case oerr != nil:
		d.setRuleKErr(oerr)
		return
	case !free:
		// Another lift is held on purpose: this round is skipped.
		return
	}
	_, lerr := d.lockWritesOn(ctx, db, waitLockWrites)
	if lerr != nil {
		d.setRuleKErr(lerr)
		return
	}
	after, err := d.readLoadFlags(ctx, h, db)
	switch {
	case err != nil:
		d.setRuleKErr(err)
	case !after.lockedNow():
		d.setRuleKErr(errors.New("MySQL tidak menyalakan read_only dan super_read_only"))
	case !after.boots && after.filesErr != nil:
		d.setRuleKErr(after.filesErr)
	case !after.boots:
		d.setRuleKErr(errors.New(textLoadCauseNotRO))
	default:
		d.warn("server holding the leftover-candidate note locked read-only now and after a restart")
		d.setRuleKErr(nil)
	}
}

func (d *Driver) setArmedNoteErr(err error) {
	d.markerLeftMu.Lock()
	d.armedNoteErr = err
	d.markerLeftMu.Unlock()
}

func (d *Driver) setRuleKErr(err error) {
	d.markerLeftMu.Lock()
	d.ruleKErr = err
	d.markerLeftMu.Unlock()
}

// armedStatus are the status lines of the armed record and Rule K, read from
// the state now (ruling R284 3.6): P476 while the record cannot be read, P471
// while an entry with no lock file stands and the last note write for it
// failed, P475 while the note stands and Rule K failed.
func (d *Driver) armedStatus() []string {
	if d.pins == nil {
		return nil
	}
	d.markerLeftMu.Lock()
	noteErr, kErr := d.armedNoteErr, d.ruleKErr
	d.markerLeftMu.Unlock()
	var out []string
	a := d.pins.ReadArmed()
	switch {
	case a.Err != nil:
		out = append(out, TextP476(d.pins.path(ArmedMarkerFile), a.Err))
	case len(a.Entries) > 0 && noteErr != nil:
		l, locked, lerr := d.pins.ReadLock()
		var uuids []string
		for _, e := range openArmed(a, l, locked, lerr) {
			if !slices.Contains(uuids, e.UUID) {
				uuids = append(uuids, e.UUID)
			}
		}
		if len(uuids) > 0 {
			out = append(out, TextP471(uuids, d.pins.dir, noteErr))
		}
	}
	if kErr != nil {
		if n, noted := d.pins.ReadLeftoverNote(); noted {
			out = append(out, fmt.Sprintf(textP475Fmt, n.UUIDText(), kErr))
		}
	}
	return out
}
