package orchestrator

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/mysqlversion"
	"github.com/husmin-fajrin/db-panel/internal/panel/redact"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// CreateReplicaParams are what the user chose in "Buat replika".
type CreateReplicaParams struct {
	MasterServerID, TargetServerID int64
	Databases                      []string // empty = all
	ForceDump                      bool     // dump even when CLONE is possible
	// ConfirmWipe: the user agreed on the form that CLONE replaces the
	// target. It only pre-approves the CLONE wait; databases left on the
	// target are confirmed in the job, against the list it shows.
	ConfirmWipe bool
	// RebuildOldMaster: the target is the quarantined old master of this
	// topology, rebuilt as a replica of the new master ("Bangun ulang
	// sebagai replika", spec 5.4). Refused while the cutover is pending.
	RebuildOldMaster bool
	// AcceptConnections: the user ticked, on the rebuild form, that they
	// understand connections to the old master are still there (or cannot
	// be counted) and what they wrote is lost. Without it a rebuild is
	// refused unless the connection list is complete and empty.
	AcceptConnections bool
	// BackupAck: the user ticked that the new master is backed up (form
	// backup_ack=1); a rebuild needs it when the gate's backup row asks for
	// it (GateResult.NeedsBackupAck).
	BackupAck bool
	// Approval, when set, receives the agent's answer about root's
	// approval that the start decided on (a rebuild only), for the audit.
	Approval *ApprovalSeen
}

// ErrConnectionsRemain refuses rebuilding the old master while
// connections to it remain or cannot be counted, without the user's
// acknowledgement (spec 5.5).
var ErrConnectionsRemain = errors.New("masih ada koneksi ke master lama atau jumlahnya tidak bisa dipastikan; " +
	"centang pernyataan di form bila Anda paham tulisannya hilang")

// errRebuildCutoverPending refuses rebuilding the old master before the
// applications are confirmed on the new one.
var errRebuildCutoverPending = errors.New("tekan \"Sudah saya alihkan\" dulu: membangun ulang membuka kunci tulis sebentar " +
	"saat memuat data, dan aplikasi yang belum dialihkan bisa menulis ke sini")

func createReplicaStepNames() []string {
	return []string{"Periksa master", "Periksa server tujuan", stepAccountName, "Pasang MySQL", "Siapkan replika",
		stepCopyName, stepInstallCert, stepConnectName, "Verifikasi"}
}

// stepAccountName is the step that makes and proves the replica's account:
// no command that changes the target comes before it.
const stepAccountName = "Buat akun replikasi"

// stepConnectName is the step after which the target may have
// replication configured. Its index differs between create_replica and
// resync_replica, and in a job an older panel stored (never run, but still
// canceled here); connectIndex finds it in the stored steps.
const stepConnectName = "Sambungkan replikasi"

// stepCopyName is the step that drops the target's databases and copies
// the master's data (for a dump, it also resets the target's binary
// logs): an old master's leftover data is gone from there on (G-3).
const stepCopyName = "Salin data"

// connectIndex is the index of stepConnectName in a job's stored steps; -1
// when it has none.
func connectIndex(rows []store.JobStep) int {
	for i, s := range rows {
		if s.Name == stepConnectName {
			return i
		}
	}
	return -1
}

