package mysql_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The texts of D4, word for word from the brief.
const (
	p136 = "server ini memuat transaksi yang tidak ada di master %s (%s); replikasi tidak dijalankan dan server ini tetap " +
		"ditahan. Isinya harus disalin ulang dari master: \"Resync ulang\" di halaman replika ini. Bila \"Resync ulang\" " +
		"ditolak karena master masih terkunci oleh promote, selesaikan dulu pekerjaan promote itu"
	p137 = "master %s tidak bisa dibaca (%s), jadi belum bisa dibuktikan server ini tidak memuat transaksi sendiri; " +
		"replikasi tidak dijalankan dan server ini tetap ditahan. Coba lagi sesudah master itu terjangkau"
	p138 = "replikasi server ini ditahan sesudah promote yang dibatalkan, dan panel tidak mengirim akun untuk " +
		"membandingkannya dengan master; replikasi tidak dijalankan. Perbarui panel, atau salin ulang server ini dengan " +
		"\"Resync ulang\""
	p187 = "replikasi server ini ditahan sesudah promote yang dibatalkan; perintah %s tidak dijalankan. Jalan keluarnya ada " +
		"di halaman replika ini di panel"
	p148 = "server ini ditahan dan konfigurasi replikasinya sudah tidak ada; replikasi tidak bisa dijalankan. Salin ulang " +
		"server ini dari master: \"Resync ulang\" di halaman replika ini"
	p161 = "server ini tidak terkunci penuh (%s); replikasi tidak dijalankan. Tekan \"Kunci kembali\" di halaman replika ini " +
		"dulu (bila tombol itu menunjuk ke pekerjaan promote, selesaikan di sana), lalu \"Start replika\" lagi"
	p162 = "promote sedang berjalan di server ini; replikasi tidak dijalankan. Tunggu sampai pekerjaan promote itu berakhir, " +
		"lalu tekan lagi"
	p183 = "server ini ditahan sesudah promote yang tidak tuntas (master lama %s, sejak %s) dan mungkin memuat tulisan " +
		"sendiri, jadi perintah %s ditolak supaya tulisan itu tidak hilang. Bila tulisan itu memang hendak dibuang dan " +
		"server ini dimuat ulang dari masternya, jalankan di server ini: sudo dbpanel agent set-role quarantined, lalu " +
		"ulangi pemuatan dari panel dan setujui di server ini dengan perintah sudo dbpanel agent approve yang ditampilkan " +
		"panel. Bila panel menolak pemuatan itu karena pekerjaan promotenya belum berakhir, ikuti dulu petunjuk " +
		"penolakan itu"
	p171 = "set GTID server ini atau master %s kosong atau tidak memuat GTID, jadi belum bisa dibuktikan server ini tidak " +
		"memuat transaksi sendiri; replikasi tidak dijalankan dan server ini tetap ditahan. Isinya harus disalin ulang dari " +
		"master: \"Resync ulang\" di halaman replika ini"
	// P225 to P227: texts of this task beyond the brief.
	// p225 is P225 around its details (%s): p225Lead + details + p225Tail.
	p225Lead = "Server ini ditahan, tetapi catatan tahannya tidak bisa ditulis, jadi penahanan ini hanya diingat agent yang " +
		"sedang berjalan: bila agent dinyalakan ulang sebelum catatan itu tertulis, jangan tekan \"Start replika\", tetapi " +
		"salin ulang server ini dengan \"Resync ulang\" di halaman replika ini. Rinciannya: "
	p225Tail = ". MySQL server ini sudah diatur agar tidak menjalankan replikasi sendiri saat dinyalakan ulang " +
		"(skip_replica_start tersimpan ON); jangan hapus nilai itu selama catatan tahan belum tertulis. Agent mencoba " +
		"menulis catatan itu lagi di tiap putaran penjaga; perbaiki penyebabnya di server ini (%s; direktori %s). Bila " +
		"agent dinyalakan ulang sebelum catatan itu tertulis, skip_replica_start tetap tersimpan ON sampai administrator " +
		"MySQL menghapusnya dengan RESET PERSIST skip_replica_start sesudah server ini disalin ulang"
	p229 = "server ini ditahan saat perintah mysql.startReplica berjalan, jadi replikasi dihentikan lagi dan server ini " +
		"tetap ditahan. Jalan keluarnya ada di halaman replika ini di panel"
	p227 = "server ini ditahan dan tidak punya sumber replikasi yang dipin, jadi master untuk pembanding tidak bisa " +
		"dipastikan; replikasi tidak dijalankan dan server ini tetap ditahan. Pin sumbernya dulu di server ini: sudo " +
		"dbpanel agent set-source <host:port>, lalu tekan \"Start replika\" lagi"
)

// heldSource is the account a panel sends for the proof, for the pinned
// source promotingSource.
func heldSource() *proto.PeerCred {
	return &proto.PeerCred{Host: "10.0.0.1", Port: 3306, User: "dbpanel_cek", Password: "rahasia"}
}

// dispatch sends cmd with params through the rig's registry.
func (r *holdRig) dispatch(cmd string, params any) proto.Response {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	return r.reg.Dispatch(ctx, proto.Request{ID: "1", Cmd: cmd, Params: mustJSON(r.t, verified(r.t, r.d.Host, params))})
}

// writeHold writes a hold record (restore, promotingSource, holdMarkerAt).
func (r *holdRig) writeHold() {
	r.t.Helper()
	if err := r.p.WriteHold(mysql.Hold{OldSource: promotingSource, At: holdMarkerAt, Cause: mysql.HoldCauseRestore}); err != nil {
		r.t.Fatal(err)
	}
}

// brokenHold makes the hold record unreadable.
func brokenHold(t *testing.T, dir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, mysql.HoldFile), []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// wantText fails unless resp is refused with exactly want.
func wantText(t *testing.T, what string, resp proto.Response, want string) {
	t.Helper()
	if resp.OK || respText(resp) != want {
		t.Errorf("%s = ok %v,\n%q\nwant\n%q", what, resp.OK, respText(resp), want)
	}
}

// startCmds is every command of D4 Step 2 (a) that starts replication and
// is subject to the hold, with parameters that pass its own checks.
var startCmds = []struct {
	cmd    string
	params any
}{
	{"mysql.startReplica", nil},
	{"mysql.startUntil", proto.StartUntilParams{GTIDSet: "3e11fa47-71ca-11e1-9e33-c80aa9429562:1-5", TimeoutSec: 10}},
	{"mysql.setReplicationFilter", proto.ReplicationFilterParams{Databases: []string{"toko"}}},
}

// TestHeldRefusesEveryReplicationStart: on a held server (replica or
// unassigned pin, hold record readable or not, no promote record) each
// command that starts replication is refused, word for word, without
// opening MySQL; mysql.repoint, mysql.promote and mysql.stopReplica are
// not refused by the hold.
func TestHeldRefusesEveryReplicationStart(t *testing.T) {
	for _, role := range []string{"replica", "unassigned"} {
		for _, readable := range []bool{true, false} {
			r := newHoldRig(t, role)
			r.start()
			if readable {
				r.writeHold()
			} else {
				brokenHold(t, r.dir)
			}
			bp, bh := r.files()
			for _, c := range startCmds {
				want := fmt.Sprintf(p187, c.cmd)
				if c.cmd == "mysql.startReplica" {
					want = p138
				}
				wantText(t, fmt.Sprintf("%s, readable %v: %s", role, readable, c.cmd), r.dispatch(c.cmd, c.params), want)
			}
			if n := r.h.opened.Load(); n != 0 || len(r.fake.Take()) != 0 {
				t.Errorf("%s, readable %v: MySQL opened %d times", role, readable, n)
			}
			if ap, ah := r.files(); ap != bp || ah != bh {
				t.Errorf("%s, readable %v: records changed", role, readable)
			}
			if role != "replica" {
				continue
			}
			// Not refused by the hold (they fail later, on the fake MySQL).
			for cmd, params := range map[string]any{
				"mysql.repoint": proto.RepointParams{NewMaster: proto.PeerCred{Host: "10.0.0.2", Port: 3306,
					User: "dbpanel_cek", Password: "x"}, ReplUser: "dbpanel_r12_4fa19c03", ReplPassword: "x"},
				"mysql.stopReplica": nil,
				"mysql.promote": proto.PromoteParams{Mode: proto.PromoteEmergency, OldSource: *heldSource(),
					ReplPassword: "baru-rahasia"},
			} {
				if txt := respText(r.dispatch(cmd, params)); strings.Contains(txt, "ditahan") {
					t.Errorf("%s refused by the hold: %q", cmd, txt)
				}
				if err := r.d.HeldRefusal("x"); err == nil {
					t.Error("HeldRefusal nil on a held server")
				}
			}
		}
	}
	// Not held: nothing refused by the hold.
	r := newHoldRig(t, "replica")
	r.start()
	if err := r.d.HeldRefusal("mysql.startUntil"); err != nil {
		t.Errorf("not held: %v", err)
	}
}

