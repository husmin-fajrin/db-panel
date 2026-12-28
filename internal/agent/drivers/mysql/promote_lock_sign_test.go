package mysql_test

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The master's side of the intent signs (design item 1): the guard and
// mysql.unlockPromote open the master's promote lock only while holding
// the unlock sign, after reading the candidate's open sign.

const (
	unlockStmtLock    = "SELECT GET_LOCK('dbpanel_promote_unlock', 0)"
	unlockStmtRelease = "DO RELEASE_LOCK('dbpanel_promote_unlock')"
	listedKey         = "10.9.9.7:3306"
)

// textOpenHeld is P132 spelled out for who, key, readAt and holder.
func textOpenHeld(who, key, readAt string, holder int) string {
	return fmt.Sprintf("%s %s (dibaca di %s) sedang membuka tulis, atau sambungan lain di MySQL-nya memegang tanda itu (id %d); kunci tidak dibuka",
		who, key, readAt, holder)
}

// replicaState is a candidate (or listed replica) that is a read-only
// replica of the rig's master.
func (r *lockRig) replicaState() mysql.PeerState {
	return mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: r.uuid + ":1-3"}
}

// signReads fakes every read of another server: the candidate (10.9.9.9)
// and the listed replica (10.9.9.7). plain is a read without a sign,
// withSign one that asks for sign; both are recorded in order with
// whether the master's unlock sign was held at that moment.
type signReads struct {
	t      *testing.T
	r      *lockRig
	mu     sync.Mutex
	seq    []string
	cands  int // reads of the candidate that asked for the open sign
	listed int
	// candHeld and listedHeld say, for the n-th read asking for a sign
	// (1-based), the holder to report (0: free).
	candHeld   func(n int) int
	listedHeld func(n int) int
	candState  mysql.PeerState
	listedSt   mysql.PeerState
}

func newSignReads(t *testing.T, r *lockRig) *signReads {
	s := &signReads{t: t, r: r, candState: r.replicaState(), listedSt: r.replicaState()}
	t.Cleanup(mysql.SetReadPeer(s.plain))
	t.Cleanup(mysql.SetReadPeerSign(s.withSign))
	return s
}

func (s *signReads) note(what string) {
	held := signHolderOf(s.t, s.r.db, mysql.SignPromoteUnlock) != 0
	s.seq = append(s.seq, fmt.Sprintf("%s unlockSignHeld=%v", what, held))
}

func (s *signReads) plain(_ context.Context, c proto.PeerCred, _ time.Duration) mysql.PeerState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.Host == "10.9.9.7" {
		s.note("listed")
		return s.listedSt
	}
	s.note("candidate")
	return s.candState
}

func (s *signReads) withSign(_ context.Context, c proto.PeerCred, _ time.Duration, sign string) mysql.PeerState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.Host == "10.9.9.7" {
		s.listed++
		s.note("listed sign=" + sign)
		st := s.listedSt
		if s.listedHeld != nil {
			if h := s.listedHeld(s.listed); h != 0 {
				st.SignHeld, st.SignHolder = true, uint64(h)
			}
		}
		return st
	}
	s.cands++
	s.note("candidate sign=" + sign)
	st := s.candState
	if s.candHeld != nil {
		if h := s.candHeld(s.cands); h != 0 {
			st.SignHeld, st.SignHolder = true, uint64(h)
		}
	}
	return st
}

func (s *signReads) reads() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.seq...)
}

// listedRig is a lock rig whose lock lists the replica listedKey.
func listedRig(t *testing.T) *lockRig {
	t.Helper()
	r := newLockRig(t, guardCandidateKey)
	if err := r.d.Pins().WriteLock(mysql.PromoteLock{Nonce: rigNonce, ClaimRule: 1, Candidate: guardCandidateKey, Deadline: r.deadline, Readable: []string{listedKey}}); err != nil {
		t.Fatal(err)
	}
	r.d.ArmGuard(guardCandidate)
	return r
}

func wantOpen(t *testing.T, r *lockRig, when string) {
	t.Helper()
	if sro, ro := readOnly(t, r.db); sro || ro {
		t.Errorf("%s: super_read_only=%v read_only=%v, want both OFF", when, sro, ro)
	}
	if got := pinFile(t, r.dir, mysql.LockFile); got != "" {
		t.Errorf("%s: lock file = %q, want none", when, got)
	}
}

