package mysql

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/config"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/agent/probe"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Internals the external tests (package mysql_test) exercise directly.

// PreflightFacts is what mysql.preflight reads from the server and the host.
type PreflightFacts = preflightFacts

// EvaluatePreflight turns facts into checks without a server.
var EvaluatePreflight = evaluatePreflight

// BinlogBlock is what the managed block says about the binary log.
type BinlogBlock = binlogBlock

// Config rendering and the restart decision, testable without a server.
var (
	RenderConfig   = renderConfig
	RestartReasons = restartReasons
	ParseOptions   = parseOptions
	NotInEffect    = notInEffect
	TLSAvailable   = tlsAvailable
)

// FlushTablesMinVersion is the first MySQL release with FLUSH_TABLES.
const FlushTablesMinVersion = flushTablesMinVersion

// Snapshot helpers, testable without a server.
var (
	DumpGrantsFor     = dumpGrantsFor
	LoadArgs          = loadArgs
	DumpGTIDMode      = dumpGTIDMode
	ClientDefaults    = clientDefaults
	FindClientToolErr = findClientTool
)

// DumpArgs and ProbeArgs are the dump's arguments without TLS options;
// SourceDumpArgs and SourceProbeArgs add p's.
func DumpArgs(defaultsFile string, databases []string, gtidPurged string) []string {
	return dumpArgs(defaultsFile, databases, gtidPurged, clientTLS{})
}

func ProbeArgs(defaultsFile string, databases []string) []string {
	return probeArgs(defaultsFile, databases, clientTLS{})
}

func SourceDumpArgs(defaultsFile string, p proto.SnapshotParams, gtidPurged string) []string {
	return dumpArgs(defaultsFile, p.Databases, gtidPurged, sourceTLS(p))
}

func SourceProbeArgs(defaultsFile string, p proto.SnapshotParams) []string {
	return probeArgs(defaultsFile, p.Databases, sourceTLS(p))
}

// SourceTLSOptions are the TLS lines of the master's option file for p.
func SourceTLSOptions(p proto.SnapshotParams) string { return sourceTLS(p).options() }

// CaptureDumpGTID writes chunks through the dump's counting writer and
// parses the GTID header from what it kept.
func CaptureDumpGTID(chunks []string) (string, bool) {
	c := &countingWriter{w: io.Discard}
	for _, ch := range chunks {
		c.Write([]byte(ch))
	}
	return parseDumpGTID(c.head)
}

// Replication statement builders and validators, testable without a server.
var (
	WildDoTablePatterns = wildDoTablePatterns
	FilterStatement     = filterStatement
	SourceStatement     = sourceStatement
	QuoteLiteral        = quotePassword
	ValidGTIDSet        = validGTIDSet
	DBNameRe            = dbNameRe
)

// Installer is what mysql.install runs commands, reads files and downloads
// through before MySQL is installed.
type Installer = installer

// SetInstallHooks makes mysql.install use inst, and newHost to find the
// MySQL it installed.
func SetInstallHooks(d *Driver, inst Installer, newHost func(config.Config, CredentialStore, probe.System, *slog.Logger) (Host, error)) {
	d.inst, d.newHost = inst, newHost
}

// NewRealInstaller is the production installer; rt replaces the HTTP
// transport when not nil.
func NewRealInstaller(sys probe.System, rt http.RoundTripper) Installer {
	return realInstaller{sys: sys, transport: rt}
}

// SetInstallCancelWait changes how long a cancelled installer command gets
// after SIGTERM; it returns the function that restores it.
func SetInstallCancelWait(d time.Duration) (restore func()) {
	old := installCancelWait
	installCancelWait = d
	return func() { installCancelWait = old }
}

// Install helpers, testable without a server.
var (
	TemporaryPassword = temporaryPassword
	RandomPassword    = randomPassword
)

// MissingReplicaGrants is what the replica preflight finds missing in
// grants (SHOW GRANTS rows) of account.
func MissingReplicaGrants(grants []string, account string) []string {
	return missingGrants(grants, account, replicaGrants)
}

// Health helpers, testable without a server.
var (
	SystemStats     = systemStats
	BinlogOldestAge = binlogOldestAge
)

// ClaimRole and ClaimSource are the claims the handlers make after a
// successful configure, configureReplication, dumpFrom or cloneFrom.
func (p *Pins) ClaimRole(role string) error             { return p.claimRole(role) }
func (p *Pins) ClaimSource(host string, port int) error { return p.claimSource(host, port) }

// SettleRebuilt is what mysql.configureReplication does to the role pin
// after it succeeded toward host:port.
func (p *Pins) SettleRebuilt(host string, port int) (bool, error) { return p.settleRebuilt(host, port) }

// SettleRebuilt is the driver's end of a quarantine after a successful
// mysql.configureReplication toward host:port.
func (d *Driver) SettleRebuilt(host string, port int) error {
	return d.settleRebuilt(context.Background(), host, port)
}

// HostWithoutPort is a processlist HOST without its port.
var HostWithoutPort = hostWithoutPort

// SetCommandHook calls seen with every child process command the agent
// builds; it returns the function that restores the default.
func SetCommandHook(seen func(*exec.Cmd)) (restore func()) {
	old := newCommand
	newCommand = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		cmd := old(ctx, name, args...)
		seen(cmd)
		return cmd
	}
	return func() { newCommand = old }
}

// TLS directory operations, testable without a server.
var (
	TrustTLS        = trustTLS
	RequestTLS      = requestTLS
	MatchServedCert = matchServedCert
)

// SetReadPeer replaces how the driver reads another server's globals.
//
// A peer faked this way holds no sign: the read that asks for one
// (readPeerSign) is answered by f too, with SignHeld false, so that a
// test of a promote that fakes the old master keeps faking it.
func SetReadPeer(f func(context.Context, proto.PeerCred, time.Duration) PeerState) (restore func()) {
	old, oldSign, oldMarked := readPeer, readPeerSign, readPeerMarkedFn
	readPeer = f
	readPeerSign = func(ctx context.Context, c proto.PeerCred, d time.Duration, _ string) PeerState {
		st := f(ctx, c, d)
		st.SignHeld, st.SignHolder = false, 0
		return st
	}
	// The marked read of a faked peer is the fake's state with the default
	// marker (SetDefaultMarker) unless the fake says something of its own.
	readPeerMarkedFn = func(ctx context.Context, c proto.PeerCred, d time.Duration, _ string) PeerState {
		st := f(ctx, c, d)
		st.SignHeld, st.SignHolder = false, 0
		return withFakeMarker(st)
	}
	return func() { readPeer, readPeerSign, readPeerMarkedFn = old, oldSign, oldMarked }
}

// SetReadPeerSign replaces how the driver reads another server's globals
// together with one of its signs (the old master's last read before
// writes are opened).
func SetReadPeerSign(f func(context.Context, proto.PeerCred, time.Duration, string) PeerState) (restore func()) {
	old, oldMarked := readPeerSign, readPeerMarkedFn
	readPeerSign = f
	// A marked read that asks for a sign is the sign read of the fake; one
	// that asks for none stays what it was.
	readPeerMarkedFn = func(ctx context.Context, c proto.PeerCred, d time.Duration, sign string) PeerState {
		if sign == "" {
			return oldMarked(ctx, c, d, sign)
		}
		return withFakeMarker(f(ctx, c, d, sign))
	}
	return func() { readPeerSign, readPeerMarkedFn = old, oldMarked }
}

// CheckLoadMarker is the step after a load, on db (checkLoadMarker).
func (d *Driver) CheckLoadMarker(ctx context.Context, db *sql.DB, gen string) error {
	return d.checkLoadMarker(ctx, db, gen)
}

// LoadMarkerKept is the operator text of a failed step after a load.
var LoadMarkerKept = loadMarkerKept

// SetMasterOwnTxRead replaces the master's own-transactions read (f gets the
// asking connection's *sql.DB or *sql.Conn as a QueryRowContext-er).
func SetMasterOwnTxRead(f func(ctx context.Context) error) (restore func()) {
	old := masterOwnTxRead
	masterOwnTxRead = func(ctx context.Context, q rowQuerier, uuid string) (bool, error) {
		if err := f(ctx); err != nil {
			return false, err
		}
		return old(ctx, q, uuid)
	}
	return func() { masterOwnTxRead = old }
}

// BehindRefusal is caughtUp's refusal (P367).
var BehindRefusal = behindRefusal

// The intent signs and their texts.
const (
	SignPromoteOpen            = signPromoteOpen
	SignPromoteUnlock          = signPromoteUnlock
	TextSignOpenHeld           = textSignOpenHeld
	TextSignUnlockHeld         = textSignUnlockHeld
	TextSignOpenHeldRestart    = textSignOpenHeldRestart
	TextUnlockSignSeen         = textUnlockSignSeen
	TextRoleWrittenClearFailed = textRoleWrittenClearFailed
	TextSignOpenHeldAfterOpen  = textSignOpenHeldAfterOpen
)

type (
	SignConn      = signConn
	SignHeldError = signHeldError
)

