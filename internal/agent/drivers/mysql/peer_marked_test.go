package mysql_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// peerFake is a scripted peer for the marked read: it answers the
// statements readPeerMarked sends and records them, in order, with the
// connection that ran each.
type peerFake struct {
	mu       sync.Mutex
	stmts    []string
	conns    map[int]bool
	nextConn int

	user    string     // CURRENT_USER()
	grants  [][]string // one entry per SHOW GRANTS call; the last repeats
	shows   int
	initErr bool // init_file NULL
	init    string
	uptime  string // "" = reads fine (100)
	failOn  string // a statement prefix that fails
	failLen int    // extra bytes in the failure text (a squatting server's long error)
	signOf  *int64 // IS_USED_LOCK answer, nil = NULL
	// The lease lock (dbp-sewa-<nonce>) and the claim: IS_FREE_LOCK, IS_USED_LOCK
	// of a dbp-sewa- name, and IS_USED_LOCK(?) = CONNECTION_ID(); nil = NULL.
	freeOf, leaseHolder, ownsOf *int64
	now                         int64
	// gtid is the GTID set the flags statement answers ("" = the default).
	gtid string
	// flagsOff: the flags statement answers read_only and super_read_only OFF.
	flagsOff bool
	// hook, when set, sees every statement first, with the connection's
	// answers held under the fake's lock; handled false falls through to the
	// scripted answers. It must not call the fake's own methods.
	hook func(q string, args []driver.NamedValue) (rows driver.Rows, err error, handled bool)
}

func newPeerFake(grants ...[]string) *peerFake {
	return &peerFake{user: "dbpanel_cek@10.1.1.1", grants: grants, conns: map[int]bool{}, now: 1_800_000_000}
}

func (f *peerFake) log() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.stmts...)
}

type peerFakeConnector struct{ f *peerFake }

func (c peerFakeConnector) Connect(context.Context) (driver.Conn, error) {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	c.f.nextConn++
	return &peerFakeConn{f: c.f, id: c.f.nextConn}, nil
}
func (c peerFakeConnector) Driver() driver.Driver { return nil }

type peerFakeConn struct {
	f  *peerFake
	id int
}

func (c *peerFakeConn) Prepare(string) (driver.Stmt, error) { return nil, fmt.Errorf("unsupported") }
func (c *peerFakeConn) Close() error                        { return nil }
func (c *peerFakeConn) Begin() (driver.Tx, error)           { return nil, fmt.Errorf("unsupported") }

func (c *peerFakeConn) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	c.f.stmts = append(c.f.stmts, q)
	c.f.conns[c.id] = true
	if c.f.failOn != "" && strings.HasPrefix(q, c.f.failOn) {
		return nil, fmt.Errorf("fake: %s refused%s", q, strings.Repeat("x", c.f.failLen))
	}
	return driver.RowsAffected(0), nil
}

