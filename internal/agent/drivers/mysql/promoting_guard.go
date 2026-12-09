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

// textPromotingHeldHold (P183, not in the spec; R114 item 1 (b)) refuses
// cmd under a readable promoting marker on a server that also holds a
// readable hold record: the hold's old master, its time, the command. It
// names root's way to discard this server's writes, which works there
// (set-role quarantined keeps both records; strict mode, then
// settleRebuilt).
const textPromotingHeldHold = "server ini ditahan sesudah promote yang tidak tuntas (master lama %s, sejak %s) dan mungkin " +
	"memuat tulisan sendiri, jadi perintah %s ditolak supaya tulisan itu tidak hilang. Bila tulisan itu memang hendak " +
	"dibuang dan server ini dimuat ulang dari masternya, jalankan di server ini: sudo dbpanel agent set-role quarantined, " +
	"lalu ulangi pemuatan dari panel dan setujui di server ini dengan perintah sudo dbpanel agent approve yang ditampilkan " +
	"panel. Bila panel menolak pemuatan itu karena pekerjaan promotenya belum berakhir, ikuti dulu petunjuk penolakan itu"

// promotingRefusal refuses cmd (one of promotingGuarded) on a server that
// is not quarantined while a promoting marker is on file or cannot be
// read: P108 for a marker that cannot be read; under a readable one, P183
// when a readable hold record is on file too, else P107. A held server's
// mysql.startReplica under a readable marker is not refused here: it goes
// to the hold's proof (R114 item 1 (a); releaseHold). The caller holds mu.
func (p *Pins) promotingRefusal(cmd string) error {
	if !promotingGuarded[cmd] || p.role == roleQuarantined {
		return nil
	}
	m, ok, err := p.ReadPromoting()
	switch {
	case err != nil:
		return &commands.ParamError{Msg: fmt.Sprintf(textPromotingUnread, err, cmd)}
	case ok:
		if h, held, herr := p.ReadHold(); herr == nil && held {
			if cmd == "mysql.startReplica" {
				return nil
			}
			return &commands.ParamError{Msg: fmt.Sprintf(textPromotingHeldHold, h.OldSource, h.At.UTC().Format(time.RFC3339), cmd)}
		}
		return &commands.ParamError{Msg: fmt.Sprintf(textPromotingHeld, m.OldSource, m.At.UTC().Format(time.RFC3339), cmd)}
	}
	return nil
}
