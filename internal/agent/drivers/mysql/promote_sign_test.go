package mysql_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// signRig is a promote rig whose planned promote is ready to run: the
// master is locked.
func signRig(t *testing.T) *promoteRig {
	t.Helper()
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	return r
}

// holdSign takes sign on inst from a session of the test's own and
// returns the session's id.
func holdSign(t *testing.T, db *sql.DB, sign string) uint64 {
	t.Helper()
	c, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	var got int
	if err := c.QueryRowContext(context.Background(), "SELECT GET_LOCK('"+sign+"', 0)").Scan(&got); err != nil || got != 1 {
		t.Fatalf("GET_LOCK(%s) = %d, %v", sign, got, err)
	}
	return measID(t, context.Background(), c)
}

// statementsBefore are the general-log statements of the candidate that
// are exactly text (or start with prefix), in the order they ran.
func exactStatements(t *testing.T, db *sql.DB, text string) int {
	t.Helper()
	n := 0
	for _, st := range loggedStatements(t, db) {
		if st.Text == text {
			n++
		}
	}
	return n
}

func indexOfStatement(sts []loggedStatement, match func(string) bool) int {
	for i, s := range sts {
		if match(s.Text) {
			return i
		}
	}
	return -1
}

// TestCandidateTakesSignBeforeReadingMaster: GET_LOCK (candidate) comes
// before the old master is read for the last time, and that read comes
// before the marker, STOP REPLICA and the opening statement.
func TestCandidateTakesSignBeforeReadingMaster(t *testing.T) {
	r := signRig(t)
	enableGeneralLog(t, r.rdb)
	var mu sync.Mutex
	var seen []string
	t.Cleanup(mysql.SetReadPeerSign(func(ctx context.Context, c proto.PeerCred, d time.Duration, sign string) mysql.PeerState {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, sign)
		if holder := signHolderOf(t, r.rdb, mysql.SignPromoteOpen); holder == 0 {
			t.Error("the old master was read for the last time before the candidate held its sign")
		}
		if got := pinFile(t, r.dir, mysql.PromotingFile); got != "" {
			t.Errorf("the marker was written before the old master was read: %s", got)
		}
		sts := loggedStatements(t, r.rdb)
		if indexOfStatement(sts, func(s string) bool { return strings.Contains(s, "GET_LOCK('"+mysql.SignPromoteOpen+"'") }) < 0 {
			t.Error("no GET_LOCK on the candidate before the old master was read")
		}
		for _, s := range sts {
			if s.Text == "STOP REPLICA" || strings.HasPrefix(s.Text, "SET PERSIST") {
				t.Errorf("the candidate ran %q before the old master was read under its sign", s.Text)
			}
		}
		st := mysql.ReadPeer(ctx, c, d)
		return st
	}))
	res := promoteResult(t, r.run(r.params(proto.PromotePlanned)))
	r.wantPromoted(res, proto.PromotePlanned)
	if len(seen) != 1 || seen[0] != mysql.SignPromoteUnlock {
		t.Errorf("last reads of the old master asked for signs %q; want one, %s", seen, mysql.SignPromoteUnlock)
	}
	sts := loggedStatements(t, r.rdb)
	lock := indexOfStatement(sts, func(s string) bool { return strings.Contains(s, "GET_LOCK('"+mysql.SignPromoteOpen+"'") })
	stop := indexOfStatement(sts, func(s string) bool { return s == "STOP REPLICA" })
	open := indexOfStatement(sts, func(s string) bool { return s == "SET PERSIST read_only = OFF" })
	if !(lock >= 0 && stop > lock && open > stop) {
		t.Errorf("order on the candidate: GET_LOCK at %d, STOP REPLICA at %d, opening statement at %d; want that order", lock, stop, open)
	}
}

// TestOpeningStatementsOnlyOnSignConn: both write-opening statements run
// on the session that holds the sign (and the marker names), also the
// second after the first's outcome was settled; no session but the
// holders ever runs one.
func TestOpeningStatementsOnlyOnSignConn(t *testing.T) {
	for _, settle := range []bool{false, true} {
		name := "plain"
		if settle {
			name = "after settleOpen"
		}
		t.Run(name, func(t *testing.T) {
			shortSettle(t)
			r := signRig(t)
			enableGeneralLog(t, r.rdb)
			type use struct {
				stmt           string
				conn, holder   uint64
				markerConn     uint64
				markerReadable bool
			}
			var mu sync.Mutex
			var uses []use
			t.Cleanup(mysql.SetOpenExec(func(ctx context.Context, c *sql.Conn, q string) error {
				u := use{stmt: q, conn: measID(t, ctx, c), holder: signHolderOf(t, r.rdb, mysql.SignPromoteOpen)}
				if m, ok, err := r.d.Pins().ReadPromoting(); err == nil && ok {
					u.markerConn, u.markerReadable = m.ConnID, true
				}
				mu.Lock()
				uses = append(uses, u)
				first := len(uses) == 1
				mu.Unlock()
				_, err := c.ExecContext(ctx, q)
				if settle && first && err == nil {
					return errors.New("connection lost after the statement was applied")
				}
				return err
			}))
			res := promoteResult(t, r.run(r.params(proto.PromotePlanned)))
			r.wantPromoted(res, proto.PromotePlanned)
			if len(uses) != 2 {
				t.Fatalf("%d opening statements sent, want 2: %+v", len(uses), uses)
			}
			ids := map[uint64]bool{}
			for _, u := range uses {
				ids[u.conn] = true
				if u.holder == 0 || u.holder != u.conn {
					t.Errorf("%s sent on connection %d while the sign was held by %d", u.stmt, u.conn, u.holder)
				}
				if !u.markerReadable || u.markerConn != u.conn {
					t.Errorf("%s sent on connection %d; the marker named %d (readable %v)", u.stmt, u.conn, u.markerConn, u.markerReadable)
				}
			}
			if settle && uses[0].conn == uses[1].conn {
				t.Errorf("after settleOpen both statements ran on connection %d; the second must take the sign on a new session", uses[0].conn)
			}
			if !settle && uses[0].conn != uses[1].conn {
				t.Errorf("the two statements ran on connections %d and %d, want one", uses[0].conn, uses[1].conn)
			}
			for _, st := range loggedStatements(t, r.rdb) {
				if strings.HasPrefix(st.Text, "SET PERSIST") && strings.Contains(st.Text, "read_only = OFF") && !ids[st.Thread] {
					t.Errorf("%q ran on connection %d, which never held the sign", st.Text, st.Thread)
				}
			}
			if got := signHolderOf(t, r.rdb, mysql.SignPromoteOpen); got != 0 {
				t.Errorf("sign still held by %d after the promote", got)
			}
		})
	}
}

