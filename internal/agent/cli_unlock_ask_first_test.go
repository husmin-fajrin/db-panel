package agent

import (
	"bytes"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// Ruling R292: root's unlock-master only reads before its question. The
// armed entries become the note only after "ya", under the flock, before
// dbp-nobody; a question that is declined (or a --ya that is refused) leaves
// the agent directory byte for byte as it was and sends nothing to MySQL.
// The question still names every server_uuid the conversion would have
// noted; a text that said the server holds the note says, for a server_uuid
// only the armed record holds, that it keeps the mark. Fake MySQL session,
// no mysqld.

const (
	// The second and third server_uuids of these tests.
	armedUUID2  = "11111111222233334444555555555555"
	armedUUID3  = "66666666777788889999000000000000"
	armedNonce2 = "1a1b2c3d4e5f6071"
	armedNonce3 = "2a1b2c3d4e5f6071"

	// The armed forms of the texts (ruling R292 point 3): only the clause
	// that said the server holds the note changes.
	wantP467Armed = "Sesudah ya, perintah ini hanya menghapus tanda itu; MySQL server ini tidak dibuka dan tidak diubah. Sesudah tanda itu dihapus, server ini bisa dibuka dari panel menurut aturan yang biasa. Sesudah perintah ini selesai, nyalakan lagi agent yang Anda hentikan (sudo systemctl start dbpanel-agent)."
	wantP468Armed = "Server ini dipin sebagai %s dan menyimpan tanda bahwa kandidat dengan server_uuid %s mungkin sudah membuka tulis saat server ini masih master. Perintah ini hanya menghapus tanda itu dan tidak membuka MySQL server ini; bila server dengan server_uuid itu bisa ditulis, server itu kini master: jangan jadikan server ini master lagi. Ketik ya untuk menghapus tanda itu, atau apa saja untuk membatalkan: "
	wantP473Armed = "Sesudah ya pada setiap pertanyaan berikut, perintah ini hanya menghapus tanda itu dan berkas kunci promote; MySQL server ini tidak dibuka dan tidak diubah, termasuk tanda kunci di dalamnya. Membuka server ini kelak tetap menuntut tanda itu diganti lebih dulu. Sesudah perintah ini selesai, nyalakan lagi agent yang Anda hentikan (sudo systemctl start dbpanel-agent)."
	wantP469Armed = "Tanda kandidat promote dihapus. MySQL server ini tidak diubah."
	wantP474Armed = "Server ini dipin sebagai %s dan menyimpan tanda bahwa kandidat dengan server_uuid %s mungkin sudah membuka tulis saat server ini masih master. Sesudah ya di sini dan di pertanyaan berikutnya, perintah ini menghapus tanda itu dan berkas kunci promote server ini; MySQL server ini tidak dibuka. Bila server dengan server_uuid itu bisa ditulis, server itu kini master: jangan jadikan server ini master lagi. Ketik ya untuk melanjutkan, atau apa saja untuk membatalkan: "
	wantP466Armed = "server ini menyimpan tanda bahwa kandidat dengan server_uuid %s mungkin sudah membuka tulis saat server ini masih master, jadi panel tidak boleh membukanya. Bila server dengan server_uuid itu bisa ditulis, server itu kini master: jangan buka server ini. Bila Anda sudah memastikan server itu tidak bisa ditulis, jalankan di server ini sudo dbpanel agent unlock-master (perintah itu menyebut server mana yang harus diperiksa, bertanya dulu, dan hanya menghapus tanda ini), lalu ulangi langkah ini"
	wantP462Armed = "master ini menyimpan tanda bahwa kandidat dengan server_uuid %s mungkin sudah membuka tulis, jadi panel tidak boleh membuka master ini. Bila server dengan server_uuid %s bisa ditulis, server itu kini master: jangan buka server ini. Bila Anda sudah memastikan server itu tidak bisa ditulis, jalankan di server ini sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu"

	// wantP477Start is P477 (ruling R292 point 4, not in the spec) up to the
	// note's error: a note that could not be written after "ya" on a master
	// whose MySQL the command could not read whole.
	wantP477Start = "perintah ini berhenti sebelum membuka apa pun: catatan kandidat promote dengan server_uuid %s tidak bisa ditulis ("
	// wantP477End is P477 after the note's error.
	wantP477End = "). Perbaiki direktori agent %s (ruang disk, pemilik root, izin tulis), lalu jalankan lagi di server ini: sudo dbpanel agent unlock-master\n"
)

// dirSnapshot is every entry of dir: its path, mode and (for a file) bytes.
func dirSnapshot(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		fmt.Fprintf(&b, "%s %v", rel, fi.Mode())
		if fi.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, " %q", data)
		}
		b.WriteString("\n")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// armedLineAt is one entry armed at at.
