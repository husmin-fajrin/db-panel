package mysql

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// mysql.setReplicationAccount gives a replica's channel another account in
// place (plan 5c, variant A of U-4): the receiver is stopped, the account,
// password, CA and verification are changed, and the receiver is started
// again. The source (no SOURCE_HOST, no SOURCE_PORT), the filter and every
// other setting stay.
//
// The relay log, with whatever it holds that is not applied yet (perhaps the
// only copy, when the source has purged its binary logs), survives that
// CHANGE only while the applier runs: with both threads stopped MySQL
// discards it. So nothing here stops the applier, and with the applier
// stopped and fetched transactions unapplied the command is refused.
//
// After the change the receiver is started when it ran before or the applier
// runs (a receiver stopped beside a running applier is what a failed restart
// leaves, and the retry repairs it); with both stopped, a deliberate stop, it
// stays stopped. After a failure it is started only when it ran before. An
// applier that was stopped is never started.
//
// The other commands that stop, start or reset the channel wait on
// Driver.channelMu. This one waits for that lock at most channelWait, as it
// holds muatBukaMu and promoteMu by then. An applier that stops on an error
// right before CHANGE cannot be prevented: what CHANGE discarded then is
// noticed and reported (P587), and the receiver is started to fetch it again.

// The command's texts. P558 and P566 are the plan's; the rest are not in the
// spec.
const (
	// textAccountNoChannel is P558.
	textAccountNoChannel = proto.PhraseNoChannel + ", jadi akunnya tidak bisa diganti; tidak ada yang diubah. " +
		"Dari panel, jalankan Resync ulang"
	// textAccountOtherSource is P566: the channel's source, the pinned one.
	textAccountOtherSource = "replikasi di server ini mengikuti %s, " + proto.PhraseOtherSource + " (%s); akunnya tidak " +
		"diganti dan tidak ada yang diubah. Dari panel, jalankan Resync ulang"
	// textNotReplicaAccount is P583: the account's name.
	textNotReplicaAccount = "akun %s bukan akun replikasi per replika"
	// textAccountRelayUnapplied is P584.
	textAccountRelayUnapplied = "thread SQL replikasi di server ini berhenti, sedangkan relay log masih berisi transaksi " +
		"yang belum diterapkan; mengganti akun sekarang akan membuang transaksi itu, jadi akunnya tidak diganti. Dari " +
		"panel, tekan \"Start replika\" supaya transaksi itu diterapkan, lalu ulangi; bila replikasi berhenti karena " +
		"error, jalankan Resync ulang"
	// textAccountIORestartAlso is P585: after the failure's own text, why
	// the receiver could not be started again.
	textAccountIORestartAlso = "thread IO replikasi juga gagal dijalankan kembali (START REPLICA IO_THREAD: %v). " +
		"Dari panel, tekan \"Start replika\""
	// textAccountIORestart is P586: the change went through.
	textAccountIORestart = "akun replikasi sudah diganti, tetapi thread IO replikasi gagal dijalankan kembali " +
		"(START REPLICA IO_THREAD: %w). Dari panel, tekan \"Start replika\""
	// textAccountRelayDiscarded is P587.
	textAccountRelayDiscarded = "relay log yang berisi transaksi yang belum diterapkan terbuang saat akun replikasi " +
		"diganti (thread SQL berhenti di tengah perintah). Thread IO mengambil transaksi itu lagi sendiri dari master; " +
		"bila thread SQL masih berhenti, tekan \"Start replika\". Bila master sudah tidak menyimpannya, replikasi " +
		"berhenti dengan error: dari panel jalankan Resync ulang"
	// textReplAccountHalf is P588 (mysql.repoint).
	textReplAccountHalf = "akun replikasi per replika dikirim tidak lengkap (nama atau password kosong); tidak ada " +
		"yang diubah. Perbarui panel ke versi yang sama dengan agent ini, lalu ulangi"
	// textAccountChannelBusy is P589.
	textAccountChannelBusy = "perintah mysql.setReplicationAccount ditolak: perintah lain di server ini masih mengubah " +
		"replikasi (misalnya menghentikan replikasi); tidak ada yang diubah. Ulangi sesudah perintah itu selesai"
)

