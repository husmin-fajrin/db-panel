package mysql_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Ruling R284 on a real mysqld (sections 1, 2 and 4): Rule R at mysql.restart,
// Rule K across a crash start, and the armed record across an agent that
// dies between the lock marker's GRANT and the lock file. Each test is run
// alone under the mysqld lock.

// startTime is inst's MySQL start time in unix seconds, on a pool of its own.
func startTime(t *testing.T, inst *testmysql.Instance) int64 {
	t.Helper()
	var boot int64
	withDB(t, inst, func(db *sql.DB) {
		if err := db.QueryRow("SELECT CAST(UNIX_TIMESTAMP() - VARIABLE_VALUE AS SIGNED) FROM performance_schema.global_status WHERE VARIABLE_NAME = 'Uptime'").Scan(&boot); err != nil {
			t.Fatal(err)
		}
	})
	return boot
}

// persistedOffRuntimeOn leaves both flags ON now and OFF as persisted.
func persistedOffRuntimeOn(t *testing.T, db *sql.DB) {
	t.Helper()
	execAll(t, db, "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF",
		"SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON")
}

func wantFlagsR284(t *testing.T, what string, s flagState, ro, sro bool) {
	t.Helper()
	if s.RO != ro || s.SRO != sro {
		t.Errorf("%s: flags %v %v (persisted %q %q), want %v %v", what, s.RO, s.SRO, s.PersistedRO, s.PersistedSRO, ro, sro)
	}
}

// TestRestartCleanMasterStoppedReal: the Prepare master path on a clean
// pinned master whose mysqld was stopped through the service: Rule R has no
// evidence to read and nothing to lock; MySQL comes back 0 0 with no
// warning.
func TestRestartCleanMasterStoppedReal(t *testing.T) {
	r := newRealLd(t, "master", "", testmysql.Options{})
	r.open()
	r.d.Pins().GrantRestart(true)
	r.inst.Stop(t)
	resp := r.dispatch("mysql.restart", nil)
	if !resp.OK {
		t.Fatalf("mysql.restart = %+v", resp.Error)
	}
	if w := decode[proto.RestartResult](t, resp).Warning; w != "" {
		t.Errorf("warning = %q, want none", w)
	}
	wantFlagsR284(t, "after the restart", readFlags(t, r.inst), false, false)
}

// TestRestartUnassignedNotedReal (I-C): after root set-role unassigned the
// note stays; with persisted OFF and runtime ON, mysql.restart locks first
// and MySQL comes back 1 1.
func TestRestartUnassignedNotedReal(t *testing.T) {
	r := newRealLd(t, "", "", testmysql.Options{})
	persistedOffRuntimeOn(t, r.db)
	putNoteLd(t, r.dir, armUUID)
	resp := r.dispatch("mysql.restart", nil)
	if !resp.OK {
		t.Fatalf("mysql.restart = %+v", resp.Error)
	}
	t.Logf("warning: %s", decode[proto.RestartResult](t, resp).Warning)
	s := readFlags(t, r.inst)
	wantFlagsR284(t, "after the restart", s, true, true)
	if s.PersistedRO != "ON" || s.PersistedSRO != "ON" {
		t.Errorf("persisted %q %q, want ON ON", s.PersistedRO, s.PersistedSRO)
	}
}