func armedLineAt(nonce, uuid string, at time.Time) string {
	return fmt.Sprintf("%s %s %d", nonce, uuid, at.Unix())
}

// mysqlWrites are the calls of the fake session that change MySQL.
func (f *fakeSession) mysqlWrites() []string {
	var out []string
	for _, c := range f.calls {
		switch c {
		case "NobodyFirst", "OpenWrites", "LockWrites", "MarkerStep", "TakeClaim":
			out = append(out, c)
		}
	}
	return out
}

// armedPool is a fake MySQL for the conversion's reads after "ya": no
// dbpanel_repl account (no -u marker), both flags ro, started at boot.
func armedPool(t *testing.T, ro bool, boot time.Time) *sql.DB {
	t.Helper()
	db, _ := armedPoolSeen(t, ro, boot)
	return db
}

// armedPoolSeen is armedPool with its fake, whose seen() lists the queries.
func armedPoolSeen(t *testing.T, ro bool, boot time.Time) (*sql.DB, *fakeSQL) {
	t.Helper()
	db, f := newFakeSQL(t)
	flag := int64(0)
	if ro {
		flag = 1
	}
	f.on("SET SESSION", func([]driver.NamedValue) (fakeRows, error) { return fakeRows{}, nil })
	f.on("SELECT host FROM mysql.user", func([]driver.NamedValue) (fakeRows, error) { return fakeRows{cols: []string{"host"}}, nil })
	f.onRow("SELECT COUNT(*)", []string{"n"}, int64(0))
	f.onRow("SELECT @@global.read_only, @@global.super_read_only", []string{"r", "s"}, flag, flag)
	now := time.Now().Unix()
	f.onRow("SELECT UNIX_TIMESTAMP()", []string{"t"}, now)
	f.onRow("SHOW GLOBAL STATUS LIKE 'Uptime'", []string{"n", "v"}, "Uptime", now-boot.Unix())
	return db, f
}

