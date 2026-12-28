package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/husmin-fajrin/db-panel/internal/panel/hub"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The direct controls are single agent commands, not jobs: each is refused
// while the server has an unfinished job and when its role does not fit.
// The checks run under startMu; the agent commands do not (a job started
// in between is caught by its own checks of the replica's state).

// StopReplica stops replication on a ready replica and records it as
// paused by the operator. Paused is written first, so a health report
// taken between the stop and the write is never judged "Berhenti (di luar
// panel)"; it is cleared again when the stop fails.
func (r *Runner) StopReplica(ctx context.Context, serverID int64) error {
	if err := r.controllableReplica(serverID); err != nil {
		return err
	}
	if err := r.d.Store.SetReplicaPaused(serverID, true); err != nil {
		return err
	}
	defer r.replicaChanged(serverID)
	if err := r.directCall(ctx, serverID, "mysql.stopReplica", nil); err != nil {
		if perr := r.d.Store.SetReplicaPaused(serverID, false); perr != nil {
			r.log.Warn("clear paused after a failed stop", "server_id", serverID, "err", perr)
		}
		return err
	}
	return nil
}

// StartReplica starts replication on a ready replica and clears paused. It
// always sends the master's account (startReplicaParams): on a replica the
// agent holds after an unfinished promote, that account is the proof the
// agent needs to release the hold; released says the agent did (P140).
func (r *Runner) StartReplica(ctx context.Context, serverID int64) (released bool, err error) {
	if err := r.controllableReplica(serverID); err != nil {
		return false, err
	}
	if err := r.refuseHeldStartToReplaced(ctx, serverID); err != nil {
		return false, err
	}
	// One live call per server (PC-2): the button needs no password.
	release, err := r.flight("start:" + fmt.Sprint(serverID))
	if err != nil {
		return false, err
	}
	defer release()
	// The call is detached from the request: a client that hangs up must
	// not release the claim while the agent's handler still runs.
	ctx = context.WithoutCancel(ctx)
	sctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	params := r.startReplicaParams(ctx, serverID)
	// On a server the live report holds, a command without the master's
	// account is certain to be refused (P138): the panel says why itself
	// (P239). Its cause went to the panel's log in startReplicaParams.
	if params.Source == nil {
		if hv, err := r.HeldView(serverID); err == nil && hv.Held {
			return false, ErrHeldNoAccount
		}
	}
	var rs proto.ReplicaStatus
	warning, err := r.callWarn(sctx, serverID, "mysql.startReplica", params, &rs)
	if err != nil {
		return false, err
	}
	r.noteControlWarning(serverID, warning)
	if err := r.d.Store.SetReplicaPaused(serverID, false); err != nil {
		return false, err
	}
	r.replicaChanged(serverID)
	return rs.HoldReleased, nil
}

// refuseHeldStartToReplaced refuses Start replika on a held replica while the
// master of its topology is being replaced: the agent would release the hold
// on that master's proof. The status is asked only in that window, and a
// replica whose hold cannot be read is refused as a held one.
func (r *Runner) refuseHeldStartToReplaced(ctx context.Context, serverID int64) error {
	var refusal error
	if err := func() error {
		r.startMu.Lock()
		defer r.startMu.Unlock()
		rep, err := r.d.Store.GetReplicaByServer(serverID)
		if err != nil {
			return err
		}
		topo, err := r.d.Store.GetTopology(rep.TopologyID)
		if err != nil {
			return err
		}
		refusal = r.refuseAttachToReplaced(topo, "Start replika")
		return nil
	}(); err != nil || refusal == nil {
		return err
	}
	if hv, err := r.HeldView(serverID); err == nil && !hv.Held {
		var st proto.MySQLStatus
		if serr := r.directCallInto(ctx, serverID, "mysql.status", nil, &st); serr == nil && st.HeldSince == 0 {
			return nil
		}
	}
	return refusal
}

// Relock makes a ready replica read-only (super_read_only) again. The
// candidate of a sent, unfinished, not superseded promote that reads
// read_only OFF is refused (P167) before anything is sent, whatever its
// agent's version: locking it could leave no server that takes writes, and
// the promote job has the way out. read_only ON with super_read_only OFF,
// and a superseded promote, are relocked as before.
func (r *Runner) Relock(ctx context.Context, serverID int64) error {
	if err := r.controllableReplica(serverID); err != nil {
		return err
	}
	// One live call per server (PC-2): the button needs no password. The
	// claim covers the candidate read and the lock itself.
	release, err := r.flight("relock:" + fmt.Sprint(serverID))
	if err != nil {
		return err
	}
	defer release()
	ctx = context.WithoutCancel(ctx) // as StartReplica: the claim outlives a hang-up
	if err := r.refuseRelockOfOpenCandidate(ctx, serverID); err != nil {
		return err
	}
	var res proto.ReadOnlyResult
	err = r.directCallInto(ctx, serverID, "mysql.setReadOnly", proto.ReadOnlyParams{On: true}, &res)
	var warn string
	switch {
	case err == nil && res.Warning == "":
		return nil
	case err == nil:
		// The agent locked and held the server and said something (P295).
		warn = fmt.Sprintf(textHeldWarning, AgentQuoteN(r.nameOf(serverID), res.Warning, maxLogLine))
	default:
		// An agent from before the warning answers an error after it did
		// lock and hold the server (only skip_replica_start could not be
		// stored). The panel reads the server again and follows the read,
		// never the agent's words.
		var held bool
		if _, warn, held = r.heldAfterAgentError(ctx, serverID, err); !held {
			return err
		}
	}
	r.log.Warn("relock answered with a warning", "server", serverID, "warning", warn)
	r.startMu.Lock()
	j, st, ok, uerr := r.unfinishedPromote(serverID)
	r.startMu.Unlock()
	if uerr == nil && ok && st.CandidateServerID == serverID {
		r.appendJobLog(j.ID, "warn", warn)
	}
	return nil
}

