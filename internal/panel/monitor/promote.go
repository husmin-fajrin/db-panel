package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/redact"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The promotion record as the orchestrator keeps it (promotions.status and
// replicas_json, orchestrator.PromotionServer). Literals: this package
// cannot import the orchestrator, which imports it.
const (
	promotionRunning = "running"
	promotionPartial = "partial"
	promotionDone    = "done"
	promotionFailed  = "failed"

	promotionOldMaster      = "old_master"
	promotionReplica        = "replica"
	quarantineStatePending  = "quarantine_pending"
	promotionModeEmergency  = "emergency"
	maxPromoteEventPayload  = 4 << 10
	noticeFor               = 24 * time.Hour // master_quarantined, master_lock_expired
	lockExpiredUnlocked     = "unlocked"
	lockExpiredKept         = "kept"
	lockKeptUnlockedReason  = "agent membuka kunci promote"
	lockKeptNoHostsReason   = "laporan terbaru agent tidak menyebut replika yang tidak terbaca" // P380
	startBlockedOverReason  = "MySQL master lama menyala lagi"
	leftoverCheckedReason   = "Periksa data tertinggal sudah dijalankan"
	noticeExpiredReason     = "ditutup otomatis setelah 24 jam"
	lockExpiredChangeReason = "diganti laporan kunci yang lebih baru"
)

// promotionServer is one entry of promotions.replicas_json.
type promotionServer struct {
	ServerID int64  `json:"server_id"`
	Role     string `json:"role"`
	State    string `json:"state"`
}

func promotionServers(p store.Promotion) []promotionServer {
	var out []promotionServer
	if json.Unmarshal([]byte(p.ReplicasJSON), &out) != nil {
		return nil
	}
	return out
}

// oldMasterState is the old master's state in p's record; "" when it has
// none.
func oldMasterState(p store.Promotion) string {
	for _, s := range promotionServers(p) {
		if s.Role == promotionOldMaster {
			return s.State
		}
	}
	return ""
}

// CheckPromotions opens and closes the topology alerts of promotions
// (spec 5.14) from the store: promote_cutover while a topology's
// cutover_pending is set, on its master; promote_partial while the
// topology's latest promotion is partial, on its new master. The tick
// runs it.
func (m *Monitor) CheckPromotions(now time.Time) {
	m.mu.Lock()
	ups := m.checkPromotions(now)
	m.mu.Unlock()
	m.emitAlerts(ups)
}

// promoteWant is an alert a topology should have open.
type promoteWant struct {
	topoID int64
	msg    string
}

// checkPromotions is CheckPromotions with mu held.
func (m *Monitor) checkPromotions(now time.Time) []alertUpdate {
	topos, err := m.st.ListTopologies()
	if err != nil {
		m.log.Warn("promote alerts: list topologies", "err", err)
		return nil
	}
	open, err := m.st.ListOpenAlerts()
	if err != nil {
		m.log.Warn("promote alerts: list open alerts", "err", err)
		return nil
	}
	// The alerts wanted, by kind and server.
	want := map[string]map[int64]promoteWant{KindPromoteCutover: {}, KindPromotePartial: {}}
	latest := map[int64]*store.Promotion{} // by topology; nil when none
	for _, topo := range topos {
		var prom *store.Promotion
		switch p, err := m.st.LatestPromotion(topo.ID); {
		case err == nil:
			prom = &p
		case !errors.Is(err, store.ErrNotFound):
			m.log.Warn("promote alerts: latest promotion", "topology_id", topo.ID, "err", err)
			continue
		}
		latest[topo.ID] = prom
		if topo.CutoverPending {
			want[KindPromoteCutover][topo.MasterServerID] = promoteWant{topo.ID, m.cutoverMessage(topo, prom)}
		}
		if prom != nil && prom.Status == promotionPartial {
			want[KindPromotePartial][prom.NewMasterServerID] = promoteWant{topo.ID, m.partialMessage(topo, *prom)}
		}
	}
	var ups []alertUpdate
	for _, a := range open {
		wanted, ok := want[a.Kind]
		if !ok {
			continue
		}
		if w, ok := wanted[a.ServerID]; ok && w.topoID == a.TopologyID {
			delete(wanted, a.ServerID)
			if a.Message != w.msg {
				if err := m.st.SetAlertMessage(a.ID, w.msg); err != nil {
					m.log.Warn("update alert message", "server_id", a.ServerID, "kind", a.Kind, "err", err)
				}
			}
			continue
		}
		reason, keep := promoteCloseReason(a, latest)
		if keep {
			continue
		}
		if err := m.st.CloseAlertWithReason(a.ID, now, reason); err != nil {
			m.log.Warn("close alert", "server_id", a.ServerID, "kind", a.Kind, "err", err)
			continue
		}
		ups = append(ups, alertUpdate{a.ID, a.Kind, a.ServerID, false})
	}
	ups = append(ups, m.quarantinedFromStore(now)...)
	for _, kind := range []string{KindPromoteCutover, KindPromotePartial} {
		for serverID, w := range want[kind] {
			id, err := m.openAlert(store.Alert{Kind: kind, ServerID: serverID, TopologyID: w.topoID, OpenedAt: now, Message: w.msg})
			if err != nil {
				// ErrAlertOpen: open for another topology, which closes first.
				m.log.Warn("open alert", "server_id", serverID, "kind", kind, "err", err)
				continue
			}
			ups = append(ups, alertUpdate{id, kind, serverID, true})
		}
	}
	return ups
}

