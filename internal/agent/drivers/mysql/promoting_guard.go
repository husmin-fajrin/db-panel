package mysql

import (
	"fmt"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
)

// promotingGuarded is every command that drops this server's data,
// overwrites it with another server's, points it at a source again, or
// starts its replication (mysql.setReplicationFilter ends in START
// REPLICA): a server holding a promoting marker may already have taken
// writes as the new master of a promotion that did not finish (the
// marker is written before replication stops and writes open, and only
// finishPromote, an undo that proved nothing own, or the end of an
// approved rebuild removes it; an expired one is refused, not removed).
// Such a command there would lose those writes, or apply the old
// master's on top of them (R111). A quarantined server is not concerned: strict mode
// lets these commands through only under root's approval on that server,
// the one deliberate way to discard its writes. mysql.promote (the
// promotion's own retry), mysql.repoint (refused while the pinned source
// answers writable) and mysql.stopReplica are not in the set.
// mysql.restart is in it but asked about only in Pins.AllowRestart, and
// only on a replica or unassigned server: MySQL starting again runs the
// channel the candidate still has. A pinned master is not refused by the
// marker (its promotion has ended, and set-role quarantined would lock the
// hospital's master); its restart is a reboot, which skip_replica_start
// covers. mysql.releaseRole (R115/B1) starts nothing, but a candidate that
// opened writes and lost its channel (finishPromote's RESET REPLICA ALL
// before PromoteToMaster) would be released and then loaded without root;
// it removes no record either way (a held server without a promote record
// is released as before and keeps its hold record). On a master and a
// quarantined server mysql.releaseRole is refused by the role first.
var promotingGuarded = map[string]bool{
	"mysql.dropDatabases":        true,
	"mysql.dumpFrom":             true,
	"mysql.cloneFrom":            true,
	"mysql.configureReplication": true,
	"mysql.resetReplica":         true,
	"mysql.startReplica":         true,
	"mysql.startUntil":           true,
	"mysql.setReplicationFilter": true,
	"mysql.restart":              true,
	"mysql.releaseRole":          true,
}

// textPromotingExits ends P107 and P108: the two exits, finishing the
// promotion from its job, or discarding this server's writes on purpose
// (set-role quarantined, then the load under root's approval).
const textPromotingExits = "Untuk menyelesaikan promote itu, ikuti petunjuk pada pekerjaan promote tersebut di halaman " +
	"Pekerjaan (\"Ulangi dari tahap ini\"). Bila tulisan di server ini memang hendak dibuang dan server ini dimuat ulang " +
	"dari sumbernya, jalankan di server ini: sudo dbpanel agent set-role quarantined, lalu ulangi pemuatan dari panel dan " +
	"setujui di server ini dengan perintah sudo dbpanel agent approve yang ditampilkan panel"

// textPromotingHeld (P107, not in the spec) refuses cmd under a readable
// promoting marker: the old master, the marker's time, the command.
const textPromotingHeld = "server ini menyimpan catatan promote yang belum selesai (master lama %s, sejak %s): server ini " +
	"mungkin sudah menerima tulis sebagai master baru, jadi perintah %s ditolak supaya tulisan itu tidak hilang. " +
	textPromotingExits

// textPromotingUnread (P108, not in the spec) refuses cmd when the
// promoting marker cannot be read: the cause, the command.
const textPromotingUnread = "catatan promote di server ini tidak bisa dibaca (%v): server ini mungkin sudah menerima tulis " +
	"sebagai master baru dari promote yang belum selesai, jadi perintah %s ditolak supaya tulisan itu tidak hilang. " +
	textPromotingExits

// promotingRefusal refuses cmd (one of promotingGuarded) on a server that
// is not quarantined while a promoting marker is on file or cannot be
// read. The caller holds mu.
func (p *Pins) promotingRefusal(cmd string) error {
	if !promotingGuarded[cmd] || p.role == roleQuarantined {
		return nil
	}
	m, ok, err := p.ReadPromoting()
	switch {
	case err != nil:
		return &commands.ParamError{Msg: fmt.Sprintf(textPromotingUnread, err, cmd)}
	case ok:
		return &commands.ParamError{Msg: fmt.Sprintf(textPromotingHeld, m.OldSource, m.At.UTC().Format(time.RFC3339), cmd)}
	}
	return nil
}
