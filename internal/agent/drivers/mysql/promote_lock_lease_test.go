package mysql_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// lockForPromote's preflight and lease (spec 6.3, 6.7, 6.10 S4; Task 14),
// each against a real mysqld with a candidate that follows it.

// Texts of spec section 9: P415 and P416 (its prefix and P416a to P416c).
const (
	wantP416Head = "master ini tidak dikunci dan tetap bisa ditulis; promote dibatalkan: "
	wantP416a    = "tanda klaim promote di MySQL server ini dipegang sambungan id %s (%s), padahal belum ada promote yang berjalan. " +
		"Biasanya itu bukan sambungan dbpanel; bisa juga agent kandidat dari promote lama yang macet. " +
		"Putuskan sambungan itu (KILL %s; sebagai root MySQL di server ini), lalu tekan Promote lagi. " +
		`Bila sambungan itu terus muncul lagi, lihat README "Memperbaiki baris merah"`
	wantP416b = "persisted_globals_load di MySQL server ini OFF, jadi kunci baca-saja tidak bertahan bila MySQL menyala ulang. " +
		"Nyalakan lagi (hapus persisted_globals_load=OFF dari konfigurasi MySQL lalu restart MySQL), lalu tekan Promote lagi"
	wantP416c = "tanda kunci promote di MySQL server ini tidak bisa ditulis (%v)%s. Perbaiki sebabnya, lalu tekan Promote lagi"
	wantP415  = "kunci sewa promote tidak bisa diambil di MySQL server ini (%s); master ini tidak dikunci dan tetap bisa ditulis, promote dibatalkan. Tekan Promote lagi"
)

// leaseMaster is newLockedMaster with mysqld options for the master.
func leaseMaster(t *testing.T, masterArgs ...string) *lockedMaster {
	t.Helper()
	master := testmysql.Start(t, testmysql.Options{ExtraArgs: masterArgs})
	cand := testmysql.Start(t, testmysql.Options{})
	replUser(t, master)
	candReplUser(t, cand)
	dir := pinDir(t, "master", "")
	m := &lockedMaster{master: master, cand: cand, r: newPinRig(t, master.Host(), dir), dir: dir,
		cred: proto.PeerCred{Host: "127.0.0.1", Port: cand.Port, User: "dbpanel_repl", Password: replPassword}}
	follow(t, master, cand)
	withDB(t, master, func(db *sql.DB) { waitBinlogDump(t, db) })
	return m
}

func (m *lockedMaster) lockResp() proto.Response {
	return m.r.dispatch("mysql.lockForPromote", proto.LockForPromoteParams{Candidate: m.cred, TimeoutSec: 600})
}

// leaseCount is the dbp-sewa-* user level locks held on db's server.
func leaseCount(t *testing.T, db *sql.DB) int {
	t.Helper()
	return count(t, db, "SELECT COUNT(*) FROM performance_schema.metadata_locks WHERE OBJECT_TYPE = 'USER LEVEL LOCK' AND OBJECT_NAME LIKE 'dbp-sewa-%'")
}

// markerCount is the dbp- privilege rows on db's server.
func markerCount(t *testing.T, db *sql.DB) int {
	t.Helper()
	return count(t, db, "SELECT COUNT(*) FROM mysql.db WHERE Db LIKE 'dbp-%'")
}

// accountOf is user@host (without the port) of connection id, as the agent
// names a holder.
func accountOf(t *testing.T, db *sql.DB, id uint64) string {
	t.Helper()
	var user, host string
	if err := db.QueryRow("SELECT USER, HOST FROM information_schema.PROCESSLIST WHERE ID = ?", id).Scan(&user, &host); err != nil {
		t.Fatal(err)
	}
	if i := strings.LastIndexByte(host, ':'); i > 0 {
		if _, err := strconv.Atoi(host[i+1:]); err == nil {
			host = host[:i]
		}
	}
	return user + "@" + host
}

