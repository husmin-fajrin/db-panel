package grants

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// TestStatementStrict: the forms the agent's missingGrants and
// MissingAdminGrants print today pass and come back as the panel's own
// statement; anything else, however close, does not.
func TestStatementStrict(t *testing.T) {
	const acct = "dbpanel@localhost"
	const to = " ON *.* TO 'dbpanel'@'localhost'"
	pass := []string{
		// missingGrants: the static privileges in one statement.
		"GRANT CREATE USER, RELOAD, PROCESS, SELECT, LOCK TABLES, SHOW VIEW, TRIGGER, EVENT, REPLICATION CLIENT, REPLICATION SLAVE" + to,
		// The replica's data privileges.
		"GRANT DROP, CREATE, INSERT, UPDATE, DELETE, ALTER, INDEX, CREATE VIEW, CREATE ROUTINE, ALTER ROUTINE, REFERENCES, CREATE TEMPORARY TABLES" + to,
		// The dynamic ones, with GRANT OPTION when a grantable one is in.
		"GRANT SYSTEM_VARIABLES_ADMIN, REPLICATION_SLAVE_ADMIN, BACKUP_ADMIN, CLONE_ADMIN, PERSIST_RO_VARIABLES_ADMIN, CONNECTION_ADMIN, FLUSH_TABLES" + to + " WITH GRANT OPTION",
		"GRANT CONNECTION_ADMIN" + to,
		// GRANT OPTION on the static privileges.
		"GRANT USAGE" + to + " WITH GRANT OPTION",
		// MissingAdminGrants' listing privilege.
		"GRANT SHOW DATABASES" + to,
		"GRANT RELOAD" + to,
	}
	for _, item := range pass {
		got, ok := Statement(item, acct)
		if !ok || got != item {
			t.Errorf("Statement(%q) = %q, %v; want the same statement, true", item, got, ok)
		}
	}

	fail := []string{
		"",
		"GRANT RELOAD" + to + ";",
		"GRANT RELOAD" + to + "; DROP DATABASE shop",
		"GRANT RELOAD" + to + "\n\\! rm -rf /",
		"\\! sh\nGRANT RELOAD" + to,
		"GRANT RELOAD" + to + "\n",
		" GRANT RELOAD" + to,
		"GRANT RELOAD" + to + " ",
		"GRANT RELOAD‮" + to,
		"GRANT RELOAD ON *.* TO 'dbpanel'@'localhost‮'",
		"GRANT RELOAD ON *.* TO 'other'@'localhost'",
		"GRANT RELOAD ON *.* TO 'dbpanel'@'%'",
		"GRANT RELOAD ON *.* TO `dbpanel`@`localhost`",
		"GRANT RELOAD ON *.* TO dbpanel@localhost",
		"GRANT RELOAD ON *.* TO 'dbpanel'@'localhost', 'other'@'%'",
		"GRANT RELOAD ON shop.*" + strings.TrimPrefix(to, " ON *.*"),
		"GRANT RELOAD ON `shop`.*" + strings.TrimPrefix(to, " ON *.*"),
		"GRANT SUPER" + to,
		"GRANT ALL" + to,
		"GRANT ALL PRIVILEGES" + to,
		"GRANT FILE" + to,
		"GRANT GRANT OPTION" + to,
		"GRANT USAGE" + to,
		"GRANT USAGE, RELOAD" + to + " WITH GRANT OPTION",
		"GRANT RELOAD, RELOAD" + to,
		"GRANT RELOAD,PROCESS" + to,
		"GRANT RELOAD,  PROCESS" + to,
		"GRANT  RELOAD" + to,
		"GRANT" + to,
		"grant reload" + strings.ToLower(to),
		"GRANT reload" + to,
		"REVOKE RELOAD" + to,
		"GRANT RELOAD" + to + " WITH GRANT OPTION WITH GRANT OPTION",
		"GRANT RELOAD" + to + " IDENTIFIED BY 'x'",
		"GRANT RELOAD" + to + " /* x */",
		"GRANT `RELOAD`" + to,
		"GRANT ROLE_ADMIN" + to,
		"GRANT r1" + to,
	}
	for _, item := range fail {
		if got, ok := Statement(item, acct); ok || got != "" {
			t.Errorf("Statement(%q) = %q, %v; want \"\", false", item, got, ok)
		}
	}
}

