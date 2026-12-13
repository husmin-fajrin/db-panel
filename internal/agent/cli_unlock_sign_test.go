package agent

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// P386 and P387 (review W5 U1): the question when the unlock sign is held by
// another session, and what --ya bypassed. Argument: the holder's id.
const (
	unlockP386 = "Tanda \"sedang membuka kunci\" di MySQL server ini dipegang sambungan lain (id %s): agent sedang membuka kunci promote-nya sendiri atau membuka MySQL atas perintah panel, atau sambungan lain memakai nama itu. Promote ke server lain memeriksa tanda ini sebelum membuka tulis di sana. Bila perintah ini membuka MySQL server ini tanpa tanda itu, promote ke server lain yang sedang berjalan tidak melihatnya dan bisa tetap membuka tulis, sehingga dua server menerima tulisan. Sebaiknya batalkan dan jalankan perintah ini lagi sebentar lagi. Ketik ya untuk tetap membuka tanpa tanda itu, atau apa saja untuk membatalkan: "
	unlockP387 = "Perhatian: tanda \"sedang membuka kunci\" di MySQL server ini dipegang sambungan lain (id %s); MySQL dibuka tanpa tanda itu. Promote ke server lain yang sedang berjalan tidak melihat pembukaan ini; bila server lain itu juga membuka tulis, kini ada dua server yang bisa ditulis."
)

// unlockSignHolder is IS_USED_LOCK of the unlock sign read on its own
// connection: 0 when the sign is free.
func (f *unlockFixture) unlockSignHolder() uint64 {
	f.t.Helper()
	db, err := sql.Open("mysql", f.inst.DSN())
	if err != nil {
		f.t.Fatal(err)
	}
	defer db.Close()
	var id sql.NullInt64
	if err := db.QueryRow("SELECT IS_USED_LOCK('dbpanel_promote_unlock')").Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	return uint64(id.Int64)
}

// holdUnlockSign holds the unlock sign on a session of the test's own until
// the test ends; it returns that session's id.
func (f *unlockFixture) holdUnlockSign() uint64 {
	f.t.Helper()
	db, err := sql.Open("mysql", f.inst.DSN())
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { db.Close() })
	c, err := db.Conn(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { c.Close() })
	var got int
	var id uint64
	if err := c.QueryRowContext(context.Background(), "SELECT GET_LOCK('dbpanel_promote_unlock', 0), CONNECTION_ID()").Scan(&got, &id); err != nil || got != 1 {
		f.t.Fatalf("GET_LOCK = %d, %v", got, err)
	}
	return id
}

// TestUnlockMasterOpensUnderUnlockSign (review W5 U1): with the sign free,
// unlock-master takes it, holds it while it opens (and up to the removal of
// the lock), asks nothing more, and gives it up at the end.
func TestUnlockMasterOpensUnderUnlockSign(t *testing.T) {
	f := newUnlockFixture(t)
	for _, c := range []struct {
		name  string
		role  string
		lock  mysql.PromoteLock
		input string
		want  string
	}{
		{"master, lock-master lock", "master", mysql.PromoteLock{}, "", unlockC7 + "\n"},
		{"unassigned, lock-master lock", "", mysql.PromoteLock{}, "", unlockC7 + "\n"},
		{"master, candidate lock", "master", candidateLock(), "ya\n", ""},
	} {
		dir, p := f.server(c.role, c.lock)
		var during uint64
		setVar(t, &unlockAfterOpen, func() { during = f.unlockSignHolder() })
		want := c.want
		if c.lock.Candidate != "" {
			want = oldAgentP404(t, c.lock) + fmt.Sprintf(unlockC9, c.lock.Candidate, c.lock.Deadline.Local().Format(time.RFC3339)) + unlockC7 + "\n"
		}
		code, out, errOut := runSetRole(c.input, "unlock-master", "--dir", dir)
		if code != 0 || out != want || errOut != "" {
			t.Errorf("%s: code %d, stdout %q, stderr %q; want 0, %q", c.name, code, out, errOut, want)
		}
		if during == 0 {
			t.Errorf("%s: the unlock sign read free right after the opening", c.name)
		}
		if h := f.unlockSignHolder(); h != 0 {
			t.Errorf("%s: the unlock sign still held (id %d) after the command", c.name, h)
		}
		if ro, sro := f.flags(); ro != "0" || sro != "0" {
			t.Errorf("%s: read_only %s, super_read_only %s; want 0, 0", c.name, ro, sro)
		}
		if _, ok, err := p.ReadLock(); ok || err != nil {
			t.Errorf("%s: lock after unlock %v, %v; want none", c.name, ok, err)
		}
	}
}

