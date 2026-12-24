package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// FormerReplicaFile is the record "this server was a replica" (spec 5.1,
// E2), beside the pins and written and read like them (writePin,
// readTrustedFile). Only root's set-role master and PromoteToMaster remove
// it; no panel command and no other set-role does.
const FormerReplicaFile = "former-replica"

// textFormerReplicaNotWritten is P419: the record could not be written, so
// mysql.releaseRole or mysql.resetReplica is refused and nothing changed.
const textFormerReplicaNotWritten = "catatan bekas replika tidak bisa ditulis di server ini (%v), jadi perintah ini ditolak dan tidak ada yang diubah: replikasi dan peran server ini tetap seperti sebelumnya. Perbaiki sebabnya (lihat log agent), lalu ulangi langkah ini dari panel"

// FormerReplica is the content of FormerReplicaFile.
type FormerReplica struct {
	// Source is the host:port read when the record was written; "" is
	// allowed.
	Source string
	At     time.Time
	// CandidateUUID is set only when unlock-master removed a claimed lock
	// (P392d).
	CandidateUUID string
	// Older are the masters this server followed before Source, by their
	// pins: set-role master names them too (SourceUnknown: one more, whose
	// pin could not be read). WriteFormerReplica keeps them; nothing but
	// the removal of the record ends them.
	Older         []string
	SourceUnknown bool
	// Origin says what this server was when the source it is recorded with
	// was pinned; ReplacedBy goes with OriginOldMaster.
	Origin     RecordOrigin
	ReplacedBy string
	// Released: the record counts as evidence even when it names no server:
	// mysql.releaseRole or mysql.resetReplica wrote it, or it was evidence
	// before its mark became doubtful.
	Released bool
	// channel: a replication channel was seen as the record is written.
	channel bool
}

// RecordOrigin is what a former-replica record knows of this server's past.
// It decides the words root and the panel read: only a replica's data is a
// copy of another master.
type RecordOrigin string

const (
	// OriginUnmarked: an agent before the mark wrote the record, whether for
	// a replica or for an old master.
	OriginUnmarked RecordOrigin = ""
	// OriginReplica is written on proof only: replication was configured on
	// this server, or a channel was seen while it was pinned replica. Only
	// then is its data called a copy.
	OriginReplica RecordOrigin = "replica"
	// OriginOldMaster: this server was the master, was quarantined after
	// ReplacedBy had become master, and followed no server since.
	OriginOldMaster RecordOrigin = "old_master"
	// OriginUnclear: nothing proves that this server ever followed another
	// one, whatever its pins say.
	OriginUnclear RecordOrigin = "unclear"
)

// namesNone reports whether fr names no other server at all.
func (fr FormerReplica) namesNone() bool {
	return fr.Source == "" && fr.CandidateUUID == "" && len(fr.Older) == 0 && !fr.SourceUnknown && fr.ReplacedBy == ""
}

// noteOnly: fr holds nothing but OriginUnclear, which is no evidence of
// anything by itself.
func (fr FormerReplica) noteOnly() bool {
	return fr.Origin == OriginUnclear && !fr.Released && fr.namesNone()
}

// maxOlderSources bounds Older (the record has a size limit); one more
// drops the oldest and sets SourceUnknown.
const maxOlderSources = 20

// addOlder adds src to fr.Older unless it is there, or is fr.Source.
func (fr *FormerReplica) addOlder(src string) {
	same := func(s string) bool { return strings.EqualFold(s, src) }
	if src == "" || same(fr.Source) || slices.ContainsFunc(fr.Older, same) {
		return
	}
	fr.Older = append(slices.Clone(fr.Older), src)
	if n := len(fr.Older) - maxOlderSources; n > 0 {
		fr.Older, fr.SourceUnknown = fr.Older[n:], true
	}
}

type formerReplicaJSON struct {
	Source        string   `json:"source,omitempty"`
	At            string   `json:"at"`
	CandidateUUID string   `json:"candidate_uuid,omitempty"`
	Older         []string `json:"older,omitempty"`
	SourceUnknown bool     `json:"source_unknown,omitempty"`
	Origin        string   `json:"origin,omitempty"`
	ReplacedBy    string   `json:"replaced_by,omitempty"`
	Released      bool     `json:"released,omitempty"`
}

