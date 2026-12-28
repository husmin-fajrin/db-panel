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

// TestQuarantineReportsWeakAccount (R-137): a stored agent account that
// lacks privileges never stops a quarantine; the answer names what is
// missing and grant-admin, also on a second quarantine. A complete account
// gets no note.
func TestQuarantineReportsWeakAccount(t *testing.T) {
	r := newQuarantineRig(t)
	execAll(t, r.db, "CREATE USER 'lemah'@'localhost' IDENTIFIED BY 'Lemah-12345'",
		"GRANT ALL ON *.* TO 'lemah'@'localhost' WITH GRANT OPTION",
		"REVOKE RELOAD, CREATE VIEW ON *.* FROM 'lemah'@'localhost'")
	r.d.Host = r.inst.HostWith(storedCreds(t, r.inst, "lemah"))
	r.seenHosts("10.9.9.9")
	r.promoted()

	for _, pass := range []string{"first", "again"} {
		res := decode[proto.QuarantineResult](t, r.quarantine(quarantineParams))
		for _, want := range []string{"Akun MySQL agent di server ini (lemah@localhost) kurang hak",
			"sudo dbpanel agent grant-admin", "RELOAD", "CREATE VIEW", "Karantina tetap dipasang"} {
			if !strings.Contains(res.GrantsNote, want) {
				t.Errorf("%s: note lacks %q: %q", pass, want, res.GrantsNote)
			}
		}
		if !res.Applied {
			t.Errorf("%s: %+v, want applied", pass, res)
		}
	}
	wantQuarantined(t, r.db, r.dir, guardCandidateKey)

	execAll(t, r.db, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF",
		"GRANT RELOAD, CREATE VIEW ON *.* TO 'lemah'@'localhost'")
	if res := decode[proto.QuarantineResult](t, r.quarantine(quarantineParams)); res.GrantsNote != "" || !res.Applied {
		t.Errorf("complete account: %+v", res)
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

// TestQuarantinedConnectNotFooledByRolesOrRevokes (R-138): on a
// quarantined server mysql.connect refuses an account that holds a needed
// privilege only through a role, or has it partly revoked.
func TestQuarantinedConnectNotFooledByRolesOrRevokes(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	execAll(t, db, "SET PERSIST partial_revokes = ON",
		"CREATE ROLE 'admin_role'", "GRANT ALL ON *.* TO 'admin_role' WITH GRANT OPTION",
		"CREATE USER 'peran'@'localhost' IDENTIFIED BY 'Lemah-12345' DEFAULT ROLE 'admin_role'",
		"GRANT 'admin_role' TO 'peran'@'localhost'",
		"CREATE DATABASE lama", "CREATE USER 'cabut'@'localhost' IDENTIFIED BY 'Lemah-12345'",
		"GRANT ALL ON *.* TO 'cabut'@'localhost' WITH GRANT OPTION",
		"REVOKE SELECT ON lama.* FROM 'cabut'@'localhost'")
	creds := storedCreds(t, inst, "root")
	r := newPinRig(t, inst.HostWith(creds), pinDir(t, "quarantined", "10.9.9.9:3306"))
	r.d.Creds = creds
	for _, user := range []string{"peran", "cabut"} {
		resp := r.dispatch("mysql.connect", proto.ConnectParams{User: user, Password: "Lemah-12345", Host: "localhost", Port: inst.Port})
		wantRefused(t, user, resp, "dikarantina", "belum punya semua hak")
	}
}
