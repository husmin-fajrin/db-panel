package agent

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
	"github.com/husmin-fajrin/db-panel/internal/secrets"
)

// TestForgetReplicaAsksWhenConnected (R-120): a host with a Binlog Dump
// thread now is forgotten only after "ya" (or --ya); a host without one is
// forgotten without a question; an account that cannot see the other
// threads is said to be unreadable, never "not connected".
func TestForgetReplicaAsksWhenConnected(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db, err := sql.Open("mysql", "root@unix("+inst.Socket+")/")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	exec1 := func(q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec1("CREATE USER 'repl'@'%' IDENTIFIED BY 'Repl-12345'")
	exec1("GRANT REPLICATION SLAVE ON *.* TO 'repl'@'%'")
	exec1("CREATE USER 'buta'@'localhost' IDENTIFIED BY 'Buta-12345'")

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
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(200 * time.Millisecond) {
		var n int
		if err := db.QueryRow("SELECT COUNT(*) FROM information_schema.PROCESSLIST WHERE COMMAND IN ('Binlog Dump GTID', 'Binlog Dump')").Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("mysqlbinlog never connected")
		}
	}

	dir := t.TempDir()
	seen := filepath.Join(t.TempDir(), "replicas-seen")
	host := inst.Host()
	oldSeen, oldHost := cliSeenPath, cliMySQLHost
	cliSeenPath = seen
	cliMySQLHost = func(string) (mysql.Host, error) { return host, nil }
	t.Cleanup(func() { cliSeenPath, cliMySQLHost = oldSeen, oldHost })
	run := func(in string, args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := RunCLI(append(args, "--dir", dir), strings.NewReader(in), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	record := func() {
		t.Helper()
		if err := mysql.RecordReplicasSeen(seen, []string{"127.0.0.1", "10.0.0.9"}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	listed := func(h string) bool {
		t.Helper()
		ok, err := mysql.ReplicaSeen(seen, h)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	const ask = "127.0.0.1 masih tersambung ke server ini dan membaca binary log-nya sekarang."

	// A lookup that fails says nothing about who is connected (P909).
	const unsure = "Tidak bisa dipastikan apakah tidak-ada.invalid masih tersambung"
	recordName := func() {
		t.Helper()
		if err := mysql.RecordReplicasSeen(seen, []string{"tidak-ada.invalid"}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	recordName()
	if code, out, errOut := run("", "forget-replica", "tidak-ada.invalid"); code != 1 || !strings.Contains(out, unsure) || !listed("tidak-ada.invalid") {
		t.Errorf("failed lookup: %d, %q, %q", code, out, errOut)
	}
	if code, out, errOut := run("", "forget-replica", "tidak-ada.invalid", "--ya"); code != 0 || strings.Contains(out, unsure) ||
		!strings.Contains(errOut, "tidak bisa dipastikan apakah tidak-ada.invalid") || listed("tidak-ada.invalid") {
		t.Errorf("failed lookup --ya: %d, %q, %q", code, out, errOut)
	}

	record()
	for _, in := range []string{"", "tidak\n"} {
		code, out, errOut := run(in, "forget-replica", "127.0.0.1")
		if code != 1 || !strings.Contains(out, ask) || !strings.Contains(out, "Dibatalkan; daftar replika dan kunci promosi tidak diubah.") || !listed("127.0.0.1") {
			t.Fatalf("answer %q: forget-replica of a connected replica = %d, %q, %q, still listed %v", in, code, out, errOut, listed("127.0.0.1"))
		}
	}
	code, out, errOut := run("ya\n", "forget-replica", "127.0.0.1")
	if code != 0 || !strings.Contains(out, ask) || !strings.Contains(out, "tunggu satu menit") || !strings.Contains(out, "replika 127.0.0.1 dihapus") || listed("127.0.0.1") {
		t.Errorf("ya: %d, %q, %q", code, out, errOut)
	}
	record()
	code, out, errOut = run("", "forget-replica", "127.0.0.1", "--ya")
	if code != 0 || strings.Contains(out, ask) || !strings.Contains(errOut, "Perhatian: 127.0.0.1 masih tersambung ke server ini") || listed("127.0.0.1") {
		t.Errorf("--ya: %d, %q, %q", code, out, errOut)
	}
	code, out, errOut = run("", "forget-replica", "10.0.0.9")
	if code != 0 || errOut != "" || strings.Contains(out, "masih tersambung") || listed("10.0.0.9") {
		t.Errorf("not connected: %d, %q, %q", code, out, errOut)
	}

	// An account without PROCESS sees only its own threads.
	tmp := t.TempDir()
	box, err := secrets.LoadOrCreate(filepath.Join(tmp, "key"))
	if err != nil {
		t.Fatal(err)
	}
	creds := mysql.NewFileCredentialStore(filepath.Join(tmp, "creds"), box)
	if err := creds.Save(proto.ConnectParams{User: "buta", Password: "Buta-12345", Host: "localhost", Port: inst.Port}); err != nil {
		t.Fatal(err)
	}
	host = inst.HostWith(creds)
	if d, err := host.Open(context.Background()); err != nil {
		t.Fatal(errors.Join(errors.New("weak account login"), err))
	} else {
		d.Close()
	}
	record()
	code, out, errOut = run("", "forget-replica", "127.0.0.1")
	if code != 0 || !strings.Contains(errOut, "MySQL server ini tidak bisa dibaca (") ||
		!strings.Contains(errOut, "jadi tidak diperiksa apakah 127.0.0.1 masih tersambung") || listed("127.0.0.1") {
		t.Errorf("account without PROCESS: %d, %q, %q", code, out, errOut)
	}
}
