package mysql

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/trustfile"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Pinned role and source (spec 5.5, SEC-28 items 1 and 3). Two files in
// the agent's directory say what this server is, and only the agent's
// own first configuration, its own guarded commands (a quarantine, a
// promotion, a rebuild settling, a release), or root on the host
// (dbpanel agent set-role, set-source) write them. A compromised panel
// therefore cannot simply pin a production master as a replica, or point
// a replica at a source of its choosing. It is not a complete defence
// against such a panel: the agent cannot tell a host the panel attached
// itself from a real replica, so a panel holding the replication password
// can get a healthy master quarantined under a server of its own (security
// audit 5a, SA-2). Strict mode limits what follows: on a quarantined
// server every command that drops or replaces data runs only under root's
// approval given on this server (dbpanel agent approve; strict.go), so
// such a panel alone cannot have its data dropped or replaced from that
// source. The other gap, SA-1
// (mysql.releaseRole on a quarantined old master, then mysql.configure or
// mysql.setReadOnly, opening it for writes again), is closed: a quarantined
// server refuses mysql.releaseRole, and leaves quarantine only through a
// finished rebuild or root on the host.
const (
	// RoleFile holds master, replica, quarantined or unassigned; no file
	// is unassigned.
	RoleFile = "role"
	// SourceFile holds the host:port a replica follows; no file is no pin.
	SourceFile = "source"
	// SourceAddrFile, beside a source pin whose host is a name, holds the
	// address that name was verified at when the agent pinned it (a
	// quarantine): the agent's own reads of the pinned source dial it
	// (Pins.SourceDial). Rebuild commands match the pin by name.
	SourceAddrFile = "source-addr"
	// QuarantineIDFile, beside a quarantined role pin, names the current
	// quarantine: a random value the agent writes the first time it needs
	// one (Pins.QuarantineID), removed by every role write that enters or
	// leaves quarantine (writeRole, removePins). What the agent records for
	// one quarantine (the leftover set) carries it and counts only while
	// it is the one here.
	QuarantineIDFile = "quarantine-id"
	// QuarantineKeepMarkerFile, beside a quarantined role pin, is the bit
	// "the promote lock marker is kept for the candidate this agent read
	// writable" (spec 5.3 item 3). Missing, unreadable, or a pin written by
	// an older agent (which has no such file) all read as "no keep".
	QuarantineKeepMarkerFile = "quarantine-keep-marker"
	// LoadMarkerPendingFile records that a load (a dump or a clone) of this
	// server began and its promote lock marker was not yet seen to be
	// dbp-nobody or absent afterwards: the copy may have brought the
	// donor's marker (spec 5.3 item 5). It holds a random generation and
	// is removed only by the step that read the marker (or by a role change
	// of root that made the same step).
	LoadMarkerPendingFile = "load-marker-pending"
)

const (
	roleUnassigned = "unassigned"
	// roleQuarantined is the old master after a promotion (spec 5.1): it
	// is refused what a replica is, plus the promotion commands, until it
	// is rebuilt from its pinned source (the new master) or released.
	roleQuarantined = "quarantined"
	// dumpUserPrefix starts the per-job dump accounts (mysql.createDumpUser),
	// the only accounts a pinned master lets the panel drop.
	dumpUserPrefix = managedUserPrefix + "dump_"
	// cloneUserPrefix starts the per-job CLONE accounts
	// (mysql.createDumpUser with purpose "clone"), dropped and swept like
	// the dump accounts.
	cloneUserPrefix = managedUserPrefix + "klon_"
	// checkUserName is the check login, the one account
	// mysql.ensureCheckAccount makes. It holds no privilege.
	checkUserName = managedUserPrefix + "cek"
	// pinFileMode is the mode the agent writes pins with.
	pinFileMode = 0o644
	// maxPinSize bounds what is read from a pin file.
	maxPinSize = 512
)

// ErrRolePinned and ErrSourcePinned are what a refusal by the pins wraps,
// beside the commands.ParamError the panel shows.
var (
	ErrRolePinned   = errors.New("peran server ini dipin")
	ErrSourcePinned = errors.New("sumber replikasi server ini dipin")
)

// dumpAccountRe is the name of a per-job dump account the panel makes
// (dbpanel_dump_ and 8 hex digits): the only one a pinned master creates
// through mysql.createDumpUser.
var dumpAccountRe = regexp.MustCompile(`^dbpanel_dump_[0-9a-f]{8}$`)

// cloneAccountRe is the name of a per-job CLONE account.
var cloneAccountRe = regexp.MustCompile(`^dbpanel_klon_[0-9a-f]{8}$`)

// copyPurposeClone is DumpUserParams.Purpose of a CLONE account; "" is a
// dump account.
const copyPurposeClone = "clone"

// copyAccountRe is the name a temporary account of purpose must have.
func copyAccountRe(purpose string) *regexp.Regexp {
	if purpose == copyPurposeClone {
		return cloneAccountRe
	}
	return dumpAccountRe
}

// roleRefuses is the refusal table of spec 5.5: per pinned role, the
// commands refused whatever their parameters, plus the parameter-dependent
// rules in refusedByRole (configure's role, setReadOnly's direction, on a
// master or quarantined server every dropUser but a per-job dump or CLONE
// account's, on a master every
// createDumpUser but such an account from one IP address,
// mysql.promote and mysql.repoint anywhere but on
// a replica, which Allow also refuses without a source pin,
// mysql.quarantine anywhere but on a master or a quarantined server, and
// mysql.leftover and mysql.salvage anywhere but on a quarantined server,
// and the salvage file commands anywhere but on a quarantined server or a
// replica, which a rebuilt old master is). On a master, an existing account is never
// changed, mysql.restart needs a configure that asked for
// it (Pins.AllowRestart), and setReadOnly{off} is refused while the
// promote lock exists (Pins.Allow). A quarantined server refuses what a
// replica does plus the promotion commands (init below). An unassigned
// server refuses nothing extra (refuseOnSource still guards it).
var roleRefuses = map[string]map[string]bool{
	roleMaster: {
		"mysql.dropDatabases":        true,
		"mysql.dumpFrom":             true,
		"mysql.cloneFrom":            true,
		"mysql.configureReplication": true,
		"mysql.setReplicationFilter": true,
		"mysql.resetReplica":         true,
		"mysql.startReplica":         true,
		"mysql.startUntil":           true,
		// A master is released only through the local CLI.
		"mysql.releaseRole": true,
	},
	roleReplica: {},
	roleQuarantined: {
		// The old master never takes part in a promotion again before it
		// is rebuilt.
		"mysql.lockForPromote": true,
		"mysql.promote":        true,
		"mysql.repoint":        true,
		// The channel's account is changed on a replica only.
		"mysql.setReplicationAccount": true,
		// Only a finished rebuild or root on the host ends a quarantine.
		"mysql.releaseRole":   true,
		"mysql.unlockPromote": true,
		// Holding a candidate belongs to a replica about to be promoted.
		"mysql.holdCandidate": true,
		// An approval is for a rebuild, which never installs MySQL.
		"mysql.install": true,
	},
}

func init() {
	// A quarantined server inherits every fixed refusal of a replica.
	for cmd := range roleRefuses[roleReplica] {
		roleRefuses[roleQuarantined][cmd] = true
	}
}

// replicaLike reports whether role takes a replica's parameter-dependent
// rules: a replica, or a quarantined server.
func replicaLike(role string) bool { return role == roleReplica || role == roleQuarantined }

