package mysql_test

// Measurements of plan 5b-3d part B on a real mysqld (spec 12, U-D1 ...
// U-D16). They stay as regression guards: a MySQL release that behaves
// otherwise fails here before the claim and lease code relies on it.
//
// Measured 2026-12-12 on mysqld 8.0.46-0ubuntu0.24.04.5 (admin = root over
// the socket; dbpanel_repl made by CreateReplUser, REPLICATION SLAVE and
// BACKUP_ADMIN only; sessions of dbpanel_repl over TCP with TLS):
//
//	UD1  with read_only and super_read_only ON, dbpanel_repl GET_LOCK(claim,0)
//	     = 1; admin GET_LOCK(sewa,0) = 1; dbpanel_repl IS_FREE_LOCK(sewa) = 0
//	     and IS_USED_LOCK(sewa) = the admin's CONNECTION_ID(); admin sees
//	     USER=dbpanel_repl, HOST="localhost:<port>" in PROCESSLIST.
//	UD2  a stranger's RELEASE_LOCK = 0 and the lock stays; the stranger's
//	     KILL fails with errno 1095 (not owner of thread); the lock is free
//	     after the holder's RELEASE_LOCK, after its connection closed, after
//	     admin KILL of the holder, and after a mysqld restart (each within
//	     a millisecond); a new session of the holder's user sees the holder's
//	     id in IS_USED_LOCK and GET_LOCK(..,0) = 0. A client that stops
//	     answering behind a proxy that keeps its socket to mysqld open was
//	     NOT freed within 180 s (wait_timeout=28800, net_read_timeout=30,
//	     host tcp_keepalive_time=7200).
//	UD3  the 64-character name dbp-<32>-<16>-<8>-u is accepted by GRANT
//	     (65 characters: errno 1059), shown exactly in SHOW GRANTS with
//	     sql_quote_show_create=ON and sql_mode='', still there after a
//	     restart, and not matched by the 5b-3c lockMarkerRe.
//	UD4  Threads_running, 20 s each: idle mean 2.000 (max 2); with both
//	     polls every 250 ms mean 2.125 (max 4).
//	UD5  ReadPeer: wrong password errno 1045; locked account 3118; account
//	     over max_user_connections 1226; REQUIRE X509 without a client
//	     certificate 1045; 1044 and 2061 cannot be produced through ReadPeer;
//	     TLS failure after a greeting "remote error: tls: handshake failure";
//	     server without TLS "TLS requested but server does not support TLS";
//	     closed port "connect: connection refused"; non-MySQL bytes and a
//	     blackhole both "invalid connection" (told apart only by whether a
//	     greeting was seen, which ReadPeer does not report).
//	UD6  mysql.configure{replica} writes read_only and super_read_only only
//	     in the option file block; performance_schema.persisted_variables
//	     stays empty; both read ON after the restart.
//	UD7  gtid_executed is lower case, one uuid per line sorted by uuid, lines
//	     separated by ",\n", intervals as 1-3:5:7-8; unchanged by a restart.
//	UD8  after CLONE the recipient has no channel row (SHOW REPLICA STATUS,
//	     mysql.slave_master_info, replication_connection_configuration: 0).
//	UD9  FAILS: with LOCK INSTANCE FOR BACKUP held by dbpanel_repl,
//	     SET GLOBAL super_read_only = OFF returns at once, but a marker GRANT
//	     and SET GLOBAL super_read_only = ON block until their context ends
//	     (40 s and 30 s in the run); the server was left with read_only ON and
//	     super_read_only OFF.
//	UD10 SET GLOBAL super_read_only = ON with another SUPER session's
//	     uncommitted transaction open and lock_wait_timeout=2 returned at once
//	     without error; the open transaction's COMMIT then failed with errno
//	     1290.
//	UD11 ResetReplica leaves SHOW REPLICA STATUS empty (1 row before, 0 after).
//	UD14 after admin KILL of a pinned *sql.Conn, the next statements fail
//	     ("driver: bad connection", then "sql: connection is already
//	     closed"); IS_USED_LOCK(sewa) = CONNECTION_ID() on a new connection
//	     reads NULL.
//	UD15 persisted_globals_load = ON; after LockWrites and a restart both
//	     flags read ON (mysqld-auto.cnf holds both).
//	UD16 IS_FREE_LOCK / IS_USED_LOCK of NULL and '' fail with errno 3057, of
//	     a 65-character name with errno 4163 (no NULL result: an error).
import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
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

const (
	cmSewa  = "dbp-sewa-0123456789abcdef"
	cmClaim = "dbpanel_promote_claim"
)

// cmRig is one instance with dbpanel_repl made as the agent makes it; the
// admin account is the harness's root over the socket.
type cmRig struct {
	inst  *testmysql.Instance
	admin *sql.DB
}

func cmStart(t *testing.T, extra ...string) *cmRig {
	t.Helper()
	inst := testmysql.Start(t, testmysql.Options{ExtraArgs: extra})
	if err := mysql.CreateReplUser(context.Background(), inst.Host(),
		proto.ReplUserParams{User: "dbpanel_repl", FromHost: "%", Password: replPassword}); err != nil {
		t.Fatal(err)
	}
	return &cmRig{inst: inst, admin: rootDB(t, inst)}
}

// open is a pool for user over TCP with TLS (as the candidate reaches the
// old master), through addr when given.
func (r *cmRig) open(t *testing.T, user, password, addr string) *sql.DB {
	t.Helper()
	cfg := gomysql.NewConfig()
	cfg.User, cfg.Passwd = user, password
	cfg.Net = "tcp"
	cfg.Addr = addr
	if addr == "" {
		cfg.Addr = net.JoinHostPort("127.0.0.1", strconv.Itoa(r.inst.Port))
	}
	cfg.TLSConfig = "skip-verify"
	cfg.AllowNativePasswords = true
	c, err := gomysql.NewConnector(cfg)
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(c)
	t.Cleanup(func() { db.Close() })
	return db
}

func (r *cmRig) repl(t *testing.T) *sql.DB { return r.open(t, "dbpanel_repl", replPassword, "") }

// pin takes one session out of db.
func cmPin(t *testing.T, db *sql.DB) (*sql.Conn, uint64) {
	t.Helper()
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn, cmConnID(t, conn)
}

type cmRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func cmConnID(t *testing.T, q cmRower) uint64 {
	t.Helper()
	var id uint64
	if err := q.QueryRowContext(context.Background(), "SELECT CONNECTION_ID()").Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// cmQ runs a one-value query and returns the value (Valid false for NULL)
// and the error.
func cmQ(q cmRower, query string, args ...any) (sql.NullInt64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var v sql.NullInt64
	err := q.QueryRowContext(ctx, query, args...).Scan(&v)
	return v, err
}

func cmMustQ(t *testing.T, q cmRower, query string, args ...any) sql.NullInt64 {
	t.Helper()
	v, err := cmQ(q, query, args...)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return v
}

func cmShow(v sql.NullInt64) string {
	if !v.Valid {
		return "NULL"
	}
	return strconv.FormatInt(v.Int64, 10)
}

// cmWaitFree polls IS_FREE_LOCK(name) on q every 20 ms for up to max and
// returns the time it took to read 1, or false.
func cmWaitFree(q cmRower, name string, max time.Duration) (time.Duration, bool) {
	start := time.Now()
	for time.Since(start) < max {
		if v, err := cmQ(q, "SELECT IS_FREE_LOCK(?)", name); err == nil && v.Valid && v.Int64 == 1 {
			return time.Since(start), true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return time.Since(start), false
}

func cmErrno(err error) string {
	if err == nil {
		return "no error"
	}
	if n := mysqlErrNumber(err); n != 0 {
		return fmt.Sprintf("errno %d: %v", n, err)
	}
	return fmt.Sprintf("no errno: %v", err)
}

func cmFlags(t *testing.T, db *sql.DB) (ro, sro bool) {
	t.Helper()
	if err := db.QueryRow("SELECT @@GLOBAL.read_only, @@GLOBAL.super_read_only").Scan(&ro, &sro); err != nil {
		t.Fatal(err)
	}
	return ro, sro
}

// cmProxy forwards TCP to upstream until frozen; frozen it keeps both
// sockets open and drops what it reads (a client that vanished without
// closing, as far as the server can tell).
type cmProxy struct {
	ln     net.Listener
	frozen atomic.Bool
	mu     sync.Mutex
	conns  []net.Conn
}

func cmStartProxy(t *testing.T, upstream string) *cmProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &cmProxy{ln: ln}
	t.Cleanup(func() {
		ln.Close()
		p.mu.Lock()
		for _, c := range p.conns {
			c.Close()
		}
		p.mu.Unlock()
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			u, err := net.Dial("tcp", upstream)
			if err != nil {
				c.Close()
				continue
			}
			p.mu.Lock()
			p.conns = append(p.conns, c, u)
			p.mu.Unlock()
			go p.pipe(u, c)
			go p.pipe(c, u)
		}
	}()
	return p
}

func (p *cmProxy) pipe(dst, src net.Conn) {
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 && !p.frozen.Load() {
			dst.Write(buf[:n])
		}
		if err != nil {
			return
		}
	}
}

func (p *cmProxy) addr() string { return p.ln.Addr().String() }

// cmRecorder forwards TCP to upstream and keeps the first bytes the server
// sends.
type cmRecorder struct {
	ln    net.Listener
	mu    sync.Mutex
	first []byte
}

func cmStartRecorder(t *testing.T, upstream string) *cmRecorder {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	rec := &cmRecorder{ln: ln}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			u, err := net.Dial("tcp", upstream)
			if err != nil {
				c.Close()
				continue
			}
			go func() { io.Copy(u, c); u.Close() }()
			go func() {
				defer c.Close()
				buf := make([]byte, 4096)
				for {
					n, err := u.Read(buf)
					if n > 0 {
						rec.mu.Lock()
						if len(rec.first) == 0 {
							rec.first = append([]byte(nil), buf[:min(n, 64)]...)
						}
						rec.mu.Unlock()
						c.Write(buf[:n])
					}
					if err != nil {
						return
					}
				}
			}()
		}
	}()
	return rec
}

func (r *cmRecorder) port() int { return r.ln.Addr().(*net.TCPAddr).Port }

// seen says what the server's first bytes were.
func (r *cmRecorder) seen() string {
	time.Sleep(100 * time.Millisecond)
	r.mu.Lock()
	defer r.mu.Unlock()
	return cmClassify(r.first)
}

func cmClassify(b []byte) string {
	switch {
	case len(b) == 0:
		return "no bytes from the server"
	case len(b) >= 5 && b[4] == 10:
		return "MySQL greeting (protocol 10)"
	case len(b) >= 7 && b[4] == 0xff:
		return fmt.Sprintf("MySQL error packet before login (errno %d)", int(b[5])|int(b[6])<<8)
	default:
		return fmt.Sprintf("non-MySQL bytes %q", b)
	}
}

var cmErrnoRe = regexp.MustCompile(`Error (\d+)`)

