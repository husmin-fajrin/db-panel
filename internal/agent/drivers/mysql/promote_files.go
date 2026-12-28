package mysql

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Files of a promotion (spec 5.1), beside the pins in the agent directory
// and written and read like them (writePin, readTrustedFile).
const (
	// LockFile is the promote lock: while it exists a pinned master is
	// not made writable from the panel (refusedByRole).
	LockFile = "promote-lock"
	// PromotedFile records the last promotion of this server to master.
	PromotedFile = "promoted"
	// PromotingFile marks a promotion about to open writes on this
	// replica: only with it does mysql.promote resume on a writable
	// server.
	PromotingFile = "promoting"
	// UsedNoncesFile lists, one per line, the lock nonces this server has
	// spent: the nonce of every promote record that ClearHoldAndPromoting
	// ended. It is written like a pin file and never pruned.
	UsedNoncesFile = "promote-used-nonces"
)

// LockFlockFile, beside LockFile, is flocked by every writer of the promote
// lock file (WriteLock, ClearLock, ForgetLockHost), in the agent and the
// CLI alike, so that a read-modify-write of the lock is never interleaved
// with another write. It is never removed.
const LockFlockFile = "promote-lock.flock"

// lockFlockWait bounds how long a writer of the promote lock file waits
// for another process's hold of LockFlockFile; past it the write fails
// and nothing is written. Tests shorten it.
var lockFlockWait = 10 * time.Second

// SeenFile is where the agent records the replicas that read this
// server's binary log (Driver.SeenPath overrides it). A variable only so
// the tests can point it away from the system's file.
var SeenFile = "/var/lib/dbpanel/replicas-seen"

// SeenPortsFile is where the agent records the ports those replicas
// reported (Driver.SeenPortsPath overrides it), one "<port> <RFC3339>"
// line per port. A variable only so the tests can point it away from the
// system's file.
var SeenPortsFile = "/var/lib/dbpanel/replica-ports-seen"

const (
	// maxRecordSize bounds what is read from the lock and the other small
	// records.
	maxRecordSize = 64 << 10
	// maxPromotedSize bounds the promotion record instead. It holds the new
	// master's gtid_executed and is written when writes are already open, so
	// its size must not fail a promote: this is far over what one message to
	// the panel carries (proto.MaxMessageBytes).
	maxPromotedSize = 16 << 20
	// maxSeenSize bounds what is read from the replicas-seen file.
	maxSeenSize = 1 << 20
	// seenDirMode is the mode of the directory RecordReplicasSeen creates.
	seenDirMode = 0o755
	// seenRefresh is how often RecordReplicas rewrites the file while the
	// same replicas stay connected, so their times (and the one-year
	// pruning) stay current.
	seenRefresh = 24 * time.Hour
	// maxSeenPorts is how many distinct replica ports the replica-ports
	// file holds at most (SA-4: a replica chooses its report_port). A port
	// past it is not recorded; the file is marked full (seenPortsFullTag)
	// and lockForPromote refuses until root clears it
	// ("dbpanel agent forget-replica-port semua").
	maxSeenPorts = 8
	// MaxReplicaPorts is maxSeenPorts for forget-replica-port's output.
	MaxReplicaPorts = maxSeenPorts
	// seenPortsFullTag starts the line of the replica-ports file that
	// marks it full, "penuh <RFC3339>" (an older agent skips the line).
	seenPortsFullTag = "penuh"
)

// errSeenPortsFull: a port was not recorded, the set is full. errSeenTrimmed:
// the oldest hosts left the replicas-seen file so that it stays readable.
// Either write did happen.
var (
	errSeenPortsFull = fmt.Errorf("port replika tidak masuk daftar: sudah ada %d port di daftar port replika", maxSeenPorts)
	errSeenTrimmed   = errors.New("host replika tertua dibuang dari daftar replika agar berkasnya tetap terbaca")
)

// PromoteLock is the promote lock: the server stays read-only for the
// promotion of Candidate until Deadline. Candidate "cli" is the lock root
// set with "dbpanel agent lock-master" and means no candidate: nothing
// automatic (the guard that ends an expired promotion included) ever
// unlocks or quarantines a server under such a lock; only "dbpanel agent
// unlock-master" removes it.
//
// Addr is the candidate's address that lockForPromote matched against a
// Binlog Dump thread: every later read of the candidate (the guard,
// mysql.unlockPromote, mysql.quarantine) dials it, never the name in
// Candidate again (lockAddr).
//
// Readable lists, as host:port, the other replicas lockForPromote could
// read with the candidate's account when it set the lock
// (readableAtLock): the guard keeps an expired lock while one of them
// cannot be read. A lock without it (an older agent's) lists none. Only
// "dbpanel agent forget-replica" removes an entry (ForgetLockHost).
//
// ReadableAt is where each Readable entry is read (R-202): the address
// that answered at lock time; the name stays what a certificate is
// verified against (dialAt). An entry without one (an older agent's
// lock) is read by its name.
type PromoteLock struct {
	Candidate string
	Addr      string
	Deadline  time.Time
	Readable  []string
	// ReadableAt maps a Readable entry (host:port) to the address
	// that answered when the lock was set; an older agent's lock has none.
	ReadableAt map[string]string
	// Unanswered lists the replica host:port pairs that did not answer when
	// the lock was set: they are read once more before the master opens
	// itself (readUnanswered). An older agent's lock has none. Only
	// "dbpanel agent forget-replica" removes an entry.
	Unanswered []UnansweredPeer
	// CandidateUUID is the candidate's server_uuid read when the lock was
	// set; "" in an older agent's lock.
	CandidateUUID string
	// Nonce and Boot are the nonce and the MySQL start time written into
	// the promote lock marker (promote_marker.go) together with this lock;
	// "" and 0 in an older agent's lock and in a lock-master lock.
	Nonce string
	Boot  int64

	// ClaimRule is 1 in a lock lockForPromote wrote under the lease and
	// claim rules (spec 6.1); 0 in an older agent's lock, which the opening
	// paths treat as claimed. LeaseConn and LeaseStart name the lease
	// session (its connection id and MySQL's start time when it was taken):
	// for texts and the CLI only, never an agent decision (an id is reused
	// after a restart).
	ClaimRule  int
	LeaseConn  uint64
	LeaseStart time.Time
	// OpenedAt is written under the flock before OpenWrites and means only
	// "the opening started"; OpenDone, written after OpenWrites succeeded, is
	// the one field that changes the guard's behaviour (spec 6.4).
	OpenedAt time.Time
	OpenDone time.Time
	// Claimed means the lease is no longer held (ClaimCause says why, ClaimHolder
	// who held the claim, for texts only).
	Claimed     bool
	ClaimedAt   time.Time
	ClaimCause  string
	ClaimHolder string
}

// UnansweredPeer is one replica pair that did not answer when the lock was
// set: Key is host:port as listed, Addrs the addresses tried (none when
// the name did not resolve).
type UnansweredPeer struct {
	Key   string   `json:"key"`
	Addrs []string `json:"addrs,omitempty"`
}

// lockAddr is the address the candidate of l is read at: Addr, else the
// host of Candidate when it is an IP address, else "" (no verified
// address: nothing reads the candidate).
func lockAddr(l PromoteLock) string {
	if l.Addr != "" {
		return l.Addr
	}
	if h, _, err := net.SplitHostPort(l.Candidate); err == nil && net.ParseIP(h) != nil {
		return h
	}
	return ""
}

// CLILockCandidate is the Candidate of a lock set by the local CLI.
const CLILockCandidate = "cli"