// pinError is a refusal by the pins: a ParamError for the panel that also
// matches ErrRolePinned or ErrSourcePinned.
type pinError struct {
	pe   *commands.ParamError
	kind error
	// lockStands is set by lockRefusal: the refusal is a promote lock that
	// stands; mysql.setReadOnly{off} then judges the lock under the flock
	// (the claim gate, spec 6.4) before it answers.
	lockStands bool
}

func (e *pinError) Error() string   { return e.pe.Msg }
func (e *pinError) Unwrap() []error { return []error{e.pe, e.kind} }

// localPinError is a refusal by the pins that needs root on the server: it
// matches *commands.LocalActionError and kind (ErrRolePinned or
// ErrSourcePinned).
type localPinError struct {
	lae  *commands.LocalActionError
	kind error
}

func (e *localPinError) Error() string   { return e.lae.Msg }
func (e *localPinError) Unwrap() []error { return []error{e.lae, e.kind} }

// quarantineReleaseRefusal is mysql.releaseRole on a quarantined server.
func quarantineReleaseRefusal() error {
	return &localPinError{kind: ErrRolePinned, lae: &commands.LocalActionError{Msg: "server ini dikarantina (quarantined); perintah mysql.releaseRole ditolak. Karantina hanya lepas lewat bangun ulang " +
		"yang selesai, atau dengan perintah di server ini: sudo dbpanel agent set-role unassigned (atau sudo dbpanel agent " +
		"set-role master bila server ini akan menjadi master lagi)"}}
}

// roleRefusal is cmd (with params) refused by the role pin. On a master it
// warns instead of reading like a hint to change the role (R-187;
// masterRefusal); the panel does not parse it.
func roleRefusal(role, cmd string, params any) error {
	if role == roleMaster {
		return &pinError{kind: ErrRolePinned, pe: &commands.ParamError{Msg: masterRefusal(cmd, params)}}
	}
	return &pinError{kind: ErrRolePinned, pe: &commands.ParamError{Msg: fmt.Sprintf(
		"server ini dipin sebagai %s; perintah %s ditolak. Untuk mengubah peran jalankan di server ini: sudo dbpanel agent set-role <peran>",
		role, cmd)}}
}

// masterRefusalText is A1, the refusal on a server pinned master of a
// command that can drop or overwrite the master's data, with its name.
const masterRefusalText = "server ini dipin sebagai master; perintah %s ditolak karena bisa membuang atau menimpa data master. " +
	"Jangan ubah peran server ini kecuali server lain sudah menjadi master dan aplikasi tidak lagi memakai server ini."

// masterNotForMasterText (P56, not in the spec) is the refusal on a server pinned master
// of a command that is only for a server that is not one, with its name.
const masterNotForMasterText = "server ini dipin sebagai master; perintah %s ditolak karena hanya untuk server yang bukan master. " +
	"Jangan ubah peran server ini kecuali server lain sudah menjadi master dan aplikasi tidak lagi memakai server ini."

// masterAccountText (P101, not in the spec) is the refusal on a server
// pinned master of an account command for an account the agent does not
// make or drop there, with its name.
const masterAccountText = "server ini dipin sebagai master; perintah %s ditolak untuk akun ini: di master agent hanya membuat " +
	"login pemeriksaan dbpanel_cek@'%%', akun replikasi per replika (dbpanel_r…), dan akun dump atau salin per pekerjaan dari satu alamat IP, " +
	"dan hanya menghapus akun per replika, akun dump dan akun salin. Jangan ubah peran server ini kecuali server lain sudah " +
	"menjadi master dan aplikasi tidak lagi memakai server ini."

// masterRefusal is the text of cmd (with params) refused on a master: A1
// for what drops the master's data or writes another server's into it
// (replication from a source); P101 for an account the agent does not
// make or drop on a master; P56 for the rest, with the refused direction
// in braces where only one is ({replica}, {on}).
func masterRefusal(cmd string, params any) string {
	switch cmd {
	case "mysql.dropDatabases", "mysql.dumpFrom", "mysql.cloneFrom", "mysql.configureReplication", "mysql.startReplica",
		"mysql.startUntil":
		return fmt.Sprintf(masterRefusalText, cmd)
	case "mysql.dropUser", "mysql.createDumpUser":
		return fmt.Sprintf(masterAccountText, cmd)
	case "mysql.configure":
		if c, ok := params.(proto.ConfigureParams); ok {
			cmd += "{" + c.Role + "}"
		}
	case "mysql.setReadOnly":
		if r, ok := params.(proto.ReadOnlyParams); ok && r.On {
			cmd += "{on}"
		}
	}
	return fmt.Sprintf(masterNotForMasterText, cmd)
}

// sourceClaimRefusal is a claim of asked while pinned is the source: two
// first-time commands with different sources raced.
func sourceClaimRefusal(pinned, asked string) error {
	return &pinError{kind: ErrSourcePinned, pe: &commands.ParamError{Msg: fmt.Sprintf(
		"server ini sudah dipin mengikuti sumber %s; sumber %s tidak dipin. Untuk mengubah sumber jalankan di server ini: sudo dbpanel agent set-source <host:port>",
		pinned, asked)}}
}

// unsourcedQuarantineRefusal is a rebuild command on a quarantined server
// without a source pin: it may be rebuilt only from its new master.
func unsourcedQuarantineRefusal(cmd string) error {
	return &pinError{kind: ErrSourcePinned, pe: &commands.ParamError{Msg: unsourcedQuarantineText(cmd)}}
}

// unsourcedQuarantineText is the text of unsourcedQuarantineRefusal; strict
// mode answers it with needs_local_approval (strictGate).
func unsourcedQuarantineText(cmd string) string {
	return fmt.Sprintf("server ini dipin sebagai quarantined tanpa sumber yang dipin; perintah %s ditolak. "+
		"Pin master barunya dulu di server ini: sudo dbpanel agent set-source <host:port>", cmd)
}

// lockRefusal is setReadOnly{off} on a master under the promote lock. A
// lock-master lock is opened by the root command alone. A lock for a
// candidate is seen after a promote that left it (an honest panel does not
// send the unlock while the promote job runs): its way out is that job in
// the panel, never the command that skips every check of the candidate.
func lockRefusal(l PromoteLock) error {
	head := fmt.Sprintf("server ini dikunci untuk promosi (kandidat %s, sampai %s); perintah mysql.setReadOnly{off} ditolak. ",
		l.Candidate, l.Deadline.UTC().Format(time.RFC3339))
	// The job may be canceled: only its page knows which action it offers.
	exit := `Buka pekerjaan promote ke kandidat itu di panel dan pakai tindakan atau petunjuk yang tersedia di sana ` +
		`("Buka kunci promote" bila tombol itu ada)`
	if l.Candidate == CLILockCandidate {
		exit = "Untuk membuka kunci jalankan di server ini: sudo dbpanel agent unlock-master"
	}
	return &pinError{kind: ErrRolePinned, lockStands: true, pe: &commands.ParamError{Msg: head + exit}}
}

func sourceRefusal(pinned, asked, cmd string) error {
	return &pinError{kind: ErrSourcePinned, pe: &commands.ParamError{Msg: fmt.Sprintf(
		"server ini dipin mengikuti sumber %s; perintah %s ke %s ditolak. Untuk mengubah sumber jalankan di server ini: sudo dbpanel agent set-source <host:port>",
		pinned, cmd, asked)}}
}