// StartCreateReplica starts the create_replica job and registers the target
// as a replica in state creating. It refuses a master that is not ready,
// the master itself as target, a target that already has a role or an
// unfinished job, and databases the master does not have. Selecting every
// database of the master means all (no filter).
func (r *Runner) StartCreateReplica(ctx context.Context, p CreateReplicaParams) (string, error) {
	if p.MasterServerID == p.TargetServerID {
		return "", errors.New("server tujuan tidak boleh sama dengan master")
	}
	// The end of an earlier attempt's approval, if still owed, is paid
	// before anything else is asked of the old master; until it is paid
	// nothing protected is sent (P164).
	if p.RebuildOldMaster {
		if err := r.payDebtsOf(ctx, p.TargetServerID); err != nil {
			return "", err
		}
	}
	// What the rebuild throws away is read again now, before the start
	// lock (an agent call), not taken from the form: connections can have
	// come back since it was drawn.
	if p.RebuildOldMaster && !p.AcceptConnections {
		clear, total, err := r.oldMasterConnectionsClear(ctx, p.TargetServerID)
		if err != nil {
			r.log.Warn("old master connections not readable; rebuild needs the acknowledgement",
				"server_id", p.TargetServerID, "err", err)
		}
		if err != nil || !clear {
			r.log.Info("rebuild refused: connections remain or are unknown", "server_id", p.TargetServerID, "connections", total)
			return "", ErrConnectionsRemain
		}
	}
	// Root's approval on the old master, asked before the start lock (an
	// agent call): its agent refuses the wipe without one anyway.
	seen := p.Approval
	if seen == nil {
		seen = new(ApprovalSeen)
	}
	if p.RebuildOldMaster {
		if err := r.requireRebuildApproval(ctx, p.TargetServerID, seen); err != nil {
			return "", err
		}
		// After a panel restart the agent may still be copying for the
		// last rebuild (spec 5.1).
		r.cancelAgentCopy(ctx, p.TargetServerID)
	}
	r.startMu.Lock()
	defer r.startMu.Unlock()
	if _, err := r.d.Store.GetServer(p.MasterServerID); err != nil {
		return "", fmt.Errorf("master: %w", err)
	}
	target, err := r.d.Store.GetServer(p.TargetServerID)
	if err != nil {
		return "", fmt.Errorf("server tujuan: %w", err)
	}
	// A master still being prepared (for example waiting for its restart)
	// is not ready to copy from.
	if j, busy, err := r.d.Store.ActiveJobForServer(p.MasterServerID); err != nil {
		return "", err
	} else if busy && j.Kind == KindPrepareMaster {
		return "", errors.New("master masih menjalankan Siapkan master; selesaikan pekerjaan itu dulu")
	}
	// An old master whose quarantine has not ended takes only a rebuild:
	// refused before anything else, its row and role untouched (D-10).
	if !p.RebuildOldMaster {
		if err := r.refuseAwaitingRebuild(target.ID); err != nil {
			return "", err
		}
	}
	// The candidate of an unfinished promote, detached or not, may hold
	// writes of its own.
	if err := r.refuseCandidateLoad(target.ID, "Buat replika"); err != nil {
		return "", err
	}
	if err := r.refuseUnconnectedTarget(target); err != nil {
		return "", err
	}
	inv, err := r.d.Store.GetInventory(p.MasterServerID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && !inv.MasterReady) {
		return "", errors.New("master belum disiapkan; jalankan Siapkan master dulu")
	}
	if err != nil {
		return "", err
	}
	topo, err := r.d.Store.GetTopologyByMaster(p.MasterServerID)
	if err != nil {
		return "", fmt.Errorf("topologi master: %w", err)
	}
	// Busy first, a promote of the master's topology included: T15b
	// names a button a running promote does not offer.
	if err := r.refuseBusy(target.ID, "server tujuan"); err != nil {
		return "", err
	}
	if err := r.refusePromoteRunning(topo.ID, "master"); err != nil {
		return "", err
	}
	// The load makes the target writable for a while.
	if err := r.refuseWhileLockMayStand(topo.MasterServerID, "Buat replika"); err != nil {
		return "", err
	}
	if err := r.refuseAttachToReplaced(topo, "Buat replika"); err != nil {
		return "", err
	}
	quarantined := target.Role == store.RoleQuarantined
	if quarantined {
		old, err := r.d.Store.GetTopologyByOldMaster(target.ID)
		if errors.Is(err, store.ErrNotFound) || (err == nil && old.ID != topo.ID) {
			return "", errors.New("server tujuan bukan master lama topologi ini")
		}
		if err != nil {
			return "", err
		}
		if old.CutoverPending {
			return "", errRebuildCutoverPending
		}
	}
	dbs, err := selectDatabases(p.Databases, inv.Databases)
	if err != nil {
		return "", err
	}
	// The precondition gate (spec 5.7), last before the first write. A
	// rebuild got here with root's approval read (requireRebuildApproval).
	in := GateInput{Action: GateCreateReplica, MasterID: p.MasterServerID, TargetID: target.ID}
	if p.RebuildOldMaster {
		in.Action, in.Approval = GateRebuildOldMaster, new(true)
	}
	res, err := r.refuseRedGate(in)
	if err != nil {
		return "", err
	}
	if p.RebuildOldMaster && res.NeedsBackupAck() && !p.BackupAck {
		return "", ErrBackupAck
	}
	// A rebuild is of a quarantined old master only: refused before any
	// row is touched (R-199).
	if p.RebuildOldMaster && !quarantined {
		return "", errors.New("server tujuan bukan master lama yang dikarantina")
	}
	// A target whose earlier attempt failed is free for a new one. So is
	// any row of a quarantined old master that passed refuseBusy (no job
	// queued, running or waiting): one left in another state by a panel
	// stop between its registration and its job, or by a cancel that could
	// not remove it (ruling D60). A quarantined old master stays
	// quarantined (RemoveReplica keeps it).
	if rep, err := r.d.Store.GetReplicaByServer(target.ID); err == nil && (rep.State == store.ReplicaFailed || quarantined) {
		if err := r.d.Store.RemoveReplica(target.ID); err != nil {
			return "", err
		}
		if !quarantined {
			target.Role = store.RoleUnassigned
		}
		r.log.Info("earlier replica row removed for a new attempt", "server_id", target.ID, "state", rep.State)
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	switch {
	case quarantined:
	case target.Role != store.RoleUnassigned:
		return "", fmt.Errorf("server tujuan sudah berperan sebagai %s", target.Role)
	}
	if _, err := r.d.Store.AddReplica(topo.ID, target.ID, dbs); err != nil {
		return "", err
	}
	st := jobState{MasterServerID: p.MasterServerID, Databases: dbs, ForceDump: p.ForceDump, ConfirmWipe: p.ConfirmWipe,
		RebuildOldMaster: p.RebuildOldMaster, AcceptConnections: p.RebuildOldMaster && p.AcceptConnections}
	if p.RebuildOldMaster {
		// The approval this attempt begins under: its end request names it.
		st.ApprovalID = approvalIDOf(*seen)
		// The promotion this rebuild belongs to (H-4: matched by identity,
		// not by the clock).
		// Without it (a store error) the job is matched by time, as one
		// stored before the field.
		if prom, err := r.d.Store.PromotionByOldMaster(target.ID); err == nil {
			st.RebuildPromotionID = prom.ID
		}
	}
	id, err := r.createJob(KindCreateReplica, target.ID, topo.ID, st, createReplicaStepNames())
	if err != nil {
		if rerr := r.d.Store.RemoveReplica(target.ID); rerr != nil {
			r.log.Warn("undo replica registration", "server_id", target.ID, "err", rerr)
		}
		return "", err
	}
	return id, nil
}

// oldMasterConnectionsClear reads the connections of serverID (the old
// master) straight from its agent. clear is true only for a complete,
// typed answer with no connection at all; total is how many connections
// were seen. Anything else (an old agent, an incomplete or unreadable
// list, an offline agent, any command error) is not clear.
func (r *Runner) oldMasterConnectionsClear(ctx context.Context, serverID int64) (clear bool, total int, err error) {
	res, err := r.Connections(ctx, serverID)
	if err != nil {
		return false, 0, err
	}
	for _, row := range res.Rows {
		total += row.Count
	}
	return ConnectionsClear(res), total, nil
}

// ConnectionsClear is the one definition of "no connections" (spec 5.5):
// a typed, readable, complete list without a row. The rebuild form, its
// handler and the orchestrator all use it, so the form never omits an
// acknowledgement the orchestrator then demands.
func ConnectionsClear(res proto.ConnectionsResult) bool {
	return res.Typed && res.Unreadable == "" && res.Incomplete == "" && len(res.Rows) == 0
}

// ErrTargetNotConnected refuses a target whose MySQL is installed but not
// connected: every step after the checks logs in with the stored account.
var ErrTargetNotConnected = errors.New("MySQL di server tujuan sudah terpasang tetapi belum dihubungkan; " +
	"buka halaman server tujuan dan jalankan Hubungkan MySQL dulu")

// refuseUnconnectedTarget refuses srv when its last probe found MySQL
// installed and its MySQL was never connected. A target without MySQL is
// fine: the job installs it and stores the account itself.
func (r *Runner) refuseUnconnectedTarget(srv store.Server) error {
	if !ProbeSaysMySQLInstalled(srv) {
		return nil
	}
	inv, err := r.d.Store.GetInventory(srv.ID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && !inv.Connected) {
		return ErrTargetNotConnected
	}
	return err
}

// ProbeSaysMySQLInstalled reports whether srv's last probe found MySQL.
func ProbeSaysMySQLInstalled(srv store.Server) bool {
	if srv.ProbeJSON == "" {
		return false
	}
	var pr proto.ProbeResult
	if err := json.Unmarshal([]byte(srv.ProbeJSON), &pr); err != nil {
		return false
	}
	return pr.MySQL.Installed
}

// selectDatabases checks the selection against the master's databases and
// returns it sorted without duplicates; nil when it covers all of them.
func selectDatabases(selected []string, onMaster []proto.DatabaseInfo) ([]string, error) {
	have := map[string]bool{}
	for _, d := range onMaster {
		have[d.Name] = true
	}
	var out []string
	for _, d := range selected {
		if !have[d] {
			return nil, fmt.Errorf("database %q tidak ada di master", d)
		}
		if !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	if len(out) == len(have) {
		return nil, nil
	}
	slices.Sort(out)
	return out, nil
}

func (jr *jobRun) createReplicaSteps() []step {
	n := createReplicaStepNames()
	return []step{
		{n[0], jr.replicaCheckMaster},
		{n[1], jr.replicaCheckTarget},
		{n[2], jr.replicaAccountStep},
		{n[3], jr.replicaInstall},
		{n[4], jr.replicaPrepare},
		{n[5], jr.replicaSnapshot},
		// After the copy: CLONE replaces the target's data directory, and a
		// copy that brought the master's accounts is reconnected first.
		{n[6], jr.replicaCert},
		{n[7], jr.replicaConnect},
		{n[8], jr.replicaVerify},
	}
}

func (jr *jobRun) master() int64 { return jr.st.MasterServerID }
func (jr *jobRun) target() int64 { return jr.job.ServerID }

// replicaCheckMaster: the master is still ready; it records what the
// replica's checks need (server_uuid, version, databases and their size).
func (jr *jobRun) replicaCheckMaster(ctx context.Context, _ bool) (outcome, error) {
	// A resync too: a debt left standing would later stop the replica it
	// has just set up.
	if err := jr.releaseDebtStep(ctx); err != nil {
		return outcome{}, err
	}
	var st proto.MySQLStatus
	if err := jr.call(ctx, jr.master(), "mysql.status", nil, &st); err != nil {
		return outcome{}, err
	}
	if p := masterProblems(st); p != "" {
		return outcome{}, errors.New("master tidak lagi siap: " + p + "; jalankan Siapkan master lagi")
	}
	if st.ServerUUID == "" {
		return outcome{}, errors.New("server_uuid master tidak terbaca")
	}
	topo, err := jr.r.d.Store.GetTopology(jr.job.TopologyID)
	if err != nil {
		return outcome{}, err
	}
	if topo.SourceHost == "" || topo.SourcePort == 0 {
		return outcome{}, errors.New("alamat MySQL master belum diketahui; jalankan Siapkan master lagi")
	}
	inv, err := jr.r.d.Store.GetInventory(jr.master())
	if err != nil {
		return outcome{}, err
	}
	// The stored list does not say whether it was cut. Only a full one can
	// be: then the master is asked again and its whole answer used (R-130).
	if len(inv.Databases) >= maxInventoryDBs {
		all, err := jr.r.fullInventory(ctx, jr.master())
		if err != nil {
			jr.logf("error", "Inventaris master tidak bisa dibaca: %v", err)
			return outcome{}, errors.New("inventaris master tidak bisa dibaca; pekerjaan ditolak agar tidak ada database yang dibuang tanpa dicek")
		}
		inv.Databases = all
	}
	sizes := map[string]uint64{}
	var names []string
	for _, d := range inv.Databases {
		sizes[d.Name] = d.Bytes
		names = append(names, d.Name)
	}
	slices.Sort(names)
	selected := jr.st.Databases
	if len(selected) == 0 {
		selected = names
	}
	var bytes uint64
	for _, d := range selected {
		size, ok := sizes[d]
		if !ok {
			return outcome{}, fmt.Errorf("database %s tidak ada lagi di master", nameText(d))
		}
		bytes += size
	}
	series := st.Series
	if series == "" {
		series = inv.Series
	}
	jr.st.MasterUUID, jr.st.MasterMySQLID, jr.st.MasterVersion, jr.st.MasterSeries = st.ServerUUID, st.ServerID, st.Version, series
	jr.st.PeerDatabases, jr.st.DataBytes = names, bytes
	// The copy and replication always verify the master's certificate.
	if ok, err := jr.r.masterHasCert(jr.master()); err != nil {
		return outcome{}, err
	} else if !ok {
		name := jr.serverName(jr.master())
		return outcome{}, stepError(fmt.Sprintf(textReplicaNoMasterCert, name, name))
	}
	if err := jr.checkMasterCertHost(topo.SourceHost); err != nil {
		return outcome{}, err
	}
	lctn := st.LowerCaseTableNames
	jr.st.MasterLCTN = &lctn
	jr.save()
	return done("master %s:%d siap (MySQL %s)", topo.SourceHost, topo.SourcePort, agentPart(st.Version, maxShownValue)), nil
}

// replicaCheckTarget probes the target; without MySQL the install step
// installs it and runs the replica checks itself. A resync has no install
// step: its replica must have MySQL.
func (jr *jobRun) replicaCheckTarget(ctx context.Context, approved bool) (outcome, error) {
	var pr proto.ProbeResult
	if err := jr.call(ctx, jr.target(), "probe", nil, &pr); err != nil {
		return outcome{}, err
	}
	if jr.st.Resync && !pr.MySQL.Installed {
		return outcome{}, fmt.Errorf("MySQL tidak terpasang di %s; Resync ulang tidak memasang MySQL", jr.serverName(jr.target()))
	}
	jr.st.NeedsInstall = !pr.MySQL.Installed
	jr.save()
	if jr.st.NeedsInstall {
		jr.logf("info", "MySQL belum terpasang di %s; akan dipasang (seri %s).", jr.serverName(jr.target()), jr.masterRelease())
		return done("MySQL belum terpasang; akan dipasang"), nil
	}
	return jr.replicaPreflight(ctx, approved)
}

// replicaPreflight runs mysql.preflight for the replica role and picks the
// copy method. Databases on the target that the master also has (left
// from an earlier attempt) are shown to the user; once the user approved
// that exact list it is kept for the snapshot step, which drops it before
// a dump. The form's ConfirmWipe never stands in for this approval.
//
// On a resync WipeList starts as the replica's databases the user agreed
// to drop when starting it; the agent treats those as neither leftovers
// nor foreign, and counts the replica's current data as free space. The
// step waits only for leftovers outside that list, and an approved one
// joins the list.
func (jr *jobRun) replicaPreflight(ctx context.Context, approved bool) (outcome, error) {
	if jr.st.MasterUUID == "" {
		// Without it the agent cannot refuse the master as its own replica.
		return outcome{}, errors.New("server_uuid master belum diketahui; ulangi dari tahap Periksa master")
	}
	topo, err := jr.r.d.Store.GetTopology(jr.job.TopologyID)
	if err != nil {
		return outcome{}, err
	}
	// Before anything reaches the target (preflight, and with it every later
	// drop): a replica-only database must have been acknowledged.
	if len(jr.st.WipeList) > 0 {
		if err := jr.enforceWipeOnly(ctx); err != nil {
			return outcome{}, err
		}
	}
	var reclaim uint64
	if jr.st.Resync {
		reclaim = jr.replicaDataBytes()
	}
	preflight := func(confirm bool) (proto.PreflightResult, error) {
		var res proto.PreflightResult
		err := jr.call(ctx, jr.target(), "mysql.preflight", proto.PreflightParams{
			Role: "replica", PeerHost: topo.SourceHost, PeerPort: topo.SourcePort, PeerVersion: jr.st.MasterVersion,
			PeerServerUUID: jr.st.MasterUUID, PeerDataBytes: jr.st.DataBytes, PeerDatabases: jr.st.PeerDatabases,
			Databases: jr.st.Databases, ConfirmWipe: confirm, PeerLowerCaseTableNames: jr.st.MasterLCTN,
			Resync: jr.st.Resync, WipeList: jr.st.WipeList, ReclaimBytes: reclaim,
		}, &res)
		return res, err
	}
	res, err := preflight(false)
	if err != nil {
		return outcome{}, err
	}
	if !jr.st.Resync {
		jr.st.WipeList = nil
	}
	if res.Worst != proto.CheckFail {
		// What the next steps would remove from the target is shown first:
		// databases an earlier attempt left (dropped before the copy), and
		// replication from another source (reset in Siapkan replika). The
		// approval is bound to exactly what was shown.
		var list []string
		if hasCheck(res.Checks, "leftover", proto.CheckNeedsConfirm) {
			if list, err = jr.leftoverDatabases(ctx); err != nil {
				return outcome{}, err
			}
			if jr.st.Resync {
				list = slices.DeleteFunc(list, func(d string) bool { return slices.Contains(jr.st.WipeList, d) })
			}
		}
		foreign := foreignSource(res.Status.Replica, topo)
		if len(list) > 0 || foreign != "" {
			key := slices.Clone(list)
			if foreign != "" {
				key = append(key, "source:"+foreign)
			}
			h := hashList(key)
			if !approved || h != jr.st.WipeHash {
				jr.st.WipeHash = h
				var msg []string
				jr.st.WaitList = nil
				switch {
				case len(list) > 0 && jr.st.Resync:
					jr.st.WaitReason, jr.st.WaitList = WaitWipe, list
					msg = append(msg, wipeWaitText("database berikut tidak ada di daftar yang disetujui saat Resync ulang "+
						"dimulai dan akan ikut dihapus", "lalu disalin ulang dari master", list, jr.st.Databases))
				case len(list) > 0 && jr.st.RebuildOldMaster:
					jr.st.WaitReason, jr.st.WaitList = WaitWipe, list
					msg = append(msg, wipeWaitText("database berikut di master lama ini akan dihapus",
						"lalu disalin ulang dari master baru", list, jr.st.Databases))
				case len(list) > 0:
					jr.st.WaitReason, jr.st.WaitList = WaitWipe, list
					msg = append(msg, wipeWaitText("database dari percobaan sebelumnya akan dihapus",
						"lalu disalin ulang dari master", list, jr.st.Databases))
				default:
					jr.st.WaitReason = WaitForeignSource
				}
				if foreign != "" {
					msg = append(msg, fmt.Sprintf("server tujuan sedang diatur sebagai replika dari %s; pengaturan replikasi "+
						"itu akan dihapus (server tujuan tidak lagi mengikuti %s)", foreign, foreign))
				}
				jr.save()
				return wait(strings.Join(msg, ".\n")), nil
			}
			if len(list) > 0 {
				jr.logf("warn", "Pengguna menyetujui penghapusan database: %s.", strings.Join(list, ", "))
			}
			if foreign != "" {
				jr.logf("warn", "Pengguna menyetujui penghapusan pengaturan replikasi dari %s di server tujuan.", foreign)
			}
			if jr.st.Resync {
				list = slices.Concat(jr.st.WipeList, list)
				slices.Sort(list)
				list = slices.Compact(list)
			}
			jr.st.WipeList = list
			jr.save()
			if len(list) > 0 {
				if res, err = preflight(true); err != nil {
					return outcome{}, err
				}
			}
		}
	}
	jr.logChecks(res.Checks)
	if res.Worst == proto.CheckFail {
		return outcome{}, agentTextError{server: jr.serverName(jr.target()), text: failedChecks(res.Checks, proto.CheckFail)}
	}
	if left := failedChecks(res.Checks, proto.CheckNeedsConfirm); left != "" {
		return outcome{}, errors.New("masih perlu konfirmasi: " +
			agentTextError{server: jr.serverName(jr.target()), text: left}.Error())
	}
	if jr.st.Resync && len(jr.st.WipeList) > 0 {
		jr.logf("info", "Database replika lama yang akan dibuang sebelum salinan: %s.", strings.Join(jr.st.WipeList, ", "))
	}
	method := res.Method
	if jr.st.ForceDump {
		method = "dump"
	}
	if method != "clone" && method != "dump" {
		return outcome{}, errors.New("tidak ada cara salinan yang bisa dipakai untuk server ini")
	}
	jr.st.Method = method
	jr.save()
	jr.preflightFresh = true
	jr.logf("info", "Metode salinan awal: %s.", method)
	return done("metode salinan: %s", method), nil
}

// replicaDataBytes is the size of the target's databases in its stored
// inventory; 0 without one.
func (jr *jobRun) replicaDataBytes() uint64 {
	inv, err := jr.r.d.Store.GetInventory(jr.target())
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			jr.r.log.Warn("read replica inventory", "job", jr.job.ID, "err", err)
		}
		return 0
	}
	var n uint64
	for _, d := range inv.Databases {
		n += d.Bytes
	}
	return n
}

