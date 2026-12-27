package mysql_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// silentPeer is a read that was dialled and timed out; refusedPeer one
// whose connection was refused.
var (
	silentPeer  = mysql.PeerState{Err: "dial tcp: i/o timeout", Silent: true}
	refusedPeer = mysql.PeerState{Err: "dial tcp: connection refused", Silent: true, Refused: true}
)

func TestLockRecordsUnanswered(t *testing.T) {
	master := testmysql.Start(t, testmysql.Options{})
	replica := testmysql.Start(t, testmysql.Options{})
	replUser(t, master)
	replUser(t, replica)
	mdb := rootDB(t, master)
	follow(t, master, replica)
	waitDumpThread(t, mdb)
	var uuid string
	if err := rootDB(t, replica).QueryRow("SELECT @@global.server_uuid").Scan(&uuid); err != nil {
		t.Fatal(err)
	}

	dns := fakeDNS{fwd: map[string][]string{"localhost": {"127.0.0.1"}}, rev: map[string][]string{"127.0.0.1": {"localhost"}}}
	t.Cleanup(mysql.SetResolver(dns.ip, dns.addr))
	seenDir := t.TempDir()
	r := newPinRig(t, master.Host(), pinDir(t, "master", ""))
	r.d.SeenPath = filepath.Join(seenDir, "replicas-seen")
	if err := mysql.RecordReplicasSeen(r.d.SeenPath, []string{"10.0.0.5", "10.0.0.6", "gone.example"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	const otherPort = 3307
	if err := mysql.RecordReplicaPortsSeen(filepath.Join(seenDir, "replica-ports-seen"), []int{otherPort}, time.Now()); err != nil {
		t.Fatal(err)
	}
	cp := strconv.Itoa(replica.Port)
	ro := mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, ServerUUID: uuid, GTIDExecuted: uuid + ":1"}
	peer := &fakePeer{}
	peer.set(silentPeer)
	peer.setAt("127.0.0.1:"+cp, ro)
	peer.setAt("127.0.0.1:3307", refusedPeer)
	peer.setAt("10.0.0.6:"+cp, refusedPeer)
	peer.setAt("10.0.0.6:3307", ro)
	t.Cleanup(mysql.SetReadPeer(peer.read))

	cand := proto.PeerCred{Host: "127.0.0.1", Port: replica.Port, User: "dbpanel_cek", Password: replPassword}
	res := decode[proto.LockForPromoteResult](t, r.dispatch("mysql.lockForPromote", proto.LockForPromoteParams{Candidate: cand, TimeoutSec: 600}))

	want := []mysql.UnansweredPeer{
		{Key: "10.0.0.5:3307", Addrs: []string{"10.0.0.5"}},
		{Key: "10.0.0.5:" + cp, Addrs: []string{"10.0.0.5"}},
		{Key: "gone.example:3307"},
		{Key: "gone.example:" + cp},
	}
	slices.SortFunc(want, func(a, b mysql.UnansweredPeer) int { return strings.Compare(a.Key, b.Key) })
	l, ok, err := r.d.Pins().ReadLock()
	if !ok || err != nil {
		t.Fatalf("no lock after the lock: %v, %v", ok, err)
	}
	if !reflect.DeepEqual(l.Unanswered, want) {
		t.Errorf("unanswered = %+v, want %+v", l.Unanswered, want)
	}
	var keys []string
	for _, u := range want {
		keys = append(keys, u.Key)
	}
	if !slices.Equal(res.Unanswered, keys) {
		t.Errorf("result unanswered = %v, want %v", res.Unanswered, keys)
	}
	if sro, _ := readOnly(t, mdb); !sro {
		t.Error("the lock was not taken")
	}
}

// TestUnansweredNeverCut: the pairs are never cut to a limit; more than the
// read limit refuses the lock with nothing locked.
func TestUnansweredNeverCut(t *testing.T) {
	master := testmysql.Start(t, testmysql.Options{})
	replica := testmysql.Start(t, testmysql.Options{})
	replUser(t, master)
	replUser(t, replica)
	mdb := rootDB(t, master)
	follow(t, master, replica)
	waitDumpThread(t, mdb)
	seenDir := t.TempDir()
	dir := pinDir(t, "master", "")
	r := newPinRig(t, master.Host(), dir)
	r.d.SeenPath = filepath.Join(seenDir, "replicas-seen")
	var hosts []string
	for i := range 33 {
		hosts = append(hosts, "10.1.0."+strconv.Itoa(i+1))
	}
	if err := mysql.RecordReplicasSeen(r.d.SeenPath, hosts, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := mysql.RecordReplicaPortsSeen(filepath.Join(seenDir, "replica-ports-seen"), []int{3307}, time.Now()); err != nil {
		t.Fatal(err)
	}
	peer := &fakePeer{}
	peer.set(silentPeer)
	peer.setAt("127.0.0.1:"+strconv.Itoa(replica.Port), mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true})
	t.Cleanup(mysql.SetReadPeer(peer.read))
	cand := proto.PeerCred{Host: "127.0.0.1", Port: replica.Port, User: "dbpanel_cek", Password: replPassword}
	resp := r.dispatch("mysql.lockForPromote", proto.LockForPromoteParams{Candidate: cand, TimeoutSec: 600})
	wantRefused(t, "more pairs than the read limit", resp, "terlalu banyak replika di daftar")
	if sro, _ := readOnly(t, mdb); sro || pinFile(t, dir, mysql.LockFile) != "" {
		t.Errorf("refused lock left super_read_only=%v, lock file %q", sro, pinFile(t, dir, mysql.LockFile))
	}
}

const unansweredKey = "10.9.9.7:3306"

// unansweredRig is a lockRig whose lock holds one pair that did not answer
// and whose candidate reads read-only.
func unansweredRig(t *testing.T) (*lockRig, mysql.PeerState, *syncBuffer) {
	t.Helper()
	r := newLockRig(t, guardCandidateKey)
	if err := r.d.Pins().WriteLock(mysql.PromoteLock{Nonce: rigNonce, ClaimRule: 1, Candidate: guardCandidateKey, Deadline: r.deadline,
		Unanswered: []mysql.UnansweredPeer{{Key: unansweredKey, Addrs: []string{"10.9.9.7"}}}}); err != nil {
		t.Fatal(err)
	}
	logged := &syncBuffer{}
	r.d.Logger = slog.New(slog.NewTextHandler(logged, nil))
	ro := mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: r.uuid + ":1-3"}
	r.peer.set(ro)
	return r, ro, logged
}

