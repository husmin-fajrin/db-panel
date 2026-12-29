package mysql

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/config"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/agent/probe"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// ErrNoHost is returned by commands while the agent found no MySQL installation.
var ErrNoHost = errors.New("MySQL tidak ditemukan di server ini")

// Driver implements the mysql.* commands on one host. Host is nil when the
// agent found no MySQL installation at startup; mysql.install sets it once
// it has installed MySQL. Set the fields before Register.
type Driver struct {
	Host Host
	// Creds stores the admin account mysql.connect verifies; nil when the
	// agent has no place to keep one.
	Creds  CredentialStore
	Jobs   *jobs.Runner
	Logger *slog.Logger
	// Sys and Cfg are what mysql.install needs to find the MySQL it
	// installed (NewRealHost); without Sys it cannot install. Snapshot
	// reads the host's disk, memory and load through Sys.
	Sys probe.System
	Cfg config.Config
	// PinDir holds the pinned role and source (pins.go): the agent
	// directory, /etc/dbpanel. Empty means no pins (tests only).
	PinDir string
	// SeenPath is the replicas-seen file (RecordReplicas); empty means
	// SeenFile. Tests point it elsewhere.
	SeenPath string
	// SeenPortsPath is the replica ports file (RecordReplicas); empty means
	// replica-ports-seen beside SeenPath, or SeenPortsFile when that is
	// empty too.
	SeenPortsPath string
	// StartResultPath is the start-result file (start_result.go); empty
	// means start-result beside SeenPath, or StartResultFile when that is
	// empty too.
	StartResultPath string
	// Events, when set, sends the promote lock guard's events to the
	// panel (the agent's connection). The guard only queues them;
	// RunEvents sends them.
	Events Emitter
	// Now is the driver's clock (the promote lock's time); nil means
	// time.Now. Tests replace it.
	Now func() time.Time
	// SalvageDir holds the salvage files (salvage.go); empty means
	// DefaultSalvageDir. Tests point it elsewhere.
	SalvageDir string
	// LiftLock is the lift lock file (lift.go); empty means
	// DefaultLiftLock. Tests point it elsewhere.
	LiftLock string

	mu sync.RWMutex // guards Host once Register has run

	// Snapshot's connection, kept between readings with the Host and
	// account it was opened for.
	monMu    sync.Mutex
	monDB    *sql.DB
	monHost  Host
	monCreds proto.ConnectParams
	// monPeer is the network connection under monDB, and procStuck counts
	// the process checks past their time (process_check.go).
	monPeer   dialled
	procStuck atomic.Int32
	// procReread is the process check's last second reading of the layout.
	procReread rereadCache
	// procLogged is the last answer and reason logged.
	procLogged atomic.Value
	// optFlags: the option files' read_only and super_read_only as
	// Snapshot last read them (restart_readonly.go).
	optFlags optionFlagsCache

	pins *Pins // nil without PinDir; set by Register

	// adminSess is the guard's admin session for ending a statement that
	// queued on a MySQL lock (killSession, bounded.go), opened for adminHost.
	adminMu   sync.Mutex
	adminSess *adminSession
	// leftMu guards leftQueued: a quarantine lock statement left queued on
	// purpose when its request ended (leaveLockQueued).
	leftMu     sync.Mutex
	leftQueued bool
	leftConn   uint64    // the left-queued statement's connection while it waits
	leftRun    serverRun // its server's run (the leftLocks registry entry)
	adminHost  Host

	// approvalMu: one EnsureRebuildRequest at a time in this process
	// (strict.go); also guards approvalLogged, the approval whose first
	// use is logged already (Source+"|"+Approved in RFC3339Nano). Never
	// held across a DNS lookup or a handler.
	approvalMu     sync.Mutex
	approvalLogged string

	// KillDumpLocks: when each dump session was first seen holding the
	// global read lock.
	lockMu   sync.Mutex
	lockSeen map[uint64]time.Time

	tlsMu sync.Mutex // one mysql.tls* command at a time

	// replUserMu: one mysql.ensureCheckAccount at a time, from reading the
	// existing rows to putting read-only back, so two concurrent calls
	// never both see no account and both CREATE, ALTER and GRANT it. The
	// replica account commands (replica_account.go) hold it the same way.
	replUserMu sync.Mutex

	// RecordReplicas: the hosts and ports it last wrote and when.
	seenMu      sync.Mutex
	seenHosts   []string
	seenAt      time.Time
	seenPorts   []int
	seenPortsAt time.Time

	// warnLimited: when each limited warning was last logged.
	warnMu sync.Mutex
	warnAt map[string]time.Time

	// The promote lock (promote_lock.go): lockForPromote, unlockPromote,
	// quarantine, repoint and the guard run one at a time.
	promoteMu sync.Mutex
	// muatBukaMu orders the load rule (load_rule.go) against the openers
	// of a non-master server; lockLoadOpen takes it. Lock order (R235):
	// muatBukaMu, promoteMu, channelMu, replUserMu, the unlock sign or
	// lift lock, the flock, Pins.mu; it is never taken
	// while promoteMu is held, and never in ConfigureReplication, which
	// repoint calls under promoteMu.
	muatBukaMu sync.Mutex
	// channelMu keeps the replication channel to one command at a time:
	// mysql.setReplicationAccount from its first look at the threads to its
	// last START, and mysql.stopReplica, mysql.setReplicationFilter and
	// mysql.resetReplica around their channel statements. It comes after
	// promoteMu and before replUserMu in the order above. Only handlers
	// take it, never the functions they call; the account change bounds its
	// wait (lockChannel).
	channelMu sync.Mutex
	// replicaStartMu is held by ensureReplicaStartOff and by
	// releaseReplicaStartOff for the whole of each: the file and the
	// statements. The guard takes it under promoteMu; the Pins locks are
	// taken inside it; it is never taken while a Pins lock is held.
	// Lock order: promoteMu, replicaStartMu, Pins.mu, Pins.recMu (a leaf:
	// file reads and writes only under it, hold.go).
	replicaStartMu sync.Mutex
	// startState is the start-result state of this agent run
	// (start_result.go): published by writers holding promoteMu, read by
	// the health snapshot without a lock; nil until first used.
	startState atomic.Pointer[startState]
	guard      promoteGuard
	// quarantinePending: a quarantine was written while MySQL was down;
	// the guard reports it once MySQL answers (guardQuarantined).
	quarantinePending bool
	// qUptime is MySQL's Uptime as guardQuarantined last read it, at
	// qUptimeAt.
	qUptime   int64
	qUptimeAt time.Time
	// rebuild is the mark of a rebuild load in progress on a quarantined
	// server (rebuild_load.go); it has its own lock, never promoteMu.
	rebuild rebuildLoad

	// qUp is whether MySQL answered guardQuarantined's last tick;
	// qStartPending: a start of MySQL it has not reported yet.
	qUp           bool
	qStartPending bool
	// qUnverified counts the guard's rounds in a row that could not check
	// the flags (guardQuarantined, step 6); qUnverifiedAt is when such a
	// streak was last reported. qLockOpenAt: when the guard last logged
	// that it could not open the lift lock file. The caller holds
	// promoteMu.
	qUnverified   int
	qUnverifiedAt time.Time
	// qMarkFails and qMarkNext: the quarantine guard's marker step failed
	// qMarkFails times in a row and tries again at qMarkNext at the earliest
	// (markerBackoff).
	qMarkFails  int
	qMarkNext   time.Time
	qLockOpenAt time.Time
	// loadsRunning counts the snapshot jobs (dump, clone) running now that
	// did not mark a rebuild; the guard's load marker step waits for it to
	// reach zero. lmFails and lmNext are qMarkFails and qMarkNext for that
	// step (load_marker.go); the guard holds promoteMu when it uses them.
	loadsRunning atomic.Int32
	lmFails      int
	lmNext       time.Time
	// relocked reports that the guard found a quarantined server writable
	// without a legitimate lift (while: proto.QuarantineWhileRunning) or
	// could not check it (proto.QuarantineWhileUnverified); nil reports
	// nothing. Called under promoteMu: it must only queue.
	relocked func(h Host, now time.Time, while string)
	// relockQueuedAt is the guard clock when a relock event was last
	// queued (reportRelocked). The caller holds promoteMu.
	relockQueuedAt time.Time
	// qNotice: the quarantine took effect in this guard round
	// (guardQuarantined), queued once the round's work is done
	// (sendRoundEvents). The caller holds promoteMu.
	qNotice *proto.QuarantinedEvent
	// outbox: the guard's events not sent to the panel yet (enqueue);
	// RunEvents sends them (event_queue.go). It has its own lock, never
	// promoteMu. sendWarned: a failed send was logged; owned by the
	// sender.
	outbox     eventQueue
	sendWarned bool

	// startLockState is the start lock (startlock.go) as last checked,
	// reported while startLockSet; startLockMu guards both.
	startLockMu    sync.Mutex
	startLockState proto.StartLockState
	startLockSet   bool
	// The start lock's guard (startlock_guard.go); the caller holds
	// promoteMu. startLockProved: this agent run PERSISTed read_only and
	// super_read_only ON on a live MySQL since the quarantine; the guard
	// trusts it only while both are still on (readOnlyProvedNow), and a
	// promotion PERSISTs them again whatever it says (releaseForPromote).
	// startLockNextTry: a write of the lock (or its release) failed, the
	// next is not tried before then. startLockCheckedAt: when
	// startLockStatus last ran. bootFailAt: the time of the last
	// "bootstrap file" error log line reported; bootLog and bootLogAt:
	// the error log as --print-defaults named it, and when it was read.
	startLockProved    bool
	startLockNextTry   time.Time
	startLockCheckedAt time.Time
	bootFailAt         time.Time
	bootLog            string
	bootLogAt          time.Time
	// bootLogWarnAt: when an unreadable error log was last logged.
	// bootSince: the guard wrote a missing or changed lock file again
	// while MySQL was down; the log is read from then (the managed
	// config's mtime) until MySQL answers.
	bootLogWarnAt time.Time
	bootSince     time.Time
	// bootLogNoDir: log_error is this relative name and the datadir is not
	// known, so the log cannot be found.
	bootLogNoDir string
	// startLogUnread is the report of an error log that cannot be watched
	// (boot_log_report.go), read by the health report without promoteMu:
	// nil before it was judged, "" when there is nothing to report.
	startLogUnread atomic.Pointer[string]

	salvageMu sync.Mutex // a salvage rename, a delete or the sweep; never held across mysqlbinlog
	// salvageRun is held by the one mysql.salvage that may run; another
	// is refused (TryLock).
	salvageRun sync.Mutex
	// leftoverMu orders the writes and reads of the leftover set file
	// (salvage.go: recordLeftover).
	leftoverMu sync.Mutex

	// The lease of a planned promote this agent holds as the old master
	// (promote_lease_guard.go). leaseMu is a leaf: it guards only these
	// fields and is never held across SQL, the flock or another lock.
	leaseMu     sync.Mutex
	lease       *leaseSession
	leaseKept   string    // the nonce of a lease kept after its file is gone, until nobody is written
	leasePingAt time.Time // when the lease session was last pinged
	leaseLost   bool      // a ping of the lease session failed
	// leaseDB is the lease guard's pool for reading the claim, for leaseDBHost.
	leaseDBMu   sync.Mutex
	leaseDB     *sql.DB
	leaseDBHost Host

	// lift counts this agent's lifts of read-only (lift.go); one gate per
	// driver, made by Register (or on first use).
	liftOnce sync.Once
	lift     *liftGate
	// The lifts' status lines (lifted.go): P425/P425a while a put-back is
	// pending, the last P427.
	liftStatusMu   sync.Mutex
	putBackPending string
	liftEscalated  string

	// The leftover -u marker rule (promote_leftover_marker.go): the cause of
	// the last failed write of dbp-nobody for it ("" when none stands), and
	// the time before which the guard does not look again.
	markerLeftMu    sync.Mutex
	markerLeftCause string
	markerLeftNext  time.Time
	// The armed record's observation round and Rule K (promote_armed.go):
	// when the next round is due, the last note write of an entry that
	// failed (nil: none), and Rule K's last failure (nil: none).
	armedNext    time.Time
	armedNoteErr error
	ruleKErr     error

	// promoteReqs counts the mysql.promote requests read and not ended
	// (promote_pending.go).
	promoteReqs atomic.Int64
	// promoteSeen counts every unit ever added to promoteReqs and never
	// goes down (promoteRequestsSeen, hold.go).
	promoteSeen atomic.Uint64
	// pendingHold: a hold restoreAs could not write (hold_release.go),
	// counted as a hold until the guard writes it; nil without one.
	pendingHold atomic.Pointer[pendingHold]
	// leftOpen is closed once the settling of a write-opening connection
	// named by the promoting marker this agent started with is done
	// (promote_open.go); nil when there was none. Set by Register.
	leftOpen chan struct{}

	// Test hooks; nil means the real installer and NewRealHost.
	inst    installer
	newHost hostFactory
}

