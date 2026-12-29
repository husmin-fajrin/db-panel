// Package orchestrator runs the panel's multi-step jobs: "Siapkan master"
// (prepare_master), "Buat replika" (create_replica), "Resync ulang"
// (resync_replica), adding or removing databases on a running replica
// (add_databases, remove_databases), and the MySQL certificates
// (mysql_tls; see tls.go), and the promotion of a replica to
// master (promote_planned, promote_emergency; see promote.go). It also runs
// the direct controls
// (stop, start, lock, detach, delete), which are single agent commands
// refused while the server has a job. A job
// is a list of steps, each of which calls agent commands through the hub;
// long agent operations (clone, dump, install) are agent jobs whose events
// reach the job through HandleEvent.
//
// Each job runs on one goroutine at a time, and that goroutine makes every
// store write about the job once it exists. A job stops on its goroutine
// when it succeeds, fails, is canceled or waits for the user; Approve, Retry
// and Cancel start a new goroutine that picks it up from the store, so they
// work the same after a panel restart. What a job learns along the way (the
// copy method, the confirmed databases, the agent job it waits for) is kept
// in its ParamsJSON.
package orchestrator

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/husmin-fajrin/db-panel/internal/mysqlversion"
	"github.com/husmin-fajrin/db-panel/internal/panel/hub"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/redact"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
	"github.com/husmin-fajrin/db-panel/internal/secrets"
)

// Job kinds.
const (
	KindPrepareMaster   = "prepare_master"
	KindCreateReplica   = "create_replica"
	KindAddDatabases    = "add_databases"
	KindRemoveDatabases = "remove_databases"
	KindResyncReplica   = "resync_replica"
	KindMySQLTLS        = "mysql_tls" // "Pasang sertifikat MySQL"
	// KindTightenTLS is a job kind of older panels: no job of it is started or
	// run again. Its stored rows are still listed.
	KindTightenTLS = "tighten_tls"
	// "Perbaiki sambungan replikasi" (repair_link.go): a replica's new
	// account, without copying data.
	KindRepairLink = "repair_link"
	// The promotion of a replica to master (promote.go).
	KindPromotePlanned   = "promote_planned"
	KindPromoteEmergency = "promote_emergency"
	// The quarantined old master's short jobs (oldmaster.go): "Periksa
	// data tertinggal" and "Amankan data tertinggal".
	KindLeftover = "leftover"
	KindSalvage  = "salvage"
)

// isPromote reports whether kind is a promotion job.
func isPromote(kind string) bool {
	return kind == KindPromotePlanned || kind == KindPromoteEmergency
}

// seedsReplica reports whether kind is a job that copies the master's data
// to a replica and connects it: create_replica and resync_replica.
func seedsReplica(kind string) bool {
	return kind == KindCreateReplica || kind == KindResyncReplica
}

// changesDatabases reports whether kind is a job that changes the databases
// a ready replica follows.
func changesDatabases(kind string) bool {
	return kind == KindAddDatabases || kind == KindRemoveDatabases
}

const (
	// replUser is the check login every server of a topology has
	// (mysql.ensureCheckAccount): no privileges. Replicas replicate with
	// accounts of their own.
	replUser = "dbpanel_cek"

	defaultOfflineGrace = 2 * time.Minute // agent offline while its job runs
	defaultPollEvery    = 5 * time.Second // agent job status / online check
	callTimeout         = 2 * time.Minute // one ordinary agent command
	restartTimeout      = 10 * time.Minute
	cancelTimeout       = 15 * time.Second
	syncTimeoutSec      = 900 // mysql.waitSynced: one progress window of a verify
	// defaultCatchUpMax bounds a verify whose replica keeps making progress
	// (a large copy of a busy master can take hours to catch up).
	defaultCatchUpMax = 2 * time.Hour
	// defaultVerifyIOWait bounds the wait for a replica's receiver to
	// connect with verification before tls_verified is set (SEC-63c).
	defaultVerifyIOWait = time.Minute

	// Caps on what an agent sends (SEC-34): one job.log line, one step
	// message, one agent job result, and the databases of an inventory.
	maxLogLine      = 1 << 10
	maxStepMessage  = 4 << 10
	maxAgentResult  = 1 << 20
	maxInventoryDBs = 5000

	resumeError = "panel dimulai ulang saat job berjalan"
)

// Deps are the Runner's dependencies.
type Deps struct {
	Store   *store.Store
	Hub     *hub.Hub
	Secrets *secrets.Box // seals the replication password
	Publish func(event string, data any)
	Logger  *slog.Logger
	Now     func() time.Time
	// LocalServerID is the panel host's own server, paired with address
	// 127.0.0.1; replicas reach a master there at PublicHost.
	LocalServerID int64
	PublicHost    string
	// Alerts hears how jobs end (the panel's Monitor); nil ignores it.
	Alerts Alerts
	// MySQLCA signs the MySQL servers' certificates (tls.go).
	MySQLCA MySQLCA
	// Health is the panel's Monitor: the consideration data of a promotion
	// reads its views and asks it for fresh reports. nil: none (promote
	// then sees every server without a report).
	Health Health
	// Version is the panel's version. An agent of another version may not
	// take part in a promotion (SEC-62); "" skips that check.
	Version string
	// SendText sends a message through Telegram with the saved settings
	// (the result of "Periksa data tertinggal", spec 5.4); nil sends
	// nothing.
	SendText func(ctx context.Context, text string) error
	// PortProbe reports whether hostPort accepts a TCP connection from the
	// panel host within ctx (the gate's master_port row, gate_port.go);
	// nil dials with net.Dialer and a one-second timeout.
	PortProbe func(ctx context.Context, hostPort string) bool
}

// Alerts is told when a job fails (step is the title of the step that
// failed) and when one succeeds or is canceled.
type Alerts interface {
	JobFailed(serverID int64, jobID, kind, step, errText string)
	JobEnded(serverID int64, jobID string)
	// ReplicaChanged: the replica's state or paused flag was just written
	// (MySQL changed with it), so its last health report is out of date.
	ReplicaChanged(serverID int64)
	// AgentNeedsUpgrade: the server's agent answered a command it does not
	// know (unknown_command), so it is older than this panel.
	AgentNeedsUpgrade(serverID int64)
	// Forget: the server was deleted; the Monitor drops what it keeps of it.
	Forget(serverID int64)
}

// Runner starts, runs and steers orchestrated jobs.
type Runner struct {
	d   Deps
	log *slog.Logger
	now func() time.Time
	// offlineGrace is how long an agent may stay away while the panel waits
	// for its job; pollEvery how often the wait checks the agent. Tests
	// shorten both.
	offlineGrace time.Duration
	pollEvery    time.Duration
	// catchUpMax bounds a verify while the replica makes progress; tests
	// shorten it.
	catchUpMax time.Duration
	// promoteCatchUp bounds "Replika mengejar" (ruling R2: 10 minutes);
	// tests shorten it.
	promoteCatchUp time.Duration
	// verifyIOWait bounds awaitVerifiedLink; tests shorten it.
	verifyIOWait time.Duration
	// unlockTimeout bounds mysql.unlockPromote (callTimeout); tests
	// shorten it.
	unlockTimeout time.Duration
	// otherReadTimeout bounds PromoteView's live read of each other
	// replica (otherReplicaReadTimeout); tests shorten it.
	otherReadTimeout time.Duration
	// afterUnlockAnswer, when set (tests), runs in UnlockPromoteLock
	// between the agent's answer and the repeated checks.
	afterUnlockAnswer func(jobID string)
	// afterReopen, when set (tests), runs in Retry between ReopenJob and
	// launch.
	afterReopen func(jobID string)
	// settleStore, when set (tests), replaces Store.SettleRebuild in the
	// connect step of a rebuild.
	settleStore func(jobID, paramsJSON string, serverID int64) error
	// paramsStore, when set (tests), replaces Store.SetJobParams in
	// jobRun.save and jobRun.saveState.
	paramsStore func(jobID, paramsJSON string) error
	// gateFault, when set (tests), makes Gate fail with its error for in
	// (a gate that cannot judge, as on a store failure).
	gateFault func(in GateInput) error
	// ctlWarn is the agent's warnings of the controls that run no job.
	ctlWarn controlWarnings

	// versionAsked is the last MySQL version read per server (noteVersion).
	versionMu    sync.Mutex
	versionAsked map[int64]versionAsk

	base context.Context // parent of every job context; ended by Close
	stop context.CancelFunc
	wg   sync.WaitGroup

	startMu sync.Mutex // serialises the checks and creation of new jobs
	// unlocking: masters whose "Buka kunci promote" has mysql.unlockPromote
	// on its way (C-1); guarded by startMu, in memory only.
	unlocking map[int64]bool
	// unlockLogged: per job, the minute of its last refused-unlock log
	// line (logUnlockRefusal); guarded by unlockLogMu, made on first use.
	unlockLogMu  sync.Mutex
	unlockLogged map[string]time.Time
	// boxSeen: the jobs whose decision box UnsentDecision read as shown the
	// last time it read them (unsentBoxState); guarded by boxMu.
	boxMu   sync.Mutex
	boxSeen map[string]bool
	// holdSilent: the jobs whose last hold ("Buka master") was not answered; boxMu.
	holdSilent map[string]bool
	// sentCalls: per job, the last SentBox read (running or done), so that
	// concurrent page views share one and a later one reuses it for
	// sentReuse; guarded by sentMu. sentReadBound bounds each of its
	// reads and those of the sent promote's Ulangi; tests shorten both.
	sentMu    sync.Mutex
	sentCalls map[string]*sentCall
	// unsentCalls: the same for UnsentDecision (the decision box of a planned
	// promote that was not sent); guarded by sentMu.
	unsentCalls   map[string]*unsentCall
	sentReadBound time.Duration
	sentReuse     time.Duration
	// viewCalls: per master, the last PromoteViewShared read (running or
	// done), shared by the promote screen's views before the password and
	// reused for viewReuse; guarded by viewMu.
	viewMu    sync.Mutex
	viewCalls map[int64]*viewCall
	viewReuse time.Duration
	// sentDecide replaces decideSent when set (tests, to reach Invalid).
	sentDecide func(sentIn) sentDecision
	// supersededFn replaces supersededBy in the sent-promote reads when set
	// (tests, to reach a store error).
	supersededFn func(store.Job) (string, error)

	// updateJobFn replaces Store.UpdateJob when set, and storeRetryWait is
	// the wait before a retry of a failed write of a job's status (0: the
	// default); both for tests (PC-5).
	updateJobFn    func(id, status string, step int, errMsg string, at time.Time) error
	storeRetryWait time.Duration

	// flights holds the keys of the passwordless live agent calls in
	// flight (flight), guarded by flightMu.
	flightMu sync.Mutex
	flights  map[string]struct{}
	// claimReads holds, per server, the page read of its claim state in
	// flight (OldMasterClaim), guarded by flightMu.
	claimReads map[int64]*claimRead
	// cancelChecked, when set (tests), runs in Cancel between its check of
	// the stored job and the cancel it hands to the job's goroutine.
	cancelChecked func(jobID string)
	// approveWait, when set (tests), replaces approveWait.
	approveWait time.Duration
	// notSentStore replaces Store.MarkPromoteNotSent when set (tests).
	notSentStore func(id, oldParams, params string, promotionID int64) error
	// failSentStore replaces Store.FailSentPromote when set (tests).
	failSentStore func(id, oldParams, params string, step int, errMsg string, promotionID int64, now time.Time) error
	invMu         sync.Mutex // serialises read-modify-write of inventories
	promoMu       sync.Mutex // serialises read-modify-write of promotions
	// targets holds the per-server locks of lockTarget (quarantine_retry.go
	// gives the lock order); guarded by targetMu. lockTargetHook, when set
	// (tests), runs at each lockTarget.
	targetMu       sync.Mutex
	targets        map[int64]*targetLock
	lockTargetHook func(serverID int64)
	// onlineSend bounds each send of OnOnline and of the quarantine round
	// (onlineSendTimeout); tests shorten it.
	onlineSend time.Duration
	// retries is the pending-quarantine round's schedule, by server;
	// guarded by retryMu. retryScan is how often the round looks
	// (quarantineRetryScan); tests shorten it. Resume starts the round
	// once (retryOnce).
	retryMu sync.Mutex
	retries map[int64]*quarantineDue
	// connectWait is connectReportWait. awaiting holds when each agent
	// connected, while its pending quarantine waits for the report of that
	// connect (guarded by retryMu).
	connectWait time.Duration
	awaiting    map[int64]time.Time
	// again: the schedule of the quarantines the panel puts again by itself
	// (quarantine_again.go); guarded by retryMu, like deleting, the
	// servers being deleted.
	again     map[int64]*againState
	deleting  map[int64]bool
	retryScan time.Duration
	retryOnce sync.Once
	// writableNoted: the promotions whose job log got P160 (an old master
	// read writable when its pending quarantine was sent); guarded by
	// retryMu. Not kept across a restart: one more line at most.
	writableNoted map[int64]bool
	// The evidence of an opened old master (promote_point.go), guarded by
	// retryMu: watch holds the old masters of a partly done promote (loaded
	// once, kept by setJob and Resume); noteBusy is set while one note runs;
	// deferredOpened holds a report that came while its job was active.
	// reportLookupHook is a test seam.
	watch            map[int64]bool
	watchLoaded      bool
	noteBusy         bool
	deferredOpened   map[string]time.Time
	reportLookupHook func(serverID int64)
	// debtMu: one end request of an owed approval at a time
	// (payApprovalDebt).
	debtMu sync.Mutex
	// memDebt: jobs whose owed end could not be stored (job id -> approval
	// id), guarded by memMu.
	memMu   sync.Mutex
	memDebt map[string]string

	// ports keeps the gate's probes of the masters' MySQL ports.
	ports portProbes

	// autoInvAt is when refreshUnknownAccount last sent an inventory read
	// to each server (autoInventoryEvery), in memory only; guarded by
	// autoInvMu. A deleted server's record is dropped.
	autoInvMu sync.Mutex
	autoInvAt map[int64]time.Time
	// autoInvTaken, when set (tests), runs in refreshUnknownAccount right
	// after the window is taken, before the read is sent.
	autoInvTaken func(serverID int64)

	// accountsState: the replica account service (accounts.go).
	accountsState
	debtsState

	mu     sync.Mutex
	live   map[string]*liveJob // jobs with a goroutine
	closed bool
}

// New returns a Runner. Call Resume once at startup and Close at shutdown.
func New(d Deps) *Runner {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Publish == nil {
		d.Publish = func(string, any) {}
	}
	base, stop := context.WithCancel(context.Background())
	r := &Runner{
		d: d, log: d.Logger, now: d.Now,
		offlineGrace: defaultOfflineGrace, pollEvery: defaultPollEvery, catchUpMax: defaultCatchUpMax,
		promoteCatchUp: defaultPromoteCatchUp, verifyIOWait: defaultVerifyIOWait, unlockTimeout: callTimeout, sentReadBound: unlockCandidateRead, sentReuse: sentBoxReuse, viewReuse: sentBoxReuse,
		otherReadTimeout: otherReplicaReadTimeout, base: base, stop: stop, live: make(map[string]*liveJob), unlocking: make(map[int64]bool),
		targets: make(map[int64]*targetLock), onlineSend: onlineSendTimeout, connectWait: connectReportWait, awaiting: make(map[int64]time.Time), retries: make(map[int64]*quarantineDue),
		again: make(map[int64]*againState), deleting: make(map[int64]bool),
		retryScan: quarantineRetryScan, autoInvAt: make(map[int64]time.Time),
	}
	// The Monitor words master_locked by whether the panel holds a
	// promote's lock record (P53); it cannot import this package.
	if pl, ok := d.Health.(interface {
		SetPromoteLocked(func(int64) monitor.PromoteLock)
	}); ok {
		pl.SetPromoteLocked(r.PromoteLock)
	}
	// The Monitor tells it when a live report reads a server writable, as
	// evidence that an old master was opened after a promote was sent.
	if wr, ok := d.Health.(interface {
		SetWritableReport(func(int64, time.Time))
	}); ok {
		wr.SetWritableReport(r.reportedWritable)
	}
	return r
}

