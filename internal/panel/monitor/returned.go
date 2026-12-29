package monitor

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// An old master that the panel holds as quarantined can come back writable:
// its machine restored from a copy taken before the promote, or root opening
// it on purpose. The orchestrator raises master_returned and decides what to
// send (orchestrator/quarantine_again.go); this file reads the reports for
// the status, the explanation and the end of the alert.

// KindMasterReturned: a server the panel holds as quarantined reported
// itself pinned master or not fully read-only; critical.
const KindMasterReturned = "master_returned"

// PromotionID names prom to the old master's agent. Its start time keeps an
// id of another panel database from being taken for this one.
func PromotionID(prom store.Promotion) string {
	return fmt.Sprintf("%d-%d", prom.ID, prom.StartedAt.UnixMilli())
}

// releaseSlack is added when a release's age is compared with a promote's:
// both are kept in whole seconds. A release at the edge counts.
const releaseSlack = 5 * time.Second

// ReleasedSince reports whether snap, received at received, shows that root
// opened the server after prom began. The release's age is read on the
// agent's clock and the promote's on the panel's, so a skew between the two
// does not count. A release of unknown time counts.
func ReleasedSince(snap *proto.HealthSnapshot, received time.Time, prom store.Promotion) bool {
	switch {
	case snap == nil || snap.RootRelease == "":
		return false
	case snap.RootRelease == PromotionID(prom) || snap.RootReleaseAt == 0 || snap.ClockUnixMS == 0:
		return true
	}
	age := time.Duration(snap.ClockUnixMS/1000-snap.RootReleaseAt) * time.Second
	return age <= received.Sub(prom.StartedAt)+releaseSlack
}

// HoldsPending reports whether snap, received at received, positively shows
// that root opened the server after prom finished. Only then is a quarantine
// never delivered held back. An unlock-master during a promote not finished,
// which the panel itself may advise, does not count; neither does anything
// unreadable or of unknown time.
func HoldsPending(snap *proto.HealthSnapshot, received time.Time, prom store.Promotion) bool {
	if snap == nil || prom.WritableAt == nil || snap.QuarantineRecords != proto.QuarantineRecordsOK ||
		snap.RootRelease == "" || snap.RootReleaseAt == 0 || snap.ClockUnixMS == 0 {
		return false
	}
	age := time.Duration(snap.ClockUnixMS/1000-snap.RootReleaseAt) * time.Second
	// Both sides are whole seconds: a release at the edge does not count.
	return age < received.Sub(*prom.WritableAt)-time.Second
}

// holdsPending is HoldsPending of the last report held of p's old master. The
// caller holds mu.
func (m *Monitor) holdsPending(p store.Promotion) bool {
	s := m.servers[p.OldMasterServerID]
	return s != nil && HoldsPending(s.snap, s.receivedAt, p)
}

// ReleaseAhead: the root release on record is dated after the server's own
// clock in the same report (the clock was ahead when it was written). It
// still holds (HoldsPending), but nothing says it came after the promote.
func ReleaseAhead(snap *proto.HealthSnapshot) bool {
	return snap != nil && snap.ClockUnixMS != 0 && snap.ClockUnixMS/1000 < snap.RootReleaseAt
}

// HeldBecause words why a pending quarantine is held back (HoldsPending):
// "opened" only while snap reads open (QuarantineReading).
func HeldBecause(snap *proto.HealthSnapshot) string {
	if ReleaseAhead(snap) {
		// P945.
		return "waktu pelepasan oleh root (unlock-master atau set-role) yang dicatat agent-nya lebih baru daripada " +
			"jam server itu sekarang sehingga umurnya tidak bisa diketahui"
	}
	if broken, _ := QuarantineReading(snap); broken {
		// Part of P840-P843.
		return "agent-nya melaporkan root membukanya sesudah master baru bisa ditulisi"
	}
	// P854.
	return "agent-nya mencatat root mengubah perannya (unlock-master atau set-role) sesudah master baru bisa ditulisi"
}