// TestStartReplicaOnHeldGoesToProofNotP107 (R114 item 1 (a)): with a
// readable hold record and a readable promote record, mysql.startReplica
// goes to the proof (here its row 2 answers, a promote request pending;
// without an account its row 1); without a hold record P107 as today; an
// unreadable promote record P108 as today.
func TestStartReplicaOnHeldGoesToProofNotP107(t *testing.T) {
	r := newHoldRig(t, "replica")
	r.lockedMySQL()
	r.start()
	r.marker()
	r.writeHold()
	release := r.d.HoldPromoteRequest()
	wantText(t, "both records, account", r.dispatch("mysql.startReplica", proto.StartReplicaParams{Source: heldSource()}), p162)
	release()
	wantText(t, "both records, no account", r.dispatch("mysql.startReplica", nil), p138)

	if err := r.p.ClearHold(); err != nil {
		t.Fatal(err)
	}
	wantText(t, "promote record only", r.dispatch("mysql.startReplica", proto.StartReplicaParams{Source: heldSource()}),
		fmt.Sprintf(p182, promotingSource, holdMarkerAt.Format(time.RFC3339), "mysql.startReplica"))

	r.writeHold()
	if err := os.WriteFile(filepath.Join(r.dir, mysql.PromotingFile), []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, merr := r.p.ReadPromoting()
	wantText(t, "promote record unreadable", r.dispatch("mysql.startReplica", proto.StartReplicaParams{Source: heldSource()}),
		p184(merr, "perintah "+"mysql.startReplica", r.dir))
}

// TestHeldPromoteRecordRefusesLoadsWithP183 (R114 item 1 (b)): every
// other command of promotingGuarded on a server holding both records is
// refused with P183 (the hold's old master and time).
func TestHeldPromoteRecordRefusesLoadsWithP183(t *testing.T) {
	r := newHoldRig(t, "replica")
	r.start()
	r.marker()
	if err := r.p.WriteHold(mysql.Hold{OldSource: "10.0.0.7:3306", At: holdMarkerAt.Add(time.Hour), Cause: mysql.HoldCauseFound}); err != nil {
		t.Fatal(err)
	}
	for cmd, params := range map[string]any{
		"mysql.dropDatabases":        proto.DropDatabasesParams{Databases: []string{"toko"}},
		"mysql.dumpFrom":             proto.SnapshotParams{Host: "10.0.0.1", Port: 3306},
		"mysql.cloneFrom":            proto.SnapshotParams{Host: "10.0.0.1", Port: 3306},
		"mysql.configureReplication": proto.ReplicationSourceParams{Host: "10.0.0.1", Port: 3306},
		"mysql.resetReplica":         nil,
		"mysql.startUntil":           startCmds[1].params,
		"mysql.setReplicationFilter": startCmds[2].params,
		"mysql.releaseRole":          nil,

		"mysql.setReplicationAccount": accountParams("/var/lib/mysql/dbpanel-tls/mysql-ca.crt"),
	} {
		want := fmt.Sprintf(p183, "10.0.0.7:3306", holdMarkerAt.Add(time.Hour).Format(time.RFC3339), cmd)
		if err := r.d.Pins().Allow(cmd, params); err == nil || err.Error() != want {
			t.Errorf("%s: %v\nwant %q", cmd, err, want)
		}
	}
	if err := r.d.Pins().AllowRestart(); err == nil || !strings.Contains(err.Error(), "server ini ditahan sesudah promote yang tidak tuntas") {
		t.Errorf("mysql.restart: %v; want P183", err)
	}
}

// TestReleaseHoldSourceMustBePinned: an account for another source than
// the pinned one is refused by the source pin, before MySQL is opened.
func TestReleaseHoldSourceMustBePinned(t *testing.T) {
	r := newHoldRig(t, "replica")
	r.start()
	r.writeHold()
	other := heldSource()
	other.Host = "10.0.0.9"
	resp := r.dispatch("mysql.startReplica", proto.StartReplicaParams{Source: other})
	wantText(t, "another source", resp, "server ini dipin mengikuti sumber 10.0.0.1:3306; perintah mysql.startReplica ke "+
		"10.0.0.9:3306 ditolak. Untuk mengubah sumber jalankan di server ini: sudo dbpanel agent set-source <host:port>")
	if n := r.h.opened.Load(); n != 0 {
		t.Errorf("MySQL opened %d times", n)
	}
}

// TestGuardStopsReplicationOnHeld: on a held replica pin (record readable
// or not), replication found running in any way is stopped; stopped
// replication, no channel, or no hold: nothing sent.
func TestGuardStopsReplicationOnHeld(t *testing.T) {
	for _, ch := range []proto.ReplicaStatus{
		{IORunning: "Yes", SQLRunning: "Yes"}, {IORunning: "Connecting", SQLRunning: "Yes"},
		{IORunning: "No", SQLRunning: "Yes"}, {IORunning: "Yes", SQLRunning: "No"},
	} {
		for _, readable := range []bool{true, false} {
			r := newHoldRig(t, "replica")
			r.start()
			if readable {
				r.writeHold()
			} else {
				brokenHold(t, r.dir)
			}
			c := ch
			r.fake.Channel = &c
			r.fake.Take()
			r.d.GuardHeld(context.Background(), r.h)
			if got := r.fake.Take(); !slices.Contains(got, "STOP REPLICA") {
				t.Errorf("%s/%s, readable %v: MySQL saw %q; want STOP REPLICA", ch.IORunning, ch.SQLRunning, readable, got)
			}
		}
	}
	// A whole guard round (GuardTick) stops it too: TestHeldRealMysqld.
	for name, setup := range map[string]func(r *holdRig){
		"stopped":    func(r *holdRig) { r.fake.Channel = &proto.ReplicaStatus{IORunning: "No", SQLRunning: "No"} },
		"no channel": func(r *holdRig) {},
		"not held":   func(r *holdRig) { r.fake.Channel = &proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes"} },
	} {
		r := newHoldRig(t, "replica")
		r.start()
		if name != "not held" {
			r.writeHold()
		}
		setup(r)
		r.fake.Take()
		r.d.GuardHeld(context.Background(), r.h)
		if got := r.fake.Take(); slices.Contains(got, "STOP REPLICA") {
			t.Errorf("%s: MySQL saw %q", name, got)
		}
	}
}

// TestGuardLeavesHeldAloneWhilePromotePending: a promote request pending:
// the held replica's running replication is left to the promote.
func TestGuardLeavesHeldAloneWhilePromotePending(t *testing.T) {
	r := newHoldRig(t, "replica")
	r.start()
	r.writeHold()
	r.fake.Channel = &proto.ReplicaStatus{IORunning: "No", SQLRunning: "Yes"}
	release := r.d.HoldPromoteRequest()
	r.fake.Take()
	r.d.GuardHeld(context.Background(), r.h)
	if got := r.fake.Take(); slices.Contains(got, "STOP REPLICA") {
		t.Errorf("promote pending: MySQL saw %q", got)
	}
	release()
	r.d.GuardHeld(context.Background(), r.h)
	if got := r.fake.Take(); !slices.Contains(got, "STOP REPLICA") {
		t.Errorf("request ended: MySQL saw %q; want STOP REPLICA", got)
	}
}

// TestHeldNothingOnMasterOrQuarantined (R115/B2): on a master or a
// quarantined pin heldRefusal is nil and guardHeld sends nothing, the
// hold record stays on file; on a quarantined pin the load commands reach
// the strict gate.
func TestHeldNothingOnMasterOrQuarantined(t *testing.T) {
	for _, role := range []string{"master", "quarantined"} {
		r := newHoldRig(t, role)
		r.start()
		r.marker()
		r.writeHold()
		bp, bh := r.files()
		for _, c := range startCmds {
			if err := r.d.HeldRefusal(c.cmd); err != nil {
				t.Errorf("%s: HeldRefusal(%s) = %v", role, c.cmd, err)
			}
		}
		r.fake.Channel = &proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes"}
		r.fake.Take()
		r.d.GuardHeld(context.Background(), r.h)
		if got := r.fake.Take(); len(got) != 0 || r.h.opened.Load() != 0 {
			t.Errorf("%s: guardHeld sent %q", role, got)
		}
		if ap, ah := r.files(); ap != bp || ah != bh {
			t.Errorf("%s: records changed", role)
		}
		if role == "quarantined" {
			for cmd, params := range map[string]any{
				"mysql.dropDatabases": proto.DropDatabasesParams{Databases: []string{"toko"}},
				"mysql.dumpFrom":      proto.SnapshotParams{Host: "10.0.0.1", Port: 3306},
				"mysql.startReplica":  proto.StartReplicaParams{Source: heldSource()},
			} {
				wantLocalRefusal(t, "quarantined "+cmd, r.dispatch(cmd, params), "sudo dbpanel agent approve")
			}
		}
	}
}

// TestHeldExitNamedByTextsWorks (Review Focus 1): each exit the texts name
// is a command that works in its state. Without a promote record nothing
// of "Resync ulang" is refused by the hold and "Start replika" with the
// account goes to the proof. With one, the load is P183; after set-role
// quarantined it reaches the strict gate with both records kept; after
// set-role replica (P57's undo) P183 again, and "Start replika" goes to
// the proof.
func TestHeldExitNamedByTextsWorks(t *testing.T) {
	snap := proto.SnapshotParams{Host: "10.0.0.1", Port: 3306, User: "dbpanel_dump", Password: "x"}
	loads := map[string]any{
		"mysql.dropDatabases":        proto.DropDatabasesParams{Databases: []string{"toko"}},
		"mysql.dumpFrom":             snap,
		"mysql.cloneFrom":            snap,
		"mysql.configureReplication": proto.ReplicationSourceParams{Host: "10.0.0.1", Port: 3306, User: "dbpanel_cek", Password: "x"},
	}
	proof := func(r *holdRig, what string) {
		t.Helper()
		release := r.d.HoldPromoteRequest()
		defer release()
		wantText(t, what+": Start replika with the account", r.dispatch("mysql.startReplica",
			proto.StartReplicaParams{Source: heldSource()}), p162)
	}
	t.Run("no promote record", func(t *testing.T) {
		r := newHoldRig(t, "replica")
		r.lockedMySQL()
		r.start()
		r.writeHold()
		for cmd, params := range loads {
			if err := r.d.Pins().Allow(cmd, params); err != nil {
				t.Errorf("%s refused: %v", cmd, err)
			}
			if txt := respText(r.dispatch(cmd, params)); strings.Contains(txt, "ditahan") || strings.Contains(txt, "catatan promote") {
				t.Errorf("%s refused by a record: %q", cmd, txt)
			}
		}
		proof(r, "no promote record")
	})
	t.Run("promote record", func(t *testing.T) {
		r := newHoldRig(t, "replica")
		r.lockedMySQL()
		r.start()
		r.marker()
		r.writeHold()
		bp, bh := r.files()
		for cmd, params := range loads {
			wantText(t, cmd, r.dispatch(cmd, params), fmt.Sprintf(p183, promotingSource, holdMarkerAt.Format(time.RFC3339), cmd))
		}
		cli := mustPins(t, r.dir)
		if err := cli.SetRole("quarantined"); err != nil {
			t.Fatal(err)
		}
		for cmd, params := range loads {
			wantLocalRefusal(t, "quarantined "+cmd, r.dispatch(cmd, params), "sudo dbpanel agent approve")
		}
		if ap, ah := r.files(); ap != bp || ah != bh {
			t.Errorf("after set-role quarantined: records changed")
		}
		if err := cli.SetRole("replica"); err != nil {
			t.Fatal(err)
		}
		for cmd, params := range loads {
			wantText(t, "back to replica: "+cmd, r.dispatch(cmd, params),
				fmt.Sprintf(p183, promotingSource, holdMarkerAt.Format(time.RFC3339), cmd))
		}
		proof(r, "back to replica")
	})
}

// heldOne is one real MySQL held under promotingSource: a replication
// channel to a dead source (stopped), both flags ON, a hold record; the
// driver's registry in rig.
type heldOne struct {
	*pinRig
	inst *testmysql.Instance
	db   *sql.DB
	dir  string
	own  string // this server's set after its own transaction
}

func newHeldOne(t *testing.T, source string) *heldOne {
	t.Helper()
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	execAll(t, db, "CREATE DATABASE eigen",
		"CHANGE REPLICATION SOURCE TO SOURCE_HOST = '127.0.0.1', SOURCE_PORT = 1, SOURCE_USER = 'x', SOURCE_PASSWORD = 'y'",
		"SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON")
	dir := pinDir(t, "replica", source)
	if err := mustPins(t, dir).WriteHold(mysql.Hold{OldSource: promotingSource, At: holdMarkerAt, Cause: mysql.HoldCauseRestore}); err != nil {
		t.Fatal(err)
	}
	h := &heldOne{pinRig: newPinRig(t, inst.Host(), dir), inst: inst, db: db, dir: dir}
	var own string
	if err := db.QueryRow("SELECT GTID_SUBTRACT(@@global.gtid_executed, '')").Scan(&own); err != nil {
		t.Fatal(err)
	}
	h.own = strings.ReplaceAll(own, "\n", "")
	return h
}

// stillHeld checks a refused proof left both records (bp, bh) and sent no
// START REPLICA.
func (h *heldOne) stillHeld(what, bp, bh string) {
	h.t.Helper()
	if ap, ah := pinFile(h.t, h.dir, mysql.PromotingFile), pinFile(h.t, h.dir, mysql.HoldFile); ap != bp || ah != bh || ah == "" {
		h.t.Errorf("%s: records changed: promoting %q -> %q, hold %q -> %q", what, bp, ap, bh, ah)
	}
	var n int
	if err := h.db.QueryRow(`SELECT COUNT(*) FROM performance_schema.replication_connection_status
		WHERE SERVICE_STATE <> 'OFF'`).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	var m int
	if err := h.db.QueryRow(`SELECT COUNT(*) FROM performance_schema.replication_applier_status
		WHERE SERVICE_STATE <> 'OFF'`).Scan(&m); err != nil {
		h.t.Fatal(err)
	}
	if n+m != 0 {
		h.t.Errorf("%s: replication threads started (%d receiver, %d applier)", what, n, m)
	}
}

// TestReleaseHoldMatrix: the proof's seven rows refuse in their order,
// the first that holds answering, word for word; each leaves both records
// and starts nothing. All seven fail at the start; they are put right
// one at a time from the top.
func TestReleaseHoldMatrix(t *testing.T) {
	h := newHeldOne(t, promotingSource)
	if err := mustPins(t, h.dir).WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: promotingSource,
		At: holdMarkerAt}); err != nil {
		t.Fatal(err)
	}
	bp, bh := pinFile(t, h.dir, mysql.PromotingFile), pinFile(t, h.dir, mysql.HoldFile)
	var peer atomic.Value
	peer.Store(mysql.PeerState{Err: "dial tcp 10.0.0.1:3306: i/o timeout"})
	t.Cleanup(mysql.SetReadPeer(func(context.Context, proto.PeerCred, time.Duration) mysql.PeerState {
		return peer.Load().(mysql.PeerState)
	}))
	// Every row fails: no channel, both flags OFF, the master unreadable,
	// an own transaction (eigen).
	execAll(t, h.db, "SET GLOBAL super_read_only = OFF", "RESET REPLICA ALL", "SET GLOBAL read_only = OFF")
	withSource := proto.StartReplicaParams{Source: heldSource()}
	step := func(what string, params any, want string) {
		t.Helper()
		wantText(t, what, h.dispatch("mysql.startReplica", params), want)
		h.stillHeld(what, bp, bh)
	}
	step("1 no account", nil, p138)
	release := h.d.HoldPromoteRequest()
	step("2 promote pending", withSource, p162)
	release()
	step("3 no channel", withSource, p148)
	execAll(t, h.db, "CHANGE REPLICATION SOURCE TO SOURCE_HOST = '127.0.0.1', SOURCE_PORT = 1, SOURCE_USER = 'x', SOURCE_PASSWORD = 'y'")
	step("4 both OFF", withSource, fmt.Sprintf(p161, "read_only=OFF, super_read_only=OFF"))
	execAll(t, h.db, "SET GLOBAL read_only = ON")
	step("4 super_read_only OFF", withSource, fmt.Sprintf(p161, "read_only=ON, super_read_only=OFF"))
	execAll(t, h.db, "SET GLOBAL super_read_only = ON")
	step("5 master unreadable", withSource, fmt.Sprintf(p137, promotingSource, "dial tcp 10.0.0.1:3306: i/o timeout"))
	peer.Store(mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true})
	step("6 master's set empty", withSource, fmt.Sprintf(p171, promotingSource))
	masterSet := "3e11fa47-71ca-11e1-9e33-c80aa9429562:1-3"
	peer.Store(mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true, GTIDExecuted: masterSet})
	if h.own == "" {
		t.Fatal("no own transaction")
	}
	step("7 own transactions", withSource, fmt.Sprintf(p136, promotingSource, h.own))
}

