package orchestrator

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/panel/ca"
	"github.com/husmin-fajrin/db-panel/internal/panel/hub"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
	"github.com/husmin-fajrin/db-panel/internal/secrets"
)

// The fake agent is a commands.Registry whose handlers are scripted per
// command, served to a real hub through hub.NewLocalConn, with a real
// jobs.Runner behind the job.* commands and the scripted agent jobs. Its
// events reach the Runner through Hub.OnEvent, as a real agent's do.

const (
	masterUUID = "3e11fa47-71ca-11e1-9e33-c80aa9429562"
	targetUUID = "4f22ab58-82db-22f2-af44-d91bb0530673"
	masterGTID = masterUUID + ":1-120"
	replPW     = "Q7w8E9r0T1y2U3i4O5p6A7s8"
)

// agentCommands are the commands the fake registers; an unscripted one
// fails the test when called.
var agentCommands = []string{
	"probe", "mysql.status", "mysql.connect", "mysql.inventory", "mysql.preflight", "mysql.configure",
	"mysql.restart", "mysql.setReadOnly", "mysql.cloneFrom", "mysql.dumpFrom",
	"mysql.install", "mysql.configureReplication", "mysql.setReplicationFilter", "mysql.startReplica",
	"mysql.stopReplica", "mysql.resetReplica", "mysql.waitSynced", "mysql.startUntil", "mysql.dropDatabases",
	"mysql.createDumpUser", "mysql.dropUser", "mysql.sweepDumpUsers", "mysql.releaseRole",
	"mysql.tlsRequest", "mysql.tlsInstall", "mysql.tlsTrust", "mysql.ensureCheckAccount",
	"mysql.lockForPromote", "mysql.unlockPromote", "mysql.holdCandidate", "mysql.promote", "mysql.probeSource", "mysql.binlogTail",
	"mysql.quarantine", "mysql.repoint", "mysql.recordReplicas",
	"mysql.leftover", "mysql.salvage", "mysql.connections", "mysql.salvageList", "mysql.salvageRead", "mysql.salvageDelete",
	"mysql.rebuildApproval", "mysql.endRebuildApproval",
	"mysql.testSourceLogin", "mysql.setReplicationAccount", "mysql.ensureReplicaAccount", "mysql.dropReplicaAccount", "mysql.replicaAccounts",
}

type call struct {
	Cmd    string
	Params json.RawMessage
}

type handler func(params json.RawMessage) (any, error)

type fakeAgent struct {
	t    *testing.T
	e    *env
	id   int64
	name string
	reg  *commands.Registry
	jobs *jobs.Runner
	// abandonOnCancel: Call returns at its context's end while the handler runs on.
	abandonOnCancel bool
	conn            hub.Conn

	mu      sync.Mutex
	calls   []call
	script  map[string]handler
	unknown map[string]bool // commands answered as an older agent does
	// dropReply: commands the agent runs whose answer is lost on the way.
	dropReply map[string]bool
	// silent: commands the agent receives and never answers: the call
	// ends at its context with the hub's own timeout.
	silent   map[string]bool
	attached bool
	// statusUUID fills an empty server_uuid of a mysql.status answer: a
	// real MySQL always reports one.
	statusUUID string
	started    []string // agent job ids, oldest first
	// forgetJobs: that many job.status calls answer "job tidak dikenal"
	// (as an agent that restarted), whatever the job's state.
	forgetJobs atomic.Int32
	// jobStatusFail: job.status answers this internal error ("": none).
	jobStatusFail string
}