// Close stops every job goroutine, the pending-quarantine round and its
// sends, and waits for them. Jobs interrupted this way stay running in the
// store; Resume marks them failed at the next start.
func (r *Runner) Close() {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.stop()
	r.wg.Wait()
}

// Connect hands the admin account to the server's agent (mysql.connect),
// which keeps it, and stores the inventory it answers.
func (r *Runner) Connect(ctx context.Context, serverID int64, p proto.ConnectParams) (proto.ConnectResult, error) {
	if !p.ConsentRequired {
		return r.inventoryCall(ctx, serverID, "mysql.connect", p)
	}
	res, _, err := r.inventoryCallChecked(ctx, serverID, "mysql.connect", p, func(res proto.ConnectResult) error {
		v, st := monitor.BoundedVersion(res.Status.Version), res.Status
		if res.NotSaved || mysqlversion.ConsentNeeded(v, st.VersionTested, st.VersionFork) &&
			(!p.AcceptUntested || !mysqlversion.SameRelease(p.AcceptedVersion, v)) {
			return &UntestedVersionError{Version: v}
		}
		return nil
	})
	return res, err
}

// RefreshInventory re-reads the server's MySQL inventory with the account
// its agent keeps and stores it.
//
// One read per server at a time (PC-2): the buttons that call it need no
// password, so a second press while one runs gets errBusy, and the call is
// detached from the request so a hang-up does not release the claim.
func (r *Runner) RefreshInventory(ctx context.Context, serverID int64) (proto.ConnectResult, error) {
	release, err := r.flight("inventory:" + fmt.Sprint(serverID))
	if err != nil {
		return proto.ConnectResult{}, err
	}
	defer release()
	return r.readInventory(context.WithoutCancel(ctx), serverID)
}

// readInventory is RefreshInventory without the claim: the steps of a job
// read through it, so a button's press never fails a job.
func (r *Runner) readInventory(ctx context.Context, serverID int64) (proto.ConnectResult, error) {
	res, _, err := r.refreshInventory(ctx, serverID)
	return res, err
}

// refreshInventory is RefreshInventory that also says whether the list was
// cut at maxInventoryDBs: a caller that decides what to drop from it must
// refuse a cut list (FR-6).
func (r *Runner) refreshInventory(ctx context.Context, serverID int64) (proto.ConnectResult, bool, error) {
	return r.inventoryCallCut(ctx, serverID, "mysql.inventory", nil)
}

// errInventoryCut refuses a decision about dropping that a cut inventory
// cannot support.
func errInventoryCut(what string) error {
	return fmt.Errorf("daftar database %s lebih dari %d; panel tidak bisa memeriksa semuanya, pekerjaan ditolak agar tidak ada "+
		"database yang dibuang atau ditimpa tanpa dicek", what, maxInventoryDBs)
}

// fullInventory is refreshInventory for a step that works out something from
// the server's databases: it returns every name the agent answered. Only the
// stored copy is cut at maxInventoryDBs.
func (r *Runner) fullInventory(ctx context.Context, serverID int64) ([]proto.DatabaseInfo, error) {
	var all []proto.DatabaseInfo
	_, _, err := r.inventoryCallChecked(ctx, serverID, "mysql.inventory", nil, func(res proto.ConnectResult) error {
		all = res.Databases
		return nil
	})
	return all, err
}

func (r *Runner) inventoryCall(ctx context.Context, serverID int64, cmd string, params any) (proto.ConnectResult, error) {
	res, _, err := r.inventoryCallCut(ctx, serverID, cmd, params)
	return res, err
}

// inventoryCallCut is inventoryCall, also saying whether the list was cut.
func (r *Runner) inventoryCallCut(ctx context.Context, serverID int64, cmd string, params any) (proto.ConnectResult, bool, error) {
	return r.inventoryCallChecked(ctx, serverID, cmd, params, nil)
}

// inventoryCallChecked is inventoryCallCut; check, when set, may refuse the
// agent's answer, and then nothing is stored.
func (r *Runner) inventoryCallChecked(ctx context.Context, serverID int64, cmd string, params any,
	check func(proto.ConnectResult) error) (proto.ConnectResult, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	var res proto.ConnectResult
	if err := r.d.Hub.Call(ctx, serverID, cmd, params, &res); err != nil {
		return res, false, err
	}
	if check != nil {
		if err := check(res); err != nil {
			return res, false, err
		}
	}
	cut := len(res.Databases) > maxInventoryDBs
	if cut {
		r.log.Warn("inventory truncated", "server_id", serverID, "databases", len(res.Databases), "kept", maxInventoryDBs)
		res.Databases = res.Databases[:maxInventoryDBs]
	}
	err := r.updateInventory(serverID, func(inv *store.Inventory) {
		recordVersion(inv, res.Status) // before Connected: it compares with the earlier answer
		inv.Connected = true
		inv.Databases, inv.MissingGrants = res.Databases, res.MissingGrants
		inv.Account = storedAccount(res.Account)
	})
	if err != nil {
		return res, cut, err
	}
	if len(res.MissingGrants) == 0 {
		r.tellGrants(serverID, "")
	}
	r.d.Publish("mysql_inventory", map[string]any{"id": serverID})
	return res, cut, nil
}

// maxAccount bounds the MySQL account an agent reports, in bytes.
const maxAccount = 255

// storedAccount is the MySQL account an agent reported (user@host), as the
// inventory keeps it: one line without control or format characters
// (agentPart) and at most maxAccount bytes, cut on a UTF-8 boundary.
func storedAccount(s string) string {
	s = agentPart(s, maxAccount)
	if len(s) <= maxAccount {
		return s
	}
	cut := maxAccount
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// updateInventory applies change to the server's inventory (a new one when
// none is stored) and saves it.
func (r *Runner) updateInventory(serverID int64, change func(inv *store.Inventory)) error {
	r.invMu.Lock()
	defer r.invMu.Unlock()
	inv, err := r.d.Store.GetInventory(serverID)
	if errors.Is(err, store.ErrNotFound) {
		inv, err = store.Inventory{ServerID: serverID}, nil
	}
	if err != nil {
		return err
	}
	change(&inv)
	inv.UpdatedAt = r.now()
	return r.d.Store.SetInventory(inv)
}

// createJob stores a new queued job and starts its goroutine. Callers hold
// startMu.
func (r *Runner) createJob(kind string, serverID, topologyID int64, st jobState, steps []string) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(b[:])
	params, err := json.Marshal(st)
	if err != nil {
		return "", err
	}
	j := store.Job{ID: id, Kind: kind, ServerID: serverID, TopologyID: topologyID, ParamsJSON: string(params), CreatedAt: r.now()}
	if err := r.d.Store.CreateJob(j, steps); err != nil {
		return "", err
	}
	r.d.Publish("job_update", map[string]any{"id": id, "kind": kind, "server_id": serverID, "status": store.JobQueued})
	if err := r.launch(id, action{kind: actRun}); err != nil {
		// No goroutine will run it: do not leave it queued, blocking the server.
		msg := "pekerjaan tidak bisa dimulai: " + logErr(err)
		now := r.now()
		if serr := r.d.Store.SetStep(id, 0, store.StepFailed, msg, now); serr != nil {
			r.log.Warn("fail step of unstarted job", "job", id, "err", serr)
		}
		if uerr := r.d.Store.UpdateJob(id, store.JobFailed, 0, msg, now); uerr != nil {
			r.log.Warn("fail unstarted job", "job", id, "err", uerr)
		}
		r.jobFailed(serverID, id, kind, steps[0], msg)
		return "", err
	}
	return id, nil
}

// ErrBusy is wrapped by the refusal of an operation on a server that has an
// unfinished job ("server ini masih punya pekerjaan yang belum selesai").
var ErrBusy = errors.New("masih punya pekerjaan yang belum selesai")

// refuseBusy refuses a server with a queued, running or waiting job, and
// any server of a topology whose promotion is running.
func (r *Runner) refuseBusy(serverID int64, who string) error {
	if _, busy, err := r.d.Store.ActiveJobForServer(serverID); err != nil {
		return err
	} else if busy {
		return fmt.Errorf("%s %w", who, ErrBusy)
	}
	topoID, err := r.topologyOf(serverID)
	if err != nil || topoID == 0 {
		return err
	}
	return r.refusePromoteRunning(topoID, who)
}

// refusePromoteRunning refuses who while a promotion of topology topoID
// is queued, running or waiting. A load asks it before the lock record's
// refusal (T15b), which names "Buka kunci promote", a button a running
// promote job does not offer (final review M-1).
func (r *Runner) refusePromoteRunning(topoID int64, who string) error {
	if _, busy, err := r.d.Store.ActiveJobForTopology(topoID, KindPromotePlanned, KindPromoteEmergency); err != nil {
		return err
	} else if busy {
		return fmt.Errorf("%s %w (promote sedang berjalan di topologinya)", who, ErrBusy)
	}
	return nil
}

// topologyOf is the topology serverID is the master, a replica or the
// quarantined old master of; 0 when none.
func (r *Runner) topologyOf(serverID int64) (int64, error) {
	if t, err := r.d.Store.GetTopologyByMaster(serverID); err == nil {
		return t.ID, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return 0, err
	}
	if rep, err := r.d.Store.GetReplicaByServer(serverID); err == nil {
		return rep.TopologyID, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return 0, err
	}
	if t, err := r.d.Store.GetTopologyByOldMaster(serverID); err == nil {
		return t.ID, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return 0, err
	}
	return 0, nil
}

// jobFailed and jobEnded tell Deps.Alerts how a job ended.
func (r *Runner) jobFailed(serverID int64, jobID, kind, step, errText string) {
	if r.d.Alerts != nil {
		r.d.Alerts.JobFailed(serverID, jobID, kind, step, errText)
	}
}

func (r *Runner) jobEnded(serverID int64, jobID string) {
	if r.d.Alerts != nil {
		r.d.Alerts.JobEnded(serverID, jobID)
	}
}

// replicaChanged tells Deps.Alerts that the replica's state or paused flag
// was just written.
func (r *Runner) replicaChanged(serverID int64) {
	if r.d.Alerts != nil {
		r.d.Alerts.ReplicaChanged(serverID)
	}
}

type actionKind int

const (
	actRun actionKind = iota // a new job
	actApprove
	actRetry
	actCancel
)

// action is what a job goroutine is asked to do. step binds an approval or
// retry to the step that was current when Approve or Retry was called, so
// a late double click cannot approve a later step.
type action struct {
	kind actionKind
	step int
	// shown: the request an approval was given to (ApprovalFingerprint).
	shown string
	// done, of an approval, receives whether it was used; Approve waits
	// for it. Buffered, answered once.
	done chan error
}

// answer tells whoever waits for act whether it was used (nil) or why not.
func (a action) answer(err error) {
	if a.done != nil {
		a.done <- err
	}
}

// liveJob is a job that has a goroutine.
type liveJob struct {
	id     string
	ctx    context.Context
	cancel context.CancelFunc
	// userCanceled tells a context ended by Cancel from one ended by Close.
	userCanceled atomic.Bool

	// Guarded by Runner.mu.
	pending     *action // asked for while the goroutine was finishing
	watching    bool    // waiting for an agent job's events
	watchServer int64
	watchJob    string // "" until the agent answered with the job id

	evMu   sync.Mutex
	events []proto.Event
	notify chan struct{} // cap 1: events were queued

	// logs bounds the job's log lines (jobRun.logLine) over the runs of
	// this goroutine.
	logs logBudget
	// endingApproval: this attempt already handled the end of root's
	// approval of its rebuild (endApprovalAfter); a run clears it.
	endingApproval atomic.Bool
}

// maxJobLogPerMinute is how many lines a job writes to its log in one
// minute of the panel's clock (spec 5.8, K49); the lines over it are
// counted and skipped, and one textJobLogCut says how many.
const maxJobLogPerMinute = 300

// textJobLogCut is P36 (not in the spec): the limit, then how many lines
// were skipped.
const textJobLogCut = "Log pekerjaan ini dibatasi %d baris per menit; %d baris dilewati."

// logBudget counts a job's log lines in the current minute and those it
// skipped. It holds two counts and a time, whatever the job writes.
type logBudget struct {
	mu      sync.Mutex
	minute  time.Time // the minute counted; zero before the first line
	written int
	skipped int // lines skipped and not yet reported by P36
}

// take reports whether a line may be written at now (always when exempt)
// and how many skipped lines are to be reported first (P36). A new minute
// (forward, or back when the clock was set back) starts a new count and
// hands over the skipped lines of the one before. An exempt line counts
// nothing and hands over the skipped lines at once.
func (b *logBudget) take(now time.Time, exempt bool) (ok bool, report int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if m := now.Truncate(time.Minute); !m.Equal(b.minute) {
		b.minute, b.written = m, 0
		report, b.skipped = b.skipped, 0
	}
	if exempt {
		report, b.skipped = report+b.skipped, 0
		return true, report
	}
	if b.written >= maxJobLogPerMinute {
		b.skipped++
		return false, report
	}
	b.written++
	return true, report
}

// pending reports whether skipped lines wait for their P36.
func (b *logBudget) pending() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.skipped > 0
}

// push queues ev for the job goroutine; it never blocks.
func (lj *liveJob) push(ev proto.Event) {
	lj.evMu.Lock()
	lj.events = append(lj.events, ev)
	lj.evMu.Unlock()
	select {
	case lj.notify <- struct{}{}:
	default:
	}
}

func (lj *liveJob) drain() []proto.Event {
	lj.evMu.Lock()
	defer lj.evMu.Unlock()
	evs := lj.events
	lj.events = nil
	return evs
}

var (
	errClosed     = errors.New("panel sedang berhenti")
	errNotWaiting = errors.New("pekerjaan tidak sedang menunggu persetujuan")
	errBusy       = errors.New("pekerjaan sedang diproses; coba lagi sebentar")
	errCanceling  = errors.New("pekerjaan sedang dibatalkan")
)

// flight claims key for one live agent call a passwordless button makes
// (PC-2): "Kunci kembali" and "Start replika" of a server, the reads of an
// "Ulangi" of a sent promote. A second claim of a key held answers errBusy,
// the answer the panel already uses, and makes no call. The release must
// run when the call has ended.
func (r *Runner) flight(key string) (release func(), err error) {
	r.flightMu.Lock()
	defer r.flightMu.Unlock()
	if _, held := r.flights[key]; held {
		return nil, errBusy
	}
	if r.flights == nil {
		r.flights = map[string]struct{}{}
	}
	r.flights[key] = struct{}{}
	return func() {
		r.flightMu.Lock()
		delete(r.flights, key)
		r.flightMu.Unlock()
	}, nil
}

// launch hands act to the job's goroutine, starting one when it has none.
func (r *Runner) launch(id string, act action) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return errClosed
	}
	if lj := r.live[id]; lj != nil {
		if act.kind == actCancel {
			lj.userCanceled.Store(true)
			lj.cancel()
			if lj.pending != nil {
				lj.pending.answer(errCanceling)
			}
			lj.pending = &act
			return nil
		}
		if lj.pending != nil {
			if lj.pending.kind == actCancel {
				return errCanceling
			}
			return errBusy
		}
		// The goroutine is finishing (the store already shows the state
		// act was checked against); it takes act before it exits.
		lj.pending = &act
		return nil
	}
	ctx, cancel := context.WithCancel(r.base)
	lj := &liveJob{id: id, ctx: ctx, cancel: cancel, notify: make(chan struct{}, 1)}
	r.live[id] = lj
	r.wg.Add(1)
	go r.loop(lj, act)
	return nil
}

