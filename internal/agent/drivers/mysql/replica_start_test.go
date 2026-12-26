package mysql_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// replicaRow is SHOW REPLICA STATUS as column name to value; nil when no
// channel is configured.
func replicaRow(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()
	rows, err := db.Query("SHOW REPLICA STATUS")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	if !rows.Next() {
		return nil
	}
	vals := make([]sql.NullString, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for i, c := range cols {
		out[c] = vals[i].String
	}
	return out
}

// persistedSkip is what performance_schema.persisted_variables holds for
// skip_replica_start and its old name skip_slave_start, as "name=value".
func persistedSkip(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT VARIABLE_NAME, VARIABLE_VALUE FROM performance_schema.persisted_variables
		WHERE VARIABLE_NAME IN ('skip_replica_start', 'skip_slave_start') ORDER BY VARIABLE_NAME`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n, v string
		if err := rows.Scan(&n, &v); err != nil {
			t.Fatal(err)
		}
		out = append(out, n+"="+v)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// threads is the replica's IO and SQL thread states.
func threads(t *testing.T, db *sql.DB) (io, sqlRunning, source string) {
	t.Helper()
	r := replicaRow(t, db)
	if r == nil {
		return "", "", ""
	}
	return r["Replica_IO_Running"], r["Replica_SQL_Running"], r["Source_Host"]
}

// runningBySelf waits up to 30 seconds for the replica's SQL thread to
// run with its IO thread Yes or Connecting.
func runningBySelf(t *testing.T, db *sql.DB) bool {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); ; {
		io, s, _ := threads(t, db)
		if s == "Yes" && (io == "Yes" || io == "Connecting") {
			return true
		}
		if time.Now().After(end) {
			return false
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// accountDB is a connection to inst over its socket as user (no password).
func accountDB(t *testing.T, inst *testmysql.Instance, user string) *sql.DB {
	t.Helper()
	db, err := sql.Open("mysql", mysql.DSN(proto.ConnectParams{User: user}, inst.Socket))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

// scalar is the one value q returns, "NULL" for NULL.
func scalar(t *testing.T, db *sql.DB, q string) string {
	t.Helper()
	var v sql.NullString
	if err := db.QueryRow(q).Scan(&v); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	if !v.Valid {
		return "NULL"
	}
	return v.String
}

// setMycnf adds (on) or removes the line in inst's my.cnf.
func setMycnf(t *testing.T, inst *testmysql.Instance, line string, on bool) {
	t.Helper()
	b, err := os.ReadFile(inst.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := slices.DeleteFunc(strings.Split(strings.TrimRight(string(b), "\n"), "\n"), func(l string) bool { return l == line })
	if on {
		lines = append(lines, line)
	}
	if err := os.WriteFile(inst.ConfigFile, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

const persistSkipStmt = "SET PERSIST_ONLY skip_replica_start = ON"

// TestReplicaStartOffRealMysqld (D0c Step 3) measures, on the real
// mysqld, what the guard against a promote candidate replicating by
// itself rests on: SET PERSIST_ONLY skip_replica_start (as root, under
// the agent's required privileges and without each of two of them,
// under read_only and super_read_only), the GRANT that P190's tail names
// on a locked replica, a restart with the value stored and after RESET
// PERSIST, the found state (an opened replica whose channel stays), and
// persisted_globals_load=OFF. Every result is logged. (a2) is why the
// privilege report no longer lets SUPER stand in for
// SYSTEM_VARIABLES_ADMIN (superCovers): SET PERSIST_ONLY is refused
// there (3630) though SET PERSIST passes.
func TestReplicaStartOffRealMysqld(t *testing.T) {
	ctx := context.Background()
	master := testmysql.Start(t, testmysql.Options{})
	replica := testmysql.Start(t, testmysql.Options{})
	if err := testmysql.CreateReplUser(ctx, master.Host(),
		testmysql.ReplUserParams{User: "dbpanel_cek", FromHost: "%", Password: replPassword}); err != nil {
		t.Fatal(err)
	}
	outer := t
	mdb, rdb := rootDB(t, master), rootDB(t, replica)
	execAll(t, mdb, "CREATE DATABASE toko", "CREATE TABLE toko.t (id INT PRIMARY KEY)")
	follow(t, master, replica)
	synced(t, master, replica)
	version := scalar(t, rdb, "SELECT @@version")

	// Accounts made on the master, so that they replicate.
	static, dynamic := mysql.AgentGrants(version)
	without := func(list []string, drop string) []string {
		return slices.DeleteFunc(slices.Clone(list), func(s string) bool { return s == drop })
	}
	accounts := map[string][2][]string{
		"d0c_a1":  {static, dynamic},
		"d0c_a2":  {append(slices.Clone(static), "SUPER"), without(dynamic, "SYSTEM_VARIABLES_ADMIN")},
		"d0c_a3":  {static, without(dynamic, "PERSIST_RO_VARIABLES_ADMIN")},
		"d0c_a3b": {static, without(dynamic, "PERSIST_RO_VARIABLES_ADMIN")},
	}
	for _, name := range []string{"d0c_a1", "d0c_a2", "d0c_a3", "d0c_a3b"} {
		g := accounts[name]
		execAll(t, mdb, "CREATE USER '"+name+"'@'localhost'",
			"GRANT "+strings.Join(g[0], ", ")+" ON *.* TO '"+name+"'@'localhost' WITH GRANT OPTION",
			"GRANT "+strings.Join(g[1], ", ")+" ON *.* TO '"+name+"'@'localhost' WITH GRANT OPTION")
	}
	synced(t, master, replica)
	showGrants := func(name string) string {
		rows, err := rdb.Query("SHOW GRANTS FOR '" + name + "'@'localhost'")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var g string
			if err := rows.Scan(&g); err != nil {
				t.Fatal(err)
			}
			out = append(out, g)
		}
		return strings.Join(out, "\n    ")
	}
	reset := func() {
		t.Helper()
		execAll(t, rdb, "RESET PERSIST IF EXISTS skip_replica_start")
	}

	t.Run("a", func(t *testing.T) {
		t.Logf("(a) @@version = %s; @@global.persisted_globals_load = %s", version,
			scalar(t, rdb, "SELECT @@global.persisted_globals_load"))
		before := scalar(t, rdb, "SELECT @@global.skip_replica_start")
		_, err := rdb.Exec(persistSkipStmt)
		t.Logf("(a) root: %s -> err %v", persistSkipStmt, err)
		if err != nil {
			t.Errorf("(a) refused for root: %v", err)
		}
		p := persistedSkip(t, rdb)
		after := scalar(t, rdb, "SELECT @@global.skip_replica_start")
		io, s, src := threads(t, rdb)
		t.Logf("(a) persisted_variables: %q; @@global.skip_replica_start before %s, after %s; IO %s, SQL %s, Source_Host %s",
			p, before, after, io, s, src)
		// Both names are stored (8.0.46); the guard reads either.
		if !slices.Equal(p, []string{"skip_replica_start=ON", "skip_slave_start=ON"}) || before != after || s != "Yes" {
			t.Errorf("(a) unexpected: persisted %q, running value %s -> %s, SQL %s", p, before, after, s)
		}
		reset()
	})

	try := func(t *testing.T, what, user string) error {
		t.Helper()
		reset()
		_, err := accountDB(t, replica, user).Exec(persistSkipStmt)
		t.Logf("%s %s: %s -> err %v; persisted now %q", what, user, persistSkipStmt, err, persistedSkip(t, rdb))
		return err
	}
	t.Run("a1", func(t *testing.T) {
		t.Logf("(a1) required list for %s: static %q, dynamic %q", version, static, dynamic)
		t.Logf("(a1) SHOW GRANTS d0c_a1:\n    %s", showGrants("d0c_a1"))
		if err := try(t, "(a1)", "d0c_a1"); err != nil {
			t.Errorf("(a1) refused with the agent's required list: %v", err)
		}
	})
	t.Run("a2", func(t *testing.T) {
		t.Logf("(a2) SHOW GRANTS d0c_a2:\n    %s", showGrants("d0c_a2"))
		// SUPER does not stand in for SYSTEM_VARIABLES_ADMIN here (R128):
		// the reason the privilege report no longer counts it (superCovers).
		err := try(t, "(a2)", "d0c_a2")
		var me *gomysql.MySQLError
		if !errors.As(err, &me) || me.Number != 3630 {
			t.Errorf("(a2) want error 3630 with SUPER in place of SYSTEM_VARIABLES_ADMIN, got %v", err)
		}
		// SET PERSIST of a dynamic variable (what the promote's opening
		// sends) passes under the same account.
		_, err = accountDB(t, replica, "d0c_a2").Exec("SET PERSIST read_only = ON")
		t.Logf("(a2) d0c_a2: SET PERSIST read_only = ON -> err %v", err)
		if err != nil {
			t.Errorf("(a2) SET PERSIST read_only = ON refused: %v", err)
		}
	})
	t.Run("a3", func(t *testing.T) {
		t.Logf("(a3) SHOW GRANTS d0c_a3:\n    %s", showGrants("d0c_a3"))
		err := try(t, "(a3)", "d0c_a3")
		if err == nil || !strings.Contains(err.Error(), "Access denied") {
			t.Errorf("(a3) want an Access denied refusal, got %v", err)
		}
	})
	t.Run("a4", func(t *testing.T) {
		execAll(t, rdb, "SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
		t.Logf("(a4) read_only %s, super_read_only %s", scalar(t, rdb, "SELECT @@global.read_only"),
			scalar(t, rdb, "SELECT @@global.super_read_only"))
		reset()
		_, err := rdb.Exec(persistSkipStmt)
		t.Logf("(a4) root: %s -> err %v; persisted %q", persistSkipStmt, err, persistedSkip(t, rdb))
		if err != nil {
			t.Errorf("(a4) refused for root under both flags: %v", err)
		}
		if err := try(t, "(a4)", "d0c_a1"); err != nil {
			t.Errorf("(a4) refused for the required-list account under both flags: %v", err)
		}
		reset()
	})
	t.Run("a5", func(t *testing.T) {
		io, s, _ := threads(t, rdb)
		g0 := gtidExecuted(t, rdb)
		t.Logf("(a5) before: read_only %s, super_read_only %s, IO %s, SQL %s, gtid_executed %q",
			scalar(t, rdb, "SELECT @@global.read_only"), scalar(t, rdb, "SELECT @@global.super_read_only"), io, s, g0)
		_, err := rdb.Exec("GRANT PERSIST_RO_VARIABLES_ADMIN ON *.* TO 'd0c_a3'@'localhost'")
		g1 := gtidExecuted(t, rdb)
		t.Logf("(a5) plain GRANT PERSIST_RO_VARIABLES_ADMIN ON *.* TO 'd0c_a3'@'localhost' as root under both flags -> err %v; "+
			"gtid_executed after %q (changed %v)", err, g1, g0 != g1)

		// The four statements of P190's tail, in one root session, for an
		// account still without the privilege.
		c, err := rdb.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		g2 := gtidExecuted(t, rdb)
		for _, q := range []string{"SET SESSION sql_log_bin = 0", "SET GLOBAL super_read_only = OFF",
			"GRANT PERSIST_RO_VARIABLES_ADMIN ON *.* TO 'd0c_a3b'@'localhost'", "SET GLOBAL super_read_only = ON"} {
			_, err := c.ExecContext(ctx, q)
			t.Logf("(a5) session: %s -> err %v", q, err)
			if err != nil {
				t.Errorf("(a5) %s refused: %v", q, err)
			}
		}
		c.Close()
		g3 := gtidExecuted(t, rdb)
		io, s, _ = threads(t, rdb)
		ro, sro := scalar(t, rdb, "SELECT @@global.read_only"), scalar(t, rdb, "SELECT @@global.super_read_only")
		t.Logf("(a5) after the four: gtid_executed %q (before %q, same %v); read_only %s, super_read_only %s; IO %s, SQL %s",
			g3, g2, g2 == g3, ro, sro, io, s)
		if g2 != g3 || ro != "1" || sro != "1" || s != "Yes" {
			t.Errorf("(a5) gtid changed %v, flags %s/%s, SQL %s", g2 != g3, ro, sro, s)
		}
		t.Logf("(a5) SHOW GRANTS d0c_a3b:\n    %s", showGrants("d0c_a3b"))
		if err := try(t, "(a5)", "d0c_a3b"); err != nil {
			t.Errorf("(a5) still refused after the GRANT: %v", err)
		}
		reset()
	})
	t.Run("b", func(t *testing.T) {
		execAll(t, rdb, persistSkipStmt)
		replica.Restart(t)
		rdb = rootDB(outer, replica)
		time.Sleep(3 * time.Second)
		io, s, src := threads(t, rdb)
		v := scalar(t, rdb, "SELECT @@global.skip_replica_start")
		t.Logf("(b) after restart: @@global.skip_replica_start %s; IO %s, SQL %s, Source_Host %q; persisted %q", v, io, s, src,
			persistedSkip(t, rdb))
		if v != "1" || io != "No" || s != "No" || src == "" {
			t.Errorf("(b) skip %s, IO %s, SQL %s, Source_Host %q", v, io, s, src)
		}
		_, err := rdb.Exec("START REPLICA")
		ok := runningBySelf(t, rdb)
		io, s, _ = threads(t, rdb)
		t.Logf("(b) explicit START REPLICA -> err %v; IO %s, SQL %s", err, io, s)
		if err != nil || !ok {
			t.Errorf("(b) explicit START REPLICA did not run replication: %v", err)
		}
	})
	t.Run("c", func(t *testing.T) {
		_, err := rdb.Exec("RESET PERSIST IF EXISTS skip_replica_start")
		p := persistedSkip(t, rdb)
		t.Logf("(c) RESET PERSIST IF EXISTS skip_replica_start -> err %v; persisted now %q", err, p)
		if err != nil || len(p) != 0 {
			t.Errorf("(c) err %v, left %q", err, p)
		}
		replica.Restart(t)
		rdb = rootDB(outer, replica)
		ok := runningBySelf(t, rdb)
		io, s, _ := threads(t, rdb)
		t.Logf("(c) after restart: @@global.skip_replica_start %s; IO %s, SQL %s", scalar(t, rdb, "SELECT @@global.skip_replica_start"), io, s)
		if !ok {
			t.Errorf("(c) replication did not run by itself after the value was removed")
		}
	})

	// open is the candidate opened as a promote opens it: replication
	// stopped, both flags off; the channel stays.
	open := func(t *testing.T) {
		execAll(t, rdb, "STOP REPLICA", "SET PERSIST read_only = OFF", "SET PERSIST super_read_only = OFF")
	}
	has := func(id int) bool {
		var n int
		if err := rdb.QueryRow("SELECT COUNT(*) FROM toko.t WHERE id = ?", id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	t.Run("d", func(t *testing.T) {
		synced(t, master, replica)
		open(t)
		execAll(t, mdb, "INSERT INTO toko.t VALUES (1)")
		replica.Restart(t)
		rdb = rootDB(outer, replica)
		ran := runningBySelf(t, rdb)
		time.Sleep(2 * time.Second)
		io, s, _ := threads(t, rdb)
		t.Logf("(d) without the value: after restart read_only %s; IO %s, SQL %s; ran by itself %v; master's row 1 on the replica %v",
			scalar(t, rdb, "SELECT @@global.read_only"), io, s, ran, has(1))
		if !ran {
			t.Errorf("(d) without the value replication did not run by itself (finding not shown)")
		}

		synced(t, master, replica)
		execAll(t, rdb, "STOP REPLICA", persistSkipStmt, "SET PERSIST read_only = OFF", "SET PERSIST super_read_only = OFF")
		execAll(t, mdb, "INSERT INTO toko.t VALUES (2)")
		replica.Restart(t)
		rdb = rootDB(outer, replica)
		time.Sleep(3 * time.Second)
		io, s, _ = threads(t, rdb)
		ro, sro := scalar(t, rdb, "SELECT @@global.read_only"), scalar(t, rdb, "SELECT @@global.super_read_only")
		got := has(2)
		t.Logf("(d) with the value stored before the opening: after restart read_only %s, super_read_only %s; IO %s, SQL %s; "+
			"master's row 2 on the replica %v", ro, sro, io, s, got)
		if ro != "0" || io != "No" || s != "No" || got {
			t.Errorf("(d) read_only %s, IO %s, SQL %s, row 2 there %v", ro, io, s, got)
		}
	})
	t.Run("e", func(t *testing.T) {
		execAll(t, rdb, "RESET PERSIST IF EXISTS skip_replica_start", "START REPLICA")
		const opt = "persisted-globals-load=OFF"
		setMycnf(t, replica, opt, true)
		replica.Restart(t)
		rdb = rootDB(outer, replica)
		t.Logf("(e) started with --%s: @@global.persisted_globals_load %s", opt, scalar(t, rdb, "SELECT @@global.persisted_globals_load"))
		runningBySelf(t, rdb)
		_, err := rdb.Exec(persistSkipStmt)
		t.Logf("(e) %s -> err %v; persisted_variables %q", persistSkipStmt, err, persistedSkip(t, rdb))
		replica.Restart(t)
		rdb = rootDB(outer, replica)
		ran := runningBySelf(t, rdb)
		io, s, _ := threads(t, rdb)
		t.Logf("(e) restarted with the option: @@global.skip_replica_start %s; IO %s, SQL %s; ran by itself %v; persisted %q",
			scalar(t, rdb, "SELECT @@global.skip_replica_start"), io, s, ran, persistedSkip(t, rdb))
		setMycnf(t, replica, opt, false)
		replica.Restart(t)
		rdb = rootDB(outer, replica)
		time.Sleep(3 * time.Second)
		io, s, _ = threads(t, rdb)
		t.Logf("(e) restarted without the option: persisted_globals_load %s, @@global.skip_replica_start %s; IO %s, SQL %s; persisted %q",
			scalar(t, rdb, "SELECT @@global.persisted_globals_load"), scalar(t, rdb, "SELECT @@global.skip_replica_start"), io, s,
			persistedSkip(t, rdb))
	})
}

// p190Head and p190Tail are P190: the opening of writes refused when
// skip_replica_start cannot be persisted.
const (
	p190Head = "pengaman agar replikasi server ini tidak berjalan sendiri saat MySQL dinyalakan ulang (skip_replica_start) " +
		"tidak bisa dipasang: %s; tulis belum dibuka"
	p190Tail = ". Jalankan promote lagi. Bila tetap gagal, sebabnya diperbaiki di server ini, bukan dari panel. Bila sebabnya " +
		"hak akses yang kurang (MySQL menjawab \"Access denied\"): akun MySQL yang dipakai agent butuh hak SYSTEM_VARIABLES_ADMIN " +
		"dan PERSIST_RO_VARIABLES_ADMIN; pernyataan GRANT untuk hak yang dilaporkan kurang, dengan nama akunnya, ada di halaman " +
		"server ini di panel (klik Segarkan dulu). Pada server yang terkunci baca-saja, administrator MySQL menjalankan GRANT " +
		"itu di server ini sebagai root MySQL, dalam satu sesi dan tanpa masuk log biner: " + lockSessionText + ". " +
		lockHalfway + ". Bila sebabnya " +
		"persisted_globals_load=OFF: hapus pengaturan itu dari konfigurasi MySQL server ini, lalu restart MySQL di server ini. " +
		"Sesudah itu jalankan promote lagi"
	// p191 is the job log line of a resume that found replication had
	// run again: IO, SQL, when, the old master.
	p191 = "replikasi server ini ditemukan berjalan lagi di tengah promote ini (IO: %s, SQL: %s, pada %s), biasanya karena " +
		"MySQL dinyalakan ulang, dan sudah dihentikan. Server ini mungkin sudah menerapkan tulisan yang masuk ke master lama %s " +
		"sesudah promote ini dimulai. Promote diteruskan. Sebelum mengarahkan aplikasi ke server ini, minta administrator " +
		"MySQL membandingkan isinya dengan master lama itu"
)

const (
	setSkip   = "SET PERSIST_ONLY skip_replica_start = ON"
	resetSkip = "RESET PERSIST IF EXISTS skip_replica_start"
)

// lazyHost is a host whose Open hands out a pool that never connects
// (the guard's statements go to a ReplicaStartFake); down makes Open
// fail. opened counts the calls.
type lazyHost struct {
	mysql.Host
	opened *atomic.Int32
	down   bool
	// scripted answers Open from the embedded Host (an ldHost): MySQL reads
	// answer as that scripted server does instead of failing.
	scripted bool
	data     string
}

// Layout is the embedded Host's, or a data directory of its own, where the
// CA file of a verified request goes.
func (h lazyHost) Layout() mysql.Layout {
	if h.Host != nil {
		return h.Host.Layout()
	}
	return mysql.Layout{DataDir: h.data}
}

func (h lazyHost) Open(ctx context.Context) (*sql.DB, error) {
	h.opened.Add(1)
	if h.down {
		return nil, errors.New("MySQL down (test)")
	}
	if h.scripted {
		return h.Host.Open(ctx)
	}
	return sql.Open("mysql", "u@unix(/nonexistent/mysql.sock)/")
}

// startOffRig is a driver with its pins in dir, MySQL standing in as fake.
type startOffRig struct {
	t    *testing.T
	dir  string
	d    *mysql.Driver
	fake *mysql.ReplicaStartFake
	h    lazyHost
	db   *sql.DB
}

func newStartOffRig(t *testing.T, role string) *startOffRig {
	t.Helper()
	dir := pinDir(t, role, promotingSource)
	fake := &mysql.ReplicaStartFake{}
	t.Cleanup(mysql.UseReplicaStartFake(fake))
	h := lazyHost{opened: &atomic.Int32{}, data: t.TempDir()}
	r := &startOffRig{t: t, dir: dir, fake: fake, h: h, d: newPinRig(t, h, dir).d}
	db, err := sql.Open("mysql", "u@unix(/nonexistent/mysql.sock)/")
	if err != nil {
		t.Fatal(err)
	}
	r.db = db
	return r
}

func (r *startOffRig) marker() {
	r.t.Helper()
	if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: promotingSource,
		At: time.Now().UTC().Truncate(time.Second)}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *startOffRig) noMarker() {
	r.t.Helper()
	if err := r.d.Pins().ClearPromoting(); err != nil {
		r.t.Fatal(err)
	}
}

func (r *startOffRig) file() (mysql.ReplicaStartOff, bool) {
	r.t.Helper()
	f, ok, err := r.d.Pins().ReadReplicaStartOff()
	if err != nil {
		r.t.Fatal(err)
	}
	return f, ok
}

func (r *startOffRig) ensure(inJob bool) error {
	return r.d.EnsureReplicaStartOff(context.Background(), r.db, inJob)
}

func (r *startOffRig) release(inJob bool) error {
	return r.d.ReleaseReplicaStartOff(context.Background(), r.db, inJob)
}

func wantLog(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: MySQL saw %q; want %q", what, got, want)
	}
}

// TestReplicaStartOffFileRoundTrip: the file is written in the pin
// directory and read back with every field.
func TestReplicaStartOffFileRoundTrip(t *testing.T) {
	dir := pinDir(t, "replica", promotingSource)
	p := mustPins(t, dir)
	if _, ok, err := p.ReadReplicaStartOff(); ok || err != nil {
		t.Fatalf("no file: %v, %v", ok, err)
	}
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, v := range []mysql.ReplicaStartOff{
		{At: at},
		{At: at, Preexisting: true},
		{At: at, RanAt: at.Add(time.Minute), RanIO: "Connecting", RanSQL: "Yes"},
	} {
		if err := p.WriteReplicaStartOff(v); err != nil {
			t.Fatal(err)
		}
		got, ok, err := p.ReadReplicaStartOff()
		if err != nil || !ok || !got.At.Equal(v.At) || got.Preexisting != v.Preexisting || !got.RanAt.Equal(v.RanAt) ||
			got.RanIO != v.RanIO || got.RanSQL != v.RanSQL {
			t.Errorf("read back %+v, %v, %v; want %+v", got, ok, err, v)
		}
		if _, err := os.Stat(filepath.Join(dir, mysql.ReplicaStartOffFile)); err != nil {
			t.Error(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, mysql.ReplicaStartOffFile), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.ReadReplicaStartOff(); err == nil {
		t.Error("broken file read without an error")
	}
}

// TestEnsureReplicaStartOff: the order (file, SET PERSIST_ONLY, read
// back, persisted_globals_load), each of the five causes word for word,
// a value persisted ON before the agent (Preexisting, no SET), a
// persisted OFF (not ON: SET sent), a second call, and the guard's
// shortcuts.
func TestEnsureReplicaStartOff(t *testing.T) {
	r := newStartOffRig(t, "replica")
	r.marker()
	if err := r.ensure(true); err != nil {
		t.Fatal(err)
	}
	wantLog(t, "first ensure", r.fake.Take(), "stored?", setSkip, "stored?", "globals_load?")
	if f, ok := r.file(); !ok || f.Preexisting {
		t.Errorf("file after the ensure = %+v, %v; want one, not Preexisting", f, ok)
	}
	// Twice: the value is read, nothing sent.
	if err := r.ensure(true); err != nil {
		t.Fatal(err)
	}
	wantLog(t, "second ensure", r.fake.Take(), "stored?", "globals_load?")

	// Persisted ON before the agent asked: Preexisting, no SET.
	r = newStartOffRig(t, "replica")
	r.marker()
	r.fake.Stored = true
	if err := r.ensure(true); err != nil {
		t.Fatal(err)
	}
	wantLog(t, "operator's value", r.fake.Take(), "stored?", "globals_load?")
	if f, ok := r.file(); !ok || !f.Preexisting {
		t.Errorf("file = %+v, %v; want Preexisting", f, ok)
	}
	// A persisted OFF reads as not stored (the fake's Stored false): SET.
	r = newStartOffRig(t, "replica")
	r.marker()
	if err := r.ensure(true); err != nil {
		t.Fatal(err)
	}
	if f, _ := r.file(); f.Preexisting {
		t.Error("persisted OFF taken for Preexisting")
	}

	cause := func(what string, err error, want string) {
		t.Helper()
		var full string
		if err != nil {
			full = err.Error()
		}
		if full != want {
			t.Errorf("%s: cause %q; want %q", what, full, want)
		}
	}
	// persisted_globals_load OFF: refused after the SET was sent.
	r = newStartOffRig(t, "replica")
	r.marker()
	r.fake.LoadOff = true
	cause("globals load", r.ensure(true), "persisted_globals_load=OFF, jadi MySQL server ini mengabaikan nilai tersimpan saat menyala")
	wantLog(t, "globals load", r.fake.Take(), "stored?", setSkip, "stored?", "globals_load?")
	// SET refused.
	r = newStartOffRig(t, "replica")
	r.marker()
	r.fake.SetErr = errors.New("Error 3630 (42000): Access denied")
	cause("SET refused", r.ensure(true), "SET PERSIST_ONLY skip_replica_start: Error 3630 (42000): Access denied")
	wantLog(t, "SET refused", r.fake.Take(), "stored?", setSkip)
	// SET answered, nothing stored.
	r = newStartOffRig(t, "replica")
	r.marker()
	r.fake.SetIgnored = true
	cause("not stored", r.ensure(true), "skip_replica_start tidak terbaca tersimpan ON sesudah dipasang")
	// The stored value cannot be read.
	r = newStartOffRig(t, "replica")
	r.marker()
	r.fake.StoredErr = errors.New("Error 1142 (42000): SELECT command denied")
	cause("unread", r.ensure(true), "nilai tersimpan tidak bisa dibaca: Error 1142 (42000): SELECT command denied")
	wantLog(t, "unread", r.fake.Take(), "stored?")
	// persisted_globals_load cannot be read (fix round 1, M-2).
	r = newStartOffRig(t, "replica")
	r.marker()
	r.fake.LoadErr = errors.New("Error 1227 (42000): denied")
	cause("globals load unread", r.ensure(true), "persisted_globals_load tidak bisa dibaca: Error 1227 (42000): denied")
	// The file cannot be read (fix round 1, M-1): its own cause, nothing
	// sent after the read, the file left as it is.
	for _, c := range []struct{ name, content, has string }{
		{"bad JSON", "{", "tidak valid"},
		{"a directory", "", "harus berkas biasa"},
		{"wrong mode", `{"at":"2026-12-01T10:00:00Z"}`, "mode 0666"},
	} {
		r = newStartOffRig(t, "replica")
		r.marker()
		path := r.d.Pins().ReplicaStartOffPath()
		switch c.name {
		case "a directory":
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		default:
			if err := os.WriteFile(path, []byte(c.content), 0o600); err != nil {
				t.Fatal(err)
			}
			if c.name == "wrong mode" {
				if err := os.Chmod(path, 0o666); err != nil {
					t.Fatal(err)
				}
			}
		}
		err := r.ensure(true)
		if err == nil || !strings.HasPrefix(err.Error(), "berkas pengaman tidak bisa dibaca: ") ||
			!strings.Contains(err.Error(), c.has) {
			t.Errorf("%s: %v; want the unread cause with %q", c.name, err, c.has)
		}
		wantLog(t, c.name, r.fake.Take(), "stored?")
		if c.name != "a directory" {
			if b, _ := os.ReadFile(path); string(b) != c.content {
				t.Errorf("%s: file rewritten to %q", c.name, b)
			}
		}
	}
	// The file cannot be written after a good read (fix round 1, M-4):
	// nothing sent after it, in each of the three write branches.
	writeErr := errors.New("disk full (test)")
	wantUnwritten := "berkas pengaman tidak bisa ditulis: disk full (test)"
	// Not persisted, no file.
	r = newStartOffRig(t, "replica")
	r.marker()
	restore := mysql.FailReplicaStartOffWrite(writeErr)
	cause("unwritten, not persisted", r.ensure(true), wantUnwritten)
	wantLog(t, "unwritten, not persisted", r.fake.Take(), "stored?")
	restore()
	if _, ok := r.file(); ok {
		t.Error("unwritten, not persisted: a file is there")
	}
	// Persisted ON before the agent, no file.
	r = newStartOffRig(t, "replica")
	r.marker()
	r.fake.Stored = true
	restore = mysql.FailReplicaStartOffWrite(writeErr)
	cause("unwritten, operator's value", r.ensure(true), wantUnwritten)
	wantLog(t, "unwritten, operator's value", r.fake.Take(), "stored?")
	restore()
	// A Preexisting file and the value no longer persisted: the rewrite
	// without Preexisting fails, no SET.
	r = newStartOffRig(t, "replica")
	r.marker()
	if err := r.d.Pins().WriteReplicaStartOff(mysql.ReplicaStartOff{At: time.Now(), Preexisting: true}); err != nil {
		t.Fatal(err)
	}
	restore = mysql.FailReplicaStartOffWrite(writeErr)
	cause("unwritten, Preexisting rewrite", r.ensure(true), wantUnwritten)
	wantLog(t, "unwritten, Preexisting rewrite", r.fake.Take(), "stored?")
	restore()
	if f, _ := r.file(); !f.Preexisting {
		t.Error("unwritten, Preexisting rewrite: Preexisting lost")
	}

	// The guard's call: nothing while a promote request is pending, or
	// without a record.
	r = newStartOffRig(t, "replica")
	if err := r.ensure(false); err != nil {
		t.Fatal(err)
	}
	wantLog(t, "guard, no record", r.fake.Take())
	r.marker()
	release := r.d.HoldPromoteRequest()
	if err := r.ensure(false); err != nil {
		t.Fatal(err)
	}
	wantLog(t, "guard, request pending", r.fake.Take())
	// In the job the request is its own: sent.
	if err := r.ensure(true); err != nil {
		t.Fatal(err)
	}
	wantLog(t, "job, request pending", r.fake.Take(), "stored?", setSkip, "stored?", "globals_load?")
	release()
}

// TestReleaseReplicaStartOff: RESET PERSIST, read back, then the file
// removed; Preexisting keeps the value; a failed RESET keeps the file; a
// record (wanted) releases nothing; the job's call releases while its
// request is pending, the guard's does not; no file, no statement.
func TestReleaseReplicaStartOff(t *testing.T) {
	r := newStartOffRig(t, "replica")
	r.marker()
	if err := r.ensure(true); err != nil {
		t.Fatal(err)
	}
	r.fake.Take()
	for _, inJob := range []bool{false, true} {
		if err := r.release(inJob); err != nil {
			t.Fatal(err)
		}
		wantLog(t, fmt.Sprintf("record on file (inJob %v)", inJob), r.fake.Take())
	}
	r.noMarker()
	release := r.d.HoldPromoteRequest()
	if err := r.release(false); err != nil {
		t.Fatal(err)
	}
	wantLog(t, "guard, request pending", r.fake.Take())
	if err := r.release(true); err != nil {
		t.Fatal(err)
	}
	release()
	wantLog(t, "job", r.fake.Take(), resetSkip, "stored?")
	if _, ok := r.file(); ok || r.fake.IsStored() {
		t.Errorf("after the release: file %v, stored %v", ok, r.fake.IsStored())
	}
	if err := r.release(false); err != nil {
		t.Fatal(err)
	}
	wantLog(t, "no file", r.fake.Take())

	// Preexisting: the operator's value stays, the file goes.
	r = newStartOffRig(t, "replica")
	r.fake.Stored = true
	r.marker()
	if err := r.ensure(true); err != nil {
		t.Fatal(err)
	}
	r.noMarker()
	r.fake.Take()
	if err := r.release(false); err != nil {
		t.Fatal(err)
	}
	wantLog(t, "Preexisting", r.fake.Take())
	if _, ok := r.file(); ok || !r.fake.IsStored() {
		t.Errorf("Preexisting release: file %v, stored %v", ok, r.fake.IsStored())
	}

	// RESET refused: the file stays.
	r = newStartOffRig(t, "replica")
	r.marker()
	if err := r.ensure(true); err != nil {
		t.Fatal(err)
	}
	r.noMarker()
	r.fake.ResetErr = errors.New("reset refused (test)")
	if err := r.release(false); err == nil {
		t.Error("failed RESET released")
	}
	if _, ok := r.file(); !ok {
		t.Error("file removed after a failed RESET")
	}
}

// TestReleaseKeepsValueOnMasterWithChannel (R124/F1): on a pinned master
// the value stays while MySQL reports a replication channel (set-role
// master on an opened candidate), with one warning per warnEvery; it is
// released once the channel is gone; a MySQL that does not answer
// changes nothing; a replica with a channel releases as usual.
func TestReleaseKeepsValueOnMasterWithChannel(t *testing.T) {
	r := newStartOffRig(t, "master")
	var logs bytes.Buffer
	r.d.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	r.marker()
	if err := r.ensure(true); err != nil {
		t.Fatal(err)
	}
	r.noMarker()
	r.fake.Channel = &proto.ReplicaStatus{SourceHost: "10.0.0.1", SourcePort: 3306, IORunning: "No", SQLRunning: "No"}
	r.fake.Take()
	for range 2 {
		if err := r.release(false); err != nil {
			t.Fatal(err)
		}
	}
	wantLog(t, "master with a channel", r.fake.Take(), "status?", "status?")
	if _, ok := r.file(); !ok || !r.fake.IsStored() {
		t.Errorf("master with a channel: file %v, stored %v", ok, r.fake.IsStored())
	}
	if n := strings.Count(logs.String(), "skip_replica_start kept on this master"); n != 1 {
		t.Errorf("%d warnings for two rounds; want 1:\n%s", n, logs.String())
	}
	r.fake.StatusErr = errors.New("MySQL down (test)")
	if err := r.release(false); err == nil {
		t.Error("release with MySQL not answering returned no error")
	}
	if _, ok := r.file(); !ok || !r.fake.IsStored() {
		t.Error("released while MySQL did not answer")
	}
	r.fake.StatusErr, r.fake.Channel = nil, nil
	if err := r.release(false); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.file(); ok || r.fake.IsStored() {
		t.Error("not released once the channel is gone")
	}

	r = newStartOffRig(t, "replica")
	r.marker()
	if err := r.ensure(true); err != nil {
		t.Fatal(err)
	}
	r.noMarker()
	r.fake.Channel = &proto.ReplicaStatus{SourceHost: "10.0.0.1", SourcePort: 3306, IORunning: "Yes", SQLRunning: "Yes"}
	if err := r.release(false); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.file(); ok || r.fake.IsStored() {
		t.Error("replica with a channel not released")
	}
}

// TestGuardReleaseLostRaceDoesNothing (R124/F2): the guard decided to
// release (no record, file there); before it does, a promote request is
// counted and its gate persists the value: the guard's release sends no
// RESET and the file stays, so the value is still stored when the
// opening is sent.
func TestGuardReleaseLostRaceDoesNothing(t *testing.T) {
	r := newStartOffRig(t, "replica")
	if err := r.d.Pins().WriteReplicaStartOff(mysql.ReplicaStartOff{At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	var release func()
	t.Cleanup(mysql.SetGuardRaceHook(func(stage string) {
		if stage != "before-release" {
			return
		}
		release = r.d.HoldPromoteRequest()
		if err := r.ensure(true); err != nil {
			t.Errorf("the job's gate: %v", err)
		}
	}))
	r.d.GuardReplicaStart(context.Background(), r.h)
	if release == nil {
		t.Fatal("the guard did not reach before-release")
	}
	defer release()
	got := r.fake.Take()
	if slices.Contains(got, resetSkip) {
		t.Errorf("the guard sent %s after the gate persisted the value: %q", resetSkip, got)
	}
	if _, ok := r.file(); !ok || !r.fake.IsStored() {
		t.Errorf("after the race: file %v, stored %v; want both", ok, r.fake.IsStored())
	}
}

// TestGuardEnsuresAgainAfterRelease (R124/F2): in one process, a record
// (the guard persists), no record (the guard releases), a new record
// (the guard sends SET PERSIST_ONLY again).
func TestGuardEnsuresAgainAfterRelease(t *testing.T) {
	r := newStartOffRig(t, "replica")
	ctx := context.Background()
	r.marker()
	r.d.GuardReplicaStart(ctx, r.h)
	if !slices.Contains(r.fake.Take(), setSkip) || !r.fake.IsStored() {
		t.Fatal("first record: not persisted")
	}
	r.noMarker()
	r.d.GuardReplicaStart(ctx, r.h)
	if !slices.Contains(r.fake.Take(), resetSkip) || r.fake.IsStored() {
		t.Fatal("record gone: not released")
	}
	r.marker()
	r.d.GuardReplicaStart(ctx, r.h)
	if !slices.Contains(r.fake.Take(), setSkip) || !r.fake.IsStored() {
		t.Error("new record: SET PERSIST_ONLY not sent again")
	}
}

// TestGuardReplicaStart: wanted and not stored → SET; wanted, stored and
// the file there → read only; not wanted with the file → release; not
// wanted without it → MySQL not opened; a promote request → nothing;
// MySQL down → nothing changed, retried; on every pin.
func TestGuardReplicaStart(t *testing.T) {
	ctx := context.Background()
	for _, role := range []string{"master", "replica", "quarantined", "unassigned"} {
		r := newStartOffRig(t, role)
		r.d.GuardReplicaStart(ctx, r.h)
		if n := r.h.opened.Load(); n != 0 || len(r.fake.Take()) != 0 {
			t.Errorf("%s, no record, no file: MySQL opened %d times", role, n)
		}
		r.marker()
		release := r.d.HoldPromoteRequest()
		r.d.GuardReplicaStart(ctx, r.h)
		release()
		if n := r.h.opened.Load(); n != 0 {
			t.Errorf("%s, request pending: MySQL opened", role)
		}
		down := r.h
		down.down = true
		r.d.GuardReplicaStart(ctx, down)
		if _, ok := r.file(); ok || len(r.fake.Take()) != 0 {
			t.Errorf("%s, MySQL down: something changed", role)
		}
		r.d.GuardReplicaStart(ctx, r.h)
		got := r.fake.Take()
		if !slices.Contains(got, setSkip) || !r.fake.IsStored() {
			t.Errorf("%s, record: %q; want SET", role, got)
		}
		r.d.GuardReplicaStart(ctx, r.h)
		if got := r.fake.Take(); slices.Contains(got, setSkip) || !slices.Contains(got, "stored?") {
			t.Errorf("%s, record, stored: %q; want the value read, no SET", role, got)
		}
		r.noMarker()
		r.d.GuardReplicaStart(ctx, r.h)
		if _, ok := r.file(); ok || r.fake.IsStored() {
			t.Errorf("%s, record gone: not released", role)
		}
	}
}

// TestGuardUnreadableReplicaStartOff (fix round 1, M-1): a file that
// cannot be read is never replaced and the value never sent or reset, with
// a promote record on file or without; the guard logs the repair, once.
func TestGuardUnreadableReplicaStartOff(t *testing.T) {
	ctx := context.Background()
	for _, record := range []bool{true, false} {
		r := newStartOffRig(t, "replica")
		var logs bytes.Buffer
		r.d.Logger = slog.New(slog.NewTextHandler(&logs, nil))
		if record {
			r.marker()
		}
		r.fake.Stored = true
		path := r.d.Pins().ReplicaStartOffPath()
		if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		r.d.GuardReplicaStart(ctx, r.h)
		r.d.GuardReplicaStart(ctx, r.h)
		if got := r.fake.Take(); slices.Contains(got, setSkip) || slices.Contains(got, resetSkip) {
			t.Errorf("record %v: %q; want neither SET nor RESET", record, got)
		}
		if b, _ := os.ReadFile(path); string(b) != "{" || !r.fake.IsStored() {
			t.Errorf("record %v: file %q, stored %v; want both kept", record, b, r.fake.IsStored())
		}
		want := "msg=\"replica-start-off cannot be read; skip_replica_start is left as it is. Repair as root: in MySQL run " +
			"RESET PERSIST IF EXISTS skip_replica_start, then remove the file; while a promote record is on file the agent " +
			"persists skip_replica_start again at its next round\""
		if n := strings.Count(logs.String(), want); n != 1 || !strings.Contains(logs.String(), "file="+path) {
			t.Errorf("record %v: the repair logged %d times; log:\n%s", record, n, logs.String())
		}
	}
}

// TestGuardStopsReplicationOnWritableMarkerHolder (rule 5): a writable
// replica or unassigned server holding a record, replication running, no
// promote request: STOP REPLICA, recorded once in the file (a stop
// recorded before the record's At is replaced); a later round does not
// overwrite it; without the file, or when it cannot be written,
// STOP REPLICA is still sent. Not on a quarantined server or a master,
// not while a request is pending, not with both flags ON.
func TestGuardStopsReplicationOnWritableMarkerHolder(t *testing.T) {
	ctx := context.Background()
	running := func() *proto.ReplicaStatus {
		return &proto.ReplicaStatus{SourceHost: "10.0.0.1", SourcePort: 3306, IORunning: "Connecting", SQLRunning: "Yes"}
	}
	for _, role := range []string{"replica", "unassigned"} {
		r := newStartOffRig(t, role)
		r.marker()
		m, _, _ := r.d.Pins().ReadPromoting()
		// A stop recorded before this record's At (M-3) is replaced.
		if err := r.d.Pins().WriteReplicaStartOff(mysql.ReplicaStartOff{At: m.At.Add(-2 * time.Hour),
			RanAt: m.At.Add(-time.Hour), RanIO: "No", RanSQL: "Yes"}); err != nil {
			t.Fatal(err)
		}
		at := m.At.Add(time.Minute)
		r.d.Now = func() time.Time { return at }
		r.fake.Channel = running()
		r.d.GuardReplicaStart(ctx, r.h)
		if got := r.fake.Take(); !slices.Contains(got, "STOP REPLICA") {
			t.Errorf("%s: %q; want STOP REPLICA", role, got)
		}
		f, ok := r.file()
		if !ok || !f.RanAt.Equal(at) || f.RanIO != "Connecting" || f.RanSQL != "Yes" {
			t.Errorf("%s: file %+v, %v", role, f, ok)
		}
		// Runs again later: stopped again, the first record kept.
		r.d.Now = func() time.Time { return at.Add(time.Hour) }
		r.fake.Channel = &proto.ReplicaStatus{SourceHost: "10.0.0.1", IORunning: "Yes", SQLRunning: "No"}
		r.d.GuardReplicaStart(ctx, r.h)
		if got := r.fake.Take(); !slices.Contains(got, "STOP REPLICA") {
			t.Errorf("%s second time: %q", role, got)
		}
		if f2, _ := r.file(); !f2.RanAt.Equal(at) || f2.RanIO != "Connecting" {
			t.Errorf("%s: record overwritten: %+v", role, f2)
		}
	}
	// The file cannot be written (ensure fails before it): stopped all the same.
	r := newStartOffRig(t, "replica")
	r.marker()
	t.Cleanup(mysql.FailReplicaStartOffWrite(errors.New("disk full (test)")))
	r.fake.Channel = running()
	r.d.GuardReplicaStart(ctx, r.h)
	if got := r.fake.Take(); !slices.Contains(got, "STOP REPLICA") || slices.Contains(got, setSkip) {
		t.Errorf("no file: %q; want STOP REPLICA, no SET", got)
	}
	// Not touched: quarantined, master, both flags ON, a request pending.
	for _, c := range []struct {
		role     string
		readOnly bool
		pending  bool
	}{{"quarantined", false, false}, {"master", false, false}, {"replica", true, false}, {"replica", false, true}} {
		r := newStartOffRig(t, c.role)
		r.marker()
		r.fake.Channel, r.fake.ReadOnly = running(), c.readOnly
		if c.pending {
			release := r.d.HoldPromoteRequest()
			r.d.GuardReplicaStart(ctx, r.h)
			release()
		} else {
			r.d.GuardReplicaStart(ctx, r.h)
		}
		if got := r.fake.Take(); slices.Contains(got, "STOP REPLICA") {
			t.Errorf("%+v: STOP REPLICA sent", c)
		}
	}
}

// openings records the write-opening statements mysql.promote sends,
// and whether skip_replica_start was persisted ON (read on rdb) when
// each was sent.
type openings struct {
	mu     sync.Mutex
	sent   []string
	stored []bool
}

func recordOpenings(t *testing.T, rdb *sql.DB) *openings {
	o := &openings{}
	t.Cleanup(mysql.SetOpenExec(func(ctx context.Context, c *sql.Conn, q string) error {
		on := len(persistedSkip(t, rdb)) > 0
		o.mu.Lock()
		o.sent, o.stored = append(o.sent, q), append(o.stored, on)
		o.mu.Unlock()
		_, err := c.ExecContext(ctx, q)
		return err
	}))
	return o
}

func (o *openings) count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.sent)
}

// wantNoStartOff fails unless neither the value nor the file is left.
func (r *promoteRig) wantNoStartOff(what string) {
	r.t.Helper()
	if p := persistedSkip(r.t, r.rdb); len(p) != 0 {
		r.t.Errorf("%s: persisted %q; want none", what, p)
	}
	if got := pinFile(r.t, r.dir, mysql.ReplicaStartOffFile); got != "" {
		r.t.Errorf("%s: %s left: %s", what, mysql.ReplicaStartOffFile, got)
	}
}

// refuseSet makes SET PERSIST_ONLY skip_replica_start answer as MySQL
// answers an account without PERSIST_RO_VARIABLES_ADMIN.
func refuseSet(t *testing.T) string {
	const e = "Error 3630 (42000): Access denied; you need SYSTEM_VARIABLES_ADMIN and PERSIST_RO_VARIABLES_ADMIN privileges for this operation"
	t.Cleanup(mysql.WrapReplicaStartExec(func(q string) error {
		if q == setSkip {
			return errors.New(e)
		}
		return nil
	}))
	return fmt.Sprintf(p190Head, "SET PERSIST_ONLY skip_replica_start: "+e)
}

// TestOpeningRefusedWithoutReplicaStartOff (rule 2): when the value
// cannot be persisted no write-opening statement is sent. openWrites
// answers P190 whole and restores (replication again, no record left);
// under a hold the hold's text is returned and P190's head is in the job
// log; openOwnWrites answers P190 whole, replication stays stopped.
func TestOpeningRefusedWithoutReplicaStartOff(t *testing.T) {
	t.Run("restore", func(t *testing.T) {
		r := newPromoteRig(t)
		execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
		o := recordOpenings(t, r.rdb)
		head := refuseSet(t)
		d := r.run(r.params(proto.PromotePlanned))
		if d.OK || d.Error != head+p190Tail {
			t.Fatalf("promote = ok %v\n%q\nwant\n%q", d.OK, d.Error, head+p190Tail)
		}
		r.wantFailed(d, "tulis belum dibuka")
		if n := o.count(); n != 0 {
			t.Errorf("%d write-opening statements sent", n)
		}
		if got := pinFile(t, r.dir, mysql.PromotingFile); got != "" {
			t.Errorf("promote record left: %s", got)
		}
		r.wantNoStartOff("after the restore")
	})
	t.Run("held", func(t *testing.T) {
		r := formerMasterRig(t)
		t.Cleanup(mysql.SetProbeSpacing(50 * time.Millisecond))
		t.Cleanup(mysql.SetReadPeer(func(context.Context, proto.PeerCred, time.Duration) mysql.PeerState {
			return mysql.PeerState{Err: "dial tcp 127.0.0.1:3306: connect: connection refused"}
		}))
		t.Cleanup(mysql.SetProbePeer(func(context.Context, string, int, time.Duration) error {
			return errors.New("dial tcp: connection refused")
		}))
		if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: r.source,
			At: time.Now().UTC().Truncate(time.Second)}); err != nil {
			t.Fatal(err)
		}
		r.masterDown()
		waitReplState(t, r.rdb, "receiver CONNECTING, applier ON")
		o := recordOpenings(t, r.rdb)
		head := refuseSet(t)
		d := r.run(r.params(proto.PromoteEmergency))
		if d.OK || !strings.Contains(d.Error, "Promote dibatalkan; replikasi tidak dijalankan kembali") ||
			strings.Contains(d.Error, p190Tail) {
			t.Fatalf("promote = ok %v, %q; want the hold's text", d.OK, d.Error)
		}
		if !r.ev.loggedLine("promote dibatalkan: " + head) {
			t.Errorf("P190's head not in the job log: %q", r.ev.logs)
		}
		if n := o.count(); n != 0 {
			t.Errorf("%d write-opening statements sent", n)
		}
		wantFlags(t, r.replica, "after the hold", bothOn)
	})
	t.Run("own", func(t *testing.T) {
		r, _ := ownTxRig(t, mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true})
		execAll(t, r.rdb, "SET PERSIST super_read_only = ON")
		o := recordOpenings(t, r.rdb)
		head := refuseSet(t)
		d := r.runExpired()
		if d.OK || d.Error != head+p190Tail {
			t.Fatalf("promote = ok %v\n%q\nwant\n%q", d.OK, d.Error, head+p190Tail)
		}
		if n := o.count(); n != 0 {
			t.Errorf("%d write-opening statements sent", n)
		}
		wantFlags(t, r.replica, "after the refusal", bothOn)
		time.Sleep(time.Second)
		if got := replState(t, r.rdb); got != "receiver OFF, applier OFF" {
			t.Errorf("replication after the refusal: %s; want stopped", got)
		}
	})
}

// TestOpeningOrderReplicaStartOffFirst (rule 2): on both paths the value
// is persisted before SET PERSIST read_only = OFF is sent, and the
// finished promote releases it (rule 6).
func TestOpeningOrderReplicaStartOffFirst(t *testing.T) {
	check := func(t *testing.T, r *promoteRig, o *openings, d proto.JobDone) {
		t.Helper()
		if !d.OK {
			t.Fatalf("promote failed: %s", d.Error)
		}
		o.mu.Lock()
		defer o.mu.Unlock()
		if len(o.sent) == 0 || o.sent[0] != "SET PERSIST read_only = OFF" || !o.stored[0] {
			t.Errorf("openings %q, value stored at each %v; want the first with the value stored", o.sent, o.stored)
		}
		r.wantNoStartOff("after the promote")
	}
	t.Run("openWrites", func(t *testing.T) {
		r := newPromoteRig(t)
		execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
		o := recordOpenings(t, r.rdb)
		check(t, r, o, r.run(r.params(proto.PromotePlanned)))
	})
	t.Run("openOwnWrites", func(t *testing.T) {
		r, _ := ownTxRig(t, mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true})
		execAll(t, r.rdb, "SET PERSIST super_read_only = ON")
		o := recordOpenings(t, r.rdb)
		check(t, r, o, r.runExpired())
	})
}

// openedCandidate is a planned promote cut after writes opened (the
// value persisted, the channel kept).
func openedCandidate(t *testing.T) *promoteRig {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	stop := crashAt(t, "after-open")
	if d := r.run(r.params(proto.PromotePlanned)); d.OK || !strings.Contains(d.Error, "crash at after-open") {
		t.Fatalf("crashed promote = ok %v, %q", d.OK, d.Error)
	}
	stop()
	if p := persistedSkip(t, r.rdb); len(p) == 0 {
		t.Fatal("value not persisted by the opening")
	}
	return r
}

// p191Lines is the job log's P191 lines.
func (r *promoteRig) p191Lines() []string {
	r.ev.mu.Lock()
	defer r.ev.mu.Unlock()
	var out []string
	for _, l := range r.ev.logs {
		if strings.HasPrefix(l, "replikasi server ini ditemukan berjalan lagi") {
			out = append(out, l)
		}
	}
	return out
}

// TestResumeEnsuresReplicaStartOffBestEffort (rule 3): a resume on a
// candidate opened without the value (an older agent) persists it
// without failing anything; a refused SET is only logged and the
// promote finishes; with replication stopped all along no P191.
func TestResumeEnsuresReplicaStartOffBestEffort(t *testing.T) {
	r := openedCandidate(t)
	execAll(t, r.rdb, "RESET PERSIST IF EXISTS skip_replica_start")
	if err := os.Remove(filepath.Join(r.dir, mysql.ReplicaStartOffFile)); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	r.d.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	sent := atomic.Int32{}
	refused := atomic.Bool{}
	refused.Store(true)
	t.Cleanup(mysql.WrapReplicaStartExec(func(q string) error {
		if q == setSkip {
			sent.Add(1)
			if refused.Load() {
				return errors.New("Error 3630 (42000): Access denied (test)")
			}
		}
		return nil
	}))
	stop := crashAt(t, "before-finish")
	if d := r.run(r.params(proto.PromotePlanned)); d.OK || !strings.Contains(d.Error, "crash at before-finish") {
		t.Fatalf("first resume = ok %v, %q; want the crash before finishing (the refused SET fails nothing)", d.OK, d.Error)
	}
	stop()
	if sent.Load() != 1 || !strings.Contains(logs.String(), "skip_replica_start could not be persisted") {
		t.Errorf("refused SET: sent %d, log %s", sent.Load(), logs.String())
	}
	refused.Store(false)
	stop = crashAt(t, "before-finish")
	r.run(r.params(proto.PromotePlanned))
	stop()
	if p := persistedSkip(t, r.rdb); len(p) == 0 {
		t.Error("the resume did not persist the value")
	}
	res := promoteResult(t, r.run(r.params(proto.PromotePlanned)))
	r.wantPromoted(res, proto.PromotePlanned)
	r.wantNoStartOff("after the promote")
	if l := r.p191Lines(); len(l) != 0 {
		t.Errorf("P191 without replication running: %q", l)
	}
}

// TestResumeLogsP191WhenReplicationRanAgain (rule 3 (a)): the resume
// finds replication running, stops it, logs P191 with the states it read
// and the time now, and finishes.
func TestResumeLogsP191WhenReplicationRanAgain(t *testing.T) {
	r := openedCandidate(t)
	at := time.Now().UTC().Truncate(time.Second)
	execAll(t, r.rdb, "START REPLICA")
	waitReplState(t, r.rdb, "receiver ON, applier ON")
	r.d.Now = func() time.Time { return at }
	res := promoteResult(t, r.run(r.params(proto.PromotePlanned)))
	want := fmt.Sprintf(p191, "Yes", "Yes", at.Format(time.RFC3339), r.source)
	if l := r.p191Lines(); len(l) != 1 || l[0] != want {
		t.Errorf("P191 lines %q; want\n%q", l, want)
	}
	if res.Mode != proto.PromotePlanned {
		t.Errorf("result %+v", res)
	}
	r.wantNoStartOff("after the promote")
}

// TestResumeLogsP191AfterGuardStopped (R124/F5): the guard stops
// replication first and records it; the resume finds it stopped and
// logs P191 from the file, once per run, again on a second "Ulangi"; the
// file is gone once the promote is done.
func TestResumeLogsP191AfterGuardStopped(t *testing.T) {
	r := openedCandidate(t)
	ranAt := time.Now().UTC().Truncate(time.Second)
	execAll(t, r.rdb, "START REPLICA")
	waitReplState(t, r.rdb, "receiver ON, applier ON")
	r.d.Now = func() time.Time { return ranAt }
	if err := r.d.GuardTick(context.Background(), ranAt); err != nil {
		t.Fatal(err)
	}
	f, ok, err := r.d.Pins().ReadReplicaStartOff()
	if err != nil || !ok || !f.RanAt.Equal(ranAt) || f.RanIO != "Yes" || f.RanSQL != "Yes" {
		t.Fatalf("file after the guard = %+v, %v, %v", f, ok, err)
	}
	if got := replState(t, r.rdb); got != "receiver OFF, applier OFF" {
		t.Errorf("replication after the guard: %s", got)
	}
	r.d.Now = func() time.Time { return ranAt.Add(5 * time.Minute) }
	want := fmt.Sprintf(p191, "Yes", "Yes", ranAt.Format(time.RFC3339), r.source)
	stop := crashAt(t, "before-finish")
	r.run(r.params(proto.PromotePlanned))
	stop()
	if l := r.p191Lines(); len(l) != 1 || l[0] != want {
		t.Errorf("first Ulangi: P191 lines %q; want\n%q", l, want)
	}
	res := promoteResult(t, r.run(r.params(proto.PromotePlanned)))
	if l := r.p191Lines(); len(l) != 2 || l[1] != want {
		t.Errorf("second Ulangi: P191 lines %q", l)
	}
	r.wantPromoted(res, proto.PromotePlanned)
	r.wantNoStartOff("after the promote")
}

// TestResumeIgnoresStaleRanAt (D0c fix round 1, M-3): a stop recorded in
// the file before this promote's record was written (a file kept from an
// earlier record whose release failed) is not this promote's: the resume
// prints no P191 for it.
func TestResumeIgnoresStaleRanAt(t *testing.T) {
	r := openedCandidate(t)
	m, ok, err := r.d.Pins().ReadPromoting()
	if err != nil || !ok {
		t.Fatalf("promote record = %v, %v", ok, err)
	}
	f, ok, err := r.d.Pins().ReadReplicaStartOff()
	if err != nil || !ok {
		t.Fatalf("file = %v, %v", ok, err)
	}
	f.RanAt, f.RanIO, f.RanSQL = m.At.Add(-time.Hour), "Yes", "Yes"
	if err := r.d.Pins().WriteReplicaStartOff(f); err != nil {
		t.Fatal(err)
	}
	res := promoteResult(t, r.run(r.params(proto.PromotePlanned)))
	if l := r.p191Lines(); len(l) != 0 {
		t.Errorf("P191 for a stop recorded before this promote: %q", l)
	}
	r.wantPromoted(res, proto.PromotePlanned)
	r.wantNoStartOff("after the promote")
}

// TestFinishAndRestoreReleaseReplicaStartOff (rule 6): a failed release
// does not change the promote's outcome; the file stays and the guard
// releases at its next round.
func TestFinishAndRestoreReleaseReplicaStartOff(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	failReset := atomic.Bool{}
	failReset.Store(true)
	t.Cleanup(mysql.WrapReplicaStartExec(func(q string) error {
		if q == resetSkip && failReset.Load() {
			return errors.New("reset refused (test)")
		}
		return nil
	}))
	res := promoteResult(t, r.run(r.params(proto.PromotePlanned)))
	r.wantPromoted(res, proto.PromotePlanned)
	if got := pinFile(t, r.dir, mysql.ReplicaStartOffFile); got == "" || len(persistedSkip(t, r.rdb)) == 0 {
		t.Fatalf("after a failed release: file %q, persisted %q", got, persistedSkip(t, r.rdb))
	}
	failReset.Store(false)
	if err := r.d.GuardTick(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	r.wantNoStartOff("after the guard's round on the new master")
}

// TestOpenedCandidateDoesNotReplicateAfterMysqldRestart (D0c Step 6): a
// real promote cut after writes opened, the agent stopped (no guard
// round), the old master back and taking a transaction, the candidate's
// MySQL restarted: writable, replication not running, the transaction
// absent. The agent again: "Ulangi" finishes, and within one guard round
// the value and the file are gone.
func TestOpenedCandidateDoesNotReplicateAfterMysqldRestart(t *testing.T) {
	r := openedCandidate(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF", "INSERT INTO toko.t VALUES (77)")
	r.replica.Restart(t)
	time.Sleep(3 * time.Second)
	if sro, ro := readOnly(t, r.rdb); sro || ro {
		t.Errorf("after the restart: super_read_only=%v read_only=%v; want writable", sro, ro)
	}
	if io, s, src := threads(t, r.rdb); io != "No" || s != "No" || src == "" {
		t.Errorf("after the restart: IO %s, SQL %s, Source_Host %q; want stopped, channel kept", io, s, src)
	}
	if n := count(t, r.rdb, "SELECT COUNT(*) FROM toko.t WHERE id = 77"); n != 0 {
		t.Error("the old master's transaction reached the opened candidate")
	}
	res := promoteResult(t, r.run(r.params(proto.PromotePlanned)))
	if !res.Resumed {
		t.Errorf("result %+v; want resumed", res)
	}
	if err := r.d.GuardTick(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	r.wantNoStartOff("after the promote and one guard round")
}

// TestPromoteLeavesNoReplicaStartOff (D0c Step 6): a promote run to its
// end leaves neither the value nor the file; one rolled back before
// writes opened (restore) is a replica again with neither, and its MySQL
// restarted runs replication by itself.
func TestPromoteLeavesNoReplicaStartOff(t *testing.T) {
	t.Run("finished", func(t *testing.T) {
		r := newPromoteRig(t)
		execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
		r.wantPromoted(promoteResult(t, r.run(r.params(proto.PromotePlanned))), proto.PromotePlanned)
		r.wantNoStartOff("after the promote")
	})
	t.Run("restored", func(t *testing.T) {
		r := newPromoteRig(t)
		execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
		gated := atomic.Bool{}
		t.Cleanup(mysql.WrapReplicaStartExec(func(q string) error {
			if q == setSkip {
				gated.Store(true)
			}
			return nil
		}))
		// The first write-opening statement answers an error packet and
		// leaves the server read-only: the run rolls back.
		t.Cleanup(mysql.SetOpenExec(func(ctx context.Context, c *sql.Conn, q string) error {
			if q == "SET PERSIST read_only = OFF" {
				q = "SET PERSIST read_only = 'tidak'"
			}
			_, err := c.ExecContext(ctx, q)
			return err
		}))
		d := r.run(r.params(proto.PromotePlanned))
		r.wantFailed(d, "read_only")
		if !gated.Load() {
			t.Error("the gate did not persist the value before the opening")
		}
		r.wantNoStartOff("after the restore")
		r.replica.Restart(t)
		if !runningBySelf(t, r.rdb) {
			io, s, _ := threads(t, r.rdb)
			t.Errorf("after a restart the restored replica does not replicate by itself: IO %s, SQL %s", io, s)
		}
	})
}

// TestReplicaStartOffPerformanceSchemaOff (D0c fix round 1, check 3)
// measures, on a mysqld started with performance_schema=OFF, whether
// SET PERSIST_ONLY skip_replica_start is accepted and whether
// performance_schema.persisted_variables shows it. Measured on 8.0.46:
// accepted, both rows shown, and applied at the next start.
func TestReplicaStartOffPerformanceSchemaOff(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{ExtraArgs: []string{"--performance-schema=OFF"}})
	db := rootDB(t, inst)
	if ps := scalar(t, db, "SELECT @@global.performance_schema"); ps != "0" {
		t.Fatalf("@@global.performance_schema = %s; want 0", ps)
	}
	if _, err := db.Exec(setSkip); err != nil {
		t.Fatalf("%s: %v", setSkip, err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM performance_schema.persisted_variables
		WHERE VARIABLE_NAME IN ('skip_replica_start', 'skip_slave_start') AND UPPER(VARIABLE_VALUE) IN ('ON', '1')`).Scan(&n); err != nil || n != 2 {
		t.Errorf("persisted_variables rows ON: %d, %v; want 2", n, err)
	}
	inst.Restart(t)
	db = rootDB(t, inst)
	if v := scalar(t, db, "SELECT @@global.skip_replica_start"); v != "1" {
		t.Errorf("after a restart: @@global.skip_replica_start = %s; want 1", v)
	}
}

