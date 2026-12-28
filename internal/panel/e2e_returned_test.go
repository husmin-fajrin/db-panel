package panel

import (
	"context"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	healthmon "github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// snapshotRestore takes a crash-consistent copy of n as a VM snapshot
// would (the agent and mysqld stopped dead; MySQL's data directory, its
// option file and start-lock file, the agent's files) and returns the call
// that puts it back.
func snapshotRestore(t *testing.T, n *e2eNode) (restore func()) {
	t.Helper()
	lock, err := mysql.StartLockPath(n.inst.Layout())
	if err != nil {
		t.Fatal(err)
	}
	dirs := []struct{ name, path string }{{"data", n.inst.DataDir}, {"agent", n.agent.dir}}
	files := []string{n.inst.ConfigFile, lock}
	stop := func() {
		n.agent.stop(t)
		killMySQL(t, n.inst)
	}
	start := func() {
		restartMySQL(t, n.inst)
		n.agent.start(t)
	}
	saved := t.TempDir()
	stop()
	for _, d := range dirs {
		copyTree(t, d.path, filepath.Join(saved, d.name))
	}
	content := map[string][]byte{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		content[f] = b
	}
	start()
	return func() {
		t.Helper()
		stop()
		for _, d := range dirs {
			if err := os.RemoveAll(d.path); err != nil {
				t.Fatal(err)
			}
			copyTree(t, filepath.Join(saved, d.name), d.path)
		}
		for _, f := range files {
			b, had := content[f]
			if !had {
				if err := os.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
					t.Fatal(err)
				}
				continue
			}
			if err := os.WriteFile(f, b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		restartMySQL(t, n.inst)
		if v := globalVar(t, n.db, "super_read_only"); v != "OFF" {
			t.Fatalf("super_read_only of the restored %s = %s; the restore did not take", n.name, v)
		}
		if role := readPin(t, n.agent.dir, "role"); role != "master" {
			t.Fatalf("restored role pin = %q, want master", role)
		}
		n.agent.start(t)
	}
}

// copyTree copies from to the new directory to with owners and modes (mysqld
// owns its data directory; the agent refuses a key file others can read).
func copyTree(t *testing.T, from, to string) {
	t.Helper()
	if out, err := exec.Command("cp", "-a", from, to).CombinedOutput(); err != nil {
		t.Fatalf("copy %s: %v: %s", from, err, out)
	}
}

func wantQuarantineOnDisk(t *testing.T, n *e2eNode) {
	t.Helper()
	if role := readPin(t, n.agent.dir, "role"); role != "quarantined" {
		t.Fatalf("role pin = %q, want quarantined", role)
	}
	if line, file := startLockOnDisk(t, n); !line || !file {
		t.Fatalf("start lock: line %v, file %v", line, file)
	}
}

// pressRequarantine presses "Pasang karantina lagi" on n's page.
func (e *e2ePromoteTopology) pressRequarantine(t *testing.T, n *e2eNode) {
	t.Helper()
	id := strconv.FormatInt(n.srv(), 10)
	if page := e.ui.get("/servers/" + id); !strings.Contains(page, `action="/servers/`+id+`/requarantine"`) {
		t.Fatalf("no Pasang karantina lagi button:\n%s", pageText(page))
	}
	loc := e.ui.postRedirect("/servers/"+id+"/requarantine",
		url.Values{"confirm_token": {e.ui.confirmToken(web.ActRequarantine, "server", n.srv())}})
	if loc != "/servers/"+id+"?pesan=karantina-terpasang" {
		t.Fatalf("Pasang karantina lagi redirected to %q", loc)
	}
}

// leftWritable checks that the panel left n writable through several rounds.
func (e *e2ePromoteTopology) leftWritable(t *testing.T, n *e2eNode) {
	t.Helper()
	time.Sleep(45 * time.Second)
	if v := globalVar(t, n.db, "super_read_only"); v != "OFF" {
		t.Fatalf("super_read_only = %s: the panel locked the server by itself", v)
	}
	if role := readPin(t, n.agent.dir, "role"); role != "master" {
		t.Fatalf("role pin = %q, want master", role)
	}
	if strings.Contains(e.logs.String(), "quarantine sent again") {
		t.Fatal("the panel sent a quarantine by itself")
	}
}

// TestE2EReturnedOldMasterWarnedThenQuarantinedByButton: after a planned
// promote the old master's machine is put back as it was before, as a
// restored VM snapshot would: it is a writable master again and the agent
// knows nothing of the promote. The panel only warns, and "Pasang karantina
// lagi" locks it.
func TestE2EReturnedOldMasterWarnedThenQuarantinedByButton(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	p, m, ra := e.p, e.master, e.ra
	restore := snapshotRestore(t, m)
	e.promotePlannedTo(t, ra)
	if _, open := openAlert(t, p, healthmon.KindMasterReturned, m.srv()); open {
		t.Fatal("master_returned open after an honest promote")
	}
	wantQuarantineOnDisk(t, m)

	restore()
	waitForWithin(t, e2eWait, "master_returned saying the server came back without a record", func() bool {
		a, open := openAlert(t, p, healthmon.KindMasterReturned, m.srv())
		return open && strings.Contains(a.Message, "kembali tanpa catatan pembukaan") &&
			strings.Contains(a.Message, "Panel tidak menguncinya sendiri")
	})
	e.leftWritable(t, m)
	e.pressRequarantine(t, m)
	waitVar(t, m.db, "super_read_only", "ON")
	e.wantQuarantined(t, m)
	wantQuarantineOnDisk(t, m)
}

// TestE2EPendingQuarantineSentRightAfterACheck: the old master missed its
// quarantine (dead at an emergency promote); its agent connects within
// seconds of a check of it ("Periksa sekarang", which spends CheckNow's 10 s
// slot), and the quarantine goes out without waiting.
func TestE2EPendingQuarantineSentRightAfterACheck(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	m, ra, rb := e.master, e.ra, e.rb
	e.waitReplicasSeen(t)
	m.agent.stop(t)
	killMySQL(t, m.inst)
	for _, n := range []*e2eNode{ra, rb} {
		waitStatus(t, e.p, n.srv(), healthmon.StatusDisconnected)
	}
	id, _ := e.startPromote(t, ra, proto.PromoteEmergency, url.Values{"confirm_name": {m.name}})
	if job := waitJob(t, e.p, id, e2ePromoteTimeout, nil); job.Status != store.JobSucceeded {
		t.Fatalf("emergency promote ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, e.p, id))
	}
	restartMySQL(t, m.inst)
	if err := e.p.Monitor.CheckNow(context.Background(), m.srv()); err == nil {
		t.Fatal("a check of a disconnected agent succeeded")
	}
	m.agent.start(t)
	waitForWithin(t, 30*time.Second, "the pending quarantine right after a check", func() bool {
		return globalVar(t, m.db, "super_read_only") == "ON" && readPin(t, m.agent.dir, "role") == "quarantined"
	})
	wantQuarantineOnDisk(t, m)
}

// TestE2EPendingQuarantineReleasedWhileAway: the old master missed its
// quarantine, and root opened it (set-role master) while its agent was away:
// at the connect the panel waits for the report, warns, and does not lock it.
func TestE2EPendingQuarantineReleasedWhileAway(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	p, m, ra, rb := e.p, e.master, e.ra, e.rb
	e.waitReplicasSeen(t)
	m.agent.stop(t)
	killMySQL(t, m.inst)
	for _, n := range []*e2eNode{ra, rb} {
		waitStatus(t, p, n.srv(), healthmon.StatusDisconnected)
	}
	id, _ := e.startPromote(t, ra, proto.PromoteEmergency, url.Values{"confirm_name": {m.name}})
	if job := waitJob(t, p, id, e2ePromoteTimeout, nil); job.Status != store.JobSucceeded {
		t.Fatalf("emergency promote ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, p, id))
	}
	// Release times are whole seconds: well after the new master opened.
	time.Sleep(3 * time.Second)
	restartMySQL(t, m.inst)
	runCLI(t, m, 0, "set-role", "master", "--ya")
	m.agent.start(t)
	waitForWithin(t, e2eWait, "master_returned for the held quarantine", func() bool {
		a, open := openAlert(t, p, healthmon.KindMasterReturned, m.srv())
		return open && strings.Contains(a.Message, "belum dikarantina")
	})
	// Several rounds of the panel.
	time.Sleep(30 * time.Second)
	if role := readPin(t, m.agent.dir, "role"); role != "master" {
		t.Fatalf("role pin = %q: the panel locked what root opened", role)
	}
	if _, err := os.Stat(filepath.Join(m.agent.dir, mysql.RootReleaseFile)); err != nil {
		t.Fatalf("the record of the release: %v", err)
	}
}

// TestE2EReturnedNewMasterDeadNeverQuarantined: the old master is put back
// while the new master is dead, as an admin restoring it on purpose: the
// panel only warns, also after the new master returns.
func TestE2EReturnedNewMasterDeadNeverQuarantined(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	p, m, ra := e.p, e.master, e.ra
	restore := snapshotRestore(t, m)
	e.promotePlannedTo(t, ra)
	ra.agent.stop(t)
	killMySQL(t, ra.inst)

	restore()
	waitForWithin(t, e2eWait, "master_returned saying the panel will not try", func() bool {
		a, open := openAlert(t, p, healthmon.KindMasterReturned, m.srv())
		return open && strings.Contains(a.Message, "Panel tidak menguncinya sendiri")
	})
	restartMySQL(t, ra.inst)
	ra.agent.start(t)
	e.leftWritable(t, m)
}

// TestE2ERootReopenedOldMasterLeftAlone: root opens the quarantined old
// master on purpose (set-role master, unlock-master): the panel only says
// so and leaves it writable, until "Pasang karantina lagi" is pressed.
func TestE2ERootReopenedOldMasterLeftAlone(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	p, m, ra := e.p, e.master, e.ra
	e.promotePlannedTo(t, ra)

	runCLI(t, m, 0, "set-role", "master", "--ya")
	// The old master holds the mark that the candidate opened: the command
	// asks twice.
	runCLIAnswering(t, m, 0, "ya\nbuka paksa\n", "unlock-master")
	waitVar(t, m.db, "super_read_only", "OFF")
	waitForWithin(t, e2eWait, "master_returned saying root opened it", func() bool {
		a, open := openAlert(t, p, healthmon.KindMasterReturned, m.srv())
		return open && strings.Contains(a.Message, "dibuka dengan sengaja oleh root")
	})
	// Several rounds of the panel.
	time.Sleep(30 * time.Second)
	if v := globalVar(t, m.db, "super_read_only"); v != "OFF" {
		t.Fatalf("super_read_only = %s: the panel locked what root opened", v)
	}
	if role := readPin(t, m.agent.dir, "role"); role != "master" {
		t.Fatalf("role pin = %q, want master", role)
	}
	if _, err := m.db.Exec("INSERT INTO a.t VALUES (998, 'dibuka-root')"); err != nil {
		t.Fatalf("write to the server root opened: %v", err)
	}
	if strings.Contains(e.logs.String(), "quarantine sent again") {
		t.Fatal("the panel sent a quarantine by itself")
	}

	id := strconv.FormatInt(m.srv(), 10)
	page := e.ui.get("/servers/" + id)
	if !strings.Contains(page, "Server ini terbuka dan tidak dikunci panel") {
		t.Fatalf("the page does not say the server is open:\n%s", pageText(page))
	}
	loc := e.ui.postRedirect("/servers/"+id+"/ack-open",
		url.Values{"confirm_token": {e.ui.confirmToken(web.ActAckOpen, "server", m.srv())}})
	if loc != "/servers/"+id+"?pesan=peringatan-ditutup" {
		t.Fatalf("the acknowledgement redirected to %q", loc)
	}
	if _, open := openAlert(t, p, healthmon.KindMasterReturned, m.srv()); open {
		t.Fatal("master_returned open after the acknowledgement")
	}
	time.Sleep(20 * time.Second)
	if a, open := openAlert(t, p, healthmon.KindMasterReturned, m.srv()); open {
		t.Fatalf("master_returned back after the acknowledgement: %s", a.Message)
	}
	if v := globalVar(t, m.db, "super_read_only"); v != "OFF" {
		t.Fatalf("super_read_only = %s after the acknowledgement", v)
	}
	if page := e.ui.get("/servers/" + id); !strings.Contains(page, `action="/servers/`+id+`/requarantine"`) {
		t.Fatalf("no Pasang karantina lagi button:\n%s", pageText(page))
	}
	e.pressRequarantine(t, m)
	waitVar(t, m.db, "super_read_only", "ON")
	if _, err := m.db.Exec("INSERT INTO a.t VALUES (999, 'tidak-boleh')"); err == nil || !strings.Contains(err.Error(), "1290") {
		t.Fatalf("a write after the button = %v, want refused", err)
	}
	wantQuarantineOnDisk(t, m)
}
