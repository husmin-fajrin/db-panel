package mysql_test

// Measurements U5 to U8 of the R-135 design on a real mysqld: the cost of
// finding the process behind a TCP login, CLONE and the server's uuid, a
// master whose data went back, and a data directory swapped under an open
// session. The results are in
// docs/superpowers/ledgers/2026-12-29-r135-measurements.md. One top-level
// test per process.

import (
	"context"
	"database/sql"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// r135Spread is the least, the median and the greatest of d.
func r135Spread(d []time.Duration) (least, median, most time.Duration) {
	s := slices.Clone(d)
	slices.Sort(s)
	return s[0], s[len(s)/2], s[len(s)-1]
}

// r135Lookup times, for one fresh TCP connection to inst, the steps from the
// socket table to the owning process, and checks that they end at want.
type r135Times struct{ table, anyProcess, mysqldOnly, everyHolder []time.Duration }

func (r *r135Times) measure(t *testing.T, inst *testmysql.Instance, want int) {
	t.Helper()
	c, err := r135Greeting("127.0.0.1:" + strconv.Itoa(inst.Port))
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()

	start := time.Now()
	inode, _, found := r135Inode(c.remote, c.local, r135Established)
	r.table = append(r.table, time.Since(start))
	if !found {
		t.Fatal("the connection is not in the socket table")
	}

	// Every process of /proc until the first that holds the socket.
	start = time.Now()
	owner := 0
	for _, pid := range r135Pids() {
		if r135Holds(pid, inode) {
			owner = pid
			break
		}
	}
	r.anyProcess = append(r.anyProcess, time.Since(start))

	// Only the processes named mysqld.
	start = time.Now()
	mysqld := 0
	for _, pid := range r135Pids() {
		if r135Comm(pid) == "mysqld" && r135Holds(pid, inode) {
			mysqld = pid
			break
		}
	}
	r.mysqldOnly = append(r.mysqldOnly, time.Since(start))

	// Every holder, without stopping at the first.
	start = time.Now()
	all := r135Holders(inode)
	r.everyHolder = append(r.everyHolder, time.Since(start))

	if owner != want || mysqld != want || !slices.Equal(all, []int{want}) {
		t.Errorf("owner %d, mysqld %d, all %v; want %d", owner, mysqld, all, want)
	}
}

func (r *r135Times) log(t *testing.T, what string) {
	t.Helper()
	for _, row := range []struct {
		step string
		d    []time.Duration
	}{
		{"read /proc/net/tcp{,6} to the inode", r.table},
		{"inode to pid, all processes until the first holder", r.anyProcess},
		{"inode to pid, processes named mysqld", r.mysqldOnly},
		{"inode to pid, all processes, no early stop", r.everyHolder},
	} {
		least, median, most := r135Spread(row.d)
		t.Logf("%s: %s: %d times, least %v, median %v, most %v", what, row.step, len(row.d), least, median, most)
		if most > time.Second {
			t.Errorf("%s: %s took %v, more than a second", what, row.step, most)
		}
	}
}

// r135Load is what a lookup has to walk on this machine now.
func r135Load(t *testing.T, mysqld int) {
	t.Helper()
	procs, fds := 0, 0
	for _, pid := range r135Pids() {
		procs++
		e, _ := os.ReadDir("/proc/" + strconv.Itoa(pid) + "/fd")
		fds += len(e)
	}
	own, _ := os.ReadDir("/proc/" + strconv.Itoa(mysqld) + "/fd")
	table, _ := os.ReadFile("/proc/net/tcp")
	t.Logf("machine: %d processes, %d open descriptors (%d in mysqld), %d lines in /proc/net/tcp",
		procs, fds, len(own), strings.Count(string(table), "\n"))
}

func TestR135Measure_U5(t *testing.T) {
	const clients, rounds = 1200, 15
	inst := testmysql.Start(t, testmysql.Options{ExtraArgs: []string{"max_connections=1500"}})
	r135Series(t, inst)
	root := rootDB(t, inst)
	amExec(t, root, "CREATE USER e3@'%' IDENTIFIED BY '"+amPassword+"'")
	mysqld := r135PeerPID(t, inst.Socket)

	r135Load(t, mysqld)
	var idle r135Times
	for range rounds {
		idle.measure(t, inst, mysqld)
	}
	idle.log(t, "without clients")

	pool := amOpenDial(t, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(inst.Port)), "e3")
	ctx := context.Background()
	var held []*sql.Conn
	defer func() {
		for _, c := range held {
			c.Close()
		}
		pool.Close()
	}()
	for range clients {
		c, err := pool.Conn(ctx)
		if err != nil {
			t.Fatalf("connection %d: %v", len(held)+1, err)
		}
		held = append(held, c)
	}
	n, err := strconv.Atoi(amString(t, root, "SELECT COUNT(*) FROM information_schema.processlist WHERE USER='e3'"))
	if err != nil || n != clients {
		t.Fatalf("open client connections = %d, %v; want %d", n, err, clients)
	}
	t.Logf("%d client connections open (each also a socket of this test process)", n)
	r135Load(t, mysqld)
	var loaded r135Times
	for range rounds {
		loaded.measure(t, inst, mysqld)
	}
	loaded.log(t, strconv.Itoa(clients)+" clients")
}