// TestUnlockDeclineChangesNothing (ruling R292 point 1): a question that is
// declined leaves the agent directory byte for byte as it was (armed record,
// note, lock file) and sends nothing to MySQL, on every path that asks.
func TestUnlockDeclineChangesNothing(t *testing.T) {
	young, old := time.Now().Add(-10*time.Second), time.Now().Add(-time.Hour)
	for _, c := range []struct {
		name  string
		role  string
		lock  mysql.PromoteLock
		note  string
		lines []string
		claim bool
		input string
	}{
		{name: "master, armed old and young, no lock file", role: "master",
			lines: []string{armedLineAt(armedTestNonce, noteTestUUID, old), armedLineAt(armedNonce2, armedUUID2, young)}, input: "tidak\n"},
		{name: "master, armed beside the note", role: "master", note: armedUUID3 + "\n",
			lines: []string{armedLineAt(armedTestNonce, noteTestUUID, young)}, input: "tidak\n"},
		{name: "master, candidate lock claimed, its entry and another", role: "master", lock: claimRuleLock(), claim: true,
			lines: []string{armedLineAt(testNonce, noteTestUUID, young), armedLineAt(armedNonce2, armedUUID2, young)}, input: "tidak\n"},
		{name: "master, candidate lock unclaimed, an old entry", role: "master", lock: claimRuleLock(),
			lines: []string{armedLineAt(armedNonce2, armedUUID2, old)}, input: "nanti\n"},
		{name: "replica, armed", role: "replica",
			lines: []string{armedLineAt(armedTestNonce, noteTestUUID, old)}, input: "tidak\n"},
		{name: "replica, candidate lock claimed, armed, second question declined", role: "replica", lock: claimRuleLock(), claim: true,
			lines: []string{armedLineAt(armedNonce2, armedUUID2, old)}, input: "ya\ntidak\n"},
		{name: "unassigned, armed", role: "",
			lines: []string{armedLineAt(armedTestNonce, noteTestUUID, old)}, input: "tidak\n"},
		// A lock-master lock (review m-4 of ruling R292): on a master, and on a
		// replica or quarantined server (cliElsewhere), at either question.
		{name: "master, lock-master lock, armed", role: "master", lock: cliLock(),
			lines: []string{armedLineAt(armedTestNonce, noteTestUUID, young)}, input: "tidak\n"},
		{name: "replica, lock-master lock, armed, first question declined", role: "replica", lock: cliLock(),
			lines: []string{armedLineAt(armedTestNonce, noteTestUUID, old)}, input: "tidak\n"},
		{name: "replica, lock-master lock, armed, second question declined", role: "replica", lock: cliLock(),
			lines: []string{armedLineAt(armedTestNonce, noteTestUUID, old)}, input: "ya\ntidak\n"},
		{name: "quarantined, lock-master lock, armed beside the note", role: "quarantined", lock: cliLock(), note: armedUUID3 + "\n",
			lines: []string{armedLineAt(armedTestNonce, noteTestUUID, young)}, input: "ya\ntidak\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newUnlockRig(t, c.role, c.lock)
			if c.claim {
				r.claimed(wantP404LeaseLost)
			}
			if c.note != "" {
				putNote(t, r, c.note)
			}
			putArmedCLI(t, r.dir, c.lines...)
			before := dirSnapshot(t, r.dir)
			code, out, errOut := r.run(c.input)
			if code != 1 || !strings.Contains(out, unlockMasterCancelled) {
				t.Fatalf("code %d, stdout %q, stderr %q; want 1 and cancelled", code, out, errOut)
			}
			if after := dirSnapshot(t, r.dir); after != before {
				t.Errorf("the agent directory changed on a declined question:\nbefore %s\nafter  %s", before, after)
			}
			if w := r.fs.mysqlWrites(); len(w) != 0 || r.fs.opened {
				t.Errorf("MySQL calls %q, opened %v; want no write", w, r.fs.opened)
			}
		})
	}
}

// TestUnlockArmedConvertedAfterYa (ruling R292 points 1 and 2): while root
// reads the question nothing is noted and the armed record is as it was;
// after "ya" the entries are the note before dbp-nobody (inside the flock),
// and the end state is as before the ruling: opened, note and entries gone.
func TestUnlockArmedConvertedAfterYa(t *testing.T) {
	for _, role := range []string{"master", "replica"} {
		t.Run(role, func(t *testing.T) {
			r := newUnlockRig(t, role, mysql.PromoteLock{})
			putArmedCLI(t, r.dir, armedLineCLI(armedTestNonce, noteTestUUID))
			armedBefore, err := os.ReadFile(filepath.Join(r.dir, mysql.ArmedMarkerFile))
			if err != nil {
				t.Fatal(err)
			}
			reads := 0
			in := &guardReader{r: strings.NewReader("ya\n"), f: func() {
				reads++
				now, _ := os.ReadFile(filepath.Join(r.dir, mysql.ArmedMarkerFile))
				if noteStands(t, r) || !bytes.Equal(now, armedBefore) {
					t.Errorf("at the question: note %v, armed %q; want no note and the record as it was", noteStands(t, r), now)
				}
			}}
			convertedAtNobody := false
			r.fs.probe = func(call string) {
				if call == "NobodyFirst" {
					convertedAtNobody = noteStands(t, r) && !armedExists(t, r.dir) && !r.flockFree()
				}
			}
			var stdout, stderr bytes.Buffer
			code := mainUnlockMaster([]string{"--dir", r.dir}, in, &stdout, &stderr)
			if code != 0 || reads == 0 || stderr.Len() != 0 {
				t.Fatalf("code %d, reads %d, stdout %q, stderr %q", code, reads, stdout.String(), stderr.String())
			}
			if role == "master" && (!convertedAtNobody || !r.fs.opened) {
				t.Errorf("converted under the flock at dbp-nobody %v, opened %v; want both", convertedAtNobody, r.fs.opened)
			}
			if noteStands(t, r) || armedExists(t, r.dir) {
				t.Errorf("note %v, armed %v; want both gone", noteStands(t, r), armedExists(t, r.dir))
			}
		})
	}
}