// TestOpenSignHeldAbortsWithP130: another session holds the candidate's
// sign. A planned promote cancels with P130 and restores nothing (re-review
// N1: the holder may be the hold command); a run that opens as the master in fact changes nothing.
func TestOpenSignHeldAbortsWithP130(t *testing.T) {
	t.Run("openWrites", func(t *testing.T) {
		r := signRig(t)
		t.Cleanup(mysql.SetOpenExec(func(context.Context, *sql.Conn, string) error {
			t.Error("an opening statement was sent with the sign held by another session")
			return nil
		}))
		id := holdSign(t, r.rdb, mysql.SignPromoteOpen)
		d := r.run(r.params(proto.PromotePlanned))
		r.wantFailedNoRestore(d, fmt.Sprintf(mysql.TextSignOpenHeld, fmt.Sprint(id)))
		if got := pinFile(t, r.dir, mysql.PromotingFile); got != "" {
			t.Errorf("marker left: %s", got)
		}
		// Re-review N1: the sign's holder may be the hold command, so the
		// run restores nothing and does not say it started replication.
		if r.ev.logged("replikasi dijalankan kembali") || !r.ev.logged("Promote ini sempat menghentikan penerimaan relay log (thread IO) dan sudah menjalankannya kembali") {
			t.Errorf("job log: %q; want the P298 line and no claim that replication was started", r.ev.logs)
		}
		if got := signHolderOf(t, r.rdb, mysql.SignPromoteOpen); got != id {
			t.Errorf("sign holder %d, want the other session %d untouched", got, id)
		}
	})
	t.Run("openOwnWrites", func(t *testing.T) {
		r, _ := ownTxRig(t, mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true})
		t.Cleanup(mysql.SetOpenExec(func(context.Context, *sql.Conn, string) error {
			t.Error("an opening statement was sent with the sign held by another session")
			return nil
		}))
		id := holdSign(t, r.rdb, mysql.SignPromoteOpen)
		flags, marker, repl := readFlags(t, r.replica), pinFile(t, r.dir, mysql.PromotingFile), replState(t, r.rdb)
		d := r.runExpired()
		if d.OK || !strings.Contains(d.Error, fmt.Sprintf(mysql.TextSignOpenHeld, fmt.Sprint(id))) {
			t.Fatalf("promote = ok %v, %q; want P130 for holder %d", d.OK, d.Error, id)
		}
		if got := readFlags(t, r.replica); got != flags {
			t.Errorf("flags %s, before %s", got, flags)
		}
		if got := pinFile(t, r.dir, mysql.PromotingFile); got != marker {
			t.Errorf("marker %q, before %q", got, marker)
		}
		time.Sleep(time.Second)
		if got := replState(t, r.rdb); got != repl {
			t.Errorf("replication %s, before %s: nothing may be changed", got, repl)
		}
	})
}

