package monitor

import (
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const refusedWords = "Port MySQL 127.0.0.1:3306 dijawab program milik akun sistem haproxy"

func refusedSnap() *proto.HealthSnapshot {
	return &proto.HealthSnapshot{MySQLRefused: true, MySQLError: refusedWords}
}

// A master whose agent refused the program on MySQL's port is neither down
// nor unreachable, however long it lasts: MySQL may be alive.
func TestRefusedListenerIsNeverDown(t *testing.T) {
	in := healthyMaster()
	in.Snap = refusedSnap()
	in.UnreachableSince = now.Add(-time.Hour)
	in.ReplicasDisconnected = 2
	got := DeriveMaster(in, th)
	if got.Code != StatusRefused || got.Severity != SevCrit {
		t.Errorf("master: got %q/%v, want %q/crit", got.Code, got.Severity, StatusRefused)
	}
	rin := healthyReplica()
	rin.Snap = refusedSnap()
	if r := DeriveReplica(rin, th); r.Code != StatusRefused || r.Severity != SevCrit || r.LockLost {
		t.Errorf("replica: got %+v, want %q/crit", r, StatusRefused)
	} else if strings.Contains(r.Detail+got.Detail, "tidak menjawab") {
		t.Errorf("a refusal is worded as no answer: %q, %q", got.Detail, r.Detail)
	}
	// An agent gone is judged as before.
	in.AgentOnline, in.OfflineSince = false, now.Add(-time.Hour)
	if got := DeriveMaster(in, th); got.Code != StatusDown {
		t.Errorf("agent offline: got %q, want %q", got.Code, StatusDown)
	}
}

// The status page names the way out.
func TestRefusedExplanationNamesTheExit(t *testing.T) {
	e, ok := ExplainStatus(StatusRefused, false)
	if !ok || !strings.Contains(e.Advice, "Hubungkan MySQL") || !strings.Contains(e.Advice, "sudo ss -ltnp") {
		t.Fatalf("explanation = %+v, %v", e, ok)
	}
}

// The refusal opens its own alert, closes the ones that say MySQL does not
// answer without calling that a recovery, and starts the time a master is
// silent anew.
func TestRefusedListenerAlerts(t *testing.T) {
	r := newRig(t)
	mID, topo := r.master("db-master")
	rID := r.replica("db-replica", topo)
	ma := r.agent(mID, true, masterSnap(srcUUID+":1-100")).attach()
	ra := r.agent(rID, true, replicaSnap(srcUUID+":1-100")).attach()
	step := func(f func(s *proto.HealthSnapshot)) {
		r.clk.Add(10 * time.Second)
		for _, a := range []*fakeAgent{ma, ra} {
			a.setSnap(f)
			a.send()
		}
	}
	ids := []int64{mID, rID}
	refused := func(s *proto.HealthSnapshot) {
		s.MySQLOK, s.MySQLRefused, s.MySQLError = false, true, refusedWords
	}
	silent := func(s *proto.HealthSnapshot) {
		s.MySQLOK, s.MySQLRefused, s.MySQLError = false, false, "MySQL tidak menjawab: connection refused"
	}
	hold := func(f func(s *proto.HealthSnapshot), n int) {
		for range n {
			step(f)
			r.m.tick()
		}
	}

	hold(refused, 2)
	if r.isOpen(mID, KindMySQLRefused) {
		t.Fatal("mysql_refused open before 30 s: a MySQL that restarts would raise it")
	}
	hold(refused, 20)
	for _, id := range ids {
		if a := r.openAlert(id, KindMySQLRefused); !strings.Contains(a.Message, "Hubungkan MySQL") ||
			strings.Contains(a.Message, "tidak menjawab") {
			t.Errorf("mysql_refused message = %q", a.Message)
		}
		for _, k := range []string{KindMasterDown, KindMySQLUnreachable} {
			if r.count(id, k) != 0 {
				t.Errorf("server %d: %s opened by a refusal", id, k)
			}
		}
	}

	// MySQL then stops answering at all: the time it is down starts now.
	hold(silent, 1)
	if r.isOpen(mID, KindMasterDown) {
		t.Error("the time of the refusal counted as time without an answer")
	}
	hold(silent, 20)
	r.openAlert(mID, KindMasterDown)
	r.openAlert(rID, KindMySQLUnreachable)
	for _, id := range ids {
		if as := r.alerts(id, KindMySQLRefused); r.isOpen(id, KindMySQLRefused) || as[0].CloseReason == "" {
			t.Errorf("server %d: mysql_refused after MySQL went silent = %+v, want closed with a reason", id, as)
		}
	}

	// A program takes the dead MySQL's port: nothing claims MySQL is down
	// any more, and nothing calls it recovered.
	hold(refused, 1)
	for id, k := range map[int64]string{mID: KindMasterDown, rID: KindMySQLUnreachable} {
		if as := r.alerts(id, k); r.isOpen(id, k) || as[0].CloseReason == "" {
			t.Errorf("server %d: %s during a refusal = %+v, want closed with a reason", id, k, as)
		}
	}
	hold(refused, 5)
	hold(func(s *proto.HealthSnapshot) { s.MySQLOK, s.MySQLRefused, s.MySQLError = true, false, "" }, 1)
	for _, id := range ids {
		if as := r.alerts(id, KindMySQLRefused); r.isOpen(id, KindMySQLRefused) || as[0].CloseReason != "" {
			t.Errorf("server %d: mysql_refused after the login works = %+v, want recovered", id, as)
		}
	}
}