// Register adds the driver's commands to reg. Each command group lives in
// its own file and registers itself through a register<Name> method.
func (d *Driver) Register(reg *commands.Registry) {
	if d.PinDir != "" && d.pins == nil {
		p, err := LoadPins(d.PinDir)
		if err != nil && d.Logger != nil {
			d.Logger.Error("pin files unusable; guarded mysql commands are refused until they are fixed", "err", err)
		}
		p.logger = d.Logger
		d.pins = p
	}
	// Before any request: an approval a protected command used belongs to
	// an attempt that ended with the last agent process (rebuild_used.go).
	d.dropUsedApprovalAtStart()
	d.liftGate()
	// Before anything can lift: a put-back an earlier run left pending
	// (Mn-3) is finished first.
	d.resumePutBackAtStart(context.Background())
	d.settleLeftOpenAtStart()
	// A lock file under the claim rule left by an agent that ended is
	// Claimed before the monitor's first guard round can act on it.
	if err := d.settleLeaseAtStart(); err != nil {
		d.warn("promote lock file not settled at start; the guard settles it at its first round", "err", err)
	}
	// A locked replica holding a promote record is held from the start
	// (hold.go, rule 4), without failing when MySQL does not answer.
	d.holdAtStart()
	if d.relocked == nil {
		d.relocked = d.reportRelocked
	}
	// Strict mode on a quarantined server (strict.go).
	if d.pins != nil {
		reg.SetGate(d.strictGate)
	}
	d.registerStatus(reg)
	d.registerConnect(reg)
	d.registerPreflight(reg)
	d.registerConfigure(reg)
	d.registerUsers(reg)
	d.registerCheckAccount(reg)
	d.registerReplicaAccounts(reg)
	d.registerSourceLogin(reg)
	d.registerSnapshot(reg)
	d.registerReplication(reg)
	d.registerInstall(reg)
	d.registerDatabases(reg)
	d.registerTLS(reg)
	d.registerPromote(reg)
	d.registerPromoteJob(reg)
	d.registerQuarantine(reg)
	d.registerRepoint(reg)
	d.registerReplicationAccount(reg)
	d.registerBinlog(reg)
	d.registerConnections(reg)
	d.registerLeftover(reg)
	d.registerSalvage(reg)
	d.registerRecordReplicas(reg)
	d.registerRebuildApproval(reg)
}