// SetUnlockSignHolder makes the unlock sign of mysql.setReadOnly{on:false}
// read as held by a holder that could not be read (id 0).
func SetUnlockSignHolder(holder uint64) (restore func()) {
	old := takeUnlockSign
	takeUnlockSign = func(_ context.Context, _ Host, sign string) (*signConn, error) {
		return nil, signHeldError{Sign: sign, Holder: holder}
	}
	return func() { takeUnlockSign = old }
}

// TakeSign is takeSign.
func TakeSign(ctx context.Context, h Host, sign string) (*SignConn, error) {
	return takeSign(ctx, h, sign)
}

// ArmGuard gives the guard the candidate's account, as lockForPromote
// does, without a connected replica.
func (d *Driver) ArmGuard(c proto.PeerCred) { d.armGuard(c) }

// GTIDHasUUID reports whether a GTID set holds a transaction of uuid.
var GTIDHasUUID = gtidHasUUID

// SetWriteLock replaces how mysql.lockForPromote writes the lock file:
// f's nil is a lock written.
func SetWriteLock(f func(*Pins, PromoteLock) error) (restore func()) {
	old := writeLock
	writeLock = func(p *Pins, l PromoteLock, mark func(*PromoteLock) (func(), error)) (PromoteLock, bool, error) {
		var undo func()
		if mark != nil {
			var err error
			if undo, err = mark(&l); err != nil {
				return PromoteLock{}, false, err
			}
		}
		if err := f(p, l); err != nil {
			// As WriteLockIfNoneMarked does when the lock file cannot be
			// written: the marker goes back to dbp-nobody and armed(N) goes
			// with it (ruling R284 A2).
			if undo != nil {
				undo()
			}
			return PromoteLock{}, false, err
		}
		return l, true, nil
	}
	return func() { writeLock = old }
}

// SetProbePeer replaces how the driver probes another server.
func SetProbePeer(f func(context.Context, string, int, time.Duration) error) (restore func()) {
	old := probePeer
	probePeer = f
	return func() { probePeer = old }
}

// SetProbeSpacing changes the pause between emergency probes.
func SetProbeSpacing(d time.Duration) (restore func()) {
	old := probeSpacing
	probeSpacing = d
	return func() { probeSpacing = old }
}

// GTID set helpers and the mysqlbinlog parser, testable without a server.
func NormalizeGTIDSet(s string) (string, error) {
	g, err := parseGTIDSet(s)
	if err != nil {
		return "", err
	}
	return g.String(), nil
}

var GTIDCount = gtidCount

// ParseBinlogText is the GTID set of mysqlbinlog's output.
func ParseBinlogText(text string) (string, error) {
	g, err := parseBinlogText(strings.NewReader(text))
	if err != nil {
		return "", err
	}
	return g.String(), nil
}

// BinlogIndexPath finds the binary log index of l without a server.
var BinlogIndexPath = binlogIndexPath

// SetPromoteCrash makes mysql.promote call f at its crash points.
func SetPromoteCrash(f func(stage string)) (restore func()) {
	old := promoteCrash
	promoteCrash = f
	return func() { promoteCrash = old }
}

// SetRelayWait changes step 3's bound and its stall time.
func SetRelayWait(sec int, stall time.Duration) (restore func()) {
	oldSec, oldStall := relayWaitSec, relayStall
	relayWaitSec, relayStall = sec, stall
	return func() { relayWaitSec, relayStall = oldSec, oldStall }
}

// SetRelayLogEvery changes how often step 3 checks the relay log.
func SetRelayLogEvery(d time.Duration) (restore func()) {
	old := relayLogEvery
	relayLogEvery = d
	return func() { relayLogEvery = old }
}

// SeenAddr is the address of a host the replicas-seen file holds.
var SeenAddr = seenAddr

// SetResolver replaces the seen check's forward and reverse lookups.
func SetResolver(ip func(context.Context, string) ([]net.IP, error), addr func(context.Context, string) ([]string, error)) (restore func()) {
	oldIP, oldAddr := lookupIP, lookupAddr
	lookupIP, lookupAddr = ip, addr
	return func() { lookupIP, lookupAddr = oldIP, oldAddr }
}

// SetInterfaceAddrs replaces the list of this machine's addresses the
// locality check of mysql.connect reads.
func SetInterfaceAddrs(f func() ([]net.Addr, error)) (restore func()) {
	old := interfaceAddrs
	interfaceAddrs = f
	return func() { interfaceAddrs = old }
}

// LocalMySQL is the locality check of mysql.connect and the stored account.
// LocalMySQLDial is the address the locality check returns for host.
var LocalMySQLDial = localMySQL

func LocalMySQL(ctx context.Context, host string) error {
	_, err := localMySQL(ctx, host)
	return err
}

// SetRepointHook makes mysql.repoint call f at its test points.
func SetRepointHook(f func(stage string)) (restore func()) {
	old := repointHook
	repointHook = f
	return func() { repointHook = old }
}

// SetRepointIOWait changes how long mysql.repoint waits for the receiver.
func SetRepointIOWait(d time.Duration) (restore func()) {
	old := repointIOWait
	repointIOWait = d
	return func() { repointIOWait = old }
}

// ScanLeftover runs mysql.leftover's parser over mysqlbinlog output text
// for the transactions of set.
func ScanLeftover(set, text string) (proto.LeftoverResult, error) {
	var res proto.LeftoverResult
	g, err := parseGTIDSet(set)
	if err != nil {
		return res, err
	}
	sc := newLeftoverScan(g)
	for _, l := range strings.Split(text, "\n") {
		if err := sc.line(l); err != nil {
			return res, err
		}
	}
	err = sc.result(&res)
	return res, err
}

// MarkRebuildLoad sets the rebuild-load mark as a snapshot from host:port
// does once read-only is lifted; ok is false when the pins do not allow
// one (not quarantined under host:port). clear ends it.
func (d *Driver) MarkRebuildLoad(host string, port int) (clear func(), ok bool) {
	m := d.rebuildMark(host, port)
	m.set()
	return m.clear, m != nil
}

// RebuildLoadMarked reports whether a rebuild-load mark is set.
func (d *Driver) RebuildLoadMarked() bool {
	d.rebuild.mu.Lock()
	defer d.rebuild.mu.Unlock()
	return d.rebuild.active
}

// MarkRebuildLoaded records a successful CLONE from host:port, as
// cloneFrom does on a quarantined server under that source.
func (d *Driver) MarkRebuildLoaded(host string, port int) bool {
	m := d.rebuildMark(host, port)
	m.done(true, nil)
	return m != nil
}

// HoldPromoteMu takes the lock promote commands and the guard share, as
// a running repoint does; release gives it back.
func (d *Driver) HoldPromoteMu() (release func()) {
	d.promoteMu.Lock()
	return d.promoteMu.Unlock
}

// LeftoverSetFile is the file under the salvage directory that keeps the
// last mysql.leftover set.
const LeftoverSetFile = leftoverSetFile

// SetLeftoverRemover replaces how the leftover set file is removed (under
// the salvage directory root dir) until restore is called.
func SetLeftoverRemover(f func(root *os.Root, dir string) error) (restore func()) {
	old := removeLeftoverFile
	removeLeftoverFile = f
	return func() { removeLeftoverFile = old }
}

// The start lock (startlock.go).
var (
	WithStartLockLine    = withStartLockLine
	WithoutStartLockLine = withoutStartLockLine
	PrintDefaultsArgs    = printDefaultsArgs
	StartLockStatus      = startLockStatus
	WriteStartLock       = writeStartLock
	StartLockLinePresent = startLockLinePresent
	ReadManagedContent   = readManagedContent
	MACAllows            = macAllows
	OptionName           = optionName
	BaseDirOptionFile    = baseDirOptionFile
	RootOnlyPath         = rootOnlyPath
	LockDirProblem       = lockDirProblem
	BaseDirTail          = baseDirTail
	ReasonWithTail       = reasonWithTail
	BypassReason         = bypassReason
	SystemdUnits         = systemdUnits
	InitScripts          = initScripts
)

// LockStart is lockStart (the start lock written and checked, as for a
// quarantine).
func (d *Driver) LockStart(ctx context.Context, h Host) proto.StartLockState {
	return d.lockStart(ctx, h)
}

// StartBypassed is startBypassed.
func (d *Driver) StartBypassed() bool { return d.startBypassed() }

// MaxStartLockReason bounds a start lock state's reason.
const MaxStartLockReason = maxStartLockReason

// CheckStartLock is today's start lock check, bounded as startLockStatus
// bounds it, without the <basedir>/my.cnf judgement.
func CheckStartLock(ctx context.Context, h Host) proto.StartLockState {
	return boundStartLock(checkStartLock(ctx, h))
}

// StartLockContent is what the start lock file holds.
const StartLockContent = startLockContent

// SetMACConfinement replaces the AppArmor/SELinux detection; it returns
// the function that restores it.
func SetMACConfinement(f func(Layout) string) (restore func()) {
	old := macConfinement
	macConfinement = f
	return func() { macConfinement = old }
}

// SetLookupUser replaces the account lookup of the start lock check; it
// returns the function that restores it.
func SetLookupUser(f func(name string) (*user.User, error)) (restore func()) {
	old := lookupUser
	lookupUser = f
	return func() { lookupUser = old }
}