// promoteCloseReason decides an open promote alert that is no longer
// wanted on its server: keep (a partial promotion being retried), close
// as resolved (""), or close with the reason it did not resolve.
func promoteCloseReason(a store.Alert, latest map[int64]*store.Promotion) (reason string, keep bool) {
	p, known := latest[a.TopologyID]
	if !known {
		return "topologi sudah tidak ada", false
	}
	switch a.Kind {
	case KindPromoteCutover:
		if p != nil && p.NewMasterServerID != a.ServerID {
			return "master berganti oleh promote lain", false
		}
		return "", false // "Sudah saya alihkan"
	default: // KindPromotePartial
		switch {
		case p == nil || p.NewMasterServerID != a.ServerID:
			return "promote lain dimulai", false
		case p.Status == promotionRunning:
			return "", true // Ulangi runs the remaining steps
		case p.Status == promotionDone:
			return "", false
		case p.Status == promotionFailed:
			return "promote berakhir gagal", false
		}
		return "promote tidak lagi selesai sebagian", false
	}
}

// serverName is the server's name, or "server <id>" when it cannot be
// read. The caller holds mu.
func (m *Monitor) serverName(id int64) string {
	if srv, err := m.st.GetServer(id); err == nil {
		return srv.Name
	}
	return fmt.Sprintf("server %d", id)
}

func modeWord(mode string) string {
	if mode == promotionModeEmergency {
		return "darurat"
	}
	return "terencana"
}

// cutoverMessage words promote_cutover (spec 5.5): the mode, the old and
// new master, how the other replicas fared, and the new address clients
// must move to. prom is the topology's latest promotion (nil: unknown).
func (m *Monitor) cutoverMessage(topo store.Topology, prom *store.Promotion) string {
	msg := "Promote"
	if prom != nil && prom.NewMasterServerID == topo.MasterServerID {
		msg += " " + modeWord(prom.Mode)
	} else {
		prom = nil
	}
	msg += " selesai: " + m.serverName(topo.MasterServerID) + " kini master"
	if topo.OldMasterServerID != 0 {
		msg += ", menggantikan " + m.serverName(topo.OldMasterServerID)
	}
	msg += fmt.Sprintf(". Alamat master baru: %s:%d.", topo.SourceHost, topo.SourcePort)
	if prom != nil {
		var following, repoint, rebuild int
		for _, s := range promotionServers(*prom) {
			if s.Role != promotionReplica {
				continue
			}
			switch s.State {
			case store.ReplicaNeedsRepoint:
				repoint++
			case store.ReplicaNeedsRebuild:
				rebuild++
			default:
				following++
			}
		}
		msg += fmt.Sprintf(" Replika ikut: %d", following)
		if repoint > 0 {
			msg += fmt.Sprintf("; perlu diarahkan ulang: %d", repoint)
		}
		if rebuild > 0 {
			msg += fmt.Sprintf("; perlu dibangun ulang: %d", rebuild)
		}
		msg += "."
		if oldMasterState(*prom) == quarantineStatePending {
			msg += " Master lama belum dikarantina; jangan hidupkan sebelum agent-nya tersambung."
		}
	}
	return msg + ` Arahkan semua aplikasi yang menulis ke database ke alamat baru, lalu tekan "Sudah saya alihkan".`
}

// retryAdvice names the job page's button that resumes a partial promote.
const retryAdvice = `Buka job promote di halaman Pekerjaan dan tekan "Ulangi dari tahap ini".`

// textPartialCandidateDetached is P689 (%[1]s: the candidate): the rest of
// promote_partial for a sent, unproven promote whose candidate was
// detached; its job offers no Ulangi.
const textPartialCandidateDetached = "promote sudah dikirim ke %[1]s tetapi belum terbukti selesai, dan %[1]s sudah " +
	"dilepas dari topologi ini, sehingga mungkin sudah menjadi master yang bisa ditulisi. Buka pekerjaan promote itu " +
	"di halaman Pekerjaan: di sana tertulis apa yang bisa dilakukan."

// textPartialDetachedLocked is P692 (%s: the old master): added to P689
// for a planned promote whose lock may stand.
const textPartialDetachedLocked = " Master %s mungkin masih dikunci untuk promote terencana itu, jadi aplikasi tidak " +
	"bisa menulis; cara membukanya tertulis di halaman pekerjaan itu."

// textPartialUnread is P693: the rest of promote_partial when the store
// cannot say how the promotion stands.
const textPartialUnread = "promote belum terbukti selesai, dan keadaannya tidak bisa dibaca dari penyimpanan panel " +
	"sekarang. Buka halaman Pekerjaan sebentar lagi; jangan membuka master berdasarkan pesan ini."

// sentUnprovenDetached reports whether p's candidate is no longer a replica
// of topo while its job ended with mysql.promote sent and not past the
// point of no return, and whether the old master may still be locked for it.
func (m *Monitor) sentUnprovenDetached(topo store.Topology, p store.Promotion) (detached, locked bool, err error) {
	if topo.MasterServerID != p.OldMasterServerID {
		return false, false, nil
	}
	rep, err := m.st.GetReplicaByServer(p.NewMasterServerID)
	if err == nil && rep.TopologyID == topo.ID {
		return false, false, nil
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return false, false, err
	}
	j, _, err := m.st.GetJob(p.JobID)
	if errors.Is(err, store.ErrNotFound) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	var st struct {
		PromoteSent  bool `json:"promote_sent"`
		PastPoint    bool `json:"past_point"`
		LockTried    bool `json:"lock_tried"`
		LockUnlocked bool `json:"lock_unlocked"`
	}
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil {
		return false, false, err
	}
	return st.PromoteSent && !st.PastPoint, p.Mode != promotionModeEmergency && st.LockTried && !st.LockUnlocked, nil
}

