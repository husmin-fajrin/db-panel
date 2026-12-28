package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// A server the panel holds as quarantined can report itself open again: its
// machine restored from a copy taken before the promote, or root opening it
// on purpose. The panel always says so (master_returned) and offers "Pasang
// karantina lagi" (RequarantineOldMaster). It sends the quarantine by itself
// only on proof of the first cause (provenBack): the delivery was recorded
// by the agent, and the agent now reports it records, knows neither a root
// release nor that promotion, and is pinned master. Everything else, and
// every doubt, is the alert and the button.
//
// The delivery on record is never changed here: a refused re-send does not
// make a delivered quarantine pending.
//
// A send holds the server's target lock and reads the store and a fresh
// report under it. A rebuild and a delete pass that lock first (execute,
// deleteServer), so nothing decided before them is still under way.

var (
	// ErrRequarantineBusy refuses the button while a job runs on the server
	// or a promote of its topology is not over.
	ErrRequarantineBusy = errors.New("Karantina belum dipasang: masih ada pekerjaan yang berjalan di server ini atau " +
		"promote di topologinya; tunggu sampai selesai, lalu tekan lagi.") // P799
	// ErrRequarantineNotApplicable refuses the button for any other server.
	ErrRequarantineNotApplicable = errors.New("Karantina tidak bisa dipasang lagi: server ini bukan master lama yang " +
		"karantinanya pernah terpasang, atau tidak ada master lain di topologinya.") // P800
)

// The parts of master_returned. %s as noted.
const (
	// textReturnedHead is P780; the server.
	textReturnedHead = "Server %s, master lama yang menurut panel sudah dikarantina, sempat melapor sebagai master " +
		"atau tidak baca-saja penuh. Sebabnya bisa dua: ia dipulihkan dari salinan atau snapshot lama, atau sengaja " +
		"dibuka di server itu."
	// textReturnedWrites is P781.
	textReturnedWrites = "Tulisan yang masuk ke server itu selama terbuka tidak ada di master baru: periksa aplikasi " +
		"mana yang tersambung ke sana."
	// textReturnedButton is P782.
	textReturnedButton = `Bila server itu tidak boleh ditulis aplikasi, tekan "Pasang karantina lagi" di halaman server ` +
		"itu (tombol itu ada selama agent-nya tersambung dan melapor)."
	// textReturnedReleased is P783.
	textReturnedReleased = "Agent server itu mencatat root membukanya dengan perintah di sana, jadi panel tidak " +
		"menguncinya sendiri. Pastikan aplikasi hanya menulis ke satu server."
	// textReturnedOtherRole is P784; the pinned role, the new master.
	textReturnedOtherRole = `Tombol "Pasang karantina lagi" tidak bisa dipakai karena peran yang dipin di server itu %s. ` +
		"Bila server itu harus dikunci, jalankan di server itu: sudo dbpanel agent set-role quarantined, lalu sudo " +
		"dbpanel agent set-source %s."
	// textReturnedKeepOpen is P785; the new master.
	textReturnedKeepOpen = "Bila justru server itu yang dipakai aplikasi, jangan kunci; sesudah aplikasi tidak lagi " +
		"menulis ke %s, hapus server itu dari panel."
	// textReturnedPinsUnreadable is P786.
	textReturnedPinsUnreadable = "Pin peran di server itu tidak bisa dibaca, jadi karantina tidak bisa dikirim ke sana. " +
		"Putuskan aplikasi dari server itu bila aplikasi tidak boleh menulis ke sana."
	// textReturnedAutoFailed is P787; the agent's or the panel's error, the
	// new master.
	textReturnedAutoFailed = "Panel sudah mencoba memasang karantina lagi sendiri tetapi belum berhasil, dan mencobanya " +
		"lagi berkala: %s. Bila karantina terus ditolak dan server itu harus dikunci, jalankan di sana: sudo dbpanel " +
		"agent set-role quarantined, lalu sudo dbpanel agent set-source %s."
	// textReturnedLocked is P788.
	textReturnedLocked = "Sekarang server itu terbaca baca-saja penuh lagi."
	// textReturnedAuto is P789.
	textReturnedAuto = "Panel sendiri yang memasang karantina lagi, karena agent memastikan server itu kembali ke " +
		"keadaan sebelum promote."
	// textReturnedCheck is P792, only where the panel offers the check.
	textReturnedCheck = `Jalankan "Periksa data tertinggal" di halaman server itu.`
)