// UnlockMaster lifts read-only on a topology's master.
func (r *Runner) UnlockMaster(ctx context.Context, serverID int64) error {
	r.startMu.Lock()
	err := func() error {
		if _, err := r.d.Store.GetTopologyByMaster(serverID); errors.Is(err, store.ErrNotFound) {
			return errors.New("server ini bukan master")
		} else if err != nil {
			return err
		}
		return r.refuseBusy(serverID, "server ini")
	}()
	r.startMu.Unlock()
	if err != nil {
		return err
	}
	return r.directCall(ctx, serverID, "mysql.setReadOnly", proto.ReadOnlyParams{On: false})
}

// controllableReplica refuses serverID unless it is a replica in state
// ready or attention without an unfinished job.
func (r *Runner) controllableReplica(serverID int64) error {
	r.startMu.Lock()
	defer r.startMu.Unlock()
	rep, err := r.d.Store.GetReplicaByServer(serverID)
	if errors.Is(err, store.ErrNotFound) {
		return errors.New("server ini bukan replika")
	}
	if err != nil {
		return err
	}
	if rep.State != store.ReplicaReady && rep.State != store.ReplicaAttention {
		return fmt.Errorf("replika %s; tombol ini hanya bisa dipakai saat replika siap atau perlu perhatian",
			replicaStateText(rep.State))
	}
	return r.refuseBusy(serverID, "server ini")
}

func (r *Runner) directCall(ctx context.Context, serverID int64, cmd string, params any) error {
	return r.directCallInto(ctx, serverID, cmd, params, nil)
}

// directCallInto is directCall with the agent's answer decoded into result.
func (r *Runner) directCallInto(ctx context.Context, serverID int64, cmd string, params, result any) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	return r.d.Hub.Call(ctx, serverID, cmd, params, result)
}

// DetachReplica stops managing the replica on serverID. On a replica that can
// be reached, a selective one is first given the check login
// (detachReplAccount, best effort), then replication is stopped, its
// configuration removed and the pinned replica role released; an error there
// keeps the replica registered. A replica that cannot be reached
// (replicaUnreachable) is sent nothing: the source its MySQL follows is
// recorded as a release debt (release_debt.go). Then, in one transaction, the
// replica row goes, its accounts are marked for dropping and the debt is
// recorded; the accounts are dropped on the master, which may be offline.
// super_read_only stays on. An old master whose quarantine has not ended
// (AwaitingRebuild) is refused (ErrAwaitingRebuild) before anything is sent.
//
// The candidate of its topology's sent, unfinished promote is refused
// with P86 while that promote's Ulangi can finish (promoteHold), before
// anything is sent: detaching it would make the promote superseded.
func (r *Runner) DetachReplica(ctx context.Context, serverID int64) (DetachResult, error) {
	var res DetachResult
	hold := r.readPromoteHold(ctx, serverID)
	if err := r.detachable(serverID, hold); err != nil {
		return res, err
	}
	unreachable, err := r.replicaUnreachable(ctx, serverID)
	if err != nil {
		return res, err
	}
	res.Unreachable = unreachable
	var warning string
	if !unreachable {
		// The login first, while the agent still pins the server replica and
		// replication is as the operator left it: a failure that leaves the
		// server writable ends the detach before anything changes.
		if warning, err = r.detachReplAccount(ctx, serverID); err != nil {
			return res, err
		}
		if err := r.directCall(ctx, serverID, "mysql.stopReplica", nil); err != nil {
			return res, fmt.Errorf("hentikan replikasi: %w", err)
		}
		if err := r.directCallWarn(ctx, serverID, "mysql.resetReplica", nil, nil); err != nil {
			return res, fmt.Errorf("hapus pengaturan replikasi: %w", err)
		}
		if err := r.directCallWarn(ctx, serverID, "mysql.releaseRole", nil, nil); err != nil {
			// A quarantined server refuses the release by design and keeps
			// its quarantine. Cancelling for it would leave a held server
			// with a promote record no way to be detached: only quarantined
			// does its agent reset the replication.
			if !r.reportsQuarantined(ctx, serverID) {
				return res, fmt.Errorf("lepas peran replika: %w", err)
			}
			r.log.Warn("role of a quarantined server kept on detach", "server_id", serverID, "err", logErr(err))
		}
	}
	topo, debt, mayBeMaster, err := r.removeDetached(serverID, hold, unreachable)
	if err != nil {
		return res, err
	}
	r.log.Info("replica detached", "server_id", serverID, "reachable", !unreachable)
	if debt != "" {
		r.auditAccount("release_debt_recorded", serverID,
			map[string]any{"replica": r.nameOf(serverID), "master": r.nameOf(topo.MasterServerID), "source": debt}, "ok", actor{})
	}
	if warning != "" {
		r.notePanelControlWarning(serverID, warning)
	}
	// The row is gone: what follows does not depend on the request.
	if res.Notice = r.dropDetached(context.WithoutCancel(ctx), topo, serverID, unreachable, mayBeMaster); res.Notice != "" {
		r.notePanelControlWarning(serverID, res.Notice)
	}
	// A failed job of the replica leaves no open job_failed behind.
	r.jobEnded(serverID, "")
	return res, nil
}