// writeFormerReplicaFile writes the record (synced, atomically); tests wrap
// it.
var writeFormerReplicaFile = writeJSON

// WriteFormerReplica writes the record. The masters on file stay: without a
// Source the one on file is kept, and another one moves to Older. Without a
// CandidateUUID it keeps the one on file (P392d: the candidate that claimed a
// removed lock; only root's set-role master ends that evidence; the master
// followed since is named beside it, evidenceFilesLocked), and an old
// record that cannot be read is refused rather than replaced. What the record
// on file says of this server's past (Origin) stays too, an unmarked one
// included: only a quarantine of a master, or a replication channel seen on a
// server pinned replica (over an unmarked record), replaces it. An error means nothing was
// recorded.
func (p *Pins) WriteFormerReplica(fr FormerReplica) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.writeFormerReplicaLocked(fr)
}

// writeFormerReplicaLocked is WriteFormerReplica; the caller holds mu.
func (p *Pins) writeFormerReplicaLocked(fr FormerReplica) error {
	if fr.Source != "" {
		if _, _, err := ParseSource(fr.Source); err != nil {
			return err
		}
	}
	if fr.CandidateUUID != "" && !gtidUUIDRe.MatchString(fr.CandidateUUID) {
		return fmt.Errorf("uuid kandidat tidak valid: %q", fr.CandidateUUID)
	}
	old, has, err := p.readFormerReplicaLocked()
	if err != nil {
		return err
	}
	switch {
	case !has, fr.Origin == OriginOldMaster:
	case old.Origin == OriginUnmarked && (fr.channel || fr.Origin == OriginUnclear):
	default:
		fr.Origin, fr.ReplacedBy = old.Origin, old.ReplacedBy
	}
	fr.Released = fr.Released || old.Released
	if fr.CandidateUUID == "" {
		fr.CandidateUUID = old.CandidateUUID
	}
	if fr.Source == "" {
		fr.Source = old.Source
	}
	added := fr.Older
	fr.Older, fr.SourceUnknown = nil, fr.SourceUnknown || old.SourceUnknown
	for _, src := range slices.Concat(old.Older, []string{old.Source}, added) {
		fr.addOlder(src)
	}
	// Evidence stays evidence: a doubtful mark over an unmarked record that
	// names no server would otherwise leave a mere note.
	if has && !old.noteOnly() && fr.noteOnly() {
		fr.Released = true
	}
	return p.putFormerReplicaLocked(fr)
}

// putFormerReplicaLocked writes fr as it is. The caller holds mu.
func (p *Pins) putFormerReplicaLocked(fr FormerReplica) error {
	return writeFormerReplicaFile(p.path(FormerReplicaFile), formerReplicaJSON{
		Source: fr.Source, At: fr.At.UTC().Format(time.RFC3339), CandidateUUID: strings.ToLower(fr.CandidateUUID),
		Older: fr.Older, SourceUnknown: fr.SourceUnknown, Origin: string(fr.Origin), ReplacedBy: fr.ReplacedBy, Released: fr.Released})
}

// noteFollows records that this server now follows its source: replication
// was configured on it, so an old master's own data is replaced. It is the
// proof the record keeps (the replica pin alone is none).
func (p *Pins) noteFollows() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	fr, has, err := p.readFormerReplicaLocked()
	if err != nil || has && fr.Origin == OriginReplica {
		return err
	}
	return p.proveFollowsLocked(fr, has)
}

// proveFollowsLocked writes the proof into fr (has: fr is the record on
// file). Without a record one is written only beside a source pin, which is
// evidence already: the proof never refuses anything by itself. Nor does it
// remove evidence: a record that names no server goes only if it was a mere
// note. The caller holds mu.
func (p *Pins) proveFollowsLocked(fr FormerReplica, has bool) error {
	src, hasSrc, err := readPinFile(p.path(SourceFile))
	if err != nil || !hasSrc || !validSource(src) {
		src = ""
	}
	if !has {
		if src == "" {
			return nil
		}
		fr = FormerReplica{At: time.Now()}
	}
	note := has && fr.noteOnly()
	fr.Origin, fr.ReplacedBy = OriginReplica, ""
	if fr.namesNone() {
		if src == "" && note {
			return p.removeFormerReplicaLocked()
		}
		fr.Source = src
	}
	return p.putFormerReplicaLocked(fr)
}

