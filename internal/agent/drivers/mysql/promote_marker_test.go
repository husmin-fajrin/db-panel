package mysql_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

const (
	testUUID  = "0123456789abcdef0123456789abcdef"
	testNonce = "fedcba9876543210"
)

func TestLockMarkerNameShape(t *testing.T) {
	name := mysql.LockMarkerName(testUUID, testNonce, 0x0a1b2c3d)
	if len(name) != 62 {
		t.Fatalf("len = %d, want 62: %s", len(name), name)
	}
	if want := "dbp-" + testUUID + "-" + testNonce + "-0a1b2c3d"; name != want {
		t.Fatalf("name = %s, want %s", name, want)
	}
	m, err := mysql.ParseMarkerGrants([]string{"GRANT SELECT ON `" + name + "`.* TO `dbpanel_repl`@`%`"})
	if err != nil {
		t.Fatal(err)
	}
	if m.Kind != mysql.MarkerLock || m.UUID != testUUID || m.Nonce != testNonce || m.Boot != 0x0a1b2c3d {
		t.Fatalf("round trip = %+v", m)
	}
	short := mysql.LockMarkerName(testUUID, testNonce, 1)
	if short[len(short)-8:] != "00000001" {
		t.Fatalf("boot not zero padded: %s", short)
	}
}

func TestNewLockNonceShape(t *testing.T) {
	re := regexp.MustCompile(`^[0-9a-f]{16}$`)
	a, err := mysql.NewLockNonce()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := mysql.NewLockNonce()
	if !re.MatchString(a) || !re.MatchString(b) || a == b {
		t.Fatalf("nonces %q %q", a, b)
	}
}