// reportsQuarantined reads a fresh report of serverID and reports whether it
// pins the server quarantined.
func (r *Runner) reportsQuarantined(ctx context.Context, serverID int64) bool {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	if err := r.d.Health.CheckNow(ctx, serverID); err != nil {
		r.log.Warn("fresh report not read", "server_id", serverID, "err", logErr(err))
	}
	v, live := r.liveView(serverID)
	return live && v.Snap != nil && v.Snap.PinError == "" && v.Snap.RolePin == store.RoleQuarantined
}

// removeDetached is DetachReplica's one transaction, under startMu with the
// refusals checked again. debt is the release debt recorded, "" none;
// mayBeMaster: it was recorded for the unproven candidate of a sent promote,
// read before the row goes (its removal supersedes the promote).
func (r *Runner) removeDetached(serverID int64, hold promoteHold, unreachable bool) (topo store.Topology, debt string,
	mayBeMaster bool, err error) {
	r.startMu.Lock()
	defer r.startMu.Unlock()
	if err := r.refuseAwaitingRebuild(serverID); err != nil {
		return topo, "", false, err
	}
	if err := r.refuseBusy(serverID, "server ini"); err != nil {
		return topo, "", false, err
	}
	if err := r.refuseCandidateDetach(serverID, hold); err != nil {
		return topo, "", false, err
	}
	rep, err := r.d.Store.GetReplicaByServer(serverID)
	if errors.Is(err, store.ErrNotFound) {
		return topo, "", false, errors.New("server ini bukan replika")
	}
	if err != nil {
		return topo, "", false, err
	}
	if topo, err = r.d.Store.GetTopology(rep.TopologyID); err != nil {
		return topo, "", false, err
	}
	if unreachable {
		if debt, err = r.followedSource(rep, topo); err != nil {
			return topo, "", false, err
		}
	}
	if debt != "" {
		if mayBeMaster, err = r.candidateUnproven(serverID, topo); err != nil {
			return topo, "", false, err
		}
	}
	if mayBeMaster {
		return topo, debt, true, r.d.Store.DetachUnprovenCandidateRow(serverID, debt, topo.MasterServerID, r.now())
	}
	return topo, debt, false, r.d.Store.DetachReplicaRow(serverID, debt, r.now())
}

// textDetachNoReplAccountStopped is shown on the page the detach returns to
// when the check login cannot be used on a selective replica: the master's
// agent can be told to forget it.
// host is the address the master's agent stores for the replica.
func textDetachNoReplAccountStopped(host string) string {
	return "Login pemeriksaan dbpanel_cek belum bisa dipakai di replika ini. Promote terencana berikutnya bisa ditolak " +
		"sampai root menjalankan forget-replica di master (sudo dbpanel agent forget-replica " + host + "). " +
		"Jalankan paling cepat satu menit sesudah pelepasan ini. " + textForgetOtherAddress
}

// textForgetOtherAddress follows a forget-replica command: the panel fills in
// the address it knows, but the master's list holds the one MySQL saw (a
// name, or another address behind NAT), which only the refusal shows.
const textForgetOtherAddress = "Bila perintah itu menjawab bahwa alamatnya tidak ada di daftar replika, " +
	"pakai alamat replika ini yang tertulis di pesan penolakan promote."

// textDetachMaybeWritable (P490) opens the refusal of a detach whose account
// step failed and may have left the replica name writable; the failure's own
// text follows.
func textDetachMaybeWritable(name string) string {
	return fmt.Sprintf("Replika %s belum dilepas: login pemeriksaan dbpanel_cek gagal dibuat di sana, dan server itu mungkin bisa ditulis sekarang. "+
		"Pastikan MySQL di server itu menjawab, jalankan di sana sebagai root MySQL: SET GLOBAL super_read_only = ON; "+
		"lalu tekan Lepas replika lagi. ", name)
}

