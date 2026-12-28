package mysql_test

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
)

// TestReplicaConnectedLookupFailure (R-120): while the binary log is being
// read, a "not connected" that rests on a failed name lookup is an error,
// not an answer.
func TestReplicaConnectedLookupFailure(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	execAll(t, db, "CREATE USER 'repl'@'%' IDENTIFIED BY 'Repl-12345'", "GRANT REPLICATION SLAVE ON *.* TO 'repl'@'%'")
	var first string
	var size, enc sql.NullString
	if err := db.QueryRow("SHOW BINARY LOGS").Scan(&first, &size, &enc); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(mysql.FindClientTool(inst.Layout().MysqldPath, "mysqlbinlog"), "--no-defaults",
		"--read-from-remote-source=BINLOG-DUMP-GTIDS", "--stop-never", "--connection-server-id=7001",
		"--ssl-mode=REQUIRED", "--host=127.0.0.1", "--port="+strconv.Itoa(inst.Port), "--user=repl", first)
	cmd.Env = append(os.Environ(), "MYSQL_PWD=Repl-12345")
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	var shown string
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(200 * time.Millisecond) {
		err := db.QueryRow("SELECT SUBSTRING_INDEX(HOST, ':', 1) FROM information_schema.PROCESSLIST " +
			"WHERE COMMAND IN ('Binlog Dump GTID', 'Binlog Dump')").Scan(&shown)
		if err == nil {
			break
		}
		if !errors.Is(err, sql.ErrNoRows) || time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
	if net.ParseIP(shown) != nil {
		t.Fatalf("processlist shows %q; the test needs a name", shown)
	}

	failed := errors.New("server DNS tidak menjawab (uji)")
	ips := func(context.Context, string) ([]net.IP, error) { return []net.IP{net.ParseIP("10.0.0.7")}, nil }
	noIPs := func(context.Context, string) ([]net.IP, error) { return nil, failed }
	names := func(context.Context, string) ([]string, error) { return []string{"lain.example."}, nil }
	noNames := func(context.Context, string) ([]string, error) { return nil, failed }
	for _, c := range []struct {
		what, host string
		ip         func(context.Context, string) ([]net.IP, error)
		addr       func(context.Context, string) ([]string, error)
		unknown    bool
	}{
		{"a name that does not resolve", "db2", noIPs, names, true},
		{"an address whose reverse lookup fails", "10.0.0.7", ips, noNames, true},
		{"a name whose address's reverse lookup fails", "db2", ips, noNames, true},
		{"every lookup answered, no match", "db2", ips, names, false},
		{"an address with no name", "10.0.0.7", ips, func(context.Context, string) ([]string, error) {
			return nil, &net.DNSError{Err: "no such host", IsNotFound: true}
		}, false},
	} {
		restore := mysql.SetResolver(c.ip, c.addr)
		connected, err := mysql.ReplicaConnected(context.Background(), inst.Host(), c.host)
		restore()
		var le *mysql.LookupError
		switch {
		case connected:
			t.Errorf("%s: connected", c.what)
		case c.unknown && (!errors.As(err, &le) || len(le.Shown) != 1 || le.Shown[0] != shown):
			t.Errorf("%s: err = %v, want a failed lookup naming %s", c.what, err, shown)
		case !c.unknown && err != nil:
			t.Errorf("%s: err = %v", c.what, err)
		}
	}
}
