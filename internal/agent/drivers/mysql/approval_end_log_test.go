package mysql_test

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestApprovalEndLogNamesCommand (final review M-3, Task 24): the Warn
// line that ends root's approval after a failed attempt names the
// command whose failure ended it.
func TestApprovalEndLogNamesCommand(t *testing.T) {
	const src = "10.0.0.1:3306"
	dir := pinDir(t, "quarantined", src)
	approveRebuild(t, dir, src)
	var logBuf bytes.Buffer
	reg := commands.NewRegistry()
	d := &mysql.Driver{PinDir: dir, Logger: slog.New(slog.NewTextHandler(&logBuf, nil))}
	d.Register(reg)
	r := &pinRig{t: t, reg: reg, d: d}
	wantRefused(t, "dropDatabases of an invalid name", r.dispatch("mysql.dropDatabases", proto.DropDatabasesParams{Databases: []string{"a b"}}),
		"nama database tidak valid")
	var line string
	for l := range strings.Lines(logBuf.String()) {
		if strings.Contains(l, "rebuild approval ended") {
			line = l
		}
	}
	if !strings.Contains(line, "level=WARN") || !strings.Contains(line, "cmd=mysql.dropDatabases") {
		t.Errorf("approval end log line = %q; want a Warn naming cmd=mysql.dropDatabases\nlog:\n%s", line, logBuf.String())
	}
	if got := pinFile(t, dir, mysql.RebuildApprovalFile); got != "" {
		t.Errorf("approval after the failed drop = %q; want ended", got)
	}
}