// foreignSource is the target's replication source as host:port when it is
// configured and is not this topology's master (one an earlier attempt of
// this job set up is not foreign); "" otherwise.
func foreignSource(rs *proto.ReplicaStatus, topo store.Topology) string {
	if rs == nil || rs.SourceHost == "" {
		return ""
	}
	if strings.EqualFold(rs.SourceHost, topo.SourceHost) && rs.SourcePort == topo.SourcePort {
		return ""
	}
	return net.JoinHostPort(agentPart(rs.SourceHost, 255), strconv.Itoa(rs.SourcePort)) // the agent's value: one line
}

func hasCheck(checks []proto.Check, id, status string) bool {
	return slices.ContainsFunc(checks, func(c proto.Check) bool { return c.ID == id && c.Status == status })
}

// leftoverDatabases are the target's databases that the master also has,
// sorted; it refreshes the target's inventory on the way.
func (jr *jobRun) leftoverDatabases(ctx context.Context) ([]string, error) {
	cctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	// The whole list: a cut one would hide leftovers (R-130).
	all, err := jr.r.fullInventory(cctx, jr.target())
	if err != nil {
		return nil, err
	}
	var out []string
	for _, d := range all {
		if slices.Contains(jr.st.PeerDatabases, d.Name) {
			out = append(out, d.Name)
		}
	}
	slices.Sort(out)
	return out, nil
}

// NotCopied are the databases of list, a list to drop, that a job copying
// selected does not copy again; selected empty means every database.
func NotCopied(list, selected []string) []string {
	if len(selected) == 0 {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(list), func(d string) bool { return slices.Contains(selected, d) })
}

// wipeWaitText asks to approve dropping list, the master's databases found
// on the target (T9 for an old master). again, "copied again", is said of
// the whole list only when the job copies all of it; otherwise P965 names
// the ones that are dropped and not copied.
func wipeWaitText(lead, again string, list, selected []string) string {
	skipped := NotCopied(list, selected)
	if len(skipped) == 0 {
		return lead + " " + again + ": " + strings.Join(nameList(list), ", ")
	}
	return lead + ": " + strings.Join(nameList(list), ", ") + ". Pekerjaan ini hanya menyalin database yang dipilih. " +
		"Tidak dipilih, jadi dihapus dan tidak disalin lagi (salinannya di master tidak disentuh): " +
		strings.Join(nameList(skipped), ", ")
}

// hashList binds a confirmation to the exact list shown.
func hashList(list []string) string {
	sum := sha256.Sum256([]byte(strings.Join(list, "\n")))
	return hex.EncodeToString(sum[:])
}

func (jr *jobRun) replicaInstall(ctx context.Context, approved bool) (outcome, error) {
	if !jr.st.NeedsInstall {
		return skipped("MySQL sudah terpasang"), nil
	}
	// A retry after the install itself succeeded skips straight to the checks.
	var pr proto.ProbeResult
	if err := jr.call(ctx, jr.target(), "probe", nil, &pr); err != nil {
		return outcome{}, err
	}
	if !pr.MySQL.Installed {
		series := jr.masterRelease()
		if series == "" {
			return outcome{}, errors.New("seri MySQL master tidak diketahui")
		}
		jr.logf("info", "Memasang MySQL seri %s di %s.", series, jr.serverName(jr.target()))
		var res proto.InstallResult
		if err := jr.runAgentJob(ctx, jr.target(), "mysql.install",
			proto.InstallParams{Series: series, ExactVersion: jr.st.MasterVersion}, &res); err != nil {
			return outcome{}, jr.installRefusal(err)
		}
		jr.logf("info", "MySQL %s terpasang (%s).", agentPart(res.Version, maxShownValue), agentPart(res.Source, 300))
	}
	// The installer stored the dbpanel_admin account on the agent.
	if _, err := jr.r.readInventory(ctx, jr.target()); err != nil {
		return outcome{}, err
	}
	return jr.replicaPreflight(ctx, approved)
}

