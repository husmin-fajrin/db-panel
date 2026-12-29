package web_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/grants"
	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const mysqlSecret = "Rahasia-MySQL-9x!" // must never show up in a page or log

// fakeOrch records the calls the UI makes. Connect and RefreshInventory
// store the inventory like the real orchestrator does.
type fakeOrch struct {
	// repair is the RepairOffer of each replica; one not listed needs none.
	repair map[int64]orchestrator.RepairOffer
	// owedNotes and unknownNotes are MasterAccountNotes of every topology.
	owedNotes, unknownNotes []string
	detached                orchestrator.DetachResult
	unproven                map[int64]bool
	st                      *store.Store
	requarantine            func(context.Context, int64) (proto.QuarantineResult, error)
	requarantined           []int64
	ack                     func(context.Context, int64) error
	acked                   []int64

	mu    sync.Mutex
	calls []string
	// delay is how long every call takes, as an agent that is slow to
	// answer (writedeadline_test.go).
	delay time.Duration
	// ctlWarn is what TakeControlWarning answers per server.
	ctlWarn  map[int64]string
	connects []proto.ConnectParams
	replicas []orchestrator.CreateReplicaParams

	// released is what StartReplica answers as the agent's release of a hold;
	// held what HeldView answers per server, heldErr its error.
	released bool
	held     map[int64]orchestrator.HeldView
	heldErr  error
	// heldNoRow is what HeldWithoutRow answers per server.
	heldNoRow map[int64]time.Time

	result proto.ConnectResult
	// results answers Connect and RefreshInventory per server instead of
	// result (the master and the replica hold different databases).
	results map[int64]proto.ConnectResult
	// refreshErr fails RefreshInventory of one server only.
	refreshErr map[int64]error
	resyncs    []orchestrator.ResyncParams // what StartResync received
	err        error                       // returned by every call when set
	nextID     string
	// superseded answers Superseded per job id; retryRefused RetryRefused.
	superseded   map[string]string
	retryRefused map[string]string
	// drops answers DropsData per job id; acks are what Approve and Retry
	// received, in order. Like the orchestrator, Approve and Retry refuse a
	// dropping job without ack.Confirmed.
	drops map[string]bool
	acks  []orchestrator.JobAck
	// confirms answers NeedsConfirm per job id, besides drops (a planned
	// promote not sent needs a confirmation and drops nothing).
	confirms map[string]bool
	// view is what PromoteView answers; promoteErr what StartPromote
	// refuses with; promotes the parameters StartPromote received.
	view       orchestrator.PromoteView
	promoteErr error
	promotes   []orchestrator.PromoteParams

	// The old master and the cutover (web_oldmaster_test.go):
	// connections and connErr answer Connections per server;
	// cutoverWarning is ConfirmCutover's warning; deleteErr and repointErr
	// what DeleteServer and RepointNow answer; salvageFiles what
	// SalvageList lists; chunks the file SalvageRead serves, one chunk per
	// call (endless repeats the last one without EOF); onRead runs before
	// each read.
	connections    map[int64]proto.ConnectionsResult
	connErr        map[int64]error
	cutoverWarning string
	deleteErr      error
	repointErr     error
	salvageFiles   []proto.SalvageFile
	chunks         [][]byte
	endless        bool
	onRead         func(offset int64)
	reads          int
	// connCalls and listCalls count Connections and SalvageList per
	// server.
	connCalls map[int64]int
	listCalls map[int64]int
	// approval and approvalErr answer RebuildApproval (the zero value: the
	// agent does not hold the server quarantined); approvalCalls counts it.
	approval      proto.RebuildApprovalResult
	approvalErr   error
	approvalCalls int
	// onStart runs in StartCreateReplica before it answers.
	onStart func()
	// gate answers Gate (nil: a gate with every row green, as a healthy
	// rig has); gateIns are the inputs it received. Gate is not in calls.
	gate    func(orchestrator.GateInput) (orchestrator.GateResult, error)
	gateIns []orchestrator.GateInput
	// "Buka kunci promote": unlockOffered answers UnlockLockOffered per
	// job; unlockJob and unlockSent UnlockLockJob; unlockOut and unlockErr
	// what UnlockPromoteLock answers.
	unlockOffered map[string]bool
	unlockJob     string
	unlockSent    bool
	unlockOut     orchestrator.UnlockOutcome
	unlockErr     error
	// detached answers DetachedPromoteText; settled records
	// SettleDetachedPromote.
	unprovenText   map[string]string
	unprovenServer int64 // DetachedUnproven
	settled        []int64
	// lockRecords answers LockRecords.
	lockRecords []orchestrator.LockRecord
	// claims answers OldMasterClaim per server (absent: not readable).
	claims map[int64]orchestrator.ClaimState
	// "Buka master": unsentBox answers UnsentDecision per job (absent:
	// no box), boxState UnsentBoxState; openOut and openErr what OpenMaster
	// answers.
	unsentBox map[string]orchestrator.UnsentBox
	boxState  map[string]bool
	openCount int // the count OpenMaster was posted with
	openOut   orchestrator.UnlockOutcome
	openErr   error
	// ContinueUnsent: the count and the backup tick it was posted with,
	// and what it answers.
	contCount  int
	contBackup bool
	contErr    error
	// SentBox: sentBox answers per job (absent: nothing), sentBoxErr the
	// error; ContinueSentConsent records its box, count and the error it
	// answers (contSentErr).
	sentBox     map[string]orchestrator.SentBoxView
	sentBoxErr  error
	contSentBox string
	contSentCnt int
	contSentErr error
	// cancelSentErr is what CancelSent answers.
	cancelSentErr error
	// oldOpened answers OldMasterOpened per job (P142).
	oldOpened map[string]bool
}

func (f *fakeOrch) OldMasterOpened(id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.oldOpened[id], nil
}

func (f *fakeOrch) Gate(in orchestrator.GateInput) (orchestrator.GateResult, error) {
	f.mu.Lock()
	f.gateIns = append(f.gateIns, in)
	g := f.gate
	f.mu.Unlock()
	if g == nil {
		return orchestrator.GateResult{}, nil
	}
	return g(in)
}

func (f *fakeOrch) record(call string) {
	f.mu.Lock()
	f.calls = append(f.calls, call)
	d := f.delay
	f.mu.Unlock()
	time.Sleep(d)
}

func (f *fakeOrch) callList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// resultFor is what the server's agent answers.
func (f *fakeOrch) resultFor(serverID int64) proto.ConnectResult {
	if r, ok := f.results[serverID]; ok {
		return r
	}
	return f.result
}

func (f *fakeOrch) storeInventory(serverID int64) error {
	res := f.resultFor(serverID)
	return f.st.SetInventory(store.Inventory{
		ServerID: serverID, Connected: true, Version: res.Status.Version, Series: res.Status.Series,
		Databases: res.Databases, MissingGrants: res.MissingGrants, Account: res.Account, UpdatedAt: time.Now(),
	})
}

func (f *fakeOrch) Connect(_ context.Context, serverID int64, p proto.ConnectParams) (proto.ConnectResult, error) {
	f.record(fmt.Sprintf("connect %d", serverID))
	f.mu.Lock()
	f.connects = append(f.connects, p)
	f.mu.Unlock()
	if f.err != nil {
		return proto.ConnectResult{}, f.err
	}
	return f.result, f.storeInventory(serverID)
}

func (f *fakeOrch) RefreshInventory(_ context.Context, serverID int64) (proto.ConnectResult, error) {
	f.record(fmt.Sprintf("refresh %d", serverID))
	if f.err != nil {
		return proto.ConnectResult{}, f.err
	}
	if err := f.refreshErr[serverID]; err != nil {
		return proto.ConnectResult{}, err
	}
	return f.resultFor(serverID), f.storeInventory(serverID)
}

func (f *fakeOrch) StartPrepareMaster(_ context.Context, serverID int64) (string, error) {
	f.record(fmt.Sprintf("prepare %d", serverID))
	if f.err != nil {
		return "", f.err
	}
	return f.nextID, nil
}

func (f *fakeOrch) StartCreateReplica(_ context.Context, p orchestrator.CreateReplicaParams) (string, error) {
	f.record(fmt.Sprintf("create-replica %d->%d", p.MasterServerID, p.TargetServerID))
	if p.RebuildOldMaster {
		f.decideApproval(p.Approval)
	}
	f.mu.Lock()
	f.replicas = append(f.replicas, p)
	onStart := f.onStart
	f.mu.Unlock()
	if onStart != nil {
		onStart()
	}
	if f.err != nil {
		return "", f.err
	}
	return f.nextID, nil
}

func (f *fakeOrch) StartAddDatabases(_ context.Context, serverID int64, dbs []string) (string, error) {
	f.record(fmt.Sprintf("add-databases %d %s", serverID, strings.Join(dbs, ",")))
	if f.err != nil {
		return "", f.err
	}
	return f.nextID, nil
}

func (f *fakeOrch) StartRemoveDatabases(_ context.Context, serverID int64, dbs []string, dropData bool) (string, error) {
	f.record(fmt.Sprintf("remove-databases %d %s drop=%t", serverID, strings.Join(dbs, ","), dropData))
	if f.err != nil {
		return "", f.err
	}
	return f.nextID, nil
}

func (f *fakeOrch) StartResync(_ context.Context, p orchestrator.ResyncParams) (string, error) {
	f.record(fmt.Sprintf("resync %d %s force=%t", p.ServerID, strings.Join(p.WipeList, ","), p.ForceDump))
	f.mu.Lock()
	f.resyncs = append(f.resyncs, p)
	f.mu.Unlock()
	if f.err != nil {
		return "", f.err
	}
	return f.nextID, nil
}

func (f *fakeOrch) StopReplica(_ context.Context, id int64) error {
	f.record(fmt.Sprintf("stop-replica %d", id))
	return f.err
}
func (f *fakeOrch) StartReplica(_ context.Context, id int64) (bool, error) {
	f.record(fmt.Sprintf("start-replica %d", id))
	f.mu.Lock()
	released := f.released
	f.mu.Unlock()
	return released && f.err == nil, f.err
}

// HeldView answers what held scripts for the server (the zero value: not
// held).
func (f *fakeOrch) MasterAccountNotes(int64) (owed, unknown []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.owedNotes, f.unknownNotes
}