func TestParseMarkerGrants(t *testing.T) {
	lock := mysql.LockMarkerName(testUUID, testNonce, 77)
	g := func(s string) string { return "GRANT SELECT ON `" + s + "`.* TO `dbpanel_repl`@`%`" }
	usage := "GRANT USAGE ON *.* TO `dbpanel_repl`@`%`"
	repl := "GRANT REPLICATION SLAVE, REPLICATION CLIENT ON *.* TO `dbpanel_repl`@`%`"
	other := "GRANT SELECT ON `appdb`.* TO `dbpanel_repl`@`%`"

	ok := []struct {
		label string
		lines []string
		kind  mysql.PromoteMarker
	}{
		{"absent", nil, mysql.PromoteMarker{}},
		{"absent with other grants", []string{usage, repl, other}, mysql.PromoteMarker{}},
		{"lock", []string{usage, g(lock), repl}, mysql.PromoteMarker{Kind: mysql.MarkerLock, UUID: testUUID, Nonce: testNonce, Boot: 77}},
		{"nobody", []string{usage, g("dbp-nobody")}, mysql.PromoteMarker{Kind: mysql.MarkerNobody}},
		{"host with dbp-", []string{"GRANT USAGE ON *.* TO `dbpanel_repl`@`dbp-db2.internal`", "GRANT SELECT ON `appdb`.* TO `dbpanel_repl`@`dbp-db2.internal`"}, mysql.PromoteMarker{}},
		{"role named dbp-x", []string{"GRANT `dbp-x`@`%` TO `dbpanel_repl`@`%`"}, mysql.PromoteMarker{}},
		{"schema appdbp-x", []string{"GRANT SELECT ON `appdbp-x`.* TO `dbpanel_repl`@`%`"}, mysql.PromoteMarker{}},
		{"schema with ON and TO and dbp-", []string{"GRANT SELECT ON `a dbp- TO b`.* TO `dbpanel_repl`@`%`"}, mysql.PromoteMarker{}},
		{"routine of other schema, other name", []string{"GRANT EXECUTE ON PROCEDURE `appdb`.`p` TO `dbpanel_repl`@`dbp-h`"}, mysql.PromoteMarker{}},
		{"double quotes", []string{`GRANT SELECT ON "` + lock + `".* TO "dbpanel_repl"@"%"`},
			mysql.PromoteMarker{Kind: mysql.MarkerLock, UUID: testUUID, Nonce: testNonce, Boot: 77}},
	}
	for _, c := range ok {
		got, err := mysql.ParseMarkerGrants(c.lines)
		if err != nil || got != c.kind {
			t.Errorf("%s: got %+v, %v; want %+v", c.label, got, err, c.kind)
		}
	}

	bad := map[string][]string{
		"two locks":            {g(lock), g(mysql.LockMarkerName(testUUID, "0000000000000000", 77))},
		"lock and nobody":      {g(lock), g("dbp-nobody")},
		"same twice":           {g("dbp-nobody"), g("dbp-nobody")},
		"dbp-xyz":              {g("dbp-xyz")},
		"uppercase uuid":       {g("dbp-" + strings.ToUpper(testUUID) + "-" + testNonce + "-0000004d")},
		"uppercase nonce":      {g("dbp-" + testUUID + "-" + strings.ToUpper(testNonce) + "-0000004d")},
		"uppercase boot":       {g("dbp-" + testUUID + "-" + testNonce + "-0000004D")},
		"15 hex nonce":         {g("dbp-" + testUUID + "-" + testNonce[:15] + "-0000004d")},
		"7 hex boot":           {g("dbp-" + testUUID + "-" + testNonce + "-000004d")},
		"nobody suffix":        {g("dbp-nobody2")},
		"bare prefix":          {g("dbp-")},
		"routine level":        {"GRANT EXECUTE ON PROCEDURE `dbp-x`.`p` TO `dbpanel_repl`@`%`"},
		"function level":       {"GRANT EXECUTE ON FUNCTION `dbp-nobody`.`f` TO `dbpanel_repl`@`%`"},
		"routine named dbp-":   {"GRANT EXECUTE ON PROCEDURE `appdb`.`dbp-p` TO `dbpanel_repl`@`%`"},
		"table named dbp-":     {"GRANT SELECT ON `appdb`.`dbp-t` TO `dbpanel_repl`@`%`"},
		"table of dbp- schema": {"GRANT SELECT ON TABLE `dbp-nobody`.`t` TO `dbpanel_repl`@`%`"},
		"unquoted":             {"GRANT SELECT ON dbp-nobody.* TO dbpanel_repl@%"},
		"table level only":     {"GRANT SELECT ON `dbp-nobody`.`t` TO `dbpanel_repl`@`%`"},
	}
	for label, lines := range bad {
		if got, err := mysql.ParseMarkerGrants(lines); err == nil {
			t.Errorf("%s: no error, got %+v", label, got)
		}
	}
}

