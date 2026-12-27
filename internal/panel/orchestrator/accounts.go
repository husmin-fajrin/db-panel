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
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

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
type actor struct {
	User, JobID string
	// logf, when set, receives the job log lines of the work (linkLogf).
	logf func(level, format string, args ...any)
}

// sourceView is how a replica reaches its master: IP is the host its
// account is made for, Local and Seen are what the agent and the master
// said (made one line, cut and without passwords).
type sourceView struct{ IP, Local, Seen string }

// accountError is what the account functions return: Msg is the whole
// operator text, Short the bare cause.
type accountError struct {
	Msg, Short string
	err        error // the panel's own cause (offline, the store), or nil
	// lost: the call to the agent timed out or found no agent.
	lost bool
	// loginAnswer: P535, the answer about the login itself; after the
	// account was made it is worded again (afterEnsure).
	loginAnswer bool
	// refused: the master refused the login of an account from the
	// replica's address (1045, 1130).
	refused bool
	// oldAgent: the server whose agent does not know the command; 0 none.
	oldAgent int64
}

func (e *accountError) Error() string { return e.Msg }
func (e *accountError) Unwrap() error { return e.err }

const (
	// agentRequestLimit is the agent's limit for one request
	// (internal/agent/session.go, requestTimeout): a command the panel
	// stopped waiting for may run that much longer.
	agentRequestLimit = 10 * time.Minute
	// accountSettleMargin covers the time the command takes to arrive.
	accountSettleMargin = 2 * time.Minute
	// cancelAccountPass is when a canceled or failed job has ended.
	cancelAccountPass = time.Minute
)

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
	// accountDue: per topology, when the next pass of a deferred drop is
	// scheduled. accountAfter replaces the timer (tests).
	accountDue   map[int64]time.Time
	accountAfter func(d time.Duration, f func())
	// accountsFound: per master server, the last read of its account list.
	accountsFound map[int64]masterAccountList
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

// agentAnswered reports whether err is an agent's own answer, as the hub
// hands it on or as a job's call labelled it.
func agentAnswered(err error) bool {
	_, ok := fromAgent(err)
	_, labelled := errors.AsType[agentTextError](err)
	return ok || labelled
}

// causeText is err as it is shown (an agent's words labelled), without the
// passwords: they are taken out before anything is cut.
func (r *Runner) causeText(err error, secrets ...string) string {
	var s string
	if te, ok := errors.AsType[agentTextError](err); ok {
		s = AgentQuoteN(te.server, scrub(te.text, secrets...), maxLogLine)
	} else if ae, ok := errors.AsType[*hub.AgentError](err); ok {
		s = AgentQuoteN(r.nameOf(ae.Server), scrub(ae.Error(), secrets...), maxLogLine)
	} else {
		s = scrub(err.Error(), secrets...)
	}
	return truncate(redact.Quotes(s), maxLogLine)
}

// accountCause wraps err as an accountError that shows it as it is.
func (r *Runner) accountCause(err error, secrets ...string) *accountError {
	if ae, ok := errors.AsType[*accountError](err); ok {
		return ae
	}
	msg := r.causeText(err, secrets...)
	out := &accountError{Msg: msg, Short: msg}
	out.lost = !agentAnswered(err) && (errors.Is(err, &proto.Error{Code: proto.CodeTimeout}) ||
		errors.Is(err, proto.ErrOffline) || errors.Is(err, context.DeadlineExceeded))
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
	return &accountError{Msg: fmt.Sprintf(textAccountOldAgent, name), Short: fmt.Sprintf(textAccountOldAgentShort, name),
		oldAgent: serverID}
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
		sourceAddrOf(topo), cause), Short: cause, loginAnswer: true}
}

func sourceAddrOf(topo store.Topology) string {
	return net.JoinHostPort(topo.SourceHost, strconv.Itoa(topo.SourcePort))
}

// masterUnknown is P599: nothing to check the answering server against.
func (r *Runner) masterUnknown(topo store.Topology, cause string) *accountError {
	cause = strings.TrimRight(cause, ". ")
	name := r.nameOf(topo.MasterServerID)
	return &accountError{Msg: fmt.Sprintf(textMasterUnknown, sourceAddrOf(topo), name, cause, name), Short: cause}
}