func newFakeAgent(t *testing.T, e *env, id int64, name string) *fakeAgent {
	fa := &fakeAgent{t: t, e: e, id: id, name: name, reg: commands.NewRegistry(), script: map[string]handler{}}
	fa.jobs = jobs.NewRunner(fa, slog.New(slog.DiscardHandler))
	for _, cmd := range agentCommands {
		fa.reg.Register(cmd, func(ctx context.Context, params json.RawMessage) (any, error) {
			fa.record(cmd, params)
			fa.mu.Lock()
			h := fa.script[cmd]
			fa.mu.Unlock()
			if h == nil && cmd == "mysql.recordReplicas" {
				// Best effort and without data: an unscripted call is fine.
				return proto.RecordReplicasResult{}, nil
			}
			if h == nil {
				t.Errorf("%s: unscripted command %s %s", name, cmd, params)
				return nil, fmt.Errorf("tidak diskrip: %s", cmd)
			}
			res, err := h(params)
			if st, ok := res.(proto.MySQLStatus); ok && st.ServerUUID == "" {
				fa.mu.Lock()
				st.ServerUUID = fa.statusUUID
				fa.mu.Unlock()
				res = st
			}
			return res, err
		})
	}
	fa.reg.Register("job.status", func(ctx context.Context, params json.RawMessage) (any, error) {
		fa.record("job.status", params)
		fa.mu.Lock()
		failText := fa.jobStatusFail
		fa.mu.Unlock()
		if failText != "" {
			return nil, errors.New(failText)
		}
		var p proto.JobIDParams
		json.Unmarshal(params, &p)
		st, ok := fa.jobs.Status(p.JobID)
		if fa.forgetJobs.Load() > 0 {
			fa.forgetJobs.Add(-1)
			ok = false
		}
		if !ok {
			return nil, &commands.ParamError{Msg: "job tidak dikenal"}
		}
		return st, nil
	})
	fa.reg.Register("job.cancel", func(ctx context.Context, params json.RawMessage) (any, error) {
		fa.record("job.cancel", params)
		var p proto.JobIDParams
		json.Unmarshal(params, &p)
		return map[string]bool{"canceled": fa.jobs.Cancel(p.JobID)}, nil
	})
	fa.conn = fakeConn{Conn: hub.NewLocalConn(fa.reg, func(ev proto.Event) { e.hub.OnEvent(id, ev) }), fa: fa}
	return fa
}

// fakeConn answers the commands of fa.unknown with unknown_command, as an
// agent from before they existed does.
type fakeConn struct {
	hub.Conn
	fa *fakeAgent
}