func (r *Runner) loop(lj *liveJob, act action) {
	defer r.wg.Done()
	for {
		r.execute(lj, act)
		r.mu.Lock()
		if lj.pending != nil {
			act, lj.pending = *lj.pending, nil
			r.mu.Unlock()
			continue
		}
		delete(r.live, lj.id)
		r.mu.Unlock()
		lj.cancel()
		return
	}
}

// execute performs act on the job as the store has it now.
func (r *Runner) execute(lj *liveJob, act action) {
	j, steps, err := r.d.Store.GetJob(lj.id)
	if err != nil {
		r.log.Warn("load job", "job", lj.id, "err", err)
		act.answer(err)
		return
	}
	if act.kind == actCancel || lj.userCanceled.Load() {
		act.answer(errCanceling)
		r.cancelJob(lj, j, steps)
		return
	}
	if lj.ctx.Err() != nil { // shutting down
		act.answer(errClosed)
		return
	}
	switch act.kind {
	case actRun:
		if j.Status != store.JobQueued {
			return
		}
	case actApprove:
		// Queued behind a re-check that ended or changed the request.
		if j.Status != store.JobWaiting {
			act.answer(errNotWaiting)
			return
		}
		if j.CurrentStep != act.step || ApprovalFingerprint(j, steps) != act.shown {
			act.answer(ErrApprovalStale)
			return
		}
		act.answer(nil)
	case actRetry:
		// Retry already reopened a failed job (running) under startMu.
		if j.CurrentStep != act.step || (j.Status != store.JobWaiting && j.Status != store.JobRunning) {
			return
		}
	}
	jr, err := r.newRun(lj, j, steps)
	if err != nil {
		// Never leave it running (Retry reopened it) or waiting with
		// nothing to pick it up: it would block its server.
		r.log.Error("job cannot run", "job", j.ID, "kind", j.Kind, "err", err)
		r.failUnrunnable(j, steps, err)
		return
	}
	// A rebuild of an old master makes it a replica: a quarantine decided
	// before this job existed is over once its lock is had.
	if j.Kind == KindCreateReplica && jr.st.RebuildOldMaster {
		r.lockTarget(j.ServerID)()
	}
	jr.run(j.CurrentStep, act.kind == actApprove)
}

// stepCountError: a stored job has another number of steps than this panel
// runs for its kind.
type stepCountError struct{ have, want int }

func (e stepCountError) Error() string {
	return fmt.Sprintf("pekerjaan punya %d tahap, diharapkan %d", e.have, e.want)
}

// oldJobExit is the sentence that names the way on from a job an older
// panel stored with fewer steps, "" for any other cause.
func oldJobExit(j store.Job, cause error) string {
	if e, ok := errors.AsType[stepCountError](cause); !ok || e.have >= e.want {
		return ""
	}
	switch j.Kind {
	case KindResyncReplica:
		return textOldJobResync
	case KindAddDatabases:
		return textOldJobAdd
	case KindRemoveDatabases:
		return textOldJobRemove
	case KindCreateReplica:
		// The params were read: newRun got as far as counting the steps.
		var st jobState
		_ = json.Unmarshal([]byte(j.ParamsJSON), &st)
		switch {
		case !st.RebuildOldMaster:
			return textOldJobCreate
		case st.QuarantineEnded:
			return textOldJobResync
		}
		return textOldJobRebuild
	}
	return ""
}

// failUnrunnable fails a job whose steps cannot be rebuilt (its params
// unreadable, or a step list this panel does not know), with the reason.
func (r *Runner) failUnrunnable(j store.Job, rows []store.JobStep, cause error) {
	msg := "pekerjaan tidak bisa dilanjutkan setelah pembaruan panel: " + cause.Error()
	exit := oldJobExit(j, cause)
	if j.Kind == KindPrepareMaster {
		// Ulangi would fail the same way, whatever the cause: a new job
		// is the exit.
		exit = textPrepareAgain
	}
	if exit != "" {
		msg = truncate(msg, maxLogLine-len(exit)-2) + ". " + exit
	}
	msg = truncate(msg, maxLogLine)
	now := r.now()
	if err := r.d.Store.SetStep(j.ID, j.CurrentStep, store.StepFailed, msg, now); err != nil {
		r.log.Warn("fail step of unrunnable job", "job", j.ID, "err", err)
	}
	if _, err := r.d.Store.AppendJobLog(j.ID, "error", msg, now); err != nil {
		r.log.Warn("job log", "job", j.ID, "err", err)
	}
	// The replica row first, as fail does: no job ends with its row still
	// creating, resyncing or changing, which would refuse every way on (an
	// old master's rebuild is then "failed before the settle", spec 5.1).
	if seedsReplica(j.Kind) || changesDatabases(j.Kind) {
		state, lastErr := store.ReplicaFailed, msg
		if changesDatabases(j.Kind) {
			state, lastErr = store.ReplicaAttention, failedAt(j.Kind, j.CurrentStep, msg)
		}
		if err := r.d.Store.SetReplicaState(j.ServerID, state, lastErr); err != nil &&
			!errors.Is(err, store.ErrNotFound) {
			r.log.Warn("replica state of unrunnable job", "job", j.ID, "err", err)
		}
		r.replicaChanged(j.ServerID)
	}
	r.dropStoredJobAccount(j)
	if err := r.d.Store.UpdateJob(j.ID, store.JobFailed, j.CurrentStep, msg, now); err != nil {
		if !errors.Is(err, store.ErrJobFinished) {
			r.log.Warn("fail unrunnable job", "job", j.ID, "err", err)
		}
		return
	}
	r.d.Publish("job_update", map[string]any{"id": j.ID, "kind": j.Kind, "server_id": j.ServerID,
		"status": store.JobFailed, "step": j.CurrentStep, "error": msg})
	step := ""
	if j.CurrentStep >= 0 && j.CurrentStep < len(rows) {
		step = rows[j.CurrentStep].Name
	}
	r.jobFailed(j.ServerID, j.ID, j.Kind, step, msg)
}

// JobAck is what the user confirmed for an Approve or a Retry. A job that
// needs a confirmation (needsConfirm) is refused without Confirmed,
// whatever calls it.
type JobAck struct {
	// Shown: ApprovalFingerprint of the request the approve form showed;
	// an Approve of anything else is refused (ErrApprovalStale).
	Shown string
	// Confirmed: the web consumed a fresh job_retry or job_approve token
	// bound to this job and its server.
	Confirmed bool
	// BackupAck: the backup tick (form backup_ack=1) of a planned
	// promote's Retry, and of a rebuild's Retry or Approve before its
	// attempt destroyed data on the old master (RebuildAsksBackupTick),
	// needed when the gate's backup row asks for it.
	BackupAck bool
	// WipeOnly: the databases of the job's WipeList acknowledged again as
	// existing only on the replica (replaces jobState.WipeOnly on Retry).
	WipeOnly []string
	// TypedDatabases: the database names typed for add_databases.
	TypedDatabases []string
	// AcceptConnections: the connections to the old master are acknowledged
	// (Retry of a rebuild).
	AcceptConnections bool
	// Approval, when set, receives the agent's answer about root's
	// approval that a rebuild's Retry or Approve decided on, for the
	// audit.
	Approval *ApprovalSeen
}

// confirmMaxAge is how long the last confirmation of a job that drops data
// lets it be retried.
const confirmMaxAge = 24 * time.Hour

var (
	ErrConfirmStale    = errors.New("konfirmasi terakhir pekerjaan ini lebih dari 24 jam lalu; mulai tindakan baru dari halaman servernya")
	ErrJobNeedsConfirm = errors.New("pekerjaan ini membuang data; ulangi atau setujui lewat dialog konfirmasi")
)

// dropsData reports whether a job of kind with st drops data on a server
// when it runs on (spec 5.6): a resync; a create_replica with leftovers to
// drop, of a quarantined old master, that waited to drop leftovers or for
// CLONE, or whose copy is not made yet, whatever its method (FR-15: CLONE
// replaces everything on the target, ruling 16, and a dump load replaces
// every table it carries; the run that copies may choose either); a remove_databases that
// drops the data; an add_databases that waited for, or has, the drop of
// added databases that already exist on the replica (AddDrop). Its
// Approve and Retry need a fresh confirmation (JobAck.Confirmed).
func dropsData(kind string, st jobState) bool {
	switch kind {
	case KindResyncReplica:
		return true
	case KindCreateReplica:
		// The copy is made once SnapshotGTID is known or the copy is
		// waiting for the reconnect (AdminReplaced).
		copyLeft := st.SnapshotGTID == "" && !st.AdminReplaced
		return len(st.WipeList) > 0 || st.RebuildOldMaster || st.WaitReason == WaitWipe || st.WaitReason == WaitClone || copyLeft
	case KindRemoveDatabases:
		return st.DropData
	case KindAddDatabases:
		return len(st.AddDrop) > 0 || st.WaitReason == WaitAddExisting
	}
	return false
}

// needsConfirm: a Retry or Approve of the job needs a password token typed
// for it: it drops data (dropsData), or it is a planned promote whose
// mysql.promote was not sent yet (spec 5.1, 5.2 row 1: it finishes the
// switch of the master, like its start). Past the point of no return, or
// once mysql.promote was sent, a promote's Ulangi never needs one (F13).
func needsConfirm(kind string, st jobState) bool {
	return dropsData(kind, st) || plannedNotSentState(kind, st)
}

// plannedNotSentState: a planned promote whose mysql.promote was not sent
// and that is not past the point of no return.
func plannedNotSentState(kind string, st jobState) bool {
	return kind == KindPromotePlanned && !st.PromoteSent && !st.PastPoint
}

// refuseRedGate judges in (Gate) for a Start function, a Retry or an
// Approve; callers hold startMu, after their own checks and before their
// first write. A red row refuses with a *GateError (its text names the red
// rows' labels only, G0), except one the backup tick passes (AckClears),
// which the caller's tick check refuses without the tick. An error of the
// gate itself (an unknown server or topology, a store failure) refuses
// too: nothing starts unjudged.
func (r *Runner) refuseRedGate(in GateInput) (GateResult, error) {
	res, err := r.Gate(in)
	if err != nil {
		r.log.Warn("action refused: the gate could not judge it", "action", in.Action, "master", in.MasterID,
			"target", in.TargetID, "err", err)
		return res, err
	}
	if red := res.Held(); len(red) > 0 {
		r.log.Info("action refused: a precondition row is red", "action", in.Action, "master", in.MasterID,
			"target", in.TargetID, "rows", (GateResult{Rows: red}).RedKeys())
		return res, &GateError{Rows: red}
	}
	return res, nil
}

// refuseRedJobGate is refuseRedGate for a Retry or Approve of j
// (JobGateInput); a job without a gate passes. The rebuild's approval was
// read by rebuildApprovalForJob before startMu, which refuses without it.
// A rebuild whose failed attempt is before its first step that destroys
// data on the old master (RebuildAsksBackupTick) also needs the backup
// tick its start needs, when the gate's backup row asks for it
// (ErrBackupAck); the tick counts only as part of a confirmed request
// (ack.Confirmed). Past that step nothing new is asked.
func (r *Runner) refuseRedJobGate(j store.Job, ack JobAck) error {
	in, ok := JobGateInput(j)
	if !ok {
		return nil
	}
	if in.Action == GateRebuildOldMaster {
		in.Approval = new(true)
	}
	res, err := r.refuseRedGate(in)
	if err != nil {
		return err
	}
	if in.Action == GateRebuildOldMaster && RebuildAsksBackupTick(j) && res.NeedsBackupAck() &&
		!(ack.BackupAck && ack.Confirmed) {
		r.log.Info("rebuild retry or approval refused: the backup tick is missing", "job", j.ID)
		return ErrBackupAck
	}
	return nil
}

// gateActionForJob is the gate action a Retry or Approve of a job of kind
// with st judges: the action that started it. A planned promote is judged
// again only while its mysql.promote was not sent (spec 5.2 row 1); past
// the point of no return, once sent, and for an emergency promote it is
// never judged again (K4), nor are the kinds without a gated start; ok is
// false for them.
func gateActionForJob(kind string, st jobState) (GateAction, bool) {
	switch kind {
	case KindPromotePlanned:
		if plannedNotSentState(kind, st) {
			return GatePromotePlanned, true
		}
	case KindCreateReplica:
		if st.RebuildOldMaster {
			return GateRebuildOldMaster, true
		}
		return GateCreateReplica, true
	case KindResyncReplica:
		return GateResync, true
	case KindAddDatabases:
		return GateAddDatabases, true
	case KindRemoveDatabases:
		return GateRemoveWithDrop, true
	}
	return "", false
}

// JobGateInput is the gate a Retry or Approve of j judges before it runs
// on: only for a job that needs a confirmation (needsConfirm) and whose
// kind has a gate (gateActionForJob); ok is false otherwise, and for a job
// whose params cannot be read (newRun fails it before any step). The
// master is the one the job copies from (its MasterServerID; for a rebuild
// the new master), the target the job's server; for a planned promote the
// master and its candidate. Approval is left nil: the caller that read
// root's approval fills it.
func JobGateInput(j store.Job) (GateInput, bool) {
	st, need, err := jobNeedsConfirm(j)
	if err != nil || !need {
		return GateInput{}, false
	}
	action, ok := gateActionForJob(j.Kind, st)
	if !ok {
		return GateInput{}, false
	}
	target := j.ServerID
	if action == GatePromotePlanned {
		target = st.CandidateServerID
	}
	return GateInput{Action: action, MasterID: st.MasterServerID, TargetID: target}, true
}

// jobNeedsConfirm is needsConfirm of j; a job whose params cannot be read
// needs one (fail closed), with the error.
func jobNeedsConfirm(j store.Job) (jobState, bool, error) {
	var st jobState
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil {
		return st, true, err
	}
	return st, needsConfirm(j.Kind, st), nil
}

// NeedsConfirm reports whether a Retry or Approve of the job needs a
// password token typed for it (needsConfirm): the web asks the gate
// before it consumes that token. A job that cannot be read, or whose
// params cannot be read, answers true with the error: Retry refuses such
// a job anyway (it cannot tell whether mysql.promote was sent).
func (r *Runner) NeedsConfirm(jobID string) (bool, error) {
	j, _, err := r.d.Store.GetJob(jobID)
	if err != nil {
		return true, err
	}
	_, need, err := jobNeedsConfirm(j)
	return need, err
}

// jobDropsData is dropsData of j; a job whose params cannot be read counts
// as dropping (fail closed), with the error.
func jobDropsData(j store.Job) (jobState, bool, error) {
	var st jobState
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil {
		return st, true, err
	}
	return st, dropsData(j.Kind, st), nil
}

// DropsData reports whether the job drops data (dropsData): its Approve and
// Retry need ack.Confirmed, and the web opens the dialog of its database
// list. A job whose params cannot be read answers true with the error.
func (r *Runner) DropsData(jobID string) (bool, error) {
	j, _, err := r.d.Store.GetJob(jobID)
	if err != nil {
		return true, err
	}
	_, drops, err := jobDropsData(j)
	return drops, err
}

// ErrAddExistingNames refuses the approval of WaitAddExisting unless the
// names typed are exactly the job's AddExisting.
var ErrAddExistingNames = errors.New("Nama database yang diketik tidak cocok dengan daftar; ketik nama setiap database persis")

var errWipeOnlyUnlisted = errors.New("database yang diakui hanya ada di replika tidak ada di daftar yang dibuang pekerjaan ini; " +
	"buka lagi dialog Ulangi dari halaman pekerjaan")