// masterRelease is the master's release line, read from its version: a job
// stored by an older panel names every 9.x "9", which an older agent
// installs from another channel. "" when it cannot be told.
func (jr *jobRun) masterRelease() string {
	if s := mysqlversion.Series(jr.st.MasterVersion); s != "" {
		return s
	}
	if jr.st.MasterSeries == "9" {
		return ""
	}
	return jr.st.MasterSeries
}

// textInstallAgentOld is P739.
const textInstallAgentOld = "Agent di %s belum diperbarui ke versi panel dan belum bisa memasang MySQL 9.7. " +
	"Perbarui agent di server itu (Pasang ulang agent di halaman server), lalu klik Ulangi."

// installRefusal adds the way out to a failed mysql.install: an agent from
// before series 9.7 refuses its parameters. Start and Ulangi are refused by
// the gate for an agent of another version; this is for one whose version
// changed after the gate judged it.
func (jr *jobRun) installRefusal(err error) error {
	if jr.masterRelease() != "9.7" || !errors.Is(err, &proto.Error{Code: proto.CodeBadParams}) {
		return err
	}
	srv, getErr := jr.r.d.Store.GetServer(jr.target())
	if getErr != nil || !jr.r.agentOutdated(srv) {
		return err
	}
	return fmt.Errorf(textInstallAgentOld+" %w", srv.Name, err)
}

func (jr *jobRun) replicaPrepare(ctx context.Context, _ bool) (outcome, error) {
	jr.sweepDumpAccounts(ctx)
	// A resynced replica keeps its server_id (0 asks the agent to keep it):
	// a new one would only cost a restart.
	if jr.st.ReplicaServerID == 0 && !jr.st.Resync {
		id, err := replicaServerID(jr.st.MasterMySQLID)
		if err != nil {
			return outcome{}, err
		}
		jr.st.ReplicaServerID = id
		jr.save()
	}
	var res proto.ConfigureResult
	if err := jr.call(ctx, jr.target(), "mysql.configure", proto.ConfigureParams{
		Role: "replica", ServerID: jr.st.ReplicaServerID, EnableClone: jr.st.Method == "clone", GTID: true,
	}, &res); err != nil {
		return outcome{}, err
	}
	jr.logApplied(res.Applied)
	if res.ServerID != 0 && res.ServerID == jr.st.MasterMySQLID {
		return outcome{}, fmt.Errorf("server_id replika (%d) sama dengan master", res.ServerID)
	}
	if jr.st.ReplicaServerID == 0 {
		jr.st.ReplicaServerID = res.ServerID
		jr.save()
	}
	if res.NeedsRestart {
		// It restarts unasked: a new replica serves no application yet,
		// and a resynced one may serve reads but is being rebuilt (the
		// resync modal says MySQL on the replica may restart).
		jr.logf("info", "Memulai ulang MySQL di %s: %s.", jr.serverName(jr.target()), agentList(res.RestartReasons, "; "))
		var rr proto.RestartResult
		if err := jr.callWithin(ctx, restartTimeout, jr.target(), "mysql.restart", nil, &rr); err != nil {
			return outcome{}, err
		}
	}
	if err := jr.relockTarget(ctx); err != nil {
		return outcome{}, err
	}
	jr.logf("info", "Server tujuan sekarang hanya-baca (super_read_only).")
	if err := jr.replicaAccount(ctx); err != nil {
		return outcome{}, err
	}
	// A first snapshot starts from no replication state. A source left by
	// an earlier attempt would make the dump keep the target's old GTID
	// history (COMMENTED mode), and auto-positioning would then replay
	// transactions the fresh data already holds; its filter is stale too.
	var st proto.MySQLStatus
	if err := jr.call(ctx, jr.target(), "mysql.status", nil, &st); err != nil {
		return outcome{}, err
	}
	if st.Replica != nil {
		if err := jr.call(ctx, jr.target(), "mysql.resetReplica", nil, nil); err != nil {
			return outcome{}, err
		}
		jr.logf("info", "Pengaturan replikasi lama di server tujuan (dari percobaan sebelumnya) dihapus.")
	}
	return done("server_id %d, hanya-baca", jr.st.ReplicaServerID), nil
}

// replicaServerID picks a random server_id in 2..2^32-1 other than the
// master's.
func replicaServerID(master uint32) (uint32, error) {
	for {
		var b [4]byte
		if _, err := rand.Read(b[:]); err != nil {
			return 0, err
		}
		if id := binary.BigEndian.Uint32(b[:]); id > 1 && id != master {
			return id, nil
		}
	}
}

func (jr *jobRun) replicaSnapshot(ctx context.Context, approved bool) (outcome, error) {
	if jr.st.AdminReplaced {
		// The copy is done; it waits for the user to reconnect.
		return jr.verifyCopyAfterReconnect(ctx)
	}
	if out, ok, err := jr.preflightBeforeDrop(ctx, approved); !ok {
		return out, err
	}
	name := jr.serverName(jr.target())
	// A clone target has no user databases (the agent picks clone only
	// then); the form's ConfirmWipe pre-approves replacing the rest.
	if jr.st.Method == "clone" && !jr.st.ConfirmWipe && !jr.st.CloneApproved {
		if !approved {
			jr.st.WaitReason = WaitClone
			jr.save()
			return wait(fmt.Sprintf("CLONE akan menghapus SEMUA database di %s. Lanjutkan?", name)), nil
		}
		jr.st.CloneApproved = true
		jr.save()
	}
	topo, password, err := jr.replAccount()
	if err != nil {
		return outcome{}, err
	}
	cmd := jr.snapshotCmd()
	// An earlier attempt's copy still running (a retry, or a panel
	// restart) is waited for: nothing may be dropped under it.
	reattach := jr.earlierAgentJob(ctx, jr.target(), cmd)
	// The copy reads the master with a temporary account for the address
	// the replica's own account was proven from, found before anything is
	// dropped.
	host := ""
	if !reattach {
		acc, err := jr.currentAccount(ctx)
		if err != nil {
			return outcome{}, jr.changedAccountError(ctx, err)
		}
		host = acc.Host
	}
	p := proto.SnapshotParams{Host: topo.SourceHost, Port: topo.SourcePort, EstimateBytes: jr.st.DataBytes, SSL: true}
	if err := jr.verifySnapshot(ctx, &p); err != nil {
		return outcome{}, err
	}
	if cmd == "mysql.dumpFrom" {
		p.Databases = jr.st.Databases
		// A first copy of some databases: the replica filters the master's
		// account statements out, so the agent makes the check login.
		if len(p.Databases) > 0 {
			p.CheckPassword = password
		}
	}
	if cmd == "mysql.dumpFrom" {
		if len(jr.st.WipeList) > 0 && !reattach {
			// Every confirmed leftover goes, also those not selected now.
			var dr proto.DropDatabasesResult
			if err := jr.call(ctx, jr.target(), "mysql.dropDatabases",
				proto.DropDatabasesParams{Databases: jr.st.WipeList}, &dr); err != nil {
				return outcome{}, err
			}
			if jr.st.RebuildOldMaster && len(dr.Dropped) > 0 {
				// The old master's data began to go (rebuildBeforeDestruction).
				jr.st.WipeDropped = true
				jr.save()
			}
			jr.logf("info", "Database lama dihapus: %s.", strings.Join(dr.Dropped, ", "))
		}
		jr.logf("info", "Menyalin dengan dump; master dikunci sesaat (FLUSH TABLES WITH READ LOCK) saat dump dimulai.")
	} else {
		jr.logf("info", "Menyalin dengan CLONE; semua isi MySQL di %s diganti salinan master.", name)
	}
	if reattach {
		jr.logf("info", "Salinan dari percobaan sebelumnya masih berjalan atau sudah selesai; ditunggu, tidak diulang.")
	}
	var res proto.SnapshotResult
	sentBefore := jr.st.CopySent
	jr.copyWatch = jr.st.RebuildOldMaster
	err = jr.copySnapshot(ctx, cmd, p, host, reattach, &res)
	jr.copyWatch = false
	if err != nil {
		// The agent refused the copy command itself: it does that before
		// any local change, so this attempt did not send a copy after all.
		if jr.st.RebuildOldMaster && !sentBefore && jr.st.CopySent && !jr.st.CopyBegan && !jr.agentStarted &&
			jr.startRefused {
			jr.st.CopySent = false
			jr.save()
		}
		// The agent began the copy (or may have: its start answer was lost) and it failed: the listed databases are
		// dropped before the copy starts, so they may already be gone.
		if jr.st.Resync && len(jr.st.WipeList) > 0 && (jr.agentStarted || jr.startLost) {
			jr.logf("warn", textWipeMaybeGone, strings.Join(jr.st.WipeList, ", "))
		}
		return outcome{}, err
	}
	if jr.st.Resync && len(jr.st.WipeList) > 0 {
		// Said only now that the copy replaced them (M4): a refusal before
		// the drop leaves only "akan dibuang".
		jr.logf("info", "Database replika lama yang dibuang sebelum salinan: %s.", strings.Join(jr.st.WipeList, ", "))
	}
	jr.st.SnapshotGTID = res.GTIDExecuted
	if jr.st.RebuildOldMaster {
		jr.st.CopyBegan = true
	}
	jr.save()
	if res.AdminReplaced {
		jr.st.AdminReplaced = true
		jr.st.WaitReason = WaitReconnect
		jr.save()
		jr.logf("warn", "Salinan selesai (%d byte), tetapi akun admin MySQL replika ikut terganti oleh akun-akun master.", res.Bytes)
		return wait(jr.reconnectMessage()), nil
	}
	if jr.st.Method == "clone" {
		// The agent lifts the lock for CLONE and the restart applies it
		// again from the persisted settings; make sure (idempotent) before
		// replication is connected.
		if err := jr.relockTarget(ctx); err != nil {
			return outcome{}, err
		}
	}
	if jr.st.Method == "clone" || len(jr.st.Databases) == 0 {
		jr.logf("warn", "Replika sekarang membawa akun-akun MySQL dari master (ikut tersalin).")
	}
	return done("%s selesai (%d byte)", jr.st.Method, res.Bytes), nil
}

