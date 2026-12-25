package mysql_test

// The temporary accounts of one copy (plan 5c task 4): dbpanel_dump_<8 hex>
// for a dump and dbpanel_klon_<8 hex> for CLONE, under one rule.

import (
	"context"
	"crypto/tls"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	drv "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const caClone, caPw = "dbpanel_klon_4fa19c03", "Klon-Secret-1"

// loginAt logs in to inst over TCP at its own non-loopback address, with TLS
// or without.
func loginAt(t *testing.T, inst *testmysql.Instance, user, password string, useTLS bool) (*sql.DB, error) {
	t.Helper()
	cfg := drv.NewConfig()
	cfg.User, cfg.Passwd, cfg.Net = user, password, "tcp"
	cfg.Addr = net.JoinHostPort(testmysql.HostIP(t), strconv.Itoa(inst.Port))
	if useTLS {
		cfg.TLS = &tls.Config{InsecureSkipVerify: true}
	}
	c, err := drv.NewConnector(cfg)
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(c)
	t.Cleanup(func() { db.Close() })
	return db, db.Ping()
}

// cloneAccount makes a CLONE account on inst for this machine's address.
func cloneAccount(t *testing.T, inst *testmysql.Instance) {
	t.Helper()
	reg := commands.NewRegistry()
	(&mysql.Driver{Host: inst.Host(), Logger: slog.New(slog.DiscardHandler)}).Register(reg)
	if r := dispatchOn(t, reg, "mysql.createDumpUser", proto.DumpUserParams{User: caClone, Password: caPw,
		FromHost: testmysql.HostIP(t), RequireSSL: true, Purpose: "clone"}); !r.OK {
		t.Fatalf("createDumpUser for CLONE: %+v", r.Error)
	}
}

// The CLONE account holds BACKUP_ADMIN and nothing else, requires TLS,
// expires in a day and has no session limit (a donor opens up to 17, U-12).
func TestCloneAccountShape(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{BindHostIP: true})
	root := rootDB(t, inst)
	cloneAccount(t, inst)
	host := testmysql.HostIP(t)
	want := []string{
		fmt.Sprintf("GRANT USAGE ON *.* TO `%s`@`%s`", caClone, host),
		fmt.Sprintf("GRANT BACKUP_ADMIN ON *.* TO `%s`@`%s`", caClone, host),
	}
	if got := showGrants(t, root, caClone, host); !slices.Equal(got, want) {
		t.Errorf("grants = %q, want %q", got, want)
	}
	var create string
	if err := root.QueryRow("SHOW CREATE USER '" + caClone + "'@'" + host + "'").Scan(&create); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"REQUIRE SSL", "PASSWORD EXPIRE INTERVAL 1 DAY"} {
		if !strings.Contains(create, part) {
			t.Errorf("SHOW CREATE USER lacks %q: %s", part, create)
		}
	}
	if n := count(t, root, "SELECT max_user_connections FROM mysql.user WHERE user = '"+caClone+"'"); n != 0 {
		t.Errorf("max_user_connections = %d, want 0", n)
	}
	if _, err := loginAt(t, inst, caClone, caPw, true); err != nil {
		t.Errorf("login with TLS: %v", err)
	}
	if _, err := loginAt(t, inst, caClone, caPw, false); err == nil {
		t.Error("login without TLS was let through")
	}
	if !mysql.ServiceAccount(caClone) {
		t.Error("the CLONE account is not one of the agent's own")
	}
}