func TestUnansweredVerdicts(t *testing.T) {
	const foreign = ",11111111-1111-1111-1111-111111111111:1"
	rows := []struct {
		name string
		st   func(uuid string) mysql.PeerState
		fill string // "" : opens
		fail bool   // the own-transaction comparison fails
	}{
		{name: "writable", fill: "bisa ditulis", st: func(u string) mysql.PeerState {
			return mysql.PeerState{Reachable: true, GTIDExecuted: u + ":1-3"}
		}},
		{name: "super_read_only off", fill: "bisa ditulis", st: func(u string) mysql.PeerState {
			return mysql.PeerState{Reachable: true, ReadOnly: true, GTIDExecuted: u + ":1-3"}
		}},
		{name: "own transactions", fill: "punya transaksi sendiri", st: func(u string) mysql.PeerState {
			return mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: u + ":1-3" + foreign}
		}},
		{name: "login refused", fill: "menolak login pemeriksaan", st: func(string) mysql.PeerState {
			return mysql.PeerState{Err: "Error 1045", Answered: true, ErrNumber: 1045, Cause: "galat MySQL 1045"}
		}},
		{name: "certificate", fill: "memakai sertifikat yang tidak dikenal", st: func(string) mysql.PeerState {
			return mysql.PeerState{Err: "x509", Answered: true, CertRefused: true}
		}},
		{name: "read-only, nothing own", st: func(u string) mysql.PeerState {
			return mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: u + ":1-3"}
		}},
		{name: "silent again", st: func(string) mysql.PeerState { return silentPeer }},
		{name: "refused at the network", st: func(string) mysql.PeerState { return refusedPeer }},
		{name: "refused before dialling", fill: "tidak bisa diperiksa (perintah baca server ditolak)", st: func(string) mysql.PeerState {
			return mysql.PeerState{Err: "perintah baca server ditolak"}
		}},
		{name: "other answer", fill: "tidak bisa diperiksa (galat MySQL 1040)", st: func(string) mysql.PeerState {
			return mysql.PeerState{Err: "Error 1040", Answered: true, ErrNumber: 1040, Cause: "galat MySQL 1040"}
		}},
		// Judged as a replica readable at the lock is (listedVerdict): a set
		// that names no transaction does not block.
		{name: "read-only, empty set", st: func(string) mysql.PeerState {
			return mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true}
		}},
		{name: "read-only, unknown set", st: func(string) mysql.PeerState {
			return mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: "bukan-gtid"}
		}},
		{name: "comparison fails", fail: true, st: func(u string) mysql.PeerState {
			return mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: u + ":1-3"}
		}},
	}
	for _, path := range []string{"guardExpired", "unlockPromote", "under the sign"} {
		for _, row := range rows {
			t.Run(path+"/"+row.name, func(t *testing.T) {
				r, ro, logged := unansweredRig(t)
				state := row.st(r.uuid)
				if path == "under the sign" {
					// The first read finds it read-only; only the read
					// under the sign finds the row's state.
					t.Cleanup(mysql.SetReadPeerSign(func(_ context.Context, c proto.PeerCred, _ time.Duration, _ string) mysql.PeerState {
						if net.JoinHostPort(c.Host, strconv.Itoa(c.Port)) == unansweredKey {
							return state
						}
						return ro
					}))
				} else {
					r.peer.setAt(unansweredKey, state)
				}
				if row.fail {
					t.Cleanup(mysql.SetPeerOwnWrites(func(context.Context, *sql.DB, string) (string, error) {
						return "", errors.New("bandingkan set GTID: putus")
					}))
				}
				want := ""
				if row.fill != "" {
					want = "master tetap terkunci: server " + unansweredKey + " tidak menjawab saat kunci dipasang dan sekarang " + row.fill +
						". Pastikan server itu tidak menerima tulisan aplikasi. Bila server itu bukan lagi replika master ini, jalankan di master ini: " +
						"sudo dbpanel agent forget-replica 10.9.9.7. Bila Anda sudah memastikan tidak ada master lain, jalankan: sudo dbpanel agent unlock-master"
				}
				var roundErr error
				var resp proto.Response
				if path == "unlockPromote" {
					resp = r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate})
				} else {
					r.tick(0)
					roundErr = r.d.GuardTick(context.Background(), r.deadline.Add(lockGrace))
				}
				switch {
				case row.fail:
					got := ""
					if roundErr != nil {
						got = roundErr.Error()
					} else if resp.Error != nil {
						got = resp.Error.Message
					}
					if !strings.Contains(got, "bandingkan set GTID") {
						t.Errorf("error = %q, want the comparison's", got)
					}
					r.wantLocked("comparison failed")
				case row.fill != "":
					if roundErr != nil {
						t.Fatal(roundErr)
					}
					r.wantLocked(row.name)
					if path == "unlockPromote" {
						if resp.OK || resp.Error.Message != want {
							t.Errorf("unlock = %+v, want %q", resp.Error, want)
						}
					} else if ev := r.ev.lockEvent(t, 0); ev.Action != "kept" || ev.Reason != want {
						t.Errorf("lockExpired = %+v, want kept, %q", ev, want)
					}
					if got := r.d.Pins().Role(); got != "master" {
						t.Errorf("role = %q, want master (never quarantined through this list)", got)
					}
				default:
					if roundErr != nil || (path == "unlockPromote" && !resp.OK) {
						t.Fatalf("round %v, unlock %+v", roundErr, resp.Error)
					}
					if sro, ro := readOnly(t, r.db); sro || ro || pinFile(t, r.dir, mysql.LockFile) != "" {
						t.Errorf("super_read_only=%v read_only=%v, want open", sro, ro)
					}
					silent := state.Silent
					if got := strings.Contains(logged.String(), "still silent") && strings.Contains(logged.String(), unansweredKey); got != silent {
						t.Errorf("slog names the silent replica = %v, want %v: %s", got, silent, logged.String())
					}
				}
			})
		}
	}
}