// TestReleaseHoldOwnSetEmpty: this server's set holding no GTID is row 6
// too (P171).
func TestReleaseHoldOwnSetEmpty(t *testing.T) {
	h := newHeldOne(t, promotingSource)
	execAll(t, h.db, "SET GLOBAL super_read_only = OFF", resetStatement(t, h.db), "SET GLOBAL super_read_only = ON")
	bh := pinFile(t, h.dir, mysql.HoldFile)
	t.Cleanup(mysql.SetReadPeer(func(context.Context, proto.PeerCred, time.Duration) mysql.PeerState {
		return mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true, GTIDExecuted: "3e11fa47-71ca-11e1-9e33-c80aa9429562:1-3"}
	}))
	wantText(t, "own set empty", h.dispatch("mysql.startReplica", proto.StartReplicaParams{Source: heldSource()}),
		fmt.Sprintf(p171, promotingSource))
	h.stillHeld("own set empty", "", bh)
}

// TestReleaseHoldNoSourcePin: a held server without a source pin is
// refused at row 5 with P227, before the master is read.
func TestReleaseHoldNoSourcePin(t *testing.T) {
	h := newHeldOne(t, "")
	bh := pinFile(t, h.dir, mysql.HoldFile)
	reads := 0
	t.Cleanup(mysql.SetReadPeer(func(context.Context, proto.PeerCred, time.Duration) mysql.PeerState {
		reads++
		return mysql.PeerState{}
	}))
	wantText(t, "no source pin", h.dispatch("mysql.startReplica", proto.StartReplicaParams{Source: heldSource()}), p227)
	h.stillHeld("no source pin", "", bh)
	if reads != 0 {
		t.Errorf("the master was read %d times", reads)
	}
}

