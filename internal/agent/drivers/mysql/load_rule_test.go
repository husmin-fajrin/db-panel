package mysql_test

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The load rule (spec 5.2a, R223): on every role but master the five
// commands that load a server from a source lock it read-only themselves
// first. The tests here run the commands through the registry against a
// scripted MySQL that keeps both flags and their stored values.

// The texts of spec section 9 (P430, P431), typed here on their own so
// that the code's copies are checked against them.
const (
	wantP430Format = "perintah %s ditolak: server ini tidak bisa dipastikan baca-saja sebelum data dari server lain dimuat atau direplikasi ke sini (%s). Data tidak dimuat. %s"

	wantStateRestart = "MySQL di server ini kini baca-saja (read_only=%s, super_read_only=%s), tetapi akan bisa ditulis sesudah dinyalakan ulang."
	wantStateNow     = "MySQL di server ini kini baca-saja (read_only=%s, super_read_only=%s)."
	wantStateOpen    = "MySQL di server ini tetap bisa ditulis (read_only=%s, super_read_only=%s)."
	wantStateUnread  = "Keadaan baca-saja MySQL di server ini tidak bisa dibaca (%v)."

	wantRoleReplica    = "Baca-saja adalah keadaan yang benar untuk peran server ini."
	wantRoleUnassigned = "Bila server ini memang melayani aplikasi dan bukan tujuan muat, buka lagi dari panel."
	// wantRoleFormerReplica is spec 9's P432 sentence for unassigned: used
	// where the server holds evidence of a former replica (R238).
	wantRoleFormerReplica = "Baca-saja adalah keadaan yang benar untuk bekas replika; bila server ini memang akan menjadi master, jalankan di server ini: sudo dbpanel agent set-role master."

	wantCauseLock           = "penguncian gagal: %v"
	wantExitLock            = "Ulangi langkah ini dari panel. Bila ini berulang, kunci server ini sebagai root MySQL di server ini: SET PERSIST read_only = ON; SET PERSIST super_read_only = ON;"
	wantCauseNotReadOnly    = "persisted_globals_load OFF dan konfigurasi MySQL tidak menyalakan read_only, jadi server ini akan bisa ditulis sesudah MySQL dinyalakan ulang"
	wantExitNotROUnassigned = "Jalankan Buat replika ke server ini dari panel (langkah itu menulis konfigurasi replika), atau hapus persisted_globals_load=OFF dari konfigurasi MySQL lalu restart MySQL; lalu ulangi langkah ini"
	wantExitNotROReplica    = "Hapus persisted_globals_load=OFF dari konfigurasi MySQL lalu restart MySQL, lalu ulangi langkah ini"
	wantCauseUnread         = "keadaan baca-saja tidak bisa dibaca: %v"
	wantExitUnread          = "Perbaiki berkas atau sebab yang disebut, lalu ulangi langkah ini"
	wantCauseOther          = "pekerjaan atau perintah lain sedang membuka kunci baca-saja server ini"
	wantExitOther           = "Tunggu sampai pekerjaan atau perintah itu selesai, lalu ulangi langkah ini"

	wantP431Stored = "nilai baca-saja yang tersimpan di server ini dikunci ON sebelum %s, jadi server ini juga baca-saja sesudah MySQL dinyalakan ulang"
)

// wantP431 is P431's first form.
func wantP431(cmd, ro, sro string, storedToo bool) string {
	tail := ""
	if storedToo {
		tail = "; juga sesudah MySQL dinyalakan ulang"
	}
	return fmt.Sprintf("server ini dikunci baca-saja penuh sebelum %s (sebelumnya read_only=%s, super_read_only=%s%s). "+
		"Akun MySQL dengan hak SUPER tidak lagi bisa menulis di server ini, seperti seharusnya di replika", cmd, ro, sro, tail)
}

// ---- a scripted MySQL that keeps the two flags ----

type ldFake struct {
	mu   sync.Mutex
	next int64
	log  []string
	// The flags now, and as stored (SET PERSIST): "" is not stored.
	ro, sro     bool
	stRO, stSRO string
	globalsLoad bool
	channel     bool
	// The channel's threads and fetched set as SHOW REPLICA STATUS says
	// them; "" for the threads is "Yes".
	ioRunning, sqlRunning, retrieved string
	// readErr fails the read of the flags; failStmt fails a statement by
	// its text; hang queues one until its client gives up.
	readErr  error
	failStmt map[string]error
	hang     map[string]bool
	// onExec runs for every statement before it is answered.
	onExec func(q string)
}

func newLdFake(ro, sro bool, stRO, stSRO string) *ldFake {
	return &ldFake{ro: ro, sro: sro, stRO: stRO, stSRO: stSRO, globalsLoad: true,
		failStmt: map[string]error{}, hang: map[string]bool{}}
}

func (f *ldFake) logged() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.log...)
}

// persists are the SET PERSIST statements sent, in order.
func (f *ldFake) persists() []string {
	var out []string
	for _, q := range f.logged() {
		if strings.HasPrefix(q, "SET PERSIST") {
			out = append(out, q)
		}
	}
	return out
}

// count of statements that begin with prefix.
func (f *ldFake) count(prefix string) int {
	n := 0
	for _, q := range f.logged() {
		if strings.HasPrefix(q, prefix) {
			n++
		}
	}
	return n
}

func (f *ldFake) flags() (ro, sro bool, stRO, stSRO string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ro, f.sro, f.stRO, f.stSRO
}

