package orchestrator

// "Perbaiki sambungan replikasi": a replica gets a new replication account
// on its master, without copying data. Used when the master refuses the
// account (the replica's address changed), when replication does not verify
// the master's certificate, when the panel has no account of its own for the
// replica, and when the recorded account cannot be put on the master.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The audit actions of the repair (labels in web/handlers_audit.go).
// "repair_link_start" is the web's.
const (
	auditRepairDone   = "repair_link_done"
	auditRepairFailed = "repair_link_failed"
)

// repairJobsRead is how many of the replica's latest jobs are searched for
// an address an earlier repair wrote.
const repairJobsRead = 100

// verbRepair names the button in P651 and P652.
const verbRepair = "Perbaiki sambungan replikasi"

// RepairState is why "Perbaiki sambungan replikasi" is or is not offered.
type RepairState int

const (
	RepairOffered RepairState = iota
	RepairNotNeeded
	// RepairOtherState: the row is not ready or attention, or the server is
	// quarantined.
	RepairOtherState
	// RepairBusy: an unfinished job, or a promote that may still replace the
	// master.
	RepairBusy
	RepairHeld
	// RepairOtherSource: a live report with MySQL up shows no channel, or
	// another source than the topology's.
	RepairOtherSource
)

// RepairOffer is what the replica page shows of the repair. Text is the
// banner (P539 or P540), "" for none; OldAccountKnown: the panel records
// the account the replica uses now.
type RepairOffer struct {
	State           RepairState
	Text            string
	OldAccountKnown bool
	// UnknownInUse: the last read of the master lists an account of this
	// server that the panel does not record, with sessions.
	UnknownInUse bool
}

func repairLinkStepNames() []string {
	return []string{"Periksa sambungan", stepInstallCert, stepAccountName, "Ganti akun di replika", "Verifikasi"}
}

// RepairDialogText is P541.
func RepairDialogText(replica, master string, oldAccountKnown, unknownInUse bool) string {
	old := textRepairKeepsOld
	switch {
	case oldAccountKnown && unknownInUse:
		old = textRepairDropsRecorded
	case oldAccountKnown:
		old = textRepairDropsOld
	}
	return fmt.Sprintf(textRepairDialog, replica, master, old)
}

// sameSource reports whether host and port are topo's replication source.
func sameSource(topo store.Topology, host string, port int) bool {
	return strings.EqualFold(host, topo.SourceHost) && port == topo.SourcePort
}

// pinsOtherSource reports whether the pin of a report names another source
// than topo's; no pin names none.
func pinsOtherSource(topo store.Topology, pin string) bool {
	if pin == "" {
		return false
	}
	host, port, err := net.SplitHostPort(pin)
	if err != nil {
		return true
	}
	n, err := strconv.Atoi(port)
	return err != nil || !sameSource(topo, host, n)
}

