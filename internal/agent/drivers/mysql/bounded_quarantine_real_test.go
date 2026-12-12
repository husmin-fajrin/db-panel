package mysql_test

import (
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// queuedQuarantineRig is a writable old master whose quarantine is asked for
// (the panel's mysql.quarantine), by the path chosen: "self" is a master
// pin that quarantines itself (selfQuarantine), "re" is a pin already
// quarantined under the same new master (requarantine).
func queuedQuarantineRig(t *testing.T, path string) (*pinRig, *cmRig) {
	t.Helper()
	inst := testmysql.Start(t, testmysql.Options{})
	replUser(t, inst)
	db := rootDB(t, inst)
	var dir string
	switch path {
	case "re":
		dir = pinDir(t, "quarantined", guardCandidateKey)
	default:
		dir = pinDir(t, "master", "")
	}
	r := newPinRig(t, inst.Host(), dir)
	var uuid string
	if err := db.QueryRow("SELECT @@global.server_uuid").Scan(&uuid); err != nil {
		t.Fatal(err)
	}
	peer := &fakePeer{}
	t.Cleanup(mysql.SetReadPeer(peer.read))
	peer.set(mysql.PeerState{Reachable: true, GTIDExecuted: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee:1-4,\n" + uuid + ":1-9",
		ServerUUID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"})
	if err := mysql.RecordReplicasSeen(r.d.SeenPath, []string{guardCandidate.Host}, time.Now()); err != nil {
		t.Fatal(err)
	}
	return r, &cmRig{inst: inst, admin: db}
}

// quarantineBehindQueue is rule S (spec 6.10) on the quarantine's own lock
// statements: M is writable, a backup lock is held and a GRANT abandoned by
// its client is queued, so read_only OFF to ON waits behind them. The
// quarantine must answer within the bound (10 s plus the confirmation),
// say what is true (the server's 1205), leave no statement on the server,
// and the panel's next request must quarantine once the queue is gone.
func quarantineBehindQueue(t *testing.T, path string) {
	r, cm := queuedQuarantineRig(t, path)
	if ro, sro := cmFlags(t, cm.admin); ro || sro {
		t.Fatalf("setup: flags %v/%v, want a writable master", ro, sro)
	}
	b := cm.holdBackup(t)
	abandonedGrant(t, cm, time.Second)
	type answer struct {
		resp proto.Response
		took time.Duration
	}
	done := make(chan answer, 1)
	start := time.Now()
	go func() {
		resp := r.dispatch("mysql.quarantine", quarantineParams)
		done <- answer{resp, time.Since(start)}
	}()
	var got answer
	select {
	case got = <-done:
	case <-time.After(45 * time.Second):
		t.Errorf("mysql.quarantine (%s) did not answer within 45 s: its lock statement waits without a bound", path)
		t.Logf("threads while it waits: %s", cmProc(t, cm.admin))
		b.release(t)
		got = <-done
	}
	procAtReturn := cmProc(t, cm.admin)
	t.Logf("mysql.quarantine (%s) behind a backup lock and a queued GRANT: %+v after %v; threads at return: %s",
		path, got.resp.Error, got.took.Round(time.Millisecond), procAtReturn)
	if got.resp.OK || got.resp.Error == nil {
		t.Fatalf("mysql.quarantine = %+v, want a failure the panel can retry", got.resp)
	}
	if !strings.Contains(got.resp.Error.Message, "SET PERSIST read_only = ON") || !strings.Contains(got.resp.Error.Message, "1205") {
		t.Errorf("answer = %q, want the first flag statement's own failure with the server's 1205", got.resp.Error.Message)
	}
	if got.resp.Error.Code == proto.CodeBadParams {
		t.Errorf("answered bad_params after a lock statement was sent: %q", got.resp.Error.Message)
	}
	if got.took < 9*time.Second || got.took > 30*time.Second {
		t.Errorf("took %v, want the 10 s of the statement plus the confirmation", got.took)
	}
	for _, p := range strings.Split(procAtReturn, "] [") {
		if strings.Contains(p, "SET PERSIST") {
			t.Errorf("a quarantine statement is still on the server at return: %s", p)
		}
	}
	if !r.d.TryLockPromoteMu() {
		t.Error("promoteMu is still held after the request returned")
	}
	b.release(t)
	cmSettle(t, cm.admin, 20*time.Second)
	time.Sleep(3 * time.Second)
	if ro, sro := cmFlags(t, cm.admin); ro || sro {
		t.Errorf("flags %v/%v after the backup lock went, want OFF/OFF: a statement landed after the failure was reported", ro, sro)
	}
	// The panel's retry, with the queue gone.
	resp := r.dispatch("mysql.quarantine", quarantineParams)
	t.Logf("mysql.quarantine (%s) again, queue gone: ok=%v err=%+v flags %s", path, resp.OK, resp.Error, cmFlagsStr(t, cm.admin))
	if !resp.OK {
		t.Fatalf("the retry = %+v, want it to quarantine", resp)
	}
	if ro, sro := cmFlags(t, cm.admin); !ro || !sro {
		t.Errorf("flags %v/%v after the retry, want ON/ON", ro, sro)
	}
}

func TestQuarantineBoundedBehindQueueSelf(t *testing.T) { quarantineBehindQueue(t, "self") }
func TestQuarantineBoundedBehindQueueRe(t *testing.T)   { quarantineBehindQueue(t, "re") }