// channelWait bounds the wait of the account change for the channel lock.
var channelWait = 10 * time.Second

// lockChannel takes channelMu, giving up when ctx ends or after channelWait.
func (d *Driver) lockChannel(ctx context.Context) (unlock func(), ok bool) {
	if d.channelMu.TryLock() {
		return d.channelMu.Unlock, true
	}
	got := make(chan struct{})
	go func() {
		d.channelMu.Lock()
		close(got)
	}()
	select {
	case <-got:
		return d.channelMu.Unlock, true
	case <-ctx.Done():
	case <-time.After(channelWait):
	}
	go func() {
		<-got
		d.channelMu.Unlock()
	}()
	return nil, false
}

func (d *Driver) registerReplicationAccount(reg *commands.Registry) {
	reg.Register("mysql.setReplicationAccount", func(ctx context.Context, params json.RawMessage) (any, error) {
		const cmd = "mysql.setReplicationAccount"
		var p proto.SetReplicationAccountParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &commands.ParamError{Msg: "parameter tidak valid: " + err.Error()}
		}
		// The password is never part of an error.
		switch {
		case !replicaAccountRe.MatchString(p.User):
			return nil, &commands.ParamError{Msg: fmt.Sprintf(textNotReplicaAccount, p.User)}
		case p.Password == "":
			return nil, &commands.ParamError{Msg: "password user replikasi wajib diisi"}
		case strings.ContainsFunc(p.Password, unicode.IsControl):
			return nil, &commands.ParamError{Msg: "password user replikasi tidak boleh berisi karakter kontrol"}
		case utf8.RuneCountInString(p.Password) > maxSourcePasswordLen:
			return nil, &commands.ParamError{Msg: fmt.Sprintf(
				"password user replikasi paling panjang %d karakter (batas SOURCE_PASSWORD MySQL)", maxSourcePasswordLen)}
		}
		if d.pins == nil {
			return nil, &commands.ParamError{Msg: fmt.Sprintf(
				"pin peran/sumber agent tidak bisa dipakai, perintah %s ditolak: agent ini tidak punya pin peran", cmd)}
		}
		if err := d.allow(cmd, p); err != nil {
			return nil, err
		}
		if err := d.checkCA(true, p.SSLCA); err != nil {
			return nil, err
		}
		h, err := d.host()
		if err != nil {
			return nil, err
		}
		// The path of mysql.startReplica (load_rule.go): muatBukaMu until the
		// receiver is started again. promoteMu keeps a repoint, a hold and a
		// promotion's lock away from the channel meanwhile (order R235).
		unlock, err := d.lockLoadOpen(ctx)
		if err != nil {
			return nil, err
		}
		defer unlock()
		d.promoteMu.Lock()
		defer d.promoteMu.Unlock()
		// Before anything below can change the server (the load rule
		// writes the stored read-only values).
		unlockChannel, ok := d.lockChannel(ctx)
		if !ok {
			return nil, &commands.ParamError{Msg: textAccountChannelBusy}
		}
		defer unlockChannel()
		if err := d.allow(cmd, p); err != nil {
			return nil, err
		}
		if err := d.heldRefusal(cmd); err != nil {
			return nil, err
		}
		if err := d.refuseForeignChannel(ctx, h, cmd); err != nil {
			return nil, err
		}
		lr, err := d.lockBeforeLoad(ctx, h, cmd)
		if err != nil {
			return nil, err
		}
		rs, err := d.changeReplicationAccount(ctx, h, p)
		if err != nil {
			d.warn("mysql replication account not changed", "user", p.User, "err", err)
			return nil, errWithWarning(err, lr.Warning)
		}
		rs.Warning = lr.Warning
		d.log("mysql replication account changed", "user", p.User, "io", rs.IORunning, "sql", rs.SQLRunning)
		return rs, nil
	})
}

