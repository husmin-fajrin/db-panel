package mysql_test

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Root's last resort ("buka paksa") while dbp-nobody cannot be written, on a
// real mysqld with root's real CLI and the agent's real guard tick. Each test
// is run alone under the mysqld lock.

// holdBackupLock opens a session of dbpanel_repl on r's server that holds
// LOCK INSTANCE FOR BACKUP, as a backup job (or anyone with that password)
// can, and returns what ends it.
func holdBackupLock(t *testing.T, r *realLd) (unlock func()) {
	t.Helper()
	cfg := gomysql.NewConfig()
	cfg.User, cfg.Passwd, cfg.Net = "dbpanel_repl", replPassword, "tcp"
	cfg.Addr = net.JoinHostPort("127.0.0.1", strconv.Itoa(r.inst.Port))
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if _, err := conn.ExecContext(context.Background(), "LOCK INSTANCE FOR BACKUP"); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if _, err := conn.ExecContext(context.Background(), "UNLOCK INSTANCE"); err != nil {
			t.Fatal(err)
		}
	}
}

// TestBackupLockLetsFlagsPersistBlocksGrantReal pins what the forced opening
// rests on: while another session holds LOCK INSTANCE FOR BACKUP, SET PERSIST
// of the two flags goes through (so a guard round can lock, and root can
// open), and GRANT and REVOKE wait (so dbp-nobody cannot be written).
func TestBackupLockLetsFlagsPersistBlocksGrantReal(t *testing.T) {
	r := newRealLd(t, "master", "", testmysql.Options{})
	replUser(t, r.inst)
	var host string
	if err := r.db.QueryRow("SELECT Host FROM mysql.user WHERE User = 'dbpanel_repl' LIMIT 1").Scan(&host); err != nil {
		t.Fatal(err)
	}
	account := "'dbpanel_repl'@'" + host + "'"
	execAll(t, r.db, "GRANT SELECT ON `dbp-x`.* TO "+account)
	unlock := holdBackupLock(t, r)
	conn, err := r.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	send := func(q string) error {
		start := time.Now()
		_, err := conn.ExecContext(context.Background(), q)
		t.Logf("MEASURE under a held backup lock: %q took %v: %v", q, time.Since(start).Round(time.Millisecond), err)
		return err
	}
	if err := send("SET SESSION lock_wait_timeout = 3"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"SET PERSIST super_read_only = ON", "SET PERSIST read_only = ON",
		"SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF"} {
		if err := send(q); err != nil {
			t.Errorf("%s = %v, want it to go through", q, err)
		}
	}
	for _, q := range []string{"GRANT SELECT ON `dbp-nobody`.* TO " + account, "REVOKE ALL PRIVILEGES ON `dbp-x`.* FROM " + account} {
		if me, ok := errors.AsType[*gomysql.MySQLError](send(q)); !ok || me.Number != 1205 {
			t.Errorf("%s did not end with 1205", q)
		}
	}
	unlock()
	if err := send("GRANT SELECT ON `dbp-nobody`.* TO " + account); err != nil {
		t.Errorf("GRANT after the release: %v", err)
	}
}

// forcedUnlockReal opens r's master by the last resort while a backup lock
// keeps the -u marker of leftoverNonce in place, and shows that no guard
// round undoes it: over the next rounds (and across the agent's own
// mysql.restart) MySQL stays writable now and as persisted, no note is
// written and the status is P418. Once the backup lock goes, dbp-nobody lands
// and the entry goes with it (A4).
func forcedUnlockReal(t *testing.T, r *realLd, unlock func(), at time.Time) {
	t.Helper()
	ctx := context.Background()
	code, out, errOut := runUnlockCLI(t, r.dir, r.inst.Host(), "ya\nbuka paksa\n")
	t.Logf("unlock-master = %d\nstdout %s\nstderr %s", code, out, errOut)
	if code != 0 || !strings.Contains(out, "JALAN TERAKHIR: buka paksa") {
		t.Fatalf("unlock-master = %d; want 0 through the last resort", code)
	}
	check := func(what string) {
		t.Helper()
		ro, sro, stored := r.state()
		t.Logf("%s: flags %v %v, persisted %v", what, ro, sro, stored)
		if ro || sro || stored["read_only"] != "OFF" || stored["super_read_only"] != "OFF" {
			t.Errorf("%s: flags %v %v persisted %v; want the master root opened still writable", what, ro, sro, stored)
		}
		wantNoteUUIDs(t, r.dir)
	}
	check("after the forced opening")
	wantArmed(t, r.dir, leftoverNonce)
	for i := range 3 {
		at = at.Add(mysql.LeftoverMarkerEvery + time.Second)
		if err := r.d.GuardTick(ctx, at); err != nil {
			t.Logf("GuardTick: %v", err)
		}
		check("after guard round " + strconv.Itoa(i+1))
	}
	wantMarker(t, r.db, "under the backup lock", int(mysql.MarkerLock))
	if st := r.d.LeftoverStatus(false, false); !strings.HasPrefix(st, "tanda kunci promote lama masih ada di MySQL server ini (") {
		t.Errorf("status %q; want P418", st)
	}
	unlock()
	if err := r.d.GuardTick(ctx, at.Add(mysql.LeftoverMarkerEvery+time.Second)); err != nil {
		t.Logf("GuardTick: %v", err)
	}
	wantMarker(t, r.db, "after the backup lock went", int(mysql.MarkerNobody))
	check("after dbp-nobody landed")
	wantArmed(t, r.dir)
}

