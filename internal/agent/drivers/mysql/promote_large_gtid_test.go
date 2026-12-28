package mysql_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestPromoteWithLargeGTIDSet: a candidate whose gtid_executed is over
// 64 KiB is promoted, and the promotion asked again is answered from its
// record with the whole set.
func TestPromoteWithLargeGTIDSet(t *testing.T) {
	r := newPromoteRig(t)
	// 15000 one-transaction intervals of a third server, on both sides.
	b := strings.Builder{}
	b.WriteString("aaaaaaaa-1111-2222-3333-bbbbbbbbbbbb")
	for i := 1; i <= 15000; i++ {
		b.WriteString(":" + strconv.Itoa(2*i-1))
	}
	execAll(t, r.mdb, "SET GLOBAL gtid_purged = '+"+b.String()+"'", "SET GLOBAL super_read_only = ON")
	execAll(t, r.rdb, "SET GLOBAL gtid_purged = '+"+b.String()+"'")
	res := promoteResult(t, r.run(r.params(proto.PromotePlanned)))
	if len(res.GTIDExecuted) <= 64<<10 {
		t.Fatalf("result carries %d bytes of set, want over 64 KiB", len(res.GTIDExecuted))
	}
	again := r.params(proto.PromotePlanned)
	again.NotBefore = time.Now().Add(-time.Hour)
	res2 := promoteResult(t, r.run(again))
	if !res2.Resumed || res2.GTIDExecuted != res.GTIDExecuted {
		t.Errorf("asked again: resumed %v, %d bytes of set; want resumed with %d", res2.Resumed, len(res2.GTIDExecuted), len(res.GTIDExecuted))
	}
}