func (c fakeConn) Call(ctx context.Context, cmd string, params, result any) error {
	if bad := unverifiedSent(cmd, params); bad != "" {
		c.fa.t.Errorf("%s: %s sent with an unverified credential: %s", c.fa.name, cmd, bad)
	}
	c.fa.mu.Lock()
	unknown, drop, silent := c.fa.unknown[cmd], c.fa.dropReply[cmd], c.fa.silent[cmd]
	c.fa.mu.Unlock()
	if silent {
		c.fa.record(cmd, nil)
		<-ctx.Done()
		return &proto.Error{Code: proto.CodeTimeout, Message: "batas waktu perintah habis"}
	}
	if drop {
		// The agent runs it, but its answer never arrives: the hub then
		// reports the timeout it synthesizes without an agent reply.
		c.Conn.Call(ctx, cmd, params, result)
		return &proto.Error{Code: proto.CodeTimeout, Message: "batas waktu perintah habis"}
	}
	if unknown {
		c.fa.record(cmd, nil)
		// The agent's answer, as the hub hands it on (Hub.Call names the server).
		return &hub.AgentError{Err: &proto.Error{Code: proto.CodeUnknownCommand, Message: "perintah tidak dikenal: " + cmd}}
	}
	c.fa.mu.Lock()
	abandon := c.fa.abandonOnCancel
	c.fa.mu.Unlock()
	if abandon {
		// As a real connection: the caller gets its context's error while
		// the agent's handler still runs.
		done := make(chan error, 1)
		go func() { done <- c.Conn.Call(context.WithoutCancel(ctx), cmd, params, result) }()
		select {
		case err := <-done:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return c.Conn.Call(ctx, cmd, params, result)
}

// oldAgent makes fa an agent that does not know cmds.
func (fa *fakeAgent) oldAgent(cmds ...string) {
	fa.mu.Lock()
	defer fa.mu.Unlock()
	if fa.unknown == nil {
		fa.unknown = map[string]bool{}
	}
	for _, c := range cmds {
		fa.unknown[c] = true
	}
}

func (fa *fakeAgent) record(cmd string, params json.RawMessage) {
	fa.mu.Lock()
	fa.calls = append(fa.calls, call{cmd, append(json.RawMessage(nil), params...)})
	fa.mu.Unlock()
	if cmd != "job.status" && cmd != "mysql.replicaAccounts" {
		fa.e.seqMu.Lock()
		fa.e.seq = append(fa.e.seq, fa.name+" "+cmd)
		fa.e.seqMu.Unlock()
	}
}

// Emit is the agent's emitter: events reach the panel only while attached.
func (fa *fakeAgent) Emit(ev proto.Event) error {
	fa.mu.Lock()
	attached := fa.attached
	fa.mu.Unlock()
	if !attached {
		return proto.ErrOffline
	}
	fa.e.hub.OnEvent(fa.id, ev)
	return nil
}

func (fa *fakeAgent) attach() {
	fa.mu.Lock()
	fa.attached = true
	fa.mu.Unlock()
	fa.e.hub.Attach(fa.id, fa.conn)
}

func (fa *fakeAgent) detach() {
	fa.mu.Lock()
	fa.attached = false
	fa.mu.Unlock()
	fa.e.hub.Detach(fa.id, fa.conn)
}

// on scripts cmd.
func (fa *fakeAgent) on(cmd string, h handler) {
	fa.mu.Lock()
	fa.script[cmd] = h
	fa.mu.Unlock()
}

// reply scripts cmd to answer result.
func (fa *fakeAgent) reply(cmd string, result any) {
	fa.on(cmd, func(json.RawMessage) (any, error) { return result, nil })
}

// fail scripts cmd to fail with msg as the agent's error text.
func (fa *fakeAgent) fail(cmd, msg string) {
	fa.on(cmd, func(json.RawMessage) (any, error) { return nil, &commands.ParamError{Msg: msg} })
}

// failUnchanged is fail for a command the agent says changed nothing.
func (fa *fakeAgent) failUnchanged(cmd, msg string) {
	fa.on(cmd, func(json.RawMessage) (any, error) {
		return nil, &commands.UnchangedError{Err: &commands.ParamError{Msg: msg}}
	})
}

// failCode scripts cmd to be refused until root acts on the server, as
// strict mode refuses it: needs_local_approval with msg.
func (fa *fakeAgent) failCode(cmd, msg string) {
	fa.on(cmd, func(json.RawMessage) (any, error) { return nil, &commands.LocalActionError{Msg: msg} })
}

// job scripts cmd as an agent job running fn.
func (fa *fakeAgent) job(cmd string, fn func(j *jobs.Job, params json.RawMessage) (any, error)) {
	fa.on(cmd, func(params json.RawMessage) (any, error) {
		id, err := fa.jobs.Start(cmd, func(j *jobs.Job) (any, error) { return fn(j, params) })
		if err != nil {
			return nil, err
		}
		fa.mu.Lock()
		fa.started = append(fa.started, id)
		fa.mu.Unlock()
		return proto.StartedJob{JobID: id}, nil
	})
}

// blockingJob scripts cmd as an agent job that runs until it is canceled.
func (fa *fakeAgent) blockingJob(cmd string) {
	fa.job(cmd, func(j *jobs.Job, _ json.RawMessage) (any, error) {
		j.Progress(10, "menyalin")
		<-j.Context().Done()
		return nil, j.Context().Err()
	})
}

// cmds is the command sequence the agent received, without job.status
// polls, from index from on.
func (fa *fakeAgent) cmds(from int) []string {
	fa.mu.Lock()
	defer fa.mu.Unlock()
	var out []string
	for _, c := range fa.calls[from:] {
		// The master's account list is read in the background at moments a
		// test does not control; tests of it use count.
		if c.Cmd != "job.status" && c.Cmd != "mysql.replicaAccounts" {
			out = append(out, c.Cmd)
		}
	}
	return out
}

func (fa *fakeAgent) mark() int {
	fa.mu.Lock()
	defer fa.mu.Unlock()
	return len(fa.calls)
}

func (fa *fakeAgent) count(cmd string) int {
	fa.mu.Lock()
	defer fa.mu.Unlock()
	n := 0
	for _, c := range fa.calls {
		if c.Cmd == cmd {
			n++
		}
	}
	return n
}

// params unmarshals the params of the last cmd call into v.
func (fa *fakeAgent) params(cmd string, v any) {
	fa.t.Helper()
	fa.mu.Lock()
	defer fa.mu.Unlock()
	for i := len(fa.calls) - 1; i >= 0; i-- {
		if fa.calls[i].Cmd == cmd {
			if err := json.Unmarshal(fa.calls[i].Params, v); err != nil {
				fa.t.Fatalf("%s params: %v", cmd, err)
			}
			return
		}
	}
	fa.t.Fatalf("%s: %s never called; calls %v", fa.name, cmd, fa.cmds(0))
}

// allParams is the raw params of every cmd call.
func (fa *fakeAgent) allParams(cmd string) []string {
	fa.mu.Lock()
	defer fa.mu.Unlock()
	var out []string
	for _, c := range fa.calls {
		if c.Cmd == cmd {
			out = append(out, string(c.Params))
		}
	}
	return out
}

// fakeAlerts records what the Runner tells the monitor about jobs.
type fakeAlerts struct {
	mu     sync.Mutex
	st     *store.Store // where OldMasterReturned opens its alert; nil: none
	failed []string     // "server job kind step"
	ended  []string     // "server job"
	// changed holds the servers of ReplicaChanged calls, in order.
	changed []int64
	// upgrade holds the servers of AgentNeedsUpgrade calls.
	upgrade []int64
	// returned holds the messages of OldMasterReturned calls, in order.
	returned []string
	// forgotten holds the servers of Forget calls.
	forgotten []int64
	// grants holds the messages of QuarantineGrants calls, "" included.
	grants []string
	// onEnded, when set, runs after a JobEnded call is recorded, outside
	// the lock.
	onEnded func(serverID int64, jobID string)
}

func (a *fakeAlerts) OldMasterReturned(serverID int64, msg string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.returned = append(a.returned, msg)
	if a.st != nil {
		// As the Monitor keeps it: one open alert per server.
		_, _ = a.st.OpenAlert(store.Alert{Kind: monitor.KindMasterReturned, ServerID: serverID, OpenedAt: time.Now(),
			Message: msg})
	}
}

func (a *fakeAlerts) QuarantineGrants(serverID int64, msg string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.grants = append(a.grants, msg)
	if a.st == nil {
		return
	}
	// As the Monitor keeps it: one open alert per server, "" closes it.
	open, err := a.st.GetOpenAlert(monitor.KindQuarantineGrants, serverID)
	switch {
	case msg == "" && err == nil:
		_ = a.st.CloseAlert(open.ID, time.Now())
	case msg != "" && err != nil:
		_, _ = a.st.OpenAlert(store.Alert{Kind: monitor.KindQuarantineGrants, ServerID: serverID, OpenedAt: time.Now(),
			Message: msg})
	}
}

func (a *fakeAlerts) lastReturned() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.returned) == 0 {
		return ""
	}
	return a.returned[len(a.returned)-1]
}