// detachReplAccount makes the check login on a selective replica that is
// being detached, while its agent still pins it replica: once the
// role is released MySQL on the unassigned read-only server refuses the
// account, and the master still lists the server, so its agent would be
// refused at the next planned promote. An ordinary failure does not stop the
// detach: its warning is returned, for the caller to keep once the detach has
// succeeded. A failed first status read is ordinary (nothing could have been
// lifted). A failure of the account step itself that may have left the server
// writable (read in the server's state, never in the agent's words; unreadable
// counts as writable) is returned, with the way on (P490)
// before the agent's text, and the detach does not go on.
func (r *Runner) detachReplAccount(ctx context.Context, serverID int64) (warning string, err error) {
	rep, err := r.d.Store.GetReplicaByServer(serverID)
	if err != nil || len(rep.Databases) == 0 {
		return "", nil
	}
	_, password, err := r.replAccountOf(rep.TopologyID)
	asked := err == nil // the panel's own record failing asks the agent nothing
	var res proto.EnsureCheckAccountResult
	if asked {
		res, err = ensureReplAccount(ctx, r.directCallInto, serverID, password, nil)
	}
	if err == nil {
		if res.LoginOK {
			return "", nil
		}
		// Nothing was lifted or changed for a login that is already there.
		r.log.Warn("check login on detach cannot be used", "server_id", serverID)
		return r.noReplAccountText(serverID), nil
	}
	r.log.Warn("check login on detach", "server_id", serverID, "err", logErr(err))
	// Only a failure of the account step itself can have left the server
	// writable; a stored account that cannot be read, or a failed first status read,
	// lifted nothing.
	if asked && !accountNotTried(err) && !hub.NotSent(err) && r.maybeWritable(ctx, serverID) {
		if _, ok := fromAgent(err); ok {
			err = agentError(err, r.nameOf)
		}
		return "", fmt.Errorf("%s%w", textDetachMaybeWritable(r.nameOf(serverID)), err)
	}
	return r.noReplAccountText(serverID), nil
}

// noReplAccountText is the warning for a replica whose login could not be
// made.
func (r *Runner) noReplAccountText(serverID int64) string {
	host := fmt.Sprintf("#%d", serverID)
	if srv, err := r.d.Store.GetServer(serverID); err == nil {
		host = r.sourceHost(srv)
	}
	return textDetachNoReplAccountStopped(host)
}

// maybeWritable reports whether serverID may take writes from every account
// now: its flags cannot be read, super_read_only is off, or the agent reports
// a put-back that has not landed.
func (r *Runner) maybeWritable(ctx context.Context, serverID int64) bool {
	var st proto.MySQLStatus
	if err := r.directCallInto(ctx, serverID, "mysql.status", nil, &st); err != nil {
		return true
	}
	return !st.SuperReadOnly || st.PutBackPending != ""
}

func (r *Runner) detachable(serverID int64, hold promoteHold) error {
	r.startMu.Lock()
	defer r.startMu.Unlock()
	if _, err := r.d.Store.GetReplicaByServer(serverID); errors.Is(err, store.ErrNotFound) {
		return errors.New("server ini bukan replika")
	} else if err != nil {
		return err
	}
	// An old master whose quarantine has not ended stays quarantined at
	// its agent: detaching it would make the panel treat it as unassigned
	// (D-10).
	if err := r.refuseAwaitingRebuild(serverID); err != nil {
		return err
	}
	if err := r.refuseBusy(serverID, "server ini"); err != nil {
		return err
	}
	return r.refuseCandidateDetach(serverID, hold)
}

// refuseCandidateDetach refuses detaching serverID (P86) while hold says
// it is the candidate of its topology's sent, unfinished promote whose
// Ulangi can finish. A job changed since hold was read refuses with P6
// only that job's candidate: the promote holds no other replica (D0b,
// N2). Callers hold startMu.
func (r *Runner) refuseCandidateDetach(serverID int64, hold promoteHold) error {
	_, st, ok, err := r.unfinishedPromote(serverID)
	if err != nil || !ok || st.CandidateServerID != serverID {
		return err
	}
	held, err := r.refusePromoteUnfinished(serverID, hold)
	if err != nil || held == nil || !held.Candidate {
		return err
	}
	return &PromoteUnfinishedError{JobID: held.JobID, Candidate: true, Detach: true}
}

// DeleteServer removes a server that is not the panel's own, neither the
// master of a topology with replicas nor a registered replica, nor a
// quarantined old master whose cutover is pending, and has no unfinished
// job. A quarantined old master is deleted with the replica row of a
// failed rebuild. The agent job stored on its last create_replica job is
// canceled first (cancelAgentCopy), then its agent releases its pinned
// role (best effort; the agent may be offline; not asked for a quarantined
// server, which stays quarantined), then the server is deleted and its
// connection dropped. It answers store.ErrNotFound for an unknown server.
func (r *Runner) DeleteServer(ctx context.Context, serverID int64) error {
	return r.deleteServer(ctx, serverID, false)
}