// The CLONE account is a donor and nothing else: CloneFrom with it works, a
// mysqldump and a replica channel with it are refused.
func TestCloneWithCloneAccount(t *testing.T) {
	donor := testmysql.Start(t, testmysql.Options{BindHostIP: true, ExtraArgs: cloneArgs})
	droot := rootDB(t, donor)
	execAll(t, droot, "CREATE DATABASE a", "CREATE TABLE a.t (id INT PRIMARY KEY)", "INSERT INTO a.t VALUES (1)")
	cloneAccount(t, donor)
	host := testmysql.HostIP(t)

	target := testmysql.Start(t, testmysql.Options{ExtraArgs: cloneArgs})
	done := rootRig(target).run(t, "mysql.cloneFrom", proto.SnapshotParams{Host: host, Port: donor.Port,
		User: caClone, Password: caPw, SSL: true})
	if res := snapshotResult(t, done); res.GTIDExecuted == "" {
		t.Errorf("clone result = %+v, want the donor's GTIDs", res)
	}
	if n := count(t, rootDB(t, target), "SELECT COUNT(*) FROM a.t"); n != 1 {
		t.Errorf("rows after CLONE = %d, want 1", n)
	}

	cnf, err := mysql.ClientDefaults(proto.ConnectParams{User: caClone, Password: caPw, Host: host, Port: donor.Port}, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "klon.cnf")
	if err := os.WriteFile(path, []byte(cnf), 0o600); err != nil {
		t.Fatal(err)
	}
	dump, err := mysql.FindClientToolErr(donor.Layout().MysqldPath, "mysqldump")
	if err != nil {
		t.Fatal(err)
	}
	err = donor.Host().Exec(context.Background(), nil, io.Discard, dump, mysql.DumpArgs(path, []string{"a"}, "ON")...)
	if err == nil || !strings.Contains(err.Error(), "denied") {
		t.Errorf("mysqldump as the CLONE account = %v, want access denied", err)
	}

	replica := testmysql.Start(t, testmysql.Options{})
	rroot := rootDB(t, replica)
	execAll(t, rroot, fmt.Sprintf("CHANGE REPLICATION SOURCE TO SOURCE_HOST='%s', SOURCE_PORT=%d, SOURCE_USER='%s', "+
		"SOURCE_PASSWORD='%s', SOURCE_SSL=1, SOURCE_AUTO_POSITION=0", host, donor.Port, caClone, caPw), "START REPLICA")
	var st map[string]string
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if st = amReplStatus(t, rroot); st["Last_IO_Errno"] != "0" {
			break
		}
	}
	// 13114 is the source's refusal of the binary log: no REPLICATION SLAVE.
	if st["Last_IO_Errno"] == "0" || !strings.Contains(st["Last_IO_Error"], "denied") {
		t.Errorf("replica channel as the CLONE account: errno %s %q, want access denied", st["Last_IO_Errno"], st["Last_IO_Error"])
	}
}

// One rule for both purposes, on every role: the name fits the purpose, TLS
// is required, the host is one literal non-loopback address. The refusals
// need no MySQL.
func TestCopyAccountRules(t *testing.T) {
	ok := func(purpose string) proto.DumpUserParams {
		name := "dbpanel_dump_0123abcd"
		if purpose == "clone" {
			name = "dbpanel_klon_0123abcd"
		}
		return proto.DumpUserParams{User: name, FromHost: "10.0.0.2", Password: "rahasia", RequireSSL: true, Purpose: purpose}
	}
	master := newPinRig(t, nil, pinDir(t, "master", ""))
	for _, role := range []string{"master", "replica", ""} {
		r := newPinRig(t, nil, pinDir(t, role, ""))
		for _, purpose := range []string{"", "clone"} {
			wantPastPins(t, role+" valid "+purpose, r.dispatch("mysql.createDumpUser", ok(purpose)))
			p := ok(purpose)
			p.RequireSSL = false
			wantRefused(t, role+" without TLS "+purpose, r.dispatch("mysql.createDumpUser", p),
				`akun sementara "`+p.User+`" ditolak: harus wajib TLS (REQUIRE SSL)`)
			for _, host := range []string{"%", "10.0.0.%", "replika.lan", "127.0.0.1", "::1", "0.0.0.0"} {
				p := ok(purpose)
				p.FromHost = host
				want := fmt.Sprintf("alamat akun replikasi tidak valid: %q", host)
				// A pinned master refuses a name or pattern first (P101).
				if role == "master" && (strings.Contains(host, "%") || host == "replika.lan") {
					want = "perintah mysql.createDumpUser ditolak"
				}
				wantRefused(t, role+" host "+host+" "+purpose, r.dispatch("mysql.createDumpUser", p), want)
			}
		}
		p := ok("")
		p.Purpose = "backup"
		wantRefused(t, role+" unknown purpose", r.dispatch("mysql.createDumpUser", p), `parameter purpose tidak dikenal: "backup"`)
	}

	for _, c := range []struct{ purpose, user string }{
		{"", "dbpanel_klon_0123abcd"}, {"", "dbpanel_klon_x"},
		{"clone", "dbpanel_dump_0123abcd"}, {"clone", "dbpanel_klon_x"}, {"clone", "dbpanel_klon_0123ABCD"},
		{"clone", "dbpanel_repl"},
	} {
		p := ok(c.purpose)
		p.User = c.user
		what := c.purpose + " as " + c.user
		wantRefused(t, "master "+what, master.dispatch("mysql.createDumpUser", p),
			"server ini dipin sebagai master", "perintah mysql.createDumpUser ditolak")
		kind := "dump"
		if c.purpose == "clone" {
			kind = "salin"
		}
		wantRefused(t, "unassigned "+what, newPinRig(t, nil, pinDir(t, "", "")).dispatch("mysql.createDumpUser", p),
			fmt.Sprintf("nama user %s tidak valid: %q", kind, c.user))
	}

	// Both kinds may be dropped where a dump account may, and no other. The
	// quarantined server has root's rebuild approval (strict mode protects
	// the command).
	dir := pinDir(t, "quarantined", "10.0.0.9:3306")
	quarantined := newPinRig(t, nil, dir)
	approveRebuild(t, dir, "10.0.0.9:3306")
	for _, user := range []string{"dbpanel_dump_0123abcd", "dbpanel_klon_0123abcd"} {
		wantPastPins(t, "master dropUser "+user, master.dispatch("mysql.dropUser", proto.DropUserParams{User: user, FromHost: "10.0.0.2"}))
		wantPastPins(t, "quarantined dropUser "+user, quarantined.dispatch("mysql.dropUser",
			proto.DropUserParams{User: user, FromHost: "10.0.0.2"}))
	}
	other := proto.DropUserParams{User: "dbpanel_repl", FromHost: "10.0.0.2"}
	wantRefused(t, "master dropUser dbpanel_repl", master.dispatch("mysql.dropUser", other), "perintah mysql.dropUser ditolak")
	wantRefused(t, "quarantined dropUser dbpanel_repl", quarantined.dispatch("mysql.dropUser", other), "perintah mysql.dropUser ditolak")
}