type ldHost struct {
	mysql.Host
	f   *ldFake
	db  *sql.DB
	dir string
	// dataDir holds the agent's TLS directory (ldCA, verified).
	dataDir string
	// onRestart sets the fake's flags as MySQL starts again (release_rule_test.go).
	onRestart func()
}

// Open is a pool of its own each time, as the real host's is: the callers
// close what they open.
func (h *ldHost) Open(context.Context) (*sql.DB, error) { return sql.OpenDB(ldConnector{h.f}), nil }
func (h *ldHost) Layout() mysql.Layout                  { return mysql.Layout{IncludeDir: h.dir, DataDir: h.dataDir} }

// setOptions writes the option lines MySQL reads at its start.
func (h *ldHost) setOptions(t *testing.T, lines ...string) {
	t.Helper()
	body := ""
	if len(lines) > 0 {
		body = "[mysqld]\n" + strings.Join(lines, "\n") + "\n"
	}
	if err := os.WriteFile(filepath.Join(h.dir, mysql.IncludeFile), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f *ldFake) host(t *testing.T) *ldHost {
	t.Helper()
	db := sql.OpenDB(ldConnector{f})
	t.Cleanup(func() { db.Close() })
	return &ldHost{f: f, db: db, dir: t.TempDir(), dataDir: t.TempDir()}
}

type ldConnector struct{ f *ldFake }

func (c ldConnector) Connect(context.Context) (driver.Conn, error) {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	c.f.next++
	return &ldConn{f: c.f, id: c.f.next}, nil
}
func (c ldConnector) Driver() driver.Driver { return nil }

type ldConn struct {
	f  *ldFake
	id int64
}

func (c *ldConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("prepare unsupported") }
func (c *ldConn) Close() error                        { return nil }
func (c *ldConn) Begin() (driver.Tx, error)           { return nil, errors.New("tx unsupported") }
func (c *ldConn) ResetSession(context.Context) error  { return nil }

func onOffText(b bool) string {
	if b {
		return "ON"
	}
	return "OFF"
}

func (c *ldConn) ExecContext(ctx context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	f := c.f
	f.mu.Lock()
	f.log = append(f.log, q)
	err, hang, hook := f.failStmt[q], f.hang[q], f.onExec
	f.mu.Unlock()
	if hook != nil {
		hook(q)
	}
	if hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.HasPrefix(q, "CHANGE REPLICATION SOURCE") {
		f.channel = true
	}
	switch q {
	case "SET PERSIST super_read_only = ON":
		f.sro, f.ro, f.stSRO = true, true, "ON"
	case "SET PERSIST super_read_only = OFF":
		f.sro, f.stSRO = false, "OFF"
	case "SET PERSIST read_only = ON":
		f.ro, f.stRO = true, "ON"
	case "SET PERSIST read_only = OFF":
		f.ro, f.sro, f.stRO = false, false, "OFF"
	}
	return driver.RowsAffected(0), nil
}

func (c *ldConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	f := c.f
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = append(f.log, q)
	one := func(v driver.Value) driver.Rows { return &frRows{cols: []string{"v"}, rows: [][]driver.Value{{v}}} }
	b := func(v bool) int64 {
		if v {
			return 1
		}
		return 0
	}
	switch {
	case q == mysql.OwnIDQuery:
		return &frRows{cols: []string{"id", "uuid", "boot"}, rows: [][]driver.Value{{c.id, "fake-uuid", int64(1000)}}}, nil
	case q == "SELECT @@global.read_only, @@global.super_read_only":
		if f.readErr != nil {
			return nil, f.readErr
		}
		return &frRows{cols: []string{"r", "s"}, rows: [][]driver.Value{{b(f.ro), b(f.sro)}}}, nil
	case strings.HasPrefix(q, "SELECT GTID_SUBSET(?, CONCAT_WS("):
		// What was fetched is still there when the fetched set is unchanged.
		if f.readErr != nil {
			return nil, f.readErr
		}
		return one(b(len(args) == 2 && args[0].Value == args[1].Value)), nil
	case q == "SELECT @@global.persisted_globals_load":
		return one(b(f.globalsLoad)), nil
	case q == "SELECT @@global.datadir":
		return one([]byte("")), nil
	case strings.HasPrefix(q, "SELECT VARIABLE_NAME, VARIABLE_VALUE FROM performance_schema.persisted_variables"):
		var rows [][]driver.Value
		if f.stRO != "" {
			rows = append(rows, []driver.Value{"read_only", f.stRO})
		}
		if f.stSRO != "" {
			rows = append(rows, []driver.Value{"super_read_only", f.stSRO})
		}
		return &frRows{cols: []string{"n", "v"}, rows: rows}, nil
	case strings.HasPrefix(q, "SELECT @@global.read_only, IFNULL(") || strings.HasPrefix(q, "SELECT @@global.super_read_only, IFNULL("):
		name, rt, st := "read_only", f.ro, f.stRO
		if strings.HasPrefix(q, "SELECT @@global.super_read_only") {
			name, rt, st = "super_read_only", f.sro, f.stSRO
		}
		_ = name
		return &frRows{cols: []string{"r", "p"}, rows: [][]driver.Value{{b(rt), []byte(st)}}}, nil
	case strings.HasPrefix(q, "SHOW GLOBAL VARIABLES WHERE Variable_name IN ("):
		var rows [][]driver.Value
		if strings.Contains(q, "'read_only'") {
			rows = append(rows, []driver.Value{"read_only", onOffText(f.ro)})
		}
		if strings.Contains(q, "'super_read_only'") {
			rows = append(rows, []driver.Value{"super_read_only", onOffText(f.sro)})
		}
		return &frRows{cols: []string{"n", "v"}, rows: rows}, nil
	case q == "SELECT User, Host FROM mysql.user":
		return &frRows{cols: []string{"User", "Host"}}, nil
	case q == "SHOW REPLICA STATUS":
		if !f.channel {
			return &frRows{cols: []string{"Replica_IO_Running"}}, nil
		}
		return &frRows{cols: []string{"Replica_IO_Running", "Replica_SQL_Running", "Source_Host", "Source_Port", "Retrieved_Gtid_Set"},
			rows: [][]driver.Value{{cmp.Or(f.ioRunning, "Yes"), cmp.Or(f.sqlRunning, "Yes"), "10.0.0.1", int64(3306), f.retrieved}}}, nil
	case strings.HasPrefix(q, "SELECT HOST, PORT FROM performance_schema.replication_connection_configuration"):
		return &frRows{cols: []string{"h", "p"}, rows: [][]driver.Value{{"10.0.0.1", int64(3306)}}}, nil
	case strings.HasPrefix(q, "SELECT FILTER_RULE FROM performance_schema.replication_applier_filters"):
		return &frRows{cols: []string{"r"}}, nil
	}
	return one(int64(0)), nil // the count of binlog dump threads, and the like
}

// ---- the rig ----

const ldSrc = "10.0.0.1:3306"

type ldRig struct {
	t    *testing.T
	f    *ldFake
	h    *ldHost
	d    *mysql.Driver
	reg  *commands.Registry
	dir  string
	lift string
	role string
	ev   *jobEvents
}

// newLdRig is a driver on a pin directory of role (unassigned: none) over
// f, with a job runner and its own lift lock file.
func newLdRig(t *testing.T, role string, f *ldFake) *ldRig {
	t.Helper()
	// A statement that fails without an answer of MySQL is confirmed
	// by the bounded helper; keep that short here.
	t.Cleanup(mysql.SetKillConfirm(10*time.Millisecond, 100*time.Millisecond))
	h := f.host(t)
	h.setOptions(t)
	src := ""
	if role == "replica" || role == "quarantined" {
		src = ldSrc
	}
	pr := role
	if role == "unassigned" {
		pr = ""
	}
	dir := pinDir(t, pr, src)
	if role == "quarantined" {
		approveRebuild(t, dir, ldSrc)
	}
	reg := commands.NewRegistry()
	ev := &jobEvents{done: make(chan proto.JobDone, 8)}
	runner := jobs.NewRunner(ev, slog.New(slog.NewTextHandler(io.Discard, nil)))
	runner.Register(reg)
	lift := filepath.Join(t.TempDir(), "lift.lock")
	d := &mysql.Driver{Host: h, PinDir: dir, Jobs: runner, LiftLock: lift,
		SeenPath: filepath.Join(t.TempDir(), "replicas-seen"), SalvageDir: filepath.Join(t.TempDir(), "salvage")}
	d.Register(reg)
	return &ldRig{t: t, f: f, h: h, d: d, reg: reg, dir: dir, lift: lift, role: role, ev: ev}
}

func (r *ldRig) dispatch(cmd string, params any) proto.Response {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30e9)
	defer cancel()
	resp := r.reg.Dispatch(ctx, proto.Request{ID: "1", Cmd: cmd, Params: mustJSON(r.t, verified(r.t, r.d.Host, params))})
	if resp.OK && (cmd == "mysql.dumpFrom" || cmd == "mysql.cloneFrom") {
		// The job runs on after the command answered: let it end before
		// the directories it works in are removed.
		r.t.Cleanup(func() {
			select {
			case <-r.ev.done:
			case <-time.After(30 * time.Second):
			}
		})
	}
	return resp
}