// RepairOffer judges rep from the panel's records and, when there is one,
// the replica's live report. It asks no agent.
func (r *Runner) RepairOffer(rep store.Replica) (RepairOffer, error) {
	state := func(s RepairState) (RepairOffer, error) { return RepairOffer{State: s}, nil }
	fail := func(err error) (RepairOffer, error) { return RepairOffer{State: RepairOtherState}, err }
	if !canChangeState(rep.State) {
		return state(RepairOtherState)
	}
	srv, err := r.d.Store.GetServer(rep.ServerID)
	if err != nil {
		return fail(err)
	}
	v, live := r.liveView(rep.ServerID)
	live = live && v.Snap != nil
	if srv.Role == store.RoleQuarantined || (live && v.Snap.PinError == "" && v.Snap.RolePin == store.RoleQuarantined) {
		return state(RepairOtherState)
	}
	topo, err := r.d.Store.GetTopology(rep.TopologyID)
	if err != nil {
		return fail(err)
	}
	_, busy, err := r.repairBlocker(topo, rep.ServerID)
	if err != nil {
		return fail(err)
	}
	if busy {
		return state(RepairBusy)
	}
	hv, err := r.HeldView(rep.ServerID)
	if hv.Held {
		return state(RepairHeld)
	}
	if err != nil {
		return fail(err)
	}
	var rs *proto.ReplicaStatus
	if live && v.Snap.MySQLOK {
		rs = v.Snap.Replica
		if rs == nil || !sameSource(topo, rs.SourceHost, rs.SourcePort) || pinsOtherSource(topo, v.Snap.SourcePin) {
			return state(RepairOtherSource)
		}
	}
	acc, err := r.d.Store.ActiveReplicaAccount(rep.ServerID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return fail(err)
	}
	known := err == nil && acc.TopologyID == topo.ID
	inUse := r.unknownAccountInUse(topo, rep.ServerID)
	offer := RepairOffer{State: RepairOffered, OldAccountKnown: known, UnknownInUse: inUse}
	switch {
	case rs != nil && (rs.LastIOErrno == 1045 || rs.LastIOErrno == 1130) && rs.IORunning != "Yes":
		// The address the account is for is the one the agent connected
		// from when it was made: only then does a new one say it moved.
		if known && acc.AgentIP == acc.Host && srv.AgentIP != "" && srv.AgentIP != acc.Host {
			offer.Text = fmt.Sprintf(textRepairAddressChanged, srv.Name, acc.Host, srv.AgentIP)
		} else {
			offer.Text = fmt.Sprintf(textRepairRefused, r.nameOf(topo.MasterServerID))
		}
	case ReplicaUnverified(rep), rs != nil && !rs.SSLVerifyServerCert, !known,
		// A panel restored from an older backup records an account the
		// replica no longer uses.
		inUse,
		// The master holds it in another shape, so no ensure will ever
		// make it right: a new account is the way out.
		strings.Contains(acc.LastError, proto.PhraseAccountDiffers):
	default:
		return state(RepairNotNeeded)
	}
	return offer, nil
}

// repairBlocker reports whether something that must finish first works on the
// replica or its master: a job of the replica, Siapkan master of the master
// (which changes what the replica connects to), or a promote of the topology
// that runs or may still replace the master. server is the one that job is
// on; the master's when the promote's record or job cannot be read.
func (r *Runner) repairBlocker(topo store.Topology, serverID int64) (server int64, busy bool, err error) {
	if _, busy, err = r.d.Store.ActiveJobForServer(serverID); err != nil || busy {
		return serverID, busy, err
	}
	j, busy, err := r.d.Store.ActiveJobForServer(topo.MasterServerID)
	if err != nil || (busy && j.Kind == KindPrepareMaster) {
		return topo.MasterServerID, err == nil, err
	}
	j, busy, err = r.d.Store.ActiveJobForTopology(topo.ID, KindPromotePlanned, KindPromoteEmergency)
	if err != nil || busy {
		return j.ServerID, busy, err
	}
	prom, stand := r.masterBeingReplaced(topo)
	if stand == promoteOver {
		return 0, false, nil
	}
	if job, _, err := r.d.Store.GetJob(prom.JobID); err == nil {
		return job.ServerID, true, nil
	}
	return topo.MasterServerID, true, nil
}

