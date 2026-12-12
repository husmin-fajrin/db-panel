package mysql_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	gomysql "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// errPutBackRefused is the put-back failure of the S6 tests.
var errPutBackRefused = &gomysql.MySQLError{Number: 1205, Message: "Lock wait timeout exceeded (put-back)"}

// TestMarkPromotePutBackErrorReturned (spec 6.10 S6): a marker written under
// a lift whose put-back fails returns that failure; today's shadowed err
// returned nil with super_read_only OFF.
func TestMarkPromotePutBackErrorReturned(t *testing.T) {
	restore := mysql.SetPutBackRounds(1)
	defer restore()
	f := newFakeMy(true, "%")
	f.putBackFail = errPutBackRefused
	err := mysql.MarkPromote(context.Background(), fakeDB(t, f), mysql.NewLiftGate(lockPath(t)), mysql.NobodyMarker, (&liftLog{}).logf)
	if err == nil {
		t.Fatalf("MarkPromote = nil with the put-back failed; statements %q", f.log())
	}
	if !errors.Is(err, errPutBackRefused) && !strings.Contains(err.Error(), errPutBackRefused.Message) {
		t.Fatalf("err = %v, want it to carry the put-back failure", err)
	}
	if m := markerOf(t, f.grants["%"]); m != mysql.NobodyMarker {
		t.Fatalf("marker = %q, want it written before the put-back", m)
	}
}

// TestClearOrphanMarkerRowsPutBackErrorReturned is the same for the removal
// of orphan marker rows (the second site of the shadowed err).
func TestClearOrphanMarkerRowsPutBackErrorReturned(t *testing.T) {
	restore := mysql.SetPutBackRounds(1)
	defer restore()
	f := newFakeMy(true)
	f.orphanRows = 2
	f.putBackFail = errPutBackRefused
	err := mysql.ClearOrphanMarkerRows(context.Background(), fakeDB(t, f), mysql.NewLiftGate(lockPath(t)), (&liftLog{}).logf)
	if err == nil {
		t.Fatalf("ClearOrphanMarkerRows = nil with the put-back failed; statements %q", f.log())
	}
	if !errors.Is(err, errPutBackRefused) && !strings.Contains(err.Error(), errPutBackRefused.Message) {
		t.Fatalf("err = %v, want it to carry the put-back failure", err)
	}
	if f.orphanRows != 0 {
		t.Fatalf("orphan rows = %d, want them removed before the put-back", f.orphanRows)
	}
}
