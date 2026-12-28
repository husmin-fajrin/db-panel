package mysql_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The listed replica of these tests: writable, holding transactions of a
// third server only.
const (
	listedWritableKey  = "10.9.9.7:3306"
	listedWritableHead = "replika " + listedWritableKey + " terbaca bisa ditulis, dan master ini belum memuat transaksi sendiri, " +
		"jadi tidak bisa dipastikan replika itu bukan master baru; "
	listedWritableMid = "Bila replika itu menjadi master lewat promote darurat, biarkan master ini terkunci dan karantina di server ini " +
		"dengan: sudo dbpanel agent set-role quarantined. Bila bukan, kunci penuh replika itu (\"Kunci kembali\" di halaman replikanya " +
		"bila terdaftar di panel), atau, bila server itu sudah tidak dipakai, hapus dari daftar di server ini dengan: " +
		"sudo dbpanel agent forget-replica 10.9.9.7"
	// P312 (guard) and P313 (mysql.unlockPromote), with the host filled in.
	listedWritableP312 = listedWritableHead + "kunci dipertahankan. " + listedWritableMid +
		"; sesudah itu master ini membuka kuncinya sendiri pada pemeriksaan berikutnya (tiap menit)"
	listedWritableP313 = listedWritableHead + "kunci tidak dibuka. " + listedWritableMid +
		`; sesudah itu tekan "Buka kunci promote" lagi`
)

// thirdServerSet is what a master that was a replica holds: transactions of
// the server it followed, none of its own.
const thirdServerSet = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee:1-9"

var listedWritable = mysql.PeerState{Reachable: true, GTIDExecuted: thirdServerSet}

// noOwnTx makes the rig's master a server that holds no transaction of its
// own (the rig gives it nine), and its candidate a replica with the set the
// candidate checks accept.
func (r *lockRig) noOwnTx() {
	r.t.Helper()
	execAll(r.t, r.db, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF", resetStatement(r.t, r.db),
		"SET GLOBAL gtid_purged = '"+thirdServerSet+"'", "SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON")
	if set := strings.TrimSpace(gtidExecuted(r.t, r.db)); set != thirdServerSet {
		r.t.Fatalf("master gtid_executed = %q after RESET MASTER, want %q", set, thirdServerSet)
	}
}

func (r *lockRig) listedRig(st mysql.PeerState) {
	r.t.Helper()
	candSet := r.uuid + ":1-3"
	if strings.Contains(gtidExecuted(r.t, r.db), thirdServerSet) && !strings.Contains(gtidExecuted(r.t, r.db), r.uuid) {
		candSet = thirdServerSet
	}
	if err := r.d.Pins().WriteLock(mysql.PromoteLock{Nonce: rigNonce, ClaimRule: 1, Candidate: guardCandidateKey, Deadline: r.deadline, Readable: []string{listedWritableKey}}); err != nil {
		r.t.Fatal(err)
	}
	r.peer.set(mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: candSet})
	r.peer.setAt(listedWritableKey, st)
}

// TestListedWritableNoOwnTxKeepsLockP312 (AG-4): a listed replica read
// writable while the master holds no transaction of its own is not proved
// a non-master: the guard keeps the lock with P312, every round, and opens
// only once the replica reads locked fully.
func TestListedWritableNoOwnTxKeepsLockP312(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	r.noOwnTx()
	r.listedRig(listedWritable)
	r.tick(0)
	r.tick(time.Minute)
	r.tick(2 * time.Minute)
	r.wantLocked("writable listed replica, master without transactions of its own")
	r.wantEvents(proto.EventLockExpired)
	if m := r.ev.payload(t, 0); m["action"] != "kept" || m["reason"] != listedWritableP312 {
		t.Errorf("kept event = %v\nwant reason %q", m, listedWritableP312)
	}
	if got := pinFile(t, r.dir, mysql.RoleFile); got != "master" {
		t.Errorf("role = %q, want master (kept, not quarantined)", got)
	}
	if got := pinFile(t, r.dir, mysql.LockFile); got == "" {
		t.Error("lock file gone, want it kept")
	}
	// Locked fully (or forgotten): the master opens on the next round.
	r.peer.setAt(listedWritableKey, mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true, GTIDExecuted: listedWritable.GTIDExecuted})
	r.tick(3 * time.Minute)
	if sro, ro := readOnly(t, r.db); sro || ro {
		t.Errorf("replica locked fully: super_read_only=%v read_only=%v, want both OFF", sro, ro)
	}
}