// refuseRepairToReplaced is the refusal of the repair, and of its Ulangi,
// while the master of the topology is being replaced.
func (r *Runner) refuseRepairToReplaced(topologyID int64) error {
	topo, err := r.d.Store.GetTopology(topologyID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return r.refuseAttachToReplaced(topo, verbRepair)
}

// StartRepairLink starts the repair_link job for the replica on
// replicaServerID; user is who asked. It is refused with P651 or P652 while
// the master is being replaced, else with P570 when RepairOffer does not
// offer it. It asks no agent: the job does.
func (r *Runner) StartRepairLink(ctx context.Context, replicaServerID int64, user string) (string, error) {
	r.startMu.Lock()
	defer r.startMu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	rep, err := r.d.Store.GetReplicaByServer(replicaServerID)
	if errors.Is(err, store.ErrNotFound) {
		return "", errors.New("server ini bukan replika")
	}
	if err != nil {
		return "", err
	}
	topo, err := r.d.Store.GetTopology(rep.TopologyID)
	if err != nil {
		return "", err
	}
	if err := r.refuseAttachToReplaced(topo, verbRepair); err != nil {
		return "", err
	}
	offer, err := r.RepairOffer(rep)
	if err != nil {
		return "", err
	}
	if offer.State != RepairOffered {
		return "", errors.New(textRepairUnavailable)
	}
	st := jobState{MasterServerID: topo.MasterServerID, RepairBy: user}
	return r.createJob(KindRepairLink, replicaServerID, topo.ID, st, repairLinkStepNames())
}

// repairSupersededBy is supersededBy for a repair_link job.
func (r *Runner) repairSupersededBy(j store.Job, st jobState, stErr error) (string, error) {
	newer, err := r.d.Store.NewerJobExists(j.ID, j.ServerID)
	if err != nil {
		return "", err
	} else if newer {
		return "server ini sudah punya pekerjaan yang lebih baru", nil
	}
	if stErr != nil {
		return "", stErr
	}
	rep, err := r.d.Store.GetReplicaByServer(j.ServerID)
	if errors.Is(err, store.ErrNotFound) {
		return "server ini tidak lagi terdaftar sebagai replika", nil
	}
	if err != nil {
		return "", err
	}
	srv, err := r.d.Store.GetServer(j.ServerID)
	if err != nil {
		return "", err
	}
	topo, err := r.d.Store.GetTopology(rep.TopologyID)
	if err != nil {
		return "", err
	}
	switch {
	case rep.TopologyID != j.TopologyID:
		return "server ini sekarang replika dari master lain", nil
	case srv.Role != store.RoleReplica:
		return "peran server ini sudah berubah", nil
	case topo.MasterServerID != st.MasterServerID:
		return "master topologi ini sudah berganti sejak pekerjaan ini dibuat", nil
	case !canChangeState(rep.State):
		return "replika di server ini sudah " + replicaStateText(rep.State), nil
	}
	return "", nil
}

// auditRepair writes the audit row of how a repair_link job ended; other
// kinds are ignored.
func (r *Runner) auditRepair(action string, j store.Job, outcome string) {
	if j.Kind != KindRepairLink {
		return
	}
	var st jobState
	if stored, _, err := r.d.Store.GetJob(j.ID); err == nil {
		j = stored
	}
	_ = json.Unmarshal([]byte(j.ParamsJSON), &st)
	r.auditAccount(action, j.ServerID, map[string]any{"replica": r.nameOf(j.ServerID),
		"master": r.nameOf(st.MasterServerID), "topology_id": j.TopologyID}, outcome, actor{User: st.RepairBy, JobID: j.ID})
}

// ---- the steps ----

func (jr *jobRun) repairLinkSteps() []step {
	names := repairLinkStepNames()
	return []step{{names[0], jr.repairCheck}, {names[1], jr.repairCert}, {names[2], jr.repairAccountStep},
		{names[3], jr.repairSwap}, {names[4], jr.repairVerify}}
}

// repairFailed is text, which says that nothing was changed, or P572 with
// short once an earlier part of the job changed something.
func (jr *jobRun) repairFailed(text, short string) error {
	if !jr.st.RepairChanged {
		return stepError(text)
	}
	replica, master := jr.serverName(jr.target()), jr.serverName(jr.master())
	cause := errors.New(short)
	return stepError(fmt.Sprintf(textAccountAfterChange, replica, master,
		fitCause(cause, textAccountAfterChange, replica, master, "")))
}

// repairAccountError is an account or address failure of the job.
func (jr *jobRun) repairAccountError(ctx context.Context, err error) error {
	if jr.st.RepairChanged {
		return jr.changedAccountError(ctx, err)
	}
	return accountStepError(err)
}

// applierFailed reports whether the applier stopped on an error.
func applierFailed(rs *proto.ReplicaStatus) bool {
	return rs.SQLRunning != "Yes" && rs.LastSQLErrno != 0
}

// repairStatus reads the replica as it is now and refuses one the repair
// must not touch: no channel to the topology's source, a pin of another, a
// hold, or an applier stopped on an error (R321: changing the account could
// discard what it has not applied).
func (jr *jobRun) repairStatus(ctx context.Context) (store.Topology, *proto.ReplicaStatus, error) {
	topo, err := jr.r.d.Store.GetTopology(jr.job.TopologyID)
	if err != nil {
		return topo, nil, err
	}
	var st proto.MySQLStatus
	if err := jr.call(ctx, jr.target(), "mysql.status", nil, &st); err != nil {
		return topo, nil, err
	}
	rs := st.Replica
	v, live := jr.r.liveView(jr.target())
	if rs == nil || st.HeldSince != 0 || !sameSource(topo, rs.SourceHost, rs.SourcePort) ||
		(live && v.Snap != nil && pinsOtherSource(topo, v.Snap.SourcePin)) {
		return topo, nil, jr.repairFailed(textRepairUnavailable, textRepairSourceShort)
	}
	if applierFailed(rs) {
		return topo, nil, jr.applierError(rs)
	}
	return topo, rs, nil
}

// applierError is P669.
func (jr *jobRun) applierError(rs *proto.ReplicaStatus) error {
	replica := jr.serverName(jr.target())
	said := fmt.Errorf("error %d: %s", rs.LastSQLErrno, jr.r.agentWords(jr.target(), rs.LastSQLError, maxLogLine))
	return stepError(fmt.Sprintf(textRepairApplierError, replica, fitCause(said, textRepairApplierError, replica, "")))
}

func (jr *jobRun) repairCheck(ctx context.Context, _ bool) (outcome, error) {
	replica, master := jr.serverName(jr.target()), jr.serverName(jr.master())
	if !jr.r.d.Hub.IsOnline(jr.master()) {
		return outcome{}, jr.repairFailed(fmt.Sprintf(textRepairMasterOffline, replica, master),
			fmt.Sprintf(textRepairMasterOfflineShort, master))
	}
	topo, _, err := jr.repairStatus(ctx)
	if err != nil {
		return outcome{}, err
	}
	view, err := jr.r.findSourceView(ctx, jr.call, topo, jr.target())
	if err != nil {
		return outcome{}, jr.repairAccountError(ctx, err)
	}
	// The address of the account the replica had when the job began.
	if jr.st.AccountID == 0 && jr.st.RepairOldIP == "" {
		acc, err := jr.r.d.Store.ActiveReplicaAccount(jr.target())
		switch {
		case err == nil && acc.TopologyID == topo.ID:
			jr.st.RepairOldIP = acc.Host
		case err != nil && !errors.Is(err, store.ErrNotFound):
			return outcome{}, err
		}
	}
	jr.st.RepairIP = view.IP
	if err := jr.saveState(); err != nil {
		return outcome{}, err
	}
	return done(textRepairSeen, view.IP), nil
}

// repairAddressChanged: the replica is seen from another address than its
// account was for.
func (jr *jobRun) repairAddressChanged() bool {
	return jr.st.RepairOldIP != "" && jr.st.RepairOldIP != jr.st.RepairIP
}

// panelWrote reports whether ip is an address the panel itself recorded for
// the replica: one an account of it was made for, or one a repair_link job
// set out to write (an attempt can write it and fail before any account).
func (jr *jobRun) panelWrote(ip string) (bool, error) {
	if ip == "" {
		return false, nil
	}
	if slices.Contains(jr.st.RepairWrote, ip) {
		return true, nil
	}
	rows, err := jr.r.d.Store.ReplicaAccounts(jr.job.TopologyID)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if row.ServerID == jr.target() && row.Host == ip {
			return true, nil
		}
	}
	jobs, err := jr.r.d.Store.ListJobsForServer(jr.target(), repairJobsRead)
	if err != nil {
		return false, err
	}
	for _, j := range jobs {
		var st jobState
		if j.Kind == KindRepairLink && json.Unmarshal([]byte(j.ParamsJSON), &st) == nil && slices.Contains(st.RepairWrote, ip) {
			return true, nil
		}
	}
	return false, nil
}