// r135Value is one @@global variable.
func r135Value(t *testing.T, db *sql.DB, name string) string {
	t.Helper()
	return strings.ReplaceAll(amString(t, db, "SELECT @@global."+name), "\n", "")
}

func r135AutoCnf(t *testing.T, inst *testmysql.Instance) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(inst.DataDir, "auto.cnf"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestR135Measure_U6(t *testing.T) {
	donor, d := amStart(t, cloneArgs...)
	recipient, c := amStart(t, cloneArgs...)
	series := r135Series(t, donor)
	host := testmysql.HostIP(t)
	const user = "dbpanel_klon_0000000a"
	am2Create(t, d, user, host, amPassword, "BACKUP_ADMIN")
	amExec(t, d, "CREATE DATABASE db", "CREATE TABLE db.t (id INT PRIMARY KEY)", "INSERT INTO db.t VALUES (1)")
	amExec(t, c, "CREATE DATABASE own", "CREATE TABLE own.t (id INT PRIMARY KEY)")

	dUUID, cUUID := r135Value(t, d, "server_uuid"), r135Value(t, c, "server_uuid")
	cnf, dSet, cSet := r135AutoCnf(t, recipient), r135Value(t, d, "gtid_executed"), r135Value(t, c, "gtid_executed")
	pid := r135PeerPID(t, recipient.Socket)
	if dSet != dUUID+":1-5" || cSet != cUUID+":1-2" {
		t.Errorf("before: donor %q, recipient %q; want 1-5 and 1-2 of their own", dSet, cSet)
	}
	t.Logf("before: donor uuid %s gtid_executed %q", dUUID, dSet)
	t.Logf("before: recipient uuid %s gtid_executed %q auto.cnf %q pid %d", cUUID, cSet, cnf, pid)

	res := snapshotResult(t, rootRig(recipient).run(t, "mysql.cloneFrom",
		proto.SnapshotParams{Host: host, Port: donor.Port, User: user, Password: amPassword, SSL: true, EstimateBytes: 1 << 20}))
	if res.Method != "clone" {
		t.Fatalf("method %s", res.Method)
	}
	if n := amString(t, c, "SELECT COUNT(*) FROM db.t"); n != "1" {
		t.Fatalf("data not cloned: %s rows", n)
	}
	gone := amString(t, c, "SELECT COUNT(*) FROM information_schema.schemata WHERE schema_name='own'") == "0"
	after, afterCnf := r135Value(t, c, "server_uuid"), r135AutoCnf(t, recipient)
	set, purged := r135Value(t, c, "gtid_executed"), r135Value(t, c, "gtid_purged")
	newPid := r135PeerPID(t, recipient.Socket)
	t.Logf("after CLONE (%s): recipient uuid %s gtid_executed %q gtid_purged %q auto.cnf %q pid %d; its own database gone=%v; cwd is datadir=%v",
		series, after, set, purged, afterCnf, newPid, gone, r135SameDir(t, newPid, recipient.DataDir))
	if after != cUUID || afterCnf != cnf {
		t.Errorf("uuid %s -> %s, auto.cnf %q -> %q; want the recipient to keep both", cUUID, after, cnf, afterCnf)
	}
	if after == dUUID {
		t.Error("the recipient took the donor's uuid")
	}
	if purged != dSet || !r135SameDir(t, newPid, recipient.DataDir) {
		t.Errorf("gtid_purged %q, donor's set %q; cwd is datadir=%v", purged, dSet, r135SameDir(t, newPid, recipient.DataDir))
	}
	if set != dSet || !gone || newPid == pid {
		t.Errorf("gtid_executed %q, donor's %q; own database gone=%v; pid %d -> %d", set, dSet, gone, pid, newPid)
	}
	amExec(t, c, "INSERT INTO db.t VALUES (2)")
	written := r135Value(t, c, "gtid_executed")
	t.Logf("after one write on the recipient: gtid_executed %q", written)
	if r135Highest(t, written, cUUID) != 1 || r135Highest(t, written, dUUID) != r135Highest(t, dSet, dUUID) {
		t.Errorf("gtid_executed %q: want %s:1 beside the donor's set %q", written, cUUID, dSet)
	}
}

// CLONE when the donor holds transactions of the recipient: the donor
// followed it for a while, and the recipient wrote once more afterwards, as
// an old master does that is rebuilt from the server promoted in its place.
func TestR135Measure_U6_DonorHasRecipients(t *testing.T) {
	donor, d := amStart(t, cloneArgs...)
	recipient, c := amStart(t, cloneArgs...)
	r135Series(t, donor)
	host := testmysql.HostIP(t)
	const user = "dbpanel_klon_0000000a"
	am2Create(t, d, user, host, amPassword, "BACKUP_ADMIN")
	amExec(t, c, "CREATE USER am_feed@'%' IDENTIFIED BY '"+amPassword+"'", "GRANT REPLICATION SLAVE ON *.* TO am_feed@'%'",
		"CREATE DATABASE db", "CREATE TABLE db.t (id INT PRIMARY KEY)")
	am2Point(t, d, recipient, r135Feed, "")
	am2Streaming(t, c, d)
	amExec(t, d, "STOP REPLICA", "RESET REPLICA ALL")
	// The recipient's sending thread outlives STOP REPLICA for a while, and
	// the agent refuses to clone over a server that is being read.
	for _, id := range am2Dumps(t, c, r135Feed) {
		amExec(t, c, "KILL "+id)
	}
	am2Until(t, "the donor's binlog dump session gone", 30*time.Second, func() (bool, string) {
		left := am2Dumps(t, c, r135Feed)
		return len(left) == 0, strings.Join(left, ",")
	})
	amExec(t, c, "INSERT INTO db.t VALUES (1)")

	dUUID, cUUID := r135Value(t, d, "server_uuid"), r135Value(t, c, "server_uuid")
	dSet, cSet := r135Value(t, d, "gtid_executed"), r135Value(t, c, "gtid_executed")
	t.Logf("before: donor %s gtid_executed %q; recipient %s gtid_executed %q", dUUID, dSet, cUUID, cSet)
	if r135Highest(t, dSet, dUUID) != 2 || r135Highest(t, dSet, cUUID) != 4 || r135Highest(t, cSet, cUUID) != 5 {
		t.Fatalf("setup: donor %q, recipient %q; want 2 of the donor's own, and 4 and 5 of the recipient's", dSet, cSet)
	}
	snapshotResult(t, rootRig(recipient).run(t, "mysql.cloneFrom",
		proto.SnapshotParams{Host: host, Port: donor.Port, User: user, Password: amPassword, SSL: true, EstimateBytes: 1 << 20}))
	set, uuid := r135Value(t, c, "gtid_executed"), r135Value(t, c, "server_uuid")
	t.Logf("after CLONE: recipient uuid %s gtid_executed %q, highest of its own uuid %d", uuid, set, r135Highest(t, set, cUUID))
	if uuid != cUUID || set != dSet || r135Highest(t, set, cUUID) != 4 {
		t.Errorf("after CLONE: uuid %s, gtid_executed %q; want its own uuid and the donor's set, its own up to 4", uuid, set)
	}
	amExec(t, c, "INSERT INTO db.t VALUES (2)")
	written := r135Value(t, c, "gtid_executed")
	t.Logf("after one write on the recipient: gtid_executed %q, highest of its own uuid %d", written, r135Highest(t, written, cUUID))
	if got := r135Highest(t, written, cUUID); got != 5 {
		t.Errorf("the next transaction of the recipient's uuid is %d, want 5 (the number the lost write had)", got)
	}
}

// r135Highest is the highest transaction number of uuid in the GTID set, 0
// when the set has none.
func r135Highest(t *testing.T, set, uuid string) int {
	t.Helper()
	most := 0
	for _, part := range strings.Split(set, ",") {
		fields := strings.Split(strings.TrimSpace(part), ":")
		if fields[0] != uuid {
			continue
		}
		for _, interval := range fields[1:] {
			_, last, ok := strings.Cut(interval, "-")
			if !ok {
				last = interval
			}
			n, err := strconv.Atoi(last)
			if err != nil {
				t.Fatalf("GTID set %q: %v", set, err)
			}
			most = max(most, n)
		}
	}
	return most
}

// r135Restore is a master with a cold copy of its data directory, a replica
// that has gone past that copy, and the master's GTID numbers on the way.
type r135Restore struct {
	mInst, rInst *testmysql.Instance
	m, r         *sql.DB
	backup       string
	uuid         string
	atCopy       int // highest own number in the copy
	ahead        int // highest own number before the restore
}

const r135Feed = "am_feed"

func r135NewRestore(t *testing.T) *r135Restore {
	t.Helper()
	s := &r135Restore{}
	s.mInst, s.m = amStart(t)
	s.rInst, s.r = amStart(t)
	r135Series(t, s.mInst)
	amExec(t, s.m,
		"CREATE USER am_feed@'%' IDENTIFIED BY '"+amPassword+"'", "GRANT REPLICATION SLAVE ON *.* TO am_feed@'%'",
		"CREATE DATABASE db", "CREATE TABLE db.t (id INT PRIMARY KEY, v VARCHAR(16))", "INSERT INTO db.t VALUES (1,'base')")
	am2Point(t, s.r, s.mInst, r135Feed, "")
	am2Streaming(t, s.m, s.r)
	s.uuid = r135Value(t, s.m, "server_uuid")

	s.mInst.Stop(t)
	s.backup = filepath.Join(s.mInst.Dir, "cold-copy")
	if out, err := exec.Command("cp", "-a", s.mInst.DataDir, s.backup).CombinedOutput(); err != nil {
		t.Fatalf("cp: %v %s", err, out)
	}
	s.mInst.Restart(t)
	s.atCopy = r135Highest(t, r135Value(t, s.m, "gtid_executed"), s.uuid)

	r135Insert(t, s.m, 11, 5, "lost")
	am2Streaming(t, s.m, s.r)
	set := r135Value(t, s.m, "gtid_executed")
	s.ahead = r135Highest(t, set, s.uuid)
	t.Logf("master uuid %s: own highest in the copy %d; before the restore %d (gtid_executed %q)", s.uuid, s.atCopy, s.ahead, set)
	return s
}

// r135Insert writes n rows from id on, one transaction each.
func r135Insert(t *testing.T, db *sql.DB, id, n int, v string) {
	t.Helper()
	for k := range n {
		amExec(t, db, "INSERT INTO db.t VALUES ("+strconv.Itoa(id+k)+",'"+v+"')")
	}
}

// restore stops the master, puts the cold copy in place of its data
// directory (without auto.cnf when newUUID) and starts it.
func (s *r135Restore) restore(t *testing.T, newUUID bool) {
	t.Helper()
	s.mInst.Stop(t)
	if err := os.RemoveAll(s.mInst.DataDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(s.backup, s.mInst.DataDir); err != nil {
		t.Fatal(err)
	}
	if newUUID {
		if err := os.Remove(filepath.Join(s.mInst.DataDir, "auto.cnf")); err != nil {
			t.Fatal(err)
		}
	}
	s.mInst.Restart(t)
	set := r135Value(t, s.m, "gtid_executed")
	t.Logf("after the restore: uuid %s, gtid_executed %q, highest of the first uuid %d",
		r135Value(t, s.m, "server_uuid"), set, r135Highest(t, set, s.uuid))
	if got := r135Highest(t, set, s.uuid); got != s.atCopy || got >= s.ahead {
		t.Errorf("own highest after the restore = %d, want the copy's %d, lower than %d", got, s.atCopy, s.ahead)
	}
}

func r135Rows(t *testing.T, db *sql.DB) string {
	t.Helper()
	return strings.Join(amStrings(t, db, "SELECT CONCAT(id,':',v) FROM db.t ORDER BY id"), " ")
}

// observe gives the replica until it stops with an error, at most 8 s, and
// logs what it says beside both servers' rows. An error while it is still
// Connecting (the master being down) does not end the wait.
func (s *r135Restore) observe(t *testing.T, what string) map[string]string {
	t.Helper()
	var st map[string]string
	for deadline := time.Now().Add(8 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		st = amReplStatus(t, s.r)
		if st["Replica_IO_Running"] == "No" || st["Replica_SQL_Running"] == "No" || time.Now().After(deadline) {
			break
		}
	}
	set := r135Value(t, s.m, "gtid_executed")
	t.Logf("%s: replica IO=%s errno=%s %q SQL=%s errno=%s %q", what, st["Replica_IO_Running"], st["Last_IO_Errno"],
		st["Last_IO_Error"], st["Replica_SQL_Running"], st["Last_SQL_Errno"], st["Last_SQL_Error"])
	t.Logf("%s: master gtid_executed %q; replica gtid_executed %q", what, set, r135Value(t, s.r, "gtid_executed"))
	t.Logf("%s: master rows  [%s]", what, r135Rows(t, s.m))
	t.Logf("%s: replica rows [%s]", what, r135Rows(t, s.r))
	return st
}

// r135Silent asserts that both threads run with no error.
func r135Silent(t *testing.T, st map[string]string) {
	t.Helper()
	if st["Replica_IO_Running"] != "Yes" || st["Replica_SQL_Running"] != "Yes" || st["Last_IO_Errno"] != "0" || st["Last_SQL_Errno"] != "0" {
		t.Errorf("IO=%s errno %s, SQL=%s errno %s; want both running without an error",
			st["Replica_IO_Running"], st["Last_IO_Errno"], st["Replica_SQL_Running"], st["Last_SQL_Errno"])
	}
}

// r135Refused asserts IO errno 1236 with the SQL thread still running.
func r135Refused(t *testing.T, st map[string]string) {
	t.Helper()
	if st["Last_IO_Errno"] != "13114" || !strings.Contains(st["Last_IO_Error"], "1236") || st["Replica_IO_Running"] != "No" {
		t.Errorf("IO=%s errno %s %q; want stopped with 13114 carrying 1236", st["Replica_IO_Running"], st["Last_IO_Errno"], st["Last_IO_Error"])
	}
	if st["Replica_SQL_Running"] != "Yes" || st["Last_SQL_Errno"] != "0" {
		t.Errorf("SQL=%s errno %s; want still running", st["Replica_SQL_Running"], st["Last_SQL_Errno"])
	}
}

// r135SameSet reports whether two GTID sets hold the same transactions.
func r135SameSet(t *testing.T, db *sql.DB, a, b string) bool {
	t.Helper()
	return amString(t, db, "SELECT GTID_SUBSET(?, ?) AND GTID_SUBSET(?, ?)", a, b, b, a) == "1"
}

// state asserts what both servers hold: their gtid_executed and their rows.
func (s *r135Restore) state(t *testing.T, masterSet, replicaSet, masterRows, replicaRows string) {
	t.Helper()
	for _, side := range []struct {
		name      string
		db        *sql.DB
		set, rows string
	}{{"master", s.m, masterSet, masterRows}, {"replica", s.r, replicaSet, replicaRows}} {
		if got := r135Value(t, side.db, "gtid_executed"); !r135SameSet(t, side.db, got, side.set) {
			t.Errorf("%s gtid_executed = %q, want %q", side.name, got, side.set)
		}
		r135Expect(t, side.name+" rows", r135Rows(t, side.db), side.rows)
	}
}

// own is the set of the first uuid's transactions 1 to n.
func (s *r135Restore) own(n int) string { return s.uuid + ":1-" + strconv.Itoa(n) }

func r135Expect(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s = [%s], want [%s]", what, got, want)
	}
}

const (
	r135Lost = "1:base 11:lost 12:lost 13:lost 14:lost 15:lost"
	r135Past = r135Lost + " 26:new 27:new 28:new"
)

func r135New(n int) string {
	s := "1:base"
	for k := range n {
		s += " " + strconv.Itoa(21+k) + ":new"
	}
	return s
}

// U7: the replica keeps running while the master is restored, so it
// reconnects before the master has written anything; then the master writes
// past the replica and the replication is started again.
func TestR135Measure_U7_ReconnectWhileBehind(t *testing.T) {
	s := r135NewRestore(t)
	s.restore(t, false)
	r135Refused(t, s.observe(t, "reconnect while the master is behind"))
	s.state(t, s.own(5), s.own(10), "1:base", r135Lost)

	r135Insert(t, s.m, 21, 8, "new")
	r135Refused(t, s.observe(t, "master wrote past, replica not restarted"))
	s.state(t, s.own(13), s.own(10), r135New(8), r135Lost)
	amExec(t, s.r, "STOP REPLICA", "START REPLICA")
	r135Silent(t, s.observe(t, "replication started again after the master wrote past"))
	// Equal sets, different rows.
	s.state(t, s.own(13), s.own(13), r135New(8), r135Past)
}

// The replica is stopped during the restore and connects only after the
// master has written n transactions.
func r135AfterWrites(t *testing.T, n int, newUUID bool) (*r135Restore, map[string]string) {
	t.Helper()
	s := r135NewRestore(t)
	amExec(t, s.r, "STOP REPLICA")
	s.restore(t, newUUID)
	r135Insert(t, s.m, 21, n, "new")
	set := r135Value(t, s.m, "gtid_executed")
	t.Logf("after %d new writes: master gtid_executed %q, highest of the first uuid %d", n, set, r135Highest(t, set, s.uuid))
	amExec(t, s.r, "START REPLICA")
	return s, s.observe(t, "replica connects after "+strconv.Itoa(n)+" new writes")
}

// The master has written less than it lost.
func TestR135Measure_U7_StillBehind(t *testing.T) {
	s, st := r135AfterWrites(t, 2, false)
	r135Refused(t, st)
	s.state(t, s.own(7), s.own(10), r135New(2), r135Lost)
}

// The master has written exactly as many transactions as it lost: both
// sets are equal and all but the first row differ.
func TestR135Measure_U7_Level(t *testing.T) {
	s, st := r135AfterWrites(t, 5, false)
	r135Silent(t, st)
	s.state(t, s.own(10), s.own(10), r135New(5), r135Lost)
}

// The master has written past the replica's position; later a transaction
// touches a row the replica skipped.
func TestR135Measure_U7_Past(t *testing.T) {
	s, st := r135AfterWrites(t, 8, false)
	r135Silent(t, st)
	s.state(t, s.own(13), s.own(13), r135New(8), r135Past)

	amExec(t, s.m, "UPDATE db.t SET v='changed' WHERE id=21")
	st = s.observe(t, "master updates a row whose transaction the replica skipped")
	if st["Last_SQL_Errno"] != "1032" || st["Replica_SQL_Running"] != "No" {
		t.Errorf("SQL=%s errno %s %q; want stopped with 1032", st["Replica_SQL_Running"], st["Last_SQL_Errno"], st["Last_SQL_Error"])
	}
	s.state(t, s.own(14), s.own(13), strings.Replace(r135New(8), "21:new", "21:changed", 1), r135Past)
}

// S5: the restore also loses auto.cnf, so the master has a new uuid.
func r135NewUUID(t *testing.T, s *r135Restore) string {
	t.Helper()
	uuid := r135Value(t, s.m, "server_uuid")
	if uuid == s.uuid {
		t.Fatalf("the master kept uuid %s", uuid)
	}
	return uuid
}

const r135Both = r135Lost + " 21:new 22:new 23:new 24:new 25:new 26:new 27:new 28:new"

// newUUIDState asserts the end of both new-uuid cases: the master holds the
// first uuid only up to the copy, the replica still has all of it, so the
// sets differ by what was lost.
func (s *r135Restore) newUUIDState(t *testing.T, uuid string) {
	t.Helper()
	s.state(t, s.own(5)+","+uuid+":1-8", s.own(10)+","+uuid+":1-8", r135New(8), r135Both)
	m, r := r135Value(t, s.m, "gtid_executed"), r135Value(t, s.r, "gtid_executed")
	onlyReplica := amString(t, s.r, "SELECT GTID_SUBTRACT(?, ?)", r, m)
	onlyMaster := amString(t, s.r, "SELECT GTID_SUBTRACT(?, ?)", m, r)
	t.Logf("GTIDs only on the replica %q, only on the master %q", onlyReplica, onlyMaster)
	if onlyReplica != s.uuid+":6-10" || onlyMaster != "" {
		t.Errorf("only on the replica %q, only on the master %q; want %s:6-10 and nothing", onlyReplica, onlyMaster, s.uuid)
	}
}

// The replica keeps running during the restore.
func TestR135Measure_U7_NewUUIDAtOnce(t *testing.T) {
	s := r135NewRestore(t)
	s.restore(t, true)
	uuid := r135NewUUID(t, s)
	r135Silent(t, s.observe(t, "new uuid, reconnect before any write"))
	s.state(t, s.own(5), s.own(10), "1:base", r135Lost)
	r135Insert(t, s.m, 21, 8, "new")
	r135Silent(t, s.observe(t, "new uuid, after 8 writes"))
	s.newUUIDState(t, uuid)
}

// The replica connects only after the master with the new uuid has written.
func TestR135Measure_U7_NewUUIDAfterWrites(t *testing.T) {
	s, st := r135AfterWrites(t, 8, true)
	uuid := r135NewUUID(t, s)
	r135Silent(t, st)
	s.newUUIDState(t, uuid)
}

// U8: the service's MySQL is stopped and another data directory is started
// on the same socket and port while a client holds sessions open.
func TestR135Measure_U8(t *testing.T) {
	a := testmysql.Start(t, testmysql.Options{})
	b := testmysql.Start(t, testmysql.Options{})
	r135Series(t, a)
	for _, inst := range []*testmysql.Instance{a, b} {
		amExec(t, rootDB(t, inst), "CREATE USER e3@'%' IDENTIFIED BY '"+amPassword+"'")
	}
	uuidA, uuidB := r135Value(t, rootDB(t, a), "server_uuid"), r135Value(t, rootDB(t, b), "server_uuid")
	b.Stop(t)

	addr, socket := net.JoinHostPort("127.0.0.1", strconv.Itoa(a.Port)), a.Socket
	open := map[string]func() *sql.DB{
		"tcp": func() *sql.DB { return amOpenDial(t, "tcp", addr, "e3") },
		"unix": func() *sql.DB {
			cfg := gomysql.NewConfig()
			cfg.User, cfg.Passwd, cfg.Net, cfg.Addr = "e3", amPassword, "unix", socket
			c, err := gomysql.NewConnector(cfg)
			if err != nil {
				t.Fatal(err)
			}
			db := sql.OpenDB(c)
			t.Cleanup(func() { db.Close() })
			return db
		},
	}
	ctx := context.Background()
	const q = "SELECT @@global.server_uuid"
	sessions, pools := map[string]*sql.Conn{}, map[string]*sql.DB{}
	for net, f := range open {
		c, err := f().Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		pool := f()
		pool.SetMaxOpenConns(1)
		for _, row := range []*sql.Row{c.QueryRowContext(ctx, q), pool.QueryRowContext(ctx, q)} {
			var got string
			if err := row.Scan(&got); err != nil || got != uuidA {
				t.Fatalf("%s before the swap: %q %v, want %s", net, got, err, uuidA)
			}
		}
		sessions[net], pools[net] = c, pool
	}
	pidA := r135PeerPID(t, socket)

	a.Stop(t)
	for net, c := range sessions {
		var got string
		err := c.QueryRowContext(ctx, q).Scan(&got)
		t.Logf("%s session, MySQL A stopped: %q %v", net, got, err)
		if err == nil {
			t.Errorf("%s session answered with A stopped: %s", net, got)
		}
	}

	// B, another data directory, on A's socket and port.
	cnf, err := os.ReadFile(b.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	with := strings.NewReplacer("socket="+b.Socket+"\n", "socket="+socket+"\n",
		"port="+strconv.Itoa(b.Port)+"\n", "port="+strconv.Itoa(a.Port)+"\n").Replace(string(cnf))
	if err := os.WriteFile(b.ConfigFile, []byte(with), 0o644); err != nil {
		t.Fatal(err)
	}
	b.Socket, b.Port = socket, a.Port
	b.Restart(t)

	pid := r135PeerPID(t, socket)
	for net, c := range sessions {
		var got string
		err := c.QueryRowContext(ctx, q).Scan(&got)
		t.Logf("%s session opened on A, B now listening: %q %v", net, got, err)
		if err == nil {
			t.Errorf("%s: the old session answered: %s", net, got)
		}
		// A pool that held an idle session of A, never used since.
		var pooled string
		err = pools[net].QueryRowContext(ctx, q).Scan(&pooled)
		t.Logf("%s pool with an idle session of A, B now listening: %q (A=%s B=%s) %v", net, pooled, uuidA, uuidB, err)
		if err != nil || pooled != uuidB {
			t.Errorf("%s pool: %q %v, want B's uuid without an error", net, pooled, err)
		}
		var fresh, datadir string
		if err := open[net]().QueryRowContext(ctx, "SELECT @@global.server_uuid, @@datadir").Scan(&fresh, &datadir); err != nil {
			t.Fatalf("%s new login: %v", net, err)
		}
		t.Logf("%s new login: uuid %s datadir %s", net, fresh, datadir)
		if fresh != uuidB || datadir != b.DataDir+"/" {
			t.Errorf("%s new login: %s %s, want B", net, fresh, datadir)
		}
	}
	t.Logf("pid %d -> %d; new listener's cwd is A's datadir=%v, B's datadir=%v", pidA, pid,
		r135SameDir(t, pid, a.DataDir), r135SameDir(t, pid, b.DataDir))
	if pid == pidA || r135SameDir(t, pid, a.DataDir) || !r135SameDir(t, pid, b.DataDir) {
		t.Error("the new listener's cwd does not tell B from A")
	}
}
