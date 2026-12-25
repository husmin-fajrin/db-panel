package orchestrator

// The panel's account service: the one place that decides a replica's
// address, creates and proves its account on the master, and pays the debts
// (accounts still to ensure or to drop on the current master).
//
// A drop is recorded as paid only when no ensure of that account can still
// be on its way: every send of mysql.ensureReplicaAccount and of
// mysql.dropReplicaAccount happens under the topology's lock, and an ensure
// whose outcome is unknown leaves its account "hapus" with the drop owed.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"

	"github.com/husmin-fajrin/db-panel/internal/panel/hub"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/redact"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// accountReason is why an account is made, as the audit row says.
type accountReason string

const (
	reasonCreate  accountReason = "buat"
	reasonResync  accountReason = "resync"
	reasonRebuild accountReason = "bangun ulang"
	reasonPromote accountReason = "promote"
	reasonRepair  accountReason = "perbaikan"
)

// actor is who the audit rows name: a panel user, or the job. User "" is
// the job (or, with no JobID, the panel's debt payer).
type actor struct{ User, JobID string }

// sourceView is how a replica reaches its master: IP is the host its
// account is made for, Local and Seen are what the agent and the master
// said (made one line, cut and without passwords).
type sourceView struct{ IP, Local, Seen string }

// accountError is what the account functions return: Msg is the whole
// operator text, Short the bare cause.
type accountError struct {
	Msg, Short string
	err        error // the panel's own cause (offline, the store), or nil
}

func (e *accountError) Error() string { return e.Msg }
func (e *accountError) Unwrap() error { return e.err }

// errAccountDiffers marks the agent's refusal of an account that is there in
// another shape (P537), read from its words before they are censored.
var errAccountDiffers = errors.New("account exists in another shape")

// accountsState is the Runner's part that the account service owns.
type accountsState struct {
	accountsMu sync.Mutex
	// accountsMaking: the names of the accounts being made (from before the
	// row is written until release); the orphan pass leaves them alone.
	accountsMaking map[string]struct{}
	// accountLocks: per topology, the lock of the ensure and drop sends
	// (lockAccounts).
	accountLocks map[int64]chan struct{}
}

// lockAccounts takes the topology's account lock, or fails when ctx ends.
func (r *Runner) lockAccounts(ctx context.Context, topologyID int64) (unlock func(), err error) {
	r.accountsMu.Lock()
	if r.accountLocks == nil {
		r.accountLocks = map[int64]chan struct{}{}
	}
	l := r.accountLocks[topologyID]
	if l == nil {
		l = make(chan struct{}, 1)
		r.accountLocks[topologyID] = l
	}
	r.accountsMu.Unlock()
	select {
	case l <- struct{}{}:
		return func() { <-l }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// makingAccount adds name to the accounts in progress and returns the
// (idempotent) removal.
func (r *Runner) makingAccount(name string) (release func()) {
	r.accountsMu.Lock()
	defer r.accountsMu.Unlock()
	if r.accountsMaking == nil {
		r.accountsMaking = map[string]struct{}{}
	}
	r.accountsMaking[name] = struct{}{}
	return sync.OnceFunc(func() {
		r.accountsMu.Lock()
		defer r.accountsMu.Unlock()
		delete(r.accountsMaking, name)
	})
}

func (r *Runner) accountInProgress(name string) bool {
	r.accountsMu.Lock()
	defer r.accountsMu.Unlock()
	_, ok := r.accountsMaking[name]
	return ok
}

// scrub is s without any of the passwords: an agent could say one back.
func scrub(s string, secrets ...string) string {
	for _, secret := range secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "***")
		}
	}
	return s
}

// shownAddr is an address as an agent or a master reported it, fit for a
// line of the panel's.
func shownAddr(s string, secrets ...string) string {
	if s = agentPart(redact.Quotes(scrub(s, secrets...)), 255); s == "" {
		return "-"
	}
	return s
}

// accountCause wraps err as an accountError that shows it as it is (an
// agent's words labelled), without the passwords.
func (r *Runner) accountCause(err error, secrets ...string) *accountError {
	if ae, ok := errors.AsType[*accountError](err); ok {
		return ae
	}
	msg := truncate(scrub(redact.Quotes(r.agentErrText(err)), secrets...), maxLogLine)
	out := &accountError{Msg: msg, Short: msg}
	// Only errors that hold no agent's words are kept as the cause.
	if hub.NotSent(err) || errors.Is(err, context.Canceled) {
		out.err = err
	}
	return out
}

