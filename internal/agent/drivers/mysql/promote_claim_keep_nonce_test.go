package mysql_test

import (
	"testing"

	mysqldrv "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// R266: a restore in an attempt that read the lease free (the lock is claimed)
// and sent no opening statement clears the promote record but leaves the key
// off the used list, so that Ulangi can finish; an attempt whose opening
// statement was sent (or whose outcome is unknown) spends it as before.

// TestRestoreKeepsKeyWhenNoOpeningStatementSent: the check right after the
// record, and the check right before the opening statement, fail: the record is
// gone and the key is not spent.
func TestRestoreKeepsKeyWhenNoOpeningStatementSent(t *testing.T) {
	for _, cell := range []struct {
		label string
		nonce string
		at    int
	}{
		{"right after the record (step 8, first site)", "00000000000000f1", 1},
		{"before the opening statement (step 8, second site)", "00000000000000f2", 2},
	} {
		t.Run(cell.label, func(t *testing.T) {
			r := newPromoteRig(t)
			execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
			c := newClaimPath(t, r, cell.nonce)
			c.blockOpen.Store(true)
			at := cell.at
			c.onCheck = func(n int, f *peerFake) {
				if n == at {
					f.ownsOf = i64(0)
				}
			}
			d := r.run(c.planned())
			if d.OK {
				t.Fatalf("promote = ok, want the claim check to fail")
			}
			if n := c.opened.Load(); n != 0 {
				t.Fatalf("%d opening statements sent", n)
			}
			if _, marked, err := r.d.Pins().ReadPromoting(); err != nil || marked {
				t.Errorf("promote record after restore: marked=%v err=%v, want it cleared", marked, err)
			}
			if used, err := r.d.Pins().NonceUsed(cell.nonce); err != nil || used {
				t.Errorf("NonceUsed(%s) = %v, %v; want unspent: no opening statement was sent", cell.nonce, used, err)
			}
		})
	}
}

// TestRestoreSpendsKeyWhenOpeningStatementSent: the opening statement was sent
// and failed (its outcome is not known to be "nothing changed"): the key is
// spent, as it always was.
func TestRestoreSpendsKeyWhenOpeningStatementSent(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	const nonce = "00000000000000f3"
	c := newClaimPath(t, r, nonce)
	c.openErr = &mysqldrv.MySQLError{Number: 1231, Message: "Variable can't be set to the value"}
	d := r.run(c.planned())
	r.wantFailed(d, "SET PERSIST read_only = OFF")
	if index(c.seq.all(), "open: "+setReadOnlyOff, 0) < 0 {
		t.Fatal("no opening statement was sent")
	}
	if used, err := r.d.Pins().NonceUsed(nonce); err != nil || !used {
		t.Errorf("NonceUsed(%s) = %v, %v; want spent: the opening statement was sent", nonce, used, err)
	}
}

// TestUlangiFinishesAfterStep8Failure: after a failure at step 8 with nothing
// opened, the same planned promote run again finishes.
func TestUlangiFinishesAfterStep8Failure(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	c := newClaimPath(t, r, "00000000000000f4")
	c.blockOpen.Store(true)
	c.onCheck = func(n int, f *peerFake) {
		if n == 2 {
			f.ownsOf = i64(0)
		}
	}
	if d := r.run(c.planned()); d.OK {
		t.Fatal("first attempt = ok, want the claim check to fail")
	}
	c.blockOpen.Store(false)
	c.onCheck = nil
	c.f.mu.Lock()
	c.f.ownsOf = i64(1)
	c.f.mu.Unlock()
	c.checks.Store(0)
	r.wantPromoted(promoteResult(t, r.run(c.planned())), proto.PromotePlanned)
}