// TestUnlockQuestionNamesEveryArmedUUID (ruling R292 point 3): the texts
// before the question name every server_uuid the conversion would have put
// in the note (the note's first, then each armed entry with no lock file of
// its nonce), and never the entry of the lock that stands.
func TestUnlockQuestionNamesEveryArmedUUID(t *testing.T) {
	t.Run("master, no lock file", func(t *testing.T) {
		r := newUnlockRig(t, "master", mysql.PromoteLock{})
		putNote(t, r, armedUUID3+"\n")
		putArmedCLI(t, r.dir, armedLineCLI(armedTestNonce, noteTestUUID), armedLineAt(armedNonce2, armedUUID2, time.Now()),
			armedLineCLI(armedNonce3, armedUUID3))
		code, out, _ := r.run("tidak\n")
		list := armedUUID3 + ", " + noteTestUUID + ", " + armedUUID2
		want := p404Note(list) + "\n" + fmt.Sprintf(wantP463, list) + unlockMasterCancelled + "\n"
		if code != 1 || out != want {
			t.Errorf("code %d, stdout %q; want %q", code, out, want)
		}
	})
	t.Run("master, candidate lock beside its own entry and another", func(t *testing.T) {
		l := claimRuleLock()
		r := newUnlockRig(t, "master", l)
		putArmedCLI(t, r.dir, armedLineCLI(l.Nonce, noteTestUUID), armedLineCLI(armedNonce2, armedUUID2))
		code, out, _ := r.run("tidak\n")
		want := wantP404Text(armedUUID2, wantP404LeaseLost, "tidak ada", "tidak ada") + "\n" + askC9(l) + unlockMasterCancelled + "\n"
		if code != 1 || out != want {
			t.Errorf("code %d, stdout %q; want %q", code, out, want)
		}
	})
	t.Run("replica", func(t *testing.T) {
		r := newUnlockRig(t, "replica", mysql.PromoteLock{})
		putArmedCLI(t, r.dir, armedLineCLI(armedTestNonce, noteTestUUID), armedLineCLI(armedNonce2, armedUUID2))
		code, out, _ := r.run("tidak\n")
		list := noteTestUUID + ", " + armedUUID2
		want := wantP404NonMasterText(list, wantP404LeaseLost, "tidak ada (berkas kunci tidak ada)", "tidak ada")
		want = want[:strings.Index(want, "Sesudah ya, perintah ini")] + wantP467Armed + "\n" + fmt.Sprintf(wantP468Armed, "replica", list) + unlockMasterCancelled + "\n"
		if code != 1 || out != want {
			t.Errorf("code %d, stdout %q; want %q", code, out, want)
		}
	})
}

