package mysql_test

import (
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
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

// The orders of the load rule on a real mysqld (spec 5.2a, R223): each row
// is its own subtest, run alone under the mysqld lock. The "source" of a
// load is an address nothing listens on: the rule acts before the source
// is contacted, and what a row asserts is the state of this server and of
// its pins afterwards. A real source is the panel's end-to-end test
// (TestE2EOpenThenLoadLocksFirst).

const deadSrc = "127.0.0.1:1"

type realLd struct {
	t    *testing.T
	inst *testmysql.Instance
	db   *sql.DB
	d    *mysql.Driver
	reg  *commands.Registry
	dir  string
	ev   *jobEvents
}

func newRealLd(t *testing.T, role, source string, opts testmysql.Options) *realLd {
	t.Helper()
	inst := testmysql.Start(t, opts)
	r := &realLd{t: t, inst: inst, db: rootDB(t, inst), dir: pinDir(t, role, source)}
	r.ev = &jobEvents{done: make(chan proto.JobDone, 4)}
	runner := jobs.NewRunner(r.ev, slog.New(slog.NewTextHandler(io.Discard, nil)))
	creds := &memCreds{p: proto.ConnectParams{User: "root"}}
	r.d = &mysql.Driver{Host: inst.HostWith(creds), Creds: creds, PinDir: r.dir, Jobs: runner, LiftLock: filepath.Join(t.TempDir(), "lift.lock"),
		SeenPath: filepath.Join(t.TempDir(), "replicas-seen"), SalvageDir: filepath.Join(t.TempDir(), "salvage")}
	r.reg = commands.NewRegistry()
	r.d.Register(r.reg)
	return r
}

func (r *realLd) dispatch(cmd string, params any) proto.Response {
	r.t.Helper()
	return dispatchOn(r.t, r.reg, cmd, verified(r.t, r.d.Host, params))
}

// state reads both flags and the stored values.
func (r *realLd) state() (ro, sro bool, stored map[string]string) {
	r.t.Helper()
	var a, b int
	if err := r.db.QueryRow("SELECT @@global.read_only, @@global.super_read_only").Scan(&a, &b); err != nil {
		r.t.Fatal(err)
	}
	stored = map[string]string{}
	rows, err := r.db.Query("SELECT VARIABLE_NAME, VARIABLE_VALUE FROM performance_schema.persisted_variables WHERE VARIABLE_NAME IN ('read_only','super_read_only')")
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			r.t.Fatal(err)
		}
		stored[k] = strings.ToUpper(v)
	}
	return a != 0, b != 0, stored
}

func (r *realLd) wantLocked(what string) {
	r.t.Helper()
	ro, sro, st := r.state()
	if !ro || !sro || st["read_only"] != "ON" || st["super_read_only"] != "ON" {
		r.t.Errorf("%s: flags %v/%v stored %v, want ON/ON stored ON/ON", what, ro, sro, st)
	}
}

// waitJob waits for the one job the command started.
func (r *realLd) waitJob() proto.JobDone {
	r.t.Helper()
	select {
	case done := <-r.ev.done:
		mysql.SkipIfLegacyRefused(r.t, done.Error)
		return done
	case <-time.After(2 * time.Minute):
		r.t.Fatal("the job did not end")
	}
	return proto.JobDone{}
}

// channel makes a default channel to the dead source, as an earlier
// configure left it.
func (r *realLd) channel() {
	r.t.Helper()
	execAll(r.t, r.db, "CHANGE REPLICATION SOURCE TO SOURCE_HOST='127.0.0.1', SOURCE_PORT=1, SOURCE_USER='dbpanel_cek', SOURCE_PASSWORD='x', SOURCE_AUTO_POSITION=1")
}

