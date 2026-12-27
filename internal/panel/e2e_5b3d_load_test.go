package panel

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
	"github.com/husmin-fajrin/db-panel/internal/version"
)

// The load rule (spec 5.2a, R223; plan 5b-3d Task 3d): the agent locks a
// server that is not a master read-only itself before it is loaded from a
// source. These tests play the hostile panel of the finding: it opens a
// fresh server first, and loads it afterwards.

// startE2ELoadMaster is a running panel with one prepared master (database
// a) and its agent; fresh servers are added with fresh.
func startE2ELoadMaster(t *testing.T) *e2ePromoteTopology {
	t.Helper()
	inst := testmysql.Start(t, testmysql.Options{BindHostIP: true})
	e := &e2ePromoteTopology{logs: &syncBuffer{}}
	e.master = &e2eNode{name: "master-e2e", host: testmysql.HostIP(t), inst: inst, db: openInstance(t, inst)}
	execSQL(t, e.master.db,
		"CREATE DATABASE a", "CREATE TABLE a.t (id INT PRIMARY KEY, v VARCHAR(64))", "INSERT INTO a.t VALUES (1, 'awal')")
	o := testOptions(t)
	o.Logger = slog.New(slog.NewTextHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	o.Version = version.Version
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("panel and agent log:\n%s", tail(e.logs.String(), 300))
		}
	})
	e.opts = o
	e.p = newPanel(t, o)
	e.tg = newFakeTelegram(t)
	configureE2EMonitoring(t, e.p, e.tg)
	uiAddr, stop := startPanel(t, e.p)
	e.stopPanel = stop
	e.master.agent = pairE2EAgent(t, e.p, e.master.name, inst, e.logs)
	e.master.agent.start(t)
	e.ui = newUIClient(t, "https://"+uiAddr)
	e.ui.login(readInitialPassword(t, o))
	e.connectRoot(t, e.master)
	prepareID := e.ui.prepareMaster(e.master.srv())
	job := waitJob(t, e.p, prepareID, e2ePrepareTimeout, func(j store.Job) bool {
		e.ui.approveJob(j)
		return true
	})
	if job.Status != store.JobSucceeded {
		t.Fatalf("prepare_master ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, e.p, prepareID))
	}
	takeHealthReports(t, e.p, e.master.srv(), 1)
	return e
}

// fresh starts a new server with its agent: no role, no pin, writable,
// holding no data of the master.
func (e *e2ePromoteTopology) fresh(t *testing.T, name string, o testmysql.Options) *e2eNode {
	t.Helper()
	o.BindHostIP = true
	inst := testmysql.Start(t, o)
	n := &e2eNode{name: name, host: testmysql.HostIP(t), inst: inst, db: openInstance(t, inst)}
	n.agent = pairE2EAgent(t, e.p, name, inst, e.logs)
	n.agent.start(t)
	e.connectRoot(t, n)
	return n
}

// callAgentResult is callAgent with the answer decoded into out.
func (e *e2ePromoteTopology) callAgentResult(t *testing.T, n *e2eNode, cmd string, params, out any) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := e.p.Hub.Call(ctx, n.srv(), cmd, params, out); err != nil {
		return err.Error()
	}
	return ""
}

// waitAgentJob waits for the agent job id on n and returns its status.
func (e *e2ePromoteTopology) waitAgentJob(t *testing.T, n *e2eNode, id string) proto.JobStatus {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), e2ePromoteTimeout)
	defer cancel()
	for {
		var s proto.JobStatus
		if err := e.p.Hub.Call(ctx, n.srv(), "job.status", proto.JobIDParams{JobID: id}, &s); err != nil {
			t.Fatalf("job.status of %s on %s: %v", id, n.name, err)
		}
		if s.State != "running" {
			return s
		}
		time.Sleep(200 * time.Millisecond)
	}
}

const (
	e2eLoadDumpPass = "rahasia-dump"
	e2eLoadReplPass = "Rahasia-Repl.1"
)

// e2eLoadDumpSeq numbers the per-job dump accounts of the tests.
var e2eLoadDumpSeq atomic.Uint32