// DeleteUnquarantined deletes a quarantined old master whose quarantine is
// still pending (a dead server that will not come back), as DeleteServer
// does otherwise; the web layer guards it with a typed confirmation. Any
// other server is refused with ErrNotQuarantinePending: its delete is the
// plain DeleteServer.
func (r *Runner) DeleteUnquarantined(ctx context.Context, serverID int64) error {
	return r.deleteServer(ctx, serverID, true)
}

func (r *Runner) deleteServer(ctx context.Context, serverID int64, unquarantined bool) error {
	hold := r.readPromoteHold(ctx, serverID)
	if err := r.deletable(serverID, unquarantined, hold); err != nil {
		return err
	}
	// After a panel restart its agent may still be copying for the last
	// rebuild (spec 5.1).
	r.cancelAgentCopy(ctx, serverID)
	// A master's replica accounts go with its topology: drop them first.
	r.dropAccountsBeforeDelete(ctx, serverID)
	srv, err := r.d.Store.GetServer(serverID)
	if err != nil {
		return err
	}
	// A quarantined server stays quarantined: its agent is not asked to
	// release the pin (it refuses anyway), whatever agent version it runs.
	if srv.Role != store.RoleQuarantined {
		rctx, cancel := context.WithTimeout(ctx, cancelTimeout)
		// A warning of the agent is kept for the page the delete returns to
		// (the server list), by the deleted server's id (R240).
		if err := r.directCallWarn(rctx, serverID, "mysql.releaseRole", nil, nil); err != nil {
			r.log.Warn("release role before delete", "server_id", serverID, "err", logErr(err))
		}
		cancel()
	}
	// No quarantine is put again on a server going away: the mark stops the
	// next one, the lock waits out one under way. Before startMu (the lock
	// order).
	defer r.markDeleting(serverID)()
	r.lockTarget(serverID)()
	r.startMu.Lock()
	defer r.startMu.Unlock()
	if err := r.deletableLocked(serverID, unquarantined, hold); err != nil {
		return err
	}
	if err := r.d.Store.DeleteServer(serverID); err != nil {
		return err
	}
	r.d.Hub.Disconnect(serverID)
	r.forgetAutoInventory(serverID)
	// Its alerts went with it (ON DELETE CASCADE); the Monitor hears it too.
	r.jobEnded(serverID, "")
	if r.d.Alerts != nil {
		r.d.Alerts.Forget(serverID)
	}
	return nil
}

// dropAccountsBeforeDelete drops, on a master about to be deleted, the
// accounts it may still hold, best effort: the delete dialog names them when
// its agent is away (P548). Nothing is sent while the topology's promote is
// unfinished.
func (r *Runner) dropAccountsBeforeDelete(ctx context.Context, serverID int64) {
	topo, err := r.d.Store.GetTopologyByMaster(serverID)
	if err != nil || !r.d.Hub.IsOnline(serverID) || r.promoteUnfinished(topo) {
		return
	}
	rows, err := r.d.Store.ReplicaAccounts(topo.ID)
	if err != nil {
		r.log.Warn("replica accounts not read before delete", "server_id", serverID, "err", err)
		return
	}
	for _, a := range rows {
		if a.State == store.AccountDrop && a.DroppedOn == serverID {
			continue
		}
		// A replica registered meanwhile keeps its account: the delete is
		// refused then.
		if _, err := r.d.Store.GetReplicaByServer(a.ServerID); !errors.Is(err, store.ErrNotFound) {
			continue
		}
		if a.State != store.AccountDrop {
			if err := r.d.Store.MarkAccountDrop(a.ID, r.now()); err != nil {
				r.log.Warn("replica account not marked before delete", "account", a.Name, "err", err)
				continue
			}
		}
		if paid, cause := r.dropReplicaAccount(ctx, topo, a); !paid {
			r.log.Warn("replica account left on the deleted master", "account", a.Name, "err", logErr(cause))
		}
	}
}

// DeleteServer's refusals; their texts are shown to the user as they are.
// A busy server is refused with an error that wraps ErrBusy.
var (
	ErrLocalServer    = errors.New("server panel sendiri tidak bisa dihapus")
	ErrServerIsMaster = errors.New("server ini masih menjadi master; lepas atau hapus semua replikanya dulu")
	// ErrMasterHasOldMaster: every replica row of the master's topology is
	// a quarantined old master's (its rebuild runs, waits or failed). A
	// delete would cascade that row away and unassign its server (F8).
	ErrMasterHasOldMaster = errors.New("server ini masih menjadi master dan master lamanya masih tercatat di topologi ini; " +
		"selesaikan bangun ulang master lama itu atau hapus master lama itu dari panel dulu")
	ErrServerIsReplica = errors.New("server ini masih terdaftar sebagai replika; lepas replika dulu")
	// ErrCutoverPending: the quarantined old master of a promotion whose
	// applications are not confirmed on the new master yet. Releasing its
	// pin would drop its read-only guard at start (spec 5.4).
	// ErrQuarantinePending: the quarantined old master never received its
	// quarantine (its agent was unreachable or refused it). Releasing its pin, which a
	// delete tries, would let it come back as a writable master;
	// DeleteUnquarantined deletes a dead one anyway.
	ErrQuarantinePending = errors.New("master lama ini belum dikarantina karena agent-nya belum terjangkau atau " +
		"menolak karantina; " + // P804
		"hapus hanya bila server itu sudah mati dan tidak akan dihidupkan lagi (Hapus tanpa karantina)")
	// ErrQuarantineHeld is ErrQuarantinePending while the quarantine is held
	// back because root opened the server (holdPending).
	ErrQuarantineHeld error = heldPending("master lama ini belum dikarantina karena agent-nya melaporkan root " +
		"membukanya sesudah promote selesai; tekan \"Pasang karantina lagi\" bila harus dikunci, atau hapus hanya bila " +
		"server itu sudah mati dan tidak akan dihidupkan lagi (Hapus tanpa karantina)") // P841
	// ErrNotQuarantinePending: DeleteUnquarantined of a server whose
	// quarantine is not pending (not a quarantined old master, or one
	// whose quarantine reached it).
	ErrNotQuarantinePending = errors.New("karantina tidak tertunda; gunakan Hapus biasa")
	ErrCutoverPending       = errors.New("server ini master lama yang dikarantina dan aplikasi belum dinyatakan dialihkan; " +
		"tekan \"Sudah saya alihkan\" di layar pengalihan dulu")
)