// TestUnreadableReplicaStartOffRepairRealMysqld (D0c fix round 1, M-1)
// measures the repair the guard logs, on a real replica locked
// read-only, for a file with bad JSON and one with a wrong mode: (i) no
// promote record: after RESET PERSIST IF EXISTS skip_replica_start as
// root and the file removed, the next MySQL start runs replication by
// itself; (ii) a record on file: one guard round puts the safeguard back
// and a MySQL start leaves replication stopped. Until the repair the
// guard changes nothing.
func TestUnreadableReplicaStartOffRepairRealMysqld(t *testing.T) {
	r := newPromoteRig(t)
	ctx := context.Background()
	var logs bytes.Buffer
	r.d.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	path := r.d.Pins().ReplicaStartOffPath()
	for _, c := range []struct {
		name   string
		record bool
		mode   bool // wrong mode instead of bad JSON
	}{
		{"no record, bad JSON", false, false},
		{"no record, wrong mode", false, true},
		{"record, bad JSON", true, false},
		{"record, wrong mode", true, true},
	} {
		logs.Reset()
		if c.record {
			if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromotePlanned, OldSource: r.source,
				At: time.Now().UTC().Truncate(time.Second)}); err != nil {
				t.Fatal(err)
			}
		}
		// The agent's own value and file, as a promote leaves them.
		if err := r.d.EnsureReplicaStartOff(ctx, r.rdb, true); err != nil {
			t.Fatalf("%s: ensure: %v", c.name, err)
		}
		if c.mode {
			if err := os.Chmod(path, 0o666); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		before, _ := os.ReadFile(path)
		r.d.GuardReplicaStart(ctx, r.d.Host)
		if after, _ := os.ReadFile(path); string(after) != string(before) || len(persistedSkip(t, r.rdb)) == 0 {
			t.Errorf("%s: the guard changed the file or the value before the repair", c.name)
		}
		// errorLimited logs the line once per warnEvery: the first case.
		if c.name == "no record, bad JSON" &&
			!strings.Contains(logs.String(), "Repair as root: in MySQL run RESET PERSIST IF EXISTS skip_replica_start") {
			t.Errorf("%s: no repair logged:\n%s", c.name, logs.String())
		}
		// The repair, as root, on the locked replica.
		if sro := scalar(t, r.rdb, "SELECT @@global.super_read_only"); sro != "1" {
			t.Fatalf("%s: replica not locked (super_read_only %s)", c.name, sro)
		}
		gtid := scalar(t, r.rdb, "SELECT @@global.gtid_executed")
		_, err := r.rdb.Exec(resetSkip)
		t.Logf("%s: %s as root with super_read_only=ON -> err %v", c.name, resetSkip, err)
		if err != nil {
			t.Fatalf("%s: the repair's RESET refused: %v", c.name, err)
		}
		if g := scalar(t, r.rdb, "SELECT @@global.gtid_executed"); g != gtid {
			t.Errorf("%s: gtid_executed changed by the RESET: %s -> %s", c.name, gtid, g)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		r.d.GuardReplicaStart(ctx, r.d.Host)
		if c.record {
			f, ok, err := r.d.Pins().ReadReplicaStartOff()
			if err != nil || !ok || f.Preexisting || len(persistedSkip(t, r.rdb)) == 0 {
				t.Errorf("%s: after one round: file %+v, %v, %v, persisted %q; want the agent's own again",
					c.name, f, ok, err, persistedSkip(t, r.rdb))
			}
			r.replica.Restart(t)
			time.Sleep(3 * time.Second)
			if io, s, _ := threads(t, r.rdb); io != "No" || s != "No" {
				t.Errorf("%s: after a MySQL start replication runs: IO %s, SQL %s", c.name, io, s)
			}
			// Back to a plain replica for the next case.
			if err := r.d.Pins().ClearPromoting(); err != nil {
				t.Fatal(err)
			}
			r.d.GuardReplicaStart(ctx, r.d.Host)
			if _, ok, _ := r.d.Pins().ReadReplicaStartOff(); ok || len(persistedSkip(t, r.rdb)) != 0 {
				t.Fatalf("%s: not released after the record ended", c.name)
			}
			execAll(t, r.rdb, "START REPLICA")
			continue
		}
		if _, ok, _ := r.d.Pins().ReadReplicaStartOff(); ok || len(persistedSkip(t, r.rdb)) != 0 {
			t.Errorf("%s: after the repair and a round: file %v, persisted %q", c.name, ok, persistedSkip(t, r.rdb))
		}
		r.replica.Restart(t)
		if !runningBySelf(t, r.rdb) {
			io, s, _ := threads(t, r.rdb)
			t.Errorf("%s: after a MySQL start replication does not run by itself: IO %s, SQL %s", c.name, io, s)
		}
	}
}
