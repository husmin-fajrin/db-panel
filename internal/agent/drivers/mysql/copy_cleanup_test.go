package mysql_test

// The cleanup before a partial first copy against the scripted MySQL of
// load_rule_test.go: what a real server does not show.

import (
	"context"
	"strings"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

const createCheckLogin = `CREATE USER IF NOT EXISTS 'dbpanel_cek'@'%' IDENTIFIED WITH caching_sha2_password BY `

// A server error that quotes the CREATE loses the password, quoted and bare.
func TestCleanCopyAccountsMasksThePassword(t *testing.T) {
	// leakPassword as a literal of a statement.
	quoted := `'Rahasia''9\\` + leakMark + `'`
	create := createCheckLogin + quoted + " REQUIRE SSL"
	f := newLdFake(false, false, "OFF", "OFF")
	f.failStmt[create] = &gomysql.MySQLError{Number: 1064, Message: "near '" + create + "' (" + leakPassword + ")"}
	err := mysql.CleanCopyAccounts(context.Background(), f.host(t).db, leakPassword)
	if f.count(create) != 1 {
		t.Fatalf("CREATE not sent as expected: %q", f.logged())
	}
	if err == nil || !strings.Contains(err.Error(), "buat akun 'dbpanel_cek'@'%'") {
		t.Fatalf("err = %v, want the CREATE's failure", err)
	}
	if strings.Contains(err.Error(), leakMark) {
		t.Errorf("the password is shown: %v", err)
	}
}

// A statement whose client gave up is ended on the server from a second
// session, as the other account commands end theirs.
func TestCleanCopyAccountsEndsAbandonedStatement(t *testing.T) {
	t.Cleanup(mysql.SetKillConfirm(10*time.Millisecond, 100*time.Millisecond))
	create := createCheckLogin + "'sandi-cek' REQUIRE SSL"
	f := newLdFake(false, false, "OFF", "OFF")
	f.hang[create] = true
	if err := mysql.CleanCopyAccounts(context.Background(), f.host(t).db, "sandi-cek"); err == nil {
		t.Fatal("a CREATE that never answered succeeded")
	}
	if f.count("KILL QUERY ") == 0 {
		t.Errorf("no KILL QUERY for the abandoned CREATE: %q", f.logged())
	}
}