// wantNothingLocked fails unless a refusal before the lock left everything
// as it was: no lock file, no lease, no marker, M writable.
func wantNothingLocked(t *testing.T, m *lockedMaster, mdb *sql.DB, markers int) {
	t.Helper()
	if got := pinFile(t, m.dir, mysql.LockFile); got != "" {
		t.Errorf("lock file = %q, want none", got)
	}
	if n := leaseCount(t, mdb); n != 0 {
		t.Errorf("%d lease locks held, want none", n)
	}
	if n := markerCount(t, mdb); n != markers {
		t.Errorf("marker rows = %d, want %d (unchanged)", n, markers)
	}
	if sro, ro := readOnly(t, mdb); sro || ro {
		t.Errorf("read-only after the refusal: super_read_only=%v read_only=%v, want writable", sro, ro)
	}
}

// wantRefusal fails unless resp is bad_params with exactly message.
func wantRefusal(t *testing.T, what string, resp proto.Response, message string) {
	t.Helper()
	if resp.OK || resp.Error == nil || resp.Error.Code != proto.CodeBadParams {
		t.Fatalf("%s = %+v, want bad_params", what, resp)
	}
	if resp.Error.Message != message {
		t.Errorf("%s message =\n%q\nwant\n%q", what, resp.Error.Message, message)
	}
}

// wantLockTaken is the exit of a refusal: the lock is taken now.
func wantLockTaken(t *testing.T, what string, m *lockedMaster, mdb *sql.DB) {
	t.Helper()
	res := decode[proto.LockForPromoteResult](t, m.lockResp())
	if res.ServerUUID == "" {
		t.Errorf("%s: lock = %+v", what, res)
	}
	if sro, ro := readOnly(t, mdb); !sro || !ro {
		t.Errorf("%s: after the lock super_read_only=%v read_only=%v, want both ON", what, sro, ro)
	}
}

// TestLockForPromotePreflightClaimHeldP416a: a session holds the claim name
// before any promote ran: P416a with its id and account, nothing locked,
// and the exit it names (KILL the session) works.
func TestLockForPromotePreflightClaimHeldP416a(t *testing.T) {
	m := leaseMaster(t)
	mdb := rootDB(t, m.master)
	cm := &cmRig{inst: m.master, admin: mdb}
	holder, id := cmPin(t, rootDBOne(t, cm))
	var got int
	if err := holder.QueryRowContext(context.Background(), "SELECT GET_LOCK('dbpanel_promote_claim', 0)").Scan(&got); err != nil || got != 1 {
		t.Fatalf("GET_LOCK = %d, %v", got, err)
	}
	markers := markerCount(t, mdb)
	ids := strconv.FormatUint(id, 10)
	want := wantP416Head + fmt.Sprintf(wantP416a, ids, accountOf(t, mdb, id), ids)
	wantRefusal(t, "lock with the claim held", m.lockResp(), want)
	wantNothingLocked(t, m, mdb, markers)

	// The exit: KILL the session, then Promote again.
	execAll(t, mdb, "KILL "+ids)
	deadline := time.Now().Add(10 * time.Second)
	for cmAlive(mdb, id) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	wantLockTaken(t, "after KILL", m, mdb)
}

// TestLockForPromotePreflightPersistedOffP416b: persisted_globals_load OFF
// refuses before anything is locked.
func TestLockForPromotePreflightPersistedOffP416b(t *testing.T) {
	m := leaseMaster(t, "--persisted-globals-load=OFF")
	mdb := rootDB(t, m.master)
	var load int
	if err := mdb.QueryRow("SELECT @@global.persisted_globals_load").Scan(&load); err != nil || load != 0 {
		t.Fatalf("persisted_globals_load = %d, %v; the rig wants OFF", load, err)
	}
	markers := markerCount(t, mdb)
	wantRefusal(t, "lock with persisted_globals_load OFF", m.lockResp(), wantP416Head+wantP416b)
	wantNothingLocked(t, m, mdb, markers)
}