func TestClaimMeasurements(t *testing.T) {
	ctx := context.Background()

	t.Run("UD1_NamedLocksUnderSuperReadOnly", func(t *testing.T) {
		r := cmStart(t)
		if locked, err := mysql.LockWrites(ctx, r.admin); !locked || err != nil {
			t.Fatalf("LockWrites = %v, %v", locked, err)
		}
		if ro, sro := cmFlags(t, r.admin); !ro || !sro {
			t.Fatalf("flags = %v/%v, want ON/ON", ro, sro)
		}
		replC, replID := cmPin(t, r.repl(t))
		admC, admID := cmPin(t, r.admin)

		got := cmMustQ(t, replC, "SELECT GET_LOCK(?, 0)", cmClaim)
		t.Logf("dbpanel_repl GET_LOCK(%q, 0) = %s", cmClaim, cmShow(got))
		if !got.Valid || got.Int64 != 1 {
			t.Errorf("dbpanel_repl GET_LOCK(claim) = %s, want 1", cmShow(got))
		}
		got = cmMustQ(t, admC, "SELECT GET_LOCK(?, 0)", cmSewa)
		t.Logf("admin GET_LOCK(%q, 0) = %s", cmSewa, cmShow(got))
		if !got.Valid || got.Int64 != 1 {
			t.Errorf("admin GET_LOCK(sewa) = %s, want 1", cmShow(got))
		}
		free := cmMustQ(t, replC, "SELECT IS_FREE_LOCK(?)", cmSewa)
		used := cmMustQ(t, replC, "SELECT IS_USED_LOCK(?)", cmSewa)
		t.Logf("dbpanel_repl IS_FREE_LOCK(sewa) = %s, IS_USED_LOCK(sewa) = %s (admin CONNECTION_ID() = %d)", cmShow(free), cmShow(used), admID)
		if !free.Valid || free.Int64 != 0 {
			t.Errorf("IS_FREE_LOCK(sewa) = %s, want 0", cmShow(free))
		}
		if !used.Valid || uint64(used.Int64) != admID {
			t.Errorf("IS_USED_LOCK(sewa) = %s, want %d", cmShow(used), admID)
		}
		var user, host string
		if err := admC.QueryRowContext(ctx, "SELECT USER, HOST FROM information_schema.PROCESSLIST WHERE ID = ?", replID).Scan(&user, &host); err != nil {
			t.Fatal(err)
		}
		t.Logf("admin PROCESSLIST row of dbpanel_repl's session %d: USER=%q HOST=%q", replID, user, host)
		if user != "dbpanel_repl" || host == "" {
			t.Errorf("PROCESSLIST = %q, %q; want dbpanel_repl and a non-empty host", user, host)
		}
		// The claim is held by dbpanel_repl's session: admin sees its holder.
		holder := cmMustQ(t, admC, "SELECT IS_USED_LOCK(?)", cmClaim)
		t.Logf("admin IS_USED_LOCK(claim) = %s (dbpanel_repl session %d)", cmShow(holder), replID)
		if !holder.Valid || uint64(holder.Int64) != replID {
			t.Errorf("admin IS_USED_LOCK(claim) = %s, want %d", cmShow(holder), replID)
		}
	})

	t.Run("UD2_OnlyHolderOrSessionEndReleases", func(t *testing.T) {
		r := cmStart(t)
		replDB := r.repl(t)
		replC, _ := cmPin(t, replDB)
		holderDB := rootDBOne(t, r)
		holderC, holderID := cmPin(t, holderDB)

		if v := cmMustQ(t, holderC, "SELECT GET_LOCK(?, 0)", cmSewa); !v.Valid || v.Int64 != 1 {
			t.Fatalf("holder GET_LOCK = %s", cmShow(v))
		}
		// a: dbpanel_repl cannot release it.
		rel := cmMustQ(t, replC, "SELECT RELEASE_LOCK(?)", cmSewa)
		t.Logf("a: dbpanel_repl RELEASE_LOCK(sewa) on the admin's lock = %s", cmShow(rel))
		if !rel.Valid || rel.Int64 != 0 {
			t.Errorf("RELEASE_LOCK by a stranger = %s, want 0", cmShow(rel))
		}
		still := cmMustQ(t, replC, "SELECT IS_USED_LOCK(?)", cmSewa)
		t.Logf("a: lock after the stranger's RELEASE_LOCK: IS_USED_LOCK = %s (holder %d)", cmShow(still), holderID)
		if !still.Valid || uint64(still.Int64) != holderID {
			t.Errorf("lock after a stranger's RELEASE_LOCK: IS_USED_LOCK = %s, want %d", cmShow(still), holderID)
		}
		// b: dbpanel_repl cannot KILL the admin's session.
		_, err := replC.ExecContext(ctx, fmt.Sprintf("KILL %d", holderID))
		t.Logf("b: dbpanel_repl KILL %d: %s", holderID, cmErrno(err))
		if err == nil {
			t.Error("dbpanel_repl could KILL the admin's session")
		}
		if v, err := cmQ(holderC, "SELECT 1"); err != nil || v.Int64 != 1 {
			t.Errorf("holder session after the refused KILL: %v, %v", v, err)
		}
		// g: a new session of the holder's user does not hold it.
		other := cmPinNew(t, r)
		otherID := cmConnID(t, other)
		usedBy := cmMustQ(t, other, "SELECT IS_USED_LOCK(?)", cmSewa)
		again := cmMustQ(t, other, "SELECT GET_LOCK(?, 0)", cmSewa)
		t.Logf("g: new session %d of the holder's user: IS_USED_LOCK = %s (holder %d), GET_LOCK(.., 0) = %s", otherID, cmShow(usedBy), holderID, cmShow(again))
		if !usedBy.Valid || uint64(usedBy.Int64) != holderID || usedBy.Int64 == int64(otherID) {
			t.Errorf("a new session of the holder's user sees IS_USED_LOCK = %s, want the holder %d", cmShow(usedBy), holderID)
		}
		if !again.Valid || again.Int64 != 0 {
			t.Errorf("a new session of the holder's user got GET_LOCK = %s, want 0", cmShow(again))
		}
		// c: the holder's RELEASE_LOCK frees it.
		if v := cmMustQ(t, holderC, "SELECT RELEASE_LOCK(?)", cmSewa); !v.Valid || v.Int64 != 1 {
			t.Errorf("holder RELEASE_LOCK = %s", cmShow(v))
		}
		d, ok := cmWaitFree(replC, cmSewa, 5*time.Second)
		t.Logf("c: free after the holder's RELEASE_LOCK: %v in %v", ok, d)
		if !ok {
			t.Error("not free after the holder's RELEASE_LOCK")
		}
		// d: the holder's connection closes.
		dDB := rootDBOne(t, r)
		dC, err := dDB.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if v := cmMustQ(t, dC, "SELECT GET_LOCK(?, 0)", cmSewa); !v.Valid || v.Int64 != 1 {
			t.Fatalf("GET_LOCK for d = %s", cmShow(v))
		}
		dC.Close()
		dDB.Close() // closes the physical connection
		d, ok = cmWaitFree(replC, cmSewa, 5*time.Second)
		t.Logf("d: free after the holder's connection closed: %v in %v", ok, d)
		if !ok {
			t.Error("not free after the holder's connection closed")
		}
		// e: admin KILL of a third session holding it.
		third, thirdID := cmPin(t, r.repl(t))
		if v := cmMustQ(t, third, "SELECT GET_LOCK(?, 0)", cmSewa); !v.Valid || v.Int64 != 1 {
			t.Fatalf("GET_LOCK for e = %s", cmShow(v))
		}
		if _, err := r.admin.ExecContext(ctx, fmt.Sprintf("KILL %d", thirdID)); err != nil {
			t.Fatal(err)
		}
		d, ok = cmWaitFree(replC, cmSewa, 5*time.Second)
		t.Logf("e: free after admin KILL of the third session %d: %v in %v", thirdID, ok, d)
		if !ok {
			t.Error("not free after admin KILL of the holder")
		}
		// f: a mysqld restart.
		fDB := rootDBOne(t, r)
		fC, err := fDB.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if v := cmMustQ(t, fC, "SELECT GET_LOCK(?, 0)", cmSewa); !v.Valid || v.Int64 != 1 {
			t.Fatalf("GET_LOCK for f = %s", cmShow(v))
		}
		r.inst.Restart(t)
		after := rootDBOne(t, r)
		v := cmMustQ(t, after, "SELECT IS_FREE_LOCK(?)", cmSewa)
		t.Logf("f: IS_FREE_LOCK after a mysqld restart = %s", cmShow(v))
		if !v.Valid || v.Int64 != 1 {
			t.Errorf("IS_FREE_LOCK after a restart = %s, want 1", cmShow(v))
		}
	})

	t.Run("UD2_VanishedClientSeconds", func(t *testing.T) {
		// Measured, not asserted: how long until mysqld frees a lock whose
		// client stopped answering without closing. The proxy keeps its own
		// socket to mysqld open, so the server sees an idle client, not a
		// dead one.
		r := cmStart(t)
		px := cmStartProxy(t, net.JoinHostPort("127.0.0.1", strconv.Itoa(r.inst.Port)))
		viaProxy := r.open(t, "dbpanel_repl", replPassword, px.addr())
		c, id := cmPin(t, viaProxy)
		if v := cmMustQ(t, c, "SELECT GET_LOCK(?, 0)", cmSewa); !v.Valid || v.Int64 != 1 {
			t.Fatalf("GET_LOCK = %s", cmShow(v))
		}
		var wt, it, nrt int
		if err := r.admin.QueryRow("SELECT @@global.wait_timeout, @@global.interactive_timeout, @@global.net_read_timeout").Scan(&wt, &it, &nrt); err != nil {
			t.Fatal(err)
		}
		ka, _ := os.ReadFile("/proc/sys/net/ipv4/tcp_keepalive_time")
		t.Logf("server: wait_timeout=%d interactive_timeout=%d net_read_timeout=%d; host tcp_keepalive_time=%s",
			wt, it, nrt, strings.TrimSpace(string(ka)))
		px.frozen.Store(true)
		start := time.Now()
		const capWait = 180 * time.Second
		for time.Since(start) < capWait {
			if v, err := cmQ(r.admin, "SELECT IS_FREE_LOCK(?)", cmSewa); err == nil && v.Valid && v.Int64 == 1 {
				t.Logf("lock of session %d freed %.1f s after the proxy stopped forwarding", id, time.Since(start).Seconds())
				return
			}
			time.Sleep(time.Second)
		}
		var cmd, state string
		var tm int
		_ = r.admin.QueryRow("SELECT COMMAND, TIME, IFNULL(STATE,'') FROM information_schema.PROCESSLIST WHERE ID = ?", id).Scan(&cmd, &tm, &state)
		t.Logf("lock of session %d NOT freed: > 180 s after the proxy stopped forwarding (session still listed: COMMAND=%s TIME=%d STATE=%q)", id, cmd, tm, state)
	})

	t.Run("UD3_SixtyFourCharMarker", func(t *testing.T) {
		r := cmStart(t)
		name := "dbp-0123456789abcdef0123456789abcdef-fedcba9876543210-0a1b2c3d-u"
		if len(name) != 64 {
			t.Fatalf("name is %d characters, want 64", len(name))
		}
		conn, err := r.admin.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if _, err := conn.ExecContext(ctx, "SET SESSION sql_log_bin=0"); err != nil {
			t.Fatal(err)
		}
		// Control, recorded: 65 characters.
		_, err65 := conn.ExecContext(ctx, "GRANT SELECT ON `"+name+"x`.* TO dbpanel_repl@'%'")
		t.Logf("control: GRANT on a 65-character schema name: %s", cmErrno(err65))
		if _, err := conn.ExecContext(ctx, "GRANT SELECT ON `"+name+"`.* TO dbpanel_repl@'%'"); err != nil {
			t.Fatalf("GRANT on the 64-character name: %s", cmErrno(err))
		}
		t.Log("GRANT SELECT ON the 64-character name: accepted")
		check := func(when string) {
			lines := grantLines(t, r.repl(t), "SET SESSION sql_quote_show_create=ON", "SET SESSION sql_mode=''")
			got := linesWith(lines, "`"+name+"`")
			t.Logf("%s: SHOW GRANTS FOR CURRENT_USER() lines: %q", when, lines)
			if len(got) != 1 {
				t.Errorf("%s: %d grant lines carry exactly the 64-character name, want 1", when, len(got))
			}
			if n := len(linesWith(lines, "dbp-")); n != 1 {
				t.Errorf("%s: %d lines mention dbp-, want 1", when, n)
			}
			mk, perr := mysql.ParseMarkerGrants(lines)
			t.Logf("%s: 5b-3c parser (lockMarkerRe): marker %+v, error %v", when, mk, perr)
			if perr == nil {
				t.Errorf("%s: the 5b-3c parser accepted the 64-character name as %+v", when, mk)
			}
		}
		check("before restart")
		r.inst.Restart(t)
		check("after restart")
	})

	t.Run("UD4_PollingLoad", func(t *testing.T) {
		r := cmStart(t)
		holderC, _ := cmPin(t, r.repl(t))
		if v := cmMustQ(t, holderC, "SELECT GET_LOCK(?, 0)", cmClaim); !v.Valid || v.Int64 != 1 {
			t.Fatalf("GET_LOCK claim = %s", cmShow(v))
		}
		sewaC, _ := cmPin(t, rootDBOne(t, r))
		if v := cmMustQ(t, sewaC, "SELECT GET_LOCK(?, 0)", cmSewa); !v.Valid || v.Int64 != 1 {
			t.Fatalf("GET_LOCK sewa = %s", cmShow(v))
		}
		sampler, _ := cmPin(t, rootDBOne(t, r))
		adminPoll, _ := cmPin(t, rootDBOne(t, r))
		replPoll, _ := cmPin(t, r.repl(t))

		sample := func(withLoad bool) (max int, mean float64, n int) {
			stop := make(chan struct{})
			var wg sync.WaitGroup
			if withLoad {
				poll := func(q cmRower, query, arg string) {
					defer wg.Done()
					tk := time.NewTicker(250 * time.Millisecond)
					defer tk.Stop()
					for {
						select {
						case <-stop:
							return
						case <-tk.C:
							cmQ(q, query, arg)
						}
					}
				}
				wg.Add(2)
				go poll(adminPoll, "SELECT IS_USED_LOCK(?)", cmClaim)
				go poll(replPoll, "SELECT IS_FREE_LOCK(?)", cmSewa)
			}
			var sum int
			tk := time.NewTicker(250 * time.Millisecond)
			defer tk.Stop()
			end := time.After(20 * time.Second)
		loop:
			for {
				select {
				case <-end:
					break loop
				case <-tk.C:
					var name string
					var v int
					if err := sampler.QueryRowContext(ctx, "SHOW GLOBAL STATUS LIKE 'Threads_running'").Scan(&name, &v); err != nil {
						t.Fatal(err)
					}
					sum += v
					n++
					if v > max {
						max = v
					}
				}
			}
			close(stop)
			wg.Wait()
			return max, float64(sum) / float64(n), n
		}
		bMax, bMean, bN := sample(false)
		lMax, lMean, lN := sample(true)
		t.Logf("idle baseline 20 s: %d samples, Threads_running max %d, mean %.3f (the sampler counts itself)", bN, bMax, bMean)
		t.Logf("with both polls every 250 ms, 20 s: %d samples, Threads_running max %d, mean %.3f", lN, lMax, lMean)
		// Criterion fixed before the run: not felt when the mean rises by
		// less than 0.25 thread.
		if lMean-bMean >= 0.25 {
			t.Errorf("load felt: mean %.3f against baseline %.3f", lMean, bMean)
		}
	})

	t.Run("UD5_AnsweredClassification", func(t *testing.T) {
		r := cmStart(t)
		execAll(t, r.admin,
			"CREATE USER 'peer'@'%' IDENTIFIED BY "+sqlLiteral(replPassword),
			"CREATE USER 'peerx'@'%' IDENTIFIED BY "+sqlLiteral(replPassword)+" REQUIRE X509",
			"CREATE USER 'peerone'@'%' IDENTIFIED BY "+sqlLiteral(replPassword)+" WITH MAX_USER_CONNECTIONS 1",
			"CREATE USER 'peerlock'@'%' IDENTIFIED BY "+sqlLiteral(replPassword)+" ACCOUNT LOCK")
		upstream := net.JoinHostPort("127.0.0.1", strconv.Itoa(r.inst.Port))
		cred := proto.PeerCred{Host: "127.0.0.1", Port: r.inst.Port, User: "peer", Password: replPassword}

		run := func(name string, c proto.PeerCred, seen func() string, timeout time.Duration) {
			start := time.Now()
			st := mysql.ReadPeer(ctx, c, timeout)
			errno := "none"
			if m := cmErrnoRe.FindStringSubmatch(st.Err); m != nil {
				errno = m[1]
			}
			t.Logf("%s: Reachable=%v errno=%s elapsed=%v seen=[%s] Err=%q", name, st.Reachable, errno, time.Since(start).Round(10*time.Millisecond), seen(), st.Err)
		}
		via := func(target string) (proto.PeerCred, func() string) {
			rec := cmStartRecorder(t, target)
			c := cred
			c.Port = rec.port()
			return c, rec.seen
		}

		c, seen := via(upstream)
		run("control: right password", c, seen, 5*time.Second)
		c, seen = via(upstream)
		c.Password = "Wrong'pw"
		run("wrong password (expect 1045)", c, seen, 5*time.Second)
		c, seen = via(upstream)
		c.User = "peerx"
		run("account REQUIRE X509, no client certificate", c, seen, 5*time.Second)
		c, seen = via(upstream)
		c.User = "peerlock"
		run("account locked", c, seen, 5*time.Second)
		hold, err := r.open(t, "peerone", replPassword, "").Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		c, seen = via(upstream)
		c.User = "peerone"
		run("account at max_user_connections", c, seen, 5*time.Second)
		hold.Close()

		t.Log("1044 (no access to a named database): NOT MEASURABLE through ReadPeer: proto.PeerCred has no database field and the connection never names one")

		// The real server's greeting, for the TLS failure after the greeting.
		raw, err := net.Dial("tcp", upstream)
		if err != nil {
			t.Fatal(err)
		}
		greeting := make([]byte, 4096)
		raw.SetReadDeadline(time.Now().Add(5 * time.Second))
		gn, err := raw.Read(greeting)
		raw.Close()
		if err != nil || gn < 5 {
			t.Fatalf("read greeting: %d bytes, %v", gn, err)
		}
		greeting = greeting[:gn]
		fake := listenOnce(t, func(conn net.Conn) {
			conn.Write(greeting)
			conn.SetReadDeadline(time.Now().Add(3 * time.Second))
			buf := make([]byte, 4096)
			conn.Read(buf) // the SSL request
			conn.Read(buf) // the ClientHello
			conn.Write([]byte{0x15, 0x03, 0x03, 0x00, 0x02, 0x02, 0x28})
		})
		fc := cred
		fc.Port = fake
		start := time.Now()
		st := mysql.ReadPeer(ctx, fc, 5*time.Second)
		t.Logf("TLS failure after a (replayed) greeting: Reachable=%v elapsed=%v seen=[%s] Err=%q", st.Reachable, time.Since(start).Round(10*time.Millisecond), cmClassify(greeting), st.Err)

		gone := cred
		gone.Port = closedPort(t)
		start = time.Now()
		st = mysql.ReadPeer(ctx, gone, 5*time.Second)
		t.Logf("closed port: Reachable=%v elapsed=%v seen=[no connection] Err=%q", st.Reachable, time.Since(start).Round(10*time.Millisecond), st.Err)

		junk := listenOnce(t, func(conn net.Conn) { conn.Write([]byte("HTTP/1.1 400 Bad Request\r\n\r\n")) })
		jc, jseen := via(net.JoinHostPort("127.0.0.1", strconv.Itoa(junk)))
		run("listener sending non-MySQL bytes", jc, jseen, 5*time.Second)

		hole := listenOnce(t, func(conn net.Conn) { time.Sleep(6 * time.Second) })
		hc, hseen := via(net.JoinHostPort("127.0.0.1", strconv.Itoa(hole)))
		run("blackhole (accepts, says nothing), 2 s timeout", hc, hseen, 2*time.Second)

		// A server without TLS (as someone stripping it would look).
		noTLS := cmStart(t, "tls-version=", "admin-tls-version=")
		execAll(t, noTLS.admin, "CREATE USER 'peer'@'%' IDENTIFIED BY "+sqlLiteral(replPassword))
		nup := net.JoinHostPort("127.0.0.1", strconv.Itoa(noTLS.inst.Port))
		nrec := cmStartRecorder(t, nup)
		nc := cred
		nc.Port = nrec.port()
		run("server offering no TLS (caching_sha2_password account)", nc, nrec.seen, 5*time.Second)
		execAll(t, noTLS.admin, "CREATE USER 'peernative'@'%' IDENTIFIED WITH mysql_native_password BY "+sqlLiteral(replPassword))
		nrec2 := cmStartRecorder(t, nup)
		nc2 := cred
		nc2.User = "peernative"
		nc2.Port = nrec2.port()
		run("server offering no TLS (native password account)", nc2, nrec2.seen, 5*time.Second)
		t.Log("2061 (Authentication requires secure connection): ReadPeer always requires TLS, so it is not produced by any case above; see the server-without-TLS lines for what comes instead")
	})

	t.Run("UD6_ReplicaReadOnlyPersisted", func(t *testing.T) {
		inst := testmysql.Start(t, testmysql.Options{})
		root := rootDB(t, inst)
		res := configure(t, inst.Host(), proto.ConfigureParams{Role: "replica", GTID: true})
		t.Logf("mysql.configure{replica}: %+v", res)
		report := func(when string) {
			var ro, sro bool
			if err := root.QueryRow("SELECT @@GLOBAL.read_only, @@GLOBAL.super_read_only").Scan(&ro, &sro); err != nil {
				t.Fatal(err)
			}
			rows, err := root.Query("SELECT VARIABLE_NAME, VARIABLE_VALUE FROM performance_schema.persisted_variables WHERE VARIABLE_NAME IN ('read_only','super_read_only') ORDER BY 1")
			if err != nil {
				t.Fatal(err)
			}
			var persisted []string
			for rows.Next() {
				var n, v string
				rows.Scan(&n, &v)
				persisted = append(persisted, n+"="+v)
			}
			rows.Close()
			t.Logf("%s: read_only=%v super_read_only=%v; persisted_variables: %v", when, ro, sro, persisted)
		}
		report("after configure")
		cnf, _ := os.ReadFile(inst.ConfigFile)
		var lines []string
		for _, l := range strings.Split(string(cnf), "\n") {
			if strings.Contains(l, "read_only") {
				lines = append(lines, l)
			}
		}
		t.Logf("option file lines with read_only: %q", lines)
		auto, err := os.ReadFile(filepath.Join(inst.DataDir, "mysqld-auto.cnf"))
		t.Logf("mysqld-auto.cnf: %s (err %v)", auto, err)
		inst.Restart(t)
		report("after restart")
	})

	t.Run("UD7_GTIDShapes", func(t *testing.T) {
		r := cmStart(t)
		var own string
		if err := r.admin.QueryRow("SELECT @@server_uuid").Scan(&own); err != nil {
			t.Fatal(err)
		}
		raw := func(when string) string {
			var g string
			if err := r.admin.QueryRow("SELECT @@GLOBAL.gtid_executed").Scan(&g); err != nil {
				t.Fatal(err)
			}
			t.Logf("%s: @@GLOBAL.gtid_executed = %q", when, g)
			return g
		}
		raw("fresh instance with dbpanel_repl created")
		conn, err := r.admin.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		execC := func(q string) {
			if _, err := conn.ExecContext(ctx, q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		execC("CREATE DATABASE g")
		execC("CREATE TABLE g.t (id INT PRIMARY KEY)")
		for i := 1; i <= 4; i++ {
			execC(fmt.Sprintf("INSERT INTO g.t VALUES (%d)", i))
		}
		raw("own transactions only")
		foreign := func(uuid string, nums ...int) {
			for _, n := range nums {
				execC(fmt.Sprintf("SET gtid_next='%s:%d'", uuid, n))
				execC(fmt.Sprintf("INSERT INTO g.t VALUES (%d)", 1000*n+len(uuid)+int(uuid[0])))
				execC("SET gtid_next='AUTOMATIC'")
			}
		}
		// Typed in upper case, a second foreign uuid, several intervals and gaps.
		foreign("AAAAAAAA-BBBB-CCCC-DDDD-EEEEEEEEEEEE", 1, 2, 3, 5, 7, 8)
		foreign("11111111-2222-3333-4444-555555555555", 1, 2, 4)
		g := raw("own + two foreign uuids, gaps (1-3:5:7-8 and 1-2:4)")
		var show string
		var f1, f2, f3, f4 sql.NullString
		if err := r.admin.QueryRow("SHOW MASTER STATUS").Scan(&f1, &f2, &f3, &f4, &show); err == nil {
			t.Logf("SHOW MASTER STATUS Executed_Gtid_Set = %q", show)
		} else {
			t.Logf("SHOW MASTER STATUS: %v", err)
		}
		r.inst.Restart(t)
		admin := rootDBOne(t, r)
		var after string
		if err := admin.QueryRow("SELECT @@GLOBAL.gtid_executed").Scan(&after); err != nil {
			t.Fatal(err)
		}
		t.Logf("after a restart: @@GLOBAL.gtid_executed = %q (same as before: %v)", after, after == g)
		for _, u := range []string{own, "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", "AAAAAAAA-BBBB-CCCC-DDDD-EEEEEEEEEEEE", "11111111-2222-3333-4444-555555555555", "99999999-9999-9999-9999-999999999999"} {
			t.Logf("GTIDHasUUID(raw, %q) = %v", u, mysql.GTIDHasUUID(after, u))
		}
		t.Logf("own server_uuid %q", own)
	})

	t.Run("UD8_CloneKeepsChannel", func(t *testing.T) {
		master := testmysql.Start(t, testmysql.Options{ExtraArgs: cloneArgs})
		replica := testmysql.Start(t, testmysql.Options{ExtraArgs: cloneArgs})
		mdb := rootDB(t, master)
		fillMaster(t, mdb)
		replUser(t, master)
		rdb := rootDB(t, replica)
		execAll(t, rdb, fmt.Sprintf("CHANGE REPLICATION SOURCE TO SOURCE_HOST='127.0.0.1', SOURCE_PORT=%d, SOURCE_USER='dbpanel_repl', SOURCE_PASSWORD=%s, SOURCE_AUTO_POSITION=1, SOURCE_SSL=1",
			master.Port, sqlLiteral(replPassword)))
		count := func(db *sql.DB, q string) int {
			var n int
			if err := db.QueryRow(q).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		rows := func(db *sql.DB) int {
			rs, err := db.Query("SHOW REPLICA STATUS")
			if err != nil {
				t.Fatal(err)
			}
			defer rs.Close()
			n := 0
			for rs.Next() {
				n++
			}
			return n
		}
		t.Logf("recipient before CLONE: SHOW REPLICA STATUS rows %d; mysql.slave_master_info rows %d; replication_connection_configuration rows %d",
			rows(rdb), count(rdb, "SELECT COUNT(*) FROM mysql.slave_master_info"), count(rdb, "SELECT COUNT(*) FROM performance_schema.replication_connection_configuration"))
		rig := rootRig(replica)
		done := rig.run(t, "mysql.cloneFrom", cloneParams(master))
		t.Logf("clone job: OK=%v Error=%q", done.OK, done.Error)
		after := rootDB(t, replica)
		t.Logf("recipient after CLONE (server restarted): SHOW REPLICA STATUS rows %d; mysql.slave_master_info rows %d; replication_connection_configuration rows %d",
			rows(after), count(after, "SELECT COUNT(*) FROM mysql.slave_master_info"), count(after, "SELECT COUNT(*) FROM performance_schema.replication_connection_configuration"))
	})

	t.Run("UD9_BackupLockVsLift", func(t *testing.T) {
		r := cmStart(t)
		if locked, err := mysql.LockWrites(ctx, r.admin); !locked || err != nil {
			t.Fatalf("LockWrites = %v, %v", locked, err)
		}
		holder, _ := cmPin(t, r.repl(t))
		if _, err := holder.ExecContext(ctx, "LOCK INSTANCE FOR BACKUP"); err != nil {
			t.Fatalf("LOCK INSTANCE FOR BACKUP: %s", cmErrno(err))
		}
		t.Log("dbpanel_repl holds LOCK INSTANCE FOR BACKUP")

		gate := mysql.NewLiftGate(filepath.Join(t.TempDir(), "lift", "lift.lock"))
		logf := func(level, format string, args ...any) { t.Logf("liftGate "+level+": "+format, args...) }
		const stepCap = 40 * time.Second
		overall := time.Now()

		bctx, cancel := context.WithTimeout(ctx, stepCap)
		start := time.Now()
		hold, err := gate.Begin(bctx, r.admin, logf)
		beginTook := time.Since(start)
		cancel()
		t.Logf("liftGate.Begin (SET GLOBAL super_read_only = OFF): took %v, %s", beginTook.Round(time.Millisecond), cmErrno(err))

		name := "dbp-0123456789abcdef0123456789abcdef-fedcba9876543210-0a1b2c3d-u"
		gctx, cancel := context.WithTimeout(ctx, stepCap)
		start = time.Now()
		conn, cerr := r.admin.Conn(gctx)
		var gerr error
		if cerr == nil {
			defer conn.Close()
			if _, gerr = conn.ExecContext(gctx, "SET SESSION sql_log_bin=0"); gerr == nil {
				_, gerr = conn.ExecContext(gctx, "GRANT SELECT ON `"+name+"`.* TO dbpanel_repl@'%'")
			}
		} else {
			gerr = cerr
		}
		grantTook := time.Since(start)
		cancel()
		t.Logf("marker GRANT: took %v, %s", grantTook.Round(time.Millisecond), cmErrno(gerr))

		var endErr error
		start = time.Now()
		if hold != nil {
			endErr = hold.End()
		}
		endTook := time.Since(start)
		t.Logf("hold.End (put back super_read_only = ON): took %v, %s", endTook.Round(time.Millisecond), cmErrno(endErr))
		total := time.Since(overall)
		ro, sro := cmFlags(t, r.admin)
		t.Logf("whole lift path took %v; flags afterwards read_only=%v super_read_only=%v", total.Round(time.Millisecond), ro, sro)
		for step, d := range map[string]time.Duration{"Begin": beginTook, "marker GRANT": grantTook, "End": endTook} {
			if d > 12*time.Second {
				t.Errorf("%s took %v, want it to return within 12 s", step, d)
			}
		}
	})

	t.Run("UD10_SuperReadOnlyWithOpenTxn", func(t *testing.T) {
		r := cmStart(t)
		execAll(t, r.admin, "CREATE DATABASE m", "CREATE TABLE m.t (id INT PRIMARY KEY)")
		a, aID := cmPin(t, rootDBOne(t, r))
		if _, err := a.ExecContext(ctx, "BEGIN"); err != nil {
			t.Fatal(err)
		}
		if _, err := a.ExecContext(ctx, "INSERT INTO m.t VALUES (1)"); err != nil {
			t.Fatal(err)
		}
		t.Logf("session %d holds an open, uncommitted transaction", aID)
		b, bID := cmPin(t, rootDBOne(t, r))
		if _, err := b.ExecContext(ctx, "SET SESSION lock_wait_timeout=2"); err != nil {
			t.Fatal(err)
		}
		bctx, cancel := context.WithTimeout(ctx, 40*time.Second)
		start := time.Now()
		_, err := b.ExecContext(bctx, "SET GLOBAL super_read_only=ON")
		took := time.Since(start)
		cancel()
		t.Logf("session %d SET GLOBAL super_read_only=ON with lock_wait_timeout=2: took %v, %s", bID, took.Round(time.Millisecond), cmErrno(err))
		ro, sro := cmFlags(t, r.admin)
		t.Logf("flags afterwards: read_only=%v super_read_only=%v", ro, sro)
		_, cerr := a.ExecContext(ctx, "COMMIT")
		t.Logf("the open transaction's COMMIT afterwards: %s", cmErrno(cerr))
		var n int
		r.admin.QueryRow("SELECT COUNT(*) FROM m.t").Scan(&n)
		t.Logf("rows in m.t after the COMMIT: %d", n)
		if took > 5*time.Second {
			t.Errorf("SET GLOBAL super_read_only took %v with lock_wait_timeout=2: it waits past the timeout", took)
		}
	})

	t.Run("UD11_ResetReplicaAllClearsRow", func(t *testing.T) {
		r := cmStart(t)
		execAll(t, r.admin, "CHANGE REPLICATION SOURCE TO SOURCE_HOST='127.0.0.1', SOURCE_PORT=1, SOURCE_USER='x', SOURCE_PASSWORD='y', SOURCE_AUTO_POSITION=1")
		rows := func() int {
			rs, err := r.admin.Query("SHOW REPLICA STATUS")
			if err != nil {
				t.Fatal(err)
			}
			defer rs.Close()
			n := 0
			for rs.Next() {
				n++
			}
			return n
		}
		before := rows()
		if err := mysql.ResetReplica(ctx, r.inst.Host()); err != nil {
			t.Fatalf("ResetReplica: %v", err)
		}
		after := rows()
		t.Logf("SHOW REPLICA STATUS rows: before ResetReplica %d, after %d", before, after)
		if before != 1 || after != 0 {
			t.Errorf("rows before/after = %d/%d, want 1/0", before, after)
		}
	})

	t.Run("UD12_UD13_Void", func(t *testing.T) {
		t.Skip("void (spec 12): no lift in a planned promote; the lease lock replaces the accepted-sign item")
	})

	t.Run("UD14_PinnedConnNoReconnect", func(t *testing.T) {
		r := cmStart(t)
		pool := rootDBOne(t, r)
		c, id := cmPin(t, pool)
		if v := cmMustQ(t, c, "SELECT GET_LOCK(?, 0)", cmSewa); !v.Valid || v.Int64 != 1 {
			t.Fatalf("GET_LOCK = %s", cmShow(v))
		}
		if _, err := r.admin.ExecContext(ctx, fmt.Sprintf("KILL %d", id)); err != nil {
			t.Fatal(err)
		}
		d, ok := cmWaitFree(r.admin, cmSewa, 5*time.Second)
		t.Logf("admin KILL %d: lock free %v after %v", id, ok, d)
		_, err1 := c.ExecContext(ctx, "SELECT 1")
		t.Logf("statement 1 on the killed pinned *sql.Conn (SELECT 1): %s", cmErrno(err1))
		own, err2 := cmQ(c, "SELECT IS_USED_LOCK(?) = CONNECTION_ID()", cmSewa)
		t.Logf("statement 2 on the killed pinned *sql.Conn (IS_USED_LOCK(sewa) = CONNECTION_ID()): value %s, %s", cmShow(own), cmErrno(err2))
		if err1 == nil {
			t.Error("statement 1 on the killed pinned Conn succeeded")
		}
		if err2 == nil {
			t.Error("statement 2 on the killed pinned Conn succeeded")
		}
		if err2 == nil && own.Valid && own.Int64 == 1 {
			t.Error("STOP RULE: a statement on the killed Conn succeeded and IS_USED_LOCK(...) = CONNECTION_ID() reads 1")
		}
		fresh := cmMustQ(t, rootDBOne(t, r), "SELECT IS_USED_LOCK(?) = CONNECTION_ID()", cmSewa)
		t.Logf("any new connection: IS_USED_LOCK(sewa) = CONNECTION_ID() reads %s", cmShow(fresh))
		if fresh.Valid && fresh.Int64 == 1 {
			t.Error("a new connection reads IS_USED_LOCK(sewa) = CONNECTION_ID() as 1")
		}
	})

	t.Run("UD15_PersistSurvivesRestart", func(t *testing.T) {
		r := cmStart(t)
		var load bool
		if err := r.admin.QueryRow("SELECT @@GLOBAL.persisted_globals_load").Scan(&load); err != nil {
			t.Fatal(err)
		}
		t.Logf("@@GLOBAL.persisted_globals_load = %v", load)
		if !load {
			t.Fatal("persisted_globals_load is OFF")
		}
		if locked, err := mysql.LockWrites(ctx, r.admin); !locked || err != nil {
			t.Fatalf("LockWrites = %v, %v", locked, err)
		}
		ro, sro := cmFlags(t, r.admin)
		t.Logf("after LockWrites: read_only=%v super_read_only=%v", ro, sro)
		r.inst.Restart(t)
		admin := rootDBOne(t, r)
		ro, sro = cmFlags(t, admin)
		t.Logf("after a mysqld restart: read_only=%v super_read_only=%v", ro, sro)
		if !ro || !sro {
			t.Errorf("flags after restart = %v/%v, want ON/ON", ro, sro)
		}
		auto, err := os.ReadFile(filepath.Join(r.inst.DataDir, "mysqld-auto.cnf"))
		t.Logf("mysqld-auto.cnf: %s (err %v)", auto, err)
	})

	t.Run("UD16_NullOnError", func(t *testing.T) {
		r := cmStart(t)
		long := strings.Repeat("x", 65)
		for _, fn := range []string{"IS_FREE_LOCK", "IS_USED_LOCK"} {
			for _, c := range []struct{ label, arg string }{
				{"NULL", "NULL"},
				{"''", "''"},
				{"65-character name", "'" + long + "'"},
				{"64-character name (control)", "'" + long[:64] + "'"},
			} {
				v, err := cmQ(r.admin, "SELECT "+fn+"("+c.arg+")")
				t.Logf("%s(%s) = %s, %s", fn, c.label, cmShow(v), cmErrno(err))
			}
		}
		// The same through a placeholder with a Go nil.
		v, err := cmQ(r.admin, "SELECT IS_FREE_LOCK(?)", nil)
		t.Logf("IS_FREE_LOCK(? bound to nil) = %s, %s", cmShow(v), cmErrno(err))
	})
}

// rootDBOne is a pool of the admin account of its own (root over the
// socket), so that a closed or killed session is not the shared pool's.
func rootDBOne(t *testing.T, r *cmRig) *sql.DB {
	t.Helper()
	db, err := sql.Open("mysql", r.inst.DSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// cmPinNew pins a new session of the admin account.
func cmPinNew(t *testing.T, r *cmRig) *sql.Conn {
	t.Helper()
	c, _ := cmPin(t, rootDBOne(t, r))
	return c
}
