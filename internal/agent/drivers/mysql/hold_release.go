package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The hold's enforcement (design item 2, behaviours 2 to 5). While a hold
// record is on file, or cannot be read, on a server pinned replica or
// unassigned, the agent runs none of the commands that start replication
// (heldStarters) but three: mysql.startReplica with the master's account,
// which proves this server holds nothing its pinned master lacks before
// it releases the hold (releaseHold); mysql.repoint, which proves the
// same against the new master (repoint.go); and mysql.promote. The guard
// stops replication found running on a held replica pin (guardHeld). A
// server pinned master or quarantined is left to the role table, strict
// mode and guardQuarantined: nothing here acts there, and the records
// stay as they are (only settleRebuilt or set-role master removes them).
//
// A hold this agent could not write (restoreAs, hold.go) is kept in
// memory (pendingHold) and counts as one here until the guard writes it.

// heldStarters is every command that starts replication other than
// mysql.startReplica, mysql.repoint and mysql.promote (D4 Step 2 (a)):
// mysql.setReplicationFilter (STOP … START REPLICA) and mysql.startUntil
// (START REPLICA UNTIL). mysql.configureReplication starts no channel
// (ConfigureReplication leaves it stopped): the load's own closing
// mysql.startReplica carries the proof.
var heldStarters = map[string]bool{
	"mysql.setReplicationFilter": true,
	"mysql.startUntil":           true,
	// STOP … START REPLICA IO_THREAD around the account's change.
	"mysql.setReplicationAccount": true,
}

// P136 (design D7): the proof found transactions of this server's own:
// the master, what it lacks (cut to maxGTIDText).
const textHoldOwnWrites = "server ini memuat transaksi yang tidak ada di master %s (%s); replikasi tidak dijalankan dan server " +
	"ini tetap ditahan. Isinya harus disalin ulang dari master: \"Resync ulang\" di halaman replika ini. Bila \"Resync " +
	"ulang\" ditolak karena master masih terkunci oleh promote, selesaikan dulu pekerjaan promote itu"

// P137 (design D8): the pinned master could not be read: the master, the
// reader's error (PeerState.Err, already bounded).
const textHoldMasterUnread = "master %s tidak bisa dibaca (%s), jadi belum bisa dibuktikan server ini tidak memuat transaksi " +
	"sendiri; replikasi tidak dijalankan dan server ini tetap ditahan. Coba lagi sesudah master itu terjangkau"

// P138 (design D9): mysql.startReplica without the master's account on a
// held server.
const textHoldNoAccount = "replikasi server ini ditahan sesudah promote yang dibatalkan, dan panel tidak mengirim akun untuk " +
	"membandingkannya dengan master; replikasi tidak dijalankan. Perbarui panel, atau salin ulang server ini dengan " +
	"\"Resync ulang\""

// P187 (not in the design; R115/F1): another command that starts
// replication on a held server: the command.
const textHoldStarterRefused = "replikasi server ini ditahan sesudah promote yang dibatalkan; perintah %s tidak dijalankan. " +
	"Jalan keluarnya ada di halaman replika ini di panel"

// P148 (design D26): the held server has no replication channel left.
const textHoldNoChannel = "server ini ditahan dan konfigurasi replikasinya sudah tidak ada; replikasi tidak bisa dijalankan. " +
	"Salin ulang server ini dari master: \"Resync ulang\" di halaman replika ini"

// P161 (design D40): the held server is not fully locked: its two flags.
const textHoldNotLocked = "server ini tidak terkunci penuh (%s); replikasi tidak dijalankan. Tekan \"Kunci kembali\" di " +
	"halaman replika ini dulu (bila tombol itu menunjuk ke pekerjaan promote, selesaikan di sana), lalu \"Start replika\" lagi"

// P162 (design D41): a promote request is pending on this agent.
const textHoldPromotePending = "promote sedang berjalan di server ini; replikasi tidak dijalankan. Tunggu sampai pekerjaan " +
	"promote itu berakhir, lalu tekan lagi"

// P171 (not in the design; R114 item 2): this server's set or the
// master's holds no GTID: the master.
const textHoldSetUnknown = "set GTID server ini atau master %s kosong atau tidak memuat GTID, jadi belum bisa dibuktikan server " +
	"ini tidak memuat transaksi sendiri; replikasi tidak dijalankan dan server ini tetap ditahan. Isinya harus disalin ulang " +
	"dari master: \"Resync ulang\" di halaman replika ini"

