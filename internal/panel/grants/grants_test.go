package grants

import (
	"fmt"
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

// TestAdvise: Advise keeps each panel statement once, in the agent's
// order, and says whether any item was dropped (T28); for an account the
// panel will not quote it gives no statement, only the panel's own names
// of the privileges the strict parse read (P72), never T28.
func TestAdvise(t *testing.T) {
	const acct = "adm@%"
	a := "GRANT RELOAD ON *.* TO 'adm'@'%'"
	b := "GRANT USAGE ON *.* TO 'adm'@'%' WITH GRANT OPTION"
	got := Advise([]string{a, b, a, "\\! sh", b}, acct)
	if !slices.Equal(got.Statements, []string{a, b}) || !got.Unknown || got.Unquotable {
		t.Errorf("Advise = %+v; want [a b], Unknown", got)
	}
	got = Advise([]string{a}, acct)
	if !slices.Equal(got.Statements, []string{a}) || got.Unknown || got.Unquotable {
		t.Errorf("Advise = %+v; want [a]", got)
	}
	got = Advise([]string{"x", "y"}, acct)
	if len(got.Statements) != 0 || !got.Unknown || got.Unquotable {
		t.Errorf("Advise = %+v; want none, Unknown", got)
	}
	// No account reported (an older agent): T28, updating the agent helps.
	got = Advise([]string{a}, "")
	if len(got.Statements) != 0 || !got.Unknown || got.Unquotable {
		t.Errorf("Advise(no account) = %+v; want Unknown", got)
	}

	// An account the panel will not quote: the agent quotes it its way;
	// the panel reads the privileges only, by its own names, each once.
	items := []string{
		"GRANT RELOAD, PROCESS ON *.* TO 'o''brien'@'localhost'",
		"GRANT BACKUP_ADMIN, FLUSH_TABLES ON *.* TO 'o''brien'@'localhost' WITH GRANT OPTION",
		"GRANT RELOAD ON *.* TO 'o''brien'@'localhost'",
		"GRANT SUPER ON *.* TO 'o''brien'@'localhost'",        // not on the list
		"GRANT CREATE ON *.* TO 'mallory'@'%'",                // another account
		"GRANT DROP ON *.* TO 'o''brien'@'localhost'; \\! sh", // trailing bytes
	}
	got = Advise(items, "o'brien@localhost")
	if !got.Unquotable || got.Unknown || len(got.Statements) != 0 ||
		!slices.Equal(got.Privileges, []string{"RELOAD", "PROCESS"}) ||
		!slices.Equal(got.Grantable, []string{"BACKUP_ADMIN", "FLUSH_TABLES"}) || got.StaticGrantOption {
		t.Errorf("Advise(o'brien) = %+v; want RELOAD, PROCESS; BACKUP_ADMIN, FLUSH_TABLES with grant option", got)
	}
	// A privilege asked for with and without the grant option is listed
	// once, with it.
	got = Advise([]string{"GRANT RELOAD ON *.* TO 'o''brien'@'%'",
		"GRANT RELOAD, FLUSH_TABLES ON *.* TO 'o''brien'@'%' WITH GRANT OPTION"}, "o'brien@%")
	if len(got.Privileges) != 0 || !slices.Equal(got.Grantable, []string{"RELOAD", "FLUSH_TABLES"}) {
		t.Errorf("Advise(o'brien, twice) = %+v", got)
	}
	got = Advise([]string{"GRANT USAGE ON *.* TO ''@'localhost' WITH GRANT OPTION"}, "@localhost")
	if !got.Unquotable || len(got.Privileges) != 0 || len(got.Grantable) != 0 || !got.StaticGrantOption {
		t.Errorf("Advise(anonymous) = %+v; want the static grant option only", got)
	}
	got = Advise([]string{"\\! sh", "GRANT RELOAD ON *.* TO 'x'@'%'"}, `a\b@localhost`)
	if !got.Unquotable || got.Unknown || len(got.Privileges) != 0 || len(got.Grantable) != 0 || got.StaticGrantOption ||
		len(got.Statements) != 0 {
		t.Errorf("Advise(unreadable) = %+v; want Unquotable without privileges", got)
	}
}

// TestTextUnquotableAccount: P72, word for word: true for every account
// the panel will not quote (empty, too long, unusual characters), each
// privilege by the panel's own name and WITH GRANT OPTION named where the
// agent asks for it (per dynamic privilege; once for the static ones).
func TestTextUnquotableAccount(t *testing.T) {
	const head = "Panel tidak menampilkan perintah GRANT karena nama akun admin MySQL %s kosong, terlalu panjang, " +
		"atau memuat karakter yang tidak biasa."
	const exit = "klik Hubungkan ulang di halaman %s dan pakai akun yang namanya hanya huruf, angka, garis bawah, titik " +
		"dan tanda hubung."
	cases := []struct {
		who, page string
		adv       Advice
		want      string
	}{
		{"server ini", "server ini", Advice{Privileges: []string{"RELOAD", "PROCESS"},
			Grantable: []string{"BACKUP_ADMIN", "FLUSH_TABLES"}, StaticGrantOption: true},
			fmt.Sprintf(head, "server ini") + " Berikan sendiri hak ON *.* berikut di sesi MySQL sebagai root: RELOAD, PROCESS; " +
				"BACKUP_ADMIN, FLUSH_TABLES dengan WITH GRANT OPTION; GRANT OPTION untuk hak statis " +
				"(GRANT USAGE ON *.* … WITH GRANT OPTION). Atau " + fmt.Sprintf(exit, "server ini")},
		{"master", "server master", Advice{Grantable: []string{"FLUSH_TABLES"}},
			fmt.Sprintf(head, "master") + " Berikan sendiri hak ON *.* berikut di sesi MySQL sebagai root: " +
				"FLUSH_TABLES dengan WITH GRANT OPTION. Atau " + fmt.Sprintf(exit, "server master")},
		{"server ini", "server ini", Advice{Privileges: []string{"RELOAD"}},
			fmt.Sprintf(head, "server ini") + " Berikan sendiri hak ON *.* berikut di sesi MySQL sebagai root: RELOAD. Atau " +
				fmt.Sprintf(exit, "server ini")},
		{"master", "server master", Advice{},
			fmt.Sprintf(head, "master") + " Hak yang kurang tidak bisa dibaca panel: berikan sendiri hak yang diperiksa " +
				"panel (daftarnya di README, bagian Hubungkan MySQL) di sesi MySQL sebagai root, atau " +
				fmt.Sprintf(exit, "server master")},
	}
	for _, c := range cases {
		if got := TextUnquotableAccount(c.who, c.page, c.adv); got != c.want {
			t.Errorf("TextUnquotableAccount(%q, %q, %+v) =\n%q\nwant\n%q", c.who, c.page, c.adv, got, c.want)
		}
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

// TestLockedRecipeMatchesAgent: the recipe the panel shows for a server
// locked for everyone is word for word the one the agent prints
// (lockedGrantSession, lockedGrantHalfway); a change on one side fails here.
func TestLockedRecipeMatchesAgent(t *testing.T) {
	probe := []string{"G1", "G2"}
	if got, want := LockedSession(probe), mysql.LockedGrantSession(probe); !slices.Equal(got, want) {
		t.Errorf("LockedSession = %q\nagent        = %q", got, want)
	}
	if LockedHalfway != mysql.LockedGrantHalfway() {
		t.Errorf("LockedHalfway = %q\nagent         = %q", LockedHalfway, mysql.LockedGrantHalfway())
	}
}