// confirmDrop checks ack for an Approve (retry false) or a Retry of j and,
// for a job that drops data, stores the new confirmation (ConfirmedAt and,
// on a Retry, the WipeOnly acknowledged again) before the caller launches
// it. connsClear is retryConnectionsClear's answer, for an Approve as for
// a Retry. Nothing is stored when it refuses. Callers hold startMu.
func (r *Runner) confirmDrop(j store.Job, ack JobAck, retry, connsClear bool) error {
	st, drops, err := jobDropsData(j)
	if !drops {
		return nil
	}
	if !ack.Confirmed {
		return ErrJobNeedsConfirm
	}
	if err != nil {
		// newRun cannot read it either and fails the job with the reason.
		return nil
	}
	if !retry && j.Kind == KindAddDatabases && st.WaitReason == WaitAddExisting && !sameTypedNames(ack.TypedDatabases, st.AddExisting) {
		return ErrAddExistingNames
	}
	now := r.now()
	if retry {
		last := st.ConfirmedAt
		if last.IsZero() {
			last = j.CreatedAt
		}
		if now.Sub(last) > confirmMaxAge {
			return ErrConfirmStale
		}
		only := slices.Clone(ack.WipeOnly)
		slices.Sort(only)
		only = slices.Compact(only)
		for _, d := range only {
			if !slices.Contains(st.WipeList, d) {
				return errWipeOnlyUnlisted
			}
		}
		st.WipeOnly = only
	}
	// The rebuild of an old master drops what its applications still
	// write: an Approve, like a Retry and the job's start, needs its
	// connections read again and clear, or acknowledged (SP-1).
	// Once the copy is done and only reconnecting MySQL is left, an Approve
	// drops nothing and the page asks no acknowledgement.
	reconnectOnly := !retry && st.WaitReason == WaitReconnect && st.AdminReplaced
	if j.Kind == KindCreateReplica && st.RebuildOldMaster && !reconnectOnly && !ack.AcceptConnections && !connsClear {
		return ErrConnectionsRemain
	}
	if err := r.launchRefused(j.ID); err != nil {
		return err
	}
	st.ConfirmedAt = now
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return r.d.Store.SetJobParams(j.ID, string(b))
}

// sameTypedNames reports whether typed, each name trimmed of spaces, is
// exactly the set want (compared with case).
func sameTypedNames(typed, want []string) bool {
	got := make([]string, 0, len(typed))
	for _, d := range typed {
		got = append(got, strings.TrimSpace(d))
	}
	slices.Sort(got)
	got = slices.Compact(got)
	w := slices.Clone(want)
	slices.Sort(w)
	return len(w) > 0 && slices.Equal(got, w)
}

// retryConnectionsClear reads the connections of the old master a
// confirmed Retry or Approve of its rebuild would throw away, before
// startMu (an agent call), as StartCreateReplica does. It is true when no
// reading is needed (another job, an unconfirmed action, connections
// acknowledged). The acknowledgement stored when the job started never
// counts.
func (r *Runner) retryConnectionsClear(jobID string, ack JobAck) bool {
	if !ack.Confirmed || ack.AcceptConnections {
		return true
	}
	j, _, err := r.d.Store.GetJob(jobID)
	if err != nil || j.Kind != KindCreateReplica {
		return true
	}
	switch j.Status {
	case store.JobFailed, store.JobPartial, store.JobWaiting:
	default:
		return true
	}
	var st jobState
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil || !st.RebuildOldMaster {
		return true
	}
	ctx, cancel := context.WithTimeout(r.base, callTimeout)
	defer cancel()
	clear, total, err := r.oldMasterConnectionsClear(ctx, j.ServerID)
	if err != nil {
		r.log.Warn("old master connections not readable; retry of the rebuild needs the acknowledgement",
			"job", jobID, "server_id", j.ServerID, "err", logErr(err))
	}
	if err != nil || !clear {
		r.log.Info("rebuild retry: connections remain or are unknown", "job", jobID, "connections", total)
		return false
	}
	return true
}

// launchRefused is what launch would refuse act with now, checked before
// a confirmation is stored for it.
func (r *Runner) launchRefused(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return errClosed
	}
	if lj := r.live[id]; lj != nil && lj.pending != nil {
		if lj.pending.kind == actCancel {
			return errCanceling
		}
		return errBusy
	}
	return nil
}

// Approve lets a job waiting for the user continue: the waiting step runs
// again with the approval. A superseded job (see supersededBy) is refused,
// and so is a job that drops data without ack.Confirmed; a confirmed
// approval of one is stored (ConfirmedAt) before the job runs on.
// An approval given to another request than the job waits for now (ack.Shown)
// is refused with ErrApprovalStale.
// ack.WipeOnly is not used by an approval. The rebuild of an old master
// reads its connections again, as a Retry does (ErrConnectionsRemain
// without ack.AcceptConnections). The approval of an add_databases
// waiting for WaitAddExisting also needs ack.TypedDatabases to be exactly
// its AddExisting (ErrAddExistingNames). A waiting load (create_replica,
// resync_replica, add_databases) is refused with T15b while a planned
// promote's lock record stands, as its Ulangi is.
func (r *Runner) Approve(jobID string, ack JobAck) error {
	done, err := r.queueApproval(jobID, ack)
	if err != nil {
		return err
	}
	return r.awaitApproval(jobID, done)
}

// queueApproval is Approve's checks under startMu; it hands the approval to
// the job's goroutine and returns where that answers.
func (r *Runner) queueApproval(jobID string, ack JobAck) (<-chan error, error) {
	connsClear := r.retryConnectionsClear(jobID, ack)
	seen := ack.Approval
	if seen == nil {
		seen = new(ApprovalSeen)
	}
	if err := r.rebuildApprovalForJob(jobID, seen); err != nil {
		return nil, err
	}
	r.startMu.Lock()
	defer r.startMu.Unlock()
	j, steps, err := r.d.Store.GetJob(jobID)
	if err != nil {
		return nil, err
	}
	// A promote never waits for an approval; Setujui is no way around the
	// checks of its Ulangi.
	if j.Status != store.JobWaiting || isPromote(j.Kind) {
		return nil, errNotWaiting
	}
	// The form may have shown an earlier request of this job (another
	// step, or a list that has grown since).
	if ack.Shown != ApprovalFingerprint(j, steps) {
		return nil, ErrApprovalStale
	}
	// Approving a waiting load drops and loads on the replica as a new
	// one would (review C1): refused with T15b while a promote lock may
	// stand, before anything is sent; the job keeps waiting.
	if err := r.refuseRetryWhileLockMayStand(j); err != nil {
		return nil, err
	}
	if err := r.refuseSuperseded(j); err != nil {
		return nil, err
	}
	if err := r.refuseCutWipeList(j); err != nil {
		return nil, err
	}
	if err := r.refuseRedJobGate(j, ack); err != nil {
		return nil, err
	}
	if err := r.confirmDrop(j, ack, false, connsClear); err != nil {
		return nil, err
	}
	if err := r.storeApprovalID(jobID, approvalIDOf(*seen)); err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	if err := r.launch(jobID, action{kind: actApprove, step: j.CurrentStep, shown: ack.Shown, done: done}); err != nil {
		return nil, err
	}
	return done, nil
}

// errWipeListCut refuses the approval of a leftover list nobody could see
// whole.
var errWipeListCut = errors.New("daftar database yang akan dihapus terlalu panjang dan dipotong di halaman ini; " +
	"batalkan pekerjaan ini lalu mulai lagi agar daftar lengkapnya ditampilkan")

// refuseCutWipeList refuses the approval of a WaitWipe wait stored without
// its whole list (WaitList, an older panel) whose step message was cut:
// the list shown is not the list dropped (SP-5).
func (r *Runner) refuseCutWipeList(j store.Job) error {
	var st jobState
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil || st.WaitReason != WaitWipe || len(st.WaitList) > 0 {
		return nil
	}
	_, steps, err := r.d.Store.GetJob(j.ID)
	if err != nil {
		return err
	}
	if j.CurrentStep < len(steps) && strings.HasSuffix(steps[j.CurrentStep].Message, "(dipotong)") {
		return errWipeListCut
	}
	return nil
}

// Retry runs a failed job again from the step that failed, with the same
// params; a waiting job re-checks its waiting step. A superseded job (see
// supersededBy) is refused. A job that drops data also needs ack.Confirmed
// and a last confirmation (ConfirmedAt, else its creation) at most
// confirmMaxAge old; ack.WipeOnly replaces the acknowledged replica-only
// databases, and the rebuild of an old master reads its connections again
// (ErrConnectionsRemain without ack.AcceptConnections). The new
// confirmation is stored before the job runs. A planned promote job whose
// mysql.promote was not sent is refused with T12b while its lock record
// stands, before anything is sent ("Buka kunci promote" lifts it); after
// that it needs what its start needs (confirmPlannedRetry, spec 5.2 row
// 1) and runs from the earlier of its failed step and "Kunci master"
// (K15). Past the point of no return, or once mysql.promote was sent, a
// promote's Retry needs nothing more: no gate, no token (F13). Once sent
// and not past the point, the candidate's evidence is read before startMu
// (promoteSentVerdict) and applied under it (settleSentRetry): writable
// goes on past the point; proven over fails the job (T13, T13b; a
// planned one's lock lifted after startMu); otherwise T14 or T14b
// refuses and nothing changes.
func (r *Runner) Retry(jobID string, ack JobAck) error { return r.retry(jobID, ack, nil) }

// retry is Retry; chosen is set by ContinueSent: the operator's "Teruskan
// promote" of the sent promote's box, which sends without asking again
// (and refuses, changing nothing, when the job or the box is not as the
// dialog showed).
func (r *Runner) retry(jobID string, ack JobAck, chosen *sentChoice) error {
	connsClear := r.retryConnectionsClear(jobID, ack)
	seen := ack.Approval
	if seen == nil {
		seen = new(ApprovalSeen)
	}
	if err := r.rebuildApprovalForJob(jobID, seen); err != nil {
		return err
	}
	// Agent reads, before startMu; judged under it.
	claimed := false
	if cj, _, err := r.d.Store.GetJob(jobID); err == nil {
		claimed = r.lockClaimed(r.base, cj, r.LockRecords)
	}
	view, viewed, viewErr := r.plannedRetryView(jobID, claimed)
	sent, err := r.sentRetryVerdict(jobID)
	if err != nil {
		return err
	}
	// A planned promotion proven over lifts its lock after startMu is
	// released (defers run last in, first out).
	var undo func()
	defer func() {
		if undo != nil {
			undo()
		}
	}()
	r.startMu.Lock()
	defer r.startMu.Unlock()
	j, steps, err := r.d.Store.GetJob(jobID)
	if err != nil {
		return err
	}
	switch j.Status {
	case store.JobFailed, store.JobPartial, store.JobWaiting:
		// An Ulangi never runs as a "Teruskan promote" attempt: the flag a
		// continue attempt left on a job that did not send mysql.promote is
		// cleared before anything else is read from the job.
		if j, err = r.clearContinueFlag(j); err != nil {
			return err
		}
		if j, err = r.clearChosenFlag(j, chosen != nil); err != nil {
			return err
		}
		if j.Kind == KindTightenTLS {
			return errors.New(textTightenGone)
		}
		if err := r.refuseRetryWhileUnlocking(j); err != nil {
			return err
		}
		if err := r.refuseQuarantinedTLS(j); err != nil {
			return err
		}
		// Busy first: T15b names a button a running job does not offer.
		if other, busy, err := r.d.Store.ActiveJobForServer(j.ServerID); err != nil {
			return err
		} else if busy && other.ID != jobID {
			return errors.New("server ini sudah menjalankan pekerjaan lain")
		}
		if err := r.refuseRetryWhileLockMayStand(j); err != nil {
			return err
		}
		if err := r.refuseSuperseded(j); err != nil {
			return err
		}
		if promoteRetryRefused(j) {
			return ErrPromoteRetryBeforePoint
		}
		// Sent, not past the point of no return (spec 5.2 row 5): the
		// candidate's evidence, read before startMu, decides; never
		// refused by a lock record.
		if st, ok := sentNotPast(j); ok && isPromote(j.Kind) {
			if j, undo, err = r.settleSentRetry(j, st, sent, chosen); err != nil {
				return err
			}
		} else if chosen != nil {
			// "Teruskan promote" of a box: the job is not a sent promote
			// any more.
			return &PromoteSentError{Code: PromoteSentBoxChanged, Master: r.nameOf(sentMaster(j, jobState{}))}
		}
		// Before anything is sent (the checks above only read the
		// store): a relock would move the window of a lock that may
		// still stand.
		if err := r.refusePlannedRetryWhileLockStands(j, claimed); err != nil {
			return err
		}
		// The settle may have stored LockUnlocked on this very job: what
		// follows writes its params from the job read again (M-4).
		if j, steps, err = r.d.Store.GetJob(jobID); err != nil {
			return err
		}
		from := j.CurrentStep
		if j.Kind == KindRepairLink {
			// Every step may run again, and only from the start is the
			// replica's address read again.
			from = 0
		}
		if st, planned := plannedNotSent(j); planned {
			if err := r.confirmPlannedRetry(j, st, plannedView{view, viewed, viewErr, claimed}, ack); err != nil {
				return err
			}
			from = plannedRetryFrom(j.CurrentStep, steps)
		} else if err := r.refuseRedJobGate(j, ack); err != nil {
			return err
		}
		if err := r.confirmDrop(j, ack, true, connsClear); err != nil {
			return err
		}
		if err := r.storeApprovalID(jobID, approvalIDOf(*seen)); err != nil {
			return err
		}
		// A failed (or partial) job is reopened before startMu is
		// released, so a new job for its server is refused from now on,
		// not only once the goroutine runs.
		reopened := j.Status == store.JobFailed || j.Status == store.JobPartial
		if reopened {
			if err := r.d.Store.ReopenJob(jobID, r.now()); err != nil {
				return err
			}
			if from != j.CurrentStep {
				if err := r.d.Store.UpdateJob(jobID, store.JobRunning, from, "", r.now()); err != nil {
					if uerr := r.d.Store.UpdateJob(jobID, j.Status, j.CurrentStep, j.Error, r.now()); uerr != nil {
						r.log.Warn("re-fail unmoved retry", "job", jobID, "err", uerr)
					}
					return err
				}
			}
			if r.afterReopen != nil {
				r.afterReopen(jobID)
			}
		}
		if err := r.launch(jobID, action{kind: actRetry, step: from}); err != nil {
			// A Cancel that came after the reopen is queued and cancels
			// the reopened job; failing it again would undo that (M2).
			if reopened && !errors.Is(err, errCanceling) {
				// No goroutine will run it: fail it again, as it was.
				if uerr := r.d.Store.UpdateJob(jobID, j.Status, j.CurrentStep, j.Error, r.now()); uerr != nil {
					r.log.Warn("re-fail unlaunched retry", "job", jobID, "err", uerr)
				}
			}
			return err
		}
		return nil
	case store.JobSucceeded, store.JobCanceled:
		return store.ErrJobFinished
	}
	return errors.New("pekerjaan masih berjalan")
}

// Superseded is why the job may no longer be approved or retried, in
// Indonesian; "" when it may. The job page hides those buttons then.
func (r *Runner) Superseded(jobID string) string {
	j, _, err := r.d.Store.GetJob(jobID)
	if err != nil {
		return ""
	}
	reason, err := r.supersededBy(j)
	if err != nil {
		r.log.Warn("superseded check", "job", jobID, "err", err)
		return ""
	}
	return reason
}

func (r *Runner) refuseSuperseded(j store.Job) error {
	reason, err := r.supersededBy(j)
	if err != nil {
		return err
	}
	if reason != "" {
		// No new promote would start either: say what is true.
		if text := r.DetachedPromoteText(j.ID); text != "" {
			return errors.New(text)
		}
		return SupersededRefusal(reason)
	}
	return nil
}

