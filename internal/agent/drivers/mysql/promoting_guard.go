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
	// It starts the receiver again.
	"mysql.setReplicationAccount": true,
	"mysql.restart":               true,
	"mysql.releaseRole":           true,
}

// textPromotingHeld (P182, not in the spec; replaces P107) refuses cmd
// under a readable promote record without a hold record: the old master,
// the record's time, the command. There the record may belong to a promote
// that is still to be finished from its job, or to one that was replaced;
// the page of that job in the panel, or the replica's page, names the next
// step. set-role quarantined is not an exit here: it ends the way to finish
// the promote, and the text says so.
const textPromotingHeld = "server ini menyimpan catatan promote yang belum selesai (master lama %s, sejak %s): server ini " +
	"mungkin sudah menerima tulis sebagai master baru, jadi perintah %s ditolak supaya tulisan itu tidak hilang. " +
	"Langkah berikutnya ada di halaman pekerjaan promote itu di panel; bila pekerjaan itu sudah berakhir atau digantikan, " +
	"di halaman replika ini. Jangan jalankan sudo dbpanel agent set-role quarantined di server ini selama promote itu " +
	"belum berakhir di panel: sesudahnya promote itu tidak bisa dituntaskan"

// textPromotingHeldUnassigned (P265, not in the spec) is P182 for a server
// pinned unassigned, where there is no replica page: the job page is the
// only exit it names.
const textPromotingHeldUnassigned = "server ini menyimpan catatan promote yang belum selesai (master lama %s, sejak %s): server ini " +
	"mungkin sudah menerima tulis sebagai master baru, jadi perintah %s ditolak supaya tulisan itu tidak hilang. " +
	"Langkah berikutnya ada di halaman pekerjaan promote itu di panel. Jangan jalankan sudo dbpanel agent set-role quarantined " +
	"di server ini selama promote itu belum berakhir di panel: sesudahnya promote itu tidak bisa dituntaskan"

// textPromotingUnread (P184, not in the spec; replaces P108) refuses when
// the promote record cannot be read: the cause, what is refused ("perintah
// <name>", or "promote" for checkResume), the file.
const textPromotingUnread = "catatan promote di server ini tidak bisa dibaca (%v): server ini mungkin sudah menerima tulis " +
	"sebagai master baru dari promote yang belum selesai, jadi %s ditolak supaya tulisan itu tidak hilang. " +
	"Selama berkas %s tidak terbaca, promote itu tidak bisa dituntaskan dan pemuatan tidak dijalankan. " +
	"Periksa berkas itu di server ini (pemilik, izin, isinya); jangan menghapusnya. " +
	"Bila tidak bisa dipulihkan, hubungi pengembang dbpanel"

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
// read: P184 for a marker that cannot be read; under a readable one, P183
// when a readable hold record is on file too, else P182. A held server's
// mysql.startReplica under a readable marker is not refused here: it goes
// to the hold's proof (R114 item 1 (a); releaseHold). The caller holds mu.
func (p *Pins) promotingRefusal(cmd string) error {
	if !promotingGuarded[cmd] || p.role == roleQuarantined {
		return nil
	}
	m, ok, err := p.ReadPromoting()
	switch {
	case err != nil:
		return &commands.ParamError{Msg: fmt.Sprintf(textPromotingUnread, err, "perintah "+cmd, p.path(PromotingFile))}
	case ok:
		if h, held, herr := p.ReadHold(); herr == nil && held {
			if cmd == "mysql.startReplica" {
				return nil
			}
			return &commands.ParamError{Msg: fmt.Sprintf(textPromotingHeldHold, h.OldSource, h.At.UTC().Format(time.RFC3339), cmd)}
		}
		if p.role == roleUnassigned {
			return &commands.ParamError{Msg: fmt.Sprintf(textPromotingHeldUnassigned, m.OldSource, m.At.UTC().Format(time.RFC3339), cmd)}
		}
		return &commands.ParamError{Msg: fmt.Sprintf(textPromotingHeld, m.OldSource, m.At.UTC().Format(time.RFC3339), cmd)}
	}
	return nil
}
