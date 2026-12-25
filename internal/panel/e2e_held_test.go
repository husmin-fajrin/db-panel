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
	healthmon "github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/proto"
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
	if err := pins.SetSource(oldMaster.host, oldMaster.inst.Port); err != nil {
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

// makeNewMaster turns nm, a replica of the master, into the master of the
// topology's next generation the way the three-step exit's test needs it:
// detached with Lepas replika (stop), its replica settings gone, prepared as
// a master by the panel and open for writes, root connected.
func (e *e2ePromoteTopology) makeNewMaster(t *testing.T, nm *e2eNode) {
	t.Helper()
	path := "/replicas/" + strconv.FormatInt(nm.srv(), 10)
	if status, body := e.ui.post(path+"/detach", url.Values{"confirm_name": {nm.name}, "mode": {"stop"},
		"confirm_token": {e.ui.confirmToken(web.ActDetach, "replica", nm.srv())}}); status != http.StatusSeeOther {
		t.Fatalf("Lepas replika of %s = %d:\n%s", nm.name, status, pageText(body))
	}
	// A former replica is not made master by the panel alone (plan 5b-3d,
	// spec 5.6): root says so on the server first.
	runCLI(t, nm, 0, "set-role", "master", "--ya")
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
}

// TestE2EHeldNeedsRepointNoChannelThreeStepExit (Task D5 fix round 3, R146):
// the exit P241 names, end to end. replika-a is made the new master;
// replika-b is held with its row needs_repoint, no channel, no promote
// record, its source pin on the old master. (1) Lepas replika (stop) is
// accepted; Buat replika from the new master is refused by the source pin
// until (2) root runs set-source with the new master's address through the
// CLI; then (3) Buat replika ends with the hold released (P140) and the
// replication running from the new master.
func TestE2EHeldNeedsRepointNoChannelThreeStepExit(t *testing.T) {
	e := startE2EPromoteTopology(t)
	nm, held := e.ra, e.rb
	e.makeNewMaster(t, nm)

	e.heldNeedsRepointNoChannel(t, held, e.master, false)
	heldPath := "/replicas/" + strconv.FormatInt(held.srv(), 10)
	if !strings.Contains(e.ui.get(heldPath), heldPath+"/detach") {
		t.Fatal("step 1: Lepas replika is not offered on the page")
	}
	if status, body := e.ui.post(heldPath+"/detach", url.Values{"confirm_name": {held.name}, "mode": {"stop"},
		"confirm_token": {e.ui.confirmToken(web.ActDetach, "replica", held.srv())}}); status != http.StatusSeeOther {
		t.Fatalf("step 1: Lepas replika = %d:\n%s", status, pageText(body))
	}

	// Without step 2 the agent refuses, naming set-source.
	job, log := e.tryCreateReplica(t, nm, held)
	if job.Status != store.JobFailed || !strings.Contains(job.Error+log, "sudo dbpanel agent set-source") {
		t.Fatalf("without set-source, Buat replika ended %s: %q; want a refusal naming set-source\n%s", job.Status, job.Error, log)
	}

	// Step 2: root, on the server, through the CLI.
	var out, errOut strings.Builder
	seams, _ := nodeCLISeams(held)
	if rc := agent.RunCLIWith([]string{"set-source", nm.addr(), "--dir", held.agent.dir}, strings.NewReader(""), &out, &errOut,
		seams); rc != 0 {
		t.Fatalf("set-source exited %d\nstdout:\n%s\nstderr:\n%s", rc, out.String(), errOut.String())
	}

	// Step 3.
	job, log = e.tryCreateReplica(t, nm, held)
	t.Logf("step 3 job %s ended %s: %s\n%s", job.ID, job.Status, job.Error, log)
	if job.Status != store.JobSucceeded {
		t.Fatalf("step 3: Buat replika from the new master ended %s: %s", job.Status, job.Error)
	}
	if !strings.Contains(log, "Agent membuktikan server ini tidak memuat transaksi sendiri; replikasi dijalankan lagi.") {
		t.Errorf("the job log does not say the hold was released (P140)")
	}
	pins, _ := mysql.LoadPins(held.agent.dir)
	_, isHeld, _ := pins.ReadHold()
	if isHeld {
		t.Error("the hold record remains after step 3")
	}
	var port int
	var ioState, applier string
	if err := held.db.QueryRow("SELECT c.PORT, s.SERVICE_STATE, a.SERVICE_STATE FROM performance_schema.replication_connection_configuration c "+
		"JOIN performance_schema.replication_connection_status s USING (CHANNEL_NAME) "+
		"JOIN performance_schema.replication_applier_status a USING (CHANNEL_NAME)").Scan(&port, &ioState, &applier); err != nil {
		t.Fatalf("replication of %s: %v", held.name, err)
	}
	if port != nm.inst.Port || ioState != "ON" || applier != "ON" {
		t.Errorf("replication on %s: source port %d, io %s, applier %s; want the new master %d, ON, ON", held.name, port, ioState, applier, nm.inst.Port)
	}
}

// TestE2EHeldThenEmergencyPromote (Task D6): replika-b is detached, so
// replika-a is the only replica row; replika-a is held (its promote record
// and hold record on file, replication stopped) and the master's MySQL
// crashes. The emergency promote screen offers replika-a, its dialog says
// P163 (with the held time; no second sentence while it holds nothing of its
// own), and the promote succeeds: replika-a takes writes and the agent's
// records are gone.
func TestE2EHeldThenEmergencyPromote(t *testing.T) {
	e := startE2EPromoteTopology(t)
	m, ra, rb := e.master, e.ra, e.rb
	e.waitReplicasSeen(t)

	// replika-b leaves the panel: its row is gone, replication left running.
	if status, body := e.ui.post("/replicas/"+strconv.FormatInt(rb.srv(), 10)+"/detach", url.Values{"confirm_name": {rb.name},
		"mode": {"keep"}, "confirm_token": {e.ui.confirmToken(web.ActDetach, "replica", rb.srv())}}); status != http.StatusSeeOther {
		t.Fatalf("Lepas replika of %s = %d:\n%s", rb.name, status, pageText(body))
	}

	// replika-a is held as a promote that did not finish leaves it.
	execSQL(t, ra.db, "STOP REPLICA")
	ra.agent.stop(t)
	pins, err := mysql.LoadPins(ra.agent.dir)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Hour)
	if err := pins.WritePromoting(mysql.Promoting{Mode: "emergency", OldSource: m.addr(), At: at}); err != nil {
		t.Fatal(err)
	}
	if err := pins.WriteHold(mysql.Hold{OldSource: m.addr(), At: at, Cause: mysql.HoldCauseFound}); err != nil {
		t.Fatal(err)
	}
	ra.agent.start(t)
	waitStatus(t, e.p, ra.srv(), healthmon.StatusHeld)

	// The master's MySQL crashes; its agent stays online.
	killMySQL(t, m.inst)
	waitForWithin(t, e2eWait, "the master's report of MySQL down", func() bool {
		v, ok := e.p.Monitor.View(m.srv())
		return ok && v.Snap != nil && !v.Snap.MySQLOK
	})
	waitStatus(t, e.p, ra.srv(), healthmon.StatusHeld)

	promotePath := "/masters/" + strconv.FormatInt(m.srv(), 10) + "/promote"
	page := e.ui.get(promotePath)
	held := time.Unix(pinsHeldSince(t, ra), 0).Local().Format("02-01-2006 15:04")
	wantP163 := "Server ini ditahan sejak " + held + " dan tidak menerima data dari master sejak itu: semua tulisan ke master " +
		"sesudahnya tidak ikut. Ia boleh dipromosikan karena tidak ada replika lain yang terdaftar di panel."
	if !strings.Contains(page, wantP163) {
		t.Fatalf("the emergency dialog lacks P163 %q:\n%s", wantP163, textOf(page))
	}
	if strings.Contains(page, "masih terdaftar di panel dan bisa memuat data yang lebih baru") {
		t.Fatalf("the screen refuses replika-a with P168:\n%s", textOf(page))
	}

	id, _ := e.startPromote(t, ra, proto.PromoteEmergency, url.Values{"confirm_name": {m.name}})
	job := waitJob(t, e.p, id, e2ePromoteTimeout, nil)
	if job.Kind != orchestrator.KindPromoteEmergency || job.Status != store.JobSucceeded {
		t.Fatalf("promote job %s ended %s: %s\n%s", job.Kind, job.Status, job.Error, jobLogText(t, e.p, id))
	}
	if v := globalVar(t, ra.db, "super_read_only"); v != "OFF" {
		t.Errorf("replika-a super_read_only = %s after the promote, want OFF", v)
	}
	if topo, err := e.p.Store.GetTopologyByMaster(ra.srv()); err != nil || topo.MasterServerID != ra.srv() {
		t.Errorf("topology master after the promote: %+v, %v; want replika-a", topo, err)
	}
	pins, _ = mysql.LoadPins(ra.agent.dir)
	if _, held, _ := pins.ReadHold(); held {
		t.Error("the hold record remains after the promote")
	}
	if _, promoting, _ := pins.ReadPromoting(); promoting {
		t.Error("the promote record remains after the promote")
	}
}