// TestUnlockSignSeenAbortsWithP131: the old master's unlock sign is held
// when the candidate reads it last: P131 word for word, the sign asked
// for is the unlock sign, no opening statement; a planned promote then
// starts replication again, and a run as the master in fact changes
// nothing.
func TestUnlockSignSeenAbortsWithP131(t *testing.T) {
	noOpen := func(t *testing.T) {
		t.Cleanup(mysql.SetOpenExec(func(context.Context, *sql.Conn, string) error {
			t.Error("an opening statement was sent with the old master's unlock sign held")
			return nil
		}))
	}
	t.Run("openWrites", func(t *testing.T) {
		r := signRig(t)
		noOpen(t)
		const holder = 77
		t.Cleanup(mysql.SetReadPeerSign(func(ctx context.Context, c proto.PeerCred, d time.Duration, sign string) mysql.PeerState {
			if sign != mysql.SignPromoteUnlock {
				t.Errorf("the old master was asked about sign %q", sign)
			}
			st := mysql.ReadPeer(ctx, c, d)
			st.SignHeld, st.SignHolder = true, holder
			return st
		}))
		want := fmt.Sprintf(`tanda "sedang membuka kunci" di MySQL master lama %s sedang dipegang (sambungan id 77): `+
			"agent master sedang membuka kuncinya sendiri, atau sambungan lain memakai nama itu; tulis tidak dibuka di server ini", r.source)
		r.wantFailed(r.run(r.params(proto.PromotePlanned)), want)
		if got := fmt.Sprintf(mysql.TextUnlockSignSeen, r.source, "77"); got != want {
			t.Errorf("TextUnlockSignSeen gives\n%q\nwant\n%q", got, want)
		}
		if got := pinFile(t, r.dir, mysql.PromotingFile); got != "" {
			t.Errorf("marker left: %s", got)
		}
		if !r.ev.logged("promote dibatalkan; replikasi dijalankan kembali") {
			t.Errorf("job log does not say replication was started again: %q", r.ev.logs)
		}
		if got := signHolderOf(t, r.rdb, mysql.SignPromoteOpen); got != 0 {
			t.Errorf("the candidate's sign is still held by %d after the cancel", got)
		}
	})
	t.Run("holder unreadable", func(t *testing.T) {
		// AG2-8: a holder id of 0 (only a hostile peer sends one) is
		// written as P311 writes it, not as "id 0".
		r := signRig(t)
		noOpen(t)
		t.Cleanup(mysql.SetReadPeerSign(func(ctx context.Context, c proto.PeerCred, d time.Duration, sign string) mysql.PeerState {
			st := mysql.ReadPeer(ctx, c, d)
			st.SignHeld, st.SignHolder = true, 0
			return st
		}))
		want := fmt.Sprintf(`tanda "sedang membuka kunci" di MySQL master lama %s sedang dipegang (sambungan id tidak diketahui): `+
			"agent master sedang membuka kuncinya sendiri, atau sambungan lain memakai nama itu; tulis tidak dibuka di server ini", r.source)
		r.wantFailed(r.run(r.params(proto.PromotePlanned)), want)
	})
	t.Run("openOwnWrites", func(t *testing.T) {
		r, _ := ownTxRig(t, mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true})
		noOpen(t)
		var reread int
		t.Cleanup(mysql.SetReadPeerSign(func(ctx context.Context, c proto.PeerCred, d time.Duration, sign string) mysql.PeerState {
			reread++
			st := mysql.ReadPeer(ctx, c, d)
			st.SignHeld, st.SignHolder = true, 91
			return st
		}))
		flags, marker, repl := readFlags(t, r.replica), pinFile(t, r.dir, mysql.PromotingFile), replState(t, r.rdb)
		d := r.runExpired()
		if d.OK || !strings.Contains(d.Error, fmt.Sprintf(mysql.TextUnlockSignSeen, r.source, "91")) {
			t.Fatalf("promote = ok %v, %q; want P131", d.OK, d.Error)
		}
		if reread != 1 {
			t.Errorf("old master read %d times with its sign, want 1", reread)
		}
		if got := readFlags(t, r.replica); got != flags {
			t.Errorf("flags %s, before %s", got, flags)
		}
		if got := pinFile(t, r.dir, mysql.PromotingFile); got != marker {
			t.Errorf("marker %q, before %q", got, marker)
		}
		time.Sleep(time.Second)
		if got := replState(t, r.rdb); got != repl {
			t.Errorf("replication %s, before %s", got, repl)
		}
	})
}

// TestOpenOwnWritesRereadsOldMaster: the master in fact reads the old
// master once more under its sign, and opens only when that read still
// says every write is refused.
func TestOpenOwnWritesRereadsOldMaster(t *testing.T) {
	locked := mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true}
	for _, tc := range []struct {
		name  string
		again func(mdb *sql.DB) mysql.PeerState
		parts []string
	}{
		{"writable again", func(*sql.DB) mysql.PeerState { return mysql.PeerState{Reachable: true} },
			[]string{"tulisan yang berbeda", "tidak ada yang diubah", "administrator MySQL"}},
		{"apps-locked only", func(*sql.DB) mysql.PeerState { return mysql.PeerState{Reachable: true, ReadOnly: true} },
			[]string{"tulisan yang berbeda", "tidak ada yang diubah", "administrator MySQL"}},
		{"unreadable", func(*sql.DB) mysql.PeerState { return mysql.PeerState{Err: "connection refused"} },
			[]string{"tidak bisa dibaca", "promote terencana butuh master yang menjawab"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := ownTxRig(t, locked)
			t.Cleanup(mysql.SetOpenExec(func(context.Context, *sql.Conn, string) error {
				t.Error("an opening statement was sent although the old master no longer reads locked")
				return nil
			}))
			var signReads int
			t.Cleanup(mysql.SetReadPeerSign(func(_ context.Context, _ proto.PeerCred, _ time.Duration, sign string) mysql.PeerState {
				signReads++
				st := tc.again(r.mdb)
				if st.Reachable {
					st.GTIDExecuted = gtidExecuted(t, r.mdb)
				}
				return st
			}))
			flags, marker, repl := readFlags(t, r.replica), pinFile(t, r.dir, mysql.PromotingFile), replState(t, r.rdb)
			d := r.runExpired()
			if d.OK {
				t.Fatal("promote succeeded; want it not opened")
			}
			for _, part := range tc.parts {
				if !strings.Contains(d.Error, part) {
					t.Errorf("refusal %q does not hold %q", d.Error, part)
				}
			}
			if signReads != 1 {
				t.Errorf("old master read %d times under its sign, want 1", signReads)
			}
			if got := readFlags(t, r.replica); got != flags {
				t.Errorf("flags %s, before %s", got, flags)
			}
			if got := pinFile(t, r.dir, mysql.PromotingFile); got != marker {
				t.Errorf("marker %q, before %q", got, marker)
			}
			time.Sleep(time.Second)
			if got := replState(t, r.rdb); got != repl {
				t.Errorf("replication %s, before %s", got, repl)
			}
		})
	}
}