type lockJSON struct {
	Candidate string   `json:"candidate"`
	Addr      string   `json:"addr,omitempty"`
	Deadline  string   `json:"deadline"`
	Readable  []string `json:"readable,omitempty"`
	// ReadableAt (K32) is PromoteLock.ReadableAt as pairs sorted by key.
	// An older agent skips it and reads Readable by name.
	ReadableAt []lockPeerJSON `json:"readable_at,omitempty"`
	// Unanswered is PromoteLock.Unanswered; an older agent skips it.
	Unanswered []UnansweredPeer `json:"unanswered,omitempty"`
	// CandidateUUID is PromoteLock.CandidateUUID; an older agent skips it.
	CandidateUUID string `json:"candidate_uuid,omitempty"`
	// Nonce and Boot are PromoteLock.Nonce and Boot; an older agent skips them.
	Nonce string `json:"nonce,omitempty"`
	Boot  int64  `json:"boot,omitempty"`
	// The claim fields (PromoteLock); an older agent skips them.
	ClaimRule   int    `json:"claim_rule,omitempty"`
	LeaseConn   uint64 `json:"lease_conn,omitempty"`
	LeaseStart  string `json:"lease_start,omitempty"`
	OpenedAt    string `json:"opened_at,omitempty"`
	OpenDone    string `json:"open_done,omitempty"`
	Claimed     bool   `json:"claimed,omitempty"`
	ClaimedAt   string `json:"claimed_at,omitempty"`
	ClaimCause  string `json:"claim_cause,omitempty"`
	ClaimHolder string `json:"claim_holder,omitempty"`
}

// lockPeerJSON is one Readable entry (Key, host:port) and the address it
// is read at (Addr, an IP address).
type lockPeerJSON struct {
	Key  string `json:"key"`
	Addr string `json:"addr"`
}

// Promoted is the record of this server's promotion to master: when, how
// (Mode), the source it followed before, and its gtid_executed then.
type Promoted struct {
	At           time.Time
	Mode         string
	OldSource    string
	GTIDExecuted string
}

type promotedJSON struct {
	At           string `json:"at"`
	Mode         string `json:"mode"`
	OldSource    string `json:"old_source"`
	GTIDExecuted string `json:"gtid_executed"`
}

// Promoting is the marker of a promotion that passed its verification
// and is about to open writes (or did): its mode, the old master
// (host:port) and when.
//
// ConnID and Boot, when ConnID is not 0, name the MySQL connection the
// write-opening statements are (about to be) sent on and the mysqld
// instance it belongs to (its start time, instanceBoot; 0 when unknown);
// they are written before the first statement leaves (promote_open.go).
// A marker without them (an older agent's) is read as before.
//
// Opened is the "opened" mark: this agent itself saw read_only OFF as the
// outcome of its own write-opening statement (promote_open.go), or proved
// the promotion at a resume (checkResume). A marker with it is resumed at
// any age; without it only while younger than markerMaxAge. Every write of
// the hold record removes it (writeHold): a held server proves itself
// again through the verified path. An older agent's marker has none.
type Promoting struct {
	Mode      string
	OldSource string
	At        time.Time
	ConnID    uint64
	Boot      int64
	Opened    bool
	// Nonce is the lock nonce (16 lower-case hex) of the promote lock marker
	// this promotion was allowed by; "" for an emergency promote and for an
	// older agent's record.
	Nonce string
	// Rekeyed marks a record the re-key (rekeyRecord) moved to a new lock: it
	// has not yet passed a last read of the old master before the opening
	// statement. While set, every read applies the first-opening conditions to
	// Nonce (but the used-key test, the record's own key being spent by it).
	// Every record written for an opening is built without it, which clears
	// it. An older agent ignores the field and reads the record as one with a
	// key (the finishing rule, no start-time test); an older agent's rewrite
	// of the record drops the mark.
	Rekeyed bool
}

type promotingJSON struct {
	Mode      string `json:"mode"`
	OldSource string `json:"old_source"`
	At        string `json:"at"`
	ConnID    uint64 `json:"conn_id,omitempty"`
	Boot      int64  `json:"mysqld_boot,omitempty"`
	Opened    bool   `json:"opened,omitempty"`
	Nonce     string `json:"nonce,omitempty"`
	Rekeyed   bool   `json:"rekeyed,omitempty"`
}

// writePromotingFile writes the promote record's JSON (synced); tests
// wrap it.
var writePromotingFile = writeJSON

// WritePromoting writes the marker (synced to disk), replacing any, under
// recMu (hold.go).
func (p *Pins) WritePromoting(m Promoting) error {
	p.recMu.Lock()
	defer p.recMu.Unlock()
	return p.writePromoting(m)
}

// writePromoting is WritePromoting; the caller holds recMu.
func (p *Pins) writePromoting(m Promoting) error {
	// Never a nonce ReadPromoting refuses: it would leave a record nothing
	// can read back, on a server about to open writes.
	if m.Nonce != "" && !validNonce(m.Nonce) {
		return errors.New("nomor kunci tidak valid, catatan promote tidak ditulis")
	}
	return writePromotingFile(p.path(PromotingFile), promotingJSON{Mode: m.Mode, OldSource: m.OldSource, At: m.At.UTC().Format(time.RFC3339),
		ConnID: m.ConnID, Boot: m.Boot, Opened: m.Opened, Nonce: m.Nonce, Rekeyed: m.Rekeyed})
}

// MarkPromotingOpened rewrites the marker on file with Opened set
// (synced), under recMu, the lock the hold record's writes take: a hold
// write and the mark never cross. An error when there is no marker or it
// cannot be read or written; one already marked is left as it is.
func (p *Pins) MarkPromotingOpened() error {
	p.recMu.Lock()
	defer p.recMu.Unlock()
	m, ok, err := p.ReadPromoting()
	if err != nil {
		return fmt.Errorf("catatan promote tidak bisa dibaca: %w", err)
	}
	if !ok {
		return errors.New("tidak ada catatan promote untuk ditandai terbuka")
	}
	if m.Opened {
		return nil
	}
	m.Opened = true
	if err := p.writePromoting(m); err != nil {
		return fmt.Errorf("tanda terbuka pada catatan promote gagal ditulis: %w", err)
	}
	return nil
}

// errRekeyRecordChanged is RekeyPromoting finding the record gone or holding
// another key than the one being moved (rekeyRecord answers P366 for it).
var errRekeyRecordChanged = errors.New("catatan promote berubah selagi dipindahkan")

// RekeyPromoting rewrites the promote record's key from the key from to the
// key to (one synced file write, under recMu), only over a record that is on
// file, readable and still holds from: a record cleared or replaced meanwhile
// is never written back. Every other field is kept. The write's own error is
// returned as it is.
func (p *Pins) RekeyPromoting(from, to string) error {
	p.recMu.Lock()
	defer p.recMu.Unlock()
	m, ok, err := p.ReadPromoting()
	if err != nil {
		return fmt.Errorf("catatan promote tidak bisa dibaca: %w", err)
	}
	if !ok || m.Nonce != from {
		return errRekeyRecordChanged
	}
	m.Nonce, m.Rekeyed = to, true
	return p.writePromoting(m)
}

// ReadPromoting reads the marker; ok is false when there is none.
func (p *Pins) ReadPromoting() (Promoting, bool, error) {
	var v promotingJSON
	ok, err := readJSON(p.path(PromotingFile), &v)
	if err != nil || !ok {
		return Promoting{}, false, err
	}
	at, err := time.Parse(time.RFC3339, v.At)
	if err != nil || v.OldSource == "" {
		return Promoting{}, false, fmt.Errorf("%s tidak valid", p.path(PromotingFile))
	}
	if v.Nonce != "" && !validNonce(v.Nonce) {
		return Promoting{}, false, fmt.Errorf("%s tidak valid: nomor kunci rusak", p.path(PromotingFile))
	}
	return Promoting{Mode: v.Mode, OldSource: v.OldSource, At: at, ConnID: v.ConnID, Boot: v.Boot, Opened: v.Opened, Nonce: v.Nonce, Rekeyed: v.Rekeyed}, true, nil
}