// SetLookupGroupIDs replaces the group lookup of the service account's
// run of --print-defaults.
func SetLookupGroupIDs(f func(u *user.User) ([]string, error)) (restore func()) {
	old := lookupGroupIDs
	lookupGroupIDs = f
	return func() { lookupGroupIDs = old }
}

// SetListHome replaces the listing of the service account's home; it
// returns the function that restores it.
func SetListHome(f func(path string) ([]string, error)) (restore func()) {
	old := listHome
	listHome = f
	return func() { listHome = old }
}

// SetReadXattr replaces the extended attribute reader; it returns the
// function that restores it.
func SetReadXattr(f func(path, name string) (string, error)) (restore func()) {
	old := readXattr
	readXattr = f
	return func() { readXattr = old }
}

// The start lock's guard and release (startlock_guard.go).
var ScanBootstrapFailure = scanBootstrapFailure

// SetWriteConfigHook makes every write of the managed config first call f,
// failing with its error; it returns the function that restores it.
func SetWriteConfigHook(f func(content string) error) (restore func()) {
	old := writeConfigHook
	writeConfigHook = f
	return func() { writeConfigHook = old }
}

// SetRemoveStartLockFile replaces the removal of a start lock file; it
// returns the function that restores it.
func SetRemoveStartLockFile(f func(path string) error) (restore func()) {
	old := removeStartLockFile
	removeStartLockFile = f
	return func() { removeStartLockFile = old }
}

// SetClearLock replaces Pins.ClearLock where a quarantine calls it; it
// returns the function that restores it.
func SetClearLock(f func(*Pins) error) (restore func()) {
	old := clearLock
	clearLock = f
	return func() { clearLock = old }
}

// The managed config's cross-process lock (startlock.go).
var (
	ConfigLockPath = configLockPath
	FlockConfig    = flockConfig
)

// SetStartLockProved sets the proof that this agent run PERSISTed
// read-only ON (startLockProved), as a quarantine would.
func (d *Driver) SetStartLockProved(v bool) {
	d.promoteMu.Lock()
	d.startLockProved = v
	d.promoteMu.Unlock()
}

// Replica port record (seen_ports).
var (
	ReadSeenPorts = readSeenPorts
	ReplicaPorts  = replicaPorts
)

// The promote lock's replica reads (R-033).
var (
	ReadableAtLock = readableAtLock
	AnsweredError  = answeredError
	ReadListed     = readListed
	ReadListedSign = readListedSign
)

// MaxPeerReads bounds the replica reads made at once.
const MaxPeerReads = maxPeerReads

// SetBeforeLockRecord calls f in mysql.lockForPromote after the candidate's
// Binlog Dump thread was found and before the replicas are recorded.
func SetBeforeLockRecord(f func()) (restore func()) {
	old := beforeLockRecord
	beforeLockRecord = f
	return func() { beforeLockRecord = old }
}

// ObserveReplicas is d.observeReplicas.
func ObserveReplicas(d *Driver, ctx context.Context, db *sql.DB, now time.Time, also ...string) ([]string, []int, error) {
	return d.observeReplicas(ctx, db, now, also...)
}

// SetAfterForgetRead calls f in ForgetLockHost between its read of the
// lock and its write.
func SetAfterForgetRead(f func()) (restore func()) {
	old := afterForgetRead
	afterForgetRead = f
	return func() { afterForgetRead = old }
}

// HoldLockFlock takes p's LockFlockFile, as a writer of the promote lock
// file does; release gives it back.
func HoldLockFlock(p *Pins) (release func(), err error) { return p.flockLock() }

// SetLockFlockWait changes how long a promote lock writer waits for the
// flock; it returns the function that restores it.
func SetLockFlockWait(d time.Duration) (restore func()) {
	old := lockFlockWait
	lockFlockWait = d
	return func() { lockFlockWait = old }
}

// Connection list internals.
var (
	ConnKind       = connKind
	ServiceAccount = serviceAccount
)

// ConnThread is one client thread as the connection list reads it.
type ConnThread = connThread

// GroupConnections groups threads into rows (no server).
var GroupConnections = groupConnections

// AgentProgramName is the connection attribute value of the agent's sessions.
const AgentProgramName = agentProgramName

// OwnIDQuery is the session id and server run boundedExec reads.
const OwnIDQuery = ownIDQuery

// ReadConnections reads the connection list from db.
var ReadConnections = readConnections

// Connection list filter, for the guard tests.
var (
	ReplicationThreadNames = replicationThreadNames
	PSArgs                 = psArgs
)

// ConnectionsPSQuery is the performance_schema thread query.
func ConnectionsPSQuery() string { return connectionsPSQuery }

// CheckApproval is the validity rule of a rebuild approval.
func CheckApproval(a RebuildApproval, role, source string, ips []net.IP, now time.Time) error {
	return checkApproval(a, role, source, ips, now)
}

// StartResultRecord is the content of the start-result file.
type StartResultRecord = startResult

// StartKindRecord is one kind of the start-result file.
type StartKindRecord = startKindRecord

// RecordStartResult is recordStartResult for a start bypassed only when
// its result says so.
func (d *Driver) RecordStartResult(r StartResultRecord) error {
	return d.recordStartResult(r, r.Result == proto.QuarantineStartBypassed)
}

// RecordJudgedStart is recordStartResult.
func (d *Driver) RecordJudgedStart(r StartResultRecord, bypassed bool) error {
	return d.recordStartResult(r, bypassed)
}

// SetEmitStartHook sets what runs as a start report is queued; the returned
// func restores the previous hook.
func SetEmitStartHook(f func(d *Driver)) func() {
	old := emitStartHook
	emitStartHook = f
	return func() { emitStartHook = old }
}

// SetQuarantined is setQuarantined.
func (d *Driver) SetQuarantined(newSource, addr string) error {
	return d.setQuarantined(newSource, addr)
}

// FlushEvents sends what the guard has queued, as the sender (RunEvents)
// does: true when the queue is empty, false when a send failed.
func (d *Driver) FlushEvents() bool { return d.sendQueued() }

// EventQueueCap is how many events wait for the panel at most.
const EventQueueCap = eventQueueCap

// EventQueue is the driver's queue of events for the panel, for its own
// tests.
type EventQueue struct{ q eventQueue }

func (q *EventQueue) Push(ev proto.Event) (dropped *proto.Event) { return q.q.push(ev) }
func (q *EventQueue) Front() (proto.Event, bool)                 { return q.q.front() }
func (q *EventQueue) PopFront()                                  { q.q.popFront() }

// Len is how many events are queued.
func (q *EventQueue) Len() int {
	q.q.mu.Lock()
	defer q.q.mu.Unlock()
	return len(q.q.items)
}

// Drain takes every queued event, oldest first.
func (q *EventQueue) Drain() []proto.Event {
	var out []proto.Event
	for {
		ev, ok := q.q.front()
		if !ok {
			return out
		}
		out = append(out, ev)
		q.q.popFront()
	}
}

// The lift gate (lift.go).
type (
	LiftGate = liftGate
	LiftHold = liftHold
)

func NewLiftGate(path string) *LiftGate { return newLiftGate(path) }

func (g *liftGate) Begin(ctx context.Context, db *sql.DB, logf func(level, format string, args ...any)) (*LiftHold, error) {
	return g.begin(ctx, db, logf)
}

func (g *liftGate) TryGuard() (release func(), free bool) {
	release, free, _ = g.tryGuard()
	return release, free
}

func (h *liftHold) End() error       { return h.end() }
func (h *liftHold) Abandon()         { h.abandon() }
func (h *liftHold) SuperWasOn() bool { return h.superWasOn() }

// LoadTrailer is what a full or named dump under h appends to its load.
func (h *liftHold) LoadTrailer(full bool) string { return h.loadTrailer(full) }

// FinishesLoad reports whether the agent puts back and flushes after a
// load under h.
func (h *liftHold) FinishesLoad(full bool) bool { return h.finishesLoad(full) }

// LiftGate is the driver's gate.
func (d *Driver) LiftGate() *LiftGate { return d.liftGate() }

// LiftLockPath is the lock file the driver's gate uses.
func (d *Driver) LiftLockPath() string { return d.liftLockPath() }

var (
	OpenLiftLock = openLiftLock
	LoadTrailer  = loadTrailer
)

// SetLiftLockWait shortens how long a job waits for a held lift lock.
func SetLiftLockWait(d time.Duration) (restore func()) {
	old := liftLockWait
	liftLockWait = d
	return func() { liftLockWait = old }
}

// SetRelocked sets the driver's relock report (guardQuarantined).
func (d *Driver) SetRelocked(f func(h Host, now time.Time, while string)) { d.relocked = f }

// ExpectingRefusal reports whether a load replaced the accounts and the
// guard has not logged in since.
func (d *Driver) ExpectingRefusal() bool { return d.expectingRefusal() }

// WritableAfterLoad reports the guard's "writable since the load" record.
func (d *Driver) WritableAfterLoad() bool { return d.writableAfterLoad() }

// LoadedFrom reports whether the driver keeps a load record for host:port.
func (d *Driver) LoadedFrom(host string, port int) bool {
	_, ok := d.loadedFrom(host, port)
	return ok
}

