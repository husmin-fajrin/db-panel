package mysql_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const measSign = "dbpanel_promote_open"

// measConn opens a one-connection pool as account user on inst; readTimeout
// 0 means none.
func measDB(t *testing.T, inst *testmysql.Instance, user, pw string, readTimeout time.Duration) *sql.DB {
	t.Helper()
	dsn := mysql.DSN(proto.ConnectParams{User: user, Password: pw}, inst.Socket)
	if readTimeout > 0 {
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		dsn += sep + "readTimeout=" + readTimeout.String()
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

func measID(t *testing.T, ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) uint64 {
	t.Helper()
	var id uint64
	if err := q.QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func measHolder(t *testing.T, db *sql.DB) (holder sql.NullInt64) {
	t.Helper()
	if err := db.QueryRow("SELECT IS_USED_LOCK('" + measSign + "')").Scan(&holder); err != nil {
		t.Fatal(err)
	}
	return holder
}

// TestSignMeasurements are the measurements U1 to U4 of design item 1 on
// a real mysqld: they decide whether the intent sign can be built.
func TestSignMeasurements(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	root := rootDB(t, inst)
	ctx := context.Background()
	execAll(t, root,
		"CREATE USER 'replu'@'localhost' IDENTIFIED BY 'Repl-pw-1'",
		"GRANT REPLICATION SLAVE ON *.* TO 'replu'@'localhost'")

	t.Run("U1", func(t *testing.T) {
		var ro, sro bool
		if err := root.QueryRow("SELECT @@global.read_only, @@global.super_read_only").Scan(&ro, &sro); err != nil {
			t.Fatal(err)
		}
		t.Logf("flags: read_only=%v super_read_only=%v (set both ON)", ro, sro)
		execAll(t, root, "SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON")
		sdb := measDB(t, inst, "root", "", 0)
		c, err := sdb.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		var got sql.NullInt64
		if err := c.QueryRowContext(ctx, "SELECT GET_LOCK('"+measSign+"', 0)").Scan(&got); err != nil {
			t.Fatal(err)
		}
		id := measID(t, ctx, c)
		t.Logf("GET_LOCK(sign,0) = %v, holder CONNECTION_ID() = %d, with both flags ON", got, id)
		if !got.Valid || got.Int64 != 1 {
			t.Fatalf("GET_LOCK = %v, want 1: STOP, item 1 cannot be built this way", got)
		}
		repl := measDB(t, inst, "replu", "Repl-pw-1", 0)
		var used sql.NullInt64
		if err := repl.QueryRow("SELECT IS_USED_LOCK('" + measSign + "')").Scan(&used); err != nil {
			t.Fatalf("replication account cannot read the sign: %v: STOP", err)
		}
		t.Logf("replication-only account reads IS_USED_LOCK = %v", used)
		if !used.Valid || uint64(used.Int64) != id {
			t.Fatalf("IS_USED_LOCK = %v, want %d: STOP", used, id)
		}
		// A second GET_LOCK(…, 0) from another session does not wait.
		start := time.Now()
		var other sql.NullInt64
		if err := repl.QueryRow("SELECT GET_LOCK('" + measSign + "', 0)").Scan(&other); err != nil {
			t.Fatal(err)
		}
		t.Logf("second session GET_LOCK(sign,0) = %v after %v", other, time.Since(start))
		if other.Valid && other.Int64 == 1 {
			t.Fatal("a second session also got the sign")
		}
		if _, err := c.ExecContext(ctx, "DO RELEASE_LOCK('"+measSign+"')"); err != nil {
			t.Fatal(err)
		}
	})

	// sample reads the sign and the holder's thread in one statement.
	sample := func(t *testing.T, id uint64) (lock sql.NullInt64, cmd sql.NullString) {
		t.Helper()
		err := root.QueryRow(`SELECT IS_USED_LOCK('`+measSign+`'),
			(SELECT PROCESSLIST_COMMAND FROM performance_schema.threads WHERE PROCESSLIST_ID = ?)`, id).Scan(&lock, &cmd)
		if err != nil {
			t.Fatal(err)
		}
		return lock, cmd
	}
	// U2: the sign is never read free while the statement still runs.
	u2 := func(t *testing.T, how string) {
		hdb := measDB(t, inst, "root", "", 0)
		c, err := hdb.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var got int
		if err := c.QueryRowContext(ctx, "SELECT GET_LOCK('"+measSign+"', 0)").Scan(&got); err != nil || got != 1 {
			t.Fatalf("GET_LOCK = %d, %v", got, err)
		}
		id := measID(t, ctx, c)
		done := make(chan error, 1)
		qctx, cancel := context.WithCancel(ctx)
		defer cancel()
		go func() {
			var s int
			done <- c.QueryRowContext(qctx, "SELECT SLEEP(30)").Scan(&s)
		}()
		deadline := time.Now().Add(10 * time.Second)
		for {
			if _, cmd := sample(t, id); cmd.Valid && cmd.String == "Query" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("statement never showed as running")
			}
			time.Sleep(20 * time.Millisecond)
		}
		switch how {
		case "client-gone":
			cancel() // the driver closes the connection mid-statement
		case "kill-query":
			execAll(t, root, fmt.Sprintf("KILL QUERY %d", id))
		case "kill":
			execAll(t, root, fmt.Sprintf("KILL %d", id))
		}
		seen := map[string]int{}
		violated := ""
		end := time.Now().Add(6 * time.Second)
		for time.Now().Before(end) {
			lock, cmd := sample(t, id)
			key := fmt.Sprintf("lock=%v command=%v", lock, cmd)
			seen[key]++
			if !lock.Valid && cmd.Valid && cmd.String == "Query" {
				violated = key
			}
			time.Sleep(10 * time.Millisecond)
		}
		select {
		case err := <-done:
			t.Logf("%s: client statement returned: %v", how, err)
		case <-time.After(2 * time.Second):
			t.Logf("%s: client statement still blocked after 8s", how)
		}
		for k, n := range seen {
			t.Logf("%s: seen %q x%d", how, k, n)
		}
		if violated != "" {
			t.Fatalf("%s: sign free while the statement still ran (%s): STOP, the protocol is no proof", how, violated)
		}
		// Clean up whatever is left of the holder.
		execAll(t, root, "DO 1")
		_ = c.Close()
		if h := measHolder(t, root); h.Valid {
			// kill-query leaves the session (and the sign) alive.
			t.Logf("%s: sign still held by %d at the end (session alive)", how, h.Int64)
			execAll(t, root, fmt.Sprintf("KILL %d", h.Int64))
		}
	}
	for _, how := range []string{"client-gone", "kill-query", "kill"} {
		t.Run("U2/"+how, func(t *testing.T) { u2(t, how) })
	}

	t.Run("U3i", func(t *testing.T) {
		// What takeSign will do: a pool of its own with one connection,
		// the connection returned and the pool closed.
		for _, how := range []string{"conn.Close+db.Close", "db.Close with the sql.Conn still out"} {
			hdb := measDB(t, inst, "root", "", 0)
			c, err := hdb.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var got int
			if err := c.QueryRowContext(ctx, "SELECT GET_LOCK('"+measSign+"', 0)").Scan(&got); err != nil || got != 1 {
				t.Fatalf("GET_LOCK = %d, %v", got, err)
			}
			id := measID(t, ctx, c)
			if h := measHolder(t, root); !h.Valid || uint64(h.Int64) != id {
				t.Fatalf("holder = %v, want %d", h, id)
			}
			if how == "conn.Close+db.Close" {
				c.Close()
			}
			if err := hdb.Close(); err != nil {
				t.Logf("db.Close: %v", err)
			}
			// From another session: how long until the sign and the
			// session are gone.
			start := time.Now()
			var h sql.NullInt64
			var inList int
			first := true
			var firstH sql.NullInt64
			var firstIn int
			for {
				if err := root.QueryRow(`SELECT IS_USED_LOCK('`+measSign+`'),
					(SELECT COUNT(*) FROM information_schema.PROCESSLIST WHERE ID = ?)`, id).Scan(&h, &inList); err != nil {
					t.Fatal(err)
				}
				if first {
					firstH, firstIn, first = h, inList, false
				}
				if (!h.Valid && inList == 0) || time.Since(start) > 3*time.Second {
					break
				}
				time.Sleep(time.Millisecond)
			}
			t.Logf("U3(i) %s: first read right after Close: IS_USED_LOCK=%v in processlist=%d; gone (lock=%v, listed=%d) after %v",
				how, firstH, firstIn, h, inList, time.Since(start))
			if how == "conn.Close+db.Close" && (h.Valid || inList != 0) {
				t.Errorf("U3(i) %s: sign or session still there 3s after Close", how)
			}
			if how != "conn.Close+db.Close" {
				c.Close() // return it; the pool is closed, so the session ends now
				time.Sleep(200 * time.Millisecond)
			}
		}
		// Control: Conn.Close alone on a pooled DB does not end the session.
		hdb := measDB(t, inst, "root", "", 0)
		hdb.SetMaxOpenConns(4)
		c, err := hdb.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var got int
		_ = c.QueryRowContext(ctx, "SELECT GET_LOCK('"+measSign+"', 0)").Scan(&got)
		id := measID(t, ctx, c)
		c.Close()
		h := measHolder(t, root)
		t.Logf("control: sql.Conn.Close only, IS_USED_LOCK=%v (id was %d): a pool keeps the session", h, id)
		hdb.Close()
		var gone bool
		for i := 0; i < 1000 && !gone; i++ {
			gone = !measHolder(t, root).Valid
			time.Sleep(time.Millisecond)
		}
		if !gone {
			t.Fatal("the sign outlived the closed pool")
		}
	})

	t.Run("U3ii", func(t *testing.T) {
		execAll(t, root, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF")
		execAll(t, root, "SET GLOBAL log_output = 'TABLE'", "TRUNCATE TABLE mysql.general_log", "SET GLOBAL general_log = ON")
		defer func() { root.Exec("SET GLOBAL general_log = OFF") }()
		for _, how := range []string{"KILL", "wait_timeout"} {
			hdb := measDB(t, inst, "root", "", 0)
			c, err := hdb.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var got int
			if err := c.QueryRowContext(ctx, "SELECT GET_LOCK('"+measSign+"', 0)").Scan(&got); err != nil || got != 1 {
				t.Fatalf("GET_LOCK = %d, %v", got, err)
			}
			id := measID(t, ctx, c)
			if how == "KILL" {
				execAll(t, root, fmt.Sprintf("KILL %d", id))
				time.Sleep(300 * time.Millisecond)
			} else {
				if _, err := c.ExecContext(ctx, "SET SESSION wait_timeout = 1"); err != nil {
					t.Fatal(err)
				}
				time.Sleep(2500 * time.Millisecond)
			}
			marker := "DO 31337" + strconv.Itoa(len(how))
			_, err = c.ExecContext(ctx, marker)
			t.Logf("U3(ii) %s: statement on the dead sign session returned: %v", how, err)
			if err == nil {
				t.Errorf("U3(ii) %s: statement on a dead session succeeded", how)
			}
			// A second try on the same *sql.Conn.
			_, err2 := c.ExecContext(ctx, marker)
			t.Logf("U3(ii) %s: second try: %v", how, err2)
			time.Sleep(300 * time.Millisecond)
			var n int
			if err := root.QueryRow("SELECT COUNT(*) FROM mysql.general_log WHERE command_type = 'Query' AND argument = ?", marker).Scan(&n); err != nil {
				t.Fatal(err)
			}
			t.Logf("U3(ii) %s: general log holds %d executions of %q (0 = never reached mysqld by any session)", how, n, marker)
			if n != 0 {
				t.Errorf("U3(ii) %s: the statement reached mysqld %d times", how, n)
			}
			c.Close()
			hdb.Close()
		}
	})

	t.Run("U4", func(t *testing.T) {
		raw, err := os.ReadFile(inst.PIDFile)
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil || pid <= 1 {
			t.Fatalf("pid file: %q", raw)
		}
		t.Logf("U4: stopping exactly the instance's own pid %d", pid)
		execAll(t, root, "SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON")
		hdb := measDB(t, inst, "root", "", 800*time.Millisecond)
		c, err := hdb.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var got int
		if err := c.QueryRowContext(ctx, "SELECT GET_LOCK('"+measSign+"', 0)").Scan(&got); err != nil || got != 1 {
			t.Fatalf("GET_LOCK = %d, %v", got, err)
		}
		id := measID(t, ctx, c)
		if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
			t.Fatal(err)
		}
		for i := 0; ; i++ {
			st, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
			if strings.Contains(string(st), "State:\tT") {
				break
			}
			if i > 200 {
				t.Fatalf("mysqld %d did not stop: %s", pid, st)
			}
			time.Sleep(5 * time.Millisecond)
		}
		resumed := false
		defer func() {
			if !resumed {
				syscall.Kill(pid, syscall.SIGCONT)
			}
		}()
		_, err = c.ExecContext(ctx, "SET GLOBAL read_only = OFF")
		t.Logf("U4: client statement while mysqld was stopped: %v", err)
		if err == nil {
			t.Fatal("statement answered by a stopped mysqld")
		}
		// The client gives up and closes the session, as takeSign's Close.
		hdb.Close()
		type obs struct {
			lock sql.NullInt64
			ro   bool
		}
		results := make(chan []obs, 1)
		go func() {
			var seq []obs
			poll := measDB(t, inst, "root", "", 0)
			end := time.Now().Add(6 * time.Second)
			for time.Now().Before(end) {
				var o obs
				if err := poll.QueryRow("SELECT IS_USED_LOCK('"+measSign+"'), @@global.read_only").Scan(&o.lock, &o.ro); err == nil {
					if len(seq) == 0 || seq[len(seq)-1] != o {
						seq = append(seq, o)
					}
				}
				time.Sleep(2 * time.Millisecond)
			}
			results <- seq
		}()
		time.Sleep(300 * time.Millisecond)
		if err := syscall.Kill(pid, syscall.SIGCONT); err != nil {
			t.Fatal(err)
		}
		resumed = true
		seq := <-results
		for _, o := range seq {
			t.Logf("U4: after SIGCONT observed IS_USED_LOCK=%v read_only=%v", o.lock, o.ro)
		}
		_ = id
		// Safety: whenever read_only is still ON the sign must not have
		// been read free before the statement was applied.
		sawFreeBefore := false
		applied := false
		for _, o := range seq {
			if !o.ro {
				applied = true
			}
			if !o.lock.Valid && o.ro && !applied {
				sawFreeBefore = true
			}
		}
		t.Logf("U4: statement applied after the client was gone: %v; sign read free while read_only still ON: %v", applied, sawFreeBefore)
		if sawFreeBefore {
			t.Error("U4: sign read free while the stalled statement was still to be applied")
		}
	})
}

// enableGeneralLog logs every statement of inst into mysql.general_log.
func enableGeneralLog(t *testing.T, db *sql.DB) {
	t.Helper()
	execAll(t, db, "SET GLOBAL log_output = 'TABLE'", "SET GLOBAL general_log = ON")
	t.Cleanup(func() { db.Exec("SET GLOBAL general_log = OFF") })
}

// loggedStatements are the text statements the general log holds so far,
// oldest first, with the connection that ran each.
type loggedStatement struct {
	Thread uint64
	Text   string
}

func loggedStatements(t *testing.T, db *sql.DB) []loggedStatement {
	t.Helper()
	rows, err := db.Query("SELECT thread_id, CAST(argument AS CHAR) FROM mysql.general_log WHERE command_type = 'Query' ORDER BY event_time")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []loggedStatement
	for rows.Next() {
		var s loggedStatement
		if err := rows.Scan(&s.Thread, &s.Text); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// signHolderOf is IS_USED_LOCK(sign) on db: 0 when free.
func signHolderOf(t *testing.T, db *sql.DB, sign string) uint64 {
	t.Helper()
	var h sql.NullInt64
	if err := db.QueryRow("SELECT IS_USED_LOCK('" + sign + "')").Scan(&h); err != nil {
		t.Fatal(err)
	}
	return uint64(h.Int64)
}

// TestTakeSignHoldsAndReportsHolder: takeSign holds the sign on a session
// of its own; a second one does not wait and names the holder; the text
// is P130 word for word.
func TestTakeSignHoldsAndReportsHolder(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	root := rootDB(t, inst)
	ctx := context.Background()
	s, err := mysql.TakeSign(ctx, inst.Host(), mysql.SignPromoteOpen)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got := signHolderOf(t, root, mysql.SignPromoteOpen); got == 0 || got != s.ID() {
		t.Fatalf("IS_USED_LOCK = %d, want the session id %d", got, s.ID())
	}
	if got := measID(t, ctx, s.Conn()); got != s.ID() {
		t.Errorf("Conn() is session %d, ID() says %d", got, s.ID())
	}
	start := time.Now()
	_, err = mysql.TakeSign(ctx, inst.Host(), mysql.SignPromoteOpen)
	var held mysql.SignHeldError
	if !errors.As(err, &held) || held.Holder != s.ID() || held.Sign != mysql.SignPromoteOpen {
		t.Fatalf("second takeSign = %v; want a signHeldError naming holder %d", err, s.ID())
	}
	if time.Since(start) > 3*time.Second {
		t.Errorf("second takeSign waited %v; GET_LOCK is always with 0 seconds", time.Since(start))
	}
	want := `tanda "sedang membuka tulis" di MySQL server ini dipegang sambungan lain (id ` + strconv.FormatUint(s.ID(), 10) +
		`): perintah pembuka tulis dari promote sebelumnya mungkin masih berjalan, atau sambungan lain memakai nama itu; ` +
		`tulis tidak dibuka. Bila ini berulang, mulai ulang MySQL di server ini`
	if err.Error() != want {
		t.Errorf("text\n%q\nwant\n%q", err.Error(), want)
	}
	// The failed try leaves no session behind.
	if got := signHolderOf(t, root, mysql.SignPromoteOpen); got != s.ID() {
		t.Errorf("holder after the failed try = %d, want %d", got, s.ID())
	}
	if err := s.Close(); err != nil {
		t.Errorf("Close = %v", err)
	}
	if err := s.Close(); err != nil {
		t.Errorf("second Close = %v", err)
	}
}

// TestSignHeldErrorUnknownHolder: IS_USED_LOCK already NULL when read
// gives holder 0 and the text says "tidak diketahui".
func TestSignHeldErrorUnknownHolder(t *testing.T) {
	got := mysql.SignHeldError{Sign: mysql.SignPromoteOpen}.Error()
	if want := fmt.Sprintf(mysql.TextSignOpenHeld, "tidak diketahui"); got != want || !strings.Contains(got, "(id tidak diketahui)") {
		t.Errorf("text %q, want %q", got, want)
	}
}

// TestSignCloseGivesUpAtOnce (Review Focus 3): once Close returned, the
// sign is free for the next taker, every time (measurement U3(i): the
// session alone goes away a few milliseconds after the client closes).
func TestSignCloseGivesUpAtOnce(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	root := rootDB(t, inst)
	ctx := context.Background()
	for i := 0; i < 40; i++ {
		s, err := mysql.TakeSign(ctx, inst.Host(), mysql.SignPromoteOpen)
		if err != nil {
			t.Fatalf("round %d: take: %v", i, err)
		}
		s.Close()
		if got := signHolderOf(t, root, mysql.SignPromoteOpen); got != 0 {
			t.Fatalf("round %d: sign still held by %d right after Close", i, got)
		}
	}
}

// TestSignConnOfDeadSessionSendsNothing (U3(ii)): a statement on the
// connection of a session that was killed fails and reaches mysqld by no
// other session.
func TestSignConnOfDeadSessionSendsNothing(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	root := rootDB(t, inst)
	enableGeneralLog(t, root)
	ctx := context.Background()
	s, err := mysql.TakeSign(ctx, inst.Host(), mysql.SignPromoteOpen)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	execAll(t, root, fmt.Sprintf("KILL %d", s.ID()))
	for i := 0; i < 100 && inProcessList(t, root, s.ID()); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := s.Conn().ExecContext(ctx, "DO 4242424"); err == nil {
		t.Error("a statement on the killed session succeeded")
	}
	time.Sleep(200 * time.Millisecond)
	for _, st := range loggedStatements(t, root) {
		if st.Text == "DO 4242424" {
			t.Errorf("the statement reached mysqld on connection %d", st.Thread)
		}
	}
	if got := signHolderOf(t, root, mysql.SignPromoteOpen); got != 0 {
		t.Errorf("sign still held by %d after its session was killed", got)
	}
}

// mysqldPid is the pid in pidFile: exactly the instance a test started.
func mysqldPid(t *testing.T, pidFile string) int {
	t.Helper()
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 1 {
		t.Fatalf("pid file %s: %q", pidFile, raw)
	}
	return pid
}

// stopProcess sends SIGSTOP to pid and waits until it is stopped.
func stopProcess(t *testing.T, pid int) {
	t.Helper()
	if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	for i := 0; ; i++ {
		st, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
		if strings.Contains(string(st), "State:\tT") {
			return
		}
		if i > 400 {
			t.Fatalf("process %d did not stop: %s", pid, st)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