// validNonce reports whether s is a lock nonce: 16 lower-case hex digits.
func validNonce(s string) bool {
	if len(s) != 16 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// errUsedNoncesUnreadable: the used-nonce list was read but a line does not
// parse (never a failed write, never another read failure). Its text is the cause; callers that
// have a state-true operator text for it (textUsedNoncesUnreadable) use it.
type errUsedNoncesUnreadable struct {
	path  string
	cause error
}

func (e *errUsedNoncesUnreadable) Error() string { return e.cause.Error() }
func (e *errUsedNoncesUnreadable) Unwrap() error { return e.cause }

// errPromoteRecordUnreadable: the promote record exists but cannot be read
// (ClearHoldAndPromoting). Its text is the cause.
type errPromoteRecordUnreadable struct{ cause error }

func (e *errPromoteRecordUnreadable) Error() string { return e.cause.Error() }
func (e *errPromoteRecordUnreadable) Unwrap() error { return e.cause }

// textUsedNoncesUnreadable (P327, not in the spec) is the text for a
// used-nonce list that cannot be read, where the step that met it stopped
// before changing anything further and can be repeated: the file.
const textUsedNoncesUnreadable = "daftar nomor kunci promote yang sudah terpakai di server ini (berkas %s) tidak terbaca, " +
	"jadi langkah ini dihentikan dan catatan promote dibiarkan seperti adanya. Yang sudah berjalan tidak dibatalkan. " +
	"Di server ini sebagai root: buka berkas itu, hapus hanya baris yang rusak (baris yang benar berisi tepat 16 huruf " +
	"atau angka: 0-9 dan a-f), jangan hapus berkasnya dan jangan hapus baris yang benar, lalu ulangi langkah yang tadi gagal"

// usedNoncesText is err as P327 when it is an unreadable used-nonce list,
// else err itself.
func usedNoncesText(err error) error {
	var u *errUsedNoncesUnreadable
	if errors.As(err, &u) {
		return &commands.ParamError{Msg: fmt.Sprintf(textUsedNoncesUnreadable, u.path)}
	}
	return err
}

// textPromoteRecordUnreadAfterPromote is P328: the promote record cannot be
// read after the promote finished and the old master's marker cannot be read
// either, so nothing is removed. Arguments: the record file, why it cannot be
// read, the old master (host:port), why its marker cannot be read.
const textPromoteRecordUnreadAfterPromote = `promote ke server ini sudah tuntas dan server ini sudah master yang bisa ditulis, tetapi catatan promote di server ini (berkas %s) tidak bisa dibaca (%v), dan master lama %s tidak bisa dibaca (%s) untuk memastikan tanda kuncinya tidak lagi menunjuk server ini; catatan itu dibiarkan dan tidak ada yang dibatalkan. Bila master lama itu menyala lagi: tekan "Ulangi dari tahap ini" di halaman pekerjaan promote ini. Bila master lama itu tidak akan menyala lagi: di server ini sebagai root, pindahkan berkas itu ke luar direktori agent (jangan hapus isinya), lalu tekan "Ulangi dari tahap ini"`

// textPromoteRecordUnreadAfterPromoteNotWritable is P365 (not in the spec): P328
// on the "already promoted" answer when this server's two read-only flags were
// not both read OFF, so "bisa ditulis" is not claimed. Same arguments, same
// exits as P328 (the repeat button on the promote job page).
const textPromoteRecordUnreadAfterPromoteNotWritable = `promote ke server ini sudah tuntas dan server ini sudah master, tetapi sekarang belum terbukti bisa ditulis (read_only atau super_read_only menyala, atau tidak terbaca). Catatan promote di server ini (berkas %s) tidak bisa dibaca (%v), dan master lama %s tidak bisa dibaca (%s) untuk memastikan tanda kuncinya tidak lagi menunjuk server ini; catatan itu dibiarkan dan tidak ada yang dibatalkan. Bila master lama itu menyala lagi: tekan "Ulangi dari tahap ini" di halaman pekerjaan promote ini. Bila master lama itu tidak akan menyala lagi: di server ini sebagai root, pindahkan berkas itu ke luar direktori agent (jangan hapus isinya), lalu tekan "Ulangi dari tahap ini"`

// textPromoteRecordUnreadSetRole is P329: set-role master met a promote
// record it cannot read; the role is written, both records stay. Arguments:
// the record file, why it cannot be read.
const textPromoteRecordUnreadSetRole = `Peran server ini sudah master, tetapi catatan promote di server ini (berkas %s) tidak bisa dibaca (%v), jadi catatan itu dan catatan tahan dibiarkan. Sebagai root di server ini: pindahkan berkas itu ke luar direktori agent (jangan hapus isinya; simpan untuk administrator), lalu jalankan lagi: sudo dbpanel agent set-role master`

// textPromoteRecordUnreadSettle is P334: the settle of a rebuilt server met a
// promote record it cannot read; the pin stays quarantined and both records
// stay. Arguments: the record file, why it cannot be read.
const textPromoteRecordUnreadSettle = `Data server ini sudah disalin ulang, tetapi catatan promote lama di server ini (berkas %s) tidak bisa dibaca (%v), jadi server ini tetap dipin karantina dan catatan itu dibiarkan. Sebagai root di server ini: pindahkan berkas itu ke luar direktori agent (jangan hapus isinya; simpan untuk administrator), lalu ulangi pekerjaan yang tadi gagal: tekan "Ulangi dari tahap ini" di halaman pekerjaan itu, atau mulai lagi dari halaman server ini dengan tombol yang tadi dipakai ("Bangun ulang sebagai replika" atau "Resync ulang")`

// textRoleWrittenClearFailed is P335 (not in the spec): set-role master wrote
// the role and then could not finish removing the records (a used-nonce list
// that cannot be read, a file that cannot be removed). %v is the cause, which
// names its own exit.
const textRoleWrittenClearFailed = "Peran server ini sudah master, tetapi menghapus catatan promote dan catatan tahan belum selesai: %v"

// textRoleWrittenRerun ends P335 for a cause that names no exit of its own (a
// record that could not be removed or a list that could not be written): the
// same command runs the clearing again (Pins.SetRole on a master pin does).
const textRoleWrittenRerun = "\nSetelah penyebabnya diperbaiki, jalankan lagi: sudo dbpanel agent set-role master"

// RoleWrittenError is a failure of set-role master after the role was
// written; its text starts by saying so, so a caller prints it as it is.
type RoleWrittenError struct{ Err error }

func (e *RoleWrittenError) Error() string {
	text := fmt.Sprintf(textRoleWrittenClearFailed, e.Err)
	// P327 (a ParamError) carries its own repair step.
	var own *commands.ParamError
	if errors.As(e.Err, &own) {
		return text
	}
	return text + textRoleWrittenRerun
}
func (e *RoleWrittenError) Unwrap() error { return e.Err }

// PromoteRecordKeptError is the refusal of a step that met a promote record
// it cannot read and left both records as they were (P329, P334). Its text
// is the whole operator text; callers print it without a prefix.
type PromoteRecordKeptError struct{ Msg string }

func (e *PromoteRecordKeptError) Error() string { return e.Msg }

// writeUsedNoncesFile writes the list (synced, replaced by rename); tests
// wrap it.
var writeUsedNoncesFile = writePin

// nonceUsedHook runs in NonceUsed between its two reads; tests replace it.
var nonceUsedHook = func() {}

// maxUsedNoncesSize is the soft cap: a new nonce is USED (a record write, a
// rekey) only while the list stays within it. maxUsedNoncesHard is the hard
// cap: the most the list is ever read at, and the most the cleanup of a
// promote record may grow it to, so a list filled up to the soft cap can
// never stop a cleanup from recording its nonce. The list is never pruned
// (the replay defence), and an unreadable or over-hard-cap list is an error,
// never "nonce not used".
const (
	maxUsedNoncesSize = 1 << 20
	maxUsedNoncesHard = 8 << 20
)

// usedNonceEntry is the size of one listed nonce with its line break.
const usedNonceEntry = 17

// UsedNoncesAtCap reports whether using one more nonce would pass the soft
// cap (the list as written, plus one entry, over maxUsedNoncesSize). A list
// that cannot be read, or is over the hard cap, is an error, never false.
func (p *Pins) UsedNoncesAtCap() (bool, error) {
	list, err := p.readUsedNonces()
	if err != nil {
		return false, err
	}
	return (len(list)+1)*usedNonceEntry > maxUsedNoncesSize, nil
}

// readUsedNonces reads the used-nonce list; a missing file is an empty list.
// A file that exists but cannot be read, or holds anything but nonces one
// per line, is an error, never an empty list.
func (p *Pins) readUsedNonces() ([]string, error) {
	path := p.path(UsedNoncesFile)
	content, ok, err := readTrustedFile(path, maxUsedNoncesHard)
	if err != nil {
		// Not a parse failure: readTrustedFile's own message names its fix.
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	var out []string
	for _, line := range strings.Split(content, "\n") {
		if line == "" {
			continue
		}
		if !validNonce(line) {
			return nil, &errUsedNoncesUnreadable{path: path, cause: fmt.Errorf("%s tidak valid: baris bukan nomor kunci", path)}
		}
		out = append(out, line)
	}
	return out, nil
}

// NonceUsed reports whether nonce is spent on this server: it is the nonce
// of the promote record on file or is in the used-nonce list. A record or a
// list that exists but cannot be read is an error, never "not used".
func (p *Pins) NonceUsed(nonce string) (bool, error) {
	if !validNonce(nonce) {
		return false, errors.New("nomor kunci kosong atau rusak, tidak bisa diperiksa terpakai atau tidak")
	}
	// The record first, then the list: ClearHoldAndPromoting adds the nonce
	// to the list (one atomic file replace) before it deletes the record, so
	// a record found gone was spent into the list already and a clear that
	// runs between the two reads cannot make a spent nonce read as unused.
	m, ok, err := p.ReadPromoting()
	if err != nil {
		return false, err
	}
	if ok && m.Nonce != "" && m.Nonce == nonce {
		return true, nil
	}
	nonceUsedHook()
	list, err := p.readUsedNonces()
	if err != nil {
		return false, err
	}
	return slices.Contains(list, nonce), nil
}

// addUsedNonce is addUsedNonceUpTo at the soft cap: it is for using a new
// nonce (rekey).
func (p *Pins) addUsedNonce(nonce string) error {
	return p.addUsedNonceUpTo(nonce, maxUsedNoncesSize)
}

// addUsedNonceUpTo appends nonce to the used-nonce list (written like a pin
// file, synced); one already listed is left as it is. A list that cannot be
// read, or would pass limit, is an error and nothing is written. The cleanup
// of a promote record passes maxUsedNoncesHard.
func (p *Pins) addUsedNonceUpTo(nonce string, limit int) error {
	if !validNonce(nonce) {
		return errors.New("nomor kunci rusak, tidak dicatat sebagai terpakai")
	}
	list, err := p.readUsedNonces()
	if err != nil {
		return err
	}
	if slices.Contains(list, nonce) {
		return nil
	}
	list = append(list, nonce)
	body := strings.Join(list, "\n")
	if len(body)+1 > limit {
		return fmt.Errorf("%s penuh: tidak bisa menambah nomor", p.path(UsedNoncesFile))
	}
	return writeUsedNoncesFile(p.path(UsedNoncesFile), body)
}

// LiveRecord is the live promote record of the old master oldSource
// (host:port, compared case-insensitively): the record exists, names
// oldSource, this server's role is replica, and no Promoted record names
// the same old source with At equal or later than the record's. A record,
// Promoted file or role that cannot be read is an error, never false.
func (p *Pins) LiveRecord(oldSource string) (Promoting, bool, error) {
	m, ok, err := p.ReadPromoting()
	if err != nil || !ok {
		return Promoting{}, false, err
	}
	if !strings.EqualFold(m.OldSource, oldSource) {
		return Promoting{}, false, nil
	}
	role, err := p.roleErr()
	if err != nil {
		return Promoting{}, false, err
	}
	if role != roleReplica {
		return Promoting{}, false, nil
	}
	pr, ok, err := p.ReadPromoted()
	if err != nil {
		return Promoting{}, false, err
	}
	if ok && strings.EqualFold(pr.OldSource, m.OldSource) && !pr.At.Before(m.At) {
		return Promoting{}, false, nil
	}
	return m, true, nil
}

// ClearPromoting removes the marker; none is not an error. It takes
// recMu (hold.go).
func (p *Pins) ClearPromoting() error {
	p.recMu.Lock()
	defer p.recMu.Unlock()
	return p.clearPromoting()
}

// clearPromoting is ClearPromoting; the caller holds recMu.
func (p *Pins) clearPromoting() error {
	return removeFile(p.path(PromotingFile))
}

// flockLock takes LockFlockFile for one write of the promote lock file;
// it returns the function that releases it.
func (p *Pins) flockLock() (unlock func(), err error) {
	return flockFile(context.Background(), p.path(LockFlockFile), lockFlockWait, "kunci berkas kunci promosi")
}

// tryFlockLock takes LockFlockFile without waiting: ok is false when another
// holder has it (the lease guard skips its round). The lease guard never
// waits for the flock.
func (p *Pins) tryFlockLock() (unlock func(), ok bool, err error) {
	path := p.path(LockFlockFile)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, false, fmt.Errorf("kunci berkas kunci promosi %s: %w", path, err)
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		switch {
		case err == nil:
			return func() { f.Close() }, true, nil
		case errors.Is(err, syscall.EINTR):
			continue
		case errors.Is(err, syscall.EWOULDBLOCK):
			f.Close()
			return nil, false, nil
		}
		f.Close()
		return nil, false, fmt.Errorf("kunci berkas kunci promosi %s: %w", path, err)
	}
}

// LockFlockCLI is flockLock for the CLI, which is another process: it takes
// LockFlockFile and returns the function that releases it. The CLI holds it
// from its step 2 of unlock-master through the opening (spec 6.4), and the
// lease guard skips its rounds meanwhile.
func (p *Pins) LockFlockCLI() (unlock func(), err error) { return p.flockLock() }

// WriteLock writes the promote lock, replacing any, under LockFlockFile;
// when the flock cannot be had nothing is written.
func (p *Pins) WriteLock(l PromoteLock) error {
	if l.Candidate == "" || l.Deadline.IsZero() {
		return errors.New("kunci promosi butuh kandidat dan tenggat")
	}
	unlock, err := p.flockLock()
	if err != nil {
		return err
	}
	defer unlock()
	return p.writeLockFile(l)
}

// WriteLockIfNone writes the promote lock l only when there is none, the
// check and the write in one critical section under LockFlockFile (FR-14):
// a lock written meanwhile by another writer (lockForPromote) is returned
// with written false and kept.
func (p *Pins) WriteLockIfNone(l PromoteLock) (cur PromoteLock, written bool, err error) {
	return p.WriteLockIfNoneMarked(l, nil)
}

// afterLockMarker runs in WriteLockIfNoneMarked between mark and the write
// of the lock file, inside the flock; tests replace it.
var afterLockMarker = func() {}

// WriteLockIfNoneMarked is WriteLockIfNone with mark run first, in the same
// hold of LockFlockFile, once it is known that no lock stands: mark writes
// the promote lock marker and sets l.Nonce and l.Boot, and the lock file
// follows at once. mark returns an undo (may be nil) that runs, still
// inside the flock, when the lock file write then fails: it puts the marker
// back to dbp-nobody (best effort, its own error is the undo's to log). When
// mark fails nothing is written and its error is returned with written
// false; the marker it may have left on the server is mark's to repair. Nothing that takes LockFlockFile
// (markNobodyIfUnlocked, the guard, the CLI) can run between the marker
// and the lock file.
func (p *Pins) WriteLockIfNoneMarked(l PromoteLock, mark func(*PromoteLock) (undo func(), err error)) (cur PromoteLock, written bool, err error) {
	if l.Candidate == "" || l.Deadline.IsZero() {
		return PromoteLock{}, false, errors.New("kunci promosi butuh kandidat dan tenggat")
	}
	unlock, err := p.flockLock()
	if err != nil {
		return PromoteLock{}, false, err
	}
	defer unlock()
	cur, ok, err := p.ReadLock()
	if err != nil || ok {
		return cur, false, err
	}
	var undo func()
	if mark != nil {
		var err error
		if undo, err = mark(&l); err != nil {
			return PromoteLock{}, false, err
		}
		afterLockMarker()
	}
	if err := p.writeNewLockFile(l); err != nil {
		// A lock that stands keeps its marker: the two go together.
		var stands *LockStandsUnsyncedError
		if undo != nil && !errors.As(err, &stands) {
			undo()
		}
		return PromoteLock{}, false, err
	}
	return l, true, nil
}

// writeNewLockFile is writeLockFile where no lock stood. A file that was
// renamed into place but not synced is removed again, so that "not locked"
// stays true; when it cannot be removed the error is a
// *LockStandsUnsyncedError. The caller holds LockFlockFile.
func (p *Pins) writeNewLockFile(l PromoteLock) error {
	err := p.writeLockFile(l)
	if !errors.Is(err, ErrUnsynced) {
		return err
	}
	if rerr := p.removeLockFile(); rerr != nil && !errors.Is(rerr, ErrUnsynced) {
		return &LockStandsUnsyncedError{Err: errors.Join(err, rerr)}
	}
	return err
}

// writeLockFile writes l to the lock file; the caller holds LockFlockFile.
func (p *Pins) writeLockFile(l PromoteLock) error {
	if err := lockWriteHook(!l.OpenedAt.IsZero(), !l.OpenDone.IsZero()); err != nil {
		return err
	}
	var at []lockPeerJSON
	for _, k := range slices.Sorted(maps.Keys(l.ReadableAt)) {
		at = append(at, lockPeerJSON{Key: k, Addr: l.ReadableAt[k]})
	}
	return writeJSON(p.path(LockFile), lockJSON{Candidate: l.Candidate, Addr: l.Addr, Deadline: l.Deadline.UTC().Format(time.RFC3339),
		Readable: l.Readable, ReadableAt: at, Unanswered: l.Unanswered, CandidateUUID: l.CandidateUUID, Nonce: l.Nonce, Boot: l.Boot,
		ClaimRule: l.ClaimRule, LeaseConn: l.LeaseConn, LeaseStart: formatLockTime(l.LeaseStart),
		OpenedAt: formatLockTime(l.OpenedAt), OpenDone: formatLockTime(l.OpenDone), Claimed: l.Claimed,
		ClaimedAt: formatLockTime(l.ClaimedAt), ClaimCause: l.ClaimCause, ClaimHolder: cutText(l.ClaimHolder, maxClaimHolder)})
}

// maxClaimHolder bounds ClaimHolder in the lock file: it is for texts only.
const maxClaimHolder = 200

// formatLockTime is t as the lock file keeps it; "" for the zero time.
func formatLockTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// parseLockTime reads what formatLockTime wrote.
func parseLockTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	return time.Parse(time.RFC3339, s)
}