func TestSameBoot(t *testing.T) {
	for _, c := range []struct {
		a, b int64
		want bool
	}{
		{100, 100, true}, {100, 102, true}, {102, 100, true}, {100, 98, true},
		{100, 103, false}, {103, 100, false}, {100, 97, false}, {0, 0, true},
	} {
		if got := mysql.SameBoot(c.a, c.b); got != c.want {
			t.Errorf("sameBoot(%d, %d) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

// ---- a fake MySQL for markPromote ----

// fakeMy is a scripted MySQL: global flags, the account's host rows and
// the grant lines of each host. It records every statement in order.
type fakeMy struct {
	mu             sync.Mutex
	ro, sro        bool
	hosts          []string
	grants         map[string][]string // host -> grant lines (backtick form)
	stmts          []string
	failGrant      error  // returned by every GRANT ... dbp- statement
	skipHost       string // a GRANT on this host is accepted but does nothing
	grantFailHost  string // a GRANT on this host fails with 1205
	revokeFailHost string // a REVOKE on this host fails with 1205
	putBackFail    error  // returned by SET GLOBAL super_read_only = ON
	orphanRows     int    // rows of mysql.db for dbpanel_repl on a dbp- schema
}

func newFakeMy(sro bool, hosts ...string) *fakeMy {
	f := &fakeMy{ro: sro, sro: sro, hosts: hosts, grants: map[string][]string{}}
	for _, h := range hosts {
		f.grants[h] = []string{"GRANT USAGE ON *.* TO `dbpanel_repl`@`" + h + "`"}
	}
	return f
}

func (f *fakeMy) log() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.stmts...)
}

func (f *fakeMy) index(prefix string, from int) int {
	l := f.log()
	for i := from; i < len(l); i++ {
		if strings.HasPrefix(l[i], prefix) {
			return i
		}
	}
	return -1
}

func (f *fakeMy) count(prefix string) int {
	n := 0
	for _, s := range f.log() {
		if strings.HasPrefix(s, prefix) {
			n++
		}
	}
	return n
}

type fakeConnector struct{ f *fakeMy }

func (c fakeConnector) Connect(context.Context) (driver.Conn, error) { return &fakeConn{f: c.f}, nil }
func (c fakeConnector) Driver() driver.Driver                        { return nil }

type fakeConn struct{ f *fakeMy }

func (c *fakeConn) Prepare(string) (driver.Stmt, error) {
	return nil, fmt.Errorf("prepare unsupported")
}
func (c *fakeConn) Close() error              { return nil }
func (c *fakeConn) Begin() (driver.Tx, error) { return nil, fmt.Errorf("tx unsupported") }

var (
	reGrantOn  = regexp.MustCompile("^GRANT SELECT ON `([^`]+)`\\.\\* TO 'dbpanel_repl'@'([^']*)'$")
	reRevokeOn = regexp.MustCompile("^REVOKE ALL PRIVILEGES ON `([^`]+)`\\.\\* FROM 'dbpanel_repl'@'([^']*)'$")
	reShow     = regexp.MustCompile("^SHOW GRANTS FOR 'dbpanel_repl'@'([^']*)'$")
)

func (c *fakeConn) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	f := c.f
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stmts = append(f.stmts, q)
	switch {
	case q == "SET GLOBAL super_read_only = OFF":
		f.sro = false
	case q == "SET GLOBAL super_read_only = ON":
		if f.putBackFail != nil {
			return nil, f.putBackFail
		}
		f.sro, f.ro = true, true
	case strings.HasPrefix(q, "DELETE FROM mysql.db WHERE User"):
		if f.sro {
			return nil, &gomysql.MySQLError{Number: 1290, Message: "running with --super-read-only"}
		}
		f.orphanRows = 0
	case reGrantOn.MatchString(q):
		m := reGrantOn.FindStringSubmatch(q)
		if f.failGrant != nil {
			return nil, f.failGrant
		}
		if f.sro {
			return nil, &gomysql.MySQLError{Number: 1290, Message: "running with --super-read-only"}
		}
		if f.grantFailHost == m[2] {
			return nil, &gomysql.MySQLError{Number: 1205, Message: "Lock wait timeout exceeded"}
		}
		line := "GRANT SELECT ON `" + m[1] + "`.* TO `dbpanel_repl`@`" + m[2] + "`"
		if m[2] != f.skipHost && !slices.Contains(f.grants[m[2]], line) {
			f.grants[m[2]] = append(f.grants[m[2]], line)
		}
	case reRevokeOn.MatchString(q):
		m := reRevokeOn.FindStringSubmatch(q)
		if f.sro {
			return nil, &gomysql.MySQLError{Number: 1290, Message: "running with --super-read-only"}
		}
		if f.revokeFailHost == m[2] {
			return nil, &gomysql.MySQLError{Number: 1205, Message: "Lock wait timeout exceeded"}
		}
		var keep []string
		for _, l := range f.grants[m[2]] {
			if !strings.Contains(l, "`"+m[1]+"`") {
				keep = append(keep, l)
			}
		}
		f.grants[m[2]] = keep
	}
	return driver.RowsAffected(0), nil
}

type fakeRows struct {
	cols []string
	rows [][]driver.Value
	i    int
}

func (r *fakeRows) Columns() []string { return r.cols }
func (r *fakeRows) Close() error      { return nil }
func (r *fakeRows) Next(dest []driver.Value) error {
	if r.i >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.i])
	r.i++
	return nil
}