// loadCommands are the five commands of the load rule, with parameters
// that pass validation.
var loadCommands = []struct {
	cmd    string
	params any
}{
	{"mysql.configureReplication", proto.ReplicationSourceParams{Host: "10.0.0.1", Port: 3306, User: "dbpanel_cek", Password: "rahasia"}},
	{"mysql.startReplica", nil},
	{"mysql.startUntil", proto.StartUntilParams{GTIDSet: "3e11fa47-71ca-11e1-9e33-c80aa9429562:1-5", TimeoutSec: 1}},
	{"mysql.dumpFrom", proto.SnapshotParams{Host: "10.0.0.1", Port: 3306, User: "dbpanel_dump_0123abcd", Password: "rahasia", Databases: []string{"a"}}},
	{"mysql.cloneFrom", proto.SnapshotParams{Host: "10.0.0.1", Port: 3306, User: "dbpanel_cek", Password: "rahasia"}},
}

func channelFor(cmd string) bool { return cmd == "mysql.startReplica" || cmd == "mysql.startUntil" }

// firstOf is the index in log of the first statement with prefix, or -1.
func firstOf(log []string, prefix string) int {
	for i, q := range log {
		if strings.HasPrefix(q, prefix) {
			return i
		}
	}
	return -1
}

// TestLoadRuleLocksEveryNonMasterState: each of the five commands on each
// non-master role, with the flags OFF/OFF, ON/OFF, and ON/ON with the
// stored values OFF: the lock statements go first, through boundedExec (its
// lock_wait_timeout line before them), and the command goes on. ON/ON that
// also starts ON/ON: nothing is sent.
func TestLoadRuleLocksEveryNonMasterState(t *testing.T) {
	type state struct {
		name        string
		ro, sro     bool
		stRO, stSRO string
		locks       bool
	}
	states := []state{
		{"OFF/OFF stored OFF", false, false, "OFF", "OFF", true},
		{"ON/OFF stored OFF", true, false, "OFF", "OFF", true},
		{"ON/OFF nothing stored", true, false, "", "", true},
		{"ON/ON stored OFF", true, true, "OFF", "OFF", true},
		{"ON/ON stored ON", true, true, "ON", "ON", false},
	}
	for _, role := range []string{"unassigned", "replica", "quarantined"} {
		for _, c := range loadCommands {
			for _, st := range states {
				t.Run(role+"/"+c.cmd+"/"+st.name, func(t *testing.T) {
					f := newLdFake(st.ro, st.sro, st.stRO, st.stSRO)
					f.channel = channelFor(c.cmd)
					r := newLdRig(t, role, f)
					resp := r.dispatch(c.cmd, c.params)
					if !resp.OK && resp.Error != nil && strings.Contains(resp.Error.Message, "tidak bisa dipastikan baca-saja") {
						t.Fatalf("%s refused by the load rule: %s", c.cmd, resp.Error.Message)
					}
					persists := f.persists()
					if !st.locks {
						if len(persists) != 0 {
							t.Errorf("an already locked server was sent %q", persists)
						}
						return
					}
					want := []string{"SET PERSIST super_read_only = ON", "SET PERSIST read_only = ON"}
					if len(persists) != 2 || persists[0] != want[0] || persists[1] != want[1] {
						t.Fatalf("lock statements = %q, want %q", persists, want)
					}
					log := f.logged()
					timeout := firstOf(log, "SET SESSION lock_wait_timeout = 10")
					lock := firstOf(log, "SET PERSIST super_read_only = ON")
					if timeout < 0 || timeout > lock {
						t.Errorf("the lock statement is not preceded by its lock_wait_timeout: %q", log)
					}
					for _, own := range []string{"CHANGE REPLICATION SOURCE", "START REPLICA", "STOP REPLICA"} {
						if i := firstOf(log, own); i >= 0 && i < lock {
							t.Errorf("%s was sent before the lock", own)
						}
					}
					if ro, sro, stRO, stSRO := f.flags(); !ro || !sro || stRO != "ON" || stSRO != "ON" {
						t.Errorf("flags after the rule = %v/%v stored %q/%q, want ON/ON stored ON/ON", ro, sro, stRO, stSRO)
					}
				})
			}
		}
	}
}

