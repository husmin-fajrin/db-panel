package orchestrator

import (
	"context"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestLogChecksPrintsFixSQL (R136): the job log shows a finding's FixSQL
// under its Detail, one statement per line, after "agent: " like every line
// of the agent's; the account in a GRANT keeps its quotes (the statement is
// to be run), a control character or line break in a statement becomes a
// space, and a statement too long for a line is not shown cut in half: the
// list says it is incomplete instead.
func TestLogChecksPrintsFixSQL(t *testing.T) {
	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "dump")
	locked := []string{
		"SELECT @@global.read_only, @@global.super_read_only",
		"SET SESSION sql_log_bin = 0",
		"SET @dbpanel_ro = @@global.read_only, @dbpanel_sro = @@global.super_read_only",
		"SET GLOBAL super_read_only = OFF",
		"GRANT SHOW DATABASES ON *.* TO 'dbpanel_admin'@'localhost'",
		"GRANT SELECT ON `mysql`.* TO 'dbpanel_admin'@'localhost'",
		"SET GLOBAL super_read_only = @dbpanel_sro",
		"SET GLOBAL read_only = @dbpanel_ro",
	}
	hostile := "GRANT RELOAD ON *.* TO 'dbpanel_admin'@'localhost';\nagent: palsu\x00‮selesai"
	tooLong := "GRANT SELECT ON *.* TO 'dbpanel_admin'@'localhost' -- " + strings.Repeat("x", 2000)
	checks := []proto.Check{
		{ID: "grants", Status: proto.CheckFail, Title: "Hak akses akun admin", Detail: "akun belum punya semua hak", FixSQL: locked},
		{ID: "other", Status: proto.CheckWarn, Title: "Lain", Detail: "kunci", FixSQL: []string{hostile, tooLong}},
		{ID: "fine", Status: proto.CheckOK, Title: "Baik", Detail: "ok", FixSQL: []string{"SELECT 1"}},
	}
	r.reply("mysql.preflight", proto.PreflightResult{Worst: proto.CheckFail, Method: "dump", Checks: checks})
	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
		MasterServerID: m.id, TargetServerID: r.id, Databases: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobFailed)
	e.waitIdle(id)
	lines, err := e.st.JobLog(id, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var msgs []string
	for _, l := range lines {
		msgs = append(msgs, l.Message)
	}
	idx := func(want string) int {
		for i, m := range msgs {
			if m == want {
				return i
			}
		}
		return -1
	}
	detail := idx("agent: Hak akses akun admin [fail]: akun belum punya semua hak")
	if detail < 0 {
		t.Fatalf("no line for the finding's detail; log:\n%s", strings.Join(msgs, "\n"))
	}
	for i, stmt := range locked {
		if got := idx(agentLogPrefix + fixSQLIndent + stmt); got != detail+1+i {
			t.Errorf("statement %d %q is at log line %d, want directly under the detail (line %d)", i+1, stmt, got, detail+1+i)
		}
	}
	// A line break or control character in a statement never starts a
	// second line, and no line of the agent's looks like another's.
	flat := "GRANT RELOAD ON *.* TO 'dbpanel_admin'@'localhost'; agent: palsu selesai"
	if idx(agentLogPrefix+fixSQLIndent+flat) < 0 {
		t.Errorf("hostile statement not shown as one flat line %q; log:\n%s", flat, strings.Join(msgs, "\n"))
	}
	// The statement that does not fit a line is not shown, cut or whole.
	for _, m := range msgs {
		if strings.Contains(m, "-- xxx") {
			t.Errorf("an over-long statement is shown: %.120q", m)
		}
	}
	incomplete := idx(agentLogPrefix + "daftar pernyataan di atas tidak lengkap: 1 dari 2 pernyataan tidak ditampilkan (terlalu panjang untuk satu baris, atau terlalu banyak); jangan jalankan sebagian dari daftar ini")
	if incomplete < 0 {
		t.Errorf("no notice that the list is incomplete; log:\n%s", strings.Join(msgs, "\n"))
	}
	// A finding that is ok shows nothing.
	if idx(agentLogPrefix+fixSQLIndent+"SELECT 1") >= 0 {
		t.Error("the statements of a finding that is ok are shown")
	}
	for _, m := range msgs {
		if len(m) > maxLogLine {
			t.Errorf("a log line of %d bytes", len(m))
		}
	}
}