// partialMessage words promote_partial by what stopped: the swap not
// made (the master stays locked: an outage), the old master not yet
// quarantined, or replicas not yet moved. topo is the promotion's
// topology.
func (m *Monitor) partialMessage(topo store.Topology, p store.Promotion) string {
	head := fmt.Sprintf("Promote %s dari %s ke %s selesai sebagian: ", modeWord(p.Mode),
		m.serverName(p.OldMasterServerID), m.serverName(p.NewMasterServerID))
	detached, locked, err := m.sentUnprovenDetached(topo, p)
	switch {
	case err != nil:
		m.log.Warn("partial promote not read", "promotion_id", p.ID, "err", err)
		return head + textPartialUnread
	case detached:
		text := head + fmt.Sprintf(textPartialCandidateDetached, m.serverName(p.NewMasterServerID))
		if locked {
			text += fmt.Sprintf(textPartialDetachedLocked, m.serverName(p.OldMasterServerID))
		}
		return text
	case topo.MasterServerID == p.OldMasterServerID && p.Mode == promotionModeEmergency:
		// An emergency promote takes no lock: the master is down.
		return head + fmt.Sprintf("%s belum menjadi master dan master %s tidak bisa dipakai, jadi aplikasi tidak bisa menulis. ",
			m.serverName(p.NewMasterServerID), m.serverName(p.OldMasterServerID)) + retryAdvice
	case topo.MasterServerID == p.OldMasterServerID:
		return head + fmt.Sprintf("%s belum menjadi master dan master %s masih dikunci, jadi aplikasi tidak bisa menulis. ",
			m.serverName(p.NewMasterServerID), m.serverName(p.OldMasterServerID)) + retryAdvice
	case oldMasterState(p) == quarantineStatePending && m.holdsPending(p):
		// P843.
		return head + fmt.Sprintf("master lama %s belum dikarantina: %s, jadi panel tidak mengirim karantina ke sana; "+
			"Ulangi pun tidak; pastikan aplikasi hanya menulis ke satu server. ",
			m.serverName(p.OldMasterServerID), HeldBecause(m.servers[p.OldMasterServerID].snap)) + retryAdvice
	case oldMasterState(p) == quarantineStatePending:
		// P807.
		return head + fmt.Sprintf("master lama %s belum dikarantina karena agent-nya belum terjangkau atau menolak "+
			"karantina; pastikan tidak ada aplikasi yang menulis ke sana, dan jangan hidupkan MySQL-nya selama agent-nya "+
			"tidak tersambung. ", m.serverName(p.OldMasterServerID)) + retryAdvice
	}
	var repoint, rebuild int
	for _, s := range promotionServers(p) {
		switch {
		case s.Role != promotionReplica:
		case s.State == store.ReplicaNeedsRepoint:
			repoint++
		case s.State == store.ReplicaNeedsRebuild:
			rebuild++
		}
	}
	return head + fmt.Sprintf("%s sudah menjadi master; replika yang belum diarahkan ulang: %d, perlu dibangun ulang: %d. ",
		m.serverName(p.NewMasterServerID), repoint, rebuild) + retryAdvice
}

// quarantinedMessage words master_quarantined; newSource ("" unknown) is
// the new master's host:port.
func quarantinedMessage(newSource string) string {
	msg := "Master lama dikarantina: MySQL-nya kini hanya-baca, aplikasi tidak bisa menulis ke sana."
	if src := agentText(newSource, maxAgentHost); src != "" {
		msg += " Master baru: " + src + "."
	}
	return msg
}

// quarantinedFromStore opens master_quarantined, once per promotion, for
// an old master the store holds quarantined (not pending): the panel's
// own mysql.quarantine (a planned promote) sends no monitor.quarantined;
// the event remains the trigger of a deferred quarantine. The caller
// holds mu.
func (m *Monitor) quarantinedFromStore(now time.Time) []alertUpdate {
	var ups []alertUpdate
	for _, id := range slices.Sorted(maps.Keys(m.servers)) {
		s := m.servers[id]
		if s.role != store.RoleQuarantined || s.quarantinePending {
			continue
		}
		p, err := m.st.PromotionByOldMaster(id)
		if err != nil {
			if !errors.Is(err, store.ErrNotFound) {
				m.log.Warn("master_quarantined: promotion", "server_id", id, "err", err)
			}
			continue
		}
		n, err := m.st.CountAlertsOpenedSince(KindMasterQuarantined, id, p.StartedAt)
		if err != nil {
			m.log.Warn("master_quarantined: count alerts", "server_id", id, "err", err)
			continue
		}
		if n > 0 {
			continue
		}
		src := ""
		if s.topoID != 0 {
			if topo, err := m.st.GetTopology(s.topoID); err == nil {
				src = fmt.Sprintf("%s:%d", topo.SourceHost, topo.SourcePort)
			}
		}
		aid, err := m.openAlert(store.Alert{Kind: KindMasterQuarantined, ServerID: id, TopologyID: s.topoID,
			OpenedAt: now, Message: quarantinedMessage(src)})
		if err != nil {
			if !errors.Is(err, store.ErrAlertOpen) {
				m.log.Warn("open alert", "server_id", id, "kind", KindMasterQuarantined, "err", err)
			}
			continue
		}
		ups = append(ups, alertUpdate{aid, KindMasterQuarantined, id, true})
	}
	return ups
}

