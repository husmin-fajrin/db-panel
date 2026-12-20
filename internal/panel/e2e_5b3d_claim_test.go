package panel

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Part B of plan 5b-3d switched on (spec 13): the old master writes the -u
// marker and ClaimRule 1, the candidate refuses an older agent's marker, and
// the master opens itself only through its unbroken lease. The agents and the
// panel are the real ones; only what a hostile or broken world would do is
// done by hand.

// The texts of spec section 9 these tests look for, copied from the code (the
// constants there are unexported).
const (
	// P408, the candidate's refusal of the 62-character marker. Argument: the old master.
	text5b3dP408 = `master lama %s memakai tanda kunci promote versi lama: agent di master itu belum diperbarui ke versi dengan klaim kandidat. Promote terencana ke server ini ditolak dan tidak ada yang diubah di server ini. Perbarui agent di master lama itu (Pasang ulang agent di halaman servernya). Bila sesudah itu master lama tetap terkunci, jalankan di master lama sudo dbpanel agent unlock-master (perintah itu bertanya dulu). Lalu jalankan promote terencana lagi`
	// P400 up to its first argument pair: the master no longer holds the lease.
	text5b3dP400Head = `master ini tidak lagi memegang kunci sewa promote untuk kandidat dengan server_uuid `
	// P418: a -u marker left on a writable master.
	text5b3dP418Head = `tanda kunci promote lama masih ada di MySQL server ini (`
)

// oldAgentMarker is the 62-character marker of an agent that does not know
// the lease: a lock for cand with a nonce and the start time of n's MySQL.
func oldAgentMarker(t *testing.T, n, cand *e2eNode) string {
	t.Helper()
	return "dbp-" + uuidOf(t, cand.db) + "-00000000000000c1-" + fmt.Sprintf("%08x", bootOf(t, n.db))
}

// grantMarker writes marker as the dbp- grant of every dbpanel_repl row on
// n's MySQL, outside the binary log, as the agent's marker write does (any
// other dbp- grant is revoked first).
func grantMarker(t *testing.T, n *e2eNode, marker string) {
	t.Helper()
	ctx := context.Background()
	conn, err := n.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "SET SESSION sql_log_bin = 0"); err != nil {
		t.Fatal(err)
	}
	rows, err := conn.QueryContext(ctx, "SELECT host FROM mysql.user WHERE user = 'dbpanel_repl'")
	if err != nil {
		t.Fatal(err)
	}
	var hosts []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			t.Fatal(err)
		}
		hosts = append(hosts, h)
	}
	rows.Close()
	if len(hosts) == 0 {
		t.Fatal("no dbpanel_repl account on " + n.name)
	}
	for _, h := range hosts {
		if old := markerOf(t, n.db); old != "" {
			if _, err := conn.ExecContext(ctx, "REVOKE ALL PRIVILEGES ON `"+old+"`.* FROM 'dbpanel_repl'@'"+h+"'"); err != nil {
				t.Fatalf("revoke %s: %v", old, err)
			}
		}
		if _, err := conn.ExecContext(ctx, "GRANT SELECT ON `"+marker+"`.* TO 'dbpanel_repl'@'"+h+"'"); err != nil {
			t.Fatalf("grant %s: %v", marker, err)
		}
	}
}