// againState is what the panel keeps of one returned server: the next
// automatic send is not before next; wait grows while sends follow each
// other. locked: a send of the panel's own succeeded (auto) since the last
// return. It is kept in memory: after a restart the panel says less.
type againState struct {
	next, sent time.Time
	wait       time.Duration
	inflight   bool
	auto       bool
	failed     string // why the last automatic send failed
}

// promotionID names prom to the agent. Its start time keeps an id of
// another panel database from being taken for this one.
func promotionID(prom store.Promotion) string {
	return fmt.Sprintf("%d-%d", prom.ID, prom.StartedAt.UnixMilli())
}

// noteRecorded records that the agent has the old master's quarantine of
// promID on record.
func (r *Runner) noteRecorded(promID, serverID int64) {
	r.editPromotionServer(promID, serverID, func(old PromotionServer) PromotionServer {
		old.Recorded = true
		return old
	})
}

// learnDelivery marks a pending quarantine delivered when the server's live
// report names its promotion, and reports whether it did.
func (r *Runner) learnDelivery(serverID int64, prom store.Promotion) bool {
	v, live := r.liveView(serverID)
	if !live || v.Snap.QuarantineRecords != proto.QuarantineRecordsOK || v.Snap.QuarantinePromotion != promotionID(prom) {
		return false
	}
	r.markQuarantine(prom.ID, serverID, false, "", nil, false, true)
	r.log.Info("old master reports its quarantine; recorded as delivered", "server_id", serverID)
	return true
}

// provenBack reports whether snap proves that the machine went back to
// before the promote, so that root opened nothing.
func provenBack(snap *proto.HealthSnapshot, rec PromotionServer, id string) bool {
	return rec.State == QuarantineStateDone && rec.Recorded && snap.PinError == "" && snap.RolePin == store.RoleMaster &&
		snap.QuarantineRecords == proto.QuarantineRecordsOK && snap.RootRelease == "" && snap.QuarantinePromotion != id
}

// rebuildLoads: a rebuild or resync of serverID is queued or running, which
// opens MySQL on purpose.
func (r *Runner) rebuildLoads(serverID int64) bool {
	j, busy, err := r.d.Store.ActiveJobForServer(serverID)
	return err == nil && busy && seedsReplica(j.Kind) && j.Status != store.JobWaiting
}

// held reports why nothing may be sent to serverID now: it is being
// deleted, a promote of topology topoID is not over, or a job of it is
// queued or running; waiting too for the panel's own send (waitingHolds).
// An unreadable store says yes.
func (r *Runner) held(serverID, topoID int64, waitingHolds bool) bool {
	r.retryMu.Lock()
	gone := r.deleting[serverID]
	r.retryMu.Unlock()
	j, busy, err := r.d.Store.ActiveJobForServer(serverID)
	if gone || err != nil || (busy && (waitingHolds || j.Status != store.JobWaiting)) {
		return true
	}
	return r.refusePromoteRunning(topoID, "server ini") != nil
}

// markDeleting marks serverID as being deleted; the returned call takes the
// mark back.
func (r *Runner) markDeleting(serverID int64) (unmark func()) {
	r.retryMu.Lock()
	r.deleting[serverID] = true
	r.retryMu.Unlock()
	return func() {
		r.retryMu.Lock()
		defer r.retryMu.Unlock()
		delete(r.deleting, serverID)
	}
}

func (r *Runner) returnedOpen(serverID int64) bool {
	_, err := r.d.Store.GetOpenAlert(monitor.KindMasterReturned, serverID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		r.log.Warn("read open alert", "server_id", serverID, "kind", monitor.KindMasterReturned, "err", err)
	}
	return err == nil
}

// againOf is the state of serverID, made when missing. The caller holds
// retryMu.
func (r *Runner) againOf(serverID int64) *againState {
	d := r.again[serverID]
	if d == nil {
		d = &againState{}
		r.again[serverID] = d
	}
	return d
}