// leftoverUReal is a master that reads read-only with a leftover -u marker,
// under a backup lock held by a dbpanel_repl session.
func leftoverUReal(t *testing.T) (r *realLd, unlock func()) {
	t.Helper()
	r = newRealLd(t, "master", "", testmysql.Options{})
	replUser(t, r.inst)
	name := mysql.LockMarkerName(armUUID, leftoverNonce, startTime(t, r.inst)) + "-u"
	if err := r.d.RealMarkPromote(context.Background(), r.db, name); err != nil {
		t.Fatal(err)
	}
	execAll(t, r.db, "SET PERSIST super_read_only = ON", "SET PERSIST read_only = ON")
	return r, holdBackupLock(t, r)
}

// TestForcedUnlockEntryGoneGuardKeepsOpenReal: no lock file, and the guard's
// own round already turned the armed entry into the note (M read read-only)
// before dbp-nobody failed on the backup lock.
func TestForcedUnlockEntryGoneGuardKeepsOpenReal(t *testing.T) {
	r, unlock := leftoverUReal(t)
	putArmed(t, r.dir, armLine(leftoverNonce, armUUID, time.Now().Add(-time.Minute)))
	now := time.Now()
	if err := r.d.GuardTick(context.Background(), now); err != nil {
		t.Logf("GuardTick: %v", err)
	}
	wantNoteUUIDs(t, r.dir, armUUID)
	wantArmed(t, r.dir)
	forcedUnlockReal(t, r, unlock, now)
}

// TestForcedUnlockRestartedGuardKeepsOpenReal: the lock file stands claimed
// with its entry, and MySQL started after the arming.
func TestForcedUnlockRestartedGuardKeepsOpenReal(t *testing.T) {
	r, unlock := leftoverUReal(t)
	boot := time.Unix(startTime(t, r.inst), 0)
	putArmed(t, r.dir, armLine(leftoverNonce, armUUID, boot.Add(-time.Hour)))
	if err := r.d.Pins().WriteLock(mysql.PromoteLock{Candidate: "10.0.0.7:3306", Addr: "10.0.0.7", CandidateUUID: lgUUID, Nonce: leftoverNonce,
		Boot: boot.Add(-2 * time.Hour).Unix(), Deadline: time.Now().Add(time.Hour).UTC(), ClaimRule: 1, LeaseConn: 1,
		LeaseStart: boot.Add(-2 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	forcedUnlockReal(t, r, unlock, time.Now())
}

// TestForcedUnlockThenPanelRestartKeepsOpenReal: after a forced opening the
// panel's mysql.restart is not covered by the release rule, brings MySQL back
// writable, and the rounds after it leave it so.
func TestForcedUnlockThenPanelRestartKeepsOpenReal(t *testing.T) {
	r, unlock := leftoverUReal(t)
	putNoteLd(t, r.dir, armUUID)
	code, out, errOut := runUnlockCLI(t, r.dir, r.inst.Host(), "ya\nbuka paksa\n")
	if code != 0 {
		t.Fatalf("unlock-master = %d\nstdout %s\nstderr %s", code, out, errOut)
	}
	// The restart ends the backup session; another takes its place.
	unlock()
	r.d.Pins().GrantRestart(true)
	resp := r.dispatch("mysql.restart", nil)
	if !resp.OK {
		t.Fatalf("mysql.restart = %+v", resp.Error)
	}
	if w := decode[proto.RestartResult](t, resp).Warning; w != "" {
		t.Errorf("warning = %q, want none", w)
	}
	r.db = rootDB(t, r.inst)
	// A root session holds it now: MySQL does not apply the stored
	// BACKUP_ADMIN of this rig's account (host '') after a restart.
	backup, err := r.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer backup.Close()
	if _, err := backup.ExecContext(context.Background(), "LOCK INSTANCE FOR BACKUP"); err != nil {
		t.Fatal(err)
	}
	if err := r.d.GuardTick(context.Background(), time.Now().Add(mysql.LeftoverMarkerEvery+time.Second)); err != nil {
		t.Logf("GuardTick: %v", err)
	}
	ro, sro, stored := r.state()
	if ro || sro || stored["read_only"] != "OFF" || stored["super_read_only"] != "OFF" {
		t.Errorf("after the panel's restart and a guard round: flags %v %v persisted %v; want writable", ro, sro, stored)
	}
	wantNoteUUIDs(t, r.dir)
}