// TestE2EMixedOldMarkerRefused (spec 6.6, mixed versions): a master whose
// marker is the 62-character form of an older agent is refused by the
// candidate with P408 and nothing changes; the marker this version writes is
// 64 characters ending in -u, which the parser of an older candidate (one that
// accepts the 62-character form only) does not match, so that candidate refuses
// it as a marker it cannot read.
func TestE2EMixedOldMarkerRefused(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	m, ra := e.master, e.ra
	e.waitReplicasSeen(t)

	// M, locked by an older agent: its marker names A in the old form.
	old := oldAgentMarker(t, m, ra)
	if len(old) != 62 {
		t.Fatalf("the test's marker %q has %d characters, want 62", old, len(old))
	}
	grantMarker(t, m, old)
	execSQL(t, m.db, "SET GLOBAL super_read_only = ON", "SET GLOBAL read_only = ON")
	state, errText := e.directPromote(t, ra, m, proto.PromotePlanned)
	want := fmt.Sprintf(text5b3dP408, m.addr())
	if state != "failed" || errText != want {
		t.Fatalf("planned promote of A under a 62-character marker: state %q, error:\n%s\nwant failed with P408:\n%s", state, errText, want)
	}
	if ro, sro := flagsOf(t, ra.db); ro != "ON" || sro != "ON" {
		t.Errorf("A reads %s, %s after the refused promote; want ON, ON", ro, sro)
	}
	if got := markerOf(t, m.db); got != old {
		t.Errorf("marker on M changed from %q to %q", old, got)
	}
	if role := readPin(t, ra.agent.dir, mysql.RoleFile); role != "replica" {
		t.Errorf("A's role pin = %q after the refused promote", role)
	}

	// This version's agent on M writes the -u form, which an older candidate's
	// parser does not take.
	execSQL(t, m.db, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF")
	e.lockMasterFor(t, ra)
	lock := wantLockFor(t, m, ra)
	if len(lock) != 64 || !strings.HasSuffix(lock, "-u") {
		t.Fatalf("the marker M's agent wrote = %q (%d characters), want 64 ending in -u", lock, len(lock))
	}
	oldParser := regexp.MustCompile(`^dbp-([0-9a-f]{32})-([0-9a-f]{16})-([0-9a-f]{8})$`)
	if oldParser.MatchString(lock) {
		t.Errorf("the 5b-3c parser takes the -u marker %q", lock)
	}
	if !oldParser.MatchString(old) {
		t.Errorf("the 5b-3c parser does not take its own form %q", old)
	}
	l, _, _ := mustPins(t, m.agent.dir).ReadLock()
	if l.ClaimRule != 1 {
		t.Errorf("the lock file on M has ClaimRule %d, want 1", l.ClaimRule)
	}
}

// leaseHolder is the connection that holds the lease of nonce on n, 0 when free.
func leaseHolder(t *testing.T, n *e2eNode, nonce string) uint64 {
	t.Helper()
	var id sql.NullInt64
	if err := n.db.QueryRow("SELECT IS_USED_LOCK(?)", "dbp-sewa-"+nonce).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if !id.Valid {
		return 0
	}
	return uint64(id.Int64)
}

// mysqlStatusOf is mysql.status of n's agent.
func mysqlStatusOf(t *testing.T, e *e2ePromoteTopology, n *e2eNode) proto.MySQLStatus {
	t.Helper()
	var st proto.MySQLStatus
	if err := e.p.Hub.Call(context.Background(), n.srv(), "mysql.status", nil, &st); err != nil {
		t.Fatalf("mysql.status on %s: %v", n.name, err)
	}
	return st
}

// TestE2EOpenKeepsLeaseUntilNobody (spec 6.4, m4): the master opens itself (the
// panel's "Buka kunci promote", mysql.unlockPromote) but the agent's own
// dbp-nobody cannot be written because a session holds the backup lock: the lock
// file goes, the job is done, the lease stays held while the marker is -u (a
// waiting candidate never reads it free), P418 is in the status; once the
// backup lock is released nobody lands within 30 seconds, the lease is
// released and P418 clears.
func TestE2EOpenKeepsLeaseUntilNobody(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	m, ra := e.master, e.ra
	e.waitReplicasSeen(t)
	e.lockMasterFor(t, ra)
	l, _, _ := mustPins(t, m.agent.dir).ReadLock()
	nonce := l.Nonce
	if leaseHolder(t, m, nonce) == 0 {
		t.Fatal("the lease is not held after the lock")
	}
	// A is read-only for every account and a replica: the unlock may open M.
	holder, err := untaggedDB(t, m).Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { holder.Close() })
	if _, err := holder.ExecContext(context.Background(), "LOCK INSTANCE FOR BACKUP"); err != nil {
		t.Fatal(err)
	}
	// Opening M while the backup lock stands: OpenWrites is not held by it, the
	// dbp-nobody GRANT is.
	if refusal := e.callAgent(t, m, "mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: e.peerOf(t, ra)}); refusal != "" {
		t.Fatalf("unlockPromote with the backup lock held: %s", refusal)
	}
	waitVar(t, m.db, "super_read_only", "OFF")
	waitVar(t, m.db, "read_only", "OFF")
	if _, err := os.Lstat(filepath.Join(m.agent.dir, mysql.LockFile)); err == nil {
		t.Error("the lock file stands after the opening: it goes whatever nobody did")
	}
	if got := markerOf(t, m.db); !strings.HasSuffix(got, "-u") {
		t.Fatalf("marker on M = %q, want the -u marker still (nobody could not be written)", got)
	}
	if leaseHolder(t, m, nonce) == 0 {
		t.Error("the lease was released while the marker is still -u: a waiting candidate would read it free")
	}
	var free int
	if err := m.db.QueryRow("SELECT IS_FREE_LOCK(?)", "dbp-sewa-"+nonce).Scan(&free); err != nil || free != 0 {
		t.Errorf("IS_FREE_LOCK(lease) = %d, %v; want 0 (held)", free, err)
	}
	// P418 shows in the status until nobody lands (the guard tries every 30 s;
	// a try under the backup lock fails in about 10 s).
	waitForWithin(t, 3*time.Minute, "P418 in the status of M", func() bool {
		return strings.HasPrefix(mysqlStatusOf(t, e, m).PromoteMarkerLeft, text5b3dP418Head)
	})

	// The backup lock goes: nobody lands within 30 seconds (plus a round), the
	// lease is released, P418 clears.
	if _, err := holder.ExecContext(context.Background(), "UNLOCK INSTANCE"); err != nil {
		t.Fatal(err)
	}
	waitForWithin(t, 2*time.Minute, "dbp-nobody on M", func() bool { return markerOf(t, m.db) == "dbp-nobody" })
	waitForWithin(t, 30*time.Second, "the lease to be released after nobody", func() bool { return leaseHolder(t, m, nonce) == 0 })
	waitForWithin(t, 30*time.Second, "P418 to clear", func() bool { return mysqlStatusOf(t, e, m).PromoteMarkerLeft == "" })
}