// tellReturned opens or rewrites master_returned for serverID as snap, its
// report, reads now.
func (r *Runner) tellReturned(serverID int64, prom store.Promotion, snap *proto.HealthSnapshot, locked bool) {
	alerts, ok := r.d.Alerts.(interface{ OldMasterReturned(int64, string) })
	if !ok {
		return
	}
	r.retryMu.Lock()
	d := *r.againOf(serverID)
	r.retryMu.Unlock()
	master, address := "master baru", "<host:port master baru>"
	if topo, err := r.d.Store.GetTopology(prom.TopologyID); err == nil && topo.MasterServerID != 0 &&
		topo.MasterServerID != serverID {
		master = r.nameOf(topo.MasterServerID)
		address = net.JoinHostPort(topo.SourceHost, strconv.Itoa(topo.SourcePort))
	}
	parts := []string{fmt.Sprintf(textReturnedHead, r.nameOf(serverID)), textReturnedWrites}
	switch {
	case locked:
		parts = append(parts, textReturnedLocked)
		if d.auto {
			parts = append(parts, textReturnedAuto)
		}
		if _, err := r.d.Store.GetTopologyByOldMaster(serverID); err == nil {
			if state, err := RebuildCopyState(r.d.Store, serverID); err == nil && state != CopyStarted {
				parts = append(parts, textReturnedCheck)
			}
		}
	case snap.PinError != "":
		parts = append(parts, textReturnedPinsUnreadable, fmt.Sprintf(textReturnedKeepOpen, master))
	case snap.RolePin == store.RoleReplica || snap.RolePin == store.RoleUnassigned:
		parts = append(parts, fmt.Sprintf(textReturnedOtherRole, snap.RolePin, address),
			fmt.Sprintf(textReturnedKeepOpen, master))
	default:
		if snap.RootRelease != "" {
			parts = append(parts, textReturnedReleased)
		}
		parts = append(parts, textReturnedButton)
		if d.failed != "" && snap.RootRelease == "" {
			parts = append(parts, fmt.Sprintf(textReturnedAutoFailed, d.failed, address))
		}
		parts = append(parts, fmt.Sprintf(textReturnedKeepOpen, master))
	}
	alerts.OldMasterReturned(serverID, strings.Join(parts, " "))
}

