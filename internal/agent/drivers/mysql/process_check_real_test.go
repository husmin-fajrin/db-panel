package mysql_test

// The process check ("is this the server's own MySQL?") on a real mysqld.
// One top-level test per process.

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/probe"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const pcPassword = "Pemantau-123456"

// pcDriver is a Driver over l with p stored as the admin account.
func pcDriver(inst *testmysql.Instance, l mysql.Layout, p proto.ConnectParams) *mysql.Driver {
	creds := &memCreds{p: p}
	return &mysql.Driver{Host: mysql.NewHost(l, inst.Service(), creds, probe.RealSystem(), nil),
		Creds: creds, Sys: probe.RealSystem()}
}

// pcTCP is an account of inst reached at 127.0.0.1.
func pcTCP(t *testing.T, inst *testmysql.Instance) proto.ConnectParams {
	t.Helper()
	execAll(t, rootDB(t, inst), "CREATE USER pemantau@'%' IDENTIFIED BY '"+pcPassword+"'",
		"GRANT PROCESS, REPLICATION CLIENT ON *.* TO pemantau@'%'")
	return proto.ConnectParams{User: "pemantau", Password: pcPassword, Host: "127.0.0.1", Port: inst.Port}
}

var pcSocket = proto.ConnectParams{User: "root"}

// pcWant takes a health report of d and checks the answer in it, logging
// what the check took.
func pcWant(t *testing.T, what string, d *mysql.Driver, result, reason string) {
	t.Helper()
	var took time.Duration
	defer mysql.WrapProcessCheck(func(run func() (string, string)) (string, string) {
		start := time.Now()
		r, why := run()
		took = time.Since(start)
		return r, why
	})()
	s := d.Snapshot(context.Background())
	if !s.MySQLOK {
		t.Fatalf("%s: MySQL not read: %q", what, s.MySQLError)
	}
	t.Logf("%s: %s/%s in %v", what, s.ProcessCheck, s.ProcessReason, took)
	if s.ProcessCheck != result || s.ProcessReason != reason {
		t.Errorf("%s: process check = %q, %q; want %q, %q", what, s.ProcessCheck, s.ProcessReason, result, reason)
	}
}

func TestProcessCheckRealSameSocket(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	d := pcDriver(inst, inst.Layout(), pcSocket)
	pcWant(t, "first report", d, proto.ProcessSame, proto.ProcessReasonDataDir)
	// The pool replaces a connection the server ended by itself (ledger
	// U8): the check judges the new one.
	root := rootDB(t, inst)
	for _, id := range otherRootConns(t, root) {
		execAll(t, root, "KILL "+strconv.FormatInt(id, 10))
	}
	pcWant(t, "after the connection was replaced", d, proto.ProcessSame, proto.ProcessReasonDataDir)
}

func TestProcessCheckRealSameTCP(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	d := pcDriver(inst, inst.Layout(), pcTCP(t, inst))
	for range 5 {
		pcWant(t, "over TCP", d, proto.ProcessSame, proto.ProcessReasonDataDir)
	}
}

func TestProcessCheckRealDifferentSocket(t *testing.T) {
	own := testmysql.Start(t, testmysql.Options{})
	second := testmysql.Start(t, testmysql.Options{})
	l := own.Layout()
	l.Socket = second.Socket             // the second MySQL answers on the agent's address
	defer mysql.SetRediscoverLayout(l)() // not the one of this machine's MySQL
	d := pcDriver(own, l, pcSocket)
	pcWant(t, "a second mysqld beside the service's", d, proto.ProcessDifferent, proto.ProcessReasonOtherDataDir)
	own.Stop(t) // and with the service's MySQL dead, its pid file gone
	pcWant(t, "the service's MySQL stopped", d, proto.ProcessDifferent, proto.ProcessReasonOtherDataDir)
}

func TestProcessCheckRealDifferentTCP(t *testing.T) {
	own := testmysql.Start(t, testmysql.Options{})
	second := testmysql.Start(t, testmysql.Options{})
	defer mysql.SetRediscoverLayout(own.Layout())() // not the one of this machine's MySQL
	d := pcDriver(own, own.Layout(), pcTCP(t, second))
	pcWant(t, "a second mysqld beside the service's", d, proto.ProcessDifferent, proto.ProcessReasonOtherDataDir)
	own.Stop(t)
	pcWant(t, "the service's MySQL stopped", d, proto.ProcessDifferent, proto.ProcessReasonOtherDataDir)
}