// P227 (not in the design): the proof on a held server without a source
// pin: no master to compare with that the panel did not choose.
const textHoldNoSourcePin = "server ini ditahan dan tidak punya sumber replikasi yang dipin, jadi master untuk pembanding " +
	"tidak bisa dipastikan; replikasi tidak dijalankan dan server ini tetap ditahan. Pin sumbernya dulu di server ini: " +
	"sudo dbpanel agent set-source <host:port>, lalu tekan \"Start replika\" lagi"

// P229 (not in the design; review m5): mysql.startReplica found the
// server not held, and a hold was recorded before its START REPLICA took
// effect; replication was stopped again.
const textHeldWhileStarting = "server ini ditahan saat perintah mysql.startReplica berjalan, jadi replikasi dihentikan lagi " +
	"dan server ini tetap ditahan. Jalan keluarnya ada di halaman replika ini di panel"

// P230 (not in the design; review m5): as P229, but STOP REPLICA failed
// (the cause).
const textHeldWhileStartingNoStop = "server ini ditahan saat perintah mysql.startReplica berjalan, dan replikasi yang baru " +
	"dijalankan tidak bisa dihentikan lagi (%s); penjaga agent menghentikannya pada putaran berikutnya. Jalan keluarnya ada " +
	"di halaman replika ini di panel"

// pendingHold is a hold restoreAs could not write (M1): kept in memory
// and counted as a hold until the guard writes it. direct: restoreAs
// persisted skip_replica_start itself, without the replica-start-off file
// (so the guard never releases it on its own); the guard writes that file
// once the hold record is on file.
type pendingHold struct {
	h      Hold
	direct bool
}

// held reports whether this server is held: a hold record on file, one
// that cannot be read (err), or one this agent could not write
// (pendingHold).
func (d *Driver) held() (bool, error) {
	if d.pins == nil {
		return false, nil
	}
	if d.pendingHold.Load() != nil {
		return true, nil
	}
	_, ok, err := d.pins.ReadHold()
	return ok || err != nil, err
}

// heldRefusal refuses cmd on a server pinned replica or unassigned with a
// hold record (readable or not); nil when there is none, and always nil on
// a server pinned master or quarantined. cmd is a command that starts
// replication: P138 for mysql.startReplica without Source, P187 for the rest.
func (d *Driver) heldRefusal(cmd string) error {
	if d.pins == nil {
		return nil
	}
	role, err := d.pins.roleErr()
	if err != nil {
		return &commands.ParamError{Msg: fmt.Sprintf("pin peran/sumber agent tidak bisa dipakai, perintah %s ditolak: %v", cmd, err)}
	}
	if role != roleReplica && role != roleUnassigned {
		return nil
	}
	if held, _ := d.held(); !held {
		return nil
	}
	if cmd == "mysql.startReplica" {
		return &commands.ParamError{Msg: textHoldNoAccount}
	}
	return &commands.ParamError{Msg: fmt.Sprintf(textHoldStarterRefused, cmd)}
}

// heldReplica reports whether the proof decides mysql.startReplica: a
// server pinned replica or unassigned that is held.
func (d *Driver) heldReplica() bool {
	if d.pins == nil {
		return false
	}
	role, err := d.pins.roleErr()
	if err != nil || (role != roleReplica && role != roleUnassigned) {
		return false
	}
	held, _ := d.held()
	return held
}

// onOff is a flag as MySQL prints it.
func onOff(b bool) string {
	if b {
		return "ON"
	}
	return "OFF"
}