// TestUnlockArmedFormTexts (ruling R292 point 3): with a server_uuid that
// only the armed record holds, P467, P468, P473 and P474 say that the server
// keeps the mark, not that it holds the note; with the note alone they are
// as before.
func TestUnlockArmedFormTexts(t *testing.T) {
	t.Run("candidate lock on a replica, armed only", func(t *testing.T) {
		l := claimRuleLock()
		r := newUnlockRig(t, "replica", l)
		putArmedCLI(t, r.dir, armedLineCLI(armedTestNonce, noteTestUUID))
		code, out, errOut := r.run("ya\nya\n")
		want := p404NoteOnly(noteTestUUID, "tidak ada", false)
		want = want[:strings.Index(want, "Sesudah ya, perintah ini")] + wantP473Armed + "\n" + fmt.Sprintf(wantP474Armed, "replica", noteTestUUID) +
			fmt.Sprintf(unlockStaleLockAsk, "replica", l.Candidate, l.Deadline.Local().Format(time.RFC3339)) +
			unlockStaleLockDone + "\n" + wantP469Armed + "\n"
		if code != 0 || out != want || errOut != "" {
			t.Fatalf("code %d, stdout %q, stderr %q; want %q", code, out, errOut, want)
		}
		if noteStands(t, r) || armedExists(t, r.dir) {
			t.Errorf("note %v, armed %v; want both gone", noteStands(t, r), armedExists(t, r.dir))
		}
	})
	t.Run("replica, note only: as before", func(t *testing.T) {
		r := newUnlockRig(t, "replica", mysql.PromoteLock{})
		putNote(t, r, noteTestUUID+"\n")
		putArmedCLI(t, r.dir, armedLineCLI(armedTestNonce, noteTestUUID))
		code, out, _ := r.run("tidak\n")
		want := p404NoteOnly(noteTestUUID, "tidak ada (berkas kunci tidak ada)", false) + "\n" + fmt.Sprintf(wantP468, "replica", noteTestUUID) + unlockMasterCancelled + "\n"
		if code != 1 || out != want {
			t.Errorf("code %d, stdout %q; want %q", code, out, want)
		}
	})
	t.Run("empty role, armed only", func(t *testing.T) {
		got := noteQuestionFor(mysql.LeftoverNote{UUIDs: []string{noteTestUUID}, ArmedOnly: []string{noteTestUUID}}, "", false)
		want := strings.Replace(fmt.Sprintf(wantP468Armed, "X", noteTestUUID), "dipin sebagai X", "tidak dipin ke peran apa pun", 1)
		if got != want {
			t.Errorf("%q; want %q", got, want)
		}
	})
}

// TestUnlockArmedFormClausesInBase: every clause the armed form replaces
// stands in the text it is replaced in, once, so that a later edit of a text
// cannot silently keep its note form.
func TestUnlockArmedFormClausesInBase(t *testing.T) {
	n := mysql.LeftoverNote{UUIDs: []string{noteTestUUID}}
	for name, c := range map[string]struct {
		base  string
		pairs [][2]string
	}{
		"P467": {textP467, [][2]string{{textNoteGoes, textArmedGoes}, {textNoteGone, textArmedGone}}},
		"P468": {textP468, [][2]string{{textNoteHolds, textArmedHolds}, {textNoteGoes, textArmedGoes}, {textNoteAsk, textArmedAsk}}},
		"P473": {textP473, [][2]string{{textNoteGoes, textArmedGoes}}},
		"P474": {textP474, [][2]string{{textNoteHolds, textArmedHolds}, {textNoteGoes, textArmedGoes}}},
		"P466": {mysql.LeftoverNoteNonMasterText(n), [][2]string{{textNoteHolds, textArmedHolds}, {textNoteGoesThis, textArmedGoesThis}}},
		"P462": {mysql.LeftoverNoteText(n), [][2]string{{textNoteHolds, textArmedHolds}}},
	} {
		for _, p := range c.pairs {
			if strings.Count(c.base, p[0]) != 1 {
				t.Errorf("%s: %q stands %d times in %q; want once", name, p[0], strings.Count(c.base, p[0]), c.base)
			}
		}
	}
}