// leftoverU writes a -u marker on db's server with no lock file: what an
// opened master with a failed nobody leaves.
func leftoverUMarker(t *testing.T, m *lockedMaster, mdb *sql.DB) {
	t.Helper()
	var boot int64
	withDB(t, m.master, func(db *sql.DB) {
		c, err := db.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if boot, err = mysql.ReadBootEpoch(context.Background(), c); err != nil {
			t.Fatal(err)
		}
	})
	// The leftover is granted by hand, as an opened master whose dbp-nobody
	// failed would have left it (the agent writes the same form), armed
	// first as the agent arms it (ruling R284 invariant A).
	pins, _ := mysql.LoadPins(m.dir)
	if err := pins.ArmEntry(mysql.ArmedEntry{Nonce: "0a1b2c3d4e5f6071", UUID: strings.Repeat("ab", 16), At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	name := mysql.LockMarkerNameU(strings.Repeat("ab", 16), "0a1b2c3d4e5f6071", boot)
	ctx := context.Background()
	conn, err := mdb.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var host string
	if err := mdb.QueryRow("SELECT host FROM mysql.user WHERE user = 'dbpanel_repl' ORDER BY host LIMIT 1").Scan(&host); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"SET SESSION sql_log_bin = 0", "GRANT SELECT ON `" + name + "`.* TO dbpanel_repl@'" + host + "'"} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	mk, err := ownMarker(t, mdb)
	if err != nil || mk.Kind != mysql.MarkerLock || !mk.Lease {
		t.Fatalf("leftover marker = %+v, %v; want a -u lock marker", mk, err)
	}
}

// TestLockForPromotePreflightLeftoverUReplaced: a -u marker with no lock
// file is replaced with dbp-nobody before the new marker; the lock is taken.
func TestLockForPromotePreflightLeftoverUReplaced(t *testing.T) {
	m := leaseMaster(t)
	mdb := rootDB(t, m.master)
	leftoverUMarker(t, m, mdb)
	var names []string
	t.Cleanup(mysql.SetMarkPromote(func(ctx context.Context, db *sql.DB, name string) error {
		names = append(names, name)
		return m.r.d.RealMarkPromote(ctx, db, name)
	}))
	wantLockTaken(t, "lock over a leftover -u marker", m, mdb)
	if len(names) < 2 || names[0] != mysql.NobodyMarker || len(names[1]) != 64 || !strings.HasSuffix(names[1], "-u") {
		t.Errorf("marker writes = %q; want dbp-nobody first, then the 64-character -u lock marker", names)
	}
	l, ok, err := m.r.d.Pins().ReadLock()
	if err != nil || !ok {
		t.Fatalf("ReadLock = %v, %v", ok, err)
	}
	mk, err := ownMarker(t, mdb)
	if err != nil || mk.Kind != mysql.MarkerLock || !mk.Lease || mk.Nonce != l.Nonce {
		t.Errorf("marker after the lock = %+v, %v; want the lock's own -u marker", mk, err)
	}
	if n := markerCount(t, mdb); n != 1 {
		t.Errorf("marker rows = %d, want 1", n)
	}
}

// TestLockForPromotePreflightLeftoverReplaceFailsP416c: dbp-nobody cannot
// be written over the leftover: P416c with the cause, and with the holder of
// the backup lock when one is visible then. Nothing is locked.
func TestLockForPromotePreflightLeftoverReplaceFailsP416c(t *testing.T) {
	for _, withBackup := range []bool{false, true} {
		t.Run(fmt.Sprintf("backup lock seen=%v", withBackup), func(t *testing.T) {
			m := leaseMaster(t)
			mdb := rootDB(t, m.master)
			cm := &cmRig{inst: m.master, admin: mdb}
			leftoverUMarker(t, m, mdb)
			markers := markerCount(t, mdb)
			var b *cmBackup
			cause := errors.New("tanda tidak bisa diganti dalam test")
			restore := mysql.SetMarkPromote(func(ctx context.Context, db *sql.DB, name string) error {
				if withBackup && b == nil {
					// The backup lock appears after the preflight's own
					// check, as the write is tried.
					b = cm.holdBackup(t)
				}
				return cause
			})
			resp := m.lockResp()
			restore()
			suffix := ""
			if withBackup {
				suffix = fmt.Sprintf("; kunci backup dipegang sambungan id %d (%s)", b.id, accountOf(t, mdb, b.id))
			}
			wantRefusal(t, "lock over a leftover that cannot be replaced", resp, wantP416Head+fmt.Sprintf(wantP416c, cause, suffix))
			if got := pinFile(t, m.dir, mysql.LockFile); got != "" {
				t.Errorf("lock file = %q, want none", got)
			}
			if n := leaseCount(t, mdb); n != 0 {
				t.Errorf("%d lease locks held", n)
			}
			if n := markerCount(t, mdb); n != markers {
				t.Errorf("marker rows = %d, want %d", n, markers)
			}
			if sro, ro := readOnly(t, mdb); sro || ro {
				t.Errorf("read-only after the refusal: %v %v", sro, ro)
			}
			if b != nil {
				b.release(t)
			}
			// The exit: fix the cause (the writer works again), Promote again.
			wantLockTaken(t, "after the fix", m, mdb)
		})
	}
}

// TestLockForPromotePreflightLeaseTakenP415: another session holds the
// lease's name: P415 before anything is written; the exit (Promote again,
// the name free) works.
func TestLockForPromotePreflightLeaseTakenP415(t *testing.T) {
	m := leaseMaster(t)
	mdb := rootDB(t, m.master)
	const nonce = "00000000000000aa"
	n := 0
	t.Cleanup(mysql.SetNewLockNonce(func() (string, error) {
		n++
		if n == 1 {
			return nonce, nil
		}
		return "00000000000000bb", nil
	}))
	cm := &cmRig{inst: m.master, admin: mdb}
	other, _ := cmPin(t, rootDBOne(t, cm))
	var got int
	if err := other.QueryRowContext(context.Background(), "SELECT GET_LOCK('dbp-sewa-"+nonce+"', 0)").Scan(&got); err != nil || got != 1 {
		t.Fatalf("GET_LOCK = %d, %v", got, err)
	}
	markers := markerCount(t, mdb)
	// The held name is the other session's one lock: the lease count
	// excludes nothing, so it is 1 here and must stay 1.
	cause := "kunci sewa dbp-sewa-" + nonce + " sudah dipegang sambungan lain"
	wantRefusal(t, "lock with the lease name held", m.lockResp(), fmt.Sprintf(wantP415, cause))
	if got := pinFile(t, m.dir, mysql.LockFile); got != "" {
		t.Errorf("lock file = %q, want none", got)
	}
	if c := leaseCount(t, mdb); c != 1 {
		t.Errorf("%d lease locks, want only the other session's", c)
	}
	if c := markerCount(t, mdb); c != markers {
		t.Errorf("marker rows = %d, want %d", c, markers)
	}
	if sro, ro := readOnly(t, mdb); sro || ro {
		t.Errorf("read-only after P415: %v %v", sro, ro)
	}
	wantLockTaken(t, "Promote again", m, mdb)
}

// generalLog reads the statements mysqld logged since it was switched on:
// (thread id, text), in order.
type loggedStmt struct {
	id   uint64
	text string
}

var generalLogLine = regexp.MustCompile(`^\S+\s+(\d+)\s+(Query|Execute|Prepare)\s+(.*)$`)

func readGeneralLog(t *testing.T, path string) []loggedStmt {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []loggedStmt
	for _, line := range strings.Split(string(b), "\n") {
		if g := generalLogLine.FindStringSubmatch(line); g != nil && g[2] != "Prepare" {
			id, _ := strconv.ParseUint(g[1], 10, 64)
			out = append(out, loggedStmt{id: id, text: g[3]})
		}
	}
	return out
}

func firstLogged(log []loggedStmt, from int, match func(string) bool) int {
	for i := from; i < len(log); i++ {
		if match(log[i].text) {
			return i
		}
	}
	return -1
}

// TestLeaseBeforeMarkerAndLockWrites: the statement order of the lock: the
// claim check, persisted_globals_load, the lease's GET_LOCK, the marker
// GRANT, then (the lock file, with the lease's connection id and MySQL's
// start time, written between them) LockWrites.
func TestLeaseBeforeMarkerAndLockWrites(t *testing.T) {
	m := leaseMaster(t)
	mdb := rootDB(t, m.master)
	logPath := filepath.Join(m.master.Dir, "general-test.log")
	execAll(t, mdb, "SET GLOBAL general_log_file = '"+logPath+"'", "SET GLOBAL general_log = ON")
	var atFirstLockStatement struct {
		l   mysql.PromoteLock
		ok  bool
		err error
	}
	t.Cleanup(mysql.SetFlagExec(func(e mysql.Execer) mysql.Execer {
		if atFirstLockStatement.l.Nonce == "" {
			atFirstLockStatement.l, atFirstLockStatement.ok, atFirstLockStatement.err = m.r.d.Pins().ReadLock()
		}
		return e
	}))
	res := decode[proto.LockForPromoteResult](t, m.lockResp())
	execAll(t, mdb, "SET GLOBAL general_log = OFF")
	if res.ServerUUID == "" {
		t.Fatalf("lock = %+v", res)
	}
	log := readGeneralLog(t, logPath)
	claim := firstLogged(log, 0, func(s string) bool {
		return strings.Contains(s, "IS_FREE_LOCK") && strings.Contains(s, "dbpanel_promote_claim")
	})
	persisted := firstLogged(log, 0, func(s string) bool { return strings.Contains(s, "persisted_globals_load") })
	lease := firstLogged(log, 0, func(s string) bool { return strings.Contains(s, "GET_LOCK") && strings.Contains(s, "dbp-sewa-") })
	grant := firstLogged(log, 0, func(s string) bool { return strings.HasPrefix(s, "GRANT ") && strings.Contains(s, "dbp-") })
	lockw := firstLogged(log, 0, func(s string) bool { return strings.Contains(s, "SET PERSIST super_read_only = ON") })
	order := []int{claim, persisted, lease, grant, lockw}
	for i, at := range order {
		if at < 0 || (i > 0 && at <= order[i-1]) {
			t.Fatalf("statement order = claim %d, persisted_globals_load %d, lease GET_LOCK %d, marker GRANT %d, LockWrites %d; want strictly increasing", claim, persisted, lease, grant, lockw)
		}
	}
	// The lock file, as it stood when the first lock statement left.
	l := atFirstLockStatement.l
	if atFirstLockStatement.err != nil || !atFirstLockStatement.ok {
		t.Fatalf("lock file at LockWrites = %+v, %v, %v; want it written before the lock statement", l, atFirstLockStatement.ok, atFirstLockStatement.err)
	}
	if l.LeaseConn != log[lease].id || l.LeaseConn == 0 {
		t.Errorf("LeaseConn = %d, the lease's session is %d", l.LeaseConn, log[lease].id)
	}
	// The lock file carries ClaimRule 1 when the lock statement leaves, and the
	// marker granted before it is the -u form.
	if l.ClaimRule != 1 {
		t.Errorf("ClaimRule = %d at LockWrites, want 1", l.ClaimRule)
	}
	if !strings.Contains(log[grant].text, "-u`") {
		t.Errorf("marker GRANT = %q, want the -u form", log[grant].text)
	}
	var boot int64
	withDB(t, m.master, func(db *sql.DB) {
		c, err := db.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		boot, _ = mysql.ReadBootEpoch(context.Background(), c)
	})
	if d := time.Unix(boot, 0).Sub(l.LeaseStart); l.LeaseStart.IsZero() || d > 5*time.Second || d < -5*time.Second {
		t.Errorf("LeaseStart = %v, MySQL started at %v", l.LeaseStart, time.Unix(boot, 0))
	}
	if !strings.Contains(log[lease].text, "dbp-sewa-"+l.Nonce) {
		t.Errorf("lease statement %q is not for the lock's nonce %s", log[lease].text, l.Nonce)
	}
	var holder sql.NullInt64
	if err := mdb.QueryRow("SELECT IS_USED_LOCK(?)", "dbp-sewa-"+l.Nonce).Scan(&holder); err != nil || !holder.Valid || uint64(holder.Int64) != l.LeaseConn {
		t.Errorf("IS_USED_LOCK(lease) = %v, %v; want the lock's LeaseConn %d", holder, err, l.LeaseConn)
	}
}

// TestLockFailureClosesLeaseLast (m6): LockWrites fails with both flags
// still OFF: the lock file is removed and the marker is back to dbp-nobody
// while the lease is still held, and only then is the lease released. M is
// writable.
func TestLockFailureClosesLeaseLast(t *testing.T) {
	m := leaseMaster(t)
	mdb := rootDB(t, m.master)
	var atRepair struct {
		leases   int
		lockFile string
		seen     bool
	}
	t.Cleanup(mysql.SetMarkPromote(func(ctx context.Context, db *sql.DB, name string) error {
		if name == mysql.NobodyMarker {
			atRepair.seen = true
			atRepair.leases = leaseCount(t, mdb)
			atRepair.lockFile = pinFile(t, m.dir, mysql.LockFile)
		}
		return m.r.d.RealMarkPromote(ctx, db, name)
	}))
	t.Cleanup(mysql.SetFlagExec(func(e mysql.Execer) mysql.Execer {
		return failExec{Execer: e, fail: "SET PERSIST super_read_only = ON", err: &gomysql.MySQLError{Number: 1205, Message: "Lock wait timeout exceeded"}}
	}))
	resp := m.lockResp()
	if resp.OK || resp.Error == nil || resp.Error.Code == proto.CodeBadParams || !strings.Contains(resp.Error.Message, "Lock wait timeout exceeded") {
		t.Fatalf("lock with a failing LockWrites = %+v", resp)
	}
	if !atRepair.seen {
		t.Fatal("the marker was never returned to dbp-nobody")
	}
	if atRepair.leases != 1 {
		t.Errorf("leases held when the marker was returned = %d, want 1 (the lease goes last)", atRepair.leases)
	}
	if atRepair.lockFile != "" {
		t.Errorf("lock file when the marker was returned = %q, want none", atRepair.lockFile)
	}
	if n := leaseCount(t, mdb); n != 0 {
		t.Errorf("%d leases held after the failure, want none", n)
	}
	if got := pinFile(t, m.dir, mysql.LockFile); got != "" {
		t.Errorf("lock file = %q, want none", got)
	}
	if mk, err := ownMarker(t, mdb); err != nil || mk.Kind != mysql.MarkerNobody {
		t.Errorf("marker = %+v, %v; want dbp-nobody", mk, err)
	}
	if sro, ro := readOnly(t, mdb); sro || ro {
		t.Errorf("read-only after the failure: %v %v, want writable", sro, ro)
	}
}

// TestLockFailureNobodyFailsKeepsLeaseUntilNobody (Task 14 carry, m6 with the
// -u marker): LockWrites fails with both flags OFF, the lock file is removed,
// but dbp-nobody cannot be written back over the -u marker: the lease stays
// held (kept for nobody) instead of being closed, a round of the leftover-marker
// guard writes nobody once it can, and only then is the lease released.
func TestLockFailureNobodyFailsKeepsLeaseUntilNobody(t *testing.T) {
	m := leaseMaster(t)
	mdb := rootDB(t, m.master)
	var failNobody atomic.Bool
	failNobody.Store(true)
	t.Cleanup(mysql.SetMarkPromote(func(ctx context.Context, db *sql.DB, name string) error {
		if name == mysql.NobodyMarker && failNobody.Load() {
			return errors.New("kunci backup dipegang dalam test")
		}
		return m.r.d.RealMarkPromote(ctx, db, name)
	}))
	t.Cleanup(mysql.SetFlagExec(func(e mysql.Execer) mysql.Execer {
		return failExec{Execer: e, fail: "SET PERSIST super_read_only = ON", err: &gomysql.MySQLError{Number: 1205, Message: "Lock wait timeout exceeded"}}
	}))
	resp := m.lockResp()
	if resp.OK || resp.Error == nil || !strings.Contains(resp.Error.Message, "Lock wait timeout exceeded") {
		t.Fatalf("lock with a failing LockWrites = %+v", resp)
	}
	if got := pinFile(t, m.dir, mysql.LockFile); got != "" {
		t.Errorf("lock file = %q, want none", got)
	}
	if mk, err := ownMarker(t, mdb); err != nil || mk.Kind != mysql.MarkerLock || !mk.Lease {
		t.Errorf("marker = %+v, %v; want the -u marker still (nobody failed)", mk, err)
	}
	if n := leaseCount(t, mdb); n != 1 {
		t.Fatalf("%d leases held after nobody failed, want the one lease kept", n)
	}
	if n, ok := m.r.d.LeaseKeptForNobody(); !ok || n == "" {
		t.Errorf("lease kept for nobody = %q, %v; want it kept", n, ok)
	}
	// Nobody can be written now: the leftover-marker guard writes it, then
	// releases the lease.
	failNobody.Store(false)
	t.Cleanup(mysql.SetFlagExec(func(e mysql.Execer) mysql.Execer { return e }))
	deadline := time.Now().Add(2 * time.Minute)
	for tick := time.Now().Add(time.Minute); time.Now().Before(deadline); tick = tick.Add(time.Minute) {
		if err := m.r.d.GuardTick(context.Background(), tick); err != nil {
			t.Logf("GuardTick: %v", err)
		}
		if leaseCount(t, mdb) == 0 {
			break
		}
		time.Sleep(time.Second)
	}
	if n := leaseCount(t, mdb); n != 0 {
		t.Errorf("%d leases held after nobody was written, want none", n)
	}
	if mk, err := ownMarker(t, mdb); err != nil || mk.Kind != mysql.MarkerNobody {
		t.Errorf("marker = %+v, %v; want dbp-nobody", mk, err)
	}
}

// TestLockWritesUMarkerAndClaimRule: the lock this version takes is under the
// lease and the claim rule: the -u marker (64 characters), a lock file with
// ClaimRule 1, the lease's connection id and start time, not Claimed; the
// lease guard changes nothing while no claim is held and the lease stays held.
func TestLockWritesUMarkerAndClaimRule(t *testing.T) {
	m := leaseMaster(t)
	mdb := rootDB(t, m.master)
	wantLockTaken(t, "lock", m, mdb)
	raw := pinFile(t, m.dir, mysql.LockFile)
	var keys map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &keys); err != nil {
		t.Fatal(err)
	}
	if v := string(keys["claim_rule"]); v != "1" {
		t.Errorf("claim_rule = %q in the lock file, want 1: %s", v, raw)
	}
	for _, k := range []string{"lease_conn", "lease_start", "nonce", "boot"} {
		if _, ok := keys[k]; !ok {
			t.Errorf("lock file has no %q: %s", k, raw)
		}
	}
	if _, ok := keys["claimed"]; ok {
		t.Errorf("a new lock is already Claimed: %s", raw)
	}
	var n, length int
	if err := mdb.QueryRow("SELECT COUNT(*), IFNULL(MAX(CHAR_LENGTH(Db)), 0) FROM mysql.db WHERE Db LIKE 'dbp-%'").Scan(&n, &length); err != nil || n != 1 || length != 64 {
		t.Errorf("marker rows = %d, length %d, %v; want one of 64 characters", n, length, err)
	}
	if mk, err := ownMarker(t, mdb); err != nil || mk.Kind != mysql.MarkerLock || !mk.Lease {
		t.Errorf("marker = %+v, %v; want a -u lock marker", mk, err)
	}
	if claimed, _ := m.r.d.LockClaimed(); claimed == nil || *claimed {
		t.Errorf("LockClaimed = %v, want false (ClaimRule 1, not claimed)", claimed)
	}
	// With no claim held a lease guard round changes nothing.
	before := pinFile(t, m.dir, mysql.LockFile)
	if err := m.r.d.LeaseTick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if after := pinFile(t, m.dir, mysql.LockFile); after != before {
		t.Errorf("a lease guard round changed the lock file:\n%s\n%s", before, after)
	}
	if c := leaseCount(t, mdb); c != 1 {
		t.Errorf("leases held = %d, want the one lease", c)
	}
}