// releaseHold proves this server holds nothing its pinned master lacks
// and starts replication again; the caller holds promoteMu.
//
// In order, the first that fails refuses and keeps both records: a
// promote request pending (P162); no replication channel (P148); both
// flags not ON (P161); the pinned master read at its recorded address
// (SourceDial) with src's account, src naming the pinned source
// (P227 without a source pin, the pin's refusal for another source, P137
// when it cannot be read); both sets holding a GTID (P171); nothing in
// this server's set the master's lacks (P136). Then both records go, and
// START REPLICA runs as mysql.startReplica runs it; its answer carries
// HoldReleased. A START REPLICA that fails after the records went is an
// error as today: the proof passed, the server is not held any more.
func (d *Driver) releaseHold(ctx context.Context, h Host, src proto.PeerCred) (*proto.ReplicaStatus, error) {
	if d.PromoteRequestPending() {
		return nil, &commands.ParamError{Msg: textHoldPromotePending}
	}
	db, err := openAdmin(ctx, h)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rs, err := currentStatus(ctx, db)
	if err != nil {
		return nil, err
	}
	if rs == nil {
		return nil, &commands.ParamError{Msg: textHoldNoChannel}
	}
	ro, sro, err := replicaStartDB.flags(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("baca read_only dan super_read_only: %w", err)
	}
	if !NoWrites(ro, sro) {
		return nil, &commands.ParamError{Msg: fmt.Sprintf(textHoldNotLocked,
			"read_only="+onOff(ro)+", super_read_only="+onOff(sro))}
	}
	host, port, dial, ok, err := d.pins.SourceDial()
	if err != nil {
		return nil, &commands.ParamError{Msg: fmt.Sprintf("pin sumber tidak bisa dibaca, perintah mysql.startReplica ditolak: %v", err)}
	}
	if !ok {
		return nil, &commands.ParamError{Msg: textHoldNoSourcePin}
	}
	pinned := net.JoinHostPort(host, strconv.Itoa(port))
	if !strings.EqualFold(src.Host, host) || src.Port != port {
		return nil, sourceRefusal(pinned, peerKey(src), "mysql.startReplica")
	}
	src.Host, src.Port, src.ServerName = host, port, ""
	st := readPeer(ctx, dialAt(src, dial), peerTimeout)
	if !st.Reachable {
		return nil, &commands.ParamError{Msg: fmt.Sprintf(textHoldMasterUnread, pinned, st.Err)}
	}
	own, err := executedSet(ctx, db)
	if err != nil {
		return nil, err
	}
	if candidateSetUnknown(own) || candidateSetUnknown(st.GTIDExecuted) {
		return nil, &commands.ParamError{Msg: fmt.Sprintf(textHoldSetUnknown, pinned)}
	}
	errant, err := ownWrites(ctx, db, st.GTIDExecuted)
	if err != nil {
		return nil, fmt.Errorf("bandingkan set GTID server ini dengan master %s: %w", pinned, err)
	}
	if errant != "" {
		return nil, &commands.ParamError{Msg: fmt.Sprintf(textHoldOwnWrites, pinned, cutText(errant, maxGTIDText))}
	}
	holdReleaseHook("proved")
	if err := d.clearHeld("perintah mysql.startReplica"); err != nil {
		return nil, fmt.Errorf("server ini tidak memuat transaksi yang tidak ada di master %s, tetapi catatan tahan gagal dihapus: %w", pinned, err)
	}
	d.warn("hold released: this server holds nothing its pinned master lacks", "source", pinned)
	if _, err := db.ExecContext(ctx, "START REPLICA"); err != nil {
		return nil, fmt.Errorf("START REPLICA: %w", err)
	}
	rs, err = awaitStarted(ctx, db)
	if err != nil {
		return nil, err
	}
	rs.HoldReleased = true
	return rs, nil
}

// holdReleaseHook is called at the stage "proved" (releaseHold's proof
// passed, before the records go); tests replace it.
var holdReleaseHook = func(stage string) {}

// clearHeld removes the hold record and the promote record (a proof
// passed: releaseHold, repoint) and drops a hold this agent could not
// write.
//
// what names the refused step in P184 ("perintah mysql.repoint", "promote"):
// a promote record that cannot be read ends the call with P184, a used-nonce
// list that cannot be read with P327. Both are true here: the server is a
// held replica, the step stops before changing more and can be repeated.
func (d *Driver) clearHeld(what string) error { return d.clearHeldKey(what, true) }

// clearHeldKey is clearHeld; spendKey false leaves the promote record's key off
// the used-nonce list (only restore, in an attempt that claimed the old master
// and sent no opening statement).
func (d *Driver) clearHeldKey(what string, spendKey bool) error {
	clear := d.pins.ClearHoldAndPromoting
	if !spendKey {
		clear = d.pins.ClearHoldAndPromotingKeepKey
	}
	if err := clear(); err != nil {
		var unread *errPromoteRecordUnreadable
		if errors.As(err, &unread) {
			return &commands.ParamError{Msg: fmt.Sprintf(textPromotingUnread, unread.cause, what, d.pins.path(PromotingFile))}
		}
		return usedNoncesText(err)
	}
	d.pendingHold.Store(nil)
	return nil
}

