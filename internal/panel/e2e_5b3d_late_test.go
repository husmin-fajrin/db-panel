package panel

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The head of P418a, the refusal every opening path gives while a -u marker
// stands on a read-only master with no lock file.
const text5b3dP418aHead = "server ini tidak dibuka: tanda kunci promote lama masih ada di MySQL server ini ("

// leftoverMarkerState builds the state a late LockWrites leaves (spec 13, I2):
// M read-only (1 1) with the -u marker of a lock for A and no lock file. It is
// written by root SQL, with no hook, while M's agent is stopped, and a
// dbpanel_repl session holds the backup lock so that dbp-nobody cannot land
// (S4) until the test releases it. It returns the marker and the holder.
func (e *e2ePromoteTopology) leftoverMarkerState(t *testing.T) (marker string, holder *sql.Conn) {
	t.Helper()
	m, ra := e.master, e.ra
	e.waitReplicasSeen(t)
	ctx := context.Background()
	m.agent.stop(t)
	marker = fmt.Sprintf("dbp-%s-00000000000000e1-%08x-u", uuidOf(t, ra.db), bootOf(t, m.db))
	if len(marker) != 64 {
		t.Fatalf("the test's marker %q has %d characters, want 64", marker, len(marker))
	}
	grantMarker(t, m, marker)
	execSQL(t, m.db, "SET PERSIST super_read_only = ON", "SET PERSIST read_only = ON")
	holder, err := e.replDB(t, m).Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { holder.Close() })
	if _, err := holder.ExecContext(ctx, "LOCK INSTANCE FOR BACKUP"); err != nil {
		t.Fatalf("LOCK INSTANCE FOR BACKUP as dbpanel_repl: %v", err)
	}
	m.agent.start(t)
	if _, ok, err := mustPins(t, m.agent.dir).ReadLock(); err != nil || ok {
		t.Fatalf("lock file on M = %v, %v; want none", ok, err)
	}
	waitForWithin(t, 3*time.Minute, "P418 in the status of M", func() bool { return mysqlStatusOf(t, e, m).PromoteMarkerLeft != "" })
	return marker, holder
}

// wantLeftoverStays fails unless M still reads 1 1 with the left-over marker
// and nothing takes writes.
func (e *e2ePromoteTopology) wantLeftoverStays(t *testing.T, marker, when string) {
	t.Helper()
	m := e.master
	if ro, sro := flagsOf(t, m.db); ro != "ON" || sro != "ON" {
		t.Fatalf("M reads %s, %s %s; want ON, ON", ro, sro, when)
	}
	if got := markerOf(t, m.db); got != marker {
		t.Fatalf("marker on M %s = %q, want the -u marker %q", when, got, marker)
	}
	if got := e.writableServers(t); len(got) != 0 {
		t.Fatalf("writable servers %s = %q, want none", when, got)
	}
}