// noteChannelObserved is the health report's: a replication channel was seen.
// On a server pinned replica it proves that the server follows one, which
// covers replicas configured before the proof was recorded. It only settles a
// record that says nothing (none, or an unmarked one): what this agent has
// recorded as doubtful or as an old master stays.
func (p *Pins) noteChannelObserved() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.reload(); err != nil || p.role != roleReplica {
		return err
	}
	fr, has, err := p.readFormerReplicaLocked()
	if err != nil || has && fr.Origin != OriginUnmarked {
		return err
	}
	return p.proveFollowsLocked(fr, has)
}

// ChannelProves reports whether a replication channel seen now is proof that
// this server's data is a copy: the record says so already, or the server is
// pinned replica and nothing recorded says otherwise.
func (p *Pins) ChannelProves() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.reload() != nil {
		return false
	}
	fr, has, err := p.readFormerReplicaLocked()
	switch {
	case err != nil:
		return false
	case has && fr.Origin != OriginUnmarked:
		return fr.Origin == OriginReplica
	}
	return p.role == roleReplica
}

// distrustMarkOnMasterLocked is SetRole's: while the role on file is master,
// a replica mark is left over (the role was written by hand, a removal failed,
// or a health report raced set-role master) and this server may have taken
// writes since. The record is kept as evidence, now doubtful. An unreadable
// record stays as it is. The caller holds mu.
func (p *Pins) distrustMarkOnMasterLocked() error {
	was, _, err := readPinFile(p.path(RoleFile))
	if err != nil || was != roleMaster {
		return nil
	}
	fr, has, err := p.readFormerReplicaLocked()
	if err != nil || !has || fr.Origin != OriginReplica {
		return nil
	}
	fr.Origin = OriginUnclear
	// Without a server name only Released keeps it from being a mere note.
	fr.Released = fr.Released || fr.namesNone()
	return p.putFormerReplicaLocked(fr)
}

// noteReplicaUnprovenLocked is SetRole's: root pins replica a server that is
// pinned master or quarantined, which copies nothing to it. An unreadable
// record stays: it is evidence as it is. The caller holds mu.
func (p *Pins) noteReplicaUnprovenLocked() error {
	was, _, err := readPinFile(p.path(RoleFile))
	if err != nil || was != roleMaster && was != roleQuarantined {
		return nil
	}
	if fr, has, err := p.readFormerReplicaLocked(); err != nil || has && fr.Origin != OriginUnmarked {
		return nil
	}
	return p.writeFormerReplicaLocked(FormerReplica{At: time.Now(), Origin: OriginUnclear})
}

// textSourceNotRecorded is P513: the pinned source, the record's file, why.
const textSourceNotRecorded = "sumber yang dipin sekarang (%[1]s) tidak bisa dicatat ke %[2]s (%[3]v), jadi pin server ini tidak diubah. " +
	"Perbaiki sebabnya, lalu jalankan perintah ini lagi. Bila isi berkas itu rusak: salin dulu alamat dan server_uuid yang masih terbaca di dalamnya " +
	"(server itu tidak boleh masih dipakai aplikasi bila server ini kelak dijadikan master), jalankan sudo mv %[2]s %[2]s.rusak, lalu ulangi perintah ini"