// refusal is the agent's text of a refused response.
func refusal(t *testing.T, resp proto.Response) string {
	t.Helper()
	if resp.OK || resp.Error == nil {
		t.Fatalf("response = %+v, want a refusal", resp)
	}
	return resp.Error.Message
}

func p430(cmd, cause, state, rest string) string {
	return fmt.Sprintf(wantP430Format, cmd, cause, state+" "+rest)
}

// TestLoadRuleP430EveryFormStateTrue: each of the four causes, with the
// state sentence matching the flags as re-read, the role sentence of the
// role and the exit paired with the cause, and nothing else sent.
func TestLoadRuleP430EveryFormStateTrue(t *testing.T) {
	boom := errors.New("kunci gagal")
	roleSentence := func(role, cmd string) string {
		if role == "unassigned" {
			if channelFor(cmd) { // a channel is evidence E3: the open is refused
				return wantRoleFormerReplica
			}
			return wantRoleUnassigned
		}
		return wantRoleReplica
	}
	for _, role := range []string{"unassigned", "replica", "quarantined"} {
		for _, c := range loadCommands {
			t.Run(role+"/"+c.cmd, func(t *testing.T) {
				// 1. the lock fails before anything landed: still writable.
				f := newLdFake(false, false, "OFF", "OFF")
				f.channel = channelFor(c.cmd)
				f.failStmt["SET PERSIST super_read_only = ON"] = boom
				r := newLdRig(t, role, f)
				got := refusal(t, r.dispatch(c.cmd, c.params))
				if !strings.HasPrefix(got, "perintah "+c.cmd+" ditolak: server ini tidak bisa dipastikan baca-saja") ||
					!strings.Contains(got, "(penguncian gagal: ") || !strings.Contains(got, "kunci gagal") ||
					!strings.Contains(got, fmt.Sprintf(wantStateOpen, "OFF", "OFF")+" "+wantExitLock) {
					t.Errorf("lock failed, nothing landed:\n%s", got)
				}
				if strings.Contains(got, wantRoleReplica) || strings.Contains(got, wantRoleUnassigned) {
					t.Errorf("a role sentence about read-only follows a server that still takes writes:\n%s", got)
				}
				assertNothingElse(t, f)

				// 2. super_read_only landed, read_only did not: locked now,
				// and its stored value locks it after a restart too.
				f = newLdFake(false, false, "OFF", "OFF")
				f.channel = channelFor(c.cmd)
				f.failStmt["SET PERSIST read_only = ON"] = boom
				r = newLdRig(t, role, f)
				got = refusal(t, r.dispatch(c.cmd, c.params))
				if !strings.Contains(got, "(penguncian gagal: ") ||
					!strings.Contains(got, fmt.Sprintf(wantStateNow, "ON", "ON")+" "+roleSentence(role, c.cmd)+" "+wantExitLock) {
					t.Errorf("lock failed after super_read_only landed:\n%s", got)
				}
				assertNothingElse(t, f)

				// 3. persisted_globals_load OFF and a block without
				// read_only: locked now, writable after a restart.
				f = newLdFake(false, false, "", "")
				f.channel = channelFor(c.cmd)
				f.globalsLoad = false
				r = newLdRig(t, role, f)
				exit := wantExitNotROReplica
				if role == "unassigned" {
					exit = wantExitNotROUnassigned
				}
				want := p430(c.cmd, wantCauseNotReadOnly, fmt.Sprintf(wantStateRestart, "ON", "ON"), roleSentence(role, c.cmd)+" "+exit)
				if got := refusal(t, r.dispatch(c.cmd, c.params)); got != want {
					t.Errorf("not read-only after a restart:\n%s\nwant\n%s", got, want)
				}
				assertNothingElse(t, f)

				// 4. the flags cannot be read.
				f = newLdFake(false, false, "OFF", "OFF")
				f.channel = channelFor(c.cmd)
				f.readErr = errors.New("baca gagal")
				r = newLdRig(t, role, f)
				want = p430(c.cmd, fmt.Sprintf(wantCauseUnread, "baca gagal"), fmt.Sprintf(wantStateUnread, "baca gagal"), wantExitUnread)
				if got := refusal(t, r.dispatch(c.cmd, c.params)); got != want {
					t.Errorf("unreadable:\n%s\nwant\n%s", got, want)
				}
				if len(f.persists()) != 0 {
					t.Errorf("flags that cannot be read were locked: %q", f.persists())
				}
			})
		}
	}
}

