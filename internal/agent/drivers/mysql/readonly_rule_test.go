package mysql_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestPromoteRerunOnMixCandidateFinishesOpening: a promote whose first
// write-opening statement (SET PERSIST read_only = OFF) was applied and
// whose second was not, followed by a MySQL restart over an option file
// with both flags ON, leaves read_only OFF with super_read_only ON, which
// every account writes to (readonly_mix_test.go). Run again after the old
// master's lock has run out, the promote resumes: it does not verify again,
// roll back or start replication; it sends the second statement and ends
// as a resumed promote, both flags OFF running and stored.
func TestPromoteRerunOnMixCandidateFinishesOpening(t *testing.T) {
	r := newPromoteRig(t)
	logVersion(t, r.replica)
	writeOF(t, r.replica)
	at := time.Now().UTC().Truncate(time.Second)
	if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromotePlanned, OldSource: r.source, At: at}); err != nil {
		t.Fatal(err)
	}
	// The earlier run: STOP REPLICA, then the first statement only, with
	// nothing else of the flags stored (as readonly_mix_test.go has it).
	execAll(t, r.rdb, "STOP REPLICA", "RESET PERSIST IF EXISTS super_read_only", "RESET PERSIST IF EXISTS read_only",
		"SET PERSIST read_only = OFF")
	r.rdb.Close()
	if s := restarted(t, r.replica); s.running() != (runFlags{SRO: true}) {
		t.Fatalf("after the restart: %s, want running OFF/ON", s)
	}
	r.rdb = rootDB(t, r.replica)

	// The old master reads locked, but its lock has run out: a verified
	// run would refuse on the lock margin and roll back.
	peer := &fakePeer{}
	peer.set(mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true, GTIDExecuted: gtidExecuted(t, r.mdb)})
	t.Cleanup(mysql.SetReadPeer(peer.read))
	t.Cleanup(mysql.SetProbePeer(func(_ context.Context, _ string, _ int, _ time.Duration) error {
		t.Error("the rerun probed the old master")
		return nil
	}))
	p := r.params(proto.PromotePlanned)
	none := 0
	p.LockRemainingSec = &none
	d := r.run(p)
	if !d.OK {
		t.Fatalf("rerun on the mix = %q; want a resumed promote", d.Error)
	}
	res := promoteResult(t, d)
	if !res.Resumed || res.Mode != proto.PromotePlanned {
		t.Errorf("result = %+v; want resumed as planned", res)
	}
	if n := peer.count(); n != 0 {
		t.Errorf("the rerun read the old master %d times; a resume does not verify again", n)
	}
	wantFlags(t, r.replica, "after the rerun", runFlags{})
	r.wantPromoted(res, proto.PromotePlanned)
	if n := count(t, r.rdb, "SELECT COUNT(*) FROM performance_schema.replication_applier_status WHERE SERVICE_STATE = 'ON'"); n != 0 {
		t.Errorf("replication applier running after the rerun (%d)", n)
	}
	r.ev.mu.Lock()
	logs := strings.Join(r.ev.logs, "\n")
	r.ev.mu.Unlock()
	if strings.Contains(logs, "replikasi dijalankan kembali") {
		t.Errorf("the rerun rolled back:\n%s", logs)
	}
	if !strings.Contains(logs, "pembukaan tulis diselesaikan") {
		t.Errorf("job log does not say the opening was finished:\n%s", logs)
	}
}

// TestGuardDoesNotOpenMasterForMixCandidate: at the deadline, and past the
// grace, a candidate with read_only OFF and super_read_only ON (every
// account writes there) is not taken for a replica: the old master is not
// opened; holding this server's transactions, the candidate is taken for
// promoted, as one with both flags off is, and this server quarantines
// itself under it, still read-only.
func TestGuardDoesNotOpenMasterForMixCandidate(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	r.peer.set(mysql.PeerState{Reachable: true, ReadOnly: false, SuperReadOnly: true, GTIDExecuted: r.uuid + ":1-3"})
	for _, after := range []time.Duration{0, lockGrace, 2 * lockGrace, time.Hour} {
		r.tick(after)
		if sro, ro := readOnly(t, r.db); !sro || !ro {
			t.Fatalf("+%v: the master was opened (super_read_only=%v read_only=%v) beside a candidate every account writes to", after, sro, ro)
		}
	}
	if persisted(t, r.db, "super_read_only") != "ON" || persisted(t, r.db, "read_only") != "ON" {
		t.Errorf("persisted super_read_only=%q read_only=%q, want ON, ON",
			persisted(t, r.db, "super_read_only"), persisted(t, r.db, "read_only"))
	}
	if role, src := pinFile(t, r.dir, mysql.RoleFile), pinFile(t, r.dir, mysql.SourceFile); role != "quarantined" || src != guardCandidateKey {
		t.Errorf("pins = %q, %q; want quarantined under %s, as for a promoted candidate", role, src, guardCandidateKey)
	}
	for _, ev := range r.ev.all() {
		if ev.Type == proto.EventLockExpired && strings.Contains(string(ev.Payload), "unlocked") {
			t.Errorf("guard reported the master unlocked: %s", ev.Payload)
		}
	}
	r.wantEvents(proto.EventQuarantined)
}

// replState is the replication channel's receiver and applier state.
func replState(t *testing.T, db *sql.DB) string {
	t.Helper()
	var io, applier string
	if err := db.QueryRow(`SELECT c.SERVICE_STATE, a.SERVICE_STATE FROM performance_schema.replication_connection_status c
		JOIN performance_schema.replication_applier_status a USING (CHANNEL_NAME) WHERE CHANNEL_NAME = ''`).Scan(&io, &applier); err != nil {
		t.Fatal(err)
	}
	return "receiver " + io + ", applier " + applier
}