// SupersededRefusal is the refusal of a job superseded for reason (what
// Superseded answers): Approve and Retry return it, and the web refuses
// with it before it judges the job's gate.
func SupersededRefusal(reason string) error {
	return errors.New("pekerjaan ini sudah tidak berlaku: " + reason + "; mulai pekerjaan baru bila perlu")
}

// supersededBy says why j, an unfinished or failed job, must not run again:
// its server has a newer job, or what the job set up has changed since (a
// replica row replaced, re-created elsewhere or ready, a role changed, the
// replica's databases changed). Running it again would apply its old
// params over that (SEC-31).
//
// A rebuild of an old master its agent has not ended the quarantine of
// needs the role quarantined, any other job of a replica the role replica
// (spec 5.1). Periksa and Amankan data tertinggal, which only read the old
// master, are no newer job for an unsettled rebuild (unsettledRebuild),
// whether it failed, runs or waits: both are refused while the rebuild
// runs or waits (refuseBusy), so such a job ran while it was failed.
//
// A promote job's server is the old master, on which checks, rebuilds,
// "Siapkan master" and TLS jobs run while the promotion is partial: only a
// newer promote job of the same topology supersedes it (on any server),
// then promoteSupersededBy judges a newer promotion and a changed
// topology. Holding back its Ulangi for another kind would leave the
// promotion half done, refusing every later promote of the topology.
func (r *Runner) supersededBy(j store.Job) (string, error) {
	var st jobState
	stErr := json.Unmarshal([]byte(j.ParamsJSON), &st)
	unsettled := false
	if stErr == nil {
		var err error
		if unsettled, err = r.unsettledRebuild(j, st); err != nil {
			return "", err
		}
	}
	var newer bool
	var err error
	switch {
	case isPromote(j.Kind):
		newer, err = r.d.Store.NewerJobOfKindsInTopology(j.ID, j.TopologyID, KindPromotePlanned, KindPromoteEmergency)
		if err != nil {
			return "", err
		} else if newer {
			return "topologi ini sudah punya promote yang lebih baru", nil
		}
	case unsettled:
		newer, err = r.d.Store.NewerJobExistsExcept(j.ID, j.ServerID, KindLeftover, KindSalvage)
	default:
		newer, err = r.d.Store.NewerJobExists(j.ID, j.ServerID)
	}
	if err != nil {
		return "", err
	} else if newer {
		return "server ini sudah punya pekerjaan yang lebih baru", nil
	}
	srv, err := r.d.Store.GetServer(j.ServerID)
	if errors.Is(err, store.ErrNotFound) {
		return "server ini sudah dihapus", nil
	}
	if err != nil {
		return "", err
	}
	switch {
	case isPromote(j.Kind):
		return r.promoteSupersededBy(j)
	case j.Kind == KindRepairLink:
		return r.repairSupersededBy(j, st, stErr)
	case j.Kind == KindPrepareMaster:
		if srv.Role == store.RoleReplica {
			return "server ini sekarang menjadi replika", nil
		}
	case seedsReplica(j.Kind) || changesDatabases(j.Kind):
		rep, err := r.d.Store.GetReplicaByServer(j.ServerID)
		if errors.Is(err, store.ErrNotFound) {
			return "server ini tidak lagi terdaftar sebagai replika", nil
		}
		if err != nil {
			return "", err
		}
		if rep.TopologyID != j.TopologyID {
			return "server ini sekarang replika dari master lain", nil
		}
		role := store.RoleReplica
		if stErr == nil && j.Kind == KindCreateReplica && st.RebuildOldMaster && !st.QuarantineEnded {
			role = store.RoleQuarantined
		}
		if srv.Role != role {
			return "peran server ini sudah berubah", nil
		}
		// A job keeps the master it was made for: after a promotion it
		// would check against the old master and copy from the new one
		// (SP-4).
		if stErr != nil {
			return "", stErr
		}
		topo, err := r.d.Store.GetTopology(rep.TopologyID)
		if err != nil {
			return "", err
		}
		if topo.MasterServerID != st.MasterServerID {
			return "master topologi ini sudah berganti sejak pekerjaan ini dibuat", nil
		}
		if seedsReplica(j.Kind) {
			running := store.ReplicaCreating
			if j.Kind == KindResyncReplica {
				running = store.ReplicaResyncing
			}
			if rep.State != store.ReplicaFailed && rep.State != running {
				return "replika di server ini sudah " + replicaStateText(rep.State), nil
			}
			break
		}
		if !slices.Equal(rep.Databases, st.Databases) {
			return "database yang diikuti replika sudah berubah sejak pekerjaan ini dibuat", nil
		}
	}
	return "", nil
}

// unsettledRebuild reports whether j is a rebuild of an old master whose
// agent has not ended the quarantine yet: a create_replica job with
// RebuildOldMaster and without QuarantineEnded (st is its params), whose
// server is still the old master of the job's topology. The state of the
// server's replica row does not matter: the job may have failed, or run
// or wait again after a Retry.
func (r *Runner) unsettledRebuild(j store.Job, st jobState) (bool, error) {
	if j.Kind != KindCreateReplica || !st.RebuildOldMaster || st.QuarantineEnded {
		return false, nil
	}
	topo, err := r.d.Store.GetTopologyByOldMaster(j.ServerID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return topo.ID == j.TopologyID, nil
}

// Cancel stops a job that has not finished: the agent job it waits for, if
// any, is canceled too.
func (r *Runner) Cancel(jobID string) error {
	j, _, err := r.d.Store.GetJob(jobID)
	if err != nil {
		return err
	}
	switch j.Status {
	case store.JobSucceeded, store.JobFailed, store.JobPartial, store.JobCanceled:
		return store.ErrJobFinished
	}
	if isPromote(j.Kind) {
		var st jobState
		if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err == nil && (st.PastPoint || st.PromoteSent) {
			return errors.New("promote sudah dikirim ke kandidat dan tidak bisa dibatalkan; tunggu sampai selesai")
		}
	}
	if r.cancelChecked != nil {
		r.cancelChecked(jobID)
	}
	return r.launch(jobID, action{kind: actCancel})
}

// Resume runs once at startup, before any job goroutine: a job still
// running (or queued) in the store was cut off by the previous stop and is
// failed at its step (Retry continues it); a waiting job keeps waiting. It
// holds startMu while it fails them, so a Retry or a new job waits for it,
// and fails a job's replica row before the job itself: no Retry ever sees
// a failed job whose row still reads creating. Then it brings the rows an
// earlier panel left to the old-master rule (normalizeFailedRebuilds),
// those it has just failed and those of waiting jobs included. It then
// starts the pending-quarantine round (quarantineRetryLoop), which keeps
// no state across a restart: it reads the store.
func (r *Runner) Resume(ctx context.Context) {
	var tighten []store.Job
	func() {
		r.startMu.Lock()
		defer r.startMu.Unlock()
		tighten = r.resumeJobs(ctx)
		if err := r.normalizeFailedRebuilds(); err != nil {
			r.log.Error("normalize failed rebuilds", "err", err)
		}
	}()
	r.startQuarantineRetry()
	// Outside startMu: these call agents.
	//
	// A tighten_tls job of an older panel may have left a replica stopped and
	// marked paused (TightenPaused). Replication is started again when the
	// agent is online; the mark is cleared either way, so the replica's own
	// health reports raise replica_stopped and its page offers Start replika
	// instead of reading "Dihentikan" (stopped by the panel).
	for _, j := range tighten {
		if ctx.Err() != nil {
			return
		}
		var st jobState
		if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil {
			r.log.Warn("job params unreadable", "job", j.ID, "err", err)
			continue
		}
		id := st.TightenPaused
		if id == 0 {
			continue
		}
		jr := &jobRun{r: r, job: j, st: st, idx: j.CurrentStep}
		if r.d.Hub.IsOnline(id) {
			sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cancelTimeout)
			var rs proto.ReplicaStatus
			if err := jr.hubCall(sctx, id, "mysql.startReplica", r.startReplicaParams(sctx, id), &rs); err != nil {
				r.log.Warn("start replica left stopped by an older job", "job", j.ID, "server_id", id, "err", logErr(err))
			} else {
				jr.logHoldReleased(rs)
			}
			cancel()
		}
		if err := r.d.Store.SetReplicaPaused(id, false); err != nil {
			r.log.Warn("clear paused of an older job", "job", j.ID, "server_id", id, "err", err)
			continue
		}
		r.replicaChanged(id)
	}
}

// resumeJobs fails the jobs a stop cut off and returns the tighten_tls jobs
// among them. Callers hold startMu.
func (r *Runner) resumeJobs(ctx context.Context) []store.Job {
	jobs, err := r.d.Store.RunningJobs()
	if err != nil {
		r.log.Error("list running jobs", "err", err)
		return nil
	}
	all, err := r.d.Store.ListJobs(0)
	if err != nil {
		r.log.Error("list jobs", "err", err)
		return nil
	}
	for _, j := range all {
		if j.Status == store.JobQueued {
			jobs = append(jobs, j)
		}
	}
	var tighten []store.Job
	for _, j := range jobs {
		if ctx.Err() != nil {
			return tighten
		}
		r.mu.Lock()
		_, live := r.live[j.ID]
		r.mu.Unlock()
		if live || (j.Status != store.JobRunning && j.Status != store.JobQueued) {
			continue
		}
		now := r.now()
		owed := r.oweApprovalEnd(j)
		r.dropStoredJobAccount(j)
		if err := r.d.Store.SetStep(j.ID, j.CurrentStep, store.StepFailed, resumeError, now); err != nil {
			r.log.Warn("fail step on resume", "job", j.ID, "err", err)
		}
		// The replica row before the job's status.
		state, lastErr := store.ReplicaFailed, resumeError
		if changesDatabases(j.Kind) {
			state, lastErr = store.ReplicaAttention, failedAt(j.Kind, j.CurrentStep, resumeError)
		}
		if seedsReplica(j.Kind) || changesDatabases(j.Kind) {
			if err := r.d.Store.SetReplicaState(j.ServerID, state, lastErr); err != nil &&
				!errors.Is(err, store.ErrNotFound) {
				r.log.Warn("replica state on resume", "job", j.ID, "err", err)
			}
			r.replicaChanged(j.ServerID)
		}
		status := store.JobFailed
		if isPromote(j.Kind) {
			status = r.resumePromote(j)
		}
		if err := r.d.Store.UpdateJob(j.ID, status, j.CurrentStep, resumeError, now); err != nil &&
			!errors.Is(err, store.ErrJobFinished) {
			r.log.Warn("fail job on resume", "job", j.ID, "err", err)
		}
		if isPromote(j.Kind) {
			r.watchPromote(j.ID)
		}
		if _, err := r.d.Store.AppendJobLog(j.ID, "error", resumeError, now); err != nil {
			r.log.Warn("job log", "job", j.ID, "err", err)
		}
		if owed {
			r.jobLogLine(j.ID, "warn", fmt.Sprintf(approvalRestartedText, r.nameOf(j.ServerID)))
		}
		r.jobFailed(j.ServerID, j.ID, j.Kind, r.stepName(j.ID, j.CurrentStep), resumeError)
		if j.Kind == KindTightenTLS {
			tighten = append(tighten, j)
		}
		r.log.Info("job failed by restart", "job", j.ID, "kind", j.Kind, "step", j.CurrentStep)
	}
	return tighten
}

// normalizeFailedRebuilds brings the old masters an earlier panel left
// with a rebuild's row (role replica, a replica row in any state, still
// the old master of that row's topology) to the old-master rule (spec 5.1,
// 5.9): when the newest create_replica job of the server is a rebuild
// whose agent ended the quarantine (QuarantineEnded), the marker goes and
// it stays an ordinary failed replica; otherwise, a missing or unreadable
// job included, its role becomes quarantined again. Any other server is
// left alone, and a second run changes nothing. An error on one server
// does not stop the others; they are all returned.
func (r *Runner) normalizeFailedRebuilds() error {
	servers, err := r.d.Store.ListServers()
	if err != nil {
		return err
	}
	var errs []error
	for _, srv := range servers {
		if err := r.normalizeFailedRebuild(srv); err != nil {
			errs = append(errs, fmt.Errorf("server %d: %w", srv.ID, err))
		}
	}
	return errors.Join(errs...)
}