func (c *peerFakeConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	f := c.f
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stmts = append(f.stmts, q)
	f.conns[c.id] = true
	if f.hook != nil {
		if rows, err, handled := f.hook(q, args); handled {
			return rows, err
		}
	}
	if f.failOn != "" && strings.HasPrefix(q, f.failOn) {
		return nil, fmt.Errorf("fake: %s refused", q)
	}
	one := func(vals ...driver.Value) (driver.Rows, error) {
		cols := make([]string, len(vals))
		for i := range cols {
			cols[i] = fmt.Sprint("c", i)
		}
		return &fakeRows{cols: cols, rows: [][]driver.Value{vals}}, nil
	}
	val := func(p *int64) driver.Value {
		if p == nil {
			return nil
		}
		return *p
	}
	switch {
	case q == "SELECT IS_USED_LOCK(?) = CONNECTION_ID()":
		return one(val(f.ownsOf))
	case strings.HasPrefix(q, "SELECT IS_FREE_LOCK"):
		return one(val(f.freeOf))
	case strings.HasPrefix(q, "SELECT IS_USED_LOCK") && len(args) == 1 && strings.HasPrefix(fmt.Sprint(args[0].Value), "dbp-sewa-"):
		return one(val(f.leaseHolder))
	case strings.HasPrefix(q, "SELECT IS_USED_LOCK"):
		if f.signOf == nil {
			return one(nil)
		}
		return one(*f.signOf)
	case q == "SELECT CURRENT_USER()":
		return one([]byte(f.user))
	case q == "SHOW GRANTS FOR CURRENT_USER()":
		i := f.shows
		if i >= len(f.grants) {
			i = len(f.grants) - 1
		}
		f.shows++
		r := &fakeRows{cols: []string{"g"}}
		for _, l := range f.grants[i] {
			r.rows = append(r.rows, []driver.Value{[]byte(l)})
		}
		return r, nil
	case strings.HasPrefix(q, "SELECT @@global.super_read_only"):
		var init driver.Value
		if !f.initErr {
			init = []byte(f.init)
		}
		gtid, flag := f.gtid, int64(1)
		if gtid == "" {
			gtid = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee:1-5"
		}
		if f.flagsOff {
			flag = 0
		}
		return one(flag, flag, []byte(gtid), []byte("aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"), init)
	case q == "SELECT UNIX_TIMESTAMP()":
		return one(f.now)
	case strings.HasPrefix(q, "SHOW GLOBAL STATUS LIKE 'Uptime'"):
		up := f.uptime
		if up == "" {
			up = "100"
		}
		return one([]byte("Uptime"), []byte(up))
	}
	return nil, io.ErrUnexpectedEOF
}