// validClaimCause reports whether c is "" or one of the three causes.
func validClaimCause(c string) bool {
	return c == "" || c == claimCauseClaimed || c == claimCauseLeaseLost || c == claimCauseRestart
}

// ReadLock reads the promote lock; ok is false when there is none. A lock
// file that cannot be trusted or parsed is an error.
func (p *Pins) ReadLock() (PromoteLock, bool, error) {
	var v lockJSON
	ok, err := readJSON(p.path(LockFile), &v)
	if err != nil || !ok {
		return PromoteLock{}, false, err
	}
	d, err := time.Parse(time.RFC3339, v.Deadline)
	var at map[string]string
	for _, e := range v.ReadableAt {
		if e.Key == "" || net.ParseIP(e.Addr) == nil {
			err = fmt.Errorf("readable_at %q -> %q", e.Key, e.Addr)
			break
		}
		if at == nil {
			at = map[string]string{}
		}
		at[e.Key] = e.Addr
	}
	for _, u := range v.Unanswered {
		if u.Key == "" || slices.ContainsFunc(u.Addrs, func(a string) bool { return net.ParseIP(a) == nil }) {
			err = fmt.Errorf("unanswered %q -> %q", u.Key, u.Addrs)
			break
		}
	}
	var leaseStart, openedAt, openDone, claimedAt time.Time
	for _, f := range []struct {
		s   string
		dst *time.Time
	}{{v.LeaseStart, &leaseStart}, {v.OpenedAt, &openedAt}, {v.OpenDone, &openDone}, {v.ClaimedAt, &claimedAt}} {
		if t, terr := parseLockTime(f.s); terr != nil {
			err = terr
		} else {
			*f.dst = t
		}
	}
	if err != nil || v.Candidate == "" || (v.Addr != "" && net.ParseIP(v.Addr) == nil) ||
		(v.Nonce != "" && !validNonce(v.Nonce)) || v.Boot < 0 ||
		v.ClaimRule < 0 || v.ClaimRule > 1 || !validClaimCause(v.ClaimCause) || len(v.ClaimHolder) > 4*maxClaimHolder {
		return PromoteLock{}, false, fmt.Errorf("%s tidak valid; master tetap dikunci. Periksa berkas itu: "+
			"sudo dbpanel agent unlock-master menghapusnya dan membuka MySQL tanpa memeriksa kandidat atau replika mana pun, "+
			"jadi pastikan dulu tidak ada replika yang sudah menjadi master", p.path(LockFile))
	}
	return PromoteLock{Candidate: v.Candidate, Addr: v.Addr, Deadline: d, Readable: v.Readable, ReadableAt: at, Unanswered: v.Unanswered,
		CandidateUUID: v.CandidateUUID, Nonce: v.Nonce, Boot: v.Boot,
		ClaimRule: v.ClaimRule, LeaseConn: v.LeaseConn, LeaseStart: leaseStart, OpenedAt: openedAt, OpenDone: openDone,
		Claimed: v.Claimed, ClaimedAt: claimedAt, ClaimCause: v.ClaimCause, ClaimHolder: v.ClaimHolder}, true, nil
}