// TestReleaseHoldReadsRecordedAddress: the pinned master is read at its
// recorded verified address, its name kept for TLS.
func TestReleaseHoldReadsRecordedAddress(t *testing.T) {
	h := newHeldOne(t, "db-master.test:3306")
	path := filepath.Join(h.dir, mysql.SourceAddrFile)
	if err := os.WriteFile(path, []byte("127.0.0.9\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	var got []proto.PeerCred
	t.Cleanup(mysql.SetReadPeer(func(_ context.Context, c proto.PeerCred, _ time.Duration) mysql.PeerState {
		got = append(got, c)
		return mysql.PeerState{Err: "dial tcp 127.0.0.9:3306: connect: connection refused"}
	}))
	src := proto.PeerCred{Host: "db-master.test", Port: 3306, User: "dbpanel_cek", Password: "rahasia"}
	wantText(t, "recorded address", h.dispatch("mysql.startReplica", proto.StartReplicaParams{Source: &src}),
		fmt.Sprintf(p137, "db-master.test:3306", "dial tcp 127.0.0.9:3306: connect: connection refused"))
	if len(got) != 1 || got[0].Host != "127.0.0.9" || got[0].ServerName != "db-master.test" || got[0].Port != 3306 ||
		got[0].User != "dbpanel_cek" || got[0].Password != "rahasia" {
		t.Errorf("read %+v; want 127.0.0.9:3306 as db-master.test with the account sent", got)
	}
}

// TestReleaseHoldClearsBothThenStarts: the proof passes; both records
// are still there when it does, then go, then START REPLICA runs and the
// answer carries HoldReleased. When the records cannot be removed,
// nothing is started.
func TestReleaseHoldClearsBothThenStarts(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.rdb, "STOP REPLICA")
	if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: r.source, At: holdMarkerAt}); err != nil {
		t.Fatal(err)
	}
	if err := r.d.Pins().WriteHold(mysql.Hold{OldSource: r.source, At: holdMarkerAt, Cause: mysql.HoldCauseRestore}); err != nil {
		t.Fatal(err)
	}
	var atProof string
	exists := func(name string) bool {
		_, err := os.Stat(filepath.Join(r.dir, name))
		return err == nil
	}
	t.Cleanup(mysql.SetHoldReleaseHook(func(stage string) {
		atProof = fmt.Sprintf("%s; promoting %v, hold %v", replState(t, r.rdb), exists(mysql.PromotingFile), exists(mysql.HoldFile))
	}))
	src := r.params(proto.PromoteEmergency).OldSource
	rs := decode[proto.ReplicaStatus](t, r.dispatch("mysql.startReplica", proto.StartReplicaParams{Source: &src}))
	if atProof != "receiver OFF, applier OFF; promoting true, hold true" {
		t.Errorf("at the proof: %s", atProof)
	}
	if !rs.HoldReleased || rs.SQLRunning != "Yes" {
		t.Errorf("answer %+v; want HoldReleased, running", rs)
	}
	if pr, h := pinFile(t, r.dir, mysql.PromotingFile), pinFile(t, r.dir, mysql.HoldFile); pr != "" || h != "" {
		t.Errorf("after the proof: promoting %q, hold %q; want both gone", pr, h)
	}
	waitReplState(t, r.rdb, "receiver ON, applier ON")
	// Not held any more: a plain start, without HoldReleased.
	rs = decode[proto.ReplicaStatus](t, r.dispatch("mysql.startReplica", nil))
	if rs.HoldReleased {
		t.Error("HoldReleased on a server that was not held")
	}

	// The records cannot be removed (the hold record is a directory that
	// is not empty: unreadable, so held): nothing started.
	execAll(t, r.rdb, "STOP REPLICA")
	hp := filepath.Join(r.dir, mysql.HoldFile)
	if err := os.MkdirAll(filepath.Join(hp, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(hp) })
	resp := r.dispatch("mysql.startReplica", proto.StartReplicaParams{Source: &src})
	if resp.OK || !strings.Contains(respText(resp), "catatan tahan gagal dihapus") {
		t.Errorf("records not removable: ok %v, %q", resp.OK, respText(resp))
	}
	time.Sleep(time.Second)
	if got := replState(t, r.rdb); got != "receiver OFF, applier OFF" {
		t.Errorf("records not removable: replication %s; want stopped", got)
	}
}