func (f *fakeOrch) RepairOffer(rep store.Replica) (orchestrator.RepairOffer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if o, ok := f.repair[rep.ServerID]; ok {
		return o, nil
	}
	return orchestrator.RepairOffer{State: orchestrator.RepairNotNeeded}, nil
}

func (f *fakeOrch) StartRepairLink(_ context.Context, id int64, user string) (string, error) {
	f.record(fmt.Sprintf("repair %d %s", id, user))
	if f.err != nil {
		return "", f.err
	}
	return f.nextID, nil
}

func (f *fakeOrch) HeldView(id int64) (orchestrator.HeldView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.held[id], f.heldErr
}
func (f *fakeOrch) HeldWithoutRow(id int64) (time.Time, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	at, ok := f.heldNoRow[id]
	return at, ok
}
func (f *fakeOrch) Relock(_ context.Context, id int64) error {
	f.record(fmt.Sprintf("relock %d", id))
	return f.err
}
func (f *fakeOrch) UnlockMaster(_ context.Context, id int64) error {
	f.record(fmt.Sprintf("unlock-master %d", id))
	return f.err
}

// TakeControlWarning gives the warning set in ctlWarn, once.
func (f *fakeOrch) TakeControlWarning(id int64) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	w := f.ctlWarn[id]
	delete(f.ctlWarn, id)
	return w
}
func (f *fakeOrch) DetachReplica(_ context.Context, id int64) (orchestrator.DetachResult, error) {
	f.record(fmt.Sprintf("detach %d", id))
	return f.detached, f.err
}

func (f *fakeOrch) PromoteCandidateUnproven(id int64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.unproven[id]
}

// DeleteServer deletes the server from the store like the orchestrator.
func (f *fakeOrch) DeleteServer(_ context.Context, id int64) error {
	f.record(fmt.Sprintf("delete-server %d", id))
	if f.err != nil {
		return f.err
	}
	if f.deleteErr != nil {
		return f.deleteErr
	}
	return f.st.DeleteServer(id)
}

func (f *fakeOrch) StartMySQLTLS(_ context.Context, serverID int64) (string, error) {
	f.record(fmt.Sprintf("mysql-tls %d", serverID))
	if f.err != nil {
		return "", f.err
	}
	return f.nextID, nil
}

func (f *fakeOrch) Approve(id string, ack orchestrator.JobAck) error {
	return f.jobAck("approve "+id, id, ack)
}
func (f *fakeOrch) Retry(id string, ack orchestrator.JobAck) error {
	return f.jobAck("retry "+id, id, ack)
}
func (f *fakeOrch) Cancel(id string) error { f.record("cancel " + id); return f.err }

// decideApproval is the orchestrator's read of the approval a rebuild
// decides on, handed to seen.
func (f *fakeOrch) decideApproval(seen *orchestrator.ApprovalSeen) {
	if seen == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	*seen = orchestrator.ApprovalSeen{Read: f.approvalErr == nil, Result: f.approval}
}

func (f *fakeOrch) jobAck(call, id string, ack orchestrator.JobAck) error {
	f.record(call)
	f.decideApproval(ack.Approval)
	f.mu.Lock()
	f.acks = append(f.acks, ack)
	needs := f.drops[id] || f.confirms[id]
	f.mu.Unlock()
	if needs && !ack.Confirmed {
		return orchestrator.ErrJobNeedsConfirm
	}
	return f.err
}

func (f *fakeOrch) DropsData(id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.drops[id], nil
}

func (f *fakeOrch) NeedsConfirm(id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.drops[id] || f.confirms[id], nil
}
func (f *fakeOrch) PromoteView(_ context.Context, masterServerID int64) (orchestrator.PromoteView, error) {
	f.record(fmt.Sprintf("promote-view %d", masterServerID))
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.view, f.err
}

func (f *fakeOrch) PromoteViewShared(_ context.Context, masterServerID int64) (orchestrator.PromoteView, error) {
	f.record(fmt.Sprintf("promote-view-shared %d", masterServerID))
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.view, f.err
}

// PromoteMode is the mode of view; not in calls (no agent call).
func (f *fakeOrch) PromoteMode(int64) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.view.Mode
}

func (f *fakeOrch) StartPromote(_ context.Context, p orchestrator.PromoteParams) (string, error) {
	f.record(fmt.Sprintf("promote %d %d %s", p.MasterServerID, p.CandidateServerID, p.Mode))
	f.mu.Lock()
	defer f.mu.Unlock()
	f.promotes = append(f.promotes, p)
	if f.err != nil {
		return "", f.err
	}
	if f.promoteErr != nil {
		return "", f.promoteErr
	}
	return f.nextID, nil
}

// ConfirmCutover clears cutover_pending in the store like the
// orchestrator.
func (f *fakeOrch) ConfirmCutover(topologyID int64) (string, error) {
	f.record(fmt.Sprintf("confirm-cutover %d", topologyID))
	if f.err != nil {
		return "", f.err
	}
	if err := f.st.SetCutoverPending(topologyID, false); err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cutoverWarning, nil
}

func (f *fakeOrch) DeleteUnquarantined(_ context.Context, id int64) error {
	f.record(fmt.Sprintf("delete-unquarantined %d", id))
	return f.err
}

func (f *fakeOrch) RepointNow(_ context.Context, id int64) error {
	f.record(fmt.Sprintf("repoint %d", id))
	if f.repointErr != nil {
		return f.repointErr
	}
	return f.err
}

func (f *fakeOrch) StartLeftover(_ context.Context, id int64) (string, error) {
	f.record(fmt.Sprintf("leftover %d", id))
	if f.err != nil {
		return "", f.err
	}
	return f.nextID, nil
}

func (f *fakeOrch) RequarantineOldMaster(ctx context.Context, id int64) (proto.QuarantineResult, error) {
	f.requarantined = append(f.requarantined, id)
	if f.requarantine != nil {
		return f.requarantine(ctx, id)
	}
	return proto.QuarantineResult{Applied: true, StartLocked: true}, nil
}

func (f *fakeOrch) AcknowledgeOpen(ctx context.Context, id int64) error {
	f.acked = append(f.acked, id)
	if f.ack != nil {
		return f.ack(ctx, id)
	}
	return nil
}

func (f *fakeOrch) StartSalvage(_ context.Context, id int64) (string, error) {
	f.record(fmt.Sprintf("salvage %d", id))
	if f.err != nil {
		return "", f.err
	}
	return f.nextID, nil
}

func (f *fakeOrch) RebuildApproval(context.Context, int64) (proto.RebuildApprovalResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.approvalCalls++
	if f.approvalErr != nil {
		return proto.RebuildApprovalResult{}, f.approvalErr
	}
	return f.approval, nil
}

func (f *fakeOrch) Connections(_ context.Context, id int64) (proto.ConnectionsResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.connCalls == nil {
		f.connCalls = map[int64]int{}
	}
	f.connCalls[id]++
	if err := f.connErr[id]; err != nil {
		return proto.ConnectionsResult{}, err
	}
	return f.connections[id], nil
}

func (f *fakeOrch) SalvageList(_ context.Context, id int64) ([]proto.SalvageFile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listCalls == nil {
		f.listCalls = map[int64]int{}
	}
	f.listCalls[id]++
	return append([]proto.SalvageFile(nil), f.salvageFiles...), f.err
}

func (f *fakeOrch) SalvageRead(_ context.Context, id int64, name string, offset int64) (proto.SalvageReadResult, error) {
	f.record(fmt.Sprintf("salvage-read %d %s %d", id, name, offset))
	f.mu.Lock()
	hook := f.onRead
	f.mu.Unlock()
	if hook != nil {
		hook(offset)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return proto.SalvageReadResult{}, f.err
	}
	var size int64
	for _, c := range f.chunks {
		size += int64(len(c))
	}
	i := f.reads
	f.reads++
	if f.endless {
		return proto.SalvageReadResult{Data: f.chunks[0], Size: 1 << 40}, nil
	}
	if i >= len(f.chunks) {
		return proto.SalvageReadResult{EOF: true, Size: size}, nil
	}
	return proto.SalvageReadResult{Data: f.chunks[i], EOF: i == len(f.chunks)-1, Size: size}, nil
}

func (f *fakeOrch) SalvageDelete(_ context.Context, id int64, name string) error {
	f.record(fmt.Sprintf("salvage-delete %d %s", id, name))
	return f.err
}

func (f *fakeOrch) Superseded(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.superseded[id]
}

func (f *fakeOrch) DetachedUnproven(serverID int64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return serverID == f.unprovenServer
}

func (f *fakeOrch) DetachedPromoteText(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.unprovenText[id]
}

func (f *fakeOrch) SettleDetachedPromote(_ context.Context, masterID int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settled = append(f.settled, masterID)
}

func (f *fakeOrch) RetryRefused(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.retryRefused[id]
}

func (f *fakeOrch) UnlockPromoteLock(_ context.Context, id string) (orchestrator.UnlockOutcome, error) {
	f.record("unlock-lock " + id)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.unlockErr != nil {
		return 0, f.unlockErr
	}
	if f.unlockOut == 0 {
		return orchestrator.UnlockOpened, nil
	}
	return f.unlockOut, nil
}

func (f *fakeOrch) UnlockLockOffered(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.unlockOffered[id]
}

func (f *fakeOrch) UnsentDecision(_ context.Context, id string) (orchestrator.UnsentBox, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.unsentBox[id], nil
}

func (f *fakeOrch) SentBox(_ context.Context, id string) (orchestrator.SentBoxView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sentBox[id], f.sentBoxErr
}

func (f *fakeOrch) ContinueSentConsent(_ context.Context, id, actor string, consented int, box string) error {
	f.record("continue-sent " + id + " by " + actor)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.contSentBox, f.contSentCnt = box, consented
	return f.contSentErr
}

func (f *fakeOrch) CancelSent(_ context.Context, id, actor string) error {
	f.record("cancel-sent " + id + " by " + actor)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cancelSentErr
}

func (f *fakeOrch) UnsentBoxState(id string) (box, known bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	box, known = f.boxState[id]
	return box, known
}

func (f *fakeOrch) OpenMaster(_ context.Context, id, actor string, consented int) (orchestrator.UnlockOutcome, error) {
	f.record("open-master " + id + " by " + actor)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.openCount = consented
	if f.openErr != nil {
		return 0, f.openErr
	}
	if f.openOut == 0 {
		return orchestrator.UnlockOpened, nil
	}
	return f.openOut, nil
}

