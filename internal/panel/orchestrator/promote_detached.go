package orchestrator

// A promote whose mysql.promote was sent, never proven over, and whose
// candidate was then detached: its job is superseded, so no Ulangi can
// finish it, and the promotion keeps refusing later promotes. The panel
// settles it only from the candidate's own proof, the reading Ulangi uses
// (promoteSentRead).

import (
	"context"
	"errors"
	"fmt"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const (
	// textPromoteCandidateDetached is P683 (%[1]s: the candidate).
	textPromoteCandidateDetached = "Promote sebelumnya ke server %[1]s sudah dikirim tetapi belum terbukti selesai, " +
		"lalu server %[1]s dilepas dari topologi ini, sehingga promote itu tidak bisa diulang. Server %[1]s mungkin sudah " +
		"menjadi master yang bisa ditulisi. Promote baru di topologi ini ditolak sampai panel membaca dari agent server " +
		"%[1]s bahwa promote itu sudah selesai di sana: MySQL-nya baca-saja, tidak ada promote yang masih berjalan, dan " +
		"perannya bukan master. Nyalakan server %[1]s beserta MySQL dan agent-nya; panel memeriksanya sendiri saat " +
		"laporan server itu masuk, juga saat promote baru diminta. Bila server itu terbaca bisa ditulisi atau berperan " +
		"master, dan tulisan yang hanya ada di sana memang tidak akan dipakai, karantina di server itu: sudo dbpanel " +
		"agent set-role quarantined. Bila server itu tidak akan kembali, panel tidak punya tombol untuk menuntaskan " +
		"promote itu; hubungi pengembang dbpanel."
	// textPromoteCandidateDeleted is P684 (the job): P683 once the
	// candidate's server was deleted from the panel.
	textPromoteCandidateDeleted = "Promote sebelumnya di topologi ini sudah dikirim ke kandidat tetapi belum " +
		"terbukti selesai (pekerjaan %s), dan server kandidat itu sudah dihapus dari panel. Server itu mungkin sudah " +
		"menjadi master yang bisa ditulisi, dan panel tidak bisa membacanya lagi. Promote baru di topologi ini tetap " +
		"ditolak; panel tidak punya tombol untuk menuntaskan promote seperti itu. Hubungi pengembang dbpanel."
	// textDetachedSettled is P685 (%[1]s: the candidate, %[2]s: the
	// master): the job's error once the detached candidate proved it over.
	textDetachedSettled = "Kandidat %[1]s sudah dilepas dari topologi ini. MySQL-nya kini baca-saja dan tidak ada " +
		"promote yang masih berjalan di sana, jadi promote itu selesai tanpa mengganti master. Pekerjaan ini digagalkan. " +
		"Master yang terdaftar tetap %[2]s; promote baru dimulai dari halaman master itu, dengan pemeriksaan yang biasa."
	// textDetachedSettledHeld is P686: P685 for a candidate that reports a
	// promote record or a hold.
	textDetachedSettledHeld = "Kandidat %[1]s sudah dilepas dari topologi ini. MySQL-nya kini baca-saja dan tidak " +
		"ada promote yang masih berjalan di sana, tetapi agent-nya melaporkan server itu ditahan atau menyimpan catatan " +
		"promote, jadi ia mungkin memuat tulisan sendiri. Pekerjaan ini digagalkan. Master yang terdaftar tetap %[2]s. " +
		"Tulisan yang hanya ada di %[1]s tidak ikut ke master baru pada promote berikutnya."
	// textDetachedSettledQuarantined is P687: P686 for a candidate pinned
	// quarantined.
	textDetachedSettledQuarantined = "Kandidat %[1]s sudah dilepas dari topologi ini. MySQL-nya kini baca-saja dan " +
		"tidak ada promote yang masih berjalan di sana, dan server itu dipin karantina di servernya, jadi ia mungkin " +
		"memuat tulisan sendiri. Pekerjaan ini digagalkan. Master yang terdaftar tetap %[2]s. Tulisan yang hanya ada di " +
		"%[1]s tidak ikut ke master baru pada promote berikutnya."
	// textDetachedSettledLocked is P688 (the master): added to P685 to
	// P687 for a planned promote whose lock may stand.
	textDetachedSettledLocked = "Bila master %s masih terkunci, muat ulang halaman pekerjaan ini: langkah untuk " +
		"membukanya ada di sana."
)

// detachedPromote is the unproven promote a topology is left with after
// its candidate was detached.
type detachedPromote struct {
	job store.Job
	st  jobState
	// deleted: the candidate's server is gone from the panel.
	deleted bool
}

// readDetachedPromote is topo's latest promotion when it is unfinished,
// its job ended with mysql.promote sent and not past the point of no
// return, and its candidate is no longer a replica of topo. It reads only
// the store.
func (r *Runner) readDetachedPromote(topo store.Topology) (d detachedPromote, ok bool, err error) {
	prom, err := r.d.Store.LatestPromotion(topo.ID)
	if errors.Is(err, store.ErrNotFound) {
		return d, false, nil
	}
	if err != nil || prom.JobID == "" || (prom.Status != promotionRunning && prom.Status != promotionPartial) {
		return d, false, err
	}
	j, _, err := r.d.Store.GetJob(prom.JobID)
	if errors.Is(err, store.ErrNotFound) {
		return d, false, nil
	}
	if err != nil {
		return d, false, err
	}
	if !isPromote(j.Kind) || (j.Status != store.JobFailed && j.Status != store.JobPartial) {
		return d, false, nil
	}
	st, sent := sentNotPast(j)
	master := st.MasterServerID
	if master == 0 {
		master = j.ServerID
	}
	if !sent || st.PromotionID != prom.ID || topo.MasterServerID != master {
		return d, false, nil
	}
	rep, err := r.d.Store.GetReplicaByServer(st.CandidateServerID)
	if err == nil && rep.TopologyID == topo.ID {
		return d, false, nil
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return d, false, err
	}
	d = detachedPromote{job: j, st: st}
	if _, err := r.d.Store.GetServer(st.CandidateServerID); errors.Is(err, store.ErrNotFound) {
		d.deleted = true
	} else if err != nil {
		return d, false, err
	}
	return d, true, nil
}

func (r *Runner) detachedText(d detachedPromote) string {
	if d.deleted {
		return fmt.Sprintf(textPromoteCandidateDeleted, d.job.ID)
	}
	return fmt.Sprintf(textPromoteCandidateDetached, r.nameOf(d.st.CandidateServerID))
}

// DetachedPromoteText is P683 (or P684) when jobID is a sent, unproven
// promote whose candidate was detached; "" otherwise, or when it cannot
// be read.
func (r *Runner) DetachedPromoteText(jobID string) string {
	j, _, err := r.d.Store.GetJob(jobID)
	if err != nil || !isPromote(j.Kind) {
		return ""
	}
	topo, err := r.d.Store.GetTopology(j.TopologyID)
	if err != nil {
		return ""
	}
	d, ok, err := r.readDetachedPromote(topo)
	if err != nil {
		r.log.Warn("detached promote not read", "job", jobID, "err", err)
	}
	if !ok || d.job.ID != jobID {
		return ""
	}
	return r.detachedText(d)
}

// SettleDetachedPromote fails the detached, unproven promote of masterID's
// topology when its candidate proves it over now: Ulangi's own reading
// answers sentOver, and the candidate's live report pins it a role other
// than master. Anything unread, missing or ambiguous changes nothing.
// Nothing is sent but the reads: a planned promote's lock of the master
// stays, with the exits of a job that was not sent.
func (r *Runner) SettleDetachedPromote(ctx context.Context, masterID int64) {
	read := func() (detachedPromote, bool) {
		topo, err := r.d.Store.GetTopologyByMaster(masterID)
		if err != nil {
			return detachedPromote{}, false
		}
		d, ok, err := r.readDetachedPromote(topo)
		if err != nil {
			r.log.Warn("detached promote not read", "master", masterID, "err", err)
		}
		return d, ok && !d.deleted
	}
	d, ok := read()
	if !ok {
		return
	}
	// One read of the job at a time, as Ulangi's.
	release, err := r.flight("retry:" + d.job.ID)
	if err != nil {
		return
	}
	defer release()
	rd := r.promoteSentRead(ctx, d.job, d.st)
	cand := d.st.CandidateServerID
	v, live := r.liveView(cand)
	if rd.verdict != sentOver || !live || v.Snap == nil || v.Snap.PinError != "" || v.Snap.RolePin == "" ||
		v.Snap.RolePin == store.RoleMaster {
		return
	}

	r.startMu.Lock()
	defer r.startMu.Unlock()
	now, ok := read()
	if !ok || now.job.ID != d.job.ID || now.job.ParamsJSON != d.job.ParamsJSON || now.job.Status != d.job.Status ||
		now.job.CurrentStep != d.job.CurrentStep {
		return
	}
	text, result := textDetachedSettled, "kandidat baca-saja, tanpa promote yang berjalan"
	switch rd.reported {
	case reportQuarantined:
		text, result = textDetachedSettledQuarantined, "kandidat dipin karantina"
	case reportHeld:
		text, result = textDetachedSettledHeld, "kandidat ditahan atau menyimpan catatan promote"
	}
	candName, masterName := r.nameOf(cand), r.nameOf(masterID)
	text = fmt.Sprintf(text, candName, masterName)
	if d.job.Kind == KindPromotePlanned && d.st.LockTried {
		text += " " + fmt.Sprintf(textDetachedSettledLocked, masterName)
	}
	if _, _, err := r.storeSentFailed(d.job, d.st, text, "warn"); err != nil {
		r.log.Warn("detached promote not settled", "job", d.job.ID, "err", logErr(err))
		return
	}
	r.auditAccount("promote_settled_detached", cand, map[string]any{"replica": candName, "master": masterName,
		"result": result}, "ok", actor{JobID: d.job.ID})
}

// settleDetachedOnHealth starts SettleDetachedPromote, on a goroutine of
// its own, when serverID's report h could prove over the detached promote
// it is the candidate of.
func (r *Runner) settleDetachedOnHealth(serverID int64, h proto.HealthSnapshot) {
	if !h.ReadOnly || !h.SuperReadOnly || h.RolePin == "" || h.RolePin == store.RoleMaster {
		return
	}
	topos, err := r.d.Store.ListTopologies()
	if err != nil {
		r.log.Warn("detached promotes not read", "err", err)
		return
	}
	for _, topo := range topos {
		prom, err := r.d.Store.LatestPromotion(topo.ID)
		if err != nil || prom.NewMasterServerID != serverID {
			continue
		}
		if _, ok, err := r.readDetachedPromote(topo); err != nil || !ok {
			continue
		}
		r.startSettle(topo.MasterServerID)
	}
}

// startSettle runs SettleDetachedPromote for masterID unless one a report
// started is running.
func (r *Runner) startSettle(masterID int64) {
	r.debtMu.Lock()
	defer r.debtMu.Unlock()
	if r.settleBusy[masterID] {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	if r.settleBusy == nil {
		r.settleBusy = map[int64]bool{}
	}
	r.settleBusy[masterID] = true
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		r.SettleDetachedPromote(r.base, masterID)
		r.debtMu.Lock()
		defer r.debtMu.Unlock()
		delete(r.settleBusy, masterID)
	}()
}