// replStateAfterStart is replState for comparing with want after a run that
// may have started replication again: START REPLICA returns before the
// receiver has made its connection, whose verified TLS handshake a read right
// after it can still see as CONNECTING. Only that state is waited out.
func replStateAfterStart(t *testing.T, db *sql.DB, want string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		got := replState(t, db)
		if got == want || !strings.HasPrefix(got, "receiver CONNECTING,") || time.Now().After(deadline) {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestPromoteRerunOnAppsLockedCandidateRefusesUntouched: a promote run
// that finds this server with read_only ON and super_read_only OFF (an
// earlier run may have opened writes and a restart brought read_only
// back, or a load lifted super_read_only) refuses before anything: the
// flags, the promoting marker and replication stay as they were, and the
// refusal says what was read and to lock the server fully first.
func TestPromoteRerunOnAppsLockedCandidateRefusesUntouched(t *testing.T) {
	r := newPromoteRig(t)
	at := time.Now().UTC().Truncate(time.Second)
	if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromotePlanned, OldSource: r.source, At: at}); err != nil {
		t.Fatal(err)
	}
	execAll(t, r.rdb, "SET PERSIST super_read_only = OFF")
	flagsBefore := readFlags(t, r.replica)
	if flagsBefore.running() != (runFlags{RO: true}) {
		t.Fatalf("before the rerun: %s, want running ON/OFF", flagsBefore)
	}
	markerBefore := pinFile(t, r.dir, mysql.PromotingFile)
	replBefore := replState(t, r.rdb)

	// The old master reads locked, its lock has run out: the verified path
	// would refuse on the lock margin and roll back.
	peer := &fakePeer{}
	peer.set(mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true, GTIDExecuted: gtidExecuted(t, r.mdb)})
	t.Cleanup(mysql.SetReadPeer(peer.read))
	p := r.params(proto.PromotePlanned)
	none := 0
	p.LockRemainingSec = &none
	resp := r.dispatch("mysql.promote", p)
	if !resp.OK {
		t.Fatalf("mysql.promote = %+v; want a job started (a refusal inside the job, not an unknown command)", resp.Error)
	}
	var started proto.StartedJob
	if err := json.Unmarshal(resp.Result, &started); err != nil || started.JobID == "" {
		t.Fatalf("mysql.promote result %s: %v", resp.Result, err)
	}
	var d proto.JobDone
	select {
	case d = <-r.ev.done:
		mysql.SkipIfLegacyRefused(t, d.Error)
	case <-time.After(5 * time.Minute):
		t.Fatal("promote did not finish")
	}
	if d.OK {
		t.Fatal("promote on read_only ON, super_read_only OFF succeeded; want refused")
	}
	for _, part := range []string{"read_only=ON, super_read_only=OFF", "tidak ada yang diubah", "Kunci kembali", "ulangi promote"} {
		if !strings.Contains(d.Error, part) {
			t.Errorf("refusal %q does not hold %q", d.Error, part)
		}
	}
	// The one read the refusal needs: what this server holds that the old
	// master lacks (nothing here, so relocking is safe).
	if n := peer.count(); n != 1 {
		t.Errorf("the refused run read the old master %d times, want 1", n)
	}
	if got := readFlags(t, r.replica); got != flagsBefore {
		t.Errorf("flags after the refusal: %s, before %s", got, flagsBefore)
	}
	if got := pinFile(t, r.dir, mysql.PromotingFile); got != markerBefore {
		t.Errorf("marker after the refusal = %q, before %q", got, markerBefore)
	}
	time.Sleep(time.Second)
	if got := replState(t, r.rdb); got != replBefore {
		t.Errorf("replication after the refusal: %s, before %s", got, replBefore)
	}
	if got := pinFile(t, r.dir, mysql.RoleFile); got != "replica" {
		t.Errorf("role pin = %q, want replica", got)
	}
}

// TestGuardOpensAfterAppsLockedCandidateIsLockedAgain: a candidate, or a
// listed replica, read with read_only ON and super_read_only OFF keeps the
// old master locked, and the unlock refusal says so, naming that server
// and the way out. Once it reads both ON, the guard opens the master by
// itself: for the candidate after the grace (two read-only reads, as
// always), for a listed replica at its next read.
func TestGuardOpensAfterAppsLockedCandidateIsLockedAgain(t *testing.T) {
	locked := mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true}
	appsLocked := mysql.PeerState{Reachable: true, ReadOnly: true}
	unlock := func(r *lockRig) proto.Response {
		return r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate})
	}
	wantOpen := func(r *lockRig, when string) {
		t.Helper()
		if sro, ro := readOnly(t, r.db); sro || ro {
			t.Errorf("%s: super_read_only=%v read_only=%v, want the master opened", when, sro, ro)
		}
		if got := pinFile(t, r.dir, mysql.LockFile); got != "" {
			t.Errorf("%s: lock file = %q", when, got)
		}
	}

	t.Run("candidate", func(t *testing.T) {
		r := newLockRig(t, guardCandidateKey)
		st := appsLocked
		st.GTIDExecuted = r.uuid + ":1-3"
		r.peer.set(st)
		r.tick(0)
		r.tick(lockGrace)
		r.wantLocked("candidate read_only ON, super_read_only OFF")
		ev := r.ev.lockEvent(t, 0)
		if ev.Action != "kept" || !strings.Contains(ev.Reason, "read_only=ON, super_read_only=OFF") ||
			!strings.Contains(ev.Reason, guardCandidateKey) || !strings.Contains(ev.Reason, "Kunci kembali") {
			t.Errorf("kept event = %+v", ev)
		}
		resp := unlock(r)
		wantRefused(t, "unlock on an apps-locked candidate", resp, guardCandidateKey, "read_only=ON, super_read_only=OFF",
			"aplikasi biasa tidak bisa menulis", "Kunci kembali")
		if resp.Error != nil && strings.Contains(resp.Error.Message, "mungkin sudah menjadi master") {
			t.Errorf("unlock refusal calls the apps-locked candidate a possible master: %s", resp.Error.Message)
		}
		r.wantLocked("after the refused unlock")

		st.SuperReadOnly = true
		r.peer.set(st)
		r.tick(lockGrace + mysql.LockRecheck)
		r.wantLocked("candidate locked again: the grace starts")
		r.tick(lockGrace + mysql.LockRecheck + lockGrace)
		wantOpen(r, "a grace after the candidate read both ON")
	})

	t.Run("listed replica", func(t *testing.T) {
		r := newLockRig(t, guardCandidateKey)
		const a = "10.9.9.7:3306"
		if err := r.d.Pins().WriteLock(mysql.PromoteLock{Nonce: rigNonce, ClaimRule: 1, Candidate: guardCandidateKey, Deadline: r.deadline, Readable: []string{a}}); err != nil {
			t.Fatal(err)
		}
		r.d.ArmGuard(guardCandidate)
		cand := locked
		cand.GTIDExecuted = r.uuid + ":1-3"
		r.peer.set(cand)
		st := appsLocked
		st.GTIDExecuted = r.uuid + ":1-3"
		r.peer.setAt(a, st)
		r.tick(0)
		r.tick(lockGrace)
		r.wantLocked("listed replica read_only ON, super_read_only OFF")
		ev := r.ev.lockEvent(t, 0)
		if ev.Action != "kept" || !strings.Contains(ev.Reason, a) || !strings.Contains(ev.Reason, "read_only=ON, super_read_only=OFF") ||
			strings.Contains(ev.Reason, "kandidat") || len(ev.Hosts) != 0 {
			t.Errorf("kept event = %+v; want the replica named in the reason, not the candidate, and no unreadable hosts", ev)
		}
		resp := unlock(r)
		wantRefused(t, "unlock with an apps-locked listed replica", resp, a, "read_only=ON, super_read_only=OFF",
			"aplikasi biasa tidak bisa menulis", "Kunci kembali")
		r.wantLocked("after the refused unlock")

		st.SuperReadOnly = true
		r.peer.setAt(a, st)
		r.tick(lockGrace + mysql.LockRecheck)
		wantOpen(r, "the next read after the listed replica read both ON")
	})
}