func (f *fakeOrch) ContinueUnsent(_ context.Context, id, actor string, consented int, backupAck bool) error {
	f.record("continue-promote " + id + " by " + actor)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.contCount, f.contBackup = consented, backupAck
	return f.contErr
}

func (f *fakeOrch) UnlockLockJob(int64) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.unlockJob, f.unlockSent, nil
}

func (f *fakeOrch) OldMasterClaim(_ context.Context, id int64) orchestrator.ClaimState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.claims[id]
}

func (f *fakeOrch) LockRecords(int64) ([]orchestrator.LockRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.lockRecords), nil
}

// syncBuffer is a log sink safe for concurrent writes.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// newMySQLEnv is newEnv with a fake orchestrator and a captured log.
func newMySQLEnv(t *testing.T) (*env, *fakeOrch, *syncBuffer) {
	t.Helper()
	f := &fakeOrch{nextID: "0123456789abcdef0123456789abcdef"}
	logs := &syncBuffer{}
	e := newEnv(t, func(d *web.Deps) {
		f.st = d.Store
		d.Orchestrator = f
		d.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	return e, f, logs
}

// pairedOnline creates a paired server with a live agent connection.
func (e *env) pairedOnline(t *testing.T, name string) store.Server {
	t.Helper()
	srv, err := e.st.CreateServer(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.MarkPaired(srv.ID, "serial-"+name, "10.0.0."+fmt.Sprint(srv.ID)); err != nil {
		t.Fatal(err)
	}
	e.hub.Attach(srv.ID, fakeConn{})
	return srv
}

// makeMaster gives srv a topology and a ready inventory with dbs.
func (e *env) makeMaster(t *testing.T, srv store.Server, dbs ...proto.DatabaseInfo) store.Topology {
	t.Helper()
	topo, err := e.st.CreateTopology(srv.ID, "dbpanel_cek", nil, "10.0.0.1", 3306)
	if err != nil {
		t.Fatal(err)
	}
	// After the topology, which clears MasterReady.
	if err := e.st.SetInventory(store.Inventory{ServerID: srv.ID, Connected: true, Version: "8.0.39",
		Series: "8.0", Databases: dbs, MasterReady: true, UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	return topo
}

func wantNoBody(t *testing.T, rec *httptest.ResponseRecorder, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if strings.Contains(rec.Body.String(), s) {
			t.Errorf("body contains %q; body:\n%s", s, rec.Body.String())
		}
	}
}

func wantLocation(t *testing.T, rec *httptest.ResponseRecorder, loc string) {
	t.Helper()
	if got := rec.Header().Get("Location"); got != loc {
		t.Errorf("Location = %q, want %q", got, loc)
	}
}

func wantCalls(t *testing.T, f *fakeOrch, want ...string) {
	t.Helper()
	if got := f.callList(); !reflect.DeepEqual(got, want) {
		t.Errorf("orchestrator calls = %q, want %q", got, want)
	}
}

var shopDatabases = []proto.DatabaseInfo{
	{Name: "toko", Bytes: 1536 << 20, Tables: 12},
	{Name: "gudang", Bytes: 300 << 20, Tables: 4},
}

func TestConnectMySQLFormPostsAndShowsDatabases(t *testing.T) {
	e, f, logs := newMySQLEnv(t)
	c := e.cookie()
	srv := e.pairedOnline(t, "db-utama")

	// Not connected yet: the form, with a password field that is never
	// filled in or remembered.
	rec := e.do("GET", "/servers/1", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `action="/servers/1/mysql/connect"`, `name="user"`, `name="host"`,
		`type="password" name="password" autocomplete="off"`, "Kosongkan untuk memakai socket lokal (disarankan)", "Hubungkan MySQL")

	// A refused login: the error as the orchestrator said it, the user name
	// kept, the password neither shown nor logged.
	f.err = errors.New("MySQL menolak login: akses ditolak untuk admin")
	form := url.Values{"user": {"admin"}, "password": {mysqlSecret}, "host": {""}}
	rec = e.do("POST", "/servers/1/mysql/connect", form, c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, "MySQL menolak login: akses ditolak untuk admin", `value="admin"`)
	wantNoBody(t, rec, mysqlSecret)

	// Without a user name nothing is sent to the agent.
	rec = e.do("POST", "/servers/1/mysql/connect", url.Values{"user": {""}, "password": {mysqlSecret}}, c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, "Nama pengguna MySQL wajib diisi")
	wantNoBody(t, rec, mysqlSecret)

	f.err = nil
	f.result = proto.ConnectResult{Status: proto.MySQLStatus{Version: "8.0.39", Series: "8.0"}, Databases: shopDatabases}
	rec = e.do("POST", "/servers/1/mysql/connect", form, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/servers/1?pesan=terhubung")
	wantNoBody(t, rec, mysqlSecret)
	f.mu.Lock()
	connects := append([]proto.ConnectParams(nil), f.connects...)
	f.mu.Unlock()
	// An empty host stays empty: the agent then uses the local socket.
	want := proto.ConnectParams{User: "admin", Password: mysqlSecret, Host: "", ConsentRequired: true}
	if len(connects) != 2 || connects[1] != want {
		t.Errorf("connect params = %+v, want twice %+v", connects, want)
	}

	rec = e.do("GET", "/servers/1?pesan=terhubung", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "MySQL berhasil dihubungkan", "8.0.39", "toko", "1.5 GB", "gudang", "300.0 MB",
		`action="/servers/1/mysql/refresh"`, "Segarkan",
		`action="/servers/1/prepare-master"`, "Siapkan sebagai master", "Hubungkan ulang")
	wantNoBody(t, rec, mysqlSecret)

	rec = e.do("POST", "/servers/1/mysql/refresh", url.Values{}, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/servers/1?pesan=disegarkan")
	wantCalls(t, f, "connect 1", "connect 1", "refresh 1")

	if strings.Contains(logs.String(), mysqlSecret) {
		t.Errorf("password in the log:\n%s", logs.String())
	}
	if _, err := e.st.GetInventory(srv.ID); err != nil {
		t.Errorf("inventory not stored: %v", err)
	}
}

func TestConnectMySQLShowsMissingGrants(t *testing.T) {
	e, f, _ := newMySQLEnv(t)
	c := e.cookie()
	e.pairedOnline(t, "db-utama")
	grant := "GRANT RELOAD, REPLICATION CLIENT ON *.* TO 'admin'@'localhost'"
	f.result = proto.ConnectResult{Status: proto.MySQLStatus{Version: "8.4.2", Series: "8.4"},
		Databases: shopDatabases, MissingGrants: []string{grant}, Account: "admin@localhost"}
	form := url.Values{"user": {"admin"}, "password": {mysqlSecret}, "host": {"10.1.1.5"}}
	wantCode(t, e.do("POST", "/servers/1/mysql/connect", form, c), http.StatusSeeOther)
	// A typed host goes to the agent as typed.
	f.mu.Lock()
	connects := append([]proto.ConnectParams(nil), f.connects...)
	f.mu.Unlock()
	if want := (proto.ConnectParams{User: "admin", Password: mysqlSecret, Host: "10.1.1.5", ConsentRequired: true}); len(connects) != 1 || connects[0] != want {
		t.Errorf("connect params = %+v, want %+v", connects, want)
	}

	rec := e.do("GET", "/servers/1", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "8.4.2", "toko", template.HTMLEscapeString(grant), "Segarkan")
	// Not preparable until the grants are there.
	wantNoBody(t, rec, `action="/servers/1/prepare-master"`, mysqlSecret)

	// A replica is never offered as a master either.
	f.result.MissingGrants = nil
	wantCode(t, e.do("POST", "/servers/1/mysql/refresh", url.Values{}, c), http.StatusSeeOther)
	if err := e.st.SetServerRole(1, store.RoleReplica); err != nil {
		t.Fatal(err)
	}
	wantNoBody(t, e.do("GET", "/servers/1", nil, c), `action="/servers/1/prepare-master"`)
}

func TestPrepareMasterStartsJob(t *testing.T) {
	e, f, _ := newMySQLEnv(t)
	c := e.cookie()
	e.pairedOnline(t, "db-utama")
	if err := e.st.SetInventory(store.Inventory{ServerID: 1, Connected: true, Version: "8.0.39",
		Databases: shopDatabases, UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}

	// The first preparation takes a light token (TestFirstPrepareMasterNeedsConfirm).
	rec := e.do("POST", "/servers/1/prepare-master", withToken(t, e, url.Values{}, web.ActPrepareMaster, "server", 1), c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/jobs/"+f.nextID)

	f.err = errors.New("server ini sudah menjalankan pekerjaan lain")
	rec = e.do("POST", "/servers/1/prepare-master", withToken(t, e, url.Values{}, web.ActPrepareMaster, "server", 1), c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, "server ini sudah menjalankan pekerjaan lain")
	wantCalls(t, f, "prepare 1", "prepare 1")

	wantCode(t, e.do("POST", "/servers/99/prepare-master", url.Values{}, c), http.StatusNotFound)
}

func TestNewReplicaFormListsEligibleServersAndDatabases(t *testing.T) {
	e, _, _ := newMySQLEnv(t)
	c := e.cookie()
	master := e.pairedOnline(t, "db-master")
	e.pairedOnline(t, "db-calon") // 2: eligible
	e.st.CreateServer("db-belum") // 3: not paired
	off, _ := e.st.CreateServer("db-mati")
	e.st.MarkPaired(off.ID, "serial-mati", "10.0.0.4") // 4: offline
	busy := e.pairedOnline(t, "db-replika-lain")       // 5: already a replica
	topo := e.makeMaster(t, master, shopDatabases...)
	if _, err := e.st.AddReplica(topo.ID, busy.ID, []string{"toko"}); err != nil {
		t.Fatal(err)
	}

	// Not a master yet: the server page instead.
	rec := e.do("GET", "/masters/2", nil, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/servers/2")

	rec = e.do("GET", "/masters/1", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "db-master", "8.0.39", "toko", "1.5 GB", "db-replika-lain", `href="/replicas/5"`, ">Sedang dibuat<",
		`href="/masters/1/replicas/new"`, "Buat replika")

	rec = e.do("GET", "/masters/1/replicas/new", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `action="/masters/1/replicas"`, `<option value="2">db-calon`,
		`name="databases" value="toko" checked`, `name="databases" value="gudang" checked`,
		"1.5 GB", "300.0 MB", `name="force_dump"`, "Paksa dump", `name="confirm_wipe"`, "Saya mengerti",
		"Server tujuan harus server replika khusus: seluruh MySQL di server itu dikunci hanya-baca "+
			"(read_only + super_read_only) dan semua database lamanya dibuang. Aplikasi lain di server itu tidak bisa menulis.")
	for _, v := range []string{`<option value="1"`, `<option value="3"`, `<option value="4"`, `<option value="5"`} {
		wantNoBody(t, rec, v)
	}

	rec = e.do("GET", "/replicas/5", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "db-replika-lain", "toko", `href="/masters/1"`, "Tambah database", "Lepas database")
	wantCode(t, e.do("GET", "/replicas/2", nil, c), http.StatusNotFound)
}

func TestCreateReplicaPostsSelectedDatabases(t *testing.T) {
	e, f, _ := newMySQLEnv(t)
	c := e.cookie()
	master := e.pairedOnline(t, "db-master")
	e.pairedOnline(t, "db-calon")  // 2: eligible
	e.st.CreateServer("db-belum")  // 3: not paired
	e.pairedOnline(t, "db-target") // 4: made a master below
	e.makeMaster(t, master, append(shopDatabases, proto.DatabaseInfo{Name: "toko-online", Bytes: 4 << 20})...)
	if err := e.st.SetServerRole(4, store.RoleMaster); err != nil {
		t.Fatal(err)
	}

	// Names as MySQL allows them, such as toko-online, are offered and checked.
	wantBody(t, e.do("GET", "/masters/1/replicas/new", nil, c), `name="databases" value="toko-online" checked`)

	post := func(form url.Values) *httptest.ResponseRecorder {
		return e.do("POST", "/masters/1/replicas", withToken(t, e, form, web.ActCreateReplica, "master", 1), c)
	}
	ok := url.Values{"target": {"2"}, "databases": {"toko", "toko-online"}, "force_dump": {"1"}, "confirm_wipe": {"1"}}

	// Refused before the orchestrator is asked.
	bad := []struct {
		change func(url.Values)
		msg    string
	}{
		{func(v url.Values) { v.Del("confirm_wipe") }, "Replika belum dibuat: centang kotak persetujuan"},
		{func(v url.Values) { v.Del("databases") }, "Pilih minimal satu database untuk direplikasi."},
		{func(v url.Values) { v["databases"] = []string{"toko", "x;DROP"} }, "Database x;DROP tidak ada di master"},
		{func(v url.Values) { v["databases"] = []string{"hilang"} }, "Database hilang tidak ada di master"},
		{func(v url.Values) { v.Del("target") }, "Pilih server tujuan replika terlebih dahulu."},
		// Not offered by the form: the master itself, unpaired, with a role, unknown.
		{func(v url.Values) { v.Set("target", "1") }, "Server tujuan tidak memenuhi syarat"},
		{func(v url.Values) { v.Set("target", "3") }, "Server tujuan tidak memenuhi syarat"},
		{func(v url.Values) { v.Set("target", "4") }, "Server tujuan tidak memenuhi syarat"},
		{func(v url.Values) { v.Set("target", "99") }, "Server tujuan tidak memenuhi syarat"},
	}
	for _, b := range bad {
		form := url.Values{}
		for k, v := range ok {
			form[k] = append([]string(nil), v...)
		}
		b.change(form)
		rec := post(form)
		wantCode(t, rec, http.StatusBadRequest)
		wantBody(t, rec, b.msg)
	}
	wantCalls(t, f)

	rec := post(ok)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/jobs/"+f.nextID)
	want := orchestrator.CreateReplicaParams{MasterServerID: 1, TargetServerID: 2,
		Databases: []string{"toko", "toko-online"}, ForceDump: true, ConfirmWipe: true}
	f.mu.Lock()
	got := append([]orchestrator.CreateReplicaParams(nil), f.replicas...)
	f.mu.Unlock()
	if len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Errorf("create replica params = %+v, want %+v", got, want)
	}

	// The orchestrator's refusal comes back on the form.
	f.err = errors.New("server tujuan sudah berperan sebagai master")
	rec = post(ok)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, "server tujuan sudah berperan sebagai master", `action="/masters/1/replicas"`)
}

// newTestJob stores a job of kind on server 1 with the given steps.
func newTestJob(t *testing.T, st *store.Store, id, kind string, steps ...string) {
	t.Helper()
	if err := st.CreateJob(store.Job{ID: id, Kind: kind, ServerID: 1, CreatedAt: time.Now()}, steps); err != nil {
		t.Fatal(err)
	}
}

const (
	waitingJob = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	failedJob  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func TestJobDetailShowsStepsAndButtons(t *testing.T) {
	e, _, _ := newMySQLEnv(t)
	c := e.cookie()
	e.pairedOnline(t, "db-utama")
	now := time.Now()
	restartMsg := "MySQL perlu dimulai ulang. bind-address akan diubah; pastikan firewall membatasi port 3306."
	newTestJob(t, e.st, waitingJob, orchestrator.KindPrepareMaster, "Periksa master", "Mulai ulang MySQL", "Verifikasi")
	e.st.SetStep(waitingJob, 0, store.StepDone, "", now)
	e.st.SetStep(waitingJob, 1, store.StepWaiting, restartMsg, now)
	if err := e.st.UpdateJob(waitingJob, store.JobWaiting, 1, "", now); err != nil {
		t.Fatal(err)
	}
	e.st.AppendJobLog(waitingJob, "info", "Pemeriksaan <b>selesai</b>", now)

	rec := e.do("GET", "/jobs/"+waitingJob, nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "Siapkan master", "db-utama", "Periksa master", "Mulai ulang MySQL", "Verifikasi",
		">Selesai<", ">Menunggu persetujuan<", ">Antre<", template.HTMLEscapeString(restartMsg),
		"Pemeriksaan &lt;b&gt;selesai&lt;/b&gt;",
		`action="/jobs/`+waitingJob+`/approve"`, "Setujui &amp; lanjutkan",
		`action="/jobs/`+waitingJob+`/cancel"`, "Batalkan",
		`x-data="jobLive" data-job-id="`+waitingJob+`"`)
	wantNoBody(t, rec, "/retry", "Ulangi dari tahap ini", "<b>selesai")

	newTestJob(t, e.st, failedJob, orchestrator.KindCreateReplica, "Periksa master", "Salin data")
	e.st.SetStep(failedJob, 0, store.StepDone, "", now)
	e.st.SetStep(failedJob, 1, store.StepFailed, "disk penuh", now)
	if err := e.st.UpdateJob(failedJob, store.JobFailed, 1, "disk penuh", now); err != nil {
		t.Fatal(err)
	}
	rec = e.do("GET", "/jobs/"+failedJob, nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "Buat replika", ">Gagal<", "disk penuh",
		`action="/jobs/`+failedJob+`/retry"`, "Ulangi dari tahap ini")
	wantNoBody(t, rec, "/approve", "Setujui", "/cancel")

	wantCode(t, e.do("GET", "/jobs/cccccccccccccccccccccccccccccccc", nil, c), http.StatusNotFound)
	wantCode(t, e.do("GET", "/jobs/bukan-id", nil, c), http.StatusNotFound)

	rec = e.do("GET", "/jobs", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `href="/jobs/`+waitingJob+`"`, `href="/jobs/`+failedJob+`"`, "Menunggu persetujuan", "Gagal", "db-utama")
}

func TestJobStatusLabels(t *testing.T) {
	for status, want := range map[string]string{
		store.JobQueued: "Antre", store.StepPending: "Antre",
		store.JobRunning: "Berjalan", store.JobWaiting: "Menunggu persetujuan",
		store.JobSucceeded: "Selesai", store.StepDone: "Selesai",
		store.JobFailed: "Gagal", store.JobCanceled: "Dibatalkan",
		store.StepSkipped: "Dilewati", "aneh": "aneh",
		store.ReplicaCreating: "Sedang dibuat", store.ReplicaReady: "Siap", // ReplicaFailed is JobFailed
		store.ReplicaChanging: "Sedang diubah", store.ReplicaAttention: "Perlu perhatian",
	} {
		if got := web.StatusLabel(status); got != want {
			t.Errorf("StatusLabel(%q) = %q, want %q", status, got, want)
		}
	}
}

func TestJobApproveRetryCancelPost(t *testing.T) {
	e, f, _ := newMySQLEnv(t)
	c := e.cookie()
	e.pairedOnline(t, "db-utama")
	newTestJob(t, e.st, waitingJob, orchestrator.KindPrepareMaster, "Periksa master")

	// Setujui of a prepare_master is the master restart: a light token
	// (TestApproveMasterRestartNeedsConfirm).
	approveForm := func() url.Values { return withToken(t, e, url.Values{}, "job_approve:"+waitingJob, "job", 1) }
	for _, action := range []string{"approve", "retry", "cancel"} {
		form := url.Values{}
		if action == "approve" {
			form = approveForm()
		}
		rec := e.do("POST", "/jobs/"+waitingJob+"/"+action, form, c)
		wantCode(t, rec, http.StatusSeeOther)
		wantLocation(t, rec, "/jobs/"+waitingJob)
	}
	wantCalls(t, f, "approve "+waitingJob, "retry "+waitingJob, "cancel "+waitingJob)

	f.err = errors.New("pekerjaan tidak sedang menunggu persetujuan")
	rec := e.do("POST", "/jobs/"+waitingJob+"/approve", approveForm(), c)
	wantCode(t, rec, http.StatusConflict)
	wantBody(t, rec, "pekerjaan tidak sedang menunggu persetujuan", "Periksa master")

	// Unknown jobs and cross-site posts never reach the orchestrator.
	f.err = nil
	n := len(f.callList())
	wantCode(t, e.do("POST", "/jobs/cccccccccccccccccccccccccccccccc/approve", url.Values{}, c), http.StatusNotFound)
	req := httptest.NewRequest("POST", "/jobs/"+waitingJob+"/cancel", nil)
	req.Header.Set("Origin", "http://evil.example")
	req.AddCookie(c)
	rec = httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	wantCode(t, rec, http.StatusForbidden)
	if len(f.callList()) != n {
		t.Errorf("orchestrator called: %q", f.callList()[n:])
	}
}

func TestJobsListRequiresLogin(t *testing.T) {
	e, f, _ := newMySQLEnv(t)
	for _, p := range []string{"/jobs", "/jobs/" + waitingJob, "/masters/1", "/masters/1/replicas/new", "/replicas/1",
		"/replicas/1/databases"} {
		rec := e.do("GET", p, nil, nil)
		wantCode(t, rec, http.StatusSeeOther)
		if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/login?next=") {
			t.Errorf("%s: Location = %q", p, loc)
		}
	}
	for _, p := range []string{"/servers/1/mysql/connect", "/servers/1/mysql/refresh", "/servers/1/prepare-master",
		"/masters/1/replicas", "/jobs/" + waitingJob + "/approve", "/replicas/1/databases/add",
		"/replicas/1/databases/remove"} {
		rec := e.do("POST", p, url.Values{"password": {mysqlSecret}}, nil)
		wantCode(t, rec, http.StatusSeeOther)
	}
	wantCalls(t, f)
}

// TestMySQLPagesAreCSPSafe: the new pages carry no inline script, event
// handler, javascript: URL or inline style, and never the MySQL password.
func TestMySQLPagesAreCSPSafe(t *testing.T) {
	e, f, _ := newMySQLEnv(t)
	c := e.cookie()
	master := e.pairedOnline(t, "db-master")
	rep := e.pairedOnline(t, "db-replika")
	e.pairedOnline(t, "db-calon")
	f.result = proto.ConnectResult{Status: proto.MySQLStatus{Version: "8.0.39"}, Databases: shopDatabases,
		MissingGrants: []string{"GRANT RELOAD ON *.* TO 'admin'@'%'"}, Account: "admin@%"}
	wantCode(t, e.do("POST", "/servers/3/mysql/connect",
		url.Values{"user": {"admin"}, "password": {mysqlSecret}}, c), http.StatusSeeOther)
	topo := e.makeMaster(t, master, shopDatabases...)
	if _, err := e.st.AddReplica(topo.ID, rep.ID, nil); err != nil {
		t.Fatal(err)
	}
	subset := e.pairedOnline(t, "db-replika-sebagian")
	if _, err := e.st.AddReplica(topo.ID, subset.ID, []string{"toko"}); err != nil {
		t.Fatal(err)
	}
	e.st.SetReplicaState(subset.ID, store.ReplicaReady, "")
	newTestJob(t, e.st, waitingJob, orchestrator.KindPrepareMaster, "Periksa master")
	e.st.AppendJobLog(waitingJob, "info", `<script>alert(1)</script>`, time.Now())

	inline := regexp.MustCompile(`(?i)<script(?:\s[^>]*)?>[^<]|\son[a-z]+=|javascript:|\sstyle=`)
	for _, p := range []string{"/", "/servers/1", "/servers/2", "/servers/3", "/masters/1", "/masters/1/replicas/new",
		"/replicas/2", "/replicas/4", "/replicas/4/databases", "/jobs", "/jobs/" + waitingJob} {
		rec := e.do("GET", p, nil, c)
		wantCode(t, rec, http.StatusOK)
		if m := inline.FindString(rec.Body.String()); m != "" {
			t.Errorf("GET %s has inline script/handler/style %q", p, m)
		}
		wantNoBody(t, rec, mysqlSecret)
	}
	rec := e.do("GET", "/", nil, c)
	// One topology (no tabs) with its two replicas, and the job listed.
	wantBody(t, rec, `href="/jobs"`, "Pekerjaan", `href="/masters/1/replicas/new"`, `href="/replicas/2"`, `href="/replicas/4"`,
		">0/2<", `href="/jobs/`+waitingJob+`"`)
	wantNoBody(t, rec, `role="tablist"`)
}

// subsetReplica makes server 1 a master with dbs and server 2 a ready
// replica of it following follow (none = all).
func (e *env) subsetReplica(t *testing.T, follow []string, dbs ...proto.DatabaseInfo) {
	t.Helper()
	master := e.pairedOnline(t, "db-master")
	rep := e.pairedOnline(t, "db-replika")
	topo := e.makeMaster(t, master, dbs...)
	if _, err := e.st.AddReplica(topo.ID, rep.ID, follow); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetReplicaState(rep.ID, store.ReplicaReady, ""); err != nil {
		t.Fatal(err)
	}
}

func TestReplicaDatabasesPageHiddenForAll(t *testing.T) {
	e, f, _ := newMySQLEnv(t)
	c := e.cookie()
	e.subsetReplica(t, nil, shopDatabases...)

	rec := e.do("GET", "/replicas/2", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "semua")
	wantNoBody(t, rec, "/replicas/2/databases", "Tambah database", "Lepas database")

	rec = e.do("GET", "/replicas/2/databases", nil, c)
	wantCode(t, rec, http.StatusNotFound)
	wantBody(t, rec, "replika ini mengikuti semua database")
	for _, p := range []string{"/replicas/2/databases/add", "/replicas/2/databases/remove"} {
		rec := e.do("POST", p, url.Values{"databases": {"toko"}}, c)
		wantCode(t, rec, http.StatusNotFound)
		wantBody(t, rec, "replika ini mengikuti semua database")
	}
	// Not a replica at all.
	wantCode(t, e.do("GET", "/replicas/1/databases", nil, c), http.StatusNotFound)
	wantCode(t, e.do("GET", "/replicas/9/databases", nil, c), http.StatusNotFound)
	wantCalls(t, f)
}

var archiveDatabases = append([]proto.DatabaseInfo{{Name: "arsip", Bytes: 2 << 20}}, shopDatabases...)

func TestReplicaDatabasesPageListsAndPosts(t *testing.T) {
	e, f, logs := newMySQLEnv(t)
	c := e.cookie()
	e.subsetReplica(t, []string{"gudang", "toko"}, archiveDatabases...)

	rec := e.do("GET", "/replicas/2", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `href="/replicas/2/databases#tambah"`, `href="/replicas/2/databases#lepas"`, "Tambah database", "Lepas database")
	wantNoBody(t, rec, "disabled>Tambah database", "disabled>Lepas database")

	rec = e.do("GET", "/replicas/2/databases", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "db-replika", "db-master", "arsip", "2.0 MB", ">Diikuti<", ">Tidak diikuti<",
		`action="/replicas/2/databases/add"`, `action="/replicas/2/databases/remove"`,
		`name="drop_data"`, "Hapus datanya juga di replika",
		`x-data="removeDatabases"`, `<dialog`, `class="modal"`)
	body := rec.Body.String()
	addForm, removeForm, _ := strings.Cut(body[strings.Index(body, `action="/replicas/2/databases/add"`):],
		`action="/replicas/2/databases/remove"`)
	if !strings.Contains(addForm, `name="databases" value="arsip"`) || strings.Contains(addForm, `value="toko"`) ||
		strings.Contains(addForm, `value="gudang"`) {
		t.Errorf("add form offers the wrong databases:\n%s", addForm)
	}
	if !strings.Contains(removeForm, `name="databases" value="toko"`) || !strings.Contains(removeForm, `name="databases" value="gudang"`) ||
		strings.Contains(removeForm, `value="arsip"`) {
		t.Errorf("remove form offers the wrong databases:\n%s", removeForm)
	}

	// Both need a confirmation token.
	post := func(path string, form url.Values) *httptest.ResponseRecorder {
		action := web.ActAddDatabases
		if strings.HasSuffix(path, "/remove") {
			action = web.ActRemoveDatabases
		}
		return e.do("POST", path, withToken(t, e, form, action, "replica", 2), c)
	}
	bad := []struct {
		path string
		form url.Values
		msg  string
	}{
		{"/replicas/2/databases/add", url.Values{}, "Pilih minimal satu database."},
		{"/replicas/2/databases/add", url.Values{"databases": {"toko"}}, "Database toko sudah diikuti replika ini"},
		{"/replicas/2/databases/add", url.Values{"databases": {"hilang"}}, "Database hilang tidak ada di master"},
		{"/replicas/2/databases/add", url.Values{"databases": {"x;DROP"}}, "Database x;DROP tidak ada di master"},
		{"/replicas/2/databases/remove", url.Values{}, "Pilih minimal satu database."},
		{"/replicas/2/databases/remove", url.Values{"databases": {"arsip"}}, "Database arsip tidak diikuti replika ini"},
		{"/replicas/2/databases/remove", url.Values{"databases": {"toko", "gudang"}, "drop_data": {"1"},
			"confirm_name": {"db-replika"}}, "Lepas semua database tidak didukung; hapus replika"},
	}
	for _, b := range bad {
		rec := post(b.path, b.form)
		wantCode(t, rec, http.StatusBadRequest)
		wantBody(t, rec, b.msg, `action="/replicas/2/databases/add"`)
	}
	wantCalls(t, f)

	rec = post("/replicas/2/databases/add", url.Values{"databases": {"arsip"}})
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/jobs/"+f.nextID)
	rec = post("/replicas/2/databases/remove", url.Values{"databases": {"gudang"}, "drop_data": {"1"}, "confirm_name": {"db-replika"}})
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/jobs/"+f.nextID)
	rec = post("/replicas/2/databases/remove", url.Values{"databases": {"toko"}})
	wantCode(t, rec, http.StatusSeeOther)
	wantCalls(t, f, "add-databases 2 arsip", "remove-databases 2 gudang drop=true", "remove-databases 2 toko drop=false")
	if !strings.Contains(logs.String(), "replica databases add started") {
		t.Errorf("log lacks the start line:\n%s", logs.String())
	}

	// The orchestrator's refusal is shown on the page.
	f.err = errors.New("server ini masih punya pekerjaan yang belum selesai")
	rec = post("/replicas/2/databases/add", url.Values{"databases": {"arsip"}})
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, "server ini masih punya pekerjaan yang belum selesai")
	f.err = nil

	// A replica that is not ready shows no forms and takes no post.
	e.st.SetReplicaState(2, store.ReplicaChanging, "")
	n := len(f.callList())
	rec = e.do("GET", "/replicas/2/databases", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "Sedang diubah", "hanya bisa diubah saat replika berstatus Siap")
	wantNoBody(t, rec, `action="/replicas/2/databases/add"`, `action="/replicas/2/databases/remove"`)
	rec = e.do("GET", "/replicas/2", nil, c)
	wantBody(t, rec, "Tambah database", "disabled")
	wantNoBody(t, rec, `href="/replicas/2/databases`)
	rec = post("/replicas/2/databases/add", url.Values{"databases": {"arsip"}})
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, "hanya bisa diubah saat replika berstatus Siap")
	if len(f.callList()) != n {
		t.Errorf("orchestrator called: %q", f.callList()[n:])
	}

	// A replica whose last change failed can be changed again; its error shows.
	const lastErr = "gagal saat Salin database baru: disk penuh"
	e.st.SetReplicaState(2, store.ReplicaAttention, lastErr)
	rec = e.do("GET", "/replicas/2", nil, c)
	wantBody(t, rec, "Perlu perhatian", lastErr, `href="/replicas/2/databases#tambah"`)
	wantNoBody(t, rec, "disabled>Tambah database", "disabled>Lepas database")
	rec = e.do("GET", "/replicas/2/databases", nil, c)
	wantBody(t, rec, "Perlu perhatian", lastErr, `action="/replicas/2/databases/add"`, `action="/replicas/2/databases/remove"`)
	wantNoBody(t, rec, "hanya bisa diubah")
	rec = post("/replicas/2/databases/add", url.Values{"databases": {"arsip"}})
	wantCode(t, rec, http.StatusSeeOther)
	wantCalls(t, f, "add-databases 2 arsip", "remove-databases 2 gudang drop=true", "remove-databases 2 toko drop=false",
		"add-databases 2 arsip", "add-databases 2 arsip")
}

// Without the master's inventory the page says so instead of offering nothing.
func TestReplicaDatabasesPageWithoutMasterInventory(t *testing.T) {
	e, f, _ := newMySQLEnv(t)
	c := e.cookie()
	master := e.pairedOnline(t, "db-master")
	rep := e.pairedOnline(t, "db-replika")
	topo, err := e.st.CreateTopology(master.ID, "dbpanel_cek", nil, "10.0.0.1", 3306)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.AddReplica(topo.ID, rep.ID, []string{"gudang", "toko"}); err != nil {
		t.Fatal(err)
	}
	e.st.SetReplicaState(rep.ID, store.ReplicaReady, "")

	const msg = "database master belum ada; hubungkan MySQL master dulu"
	rec := e.do("GET", "/replicas/2/databases", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, msg, `action="/replicas/2/databases/remove"`)
	wantNoBody(t, rec, "Master belum punya database pengguna", "Semua database master sudah diikuti")
	rec = e.do("POST", "/replicas/2/databases/add",
		withToken(t, e, url.Values{"databases": {"arsip"}}, web.ActAddDatabases, "replica", 2), c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, msg)
	wantCalls(t, f)
}

// A replica that needs attention after a failed change is a working
// replica: the create-replica form does not offer it for re-creation.
func TestAttentionReplicaNotOfferedForCreate(t *testing.T) {
	e, _, _ := newMySQLEnv(t)
	c := e.cookie()
	e.subsetReplica(t, []string{"toko"}, shopDatabases...)
	failed := e.pairedOnline(t, "db-gagal") // 3: an earlier create failed
	topo, err := e.st.GetTopologyByMaster(1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.AddReplica(topo.ID, failed.ID, nil); err != nil {
		t.Fatal(err)
	}
	e.st.SetReplicaState(failed.ID, store.ReplicaFailed, "disk penuh")
	e.st.SetReplicaState(2, store.ReplicaAttention, "dibatalkan saat Salin database baru")

	rec := e.do("GET", "/masters/1/replicas/new", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `<option value="3">db-gagal`)
	wantNoBody(t, rec, `<option value="2"`)
}

func TestChangeDatabasesJobLabels(t *testing.T) {
	e, _, _ := newMySQLEnv(t)
	c := e.cookie()
	e.pairedOnline(t, "db-master")
	rep := e.pairedOnline(t, "db-replika")
	for _, j := range []struct {
		id, kind, params, step string
	}{
		{waitingJob, orchestrator.KindAddDatabases, `{"master_server_id":1,"databases":["toko"],"change_databases":["arsip"]}`,
			"Menunggu replika menyusul"},
		{failedJob, orchestrator.KindRemoveDatabases,
			`{"master_server_id":1,"databases":["arsip","toko"],"change_databases":["arsip"],"drop_data":true}`, "Kecilkan filter"},
	} {
		if err := e.st.CreateJob(store.Job{ID: j.id, Kind: j.kind, ServerID: rep.ID, ParamsJSON: j.params}, []string{j.step}); err != nil {
			t.Fatal(err)
		}
	}
	rec := e.do("GET", "/jobs/"+waitingJob, nil, c)
	wantBody(t, rec, "Tambah database", "Menunggu replika menyusul", `href="/masters/1"`, "Database ditambahkan", "arsip")
	wantNoBody(t, rec, "dihapus di replika", "toko")
	rec = e.do("GET", "/jobs/"+failedJob, nil, c)
	wantBody(t, rec, "Lepas database", "Kecilkan filter", "Database dilepas", "arsip (datanya dihapus di replika)")
}

// TestJobLogAfterEndpoint: GET /jobs/{id}/log?after=<id> answers the lines
// after that id as JSON, at most 500, so the job page can fill the gap an
// SSE reconnect left. It needs a session and a valid job and after.
func TestJobLogAfterEndpoint(t *testing.T) {
	e, _, _ := newMySQLEnv(t)
	c := e.cookie()
	e.pairedOnline(t, "db-utama")
	newTestJob(t, e.st, waitingJob, orchestrator.KindPrepareMaster, "Periksa master")
	now := time.Now().UTC().Truncate(time.Second)
	var ids []int64
	for i, m := range []string{"satu", "dua <b>", "tiga"} {
		id, err := e.st.AppendJobLog(waitingJob, []string{"info", "warn", "error"}[i], m, now)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	type line struct {
		ID      int64     `json:"id"`
		TS      time.Time `json:"ts"`
		Level   string    `json:"level"`
		Message string    `json:"message"`
	}
	get := func(after string) []line {
		t.Helper()
		rec := e.do("GET", "/jobs/"+waitingJob+"/log?after="+after, nil, c)
		wantCode(t, rec, http.StatusOK)
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Fatalf("Content-Type = %q", ct)
		}
		var out []line
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out == nil {
			t.Fatalf("body %q: %v", rec.Body.String(), err)
		}
		return out
	}
	got := get(fmt.Sprint(ids[0]))
	want := []line{{ids[1], now, "warn", "dua <b>"}, {ids[2], now, "error", "tiga"}}
	if len(got) != len(want) {
		t.Fatalf("lines after %d = %+v", ids[0], got)
	}
	for i := range want {
		if got[i].ID != want[i].ID || !got[i].TS.Equal(want[i].TS) || got[i].Level != want[i].Level || got[i].Message != want[i].Message {
			t.Fatalf("line %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	if got := get(fmt.Sprint(ids[2])); len(got) != 0 {
		t.Fatalf("lines after the last = %+v", got)
	}
	if got := get("0"); len(got) != 3 {
		t.Fatalf("lines after 0 = %d", len(got))
	}
	for range 600 {
		if _, err := e.st.AppendJobLog(waitingJob, "info", "x", now); err != nil {
			t.Fatal(err)
		}
	}
	if got := get("0"); len(got) != 500 || got[0].ID != ids[0] {
		t.Fatalf("lines after 0 = %d (first %d), want the oldest 500", len(got), got[0].ID)
	}

	for _, bad := range []string{"", "abc", "-1"} {
		wantCode(t, e.do("GET", "/jobs/"+waitingJob+"/log?after="+bad, nil, c), http.StatusBadRequest)
	}
	wantCode(t, e.do("GET", "/jobs/cccccccccccccccccccccccccccccccc/log?after=0", nil, c), http.StatusNotFound)
	if rec := e.do("GET", "/jobs/"+waitingJob+"/log?after=0", nil, nil); rec.Code == http.StatusOK ||
		strings.Contains(rec.Body.String(), "satu") {
		t.Fatalf("without a session: %d %q", rec.Code, rec.Body.String())
	}
}

// TestJobLogCutMarkedForReplay: a job page whose log was cut at
// jobLogMaxLines marks its log data-log-cut="true" (app.js then does not
// replay missed lines past the cap) and shows the notice; an uncut page
// carries the cap for app.js and keeps the notice hidden.
func TestJobLogCutMarkedForReplay(t *testing.T) {
	e, _, _ := newMySQLEnv(t)
	c := e.cookie()
	e.pairedOnline(t, "db-utama")
	newTestJob(t, e.st, waitingJob, orchestrator.KindPrepareMaster, "Periksa master")
	now := time.Now()
	add := func(n int) {
		for range n {
			if _, err := e.st.AppendJobLog(waitingJob, "info", "baris", now); err != nil {
				t.Fatal(err)
			}
		}
	}
	add(3)
	rec := e.do("GET", "/jobs/"+waitingJob, nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `data-job-log data-log-max="5000">`, `data-log-cut-notice hidden>`)
	wantNoBody(t, rec, `data-log-cut="true"`)

	add(5000)
	rec = e.do("GET", "/jobs/"+waitingJob, nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `data-job-log data-log-max="5000" data-log-cut="true">`,
		`data-log-cut-notice>Log terlalu panjang`)
	wantNoBody(t, rec, `data-log-cut-notice hidden`)
}

func TestMySQLTLSButtonNeedsToken(t *testing.T) {
	e, f, _ := newMySQLEnv(t)
	c := e.cookie()
	srv := e.pairedOnline(t, "db-utama")
	if err := e.st.SetInventory(store.Inventory{ServerID: srv.ID, Connected: true, Version: "8.0.39",
		Databases: shopDatabases, UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}

	rec := e.do("GET", "/servers/1", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "Sertifikat MySQL", "Belum ada sertifikat MySQL dari panel", `action="/servers/1/mysql-tls"`,
		`data-confirm-action="mysql_tls" data-confirm-kind="server" data-confirm-id="1"`, "Pasang sertifikat MySQL")

	// Without a token: refused, nothing started.
	rec = e.do("POST", "/servers/1/mysql-tls", url.Values{}, c)
	wantCode(t, rec, http.StatusForbidden)
	wantCalls(t, f)
	// A token for another action does not do.
	rec = e.do("POST", "/servers/1/mysql-tls", withToken(t, e, url.Values{}, web.ActPrepareMasterAgain, "server", 1), c)
	wantCode(t, rec, http.StatusForbidden)
	wantCalls(t, f)

	rec = e.do("POST", "/servers/1/mysql-tls", withToken(t, e, url.Values{}, web.ActMySQLTLS, "server", 1), c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/jobs/"+f.nextID)
	wantCalls(t, f, "mysql-tls 1")

	f.err = errors.New("server ini masih punya pekerjaan yang belum selesai")
	rec = e.do("POST", "/servers/1/mysql-tls", withToken(t, e, url.Values{}, web.ActMySQLTLS, "server", 1), c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, "server ini masih punya pekerjaan yang belum selesai")

	// Installed: the page shows the serial number and the expiry.
	notAfter := time.Date(2028, 11, 4, 9, 0, 0, 0, time.UTC)
	if err := e.st.SetServerTLS(store.ServerTLS{ServerID: srv.ID, CertSerial: "0a1b2c3d4e5f60718293a4b5c6d7e8f9",
		NotAfter: notAfter, InstalledAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	rec = e.do("GET", "/servers/1", nil, c)
	wantBody(t, rec, "0a1b2c3d4e5f60718293a4b5c6d7e8f9", notAfter.Local().Format("02-01-2006 15:04"), "Pasang sertifikat MySQL")
	wantNoBody(t, rec, "Belum ada sertifikat MySQL dari panel")
}

// TestNoOperatorTextSaysPerketat: the old name "Perketat" is said nowhere an
// operator reads: no template, no string literal in the panel's non-test Go
// code (comments do not count; a "+"-joined chain of literals is checked as a
// whole), and no line of README.md.
func TestNoOperatorTextSaysPerketat(t *testing.T) {
	const old = "perketat"
	has := func(s string) bool { return strings.Contains(strings.ToLower(s), old) }
	var found []string

	err := filepath.WalkDir("../../../web/templates", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(b), "\n") {
			if has(line) {
				found = append(found, fmt.Sprintf("%s:%d: %s", p, i+1, strings.TrimSpace(line)))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	readme, err := os.ReadFile("../../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range strings.Split(string(readme), "\n") {
		if has(line) {
			found = append(found, fmt.Sprintf("README.md:%d: %s", i+1, strings.TrimSpace(line)))
		}
	}

	// literalChain returns the joined value of e when e is a string
	// literal or a "+" chain made only of string literals.
	var literalChain func(e ast.Expr) (string, bool)
	literalChain = func(e ast.Expr) (string, bool) {
		switch x := e.(type) {
		case *ast.BasicLit:
			if x.Kind != token.STRING {
				return "", false
			}
			s, err := strconv.Unquote(x.Value)
			return s, err == nil
		case *ast.ParenExpr:
			return literalChain(x.X)
		case *ast.BinaryExpr:
			if x.Op != token.ADD {
				return "", false
			}
			l, ok := literalChain(x.X)
			if !ok {
				return "", false
			}
			r, ok := literalChain(x.Y)
			return l + r, ok
		}
		return "", false
	}
	fset := token.NewFileSet()
	goFiles := 0
	err = filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return err
		}
		goFiles++
		f, err := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.BasicLit:
				if x.Kind == token.STRING && has(x.Value) {
					found = append(found, fmt.Sprintf("%s: %s", fset.Position(x.Pos()), x.Value))
				}
			case *ast.BinaryExpr:
				if s, ok := literalChain(x); ok && has(s) {
					found = append(found, fmt.Sprintf("%s: %q", fset.Position(x.Pos()), s))
					return false // the chain's own literals would repeat it
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if goFiles < 50 {
		t.Fatalf("walked only %d Go files under internal/panel", goFiles)
	}
	if len(found) > 0 {
		t.Errorf("operator text still says %q:\n%s", "Perketat", strings.Join(found, "\n"))
	}
}

// TestRemoveDatabasesDropNeedsTypedName (spec 5.6): dropping the data of
// released databases needs the replica's name typed besides the token;
// releasing them without dropping does not. The dialog's button asks for
// the name only while "Hapus datanya juga" is ticked.
func TestRemoveDatabasesDropNeedsTypedName(t *testing.T) {
	e, f, _ := newMySQLEnv(t)
	c := e.cookie()
	e.subsetReplica(t, []string{"gudang", "toko"}, archiveDatabases...)

	rec := e.do("GET", "/replicas/2/databases", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `data-server-name="db-replika"`, `:data-confirm-name="confirmName"`)
	wantNoBody(t, rec, `data-confirm-name="db-replika"`)

	post := func(form url.Values) *httptest.ResponseRecorder {
		return e.do("POST", "/replicas/2/databases/remove", withToken(t, e, form, web.ActRemoveDatabases, "replica", 2), c)
	}
	for _, name := range []string{"", "db-replik", "DB-REPLIKA"} {
		form := url.Values{"databases": {"gudang"}, "drop_data": {"1"}}
		if name != "" {
			form.Set("confirm_name", name)
		}
		rec := post(form)
		wantCode(t, rec, http.StatusBadRequest)
		wantBody(t, rec, "Nama server tidak cocok", `action="/replicas/2/databases/remove"`)
	}
	wantCalls(t, f)

	wantCode(t, post(url.Values{"databases": {"gudang"}}), http.StatusSeeOther)
	wantCode(t, post(url.Values{"databases": {"gudang"}, "drop_data": {"1"}, "confirm_name": {"db-replika"}}), http.StatusSeeOther)
	wantCalls(t, f, "remove-databases 2 gudang drop=false", "remove-databases 2 gudang drop=true")
}

// TestApproveAddExistingTypedNames (spec 5.6, R-058): the approval of an
// add_databases whose databases already exist on the replica asks, in its
// dialog, for each name typed (confirm_db[], escaped) behind a job_approve
// token; the names reach the orchestrator, whose refusal is a 400.
func TestApproveAddExistingTypedNames(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	const id = "4444444444444444444444444444444a"
	storeJob(t, e.st, id, orchestrator.KindAddDatabases, 2,
		`{"master_server_id":1,"change_databases":["rekap","x<y>"],"wait_reason":"add_existing","add_existing":["rekap","x<y>"]}`,
		store.JobWaiting, "Menunggu replika menyusul")
	f.drops = map[string]bool{id: true}

	rec := e.do("GET", "/jobs/"+id, nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `x-data="confirmApproval"`, "Ya, buang dan salin dari master", `action="/jobs/`+id+`/approve"`,
		`data-confirm-action="job_approve:`+id+`" data-confirm-kind="job" data-confirm-id="2" data-confirm-danger="1"`,
		"Ketik nama database rekap", "Ketik nama database x&lt;y&gt;</span>", "Nama tidak lazim: &#34;x&lt;y&gt;&#34; (nama tidak lazim)")
	wantNoBody(t, rec, "x<y>")
	if n := strings.Count(rec.Body.String(), `name="confirm_db[]"`); n != 2 {
		t.Fatalf("%d confirm_db[] inputs, want 2:\n%s", n, rec.Body.String())
	}
	if n := strings.Count(rec.Body.String(), `name="confirm_db[]" form="form-setujui" class="input w-full" autocomplete="off" required>`); n != 2 {
		t.Fatalf("%d required confirm_db[] inputs of the approve form, want 2", n)
	}

	// Without the token nothing reaches the orchestrator.
	rec = e.do("POST", "/jobs/"+id+"/approve", withShown(e, id, url.Values{"confirm_db[]": {"rekap", "x<y>"}}), c)
	wantCode(t, rec, http.StatusForbidden)
	wantCalls(t, f)

	approve := func(typed ...string) *httptest.ResponseRecorder {
		form := withToken(t, e, url.Values{"confirm_db[]": typed}, "job_approve:"+id, "job", 2)
		return e.do("POST", "/jobs/"+id+"/approve", form, c)
	}
	f.err = orchestrator.ErrAddExistingNames
	rec = approve("rekap")
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, "Nama database yang diketik tidak cocok dengan daftar; ketik nama setiap database persis")
	if ack := f.lastAck(t); !ack.Confirmed || !slices.Equal(ack.TypedDatabases, []string{"rekap"}) {
		t.Fatalf("ack = %+v", ack)
	}
	f.err = nil
	rec = approve("rekap", "x<y>")
	wantCode(t, rec, http.StatusSeeOther)
	if ack := f.lastAck(t); !ack.Confirmed || !slices.Equal(ack.TypedDatabases, []string{"rekap", "x<y>"}) {
		t.Fatalf("ack = %+v", ack)
	}
}

// TestMissingGrantsBannerOnQuarantined (T21): on a quarantined server the
// missing-grants banner points to grant-admin, without the GRANT block (an
// operator runs no SQL there); other roles keep the GRANT block.
func TestMissingGrantsBannerOnQuarantined(t *testing.T) {
	e, _, _ := newMySQLEnv(t)
	c := e.cookie()
	srv := e.pairedOnline(t, "db-lama")
	grant := "GRANT RELOAD, REPLICATION CLIENT ON *.* TO 'admin'@'localhost'"
	if err := e.st.SetInventory(store.Inventory{ServerID: srv.ID, Connected: true, Version: "8.4.2", Series: "8.4",
		Databases: shopDatabases, MissingGrants: []string{grant}, Account: "admin@localhost", UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	const t21 = "Akun admin MySQL ini kurang hak. Jalankan di server ini: sudo dbpanel agent grant-admin, lalu klik Segarkan."
	const old = "Jalankan perintah berikut di MySQL server ini (sebagai root)"

	rec := e.do("GET", "/servers/1", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, old, template.HTMLEscapeString(grant))
	wantNoBody(t, rec, "sudo dbpanel agent grant-admin")

	if err := e.st.SetServerRole(srv.ID, store.RoleQuarantined); err != nil {
		t.Fatal(err)
	}
	rec = e.do("GET", "/servers/1", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, t21)
	wantNoBody(t, rec, old, template.HTMLEscapeString(grant), "GRANT RELOAD")
}

// TestServerPageUnknownGrantsT28 (R-192): the missing-grants box shows only
// the statements the panel builds from a strict parse of the agent's
// items, quoted from the inventory account, each once; when any item is
// dropped, one T28 line, and nothing of the dropped items. With every item
// dropped the box still names the way out (T28, the Segarkan button).
func TestServerPageUnknownGrantsT28(t *testing.T) {
	e, _, _ := newMySQLEnv(t)
	c := e.cookie()
	srv := e.pairedOnline(t, "db-utama")
	const good = "GRANT RELOAD ON *.* TO 'admin'@'localhost'"
	const t28 = "Agent melaporkan hak yang kurang dalam bentuk yang tidak dikenal panel, jadi perintahnya tidak ditampilkan. Klik Segarkan; bila tetap begini, perbarui agent server ini."
	evil := []string{
		good + "; DROP DATABASE toko",
		good + "\n\\! sh -c id",
		"GRANT RELOAD\u202e ON *.* TO 'admin'@'localhost'",
		"GRANT SUPER ON *.* TO 'admin'@'localhost'",
		"GRANT RELOAD ON *.* TO 'mallory'@'%'",
	}
	page := func(account string, items []string) string {
		t.Helper()
		if err := e.st.SetInventory(store.Inventory{ServerID: srv.ID, Connected: true, Version: "8.4.2", Series: "8.4",
			Databases: shopDatabases, MissingGrants: items, Account: account, UpdatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		rec := e.do("GET", "/servers/1", nil, c)
		wantCode(t, rec, http.StatusOK)
		return rec.Body.String()
	}
	noEvil := func(what, body string) {
		t.Helper()
		for _, bad := range []string{"DROP DATABASE", `\!`, "\u202e", "SUPER", "mallory"} {
			if strings.Contains(body, bad) || strings.Contains(body, template.HTMLEscapeString(bad)) {
				t.Errorf("%s: page shows the agent's %q", what, bad)
			}
		}
	}
	esc := template.HTMLEscapeString(good)

	// Every item parses: the statements, once each, and no T28.
	body := page("admin@localhost", []string{good, good})
	if n := strings.Count(body, esc+";"); n != 1 {
		t.Errorf("all good: statement shown %d times, want 1", n)
	}
	if strings.Contains(body, t28) {
		t.Error("all good: T28 shown")
	}

	// Some dropped: the panel's statement once, T28 once.
	body = page("admin@localhost", append([]string{good, evil[0], good}, evil[1:]...))
	if n := strings.Count(body, esc+";"); n != 1 {
		t.Errorf("some dropped: statement shown %d times, want 1", n)
	}
	if n := strings.Count(body, t28); n != 1 {
		t.Errorf("some dropped: T28 shown %d times, want 1", n)
	}
	noEvil("some dropped", body)

	// All dropped (also: no account, an account the panel cannot quote):
	// T28 once, no GRANT block, and the Segarkan button.
	for _, c := range []struct {
		account string
		items   []string
	}{{"admin@localhost", evil}, {"", []string{good}}} {
		body = page(c.account, c.items)
		if n := strings.Count(body, t28); n != 1 {
			t.Errorf("all dropped (%q): T28 shown %d times, want 1", c.account, n)
		}
		if strings.Contains(body, "GRANT ") || strings.Contains(body, "Jalankan perintah berikut di MySQL server ini") {
			t.Errorf("all dropped (%q): a GRANT block is shown:\n%s", c.account, between(body, "Akun admin MySQL ini", "Segarkan</button>"))
		}
		if !strings.Contains(body, "Akun admin MySQL ini kurang hak. "+t28) || !strings.Contains(body, `action="/servers/1/mysql/refresh"`) {
			t.Errorf("all dropped (%q): box or Segarkan missing", c.account)
		}
		noEvil("all dropped", body)
	}

	// R87: an account the panel will not quote: P72 alone (no T28, no
	// GRANT block, nothing of the account), with the privileges read by
	// the panel's own names; the Hubungkan ulang button it names is there.
	p72 := grants.TextUnquotableAccount("server ini", "server ini", grants.Advice{Privileges: []string{"RELOAD"}})
	body = page("o'brien@localhost", append([]string{"GRANT RELOAD ON *.* TO 'o''brien'@'localhost'"}, evil...))
	if n := strings.Count(body, template.HTMLEscapeString(p72)); n != 1 {
		t.Errorf("unquotable account: P72 shown %d times, want 1", n)
	}
	if strings.Contains(body, t28) || strings.Contains(body, "GRANT RELOAD") || strings.Contains(body, "brien") {
		t.Errorf("unquotable account: T28, a GRANT or the account shown:\n%s", between(body, "Akun admin MySQL ini", "Segarkan</button>"))
	}
	if !strings.Contains(body, "<summary class=\"btn btn-sm\">Hubungkan ulang</summary>") {
		t.Error("unquotable account: no Hubungkan ulang button")
	}
	noEvil("unquotable account", body)
}

// PC-5: the live job page shows the reason a job_update carries while the
// job still reads running (P303, the store would not take the end), as
// text and not as HTML.
func TestJobPageScriptShowsNotStoredReason(t *testing.T) {
	b, err := os.ReadFile("../../../web/static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	for _, want := range []string{`d.status === "running" && typeof d.error === "string"`, `data-job-not-stored`, `.firstChild.textContent = d.error`} {
		if !strings.Contains(js, want) {
			t.Fatalf("app.js lacks %q", want)
		}
	}
}

// TestJobStateEndpoint: GET /jobs/{id}/state answers the job's status and
// steps, so the job page learns what an SSE reconnect missed, without
// extending the session.
func TestJobStateEndpoint(t *testing.T) {
	e, _, clock := windowEnv(t)
	c := e.cookie()
	newTestJob(t, e.st, waitingJob, orchestrator.KindPrepareMaster, "Periksa master")
	now := time.Now().UTC()
	if err := e.st.SetStep(waitingJob, 0, store.StepDone, "selesai <b>", now); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpdateJob(waitingJob, store.JobWaiting, 0, "", now); err != nil {
		t.Fatal(err)
	}
	clock.Add(50 * time.Minute)
	rec := e.do("GET", "/jobs/"+waitingJob+"/state", nil, c)
	wantCode(t, rec, http.StatusOK)
	var got struct {
		Status string `json:"status"`
		Steps  []struct {
			Step    int    `json:"step"`
			Status  string `json:"step_status"`
			Message string `json:"message"`
		} `json:"steps"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("body %q: %v", rec.Body.String(), err)
	}
	if got.Status != store.JobWaiting || len(got.Steps) == 0 || got.Steps[0].Step != 0 ||
		got.Steps[0].Status != store.StepDone || got.Steps[0].Message != "selesai <b>" {
		t.Fatalf("state = %+v", got)
	}
	if rec := e.do("GET", "/jobs/"+waitingJob+"/state", nil, nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("without a session: %d", rec.Code)
	}
	clock.Add(11 * time.Minute)
	if _, ok := e.sessions.Peek(c.Value); ok {
		t.Fatal("the state request extended the session")
	}
}

// The job page asks for the state each time its event stream (re)connects
// and applies it like a job_update.
func TestJobPageScriptRereadsStatus(t *testing.T) {
	b, err := os.ReadFile("../../../web/static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`es.addEventListener("open", selaraskan)`, "fetch(`/jobs/${id}/state`"} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("app.js lacks %q", want)
		}
	}
}

// GET /jobs/{id}/state answers nothing to a replaced token, and 404 to an id
// that is malformed or names no job.
func TestJobStateRefused(t *testing.T) {
	e, _, _ := windowEnv(t)
	c := e.cookie()
	newTestJob(t, e.st, waitingJob, orchestrator.KindPrepareMaster, "Periksa master")
	old := copyCookie(c)
	if code, _ := e.postConfirm(web.ActResync, "replica", 2, testPassword, c); code != http.StatusOK {
		t.Fatalf("confirm: %d", code)
	}
	wantRetry(t, e, "GET", "/jobs/"+waitingJob+"/state", nil, old)
	for _, id := range []string{"xyz", strings.ToUpper(waitingJob), waitingJob + "a", strings.Repeat("0", 32)} {
		rec := e.do("GET", "/jobs/"+id+"/state", nil, c)
		wantCode(t, rec, http.StatusNotFound)
		wantNoBody(t, rec, `"status"`)
	}
}

// TestOddDatabaseNamesShownEscaped (R-127): a name outside the agent's
// naming rule is escaped and marked where the panel lists it; nothing is
// refused, and the value a form sends stays the name itself.
func TestOddDatabaseNamesShownEscaped(t *testing.T) {
	const odd = "shop\u200b"
	const shown = `&#34;shop\u200b&#34; (nama tidak lazim)`
	e, _, _ := newMySQLEnv(t)
	c := e.cookie()
	srv := e.pairedOnline(t, "db-utama")
	e.makeMaster(t, srv, proto.DatabaseInfo{Name: "shop"}, proto.DatabaseInfo{Name: odd}, proto.DatabaseInfo{Name: "gudang_é"})

	for _, path := range []string{"/servers/1", "/masters/1"} {
		rec := e.do("GET", path, nil, c)
		wantCode(t, rec, http.StatusOK)
		wantBody(t, rec, shown, "gudang_é")
		wantNoBody(t, rec, odd, `&#34;shop&#34;`)
	}
	target := e.pairedOnline(t, "db-replika")
	rec := e.do("GET", "/masters/1/replicas/new?tujuan="+itoa(target.ID), nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, shown, `value="`+odd+`"`)

	// The dialog that names the databases to let go shows the marked name.
	body, err := os.ReadFile("../../../web/templates/replica_databases.html")
	if err != nil || strings.Count(string(body), `data-shown="{{dbName .Name}}"`) != 2 {
		t.Errorf("replica_databases.html lacks data-shown on its checkboxes (%v)", err)
	}
}

// TestJobPageOddNames (R-127): the job page's "Rincian" list marks an odd
// name, and the typing dialog asks for the name itself, with the mark beside
// it rather than in it.
func TestJobPageOddNames(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	const id = "4444444444444444444444444444444b"
	storeJob(t, e.st, id, orchestrator.KindAddDatabases, 2,
		"{\"master_server_id\":1,\"change_databases\":[\"rekap\",\"a\u200bb\",\"two words\"],"+
			"\"wait_reason\":\"add_existing\",\"add_existing\":[\"rekap\",\"two words\"]}",
		store.JobWaiting, "Menunggu replika menyusul")
	f.drops = map[string]bool{id: true}
	rec := e.do("GET", "/jobs/"+id, nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "rekap, &#34;a\\u200bb&#34; (nama tidak lazim), &#34;two words&#34; (nama tidak lazim)",
		">Ketik nama database two words</span>", "Nama tidak lazim: &#34;two words&#34; (nama tidak lazim)",
		">Ketik nama database rekap</span>")
}
