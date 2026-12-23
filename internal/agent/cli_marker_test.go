package agent

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The promote lock marker steps of root's lock-master and unlock-master
// (plan 5b-3c C8). Texts are written out in full here, character for
// character, so a change to the code's text fails the test.
const (
	wantP316 = "Perhatian: tanda kunci promote di MySQL server ini tidak bisa dikosongkan (%s); server ini tetap bisa ditulis. Tanda itu diganti saat server ini dikunci lagi."
	wantP317 = "Perhatian: tanda kunci promote di MySQL server ini tidak bisa dikosongkan (%s); kunci ini tetap dipasang. Selama kunci ini berdiri, server yang terakhir disebut tanda itu mungkin masih bisa membuka tulis sebagai master baru. Buka kunci ini dengan sudo dbpanel agent unlock-master bila tidak lagi diperlukan; bila tanda itu saat itu masih tidak bisa diganti, perintah itu belum membuka server ini dan menawarkan jalan terakhir \"buka paksa\" dengan syaratnya."
	wantP345 = "Perhatian: tanda kunci promote di MySQL server ini tidak bisa dikosongkan (%s); kunci ini tetap dipasang. Selama kunci ini berdiri, server yang terakhir disebut tanda itu mungkin masih bisa membuka tulis sebagai master baru."
)

const (
	rigLockMarker = "dbp-99999999888877776666555555555555-0123456789abcdef-6553f100"
	// rigOddGrant is a grant on a dbp- schema the marker step cannot revoke:
	// the marker step fails on it before and after any lift.
	rigOddGrant = "GRANT SELECT ON `dbp-zz`.`t` TO "
)

type markerRigOpts struct {
	noAccount bool   // no dbpanel_repl account at all
	marker    string // dbp- schema granted to the account ("" none)
	oddGrant  bool   // a table grant on a dbp- schema (not revocable)
	flagsOn   bool   // read_only and super_read_only ON before the command
	role      string // pinned role ("" none)
}

type markerRig struct {
	inst *testmysql.Instance
	db   *sql.DB
	dir  string
	lift string
	p    *mysql.Pins
}

