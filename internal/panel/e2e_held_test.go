package panel

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
)

// heldDetach is "Lepas replika" of n over the UI (mode "keep" leaves its
// replication running and its pin replica; "stop" stops and resets it and
// releases the pin to unassigned), and then the agent's hold record on n, as
// a promote that did not finish leaves it (Task D5 fix round 1, P237).
func (e *e2ePromoteTopology) heldDetach(t *testing.T, n *e2eNode, mode string, promoting bool) {
	t.Helper()
	path := "/replicas/" + strconv.FormatInt(n.srv(), 10)
	if status, body := e.ui.post(path+"/detach", url.Values{"confirm_name": {n.name}, "mode": {mode},
		"confirm_token": {e.ui.confirmToken(web.ActDetach, "replica", n.srv())}}); status != http.StatusSeeOther {
		t.Fatalf("Lepas replika of %s = %d:\n%s", n.name, status, pageText(body))
	}
	if _, err := e.p.Store.GetReplicaByServer(n.srv()); err == nil {
		t.Fatalf("%s still has a replica row after Lepas replika", n.name)
	}
	pins, err := mysql.LoadPins(n.agent.dir)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Hour)
	if promoting {
		if err := pins.WritePromoting(mysql.Promoting{Mode: "planned", OldSource: e.master.addr(), At: at}); err != nil {
			t.Fatal(err)
		}
	}
	if err := pins.WriteHold(mysql.Hold{OldSource: e.master.addr(), At: at, Cause: mysql.HoldCauseFound}); err != nil {
		t.Fatal(err)
	}
}

// tryCreateReplica posts "Buat replika" of master onto target and returns
// the job's final state and log without failing the test, so a measurement
// can report what the agent or the panel answered.
func (e *e2ePromoteTopology) tryCreateReplica(t *testing.T, master, target *e2eNode) (store.Job, string) {
	t.Helper()
	_, vals := e.replicaForm(t, master, target, false)
	id := e.ui.postJob("/masters/"+strconv.FormatInt(master.srv(), 10)+"/replicas", vals)
	job := waitJob(t, e.p, id, e2eCreateTimeout, func(j store.Job) bool {
		e.ui.approveJobAck(j, false, false)
		return true
	})
	return job, jobLogText(t, e.p, id)
}

// TestE2EHeldWithoutRowBuatReplika (Task D5 fix round 1, measurement (a)):
// a server held by the agent that has no replica row in the panel, without a
// promote record, is made a replica again by "Buat replika" from the master
// it follows: the job ends at the closing mysql.startReplica, the agent
// answers HoldReleased (P140 in the log), and both records are gone. Once
// with the pin replica (Lepas replika without stopping) and once with the
// pin unassigned without a channel (Lepas replika with stopping).
func TestE2EHeldWithoutRowBuatReplika(t *testing.T) {
	e := startE2EPromoteTopology(t)
	for _, c := range []struct {
		node *e2eNode
		mode string
		pin  string
	}{{e.rb, "keep", "replica"}, {e.ra, "stop", "unassigned"}} {
		t.Run(c.pin, func(t *testing.T) {
			e.heldDetach(t, c.node, c.mode, false)
			pins, _ := mysql.LoadPins(c.node.agent.dir)
			t.Logf("pin of %s before Buat replika: %q", c.node.name, pins.Role())
			job, log := e.tryCreateReplica(t, e.master, c.node)
			t.Logf("job %s ended %s: %s\n%s", job.ID, job.Status, job.Error, log)
			if job.Status != store.JobSucceeded {
				t.Fatalf("Buat replika onto the held server (pin %s) ended %s: %s", c.pin, job.Status, job.Error)
			}
			if !strings.Contains(log, "Agent membuktikan server ini tidak memuat transaksi sendiri; replikasi dijalankan lagi.") {
				t.Errorf("log lacks P140")
			}
			if _, ok, err := pins.ReadHold(); ok || err != nil {
				t.Errorf("hold record after the job: %v, %v; want none", ok, err)
			}
			if _, ok, err := pins.ReadPromoting(); ok || err != nil {
				t.Errorf("promote record after the job: %v, %v; want none", ok, err)
			}
		})
	}
}