// handlePromoteEvent takes the promote lock guard's events (proto
// EventQuarantined, EventLockExpired); false for any other event.
func (m *Monitor) handlePromoteEvent(serverID int64, ev proto.Event) bool {
	if ev.Type != proto.EventQuarantined && ev.Type != proto.EventLockExpired {
		return false
	}
	if !m.senderFits(serverID, ev.Type) {
		return true
	}
	// A kept lock's event too large or unreadable to judge still says the
	// lock expired: the generic kept notice opens (SP-9).
	keptAnyway := func() {
		if ev.Type == proto.EventLockExpired {
			msg := lockExpiredMessage(proto.LockExpiredEvent{Action: lockExpiredKept}, m.now())
			msg = m.claimedNoticeOf(serverID, msg)
			// An open kept notice names at least as much: it stays.
			if _, open := m.openKeptNotice(serverID); !open {
				m.notice(serverID, KindMasterLockExpired, msg)
			}
		}
	}
	if len(ev.Payload) > maxPromoteEventPayload {
		m.log.Warn("promote event too large", "server_id", serverID, "type", ev.Type, "bytes", len(ev.Payload))
		keptAnyway()
		return true
	}
	var kind, msg string
	switch ev.Type {
	case proto.EventQuarantined:
		var qe proto.QuarantinedEvent
		if err := json.Unmarshal(ev.Payload, &qe); err != nil {
			m.log.Warn("monitor.quarantined unreadable; ignored", "server_id", serverID, "err", err)
			return true
		}
		kind, msg = KindMasterQuarantined, quarantinedMessage(qe.NewSource)
	default:
		var le proto.LockExpiredEvent
		if err := json.Unmarshal(ev.Payload, &le); err != nil {
			m.log.Warn("monitor.lockExpired unreadable", "server_id", serverID, "err", err)
			keptAnyway()
			return true
		}
		if le.Action == lockExpiredUnlocked {
			m.closeAlert(serverID, KindMasterLockKept, lockKeptUnlockedReason)
		}
		if hosts := keptHosts(le.Hosts); le.Action == lockExpiredKept && len(hosts) > 0 {
			// The lock is kept for replicas that cannot be read: one alert
			// that stays while the lock holds, its hosts kept current.
			m.raise(serverID, KindMasterLockKept, lockKeptMessage(hosts))
			return true
		}
		if le.Action == lockExpiredKept {
			// The latest report names no unreadable replica: the open
			// master_lock_kept text (only for unreadable hosts) would be
			// stale, and master_lock_expired below carries the reason.
			m.closeAlert(serverID, KindMasterLockKept, lockKeptNoHostsReason)
		}
		if old, open := m.openKeptNotice(serverID); open && le.Action == lockExpiredKept &&
			agentText(le.Reason, maxLockReason) == "" && strings.Contains(old, lockKeptAgentLabel) {
			return true // a report without a reason does not replace one with it
		}
		kind, msg = KindMasterLockExpired, lockExpiredMessage(le, m.now())
		msg = m.claimedNoticeOf(serverID, msg)
	}
	m.notice(serverID, kind, msg)
	return true
}

// maxLockReason bounds the guard's reason as the kept notice shows it: its
// longest forms name five hosts and the commands for them.
const maxLockReason = 1500

// lockKeptAgentLabel starts what a kept notice says of the guard's own
// reason.
const lockKeptAgentLabel = " Pesan dari agent (laporan terakhir, diterima panel "

// openKeptNotice is the message of serverID's open master_lock_expired
// when it says the lock is kept.
func (m *Monitor) openKeptNotice(serverID int64) (string, bool) {
	a, err := m.st.GetOpenAlert(KindMasterLockExpired, serverID)
	if err != nil || !strings.HasPrefix(a.Message, lockKeptPrefix) {
		return "", false
	}
	return a.Message, true
}

// lockExpiredMessage words monitor.lockExpired. A kept lock shows the
// guard's reason as the agent's words, censored (it may carry MySQL's own
// error text) and bounded: the guard keeps the lock for other replicas as
// well as for the candidate, so without a reason neither is blamed alone.
// The reason is dated at, when the panel received it: the guard sends a
// changed one at once only for other unreadable hosts or another claim, so
// it may no longer be the cause.
func lockExpiredMessage(le proto.LockExpiredEvent, at time.Time) string {
	host := agentText(le.Candidate, maxAgentHost)
	cand := "kandidat"
	if host != "" {
		cand = "kandidat " + host
	}
	if le.Action == lockExpiredUnlocked {
		return "Batas waktu kunci promote di master habis dan " + cand + " masih replika: promote tidak terjadi, " +
			"master membuka kunci sendiri dan bisa ditulisi lagi."
	}
	// P937.
	cause, words := cand+" atau replika lain belum bisa dipastikan", ""
	if why := strings.TrimRight(agentText(redact.Quotes(le.Reason), maxLockReason), "."); why != "" {
		// P938.
		cause = "sebab yang terakhir dilaporkan agent di bawah ini"
		if host != "" {
			cause += " (kandidat promote: " + host + ")"
		}
		words = lockKeptAgentLabel + at.Local().Format("02-01 15:04") + "; keadaannya bisa sudah berubah): " + why + "."
	}
	return lockKeptPrefix + cause + "; aplikasi belum bisa menulis." + words + " Periksa job promote di " +
		"halaman Pekerjaan. " + textLockKeptUnlock
}

// maxClaimWhy bounds the agent's claim cause as P420 shows it.
const maxClaimWhy = 200

// claimWhyRe is every reason the agent gives for a claimed lock: how the
// lease went and when. The holder is a connection number, with its account
// when the agent read it.
var claimWhyRe = regexp.MustCompile(`^(?:diklaim sambungan (?:[0-9]{1,20}(?: [A-Za-z0-9_.$-]{1,32}@[A-Za-z0-9_.:%-]{1,255}| tidak terbaca)?|yang tidak dikenal)` +
	`|sesi sewa terputus|agent menyala ulang|kunci sewa tidak lagi dipegang)` +
	`(?: pada (?:(?:[0-9]{4}-[0-9]{2}-[0-9]{2} )?[0-9]{2}:[0-9]{2}:[0-9]{2}(?: UTC)?|waktu yang tidak tercatat))?$`)

// shownClaimWhy is the agent's reason as the panel's own sentences show it.
// They give root a command, so only the forms the agent writes stand in them;
// any other text is not shown (S2-4).
func shownClaimWhy(why string) string {
	if why = agentText(why, maxClaimWhy); claimWhyRe.MatchString(why) {
		return why
	}
	return "alasan tidak dikenal"
}