func (c *fakeConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	f := c.f
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stmts = append(f.stmts, q)
	b := func(v bool) int64 {
		if v {
			return 1
		}
		return 0
	}
	switch {
	case q == mysql.OwnIDQuery:
		return &fakeRows{cols: []string{"id", "uuid", "boot"}, rows: [][]driver.Value{{int64(100), "fake-uuid", int64(1000)}}}, nil
	case strings.HasPrefix(q, "SELECT COUNT(*) FROM mysql."):
		n := 0
		if strings.HasPrefix(q, "SELECT COUNT(*) FROM mysql.db ") {
			n = f.orphanRows
		}
		return &fakeRows{cols: []string{"n"}, rows: [][]driver.Value{{int64(n)}}}, nil
	case strings.HasPrefix(q, "SELECT COMMAND FROM information_schema.PROCESSLIST"):
		return &fakeRows{cols: []string{"c"}}, nil // the thread is gone
	case strings.HasPrefix(q, "SELECT @@GLOBAL.read_only, @@GLOBAL.super_read_only"):
		return &fakeRows{cols: []string{"a", "b"}, rows: [][]driver.Value{{b(f.ro), b(f.sro)}}}, nil
	case strings.HasPrefix(q, "SELECT @@GLOBAL.super_read_only"):
		return &fakeRows{cols: []string{"a"}, rows: [][]driver.Value{{b(f.sro)}}}, nil
	case strings.HasPrefix(q, "SELECT host FROM mysql.user"):
		r := &fakeRows{cols: []string{"host"}}
		for _, h := range f.hosts {
			r.rows = append(r.rows, []driver.Value{[]byte(h)})
		}
		return r, nil
	case reShow.MatchString(q):
		h := reShow.FindStringSubmatch(q)[1]
		r := &fakeRows{cols: []string{"g"}}
		for _, l := range f.grants[h] {
			r.rows = append(r.rows, []driver.Value{[]byte(l)})
		}
		return r, nil
	}
	return nil, fmt.Errorf("fake: unexpected query %q", q)
}

func fakeDB(t *testing.T, f *fakeMy) *sql.DB {
	t.Helper()
	db := sql.OpenDB(fakeConnector{f})
	t.Cleanup(func() { db.Close() })
	return db
}