// assertNothingElse: nothing but the lock statements (and reads) was sent.
func assertNothingElse(t *testing.T, f *ldFake) {
	t.Helper()
	for _, q := range f.logged() {
		switch {
		case strings.HasPrefix(q, "SET PERSIST"), strings.HasPrefix(q, "SET SESSION lock_wait_timeout"),
			strings.HasPrefix(q, "KILL "), // the bounded helper's end of a statement that failed
			strings.HasPrefix(q, "SELECT"), strings.HasPrefix(q, "SHOW REPLICA STATUS"):
		// The leftover-marker read that dumpFrom and cloneFrom make first
		// (spec 6.4 I2, "nobody first"): two session settings that only
		// shape how this connection prints, and SHOW GRANTS of the
		// replication account. Nothing is written by it unless the marker
		// is a leftover -u one, which a fake with no such grant never shows.
		case q == "SET SESSION sql_quote_show_create=ON", q == "SET SESSION sql_mode=''",
			strings.HasPrefix(q, "SHOW GRANTS FOR "):
		default:
			t.Errorf("a refused command sent %q", q)
		}
	}
}

// holdLiftLock takes the lift lock file as another process (a root
// command) does, until the test ends.
func holdLiftLock(t *testing.T, path string) {
	t.Helper()
	f, err := mysql.OpenLiftLock(path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
}

// TestLoadRuleOtherLiftOpenP430: another job's lift, or a root command
// holding the lift lock file, means the flags are lifted on purpose: the
// agent locks nothing under it and refuses with the "pekerjaan atau
// perintah lain" form.
func TestLoadRuleOtherLiftOpenP430(t *testing.T) {
	for _, c := range loadCommands {
		t.Run(c.cmd, func(t *testing.T) {
			f := newLdFake(false, false, "OFF", "OFF")
			f.channel = channelFor(c.cmd)
			r := newLdRig(t, "replica", f)
			holdLiftLock(t, r.lift)
			want := p430(c.cmd, wantCauseOther, fmt.Sprintf(wantStateOpen, "OFF", "OFF"), wantExitOther)
			if got := refusal(t, r.dispatch(c.cmd, c.params)); got != want {
				t.Errorf("another lift open:\n%s\nwant\n%s", got, want)
			}
			if len(f.persists()) != 0 {
				t.Errorf("locked under another lift: %q", f.persists())
			}
			assertNothingElse(t, f)
		})
	}
}

// TestLoadRuleMasterUnchanged: on a master the five commands get the role
// refusal first and nothing is sent.
func TestLoadRuleMasterUnchanged(t *testing.T) {
	for _, c := range loadCommands {
		t.Run(c.cmd, func(t *testing.T) {
			f := newLdFake(false, false, "OFF", "OFF")
			f.channel = channelFor(c.cmd)
			r := newLdRig(t, "master", f)
			got := refusal(t, r.dispatch(c.cmd, c.params))
			if strings.Contains(got, "tidak bisa dipastikan baca-saja") {
				t.Errorf("a master got P430: %s", got)
			}
			if len(f.persists()) != 0 {
				t.Errorf("a master was locked: %q", f.persists())
			}
		})
	}
}

// TestConfigureReplicationClaimsE1First: the source pin is written before
// the first CHANGE REPLICATION SOURCE (spec 5.2a): a load that dies in
// the middle leaves the evidence, never a channel without it.
func TestConfigureReplicationClaimsE1First(t *testing.T) {
	f := newLdFake(true, true, "ON", "ON")
	r := newLdRig(t, "unassigned", f)
	pinAtChange := "(no CHANGE REPLICATION SOURCE was sent)"
	f.onExec = func(q string) {
		if strings.HasPrefix(q, "CHANGE REPLICATION SOURCE") {
			pinAtChange = pinFile(t, r.dir, mysql.SourceFile)
		}
	}
	if resp := r.dispatch("mysql.configureReplication", loadCommands[0].params); !resp.OK {
		t.Fatalf("configureReplication = %+v", resp.Error)
	}
	if pinAtChange != ldSrc {
		t.Errorf("source pin when CHANGE REPLICATION SOURCE was sent = %q, want %q", pinAtChange, ldSrc)
	}
	// A pin that already names the source stays as it is.
	f = newLdFake(true, true, "ON", "ON")
	r = newLdRig(t, "replica", f)
	if resp := r.dispatch("mysql.configureReplication", loadCommands[0].params); !resp.OK {
		t.Fatalf("configureReplication on a pinned replica = %+v", resp.Error)
	}
	if got := pinFile(t, r.dir, mysql.SourceFile); got != ldSrc {
		t.Errorf("source pin = %q", got)
	}
}

// TestLoadRuleHeldStartReplicaStoredOnly (n-1): a held server under a
// readable promote record is started through releaseHold, which refuses
// unless both flags read ON now (P161); the load rule there can only lock
// the stored values, and says so (P431, second form).
func TestLoadRuleHeldStartReplicaStoredOnly(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.rdb, "STOP REPLICA")
	if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: r.source, At: holdMarkerAt}); err != nil {
		t.Fatal(err)
	}
	if err := r.d.Pins().WriteHold(mysql.Hold{OldSource: r.source, At: holdMarkerAt, Cause: mysql.HoldCauseRestore}); err != nil {
		t.Fatal(err)
	}
	stored := func() map[string]string {
		rows, err := r.rdb.Query("SELECT VARIABLE_NAME, VARIABLE_VALUE FROM performance_schema.persisted_variables WHERE VARIABLE_NAME IN ('read_only','super_read_only')")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]string{}
		for rows.Next() {
			var k, v string
			if err := rows.Scan(&k, &v); err != nil {
				t.Fatal(err)
			}
			out[k] = strings.ToUpper(v)
		}
		return out
	}
	src := r.params(proto.PromoteEmergency).OldSource
	withSource := proto.StartReplicaParams{Source: &src}

	// ON/OFF now, stored OFF: releaseHold's P161 as today; no value is
	// stored by the load rule.
	execAll(t, r.rdb, "SET PERSIST_ONLY read_only = OFF", "SET PERSIST_ONLY super_read_only = OFF", "SET GLOBAL super_read_only = OFF")
	resp := r.dispatch("mysql.startReplica", withSource)
	wantText(t, "ON/OFF now", resp, fmt.Sprintf(p161, "read_only=ON, super_read_only=OFF"))
	if st := stored(); st["read_only"] != "OFF" || st["super_read_only"] != "OFF" {
		t.Errorf("stored after the refusal = %v, want OFF, OFF (P161 as today)", st)
	}
	if pinFile(t, r.dir, mysql.HoldFile) == "" {
		t.Error("the hold record went with a refused proof")
	}

	// ON/ON now, stored OFF: the stored values are locked and P431's
	// second form says so; the proof then goes on.
	execAll(t, r.rdb, "SET GLOBAL super_read_only = ON")
	rs := decode[proto.ReplicaStatus](t, r.dispatch("mysql.startReplica", withSource))
	if !rs.HoldReleased {
		t.Errorf("answer %+v; want the hold released", rs)
	}
	if want := fmt.Sprintf(wantP431Stored, "mysql.startReplica"); rs.Warning != want {
		t.Errorf("warning = %q, want\n%q", rs.Warning, want)
	}
	if st := stored(); st["read_only"] != "ON" || st["super_read_only"] != "ON" {
		t.Errorf("stored after the proof = %v, want ON, ON", st)
	}
}