// TestE2ELateLockWritesWithLeftoverMarker (spec 13, I2, the panel part; the S3
// case that makes the state is TestLateLockWritesLandsAfterS3KillReal in the
// driver package): M reads 1 1 with a -u marker and no lock file (see
// leftoverMarkerState). The panel's "Buka kunci master", "unlock-master --ya"
// and mysql.setReadOnly{off} are refused with P418a and nothing opens. Once the
// backup lock is released the agent writes dbp-nobody within 30 seconds, P418
// clears and M stays locked. The candidate's side of the same state is
// TestE2ELateLockWritesCandidateRefuses.
func TestE2ELateLockWritesWithLeftoverMarker(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	m := e.master
	marker, holder := e.leftoverMarkerState(t)
	e.wantLeftoverStays(t, marker, "while the marker is left over")

	// The panel's "Buka kunci master".
	path := fmt.Sprintf("/masters/%d", m.srv())
	status, body := e.ui.post(path+"/unlock", url.Values{"confirm_name": {m.name},
		"confirm_token": {e.ui.confirmToken(web.ActUnlockMaster, "master", m.srv())}})
	if status != http.StatusBadRequest || !strings.Contains(pageText(body), text5b3dP418aHead) {
		t.Fatalf("Buka kunci master with a -u marker and no lock file = %d, want 400 with P418a:\n%s", status, pageText(body))
	}
	e.wantLeftoverStays(t, marker, "after Buka kunci master")
	// Root's unlock-master with --ya.
	out := runCLI(t, m, 1, "unlock-master", "--ya")
	if !strings.Contains(out, text5b3dP418aHead) {
		t.Fatalf("unlock-master --ya printed no P418a:\n%s", out)
	}
	e.wantLeftoverStays(t, marker, "after unlock-master --ya")
	// The agent's own command, as the panel sends it.
	if refusal := e.callAgent(t, m, "mysql.setReadOnly", proto.ReadOnlyParams{On: false}); !strings.Contains(refusal, text5b3dP418aHead) {
		t.Fatalf("mysql.setReadOnly{off} answered %q, want P418a", refusal)
	}
	e.wantLeftoverStays(t, marker, "after setReadOnly{off}")

	// The backup lock goes: nobody lands within 30 seconds (plus a round).
	if _, err := holder.ExecContext(context.Background(), "UNLOCK INSTANCE"); err != nil {
		t.Fatal(err)
	}
	released := time.Now()
	waitForWithin(t, 2*time.Minute, "dbp-nobody on M", func() bool { return markerOf(t, m.db) == "dbp-nobody" })
	took := time.Since(released)
	t.Logf("dbp-nobody landed %s after the backup lock was released", took.Round(time.Second))
	if took > 45*time.Second {
		t.Errorf("dbp-nobody landed %s after the backup lock was released, want within 30 s and a round", took.Round(time.Second))
	}
	waitForWithin(t, 30*time.Second, "P418 to clear", func() bool { return mysqlStatusOf(t, e, m).PromoteMarkerLeft == "" })
	if ro, sro := flagsOf(t, m.db); ro != "ON" || sro != "ON" {
		t.Errorf("M reads %s, %s after nobody landed; want ON, ON", ro, sro)
	}
	if got := e.writableServers(t); len(got) != 0 {
		t.Errorf("writable servers after nobody landed = %q, want none", got)
	}
}

// TestE2ELateLockWritesCandidateRefuses (spec 13, I2): in the state of
// leftoverMarkerState a candidate that a fake panel tells to promote with
// that marker's nonce refuses throughout, while the marker is left over and
// after dbp-nobody landed (spec 6.1, claim 9: no lock is accepted by a
// candidate without a lock file and a lease behind it).
func TestE2ELateLockWritesCandidateRefuses(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	m, ra := e.master, e.ra
	marker, holder := e.leftoverMarkerState(t)
	state, errText := e.directPromote(t, ra, m, proto.PromotePlanned)
	t.Logf("the candidate's promote under the left-over marker: %s: %s; A reads %s; writable servers %q",
		state, errText, flagsText(t, ra.db), e.writableServers(t))
	if state == "succeeded" {
		t.Fatalf("a promote of A under a left-over -u marker with no lock file succeeded (A now writable: %q)", e.writableServers(t))
	}
	if ro, sro := flagsOf(t, ra.db); ro != "ON" || sro != "ON" {
		t.Errorf("A reads %s, %s after the refused promote; want ON, ON", ro, sro)
	}
	e.wantLeftoverStays(t, marker, "after the candidate's promote")

	if _, err := holder.ExecContext(context.Background(), "UNLOCK INSTANCE"); err != nil {
		t.Fatal(err)
	}
	waitForWithin(t, 2*time.Minute, "dbp-nobody on M", func() bool { return markerOf(t, m.db) == "dbp-nobody" })
	state, errText = e.directPromote(t, ra, m, proto.PromotePlanned)
	if state == "succeeded" {
		t.Fatalf("a promote of A under dbp-nobody succeeded: %s", errText)
	}
	if got := e.writableServers(t); len(got) != 0 {
		t.Errorf("writable servers at the end = %q, want none", got)
	}
}

// flagsText is "read_only/super_read_only" of db for a log line.
func flagsText(t *testing.T, db *sql.DB) string {
	t.Helper()
	ro, sro := flagsOf(t, db)
	return ro + "/" + sro
}