// QuarantineReading reads a report of a quarantined server. broken: it shows
// the role pin master, or MySQL up and not fully read-only. locked: it shows
// MySQL fully read-only under a quarantined pin ("" from an agent without
// pins). Both false: unknown, which is neither a return nor proof of safety.
// The start lock is not read here: one that cannot be read or placed is no
// return (master_start_unguarded says it).
func QuarantineReading(snap *proto.HealthSnapshot) (broken, locked bool) {
	if snap == nil {
		return false, false
	}
	pinRead := snap.PinError == ""
	readOnly := snap.MySQLOK && snap.ReadOnly && snap.SuperReadOnly
	broken = (pinRead && snap.RolePin == store.RoleMaster) || (snap.MySQLOK && !readOnly)
	locked = !broken && readOnly && pinRead && (snap.RolePin == store.RoleQuarantined || snap.RolePin == "")
	return broken, locked
}

// Status details of a quarantined server read from its reports.
const (
	// textReturnedStatus is P771.
	textReturnedStatus = "Master lama setelah promote melapor sebagai master atau tidak baca-saja penuh; jangan biarkan " +
		"aplikasi menulis ke sini"
	// textReleasedStatus is P820.
	textReleasedStatus = "Master lama setelah promote, terbuka: root membukanya dengan sengaja dan panel tidak " +
		"menguncinya; pastikan aplikasi hanya menulis ke satu server"
	// textPendingReleasedStatus is P835.
	textPendingReleasedStatus = "Master lama setelah promote yang belum dikarantina, dibuka root dengan sengaja; " +
		"karantinanya tidak dikirim selama agent melaporkan pembukaan itu"
	// textPendingRoleStatus is P852: the same, the server not open now.
	textPendingRoleStatus = "Master lama setelah promote yang belum dikarantina, perannya diubah root; karantinanya " +
		"tidak dikirim selama agent melaporkan itu"
	// textPendingFutureStatus is P946: held over a release dated ahead.
	textPendingFutureStatus = "Master lama setelah promote yang belum dikarantina; waktu pelepasan oleh root yang " +
		"tercatat di sana lebih baru daripada jam server itu, jadi karantinanya tidak dikirim selama agent melaporkan itu"
	// textUnknownStatus is P822.
	textUnknownStatus = "Master lama setelah promote; terakhir terbaca terbuka dan keadaannya sekarang belum diketahui"
	// textOtherPinStatus is P773, before the pinned role and textOtherPinStatusEnd.
	textOtherPinStatus    = "Master lama setelah promote; MySQL-nya baca-saja, tetapi peran yang dipin di server itu "
	textOtherPinStatusEnd = ", bukan quarantined"
	// textRebuildingStatus is P774.
	textRebuildingStatus = "Master lama setelah promote; sedang dibangun ulang sebagai replika"
)