// TestUnansweredNameStillUnresolved: a name recorded without an address
// that the resolver still cannot answer, in whatever way, is silent again
// on every opening path; a resolver the round's context cut short keeps
// the lock.
func TestUnansweredNameStillUnresolved(t *testing.T) {
	const key = "gone.example:3306"
	lockWith := func(t *testing.T) (*lockRig, *syncBuffer) {
		r, _, logged := unansweredRig(t)
		if err := r.d.Pins().WriteLock(mysql.PromoteLock{Nonce: rigNonce, ClaimRule: 1, Candidate: guardCandidateKey, Deadline: r.deadline,
			Unanswered: []mysql.UnansweredPeer{{Key: key}}}); err != nil {
			t.Fatal(err)
		}
		return r, logged
	}
	noReverse := func(context.Context, string) ([]string, error) { return nil, nil }
	for _, fail := range []*net.DNSError{
		{Err: "no such host", IsNotFound: true},
		{Err: "i/o timeout", IsTimeout: true},
		{Err: "server misbehaving", IsTemporary: true},
	} {
		for _, path := range []string{"guard", "unlockPromote"} {
			t.Run(path+"/"+fail.Err, func(t *testing.T) {
				r, logged := lockWith(t)
				t.Cleanup(mysql.SetResolver(func(context.Context, string) ([]net.IP, error) { return nil, fail }, noReverse))
				if path == "unlockPromote" {
					if resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate}); !resp.OK {
						t.Fatalf("unlock = %+v", resp.Error)
					}
				} else {
					r.tick(0)
					r.tick(lockGrace)
				}
				if sro, ro := readOnly(t, r.db); sro || ro || pinFile(t, r.dir, mysql.LockFile) != "" {
					t.Errorf("super_read_only=%v read_only=%v, want open", sro, ro)
				}
				for _, want := range []string{"still silent", key, "name_not_resolved"} {
					if !strings.Contains(logged.String(), want) {
						t.Errorf("slog lacks %q: %s", want, logged.String())
					}
				}
			})
		}
	}
	t.Run("context ended", func(t *testing.T) {
		r, _ := lockWith(t)
		t.Cleanup(mysql.SetResolver(func(ctx context.Context, _ string) ([]net.IP, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}, noReverse))
		r.tick(0)
		// The resolver outlasts the round: its own bound is the peer timeout.
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := r.d.GuardTick(ctx, r.deadline.Add(lockGrace)); err != nil {
			t.Fatal(err)
		}
		r.wantLocked("context ended during the lookup")
		if ev := r.ev.lockEvent(t, 0); ev.Action != "kept" || !strings.Contains(ev.Reason, "waktu pemeriksaan habis") {
			t.Errorf("lockExpired = %+v", ev)
		}
	})
}