func (r *Runner) normalizeFailedRebuild(srv store.Server) error {
	if srv.Role != store.RoleReplica {
		return nil
	}
	// A row in any state: after Resume the only creating rows left belong
	// to waiting jobs, and no current state has the role replica with the
	// marker, so such a row is always one an earlier panel left.
	rep, err := r.d.Store.GetReplicaByServer(srv.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	topo, err := r.d.Store.GetTopologyByOldMaster(srv.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil || topo.ID != rep.TopologyID {
		return err
	}
	settled, err := r.latestRebuildSettled(srv.ID)
	if err != nil {
		return err
	}
	if settled {
		if err := r.d.Store.ClearOldMaster(srv.ID); err != nil {
			return err
		}
		r.log.Info("failed rebuild from an earlier panel: quarantine had ended, old-master marker cleared", "server_id", srv.ID)
	} else {
		if err := r.d.Store.SetServerRole(srv.ID, store.RoleQuarantined); err != nil {
			return err
		}
		r.log.Info("failed rebuild from an earlier panel: quarantined again", "server_id", srv.ID)
	}
	r.replicaChanged(srv.ID)
	return nil
}

// latestRebuildSettled reports whether the newest create_replica job of
// serverID is a rebuild whose agent ended the quarantine. No such job, or
// params that cannot be read, count as not ended.
func (r *Runner) latestRebuildSettled(serverID int64) (bool, error) {
	jobs, err := r.d.Store.ListJobsForServer(serverID, 0)
	if err != nil {
		return false, err
	}
	for _, j := range jobs {
		if j.Kind != KindCreateReplica {
			continue
		}
		var st jobState
		if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil {
			return false, nil
		}
		return st.RebuildOldMaster && st.QuarantineEnded, nil
	}
	return false, nil
}

// stepName is the title of step idx of the stored job; "" when unknown.
func (r *Runner) stepName(jobID string, idx int) string {
	_, steps, err := r.d.Store.GetJob(jobID)
	if err != nil || idx < 0 || idx >= len(steps) {
		return ""
	}
	return steps[idx].Name
}

// HandleEvent receives agent job events (job.progress, job.log, job.done)
// from Hub.OnEvent and queues them for the job waiting on that agent job.
// It runs on the agent connection's goroutine and never blocks.
func (r *Runner) HandleEvent(serverID int64, ev proto.Event) {
	switch ev.Type {
	case proto.EventJobProgress, proto.EventJobLog, proto.EventJobDone:
	default:
		r.log.Debug("agent event ignored", "server_id", serverID, "type", ev.Type)
		return
	}
	r.mu.Lock()
	var target *liveJob
	for _, lj := range r.live {
		if lj.watching && lj.watchServer == serverID && (lj.watchJob == "" || lj.watchJob == ev.JobID) {
			target = lj
			break
		}
	}
	r.mu.Unlock()
	if target == nil {
		r.log.Debug("event for no running job", "server_id", serverID, "type", ev.Type, "agent_job", ev.JobID)
		return
	}
	target.push(ev)
}

// cancelJob ends a job the user canceled.
func (r *Runner) cancelJob(lj *liveJob, j store.Job, rows []store.JobStep) {
	switch j.Status {
	case store.JobSucceeded, store.JobFailed, store.JobPartial, store.JobCanceled:
		return
	}
	var st jobState
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil {
		r.log.Warn("job params unreadable", "job", j.ID, "err", err)
	}
	if isPromote(j.Kind) && (st.PromoteSent || st.PastPoint) {
		// Cancel read the job not sent, but its goroutine stored "sent"
		// (and may have sent mysql.promote) before the cancel reached it:
		// this read, made once the goroutine stopped, is the job's final
		// state. A sent promote is never canceled (spec 5.2 row 3).
		r.endSentPromoteOnCancel(lj, j, rows, st)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), cancelTimeout)
	defer cancel()
	if st.AgentJobID != "" {
		if err := r.d.Hub.Call(ctx, st.AgentServerID, "job.cancel", proto.JobIDParams{JobID: st.AgentJobID}, nil); err != nil {
			r.log.Warn("cancel agent job", "job", j.ID, "agent_job", st.AgentJobID, "err", logErr(err))
		}
	}
	jr := &jobRun{r: r, lj: lj, job: j, st: st, idx: j.CurrentStep, connect: connectIndex(rows), ending: true}
	// A dump account an interrupted step left on the master goes too.
	jr.dropDumpAccount(ctx)
	r.dropJobAccount(j.TopologyID, st)
	const msg = "dibatalkan oleh pengguna"
	switch {
	case j.Kind == KindCreateReplica:
		jr.stopReplicaAfter(ctx)
		if err := r.d.Store.RemoveReplica(j.ServerID); err != nil && !errors.Is(err, store.ErrNotFound) {
			r.log.Warn("remove replica on cancel", "job", j.ID, "err", err)
		}
		// An account the connect step made active now has no replica: the
		// next pass drops it once the server shows no channel.
		r.scheduleAccountPass(j.TopologyID, r.now().Add(cancelAccountPass))
		// A canceled rebuild of an old master leaves it quarantined, pin
		// included (RemoveReplica keeps the role, releaseRole below is
		// skipped for it), unless its agent already ended the quarantine
		// (G-1): then it is canceled as any Buat replika.
		oldMaster := st.RebuildOldMaster && !st.QuarantineEnded
		// Otherwise the target is unassigned again: it must not keep
		// following the master, and its agent should not stay pinned as a
		// replica. Once the connect step ran, replication (stopped above)
		// is reset first, since the agent refuses releaseRole while it is
		// configured. All best effort.
		if jr.connect >= 0 && j.CurrentStep >= jr.connect {
			if err := jr.hubCall(ctx, j.ServerID, "mysql.resetReplica", nil, nil); err != nil {
				r.log.Warn("reset replication on cancel", "job", j.ID, "server_id", j.ServerID, "err", logErr(err))
			}
		}
		if oldMaster {
			break
		}
		if err := jr.hubCall(ctx, j.ServerID, "mysql.releaseRole", nil, nil); err != nil {
			r.log.Warn("release role on cancel", "job", j.ID, "server_id", j.ServerID, "err", logErr(err))
		}
	case j.Kind == KindResyncReplica:
		// The server stays a replica of its master, failed: Resync ulang
		// again, or Lepas replika.
		jr.stopReplicaAfter(ctx)
		jr.setReplicaState(store.ReplicaFailed, msg)
	case changesDatabases(j.Kind):
		// Replication is left as the canceled step left it; the next
		// add job restores the filter and starts it.
		jr.setReplicaState(store.ReplicaAttention, "dibatalkan saat "+stepTitle(j.Kind, j.CurrentStep))
	case isPromote(j.Kind):
		// Cancel refuses a promotion past its point of no return.
		jr.promoteUndo(ctx)
	}
	// A canceled rebuild of an old master: root's approval ends with it
	// (R-203), with a time limit of its own.
	jr.endApprovalAfter(context.Background(), st, true)
	jr.setStep(store.StepFailed, msg)
	// The end line before the state, as run ends a job.
	jr.logf("warn", "Pekerjaan dibatalkan.")
	end := store.JobCanceled
	if jr.undoClaimed {
		// The lock was claimed and stands: the job page shows P403 and
		// Ulangi, which a canceled job does not offer.
		end = store.JobFailed
	}
	if jr.setJob(end, msg) {
		r.auditRepair(auditRepairFailed, j, msg)
		r.jobEnded(j.ServerID, j.ID)
	}
}

// textCancelAfterSend is P44 (not in the spec): the step's and the job's
// error, and a job log line, when a Cancel came too late: mysql.promote
// was already stored sent (it may not have left the panel: "mencatat").
const textCancelAfterSend = "Pembatalan diminta sesudah panel mencatat perintah promote terkirim; promote tidak dibatalkan dari panel."

// endSentPromoteOnCancel ends a promote job whose Cancel lost the race with
// its send as a failed step ends it (fail, promoteFailed): the candidate's
// evidence decides, past the point of no return or not sent (failed, the
// lock lifted) or not yet known (partial, the lock kept). The candidate's
// agent job is not canceled: Cancel never stops a sent promote.
func (r *Runner) endSentPromoteOnCancel(lj *liveJob, j store.Job, rows []store.JobStep, st jobState) {
	jr := &jobRun{r: r, lj: lj, job: j, st: st, idx: j.CurrentStep, connect: connectIndex(rows), ending: true}
	r.log.Warn("cancel came after the promote was sent; ended as a failed step", "job", j.ID, "step", j.CurrentStep)
	jr.setStep(store.StepFailed, textCancelAfterSend)
	jr.logf("warn", "%s", panelText(textCancelAfterSend))
	r.dropJobAccount(j.TopologyID, st)
	status := jr.promoteFailed()
	// The text promoteFailed chose (P172, P186, P159) is the job's error; the
	// step and the log keep the line that says the cancel came late.
	msg := textCancelAfterSend
	if jr.failText != "" {
		msg = jr.failText
	}
	if jr.setJob(status, msg) {
		step := ""
		if j.CurrentStep >= 0 && j.CurrentStep < len(rows) {
			step = rows[j.CurrentStep].Name
		}
		r.jobFailed(j.ServerID, j.ID, j.Kind, step, msg)
	}
}

// jobState is a job's params and what it learned, kept in ParamsJSON.
type jobState struct {
	// create_replica input.
	MasterServerID int64    `json:"master_server_id,omitempty"`
	Databases      []string `json:"databases,omitempty"` // empty = all
	ForceDump      bool     `json:"force_dump,omitempty"`
	ConfirmWipe    bool     `json:"confirm_wipe,omitempty"` // the form's; pre-approves the CLONE wait only
	// RebuildOldMaster: create_replica of a quarantined old master.
	RebuildOldMaster bool `json:"rebuild_old_master,omitempty"`
	// QuarantineEnded: the old master's agent answered
	// mysql.configureReplication OK in this rebuild, so it ended its
	// quarantine (G-1). From then on the server is no longer the
	// topology's old master: a failure leaves an ordinary failed replica,
	// and a cancel releases it like any Buat replika. A panel stop between
	// the answer and the save leaves it unset (the safe side); a Retry of
	// the connect step sets it.
	QuarantineEnded bool `json:"quarantine_ended,omitempty"`
	// ApprovalID: the id of root's approval (RebuildApprovalResult.ApprovalID)
	// the attempt that started last began under; the end request names it,
	// so an approval root gave later is not ended. Empty when the agent
	// named none.
	ApprovalID string `json:"approval_id,omitempty"`
	// ApprovalEndDebt: the end of that approval is still owed to the
	// agent (a restart cut the attempt off, or the agent did not answer
	// "ended"). It is paid when the agent connects, on "Ulangi" and on a
	// new rebuild of the server, and until then neither sends a
	// protected command (payApprovalDebt).
	ApprovalEndDebt bool `json:"approval_end_debt,omitempty"`
	// RebuildPromotionID: the promotion whose old master this rebuild
	// rebuilds, recorded at its start (H-4); RebuildCopyState matches the
	// job to the promotion by it. Jobs stored before it have 0.
	RebuildPromotionID int64 `json:"rebuild_promotion_id,omitempty"`
	// CopySent: the copy command (mysql.dumpFrom or mysql.cloneFrom) was
	// sent, recorded before it is sent so a lost answer counts; cleared
	// again when the agent refused that very call, which it does before
	// any local change. CopyBegan: the agent reported what it reports only
	// once the old master's data began to change (a progress event of the
	// copy job, or its result). See RebuildCopyState (H-1d).
	CopySent  bool `json:"copy_sent,omitempty"`
	CopyBegan bool `json:"copy_began,omitempty"`
	// WipeDropped: mysql.dropDatabases of a rebuild answered that it
	// dropped at least one of the confirmed leftovers (WipeList) on the
	// old master, which happens before CopySent is stored
	// (rebuildBeforeDestruction).
	WipeDropped bool `json:"wipe_dropped,omitempty"`
	// AcceptConnections: the user acknowledged the connections to the old
	// master when starting the rebuild (a record only: a Retry reads the
	// connections again and needs its own acknowledgement, JobAck).
	AcceptConnections bool `json:"accept_connections,omitempty"`
	// Resync: a resync_replica job. Its WipeList starts as the replica's
	// databases the user agreed to drop when starting it.
	Resync bool `json:"resync,omitempty"`
	// WipeOnly: the databases of WipeList the user acknowledged as existing
	// only on the replica (sorted, unique, a subset of WipeList);
	// enforceWipeOnly checks the list against a fresh read of the master.
	// ConfirmedAt is when the user last confirmed the drop (start, Approve
	// or Retry); a Retry more than confirmMaxAge later is refused.
	WipeOnly    []string  `json:"wipe_only,omitempty"`
	ConfirmedAt time.Time `json:"confirmed_at,omitempty"`

	// create_replica, learned.
	MasterUUID    string   `json:"master_uuid,omitempty"`
	MasterMySQLID uint32   `json:"master_mysql_server_id,omitempty"`
	MasterVersion string   `json:"master_version,omitempty"`
	MasterSeries  string   `json:"master_series,omitempty"`
	PeerDatabases []string `json:"peer_databases,omitempty"`
	DataBytes     uint64   `json:"data_bytes,omitempty"`
	NeedsInstall  bool     `json:"needs_install,omitempty"`
	WipeHash      string   `json:"wipe_hash,omitempty"` // sha256 of the leftover list last shown
	// WaitList is the leftover list a WaitWipe wait shows, whole (the
	// step message is cut at maxStepMessage): the approve dialog lists
	// it (SP-5).
	WaitList        []string `json:"wait_list,omitempty"`
	WipeList        []string `json:"wipe_list,omitempty"` // leftovers the user approved; dropped before a dump
	Method          string   `json:"method,omitempty"`    // clone | dump
	CloneApproved   bool     `json:"clone_approved,omitempty"`
	ReplicaServerID uint32   `json:"replica_server_id,omitempty"`
	SnapshotGTID    string   `json:"snapshot_gtid,omitempty"`

	// add_databases and remove_databases input; Databases above is what the
	// replica followed when the job started.
	Change   []string `json:"change_databases,omitempty"` // added or removed
	DropData bool     `json:"drop_data,omitempty"`        // remove: drop them on the replica too
	// add_databases: AddExisting is the list of added databases that
	// already exist on the replica, as last shown (WaitAddExisting), and
	// AddExistingHash its hashList; AddDrop is the list the user approved
	// with the typed names, dropped on the replica before the dump.
	AddExisting     []string `json:"add_existing,omitempty"`
	AddExistingHash string   `json:"add_existing_hash,omitempty"`
	AddDrop         []string `json:"add_drop,omitempty"`

	// create_replica, learned: the master's lower_case_table_names.
	MasterLCTN *int `json:"master_lctn,omitempty"`
	// AdminReplaced: the copy is done but brought the master's accounts;
	// the snapshot step waits for the user to reconnect the target's MySQL
	// and then verifies the copy instead of copying again.
	AdminReplaced bool `json:"admin_replaced,omitempty"`

	// The temporary account the current dump reads the master with
	// (dropped when the step ends; the password is never stored).
	DumpUser string `json:"dump_user,omitempty"`
	DumpHost string `json:"dump_host,omitempty"`

	// prepare_master, learned.
	MasterPort     int      `json:"master_port,omitempty"`
	NeedsRestart   bool     `json:"needs_restart,omitempty"`
	RestartReasons []string `json:"restart_reasons,omitempty"`

	// WaitReason names what the job waits for (the job page labels its
	// button after it): WaitRestart, WaitWipe, WaitForeignSource,
	// WaitClone, WaitReconnect or WaitAddExisting.
	WaitReason string `json:"wait_reason,omitempty"`

	// AccountID: the replica account this job made (replica_accounts); a
	// job that fails or is canceled while it is still "membuat" marks it
	// for dropping.
	AccountID int64 `json:"account_id,omitempty"`
	// AccountUnconfirmed: Verifikasi set out to give the replica another
	// account and mysql.setReplicationAccount has not answered for it, so
	// the channel may use any of them: a verified link proves none, and no
	// account is dropped until one is installed.
	AccountUnconfirmed bool `json:"account_unconfirmed,omitempty"`
	// repair_link: who asked, the address of the account the replica had,
	// the address the master sees it from now, and whether the job changed
	// anything yet (the address, the certificate or the account).
	RepairBy      string `json:"repair_by,omitempty"`
	RepairOldIP   string `json:"repair_old_ip,omitempty"`
	RepairIP      string `json:"repair_ip,omitempty"`
	RepairChanged bool   `json:"repair_changed,omitempty"`
	// RepairWrote: the addresses this job set out to record for the replica.
	RepairWrote []string `json:"repair_wrote,omitempty"`
	// AccountIP: the address that account is for, which the copy accounts
	// use too.
	AccountIP string `json:"account_ip,omitempty"`
	// add_databases: AddDropped once the drop of AddDrop was sent.
	AddDropped bool `json:"add_dropped,omitempty"`
	// The certificate being made: the agent's CSR, then the certificate
	// the panel signed for it (public data; the key stays on the server).
	TLSCSR  string `json:"tls_csr,omitempty"`
	TLSCert string `json:"tls_cert,omitempty"`
	// TightenPaused is read from a tighten_tls job of an older panel: the
	// replica it marked paused while its replication was stopped (Resume).
	TightenPaused int64 `json:"tighten_paused,omitempty"`

	// promote_planned and promote_emergency (promote.go); MasterServerID
	// is the old master.
	PromotionID       int64 `json:"promotion_id,omitempty"`
	CandidateServerID int64 `json:"candidate_server_id,omitempty"`
	PartialCandidate  bool  `json:"partial_candidate,omitempty"`
	// AcceptUnreachable and AcceptBranched: what the start accepted
	// (PromoteParams), recorded for a later Ulangi.
	AcceptUnreachable []int64 `json:"accept_unreachable,omitempty"`
	AcceptBranched    bool    `json:"accept_branched,omitempty"`
	OldSourceHost     string  `json:"old_source_host,omitempty"` // the old master as its replicas reach it
	OldSourcePort     int     `json:"old_source_port,omitempty"`
	// Learned: the candidate's MySQL port, the master's promote lock (its
	// deadline; nil until locked), its last gtid_executed.
	CandidatePort  int        `json:"candidate_port,omitempty"`
	LockDeadline   *time.Time `json:"lock_deadline,omitempty"`
	LastMasterGTID string     `json:"last_master_gtid,omitempty"`
	// PastPoint: the candidate opened writes (mysql.promote succeeded, or
	// it answered writable after a failure). From here the job never
	// undoes anything and ends partial instead of failed.
	PastPoint bool `json:"past_point,omitempty"`
	// PromoteSent: mysql.promote was sent at least once; until PastPoint
	// or the candidate's evidence (promoteSentVerdict) says otherwise, its
	// outcome is unknown and
	// the job is never failed (finding 1 of the Task 7 review): it ends
	// partial, so no other promotion of the topology can start.
	PromoteSent bool `json:"promote_sent,omitempty"`
	// What mysql.promote answered of the new master, and when the panel
	// got it: the swap records it (monitor.MasterSeed).
	NewMasterUUID   string     `json:"new_master_uuid,omitempty"`
	NewMasterGTID   string     `json:"new_master_gtid,omitempty"`
	NewMasterReadAt *time.Time `json:"new_master_read_at,omitempty"`
	// ContinueStanding: this attempt was started by ContinueUnsent
	// ("Teruskan promote" of the decision box): the master's lock stands
	// and the candidate holds everything the master holds, so the steps
	// "Kunci master" and "Replika mengejar" are not run. Cleared whenever
	// the job is recorded "not sent" or retried by any other action, so a
	// later Ulangi runs from "Kunci master" as it always did.
	ContinueStanding bool `json:"continue_standing,omitempty"`
	// ContinueChosen: the operator chose "Teruskan promote" of a sent
	// promote's box (D16b) for the send now under way; Retry honors it only
	// when it is called by that action, and it is cleared when the attempt
	// ends and when the job is recorded "not sent".
	ContinueChosen bool `json:"continue_chosen,omitempty"`
	// CancelChosen: the operator chose "Batalkan promote" of a sent
	// promote's box (D17) and the candidate's hold command went unanswered:
	// nothing is concluded from it. CancelBy is the operator, for the log
	// line the promote ends with. Both are cleared when the job ends "not
	// sent" and when another choice replaces them.
	CancelChosen bool   `json:"cancel_chosen,omitempty"`
	CancelBy     string `json:"cancel_by,omitempty"`
	// PromoteSentAt: when mysql.promote was last sent; PromoteUnanswered:
	// that send's start call has not been answered with a job id. Both
	// are stored before the command goes out (markPromoteSending), and
	// only a start answer carrying a job id clears PromoteUnanswered.
	// A job of 0.2.0 has neither (promoteSentAt, promoteUnanswered).
	PromoteSentAt     *time.Time `json:"promote_sent_at,omitempty"`
	PromoteUnanswered bool       `json:"promote_unanswered,omitempty"`
	// OldMasterOpenedAt: the evidence that the old master was opened after
	// this send (a live report or a direct read with read_only OFF, or a
	// lock record such a report proved gone; an emergency promote only
	// after SawOldMasterRelocked). Cleared when the job is recorded "not
	// sent".
	OldMasterOpenedAt *time.Time `json:"old_master_opened_at,omitempty"`
	// SawOldMasterRelocked: emergency only: T14u's tail was applied once
	// (the old master was back and read-only).
	SawOldMasterRelocked bool `json:"saw_old_master_relocked,omitempty"`
	// LockTried: mysql.lockForPromote was sent; an undo then always asks
	// for unlockPromote ("not locked" is harmless). LockTriedAt is when it
	// was last sent.
	LockTried   bool       `json:"lock_tried,omitempty"`
	LockTriedAt *time.Time `json:"lock_tried_at,omitempty"`
	// LockUnlocked: the master's agent confirmed the lock is gone
	// (unlockPromote succeeded, or answered that nothing is locked), or a
	// live report of the master showed it writable past the lock's Until
	// (settleLockRecords). A
	// failed promotion whose lock was tried without it may still have the
	// master locked until the guard's deadline (StartPromote refuses an
	// emergency promotion meanwhile, SEC-66).
	LockUnlocked bool `json:"lock_unlocked,omitempty"`
	// DetachedSettled: the promote was settled after its candidate was
	// detached, and that server reported a hold or promote record ("held")
	// or a quarantine pin ("quarantined"); DetachedCandidate is its name.
	DetachedSettled   string `json:"detached_settled,omitempty"`
	DetachedCandidate string `json:"detached_candidate,omitempty"`
	// Repointed: replicas "Arahkan replika lain" has finished with
	// (repointed, or marked for a rebuild); Deferred: steps that ended
	// with work left (the job ends partial at the first of them).
	Repointed []int64 `json:"repointed,omitempty"`
	Deferred  []int   `json:"deferred,omitempty"`

	// salvage: the leftover transactions to extract, from the check the
	// job was started on.
	SalvageGTIDSet string `json:"salvage_gtid_set,omitempty"`

	// The agent job the current step waits for.
	AgentServerID int64  `json:"agent_server_id,omitempty"`
	AgentJobID    string `json:"agent_job_id,omitempty"`
	AgentCmd      string `json:"agent_cmd,omitempty"`
}

// outcome is how a step ended when it did not fail.
type outcome struct {
	status  string // StepDone | StepSkipped | StepWaiting
	message string
}

// done is a finished step's message: format is the panel's, and every
// string argument is made one line and bounded (flatArgs), so an agent's
// value cannot end the line; a panelText argument is kept as written.
func done(format string, args ...any) outcome {
	return outcome{store.StepDone, fmt.Sprintf(format, flatArgs(args, maxLogLine)...)}
}
func skipped(msg string) outcome { return outcome{store.StepSkipped, msg} }
func wait(msg string) outcome    { return outcome{store.StepWaiting, msg} }

// step is one step of a job; approved is true when the user approved the
// wait this step returned last time.
type step struct {
	title string
	fn    func(ctx context.Context, approved bool) (outcome, error)
}

// stepError is a failure whose text already says everything; it is not
// prefixed with the step title.
type stepError string

func (e stepError) Error() string { return string(e) }

// unsentStepError is the step error of a call that never left the panel
// (jr.lastNotSent), for a caller that has only the error (sendEnsure).
type unsentStepError struct{ stepError }

// Unwrap lets stepErrText see the stepError, so the step is named once.
func (e unsentStepError) Unwrap() error { return e.stepError }

// catchUpError is a verify that ran out of time while replication itself
// works: the job fails, but replication keeps running (stopping it would
// only make the replica fall further behind).
type catchUpError struct{ msg string }

func (e catchUpError) Error() string { return e.msg }

// Wait reasons (jobState.WaitReason).
const (
	WaitRestart       = "restart"        // prepare_master: restart the master
	WaitWipe          = "wipe"           // create_replica: drop leftover databases (and a foreign source)
	WaitForeignSource = "foreign_source" // create_replica: reset the target's replication from elsewhere
	WaitClone         = "clone"          // create_replica: CLONE replaces everything on the target
	WaitReconnect     = "reconnect"      // create_replica: reconnect the target's MySQL after the copy
	WaitAddExisting   = "add_existing"   // add_databases: an added database already exists on the replica
)

// jobRun is one pass of a job's goroutine over its steps.
type jobRun struct {
	r     *Runner
	lj    *liveJob
	job   store.Job
	st    jobState
	steps []step
	idx   int // current step
	// connect is the index of stepConnectName in the job's stored steps,
	// -1 when it has none (create_replica, resync_replica).
	connect int
	// agentStarted: the last runAgentJob had an agent job (started, or
	// one from an earlier attempt); false when its start call failed.
	agentStarted bool
	// failText, when promoteFailed sets it, is the job's error instead of
	// the failed step's text (P172 after a refused "Teruskan promote").
	failText string
	// sentErr is the failure of the step that sent mysql.promote, while
	// promoteFailed runs (P159 words it when the candidate reads writable).
	sentErr error
	// sentStartRefused: sentErr is the agent's answer to the start call
	// (nothing ran), not the end of a job that started (I2).
	sentStartRefused bool
	// lastRefused: the last call's error was the agent's own answer (not a
	// timeout or a lost connection), so the agent refused before doing
	// anything (promoteStartRefused).
	lastRefused bool
	// lockedThisRun: this run's promoteLock took the master's lock.
	lockedThisRun bool
	// claimErr: the failure of the last oldMasterClaimed read.
	claimErr error
	// undoClaimed: promoteUndo met a refusal while the old master reads its
	// lock claimed, so the lock stands and Ulangi finishes it.
	undoClaimed bool
	// lastNotSent: the last call never left the panel (the agent had no
	// live connection), so the agent did nothing.
	lastNotSent bool
	// lastRaw: the last call's error as the hub gave it, before it was put
	// in the panel's words.
	lastRaw error
	// startRefused: the last runAgentJob's start call was refused by the
	// agent itself (lastRefused of that call).
	startRefused bool
	// startLost: the last runAgentJob's start call got no answer from the
	// agent (timeout or a lost link): the agent may have started the job.
	startLost bool
	// copyWatch: the agent job being waited for is the copy of a rebuild
	// (H-1d): its progress events are evidence that the copy began.
	copyWatch bool
	// preflightFresh: replicaPreflight succeeded in this run. Never stored:
	// a new run (an Approve, a Retry, a restart) runs the preflight again
	// before anything is dropped.
	preflightFresh bool
	// addFresh: add_databases read the replica's existing databases in
	// this run (addCatchUp). Never stored: a run that starts at the dump
	// reads them again before anything is dropped.
	addFresh bool
	// ending: the run is writing how the job ended or what to do next
	// (endLog); its log lines are not limited.
	ending bool
}

func (r *Runner) newRun(lj *liveJob, j store.Job, rows []store.JobStep) (*jobRun, error) {
	jr := &jobRun{r: r, lj: lj, job: j, connect: connectIndex(rows)}
	if err := json.Unmarshal([]byte(j.ParamsJSON), &jr.st); err != nil {
		return nil, err
	}
	switch j.Kind {
	case KindPrepareMaster:
		jr.steps = jr.prepareMasterSteps()
	case KindCreateReplica:
		jr.steps = jr.createReplicaSteps()
	case KindResyncReplica:
		jr.steps = jr.resyncReplicaSteps()
	case KindAddDatabases:
		jr.steps = jr.addDatabasesSteps()
	case KindRemoveDatabases:
		jr.steps = jr.removeDatabasesSteps()
	case KindMySQLTLS:
		jr.steps = jr.mysqlTLSSteps()
	case KindPromotePlanned:
		jr.steps = jr.promotePlannedSteps()
	case KindPromoteEmergency:
		jr.steps = jr.promoteEmergencySteps()
	case KindLeftover:
		jr.steps = jr.leftoverSteps()
	case KindSalvage:
		jr.steps = jr.salvageSteps()
	case KindRepairLink:
		jr.steps = jr.repairLinkSteps()
	default:
		return nil, fmt.Errorf("jenis pekerjaan tidak dikenal: %q", j.Kind)
	}
	// A job stored with another step list is never run: no step, such as
	// the replica account's, is left out.
	if len(jr.steps) != len(rows) {
		return nil, stepCountError{have: len(rows), want: len(jr.steps)}
	}
	return jr, nil
}

// run executes the steps from from on. approved applies to the first one.
// A rebuild of an old master whose agent has not ended the quarantine
// (no QuarantineEnded) never runs a step after the connect step: it
// starts again at the connect step, so the settle is stored before
// anything that follows it (a job stored without the flag that got past
// its connect step under an earlier panel).
func (jr *jobRun) run(from int, approved bool) {
	defer jr.flushLogCut()
	ctx := jr.lj.ctx
	// A new attempt: its failure or cancel ends its own approval.
	jr.lj.endingApproval.Store(false)
	if jr.job.Kind == KindCreateReplica && jr.st.RebuildOldMaster && !jr.st.QuarantineEnded &&
		jr.connect >= 0 && from > jr.connect {
		jr.r.log.Info("rebuild without its settle continues at the connect step", "job", jr.job.ID, "from", from)
		from, approved = jr.connect, false
	}
	switch {
	case jr.job.Kind == KindCreateReplica:
		jr.setReplicaState(store.ReplicaCreating, "")
	case jr.job.Kind == KindResyncReplica:
		jr.setReplicaState(store.ReplicaResyncing, "")
	case changesDatabases(jr.job.Kind):
		jr.setReplicaState(store.ReplicaChanging, "")
	case isPromote(jr.job.Kind):
		jr.setPromotionStatus(promotionRunning)
	}
	for i := from; i < len(jr.steps); i++ {
		jr.idx = i
		if !jr.setJob(store.JobRunning, "") {
			return
		}
		jr.setStep(store.StepRunning, "")
		out, err := jr.steps[i].fn(ctx, approved && i == from)
		if ctx.Err() != nil {
			// Canceled by the user (the goroutine's next action cancels
			// the job) or by Close (Resume fails it at the next start).
			jr.logSentPromoteErr(err)
			return
		}
		if err != nil {
			jr.fail(err)
			return
		}
		jr.setStep(out.status, out.message)
		if out.status == store.StepWaiting {
			// The panel's wait message, its agent values made one line where
			// it is built: its own line breaks are kept.
			jr.endLog()
			jr.logf("warn", "Menunggu persetujuan: %s", panelText(out.message))
			jr.setJob(store.JobWaiting, "")
			return
		}
	}
	jr.endLog()
	if isPromote(jr.job.Kind) && len(jr.st.Deferred) > 0 {
		jr.endPartial()
		return
	}
	// K54: read before the final state, told after it.
	superseded := jr.r.supersededPromoteFailures(jr.job)
	// The end line before the state: the final job_update is the last
	// thing the run publishes (a page stops at it).
	jr.logf("info", "Pekerjaan selesai.")
	if jr.setJob(store.JobSucceeded, "") {
		jr.r.jobEnded(jr.job.ServerID, jr.job.ID)
		jr.r.auditRepair(auditRepairDone, jr.job, "ok")
		jr.r.endSuperseded(jr.job.ID, superseded)
	}
}

// logSentPromoteErr writes err, the failure a promote step returned after
// its context was canceled, to the job log when the job is stored sent or
// past the point of no return (B1 (iv)): the job then ends through
// endSentPromoteOnCancel, not fail, and the agent's refusal would be in no
// log. The context's own error says nothing and is not written. It runs
// before the job's end is stored (the cancel action follows on this
// goroutine).
func (jr *jobRun) logSentPromoteErr(err error) {
	if err == nil || !isPromote(jr.job.Kind) || !(jr.st.PromoteSent || jr.st.PastPoint) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return
	}
	jr.r.log.Warn("promote step failed after its cancel", "job", jr.job.ID, "step", jr.idx, "err", logErr(err))
	jr.endLog()
	jr.logf("error", "%s", jr.stepErrText(err))
}

