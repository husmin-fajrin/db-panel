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

// flapRig is a rig of one master whose reports come every 10 s.
func flapRig(t *testing.T) (r *rig, id int64, step func(kind byte)) {
	r = newRig(t)
	id, _ = r.master("db-master")
	a := r.agent(id, true, masterSnap(srcUUID+":1-100")).attach()
	a.send()
	r.m.tick()
	return r, id, func(kind byte) {
		r.clk.Add(10 * time.Second)
		a.setSnap(func(s *proto.HealthSnapshot) {
			s.MySQLOK, s.MySQLRefused, s.MySQLError = kind == 'o', kind == 'r', ""
			if kind == 'r' {
				s.MySQLError = refusedWords
			}
		})
		a.send()
		r.m.tick()
	}
}

// A master the agent cannot use raises an alert within the time a silent one
// does, however its port alternates between silent (s) and refused (r), and no
// refusal closes master_down.
func TestUnusableMasterAlwaysAlerts(t *testing.T) {
	for _, tc := range []struct{ name, cycle string }{
		{"silent", "s"}, {"refused", "r"},
		{"alternating every 20 s, silent first", "ssrr"}, {"alternating every 20 s, refused first", "rrss"},
		{"alternating every report", "rs"}, {"mostly silent", "sssr"}, {"mostly refused", "rrrrrs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, id, step := flapRig(t)
			anyOpen := func() bool { return r.isOpen(id, KindMasterDown) || r.isOpen(id, KindMySQLRefused) }
			wasDown := false
			for i := range 120 {
				kind := tc.cycle[i%len(tc.cycle)]
				step(kind)
				// The first unusable report is i = 0: 30 s later is i = 3.
				if i >= 3 && !anyOpen() {
					t.Fatalf("report %d (%c), %d s unusable: no alert", i, kind, i*10)
				}
				down := r.isOpen(id, KindMasterDown)
				if wasDown && !down {
					t.Fatalf("report %d (%c) closed master_down", i, kind)
				}
				wasDown = down
				for _, k := range []string{KindMasterDown, KindMySQLRefused} {
					if !r.isOpen(id, k) {
						continue
					}
					msg := r.openAlert(id, k).Message
					if kind == 'r' && strings.Contains(msg, "MySQL tidak menjawab") {
						t.Fatalf("report %d is a refusal and %s says %q", i, k, msg)
					}
					if kind == 's' && strings.Contains(msg, "sekarang dijawab") {
						t.Fatalf("report %d is silent and %s says %q", i, k, msg)
					}
				}
			}
			for _, k := range []string{KindMasterDown, KindMySQLRefused} {
				if n := r.count(id, k); n > 1 {
					t.Errorf("%s opened %d times in one outage", k, n)
				}
			}
			step('o')
			if anyOpen() {
				t.Error("an alert is open after the login works")
			}
		})
	}
}

// Refused, then silent: never a moment without an alert, and master_down
// follows. Silent, then refused: master_down stays, with a text that says
// what is known.
func TestRefusedThenDownAndBack(t *testing.T) {
	r, id, step := flapRig(t)
	for range 6 {
		step('r')
	}
	r.openAlert(id, KindMySQLRefused)
	for i := range 4 {
		step('s')
		if !r.isOpen(id, KindMySQLRefused) && !r.isOpen(id, KindMasterDown) {
			t.Fatalf("no alert %d reports after the port went silent", i+1)
		}
	}
	if a := r.openAlert(id, KindMasterDown); !strings.Contains(a.Message, "MySQL tidak menjawab") {
		t.Errorf("master_down = %q", a.Message)
	}
	for range 30 {
		step('r')
	}
	if a := r.openAlert(id, KindMasterDown); r.count(id, KindMasterDown) != 1 ||
		strings.Contains(a.Message, "tidak menjawab") || !strings.Contains(a.Message, "Hubungkan MySQL") {
		t.Errorf("master_down during a refusal = %q", a.Message)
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

	// A program takes the dead MySQL's port: the replica's alert no longer
	// says that MySQL does not answer, and nothing calls it recovered; the
	// master's stays.
	hold(refused, 1)
	if as := r.alerts(rID, KindMySQLUnreachable); r.isOpen(rID, KindMySQLUnreachable) || as[0].CloseReason == "" {
		t.Errorf("mysql_unreachable during a refusal = %+v, want closed with a reason", as)
	}
	r.openAlert(mID, KindMasterDown)
	hold(refused, 5)
	hold(func(s *proto.HealthSnapshot) { s.MySQLOK, s.MySQLRefused, s.MySQLError = true, false, "" }, 1)
	for _, id := range ids {
		if as := r.alerts(id, KindMySQLRefused); r.isOpen(id, KindMySQLRefused) || as[0].CloseReason != "" {
			t.Errorf("server %d: mysql_refused after the login works = %+v, want recovered", id, as)
		}
	}
}