// TestUnlockPromoteListedWritableP313: the same state refuses
// mysql.unlockPromote with P313 and leaves the lock.
func TestUnlockPromoteListedWritableP313(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	r.noOwnTx()
	r.listedRig(listedWritable)
	resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate})
	wantRefusalText(t, "unlockPromote", resp, listedWritableP313)
	r.wantLocked("unlock refused on a writable listed replica")
	if got := pinFile(t, r.dir, mysql.RoleFile); got != "master" {
		t.Errorf("role = %q, want master", got)
	}
	if got := pinFile(t, r.dir, mysql.LockFile); got == "" {
		t.Error("lock file gone, want it kept")
	}
}

// TestListedWritableWithOwnTxUnchanged: a master that holds transactions of
// its own reads a writable listed replica without them as before: not a
// successor, the master opens (guard and unlock); with them, quarantine.
func TestListedWritableWithOwnTxUnchanged(t *testing.T) {
	const uuid = "11111111-2222-3333-4444-555555555555"
	st := mysql.PeerState{Reachable: true, GTIDExecuted: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee:1-9"}
	peer := &fakePeer{}
	peer.setAt(listedWritableKey, st)
	restore := mysql.SetReadPeer(peer.read)
	_, writable, appsLocked, noOwn := mysql.ReadListed(t.Context(), guardCandidate, []string{listedWritableKey}, nil, uuid, true)
	if writable != "" || len(appsLocked) != 0 || len(noOwn) != 0 {
		t.Errorf("own transactions: writable %q, apps-locked %v, no-own %v; want none", writable, appsLocked, noOwn)
	}
	_, writable, appsLocked, noOwn = mysql.ReadListed(t.Context(), guardCandidate, []string{listedWritableKey}, nil, uuid, false)
	restore()
	if writable != "" || len(appsLocked) != 0 || len(noOwn) != 1 || noOwn[0] != listedWritableKey {
		t.Errorf("no own transactions: writable %q, apps-locked %v, no-own %v; want only the no-own list", writable, appsLocked, noOwn)
	}

	r := newLockRig(t, guardCandidateKey) // nine transactions of its own
	r.listedRig(listedWritable)
	r.tick(0)
	r.tick(time.Minute)
	if sro, ro := readOnly(t, r.db); sro || ro {
		t.Errorf("guard: super_read_only=%v read_only=%v, want both OFF", sro, ro)
	}
	r.wantEvents(proto.EventLockExpired)
	if a := r.ev.payload(t, 0)["action"]; a != "unlocked" {
		t.Errorf("lockExpired action = %q, want unlocked", a)
	}

	u := newLockRig(t, guardCandidateKey)
	u.listedRig(listedWritable)
	if resp := u.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate}); !resp.OK {
		t.Errorf("unlockPromote = %+v, want it to open", resp.Error)
	}
}

// TestOwnTxReadFailureKeepsLock (C12-M2, plan Review Focus 2): when the read
// of the master's own gtid_executed fails, "no own transactions" is never
// assumed. The guard keeps the lock (an error, the master stays locked) and
// mysql.unlockPromote refuses; once the read works again both open.
func TestOwnTxReadFailureKeepsLock(t *testing.T) {
	failing := errors.New("baca gtid_executed master: koneksi terputus")
	t.Run("guard", func(t *testing.T) {
		r := newLockRig(t, guardCandidateKey)
		r.peer.set(mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: r.uuid + ":1-3"})
		restore := mysql.SetMasterOwnTxRead(func(context.Context) error { return failing })
		defer restore()
		for _, after := range []time.Duration{0, time.Minute, 2 * time.Minute} {
			err := r.d.GuardTick(context.Background(), r.deadline.Add(after))
			if after > 0 && (err == nil || !strings.Contains(err.Error(), failing.Error())) {
				t.Fatalf("GuardTick(+%v) = %v; want the read's error", after, err)
			}
			r.wantLocked("own-transactions read failing")
		}
		restore()
		r.tick(3 * time.Minute)
		if sro, ro := readOnly(t, r.db); sro || ro {
			t.Errorf("read working again: super_read_only=%v read_only=%v, want both OFF", sro, ro)
		}
	})
	t.Run("unlockPromote", func(t *testing.T) {
		r := newLockRig(t, guardCandidateKey)
		r.peer.set(mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: r.uuid + ":1-3"})
		restore := mysql.SetMasterOwnTxRead(func(context.Context) error { return failing })
		defer restore()
		resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate})
		if resp.OK || resp.Error == nil || !strings.Contains(resp.Error.Message, failing.Error()) {
			t.Fatalf("unlockPromote = %+v; want refused with the read's error", resp)
		}
		r.wantLocked("unlock refused while the own-transactions read fails")
		restore()
		if resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate}); !resp.OK {
			t.Fatalf("unlockPromote with the read working = %+v", resp.Error)
		}
	})
}
