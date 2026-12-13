package mysql_test

import (
	"strings"
	"testing"
	"time"
)

// TestFullLoadWritesNothingToTheLocalBinaryLog: the agent's own statements
// after a full load (the put-back and FLUSH PRIVILEGES since 1ec0d90) are
// not transactions of this server. A GTID of this server's own uuid in its
// gtid_executed is a transaction the master lacks: the hold's proof, and
// every later check for a replica's own writes, then refuses it.
func TestFullLoadWritesNothingToTheLocalBinaryLog(t *testing.T) {
	for _, clone := range []bool{false, true} {
		name, cmd := "dump", "mysql.dumpFrom"
		if clone {
			name, cmd = "clone", "mysql.cloneFrom"
		}
		t.Run(name, func(t *testing.T) {
			_ = innerDeadline(t, 4*time.Minute)
			r := newRebuildRig(t, clone)
			params := dumpParams(r.master)
			if clone {
				params = cloneParams(r.master)
			}
			done := r.rig.run(t, cmd, params)
			if !done.OK {
				t.Fatalf("full load = %+v", done)
			}
			reader := rootDB(t, r.target)
			var uuid, executed string
			if err := reader.QueryRow("SELECT @@global.server_uuid, @@global.gtid_executed").Scan(&uuid, &executed); err != nil {
				t.Fatal(err)
			}
			t.Logf("server_uuid %s, gtid_executed %q", uuid, executed)
			if strings.Contains(strings.ToLower(executed), strings.ToLower(uuid)) {
				t.Errorf("gtid_executed %q holds a transaction of this server's own uuid %s after the load", executed, uuid)
			}
		})
	}
}