// textWipeMaybeGone is P293 (not in the design; deferred D17 rr1): the line
// after a copy that failed once the agent began it, in a Resync that listed
// databases to drop; the %s is that list.
const textWipeMaybeGone = "Salinan gagal sesudah agent mulai bekerja di replika: database replika lama yang disebut tadi (%s) mungkin " +
	"sudah dibuang dari server itu, karena pembuangan berjalan sebelum salinan dimulai."

// snapshotCmd is the agent command that copies the data by jr.st.Method.
func (jr *jobRun) snapshotCmd() string {
	if jr.st.Method == "dump" {
		return "mysql.dumpFrom"
	}
	return "mysql.cloneFrom"
}

// preflightBeforeDrop runs the preflight (and with it enforceWipeOnly's
// fresh read of the master) again before the snapshot step of a job that
// drops data drops or clones anything, when this run has not run it yet:
// an Approve, a Retry from any step, or a restart starts a new run (spec
// 5.6). An earlier attempt's copy still running is waited for instead
// (nothing is dropped under it). ok is false when the step must end with
// out and err (a failure, or a wait for the user).
//
// approved passes to the preflight only when the wait this step returned
// last was the preflight's own (leftovers or a foreign source): approving
// the CLONE wait approves no list.
func (jr *jobRun) preflightBeforeDrop(ctx context.Context, approved bool) (out outcome, ok bool, err error) {
	if jr.preflightFresh || !dropsData(jr.job.Kind, jr.st) || jr.earlierAgentJob(ctx, jr.target(), jr.snapshotCmd()) {
		return outcome{}, true, nil
	}
	jr.logf("info", "Pemeriksaan server tujuan dijalankan lagi sebelum data dibuang.")
	approved = approved && (jr.st.WaitReason == WaitWipe || jr.st.WaitReason == WaitForeignSource)
	out, err = jr.replicaPreflight(ctx, approved)
	if err != nil || out.status != store.StepDone {
		return out, false, err
	}
	return outcome{}, true, nil
}

// reconnectMessage asks the user, in plain words, to reconnect the
// target's MySQL with the master's admin account after the copy brought
// the master's accounts.
func (jr *jobRun) reconnectMessage() string {
	return fmt.Sprintf("Data sudah tersalin, tetapi salinan itu juga membawa akun-akun MySQL dari master %s, sehingga akun "+
		"admin yang tersimpan untuk %s tidak berlaku lagi.\n"+
		"1. Buka halaman server %s dan klik Hubungkan MySQL.\n"+
		"2. Masukkan akun admin MySQL milik master %s (akun yang sama dengan yang dipakai di Hubungkan MySQL di master).\n"+
		"3. Kembali ke halaman ini dan klik Sudah saya hubungkan ulang. Data tidak disalin ulang.",
		jr.serverName(jr.master()), jr.serverName(jr.target()), jr.serverName(jr.target()), jr.serverName(jr.master()))
}

// verifyCopyAfterReconnect continues a snapshot whose copy replaced the
// target's accounts: once the stored account logs in again, the copy is
// checked (clone_status for CLONE, the GTID set) and the target made
// read-only again; the step then ends without copying again.
func (jr *jobRun) verifyCopyAfterReconnect(ctx context.Context) (outcome, error) {
	var st proto.MySQLStatus
	if err := jr.call(ctx, jr.target(), "mysql.status", nil, &st); err != nil {
		if loginRefused(err) {
			jr.logf("warn", "Login ke MySQL replika masih ditolak: %v", err)
			jr.st.WaitReason = WaitReconnect
			jr.save()
			return wait(jr.reconnectMessage()), nil
		}
		return outcome{}, err
	}
	if jr.st.Method == "clone" && (st.CloneState != "Completed" || st.CloneError != "") {
		return outcome{}, fmt.Errorf("CLONE tidak selesai di server tujuan: status %q %s; ulangi Buat replika", st.CloneState,
			agentPart(st.CloneError, maxLogLine))
	}
	if jr.st.SnapshotGTID == "" {
		jr.st.SnapshotGTID = st.GTIDExecuted
	}
	if st.GTIDExecuted == "" {
		return outcome{}, errors.New("set GTID server tujuan kosong setelah salinan; ulangi Buat replika")
	}
	// The load lifted read-only and may not have put it back under the
	// replaced account.
	if err := jr.relockTarget(ctx); err != nil {
		return outcome{}, err
	}
	if _, err := jr.r.readInventory(ctx, jr.target()); err != nil {
		jr.r.log.Warn("refresh target inventory", "job", jr.job.ID, "err", logErr(err))
	}
	jr.st.AdminReplaced = false
	jr.save()
	jr.logf("info", "Akun MySQL replika terhubung lagi; salinan diperiksa (GTID %s).", gtidValue(st.GTIDExecuted))
	return done("%s selesai; akun MySQL replika terhubung ulang", jr.st.Method), nil
}

// loginRefused reports whether an agent answered that the stored MySQL
// account was refused (1045, 1698).
func loginRefused(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "login MySQL gagal") && (strings.Contains(msg, "1045") || strings.Contains(msg, "1698"))
}

// replAccount is the topology and its replication password.
func (jr *jobRun) replAccount() (store.Topology, string, error) {
	return jr.r.replAccountOf(jr.job.TopologyID)
}

func (r *Runner) replAccountOf(topologyID int64) (store.Topology, string, error) {
	topo, err := r.d.Store.GetTopology(topologyID)
	if err != nil {
		return topo, "", err
	}
	plain, err := r.d.Secrets.Open(topo.ReplPasswordEnc)
	if err != nil {
		return topo, "", fmt.Errorf("buka password replikasi tersimpan: %w", err)
	}
	return topo, string(plain), nil
}

// replicaAccount gives a replica that copies only some databases the check
// login, while its server is pinned replica and read-only (a full replica
// gets it from the master with the mysql schema). This step runs before the
// copy and does not alter a login that is already there (SEC-42). A first
// copy of some databases then removes the login and makes it again with the
// same password (the agent's cleanCopyAccounts), so whether it logs in is
// checked after the copy (ensureCheckLogin).
func (jr *jobRun) replicaAccount(ctx context.Context) error {
	if len(jr.st.Databases) == 0 {
		return nil
	}
	_, password, err := jr.replAccount()
	if err != nil {
		return err
	}
	res, err := ensureReplAccount(ctx, jr.call, jr.target(), password, nil)
	if err != nil {
		return err
	}
	if !res.Created {
		jr.r.log.Warn("check login already on the new selective replica; not altered by this step (SEC-42)",
			"job", jr.job.ID, "server_id", jr.target())
	}
	return nil
}

// The texts of a check login that cannot be used, quoted in README.md and in
// web/templates/panduan.html. P707 and P710 to P712 are the causes
// (checkLoginCause), of P560 on a replica and of P709 on a master.
const (
	// textCheckLoginNotReady is P560: the replica's name and the cause.
	textCheckLoginNotReady = "Login pemeriksaan di replika %s belum bisa dipakai (%s), jadi replikasi belum disambungkan: " +
		"tanpa login itu promote berikutnya akan ditolak. Tekan Ulangi. Bila tetap gagal, jalankan Buat replika dari " +
		"awal untuk server ini."
	// textCheckLoginRefused is P707, a cause of P560.
	textCheckLoginRefused = "MySQL di sana menolak sandinya: login itu sudah ada dengan sandi lain, atau terkunci"
	// textCheckLoginNewRefused is P710: a login this command made.
	textCheckLoginNewRefused = "login itu baru saja dibuat tetapi ditolak MySQL di sana; periksa log MySQL di server itu"
	// textCheckLoginCaptured is P711: the other account, twice.
	textCheckLoginCaptured = "akun %s di sana menangkap login dari server itu sendiri, jadi sandinya tidak bisa " +
		"diperiksa; jalankan sebagai root MySQL di server itu: DROP USER %s;"
	// textCheckLoginCapturedReplica is P714, P711 on a replica, whose
	// read-only MySQL refuses account statements: the other account. A new
	// Buat replika copies again, which remakes the login (a copy of some
	// databases) or brings the master's (a full copy).
	textCheckLoginCapturedReplica = "akun %s di sana menangkap login dari server itu sendiri, dan login pemeriksaan " +
		"yang ada tidak bisa diperiksa; jangan mengubah akun di replika, jalankan Buat replika dari awal untuk server " +
		"ini (salinannya membuat login itu lagi). Bila tetap sama, login itu berasal dari master: sebagai root MySQL " +
		"di server master jalankan DROP USER 'dbpanel_cek'@'%%'; lalu Siapkan master di sana, lalu Buat replika dari awal"
	// textCheckLoginNativeMaster is P832, a check login refused because the
	// server has not got its plugin, on the master.
	textCheckLoginNativeMaster = "login itu memakai plugin mysql_native_password, yang tidak ada di MySQL 9, dan panel " +
		"tidak mengubah akun yang sudah ada; di master ini sebagai root MySQL jalankan DROP USER IF EXISTS " +
		"'dbpanel_cek'@'%'; supaya login itu dibuat lagi dengan caching_sha2_password"
	// textCheckLoginNativeReplica is P846, the same on a replica, which has
	// no channel to the master yet: only a new Buat replika brings it the
	// master's login.
	textCheckLoginNativeReplica = "login itu memakai plugin mysql_native_password, yang tidak ada di MySQL 9, dan panel " +
		"tidak mengubah akun yang sudah ada; jangan mengubah akun di replika. Di server master sebagai root MySQL jalankan " +
		"DROP USER IF EXISTS 'dbpanel_cek'@'%'; lalu Siapkan ulang di halaman server master (tombol Siapkan sebagai " +
		"master, di Tindakan lanjutan), lalu jalankan Buat replika dari awal untuk server ini"
	// textCheckLoginNativeWarn is P834, a job log line for a master's check
	// login with that plugin which works today: the server's name.
	textCheckLoginNativeWarn = "Login pemeriksaan dbpanel_cek di %s memakai plugin mysql_native_password, yang tidak ada " +
		"di MySQL 9: sesudah MySQL dinaikkan ke 9 login itu tidak bisa dipakai, dan panel tidak mengubah akun yang sudah " +
		"ada. Sebelum menaikkan, di master sebagai root MySQL jalankan DROP USER IF EXISTS 'dbpanel_cek'@'%%'; lalu " +
		"langsung Siapkan ulang di halaman server master (tombol Siapkan sebagai master, di Tindakan lanjutan)."
	// textCheckLoginNativeWarnReplica is P847, the same for a replica: its
	// name.
	textCheckLoginNativeWarnReplica = "Login pemeriksaan dbpanel_cek di replika %s memakai plugin mysql_native_password, " +
		"yang tidak ada di MySQL 9: sesudah MySQL dinaikkan ke 9 login itu tidak bisa dipakai, dan panel tidak mengubah " +
		"akun yang sudah ada. Sebelum menaikkan, di master sebagai root MySQL jalankan DROP USER IF EXISTS " +
		"'dbpanel_cek'@'%%'; lalu langsung Siapkan ulang di halaman server master (tombol Siapkan sebagai master, di " +
		"Tindakan lanjutan). Replika yang tersambung menerima perubahan itu lewat replikasi; bila replikasi server ini " +
		"belum tersambung, jalankan Buat replika dari awal untuk server ini sesudahnya."
	// textCheckLoginPluginRefused is P858, a login refused with error 1524
	// whose password could not be proven either, on the master.
	textCheckLoginPluginRefused = "MySQL di sana menolak login itu dengan error 1524 karena plugin suatu akun tidak ada " +
		"di MySQL itu, dan sandi akun 'dbpanel_cek'@'%' tidak bisa diperiksa agent; di master ini sebagai root MySQL " +
		"jalankan DROP USER IF EXISTS 'dbpanel_cek'@'%'; supaya login itu dibuat lagi dengan caching_sha2_password"
	// textCheckLoginPluginRefusedReplica is P859, the same on a replica.
	textCheckLoginPluginRefusedReplica = "MySQL di sana menolak login itu dengan error 1524 karena plugin suatu akun " +
		"tidak ada di MySQL itu, dan sandi akun 'dbpanel_cek'@'%' tidak bisa diperiksa agent; jangan mengubah akun di " +
		"replika. Di server master sebagai root MySQL jalankan DROP USER IF EXISTS 'dbpanel_cek'@'%'; lalu Siapkan ulang " +
		"di halaman server master (tombol Siapkan sebagai master, di Tindakan lanjutan), lalu jalankan Buat replika dari " +
		"awal untuk server ini"
	// textCheckLoginNoTLS is P712.
	textCheckLoginNoTLS = "MySQL di sana belum menawarkan TLS"
)