// repairCert compares the address the master sees the replica from with what
// the panel's record and the replica's certificate hold now, and follows it
// whenever they differ, before the account for that address is made. An
// address the panel did not write (a name, or one the operator set) is kept
// (followReplicaAddress says so).
func (jr *jobRun) repairCert(ctx context.Context, _ bool) (outcome, error) {
	srv, err := jr.r.d.Store.GetServer(jr.target())
	if err != nil {
		return outcome{}, err
	}
	current, _ := proto.UsableAccountIP(srv.Address)
	old := jr.st.RepairOldIP
	if current == jr.st.RepairIP {
		rec, err := jr.r.d.Store.GetServerTLS(jr.target())
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return outcome{}, err
		}
		// A record that names no host tells nothing to compare with.
		if err != nil || len(rec.Hosts) == 0 || CertNamesHost(rec.Hosts, current) {
			return skipped(textRepairSameAddress), nil
		}
	} else {
		ours, err := jr.panelWrote(current)
		if err != nil {
			return outcome{}, err
		}
		switch {
		case ours:
			old = current
		case !jr.repairAddressChanged():
			return skipped(textRepairSameAddress), nil
		}
		// Kept with the job before the record changes.
		jr.st.RepairWrote = append(jr.st.RepairWrote, jr.st.RepairIP)
		if err := jr.saveState(); err != nil {
			return outcome{}, err
		}
	}
	by := actor{User: jr.st.RepairBy, JobID: jr.job.ID, logf: jr.logf}
	if err := jr.r.followReplicaAddress(ctx, jr.target(), old, jr.st.RepairIP, by, jr.logf); err != nil {
		if ctx.Err() != nil {
			return outcome{}, err
		}
		format := textRepairCertFailed
		if strings.Contains(err.Error(), proto.PhraseClientCertAccounts) {
			format += " " + textClientCert
		}
		name := jr.serverName(jr.target())
		// The short cause: no "nothing was changed" of its own, which may
		// not be true of this job.
		cause := errors.New(jr.r.accountCause(err).Short)
		return outcome{}, stepError(fmt.Sprintf(format, name, fitCause(cause, format, name, "")))
	}
	if srv, err = jr.r.d.Store.GetServer(jr.target()); err != nil {
		return outcome{}, err
	}
	if now, _ := proto.UsableAccountIP(srv.Address); now != jr.st.RepairIP {
		return done(textRepairSeen, jr.st.RepairIP), nil
	}
	jr.st.RepairChanged = true
	jr.save()
	if old == jr.st.RepairIP {
		old = current
	}
	return done(textRepairAddressDone, old, jr.st.RepairIP), nil
}