// TestHeldWithoutMarkerStartReplicaRefused (D3's
// TestHeldWithoutMarkerStartReplicaRunsToday turned): the held candidate
// with its hold record, with or without a promote record: without the
// account P138; with it the proof (here the old master unreadable, then
// its own transaction).
func TestHeldWithoutMarkerStartReplicaRefused(t *testing.T) {
	r := heldWithoutMarker(t)
	src := r.params(proto.PromoteEmergency).OldSource
	at := time.Now().UTC().Truncate(time.Second)
	if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: r.source, At: at}); err != nil {
		t.Fatal(err)
	}
	wantText(t, "with a promote record, no account", r.dispatch("mysql.startReplica", nil), p138)
	if err := r.d.Pins().ClearPromoting(); err != nil {
		t.Fatal(err)
	}
	wantText(t, "no account", r.dispatch("mysql.startReplica", nil), p138)
	wantText(t, "account, old master unread", r.dispatch("mysql.startReplica", proto.StartReplicaParams{Source: &src}),
		fmt.Sprintf(p137, r.source, "dial tcp 127.0.0.1:3306: connect: connection refused"))
	var errant string
	if err := r.rdb.QueryRow("SELECT GTID_SUBTRACT(@@global.gtid_executed, ?)", gtidExecuted(t, r.mdb)).Scan(&errant); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mysql.SetReadPeer(func(ctx context.Context, c proto.PeerCred, d time.Duration) mysql.PeerState {
		return mysql.ReadPeer(ctx, c, d)
	}))
	wantText(t, "account, own transaction", r.dispatch("mysql.startReplica", proto.StartReplicaParams{Source: &src}),
		fmt.Sprintf(p136, r.source, strings.ReplaceAll(errant, "\n", "")))
	if got := replState(t, r.rdb); got != "receiver OFF, applier OFF" {
		t.Errorf("replication %s; want stopped", got)
	}
}

// TestHeldQuarantinedStartReplicaSkipsProof (R117/R2): on a quarantined
// pin with both records, mysql.startReplica with the account reaches the
// strict gate; once root approved, it runs START REPLICA as today: no
// read of the master, no HoldReleased, both records byte for byte.
func TestHeldQuarantinedStartReplicaSkipsProof(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.rdb, "STOP REPLICA")
	if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: r.source, At: holdMarkerAt}); err != nil {
		t.Fatal(err)
	}
	if err := r.d.Pins().WriteHold(mysql.Hold{OldSource: r.source, At: holdMarkerAt, Cause: mysql.HoldCauseFound}); err != nil {
		t.Fatal(err)
	}
	if err := mustPins(t, r.dir).SetRole("quarantined"); err != nil {
		t.Fatal(err)
	}
	bp, bh := pinFile(t, r.dir, mysql.PromotingFile), pinFile(t, r.dir, mysql.HoldFile)
	reads := 0
	t.Cleanup(mysql.SetReadPeer(func(context.Context, proto.PeerCred, time.Duration) mysql.PeerState {
		reads++
		return mysql.PeerState{}
	}))
	src := r.params(proto.PromoteEmergency).OldSource
	wantLocalRefusal(t, "quarantined, not approved", r.dispatch("mysql.startReplica", proto.StartReplicaParams{Source: &src}),
		"sudo dbpanel agent approve")
	approveRebuild(t, r.dir, r.source)
	rs := decode[proto.ReplicaStatus](t, r.dispatch("mysql.startReplica", proto.StartReplicaParams{Source: &src}))
	if rs.HoldReleased || rs.SQLRunning != "Yes" {
		t.Errorf("answer %+v; want running without HoldReleased", rs)
	}
	if reads != 0 {
		t.Errorf("the master was read %d times", reads)
	}
	if ap, ah := pinFile(t, r.dir, mysql.PromotingFile), pinFile(t, r.dir, mysql.HoldFile); ap != bp || ah != bh {
		t.Errorf("records changed: promoting %q -> %q, hold %q -> %q", bp, ap, bh, ah)
	}
}

// heldRepoint is a repoint rig whose C holds a hold record and a promote
// record; it returns their bytes.
func heldRepoint(t *testing.T, r *repointRig) (bp, bh string) {
	t.Helper()
	p := mustPins(t, r.dir)
	if err := p.WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: r.source, At: holdMarkerAt}); err != nil {
		t.Fatal(err)
	}
	if err := p.WriteHold(mysql.Hold{OldSource: r.source, At: holdMarkerAt, Cause: mysql.HoldCauseFound}); err != nil {
		t.Fatal(err)
	}
	return pinFile(t, r.dir, mysql.PromotingFile), pinFile(t, r.dir, mysql.HoldFile)
}

// TestRepointOnHeldClearsBothWhenNoDiff: a repoint whose own check finds
// nothing this replica holds that the new master lacks ends the hold
// (both records) and runs replication to the new master.
func TestRepointOnHeldClearsBothWhenNoDiff(t *testing.T) {
	r := newRepointRig(t, nil)
	execAll(t, r.cdb, "STOP REPLICA")
	heldRepoint(t, r)
	r.lockA()
	r.promoteB()
	res := decode[proto.RepointResult](t, r.dispatch("mysql.repoint", r.params()))
	if !res.IORunning || res.NeedsRebuild {
		t.Fatalf("repoint = %+v", res)
	}
	if pr, h := pinFile(t, r.dir, mysql.PromotingFile), pinFile(t, r.dir, mysql.HoldFile); pr != "" || h != "" {
		t.Errorf("after the repoint: promoting %q, hold %q; want both gone", pr, h)
	}
	if got := r.channelSource(); got != r.bKey() {
		t.Errorf("channel points at %s, want %s", got, r.bKey())
	}
}

// TestRepointOnHeldKeepsBothOnDiff: with a transaction the new master
// lacks, the repoint answers NeedsRebuild as today, both records stay,
// and the old channel is not run again (it ran before).
func TestRepointOnHeldKeepsBothOnDiff(t *testing.T) {
	r := newRepointRig(t, nil)
	t.Cleanup(mysql.SetProbeSpacing(10 * time.Millisecond))
	execAll(t, r.cdb, "SET GLOBAL super_read_only = OFF", "INSERT INTO toko.t VALUES (99)", "SET GLOBAL super_read_only = ON")
	bp, bh := heldRepoint(t, r)
	r.promoteB()
	r.a.Stop(t)
	res := decode[proto.RepointResult](t, r.dispatch("mysql.repoint", r.params()))
	if !res.NeedsRebuild || res.Errant != r.cUUID+":1" {
		t.Fatalf("repoint = %+v; want needs rebuild", res)
	}
	if ap, ah := pinFile(t, r.dir, mysql.PromotingFile), pinFile(t, r.dir, mysql.HoldFile); ap != bp || ah != bh {
		t.Errorf("records changed: promoting %q -> %q, hold %q -> %q", bp, ap, bh, ah)
	}
	time.Sleep(time.Second)
	if state := applierState(t, r.cdb); state != "OFF" {
		t.Errorf("applier after the errant answer = %s, want OFF (held)", state)
	}
}

// TestRepointFailureDoesNotRestartOldChannelOnHeld: a repoint that fails
// after it stopped replication (the CA cannot be stored) does not run the
// old channel again on a held server; both records stay.
func TestRepointFailureDoesNotRestartOldChannelOnHeld(t *testing.T) {
	m := testMySQLCA(t)
	r := newRepointRig(t, nil)
	bp, bh := heldRepoint(t, r)
	r.lockA()
	r.promoteB()
	dir := mysql.TLSDir(r.c.Host().Layout())
	t.Cleanup(mysql.SetRepointHook(func(stage string) {
		if stage != "after-errant-check" {
			return
		}
		if _, err := os.Stat(dir); err == nil {
			if err := os.Rename(dir, dir+".moved"); err != nil {
				t.Error(err)
			}
		}
		if err := os.WriteFile(dir, []byte("not a directory"), 0o600); err != nil {
			t.Error(err)
		}
	}))
	p := r.params()
	p.Verify, p.CAPEM = true, string(m.CAPEM())
	resp := r.dispatch("mysql.repoint", p)
	if resp.OK {
		t.Fatalf("repoint = ok; want the CA failure")
	}
	t.Logf("repoint: %q", respText(resp))
	time.Sleep(time.Second)
	if state := applierState(t, r.cdb); state != "OFF" {
		t.Errorf("applier after the failed repoint = %s, want OFF (held)", state)
	}
	if got := r.channelSource(); got != r.source {
		t.Errorf("channel points at %s, want %s", got, r.source)
	}
	if ap, ah := pinFile(t, r.dir, mysql.PromotingFile), pinFile(t, r.dir, mysql.HoldFile); ap != bp || ah != bh {
		t.Errorf("records changed: promoting %q -> %q, hold %q -> %q", bp, ap, bh, ah)
	}
}