// recordSourceLocked puts the pinned source on record before the pin is
// removed (next "") or replaced by next, so that set-role master still names
// it. It reads the pin itself, whatever the other files hold: a pin that
// cannot be read is recorded as unknown, never taken for none. An error means
// that the pin must stay. The caller holds mu.
func (p *Pins) recordSourceLocked(next string) error {
	src, has, err := readPinFile(p.path(SourceFile))
	if err == nil && !has {
		return nil
	}
	// A pin, the replica role included, proves no following.
	fr := FormerReplica{At: time.Now(), Origin: OriginUnclear}
	if err == nil {
		_, _, err = ParseSource(src)
	}
	shown := src
	switch {
	case err != nil:
		shown, fr.SourceUnknown = "alamatnya tidak terbaca", true
	case next == "":
		fr.Source = src
	case strings.EqualFold(src, next):
		return nil
	default:
		fr.Older = []string{src}
	}
	if err := p.writeFormerReplicaLocked(fr); err != nil {
		return fmt.Errorf(textSourceNotRecorded, shown, p.path(FormerReplicaFile), err)
	}
	return nil
}

// ReadFormerReplica reads the record; ok is false when there is none. A
// file that cannot be trusted or read back is an error, never "none".
func (p *Pins) ReadFormerReplica() (FormerReplica, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.readFormerReplicaLocked()
}

// readFormerReplicaLocked is ReadFormerReplica; the caller holds mu.
func (p *Pins) readFormerReplicaLocked() (FormerReplica, bool, error) {
	var v formerReplicaJSON
	ok, err := readJSON(p.path(FormerReplicaFile), &v)
	if err != nil || !ok {
		return FormerReplica{}, false, err
	}
	at, err := time.Parse(time.RFC3339, v.At)
	if err != nil {
		return FormerReplica{}, false, fmt.Errorf("%s tidak valid: %v", p.path(FormerReplicaFile), err)
	}
	if v.Source != "" {
		if _, _, err := ParseSource(v.Source); err != nil {
			return FormerReplica{}, false, fmt.Errorf("%s tidak valid: %v", p.path(FormerReplicaFile), err)
		}
	}
	if v.CandidateUUID != "" && !gtidUUIDRe.MatchString(v.CandidateUUID) {
		return FormerReplica{}, false, fmt.Errorf("%s tidak valid: uuid kandidat %q", p.path(FormerReplicaFile), v.CandidateUUID)
	}
	for _, src := range v.Older {
		if _, _, err := ParseSource(src); err != nil {
			return FormerReplica{}, false, fmt.Errorf("%s tidak valid: %v", p.path(FormerReplicaFile), err)
		}
	}
	fr := FormerReplica{Source: v.Source, At: at, CandidateUUID: strings.ToLower(v.CandidateUUID),
		Older: v.Older, SourceUnknown: v.SourceUnknown, Released: v.Released}
	switch origin := RecordOrigin(v.Origin); origin {
	case OriginReplica, OriginUnclear:
		fr.Origin = origin
	case OriginOldMaster:
		if _, _, err := ParseSource(v.ReplacedBy); err != nil {
			return FormerReplica{}, false, fmt.Errorf("%s tidak valid: %v", p.path(FormerReplicaFile), err)
		}
		fr.Origin, fr.ReplacedBy = origin, v.ReplacedBy
	}
	return fr, true, nil
}

// removeFormerReplicaLocked removes the record (and syncs the directory);
// none is not an error. The caller holds mu.
func (p *Pins) removeFormerReplicaLocked() error {
	path := p.path(FormerReplicaFile)
	if err := removeFile(path); err != nil {
		return err
	}
	if err := syncDir(p.dir); err != nil {
		return fmt.Errorf("hapus %s: %w", path, err)
	}
	return nil
}

// EvidenceKind says which evidence of a former replica was found (spec
// 5.1). The constants are in precedence order: Kind is the first present.
type EvidenceKind int

const (
	EvidenceNone        EvidenceKind = iota
	EvidenceChannel                  // E3: a replication channel exists now
	EvidenceUnreadable               // P392e: evidence that could not be read counts as present
	EvidenceClaimedLock              // E2 with CandidateUUID (P392d)
	EvidenceSourcePin                // E1
	EvidenceRecord                   // E2
	EvidenceForeignGTID              // E4
)

