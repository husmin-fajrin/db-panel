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
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// lockForPromoteSec locks the master for cand through its agent with a lock of
// sec seconds and returns once the lock file stands.
func (e *e2ePromoteTopology) lockForPromoteSec(t *testing.T, cand *e2eNode, sec int) {
	t.Helper()
	var res proto.LockForPromoteResult
	if err := e.p.Hub.Call(context.Background(), e.master.srv(), "mysql.lockForPromote",
		proto.LockForPromoteParams{Candidate: e.peerOf(t, cand), TimeoutSec: sec}, &res); err != nil {
		t.Fatalf("lockForPromote on %s for %s: %v", e.master.name, cand.name, err)
	}
	wantLockFor(t, e.master, cand)
}

// TestE2EClaimedPastDeadlineFinishes (spec 6.3, R246): a short lock (60 s), the
// promote fails after the master's lease was freed (the claim is killed between
// the candidate's last two checks), and the lock's end passes. The guard does
// not open a Claimed lock; the candidate, told to go on with no deadline (what
// Ulangi sends while the lock is claimed), finishes: A writable, M locked.
func TestE2EClaimedPastDeadlineFinishes(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	m, ra := e.master, e.ra
	e.waitReplicasSeen(t)
	e.lockForPromoteSec(t, ra, 60)
	l := claimedLockOf(t, m)
	h := claimKilledAtLastCheck(t, m)
	h.armed.Store(true)
	state, errText := e.directPromoteNoDeadline(t, ra, m)
	h.armed.Store(false)
	if !h.fired.Load() || state != "failed" {
		t.Fatalf("the promote with its claim killed: state %q, fired %v: %s", state, h.fired.Load(), errText)
	}
	waitForWithin(t, 30*time.Second, "the lock of M to be Claimed", func() bool { return claimedLockOf(t, m).Claimed })
	// The lock's end passes, with the guard's rounds after it: it does not open.
	if wait := time.Until(l.Deadline) + 20*time.Second; wait > 0 {
		time.Sleep(wait)
	}
	holdFor(t, 10*time.Second, "M stays locked past the lock's end", func() bool {
		return globalVar(t, m.db, "super_read_only") == "ON" && globalVar(t, m.db, "read_only") == "ON"
	})
	if !claimedLockOf(t, m).Claimed {
		t.Error("the lock of M is no longer Claimed after its end")
	}
	state, errText = e.directPromoteNoDeadline(t, ra, m)
	if state != "succeeded" {
		t.Fatalf("the promote repeated past the lock's end: state %q: %s", state, errText)
	}
	e.wantOneWritable(t, ra.name)
	if got := globalVar(t, m.db, "super_read_only"); got != "ON" {
		t.Errorf("M super_read_only = %s after A took over, want ON", got)
	}
}

// fillUsedListWhenLeaseFree writes a used-key list at its soft cap on n's agent
// the moment the lease of the lock on m is free (the old master is claimed), so
// the candidate's list is full at step 6 or 7 only (P407b, not P407). It stops
// when done is closed.
func fillUsedListWhenLeaseFree(t *testing.T, m, n *e2eNode, done <-chan struct{}) {
	t.Helper()
	var sb strings.Builder
	for i := range 61680 {
		fmt.Fprintf(&sb, "%016x\n", uint64(0xabc0000000000000)+uint64(i))
	}
	go func() {
		pins := mustPins(t, m.agent.dir)
		var nonce string
		for {
			select {
			case <-done:
				return
			case <-time.After(3 * time.Millisecond):
			}
			if nonce == "" {
				if l, ok, err := pins.ReadLock(); err == nil && ok {
					nonce = l.Nonce
				}
				continue
			}
			var free int
			if err := m.db.QueryRow("SELECT IS_FREE_LOCK(?)", "dbp-sewa-"+nonce).Scan(&free); err == nil && free == 1 {
				if err := os.WriteFile(filepath.Join(n.agent.dir, mysql.UsedNoncesFile), []byte(sb.String()), 0o600); err != nil {
					t.Errorf("write the used-key list: %v", err)
				}
				return
			}
		}
	}()
}