// Both sweeps drop a CLONE account older than the limit, as they do a dump
// account; the hourly one leaves a younger one and one with a session.
func TestSweepCoversCloneAccounts(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	root := rootDB(t, inst)
	const old, young, busy = "dbpanel_klon_0000000a", "dbpanel_klon_0000000b", "dbpanel_klon_0000000c"
	add := func(user, host, age string) {
		execAll(t, root, "CREATE USER '"+user+"'@'"+host+"' IDENTIFIED BY 'pw-1'",
			"UPDATE mysql.user SET password_last_changed = NOW() - INTERVAL "+age+" WHERE user = '"+user+"'",
			"FLUSH PRIVILEGES")
	}
	exists := func(user string) bool {
		return count(t, root, "SELECT COUNT(*) FROM mysql.user WHERE user = '"+user+"'") == 1
	}
	add(old, "10.0.0.2", "7 HOUR")
	add(young, "10.0.0.2", "5 HOUR")
	add(busy, "127.0.0.1", "7 HOUR")
	openAs(t, inst, busy, "pw-1", "", 1)

	d := &mysql.Driver{Host: inst.Host(), Logger: slog.New(slog.DiscardHandler)}
	if n, err := d.SweepDumpUsers(context.Background(), 6*time.Hour); n != 1 || err != nil {
		t.Fatalf("SweepDumpUsers = %d, %v; want 1, nil", n, err)
	}
	if exists(old) || !exists(young) || !exists(busy) {
		t.Errorf("after the hourly sweep: old %v, young %v, busy %v; want false, true, true", exists(old), exists(young), exists(busy))
	}

	// The panel's sweep does not spare a session, as for a dump account.
	reg := commands.NewRegistry()
	d.Register(reg)
	res := decode[proto.SweepDumpUsersResult](t, dispatchOn(t, reg, "mysql.sweepDumpUsers",
		proto.SweepDumpUsersParams{OlderThanSec: 6 * 3600}))
	if want := []string{"'" + busy + "'@'127.0.0.1'"}; !slices.Equal(res.Dropped, want) || !exists(young) {
		t.Errorf("Dropped = %q, young %v; want %q and the young one kept", res.Dropped, exists(young), want)
	}
}