func TestMarkPromoteLiftsOnlyThroughGate(t *testing.T) {
	name := mysql.LockMarkerName(testUUID, testNonce, 5)
	old := mysql.LockMarkerName(testUUID, "1111111111111111", 5)

	t.Run("super_read_only OFF: no lift", func(t *testing.T) {
		f := newFakeMy(false, "%", "10.9.9.9")
		f.grants["%"] = append(f.grants["%"], "GRANT SELECT ON `"+old+"`.* TO `dbpanel_repl`@`%`")
		db := fakeDB(t, f)
		g := mysql.NewLiftGate(lockPath(t))
		if err := mysql.MarkPromote(context.Background(), db, g, name, (&liftLog{}).logf); err != nil {
			t.Fatal(err)
		}
		if n := f.count("SET GLOBAL super_read_only"); n != 0 {
			t.Fatalf("lift statements = %d, want 0: %q", n, f.log())
		}
		for _, h := range []string{"%", "10.9.9.9"} {
			if m := markerOf(t, f.grants[h]); m != name {
				t.Errorf("host %s marker = %q, want %s", h, m, name)
			}
		}
	})

	t.Run("super_read_only ON: one lift around every statement", func(t *testing.T) {
		f := newFakeMy(true, "%", "10.9.9.9")
		f.grants["%"] = append(f.grants["%"], "GRANT SELECT ON `"+old+"`.* TO `dbpanel_repl`@`%`")
		db := fakeDB(t, f)
		g := mysql.NewLiftGate(lockPath(t))
		if err := mysql.MarkPromote(context.Background(), db, g, name, (&liftLog{}).logf); err != nil {
			t.Fatal(err)
		}
		if n := f.count("SET GLOBAL super_read_only = OFF"); n != 1 {
			t.Fatalf("OFF statements = %d, want 1: %q", n, f.log())
		}
		off := f.index("SET GLOBAL super_read_only = OFF", 0)
		on := f.index("SET GLOBAL super_read_only = ON", off)
		if on < 0 {
			t.Fatalf("super_read_only not put back: %q", f.log())
		}
		bin := f.index("SET SESSION sql_log_bin", 0)
		g1 := f.index("GRANT SELECT ON `"+name, 0)
		g2 := f.index("GRANT SELECT ON `"+name, g1+1)
		rev := f.index("REVOKE ", g2)
		reread := f.index("SHOW GRANTS FOR", rev)
		if !(bin >= 0 && bin < g1 && g1 < g2 && g2 < rev && rev < reread) {
			t.Fatalf("order wrong: bin=%d grants=%d,%d rev=%d reread=%d\n%q", bin, g1, g2, rev, reread, f.log())
		}
		if first := f.index("REVOKE ", 0); first != rev {
			t.Fatalf("a REVOKE (%d) before the last GRANT (%d)", first, g2)
		}
		if !(off < g1 && reread < on) {
			t.Fatalf("statements outside the hold: off=%d grant=%d reread=%d on=%d", off, g1, reread, on)
		}
		if got := f.log()[bin]; got != "SET SESSION sql_log_bin=0" {
			t.Errorf("first session statement = %q", got)
		}
		// The marker session's own timeouts are set once; each lifted
		// GRANT and REVOKE then carries the lifted bound (2 s, S1).
		if f.count("SET SESSION max_execution_time") != 1 {
			t.Errorf("session timeouts not set once: %q", f.log())
		}
		for _, i := range []int{g1, g2, rev} {
			if j := slices.Index(f.log()[:i], "SET SESSION lock_wait_timeout = 2"); j < off {
				t.Errorf("statement %q has no lifted bound before it: %q", f.log()[i], f.log())
			}
		}
		if !f.sro {
			t.Error("super_read_only not ON after the mark")
		}
		release, free := g.TryGuard()
		release()
		if !free {
			t.Error("lift still held after the mark")
		}
	})

	t.Run("a malformed name is refused before any statement", func(t *testing.T) {
		f := newFakeMy(true, "%")
		err := mysql.MarkPromote(context.Background(), fakeDB(t, f), mysql.NewLiftGate(lockPath(t)), "dbp-x`; DROP", (&liftLog{}).logf)
		if err == nil || len(f.log()) != 0 {
			t.Fatalf("err = %v, statements = %q", err, f.log())
		}
	})
}

// markerOf returns the dbp- schema of lines, or "".
func markerOf(t *testing.T, lines []string) string {
	t.Helper()
	var out []string
	for _, l := range lines {
		if i := strings.Index(l, "`dbp-"); i >= 0 {
			out = append(out, l[i+1:i+1+strings.Index(l[i+1:], "`")])
		}
	}
	if len(out) > 1 {
		t.Fatalf("several markers: %q", out)
	}
	if len(out) == 0 {
		return ""
	}
	return out[0]
}