// afterForgetRead runs in ForgetLockHost between reading the lock and
// writing it back; tests replace it.
var afterForgetRead = func() {}

// ForgetLockHost removes every entry of host (any port; names compare
// case-insensitively) from the readable replicas of the promote lock,
// with its recorded address (ReadableAt), and from the replicas that did
// not answer (Unanswered), in the same write, and reports
// how many entries went. Without a lock, or an entry of host, nothing is
// written. The read and the write are one critical section under
// LockFlockFile: no other writer's lock is overwritten, and a lock removed
// meanwhile is not written back.
func (p *Pins) ForgetLockHost(host string) (removed int, err error) {
	if _, ok, err := p.ReadLock(); err != nil || !ok {
		return 0, err
	}
	unlock, err := p.flockLock()
	if err != nil {
		return 0, err
	}
	defer unlock()
	l, ok, err := p.ReadLock()
	if err != nil || !ok {
		return 0, err
	}
	afterForgetRead()
	of := func(e string) bool {
		h, _, err := net.SplitHostPort(e)
		return err == nil && strings.EqualFold(h, host)
	}
	kept := slices.DeleteFunc(slices.Clone(l.Readable), of)
	keptAt := maps.Clone(l.ReadableAt)
	maps.DeleteFunc(keptAt, func(k, _ string) bool { return of(k) })
	silent := slices.DeleteFunc(slices.Clone(l.Unanswered), func(u UnansweredPeer) bool { return of(u.Key) })
	removed = len(l.Readable) - len(kept) + len(l.Unanswered) - len(silent)
	if removed == 0 && len(keptAt) == len(l.ReadableAt) {
		return 0, nil
	}
	l.Readable, l.ReadableAt, l.Unanswered = kept, keptAt, silent
	if err := p.writeLockFile(l); err != nil {
		return 0, err
	}
	return removed, nil
}