// TestChannelCommandsListedOrNeedChannel (m-1): every function of the
// agent that sends CHANGE REPLICATION SOURCE or START REPLICA is
// classified: it is under one of the five commands of the load rule, or
// under a command that needs a channel that exists (and a channel exists
// only through configureReplication or evidence E3). A function that sends
// one of them and is not listed fails here: classify it before it ships.
func TestChannelCommandsListedOrNeedChannel(t *testing.T) {
	listed := map[string]string{
		// the five, or helpers only they (and the commands below) call
		"replication.go:sourceStatement":  "five: configureReplication; repoint needs a channel",
		"replication.go:startReplicaSent": "five: startReplica (StartReplica calls it)",
		"replication.go:startUntilSent":   "five: startUntil (StartUntil calls it)",
		"hold_release.go:releaseHold":     "five: startReplica on a held server",
		// need a channel that exists
		"replication.go:SetReplicationFilter":             "needs a channel (errNotReplica)",
		"repoint.go:repoint":                              "needs a channel and the replica role",
		"replication_account.go:changeReplicationAccount": "needs a channel and the replica role",
		// the promotion's own steps on a replica being promoted
		"promote.go:signHeldAfterRelay": "mysql.promote: replica role only, not a load",
		"promote.go:openWrites":         "mysql.promote: replica role only, not a load",
		"promote.go:applyRelayLog":      "mysql.promote: replica role only, not a load",
	}
	got := functionsSending(t, "CHANGE REPLICATION SOURCE", "START REPLICA")
	for fn := range got {
		if _, ok := listed[fn]; !ok {
			t.Errorf("%s sends CHANGE REPLICATION SOURCE or START REPLICA and is not classified", fn)
		}
	}
	for fn := range listed {
		if !got[fn] {
			t.Errorf("%s is classified but no longer sends them: update the list", fn)
		}
	}

	// The commands that need a channel refuse without one, sending neither.
	accountCA := newLdRig(t, "replica", newLdFake(true, true, "ON", "ON"))
	for _, c := range []struct {
		cmd    string
		params any
	}{
		{"mysql.setReplicationFilter", proto.ReplicationFilterParams{Databases: []string{"toko"}}},
		{"mysql.resetReplica", nil},
		{"mysql.repoint", proto.RepointParams{NewMaster: proto.PeerCred{Host: "10.0.0.2", Port: 3306, User: "dbpanel_cek", Password: "rahasia"},
			ReplUser: "dbpanel_r12_4fa19c03", ReplPassword: "rahasia"}},
		{"mysql.setReplicationAccount", accountParams(ldCA(t, accountCA))},
	} {
		f := newLdFake(true, true, "ON", "ON")
		r := newLdRig(t, "replica", f)
		if c.cmd == "mysql.setReplicationAccount" {
			r.h.dataDir = accountCA.h.dataDir
		}
		resp := r.dispatch(c.cmd, c.params)
		if c.cmd == "mysql.setReplicationAccount" {
			// The refusal is the missing channel's, not an earlier one.
			wantRefused(t, c.cmd+" without a channel", resp, proto.PhraseNoChannel)
		}
		for _, q := range f.logged() {
			if strings.HasPrefix(q, "CHANGE REPLICATION SOURCE") || strings.HasPrefix(q, "START REPLICA") {
				t.Errorf("%s on a server without a channel sent %q", c.cmd, q)
			}
		}
	}
}