// TestPromoteOnHeldWithRunningReplicationKeepsHold (R140 M2): a held
// replica (no promote record) whose replication runs, an emergency
// promote cancelled with the old master unreadable: the hold counts like
// an earlier run's marker, so the restore does not trust the running
// replication: the hold stays and replication is not started.
func TestPromoteOnHeldWithRunningReplicationKeepsHold(t *testing.T) {
	r := formerMasterRig(t)
	unread := mysql.PeerState{Err: "dial tcp 127.0.0.1:3306: connect: connection refused"}
	t.Cleanup(mysql.SetReadPeer(func(context.Context, proto.PeerCred, time.Duration) mysql.PeerState { return unread }))
	if err := r.d.Pins().WriteHold(mysql.Hold{OldSource: r.source, At: holdMarkerAt, Cause: mysql.HoldCauseRestore}); err != nil {
		t.Fatal(err)
	}
	r.masterDown()
	waitReplState(t, r.rdb, "receiver CONNECTING, applier ON")
	d := emergencyHeld(t, r, &fakePeer{}, unread)
	if d.OK || !strings.Contains(d.Error, "gtid_executed server ini memuat UUID server ini sendiri") {
		t.Fatalf("promote = ok %v, %q; want textOldUnread", d.OK, d.Error)
	}
	h, ok, err := r.d.Pins().ReadHold()
	if err != nil || !ok || !h.At.Equal(holdMarkerAt) {
		t.Errorf("hold %+v, %v, %v; want the hold kept (its time %v)", h, ok, err, holdMarkerAt)
	}
	// The held restore stops what the relay-log step started (review m1):
	// "replikasi tidak dijalankan kembali" is true when the answer comes.
	if got := replState(t, r.rdb); got != "receiver OFF, applier OFF" {
		t.Errorf("after the promote: replication %s; want stopped", got)
	}
	time.Sleep(time.Second)
	if got := replState(t, r.rdb); got != "receiver OFF, applier OFF" {
		t.Errorf("a second later: replication %s; want stopped", got)
	}
}

// TestHoldUnrecordedRealMysqld (R140 M1): the hold record cannot be
// written on a run that left no promote record. The answer says so (P225
// in place of P139); the hold is kept in memory and enforced;
// skip_replica_start is persisted, and a fresh agent does not release it,
// so a mysqld restart does not run replication. Once the record can be
// written the guard writes it, with the replica-start-off file.
func TestHoldUnrecordedRealMysqld(t *testing.T) {
	werr := errors.New("disk penuh (test)")
	failing := atomic.Bool{}
	failing.Store(true)
	t.Cleanup(mysql.SetHoldWrite(func(path string, v any, write func(string, any) error) error {
		if failing.Load() {
			return werr
		}
		return write(path, v)
	}))
	r, peer := ownTxRigMarked(t, mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true}, false)
	execAll(t, r.rdb, "SET PERSIST super_read_only = ON", "STOP REPLICA")
	t.Cleanup(mysql.SetProbeSpacing(50 * time.Millisecond))
	peer.set(mysql.PeerState{Err: "dial tcp 127.0.0.1:3306: connect: connection refused"})
	probes := 0
	t.Cleanup(mysql.SetProbePeer(func(context.Context, string, int, time.Duration) error {
		if probes++; probes <= 3 {
			return errors.New("dial tcp: connection refused")
		}
		return nil
	}))
	d := r.run(r.params(proto.PromoteEmergency))
	t.Logf("promote: ok %v, %q", d.OK, d.Error)
	wantEnd := fmt.Sprintf(p225Tail, werr, r.dir) + ". Penyebab pembatalan tercatat di log pekerjaan ini"
	if d.OK || !strings.HasPrefix(d.Error, p225Lead+"master lama "+r.source+" tidak bisa dibaca") ||
		!strings.HasSuffix(d.Error, "Promote dibatalkan; replikasi tidak dijalankan kembali"+wantEnd) ||
		strings.Contains(d.Error, "Replikasi server ini ditahan; jalan keluarnya") ||
		!strings.Contains(d.Error, "gtid_executed server ini memuat UUID server ini sendiri") {
		t.Errorf("promote error\n%q\nwant P225: %q, the held text, %q", d.Error, p225Lead, wantEnd)
	}
	if pr, h := pinFile(t, r.dir, mysql.PromotingFile), pinFile(t, r.dir, mysql.HoldFile); pr != "" || h != "" {
		t.Fatalf("records: promoting %q, hold %q; want none", pr, h)
	}
	if !r.d.HeldInMemory() {
		t.Error("the hold is not kept in memory")
	}
	if st := decode[proto.MySQLStatus](t, r.dispatch("mysql.status", nil)); st.HeldSince == 0 {
		t.Error("mysql.status reports no hold")
	}
	wantText(t, "held in memory, no account", r.dispatch("mysql.startReplica", nil), p138)
	if got := persistedSkip(t, r.rdb); !slices.Contains(got, "skip_replica_start=ON") {
		t.Errorf("persisted %q; want skip_replica_start=ON", got)
	}
	if got := pinFile(t, r.dir, mysql.ReplicaStartOffFile); got != "" {
		t.Errorf("replica-start-off %q; want none (persisted without it)", got)
	}

	// A fresh agent over the same directory (the hold in memory is lost):
	// its guard round does not release the value; mysqld restarts.
	runner := jobs.NewRunner(&jobEvents{done: make(chan proto.JobDone, 4)}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	fresh := &mysql.Driver{Host: r.replica.Host(), PinDir: r.dir, Jobs: runner}
	fresh.Register(commands.NewRegistry())
	if err := fresh.GuardTick(context.Background(), time.Now()); err != nil {
		t.Logf("fresh guard round: %v", err)
	}
	if got := persistedSkip(t, r.rdb); !slices.Contains(got, "skip_replica_start=ON") {
		t.Errorf("after a fresh agent's round: persisted %q; want skip_replica_start=ON", got)
	}
	r.replica.Restart(t)
	time.Sleep(5 * time.Second)
	io2, s, src := threads(t, r.rdb)
	t.Logf("after the restart: IO %s, SQL %s, Source_Host %q", io2, s, src)
	if io2 != "No" || s != "No" || src == "" {
		t.Errorf("after a mysqld restart: IO %s, SQL %s; want both No, channel kept", io2, s)
	}

	// The record can be written again: the first agent's guard writes it,
	// with the replica-start-off file, and keeps the value.
	failing.Store(false)
	if err := r.d.GuardTick(context.Background(), time.Now()); err != nil {
		t.Logf("guard round: %v", err)
	}
	if h, ok, err := r.d.Pins().ReadHold(); err != nil || !ok || h.Cause != mysql.HoldCauseRestore || h.OldSource != r.source {
		t.Errorf("hold %+v, %v, %v; want the restore's, written by the guard", h, ok, err)
	}
	if r.d.HeldInMemory() {
		t.Error("still kept in memory after the write")
	}
	if f, ok, err := r.d.Pins().ReadReplicaStartOff(); err != nil || !ok || f.Preexisting {
		t.Errorf("replica-start-off %+v, %v, %v; want written, not preexisting", f, ok, err)
	}
	if err := r.d.GuardTick(context.Background(), time.Now()); err != nil {
		t.Logf("guard round: %v", err)
	}
	if got := persistedSkip(t, r.rdb); !slices.Contains(got, "skip_replica_start=ON") {
		t.Errorf("hold on file: persisted %q; want skip_replica_start=ON", got)
	}
}