// SetGuardLockWaitTimeout shortens the guard's lock_wait_timeout (seconds).
func SetGuardLockWaitTimeout(sec int) (restore func()) {
	old := guardLockWaitTimeout
	guardLockWaitTimeout = sec
	return func() { guardLockWaitTimeout = old }
}

// SetGuardLockOpener replaces how tryGuard opens the lift lock file.
func SetGuardLockOpener(f func(path string, replace bool) (*os.File, error)) (restore func()) {
	old := openGuardLock
	openGuardLock = f
	return func() { openGuardLock = old }
}

// ErrWritableSinceLoad is T7.
var ErrWritableSinceLoad = errWritableSinceLoad

// ErrNoLoadRecord is the settle's refusal without a load record.
var ErrNoLoadRecord = errNoLoadRecord

// ReportRelocked is reportRelocked, as the guard calls it under promoteMu.
func (d *Driver) ReportRelocked(h Host, now time.Time, while string) {
	d.promoteMu.Lock()
	defer d.promoteMu.Unlock()
	d.reportRelocked(h, now, while)
}

// RecordRelock is recordRelock under promoteMu.
func (d *Driver) RecordRelock(t time.Time, while string) error {
	d.promoteMu.Lock()
	defer d.promoteMu.Unlock()
	return d.recordRelock(t, while)
}

// HasRelockedHook is whether Register wired a relock report.
func (d *Driver) HasRelockedHook() bool { return d.relocked != nil }

// SourceDatabases lists the non-system databases of the server p logs in
// to, as a full dump's load lists its source (sourceDatabases), with h's
// mysql client.
func SourceDatabases(ctx context.Context, h Host, p proto.ConnectParams) ([]string, error) {
	loadBin, err := findClientTool(h.Layout().MysqldPath, "mysql")
	if err != nil {
		return nil, err
	}
	f, err := writeDefaultsFile(h, p, "", 0, clientTLS{})
	if err != nil {
		return nil, err
	}
	defer os.Remove(f)
	return sourceDatabases(ctx, h, loadBin, f, clientTLS{})
}

// SourceListQuery is the statement a source's listing of databases runs.
const SourceListQuery = sourceListQuery

// ErrSecondListFailed is T11.
var ErrSecondListFailed = errSecondListFailed

// Running the binary log tools and the error log's tail as the owner of
// the directory they read (svcuid.go).
var (
	ServiceCredential = serviceCredential
	ExecAsService     = execAsService
	ReadBootLogTail   = readBootLogTail
	ErrServiceRoot    = errServiceRoot
)

// SetLstatOwner replaces how serviceCredential reads a directory's owner
// (its mode reads 0755); it returns the function that restores it.
func SetLstatOwner(f func(path string) (uid, gid uint32, err error)) (restore func()) {
	return SetLstatOwnerMode(func(path string) (uint32, uint32, os.FileMode, error) {
		uid, gid, err := f(path)
		return uid, gid, 0o755, err
	})
}

// SetLstatOwnerMode is SetLstatOwner with the directory's permission bits.
func SetLstatOwnerMode(f func(path string) (uid, gid uint32, perm os.FileMode, err error)) (restore func()) {
	old := lstatOwner
	lstatOwner = f
	return func() { lstatOwner = old }
}

// ServiceWaitDelay bounds the wait for a command's output once it was
// stopped or exited, for a command run as another account.
const ServiceWaitDelay = serviceWaitDelay

// SetAccountGrantsReadHook runs f once the listing proof has read the
// grant rows, before it puts the session's settings back.
func SetAccountGrantsReadHook(f func()) (restore func()) {
	old := accountGrantsRead
	accountGrantsRead = f
	return func() { accountGrantsRead = old }
}

// SetOpenExec replaces how a write-opening statement of mysql.promote is
// sent on its connection.
func SetOpenExec(f func(ctx context.Context, c *sql.Conn, q string) error) (restore func()) {
	old := openExec
	openExec = func(ctx context.Context, c *sql.Conn, _ *adminSession, q string) error { return f(ctx, c, q) }
	return func() { openExec = old }
}

// SetOpenSettleHook calls f at the start of every settling try; an error
// fails the try.
func SetOpenSettleHook(f func() error) (restore func()) {
	old := openSettleHook
	openSettleHook = f
	return func() { openSettleHook = old }
}

// SetOpenSettle changes the bound of a settling try and the pause between
// two.
func SetOpenSettle(try, pause time.Duration) (restore func()) {
	oldTry, oldPause := openSettleTry, openSettlePause
	openSettleTry, openSettlePause = try, pause
	return func() { openSettleTry, openSettlePause = oldTry, oldPause }
}

// InstanceBoot is the start of the mysqld db is connected to, as the
// promoting marker records it.
func InstanceBoot(ctx context.Context, db *sql.DB) (int64, error) {
	c, err := db.Conn(ctx)
	if err != nil {
		return 0, err
	}
	defer c.Close()
	return instanceBoot(ctx, c), nil
}

// SettleOpenOnce is one settling try of the connection connID of the
// mysqld started at boot, on db.
func SettleOpenOnce(ctx context.Context, db *sql.DB, connID uint64, boot int64) (readOnly bool, err error) {
	return settleOpenOnce(ctx, Promoting{ConnID: connID, Boot: boot},
		func(context.Context) (*sql.DB, func(), error) { return db, func() {}, nil })
}

// SetOpenReadFlags replaces how the flags are read after a write-opening
// statement was answered with an error packet.
func SetOpenReadFlags(f func(ctx context.Context, db *sql.DB) (ro, sro bool, err error)) (restore func()) {
	old := openReadFlags
	openReadFlags = f
	return func() { openReadFlags = old }
}

// Execer is what OpenWrites and LockWrites send their statements on.
type Execer = execer

// SetFlagExec replaces the execer the driver's lock and unlock paths send
// OpenWrites and LockWrites on: f wraps the real one.
func SetFlagExec(f func(Execer) Execer) (restore func()) {
	old := flagExec
	flagExec = func(db execer) execer { return f(old(db)) }
	return func() { flagExec = old }
}

// The read-only flag decisions, testable without a server.
var (
	ResumeOpen             = resumeOpen
	VerifyOldRefusal       = verifyOldRefusal
	RecheckOldRefusal      = recheckOldRefusal
	UnlockCandidateRefusal = unlockCandidateRefusal
	NewMasterRefusal       = newMasterRefusal
	OldSourceRefusal       = oldSourceRefusal
	GuardCandidateStep     = guardCandidateStep
)

// GuardStep is guardCandidateStep's answer.
type GuardStep = guardStep

const (
	GuardUnreachable = guardUnreachable
	GuardPromoted    = guardPromoted
	GuardAppsLocked  = guardAppsLocked
	GuardGraceStart  = guardGraceStart
	GuardGraceDone   = guardGraceDone
)

// LockRecheck is how often the guard reads again a candidate or listed
// replica that keeps the lock.
const LockRecheck = lockRecheck

// OpenStep is resumeOpen's answer.
type OpenStep = openStep

const (
	OpenVerify = openVerify
	OpenResume = openResume
	OpenFinish = openFinish
	OpenRefuse = openRefuse
)

// The restart read-only rule (restart_readonly.go).
type FlagValues = flagValues

var RestartReadOnly = restartReadOnly

var OptionFlagValue = optionFlagValue

// FakeCopyAgent registers on reg what Register does for strict mode and a
// rebuild's copy (the gate, mysql.dumpFrom and mysql.cloneFrom, mysql.dropDatabases,
// mysql.stopReplica, mysql.rebuildApproval and mysql.endRebuildApproval)
// for a driver over the pins in pinDir whose copy jobs run copy in place
// of the real one, on runner. A nil h is a stand-in without MySQL.
func FakeCopyAgent(reg *commands.Registry, pinDir string, h Host, runner *jobs.Runner,
	copy func(j *jobs.Job) (proto.SnapshotResult, error)) (*Driver, error) {
	p, err := LoadPins(pinDir)
	if err != nil {
		return nil, err
	}
	if h == nil {
		h = stubHost{data: pinDir}
	}
	d := &Driver{pins: p, Host: h, Jobs: runner}
	reg.SetGate(d.strictGate)
	fake := func(j *jobs.Job, _ Host, _ proto.SnapshotParams, _ *loadMark) (proto.SnapshotResult, error) {
		return copy(j)
	}
	d.registerSnapshotJob(reg, "mysql.cloneFrom", methodClone, fake)
	d.registerSnapshotJob(reg, "mysql.dumpFrom", methodDump, fake)
	d.registerDatabases(reg)
	d.registerReplication(reg)
	d.registerRebuildApproval(reg)
	return d, nil
}

// stubHost is a Host without MySQL: Open fails; its layout only holds the CA
// file of a verified request; its other methods are never called (a nil
// Host inside).
type stubHost struct {
	Host
	data string
}

func (h stubHost) Layout() Layout { return Layout{DataDir: h.data} }

func (stubHost) Open(context.Context) (*sql.DB, error) {
	return nil, errors.New("MySQL uji tidak tersambung")
}

// EffectiveFlags are the read-only flags each --print-defaults run of
// readEffectiveOptions reads for h.
func EffectiveFlags(ctx context.Context, h Host) ([]FlagValues, error) {
	runs, err := readEffectiveOptions(ctx, h)
	if err != nil {
		return nil, err
	}
	var flags []FlagValues
	for _, o := range runs {
		flags = append(flags, o.Flags)
	}
	return flags, nil
}