func (r *realLd) open() {
	r.t.Helper()
	execAll(r.t, r.db, "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
}

func realLoads() []struct {
	name   string
	cmd    string
	params any
	job    bool
} {
	return []struct {
		name   string
		cmd    string
		params any
		job    bool
	}{
		{"configureReplication", "mysql.configureReplication", proto.ReplicationSourceParams{Host: "127.0.0.1", Port: 1, User: "dbpanel_cek", Password: "rahasia"}, false},
		{"startReplica", "mysql.startReplica", nil, false},
		{"startUntil", "mysql.startUntil", proto.StartUntilParams{GTIDSet: "3e11fa47-71ca-11e1-9e33-c80aa9429562:1-5", TimeoutSec: 1}, false},
		{"dumpFrom", "mysql.dumpFrom", proto.SnapshotParams{Host: "127.0.0.1", Port: 1, User: "dbpanel_dump_0123abcd", Password: "rahasia", Databases: []string{"a"}}, true},
		{"cloneFrom", "mysql.cloneFrom", proto.SnapshotParams{Host: "127.0.0.1", Port: 1, User: "dbpanel_cek", Password: "rahasia"}, true},
	}
}

// TestLoadRuleOrdersReal: one subtest per row of the spec's table of
// orders.
func TestLoadRuleOrdersReal(t *testing.T) {
	// Rows 1: the server was opened first, then each of the five commands.
	for _, c := range realLoads() {
		t.Run("open then "+c.name, func(t *testing.T) {
			r := newRealLd(t, "replica", deadSrc, testmysql.Options{})
			r.channel()
			r.open()
			if ro, sro, _ := r.state(); ro || sro {
				t.Fatalf("setup: flags %v/%v, want OFF/OFF", ro, sro)
			}
			resp := r.dispatch(c.cmd, c.params)
			if resp.OK && c.job {
				r.waitJob()
			}
			if resp.Error != nil && strings.Contains(resp.Error.Message, "tidak bisa dipastikan baca-saja") {
				t.Fatalf("refused by the load rule: %s", resp.Error.Message)
			}
			r.wantLocked(c.name + " after an open")
		})
	}

	// A load, then the open: the open meets the evidence and is refused.
	t.Run("load first then open", func(t *testing.T) {
		r := newRealLd(t, "", "", testmysql.Options{})
		r.open()
		if resp := r.dispatch("mysql.configureReplication", realLoads()[0].params); !resp.OK {
			t.Fatalf("configureReplication = %+v", resp.Error)
		}
		r.wantLocked("after the load")
		if resp := r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false}); resp.OK {
			t.Error("an open after a load was let through")
		}
		r.wantLocked("after the refused open")
		if got := pinFile(t, r.dir, mysql.SourceFile); got != "127.0.0.1:1" {
			t.Errorf("source pin = %q", got)
		}
	})

	// An open that arrives between the lock and the claim waits and is
	// refused (the hook stops the load there).
	t.Run("open between the lock and the load", func(t *testing.T) {
		r := newRealLd(t, "", "", testmysql.Options{})
		r.open()
		var once sync.Once
		var opener proto.Response
		done := make(chan struct{})
		restore := mysql.SetLoadHook(func(stage string) {
			once.Do(func() {
				go func() {
					opener = r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false})
					close(done)
				}()
				select {
				case <-done:
					t.Error("the opener ran between the lock and the claim")
				case <-time.After(500 * time.Millisecond):
				}
				if ro, sro, _ := r.state(); !ro || !sro {
					t.Errorf("flags between the lock and the claim = %v/%v", ro, sro)
				}
			})
		})
		defer restore()
		if resp := r.dispatch("mysql.configureReplication", realLoads()[0].params); !resp.OK {
			t.Fatalf("configureReplication = %+v", resp.Error)
		}
		<-done
		if opener.OK {
			t.Error("the opener was let through after the claim")
		}
		r.wantLocked("at the end")
	})

	// An open first, a load that arrives while it is opening waits, then
	// locks the server again and says so.
	t.Run("load while an open runs", func(t *testing.T) {
		r := newRealLd(t, "", "", testmysql.Options{})
		var once sync.Once
		var load proto.Response
		done := make(chan struct{})
		stop := make(chan struct{})
		defer close(stop)
		// Lock first: a fresh server starts writable, and the poller must
		// only ever see the open made by the opener below.
		execAll(t, r.db, "SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON")
		go func() {
			// The opener's OpenWrites is quick; poll the flags and start
			// the load as soon as the server is open: the mutex is held
			// until OpenWrites is over, so the load finds it open.
			for {
				select {
				case <-stop:
					return
				default:
				}
				var a, b int
				if err := r.db.QueryRow("SELECT @@global.read_only, @@global.super_read_only").Scan(&a, &b); err == nil && a == 0 && b == 0 {
					once.Do(func() {
						load = r.dispatch("mysql.configureReplication", realLoads()[0].params)
						close(done)
					})
					return
				}
				time.Sleep(time.Millisecond)
			}
		}()
		if resp := r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false}); !resp.OK {
			t.Fatalf("open = %+v", resp.Error)
		}
		select {
		case <-done:
		case <-time.After(time.Minute):
			t.Fatal("the load did not finish")
		}
		if !load.OK {
			t.Fatalf("load = %+v", load.Error)
		}
		r.wantLocked("after the load")
	})

	// The agent dies between the lock and the claim.
	t.Run("agent restart between the lock and the claim", func(t *testing.T) {
		r := newRealLd(t, "", "", testmysql.Options{})
		r.open()
		restore := mysql.SetLoadHook(func(string) { panic("agent died") })
		func() {
			defer func() { _ = recover() }()
			r.dispatch("mysql.configureReplication", realLoads()[0].params)
		}()
		restore()
		r.wantLocked("after the death")
		if got := pinFile(t, r.dir, mysql.SourceFile); got != "" {
			t.Errorf("source pin after the death = %q, want none", got)
		}
		var n int
		if err := r.db.QueryRow("SELECT COUNT(*) FROM performance_schema.replication_connection_configuration").Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("a channel exists after the death: %d", n)
		}
		// The next agent run finishes the load.
		reg2 := commands.NewRegistry()
		d2 := &mysql.Driver{Host: r.inst.Host(), PinDir: r.dir, Jobs: r.d.Jobs, LiftLock: filepath.Join(t.TempDir(), "lift.lock")}
		d2.Register(reg2)
		if resp := dispatchOn(t, reg2, "mysql.configureReplication", verified(t, d2.Host, realLoads()[0].params)); !resp.OK {
			t.Fatalf("configureReplication after the restart = %+v", resp.Error)
		}
		r.wantLocked("after the next agent")
	})

	// startReplica and startUntil claim nothing; an open after them meets
	// the channel.
	for _, c := range realLoads()[1:3] {
		t.Run(c.name+" without a claim then open", func(t *testing.T) {
			r := newRealLd(t, "", "", testmysql.Options{})
			r.channel()
			r.open()
			r.dispatch(c.cmd, c.params)
			r.wantLocked("after " + c.name)
			if resp := r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false}); resp.OK {
				t.Error("an open on a server with a channel was let through")
			}
			r.wantLocked("after the refused open")
		})
	}

	// configure{master} after a load is refused by the evidence.
	t.Run("configure master after a load", func(t *testing.T) {
		r := newRealLd(t, "", "", testmysql.Options{})
		r.open()
		if resp := r.dispatch("mysql.configureReplication", realLoads()[0].params); !resp.OK {
			t.Fatalf("configureReplication = %+v", resp.Error)
		}
		resp := r.dispatch("mysql.configure", proto.ConfigureParams{Role: "master"})
		if resp.OK {
			t.Error("configure master after a load was let through")
		}
		r.wantLocked("after the refused configure")
	})

	// Commands that need a channel send neither CHANGE nor START on a
	// server without one, and never lock it.
	t.Run("commands that need a channel", func(t *testing.T) {
		r := newRealLd(t, "replica", deadSrc, testmysql.Options{})
		r.open()
		for _, c := range []struct {
			cmd    string
			params any
		}{
			{"mysql.setReplicationFilter", proto.ReplicationFilterParams{Databases: []string{"toko"}}},
			{"mysql.repoint", proto.RepointParams{NewMaster: proto.PeerCred{Host: "10.0.0.2", Port: 3306, User: "dbpanel_cek", Password: "rahasia"},
				ReplUser: "dbpanel_r12_4fa19c03", ReplPassword: "rahasia"}},
		} {
			resp := r.dispatch(c.cmd, c.params)
			if resp.Error != nil && strings.Contains(resp.Error.Message, "tidak bisa dipastikan baca-saja") {
				t.Errorf("%s got P430", c.cmd)
			}
		}
		if ro, sro, _ := r.state(); ro || sro {
			t.Errorf("flags = %v/%v: a command that needs a channel locked the server", ro, sro)
		}
		// mysql.resetReplica is not a load, but spec 5.2b (R225) has it
		// store read-only first on a replica, channel or not.
		if resp := r.dispatch("mysql.resetReplica", nil); !resp.OK {
			t.Errorf("resetReplica on a replica without a channel = %+v", resp.Error)
		}
		if ro, sro, _ := r.state(); !ro || !sro {
			t.Errorf("flags = %v/%v after resetReplica on a replica, want ON/ON (spec 5.2b)", ro, sro)
		}
	})

	// A pinned master refuses all five loads (A1); once the role is
	// released, a load locks the server itself.
	t.Run("pinned master then release then load", func(t *testing.T) {
		r := newRealLd(t, "master", "", testmysql.Options{})
		r.open()
		for _, c := range realLoads() {
			resp := r.dispatch(c.cmd, c.params)
			if resp.OK || resp.Error == nil || strings.Contains(resp.Error.Message, "tidak bisa dipastikan baca-saja") {
				t.Errorf("%s on a pinned master = %+v, want the role refusal", c.cmd, resp)
			}
		}
		if ro, sro, _ := r.state(); ro || sro {
			t.Errorf("a pinned master was locked: %v/%v", ro, sro)
		}
		// The panel never releases a master; root's set-role unassigned
		// removes the pins.
		if err := os.Remove(filepath.Join(r.dir, mysql.RoleFile)); err != nil {
			t.Fatal(err)
		}
		if resp := r.dispatch("mysql.configureReplication", realLoads()[0].params); !resp.OK {
			t.Fatalf("configureReplication after the release = %+v", resp.Error)
		}
		r.wantLocked("after the release and the load")
	})

	// A load, then a restart of mysqld: the server comes back read-only
	// for every account (the stored values), also for the apps-only
	// server that was writable before the load.
	for _, c := range realLoads()[:3] {
		t.Run("open then "+c.name+" then restart", func(t *testing.T) {
			r := newRealLd(t, "replica", deadSrc, testmysql.Options{})
			r.channel()
			r.open()
			r.dispatch(c.cmd, c.params)
			r.wantLocked("after " + c.name)
			r.inst.Restart(t)
			r.wantLocked("after the restart")
		})
	}

	// persisted_globals_load OFF and no read_only in the configuration:
	// the server cannot be made to start read-only; the load is refused
	// with the cause, and nothing is loaded.
	t.Run("persisted_globals_load OFF then a load", func(t *testing.T) {
		r := newRealLd(t, "replica", deadSrc, testmysql.Options{ExtraArgs: []string{"--persisted-globals-load=OFF"}})
		r.channel()
		r.open()
		resp := r.dispatch("mysql.startReplica", nil)
		if resp.OK || resp.Error == nil || !strings.Contains(resp.Error.Message, wantCauseNotReadOnly) {
			t.Fatalf("startReplica = %+v, want P430 with the persisted_globals_load cause", resp)
		}
		if ro, sro, _ := r.state(); !ro || !sro {
			t.Errorf("flags after the refusal = %v/%v, want ON/ON now", ro, sro)
		}
	})

	// dropDatabases ran (its own lift) and put the server back; the
	// stored values are still OFF: the load locks them, with P431's
	// second form.
	t.Run("dropDatabases then a load", func(t *testing.T) {
		r := newRealLd(t, "", "", testmysql.Options{})
		execAll(t, r.db, "CREATE DATABASE x", "SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON")
		if resp := r.dispatch("mysql.dropDatabases", proto.DropDatabasesParams{Databases: []string{"x"}}); !resp.OK {
			t.Fatalf("dropDatabases = %+v", resp.Error)
		}
		var n int
		if err := r.db.QueryRow("SELECT COUNT(*) FROM information_schema.schemata WHERE schema_name = 'x'").Scan(&n); err != nil || n != 0 {
			t.Fatalf("database x after the drop: %d, %v", n, err)
		}
		resp := r.dispatch("mysql.configureReplication", realLoads()[0].params)
		if !resp.OK {
			t.Fatalf("configureReplication = %+v", resp.Error)
		}
		rs := decode[proto.ReplicaStatus](t, resp)
		if want := fmt.Sprintf(wantP431Stored, "mysql.configureReplication"); rs.Warning != want {
			t.Errorf("warning = %q, want %q", rs.Warning, want)
		}
		r.wantLocked("after the load")
	})

	// The dump's own lift during the load, and an open that arrives in
	// it: the open waits for the job and is refused when it gets in; the
	// server ends locked with the data loaded.
	t.Run("dump lift during the load plus an open", func(t *testing.T) {
		src := testmysql.Start(t, testmysql.Options{BindHostIP: true})
		sdb := rootDB(t, src)
		execAll(t, sdb, "CREATE DATABASE a", "CREATE TABLE a.t (id INT PRIMARY KEY)", "INSERT INTO a.t VALUES (1)")
		sreg := commands.NewRegistry()
		(&mysql.Driver{Host: src.Host(), Logger: slog.New(slog.DiscardHandler)}).Register(sreg)
		const user, pw = "dbpanel_dump_0badc0de", "dump-Secret-1"
		if resp := dispatchOn(t, sreg, "mysql.createDumpUser", proto.DumpUserParams{User: user, Password: pw, FromHost: testmysql.HostIP(t), RequireSSL: true}); !resp.OK {
			t.Fatalf("createDumpUser: %+v", resp.Error)
		}
		r := newRealLd(t, "", "", testmysql.Options{})
		r.open()
		resp := r.dispatch("mysql.dumpFrom", proto.SnapshotParams{Host: testmysql.HostIP(t), Port: src.Port, User: user, Password: pw, Databases: []string{"a"},
			SSL: true, CheckPassword: replPassword})
		if !resp.OK {
			t.Fatalf("dumpFrom = %+v", resp.Error)
		}
		// An open in the middle of the job (or right after it).
		opener := r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false})
		if done := r.waitJob(); !done.OK {
			t.Fatalf("the dump job failed: %s", done.Error)
		}
		if opener.OK {
			t.Error("an open during a load was let through")
		}
		var n int
		if err := r.db.QueryRow("SELECT COUNT(*) FROM a.t").Scan(&n); err != nil || n != 1 {
			t.Errorf("rows loaded = %d, %v; want 1", n, err)
		}
		r.wantLocked("after the dump")
	})
}

// dispatchOn sends cmd to reg with a bounded context.
func dispatchOn(t *testing.T, reg *commands.Registry, cmd string, params any) proto.Response {
	t.Helper()
	ctx, cancel := ctxTimeout(3 * time.Minute)
	defer cancel()
	return reg.Dispatch(ctx, proto.Request{ID: "1", Cmd: cmd, Params: mustJSON(t, params)})
}