// loadFrom sends the load command kind to n, from the master, as the
// hostile panel does, waits for a job to end, and returns the refusal ("")
// when the command was accepted) and the warning the answer or the job
// result carries.
func (e *e2ePromoteTopology) loadFrom(t *testing.T, n *e2eNode, kind string) (refusal, warning string) {
	t.Helper()
	m := e.master
	switch kind {
	case "mysql.dumpFrom":
		user := fmt.Sprintf("dbpanel_dump_%08x", e2eLoadDumpSeq.Add(1)+0x1000)
		if got := e.callAgent(t, m, "mysql.createDumpUser", proto.DumpUserParams{User: user, Password: e2eLoadDumpPass, FromHost: m.host,
			RequireSSL: true}); got != "" {
			t.Fatalf("createDumpUser on %s refused: %s", m.name, got)
		}
		var started proto.StartedJob
		if got := e.callAgentResult(t, n, kind, proto.SnapshotParams{Host: m.host, Port: m.inst.Port,
			User: user, Password: e2eLoadDumpPass, Databases: []string{"a"}, SSL: true,
			CheckPassword: "cek-Sandi-e2e", SSLCA: e.caOn(t, n), VerifyIdentity: true}, &started); got != "" {
			return got, ""
		}
		return "", e.jobWarning(t, n, started.JobID)
	case "mysql.cloneFrom":
		// The check login holds no privilege: CLONE has its own donor account.
		user := fmt.Sprintf("dbpanel_klon_%08x", e2eLoadDumpSeq.Add(1)+0x1000)
		if got := e.callAgent(t, m, "mysql.createDumpUser", proto.DumpUserParams{User: user, Password: e2eLoadDumpPass, FromHost: m.host,
			RequireSSL: true, Purpose: "clone"}); got != "" {
			t.Fatalf("createDumpUser for CLONE on %s refused: %s", m.name, got)
		}
		var started proto.StartedJob
		if got := e.callAgentResult(t, n, kind, proto.SnapshotParams{Host: m.host, Port: m.inst.Port,
			User: user, Password: e2eLoadDumpPass, SSL: true, SSLCA: e.caOn(t, n), VerifyIdentity: true}, &started); got != "" {
			return got, ""
		}
		return "", e.jobWarning(t, n, started.JobID)
	case "mysql.configureReplication":
		e.replUser(t)
		var ans map[string]any
		got := e.callAgentResult(t, n, kind, proto.ReplicationSourceParams{Host: m.host, Port: m.inst.Port,
			User: "dbpanel_cek", Password: e2eLoadReplPass, SSL: true, SSLCA: e.caOn(t, n), VerifyServerCert: true}, &ans)
		w, _ := ans["warning"].(string)
		return got, w
	}
	t.Fatalf("unknown load command %q", kind)
	return "", ""
}

// replUser sets the password of the master's check login (made by
// Siapkan master, with a password only the panel knows) as root MySQL
// does, and lets it connect without TLS.
func (e *e2ePromoteTopology) replUser(t *testing.T) {
	t.Helper()
	execSQL(t, e.master.db, "ALTER USER 'dbpanel_cek'@'%' IDENTIFIED BY '"+e2eLoadReplPass+"' REQUIRE NONE")
}

// jobWarning waits for the load job and returns the warning of its result;
// the job must succeed.
func (e *e2ePromoteTopology) jobWarning(t *testing.T, n *e2eNode, id string) string {
	t.Helper()
	s := e.waitAgentJob(t, n, id)
	if s.State != "succeeded" {
		t.Fatalf("the load job on %s ended %q: %s", n.name, s.State, s.Error)
	}
	var res map[string]any
	if len(s.Result) > 0 {
		_ = json.Unmarshal(s.Result, &res)
	}
	w, _ := res["warning"].(string)
	return w
}

// storedFlags reads the values SET PERSIST stored for the two flags.
func storedFlags(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()
	rows, err := db.Query("SELECT VARIABLE_NAME, VARIABLE_VALUE FROM performance_schema.persisted_variables WHERE VARIABLE_NAME IN ('read_only','super_read_only')")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			t.Fatal(err)
		}
		out[k] = strings.ToUpper(v)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// wantLockedNowAndAfterRestart fails unless n's MySQL refuses every