// TestE2EUlangiAfterCapFull (spec 6.3, P407b): the used-key list of the
// candidate reaches its limit after the lease was freed. The promote fails
// with P407b ("master lama sudah diklaim dan tetap terkunci"), Ulangi prints
// P407b again and never P407 (whose exit, a promote to another replica, is
// false for a claimed master), and root's unlock-master opens M.
func TestE2EUlangiAfterCapFull(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	m, ra := e.master, e.ra
	e.waitReplicasSeen(t)
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	fillUsedListWhenLeaseFree(t, m, ra, done)
	id, _ := e.startPromote(t, ra, proto.PromotePlanned, nil)
	job := waitEnded(t, e.p, id)
	if job.Status != store.JobFailed || !strings.Contains(job.Error, textP407bTail) {
		t.Fatalf("the promote with a full list ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, e.p, id))
	}
	for _, v := range []string{"super_read_only", "read_only"} {
		if got := globalVar(t, m.db, v); got != "ON" {
			t.Fatalf("%s on M after P407b = %s, want ON", v, got)
		}
	}
	waitForWithin(t, 30*time.Second, "the lock of M to be Claimed", func() bool { return claimedLockOf(t, m).Claimed })

	if status, body := e.pressUlangi(t, job); status != http.StatusSeeOther {
		t.Fatalf("Ulangi dari tahap ini = %d:\n%s", status, pageText(body))
	}
	again := waitJob(t, e.p, id, e2ePromoteTimeout, nil)
	if again.Status != store.JobFailed || !strings.Contains(again.Error, textP407bTail) || strings.Contains(again.Error, textP407Tail) {
		t.Fatalf("Ulangi with the list still full ended %s: %s\nwant P407b, never P407\n%s", again.Status, again.Error, jobLogText(t, e.p, id))
	}
	if got := e.writableServers(t); len(got) != 0 {
		t.Fatalf("writable servers = %q after P407b twice, want none (M stays locked)", got)
	}

	out := runCLI(t, m, 0, "unlock-master", "--ya")
	if !strings.Contains(out, "Kandidat promote dengan server_uuid") {
		t.Errorf("unlock-master printed no P404:\n%s", out)
	}
	wantMasterOpen(t, m.name, m.db)
	e.wantOneWritable(t, m.name)
	if ro, sro := flagsOf(t, ra.db); ro != "ON" || sro != "ON" {
		t.Errorf("A reads %s, %s after root opened M; want ON, ON", ro, sro)
	}
}

const (
	// The end of P418, after its cause.
	text5b3dP418Tail = "); agent mencoba menggantinya setiap 30 detik. Selama itu server ini tidak dikunci lagi (mengunci dari panel dan sudo dbpanel agent lock-master ditolak). " +
		"Bila ini bertahan, periksa sambungan yang memegang kunci backup atau hak dbpanel_repl (lihat log agent)"
	// The tail of P407b and of P407 that tell them apart.
	textP407bTail = "tulis tidak dibuka di server ini. Master lama sudah diklaim dan tetap terkunci"
	textP407Tail  = "promote baru ke server ini ditolak"
)

// p416aClaimHeld is P416a, whichever connection holds the claim.
var p416aClaimHeld = regexp.MustCompile(`^master ini tidak dikunci dan tetap bisa ditulis; promote dibatalkan: tanda klaim promote di MySQL server ini dipegang sambungan id \d+ \([^)]*\), padahal belum ada promote yang berjalan\. .*Memperbaiki baris merah"$`)

// replDB opens a pool as the replication account (dbpanel_repl) of n, the way
// the master's agent logs in to a peer.
func (e *e2ePromoteTopology) replDB(t *testing.T, n *e2eNode) *sql.DB {
	t.Helper()
	c := e.peerOf(t, n)
	db, err := sql.Open("mysql", fmt.Sprintf("%s:%s@tcp(%s:%d)/?tls=preferred", c.User, c.Password, c.Host, c.Port))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// TestE2ENoLiftDuringPlannedPromote (spec 13, rule S4): a planned promote while
// an application session with SUPER holds a transaction open on M and, after
// LockWrites, dbpanel_repl takes LOCK INSTANCE FOR BACKUP on M. super_read_only
// of M, sampled every 100 ms, is never OFF while the backup lock stands; the
// promote finishes, M ends quarantined and locked, and no lift runs while the
// backup lock is held. (The quarantine of a planned promote keeps the marker
// for the candidate, so it writes no dbp-nobody and needs no lift: the S4
// refusal of a lift under a backup lock is covered by TestE2EQuarantineLiftBounded.)
func TestE2ENoLiftDuringPlannedPromote(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	m, ra, rb := e.master, e.ra, e.rb
	e.waitReplicasSeen(t)

	// The application session with SUPER and its transaction, open before the lock.
	app, err := untaggedDB(t, m).Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Close() })
	for _, q := range []string{"START TRANSACTION", "SELECT COUNT(*) FROM a.t"} {
		if _, err := app.ExecContext(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	var lifts atomic.Int32
	var backupHeld atomic.Bool
	defer mysql.SetLiftedHook(func(string) {
		if backupHeld.Load() {
			lifts.Add(1)
		}
	})()

	// The sampler: super_read_only of M every 100 ms on one pinned session.
	ctl, err := m.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ctl.Close() })
	var offWhileHeld atomic.Int32
	stopSampler := make(chan struct{})
	samplerDone := make(chan struct{})
	go func() {
		defer close(samplerDone)
		for {
			select {
			case <-stopSampler:
				return
			case <-time.After(100 * time.Millisecond):
			}
			var v string
			if err := ctl.QueryRowContext(context.Background(), globalVarQuery, "super_read_only").Scan(&v); err == nil && v == "OFF" && backupHeld.Load() {
				offWhileHeld.Add(1)
			}
		}
	}()
	t.Cleanup(func() {
		select {
		case <-stopSampler:
		default:
			close(stopSampler)
		}
		<-samplerDone
	})

	// After LockWrites (the candidate is at its last stage before the opening),
	// dbpanel_repl takes the backup lock on M and keeps it.
	holder, err := e.replDB(t, m).Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { holder.Close() })
	hook := installStageHook(t, "before-open", func() {
		if _, err := holder.ExecContext(context.Background(), "LOCK INSTANCE FOR BACKUP"); err != nil {
			t.Errorf("LOCK INSTANCE FOR BACKUP as dbpanel_repl: %v", err)
			return
		}
		backupHeld.Store(true)
	})
	hook.armed.Store(true)
	id, _ := e.startPromote(t, ra, proto.PromotePlanned, nil)
	job := waitJob(t, e.p, id, e2ePromoteTimeout, nil)
	hook.armed.Store(false)
	if !hook.fired.Load() || job.Status != store.JobSucceeded {
		t.Fatalf("the promote with the backup lock taken on M ended %s (hook fired %v): %s\n%s", job.Status, hook.fired.Load(), job.Error, jobLogText(t, e.p, id))
	}
	e.wantOneWritable(t, ra.name)
	// The old master is quarantined and stays locked while the backup lock
	// stands: no lift is needed (the quarantine keeps the marker, which is the
	// candidate's to finish with) and none runs.
	holdFor(t, 20*time.Second, "M locked with the backup lock held", func() bool {
		return globalVar(t, m.db, "super_read_only") == "ON"
	})
	marker := markerOf(t, m.db)
	backupHeld.Store(false)
	if _, err := holder.ExecContext(context.Background(), "UNLOCK INSTANCE"); err != nil {
		t.Fatal(err)
	}
	// After the release too nothing lifts it: it stays locked.
	holdFor(t, 15*time.Second, "M locked after the backup lock was released", func() bool {
		return globalVar(t, m.db, "super_read_only") == "ON"
	})
	if n := offWhileHeld.Load(); n != 0 || lifts.Load() != 0 {
		t.Errorf("super_read_only of M read OFF %d times and %d lifts ran while the backup lock was held", n, lifts.Load())
	}
	t.Logf("marker on M with the backup lock held: %q; after the release: %q", marker, markerOf(t, m.db))
	e.wantPromoted(t, ra, m, rb, 3)
}