// pinsHeldSince is the time of the hold record on n's agent.
func pinsHeldSince(t *testing.T, n *e2eNode) int64 {
	t.Helper()
	pins, err := mysql.LoadPins(n.agent.dir)
	if err != nil {
		t.Fatal(err)
	}
	h, ok, err := pins.ReadHold()
	if err != nil || !ok {
		t.Fatalf("hold record of %s: %v, %v", n.name, ok, err)
	}
	return h.At.Unix()
}

// TestE2EResyncAndCreateReplicaLeaveNoHold (Task D6): Resync ulang and Buat
// replika on an ordinary replica leave no hold: the agent's report carries no
// HeldSince afterwards and no hold record is on file.
func TestE2EResyncAndCreateReplicaLeaveNoHold(t *testing.T) {
	e := startE2EPromoteTopology(t)
	wantNoHold := func(t *testing.T, n *e2eNode) {
		t.Helper()
		takeHealthReports(t, e.p, n.srv(), 1)
		if v, ok := e.p.Monitor.View(n.srv()); !ok || v.Snap == nil || v.Snap.HeldSince != 0 || !v.Status.HeldSince.IsZero() {
			t.Errorf("report of %s after the job: %+v, want no HeldSince", n.name, v.Snap)
		}
		pins, _ := mysql.LoadPins(n.agent.dir)
		if _, held, _ := pins.ReadHold(); held {
			t.Errorf("%s has a hold record after the job", n.name)
		}
		if _, promoting, _ := pins.ReadPromoting(); promoting {
			t.Errorf("%s has a promote record after the job", n.name)
		}
	}

	resyncThroughUI(t, e.p, e.ui, e.ra.srv(), e.ra.name)
	t.Run("resync", func(t *testing.T) { wantNoHold(t, e.ra) })

	rb := e.rb
	if status, body := e.ui.post("/replicas/"+strconv.FormatInt(rb.srv(), 10)+"/detach", url.Values{"confirm_name": {rb.name},
		"mode": {"stop"}, "confirm_token": {e.ui.confirmToken(web.ActDetach, "replica", rb.srv())}}); status != http.StatusSeeOther {
		t.Fatalf("Lepas replika of %s = %d:\n%s", rb.name, status, pageText(body))
	}
	e.createReplica(t, e.master, rb, false, false)
	t.Run("create", func(t *testing.T) { wantNoHold(t, rb) })
}