// EffectiveInitFiles are the init_file arguments, as mysqld printed them,
// of each --print-defaults run of readEffectiveOptions for h.
func EffectiveInitFiles(ctx context.Context, h Host) ([][]string, error) {
	runs, err := readEffectiveOptions(ctx, h)
	if err != nil {
		return nil, err
	}
	var out [][]string
	for _, o := range runs {
		var raw []string
		for _, a := range o.InitFileArgs {
			raw = append(raw, a.Raw)
		}
		out = append(out, raw)
	}
	return out, nil
}

// SetLockedVerdict replaces the verdict promote asks on a server that is
// read-only for applications (lockedVerdict).
func SetLockedVerdict(f func(d *Driver, j *jobs.Job, db *sql.DB, p proto.PromoteParams, appsLocked bool) (openOwn bool, err error)) (restore func()) {
	old := lockedVerdictOf
	lockedVerdictOf = func(d *Driver, j *jobs.Job, db *sql.DB, p proto.PromoteParams, appsLocked bool) (bool, *oldRead, error) {
		openOwn, err := f(d, j, db, p, appsLocked)
		return openOwn, nil, err
	}
	return func() { lockedVerdictOf = old }
}

// TextPromoteAppsLocked is promote's refusal on read_only ON with
// super_read_only OFF.
var TextPromoteAppsLocked = textPromoteAppsLocked

// SetGuardRaceHook runs f at the guard's stages "lock-read" (the round has
// read the lock file) and "before-open" (the guard is about to open an
// expired lock).
func SetGuardRaceHook(f func(stage string)) (restore func()) {
	old := guardRaceHook
	guardRaceHook = f
	return func() { guardRaceHook = old }
}

// ConfigureMayLift is mysql.configure's mayLift.
func (d *Driver) ConfigureMayLift() (release func(), err error) { return d.configureMayLift() }

// LockAddrs is lockAddrs: the addresses each host of creds is read at
// when a promote lock is taken.
func LockAddrs(ctx context.Context, creds []proto.PeerCred) map[string][]string {
	return lockAddrs(ctx, creds)
}

// MaxAddrsPerName is how many addresses of a replica name a lock keeps.
const MaxAddrsPerName = maxAddrsPerName

// StoredSuperFirst is p as read with super_read_only stored before
// read_only.
func StoredSuperFirst(p FlagValues) FlagValues {
	p.superFirst = true
	return p
}

var SuperStoredFirst = superStoredFirst

// RestartReadOnlyNow is restartReadOnlyNow.
func (d *Driver) RestartReadOnlyNow(ctx context.Context, h Host, s proto.HealthSnapshot, persisted *FlagValues) bool {
	return d.restartReadOnlyNow(ctx, h, s, persisted)
}

// AutoCnfMax is the size cap of the mysqld-auto.cnf read.
const AutoCnfMax = autoCnfMax

// DivergedText and its heads build ownWritesHeld's refusals.
var (
	DivergedText      = divergedText
	OwnWritesHead     = ownWritesHead
	OwnSetUnreadHead  = ownSetUnreadHead
	CompareFailedHead = compareFailedHead
)

// OwnWritesHeld is ownWritesHeld.
func (d *Driver) OwnWritesHeld(ctx context.Context, j *jobs.Job, db *sql.DB, p proto.PromoteParams, trusted, wasRunning, wroteMarker bool) string {
	return d.ownWritesHeld(ctx, j, db, p, trusted, wasRunning, wroteMarker)
}

// PromotingGuarded reports whether cmd is refused while a promoting
// marker stands (promotingGuarded).
func PromotingGuarded(cmd string) bool { return promotingGuarded[cmd] }

// SetPeerReadSeams sets ReadPeerSign's seams: between runs between the
// sign statement and the flags statement; flagsFirst reverses their order.
func SetPeerReadSeams(flagsFirst bool, between func()) (restore func()) {
	oldF, oldB := peerFlagsFirst, peerBetween
	peerFlagsFirst, peerBetween = flagsFirst, between
	return func() { peerFlagsFirst, peerBetween = oldF, oldB }
}

// SetHoldLockWait sets the seconds mysql.holdCandidate waits for a lock
// another session holds and returns the function that restores it.
func SetHoldLockWait(sec int) func() {
	old := holdLockWait
	holdLockWait = sec
	return func() { holdLockWait = old }
}

// ResumeProof is checkResume's first half (resumeProof).
type ResumeProof = resumeProof

// ResumeProof reads the promote record against the old master key.
func (d *Driver) ResumeProof(key string) (ResumeProof, error) { return d.resumeProof(key) }

// SetWritePromotingFile replaces how the promote record is written;
// tests make it fail.
func SetWritePromotingFile(f func(path string, v any) error) (restore func()) {
	old := writePromotingFile
	writePromotingFile = f
	return func() { writePromotingFile = old }
}

// WriteJSON is the pin files' own writer (writeJSON).
var WriteJSON = writeJSON

// SetStatusAfterLockRead replaces the hook mysql.status runs once the lock
// file is read, before the MySQL flags; it returns the function that
// restores it.
func SetStatusAfterLockRead(f func()) (restore func()) {
	old := statusAfterLockRead
	statusAfterLockRead = f
	return func() { statusAfterLockRead = old }
}

// The promote lock marker (promote_marker.go).
type PromoteMarker = promoteMarker

const (
	MarkerAbsent = markerAbsent
	MarkerLock   = markerLock
	MarkerNobody = markerNobody
	NobodyMarker = nobodyMarkerName
)

var (
	LockMarkerName    = lockMarkerName
	NewLockNonce      = newLockNonce
	ParseMarkerGrants = parseMarkerGrants
	SameBoot          = sameBoot
	ReadOwnMarker     = readOwnMarker
)

// IsNoReplAccount reports whether err is "no dbpanel_cek account".
func IsNoReplAccount(err error) bool { _, ok := err.(errNoReplAccount); return ok }

func MarkPromote(ctx context.Context, db *sql.DB, g *LiftGate, name string, logf func(level, format string, args ...any)) error {
	return markPromote(ctx, db, g, name, logf)
}

// ClearOrphanMarkerRows is clearOrphanMarkerRows.
func ClearOrphanMarkerRows(ctx context.Context, db *sql.DB, g *LiftGate, logf func(level, format string, args ...any)) error {
	return clearOrphanMarkerRows(ctx, db, g, logf)
}

func ReadBootEpoch(ctx context.Context, c *sql.Conn) (int64, error) { return readBootEpoch(ctx, c) }

// SetUsedNoncesWriteHook replaces the write of the used-nonce list.
func SetUsedNoncesWriteHook(f func(path, value string) error) (restore func()) {
	old := writeUsedNoncesFile
	writeUsedNoncesFile = f
	return func() { writeUsedNoncesFile = old }
}

// SetNonceUsedHook sets what runs between NonceUsed's two reads.
func SetNonceUsedHook(f func()) (restore func()) {
	old := nonceUsedHook
	nonceUsedHook = f
	return func() { nonceUsedHook = old }
}

// ClearHeld is clearHeld.
func (d *Driver) ClearHeld(what string) error { return d.clearHeld(what) }

// The marked peer read (peer.go).
func ReadPeerMarked(ctx context.Context, c proto.PeerCred, timeout time.Duration, sign string) PeerState {
	return readPeerMarked(ctx, c, timeout, sign)
}

// ReadPeerMarkedOn is the marked read on one given connection.
func ReadPeerMarkedOn(ctx context.Context, c *sql.Conn, sign string) (PeerState, error) {
	return readMarkedOn(ctx, c, sign)
}

func (st PeerState) MarkerReadable() (PromoteMarker, error) { return st.markerReadable() }

var StartLockInitFile = startLockInitFile

// SetReadPeerMarked replaces how the driver reads the old master's marked
// state (readPeerMarkedFn).
func SetReadPeerMarked(f func(context.Context, proto.PeerCred, time.Duration, string) PeerState) (restore func()) {
	old := readPeerMarkedFn
	readPeerMarkedFn = f
	return func() { readPeerMarkedFn = old }
}

// CurrentReadPeerMarked is the marked read now in force, for a test that
// answers only some of the reads itself and passes the others on.
func CurrentReadPeerMarked() func(context.Context, proto.PeerCred, time.Duration, string) PeerState {
	return readPeerMarkedFn
}

// ClearHoldAndPromotingUnread is clearHoldAndPromotingUnread.
func (p *Pins) ClearHoldAndPromotingUnread(spend string) error {
	return p.clearHoldAndPromotingUnread(spend)
}

// SetAfterLockMarker runs f inside the lock file's flock, after the lock
// marker was written and before the lock file is.
func SetAfterLockMarker(f func()) (restore func()) {
	old := afterLockMarker
	afterLockMarker = f
	return func() { afterLockMarker = old }
}

// MarkNobodyIfUnlocked is markNobodyIfUnlocked on the admin pool db.
func (d *Driver) MarkNobodyIfUnlocked(ctx context.Context, db *sql.DB) error {
	return d.markNobodyIfUnlocked(ctx, db)
}