// refuseOtherChannel refuses unless every channel here follows the pinned
// source: STOP and START REPLICA IO_THREAD act on every channel. It returns
// the default channel's status.
func (d *Driver) refuseOtherChannel(ctx context.Context, db *sql.DB) (*proto.ReplicaStatus, error) {
	rs, err := currentStatus(ctx, db)
	if err != nil {
		return nil, err
	}
	if rs == nil {
		return nil, &commands.ParamError{Msg: textAccountNoChannel}
	}
	host, port, ok := d.pins.Source()
	if !ok {
		return nil, &commands.ParamError{Msg: "pin peran/sumber agent tidak bisa dipakai, perintah mysql.setReplicationAccount " +
			"ditolak: sumber yang dipin tidak bisa dibaca"}
	}
	other := func(h string, p int) error {
		if strings.EqualFold(h, host) && p == port {
			return nil
		}
		return &commands.ParamError{Msg: fmt.Sprintf(textAccountOtherSource, channelSource(h, p),
			net.JoinHostPort(host, strconv.Itoa(port)))}
	}
	if err := other(rs.SourceHost, rs.SourcePort); err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, "SELECT HOST, PORT FROM performance_schema.replication_connection_configuration ORDER BY CHANNEL_NAME")
	if err != nil {
		return nil, fmt.Errorf("baca sumber kanal replikasi: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var h string
		var p int
		if err := rows.Scan(&h, &p); err != nil {
			return nil, fmt.Errorf("baca sumber kanal replikasi: %w", err)
		}
		if err := other(h, p); err != nil {
			return nil, err
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("baca sumber kanal replikasi: %w", err)
	}
	return rs, nil
}

// refuseUnappliedRelay refuses when the applier does not run and the relay
// log holds a transaction this server has not executed: CHANGE REPLICATION
// SOURCE with the receiver stopped too would discard it.
func refuseUnappliedRelay(ctx context.Context, db *sql.DB, rs *proto.ReplicaStatus) error {
	if rs.SQLRunning == "Yes" || rs.RetrievedGTID == "" {
		return nil
	}
	done, err := executed(ctx, db, rs.RetrievedGTID)
	if err != nil {
		return err
	}
	if !done {
		return &commands.ParamError{Msg: textAccountRelayUnapplied}
	}
	return nil
}

// accountQuoter is sessionQuoter on a session of db that goes back to the
// pool at once.
func accountQuoter(ctx context.Context, db *sql.DB) (func(string) string, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("buka sambungan MySQL: %w", err)
	}
	defer conn.Close()
	return sessionQuoter(ctx, conn)
}

// relayKept reports whether every transaction of fetched is still there after
// CHANGE: executed, or in the relay log of after (nil: no channel any more).
func relayKept(ctx context.Context, db *sql.DB, fetched string, after *proto.ReplicaStatus) (bool, error) {
	if fetched == "" {
		return true, nil
	}
	retrieved := ""
	if after != nil {
		retrieved = after.RetrievedGTID
	}
	var ok bool
	if err := db.QueryRowContext(ctx, "SELECT GTID_SUBSET(?, CONCAT_WS(',', @@global.gtid_executed, NULLIF(?, '')))",
		fetched, retrieved).Scan(&ok); err != nil {
		return false, fmt.Errorf("bandingkan set GTID: %w", err)
	}
	return ok, nil
}