// ErrPromoteUnfinished refuses deleting a server of a topology whose
// promote job is sent or past the point of no return and not finished,
// and detaching that promote's candidate, while the promote's Ulangi can
// finish (promoteHold).
var ErrPromoteUnfinished = errors.New("promote unfinished")

// Texts of ErrPromoteUnfinished (not in the spec); %s is the job's id.
const (
	// msgDeletePromoteUnfinished is P180 (D0b; it replaces P61): Delete
	// (and Hapus tanpa karantina) of the master or the old master. It
	// promises no delete afterwards: after an Ulangi that proves the
	// promote over the master is still a master, and its delete follows
	// its own rules.
	msgDeletePromoteUnfinished = `Server ini belum bisa dihapus: promote di topologinya (pekerjaan %s) sudah dikirim dan belum tuntas. Buka pekerjaan itu dan tekan "Ulangi dari tahap ini" sampai pekerjaan itu berhasil atau digagalkan.`
	// msgDeletePromoteCandidate is P87: Delete of the candidate (the new
	// master past the swap). It promises no delete afterwards: a promote
	// that finishes makes it the master, one proven over leaves it a
	// replica.
	msgDeletePromoteCandidate = `Server ini belum bisa dihapus: ia kandidat promote (pekerjaan %s) yang sudah dikirim dan belum tuntas. Buka pekerjaan itu dan tekan "Ulangi dari tahap ini" sampai pekerjaan itu berhasil atau digagalkan.`
	// msgDetachPromoteCandidate is P86: Lepas replika of the candidate.
	msgDetachPromoteCandidate = `Replika ini belum bisa dilepas: ia kandidat promote (pekerjaan %s) yang sudah dikirim dan belum tuntas, dan melepasnya sekarang membuat promote itu tidak bisa diselesaikan. Buka pekerjaan itu dan tekan "Ulangi dari tahap ini" sampai pekerjaan itu berhasil atau digagalkan.`
)

// PromoteUnfinishedError is ErrPromoteUnfinished naming the promote job:
// its text is P180, P87 for the candidate's delete or P86 for its detach,
// written for the user.
type PromoteUnfinishedError struct {
	JobID     string
	Candidate bool // the server is the promote's candidate
	Detach    bool // Lepas replika (P86), not Delete
}

func (e *PromoteUnfinishedError) Error() string {
	switch {
	case e.Detach:
		return fmt.Sprintf(msgDetachPromoteCandidate, e.JobID)
	case e.Candidate:
		return fmt.Sprintf(msgDeletePromoteCandidate, e.JobID)
	}
	return fmt.Sprintf(msgDeletePromoteUnfinished, e.JobID)
}

// Is makes every *PromoteUnfinishedError ErrPromoteUnfinished.
func (*PromoteUnfinishedError) Is(target error) bool { return target == ErrPromoteUnfinished }

func (r *Runner) deletable(serverID int64, unquarantined bool, hold promoteHold) error {
	r.startMu.Lock()
	defer r.startMu.Unlock()
	return r.deletableLocked(serverID, unquarantined, hold)
}

