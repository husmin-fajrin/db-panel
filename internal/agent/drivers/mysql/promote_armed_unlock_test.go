package mysql_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// root's unlock-master over the armed record seen from the agent (ruling
// R292): the command asks before it writes anything, so a declined question
// leaves the entries to the guard's own rules, which never lock a writable
// master that was not started since. Fake MySQL (ldFake, lgFake), no mysqld.

// runUnlockCLI runs root's unlock-master on dir with answer, over host.
func runUnlockCLI(t *testing.T, dir string, host mysql.Host, answer string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	seams := agent.CLISeams{
		MySQLHost: func(string) (mysql.Host, error) { return host, nil },
		SeenPath:  filepath.Join(t.TempDir(), "replicas-seen"),
	}
	code := agent.RunCLIWith([]string{"unlock-master", "--dir", dir}, strings.NewReader(answer), &stdout, &stderr, seams)
	return code, stdout.String(), stderr.String()
}

// fileBytes is the content of dir's file name, or "absent".
func fileBytes(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if os.IsNotExist(err) {
		return "absent"
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestUnlockDeclineThenGuardKeepsMasterWritable (ruling R292 point 1, the
// defect of task-18-rereview-2 I-5): on a writable master that was not
// started since, with the entry of a lock refused a moment ago, root runs
// unlock-master and answers anything but ya. Nothing is written, and over the
// next 90 s of guard rounds no note appears and no statement is sent: the
// young entry is left alone, then cleared (A5); the master stays writable.
func TestUnlockDeclineThenGuardKeepsMasterWritable(t *testing.T) {
	r, _ := armedGuardRig(t, "master", newLdFake(false, false, "OFF", "OFF"), lgNow.Add(-2*time.Hour).Unix())
	putArmed(t, r.dir, armLine(leftoverNonce, armUUID, lgNow.Add(-10*time.Second)))
	armedBefore := fileBytes(t, r.dir, mysql.ArmedMarkerFile)

	code, out, errOut := runUnlockCLI(t, r.dir, r.h, "tidak\n")
	if code != 1 || !strings.Contains(out, armUUID) || !strings.HasSuffix(out, "Dibatalkan; kunci tidak dibuka.\n") {
		t.Fatalf("unlock-master = %d, stdout %q, stderr %q; want 1, the server_uuid named, cancelled", code, out, errOut)
	}
	if got := fileBytes(t, r.dir, mysql.ArmedMarkerFile); got != armedBefore {
		t.Errorf("armed record after the decline %q; want it as it was, %q", got, armedBefore)
	}
	wantNoteUUIDs(t, r.dir)
	for _, q := range r.f.statements() {
		if !strings.HasPrefix(q, "SET SESSION") {
			t.Errorf("the declined command sent %q", q)
		}
	}
	sent := len(r.f.statements())

	for _, at := range []time.Duration{0, 30 * time.Second, 60 * time.Second, 90 * time.Second} {
		r.round(lgNow.Add(at))
		wantNoteUUIDs(t, r.dir)
		if got := r.f.statements()[sent:]; len(got) != 0 {
			t.Errorf("guard round at +%v sent %q; want none", at, got)
		}
		if ro, sro, stRO, stSRO := r.f.flags(); ro || sro || stRO != "OFF" || stSRO != "OFF" {
			t.Errorf("guard round at +%v: flags %v %v stored %q %q; want the master writable", at, ro, sro, stRO, stSRO)
		}
		if st := r.status(); st != "" {
			t.Errorf("guard round at +%v: status %q; want none", at, st)
		}
	}
	wantArmed(t, r.dir)
}