// oldAccountAgent is P556 when err is serverID's agent not knowing the
// command, else nil.
func (r *Runner) oldAccountAgent(serverID int64, err error) *accountError {
	if !errors.Is(err, &proto.Error{Code: proto.CodeUnknownCommand}) {
		return nil
	}
	if r.d.Alerts != nil {
		r.d.Alerts.AgentNeedsUpgrade(serverID)
	}
	name := r.nameOf(serverID)
	return &accountError{Msg: fmt.Sprintf(textAccountOldAgent, name), Short: fmt.Sprintf(textAccountOldAgentShort, name)}
}

// accountCA is the panel's MySQL CA, which every login test sends; without
// it nothing is sent (an agent would answer that the panel is old).
func (r *Runner) accountCA(topo store.Topology) (string, error) {
	if r.d.MySQLCA != nil {
		if pem := r.d.MySQLCA.CAPEM(); len(pem) > 0 {
			return string(pem), nil
		}
	}
	return "", &accountError{Msg: fmt.Sprintf(textNoMySQLCA, r.nameOf(topo.MasterServerID)), Short: textNoMySQLCAShort}
}

func (r *Runner) unreachable(topo store.Topology, serverID int64, cause string) *accountError {
	cause = strings.TrimRight(cause, ". ")
	return &accountError{Msg: fmt.Sprintf(textSourceUnreachable, r.nameOf(serverID), r.nameOf(topo.MasterServerID),
		net.JoinHostPort(topo.SourceHost, strconv.Itoa(topo.SourcePort)), cause), Short: cause}
}

// masterServerUUID is the master's server_uuid: the last one the panel
// knows, else read from its agent now. A login test is never accepted
// without it.
func (r *Runner) masterServerUUID(ctx context.Context, call agentCall, masterID int64) string {
	v, _ := r.view(masterID)
	if u := keptServerUUID(v); u != "" {
		return u
	}
	var st proto.MySQLStatus
	if err := call(ctx, masterID, "mysql.status", nil, &st); err != nil {
		r.log.Warn("master server_uuid not read", "server_id", masterID, "err", logErr(err))
		return ""
	}
	u, _ := monitor.ServerUUIDForm(st.ServerUUID)
	return u
}

// testLogin runs mysql.testSourceLogin on the replica serverID: the check
// login, and the account user when not "". The answer is from the
// topology's master.
func (r *Runner) testLogin(ctx context.Context, call agentCall, topo store.Topology, serverID int64, user, password string) (proto.TestSourceLoginResult, error) {
	var res proto.TestSourceLoginResult
	ca, err := r.accountCA(topo)
	if err != nil {
		return res, err
	}
	check, err := r.replPassword(topo)
	if err != nil {
		return res, r.accountCause(err)
	}
	// peerCred's login with Verify, without its tlsTrust: the CA travels
	// with the command, so it runs before MySQL is installed.
	err = call(ctx, serverID, "mysql.testSourceLogin", proto.TestSourceLoginParams{
		Source: proto.PeerCred{Host: topo.SourceHost, Port: topo.SourcePort, User: topo.ReplUser, Password: check, Verify: true},
		CAPEM:  ca, TestUser: user, TestPassword: password}, &res)
	if old := r.oldAccountAgent(serverID, err); old != nil {
		return res, old
	}
	switch {
	case err == nil:
	case hub.NotSent(err):
		return res, r.accountCause(err)
	default:
		return res, r.unreachable(topo, serverID, r.accountCause(err, check, password).Msg)
	}
	res.SeenHost = shownAddr(res.SeenHost, check, password)
	res.LocalAddr = shownAddr(res.LocalAddr, check, password)
	res.TestError = scrub(res.TestError, check, password)
	want := r.masterServerUUID(ctx, call, topo.MasterServerID)
	if want == "" {
		return res, r.unreachable(topo, serverID, textMasterUnknown)
	}
	if got, ok := monitor.ServerUUIDForm(res.ServerUUID); !ok || got != want {
		return res, r.unreachable(topo, serverID, textNotTheMaster)
	}
	return res, nil
}

