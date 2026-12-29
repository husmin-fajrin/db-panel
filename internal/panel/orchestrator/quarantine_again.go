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
// on purpose. The panel only warns (master_returned) and offers "Pasang
// karantina lagi" (RequarantineOldMaster); it never sends the quarantine of a
// returned master by itself (autoRequarantineEnabled).
//
// A quarantine never delivered is another matter: it goes out whenever the
// agent connects, unless root opened the server after the promote finished
// (holdPending), which raises the same alert and button.
//
// The delivery on record is never changed by a refused re-send.
//
// A send holds the server's target lock and reads the store under it. A
// rebuild and a delete pass that lock first (execute, deleteServer), so
// nothing decided before them is still under way.

var (
	// ErrRequarantineBusy refuses the button while a job runs on the server
	// or a promote of its topology is not over.
	ErrRequarantineBusy = errors.New("Karantina belum dipasang: masih ada pekerjaan yang berjalan di server ini atau " +
		"promote di topologinya; tunggu sampai selesai, lalu tekan lagi.") // P799
	// ErrRequarantineNotApplicable refuses the button for any other server.
	ErrRequarantineNotApplicable = errors.New("Karantina tidak bisa dipasang lagi: server ini bukan master lama yang " +
		"karantinanya pernah terpasang, atau tidak ada master lain di topologinya.") // P800
	// ErrNotReleased refuses the acknowledgement of a server whose agent does
	// not report now that root opened it.
	ErrNotReleased = errors.New("Peringatan tidak ditutup: agent server itu sekarang tidak melaporkan bahwa server " +
		"ini terbuka karena dibuka root sesudah promote.") // P810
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
	// textReturnedReleased is P837.
	textReturnedReleased = "Agent server itu mencatat server ini dibuka dengan sengaja oleh root, dengan perintah di " +
		"sana. Pastikan aplikasi hanya menulis ke satu server."
	// textReturnedRestored is P838.
	textReturnedRestored = "Agent server itu kembali tanpa catatan pembukaan dan tidak mengenal promote itu: " +
		"kemungkinan mesinnya dipulihkan dari salinan atau snapshot dari sebelum promote."
	// textReturnedNeverAuto is P839.
	textReturnedNeverAuto = "Panel tidak menguncinya sendiri; Anda yang memutuskan."
	// textReturnedPendingHead is P840; the server, monitor.HeldBecause.
	textReturnedPendingHead = "Server %s, master lama sebuah promote yang belum dikarantina: %s, jadi panel tidak " +
		"mengirim karantina ke sana selama laporan itu."
	// textReturnedOtherRole is P784; the pinned role, the new master.
	textReturnedOtherRole = `Tombol "Pasang karantina lagi" tidak bisa dipakai karena peran yang dipin di server itu %s. ` +
		"Bila server itu harus dikunci, jalankan di server itu: sudo dbpanel agent set-role quarantined, lalu sudo " +
		"dbpanel agent set-source %s."
	// textReturnedKeepDelete is P785, only where the panel would delete the
	// server; the new master.
	textReturnedKeepDelete = "Bila justru server itu yang dipakai aplikasi, jangan kunci; sesudah aplikasi tidak lagi " +
		"menulis ke %s, hapus server itu dari panel."
	// textReturnedKeepReleased is P811.
	textReturnedKeepReleased = "Bila server itu memang sengaja dibuka, jangan kunci; tekan \"Server ini memang dibuka " +
		"dengan sengaja\" di halaman server itu untuk menutup peringatan ini."
	// textReturnedKeepStay is P812.
	textReturnedKeepStay = "Bila justru server itu yang dipakai aplikasi, jangan kunci; biarkan terbuka. Peringatan " +
		"ini tetap terbuka selama server itu terbuka."
	// textReturnedPinsUnreadable is P786.
	textReturnedPinsUnreadable = "Pin peran di server itu tidak bisa dibaca, jadi karantina tidak bisa dikirim ke sana. " +
		"Putuskan aplikasi dari server itu bila aplikasi tidak boleh menulis ke sana."
	// textReturnedNoAuto is P813.
	textReturnedNoAuto = "Panel tidak akan menguncinya sendiri selama peringatan ini terbuka."
	// textReturnedNotAlive is P814.
	textReturnedNotAlive = "Panel tidak menguncinya sendiri karena saat server itu terbaca terbuka, master baru tidak " +
		"terbaca hidup dan bisa ditulis, dan panel tidak akan mencobanya sendiri lagi."
	// textReturnedBusy is P815.
	textReturnedBusy = "Panel tidak menguncinya sendiri karena saat itu masih ada pekerjaan atau promote yang " +
		"berjalan, dan panel tidak akan mencobanya sendiri lagi."
	// textReturnedUnknown is P816.
	textReturnedUnknown = "Panel sudah satu kali mencoba memasang karantina sendiri dan hasilnya tidak diketahui; " +
		"panel tidak akan mencoba lagi."
	// textReturnedAutoFailed is P817; the agent's or the panel's error, the
	// new master.
	textReturnedAutoFailed = "Panel sudah satu kali mencoba memasang karantina sendiri dan gagal: %s. Panel tidak akan " +
		"mencoba lagi. Bila karantina terus ditolak dan server itu harus dikunci, jalankan di sana: sudo dbpanel agent " +
		"set-role quarantined, lalu sudo dbpanel agent set-source %s."
	// textReturnedAgain is P818.
	textReturnedAgain = "Panel sudah satu kali memasang karantina sendiri, tetapi server itu terbaca terbuka lagi; " +
		"panel tidak akan mencoba lagi."
	// textReturnedLocked is P788.
	textReturnedLocked = "Sekarang server itu terbaca baca-saja penuh lagi."
	// textReturnedAuto is P789.
	textReturnedAuto = "Panel sendiri yang memasang karantina lagi, karena agent memastikan server itu kembali ke " +
		"keadaan sebelum promote."
	// textReturnedCheck is P792, only where the panel offers the check.
	textReturnedCheck = `Jalankan "Periksa data tertinggal" di halaman server itu.`
	// textAckReason is P819, the close reason of master_returned.
	textAckReason = "diakui: server itu memang dibuka dengan sengaja"
)