// stepErrText is err as the error of the current step: an agent's words
// labelled as its own (spec 5.6), already by callWithin or agentJobEnded,
// or here when they came straight from the hub (agentErrorText); the
// label first, the censoring and the cap after.
func (jr *jobRun) stepErrText(err error) string {
	msg := jr.steps[jr.idx].title + ": " + agentErrorText(err, jr.serverName)
	var se stepError
	if errors.As(err, &se) {
		msg = se.Error()
	}
	// The error may be an agent's text, quoting MySQL's row data: one
	// censoring and one cap for the step, the log line, jobs.error, the
	// replica's last error and the alert.
	return truncate(redact.Quotes(msg), maxLogLine)
}

// fail ends the job at the current step.
func (jr *jobRun) fail(err error) {
	jr.endLog()
	text := agentErrorText(err, jr.serverName)
	msg := jr.stepErrText(err)
	jr.r.log.Warn("job step failed", "job", jr.job.ID, "kind", jr.job.Kind, "step", jr.idx, "err", logErr(err))
	jr.setStep(store.StepFailed, msg)
	jr.logf("error", "%s", msg)
	jr.r.dropJobAccount(jr.job.TopologyID, jr.st)
	switch {
	case seedsReplica(jr.job.Kind):
		var cu catchUpError
		if errors.As(err, &cu) {
			jr.logf("warn", "Replikasi tetap berjalan; replika terus menyusul master. Tekan Ulangi untuk memeriksa lagi.")
		} else {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(jr.lj.ctx), cancelTimeout)
			jr.stopReplicaAfter(ctx)
			cancel()
		}
		jr.setReplicaState(store.ReplicaFailed, msg)
	case changesDatabases(jr.job.Kind):
		jr.logChangeFailure()
		jr.setReplicaState(store.ReplicaAttention, truncate(failedAt(jr.job.Kind, jr.idx, redact.Quotes(text)), maxLogLine))
	}
	// A failed rebuild of an old master: root's approval ends with it
	// (R-203).
	jr.endApprovalAfter(context.WithoutCancel(jr.lj.ctx), jr.st, false)
	status := store.JobFailed
	if isPromote(jr.job.Kind) {
		if jr.steps[jr.idx].title == stepPromoteNewMaster {
			jr.sentErr, jr.sentStartRefused = err, jr.startRefused // the refusal of mysql.promote, for P159
		}
		status = jr.promoteFailed()
		if jr.failText != "" {
			msg = jr.failText
		}
	}
	if jr.setJob(status, msg) {
		jr.r.auditRepair(auditRepairFailed, jr.job, msg)
		jr.r.jobFailed(jr.job.ServerID, jr.job.ID, jr.job.Kind, jr.steps[jr.idx].title, msg)
	}
}

