package agent

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// unlock-master on a server pinned replica or quarantined that holds a
// lock-master lock (candidate "cli"): P347 is the question (role), P348 the
// end, P349 what --ya bypasses (role). Written out in full, so a change to
// the code's text fails the test.
const (
	unlockP347 = "Server ini dipin sebagai %s dan dikunci dengan lock-master. Perintah ini hanya menghapus berkas kunci " +
		"itu; MySQL server ini tidak dibuka dan tidak diubah, jadi tetap baca-saja (read-only) bila sekarang begitu. " +
		"Sesudah kunci ini dihapus, kunci itu tidak lagi menahan server ini baca-saja bila kelak ia menjadi master " +
		"(lewat promote atau sudo dbpanel agent set-role master). Ketik ya untuk melanjutkan, atau apa saja untuk " +
		"membatalkan: "
	unlockP348 = "Kunci lock-master dihapus. MySQL server ini tidak diubah."
	unlockP349 = "Perhatian: kunci lock-master dihapus dari server yang dipin %s tanpa bertanya; kunci itu tidak lagi " +
		"menahan server ini baca-saja (read-only) bila kelak ia menjadi master. MySQL server ini tidak diubah."
	// unlockP351 is unlock-master's refusal on a server that is not a
	// master and holds no promote lock: the role.
	unlockP351 = "server ini dipin sebagai %s dan tidak menyimpan kunci promosi; unlock-master tidak mengubah apa pun di sini"
)

// cliLock is a lock-master lock as lock-master writes it.
func cliLock() mysql.PromoteLock {
	return mysql.PromoteLock{Candidate: mysql.CLILockCandidate, Deadline: time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second)}
}

// TestUnlockMasterRemovesCLILockOnReplicaAndQuarantined (M1, C10-checkfirst,
// B-L149): on a server pinned replica or quarantined, a lock-master lock is
// removed by unlock-master after it asks P347: "ya" removes the lock file
// under its flock and opens no MySQL connection (P348; MySQL's flags are not
// touched); any other answer cancels with P3 and keeps the file; a role or
// lock changed while root read the question is refused and keeps the file;
// --ya removes it without asking, saying P349, then P348.
func TestUnlockMasterRemovesCLILockOnReplicaAndQuarantined(t *testing.T) {
	noMySQL(t)
	l := cliLock()
	for _, role := range []string{"replica", "quarantined"} {
		question := fmt.Sprintf(unlockP347, role)

		for _, input := range []string{"ya\n", "  ya  \n", "ya"} {
			dir, _ := pinnedWithLock(t, role, l)
			code, out, errOut := runSetRole(input, "unlock-master", "--dir", dir)
			if code != 0 || out != question+unlockP348+"\n" || errOut != "" {
				t.Errorf("%s, answer %q: code %d, stdout %q, stderr %q; want 0, P347 then P348", role, input, code, out, errOut)
			}
			if got := lockFile(t, dir); got != "" {
				t.Errorf("%s, answer %q: lock file %q, want gone", role, input, got)
			}
			if got := pinnedRole(t, dir); got != role {
				t.Errorf("%s, answer %q: role %q, want it kept", role, input, got)
			}
		}

		for _, input := range []string{"", "\n", "tidak\n", "y\n"} {
			dir, _ := pinnedWithLock(t, role, l)
			before := lockFile(t, dir)
			code, out, errOut := runSetRole(input, "unlock-master", "--dir", dir)
			if code != 1 || out != question+unlockCancelledP3+"\n" || errOut != "" {
				t.Errorf("%s, answer %q: code %d, stdout %q, stderr %q; want 1, P347 then P3", role, input, code, out, errOut)
			}
			if got := lockFile(t, dir); got != before {
				t.Errorf("%s, answer %q: lock file %q, want %q kept", role, input, got, before)
			}
		}

		rearmed := l
		rearmed.Deadline = l.Deadline.Add(time.Hour)
		newRole := "replica"
		if role == "replica" {
			newRole = "quarantined"
		}
		for _, c := range []struct {
			name   string
			change func(p *mysql.Pins) error
			want   string
		}{
			{"lock removed", func(p *mysql.Pins) error { return p.ClearLock() }, unlockChangedP4},
			{"lock-master again", func(p *mysql.Pins) error { return p.WriteLock(rearmed) }, unlockChangedP4},
			{"candidate's lock", func(p *mysql.Pins) error { return p.WriteLock(candidateLock()) }, unlockChangedP4},
			{"role changed", func(p *mysql.Pins) error { return p.SetRole(newRole) }, setRoleChanged},
			{"pinned master", func(p *mysql.Pins) error { return p.SetRole("master") }, setRoleChanged},
		} {
			dir, p := pinnedWithLock(t, role, l)
			var changed string
			in := &hookReader{r: strings.NewReader("ya\n"), f: func() {
				if err := c.change(p); err != nil {
					t.Error(err)
				}
				changed = lockFile(t, dir)
			}}
			var stdout, stderr bytes.Buffer
			code := RunCLI([]string{"unlock-master", "--dir", dir}, in, &stdout, &stderr)
			if code != 1 || stdout.String() != question || stderr.String() != c.want+"\n" {
				t.Errorf("%s, %s: code %d, stdout %q, stderr %q; want 1, P347, then %q", role, c.name, code, stdout.String(), stderr.String(), c.want)
			}
			if got := lockFile(t, dir); got != changed {
				t.Errorf("%s, %s: lock file %q, want %q as the change left it", role, c.name, got, changed)
			}
		}

		dir, _ := pinnedWithLock(t, role, l)
		code, out, errOut := runSetRole("", "unlock-master", "--ya", "--dir", dir)
		if want := fmt.Sprintf(unlockP349, role) + "\n"; code != 0 || out != unlockP348+"\n" || errOut != want {
			t.Errorf("%s, --ya: code %d, stdout %q, stderr %q; want 0, P348, and P349 on stderr", role, code, out, errOut)
		}
		if got := lockFile(t, dir); got != "" {
			t.Errorf("%s, --ya: lock file %q, want gone", role, got)
		}
	}
}