// TextLockKeptClaimed is P420, the "master terkunci" warning while the
// master's report says its promote lock is claimed (spec 6.2, 8, 9). It
// replaces the lock-kept advice (T16, which names "Buka kunci promote") and
// master_locked's advice for that state. why is P400's second %s, in
// the agent's known forms only; no candidate address is named (Mn3).
func TextLockKeptClaimed(master, why string) string {
	return fmt.Sprintf(`Master %s tetap dikunci dan aplikasi belum bisa menulis: kunci sewa promote-nya sudah dilepas (%s), `+
		`jadi kandidat promote mungkin sudah membuka tulis dan master ini tidak lagi membuka dirinya sendiri. Untuk menuntaskan `+
		`promote: buka pekerjaan promote itu dan pakai tindakan yang tersedia di sana; bila kandidat menolak, pakai jalan pembatalan. `+
		`Untuk membatalkan promote: di master ini jalankan sudo dbpanel agent unlock-master; perintah itu menyebut server `+
		`mana yang harus diperiksa dan bertanya dulu. Jangan memakai alamat kandidat dari panel untuk pemeriksaan itu. `+
		`Jangan Resync kandidat selama master masih terkunci.`, master, shownClaimWhy(why))
}

// TextLockKeptRootOnly is P486: P420 while the promote job of the claimed
// lock offers no "Ulangi dari tahap ini" (canceled, superseded, or no job):
// root's command is the only exit.
func TextLockKeptRootOnly(master, why string) string {
	return fmt.Sprintf(`Master %s tetap dikunci dan aplikasi belum bisa menulis: kunci sewa promote-nya sudah dilepas (%s), `+
		`jadi kandidat promote mungkin sudah membuka tulis dan master ini tidak lagi membuka dirinya sendiri. Untuk membuka `+
		`master ini: di server master itu jalankan sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang `+
		`harus diperiksa dan bertanya dulu. Jangan memakai alamat kandidat dari panel untuk pemeriksaan itu. Jangan Resync `+
		`kandidat selama master masih terkunci.`, master, shownClaimWhy(why))
}

// textLockKeptFor is P420, or P486 when pl's job offers no Ulangi.
func textLockKeptFor(pl PromoteLock, master, why string) string {
	if master == "" {
		master = "ini"
	}
	if pl.Retry {
		return TextLockKeptClaimed(master, why)
	}
	return TextLockKeptRootOnly(master, why)
}

// claimedAdviceRe matches the advice at the end of a lock-kept notice, in
// each of its three forms.
var claimedAdviceRe = regexp.MustCompile(`(?s)(?:` + regexp.QuoteMeta(textLockKeptUnlock) +
	`|Master [A-Za-z0-9 ._-]{1,64} tetap dikunci dan aplikasi belum bisa menulis: kunci sewa promote-nya sudah dilepas \(.*)$`)

// claimedNotice is msg, a lock-kept notice, with its advice (T16, or an
// earlier P420 or P486) replaced by the one that fits pl when snap says the
// lock is claimed; msg as it is otherwise.
func claimedNotice(msg, master string, snap *proto.HealthSnapshot, pl PromoteLock) string {
	if snap == nil || !snap.PromoteLockClaimed || pl.ActiveJob != "" {
		return msg
	}
	loc := claimedAdviceRe.FindStringIndex(msg)
	if loc == nil {
		return msg
	}
	return msg[:loc[0]] + textLockKeptFor(pl, master, snap.PromoteLockClaimedWhy)
}

// textLockKeptUnlock is T16, the end of the notice of a lock the guard
// kept.
const textLockKeptUnlock = `Bila promote tidak dilanjutkan, tekan "Buka kunci promote" pada pekerjaan promote itu atau di ` +
	`halaman master. Jangan Resync kandidat selama master masih terkunci.`

// lockKeptPrefix starts the message of a lock the guard kept.
const lockKeptPrefix = "Batas waktu kunci promote di master habis, tetapi master tetap dikunci karena "

// notice opens a one-time notice of kind on serverID with msg. One open
// already says the same (any master_quarantined does): nothing changes
// (once per noticeFor); a master_lock_expired that says otherwise (kept,
// then unlocked) is replaced, and a kept one whose cause changed is updated
// in place.
func (m *Monitor) notice(serverID int64, kind, msg string) {
	now := m.now()
	var ups []alertUpdate
	m.mu.Lock()
	a, err := m.st.GetOpenAlert(kind, serverID)
	switch {
	case err == nil && (a.Message == msg || kind == KindMasterQuarantined):
		m.mu.Unlock()
		return
	case err == nil && strings.HasPrefix(a.Message, lockKeptPrefix) && strings.HasPrefix(msg, lockKeptPrefix):
		// Still kept: only the cause changed. The one notice stays.
		if err := m.st.SetAlertMessage(a.ID, msg); err != nil {
			m.log.Warn("update alert message", "server_id", serverID, "kind", kind, "err", err)
		}
		m.mu.Unlock()
		return
	case err == nil:
		if err := m.st.CloseAlertWithReason(a.ID, now, lockExpiredChangeReason); err != nil {
			m.log.Warn("close alert", "server_id", serverID, "kind", kind, "err", err)
			m.mu.Unlock()
			return
		}
		ups = append(ups, alertUpdate{a.ID, kind, serverID, false})
	case !errors.Is(err, store.ErrNotFound):
		m.log.Warn("read open alert", "server_id", serverID, "kind", kind, "err", err)
		m.mu.Unlock()
		return
	}
	s := m.state(serverID)
	if !s.resolvedOK {
		if err := m.resolve(serverID, s, time.Time{}); err != nil {
			m.log.Warn("notice: resolve role", "server_id", serverID, "err", err)
		}
	}
	id, err := m.openAlert(store.Alert{Kind: kind, ServerID: serverID, TopologyID: s.topoID, OpenedAt: now, Message: msg})
	if err != nil {
		m.log.Warn("open alert", "server_id", serverID, "kind", kind, "err", err)
	} else {
		ups = append(ups, alertUpdate{id, kind, serverID, true})
		if kind == KindMasterQuarantined {
			ups = append(ups, m.closeNotices(now)...) // a lock kept is over
		}
	}
	m.mu.Unlock()
	m.emitAlerts(ups)
}

