package mysql_test

import (
	"bytes"
	"errors"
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

// wantP479Start is P479 (not in the spec) up to its why: P464's form when
// the note is gone (or never stood) but the armed entries root was shown
// could not be removed.
const wantP479Start = "MySQL server ini sudah bisa ditulis, tetapi tanda kandidat promote di daftar tanda kunci promote server ini tidak bisa dihapus ("

// wantP479End is P479 after its why.
const wantP479End = "). Perbaiki sebabnya lalu jalankan perintah ini lagi. Bila MySQL server ini dikunci lagi atau menyala ulang selama tanda itu ada, agent menganggap kandidat itu mungkin sudah membuka tulis: ia menjaga MySQL server ini baca-saja, dan server ini tidak bisa dibuka dari panel.\n"

// TestUnlockArmedRemovalBlockedNamesTheMark (ruling R292 point 4, review
// I-1): on a writable master not started since, a young entry is exempt
// after ya (no note is written) and the opening goes on; when its removal
// then fails (the agent directory cannot be written), the text names the
// mark that stays, not a note that does not exist, and no note is written.
func TestUnlockArmedRemovalBlockedNamesTheMark(t *testing.T) {
	r := newLGRig(t, nil)
	armRig(t, r)
	newLeftSeam(t, mysql.PromoteMarker{Kind: mysql.MarkerNobody})
	now := time.Now()
	bootIs(t, now.Add(-2*time.Hour).Unix())
	putArmed(t, r.dir, armLine(leftoverNonce, armUUID, now.Add(-10*time.Second)))
	blocked := errors.New("read-only file system")
	armed := filepath.Join(r.dir, mysql.ArmedMarkerFile)
	t.Cleanup(mysql.SetSyncDirErr(func(string) error {
		if _, err := os.Lstat(armed); os.IsNotExist(err) {
			return blocked
		}
		return nil
	}))
	code, out, errOut := runUnlockCLI(t, r.dir, r.h, "ya\n")
	if code != 1 || !strings.Contains(out, armUUID) {
		t.Fatalf("unlock-master = %d, stdout %q, stderr %q; want 1 after the question", code, out, errOut)
	}
	if !strings.HasPrefix(errOut, wantP479Start) || !strings.HasSuffix(errOut, wantP479End) || !strings.Contains(errOut, blocked.Error()) {
		t.Errorf("stderr %q; want P479 with %q", errOut, blocked)
	}
	if strings.Contains(errOut, "catatan") {
		t.Errorf("stderr %q names a note; none was written", errOut)
	}
	if got := fileBytes(t, r.dir, mysql.LeftoverNoteFile); got != "absent" {
		t.Errorf("note %q; want none (the young entry is exempt)", got)
	}
}