// TestEmergencyReadsNoMasterSign: an emergency promote never reads a sign
// of the old master (it cannot be reached); it probes as before.
func TestEmergencyReadsNoMasterSign(t *testing.T) {
	r := newPromoteRig(t)
	t.Cleanup(mysql.SetProbeSpacing(50 * time.Millisecond))
	r.masterDown()
	t.Cleanup(mysql.SetReadPeerSign(func(context.Context, proto.PeerCred, time.Duration, string) mysql.PeerState {
		t.Error("an emergency promote read the old master's sign")
		return mysql.PeerState{}
	}))
	res := promoteResult(t, r.run(r.params(proto.PromoteEmergency)))
	r.wantPromoted(res, proto.PromoteEmergency)
}

// TestSignHolderDiesBeforeStatement: the sign's session is killed before
// the first opening statement: the statement fails as unknown, the
// outcome is settled, the candidate is still read-only, the promote is
// cancelled and nothing was ever sent by another session.
func TestSignHolderDiesBeforeStatement(t *testing.T) {
	shortSettle(t)
	r := signRig(t)
	enableGeneralLog(t, r.rdb)
	var sent int
	t.Cleanup(mysql.SetOpenExec(func(ctx context.Context, c *sql.Conn, q string) error {
		sent++
		id := measID(t, ctx, c)
		execAll(t, r.rdb, fmt.Sprintf("KILL %d", id))
		for i := 0; i < 200 && inProcessList(t, r.rdb, id); i++ {
			time.Sleep(20 * time.Millisecond)
		}
		_, err := c.ExecContext(ctx, q)
		return err
	}))
	d := r.run(r.params(proto.PromotePlanned))
	r.wantFailed(d, "server ini tetap baca-saja (read-only)")
	if sent != 1 {
		t.Errorf("%d opening statements were attempted, want 1", sent)
	}
	for _, st := range loggedStatements(t, r.rdb) {
		if strings.HasPrefix(st.Text, "SET PERSIST") && strings.Contains(st.Text, "read_only = OFF") {
			t.Errorf("%q reached mysqld on connection %d after its sign session died", st.Text, st.Thread)
		}
	}
	if got := pinFile(t, r.dir, mysql.PromotingFile); got != "" {
		t.Errorf("marker left: %s", got)
	}
}

// TestOldMasterAgentBehavesAsToday: an old master (0.2.0) never holds the
// unlock sign: its read says free, and the promote goes as before.
func TestOldMasterAgentBehavesAsToday(t *testing.T) {
	r := signRig(t)
	var reads int
	t.Cleanup(mysql.SetReadPeerSign(func(ctx context.Context, c proto.PeerCred, d time.Duration, sign string) mysql.PeerState {
		reads++
		st := mysql.ReadPeer(ctx, c, d)
		if st.SignHeld || st.SignHolder != 0 {
			t.Errorf("a master that never holds a sign reads as %+v", st)
		}
		return st
	}))
	res := promoteResult(t, r.run(r.params(proto.PromotePlanned)))
	r.wantPromoted(res, proto.PromotePlanned)
	if reads != 1 {
		t.Errorf("old master read %d times under its sign, want 1", reads)
	}
}