// TestGuardTakesUnlockSignThenReadsCandidate: GET_LOCK on the master,
// then the candidate's sign and flags and the listed replicas, then both
// opening statements on the session that holds the sign, then the lock
// file goes, then the sign is released.
func TestGuardTakesUnlockSignThenReadsCandidate(t *testing.T) {
	r := listedRig(t)
	enableGeneralLog(t, r.db)
	s := newSignReads(t, r)
	var stages []string
	t.Cleanup(mysql.SetGuardRaceHook(func(stage string) {
		switch stage {
		case "open-window", "opened":
			stages = append(stages, fmt.Sprintf("%s lockFile=%v signHeld=%v", stage,
				pinFile(t, r.dir, mysql.LockFile) != "", signHolderOf(t, r.db, mysql.SignPromoteUnlock) != 0))
		}
	}))
	r.tick(0)
	r.tick(time.Minute)
	wantOpen(t, r, "after the grace")

	want := []string{
		"candidate sign=dbpanel_promote_open unlockSignHeld=false",
		"candidate sign=dbpanel_promote_open unlockSignHeld=false",
		"listed unlockSignHeld=false",
		"candidate sign=dbpanel_promote_open unlockSignHeld=true",
		"listed sign=dbpanel_promote_open unlockSignHeld=true",
	}
	if got := s.reads(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("reads = %q\nwant    %q", got, want)
	}
	wantStages := []string{"open-window lockFile=true signHeld=true", "opened lockFile=false signHeld=true"}
	if strings.Join(stages, "|") != strings.Join(wantStages, "|") {
		t.Errorf("stages = %q, want %q", stages, wantStages)
	}
	if h := signHolderOf(t, r.db, mysql.SignPromoteUnlock); h != 0 {
		t.Errorf("unlock sign still held by %d after the round", h)
	}

	sts := loggedStatements(t, r.db)
	lock := indexOfStatement(sts, func(q string) bool { return q == unlockStmtLock })
	super := indexOfStatement(sts, func(q string) bool { return q == "SET PERSIST super_read_only = OFF" })
	ro := indexOfStatement(sts, func(q string) bool { return q == "SET PERSIST read_only = OFF" })
	rel := indexOfStatement(sts, func(q string) bool { return q == unlockStmtRelease })
	if !(lock >= 0 && super > lock && ro > super && rel > ro) {
		t.Fatalf("order on the master: GET_LOCK at %d, super_read_only at %d, read_only at %d, RELEASE_LOCK at %d", lock, super, ro, rel)
	}
	// The opening statements run on the lease session, the sign's release on
	// the session that holds the sign (spec 6.4: OpenWrites on the lease
	// session only).
	for _, i := range []int{super, ro} {
		if sts[i].Thread != r.leaseConn {
			t.Errorf("%q ran on thread %d, the lease's session is %d", sts[i].Text, sts[i].Thread, r.leaseConn)
		}
	}
	if sts[rel].Thread != sts[lock].Thread {
		t.Errorf("%q ran on thread %d, the sign's session is %d", sts[rel].Text, sts[rel].Thread, sts[lock].Thread)
	}
}

// TestGuardKeepsLockWhenOpenSignHeld: the candidate's open sign read held
// at the first read, at the second, or at the read under the master's
// own sign keeps the lock, starts the grace over and reads again a
// minute later; the reason is P132 word for word.
func TestGuardKeepsLockWhenOpenSignHeld(t *testing.T) {
	const reason = "kandidat 10.9.9.9:3306 (dibaca di 10.9.9.9:3306) sedang membuka tulis, atau sambungan lain di MySQL-nya " +
		"memegang tanda itu (id 77); kunci tidak dibuka"
	type step struct {
		after  time.Duration
		reads  int  // candidate reads asking for the sign so far
		opened bool // writes open after this tick
	}
	cases := []struct {
		name  string
		heldN int
		steps []step
	}{
		{"first read", 1, []step{{0, 1, false}, {30 * time.Second, 1, false}, {60 * time.Second, 2, false}, {120 * time.Second, 4, true}}},
		{"second read", 2, []step{{0, 1, false}, {60 * time.Second, 2, false}, {90 * time.Second, 2, false},
			{120 * time.Second, 3, false}, {180 * time.Second, 5, true}}},
		{"read under the sign", 3, []step{{0, 1, false}, {60 * time.Second, 3, false}, {90 * time.Second, 3, false},
			{120 * time.Second, 4, false}, {180 * time.Second, 6, true}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newLockRig(t, guardCandidateKey)
			s := newSignReads(t, r)
			s.candHeld = func(n int) int {
				if n == c.heldN {
					return 77
				}
				return 0
			}
			for _, st := range c.steps {
				r.tick(st.after)
				s.mu.Lock()
				n := s.cands
				s.mu.Unlock()
				if n != st.reads {
					t.Fatalf("after tick +%v: %d candidate reads, want %d", st.after, n, st.reads)
				}
				if st.opened {
					wantOpen(t, r, fmt.Sprintf("tick +%v", st.after))
				} else {
					r.wantLocked(fmt.Sprintf("tick +%v", st.after))
				}
			}
			ev := r.ev.lockEvent(t, 0)
			if ev.Action != "kept" || ev.Reason != reason {
				t.Errorf("first event = %+v, want kept with %q", ev, reason)
			}
			if h := signHolderOf(t, r.db, mysql.SignPromoteUnlock); h != 0 {
				t.Errorf("unlock sign still held by %d", h)
			}
		})
	}
}

// TestUnlockPromoteRefusesWhenOpenSignHeld: the candidate's open sign
// held refuses mysql.unlockPromote with P132 and leaves the lock.
func TestUnlockPromoteRefusesWhenOpenSignHeld(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	s := newSignReads(t, r)
	s.candHeld = func(int) int { return 88 }
	resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate})
	want := "kandidat 10.9.9.9:3306 (dibaca di 10.9.9.9:3306) sedang membuka tulis, atau sambungan lain di MySQL-nya " +
		"memegang tanda itu (id 88); kunci tidak dibuka"
	if resp.OK || resp.Error == nil || resp.Error.Message != want {
		t.Fatalf("unlock with the open sign held = %+v, want refused with %q", resp, want)
	}
	r.wantLocked("open sign held")
	s.candHeld = nil
	if resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate}); !resp.OK {
		t.Fatalf("unlock once the sign is free = %+v", resp.Error)
	}
	wantOpen(t, r, "unlocked")
}