// TestE2EHeldNeedsRepointNoChannelWithPromoteRecord (Task D6 carried item 1):
// the held server of P241's three steps, now with a promote record on file.
// The page says P242 after P241; step 1 with the stop option and step 3 are
// refused by the agent with the sentence that names set-role quarantined (the
// way P242 points to); step 1 without the stop option is accepted; and the
// way the agent names, followed to its end, releases the server.
func TestE2EHeldNeedsRepointNoChannelWithPromoteRecord(t *testing.T) {
	e := startE2EPromoteTopology(t)
	nm, held := e.ra, e.rb
	e.makeNewMaster(t, nm)
	e.heldNeedsRepointNoChannel(t, held, e.master, true)
	heldPath := "/replicas/" + strconv.FormatInt(held.srv(), 10)
	page := textOf(e.ui.get(heldPath))
	if !strings.Contains(page, "(2) di server ini jalankan sudo dbpanel agent set-source") ||
		!strings.Contains(page, "Bila agent menolak langkah 1 (pilihan &#34;Lepas dan hentikan replikasi&#34;) atau langkah 3 dengan kalimat yang menyebut sudo dbpanel agent set-role quarantined") {
		t.Fatalf("the page lacks P241 followed by P242:\n%s", page)
	}

	detach := func(mode string) (int, string) {
		return e.ui.post(heldPath+"/detach", url.Values{"confirm_name": {held.name}, "mode": {mode},
			"confirm_token": {e.ui.confirmToken(web.ActDetach, "replica", held.srv())}})
	}
	status, body := detach("stop")
	if status != http.StatusBadRequest || !strings.Contains(pageText(body), "sudo dbpanel agent set-role quarantined") {
		t.Fatalf("step 1 with the stop option: HTTP %d, want 400 with the agent's way out:\n%s", status, pageText(body))
	}
	if status, body = detach("keep"); status != http.StatusSeeOther {
		t.Fatalf("step 1 without the stop option: HTTP %d:\n%s", status, pageText(body))
	}
	if _, err := e.p.Store.GetReplicaByServer(held.srv()); err == nil {
		t.Fatal("the replica row is still there after step 1")
	}

	// Step 3 before and after step 2: refused by the agent, naming the way out.
	for _, before := range []bool{true, false} {
		if !before {
			var out, errOut strings.Builder
			seams, _ := nodeCLISeams(held)
			if rc := agent.RunCLIWith([]string{"set-source", nm.addr(), "--dir", held.agent.dir}, strings.NewReader(""), &out, &errOut,
				seams); rc != 0 {
				t.Fatalf("set-source exited %d\n%s%s", rc, out.String(), errOut.String())
			}
		}
		job, log := e.tryCreateReplica(t, nm, held)
		if job.Status != store.JobFailed || !strings.Contains(job.Error+log, "sudo dbpanel agent set-role quarantined") {
			t.Fatalf("step 3 (before set-source %v) ended %s: %q; want the agent's refusal naming set-role quarantined\n%s",
				before, job.Status, job.Error, log)
		}
	}

	// The way the agent names: set-role quarantined, the load again, root's
	// approval, Ulangi.
	var out, errOut strings.Builder
	seams, _ := nodeCLISeams(held)
	if rc := agent.RunCLIWith([]string{"set-role", "quarantined", "--ya", "--dir", held.agent.dir}, strings.NewReader(""), &out, &errOut,
		seams); rc != 0 {
		t.Fatalf("set-role quarantined exited %d\nstdout:\n%s\nstderr:\n%s", rc, out.String(), errOut.String())
	}
	job, log := e.tryCreateReplica(t, nm, held)
	for i := 0; job.Status == store.JobFailed && approveCodeOf(job.Error+log) != "" && i < 3; i++ {
		approveOn(t, held, approveCodeOf(job.Error+log))
		form := e.ui.retryForm(job.ID, held.srv(), false)
		if status, body := e.ui.post("/jobs/"+job.ID+"/retry", form); status != http.StatusSeeOther {
			t.Fatalf("Ulangi = %d:\n%s", status, pageText(body))
		}
		job = waitJob(t, e.p, job.ID, e2eCreateTimeout, func(j store.Job) bool { e.ui.approveJobAck(j, false, false); return true })
		log = jobLogText(t, e.p, job.ID)
	}
	if job.Status != store.JobSucceeded {
		t.Fatalf("the way the agent names did not reach its end: %s: %s\n%s", job.Status, job.Error, log)
	}
	pins, _ := mysql.LoadPins(held.agent.dir)
	_, isHeld, _ := pins.ReadHold()
	_, promoting, _ := pins.ReadPromoting()
	if isHeld || promoting || pins.Role() != "replica" {
		t.Errorf("after the way: pin %q, hold %v, promote record %v; want replica, none, none", pins.Role(), isHeld, promoting)
	}
}

