package monitor

import "github.com/husmin-fajrin/db-panel/internal/panel/store"

// senderFits reports whether the server's role in the panel's records can
// send an event of typ of the promote or start lock guard (R-126). Both
// guards run on the server a promote locks: the master, and after the swap
// the old master (quarantined, also while it is rebuilt). A replica's or an
// unassigned server's event is dropped, with a log line that carries
// nothing the agent wrote (the hub limits how often such events arrive).
// A role that cannot be read drops nothing: it proves neither.
func (m *Monitor) senderFits(serverID int64, typ string) bool {
	srv, err := m.st.GetServer(serverID)
	if err != nil {
		m.log.Warn("guard event: sender's role unread; event taken", "server_id", serverID, "type", typ, "err", err)
		return true
	}
	if srv.Role == store.RoleMaster || srv.Role == store.RoleQuarantined {
		return true
	}
	m.log.Warn("guard event from a server whose role cannot send it; event dropped",
		"server_id", serverID, "type", typ, "role", srv.Role)
	return false
}