// ReplicaEvidence is what readEvidence found.
type ReplicaEvidence struct {
	Kind          EvidenceKind
	Source        string    // E1 pin or E2 source; for P392d the pin, else the record's
	At            time.Time // E2
	CandidateUUID string    // P392d
	Err           error     // EvidenceUnreadable
	// Origin is OriginOldMaster (with ReplacedBy) or OriginUnclear when
	// nothing proves that this server was a replica; "" otherwise (and for a
	// claimed lock or unreadable evidence without a record).
	Origin     RecordOrigin
	ReplacedBy string
}

// Has reports whether any evidence is present, unreadable included.
func (e ReplicaEvidence) Has() bool { return e.Kind != EvidenceNone }

// firstEvidence is the one of a and b that comes first in the order of the
// kinds; none ranks last.
func firstEvidence(a, b ReplicaEvidence) ReplicaEvidence {
	if a.Kind == EvidenceNone || (b.Kind != EvidenceNone && b.Kind < a.Kind) {
		return b
	}
	return a
}

func unreadableEvidence(err error) ReplicaEvidence {
	return ReplicaEvidence{Kind: EvidenceUnreadable, Err: err}
}

// foreignGTID reports whether gtidExecuted holds a transaction of a server
// other than selfUUID. A set that cannot be parsed is an error.
func foreignGTID(gtidExecuted, selfUUID string) (bool, error) {
	set, err := parseGTIDSet(gtidExecuted)
	if err != nil {
		return false, err
	}
	if len(set) == 0 {
		return false, nil
	}
	self := strings.ToLower(strings.TrimSpace(selfUUID))
	if !gtidUUIDRe.MatchString(self) {
		return false, fmt.Errorf("server_uuid tidak valid: %q", selfUUID)
	}
	for key := range set {
		uuid, _, _ := strings.Cut(key, ":")
		if uuid != self {
			return true, nil
		}
	}
	return false, nil
}

// mysqlEvidenceInput is what MySQL says that bears on the evidence.
type mysqlEvidenceInput struct {
	HasChannel, ReadOnly bool
	GTIDExecuted         string
	ServerUUID           string
}

// evidenceFromMySQL is the one rule for E3 and E4 (F8), used by readEvidence
// and Bootstrap: a channel is E3; foreign GTIDs count (E4) only while
// read_only is ON. A GTID set that cannot be judged is EvidenceUnreadable
// and the error.
func evidenceFromMySQL(in mysqlEvidenceInput) (ReplicaEvidence, error) {
	if in.HasChannel {
		return ReplicaEvidence{Kind: EvidenceChannel}, nil
	}
	if !in.ReadOnly {
		return ReplicaEvidence{}, nil
	}
	foreign, err := foreignGTID(in.GTIDExecuted, in.ServerUUID)
	if err != nil {
		err = fmt.Errorf("baca gtid_executed: %w", err)
		return unreadableEvidence(err), err
	}
	if foreign {
		// Any server that once replicated holds them, an old master too.
		return ReplicaEvidence{Kind: EvidenceForeignGTID, Origin: OriginUnclear}, nil
	}
	return ReplicaEvidence{}, nil
}

// evidenceFromSnapshotLocked is Bootstrap's entry: the MySQL evidence from
// the health snapshot's fields through evidenceFromMySQL, then the files.
// The caller holds mu, the same hold that then writes the role pin, so no
// source pin can be claimed between the read and the write. A snapshot of a
// MySQL that did not answer is EvidenceUnreadable.
func evidenceFromSnapshotLocked(s proto.HealthSnapshot, p *Pins) ReplicaEvidence {
	if !s.MySQLOK {
		if s.MySQLRefused {
			return unreadableEvidence(errors.New(s.MySQLError))
		}
		return unreadableEvidence(fmt.Errorf("MySQL tidak menjawab: %s", s.MySQLError))
	}
	ev, _ := evidenceFromMySQL(mysqlEvidenceInput{HasChannel: s.Replica != nil, ReadOnly: s.ReadOnly,
		GTIDExecuted: s.GTIDExecuted, ServerUUID: s.ServerUUID})
	if ev.Kind == EvidenceChannel || ev.Kind == EvidenceUnreadable {
		return ev
	}
	return firstEvidence(ev, p.evidenceFilesLocked())
}