// TestListedReplicaWithSignCountsUnread: a listed replica whose open sign
// reads held counts as not read, with P132 saying "replika", in the guard
// and in mysql.unlockPromote.
func TestListedReplicaWithSignCountsUnread(t *testing.T) {
	const reason = "replika 10.9.9.7:3306 (dibaca di 10.9.9.7:3306) sedang membuka tulis, atau sambungan lain di MySQL-nya " +
		"memegang tanda itu (id 66); kunci tidak dibuka"
	t.Run("guard", func(t *testing.T) {
		r := listedRig(t)
		s := newSignReads(t, r)
		s.listedHeld = func(n int) int {
			if n == 1 {
				return 66
			}
			return 0
		}
		r.tick(0)
		r.tick(time.Minute)
		r.wantLocked("listed replica holds its sign")
		if ev := r.ev.lockEvent(t, 0); ev.Action != "kept" || ev.Reason != reason {
			t.Errorf("event = %+v, want kept with %q", ev, reason)
		}
		// The grace starts over, so one more read of the candidate comes
		// before the next open.
		r.tick(2 * time.Minute)
		r.wantLocked("grace started over")
		r.tick(3 * time.Minute)
		wantOpen(t, r, "once the replica's sign is free")
	})
	t.Run("unlock", func(t *testing.T) {
		r := listedRig(t)
		s := newSignReads(t, r)
		s.listedHeld = func(int) int { return 66 }
		resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate})
		if resp.OK || resp.Error == nil || resp.Error.Message != reason {
			t.Fatalf("unlock with a listed replica's sign held = %+v, want refused with %q", resp, reason)
		}
		r.wantLocked("listed replica holds its sign")
	})
}

// TestOpenStatementsOnLeaseConn (was TestOpenStatementsOnUnlockSignConn): both
// opening statements of the guard and of mysql.unlockPromote run on the lease
// session, which the opening order of spec 6.4 names, and on no other (the sign
// is held by a session of its own).
func TestOpenStatementsOnLeaseConn(t *testing.T) {
	open := map[string]func(r *lockRig){
		"guard": func(r *lockRig) {
			r.tick(0)
			r.tick(time.Minute)
		},
		"unlock": func(r *lockRig) {
			if resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate}); !resp.OK {
				t.Fatalf("unlock = %+v", resp.Error)
			}
		},
	}
	for name, run := range open {
		t.Run(name, func(t *testing.T) {
			r := newLockRig(t, guardCandidateKey)
			newSignReads(t, r)
			enableGeneralLog(t, r.db)
			run(r)
			wantOpen(t, r, name)
			sts := loggedStatements(t, r.db)
			lock := indexOfStatement(sts, func(q string) bool { return q == unlockStmtLock })
			if lock < 0 {
				t.Fatal("no GET_LOCK of the unlock sign on the master")
			}
			n := 0
			for _, st := range sts {
				if st.Text == "SET PERSIST super_read_only = OFF" || st.Text == "SET PERSIST read_only = OFF" {
					n++
					if st.Thread != r.leaseConn {
						t.Errorf("%q ran on thread %d, not on the lease's session %d (the sign's is %d)", st.Text, st.Thread, r.leaseConn, sts[lock].Thread)
					}
				}
			}
			if n != 2 {
				t.Errorf("%d opening statements ran, want 2", n)
			}
		})
	}
}

// holdSignUntil holds sign on db from a session of the test's own; the
// returned function releases it.
func holdSignUntil(t *testing.T, db *sql.DB, sign string) (id uint64, release func()) {
	t.Helper()
	c, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var got int
	if err := c.QueryRowContext(context.Background(), "SELECT GET_LOCK('"+sign+"', 0)").Scan(&got); err != nil || got != 1 {
		t.Fatalf("GET_LOCK(%s) = %d, %v", sign, got, err)
	}
	id = measID(t, context.Background(), c)
	var once sync.Once
	release = func() {
		once.Do(func() {
			c.ExecContext(context.Background(), "DO RELEASE_LOCK('"+sign+"')")
			c.Close()
		})
	}
	t.Cleanup(release)
	return id, release
}

// TestUnlockSignNotAvailableKeepsLock: another session holding the
// master's unlock sign keeps the lock (guard: kept, with a reason naming
// the holder; unlock: refused with the same text) and the candidate is
// not read again under it; the next round opens once it is free.
func TestUnlockSignNotAvailableKeepsLock(t *testing.T) {
	t.Run("guard", func(t *testing.T) {
		r := newLockRig(t, guardCandidateKey)
		s := newSignReads(t, r)
		id, release := holdSignUntil(t, r.db, mysql.SignPromoteUnlock)
		r.tick(0)
		r.tick(time.Minute)
		r.wantLocked("unlock sign held by another session")
		if s.cands != 2 {
			t.Errorf("candidate read %d times, want 2 (none under a sign that was not taken)", s.cands)
		}
		want := fmt.Sprintf("tanda buka-kunci di MySQL master ini dipegang sambungan lain (id %d); kunci tidak dibuka", id)
		if ev := r.ev.lockEvent(t, 0); ev.Action != "kept" || ev.Reason != want {
			t.Errorf("event = %+v, want kept with %q", ev, want)
		}
		release()
		r.tick(90 * time.Second)
		r.wantLocked("before the next read")
		r.tick(2 * time.Minute) // the grace starts over
		r.wantLocked("first read after the sign was free")
		r.tick(3 * time.Minute)
		wantOpen(t, r, "once the sign is free")
	})
	t.Run("unlock", func(t *testing.T) {
		r := newLockRig(t, guardCandidateKey)
		s := newSignReads(t, r)
		id, release := holdSignUntil(t, r.db, mysql.SignPromoteUnlock)
		resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate})
		want := fmt.Sprintf("tanda buka-kunci di MySQL master ini dipegang sambungan lain (id %d); kunci tidak dibuka", id)
		if resp.OK || resp.Error == nil || resp.Error.Message != want {
			t.Fatalf("unlock = %+v, want refused with %q", resp, want)
		}
		if resp.Error.Code != proto.CodeBadParams {
			t.Errorf("code = %q, want %q", resp.Error.Code, proto.CodeBadParams)
		}
		if s.cands != 0 {
			t.Errorf("candidate read %d times without the master's sign", s.cands)
		}
		r.wantLocked("unlock sign held")
		release()
		if resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate}); !resp.OK {
			t.Fatalf("unlock once free = %+v", resp.Error)
		}
		wantOpen(t, r, "unlocked")
	})
}

