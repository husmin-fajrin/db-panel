package orchestrator

import (
	"errors"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// textGrantsAlertTail is P920, after the agent's words in quarantine_grants.
const textGrantsAlertTail = "Sesudah akunnya dibetulkan, klik " + refreshButton + " di kartu MySQL halaman server itu; " +
	"peringatan ini tertutup bila panel tidak lagi melihat hak yang kurang."

// textGrantsAlertNotInPlace is P923, before the agent's words when the send
// failed.
const textGrantsAlertNotInPlace = "Karantina BELUM terpasang: master lama ini mungkin masih bisa ditulis. "

// maxGrantsAlert bounds the agent's words in the alert: its remedy is at
// their end and is never to be cut.
const maxGrantsAlert = 2048

// tellGrantsFailed raises quarantine_grants for a send that failed for the
// agent's account (proto.Error.AccountNote); any other failure says nothing
// about the account and leaves the alert as it is.
func (r *Runner) tellGrantsFailed(serverID int64, err error) {
	var pe *proto.Error
	if errors.As(err, &pe) && pe.AccountNote != "" {
		r.raiseGrants(serverID, textGrantsAlertNotInPlace, pe.AccountNote)
	}
}

// tellGrants puts what serverID's agent said about its account's grants
// before the operator as the quarantine_grants alert, since a send without a
// job shows nothing else (R355); "" says they are complete and closes it.
func (r *Runner) tellGrants(serverID int64, note string) {
	r.raiseGrants(serverID, "", note)
}

// raiseGrants is tellGrants with the panel's own words before the agent's.
func (r *Runner) raiseGrants(serverID int64, lead, note string) {
	alerts, ok := r.d.Alerts.(interface{ QuarantineGrants(int64, string) })
	if !ok {
		return
	}
	msg := ""
	if note != "" {
		msg = lead + AgentQuoteN(r.nameOf(serverID), note, maxGrantsAlert) + " " + textGrantsAlertTail
	}
	alerts.QuarantineGrants(serverID, msg)
}