// repairAccount is the account the job gives the replica: its own from
// this run; on "Ulangi" its own "aktif" one for the same address, after its
// login proof; else a new one. An account the replica already had is never
// taken over: it may be the one that cannot work.
func (jr *jobRun) repairAccount(ctx context.Context, topo store.Topology) (store.ReplicaAccount, error) {
	var none store.ReplicaAccount
	if jr.st.AccountID != 0 {
		acc, err := jr.r.accountRow(store.ReplicaAccount{ID: jr.st.AccountID, TopologyID: topo.ID})
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return none, err
		case acc.Host != jr.st.RepairIP || acc.State == store.AccountDrop:
		case acc.State == store.AccountCreating:
			return acc, nil
		default:
			err := jr.r.ensureReplicaAccount(ctx, jr.call, topo, acc, jr.logf)
			if err == nil {
				return acc, nil
			}
			if !errors.Is(err, errAccountDiffers) {
				return none, err
			}
		}
	}
	acc, release, err := jr.r.makeReplicaAccount(ctx, jr.call, topo, jr.target(),
		sourceView{IP: jr.st.RepairIP}, reasonRepair, actor{User: jr.st.RepairBy, JobID: jr.job.ID}, jr.logf)
	if err != nil {
		// The account it was making is marked for dropping: drop it now.
		if ctx.Err() == nil {
			jr.r.payAccountDebts(ctx, topo.ID)
		}
		return none, err
	}
	defer release()
	jr.st.AccountID, jr.st.AccountIP = acc.ID, acc.Host
	if err := jr.saveState(); err != nil {
		jr.r.abandonAccount(acc.ID)
		return none, err
	}
	return acc, nil
}