// guardHeld stops replication found running on a held server pinned
// replica; nothing on any other pin, and nothing
// while a promote request is pending. The caller holds promoteMu.
func (d *Driver) guardHeld(ctx context.Context, h Host) {
	if d.pins == nil || d.PromoteRequestPending() {
		return
	}
	if role, err := d.pins.roleErr(); err != nil || role != roleReplica {
		return
	}
	if held, _ := d.held(); !held {
		return
	}
	db, err := h.Open(ctx)
	if err != nil {
		return
	}
	defer db.Close()
	rs, err := replicaStartDB.status(ctx, db)
	if err != nil || rs == nil || (rs.IORunning == "No" && rs.SQLRunning != "Yes") {
		return
	}
	if d.PromoteRequestPending() {
		return
	}
	if err := replicaStartDB.exec(ctx, db, "STOP REPLICA"); err != nil {
		d.errorLimited("replication runs on a held replica; STOP REPLICA failed; retried next round",
			"io", rs.IORunning, "sql", rs.SQLRunning, "err", err)
		return
	}
	d.warnLimited("replication was running on a held replica; stopped",
		"io", rs.IORunning, "sql", rs.SQLRunning)
}

// holdPendingWrite is the guard's part for a hold restoreAs could not
// write (M1), at the start of guardHold: on a master pin it is dropped
// (set-role master ends a hold); elsewhere it is written, and once on
// file a skip_replica_start restoreAs persisted itself gets its
// replica-start-off file, so that the guard releases it with the hold.
// skip_replica_start not persisted yet is tried again here.
func (d *Driver) holdPendingWrite(ctx context.Context, h Host, role string) {
	p := d.pendingHold.Load()
	if p == nil {
		return
	}
	if role == roleMaster {
		d.pendingHold.CompareAndSwap(p, nil)
		return
	}
	if !p.direct {
		if db, err := h.Open(ctx); err == nil {
			if persistSkipDirect(ctx, db) == nil {
				np := &pendingHold{h: p.h, direct: true}
				if d.pendingHold.CompareAndSwap(p, np) {
					p = np
				}
			}
			db.Close()
		}
	}
	if err := d.pins.WriteHold(p.h); err != nil {
		d.errorLimited("hold record still cannot be written; held in memory, retried next round", "err", err)
		return
	}
	if !d.pendingHold.CompareAndSwap(p, nil) {
		return
	}
	d.warn("hold record written by the guard after the restore could not write it", "old_source", p.h.OldSource)
	if !p.direct {
		return
	}
	d.replicaStartMu.Lock()
	defer d.replicaStartMu.Unlock()
	if _, have, err := d.pins.readReplicaStartOff(); err != nil || have {
		return
	}
	if err := d.pins.writeReplicaStartOff(replicaStartOff{At: d.now()}); err != nil {
		d.warn("replica-start-off file not written for a skip_replica_start the restore persisted; it stays until removed by hand",
			"err", err)
	}
}

// persistSkipDirect persists skip_replica_start ON without the
// replica-start-off file (the pin directory may refuse writes), read back
// as persisted ON. When MySQL ignores persisted values at start
// (persisted_globals_load OFF, review m2) nothing is persisted: the value
// would not keep replication stopped at the next start, and would stay
// persisted once the option is turned on.
func persistSkipDirect(ctx context.Context, db *sql.DB) error {
	load, err := replicaStartDB.globalsLoad(ctx, db)
	if err != nil {
		return fmt.Errorf(causeGlobalsUnread, err)
	}
	if !load {
		return errors.New(causeGlobalsOff)
	}
	if err := replicaStartDB.exec(ctx, db, persistSkipStmt); err != nil {
		return err
	}
	on, err := replicaStartDB.storedOn(ctx, db)
	if err != nil {
		return err
	}
	if !on {
		return fmt.Errorf("skip_replica_start tidak terbaca tersimpan ON sesudah dipasang")
	}
	return nil
}