// findSourceView finds the address the master accepts serverID from (P535,
// P536, P556): what the master sees when it is a usable IP address, else
// where the replica connects from. The login test of the account decides
// whether it was right.
func (r *Runner) findSourceView(ctx context.Context, call agentCall, topo store.Topology, serverID int64) (sourceView, error) {
	res, err := r.testLogin(ctx, call, topo, serverID, "", "")
	if err != nil {
		return sourceView{}, err
	}
	v := sourceView{Seen: res.SeenHost, Local: res.LocalAddr}
	ip, ok := proto.UsableAccountIP(res.SeenHost)
	if !ok {
		ip, ok = proto.UsableAccountIP(res.LocalAddr)
	}
	if !ok {
		return sourceView{}, &accountError{Msg: fmt.Sprintf(textAccountAddressUnsure, r.nameOf(serverID), v.Seen, v.Local),
			Short: fmt.Sprintf(textAccountAddressShort, v.Seen, v.Local)}
	}
	v.IP = ip
	return v, nil
}

// refused is P534.
func (r *Runner) refused(topo store.Topology, serverID int64, seen, local string) *accountError {
	return &accountError{Msg: fmt.Sprintf(textAccountLogin, r.nameOf(serverID), r.nameOf(topo.MasterServerID), seen, local),
		Short: fmt.Sprintf(textAccountLoginShort, seen, local)}
}

// sendEnsure sends mysql.ensureReplicaAccount to topo's master and records
// an answered one. Callers hold the topology's account lock. created is
// false also when the account was there already.
func (r *Runner) sendEnsure(ctx context.Context, call agentCall, topo store.Topology, acc store.ReplicaAccount, password string) (created bool, err error) {
	var res proto.EnsureReplicaAccountResult
	err = call(ctx, topo.MasterServerID, "mysql.ensureReplicaAccount",
		proto.EnsureReplicaAccountParams{Name: acc.Name, Host: acc.Host, Password: password}, &res)
	if err != nil {
		if old := r.oldAccountAgent(topo.MasterServerID, err); old != nil {
			return false, old
		}
		if strings.Contains(err.Error(), proto.PhraseAccountBlocked) {
			return false, &accountError{Msg: fmt.Sprintf(textAccountHeld, r.nameOf(topo.MasterServerID)), Short: textAccountHeldShort}
		}
		check, _ := r.replPassword(topo)
		cause := r.accountCause(err, password, check)
		if strings.Contains(err.Error(), proto.PhraseAccountDiffers) {
			cause.err = errAccountDiffers
		}
		return false, cause
	}
	if err := r.d.Store.SetAccountEnsured(acc.ID, topo.MasterServerID, r.now()); err != nil {
		return false, r.accountCause(err)
	}
	return res.Created, nil
}

// newAccountName is dbpanel_r<serverID>_ and 8 random hex digits.
func newAccountName(serverID int64) (string, error) {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return fmt.Sprintf("dbpanel_r%d_%s", serverID, hex.EncodeToString(b)), nil
}

// makeReplicaAccount writes the row, creates the account and proves the
// login (P534, P538, P556). logf receives the job log lines. The row comes
// back in state "membuat". Until release is called the orphan pass leaves it
// alone: call it after the job stored AccountID, or after activation. On an
// error the row is already "hapus" and release is a no-op.
func (r *Runner) makeReplicaAccount(ctx context.Context, call agentCall, topo store.Topology, serverID int64, v sourceView,
	why accountReason, by actor, logf func(level, format string, args ...any)) (acc store.ReplicaAccount, release func(), err error) {
	release = func() {}
	// Before a row or an account exists.
	if _, err := r.accountCA(topo); err != nil {
		return acc, release, err
	}
	srv, err := r.d.Store.GetServer(serverID)
	if err != nil {
		return acc, release, r.accountCause(err)
	}
	for attempt := 1; ; attempt++ {
		password, err := newReplPassword()
		if err != nil {
			return acc, release, r.accountCause(err)
		}
		acc, release, err = r.makeOnce(ctx, call, topo, srv, v, why, by, password)
		if err != nil {
			if attempt == 1 && errors.Is(err, errAccountDiffers) {
				logf("warn", textAccountRenamed, acc.Name)
				continue
			}
			return acc, release, err
		}
		res, err := r.testLogin(ctx, call, topo, serverID, acc.Name, password)
		if err == nil && !res.TestOK {
			logf("error", textLoginTestLog, r.agentWords(serverID, res.TestError, maxLogLine))
			err = r.refused(topo, serverID, v.Seen, v.Local)
		}
		if err != nil {
			r.abandonAccount(acc.ID)
			release()
			return acc, func() {}, err
		}
		return acc, release, nil
	}
}

