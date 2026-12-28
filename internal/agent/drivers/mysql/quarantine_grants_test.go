package mysql_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
	"github.com/husmin-fajrin/db-panel/internal/secrets"
)

// storedCreds is a credential store holding user's account at inst.
func storedCreds(t *testing.T, inst *testmysql.Instance, user string) mysql.CredentialStore {
	t.Helper()
	dir := t.TempDir()
	box, err := secrets.LoadOrCreate(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	c := mysql.NewFileCredentialStore(filepath.Join(dir, "creds"), box)
	if err := c.Save(proto.ConnectParams{User: user, Password: "Lemah-12345", Host: "localhost", Port: inst.Port}); err != nil {
		t.Fatal(err)
	}
	return c
}

// TestQuarantineReportsWeakAccount (R-137): the note names only the
// privileges the quarantine and its guard use, and grant-admin, also on a
// second quarantine; it never stops the quarantine. An account with exactly
// the grants the panel asks of a master gets no note.
func TestQuarantineReportsWeakAccount(t *testing.T) {
	r := newQuarantineRig(t)
	var version string
	if err := r.db.QueryRow("SELECT @@version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	execAll(t, r.db, "CREATE USER 'lemah'@'localhost' IDENTIFIED BY 'Lemah-12345'")
	execAll(t, r.db, mysql.PanelMasterGrants("lemah@localhost", version)...)
	r.d.Host = r.inst.HostWith(storedCreds(t, r.inst, "lemah"))
	r.seenHosts("10.9.9.9")
	r.promoted()

	if res := decode[proto.QuarantineResult](t, r.quarantine(quarantineParams)); res.GrantsNote != "" || !res.Applied {
		t.Errorf("the panel's master grants: %+v", res)
	}
	execAll(t, r.db, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF",
		"REVOKE CONNECTION_ADMIN ON *.* FROM 'lemah'@'localhost'")
	for _, pass := range []string{"first", "again"} {
		res := decode[proto.QuarantineResult](t, r.quarantine(quarantineParams))
		for _, want := range []string{"Akun MySQL agent di server ini (lemah@localhost) kurang hak",
			"sudo dbpanel agent grant-admin", "CONNECTION_ADMIN", "Karantina tetap dipasang"} {
			if !strings.Contains(res.GrantsNote, want) {
				t.Errorf("%s: note lacks %q: %q", pass, want, res.GrantsNote)
			}
		}
		for _, not := range []string{"RELOAD", "CREATE VIEW", "GRANT OPTION"} {
			if strings.Contains(res.GrantsNote, not) {
				t.Errorf("%s: note names %q: %q", pass, not, res.GrantsNote)
			}
		}
		if !res.Applied {
			t.Errorf("%s: %+v, want applied", pass, res)
		}
	}
	wantQuarantined(t, r.db, r.dir, guardCandidateKey)
}

// TestQuarantineRefusedSaysWeakAccount (R-137): an account that cannot set
// read-only makes the quarantine fail as before, and the failure names what
// is missing with a remedy that works in that state, for a server still
// pinned master and for one pinned quarantined.
func TestQuarantineRefusedSaysWeakAccount(t *testing.T) {
	r := newQuarantineRig(t)
	var version string
	if err := r.db.QueryRow("SELECT @@version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	execAll(t, r.db, "CREATE USER 'lemah'@'localhost' IDENTIFIED BY 'Lemah-12345'")
	execAll(t, r.db, mysql.PanelMasterGrants("lemah@localhost", version)...)
	const revoke = "REVOKE SYSTEM_VARIABLES_ADMIN ON *.* FROM 'lemah'@'localhost'"
	const grant = "GRANT SYSTEM_VARIABLES_ADMIN ON *.* TO 'lemah'@'localhost'"
	execAll(t, r.db, revoke)
	creds := storedCreds(t, r.inst, "lemah")
	r.seenHosts("10.9.9.9")
	r.promoted()

	refused := func(what string, p *pinRig, want, not []string) {
		t.Helper()
		resp := p.dispatch("mysql.quarantine", quarantineParams)
		if resp.OK || resp.Error == nil {
			t.Fatalf("%s: %+v, want the quarantine to fail", what, resp)
		}
		if resp.Error.Code != proto.CodeInternal {
			t.Errorf("%s: code %q", what, resp.Error.Code)
		}
		for _, w := range append([]string{"1227", "(lemah@localhost) kurang hak", "SYSTEM_VARIABLES_ADMIN"}, want...) {
			if !strings.Contains(resp.Error.Message, w) {
				t.Errorf("%s: message lacks %q: %q", what, w, resp.Error.Message)
			}
		}
		for _, n := range not {
			if strings.Contains(resp.Error.Message, n) {
				t.Errorf("%s: message says %q: %q", what, n, resp.Error.Message)
			}
		}
	}
	rig := func(role, source string) (*pinRig, string) {
		dir := pinDir(t, role, source)
		p := newPinRig(t, r.inst.HostWith(creds), dir)
		p.d.SeenPath = r.seen
		return p, dir
	}
	byRoot := []string{"SET SESSION sql_log_bin = 0; " + grant}
	byCLI := "sudo dbpanel agent grant-admin"

	// Pinned master, writable: only root MySQL can grant.
	m, mdir := rig("master", "")
	refused("master, writable", m, byRoot, []string{byCLI, "set-role"})
	if role := pinFile(t, mdir, mysql.RoleFile); role != "master" {
		t.Errorf("role %q after the failure", role)
	}
	if sro, ro := readOnly(t, r.db); sro || ro {
		t.Errorf("flags after the failure: %v %v", sro, ro)
	}

	// Pinned quarantined while writable: grant-admin would refuse it.
	q, _ := rig("quarantined", guardCandidateKey)
	refused("quarantined, writable", q, byRoot, []string{byCLI})

	// Both flags on: MySQL refuses a plain GRANT.
	execAll(t, r.db, "SET GLOBAL super_read_only = ON")
	refused("quarantined, locked", q, []string{byCLI}, []string{"sql_log_bin", "set-role"})
	m, _ = rig("master", "")
	refused("master, locked", m, []string{"sudo dbpanel agent set-role quarantined",
		"sudo dbpanel agent set-source " + guardCandidateKey, byCLI}, []string{"sql_log_bin"})

	// The printed remedy of the writable master is enough.
	execAll(t, r.db, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF", grant)
	m, mdir = rig("master", "")
	res := decode[proto.QuarantineResult](t, m.dispatch("mysql.quarantine", quarantineParams))
	if !res.Applied || res.GrantsNote != "" {
		t.Errorf("after the grant: %+v", res)
	}
	wantQuarantined(t, r.db, mdir, guardCandidateKey)

	// A stored login MySQL refuses, on the path of a failed quarantine.
	restore := mysql.SetQuarantineGrants(func(context.Context, mysql.Host) (string, []string, error) {
		return "", nil, mysql.NewStoredRefused("login ditolak (uji)")
	}, 2*time.Second)
	defer restore()
	execAll(t, r.db, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF")
	execAll(t, r.db, revoke)
	m, _ = rig("master", "")
	resp := m.dispatch("mysql.quarantine", quarantineParams)
	for _, w := range []string{"login ditolak (uji)", "SET PERSIST super_read_only = ON",
		"sudo dbpanel agent set-role quarantined", "sudo dbpanel agent reset-admin"} {
		if resp.Error == nil || !strings.Contains(resp.Error.Message, w) {
			t.Errorf("refused login: message lacks %q: %+v", w, resp.Error)
		}
	}
}

// TestQuarantineGrantsUnreadNeverDelays (R-137): grants that cannot be
// read are said to be unknown, and a read that hangs does not hold the
// answer past its bound.
func TestQuarantineGrantsUnreadNeverDelays(t *testing.T) {
	r := newQuarantineRig(t)
	r.seenHosts("10.9.9.9")
	r.promoted()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	restore := mysql.SetQuarantineGrants(func(context.Context, mysql.Host) (string, []string, error) {
		<-release
		return "", nil, nil
	}, 2*time.Second)
	defer restore()
	res := decode[proto.QuarantineResult](t, r.quarantine(quarantineParams))
	wantQuarantined(t, r.db, r.dir, guardCandidateKey)
	start := time.Now()
	res = decode[proto.QuarantineResult](t, r.quarantine(quarantineParams))
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("answer after %v", d)
	}
	for _, want := range []string{"tidak bisa diperiksa", "belum diketahui apakah lengkap", "Karantina tetap dipasang",
		"sudo dbpanel agent grant-admin", "sudo dbpanel agent reset-admin"} {
		if !strings.Contains(res.GrantsNote, want) {
			t.Errorf("hang: note lacks %q: %q", want, res.GrantsNote)
		}
	}

	mysql.SetQuarantineGrants(func(context.Context, mysql.Host) (string, []string, error) {
		return "", nil, errors.New("login ditolak (uji)")
	}, 2*time.Second)
	res = decode[proto.QuarantineResult](t, r.quarantine(quarantineParams))
	if !res.Applied || !strings.Contains(res.GrantsNote, "login ditolak (uji)") || !strings.Contains(res.GrantsNote, "tidak bisa diperiksa") {
		t.Errorf("error: %+v", res)
	}
}

// TestQuarantinedConnectNotFooledByRoles (R-138): on a quarantined server
// mysql.connect refuses an account that holds a needed privilege only
// through a role.
func TestQuarantinedConnectNotFooledByRoles(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	execAll(t, db, "CREATE ROLE 'admin_role'", "GRANT ALL ON *.* TO 'admin_role' WITH GRANT OPTION",
		"CREATE USER 'peran'@'localhost' IDENTIFIED BY 'Lemah-12345' DEFAULT ROLE 'admin_role'",
		"GRANT 'admin_role' TO 'peran'@'localhost'")
	creds := storedCreds(t, inst, "root")
	r := newPinRig(t, inst.HostWith(creds), pinDir(t, "quarantined", "10.9.9.9:3306"))
	r.d.Creds = creds
	resp := r.dispatch("mysql.connect", proto.ConnectParams{User: "peran", Password: "Lemah-12345", Host: "localhost", Port: inst.Port})
	wantRefused(t, "peran", resp, "dikarantina", "belum punya semua hak")
}

// TestPartialRevokeBlocksNothingNew (R354): a privilege revoked on one
// unrelated schema does not refuse connect, preflight or inventory, whose
// missing grants block Siapkan master and the certificate jobs, on any
// role; grant-admin's own reading still counts it.
func TestPartialRevokeBlocksNothingNew(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	execAll(t, db, "SET PERSIST partial_revokes = ON", "CREATE DATABASE lain",
		"CREATE USER 'cabut'@'localhost' IDENTIFIED BY 'Lemah-12345'",
		"GRANT ALL ON *.* TO 'cabut'@'localhost' WITH GRANT OPTION",
		"REVOKE SELECT, CREATE VIEW ON lain.* FROM 'cabut'@'localhost'")
	params := proto.ConnectParams{User: "cabut", Password: "Lemah-12345", Host: "localhost", Port: inst.Port}
	for _, role := range []struct{ pin, source string }{{"master", ""}, {"quarantined", "10.9.9.9:3306"}} {
		creds := storedCreds(t, inst, "root")
		r := newPinRig(t, inst.HostWith(creds), pinDir(t, role.pin, role.source))
		r.d.Creds = creds
		resp := r.dispatch("mysql.connect", params)
		if !resp.OK {
			t.Fatalf("%s: connect refused: %+v", role.pin, resp.Error)
		}
		if got := decode[proto.ConnectResult](t, resp).MissingGrants; len(got) != 0 {
			t.Errorf("%s: connect MissingGrants = %q", role.pin, got)
		}
		if got := decode[proto.ConnectResult](t, r.dispatch("mysql.inventory", nil)).MissingGrants; len(got) != 0 {
			t.Errorf("%s: inventory MissingGrants = %q", role.pin, got)
		}
		for _, check := range decode[proto.PreflightResult](t, r.dispatch("mysql.preflight", proto.PreflightParams{Role: "master"})).Checks {
			if strings.Contains(check.Detail+strings.Join(check.FixSQL, " "), "GRANT ") {
				t.Errorf("%s: preflight asks for a grant: %+v", role.pin, check)
			}
		}
	}

	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	stmts, err := mysql.MissingAdminGrants(context.Background(), conn, "cabut@localhost")
	if err != nil || !strings.Contains(strings.Join(stmts, "\n"), "SELECT") {
		t.Errorf("grant-admin's reading = %q, %v; want SELECT", stmts, err)
	}
}