// TestUnlockMasterAsksWhenUnlockSignHeld (review W5 U1): with the sign held by
// another session unlock-master never waits: it asks P386 naming the holder;
// any answer but "ya" changes nothing (P3); "ya" opens without the sign;
// --ya opens without asking and says P387 once MySQL is open. Under a
// candidate's lock both questions are asked, C9 first.
func TestUnlockMasterAsksWhenUnlockSignHeld(t *testing.T) {
	f := newUnlockFixture(t)
	id := fmt.Sprint(f.holdUnlockSign())
	ask := fmt.Sprintf(unlockP386, id)

	for _, input := range []string{"tidak\n", "", "y\n"} {
		dir, _ := f.server("master", mysql.PromoteLock{})
		before := lockFile(t, dir)
		code, out, errOut := runSetRole(input, "unlock-master", "--dir", dir)
		if code != 1 || out != ask+unlockCancelledP3+"\n" || errOut != "" {
			t.Errorf("answer %q: code %d, stdout %q, stderr %q; want 1, P386 then P3", input, code, out, errOut)
		}
		if ro, sro := f.flags(); ro != "1" || sro != "1" {
			t.Errorf("answer %q: read_only %s, super_read_only %s; want 1, 1", input, ro, sro)
		}
		if after := lockFile(t, dir); after != before || after == "" {
			t.Errorf("answer %q: lock file %q, want %q unchanged", input, after, before)
		}
	}

	dir, p := f.server("master", mysql.PromoteLock{})
	if code, out, errOut := runSetRole("ya\n", "unlock-master", "--dir", dir); code != 0 || out != ask+unlockC7+"\n" || errOut != "" {
		t.Errorf("ya: code %d, stdout %q, stderr %q; want 0, P386 then C7", code, out, errOut)
	}
	if ro, sro := f.flags(); ro != "0" || sro != "0" {
		t.Errorf("ya: read_only %s, super_read_only %s; want 0, 0", ro, sro)
	}
	if _, ok, err := p.ReadLock(); ok || err != nil {
		t.Errorf("ya: lock after unlock %v, %v; want none", ok, err)
	}

	dir, _ = f.server("master", mysql.PromoteLock{})
	code, out, errOut := runSetRole("", "unlock-master", "--ya", "--dir", dir)
	if code != 0 || out != unlockC7+"\n" || errOut != fmt.Sprintf(unlockP387, id)+"\n" {
		t.Errorf("--ya: code %d, stdout %q, stderr %q; want 0, C7, P387", code, out, errOut)
	}
	if ro, sro := f.flags(); ro != "0" || sro != "0" {
		t.Errorf("--ya: read_only %s, super_read_only %s; want 0, 0", ro, sro)
	}

	l := candidateLock()
	dir, _ = f.server("master", l)
	c9 := oldAgentP404(t, l) + fmt.Sprintf(unlockC9, l.Candidate, l.Deadline.Local().Format(time.RFC3339))
	if code, out, errOut := runSetRole("ya\nya\n", "unlock-master", "--dir", dir); code != 0 || out != c9+ask+unlockC7+"\n" || errOut != "" {
		t.Errorf("candidate lock, ya twice: code %d, stdout %q, stderr %q; want 0, C9, P386, C7", code, out, errOut)
	}
	if h := f.unlockSignHolder(); fmt.Sprint(h) != id {
		t.Errorf("the test's own sign holder is %d, want %s untouched", h, id)
	}
}

// TestUnlockMasterSignHolderUnknown (review W5 U1): a holder that could not
// be read is "tidak diketahui" in P386, and an answer but "ya" opens nothing
// (no MySQL statement is sent after the sign was not had).
func TestUnlockMasterSignHolderUnknown(t *testing.T) {
	dir := t.TempDir()
	p, err := mysql.LoadPins(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.SetRole("master"); err != nil {
		t.Fatal(err)
	}
	setVar(t, &cliMySQLHost, func(string) (mysql.Host, error) { return lazyHost{}, nil })
	setVar(t, &takeCLIUnlockSign, func(context.Context, mysql.Host) (*mysql.CLIUnlockSign, string, bool, error) {
		return nil, "tidak diketahui", true, nil
	})
	code, out, errOut := runSetRole("tidak\n", "unlock-master", "--dir", dir)
	if want := fmt.Sprintf(unlockP386, "tidak diketahui") + unlockCancelledP3 + "\n"; code != 1 || out != want || errOut != "" {
		t.Errorf("code %d, stdout %q, stderr %q; want 1, %q", code, out, errOut, want)
	}
	if strings.Contains(out, "id 0") {
		t.Errorf("stdout names id 0: %q", out)
	}
}