// TestCandidateSignRealMysqld: two real instances and the real
// ReadPeerSign. A session of the test holding the unlock sign on the
// master cancels a planned promote with P131 and replication runs again;
// one holding the open sign on the candidate gives P130; a holder killed
// before its opening statement leaves the candidate closed; a holder
// whose statement is stalled inside mysqld keeps the sign until the
// statement is done. Every one is finished by running promote again.
func TestCandidateSignRealMysqld(t *testing.T) {
	t.Run("unlock sign held on the master", func(t *testing.T) {
		r := signRig(t)
		id := holdSign(t, r.mdb, mysql.SignPromoteUnlock)
		r.wantFailed(r.run(r.params(proto.PromotePlanned)), fmt.Sprintf(mysql.TextUnlockSignSeen, r.source, strconv.FormatUint(uint64(id), 10)))
		if got := signHolderOf(t, r.rdb, mysql.SignPromoteOpen); got != 0 {
			t.Errorf("candidate sign held by %d after the cancel", got)
		}
		if got := pinFile(t, r.dir, mysql.PromotingFile); got != "" {
			t.Errorf("marker left: %s", got)
		}
		if !r.ev.logged("promote dibatalkan; replikasi dijalankan kembali") {
			t.Errorf("job log does not say replication was started again: %q", r.ev.logs)
		}
		waitReplState(t, r.rdb, "receiver ON, applier ON")
		// "Ulangi" once the master's sign is gone.
		execAll(t, r.mdb, "DO 1")
		releaseAllSigns(t, r.mdb)
		res := promoteResult(t, r.run(r.params(proto.PromotePlanned)))
		r.wantPromoted(res, proto.PromotePlanned)
	})
	t.Run("open sign held on the candidate", func(t *testing.T) {
		r := signRig(t)
		id := holdSign(t, r.rdb, mysql.SignPromoteOpen)
		r.wantFailedNoRestore(r.run(r.params(proto.PromotePlanned)), fmt.Sprintf(mysql.TextSignOpenHeld, fmt.Sprint(id)))
		releaseAllSigns(t, r.rdb)
		res := promoteResult(t, r.run(r.params(proto.PromotePlanned)))
		r.wantPromoted(res, proto.PromotePlanned)
	})
	t.Run("holder killed before the statement", func(t *testing.T) {
		shortSettle(t)
		r := signRig(t)
		restore := mysql.SetOpenExec(func(ctx context.Context, c *sql.Conn, q string) error {
			id := measID(t, ctx, c)
			execAll(t, r.rdb, fmt.Sprintf("KILL %d", id))
			for i := 0; i < 200 && inProcessList(t, r.rdb, id); i++ {
				time.Sleep(20 * time.Millisecond)
			}
			_, err := c.ExecContext(ctx, q)
			return err
		})
		d := r.run(r.params(proto.PromotePlanned))
		restore()
		r.wantFailed(d, "tetap baca-saja")
		// The failed run spent its lock's key with its record: the old
		// master is locked again, under a new key.
		r.restoreMarker()
		r.nonce, r.restoreMarker = mysql.SetDefaultMarker(r.replicaServerID)
		t.Cleanup(r.restoreMarker)
		res := promoteResult(t, r.run(r.params(proto.PromotePlanned)))
		r.wantPromoted(res, proto.PromotePlanned)
	})
	t.Run("statement stalled inside mysqld", func(t *testing.T) {
		shortSettle(t)
		r := signRig(t)
		pid := mysqldPid(t, r.replica.PIDFile)
		first := true
		t.Cleanup(mysql.SetOpenExec(func(ctx context.Context, c *sql.Conn, q string) error {
			if !first {
				_, err := c.ExecContext(ctx, q)
				return err
			}
			first = false
			stopProcess(t, pid)
			// The statement is queued in the stopped mysqld; the client
			// gives up, and mysqld goes on a moment later.
			go func() {
				time.Sleep(1500 * time.Millisecond)
				syscall.Kill(pid, syscall.SIGCONT)
			}()
			cctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
			defer cancel()
			_, err := c.ExecContext(cctx, q)
			if err == nil {
				t.Error("a statement was answered by a stopped mysqld")
			}
			return err
		}))
		t.Cleanup(func() { syscall.Kill(pid, syscall.SIGCONT) })
		res := promoteResult(t, r.run(r.params(proto.PromotePlanned)))
		r.wantPromoted(res, proto.PromotePlanned)
		if got := signHolderOf(t, r.rdb, mysql.SignPromoteOpen); got != 0 {
			t.Errorf("sign still held by %d after the promote", got)
		}
	})
}

// releaseAllSigns ends the test sessions that hold a sign on db.
func releaseAllSigns(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, sign := range []string{mysql.SignPromoteOpen, mysql.SignPromoteUnlock} {
		if id := signHolderOf(t, db, sign); id != 0 {
			execAll(t, db, fmt.Sprintf("KILL %d", id))
		}
	}
	for i := 0; i < 100; i++ {
		if signHolderOf(t, db, mysql.SignPromoteOpen) == 0 && signHolderOf(t, db, mysql.SignPromoteUnlock) == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("a sign is still held after its session was killed")
}

// TestSignRefusedAfterWritesOpenedSaysSo (P245, R149): on the two paths
// that only run once writes are open, a sign held by another session is
// not P130 ("tulis tidak dibuka", restart advice): the job error says the
// next opening statement was not sent, and keeps its tail.
func TestSignRefusedAfterWritesOpenedSaysSo(t *testing.T) {
	wantErr := func(id uint64) string {
		return "SET PERSIST super_read_only = OFF: " +
			fmt.Sprintf(mysql.TextSignOpenHeldAfterOpen, fmt.Sprint(id)) + ". " + mysql.TextSignOpenHeldRestart +
			"; tulis sudah terbuka, jalankan promote lagi untuk melanjutkan"
	}
	notP130 := func(t *testing.T, msg string) {
		t.Helper()
		for _, bad := range []string{"tulis tidak dibuka", "Bila ini berulang"} {
			if strings.Contains(msg, bad) {
				t.Errorf("job error %q contains %q", msg, bad)
			}
		}
	}
	t.Run("finishWriteOpening", func(t *testing.T) {
		r := newPromoteRig(t)
		at := time.Now().UTC().Truncate(time.Second)
		if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromotePlanned, OldSource: r.source, At: at, Nonce: r.nonce}); err != nil {
			t.Fatal(err)
		}
		// The earlier run: STOP REPLICA, then the first statement only
		// (read_only OFF running, super_read_only OFF not stored).
		execAll(t, r.rdb, "STOP REPLICA", "SET PERSIST read_only = OFF")
		if sro, ro := readOnly(t, r.rdb); sro || ro {
			t.Fatalf("before the rerun: super_read_only=%v read_only=%v, want both off", sro, ro)
		}
		id := holdSign(t, r.rdb, mysql.SignPromoteOpen)
		d := r.run(r.params(proto.PromotePlanned))
		if d.OK || d.Error != wantErr(id) {
			t.Fatalf("promote = ok %v\n%q\nwant\n%q", d.OK, d.Error, wantErr(id))
		}
		notP130(t, d.Error)
	})
	t.Run("replacement session", func(t *testing.T) {
		shortSettle(t)
		r := signRig(t)
		var id uint64
		first := true
		t.Cleanup(mysql.SetOpenExec(func(ctx context.Context, c *sql.Conn, q string) error {
			_, err := c.ExecContext(ctx, q)
			if first && err == nil {
				first = false
				return errors.New("connection lost after the statement was applied")
			}
			return err
		}))
		// The first session is closed before settling starts: another
		// session takes the sign then.
		var once sync.Once
		t.Cleanup(mysql.SetOpenSettleHook(func() error {
			once.Do(func() { id = holdSign(t, r.rdb, mysql.SignPromoteOpen) })
			return nil
		}))
		d := r.run(r.params(proto.PromotePlanned))
		if id == 0 {
			t.Fatal("the settle hook never ran")
		}
		if d.OK || d.Error != wantErr(id) {
			t.Fatalf("promote = ok %v\n%q\nwant\n%q", d.OK, d.Error, wantErr(id))
		}
		notP130(t, d.Error)
		if sro, ro := readOnly(t, r.rdb); ro {
			t.Errorf("candidate read_only=%v super_read_only=%v; the first statement was applied", ro, sro)
		}
	})
}