// TestLockForPromoteBackupLockP416cNoLock (S4, spec 6.7): a backup lock is
// held before the promote: P416c names the holder, no marker GRANT is sent,
// no lease, no lock file, M writable, and no marker lands once the backup
// lock goes. The exit (release it, Promote again) works.
func TestLockForPromoteBackupLockP416cNoLock(t *testing.T) {
	m := leaseMaster(t)
	mdb := rootDB(t, m.master)
	cm := &cmRig{inst: m.master, admin: mdb}
	b := cm.holdBackup(t)
	markers := markerCount(t, mdb)
	grants := 0
	t.Cleanup(mysql.SetMarkPromote(func(ctx context.Context, db *sql.DB, name string) error {
		grants++
		return m.r.d.RealMarkPromote(ctx, db, name)
	}))
	resp := m.lockResp()
	suffix := fmt.Sprintf("; kunci backup dipegang sambungan id %d (%s)", b.id, accountOf(t, mdb, b.id))
	wantRefusal(t, "lock with a backup lock held", resp, wantP416Head+fmt.Sprintf(wantP416c, "kunci backup MySQL sedang dipegang", suffix))
	if strings.Contains(resp.Error.Message, "lama") {
		t.Errorf("P416c holds the word \"lama\": %q", resp.Error.Message)
	}
	if grants != 0 {
		t.Errorf("%d marker writes were sent, want none", grants)
	}
	wantNothingLocked(t, m, mdb, markers)
	b.release(t)
	time.Sleep(3 * time.Second)
	wantNothingLocked(t, m, mdb, markers)
	wantLockTaken(t, "after the backup lock went", m, mdb)
}

// TestLockLeaseStartUnreadableClosesLease (review I1): the lease was taken
// and the start time on its session cannot be read: P415, and the lease
// session is closed before the refusal, so no lease stays held; nothing
// else changed and M is writable. The exit (Promote again) works.
func TestLockLeaseStartUnreadableClosesLease(t *testing.T) {
	m := leaseMaster(t)
	mdb := rootDB(t, m.master)
	markers := markerCount(t, mdb)
	restore := mysql.SetReadLeaseStart(func(context.Context, *sql.Conn) (time.Time, error) {
		return time.Time{}, errors.New("Uptime tidak terbaca dalam test")
	})
	resp := m.lockResp()
	restore()
	wantRefusal(t, "lock with an unreadable start time", resp, fmt.Sprintf(wantP415, "Uptime tidak terbaca dalam test"))
	wantNothingLocked(t, m, mdb, markers)
	wantLockTaken(t, "Promote again", m, mdb)
}