func TestUnansweredSignHeld(t *testing.T) {
	r, ro, _ := unansweredRig(t)
	t.Cleanup(mysql.SetReadPeerSign(func(_ context.Context, c proto.PeerCred, _ time.Duration, _ string) mysql.PeerState {
		st := ro
		if net.JoinHostPort(c.Host, strconv.Itoa(c.Port)) == unansweredKey {
			st.SignHeld, st.SignHolder = true, 42
		}
		return st
	}))
	r.tick(0)
	r.tick(lockGrace)
	r.wantLocked("sign held")
	want := "replika " + unansweredKey + " (dibaca di " + unansweredKey + ") sedang membuka tulis"
	if ev := r.ev.lockEvent(t, 0); ev.Action != "kept" || !strings.Contains(ev.Reason, want) {
		t.Errorf("lockExpired = %+v, want kept, %q", ev, want)
	}
}

func TestForgetReplicaRemovesUnanswered(t *testing.T) {
	r, _, _ := unansweredRig(t)
	if err := r.d.Pins().WriteLock(mysql.PromoteLock{Nonce: rigNonce, ClaimRule: 1, Candidate: guardCandidateKey, Deadline: r.deadline,
		Unanswered: []mysql.UnansweredPeer{{Key: "10.0.0.5:3306", Addrs: []string{"10.0.0.5"}}, {Key: "10.0.0.5:3307", Addrs: []string{"10.0.0.5"}}}}); err != nil {
		t.Fatal(err)
	}
	r.peer.setAt("10.0.0.5:3306", mysql.PeerState{Reachable: true, GTIDExecuted: r.uuid + ":1-3"})
	r.tick(0)
	r.tick(lockGrace)
	r.wantLocked("writable")
	if n, err := r.d.Pins().ForgetLockHost("10.0.0.5"); n != 2 || err != nil {
		t.Fatalf("ForgetLockHost = %d, %v; want 2", n, err)
	}
	r.tick(lockGrace + time.Minute)
	if sro, ro := readOnly(t, r.db); sro || ro {
		t.Errorf("after forget-replica: super_read_only=%v read_only=%v, want open", sro, ro)
	}
}

