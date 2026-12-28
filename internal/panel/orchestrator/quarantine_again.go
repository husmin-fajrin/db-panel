package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
)

// A server the panel holds as quarantined that reports itself unlocked
// again (its machine restored from a snapshot taken before the promote) is
// sent the same mysql.quarantine again: the round (quarantineRetryPass)
// looks at its live report, and quarantineAgain decides under the server's
// target lock from a report asked for there. A send that fails leaves the
// quarantine pending, so the pending round's backoff takes it from there.
//
// Flows that change the server's role are not raced: only a rebuild turns a
// quarantined server into something else. While its job (or a promote of
// the topology) is queued, running or waiting nothing is sent, and the job
// passes the server's target lock before its first step (execute), so a
// send decided before the job existed is over by then.

const (
	// againSkipped is how long the next look waits after one that could
	// send nothing: the report could not be read, or a job holds the server.
	againSkipped = 15 * time.Second

	// textReturnedHead is P759; %s is the server.
	textReturnedHead = "Server %s yang sudah dikarantina melapor tidak terkunci lagi (sebagai master, bisa ditulis, " +
		"atau tanpa kunci start). Kemungkinan ia dipulihkan dari salinan atau snapshot lama, atau kuncinya dilepas " +
		"dengan tangan."
	// textReturnedLocked is P760.
	textReturnedLocked = "Karantina sudah terpasang lagi."
	// textReturnedNotLocked is P761.
	textReturnedNotLocked = "Karantina BELUM berhasil dipasang lagi; panel mencobanya lagi berkala, dan menunggu " +
		"selama ada pekerjaan di server itu atau promote yang masih berjalan. Sekarang juga putuskan aplikasi dari " +
		"server itu. Langkah darurat, jalankan di server itu: sudo dbpanel agent set-role quarantined."
	// textReturnedWrites is P762.
	textReturnedWrites = "Tulisan yang sempat masuk ke server itu selama terbuka tidak ada di master baru: periksa " +
		"aplikasi mana yang tersambung ke sana."
	// textReturnedCheck is P763, added only while the panel offers the check.
	textReturnedCheck = "Sesudah itu jalankan \"Periksa data tertinggal\" di halaman server itu."
)

// againState is the schedule of one server's re-sends: the next look is not
// before next; wait grows while re-sends follow each other.
type againState struct {
	next, sent time.Time
	wait       time.Duration
	inflight   bool
}

// returnedMessage words master_returned for serverID.
func (r *Runner) returnedMessage(serverID int64, locked bool) string {
	msg := fmt.Sprintf(textReturnedHead, r.nameOf(serverID))
	if !locked {
		return msg + " " + textReturnedNotLocked + " " + textReturnedWrites
	}
	msg += " " + textReturnedLocked + " " + textReturnedWrites
	if _, err := r.d.Store.GetTopologyByOldMaster(serverID); err == nil {
		msg += " " + textReturnedCheck
	}
	return msg
}

func (r *Runner) tellReturned(serverID int64, locked bool) {
	if a, ok := r.d.Alerts.(interface{ OldMasterReturned(int64, string) }); ok {
		a.OldMasterReturned(serverID, r.returnedMessage(serverID, locked))
	}
}

func (r *Runner) returnedOpen(serverID int64) bool {
	_, err := r.d.Store.GetOpenAlert(monitor.KindMasterReturned, serverID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		r.log.Warn("read open alert", "server_id", serverID, "err", err)
	}
	return err == nil
}

// lookAtQuarantined is the round's look at the live report of a quarantined
// server; pending: its promotion's quarantine is pending, which the pending
// round sends. No live report is no trigger and changes nothing.
func (r *Runner) lookAtQuarantined(serverID int64, pending bool) {
	v, live := r.liveView(serverID)
	if !live {
		return
	}
	broken, locked := monitor.QuarantineReading(v.Snap)
	switch {
	case locked:
		if r.returnedOpen(serverID) {
			r.tellReturned(serverID, true)
		}
	case !broken:
	case pending:
		// Never delivered: not a return. Delivered and broken again: say so.
		if r.returnedOpen(serverID) {
			r.tellReturned(serverID, false)
		}
	case r.claimAgain(serverID):
		r.mu.Lock()
		if r.closed {
			r.mu.Unlock()
			return
		}
		r.wg.Add(1)
		r.mu.Unlock()
		go func() {
			defer r.wg.Done()
			r.releaseAgain(serverID, r.quarantineAgain(serverID))
		}()
	}
}