// makeOnce is one name: the row, then the account on the master. On an
// error the row is "hapus" and release is a no-op.
func (r *Runner) makeOnce(ctx context.Context, call agentCall, topo store.Topology, srv store.Server, v sourceView,
	why accountReason, by actor, password string) (acc store.ReplicaAccount, release func(), err error) {
	none := func() {}
	name, err := newAccountName(srv.ID)
	if err != nil {
		return acc, none, r.accountCause(err)
	}
	enc, err := r.d.Secrets.Seal([]byte(password))
	if err != nil {
		return acc, none, r.accountCause(fmt.Errorf("segel password replikasi: %w", err))
	}
	unlock, err := r.lockAccounts(ctx, topo.ID)
	if err != nil {
		return acc, none, r.accountCause(err)
	}
	defer unlock()
	release = r.makingAccount(name)
	acc, err = r.d.Store.AddReplicaAccount(store.ReplicaAccount{TopologyID: topo.ID, ServerID: srv.ID, ServerName: srv.Name,
		Name: name, Host: v.IP, PasswordEnc: enc, AgentIP: srv.AgentIP, CreatedAt: r.now()})
	if err != nil {
		release()
		return acc, none, r.accountCause(err)
	}
	if _, err := r.sendEnsure(ctx, call, topo, acc, password); err != nil {
		// Unknown outcomes included: the account may exist.
		r.abandonAccount(acc.ID)
		release()
		return acc, none, err
	}
	d := r.accountDetail(topo, acc)
	d["reason"] = string(why)
	r.auditAccount("replica_account_create", srv.ID, d, "ok", by)
	acc.EnsuredOn = topo.MasterServerID
	return acc, release, nil
}

// abandonAccount marks a row still in state "membuat" for dropping.
func (r *Runner) abandonAccount(id int64) {
	if _, err := r.d.Store.DropCreatingAccount(id, r.now()); err != nil {
		// The row stays "membuat": the orphan pass takes it.
		r.log.Warn("abandoned replica account not marked", "account_id", id, "err", err)
	}
}

// accountRow is the stored row of acc.
func (r *Runner) accountRow(acc store.ReplicaAccount) (store.ReplicaAccount, error) {
	rows, err := r.d.Store.ReplicaAccounts(acc.TopologyID)
	if err != nil {
		return store.ReplicaAccount{}, err
	}
	for _, row := range rows {
		if row.ID == acc.ID {
			return row, nil
		}
	}
	return store.ReplicaAccount{}, store.ErrNotFound
}

// ensureReplicaAccount makes sure acc exists on topo's current master and
// logs in from its replica. It never changes the row's state.
func (r *Runner) ensureReplicaAccount(ctx context.Context, call agentCall, topo store.Topology, acc store.ReplicaAccount) error {
	if _, err := r.accountCA(topo); err != nil {
		return err
	}
	password, err := func() (string, error) {
		unlock, err := r.lockAccounts(ctx, topo.ID)
		if err != nil {
			return "", r.accountCause(err)
		}
		defer unlock()
		row, err := r.accountRow(acc)
		if err != nil {
			return "", r.accountCause(err)
		}
		if row.State == store.AccountDrop {
			msg := fmt.Sprintf(textAccountMarked, row.Name)
			return "", &accountError{Msg: msg, Short: msg}
		}
		password, err := r.accountPassword(row)
		if err != nil {
			return "", r.accountCause(err)
		}
		created, err := r.sendEnsure(ctx, call, topo, row, password)
		if created {
			r.auditAccount("replica_account_create", row.ServerID, r.accountDetail(topo, row), "ok", actor{})
		}
		return password, err
	}()
	if err != nil {
		return err
	}
	res, err := r.testLogin(ctx, call, topo, acc.ServerID, acc.Name, password)
	if err != nil {
		return err
	}
	if !res.TestOK {
		return r.refused(topo, acc.ServerID, res.SeenHost, res.LocalAddr)
	}
	return nil
}

func (r *Runner) accountPassword(acc store.ReplicaAccount) (string, error) {
	plain, err := r.d.Secrets.Open(acc.PasswordEnc)
	if err != nil {
		return "", fmt.Errorf("buka password replikasi tersimpan: %w", err)
	}
	return string(plain), nil
}