// closeNotices closes the one-time notices open for noticeFor, and a lock
// kept (master_lock_expired, master_lock_kept) once it is over: the server was quarantined
// or the master can be written again. The caller holds mu.
func (m *Monitor) closeNotices(now time.Time) []alertUpdate {
	open, err := m.st.ListOpenAlerts()
	if err != nil {
		m.log.Warn("close notices: list open alerts", "err", err)
		return nil
	}
	quarantined := map[int64]bool{}
	for _, a := range open {
		if a.Kind == KindMasterQuarantined {
			quarantined[a.ServerID] = true
		}
	}
	var ups []alertUpdate
	for _, a := range open {
		if a.Kind != KindMasterQuarantined && a.Kind != KindMasterLockExpired && a.Kind != KindMasterLockKept {
			continue
		}
		reason := ""
		switch {
		// master_lock_kept has no age limit: the lock may hold for days,
		// and the agent keeps its hosts current.
		case a.Kind != KindMasterLockKept && now.Sub(a.OpenedAt) >= noticeFor:
			reason = noticeExpiredReason
		case a.Kind == KindMasterLockKept || (a.Kind == KindMasterLockExpired && strings.HasPrefix(a.Message, lockKeptPrefix)):
			reason = m.lockKeptOver(a, quarantined[a.ServerID])
		}
		if reason == "" {
			continue
		}
		if err := m.st.CloseAlertWithReason(a.ID, now, reason); err != nil {
			m.log.Warn("close alert", "server_id", a.ServerID, "kind", a.Kind, "err", err)
			continue
		}
		ups = append(ups, alertUpdate{a.ID, a.Kind, a.ServerID, false})
	}
	return ups
}

// lockKeptOver says why the lock kept that a (master_lock_expired or
// master_lock_kept) reports
// is over; "" while it may still hold. quarantined: master_quarantined is
// open for the server. The caller holds mu.
func (m *Monitor) lockKeptOver(a store.Alert, quarantined bool) string {
	s, ok := m.servers[a.ServerID]
	switch {
	case quarantined:
		return "master sudah dikarantina sebagai master lama"
	case ok && s.role == store.RoleQuarantined:
		// Its quarantine may still be pending: say only what is known.
		return "promote selesai; server kini master lama"
	case !ok:
		return ""
	case s.role == store.RoleMaster && s.status.Code == StatusHealthy && !s.receivedAt.Before(a.OpenedAt):
		// Judged on a report taken after the notice: the lock was lifted
		// (unlocked from the panel, or the promote did not happen).
		return "master sudah bisa ditulisi lagi"
	}
	return ""
}

// raise opens an alert of kind for serverID with msg, or, when one is
// open already, puts msg in it (the agent repeats its events, and what
// they name can change). The alert stays one.
func (m *Monitor) raise(serverID int64, kind, msg string) {
	m.mu.Lock()
	ups := m.raiseLocked(serverID, kind, msg, nil)
	m.mu.Unlock()
	m.emitAlerts(ups)
}

// raiseLocked is raise with mu held; it appends to ups what it opened.
func (m *Monitor) raiseLocked(serverID int64, kind, msg string, ups []alertUpdate) []alertUpdate {
	ups, _ = m.raiseOpenLocked(serverID, kind, msg, ups)
	return ups
}

// raiseOpenLocked is raiseLocked that also says whether an alert of kind
// is open for serverID afterwards (false when reading or opening failed).
func (m *Monitor) raiseOpenLocked(serverID int64, kind, msg string, ups []alertUpdate) ([]alertUpdate, bool) {
	a, err := m.st.GetOpenAlert(kind, serverID)
	switch {
	case err == nil:
		if a.Message != msg {
			if err := m.st.SetAlertMessage(a.ID, msg); err != nil {
				m.log.Warn("update alert message", "server_id", serverID, "kind", kind, "err", err)
			}
		}
		return ups, true
	case !errors.Is(err, store.ErrNotFound):
		m.log.Warn("read open alert", "server_id", serverID, "kind", kind, "err", err)
		return ups, false
	}
	s := m.state(serverID)
	if !s.resolvedOK {
		if err := m.resolve(serverID, s, time.Time{}); err != nil {
			m.log.Warn("raise: resolve role", "server_id", serverID, "err", err)
		}
	}
	var id int64
	err = nil
	if m.openFault != nil {
		err = m.openFault()
	}
	if err == nil {
		id, err = m.openAlert(store.Alert{Kind: kind, ServerID: serverID, TopologyID: s.topoID, OpenedAt: m.now(), Message: msg})
	}
	if err != nil {
		m.log.Warn("open alert", "server_id", serverID, "kind", kind, "err", err)
		return ups, false
	}
	return append(ups, alertUpdate{id, kind, serverID, true}), true
}

// closeAlert closes the open alert of kind for serverID, if any; reason
// "" is a recovery.
func (m *Monitor) closeAlert(serverID int64, kind, reason string) {
	m.mu.Lock()
	ups := m.closeAlertLocked(serverID, kind, reason, nil)
	m.mu.Unlock()
	m.emitAlerts(ups)
}

// closeAlertLocked is closeAlert with mu held; it appends to ups what it
// closed.
func (m *Monitor) closeAlertLocked(serverID int64, kind, reason string, ups []alertUpdate) []alertUpdate {
	ups, _ = m.closeAlertOKLocked(serverID, kind, reason, ups)
	return ups
}