func (a *fakeAlerts) Forget(serverID int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.forgotten = append(a.forgotten, serverID)
}

func (a *fakeAlerts) forgot() []int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.forgotten)
}

func (a *fakeAlerts) JobFailed(serverID int64, jobID, kind, step, errText string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.failed = append(a.failed, fmt.Sprintf("%d %s %s %s", serverID, jobID, kind, step))
}

func (a *fakeAlerts) JobEnded(serverID int64, jobID string) {
	a.mu.Lock()
	a.ended = append(a.ended, fmt.Sprintf("%d %s", serverID, jobID))
	on := a.onEnded
	a.mu.Unlock()
	if on != nil {
		on(serverID, jobID)
	}
}

func (a *fakeAlerts) AgentNeedsUpgrade(serverID int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.upgrade = append(a.upgrade, serverID)
}

func (a *fakeAlerts) needsUpgrade() []int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.upgrade)
}

func (a *fakeAlerts) ReplicaChanged(serverID int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.changed = append(a.changed, serverID)
}

// changes is how often ReplicaChanged was called for serverID.
func (a *fakeAlerts) changes(serverID int64) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for _, id := range a.changed {
		if id == serverID {
			n++
		}
	}
	return n
}

func (a *fakeAlerts) lists() (failed, ended []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.failed), slices.Clone(a.ended)
}

type published struct {
	Event string
	Data  any
}

type env struct {
	t  *testing.T
	st *store.Store
	// dbPath is the store's file; a test opens it again to install a
	// trigger that checks the order of the Runner's writes.
	dbPath string
	hub    *hub.Hub
	box    *secrets.Box
	r      *Runner
	// mysqlCA signs the MySQL server certificates (Deps.MySQLCA).
	mysqlCA *ca.MySQLCA
	alerts  *fakeAlerts
	pubMu   sync.Mutex
	pubs    []published
	// seq is every command the fake agents received, as "name cmd", in
	// order (job.status polls left out).
	seqMu sync.Mutex
	seq   []string

	agents []*fakeAgent
	// health is the fake Monitor (Deps.Health); every agent's reports are
	// green for the gate (fakeHealth.green).
	health *fakeHealth
}

