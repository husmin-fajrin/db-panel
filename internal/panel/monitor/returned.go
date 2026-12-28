package monitor

import (
	"errors"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// An old master that the panel holds as quarantined can come back writable:
// its machine restored from a snapshot taken before the promote rolls back
// the pins, the read-only settings and the start lock together. The
// orchestrator sends the quarantine again (orchestrator/quarantine_again.go);
// this file reads the reports and keeps the alert master_returned.

// QuarantineReading reads a report of a quarantined server. broken: it shows
// that the quarantine does not hold (pinned master, or MySQL up and not fully
// read-only, or a quarantined pin without the start lock line). locked: it
// shows positively that it does. Both false: unknown (no report, MySQL not
// answering, pins unreadable), which is neither a trigger nor proof of
// safety.
func QuarantineReading(snap *proto.HealthSnapshot) (broken, locked bool) {
	if snap == nil {
		return false, false
	}
	pinRead := snap.PinError == ""
	readOnly := snap.MySQLOK && snap.ReadOnly && snap.SuperReadOnly
	noStartLock := pinRead && snap.RolePin == store.RoleQuarantined && snap.StartLock != nil && !snap.StartLock.Present
	broken = (pinRead && snap.RolePin == store.RoleMaster) || (snap.MySQLOK && !readOnly) || noStartLock
	// "" with no PinError: an agent that keeps no pins; its flags are all
	// it can say.
	locked = !broken && readOnly && pinRead && (snap.RolePin == store.RoleQuarantined || snap.RolePin == "")
	return broken, locked
}

// Status details of a quarantined server read from its reports.
const (
	// textReturnedStatus is P765.
	textReturnedStatus = "Server yang dikarantina ini melapor tidak terkunci penuh (sebagai master, bisa ditulis, atau " +
		"tanpa kunci start); jangan biarkan aplikasi menulis ke sini"
	// textReturnedUnknown is P766.
	textReturnedUnknown = "Master lama setelah promote; keadaan kuncinya sekarang belum diketahui (tidak ada laporan " +
		"terbaru yang bisa dibaca)"
)

// quarantinedStatus is DeriveQuarantined corrected by what the server's
// report says at now. While the quarantine was never delivered and no
// master_returned is open, the pending status stands. The caller holds mu.
func (m *Monitor) quarantinedStatus(id int64, s *serverState, now time.Time, fromReport bool) Status {
	st := DeriveQuarantined(s.quarantinePending)
	returned := false
	if s.quarantinePending {
		if _, err := m.st.GetOpenAlert(KindMasterReturned, id); err == nil {
			returned = true
		} else if !errors.Is(err, store.ErrNotFound) {
			m.log.Warn("read open alert", "server_id", id, "kind", KindMasterReturned, "err", err)
		}
		if !returned {
			return st
		}
	}
	_, away := agentOffline(s.online || fromReport, s.offlineSince, m.staleBase(s, now), now, m.settings.StaleAfter)
	var broken, locked bool
	if !away && !s.snapBacklog && !s.snapRestored {
		broken, locked = QuarantineReading(s.snap)
	}
	switch {
	case broken:
		return Status{Code: StatusQuarantined, Severity: SevCrit, Detail: textReturnedStatus}
	case locked:
		return DeriveQuarantined(false)
	}
	return Status{Code: StatusQuarantined, Severity: st.Severity, Detail: textReturnedUnknown}
}

// OldMasterReturned opens master_returned for serverID with msg, or renews
// the open one when msg differs, so that the change is notified too.
func (m *Monitor) OldMasterReturned(serverID int64, msg string) {
	m.mu.Lock()
	var ups []alertUpdate
	a, err := m.st.GetOpenAlert(KindMasterReturned, serverID)
	switch {
	case err == nil && a.Message != msg:
		// Closed with a reason (no recovery) and reopened at once: the same
		// row, pending again for the notifier.
		if err := m.st.CloseAlertWithReason(a.ID, m.now(), returnedChangedReason); err != nil {
			m.log.Warn("close alert", "server_id", serverID, "kind", a.Kind, "err", err)
			break
		}
		ups = m.raiseLocked(serverID, KindMasterReturned, msg, ups)
	case errors.Is(err, store.ErrNotFound):
		ups = m.raiseLocked(serverID, KindMasterReturned, msg, ups)
	case err != nil:
		m.log.Warn("read open alert", "server_id", serverID, "kind", KindMasterReturned, "err", err)
	}
	m.mu.Unlock()
	m.emitAlerts(ups)
}

// returnedChangedReason closes the row OldMasterReturned reopens at once.
const returnedChangedReason = "keadaan karantinanya berubah"