// ClearLock removes the promote lock under LockFlockFile; no lock is not
// an error. When the flock cannot be had the lock stays.
func (p *Pins) ClearLock() error {
	if _, err := os.Lstat(p.path(LockFile)); errors.Is(err, os.ErrNotExist) {
		// An earlier removal may not have reached the disk.
		if err := syncDirPresent(p.dir); err != nil {
			return fmt.Errorf("hapus %s: %w: %w", p.path(LockFile), ErrUnsynced, err)
		}
		return nil
	}
	unlock, err := p.flockLock()
	if err != nil {
		return err
	}
	defer unlock()
	return p.removeLockFile()
}

// removeLockFile removes the promote lock file; the caller holds
// LockFlockFile. None is not an error.
func (p *Pins) removeLockFile() error {
	if err := lockRemoveHook(); err != nil {
		return err
	}
	return removeFile(p.path(LockFile))
}

// ClearCandidateLock removes the promote lock when it holds a candidate
// (a planned promotion's lock), under LockFlockFile, the read and the
// removal in one critical section; it reports whether one went. A
// lock-master lock (CLILockCandidate) is root's own and stays, and so
// does a file that cannot be read (it may be one): neither is an error.
// It opens nothing, and is called only where the lock is proved stale
// (R113): PromoteToMaster (this server has just become the master of its
// own promotion, I-1) and settleRebuilt (its data was replaced under
// root's approval). A role change never calls it; root removes such a
// lock on a server that is not a master with unlock-master, which asks
// first (ClearCandidateLockOf).
func (p *Pins) ClearCandidateLock() (cleared bool, err error) {
	if _, err := os.Lstat(p.path(LockFile)); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	cleared, err = p.clearCandidateLockThen(nil)
	// Not reported as removed while the removal is not on disk.
	return cleared && !errors.Is(err, ErrUnsynced), err
}

// clearCandidateLockThen is ClearCandidateLock under one flock hold that
// also runs after (when not nil) with the removed lock's nonce ("" when no
// lock went).
func (p *Pins) clearCandidateLockThen(after func(removedNonce string) error) (cleared bool, err error) {
	unlock, err := p.flockLock()
	if err != nil {
		return false, err
	}
	defer unlock()
	return p.clearCandidateLockFlocked(after)
}

// clearCandidateLockFlocked is clearCandidateLockThen for a caller that
// holds the flock (and then Pins.mu: the armed record's clears of
// PromoteToMaster, A7, and settleRebuilt, A6, ruling R284), in that order.
func (p *Pins) clearCandidateLockFlocked(after func(removedNonce string) error) (cleared bool, err error) {
	nonce := ""
	// A removal that is done but not synced does not stop after: the file is
	// gone, and a later call would not know which lock it was.
	var unsynced error
	l, ok, rerr := p.ReadLock()
	if rerr == nil && ok && l.Candidate != CLILockCandidate {
		if err := removeFile(p.path(LockFile)); err != nil {
			if !errors.Is(err, ErrUnsynced) {
				return false, err
			}
			unsynced = err
		}
		cleared, nonce = true, l.Nonce
	} else if rerr == nil && !ok {
		// An earlier removal may not have reached the disk.
		if err := syncDirPresent(p.dir); err != nil {
			unsynced = fmt.Errorf("hapus %s: %w: %w", p.path(LockFile), ErrUnsynced, err)
		}
	}
	if after != nil {
		if err := after(nonce); err != nil {
			return cleared, errors.Join(unsynced, err)
		}
	}
	return cleared, unsynced
}

// ClearCandidateLockOf removes the promote lock when it is still l, a
// candidate's lock (same candidate and deadline), under LockFlockFile, the
// read and the removal in one critical section; it reports whether it
// went. Another lock, a lock-master lock, a file that cannot be read or
// none is left as it is (removed false, no error). It opens nothing: it
// is unlock-master's on a server that is not a master (R113), once root
// was asked about l.
func (p *Pins) ClearCandidateLockOf(l PromoteLock) (removed bool, err error) {
	if l.Candidate == CLILockCandidate {
		return false, nil
	}
	unlock, err := p.flockLock()
	if err != nil {
		return false, err
	}
	defer unlock()
	cur, ok, err := p.ReadLock()
	if err != nil || !ok || cur.Candidate != l.Candidate || !cur.Deadline.Equal(l.Deadline) {
		return false, nil
	}
	if err := p.removeLockFile(); err != nil {
		return false, err
	}
	return true, nil
}

// ClearCLILockOf removes the promote lock when it is still l, a lock-master
// lock (CLILockCandidate, same deadline), under LockFlockFile, the read and
// the removal in one critical section; it reports whether it went. Another
// lock, a candidate's lock, a file that cannot be read or none is left as it
// is (removed false, no error). It opens nothing: it is unlock-master's on a
// server pinned replica or quarantined, once root was asked about l. Such a
// server is kept read-only by its role (the panel's mysql.setReadOnly{off}
// is refused there, and a quarantined server is locked by the guard) and
// never by this file, which only the guard of a pinned master reads.
func (p *Pins) ClearCLILockOf(l PromoteLock) (removed bool, err error) {
	if l.Candidate != CLILockCandidate {
		return false, nil
	}
	unlock, err := p.flockLock()
	if err != nil {
		return false, err
	}
	defer unlock()
	cur, ok, err := p.ReadLock()
	if err != nil || !ok || cur.Candidate != CLILockCandidate || !cur.Deadline.Equal(l.Deadline) {
		return false, nil
	}
	if err := p.removeLockFile(); err != nil {
		return false, err
	}
	return true, nil
}

// WritePromoted writes the promotion record, replacing any.
func (p *Pins) WritePromoted(pr Promoted) error {
	return writeJSONMax(p.path(PromotedFile), promotedJSON{At: pr.At.UTC().Format(time.RFC3339), Mode: pr.Mode,
		OldSource: pr.OldSource, GTIDExecuted: pr.GTIDExecuted}, maxPromotedSize)
}

// ReadPromoted reads the promotion record; ok is false when there is none.
func (p *Pins) ReadPromoted() (Promoted, bool, error) {
	var v promotedJSON
	ok, err := readJSONMax(p.path(PromotedFile), &v, maxPromotedSize)
	if err != nil || !ok {
		return Promoted{}, false, err
	}
	at, err := time.Parse(time.RFC3339, v.At)
	if err != nil {
		return Promoted{}, false, fmt.Errorf("%s tidak valid: %v", p.path(PromotedFile), err)
	}
	return Promoted{At: at, Mode: v.Mode, OldSource: v.OldSource, GTIDExecuted: v.GTIDExecuted}, true, nil
}

func writeJSON(path string, v any) error { return writeJSONMax(path, v, maxRecordSize) }

// writeJSONMax is writeJSON for a record of at most max bytes.
func writeJSONMax(path string, v any, max int) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	// Never a record readJSON refuses to read back (SA-4).
	if len(b) > max {
		return fmt.Errorf("%s tidak ditulis: %d byte, lebih dari %d yang bisa dibaca kembali", path, len(b), max)
	}
	return writePin(path, string(b))
}

func readJSON(path string, v any) (bool, error) { return readJSONMax(path, v, maxRecordSize) }

// readJSONMax is readJSON for a record of at most max bytes.
func readJSONMax(path string, v any, max int) (bool, error) {
	content, ok, err := readTrustedFile(path, max)
	if err != nil || !ok {
		return false, err
	}
	if err := json.Unmarshal([]byte(content), v); err != nil {
		return false, fmt.Errorf("%s tidak valid: %v", path, err)
	}
	return true, nil
}