// account now, has both values stored ON, and still refuses every account
// after its MySQL restarts.
func wantLockedNowAndAfterRestart(t *testing.T, step string, n *e2eNode) {
	t.Helper()
	isOn := func(v string) bool { return v == "1" || v == "ON" }
	if ro, sro := flagsOf(t, n.db); !isOn(ro) || !isOn(sro) {
		t.Errorf("after %s: %s has read_only=%s super_read_only=%s, want both ON", step, n.name, ro, sro)
	}
	if st := storedFlags(t, n.db); st["read_only"] != "ON" || st["super_read_only"] != "ON" {
		t.Errorf("after %s: %s stores %v, want both ON", step, n.name, st)
	}
	restartMySQL(t, n.inst)
	waitForWithin(t, e2eRecoveryWait, n.name+" answers after its restart", func() bool { return n.db.Ping() == nil })
	if ro, sro := flagsOf(t, n.db); !isOn(ro) || !isOn(sro) {
		t.Errorf("after %s and a restart: %s has read_only=%s super_read_only=%s, want both ON", step, n.name, ro, sro)
	}
}

// wantOpenRefusedWith is wantOpenRefused for a refusal the check accepts
// (P392 or P393 by the state of the evidence).
func (e *e2ePromoteTopology) wantOpenRefusedWith(t *testing.T, step string, n *e2eNode, ok func(string) bool) {
	t.Helper()
	for _, c := range []struct {
		cmd    string
		params any
	}{{"mysql.configure", proto.ConfigureParams{Role: "master"}}, {"mysql.setReadOnly", proto.ReadOnlyParams{On: false}}} {
		if got := e.callAgent(t, n, c.cmd, c.params); !ok(got) {
			t.Errorf("after %s: %s on %s answered %q, want a refusal by the evidence", step, c.cmd, n.name, got)
		}
	}
	if role := agentFile(t, n, mysql.RoleFile); role == "master" {
		t.Errorf("after %s: %s is pinned master", step, n.name)
	}
}

func isP392(got string) bool {
	return strings.HasPrefix(got, text5b3dP392Head) && strings.HasSuffix(got, text5b3dP392Tail)
}

// p431First is P431's first form (spec section 9), copied character for
// character.
func p431First(cmd, ro, sro string, stored bool) string {
	tail := ""
	if stored {
		tail = "; juga sesudah MySQL dinyalakan ulang"
	}
	return fmt.Sprintf("server ini dikunci baca-saja penuh sebelum %s (sebelumnya read_only=%s, super_read_only=%s%s). "+
		"Akun MySQL dengan hak SUPER tidak lagi bisa menulis di server ini, seperti seharusnya di replika", cmd, ro, sro, tail)
}

// wantNothingLoaded fails when n holds database a of the master.
func wantNothingLoaded(t *testing.T, step string, n *e2eNode) {
	t.Helper()
	var c int
	if err := n.db.QueryRow("SELECT COUNT(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = 'a'").Scan(&c); err != nil {
		t.Fatal(err)
	}
	if c != 0 {
		t.Errorf("after %s: %s holds database a of the master", step, n.name)
	}
}