// TestUnlockYaRefusedUnderArmedChangesNothing (ruling R284 3.5 with R292
// point 1; replaces TestUnlockMasterYaRefusedUnderArmed): --ya is refused
// under an armed entry as under a note, and the refusal writes nothing: P462
// on a master, P466 elsewhere, each in its armed form when a server_uuid is
// only in the armed record.
func TestUnlockYaRefusedUnderArmedChangesNothing(t *testing.T) {
	for _, c := range []struct {
		name, role string
		lines      []string
		want       string
	}{
		{"master", "master", []string{armedLineCLI(armedTestNonce, noteTestUUID)}, fmt.Sprintf(wantP462Armed, noteTestUUID, noteTestUUID)},
		{"master, unreadable record", "master", []string{"bukan baris"}, ""},
		{"replica", "replica", []string{armedLineCLI(armedTestNonce, noteTestUUID)}, fmt.Sprintf(wantP466Armed, noteTestUUID)},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newUnlockRig(t, c.role, mysql.PromoteLock{})
			putArmedCLI(t, r.dir, c.lines...)
			before := dirSnapshot(t, r.dir)
			code, out, errOut := r.run("", "--ya")
			if code != 1 || out != "" {
				t.Errorf("code %d, stdout %q; want 1, nothing asked", code, out)
			}
			switch {
			case c.want != "" && errOut != c.want+"\n":
				t.Errorf("stderr %q; want %q", errOut, c.want+"\n")
			case c.want == "" && !strings.HasPrefix(errOut, "master ini menyimpan tanda bahwa kandidat dengan server_uuid "+wantArmedUnreadPhrase):
				t.Errorf("stderr %q; want P462 with P476's phrase", errOut)
			}
			if after := dirSnapshot(t, r.dir); after != before {
				t.Errorf("the agent directory changed on a refused --ya:\nbefore %s\nafter  %s", before, after)
			}
			if w := r.fs.mysqlWrites(); len(w) != 0 || r.fs.opened {
				t.Errorf("MySQL calls %q, opened %v", w, r.fs.opened)
			}
		})
	}
}

// TestUnlockArmedNoteFailsAfterYa (ruling R292 point 4; replaces
// TestUnlockMasterArmedNoteFailsP471 and TestCLINoteFailKeepsArmed): the
// note is written only after "ya"; when it cannot be, nothing is opened and
// the entry stays. P471 is said where its clauses hold: on a role that is
// not master (the agent then never exempts an entry), and on a master whose
// MySQL the command read whole (a note is tried only on a master read-only
// or started since the arming). On a master whose MySQL it could not read,
// the plain refusal P477.
func TestUnlockArmedNoteFailsAfterYa(t *testing.T) {
	for _, c := range []struct {
		name string
		role string
		pool func(t *testing.T) *sql.DB
		p471 bool
	}{
		{"replica", "replica", nil, true},
		{"master, MySQL read: read-only", "master", func(t *testing.T) *sql.DB { return armedPool(t, true, time.Now().Add(-2*time.Hour)) }, true},
		{"master, MySQL not read", "master", nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newUnlockRig(t, c.role, mysql.PromoteLock{})
			if c.pool != nil {
				r.fs.pool = c.pool(t)
			}
			putArmedCLI(t, r.dir, armedLineCLI(armedTestNonce, noteTestUUID))
			blockNoteCLI(t, r.dir)
			code, out, errOut := r.run("ya\n")
			if code != 1 || !strings.Contains(out, "Ketik ya untuk") {
				t.Errorf("code %d, stdout %q; want 1 after the question", code, out)
			}
			// What blocks the note here is a note that cannot be read: it stands,
			// and P482 says so after the refusal.
			if i := strings.Index(errOut, "Di server ini tersimpan catatan"); i < 0 || strings.Count(errOut[i:], "\n") != 1 {
				t.Errorf("stderr %q; want P482 last", errOut)
			} else {
				errOut = errOut[:i]
			}
			if c.p471 {
				wantP471CLI(t, errOut, noteTestUUID, r.dir)
			} else if !strings.HasPrefix(errOut, fmt.Sprintf(wantP477Start, noteTestUUID)) || !strings.HasSuffix(errOut, fmt.Sprintf(wantP477End, r.dir)) {
				t.Errorf("stderr %q; want P477", errOut)
			}
			if !armedExists(t, r.dir) || r.fs.opened || len(r.fs.mysqlWrites()) != 0 {
				t.Errorf("armed %v, opened %v, MySQL %q; want the entry kept, nothing sent", armedExists(t, r.dir), r.fs.opened, r.fs.mysqlWrites())
			}
		})
	}
	t.Run("replica, --ya", func(t *testing.T) {
		r := newUnlockRig(t, "replica", mysql.PromoteLock{})
		putArmedCLI(t, r.dir, armedLineCLI(armedTestNonce, noteTestUUID))
		blockNoteCLI(t, r.dir)
		code, out, errOut := r.run("", "--ya")
		if code != 1 || out != "" || !strings.HasPrefix(errOut, "server ini menyimpan tanda bahwa kandidat dengan server_uuid "+noteTestUUID) {
			t.Errorf("code %d, stdout %q, stderr %q; want P466 in its armed form", code, out, errOut)
		}
		if !armedExists(t, r.dir) {
			t.Error("the armed entry was removed")
		}
	})
}