// capturedRowRe is an account that can take the check login's own
// connections: anonymous, or another row of its name. Nothing else the agent
// reports enters the command the operator is told to run.
var capturedRowRe = regexp.MustCompile(`^'(` + replUser + `)?'@'[^'\\;\x60]*'$`)

// checkLoginCause is why res says the password does not log in; "" when the
// only thing known is that MySQL refused a login that was already there.
// replica: the server asked is one, so no command it would refuse is named.
func checkLoginCause(res proto.EnsureCheckAccountResult, replica bool) string {
	switch {
	case res.NoTLS:
		return textCheckLoginNoTLS
	case res.PluginRefused && !res.LoginOK:
		if replica {
			return textCheckLoginPluginRefusedReplica
		}
		return textCheckLoginPluginRefused
	case res.PluginMissing && !res.LoginOK:
		if replica {
			return textCheckLoginNativeReplica
		}
		return textCheckLoginNativeMaster
	case capturedRowRe.MatchString(res.CapturedBy):
		// In backticks: a step's message censors quoted literals, and the
		// anonymous account's name is one.
		account := strings.ReplaceAll(res.CapturedBy, "'", "`")
		if replica {
			return fmt.Sprintf(textCheckLoginCapturedReplica, account)
		}
		return fmt.Sprintf(textCheckLoginCaptured, account, account)
	case res.Created:
		return textCheckLoginNewRefused
	}
	return ""
}

// warnNativeCheckLogin logs text (P834 or P847) for a working check login
// whose plugin MySQL 9 has not got.
func (jr *jobRun) warnNativeCheckLogin(res proto.EnsureCheckAccountResult, text string, serverID int64) {
	if res.NativePlugin {
		jr.logf("warn", text, jr.serverName(serverID))
	}
}

// ensureCheckLogin makes sure, after any way of copying, that the target has
// the check login and that the topology's password logs in to it, before the
// channel is configured.
func (jr *jobRun) ensureCheckLogin(ctx context.Context) error {
	_, password, err := jr.replAccount()
	if err != nil {
		return err
	}
	var res proto.EnsureCheckAccountResult
	err = jr.call(ctx, jr.target(), "mysql.ensureCheckAccount", proto.EnsureCheckAccountParams{Password: password}, &res)
	if err == nil && res.LoginOK {
		jr.warnNativeCheckLogin(res, textCheckLoginNativeWarnReplica, jr.target())
		return nil
	}
	if err == nil {
		cause := checkLoginCause(res, true)
		if cause == "" {
			cause = textCheckLoginRefused
		}
		// The panel's own words: not censored as an agent's would be.
		err = errors.New(cause)
	}
	name := jr.serverName(jr.target())
	return stepError(fmt.Sprintf(textCheckLoginNotReady, name, fitCause(err, textCheckLoginNotReady, name, "")))
}

// replicaCert gives the target its own certificate (and the CA file); the
// job fails without it. A copy that brought the master's accounts may have
// replaced the stored admin account: the step then waits for the user to
// reconnect it, like replicaConnect.
func (jr *jobRun) replicaCert(ctx context.Context, approved bool) (outcome, error) {
	out, err := jr.mustInstallCert(jr.target(), jr.replicaCertError)(ctx, approved)
	if err != nil && loginRefused(err) {
		jr.logf("warn", "Login ke MySQL replika ditolak: %v", err)
		jr.st.WaitReason = WaitReconnect
		jr.save()
		return wait(jr.reconnectMessage()), nil
	}
	return out, err
}

// replicaCertError words why the replica's certificate was not installed:
// P531, followed by P532 for client-certificate accounts. A refused login
// stays as it is (the step waits for the reconnect).
func (jr *jobRun) replicaCertError(cause error) error {
	if loginRefused(cause) {
		return cause
	}
	format := textReplicaCertFailed
	if te, ok := errors.AsType[agentTextError](cause); ok && strings.Contains(te.text, proto.PhraseClientCertAccounts) {
		format += " " + textClientCert
	}
	name := jr.serverName(jr.target())
	return stepError(fmt.Sprintf(format, name, fitCause(cause, format, name, "")))
}

// replicaAccountStep finds the address the master sees the target from,
// makes the replica's own account for it and proves the login, before any
// command changes the target.
func (jr *jobRun) replicaAccountStep(ctx context.Context, _ bool) (outcome, error) {
	acc, err := jr.currentAccount(ctx)
	if err != nil {
		return outcome{}, accountStepError(err)
	}
	return done(textAccountReady, acc.Name, acc.Host), nil
}

// currentAccount is the job's replica account while it is "membuat" or
// "aktif", else a new one, proven from the target: a failed attempt drops
// the account it was making.
func (jr *jobRun) currentAccount(ctx context.Context) (store.ReplicaAccount, error) {
	var none store.ReplicaAccount
	topo, err := jr.r.d.Store.GetTopology(jr.job.TopologyID)
	if err != nil {
		return none, err
	}
	if jr.st.AccountID != 0 {
		acc, err := jr.r.accountRow(store.ReplicaAccount{ID: jr.st.AccountID, TopologyID: topo.ID})
		switch {
		case err == nil && acc.State != store.AccountDrop:
			return acc, nil
		case err != nil && !errors.Is(err, store.ErrNotFound):
			return none, err
		}
	}
	view, err := jr.r.findSourceView(ctx, jr.call, topo, jr.target())
	if err != nil {
		return none, err
	}
	acc, release, err := jr.makeJobAccount(ctx, topo, view)
	if err != nil {
		return none, err
	}
	release()
	return acc, nil
}

// makeJobAccount makes, proves and stores as the job's own a new account for
// the target. It stays "membuat"; the caller calls release once the job's
// state or the account's holds it.
func (jr *jobRun) makeJobAccount(ctx context.Context, topo store.Topology, view sourceView) (store.ReplicaAccount, func(), error) {
	var none store.ReplicaAccount
	why := reasonCreate
	switch {
	case jr.st.Resync:
		why = reasonResync
	case jr.st.RebuildOldMaster:
		why = reasonRebuild
	}
	acc, release, err := jr.r.makeReplicaAccount(ctx, jr.call, topo, jr.target(), view, why, actor{JobID: jr.job.ID}, jr.logf)
	if err != nil {
		// The account it was making is marked for dropping: drop it now.
		if ctx.Err() == nil {
			jr.r.payAccountDebts(ctx, topo.ID)
		}
		return none, nil, err
	}
	jr.st.AccountID, jr.st.AccountIP = acc.ID, acc.Host
	jr.save()
	return acc, release, nil
}

// renewAccount replaces the job's "aktif" account, which the master refuses,
// by a new proven one, following a change of the target's address. The old
// one stays until the new one is proven in use (dropOldAccounts).
func (jr *jobRun) renewAccount(ctx context.Context, topo store.Topology, old store.ReplicaAccount) (store.ReplicaAccount, func(), error) {
	var none store.ReplicaAccount
	view, err := jr.r.findSourceView(ctx, jr.call, topo, jr.target())
	if err != nil {
		return none, nil, err
	}
	if view.IP != old.Host {
		if err := jr.r.followReplicaAddress(ctx, jr.target(), old.Host, view.IP, actor{JobID: jr.job.ID}, jr.logf); err != nil {
			return none, nil, err
		}
	}
	return jr.makeJobAccount(ctx, topo, view)
}