// Pins reads and writes the pin files in one directory. It re-reads them
// whenever one changed on disk (a cheap stat per check), so an edit by the
// CLI takes effect on the agent's next command. While a file cannot be
// trusted (wrong owner or mode, unknown content) every check fails.
type Pins struct {
	dir    string
	logger *slog.Logger

	mu sync.Mutex
	// bootstrapRefused is the cause Bootstrap last logged for not pinning
	// master, so that each reading does not log it again (guarded by mu).
	bootstrapRefused string
	loaded           bool // the fields below match roleStamp and srcStamp
	roleStamp        fileStamp
	srcStamp         fileStamp
	role             string // master, replica, quarantined or unassigned
	srcHost          string
	srcPort          int
	hasSrc           bool
	err              error // why the files could not be read; nil when loaded
	// settled is set once this process has seen or written a role file:
	// from then on Bootstrap never writes one.
	settled bool
	// restartGranted is set by a mysql.configure that needed a restart and
	// used up by the mysql.restart it allows on a pinned master.
	restartGranted bool
	// usedStuckIDs and usedStuckBefore (zero: none) name the approvals the
	// drop at start could not remove although they may be used
	// (rebuild_used.go); no approval they name holds in this process.
	usedStuckIDs    []string
	usedStuckBefore time.Time

	// recMu is held by every write and removal of the promote record and
	// of the hold record in this process (hold.go). A leaf lock: it may be
	// taken under mu, never mu under it.
	recMu sync.Mutex
}

// fileStamp is what a stat says about a pin file; a change means re-read.
type fileStamp struct {
	exists  bool
	modNano int64
	size    int64
	mode    os.FileMode
	ino     uint64
	uid     uint32
}

func stampOf(path string) (fileStamp, error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return fileStamp{}, nil
	}
	if err != nil {
		return fileStamp{}, err
	}
	s := fileStamp{exists: true, modNano: fi.ModTime().UnixNano(), size: fi.Size(), mode: fi.Mode()}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		s.ino, s.uid = st.Ino, st.Uid
	}
	return s, nil
}

// LoadPins reads the pins in dir. It always returns a Pins: on an error
// that Pins refuses every check until the files are fixed.
func LoadPins(dir string) (*Pins, error) {
	p := &Pins{dir: dir}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p, p.reload()
}

func (p *Pins) path(name string) string { return filepath.Join(p.dir, name) }

// reload re-reads the files when a stat says one changed. The caller holds
// mu.
func (p *Pins) reload() error {
	rs, err := stampOf(p.path(RoleFile))
	if err != nil {
		return p.fail(fmt.Errorf("baca %s: %w", p.path(RoleFile), err))
	}
	ss, err := stampOf(p.path(SourceFile))
	if err != nil {
		return p.fail(fmt.Errorf("baca %s: %w", p.path(SourceFile), err))
	}
	if p.loaded && rs == p.roleStamp && ss == p.srcStamp {
		return nil
	}
	role := roleUnassigned
	content, ok, err := readPinFile(p.path(RoleFile))
	if err != nil {
		return p.fail(err)
	}
	if ok {
		if !validRole(content) {
			return p.fail(fmt.Errorf("%s tidak valid: %q (harus master, replica, quarantined atau unassigned); perbaiki dengan: sudo dbpanel agent set-role <peran>",
				p.path(RoleFile), content))
		}
		role = content
	}
	var host string
	var port int
	content, hasSrc, err := readPinFile(p.path(SourceFile))
	if err != nil {
		return p.fail(err)
	}
	if hasSrc {
		if host, port, err = ParseSource(content); err != nil {
			return p.fail(fmt.Errorf("%s tidak valid: %v; perbaiki dengan: sudo dbpanel agent set-source <host:port>", p.path(SourceFile), err))
		}
	}
	p.role, p.srcHost, p.srcPort, p.hasSrc = role, host, port, hasSrc
	p.roleStamp, p.srcStamp, p.loaded, p.err = rs, ss, true, nil
	if rs.exists {
		p.settled = true
	}
	return nil
}

// fail records err; the next check reads the files again.
func (p *Pins) fail(err error) error {
	p.loaded, p.err = false, err
	return err
}

// readPinFile reads a pin's trimmed content, with the trust checks of the
// local policy file: a regular file owned by root (or the agent's user)
// that neither group nor others can write. ok is false when it is absent.
func readPinFile(path string) (content string, ok bool, err error) {
	return readTrustedFile(path, maxPinSize)
}

// readTrustedFile is readPinFile for a file of at most max bytes.
func readTrustedFile(path string, max int) (content string, ok bool, err error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("baca %s: %w", path, err)
	}
	if err := trustfile.Check(path, fi); err != nil {
		return "", false, err
	}
	f, err := os.Open(path)
	if err != nil {
		return "", false, fmt.Errorf("baca %s: %w", path, err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil {
		return "", false, fmt.Errorf("baca %s: %w", path, err)
	}
	if len(b) > max {
		return "", false, fmt.Errorf("%s terlalu besar", path)
	}
	return strings.TrimSpace(string(b)), true, nil
}

func validRole(r string) bool {
	return r == roleMaster || r == roleReplica || r == roleQuarantined || r == roleUnassigned
}

// ParseSource splits a pinned source, host:port with an IPv6 host in
// brackets, and validates both as the replication commands do.
func ParseSource(s string) (host string, port int, err error) {
	h, ps, err := net.SplitHostPort(strings.TrimSpace(s))
	if err != nil {
		return "", 0, fmt.Errorf("sumber harus berbentuk HOST:PORT (IPv6 dalam kurung siku): %q", s)
	}
	port, err = strconv.Atoi(ps)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, fmt.Errorf("port sumber harus antara 1 dan 65535: %q", ps)
	}
	if err := validSourceHost(h); err != nil {
		return "", 0, err
	}
	return h, port, nil
}

// validSourceHost is the host check of validateSource and validateSnapshot.
func validSourceHost(h string) error {
	if !sourceHostRe.MatchString(h) || (strings.Contains(h, ":") && net.ParseIP(h) == nil) {
		return fmt.Errorf("alamat sumber tidak valid: %q", h)
	}
	return nil
}

// Role is the pinned role: master, replica, quarantined or unassigned; ""
// when the files cannot be read.
func (p *Pins) Role() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.reload() != nil {
		return ""
	}
	return p.role
}

// roleErr is the pinned role, or why the files cannot be read: one read,
// so that unreadable pins are never taken for a role.
func (p *Pins) roleErr() (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.reload(); err != nil {
		return "", err
	}
	return p.role, nil
}

// RoleErr is roleErr for the local CLI: the pinned role, or why the pin
// files cannot be read.
func (p *Pins) RoleErr() (string, error) { return p.roleErr() }

// Source is the pinned source; ok is false when there is none or the files
// cannot be read.
func (p *Pins) Source() (host string, port int, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.reload() != nil || !p.hasSrc {
		return "", 0, false
	}
	return p.srcHost, p.srcPort, true
}