func newMarkerRig(t *testing.T, o markerRigOpts) *markerRig {
	t.Helper()
	inst := testmysql.Start(t, testmysql.Options{})
	db, err := sql.Open("mysql", inst.DSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if !o.noAccount {
		if err := mysql.CreateReplUser(context.Background(), inst.Host(), proto.ReplUserParams{User: "dbpanel_repl", Password: "repl-secret-1"}); err != nil {
			t.Fatal(err)
		}
		if o.marker != "" {
			rigExec(t, db, "GRANT SELECT ON `"+o.marker+"`.* TO "+rigAccount(t, db))
		}
		if o.oddGrant {
			rigExec(t, db, "CREATE DATABASE `dbp-zz`", "CREATE TABLE `dbp-zz`.`t` (a INT)", rigOddGrant+rigAccount(t, db))
		}
	}
	if o.flagsOn {
		for _, q := range []string{"SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON"} {
			if _, err := db.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
	}
	dir := t.TempDir()
	p, err := mysql.LoadPins(dir)
	if err != nil {
		t.Fatal(err)
	}
	if o.role != "" {
		if err := p.SetRole(o.role); err != nil {
			t.Fatal(err)
		}
	}
	lift := filepath.Join(t.TempDir(), "agent", "lift.lock")
	setVar(t, &cliLiftLock, lift)
	setVar(t, &cliMySQLHost, func(string) (mysql.Host, error) { return inst.Host(), nil })
	return &markerRig{inst: inst, db: db, dir: dir, lift: lift, p: p}
}

// rigAccount is the quoted dbpanel_repl account of the rig's server.
func rigAccount(t *testing.T, db *sql.DB) string {
	t.Helper()
	var host string
	if err := db.QueryRow("SELECT Host FROM mysql.user WHERE User = 'dbpanel_repl'").Scan(&host); err != nil {
		t.Fatal(err)
	}
	return "'dbpanel_repl'@'" + host + "'"
}

// rigExec runs q outside the binary log, as the marker is written.
func rigExec(t *testing.T, db *sql.DB, qs ...string) {
	t.Helper()
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, q := range append([]string{"SET SESSION sql_log_bin = 0"}, qs...) {
		if _, err := conn.ExecContext(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

func (r *markerRig) flags(t *testing.T) (ro, sro bool) {
	t.Helper()
	if err := r.db.QueryRow("SELECT @@global.read_only, @@global.super_read_only").Scan(&ro, &sro); err != nil {
		t.Fatal(err)
	}
	return ro, sro
}

func (r *markerRig) wantFlags(t *testing.T, ro, sro bool) {
	t.Helper()
	if gro, gsro := r.flags(t); gro != ro || gsro != sro {
		t.Errorf("read_only=%v super_read_only=%v; want %v, %v", gro, gsro, ro, sro)
	}
}

func (r *markerRig) wantMarker(t *testing.T, want string) {
	t.Helper()
	if got := markerOf(t, r.db); got != want {
		t.Errorf("marker = %q; want %q", got, want)
	}
}

func (r *markerRig) liftFile() error {
	_, err := os.Stat(r.lift)
	return err
}

// candidateLock is a promote lock of a planned promotion with its marker.
func (r *markerRig) candidateLock(t *testing.T) mysql.PromoteLock {
	t.Helper()
	l := mysql.PromoteLock{Candidate: "10.0.0.2:3306", Addr: "10.0.0.2", Deadline: time.Now().Add(time.Hour).UTC().Truncate(time.Second)}
	if err := r.p.WriteLock(l); err != nil {
		t.Fatal(err)
	}
	return l
}

// between is the text of s between a and the next b ("" when either is absent).
func between(s, a, b string) string {
	_, rest, ok := strings.Cut(s, a)
	if !ok {
		return ""
	}
	got, _, _ := strings.Cut(rest, b)
	return got
}

func runMain(args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := Main(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func runRoot(input string, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := RunCLI(args, strings.NewReader(input), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// TestLockMasterWritesNobodyInFlock: lock-master leaves the promote lock
// marker at dbp-nobody, under the lock file's flock: a lock marker it finds
// (a copy, or one a hand edit left) is replaced before the lock is taken. On
// a master that is read-only already, the replacement lifts super_read_only
// through the lift gate for that write only; read_only is ON all the time, so
// no application account can write, and both flags are ON again after.
func TestLockMasterWritesNobodyInFlock(t *testing.T) {
	t.Run("writable server: no lift", func(t *testing.T) {
		r := newMarkerRig(t, markerRigOpts{marker: rigLockMarker, role: "master"})
		code, out, errOut := runMain("lock-master", "--dir", r.dir)
		if code != 0 || !strings.Contains(out, "master dikunci") || strings.Contains(errOut, "tanda kunci promote") {
			t.Fatalf("lock-master = %d, %q, %q", code, out, errOut)
		}
		r.wantMarker(t, "dbp-nobody")
		r.wantFlags(t, true, true)
		if err := r.liftFile(); !os.IsNotExist(err) {
			t.Errorf("lift lock file touched (%v) by a server that needed no lift", err)
		}
		if l, ok, err := r.p.ReadLock(); err != nil || !ok || l.Candidate != mysql.CLILockCandidate {
			t.Errorf("lock = %+v, %v, %v; want the lock-master lock", l, ok, err)
		}
	})
	t.Run("already read-only: lift for the write only, read_only ON throughout", func(t *testing.T) {
		r := newMarkerRig(t, markerRigOpts{marker: rigLockMarker, role: "master", flagsOn: true})
		watch, err := sql.Open("mysql", r.inst.DSN())
		if err != nil {
			t.Fatal(err)
		}
		defer watch.Close()
		stop, done := make(chan struct{}), make(chan struct{})
		var sawWritable, polls int
		go func() {
			defer close(done)
			for {
				select {
				case <-stop:
					return
				default:
				}
				var ro bool
				if err := watch.QueryRow("SELECT @@global.read_only").Scan(&ro); err == nil {
					polls++
					if !ro {
						sawWritable++
					}
				}
				time.Sleep(time.Millisecond)
			}
		}()
		code, out, errOut := runMain("lock-master", "--dir", r.dir)
		close(stop)
		<-done
		if code != 0 || strings.Contains(errOut, "tanda kunci promote") {
			t.Fatalf("lock-master = %d, %q, %q", code, out, errOut)
		}
		if sawWritable != 0 {
			t.Errorf("read_only read OFF %d times in %d polls during the lift", sawWritable, polls)
		}
		r.wantMarker(t, "dbp-nobody")
		r.wantFlags(t, true, true)
		if err := r.liftFile(); err != nil {
			t.Errorf("lift lock file: %v; the write of a read-only master must go through the lift gate", err)
		}
	})
	t.Run("waits for the flock of the lock file", func(t *testing.T) {
		r := newMarkerRig(t, markerRigOpts{marker: rigLockMarker, role: "master"})
		f, err := os.OpenFile(filepath.Join(r.dir, mysql.LockFlockFile), os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
			t.Fatal(err)
		}
		type result struct {
			code     int
			out, err string
		}
		res := make(chan result, 1)
		go func() {
			code, out, errOut := runMain("lock-master", "--dir", r.dir)
			res <- result{code, out, errOut}
		}()
		select {
		case got := <-res:
			t.Fatalf("lock-master ended while the flock was held elsewhere: %+v", got)
		case <-time.After(700 * time.Millisecond):
		}
		r.wantMarker(t, rigLockMarker)
		r.wantFlags(t, false, false)
		f.Close()
		select {
		case got := <-res:
			if got.code != 0 {
				t.Fatalf("lock-master after the flock went = %+v", got)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("lock-master did not end after the flock was released")
		}
		r.wantMarker(t, "dbp-nobody")
	})
	t.Run("no replication account: nothing to clear, no warning, no lift", func(t *testing.T) {
		r := newMarkerRig(t, markerRigOpts{noAccount: true, role: "master", flagsOn: true})
		code, out, errOut := runMain("lock-master", "--dir", r.dir)
		if code != 0 || !strings.Contains(out, "master dikunci") || errOut != "" {
			t.Fatalf("lock-master = %d, %q, %q; want 0 and no warning", code, out, errOut)
		}
		if err := r.liftFile(); !os.IsNotExist(err) {
			t.Errorf("lift lock file touched (%v) with no marker to write", err)
		}
		r.wantFlags(t, true, true)
	})
	t.Run("no account but privilege rows for a dbp- schema: removed, no warning", func(t *testing.T) {
		r := newMarkerRig(t, markerRigOpts{marker: rigLockMarker, role: "master"})
		rigExec(t, r.db, "DELETE FROM mysql.user WHERE User = 'dbpanel_repl'", "FLUSH PRIVILEGES")
		code, out, errOut := runMain("lock-master", "--dir", r.dir)
		if code != 0 || errOut != "" {
			t.Fatalf("lock-master = %d, %q, %q", code, out, errOut)
		}
		var n int
		if err := r.db.QueryRow("SELECT COUNT(*) FROM mysql.db WHERE User = 'dbpanel_repl' AND Db LIKE 'dbp-%'").Scan(&n); err != nil || n != 0 {
			t.Errorf("orphan privilege rows left = %d, %v", n, err)
		}
	})
}

// TestLockMasterLeavesCandidateLock: a candidate's lock that stands when
// lock-master reads under the flock keeps its marker, the flags and the lock
// (the refusal is the one that exists); a candidate's lock that appears
// between the flock hold and the lock-master lock keeps its marker too.
func TestLockMasterLeavesCandidateLock(t *testing.T) {
	t.Run("standing at the start", func(t *testing.T) {
		r := newMarkerRig(t, markerRigOpts{marker: rigLockMarker, role: "master"})
		want := r.candidateLock(t)
		code, out, errOut := runMain("lock-master", "--dir", r.dir)
		if code != 1 || !strings.Contains(errOut, "master sudah dikunci (kandidat 10.0.0.2:3306") {
			t.Fatalf("lock-master = %d, %q, %q; want 1 and the existing refusal", code, out, errOut)
		}
		r.wantMarker(t, rigLockMarker)
		r.wantFlags(t, false, false)
		if l, ok, err := r.p.ReadLock(); err != nil || !ok || l.Candidate != want.Candidate || !l.Deadline.Equal(want.Deadline) {
			t.Errorf("lock = %+v, %v, %v; want it kept", l, ok, err)
		}
	})
	t.Run("appearing before the flock read: refused, nothing locked", func(t *testing.T) {
		r := newMarkerRig(t, markerRigOpts{marker: rigLockMarker, role: "master"})
		// After the early read outside the flock, before the one inside it.
		setVar(t, &cliMySQLHost, func(string) (mysql.Host, error) {
			r.candidateLock(t)
			return r.inst.Host(), nil
		})
		code, out, errOut := runMain("lock-master", "--dir", r.dir)
		if code != 1 || !strings.Contains(errOut, "master sudah dikunci (kandidat 10.0.0.2:3306") {
			t.Fatalf("lock-master = %d, %q, %q; want 1 and the existing refusal", code, out, errOut)
		}
		r.wantMarker(t, rigLockMarker)
		r.wantFlags(t, false, false)
	})
	t.Run("appearing between the two holds", func(t *testing.T) {
		r := newMarkerRig(t, markerRigOpts{marker: "dbp-nobody", role: "master"})
		var want mysql.PromoteLock
		setVar(t, &lockMasterBetweenHolds, func() {
			// A planned promotion's lock, with its marker, as lockForPromote
			// writes them: marker, then lock file, under the flock.
			// The server is read-only by now: lockForPromote lifts for the write.
			rigExec(t, r.db, "SET GLOBAL super_read_only = OFF", "GRANT SELECT ON `"+rigLockMarker+"`.* TO "+rigAccount(t, r.db),
				"REVOKE ALL PRIVILEGES ON `dbp-nobody`.* FROM "+rigAccount(t, r.db), "SET GLOBAL super_read_only = ON")
			want = r.candidateLock(t)
		})
		code, out, errOut := runMain("lock-master", "--dir", r.dir)
		if code != 1 || !strings.Contains(errOut, "sementara itu master dikunci untuk promosi (kandidat 10.0.0.2:3306") {
			t.Fatalf("lock-master = %d, %q, %q; want 1 and the existing message", code, out, errOut)
		}
		if strings.Contains(errOut, "tanda kunci promote") {
			t.Errorf("a marker warning for a lock that was not taken: %q", errOut)
		}
		r.wantMarker(t, rigLockMarker)
		if l, ok, err := r.p.ReadLock(); err != nil || !ok || l.Candidate != want.Candidate {
			t.Errorf("lock = %+v, %v, %v; want the candidate's lock kept", l, ok, err)
		}
	})
}

// TestLockMasterMarkerErrorP317: a marker that cannot be written is said
// once the lock stands (P317, or P354 where unlock-master only removes the
// lock file: a replica or quarantined pin); the lock is taken anyway, and
// the marker is left as it was. A marker error with no lock taken says
// nothing about the marker.
func TestLockMasterMarkerErrorP317(t *testing.T) {
	for _, tc := range []struct {
		role string
		want string
	}{
		{"master", wantP317}, {"unassigned", wantP317}, {"replica", wantP354}, {"quarantined", wantP354},
	} {
		t.Run(tc.role, func(t *testing.T) {
			r := newMarkerRig(t, markerRigOpts{marker: rigLockMarker, oddGrant: true, role: tc.role, flagsOn: true})
			code, out, errOut := runMain("lock-master", "--dir", r.dir)
			if code != 0 || !strings.Contains(out, "dikunci (super_read_only") {
				t.Fatalf("lock-master = %d, %q, %q; want 0: the lock is taken", code, out, errOut)
			}
			cause := between(errOut, "tidak bisa dikosongkan (", "); kunci ini")
			if want := fmt.Sprintf(tc.want, cause) + "\n"; errOut != want {
				t.Errorf("stderr = %q; want %q", errOut, want)
			}
			if !strings.Contains(cause, "tidak bisa dicabut otomatis") {
				t.Errorf("cause %q does not name why the marker was not replaced", cause)
			}
			if l, ok, err := r.p.ReadLock(); err != nil || !ok || l.Candidate != mysql.CLILockCandidate {
				t.Errorf("lock = %+v, %v, %v; want the lock-master lock", l, ok, err)
			}
			r.wantFlags(t, true, true)
			// The text names unlock-master only where it opens or removes
			// this lock.
			opens := strings.Contains(errOut, "sudo dbpanel agent unlock-master")
			if tc.role == "master" || tc.role == "unassigned" {
				// R258: unlock-master replaces this marker before it opens,
				// and the marker cannot be replaced here (the grant is not
				// revocable by the agent), so nothing opens (P413) until
				// root types the last resort, "buka paksa" (P417). The text
				// still names an exit that works as typed: the command, and
				// the last resort it offers.
				if !opens {
					t.Fatalf("stderr %q does not name unlock-master", errOut)
				}
				code, uout, uerr := runRoot("\n", "unlock-master", "--dir", r.dir)
				if code != 1 || !strings.Contains(uerr, "jadi server ini tidak dibuka") || !strings.Contains(uout, "JALAN TERAKHIR: buka paksa.") {
					t.Fatalf("unlock-master = %d, %q, %q; want 1, P413 and P417", code, uout, uerr)
				}
				r.wantFlags(t, true, true)
				if _, ok, err := r.p.ReadLock(); err != nil || !ok {
					t.Errorf("lock after the refusal: %v, %v; want it kept", ok, err)
				}
				code, uout, uerr = runRoot("buka paksa\n", "unlock-master", "--dir", r.dir)
				if code != 0 {
					t.Errorf("text names unlock-master, but unlock-master with the last resort = %d, %q, %q", code, uout, uerr)
				}
				return
			}
			code, _, uerr := runRoot("ya\n", "unlock-master", "--dir", r.dir)
			if opens != (code == 0) {
				t.Errorf("text names unlock-master = %v, but unlock-master = %d, %q", opens, code, uerr)
			}
		})
	}
	t.Run("orphan privilege rows that cannot be cleared are not taken for none", func(t *testing.T) {
		r := newMarkerRig(t, markerRigOpts{marker: rigLockMarker, role: "master"})
		rigExec(t, r.db, "DELETE FROM mysql.user WHERE User = 'dbpanel_repl'", "FLUSH PRIVILEGES")
		for _, q := range []string{"SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON"} {
			if _, err := r.db.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
		// The lift they need cannot be had: its lock file is in a directory
		// that is a file.
		blocker := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(blocker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		setVar(t, &cliLiftLock, filepath.Join(blocker, "lift.lock"))
		code, out, errOut := runMain("lock-master", "--dir", r.dir)
		if code != 0 || !strings.Contains(errOut, "tanda kunci promote di MySQL server ini tidak bisa dikosongkan") {
			t.Errorf("lock-master = %d, %q, %q; want 0 and P317", code, out, errOut)
		}
	})
	t.Run("no lock taken: no warning", func(t *testing.T) {
		r := newMarkerRig(t, markerRigOpts{marker: rigLockMarker, oddGrant: true, role: "master"})
		setVar(t, &lockMasterBetweenHolds, func() { r.candidateLock(t) })
		code, _, errOut := runMain("lock-master", "--dir", r.dir)
		if code != 1 || strings.Contains(errOut, "tanda kunci promote") {
			t.Errorf("lock-master = %d, %q; want 1 and no marker warning", code, errOut)
		}
	})
}

// TestUnlockMasterWritesNobodyP316: unlock-master on a master opens writes,
// removes the lock, and only then replaces the promote lock marker with
// dbp-nobody (so a lock it removed never leaves its marker for the candidate).
// A marker that cannot be replaced is P316 after the done message; the result
// is the same as without it.
func TestUnlockMasterWritesNobodyP316(t *testing.T) {
	t.Run("candidate lock and its marker", func(t *testing.T) {
		r := newMarkerRig(t, markerRigOpts{marker: rigLockMarker, role: "master", flagsOn: true})
		r.candidateLock(t)
		code, out, errOut := runRoot("", "unlock-master", "--ya", "--dir", r.dir)
		if code != 0 || out != unlockC7+"\n" || strings.Contains(errOut, "tanda kunci promote") {
			t.Fatalf("unlock-master = %d, %q, %q", code, out, errOut)
		}
		r.wantMarker(t, "dbp-nobody")
		r.wantFlags(t, false, false)
		if _, ok, err := r.p.ReadLock(); ok || err != nil {
			t.Errorf("lock after unlock-master: %v, %v", ok, err)
		}
	})
	t.Run("lock-master lock and a copied marker", func(t *testing.T) {
		r := newMarkerRig(t, markerRigOpts{marker: rigLockMarker, role: "master"})
		if err := r.p.WriteLock(mysql.PromoteLock{Candidate: mysql.CLILockCandidate, Deadline: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		if code, _, errOut := runRoot("", "unlock-master", "--dir", r.dir); code != 0 {
			t.Fatalf("unlock-master = %d, %q", code, errOut)
		}
		r.wantMarker(t, "dbp-nobody")
	})
	t.Run("marker that cannot be replaced: nothing opens, only the typed last resort does", func(t *testing.T) {
		// Before spec 6.4 (5b-3d) this was P316 after the done message; now the
		// marker is replaced first, and when it cannot be, nothing opens (P413).
		r := newMarkerRig(t, markerRigOpts{marker: rigLockMarker, oddGrant: true, role: "master", flagsOn: true})
		r.candidateLock(t)
		code, out, errOut := runRoot("", "unlock-master", "--ya", "--dir", r.dir)
		if code != 1 || strings.Contains(out, unlockC7) || !strings.Contains(errOut, "tidak bisa dicabut otomatis") || !strings.Contains(errOut, "jadi server ini tidak dibuka") {
			t.Fatalf("unlock-master --ya = %d, %q, %q; want 1 and P413", code, out, errOut)
		}
		r.wantFlags(t, true, true)
		if _, ok, err := r.p.ReadLock(); !ok || err != nil {
			t.Errorf("lock after the refusal: %v, %v; want it kept", ok, err)
		}
		// Without --ya, root is asked, shown P413 and P417, and types it.
		code, out, errOut = runRoot("ya\nbuka paksa\n", "unlock-master", "--dir", r.dir)
		if code != 0 || !strings.HasSuffix(out, unlockC7+"\n") || !strings.Contains(out, "JALAN TERAKHIR: buka paksa.") {
			t.Fatalf("unlock-master, buka paksa = %d, %q, %q; want 0 and C7 last", code, out, errOut)
		}
		r.wantFlags(t, false, false)
		if _, ok, err := r.p.ReadLock(); ok || err != nil {
			t.Errorf("lock after the last resort: %v, %v; want it removed", ok, err)
		}
	})
	t.Run("no replication account: no warning", func(t *testing.T) {
		r := newMarkerRig(t, markerRigOpts{noAccount: true, role: "master", flagsOn: true})
		code, out, errOut := runRoot("", "unlock-master", "--dir", r.dir)
		if code != 0 || out != unlockC7+"\n" || errOut != "" {
			t.Errorf("unlock-master = %d, %q, %q", code, out, errOut)
		}
		r.wantFlags(t, false, false)
	})
	t.Run("a failed unlock says nothing of the marker", func(t *testing.T) {
		r := newMarkerRig(t, markerRigOpts{marker: rigLockMarker, role: "master", flagsOn: true})
		r.candidateLock(t)
		// The guard locked the server again between the open and the removal.
		setVar(t, &unlockAfterOpen, func() {
			if _, err := r.db.Exec("SET GLOBAL read_only = ON"); err != nil {
				t.Error(err)
			}
		})
		code, out, errOut := runRoot("", "unlock-master", "--ya", "--dir", r.dir)
		if code != 1 || out != "" || strings.Contains(errOut, "tanda kunci promote") {
			t.Errorf("unlock-master = %d, %q, %q; want 1, no done message and no P316", code, out, errOut)
		}
	})
}

// TestLockMasterClearsMarkerOfGoneCandidateLock (I1): a candidate's lock that
// appeared and was removed again between lock-master's two holds (the agent
// removes a lock file and writes dbp-nobody in two holds) leaves its marker
// with no lock file. The lock-master lock is written in a hold that reads the
// marker and replaces it, so no candidate marker stands under that lock; one
// that cannot be replaced is P317; one that is dbp-nobody costs no lift.
func TestLockMasterClearsMarkerOfGoneCandidateLock(t *testing.T) {
	grantCandidate := func(t *testing.T, r *markerRig, extra ...string) func() {
		return func() {
			// The server is read-only by now: the agent lifts for the write.
			qs := append([]string{"SET GLOBAL super_read_only = OFF", "GRANT SELECT ON `" + rigLockMarker + "`.* TO " + rigAccount(t, r.db),
				"REVOKE ALL PRIVILEGES ON `dbp-nobody`.* FROM " + rigAccount(t, r.db)}, extra...)
			rigExec(t, r.db, append(qs, "SET GLOBAL super_read_only = ON")...)
		}
	}
	t.Run("candidate marker, no lock file: replaced under the lock's hold", func(t *testing.T) {
		r := newMarkerRig(t, markerRigOpts{marker: "dbp-nobody", role: "master"})
		setVar(t, &lockMasterBetweenHolds, grantCandidate(t, r))
		code, out, errOut := runMain("lock-master", "--dir", r.dir)
		if code != 0 || !strings.Contains(out, "master dikunci") || errOut != "" {
			t.Fatalf("lock-master = %d, %q, %q", code, out, errOut)
		}
		r.wantMarker(t, "dbp-nobody")
		r.wantFlags(t, true, true)
		if l, ok, err := r.p.ReadLock(); err != nil || !ok || l.Candidate != mysql.CLILockCandidate {
			t.Errorf("lock = %+v, %v, %v; want the lock-master lock", l, ok, err)
		}
		if err := r.liftFile(); err != nil {
			t.Errorf("lift lock file: %v; the write on a locked server goes through the lift gate", err)
		}
	})
	t.Run("already dbp-nobody: no write, no lift", func(t *testing.T) {
		r := newMarkerRig(t, markerRigOpts{marker: "dbp-nobody", role: "master"})
		code, _, errOut := runMain("lock-master", "--dir", r.dir)
		if code != 0 || errOut != "" {
			t.Fatalf("lock-master = %d, %q", code, errOut)
		}
		r.wantMarker(t, "dbp-nobody")
		if err := r.liftFile(); !os.IsNotExist(err) {
			t.Errorf("lift lock file touched (%v) with a marker that needed no write", err)
		}
	})
	t.Run("cannot be replaced: P317, lock still written", func(t *testing.T) {
		r := newMarkerRig(t, markerRigOpts{marker: "dbp-nobody", role: "master"})
		setVar(t, &lockMasterBetweenHolds, grantCandidate(t, r,
			"CREATE DATABASE `dbp-zz`", "CREATE TABLE `dbp-zz`.`t` (a INT)", rigOddGrant+rigAccount(t, r.db)))
		code, out, errOut := runMain("lock-master", "--dir", r.dir)
		if code != 0 || !strings.Contains(out, "master dikunci") {
			t.Fatalf("lock-master = %d, %q, %q", code, out, errOut)
		}
		cause := between(errOut, "tidak bisa dikosongkan (", "); kunci ini")
		if errOut != fmt.Sprintf(wantP317, cause)+"\n" || !strings.Contains(cause, "tidak bisa dicabut otomatis") {
			t.Errorf("stderr = %q", errOut)
		}
		if l, ok, err := r.p.ReadLock(); err != nil || !ok || l.Candidate != mysql.CLILockCandidate {
			t.Errorf("lock = %+v, %v, %v; want the lock-master lock", l, ok, err)
		}
	})
}

// TestUnlockMasterOnUnassignedCLILockWritesNobody (M3): an unassigned server
// holding a lock-master lock gets the same marker step, order and P316 as a
// master.
func TestUnlockMasterOnUnassignedCLILockWritesNobody(t *testing.T) {
	cliLock := func(t *testing.T, r *markerRig) {
		t.Helper()
		if err := r.p.WriteLock(mysql.PromoteLock{Candidate: mysql.CLILockCandidate, Deadline: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("marker replaced", func(t *testing.T) {
		r := newMarkerRig(t, markerRigOpts{marker: rigLockMarker, role: "unassigned", flagsOn: true})
		cliLock(t, r)
		code, out, errOut := runRoot("", "unlock-master", "--dir", r.dir)
		if code != 0 || out != unlockC7+"\n" || errOut != "" {
			t.Fatalf("unlock-master = %d, %q, %q", code, out, errOut)
		}
		r.wantMarker(t, "dbp-nobody")
		r.wantFlags(t, false, false)
	})
	t.Run("marker that cannot be replaced: nothing opens, only the typed last resort does", func(t *testing.T) {
		// R258: before, this opened and said P316 afterwards; the -u marker is
		// now replaced first, and when it cannot be, nothing opens (P413).
		r := newMarkerRig(t, markerRigOpts{marker: rigLockMarker, oddGrant: true, role: "unassigned", flagsOn: true})
		cliLock(t, r)
		code, out, errOut := runRoot("\n", "unlock-master", "--dir", r.dir)
		if code != 1 || strings.Contains(out, unlockC7) || !strings.Contains(errOut, "jadi server ini tidak dibuka") || !strings.Contains(out, "JALAN TERAKHIR: buka paksa.") {
			t.Fatalf("unlock-master = %d, %q, %q; want 1, P413 and P417", code, out, errOut)
		}
		r.wantFlags(t, true, true)
		code, out, errOut = runRoot("buka paksa\n", "unlock-master", "--dir", r.dir)
		if code != 0 || !strings.HasSuffix(out, unlockC7+"\n") {
			t.Fatalf("unlock-master, buka paksa = %d, %q, %q", code, out, errOut)
		}
		r.wantFlags(t, false, false)
	})
}

// TestUnlockMasterSlowMarkerStepKeepsResult (M4): a marker step that runs to
// its own deadline, past what is left of the command's context, does not
// change the result: the done message, then P316, exit 0.
func TestUnlockMasterSlowMarkerStepKeepsResult(t *testing.T) {
	r := newMarkerRig(t, markerRigOpts{marker: rigLockMarker, role: "master", flagsOn: true})
	setVar(t, &cliDBTimeout, 400*time.Millisecond)
	setVar(t, &unlockMarkerStep, func(ctx context.Context, _ *sql.DB, _ *mysql.Pins, _ string) error {
		time.Sleep(800 * time.Millisecond)
		return fmt.Errorf("terlalu lama (test)")
	})
	code, out, errOut := runRoot("", "unlock-master", "--dir", r.dir)
	if code != 0 || out != unlockC7+"\n" || errOut != fmt.Sprintf(wantP316, "terlalu lama (test)")+"\n" {
		t.Errorf("unlock-master = %d, %q, %q; want 0, C7 and P316", code, out, errOut)
	}
	r.wantFlags(t, false, false)
}

// TestUnlockMasterUnassignedKeepsOldResult (N1): on an unassigned server held
// by a lock-master lock the result of unlock-master is what it was before the
// marker step: the flags are not read after the removal, so neither P104 nor
// "terkunci lagi" (both say to run unlock-master again, which refuses once
// the lock file is gone) can end it; a marker failure is P316 after the done
// message with the same exit code.
func TestUnlockMasterUnassignedKeepsOldResult(t *testing.T) {
	setup := func(t *testing.T) *markerRig {
		r := newMarkerRig(t, markerRigOpts{marker: rigLockMarker, role: "unassigned", flagsOn: true})
		if err := r.p.WriteLock(mysql.PromoteLock{Candidate: mysql.CLILockCandidate, Deadline: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		return r
	}
	t.Run("flags unreadable after the removal", func(t *testing.T) {
		r := setup(t)
		setVar(t, &unlockMarkerStep, func(_ context.Context, db *sql.DB, _ *mysql.Pins, _ string) error { db.Close(); return nil })
		code, out, errOut := runRoot("", "unlock-master", "--dir", r.dir)
		if code != 0 || out != unlockC7+"\n" || errOut != "" {
			t.Errorf("unlock-master = %d, %q, %q; want 0 and C7 only", code, out, errOut)
		}
	})
	t.Run("locked again after the removal", func(t *testing.T) {
		r := setup(t)
		setVar(t, &unlockMarkerStep, func(_ context.Context, db *sql.DB, _ *mysql.Pins, _ string) error {
			_, err := db.Exec("SET GLOBAL read_only = ON")
			return err
		})
		code, out, errOut := runRoot("", "unlock-master", "--dir", r.dir)
		if code != 0 || out != unlockC7+"\n" || errOut != "" {
			t.Errorf("unlock-master = %d, %q, %q; want 0 and C7 only", code, out, errOut)
		}
	})
	t.Run("marker failure: done message, then P316", func(t *testing.T) {
		r := setup(t)
		setVar(t, &unlockMarkerStep, func(context.Context, *sql.DB, *mysql.Pins, string) error { return fmt.Errorf("gagal (test)") })
		code, out, errOut := runRoot("", "unlock-master", "--dir", r.dir)
		if code != 0 || out != unlockC7+"\n" || errOut != fmt.Sprintf(wantP316, "gagal (test)")+"\n" {
			t.Errorf("unlock-master = %d, %q, %q", code, out, errOut)
		}
	})
}