// TestUnlockRefusalsSayWhenMasterOpensItself: mysql.unlockPromote's
// refusals for a candidate, or a listed replica, locked for applications
// only, in the state that reaches them: the panel's "Buka kunci promote"
// after a failed planned promote, usually before the lock's deadline (the
// refusals do not read the clock). They name that button, and say
// that the master's agent opens the lock by itself only after the lock's
// deadline, and only if it was not restarted since the lock was set: the
// guard does nothing before the deadline, and keeps the lock for good after
// a restart. Neither names a retry of the promote.
func TestUnlockRefusalsSayWhenMasterOpensItself(t *testing.T) {
	appsLocked := mysql.PeerState{Reachable: true, ReadOnly: true}
	unlock := func(r *lockRig) proto.Response {
		return r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate})
	}
	const relock = `"Kunci kembali" di halaman replikanya (bila server itu sedang memuat data, tunggu sampai selesai)`
	const bySelf = "Agent di server master ini membuka kuncinya sendiri hanya sesudah tenggat kunci (2026-11-06T12:00:00Z), " +
		"dan hanya bila agent itu tidak dimulai ulang sejak kunci dipasang"
	wantText := func(t *testing.T, what string, resp proto.Response, want string) {
		t.Helper()
		if resp.OK || resp.Error == nil || resp.Error.Code != proto.CodeBadParams {
			t.Fatalf("%s = %+v, want refused", what, resp)
		}
		if resp.Error.Message != want {
			t.Errorf("%s:\n%q\nwant\n%q", what, resp.Error.Message, want)
		}
	}

	t.Run("candidate", func(t *testing.T) {
		r := newLockRig(t, guardCandidateKey)
		st := appsLocked
		st.GTIDExecuted = r.uuid + ":1-3"
		r.peer.set(st)
		want := "kandidat " + guardCandidateKey + " (dibaca di " + guardCandidateKey + ") terkunci untuk aplikasi saja " +
			"(read_only=ON, super_read_only=OFF): aplikasi biasa tidak bisa menulis ke sana, tetapi akun dengan hak SUPER atau " +
			"CONNECTION_ADMIN bisa, jadi belum pasti masih replika; kunci penuh kandidat itu dulu dengan tombol " +
			strings.ReplaceAll(relock, "server itu", "kandidat itu") + `; kunci tidak dibuka. Tekan "Buka kunci promote" lagi ` +
			"sesudah kandidat itu terkunci penuh. " + bySelf
		wantText(t, "unlock on an apps-locked candidate before the deadline", unlock(r), want)
		r.wantLocked("after the refused unlock")
	})

	t.Run("listed replica", func(t *testing.T) {
		r := newLockRig(t, guardCandidateKey)
		const a = "10.9.9.7:3306"
		if err := r.d.Pins().WriteLock(mysql.PromoteLock{Nonce: rigNonce, ClaimRule: 1, Candidate: guardCandidateKey, Deadline: r.deadline, Readable: []string{a}}); err != nil {
			t.Fatal(err)
		}
		r.peer.set(mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true, GTIDExecuted: r.uuid + ":1-3"})
		st := appsLocked
		st.GTIDExecuted = r.uuid + ":1-3"
		r.peer.setAt(a, st)
		want := "replika " + a + " (terbaca saat kunci dipasang) terkunci untuk aplikasi saja (read_only=ON, " +
			"super_read_only=OFF): aplikasi biasa tidak bisa menulis ke sana, tetapi akun dengan hak SUPER atau CONNECTION_ADMIN " +
			"bisa, jadi belum pasti masih replika; kunci penuh replika itu dulu dengan tombol " +
			strings.ReplaceAll(relock, "server itu", "replika itu") + "; bila server itu tidak punya halaman replika di panel " +
			"(bukan replika yang dikelola panel), jalankan di server master ini: sudo dbpanel agent forget-replica 10.9.9.7 untuk " +
			`mengeluarkannya dari daftar; kunci tidak dibuka. Tekan "Buka kunci promote" lagi sesudah replika itu terkunci ` +
			"penuh. " + bySelf
		wantText(t, "unlock with an apps-locked listed replica before the deadline", unlock(r), want)
		r.wantLocked("after the refused unlock")
	})
}

// foreignUUID is a server_uuid no rig server has.
const foreignUUID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"

// ownAdminExit ends both texts about a candidate that holds transactions
// the locked master lacks: the exit that works, the root command, and what
// the administrator makes sure of first.
const ownAdminExit = "Hubungi administrator MySQL. Administrator membuka master ini dengan menjalankan sudo dbpanel agent " +
	"unlock-master di server master ini, hanya sesudah memastikan transaksi kandidat itu tidak diperlukan dan kandidat itu " +
	"bukan master: MySQL-nya terbaca baca-saja di server kandidat itu sendiri"

// TestGuardKeepsLockWhileCandidateHoldsOwnTransactions: a candidate that
// reads read-only for every account but holds a transaction this master
// lacks has taken writes of its own: the guard keeps the lock past the
// grace, and its kept report says why and names the exit that works (the
// job that still waits for an answer, then the administrator's command),
// never "Ulangi", which the panel refuses while the lock stands. With the
// candidate's set the same as the master's, the master opens after the
// grace as before.
func TestGuardKeepsLockWhileCandidateHoldsOwnTransactions(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	set := gtidExecuted(t, r.db)
	r.peer.set(mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true, GTIDExecuted: set + "," + foreignUUID + ":1"})
	r.tick(0)
	r.tick(lockGrace)
	r.tick(2 * lockGrace)
	r.wantLocked("candidate with a transaction of its own")
	ev := r.ev.lockEvent(t, 0)
	want := "kandidat " + guardCandidateKey + " (dibaca di " + guardCandidateKey + ") memuat transaksi yang tidak ada di master ini (" +
		foreignUUID + ":1), jadi kunci master ini dipertahankan: bila dibuka, kedua server bisa berisi data yang berbeda. " +
		"Bila halaman Pekerjaan menampilkan promote ke kandidat itu yang masih menunggu jawaban, ikuti petunjuk pada pekerjaan " +
		"itu dulu. " + ownAdminExit
	if ev.Action != "kept" || ev.Reason != want {
		t.Errorf("kept event = %+v\nwant reason %q", ev, want)
	}
	if strings.Contains(ev.Reason, "Ulangi") {
		t.Errorf("kept report names Ulangi: %s", ev.Reason)
	}

	r.peer.set(mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true, GTIDExecuted: set})
	r.tick(2*lockGrace + mysql.LockRecheck)
	r.wantLocked("same set: the grace starts")
	r.tick(2*lockGrace + mysql.LockRecheck + lockGrace)
	if sro, ro := readOnly(t, r.db); sro || ro {
		t.Errorf("same set, after the grace: super_read_only=%v read_only=%v, want the master opened", sro, ro)
	}
}

// TestUnlockRefusedWhileCandidateHoldsOwnTransactions: mysql.unlockPromote
// for a candidate that holds a transaction this master lacks is refused,
// before the deadline and past it, with the lock and both flags left as
// they were. The refusal says why and names the exit that works, the
// administrator's command; it does not name "Ulangi", which the panel
// refuses for the job this unlock belongs to (one not sent) while the
// lock stands.
func TestUnlockRefusedWhileCandidateHoldsOwnTransactions(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	execAll(t, r.db, "SET PERSIST read_only = ON")
	set := gtidExecuted(t, r.db)
	r.peer.set(mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true, GTIDExecuted: set + "," + foreignUUID + ":1"})
	want := "kandidat " + guardCandidateKey + " (dibaca di " + guardCandidateKey + ") memuat transaksi yang tidak ada di master ini (" +
		foreignUUID + ":1), jadi kunci master ini tidak dibuka: bila dibuka, kedua server bisa berisi data yang berbeda. " + ownAdminExit
	unlock := func(when string) {
		t.Helper()
		resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate})
		wantRefused(t, "unlock "+when, resp, guardCandidateKey, foreignUUID+":1", "sudo dbpanel agent unlock-master")
		if resp.Error == nil {
			return
		}
		if resp.Error.Message != want {
			t.Errorf("unlock %s refused with\n%q\nwant\n%q", when, resp.Error.Message, want)
		}
		if strings.Contains(resp.Error.Message, "Ulangi") {
			t.Errorf("unlock refusal names Ulangi: %s", resp.Error.Message)
		}
		r.wantLocked("after the unlock refused " + when)
		wantFlags(t, r.inst, "after the unlock refused "+when, bothOn)
	}
	unlock("before the deadline")
	r.tick(0)
	r.tick(lockGrace)
	unlock("past the deadline")
}

// ownTxRig is a promote rig whose replica took a transaction of its own
// (applications wrote while it was open) and is now read_only ON with
// super_read_only OFF, replication running again, under the marker of an
// earlier planned run. old is how the old master reads.
func ownTxRig(t *testing.T, old mysql.PeerState) (*promoteRig, *fakePeer) {
	t.Helper()
	return ownTxRigMarked(t, old, true)
}

