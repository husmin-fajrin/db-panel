package orchestrator

// A promote whose mysql.promote was sent, never proven over, and whose
// candidate was then detached: its job is superseded, so no Ulangi can
// finish it, and the promotion keeps refusing later promotes. The panel
// settles it only from the candidate's own proof, the reading Ulangi uses
// (promoteSentRead).

import (
	"context"
	"encoding/json"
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
		"agent set-role quarantined. Jangan hapus server %[1]s dari panel selama promote itu belum tuntas: sesudah " +
		"dihapus, panel tidak bisa menuntaskannya lagi dan topologi ini tidak bisa promote lagi. Bila server itu tidak " +
		"akan pernah kembali, topologi ini tidak bisa promote lagi dari panel."
	// textPromoteCandidateDeleted is P684 (the job): P683 once the
	// candidate's server was deleted from the panel.
	textPromoteCandidateDeleted = "Promote sebelumnya di topologi ini sudah dikirim ke kandidat tetapi belum " +
		"terbukti selesai (pekerjaan %s), dan server kandidat itu sudah dihapus dari panel. Server itu mungkin sudah " +
		"menjadi master yang bisa ditulisi, dan panel tidak bisa membacanya lagi. Topologi ini tidak bisa promote lagi " +
		"dari panel."
	// textDetachedExit is P725: added to P683 and P684, the exit the guide
	// gives.
	textDetachedExit = "Sebelum menjalankan atau membongkar apa pun, baca Panduan, paragraf \"Batas yang sudah " +
		"diketahui\", dan pastikan dulu apa yang sedang dilakukan server kandidat itu. Bila server itu bisa ditulisi atau " +
		"aplikasi menulis ke sana: berhenti dan hubungi pengembang dbpanel. Membongkar topologi ini lalu menyalin ulang " +
		"hanya boleh sesudah pemeriksaan di paragraf itu lolos, misalnya karena server itu sudah mati untuk selamanya dan " +
		"aplikasi tidak pernah menulis ke sana."
	// textDetachedExitPanelHost is P726 (%s: the master): in place of P725
	// when the master is the panel's own host, whose server cannot be
	// deleted (ErrLocalServer).
	textDetachedExitPanelHost = "Membongkar topologi lalu menyalin ulang, seperti di Panduan, tidak bisa dilakukan di " +
		"sini: master topologi ini, %s, adalah server tempat panel berjalan, yang tidak bisa dihapus dari panel. Pastikan " +
		"dulu apa yang sedang dilakukan server kandidat itu (Panduan, paragraf \"Batas yang sudah diketahui\"), lalu " +
		"hubungi pengembang dbpanel."
	// textDetachedSettled is P685 (%[1]s: the candidate, %[2]s: the
	// master): the job's error once the detached candidate proved it over.
	textDetachedSettled = "Kandidat %[1]s sudah dilepas dari topologi ini. Saat promote itu ditutup, MySQL-nya terbaca " +
		"baca-saja, tidak ada promote yang masih berjalan di sana, dan agent-nya tidak melaporkan server itu ditahan, menyimpan catatan " +
		"promote, atau dipin karantina. Transaksi di server itu tidak dibandingkan. Pekerjaan ini digagalkan. Master " +
		"yang terdaftar tetap %[2]s; promote baru dimulai dari halaman master itu, dengan pemeriksaan yang biasa."
	// textDetachedSettledHeld is P686: P685 for a candidate that reports a
	// promote record or a hold.
	textDetachedSettledHeld = "Kandidat %[1]s sudah dilepas dari topologi ini. Saat promote itu ditutup, MySQL-nya terbaca " +
		"baca-saja dan tidak ada promote yang masih berjalan di sana, tetapi agent-nya melaporkan server itu ditahan atau menyimpan catatan " +
		"promote, jadi ia mungkin memuat tulisan sendiri. Pekerjaan ini digagalkan. Master yang terdaftar tetap %[2]s. " +
		"Tulisan yang hanya ada di %[1]s tidak ikut ke master baru pada promote berikutnya."
	// textDetachedSettledQuarantined is P687: P686 for a candidate pinned
	// quarantined.
	textDetachedSettledQuarantined = "Kandidat %[1]s sudah dilepas dari topologi ini. Saat promote itu ditutup, MySQL-nya " +
		"terbaca baca-saja dan tidak ada promote yang masih berjalan di sana, dan server itu dipin karantina di servernya, jadi ia mungkin " +
		"memuat tulisan sendiri. Pekerjaan ini digagalkan. Master yang terdaftar tetap %[2]s. Tulisan yang hanya ada di " +
		"%[1]s tidak ikut ke master baru pada promote berikutnya."
	// textDetachedSettledLocked is P688 (the master): added to P685 to
	// P687 for a planned promote whose lock may stand.
	textDetachedSettledLocked = "Bila master %s masih terkunci, muat ulang halaman pekerjaan ini: langkah untuk " +
		"membukanya ada di sana."
	// textDetachedPlannedLocked is P690 (the old master): added to P683 and
	// P684 for a planned promote whose lock may stand.
	textDetachedPlannedLocked = "Promote itu promote terencana: master %s dikunci untuknya, dan selama masih terkunci " +
		"aplikasi tidak bisa menulis. " + textRootUnlockIf
	// textDetachedUnread is P691: the state of an earlier promote cannot be
	// read from the store.
	textDetachedUnread = "Keadaan promote sebelumnya tidak bisa dibaca dari penyimpanan panel sekarang, jadi belum " +
		"diketahui apa yang bisa dilakukan. Muat ulang halaman ini sebentar lagi; jangan mulai pekerjaan baru atau " +
		"membuka master berdasarkan halaman ini."
	// textDetachedRootUnlock is P695 (%[1]s: the candidate, %[2]s: the
	// master): the job page's words when the panel cannot open the master of
	// a detached candidate.
	textDetachedRootUnlock = "Kandidat %[1]s sudah dilepas dari topologi ini, dan kunci master %[2]s tidak bisa dibuka " +
		"dari panel sekarang: %[1]s memegang transaksi yang tidak ada di %[2]s, tidak baca-saja, atau salah satu server " +
		"tidak bisa dibaca. " + textRootUnlockIf + " Transaksi yang hanya ada di %[1]s tidak ikut ke %[2]s."
	// textFormerConsent is P696 (the former candidate): the refusal of a new
	// promote without the tick.
	textFormerConsent = "Server %s dulu kandidat promote yang sudah dikirim, lalu dilepas. Tulisan yang dibuat di server " +
		"itu tetap tertinggal di sana dan tidak ada di master baru. Centang persetujuan itu untuk melanjutkan promote."
	// textFormerNow is P700: after P686 or P687 in the notice, when the
	// former candidate was just read read-only.
	textFormerNow = "Sekarang server %s terbaca baca-saja."
	// textFormerWritable is P701: the former candidate answers writable now;
	// no tick passes it.
	textFormerWritable = "Server %[1]s dulu kandidat promote yang sudah dikirim, lalu dilepas, dan sekarang MySQL-nya " +
		"terbaca tidak baca-saja penuh (read_only dan super_read_only tidak keduanya ON), jadi tulisan bisa masuk ke " +
		"sana. Promote baru ditolak supaya tidak ada dua server yang menerima tulisan. Buat server itu baca-saja di " +
		"server %[1]s sendiri: sudo dbpanel agent set-role quarantined (dalam beberapa detik agent membuatnya " +
		"baca-saja, dan tulisan ke server itu ditolak). Bila server itu sengaja dipakai sebagai server mandiri yang " +
		"bukan bagian sistem ini lagi, hapus server itu dari panel."
	// textFormerUnread is P702: the former candidate cannot be read now; in
	// the notice, and before P696.
	textFormerUnread = "Server %s terbaca baca-saja saat promote itu ditutup, tetapi sekarang tidak bisa dibaca."
	// textFormerElsewhere is P703: after P686 or P687 in the notice, when the
	// panel records the former candidate as another topology's master.
	textFormerElsewhere = "Server %s sekarang tercatat di panel sebagai master topologinya sendiri, jadi tulisan di " +
		"sana tidak menghalangi promote di topologi ini."
	// textFormerWritablePlanned is P704 (%[1]s: the old master, %[2]s: the
	// former candidate): added to P701 in planned mode.
	textFormerWritablePlanned = "Selesaikan dulu server %[2]s seperti di atas, lalu tekan tombol promote itu lagi. " +
		"Bila master %[1]s masih terkunci dan halaman pekerjaan promote yang menguncinya menawarkan \"Buka master\" " +
		"atau \"Buka kunci promote\", tombol itu membukanya. Bila tombol itu tidak ada: " + textRootUnlockIf
	// textFormerTick is P697: the tick's label.
	textFormerTick = "Saya setuju: tulisan yang dibuat di server %s tetap tertinggal di sana dan tidak ada di master baru."
	// textFormerTickBranched is P698: the one tick's label when the replicas
	// are branched too.
	textFormerTickBranched = "Saya setuju: replika lain yang bercabang dibangun ulang dari master baru, dan tulisan " +
		"yang dibuat di server %s tetap tertinggal di sana dan tidak ada di master baru."
)