// masterServerUUID is the master's server_uuid: the last one the panel
// knows, else read from its agent now; else "" and why. A login test is
// never accepted without it.
func (r *Runner) masterServerUUID(ctx context.Context, call agentCall, masterID int64, secrets ...string) (uuid, cause string) {
	v, _ := r.view(masterID)
	if u := keptServerUUID(v); u != "" {
		return u, ""
	}
	var st proto.MySQLStatus
	if err := call(ctx, masterID, "mysql.status", nil, &st); err != nil {
		cause = r.causeText(err, secrets...)
		r.log.Warn("master server_uuid not read", "server_id", masterID, "cause", cause)
		return "", cause
	}
	if u, ok := monitor.ServerUUIDForm(st.ServerUUID); ok {
		return u, ""
	}
	return "", textOddMasterUUID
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
	if err != nil {
		// P535 is for the agent's answer about the login; an offline agent,
		// a timeout and a refusal the panel words itself stay as they are.
		if agentAnswered(err) && !errors.Is(err, &proto.Error{Code: proto.CodeNeedsLocalApproval}) {
			return res, r.unreachable(topo, serverID, r.causeText(err, check, password))
		}
		return res, r.accountCause(err, check, password)
	}
	res.SeenHost = shownAddr(res.SeenHost, check, password)
	res.LocalAddr = shownAddr(res.LocalAddr, check, password)
	res.TestError = scrub(res.TestError, check, password)
	want, cause := r.masterServerUUID(ctx, call, topo.MasterServerID, check, password)
	if want == "" {
		return res, r.masterUnknown(topo, cause)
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
		Short: fmt.Sprintf(textAccountLoginShort, seen, local), refused: true}
}

// accountRefused reports whether err says the stored account itself cannot
// be used: the master refuses its login from the replica, or holds it in
// another shape (P537). A new account is the way on.
func accountRefused(err error) bool {
	ae, ok := errors.AsType[*accountError](err)
	return errors.Is(err, errAccountDiffers) || (ok && ae.refused)
}

// notSent reports whether the call behind err never left the panel, as the
// hub says it or as a job's call hands it on.
func notSent(err error) bool {
	_, step := errors.AsType[unsentStepError](err)
	return step || hub.NotSent(err)
}

// sendEnsure sends mysql.ensureReplicaAccount to topo's master and records
// an answered one. Callers hold the topology's account lock and pass the
// row as it is stored. created is false also when the account was there
// already; maybe: the account may exist although err is not nil.
//
// The answer is waited for although the job is canceled (callTimeout at
// most): a drop must not overtake a command still on its way; logf, when
// not nil, then says so (P608). Before the
// send the row says until when one may be running, so a panel that stops
// meanwhile knows it too; an answer takes that back.
func (r *Runner) sendEnsure(ctx context.Context, call agentCall, topo store.Topology, acc store.ReplicaAccount,
	password string, logf func(level, format string, args ...any)) (created, maybe bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, false, r.accountCause(err) // canceled before the send
	}
	before := acc.UnsettledUntil
	if err := r.d.Store.SetAccountUnsettled(acc.ID, r.now().Add(callTimeout+agentRequestLimit+accountSettleMargin)); err != nil {
		return false, false, r.accountCause(err)
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), callTimeout)
	defer cancel()
	// Close still ends the wait; what is stored stays.
	defer context.AfterFunc(r.base, cancel)()
	said := make(chan struct{})
	quiet := context.AfterFunc(ctx, func() {
		defer close(said)
		// A panel that stops ends the wait as well.
		if logf != nil && r.base.Err() == nil {
			logf("warn", textCancelWaiting, r.nameOf(topo.MasterServerID), acc.Name, int(callTimeout/time.Minute))
		}
	})
	var res proto.EnsureReplicaAccountResult
	err = call(cctx, topo.MasterServerID, "mysql.ensureReplicaAccount",
		proto.EnsureReplicaAccountParams{Name: acc.Name, Host: acc.Host, Password: password}, &res)
	if !quiet() {
		<-said // the line is written before the caller goes on
	}
	answered := err == nil || agentAnswered(err) || notSent(err)
	until := before
	if !answered {
		until = r.now().Add(agentRequestLimit + accountSettleMargin)
	}
	if serr := r.d.Store.SetAccountUnsettled(acc.ID, until); serr != nil {
		r.log.Warn("replica account's open command not recorded; the longer wait stays", "account", acc.Name, "err", serr)
	}
	if err != nil {
		if old := r.oldAccountAgent(topo.MasterServerID, err); old != nil {
			return false, false, old
		}
		if strings.Contains(err.Error(), proto.PhraseAccountBlocked) {
			return false, false, &accountError{Msg: fmt.Sprintf(textAccountHeld, r.nameOf(topo.MasterServerID)), Short: textAccountHeldShort}
		}
		if refusesWrites(err) {
			return false, false, r.masterReadOnly(topo.MasterServerID)
		}
		check, _ := r.replPassword(topo)
		cause := r.accountCause(err, password, check)
		if strings.Contains(err.Error(), proto.PhraseAccountDiffers) {
			cause.err = errAccountDiffers
		}
		return false, !answered, cause
	}
	if err := r.d.Store.SetAccountEnsured(acc.ID, topo.MasterServerID, r.now()); err != nil {
		return false, true, r.accountCause(err)
	}
	return res.Created, false, nil
}