// TestCandidateUUIDRecordedAndChecked: the lock records the candidate's
// server_uuid, and a read answered by a server with another uuid counts as
// not read; an older lock without one is not checked.
func TestCandidateUUIDRecordedAndChecked(t *testing.T) {
	const (
		recorded = "11111111-1111-1111-1111-111111111111"
		other    = "22222222-2222-2222-2222-222222222222"
	)
	lockWith := func(r *lockRig, uuid string) {
		t.Helper()
		if err := r.d.Pins().WriteLock(mysql.PromoteLock{Nonce: rigNonce, ClaimRule: 1, Candidate: guardCandidateKey, Deadline: r.deadline, CandidateUUID: uuid}); err != nil {
			t.Fatal(err)
		}
		r.d.ArmGuard(guardCandidate)
	}
	t.Run("file round trip", func(t *testing.T) {
		r := newLockRig(t, guardCandidateKey)
		lockWith(r, recorded)
		l, ok, err := r.d.Pins().ReadLock()
		if err != nil || !ok || l.CandidateUUID != recorded {
			t.Fatalf("ReadLock = %+v, %v, %v; want uuid %s", l, ok, err, recorded)
		}
		if got := pinFile(t, r.dir, mysql.LockFile); !strings.Contains(got, `"candidate_uuid"`) {
			t.Errorf("lock file = %s, want candidate_uuid", got)
		}
	})
	t.Run("guard keeps for another uuid", func(t *testing.T) {
		r := newLockRig(t, guardCandidateKey)
		lockWith(r, recorded)
		s := newSignReads(t, r)
		s.candState.ServerUUID = other
		r.tick(0)
		r.tick(time.Minute)
		r.wantLocked("another server at the candidate's address")
		ev := r.ev.lockEvent(t, 0)
		want := fmt.Sprintf("kandidat tidak ditemukan di alamatnya: server di alamat kandidat ber-server_uuid %s, bukan %s yang tercatat saat kunci dipasang", other, recorded)
		if ev.Action != "kept" || ev.Reason != want {
			t.Errorf("event = %+v, want kept with %q", ev, want)
		}
		s.candState.ServerUUID = recorded
		r.tick(2 * time.Minute)
		r.tick(3 * time.Minute)
		wantOpen(t, r, "the recorded server answers")
	})
	t.Run("unlock refuses another uuid", func(t *testing.T) {
		r := newLockRig(t, guardCandidateKey)
		lockWith(r, recorded)
		s := newSignReads(t, r)
		s.candState.ServerUUID = other
		resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate})
		if resp.OK || resp.Error == nil || !strings.Contains(resp.Error.Message, other) {
			t.Fatalf("unlock answered by another server = %+v", resp)
		}
		r.wantLocked("another server at the candidate's address")
	})
	t.Run("an over-long uuid is cut in the guard's reason and the unlock's refusal", func(t *testing.T) {
		long := strings.Repeat("x", 5000)
		r := newLockRig(t, guardCandidateKey)
		lockWith(r, recorded)
		s := newSignReads(t, r)
		s.candState.ServerUUID = long
		r.tick(0)
		r.tick(time.Minute)
		ev := r.ev.lockEvent(t, 0)
		if ev.Action != "kept" || !strings.HasPrefix(ev.Reason, "kandidat tidak ditemukan di alamatnya: server di alamat kandidat ber-server_uuid ") ||
			strings.Contains(ev.Reason, strings.Repeat("x", 100)) || len(ev.Reason) > 400 {
			t.Errorf("guard reason (%d bytes) = %q, want the uuid cut", len(ev.Reason), ev.Reason)
		}
		resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate})
		if resp.OK || resp.Error == nil || strings.Contains(resp.Error.Message, strings.Repeat("x", 100)) || len(resp.Error.Message) > 400 ||
			!strings.Contains(resp.Error.Message, recorded) {
			t.Errorf("unlock refusal = %+v, want the uuid cut and the recorded one named", resp)
		}
		r.wantLocked("over-long uuid")
	})
	t.Run("older lock is not checked", func(t *testing.T) {
		r := newLockRig(t, guardCandidateKey)
		s := newSignReads(t, r)
		s.candState.ServerUUID = other
		r.tick(0)
		r.tick(time.Minute)
		wantOpen(t, r, "a lock without a uuid")
	})
	t.Run("lockForPromote records it", func(t *testing.T) {
		master := testmysql.Start(t, testmysql.Options{})
		replica := testmysql.Start(t, testmysql.Options{})
		replUser(t, master)
		replUser(t, replica)
		mdb := rootDB(t, master)
		follow(t, master, replica)
		deadline := time.Now().Add(time.Minute)
		for count(t, mdb, "SELECT COUNT(*) FROM information_schema.processlist WHERE COMMAND IN ('Binlog Dump GTID', 'Binlog Dump')") == 0 {
			if time.Now().After(deadline) {
				t.Fatal("replica never connected")
			}
			time.Sleep(200 * time.Millisecond)
		}
		var uuid string
		if err := rootDB(t, replica).QueryRow("SELECT @@global.server_uuid").Scan(&uuid); err != nil {
			t.Fatal(err)
		}
		dir := pinDir(t, "master", "")
		r := newPinRig(t, master.Host(), dir)
		r.d.SeenPath = t.TempDir() + "/replicas-seen"
		cand := proto.PeerCred{Host: "127.0.0.1", Port: replica.Port, User: "dbpanel_cek", Password: replPassword}
		decode[proto.LockForPromoteResult](t, r.dispatch("mysql.lockForPromote", proto.LockForPromoteParams{Candidate: cand, TimeoutSec: 600}))
		l, ok, err := r.d.Pins().ReadLock()
		if err != nil || !ok || l.CandidateUUID != uuid {
			t.Fatalf("lock = %+v, %v, %v; want candidate uuid %s", l, ok, err, uuid)
		}
	})
}

