package orchestrator

import (
	"context"
	"errors"
	"net"
	"strconv"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The agent's hold of a replica after a promote that did not finish (design
// item 2, agent halves D3 and D4). The agent decides when a hold is over
// (Start replika with the master's account is the proof, D4); the panel
// shows the hold from the live report, says which way out stands, and sends
// the account that proof needs. It never decides a hold is over.
//
// Not promoteHold / readPromoteHold (Task 23, P86): that is a sent promote
// whose "Ulangi" can finish, read from job state. HeldView is the agent's
// hold record, read from the live report.

// HeldExit is the way out the replica page names for a held server
// (P134a, b, c, k); HeldExitNone names none.
type HeldExit int

const (
	HeldExitNone       HeldExit = iota // the server has a running job: no sentence
	HeldExitStart                      // P134a
	HeldExitPromoteJob                 // P134b (JobID set)
	HeldExitMasterDown                 // P134c
	HeldExitNoChannel                  // P134k
)

// HeldView is what the replica page shows of the agent's hold of serverID.
type HeldView struct {
	Held  bool
	Since time.Time
	Exit  HeldExit
	JobID string // the promote job whose lock record stands for this server
	// Quarantined: the report carries HeldSince but its pin reads
	// quarantined. Held is false, Since is set, and the page shows P188
	// and no P134 sentence (R117/R2): the agent does not enforce the hold
	// there, and Start replika runs no proof.
	Quarantined bool
	// RowState is the replica row's state (store.Replica.State); the page
	// words the way out by it (P134a, P234, P235) and by the buttons it
	// offers.
	RowState string
	// MasterAddr is the address of the topology's master as the agent is
	// given it (host:port, the one Buat replika sends); "" when the
	// topology does not hold one.
	MasterAddr string
	// MasterAddrBad: the topology holds a source host and port, and they do
	// not pass the shape check the panel applies to a master's replication
	// address (ValidHost, port 1-65535); MasterAddr is "" then. The page
	// names no address it would have the operator type as a command.
	MasterAddrBad bool
}

// HeldView is what the replica page shows for serverID; it reads only
// reports and records the panel already holds. A server that is no replica,
// or whose live report carries no HeldSince, is not held; an agent from
// before the field never reports one.
func (r *Runner) HeldView(serverID int64) (HeldView, error) {
	rep, err := r.d.Store.GetReplicaByServer(serverID)
	if errors.Is(err, store.ErrNotFound) {
		return HeldView{}, nil
	}
	if err != nil {
		return HeldView{}, err
	}
	v, live := r.liveView(serverID)
	if !live || v.Snap == nil || !v.Snap.MySQLOK || v.Snap.HeldSince <= 0 {
		return HeldView{}, nil
	}
	hv := HeldView{Since: time.Unix(v.Snap.HeldSince, 0), RowState: rep.State}
	if v.Snap.RolePin == store.RoleQuarantined {
		hv.Quarantined = true
		return hv, nil
	}
	hv.Held = true
	// A topology without a complete source leaves MasterAddr empty: the page
	// then does not name an address it does not know.
	// The address is typed as a command by root (set-source): only one that
	// passes the shape check of a master's replication address is named.
	if topo, terr := r.d.Store.GetTopology(rep.TopologyID); terr == nil && topo.SourceHost != "" && topo.SourcePort != 0 {
		if ValidHost(topo.SourceHost) && topo.SourcePort >= 1 && topo.SourcePort <= 65535 {
			hv.MasterAddr = net.JoinHostPort(topo.SourceHost, strconv.Itoa(topo.SourcePort))
		} else {
			hv.MasterAddrBad = true
		}
	}
	// A failure reading the records leaves Exit at None: the page says the
	// hold and no way out it cannot vouch for.
	hv.Exit, hv.JobID, err = r.heldExit(serverID, rep, v)
	if err != nil {
		hv.Exit, hv.JobID = HeldExitNone, ""
	}
	return hv, err
}

// heldExit decides which way out stands for the held replica serverID, from
// the top, the first that matches: a running job of the server (none); a
// report without a replication channel (NoChannel); a standing lock record
// of a planned promote of this topology's master with this server as the
// candidate (PromoteJob); a master the monitor reads down, whose agent is
// not connected, or whose report is not fresh (MasterDown); else Start.
func (r *Runner) heldExit(serverID int64, rep store.Replica, v monitor.View) (HeldExit, string, error) {
	if err := r.refuseBusy(serverID, "server ini"); errors.Is(err, ErrBusy) {
		return HeldExitNone, "", nil
	} else if err != nil {
		return HeldExitNone, "", err
	}
	if v.Snap.Replica == nil {
		return HeldExitNoChannel, "", nil
	}
	topo, err := r.d.Store.GetTopology(rep.TopologyID)
	if err != nil {
		return HeldExitNone, "", err
	}
	recs, err := r.LockRecords(topo.MasterServerID)
	if err != nil {
		return HeldExitNone, "", err
	}
	for _, rec := range recs {
		if rec.CandidateID == serverID {
			return HeldExitPromoteJob, rec.JobID, nil
		}
	}
	mv, mlive := r.liveView(topo.MasterServerID)
	if mv.Status.Code == monitor.StatusDown || !r.d.Hub.IsOnline(topo.MasterServerID) || !mlive {
		return HeldExitMasterDown, "", nil
	}
	return HeldExitStart, "", nil
}

// startReplicaParams is what every panel sender of mysql.startReplica sends
// for serverID: Source set when the replica has a topology and its account
// can be assembled (the topology's replication account, the master's
// address as the replica reaches it, TLS as promote's sends it), nil
// otherwise. Without Source the agent answers P138 on a held server. On a
// server that is not held it does not ignore the field: its pin check
// (Pins.Allow) compares the source with the pinned one on every command that
// names a source, so a Source other than the pin is refused there too.
func (r *Runner) startReplicaParams(ctx context.Context, serverID int64) proto.StartReplicaParams {
	rep, err := r.d.Store.GetReplicaByServer(serverID)
	if errors.Is(err, store.ErrNotFound) {
		return proto.StartReplicaParams{}
	}
	if err == nil {
		var cred proto.PeerCred
		if cred, err = r.sourceAccount(ctx, serverID, rep); err == nil {
			return proto.StartReplicaParams{Source: &cred}
		}
	}
	r.log.Warn("start replica without the master's account", "server_id", serverID, "err", logErr(err))
	return proto.StartReplicaParams{}
}

// sourceAccount is the account serverID (a replica of rep's topology) logs
// in to its master with, for the agent's proof of a hold.
func (r *Runner) sourceAccount(ctx context.Context, serverID int64, rep store.Replica) (proto.PeerCred, error) {
	topo, err := r.d.Store.GetTopology(rep.TopologyID)
	if err != nil {
		return proto.PeerCred{}, err
	}
	if topo.ReplUser == "" || topo.SourceHost == "" || topo.SourcePort == 0 {
		return proto.PeerCred{}, errors.New("akun replikasi topologi belum lengkap")
	}
	password, err := r.replPassword(topo)
	if err != nil {
		return proto.PeerCred{}, err
	}
	return r.peerCred(ctx, serverID, topo.MasterServerID, topo.SourceHost, topo.SourcePort, topo.ReplUser, password)
}

// textHoldReleased is P140 (design D11): mysql.startReplica answered that
// the agent proved the server holds nothing of its own and released the
// hold. The page's flash and the job log say it in the same words.
const textHoldReleased = "Agent membuktikan server ini tidak memuat transaksi sendiri; replikasi dijalankan lagi."

// startReplicaOn is a job's mysql.startReplica on serverID: it carries the
// master's account (startReplicaParams), and a release of the hold the
// agent answers is written to the job log (P140). A refusal of the proof
// (P136, P137, ...) is the step's error, as any other agent error.
func (jr *jobRun) startReplicaOn(ctx context.Context, serverID int64) (proto.ReplicaStatus, error) {
	var rs proto.ReplicaStatus
	if err := jr.call(ctx, serverID, "mysql.startReplica", jr.r.startReplicaParams(ctx, serverID), &rs); err != nil {
		return rs, err
	}
	jr.logHoldReleased(rs)
	return rs, nil
}

// logHoldReleased writes P140 when the agent's answer says it released the
// hold.
func (jr *jobRun) logHoldReleased(rs proto.ReplicaStatus) {
	if rs.HoldReleased {
		jr.logf("info", "%s", textHoldReleased)
	}
}

// ErrHeldNoAccount is P239: the button Start replika on a held server whose
// master account the panel cannot assemble. The cause goes to the panel's
// log, never into this text.
var ErrHeldNoAccount = errors.New(`Panel tidak bisa menyiapkan akun master yang dipakai agent untuk membandingkan server ini dengan master, ` +
	`jadi "Start replika" tidak dikirim dan server ini tetap ditahan. Pastikan agent master dan agent server ini ` +
	`tersambung, lalu tekan lagi. Bila server master belum punya sertifikat MySQL dari panel, jalankan dulu Pasang ` +
	`sertifikat MySQL di halaman server master. Bila tetap ditolak, "Resync ulang" juga tidak akan berjalan; penyebabnya tercatat ` +
	`di log layanan panel dan perlu ditangani administrator panel.`)

// reasonHeldOther is P240 (not in the design): the reason a held replica is
// not a candidate of a planned promote when its way out is not Start replika.
const reasonHeldOther = "Ditahan sesudah promote batal: jalan keluarnya ada di halaman replikanya"

// HeldWithoutRow reads whether the live report of serverID carries a hold
// while the panel has no replica row for it (P237); since is the report's
// HeldSince.
func (r *Runner) HeldWithoutRow(serverID int64) (since time.Time, held bool) {
	if _, err := r.d.Store.GetReplicaByServer(serverID); !errors.Is(err, store.ErrNotFound) {
		return time.Time{}, false
	}
	v, live := r.liveView(serverID)
	if !live || v.Snap == nil || v.Snap.HeldSince <= 0 {
		return time.Time{}, false
	}
	// A quarantined pin does not enforce the hold (R117/R2), and a pin the
	// panel does not know says nothing about this server.
	if pin := v.Snap.RolePin; pin != store.RoleReplica && pin != store.RoleUnassigned {
		return time.Time{}, false
	}
	return time.Unix(v.Snap.HeldSince, 0), true
}