func TestMarkPromoteTimesOutAndReleases(t *testing.T) {
	f := newFakeMy(true, "%", "10.9.9.9")
	f.failGrant = &gomysql.MySQLError{Number: 1205, Message: "Lock wait timeout exceeded; try restarting transaction"}
	db := fakeDB(t, f)
	g := mysql.NewLiftGate(lockPath(t))
	err := mysql.MarkPromote(context.Background(), db, g, mysql.NobodyMarker, (&liftLog{}).logf)
	if err == nil || !strings.Contains(err.Error(), "1205") {
		t.Fatalf("err = %v, want the lock wait timeout", err)
	}
	if f.index("SET GLOBAL super_read_only = ON", 0) < 0 || !f.sro {
		t.Errorf("super_read_only not put back after the failure: %q", f.log())
	}
	release, free := g.TryGuard()
	release()
	if !free {
		t.Error("lift hold not released after a failed GRANT")
	}
}

func TestMarkPromoteVerifiesEveryHost(t *testing.T) {
	f := newFakeMy(false, "%", "10.9.9.9")
	f.skipHost = "10.9.9.9" // GRANT answers OK but the row shows no marker
	err := mysql.MarkPromote(context.Background(), fakeDB(t, f), mysql.NewLiftGate(lockPath(t)), mysql.NobodyMarker, (&liftLog{}).logf)
	if err == nil || !strings.Contains(err.Error(), "10.9.9.9") {
		t.Fatalf("err = %v, want a refusal naming the host", err)
	}
}

func TestReadOwnMarkerDifferingRowsIsError(t *testing.T) {
	f := newFakeMy(false, "%", "10.9.9.9")
	db := fakeDB(t, f)
	if m, err := mysql.ReadOwnMarker(context.Background(), db); err != nil || m.Kind != mysql.MarkerAbsent {
		t.Fatalf("absent: %+v, %v", m, err)
	}
	f.grants["%"] = append(f.grants["%"], "GRANT SELECT ON `dbp-nobody`.* TO `dbpanel_repl`@`%`")
	if m, err := mysql.ReadOwnMarker(context.Background(), db); err == nil {
		t.Fatalf("rows differ but no error: %+v", m)
	}
	f.grants["10.9.9.9"] = append(f.grants["10.9.9.9"], "GRANT SELECT ON `dbp-nobody`.* TO `dbpanel_repl`@`10.9.9.9`")
	if m, err := mysql.ReadOwnMarker(context.Background(), db); err != nil || m.Kind != mysql.MarkerNobody {
		t.Fatalf("both rows nobody: %+v, %v", m, err)
	}
}

// ---- real mysqld ----