// accountStepError shows an account service text as written; a bare cause
// keeps the step's title. It is for a step before which the job changed
// nothing.
func accountStepError(err error) error {
	if ae, ok := errors.AsType[*accountError](err); ok && ae.Msg != ae.Short {
		return stepError(ae.Msg)
	}
	return err
}

// changedAccountError is P572: an account or address failure once the job
// has changed the target, so no text may say that nothing was changed.
func (jr *jobRun) changedAccountError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return err
	}
	cause := errors.New(jr.r.accountCause(err).Short)
	replica, master := jr.serverName(jr.target()), jr.serverName(jr.master())
	return stepError(fmt.Sprintf(textAccountAfterChange, replica, master,
		fitCause(cause, textAccountAfterChange, replica, master, "")))
}

func (jr *jobRun) replicaConnect(ctx context.Context, _ bool) (outcome, error) {
	var st proto.MySQLStatus
	if err := jr.call(ctx, jr.target(), "mysql.status", nil, &st); err != nil {
		if loginRefused(err) {
			jr.logf("warn", "Login ke MySQL replika ditolak: %v", err)
			jr.st.WaitReason = WaitReconnect
			jr.save()
			return wait(jr.reconnectMessage()), nil
		}
		return outcome{}, err
	}
	topo, err := jr.r.d.Store.GetTopology(jr.job.TopologyID)
	if err != nil {
		return outcome{}, err
	}
	acc, err := jr.currentAccount(ctx)
	if err == nil {
		err = jr.r.ensureReplicaAccount(ctx, jr.call, topo, acc, jr.logf)
		// An earlier attempt activated it: nothing else replaces it.
		if err != nil && acc.State == store.AccountActive && accountRefused(err) {
			var release func()
			if acc, release, err = jr.renewAccount(ctx, topo, acc); err == nil {
				defer release()
			}
		}
	}
	if err != nil {
		return outcome{}, jr.changedAccountError(ctx, err)
	}
	password, err := jr.r.accountPassword(acc)
	if err != nil {
		return outcome{}, jr.changedAccountError(ctx, err)
	}
	if err := jr.ensureCheckLogin(ctx); err != nil {
		return outcome{}, err
	}
	// The replica verifies the master's certificate against the CA file
	// and the master's address.
	src := proto.ReplicationSourceParams{
		Host: topo.SourceHost, Port: topo.SourcePort, User: acc.Name, Password: password, Databases: jr.st.Databases,
		SSL: true, VerifyServerCert: true,
	}
	if src.SSLCA, err = jr.trustCA(ctx, jr.target()); err != nil {
		return outcome{}, err
	}
	// tls_verified describes the source configured now, and is set only
	// once its receiver is seen connected with verification (SEC-63c).
	if err := jr.r.d.Store.SetReplicaTLSVerified(jr.target(), false); err != nil {
		return outcome{}, err
	}
	// Active before the command leaves: from here the replica may be using
	// the account, so no failure may drop it.
	if err := jr.r.d.Store.ActivateReplicaAccount(acc.ID, jr.r.now()); err != nil {
		return outcome{}, err
	}
	var rs proto.ReplicaStatus
	if err := jr.call(ctx, jr.target(), "mysql.configureReplication", src, &rs); err != nil {
		return outcome{}, err
	}
	// The old master's agent ends its quarantine in this command (G-1):
	// from its OK answer on, the server is no longer the topology's old
	// master, whatever the next steps do. The flag, the end of the marker
	// and the role replica are stored in one transaction, on every pass (a
	// Retry after a failed settle stores them; the agent answers OK again).
	// When that fails nothing of it is stored and the step fails.
	if jr.st.RebuildOldMaster {
		first := !jr.st.QuarantineEnded
		jr.st.QuarantineEnded = true
		if err := jr.settle(); err != nil {
			jr.st.QuarantineEnded = !first
			return outcome{}, fmt.Errorf("simpan keadaan pekerjaan: %w", err)
		}
		if first {
			jr.logf("info", "Karantina master lama berakhir: agent kini menyimpan peran replika.")
		}
	}
	rs, err = jr.startVerifiedReplica(ctx)
	if err != nil {
		return outcome{}, err
	}
	jr.logf("info", "Replikasi diatur memverifikasi sertifikat master: IO %s, SQL %s.", rs.IORunning, rs.SQLRunning)
	return done("IO %s, SQL %s", agentPart(rs.IORunning, 32), agentPart(rs.SQLRunning, 32)), nil
}

// receiverRefused reports whether the master refuses the login of the
// replica's receiver (1045, 1130) while its applier has no error.
func receiverRefused(rs *proto.ReplicaStatus) bool {
	return rs != nil && (rs.LastIOErrno == 1045 || rs.LastIOErrno == 1130) && rs.LastSQLErrno == 0
}

// relink gives the replica a new proven account, as "Perbaiki sambungan
// replikasi" does, and waits for the link again. It runs when the master
// refuses the replica's login, and while an earlier account change is
// unconfirmed, whatever became of that attempt's account.
func (jr *jobRun) relink(ctx context.Context) (*proto.ReplicaStatus, bool, error) {
	// Only the address of the job's account is used: a row already marked
	// for dropping keeps it.
	old, err := jr.r.accountRow(store.ReplicaAccount{ID: jr.st.AccountID, TopologyID: jr.job.TopologyID})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, false, err
	}
	// Stored before anything changes: a failure or a panel restart from
	// here on leaves the change to be made again.
	jr.st.AccountUnconfirmed = true
	if err := jr.saveState(); err != nil {
		return nil, false, err
	}
	topo, err := jr.r.d.Store.GetTopology(jr.job.TopologyID)
	if err != nil {
		return nil, false, err
	}
	acc, release, err := jr.renewAccount(ctx, topo, old)
	if err != nil {
		return nil, false, jr.changedAccountError(ctx, err)
	}
	defer release()
	password, err := jr.r.accountPassword(acc)
	if err != nil {
		return nil, false, jr.changedAccountError(ctx, err)
	}
	ca, err := jr.trustCA(ctx, jr.target())
	if err != nil {
		return nil, false, err
	}
	// Active before the command leaves, as in replicaConnect.
	if err := jr.r.d.Store.ActivateReplicaAccount(acc.ID, jr.r.now()); err != nil {
		return nil, false, err
	}
	var after proto.ReplicaStatus
	if err := jr.call(ctx, jr.target(), "mysql.setReplicationAccount",
		proto.SetReplicationAccountParams{User: acc.Name, Password: password, SSLCA: ca}, &after); err != nil {
		if old := jr.r.oldAccountAgent(jr.target(), err); old != nil {
			return nil, false, jr.changedAccountError(ctx, old)
		}
		return nil, false, err
	}
	// The channel has this account now. Were this not stored, the next
	// attempt would only install another.
	jr.st.AccountUnconfirmed = false
	jr.save()
	return jr.awaitVerifiedLink(ctx, jr.target(), &after)
}

// tlsIOErrno is MySQL's receiver error of a refused TLS connection.
const tlsIOErrno = 2026

// startVerifiedReplica is startReplicaOn on the target. A receiver that
// MySQL refused for TLS is not a failure here: its status is returned, and
// Verifikasi judges it (P533).
func (jr *jobRun) startVerifiedReplica(ctx context.Context) (proto.ReplicaStatus, error) {
	rs, err := jr.startReplicaOn(ctx, jr.target())
	if err == nil || ctx.Err() != nil {
		return rs, err
	}
	var st proto.MySQLStatus
	if serr := jr.call(ctx, jr.target(), "mysql.status", nil, &st); serr != nil || st.Replica == nil ||
		st.Replica.LastIOErrno != tlsIOErrno || st.Replica.LastSQLErrno != 0 {
		return rs, err
	}
	return *st.Replica, nil
}

// unprovenLink stops replication whose link was not proven verified and is
// the failure that says so: P533, or P633 when the stop failed.
func (jr *jobRun) unprovenLink(ctx context.Context, last *proto.ReplicaStatus) error {
	replica, master := jr.serverName(jr.target()), jr.serverName(jr.master())
	said := errors.New(unverifiedText(replica, last))
	if err := jr.call(ctx, jr.target(), "mysql.stopReplica", nil, nil); err != nil {
		why := truncate(redact.Quotes(err.Error()), maxShownValue)
		return stepError(fmt.Sprintf(textLinkStillRuns, replica, master, why,
			fitCause(said, textLinkStillRuns, replica, master, why, "", master), master))
	}
	return stepError(fmt.Sprintf(textLinkUnproven, replica, master,
		fitCause(said, textLinkUnproven, replica, master, "", master), master))
}

// dropOldAccounts marks every other account of the target for dropping, once
// the job's own is proven in use, and pays what is owed.
func (jr *jobRun) dropOldAccounts(ctx context.Context) error {
	if jr.st.AccountID == 0 {
		return nil
	}
	acc, err := jr.r.accountRow(store.ReplicaAccount{ID: jr.st.AccountID, TopologyID: jr.job.TopologyID})
	if errors.Is(err, store.ErrNotFound) || (err == nil && acc.State != store.AccountActive) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := jr.r.d.Store.MarkOtherAccountsDrop(jr.target(), acc.ID, jr.r.now()); err != nil {
		return err
	}
	jr.r.payAccountDebts(ctx, jr.job.TopologyID)
	return nil
}