// testListener hands agent events to the Runner, as the panel's listener does.
type testListener struct{ r atomic.Pointer[Runner] }

func (l *testListener) OnOnline(int64)  {}
func (l *testListener) OnOffline(int64) {}
func (l *testListener) OnEvent(id int64, ev proto.Event) {
	if r := l.r.Load(); r != nil {
		r.HandleEvent(id, ev)
	}
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "panel.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	box, err := secrets.LoadOrCreate(filepath.Join(dir, "panel.key"))
	if err != nil {
		t.Fatal(err)
	}
	mysqlCA, err := ca.LoadOrCreateMySQLCA(dir)
	if err != nil {
		t.Fatal(err)
	}
	l := &testListener{}
	e := &env{t: t, st: st, dbPath: dbPath, hub: hub.New(l), box: box, alerts: &fakeAlerts{}, mysqlCA: mysqlCA,
		health: &fakeHealth{views: map[int64]monitor.View{}, st: st}}
	// The master's MySQL port is closed to the panel host (the gate's
	// master_port row): no test dials the network.
	closedPort := func(context.Context, string) bool { return false }
	e.r = New(Deps{Store: st, Hub: e.hub, Secrets: box, Publish: e.publish, Alerts: e.alerts,
		Logger: slog.New(slog.DiscardHandler), Now: time.Now, PublicHost: "203.0.113.7", MySQLCA: mysqlCA,
		Health: e.health, PortProbe: closedPort})
	e.r.offlineGrace = 300 * time.Millisecond
	e.r.connectWait = 50 * time.Millisecond
	e.r.pollEvery = 10 * time.Millisecond
	l.r.Store(e.r)
	t.Cleanup(func() {
		e.r.Close()
		for _, fa := range e.agents {
			fa.stopJobs()
		}
		st.Close()
	})
	return e
}

// startedJobs is how many agent jobs the agent started.
func (fa *fakeAgent) startedJobs() int {
	fa.mu.Lock()
	defer fa.mu.Unlock()
	return len(fa.started)
}

// lastJob is the id of the agent job started last.
func (fa *fakeAgent) lastJob() string {
	fa.mu.Lock()
	defer fa.mu.Unlock()
	if len(fa.started) == 0 {
		fa.t.Fatalf("%s started no agent job", fa.name)
	}
	return fa.started[len(fa.started)-1]
}

// stopJobs cancels the agent's jobs, so none outlives the test.
func (fa *fakeAgent) stopJobs() {
	fa.mu.Lock()
	ids := slices.Clone(fa.started)
	fa.mu.Unlock()
	for _, id := range ids {
		fa.jobs.Cancel(id)
	}
}

func (e *env) publish(event string, data any) {
	e.pubMu.Lock()
	e.pubs = append(e.pubs, published{event, data})
	e.pubMu.Unlock()
}

func (e *env) published(event string) int {
	e.pubMu.Lock()
	defer e.pubMu.Unlock()
	n := 0
	for _, p := range e.pubs {
		if p.Event == event {
			n++
		}
	}
	return n
}

// agent adds a paired server reachable at addr with a fake agent attached.
func (e *env) agent(name, addr string) *fakeAgent {
	e.t.Helper()
	srv, err := e.st.CreateServer(name)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.st.MarkPaired(srv.ID, "serial-"+name, addr); err != nil {
		e.t.Fatal(err)
	}
	fa := newFakeAgent(e.t, e, srv.ID, name)
	e.agents = append(e.agents, fa)
	e.health.markGreen(srv.ID)
	fa.scriptTLS()
	// The master's account list, read in the background: empty unless a
	// test scripts it.
	fa.reply("mysql.replicaAccounts", proto.ReplicaAccountsResult{})
	fa.attach()
	return fa
}

// fakeCAPath is where the fake agents keep the MySQL CA.
const fakeCAPath = "/var/lib/mysql/dbpanel-tls/mysql-ca.crt"