// SetMarkPromote replaces the marker writer of the lock step and its repairs.
func SetMarkPromote(f func(ctx context.Context, db *sql.DB, name string) error) (restore func()) {
	old := markPromoteFn
	markPromoteFn = func(ctx context.Context, db *sql.DB, g *liftGate, name string, logf func(level, format string, args ...any), noLift bool) error {
		return f(ctx, db, name)
	}
	return func() { markPromoteFn = old }
}

// RealMarkPromote is markPromote without a gate-less shortcut: for a
// replacement made with SetMarkPromote to call through.
func (d *Driver) RealMarkPromote(ctx context.Context, db *sql.DB, name string) error {
	return markPromote(ctx, db, d.liftGate(), name, d.markLogf)
}

// The candidate's rule selector and first-opening rule (promote_marker_rules.go).
type MarkerRule = markerRule

const (
	RuleFirstOpening = ruleFirstOpening
	RuleFinishing    = ruleFinishing
)

// MarkerRuleFor is markerRuleFor.
func (d *Driver) MarkerRuleFor(p proto.PromoteParams) (MarkerRule, Promoting, error) {
	return d.markerRuleFor(p)
}

// RuleCheck is ruleCheck.
func (d *Driver) RuleCheck(rule MarkerRule, rec Promoting, st PeerState, selfUUID, key string, lastRead bool) error {
	return d.ruleCheck(rule, rec, st, selfUUID, key, lastRead)
}

// FirstOpeningCheck is firstOpeningCheck.
func (d *Driver) FirstOpeningCheck(st PeerState, selfUUID, key string, lastRead bool) error {
	return d.firstOpeningCheck(st, selfUUID, key, lastRead)
}

// The default marker of the fake old masters (the tests' "lock marker for
// me, a fresh nonce, no start lock"): the candidate's server_uuid and the
// nonce every default read reports.
var fakeMarker struct{ uuid, nonce string }

// withFakeMarker gives a fake peer's state the default marker when the test
// did not say anything about the marker (no account name).
func withFakeMarker(st PeerState) PeerState {
	if !st.Reachable || st.MarkerErr != nil || st.MarkerUser != "" || fakeMarker.uuid == "" {
		return st
	}
	st.MarkerUser = "dbpanel_cek@%"
	st.MarkerA = promoteMarker{Kind: markerLock, UUID: markerUUID(fakeMarker.uuid), Nonce: fakeMarker.nonce}
	st.MarkerC = st.MarkerA
	return st
}

// SetDefaultMarker makes every old master read through the driver, real or
// faked with SetReadPeer or SetReadPeerSign, name the candidate with
// serverUUID and a fresh nonce, unless the master really holds a marker or
// the test sets its own marked read (SetReadPeerMarked). It returns the nonce
// and the function that restores the earlier reads.
func SetDefaultMarker(serverUUID string) (nonce string, restore func()) {
	n, err := newLockNonce()
	if err != nil {
		panic(err)
	}
	old, oldFn := fakeMarker, readPeerMarkedFn
	// The default marker is the 62-character form: the first opening takes it
	// only under the tag legacy62test (promote_legacy62_on.go); without the tag
	// a rig that meets P408 on it skips (SkipIfLegacyRefused).
	oldLegacy := setLegacyFirstOpening(true)
	defaultMarkerServed.Store(true)
	fakeMarker.uuid, fakeMarker.nonce = serverUUID, n
	readPeerMarkedFn = func(ctx context.Context, c proto.PeerCred, timeout time.Duration, sign string) PeerState {
		st := readPeerMarked(ctx, c, timeout, sign)
		if st.Reachable && st.MarkerErr == nil && st.MarkerA.Kind == markerAbsent && st.MarkerC.Kind == markerAbsent {
			st.MarkerA = promoteMarker{Kind: markerLock, UUID: markerUUID(serverUUID), Nonce: n}
			st.MarkerC = st.MarkerA
		}
		return st
	}
	return n, func() {
		fakeMarker, readPeerMarkedFn = old, oldFn
		setLegacyFirstOpening(oldLegacy)
		defaultMarkerServed.Store(false)
	}
}

// SetLegacyFirstOpening says whether the first opening takes a 62-character
// marker (production: never; without the tag legacy62test it changes nothing
// and the switch stays off); it returns the function that restores it.
func SetLegacyFirstOpening(on bool) (restore func()) {
	old := setLegacyFirstOpening(on)
	return func() { setLegacyFirstOpening(old) }
}

// FinishingCheck is finishingCheck.
func FinishingCheck(st PeerState, selfUUID string, rec Promoting) (ok bool, state string, err error) {
	return finishingCheck(st, selfUUID, rec)
}

// RekeyRecord is rekeyRecord.
func (d *Driver) RekeyRecord(j *jobs.Job, db *sql.DB, st PeerState, selfUUID string, rec Promoting, key string) (bool, error) {
	return d.rekeyRecord(j, db, st, selfUUID, rec, key)
}

// SetRekeyFlags replaces rekeyRecord's read of this server's flags.
func SetRekeyFlags(f func(ctx context.Context, db *sql.DB) (ro, sro bool, err error)) (restore func()) {
	old := rekeyFlags
	rekeyFlags = f
	return func() { rekeyFlags = old }
}

// RekeyFlagsMoved reports whether err is rekeyRecord's "flags not both ON"
// answer, with the flags it read.
var RekeyFlagsMoved = flagsMovedOf

// LiftSends is how many SET GLOBAL super_read_only = OFF the driver's lift
// gate has sent.
func (d *Driver) LiftSends() int64 { return d.liftGate().sends.Load() }

// SetLoadBegan replaces the hook that runs in the middle of a copy: the lift
// is held and no data has been copied yet.
func SetLoadBegan(f func()) (restore func()) {
	old := loadBegan
	loadBegan = f
	return func() { loadBegan = old }
}

// The former-replica record and the evidence reader (former_replica.go).
type (
	MySQLEvidenceInput = mysqlEvidenceInput
)

var (
	ReadEvidence               = readEvidence
	EvidenceFromMySQL          = evidenceFromMySQL
	EvidenceFromSnapshotLocked = evidenceFromSnapshotLocked
	ForeignGTID                = foreignGTID
)

const TextFormerReplicaNotWritten = textFormerReplicaNotWritten

// EvidenceFiles is evidenceFilesLocked under mu.
func (p *Pins) EvidenceFiles() ReplicaEvidence {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.evidenceFilesLocked()
}

// RemoveFormerReplica is removeFormerReplicaLocked under mu.
func (p *Pins) RemoveFormerReplica() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.removeFormerReplicaLocked()
}

// SetWriteFormerReplicaFile replaces how the record is written; tests make
// it fail or look at the state when it is written.
func SetWriteFormerReplicaFile(f func(path string, v any) error) (restore func()) {
	old := writeFormerReplicaFile
	writeFormerReplicaFile = f
	return func() { writeFormerReplicaFile = old }
}

// WithLock runs f while holding mu, as Bootstrap does.
func (p *Pins) WithLock(f func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	f()
}

// The former-replica rules (former_replica_rules.go).
var (
	EvidenceRefusal  = evidenceRefusal
	EvidenceKindName = evidenceKindName
	EvidenceKindOf   = evidenceKindOf
	CutUTF8          = cutUTF8
	OpenNeedsRoot    = openNeedsRoot
)

// SetLogger gives the pins the logger the driver would give them.
func (p *Pins) SetLogger(l *slog.Logger) { p.logger = l }

// Rule S, statement half (bounded.go).

// AdminSession is the session that ends another session's statement.
type AdminSession = adminSession

var (
	BoundedExec         = boundedExec
	OpenCLIAdminSession = openCLIAdminSession
	HolderAccount       = holderAccount
	SetReadOnlyWith     = setReadOnlyWith
)

// NewAdminSession is an admin session on conn; reopen may be nil.
func NewAdminSession(conn *sql.Conn, reopen func(ctx context.Context) (*sql.Conn, error)) *AdminSession {
	return newAdminSession(conn, reopen)
}

// Waits are the bounds of rule S1 by name.
func Waits() map[string]time.Duration {
	return map[string]time.Duration{
		"marker": waitMarker, "markerLifted": waitMarkerLifted, "lift": waitLift, "putBack": waitPutBack,
		"relock": waitRelock, "lockWrites": waitLockWrites, "holdCandidate": waitHoldCandidate,
		"openWrites": waitOpenWrites, "clientMargin": clientMargin,
	}
}

// KillConfirmDefaults are killConfirmEvery and killConfirmFor.
func KillConfirmDefaults() (every, forD time.Duration) { return killConfirmEvery, killConfirmFor }

// SetKillConfirm replaces killConfirmEvery and killConfirmFor.
func SetKillConfirm(every, forD time.Duration) (restore func()) {
	oe, of := killConfirmEvery, killConfirmFor
	killConfirmEvery, killConfirmFor = every, forD
	return func() { killConfirmEvery, killConfirmFor = oe, of }
}

// SetBoundedLog replaces the line S3 logs.
func SetBoundedLog(f func(msg string, args ...any)) (restore func()) {
	old := boundedLog
	boundedLog = f
	return func() { boundedLog = old }
}