// Report is what the health reports say of the pins (spec 5.12): the
// pinned role and source (host:port, "" when none), or, while the files
// cannot be trusted, no pins and why. The reason names the pin files
// without their directory: it travels to the panel and its pages.
func (p *Pins) Report() (role, source, pinErr string) {
	if p == nil {
		return "", "", ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.reload(); err != nil {
		return "", "", strings.ReplaceAll(err.Error(), p.dir+string(filepath.Separator), "")
	}
	if p.hasSrc {
		source = net.JoinHostPort(p.srcHost, strconv.Itoa(p.srcPort))
	}
	return p.role, source, ""
}

// SetRole writes role, whatever is pinned now; unassigned removes the role
// and the source pin. It is the local CLI's: panel commands only ever pin
// an unassigned server (claimRole) or a rebuilt quarantined one
// (settleRebuilt). It does not need the current files to
// be valid, so it also repairs them. It removes the rebuild request and
// approval first, whatever the role (ClearRebuild). A master follows no
// source: master also removes the source pins. It never touches the
// promote lock (R113): a candidate's lock left from when this server was a
// master comes back with the master pin and is guarded again, and on any
// other role only unlock-master (after asking), settleRebuilt or
// PromoteToMaster removes it.
func (p *Pins) SetRole(role string) error {
	if !validRole(role) {
		return fmt.Errorf("peran harus master, replica, quarantined atau unassigned: %q", role)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	defer p.forget()
	// Any role but quarantined is root opening the server: on record before
	// the role changes. Quarantined takes an earlier release back.
	if role == roleQuarantined {
		if err := removeFile(p.path(RootReleaseFile)); err != nil {
			return err
		}
	} else if err := p.recordRootReleaseLocked(); err != nil {
		return err
	}
	// set-role master removes the record below; every other role keeps it,
	// without the mark a server that was a master cannot vouch for.
	if role != roleMaster {
		if err := p.distrustMarkOnMasterLocked(); err != nil {
			return err
		}
	}
	// The master this server follows goes on record before its pin does.
	switch role {
	case roleUnassigned:
		if err := p.recordSourceLocked(""); err != nil {
			return err
		}
	case roleReplica:
		if err := p.noteReplicaUnprovenLocked(); err != nil {
			return err
		}
	}
	// A rebuild approval (and its request) never outlives root's decision
	// on the role; the role is not written while one is left.
	if err := p.ClearRebuild(); err != nil {
		return err
	}
	p.settled = true
	// Root's decision on the role ends whatever was recorded for the
	// quarantine so far (its id and the keep bit), also when it pins
	// quarantined again.
	if err := removeFile(p.path(QuarantineIDFile)); err != nil {
		return err
	}
	if err := p.clearQuarantineKeepsMarker(); err != nil {
		return err
	}
	if role == roleUnassigned {
		return p.removePins()
	}
	if err := p.writeRole(role); err != nil {
		return err
	}
	// The source pin after the role: an end in between leaves a master with
	// a source pin (harmless, see SetQuarantinedAt), never a replica whose
	// master is forgotten.
	if role == roleMaster {
		for _, name := range []string{SourceFile, SourceAddrFile} {
			if err := removeFile(p.path(name)); err != nil {
				return &RoleWrittenError{Err: err}
			}
		}
	}
	// Root's set-role master ends "this server was a replica" (E2): the
	// record goes after the role, so that an end in between leaves a master
	// pin with a record, never a replica pin without one. Every other role
	// keeps it.
	if role == roleMaster {
		if err := p.removeFormerReplicaLocked(); err != nil {
			// P335: the role is written already.
			return &RoleWrittenError{Err: err}
		}
	}
	// Root's set-role master (P134k) ends a promote that did not finish:
	// the hold record and the promote record go, after the role, so that an
	// end in between never leaves a replica pin without them. Every other
	// role keeps both (R115/B2): quarantined then replica is held as
	// before; only settleRebuilt ends them after a quarantine.
	if role == roleMaster {
		err := p.ClearHoldAndPromoting()
		var unread *errPromoteRecordUnreadable
		if errors.As(err, &unread) {
			// P329: the role is written, both records stay.
			return &PromoteRecordKeptError{Msg: fmt.Sprintf(textPromoteRecordUnreadSetRole, p.path(PromotingFile), causeText(unread.cause, p.path(PromotingFile)))}
		}
		if err != nil {
			// The role is written already: P335 says so before the cause.
			return &RoleWrittenError{Err: usedNoncesText(err)}
		}
	}
	return nil
}

// SetSourceCLI is SetSource for root's set-source: it refuses when the
// source pinned before cannot be recorded.
func (p *Pins) SetSourceCLI(host string, port int) error { return p.setSource(host, port, true) }

// SetSource writes the source pin, whatever is pinned now: mysql.repoint's.
// The source pinned before goes on record first (it was read-only or did not
// answer, which may not last).
func (p *Pins) SetSource(host string, port int) error { return p.setSource(host, port, false) }

func (p *Pins) setSource(host string, port int, strict bool) error {
	src := net.JoinHostPort(host, strconv.Itoa(port))
	if _, _, err := ParseSource(src); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	defer p.forget()
	if err := p.recordReplacedLocked(src, strict); err != nil {
		return err
	}
	// The verified address belonged to the old source.
	if err := removeFile(p.path(SourceAddrFile)); err != nil {
		return err
	}
	return writePin(p.path(SourceFile), src)
}

// recordReplacedLocked is recordSourceLocked for a pin that next replaces.
// Unless strict, a record that cannot be read does not stop the panel's
// quarantine or repoint: it stays, and unreadable counts as evidence. The
// caller holds mu.
func (p *Pins) recordReplacedLocked(next string, strict bool) error {
	if _, _, err := p.readFormerReplicaLocked(); err != nil && !strict {
		return nil
	}
	return p.recordSourceLocked(next)
}

// SetQuarantined pins this server as quarantined following newSource
// (host:port), from a master or a replica: the old master after a
// promotion, which only the new master (newSource) may rebuild.
func (p *Pins) SetQuarantined(newSource string) error { return p.SetQuarantinedAt(newSource, "") }

// SetQuarantinedAt is SetQuarantined that also records addr, the address
// the new master's name was verified at, in SourceAddrFile ("" removes
// it). The address is written before the source and the role. Entering
// quarantine from another role (or from unreadable pins) removes the
// rebuild request and approval first, and writes nothing when they
// cannot be removed: an approval left from an earlier quarantine never
// holds again. A server already quarantined keeps them (root may have
// just approved its rebuild).
func (p *Pins) SetQuarantinedAt(newSource, addr string) error {
	host, port, err := ParseSource(newSource)
	if err != nil {
		return err
	}
	if addr != "" && net.ParseIP(addr) == nil {
		return fmt.Errorf("alamat sumber tidak valid: %q", addr)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	defer p.forget()
	readErr := p.reload()
	if readErr != nil || p.role != roleQuarantined {
		if err := p.ClearRebuild(); err != nil {
			return err
		}
	}
	p.settled = true
	src := net.JoinHostPort(host, strconv.Itoa(port))
	// Another source pinned until now goes on record.
	if err := p.recordReplacedLocked(src, false); err != nil {
		return err
	}
	// So does that this server was the master: its data is its own until it
	// is rebuilt. Without the mark the texts say that it cannot be told, so
	// a failure never stops the quarantine.
	if readErr == nil && p.role == roleMaster {
		fr := FormerReplica{At: time.Now(), Origin: OriginOldMaster, ReplacedBy: src}
		if err := p.writeFormerReplicaLocked(fr); err != nil && p.logger != nil {
			p.logger.Warn("not recorded that this quarantined server was the master", "error", err.Error())
		}
	}
	if addr == "" || strings.EqualFold(addr, host) {
		err = removeFile(p.path(SourceAddrFile))
	} else {
		err = writePin(p.path(SourceAddrFile), addr)
	}
	if err != nil {
		return err
	}
	// The source first: a failure in between leaves the old role with a
	// source pin (harmless on a master, which refuses every command that
	// names a source), never a quarantined server without one.
	if err := writePin(p.path(SourceFile), net.JoinHostPort(host, strconv.Itoa(port))); err != nil {
		return err
	}
	return p.writeRole(roleQuarantined)
}

// anyExists reports whether any of the pin files names is there (anything
// but "does not exist" counts as there): the flock is taken only when there
// is something to remove under it.
func (p *Pins) anyExists(names ...string) bool {
	for _, n := range names {
		if _, err := os.Lstat(p.path(n)); !errors.Is(err, os.ErrNotExist) {
			return true
		}
	}
	return false
}

// flockThenMu runs f with Pins.mu held and, when any of the pin files names
// is there, the lock file's flock taken first: the BINDING LOCK ORDER puts
// the flock before Pins.mu (ruling R285 m-e). A file that appears between the
// look and Pins.mu sends it round again, this time with the flock. flocked
// says whether f runs under the flock.
func (p *Pins) flockThenMu(names []string, f func(flocked bool) error) error {
	for {
		flocked := p.anyExists(names...)
		again, err := func() (bool, error) {
			if flocked {
				unflock, err := p.flockLock()
				if err != nil {
					return false, err
				}
				defer unflock()
			}
			p.mu.Lock()
			defer p.mu.Unlock()
			if !flocked && p.anyExists(names...) {
				return true, nil
			}
			return false, f(flocked)
		}()
		if !again {
			return err
		}
	}
}

// PromoteToMaster pins this server as master and removes its source pin:
// the candidate at the end of a promotion. A step that is done but not
// synced (ErrUnsynced) does not stop the later ones; its error is returned
// once all of them ran.
func (p *Pins) PromoteToMaster() error {
	var unsynced []error
	done := func(err error) error {
		if errors.Is(err, ErrUnsynced) {
			unsynced = append(unsynced, err)
			return nil
		}
		return err
	}
	err := p.flockThenMu([]string{LockFile}, func(flocked bool) error {
		defer p.forget()
		p.settled = true
		// A candidate's promote lock left from when this server was a
		// master (I-1) would lock it again on the guard's next round: it
		// goes before the role, so that an end in between never leaves a
		// pinned master under it. A lock-master lock is root's own and
		// stays. The armed entry of the lock removed goes in the same flock
		// hold, no other (A7).
		if flocked {
			_, err := p.clearCandidateLockFlocked(func(nonce string) error {
				if nonce == "" {
					return nil
				}
				return done(p.disarmLocked(nonce))
			})
			if err := done(err); err != nil {
				return err
			}
		}
		if err := done(p.writeRole(roleMaster)); err != nil {
			return err
		}
		for _, name := range []string{SourceFile, SourceAddrFile} {
			if err := done(removeFile(p.path(name))); err != nil {
				return err
			}
		}
		// A promoted candidate is the master: "was a replica" ends with it.
		// The role is written; a record left on a master is inert (only
		// unassigned servers count evidence) and the next set-role master
		// removes it, so a failure here is logged, not reported as a failed
		// promote.
		if err := p.removeFormerReplicaLocked(); err != nil && p.logger != nil {
			p.logger.Warn("former-replica record not removed after the promote", "error", err.Error())
		}
		return nil
	})
	return errors.Join(append(unsynced, err)...)
}

// SourceDial is the pinned source as the agent itself reads it: the host
// and port of the pin, and the address to dial, the recorded verified
// address (SourceAddrFile) when there is one, else the host. ok is false
// without a source pin.
func (p *Pins) SourceDial() (host string, port int, dial string, ok bool, err error) {
	host, port, ok = p.Source()
	if !ok {
		return "", 0, "", false, nil
	}
	addr, has, err := readPinFile(p.path(SourceAddrFile))
	if err != nil {
		return "", 0, "", false, err
	}
	if !has {
		return host, port, host, true, nil
	}
	if net.ParseIP(addr) == nil {
		return "", 0, "", false, fmt.Errorf("%s tidak valid: %q; perbaiki dengan: sudo dbpanel agent set-source <host:port>", p.path(SourceAddrFile), addr)
	}
	return host, port, addr, true, nil
}

// removeFile removes path and syncs its directory, so that a power loss
// cannot bring the file back; none is not an error. The directory is synced
// also then: an earlier removal may not have reached the disk.
func removeFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("hapus %s: %w", path, err)
	}
	if err := syncDirPresent(filepath.Dir(path)); err != nil {
		return fmt.Errorf("hapus %s: %w: %w", path, ErrUnsynced, err)
	}
	return nil
}

// ErrUnsynced marks a rename or removal that is done but whose directory
// could not be synced: a power loss may undo it.
var ErrUnsynced = errors.New("direktorinya belum tersimpan ke disk")

// syncDirPresent is syncDirFn; a directory that is not there holds nothing
// to sync.
func syncDirPresent(dir string) error {
	if err := syncDirFn(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Release turns a replica, a quarantined or an unassigned server into an
// unassigned one by writing role=unassigned. The source pin stays (spec
// 5.10): a released server still follows only its pinned source until
// root runs set-source. A master or a quarantined server is refused: only
// the local CLI (or a finished rebuild) changes it. mysql.releaseRole checks
// the replication state first.
func (p *Pins) Release() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.reload(); err != nil {
		return err
	}
	if p.role == roleMaster {
		return roleRefusal(roleMaster, "mysql.releaseRole", nil)
	}
	if p.role == roleQuarantined {
		return quarantineReleaseRefusal()
	}
	defer p.forget()
	p.settled = true
	return p.writeRole(roleUnassigned)
}

// pinned reports whether a role other than unassigned, or a source, is
// pinned.
func (p *Pins) pinned() (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.reload(); err != nil {
		return false, err
	}
	return p.role != roleUnassigned || p.hasSrc, nil
}

// Bootstrap pins the role of a server configured before pins existed, from
// a health reading and the panel's role hint (monitor.configure): replica
// when the hint says replica and MySQL has a replication source, master
// when the hint says master, the binary log is on and no replication
// source is configured. It writes at most once per process, and never once
// this process has seen a role file: an existing pin (quarantined
// included) is never changed from MySQL's state. The promotion record is
// read for the log only.
func (p *Pins) Bootstrap(hint string, snap proto.HealthSnapshot) error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.reload(); err != nil {
		return err
	}
	if p.settled || !snap.MySQLOK {
		return nil
	}
	role := ""
	switch {
	case hint == roleReplica && snap.Replica != nil:
		role = roleReplica
	// Replicas often log too (log_replica_updates): a server with a
	// replication source is never pinned master, whatever the hint says.
	case hint == roleMaster && snap.LogBin && snap.Replica == nil:
		// A server with evidence of a former replica is not pinned master
		// (spec 5.2): it stays unassigned until root's set-role master. The
		// read is under the hold that would write the pin.
		if ev := evidenceFromSnapshotLocked(snap, p); ev.Has() {
			p.logBootstrapRefused(ev)
			return nil
		}
		role = roleMaster
	case hint == roleMaster && snap.LogBin:
		// A replication channel: never pinned master; the cause is logged.
		p.logBootstrapRefused(ReplicaEvidence{Kind: EvidenceChannel})
		return nil
	default:
		return nil
	}
	defer p.forget()
	if err := p.writeRole(role); err != nil {
		return err
	}
	p.settled = true
	if p.logger != nil {
		p.logger.Info("role pinned from the panel's hint and MySQL's state", "role", role, "file", p.path(RoleFile))
		if pr, ok, err := p.ReadPromoted(); err == nil && ok {
			p.logger.Info("this server was promoted to master before", "at", pr.At, "mode", pr.Mode, "old_source", pr.OldSource)
		}
	}
	return nil
}

// claimRole pins role after a successful mysql.configure when no role is
// pinned. An existing pin is never changed: claiming it again is a no-op,
// as is claiming replica on a quarantined server (its rebuild, which
// settleRebuilt completes once replication points at the pinned source),
// and claiming another role is an ErrRolePinned error.
func (p *Pins) claimRole(role string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.reload(); err != nil {
		return err
	}
	p.settled = true
	switch {
	case p.role == role, p.role == roleQuarantined && role == roleReplica:
		return nil
	case p.role == roleUnassigned:
	default:
		return roleRefusal(p.role, "mysql.configure", proto.ConfigureParams{Role: role})
	}
	// The files are read again under mu, as the pin is written: a record
	// that a concurrent releaseRole or resetReplica wrote since the
	// handler's check is seen here (spec 5.2).
	if role == roleMaster {
		if ev := p.evidenceFilesLocked(); ev.Has() {
			return &claimEvidenceError{ev: ev, ParamError: evidenceRefusal(ev)}
		}
	}
	defer p.forget()
	if err := p.writeRole(role); err != nil {
		return err
	}
	if p.logger != nil {
		p.logger.Info("role pinned", "role", role, "file", p.path(RoleFile))
	}
	return nil
}

// settleRebuilt ends the quarantine of a rebuilt old master (spec 5.1: a
// successful rebuild turns the pin into replica): after a successful
// mysql.configureReplication toward host:port on a server pinned
// quarantined whose source pin is host:port (matched like Allow matches
// the rebuild commands, by name), it rewrites the role pin to replica and
// reports true. It changes nothing on any other role (a master included),
// without a source pin, or toward any other source. It is the
// only way out of quarantined a panel command takes. The source
// pin and its verified address (SourceAddrFile) stay: the replica follows
// the same new master and the agent's own reads of it (repoint, promote)
// keep dialing that address.
func (p *Pins) settleRebuilt(host string, port int) (settled bool, err error) {
	err = p.flockThenMu([]string{LockFile, ArmedMarkerFile}, func(flocked bool) error {
		if err := p.reload(); err != nil {
			return err
		}
		if p.role != roleQuarantined || !p.hasSrc || !p.sameSource(host, port) {
			return nil
		}
		defer p.forget()
		p.settled = true
		// The rebuild replaced this server's data under root's approval: a
		// promoting marker left from a promotion of it that never finished
		// is over (R111), and so is its hold record. Both go before the
		// role: a replica never keeps them.
		if err := p.ClearHoldAndPromoting(); err != nil {
			var unread *errPromoteRecordUnreadable
			if errors.As(err, &unread) {
				// P334: nothing is removed and the role stays quarantined.
				return &PromoteRecordKeptError{Msg: fmt.Sprintf(textPromoteRecordUnreadSettle, p.path(PromotingFile), causeText(unread.cause, p.path(PromotingFile)))}
			}
			return usedNoncesText(err)
		}
		// So is a candidate's promote lock left from when this server was a
		// master (R113): the data it guarded is gone. It too goes before
		// the role, so that an end in between leaves a quarantined server
		// without it, never a replica with it; a lock-master lock and a
		// file that cannot be read stay (ClearCandidateLock). The armed
		// record goes whole in the same flock hold (A6, ruling R284): the
		// data it guarded is gone.
		if flocked {
			if _, err := p.clearCandidateLockFlocked(func(string) error { return p.clearArmedAllLocked() }); err != nil {
				return err
			}
		}
		if err := p.writeRole(roleReplica); err != nil {
			return err
		}
		if p.logger != nil {
			p.logger.Info("role pinned", "role", roleReplica, "file", p.path(RoleFile), "was", roleQuarantined,
				"source", net.JoinHostPort(host, strconv.Itoa(port)))
		}
		settled = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return settled, nil
}

// quarantinedUnder reports whether the role pin is quarantined and
// host:port is its source pin.
func (p *Pins) quarantinedUnder(host string, port int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.reload() == nil && p.role == roleQuarantined && p.hasSrc && p.sameSource(host, port)
}

// claimSource pins host:port after a successful configureReplication,
// dumpFrom or cloneFrom when no source is pinned. An existing pin is never
// changed: claiming it again is a no-op, claiming another source an
// ErrSourcePinned error.
func (p *Pins) claimSource(host string, port int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.reload(); err != nil {
		return err
	}
	src := net.JoinHostPort(host, strconv.Itoa(port))
	if p.hasSrc {
		if p.sameSource(host, port) {
			return nil
		}
		return sourceClaimRefusal(net.JoinHostPort(p.srcHost, strconv.Itoa(p.srcPort)), src)
	}
	defer p.forget()
	if err := writePin(p.path(SourceFile), src); err != nil {
		return err
	}
	if p.logger != nil {
		p.logger.Info("source pinned", "source", src, "file", p.path(SourceFile))
	}
	return nil
}

// Allow checks cmd with its parsed parameters against the pins: the role
// table of spec 5.5, then the pinned source for the commands that name a
// source. It refuses every command it is asked about while the files
// cannot be read.
func (p *Pins) Allow(cmd string, params any) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.reload(); err != nil {
		return &commands.ParamError{Msg: fmt.Sprintf("pin peran/sumber agent tidak bisa dipakai, perintah %s ditolak: %v", cmd, err)}
	}
	if p.role == roleQuarantined && cmd == "mysql.releaseRole" {
		return quarantineReleaseRefusal()
	}
	refused, err := refusedByRole(p.role, cmd, params)
	if err != nil {
		return err
	}
	if refused {
		return roleRefusal(p.role, cmd, params)
	}
	// A server holding an unfinished promote's marker keeps its data: it
	// may have taken writes as the new master (R111, P182, P184).
	if err := p.promotingRefusal(cmd); err != nil {
		return err
	}
	// Under the promote lock a master stays read-only (spec 5.1).
	if ro, ok := params.(proto.ReadOnlyParams); ok && p.role == roleMaster && cmd == "mysql.setReadOnly" && !ro.On {
		l, locked, err := p.ReadLock()
		if err != nil {
			return &commands.ParamError{Msg: fmt.Sprintf("kunci promosi tidak bisa dibaca, perintah %s ditolak: %v", cmd, err)}
		}
		if locked {
			return lockRefusal(l)
		}
	}
	host, port, names, err := sourceOf(cmd, params)
	if err != nil {
		return err
	}
	// A quarantined server without a source pin (an interrupted
	// quarantine, or set-role without set-source) is never wiped or
	// pointed anywhere: there is no pinned new master to rebuild from.
	// Nor does it compare itself with a "new master" the panel names
	// (mysql.leftover), which would make the set mysql.salvage may extract
	// the panel's choice: the whole binary log.
	if p.role == roleQuarantined && !p.hasSrc && (names || cmd == "mysql.dropDatabases" ||
		cmd == "mysql.leftover" || cmd == "mysql.salvage") {
		return unsourcedQuarantineRefusal(cmd)
	}
	// A replica is promoted, pointed at the promoted replica of its source,
	// or given another account for its channel, only under the source it is
	// pinned to follow.
	if (cmd == "mysql.promote" || cmd == "mysql.repoint" || cmd == "mysql.setReplicationAccount") && !p.hasSrc {
		return &pinError{kind: ErrSourcePinned, pe: &commands.ParamError{Msg: fmt.Sprintf(
			"server ini dipin sebagai replica tanpa sumber yang dipin; perintah %s ditolak. Pin sumbernya dulu di server ini: sudo dbpanel agent set-source <host:port>",
			cmd)}}
	}
	if !names || !p.hasSrc || p.sameSource(host, port) {
		return nil
	}
	return sourceRefusal(net.JoinHostPort(p.srcHost, strconv.Itoa(p.srcPort)), net.JoinHostPort(host, strconv.Itoa(port)), cmd)
}

// sameSource reports whether host:port is the pinned source. The caller
// holds mu.
func (p *Pins) sameSource(host string, port int) bool {
	return strings.EqualFold(host, p.srcHost) && port == p.srcPort
}

// sourceOf is the source a command names: names is false for a command
// that names none, and parameters of another type than the command's are
// an error.
func sourceOf(cmd string, params any) (host string, port int, names bool, err error) {
	switch cmd {
	case "mysql.configureReplication":
		v, ok := params.(proto.ReplicationSourceParams)
		if !ok {
			return "", 0, false, fmt.Errorf("pins: %s with %T", cmd, params)
		}
		return v.Host, v.Port, true, nil
	case "mysql.dumpFrom", "mysql.cloneFrom":
		v, ok := params.(proto.SnapshotParams)
		if !ok {
			return "", 0, false, fmt.Errorf("pins: %s with %T", cmd, params)
		}
		return v.Host, v.Port, true, nil
	case "mysql.promote":
		v, ok := params.(proto.PromoteParams)
		if !ok {
			return "", 0, false, fmt.Errorf("pins: %s with %T", cmd, params)
		}
		return v.OldSource.Host, v.OldSource.Port, true, nil
	case "mysql.startReplica":
		// The master's account for the hold's proof (D4) must be the pinned
		// source's; without one the command names no source.
		if params == nil {
			return "", 0, false, nil
		}
		v, ok := params.(proto.StartReplicaParams)
		if !ok {
			return "", 0, false, fmt.Errorf("pins: %s with %T", cmd, params)
		}
		if v.Source == nil {
			return "", 0, false, nil
		}
		return v.Source.Host, v.Source.Port, true, nil
	}
	return "", 0, false, nil
}

// refusedByRole applies the table to cmd: the fixed rows of roleRefuses
// and the rules that depend on mysql.configure's role,
// mysql.setReadOnly's direction and mysql.dropUser's account.
func refusedByRole(role, cmd string, params any) (bool, error) {
	if roleRefuses[role][cmd] {
		return true, nil
	}
	switch cmd {
	case "mysql.ensureReplicaAccount", "mysql.dropReplicaAccount", "mysql.replicaAccounts":
		// The replicas' accounts live on the master; full replicas get them
		// through replication.
		return role != roleMaster, nil
	case "mysql.promote", "mysql.repoint", "mysql.setReplicationAccount":
		// Only a replica is promoted, pointed at a new master or given
		// another account (a quarantined one is refused above).
		return role != roleReplica, nil
	case "mysql.leftover", "mysql.salvage":
		// What the old master holds that its new master lacks is read
		// and extracted only on the old master.
		return role != roleQuarantined, nil
	case "mysql.salvageList", "mysql.salvageRead", "mysql.salvageDelete":
		// The files already extracted live in this agent's own salvage
		// directory; they stay reachable once the old master is rebuilt
		// as a replica (they may be the only copy of the leftover data).
		return role != roleQuarantined && role != roleReplica, nil
	case "mysql.quarantine":
		// The old master quarantines itself; a quarantined server answers
		// it again (idempotent).
		return role != roleMaster && role != roleQuarantined, nil
	case "mysql.configure":
		c, ok := params.(proto.ConfigureParams)
		if !ok {
			return false, fmt.Errorf("pins: %s with %T", cmd, params)
		}
		return (role == roleMaster && c.Role == roleReplica) || (replicaLike(role) && c.Role == roleMaster), nil
	case "mysql.setReadOnly":
		r, ok := params.(proto.ReadOnlyParams)
		if !ok {
			return false, fmt.Errorf("pins: %s with %T", cmd, params)
		}
		return (role == roleMaster && r.On) || (replicaLike(role) && !r.On), nil
	case "mysql.dropUser":
		u, ok := params.(proto.DropUserParams)
		if !ok {
			return false, fmt.Errorf("pins: %s with %T", cmd, params)
		}
		// The replication account (and any other) stays: dropping it would
		// cut every replica off. A quarantined server, whose approval is for
		// a rebuild, keeps them the same way.
		return (role == roleMaster || role == roleQuarantined) &&
			!strings.HasPrefix(u.User, dumpUserPrefix) && !strings.HasPrefix(u.User, cloneUserPrefix), nil
	case "mysql.createDumpUser":
		u, ok := params.(proto.DumpUserParams)
		if !ok {
			return false, fmt.Errorf("pins: %s with %T", cmd, params)
		}
		// A dump account holds RELOAD: on a master only a per-job one (or a
		// per-job CLONE one), from one replica's address (no pattern such as
		// % or _), is made.
		return role == roleMaster && !(copyAccountRe(u.Purpose).MatchString(u.User) && literalIP(u.FromHost)), nil
	}
	return false, nil
}

// literalIP reports whether host is one IPv4 or IPv6 address, not a name
// or a pattern.
func literalIP(host string) bool {
	return !strings.ContainsAny(host, "%_") && net.ParseIP(host) != nil
}

// GrantRestart records what the last mysql.configure in this process
// said: when it needs a restart, one mysql.restart is allowed on a pinned
// master (AllowRestart).
func (p *Pins) GrantRestart(needed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.restartGranted = needed
}

// AllowRestart checks mysql.restart against the pins: a pinned master is
// restarted only once after a mysql.configure in this process that needed
// a restart, never at the panel's will (spec: a master is never restarted
// without a human's click, which the panel's job asks for). It uses up the
// grant. A replica or unassigned server holding a promoting marker is
// refused (promotingRefusal): MySQL starting again runs the replication
// channel the candidate still has and applies the old master's writes over
// its own. A pinned master is not asked about the marker (neither exit of
// P182 exists there); a quarantined server is left to strict mode.
func (p *Pins) AllowRestart() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.reload(); err != nil {
		return &commands.ParamError{Msg: fmt.Sprintf("pin peran/sumber agent tidak bisa dipakai, perintah mysql.restart ditolak: %v", err)}
	}
	if p.role == roleReplica || p.role == roleUnassigned {
		return p.promotingRefusal("mysql.restart")
	}
	if p.role != roleMaster {
		return nil
	}
	if !p.restartGranted {
		return &pinError{kind: ErrRolePinned, pe: &commands.ParamError{Msg: "server ini dipin sebagai master; perintah mysql.restart " +
			"ditolak karena tidak ada pengaturan yang menunggu restart. Bila MySQL memang perlu dimulai ulang, lakukan langsung di server ini."}}
	}
	p.restartGranted = false
	return nil
}

// RoleIs reports whether role is pinned; false while the files cannot be
// read.
func (p *Pins) RoleIs(role string) bool {
	return p != nil && p.Role() == role
}

// forget makes the next check read the files again (after a write).
func (p *Pins) forget() { p.loaded = false }

// removePins removes the role and the source pin, and the keep bit and the
// quarantine id first.
func (p *Pins) removePins() error {
	for _, name := range []string{QuarantineKeepMarkerFile, QuarantineIDFile, RoleFile, SourceFile, SourceAddrFile} {
		if err := removeFile(p.path(name)); err != nil {
			return err
		}
	}
	return nil
}

// writeRole writes role to the role pin. Unless the role pin read now is
// quarantined and role is quarantined too (a quarantine that goes on), the
// quarantine id is removed first, so that no id outlives the quarantine it
// names, also when the role write then fails. The caller holds mu.
func (p *Pins) writeRole(role string) error {
	cur, ok, err := readPinFile(p.path(RoleFile))
	if err != nil || !ok || cur != roleQuarantined || role != roleQuarantined {
		// The keep bit goes first: a crash after it leaves a quarantine
		// with no bit (the guard then resets the marker), never a bit
		// under a role that is not quarantined.
		if err := p.clearQuarantineKeepsMarker(); err != nil {
			return err
		}
		if err := removeFile(p.path(QuarantineIDFile)); err != nil {
			return err
		}
	}
	return writePin(p.path(RoleFile), role)
}

// quarantineIDRe is a quarantine id: 32 lowercase hexadecimal digits.
var quarantineIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// QuarantineID is the id of the current quarantine (QuarantineIDFile): ok
// is false when the role pin is not quarantined, or no valid id is there
// and create is false. With create, a missing or malformed id is replaced
// by a new random one (a quarantine pinned before ids existed, or one whose
// id was removed). An unreadable file (wrong owner or mode) is an error.
func (p *Pins) QuarantineID(create bool) (id string, ok bool, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.reload(); err != nil {
		return "", false, err
	}
	if p.role != roleQuarantined {
		return "", false, nil
	}
	id, has, err := readPinFile(p.path(QuarantineIDFile))
	if err != nil {
		return "", false, err
	}
	if has && quarantineIDRe.MatchString(id) {
		return id, true, nil
	}
	if !create {
		return "", false, nil
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", false, err
	}
	id = hex.EncodeToString(b)
	if err := writePin(p.path(QuarantineIDFile), id); err != nil {
		return "", false, err
	}
	return id, true, nil
}

// writePin replaces path with value and a newline, atomically (temp file
// and rename), mode 0644, owned by the agent's user (root in production).
func writePin(path, value string) error {
	fail := func(err error) error { return fmt.Errorf("tulis %s: %w", path, err) }
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fail(err)
	}
	tmp := f.Name()
	defer os.Remove(tmp) // no-op after a successful rename
	if err := f.Chmod(pinFileMode); err != nil {
		f.Close()
		return fail(err)
	}
	if _, err := f.WriteString(value + "\n"); err != nil {
		f.Close()
		return fail(err)
	}
	if err := syncFileFn(f); err != nil {
		f.Close()
		return fail(err)
	}
	if err := f.Close(); err != nil {
		return fail(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fail(err)
	}
	// The rename survives a crash only once the directory is synced.
	if err := syncDirFn(filepath.Dir(path)); err != nil {
		return fail(fmt.Errorf("%w: %w", ErrUnsynced, err))
	}
	return nil
}

// syncFileFn and syncDirFn are the two fsyncs of writePin; tests replace
// them to see that a lock file write reaches the disk (OpenedAt, OpenDone).
var (
	syncFileFn = func(f *os.File) error { return f.Sync() }
	syncDirFn  = syncDir
)

// syncDir fsyncs dir, so a rename or removal in it is on disk.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// keepBitValue is what the keep bit's file holds.
const keepBitValue = "1"

// SetQuarantineKeepsMarker writes the keep bit (QuarantineKeepMarkerFile):
// "the promote lock marker is kept for the candidate this agent read
// writable". It is written after the quarantine's role pin and only while the
// role pin reads quarantined, so no bit ever stands under another role.
func (p *Pins) SetQuarantineKeepsMarker() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.reload(); err != nil {
		return err
	}
	if p.role != roleQuarantined {
		return fmt.Errorf("keep bit not written: the role pin is %q, not quarantined", p.role)
	}
	return writePin(p.path(QuarantineKeepMarkerFile), keepBitValue)
}