// scriptTLS scripts the MySQL certificate commands as an agent answers
// them: a CSR for a new P-256 key, an install that reads the certificate
// it was given, and the CA file's path.
func (fa *fakeAgent) scriptTLS() {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		fa.t.Fatal(err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: fa.name}}, key)
	if err != nil {
		fa.t.Fatal(err)
	}
	fa.reply("mysql.tlsRequest", proto.TLSRequestResult{Hostname: fa.name,
		CSRPEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}))})
	// installed: what a check_only answers, the last install.
	var mu sync.Mutex
	var installed *proto.TLSInstallResult
	fa.on("mysql.tlsInstall", func(raw json.RawMessage) (any, error) {
		var p proto.TLSInstallParams
		json.Unmarshal(raw, &p)
		mu.Lock()
		defer mu.Unlock()
		if p.CheckOnly {
			if installed == nil {
				return nil, &commands.ParamError{Msg: "sertifikat MySQL panel belum terpasang di server ini"}
			}
			return *installed, nil
		}
		block, _ := pem.Decode([]byte(p.CertPEM))
		if block == nil {
			return nil, &commands.ParamError{Msg: "bukan PEM"}
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, err
		}
		installed = &proto.TLSInstallResult{Serial: fmt.Sprintf("%032x", cert.SerialNumber), NotAfter: cert.NotAfter, Reloaded: true}
		return *installed, nil
	})
	fa.reply("mysql.tlsTrust", proto.TLSTrustResult{CAPath: fakeCAPath})
}