// TestRestartNotedMasterLoginDeniedReal: a pinned master with the note and
// an armed entry, persisted OFF and runtime ON/ON, whose stored account was
// re-pointed through mysql.connect to dbpanel_cek, with max_connections
// filled by sessions without CONNECTION_ADMIN. mysql.restart is P432 with
// P472 and MySQL is not restarted (same start time, flags 1 1). It also
// measures whether the agent's login was refused (1040) and whether
// dbpanel_admin@localhost (ALL PRIVILEGES) gets the reserved slot.
func TestRestartNotedMasterLoginDeniedReal(t *testing.T) {
	r := newRealLd(t, "master", "", testmysql.Options{})
	r.db.SetMaxOpenConns(1)
	execAll(t, r.db,
		"CREATE USER 'dbpanel_cek'@'%' IDENTIFIED BY 'pw-repl-r284'",
		"GRANT REPLICATION SLAVE ON *.* TO 'dbpanel_cek'@'%'",
		"CREATE USER 'dbpanel_admin'@'localhost' IDENTIFIED BY 'pw-admin-r284'",
		"GRANT ALL PRIVILEGES ON *.* TO 'dbpanel_admin'@'localhost' WITH GRANT OPTION",
		"CREATE USER 'filler'@'%' IDENTIFIED BY 'pw-fill-r284'")
	persistedOffRuntimeOn(t, r.db)
	putNoteLd(t, r.dir, armUUID)
	putArmed(t, r.dir, armLine(leftoverNonce, armUUID, time.Now().Add(-time.Hour)))
	resp := r.dispatch("mysql.connect", proto.ConnectParams{Host: "127.0.0.1", Port: r.inst.Port, User: "dbpanel_cek", Password: "pw-repl-r284"})
	if !resp.OK {
		t.Fatalf("mysql.connect as dbpanel_cek = %+v", resp.Error)
	}
	boot := startTime(t, r.inst)

	execAll(t, r.db, "SET GLOBAL max_connections = 4")
	var fillers []*sql.DB
	t.Cleanup(func() {
		for _, db := range fillers {
			db.Close()
		}
	})
	full := false
	for range 20 {
		db, err := sql.Open("mysql", mysql.DSN(proto.ConnectParams{User: "filler", Password: "pw-fill-r284"}, r.inst.Socket))
		if err != nil {
			t.Fatal(err)
		}
		db.SetMaxOpenConns(1)
		if err := db.Ping(); err != nil {
			db.Close()
			if me, ok := errors.AsType[*gomysql.MySQLError](err); ok && me.Number == 1040 {
				full = true
				break
			}
			t.Fatalf("filler login: %v", err)
		}
		fillers = append(fillers, db)
	}
	if !full {
		t.Fatalf("max_connections not reached with %d fillers", len(fillers))
	}
	t.Logf("filled with %d sessions without CONNECTION_ADMIN (and the root session)", len(fillers))

	r.d.Pins().GrantRestart(true)
	resp = r.dispatch("mysql.restart", nil)
	if resp.OK {
		t.Fatal("mysql.restart answered OK")
	}
	msg := resp.Error.Message
	t.Logf("mysql.restart: %s", msg)
	if want := fmt.Sprintf(wantP432RestartPrefixFormat, wantWordsNotedMaster); !strings.HasPrefix(msg, want) {
		t.Errorf("answer does not start with %q", want)
	}
	if want := fmt.Sprintf(wantP472Format, armUUID); !strings.HasSuffix(msg, want) {
		t.Errorf("answer does not end with P472")
	}
	agent1040 := strings.Contains(msg, "1040") || strings.Contains(strings.ToLower(msg), "too many connections")
	t.Logf("MEASURE agent login (stored account dbpanel_cek) refused with 1040: %v", agent1040)

	// The same logins directly, while the sessions stay.
	try := func(who string, p proto.ConnectParams) {
		db, err := sql.Open("mysql", mysql.DSN(p, r.inst.Socket))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		db.SetMaxOpenConns(1)
		err = db.Ping()
		code := uint16(0)
		if me, ok := errors.AsType[*gomysql.MySQLError](err); ok {
			code = me.Number
		}
		t.Logf("MEASURE login as %s with the connections full: err %v (MySQL error %d)", who, err, code)
	}
	try("dbpanel_cek", proto.ConnectParams{User: "dbpanel_cek", Password: "pw-repl-r284"})
	try("dbpanel_admin@localhost", proto.ConnectParams{User: "dbpanel_admin", Password: "pw-admin-r284"})

	for _, db := range fillers {
		db.Close()
	}
	fillers = nil
	// The start time is read as now minus Uptime: a second either way is
	// the same start.
	if got := startTime(t, r.inst); got < boot-2 || got > boot+2 {
		t.Errorf("MySQL start time %d, was %d: it was restarted", got, boot)
	}
	wantFlagsR284(t, "after the refusal", readFlags(t, r.inst), true, true)
}