// QuarantineKeepsMarker reads the keep bit: true only for a role pin that
// reads quarantined and a bit file that holds exactly the bit. A missing
// file (an older agent's quarantine pin has none) is false without an error;
// a file or pin that cannot be read, or text that is not the bit, is an
// error and the callers treat it as false: an unreadable bit never keeps a
// marker.
func (p *Pins) QuarantineKeepsMarker() (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.reload(); err != nil {
		return false, err
	}
	if p.role != roleQuarantined {
		return false, nil
	}
	v, ok, err := readPinFile(p.path(QuarantineKeepMarkerFile))
	if err != nil || !ok {
		return false, err
	}
	if v != keepBitValue {
		return false, fmt.Errorf("%s holds %q, not the keep bit", p.path(QuarantineKeepMarkerFile), cutText(v, 20))
	}
	return true, nil
}

// clearQuarantineKeepsMarker removes the keep bit; none is not an error. The
// caller holds mu.
func (p *Pins) clearQuarantineKeepsMarker() error {
	return removeFile(p.path(QuarantineKeepMarkerFile))
}

// dropQuarantineKeepsMarker removes the keep bit under mu: a rebuild's load
// is about to replace the data and the accounts the bit vouched for.
func (p *Pins) dropQuarantineKeepsMarker() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.clearQuarantineKeepsMarker()
}