// TestHeldRealMysqld: one held replica (C of a repoint rig) through the
// hold's life: mysqld restarted while the agent stands still does not
// replicate by itself; replication started by hand is stopped within one
// guard round; the proof passes and replication runs; an own transaction
// is P136; a repoint on the held server keeps it held.
func TestHeldRealMysqld(t *testing.T) {
	r := newRepointRig(t, nil)
	t.Cleanup(mysql.SetProbeSpacing(10 * time.Millisecond))
	src := proto.PeerCred{Host: "127.0.0.1", Port: r.a.Port, User: "dbpanel_cek", Password: replPassword}
	hold := func(t *testing.T) {
		t.Helper()
		if err := r.d.Pins().WriteHold(mysql.Hold{OldSource: r.source, At: time.Now(), Cause: mysql.HoldCauseRestore}); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("restart", func(t *testing.T) {
		execAll(t, r.cdb, "STOP REPLICA")
		hold(t)
		if err := r.d.GuardTick(context.Background(), time.Now()); err != nil {
			t.Logf("guard round: %v", err)
		}
		r.c.Restart(t)
		time.Sleep(5 * time.Second)
		io, s, _ := threads(t, r.cdb)
		t.Logf("after the restart: IO %s, SQL %s", io, s)
		if io != "No" || s != "No" {
			t.Errorf("held after a mysqld restart: IO %s, SQL %s; want both No", io, s)
		}
	})
	t.Run("by hand", func(t *testing.T) {
		execAll(t, r.cdb, "START REPLICA")
		waitReplState(t, r.cdb, "receiver ON, applier ON")
		if err := r.d.GuardTick(context.Background(), time.Now()); err != nil {
			t.Logf("guard round: %v", err)
		}
		if got := replState(t, r.cdb); got != "receiver OFF, applier OFF" {
			t.Errorf("after one guard round: %s; want stopped", got)
		}
	})
	t.Run("proof", func(t *testing.T) {
		rs := decode[proto.ReplicaStatus](t, r.dispatch("mysql.startReplica", proto.StartReplicaParams{Source: &src}))
		if !rs.HoldReleased {
			t.Errorf("answer %+v; want HoldReleased", rs)
		}
		if h := pinFile(t, r.dir, mysql.HoldFile); h != "" {
			t.Errorf("hold %s; want gone", h)
		}
		waitReplState(t, r.cdb, "receiver ON, applier ON")
		execAll(t, r.adb, "INSERT INTO toko.t VALUES (5)")
		synced(t, r.a, r.c)
	})
	t.Run("own transaction", func(t *testing.T) {
		hold(t)
		execAll(t, r.cdb, "STOP REPLICA")
		conn, err := r.cdb.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range []string{"SET GLOBAL super_read_only = OFF", "SET sql_log_bin = 1", "INSERT INTO toko.t VALUES (77)",
			"SET GLOBAL super_read_only = ON"} {
			if _, err := conn.ExecContext(context.Background(), q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		conn.Close()
		bh := pinFile(t, r.dir, mysql.HoldFile)
		wantText(t, "own transaction", r.dispatch("mysql.startReplica", proto.StartReplicaParams{Source: &src}),
			fmt.Sprintf(p136, r.source, r.cUUID+":1"))
		if got := pinFile(t, r.dir, mysql.HoldFile); got != bh {
			t.Errorf("hold %q -> %q", bh, got)
		}
		if got := replState(t, r.cdb); got != "receiver OFF, applier OFF" {
			t.Errorf("replication %s; want stopped", got)
		}
	})
	t.Run("repoint", func(t *testing.T) {
		bh := pinFile(t, r.dir, mysql.HoldFile)
		r.lockA()
		r.promoteB()
		res := decode[proto.RepointResult](t, r.dispatch("mysql.repoint", r.params()))
		if !res.NeedsRebuild || res.Errant != r.cUUID+":1" {
			t.Fatalf("repoint = %+v; want needs rebuild", res)
		}
		if got := pinFile(t, r.dir, mysql.HoldFile); got != bh {
			t.Errorf("hold %q -> %q; want kept", bh, got)
		}
		if got := replState(t, r.cdb); got != "receiver OFF, applier OFF" {
			t.Errorf("replication %s; want stopped", got)
		}
	})
}

// TestEmergencyPromoteToHeldCandidateWithRelayLog (D4 Step 1, U11): a
// held candidate (replication stopped with relay log left unapplied, both
// flags ON, a hold record on file) whose master is then stopped takes an
// emergency promote: it is accepted, applies the relay log and finishes.
// Guard rounds run beside the job while the request is pending and do
// not stop its applier.
func TestEmergencyPromoteToHeldCandidateWithRelayLog(t *testing.T) {
	r := newPromoteRig(t)
	t.Cleanup(mysql.SetProbeSpacing(50 * time.Millisecond))
	want := r.receivedNotApplied(3)
	execAll(t, r.rdb, "STOP REPLICA")
	if err := r.d.Pins().WriteHold(mysql.Hold{OldSource: r.source, At: time.Now(), Cause: mysql.HoldCauseRestore}); err != nil {
		t.Fatal(err)
	}
	if err := r.d.GuardTick(context.Background(), time.Now()); err != nil {
		t.Logf("guard round before the promote: %v", err)
	}
	t.Logf("before the promote: %s; rows %d; hold %q", replState(t, r.rdb), count(t, r.rdb, "SELECT COUNT(*) FROM toko.t"),
		pinFile(t, r.dir, mysql.HoldFile))
	r.masterDown()

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case <-time.After(200 * time.Millisecond):
				_ = r.d.GuardTick(context.Background(), time.Now())
			}
		}
	}()
	d := r.run(r.params(proto.PromoteEmergency))
	close(stop)
	<-done
	t.Logf("emergency promote to the held candidate: ok %v, %q", d.OK, d.Error)
	if !d.OK {
		t.Fatalf("STOP RULE: the emergency promote to a held candidate was refused: %q", d.Error)
	}
	res := promoteResult(t, d)
	t.Logf("applied %d, rows %d", res.Applied, count(t, r.rdb, "SELECT COUNT(*) FROM toko.t"))
	if res.Applied != 3 {
		t.Errorf("applied %d; want 3", res.Applied)
	}
	if ok, err := subset(r.rdb, want, res.GTIDExecuted); err != nil || !ok {
		t.Errorf("executed %q lacks the master's %q (%v)", res.GTIDExecuted, want, err)
	}
	r.wantPromoted(res, proto.PromoteEmergency)
	if h := pinFile(t, r.dir, mysql.HoldFile); h != "" {
		t.Errorf("hold record after the promote: %s; want none", h)
	}
}

// holdUnrecordedWarning is the sentence of P225 and P226 that stops
// replication over own writes after an agent restart.
const holdUnrecordedWarning = `jangan tekan "Start replika", tetapi salin ulang server ini dengan "Resync ulang" di halaman replika ini`

