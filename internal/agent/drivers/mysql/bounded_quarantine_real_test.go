package mysql_test

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// queuedQuarantineRig is a writable old master whose quarantine is asked for
// (the panel's mysql.quarantine), by the path chosen: "self" is a master
// pin that quarantines itself (selfQuarantine), "re" is a pin already
// quarantined under the same new master (requarantine).
func queuedQuarantineRig(t *testing.T, path string) (*pinRig, *cmRig) {
	t.Helper()
	inst := testmysql.Start(t, testmysql.Options{})
	replUser(t, inst)
	db := rootDB(t, inst)
	var dir string
	switch path {
	case "re":
		dir = pinDir(t, "quarantined", guardCandidateKey)
	default:
		dir = pinDir(t, "master", "")
	}
	r := newPinRig(t, inst.Host(), dir)
	var uuid string
	if err := db.QueryRow("SELECT @@global.server_uuid").Scan(&uuid); err != nil {
		t.Fatal(err)
	}
	peer := &fakePeer{}
	t.Cleanup(mysql.SetReadPeer(peer.read))
	peer.set(mysql.PeerState{Reachable: true, GTIDExecuted: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee:1-4,\n" + uuid + ":1-9",
		ServerUUID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"})
	if err := mysql.RecordReplicasSeen(r.d.SeenPath, []string{guardCandidate.Host}, time.Now()); err != nil {
		t.Fatal(err)
	}
	return r, &cmRig{inst: inst, admin: db}
}

// requestRun is a request sent in the background, with the time it took.
type requestRun struct {
	done chan struct{}
	resp proto.Response
	took time.Duration
}

func startQuarantine(r *pinRig) *requestRun {
	q := &requestRun{done: make(chan struct{})}
	start := time.Now()
	go func() {
		q.resp = r.dispatch("mysql.quarantine", quarantineParams)
		q.took = time.Since(start)
		close(q.done)
	}()
	return q
}

func (q *requestRun) finished() bool {
	select {
	case <-q.done:
		return true
	default:
		return false
	}
}

// lockStatementGap polls the server until stop closes and returns the
// longest stretch, after the quarantine's read_only statement was first
// seen, in which none was on the server (the old master takes new writes
// only then).
func lockStatementGap(t *testing.T, db *sql.DB, stop <-chan struct{}) (gap, first time.Duration, seen bool) {
	begin := time.Now()
	var lastSeen time.Time
	for {
		select {
		case <-stop:
			return gap, first, seen
		default:
		}
		if strings.Contains(cmProc(t, db), "SET PERSIST read_only = ON") {
			if !seen {
				first = time.Since(begin)
			}
			seen, lastSeen = true, time.Now()
		} else if seen {
			select {
			case <-stop:
				return gap, first, seen
			default:
			}
			if g := time.Since(lastSeen); g > gap {
				gap = g
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestQuarantineBehindQueueReissues (R228): a backup lock is held and a
// GRANT abandoned by its client is queued, so read_only OFF to ON waits
// behind them. The statement is bounded and ended by the agent (never
// abandoned), the agent sends it again at once, and when the queue clears
// the server is read-only without any retry by the panel. The old
// master is never without a lock statement queued for more than the
// re-issue gap.
func quarantineBehindQueue(t *testing.T, path string) {
	defer mysql.SetQuarantineWait(3 * time.Second)()
	r, cm := queuedQuarantineRig(t, path)
	if ro, sro := cmFlags(t, cm.admin); ro || sro {
		t.Fatalf("setup: flags %v/%v, want a writable master", ro, sro)
	}
	execAll(t, cm.admin, "CREATE DATABASE IF NOT EXISTS probe", "CREATE TABLE IF NOT EXISTS probe.t (v INT)")
	// The queue: an idle table write lock holder, which the S5 kills do not
	// end (the queued GRANT ahead is a writer the kills end, M8), behind the
	// backup lock.
	execAll(t, cm.admin, "CREATE TABLE IF NOT EXISTS probe.u (v INT)")
	letGo := make(chan time.Time)
	_, held := idleLockHolder(t, cm, "probe.u", letGo)
	b := cm.holdBackup(t)
	abandonedGrant(t, cm, time.Second)
	q := startQuarantine(r)
	stop := make(chan struct{})
	type gaps struct{ gap, first time.Duration }
	gapc := make(chan gaps, 1)
	go func() { g, f, _ := lockStatementGap(t, cm.admin, stop); gapc <- gaps{g, f} }()
	// Point 3a: on the self path too the lock statement is queued at once
	// (the marker, which would wait behind the backup lock for its own
	// 10 s, comes after the flags then): a new write from an application
	// blocks within about a second.
	time.Sleep(1500 * time.Millisecond)
	app := untaggedRootDB(t, cm.inst)
	pctx, pcancel := context.WithTimeout(context.Background(), time.Second)
	_, perr := app.ExecContext(pctx, "INSERT INTO probe.t VALUES (1)") // DML: the backup lock alone does not hold it
	pcancel()
	t.Logf("a new write 1.5 s after the request: %v", perr)
	if perr == nil {
		t.Error("a new write went through 1.5 s after the quarantine was asked for: the lock statement was not queued")
	}
	hold := 9 * time.Second // three bounds of 3 s
	time.Sleep(hold - 2500*time.Millisecond)
	if q.finished() {
		t.Fatalf("mysql.quarantine (%s) answered while the lock was still queued: %+v", path, q.resp)
	}
	procWhile := cmProc(t, cm.admin)
	if n := strings.Count(procWhile, "SET PERSIST"); n != 1 {
		t.Errorf("%d lock statements on the server while it waits, want exactly one (never two, never none): %s", n, procWhile)
	}
	if r.d.TryLockPromoteMu() {
		t.Error("promoteMu is free while the quarantine still waits: a guard round could run beside it")
	}
	b.release(t)
	close(letGo)
	<-held
	select {
	case <-q.done:
	case <-time.After(60 * time.Second):
		t.Fatalf("mysql.quarantine (%s) did not end after the queue went", path)
	}
	close(stop)
	g := <-gapc
	gap := g.gap
	t.Logf("mysql.quarantine (%s) behind a backup lock and a queued GRANT: ok=%v err=%+v after %v; flags %s; longest stretch without a lock statement: %v; first lock statement after %v",
		path, q.resp.OK, q.resp.Error, q.took.Round(time.Millisecond), cmFlagsStr(t, cm.admin), gap.Round(time.Millisecond), g.first.Round(time.Millisecond))
	if g.first > time.Second {
		t.Errorf("the first lock statement came after %v, want at once", g.first)
	}
	if !q.resp.OK {
		t.Fatalf("mysql.quarantine = %+v, want it to quarantine once the queue went, with no retry by the panel", q.resp)
	}
	if ro, sro := cmFlags(t, cm.admin); !ro || !sro {
		t.Errorf("flags %v/%v, want ON/ON", ro, sro)
	}
	if gap > 500*time.Millisecond {
		t.Errorf("no lock statement on the server for %v, want the re-issue gap of a few round trips", gap)
	}
	if !r.d.TryLockPromoteMu() {
		t.Error("promoteMu is still held after the request returned")
	}
}

func TestQuarantineBoundedBehindQueueSelf(t *testing.T) { quarantineBehindQueue(t, "self") }
func TestQuarantineBoundedBehindQueueRe(t *testing.T)   { quarantineBehindQueue(t, "re") }

// TestQuarantineLongWriterBlocksNewWritesThenLocks (R228, N1): a statement
// running 25 s (longer than any short bound) is on the old master when the
// quarantine starts, and an idle session holds a table write lock for 25 s.
// The statement is ended by the S5 kills (M8); the idle holder, which KILL
// QUERY does not end, holds the lock statement up. A write sent while the
// lock waits is held or refused, never accepted, and the quarantine ends
// read-only within the 100 s bound without a retry.
func TestQuarantineLongWriterBlocksNewWritesThenLocks(t *testing.T) {
	r, cm := queuedQuarantineRig(t, "self")
	execAll(t, cm.admin, "CREATE DATABASE qt", "CREATE TABLE qt.t (id INT PRIMARY KEY, v INT)", "INSERT INTO qt.t VALUES (1, 0)",
		"CREATE TABLE qt.u (v INT)")
	w, wid := cmPin(t, rootDBOne(t, cm))
	wdone := make(chan error, 1)
	go func() {
		_, err := w.ExecContext(context.Background(), "UPDATE qt.t SET v = SLEEP(25) WHERE id = 1")
		wdone <- err
	}()
	hid, hdone := idleLockHolder(t, cm, "qt.u", time.After(25*time.Second))
	time.Sleep(2 * time.Second)
	t.Logf("long writer %d running, idle lock holder %d; threads: %s", wid, hid, cmProc(t, cm.admin))
	q := startQuarantine(r)
	for i := 0; i < 50 && !strings.Contains(cmProc(t, cm.admin), "Waiting for global read lock"); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	// A new write while the lock waits.
	nw, nid := cmPin(t, rootDBOne(t, cm))
	nctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	_, nerr := nw.ExecContext(nctx, "INSERT INTO qt.t VALUES (2, 0)")
	cancel()
	t.Logf("a new INSERT while the lock waits: %v; threads: %s", nerr, cmProc(t, cm.admin))
	if nerr == nil {
		t.Error("a new write was accepted while the quarantine's lock statement waited")
	}
	var early int
	if err := cm.admin.QueryRow("SELECT COUNT(*) FROM qt.t WHERE id = 2").Scan(&early); err != nil || early != 0 {
		t.Errorf("the new write is visible while the lock waits: %d rows, %v", early, err)
	}
	// The INSERT is queued behind the pending lock. The server runs a
	// statement that began before the lock landed once the lock is gone, even
	// with read_only ON (measured: it lands), so the test ends it.
	execAll(t, cm.admin, fmt.Sprintf("KILL QUERY %d", nid))
	if q.finished() {
		t.Fatalf("the quarantine answered at once, the long writer did not hold it: %+v", q.resp)
	}
	select {
	case <-q.done:
	case <-time.After(100 * time.Second):
		t.Fatal("the quarantine did not end within the 100 s bound")
	}
	t.Logf("mysql.quarantine behind a 25 s statement: ok=%v err=%+v after %v; flags %s", q.resp.OK, q.resp.Error, q.took.Round(time.Millisecond), cmFlagsStr(t, cm.admin))
	if !q.resp.OK {
		t.Fatalf("mysql.quarantine = %+v, want it to end read-only", q.resp)
	}
	if q.took < 20*time.Second {
		t.Errorf("took %v: the lock cannot have waited for the 25 s idle holder", q.took)
	}
	if ro, sro := cmFlags(t, cm.admin); !ro || !sro {
		t.Errorf("flags %v/%v, want ON/ON", ro, sro)
	}
	if werr := <-wdone; mysqlErrNumber(werr) != 1317 {
		t.Errorf("the long writer = %s, want 1317: a writer ahead of the lock statement is killed (S5)", cmErrno(werr))
	}
	<-hdone
	time.Sleep(time.Second)
	var n int
	if err := cm.admin.QueryRow("SELECT COUNT(*) FROM qt.t WHERE id = 2").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("the INSERT sent while the lock waited landed (%d rows)", n)
	}
}

// TestQuarantineLeavesOneLockStatementWhenRequestEnds (N2): a blocker
// outlives the request context (an idle table lock holder, which the S5
// kills do not end). The quarantine returns its error, but one
// SET PERSIST read_only = ON stays queued on the server, so new writes stay
// blocked, and when the blocker ends the server is read-only without a new
// request. Repeated requests do not pile statements up.
func TestQuarantineLeavesOneLockStatementWhenRequestEnds(t *testing.T) {
	r, cm := queuedQuarantineRig(t, "re")
	execAll(t, cm.admin, "CREATE DATABASE qt", "CREATE TABLE qt.t (id INT PRIMARY KEY, v INT)", "INSERT INTO qt.t VALUES (1, 0)")
	execAll(t, cm.admin, "CREATE TABLE qt.u (v INT)")
	wstart := time.Now()
	wid, wdone := idleLockHolder(t, cm, "qt.u", time.After(40*time.Second))
	time.Sleep(2 * time.Second)
	t.Logf("blocker %d running; threads: %s", wid, cmProc(t, cm.admin))
	request := func() (proto.Response, time.Duration) {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		start := time.Now()
		resp := r.reg.Dispatch(ctx, proto.Request{ID: "1", Cmd: "mysql.quarantine", Params: mustJSON(t, verified(t, r.d.Host, quarantineParams))})
		return resp, time.Since(start)
	}
	// Point 3c: the left statement is queued before the request's own is
	// ended, so no stretch without a lock statement on the server; the
	// general log orders the two to the microsecond.
	execAll(t, cm.admin, "SET GLOBAL log_output = 'TABLE'", "TRUNCATE TABLE mysql.general_log", "SET GLOBAL general_log = 'ON'")
	stop := make(chan struct{})
	gapc := make(chan time.Duration, 1)
	go func() { g, _, _ := lockStatementGap(t, cm.admin, stop); gapc <- g }()
	resp, took := request()
	time.Sleep(3 * time.Second) // the handler ends its statement after the answer
	close(stop)
	gap := <-gapc
	t.Logf("mysql.quarantine with a request context of 6 s: ok=%v err=%+v after %v; longest stretch without a lock statement: %v; threads: %s",
		resp.OK, resp.Error, took.Round(time.Millisecond), gap, cmProc(t, cm.admin))
	if gap > 60*time.Millisecond {
		t.Errorf("no lock statement on the server for %v as the request ended, want the left one queued before the request's own was ended", gap)
	}
	execAll(t, cm.admin, "SET GLOBAL general_log = 'OFF'")
	type logged struct {
		at     string
		thread int64
		arg    string
	}
	var sends, kills []logged
	rows, err := cm.admin.Query(`SELECT DATE_FORMAT(event_time, '%Y-%m-%d %H:%i:%s.%f'), thread_id, CONVERT(argument USING utf8mb4)
		FROM mysql.general_log WHERE command_type = 'Query'
		AND (CONVERT(argument USING utf8mb4) = 'SET PERSIST read_only = ON' OR CONVERT(argument USING utf8mb4) LIKE 'KILL QUERY %')
		ORDER BY event_time`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var l logged
		if err := rows.Scan(&l.at, &l.thread, &l.arg); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(l.arg, "KILL") {
			kills = append(kills, l)
		} else {
			sends = append(sends, l)
		}
	}
	rows.Close()
	t.Logf("read_only statements %+v; kills %+v", sends, kills)
	if len(sends) >= 2 && len(kills) >= 1 {
		own, left := sends[0], sends[len(sends)-1]
		var killOwn *logged
		for i := range kills {
			if kills[i].arg == fmt.Sprintf("KILL QUERY %d", own.thread) {
				killOwn = &kills[i]
				break
			}
		}
		if killOwn == nil {
			t.Errorf("the request's own statement (connection %d) was not ended by KILL QUERY", own.thread)
		} else if left.at > killOwn.at {
			t.Errorf("the left statement was sent at %s, after the request's own was ended at %s", left.at, killOwn.at)
		}
	} else {
		t.Errorf("general log: %d read_only statements, %d kills; want the request's, the left one and a kill", len(sends), len(kills))
	}
	if resp.OK || resp.Error == nil {
		t.Fatalf("mysql.quarantine = %+v, want the failure of a request that ended", resp)
	}
	time.Sleep(500 * time.Millisecond)
	count := func() int { return strings.Count(cmProc(t, cm.admin), "SET PERSIST read_only = ON") }
	if n := count(); n != 1 {
		t.Errorf("%d read_only statements on the server after the request ended, want exactly one left queued: %s", n, cmProc(t, cm.admin))
	}
	nw, nid := cmPin(t, rootDBOne(t, cm))
	nctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	_, nerr := nw.ExecContext(nctx, "INSERT INTO qt.t VALUES (2, 0)")
	cancel()
	t.Logf("a new INSERT after the request ended: %v", nerr)
	if nerr == nil {
		t.Error("a new write was accepted after the request ended: the write freeze was released")
	}
	execAll(t, cm.admin, fmt.Sprintf("KILL QUERY %d", nid))
	// Another request that ends the same way adds nothing.
	request()
	time.Sleep(500 * time.Millisecond)
	if n := count(); n != 1 {
		t.Errorf("%d read_only statements after a second request, want still one: %s", n, cmProc(t, cm.admin))
	}
	<-wdone
	t.Logf("blocker ended after %v", time.Since(wstart).Round(time.Second))
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if ro, sro := cmFlags(t, cm.admin); ro && sro {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if ro, sro := cmFlags(t, cm.admin); !ro || !sro {
		t.Errorf("flags %v/%v after the blocker ended with no new request, want ON/ON", ro, sro)
	}
	t.Logf("after the blocker: flags %s; threads %s", cmFlagsStr(t, cm.admin), cmProc(t, cm.admin))
}

// TestOpenWritesEndsLeftLockStatement (point 3d): a quarantine lock
// statement left queued when its request ended would land after a later
// deliberate opening (unlock-master, setReadOnly{off}, set-role master) and
// lock the server again; OpenWrites ends it first, so the server stays
// open once the queue goes.
func TestOpenWritesEndsLeftLockStatement(t *testing.T) {
	r, cm := queuedQuarantineRig(t, "re")
	execAll(t, cm.admin, "CREATE DATABASE qd", "CREATE TABLE qd.t (id INT PRIMARY KEY, v INT)", "INSERT INTO qd.t VALUES (1, 0)")
	execAll(t, cm.admin, "CREATE TABLE qd.u (v INT)")
	_, wdone := idleLockHolder(t, cm, "qd.u", time.After(15*time.Second))
	time.Sleep(time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	resp := r.reg.Dispatch(ctx, proto.Request{ID: "1", Cmd: "mysql.quarantine", Params: mustJSON(t, verified(t, r.d.Host, quarantineParams))})
	cancel()
	time.Sleep(2 * time.Second)
	t.Logf("quarantine request ended: ok=%v; threads: %s", resp.OK, cmProc(t, cm.admin))
	if n := strings.Count(cmProc(t, cm.admin), "SET PERSIST read_only = ON"); n != 1 {
		t.Fatalf("%d read_only statements left queued, want one: %s", n, cmProc(t, cm.admin))
	}
	octx, ocancel := context.WithTimeout(context.Background(), time.Minute)
	defer ocancel()
	if err := mysql.CLIOpenWrites(octx, rootDB(t, cm.inst)); err != nil {
		t.Fatalf("OpenWrites: %v", err)
	}
	t.Logf("after OpenWrites: threads %s", cmProc(t, cm.admin))
	<-wdone
	time.Sleep(3 * time.Second)
	if ro, sro := cmFlags(t, cm.admin); ro || sro {
		t.Errorf("flags %v/%v after the queue went: the left lock statement landed after the opening", ro, sro)
	}
}

// TestOpenWritesEndsOnlyTheRecordedLeftStatement (M6, R231): OpenWrites
// ends the left-queued quarantine statement by its recorded connection id,
// not by the client-settable program_name. A root session that tags itself
// as the agent's and queues the same statement text is not ended.
func TestOpenWritesEndsOnlyTheRecordedLeftStatement(t *testing.T) {
	r, cm := queuedQuarantineRig(t, "re")
	execAll(t, cm.admin, "CREATE DATABASE qd", "CREATE TABLE qd.t (id INT PRIMARY KEY, v INT)", "INSERT INTO qd.t VALUES (1, 0)")
	execAll(t, cm.admin, "CREATE TABLE qd.u (v INT)")
	_, wdone := idleLockHolder(t, cm, "qd.u", time.After(12*time.Second))
	time.Sleep(time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	resp := r.reg.Dispatch(ctx, proto.Request{ID: "1", Cmd: "mysql.quarantine", Params: mustJSON(t, verified(t, r.d.Host, quarantineParams))})
	cancel()
	time.Sleep(2 * time.Second)
	// The decoy: tagged by its DSN like the agent's sessions, same text.
	decoy, did := cmPin(t, rootDB(t, cm.inst))
	ddone := make(chan error, 1)
	go func() {
		_, err := decoy.ExecContext(context.Background(), "SET PERSIST read_only = ON")
		ddone <- err
	}()
	time.Sleep(time.Second)
	t.Logf("quarantine request ended: ok=%v; decoy %d; threads: %s", resp.OK, did, cmProc(t, cm.admin))
	if n := strings.Count(cmProc(t, cm.admin), "SET PERSIST read_only = ON"); n != 2 {
		t.Fatalf("%d read_only statements queued, want the left one and the decoy: %s", n, cmProc(t, cm.admin))
	}
	octx, ocancel := context.WithTimeout(context.Background(), time.Minute)
	defer ocancel()
	if err := mysql.CLIOpenWrites(octx, rootDB(t, cm.inst)); err != nil {
		t.Fatalf("OpenWrites: %v", err)
	}
	proc := cmProc(t, cm.admin)
	t.Logf("after OpenWrites: threads %s", proc)
	if n := strings.Count(proc, "SET PERSIST read_only = ON"); n != 1 || !strings.Contains(proc, "["+strconv.FormatUint(did, 10)+" ") {
		t.Errorf("after OpenWrites %d read_only statements, want only the decoy %d: %s", n, did, proc)
	}
	<-wdone
	if err := <-ddone; err != nil {
		t.Errorf("the decoy's statement was ended: %v", err)
	}
}

// TestQuarantineRoundsInS5Order (M8): on both paths the quarantine's flag
// statements run in the S5 order: the statement first, and every 100 ms
// the writers ahead of it (holding or waiting for the global intention
// lock) are killed. A 25 s root UPDATE that holds the lock statement up is
// ended (1317) and the server is read-only within seconds, both flags ON.
func TestQuarantineRoundsInS5Order(t *testing.T) {
	for _, path := range []string{"self", "re"} {
		t.Run(path, func(t *testing.T) {
			r, cm := queuedQuarantineRig(t, path)
			execAll(t, cm.admin, "CREATE DATABASE qs", "CREATE TABLE qs.t (id INT PRIMARY KEY, v INT)", "INSERT INTO qs.t VALUES (1, 0)")
			w, wid := cmPin(t, rootDBOne(t, cm))
			wdone := make(chan error, 1)
			go func() {
				_, err := w.ExecContext(context.Background(), "UPDATE qs.t SET v = SLEEP(25) WHERE id = 1")
				wdone <- err
			}()
			time.Sleep(time.Second)
			q := startQuarantine(r)
			select {
			case <-q.done:
			case <-time.After(60 * time.Second):
				t.Fatal("the quarantine did not end")
			}
			werr := <-wdone
			t.Logf("%s: mysql.quarantine ok=%v err=%+v after %v; the writer %d: %s; flags %s", path, q.resp.OK, q.resp.Error,
				q.took.Round(time.Millisecond), wid, cmErrno(werr), cmFlagsStr(t, cm.admin))
			if !q.resp.OK {
				t.Fatalf("mysql.quarantine = %+v", q.resp)
			}
			if q.took > 10*time.Second {
				t.Errorf("took %v: the writer ahead of the lock statement was waited for, not killed (S5)", q.took)
			}
			if mysqlErrNumber(werr) != 1317 {
				t.Errorf("the writer = %s, want 1317", cmErrno(werr))
			}
			if ro, sro := cmFlags(t, cm.admin); !ro || !sro {
				t.Errorf("flags %v/%v, want ON/ON", ro, sro)
			}
		})
	}
}

// idleLockHolder is a root session (not the agent's) that takes LOCK TABLES
// table WRITE and stays idle (Sleep) holding it: a holder of the
// global intention lock that KILL QUERY does not end, so the quarantine's
// lock statement waits for it even with the S5 kills running (M8). The
// returned channel is closed once it has let go. It lets go when release
// delivers or is closed.
func idleLockHolder(t *testing.T, cm *cmRig, table string, release <-chan time.Time) (uint64, <-chan struct{}) {
	t.Helper()
	c, id := cmPin(t, rootDBOne(t, cm))
	if _, err := c.ExecContext(context.Background(), "LOCK TABLES "+table+" WRITE"); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-release
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := c.ExecContext(ctx, "UNLOCK TABLES"); err != nil {
			t.Logf("idle lock holder %d: UNLOCK TABLES: %v", id, err)
		}
	}()
	return id, done
}