// TestUnansweredReadsInParallel: the most pairs a lock can hold, all silent,
// are read within one guard round and the master opens in it; a pair not
// read before the round's context ended keeps the lock for that round only.
func TestUnansweredReadsInParallel(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	var list []mysql.UnansweredPeer
	for i := range 64 {
		a := "10.2.0." + strconv.Itoa(i+1)
		list = append(list, mysql.UnansweredPeer{Key: a + ":3306", Addrs: []string{a}})
	}
	if err := r.d.Pins().WriteLock(mysql.PromoteLock{Nonce: rigNonce, ClaimRule: 1, Candidate: guardCandidateKey, Deadline: r.deadline,
		Unanswered: list}); err != nil {
		t.Fatal(err)
	}
	ro := mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: r.uuid + ":1-3"}
	var hang bool
	t.Cleanup(mysql.SetReadPeer(func(ctx context.Context, c proto.PeerCred, timeout time.Duration) mysql.PeerState {
		if c.Host == guardCandidate.Host {
			return ro
		}
		if hang {
			<-ctx.Done()
			return silentPeer
		}
		select {
		case <-time.After(timeout):
		case <-ctx.Done():
		}
		return silentPeer
	}))
	round := func(after, budget time.Duration) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), budget)
		defer cancel()
		if err := r.d.GuardTick(ctx, r.deadline.Add(after)); err != nil {
			t.Fatal(err)
		}
	}
	r.tick(0)
	hang = true
	round(lockGrace, 8*time.Second)
	r.wantLocked("context ended before the pairs were read")
	if ev := r.ev.lockEvent(t, 0); !strings.Contains(ev.Reason, "waktu pemeriksaan habis") {
		t.Errorf("lockExpired = %+v", ev)
	}
	hang = false
	// The monitor's budget of one round.
	start := time.Now()
	round(lockGrace+time.Minute, 30*time.Second)
	if sro, ro := readOnly(t, r.db); sro || ro {
		t.Errorf("super_read_only=%v read_only=%v after %v, want open in that round", sro, ro, time.Since(start))
	}
}