// TestHoldUnrecordedWarningInsidePanelCut (review m4, m2): the panel cuts
// an agent's text at maxLogLine (1024 bytes, internal/panel/orchestrator
// runner.go) on jobs.error, job.log and the step, after its label. For the
// longest held texts restoreAs can build (each head with the longest key,
// causes and GTID set it quotes) followed by P225 or P226 with long
// causes and a long pin directory, the restart warning ends inside that
// cut, and with P226 the "do not restart" sentence too. With
// persisted_globals_load OFF nothing is persisted and the text does not
// claim that MySQL will not start replication by itself (P226).
func TestHoldUnrecordedWarningInsidePanelCut(t *testing.T) {
	const (
		panelCut = 1024
		// The label with a 64-byte server name, 64 bytes of the panel's
		// own words before it, and the cut mark.
		overhead  = len("Pesan dari agent  (bukan dari panel): ") + 64 + 64 + len(" …(dipotong)")
		noRestart = "jangan nyalakan ulang MySQL atau agent di server ini"
		claim     = "sudah diatur agar tidak menjalankan replikasi sendiri"
	)
	key := "[fd00:1234:5678:9abc:def0:1234:5678:9abc]:3306"
	uuid := "4a4d3896-f385-11f1-8012-02fc00000001"
	long := strings.Repeat("x", 400)
	own := strings.Repeat(uuid+":1-1000000,", 12)
	done := "Promote dibatalkan; replikasi tidak dijalankan kembali."
	heads := []struct{ name, text string }{
		{"textOldUnread", mysql.TextOldUnread(key, uuid, done)},
		{"own writes", mysql.DivergedText(mysql.OwnWritesHead(key, own, true), done)},
		{"own set unread", mysql.DivergedText(mysql.OwnSetUnreadHead(key, long), done)},
		{"compare failed", mysql.DivergedText(mysql.CompareFailedHead(key, long), done)},
	}
	dir := filepath.Join(t.TempDir(), strings.Repeat("p", 100))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	werr := errors.New("open " + filepath.Join(dir, "promote-hold.tmp") + ": no space left on device" + long)
	privErr := errors.New("Error 1227 (42000): Access denied; you need (at least one of) the SYSTEM_VARIABLES_ADMIN or " +
		"PERSIST_RO_VARIABLES_ADMIN privilege(s) for this operation" + long)
	for _, c := range []struct {
		name      string
		fake      *mysql.ReplicaStartFake
		unclaimed bool // P226: the restart is not covered by MySQL
	}{
		{"P225", &mysql.ReplicaStartFake{}, false},
		{"P226, persist refused", &mysql.ReplicaStartFake{SetErr: privErr}, true},
		{"P226, persisted_globals_load OFF", &mysql.ReplicaStartFake{LoadOff: true}, true},
	} {
		for _, hd := range heads {
			what := c.name + ", " + hd.name
			restore := mysql.UseReplicaStartFake(c.fake)
			r := newPinRig(t, nil, dir)
			full := r.d.HoldUnrecorded(context.Background(), mysql.Hold{OldSource: key, At: holdMarkerAt, Cause: mysql.HoldCauseRestore},
				werr, hd.text) + ". Penyebab pembatalan tercatat di log pekerjaan ini"
			restore()
			t.Logf("%s: %d bytes", what, len(full))
			if i := strings.Index(full, holdUnrecordedWarning); i < 0 || i+len(holdUnrecordedWarning)+overhead > panelCut {
				t.Errorf("%s: the restart warning ends at byte %d (+%d label) of %d; want inside %d\n%s", what,
					i+len(holdUnrecordedWarning), overhead, len(full), panelCut, full)
			}
			if c.unclaimed {
				if i := strings.Index(full, noRestart); i < 0 || i+len(noRestart)+overhead > panelCut {
					t.Errorf("%s: %q at byte %d; want inside %d", what, noRestart, i, panelCut)
				}
				if strings.Contains(full, claim) {
					t.Errorf("%s: the text claims %q", what, claim)
				}
			}
			// Review n1: RESET PERSIST only under the agent-restart condition,
			// and no reset while the hold is only in memory.
			if !c.unclaimed {
				const conditional = "Bila agent dinyalakan ulang sebelum catatan itu tertulis, skip_replica_start tetap tersimpan " +
					"ON sampai administrator MySQL menghapusnya dengan RESET PERSIST skip_replica_start"
				if strings.Count(full, "RESET PERSIST") != 1 || !strings.Contains(full, conditional) ||
					!strings.Contains(full, "jangan hapus nilai itu selama catatan tahan belum tertulis") {
					t.Errorf("%s: RESET PERSIST must be named only under the agent-restart condition, with no reset "+
						"while the hold is not on file\n%s", what, full)
				}
			}
			// Review n2: P226 says to fix the hold file's cause first and not to
			// restart before the hold is on file (a cause MySQL alone can fix
			// only by a restart, persisted_globals_load, is not a condition).
			if c.unclaimed && (!strings.Contains(full, "perbaiki dulu penyebab catatan tahan tidak tertulis") ||
				!strings.Contains(full, noRestart+" sebelum catatan itu tertulis") ||
				strings.Contains(full, "sebelum penyebabnya diperbaiki")) {
				t.Errorf("%s: P226 must name the hold file's cause first and wait for the hold on file\n%s", what, full)
			}
			if c.fake.LoadOff && slices.Contains(c.fake.Take(), "SET PERSIST_ONLY skip_replica_start = ON") {
				t.Errorf("%s: skip_replica_start persisted although MySQL ignores persisted values at start", what)
			}
		}
	}
}

// TestHoldUnrecordedGlobalsOffRealMysqld (review m2): on a replica started
// with persisted_globals_load=OFF a hold that cannot be written is
// answered with P226 (the restart is not covered) and nothing is
// persisted. Measured on the real mysqld: a skip_replica_start persisted
// ON by hand there does not keep replication stopped at a MySQL restart,
// which is why P225's claim would be false.
func TestHoldUnrecordedGlobalsOffRealMysqld(t *testing.T) {
	werr := errors.New("disk penuh (test)")
	t.Cleanup(mysql.SetHoldWrite(func(string, any, func(string, any) error) error { return werr }))
	rig := newPromoteRigOpts(t, testmysql.Options{ExtraArgs: []string{"--persisted-globals-load=OFF"}})
	var load bool
	if err := rig.rdb.QueryRow("SELECT @@global.persisted_globals_load").Scan(&load); err != nil || load {
		t.Fatalf("persisted_globals_load = %v, %v; want OFF", load, err)
	}
	r, peer := ownTxRigOn(t, rig, mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true}, false)
	execAll(t, r.rdb, "SET GLOBAL super_read_only = ON", "STOP REPLICA")
	t.Cleanup(mysql.SetProbeSpacing(50 * time.Millisecond))
	peer.set(mysql.PeerState{Err: "dial tcp 127.0.0.1:3306: connect: connection refused"})
	probes := 0
	t.Cleanup(mysql.SetProbePeer(func(context.Context, string, int, time.Duration) error {
		if probes++; probes <= 3 {
			return errors.New("dial tcp: connection refused")
		}
		return nil
	}))
	d := r.run(r.params(proto.PromoteEmergency))
	t.Logf("promote: ok %v, %q", d.OK, d.Error)
	if d.OK || !strings.Contains(d.Error, "jangan nyalakan ulang MySQL atau agent di server ini") ||
		!strings.Contains(d.Error, "persisted_globals_load=OFF") || strings.Contains(d.Error, "sudah diatur agar tidak menjalankan") ||
		!strings.Contains(d.Error, holdUnrecordedWarning) {
		t.Errorf("promote error %q; want P226 naming persisted_globals_load=OFF", d.Error)
	}
	if !r.d.HeldInMemory() {
		t.Error("the hold is not kept in memory")
	}
	if got := persistedSkip(t, r.rdb); len(got) != 0 {
		t.Errorf("persisted %q; want nothing (MySQL ignores it at start)", got)
	}
	if got := replState(t, r.rdb); got != "receiver OFF, applier OFF" {
		t.Errorf("after the promote: replication %s; want stopped", got)
	}
	// The measurement: persisted ON by hand, then a MySQL restart.
	execAll(t, r.rdb, "SET PERSIST_ONLY skip_replica_start = ON")
	r.replica.Restart(t)
	deadline := time.Now().Add(30 * time.Second)
	io2, s, src := threads(t, r.rdb)
	for (io2 == "No" || s != "Yes") && time.Now().Before(deadline) {
		time.Sleep(500 * time.Millisecond)
		io2, s, src = threads(t, r.rdb)
	}
	t.Logf("persisted_globals_load=OFF, skip_replica_start persisted ON, after the restart: IO %s, SQL %s, Source_Host %q; persisted %q",
		io2, s, src, persistedSkip(t, r.rdb))
	if io2 == "No" || s != "Yes" {
		t.Errorf("after the restart: IO %s, SQL %s; the measurement expects MySQL to run replication by itself", io2, s)
	}
}

// TestStartReplicaHeldWhileStartingStopsAgain (review m5): a hold written
// after mysql.startReplica decided the server is not held (a promote
// job's restore, or the guard's rule 4, landing before START REPLICA) is
// seen right after the start: replication is stopped again and the answer
// is P229, with or without the master's account.
func TestStartReplicaHeldWhileStartingStopsAgain(t *testing.T) {
	r := newPromoteRig(t)
	src := r.params(proto.PromoteEmergency).OldSource
	for _, c := range []struct {
		name   string
		params any
	}{{"no account", nil}, {"account", proto.StartReplicaParams{Source: &src}}} {
		execAll(t, r.rdb, "STOP REPLICA")
		if err := r.d.Pins().ClearHoldAndPromoting(); err != nil {
			t.Fatal(err)
		}
		restore := mysql.SetStartReplicaHook(func(stage string) {
			if stage == "decided" {
				if err := r.d.Pins().WriteHold(mysql.Hold{OldSource: r.source, At: holdMarkerAt, Cause: mysql.HoldCauseRestore}); err != nil {
					t.Error(err)
				}
			}
		})
		wantText(t, c.name, r.dispatch("mysql.startReplica", c.params), p229)
		restore()
		if got := replState(t, r.rdb); got != "receiver OFF, applier OFF" {
			t.Errorf("%s: replication %s; want stopped again", c.name, got)
		}
		if h, ok, err := r.d.Pins().ReadHold(); err != nil || !ok || h.Cause != mysql.HoldCauseRestore {
			t.Errorf("%s: hold %+v, %v, %v; want kept", c.name, h, ok, err)
		}
	}
}