// TestOpenOwnWritesTakesSignBeforeReadingMaster: the master in fact holds
// its sign when it reads the old master, and has not stopped replication,
// written its marker or sent a statement by then.
func TestOpenOwnWritesTakesSignBeforeReadingMaster(t *testing.T) {
	r, _ := ownTxRig(t, mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true})
	enableGeneralLog(t, r.rdb)
	marker := pinFile(t, r.dir, mysql.PromotingFile)
	var reads int
	t.Cleanup(mysql.SetReadPeerSign(func(_ context.Context, _ proto.PeerCred, _ time.Duration, sign string) mysql.PeerState {
		reads++
		if sign != mysql.SignPromoteUnlock {
			t.Errorf("old master asked about sign %q", sign)
		}
		if holder := signHolderOf(t, r.rdb, mysql.SignPromoteOpen); holder == 0 {
			t.Error("the old master was read before the candidate held its sign")
		}
		if got := pinFile(t, r.dir, mysql.PromotingFile); got != marker {
			t.Errorf("marker changed before the old master was read: %q", got)
		}
		for _, s := range loggedStatements(t, r.rdb) {
			if s.Text == "STOP REPLICA" || strings.HasPrefix(s.Text, "SET PERSIST") {
				t.Errorf("the candidate ran %q before the old master was read under its sign", s.Text)
			}
		}
		return mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true, GTIDExecuted: gtidExecuted(t, r.mdb)}
	}))
	if d := r.runExpired(); !d.OK {
		t.Fatalf("promote = %q", d.Error)
	}
	if reads != 1 {
		t.Errorf("old master read %d times under its sign, want 1", reads)
	}
}

// TestOpenSignHeldRestartMeasured (R149 item 2): a server whose write
// opening was left half done, while another session keeps the candidate's
// open sign. The rerun is refused with P245 where it needs the sign; once
// MySQL is restarted (which ends every session) the rerun finishes. The
// measurement is logged state by state: flags running and persisted
// before and after the restart, and what each rerun answered.
func TestOpenSignHeldRestartMeasured(t *testing.T) {
	read := func(r *promoteRig) string {
		sro, ro := readOnly(t, r.rdb)
		return fmt.Sprintf("running read_only=%v super_read_only=%v; persisted read_only=%q super_read_only=%q",
			ro, sro, persisted(t, r.rdb, "read_only"), persisted(t, r.rdb, "super_read_only"))
	}
	states := []struct {
		name       string
		setup      []string
		needsSign  bool // the rerun reaches the sign (P245 while it is held)
		afterStart string
	}{
		// What the code leaves when the first statement was applied and the
		// second was not: read_only stored OFF, super_read_only stored ON.
		{"first statement applied", []string{"STOP REPLICA", "SET PERSIST read_only = OFF"}, true, ""},
		// Both flags running OFF with super_read_only not stored at all.
		{"super_read_only not stored", []string{"STOP REPLICA", "SET PERSIST read_only = OFF", "RESET PERSIST super_read_only"}, true, ""},
		// Both stored OFF: nothing is left to send.
		{"both stored off", []string{"STOP REPLICA", "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF"}, false, ""},
	}
	for _, st := range states {
		t.Run(st.name, func(t *testing.T) {
			r := newPromoteRig(t)
			at := time.Now().UTC().Truncate(time.Second)
			if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromotePlanned, OldSource: r.source, At: at, Nonce: r.nonce}); err != nil {
				t.Fatal(err)
			}
			execAll(t, r.rdb, st.setup...)
			t.Logf("state before the rerun: %s", read(r))
			id, release := holdSignUntil(t, r.rdb, mysql.SignPromoteOpen)
			d := r.run(r.params(proto.PromotePlanned))
			t.Logf("rerun with the sign held by id %d: ok=%v error=%q", id, d.OK, d.Error)
			t.Logf("state after that rerun: %s", read(r))
			if st.needsSign {
				if d.OK || !strings.Contains(d.Error, fmt.Sprintf(mysql.TextSignOpenHeldAfterOpen, fmt.Sprint(id))) {
					t.Fatalf("rerun with the sign held = ok %v %q, want P245", d.OK, d.Error)
				}
			} else if !d.OK {
				t.Fatalf("rerun with both flags stored OFF = %q, want it to finish without the sign", d.Error)
			}
			if d.OK {
				return
			}
			r.replica.Restart(t)
			release()
			t.Logf("state after the MySQL restart: %s", read(r))
			if h := signHolderOf(t, r.rdb, mysql.SignPromoteOpen); h != 0 {
				t.Fatalf("the sign is still held by %d after the restart", h)
			}
			d = r.run(r.params(proto.PromotePlanned))
			t.Logf("rerun after the restart: ok=%v error=%q", d.OK, d.Error)
			t.Logf("state after the finished promote: %s", read(r))
			if !d.OK {
				t.Fatalf("rerun after the restart did not finish: %q", d.Error)
			}
			if sro, ro := readOnly(t, r.rdb); ro || sro {
				t.Errorf("after the finished promote: super_read_only=%v read_only=%v, want both OFF", sro, ro)
			}
			if p, q := persisted(t, r.rdb, "read_only"), persisted(t, r.rdb, "super_read_only"); p != "OFF" || q != "OFF" {
				t.Errorf("persisted after the finished promote: read_only=%q super_read_only=%q, want OFF, OFF", p, q)
			}
		})
	}
}

