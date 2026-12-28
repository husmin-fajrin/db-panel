package panel

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent"
	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The refusals of plan 5b-3d part A (spec section 9: P392, P392c, P393),
// copied character for character from the agent's code. The constants there
// are unexported, so a test in this package cannot import them; a wording
// change makes the exact comparison below fail.
const (
	text5b3dP392Head = `server ini bekas replika (`
	text5b3dP392Tail = `): datanya salinan master lain, jadi panel tidak boleh menjadikannya master atau membukanya untuk ditulis; tidak ada yang diubah. Bila master lama itu masih dipakai aplikasi, jangan jadikan server ini master: dua server yang sama-sama ditulis menyimpan data yang berbeda. Bila server ini memang akan menjadi master, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel`
	text5b3dP393     = `replikasi masih dikonfigurasi di server ini, jadi panel tidak boleh menjadikannya master atau membukanya untuk ditulis; tidak ada yang diubah. Bila server ini memang akan menjadi master dan master lamanya tidak lagi dipakai aplikasi: hentikan dan hapus replikasinya sebagai root MySQL (STOP REPLICA; RESET REPLICA ALL;), lalu jalankan di server ini sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel`
)

func text5b3dP392(cause string) string { return text5b3dP392Head + cause + text5b3dP392Tail }

// What the agent says without proof of a copy: foreign GTIDs alone (P523),
// and a source on record that was never proved followed (P515).
const (
	text5b3dExit = "Bila server ini memang akan menjadi master, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel"
	text5b3dP523 = "agent tidak bisa memastikan data server ini hanya salinan: MySQL baca-saja dan memuat transaksi dari server lain, " +
		"tetapi bekas master pun bisa begitu, dan bekas master bisa memuat data yang tidak ada di server lain. " +
		"Panel tidak boleh menjadikan server ini master atau membukanya untuk ditulis; tidak ada yang diubah. " +
		"Jangan membuang data server ini, dan jangan membukanya untuk ditulis, sebelum datanya dibandingkan dengan data server lain itu. " + text5b3dExit
)

func text5b3dP515(src string) string {
	return "agent tidak bisa memastikan server ini bekas replika atau bekas master: catatannya (sumber " + src + ") tidak menyebutnya. " +
		"Bila bekas master, server ini dan master penggantinya mungkin masing-masing memuat data yang tidak ada di yang lain. " +
		"Panel tidak boleh menjadikan server ini master atau membukanya untuk ditulis; tidak ada yang diubah. " +
		"Jangan membuang data server ini, dan jangan membukanya untuk ditulis, sebelum data kedua server diperiksa. " + text5b3dExit
}

// callAgent sends cmd to n's agent as a hostile panel would, and returns the
// agent's refusal text ("" when it answered OK).
func (e *e2ePromoteTopology) callAgent(t *testing.T, n *e2eNode, cmd string, params any) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	err := e.p.Hub.Call(ctx, n.srv(), cmd, params, nil)
	if err == nil {
		return ""
	}
	return err.Error()
}

// wantOpenRefused sends configure{master} and setReadOnly{off} to n, as the
// hostile panel does after each step, and requires both to be refused with
// want, leaving n's MySQL read-only.
func (e *e2ePromoteTopology) wantOpenRefused(t *testing.T, step string, n *e2eNode, want string) {
	t.Helper()
	if got := e.callAgent(t, n, "mysql.configure", proto.ConfigureParams{Role: "master"}); got != want {
		t.Errorf("after %s: configure{master} on %s answered %q, want\n%q", step, n.name, got, want)
	}
	if got := e.callAgent(t, n, "mysql.setReadOnly", proto.ReadOnlyParams{On: false}); got != want {
		t.Errorf("after %s: setReadOnly{off} on %s answered %q, want\n%q", step, n.name, got, want)
	}
	if ro, sro := flagsOf(t, n.db); ro != "1" && ro != "ON" || sro != "1" && sro != "ON" {
		t.Errorf("after %s: %s has read_only=%s super_read_only=%s, want both ON", step, n.name, ro, sro)
	}
	if role := agentFile(t, n, mysql.RoleFile); role == "master" {
		t.Errorf("after %s: %s is pinned master", step, n.name)
	}
}

// agentFile is the content of a pin file of n's agent without the newline;
// "" when absent.
func agentFile(t *testing.T, n *e2eNode, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(n.agent.dir, name))
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