// closeAlertOKLocked is closeAlertLocked that also says whether no alert
// of kind is open for serverID afterwards (false when reading or closing
// failed).
func (m *Monitor) closeAlertOKLocked(serverID int64, kind, reason string, ups []alertUpdate) ([]alertUpdate, bool) {
	a, err := m.st.GetOpenAlert(kind, serverID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			m.log.Warn("read open alert", "server_id", serverID, "kind", kind, "err", err)
			return ups, false
		}
		return ups, true
	}
	if m.closeFault != nil {
		err = m.closeFault()
	}
	if err == nil {
		err = m.st.CloseAlertWithReason(a.ID, m.now(), reason)
	}
	if err != nil {
		m.log.Warn("close alert", "server_id", serverID, "kind", kind, "err", err)
		return ups, false
	}
	return append(ups, alertUpdate{a.ID, kind, serverID, false}), true
}

// handleStartEvent takes the start lock guard's events of a quarantined
// server (proto EventQuarantineStart, EventQuarantineStartFailed); false
// for any other event. An event with a start id comes from an agent that
// reports the state of its starts in every snapshot: its alerts follow
// that state (startResultFromSnapshot) and the event changes nothing. An
// event without one (an older agent) is judged as it always was: one that
// cannot be read opens the worst it could say and closes nothing; one
// whose result is not one of the three changes nothing: only a result the
// panel knows closes an alert about a server that may have been writable.
func (m *Monitor) handleStartEvent(serverID int64, ev proto.Event) bool {
	if ev.Type != proto.EventQuarantineStart && ev.Type != proto.EventQuarantineStartFailed {
		return false
	}
	if !m.senderFits(serverID, ev.Type) {
		return true
	}
	// A report too large or unreadable to judge is taken as the worst it
	// could say (SP-9): a failed start, or a late one (whose remedy,
	// "Periksa data tertinggal", is what closes it). It closes nothing and
	// never rewrites an open alert.
	worst := func() {
		if ev.Type == proto.EventQuarantineStartFailed {
			m.raiseIfNone(serverID, KindMasterStartBlocked, startBlockedMessage(""))
			return
		}
		m.raiseIfNone(serverID, KindMasterStartLate, startUnreadableText)
	}
	leftToSnapshot := func(startID string) bool {
		if cleanStartID(startID) == "" {
			return false
		}
		m.log.Debug("start event left to the snapshot's start state", "server_id", serverID, "type", ev.Type, "start_id", startID)
		m.checkStartState(serverID)
		return true
	}
	if len(ev.Payload) > maxPromoteEventPayload {
		m.log.Warn("start lock event too large", "server_id", serverID, "type", ev.Type, "bytes", len(ev.Payload))
		worst()
		return true
	}
	if ev.Type == proto.EventQuarantineStartFailed {
		var fe proto.QuarantineStartFailedEvent
		if err := json.Unmarshal(ev.Payload, &fe); err != nil {
			m.log.Warn("monitor.quarantineStartFailed unreadable", "server_id", serverID, "err", err)
			worst()
			return true
		}
		if leftToSnapshot(fe.StartID) {
			return true
		}
		m.raise(serverID, KindMasterStartBlocked, startBlockedMessage(fe.File))
		return true
	}
	var qe proto.QuarantineStartEvent
	if err := json.Unmarshal(ev.Payload, &qe); err != nil {
		m.log.Warn("monitor.quarantineStart unreadable", "server_id", serverID, "err", err)
		worst()
		return true
	}
	if leftToSnapshot(qe.StartID) {
		return true
	}
	known := qe.Result == proto.QuarantineStartLate || qe.Result == proto.QuarantineStartBypassed ||
		qe.Result == proto.QuarantineStartOK
	bypassed := qe.Bypassed || qe.Result == proto.QuarantineStartBypassed
	if !known && !bypassed {
		m.log.Warn("monitor.quarantineStart with an unknown result; ignored", "server_id", serverID, "result", qe.Result)
		return true
	}
	var ups []alertUpdate
	m.mu.Lock()
	if known {
		// MySQL started: a start that failed on the lock file is over. A
		// bypass of an earlier start is over when this one used the lock.
		ups = m.closeAlertLocked(serverID, KindMasterStartBlocked, startBlockedOverReason, ups)
		if !bypassed {
			ups = m.closeAlertLocked(serverID, KindMasterStartBypassed, "", ups)
		}
	}
	if qe.Result == proto.QuarantineStartLate {
		ups = m.raiseLocked(serverID, KindMasterStartLate, m.lateEventMessage(serverID), ups)
	}
	if bypassed {
		ups = m.raiseLocked(serverID, KindMasterStartBypassed, startBypassedText, ups)
	}
	m.mu.Unlock()
	m.emitAlerts(ups)
	return true
}

// checkStartState asks the agent of serverID for a report now (CheckNow,
// in the background) after a start event left to the snapshot: the agent
// records a start, or the guard's relock of a quarantined master, in its
// start state before it queues the event, so the report taken now opens
// the alert within one check interval, not one scheduled report later.
// CheckNow's limit bounds what an agent's events make the panel ask; one
// it refuses leaves the state to the next scheduled report, as before.
func (m *Monitor) checkStartState(serverID int64) {
	m.goBg(func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(ctx, configureTimeout)
		defer cancel()
		if err := m.CheckNow(ctx, serverID); err != nil && !errors.Is(err, ErrCheckTooSoon) && m.ctx.Err() == nil {
			m.log.Debug("report after a start event failed", "server_id", serverID, "err", err)
		}
	})
}

// startUnreadableText words master_start_late opened for a start report
// the panel could not read (SP-9).
const startUnreadableText = "laporan menyala master lama dari agent tidak terbaca; anggap master lama sempat bisa ditulis dan " +
	"jalankan Periksa data tertinggal"

// raiseIfNone opens kind on serverID with msg unless one is open already
// (which keeps its message).
func (m *Monitor) raiseIfNone(serverID int64, kind, msg string) {
	_, err := m.st.GetOpenAlert(kind, serverID)
	switch {
	case err == nil:
		return
	case !errors.Is(err, store.ErrNotFound):
		m.log.Warn("read open alert", "server_id", serverID, "kind", kind, "err", err)
	}
	m.raise(serverID, kind, msg)
}