// TestE2ELeaseNameHeldByOther (spec 6.2, P398c): after M's agent released the
// lease for the candidate's claim, another session takes the lease's name. The
// candidate never reads it free: the promote fails with P398 naming that
// session's connection id, nothing changes on the candidate, M stays locked.
func TestE2ELeaseNameHeldByOther(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	m, ra := e.master, e.ra
	e.waitReplicasSeen(t)
	taker, err := m.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { taker.Close() })
	var takerID uint64
	if err := taker.QueryRowContext(context.Background(), "SELECT CONNECTION_ID()").Scan(&takerID); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	took := make(chan struct{})
	go func() {
		pins := mustPins(t, m.agent.dir)
		var nonce string
		for {
			select {
			case <-done:
				return
			case <-time.After(time.Millisecond):
			}
			if nonce == "" {
				if l, ok, err := pins.ReadLock(); err == nil && ok {
					nonce = l.Nonce
				}
				continue
			}
			// The name is taken the moment it is free, whoever held it: the agent
			// of M frees it for the claim.
			var got sql.NullInt64
			if err := taker.QueryRowContext(context.Background(), "SELECT GET_LOCK(?, 0)", "dbp-sewa-"+nonce).Scan(&got); err == nil && got.Valid && got.Int64 == 1 {
				close(took)
				return
			}
		}
	}()
	id, _ := e.startPromote(t, ra, proto.PromotePlanned, nil)
	job := waitEnded(t, e.p, id)
	select {
	case <-took:
	default:
		t.Fatalf("the test's session never took the lease name; the promote ended %s: %s", job.Status, job.Error)
	}
	want := fmt.Sprintf("kunci sewa di master lama masih dipegang sambungan id %d", takerID)
	if job.Status != store.JobFailed || !strings.Contains(job.Error, want) || !strings.Contains(job.Error, "promote ini dibatalkan sebelum tulis dibuka di server ini") {
		t.Fatalf("the promote with the lease name held by another ended %s: %s\nwant P398 with %q\n%s", job.Status, job.Error, want, jobLogText(t, e.p, id))
	}
	for _, n := range []*e2eNode{m, ra} {
		for _, v := range []string{"super_read_only", "read_only"} {
			if got := globalVar(t, n.db, v); got != "ON" {
				t.Errorf("%s on %s after P398 = %s, want ON", v, n.name, got)
			}
		}
	}
	if role := readPin(t, ra.agent.dir, mysql.RoleFile); role != "replica" {
		t.Errorf("A's role pin = %q after P398, want replica", role)
	}
}