// SetLoadMarkerPending records, before a load changes anything, that the
// promote lock marker of this server must be looked at once the load is
// over (LoadMarkerPendingFile). It returns the generation written; the
// record is removed only for that generation (ClearLoadMarkerPending), so
// that a load that began after a reader read the record is never erased by
// it.
//
// A set-role record that stands is kept a set-role record (review W6 m-1):
// the load's new generation keeps roleRecordPrefix, so that the retry stays
// the stronger one (dbp-nobody over an absent marker, whatever the role)
// instead of falling back to the after-load rule. A load over no record, a
// load record or a record that cannot be read writes a plain load record.
func (p *Pins) SetLoadMarkerPending() (gen string, err error) {
	return p.setMarkerPending("")
}

// roleRecordPrefix starts the generation of a record written by root's
// set-role away from quarantined (SetRoleMarkerPending). An older agent
// reads it as any other generation.
const roleRecordPrefix = "role-"

// SetRoleMarkerPending is SetLoadMarkerPending for root's set-role away
// from quarantined when its marker step failed (review W6 rr1-1): the
// generation starts with roleRecordPrefix, so that the agent's step for
// this record does what set-role's own step does and writes dbp-nobody over
// an absent marker too, whatever the role (IsRoleMarkerRecord).
func (p *Pins) SetRoleMarkerPending() (gen string, err error) {
	return p.setMarkerPending(roleRecordPrefix)
}

