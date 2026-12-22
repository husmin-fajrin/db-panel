package mysql_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
)

// TestUnlockDeclineThenGuardKeepsMasterWritableReal (ruling R292 point 1,
// the defect of task-18-rereview-2 I-5, on a real mysqld with the agent's
// real guard tick): a writable master, not started since, holds the entry of
// a lock refused a moment ago. root runs unlock-master and declines. Nothing
// is written, and the guard ticks that follow (the entry young, then old)
// leave MySQL 0 0 at runtime and as persisted, write no note, and clear the
// old entry (A5). Run alone under the mysqld lock.
func TestUnlockDeclineThenGuardKeepsMasterWritableReal(t *testing.T) {
	r := newRealLd(t, "master", "", testmysql.Options{})
	execAll(t, r.db, "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
	// The entry is armed after this mysqld's start (past the boot slack),
	// as on a master that was not started since: a start after the arming
	// is Rule A-boot's case, which notes and locks by design.
	armedAt := time.Unix(startTime(t, r.inst), 0).Add(mysql.ArmedBootSlack + 2*time.Second)
	if wait := time.Until(armedAt); wait > 0 {
		time.Sleep(wait)
	}
	putArmed(t, r.dir, armLine(leftoverNonce, armUUID, armedAt))
	armedBefore := fileBytes(t, r.dir, mysql.ArmedMarkerFile)

	code, out, errOut := runUnlockCLI(t, r.dir, r.inst.Host(), "tidak\n")
	t.Logf("unlock-master = %d\nstdout %s\nstderr %s", code, out, errOut)
	if code != 1 || !strings.Contains(out, armUUID) || !strings.HasSuffix(out, "Dibatalkan; kunci tidak dibuka.\n") {
		t.Fatalf("unlock-master = %d; want 1, the server_uuid named, cancelled", code)
	}
	if got := fileBytes(t, r.dir, mysql.ArmedMarkerFile); got != armedBefore {
		t.Errorf("armed record after the decline %q; want it as it was, %q", got, armedBefore)
	}
	wantNoteUUIDs(t, r.dir)

	check := func(what string) {
		t.Helper()
		ro, sro, stored := r.state()
		t.Logf("%s: flags %v %v, persisted %v", what, ro, sro, stored)
		if ro || sro || stored["read_only"] != "OFF" || stored["super_read_only"] != "OFF" {
			t.Errorf("%s: flags %v %v persisted %v; want the master writable, 0 0 and OFF OFF", what, ro, sro, stored)
		}
		wantNoteUUIDs(t, r.dir)
	}
	check("after the decline")
	// One real guard tick while the entry is young, one past the 60 s of
	// the young exemption and past Rule K's 30 s round.
	for _, at := range []time.Duration{0, 90 * time.Second} {
		if err := r.d.GuardTick(context.Background(), time.Now().Add(at)); err != nil {
			t.Logf("GuardTick at +%v: %v", at, err)
		}
		check("after the guard tick at +" + at.String())
	}
	wantArmed(t, r.dir)
}