func (jr *jobRun) repairAccountStep(ctx context.Context, _ bool) (outcome, error) {
	topo, err := jr.r.d.Store.GetTopology(jr.job.TopologyID)
	if err != nil {
		return outcome{}, err
	}
	acc, err := jr.repairAccount(ctx, topo)
	if err != nil {
		return outcome{}, jr.repairAccountError(ctx, err)
	}
	return done(textAccountReady, acc.Name, acc.Host), nil
}

// repairStartPaused runs the applier of a replica the operator stopped
// through the panel, before the account change (R321): with both threads
// stopped the change would discard the relay log. The receiver may well
// fail to start with the refused account, so the answer is judged by the
// status read after it.
func (jr *jobRun) repairStartPaused(ctx context.Context, rs *proto.ReplicaStatus) error {
	rep, err := jr.r.d.Store.GetReplicaByServer(jr.target())
	if err != nil {
		return err
	}
	if !rep.Paused || rs.SQLRunning == "Yes" {
		return nil
	}
	// From here the job has changed something: no later text may say that
	// nothing was.
	jr.st.RepairChanged = true
	if err := jr.saveState(); err != nil {
		return err
	}
	_, serr := jr.startReplicaOn(ctx, jr.target())
	if ctx.Err() != nil {
		return ctx.Err()
	}
	_, now, err := jr.repairStatus(ctx)
	if err != nil {
		return err
	}
	if now.SQLRunning != "Yes" {
		if serr != nil {
			return serr
		}
		return stepError(fmt.Sprintf(textRepairApplierNotRunning, jr.serverName(jr.target())))
	}
	if err := jr.r.d.Store.SetReplicaPaused(jr.target(), false); err != nil {
		return err
	}
	jr.r.replicaChanged(jr.target())
	jr.logf("info", "%s", textRepairStarted)
	return nil
}

func (jr *jobRun) repairSwap(ctx context.Context, _ bool) (outcome, error) {
	topo, rs, err := jr.repairStatus(ctx)
	if err != nil {
		return outcome{}, err
	}
	if err := jr.repairStartPaused(ctx, rs); err != nil {
		return outcome{}, err
	}
	acc, err := jr.repairAccount(ctx, topo)
	if err != nil {
		return outcome{}, jr.repairAccountError(ctx, err)
	}
	password, err := jr.r.accountPassword(acc)
	if err != nil {
		return outcome{}, err
	}
	ca, err := jr.trustCA(ctx, jr.target())
	if err != nil {
		return outcome{}, err
	}
	// tls_verified describes the source configured now (SEC-63c).
	if err := jr.r.d.Store.SetReplicaTLSVerified(jr.target(), false); err != nil {
		return outcome{}, err
	}
	// Active before the command leaves: from here the replica may be using
	// the account, so no failure may drop it.
	if err := jr.r.d.Store.ActivateReplicaAccount(acc.ID, jr.r.now()); err != nil {
		return outcome{}, err
	}
	jr.st.RepairChanged = true
	jr.save()
	var after proto.ReplicaStatus
	if err := jr.call(ctx, jr.target(), "mysql.setReplicationAccount",
		proto.SetReplicationAccountParams{User: acc.Name, Password: password, SSLCA: ca}, &after); err != nil {
		jr.logKeptBoth()
		if old := jr.r.oldAccountAgent(jr.target(), err); old != nil {
			return outcome{}, jr.changedAccountError(ctx, old)
		}
		return outcome{}, err
	}
	return done(textRepairSwapped, acc.Name), nil
}

