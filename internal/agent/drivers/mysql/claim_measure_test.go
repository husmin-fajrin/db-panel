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
//	     id in IS_USED_LOCK and GET_LOCK(..,0) = 0. A vanished remote client
//	     is NOT MEASURABLE here (no packet dropping without a firewall rule);
//	     mysqld arms TCP keepalive on client sockets, the timers are
//	     wait_timeout=28800 and tcp_keepalive_time=7200: assume hours; only
//	     KILL or a restart frees the lock reliably.
//	UD3  the 64-character name dbp-<32>-<16>-<8>-u is accepted by GRANT
//	     (65 characters: errno 1059), shown exactly in SHOW GRANTS with
//	     sql_quote_show_create=ON and sql_mode='', still there after a
//	     restart, and not matched by the 5b-3c lockMarkerRe.
//	UD4  Threads_running, 20 s each, sampler offset 125 ms from the polls:
//	     idle mean 2.000 max 2; with both polls every 250 ms mean 2.000 max 2
//	     (a first run with the sampler phase-locked to the polls read max 4);
//	     81 statements idle against 241 with polls, mysqld CPU 0.24 s against
//	     0.27 s.
//	UD5  ReadPeer: wrong password errno 1045; locked account 3118; account
//	     over max_user_connections 1226; REQUIRE X509 without a client
//	     certificate 1045; 1044 and 2061 cannot be produced through ReadPeer;
//	     TLS failure after a greeting "remote error: tls: handshake failure";
//	     server without TLS "TLS requested but server does not support TLS";
//	     closed port "connect: connection refused"; SYN dropped (full accept
//	     queue) "dial tcp ...: i/o timeout" after the whole timeout;
//	     non-MySQL bytes and a blackhole both "invalid connection" (told
//	     apart only by whether a greeting was seen, which ReadPeer does not
//	     report).
//	UD6  mysql.configure{replica} writes read_only and super_read_only only
//	     in the option file block; performance_schema.persisted_variables
//	     stays empty; both read ON after the restart.
//	UD7  gtid_executed is lower case, one uuid per line sorted by uuid, lines
//	     separated by ",\n", intervals as 1-3:5:7-8; unchanged by a restart.
//	UD8  after CLONE the recipient has no channel row (SHOW REPLICA STATUS,
//	     mysql.slave_master_info, replication_connection_configuration: 0).
//	UD9' with LOCK INSTANCE FOR BACKUP held by dbpanel_repl: the lift
//	     (super_read_only = OFF) and the put-back (= ON) return at once, with
//	     or without lock_wait_timeout, when nothing else waits (9a). The
//	     real MarkPromote("dbp-nobody") returns after 10.0 s with errno 1205
//	     (the GRANT's lock_wait_timeout), flags ON/ON, no marker, nothing
//	     queued (9b). A GRANT whose client gave up keeps waiting on the
//	     server ("Waiting for backup lock"), holds up a later put-back (errno
//	     1205 after its lock_wait_timeout, flags read_only ON and
//	     super_read_only OFF) and lands when the lock goes (9c).
//	     OpenWrites returns at once (9d). metadata_locks shows the holder (9e).
//	     With another statement queued behind the backup lock (an application
//	     DDL sent during the lift, or a GRANT abandoned by its client) the
//	     real MarkPromote takes about 40 s (the GRANT's 10 s, then the 30 s
//	     restoreTimeout of the put-back, which has no lock_wait_timeout),
//	     returns with super_read_only OFF and only the GRANT's 1205 (the
//	     put-back failure is only logged); the put-back stays queued and lands
//	     with the release: the application DDL ran on the locked master, or
//	     the abandoned GRANT's marker landed (9f, 9g).
//	UD10 SET GLOBAL super_read_only = ON with another SUPER session's
//	     uncommitted transaction open and lock_wait_timeout=2 returned at once
//	     without error; the open transaction's COMMIT then failed with errno
//	     1290. Behind a backup lock alone the re-lock also returns at once;
//	     behind a queued GRANT it ends with errno 1205 after the 2 s
//	     lock_wait_timeout, or with errno 1317 when KILL QUERY is sent after
//	     2 s (UD10b).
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
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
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
	for i := 0; i < 30; i++ {
		r.mu.Lock()
		n := len(r.first)
		r.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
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
		if locked, err := mysql.CLILockWrites(ctx, r.admin); !locked || err != nil {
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
		if locked, err := mysql.CLILockWrites(ctx, r.admin); !locked || err != nil {
			t.Fatalf("LockWrites = %v, %v", locked, err)
		}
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

	t.Run("UD2_VanishedClient", func(t *testing.T) {
		// NOT MEASURABLE without dropping packets (a firewall rule or a
		// network namespace): a proxy or a stopped client process leaves the
		// kernel of the client side answering, so mysqld sees an idle
		// connection, not a dead one. What can be read is whether mysqld
		// arms TCP keepalive on a client socket, and the timeouts that would
		// end the session.
		r := cmStart(t)
		c, id := cmPin(t, r.repl(t))
		if v := cmMustQ(t, c, "SELECT GET_LOCK(?, 0)", cmSewa); !v.Valid || v.Int64 != 1 {
			t.Fatalf("GET_LOCK = %s", cmShow(v))
		}
		var wt, it, nrt int
		if err := r.admin.QueryRow("SELECT @@global.wait_timeout, @@global.interactive_timeout, @@global.net_read_timeout").Scan(&wt, &it, &nrt); err != nil {
			t.Fatal(err)
		}
		ka, _ := os.ReadFile("/proc/sys/net/ipv4/tcp_keepalive_time")
		t.Logf("server: wait_timeout=%d interactive_timeout=%d net_read_timeout=%d; host tcp_keepalive_time=%s", wt, it, nrt, strings.TrimSpace(string(ka)))
		timers := cmServerSocketTimers(t, r.inst.Port)
		t.Logf("session %d: server-side sockets of the mysqld port in /proc/net/tcp (timer 02 = keepalive armed): %q", id, timers)
		if wt != 28800 {
			t.Errorf("wait_timeout = %d, measured 28800", wt)
		}
		keep := false
		for _, tm := range timers {
			if strings.HasPrefix(tm, "02:") {
				keep = true
			}
		}
		t.Logf("mysqld arms TCP keepalive on this client socket: %v", keep)
		t.Log("a vanished remote client: NOT MEASURABLE here; a lock held by it is freed only by wait_timeout or kernel keepalive (hours), or by KILL or a restart (UD2 e, f)")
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
		if testing.Short() {
			t.Skip("40 s of sampling")
		}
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
			// The sampler is offset by 125 ms so that it is not phase-locked
			// with the polls.
			time.Sleep(125 * time.Millisecond)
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
		cpu := func() float64 {
			pid, _ := os.ReadFile(r.inst.PIDFile)
			b, err := os.ReadFile("/proc/" + strings.TrimSpace(string(pid)) + "/stat")
			if err != nil {
				return -1
			}
			f := strings.Fields(string(b[strings.LastIndex(string(b), ")")+2:]))
			ut, _ := strconv.ParseFloat(f[11], 64)
			st, _ := strconv.ParseFloat(f[12], 64)
			return (ut + st) / 100 // ticks of 1/100 s
		}
		questions := func() int64 {
			var n string
			var v int64
			if err := r.admin.QueryRow("SHOW GLOBAL STATUS LIKE 'Questions'").Scan(&n, &v); err != nil {
				t.Fatal(err)
			}
			return v
		}
		q0, c0 := questions(), cpu()
		bMax, bMean, bN := sample(false)
		q1, c1 := questions(), cpu()
		lMax, lMean, lN := sample(true)
		q2, c2 := questions(), cpu()
		t.Logf("statements during the baseline: %d (the sampler alone), mysqld CPU %.2f s; with polls: %d, CPU %.2f s", q1-q0, c1-c0, q2-q1, c2-c1)
		t.Logf("idle baseline 20 s: %d samples, Threads_running max %d, mean %.3f (the sampler counts itself)", bN, bMax, bMean)
		t.Logf("with both polls every 250 ms, 20 s: %d samples, Threads_running max %d, mean %.3f", lN, lMax, lMean)
		// The decision (keep 250 ms) rests on these two figures: the polls
		// cost under 0.2 s of mysqld CPU per 20 s (about 1 % of a core) and
		// are 160 extra statements, as many as were sent (2 polls x 80).
		dCPU := (c2 - c1) - (c1 - c0)
		extra := (q2 - q1) - (q1 - q0)
		t.Logf("verdict: 250 ms kept: polls cost %.2f s of mysqld CPU and %d extra statements per 20 s (mean +%.3f, max %d against %d)", dCPU, extra, lMean-bMean, lMax, bMax)
		if c0 >= 0 && dCPU >= 0.2 {
			t.Errorf("the polls cost %.2f s of mysqld CPU per 20 s, want under 0.2 s", dCPU)
		}
		if extra < 128 || extra > 192 {
			t.Errorf("the polls were %d extra statements, want 160 +-20%%", extra)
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

		// run reads the peer and asserts the measured class: the errno ("none"
		// for an error without one), a text the error holds, and what the
		// server's first bytes were.
		run := func(name string, c proto.PeerCred, seen func() string, timeout time.Duration, wantErrno, wantText, wantSeen string) {
			start := time.Now()
			st := mysql.ReadPeer(ctx, c, timeout)
			errno := "none"
			if m := cmErrnoRe.FindStringSubmatch(st.Err); m != nil {
				errno = m[1]
			}
			got := seen()
			t.Logf("%s: Reachable=%v errno=%s elapsed=%v seen=[%s] Err=%q", name, st.Reachable, errno, time.Since(start).Round(10*time.Millisecond), got, st.Err)
			if wantErrno == "" { // the control: reads
				if !st.Reachable || st.Err != "" {
					t.Errorf("%s: not read: %+v", name, st)
				}
			} else if st.Reachable || errno != wantErrno || !strings.Contains(st.Err, wantText) {
				t.Errorf("%s: Reachable=%v errno=%s Err=%q; measured errno %s and %q", name, st.Reachable, errno, st.Err, wantErrno, wantText)
			}
			if !strings.HasPrefix(got, wantSeen) {
				t.Errorf("%s: server's first bytes: %q, measured %q", name, got, wantSeen)
			}
		}
		const greeting1 = "MySQL greeting"
		via := func(target string) (proto.PeerCred, func() string) {
			rec := cmStartRecorder(t, target)
			c := cred
			c.Port = rec.port()
			return c, rec.seen
		}

		c, seen := via(upstream)
		run("control: right password", c, seen, 5*time.Second, "", "", greeting1)
		c, seen = via(upstream)
		c.Password = "Wrong'pw"
		run("wrong password", c, seen, 5*time.Second, "1045", "Access denied", greeting1)
		c, seen = via(upstream)
		c.User = "peerx"
		run("account REQUIRE X509, no client certificate", c, seen, 5*time.Second, "1045", "Access denied", greeting1)
		c, seen = via(upstream)
		c.User = "peerlock"
		run("account locked", c, seen, 5*time.Second, "3118", "Account is locked", greeting1)
		hold, err := r.open(t, "peerone", replPassword, "").Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		c, seen = via(upstream)
		c.User = "peerone"
		run("account at max_user_connections", c, seen, 5*time.Second, "1226", "max_user_connections", greeting1)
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
		if st.Reachable || cmErrnoRe.MatchString(st.Err) || !strings.Contains(st.Err, "tls: handshake failure") {
			t.Errorf("TLS failure after the greeting: %+v; measured: no errno, %q", st, "tls: handshake failure")
		}

		gone := cred
		gone.Port = closedPort(t)
		start = time.Now()
		st = mysql.ReadPeer(ctx, gone, 5*time.Second)
		t.Logf("closed port: Reachable=%v elapsed=%v seen=[no connection] Err=%q", st.Reachable, time.Since(start).Round(10*time.Millisecond), st.Err)
		if st.Reachable || cmErrnoRe.MatchString(st.Err) || !strings.Contains(st.Err, "connection refused") {
			t.Errorf("closed port: %+v; measured: no errno, connection refused", st)
		}

		// A host that drops the SYN: a listener whose accept queue is full
		// (it never accepts), so the kernel drops further SYNs and the dial
		// ends only by its timeout. (An address such as 192.0.2.1 is refused
		// at once in this sandbox, so it says nothing.)
		syn := cred
		syn.Port = cmFullBacklogListener(t)
		start = time.Now()
		st = mysql.ReadPeer(ctx, syn, 2*time.Second)
		synTook := time.Since(start)
		t.Logf("SYN-drop (listener with a full accept queue, 2 s timeout): Reachable=%v elapsed=%v Err=%q", st.Reachable, synTook.Round(10*time.Millisecond), st.Err)
		if st.Reachable || cmErrnoRe.MatchString(st.Err) {
			t.Errorf("SYN-drop: %+v; want not reachable and no errno", st)
		}
		if synTook >= 1500*time.Millisecond && strings.Contains(st.Err, "i/o timeout") {
			t.Log("SYN-drop: MEASURED, a dial timeout (i/o timeout after the whole timeout)")
		} else {
			t.Errorf("SYN-drop: the dial ended after %v with %q; measured a dial timeout (i/o timeout) after the whole 2 s", synTook, st.Err)
		}

		junk := listenOnce(t, func(conn net.Conn) { conn.Write([]byte("HTTP/1.1 400 Bad Request\r\n\r\n")) })
		jc, jseen := via(net.JoinHostPort("127.0.0.1", strconv.Itoa(junk)))
		run("listener sending non-MySQL bytes", jc, jseen, 5*time.Second, "none", "invalid connection", "non-MySQL bytes")

		hole := listenOnce(t, func(conn net.Conn) { time.Sleep(6 * time.Second) })
		hc, hseen := via(net.JoinHostPort("127.0.0.1", strconv.Itoa(hole)))
		run("blackhole (accepts, says nothing), 2 s timeout", hc, hseen, 2*time.Second, "none", "invalid connection", "no bytes")

		// A server without TLS (as someone stripping it would look).
		noTLS := cmStart(t, "tls-version=", "admin-tls-version=")
		execAll(t, noTLS.admin, "CREATE USER 'peer'@'%' IDENTIFIED BY "+sqlLiteral(replPassword))
		nup := net.JoinHostPort("127.0.0.1", strconv.Itoa(noTLS.inst.Port))
		nrec := cmStartRecorder(t, nup)
		nc := cred
		nc.Port = nrec.port()
		run("server offering no TLS (caching_sha2_password account)", nc, nrec.seen, 5*time.Second, "none", "TLS requested but server does not support TLS", greeting1)
		execAll(t, noTLS.admin, "CREATE USER 'peernative'@'%' IDENTIFIED WITH mysql_native_password BY "+sqlLiteral(replPassword))
		nrec2 := cmStartRecorder(t, nup)
		nc2 := cred
		nc2.User = "peernative"
		nc2.Port = nrec2.port()
		run("server offering no TLS (native password account)", nc2, nrec2.seen, 5*time.Second, "none", "TLS requested but server does not support TLS", greeting1)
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
		var nPersisted int
		if err := root.QueryRow("SELECT COUNT(*) FROM performance_schema.persisted_variables WHERE VARIABLE_NAME IN ('read_only','super_read_only')").Scan(&nPersisted); err != nil || nPersisted != 0 {
			t.Errorf("read_only/super_read_only in persisted_variables: %d, %v; measured: not persisted", nPersisted, err)
		}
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
		if ro, sro := cmFlags(t, root); !ro || !sro {
			t.Errorf("flags after restart = %v/%v, measured ON/ON from the option file", ro, sro)
		}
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
		ownSet := raw("own transactions only") // "<uuid>:<interval>"
		ownInterval := strings.TrimPrefix(ownSet, own)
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
		// One uuid per line, sorted by the uuid's text, lines joined by ",\n".
		lines := []string{"11111111-2222-3333-4444-555555555555:1-2:4", own + ownInterval, "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee:1-3:5:7-8"}
		sort.Strings(lines)
		wantSet := strings.Join(lines, ",\n")
		if g != wantSet || after != wantSet {
			t.Errorf("gtid_executed = %q, after restart %q; measured %q", g, after, wantSet)
		}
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
		if rows(rdb) != 1 {
			t.Fatalf("the recipient has no channel before the CLONE: %d rows", rows(rdb))
		}
		done := rig.run(t, "mysql.cloneFrom", cloneParams(master))
		t.Logf("clone job: OK=%v Error=%q", done.OK, done.Error)
		if !done.OK {
			t.Fatalf("the CLONE did not succeed: %s", done.Error)
		}
		after := rootDB(t, replica)
		t.Logf("recipient after CLONE (server restarted): SHOW REPLICA STATUS rows %d; mysql.slave_master_info rows %d; replication_connection_configuration rows %d",
			rows(after), count(after, "SELECT COUNT(*) FROM mysql.slave_master_info"), count(after, "SELECT COUNT(*) FROM performance_schema.replication_connection_configuration"))
		if n := rows(after) + count(after, "SELECT COUNT(*) FROM mysql.slave_master_info"); n != 0 {
			t.Errorf("channel rows after the CLONE: %d, measured 0", n)
		}
	})

	// U-D9' (spec 12, m7): the lift path under LOCK INSTANCE FOR BACKUP held
	// by dbpanel_repl (it has BACKUP_ADMIN), split so that a put-back blocked
	// directly by the backup lock can be told from one queued behind a
	// GRANT that waits.
	t.Run("UD9a_PutBackBehindBackupLockOnly", func(t *testing.T) {
		// No GRANT at all: lift, then put back, with the backup lock held.
		r := cmStart(t)
		if locked, err := mysql.CLILockWrites(ctx, r.admin); !locked || err != nil {
			t.Fatalf("LockWrites = %v, %v", locked, err)
		}
		b := r.holdBackup(t)
		lift, _ := cmPin(t, rootDBOne(t, r))
		d, err := cmTimed(func() error { _, err := lift.ExecContext(ctx, "SET GLOBAL super_read_only = OFF"); return err })
		t.Logf("lift SET GLOBAL super_read_only = OFF with the backup lock held: %v, %s; flags %s", d.Round(time.Millisecond), cmErrno(err), cmFlagsStr(t, r.admin))
		if err != nil {
			t.Fatalf("the lift itself failed: %s", cmErrno(err))
		}
		put, _ := cmPin(t, rootDBOne(t, r))
		if _, err := put.ExecContext(ctx, "SET SESSION lock_wait_timeout = 5"); err != nil {
			t.Fatal(err)
		}
		pctx, cancel := context.WithTimeout(ctx, 25*time.Second)
		d5, err5 := cmTimed(func() error { _, err := put.ExecContext(pctx, "SET GLOBAL super_read_only = ON"); return err })
		cancel()
		t.Logf("put-back SET GLOBAL super_read_only = ON, lock_wait_timeout=5, backup lock held, nothing else waiting: %v, %s; flags %s", d5.Round(time.Millisecond), cmErrno(err5), cmFlagsStr(t, r.admin))
		put2, put2ID := cmPin(t, rootDBOne(t, r))
		cctx, cancel := context.WithTimeout(ctx, 6*time.Second)
		dd, errd := cmTimed(func() error { _, err := put2.ExecContext(cctx, "SET GLOBAL super_read_only = ON"); return err })
		cancel()
		t.Logf("put-back with the default lock_wait_timeout, client gives up at 6 s: %v, %s; flags %s", dd.Round(time.Millisecond), cmErrno(errd), cmFlagsStr(t, r.admin))
		t.Logf("server threads right after the client gave up (session %d): %s", put2ID, cmProc(t, r.admin))
		b.release(t)
		settle := cmSettle(t, r.admin, 15*time.Second)
		t.Logf("after UNLOCK INSTANCE and %v of settling: flags %s; threads: %s", settle.Round(time.Millisecond), cmFlagsStr(t, r.admin), cmProc(t, r.admin))
		// What MySQL did: the backup lock alone holds up neither the lift nor
		// the put-back, with or without lock_wait_timeout.
		if err5 != nil || d5 > 2*time.Second || errd != nil || dd > 2*time.Second {
			t.Errorf("put-back behind the backup lock alone: lock_wait_timeout=5: %v, %s; default: %v, %s", d5, cmErrno(err5), dd, cmErrno(errd))
		}
		if got := cmFlagsStr(t, r.admin); got != "read_only=true super_read_only=true" {
			t.Errorf("flags after the put-backs = %s, want ON/ON", got)
		}
	})

	t.Run("UD9b_RealMarkPromotePath", func(t *testing.T) {
		// The product's own path of root's unlock-master: MarkPromote with
		// "dbp-nobody" through a real liftGate (its session sets
		// lock_wait_timeout = 10; the put-back is bounded by restoreTimeout).
		r := cmStart(t)
		if locked, err := mysql.CLILockWrites(ctx, r.admin); !locked || err != nil {
			t.Fatalf("LockWrites = %v, %v", locked, err)
		}
		b := r.holdBackup(t)
		gate := mysql.NewLiftGate(filepath.Join(t.TempDir(), "lift", "lift.lock"))
		logf := func(level, format string, args ...any) { t.Logf("liftGate "+level+": "+format, args...) }
		d, err := cmTimed(func() error { return mysql.MarkPromote(ctx, r.admin, gate, mysql.NobodyMarker, logf) })
		t.Logf("MarkPromote(%q) with the backup lock held: returned after %v: %s", mysql.NobodyMarker, d.Round(time.Millisecond), cmErrno(err))
		if err != nil {
			t.Logf("full error: %v", err)
		}
		t.Logf("immediately: flags %s; threads: %s", cmFlagsStr(t, r.admin), cmProc(t, r.admin))
		t.Logf("immediately: grants of dbpanel_repl: %q", cmGrants(t, r.admin))
		b.release(t)
		settle := cmSettle(t, r.admin, 20*time.Second)
		t.Logf("after UNLOCK INSTANCE and %v of settling: flags %s; threads: %s", settle.Round(time.Millisecond), cmFlagsStr(t, r.admin), cmProc(t, r.admin))
		t.Logf("after settling: grants of dbpanel_repl: %q", cmGrants(t, r.admin))
		time.Sleep(3 * time.Second)
		t.Logf("3 s later: flags %s; grants %q", cmFlagsStr(t, r.admin), cmGrants(t, r.admin))
		// The product's path under a held backup lock: the GRANT gives up at
		// its own lock_wait_timeout (10 s, 1205), the put-back lands at once,
		// no marker is written and nothing is left queued.
		if mysqlErrNumber(err) != 1205 || d < 9*time.Second || d >= 12*time.Second {
			t.Errorf("MarkPromote under a backup lock: %v, %s; measured on 2026-12-12: about 10 s and errno 1205", d, cmErrno(err))
		}
		if got := cmFlagsStr(t, r.admin); got != "read_only=true super_read_only=true" {
			t.Errorf("flags after MarkPromote = %s, want ON/ON", got)
		}
		if g := cmGrants(t, r.admin); len(g) != 0 {
			t.Errorf("a marker landed: %q", g)
		}
	})

	t.Run("UD9c_PutBackBehindAbandonedGrant", func(t *testing.T) {
		// A GRANT without lock_wait_timeout is abandoned by its client after
		// 3 s; then the put-back runs with lock_wait_timeout = 5.
		r := cmStart(t)
		if locked, err := mysql.CLILockWrites(ctx, r.admin); !locked || err != nil {
			t.Fatalf("LockWrites = %v, %v", locked, err)
		}
		b := r.holdBackup(t)
		lift, _ := cmPin(t, rootDBOne(t, r))
		if _, err := lift.ExecContext(ctx, "SET GLOBAL super_read_only = OFF"); err != nil {
			t.Fatal(err)
		}
		gconn, gid := cmPin(t, rootDBOne(t, r))
		gctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		gd, gerr := cmTimed(func() error {
			if _, err := gconn.ExecContext(gctx, "SET SESSION sql_log_bin=0"); err != nil {
				return err
			}
			_, err := gconn.ExecContext(gctx, "GRANT SELECT ON `dbp-nobody`.* TO dbpanel_repl@'%'")
			return err
		})
		cancel()
		t.Logf("GRANT (session %d, default lock_wait_timeout), client gives up at 3 s: %v, %s", gid, gd.Round(time.Millisecond), cmErrno(gerr))
		t.Logf("server threads after the client gave up: %s", cmProc(t, r.admin))
		put, _ := cmPin(t, rootDBOne(t, r))
		if _, err := put.ExecContext(ctx, "SET SESSION lock_wait_timeout = 5"); err != nil {
			t.Fatal(err)
		}
		pctx, cancel := context.WithTimeout(ctx, 25*time.Second)
		pd, perr := cmTimed(func() error { _, err := put.ExecContext(pctx, "SET GLOBAL super_read_only = ON"); return err })
		cancel()
		t.Logf("put-back lock_wait_timeout=5 with the abandoned GRANT still queued: %v, %s; flags %s", pd.Round(time.Millisecond), cmErrno(perr), cmFlagsStr(t, r.admin))
		t.Logf("threads: %s", cmProc(t, r.admin))
		b.release(t)
		settle := cmSettle(t, r.admin, 20*time.Second)
		t.Logf("after UNLOCK INSTANCE and %v of settling: flags %s; grants %q; threads: %s", settle.Round(time.Millisecond), cmFlagsStr(t, r.admin), cmGrants(t, r.admin), cmProc(t, r.admin))
		// A GRANT abandoned by its client keeps waiting on the server, holds
		// up the put-back (bounded only by the put-back's own
		// lock_wait_timeout), leaves super_read_only OFF, and lands after the
		// backup lock goes.
		if mysqlErrNumber(perr) != 1205 || pd < 3*time.Second || pd > 10*time.Second {
			t.Errorf("put-back behind an abandoned GRANT: %v, %s; measured on 2026-12-12: about 5 s and errno 1205", pd, cmErrno(perr))
		}
		if got := cmFlagsStr(t, r.admin); got != "read_only=true super_read_only=false" {
			t.Errorf("flags after the failed put-back = %s, measured read_only ON, super_read_only OFF", got)
		}
		if g := cmGrants(t, r.admin); len(g) != 1 {
			t.Errorf("grants after the backup lock went = %q, measured: the abandoned GRANT landed", g)
		}
	})

	t.Run("UD9d_OpenWritesUnderBackupLock", func(t *testing.T) {
		r := cmStart(t)
		if locked, err := mysql.CLILockWrites(ctx, r.admin); !locked || err != nil {
			t.Fatalf("LockWrites = %v, %v", locked, err)
		}
		b := r.holdBackup(t)
		octx, cancel := context.WithTimeout(ctx, 30*time.Second)
		d, err := cmTimed(func() error { return mysql.CLIOpenWrites(octx, r.admin) })
		cancel()
		t.Logf("OpenWrites (SET PERSIST super_read_only=OFF, read_only=OFF) with the backup lock held: %v, %s; flags %s", d.Round(time.Millisecond), cmErrno(err), cmFlagsStr(t, r.admin))
		b.release(t)
		if err != nil || d > 5*time.Second {
			t.Errorf("OpenWrites under a backup lock: %v, %s; measured on 2026-12-12: at once, no error", d, cmErrno(err))
		}
	})

	t.Run("UD9e_MetadataLocksShowHolder", func(t *testing.T) {
		r := cmStart(t)
		var enabled string
		if err := r.admin.QueryRow("SELECT ENABLED FROM performance_schema.setup_instruments WHERE NAME = 'wait/lock/metadata/sql/mdl'").Scan(&enabled); err != nil {
			t.Fatal(err)
		}
		b := r.holdBackup(t)
		rows, err := r.admin.Query(`SELECT l.OBJECT_TYPE, l.LOCK_TYPE, l.LOCK_STATUS, IFNULL(t.PROCESSLIST_ID, 0)
			FROM performance_schema.metadata_locks l JOIN performance_schema.threads t ON t.THREAD_ID = l.OWNER_THREAD_ID
			WHERE l.OBJECT_TYPE = 'BACKUP LOCK'`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var got []string
		var holders []uint64
		for rows.Next() {
			var ot, lt, ls string
			var pid uint64
			if err := rows.Scan(&ot, &lt, &ls, &pid); err != nil {
				t.Fatal(err)
			}
			got = append(got, fmt.Sprintf("%s/%s/%s/session %d", ot, lt, ls, pid))
			holders = append(holders, pid)
		}
		t.Logf("setup_instruments wait/lock/metadata/sql/mdl ENABLED=%s; BACKUP LOCK rows: %q (holder is session %d)", enabled, got, b.id)
		if enabled != "YES" || len(holders) != 1 || holders[0] != b.id {
			t.Errorf("metadata_locks: enabled=%s, holders %v, want YES and [%d]", enabled, holders, b.id)
		}
	})

	// U-D9'f: the real path of root's unlock-master (MarkPromote("dbp-nobody")
	// through a real liftGate, put-back on liftHold.conn exactly as shipped)
	// while the backup lock is held AND another statement waits behind it.
	// A characterisation of today's code.
	for _, v := range []struct {
		name       string
		wantDB     int // appx exists afterwards
		wantMarker int // dbp- grants afterwards
		queue      func(t *testing.T, r *cmRig) (join func())
	}{
		{"UD9f_RealPathWithQueuedAppDDL", 1, 0, func(t *testing.T, r *cmRig) func() {
			// An application session (SUPER) sends a DDL with the default
			// lock_wait_timeout 2 s into the path, while the lift has
			// super_read_only OFF and the GRANT waits for the backup lock. (Sent
			// before the path, the DDL is refused at once with 1290: nothing
			// queues while super_read_only is ON.)
			app, _ := cmPin(t, rootDBOne(t, r))
			done := make(chan error, 1)
			go func() {
				time.Sleep(2 * time.Second)
				_, err := app.ExecContext(context.Background(), "CREATE DATABASE appx")
				done <- err
			}()
			return func() {
				err := <-done
				t.Logf("the application DDL ended with %s", cmErrno(err))
			}
		}},
		{"UD9g_RealPathWithAbandonedGrant", 0, 1, func(t *testing.T, r *cmRig) func() {
			// A GRANT whose client gave up after 1 s.
			g, _ := cmPin(t, rootDBOne(t, r))
			gctx, cancel := context.WithTimeout(ctx, time.Second)
			g.ExecContext(gctx, "SET SESSION sql_log_bin=0")
			g.ExecContext(gctx, "GRANT SELECT ON `dbp-nobody`.* TO dbpanel_repl@'%'")
			cancel()
			return func() {}
		}},
	} {
		t.Run(v.name, func(t *testing.T) {
			r := cmStart(t)
			if locked, err := mysql.CLILockWrites(ctx, r.admin); !locked || err != nil {
				t.Fatalf("LockWrites = %v, %v", locked, err)
			}
			b := r.holdBackup(t)
			join := v.queue(t, r)
			time.Sleep(500 * time.Millisecond)
			t.Logf("queued before the path: %s", cmProc(t, r.admin))
			gate := mysql.NewLiftGate(filepath.Join(t.TempDir(), "lift", "lift.lock"))
			start := time.Now()
			logf := func(level, format string, args ...any) {
				t.Logf("liftGate %s at +%v: "+format, append([]any{level, time.Since(start).Round(100 * time.Millisecond)}, args...)...)
			}
			pctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
			d, err := cmTimed(func() error { return mysql.MarkPromote(pctx, r.admin, gate, mysql.NobodyMarker, logf) })
			cancel()
			t.Logf("MarkPromote(%q): total %v: %s", mysql.NobodyMarker, d.Round(100*time.Millisecond), cmErrno(err))
			t.Logf("full error: %v", err)
			flagsDuring := cmFlagsStr(t, r.admin)
			t.Logf("immediately after the path returned: flags %s; grants %q; threads: %s", flagsDuring, cmGrants(t, r.admin), cmProc(t, r.admin))
			b.release(t)
			join()
			settle := cmSettle(t, r.admin, 20*time.Second)
			flagsAfter := cmFlagsStr(t, r.admin)
			grantsAfter := cmGrants(t, r.admin)
			t.Logf("after UNLOCK INSTANCE and %v of settling: flags %s; grants %q; threads: %s", settle.Round(time.Millisecond), flagsAfter, grantsAfter, cmProc(t, r.admin))
			time.Sleep(3 * time.Second)
			t.Logf("3 s later: flags %s; grants %q", cmFlagsStr(t, r.admin), cmGrants(t, r.admin))
			// Today's code, a second statement queued behind the backup lock:
			// the GRANT ends at 10 s (1205), the put-back on liftHold.conn has
			// no lock_wait_timeout and gives up only at restoreTimeout (30 s),
			// so the path takes about 40 s, returns with super_read_only OFF
			// (the put-back stays queued), and only the GRANT's error reaches
			// the caller. The brief's 12 s criterion fails for this run.
			if mysqlErrNumber(err) != 1205 || d < 35*time.Second || d > 50*time.Second {
				t.Errorf("MarkPromote with a statement queued: %v, %s; measured on 2026-12-12: about 40 s and errno 1205", d, cmErrno(err))
			}
			if strings.Contains(fmt.Sprint(err), "super_read_only = ON") {
				t.Errorf("the put-back failure reached the caller: %v; measured: it is only logged", err)
			}
			if flagsDuring != "read_only=true super_read_only=false" {
				t.Errorf("flags when the path returned = %s, measured read_only ON, super_read_only OFF", flagsDuring)
			}
			if flagsAfter != "read_only=true super_read_only=true" {
				t.Errorf("flags after the lock went = %s, measured ON/ON (the queued put-back landed)", flagsAfter)
			}
			if len(grantsAfter) != v.wantMarker {
				t.Errorf("grants after the lock went = %q, want %d", grantsAfter, v.wantMarker)
			}
			var nDB int
			if err := r.admin.QueryRow("SELECT COUNT(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = 'appx'").Scan(&nDB); err != nil || nDB != v.wantDB {
				t.Errorf("database appx exists = %d (%v), want %d", nDB, err, v.wantDB)
			}
		})
	}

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

	t.Run("UD10b_BoundedRelockBehindBackupLock", func(t *testing.T) {
		// A case that CAN block: dbpanel_repl holds the backup lock, and the
		// guard's re-lock (SET GLOBAL super_read_only = ON) runs on a session
		// with lock_wait_timeout = 2 (spec 14 item 1), then, as the U-D10
		// fallback, with the default timeout and KILL QUERY after 2 s.
		r := cmStart(t)
		if locked, err := mysql.CLILockWrites(ctx, r.admin); !locked || err != nil {
			t.Fatalf("LockWrites = %v, %v", locked, err)
		}
		lift, _ := cmPin(t, rootDBOne(t, r))
		if _, err := lift.ExecContext(ctx, "SET GLOBAL super_read_only = OFF"); err != nil {
			t.Fatal(err)
		}
		b := r.holdBackup(t)
		a, _ := cmPin(t, rootDBOne(t, r))
		if _, err := a.ExecContext(ctx, "SET SESSION lock_wait_timeout=2"); err != nil {
			t.Fatal(err)
		}
		actx, cancel := context.WithTimeout(ctx, 25*time.Second)
		d, err := cmTimed(func() error { _, err := a.ExecContext(actx, "SET GLOBAL super_read_only=ON"); return err })
		cancel()
		t.Logf("re-lock with lock_wait_timeout=2 behind a backup lock: %v, %s; flags %s", d.Round(time.Millisecond), cmErrno(err), cmFlagsStr(t, r.admin))

		// Now a statement that does wait: a GRANT without lock_wait_timeout
		// queued behind the backup lock (abandoned by its client after 1 s,
		// still waiting on the server) holds up the re-lock behind it.
		lift2, _ := cmPin(t, rootDBOne(t, r))
		if _, err := lift2.ExecContext(ctx, "SET GLOBAL super_read_only = OFF"); err != nil {
			t.Fatal(err)
		}
		gconn, _ := cmPin(t, rootDBOne(t, r))
		gctx, gcancel := context.WithTimeout(ctx, time.Second)
		gconn.ExecContext(gctx, "SET SESSION sql_log_bin=0")
		gconn.ExecContext(gctx, "GRANT SELECT ON `dbp-nobody`.* TO dbpanel_repl@'%'")
		gcancel()
		t.Logf("threads with the GRANT queued: %s", cmProc(t, r.admin))
		a2, _ := cmPin(t, rootDBOne(t, r))
		if _, err := a2.ExecContext(ctx, "SET SESSION lock_wait_timeout=2"); err != nil {
			t.Fatal(err)
		}
		a2ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
		d2, err2 := cmTimed(func() error { _, err := a2.ExecContext(a2ctx, "SET GLOBAL super_read_only=ON"); return err })
		cancel()
		t.Logf("re-lock with lock_wait_timeout=2 behind a queued GRANT and a backup lock: %v, %s; flags %s", d2.Round(time.Millisecond), cmErrno(err2), cmFlagsStr(t, r.admin))

		k, kid := cmPin(t, rootDBOne(t, r))
		killed := make(chan error, 1)
		go func() {
			time.Sleep(2 * time.Second)
			_, err := r.admin.ExecContext(ctx, fmt.Sprintf("KILL QUERY %d", kid))
			killed <- err
		}()
		kctx, cancel := context.WithTimeout(ctx, 25*time.Second)
		kd, kerr := cmTimed(func() error { _, err := k.ExecContext(kctx, "SET GLOBAL super_read_only=ON"); return err })
		cancel()
		if err := <-killed; err != nil {
			t.Errorf("KILL QUERY: %v", err)
		}
		t.Logf("re-lock with the default timeout, admin KILL QUERY %d after 2 s: %v, %s; flags %s", kid, kd.Round(time.Millisecond), cmErrno(kerr), cmFlagsStr(t, r.admin))
		if _, err := k.ExecContext(ctx, "SELECT 1"); err != nil {
			t.Logf("session after KILL QUERY: %s", cmErrno(err))
		} else {
			t.Log("session after KILL QUERY: still usable")
		}
		b.release(t)
		if err != nil || d > 2*time.Second {
			t.Errorf("re-lock behind a backup lock alone: %v, %s; measured: at once", d, cmErrno(err))
		}
		if mysqlErrNumber(err2) != 1205 || d2 < time.Second || d2 > 6*time.Second {
			t.Errorf("re-lock with lock_wait_timeout=2 behind a queued GRANT: %v, %s; measured: about 2 s, errno 1205", d2, cmErrno(err2))
		}
		if mysqlErrNumber(kerr) != 1317 || kd > 5*time.Second {
			t.Errorf("re-lock ended by KILL QUERY: %v, %s; measured: about 2 s, errno 1317", kd, cmErrno(kerr))
		}
	})

	// U-D17 (spec 12), recorded only; no rule of the design depends on it
	// (R-D11 wording only). Each outcome is logged with its errno and the
	// thread's state 1.5 s after the statement was sent.
	t.Run("UD17a_LiftBehindQueuedGrant", func(t *testing.T) {
		// Both flags ON, backup lock held, a GRANT abandoned by its client
		// and still queued; then SET GLOBAL super_read_only = OFF from a
		// root session with the default lock_wait_timeout (the client gives
		// up after 4 s). Does the lift wait?
		r := cmStart(t)
		if locked, err := mysql.CLILockWrites(ctx, r.admin); !locked || err != nil {
			t.Fatalf("LockWrites = %v, %v", locked, err)
		}
		b := r.holdBackup(t)
		g, gid := cmPin(t, rootDBOne(t, r))
		gctx, cancel := context.WithTimeout(ctx, time.Second)
		g.ExecContext(gctx, "SET SESSION sql_log_bin=0")
		_, gerr := g.ExecContext(gctx, "GRANT SELECT ON `dbp-nobody`.* TO dbpanel_repl@'%'")
		cancel()
		t.Logf("GRANT (session %d) abandoned after 1 s: %s; threads: %s", gid, cmErrno(gerr), cmProc(t, r.admin))
		lift, lid := cmPin(t, rootDBOne(t, r))
		cmProbe(t, r.admin, lift, lid, "SET GLOBAL super_read_only = OFF behind the queued GRANT", "SET GLOBAL super_read_only = OFF", 4*time.Second)
		t.Logf("flags after the lift attempt: %s; threads: %s", cmFlagsStr(t, r.admin), cmProc(t, r.admin))
		b.release(t)
		settle := cmSettle(t, r.admin, 20*time.Second)
		t.Logf("after UNLOCK INSTANCE and %v of settling: flags %s; grants %q; threads: %s", settle.Round(time.Millisecond), cmFlagsStr(t, r.admin), cmGrants(t, r.admin), cmProc(t, r.admin))
	})

	t.Run("UD17b_ReplStatementsWithBackupLock", func(t *testing.T) {
		// Both flags ON, the backup lock held by another session (root); as
		// dbpanel_repl, every statement the account can send (those the
		// agent and the candidate use, and those a hostile holder of its
		// password could add). Does any of them wait, rather than be refused
		// at once by read_only or a missing privilege?
		r := cmStart(t)
		if locked, err := mysql.CLILockWrites(ctx, r.admin); !locked || err != nil {
			t.Fatalf("LockWrites = %v, %v", locked, err)
		}
		holder, hid := cmPin(t, rootDBOne(t, r))
		if _, err := holder.ExecContext(ctx, "LOCK INSTANCE FOR BACKUP"); err != nil {
			t.Fatalf("LOCK INSTANCE FOR BACKUP: %s", cmErrno(err))
		}
		t.Logf("backup lock held by session %d (root); flags %s", hid, cmFlagsStr(t, r.admin))
		pw := "'" + strings.ReplaceAll(strings.ReplaceAll(replPassword, `\`, `\\`), "'", "''") + "'"
		stmts := []string{
			"SELECT @@global.read_only, @@global.super_read_only, @@global.gtid_executed",
			"SHOW REPLICA STATUS",
			"SHOW GRANTS",
			"SELECT GET_LOCK('dbp-ud17-sign', 0)",
			"SELECT IS_FREE_LOCK('dbp-ud17-sign')",
			"SET SESSION lock_wait_timeout = 3",
			"SET PASSWORD = " + pw,
			"ALTER USER CURRENT_USER() IDENTIFIED BY " + pw,
			"ALTER USER CURRENT_USER() ATTRIBUTE '{\"ud17\": 1}'",
			"GRANT SELECT ON `dbp-ud17`.* TO dbpanel_repl@'%'",
			"REVOKE SELECT ON `dbp-ud17`.* FROM dbpanel_repl@'%'",
			"CREATE DATABASE ud17b",
			"CREATE TEMPORARY TABLE test.ud17t (a INT)",
			"CREATE USER ud17u@'%'",
			"DROP USER IF EXISTS ud17u@'%'",
			"FLUSH PRIVILEGES",
			"FLUSH TABLES",
			"FLUSH BINARY LOGS",
			"LOCK TABLES mysql.user READ",
			"SET GLOBAL read_only = OFF",
			"SET GLOBAL super_read_only = ON",
			"SET PERSIST read_only = ON",
			"RESET PERSIST IF EXISTS read_only",
			"PURGE BINARY LOGS TO 'binlog.999999'",
			"RESET BINARY LOGS AND GTIDS",
			"CHANGE REPLICATION SOURCE TO SOURCE_HOST='127.0.0.1'",
			"STOP REPLICA",
			"START REPLICA",
			"RESET REPLICA ALL",
			"ANALYZE TABLE mysql.user",
			"INSERT INTO mysql.user (Host, User) VALUES ('x', 'ud17')",
			"ALTER INSTANCE ROTATE INNODB MASTER KEY",
			"LOCK INSTANCE FOR BACKUP",
			"UNLOCK INSTANCE",
			"DO SLEEP(0)",
			"KILL QUERY 1",
		}
		for _, q := range stmts {
			c, id := cmPin(t, r.repl(t))
			cmProbe(t, r.admin, c, id, "dbpanel_repl", q, 3*time.Second)
			c.Close()
		}
		if _, err := holder.ExecContext(ctx, "UNLOCK INSTANCE"); err != nil {
			t.Errorf("UNLOCK INSTANCE: %s", cmErrno(err))
		}
		settle := cmSettle(t, r.admin, 20*time.Second)
		t.Logf("after UNLOCK INSTANCE and %v of settling: flags %s; grants %q; threads: %s", settle.Round(time.Millisecond), cmFlagsStr(t, r.admin), cmGrants(t, r.admin), cmProc(t, r.admin))
	})

	t.Run("UD17c_PrivilegedDDLAndGrantWithFlagsOn", func(t *testing.T) {
		// Both flags ON, the backup lock held by dbpanel_repl; as root: does a
		// DDL or a GRANT queue (U-D9g says a GRANT does)? Then, in a second
		// part, statements abandoned by their clients stay queued while the
		// backup lock is released and the flags stay ON: refused with 1290,
		// or do they run?
		r := cmStart(t)
		if locked, err := mysql.CLILockWrites(ctx, r.admin); !locked || err != nil {
			t.Fatalf("LockWrites = %v, %v", locked, err)
		}
		b := r.holdBackup(t)
		for _, q := range []string{
			"CREATE DATABASE ud17c",
			"GRANT SELECT ON `dbp-ud17`.* TO dbpanel_repl@'%'",
			"CREATE USER ud17u@'%'",
			"ALTER USER dbpanel_repl@'%' ATTRIBUTE '{\"ud17\": 1}'",
			"CREATE TABLE mysql.ud17x (a INT)",
			"SET GLOBAL max_connections = 500",
			"SET PERSIST max_connections = 500",
			"FLUSH TABLES",
			"UPDATE mysql.user SET max_questions = 0 WHERE User = 'ud17'",
		} {
			c, id := cmPin(t, rootDBOne(t, r))
			cmProbe(t, r.admin, c, id, "root", q, 3*time.Second)
			c.Close()
		}
		// Part two: leave a DDL and a GRANT queued, release, flags stay ON.
		type queued struct {
			q    string
			done chan error
		}
		var qs []queued
		for _, q := range []string{"CREATE DATABASE ud17c2", "GRANT SELECT ON `dbp-ud17c`.* TO dbpanel_repl@'%'"} {
			c, _ := cmPin(t, rootDBOne(t, r))
			e := queued{q: q, done: make(chan error, 1)}
			go func() {
				_, err := c.ExecContext(ctx, q)
				e.done <- err
			}()
			qs = append(qs, e)
		}
		time.Sleep(2 * time.Second)
		t.Logf("queued while the backup lock is held: %s; flags %s", cmProc(t, r.admin), cmFlagsStr(t, r.admin))
		b.release(t)
		for _, e := range qs {
			select {
			case err := <-e.done:
				t.Logf("after UNLOCK INSTANCE, flags still %s: %s ended with %s", cmFlagsStr(t, r.admin), e.q, cmErrno(err))
			case <-time.After(15 * time.Second):
				t.Logf("after UNLOCK INSTANCE: %s did not end within 15 s; threads: %s", e.q, cmProc(t, r.admin))
			}
		}
		var nDB int
		if err := r.admin.QueryRow("SELECT COUNT(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME LIKE 'ud17c%'").Scan(&nDB); err != nil {
			t.Logf("databases ud17c*: %v", err)
		} else {
			t.Logf("databases ud17c* that exist afterwards: %d; grants %q; flags %s", nDB, cmGrants(t, r.admin), cmFlagsStr(t, r.admin))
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
		if locked, err := mysql.CLILockWrites(ctx, r.admin); !locked || err != nil {
			t.Fatalf("LockWrites = %v, %v", locked, err)
		}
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
		if locked, err := mysql.CLILockWrites(ctx, r.admin); !locked || err != nil {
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
				switch c.label {
				case "NULL", "''":
					if mysqlErrNumber(err) != 3057 || v.Valid {
						t.Errorf("%s(%s) = %s, %s; measured errno 3057", fn, c.label, cmShow(v), cmErrno(err))
					}
				case "65-character name":
					if mysqlErrNumber(err) != 4163 || v.Valid {
						t.Errorf("%s(%s) = %s, %s; measured errno 4163", fn, c.label, cmShow(v), cmErrno(err))
					}
				}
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
	return untaggedRootDB(t, r.inst)
}

// untaggedRootDB is a root pool on inst whose sessions do not carry the
// agent's program_name (DSN tags every session the agent and root's CLI
// open): an operator's or an application's sessions, which a put-back may
// kill (S5).
func untaggedRootDB(t *testing.T, inst *testmysql.Instance) *sql.DB {
	t.Helper()
	cfg, err := gomysql.ParseDSN(inst.DSN())
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnectionAttributes = ""
	c, err := gomysql.NewConnector(cfg)
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(c)
	t.Cleanup(func() { db.Close() })
	return db
}

// cmPinNew pins a new session of the admin account.
func cmPinNew(t *testing.T, r *cmRig) *sql.Conn {
	t.Helper()
	c, _ := cmPin(t, rootDBOne(t, r))
	return c
}

// cmBackup is a session of dbpanel_repl holding LOCK INSTANCE FOR BACKUP.
type cmBackup struct {
	conn *sql.Conn
	id   uint64
}

func (r *cmRig) holdBackup(t *testing.T) *cmBackup {
	t.Helper()
	conn, id := cmPin(t, r.repl(t))
	if _, err := conn.ExecContext(context.Background(), "LOCK INSTANCE FOR BACKUP"); err != nil {
		t.Fatalf("LOCK INSTANCE FOR BACKUP: %s", cmErrno(err))
	}
	return &cmBackup{conn: conn, id: id}
}

func (b *cmBackup) release(t *testing.T) {
	t.Helper()
	if _, err := b.conn.ExecContext(context.Background(), "UNLOCK INSTANCE"); err != nil {
		t.Fatalf("UNLOCK INSTANCE: %s", cmErrno(err))
	}
}

func cmTimed(f func() error) (time.Duration, error) {
	start := time.Now()
	err := f()
	return time.Since(start), err
}

func cmFlagsStr(t *testing.T, db *sql.DB) string {
	t.Helper()
	ro, sro := cmFlags(t, db)
	return fmt.Sprintf("read_only=%v super_read_only=%v", ro, sro)
}

// cmProc lists the other sessions that are not idle, one text.
func cmProc(t *testing.T, db *sql.DB) string {
	t.Helper()
	rows, err := db.Query(`SELECT ID, USER, COMMAND, TIME, IFNULL(STATE, ''), LEFT(IFNULL(INFO, ''), 60)
		FROM information_schema.PROCESSLIST WHERE ID <> CONNECTION_ID() AND COMMAND NOT IN ('Sleep', 'Daemon') ORDER BY ID`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, tm uint64
		var user, cmd, state, info string
		if err := rows.Scan(&id, &user, &cmd, &tm, &state, &info); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("[%d %s %s %ds %q %q]", id, user, cmd, tm, state, info))
	}
	if len(out) == 0 {
		return "none"
	}
	return strings.Join(out, " ")
}

// cmThreadState is the thread id's row of the process list as one text:
// "gone" when there is none.
func cmThreadState(t *testing.T, db *sql.DB, id uint64) string {
	t.Helper()
	var cmd, state, info string
	var tm uint64
	err := db.QueryRow("SELECT COMMAND, TIME, IFNULL(STATE, ''), LEFT(IFNULL(INFO, ''), 50) FROM information_schema.PROCESSLIST WHERE ID = ?", id).Scan(&cmd, &tm, &state, &info)
	if err == sql.ErrNoRows {
		return "gone"
	}
	if err != nil {
		return "unreadable: " + err.Error()
	}
	return fmt.Sprintf("%s %ds %q %q", cmd, tm, state, info)
}

// cmProbe sends stmt on conn (session id) and gives up after limit; it logs
// the outcome (errno or none, how long it took) and the thread's state 1.5 s
// after the send. A statement still waiting when the client gives up gets a
// KILL QUERY from admin so that it does not stay queued for the next probe.
func cmProbe(t *testing.T, admin *sql.DB, conn *sql.Conn, id uint64, who, stmt string, limit time.Duration) {
	t.Helper()
	pctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	type res struct {
		err error
		d   time.Duration
	}
	out := make(chan res, 1)
	go func() {
		d, err := cmTimed(func() error { _, err := conn.ExecContext(pctx, stmt); return err })
		out <- res{err, d}
	}()
	time.Sleep(1500 * time.Millisecond)
	state := cmThreadState(t, admin, id)
	r := <-out
	verdict := "ended"
	if pctx.Err() != nil {
		verdict = "WAITED until the client gave up"
	}
	killed := ""
	if pctx.Err() != nil {
		_, kerr := admin.Exec(fmt.Sprintf("KILL QUERY %d", id))
		killed = fmt.Sprintf("; KILL QUERY: %s", cmErrno(kerr))
		time.Sleep(200 * time.Millisecond)
		killed += "; thread afterwards: " + cmThreadState(t, admin, id)
	}
	t.Logf("%s: %q: %s after %v: %s; thread at 1.5 s: %s%s", who, stmt, verdict, r.d.Round(10*time.Millisecond), cmErrno(r.err), state, killed)
}

// cmSettle waits until no other session is running a statement, or max.
func cmSettle(t *testing.T, db *sql.DB, max time.Duration) time.Duration {
	t.Helper()
	start := time.Now()
	for time.Since(start) < max {
		if cmProc(t, db) == "none" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	return time.Since(start)
}

// cmGrants is the dbp- grants of dbpanel_repl@%.
func cmGrants(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query("SHOW GRANTS FOR dbpanel_repl@'%'")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var l string
		if err := rows.Scan(&l); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(l, "dbp-") {
			out = append(out, l)
		}
	}
	return out
}

// cmServerSocketTimers reads /proc/net/tcp for the established sockets whose
// local port is the mysqld port and returns "<timer>:<when>" for each (timer
// 02 is keepalive).
func cmServerSocketTimers(t *testing.T, port int) []string {
	t.Helper()
	b, err := os.ReadFile("/proc/net/tcp")
	if err != nil {
		t.Logf("/proc/net/tcp: %v", err)
		return nil
	}
	want := fmt.Sprintf(":%04X", port)
	var out []string
	for _, l := range strings.Split(string(b), "\n")[1:] {
		f := strings.Fields(l)
		if len(f) < 6 || !strings.HasSuffix(f[1], want) || f[3] != "01" {
			continue
		}
		out = append(out, f[5])
	}
	return out
}

// cmFullBacklogListener returns the port of a listener with a backlog of
// zero that never accepts and whose queue is already full, so that the next
// SYN is dropped and a dial ends by its timeout.
func cmFullBacklogListener(t *testing.T) int {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Close(fd) })
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Listen(fd, 0); err != nil {
		t.Fatal(err)
	}
	sa, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}
	port := sa.(*syscall.SockaddrInet4).Port
	for i := 0; i < 4; i++ {
		c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 300*time.Millisecond)
		if err == nil {
			t.Cleanup(func() { c.Close() })
		}
	}
	return port
}