// HoldLockWait is holdLockWait in seconds.
func HoldLockWait() int { return holdLockWait }

// EnsureLocked is ensureLocked; the caller holds promoteMu as the guard does.
func (d *Driver) EnsureLocked(ctx context.Context, db *sql.DB) (gone bool, err error) {
	return d.ensureLocked(ctx, db)
}

// LockWritesOn is lockWritesOn.
func (d *Driver) LockWritesOn(ctx context.Context, db *sql.DB, wait time.Duration) (bool, error) {
	return d.lockWritesOn(ctx, db, wait)
}

// KillSession is killSession.
func (d *Driver) KillSession(ctx context.Context) (*AdminSession, error) { return d.killSession(ctx) }

// EnsureLockedUnderMu is ensureLocked inside the hold of promoteMu that
// GuardTick keeps around it.
func (d *Driver) EnsureLockedUnderMu(ctx context.Context, db *sql.DB) (gone bool, err error) {
	d.promoteMu.Lock()
	defer d.promoteMu.Unlock()
	return d.ensureLocked(ctx, db)
}

// TryLockPromoteMu reports whether promoteMu is free.
func (d *Driver) TryLockPromoteMu() bool {
	if d.promoteMu.TryLock() {
		d.promoteMu.Unlock()
		return true
	}
	return false
}

// Exec sends q on the admin session.
func (a *AdminSession) Exec(ctx context.Context, q string) error { return a.exec(ctx, q) }

// SetQuarantineWait sets the bound of one quarantine lock statement.
func SetQuarantineWait(d time.Duration) func() {
	old := quarantineWait
	quarantineWait = d
	return func() { quarantineWait = old }
}

// SetPutBackRounds bounds the put-back rounds of a lift (Task 3c) for a test
// whose fake never puts super_read_only back; 0 means no bound.
func SetPutBackRounds(n int) (restore func()) {
	old := maxPutBackRounds
	maxPutBackRounds = n
	return func() { maxPutBackRounds = old }
}

// LiftStatus is the Driver's PutBackPending and LiftEscalated.
func (d *Driver) LiftStatus() (pending, escalated string) { return d.liftStatus() }

// SetEscalatedHook sets the function run after a P427 kill, before the
// next round's put-back.
func SetEscalatedHook(f func()) (restore func()) {
	old := escalatedHook
	escalatedHook = f
	return func() { escalatedHook = old }
}

// MarkNobodyAtRebuildEnd is markNobodyAtRebuildEnd.
func MarkNobodyAtRebuildEnd(ctx context.Context, db *sql.DB, g *LiftGate, logf func(level, format string, args ...any)) error {
	return markNobodyAtRebuildEnd(ctx, db, g, logf)
}

// SetRebuildNobodyBounds shortens Mn-2's retry period and bound.
func SetRebuildNobodyBounds(every, total time.Duration) (restore func()) {
	oe, of := rebuildNobodyEveryV, rebuildNobodyForV
	rebuildNobodyEveryV, rebuildNobodyForV = every, total
	return func() { rebuildNobodyEveryV, rebuildNobodyForV = oe, of }
}

// SetLeaveOpen replaces the pool opener of the left-queued statement.
func SetLeaveOpen(f func(ctx context.Context, h Host) (*sql.DB, error)) (restore func()) {
	old := leaveOpen
	leaveOpen = f
	return func() { leaveOpen = old }
}

// LeaveLockQueued is leaveLockQueued.
func (d *Driver) LeaveLockQueued(from string) bool { return d.leaveLockQueued(from) }

// RegisterOwnSession puts c in this process's own-session registry, as
// boundedExec does for the agent's statements; release takes it out.
func RegisterOwnSession(ctx context.Context, c *sql.Conn) (release func(), err error) {
	var id uint64
	var run serverRun
	if err := c.QueryRowContext(ctx, ownIDQuery).Scan(&id, &run.uuid, &run.boot); err != nil {
		return nil, err
	}
	ownSessions.add(id, run)
	return func() { ownSessions.remove(id, run) }, nil
}