// functionsSending lists, as "file:function", the functions of the agent's
// non-test sources that hold a string literal beginning with one of the
// statements.
func functionsSending(t *testing.T, statements ...string) map[string]bool {
	t.Helper()
	fset := token.NewFileSet()
	out := map[string]bool{}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range af.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ast.Inspect(fd, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				s, err := strconv.Unquote(lit.Value)
				if err != nil {
					return true
				}
				for _, st := range statements {
					if strings.HasPrefix(strings.TrimSpace(s), st) {
						out[path+":"+fd.Name.Name] = true
					}
				}
				return true
			})
		}
	}
	return out
}

// registryParams gives every registered command parameters that pass its own
// validation, so that the command reaches what it sends. A registered
// command with no entry fails TestEveryRegisteredCommandLoadsOnlyThroughTheRule:
// whoever adds a command adds its row, and a command with required
// parameters cannot be skipped by being refused for them.
func registryParams() map[string]any {
	m := map[string]any{
		"job.cancel": nil, "job.log": nil, "job.status": nil,
		"mysql.binlogTail": nil, "mysql.connections": nil, "mysql.holdCandidate": nil, "mysql.inventory": nil,
		"mysql.probeSource": nil, "mysql.rebuildApproval": nil, "mysql.recordReplicas": nil, "mysql.releaseRole": nil,
		"mysql.replicaAccounts": nil,
		"mysql.resetReplica":    nil, "mysql.restart": nil, "mysql.salvageList": nil, "mysql.status": nil,
		"mysql.stopReplica": nil, "mysql.tlsRequest": nil,
		"mysql.configure":            proto.ConfigureParams{Role: "replica"},
		"mysql.connect":              proto.ConnectParams{User: "root"},
		"mysql.createDumpUser":       proto.DumpUserParams{User: "dbpanel_dump_0123abcd", FromHost: "10.0.0.2", Password: "rahasia", RequireSSL: true},
		"mysql.ensureCheckAccount":   proto.EnsureCheckAccountParams{Password: "rahasia"},
		"mysql.dropDatabases":        proto.DropDatabasesParams{Databases: []string{"x"}},
		"mysql.ensureReplicaAccount": proto.EnsureReplicaAccountParams{Name: "dbpanel_r12_4fa19c03", Host: "10.0.0.2", Password: "rahasia"},
		"mysql.dropReplicaAccount":   proto.DropReplicaAccountParams{Name: "dbpanel_r12_4fa19c03"},
		"mysql.dropUser":             proto.DropUserParams{User: "dbpanel_dump_0123abcd", FromHost: "10.0.0.2"},
		"mysql.endRebuildApproval":   proto.EndRebuildApprovalParams{},
		"mysql.install":              proto.InstallParams{},
		"mysql.leftover":             proto.LeftoverParams{},
		"mysql.lockForPromote":       proto.LockForPromoteParams{},
		"mysql.preflight":            proto.PreflightParams{},
		"mysql.promote":              proto.PromoteParams{Mode: proto.PromotePlanned},
		"mysql.quarantine":           proto.QuarantineParams{},
		"mysql.repoint": proto.RepointParams{NewMaster: proto.PeerCred{Host: "10.0.0.2", Port: 3306, User: "dbpanel_cek", Password: "rahasia"},
			ReplUser: "dbpanel_r12_4fa19c03", ReplPassword: "rahasia"},
		// SSLCA is a file of the server's own directory: the rigs that send
		// this row replace it (ldCA).
		"mysql.setReplicationAccount": accountParams("/var/lib/mysql/dbpanel-tls/mysql-ca.crt"),
		"mysql.salvage":               proto.SalvageParams{},
		"mysql.salvageDelete":         proto.SalvageDeleteParams{},
		"mysql.salvageRead":           proto.SalvageReadParams{},
		"mysql.setReadOnly":           proto.ReadOnlyParams{On: false},
		"mysql.setReplicationFilter":  proto.ReplicationFilterParams{Databases: []string{"toko"}},
		"mysql.sweepDumpUsers":        proto.SweepDumpUsersParams{OlderThanSec: 3600},
		"mysql.tlsInstall":            proto.TLSInstallParams{},
		"mysql.testSourceLogin":       proto.TestSourceLoginParams{Source: proto.PeerCred{Host: "127.0.0.1", Port: 1, User: "dbpanel_cek", Password: "rahasia"}, CAPEM: selfSignedCAPEM()},
		"mysql.tlsTrust":              proto.TLSTrustParams{},
		"mysql.unlockPromote":         proto.UnlockPromoteParams{},
		"mysql.waitSynced":            proto.WaitSyncedParams{GTIDSet: "3e11fa47-71ca-11e1-9e33-c80aa9429562:1-5", TimeoutSec: 1},
	}
	for _, c := range loadCommands {
		m[c.cmd] = c.params
	}
	return m
}