// evidenceWithFiles adds the files' evidence to ev, the MySQL evidence, for
// readEvidence (which holds no lock). An E3 or an unreadable MySQL read is
// final: the files are not read.
func evidenceWithFiles(ev ReplicaEvidence, p *Pins) ReplicaEvidence {
	if ev.Kind == EvidenceChannel || ev.Kind == EvidenceUnreadable {
		return ev
	}
	p.mu.Lock()
	files := p.evidenceFilesLocked()
	p.mu.Unlock()
	return firstEvidence(ev, files)
}

// evidenceFilesLocked is the evidence of the files: E1 (source pin) and E2
// (the record). A pin or record that cannot be read is EvidenceUnreadable.
// The caller holds mu.
func (p *Pins) evidenceFilesLocked() ReplicaEvidence {
	pinErr := p.reload()
	fr, hasRec, recErr := p.readFormerReplicaLocked()
	switch {
	case pinErr != nil:
		return unreadableEvidence(pinErr)
	case recErr != nil:
		return unreadableEvidence(recErr)
	case hasRec && fr.CandidateUUID != "":
		// The uuid outlives a rebuild, after which this server may have
		// followed another master: that one (the pin, else the record's
		// source) is named beside the candidate, never hidden by it.
		ev := ReplicaEvidence{Kind: EvidenceClaimedLock, Source: fr.Source, At: fr.At, CandidateUUID: fr.CandidateUUID}
		if p.hasSrc {
			ev.Source = net.JoinHostPort(p.srcHost, strconv.Itoa(p.srcPort))
		}
		return ev.withOrigin(fr)
	case p.hasSrc:
		ev := ReplicaEvidence{Kind: EvidenceSourcePin, Source: net.JoinHostPort(p.srcHost, strconv.Itoa(p.srcPort))}
		if !hasRec {
			ev.Origin = OriginUnclear
			return ev
		}
		return ev.withOrigin(fr)
	case hasRec && !fr.noteOnly():
		return ReplicaEvidence{Kind: EvidenceRecord, Source: fr.Source, At: fr.At}.withOrigin(fr)
	}
	return ReplicaEvidence{}
}

// withOrigin is ev with what fr says of this server's past; an unmarked
// record cannot tell.
func (e ReplicaEvidence) withOrigin(fr FormerReplica) ReplicaEvidence {
	switch fr.Origin {
	case OriginReplica:
	case OriginOldMaster:
		e.Origin, e.ReplacedBy = fr.Origin, fr.ReplacedBy
	default:
		e.Origin = OriginUnclear
	}
	return e
}