// seenCutoff is the oldest time a replica stays in the replicas-seen file
// without being seen again: a year before now.
func seenCutoff(now time.Time) time.Time { return now.AddDate(-1, 0, 0) }

// RecordReplicasSeen merges hosts, seen at now, into the replicas-seen
// file at path: one line per host, "<host> <RFC3339>", with each host's
// newest time. Entries older than a year are dropped. The file's
// directory is created when missing.
func RecordReplicasSeen(path string, hosts []string, now time.Time) error {
	seen, err := readSeen(path)
	if err != nil {
		return err
	}
	for _, h := range hosts {
		if !validSeenHost(h) {
			continue
		}
		if t, ok := seen[h]; !ok || now.After(t) {
			seen[h] = now
		}
	}
	cutoff := seenCutoff(now)
	maps.DeleteFunc(seen, func(_ string, t time.Time) bool { return t.Before(cutoff) })
	return writeSeen(path, seen)
}

// seenLine is a host's line of the replicas-seen file, without its newline.
func seenLine(h string, t time.Time) string { return h + " " + t.UTC().Format(time.RFC3339) }

// writeSeen writes seen to the replicas-seen file at path, one
// "<host> <RFC3339>" line per host, sorted, creating its directory when
// missing. A file readSeen would refuse (over maxSeenSize) is never
// written: the oldest hosts are dropped first, and errSeenTrimmed says so
// once the smaller file is written.
func writeSeen(path string, seen map[string]time.Time) error {
	size := 0
	for h, t := range seen {
		size += len(seenLine(h, t)) + 1
	}
	trimmed := 0
	if size > maxSeenSize {
		byAge := slices.SortedFunc(maps.Keys(seen), func(a, b string) int {
			if c := seen[a].Compare(seen[b]); c != 0 {
				return c
			}
			return strings.Compare(a, b)
		})
		for _, h := range byAge {
			if size <= maxSeenSize {
				break
			}
			size -= len(seenLine(h, seen[h])) + 1
			delete(seen, h)
			trimmed++
		}
	}
	var lines []string
	for _, h := range slices.Sorted(maps.Keys(seen)) {
		lines = append(lines, seenLine(h, seen[h]))
	}
	if err := os.MkdirAll(filepath.Dir(path), seenDirMode); err != nil {
		return fmt.Errorf("buat %s: %w", filepath.Dir(path), err)
	}
	if err := writePin(path, strings.Join(lines, "\n")); err != nil {
		return err
	}
	if trimmed > 0 {
		return fmt.Errorf("%s: %w (%d host)", path, errSeenTrimmed, trimmed)
	}
	return nil
}

// ForgetReplica removes host (names compare case-insensitively) from the
// replicas-seen file at path and reports whether it was there; the other
// hosts keep their times. Without the host nothing is written.
func ForgetReplica(seenPath, host string) (bool, error) {
	seen, err := readSeen(seenPath)
	if err != nil {
		return false, err
	}
	n := len(seen)
	maps.DeleteFunc(seen, func(h string, _ time.Time) bool { return strings.EqualFold(h, host) })
	if len(seen) == n {
		return false, nil
	}
	return true, writeSeen(seenPath, seen)
}

// ReplicaSeen reports whether host (exactly) is in the replicas-seen file
// at path; no file is false.
func ReplicaSeen(path, host string) (bool, error) {
	seen, err := readSeen(path)
	if err != nil {
		return false, err
	}
	_, ok := seen[host]
	return ok, nil
}

// readSeen parses the replicas-seen file; lines it cannot parse are
// skipped (the next write drops them).
func readSeen(path string) (map[string]time.Time, error) {
	seen := map[string]time.Time{}
	content, ok, err := readTrustedFile(path, maxSeenSize)
	if err != nil || !ok {
		return seen, err
	}
	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		host, ts, ok := strings.Cut(strings.TrimSpace(sc.Text()), " ")
		if !ok || !validSeenHost(host) {
			continue
		}
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(ts))
		if err != nil {
			continue
		}
		if old, ok := seen[host]; !ok || t.After(old) {
			seen[host] = t
		}
	}
	return seen, nil
}

// validSeenHost refuses what no host name holds: spaces, control characters
// and format characters (direction marks), which would show root another host
// than the one meant.
func validSeenHost(h string) bool {
	return h != "" && len(h) <= 255 && !strings.ContainsFunc(h, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	})
}

// seenPath is SeenPath, or SeenFile when it is empty.
func (d *Driver) seenPath() string {
	if d.SeenPath != "" {
		return d.SeenPath
	}
	return SeenFile
}

// RecordReplicaPortsSeen merges ports (1..65535; others are ignored), seen
// at now, into the replica-ports file at path: one line per port,
// "<port> <RFC3339>", sorted, with each port's newest time. Entries older
// than a year are dropped. At most maxSeenPorts ports are kept: a new port
// past them is not recorded, the file is marked full (a "penuh <RFC3339>"
// line, kept until ForgetReplicaPort clears it or it is a year old) and
// the error wraps errSeenPortsFull, after the write. The file's directory
// is created when missing.
func RecordReplicaPortsSeen(path string, ports []int, now time.Time) error {
	seen, fullAt, err := readSeenPortsFull(path)
	if err != nil {
		return err
	}
	cutoff := seenCutoff(now)
	maps.DeleteFunc(seen, func(_ int, t time.Time) bool { return t.Before(cutoff) })
	if fullAt.Before(cutoff) {
		fullAt = time.Time{}
	}
	dropped := false
	for _, p := range ports {
		if !validSeenPort(p) {
			continue
		}
		t, ok := seen[p]
		switch {
		case ok && now.After(t):
			seen[p] = now
		case !ok && len(seen) >= maxSeenPorts:
			dropped = true
		case !ok:
			seen[p] = now
		}
	}
	if dropped && now.After(fullAt) {
		fullAt = now
	}
	if err := writeSeenPorts(path, seen, fullAt); err != nil {
		return err
	}
	if dropped {
		return fmt.Errorf("%s: %w", path, errSeenPortsFull)
	}
	return nil
}

// writeSeenPorts writes the replica-ports file at path: seen, sorted, and
// the full mark when fullAt is set, creating its directory when missing.
func writeSeenPorts(path string, seen map[int]time.Time, fullAt time.Time) error {
	var lines []string
	for _, p := range slices.Sorted(maps.Keys(seen)) {
		lines = append(lines, strconv.Itoa(p)+" "+seen[p].UTC().Format(time.RFC3339))
	}
	if !fullAt.IsZero() {
		lines = append(lines, seenPortsFullTag+" "+fullAt.UTC().Format(time.RFC3339))
	}
	if err := os.MkdirAll(filepath.Dir(path), seenDirMode); err != nil {
		return fmt.Errorf("buat %s: %w", filepath.Dir(path), err)
	}
	return writePin(path, strings.Join(lines, "\n"))
}

// ForgetReplicaPort removes port from the replica-ports file at path and
// reports whether it was there. Without a change nothing is written. The
// port of a replica connected now is recorded again by the agent's next
// round. ForgetUnusedReplicaPorts is "semua".
func ForgetReplicaPort(path string, port int) (bool, error) {
	seen, fullAt, err := readSeenPortsFull(path)
	if err != nil {
		return false, err
	}
	if _, ok := seen[port]; !ok {
		return false, nil
	}
	delete(seen, port)
	return true, writeSeenPorts(path, seen, fullAt)
}

// portsGone reports whether the replica-ports file at path lost one of
// ports and is not marked full: root's forget-replica-port ran since the
// agent last wrote it. An unreadable file says nothing.
func portsGone(path string, ports []int) bool {
	seen, fullAt, err := readSeenPortsFull(path)
	if err != nil || !fullAt.IsZero() {
		return false
	}
	return slices.ContainsFunc(ports, func(p int) bool {
		_, ok := seen[p]
		return !ok && validSeenPort(p)
	})
}