// TestE2EHeldWithPromoteRecordWithoutRowBuatReplika (Task D5 fix round 1,
// measurement (b)): the same server with a promote record on file as well.
// "Buat replika" is refused with P183, which names root's way: set-role
// quarantined at the server, then the load again with root's approval. The
// test follows that way to its end through the panel.
func TestE2EHeldWithPromoteRecordWithoutRowBuatReplika(t *testing.T) {
	e := startE2EPromoteTopology(t)
	n := e.rb
	e.heldDetach(t, n, "keep", true)

	job, log := e.tryCreateReplica(t, e.master, n)
	t.Logf("first job %s ended %s: %s\n%s", job.ID, job.Status, job.Error, log)
	if job.Status != store.JobFailed || !strings.Contains(job.Error+log, "sudo dbpanel agent set-role quarantined") {
		t.Fatalf("Buat replika onto the held server with a promote record: %s: %s; want a refusal naming set-role quarantined", job.Status, job.Error)
	}

	var out, errOut strings.Builder
	seams, _ := nodeCLISeams(n)
	if rc := agent.RunCLIWith([]string{"set-role", "quarantined", "--ya", "--dir", n.agent.dir}, strings.NewReader(""), &out, &errOut,
		seams); rc != 0 {
		t.Fatalf("set-role quarantined exited %d\nstdout:\n%s\nstderr:\n%s", rc, out.String(), errOut.String())
	}
	pins, _ := mysql.LoadPins(n.agent.dir)
	t.Logf("pin after set-role quarantined: %q", pins.Role())

	job, log = e.tryCreateReplica(t, e.master, n)
	t.Logf("second job %s ended %s: %s\n%s", job.ID, job.Status, job.Error, log)
	for i := 0; job.Status == store.JobFailed && approveCodeOf(job.Error+log) != "" && i < 3; i++ {
		approveOn(t, n, approveCodeOf(job.Error+log))
		form := e.ui.retryForm(job.ID, n.srv(), false)
		if status, body := e.ui.post("/jobs/"+job.ID+"/retry", form); status != http.StatusSeeOther {
			t.Fatalf("Ulangi = %d:\n%s", status, pageText(body))
		}
		job = waitJob(t, e.p, job.ID, e2eCreateTimeout, func(j store.Job) bool { e.ui.approveJobAck(j, false, false); return true })
		log = jobLogText(t, e.p, job.ID)
		t.Logf("after approval and Ulangi: %s: %s\n%s", job.Status, job.Error, log)
	}
	if job.Status != store.JobSucceeded {
		t.Fatalf("the way P183 names did not reach its end: %s: %s", job.Status, job.Error)
	}
	pins, _ = mysql.LoadPins(n.agent.dir)
	_, held, _ := pins.ReadHold()
	_, promoting, _ := pins.ReadPromoting()
	t.Logf("after the job: pin %q, hold %v, promote record %v", pins.Role(), held, promoting)
	if held || promoting {
		t.Errorf("records remain after the job: hold %v, promote record %v", held, promoting)
	}
}

// heldNeedsRepointNoChannel makes n, a replica row of the master, what a
// held server left behind by a master change is: no replication channel, a
// hold record (and with promoting a promote record too), the source pin on
// the old master, and its row needs_repoint. Its agent is restarted so that
// it reads the pins from disk.
func (e *e2ePromoteTopology) heldNeedsRepointNoChannel(t *testing.T, n *e2eNode, oldMaster *e2eNode, promoting bool) {
	t.Helper()
	execSQL(t, n.db, "STOP REPLICA", "RESET REPLICA ALL")
	n.agent.stop(t)
	pins, err := mysql.LoadPins(n.agent.dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := pins.SetRole("replica"); err != nil {
		t.Fatal(err)
	}
	if err := pins.SetSource("127.0.0.1", oldMaster.inst.Port); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Hour)
	if promoting {
		if err := pins.WritePromoting(mysql.Promoting{Mode: "planned", OldSource: oldMaster.addr(), At: at}); err != nil {
			t.Fatal(err)
		}
	}
	if err := pins.WriteHold(mysql.Hold{OldSource: oldMaster.addr(), At: at, Cause: mysql.HoldCauseFound}); err != nil {
		t.Fatal(err)
	}
	n.agent.start(t)
	if err := e.p.Store.SetReplicaState(n.srv(), store.ReplicaNeedsRepoint, ""); err != nil {
		t.Fatal(err)
	}
}

