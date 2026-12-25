package mysql_test

import (
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const (
	raName = "dbpanel_r12_4fa19c03"
	raPw   = "Replica-acct-Pw1"
)

var replicaAccountCases = []pinCase{
	{"mysql.ensureReplicaAccount", proto.EnsureReplicaAccountParams{Name: raName, Host: "10.0.0.5", Password: raPw}},
	{"mysql.dropReplicaAccount", proto.DropReplicaAccountParams{Name: raName}},
	{"mysql.replicaAccounts", nil},
}

func TestReplicaAccountName(t *testing.T) {
	for _, name := range []string{raName, "dbpanel_r1234567890_00000000"} {
		if !mysql.ReplicaAccountRe.MatchString(name) {
			t.Errorf("%q refused, want accepted", name)
		}
	}
	bad := []string{"dbpanel_r0_4fa19c03", "dbpanel_r012_4fa19c03", "dbpanel_r12_4FA19C03", "dbpanel_repl",
		"dbpanel_dump_4fa19c03", "dbpanel_r12_4fa19c03x", "app"}
	// Nothing but a per-replica account is made or dropped, whatever the
	// role pin: the name is refused before MySQL is asked (the rig has none).
	r := newPinRig(t, nil, pinDir(t, "master", ""))
	for _, name := range bad {
		if mysql.ReplicaAccountRe.MatchString(name) {
			t.Errorf("%q accepted, want refused", name)
		}
		want := `nama akun replikasi tidak valid: "` + name + `"; harus berbentuk dbpanel_r<nomor server>_<8 heksa>`
		for _, c := range []pinCase{
			{"mysql.ensureReplicaAccount", proto.EnsureReplicaAccountParams{Name: name, Host: "10.0.0.5", Password: raPw}},
			{"mysql.dropReplicaAccount", proto.DropReplicaAccountParams{Name: name}},
		} {
			resp := r.dispatch(c.cmd, c.params)
			if resp.OK || resp.Error == nil || resp.Error.Message != want {
				t.Errorf("%s of %q = %+v, want %q", c.cmd, name, resp.Error, want)
			}
		}
	}
	for what, p := range map[string]proto.EnsureReplicaAccountParams{
		"no password":       {Name: raName, Host: "10.0.0.5"},
		"control character": {Name: raName, Host: "10.0.0.5", Password: "a\nb"},
		"pattern host":      {Name: raName, Host: "%", Password: raPw},
	} {
		resp := r.dispatch("mysql.ensureReplicaAccount", p)
		if resp.OK || resp.Error == nil || resp.Error.Message == mysql.ErrNoHost.Error() || strings.Contains(resp.Error.Message, raPw) {
			t.Errorf("%s = %+v, want a parameter refusal without the password", what, resp.Error)
		}
	}
}

func TestAccountIP(t *testing.T) {
	for in, want := range map[string]string{
		"10.0.0.5":        "10.0.0.5",
		"::ffff:10.0.0.5": "10.0.0.5",
		"2001:DB8::5":     "2001:db8::5",
	} {
		if ip, err := mysql.AccountIP(in); err != nil || ip != want {
			t.Errorf("accountIP(%q) = %q, %v; want %q", in, ip, err, want)
		}
	}
	for _, in := range []string{"%", "10.0.0.%", "10.0.0._", "10.0.0.0/255.255.255.0", "localhost", "db1", "127.0.0.1",
		"127.9.9.9", "::1", "0.0.0.0", "::", "224.0.0.1", "ff02::1", "fe80::1%eth0", ""} {
		ip, err := mysql.AccountIP(in)
		if err == nil || ip != "" {
			t.Errorf("accountIP(%q) = %q, %v; want an error", in, ip, err)
		}
	}
	_, err := mysql.AccountIP("db1")
	const want = `alamat akun replikasi tidak valid: "db1"; harus satu alamat IP replika, bukan nama atau pola, dan bukan alamat loopback, nol atau multicast`
	if err == nil || err.Error() != want {
		t.Errorf("accountIP(db1) error = %v, want %q", err, want)
	}
}

func TestReplicaAccountCommandsOnlyOnMaster(t *testing.T) {
	const src = "10.0.0.1:3306"
	qdir := pinDir(t, "quarantined", src)
	approveRebuild(t, qdir, src)
	for _, s := range []struct{ role, dir string }{
		{"replica", pinDir(t, "replica", src)},
		{"quarantined", qdir},
		{"quarantined", pinDir(t, "quarantined", src)}, // without an approval
		{"unassigned", pinDir(t, "unassigned", "")},
		{"unassigned", pinDir(t, "", "")},
	} {
		r := newPinRig(t, nil, s.dir)
		for _, c := range replicaAccountCases {
			want := "server ini dipin sebagai " + s.role + "; perintah " + c.cmd + " ditolak. Untuk mengubah peran jalankan di server ini: sudo dbpanel agent set-role <peran>"
			resp := r.dispatch(c.cmd, c.params)
			if resp.OK || resp.Error == nil || resp.Error.Message != want {
				t.Errorf("%s on a %s = %+v, want %q", c.cmd, s.role, resp.Error, want)
			}
		}
	}
	r := newPinRig(t, nil, pinDir(t, "master", ""))
	for _, c := range replicaAccountCases {
		wantPastPins(t, c.cmd+" on a master", r.dispatch(c.cmd, c.params))
	}
}

func TestReplicaAccountStatementLogHidesPassword(t *testing.T) {
	q := "CREATE USER IF NOT EXISTS 'dbpanel_r12_4fa19c03'@'10.0.0.5' IDENTIFIED WITH caching_sha2_password BY 'rahasia' REQUIRE SSL"
	got := mysql.LoggedStmt(q)
	if strings.Contains(got, "rahasia") || !strings.HasPrefix(got, "CREATE USER IF NOT EXISTS 'dbpanel_r12_4fa19c03'@'10.0.0.5'") {
		t.Errorf("loggedStmt = %q", got)
	}
	const other = "SET GLOBAL super_read_only = OFF"
	if got := mysql.LoggedStmt(other); got != other {
		t.Errorf("loggedStmt(%q) = %q", other, got)
	}
}