// promotedHeldNeedsRepoint promotes replika-a (planned, through the UI) and
// then makes replika-b what a server that was away during the promote and
// held by the agent is: replication stopped, its source and pin on the old
// master, a hold record (and with promoting a promote record too), its row
// needs_repoint. Its agent is restarted so that it reads the pins from disk.
func (e *e2ePromoteTopology) promotedHeldNeedsRepoint(t *testing.T, promoting bool) {
	t.Helper()
	e.promotePlannedTo(t, e.ra)
	n := e.rb
	execSQL(t, n.db, "STOP REPLICA",
		fmt.Sprintf("CHANGE REPLICATION SOURCE TO SOURCE_HOST = '%s', SOURCE_PORT = %d", e.master.host, e.master.inst.Port))
	n.agent.stop(t)
	pins, err := mysql.LoadPins(n.agent.dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := pins.SetSource(e.master.host, e.master.inst.Port); err != nil {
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
	n.agent.start(t)
	if err := e.p.Store.SetReplicaState(n.srv(), store.ReplicaNeedsRepoint, ""); err != nil {
		t.Fatal(err)
	}
}

// TestE2EHeldNeedsRepointArahkanSekarang (Task D6 carried item 4, a
// measurement): "Arahkan sekarang" on a held server whose row needs_repoint
// and whose channel is there, after a real planned promote of replika-a, in
// the exit cells Start (the new master answers) and MasterDown (its MySQL is
// gone), with and without a promote record: what the page says, what the
// agent answers and what is left on the server.
func TestE2EHeldNeedsRepointArahkanSekarang(t *testing.T) {
	for _, down := range []bool{false, true} {
		for _, promoting := range []bool{false, true} {
			name := fmt.Sprintf("exit Start promote record %v", promoting)
			if down {
				name = fmt.Sprintf("exit MasterDown promote record %v", promoting)
			}
			t.Run(name, func(t *testing.T) {
				e := startE2EPromoteTopology(t)
				e.promotedHeldNeedsRepoint(t, promoting)
				n := e.rb
				if down {
					// The new master is gone: its MySQL and its agent.
					killMySQL(t, e.ra.inst)
					e.ra.agent.stop(t)
					waitForWithin(t, e2eWait, "the new master's agent to be offline", func() bool { return !e.p.Hub.IsOnline(e.ra.srv()) })
				}
				// The row is needs_repoint, so the status is the store's (the
				// held status is only the one from before the row changed, gone
				// with the next report). The hold is the agent's report of it.
				waitForWithin(t, e2eWait, n.name+" reported held, its row needs_repoint", func() bool {
					v, ok := e.p.Monitor.View(n.srv())
					return ok && v.Status.Code == healthmon.StatusNeedsRepoint && v.Snap != nil && v.Snap.HeldSince > 0
				})
				wantExit := orchestrator.HeldExitStart
				if down {
					wantExit = orchestrator.HeldExitMasterDown
				}
				hv, err := e.p.Orchestrator.HeldView(n.srv())
				if err != nil || !hv.Held || hv.Exit != wantExit || hv.RowState != store.ReplicaNeedsRepoint {
					t.Fatalf("HeldView = %+v, %v; want held, exit %d, row needs_repoint", hv, err, wantExit)
				}
				path := "/replicas/" + strconv.FormatInt(n.srv(), 10)
				if page := textOf(e.ui.get(path)); !strings.Contains(page, `Jalan keluarnya: "Arahkan sekarang", selagi master baru tersambung.`) &&
					!strings.Contains(page, `Jalan keluarnya: &#34;Arahkan sekarang&#34;, selagi master baru tersambung.`) {
					t.Fatalf("the page does not name Arahkan sekarang:\n%s", page)
				}
				status, body := e.ui.post(path+"/repoint", url.Values{})
				rep, _ := e.p.Store.GetReplicaByServer(n.srv())
				pins, _ := mysql.LoadPins(n.agent.dir)
				_, isHeld, _ := pins.ReadHold()
				_, hasRecord, _ := pins.ReadPromoting()
				t.Logf("Arahkan sekarang: HTTP %d, row %s, last error %q, hold %v, promote record %v", status, rep.State, rep.LastError, isHeld, hasRecord)
				if !down {
					// The new master answers: the agent compares, finds nothing
					// the master lacks and releases both records.
					if status != http.StatusSeeOther || rep.State != store.ReplicaReady || isHeld || hasRecord {
						t.Errorf("exit Start: HTTP %d (%s), row %s, hold %v, promote record %v; want the release", status, pageText(body), rep.State, isHeld, hasRecord)
					}
					return
				}
				// The new master is gone: the login test that comes before the
				// repoint fails; the row, the hold and the promote record stay as
				// they were.
				if status != http.StatusBadRequest || rep.State != store.ReplicaNeedsRepoint || !isHeld || hasRecord != promoting ||
					!strings.Contains(rep.LastError, "akun replikasinya belum bisa dipakai") {
					t.Errorf("exit MasterDown: HTTP %d, row %s (%q), hold %v, promote record %v; want a refusal that leaves everything",
						status, rep.State, rep.LastError, isHeld, hasRecord)
				}
			})
		}
	}
}

// TestE2EHeldPinnedNewMasterResync (Task 12): a held replica whose source
// pin is the new master already (a repoint whose "needs rebuild" answer was
// lost) and whose channel still names the old master cannot be pointed again;
// "Arahkan sekarang" records it failed, and "Resync ulang" copies it and
// releases the hold. With a promote record the agent refuses the load and
// names root's way, which the same text passes on.
func TestE2EHeldPinnedNewMasterResync(t *testing.T) {
	for _, promoting := range []bool{false, true} {
		t.Run(fmt.Sprintf("promote record %v", promoting), func(t *testing.T) {
			e := startE2EPromoteTopology(t)
			e.promotedHeldNeedsRepoint(t, promoting)
			n := e.rb
			// A transaction of its own, then the pin moved as that repoint did.
			execSQL(t, n.db, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF",
				"CREATE DATABASE punya_sendiri", "SET GLOBAL super_read_only = ON")
			n.agent.stop(t)
			pins, err := mysql.LoadPins(n.agent.dir)
			if err != nil {
				t.Fatal(err)
			}
			if err := pins.SetSource(e.ra.host, e.ra.inst.Port); err != nil {
				t.Fatal(err)
			}
			n.agent.start(t)
			waitForWithin(t, e2eWait, n.name+" reported held", func() bool {
				v, ok := e.p.Monitor.View(n.srv())
				return ok && v.Snap != nil && v.Snap.HeldSince > 0
			})

			path := "/replicas/" + strconv.FormatInt(n.srv(), 10)
			status, body := e.ui.post(path+"/repoint", url.Values{})
			rep, err := e.p.Store.GetReplicaByServer(n.srv())
			if err != nil || rep.State != store.ReplicaFailed || !strings.Contains(rep.LastError, "tidak punya kanal replikasi ke master") {
				t.Fatalf("Arahkan sekarang = %d, replica %+v, %v:\n%s", status, rep, err, pageText(body))
			}

			// Resync ulang's gate reads the new master's report.
			waitForWithin(t, e2eWait, e.ra.name+" reported pinned master", func() bool {
				v, ok := e.p.Monitor.View(e.ra.srv())
				return ok && v.Snap != nil && v.Snap.RolePin == store.RoleMaster
			})
			loc := e.ui.postRedirect(path+"/resync/prepare", nil)
			var wipe []string
			for _, m := range wipeListRe.FindAllStringSubmatch(e.ui.get(loc), -1) {
				wipe = append(wipe, m[1])
			}
			start := func() string {
				// The database only this replica has is acknowledged as lost.
				return e.ui.postJob(path+"/resync", url.Values{"confirm_name": {n.name}, "wipe_list[]": wipe,
					"wipe_only[]":   {"punya_sendiri"},
					"confirm_token": {e.ui.confirmToken(web.ActResync, "replica", n.srv())}})
			}
			if !promoting {
				// The job asks before it erases the settings naming the old master.
				job := waitJob(t, e.p, start(), e2eCreateTimeout, func(j store.Job) bool { e.ui.approveJobAck(j, false, false); return true })
				if job.Status != store.JobSucceeded {
					t.Fatalf("resync ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, e.p, job.ID))
				}
			} else {
				job := waitJob(t, e.p, start(), e2eCreateTimeout, func(j store.Job) bool { e.ui.approveJobAck(j, false, false); return true })
				if log := jobLogText(t, e.p, job.ID); job.Status != store.JobFailed ||
					!strings.Contains(job.Error+log, "sudo dbpanel agent set-role quarantined") {
					t.Fatalf("resync with a promote record ended %s: %s\n%s", job.Status, job.Error, log)
				}
				var out, errOut strings.Builder
				seams, _ := nodeCLISeams(n)
				if rc := agent.RunCLIWith([]string{"set-role", "quarantined", "--ya", "--dir", n.agent.dir}, strings.NewReader(""),
					&out, &errOut, seams); rc != 0 {
					t.Fatalf("set-role quarantined exited %d\n%s%s", rc, out.String(), errOut.String())
				}
				job = waitJob(t, e.p, start(), e2eCreateTimeout, func(j store.Job) bool { e.ui.approveJobAck(j, false, false); return true })
				log := jobLogText(t, e.p, job.ID)
				for i := 0; job.Status == store.JobFailed && approveCodeOf(job.Error+log) != "" && i < 3; i++ {
					approveOn(t, n, approveCodeOf(job.Error+log))
					form := e.ui.retryForm(job.ID, n.srv(), false)
					form.Set("wipe_only[]", "punya_sendiri")
					if status, body := e.ui.post("/jobs/"+job.ID+"/retry", form); status != http.StatusSeeOther {
						t.Fatalf("Ulangi = %d:\n%s", status, pageText(body))
					}
					job = waitJob(t, e.p, job.ID, e2eCreateTimeout, func(j store.Job) bool { e.ui.approveJobAck(j, false, false); return true })
					log = jobLogText(t, e.p, job.ID)
				}
				if job.Status != store.JobSucceeded {
					t.Fatalf("the way the agent names did not reach its end: %s: %s\n%s", job.Status, job.Error, log)
				}
			}
			after, _ := mysql.LoadPins(n.agent.dir)
			_, held, _ := after.ReadHold()
			if rep, err := e.p.Store.GetReplicaByServer(n.srv()); err != nil || rep.State != store.ReplicaReady || held {
				t.Fatalf("after Resync ulang: replica %+v, %v, held %v", rep, err, held)
			}
		})
	}
}
