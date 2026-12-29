package monitor

import "github.com/husmin-fajrin/db-panel/internal/panel/store"

// senderFits reports whether the server's role in the panel's records can
// send an event of typ of the promote or start lock guard (R-126). Both
// guards run on the server a promote locks: the master, and after the swap
// the old master (quarantined, also while it is rebuilt). A replica's event
// is dropped, with a log line that carries nothing the agent wrote (the hub
// limits how often such events arrive). Unassigned is unknown, not a wrong
// role: an old master deleted and added again is recorded so while its
// agent keeps the quarantined pin. A role that cannot be read drops nothing
// either.
func (m *Monitor) senderFits(serverID int64, typ string) bool {
	srv, err := m.st.GetServer(serverID)
	if err != nil {
		m.log.Warn("guard event: sender's role unread; event taken", "server_id", serverID, "type", typ, "err", err)
		return true
	}
	switch srv.Role {
	case store.RoleReplica:
		m.log.Warn("guard event from a server whose role cannot send it; event dropped",
			"server_id", serverID, "type", typ, "role", srv.Role)
		return false
	case store.RoleUnassigned:
		// A quarantined master deleted and added again: its agent kept the
		// pin, the panel did not keep the role.
		m.log.Warn("guard event from an unassigned server; event taken", "server_id", serverID, "type", typ)
	}
	return true
}
