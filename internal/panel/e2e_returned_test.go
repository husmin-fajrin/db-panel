package panel

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	healthmon "github.com/husmin-fajrin/db-panel/internal/panel/monitor"
)

// TestE2EReturnedOldMasterQuarantinedAgain: after a planned promote the old
// master's machine is put back as it was before (MySQL's data directory and
// option file, the agent's files), as a restored VM snapshot would: it is a
// writable master again, and the panel puts the quarantine back on its own.
func TestE2EReturnedOldMasterQuarantinedAgain(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	p, m, ra := e.p, e.master, e.ra
	// The snapshot, crash-consistent as a VM's is: agent and mysqld stopped
	// dead, the files copied, both started again.
	m.agent.stop(t)
	killMySQL(t, m.inst)
	snapshot := t.TempDir()
	copyTree(t, m.inst.DataDir, filepath.Join(snapshot, "data"))
	copyTree(t, m.agent.dir, filepath.Join(snapshot, "agent"))
	config, err := os.ReadFile(m.inst.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	restartMySQL(t, m.inst)
	m.agent.start(t)
	e.promotePlannedTo(t, ra)
	if _, open := openAlert(t, p, healthmon.KindMasterReturned, m.srv()); open {
		t.Fatal("master_returned open after an honest promote")
	}

	m.agent.stop(t)
	killMySQL(t, m.inst)
	if err := os.WriteFile(m.inst.ConfigFile, config, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []struct{ from, to string }{{"data", m.inst.DataDir}, {"agent", m.agent.dir}} {
		if err := os.RemoveAll(dir.to); err != nil {
			t.Fatal(err)
		}
		copyTree(t, filepath.Join(snapshot, dir.from), dir.to)
	}
	restartMySQL(t, m.inst)
	if v := globalVar(t, m.db, "super_read_only"); v != "OFF" {
		t.Fatalf("super_read_only of the restored old master = %s; the restore did not take", v)
	}
	if role := readPin(t, m.agent.dir, "role"); role != "master" {
		t.Fatalf("restored role pin = %q, want master", role)
	}

	m.agent.start(t)
	waitVar(t, m.db, "super_read_only", "ON")
	waitForWithin(t, e2eWait, "master_returned saying the quarantine is back", func() bool {
		a, open := openAlert(t, p, healthmon.KindMasterReturned, m.srv())
		return open && strings.Contains(a.Message, "Karantina sudah terpasang lagi.")
	})
	e.wantQuarantined(t, m)
	if role := readPin(t, m.agent.dir, "role"); role != "quarantined" {
		t.Fatalf("role pin after the panel's quarantine = %q", role)
	}
	if line, file := startLockOnDisk(t, m); !line || !file {
		t.Fatalf("start lock after the panel's quarantine: line %v, file %v", line, file)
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