// evidenceQuerier is a rowQuerier that can also read a result of any
// width (SHOW REPLICA STATUS): a *sql.DB, a *sql.Conn or a *sql.Tx. A
// rowQuerier alone cannot read SHOW REPLICA STATUS.
type evidenceQuerier interface {
	rowQuerier
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// The statements readEvidence runs, in this order.
const (
	evidenceChannelSQL  = "SHOW REPLICA STATUS"
	evidenceReadOnlySQL = "SELECT @@global.read_only"
	evidenceGTIDSQL     = "SELECT @@global.gtid_executed"
	evidenceUUIDSQL     = "SELECT @@global.server_uuid"
)

// readEvidence reads the evidence of a former replica (spec 5.1): MySQL
// first (E3 SHOW REPLICA STATUS; then read_only, gtid_executed and
// server_uuid for E4), then the files (E1, E2). A read that fails is
// EvidenceUnreadable, unless E3 was found before it.
func readEvidence(ctx context.Context, q evidenceQuerier, p *Pins) ReplicaEvidence {
	eq := q
	var in mysqlEvidenceInput
	rows, err := eq.QueryContext(ctx, evidenceChannelSQL)
	if err != nil {
		return unreadableEvidence(fmt.Errorf("baca status replika: %w", err))
	}
	in.HasChannel = rows.Next()
	rows.Close()
	if err := rows.Err(); err != nil && !in.HasChannel {
		return unreadableEvidence(fmt.Errorf("baca status replika: %w", err))
	}
	if in.HasChannel {
		return ReplicaEvidence{Kind: EvidenceChannel}
	}
	var ro int64
	if err := q.QueryRowContext(ctx, evidenceReadOnlySQL).Scan(&ro); err != nil {
		return unreadableEvidence(fmt.Errorf("baca read_only: %w", err))
	}
	in.ReadOnly = ro != 0
	if err := q.QueryRowContext(ctx, evidenceGTIDSQL).Scan(&in.GTIDExecuted); err != nil {
		return unreadableEvidence(fmt.Errorf("baca gtid_executed: %w", err))
	}
	if err := q.QueryRowContext(ctx, evidenceUUIDSQL).Scan(&in.ServerUUID); err != nil {
		return unreadableEvidence(fmt.Errorf("baca server_uuid: %w", err))
	}
	ev, _ := evidenceFromMySQL(in)
	return evidenceWithFiles(ev, p)
}

// ReadReplicaEvidence is the CLI's entry: readEvidence over the host's
// MySQL. A MySQL that does not answer is EvidenceUnreadable.
func ReadReplicaEvidence(ctx context.Context, h Host, p *Pins) ReplicaEvidence {
	db, err := openAdmin(ctx, h)
	if err != nil {
		if errors.Is(err, errListenerRefused) {
			return unreadableEvidence(err)
		}
		return unreadableEvidence(fmt.Errorf("MySQL tidak menjawab: %w", err))
	}
	defer db.Close()
	return readEvidence(ctx, db, p)
}

// ReadReplicaEvidenceDB is readEvidence over a connection the CLI opened
// itself (so that it can tell a MySQL that answered with an error from one
// that did not answer at all).
func ReadReplicaEvidenceDB(ctx context.Context, db *sql.DB, p *Pins) ReplicaEvidence {
	return readEvidence(ctx, db, p)
}

// writeFormerReplica writes the record for mysql.releaseRole (channel false)
// and mysql.resetReplica, which saw a replication channel; a failure is the
// refusal P419, with nothing changed. Only a channel on a server pinned
// replica is proof; a release by itself keeps what the record says.
func (d *Driver) writeFormerReplica(source string, channel bool) error {
	channel = channel && d.pins.Role() == roleReplica
	fr := FormerReplica{Source: source, At: time.Now(), Origin: OriginUnclear, Released: true, channel: channel}
	if channel {
		fr.Origin = OriginReplica
	}
	if err := d.pins.WriteFormerReplica(fr); err != nil {
		d.log("former-replica record not written", "error", err.Error())
		return &commands.ParamError{Msg: fmt.Sprintf(textFormerReplicaNotWritten, err)}
	}
	return nil
}

// recordFormerReplicaBeforeReset is mysql.resetReplica's part of E2: on a
// role other than master and with a replication channel at the time of
// the read, the record is written before the reset. Without a channel
// nothing is written. A channel that cannot be read refuses with the
// read's own error, as ResetReplica would.
func (d *Driver) recordFormerReplicaBeforeReset(ctx context.Context, h Host) error {
	if d.pins == nil || d.pins.Role() == roleMaster {
		return nil
	}
	db, err := openAdmin(ctx, h)
	if err != nil {
		return err
	}
	rs, err := currentStatus(ctx, db)
	db.Close()
	if err != nil || rs == nil {
		return err
	}
	source := ""
	if host, port, ok := d.pins.Source(); ok {
		source = net.JoinHostPort(host, strconv.Itoa(port))
	} else if rs.SourceHost != "" && rs.SourcePort > 0 {
		// A channel made by hand may name a host the record would not
		// accept; the record then has no source rather than none at all.
		if s := net.JoinHostPort(rs.SourceHost, strconv.Itoa(rs.SourcePort)); validSource(s) {
			source = s
		}
	}
	return d.writeFormerReplica(source, true)
}

func validSource(s string) bool {
	_, _, err := ParseSource(s)
	return err == nil
}

// ReadFileEvidence is the evidence of the files alone (E1, E2; a pin or
// record that cannot be read is EvidenceUnreadable): the CLI's reading on a
// server whose MySQL is not running or not installed.
func ReadFileEvidence(p *Pins) ReplicaEvidence {
	return evidenceWithFiles(ReplicaEvidence{}, p)
}