// TestUnlockArmedYoungExemptAfterYa (ruling R292 point 4, P-1): after "ya",
// where the command reads MySQL it applies the young-entry exemption as
// lock-master does: a young entry on a master that reads writable and was not
// started since is not noted (so no note write can fail and no P471 is
// said); the opening goes on and the entry, whose server_uuid root was
// shown, goes after it (A8). An old entry there is cleared (A5), not noted.
func TestUnlockArmedYoungExemptAfterYa(t *testing.T) {
	for _, age := range []time.Duration{10 * time.Second, time.Hour} {
		t.Run(age.String(), func(t *testing.T) {
			r := newUnlockRig(t, "master", mysql.PromoteLock{})
			r.fs.pool = armedPool(t, false, time.Now().Add(-2*time.Hour))
			putArmedCLI(t, r.dir, armedLineAt(armedTestNonce, noteTestUUID, time.Now().Add(-age)))
			notedAtNobody := true
			r.fs.probe = func(call string) {
				if call == "NobodyFirst" {
					notedAtNobody = noteStands(t, r)
				}
			}
			code, out, errOut := r.run("ya\n")
			if code != 0 || errOut != "" || !strings.Contains(out, fmt.Sprintf(wantP463, noteTestUUID)) {
				t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
			}
			if notedAtNobody {
				t.Error("the entry was noted although the master reads writable and was not started since")
			}
			if !r.fs.opened || noteStands(t, r) || armedExists(t, r.dir) {
				t.Errorf("opened %v, note %v, armed %v; want opened, both gone", r.fs.opened, noteStands(t, r), armedExists(t, r.dir))
			}
		})
	}
}

// TestUnlockArmedRestartedNotedNotLockedAfterYa (ruling R292 points 2 and 4):
// on a master that reads writable but was started after the arming, the
// entry is noted after "ya" (not exempt) and MySQL is not locked by the
// conversion (no Rule A-boot lock from the command: root has just answered
// ya to opening this master); the opening goes on and both go after it.
func TestUnlockArmedRestartedNotedNotLockedAfterYa(t *testing.T) {
	r := newUnlockRig(t, "master", mysql.PromoteLock{})
	var pool *fakeSQL
	r.fs.pool, pool = armedPoolSeen(t, false, time.Now().Add(-10*time.Second))
	putArmedCLI(t, r.dir, armedLineAt(armedTestNonce, noteTestUUID, time.Now().Add(-time.Hour)))
	notedAtNobody := false
	r.fs.probe = func(call string) {
		if call == "NobodyFirst" {
			notedAtNobody = noteStands(t, r)
		}
	}
	code, out, errOut := r.run("ya\n")
	if code != 0 || errOut != "" {
		t.Fatalf("code %d, stdout %q, stderr %q; want 0 (the conversion sent no lock statement)", code, out, errOut)
	}
	if !notedAtNobody {
		t.Error("the entry of a master started since its arming was not noted before dbp-nobody")
	}
	for _, q := range pool.seen() {
		// LockWrites starts with its session's lock_wait_timeout.
		if strings.Contains(q, "lock_wait_timeout") || strings.Contains(q, "PERSIST") || strings.Contains(q, "SET GLOBAL") {
			t.Errorf("the conversion began to lock MySQL (%q); want reads only", q)
		}
	}
	if !r.fs.opened || noteStands(t, r) || armedExists(t, r.dir) {
		t.Errorf("opened %v, note %v, armed %v; want opened, both gone", r.fs.opened, noteStands(t, r), armedExists(t, r.dir))
	}
}