// Explanations of the statuses above (they replace StatusQuarantined's,
// which says the panel holds the server locked).
var (
	expReturned = Explanation{
		// P775.
		Text: "Server ini master lama dari sebuah promote, tetapi sekarang tidak terkunci penuh. Tulisan yang masuk " +
			"ke sini tidak ada di master baru.",
		// P776.
		Advice: `Ikuti petunjuk di peringatan "Master lama terbuka kembali"`,
	}
	expOtherPin = Explanation{
		// P777.
		Text: "Server ini master lama dari sebuah promote. Peran yang dipin di servernya bukan quarantined, jadi agent " +
			"tidak menjaganya tetap terkunci.",
		// P778.
		Advice: "Bila server ini tidak boleh ditulis lagi, jalankan di server ini: sudo dbpanel agent set-role " +
			"quarantined, lalu sudo dbpanel agent set-source dengan alamat dan port master baru",
	}
	expReleased = Explanation{
		// P823.
		Text: "Server ini master lama dari sebuah promote yang dibuka root dengan sengaja. Panel tidak menguncinya, " +
			"dan tulisan yang masuk ke sini tidak ada di master baru.",
		// P824.
		Advice: "Pastikan aplikasi hanya menulis ke satu server",
	}
	expPendingReleased = Explanation{
		// P836.
		Text: "Server ini master lama dari sebuah promote yang belum dikarantina. Agent-nya melaporkan root " +
			"membukanya dengan sengaja sesudah master baru bisa ditulisi; selama laporan itu, panel tidak mengirim " +
			"karantina ke sana.",
		// P826.
		Advice: "Bila server ini harus dikunci, jalankan di server ini: sudo dbpanel agent set-role quarantined, lalu " +
			"sudo dbpanel agent set-source dengan alamat dan port master baru",
	}
	expPendingRole = Explanation{
		// P853.
		Text: "Server ini master lama dari sebuah promote yang belum dikarantina. Agent-nya mencatat root mengubah " +
			"perannya sesudah master baru bisa ditulisi; selama laporan itu, panel tidak mengirim karantina ke sana.",
		Advice: expPendingReleased.Advice,
	}
	expPendingFuture = Explanation{
		// P947.
		Text: "Server ini master lama dari sebuah promote yang belum dikarantina. Waktu pelepasan oleh root " +
			"(unlock-master atau set-role) yang tercatat di server itu lebih baru daripada jam server itu sekarang, jadi " +
			"panel tidak bisa tahu seberapa lama pelepasan itu; selama laporan itu, panel tidak mengirim karantina ke sana.",
		Advice: expPendingReleased.Advice,
	}
	expUnknown = Explanation{
		// P827.
		Text: "Server ini master lama dari sebuah promote. Terakhir terbaca tidak terkunci penuh dan sekarang tidak " +
			"ada laporan baru, jadi panel tidak tahu apakah server ini terkunci.",
		// P828.
		Advice: "Periksa server itu dan agent-nya; jangan anggap server ini terkunci",
	}
	// P779.
	expRebuilding = Explanation{Text: "Server ini master lama yang sedang dibangun ulang; MySQL-nya dibuka sementara " +
		"untuk memuat data."}
)

// ExplainQuarantine is the explanation of a quarantined server's status read
// from its reports; false for every other status, DeriveQuarantined's among
// them (ExplainStatus reads those).
func ExplainQuarantine(st Status) (Explanation, bool) {
	switch {
	case st.Code != StatusQuarantined:
		return Explanation{}, false
	case st.Detail == textReturnedStatus:
		return expReturned, true
	case st.Detail == textReleasedStatus:
		return expReleased, true
	case st.Detail == textPendingReleasedStatus:
		return expPendingReleased, true
	case st.Detail == textPendingFutureStatus:
		return expPendingFuture, true
	case st.Detail == textPendingRoleStatus:
		return expPendingRole, true
	case st.Detail == textUnknownStatus:
		return expUnknown, true
	case strings.HasPrefix(st.Detail, textOtherPinStatus):
		return expOtherPin, true
	case st.Detail == textRebuildingStatus:
		return expRebuilding, true
	}
	return Explanation{}, false
}

// reportOf is s's report while it says something of now: not away, not from
// the backlog and not restored from the store. The caller holds mu.
func (m *Monitor) reportOf(s *serverState, now time.Time, fromReport bool) *proto.HealthSnapshot {
	if _, away := agentOffline(s.online || fromReport, s.offlineSince, m.staleBase(s, now), now, m.settings.StaleAfter); away ||
		s.snapBacklog || s.snapRestored {
		return nil
	}
	return s.snap
}

// rebuildRuns: a rebuild of id is running, which opens MySQL on purpose
// while it loads. A rebuild that only waits loads nothing.
func (m *Monitor) rebuildRuns(id int64) bool {
	j, busy, err := m.st.ActiveJobForServer(id)
	if err != nil {
		m.log.Warn("quarantined status: active job", "server_id", id, "err", err)
		return false
	}
	// orchestrator.KindCreateReplica, which a rebuild of an old master is.
	return busy && j.Kind == "create_replica" && j.Status == store.JobRunning
}

// pendingHeldDetail is the status detail of a pending quarantine held back
// over snap.
func pendingHeldDetail(snap *proto.HealthSnapshot) string {
	if ReleaseAhead(snap) {
		return textPendingFutureStatus
	}
	if broken, _ := QuarantineReading(snap); !broken {
		return textPendingRoleStatus
	}
	return textPendingReleasedStatus
}

