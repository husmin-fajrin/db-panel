package agent

import (
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

const (
	originB = "10.0.0.4:3306"
	originC = "10.0.0.5:3306"

	wantOldMasterQuestion = "Server ini bekas master; sesudah itu server " + originB + " menjadi master. " +
		"Keduanya mungkin masing-masing memuat data yang tidak ada di yang lain: jangan membuang data salah satunya, " +
		"dan jangan membuka server ini untuk ditulis, sebelum data keduanya diperiksa. "
	wantUnclearQuestion = "Agent tidak bisa memastikan server ini bekas replika atau bekas master: catatannya (sumber " + originB + ") tidak menyebutnya. "
	wantReplicaQuestion = "Server ini bekas replika (dilepas dari replika " + originB + " pada "
	notACopy            = "salinan master lain"
)

// quarantinedMaster is a server that was the master when the panel
// quarantined it under originB, never rebuilt.
func quarantinedMaster(t *testing.T) (string, *mysql.Pins) {
	t.Helper()
	dir := roleDir(t, "master")
	p, err := mysql.LoadPins(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.SetQuarantined(originB); err != nil {
		t.Fatal(err)
	}
	return dir, p
}

// What set-role master says of the recorded source follows what this server
// was: only a server that followed it is called a former replica, whose data
// is a copy; an old master that was never rebuilt is not, and a record that
// does not tell is not guessed about.
func TestSetRoleMasterSaysWhatTheServerWas(t *testing.T) {
	stubNoMysqldInstalled(t)
	stubProbe(t, false)
	unassigned := []string{"set-role", "unassigned"}

	check := func(name, out, want string, never ...string) {
		t.Helper()
		if !strings.Contains(out, want) {
			t.Errorf("%s: set-role master prints %q, want %q", name, out, want)
		}
		for _, n := range never {
			if strings.Contains(out, n) {
				t.Errorf("%s: set-role master says %q: %q", name, n, out)
			}
		}
	}

	dir, _ := quarantinedMaster(t)
	check("old master", setRoleSteps(t, dir, unassigned), wantOldMasterQuestion, notACopy, "bekas replika")

	// Root's own steps in between do not make its data a copy.
	dir, _ = quarantinedMaster(t)
	check("old master, set-role replica", setRoleSteps(t, dir, []string{"set-role", "replica"}, unassigned),
		wantOldMasterQuestion, notACopy, "bekas replika")
	dir, _ = quarantinedMaster(t)
	check("old master, another source", setRoleSteps(t, dir, []string{"set-source", originC}, unassigned),
		wantOldMasterQuestion, notACopy, "sebagai replika")
	if out := setRoleSteps(t, dir); !strings.Contains(out, originC) {
		t.Errorf("the source root pinned since is not named: %q", out)
	}

	// A real replica keeps its sentence.
	dir = roleDir(t, "replica")
	writePinFiles(t, dir, map[string]string{mysql.SourceFile: originB + "\n"})
	check("replica", setRoleSteps(t, dir, unassigned), wantReplicaQuestion, "bekas master")

	// Records of an agent before the mark, and a quarantine it began.
	dir = roleDir(t, "unassigned")
	writePinFiles(t, dir, map[string]string{mysql.FormerReplicaFile: `{"source":"` + originB + `","at":"2026-12-01T10:00:00Z"}` + "\n"})
	check("old record", setRoleSteps(t, dir), wantUnclearQuestion, notACopy)
	for _, steps := range [][][]string{{unassigned}, {{"set-role", "replica"}, unassigned}} {
		dir = roleDir(t, "quarantined")
		writePinFiles(t, dir, map[string]string{mysql.SourceFile: originB + "\n"})
		check("old quarantine", setRoleSteps(t, dir, steps...), wantUnclearQuestion, notACopy)
	}

	// A claimed old master: the other server is named, not as its master.
	dir, _ = quarantinedMaster(t)
	writeRecord(t, dir, mysql.FormerReplica{At: recordAt, CandidateUUID: testCandidate})
	out := setRoleSteps(t, dir, unassigned)
	check("claimed", out, originB, notACopy, "sebagai replika")
	check("claimed", out, testCandidate)

	// A master that root made a replica and released without a source has no
	// evidence, as before: set-role master asks nothing.
	dir = roleDir(t, "master")
	if out := setRoleSteps(t, dir, []string{"set-role", "replica"}, unassigned); pinnedRole(t, dir) != "master" {
		t.Errorf("a master released by root is asked about: %q", out)
	}
}