// TestOpenSignHeldReplacementSessionRestartMeasured is the same
// measurement for the path where the first statement was applied but its
// answer was lost: the replacement session meets a sign held by another
// session (P245); after a MySQL restart the rerun finishes.
func TestOpenSignHeldReplacementSessionRestartMeasured(t *testing.T) {
	shortSettle(t)
	r := signRig(t)
	state := func() string {
		sro, ro := readOnly(t, r.rdb)
		return fmt.Sprintf("running read_only=%v super_read_only=%v; persisted read_only=%q super_read_only=%q",
			ro, sro, persisted(t, r.rdb, "read_only"), persisted(t, r.rdb, "super_read_only"))
	}
	var id uint64
	var release func()
	first := true
	restoreExec := mysql.SetOpenExec(func(ctx context.Context, c *sql.Conn, q string) error {
		_, err := c.ExecContext(ctx, q)
		if first && err == nil {
			first = false
			return errors.New("connection lost after the statement was applied")
		}
		return err
	})
	var once sync.Once
	t.Cleanup(mysql.SetOpenSettleHook(func() error {
		once.Do(func() { id, release = holdSignUntil(t, r.rdb, mysql.SignPromoteOpen) })
		return nil
	}))
	d := r.run(r.params(proto.PromotePlanned))
	restoreExec()
	t.Logf("run with the sign taken by id %d after the first statement: ok=%v error=%q", id, d.OK, d.Error)
	t.Logf("state after that run: %s", state())
	if d.OK || !strings.Contains(d.Error, fmt.Sprintf(mysql.TextSignOpenHeldAfterOpen, fmt.Sprint(id))) {
		t.Fatalf("run = ok %v %q, want P245", d.OK, d.Error)
	}
	d = r.run(r.params(proto.PromotePlanned))
	t.Logf("rerun with the sign still held: ok=%v error=%q", d.OK, d.Error)
	r.replica.Restart(t)
	release()
	t.Logf("state after the MySQL restart: %s", state())
	d = r.run(r.params(proto.PromotePlanned))
	t.Logf("rerun after the restart: ok=%v error=%q", d.OK, d.Error)
	t.Logf("state after the finished promote: %s", state())
	if !d.OK {
		t.Fatalf("rerun after the restart did not finish: %q", d.Error)
	}
	if sro, ro := readOnly(t, r.rdb); ro || sro {
		t.Errorf("after the finished promote: super_read_only=%v read_only=%v, want both OFF", sro, ro)
	}
}