// TestMasterDiesHoldingSignKeepsLock: MySQL on the master going away
// while the guard holds the unlock sign fails the opening statement,
// leaves the lock file, and the next rounds lock again and then open.
func TestMasterDiesHoldingSignKeepsLock(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	newSignReads(t, r)
	var once sync.Once
	t.Cleanup(mysql.SetFlagExec(func(e mysql.Execer) mysql.Execer {
		return stopBeforeExec{Execer: e, stop: func() { once.Do(func() { r.inst.Stop(t) }) }}
	}))
	r.tick(0)
	if err := r.d.GuardTick(context.Background(), r.deadline.Add(time.Minute)); err == nil {
		t.Fatal("GuardTick with the master gone while opening returned no error")
	}
	if got := pinFile(t, r.dir, mysql.LockFile); got == "" {
		t.Fatal("lock file removed although the opening statement failed")
	}
	r.inst.Restart(t)
	if sro, ro := readOnly(t, r.db); !sro || !ro {
		t.Fatalf("after the restart: super_read_only=%v read_only=%v, want both ON", sro, ro)
	}
	// Next rounds: the guard locks again if it must. The lease died with the
	// restart of MySQL (the opening ran on the lease session), so this master
	// no longer opens itself for this lock (spec 6.3, "Harga yang jujur"): the
	// lock is Claimed and stays, the way out being "Ulangi dari tahap ini" or
	// unlock-master (P400).
	r.tick(2 * time.Minute)
	r.tick(3 * time.Minute)
	r.tick(4 * time.Minute)
	if sro, ro := readOnly(t, r.db); !sro || !ro {
		t.Errorf("after the master came back: super_read_only=%v read_only=%v, want both ON", sro, ro)
	}
	l, ok, err := r.d.Pins().ReadLock()
	if err != nil || !ok || !l.Claimed || l.ClaimCause != "sesi sewa putus" || !l.OpenDone.IsZero() {
		t.Errorf("lock after the master came back = %+v (found %v, %v); want it standing, Claimed (sesi sewa putus), not opened", l, ok, err)
	}
}

// stopBeforeExec runs stop before the first statement that opens writes.
type stopBeforeExec struct {
	mysql.Execer
	stop func()
}

func (s stopBeforeExec) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	if q == "SET PERSIST super_read_only = OFF" {
		s.stop()
	}
	return s.Execer.ExecContext(ctx, q, args...)
}

// TestCandidateAgentBehavesAsToday: a candidate whose agent knows no
// sign (0.2.0: the sign always reads free) is read and the master opened
// as before.
func TestCandidateAgentBehavesAsToday(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	r.peer.set(r.replicaState())
	r.tick(0)
	r.wantLocked("at the deadline")
	r.tick(45 * time.Second)
	r.wantLocked("during the grace")
	r.tick(time.Minute)
	wantOpen(t, r, "after the grace")
	r.wantEvents(proto.EventLockExpired)
	if m := r.ev.payload(t, 0); m["action"] != "unlocked" || m["candidate"] != guardCandidateKey {
		t.Errorf("event = %v", m)
	}
}

// TestMasterSignRealMysqld: two real servers. A session of its own holds
// dbpanel_promote_open on the candidate: the guard keeps the lock past the
// deadline and the grace, and opens in the round after the sign is
// released (the guard's clock is the rig's, no real waiting).
func TestMasterSignRealMysqld(t *testing.T) {
	cinst := testmysql.Start(t, testmysql.Options{})
	replUser(t, cinst)
	cdb := rootDB(t, cinst)
	key := net.JoinHostPort("127.0.0.1", strconv.Itoa(cinst.Port))
	cand := proto.PeerCred{Host: "127.0.0.1", Port: cinst.Port, User: "dbpanel_cek", Password: replPassword}
	r := newLockRig(t, key)
	// The guard reads the candidate for real.
	t.Cleanup(mysql.SetReadPeer(mysql.ReadPeer))
	t.Cleanup(mysql.SetReadPeerSign(mysql.ReadPeerSign))
	// The candidate holds nothing but the master's transactions.
	execAll(t, cdb, resetStatement(t, cdb))
	r.asReplica(cinst)
	execAll(t, cdb, "SET GLOBAL super_read_only = ON")
	if err := r.d.Pins().WriteLock(mysql.PromoteLock{Nonce: rigNonce, ClaimRule: 1, Candidate: key, Addr: "127.0.0.1", Deadline: r.deadline}); err != nil {
		t.Fatal(err)
	}
	r.d.ArmGuard(vc(t, r.d.Host, cand))
	_, release := holdSignUntil(t, cdb, mysql.SignPromoteOpen)
	for _, after := range []time.Duration{0, time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute} {
		r.tick(after)
		r.wantLocked(fmt.Sprintf("sign held, tick +%v", after))
	}
	if ev := r.ev.lockEvent(t, 0); ev.Action != "kept" || !strings.Contains(ev.Reason, "sedang membuka tulis") {
		t.Errorf("event = %+v, want kept with the open-sign reason", ev)
	}
	release()
	r.tick(11 * time.Minute) // first free read: the grace starts
	r.wantLocked("first free read")
	r.tick(12 * time.Minute) // second free read, sign taken, opened
	wantOpen(t, r, "after the sign was released")
}