// dropReplicaAccount pays one drop debt; paid is false when it stays owed
// (cause says why).
func (r *Runner) dropReplicaAccount(ctx context.Context, topo store.Topology, acc store.ReplicaAccount) (paid bool, cause error) {
	unlock, err := r.lockAccounts(ctx, topo.ID)
	if err != nil {
		return false, r.accountCause(err)
	}
	defer unlock()
	return r.dropLocked(ctx, topo, acc)
}

// masterUsable reports whether accounts on the server may be touched: not
// quarantined, and readable.
func (r *Runner) masterUsable(serverID int64) bool {
	srv, err := r.d.Store.GetServer(serverID)
	if err != nil {
		r.log.Warn("replica accounts left: the master cannot be read", "server_id", serverID, "err", err)
		return false
	}
	return srv.Role != store.RoleQuarantined
}

// dropLocked is dropReplicaAccount under the topology's account lock.
func (r *Runner) dropLocked(ctx context.Context, topo store.Topology, acc store.ReplicaAccount) (bool, error) {
	row, err := r.accountRow(acc)
	if err != nil {
		return false, r.accountCause(err)
	}
	if row.State != store.AccountDrop {
		return false, r.accountCause(errors.New("account is not marked for dropping"))
	}
	if !r.masterUsable(topo.MasterServerID) {
		return false, r.accountCause(errors.New("master is quarantined or unreadable"))
	}
	// An ensure's error left on the row is not a delayed drop.
	delayed := row.LastError
	if strings.HasPrefix(delayed, textEnsureFailed) {
		delayed = ""
	}
	var res proto.DropReplicaAccountResult
	err = r.directCallInto(ctx, topo.MasterServerID, "mysql.dropReplicaAccount", proto.DropReplicaAccountParams{Name: row.Name}, &res)
	var cause *accountError
	switch {
	case err != nil:
		if cause = r.oldAccountAgent(topo.MasterServerID, err); cause == nil {
			// The drop sends no password; the topology's is kept out of
			// whatever the agent says.
			check, _ := r.replPassword(topo)
			cause = r.accountCause(err, check)
		}
	case res.Remaining != 0:
		msg := fmt.Sprintf(textSessionsRemain, res.Remaining)
		cause = &accountError{Msg: msg, Short: msg}
	}
	if cause == nil {
		if err := r.d.Store.SetAccountDropped(row.ID, topo.MasterServerID, r.now()); err != nil {
			return false, r.accountCause(err)
		}
		d := r.accountDetail(topo, row)
		d["sessions_killed"] = res.Killed
		if delayed == "" {
			r.auditAccount("replica_account_drop", row.ServerID, d, "ok", actor{})
		} else {
			d["delay_reason"] = delayed
			r.auditAccount("replica_account_drop_paid", row.ServerID, d, "ok", actor{})
		}
		return true, nil
	}
	if err := r.d.Store.SetAccountError(row.ID, cause.Short); err != nil {
		r.log.Warn("replica account error not stored", "account", row.Name, "err", err)
	}
	// One row per delay, not one per pass.
	if delayed == "" {
		r.auditAccount("replica_account_drop_delayed", row.ServerID, r.accountDetail(topo, row), cause.Short, actor{})
	}
	r.log.Info("replica account drop owed", "account", row.Name, "server_id", topo.MasterServerID, "cause", cause.Short)
	return false, cause
}

// payAccountDebts pays what the topology's current master owes: rows left
// "membuat" by a panel or job that is gone are marked for dropping, active
// accounts are ensured (no login test: the replica may be off) and marked
// ones dropped. A master that is offline is not asked.
func (r *Runner) payAccountDebts(ctx context.Context, topologyID int64) {
	unlock, err := r.lockAccounts(ctx, topologyID)
	if err != nil {
		return
	}
	defer unlock()
	topo, err := r.d.Store.GetTopology(topologyID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			r.log.Warn("replica account debts not read", "topology_id", topologyID, "err", err)
		}
		return
	}
	if !r.d.Hub.IsOnline(topo.MasterServerID) || !r.masterUsable(topo.MasterServerID) {
		return
	}
	r.dropOrphanAccounts(topologyID)
	ensure, drop, err := r.d.Store.AccountDebts(topologyID)
	if err != nil {
		r.log.Warn("replica account debts not read", "topology_id", topologyID, "err", err)
		return
	}
	for _, acc := range ensure {
		if ctx.Err() != nil {
			return
		}
		password, err := r.accountPassword(acc)
		if err == nil {
			var created bool
			created, err = r.sendEnsure(ctx, r.directCallInto, topo, acc, password)
			if created {
				r.auditAccount("replica_account_create", acc.ServerID, r.accountDetail(topo, acc), "ok", actor{})
			}
		}
		if err != nil {
			cause := r.accountCause(err, password)
			r.log.Warn("replica account not ensured", "account", acc.Name, "server_id", topo.MasterServerID, "cause", cause.Short)
			if err := r.d.Store.SetAccountError(acc.ID, textEnsureFailed+cause.Short); err != nil {
				r.log.Warn("replica account error not stored", "account", acc.Name, "err", err)
			}
		}
	}
	for _, acc := range drop {
		if ctx.Err() != nil {
			return
		}
		r.dropLocked(ctx, topo, acc)
	}
}