// TestUnlockMasterCLILockRemovalFailsP350: a lock-master lock whose file
// cannot be removed (its flock cannot be had) is said with P350, naming the
// rerun, and the file stays.
func TestUnlockMasterCLILockRemovalFailsP350(t *testing.T) {
	noMySQL(t)
	dir, _ := pinnedWithLock(t, "replica", cliLock())
	before := lockFile(t, dir)
	// The flock file is a directory: the flock cannot be opened.
	if err := os.Remove(filepath.Join(dir, mysql.LockFlockFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, mysql.LockFlockFile), 0o700); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runSetRole("", "unlock-master", "--ya", "--dir", dir)
	const head, tail = "Kunci lock-master gagal dihapus (", "); MySQL server ini tidak diubah. Jalankan lagi: sudo dbpanel agent unlock-master\n"
	if code != 1 || out != "" || !strings.HasPrefix(errOut, head) || !strings.HasSuffix(errOut, tail) {
		t.Errorf("code %d, stdout %q, stderr %q; want 1 and P350", code, out, errOut)
	}
	if got := lockFile(t, dir); got != before {
		t.Errorf("lock file %q, want %q kept", got, before)
	}
}

// lock-master's success lines, per role: the master's (and an unassigned
// server's) line names unlock-master, which opens the lock there; P352 on a
// replica or quarantined server, where unlock-master removes only the lock
// file; P353 when the pins cannot be read (the cause), where unlock-master
// refuses until they can.
const (
	lockDoneMaster = "master dikunci (super_read_only, juga setelah restart); buka dengan: sudo dbpanel agent unlock-master"
	lockDoneP352   = "server ini dikunci (super_read_only, juga setelah restart); hapus kunci ini dengan: sudo dbpanel agent " +
		"unlock-master (di server ini perintah itu hanya menghapus berkas kunci; MySQL tidak dibuka)"
	lockDoneP353 = "server ini dikunci (super_read_only, juga setelah restart), tetapi pin peran server ini tidak bisa dibaca " +
		"(%v); unlock-master menolak membuka atau menghapus kunci ini sampai pin itu bisa dibaca lagi"
	// wantP354 is P345 for a server pinned replica or quarantined, naming
	// the removal unlock-master does there.
	wantP354 = wantP345 + " Kunci ini bisa dihapus dengan sudo dbpanel agent unlock-master bila tidak lagi diperlukan; " +
		"di server ini perintah itu hanya menghapus berkas kunci dan tidak membuka MySQL."
)

// TestLockMasterSuccessLineNamesWorkingExit (M1 b): lock-master's success
// line names, per role, the command that works there, and that command
// does what the line says: on a master or an unassigned server
// unlock-master opens MySQL; on a replica or quarantined server it removes
// the lock file after asking and leaves MySQL read-only; with pins that
// cannot be read the line names no command and unlock-master refuses.
func TestLockMasterSuccessLineNamesWorkingExit(t *testing.T) {
	for _, role := range []string{"master", "unassigned", "replica", "quarantined", "unreadable"} {
		t.Run(role, func(t *testing.T) {
			pinRole := role
			if role == "unassigned" || role == "unreadable" {
				pinRole = ""
			}
			r := newMarkerRig(t, markerRigOpts{role: pinRole})
			want := lockDoneMaster
			switch role {
			case "replica", "quarantined":
				want = lockDoneP352
			case "unreadable":
				writePinFiles(t, r.dir, map[string]string{mysql.RoleFile: "master\n", mysql.SourceFile: "garbage\n"})
				_, cause := r.p.RoleErr()
				if cause == nil {
					t.Fatal("the pins read")
				}
				want = fmt.Sprintf(lockDoneP353, cause)
			}
			code, out, errOut := runMain("lock-master", "--dir", r.dir)
			if code != 0 || out != want+"\n" || errOut != "" {
				t.Fatalf("lock-master = %d, stdout %q, stderr %q; want 0 and %q", code, out, errOut, want)
			}
			r.wantFlags(t, true, true)
			code, out, errOut = runRoot("ya\n", "unlock-master", "--dir", r.dir)
			switch role {
			case "master", "unassigned":
				if code != 0 || lockFile(t, r.dir) != "" {
					t.Errorf("unlock-master = %d, %q, %q; want 0 and the lock gone", code, out, errOut)
				}
				r.wantFlags(t, false, false)
			case "replica", "quarantined":
				if code != 0 || out != fmt.Sprintf(unlockP347, role)+unlockP348+"\n" || lockFile(t, r.dir) != "" {
					t.Errorf("unlock-master = %d, %q, %q; want 0, P347, P348 and the lock gone", code, out, errOut)
				}
				r.wantFlags(t, true, true)
			default:
				if code != 1 || !strings.HasPrefix(errOut, "pin peran tidak bisa dibaca") || lockFile(t, r.dir) == "" {
					t.Errorf("unlock-master = %d, %q, %q; want the unreadable pins refused, the lock kept", code, out, errOut)
				}
				r.wantFlags(t, true, true)
			}
		})
	}
}