// ownTxRigMarked is ownTxRig, with the earlier run's marker written only
// when marker is set: without it the replica holds its own transaction
// with no promote record at all.
func ownTxRigMarked(t *testing.T, old mysql.PeerState, marker bool) (*promoteRig, *fakePeer) {
	t.Helper()
	return ownTxRigOn(t, newPromoteRig(t), old, marker)
}

// ownTxRigOn is ownTxRigMarked on the rig r.
func ownTxRigOn(t *testing.T, r *promoteRig, old mysql.PeerState, marker bool) (*promoteRig, *fakePeer) {
	t.Helper()
	if marker {
		// The record of an earlier run carries the key of the lock it passed.
		if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromotePlanned, OldSource: r.source,
			At: time.Now().UTC().Truncate(time.Second), Nonce: r.nonce}); err != nil {
			t.Fatal(err)
		}
	}
	execAll(t, r.rdb, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF", "INSERT INTO toko.t VALUES (500)",
		"SET PERSIST read_only = ON", "SET PERSIST super_read_only = OFF")
	if !mysql.GTIDHasUUID(gtidExecuted(t, r.rdb), r.replicaServerID) {
		t.Fatal("the replica has no transaction of its own")
	}
	if s := readFlags(t, r.replica); s.running() != (runFlags{RO: true}) {
		t.Fatalf("replica flags %s, want running ON/OFF", s)
	}
	old.GTIDExecuted = gtidExecuted(t, r.mdb)
	peer := &fakePeer{}
	peer.set(old)
	t.Cleanup(mysql.SetReadPeer(peer.read))
	return r, peer
}

// runExpired runs a planned promote whose old master's lock has run out.
func (r *promoteRig) runExpired() proto.JobDone {
	r.t.Helper()
	p := r.params(proto.PromotePlanned)
	none := 0
	p.LockRemainingSec = &none
	return r.run(p)
}

// TestPromoteOnAppsLockedCandidateWithOwnTransactionsFinishesOpening: a
// server found read_only ON, super_read_only OFF, holding transactions the
// old master lacks while the old master refuses every write, is the master
// in fact: the run opens writes (both statements, through promote_open.go)
// and ends as a resumed promote, even with the lock run out.
func TestPromoteOnAppsLockedCandidateWithOwnTransactionsFinishesOpening(t *testing.T) {
	r, peer := ownTxRig(t, mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true})
	d := r.runExpired()
	if !d.OK {
		t.Fatalf("promote = %q; want the opening finished", d.Error)
	}
	res := promoteResult(t, d)
	if !res.Resumed || res.Mode != proto.PromotePlanned {
		t.Errorf("result = %+v; want resumed as planned", res)
	}
	// Once for the verdict, once more under the candidate's sign just
	// before writes are opened.
	if peer.count() != 2 {
		t.Errorf("old master read %d times, want 2", peer.count())
	}
	wantFlags(t, r.replica, "after the promote", runFlags{})
	if n := count(t, r.rdb, "SELECT COUNT(*) FROM performance_schema.replication_connection_configuration"); n != 0 {
		t.Errorf("%d replication channels left", n)
	}
	if got := pinFile(t, r.dir, mysql.RoleFile); got != "master" {
		t.Errorf("role pin = %q, want master", got)
	}
	if got := pinFile(t, r.dir, mysql.PromotingFile); got != "" {
		t.Errorf("marker left: %s", got)
	}
	if n := count(t, r.rdb, "SELECT COUNT(*) FROM toko.t WHERE id = 500"); n != 1 {
		t.Errorf("own row count = %d, want 1", n)
	}
}