// The values of jobState.DetachedSettled.
const (
	detachedHeld        = "held"
	detachedQuarantined = "quarantined"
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
	text := fmt.Sprintf(textPromoteCandidateDetached, r.nameOf(d.st.CandidateServerID))
	if d.deleted {
		text = fmt.Sprintf(textPromoteCandidateDeleted, d.job.ID)
	}
	master := d.st.MasterServerID
	if master == 0 {
		master = d.job.ServerID
	}
	if r.d.LocalServerID != 0 && master == r.d.LocalServerID {
		text += " " + fmt.Sprintf(textDetachedExitPanelHost, r.nameOf(master))
	} else {
		text += " " + textDetachedExit
	}
	if d.job.Kind == KindPromotePlanned && d.st.LockTried && !d.st.LockUnlocked {
		text += " " + fmt.Sprintf(textDetachedPlannedLocked, r.nameOf(master))
	}
	return text
}

// DetachedPromoteText is P683 (or P684) when jobID is a sent, unproven
// promote whose candidate was detached, and P691 when the store cannot say;
// "" otherwise.
func (r *Runner) DetachedPromoteText(jobID string) string {
	unread := func(err error) string {
		if errors.Is(err, store.ErrNotFound) {
			return ""
		}
		r.log.Warn("detached promote not read", "job", jobID, "err", err)
		return textDetachedUnread
	}
	j, _, err := r.d.Store.GetJob(jobID)
	if err != nil {
		return unread(err)
	}
	if !isPromote(j.Kind) {
		return ""
	}
	topo, err := r.d.Store.GetTopology(j.TopologyID)
	if err != nil {
		return unread(err)
	}
	d, ok, err := r.readDetachedPromote(topo)
	if err != nil {
		return unread(err)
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
	st := d.st
	switch rd.reported {
	case reportQuarantined:
		st.DetachedSettled = detachedQuarantined
	case reportHeld:
		st.DetachedSettled = detachedHeld
	}
	switch rd.reported {
	case reportQuarantined:
		text, result = textDetachedSettledQuarantined, "kandidat dipin karantina"
	case reportHeld:
		text, result = textDetachedSettledHeld, "kandidat ditahan atau menyimpan catatan promote"
	}
	candName, masterName := r.nameOf(cand), r.nameOf(masterID)
	if st.DetachedSettled != "" {
		st.DetachedCandidate = candName
	}
	text = fmt.Sprintf(text, candName, masterName)
	if d.job.Kind == KindPromotePlanned && d.st.LockTried {
		text += " " + fmt.Sprintf(textDetachedSettledLocked, masterName)
	}
	if _, _, err := r.storeSentFailed(d.job, st, text, "warn"); err != nil {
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

// formerCandidate is the detached candidate of the newest promotion settled
// as held or quarantined since a promote of topo last finished, without its
// consent words and tick; nil when there is none, or once the server is a
// replica of topo again (it is judged as a candidate then). It reads only
// the store: a promote that failed before sending does not hide it.
func (r *Runner) formerCandidate(topo store.Topology) (*FormerCandidate, error) {
	proms, err := r.d.Store.ListPromotions(topo.ID)
	if err != nil {
		return nil, err
	}
	for _, p := range proms { // newest first
		if p.Status == promotionDone {
			break
		}
		if p.JobID == "" {
			continue
		}
		j, _, err := r.d.Store.GetJob(p.JobID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var st jobState
		if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil {
			return nil, err
		}
		if st.DetachedSettled == "" {
			continue
		}
		rep, err := r.d.Store.GetReplicaByServer(st.CandidateServerID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		if err == nil && rep.TopologyID == topo.ID {
			continue
		}
		// Deleted from the panel: no longer part of this system, and the
		// promote stays settled.
		if _, err := r.d.Store.GetServer(st.CandidateServerID); errors.Is(err, store.ErrNotFound) {
			continue
		} else if err != nil {
			return nil, err
		}
		text := textDetachedSettledHeld
		if st.DetachedSettled == detachedQuarantined {
			text = textDetachedSettledQuarantined
		}
		name, master := st.DetachedCandidate, r.nameOf(topo.MasterServerID)
		f := &FormerCandidate{Name: name, JobID: j.ID, Text: fmt.Sprintf(text, name, master),
			Ack: fmt.Sprintf(textFormerConsent, name), AckLabel: fmt.Sprintf(textFormerTick, name),
			BothLabel: fmt.Sprintf(textFormerTickBranched, name), serverID: st.CandidateServerID}
		// Another topology's master takes writes by right (as
		// outsideMasters skips it): nothing is read or asked of it.
		if _, err := r.d.Store.GetTopologyByMaster(st.CandidateServerID); err == nil {
			f.elsewhere = true
			f.Text += " " + fmt.Sprintf(textFormerElsewhere, name)
		} else if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		return f, nil
	}
	return nil, nil
}

// readFormer reads f's server now and fills in what a new promote needs.
// Writable refuses it. Otherwise the tick is needed unless the status proves
// the server holds nothing of its own: no promote of it is proved to have
// opened it, and its executed set, readable and not empty, holds nothing
// master lacks. Unread is never none.
func (r *Runner) readFormer(ctx context.Context, f *FormerCandidate, master string) {
	var cs proto.MySQLStatus
	sctx, cancel := context.WithTimeout(ctx, sentStatusRead)
	defer cancel()
	if err := r.d.Hub.Call(sctx, f.serverID, "mysql.status", nil, &cs); err != nil {
		unread := fmt.Sprintf(textFormerUnread, f.Name)
		f.Text += " " + unread
		f.Ack = unread + " " + f.Ack
		f.NeedsAck = true
		return
	}
	if !noWrites(cs.ReadOnly, cs.SuperReadOnly) {
		f.Refusal = fmt.Sprintf(textFormerWritable, f.Name)
		return
	}
	f.Text += " " + fmt.Sprintf(textFormerNow, f.Name)
	opened := cs.OpenProved != nil && *cs.OpenProved || cs.OpenProved == nil && cs.PromoteOldSource != ""
	own, _, err := compareSets(cs.GTIDExecuted, master)
	f.NeedsAck = opened || err != nil || cs.GTIDExecuted == "" || master == "" || own > 0
}

// refuseFormerWrites refuses, on every path that would send a promote of
// topo, while a detached former candidate answers writable; a new start
// (start) also without the consent tick while it may hold writes of its own.
// Ulangi and "Teruskan promote" take no tick: their pages draw none. seen is
// what the view read; a candidate the view did not read (settled since) is
// refused too, and the next view reads it.
func (r *Runner) refuseFormerWrites(topo store.Topology, seen *FormerCandidate, start, ticked bool) error {
	f, err := r.formerCandidate(topo)
	switch {
	case err != nil || f == nil || f.elsewhere:
		return err
	case seen == nil || seen.JobID != f.JobID:
		if !start {
			return errBusy
		}
		return errors.New(f.Ack)
	case seen.Refusal != "":
		return errors.New(seen.Refusal)
	case start && seen.NeedsAck && !ticked:
		return errors.New(seen.Ack)
	}
	return nil
}

// DetachedUnproven reports whether serverID is the detached candidate of a
// sent, unproven promote: deleting it from the panel ends the way to settle
// it. What cannot be read answers true.
func (r *Runner) DetachedUnproven(serverID int64) bool {
	topos, err := r.d.Store.ListTopologies()
	if err != nil {
		r.log.Warn("detached promotes not read", "err", err)
		return true
	}
	for _, topo := range topos {
		d, ok, err := r.readDetachedPromote(topo)
		if err != nil {
			r.log.Warn("detached promote not read", "topology_id", topo.ID, "err", err)
			return true
		}
		if ok && d.st.CandidateServerID == serverID {
			return true
		}
	}
	return false
}