func TestProcessCheckRealSymlinkedDataDir(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	l := inst.Layout()
	link := filepath.Join(t.TempDir(), "data")
	if err := os.Symlink(inst.DataDir, link); err != nil {
		t.Fatal(err)
	}
	l.DataDir, l.PIDFile = link, "" // only the directory can say "same"
	pcWant(t, "over the socket", pcDriver(inst, l, pcSocket), proto.ProcessSame, proto.ProcessReasonDataDir)
	pcWant(t, "over TCP", pcDriver(inst, l, pcTCP(t, inst)), proto.ProcessSame, proto.ProcessReasonDataDir)
}

func TestProcessCheckRealUnknownDataDir(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	l := inst.Layout()
	l.DataDir = ""
	defer mysql.SetRediscoverLayout(l)()
	pcWant(t, "the pid file names it", pcDriver(inst, l, pcSocket), proto.ProcessUnknown, proto.ProcessReasonNoDataDir)
	l.PIDFile = ""
	pcWant(t, "nothing to compare with", pcDriver(inst, l, pcSocket), proto.ProcessUnknown, proto.ProcessReasonNoDataDir)
}

// The data directory moved, the old folder still there, since the agent read
// the layout.
func TestProcessCheckRealMovedDataDir(t *testing.T) {
	old := testmysql.Start(t, testmysql.Options{})
	now := testmysql.Start(t, testmysql.Options{})
	stale := now.Layout()
	stale.DataDir, stale.PIDFile = old.DataDir, old.Layout().PIDFile
	old.Stop(t)
	defer mysql.SetRediscoverLayout(now.Layout())()
	pcWant(t, "moved data directory", pcDriver(now, stale, pcSocket), proto.ProcessSame, proto.ProcessReasonDataDir)
}

// A check that panics costs its answer, not the health report.
func TestProcessCheckRealPanicKeepsReport(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	d := pcDriver(inst, inst.Layout(), pcSocket)
	defer mysql.WrapProcessCheck(func(func() (string, string)) (string, string) { panic("boom") })()
	s := d.Snapshot(context.Background())
	if !s.MySQLOK || s.ServerUUID == "" || s.ProcessCheck != proto.ProcessUnknown || s.ProcessReason != proto.ProcessReasonError {
		t.Errorf("report after a panic: ok=%v uuid=%q check=%q reason=%q", s.MySQLOK, s.ServerUUID, s.ProcessCheck, s.ProcessReason)
	}
}

// The check only reports: with it answering "different", connect, a job and
// quarantine run as before.
func TestProcessCheckRealRefusesNothing(t *testing.T) {
	defer mysql.WrapProcessCheck(func(func() (string, string)) (string, string) {
		return proto.ProcessDifferent, proto.ProcessReasonOtherDataDir
	})()

	master := testmysql.Start(t, testmysql.Options{})
	replica := testmysql.Start(t, testmysql.Options{})
	mdb := rootDB(t, master)
	fillMaster(t, mdb)
	dumpUser(t, mdb)
	rig := rootRig(replica)
	resp := rig.reg.Dispatch(context.Background(), proto.Request{ID: "1", Cmd: "mysql.connect", Params: mustJSON(t, pcSocket)})
	if !resp.OK {
		t.Fatalf("connect: %+v", resp.Error)
	}
	snapshotResult(t, rig.run(t, "mysql.dumpFrom", dumpParams(master, "a")))

	q, cm := queuedQuarantineRig(t, "first")
	creds := &memCreds{p: pcSocket}
	q.d.Creds, q.d.Host = creds, cm.inst.HostWith(creds)
	if s := q.d.Snapshot(context.Background()); s.ProcessCheck != proto.ProcessDifferent {
		t.Fatalf("the check was not forced: %q (%q)", s.ProcessCheck, s.MySQLError)
	}
	decode[proto.ConnectResult](t, q.dispatch("mysql.connect", pcSocket))
	if res := decode[proto.QuarantineResult](t, q.dispatch("mysql.quarantine", quarantineParams)); !res.Applied {
		t.Errorf("quarantine = %+v", res)
	}
}
