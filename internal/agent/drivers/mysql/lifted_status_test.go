package mysql_test

import (
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
)

// TestPutBackPendingClearedAtOnOn (I2): a P425/P425a left in the status by
// a put-back that failed (the clone end, the start lock's release) is
// false once both flags read ON, whoever put them back (the guard, the
// operator's SET GLOBAL): the health snapshot clears it. While the flags
// are not both ON it stays.
func TestPutBackPendingClearedAtOnOn(t *testing.T) {
	ctx := innerDeadline(t, 2*time.Minute)
	inst := testmysql.Start(t, testmysql.Options{})
	root := rootDB(t, inst)
	d, _ := healthDriver(inst)
	const text = "PERINGATAN: server ini dikarantina karena server lain sudah menjadi master, tetapi kunci baca-saja penuhnya belum terpasang lagi"

	execAll(t, root, "SET GLOBAL read_only = ON")
	d.SetPutBackPendingText(text)
	if s := d.Snapshot(ctx); s.PutBackPending != text {
		t.Fatalf("at 1 0 the line = %q, want it kept", s.PutBackPending)
	}

	// The operator follows the text.
	execAll(t, root, "SET GLOBAL super_read_only = ON")
	if s := d.Snapshot(ctx); s.PutBackPending != "" {
		t.Fatalf("at 1 1 the snapshot still shows %q", s.PutBackPending)
	}
	if pending, _ := d.LiftStatus(); pending != "" {
		t.Fatalf("at 1 1 the status still holds %q", pending)
	}
}
