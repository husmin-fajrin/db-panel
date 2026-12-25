package panel

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// A replica that copies only some databases never gets the mysql schema, so
// the replication account the master's agent reads every listed replica with
// is not there unless the panel makes it. These tests run planned promotes
// with such a replica (rb: database a of a and b) listed on the master.

// e2eSelective is the topology of these tests: replica-a copies everything,
// replica-b only database a.
func e2eSelective(t *testing.T) *e2ePromoteTopology {
	t.Helper()
	return startE2EPromoteTopologyOnly(t, nil, map[string][]string{"replika-b": {"a"}})
}

// replAccountRows is how many rows of dbpanel_repl n's MySQL has.
func replAccountRows(t *testing.T, n *e2eNode) int {
	t.Helper()
	var c int
	if err := n.db.QueryRow("SELECT COUNT(*) FROM mysql.user WHERE user = 'dbpanel_repl'").Scan(&c); err != nil {
		t.Fatal(err)
	}
	return c
}

// dropReplAccount takes the account off n as root MySQL does on a replica
// made before the panel gave selective replicas the account: read-only
// lifted, no binary log, put back.
func dropReplAccount(t *testing.T, n *e2eNode) {
	t.Helper()
	ctx := context.Background()
	conn, err := n.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, q := range []string{"SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF", "SET SESSION sql_log_bin = 0",
		"DROP USER IF EXISTS 'dbpanel_repl'@'%'", "SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON"} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if replAccountRows(t, n) != 0 {
		t.Fatalf("%s still has dbpanel_repl", n.name)
	}
}

// wantPlannedPromote runs a planned promote of ra and requires that it ends
// done, with no refusal of a listed replica (P405 or P459) in its log.
func (e *e2ePromoteTopology) wantPlannedPromote(t *testing.T) {
	t.Helper()
	e.waitReplicasSeen(t)
	id, _ := e.startPromote(t, e.ra, proto.PromotePlanned, nil)
	job := waitJob(t, e.p, id, e2ePromoteTimeout, nil)
	log := jobLogText(t, e.p, id)
	if job.Status != store.JobSucceeded {
		t.Fatalf("planned promote ended %s: %s\n%s", job.Status, job.Error, log)
	}
	for _, bad := range []string{"menolak dibaca", "masih tersambung ke master ini dan membaca"} {
		if strings.Contains(log, bad) {
			t.Fatalf("the promote log holds a refusal (%q):\n%s", bad, log)
		}
	}
	e.wantQuarantined(t, e.master)
	e.confirmCutover(t, e.ra)
}

// (a) A selective replica made by the panel holds the account, so the
// planned promote with it listed is not refused.
func TestE2ESelectiveReplicaHasReplAccount(t *testing.T) {
	skipWithoutE2E(t)
	e := e2eSelective(t)
	if replAccountRows(t, e.rb) != 1 {
		t.Fatalf("selective replica has %d dbpanel_repl rows after Buat replika, want 1", replAccountRows(t, e.rb))
	}
	e.wantPlannedPromote(t)
}

// (b) A selective replica without the account (made before the fix) that is
// detached from the panel gets it from the detach, while the agent still pins
// it replica; with its replication running again (started by MySQL root, so the
// master still lists the server) the planned promote right away is not refused.
func TestE2ESelectiveReplicaDetachedThenPromote(t *testing.T) {
	skipWithoutE2E(t)
	e := e2eSelective(t)
	dropReplAccount(t, e.rb)
	if status, body := e.ui.post("/replicas/"+strconv.FormatInt(e.rb.srv(), 10)+"/detach", url.Values{"confirm_name": {e.rb.name},
		"confirm_token": {e.ui.confirmToken(web.ActDetach, "replica", e.rb.srv())}}); status != http.StatusSeeOther {
		t.Fatalf("Lepas replika of %s = %d:\n%s", e.rb.name, status, pageText(body))
	}
	if replAccountRows(t, e.rb) != 1 {
		t.Fatalf("detached selective replica has %d dbpanel_repl rows, want 1", replAccountRows(t, e.rb))
	}
	execSQL(t, e.master.db, "CREATE USER 'e2e_root_repl'@'%' IDENTIFIED BY 'e2e_root_pw' REQUIRE SSL",
		"GRANT REPLICATION SLAVE ON *.* TO 'e2e_root_repl'@'%'")
	execSQL(t, e.rb.db, fmt.Sprintf("CHANGE REPLICATION SOURCE TO SOURCE_HOST = '%s', SOURCE_PORT = %d, "+
		"SOURCE_USER = 'e2e_root_repl', SOURCE_PASSWORD = 'e2e_root_pw', SOURCE_AUTO_POSITION = 1, SOURCE_SSL = 1",
		e.master.host, e.master.inst.Port), "START REPLICA")
	e.wantPlannedPromote(t)
}

// (c) A selective replica made before the fix lacks the account: the
// promote makes it before it locks the master and finishes.
func TestE2ESelectiveReplicaWithoutAccountRepairedByPromote(t *testing.T) {
	skipWithoutE2E(t)
	e := e2eSelective(t)
	dropReplAccount(t, e.rb)
	e.wantPlannedPromote(t)
	if replAccountRows(t, e.rb) != 1 {
		t.Fatalf("selective replica has %d dbpanel_repl rows after the promote, want 1", replAccountRows(t, e.rb))
	}
}