// markedRig is a lock rig whose master has the replication account and
// carries a lock marker, as a promote lock leaves it.
func markedRig(t *testing.T) *lockRig {
	t.Helper()
	r := newLockRig(t, guardCandidateKey)
	replUserOnRig(t, r)
	name := mysql.LockMarkerNameU(strings.ReplaceAll(r.uuid, "-", ""), rigNonce, time.Now().Unix())
	if err := mysql.MarkPromote(context.Background(), r.db, mysql.NewLiftGate(lockPath(t)), name, func(string, string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	r.peer.set(mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: r.uuid + ":1-3"})
	return r
}

// TestOpenUnderSignWritesNobody: after OpenWrites and OpenDone, still under
// the unlock sign and the lock file's flock, the opening writes dbp-nobody
// (step 4 of the opening order, before the lock file goes); an error from it is
// logged and the opening stands; a server with no replication account has no
// marker to write.
func TestOpenUnderSignWritesNobody(t *testing.T) {
	t.Run("after the open", func(t *testing.T) {
		r := markedRig(t)
		var atHook struct {
			ran      bool
			lockFile string
			sro, ro  bool
			marker   mysql.PromoteMarker
			err      error
			sign     uint64
		}
		t.Cleanup(mysql.SetGuardRaceHook(func(stage string) {
			if stage != "before-nobody" {
				return
			}
			atHook.ran = true
			atHook.lockFile = pinFile(t, r.dir, mysql.LockFile)
			atHook.sro, atHook.ro = readOnly(t, r.db)
			atHook.marker, atHook.err = ownMarker(t, r.db)
			atHook.sign = signHolderOf(t, r.db, mysql.SignPromoteUnlock)
		}))
		r.tick(0)
		r.tick(time.Minute)
		if !atHook.ran {
			t.Fatal("the opening never reached the nobody write")
		}
		if !strings.Contains(atHook.lockFile, "open_done") || atHook.sro || atHook.ro {
			t.Errorf("before nobody: lock file %q, super_read_only=%v read_only=%v; want it opened and the file carrying OpenDone", atHook.lockFile, atHook.sro, atHook.ro)
		}
		if atHook.err != nil || atHook.marker.Kind != mysql.MarkerLock {
			t.Errorf("before nobody: marker %+v, %v; want the lock marker still", atHook.marker, atHook.err)
		}
		if atHook.sign == 0 {
			t.Error("the unlock sign was not held when nobody was written")
		}
		if mk, err := ownMarker(t, r.db); err != nil || mk.Kind != mysql.MarkerNobody {
			t.Errorf("marker after the opening = %+v, %v; want nobody", mk, err)
		}
		if sro, ro := readOnly(t, r.db); sro || ro {
			t.Errorf("flags after the opening: super_read_only=%v read_only=%v; want both OFF", sro, ro)
		}
		if got := pinFile(t, r.dir, mysql.LockFile); got != "" {
			t.Errorf("lock file after the opening = %q, want removed", got)
		}
	})
	t.Run("no replication account: nothing to write, the opening stands", func(t *testing.T) {
		r := newLockRig(t, guardCandidateKey) // no replication account: no marker exists
		r.peer.set(mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: r.uuid + ":1-3"})
		r.tick(0)
		r.tick(time.Minute)
		if sro, ro := readOnly(t, r.db); sro || ro {
			t.Errorf("flags: super_read_only=%v read_only=%v; want both OFF", sro, ro)
		}
		if got := pinFile(t, r.dir, mysql.LockFile); got != "" {
			t.Errorf("lock file = %q, want removed", got)
		}
		if n, kept := r.d.LeaseKeptForNobody(); kept {
			t.Errorf("lease kept for nobody (%q) on a server with no marker", n)
		}
	})
	t.Run("never lifts super_read_only", func(t *testing.T) {
		r := markedRig(t)
		var logs syncBuffer
		r.d.Logger = slog.New(slog.NewTextHandler(&logs, nil))
		t.Cleanup(mysql.SetGuardRaceHook(func(stage string) {
			if stage == "before-nobody" {
				execAll(t, r.db, "SET GLOBAL super_read_only = ON")
			}
		}))
		r.tick(0)
		r.tick(time.Minute)
		if sro, _ := readOnly(t, r.db); !sro {
			t.Error("super_read_only is OFF after the opening; the nobody write must not lift or lower it")
		}
		if mk, err := ownMarker(t, r.db); err != nil || mk.Kind != mysql.MarkerLock {
			t.Errorf("marker = %+v, %v; want the lock marker kept (no lift)", mk, err)
		}
		if !strings.Contains(logs.String(), "dbp-nobody") {
			t.Errorf("log = %q; want the skipped write logged", logs.String())
		}
		if n, kept := r.d.LeaseKeptForNobody(); !kept || n != rigNonce {
			t.Errorf("lease kept for nobody = %q, %v; want %s (the marker is still -u)", n, kept, rigNonce)
		}
		if got := pinFile(t, r.dir, mysql.LockFile); got != "" {
			t.Errorf("lock file = %q, want removed whatever nobody did", got)
		}
	})
}