// directPromoteNoDeadline is directPromote for a planned promote that sends no
// LockRemainingSec and no LockDeadline, as the panel does while the lock is
// claimed (spec 6.2, C2).
func (e *e2ePromoteTopology) directPromoteNoDeadline(t *testing.T, cand, old *e2eNode) (state, errText string) {
	t.Helper()
	topo, err := e.p.Store.GetTopologyByMaster(old.srv())
	if err != nil {
		t.Fatal(err)
	}
	plain, err := e.p.box.Open(topo.ReplPasswordEnc)
	if err != nil {
		t.Fatal(err)
	}
	params := proto.PromoteParams{Mode: proto.PromotePlanned,
		OldSource: proto.PeerCred{Host: "127.0.0.1", Port: old.inst.Port, User: topo.ReplUser, Password: string(plain)},
		ReplUser:  topo.ReplUser, ReplPassword: string(plain)}
	ctx, cancel := context.WithTimeout(context.Background(), e2ePromoteTimeout)
	defer cancel()
	var started proto.StartedJob
	if err := e.p.Hub.Call(ctx, cand.srv(), "mysql.promote", params, &started); err != nil {
		return "refused", err.Error()
	}
	for {
		var s proto.JobStatus
		if err := e.p.Hub.Call(ctx, cand.srv(), "job.status", proto.JobIDParams{JobID: started.JobID}, &s); err != nil {
			t.Fatalf("job.status of the promote on %s: %v", cand.name, err)
		}
		if s.State != "running" {
			return s.State, s.Error
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// claimedLockOf reads the lock file of n's agent.
func claimedLockOf(t *testing.T, n *e2eNode) mysql.PromoteLock {
	t.Helper()
	l, ok, err := mustPins(t, n.agent.dir).ReadLock()
	if err != nil || !ok {
		t.Fatalf("lock file of %s = %v, %v", n.name, ok, err)
	}
	return l
}

// TestE2EMasterRestartDuringLock (spec 6.3, "Harga yang jujur"; R246): MySQL on
// the master restarts while the lock stands, before any claim. The lease is
// gone, so the lock is Claimed (the cause on record), the guard and "Buka kunci
// promote" do not open M (P400), and M stays locked. Two exits that work:
// the candidate finishes the promote (Ulangi: no deadline is sent and the lock
// may have run out), or root's unlock-master with ya opens M and A stays a
// replica.
func TestE2EMasterRestartDuringLock(t *testing.T) {
	skipWithoutE2E(t)
	lockedThenRestarted := func(t *testing.T, timeoutSec int) (*e2ePromoteTopology, *e2eNode, *e2eNode, mysql.PromoteLock) {
		e := startE2EPromoteTopology(t)
		m, ra := e.master, e.ra
		e.waitReplicasSeen(t)
		var res proto.LockForPromoteResult
		if err := e.p.Hub.Call(context.Background(), m.srv(), "mysql.lockForPromote",
			proto.LockForPromoteParams{Candidate: e.peerOf(t, ra), TimeoutSec: timeoutSec}, &res); err != nil {
			t.Fatalf("lockForPromote: %v", err)
		}
		wantLockFor(t, m, ra)
		if l := claimedLockOf(t, m); l.Claimed || l.ClaimRule != 1 {
			t.Fatalf("a new lock = %+v, want ClaimRule 1 and not Claimed", l)
		}
		restartMySQL(t, m.inst)
		// The lease died with MySQL: the lease guard's next ping fails, or the
		// agent's own check finds the session gone; the lock is Claimed.
		waitForWithin(t, 2*time.Minute, "the lock of M to be Claimed after the restart of its MySQL", func() bool {
			return claimedLockOf(t, m).Claimed
		})
		l := claimedLockOf(t, m)
		if l.ClaimCause != "sesi sewa putus" && l.ClaimCause != "agent menyala ulang" {
			t.Errorf("ClaimCause = %q, want sesi sewa putus", l.ClaimCause)
		}
		for _, v := range []string{"super_read_only", "read_only"} {
			if got := globalVar(t, m.db, v); got != "ON" {
				t.Fatalf("%s on M after its restart = %s, want ON", v, got)
			}
		}
		// "Buka kunci promote" (mysql.unlockPromote) does not open M: P400.
		refusal := e.callAgent(t, m, "mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: e.peerOf(t, ra)})
		if !strings.Contains(refusal, text5b3dP400Head+l.CandidateUUID) {
			t.Fatalf("unlockPromote after the restart answered %q, want P400", refusal)
		}
		if got := globalVar(t, m.db, "super_read_only"); got != "ON" {
			t.Fatalf("super_read_only on M after the refused unlock = %s", got)
		}
		return e, m, ra, l
	}

	t.Run("Ulangi finishes, also past the lock's end", func(t *testing.T) {
		e, m, ra, l := lockedThenRestarted(t, 60)
		// The lock's end (60 s) passes: the guard does not open a Claimed lock.
		if wait := time.Until(l.Deadline) + 15*time.Second; wait > 0 {
			time.Sleep(wait)
		}
		if got := globalVar(t, m.db, "super_read_only"); got != "ON" {
			t.Fatalf("super_read_only on M after the lock's end = %s: the guard opened it", got)
		}
		state, errText := e.directPromoteNoDeadline(t, ra, m)
		if state != "succeeded" {
			t.Fatalf("promote of A after the restart of M: state %q: %s", state, errText)
		}
		e.wantOneWritable(t, ra.name)
		if got := globalVar(t, m.db, "super_read_only"); got != "ON" {
			t.Errorf("M is writable after A took over (super_read_only %s)", got)
		}
	})

	t.Run("unlock-master with ya opens M, A stays a replica", func(t *testing.T) {
		e, m, ra, _ := lockedThenRestarted(t, 1800)
		out := runCLI(t, m, 0, "unlock-master", "--ya")
		if !strings.Contains(out, "Kandidat promote dengan server_uuid") {
			t.Errorf("unlock-master printed no P404:\n%s", out)
		}
		wantMasterOpen(t, m.name, m.db)
		e.wantOneWritable(t, m.name)
		if ro, sro := flagsOf(t, ra.db); ro != "ON" || sro != "ON" {
			t.Errorf("A reads %s, %s after root opened M; want ON, ON (still a replica)", ro, sro)
		}
		if got := markerOf(t, m.db); got != "dbp-nobody" {
			t.Errorf("marker on M after unlock-master = %q, want dbp-nobody", got)
		}
		if _, err := os.Lstat(filepath.Join(m.agent.dir, mysql.LockFile)); err == nil {
			t.Error("the lock file stands after unlock-master")
		}
	})
}

// claimKilledAtLastCheck makes the candidate's claim session end between its
// two checks before the opening statement (the stage "before-open" is between
// them): the second check, on the claim session, finds the claim gone and the
// promote is refused (spec 6.2 item 8, P398f) after the lease was freed.
func claimKilledAtLastCheck(t *testing.T, m *e2eNode) *stageHook {
	t.Helper()
	return installStageHook(t, "before-open", func() {
		var id sql.NullInt64
		if err := m.db.QueryRow("SELECT IS_USED_LOCK('dbpanel_promote_claim')").Scan(&id); err != nil || !id.Valid {
			t.Errorf("the claim is not held at the last check: %v %v", id, err)
			return
		}
		execSQL(t, m.db, fmt.Sprintf("KILL %d", id.Int64))
	})
}

// TestE2EAbortAfterClaimHasExits (spec 6.4, R246, section 15 mistake 4): the
// promote fails after the master's lease was freed (the claim is killed
// between the candidate's last two checks). The master stays locked and safe;
// the job page shows P403 and offers Ulangi dari tahap ini but not Buka kunci
// promote (the panel can no longer open it), and no text of the failed promote
// promises a panel opening of the master or a new promote from its page.
// Ulangi dari tahap ini is refused by the candidate (the failed attempt's
// restore spent the key, P443) with no promise of a panel opening; root's
// unlock-master (P404, ya) opens M and A stays a replica.
func TestE2EAbortAfterClaimHasExits(t *testing.T) {
	skipWithoutE2E(t)
	run := func(t *testing.T, exit func(t *testing.T, e *e2ePromoteTopology, id string, job store.Job)) {
		e := startE2EPromoteTopology(t)
		m, ra := e.master, e.ra
		e.waitReplicasSeen(t)
		h := claimKilledAtLastCheck(t, m)
		h.armed.Store(true)
		id, _ := e.startPromote(t, ra, proto.PromotePlanned, nil)
		job := waitEnded(t, e.p, id)
		h.armed.Store(false)
		if !h.fired.Load() || job.Status != store.JobFailed {
			t.Fatalf("the promote with its claim killed ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, e.p, id))
		}
		// Safe: M locked, its lock Claimed (the lease is free).
		for _, v := range []string{"super_read_only", "read_only"} {
			if got := globalVar(t, m.db, v); got != "ON" {
				t.Fatalf("%s on M after the failed promote = %s, want ON", v, got)
			}
		}
		waitForWithin(t, 30*time.Second, "the lock of M to be Claimed", func() bool { return claimedLockOf(t, m).Claimed })
		// No text of the failed promote promises the panel's opening of M.
		log := jobLogText(t, e.p, id)
		page := e.ui.get("/jobs/" + id)
		for _, bad := range []string{"dari halaman masternya", "panel membuka kuncinya", "tekan \"Buka kunci promote\" "} {
			if strings.Contains(job.Error, bad) || strings.Contains(log, bad) {
				t.Errorf("the failed promote's texts promise %q:\nerror: %s\nlog:\n%s", bad, job.Error, log)
			}
		}
		got := offeredButtons(page)
		if slices.Contains(got, "Buka kunci promote") {
			t.Errorf("the job page offers Buka kunci promote of a claimed lock: %q", got)
		}
		if !slices.Contains(got, "Ulangi dari tahap ini") {
			t.Errorf("the job page offers %q, want Ulangi dari tahap ini", got)
		}
		if box := boxTextOf(page); !strings.Contains(box, "tetap terkunci dan aman (tidak bisa ditulis)") {
			t.Errorf("the job page has no P403:\n%s", box)
		}
		exit(t, e, id, job)
	}
	// Ulangi after a failure at the last check: the failed attempt's restore
	// spent the lock's key (its record was cleared), so the candidate refuses
	// the same lock again with P443 (the first-opening rule's P319 worded for a
	// lease that reads free); nothing changes and no text of it promises the
	// panel's opening of M or a new promote from the master's page (R246). The
	// exit that works there is root's unlock-master.
	t.Run("Ulangi shows P443 and no promise of a panel opening", func(t *testing.T) {
		run(t, func(t *testing.T, e *e2ePromoteTopology, id string, job store.Job) {
			if status, body := e.pressUlangi(t, job); status != http.StatusSeeOther {
				t.Fatalf("Ulangi dari tahap ini = %d:\n%s", status, pageText(body))
			}
			job = waitJob(t, e.p, id, e2ePromoteTimeout, nil)
			if job.Status != store.JobFailed {
				t.Fatalf("Ulangi after the failure ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, e.p, id))
			}
			log := jobLogText(t, e.p, id)
			if want := fmt.Sprintf(text5b3cP443, e.master.addr()); !strings.Contains(log, want) {
				t.Errorf("the job log after Ulangi has no P443:\n%s\nwant it to hold\n%s", log, want)
			}
			for _, bad := range []string{"dari halaman masternya", "panel membuka kuncinya", "tekan \"Buka kunci promote\" ", "jalankan promote terencana lagi"} {
				if strings.Contains(job.Error, bad) {
					t.Errorf("the refusal after Ulangi promises %q:\n%s", bad, job.Error)
				}
			}
			for _, v := range []string{"super_read_only", "read_only"} {
				if got := globalVar(t, e.master.db, v); got != "ON" {
					t.Errorf("%s on M after Ulangi = %s, want ON", v, got)
				}
			}
			if ro, sro := flagsOf(t, e.ra.db); ro != "ON" || sro != "ON" {
				t.Errorf("A reads %s, %s after the refused Ulangi; want ON, ON", ro, sro)
			}
			// The exit the texts name works.
			runCLI(t, e.master, 0, "unlock-master", "--ya")
			wantMasterOpen(t, e.master.name, e.master.db)
			e.wantOneWritable(t, e.master.name)
		})
	})
	t.Run("unlock-master opens M, A stays a replica", func(t *testing.T) {
		run(t, func(t *testing.T, e *e2ePromoteTopology, id string, job store.Job) {
			out := runCLI(t, e.master, 0, "unlock-master", "--ya")
			if !strings.Contains(out, "Kandidat promote dengan server_uuid") {
				t.Errorf("unlock-master printed no P404:\n%s", out)
			}
			wantMasterOpen(t, e.master.name, e.master.db)
			e.wantOneWritable(t, e.master.name)
			if ro, sro := flagsOf(t, e.ra.db); ro != "ON" || sro != "ON" {
				t.Errorf("A reads %s, %s after root opened M; want ON, ON", ro, sro)
			}
		})
	})
}