func TestOldLockFileWithoutUnanswered(t *testing.T) {
	dir := pinDir(t, "master", "")
	old := `{"candidate":"10.9.9.9:3306","deadline":"2026-11-06T12:00:00Z","readable":["10.0.0.3:3306"]}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, mysql.LockFile), []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	p, _ := mysql.LoadPins(dir)
	l, ok, err := p.ReadLock()
	if !ok || err != nil || l.Unanswered != nil || len(l.Readable) != 1 {
		t.Fatalf("ReadLock of an old file = %+v, %v, %v", l, ok, err)
	}
}

func TestLockFileRoundTripUnanswered(t *testing.T) {
	dir := pinDir(t, "master", "")
	p, _ := mysql.LoadPins(dir)
	in := mysql.PromoteLock{Candidate: "10.9.9.9:3306", Deadline: time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC),
		Unanswered: []mysql.UnansweredPeer{{Key: "10.0.0.5:3306", Addrs: []string{"10.0.0.5"}}, {Key: "gone.example:3306"}}}
	if err := p.WriteLock(in); err != nil {
		t.Fatal(err)
	}
	if got := pinFile(t, dir, mysql.LockFile); !strings.Contains(got, `"unanswered":[{"key":"10.0.0.5:3306","addrs":["10.0.0.5"]},{"key":"gone.example:3306"}]`) {
		t.Errorf("lock file = %s", got)
	}
	l, ok, err := p.ReadLock()
	if !ok || err != nil || !reflect.DeepEqual(l.Unanswered, in.Unanswered) {
		t.Fatalf("ReadLock = %+v, %v, %v", l.Unanswered, ok, err)
	}
	bad := `{"candidate":"10.9.9.9:3306","deadline":"2026-11-06T12:00:00Z","unanswered":[{"key":"a:1","addrs":["not-an-ip"]}]}`
	if err := os.WriteFile(filepath.Join(dir, mysql.LockFile), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.ReadLock(); err == nil {
		t.Error("a lock file with a bad address was trusted")
	}
}

// TestUnansweredSilence: only a read that was dialled and met the network's
// silence is Silent.
func TestUnansweredSilence(t *testing.T) {
	c := proto.PeerCred{Host: "10.0.0.5", Port: 3306}
	dialErr := func(e error) error {
		return &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", e)}
	}
	for _, tc := range []struct {
		name            string
		err             error
		dialed          bool
		silent, refused bool
	}{
		{"refused", dialErr(syscall.ECONNREFUSED), true, true, true},
		{"no route", dialErr(syscall.EHOSTUNREACH), true, true, false},
		{"timeout", context.DeadlineExceeded, true, true, false},
		{"no file descriptor", dialErr(syscall.EMFILE), true, false, false},
		{"firewall here", dialErr(syscall.EPERM), true, false, false},
		{"refused before dialling", mysql.ErrUnverifiedPeerRead, false, false, false},
		{"unreadable CA file", errors.New("berkas CA tidak berisi sertifikat"), false, false, false},
	} {
		st := mysql.PeerFailState(c, tc.err, tc.dialed)
		if st.Silent != tc.silent || st.Refused != tc.refused {
			t.Errorf("%s: Silent=%v Refused=%v, want %v %v (%+v)", tc.name, st.Silent, st.Refused, tc.silent, tc.refused, st)
		}
	}
}

// keptReasons are the reasons of the kept events sent so far.
func (r *lockRig) keptReasons() []string {
	r.t.Helper()
	var out []string
	for i := range r.ev.all() {
		out = append(out, r.ev.lockEvent(r.t, i).Reason)
	}
	return out
}

// TestUnansweredKeepWaitsRecheck: a lock kept for a silent replica is read
// again after lockRecheck, not at the next round, and the grace stays: the
// read that finds the replica clear opens the master.
func TestUnansweredKeepWaitsRecheck(t *testing.T) {
	refusedLogin := mysql.PeerState{Err: "Error 1045", Answered: true, ErrNumber: 1045, Cause: "galat MySQL 1045"}
	for _, path := range []string{"guard", "under the sign"} {
		t.Run(path, func(t *testing.T) {
			r, ro, _ := unansweredRig(t)
			var signReads atomic.Int32
			var clear atomic.Bool
			if path == "guard" {
				r.peer.setAt(unansweredKey, refusedLogin)
			} else {
				t.Cleanup(mysql.SetReadPeerSign(func(_ context.Context, c proto.PeerCred, _ time.Duration, _ string) mysql.PeerState {
					signReads.Add(1)
					if net.JoinHostPort(c.Host, strconv.Itoa(c.Port)) == unansweredKey && !clear.Load() {
						return refusedLogin
					}
					return ro
				}))
			}
			reads := func() int { return r.peer.count() + int(signReads.Load()) }
			r.tick(0)
			r.tick(lockGrace)
			r.wantLocked("login refused")
			n := reads()
			r.tick(lockGrace + 5*time.Second)
			r.tick(lockGrace + mysql.LockRecheck - time.Second)
			if got := reads(); got != n {
				t.Errorf("%d reads before lockRecheck passed, want none", got-n)
			}
			r.peer.setAt(unansweredKey, ro)
			clear.Store(true)
			r.tick(lockGrace + mysql.LockRecheck)
			if sro, rdo := readOnly(t, r.db); sro || rdo {
				t.Errorf("super_read_only=%v read_only=%v at lockRecheck, want open", sro, rdo)
			}
		})
	}
}

// TestUnansweredAllBlockingNamed: every replica that keeps the lock is in
// the reason, the worst first, and in the log; a list too long is cut and
// says how many writable ones it left out.
func TestUnansweredAllBlockingNamed(t *testing.T) {
	const head = "master tetap terkunci: server %s tidak menjawab saat kunci dipasang dan sekarang %s. Pastikan server itu tidak " +
		"menerima tulisan aplikasi. Bila server itu bukan lagi replika master ini, jalankan di master ini: sudo dbpanel agent " +
		"forget-replica %s. Bila Anda sudah memastikan tidak ada master lain, jalankan: sudo dbpanel agent unlock-master"
	const others = ". Server lain yang tidak menjawab saat kunci dipasang dan juga menahan kunci: %s. Pastikan semuanya tidak " +
		"menerima tulisan aplikasi sebelum menjalankan unlock-master"
	refusedLogin := mysql.PeerState{Err: "Error 1045", Answered: true, ErrNumber: 1045, Cause: "galat MySQL 1045"}
	cert := mysql.PeerState{Err: "x509", Answered: true, CertRefused: true}
	writable := mysql.PeerState{Reachable: true, GTIDExecuted: thirdServerSet}
	mixed := map[string]mysql.PeerState{"10.0.0.5": refusedLogin, "10.0.0.6": silentPeer, "10.0.0.7": cert, "10.0.0.9": writable}
	many := map[string]mysql.PeerState{}
	for i := range 8 {
		many["10.0.1."+strconv.Itoa(i+1)] = writable
	}
	var listed []string
	for i := 2; i <= 6; i++ {
		listed = append(listed, "10.0.1."+strconv.Itoa(i)+":3306 (bisa ditulis)")
	}
	cases := []struct {
		name   string
		states map[string]mysql.PeerState
		want   string
		logged []string
	}{
		{"mixed", mixed,
			fmt.Sprintf(head, "10.0.0.9:3306", "bisa ditulis", "10.0.0.9") + fmt.Sprintf(others,
				"10.0.0.5:3306 (menolak login pemeriksaan), 10.0.0.7:3306 (memakai sertifikat yang tidak dikenal)"),
			[]string{"10.0.0.9:3306: bisa ditulis", "10.0.0.5:3306: menolak login pemeriksaan", "10.0.0.7:3306: memakai sertifikat"}},
		{"too many", many,
			fmt.Sprintf(head, "10.0.1.1:3306", "bisa ditulis", "10.0.1.1") + fmt.Sprintf(others, strings.Join(listed, ", ")+
				", dan 2 lainnya (2 server yang tidak disebut bisa ditulis; daftar lengkap ada di log agent)"),
			[]string{"10.0.1.7:3306: bisa ditulis", "10.0.1.8:3306: bisa ditulis"}},
	}
	for _, c := range cases {
		for _, path := range []string{"guard", "unlockPromote", "under the sign"} {
			t.Run(c.name+"/"+path, func(t *testing.T) {
				r, ro, logged := unansweredRig(t)
				var list []mysql.UnansweredPeer
				for h := range c.states {
					list = append(list, mysql.UnansweredPeer{Key: h + ":3306", Addrs: []string{h}})
				}
				slices.SortFunc(list, func(a, b mysql.UnansweredPeer) int { return strings.Compare(a.Key, b.Key) })
				if err := r.d.Pins().WriteLock(mysql.PromoteLock{Nonce: rigNonce, ClaimRule: 1, Candidate: guardCandidateKey,
					Deadline: r.deadline, Unanswered: list}); err != nil {
					t.Fatal(err)
				}
				if path == "under the sign" {
					t.Cleanup(mysql.SetReadPeerSign(func(_ context.Context, p proto.PeerCred, _ time.Duration, _ string) mysql.PeerState {
						if st, ok := c.states[p.Host]; ok {
							return st
						}
						return ro
					}))
				} else {
					for h, st := range c.states {
						r.peer.setAt(h+":3306", st)
					}
				}
				got := ""
				if path == "unlockPromote" {
					if resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate}); !resp.OK {
						got = resp.Error.Message
					}
				} else {
					r.tick(0)
					r.tick(lockGrace)
					got = r.ev.lockEvent(t, 0).Reason
				}
				r.wantLocked(c.name)
				if got != c.want {
					t.Errorf("reason = %q\nwant %q", got, c.want)
				}
				for _, want := range c.logged {
					if !strings.Contains(logged.String(), want) {
						t.Errorf("log lacks %q: %s", want, logged.String())
					}
				}
			})
		}
	}
}

// TestUnansweredErrorTextNotNewReport: what makes a kept report new is the
// replica and the kind of verdict, not the text of its error.
func TestUnansweredErrorTextNotNewReport(t *testing.T) {
	reset := func(port string) mysql.PeerState {
		e := "read tcp 10.0.0.1:" + port + "->10.9.9.7:3306: read: connection reset by peer"
		return mysql.PeerState{Err: e, Answered: true, Cause: e}
	}
	r, _, _ := unansweredRig(t)
	r.peer.setAt(unansweredKey, reset("43210"))
	r.tick(0)
	r.tick(lockGrace)
	r.peer.setAt(unansweredKey, reset("43211"))
	r.tick(lockGrace + mysql.LockRecheck)
	if got := r.keptReasons(); len(got) != 1 {
		t.Fatalf("%d kept events after a changed error text, want 1: %q", len(got), got)
	}
	r.peer.setAt(unansweredKey, mysql.PeerState{Reachable: true, GTIDExecuted: r.uuid + ":1-3"})
	r.tick(lockGrace + 2*mysql.LockRecheck)
	if got := r.keptReasons(); len(got) != 2 || !strings.Contains(got[1], "bisa ditulis") {
		t.Errorf("kept events after a changed verdict = %q, want a second, writable", got)
	}
}

// TestKeptTailsNameSilentServers: a kept reason that says the master will
// open itself also says that a replica silent at the lock can still hold it.
func TestKeptTailsNameSilentServers(t *testing.T) {
	const cond = "; itu pun hanya bila tidak ada server yang tidak menjawab saat kunci dipasang yang masih menahan kunci"
	appsLocked := func(set string) mysql.PeerState {
		return mysql.PeerState{Reachable: true, ReadOnly: true, GTIDExecuted: set}
	}
	cases := []struct {
		name  string
		setup func(*lockRig)
		want  string
	}{
		{"candidate locked for applications", func(r *lockRig) { r.peer.set(appsLocked(r.uuid + ":1-3")) },
			"sejak kunci dipasang" + cond + ". Bila halaman Pekerjaan"},
		{"listed locked for applications", func(r *lockRig) { r.peer.setAt(listedWritableKey, appsLocked(r.uuid+":1-3")) },
			"pada pemeriksaan berikutnya (tiap menit)" + cond},
		{"listed writable, nothing own", func(r *lockRig) {
			r.noOwnTx()
			r.peer.set(mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: thirdServerSet})
			r.peer.setAt(listedWritableKey, listedWritable)
		}, "pada pemeriksaan berikutnya (tiap menit)" + cond},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, _, _ := unansweredRig(t)
			if err := r.d.Pins().WriteLock(mysql.PromoteLock{Nonce: rigNonce, ClaimRule: 1, Candidate: guardCandidateKey,
				Deadline: r.deadline, Readable: []string{listedWritableKey},
				Unanswered: []mysql.UnansweredPeer{{Key: "10.0.0.5:3306", Addrs: []string{"10.0.0.5"}}}}); err != nil {
				t.Fatal(err)
			}
			c.setup(r)
			r.tick(0)
			r.tick(lockGrace)
			if got := r.ev.lockEvent(t, 0).Reason; !strings.Contains(got, c.want) {
				t.Errorf("reason = %q\nwant it to hold %q", got, c.want)
			}
		})
	}
}
