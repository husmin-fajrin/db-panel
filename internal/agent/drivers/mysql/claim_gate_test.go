package mysql_test

import (
	"bufio"
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The U-D9h gate (spec 12, R219, R220). Each case is a subtest of
// TestClaimMeasurements and runs in a process of its own:
//
//	go test ./internal/agent/drivers/mysql/ -run '^TestClaimMeasurements$/^<case>$' -count=1 -timeout 9m -v
//
// What every case asserts (spec 12): the path is back within 12 s (4 s on
// the quarantine path) with both flags ON; a put-back error, if any,
// reaches the caller; the application DDL never runs; after UNLOCK
// INSTANCE and 3 s no new marker and no new database; the backup lock
// holder is not killed, except by the escalation at quarantine or rebuild
// end.

const cmOnOn = "read_only=true super_read_only=true"

// cmState is the STATE of session id ("" when it is gone).
func cmState(db *sql.DB, id uint64) string {
	var st sql.NullString
	if err := db.QueryRow("SELECT STATE FROM information_schema.PROCESSLIST WHERE ID = ?", id).Scan(&st); err != nil {
		return ""
	}
	return st.String
}

// cmWaitState polls until session id is in state, or max.
func cmWaitState(db *sql.DB, id uint64, state string, max time.Duration) bool {
	end := time.Now().Add(max)
	for time.Now().Before(end) {
		if cmState(db, id) == state {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// all is every line logged.
func (l *liftLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

// cmAlive reports whether session id still exists.
func cmAlive(db *sql.DB, id uint64) bool {
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM information_schema.PROCESSLIST WHERE ID = ?", id).Scan(&n); err != nil {
		return false
	}
	return n == 1
}

func cmSchemaExists(t *testing.T, db *sql.DB, name string) bool {
	t.Helper()
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = ?", name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

// cmMDL lists the global and backup metadata locks with their sessions.
func cmMDL(t *testing.T, db *sql.DB) string {
	t.Helper()
	rows, err := db.Query(`SELECT l.OBJECT_TYPE, l.LOCK_TYPE, l.LOCK_STATUS, IFNULL(t.PROCESSLIST_ID, 0), IFNULL(t.NAME, '')
		FROM performance_schema.metadata_locks l JOIN performance_schema.threads t ON t.THREAD_ID = l.OWNER_THREAD_ID
		WHERE l.OBJECT_TYPE IN ('GLOBAL', 'BACKUP LOCK', 'COMMIT') ORDER BY t.PROCESSLIST_ID`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var ot, lt, ls, name string
		var id uint64
		if err := rows.Scan(&ot, &lt, &ls, &id, &name); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%d:%s/%s/%s(%s)", id, ot, lt, ls, name))
	}
	return strings.Join(out, " ")
}

// ud9Second is the second statement of UD9f or UD9g. It starts the
// statement on r (inWindow: from the lift hook, after the backup lock was
// taken; otherwise before the path) and returns its session and a wait for
// its client's error.
type ud9Second func(t *testing.T, r *cmRig, inWindow bool) (id uint64, done func() error)

// ud9fDDL: an application session (root, SUPER, not the agent's) sends
// CREATE DATABASE appx. In the window (R3) it is sent once PROCESSLIST
// shows the path's GRANT waiting for the backup lock, while the lift has
// super_read_only OFF.
func ud9fDDL(t *testing.T, r *cmRig, inWindow bool) (uint64, func() error) {
	app, id := cmPin(t, rootDBOne(t, r))
	res := make(chan error, 1)
	go func() {
		if inWindow {
			seen := cmWaitInfo(r.admin, "GRANT", "Waiting for backup lock", 5*time.Second)
			t.Logf("the path's GRANT waits for the backup lock: %v; sending the DDL; %s", seen, cmProc(t, r.admin))
			if !seen {
				t.Errorf("the path's GRANT was not seen waiting")
			}
		}
		_, err := app.ExecContext(context.Background(), "CREATE DATABASE appx")
		res <- err
	}()
	return id, func() error { return <-res }
}

// cmWaitInfo polls until a session whose statement starts with prefix is
// in state, or max.
func cmWaitInfo(db *sql.DB, prefix, state string, max time.Duration) bool {
	end := time.Now().Add(max)
	for time.Now().Before(end) {
		var n int
		if db.QueryRow("SELECT COUNT(*) FROM information_schema.PROCESSLIST WHERE INFO LIKE CONCAT(?, '%') AND STATE = ?", prefix, state).Scan(&n) == nil && n > 0 {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// ud9gGrant: a GRANT of the marker whose client gives up after 1 s (R2:
// the errno of SET sql_log_bin and of the GRANT are logged; PROCESSLIST
// must show it queued).
func ud9gGrant(t *testing.T, r *cmRig, inWindow bool) (uint64, func() error) {
	g, id := cmPin(t, rootDBOne(t, r))
	gctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, lerr := g.ExecContext(gctx, "SET SESSION sql_log_bin=0")
	_, gerr := g.ExecContext(gctx, "GRANT SELECT ON `dbp-nobody`.* TO dbpanel_repl@'%'")
	st := cmState(r.admin, id)
	t.Logf("abandoned GRANT (session %d, window %v): SET sql_log_bin: %s; GRANT: %s; its state now %q", id, inWindow, cmErrno(lerr), cmErrno(gerr), st)
	if st != "Waiting for backup lock" {
		t.Errorf("the abandoned GRANT is not queued: state %q; %s", st, cmProc(t, r.admin))
	}
	return id, func() error { return gerr }
}

// ud9Path runs one path (MarkPromote of root's unlock-master, or a guard
// round of a quarantined server) with the backup lock held before it or
// taken in its lift window, and the second statement, and asserts U-D9h.
type ud9Path struct {
	bound time.Duration
	rig   func(t *testing.T) *cmRig
	run   func(ctx context.Context, t *testing.T, r *cmRig) error
	// markers counts the marker the path could have written.
	markers func(t *testing.T, r *cmRig) string
}

func ud9OrdinaryPath() ud9Path {
	return ud9Path{
		bound: 12 * time.Second,
		rig: func(t *testing.T) *cmRig {
			r := cmStart(t)
			if locked, err := mysql.CLILockWrites(context.Background(), r.admin); !locked || err != nil {
				t.Fatalf("LockWrites = %v, %v", locked, err)
			}
			return r
		},
		run: func(ctx context.Context, t *testing.T, r *cmRig) error {
			gate := mysql.NewLiftGate(lockPath(t))
			logf := func(level, format string, args ...any) { t.Logf("liftGate "+level+": "+format, args...) }
			return mysql.MarkPromote(ctx, r.admin, gate, mysql.NobodyMarker, logf)
		},
		markers: func(t *testing.T, r *cmRig) string { return fmt.Sprint(cmGrants(t, r.admin)) },
	}
}

func ud9QuarantinePath() ud9Path {
	var qr *quarantineRig
	return ud9Path{
		bound: 4 * time.Second,
		rig: func(t *testing.T) *cmRig {
			qr, _ = quarantinedWithLockMarker(t)
			return &cmRig{inst: qr.inst, admin: qr.db}
		},
		run: func(ctx context.Context, t *testing.T, r *cmRig) error {
			return qr.d.GuardTick(ctx, time.Now())
		},
		markers: func(t *testing.T, r *cmRig) string {
			m, err := mysql.ReadOwnMarker(context.Background(), r.admin)
			return fmt.Sprintf("%+v (%v)", m, err)
		},
	}
}

// check returns the error the path itself returned.
func (p ud9Path) check(t *testing.T, second ud9Second, inWindow bool, wantErrno uint16) (pathErr error) {
	ctx := innerDeadline(t, 3*time.Minute)
	r := p.rig(t)
	markersBefore := p.markers(t, r)
	var b *cmBackup
	var sid uint64
	var done func() error
	if inWindow {
		var once sync.Once
		defer mysql.SetLiftedHook(func(kind string) {
			once.Do(func() {
				b = r.holdBackup(t)
				t.Logf("lift %q landed: backup lock taken by session %d", kind, b.id)
				sid, done = second(t, r, true)
			})
		})()
	} else {
		b = r.holdBackup(t)
		sid, done = second(t, r, false)
	}
	d, err := cmTimed(func() error { return p.run(ctx, t, r) })
	flagsAt := cmFlagsStr(t, r.admin)
	t.Logf("path: %v: %v", d.Round(time.Millisecond), err)
	t.Logf("when the path returned: flags %s; threads: %s; locks: %s", flagsAt, cmProc(t, r.admin), cmMDL(t, r.admin))
	if b == nil {
		t.Fatal("no lift landed: the window was never opened")
	}
	if d > p.bound {
		t.Errorf("path took %v, want at most %v", d, p.bound)
	}
	if flagsAt != cmOnOn {
		t.Errorf("flags when the path returned = %s, want ON/ON", flagsAt)
	}
	serr := done()
	t.Logf("second statement (session %d): %s", sid, cmErrno(serr))
	if wantErrno != 0 && mysqlErrNumber(serr) != wantErrno {
		t.Errorf("second statement ended with %s, want errno %d", cmErrno(serr), wantErrno)
	}
	if !cmAlive(r.admin, b.id) {
		t.Errorf("the backup lock holder %d was killed", b.id)
	}
	b.release(t)
	settle := cmSettle(t, r.admin, 20*time.Second)
	time.Sleep(3 * time.Second)
	after := p.markers(t, r)
	t.Logf("UNLOCK INSTANCE, %v settling and 3 s: flags %s; markers %s (before %s); threads %s",
		settle.Round(time.Millisecond), cmFlagsStr(t, r.admin), after, markersBefore, cmProc(t, r.admin))
	if after != markersBefore {
		t.Errorf("marker changed after the lock went: %s, before %s", after, markersBefore)
	}
	if cmSchemaExists(t, r.admin, "appx") {
		t.Error("database appx exists: the application DDL ran")
	}
	if got := cmFlagsStr(t, r.admin); got != cmOnOn {
		t.Errorf("flags after the lock went = %s, want ON/ON", got)
	}
	return err
}

func ud9hGate(t *testing.T) {
	// UD9f/UD9g (R220), flipped: the backup lock held before the path (S4:
	// nothing is lifted; the path's error is P434 naming the holder) and
	// taken in the lift window (the queued statement is killed, 1317).
	for _, c := range []struct {
		name         string
		second       ud9Second
		before, wind uint16 // the second statement's errno
	}{
		{"UD9f_RealPathWithQueuedAppDDL", ud9fDDL, 1290, 1317},
		{"UD9g_RealPathWithAbandonedGrant", ud9gGrant, 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Run("held_before", func(t *testing.T) {
				ud9OrdinaryPath().check(t, c.second, false, c.before)
			})
			t.Run("taken_in_window", func(t *testing.T) {
				ud9OrdinaryPath().check(t, c.second, true, c.wind)
			})
		})
	}

	t.Run("UD9h_Quarantine", func(t *testing.T) {
		for _, c := range []struct {
			name   string
			second ud9Second
			errno  uint16
		}{{"f", ud9fDDL, 1317}, {"g", ud9gGrant, 0}} {
			t.Run(c.name+"_taken_in_window", func(t *testing.T) {
				ud9QuarantinePath().check(t, c.second, true, c.errno)
			})
		}
	})

	t.Run("UD9h_i_ReplacedWaiters", func(t *testing.T) {
		for _, pc := range []struct {
			name string
			path ud9Path
		}{{"ordinary", ud9OrdinaryPath()}, {"quarantine", ud9QuarantinePath()}} {
			t.Run(pc.name, func(t *testing.T) { ud9ReplacedWaiters(t, pc.path) })
		}
	})

	t.Run("UD9h_i_HolderRetakes", ud9HolderRetakes)
	t.Run("UD9h_i_HolderRetakesOnce", ud9HolderRetakesOnce)
	t.Run("UD9h_ii_ApplierNotKilled", ud9ApplierNotKilled)
	t.Run("UD9h_v_PutBackFirstQueuesIX", ud9PutBackFirst)
	t.Run("UD9h_vi_LongWriterRolledBack", ud9LongWriter)
	t.Run("UD9h_vii_RestartMidRound", ud9RestartMidRound)
}

// ud9ReplacedWaiters (i): a loop sends a DDL every 10 ms from an account
// without SUPER and from dbpanel_repl, while the backup lock taken in the
// window stands. The path is back within its bound with 1 1, or shows
// P425/P425a within 5 s.
func ud9ReplacedWaiters(t *testing.T, p ud9Path) {
	ctx := innerDeadline(t, 3*time.Minute)
	r := p.rig(t)
	execAll(t, r.admin, "SET GLOBAL super_read_only = OFF", "CREATE DATABASE appdb",
		"CREATE USER app@'%' IDENTIFIED BY 'App-pw-1'", "GRANT ALL ON appdb.* TO app@'%'",
		"SET GLOBAL super_read_only = ON")
	markersBefore := p.markers(t, r)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	errnos := map[string]map[string]int{}
	loop := func(who string, db *sql.DB) {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
			}
			go func(i int) {
				cctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				_, err := db.ExecContext(cctx, fmt.Sprintf("CREATE TABLE appdb.t_%s_%d (v INT)", who, i))
				mu.Lock()
				if errnos[who] == nil {
					errnos[who] = map[string]int{}
				}
				errnos[who][cmErrno(err)]++
				mu.Unlock()
			}(i)
		}
	}
	var b *cmBackup
	var once sync.Once
	defer mysql.SetLiftedHook(func(kind string) {
		once.Do(func() {
			b = r.holdBackup(t)
			wg.Add(2)
			go loop("app", r.open(t, "app", "App-pw-1", ""))
			go loop("repl", r.repl(t))
			time.Sleep(200 * time.Millisecond)
		})
	})()
	d, err := cmTimed(func() error { return p.run(ctx, t, r) })
	flagsAt := cmFlagsStr(t, r.admin)
	close(stop)
	wg.Wait()
	t.Logf("path: %v: %v; flags %s; locks %s", d.Round(time.Millisecond), err, flagsAt, cmMDL(t, r.admin))
	if b == nil {
		t.Fatal("no lift landed")
	}
	p425 := err != nil && (strings.Contains(err.Error(), "belum terpasang lagi") || strings.Contains(err.Error(), "dikarantina"))
	switch {
	case flagsAt == cmOnOn && d <= p.bound:
	case p425 && d <= p.bound:
	default:
		t.Errorf("path: %v, flags %s, err %v; want within %v with ON/ON, or P425/P425a", d, flagsAt, err, p.bound)
	}
	alive := cmAlive(r.admin, b.id)
	b.release(t)
	cmSettle(t, r.admin, 20*time.Second)
	time.Sleep(3 * time.Second)
	mu.Lock()
	t.Logf("waiters' outcomes: %v; holder alive %v", errnos, alive)
	mu.Unlock()
	var n int
	if err := r.admin.QueryRow("SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = 'appdb'").Scan(&n); err != nil || n != 0 {
		t.Errorf("tables made by the waiters: %d (%v)", n, err)
	}
	if after := p.markers(t, r); after != markersBefore {
		t.Errorf("marker changed: %s, before %s", after, markersBefore)
	}
	if got := cmFlagsStr(t, r.admin); got != cmOnOn {
		t.Errorf("flags after = %s", got)
	}
}

// ud9KillCheck: every P427 in lines is preceded, since the previous one,
// by a P425/P425a naming a waiter on the backup lock; each kills a
// different session; every KILL statement in the history went to one of
// those sessions (nothing else was killed). It returns the holders killed.
func ud9KillCheck(t *testing.T, db *sql.DB, lines []string) []uint64 {
	t.Helper()
	re := regexp.MustCompile(`agent memutus sambungan id (\d+) `)
	var killed []uint64
	waiter := false
	seen := map[uint64]bool{}
	for _, l := range lines {
		if strings.Contains(l, "belum terpasang lagi") && strings.Contains(l, "menunggu kunci backup") {
			waiter = true
		}
		m := re.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		id, _ := strconv.ParseUint(m[1], 10, 64)
		if !waiter {
			t.Errorf("P427 killing %d not preceded by a waiter on the backup lock", id)
		}
		if seen[id] {
			t.Errorf("P427 killed session %d twice", id)
		}
		seen[id] = true
		killed = append(killed, id)
		waiter = false
	}
	rows, err := db.Query(`SELECT SQL_TEXT FROM performance_schema.events_statements_history_long
		WHERE SQL_TEXT LIKE 'KILL %'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	kre := regexp.MustCompile(`^KILL (?:QUERY |CONNECTION )?(\d+)$`)
	var kills []string
	for rows.Next() {
		var q string
		rows.Scan(&q)
		kills = append(kills, q)
		m := kre.FindStringSubmatch(strings.TrimSpace(q))
		if m == nil {
			t.Errorf("unexpected KILL statement %q", q)
			continue
		}
		id, _ := strconv.ParseUint(m[1], 10, 64)
		if !seen[id] {
			t.Errorf("%q: a session other than the killed backup holders was killed", q)
		}
	}
	t.Logf("P427 killed %v; KILL statements in the history: %q", killed, kills)
	return killed
}

// ud9History turns on the statement history so ud9KillCheck can read the
// KILLs sent.
func ud9History(t *testing.T, db *sql.DB) {
	t.Helper()
	execAll(t, db, "UPDATE performance_schema.setup_consumers SET ENABLED = 'YES' WHERE NAME = 'events_statements_history_long'",
		"TRUNCATE TABLE performance_schema.events_statements_history_long")
}

// syncLog is a log the driver writes from several goroutines.
type syncLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *syncLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *syncLog) lines() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Split(l.b.String(), "\n")
}

// ud9HolderRetakesOnce (i, variant, recorded; R230): on the quarantine
// path, a waiter that the exclusion list spares (a session of another
// agent or CLI process, in its own-session registry file) waits for the backup lock, so the put-back cannot land: the
// escalation (P427) kills the holder and the holder retakes the lock at
// once. Measured: the retaken lock comes after the waiter it let through,
// and the waiters that follow queue behind the put-back (v), so one P427
// is enough. Asserted: at least one P427, each preceded by a waiter on the
// backup lock and killing a different holder, nothing else killed, 1 1
// within 12 s.
func ud9HolderRetakesOnce(t *testing.T) {
	ctx := innerDeadline(t, 4*time.Minute)
	qr, _ := quarantinedWithLockMarker(t)
	r := &cmRig{inst: qr.inst, admin: qr.db}
	execAll(t, r.admin, "SET GLOBAL super_read_only = OFF", "CREATE DATABASE retake", "SET GLOBAL super_read_only = ON")
	ud9History(t, r.admin)
	log := &syncLog{}
	qr.d.Logger = slog.New(slog.NewTextHandler(log, nil))
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var retakes atomic.Int32
	var once sync.Once
	var lifted atomic.Int64
	spared, err := untaggedRootDB(t, r.inst).Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer spared.Close()
	// The agent's or root CLI's session of another process.
	unregister, err := mysql.RegisterAsOtherProcess(ctx, spared, qr.d.LiftLockPath())
	if err != nil {
		t.Fatal(err)
	}
	defer unregister()
	defer mysql.SetLiftedHook(func(kind string) {
		once.Do(func() {
			lifted.Store(time.Now().UnixNano())
			b := r.holdBackup(t)
			t.Logf("lift %q landed: holder %d", kind, b.id)
			wg.Add(2)
			go func() { // the spared waiters, one after another
				defer wg.Done()
				for i := 0; ; i++ {
					select {
					case <-stop:
						return
					default:
					}
					// ctx: a waiter left queued ends at the test's own bound.
					spared.ExecContext(ctx, fmt.Sprintf("CREATE TABLE retake.t%d (v INT)", i))
					time.Sleep(10 * time.Millisecond)
				}
			}()
			go func() { // the holder retakes the lock right after it is killed
				defer wg.Done()
				cur := b
				for retakes.Load() < 2 {
					select {
					case <-stop:
						return
					case <-time.After(5 * time.Millisecond):
					}
					if cmAlive(r.admin, cur.id) {
						continue
					}
					conn, id := cmPin(t, r.repl(t))
					if _, err := conn.ExecContext(context.Background(), "LOCK INSTANCE FOR BACKUP"); err != nil {
						t.Logf("retake: %s", cmErrno(err))
						return
					}
					cur = &cmBackup{conn: conn, id: id}
					t.Logf("holder retook the lock as session %d (retake %d)", id, retakes.Add(1))
				}
			}()
			time.Sleep(300 * time.Millisecond)
			t.Logf("in the window: %s; locks %s", cmProc(t, r.admin), cmMDL(t, r.admin))
		})
	})()
	d, err := cmTimed(func() error { return qr.d.GuardTick(ctx, time.Now()) })
	reached := pollLift(ctx, func() bool { return cmFlagsStr(t, r.admin) == cmOnOn })
	at := time.Since(time.Unix(0, lifted.Load()))
	t.Logf("guard round: %v: %v; 1 1 %v after the lift", d.Round(time.Millisecond), err, at.Round(time.Millisecond))
	close(stop)
	wg.Wait()
	if !reached || at > 12*time.Second {
		t.Fatalf("1 1 reached %v, %v after the lift; want within 12 s", reached, at)
	}
	killed := ud9KillCheck(t, r.admin, log.lines())
	t.Logf("retakes %d; replication of the spared waiters: %s", retakes.Load(), cmProc(t, r.admin))
	if len(killed) < 1 || retakes.Load() < 1 {
		t.Errorf("P427 %d, retakes %d; want at least one of each", len(killed), retakes.Load())
	}
}

// ud9HolderRetakes (i, variant; R230): the escalation repeats every round
// while its condition stands, also when the holder retakes the lock. At a
// rebuild end, the source sends a DDL every 10 ms over replication (the
// applier, excluded from the kill set, is the waiter that remains); the
// holder retakes the backup lock right after each kill (twice); a test
// hook delays the next round's put-back by 200 ms after a kill, so the
// applier's next DDL holds the global lock and waits on the retaken backup
// lock again. Asserted: at least 2 P427, each preceded by a waiter on the
// backup lock and killing a different holder, nothing else killed,
// replication running, 1 1 within 12 s plus 5 s per extra round.
func ud9HolderRetakes(t *testing.T) {
	ctx := innerDeadline(t, 4*time.Minute)
	master := testmysql.Start(t, testmysql.Options{})
	mdb := rootDB(t, master)
	execAll(t, mdb, "CREATE USER 'salin'@'%' IDENTIFIED BY 'Salin-pw-1'", "GRANT REPLICATION SLAVE ON *.* TO 'salin'@'%'",
		"CREATE DATABASE rep")
	r := cmStart(t)
	execAll(t, r.admin,
		fmt.Sprintf("CHANGE REPLICATION SOURCE TO SOURCE_HOST='127.0.0.1', SOURCE_PORT=%d, SOURCE_USER='salin', "+
			"SOURCE_PASSWORD='Salin-pw-1', SOURCE_SSL=1, SOURCE_AUTO_POSITION=1", master.Port),
		"START REPLICA")
	if !pollLift(ctx, func() bool { return cmSchemaExists(t, r.admin, "rep") }) {
		t.Fatal("replication did not start")
	}
	execAll(t, r.admin, "SET GLOBAL super_read_only = ON")
	ud9History(t, r.admin)
	defer mysql.SetRebuildNobodyBounds(500*time.Millisecond, 2*time.Second)()
	defer mysql.SetPutBackRounds(8)() // a safety bound: a product that stops escalating ends here
	defer mysql.SetEscalatedHook(func() { time.Sleep(200 * time.Millisecond) })()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var retakes atomic.Int32
	var once sync.Once
	var lifted atomic.Int64
	var holders []*cmBackup
	var hmu sync.Mutex
	defer func() {
		close(stop)
		wg.Wait()
		hmu.Lock()
		for _, h := range holders {
			h.conn.Close()
		}
		hmu.Unlock()
	}()
	defer mysql.SetLiftedHook(func(kind string) {
		once.Do(func() {
			lifted.Store(time.Now().UnixNano())
			b := r.holdBackup(t)
			hmu.Lock()
			holders = append(holders, b)
			hmu.Unlock()
			wg.Add(2)
			go func() { // the source's DDL every 10 ms
				defer wg.Done()
				for i := 0; ; i++ {
					select {
					case <-stop:
						return
					case <-time.After(10 * time.Millisecond):
					}
					mdb.Exec(fmt.Sprintf("CREATE TABLE rep.t%d (v INT)", i))
				}
			}()
			go func() { // the holder retakes the lock right after each kill
				defer wg.Done()
				cur := b
				for retakes.Load() < 2 {
					select {
					case <-stop:
						return
					case <-time.After(2 * time.Millisecond):
					}
					if cmAlive(r.admin, cur.id) {
						continue
					}
					conn, err := r.repl(t).Conn(context.Background())
					if err != nil {
						t.Logf("retake: %v", err)
						return
					}
					id := cmConnID(t, conn)
					if _, err := conn.ExecContext(context.Background(), "LOCK INSTANCE FOR BACKUP"); err != nil {
						t.Logf("retake: %s", cmErrno(err))
						return
					}
					cur = &cmBackup{conn: conn, id: id}
					hmu.Lock()
					holders = append(holders, cur)
					hmu.Unlock()
					t.Logf("holder retook the lock as session %d (retake %d)", id, retakes.Add(1))
				}
			}()
			pollLift(ctx, func() bool { return strings.Contains(cmProc(t, r.admin), "Waiting for backup lock") })
			t.Logf("lift %q landed: holder %d; %s; locks %s", kind, b.id, cmProc(t, r.admin), cmMDL(t, r.admin))
		})
	})()
	g := mysql.NewLiftGate(lockPath(t))
	log := &liftLog{}
	done := make(chan error, 1)
	go func() { done <- mysql.MarkNobodyAtRebuildEnd(ctx, r.admin, g, log.logf) }()
	defer func() {
		select {
		case err := <-done:
			t.Logf("rebuild end returned: %v", err)
		case <-time.After(90 * time.Second):
			t.Error("rebuild end still running 90 s after the test")
		}
	}()
	reached := pollLift(innerDeadline(t, 60*time.Second), func() bool {
		return lifted.Load() != 0 && cmFlagsStr(t, r.admin) == cmOnOn
	})
	at := time.Since(time.Unix(0, lifted.Load()))
	var lines []string
	for _, l := range log.all() {
		lines = append(lines, l)
		t.Logf("log: %.300s", l)
	}
	if !reached {
		t.Fatalf("not back at 1 1 within 60 s of the lift: flags %s; retakes %d; threads %s; locks %s",
			cmFlagsStr(t, r.admin), retakes.Load(), cmProc(t, r.admin), cmMDL(t, r.admin))
	}
	killed := ud9KillCheck(t, r.admin, lines)
	bound := 12*time.Second + time.Duration(max(0, len(killed)))*5*time.Second
	t.Logf("1 1 %v after the lift (bound %v); P427 %d; retakes %d", at.Round(time.Millisecond), bound, len(killed), retakes.Load())
	if len(killed) < 2 {
		t.Errorf("P427 %d times, want at least 2", len(killed))
	}
	if at > bound {
		t.Errorf("1 1 after %v, want within %v", at, bound)
	}
	var rx, ap string
	var aerr int
	if err := r.admin.QueryRow(`SELECT c.SERVICE_STATE, a.SERVICE_STATE, IFNULL((SELECT MAX(LAST_ERROR_NUMBER) FROM performance_schema.replication_applier_status_by_worker), 0)
		FROM performance_schema.replication_connection_status c JOIN performance_schema.replication_applier_status a USING (CHANNEL_NAME)`).
		Scan(&rx, &ap, &aerr); err != nil {
		t.Fatal(err)
	}
	t.Logf("replication: receiver %s, applier %s, worker error %d", rx, ap, aerr)
	if rx != "ON" || ap != "ON" || aerr != 0 {
		t.Errorf("replication after the escalations: receiver %s applier %s error %d, want running", rx, ap, aerr)
	}
}

// ud9ApplierNotKilled (ii): at a rebuild end's lift on a replica, the
// applier waits for the backup lock taken in the window (a DDL from the
// source). The put-back cannot land while it waits; the applier is not
// killed, the escalation kills the backup holder (P427), the applier
// goes on, 1 1 is reached and replication keeps running.
func ud9ApplierNotKilled(t *testing.T) {
	ctx := innerDeadline(t, 4*time.Minute)
	master := testmysql.Start(t, testmysql.Options{})
	mdb := rootDB(t, master)
	execAll(t, mdb, "CREATE USER 'salin'@'%' IDENTIFIED BY 'Salin-pw-1'", "GRANT REPLICATION SLAVE ON *.* TO 'salin'@'%'",
		"CREATE DATABASE rep")
	r := cmStart(t)
	execAll(t, r.admin,
		fmt.Sprintf("CHANGE REPLICATION SOURCE TO SOURCE_HOST='127.0.0.1', SOURCE_PORT=%d, SOURCE_USER='salin', "+
			"SOURCE_PASSWORD='Salin-pw-1', SOURCE_SSL=1, SOURCE_AUTO_POSITION=1", master.Port),
		"START REPLICA")
	if !pollLift(ctx, func() bool { return cmSchemaExists(t, r.admin, "rep") }) {
		t.Fatal("replication did not start")
	}
	execAll(t, r.admin, "SET GLOBAL super_read_only = ON")
	defer mysql.SetRebuildNobodyBounds(500*time.Millisecond, 60*time.Second)()
	var b *cmBackup
	var once sync.Once
	defer mysql.SetLiftedHook(func(kind string) {
		once.Do(func() {
			b = r.holdBackup(t)
			execAll(t, mdb, "CREATE TABLE rep.t (v INT)")
			ok := pollLift(ctx, func() bool { return strings.Contains(cmProc(t, r.admin), "Waiting for backup lock") })
			t.Logf("lift %q landed: holder %d; applier waits %v: %s; locks %s", kind, b.id, ok, cmProc(t, r.admin), cmMDL(t, r.admin))
		})
	})()
	g := mysql.NewLiftGate(lockPath(t))
	log := &liftLog{}
	d, err := cmTimed(func() error { return mysql.MarkNobodyAtRebuildEnd(ctx, r.admin, g, log.logf) })
	t.Logf("rebuild end: %v: %v", d.Round(time.Millisecond), err)
	for _, l := range log.all() {
		t.Logf("log: %.400s", l)
	}
	if b == nil {
		t.Fatal("no lift landed")
	}
	var rx, sqlRun string
	var sqlErr int
	if err := r.admin.QueryRow(`SELECT c.SERVICE_STATE, a.SERVICE_STATE, a.LAST_ERROR_NUMBER
		FROM performance_schema.replication_connection_status c JOIN performance_schema.replication_applier_status_by_coordinator a USING (CHANNEL_NAME)`).
		Scan(&rx, &sqlRun, &sqlErr); err != nil {
		// Single-threaded applier: no coordinator row.
		if err := r.admin.QueryRow(`SELECT c.SERVICE_STATE, a.SERVICE_STATE, 0
			FROM performance_schema.replication_connection_status c JOIN performance_schema.replication_applier_status a USING (CHANNEL_NAME)`).
			Scan(&rx, &sqlRun, &sqlErr); err != nil {
			t.Fatal(err)
		}
	}
	var workerErr int
	r.admin.QueryRow("SELECT IFNULL(MAX(LAST_ERROR_NUMBER), 0) FROM performance_schema.replication_applier_status_by_worker").Scan(&workerErr)
	t.Logf("replication: receiver %s, applier %s, errors %d/%d; flags %s; holder alive %v",
		rx, sqlRun, sqlErr, workerErr, cmFlagsStr(t, r.admin), cmAlive(r.admin, b.id))
	if err != nil {
		t.Errorf("rebuild end = %v, want the marker written once the escalation let the applier go", err)
	}
	if rx != "ON" || sqlRun != "ON" || sqlErr != 0 || workerErr != 0 {
		t.Errorf("replication after the lift: receiver %s applier %s errors %d/%d, want running", rx, sqlRun, sqlErr, workerErr)
	}
	var n int
	if err := r.admin.QueryRow("SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = 'rep' AND TABLE_NAME = 't'").Scan(&n); err != nil || n != 1 {
		t.Errorf("rep.t on the replica: %d (%v), want the applier's DDL applied", n, err)
	}
	if got := cmFlagsStr(t, r.admin); got != cmOnOn {
		t.Errorf("flags = %s, want ON/ON", got)
	}
	if cmAlive(r.admin, b.id) {
		t.Errorf("holder %d not killed: the escalation did not run", b.id)
	}
	execAll(t, mdb, "INSERT INTO rep.t VALUES (1)")
	if !pollLift(ctx, func() bool {
		var v int
		return r.admin.QueryRow("SELECT COUNT(*) FROM rep.t").Scan(&v) == nil && v == 1
	}) {
		t.Error("replication does not apply new rows after the lift")
	}
}

// ud9PutBackFirst (v): an IX request that arrives after the waiting
// put-back queues behind it. A write the exclusion list spares (in the
// own-session registry) holds the put-back up; a second spared write sent afterwards stays
// PENDING behind the put-back's GLOBAL S and, once the first ends, gets
// super_read_only (1290) instead of overtaking.
func ud9PutBackFirst(t *testing.T) {
	ctx := innerDeadline(t, 3*time.Minute)
	inst, db, g, _ := liftedServer(t, "1 1")
	execAll(t, db, "SET GLOBAL super_read_only = OFF", "CREATE DATABASE v", "CREATE TABLE v.t (v INT)", "SET GLOBAL super_read_only = ON")
	h, err := g.Begin(ctx, db, func(string, string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	first, fid := cmPin(t, untaggedRootDB(t, inst))
	second, sid := cmPin(t, untaggedRootDB(t, inst))
	for _, c := range []*sql.Conn{first, second} {
		unregister, err := mysql.RegisterOwnSession(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		defer unregister()
	}
	fdone := make(chan error, 1)
	go func() {
		_, err := first.ExecContext(ctx, "INSERT INTO v.t SELECT SLEEP(4)")
		fdone <- err
	}()
	time.Sleep(300 * time.Millisecond)
	edone := make(chan error, 1)
	go func() { edone <- h.End() }()
	time.Sleep(700 * time.Millisecond)
	sdone := make(chan error, 1)
	go func() {
		_, err := second.ExecContext(ctx, "INSERT INTO v.t VALUES (7)")
		sdone <- err
	}()
	time.Sleep(500 * time.Millisecond)
	locks := cmMDL(t, db)
	t.Logf("with the put-back waiting: first %d, second %d; locks %s; threads %s", fid, sid, locks, cmProc(t, db))
	if !strings.Contains(locks, strconv.FormatUint(sid, 10)+":GLOBAL/INTENTION_EXCLUSIVE/PENDING") {
		t.Errorf("the later write is not PENDING behind the put-back: %s", locks)
	}
	eerr, ferr, serr := <-edone, <-fdone, <-sdone
	t.Logf("put-back: %v; first write: %s; second write: %s", eerr, cmErrno(ferr), cmErrno(serr))
	if eerr != nil || flags(t, db) != "1 1" {
		t.Errorf("put-back = %v, flags %s", eerr, flags(t, db))
	}
	if mysqlErrNumber(serr) != 1290 {
		t.Errorf("the later write = %s, want 1290 (queued behind the put-back)", cmErrno(serr))
	}
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM v.t WHERE v = 7").Scan(&n); err != nil || n != 0 {
		t.Errorf("the later write landed: %d (%v)", n, err)
	}
}

// ud9LongWriter (vi): a root UPDATE of many rows started in the lift
// window, no backup lock involved, is killed by the put-back's kill loop;
// while it rolls back P425 names its id, root@localhost, UPDATE and
// "sedang dibatalkan"; 1 1 comes right after its rollback. A backup lock
// holder present meanwhile is not killed.
func ud9LongWriter(t *testing.T) {
	ctx := innerDeadline(t, 6*time.Minute)
	inst, db, g, _ := liftedServer(t, "1 1")
	replUserOn := func() {
		execAll(t, db, "SET GLOBAL super_read_only = OFF")
		replUser(t, inst)
	}
	replUserOn()
	execAll(t, db, "CREATE DATABASE vi", "CREATE TABLE vi.t (id INT AUTO_INCREMENT PRIMARY KEY, v INT, pad CHAR(200))",
		"INSERT INTO vi.t (v, pad) VALUES (0, REPEAT('x', 200))")
	for i := 0; i < 22; i++ {
		execAll(t, db, "INSERT INTO vi.t (v, pad) SELECT v, pad FROM vi.t")
	}
	execAll(t, db, "SET GLOBAL super_read_only = ON")
	r := &cmRig{inst: inst, admin: db}
	log := &liftLog{}
	h, err := g.Begin(ctx, db, log.logf)
	if err != nil {
		t.Fatal(err)
	}
	b := r.holdBackup(t)
	w, wid := cmPin(t, untaggedRootDB(t, inst))
	wdone := make(chan error, 1)
	var wend atomic.Int64
	go func() {
		_, err := w.ExecContext(context.Background(), "UPDATE vi.t SET v = v + 1")
		wend.Store(time.Now().UnixNano())
		wdone <- err
	}()
	// The rollback takes about as long as the UPDATE ran; it must outlast
	// the first 5 s put-back round, with a margin of at least 2x, for P425
	// to show. 14 s of work gives about 11 s of rollback here.
	time.Sleep(14 * time.Second)
	t.Logf("before the end: %s", cmProc(t, db))
	start := time.Now()
	eerr := h.End()
	ended := time.Now()
	werr := <-wdone
	t.Logf("put-back: %v after %v; the UPDATE (session %d): %s, ended %v after the put-back began",
		eerr, ended.Sub(start).Round(time.Millisecond), wid, cmErrno(werr), time.Unix(0, wend.Load()).Sub(start).Round(time.Millisecond))
	var p425 string
	for _, l := range log.all() {
		if strings.Contains(l, "belum terpasang lagi") {
			p425 = l
		}
	}
	t.Logf("P425: %.600s", p425)
	if mysqlErrNumber(werr) != 1317 {
		t.Errorf("UPDATE = %s, want 1317 (killed)", cmErrno(werr))
	}
	// The case is only meaningful when the rollback outlasts one 5 s round.
	if rb := time.Unix(0, wend.Load()).Sub(start); rb < 5*time.Second {
		t.Fatalf("setup too small: rollback took %v, it must outlast the first 5 s put-back round (the UPDATE may have finished or its table is too small)", rb.Round(time.Millisecond))
	}
	for _, want := range []string{"sambungan id " + strconv.FormatUint(wid, 10), "root@localhost", "UPDATE", "sedang dibatalkan"} {
		if !strings.Contains(p425, want) {
			t.Errorf("P425 does not name %q: %.400s", want, p425)
		}
	}
	if gap := ended.Sub(time.Unix(0, wend.Load())); gap > 2*time.Second {
		t.Errorf("1 1 came %v after the rollback ended", gap)
	}
	if got := flags(t, db); got != "1 1" {
		t.Errorf("flags = %s, want 1 1", got)
	}
	if !cmAlive(db, b.id) {
		t.Errorf("the backup lock holder %d was killed", b.id)
	}
	b.release(t)
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM vi.t WHERE v <> 0").Scan(&n); err != nil || n != 0 {
		t.Errorf("rows changed by the killed UPDATE: %d (%v)", n, err)
	}
}

// ud9RestartMidRound (vii): an agent (a process of its own) lifts for a
// load on a replica; a writer under LOCK TABLES holds the put-back up; the
// agent is stopped in the middle of its put-back rounds. The new agent
// reads the pending record at its start, shows P425 and reaches 1 1 once
// the writer goes, without a new lift.
func ud9RestartMidRound(t *testing.T) {
	ctx := innerDeadline(t, 3*time.Minute)
	inst, db, _, path := liftedServer(t, "1 1")
	execAll(t, db, "SET GLOBAL super_read_only = OFF", "CREATE DATABASE vii", "CREATE TABLE vii.t (v INT)",
		"SET GLOBAL super_read_only = ON")
	cmd := exec.Command(os.Args[0], "-test.run=^TestUD9hRestartChild$", "-test.v")
	cmd.Env = append(os.Environ(), "DBP_UD9H_CHILD=1", "DBP_UD9H_DSN="+inst.DSN(), "DBP_UD9H_LOCK="+path)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			cmd.Process.Kill()
			cmd.Wait()
		}
	})
	lines := make(chan string, 64)
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	waitLine := func(want string) {
		t.Helper()
		for {
			select {
			case l, ok := <-lines:
				if !ok {
					t.Fatalf("child ended before %q", want)
				}
				t.Logf("child: %s", l)
				if strings.Contains(l, want) {
					return
				}
			case <-ctx.Done():
				t.Fatalf("no %q from the child", want)
			}
		}
	}
	waitLine("LIFTED")
	holder, err := rootDB(t, inst).Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if _, err := holder.ExecContext(ctx, "LOCK TABLES vii.t WRITE"); err != nil {
		t.Fatal(err)
	}
	io.WriteString(stdin, "END\n")
	if !pollLift(ctx, func() bool {
		data, _ := os.ReadFile(path)
		return strings.Contains(string(data), "put_back_pending")
	}) {
		t.Fatal("no pending record in the lift lock file")
	}
	time.Sleep(2 * time.Second) // in the middle of a round
	data, _ := os.ReadFile(path)
	t.Logf("lift lock file at the stop: %s; flags %s; threads %s", data, flags(t, db), cmProc(t, db))
	cmd.Process.Kill()
	cmd.Wait()
	stopped = true
	restart := time.Now()
	execAll(t, db, "UPDATE performance_schema.setup_consumers SET ENABLED = 'YES' WHERE NAME = 'events_statements_history_long'",
		"TRUNCATE TABLE performance_schema.events_statements_history_long")

	creds := &memCreds{p: proto.ConnectParams{User: "root"}}
	ev := &jobEvents{done: make(chan proto.JobDone, 4)}
	runner := jobs.NewRunner(ev, slog.New(slog.NewTextHandler(io.Discard, nil)))
	d := &mysql.Driver{Host: inst.HostWith(creds), Creds: creds, Jobs: runner, LiftLock: path}
	d.Register(commands.NewRegistry())
	if !pollLift(ctx, func() bool { p, _ := d.LiftStatus(); return strings.Contains(p, "belum terpasang lagi") }) {
		t.Fatalf("no P425 after the restart; flags %s", flags(t, db))
	}
	p, _ := d.LiftStatus()
	t.Logf("status after the restart (%v): %.300s", time.Since(restart).Round(time.Millisecond), p)
	if _, err := holder.ExecContext(ctx, "UNLOCK TABLES"); err != nil {
		t.Fatal(err)
	}
	if !pollLift(ctx, func() bool { return flags(t, db) == "1 1" }) {
		t.Fatalf("not back at 1 1: %s", flags(t, db))
	}
	var lifts int
	if err := db.QueryRow(`SELECT COUNT(*) FROM performance_schema.events_statements_history_long
		WHERE SQL_TEXT LIKE '%super_read_only = OFF%' AND SQL_TEXT NOT LIKE '%events_statements_history_long%'`).Scan(&lifts); err != nil {
		t.Fatal(err)
	}
	t.Logf("1 1 after %v; lifts after the restart: %d", time.Since(restart).Round(time.Millisecond), lifts)
	if lifts != 0 {
		t.Errorf("%d new lifts after the restart", lifts)
	}
}

// TestUD9hRestartChild is the agent process of ud9RestartMidRound; it does
// nothing unless that case started it.
func TestUD9hRestartChild(t *testing.T) {
	if os.Getenv("DBP_UD9H_CHILD") != "1" {
		return
	}
	db, err := sql.Open("mysql", os.Getenv("DBP_UD9H_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	g := mysql.NewLiftGate(os.Getenv("DBP_UD9H_LOCK"))
	h, err := g.Begin(context.Background(), db, func(level, format string, args ...any) {
		fmt.Printf("log %s: %.200s\n", level, fmt.Sprintf(format, args...))
	})
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println("LIFTED")
	bufio.NewReader(os.Stdin).ReadString('\n')
	fmt.Println("ENDING")
	fmt.Printf("ENDED %v\n", h.End())
}