// parseCertPEM parses a PEM certificate.
func parseCertPEM(t *testing.T, s string) *x509.Certificate {
	t.Helper()
	block, _ := pem.Decode([]byte(s))
	if block == nil {
		t.Fatalf("not PEM: %q", s)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

func masterStatus() proto.MySQLStatus {
	return proto.MySQLStatus{Version: "8.4.3", Series: "8.4", ServerID: 1, ServerUUID: masterUUID, LogBin: true,
		GTIDMode: "ON", EnforceGTID: true, BinlogFormat: "ROW", GTIDExecuted: masterGTID, Port: 3306,
		BindAddress: "0.0.0.0", TLSAvailable: true}
}

var masterDBs = []proto.DatabaseInfo{{Name: "a", Bytes: 100}, {Name: "b", Bytes: 200}}

// connectedMaster is a server whose MySQL is connected with every grant.
func (e *env) connectedMaster(name string) *fakeAgent {
	fa := e.agent(name, "10.0.0.1")
	if err := e.st.SetInventory(store.Inventory{ServerID: fa.id, Connected: true, Version: "8.4.3", Series: "8.4",
		Databases: masterDBs, UpdatedAt: time.Now()}); err != nil {
		e.t.Fatal(err)
	}
	fa.reply("mysql.status", masterStatus())
	// The fresh read of the master's databases (enforceWipeOnly).
	fa.reply("mysql.inventory", proto.ConnectResult{Status: proto.MySQLStatus{Version: "8.4.3", Series: "8.4"}, Databases: masterDBs})
	fa.reply("mysql.createDumpUser", nil)
	fa.reply("mysql.dropUser", nil)
	fa.reply("mysql.sweepDumpUsers", proto.SweepDumpUsersResult{})
	scriptAccounts(fa)
	return fa
}

// giveCert records the panel's MySQL certificate on serverID.
func (e *env) giveCert(serverID int64) {
	e.t.Helper()
	if err := e.st.SetServerTLS(store.ServerTLS{ServerID: serverID, CertSerial: "01", NotAfter: time.Now().AddDate(2, 0, 0),
		InstalledAt: time.Now()}); err != nil {
		e.t.Fatal(err)
	}
}

// scriptSourceLogin scripts fa's login test: the master sees seen, the
// connection leaves from local, and a test account gets errno (0: it logs
// in).
func scriptSourceLogin(fa *fakeAgent, seen, local string, errno int) {
	fa.on("mysql.testSourceLogin", func(raw json.RawMessage) (any, error) {
		var p proto.TestSourceLoginParams
		json.Unmarshal(raw, &p)
		res := proto.TestSourceLoginResult{SeenHost: seen, LocalAddr: local, ServerUUID: masterUUID}
		switch {
		case p.TestUser == "":
		case errno == 0:
			res.TestOK = true
		default:
			res.TestErrno, res.TestError = errno, "Access denied"
		}
		return res, nil
	})
}

// readyMaster is a prepared master: inventory MasterReady, the panel's
// MySQL certificate and a topology with a sealed replication password whose
// login was made.
func (e *env) readyMaster(name string) (*fakeAgent, store.Topology) {
	e.t.Helper()
	fa, topo := e.masterWithoutCert(name)
	e.giveCert(fa.id)
	return fa, topo
}

// masterWithoutCert is readyMaster without the certificate record.
func (e *env) masterWithoutCert(name string) (*fakeAgent, store.Topology) {
	e.t.Helper()
	fa := e.connectedMaster(name)
	enc, err := e.box.Seal([]byte(replPW))
	if err != nil {
		e.t.Fatal(err)
	}
	topo, err := e.st.CreateTopology(fa.id, "dbpanel_cek", enc, "10.0.0.1", 3306)
	if err != nil {
		e.t.Fatal(err)
	}
	// After the topology, which clears MasterReady.
	if err := e.st.SetLoginConfirmed(topo.ID); err != nil {
		e.t.Fatal(err)
	}
	topo.LoginUnconfirmed = false
	inv, _ := e.st.GetInventory(fa.id)
	inv.MasterReady = true
	if err := e.st.SetInventory(inv); err != nil {
		e.t.Fatal(err)
	}
	return fa, topo
}

// replicaAgent is an empty target with MySQL installed whose preflight
// answers method, and whose every later step succeeds.
func (e *env) replicaAgent(name, method string) *fakeAgent {
	fa := e.agent(name, "10.0.0.2")
	scriptReplicaTarget(fa, name, method)
	return fa
}

// scriptReplicaTarget scripts fa's agent to answer a Buat replika onto it
// by method (clone or dump).
func scriptReplicaTarget(fa *fakeAgent, name, method string) {
	// A quarantined old master's rebuild is approved by root on it.
	fa.reply("mysql.rebuildApproval", proto.RebuildApprovalResult{Required: true, Approved: true, RemainingSec: 86000,
		AgeSec: 60, Source: "10.0.0.1:3306", Addr: "10.0.0.1"})
	fa.reply("mysql.endRebuildApproval", proto.EndRebuildApprovalResult{Ended: true})
	fa.reply("probe", proto.ProbeResult{Hostname: name, MySQL: proto.MySQLInfo{Installed: true, Version: "8.4.3"}})
	fa.reply("mysql.preflight", proto.PreflightResult{Worst: proto.CheckOK, Method: method,
		Checks: []proto.Check{{ID: "dedicated", Status: proto.CheckOK, Title: "Server replika khusus"}}})
	fa.on("mysql.configure", func(raw json.RawMessage) (any, error) {
		var p proto.ConfigureParams
		json.Unmarshal(raw, &p)
		return proto.ConfigureResult{NeedsRestart: true, ServerID: p.ServerID,
			RestartReasons: []string{"pengaturan replika berlaku setelah restart"}}, nil
	})
	fa.reply("mysql.restart", proto.RestartResult{TookMs: 5})
	fa.reply("mysql.setReadOnly", nil)
	fa.reply("mysql.ensureCheckAccount", proto.EnsureCheckAccountResult{Created: true, LoginOK: true})
	scriptSourceLogin(fa, "10.0.0.2", "10.0.0.2", 0)
	snapshot := func(m string) func(j *jobs.Job, _ json.RawMessage) (any, error) {
		return func(j *jobs.Job, _ json.RawMessage) (any, error) {
			j.Logf("info", "%s dari master dimulai", m)
			j.Progress(50, "menyalin")
			return proto.SnapshotResult{Method: m, Bytes: 300, GTIDExecuted: masterGTID}, nil
		}
	}
	fa.job("mysql.cloneFrom", snapshot("clone"))
	fa.job("mysql.dumpFrom", snapshot("dump"))
	fa.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Series: "8.4", ServerID: 77, ServerUUID: targetUUID})
	// START REPLICA answers what the last CHANGE REPLICATION SOURCE set:
	// the receiver connected, verifying the master's certificate when it
	// was asked to.
	var verify atomic.Bool
	fa.on("mysql.configureReplication", func(raw json.RawMessage) (any, error) {
		var p proto.ReplicationSourceParams
		json.Unmarshal(raw, &p)
		verify.Store(p.VerifyServerCert)
		return proto.ReplicaStatus{IORunning: "No", SQLRunning: "No"}, nil
	})
	fa.on("mysql.startReplica", func(json.RawMessage) (any, error) {
		return proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes", SSLVerifyServerCert: verify.Load()}, nil
	})
	fa.reply("mysql.waitSynced", proto.WaitSyncedResult{Synced: true, Executed: masterGTID,
		Status: proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes"}})
	fa.reply("mysql.stopReplica", nil)
	fa.reply("mysql.releaseRole", nil)
	fa.on("mysql.dropDatabases", func(raw json.RawMessage) (any, error) {
		var p proto.DropDatabasesParams
		json.Unmarshal(raw, &p)
		return proto.DropDatabasesResult{Dropped: p.Databases}, nil
	})
}

// waitJob waits until the job reaches status and returns it with its steps.
func (e *env) waitJob(id, status string) (store.Job, []store.JobStep) {
	e.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		j, steps, err := e.st.GetJob(id)
		if err != nil {
			e.t.Fatal(err)
		}
		if j.Status == status {
			return j, steps
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("job %s: status %s (step %d, error %q), want %s; steps %+v", id, j.Status, j.CurrentStep, j.Error, status, steps)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// waitFor polls cond for up to 10 s.
func (e *env) waitFor(what string, cond func() bool) {
	e.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			e.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (e *env) jobLog(id string) string {
	e.t.Helper()
	lines, err := e.st.JobLog(id, 0, 0)
	if err != nil {
		e.t.Fatal(err)
	}
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l.Message + "\n")
	}
	return b.String()
}

func stepStatuses(steps []store.JobStep) []string {
	out := make([]string, len(steps))
	for i, s := range steps {
		out[i] = s.Status
	}
	return out
}

func wantCmds(t *testing.T, who string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s commands:\n got %v\nwant %v", who, got, want)
	}
}

// greenGate gives the servers ids what makes every precondition row of the
// gate green, as a healthy rig holds it (Task 10: tests start from a green
// gate). Their agents' reports are green (fakeHealth.green: the role pin of
// the server's role, the clock of the report, performance_schema on, half
// of the disk free, a backup an hour old). In the store: the agent at the
// panel's version; the account dbpanel_admin@localhost on a connected
// inventory without one; on a topology master the panel's MySQL
// certificate and a backup folder; on a replica, replication verifying the
// master's certificate. Called by the rigs whose actions judge those rows
// (promote, rebuild).
func greenGate(t *testing.T, e *env, ids ...int64) {
	t.Helper()
	now := time.Now()
	for _, id := range ids {
		e.health.markGreen(id)
		srv, err := e.st.GetServer(id)
		if err != nil {
			t.Fatal(err)
		}
		if v := e.r.d.Version; v != "" && srv.AgentVersion != v {
			if err := e.st.UpdateProbe(id, proto.ProbeResult{Hostname: srv.Name}, v, now); err != nil {
				t.Fatal(err)
			}
		}
		if inv, err := e.st.GetInventory(id); err == nil && inv.Connected && inv.Account == "" {
			inv.Account = "dbpanel_admin@localhost"
			if err := e.st.SetInventory(inv); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := e.st.GetTopologyByMaster(id); err == nil {
			if _, err := e.st.GetServerTLS(id); errors.Is(err, store.ErrNotFound) {
				if err := e.st.SetServerTLS(store.ServerTLS{ServerID: id, CertSerial: fmt.Sprintf("%032x", id),
					NotAfter: now.AddDate(1, 0, 0), InstalledAt: now}); err != nil {
					t.Fatal(err)
				}
			}
			if srv.BackupDir == "" {
				if err := e.st.SetServerBackup(id, "/srv/backup", 0); err != nil {
					t.Fatal(err)
				}
			}
		}
		if _, err := e.st.GetReplicaByServer(id); err == nil {
			if err := e.st.SetReplicaTLSVerified(id, true); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// handlerFor is what cmd is scripted to do now.
func (fa *fakeAgent) handlerFor(cmd string) handler {
	fa.mu.Lock()
	defer fa.mu.Unlock()
	return fa.script[cmd]
}