// refusesWrites reports whether err is MySQL's refusal of a statement on a
// read-only server (error 1290 naming --read-only or --super-read-only), as
// an agent says it back. The same number covers other server options.
func refusesWrites(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "Error 1290") && strings.Contains(msg, "read-only option")
}

// masterReadOnly is P645 for the master serverID.
func (r *Runner) masterReadOnly(serverID int64) *accountError {
	name := r.nameOf(serverID)
	return &accountError{Msg: fmt.Sprintf(textMasterReadOnly, name, name), Short: fmt.Sprintf(textMasterReadOnlyShort, name)}
}

// ensureAndAudit is sendEnsure for an account that is kept, with the audit
// row of an account it made or may have made.
func (r *Runner) ensureAndAudit(ctx context.Context, call agentCall, topo store.Topology, acc store.ReplicaAccount, password string,
	logf func(level, format string, args ...any)) error {
	// One "unknown" row while a command stays open, not one per attempt.
	open := r.now().Before(acc.UnsettledUntil)
	created, maybe, err := r.sendEnsure(ctx, call, topo, acc, password, logf)
	switch {
	case created:
		r.auditAccount("replica_account_create", acc.ServerID, r.accountDetail(topo, acc), "ok", actor{})
	case maybe && !open:
		r.auditAccount("replica_account_create", acc.ServerID, r.accountDetail(topo, acc), textCreateUnknown, actor{})
	}
	return err
}

// afterEnsure words a failed login test of an account that is on the
// master: P535 would say that nothing was changed.
func (r *Runner) afterEnsure(text string, topo store.Topology, acc store.ReplicaAccount, serverID int64, cause string) *accountError {
	cause = strings.TrimRight(cause, ". ")
	return &accountError{Msg: fmt.Sprintf(text, acc.Name, r.nameOf(topo.MasterServerID), r.nameOf(serverID), cause), Short: cause}
}