// TestUnlockPromoteWritesNobodyAfterRealLock: a real lock (marker and lock
// file) and mysql.unlockPromote leave dbp-nobody and an open master.
func TestUnlockPromoteWritesNobodyAfterRealLock(t *testing.T) {
	m := newLockedMaster(t)
	mdb := rootDB(t, m.master)
	m.lock(t)
	if mk, err := ownMarker(t, mdb); err != nil || mk.Kind != mysql.MarkerLock {
		t.Fatalf("marker after the lock = %+v, %v", mk, err)
	}
	m.unlock(t)
	if mk, err := ownMarker(t, mdb); err != nil || mk.Kind != mysql.MarkerNobody {
		t.Errorf("marker after the unlock = %+v, %v; want nobody", mk, err)
	}
	if got := pinFile(t, m.dir, mysql.LockFile); got != "" {
		t.Errorf("lock file = %q after the unlock", got)
	}
}

// openRig is a lock rig whose lock file is removed: a pinned master, both
// flags ON (stored), no promote lock, for mysql.setReadOnly{on:false}.
func openRig(t *testing.T) *lockRig {
	t.Helper()
	r := newLockRig(t, guardCandidateKey)
	if err := os.Remove(filepath.Join(r.dir, mysql.LockFile)); err != nil {
		t.Fatal(err)
	}
	return r
}

// TestSetReadOnlyOffTakesSignAndFlock (AG-2): mysql.setReadOnly{on:false}
// on a master takes promoteMu, then the unlock sign (without waiting), then
// the lock file's flock, and opens on the sign's session; a plain open
// leaves the sign free and both flags OFF.
func TestSetReadOnlyOffTakesSignAndFlock(t *testing.T) {
	r := openRig(t)
	flock, err := mysql.HoldLockFlock(r.d.Pins())
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	releaseFlock := func() { once.Do(flock) }
	defer releaseFlock()
	release, err := r.d.ConfigureMayLift() // holds promoteMu until release
	if err != nil {
		t.Fatal(err)
	}
	var promoteMuReleased sync.Once
	releaseMu := func() { promoteMuReleased.Do(release) }
	defer releaseMu()

	done := make(chan proto.Response, 1)
	go func() { done <- r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false}) }()
	waitNot := func(what string) {
		t.Helper()
		select {
		case resp := <-done:
			t.Fatalf("setReadOnly off finished while %s: %+v", what, resp)
		case <-time.After(1500 * time.Millisecond):
		}
	}
	// promoteMu first: nothing is taken while it is held elsewhere.
	waitNot("promoteMu is held")
	if h := signHolderOf(t, r.db, mysql.SignPromoteUnlock); h != 0 {
		t.Errorf("unlock sign held (id %d) before promoteMu was had", h)
	}
	releaseMu()
	// Then the sign, then the flock: with the flock held elsewhere the
	// command waits on it, already holding the sign.
	deadline := time.Now().Add(20 * time.Second)
	for signHolderOf(t, r.db, mysql.SignPromoteUnlock) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the unlock sign was never taken while the flock was held elsewhere")
		}
		time.Sleep(50 * time.Millisecond)
	}
	waitNot("the lock file's flock is held")
	if sro, ro := readOnly(t, r.db); !sro || !ro {
		t.Errorf("opened (super_read_only=%v read_only=%v) before the flock was had", sro, ro)
	}
	releaseFlock()
	select {
	case resp := <-done:
		if !resp.OK {
			t.Fatalf("setReadOnly off = %+v", resp.Error)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("setReadOnly off did not finish after the flock was released")
	}
	if sro, ro := readOnly(t, r.db); sro || ro {
		t.Errorf("super_read_only=%v read_only=%v, want both OFF", sro, ro)
	}
	if h := signHolderOf(t, r.db, mysql.SignPromoteUnlock); h != 0 {
		t.Errorf("unlock sign still held (id %d) after the command", h)
	}
}

// TestSetReadOnlyOffOpensOnSignSession (C11-m2): the two opening statements of
// mysql.setReadOnly{on:false} on a master run on the session that holds the
// unlock sign (the one that took it with GET_LOCK), and on no other.
func TestSetReadOnlyOffOpensOnSignSession(t *testing.T) {
	r := openRig(t)
	enableGeneralLog(t, r.db)
	if resp := r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false}); !resp.OK {
		t.Fatalf("setReadOnly off = %+v", resp.Error)
	}
	sts := loggedStatements(t, r.db)
	lock := indexOfStatement(sts, func(q string) bool { return q == unlockStmtLock })
	if lock < 0 {
		t.Fatal("no GET_LOCK of the unlock sign on the master")
	}
	n := 0
	for _, st := range sts {
		if st.Text == "SET PERSIST super_read_only = OFF" || st.Text == "SET PERSIST read_only = OFF" {
			n++
			if st.Thread != sts[lock].Thread {
				t.Errorf("%q ran on thread %d, not on the sign's session %d", st.Text, st.Thread, sts[lock].Thread)
			}
		}
	}
	if n != 2 {
		t.Errorf("%d opening statements ran, want 2", n)
	}
}