// deletableLocked is DeleteServer's check; unquarantined lets a pending
// quarantine pass (DeleteUnquarantined); hold is the promote reading made
// before startMu (readPromoteHold). Callers hold startMu.
func (r *Runner) deletableLocked(serverID int64, unquarantined bool, hold promoteHold) error {
	srv, err := r.d.Store.GetServer(serverID)
	if err != nil {
		return err
	}
	// A quarantined old master is deleted like a detached server (its
	// agent is not asked to release the quarantined pin), but not
	// while applications may still write to it.
	if unquarantined && srv.Role != store.RoleQuarantined {
		return ErrNotQuarantinePending
	}
	if srv.Role == store.RoleQuarantined {
		if topo, err := r.d.Store.GetTopologyByOldMaster(serverID); err == nil && topo.CutoverPending {
			return ErrCutoverPending
		} else if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		prom, err := r.d.Store.PromotionByOldMaster(serverID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		pending := err == nil && QuarantinePending(prom)
		switch {
		case pending && !unquarantined:
			if v, ok := r.view(serverID); ok && monitor.HoldsPending(v.Snap, v.ReceivedAt, prom) {
				return ErrQuarantineHeld
			}
			return ErrQuarantinePending
		case !pending && unquarantined:
			return ErrNotQuarantinePending
		}
	}
	if r.d.LocalServerID != 0 && serverID == r.d.LocalServerID {
		return ErrLocalServer
	}
	// The promote's candidate is told to finish the promote (P87), not to
	// detach it (review I2): detaching it supersedes the promote.
	held, err := r.refusePromoteUnfinished(serverID, hold)
	if err != nil {
		return err
	}
	if held != nil && held.Candidate {
		return held
	}
	// The row of an old master's failed rebuild goes with it (ON DELETE
	// CASCADE): its quarantine never ended. Any other registered replica
	// is detached first (Lepas replika), also while a promote of its
	// topology is unfinished: a replica that refuses its repoint holds
	// that promote, and detaching it is its exit.
	if srv.Role != store.RoleQuarantined {
		if _, err := r.d.Store.GetReplicaByServer(serverID); err == nil {
			return ErrServerIsReplica
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
	}
	if err := r.refuseBusy(serverID, "server ini"); err != nil {
		return err
	}
	if held != nil {
		return held
	}
	// A master without replicas goes with its topology (ON DELETE CASCADE);
	// one with replicas would leave them following a master the panel no
	// longer knows.
	if topo, err := r.d.Store.GetTopologyByMaster(serverID); err == nil {
		reps, err := r.d.Store.ListReplicas(topo.ID)
		if err != nil {
			return err
		}
		if len(reps) > 0 {
			reps, _, _, err := r.promoteReplicas(topo.ID)
			if err != nil {
				return err
			}
			if len(reps) == 0 {
				return ErrMasterHasOldMaster
			}
			return ErrServerIsMaster
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return nil
}

// unfinishedPromote is the promote job that holds serverID back: the job
// of the newest promotion of the topology serverID is the master, a
// replica or the old master of (topologyOf, the store's own notion),
// stored sent or past the point of no return, not finished: not
// succeeded, not canceled, not superseded (supersededBy, the check its
// Ulangi makes) and not active (refuseBusy answers then). Deleting the old
// master would take the job with it (its server_id, ON DELETE CASCADE)
// and deleting the new master its topology, leaving a promotion that
// refuses every later promote with no job to finish it; detaching the
// candidate supersedes it. A job not sent is not half done and holds
// nothing back; neither does one whose params cannot be read (its Ulangi
// cannot run either). ok is false when there is none.
func (r *Runner) unfinishedPromote(serverID int64) (store.Job, jobState, bool, error) {
	var st jobState
	topoID, err := r.topologyOf(serverID)
	if err != nil || topoID == 0 {
		return store.Job{}, st, false, err
	}
	prom, err := r.d.Store.LatestPromotion(topoID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && prom.JobID == "") {
		return store.Job{}, st, false, nil
	}
	if err != nil {
		return store.Job{}, st, false, err
	}
	j, _, err := r.d.Store.GetJob(prom.JobID)
	if errors.Is(err, store.ErrNotFound) {
		return store.Job{}, st, false, nil
	}
	if err != nil {
		return store.Job{}, st, false, err
	}
	if !isPromote(j.Kind) || j.TopologyID != topoID {
		return store.Job{}, st, false, nil
	}
	switch j.Status {
	case store.JobSucceeded, store.JobCanceled, store.JobQueued, store.JobRunning, store.JobWaiting:
		return store.Job{}, st, false, nil
	}
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil || !(st.PromoteSent || st.PastPoint) {
		return store.Job{}, st, false, nil
	}
	if reason, err := r.supersededBy(j); err != nil || reason != "" {
		return store.Job{}, st, false, err
	}
	return j, st, true, nil
}

// promoteHold is what was read, before startMu, of the promote that may
// hold a server back (unfinishedPromote): the job as read, and whether
// its Ulangi can finish from the state read (promoteExitWorks).
type promoteHold struct {
	job      store.Job
	finishes bool
}

// readPromoteHold reads, without startMu, the promote that may hold
// serverID back and, when there is one, the candidate (promoteExitWorks);
// a store error reads as no hold (the checks under startMu meet it).
func (r *Runner) readPromoteHold(ctx context.Context, serverID int64) promoteHold {
	r.startMu.Lock()
	j, st, ok, err := r.unfinishedPromote(serverID)
	r.startMu.Unlock()
	if err != nil || !ok {
		return promoteHold{}
	}
	return promoteHold{job: j, finishes: r.promoteExitWorks(ctx, j, st)}
}

// promoteExitWorks reports whether Ulangi of j (state st, sent or past
// the point of no return) can finish from what the candidate reads now
// (R99): not when unsure.
//   - Sent, not past the point: Ulangi's own reading (promoteSentVerdict)
//     is anything but unreadable or half-locked. Unreadable is answered
//     by T14 again and again for as long as the candidate stays
//     unreadable; half-locked by P45 until it is locked again.
//   - Past the point: the candidate's mysql.status answers and reads
//     applications-writable, which is what the old master's agent checks
//     before it takes its quarantine (it refuses a new master it cannot
//     read or that is read-only); and not the old master's agent
//     connected with its quarantine still pending and its last send
//     refused: the panel cannot see the old master's view of the new
//     master, and that refusal is what keeps Ulangi partial (review C1).
func (r *Runner) promoteExitWorks(ctx context.Context, j store.Job, st jobState) bool {
	if !st.PastPoint {
		v, _ := r.promoteSentVerdict(ctx, j, st)
		return v != sentUnreadable && v != sentHalfLocked
	}
	sctx, cancel := context.WithTimeout(ctx, sentStatusRead)
	var cs proto.MySQLStatus
	err := r.d.Hub.Call(sctx, st.CandidateServerID, "mysql.status", nil, &cs)
	cancel()
	if err != nil || !appsWrite(cs.ReadOnly) {
		return false
	}
	master := st.MasterServerID
	if master == 0 {
		master = j.ServerID
	}
	if !r.d.Hub.IsOnline(master) {
		return true
	}
	prom, err := r.d.Store.GetPromotion(st.PromotionID)
	if err != nil {
		return false
	}
	s, ok := OldMasterRecord(prom)
	return !ok || s.State != QuarantineStatePending || !s.Refused
}

// refusePromoteUnfinished is the refusal of deleting serverID while the
// promote of its topology is unfinished (unfinishedPromote) and its
// Ulangi can finish: P180, or P87 (Candidate) for that promote's
// candidate, when hold, read before startMu, is of the same job
// unchanged (params, status, step) and says it finishes (R99). The same
// unchanged job whose hold says it does not finish lets the delete and
// the detach follow the rules they followed before (the report's residual
// states). A job that is not the one read, or changed since (an Ulangi in
// another tab, a load start that stored LockUnlocked on it), is refused
// with P6 (*PromoteSentError, PromoteSentChanged): the reading is stale,
// and a reload reads it again (final review I1). nil when nothing holds;
// err is a store error or P6. Callers hold startMu.
func (r *Runner) refusePromoteUnfinished(serverID int64, hold promoteHold) (*PromoteUnfinishedError, error) {
	j, st, ok, err := r.unfinishedPromote(serverID)
	if err != nil || !ok {
		return nil, err
	}
	if hold.job.ID != j.ID || hold.job.ParamsJSON != j.ParamsJSON || hold.job.Status != j.Status ||
		hold.job.CurrentStep != j.CurrentStep {
		return nil, &PromoteSentError{Code: PromoteSentChanged}
	}
	if !hold.finishes {
		return nil, nil
	}
	return &PromoteUnfinishedError{JobID: j.ID, Candidate: serverID == st.CandidateServerID}, nil
}

// cancelAgentCopy asks, best effort, for the agent job stored on serverID's
// newest create_replica job to be canceled (job.cancel, as cancelJob
// does): after a panel restart an old master's agent may still be copying
// for a rebuild the panel failed. Nothing is sent when that job stored no
// agent job, its params cannot be read, or it is still unfinished (its
// goroutine owns the agent job). It waits for the agent at most
// cancelTimeout, and an error is only logged: it never stops the caller.
func (r *Runner) cancelAgentCopy(ctx context.Context, serverID int64) {
	jobs, err := r.d.Store.ListJobsForServer(serverID, 0)
	if err != nil {
		r.log.Warn("cancel agent copy: list jobs", "server_id", serverID, "err", err)
		return
	}
	i := slices.IndexFunc(jobs, func(j store.Job) bool { return j.Kind == KindCreateReplica })
	if i < 0 {
		return
	}
	j := jobs[i]
	switch j.Status {
	case store.JobQueued, store.JobRunning, store.JobWaiting:
		return
	}
	var st jobState
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil || st.AgentJobID == "" {
		return
	}
	agent := st.AgentServerID
	if agent == 0 {
		agent = serverID
	}
	ctx, cancel := context.WithTimeout(ctx, cancelTimeout)
	defer cancel()
	if err := r.d.Hub.Call(ctx, agent, "job.cancel", proto.JobIDParams{JobID: st.AgentJobID}, nil); err != nil {
		r.log.Warn("cancel agent copy", "job", j.ID, "agent_job", st.AgentJobID, "server_id", agent, "err", logErr(err))
		return
	}
	r.log.Info("agent copy canceled", "job", j.ID, "agent_job", st.AgentJobID, "server_id", agent)
}

// heldPending is ErrQuarantinePending worded for a quarantine held back.
type heldPending string

func (e heldPending) Error() string        { return string(e) }
func (e heldPending) Is(target error) bool { return target == ErrQuarantinePending }