// ReplicaPortsFull reports whether the replica-ports file at path is marked
// full: lockForPromote refuses then.
func ReplicaPortsFull(path string) (bool, error) {
	_, fullAt, err := readSeenPortsFull(path)
	return !fullAt.IsZero(), err
}

// readSeenPorts parses the replica-ports file; lines it cannot parse (and
// ports outside 1..65535) are skipped, a missing file is empty.
func readSeenPorts(path string) (map[int]time.Time, error) {
	seen, _, err := readSeenPortsFull(path)
	return seen, err
}

// readSeenPortsFull is readSeenPorts with the time the file was marked
// full (zero: not full).
func readSeenPortsFull(path string) (map[int]time.Time, time.Time, error) {
	seen := map[int]time.Time{}
	var fullAt time.Time
	content, ok, err := readTrustedFile(path, maxSeenSize)
	if err != nil || !ok {
		return seen, fullAt, err
	}
	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		field, ts, ok := strings.Cut(strings.TrimSpace(sc.Text()), " ")
		if !ok {
			continue
		}
		if field == seenPortsFullTag {
			if t, err := time.Parse(time.RFC3339, strings.TrimSpace(ts)); err == nil && t.After(fullAt) {
				fullAt = t
			}
			continue
		}
		port, err := strconv.Atoi(field)
		if err != nil || !validSeenPort(port) {
			continue
		}
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(ts))
		if err != nil {
			continue
		}
		if old, ok := seen[port]; !ok || t.After(old) {
			seen[port] = t
		}
	}
	return seen, fullAt, nil
}

func validSeenPort(p int) bool { return p >= 1 && p <= 65535 }

// seenPortsPath is SeenPortsPath; else replica-ports-seen beside SeenPath
// (so a test that moves SeenPath never touches the system's file); else
// SeenPortsFile.
func (d *Driver) seenPortsPath() string {
	switch {
	case d.SeenPortsPath != "":
		return d.SeenPortsPath
	case d.SeenPath != "":
		return filepath.Join(filepath.Dir(d.SeenPath), filepath.Base(SeenPortsFile))
	}
	return SeenPortsFile
}

// recordSeen records hosts and ports in their files at now, under seenMu.
// Each file is written only when its set differs from what this driver
// last wrote to it, or that write is seenRefresh old (the ports file also
// when it lost one of them, portsGone); an empty set writes nothing. A set whose write failed is tried again at the next call.
func (d *Driver) recordSeen(hosts []string, ports []int, now time.Time) error {
	hosts, ports = slices.Sorted(slices.Values(hosts)), slices.Sorted(slices.Values(ports))
	d.seenMu.Lock()
	defer d.seenMu.Unlock()
	var errs []error
	if len(hosts) > 0 && (!slices.Equal(hosts, d.seenHosts) || now.Sub(d.seenAt) >= seenRefresh) {
		err := RecordReplicasSeen(d.seenPath(), hosts, now)
		if err != nil {
			errs = append(errs, err)
		}
		// Trimmed is written too: not rewritten every round.
		if err == nil || errors.Is(err, errSeenTrimmed) {
			d.seenHosts, d.seenAt = hosts, now
		}
	}
	if len(ports) > 0 && (!slices.Equal(ports, d.seenPorts) || now.Sub(d.seenPortsAt) >= seenRefresh ||
		portsGone(d.seenPortsPath(), ports)) {
		err := RecordReplicaPortsSeen(d.seenPortsPath(), ports, now)
		if err != nil {
			errs = append(errs, err)
		}
		if err == nil || errors.Is(err, errSeenPortsFull) {
			d.seenPorts, d.seenPortsAt = ports, now
		}
	}
	return errors.Join(errs...)
}

// observeReplicas reads the hosts (processlist) and ports (SHOW REPLICAS) of
// the replicas connected to db's server now and records them (recordSeen)
// with the hosts of also (a replica's address this agent matched against a
// Binlog Dump thread a moment ago), returning what it saw. A SHOW REPLICAS
// failure is logged (once per distinct message) and the hosts are recorded
// all the same; a processlist that cannot be read still records also.
// Without a replica nothing is read further and nothing written.
func (d *Driver) observeReplicas(ctx context.Context, db *sql.DB, now time.Time, also ...string) ([]string, []int, error) {
	hosts, err := binlogDumpHosts(ctx, db)
	if err != nil {
		// The processlist cannot be read: the hosts of also are recorded
		// all the same.
		if len(also) == 0 {
			return nil, nil, err
		}
		hosts = slices.Compact(slices.Sorted(slices.Values(also)))
		return hosts, nil, errors.Join(err, d.recordSeen(hosts, nil, now))
	}
	for _, h := range also {
		if !slices.Contains(hosts, h) {
			hosts = append(hosts, h)
		}
	}
	if len(hosts) == 0 {
		return nil, nil, nil
	}
	ports, perr := replicaPorts(ctx, db)
	if perr != nil {
		// At most once a minute, however often the error flips (FR-11).
		d.warnLimited("replica ports not read; recording the hosts only", "err", perr)
	}
	return hosts, ports, d.recordSeen(hosts, ports, now)
}

// RecordReplicas records the hosts and ports of the replicas reading this
// server's binary log now in the replicas-seen and replica-ports files
// (monitor.ReplicaRecorder, run by the guard loop). It does nothing without
// MySQL, a stored account, or such a replica, and writes a file only when
// its set changed since this driver's last write or that write is
// seenRefresh old.
func (d *Driver) RecordReplicas(ctx context.Context, now time.Time) error {
	_, err := d.recordReplicasNow(ctx, now)
	return err
}

// recordReplicasNow is RecordReplicas with the counts it saw.
func (d *Driver) recordReplicasNow(ctx context.Context, now time.Time) (proto.RecordReplicasResult, error) {
	var res proto.RecordReplicasResult
	h, err := d.host()
	if errors.Is(err, ErrNoHost) {
		return res, nil
	}
	if err != nil {
		return res, err
	}
	db, err := h.Open(ctx)
	if errors.Is(err, ErrNotConnected) {
		return res, nil
	}
	if err != nil {
		return res, err
	}
	defer db.Close()
	hosts, ports, err := d.observeReplicas(ctx, db, now)
	res.Hosts, res.Ports = len(hosts), len(ports)
	return res, err
}

// registerRecordReplicas registers mysql.recordReplicas: it takes no
// parameters and only makes the agent observe its replicas now. The agent
// never accepts replica hosts or ports from the panel.
func (d *Driver) registerRecordReplicas(reg *commands.Registry) {
	reg.Register("mysql.recordReplicas", func(ctx context.Context, params json.RawMessage) (any, error) {
		var extra map[string]json.RawMessage
		if len(bytes.TrimSpace(params)) > 0 {
			if err := json.Unmarshal(params, &extra); err != nil || len(extra) > 0 {
				return nil, &commands.ParamError{Msg: "mysql.recordReplicas tidak menerima parameter"}
			}
		}
		return d.recordReplicasNow(ctx, d.now())
	})
}

// textLockStandsUnsynced is P767: a new promote lock whose file is not surely
// on disk and could not be removed.
const textLockStandsUnsynced = "kunci promosi berlaku, tetapi belum tentu tersimpan ke disk dan berkasnya tidak bisa dihapus lagi (%v): " +
	"selama berkas itu ada agent menjaga master ini terkunci, dan kunci itu bisa hilang bila listrik padam. Periksa disk server ini; " +
	"untuk membuka jalankan: sudo dbpanel agent unlock-master"

// LockStandsUnsyncedError is a new lock file that stands, may not be on disk
// and could not be removed again.
type LockStandsUnsyncedError struct{ Err error }

func (e *LockStandsUnsyncedError) Error() string { return fmt.Sprintf(textLockStandsUnsynced, e.Err) }

func (e *LockStandsUnsyncedError) Unwrap() error { return e.Err }