// changeReplicationAccount sends the command's statements, each with its
// bound on the server (rule S: replicaStartDB.exec, as releaseHold's STOP
// REPLICA). The caller holds muatBukaMu, promoteMu and channelMu (from
// before the first look at the threads to after the last START) and has
// checked p.
func (d *Driver) changeReplicationAccount(ctx context.Context, h Host, p proto.SetReplicationAccountParams) (*proto.ReplicaStatus, error) {
	db, err := openAdmin(ctx, h)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rs, err := d.refuseOtherChannel(ctx, db)
	if err != nil {
		return nil, err
	}
	if err := refuseUnappliedRelay(ctx, db, rs); err != nil {
		return nil, err
	}
	wasReceiving := rs.IORunning == "Yes" || rs.IORunning == "Connecting"

	// The password is quoted for the sql_mode a new session of this pool
	// takes, as the one that sends the statement is.
	quote, err := accountQuoter(ctx, db)
	if err != nil {
		return nil, err
	}
	password := quote(p.Password)

	// Set by change: a CHANGE that was sent discarded fetched transactions,
	// and the status read after it.
	discarded := false
	var after *proto.ReplicaStatus
	// From here the receiver is started again on every way out, when it ran.
	change := func() error {
		if err := replicaStartDB.exec(ctx, db, "STOP REPLICA IO_THREAD"); err != nil {
			return fmt.Errorf("STOP REPLICA IO_THREAD: %w", err)
		}
		// Again, now that nothing more is fetched: an applier that stopped
		// since the first look leaves both threads stopped.
		now, err := currentStatus(ctx, db)
		if err != nil {
			return err
		}
		if now == nil {
			return &commands.ParamError{Msg: textAccountNoChannel}
		}
		if err := refuseUnappliedRelay(ctx, db, now); err != nil {
			return err
		}
		q := "CHANGE REPLICATION SOURCE TO SOURCE_USER = " + quote(p.User) +
			", SOURCE_PASSWORD = " + password +
			", SOURCE_SSL = 1, SOURCE_SSL_CA = " + quote(p.SSLCA) + ", SOURCE_SSL_VERIFY_SERVER_CERT = 1"
		changed := replicaStartDB.exec(ctx, db, q)
		if changed != nil {
			// A server error may quote the statement: the password is taken
			// out, and the error is not wrapped.
			msg := strings.ReplaceAll(strings.ReplaceAll(changed.Error(), password, "'***'"), p.Password, "***")
			changed = errors.New("ganti akun replikasi: " + msg)
		}
		// Looked at whatever CHANGE answered (it may have landed all the
		// same), and before START fetches anything again.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), restoreTimeout)
		defer cancel()
		after, err = currentStatus(cctx, db)
		kept := true
		if err == nil {
			kept, err = relayKept(cctx, db, now.RetrievedGTID, after)
		}
		switch {
		case err != nil && changed != nil:
			return fmt.Errorf("%w; %w", changed, err)
		case err != nil:
			return fmt.Errorf("akun replikasi sudah diganti, tetapi: %w", err)
		case !kept:
			discarded = true
			if changed != nil {
				return fmt.Errorf("%w; "+textAccountRelayDiscarded, changed)
			}
			return errors.New(textAccountRelayDiscarded)
		}
		return changed
	}
	err = change()

	start := wasReceiving || discarded || (err == nil && after != nil && after.SQLRunning == "Yes")
	if start {
		// The caller's context may be gone; a stopped receiver must not be
		// left behind for that.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), restoreTimeout)
		defer cancel()
		serr := replicaStartDB.exec(rctx, db, "START REPLICA IO_THREAD")
		switch {
		case serr != nil && err != nil:
			return nil, fmt.Errorf("%w; "+textAccountIORestartAlso, err, serr)
		case serr != nil:
			return nil, fmt.Errorf(textAccountIORestart, serr)
		}
	}
	if err != nil {
		return nil, err
	}
	rs, err = currentStatus(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("akun replikasi sudah diganti, tetapi: %w", err)
	}
	if rs == nil {
		return nil, errNotReplica
	}
	return rs, nil
}