// TestEveryRegisteredCommandLoadsOnlyThroughTheRule (review I-4, N-2):
// every registered command is sent, with parameters that pass its
// validation, to a writable non-master server whose fake MySQL logs every
// statement. A command that sends CHANGE REPLICATION SOURCE or START
// REPLICA must be one of the five, with the rule's lock before it, or be
// classified below as one that needs a channel. A registered command with
// no row in registryParams fails.
func TestEveryRegisteredCommandLoadsOnlyThroughTheRule(t *testing.T) {
	five := map[string]bool{}
	for _, c := range loadCommands {
		five[c.cmd] = true
	}
	needsChannel := map[string]string{
		"mysql.setReplicationFilter":  "needs a channel (errNotReplica)",
		"mysql.repoint":               "needs a channel and the replica role",
		"mysql.setReplicationAccount": "needs a channel and the replica role",
		"mysql.promote":               "replica role only, not a load",
		"mysql.lockForPromote":        "promote lock, not a load",
	}
	table := registryParams()
	probe := newLdRig(t, "unassigned", newLdFake(false, false, "OFF", "OFF"))
	names := probe.reg.Names()
	if len(names) < 20 {
		t.Fatalf("only %d commands registered", len(names))
	}
	registered := map[string]bool{}
	for _, cmd := range names {
		registered[cmd] = true
		if _, ok := table[cmd]; !ok {
			t.Errorf("%s is registered without parameters in registryParams: add its row", cmd)
		}
	}
	for cmd := range table {
		if !registered[cmd] {
			t.Errorf("registryParams has a row for %s, which is not registered", cmd)
		}
	}
	if t.Failed() {
		return
	}
	for _, role := range []string{"unassigned", "replica"} {
		for _, cmd := range names {
			if strings.HasPrefix(cmd, "job.") || cmd == "mysql.restart" || cmd == "mysql.waitSynced" {
				continue // no statements of a load; restart needs a real host
			}
			t.Run(role+"/"+cmd, func(t *testing.T) {
				f := newLdFake(false, false, "OFF", "OFF")
				f.channel = true
				r := newLdRig(t, role, f)
				params := table[cmd]
				if cmd == "mysql.setReplicationAccount" {
					params = accountParams(ldCA(t, r))
				}
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				resp := r.reg.Dispatch(ctx, proto.Request{ID: "1", Cmd: cmd, Params: mustJSON(t, verified(t, r.h, params))})
				if resp.OK && (cmd == "mysql.dumpFrom" || cmd == "mysql.cloneFrom") {
					select {
					case <-r.ev.done:
					case <-time.After(20 * time.Second):
					}
				}
				log := f.logged()
				lock := firstOf(log, "SET PERSIST super_read_only = ON")
				for _, own := range []string{"CHANGE REPLICATION SOURCE", "START REPLICA"} {
					i := firstOf(log, own)
					if i < 0 {
						continue
					}
					switch {
					case five[cmd]:
						if lock < 0 || lock > i {
							t.Errorf("%s sent %s before the rule's lock: %q", cmd, own, log)
						}
					case needsChannel[cmd] != "":
					default:
						t.Errorf("%s sent %s and is neither one of the five nor classified as needing a channel", cmd, own)
					}
				}
			})
		}
	}
}

// TestLoadFunctionsCalledOnlyFromClassifiedPaths (N-2): the functions that
// send a load's statements without the rule (StartReplica, StartUntil,
// ConfigureReplication and the helpers under them, releaseHold) are called
// only from the paths below, in every package of the repository. A new
// caller fails here until it is classified.
func TestLoadFunctionsCalledOnlyFromClassifiedPaths(t *testing.T) {
	targets := map[string]bool{"StartReplica": true, "StartUntil": true, "ConfigureReplication": true,
		"startReplicaSent": true, "startUntilSent": true, "releaseHold": true}
	allowed := map[string]string{
		"internal/agent/drivers/mysql/replication.go:registerReplication": "the handlers of configureReplication, startReplica (also held), startUntil: they run the rule",
		"internal/agent/drivers/mysql/replication.go:StartReplica":        "the exported wrapper of startReplicaSent",
		"internal/agent/drivers/mysql/replication.go:StartUntil":          "the exported wrapper of startUntilSent",
		"internal/agent/drivers/mysql/repoint.go:repoint":                 "needs a channel and the replica role; runs under promoteMu, outside the rule",
	}
	root := "../../../.."
	fset := token.NewFileSet()
	seen := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == ".superpowers" || d.Name() == "node_modules" || d.Name() == "graphify-out") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		af, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		for _, decl := range af.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				name := ""
				inPkg := strings.HasPrefix(filepath.ToSlash(rel), "internal/agent/drivers/mysql/")
				switch f := call.Fun.(type) {
				case *ast.Ident:
					name = f.Name
				case *ast.SelectorExpr:
					// Elsewhere, only a call through the driver's package
					// name counts (the panel has methods of the same names).
					if x, ok := f.X.(*ast.Ident); inPkg || ok && x.Name == "mysql" {
						name = f.Sel.Name
					}
				}
				if !targets[name] || !inPkg && name == "" {
					return true
				}
				key := rel + ":" + fd.Name.Name
				seen[key] = true
				if _, ok := allowed[key]; !ok {
					t.Errorf("%s calls %s and is not classified: it must run the load rule first, or need a channel", key, name)
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for key := range allowed {
		if !seen[key] {
			t.Errorf("%s is classified but no longer calls them: update the list", key)
		}
	}
}