// autoRequarantineEnabled: whether the panel sends the quarantine of a
// returned master by itself. It is off (owner's decision): the panel judges
// when it first sees the return, not when it happened, so it could lock the
// server in use. autoRequarantine and the outcomes below serve only the on
// state.
const autoRequarantineEnabled = false

// PromotionServer.AutoOutcome.
const (
	autoNone    = "none"      // the first open report was no proof
	autoBusy    = "busy"      // a job, a promote or a delete stood in the way
	autoUnseen  = "not_alive" // the new master was not seen alive and writable
	autoTried   = "tried"     // sent; no outcome on record
	autoFailed  = "failed"
	autoApplied = "locked"
)

// againState is what the panel keeps in memory of one returned server.
type againState struct{ inflight bool }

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
	if !live || v.Snap.QuarantineRecords != proto.QuarantineRecordsOK ||
		v.Snap.QuarantinePromotion != monitor.PromotionID(prom) {
		return false
	}
	r.markQuarantine(prom.ID, serverID, false, "", nil, false, true)
	r.log.Info("old master reports its quarantine; recorded as delivered", "server_id", serverID)
	return true
}

// provenBack reports whether the report v proves that the machine went back
// to before prom, so that root opened nothing.
func provenBack(v monitor.View, rec PromotionServer, prom store.Promotion) bool {
	snap := v.Snap
	return rec.State == QuarantineStateDone && rec.Recorded && snap.PinError == "" && snap.RolePin == store.RoleMaster &&
		snap.QuarantineRecords == proto.QuarantineRecordsOK && !monitor.ReleasedSince(snap, v.ReceivedAt, prom) &&
		snap.QuarantinePromotion != monitor.PromotionID(prom)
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

func (r *Runner) returnedAlert(serverID int64) (store.Alert, bool) {
	a, err := r.d.Store.GetOpenAlert(monitor.KindMasterReturned, serverID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		r.log.Warn("read open alert", "server_id", serverID, "kind", monitor.KindMasterReturned, "err", err)
	}
	return a, err == nil
}

// episodeKey names one opening of an alert.
func episodeKey(a store.Alert) string { return fmt.Sprintf("%d.%d", a.ID, a.Episode) }

// releaseKey names the root release a report shows.
func releaseKey(snap *proto.HealthSnapshot) string {
	return fmt.Sprintf("%s@%d", snap.RootRelease, snap.RootReleaseAt)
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

// deleteOffered reports whether the panel would delete the quarantined serverID:
// not its own host, and applications no longer write there (deletableLocked).
func (r *Runner) deleteOffered(serverID int64) bool {
	topo, err := r.d.Store.GetTopologyByOldMaster(serverID)
	if errors.Is(err, store.ErrNotFound) {
		err = nil
	}
	return err == nil && !topo.CutoverPending && (r.d.LocalServerID == 0 || serverID != r.d.LocalServerID)
}

// tellReturned opens or rewrites master_returned for serverID as v, its
// report, reads now. Nothing tells the operator to leave the server open
// ("jangan kunci") before the panel has decided, for this opening of the
// alert, about its own send.
func (r *Runner) tellReturned(serverID int64, prom store.Promotion, v monitor.View, locked bool) {
	alerts, ok := r.d.Alerts.(interface{ OldMasterReturned(int64, string) })
	if !ok {
		return
	}
	var rec PromotionServer
	if p, err := r.d.Store.PromotionByOldMaster(serverID); err == nil {
		rec, _ = OldMasterRecord(p)
	}
	a, open := r.returnedAlert(serverID)
	decided := !autoRequarantineEnabled || (open && rec.AutoEpisode == episodeKey(a))
	pending := rec.State == QuarantineStatePending
	master, address := "master baru", "<host:port master baru>"
	if topo, err := r.d.Store.GetTopology(prom.TopologyID); err == nil && topo.MasterServerID != 0 &&
		topo.MasterServerID != serverID {
		master = r.nameOf(topo.MasterServerID)
		address = net.JoinHostPort(topo.SourceHost, strconv.Itoa(topo.SourcePort))
	}
	snap := v.Snap
	released := monitor.ReleasedSince(snap, v.ReceivedAt, prom)
	head := textReturnedHead
	if pending {
		head = textReturnedPendingHead
	}
	broken, _ := monitor.QuarantineReading(snap)
	first := fmt.Sprintf(head, r.nameOf(serverID))
	if pending {
		first = fmt.Sprintf(head, r.nameOf(serverID), monitor.HeldBecause(snap))
	}
	parts := []string{first, textReturnedWrites}
	// What the panel does by itself, and how to leave the server open.
	rest := func() {
		if !decided {
			return
		}
		outcome := rec.AutoOutcome
		if !autoRequarantineEnabled {
			outcome = ""
		}
		switch outcome {
		case autoBusy:
			parts = append(parts, textReturnedBusy)
		case autoUnseen:
			parts = append(parts, textReturnedNotAlive)
		case autoTried:
			parts = append(parts, textReturnedUnknown)
		case autoFailed:
			parts = append(parts, fmt.Sprintf(textReturnedAutoFailed, rec.AutoError, address))
		case autoApplied:
			parts = append(parts, textReturnedAgain)
		default:
			switch {
			case pending: // the head says when nothing is sent
			case autoRequarantineEnabled:
				parts = append(parts, textReturnedNoAuto)
			default:
				parts = append(parts, textReturnedNeverAuto)
			}
		}
		switch {
		// Held and not open: nothing to leave open or to acknowledge.
		case pending && !broken:
		case released:
			parts = append(parts, textReturnedKeepReleased)
		case r.deleteOffered(serverID):
			parts = append(parts, fmt.Sprintf(textReturnedKeepDelete, master))
		default:
			parts = append(parts, textReturnedKeepStay)
		}
	}
	switch {
	case locked:
		parts = append(parts, textReturnedLocked)
		if autoRequarantineEnabled && decided && rec.AutoOutcome == autoApplied {
			parts = append(parts, textReturnedAuto)
		}
		if _, err := r.d.Store.GetTopologyByOldMaster(serverID); err == nil {
			if state, err := RebuildCopyState(r.d.Store, serverID); err == nil && state != CopyStarted {
				parts = append(parts, textReturnedCheck)
			}
		}
	case snap.PinError != "":
		parts = append(parts, textReturnedPinsUnreadable)
		rest()
	case snap.RolePin == store.RoleReplica || snap.RolePin == store.RoleUnassigned:
		parts = append(parts, fmt.Sprintf(textReturnedOtherRole, snap.RolePin, address))
		rest()
	default:
		switch {
		case released:
			parts = append(parts, textReturnedReleased)
		case provenBack(v, rec, prom):
			parts = append(parts, textReturnedRestored)
		}
		parts = append(parts, textReturnedButton)
		rest()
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
		// An acknowledged release is over once the server reads locked.
		if rec, ok := OldMasterRecord(prom); ok && rec.Acked != "" {
			r.editPromotionServer(prom.ID, serverID, func(old PromotionServer) PromotionServer {
				old.Acked = ""
				return old
			})
		}
		if _, open := r.returnedAlert(serverID); open {
			r.tellReturned(serverID, prom, v, true)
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

// returnedNow reads the store and a fresh report of the quarantined
// serverID whose delivery is on record; false when any of it is missing.
// The caller holds lockTarget(serverID).
func (r *Runner) returnedNow(ctx context.Context, serverID int64) (store.Promotion, PromotionServer, monitor.View, bool) {
	var (
		prom store.Promotion
		rec  PromotionServer
		v    monitor.View
	)
	srv, err := r.d.Store.GetServer(serverID)
	if err != nil || srv.Role != store.RoleQuarantined || r.d.Health == nil {
		return prom, rec, v, false
	}
	if prom, err = r.d.Store.PromotionByOldMaster(serverID); err != nil {
		return prom, rec, v, false
	}
	rec, ok := OldMasterRecord(prom)
	if !ok || rec.State != QuarantineStateDone {
		return prom, rec, v, false
	}
	asked := r.now()
	if err := r.d.Health.CheckNow(ctx, serverID); err != nil {
		r.log.Debug("quarantined server not read", "server_id", serverID, "err", logErr(err))
		return prom, rec, v, false
	}
	v, live := r.liveView(serverID)
	return prom, rec, v, live && (v.ArrivedAt.IsZero() || !v.ArrivedAt.Before(asked))
}

// actOnReturned asks serverID for a report under its target lock, raises the
// alert when it shows the server open and not acknowledged, and at the first
// such report of the alert's opening decides about the panel's own send.
func (r *Runner) actOnReturned(serverID int64) {
	unlock := r.lockTarget(serverID)
	defer unlock()
	ctx, cancel := context.WithTimeout(r.base, r.onlineSend)
	defer cancel()
	prom, rec, v, ok := r.returnedNow(ctx, serverID)
	if !ok {
		return
	}
	if broken, _ := monitor.QuarantineReading(v.Snap); !broken ||
		(rec.Acked != "" && rec.Acked == releaseKey(v.Snap)) {
		return
	}
	// Said first: the alert stands whatever a send does.
	r.tellReturned(serverID, prom, v, false)
	if !autoRequarantineEnabled {
		return
	}
	a, open := r.returnedAlert(serverID)
	if !open || rec.AutoEpisode == episodeKey(a) {
		return
	}
	res, sent := r.autoRequarantine(ctx, serverID, prom, rec, v, episodeKey(a))
	// The report still reads as before the send: a send that applied is
	// worded by the next look, from the next report.
	r.tellReturned(serverID, prom, v, sent && res.Applied)
}

// autoRequarantine is the one place the panel sends a quarantine by itself.
// It decides once for the opening episode of master_returned and puts the
// decision on record before anything is sent, so that neither a later report
// nor a restart sends again. It sends only on proof that the machine went
// back to before the promote (provenBack), while nothing else works on the
// server and the current new master is seen alive and writable. The caller
// holds lockTarget(serverID).
func (r *Runner) autoRequarantine(ctx context.Context, serverID int64, prom store.Promotion, rec PromotionServer,
	v monitor.View, episode string) (proto.QuarantineResult, bool) {
	var res proto.QuarantineResult
	note := func(outcome, why string) bool {
		r.editPromotionServer(prom.ID, serverID, func(old PromotionServer) PromotionServer {
			old.AutoEpisode, old.AutoOutcome, old.AutoError = episode, outcome, why
			return old
		})
		p, err := r.d.Store.PromotionByOldMaster(serverID)
		got, ok := OldMasterRecord(p)
		return err == nil && ok && got.AutoEpisode == episode && got.AutoOutcome == outcome
	}
	switch {
	case !autoRequarantineEnabled || !provenBack(v, rec, prom):
		note(autoNone, "")
	case r.held(serverID, prom.TopologyID, true):
		note(autoBusy, "")
	case !r.newMasterAlive(ctx, serverID, prom):
		note(autoUnseen, "")
	case note(autoTried, ""):
		r.log.Warn("old master went back to before its promote; quarantine sent again", "server_id", serverID)
		res, err := r.requarantine(ctx, serverID, prom, true)
		if err != nil {
			r.log.Warn("quarantine not put again", "server_id", serverID, "err", logErr(err))
			note(autoFailed, truncate(r.agentErrText(err), maxLogLine))
		} else if res.Applied {
			note(autoApplied, "")
		}
		return res, err == nil
	}
	return res, false
}

// newMasterAlive reports whether the current master of prom's topology is
// seen now as a master applications can write to: connected, and saying so
// in a report no older than the rate limit of CheckNow.
func (r *Runner) newMasterAlive(ctx context.Context, serverID int64, prom store.Promotion) bool {
	topo, err := r.d.Store.GetTopology(prom.TopologyID)
	if err != nil || topo.MasterServerID == 0 || topo.MasterServerID == serverID {
		return false
	}
	asked := r.now()
	if err := r.d.Health.CheckNow(ctx, topo.MasterServerID); errors.Is(err, monitor.ErrCheckTooSoon) {
		asked = asked.Add(-checkNowSpacing)
	} else if err != nil {
		return false
	}
	v, live := r.liveView(topo.MasterServerID)
	return live && !v.ArrivedAt.Before(asked) && v.Snap.PinError == "" && v.Snap.RolePin == store.RoleMaster &&
		v.Snap.MySQLOK && !v.Snap.ReadOnly && !v.Snap.SuperReadOnly
}

// checkNowSpacing is how often the Monitor takes a CheckNow of one server.
const checkNowSpacing = 10 * time.Second

// AcknowledgeOpen is the button "Server ini memang dibuka dengan sengaja":
// master_returned ends for the root release the server's agent reports now,
// and returns when that changes. Nothing is sent to the server.
func (r *Runner) AcknowledgeOpen(ctx context.Context, serverID int64) error {
	unlock := r.lockTarget(serverID)
	defer unlock()
	srv, err := r.d.Store.GetServer(serverID)
	if err != nil || srv.Role != store.RoleQuarantined || r.d.Health == nil {
		return ErrNotReleased
	}
	prom, err := r.d.Store.PromotionByOldMaster(serverID)
	if err != nil {
		return ErrNotReleased
	}
	// A fresh report when one comes; else the one the page was built from
	// (CheckNow is rate limited).
	cctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	if err := r.d.Health.CheckNow(cctx, serverID); err != nil {
		r.log.Debug("acknowledged on the report held", "server_id", serverID, "err", logErr(err))
	}
	v, live := r.liveView(serverID)
	if !live {
		return ErrNotReleased
	}
	broken, _ := monitor.QuarantineReading(v.Snap)
	released := monitor.ReleasedSince(v.Snap, v.ReceivedAt, prom)
	if QuarantinePending(prom) {
		released = monitor.HoldsPending(v.Snap, v.ReceivedAt, prom)
	}
	if !broken || !released {
		return ErrNotReleased
	}
	r.editPromotionServer(prom.ID, serverID, func(old PromotionServer) PromotionServer {
		old.Acked = releaseKey(v.Snap)
		return old
	})
	if a, open := r.returnedAlert(serverID); open {
		if err := r.d.Store.CloseAlertWithReason(a.ID, r.now(), textAckReason); err != nil {
			return err
		}
	}
	return nil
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
		proto.QuarantineParams{NewMaster: cred, PromotionID: monitor.PromotionID(prom), Automatic: automatic,
			PromotedAgoSec: int64(r.now().Sub(prom.StartedAt) / time.Second)}, &res))
	if err == nil && res.Recorded {
		r.noteRecorded(prom.ID, serverID)
	}
	if err == nil {
		r.tellGrants(serverID, res.GrantsNote)
	} else {
		r.tellGrantsFailed(serverID, err)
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
	rec, ok := OldMasterRecord(prom)
	if srv.Role != store.RoleQuarantined || !ok {
		return res, ErrRequarantineNotApplicable
	}
	held := false
	if rec.State != QuarantineStateDone {
		// A pending one only while it is held back; else it goes by itself.
		v, ok := r.view(serverID)
		if held = ok && monitor.HoldsPending(v.Snap, v.ReceivedAt, prom); !held {
			return res, ErrRequarantineNotApplicable
		}
	}
	if r.held(serverID, prom.TopologyID, false) {
		return res, ErrRequarantineBusy
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout+cancelTimeout)
	defer cancel()
	if !held {
		return r.requarantine(ctx, serverID, prom, false)
	}
	// Never delivered: sent and recorded as the pending quarantine is.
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
	return r.sendQuarantine(ctx, prom.ID, serverID, topo.MasterServerID, topo.SourceHost, topo.SourcePort,
		topo.ReplUser, password, true)
}

// quarantineExit is how a held server is locked: the button where it is shown and
// accepted (agent connected, pins readable, role neither replica nor
// unassigned), else root's commands there.
func (r *Runner) quarantineExit(serverID int64, prom store.Promotion, snap *proto.HealthSnapshot) string {
	if r.d.Hub.IsOnline(serverID) && snap.PinError == "" && snap.RolePin != store.RoleReplica &&
		snap.RolePin != store.RoleUnassigned {
		return `tekan "Pasang karantina lagi" di halaman server itu`
	}
	address := "<host:port master baru>"
	if topo, err := r.d.Store.GetTopology(prom.TopologyID); err == nil && topo.MasterServerID != 0 &&
		topo.MasterServerID != serverID {
		address = net.JoinHostPort(topo.SourceHost, strconv.Itoa(topo.SourcePort))
	}
	// P855.
	return fmt.Sprintf("jalankan di server itu: sudo dbpanel agent set-role quarantined, lalu sudo dbpanel agent "+
		"set-source %s", address)
}
