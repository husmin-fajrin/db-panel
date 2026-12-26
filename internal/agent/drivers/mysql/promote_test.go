package mysql_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// newReplPassword is the password promote gives a replication account it
// has to create.
const newReplPassword = "Baru-repl-pw-1"

// promoteRig is a master and a read-only replica following it, pinned
// replica under the master; the replica's driver runs jobs.
type promoteRig struct {
	t               *testing.T
	master, replica *testmysql.Instance
	mdb, rdb        *sql.DB
	dir, source     string
	d               *mysql.Driver
	reg             *commands.Registry
	ev              *jobEvents
	replicaServerID string
	// nonce is the lock nonce the default marker names; restoreMarker puts
	// the marked read back as it was before the rig.
	nonce         string
	restoreMarker func()
}

func newPromoteRig(t *testing.T) *promoteRig {
	t.Helper()
	return newPromoteRigOpts(t, testmysql.Options{})
}

// newPromoteRigOpts is newPromoteRig with the replica started with opts.
func newPromoteRigOpts(t *testing.T, opts testmysql.Options) *promoteRig {
	t.Helper()
	master := testmysql.Start(t, testmysql.Options{})
	replica := testmysql.Start(t, opts)
	// dbpanel_cek@'%', as preparing a master makes it.
	if err := testmysql.CreateReplUser(context.Background(), master.Host(),
		testmysql.ReplUserParams{User: "dbpanel_cek", FromHost: "%", Password: replPassword}); err != nil {
		t.Fatal(err)
	}
	r := &promoteRig{t: t, master: master, replica: replica, mdb: rootDB(t, master), rdb: rootDB(t, replica),
		source: "127.0.0.1:" + strconv.Itoa(master.Port)}
	execAll(t, r.mdb, "CREATE DATABASE toko", "CREATE TABLE toko.t (id INT PRIMARY KEY)")
	follow(t, master, replica)
	synced(t, master, replica)
	execAll(t, r.rdb, "SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
	r.dir = pinDir(t, "replica", r.source)
	r.ev = &jobEvents{done: make(chan proto.JobDone, 4)}
	runner := jobs.NewRunner(r.ev, slog.New(slog.NewTextHandler(io.Discard, nil)))
	r.d = &mysql.Driver{Host: replica.Host(), PinDir: r.dir, Jobs: runner}
	r.reg = commands.NewRegistry()
	r.d.Register(r.reg)
	if err := r.rdb.QueryRow("SELECT @@global.server_uuid").Scan(&r.replicaServerID); err != nil {
		t.Fatal(err)
	}
	// Every old master of the rig, real or faked, is locked for this
	// candidate with a fresh nonce and no start lock, unless a test says
	// otherwise (SetReadPeerMarked).
	r.nonce, r.restoreMarker = mysql.SetDefaultMarker(r.replicaServerID)
	t.Cleanup(r.restoreMarker)
	return r
}

func (r *promoteRig) params(mode string) proto.PromoteParams {
	return verified(r.t, r.d.Host, proto.PromoteParams{Mode: mode, OldSource: proto.PeerCred{Host: "127.0.0.1", Port: r.master.Port,
		User: "dbpanel_cek", Password: replPassword}, ReplPassword: newReplPassword}).(proto.PromoteParams)
}

func (r *promoteRig) dispatch(cmd string, params any) proto.Response {
	r.t.Helper()
	return r.reg.Dispatch(context.Background(), proto.Request{ID: "1", Cmd: cmd, Params: mustJSON(r.t, verified(r.t, r.d.Host, params))})
}

// run starts mysql.promote and waits for its job.
func (r *promoteRig) run(p proto.PromoteParams) proto.JobDone {
	r.t.Helper()
	started := decode[proto.StartedJob](r.t, r.dispatch("mysql.promote", p))
	if started.JobID == "" {
		r.t.Fatal("mysql.promote: no job id")
	}
	select {
	case d := <-r.ev.done:
		mysql.SkipIfLegacyRefused(r.t, d.Error)
		return d
	case <-time.After(10 * time.Minute):
		r.t.Fatal("promote did not finish")
	}
	return proto.JobDone{}
}

func promoteResult(t *testing.T, d proto.JobDone) proto.PromoteResult {
	t.Helper()
	if !d.OK {
		mysql.SkipIfLegacyRefused(t, d.Error)
	}
	if !d.OK {
		t.Fatalf("promote failed: %s", d.Error)
	}
	var res proto.PromoteResult
	if err := json.Unmarshal(d.Result, &res); err != nil {
		t.Fatal(err)
	}
	return res
}

// wantFailedNoRestore is wantFailed for a run that restored nothing (the
// open sign was held, re-review N1): the job failed with part, the flags
// are still ON; replication is whatever the relay-log step left.
func (r *promoteRig) wantFailedNoRestore(d proto.JobDone, part string) {
	r.t.Helper()
	if d.OK || !strings.Contains(d.Error, part) {
		r.t.Fatalf("promote = ok %v, error %q; want an error with %q", d.OK, d.Error, part)
	}
	if sro, ro := readOnly(r.t, r.rdb); !sro || !ro {
		r.t.Errorf("after a refused promote: super_read_only=%v read_only=%v", sro, ro)
	}
}

// wantFailed fails unless the job failed with an error holding part, and
// the replica is untouched: read-only, replicating, pinned replica.
func (r *promoteRig) wantFailed(d proto.JobDone, part string) {
	r.t.Helper()
	if d.OK || !strings.Contains(d.Error, part) {
		r.t.Fatalf("promote = ok %v, error %q; want an error with %q", d.OK, d.Error, part)
	}
	if strings.Contains(d.Error, replPassword) || strings.Contains(d.Error, newReplPassword) {
		r.t.Errorf("error shows a password: %s", d.Error)
	}
	if sro, ro := readOnly(r.t, r.rdb); !sro || !ro {
		r.t.Errorf("after a refused promote: super_read_only=%v read_only=%v", sro, ro)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		var io, sqlState string
		err := r.rdb.QueryRow(`SELECT c.SERVICE_STATE, a.SERVICE_STATE FROM performance_schema.replication_connection_status c
			JOIN performance_schema.replication_applier_status a USING (CHANNEL_NAME) WHERE CHANNEL_NAME = ''`).Scan(&io, &sqlState)
		if err != nil {
			r.t.Fatal(err)
		}
		if io != "OFF" && sqlState == "ON" {
			break
		}
		if time.Now().After(deadline) {
			r.t.Errorf("after a refused promote: receiver %s, applier %s", io, sqlState)
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if got := pinFile(r.t, r.dir, mysql.RoleFile); got != "replica" {
		r.t.Errorf("role pin = %q, want replica", got)
	}
	if got := pinFile(r.t, r.dir, mysql.SourceFile); got != r.source {
		r.t.Errorf("source pin = %q, want %s", got, r.source)
	}
}

// wantPromoted checks the replica became the master: writable for good,
// no replication configured, pinned master without a source, the
// promotion recorded, the replication account present, and no
// transaction of its own.
func (r *promoteRig) wantPromoted(res proto.PromoteResult, mode string) {
	r.t.Helper()
	if sro, ro := readOnly(r.t, r.rdb); sro || ro {
		r.t.Errorf("after promote: super_read_only=%v read_only=%v", sro, ro)
	}
	for _, v := range []string{"read_only", "super_read_only"} {
		if got := persisted(r.t, r.rdb, v); got != "OFF" {
			r.t.Errorf("persisted %s = %q, want OFF", v, got)
		}
	}
	if n := count(r.t, r.rdb, "SELECT COUNT(*) FROM performance_schema.replication_connection_configuration"); n != 0 {
		r.t.Errorf("%d replication channels left", n)
	}
	if got := pinFile(r.t, r.dir, mysql.RoleFile); got != "master" {
		r.t.Errorf("role pin = %q, want master", got)
	}
	if got := pinFile(r.t, r.dir, mysql.SourceFile); got != "" {
		r.t.Errorf("source pin = %q, want none", got)
	}
	pr, ok, err := r.d.Pins().ReadPromoted()
	if err != nil || !ok || pr.Mode != mode || pr.OldSource != r.source || pr.GTIDExecuted != res.GTIDExecuted ||
		time.Since(pr.At) > 10*time.Minute {
		r.t.Errorf("promotion record = %+v, %v, %v", pr, ok, err)
	}
	if res.GTIDExecuted != gtidExecuted(r.t, r.rdb) || res.ServerUUID != r.replicaServerID {
		r.t.Errorf("result = %+v; want executed %q, uuid %s", res, gtidExecuted(r.t, r.rdb), r.replicaServerID)
	}
	if mysql.GTIDHasUUID(res.GTIDExecuted, r.replicaServerID) {
		r.t.Errorf("the promoted replica has transactions of its own: %s", res.GTIDExecuted)
	}
	if got := pinFile(r.t, r.dir, mysql.PromotingFile); got != "" {
		r.t.Errorf("promoting marker left: %s", got)
	}
	if n := count(r.t, r.rdb, "SELECT COUNT(*) FROM mysql.user WHERE user = 'dbpanel_cek' AND host = '%'"); n != 1 {
		r.t.Errorf("dbpanel_cek@%% rows = %d", n)
	}
	execAll(r.t, r.rdb, "INSERT INTO toko.t VALUES (1000)")
}

// dropLocalReplUser removes dbpanel_cek from the replica only.
func dropLocalReplUser(t *testing.T, db *sql.DB) {
	t.Helper()
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, q := range []string{"SET SESSION sql_log_bin = 0", "SET GLOBAL super_read_only = OFF",
		"DROP USER 'dbpanel_cek'@'%'", "SET GLOBAL super_read_only = ON"} {
		if _, err := conn.ExecContext(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// waitBinlogDump waits until a replica reads master's binary log.
func waitBinlogDump(t *testing.T, db *sql.DB) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for count(t, db, "SELECT COUNT(*) FROM information_schema.processlist WHERE COMMAND IN ('Binlog Dump GTID', 'Binlog Dump')") == 0 {
		if time.Now().After(deadline) {
			t.Fatal("replica never connected")
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// TestPromotePinRules: only a replica pinned to the old master is
// promoted.
func TestPromotePinRules(t *testing.T) {
	p := proto.PromoteParams{Mode: proto.PromotePlanned, OldSource: proto.PeerCred{Host: "10.0.0.1", Port: 3306}}
	for _, c := range []struct {
		role, source string
		want         error
	}{
		{"master", "", mysql.ErrRolePinned},
		{"", "", mysql.ErrRolePinned},
		{"quarantined", "10.0.0.1:3306", mysql.ErrRolePinned},
		{"replica", "", mysql.ErrSourcePinned},
		{"replica", "10.0.0.2:3306", mysql.ErrSourcePinned},
		{"replica", "10.0.0.1:3307", mysql.ErrSourcePinned},
		{"replica", "10.0.0.1:3306", nil},
	} {
		pins, err := mysql.LoadPins(pinDir(t, c.role, c.source))
		if err != nil {
			t.Fatal(err)
		}
		if err := pins.Allow("mysql.promote", p); !errors.Is(err, c.want) || (c.want == nil) != (err == nil) {
			t.Errorf("Allow(promote) on %q/%q = %v, want %v", c.role, c.source, err, c.want)
		}
	}
}

// TestPromotePlannedHappyPath: with the master locked through
// lockForPromote, the replica promotes itself: writable, no replication,
// pinned master, the promotion recorded and the replication account
// (missing on the replica) created locally.
// startLeaseGuard runs d's lease guard until the test ends, as the monitor runs
// it on a master: it sees the claim of a candidate and releases the lease the
// candidate waits for (spec 6.3). A test that locks a master for a real
// candidate with lockForPromote needs it.
func startLeaseGuard(t *testing.T, d *mysql.Driver) {
	t.Helper()
	t.Cleanup(mysql.SetLeaseGuardEvery(50 * time.Millisecond))
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { d.RunLeaseGuard(ctx); close(done) }()
	t.Cleanup(func() { stop(); <-done })
}

func TestPromotePlannedHappyPath(t *testing.T) {
	r := newPromoteRig(t)
	waitBinlogDump(t, r.mdb)
	mr := newPinRig(t, r.master.Host(), pinDir(t, "master", ""))
	startLeaseGuard(t, mr.d)
	lock := decode[proto.LockForPromoteResult](t, mr.dispatch("mysql.lockForPromote", proto.LockForPromoteParams{
		Candidate: proto.PeerCred{Host: "127.0.0.1", Port: r.replica.Port, User: "dbpanel_cek", Password: replPassword}, TimeoutSec: 600}))
	dropLocalReplUser(t, r.rdb)

	p := r.params(proto.PromotePlanned)
	p.LockDeadline = &lock.Deadline
	res := promoteResult(t, r.run(p))
	if res.Applied != 0 || res.Resumed {
		t.Errorf("result = %+v; want nothing applied, not resumed", res)
	}
	if res.GTIDExecuted != lock.GTIDExecuted {
		t.Errorf("executed %q, the locked master's %q", res.GTIDExecuted, lock.GTIDExecuted)
	}
	r.wantPromoted(res, proto.PromotePlanned)
	// The account was made with the given password.
	if pr := mysql.ReadPeer(context.Background(), vc(t, r.replica.Host(), proto.PeerCred{Host: "127.0.0.1", Port: r.replica.Port,
		User: "dbpanel_cek", Password: newReplPassword}), 5*time.Second); !pr.Reachable {
		t.Errorf("dbpanel_cek with the new password: %s", pr.Err)
	}
	// Done: a second promote is refused by the pins.
	wantRefused(t, "promote of the new master", r.dispatch("mysql.promote", p), "server ini dipin sebagai master")
	// The same promotion asked again (NotBefore at or before the record)
	// is answered from the record; a later one is refused.
	again := p
	again.NotBefore = time.Now().Add(-time.Hour)
	res2 := promoteResult(t, r.run(again))
	if !res2.Resumed || res2.GTIDExecuted != res.GTIDExecuted || res2.ServerUUID != res.ServerUUID || res2.Mode != proto.PromotePlanned {
		t.Errorf("promote of the promoted server = %+v; want the record of %+v", res2, res)
	}
	later := p
	later.NotBefore = time.Now().Add(time.Hour)
	wantRefused(t, "promote with a later NotBefore", r.dispatch("mysql.promote", later), "server ini dipin sebagai master")
	other := again
	other.OldSource.Port++
	wantRefused(t, "promote from another old source", r.dispatch("mysql.promote", other), "server ini dipin sebagai master")
}

// TestPromotePlannedRefusedWhenMasterWritable: a planned promotion of a
// replica whose master is not locked is refused and leaves it as it was;
// an old source other than the pinned one is refused by the pins.
func TestPromotePlannedRefusedWhenMasterWritable(t *testing.T) {
	r := newPromoteRig(t)
	other := r.params(proto.PromotePlanned)
	other.OldSource.Port++
	wantRefused(t, "promote from another source", r.dispatch("mysql.promote", other), "server ini dipin mengikuti sumber "+r.source)

	r.wantFailed(r.run(r.params(proto.PromotePlanned)), "masih bisa ditulis")
}

// TestPromoteEmergencyAppliesRelayLog: with its master down, the replica
// applies what it had received but not applied, then becomes the master.
func TestPromoteEmergencyAppliesRelayLog(t *testing.T) {
	r := newPromoteRig(t)
	t.Cleanup(mysql.SetProbeSpacing(50 * time.Millisecond))
	if res := decode[proto.ProbeSourceResult](t, r.dispatch("mysql.probeSource", nil)); !res.Reachable ||
		res.Host != "127.0.0.1" || res.Port != r.master.Port {
		t.Errorf("probeSource with the master up = %+v", res)
	}

	want := r.receivedNotApplied(3)
	r.masterDown()
	if res := decode[proto.ProbeSourceResult](t, r.dispatch("mysql.probeSource", nil)); res.Reachable || res.Err == "" {
		t.Errorf("probeSource with the master down = %+v", res)
	}

	res := promoteResult(t, r.run(r.params(proto.PromoteEmergency)))
	if res.Applied != 3 || res.Resumed {
		t.Errorf("result = %+v; want 3 applied", res)
	}
	if n := count(t, r.rdb, "SELECT COUNT(*) FROM toko.t"); n != 3 {
		t.Errorf("rows = %d, want 3", n)
	}
	if ok, err := subset(r.rdb, want, res.GTIDExecuted); err != nil || !ok {
		t.Errorf("executed %q lacks the master's %q (%v)", res.GTIDExecuted, want, err)
	}
	r.wantPromoted(res, proto.PromoteEmergency)
	probes := 0
	for _, l := range r.ev.logs {
		if strings.Contains(l, "tidak menjawab (percobaan") {
			probes++
		}
	}
	if probes != 3 {
		t.Errorf("%d failed probes logged, want 3: %q", probes, r.ev.logs)
	}
}

// receivedNotApplied stops the replica's applier, inserts n rows on the
// master and waits until the replica received them; it returns the
// master's gtid_executed.
func (r *promoteRig) receivedNotApplied(n int) string {
	t := r.t
	t.Helper()
	execAll(t, r.rdb, "STOP REPLICA SQL_THREAD")
	for i := 1; i <= n; i++ {
		execAll(t, r.mdb, "INSERT INTO toko.t VALUES ("+strconv.Itoa(i)+")")
	}
	want := gtidExecuted(t, r.mdb)
	deadline := time.Now().Add(time.Minute)
	for {
		var ok bool
		if err := r.rdb.QueryRow(`SELECT GTID_SUBSET(?, (SELECT RECEIVED_TRANSACTION_SET FROM performance_schema.replication_connection_status
			WHERE CHANNEL_NAME = ''))`, want).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		if ok {
			return want
		}
		if time.Now().After(deadline) {
			t.Fatal("replica never received the rows")
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// masterDown stops the master and waits until the replica's receiver
// noticed.
func (r *promoteRig) masterDown() {
	t := r.t
	t.Helper()
	r.master.Stop(t)
	deadline := time.Now().Add(time.Minute)
	for count(t, r.rdb, "SELECT COUNT(*) FROM performance_schema.replication_connection_status WHERE SERVICE_STATE = 'ON'") > 0 {
		if time.Now().After(deadline) {
			t.Fatal("receiver still connected after the master stopped")
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// TestPromoteEmergencyGivesUpIncomplete: a relay log transaction that
// cannot be applied within the bound (here held by a table lock, as an
// incomplete one never would be) is reported and left behind.
func TestPromoteEmergencyGivesUpIncomplete(t *testing.T) {
	r := newPromoteRig(t)
	t.Cleanup(mysql.SetProbeSpacing(50 * time.Millisecond))
	t.Cleanup(mysql.SetRelayWait(3, time.Minute))
	r.receivedNotApplied(2)
	conn, err := r.rdb.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), "LOCK TABLES toko.t READ"); err != nil {
		t.Fatal(err)
	}
	r.masterDown()
	// STOP REPLICA waits for an applier blocked on the lock (an applier
	// at the end of an incomplete relay log is idle and stops at once):
	// the lock goes once the promotion has given the transactions up.
	unlocked := make(chan error, 1)
	go func() {
		for !r.ev.logged("transaksi yang belum diterapkan diabaikan") {
			time.Sleep(50 * time.Millisecond)
		}
		_, err := conn.ExecContext(context.Background(), "UNLOCK TABLES")
		unlocked <- err
	}()
	res := promoteResult(t, r.run(r.params(proto.PromoteEmergency)))
	if err := <-unlocked; err != nil {
		t.Fatal(err)
	}
	if res.Applied != 0 || res.Unapplied == "" {
		t.Errorf("result = %+v; want 2 transactions given up", res)
	}
	if n, err := mysql.GTIDCount(res.Unapplied); err != nil || n != 2 {
		t.Errorf("unapplied %q: %d transactions (%v), want 2", res.Unapplied, n, err)
	}
	if !r.ev.logged("transaksi yang belum diterapkan diabaikan (batas waktu 3 detik habis): " + res.Unapplied) {
		t.Errorf("logs = %q", r.ev.logs)
	}
	r.wantPromoted(res, proto.PromoteEmergency)
}

// TestPromoteEmergencyRefusedWhenMasterReturns: the old master is down
// for the three probes but answers before writes would open, writable or
// read-only (locked): either way it is alive, so the promotion is refused
// and replication restarted (SEC-66: never continued as planned).
func TestPromoteEmergencyRefusedWhenMasterReturns(t *testing.T) {
	for _, locked := range []bool{false, true} {
		t.Run(map[bool]string{false: "writable", true: "locked"}[locked], func(t *testing.T) {
			promoteRefusedWhenMasterReturns(t, locked)
		})
	}
}

func promoteRefusedWhenMasterReturns(t *testing.T, locked bool) {
	r := newPromoteRig(t)
	t.Cleanup(mysql.SetProbeSpacing(50 * time.Millisecond))
	if locked {
		execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	}
	execAll(t, r.rdb, "STOP REPLICA IO_THREAD")
	probes := 0
	t.Cleanup(mysql.SetProbePeer(func(ctx context.Context, host string, port int, timeout time.Duration) error {
		if probes++; probes <= 3 {
			return errors.New("connection refused")
		}
		return mysql.ProbePeer(ctx, host, port, timeout)
	}))
	r.wantFailed(r.run(r.params(proto.PromoteEmergency)), "bukan keadaan darurat")
	if probes != 4 {
		t.Errorf("%d probes, want 4", probes)
	}
	if got := pinFile(t, r.dir, mysql.PromotingFile); got != "" {
		t.Errorf("promoting marker left: %s", got)
	}
}

// logged reports whether a job log line holds part.
func (e *jobEvents) logged(part string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, l := range e.logs {
		if strings.Contains(l, part) {
			return true
		}
	}
	return false
}

// loggedLine reports whether line is one of the job's log lines, whole.
func (e *jobEvents) loggedLine(line string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Contains(e.logs, line)
}

func subset(db *sql.DB, a, b string) (bool, error) {
	var ok bool
	err := db.QueryRow("SELECT GTID_SUBSET(?, ?)", a, b).Scan(&ok)
	return ok, err
}

// TestPromoteEmergencyRefusedWhenMasterAnswers: an emergency promotion
// while the master answers is refused, writable or locked read-only
// (SEC-66: a locked master's guard may open it again at the deadline),
// pointing at planned promotion and unlock-master; the replica is left
// as it was and the old master is not read.
func TestPromoteEmergencyRefusedWhenMasterAnswers(t *testing.T) {
	r := newPromoteRig(t)
	r.wantFailed(r.run(r.params(proto.PromoteEmergency)), "bukan keadaan darurat")
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	t.Cleanup(mysql.SetReadPeer(func(context.Context, proto.PeerCred, time.Duration) mysql.PeerState {
		t.Error("emergency promote read the old master")
		return mysql.PeerState{}
	}))
	d := r.run(r.params(proto.PromoteEmergency))
	r.wantFailed(d, "masih hidup")
	for _, part := range []string{"terkunci atau tidak", "promote terencana", "sudo dbpanel agent unlock-master"} {
		if !strings.Contains(d.Error, part) {
			t.Errorf("refusal %q lacks %q", d.Error, part)
		}
	}
	if r.ev.logged("dilanjutkan sebagai promote terencana") {
		t.Error("emergency promote continued as planned")
	}
}

// TestPromoteRefusesWritableReplicaWithoutMarker: a replica made
// writable outside a promotion (a load interrupted by a crash, a manual
// SET GLOBAL) is not taken for a promotion to resume.
func TestPromoteRefusesWritableReplicaWithoutMarker(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.rdb, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF")
	t.Cleanup(mysql.SetProbePeer(func(context.Context, string, int, time.Duration) error {
		t.Error("probed the old master")
		return nil
	}))
	d := r.run(r.params(proto.PromoteEmergency))
	if want := fmt.Sprintf(p158, r.source, causeNoRecord, stateWritable); d.OK || d.Error != want {
		t.Fatalf("promote of a writable replica = ok %v, %q\nwant %q", d.OK, d.Error, want)
	}
	if n := count(t, r.rdb, "SELECT COUNT(*) FROM performance_schema.replication_connection_configuration"); n != 1 {
		t.Errorf("%d replication channels, want the replica's", n)
	}
	if got := pinFile(t, r.dir, mysql.RoleFile); got != "replica" {
		t.Errorf("role pin = %q, want replica", got)
	}
}

// crashAt makes the promotion panic at stage, as a crash there would end
// it, until the test ends or the returned function is called.
func crashAt(t *testing.T, stage string) (stop func()) {
	restore := mysql.SetPromoteCrash(func(s string) {
		if s == stage {
			panic("crash at " + s)
		}
	})
	t.Cleanup(restore)
	return restore
}

// TestPromoteRerunAfterCrashBeforeOpen: a crash after the marker but
// before writes open leaves a read-only replica; promote again verifies
// again and completes.
func TestPromoteRerunAfterCrashBeforeOpen(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	stop := crashAt(t, "before-open")
	if d := r.run(r.params(proto.PromotePlanned)); d.OK || !strings.Contains(d.Error, "crash at before-open") {
		t.Fatalf("crashed promote = ok %v, %q", d.OK, d.Error)
	}
	stop()
	if sro, ro := readOnly(t, r.rdb); !sro || !ro {
		t.Fatalf("after a crash before opening writes: super_read_only=%v read_only=%v", sro, ro)
	}
	if got := pinFile(t, r.dir, mysql.PromotingFile); got == "" {
		t.Error("no promoting marker after the crash")
	}
	peer := &fakePeer{}
	peer.set(mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: gtidExecuted(t, r.mdb)})
	t.Cleanup(mysql.SetReadPeer(peer.read))
	res := promoteResult(t, r.run(r.params(proto.PromotePlanned)))
	if res.Resumed {
		t.Errorf("result = %+v; want a verified run, not a resume", res)
	}
	if peer.count() == 0 {
		t.Error("the re-run did not read the old master")
	}
	r.wantPromoted(res, proto.PromotePlanned)
}

// TestPromoteResumesAfterOpenWrites: a crash after writes opened is
// resumed without reading the old master again.
func TestPromoteResumesAfterOpenWrites(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	stop := crashAt(t, "after-open")
	if d := r.run(r.params(proto.PromotePlanned)); d.OK || !strings.Contains(d.Error, "crash at after-open") {
		t.Fatalf("crashed promote = ok %v, %q", d.OK, d.Error)
	}
	stop()
	if sro, ro := readOnly(t, r.rdb); sro || ro {
		t.Fatalf("after a crash past the point of no return: super_read_only=%v read_only=%v", sro, ro)
	}
	if got := pinFile(t, r.dir, mysql.RoleFile); got != "replica" {
		t.Fatalf("role pin after the crash = %q", got)
	}
	// Another old master is not the marker's: refused.
	other := r.params(proto.PromotePlanned)
	other.OldSource.Host = "localhost"
	if err := r.d.Pins().SetSource("localhost", r.master.Port); err != nil {
		t.Fatal(err)
	}
	// The record is not that old master's: rule 1a reads the old master
	// itself, which here is writable.
	execAll(t, r.mdb, "SET GLOBAL read_only = OFF", "SET GLOBAL super_read_only = OFF")
	wantOther := fmt.Sprintf(p158, fmt.Sprintf("localhost:%d", r.master.Port), causeNoRecord, stateWritable)
	if d := r.run(other); d.OK || d.Error != wantOther {
		t.Errorf("resume for another old master = ok %v, %q\nwant %q", d.OK, d.Error, wantOther)
	}
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	if err := r.d.Pins().SetSource("127.0.0.1", r.master.Port); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(mysql.SetReadPeer(func(context.Context, proto.PeerCred, time.Duration) mysql.PeerState {
		t.Error("resume read the old master")
		return mysql.PeerState{}
	}))
	t.Cleanup(mysql.SetProbePeer(func(context.Context, string, int, time.Duration) error {
		t.Error("resume probed the old master")
		return nil
	}))
	res := promoteResult(t, r.run(r.params(proto.PromotePlanned)))
	if !res.Resumed || res.Applied != 0 || res.Mode != proto.PromotePlanned {
		t.Errorf("result = %+v; want resumed", res)
	}
	r.wantPromoted(res, proto.PromotePlanned)
}

// TestPromoteResumeUsesMarker: a resume records the mode of the run that
// opened writes, whatever is asked, and only within an hour of its
// marker; an older marker is refused and kept (N-3).
func TestPromoteResumeUsesMarker(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.rdb, "STOP REPLICA", "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
	at := time.Now().UTC().Truncate(time.Second)
	marker := mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: r.source, At: at}
	if err := r.d.Pins().WritePromoting(marker); err != nil {
		t.Fatal(err)
	}

	r.d.Now = func() time.Time { return at.Add(61 * time.Minute) }
	if d := r.run(r.params(proto.PromotePlanned)); d.OK || !strings.HasPrefix(d.Error, "server ini bisa ditulis (read_only=OFF), agent ini tidak bisa membuktikan") ||
		!strings.Contains(d.Error, "lebih dari satu jam") {
		t.Fatalf("resume with a stale marker = ok %v, %q", d.OK, d.Error)
	}
	if got := pinFile(t, r.dir, mysql.PromotingFile); got == "" {
		t.Error("stale marker removed; want it kept")
	}
	if got := pinFile(t, r.dir, mysql.RoleFile); got != "replica" {
		t.Errorf("role pin = %q, want replica", got)
	}

	// A record that proves is resumed without reading the old master.
	t.Cleanup(mysql.SetReadPeer(func(context.Context, proto.PeerCred, time.Duration) mysql.PeerState {
		t.Error("a resume that the record proves read the old master")
		return mysql.PeerState{}
	}))
	if err := r.d.Pins().WritePromoting(marker); err != nil {
		t.Fatal(err)
	}
	r.d.Now = func() time.Time { return at.Add(59 * time.Minute) }
	res := promoteResult(t, r.run(r.params(proto.PromotePlanned)))
	if !res.Resumed || res.Mode != proto.PromoteEmergency {
		t.Errorf("result = %+v; want resumed as emergency", res)
	}
	r.d.Now = nil
	r.wantPromoted(res, proto.PromoteEmergency)
}

// TestPromoteStallRuleWaitsForBusyWorker: in an emergency promotion with
// a multi-threaded applier whose worker is held by a table lock, gtid_executed stands still past
// the stall time, but a busy worker keeps the rest from being given up;
// once the lock goes, everything is applied.
func TestPromoteStallRuleWaitsForBusyWorker(t *testing.T) {
	r := newPromoteRig(t)
	t.Cleanup(mysql.SetRelayWait(120, time.Second))
	t.Cleanup(mysql.SetRelayLogEvery(300 * time.Millisecond))
	if n := count(t, r.rdb, "SELECT @@global.replica_parallel_workers"); n < 1 {
		execAll(t, r.rdb, "STOP REPLICA SQL_THREAD", "SET GLOBAL replica_parallel_workers = 4", "START REPLICA SQL_THREAD")
	}
	t.Cleanup(mysql.SetProbeSpacing(50 * time.Millisecond))
	r.receivedNotApplied(3)
	r.masterDown()
	conn, err := r.rdb.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), "LOCK TABLES toko.t READ"); err != nil {
		t.Fatal(err)
	}
	decode[proto.StartedJob](t, r.dispatch("mysql.promote", r.params(proto.PromoteEmergency)))
	deadline := time.Now().Add(time.Minute)
	for count(t, r.rdb, `SELECT COUNT(*) FROM performance_schema.threads
		WHERE NAME = 'thread/sql/replica_worker' AND PROCESSLIST_STATE = 'Waiting for table metadata lock'`) == 0 {
		if time.Now().After(deadline) {
			rows, _ := r.rdb.Query("SELECT NAME, COALESCE(PROCESSLIST_STATE, '') FROM performance_schema.threads WHERE NAME LIKE '%replica%' OR NAME LIKE '%slave%'")
			var got []string
			for rows != nil && rows.Next() {
				var n, st string
				_ = rows.Scan(&n, &st)
				got = append(got, n+": "+st)
			}
			t.Fatalf("no worker waits for the lock: %q; logs %q", got, r.ev.logs)
		}
		select {
		case d := <-r.ev.done:
			t.Fatalf("promote ended before the lock was released: ok %v, %q", d.OK, d.Error)
		default:
		}
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(4 * time.Second) // several stall periods
	if _, err := conn.ExecContext(context.Background(), "UNLOCK TABLES"); err != nil {
		t.Fatal(err)
	}
	var d proto.JobDone
	select {
	case d = <-r.ev.done:
		mysql.SkipIfLegacyRefused(t, d.Error)
	case <-time.After(5 * time.Minute):
		t.Fatal("promote did not finish")
	}
	res := promoteResult(t, d)
	if res.Applied != 3 || res.Unapplied != "" {
		t.Errorf("result = %+v; want 3 applied, none given up", res)
	}
	if r.ev.logged("diabaikan") {
		t.Errorf("transactions given up while a worker was busy: %q", r.ev.logs)
	}
	if n := count(t, r.rdb, "SELECT COUNT(*) FROM toko.t"); n != 3 {
		t.Errorf("rows = %d, want 3", n)
	}
	r.wantPromoted(res, proto.PromoteEmergency)
}

// TestPromoteLockMarginOnOwnClock (SEC-73): the lock's margin is the
// seconds the panel said were left, less what passed on this server's
// clock since the request; LockDeadline (the master's clock) is not used
// for it. A deadline far off on a skewed clock does not hide a lock about
// to end, and a deadline already past on a clock running behind does not
// refuse a lock with time left.
func TestPromoteLockMarginOnOwnClock(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	// 150 s left at the request; a minute passes on this server before
	// the margin is checked: 90 s < 2 minutes.
	var mu sync.Mutex
	base, calls := time.Now(), 0
	r.d.Now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls == 1 {
			return base
		}
		return base.Add(time.Minute)
	}
	p := r.params(proto.PromotePlanned)
	farOff := time.Now().Add(time.Hour)
	remaining := 150
	p.LockDeadline, p.LockRemainingSec = &farOff, &remaining
	r.wantFailed(r.run(p), "tenggat kunci master hampir habis; ulangi promote")

	// Ten minutes left at the request, the master's deadline already past
	// on its own clock: promoted.
	r.d.Now = nil
	past := time.Now().Add(-time.Hour)
	remaining = 600
	p.LockDeadline = &past
	r.wantPromoted(promoteResult(t, r.run(p)), proto.PromotePlanned)
}

// TestPromoteResumeStopsRestartedReplication (C-1): a MySQL restart
// between opening writes and RESET REPLICA ALL starts replication again;
// with a valid marker the resume stops it and completes instead of
// refusing.
func TestPromoteResumeStopsRestartedReplication(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.rdb, "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
	if n := count(t, r.rdb, "SELECT COUNT(*) FROM performance_schema.replication_applier_status WHERE SERVICE_STATE = 'ON'"); n != 1 {
		t.Fatalf("applier running = %d, want replication running", n)
	}
	at := time.Now().UTC().Truncate(time.Second)
	if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromotePlanned, OldSource: r.source, At: at}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mysql.SetReadPeer(func(context.Context, proto.PeerCred, time.Duration) mysql.PeerState {
		t.Error("resume read the old master")
		return mysql.PeerState{}
	}))
	res := promoteResult(t, r.run(r.params(proto.PromotePlanned)))
	if !res.Resumed || res.Mode != proto.PromotePlanned {
		t.Errorf("result = %+v; want resumed", res)
	}
	r.wantPromoted(res, proto.PromotePlanned)
}

// TestPromoteRefusesNearLockDeadline: less than two minutes left on the
// master's lock: replication is started again and the promotion refused.
func TestPromoteRefusesNearLockDeadline(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	p := r.params(proto.PromotePlanned)
	deadline := time.Now().Add(time.Minute)
	p.LockDeadline = &deadline
	r.wantFailed(r.run(p), "tenggat kunci master hampir habis; ulangi promote")
	if !strings.Contains(strings.Join(r.ev.logs, "\n"), "replikasi dijalankan kembali") {
		t.Errorf("logs = %q; want replication restarted", r.ev.logs)
	}
}

// TestPromoteRefusedWhileStartLockCannotBeReleased: a replica that still
// carries the start lock of a quarantine releases it before the promote
// job starts; when it cannot, mysql.promote is refused and the lock stays.
func TestPromoteRefusedWhileStartLockCannotBeReleased(t *testing.T) {
	r := newPromoteRig(t)
	h := r.replica.Host()
	if err := mysql.WriteStartLock(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	lock, _ := mysql.StartLockPath(h.Layout())
	restore := mysql.SetWriteConfigHook(func(string) error { return errors.New("disk penuh (test)") })
	wantRefused(t, "promote with the start lock stuck", r.dispatch("mysql.promote", r.params(proto.PromoteEmergency)),
		"server ini masih membawa kunci start dari karantina dan kunci itu tidak bisa dilepas: ", "disk penuh (test)", "; promote ditolak")
	restore()
	if line, file := lineAndFile(t, h, lock); !line || !file {
		t.Errorf("after the refusal: line=%v file=%v", line, file)
	}
	r.wantFailed(r.run(r.params(proto.PromoteEmergency)), "bukan keadaan darurat")
	if line, file := lineAndFile(t, h, lock); line || file {
		t.Errorf("after the promote started: line=%v file=%v; want released", line, file)
	}
}

// TestPromotePersistsReadOnlyBeforeReleasingStartLock: the start lock of a
// replica goes before its promotion only after read_only and
// super_read_only are PERSISTed ON again, even with this run's proof from
// earlier: a promote job that fails after the release never leaves the
// replica without its lock and with the flags persisted OFF.
func TestPromotePersistsReadOnlyBeforeReleasingStartLock(t *testing.T) {
	r := newPromoteRig(t)
	h := r.replica.Host()
	if err := mysql.WriteStartLock(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	lock, _ := mysql.StartLockPath(h.Layout())
	r.d.SetStartLockProved(true)
	execAll(t, r.rdb, "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
	done := r.run(r.params(proto.PromoteEmergency))
	if line, file := lineAndFile(t, h, lock); line || file {
		t.Errorf("after the promote started: line=%v file=%v; want released", line, file)
	}
	if ro, sro := persisted(t, r.rdb, "read_only"), persisted(t, r.rdb, "super_read_only"); ro != "ON" || sro != "ON" {
		t.Errorf("persisted read_only=%q super_read_only=%q after the release; want both ON", ro, sro)
	}
	// Read-only again, the job goes on to its own checks (the master is up).
	r.wantFailed(done, "bukan keadaan darurat")
}

// TestOpenSuperResendBothFlags (M-1): a resume decides on both flags. A
// promote whose first write-opening statement was applied and stored,
// and whose second was not (no restart since: both flags read OFF, while
// super_read_only=ON is still stored), resumes and sends the second
// statement again, so that no restart makes the new master read-only.
func TestOpenSuperResendBothFlags(t *testing.T) {
	r := newPromoteRig(t)
	at := time.Now().UTC().Truncate(time.Second)
	if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromotePlanned, OldSource: r.source, At: at}); err != nil {
		t.Fatal(err)
	}
	// The earlier run: STOP REPLICA, then the first statement only.
	execAll(t, r.rdb, "STOP REPLICA", "SET PERSIST read_only = OFF")
	if sro, ro := readOnly(t, r.rdb); sro || ro {
		t.Fatalf("before the rerun: super_read_only=%v read_only=%v, want both off", sro, ro)
	}
	if got := persisted(t, r.rdb, "super_read_only"); got != "ON" {
		t.Fatalf("before the rerun: stored super_read_only = %q, want ON", got)
	}
	peer := &fakePeer{}
	t.Cleanup(mysql.SetReadPeer(peer.read))
	t.Cleanup(mysql.SetProbePeer(func(context.Context, string, int, time.Duration) error {
		t.Error("the rerun probed the old master")
		return nil
	}))
	res := promoteResult(t, r.run(r.params(proto.PromotePlanned)))
	if !res.Resumed || res.Mode != proto.PromotePlanned {
		t.Errorf("result = %+v; want resumed as planned", res)
	}
	if n := peer.count(); n != 0 {
		t.Errorf("the rerun read the old master %d times; a resume does not verify again", n)
	}
	r.wantPromoted(res, proto.PromotePlanned)
}

// TestOpenRefuseExplicit (M-8): on read_only ON with super_read_only OFF a
// verdict that neither refuses nor opens is refused all the same: nothing
// is stopped, reset or pinned, and the flags stay as they were.
func TestOpenRefuseExplicit(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.rdb, "SET GLOBAL super_read_only = OFF")
	t.Cleanup(mysql.SetLockedVerdict(func(*mysql.Driver, *jobs.Job, *sql.DB, proto.PromoteParams, bool) (bool, error) {
		return false, nil
	}))
	d := r.run(r.params(proto.PromotePlanned))
	if d.OK || !strings.Contains(d.Error, mysql.TextPromoteAppsLocked) {
		t.Fatalf("promote on read_only ON, super_read_only OFF = ok %v, %q; want refused with textPromoteAppsLocked", d.OK, d.Error)
	}
	if sro, ro := readOnly(t, r.rdb); sro || !ro {
		t.Errorf("after the refusal: super_read_only=%v read_only=%v; want OFF, ON as before", sro, ro)
	}
	if got := pinFile(t, r.dir, mysql.RoleFile); got != "replica" {
		t.Errorf("role pin after the refusal = %q, want replica", got)
	}
	if n := count(t, r.rdb, "SELECT COUNT(*) FROM performance_schema.replication_connection_configuration"); n != 1 {
		t.Errorf("%d replication channels after the refusal, want 1", n)
	}
}

// TestNoChannelCheckedBeforeLockedVerdict (Task 20a M-A): a pinned
// replica with no replication channel is refused as such before step 1
// reads the old master or compares transactions (lockedVerdict), on both
// flags ON and on read_only ON with super_read_only OFF: it gets no text
// about the old master and is never opened as the master in fact. A server
// holding the marker of an earlier run of this promotion (whose channel
// that run removed after opening writes) goes the way of D13b instead: the
// old master's proof (oldMasterProof), never lockedVerdict; here the old
// master is writable, so it is refused with P264.
func TestNoChannelCheckedBeforeLockedVerdict(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.rdb, "STOP REPLICA", "RESET REPLICA ALL")
	var mu sync.Mutex
	calls := 0
	t.Cleanup(mysql.SetLockedVerdict(func(*mysql.Driver, *jobs.Job, *sql.DB, proto.PromoteParams, bool) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		return false, nil
	}))
	verdicts := func() int {
		mu.Lock()
		defer mu.Unlock()
		return calls
	}
	const want = "replikasi tidak dikonfigurasi di server ini; tidak ada yang bisa dipromosikan"
	wantMarker := fmt.Sprintf(p264, r.source, stateWritable)
	for _, tc := range []struct {
		name, flags string
		marker      bool
		verdicts    int
		want        string
	}{
		{"on_on", "SET GLOBAL super_read_only = ON", false, 0, want},
		{"read_only_only", "SET GLOBAL super_read_only = OFF", false, 0, want},
		{"earlier run's marker", "SET GLOBAL super_read_only = ON", true, 0, wantMarker},
	} {
		execAll(t, r.rdb, tc.flags)
		if tc.marker {
			if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromotePlanned, OldSource: r.source,
				At: time.Now().UTC().Truncate(time.Second)}); err != nil {
				t.Fatal(err)
			}
		}
		before := verdicts()
		for _, mode := range []string{proto.PromotePlanned, proto.PromoteEmergency} {
			if d := r.run(r.params(mode)); d.OK || d.Error != tc.want {
				t.Errorf("%s, %s: promote = ok %v, %q; want %q", tc.name, mode, d.OK, d.Error, tc.want)
			}
		}
		if got := verdicts() - before; got != 2*tc.verdicts {
			t.Errorf("%s: lockedVerdict asked %d times, want %d", tc.name, got, 2*tc.verdicts)
		}
		if got := pinFile(t, r.dir, mysql.RoleFile); got != "replica" {
			t.Errorf("%s: role pin = %q, want replica", tc.name, got)
		}
	}
}

// expiredMarkerRefused makes the rig's replica writable with replication
// stopped under a promoting marker from two hours ago, runs a promote
// (refused, P158: the old master reads writable) and returns the marker and
// its file as written.
func expiredMarkerRefused(t *testing.T) (*promoteRig, mysql.Promoting, []byte) {
	t.Helper()
	r := newPromoteRig(t)
	execAll(t, r.rdb, "STOP REPLICA", "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
	marker := mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: r.source,
		At: time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)}
	if err := r.d.Pins().WritePromoting(marker); err != nil {
		t.Fatal(err)
	}
	file, err := os.ReadFile(filepath.Join(r.dir, mysql.PromotingFile))
	if err != nil {
		t.Fatal(err)
	}
	d := r.run(r.params(proto.PromotePlanned))
	cause := fmt.Sprintf(causeOld, marker.At.Format(time.RFC3339))
	if want := fmt.Sprintf(p158, r.source, cause, stateWritable); d.OK || d.Error != want {
		t.Fatalf("promote on an expired marker = ok %v\n got %q\nwant %q", d.OK, d.Error, want)
	}
	return r, marker, file
}

// TestExpiredMarkerRefusedAndKept (N-3): a promote resume on a marker
// older than an hour is refused with P158 (the old master writable) and the marker stays, byte for
// byte: it is what keeps the candidate's writes from a load.
func TestExpiredMarkerRefusedAndKept(t *testing.T) {
	r, _, file := expiredMarkerRefused(t)
	got, err := os.ReadFile(filepath.Join(r.dir, mysql.PromotingFile))
	if err != nil {
		t.Fatalf("promoting marker after the refusal: %v", err)
	}
	if !bytes.Equal(got, file) {
		t.Errorf("promoting marker changed:\n got %s\nwant %s", got, file)
	}
	if got := pinFile(t, r.dir, mysql.RoleFile); got != "replica" {
		t.Errorf("role pin = %q, want replica", got)
	}
	if sro, ro := readOnly(t, r.rdb); sro || ro {
		t.Errorf("flags changed by the refusal: super_read_only=%v read_only=%v", sro, ro)
	}
}

// TestExpiredMarkerStillGuardsLoads (N-3): after that refusal the loads
// and the filter are still refused under the marker (P107), and the
// candidate's data stays.
func TestExpiredMarkerStillGuardsLoads(t *testing.T) {
	r, marker, _ := expiredMarkerRefused(t)
	execAll(t, r.rdb, "INSERT INTO toko.t VALUES (100)")
	since := marker.At.Format(time.RFC3339)
	for cmd, params := range map[string]any{
		"mysql.dropDatabases": proto.DropDatabasesParams{Databases: []string{"toko"}},
		"mysql.cloneFrom": proto.SnapshotParams{Host: "127.0.0.1", Port: r.master.Port, User: "dbpanel_cek",
			Password: replPassword},
		"mysql.setReplicationFilter": proto.ReplicationFilterParams{Databases: []string{"toko"}},
	} {
		wantRefusalText(t, cmd+" after the expired refusal", r.dispatch(cmd, params), fmt.Sprintf(p182, r.source, since, cmd))
	}
	if n := count(t, r.rdb, "SELECT COUNT(*) FROM toko.t WHERE id = 100"); n != 1 {
		t.Errorf("candidate's own row after the refused loads: %d; want 1", n)
	}
	if n := count(t, r.rdb, "SELECT COUNT(*) FROM performance_schema.replication_connection_status WHERE SERVICE_STATE <> 'OFF'"); n != 0 {
		t.Errorf("candidate's receiver is running (%d)", n)
	}
}

// TestRelockThenVerifiedPromoteOverwritesOldMarker (N-3): the exit the old
// refusal named works with the marker kept: "Kunci kembali" (mysql.setReadOnly
// on), then promote again takes the verified path, which writes its own
// marker over the old one and, once promoted, removes it.
func TestRelockThenVerifiedPromoteOverwritesOldMarker(t *testing.T) {
	r, marker, _ := expiredMarkerRefused(t)
	if resp := r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: true}); !resp.OK {
		t.Fatalf("mysql.setReadOnly on = %+v", resp)
	}
	if sro, ro := readOnly(t, r.rdb); !sro || !ro {
		t.Fatalf("after Kunci kembali: super_read_only=%v read_only=%v", sro, ro)
	}
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	// The old record is an emergency record, which has no lock key: the
	// finishing rule takes it only beside an old master that has no lock
	// marker (spec section 8), so that is the old master here.
	noMarker := func(st mysql.PeerState) mysql.PeerState {
		if st.Reachable {
			st.MarkerUser, st.MarkerErr = "dbpanel_cek@%", nil
			st.MarkerA, st.MarkerC = mysql.PromoteMarker{}, mysql.PromoteMarker{}
		}
		return st
	}
	base := mysql.CurrentReadPeerMarked()
	t.Cleanup(mysql.SetReadPeerMarked(func(ctx context.Context, c proto.PeerCred, d time.Duration, sign string) mysql.PeerState {
		return noMarker(base(ctx, c, d, sign))
	}))

	stop := crashAt(t, "before-open")
	if d := r.run(r.params(proto.PromotePlanned)); d.OK || !strings.Contains(d.Error, "crash at before-open") {
		t.Fatalf("crashed promote = ok %v, %q", d.OK, d.Error)
	}
	stop()
	m, ok, err := r.d.Pins().ReadPromoting()
	if err != nil || !ok {
		t.Fatalf("promoting marker after the verified run's crash = %v, %v", ok, err)
	}
	if !m.At.After(marker.At.Add(time.Hour)) || m.Mode != proto.PromotePlanned || m.OldSource != r.source {
		t.Errorf("marker = %+v; want this run's (planned, now), not the old %+v", m, marker)
	}

	peer := &fakePeer{}
	peer.set(noMarker(mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: gtidExecuted(t, r.mdb)}))
	t.Cleanup(mysql.SetReadPeer(peer.read))
	res := promoteResult(t, r.run(r.params(proto.PromotePlanned)))
	if res.Resumed {
		t.Errorf("result = %+v; want a verified run, not a resume", res)
	}
	r.wantPromoted(res, proto.PromotePlanned)
	if _, ok, err := r.d.Pins().ReadPromoting(); ok || err != nil {
		t.Errorf("promoting marker after the promotion: %v, %v; want none", ok, err)
	}
}