// TestPromoteOnAppsLockedCandidateWithOwnTransactionsRefusesWhenOldMasterTakesWrites:
// the same server, with an old master that may take writes or cannot be
// read, is refused with nothing changed and a text that says the two
// servers may hold different writes and nothing is to be done by hand.
func TestPromoteOnAppsLockedCandidateWithOwnTransactionsRefusesWhenOldMasterTakesWrites(t *testing.T) {
	for _, tc := range []struct {
		name string
		old  mysql.PeerState
	}{
		{"old master writable", mysql.PeerState{Reachable: true}},
		{"old master apps-locked", mysql.PeerState{Reachable: true, ReadOnly: true}},
		// An unreadable old master is TestPromotePlannedAppsLockedOldMasterUnreadable (R41).
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := ownTxRig(t, tc.old)
			flags, marker, repl := readFlags(t, r.replica), pinFile(t, r.dir, mysql.PromotingFile), replState(t, r.rdb)
			d := r.runExpired()
			if d.OK {
				t.Fatal("promote succeeded; want refused")
			}
			for _, part := range []string{"tulisan yang berbeda", "tidak ada yang diubah", "Jangan kunci, buka kunci", "administrator MySQL"} {
				if !strings.Contains(d.Error, part) {
					t.Errorf("refusal %q does not hold %q", d.Error, part)
				}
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

// TestPromoteRerunDoesNotStartReplicationOverOwnTransactions: an
// emergency run on a server locked fully again (both flags ON) that holds
// a transaction the old master lacks takes the verified emergency path;
// when the old master answers again after the relay-log step, the
// rollback does not start replication and keeps the marker: the refusal
// says the two servers may hold different writes.
func TestPromoteRerunDoesNotStartReplicationOverOwnTransactions(t *testing.T) {
	r, _ := ownTxRig(t, mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true})
	execAll(t, r.rdb, "SET PERSIST super_read_only = ON")
	t.Cleanup(mysql.SetProbeSpacing(50 * time.Millisecond))
	r.masterDown()
	probes := 0
	t.Cleanup(mysql.SetProbePeer(func(context.Context, string, int, time.Duration) error {
		if probes++; probes <= 3 {
			return errors.New("dial tcp: connection refused")
		}
		return nil // the old master answers again before writes open
	}))
	marker := pinFile(t, r.dir, mysql.PromotingFile)
	d := r.run(r.params(proto.PromoteEmergency))
	if d.OK {
		t.Fatal("promote succeeded; want the old master's return to cancel it")
	}
	for _, part := range []string{"tulisan yang berbeda", "replikasi tidak dijalankan", "administrator MySQL"} {
		if !strings.Contains(d.Error, part) {
			t.Errorf("refusal %q does not hold %q", d.Error, part)
		}
	}
	time.Sleep(time.Second)
	if got := replState(t, r.rdb); !strings.HasPrefix(got, "receiver OFF") {
		t.Errorf("replication after the refusal: %s; want the receiver not started", got)
	}
	if got := pinFile(t, r.dir, mysql.PromotingFile); got != marker {
		t.Errorf("marker %q, before %q", got, marker)
	}
	wantFlags(t, r.replica, "after the refusal", runFlags{RO: true, SRO: true})
}

// TestPromoteFullyLockedCandidateWithOwnTransactionsOpens (C1): a server
// with both flags ON that holds a transaction the old master lacks, has
// every one of the old master's, under an old master read-only for every
// account, is opened as the master in fact by a planned run whose lock
// deadline has passed: no lock margin, no rollback, the normal end.
func TestPromoteFullyLockedCandidateWithOwnTransactionsOpens(t *testing.T) {
	r, peer := ownTxRig(t, mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true})
	execAll(t, r.rdb, "SET PERSIST super_read_only = ON")
	d := r.runExpired()
	if !d.OK {
		t.Fatalf("promote = %q; want writes opened", d.Error)
	}
	if res := promoteResult(t, d); res.Mode != proto.PromotePlanned {
		t.Errorf("result = %+v", res)
	}
	// Once for the verdict, once more under the candidate's sign just
	// before writes are opened.
	if n := peer.count(); n != 2 {
		t.Errorf("old master read %d times, want 2", n)
	}
	wantFlags(t, r.replica, "after the promote", runFlags{})
	if n := count(t, r.rdb, "SELECT COUNT(*) FROM performance_schema.replication_connection_configuration"); n != 0 {
		t.Errorf("%d replication channels left", n)
	}
	if got := pinFile(t, r.dir, mysql.RoleFile); got != "master" {
		t.Errorf("role pin = %q, want master", got)
	}
	r.ev.mu.Lock()
	logs := strings.Join(r.ev.logs, "\n")
	r.ev.mu.Unlock()
	if strings.Contains(logs, "replikasi dijalankan kembali") {
		t.Errorf("the run started replication again:\n%s", logs)
	}
}

// TestPromoteOwnTransactionsBehindOldMasterRefusesUntouched (I1): a server
// that holds a transaction the old master lacks but lacks one of the old
// master's is not opened, whatever its locked state and whether its
// replication runs or not: nothing is stopped or changed, and the text
// names the exit that works (the administrator, nothing by hand), never
// "Ulangi".
func TestPromoteOwnTransactionsBehindOldMasterRefusesUntouched(t *testing.T) {
	for _, tc := range []struct {
		name           string
		fully, stopped bool
	}{{"on_on", true, false}, {"read_only_only", false, false}, {"replication_stopped", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			r, peer := ownTxRig(t, mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true})
			if tc.fully {
				execAll(t, r.rdb, "SET PERSIST super_read_only = ON")
			}
			if tc.stopped {
				execAll(t, r.rdb, "STOP REPLICA")
			}
			own := r.replicaServerID + ":1"
			peer.set(mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true,
				GTIDExecuted: gtidExecuted(t, r.mdb) + "," + foreignUUID + ":1"})
			flags, marker, repl := readFlags(t, r.replica), pinFile(t, r.dir, mysql.PromotingFile), replState(t, r.rdb)
			d := r.runExpired()
			if d.OK {
				t.Fatal("promote succeeded; want refused")
			}
			want := "server ini memuat transaksi yang tidak ada di master lama " + r.source + " (" + own + ") dan belum menerapkan " +
				"semua transaksi master lama itu (kurang: " + foreignUUID + ":1); promote ditolak dan tidak ada yang diubah di server " +
				"ini. Kunci master lama untuk promote ke server ini tidak dibuka dengan sendirinya selama server ini memuat transaksi " +
				"itu. Jangan kunci, buka kunci, atau jalankan replikasi di kedua server dengan tangan; hubungi administrator MySQL " +
				"untuk mencocokkan data kedua server"
			if d.Error != want {
				t.Errorf("refusal\n%q\nwant\n%q", d.Error, want)
			}
			if strings.Contains(d.Error, "Ulangi") {
				t.Errorf("refusal names Ulangi: %s", d.Error)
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

// TestPromoteEmergencyAppsLockedOldMasterDownSaysRelock (K1): an emergency
// run on read_only ON, super_read_only OFF with the old master down says
// to lock the server fully and changes nothing; once both flags are ON,
// the rerun takes the verified emergency path and opens writes.
func TestPromoteEmergencyAppsLockedOldMasterDownSaysRelock(t *testing.T) {
	r := newPromoteRig(t)
	t.Cleanup(mysql.SetProbeSpacing(50 * time.Millisecond))
	execAll(t, r.rdb, "SET PERSIST super_read_only = OFF")
	r.masterDown()
	flags, marker, repl := readFlags(t, r.replica), pinFile(t, r.dir, mysql.PromotingFile), replState(t, r.rdb)
	d := r.run(r.params(proto.PromoteEmergency))
	if d.OK {
		t.Fatal("emergency promote on read_only ON, super_read_only OFF succeeded; want refused")
	}
	for _, part := range []string{"read_only=ON, super_read_only=OFF", "Kunci kembali", "ulangi promote", "tidak ada yang diubah"} {
		if !strings.Contains(d.Error, part) {
			t.Errorf("refusal %q does not hold %q", d.Error, part)
		}
	}
	if got := readFlags(t, r.replica); got != flags {
		t.Errorf("flags %s, before %s", got, flags)
	}
	if got := pinFile(t, r.dir, mysql.PromotingFile); got != marker {
		t.Errorf("marker %q, before %q", got, marker)
	}
	if got := replState(t, r.rdb); got != repl {
		t.Errorf("replication %s, before %s", got, repl)
	}

	execAll(t, r.rdb, "SET PERSIST super_read_only = ON") // what "Kunci kembali" leaves
	res := promoteResult(t, r.run(r.params(proto.PromoteEmergency)))
	r.wantPromoted(res, proto.PromoteEmergency)
}

// TestPromotePlannedAppsLockedOldMasterUnreadable: a planned run on
// read_only ON, super_read_only OFF whose old master cannot be read is
// refused with verifyOldRefusal's text, nothing changed.
func TestPromotePlannedAppsLockedOldMasterUnreadable(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.rdb, "SET PERSIST super_read_only = OFF")
	t.Cleanup(mysql.SetReadPeer(func(context.Context, proto.PeerCred, time.Duration) mysql.PeerState {
		return mysql.PeerState{Err: "dial tcp: i/o timeout"}
	}))
	flags, marker, repl := readFlags(t, r.replica), pinFile(t, r.dir, mysql.PromotingFile), replState(t, r.rdb)
	d := r.runExpired()
	if d.OK || !strings.Contains(d.Error, "promote terencana butuh master yang menjawab dan sudah dikunci") {
		t.Fatalf("promote = ok %v, %q; want verifyOldRefusal's text", d.OK, d.Error)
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
}

// TestPromoteRerunFromHoldWithOldMasterUnreadable: when a cancelled run
// cannot read the old master, this server carries its own server_uuid in
// gtid_executed (as a former master rebuilt as a replica does), and the run
// found replication already stopped when it began (an earlier run stopped
// it and may have opened writes), replication is not started again and the
// marker stays. The text says what could not be confirmed and names the
// exit that works, the administrator; it claims no difference between the
// two servers, names no panel button, carries no cause with advice, and
// says nothing of a marker this run did not write. From that state (both
// flags ON, the marker kept, the receiver stopped) an emergency
// mysql.promote run again, with the old master still down, finishes.
//
// A planned run that proved at its start that this server holds nothing
// the old master lacks is not held when the old master cannot be read
// again before writes open: the server stayed read-only for every account
// since, so replication is started again and the marker removed, also
// when replication was stopped when the run began; the rerun, with the old
// master readable and locked, opens writes.
func TestPromoteRerunFromHoldWithOldMasterUnreadable(t *testing.T) {
	locked := mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true}
	unread := mysql.PeerState{Err: "dial tcp 127.0.0.1:3306: connect: connection refused"}
	wantMaster := func(t *testing.T, r *promoteRig, d proto.JobDone, mode string) {
		t.Helper()
		if !d.OK {
			t.Fatalf("rerun = %q; want the promote finished", d.Error)
		}
		if res := promoteResult(t, d); res.Mode != mode {
			t.Errorf("rerun result = %+v; want mode %s", res, mode)
		}
		wantFlags(t, r.replica, "after the rerun", bothOff)
		if got := pinFile(t, r.dir, mysql.RoleFile); got != "master" {
			t.Errorf("role pin = %q, want master", got)
		}
		if got := pinFile(t, r.dir, mysql.PromotingFile); got != "" {
			t.Errorf("marker left: %s", got)
		}
		if n := count(t, r.rdb, "SELECT COUNT(*) FROM performance_schema.replication_connection_configuration"); n != 0 {
			t.Errorf("%d replication channels left", n)
		}
	}

	// Emergency: replication stopped when the run begins; the old master
	// answers a probe again after the relay-log step, but cannot be read.
	// The rerun, with the old master down, opens writes.
	t.Run("emergency", func(t *testing.T) {
		r, peer := ownTxRig(t, locked)
		execAll(t, r.rdb, "SET PERSIST super_read_only = ON")
		t.Cleanup(mysql.SetProbeSpacing(50 * time.Millisecond))
		r.masterDown()
		execAll(t, r.rdb, "STOP REPLICA")
		peer.set(unread)
		probes := 0
		down := errors.New("dial tcp: connection refused")
		restore := mysql.SetProbePeer(func(context.Context, string, int, time.Duration) error {
			if probes++; probes <= 3 {
				return down
			}
			return nil
		})
		marker := pinFile(t, r.dir, mysql.PromotingFile)
		d := r.run(r.params(proto.PromoteEmergency))
		restore()
		if d.OK {
			t.Fatal("promote succeeded; want it cancelled with replication not started")
		}
		want := "master lama " + r.source + " tidak bisa dibaca, jadi tidak bisa dipastikan bahwa server ini tidak memuat transaksi " +
			"yang tidak ada di master lama itu (gtid_executed server ini memuat UUID server ini sendiri, " + r.replicaServerID +
			"). Promote dibatalkan; replikasi tidak dijalankan kembali. Replikasi server ini ditahan; jalan keluarnya ada di " +
			"halaman replika ini di panel. Penyebab pembatalan tercatat di log pekerjaan ini"
		if d.Error != want {
			t.Errorf("hold text\n%q\nwant\n%q", d.Error, want)
		}
		if cause := aliveCauseLine(r.source); !r.ev.loggedLine(cause) {
			t.Errorf("the cause of the cancel is not in the job log as %q", cause)
		}
		wantFlags(t, r.replica, "after the hold", bothOn)
		if got := pinFile(t, r.dir, mysql.PromotingFile); got != marker || got == "" {
			t.Errorf("marker %q, before %q", got, marker)
		}
		time.Sleep(time.Second)
		if got := replState(t, r.rdb); got != "receiver OFF, applier OFF" {
			t.Errorf("replication after the hold: %s; want it left stopped, as before the run", got)
		}
		if got := pinFile(t, r.dir, mysql.RoleFile); got != "replica" {
			t.Errorf("role pin = %q, want replica", got)
		}

		t.Cleanup(mysql.SetProbePeer(func(context.Context, string, int, time.Duration) error { return down }))
		wantMaster(t, r, r.run(r.params(proto.PromoteEmergency)), proto.PromoteEmergency)
	})

	// Planned: replication stopped when the run begins; the old master,
	// read locked at the start and holding everything this server holds,
	// cannot be read again before writes open.
	t.Run("planned", func(t *testing.T) {
		r, peer := ownTxRig(t, locked)
		execAll(t, r.rdb, "SET PERSIST super_read_only = ON", "STOP REPLICA")
		// The old master holds everything this server holds: the server's
		// own uuid is in its set legitimately.
		healthy := locked
		healthy.GTIDExecuted = gtidExecuted(t, r.rdb)
		var mu sync.Mutex
		reads := 0
		restore := mysql.SetReadPeer(func(context.Context, proto.PeerCred, time.Duration) mysql.PeerState {
			mu.Lock()
			defer mu.Unlock()
			if reads++; reads == 1 {
				return healthy
			}
			return unread
		})
		p := r.params(proto.PromotePlanned)
		left := 600
		p.LockRemainingSec = &left
		d := r.run(p)
		restore()
		want := "master lama " + r.source + " tidak bisa dibaca lagi sebelum tulis dibuka (" + unread.Err + "); promote dibatalkan"
		if d.OK || d.Error != want {
			t.Fatalf("promote = ok %v, %q; want %q", d.OK, d.Error, want)
		}
		wantFlags(t, r.replica, "after the cancel", bothOn)
		if got := pinFile(t, r.dir, mysql.PromotingFile); got != "" {
			t.Errorf("marker left: %s", got)
		}
		waitReplState(t, r.rdb, "receiver ON, applier ON")

		// The cancelled run spent its lock's key with its record: the old
		// master is locked again, under a new key.
		healthy.MarkerUser = "dbpanel_cek@%"
		healthy.MarkerA = lockForMe(r, "00000000000000c3")
		healthy.MarkerC = healthy.MarkerA
		peer.set(healthy)
		wantMaster(t, r, r.run(p), proto.PromotePlanned)
	})
}

// waitReplState waits up to a minute until replState reads want.
func waitReplState(t *testing.T, db *sql.DB, want string) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		got := replState(t, db)
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("replication %s; want %s", got, want)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// formerMasterRig is a promote rig whose replica carries a transaction
// under its own server_uuid that the master also holds (written on the
// master and replicated): what a former master rebuilt as a replica of its
// successor holds.
func formerMasterRig(t *testing.T) *promoteRig {
	t.Helper()
	r := newPromoteRig(t)
	withDB(t, r.master, func(db *sql.DB) {
		conn, err := db.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		for _, q := range []string{"SET gtid_next = '" + r.replicaServerID + ":1'", "INSERT INTO toko.t VALUES (900)",
			"SET gtid_next = 'AUTOMATIC'"} {
			if _, err := conn.ExecContext(context.Background(), q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
	})
	synced(t, r.master, r.replica)
	if !mysql.GTIDHasUUID(gtidExecuted(t, r.rdb), r.replicaServerID) {
		t.Fatal("the replica carries no transaction of its own uuid")
	}
	return r
}

// TestPromoteRollbackRestartsFormerMasterWithOldMasterUnreadable: a
// former master rebuilt as a replica carries its own server_uuid in
// gtid_executed with nothing the old master lacks. An emergency promote
// that fails after the receiver was stopped, with the old master
// unreadable, puts replication back as it was (it was running when the run
// began, and the run never opened writes): the server reads as a replica
// that lost its master, and a second mysql.promote finishes.
func TestPromoteRollbackRestartsFormerMasterWithOldMasterUnreadable(t *testing.T) {
	r := formerMasterRig(t)
	t.Cleanup(mysql.SetProbeSpacing(50 * time.Millisecond))
	t.Cleanup(mysql.SetReadPeer(func(context.Context, proto.PeerCred, time.Duration) mysql.PeerState {
		return mysql.PeerState{Err: "dial tcp 127.0.0.1:3306: connect: connection refused"}
	}))
	r.masterDown()
	waitReplState(t, r.rdb, "receiver CONNECTING, applier ON")
	before := status(t, r.replica.Host()).Replica
	if before == nil || before.IORunning != "Connecting" || before.SQLRunning != "Yes" {
		t.Fatalf("replica before the run: %+v; want the receiver connecting and the applier running", before)
	}

	// Measured: does Last_IO_Errno survive STOP REPLICA IO_THREAD?
	execAll(t, r.rdb, "STOP REPLICA IO_THREAD")
	stopped := status(t, r.replica.Host()).Replica
	t.Logf("Last_IO_Errno while connecting: %d; after STOP REPLICA IO_THREAD: %d (IO %s)",
		before.LastIOErrno, stopped.LastIOErrno, stopped.IORunning)
	execAll(t, r.rdb, "START REPLICA IO_THREAD")
	waitReplState(t, r.rdb, "receiver CONNECTING, applier ON")

	probes := 0
	down := errors.New("dial tcp: connection refused")
	restore := mysql.SetProbePeer(func(context.Context, string, int, time.Duration) error {
		if probes++; probes <= 3 {
			return down
		}
		return nil
	})
	d := r.run(r.params(proto.PromoteEmergency))
	restore()
	want := "master lama " + r.source + " masih hidup"
	if d.OK || !strings.HasPrefix(d.Error, want) {
		t.Fatalf("promote = ok %v, %q; want the cancel %q...", d.OK, d.Error, want)
	}
	if strings.Contains(d.Error, "administrator") {
		t.Errorf("rollback held replication: %s", d.Error)
	}
	wantFlags(t, r.replica, "after the rollback", bothOn)
	if got := pinFile(t, r.dir, mysql.PromotingFile); got != "" {
		t.Errorf("marker left: %s", got)
	}
	if got := pinFile(t, r.dir, mysql.RoleFile); got != "replica" {
		t.Errorf("role pin = %q, want replica", got)
	}
	waitReplState(t, r.rdb, "receiver CONNECTING, applier ON")
	if rs := status(t, r.replica.Host()).Replica; rs == nil || rs.IORunning != "Connecting" || rs.SQLRunning != "Yes" {
		t.Errorf("replica after the rollback: %+v; want a replica that lost its master (receiver connecting, applier running)", rs)
	} else {
		t.Logf("after the rollback: IO %s, SQL %s, Last_IO_Errno %d, Last_SQL_Errno %d",
			rs.IORunning, rs.SQLRunning, rs.LastIOErrno, rs.LastSQLErrno)
	}

	t.Cleanup(mysql.SetProbePeer(func(context.Context, string, int, time.Duration) error { return down }))
	// wantPromoted is not used: it also asserts that the promoted server
	// holds no transaction of its own uuid, which a former master does.
	if res := promoteResult(t, r.run(r.params(proto.PromoteEmergency))); res.Mode != proto.PromoteEmergency {
		t.Errorf("second promote result = %+v; want mode %s", res, proto.PromoteEmergency)
	}
	wantFlags(t, r.replica, "after the second promote", bothOff)
	if got := pinFile(t, r.dir, mysql.RoleFile); got != "master" {
		t.Errorf("role pin = %q, want master", got)
	}
	if got := pinFile(t, r.dir, mysql.PromotingFile); got != "" {
		t.Errorf("marker left: %s", got)
	}
	if n := count(t, r.rdb, "SELECT COUNT(*) FROM performance_schema.replication_connection_configuration"); n != 0 {
		t.Errorf("%d replication channels left", n)
	}
}

// TestPromoteRollbackWithEarlierMarkerHoldsFormerMaster: a promoting
// marker left by an earlier run says that run may have sent a
// write-opening statement; replication running again (a MySQL restart
// starts the channel) is then no proof that this server took no writes of
// its own. A rollback with the old master unreadable holds on a server
// carrying its own uuid: replication is not started again and the earlier
// marker stays; the text does not call the marker this run's.
func TestPromoteRollbackWithEarlierMarkerHoldsFormerMaster(t *testing.T) {
	r := formerMasterRig(t)
	t.Cleanup(mysql.SetProbeSpacing(50 * time.Millisecond))
	t.Cleanup(mysql.SetReadPeer(func(context.Context, proto.PeerCred, time.Duration) mysql.PeerState {
		return mysql.PeerState{Err: "dial tcp 127.0.0.1:3306: connect: connection refused"}
	}))
	if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: r.source,
		At: time.Now().UTC().Truncate(time.Second)}); err != nil {
		t.Fatal(err)
	}
	marker := pinFile(t, r.dir, mysql.PromotingFile)
	r.masterDown()
	waitReplState(t, r.rdb, "receiver CONNECTING, applier ON")
	probes := 0
	down := errors.New("dial tcp: connection refused")
	t.Cleanup(mysql.SetProbePeer(func(context.Context, string, int, time.Duration) error {
		if probes++; probes <= 3 {
			return down
		}
		return nil
	}))
	d := r.run(r.params(proto.PromoteEmergency))
	want := "master lama " + r.source + " tidak bisa dibaca, jadi tidak bisa dipastikan bahwa server ini tidak memuat transaksi " +
		"yang tidak ada di master lama itu (gtid_executed server ini memuat UUID server ini sendiri, " + r.replicaServerID +
		"). Promote dibatalkan; replikasi tidak dijalankan kembali. Replikasi server ini ditahan; jalan keluarnya ada di " +
		"halaman replika ini di panel. Penyebab pembatalan tercatat di log pekerjaan ini"
	if d.OK || d.Error != want {
		t.Fatalf("promote = ok %v\n%q\nwant\n%q", d.OK, d.Error, want)
	}
	wantFlags(t, r.replica, "after the hold", bothOn)
	if got := pinFile(t, r.dir, mysql.PromotingFile); got != marker {
		t.Errorf("marker %q, before %q", got, marker)
	}
	time.Sleep(time.Second)
	if got := replState(t, r.rdb); got != "receiver OFF, applier OFF" {
		t.Errorf("replication after the hold: %s; want both threads stopped (a held restore stops the replication the relay-log step may have started)", got)
	}
}

// TestPromoteRollbackAfterWriteOpeningSentHoldsFormerMaster: once a
// write-opening statement was sent, its outcome may have opened writes
// for a moment, so a rollback with the old master unreadable holds on a
// server carrying its own uuid, although replication ran when the run
// began and step 1 proved nothing own: replication is not started, the
// marker this run wrote is left, and the text says so, with no cause.
func TestPromoteRollbackAfterWriteOpeningSentHoldsFormerMaster(t *testing.T) {
	r := formerMasterRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	t.Cleanup(mysql.SetOpenExec(func(ctx context.Context, c *sql.Conn, q string) error {
		if q == "SET PERSIST read_only = OFF" {
			q = "SET PERSIST read_only = 'tidak'" // an error packet (1231)
		}
		_, err := c.ExecContext(ctx, q)
		return err
	}))
	// Read at step 1 and step 4 as it is; unreadable at the rollback.
	var mu sync.Mutex
	reads := 0
	t.Cleanup(mysql.SetReadPeer(func(ctx context.Context, c proto.PeerCred, d time.Duration) mysql.PeerState {
		mu.Lock()
		reads++
		n := reads
		mu.Unlock()
		if n <= 2 {
			return mysql.ReadPeer(ctx, c, d)
		}
		return mysql.PeerState{Err: "dial tcp 127.0.0.1:3306: connect: connection refused"}
	}))
	if got := replState(t, r.rdb); got != "receiver ON, applier ON" {
		t.Fatalf("replication before the run: %s", got)
	}
	p := r.params(proto.PromotePlanned)
	left := 600
	p.LockRemainingSec = &left
	d := r.run(p)
	want := "master lama " + r.source + " tidak bisa dibaca, jadi tidak bisa dipastikan bahwa server ini tidak memuat transaksi " +
		"yang tidak ada di master lama itu (gtid_executed server ini memuat UUID server ini sendiri, " + r.replicaServerID +
		"). Promote dibatalkan; replikasi tidak dijalankan kembali dan catatan promote dibiarkan. Replikasi server ini " +
		"ditahan; jalan keluarnya ada di halaman replika ini di panel. Penyebab pembatalan tercatat di log pekerjaan ini"
	if d.OK || d.Error != want {
		t.Fatalf("promote = ok %v\n%q\nwant\n%q", d.OK, d.Error, want)
	}
	if !r.ev.logged("SET PERSIST read_only = OFF: Error 1231") {
		t.Error("the cause of the cancel is not in the job log")
	}
	wantFlags(t, r.replica, "after the hold", bothOn)
	if got := pinFile(t, r.dir, mysql.PromotingFile); got == "" {
		t.Error("the marker this run wrote is gone")
	}
	time.Sleep(time.Second)
	if got := replState(t, r.rdb); got != "receiver OFF, applier OFF" {
		t.Errorf("replication after the hold: %s; want it not started", got)
	}
}

// candReplUser makes dbpanel_cek@'%' on a candidate without writing its
// binary log, as the agent makes accounts on a pinned replica
// (accountMode.local): a candidate holds no transaction of its own, which
// the old master's guard would take for writes the candidate took.
func candReplUser(t *testing.T, inst *testmysql.Instance) {
	t.Helper()
	withDB(t, inst, func(db *sql.DB) {
		conn, err := db.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		for _, q := range []string{"SET SESSION sql_log_bin = 0",
			"CREATE USER IF NOT EXISTS 'dbpanel_cek'@'%' IDENTIFIED BY " + sqlLiteral(replPassword),
			"GRANT REPLICATION SLAVE, BACKUP_ADMIN ON *.* TO 'dbpanel_cek'@'%'"} {
			if _, err := conn.ExecContext(context.Background(), q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
	})
}

// aliveCauseLine is the job log's cause of a cancel held because the old
// master key answered again in an emergency (P90): what was found, without
// the refusal's advice, which the hold makes false.
func aliveCauseLine(key string) string {
	return "promote dibatalkan: master lama " + key + " masih hidup: MySQL-nya menjawab dari replika ini (terkunci atau tidak), " +
		"jadi ini bukan keadaan darurat"
}

// TestHoldEmergencyNoOldMasterAliveSentence (Task 20a re-review 4 O1): an
// emergency run cancelled because the old master answered again, and held
// (the old master cannot be read, this server carries its own uuid and an
// earlier run's marker), says in neither its answer nor its job log that
// the replica was left as it was or that a planned promote is the way
// out: replication stays stopped and the marker stays. The cause is
// logged without that advice.
func TestHoldEmergencyNoOldMasterAliveSentence(t *testing.T) {
	r, peer := ownTxRig(t, mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true})
	execAll(t, r.rdb, "SET PERSIST super_read_only = ON", "STOP REPLICA")
	t.Cleanup(mysql.SetProbeSpacing(50 * time.Millisecond))
	peer.set(mysql.PeerState{Err: "dial tcp 127.0.0.1:3306: connect: connection refused"})
	probes := 0
	t.Cleanup(mysql.SetProbePeer(func(context.Context, string, int, time.Duration) error {
		if probes++; probes <= 3 {
			return errors.New("dial tcp: connection refused")
		}
		return nil
	}))
	d := r.run(r.params(proto.PromoteEmergency))
	if d.OK || !strings.Contains(d.Error, "Promote dibatalkan; replikasi tidak dijalankan kembali") {
		t.Fatalf("promote = ok %v, %q; want held", d.OK, d.Error)
	}
	r.ev.mu.Lock()
	logs := append([]string{d.Error}, r.ev.logs...)
	r.ev.mu.Unlock()
	for _, l := range logs {
		for _, part := range []string{"dibiarkan seperti semula", "Gunakan promote terencana"} {
			if strings.Contains(l, part) {
				t.Errorf("after the hold %q is said: %s", part, l)
			}
		}
	}
	if cause := aliveCauseLine(r.source); !r.ev.loggedLine(cause) {
		t.Errorf("the cause of the cancel is not in the job log as %q:\n%s", cause, strings.Join(logs, "\n"))
	}
}

// TestRerunLogNotAsBefore (fix-wave re-review M-1): a planned run trusted
// through step 1's comparison, with replication stopped when it began,
// starts replication again when the old master cannot be read before
// writes open, and its job log does not say that this is as before the
// promote (P43).
func TestRerunLogNotAsBefore(t *testing.T) {
	locked := mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true}
	unread := mysql.PeerState{Err: "dial tcp 127.0.0.1:3306: connect: connection refused"}
	r, _ := ownTxRig(t, locked)
	execAll(t, r.rdb, "SET PERSIST super_read_only = ON", "STOP REPLICA")
	healthy := locked
	healthy.GTIDExecuted = gtidExecuted(t, r.rdb)
	var mu sync.Mutex
	reads := 0
	t.Cleanup(mysql.SetReadPeer(func(context.Context, proto.PeerCred, time.Duration) mysql.PeerState {
		mu.Lock()
		defer mu.Unlock()
		if reads++; reads == 1 {
			return healthy
		}
		return unread
	}))
	p := r.params(proto.PromotePlanned)
	left := 600
	p.LockRemainingSec = &left
	if d := r.run(p); d.OK {
		t.Fatal("promote succeeded; want it cancelled")
	}
	want := "master lama " + r.source + " tidak bisa dibaca (" + unread.Err + "); server ini tidak bisa ditulis selama promote ini, " +
		"jadi replikasi dijalankan kembali"
	if !r.ev.loggedLine(want) {
		r.ev.mu.Lock()
		t.Errorf("job log has no line %q:\n%s", want, strings.Join(r.ev.logs, "\n"))
		r.ev.mu.Unlock()
	}
	if r.ev.logged("seperti sebelum promote") {
		t.Error("job log says replication was started as before the promote; it was stopped when the run began")
	}
	waitReplState(t, r.rdb, "receiver ON, applier ON")
}

// TestStoppedNoEarlierMarkerNotTrusted (fix-wave re-review M-3): a run
// that found replication stopped, with no marker of an earlier run, is not
// trusted on that alone: an emergency run cancelled with the old master
// unreadable on a server that carries its own uuid holds (replication not
// started) rather than put replication back.
func TestStoppedNoEarlierMarkerNotTrusted(t *testing.T) {
	r, peer := ownTxRigMarked(t, mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true}, false)
	execAll(t, r.rdb, "SET PERSIST super_read_only = ON", "STOP REPLICA")
	if got := pinFile(t, r.dir, mysql.PromotingFile); got != "" {
		t.Fatalf("marker before the run: %s", got)
	}
	t.Cleanup(mysql.SetProbeSpacing(50 * time.Millisecond))
	peer.set(mysql.PeerState{Err: "dial tcp 127.0.0.1:3306: connect: connection refused"})
	probes := 0
	t.Cleanup(mysql.SetProbePeer(func(context.Context, string, int, time.Duration) error {
		if probes++; probes <= 3 {
			return errors.New("dial tcp: connection refused")
		}
		return nil
	}))
	d := r.run(r.params(proto.PromoteEmergency))
	want := "master lama " + r.source + " tidak bisa dibaca, jadi tidak bisa dipastikan bahwa server ini tidak memuat transaksi " +
		"yang tidak ada di master lama itu (gtid_executed server ini memuat UUID server ini sendiri, " + r.replicaServerID +
		"). Promote dibatalkan; replikasi tidak dijalankan kembali. Replikasi server ini ditahan; jalan keluarnya ada di " +
		"halaman replika ini di panel. Penyebab pembatalan tercatat di log pekerjaan ini"
	if d.OK || d.Error != want {
		t.Errorf("promote = ok %v,\n%q\nwant\n%q", d.OK, d.Error, want)
	}
	time.Sleep(time.Second)
	if got := replState(t, r.rdb); got != "receiver OFF, applier OFF" {
		t.Errorf("replication after the hold: %s; want it left stopped", got)
	}
	wantFlags(t, r.replica, "after the hold", bothOn)
}