// liftLockPath is the lift lock file: LiftLock, else DefaultLiftLock.
func (d *Driver) liftLockPath() string {
	if d.LiftLock != "" {
		return d.LiftLock
	}
	return DefaultLiftLock
}

// liftGate is the driver's one lift gate.
func (d *Driver) liftGate() *liftGate {
	d.liftOnce.Do(func() {
		d.lift = newLiftGate(d.liftLockPath())
		d.lift.hooks = &liftHooks{d: d}
	})
	return d.lift
}

// Pins is the driver's pinned role and source; nil without PinDir. The
// health monitor bootstraps the role through it.
func (d *Driver) Pins() *Pins { return d.pins }

// allow checks cmd against the pins (Pins.Allow); everything is allowed
// without them.
func (d *Driver) allow(cmd string, params any) error {
	if d.pins == nil {
		return nil
	}
	return d.pins.Allow(cmd, params)
}

func (d *Driver) host() (Host, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.Host == nil {
		return nil, ErrNoHost
	}
	return d.Host, nil
}

// openAdmin is Host.Open with the failures the user can fix (a refused
// stored account, no account at all) turned into ParamErrors.
func openAdmin(ctx context.Context, h Host) (*sql.DB, error) {
	db, err := h.Open(ctx)
	return adminOpened(db, err)
}

// adminOpened is openAdmin's answer for what Open returned.
func adminOpened(db *sql.DB, err error) (*sql.DB, error) {
	var le *LoginError
	switch {
	case errors.Is(err, errListenerRefused):
		return nil, listenerRefusedParam{&commands.ParamError{Msg: loginFailure(err)}}
	case errors.As(err, &le):
		return nil, &commands.ParamError{Msg: loginFailure(le.Err)}
	case errors.Is(err, ErrNotConnected):
		return nil, &commands.ParamError{Msg: err.Error()}
	}
	return db, err
}