// TestOpenSignHeldRestartMeasuredManagedBlock (R152 item 1) is
// TestOpenSignHeldRestartMeasured on a candidate that carries the managed
// option block production replicas have (read_only=ON and
// super_read_only=ON in the option file, as configure.go writes them): a
// restart reads the stored values over the file, and the measurement is
// whether the rerun after the restart finishes from every state the
// opening can be left in, with the sign held by a foreign session before.
func TestOpenSignHeldRestartMeasuredManagedBlock(t *testing.T) {
	managed := testmysql.Options{ExtraArgs: []string{"--read_only=ON", "--super_read_only=ON"}}
	states := []struct {
		name     string
		setup    []string
		wantHeld []string // the rerun with the sign held is refused with one of these; none: it finishes
	}{
		// Nothing of the opening is persisted yet: the sign is the first
		// thing the rerun needs (P130, nothing was changed). The old master
		// is locked, as the verified path wants it.
		{"nothing persisted yet", []string{"STOP REPLICA"}, []string{"P130"}},
		// read_only stored OFF, super_read_only still stored ON.
		{"first statement applied", []string{"STOP REPLICA", "SET PERSIST read_only = OFF"}, []string{"P245"}},
		// Both flags running OFF with super_read_only not stored at all.
		{"super_read_only not stored", []string{"STOP REPLICA", "SET PERSIST read_only = OFF", "RESET PERSIST super_read_only"}, []string{"P245"}},
		// Both stored OFF: nothing is left to send.
		{"both stored off", []string{"STOP REPLICA", "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF"}, nil},
	}
	for _, st := range states {
		t.Run(st.name, func(t *testing.T) {
			r := newPromoteRigOpts(t, managed)
			read := func() string {
				sro, ro := readOnly(t, r.rdb)
				return fmt.Sprintf("running read_only=%v super_read_only=%v; persisted read_only=%q super_read_only=%q",
					ro, sro, persisted(t, r.rdb, "read_only"), persisted(t, r.rdb, "super_read_only"))
			}
			at := time.Now().UTC().Truncate(time.Second)
			if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromotePlanned, OldSource: r.source, At: at, Nonce: r.nonce}); err != nil {
				t.Fatal(err)
			}
			execAll(t, r.rdb, st.setup...)
			if st.name == "nothing persisted yet" {
				execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
			}
			t.Logf("state before the rerun: %s", read())
			id, release := holdSignUntil(t, r.rdb, mysql.SignPromoteOpen)
			d := r.run(r.params(proto.PromotePlanned))
			t.Logf("rerun with the sign held by id %d: ok=%v error=%q", id, d.OK, d.Error)
			t.Logf("state after that rerun: %s", read())
			if st.wantHeld == nil {
				if !d.OK {
					t.Fatalf("rerun with both flags stored OFF = %q, want it to finish without the sign", d.Error)
				}
				return
			}
			held := false
			for _, p := range st.wantHeld {
				switch p {
				case "P245":
					held = held || (!d.OK && strings.Contains(d.Error, fmt.Sprintf(mysql.TextSignOpenHeldAfterOpen, fmt.Sprint(id))) &&
						strings.Contains(d.Error, mysql.TextSignOpenHeldRestart))
				case "P130":
					held = held || (!d.OK && strings.Contains(d.Error, fmt.Sprintf(mysql.TextSignOpenHeld, fmt.Sprint(id))))
				}
			}
			if !held {
				t.Fatalf("rerun with the sign held = ok %v %q, want %v", d.OK, d.Error, st.wantHeld)
			}
			r.replica.Restart(t)
			release()
			t.Logf("state after the MySQL restart: %s", read())
			if h := signHolderOf(t, r.rdb, mysql.SignPromoteOpen); h != 0 {
				t.Fatalf("the sign is still held by %d after the restart", h)
			}
			d = r.run(r.params(proto.PromotePlanned))
			t.Logf("rerun after the restart: ok=%v error=%q", d.OK, d.Error)
			t.Logf("state after the finished promote: %s", read())
			if !d.OK {
				t.Fatalf("STOP: rerun after the restart did not finish: %q", d.Error)
			}
			if sro, ro := readOnly(t, r.rdb); ro || sro {
				t.Errorf("after the finished promote: super_read_only=%v read_only=%v, want both OFF", sro, ro)
			}
		})
	}
}

// TestOpenSignHeldReceiverPutBack (follow-up F1): the promote's relay-log
// step stopped the receiver; with the open sign held by another session
// the run ends with P130 and, on a clean replica (no hold, no promote
// record, both flags ON), starts the receiver again and nothing else. With
// a hold on file it leaves replication alone.
func TestOpenSignHeldReceiverPutBack(t *testing.T) {
	t.Run("clean replica", func(t *testing.T) {
		r := signRig(t)
		id := holdSign(t, r.rdb, mysql.SignPromoteOpen)
		flags := readFlags(t, r.replica)
		d := r.run(r.params(proto.PromotePlanned))
		r.wantFailedNoRestore(d, fmt.Sprintf(mysql.TextSignOpenHeld, fmt.Sprint(id)))
		waitReplState(t, r.rdb, "receiver ON, applier ON")
		if got := readFlags(t, r.replica); got != flags {
			t.Errorf("flags %s, before %s", got, flags)
		}
		for _, f := range []string{mysql.PromotingFile, mysql.HoldFile} {
			if got := pinFile(t, r.dir, f); got != "" {
				t.Errorf("%s written: %s", f, got)
			}
		}
		want := "promote dibatalkan: " + d.Error + ". Promote ini sempat menghentikan penerimaan relay log (thread IO) dan sudah " +
			"menjalankannya kembali; kunci, catatan dan bendera tidak diubah"
		if !r.ev.loggedLine(want) {
			t.Errorf("job log %q; want the line %q", r.ev.logs, want)
		}
	})
	t.Run("held replica", func(t *testing.T) {
		r := signRig(t)
		if err := r.d.Pins().WriteHold(mysql.Hold{OldSource: r.source, At: time.Now(), Cause: mysql.HoldCauseCommand}); err != nil {
			t.Fatal(err)
		}
		id := holdSign(t, r.rdb, mysql.SignPromoteOpen)
		d := r.run(r.params(proto.PromotePlanned))
		r.wantFailedNoRestore(d, fmt.Sprintf(mysql.TextSignOpenHeld, fmt.Sprint(id)))
		time.Sleep(2 * time.Second)
		if got := replState(t, r.rdb); strings.Contains(got, "receiver ON") {
			t.Errorf("replication %s; want the receiver left stopped on a held server", got)
		}
		if got := pinFile(t, r.dir, mysql.HoldFile); got == "" {
			t.Error("the hold is gone")
		}
		if !r.ev.logged("Promote ini tidak menjalankan penerimaan relay log kembali") {
			t.Errorf("job log %q; want the held variant (P296)", r.ev.logs)
		}
	})
}