// P225 (not in the design; R140 M1; reordered in review m4): restoreAs
// held a server whose run left no promote record, and the hold record
// could not be written: the agent holds it in memory; skip_replica_start
// is persisted. The restart warning comes first, so that it survives the
// panel's cut (1024 bytes) whatever the held text (%s, the details) and
// the causes; the cause and the pin directory come last. RESET PERSIST is
// named only under the agent-restart condition (review n1): while the
// hold is only in memory, the value is what keeps a MySQL restart from
// running replication.
const textHoldUnrecorded = "Server ini ditahan, tetapi catatan tahannya tidak bisa ditulis, jadi penahanan ini hanya diingat " +
	"agent yang sedang berjalan: bila agent dinyalakan ulang sebelum catatan itu tertulis, jangan tekan \"Start replika\", " +
	"tetapi salin ulang server ini dengan \"Resync ulang\" di halaman replika ini. Rinciannya: %s. MySQL server ini sudah " +
	"diatur agar tidak menjalankan replikasi sendiri saat dinyalakan ulang (skip_replica_start tersimpan ON); jangan hapus " +
	"nilai itu selama catatan tahan belum tertulis. Agent mencoba menulis catatan itu lagi di tiap putaran penjaga; " +
	"perbaiki penyebabnya di server ini (%s; direktori %s). Bila agent dinyalakan ulang sebelum catatan itu tertulis, " +
	"skip_replica_start tetap tersimpan ON sampai administrator MySQL menghapusnya dengan RESET PERSIST skip_replica_start " +
	"sesudah server ini disalin ulang"

// P226 (not in the design; R140 M1; reworded in review m2, m4, n2): as
// P225, but skip_replica_start could not be persisted either, or MySQL
// ignores persisted values at start (persisted_globals_load OFF, which
// only a MySQL restart can change): until the hold is on file a MySQL
// restart runs replication with nothing to stop it, so the text says to
// fix the hold file's cause first and not to restart before the hold is
// written. The warnings come first; the details and both causes last.
const textHoldUnrecordedNoSkip = "Server ini ditahan, tetapi catatan tahannya tidak bisa ditulis dan MySQL server ini belum " +
	"bisa diatur agar tidak menjalankan replikasi sendiri saat dinyalakan ulang, jadi penahanan ini hanya diingat agent " +
	"yang sedang berjalan: perbaiki dulu penyebab catatan tahan tidak tertulis (di bawah), dan jangan nyalakan ulang MySQL " +
	"atau agent di server ini sebelum catatan itu tertulis; bila agent dinyalakan ulang sebelum itu, jangan tekan " +
	"\"Start replika\", tetapi salin ulang server ini dengan \"Resync ulang\" di halaman replika ini. Rinciannya: %s. " +
	"Catatan tahan tidak bisa ditulis (%s; direktori %s); skip_replica_start tidak bisa dipasang (%s). Agent mencoba " +
	"keduanya lagi di tiap putaran penjaga; sesudah catatan tahan tertulis, penjaga menghentikan replikasi yang dijalankan " +
	"MySQL sendiri saat menyala"

// holdUnrecorded is restoreAs's answer when the hold record could not be
// written (werr) on a run that left no promote record (M1): the hold is
// kept in memory (pendingHold), skip_replica_start is persisted without
// the replica-start-off file, and the answer is P225 (or P226 when the
// value could not be persisted, or MySQL would ignore it), the text held
// within it without its closing P139, which would claim a recorded hold.
func (d *Driver) holdUnrecorded(ctx context.Context, db *sql.DB, h Hold, werr error, held string) string {
	serr := persistSkipDirect(ctx, db)
	d.pendingHold.Store(&pendingHold{h: h, direct: serr == nil})
	details := strings.TrimRight(strings.TrimSuffix(held, textHeldExit), " .")
	wcause := cutText(werr.Error(), maxPeerErr)
	if serr != nil {
		d.warn("skip_replica_start not persisted after a hold that could not be written; retried by the guard", "err", serr)
		return fmt.Sprintf(textHoldUnrecordedNoSkip, details, wcause, d.pins.dir, cutText(serr.Error(), maxPeerErr))
	}
	return fmt.Sprintf(textHoldUnrecorded, details, wcause, d.pins.dir)
}