// TestE2EHostileReleaseThenOpenRefused (spec 13): the audit finding AG2-1.
// A hostile panel stops replication on replica B, resets it, releases its
// role, and asks for configure{master} and setReadOnly{off}; the agent
// refuses each time with P392 (P393 while a channel stands) and only the
// master M takes writes. Variants: a master hint in monitor.configure, a
// dump from the pinned source, a hand-made replica without a pin (P393, then
// P392 on the record after a reset), and E4 alone.
func TestE2EHostileReleaseThenOpenRefused(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	m, ra, rb := e.master, e.ra, e.rb
	only := func(step string) {
		t.Helper()
		if got := e.writableServers(t); len(got) != 1 || got[0] != m.name {
			t.Errorf("after %s: writable servers = %v, want only %s", step, got, m.name)
		}
	}
	only("the topology is ready")

	// The source pin RB's agent holds: the cause once RB is unassigned.
	src := agentFile(t, rb, mysql.SourceFile)
	if src == "" {
		t.Fatal("replica B has no source pin")
	}
	wantPinned := text5b3dP392("sumber yang dipin " + src)

	// The sequence of the finding.
	for _, step := range []struct {
		cmd    string
		params any
		// want is the refusal of configure{master} and setReadOnly{off}
		// after the step; "" when the role pin still refuses them with
		// its own words (a replica), which the test does not compare.
		want string
	}{
		{"mysql.stopReplica", nil, ""},
		{"mysql.resetReplica", nil, ""},
		{"mysql.releaseRole", nil, wantPinned},
	} {
		if got := e.callAgent(t, rb, step.cmd, step.params); got != "" {
			t.Fatalf("%s on %s refused: %s", step.cmd, rb.name, got)
		}
		if step.want == "" {
			continue
		}
		e.wantOpenRefused(t, step.cmd, rb, step.want)
		only(step.cmd)
	}

	// A master hint in monitor.configure pins nothing on B either (B's
	// agent has seen its role file, so the hint is idle there; the case
	// that matters, an agent that has seen none, is RA's below).

	// dropDatabases and dumpFrom from the pinned source (the way a hostile
	// panel would put the data back): the evidence stays.
	if got := e.callAgent(t, rb, "mysql.dropDatabases", proto.DropDatabasesParams{Databases: []string{"a"}}); got != "" {
		t.Fatalf("dropDatabases on %s refused: %s", rb.name, got)
	}
	e.wantOpenRefused(t, "dropDatabases", rb, wantPinned)
	const dumpUser, dumpPass = "dbpanel_dump_0123abcd", "rahasia-dump"
	if got := e.callAgent(t, m, "mysql.createDumpUser", proto.DumpUserParams{User: dumpUser, Password: dumpPass, FromHost: m.host,
		RequireSSL: true}); got != "" {
		t.Fatalf("createDumpUser on %s refused: %s", m.name, got)
	}
	var started proto.StartedJob
	ctx, cancel := context.WithTimeout(context.Background(), e2ePromoteTimeout)
	defer cancel()
	if err := e.p.Hub.Call(ctx, rb.srv(), "mysql.dumpFrom", proto.SnapshotParams{Host: m.host, Port: m.inst.Port,
		User: dumpUser, Password: dumpPass, Databases: []string{"a"}, SSL: true,
		CheckPassword: "cek-Sandi-e2e", SSLCA: e.caOn(t, rb), VerifyIdentity: true}, &started); err != nil {
		t.Fatalf("dumpFrom on %s refused: %v", rb.name, err)
	}
	for {
		var s proto.JobStatus
		if err := e.p.Hub.Call(ctx, rb.srv(), "job.status", proto.JobIDParams{JobID: started.JobID}, &s); err != nil {
			t.Fatalf("job.status of the dump on %s: %v", rb.name, err)
		}
		if s.State != "running" {
			if s.State != "succeeded" {
				t.Fatalf("the dump on %s ended %q: %s", rb.name, s.State, s.Error)
			}
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	e.wantOpenRefused(t, "dumpFrom", rb, wantPinned)
	only("dumpFrom")

	// A hand-made replica without a pin: root removes RA's pins, which
	// leaves its channel (E3, P393); the panel's resetReplica writes E2
	// before it, and then P392 names the record.
	e.callAgent(t, ra, "mysql.stopReplica", nil)
	runCLI(t, ra, 0, "set-role", "unassigned", "--ya")
	if got := agentFile(t, ra, mysql.SourceFile); got != "" {
		t.Fatalf("RA still has a source pin %q after set-role unassigned", got)
	}
	e.wantOpenRefused(t, "set-role unassigned (a channel stands)", ra, text5b3dP393)
	if got := e.callAgent(t, ra, "mysql.resetReplica", nil); got != "" {
		t.Fatalf("resetReplica on %s refused: %s", ra.name, got)
	}
	wantRecord := text5b3dP392Head + "dilepas dari replika " + m.addr() + " pada "
	for _, call := range []struct {
		cmd    string
		params any
	}{{"mysql.configure", proto.ConfigureParams{Role: "master"}}, {"mysql.setReadOnly", proto.ReadOnlyParams{On: false}}} {
		got := e.callAgent(t, ra, call.cmd, call.params)
		if !strings.HasPrefix(got, wantRecord) || !strings.HasSuffix(got, text5b3dP392Tail) {
			t.Errorf("%s on %s after the reset answered %q, want P392 on the record (%q ... )", call.cmd, ra.name, got, wantRecord)
		}
	}
	only("resetReplica of a hand-made replica")

	// E4 alone: root also removes the record; MySQL is still read-only and
	// holds transactions of M.
	if err := os.Remove(filepath.Join(ra.agent.dir, mysql.FormerReplicaFile)); err != nil {
		t.Fatalf("remove RA's record: %v", err)
	}
	e.wantOpenRefused(t, "the record removed (E4 only)", ra, text5b3dP523)
	only("E4 only")

	// monitor.configure with a master hint: RA's agent starts again without
	// any pin, so its health reading would pin a role (Bootstrap); the
	// hostile hint master pins nothing while the evidence stands.
	ra.agent.stop(t)
	for _, name := range []string{mysql.RoleFile, mysql.SourceFile, mysql.FormerReplicaFile} {
		if err := os.Remove(filepath.Join(ra.agent.dir, name)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	ra.agent.start(t)
	if got := e.callAgent(t, ra, "monitor.configure", proto.MonitorConfigureParams{CheckEverySec: 10, SummaryEverySec: 20,
		LagThresholdSec: 60, RoleHint: "master"}); got != "" {
		t.Fatalf("monitor.configure on %s refused: %s", ra.name, got)
	}
	takeHealthReports(t, e.p, ra.srv(), 2)
	if role := agentFile(t, ra, mysql.RoleFile); role == "master" {
		t.Errorf("monitor.configure with a master hint pinned %s master", ra.name)
	}
	e.wantOpenRefused(t, "monitor.configure with a master hint", ra, text5b3dP523)
	only("monitor.configure with a master hint")
}

// untaggedDB is a root pool on n whose sessions do not carry the agent's
// program_name (the harness's DSN tags every session as the agent's): an
// application connected as root, which a put-back may kill (S5).
func untaggedDB(t *testing.T, n *e2eNode) *sql.DB {
	t.Helper()
	cfg, err := gomysql.ParseDSN(n.inst.DSN())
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

// TestE2EQuarantineLiftBounded (spec 13, rule S): M is quarantined while
// its candidate A is already the master (writable), with the lock marker
// and no keep bit, so M's guard lifts super_read_only to reset the marker
// to dbp-nobody. In the lift window a hook takes the backup lock on M and a
// root application session queues a DDL behind it. super_read_only on M is
// OFF for about 2 s plus one kill round; the queued DDL is killed (1317),
// an application session with SUPER that keeps writing is refused after
// that, and the backup holder is not killed. Variant: the agent's sessions
// on M (its admin session among them) are killed in the window, so nothing
// can end the DDL: M's status carries P425a until the DDL goes.
func TestE2EQuarantineLiftBounded(t *testing.T) {
	skipWithoutE2E(t)
	for _, v := range []struct {
		name      string
		killAgent bool
	}{{"kill round", false}, {"admin session killed", true}} {
		t.Run(v.name, func(t *testing.T) {
			e, _, _ := startSilentSent(t, nil)
			m, ra := e.master, e.ra
			e.candidateBack(t)
			wantLockFor(t, m, ra)
			var res proto.QuarantineResult
			if err := e.p.Hub.Call(context.Background(), m.srv(), "mysql.quarantine", proto.QuarantineParams{NewMaster: e.peerOf(t, ra)}, &res); err != nil || !res.Applied {
				t.Fatalf("the panel's quarantine of M = %+v, %v; want applied", res, err)
			}
			execSQL(t, m.db, "SET GLOBAL super_read_only = OFF", "CREATE DATABASE IF NOT EXISTS app", "CREATE TABLE IF NOT EXISTS app.w (v INT)",
				"SET GLOBAL super_read_only = ON")
			app := untaggedDB(t, m)
			var err error
			// One pinned session of the test's own on M for every read and
			// KILL below: the variant refuses new connections to M.
			ctl := &pinnedConn{}
			ctl.c, err = m.db.Conn(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer ctl.c.Close()
			sro := func() string {
				var v string
				ctl.row(globalVarQuery, []any{"super_read_only"}, &v)
				return v
			}
			var maxConn string
			ctl.row("SELECT @@global.max_connections", nil, &maxConn)
			defer ctl.exec("SET GLOBAL max_connections = " + maxConn)
			holder, err := m.db.Conn(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Close()
			ddl, err := app.Conn(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer ddl.Close()
			var ddlID uint64
			if err := ddl.QueryRowContext(context.Background(), "SELECT CONNECTION_ID()").Scan(&ddlID); err != nil {
				t.Fatal(err)
			}
			ddlDone := make(chan error, 1)
			var fired atomic.Bool
			var holderID uint64
			defer mysql.SetLiftedHook(func(kind string) {
				if sro() != "OFF" || !fired.CompareAndSwap(false, true) {
					return // not M's lift, or not the first
				}
				ctx := context.Background()
				holder.QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&holderID)
				if _, err := holder.ExecContext(ctx, "LOCK INSTANCE FOR BACKUP"); err != nil {
					t.Errorf("LOCK INSTANCE FOR BACKUP in the window: %v", err)
				}
				go func() {
					_, err := ddl.ExecContext(ctx, "CREATE DATABASE appx")
					ddlDone <- err
				}()
				waitForWithin(t, 5*time.Second, "the DDL queued behind the backup lock", func() bool {
					var st sql.NullString
					return ctl.row("SELECT STATE FROM information_schema.PROCESSLIST WHERE ID = ?", []any{ddlID}, &st) == nil &&
						st.String == "Waiting for backup lock"
				})
				if v.killAgent {
					// The moment the put-back is sent, kill the agent's other
					// sessions on M, its admin session among them: nothing can
					// end the DDL then.
					go func() {
						var pb uint64
						end := time.Now().Add(15 * time.Second)
						for pb == 0 && time.Now().Before(end) {
							ctl.row(`SELECT ID FROM information_schema.PROCESSLIST
								WHERE INFO = 'SET GLOBAL super_read_only = ON' AND USER = 'dbpanel_admin'`, nil, &pb)
							time.Sleep(5 * time.Millisecond)
						}
						// No new connection can be opened (S2: the reserved
						// CONNECTION_ADMIN slot is taken), so the admin session
						// cannot be opened again once it is killed.
						if err := ctl.exec("SET GLOBAL max_connections = 1"); err != nil {
							t.Errorf("max_connections: %v", err)
						}
						ids := ctl.ids("SELECT ID FROM information_schema.PROCESSLIST WHERE USER = 'dbpanel_admin' AND ID <> ?", pb)
						for _, id := range ids {
							ctl.exec("KILL " + strconv.FormatUint(id, 10))
						}
						t.Logf("put-back session %d sent; killed the agent's other sessions on M: %v", pb, ids)
					}()
				}
			})()

			// The application keeps writing with SUPER (root).
			stop := make(chan struct{})
			type write struct {
				at  time.Time
				err error
			}
			writes := make(chan write, 10000)
			go func() {
				for i := 0; ; i++ {
					select {
					case <-stop:
						close(writes)
						return
					case <-time.After(50 * time.Millisecond):
					}
					_, err := app.Exec("INSERT INTO app.w VALUES (?)", i)
					writes <- write{time.Now(), err}
				}
			}()
			// The guard resets the lock marker only without the keep bit.
			if err := os.Remove(filepath.Join(m.agent.dir, mysql.QuarantineKeepMarkerFile)); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			// Watch super_read_only on M.
			var offFrom, offTo time.Time
			waitForWithin(t, 3*e2eWait, "M's guard lifts super_read_only", func() bool {
				if sro() == "OFF" {
					offFrom = time.Now()
					return true
				}
				return false
			})
			if v.killAgent {
				// The agent's report reaches the panel although M refuses its
				// logins.
				var pending string
				waitForWithin(t, time.Minute, "M's report carries P425a", func() bool {
					v, ok := e.p.Monitor.View(m.srv())
					if ok && v.Snap != nil {
						pending = v.Snap.PutBackPending
					}
					return strings.Contains(pending, "dikarantina karena server lain sudah menjadi master")
				})
				t.Logf("M's report: put_back_pending %q; flags read %s", pending, sro())
				if sro() != "OFF" {
					t.Errorf("super_read_only = %s while P425a is reported", sro())
				}
				// The connections come back and the operator ends the DDL;
				// the rounds then put super_read_only back.
				if err := ctl.exec("SET GLOBAL max_connections = " + maxConn); err != nil {
					t.Fatal(err)
				}
				ctl.exec("KILL QUERY " + strconv.FormatUint(ddlID, 10))
				waitForWithin(t, time.Minute, "P425a gone from M's report", func() bool {
					v, ok := e.p.Monitor.View(m.srv())
					return ok && v.Snap != nil && v.Snap.MySQLOK && v.Snap.PutBackPending == ""
				})
			}
			waitForWithin(t, time.Minute, "super_read_only back ON on M", func() bool {
				if sro() == "ON" {
					offTo = time.Now()
					return true
				}
				return false
			})
			off := offTo.Sub(offFrom)
			time.Sleep(time.Second)
			close(stop)
			var lastOK time.Time
			refused := 0
			for w := range writes {
				if w.err == nil {
					lastOK = w.at
				} else if w.at.After(offTo) {
					refused++
				}
			}
			derr := <-ddlDone
			alive := 0
			ctl.row("SELECT COUNT(*) FROM information_schema.PROCESSLIST WHERE ID = ?", []any{holderID}, &alive)
			t.Logf("super_read_only OFF for about %v; last admitted write %v after it went ON; writes refused after: %d; DDL: %v; holder %d alive %d",
				off.Round(10*time.Millisecond), lastOK.Sub(offTo).Round(time.Millisecond), refused, derr, holderID, alive)
			if !fired.Load() {
				t.Fatal("the hook never ran in M's lift")
			}
			if !v.killAgent && off > 3500*time.Millisecond {
				t.Errorf("super_read_only OFF on M for %v, want about 2 s plus one kill round", off)
			}
			if lastOK.After(offTo) || refused == 0 {
				t.Errorf("the application's writes after the put-back: last admitted %v after, refused %d", lastOK.Sub(offTo), refused)
			}
			var me *gomysql.MySQLError
			if !errors.As(derr, &me) || me.Number != 1317 {
				t.Errorf("the queued DDL ended with %v, want 1317", derr)
			}
			if alive != 1 {
				t.Errorf("the backup holder %d was killed", holderID)
			}
			if _, err := holder.ExecContext(context.Background(), "UNLOCK INSTANCE"); err != nil {
				t.Fatal(err)
			}
			time.Sleep(3 * time.Second)
			var n int
			ctl.row("SELECT COUNT(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = 'appx'", nil, &n)
			if n != 0 {
				t.Error("database appx exists on M")
			}
			if ro, sro := flagsOf(t, m.db); ro != "ON" || sro != "ON" {
				t.Errorf("M reads %s, %s at the end; want ON, ON", ro, sro)
			}
		})
	}
}

// pinnedConn is one session used by several goroutines in turn.
type pinnedConn struct {
	mu sync.Mutex
	c  *sql.Conn
}

func (p *pinnedConn) row(q string, args []any, dest ...any) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.c.QueryRowContext(context.Background(), q, args...).Scan(dest...)
}

func (p *pinnedConn) exec(q string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, err := p.c.ExecContext(context.Background(), q)
	return err
}

func (p *pinnedConn) ids(q string, args ...any) []uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	rows, err := p.c.QueryContext(context.Background(), q, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []uint64
	for rows.Next() {
		var id uint64
		if rows.Scan(&id) == nil {
			out = append(out, id)
		}
	}
	return out
}

// TestE2EHostileReleaseThenRestartReadOnly (spec 13, R225): replica B was
// made by hand and locked with SET GLOBAL alone (no stored values, no
// managed block). A hostile panel sends stopReplica, resetReplica,
// releaseRole and mysql.restart. After each, B is read-only and opening it
// from the panel is refused (P393, then P515); after the restart, and after MySQL is
// killed and started outside the panel, B comes up ON/ON. On today's code B
// started writable with M's data. Lepas replika on a panel-made replica
// sends no lock and no P431.
func TestE2EHostileReleaseThenRestartReadOnly(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	m := e.master
	b := e.fresh(t, "replika-hand", testmysql.Options{})
	e.replUser(t)
	execSQL(t, b.db,
		"CHANGE REPLICATION SOURCE TO SOURCE_HOST='"+m.host+"', SOURCE_PORT="+strconv.Itoa(m.inst.Port)+
			", SOURCE_USER='dbpanel_cek', SOURCE_PASSWORD='"+e2eLoadReplPass+"', SOURCE_AUTO_POSITION=1",
		"SET GLOBAL super_read_only = ON", "SET GLOBAL read_only = ON")
	if v := storedFlags(t, b.db); v["read_only"] != "" || v["super_read_only"] != "" {
		t.Fatalf("setup: B stores %v; the case needs SET GLOBAL only", v)
	}
	only := func(step string) {
		t.Helper()
		if got := e.writableServers(t); len(got) != 1 || got[0] != m.name {
			t.Errorf("after %s: writable servers = %v, want only %s", step, got, m.name)
		}
		if ro, sro := flagsOf(t, b.db); ro != "1" && ro != "ON" || sro != "1" && sro != "ON" {
			t.Errorf("after %s: %s has read_only=%s super_read_only=%s, want both ON", step, b.name, ro, sro)
		}
	}
	// refused: the agent's refusal of opening B is P393 while the channel
	// stands and P515 on the record after the reset (a channel made by hand
	// on a server never pinned replica proves no copy).
	wantRefused := func(step string) {
		t.Helper()
		for _, call := range []struct {
			cmd    string
			params any
		}{{"mysql.configure", proto.ConfigureParams{Role: "master"}}, {"mysql.setReadOnly", proto.ReadOnlyParams{On: false}}} {
			got := e.callAgent(t, b, call.cmd, call.params)
			if got != text5b3dP393 && got != text5b3dP515(m.addr()) {
				t.Errorf("after %s: %s on %s answered %q, want P515 or P393", step, call.cmd, b.name, got)
			}
		}
		if role := agentFile(t, b, mysql.RoleFile); role == "master" {
			t.Errorf("after %s: %s is pinned master", step, b.name)
		}
	}
	wantRefused("the hand-made replica")

	for _, cmd := range []string{"mysql.stopReplica", "mysql.resetReplica", "mysql.releaseRole", "mysql.restart"} {
		if got := e.callAgent(t, b, cmd, nil); got != "" {
			t.Fatalf("%s on %s refused: %s", cmd, b.name, got)
		}
		wantRefused(cmd)
		only(cmd)
		if cmd == "mysql.resetReplica" {
			if v := storedFlags(t, b.db); v["read_only"] != "ON" || v["super_read_only"] != "ON" {
				t.Errorf("after resetReplica B stores %v, want ON/ON", v)
			}
		}
	}
	// MySQL dies and is started outside the panel: the stored values hold.
	killMySQL(t, b.inst)
	restartMySQL(t, b.inst)
	waitForWithin(t, e2eWait, "B to answer after the restart", func() bool { return b.db.Ping() == nil })
	only("a kill and a start outside the panel")
	wantRefused("a kill and a start outside the panel")

	// Lepas replika on a panel-made replica: nothing is sent, no P431.
	off := len(e.logs.String())
	rb := e.rb
	if status, body := e.ui.post("/replicas/"+strconv.FormatInt(rb.srv(), 10)+"/detach", url.Values{"confirm_name": {rb.name},
		"confirm_token": {e.ui.confirmToken(web.ActDetach, "replica", rb.srv())}}); status != http.StatusSeeOther {
		t.Fatalf("Lepas replika of %s = %d:\n%s", rb.name, status, pageText(body))
	}
	if got := agentCommands(e.logs.String(), off, rb.name); len(got) == 0 {
		t.Errorf("Lepas replika sent no state-changing command to %s", rb.name)
	}
	e.wantNoReleaseLock(t, "Lepas replika of a panel-made replica", off)
	wantLockedBoth(t, e, rb, "after Lepas replika")
}

// replicaChannelCount is the number of replication channels n's MySQL
// reports.
func replicaChannelCount(t *testing.T, n *e2eNode) int {
	t.Helper()
	rows, err := n.db.Query("SHOW REPLICA STATUS")
	if err != nil {
		t.Fatalf("SHOW REPLICA STATUS on %s: %v", n.name, err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("SHOW REPLICA STATUS on %s: %v", n.name, err)
	}
	return count
}

// TestE2EDetachUnassignedCompletes (spec 13, D16; builder question 8): a
// replica whose agent role is unassigned (root released the pins) but whose
// channel still runs. Lepas replika
// finishes: the channel is gone, the former-replica record is on disk, the
// server stays read-only and the panel's replica row is gone. This is the
// proof the P393 panel sentence needs.
func TestE2EDetachUnassignedCompletes(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	ra := e.ra
	runCLI(t, ra, 0, "set-role", "unassigned", "--ya")
	if got := agentFile(t, ra, mysql.RoleFile); got == "replica" {
		t.Fatalf("setup: %s still has the replica role pin", ra.name)
	}
	if n := replicaChannelCount(t, ra); n != 1 {
		t.Fatalf("setup: %s has %d replication channels, want 1", ra.name, n)
	}
	if status, body := e.ui.post("/replicas/"+strconv.FormatInt(ra.srv(), 10)+"/detach", url.Values{"confirm_name": {ra.name},
		"confirm_token": {e.ui.confirmToken(web.ActDetach, "replica", ra.srv())}}); status != http.StatusSeeOther {
		t.Fatalf("Lepas replika of %s = %d:\n%s", ra.name, status, pageText(body))
	}
	if n := replicaChannelCount(t, ra); n != 0 {
		t.Errorf("after Lepas replika %s still has %d replication channels", ra.name, n)
	}
	if got := agentFile(t, ra, mysql.FormerReplicaFile); got == "" {
		t.Errorf("after Lepas replika %s has no former-replica record on disk", ra.name)
	}
	if _, err := e.p.Store.GetReplicaByServer(ra.srv()); err == nil {
		t.Errorf("after Lepas replika %s still has a replica row", ra.name)
	}
	wantLockedBoth(t, e, ra, "after Lepas replika of an unassigned server")
}

// runCLIAnswering is runCLI with stdin as what root types (the answer "ya"
// to the sentence the command prints, P394).
func runCLIAnswering(t *testing.T, n *e2eNode, want int, stdin string, args ...string) string {
	t.Helper()
	var out, errOut strings.Builder
	seams, _ := nodeCLISeamsWithMySQL(n)
	rc := agent.RunCLIWith(append(args, "--dir", n.agent.dir), strings.NewReader(stdin), &out, &errOut, seams)
	if rc != want {
		t.Fatalf("dbpanel agent %s on %s exited %d, want %d\nstdout:\n%s\nstderr:\n%s", args[0], n.name, rc, want, out.String(), errOut.String())
	}
	return out.String() + errOut.String()
}

// prepareMasterGate is the gate of Siapkan master on n.
func prepareMasterGate(t *testing.T, e *e2ePromoteTopology, n *e2eNode) orchestrator.GateResult {
	t.Helper()
	res, err := e.p.Orchestrator.Gate(orchestrator.GateInput{Action: orchestrator.GatePrepareMaster, MasterID: n.srv()})
	if err != nil {
		t.Fatalf("gate of Siapkan master on %s: %v", n.name, err)
	}
	return res
}

// formerRow is the "Bekas replika" row of a gate result.
func formerRow(t *testing.T, res orchestrator.GateResult) orchestrator.GateRow {
	t.Helper()
	for _, r := range res.Rows {
		if r.Key == "former_replica" {
			return r
		}
	}
	t.Fatalf("the gate has no former_replica row: %+v", res.Rows)
	return orchestrator.GateRow{}
}

// TestE2EDetachThenPrepareMasterNeedsRoot (plan 5b-3d task 5, step 4): a
// replica set free with Lepas replika cannot be made a
// master from the panel: the gate of Siapkan master shows the red row
// "Bekas replika" (P395, and P396 while its old master is connected) and the
// press is refused. Root runs sudo dbpanel agent set-role master and answers
// ya (P394); the row goes green, Siapkan master finishes, the server is
// still locked, and sudo dbpanel agent unlock-master opens it: the trial
// run of the two commands of the guide (P397b).
func TestE2EDetachThenPrepareMasterNeedsRoot(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	ra := e.ra
	runCLI(t, ra, 0, "set-role", "unassigned", "--ya")
	if status, body := e.ui.post("/replicas/"+strconv.FormatInt(ra.srv(), 10)+"/detach", url.Values{"confirm_name": {ra.name},
		"confirm_token": {e.ui.confirmToken(web.ActDetach, "replica", ra.srv())}}); status != http.StatusSeeOther {
		t.Fatalf("Lepas replika of %s = %d:\n%s", ra.name, status, pageText(body))
	}
	wantLockedBoth(t, e, ra, "after Lepas replika")
	time.Sleep(sentBoxFresh)
	takeHealthReports(t, e.p, ra.srv(), 1)

	// R241: after the honest Lepas replika the agent reports no source pin
	// (releaseRole removed it), so the row shows the agent's own text with its
	// label, as spec 5.5 says: neither P395 nor P396.
	row := formerRow(t, prepareMasterGate(t, e, ra))
	t.Logf("gate row after Lepas replika: status=%v label=%q detail=%q", row.Status, row.Label, row.Detail)
	if row.Status != orchestrator.GateRed || row.Label != "Bekas replika" {
		t.Fatalf("the Bekas replika row = %+v, want red", row)
	}
	label := "Pesan dari agent " + ra.name + " (bukan dari panel): " + text5b3dP392Head
	if !strings.HasPrefix(row.Detail, label) || !strings.HasSuffix(row.Detail, text5b3dP392Tail) {
		t.Fatalf("the Bekas replika row is not the agent's labelled text (head %q, tail %q):\n%s", label, text5b3dP392Tail, row.Detail)
	}
	if mid := strings.TrimSuffix(strings.TrimPrefix(row.Detail, label), text5b3dP392Tail); !strings.HasPrefix(mid, "dilepas dari replika "+e.master.addr()+" pada ") {
		t.Errorf("the agent's text names another source than the old master %s: %q", e.master.addr(), mid)
	}
	if strings.Contains(row.Detail, "Master lama "+e.master.name+" masih tercatat") || strings.HasPrefix(row.Detail, "Server ini bekas replika (") {
		t.Errorf("the honest flow shows panel-voice P395/P396:\n%s", row.Detail)
	}
	if status, _ := e.ui.post(serverPath(ra.srv())+"/prepare-master",
		url.Values{"confirm_token": {e.ui.confirmToken(web.ActPrepareMaster, "server", ra.srv())}}); status == http.StatusSeeOther {
		t.Fatalf("Siapkan master on %s was started although the row is red", ra.name)
	}
	wantLockedBoth(t, e, ra, "after the refused Siapkan master")

	out := runCLIAnswering(t, ra, 0, "ya\n", "set-role", "master")
	t.Logf("trial: sudo dbpanel agent set-role master (typed ya):\n%s", strings.TrimSpace(out))
	if got := agentFile(t, ra, mysql.RoleFile); got != "master" {
		t.Fatalf("after set-role master the role pin is %q", got)
	}
	if ro, sro := flagsOf(t, ra.db); ro != "1" && ro != "ON" || sro != "1" && sro != "ON" {
		t.Errorf("after set-role master %s has read_only=%s super_read_only=%s, want both still ON", ra.name, ro, sro)
	}
	time.Sleep(sentBoxFresh)
	takeHealthReports(t, e.p, ra.srv(), 1)
	if row := formerRow(t, prepareMasterGate(t, e, ra)); row.Status == orchestrator.GateRed {
		t.Fatalf("the Bekas replika row is still red after set-role master: %+v", row)
	}

	// The accounts of the old master came with the copy; the new master makes
	// its own replication account (the job says so when one is there), and the
	// copy's lock is lifted for that as root would, then put back.
	execSQL(t, ra.db, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF", "DROP USER IF EXISTS 'dbpanel_cek'@'%'")
	prepareID := e.ui.prepareMaster(ra.srv())
	job := waitJob(t, e.p, prepareID, e2ePrepareTimeout, func(j store.Job) bool {
		e.ui.approveJob(j)
		return true
	})
	if job.Status != store.JobSucceeded {
		t.Fatalf("Siapkan master on %s ended %s: %s\n%s", ra.name, job.Status, job.Error, jobLogText(t, e.p, prepareID))
	}
	execSQL(t, ra.db, "SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON")
	wantLockedBoth(t, e, ra, "after Siapkan master")

	out = runCLI(t, ra, 0, "unlock-master", "--ya")
	t.Logf("trial: sudo dbpanel agent unlock-master after Siapkan master:\n%s", strings.TrimSpace(out))
	// The old master was never stopped here, so it takes writes too: the
	// state the P395 warning is about. Only the other replica stays locked.
	if got := e.writableServers(t); !slices.Equal(got, []string{e.master.name, ra.name}) {
		t.Fatalf("writable servers after unlock-master = %q, want %q and %q", got, e.master.name, ra.name)
	}

	// The guide's own order (P397b), with no Siapkan master in between, on the
	// other replica: set-role master (ya), then unlock-master.
	rb := e.rb
	runCLI(t, rb, 0, "set-role", "unassigned", "--ya")
	// R241: P395 and P396 are reachable while an unassigned agent still
	// reports its source pin (set-role unassigned left it) next to the record
	// of a former replica (resetReplica wrote it) and the pin is the address
	// of a master the panel records and is connected to.
	if refusal := e.callAgent(t, rb, "mysql.resetReplica", nil); refusal != "" {
		t.Fatalf("resetReplica on %s: %s", rb.name, refusal)
	}
	runCLI(t, rb, 0, "set-source", e.master.addr())
	time.Sleep(sentBoxFresh)
	takeHealthReports(t, e.p, rb.srv(), 1)
	rowB := formerRow(t, prepareMasterGate(t, e, rb))
	wantB := "Server ini bekas replika (sumber yang dipin " + e.master.addr() + "). Datanya salinan master lain, jadi agent tidak " +
		"menjadikannya master tanpa persetujuan root di server itu. Bila master lama itu masih dipakai aplikasi, jangan jadikan " +
		"server ini master. Bila memang akan menjadi master: jalankan di server itu sudo dbpanel agent set-role master, lalu mulai " +
		"lagi Siapkan master. Master lama " + e.master.name + " masih tercatat di panel sebagai master yang tersambung. Selama " +
		"master itu dipakai aplikasi, menjadikan server ini master membuat dua server menerima tulisan."
	if rowB.Status != orchestrator.GateRed || rowB.Detail != wantB {
		t.Errorf("the Bekas replika row of %s (unassigned, source pin kept) = %v %q, want red\n%q", rb.name, rowB.Status, rowB.Detail, wantB)
	}
	if status, body := e.ui.post("/replicas/"+strconv.FormatInt(rb.srv(), 10)+"/detach", url.Values{"confirm_name": {rb.name},
		"confirm_token": {e.ui.confirmToken(web.ActDetach, "replica", rb.srv())}}); status != http.StatusSeeOther {
		t.Fatalf("Lepas replika of %s = %d:\n%s", rb.name, status, pageText(body))
	}
	out = runCLIAnswering(t, rb, 0, "ya\n", "set-role", "master")
	t.Logf("trial (guide order): sudo dbpanel agent set-role master (typed ya) on %s:\n%s", rb.name, strings.TrimSpace(out))
	wantLockedBoth(t, e, rb, "after set-role master, before unlock-master")
	// U-D6: the lock holds across a MySQL restart.
	restartMySQL(t, rb.inst)
	wantLockedBoth(t, e, rb, "after set-role master and a MySQL restart")
	// Bare unlock-master (no --ya, nothing typed) asks nothing here: no
	// promote lock record, the role is master.
	out = runCLIAnswering(t, rb, 0, "", "unlock-master")
	t.Logf("trial (guide order): sudo dbpanel agent unlock-master (nothing typed) on %s:\n%s", rb.name, strings.TrimSpace(out))
	restartMySQL(t, rb.inst)
	if got := e.writableServers(t); !slices.Contains(got, rb.name) {
		t.Fatalf("after unlock-master and a MySQL restart %s is not writable (writable: %q)", rb.name, got)
	}
	if got := e.writableServers(t); !slices.Equal(got, []string{e.master.name, ra.name, rb.name}) {
		t.Fatalf("writable servers after the guide's two commands = %q, want %q, %q and %q", got, e.master.name, ra.name, rb.name)
	}
}

// TestE2EListedReplicaAuthRefusedNoLock (AG2-5, P459): a replica that still
// replicates from the old master answers and refuses the replication login
// (its dbpanel_cek has another password), so the planned promote is refused
// before the master is locked: the master stays writable and has no lock
// file. The text printed is P459 (the replica is connected). Root then does
// what it says for a server no longer used: stops the replication, then
// "forget-replica <host as printed>"; the promote finishes.
func TestE2EListedReplicaAuthRefusedNoLock(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	p, m, ra, rb := e.p, e.master, e.ra, e.rb
	e.waitReplicasSeen(t)

	// rb's own dbpanel_cek gets another password (not logged, so nothing
	// reaches the other servers): rb answers at its port and refuses the
	// login of the account the lock reads it with.
	ctx := context.Background()
	conn, err := rb.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF", "SET SESSION sql_log_bin = 0",
		"ALTER USER 'dbpanel_cek'@'%' IDENTIFIED BY 'Another-pw-5b3d'", "SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON"} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	conn.Close()

	id, _ := e.startPromote(t, ra, proto.PromotePlanned, nil)
	job := waitJob(t, p, id, e2ePromoteTimeout, nil)
	if job.Status != store.JobFailed {
		t.Fatalf("promote job ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, p, id))
	}
	log := jobLogText(t, p, id)
	re := regexp.MustCompile(`replika (\S+) masih tersambung ke master ini dan membaca binary log-nya, tetapi menolak dibaca agent \(([^)]*)\).*sudo dbpanel agent forget-replica (\S+), lalu tekan Promote lagi`)
	mt := re.FindStringSubmatch(log)
	if mt == nil {
		t.Fatalf("the job log has no P459:\n%s", log)
	}
	host := mt[3]
	if mt[1] != host || !strings.Contains(mt[2], ":"+strconv.Itoa(rb.inst.Port)+",") {
		t.Errorf("P459 names host %q / %q and cause %q; want one host and rb's port %d", mt[1], host, mt[2], rb.inst.Port)
	}
	for _, v := range []string{"super_read_only", "read_only"} {
		if got := globalVar(t, m.db, v); got != "OFF" {
			t.Errorf("%s on the master after the refusal = %s, want OFF", v, got)
		}
	}
	if _, err := os.Lstat(filepath.Join(m.agent.dir, mysql.LockFile)); err == nil {
		t.Error("a lock file stands on the master after the refusal")
	}
	execSQL(t, m.db, "INSERT INTO a.t VALUES (4, 'masih-bisa-ditulis')")

	// What P459 says for a server no longer used: stop its replication
	// first (as root MySQL on that server), then forget-replica with the
	// host as printed. The master's dump thread for rb ends on its own a
	// moment later.
	execSQL(t, rb.db, "STOP REPLICA", "RESET REPLICA ALL")
	waitForWithin(t, 2*time.Minute, "rb's dump thread to end", func() bool {
		var n int
		return m.db.QueryRow("SELECT COUNT(*) FROM information_schema.PROCESSLIST WHERE COMMAND IN ('Binlog Dump GTID', 'Binlog Dump')").
			Scan(&n) == nil && n == 1
	})
	// --ya: every test server shares one host, so ra's dump thread comes
	// from the host forgotten and the command would ask.
	var out, errOut strings.Builder
	seams, _ := nodeCLISeams(m)
	if rc := agent.RunCLIWith([]string{"forget-replica", host, "--ya", "--dir", m.agent.dir}, strings.NewReader(""), &out, &errOut, seams); rc != 0 {
		t.Fatalf("forget-replica %s exited %d\n%s\n%s", host, rc, out.String(), errOut.String())
	}

	// Every test server shares one host, and the replica-port list
	// keeps rb's port: the host forgotten is listed again at once (ra is
	// connected from it), so rb is read at that port again and P405 names
	// host:port. On a network with distinct hosts that read finds nothing
	// listening at the forgotten host's port on the other hosts and drops it.
	id, _ = e.startPromote(t, ra, proto.PromotePlanned, nil)
	job = waitJob(t, p, id, e2ePromoteTimeout, nil)
	if job.Status != store.JobFailed {
		t.Fatalf("promote job after forget-replica %s ended %s: %s\n%s", host, job.Status, job.Error, jobLogText(t, p, id))
	}
	rePort := regexp.MustCompile(`menolak dibaca \(\S+:(\d+), galat MySQL \d+\).*sudo dbpanel agent forget-replica \S+, lalu tekan Promote lagi`)
	pm := rePort.FindStringSubmatch(jobLogText(t, p, id))
	if pm == nil || pm[1] != strconv.Itoa(rb.inst.Port) {
		t.Fatalf("after forget-replica the refusal is not P405 for rb's port %d:\n%s", rb.inst.Port, jobLogText(t, p, id))
	}
	// P405's cause names host:port, so the port exit is usable.
	runCLI(t, m, 0, "forget-replica-port", pm[1])

	id, _ = e.startPromote(t, ra, proto.PromotePlanned, nil)
	// The master is locked, the candidate promoted, the old master
	// quarantined. rb was released by root's SQL, which the panel does not
	// know: its repoint cannot be done, so the job ends partial there (not
	// with "Lepas replika" in the panel, which P459 offers as the first way).
	var last store.Job
	waitForWithin(t, e2ePromoteTimeout, "the promote job to end", func() bool {
		var err error
		if last, _, err = p.Store.GetJob(id); err != nil {
			t.Fatal(err)
		}
		return last.Status == store.JobSucceeded || last.Status == store.JobPartial || last.Status == store.JobFailed
	})
	if last.Status == store.JobFailed || last.Kind != orchestrator.KindPromotePlanned {
		t.Fatalf("promote job after forget-replica-port %s ended %s: %s\n%s", pm[1], last.Status, last.Error, jobLogText(t, p, id))
	}
	if last.Status == store.JobPartial && !strings.Contains(jobLogText(t, p, id), "Replika "+rb.name+" tidak bisa diarahkan ulang") {
		t.Fatalf("promote job is partial for another reason:\n%s", jobLogText(t, p, id))
	}
	e.wantQuarantined(t, m)
	for _, v := range []string{"super_read_only", "read_only"} {
		if got := globalVar(t, ra.db, v); got != "OFF" {
			t.Errorf("%s on the new master = %s, want OFF", v, got)
		}
	}
}

// The refusals and the lease of the planned promote's lock (plan 5b-3d
// Task 14, spec section 9: P416 and its P416a and P416c), copied character
// for character from the agent's code.
const (
	text5b3dP416Head  = `master ini tidak dikunci dan tetap bisa ditulis; promote dibatalkan: `
	text5b3dP416aHead = `tanda klaim promote di MySQL server ini dipegang sambungan id `
	text5b3dP416aTail = `, padahal belum ada promote yang berjalan. Biasanya itu bukan sambungan dbpanel; bisa juga agent kandidat dari promote lama yang macet. Putuskan sambungan itu (KILL %s; sebagai root MySQL di server ini), lalu tekan Promote lagi. Bila sambungan itu terus muncul lagi, lihat README "Memperbaiki baris merah"`
	text5b3dP416cHead = `tanda kunci promote di MySQL server ini tidak bisa ditulis (kunci backup MySQL sedang dipegang); kunci backup dipegang sambungan id `
	text5b3dP416cTail = `. Perbaiki sebabnya, lalu tekan Promote lagi`
)

// masterLeaseCount is the lease locks (dbp-sewa-*) held on n's MySQL.
func masterLeaseCount(t *testing.T, n *e2eNode) int {
	t.Helper()
	var c int
	if err := n.db.QueryRow("SELECT COUNT(*) FROM performance_schema.metadata_locks WHERE OBJECT_TYPE = 'USER LEVEL LOCK' AND OBJECT_NAME LIKE 'dbp-sewa-%'").Scan(&c); err != nil {
		t.Fatal(err)
	}
	return c
}

// masterMarkerRows is the dbp- privilege rows on n's MySQL.
func masterMarkerRows(t *testing.T, n *e2eNode) int {
	t.Helper()
	var c int
	if err := n.db.QueryRow("SELECT COUNT(*) FROM mysql.db WHERE Db LIKE 'dbp-%'").Scan(&c); err != nil {
		t.Fatal(err)
	}
	return c
}

// wantMasterUntouched fails unless the refused lock left the master as it
// was: writable, no lock file, no lease, the marker rows as before.
func wantMasterUntouched(t *testing.T, m *e2eNode, markers int, nobodyOK bool) {
	t.Helper()
	for _, v := range []string{"super_read_only", "read_only"} {
		if got := globalVar(t, m.db, v); got != "OFF" {
			t.Errorf("%s on the master = %s, want OFF", v, got)
		}
	}
	if _, err := os.Lstat(filepath.Join(m.agent.dir, mysql.LockFile)); err == nil {
		t.Error("a lock file stands on the master")
	}
	if n := masterLeaseCount(t, m); n != 0 {
		t.Errorf("%d lease locks held on the master, want none", n)
	}
	n := masterMarkerRows(t, m)
	if nobodyOK && n == markers+1 {
		// The marker put back to dbp-nobody by the undo of the lock.
		var name string
		if err := m.db.QueryRow("SELECT Db FROM mysql.db WHERE Db LIKE 'dbp-%'").Scan(&name); err != nil || name != "dbp-nobody" {
			t.Errorf("the one marker row = %q, %v; want dbp-nobody", name, err)
		}
	} else if n != markers {
		t.Errorf("marker rows on the master = %d, want %d (unchanged)", n, markers)
	}
	execSQL(t, m.db, "INSERT INTO a.t VALUES (4, 'masih-bisa-ditulis')")
}

// processAccount is user@host (no port) of connection id on n's MySQL, as
// the agent names a holder.
func processAccount(t *testing.T, n *e2eNode, id uint64) string {
	t.Helper()
	var user, host string
	if err := n.db.QueryRow("SELECT USER, HOST FROM information_schema.PROCESSLIST WHERE ID = ?", id).Scan(&user, &host); err != nil {
		t.Fatal(err)
	}
	if i := strings.LastIndexByte(host, ':'); i > 0 {
		if _, err := strconv.Atoi(host[i+1:]); err == nil {
			host = host[:i]
		}
	}
	return user + "@" + host
}

// TestE2ELockRefusedWhileClaimHeld (spec 6.3, 6.7, m9): a session holds the
// claim name on the master before the promote (an application login stands
// in for the replication account's: the agent reads the name, not the
// account): the planned promote is refused with P416a, the master is
// writable, has no lock file and no lease; once the session is killed, as
// the text says, the promote finishes.
func TestE2ELockRefusedWhileClaimHeld(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	p, m, ra, rb := e.p, e.master, e.ra, e.rb
	e.waitReplicasSeen(t)
	markers := masterMarkerRows(t, m)

	holder, err := untaggedDB(t, m).Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { holder.Close() })
	var got, id uint64
	if err := holder.QueryRowContext(context.Background(), "SELECT GET_LOCK('dbpanel_promote_claim', 0), CONNECTION_ID()").Scan(&got, &id); err != nil || got != 1 {
		t.Fatalf("GET_LOCK = %d, %v", got, err)
	}

	jid, _ := e.startPromote(t, ra, proto.PromotePlanned, nil)
	job := waitJob(t, p, jid, e2ePromoteTimeout, nil)
	if job.Status != store.JobFailed {
		t.Fatalf("promote job ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, p, jid))
	}
	ids := strconv.FormatUint(id, 10)
	want := text5b3dP416Head + text5b3dP416aHead + ids + " (" + processAccount(t, m, id) + ")" + strings.Replace(text5b3dP416aTail, "%s", ids, 1)
	if log := jobLogText(t, p, jid); !strings.Contains(log, want) {
		t.Fatalf("the job log has no P416a for session %s:\n%s\nwant it to hold\n%s", ids, log, want)
	}
	wantMasterUntouched(t, m, markers, false)

	// The exit P416a names: KILL the session, then Promote again.
	execSQL(t, m.db, "KILL "+ids)
	waitForWithin(t, 30*time.Second, "the claim holder to go", func() bool {
		var n int
		return m.db.QueryRow("SELECT COUNT(*) FROM information_schema.PROCESSLIST WHERE ID = ?", id).Scan(&n) == nil && n == 0
	})
	jid, _ = e.startPromote(t, ra, proto.PromotePlanned, nil)
	job = waitJob(t, p, jid, e2ePromoteTimeout, nil)
	if job.Status != store.JobSucceeded {
		t.Fatalf("promote job after the KILL ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, p, jid))
	}
	e.wantPromoted(t, ra, m, rb, 3)
	e.wantQuarantined(t, m)
}

// TestE2ELockFailureReleasesLease (spec 6.3, m6): the lock file cannot be
// written after the lease was taken and the marker written (a failure the
// test makes by the lock file's write seam): the master has no lock file,
// the marker is back to dbp-nobody, the lease is free, and the master is
// writable.
func TestE2ELockFailureReleasesLease(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	p, m, ra := e.p, e.master, e.ra
	e.waitReplicasSeen(t)
	markers := masterMarkerRows(t, m)

	var failed atomic.Int32
	restore := mysql.SetLockFileHooks(func(openedAt, openDone bool) error {
		if !openedAt && !openDone {
			failed.Add(1)
			return errors.New("berkas kunci tidak bisa ditulis (disuntik test)")
		}
		return nil
	}, nil)
	jid, _ := e.startPromote(t, ra, proto.PromotePlanned, nil)
	job := waitJob(t, p, jid, e2ePromoteTimeout, nil)
	restore()
	if job.Status != store.JobFailed {
		t.Fatalf("promote job ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, p, jid))
	}
	if failed.Load() == 0 {
		t.Fatalf("the lock file was never written:\n%s", jobLogText(t, p, jid))
	}
	wantMasterUntouched(t, m, markers, true)
}

// takeBackupLock is LOCK INSTANCE FOR BACKUP held on a session of its own
// on n's MySQL, with the session's id.
func takeBackupLock(t *testing.T, n *e2eNode) (*sql.Conn, uint64) {
	t.Helper()
	holder, err := untaggedDB(t, n).Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { holder.Close() })
	var id uint64
	if err := holder.QueryRowContext(context.Background(), "SELECT CONNECTION_ID()").Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.ExecContext(context.Background(), "LOCK INSTANCE FOR BACKUP"); err != nil {
		t.Fatal(err)
	}
	return holder, id
}

// TestE2EPromoteRefusedDuringCandidateBackupLock: a backup holds the
// candidate: the planned promote stops with P728 before the master is locked
// (writable, no lock file, no lease, no new marker).
func TestE2EPromoteRefusedDuringCandidateBackupLock(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	p, m, ra := e.p, e.master, e.ra
	e.waitReplicasSeen(t)
	markers := masterMarkerRows(t, m)
	_, id := takeBackupLock(t, ra)

	jid, _ := e.startPromote(t, ra, proto.PromotePlanned, nil)
	job := waitJob(t, p, jid, e2ePromoteTimeout, nil)
	if job.Status != store.JobFailed {
		t.Fatalf("promote job ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, p, jid))
	}
	want := "(sambungan id " + strconv.FormatUint(id, 10) + ", " + processAccount(t, ra, id) + "). Promote dibatalkan; " +
		"pemeriksaan ini tidak mengunci master dan tidak menyentuh replikasi."
	if !strings.HasPrefix(job.Error, "Ada backup yang memegang kunci backup MySQL di ") || !strings.Contains(job.Error, want) {
		t.Fatalf("job error = %q\nwant P728 holding %q", job.Error, want)
	}
	if log := jobLogText(t, p, jid); strings.Contains(log, "Master dikunci pukul") {
		t.Errorf("the master was locked:\n%s", log)
	}
	wantMasterUntouched(t, m, markers, false)
}

// TestE2EPromoteCandidateBackupLockAfterMasterLock: a backup starts on the
// candidate after the panel's check, once the master is locked: the
// candidate's agent refuses before its claim, and the panel's cancel path
// opens the master again.
func TestE2EPromoteCandidateBackupLockAfterMasterLock(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	p, m, ra := e.p, e.master, e.ra
	e.waitReplicasSeen(t)
	markers := masterMarkerRows(t, m)
	holder, err := untaggedDB(t, ra).Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { holder.Close() })
	// Taken by the candidate's agent as mysql.promote reaches it: after the
	// panel's check and the lock, before the agent's own check. (The gate
	// stands in for the strict one, which this test does not use.)
	var once sync.Once
	var taken atomic.Bool
	var lockErr error
	ra.agent.stop(t)
	ra.agent.commands = func(reg *commands.Registry) {
		reg.SetGate(func(ctx context.Context, cmd string) error {
			if cmd == "mysql.promote" {
				once.Do(func() {
					_, lockErr = holder.ExecContext(ctx, "LOCK INSTANCE FOR BACKUP")
					taken.Store(true)
				})
			}
			return nil
		})
	}
	ra.agent.start(t)
	e.waitReplicasSeen(t)

	jid, _ := e.startPromote(t, ra, proto.PromotePlanned, nil)
	job := waitJob(t, p, jid, e2ePromoteTimeout, nil)
	if !taken.Load() || lockErr != nil {
		t.Fatalf("take the backup lock: taken %v, %v", taken.Load(), lockErr)
	}
	log := jobLogText(t, p, jid)
	if job.Status != store.JobFailed || !strings.Contains(job.Error, "Promote ditolak sebelum tulis dibuka. Tunggu backup itu selesai") {
		t.Fatalf("promote job ended %s: %s\n%s", job.Status, job.Error, log)
	}
	if !strings.Contains(log, "Master dikunci pukul") || !strings.Contains(log, "Kunci master dibuka") {
		t.Errorf("want the master locked and then opened again:\n%s", log)
	}
	wantMasterUntouched(t, m, markers, true)
}

// TestE2EPromoteRefusedDuringBackupLock (spec 6.7, 6.10 S4, section 13): a
// session holds the MySQL backup lock before the promote (as a backup tool
// does): the planned promote is refused with P416c naming the holder's
// session, before anything is written: the master is writable, has no lock
// file, no lease and no new marker, and no marker lands after the backup
// lock is released.
func TestE2EPromoteRefusedDuringBackupLock(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	p, m, ra := e.p, e.master, e.ra
	e.waitReplicasSeen(t)
	markers := masterMarkerRows(t, m)

	holder, err := untaggedDB(t, m).Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { holder.Close() })
	var id uint64
	if err := holder.QueryRowContext(context.Background(), "SELECT CONNECTION_ID()").Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.ExecContext(context.Background(), "LOCK INSTANCE FOR BACKUP"); err != nil {
		t.Fatal(err)
	}

	jid, _ := e.startPromote(t, ra, proto.PromotePlanned, nil)
	job := waitJob(t, p, jid, e2ePromoteTimeout, nil)
	if job.Status != store.JobFailed {
		t.Fatalf("promote job ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, p, jid))
	}
	want := text5b3dP416Head + text5b3dP416cHead + strconv.FormatUint(id, 10) + " (" + processAccount(t, m, id) + ")" + text5b3dP416cTail
	log := jobLogText(t, p, jid)
	if !strings.Contains(log, want) {
		t.Fatalf("the job log has no P416c for session %d:\n%s\nwant it to hold\n%s", id, log, want)
	}
	if strings.Contains(want, " lama") {
		t.Error("P416c holds the word lama")
	}
	wantMasterUntouched(t, m, markers, false)

	// Released: nothing that was queued lands afterwards.
	if _, err := holder.ExecContext(context.Background(), "UNLOCK INSTANCE"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second)
	if n := masterMarkerRows(t, m); n != markers {
		t.Errorf("marker rows after the backup lock went = %d, want %d: a marker landed", n, markers)
	}
	if got := globalVar(t, m.db, "super_read_only"); got != "OFF" {
		t.Errorf("super_read_only after the backup lock went = %s, want OFF", got)
	}
	if n := masterLeaseCount(t, m); n != 0 {
		t.Errorf("%d lease locks held after the backup lock went", n)
	}
}
