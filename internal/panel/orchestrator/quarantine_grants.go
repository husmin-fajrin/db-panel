package orchestrator

// textGrantsAlertTail is P920, after the agent's words in quarantine_grants.
const textGrantsAlertTail = "Sesudah haknya dilengkapi, klik " + refreshButton + " di kartu MySQL halaman server itu; " +
	"peringatan ini tertutup bila panel tidak lagi melihat hak yang kurang."

// tellGrants puts what serverID's agent said about its account's grants
// before the operator as the quarantine_grants alert, since a send without a
// job shows nothing else (R355); "" says they are complete and closes it.
func (r *Runner) tellGrants(serverID int64, note string) {
	alerts, ok := r.d.Alerts.(interface{ QuarantineGrants(int64, string) })
	if !ok {
		return
	}
	msg := ""
	if note != "" {
		msg = AgentQuoteN(r.nameOf(serverID), note, maxLogLine) + " " + textGrantsAlertTail
	}
	alerts.QuarantineGrants(serverID, msg)
}