// RegisterAsOtherProcess writes c into a registry file beside lockPath as
// another process (root's CLI, or another agent) does; release removes the
// file.
func RegisterAsOtherProcess(ctx context.Context, c *sql.Conn, lockPath string) (release func(), err error) {
	var id uint64
	var run serverRun
	if err := c.QueryRowContext(ctx, ownIDQuery).Scan(&id, &run.uuid, &run.boot); err != nil {
		return nil, err
	}
	dir := filepath.Dir(lockPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	name := fmt.Sprintf("%s%d", ownSessionsPrefix, 999999000+id%1000)
	if err := writeOwnFile(dir, name, fmt.Appendf(nil, "%d %s %d\n", id, run.uuid, run.boot)); err != nil {
		return nil, err
	}
	return func() { writeOwnFile(dir, name, nil) }, nil
}

// SetPutBackPendingText sets the Driver's P425/P425a status line, as a
// failed put-back round does.
func (d *Driver) SetPutBackPendingText(text string) { d.setPutBackPending(text) }

// SetRebuildEndBegins and SetTrailerBegins set the load path's seams.
func SetRebuildEndBegins(f func()) (restore func()) {
	old := rebuildEndBegins
	rebuildEndBegins = f
	return func() { rebuildEndBegins = old }
}

func SetTrailerBegins(f func()) (restore func()) {
	old := trailerBegins
	trailerBegins = f
	return func() { trailerBegins = old }
}

// WaitPutBack is a put-back round's bound (S1).
const WaitPutBack = waitPutBack

// SetLoadHook sets loadHook (the load rule's stages).
func SetLoadHook(f func(stage string)) (restore func()) {
	old := loadHook
	loadHook = f
	return func() { loadHook = old }
}

// BootsLocked is bootsLocked with the option files as one reading each.
func BootsLocked(globalsLoad bool, storedRO, storedSRO string, files [][2]string) bool {
	var fl []flagValues
	for _, f := range files {
		fl = append(fl, flagValues{ReadOnly: f[0], SuperReadOnly: f[1]})
	}
	return bootsLocked(globalsLoad, flagValues{ReadOnly: storedRO, SuperReadOnly: storedSRO}, fl)
}

// LockPromote takes promoteMu (a test stands in for a promote path).
func (d *Driver) LockPromote() (unlock func()) {
	d.promoteMu.Lock()
	return d.promoteMu.Unlock
}

// LockLoadOpen is lockLoadOpen.
func (d *Driver) LockLoadOpen(ctx context.Context) (unlock func(), err error) {
	return d.lockLoadOpen(ctx)
}

// Used-nonce list bounds and the unexported add, for the cap tests.
const (
	MaxUsedNoncesSize = maxUsedNoncesSize
	MaxUsedNoncesHard = maxUsedNoncesHard
)

// AddUsedNonce is addUsedNonce (the soft cap: to use a new nonce).
func AddUsedNonce(p *Pins, nonce string) error { return p.addUsedNonce(nonce) }

// The candidate's claim of a planned promote over a -u marker (promote_claim.go).

type OpeningClaim = openingClaim

// SetOpenClaim replaces how the candidate takes the claim on the old master
// (openClaimFn): f returns a claim session over a scripted old master, or an
// error such as a *ClaimHeldError.
func SetOpenClaim(f func(ctx context.Context, old proto.PeerCred) (*ClaimSession, error)) (restore func()) {
	old := openClaimFn
	openClaimFn = f
	return func() { openClaimFn = old }
}

// SetClaimTiming shortens the lease poll and the wait's budget.
func SetClaimTiming(every, budget time.Duration) (restore func()) {
	oe, ob := claimPollEvery, claimBudget
	claimPollEvery, claimBudget = every, budget
	return func() { claimPollEvery, claimBudget = oe, ob }
}

// ClaimForOpening is claimForOpening.
func (d *Driver) ClaimForOpening(j *jobs.Job, p proto.PromoteParams, pre PeerState, rule MarkerRule, rec Promoting) (*OpeningClaim, PeerState, error) {
	return d.claimForOpening(j, p, pre, rule, rec)
}

// AfterLeaseFree is the judgment of the last read on the claim session.
func (d *Driver) AfterLeaseFree(oc *OpeningClaim, st PeerState, rule MarkerRule, rec Promoting) error {
	return d.afterLeaseFree(oc, st, rule, rec)
}

// NewOpeningClaim is a claim over a claim session a test made, for the key of
// marker m (a -u marker for this server).
func NewOpeningClaim(cs *ClaimSession, oldKey string, m PromoteMarker) *OpeningClaim {
	return &openingClaim{cs: cs, nonce: m.Nonce, self: m.UUID, lease: leaseLockName(m.Nonce), key: oldKey}
}

// ClaimCapBeforeRecord is claimCapBeforeRecord.
func (d *Driver) ClaimCapBeforeRecord(oc *OpeningClaim, rule MarkerRule) error {
	return d.claimCapBeforeRecord(oc, rule)
}

func (oc *openingClaim) Recheck(ctx context.Context) error { return oc.recheck(ctx) }
func (oc *openingClaim) Release()                          { oc.release() }
func (oc *openingClaim) SetSent(f func())                  { oc.sent = f }

// TextClaimFailed is textClaimFailed.
var TextClaimFailed = textClaimFailed

// RecheckOldSource is recheckOldSource; it returns the key and whether the
// last read passed a -u marker.
func (d *Driver) RecheckOldSource(j *jobs.Job, db *sql.DB, p proto.PromoteParams, lockBy *time.Time, first *PromoteMarker) (string, bool, error) {
	nonce, last, err := d.recheckOldSource(j, db, p, lockBy, first)
	return nonce, last != nil && claimNeeded(last.st), err
}

// RealOpenClaim is the production claim opener, for a test that wants a real
// session after SetOpenClaim replaced it.
func RealOpenClaim(ctx context.Context, old proto.PeerCred) (*ClaimSession, error) {
	return openClaim(ctx, old)
}

// TextOwnBehind is textOwnBehind.
func TextOwnBehind(key, own, behind string) string { return textOwnBehind(key, own, behind) }

// RefusedReplica is a refusedReplica.
type RefusedReplica struct{ Host, Cause, Addr string }

// ReadRefusedAtLock is readReachableAt of lockReadTargets, with the
// replicas that answered and refused.
func ReadRefusedAtLock(ctx context.Context, cred proto.PeerCred, candAddr string, candPort int, hosts []string, ports []int) (list []string, refused []RefusedReplica) {
	list, _, r, _ := readReachableAt(ctx, lockReadTargets(cred, candAddr, candPort, hosts, ports), net.JoinHostPort(candAddr, strconv.Itoa(candPort)))
	for _, x := range r {
		refused = append(refused, RefusedReplica{x.Host, x.Cause, x.Addr})
	}
	return list, refused
}

// TextListedReplicaConnected is P459.
var TextListedReplicaConnected = textListedReplicaConnected

// TextListedReplicaRefused is P405.
var TextListedReplicaRefused = textListedReplicaRefused

// ReadSeenHosts is the hosts the replicas-seen file at path holds.
func ReadSeenHosts(path string) ([]string, error) {
	m, err := readSeen(path)
	return slices.Sorted(maps.Keys(m)), err
}

// PeerIdentityCheck is the certificate rule of every peer read, for a
// connection dialled at remote.
func PeerIdentityCheck(pool *x509.CertPool, remote net.IP) func(tls.ConnectionState) error {
	w := &peerWire{remote: remote}
	return peerIdentity(pool, w)
}

// SetNewLockNonce replaces the nonce lockForPromote takes for its lease and
// marker; f's nonce must be 16 lowercase hex digits.
func SetNewLockNonce(f func() (string, error)) (restore func()) {
	old := newLockNonce
	newLockNonce = f
	return func() { newLockNonce = old }
}

// SetReadLeaseStart replaces the read of MySQL's start time on the lease session.
func SetReadLeaseStart(f func(ctx context.Context, c *sql.Conn) (time.Time, error)) (restore func()) {
	old := readLeaseStartFn
	readLeaseStartFn = f
	return func() { readLeaseStartFn = old }
}

// NoteClaimPath says the rig's old master serves real -u markers from here on
// (newClaimPath): a P408 is then a failure, not a legacy rig.
func NoteClaimPath() { defaultMarkerServed.Store(false) }

// TextP472 is textP472 for the tests.
var TextP472 = textP472

// RunLocalClient logs in to l's MySQL as p with the client program bin as
// the load of a dump does (relayLocal, writeDefaultsFile) and runs query.
func RunLocalClient(ctx context.Context, h Host, p proto.ConnectParams, bin, query string, out io.Writer) error {
	var refused error
	p, stop, err := relayLocal(h.Layout(), p, func(err error) { refused = err })
	if err != nil {
		return err
	}
	file, err := writeDefaultsFile(h, p, h.Layout().Socket, h.Layout().Port, clientTLS{})
	if err != nil {
		stop()
		return err
	}
	defer os.Remove(file)
	err = h.Exec(ctx, nil, out, bin, "--defaults-file="+file, "-N", "-B", "-e", query)
	stop()
	return errors.Join(err, refused)
}

// NoteFollows is noteFollows.
func (p *Pins) NoteFollows() error { return p.noteFollows() }

// NoteChannelObserved is noteChannelObserved.
func (p *Pins) NoteChannelObserved() error { return p.noteChannelObserved() }

// ReleaseRecord writes the record as mysql.releaseRole (channel false) and
// mysql.resetReplica (channel true) do.
func (d *Driver) ReleaseRecord(source string, channel bool) error {
	return d.writeFormerReplica(source, channel)
}

// SetPins gives a bare Driver its pins.
func (d *Driver) SetPins(p *Pins) { d.pins = p }

// Per-replica accounts (replica_account.go).
var (
	ReplicaAccountRe = replicaAccountRe
	AccountIP        = accountIP
	LoggedStmt       = loggedStmt
)

// SetEnsureAccountHook runs f between the statements of an ensure.
func SetEnsureAccountHook(f func(stage string) error) (restore func()) {
	old := ensureAccountHook
	ensureAccountHook = f
	return func() { ensureAccountHook = old }
}

// SessionsAfter opens the account commands' session, runs between, and then
// counts the sessions of name as the account commands read them.
func SessionsAfter(ctx context.Context, h Host, name string, between func()) (int, error) {
	db, conn, err := accountSession(ctx, h)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	defer conn.Close()
	between()
	read, done, err := sessionReader(ctx, h, db, conn)
	if err != nil {
		return 0, err
	}
	defer done()
	ids, err := read(name)
	return len(ids), err
}

// CleanCopyAccounts is cleanCopyAccounts.
func CleanCopyAccounts(ctx context.Context, db *sql.DB, checkPassword string) error {
	return cleanCopyAccounts(ctx, db, checkPassword)
}

// HoldChannel takes the channel lock as a command that runs long does.
func (d *Driver) HoldChannel() (release func()) {
	d.channelMu.Lock()
	return d.channelMu.Unlock
}

// SetChannelWait shortens how long the account change waits for the channel
// lock.
func SetChannelWait(wait time.Duration) (restore func()) {
	old := channelWait
	channelWait = wait
	return func() { channelWait = old }
}

// PromoteLockFree reports whether promoteMu is free.
func (d *Driver) PromoteLockFree() bool {
	if !d.promoteMu.TryLock() {
		return false
	}
	d.promoteMu.Unlock()
	return true
}

// SetPeerOwnWrites replaces the comparison of a second read of a replica
// that did not answer when the lock was set.
func SetPeerOwnWrites(f func(context.Context, *sql.DB, string) (string, error)) (restore func()) {
	old := peerOwnWritesRead
	peerOwnWritesRead = f
	return func() { peerOwnWritesRead = old }
}

// PeerFailState is the state of a peer read that failed with err, after a
// connection was attempted (dialed) or before.
func PeerFailState(c proto.PeerCred, err error, dialed bool) PeerState {
	wire := &peerWire{}
	if dialed {
		wire.setDialed()
	}
	return peerFail(c, err, wire)
}

// ErrUnverifiedPeerRead is the error of a read refused before dialling.
var ErrUnverifiedPeerRead = errUnverifiedPeerRead

// SetCandidateHolderRead replaces the promote's read of the backup lock
// holder on the candidate; restore puts it back.
func SetCandidateHolderRead(f func(context.Context, *sql.DB) (uint64, string, bool, error)) (restore func()) {
	old := candidateHolderRead
	candidateHolderRead = f
	return func() { candidateHolderRead = old }
}

// HiddenFromAgent is what the agent's sandbox hides from it.
func HiddenFromAgent() []string { return slices.Clone(hiddenFromAgent) }

// SetHiddenFromAgent replaces that list; it returns the function that
// restores it.
func SetHiddenFromAgent(l []string) (restore func()) {
	old := hiddenFromAgent
	hiddenFromAgent = l
	return func() { hiddenFromAgent = old }
}

// SetQuarantineGrants replaces the stored account's grants read of
// mysql.quarantine and its bound; it returns the function that restores
// both.
func SetQuarantineGrants(read func(context.Context, Host) (string, []string, error), wait time.Duration) (restore func()) {
	oldRead, oldWait := readStoredMissing, grantsCheckWait
	if read != nil {
		readStoredMissing = read
	}
	grantsCheckWait = wait
	return func() { readStoredMissing, grantsCheckWait = oldRead, oldWait }
}

// PanelMasterGrants are the statements that give account exactly what the
// panel asks of a master's admin account on a server running version.
func PanelMasterGrants(account, version string) []string {
	return missingGrants(nil, account, requiredGrants(masterGrants, version))
}

// WrapProcessCheck puts wrap around the process check; run is the real one.
func WrapProcessCheck(wrap func(run func() (string, string)) (string, string)) (restore func()) {
	old := runProcessCheck
	runProcessCheck = func(ctx context.Context, d *Driver, l Layout, c net.Conn, seen *processSeen) (string, string) {
		return wrap(func() (string, string) { return old(ctx, d, l, c, seen) })
	}
	return func() { runProcessCheck = old }
}

// SetRediscoverLayout makes the second reading of the layout, made for a
// mismatch, answer l.
func SetRediscoverLayout(l Layout) (restore func()) {
	old := rediscoverLayout
	rediscoverLayout = func(context.Context, *Driver) (Layout, error) { return l, nil }
	return func() { rediscoverLayout = old }
}