func (r *Runner) claimAgain(serverID int64) bool {
	r.retryMu.Lock()
	defer r.retryMu.Unlock()
	d := r.again[serverID]
	if d == nil {
		d = &againState{}
		r.again[serverID] = d
	}
	if d.inflight || r.now().Before(d.next) {
		return false
	}
	d.inflight = true
	return true
}

// releaseAgain ends a look; tried: the quarantine was due (sent, or not
// sendable), which counts for the backoff: at once the first time, then
// 60 s doubling to 5 minutes, starting over after a quiet 5 minutes.
func (r *Runner) releaseAgain(serverID int64, tried bool) {
	r.retryMu.Lock()
	defer r.retryMu.Unlock()
	d := r.again[serverID]
	if d == nil {
		return
	}
	d.inflight = false
	now := r.now()
	if !tried {
		d.next = now.Add(againSkipped)
		return
	}
	if now.Sub(d.sent) > 2*quarantineRetryMax {
		d.wait = 0
	}
	d.wait = min(max(2*d.wait, quarantineRetryMin), quarantineRetryMax)
	d.sent, d.next = now, now.Add(d.wait)
}

// roleJobRuns: a job that may change the role of serverID, or a promote of
// topology topoID, is queued, running or waiting. An unreadable store says
// yes.
func (r *Runner) roleJobRuns(serverID, topoID int64) bool {
	j, busy, err := r.d.Store.ActiveJobForServer(serverID)
	if err != nil || (busy && (seedsReplica(j.Kind) || isPromote(j.Kind))) {
		return true
	}
	return r.refusePromoteRunning(topoID, "server ini") != nil
}

// quarantineAgain sends serverID, held as quarantined with no quarantine
// pending, the quarantine again when a report read now shows it does not
// hold. It reports whether that was due.
func (r *Runner) quarantineAgain(serverID int64) bool {
	unlock := r.lockTarget(serverID)
	defer unlock()
	srv, err := r.d.Store.GetServer(serverID)
	if err != nil || srv.Role != store.RoleQuarantined {
		return false
	}
	prom, err := r.d.Store.PromotionByOldMaster(serverID)
	if err != nil || QuarantinePending(prom) || r.d.Health == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(r.base, r.onlineSend)
	defer cancel()
	asked := r.now()
	if err := r.d.Health.CheckNow(ctx, serverID); err != nil {
		r.log.Info("quarantined server not read; nothing sent", "server_id", serverID, "err", logErr(err))
		return false
	}
	v, live := r.liveView(serverID)
	if !live || (!v.ArrivedAt.IsZero() && v.ArrivedAt.Before(asked)) {
		return false
	}
	broken, _ := monitor.QuarantineReading(v.Snap)
	if !broken {
		return false
	}
	if r.roleJobRuns(serverID, prom.TopologyID) {
		// A rebuild opens the server on purpose; a pin that says master is
		// no step of it.
		if v.Snap.PinError == "" && v.Snap.RolePin == store.RoleMaster {
			r.tellReturned(serverID, false)
		}
		return false
	}
	send, ok := r.quarantineSend(serverID, prom)
	if !ok {
		r.tellReturned(serverID, false)
		return true
	}
	r.log.Warn("quarantined server reports itself unlocked; quarantine sent again", "server_id", serverID)
	err = send(ctx)
	if err != nil {
		r.log.Warn("quarantine not put again", "server_id", serverID, "err", logErr(err))
	}
	r.tellReturned(serverID, err == nil)
	return true
}
