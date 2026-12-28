package monitor

// KindQuarantineGrants: the agent account of a server being quarantined
// lacks privileges the quarantine uses, or they could not be read (R-137).
// The orchestrator raises and closes it from what the agent answers.
const KindQuarantineGrants = "quarantine_grants"

// QuarantineGrants opens quarantine_grants for serverID with msg, or puts
// msg in the open one, so a repeated send tells nothing twice; "" closes it.
func (m *Monitor) QuarantineGrants(serverID int64, msg string) {
	if msg == "" {
		m.closeAlert(serverID, KindQuarantineGrants, "")
		return
	}
	m.raise(serverID, KindQuarantineGrants, msg)
}