// TestStatementAccountQuoting: the panel quotes the inventory account
// itself, and only an account it can quote with nothing to escape: a quote,
// a backtick, a backslash, a second @ or a control character in either
// part is refused, as is an empty part.
func TestStatementAccountQuoting(t *testing.T) {
	ok := map[string]string{
		"adm@%":                       "'adm'@'%'",
		"adm@10.0.0.%":                "'adm'@'10.0.0.%'",
		"adm@::1":                     "'adm'@'::1'",
		"adm@10.0.0.0/255.255.255.0":  "'adm'@'10.0.0.0/255.255.255.0'",
		"panel_admin@db-1.example.id": "'panel_admin'@'db-1.example.id'",
	}
	for acct, quoted := range ok {
		item := "GRANT RELOAD ON *.* TO " + quoted
		if got, good := Statement(item, acct); !good || got != item {
			t.Errorf("account %q: Statement(%q) = %q, %v; want the same statement, true", acct, item, got, good)
		}
	}
	bad := []string{
		"o'brien@localhost", "adm@local'host",
		"a`b@localhost", "adm@local`host",
		`a\b@localhost`, `adm@local\host`,
		"a@b@localhost",
		"adm@local\nhost", "adm@local‮host", "ad m@localhost",
		"adm", "@localhost", "adm@", "",
		strings.Repeat("u", 33) + "@localhost",
	}
	for _, acct := range bad {
		// The item quotes the account as the agent's quoteAccount would.
		user, host, _ := strings.Cut(acct, "@")
		q := func(s string) string { return "'" + strings.NewReplacer(`\`, `\\`, `'`, `''`).Replace(s) + "'" }
		item := "GRANT RELOAD ON *.* TO " + q(user) + "@" + q(host)
		if got, good := Statement(item, acct); good || got != "" {
			t.Errorf("account %q: Statement(%q) = %q, %v; want \"\", false", acct, item, got, good)
		}
	}
}

// TestStatementsDropAndDeduplicate: Statements keeps each panel statement
// once, in the agent's order, and says whether any item was dropped.
func TestStatementsDropAndDeduplicate(t *testing.T) {
	const acct = "adm@%"
	a := "GRANT RELOAD ON *.* TO 'adm'@'%'"
	b := "GRANT USAGE ON *.* TO 'adm'@'%' WITH GRANT OPTION"
	got, dropped := Statements([]string{a, b, a, "\\! sh", b}, acct)
	if !slices.Equal(got, []string{a, b}) || !dropped {
		t.Errorf("Statements = %q, %v; want [a b], true", got, dropped)
	}
	got, dropped = Statements([]string{a}, acct)
	if !slices.Equal(got, []string{a}) || dropped {
		t.Errorf("Statements = %q, %v; want [a], false", got, dropped)
	}
	got, dropped = Statements([]string{"x", "y"}, acct)
	if len(got) != 0 || !dropped {
		t.Errorf("Statements = %q, %v; want none, true", got, dropped)
	}
}

// TestMissingGrantPrivilegesMatchAgent keeps missingGrantPrivileges equal
// to what the agent can ask for: mysql.RequiredReplicaGrants() (which holds
// mysql.RequiredGrants()), plus every privilege literal in the agent's
// requiredGrants (FLUSH_TABLES) and every "GRANT <privilege> ON *.* TO "
// literal in MissingAdminGrants (SHOW DATABASES), both read from the
// agent's source so that a privilege added there fails here.
func TestMissingGrantPrivilegesMatchAgent(t *testing.T) {
	want := append([]string{}, mysql.RequiredReplicaGrants()...)
	for _, p := range mysql.RequiredGrants() {
		if !slices.Contains(want, p) {
			t.Errorf("RequiredGrants has %q, RequiredReplicaGrants does not", p)
		}
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "../../agent/drivers/mysql/connect.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var fromRequired, fromAdmin []string
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatal(err)
			}
			switch fn.Name.Name {
			case "requiredGrants":
				fromRequired = append(fromRequired, s)
			case "MissingAdminGrants":
				if p, ok := strings.CutPrefix(s, "GRANT "); ok {
					if p, ok := strings.CutSuffix(p, " ON *.* TO "); ok {
						fromAdmin = append(fromAdmin, p)
					}
				}
			}
			return true
		})
	}
	if !slices.Equal(fromRequired, []string{"FLUSH_TABLES"}) || !slices.Equal(fromAdmin, []string{"SHOW DATABASES"}) {
		t.Errorf("agent source: requiredGrants adds %q, MissingAdminGrants prints %q; want [FLUSH_TABLES], [SHOW DATABASES] (update this test and missingGrantPrivileges together)",
			fromRequired, fromAdmin)
	}
	want = append(append(want, fromRequired...), fromAdmin...)
	got := slices.Clone(missingGrantPrivileges)
	slices.Sort(want)
	want = slices.Compact(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("missingGrantPrivileges = %q\nwant (agent) %q", got, want)
	}
	if len(got) != len(missingGrantPrivileges) {
		t.Errorf("missingGrantPrivileges has duplicates: %q", missingGrantPrivileges)
	}
}

// TestKnownPin: the role pins the panel knows; anything else is unknown.
func TestKnownPin(t *testing.T) {
	for _, p := range []string{"", "master", "replica", "quarantined", "unassigned"} {
		if !KnownPin(p) {
			t.Errorf("KnownPin(%q) = false", p)
		}
	}
	for _, p := range []string{"Master", "master ", "master\n", "masters", "dikarantina", "x"} {
		if KnownPin(p) {
			t.Errorf("KnownPin(%q) = true", p)
		}
	}
}