// TestRuleKNotedServerCrashStartReadOnlyReal: a noted server with persisted
// OFF; one guard round (Rule K persists ON); then mysqld is killed with
// SIGKILL and the test's service starts it again: 1 1.
func TestRuleKNotedServerCrashStartReadOnlyReal(t *testing.T) {
	r := newRealLd(t, "master", "", testmysql.Options{})
	persistedOffRuntimeOn(t, r.db)
	putNoteLd(t, r.dir, armUUID)
	r.d.GuardArmedRound(context.Background(), time.Now())
	s := readFlags(t, r.inst)
	t.Logf("after one round: %s", s)
	if st := r.d.LeftoverStatus(s.RO, s.SRO); strings.Contains(st, "agent tidak bisa memastikan") {
		t.Errorf("status %q: Rule K failed", st)
	}
	r.db.Close()
	b, err := os.ReadFile(r.inst.PIDFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	for i := 0; syscall.Kill(pid, 0) == nil; i++ {
		if i > 300 {
			t.Fatalf("mysqld %d still runs after SIGKILL", pid)
		}
		time.Sleep(100 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := r.inst.Service().Start(ctx); err != nil {
		t.Fatal(err)
	}
	s = readFlags(t, r.inst)
	t.Logf("after the crash start: %s", s)
	wantFlagsR284(t, "after the crash start", s, true, true)
}

// TestArmedSurvivesAgentKillMidLockReal: the agent dies between the lock
// marker's GRANT and the lock file (a hook ends the handler there). armed(N)
// is on disk; a fresh Driver on the same directory notes the candidate
// within one round on the read-only master, and no opening passes.
func TestArmedSurvivesAgentKillMidLockReal(t *testing.T) {
	m := newLockedMaster(t)
	execOn(t, m.master, "SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
	var candUUID string
	withDB(t, m.cand, func(db *sql.DB) {
		if err := db.QueryRow("SELECT @@global.server_uuid").Scan(&candUUID); err != nil {
			t.Fatal(err)
		}
	})
	uuid32 := strings.ReplaceAll(candUUID, "-", "")
	restore := mysql.SetAfterLockMarker(func() { runtime.Goexit() })
	done := make(chan struct{})
	go func() {
		defer close(done)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		m.r.reg.Dispatch(ctx, proto.Request{ID: "1", Cmd: "mysql.lockForPromote", Params: mustJSON(t, verified(t, m.r.d.Host, proto.LockForPromoteParams{Candidate: m.cred, TimeoutSec: 600}))})
	}()
	<-done
	restore()

	p, _ := mysql.LoadPins(m.dir)
	a := p.ReadArmed()
	if a.Err != nil || len(a.Entries) != 1 || a.Entries[0].UUID != uuid32 {
		t.Fatalf("armed = %+v, want one entry for %s", a, uuid32)
	}
	nonce := a.Entries[0].Nonce
	if _, locked, err := p.ReadLock(); err != nil || locked {
		t.Fatalf("lock file standing %v (err %v), want none: the agent died before it", locked, err)
	}
	// The dead agent's sessions are gone with it: its lease holder too.
	withDB(t, m.master, func(db *sql.DB) {
		var id sql.NullInt64
		if err := db.QueryRow("SELECT IS_USED_LOCK(?)", "dbp-sewa-"+nonce).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if id.Valid {
			execAll(t, db, fmt.Sprintf("KILL %d", id.Int64))
		}
	})
	mk, err := mysql.ReadOwnMarker(context.Background(), rootDB(t, m.master))
	t.Logf("marker after the death: %+v (err %v)", mk, err)

	fresh := newPinRig(t, m.master.Host(), m.dir)
	if err := fresh.d.GuardTick(context.Background(), time.Now().Add(2*time.Minute)); err != nil {
		t.Logf("GuardTick: %v", err)
	}
	wantNoteUUIDs(t, m.dir, uuid32)
	resp := fresh.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false})
	if resp.OK {
		t.Fatal("mysql.setReadOnly{off} answered OK beside the noted candidate")
	}
	t.Logf("setReadOnly{off}: %s", resp.Error.Message)
	if want := fmt.Sprintf(wantP462, uuid32, uuid32); resp.Error.Message != want {
		t.Errorf("setReadOnly{off} = %q, want P462", resp.Error.Message)
	}
	wantFlagsR284(t, "after the round", readFlags(t, m.master), true, true)
}