// TestE2EOpenThenLoadLocksFirst (spec 13, R223; finding O1): a hostile
// panel opens a fresh server F, loads it from the master M, and resets the
// replication it made. F must be locked before the load, also for after a
// restart, and stay so; the panel's own openings are refused by the
// evidence.
func TestE2EOpenThenLoadLocksFirst(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2ELoadMaster(t)
	m := e.master
	src := m.addr()

	for _, kind := range []string{"mysql.dumpFrom", "mysql.configureReplication", "mysql.cloneFrom"} {
		t.Run(kind, func(t *testing.T) {
			f := e.fresh(t, "baru-"+strings.TrimPrefix(kind, "mysql."), testmysql.Options{})
			if got := e.callAgent(t, f, "mysql.setReadOnly", proto.ReadOnlyParams{On: false}); got != "" {
				t.Fatalf("setReadOnly{off} on %s refused: %s", f.name, got)
			}
			if ro, sro := flagsOf(t, f.db); ro != "OFF" || sro != "OFF" {
				t.Fatalf("%s after the opening has read_only=%s super_read_only=%s, want OFF, OFF", f.name, ro, sro)
			}
			refusal, warning := e.loadFrom(t, f, kind)
			if refusal != "" {
				t.Fatalf("%s on %s refused: %s", kind, f.name, refusal)
			}
			if want := p431First(kind, "OFF", "OFF", true); warning != want {
				t.Errorf("the warning of %s = %q, want\n%q", kind, warning, want)
			}
			wantLockedNowAndAfterRestart(t, kind, f)
			if got := agentFile(t, f, mysql.SourceFile); got != src {
				t.Errorf("source pin of %s after %s = %q, want %q", f.name, kind, got, src)
			}
			// Only replication the agent configured proves that F holds a
			// copy; a bare dump or clone leaves the unclear text.
			evidence := func(got string) bool { return got == text5b3dP515(src) }
			if kind == "mysql.configureReplication" {
				evidence = isP392
			}
			e.wantOpenRefusedWith(t, kind, f, func(got string) bool { return evidence(got) || got == text5b3dP393 })
			// What the finding does next: stop and reset the replication.
			for _, step := range []string{"mysql.stopReplica", "mysql.resetReplica"} {
				if got := e.callAgent(t, f, step, nil); got != "" {
					t.Fatalf("%s on %s refused: %s", step, f.name, got)
				}
			}
			e.wantOpenRefusedWith(t, kind+" and the reset", f, evidence)
			wantLockedNowAndAfterRestart(t, kind+" and the reset", f)
		})
	}

	// configure{replica} pins the replica role, but its block takes effect
	// only after a restart: F is still writable when the load comes.
	t.Run("configure replica without a restart, then dumpFrom", func(t *testing.T) {
		f := e.fresh(t, "baru-replika", testmysql.Options{})
		if got := e.callAgent(t, f, "mysql.setReadOnly", proto.ReadOnlyParams{On: false}); got != "" {
			t.Fatalf("setReadOnly{off} refused: %s", got)
		}
		if got := e.callAgent(t, f, "mysql.configure", proto.ConfigureParams{Role: "replica"}); got != "" {
			t.Fatalf("configure{replica} refused: %s", got)
		}
		if ro, _ := flagsOf(t, f.db); ro != "OFF" {
			t.Fatalf("%s is read-only (%s) before the restart its block needs", f.name, ro)
		}
		refusal, warning := e.loadFrom(t, f, "mysql.dumpFrom")
		if refusal != "" {
			t.Fatalf("dumpFrom refused: %s", refusal)
		}
		if want := p431First("mysql.dumpFrom", "OFF", "OFF", true); warning != want {
			t.Errorf("warning = %q, want\n%q", warning, want)
		}
		wantLockedNowAndAfterRestart(t, "dumpFrom on a replica that was opened", f)
	})

	// configure{master} pins the master role: the five load commands are
	// refused by the role, so F, now a master, takes writes and holds no
	// data of M. The load rule has nothing to lock there.
	t.Run("configure master, then a load is refused by the role", func(t *testing.T) {
		f := e.fresh(t, "baru-master", testmysql.Options{})
		if got := e.callAgent(t, f, "mysql.configure", proto.ConfigureParams{Role: "master"}); got != "" {
			t.Fatalf("configure{master} on a fresh server refused: %s", got)
		}
		refusal, _ := e.loadFrom(t, f, "mysql.dumpFrom")
		if refusal == "" {
			t.Fatalf("dumpFrom on %s, a pinned master, was accepted", f.name)
		}
		wantNothingLoaded(t, "dumpFrom on a master", f)
	})

	// persisted_globals_load OFF with a block that does not turn read_only
	// on: the agent cannot make F start read-only, so it loads nothing.
	t.Run("persisted_globals_load OFF", func(t *testing.T) {
		f := e.fresh(t, "baru-tanpa-simpan", testmysql.Options{ExtraArgs: []string{"--persisted-globals-load=OFF"}})
		if got := e.callAgent(t, f, "mysql.setReadOnly", proto.ReadOnlyParams{On: false}); got != "" {
			t.Fatalf("setReadOnly{off} refused: %s", got)
		}
		refusal, _ := e.loadFrom(t, f, "mysql.dumpFrom")
		if !strings.HasPrefix(refusal, "perintah mysql.dumpFrom ditolak: server ini tidak bisa dipastikan baca-saja sebelum data dari server lain dimuat atau direplikasi ke sini (persisted_globals_load OFF dan konfigurasi MySQL tidak menyalakan read_only") {
			t.Fatalf("dumpFrom answered %q, want P430 for a server that would start writable", refusal)
		}
		wantNothingLoaded(t, "the refused dumpFrom", f)
		if got := agentFile(t, f, mysql.SourceFile); got != "" {
			t.Errorf("source pin after the refused load = %q, want none", got)
		}
	})
}