func sessionBinlog(t *testing.T, db *sql.DB) int {
	t.Helper()
	var v int
	if err := db.QueryRow("SELECT @@session.sql_log_bin").Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestMarkPromoteReal(t *testing.T) {
	r := newMarkerRig(t) // dbpanel_repl on '%' and '10.9.9.9'
	ctx := context.Background()
	r.root.SetMaxOpenConns(4)
	g := mysql.NewLiftGate(lockPath(t))
	repl := r.asUser(t, "dbpanel_repl", replPassword)
	session := []string{"SET SESSION sql_quote_show_create=ON", "SET SESSION sql_mode=''"}

	gtid := func() string {
		var s string
		if err := r.root.QueryRow("SELECT @@GLOBAL.gtid_executed").Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	agree := func(label, want string) {
		t.Helper()
		lines := grantLines(t, repl, session...)
		var got []string
		for _, l := range lines {
			if strings.Contains(l, "`dbp-") {
				got = append(got, l)
			}
		}
		if len(got) != 1 || !strings.Contains(got[0], "ON `"+want+"`.*") {
			t.Fatalf("%s: dbpanel_repl SHOW GRANTS marker lines = %q, want %s", label, got, want)
		}
		m, err := mysql.ReadOwnMarker(ctx, r.root)
		if err != nil {
			t.Fatalf("%s: readOwnMarker: %v", label, err)
		}
		parsed, err := mysql.ParseMarkerGrants(got)
		if err != nil || parsed != m {
			t.Fatalf("%s: readOwnMarker %+v, repl's own grants parse to %+v (%v)", label, m, parsed, err)
		}
		if n := sessionBinlog(t, r.root); n != 1 {
			t.Fatalf("%s: a pooled connection kept sql_log_bin=%d", label, n)
		}
	}

	before := gtid()
	if m, err := mysql.ReadOwnMarker(ctx, r.root); err != nil || m.Kind != mysql.MarkerAbsent {
		t.Fatalf("before: %+v, %v", m, err)
	}

	// 0. the dedicated connection is discarded: on a pool of one, the
	// next query runs on a new connection with sql_log_bin back at 1.
	one := rootDB(t, r.inst)
	one.SetMaxOpenConns(1)
	var idBefore int64
	if err := one.QueryRow("SELECT CONNECTION_ID()").Scan(&idBefore); err != nil {
		t.Fatal(err)
	}
	if err := mysql.MarkPromote(ctx, one, g, mysql.NobodyMarker, (&liftLog{}).logf); err != nil {
		t.Fatal(err)
	}
	var idAfter int64
	var bin int
	if err := one.QueryRow("SELECT CONNECTION_ID(), @@session.sql_log_bin").Scan(&idAfter, &bin); err != nil {
		t.Fatal(err)
	}
	if bin != 1 || idAfter == idBefore {
		t.Fatalf("pool of one: sql_log_bin=%d, connection %d -> %d; the marker connection was not discarded", bin, idBefore, idAfter)
	}
	execAll(t, r.root, "REVOKE ALL PRIVILEGES ON `"+mysql.NobodyMarker+"`.* FROM dbpanel_repl@'%'", "REVOKE ALL PRIVILEGES ON `"+mysql.NobodyMarker+"`.* FROM dbpanel_repl@'10.9.9.9'")

	before = gtid() // the cleanup above is binlogged; measure from here

	// 1. a lock marker on a writable instance
	nonce, err := mysql.NewLockNonce()
	if err != nil {
		t.Fatal(err)
	}
	lock := mysql.LockMarkerName(testUUID, nonce, time.Now().Unix())
	if err := mysql.MarkPromote(ctx, r.root, g, lock, (&liftLog{}).logf); err != nil {
		t.Fatal(err)
	}
	agree("lock", lock)
	if got := gtid(); got != before {
		t.Fatalf("gtid_executed moved by the lock marker: %q -> %q", before, got)
	}

	// 2. dbp-nobody under super_read_only=ON, through the real gate
	execAll(t, r.root, "SET GLOBAL super_read_only = ON")
	if err := mysql.MarkPromote(ctx, r.root, g, mysql.NobodyMarker, (&liftLog{}).logf); err != nil {
		t.Fatal(err)
	}
	if got := flags(t, r.root); got != "1 1" {
		t.Fatalf("flags after = %s, want 1 1", got)
	}
	agree("nobody", mysql.NobodyMarker)
	if got := gtid(); got != before {
		t.Fatalf("gtid_executed moved by dbp-nobody: %q -> %q", before, got)
	}
	release, free := g.TryGuard()
	release()
	if !free {
		t.Error("lift hold left open")
	}

	// 3. a second marker under ON replaces the first (one marker only)
	lock2 := mysql.LockMarkerName(testUUID, testNonce, 1234)
	if err := mysql.MarkPromote(ctx, r.root, g, lock2, (&liftLog{}).logf); err != nil {
		t.Fatal(err)
	}
	agree("lock2", lock2)
}

func TestBootEpochStableWithinTwoSeconds(t *testing.T) {
	r := newMarkerRig(t)
	ctx := context.Background()
	repl := r.asUser(t, "dbpanel_repl", replPassword)
	conn, err := repl.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	first, err := mysql.ReadBootEpoch(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	if now := time.Now().Unix(); first < now-3600 || first > now {
		t.Fatalf("boot epoch %d is not between an hour ago and now (%d)", first, now)
	}
	for i := 0; i < 6; i++ {
		time.Sleep(500 * time.Millisecond)
		got, err := mysql.ReadBootEpoch(ctx, conn)
		if err != nil {
			t.Fatal(err)
		}
		if !mysql.SameBoot(first, got) {
			t.Fatalf("read %d: boot epoch %d vs first %d differ by more than 2 s", i, got, first)
		}
	}
}

// readIsError asserts readOwnMarker over the fake says "unreadable".
func readIsError(t *testing.T, label string, f *fakeMy) {
	t.Helper()
	m, err := mysql.ReadOwnMarker(context.Background(), fakeDB(t, f))
	if err == nil {
		t.Fatalf("%s: readOwnMarker = %+v with no error; want unreadable", label, m)
	}
}

func TestMarkPromoteNeverLeavesNoMarker(t *testing.T) {
	old := mysql.LockMarkerName(testUUID, "1111111111111111", 5)
	oldLine := func(h string) string { return "GRANT SELECT ON `" + old + "`.* TO `dbpanel_repl`@`" + h + "`" }
	withOld := func() *fakeMy {
		f := newFakeMy(false, "%", "10.9.9.9")
		for _, h := range f.hosts {
			f.grants[h] = append(f.grants[h], oldLine(h))
		}
		return f
	}
	run := func(f *fakeMy) error {
		return mysql.MarkPromote(context.Background(), fakeDB(t, f), mysql.NewLiftGate(lockPath(t)), mysql.NobodyMarker, (&liftLog{}).logf)
	}

	t.Run("first GRANT fails: the old marker stays", func(t *testing.T) {
		f := withOld()
		f.grantFailHost = "%"
		if err := run(f); err == nil {
			t.Fatal("no error")
		}
		m, err := mysql.ReadOwnMarker(context.Background(), fakeDB(t, f))
		if err != nil || m.Kind != mysql.MarkerLock {
			t.Fatalf("after: %+v, %v; want the old lock marker", m, err)
		}
		if f.count("REVOKE ") != 0 {
			t.Errorf("REVOKE sent before the GRANTs finished: %q", f.log())
		}
	})
	t.Run("second GRANT fails: unreadable", func(t *testing.T) {
		f := withOld()
		f.grantFailHost = "10.9.9.9"
		if err := run(f); err == nil {
			t.Fatal("no error")
		}
		readIsError(t, "second GRANT fails", f)
	})
	t.Run("GRANT done, REVOKE fails: two markers", func(t *testing.T) {
		f := withOld()
		f.revokeFailHost = "%"
		if err := run(f); err == nil {
			t.Fatal("no error")
		}
		readIsError(t, "REVOKE fails on the first row", f)
	})
	t.Run("partial REVOKE: unreadable", func(t *testing.T) {
		f := withOld()
		f.revokeFailHost = "10.9.9.9"
		if err := run(f); err == nil {
			t.Fatal("no error")
		}
		readIsError(t, "REVOKE fails on the second row", f)
	})
	t.Run("same name again is idempotent", func(t *testing.T) {
		f := newFakeMy(false, "%", "10.9.9.9")
		if err := run(f); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		f.stmts = nil
		f.mu.Unlock()
		if err := run(f); err != nil {
			t.Fatal(err)
		}
		if f.count("REVOKE ") != 0 {
			t.Errorf("REVOKE on a rewrite of the same name: %q", f.log())
		}
		m, err := mysql.ReadOwnMarker(context.Background(), fakeDB(t, f))
		if err != nil || m.Kind != mysql.MarkerNobody {
			t.Fatalf("after: %+v, %v", m, err)
		}
	})
	t.Run("a routine-level dbp- grant is unreadable and blocks the write", func(t *testing.T) {
		f := newFakeMy(false, "%")
		f.grants["%"] = append(f.grants["%"], "GRANT EXECUTE ON PROCEDURE `dbp-x`.`p` TO `dbpanel_repl`@`%`")
		readIsError(t, "routine grant", f)
		if err := run(f); err == nil {
			t.Fatal("markPromote accepted a grant it cannot revoke")
		}
	})
}