// settle stores the end of the old master's quarantine: the job's state
// (with QuarantineEnded), no old-master marker, the role replica
// (Store.SettleRebuild, or the settleStore seam in tests).
func (jr *jobRun) settle() error {
	b, err := json.Marshal(jr.st)
	if err != nil {
		return err
	}
	save := jr.r.d.Store.SettleRebuild
	if jr.r.settleStore != nil {
		save = jr.r.settleStore
	}
	return save(jr.job.ID, string(b), jr.target())
}

func (jr *jobRun) replicaVerify(ctx context.Context, _ bool) (outcome, error) {
	// A failed verify stopped replication (stopReplicaAfter); a retry
	// starts it again. START REPLICA on running threads changes nothing.
	rs, err := jr.startVerifiedReplica(ctx)
	if err != nil {
		// START REPLICA answers an error for a refused login too: the
		// status says whether that is what happened.
		var st proto.MySQLStatus
		if ctx.Err() != nil || jr.call(ctx, jr.target(), "mysql.status", nil, &st) != nil || !receiverRefused(st.Replica) {
			return outcome{}, err
		}
		rs = *st.Replica
	}
	last, ok, err := jr.awaitVerifiedLink(ctx, jr.target(), &rs)
	if err != nil {
		return outcome{}, err
	}
	if jr.st.AccountUnconfirmed || (!ok && receiverRefused(last)) {
		if last, ok, err = jr.relink(ctx); err != nil {
			return outcome{}, err
		}
	}
	if !ok {
		return outcome{}, jr.unprovenLink(ctx, last)
	}
	if err := jr.r.d.Store.SetReplicaTLSVerified(jr.target(), true); err != nil {
		return outcome{}, err
	}
	jr.logf("info", "Replikasi memverifikasi sertifikat master %s (thread IO tersambung).", jr.serverName(jr.master()))
	if err := jr.dropOldAccounts(ctx); err != nil {
		return outcome{}, err
	}
	if _, err := jr.waitCaughtUp(ctx); err != nil {
		return outcome{}, err
	}
	jr.setReplicaState(store.ReplicaReady, "")
	// The role and the old-master marker of a rebuild are the settle's
	// alone (replicaConnect, Store.SettleRebuild): verify writes neither.
	if !jr.st.RebuildOldMaster {
		if err := jr.r.d.Store.SetServerRole(jr.target(), store.RoleReplica); err != nil {
			return outcome{}, err
		}
	}
	if jr.st.Resync {
		// Replication runs again: a stop from before the resync is over.
		if err := jr.r.d.Store.SetReplicaPaused(jr.target(), false); err != nil {
			return outcome{}, err
		}
		jr.r.replicaChanged(jr.target())
	}
	jr.logf("info", "Replika sinkron dengan master.")
	jr.r.recordReplicas(ctx, jr.master())
	return done("sinkron"), nil
}

// waitMasterGTID reads the master's gtid_executed and waits up to
// timeoutSec for the replica to execute it.
func (jr *jobRun) waitMasterGTID(ctx context.Context, timeoutSec int) (proto.WaitSyncedResult, error) {
	var ms proto.MySQLStatus
	if err := jr.call(ctx, jr.master(), "mysql.status", nil, &ms); err != nil {
		return proto.WaitSyncedResult{}, err
	}
	var w proto.WaitSyncedResult
	err := jr.callWithin(ctx, time.Duration(timeoutSec+60)*time.Second, jr.target(), "mysql.waitSynced",
		proto.WaitSyncedParams{GTIDSet: ms.GTIDExecuted, TimeoutSec: timeoutSec}, &w)
	return w, err
}

// waitCaughtUp waits for the replica to execute the master's GTID set, in
// windows of syncTimeoutSec: while both replication threads run without an
// error and the replica's executed set grows from window to window, it
// logs the progress and keeps waiting, up to catchUpMax in all. A thread
// error, no progress in a window, or the overall bound fails the step; the
// last two with a catchUpError, which leaves replication running.
func (jr *jobRun) waitCaughtUp(ctx context.Context) (proto.WaitSyncedResult, error) {
	deadline := jr.r.now().Add(jr.r.catchUpMax)
	prev := ""
	for {
		w, err := jr.waitMasterGTID(ctx, syncTimeoutSec)
		if err != nil {
			return w, err
		}
		if w.Synced {
			return w, nil
		}
		s := w.Status
		if s.LastIOErrno != 0 || s.LastSQLErrno != 0 || s.SQLRunning != "Yes" ||
			(s.IORunning != "Yes" && s.IORunning != "Connecting") {
			return w, jr.notSynced(jr.target(), w, fmt.Sprintf("replikasi tidak berjalan (IO %s, SQL %s)", s.IORunning, s.SQLRunning))
		}
		if w.Executed == prev {
			return w, catchUpError{fmt.Sprintf("replika tidak bertambah maju dalam %d menit (IO %s, SQL %s); "+
				"replikasi tetap berjalan, periksa beban server tujuan lalu tekan Ulangi", syncTimeoutSec/60, s.IORunning, s.SQLRunning)}
		}
		if !jr.r.now().Before(deadline) {
			return w, catchUpError{fmt.Sprintf("replika masih menyusul master setelah %s; replikasi tetap berjalan, "+
				"tekan Ulangi untuk menunggu lagi", jr.r.catchUpMax)}
		}
		prev = w.Executed
		msg := "replika masih menyusul master"
		if s.SecondsBehind != nil {
			msg += fmt.Sprintf(" (tertinggal %d detik)", *s.SecondsBehind)
		}
		jr.logf("info", "%s; sudah dieksekusi: %s", strings.ToUpper(msg[:1])+msg[1:], gtidValue(w.Executed))
		jr.setStep(store.StepRunning, msg)
	}
}

// notSynced explains a replica that did not reach the set: a replication
// thread's error when there is one, otherwise lag.
// The thread's error is the agent's (MySQL's) words, labelled as
// serverID's (spec 5.6); lag, which carries the agent's thread states, is
// made one line.
func (jr *jobRun) notSynced(serverID int64, w proto.WaitSyncedResult, lag string) error {
	s := w.Status
	switch {
	case s.LastIOError != "":
		return fmt.Errorf("replika belum sinkron: IO %d %s", s.LastIOErrno,
			jr.r.agentWords(serverID, s.LastIOError, maxLogLine))
	case s.LastSQLError != "":
		return fmt.Errorf("replika belum sinkron: SQL %d %s", s.LastSQLErrno,
			jr.r.agentWords(serverID, s.LastSQLError, maxLogLine))
	}
	return errors.New(agentPart(lag, maxLogLine))
}

// setReplicaState records the job's replica state; lastError may carry
// an agent's text and is censored (redact.Quotes).
func (jr *jobRun) setReplicaState(state, lastError string) {
	lastError = redact.Quotes(lastError)
	if err := jr.r.d.Store.SetReplicaState(jr.job.ServerID, state, lastError); err != nil && !errors.Is(err, store.ErrNotFound) {
		jr.r.log.Warn("replica state", "job", jr.job.ID, "err", err)
	}
	jr.r.replicaChanged(jr.job.ServerID)
}

// stopReplicaAfter stops replication on the target when the job ended at
// or after the step that starts it, so a broken source does not keep
// retrying (best effort).
func (jr *jobRun) stopReplicaAfter(ctx context.Context) {
	if jr.connect < 0 || jr.idx < jr.connect {
		return
	}
	if err := jr.r.d.Hub.Call(ctx, jr.job.ServerID, "mysql.stopReplica", nil, nil); err != nil {
		jr.r.log.Warn("stop replica after failure", "job", jr.job.ID, "err", logErr(err))
	}
}

// enforceWipeOnly refuses a job that would drop a database that exists only
// on the replica unless the user acknowledged exactly that (spec 5.6, R-035).
// It reads the master's databases from the master's agent now, never from the
// stored inventory, which may be stale, and fails closed: an unreadable master,
// or one whose list was cut (refreshInventory), refuses the job. A name of WipeList that the master lacks and WipeOnly does
// not hold is refused; a WipeOnly name the master does have is harmless.
// Names are compared exactly (case-sensitive), as the wipe list is validated
// everywhere. On success PeerDatabases is what the master has right now.
func (jr *jobRun) enforceWipeOnly(ctx context.Context) error {
	res, cut, err := jr.r.refreshInventory(ctx, jr.master())
	if err != nil {
		jr.logf("error", "Inventaris master tidak bisa dibaca: %v", err)
		return errors.New("inventaris master tidak bisa dibaca; pekerjaan ditolak agar tidak ada database yang dibuang tanpa dicek")
	}
	if cut {
		return errInventoryCut("master")
	}
	names := make([]string, 0, len(res.Databases))
	for _, d := range res.Databases {
		names = append(names, d.Name)
	}
	slices.Sort(names)
	advice := "mulai Resync ulang lagi dari halaman replika"
	if jr.job.Kind != KindResyncReplica {
		// Ledger Task 11: a create or an old master's rebuild is
		// acknowledged again in the dialog of its own "Ulangi".
		advice = "ulangi pekerjaan ini dari halamannya dan akui database itu di dialog Ulangi"
	}
	for _, d := range jr.st.WipeList {
		if !slices.Contains(names, d) && !slices.Contains(jr.st.WipeOnly, d) {
			return fmt.Errorf("database %s hanya ada di replika dan belum diakui akan dibuang; %s", nameText(d), advice)
		}
	}
	jr.st.PeerDatabases = names
	jr.save()
	return nil
}

// relockTarget sends mysql.setReadOnly on to the target and writes the
// agent's warning, when its OK answer has one (P295), to the job log.
func (jr *jobRun) relockTarget(ctx context.Context) error {
	var res proto.ReadOnlyResult
	if err := jr.call(ctx, jr.target(), "mysql.setReadOnly", proto.ReadOnlyParams{On: true}, &res); err != nil {
		return err
	}
	if res.Warning != "" {
		jr.logf("warn", textHeldWarning, AgentQuoteN(jr.serverName(jr.target()), res.Warning, maxLogLine))
	}
	return nil
}