// IsRoleMarkerRecord is whether gen is the generation of a record written
// by SetRoleMarkerPending.
func IsRoleMarkerRecord(gen string) bool { return strings.HasPrefix(gen, roleRecordPrefix) }

// setMarkerPending writes the record with a new generation that starts
// with prefix; with an empty prefix, a set-role record that stands keeps its
// kind (SetLoadMarkerPending).
func (p *Pins) setMarkerPending(prefix string) (gen string, err error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("buat nomor catatan: %w", err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if prefix == "" {
		if v, ok, rerr := readPinFile(p.path(LoadMarkerPendingFile)); rerr == nil && ok && IsRoleMarkerRecord(v) {
			prefix = roleRecordPrefix
		}
	}
	gen = prefix + hex.EncodeToString(b)
	if err := writePin(p.path(LoadMarkerPendingFile), gen); err != nil {
		return "", err
	}
	return gen, nil
}

// LoadMarkerPending reads the record. A record that stands but cannot be
// read (wrong mode, a directory, empty) is pending with an empty
// generation and the reason as err: unreadable is never "none". A missing
// file is not pending.
func (p *Pins) LoadMarkerPending() (gen string, pending bool, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	v, ok, err := readPinFile(p.path(LoadMarkerPendingFile))
	if err != nil {
		return "", true, err
	}
	if !ok {
		return "", false, nil
	}
	if v == "" {
		return "", true, fmt.Errorf("%s kosong", p.path(LoadMarkerPendingFile))
	}
	return v, true, nil
}

// ClearLoadMarkerPending removes the record when it still holds gen; an
// empty gen removes whatever stands (the step that read the marker after
// a record that cannot be read, a role change of root). A record of
// another generation (a load began meanwhile) is kept.
func (p *Pins) ClearLoadMarkerPending(gen string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	path := p.path(LoadMarkerPendingFile)
	if gen != "" {
		v, ok, err := readPinFile(path)
		if err != nil {
			return err
		}
		if !ok || v != gen {
			return nil
		}
	}
	return removeFile(path)
}