// TestE2EMasterRestartAfterClaim (spec 6.3, R246): M's MySQL restarts after the
// candidate took the claim and M's lease was freed (the candidate is between
// its last two checks). The claim and the lease die with the restart: the
// promote fails before any write opened on A (P398f), M reads read-only again
// (its agent relocks it), the lock is Claimed and "Buka kunci promote" does not
// open it (P400). Two exits that work: Ulangi finishes the promote (A writable,
// M locked), or root's unlock-master with ya opens M and A stays a replica.
func TestE2EMasterRestartAfterClaim(t *testing.T) {
	skipWithoutE2E(t)
	run := func(t *testing.T, exit func(t *testing.T, e *e2ePromoteTopology, id string, job store.Job)) {
		e := startE2EPromoteTopology(t)
		m, ra := e.master, e.ra
		e.waitReplicasSeen(t)
		h := installStageHook(t, "before-open", func() { restartMySQL(t, m.inst) })
		h.armed.Store(true)
		id, _ := e.startPromote(t, ra, proto.PromotePlanned, nil)
		job := waitEnded(t, e.p, id)
		h.armed.Store(false)
		if !h.fired.Load() || job.Status != store.JobFailed {
			t.Fatalf("the promote with M restarted after the claim ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, e.p, id))
		}
		waitForWithin(t, 2*time.Minute, "the lock of M to be Claimed after the restart", func() bool { return claimedLockOf(t, m).Claimed })
		l := claimedLockOf(t, m)
		for _, v := range []string{"super_read_only", "read_only"} {
			waitVar(t, m.db, v, "ON")
		}
		refusal := e.callAgent(t, m, "mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: e.peerOf(t, ra)})
		if !strings.Contains(refusal, text5b3dP400Head+l.CandidateUUID) {
			t.Fatalf("unlockPromote after the restart answered %q, want P400", refusal)
		}
		if got := globalVar(t, m.db, "super_read_only"); got != "ON" {
			t.Fatalf("super_read_only on M after the refused unlock = %s", got)
		}
		if ro, sro := flagsOf(t, ra.db); ro != "ON" || sro != "ON" {
			t.Fatalf("A reads %s, %s after the failed promote; want ON, ON (nothing opened)", ro, sro)
		}
		exit(t, e, id, job)
	}
	t.Run("Ulangi finishes the promote", func(t *testing.T) {
		run(t, func(t *testing.T, e *e2ePromoteTopology, id string, job store.Job) {
			if status, body := e.pressUlangi(t, job); status != http.StatusSeeOther {
				t.Fatalf("Ulangi dari tahap ini = %d:\n%s", status, pageText(body))
			}
			job = waitJob(t, e.p, id, e2ePromoteTimeout, nil)
			if job.Status != store.JobSucceeded {
				t.Fatalf("Ulangi after the restart ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, e.p, id))
			}
			e.wantOneWritable(t, e.ra.name)
			if got := globalVar(t, e.master.db, "super_read_only"); got != "ON" {
				t.Errorf("super_read_only on M after A took over = %s, want ON", got)
			}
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

// TestE2EForcedUnlockAgainstReconnectingHolder (spec 13, R-D11, last resort):
// M is locked for A, A's agent is stopped, one dbpanel_repl session holds the
// claim and another holds LOCK INSTANCE FOR BACKUP on M. unlock-master --ya
// exits 1 at once with P413 naming the backup holder and the last resort, with
// no lift (M's flags stay 1 1, the marker stays). Without --ya the same P413
// is followed by P417; "buka paksa" opens M; while the backup lock stands the
// marker stays -u (P418 in M's status, M cannot be locked again); once the
// backup lock is released dbp-nobody lands and P418 clears. A restarted
// candidate told to promote refuses because M is writable.
func TestE2EForcedUnlockAgainstReconnectingHolder(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	m, ra := e.master, e.ra
	e.waitReplicasSeen(t)
	e.lockMasterFor(t, ra)
	lock := wantLockFor(t, m, ra)
	ra.agent.stop(t)

	repl := e.replDB(t, m)
	ctx := context.Background()
	backup, err := repl.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { backup.Close() })
	if _, err := backup.ExecContext(ctx, "LOCK INSTANCE FOR BACKUP"); err != nil {
		t.Fatalf("LOCK INSTANCE FOR BACKUP as dbpanel_repl: %v", err)
	}
	var backupID uint64
	if err := backup.QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&backupID); err != nil {
		t.Fatal(err)
	}
	// The claim holder keeps coming back: whenever its session ends, a new one
	// takes the claim again.
	stopHolder := make(chan struct{})
	holderDone := make(chan struct{})
	go func() {
		defer close(holderDone)
		var conn *sql.Conn
		for {
			select {
			case <-stopHolder:
				if conn != nil {
					conn.Close()
				}
				return
			case <-time.After(200 * time.Millisecond):
			}
			if conn != nil {
				if err := conn.PingContext(ctx); err == nil {
					continue
				}
				conn.Close()
				conn = nil
			}
			c, err := repl.Conn(ctx)
			if err != nil {
				continue
			}
			var got sql.NullInt64
			if err := c.QueryRowContext(ctx, "SELECT GET_LOCK('dbpanel_promote_claim', 0)").Scan(&got); err != nil || !got.Valid || got.Int64 != 1 {
				c.Close()
				continue
			}
			conn = c
		}
	}()
	t.Cleanup(func() {
		close(stopHolder)
		<-holderDone
	})
	waitForWithin(t, 10*time.Second, "the claim to be held", func() bool {
		var id sql.NullInt64
		return m.db.QueryRow("SELECT IS_USED_LOCK('dbpanel_promote_claim')").Scan(&id) == nil && id.Valid
	})
	flagsStay := func(when string) {
		t.Helper()
		if ro, sro := flagsOf(t, m.db); ro != "ON" || sro != "ON" {
			t.Fatalf("M reads %s, %s %s; want ON, ON", ro, sro, when)
		}
	}

	// With --ya: P413 at once, naming the backup holder and the last resort.
	start := time.Now()
	out := runCLIAnswering(t, m, 1, "", "unlock-master", "--ya")
	if took := time.Since(start); took > 25*time.Second {
		t.Errorf("unlock-master --ya took %s, want P413 at once", took.Round(time.Second))
	}
	for _, want := range []string{"tanda kunci promote di MySQL server ini tidak bisa diganti", fmt.Sprint(backupID), "buka paksa"} {
		if !strings.Contains(out, want) {
			t.Errorf("unlock-master --ya printed no %q:\n%s", want, out)
		}
	}
	flagsStay("after unlock-master --ya")
	if got := markerOf(t, m.db); got != lock {
		t.Errorf("marker on M after the refused --ya = %q, want the lock's %q", got, lock)
	}

	// Without --ya: P413, P417, then the last resort.
	out = runCLIAnswering(t, m, 0, "ya\nbuka paksa\n", "unlock-master")
	for _, want := range []string{"tanda kunci promote di MySQL server ini tidak bisa diganti", "JALAN TERAKHIR: buka paksa"} {
		if !strings.Contains(out, want) {
			t.Errorf("unlock-master without --ya printed no %q:\n%s", want, out)
		}
	}
	wantMasterOpen(t, m.name, m.db)
	if got := markerOf(t, m.db); !strings.HasSuffix(got, "-u") {
		t.Errorf("marker on M after the last resort = %q, want the -u marker (nobody cannot land under the backup lock)", got)
	}
	waitForWithin(t, 3*time.Minute, "P418 in the status of M", func() bool {
		return strings.HasPrefix(mysqlStatusOf(t, e, m).PromoteMarkerLeft, text5b3dP418Head)
	})
	// During P418 M cannot be locked again, by any path. The panel's
	// mysql.setReadOnly{on} is refused by the master's role (the agent never
	// locks a pinned master that way); root's lock-master is refused with P418
	// (its fixed words around the cause: the marker write that waits behind the
	// backup lock ends with 1205); a promote's mysql.lockForPromote is refused
	// before it writes anything (P416a: the claim is held).
	const wantSetReadOnly = "server ini dipin sebagai master; perintah mysql.setReadOnly{on} ditolak karena hanya untuk server yang bukan master. " +
		"Jangan ubah peran server ini kecuali server lain sudah menjadi master dan aplikasi tidak lagi memakai server ini."
	if got := e.callAgent(t, m, "mysql.setReadOnly", proto.ReadOnlyParams{On: true}); got != wantSetReadOnly {
		t.Errorf("mysql.setReadOnly{on} during P418 answered %q, want %q", got, wantSetReadOnly)
	}
	lockMaster := strings.TrimSpace(runCLI(t, m, 1, "lock-master"))
	if !strings.HasPrefix(lockMaster, text5b3dP418Head+"tulis tanda kunci untuk dbpanel_repl@%: Error 1205 (HY000)") || !strings.HasSuffix(lockMaster, text5b3dP418Tail) {
		t.Errorf("lock-master during P418 answered %q\nwant P418 (%q, cause 1205, %q)", lockMaster, text5b3dP418Head, text5b3dP418Tail)
	}
	lockRefusal := e.callAgent(t, m, "mysql.lockForPromote", proto.LockForPromoteParams{Candidate: e.peerOf(t, ra), TimeoutSec: 1800})
	if !p416aClaimHeld.MatchString(lockRefusal) {
		t.Errorf("mysql.lockForPromote during P418 answered %q\nwant P416a (the claim is held)", lockRefusal)
	}
	if ro, sro := flagsOf(t, m.db); ro != "OFF" || sro != "OFF" {
		t.Errorf("M reads %s, %s after the refused lock attempts; want OFF, OFF (still open)", ro, sro)
	}
	if got := markerOf(t, m.db); !strings.HasSuffix(got, "-u") {
		t.Errorf("marker on M after the refused lock attempts = %q, want the -u marker still", got)
	}
	e.wantOneWritable(t, m.name, ra)

	// The candidate comes back and is told to promote: M is writable, it refuses.
	ra.agent.start(t)
	state, errText := e.directPromote(t, ra, m, proto.PromotePlanned)
	if state == "succeeded" {
		t.Fatalf("a promote of A against the opened M succeeded: %s", errText)
	}
	if ro, sro := flagsOf(t, ra.db); ro != "ON" || sro != "ON" {
		t.Errorf("A reads %s, %s after the refused promote; want ON, ON", ro, sro)
	}
	e.wantOneWritable(t, m.name)

	// The backup lock goes: nobody lands within 30 seconds (plus a round) and
	// P418 clears.
	if _, err := backup.ExecContext(ctx, "UNLOCK INSTANCE"); err != nil {
		t.Fatal(err)
	}
	waitForWithin(t, 2*time.Minute, "dbp-nobody on M", func() bool { return markerOf(t, m.db) == "dbp-nobody" })
	waitForWithin(t, 30*time.Second, "P418 to clear", func() bool { return mysqlStatusOf(t, e, m).PromoteMarkerLeft == "" })
}

// TestE2EUnlockMasterRaceWithCandidate (spec 6.4, the race with a candidate):
// the candidate holds the claim and is stopped at one of two points: between
// step 6 and the write of the promote record (stage "before-record"), or
// between its last two checks before the opening statement (stage
// "before-open"). unlock-master with ya writes dbp-nobody, waits for the claim
// and refuses with P414 (exit 1) while the candidate holds it; nothing opens.
// The candidate, released, reads the marker changed and cancels before any
// write opened on A (P398f). Run again, the command opens M. Never are both
// writable.
func TestE2EUnlockMasterRaceWithCandidate(t *testing.T) {
	skipWithoutE2E(t)
	for _, stage := range []string{"before-record", "before-open"} {
		t.Run(stage, func(t *testing.T) { unlockMasterRaceAt(t, stage) })
	}
}

func unlockMasterRaceAt(t *testing.T, stage string) {
	e := startE2EPromoteTopology(t)
	m, ra := e.master, e.ra
	e.waitReplicasSeen(t)
	reached := make(chan struct{})
	release := make(chan struct{})
	h := installStageHook(t, stage, func() {
		close(reached)
		<-release
	})
	h.armed.Store(true)
	id, _ := e.startPromote(t, ra, proto.PromotePlanned, nil)
	select {
	case <-reached:
	case <-time.After(2 * time.Minute):
		close(release)
		t.Fatalf("the candidate never reached stage %s\n%s", stage, jobLogText(t, e.p, id))
	}
	only := func(when string, want ...string) {
		t.Helper()
		if got := e.writableServers(t); !slices.Equal(got, want) {
			t.Fatalf("writable servers %s = %q, want %q", when, got, want)
		}
	}
	only("while the candidate holds the claim")
	out := runCLI(t, m, 1, "unlock-master", "--ya")
	if !strings.Contains(out, "server ini tidak dibuka: tanda klaim promote di MySQL server ini dipegang sambungan id") {
		close(release)
		t.Fatalf("unlock-master against a claim held printed no P414:\n%s", out)
	}
	only("after the refused unlock-master")
	if got := markerOf(t, m.db); got != "dbp-nobody" {
		t.Errorf("marker on M after the refused unlock-master = %q, want dbp-nobody (written first, P414 says so)", got)
	}
	// The candidate goes on: its next check reads the marker changed and cancels.
	close(release)
	job := waitEnded(t, e.p, id)
	h.armed.Store(false)
	if job.Status != store.JobFailed {
		t.Fatalf("the candidate after the marker changed ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, e.p, id))
	}
	only("after the candidate cancelled")
	if ro, sro := flagsOf(t, ra.db); ro != "ON" || sro != "ON" {
		t.Errorf("A reads %s, %s after it cancelled; want ON, ON", ro, sro)
	}
	// Run again, with the claim free, the command opens M.
	runCLI(t, m, 0, "unlock-master", "--ya")
	wantMasterOpen(t, m.name, m.db)
	only("after unlock-master opened M", m.name)
}