// TestE2EHeldNeedsRepointNoChannelLeaveThenCreateRefused (Task D5 fix round
// 2, R145 stop rule): the exit "Lepas replika, then Buat replika from the
// new master" does NOT work for a held replica whose row needs_repoint and
// whose channel is gone. replika-a is made the new master (its own
// topology); replika-b is the held server, its source pin on the old master.
// Lepas replika is offered; with the stop option and a promote record the
// agent refuses it (P183); otherwise the server is released, but the new
// master's Buat replika is refused by the agent's source pin (it names
// set-source) or by the promote record (P183). So no P241 is shown there.
func TestE2EHeldNeedsRepointNoChannelLeaveThenCreateRefused(t *testing.T) {
	e := startE2EPromoteTopology(t)
	nm, held := e.ra, e.rb
	path := "/replicas/" + strconv.FormatInt(nm.srv(), 10)
	if status, body := e.ui.post(path+"/detach", url.Values{"confirm_name": {nm.name}, "mode": {"stop"},
		"confirm_token": {e.ui.confirmToken(web.ActDetach, "replica", nm.srv())}}); status != http.StatusSeeOther {
		t.Fatalf("Lepas replika of %s = %d:\n%s", nm.name, status, pageText(body))
	}
	// The accounts of the old master came with the copy; the new master makes
	// its own replication account, and is open for writes (its replica
	// settings kept it locked).
	execSQL(t, nm.db, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF", "DROP USER IF EXISTS 'dbpanel_repl'@'%'")
	prepareID := e.ui.prepareMaster(nm.srv())
	job := waitJob(t, e.p, prepareID, e2ePrepareTimeout, func(j store.Job) bool { e.ui.approveJob(j); return true })
	if job.Status != store.JobSucceeded {
		t.Fatalf("prepare_master of the new master ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, e.p, prepareID))
	}
	takeHealthReports(t, e.p, nm.srv(), 1)
	execSQL(t, nm.db, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF")
	e.connectRoot(t, nm)

	for _, c := range []struct {
		mode      string
		promoting bool
		// wantDetach: Lepas replika is accepted; wantInError: what the agent's
		// refusal of the load or of Lepas replika says.
		wantDetach  bool
		wantInError string
	}{
		{"stop", false, true, "sudo dbpanel agent set-source <host:port>"},
		{"keep", false, true, "sudo dbpanel agent set-source <host:port>"},
		{"stop", true, false, ""},
		{"keep", true, true, "sudo dbpanel agent set-role quarantined"},
	} {
		name := fmt.Sprintf("detach %s, promote record %v", c.mode, c.promoting)
		e.heldNeedsRepointNoChannel(t, held, e.master, c.promoting)
		heldPath := "/replicas/" + strconv.FormatInt(held.srv(), 10)
		if !strings.Contains(e.ui.get(heldPath), heldPath+"/detach") {
			t.Errorf("%s: Lepas replika is not offered on the page", name)
		}
		status, _ := e.ui.post(heldPath+"/detach", url.Values{"confirm_name": {held.name}, "mode": {c.mode},
			"confirm_token": {e.ui.confirmToken(web.ActDetach, "replica", held.srv())}})
		if (status == http.StatusSeeOther) != c.wantDetach {
			t.Errorf("%s: Lepas replika answered %d, want accepted %v", name, status, c.wantDetach)
			continue
		}
		if !c.wantDetach {
			if _, err := e.p.Store.GetReplicaByServer(held.srv()); err != nil {
				t.Errorf("%s: the row is gone after a refused Lepas replika: %v", name, err)
			}
			continue
		}
		job, log := e.tryCreateReplica(t, nm, held)
		if job.Status != store.JobFailed || !strings.Contains(job.Error, c.wantInError) {
			t.Errorf("%s: Buat replika under the new master ended %s: %q; want a failure naming %q\n%s", name, job.Status, job.Error, c.wantInError, log)
		}
	}
}
