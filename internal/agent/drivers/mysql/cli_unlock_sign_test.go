package mysql_test

import (
	"context"
	"fmt"
	"strconv"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestCLIUnlockSignOpensOnItsSession (review W5 U1): root's unlock-master
// takes the unlock sign on its own session and sends both opening statements
// on that session; Close gives the sign up.
func TestCLIUnlockSignOpensOnItsSession(t *testing.T) {
	r := openRig(t)
	enableGeneralLog(t, r.db)
	sign, holder, held, err := mysql.TakeCLIUnlockSign(context.Background(), r.inst.Host())
	if err != nil || held || sign == nil {
		t.Fatalf("TakeCLIUnlockSign = %v, %q, %v, %v; want the sign", sign, holder, held, err)
	}
	if signHolderOf(t, r.db, mysql.SignPromoteUnlock) == 0 {
		t.Fatal("the unlock sign reads free while the CLI holds it")
	}
	if err := sign.OpenWrites(context.Background()); err != nil {
		t.Fatalf("OpenWrites: %v", err)
	}
	sign.Close()
	if h := signHolderOf(t, r.db, mysql.SignPromoteUnlock); h != 0 {
		t.Errorf("unlock sign still held (id %d) after Close", h)
	}
	if sro, ro := readOnly(t, r.db); sro || ro {
		t.Errorf("super_read_only=%v read_only=%v, want both OFF", sro, ro)
	}
	sts := loggedStatements(t, r.db)
	lock := indexOfStatement(sts, func(q string) bool { return q == unlockStmtLock })
	if lock < 0 {
		t.Fatal("no GET_LOCK of the unlock sign")
	}
	n := 0
	for _, st := range sts {
		if st.Text == "SET PERSIST super_read_only = OFF" || st.Text == "SET PERSIST read_only = OFF" {
			n++
			if st.Thread != sts[lock].Thread {
				t.Errorf("%q ran on thread %d, not on the sign's session %d", st.Text, st.Thread, sts[lock].Thread)
			}
		}
	}
	if n != 2 {
		t.Errorf("%d opening statements ran, want 2", n)
	}
}

// TestCLIUnlockSignHeldByOther (review W5 U1): with the sign held by another
// session the CLI never waits: held, with the holder's connection id, and
// nothing taken.
func TestCLIUnlockSignHeldByOther(t *testing.T) {
	r := openRig(t)
	id, release := holdSignUntil(t, r.db, mysql.SignPromoteUnlock)
	defer release()
	sign, holder, held, err := mysql.TakeCLIUnlockSign(context.Background(), r.inst.Host())
	if err != nil || !held || sign != nil || holder != strconv.FormatUint(id, 10) {
		t.Fatalf("TakeCLIUnlockSign = %v, %q, %v, %v; want held by %d", sign, holder, held, err, id)
	}
	if h := signHolderOf(t, r.db, mysql.SignPromoteUnlock); h != id {
		t.Errorf("sign holder %d, want still %d", h, id)
	}
}

// TestCLIUnlockSignRefusesAgentOpeningP311 (review W5 U1): while root's
// unlock-master holds the sign, the agent's own opening of the master
// (mysql.setReadOnly{off}) is refused with P311 naming the CLI's session;
// once the CLI gave it up the command opens.
func TestCLIUnlockSignRefusesAgentOpeningP311(t *testing.T) {
	r := openRig(t)
	sign, _, held, err := mysql.TakeCLIUnlockSign(context.Background(), r.inst.Host())
	if err != nil || held {
		t.Fatalf("TakeCLIUnlockSign: held=%v err=%v", held, err)
	}
	id := signHolderOf(t, r.db, mysql.SignPromoteUnlock)
	want := fmt.Sprintf("tanda \"sedang membuka kunci\" di MySQL server ini dipegang sambungan lain (id %d): agent sedang membuka kunci promote-nya sendiri, "+
		"atau sambungan lain memakai nama itu; MySQL tidak dibuka. Coba lagi sebentar lagi; bila tetap ditolak, jalankan di server ini: "+
		"sudo dbpanel agent unlock-master", id)
	resp := r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false})
	if resp.OK || resp.Error == nil || resp.Error.Message != want {
		t.Fatalf("setReadOnly off under the CLI's sign = %+v, want %q", resp, want)
	}
	if sro, ro := readOnly(t, r.db); !sro || !ro {
		t.Errorf("super_read_only=%v read_only=%v, want both still ON", sro, ro)
	}
	sign.Close()
	if resp := r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false}); !resp.OK {
		t.Fatalf("setReadOnly off once the CLI gave the sign up = %+v", resp.Error)
	}
}