func (f *peerFake) conn(t *testing.T) *sql.Conn {
	t.Helper()
	db := sql.OpenDB(peerFakeConnector{f})
	t.Cleanup(func() { db.Close() })
	c, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func lockLine(name string) string {
	return "GRANT SELECT ON `" + name + "`.* TO `dbpanel_cek`@`%`"
}

const usageLine = "GRANT REPLICATION SLAVE ON *.* TO `dbpanel_cek`@`%`"

func markedOn(t *testing.T, f *peerFake, sign string) mysql.PeerState {
	t.Helper()
	st, err := mysql.ReadPeerMarkedOn(context.Background(), f.conn(t), sign)
	if err != nil {
		t.Fatalf("ReadPeerMarkedOn: %v", err)
	}
	return st
}

// TestPeerSetErrorIsCut: a server that answers the SET of the quoting with an
// 8 KiB error does not put it whole into the state (it reaches the agent's
// reply): the cause is cut to the peer-error bound.
func TestPeerSetErrorIsCut(t *testing.T) {
	f := newPeerFake([]string{usageLine})
	f.failOn = "SET SESSION sql_quote_show_create"
	f.failLen = 8 << 10
	st := markedOn(t, f, "")
	if !st.Reachable || st.MarkerErr == nil {
		t.Fatalf("state = %+v; want reachable with a marker error", st)
	}
	got := st.MarkerErr.Error()
	if len(got) > 300 || !strings.HasPrefix(got, "SET SESSION sql_quote_show_create") || !strings.HasSuffix(got, " …(dipotong)") {
		t.Errorf("marker error = %d bytes %q; want at most 300, cut", len(got), got)
	}
}

// TestStartLockInitFile: only a file whose base name is the start lock
// counts.
func TestStartLockInitFile(t *testing.T) {
	for path, want := range map[string]bool{
		"/etc/mysql/dbpanel-start-lock.sql":     true,
		"dbpanel-start-lock.sql":                true,
		"":                                      false,
		"/x/other.sql":                          false,
		"/x/dbpanel-start-lock.sql.bak":         false,
		"/x/dbpanel-start-lock.sql/other.sql":   false,
		"/x/xdbpanel-start-lock.sql":            false,
		"/etc/mysql/dbpanel-start-lock.sql.d/x": false,
	} {
		if got := mysql.StartLockInitFile(path); got != want {
			t.Errorf("StartLockInitFile(%q) = %v, want %v", path, got, want)
		}
	}
}

// TestPeerMarkerUnreadableCases: every way the marker is not readable is
// an error with its own exact cause, never "absent".
func TestPeerMarkerUnreadableCases(t *testing.T) {
	lock := mysql.LockMarkerName(testUUID, testNonce, 1_799_999_900)
	other := mysql.LockMarkerName(testUUID, "0000000000000001", 1_799_999_900)
	readErr := fmt.Errorf("SHOW GRANTS: connection lost")

	t.Run("states", func(t *testing.T) {
		la := mysql.PromoteMarker{Kind: mysql.MarkerLock, UUID: testUUID, Nonce: testNonce, Boot: 1_799_999_900}
		lb := la
		lb.Nonce = "0000000000000001"
		ok := mysql.PeerState{Reachable: true, MarkerUser: "dbpanel_cek@10.1.1.1", MarkerA: la, MarkerC: la}
		cases := []struct {
			name  string
			st    func(mysql.PeerState) mysql.PeerState
			cause string // "" = readable
		}{
			{"readable lock", func(s mysql.PeerState) mysql.PeerState { return s }, ""},
			{"read error", func(s mysql.PeerState) mysql.PeerState { s.MarkerErr = readErr; return s }, readErr.Error()},
			{"other account", func(s mysql.PeerState) mysql.PeerState { s.MarkerUser = "root@localhost"; return s },
				"dibaca dengan akun root@localhost, bukan dbpanel_cek"},
			{"no account read", func(s mysql.PeerState) mysql.PeerState { s.MarkerUser = ""; return s },
				"dibaca dengan akun , bukan dbpanel_cek"},
			{"a differs from c", func(s mysql.PeerState) mysql.PeerState { s.MarkerC = lb; return s }, "dua pembacaan berbeda"},
			{"absent then lock", func(s mysql.PeerState) mysql.PeerState { s.MarkerA = mysql.PromoteMarker{}; return s }, "dua pembacaan berbeda"},
		}
		for _, c := range cases {
			m, err := c.st(ok).MarkerReadable()
			if c.cause == "" {
				if err != nil || m != la {
					t.Errorf("%s: MarkerReadable = %+v, %v; want the marker", c.name, m, err)
				}
				continue
			}
			if err == nil || err.Error() != c.cause {
				t.Errorf("%s: MarkerReadable error = %v; want %q", c.name, err, c.cause)
			}
		}
		// An absent marker is readable as absent: the one case that is.
		abs := ok
		abs.MarkerA, abs.MarkerC = mysql.PromoteMarker{}, mysql.PromoteMarker{}
		if m, err := abs.MarkerReadable(); err != nil || m.Kind != mysql.MarkerAbsent {
			t.Errorf("absent: %+v, %v", m, err)
		}
		// A peer that was not reached has no marker to read.
		if _, err := (mysql.PeerState{Err: "down"}).MarkerReadable(); err == nil {
			t.Error("an unreached peer read as readable")
		}
	})

	t.Run("read through the wire", func(t *testing.T) {
		cases := []struct {
			name   string
			f      func() *peerFake
			cause  string
			assert func(*testing.T, mysql.PeerState)
		}{
			{"two markers", func() *peerFake {
				return newPeerFake([]string{usageLine, lockLine(lock), lockLine(other)})
			}, "lebih dari satu tanda", nil},
			{"malformed name", func() *peerFake {
				return newPeerFake([]string{usageLine, lockLine("dbp-garbage")})
			}, "tanda rusak", nil},
			{"table-level dbp- grant", func() *peerFake {
				return newPeerFake([]string{usageLine, "GRANT SELECT ON `dbp-x`.`t` TO `dbpanel_cek`@`%`"})
			}, "tanda rusak", nil},
			{"unquoted dbp- grant", func() *peerFake {
				return newPeerFake([]string{usageLine, "GRANT SELECT ON dbp-x.* TO `dbpanel_cek`@`%`"})
			}, "tanda rusak", nil},
			{"a then c differ", func() *peerFake {
				return newPeerFake([]string{usageLine, lockLine(lock)}, []string{usageLine, lockLine(other)})
			}, "dua pembacaan berbeda", nil},
			{"marker vanishes between reads", func() *peerFake {
				return newPeerFake([]string{usageLine, lockLine(lock)}, []string{usageLine})
			}, "dua pembacaan berbeda", nil},
			{"start time unreadable", func() *peerFake {
				f := newPeerFake([]string{usageLine, lockLine(lock)})
				f.uptime = "-5"
				return f
			}, "waktu nyala MySQL tidak bisa dibaca", nil},
			{"Uptime statement fails", func() *peerFake {
				f := newPeerFake([]string{usageLine, lockLine(lock)})
				f.failOn = "SHOW GLOBAL STATUS"
				return f
			}, "waktu nyala MySQL tidak bisa dibaca", nil},
			{"SHOW GRANTS fails", func() *peerFake {
				f := newPeerFake([]string{usageLine})
				f.failOn = "SHOW GRANTS"
				return f
			}, "SHOW GRANTS", nil},
			{"quoting cannot be set", func() *peerFake {
				f := newPeerFake([]string{usageLine})
				f.failOn = "SET SESSION sql_quote_show_create"
				return f
			}, "sql_quote_show_create", nil},
			{"another account", func() *peerFake {
				f := newPeerFake([]string{usageLine})
				f.user = "root@localhost"
				return f
			}, "dibaca dengan akun root@localhost, bukan dbpanel_cek", nil},
		}
		for _, c := range cases {
			st := markedOn(t, c.f(), "")
			if !st.Reachable {
				t.Errorf("%s: flags were readable but the state is unreached: %+v", c.name, st)
			}
			_, err := st.MarkerReadable()
			if err == nil || !strings.Contains(err.Error(), c.cause) {
				t.Errorf("%s: MarkerReadable error = %v; want it to hold %q", c.name, err, c.cause)
			}
		}
	})

	t.Run("a readable marker comes through", func(t *testing.T) {
		st := markedOn(t, newPeerFake([]string{usageLine, lockLine(lock)}), "")
		m, err := st.MarkerReadable()
		if err != nil || m.Kind != mysql.MarkerLock || m.UUID != testUUID || m.Nonce != testNonce || m.Boot != 1_799_999_900 {
			t.Errorf("MarkerReadable = %+v, %v", m, err)
		}
		if st.BootEpoch != 1_800_000_000-100 || st.MarkerUser != "dbpanel_cek@10.1.1.1" {
			t.Errorf("BootEpoch %d, MarkerUser %q", st.BootEpoch, st.MarkerUser)
		}
		abs := markedOn(t, newPeerFake([]string{usageLine}), "")
		if m, err := abs.MarkerReadable(); err != nil || m.Kind != mysql.MarkerAbsent {
			t.Errorf("absent marker = %+v, %v", m, err)
		}
	})
}

// TestPeerMarkedReadsOneConnection: every statement runs on one
// connection, in the order: session set, sign, marker (a), flags with GTID
// set and init_file, UNIX_TIMESTAMP(), Uptime, marker (c).
func TestPeerMarkedReadsOneConnection(t *testing.T) {
	lock := mysql.LockMarkerName(testUUID, testNonce, 1_799_999_900)
	held := int64(77)
	f := newPeerFake([]string{usageLine, lockLine(lock)})
	f.signOf = &held
	f.init = "/etc/mysql/dbpanel-start-lock.sql"
	st := markedOn(t, f, mysql.SignPromoteUnlock)

	if len(f.conns) != 1 {
		t.Errorf("statements ran on %d connections, want 1", len(f.conns))
	}
	want := []string{
		"SET SESSION sql_quote_show_create=ON",
		"SET SESSION sql_mode=''",
		"SELECT IS_USED_LOCK(?)",
		"SELECT CURRENT_USER()",
		"SHOW GRANTS FOR CURRENT_USER()",
		"SELECT @@global.super_read_only",
		"SELECT UNIX_TIMESTAMP()",
		"SHOW GLOBAL STATUS LIKE 'Uptime'",
		"SELECT CURRENT_USER()",
		"SHOW GRANTS FOR CURRENT_USER()",
	}
	got := f.log()
	if len(got) != len(want) {
		t.Fatalf("statements = %q\nwant %d prefixes %q", got, len(want), want)
	}
	for i := range want {
		if !strings.HasPrefix(got[i], want[i]) {
			t.Errorf("statement %d = %q, want prefix %q", i, got[i], want[i])
		}
	}
	if !st.Reachable || !st.SignHeld || st.SignHolder != 77 || !st.SuperReadOnly || !st.ReadOnly ||
		st.GTIDExecuted != "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee:1-5" || st.ServerUUID == "" ||
		st.InitFile != "/etc/mysql/dbpanel-start-lock.sql" || st.BootEpoch != 1_800_000_000-100 ||
		st.MarkerA != st.MarkerC || st.MarkerA.Kind != mysql.MarkerLock {
		t.Errorf("state = %+v", st)
	}

	// No sign asked: no sign statement, the rest in the same order.
	f2 := newPeerFake([]string{usageLine})
	f2.initErr = true
	st2 := markedOn(t, f2, "")
	for _, q := range f2.log() {
		if strings.Contains(q, "IS_USED_LOCK") {
			t.Errorf("sign read although none was asked: %q", q)
		}
	}
	if st2.InitFile != "" || len(f2.conns) != 1 {
		t.Errorf("NULL init_file: %+v, %d connections", st2, len(f2.conns))
	}
}

// TestPeerMarkedFlagsFailureIsUnreached: a failing flags statement makes the
// whole read unreached (its values are not trustworthy), as the other readers.
func TestPeerMarkedFlagsFailureIsUnreached(t *testing.T) {
	f := newPeerFake([]string{usageLine})
	f.failOn = "SELECT @@global.super_read_only"
	st, err := mysql.ReadPeerMarkedOn(context.Background(), f.conn(t), "")
	if err == nil {
		t.Fatalf("ReadPeerMarkedOn = %+v, nil; want an error", st)
	}
}

// TestPeerMarkedRealMysqld: against a real server whose global sql_mode has
// ANSI_QUOTES the marked read still parses the marker (U-AG1-1), reads the
// flags and start time of the same server.
func TestPeerMarkedRealMysqld(t *testing.T) {
	r := newMarkerRig(t)
	ctx := context.Background()
	r.root.SetMaxOpenConns(4)
	execAll(t, r.root, "SET GLOBAL sql_mode = CONCAT(@@GLOBAL.sql_mode, ',ANSI_QUOTES')")
	g := mysql.NewLiftGate(lockPath(t))
	var uuid string
	if err := r.root.QueryRow("SELECT @@global.server_uuid").Scan(&uuid); err != nil {
		t.Fatal(err)
	}
	cred := vc(t, r.inst.Host(), proto.PeerCred{Host: "127.0.0.1", Port: r.inst.Port, User: "dbpanel_cek", Password: replPassword})

	st := mysql.ReadPeerMarked(ctx, cred, 5*time.Second, "")
	if !st.Reachable {
		t.Fatalf("ReadPeerMarked = %+v", st)
	}
	if m, err := st.MarkerReadable(); err != nil || m.Kind != mysql.MarkerAbsent {
		t.Fatalf("no marker written: %+v, %v", m, err)
	}

	uuid32 := strings.ReplaceAll(uuid, "-", "")
	name := mysql.LockMarkerName(uuid32, testNonce, time.Now().Unix())
	if err := mysql.MarkPromote(ctx, r.root, g, name, func(string, string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	st = mysql.ReadPeerMarked(ctx, cred, 5*time.Second, mysql.SignPromoteUnlock)
	if !st.Reachable || st.SignHeld || st.ServerUUID != uuid {
		t.Fatalf("ReadPeerMarked = %+v", st)
	}
	m, err := st.MarkerReadable()
	if err != nil || m.Kind != mysql.MarkerLock || m.UUID != uuid32 || m.Nonce != testNonce {
		t.Fatalf("MarkerReadable = %+v, %v (user %q)", m, err, st.MarkerUser)
	}
	if !strings.HasPrefix(st.MarkerUser, "dbpanel_cek@") {
		t.Errorf("MarkerUser = %q", st.MarkerUser)
	}
	if now := time.Now().Unix(); st.BootEpoch < now-3600 || st.BootEpoch > now {
		t.Errorf("BootEpoch %d not within the last hour", st.BootEpoch)
	}
	if mysql.StartLockInitFile(st.InitFile) {
		t.Errorf("InitFile = %q on a server without the start lock", st.InitFile)
	}

}