// dropOrphanAccounts marks for dropping the rows left "membuat" that nothing
// is making any more: not in progress, and no unfinished job of their
// server. A job list that cannot be read leaves the row.
func (r *Runner) dropOrphanAccounts(topologyID int64) {
	rows, err := r.d.Store.ReplicaAccounts(topologyID)
	if err != nil {
		r.log.Warn("replica accounts not read", "topology_id", topologyID, "err", err)
		return
	}
next:
	for _, row := range rows {
		if row.State != store.AccountCreating || r.accountInProgress(row.Name) {
			continue
		}
		jobs, err := r.d.Store.ListJobsForServer(row.ServerID, 0)
		if err != nil {
			r.log.Warn("jobs not read; replica account left", "account", row.Name, "err", err)
			continue
		}
		for _, j := range jobs {
			if !jobEnds(j.Status) {
				continue next
			}
		}
		r.abandonAccount(row.ID)
	}
}

// PayDebts pays the account debts of every topology whose master is online;
// the panel runs it daily.
func (r *Runner) PayDebts(ctx context.Context) {
	topos, err := r.d.Store.ListTopologies()
	if err != nil {
		r.log.Warn("replica account debts not read", "err", err)
		return
	}
	for _, t := range topos {
		r.payAccountDebts(ctx, t.ID)
	}
}

// payAccountDebtsOfMaster pays the debts of the topology serverID is the
// master of, if any (OnOnline).
func (r *Runner) payAccountDebtsOfMaster(ctx context.Context, serverID int64) {
	topo, err := r.d.Store.GetTopologyByMaster(serverID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			r.log.Warn("replica account debts not read", "server_id", serverID, "err", err)
		}
		return
	}
	r.payAccountDebts(ctx, topo.ID)
}

// dropJobAccount marks for dropping the account a failed or canceled job
// was making; an active one stays.
func (r *Runner) dropJobAccount(st jobState) {
	if st.AccountID != 0 {
		r.abandonAccount(st.AccountID)
	}
}

// dropStoredJobAccount is dropJobAccount from a job's stored params.
func (r *Runner) dropStoredJobAccount(j store.Job) {
	var st jobState
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil {
		return // the orphan pass takes the row
	}
	r.dropJobAccount(st)
}

// accountDetail is the detail every audit row of an account has.
func (r *Runner) accountDetail(topo store.Topology, acc store.ReplicaAccount) map[string]any {
	return map[string]any{"replica": acc.ServerName, "master": r.nameOf(topo.MasterServerID), "account": acc.Name,
		"host": acc.Host, "topology_id": topo.ID}
}

// auditAccount writes an audit row about a replica's account, through the
// chained log and its journald copy. serverID is the replica. The row names
// the panel user, or the job.
func (r *Runner) auditAccount(action string, serverID int64, detail map[string]any, outcome string, by actor) {
	user := by.User
	if user == "" {
		user = store.AuditUserAgent
	}
	if by.JobID != "" {
		detail["job_id"] = by.JobID
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		raw = []byte("{}")
	}
	e := store.AuditEntry{TS: r.now(), Username: user, Action: action, TargetKind: "server", TargetID: serverID,
		DetailJSON: string(raw), Outcome: truncate(outcome, maxAutoInventoryOutcome)}
	rec, werr := r.d.Store.AddAuditRecord(e)
	if werr != nil {
		r.log.Error("write audit log", "action", action, "server_id", serverID, "err", werr)
	}
	store.LogAudit(r.log, e, rec, werr)
}