// proveLogin logs in from the replica serverID with acc, which is on the
// master. text is P601 or P602. Only MySQL's refusals of an account from an
// address (1045, 1130) are P534.
func (r *Runner) proveLogin(ctx context.Context, call agentCall, topo store.Topology, serverID int64, acc store.ReplicaAccount,
	password, text string) (testError string, err error) {
	res, err := r.testLogin(ctx, call, topo, serverID, acc.Name, password)
	if err != nil {
		if ae, ok := errors.AsType[*accountError](err); ok && ae.loginAnswer {
			return "", r.afterEnsure(text, topo, acc, serverID, ae.Short)
		}
		return "", err
	}
	if res.TestOK {
		return "", nil
	}
	cause := fmt.Sprintf(textNoLoginCause, res.TestErrno)
	if res.TestError != "" {
		cause = r.agentWords(serverID, res.TestError, maxLogLine)
	}
	r.log.Info("replica account login test failed", "account", acc.Name, "errno", res.TestErrno, "cause", cause)
	switch res.TestErrno {
	case 1045, 1130:
		return res.TestError, r.refused(topo, serverID, res.SeenHost, res.LocalAddr)
	}
	return res.TestError, r.afterEnsure(text, topo, acc, serverID, cause)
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
	if blocked := r.masterBlocked(topo.MasterServerID); blocked != nil {
		return acc, release, blocked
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
		acc, release, err = r.makeOnce(ctx, call, topo, srv, v, why, by, password, logf)
		if err != nil {
			if attempt == 1 && errors.Is(err, errAccountDiffers) {
				logf("warn", textAccountRenamed, acc.Name)
				continue
			}
			return acc, release, err
		}
		var testError string
		if err = ctx.Err(); err != nil {
			err = r.accountCause(err) // canceled while the ensure was answered
		} else {
			testError, err = r.proveLogin(ctx, call, topo, serverID, acc, password, textNewNotProven)
		}
		if testError != "" {
			logf("error", textLoginTestLog, r.agentWords(serverID, testError, maxLogLine))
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
	why accountReason, by actor, password string, logf func(level, format string, args ...any)) (acc store.ReplicaAccount, release func(), err error) {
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
	_, maybe, err := r.sendEnsure(ctx, call, topo, acc, password, logf)
	d := r.accountDetail(topo, acc)
	d["reason"] = string(why)
	if err != nil {
		// Unknown outcomes included: the account may exist.
		if maybe {
			r.auditAccount("replica_account_create", srv.ID, d, textCreateUnknown, by)
		}
		r.abandonAccount(acc.ID)
		release()
		return acc, none, err
	}
	r.auditAccount("replica_account_create", srv.ID, d, "ok", by)
	acc.EnsuredOn = topo.MasterServerID
	return acc, release, nil
}

// abandonAccount marks a row still in state "membuat" for dropping, and
// reports whether it did.
func (r *Runner) abandonAccount(id int64) bool {
	marked, err := r.d.Store.DropCreatingAccount(id, r.now())
	if err != nil {
		// The row stays "membuat": the orphan pass takes it.
		r.log.Warn("abandoned replica account not marked", "account_id", id, "err", err)
	}
	return marked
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
// logs in from its replica. It never changes the row's state. logf, when not
// nil, receives the job log lines.
func (r *Runner) ensureReplicaAccount(ctx context.Context, call agentCall, topo store.Topology, acc store.ReplicaAccount,
	logf func(level, format string, args ...any)) error {
	if _, err := r.accountCA(topo); err != nil {
		return err
	}
	var password string
	err := func() error {
		unlock, err := r.lockAccounts(ctx, topo.ID)
		if err != nil {
			return r.accountCause(err)
		}
		defer unlock()
		if blocked := r.masterBlocked(topo.MasterServerID); blocked != nil {
			return blocked
		}
		row, err := r.accountRow(acc)
		if err != nil {
			return r.accountCause(err)
		}
		if row.State == store.AccountDrop {
			msg := fmt.Sprintf(textAccountMarked, row.Name)
			return &accountError{Msg: msg, Short: msg}
		}
		if password, err = r.accountPassword(row); err != nil {
			return r.accountCause(err)
		}
		return r.ensureAndAudit(ctx, call, topo, row, password, logf)
	}()
	if err != nil {
		return err
	}
	_, err = r.proveLogin(ctx, call, topo, acc.ServerID, acc, password, textNotProven)
	return err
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

// masterBlocked is nil when accounts on the server may be touched, else why
// not: it is quarantined (P606) or its record cannot be read (P609).
func (r *Runner) masterBlocked(serverID int64) *accountError {
	srv, err := r.d.Store.GetServer(serverID)
	var msg string
	switch name := r.nameOf(serverID); {
	case err != nil:
		r.log.Warn("replica accounts left: the master cannot be read", "server_id", serverID, "err", err)
		msg = fmt.Sprintf(textMasterUnreadable, name)
	case srv.Role == store.RoleQuarantined:
		msg = fmt.Sprintf(textMasterQuarantined, name, name)
	default:
		return nil
	}
	return &accountError{Msg: msg, Short: msg}
}

// scheduleAccountPass has the topology's debts paid at at, unless a pass is
// already due before then (which schedules the next one itself).
func (r *Runner) scheduleAccountPass(topologyID int64, at time.Time) {
	r.accountsMu.Lock()
	defer r.accountsMu.Unlock()
	if due, ok := r.accountDue[topologyID]; ok && !due.After(at) {
		return
	}
	if r.accountDue == nil {
		r.accountDue = map[int64]time.Time{}
	}
	r.accountDue[topologyID] = at
	after := r.accountAfter
	if after == nil {
		after = r.afterOrClose
	}
	after(at.Sub(r.now()), func() {
		r.accountsMu.Lock()
		if r.accountDue[topologyID].Equal(at) {
			delete(r.accountDue, topologyID)
		}
		r.accountsMu.Unlock()
		r.payDebtsPass(r.base, topologyID)
	})
}

// afterOrClose runs f after d on a goroutine Close waits for, unless the
// Runner closes first.
func (r *Runner) afterOrClose(d time.Duration, f func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-r.base.Done():
		case <-t.C:
			f()
		}
	}()
}

// dropLocked is dropReplicaAccount under the topology's account lock.
func (r *Runner) dropLocked(ctx context.Context, topo store.Topology, acc store.ReplicaAccount) (bool, error) {
	row, err := r.accountRow(acc)
	if err != nil {
		return false, r.accountCause(err)
	}
	if row.State != store.AccountDrop {
		msg := fmt.Sprintf(textAccountNotMarked, row.Name)
		return false, &accountError{Msg: msg, Short: msg}
	}
	// An ensure's error left on the row is not a delayed drop.
	delayed := row.LastError
	if strings.HasPrefix(delayed, textEnsureFailed) {
		delayed = ""
	}
	var res proto.DropReplicaAccountResult
	var cause *accountError
	sent := r.now()
	if blocked := r.masterBlocked(topo.MasterServerID); blocked != nil {
		cause = blocked
	} else if err = r.directCallInto(ctx, topo.MasterServerID, "mysql.dropReplicaAccount",
		proto.DropReplicaAccountParams{Name: row.Name}, &res); err != nil {
		if ctx.Err() != nil {
			return false, r.accountCause(ctx.Err()) // the panel stops: nothing to record
		}
		if cause = r.oldAccountAgent(topo.MasterServerID, err); cause == nil {
			// The drop sends no password; the topology's is kept out of
			// whatever the agent says.
			check, _ := r.replPassword(topo)
			cause = r.accountCause(err, check)
		}
	} else if res.Remaining != 0 {
		msg := fmt.Sprintf(textSessionsRemain, res.Remaining)
		cause = &accountError{Msg: msg, Short: msg}
	} else if sent.Before(row.UnsettledUntil) {
		// An unanswered ensure may still create the account after this
		// drop: it is sent again when that can no longer be.
		cause = &accountError{Msg: textDropUnsettled, Short: textDropUnsettled}
		r.scheduleAccountPass(topo.ID, row.UnsettledUntil)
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
	r.payDebtsWhile(ctx, topologyID, nil)
}

// payDebtsPass is payAccountDebts as a pass of its own runs it (on connect,
// a timer, daily): nothing is sent while the topology's promote is
// unfinished (promoteUnfinished), nor to a master the topology has no more.
// A held pass is scheduled again. A job's own account work is not held.
func (r *Runner) payDebtsPass(ctx context.Context, topologyID int64) {
	r.payDebtsWhile(ctx, topologyID, func(topo store.Topology) bool {
		now, err := r.d.Store.GetTopology(topo.ID)
		if err == nil && now.MasterServerID == topo.MasterServerID && !r.promoteUnfinished(now) {
			return false
		}
		r.scheduleAccountPass(topo.ID, r.now().Add(agentRequestLimit+accountSettleMargin))
		return true
	})
	// What the pass left on the master (on connect, a timer, daily).
	r.readAccounts(ctx, topologyID)
}

// promoteStand is what the records say of a topology's latest promote.
type promoteStand int

const (
	promoteOver   promoteStand = iota // none, or finished
	promoteOpen                       // may still change who the master is
	promoteUnread                     // a record cannot be read
)

// promoteUnfinished reports whether promoteStands of topo is not over:
// unreadable is never none.
func (r *Runner) promoteUnfinished(topo store.Topology) bool {
	return r.promoteStands(topo) != promoteOver
}

// promoteStands reads whether a promote of topo is queued, running or
// waiting, or stopped after mysql.promote was sent and can still be
// finished (unfinishedPromote's notion). A store or stored params that
// cannot be read answer promoteUnread, unless the promotion itself is
// recorded done or failed (nothing sent, or finished).
func (r *Runner) promoteStands(topo store.Topology) promoteStand {
	unread := func(err error) promoteStand {
		r.log.Warn("promote state not read; its master is left alone", "topology_id", topo.ID, "err", err)
		return promoteUnread
	}
	// The job exists on the old master before its promotion names it.
	if j, busy, err := r.d.Store.ActiveJobForServer(topo.MasterServerID); err != nil {
		return unread(err)
	} else if busy && isPromote(j.Kind) {
		return promoteOpen
	}
	prom, err := r.d.Store.LatestPromotion(topo.ID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && prom.JobID == "") {
		return promoteOver
	}
	if err != nil {
		return unread(err)
	}
	j, _, err := r.d.Store.GetJob(prom.JobID)
	if errors.Is(err, store.ErrNotFound) {
		return promoteOver
	}
	if err != nil {
		return unread(err)
	}
	switch j.Status {
	case store.JobSucceeded, store.JobCanceled:
		return promoteOver
	case store.JobQueued, store.JobRunning, store.JobWaiting:
		return promoteOpen
	}
	var st jobState
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil {
		if prom.Status == promotionDone || prom.Status == promotionFailed {
			return promoteOver
		}
		return unread(err)
	}
	if !(st.PromoteSent || st.PastPoint) {
		return promoteOver
	}
	reason, err := r.supersededBy(j)
	if err != nil {
		return unread(err)
	}
	if reason != "" {
		return promoteOver
	}
	return promoteOpen
}

// payDebtsWhile is payAccountDebts, asking held (nil: never) before
// anything is sent.
func (r *Runner) payDebtsWhile(ctx context.Context, topologyID int64, held func(store.Topology) bool) {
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
	if !r.d.Hub.IsOnline(topo.MasterServerID) || r.masterBlocked(topo.MasterServerID) != nil ||
		(held != nil && held(topo)) {
		return
	}
	r.dropOrphanAccounts(ctx, topologyID)
	ensure, drop, err := r.d.Store.AccountDebts(topologyID)
	if err != nil {
		r.log.Warn("replica account debts not read", "topology_id", topologyID, "err", err)
		return
	}
	for _, acc := range ensure {
		if ctx.Err() != nil || (held != nil && held(topo)) {
			return
		}
		password, err := r.accountPassword(acc)
		if err == nil {
			err = r.ensureAndAudit(ctx, r.directCallInto, topo, acc, password, nil)
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			cause := r.accountCause(err, password)
			r.log.Warn("replica account not ensured", "account", acc.Name, "server_id", topo.MasterServerID, "cause", cause.Short)
			if err := r.d.Store.SetAccountError(acc.ID, textEnsureFailed+cause.Short); err != nil {
				r.log.Warn("replica account error not stored", "account", acc.Name, "err", err)
			}
			// An agent that does not answer would hold the lock for every
			// account in turn.
			if cause.lost {
				r.rescheduleWaitingDrops(topo.ID)
				return
			}
		}
	}
	for _, acc := range drop {
		if ctx.Err() != nil || (held != nil && held(topo)) {
			return
		}
		_, err := r.dropLocked(ctx, topo, acc)
		if ae, ok := errors.AsType[*accountError](err); ok && ae.lost {
			r.rescheduleWaitingDrops(topo.ID)
			return
		}
	}
}

// rescheduleWaitingDrops gives a new timer to the drops that wait for an
// ensure's window, after a pass stopped before it reached them: the timer
// that started the pass is spent.
func (r *Runner) rescheduleWaitingDrops(topologyID int64) {
	_, drop, err := r.d.Store.AccountDebts(topologyID)
	if err != nil {
		r.log.Warn("replica account debts not read", "topology_id", topologyID, "err", err)
		return
	}
	for _, acc := range drop {
		if acc.LastError == textDropUnsettled {
			r.scheduleAccountPass(topologyID, r.now().Add(agentRequestLimit+accountSettleMargin))
			return
		}
	}
}

// dropOrphanAccounts marks for dropping the accounts nothing owns any more:
// rows left "membuat" that nothing is making (not in progress, no unfinished
// job of their server), and "aktif" rows of a server that is no replica, has
// no unfinished job and no replication channel (a Buat replika canceled after
// its connect step). A read that fails leaves the row.
func (r *Runner) dropOrphanAccounts(ctx context.Context, topologyID int64) {
	rows, err := r.d.Store.ReplicaAccounts(topologyID)
	if err != nil {
		r.log.Warn("replica accounts not read", "topology_id", topologyID, "err", err)
		return
	}
next:
	for _, row := range rows {
		if row.State == store.AccountDrop || r.accountInProgress(row.Name) {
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
		if row.State == store.AccountCreating {
			r.abandonAccount(row.ID)
		} else if r.neverFollows(ctx, row.ServerID) {
			if err := r.d.Store.MarkAccountDrop(row.ID, r.now()); err != nil {
				r.log.Warn("ownerless replica account not marked", "account", row.Name, "err", err)
			}
		}
	}
}

// neverFollows reports whether serverID is no replica of the panel and can no
// longer log in with an account of its own: it is deleted, or its status, read
// now, shows no replication channel. Unreadable is never none, and a server
// that does replicate keeps its account.
func (r *Runner) neverFollows(ctx context.Context, serverID int64) bool {
	if _, err := r.d.Store.GetReplicaByServer(serverID); !errors.Is(err, store.ErrNotFound) {
		return false
	}
	if _, err := r.d.Store.GetServer(serverID); errors.Is(err, store.ErrNotFound) {
		return true
	} else if err != nil {
		return false
	}
	if !r.d.Hub.IsOnline(serverID) {
		return false
	}
	var st proto.MySQLStatus
	if err := r.directCallInto(ctx, serverID, "mysql.status", nil, &st); err != nil {
		return false
	}
	return st.Replica == nil
}

// PayDebts pays the release debts, and the account debts of every topology
// whose master is online; the panel runs it daily.
func (r *Runner) PayDebts(ctx context.Context) {
	r.payReleaseDebts(ctx)
	topos, err := r.d.Store.ListTopologies()
	if err != nil {
		r.log.Warn("replica account debts not read", "err", err)
		return
	}
	for _, t := range topos {
		r.payDebtsPass(ctx, t.ID)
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
	r.payDebtsPass(ctx, topo.ID)
}

// dropJobAccount marks for dropping the account a failed or canceled job
// was making, and has a pass drop it soon: the master page says the panel
// keeps trying. An active one stays.
func (r *Runner) dropJobAccount(topologyID int64, st jobState) {
	if st.AccountID != 0 && r.abandonAccount(st.AccountID) {
		r.scheduleAccountPass(topologyID, r.now().Add(cancelAccountPass))
	}
}

// dropStoredJobAccount is dropJobAccount from a job's stored params.
func (r *Runner) dropStoredJobAccount(j store.Job) {
	var st jobState
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil {
		return // the orphan pass takes the row
	}
	r.dropJobAccount(j.TopologyID, st)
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

// masterAccountList is what the last read of a master's account list found: the
// replica accounts the panel had no row for, by name.
type masterAccountList struct {
	topologyID int64
	unknown    []unknownAccount
}

type unknownAccount struct {
	name     string
	hosts    []string
	sessions int
}

// maxUnknownAccounts bounds the accounts one read keeps: an agent's list
// decides how many texts and audit rows there are.
const maxUnknownAccounts = 50

// ReadMasterAccounts reads the replica accounts of the master masterID and
// keeps those the panel has no row for (MasterAccountNotes); each new one is
// audited. Nothing is ever dropped for being unknown. An account recorded as
// dropped from this master that it still lists is owed again. A server that
// is no master, or whose topology's promote is unfinished, is not asked; then,
// and on an error, what was last read stays.
func (r *Runner) ReadMasterAccounts(ctx context.Context, masterID int64) error {
	topo, err := r.d.Store.GetTopologyByMaster(masterID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	// No ensure or drop of this panel runs between the list and the rows.
	unlock, err := r.lockAccounts(ctx, topo.ID)
	if err != nil {
		return err
	}
	defer unlock()
	if topo, err = r.d.Store.GetTopology(topo.ID); err != nil {
		return err
	}
	if topo.MasterServerID != masterID || r.promoteUnfinished(topo) {
		return nil
	}
	var res proto.ReplicaAccountsResult
	if err := r.directCallInto(ctx, masterID, "mysql.replicaAccounts", nil, &res); err != nil {
		return err
	}
	rows, err := r.d.Store.ReplicaAccounts(topo.ID)
	if err != nil {
		return err
	}
	// Another topology's account is not unknown: a former full replica
	// holds its siblings'.
	held, err := r.d.Store.HeldAccountNames()
	if err != nil {
		return err
	}
	byName := make(map[string]store.ReplicaAccount, len(rows))
	for _, row := range rows {
		byName[row.Name] = row
	}
	found := masterAccountList{topologyID: topo.ID}
	at := map[string]int{}
	for _, a := range res.Accounts {
		if row, known := byName[a.Name]; known {
			if row.State == store.AccountDrop && row.DroppedOn == masterID {
				if err := r.d.Store.SetAccountDropped(row.ID, 0, r.now()); err != nil {
					return err
				}
				row.DroppedOn = 0
				byName[a.Name] = row
			}
			continue
		}
		if held[a.Name] || a.Name == topo.ReplUser || strings.HasPrefix(a.Name, cloneUserPrefix) {
			continue
		}
		i, seen := at[a.Name]
		if !seen {
			if len(found.unknown) == maxUnknownAccounts {
				continue
			}
			i = len(found.unknown)
			at[a.Name] = i
			// The sessions are counted by name, the same on every row.
			found.unknown = append(found.unknown, unknownAccount{name: a.Name, sessions: a.Sessions})
		}
		found.unknown[i].hosts = append(found.unknown[i].hosts, a.Host)
	}
	r.accountsMu.Lock()
	before := r.accountsFound[masterID]
	if r.accountsFound == nil {
		r.accountsFound = map[int64]masterAccountList{}
	}
	r.accountsFound[masterID] = found
	r.accountsMu.Unlock()
	for _, a := range found.unknown {
		if before.topologyID == topo.ID && slices.ContainsFunc(before.unknown, func(b unknownAccount) bool { return b.name == a.name }) {
			continue
		}
		password, _ := r.replPassword(topo)
		hosts := make([]string, len(a.hosts))
		for i, host := range a.hosts {
			hosts[i] = shownAddr(host, password)
		}
		r.auditAccount("replica_account_unknown", masterID, map[string]any{"master": r.nameOf(masterID),
			"account": shownAddr(a.name, password), "host": strings.Join(hosts, ", "), "sessions": a.sessions,
			"topology_id": topo.ID}, "ok", actor{})
	}
	return nil
}

// sqlAccount is 'name'@'host' as a text names it and as root can paste it
// into a statement: both may come from an agent, so each is made one line and
// kept inside its quotes.
func sqlAccount(name, host string, secrets ...string) string {
	quote := func(s string) string {
		s = agentPart(scrub(s, secrets...), 255)
		return "'" + strings.NewReplacer(`\`, `\\`, `'`, `''`).Replace(s) + "'"
	}
	return quote(name) + "@" + quote(host)
}

// MasterAccountNotes is what the master page says about the accounts of the
// topology's master: owed, the released accounts it is not known to be clean
// of (from the store), and unknown, the accounts of the last read that the
// panel has no row for. It asks no agent. A record that cannot be read is
// logged and says nothing.
func (r *Runner) MasterAccountNotes(topologyID int64) (owed, unknown []string) {
	topo, err := r.d.Store.GetTopology(topologyID)
	if err != nil {
		r.log.Warn("replica account notes not read", "topology_id", topologyID, "err", err)
		return nil, nil
	}
	rows, err := r.d.Store.ReplicaAccounts(topologyID)
	if err != nil {
		r.log.Warn("replica account notes not read", "topology_id", topologyID, "err", err)
		return nil, nil
	}
	password, _ := r.replPassword(topo)
	known := make(map[string]bool, len(rows))
	for _, row := range rows {
		known[row.Name] = true
		if row.State != store.AccountDrop || row.DroppedOn == topo.MasterServerID {
			continue
		}
		cause := strings.TrimRight(row.LastError, ". ")
		// An ensure's error left on the row is not why the drop is owed.
		if cause == "" || strings.HasPrefix(cause, textEnsureFailed) {
			cause = textDropNoCause
			if !r.d.Hub.IsOnline(topo.MasterServerID) {
				cause = textDropMasterAway
			}
		}
		owed = append(owed, fmt.Sprintf(textAccountsStillThere, sqlAccount(row.Name, row.Host, password), cause))
	}
	r.accountsMu.Lock()
	found := r.accountsFound[topo.MasterServerID]
	r.accountsMu.Unlock()
	if found.topologyID != topo.ID {
		return owed, nil
	}
	held, err := r.d.Store.HeldAccountNames()
	if err != nil {
		r.log.Warn("replica account notes not read", "topology_id", topologyID, "err", err)
		return owed, nil
	}
	for _, a := range found.unknown {
		if known[a.name] || held[a.name] {
			continue
		}
		names := make([]string, len(a.hosts))
		for i, host := range a.hosts {
			names[i] = sqlAccount(a.name, host, password)
		}
		list := strings.Join(names, ", ")
		unknown = append(unknown, fmt.Sprintf(textUnknownAccounts, list, strconv.Itoa(a.sessions), list))
	}
	return owed, unknown
}

// unknownAccountInUse reports whether the last read of topo's master lists,
// with sessions, an account named for serverID that the panel has no row
// for. It asks no agent; rows that cannot be read report none.
func (r *Runner) unknownAccountInUse(topo store.Topology, serverID int64) bool {
	r.accountsMu.Lock()
	found := r.accountsFound[topo.MasterServerID]
	r.accountsMu.Unlock()
	if found.topologyID != topo.ID {
		return false
	}
	rows, err := r.d.Store.ReplicaAccounts(topo.ID)
	if err != nil {
		r.log.Warn("replica accounts not read", "topology_id", topo.ID, "err", err)
		return false
	}
	held, err := r.d.Store.HeldAccountNames()
	if err != nil {
		r.log.Warn("replica accounts not read", "topology_id", topo.ID, "err", err)
		return false
	}
	prefix := fmt.Sprintf("dbpanel_r%d_", serverID)
	return slices.ContainsFunc(found.unknown, func(a unknownAccount) bool {
		return a.sessions > 0 && strings.HasPrefix(a.name, prefix) && !held[a.name] &&
			!slices.ContainsFunc(rows, func(row store.ReplicaAccount) bool { return row.Name == a.name })
	})
}

// readAccounts is ReadMasterAccounts of topologyID's current master, with a
// failure logged.
func (r *Runner) readAccounts(ctx context.Context, topologyID int64) {
	topo, err := r.d.Store.GetTopology(topologyID)
	if err == nil && r.d.Hub.IsOnline(topo.MasterServerID) {
		err = r.ReadMasterAccounts(ctx, topo.MasterServerID)
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) && ctx.Err() == nil {
		r.log.Warn("master's replica accounts not read", "topology_id", topologyID, "err", logErr(err))
	}
}

// readAccountsSoon is readAccounts on a goroutine Close waits for.
func (r *Runner) readAccountsSoon(topologyID int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		r.readAccounts(r.base, topologyID)
	}()
}