// TestSetReadOnlyOffSignHeldP311 (AG-2): the unlock sign held by another
// connection refuses with P311 naming the holder; MySQL stays closed; once
// the sign is free the command opens.
func TestSetReadOnlyOffSignHeldP311(t *testing.T) {
	r := openRig(t)
	id, release := holdSignUntil(t, r.db, mysql.SignPromoteUnlock)
	want := fmt.Sprintf("tanda \"sedang membuka kunci\" di MySQL server ini dipegang sambungan lain (id %d): agent sedang membuka kunci promote-nya sendiri, "+
		"atau sambungan lain memakai nama itu; MySQL tidak dibuka. Coba lagi sebentar lagi; bila tetap ditolak, jalankan di server ini: "+
		"sudo dbpanel agent unlock-master", id)
	resp := r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false})
	if resp.OK || resp.Error == nil || resp.Error.Message != want {
		t.Fatalf("setReadOnly off with the sign held = %+v, want refused with %q", resp, want)
	}
	if resp.Error.Code != proto.CodeBadParams {
		t.Errorf("code = %q, want %q", resp.Error.Code, proto.CodeBadParams)
	}
	if sro, ro := readOnly(t, r.db); !sro || !ro {
		t.Errorf("super_read_only=%v read_only=%v, want both still ON", sro, ro)
	}
	release()
	if resp := r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false}); !resp.OK {
		t.Fatalf("setReadOnly off once the sign is free = %+v", resp.Error)
	}
	if sro, ro := readOnly(t, r.db); sro || ro {
		t.Errorf("super_read_only=%v read_only=%v, want both OFF", sro, ro)
	}
}

// TestSetReadOnlyOffSignHolderUnknownP311: when the holder of the unlock sign
// cannot be read, P311 says "id tidak diketahui" (never "id 0", a connection
// that does not exist); a known holder keeps its number (the test above).
func TestSetReadOnlyOffSignHolderUnknownP311(t *testing.T) {
	r := openRig(t)
	restore := mysql.SetUnlockSignHolder(0)
	defer restore()
	const want = "tanda \"sedang membuka kunci\" di MySQL server ini dipegang sambungan lain (id tidak diketahui): agent sedang membuka kunci promote-nya sendiri, " +
		"atau sambungan lain memakai nama itu; MySQL tidak dibuka. Coba lagi sebentar lagi; bila tetap ditolak, jalankan di server ini: " +
		"sudo dbpanel agent unlock-master"
	resp := r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false})
	if resp.OK || resp.Error == nil || resp.Error.Message != want {
		t.Fatalf("setReadOnly off with an unreadable holder = %+v, want refused with %q", resp, want)
	}
	if sro, ro := readOnly(t, r.db); !sro || !ro {
		t.Errorf("super_read_only=%v read_only=%v, want both still ON", sro, ro)
	}
}

// TestSetReadOnlyOffLockAppearedRefuses (AG-2): a lock written after the
// command was allowed but before it holds the flock is found by the
// re-read: the existing lock refusal, nothing opened, the sign given up.
func TestSetReadOnlyOffLockAppearedRefuses(t *testing.T) {
	r := openRig(t)
	dl := time.Now().Add(time.Hour)
	restore := mysql.SetGuardRaceHook(func(stage string) {
		if stage == "setro-before-flock" {
			if err := r.d.Pins().WriteLock(mysql.PromoteLock{Nonce: rigNonce, ClaimRule: 1, Candidate: guardCandidateKey, Deadline: dl}); err != nil {
				t.Error(err)
			}
		}
	})
	defer restore()
	resp := r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false})
	wantRefused(t, "setReadOnly off with a lock that appeared", resp,
		"server ini dikunci untuk promosi (kandidat "+guardCandidateKey, "perintah mysql.setReadOnly{off} ditolak")
	if sro, ro := readOnly(t, r.db); !sro || !ro {
		t.Errorf("super_read_only=%v read_only=%v, want both still ON", sro, ro)
	}
	if got := pinFile(t, r.dir, mysql.LockFile); got == "" {
		t.Error("the lock file was removed")
	}
	if h := signHolderOf(t, r.db, mysql.SignPromoteUnlock); h != 0 {
		t.Errorf("unlock sign still held (id %d)", h)
	}
}

// TestSetReadOnlyOffRoleChangedRefuses (AG2-7): a root set-role between the
// command's role check and the flock is found by the re-read under the
// flock: the role refusal the check itself uses, nothing opened, the sign
// given up.
func TestSetReadOnlyOffRoleChangedRefuses(t *testing.T) {
	for _, role := range []string{"replica", "quarantined", "unassigned"} {
		t.Run(role, func(t *testing.T) {
			r := openRig(t)
			restore := mysql.SetGuardRaceHook(func(stage string) {
				if stage == "setro-before-flock" {
					if err := r.d.Pins().SetRole(role); err != nil {
						t.Error(err)
					}
				}
			})
			defer restore()
			resp := r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false})
			wantRefused(t, "setReadOnly off after the role changed to "+role, resp,
				"server ini dipin sebagai "+role+"; perintah mysql.setReadOnly ditolak")
			if sro, ro := readOnly(t, r.db); !sro || !ro {
				t.Errorf("super_read_only=%v read_only=%v, want both still ON", sro, ro)
			}
			if h := signHolderOf(t, r.db, mysql.SignPromoteUnlock); h != 0 {
				t.Errorf("unlock sign still held (id %d)", h)
			}
		})
	}
}