// storeWriteTries is how many times a write of a job's status is tried
// before the panel gives up and says so (PC-5).
const storeWriteTries = 4

// textJobNotStored is P303 (not in the design; PC-5): the job ended but
// the store could not be written, so the store still shows it running.
const textJobNotStored = "Pekerjaan ini sudah berakhir, tetapi panel gagal mencatat akhirnya di penyimpanannya (disk penuh atau " +
	"basis data panel terkunci). Sampai dicatat, panel masih menganggap pekerjaan ini berjalan dan menolak tombol yang " +
	"menunggu pekerjaan ini selesai. Perbaiki penyimpanannya, lalu mulai ulang panel: sudo systemctl restart " +
	"dbpanel-panel; sesudahnya pekerjaan ini ditandai gagal dan tombolnya kembali."

// jobEnds reports whether status is one a job does not leave.
func jobEnds(status string) bool {
	switch status {
	case store.JobSucceeded, store.JobFailed, store.JobPartial, store.JobCanceled:
		return true
	}
	return false
}

// updateJobRetry writes a job's status, trying again (storeWriteTries in
// all) when the store fails; ErrJobFinished and ErrNotFound are answers,
// not failures, and end the tries.
func (r *Runner) updateJobRetry(id, status string, step int, errMsg string) error {
	write := r.d.Store.UpdateJob
	if r.updateJobFn != nil {
		write = r.updateJobFn
	}
	wait := r.storeRetryWait
	if wait == 0 {
		wait = 300 * time.Millisecond
	}
	var err error
	for try := 1; try <= storeWriteTries; try++ {
		err = write(id, status, step, errMsg, r.now())
		if err == nil || errors.Is(err, store.ErrJobFinished) || errors.Is(err, store.ErrNotFound) {
			return err
		}
		if try < storeWriteTries {
			time.Sleep(time.Duration(try) * wait)
		}
	}
	return err
}

// setJob records the job's status at the current step and reports whether
// the job is still open (false once it already finished).
func (jr *jobRun) setJob(status, errMsg string) bool {
	err := jr.r.updateJobRetry(jr.job.ID, status, jr.idx, errMsg)
	if errors.Is(err, store.ErrJobFinished) {
		return false
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) && jobEnds(status) {
		// The store keeps the job running: announcing the end would show a
		// state the store does not hold, and the buttons the store's state
		// refuses would have no text naming why (PC-5).
		jr.r.log.Error("job status not stored; the job stays running in the store until the panel restarts",
			"job", jr.job.ID, "status", status, "tries", storeWriteTries, "err", err)
		jr.logf("error", "%s", textJobNotStored)
		jr.r.d.Publish("job_update", map[string]any{"id": jr.job.ID, "kind": jr.job.Kind, "server_id": jr.job.ServerID,
			"status": store.JobRunning, "step": jr.idx, "error": textJobNotStored})
		return false
	}
	if err != nil {
		jr.r.log.Warn("update job", "job", jr.job.ID, "err", err)
	}
	jr.r.d.Publish("job_update", map[string]any{"id": jr.job.ID, "kind": jr.job.Kind, "server_id": jr.job.ServerID,
		"status": status, "step": jr.idx, "error": errMsg})
	// The job may have made or dropped accounts on the topology's master.
	if jobEnds(status) && jr.job.TopologyID != 0 {
		jr.r.readAccountsSoon(jr.job.TopologyID)
	}
	if isPromote(jr.job.Kind) && (status == store.JobPartial || status == store.JobFailed) {
		// A promote left half done: its old master's reports are looked at,
		// and one that came while the job ran is applied now.
		jr.r.watchPromote(jr.job.ID)
		jr.r.applyDeferredOpened(jr.job.ID)
	}
	return true
}

// setStep records the current step's status and message. The message
// may carry an agent's text, quoting MySQL's row data: it is censored
// here (redact.Quotes), once for every step message.
func (jr *jobRun) setStep(status, message string) {
	message = truncate(redact.Quotes(message), maxStepMessage)
	if err := jr.r.d.Store.SetStep(jr.job.ID, jr.idx, status, message, jr.r.now()); err != nil {
		jr.r.log.Warn("update job step", "job", jr.job.ID, "step", jr.idx, "err", err)
	}
	jr.r.d.Publish("job_update", map[string]any{"id": jr.job.ID, "step": jr.idx, "step_status": status, "message": message})
}

// logf appends a line to the job log and publishes it, cut to maxLogLine
// (args may hold agent text). The panel's own format is kept as written.
// Every string and error arg is made one line and bounded (agentPart: an
// agent's value cannot end the panel's line, spec 5.6), an agent's failure
// in an error arg labelled as its words first (agentErrorText); then its
// quoted literals are censored (redact.Quotes), each arg on its own. A
// panelText arg is kept as written (censored only). Never log a password.
func (jr *jobRun) logf(level, format string, args ...any) {
	safe := make([]any, len(args)) // not the caller's slice
	for i, a := range args {
		switch v := a.(type) {
		case string:
			safe[i] = redact.Quotes(agentPart(v, maxLogLine))
		case panelText:
			safe[i] = redact.Quotes(string(v))
		case error:
			safe[i] = redact.Quotes(agentPart(agentErrorText(v, jr.serverName), maxLogLine))
		default:
			safe[i] = a
		}
	}
	jr.logLine(level, fmt.Sprintf(format, safe...))
}

// logLine appends msg to the job log as it is, cut to maxLogLine, and
// publishes it. Only for text with no MySQL message in it (logf censors
// one): the agent's own advice that quotes an account to GRANT.
//
// At most maxJobLogPerMinute lines a minute are written; the lines over
// it are skipped and counted, and P36 with their count is written before
// the next line of a later minute, before the first line of the job's
// end (jobRun.ending) and when the run returns (flushLogCut). The lines
// of the end are never skipped: how the job ended and what to do next.
func (jr *jobRun) logLine(level, msg string) {
	msg = truncate(msg, maxLogLine)
	now := jr.r.now()
	if jr.lj != nil {
		ok, report := jr.lj.logs.take(now, jr.ending)
		if report > 0 {
			jr.appendLog("warn", fmt.Sprintf(textJobLogCut, maxJobLogPerMinute, report), now)
		}
		if !ok {
			return
		}
	}
	jr.appendLog(level, msg, now)
}

// endLog marks the run as ending: the lines it writes from now on tell how
// the job ended or what to do next, and are never skipped; P36 for the
// lines skipped so far is written first.
func (jr *jobRun) endLog() {
	jr.ending = true
	jr.flushLogCut()
}

// flushLogCut writes P36 for the lines skipped and not yet reported, if
// any. endLog calls it before the lines that end the job and before its
// final state is stored; the run's deferred call is only the safety net
// for a run that left without endLog (interrupted by a cancel, which
// ends the job afterwards on the same goroutine, or by the panel
// stopping, or a panic unwinding). With nothing skipped it reads nothing
// of the Runner: once the job's final state is stored, the run touches
// none of it.
func (jr *jobRun) flushLogCut() {
	if jr.lj == nil || !jr.lj.logs.pending() {
		return
	}
	now := jr.r.now()
	if _, report := jr.lj.logs.take(now, true); report > 0 {
		jr.appendLog("warn", fmt.Sprintf(textJobLogCut, maxJobLogPerMinute, report), now)
	}
}

// appendLog writes one line to the job log and publishes it.
func (jr *jobRun) appendLog(level, msg string, now time.Time) {
	id, err := jr.r.d.Store.AppendJobLog(jr.job.ID, level, msg, now)
	if err != nil {
		jr.r.log.Warn("job log", "job", jr.job.ID, "err", err)
		return
	}
	jr.r.d.Publish("job_log", map[string]any{"job_id": jr.job.ID, "id": id, "ts": now, "level": level, "message": msg})
}

// logApplied logs what a configure applied, one line per setting (each
// made one line by logf), at most maxAgentList of them and the count of
// the rest.
func (jr *jobRun) logApplied(applied []string) {
	for i, a := range applied {
		if i == maxAgentList {
			jr.logf("info", "Diterapkan: … dan %d lagi", len(applied)-maxAgentList)
			return
		}
		jr.logf("info", "Diterapkan: %s", a)
	}
}

// save stores the job's state in its ParamsJSON; an error is logged (the
// settle of a rebuild, which must not go on without its state stored, uses
// jobRun.settle; a step that must not go on without it, saveState).
func (jr *jobRun) save() {
	if err := jr.saveState(); err != nil {
		jr.r.log.Warn("save job params", "job", jr.job.ID, "err", err)
	}
}

// saveState stores the job's state in its ParamsJSON and returns a
// failure.
func (jr *jobRun) saveState() error {
	b, err := json.Marshal(jr.st)
	if err != nil {
		return err
	}
	set := jr.r.d.Store.SetJobParams
	if jr.r.paramsStore != nil {
		set = jr.r.paramsStore
	}
	return set(jr.job.ID, string(b))
}

// call runs an ordinary agent command for the current step.
func (jr *jobRun) call(ctx context.Context, serverID int64, cmd string, params, result any) error {
	return jr.callWithin(ctx, callTimeout, serverID, cmd, params, result)
}

// callWithin runs cmd on serverID within d. A refusal by strict mode
// (needs_local_approval) becomes localApprovalErr's words, except for
// mysql.releaseRole, whose refusal names another local command: it is
// kept in the agent's words. Any other failure the agent reported is
// labelled as its words (agentTextError), whatever its code; only the
// hub's own offline error is "terputus".
func (jr *jobRun) callWithin(ctx context.Context, d time.Duration, serverID int64, cmd string, params, result any) error {
	cctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	warning, err := jr.r.callWarn(cctx, serverID, cmd, params, result)
	if err == nil {
		jr.logAgentWarning(serverID, warning)
	}
	jr.lastRefused = err != nil && promoteStartRefused(err)
	jr.lastNotSent = err != nil && hub.NotSent(err)
	jr.lastRaw = err
	if errors.Is(err, &proto.Error{Code: proto.CodeNeedsLocalApproval}) && cmd != "mysql.releaseRole" {
		if jr.endsApprovalOnFailure(serverID) {
			// The failure ends root's approval and its request
			// (endApprovalAfter): a code named here would not work then
			// (M-1), so P12b, which names none.
			jr.r.log.Info("needs local approval; the failure ends the request, no code named", "job", jr.job.ID,
				"server_id", serverID, "cmd", cmd)
			return approvalWithoutCodeErr(jr.r.nameOf(serverID))
		}
		return jr.r.localApprovalErr(ctx, serverID, err)
	}
	if _, ok := fromAgent(err); ok {
		return agentError(err, jr.serverName)
	}
	if errors.Is(err, proto.ErrOffline) {
		e := stepError(fmt.Sprintf("agent %s terputus saat %s", jr.serverName(serverID), jr.steps[jr.idx].title))
		if jr.lastNotSent {
			return unsentStepError{e}
		}
		return e
	}
	return err
}

// endsApprovalOnFailure reports whether a failed step of this job ends
// root's approval on serverID (endApprovalAfter): a rebuild of the old
// master serverID whose quarantine has not ended.
func (jr *jobRun) endsApprovalOnFailure(serverID int64) bool {
	return jr.job.Kind == KindCreateReplica && jr.st.RebuildOldMaster && !jr.st.QuarantineEnded &&
		serverID == jr.job.ServerID
}

func (jr *jobRun) serverName(id int64) string {
	srv, err := jr.r.d.Store.GetServer(id)
	if err != nil {
		return fmt.Sprintf("#%d", id)
	}
	return srv.Name
}

// sourceHost is the address replicas use to reach srv's MySQL.
func (r *Runner) sourceHost(srv store.Server) string {
	if srv.ID == r.d.LocalServerID && r.d.PublicHost != "" {
		return r.d.PublicHost
	}
	return srv.Address
}

// logChecks writes the preflight findings that are not ok to the job log.
func (jr *jobRun) logChecks(checks []proto.Check) {
	for _, c := range checks {
		if c.Status == proto.CheckOK {
			continue
		}
		level := "warn"
		if c.Status == proto.CheckFail {
			level = "error"
		}
		// The agent's finding, one line after "agent: " (spec 5.6); each
		// part is censored on its own by logf, so the agent's advice in
		// a detail keeps its anchors (redact).
		jr.logf(level, agentLogPrefix+"%s [%s]: %s", agentPart(c.Title, maxLogLine), agentPart(c.Status, 32),
			agentPart(c.Detail, maxLogLine))
		jr.logFixSQL(level, c.FixSQL)
	}
}

// maxFixSQLLines bounds the statements of one finding the log shows.
const maxFixSQLLines = 40

// logFixSQL writes the statements a finding proposes (R136), one per line
// under the finding's own, each after "agent: " as every line of the
// agent's. They are written as they are, not through logf: its censor of
// quoted literals would turn the account in a GRANT into '…', and the
// statement is there to be run. Each is one line (agentPart: control
// characters and line breaks become a space). A statement that does not fit
// a log line, and the ones past maxFixSQLLines, are not shown, never shown
// cut: a statement cut in the middle that is run does the wrong thing. The
// list then says it is incomplete (P232).
func (jr *jobRun) logFixSQL(level string, stmts []string) {
	omitted := 0
	for i, s := range stmts {
		flat := agentPart(s, maxLogLine)
		line := agentLogPrefix + fixSQLIndent + flat
		if i >= maxFixSQLLines || utf8.RuneCountInString(flat) > maxLogLine || len(line) > maxLogLine {
			omitted++
			continue
		}
		jr.logLine(level, line)
	}
	if omitted > 0 {
		jr.logLine(level, fmt.Sprintf(agentLogPrefix+textFixSQLIncomplete, omitted, len(stmts)))
	}
}

// textFixSQLIncomplete is P232 (not in the spec): the log shows fewer
// statements of a finding than the agent proposed: how many are not shown
// and how many it proposed.
const textFixSQLIncomplete = "daftar pernyataan di atas tidak lengkap: %d dari %d pernyataan tidak ditampilkan (terlalu " +
	"panjang untuk satu baris, atau terlalu banyak); jangan jalankan sebagian dari daftar ini"

// logErr is err's text for the panel's log (journald), with the quoted
// literals censored (redact.Quotes): an agent's error may quote MySQL's
// row data. "" for nil.
func logErr(err error) string {
	if err == nil {
		return ""
	}
	return redact.Quotes(err.Error())
}

// truncate cuts s to at most n bytes on a rune boundary, marking the cut.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	const mark = " …(dipotong)"
	cut := n - len(mark)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + mark
}

// failedChecks describes the checks with status, or "" when there are none.
func failedChecks(checks []proto.Check, status string) string {
	var out []string
	for _, c := range checks {
		if c.Status == status {
			out = append(out, c.Title+": "+c.Detail)
		}
	}
	return strings.Join(out, "; ")
}

// fixSQLIndent starts a statement a finding proposes (Check.FixSQL) in the
// job log, under the finding's own line.
const fixSQLIndent = "    "