// quarantinedStatus is DeriveQuarantined corrected by what the server's
// report says at now. A quarantine never delivered keeps its own status,
// unless root opened the server. Without a current report a server last
// read open, or with master_returned open, is not said to be held. The
// caller holds mu.
func (m *Monitor) quarantinedStatus(id int64, s *serverState, now time.Time, fromReport bool) Status {
	st := DeriveQuarantined(s.quarantinePending)
	snap := m.reportOf(s, now, fromReport)
	current := snap != nil && !s.receivedAt.Before(s.quarantinedAt)
	if s.quarantinePending {
		// The last report held, as the send itself judges it: also with the
		// agent away.
		if HoldsPending(s.snap, s.receivedAt, s.promotion) {
			return Status{Code: StatusQuarantined, Severity: SevCrit, Detail: pendingHeldDetail(s.snap)}
		}
		return st
	}
	released := current && ReleasedSince(snap, s.receivedAt, s.promotion)
	if !current {
		if m.lastReadOpen(id, s) {
			return Status{Code: StatusQuarantined, Severity: SevCrit, Detail: textUnknownStatus}
		}
		return st
	}
	broken, locked := QuarantineReading(snap)
	said := func(sev Severity, detail string) Status {
		return Status{Code: StatusQuarantined, Severity: sev, Detail: detail}
	}
	switch {
	case broken && !(snap.PinError == "" && snap.RolePin == store.RoleQuarantined && m.rebuildRuns(id)):
		if released {
			return said(SevCrit, textReleasedStatus)
		}
		return said(SevCrit, textReturnedStatus)
	case broken:
		return said(SevNeutral, textRebuildingStatus)
	case !locked && snap.PinError == "" && snap.MySQLOK &&
		(snap.RolePin == store.RoleReplica || snap.RolePin == store.RoleUnassigned):
		return said(SevWarn, textOtherPinStatus+snap.RolePin+textOtherPinStatusEnd)
	}
	return st
}

// lastReadOpen: the last report since the send showed the server open, or
// master_returned is open and no report since showed it locked.
func (m *Monitor) lastReadOpen(id int64, s *serverState) bool {
	var last *proto.HealthSnapshot
	if !s.receivedAt.Before(s.quarantinedAt) {
		last = s.snap
	}
	broken, locked := QuarantineReading(last)
	if broken || locked {
		return broken
	}
	_, err := m.st.GetOpenAlert(KindMasterReturned, id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		m.log.Warn("quarantined status: read open alert", "server_id", id, "err", err)
	}
	return err == nil
}

// returnedTold is how long master_returned stays at least, when no message
// of it went out, so that the notifier can send one.
const returnedTold = 2 * time.Minute

// returnedLockedReason is P791, the close reason of master_returned.
const returnedLockedReason = "server itu terbaca baca-saja penuh lagi; tulisan yang sempat masuk tidak ada di master baru"

// returnedEnds is why an open master_returned of a server still quarantined
// is over at now; "" while it is not. The caller holds mu.
func (m *Monitor) returnedEnds(a store.Alert, s *serverState, now time.Time) string {
	if _, locked := QuarantineReading(m.reportOf(s, now, false)); !locked {
		return ""
	}
	if a.NotifyCount == 0 && now.Sub(a.OpenedAt) < returnedTold {
		return ""
	}
	return returnedLockedReason
}

// OldMasterReturned opens master_returned for serverID with msg, or puts msg
// in the open one.
func (m *Monitor) OldMasterReturned(serverID int64, msg string) {
	m.raise(serverID, KindMasterReturned, msg)
}

// oldMasterTriedAt is TriedAt of the old master's entry in p
// (orchestrator.PromotionServer); zero when it has none.
func oldMasterTriedAt(p store.Promotion) time.Time {
	var list []struct {
		Role    string     `json:"role"`
		TriedAt *time.Time `json:"tried_at"`
	}
	if json.Unmarshal([]byte(p.ReplicasJSON), &list) != nil {
		return time.Time{}
	}
	for _, e := range list {
		// orchestrator.PromotionOldMaster
		if e.Role == "old_master" && e.TriedAt != nil {
			return *e.TriedAt
		}
	}
	return time.Time{}
}