// lookAtQuarantined is the round's look at a server whose quarantine is on
// record as delivered. The last report only says whether to look closer:
// what is said and sent is decided in actOnReturned from a fresh one.
func (r *Runner) lookAtQuarantined(serverID int64, prom store.Promotion) {
	v, live := r.liveView(serverID)
	if !live {
		return
	}
	broken, locked := monitor.QuarantineReading(v.Snap)
	if locked {
		if r.returnedOpen(serverID) {
			r.tellReturned(serverID, prom, v.Snap, true)
		}
		return
	}
	if !broken || (v.Snap.PinError == "" && v.Snap.RolePin == store.RoleQuarantined && r.rebuildLoads(serverID)) {
		return
	}
	r.retryMu.Lock()
	d := r.againOf(serverID)
	claimed := !d.inflight
	d.inflight = true
	r.retryMu.Unlock()
	if !claimed {
		return
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.wg.Add(1)
	r.mu.Unlock()
	go func() {
		defer r.wg.Done()
		r.actOnReturned(serverID)
		r.retryMu.Lock()
		defer r.retryMu.Unlock()
		r.againOf(serverID).inflight = false
	}()
}

// actOnReturned asks serverID for a report under its target lock, raises the
// alert when it shows the server open, and sends the quarantine when it is
// proof and its pause is over: at once the first time, then 60 s doubling to
// 5 minutes, starting over after a quiet 10 minutes.
func (r *Runner) actOnReturned(serverID int64) {
	unlock := r.lockTarget(serverID)
	defer unlock()
	srv, err := r.d.Store.GetServer(serverID)
	if err != nil || srv.Role != store.RoleQuarantined || r.d.Health == nil {
		return
	}
	prom, err := r.d.Store.PromotionByOldMaster(serverID)
	if err != nil {
		return
	}
	rec, ok := OldMasterRecord(prom)
	if !ok || rec.State != QuarantineStateDone {
		return
	}
	ctx, cancel := context.WithTimeout(r.base, r.onlineSend)
	defer cancel()
	asked := r.now()
	if err := r.d.Health.CheckNow(ctx, serverID); err != nil {
		r.log.Debug("quarantined server not read", "server_id", serverID, "err", logErr(err))
		return
	}
	v, live := r.liveView(serverID)
	if !live || (!v.ArrivedAt.IsZero() && v.ArrivedAt.Before(asked)) {
		return
	}
	if broken, _ := monitor.QuarantineReading(v.Snap); !broken {
		return
	}
	// Said first: the alert stands whatever a send does.
	r.retryMu.Lock()
	d := r.againOf(serverID)
	d.auto = false
	due := !r.now().Before(d.next)
	r.retryMu.Unlock()
	r.tellReturned(serverID, prom, v.Snap, false)
	if !due || !provenBack(v.Snap, rec, promotionID(prom)) || r.held(serverID, prom.TopologyID, true) {
		return
	}
	r.log.Warn("old master went back to before its promote; quarantine sent again", "server_id", serverID)
	res, err := r.requarantine(ctx, serverID, prom, true)
	failed := ""
	if err != nil {
		failed = truncate(r.agentErrText(err), maxLogLine)
		r.log.Warn("quarantine not put again", "server_id", serverID, "err", logErr(err))
	}
	now := r.now()
	r.retryMu.Lock()
	if now.Sub(d.sent) > 2*quarantineRetryMax {
		d.wait = 0
	}
	d.wait = min(max(2*d.wait, quarantineRetryMin), quarantineRetryMax)
	d.sent, d.next, d.failed, d.auto = now, now.Add(d.wait), failed, err == nil
	r.retryMu.Unlock()
	// The report still reads as before the send: a send that applied is
	// worded by the next look, from the next report.
	if err == nil && res.Applied {
		r.tellReturned(serverID, prom, v.Snap, true)
	} else if err != nil {
		r.tellReturned(serverID, prom, v.Snap, false)
	}
}

// requarantine sends serverID the quarantine of prom again, under its
// topology's current master. Callers hold lockTarget(serverID). Nothing of
// the delivery on record changes but Recorded, which only rises.
func (r *Runner) requarantine(ctx context.Context, serverID int64, prom store.Promotion, automatic bool) (proto.QuarantineResult, error) {
	var res proto.QuarantineResult
	topo, err := r.d.Store.GetTopology(prom.TopologyID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && (topo.MasterServerID == 0 || topo.MasterServerID == serverID)) {
		return res, ErrRequarantineNotApplicable
	}
	if err != nil {
		return res, err
	}
	password, err := r.replPassword(topo)
	if err != nil {
		return res, err
	}
	cred, err := r.peerCred(ctx, serverID, topo.MasterServerID, topo.SourceHost, topo.SourcePort, topo.ReplUser, password)
	if err != nil {
		return res, err
	}
	cctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	err = r.promoteCmdErr(serverID, r.d.Hub.Call(cctx, serverID, "mysql.quarantine",
		proto.QuarantineParams{NewMaster: cred, PromotionID: promotionID(prom), Automatic: automatic}, &res))
	if err == nil && res.Recorded {
		r.noteRecorded(prom.ID, serverID)
	}
	return res, err
}

// RequarantineOldMaster is the button "Pasang karantina lagi": it sends the
// quarantine of serverID's promotion again, whatever the agent has on
// record. The agent still checks the new master as for any quarantine.
func (r *Runner) RequarantineOldMaster(ctx context.Context, serverID int64) (proto.QuarantineResult, error) {
	var res proto.QuarantineResult
	unlock := r.lockTarget(serverID)
	defer unlock()
	srv, err := r.d.Store.GetServer(serverID)
	if err != nil {
		return res, err
	}
	prom, err := r.d.Store.PromotionByOldMaster(serverID)
	if errors.Is(err, store.ErrNotFound) {
		return res, ErrRequarantineNotApplicable
	}
	if err != nil {
		return res, err
	}
	if rec, ok := OldMasterRecord(prom); srv.Role != store.RoleQuarantined || !ok || rec.State != QuarantineStateDone {
		return res, ErrRequarantineNotApplicable
	}
	if r.held(serverID, prom.TopologyID, false) {
		return res, ErrRequarantineBusy
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout+cancelTimeout)
	defer cancel()
	return r.requarantine(ctx, serverID, prom, false)
}