// lateEventMessage is the message of master_start_late opened by a start
// event of an older agent (no remark): lateMessage for a quarantined
// server, the text of a start otherwise. The caller holds mu.
func (m *Monitor) lateEventMessage(serverID int64) string {
	s := m.state(serverID)
	if !s.resolvedOK {
		if err := m.resolve(serverID, s, time.Time{}); err != nil {
			m.log.Warn("start event: resolve role", "server_id", serverID, "err", err)
		}
	}
	if !s.resolvedOK || s.role != store.RoleQuarantined {
		return startLateText
	}
	return lateMessage("", m.lateOpenFacts(serverID, s))
}

// closeStartAlerts closes the event alerts of the start lock (late,
// bypassed, blocked) that are over: the server is no longer quarantined
// (its quarantine ended: the settle made it a replica, or it was deleted
// or reassigned); for late of a quarantined server, by lateCloseReason:
// "Periksa data tertinggal" stored a result after the alert opened, no
// topology names it any more, or a rebuild began its copy (the last two
// not while its latest late entry is unverified). quarantine_grants ends
// here once the server is neither quarantined nor a master (rebuilt,
// unassigned or removed). The caller holds mu.
func (m *Monitor) closeStartAlerts(now time.Time) []alertUpdate {
	open, err := m.st.ListOpenAlerts()
	if err != nil {
		m.log.Warn("close start alerts: list open alerts", "err", err)
		return nil
	}
	var ups []alertUpdate
	for _, a := range open {
		if a.Kind != KindMasterStartLate && a.Kind != KindMasterStartBypassed && a.Kind != KindMasterStartBlocked &&
			a.Kind != KindMasterReturned && a.Kind != KindQuarantineGrants {
			continue
		}
		s, ok := m.servers[a.ServerID]
		if !ok || !s.resolvedOK {
			continue // the role is not known: nothing is closed on a guess
		}
		reason := ""
		switch {
		case a.Kind == KindQuarantineGrants:
			// Not by "not quarantined": a planned promote quarantines the old
			// master while the panel still records it as master.
			if s.role != store.RoleQuarantined && s.role != store.RoleMaster {
				reason = notQuarantinedReason
			}
		case s.role != store.RoleQuarantined:
			reason = notQuarantinedReason
		case a.Kind == KindMasterReturned:
			reason = m.returnedEnds(a, s, now)
		case a.Kind == KindMasterStartLate:
			reason = lateCloseReason(lateFacts{leftoverChecked: m.leftoverCheckedAfter(a), named: s.topoID != 0,
				topologyGone: s.topoID == 0 && m.topologyGone(a.ServerID),
				copyStarted:  m.copyStartedOf(a.ServerID), unverified: lateUnverified(s.snap)})
		}
		if reason == "" {
			continue
		}
		if err := m.st.CloseAlertWithReason(a.ID, now, reason); err != nil {
			m.log.Warn("close alert", "server_id", a.ServerID, "kind", a.Kind, "err", err)
			continue
		}
		ups = append(ups, alertUpdate{a.ID, a.Kind, a.ServerID, false})
	}
	return ups
}

// leftoverCheckedAfter: the newest promotion that replaced the server
// holds a "Periksa data tertinggal" result taken after a opened. The
// orchestrator keeps it in promotions.leftover_json, which this package
// cannot read through the orchestrator (it imports this one), so it reads
// the time itself; a result it cannot read says nothing.
func (m *Monitor) leftoverCheckedAfter(a store.Alert) bool {
	p, err := m.st.PromotionByOldMaster(a.ServerID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			m.log.Warn("start alerts: promotion", "server_id", a.ServerID, "err", err)
		}
		return false
	}
	var check struct {
		CheckedAt time.Time `json:"checked_at"`
	}
	if p.LeftoverJSON == "" || json.Unmarshal([]byte(p.LeftoverJSON), &check) != nil {
		return false
	}
	return check.CheckedAt.After(a.OpenedAt)
}

// refreshClaimedNotices rewrites the open lock-kept notices of serverID, when
// its report says the lock is claimed, with the advice that fits its promote
// job now: an alert stored before the claim appeared, or before that job was
// canceled, names a button the pages no longer offer. The caller holds mu.
func (m *Monitor) refreshClaimedNotices(serverID int64, v View, open func(kind string) (store.Alert, bool)) {
	if v.Snap == nil || !v.Snap.PromoteLockClaimed {
		return
	}
	var pl PromoteLock
	if m.promoteLocked != nil {
		pl = m.promoteLocked(serverID) // reads the store: only for a claimed lock
	}
	for _, kind := range []string{KindMasterLockKept, KindMasterLockExpired} {
		a, ok := open(kind)
		if !ok {
			continue
		}
		if msg := claimedNotice(a.Message, m.serverName(serverID), v.Snap, pl); msg != a.Message {
			if err := m.st.SetAlertMessage(a.ID, msg); err != nil {
				m.log.Warn("update alert message", "server_id", serverID, "kind", kind, "err", err)
			}
		}
	}
}

// claimedNoticeOf is claimedNotice for serverID's latest report. While a
// promote job on its lock is queued, running or waiting msg stays: its own
// run decides about the lock and P420's exits (Ulangi, unlock-master) are not
// there (P179). Called without mu.
func (m *Monitor) claimedNoticeOf(serverID int64, msg string) string {
	v, ok := m.View(serverID)
	if !ok {
		return msg
	}
	m.mu.Lock()
	f := m.promoteLocked
	m.mu.Unlock()
	var pl PromoteLock
	if f != nil {
		pl = f(serverID)
	}
	return claimedNotice(msg, m.serverName(serverID), v.Snap, pl)
}