// logKeptBoth is P678.
func (jr *jobRun) logKeptBoth() {
	jr.logf("warn", textRepairKeptBoth, jr.serverName(jr.master()), jr.serverName(jr.target()))
}

// repairVerify proves the link: the answer of the account change does not.
func (jr *jobRun) repairVerify(ctx context.Context, _ bool) (_ outcome, err error) {
	proven := false
	defer func() {
		if err != nil && !proven {
			jr.logKeptBoth()
		}
	}()
	replica, master := jr.serverName(jr.target()), jr.serverName(jr.master())
	var st proto.MySQLStatus
	if err := jr.call(ctx, jr.target(), "mysql.status", nil, &st); err != nil {
		return outcome{}, err
	}
	rs := st.Replica
	// A stopped thread (both stay stopped after a change made while they
	// were) is started; a hold is left to the agent.
	if rs != nil && st.HeldSince == 0 && !applierFailed(rs) && (rs.IORunning == "No" || rs.SQLRunning != "Yes") {
		started, err := jr.startReplicaOn(ctx, jr.target())
		switch {
		case ctx.Err() != nil:
			return outcome{}, ctx.Err()
		case err != nil:
			jr.logf("warn", textRepairStartFailed, err)
			if err := jr.call(ctx, jr.target(), "mysql.status", nil, &st); err != nil {
				return outcome{}, err
			}
			rs = st.Replica
		default:
			rs = &started
		}
	}
	last, ok, err := jr.awaitVerifiedLink(ctx, jr.target(), rs)
	if err != nil {
		return outcome{}, err
	}
	if !ok {
		said := errors.New(unverifiedText(replica, last))
		return outcome{}, stepError(fmt.Sprintf(textRepairUnproven, replica, master,
			fitCause(said, textRepairUnproven, replica, master, "")))
	}
	proven = true
	if err := jr.r.d.Store.SetReplicaTLSVerified(jr.target(), true); err != nil {
		return outcome{}, err
	}
	if err := jr.dropOldAccounts(ctx); err != nil {
		return outcome{}, err
	}
	// The applier, read after the receiver is proven.
	var now proto.MySQLStatus
	if err := jr.call(ctx, jr.target(), "mysql.status", nil, &now); err != nil {
		return outcome{}, err
	}
	applying := now.Replica != nil && now.Replica.SQLRunning == "Yes"
	if applying {
		if err := jr.r.d.Store.SetReplicaPaused(jr.target(), false); err != nil {
			return outcome{}, err
		}
	}
	jr.r.replicaChanged(jr.target())
	jr.r.recordReplicas(ctx, jr.master())
	if jr.repairAddressChanged() {
		jr.logf("warn", textRepairOldAddress, jr.st.RepairOldIP, jr.st.RepairOldIP)
	}
	msg := fmt.Sprintf(textRepaired, replica)
	level := "info"
	if !applying {
		msg, level = fmt.Sprintf(textRepairSQLStopped, replica), "warn"
	}
	jr.logf(level, "%s", msg)
	return done("%s", msg), nil
}
