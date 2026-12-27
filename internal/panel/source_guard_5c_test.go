package panel

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The rules of TestSourceGuards5c.
const (
	guardNoVerifyOff = "certificate check switched off"
	guardNoSkip      = "skip-verify"
	guardNoneTLS     = "REQUIRE NONE"
	guardSecretLog   = "password in a log or audit call"
)

// guardRequireNoneAllowed are the statements that may say REQUIRE NONE, by
// file and how many: they make and print the agent's own admin account
// (dbpanel_admin@localhost), which logs in over the local socket. It is not
// an account another server logs in with (those are REQUIRE SSL).
var guardRequireNoneAllowed = map[string]int{
	"agent/cli_admin.go":             1,
	"agent/drivers/mysql/install.go": 1,
}

// guardVerifyOffAllowed are the assignments that may set Verify to false, by
// file and how many. source_login.go empties the two fields of the source it
// does not read: the CA travels in ca_pem and the login always verifies
// against it, so nothing is switched off.
var guardVerifyOffAllowed = map[string]int{
	"agent/drivers/mysql/source_login.go": 1,
}

// guardScrubbers are the functions whose first argument is shown and whose
// other arguments are the secrets taken out of it.
var guardScrubbers = map[string]bool{"shownAddr": true}

// guardLogCalls are the functions that write a log line or an audit record,
// by the name they are called with. The slog methods are matched with their
// receiver (guardSlogCall).
var guardLogCalls = map[string]bool{
	"logf": true, "warn": true, "warnLimited": true, "auditAccount": true, "AddAuditRecord": true,
}

var guardSlogMethods = map[string]bool{
	"Debug": true, "Info": true, "Warn": true, "Error": true, "Log": true, "LogAttrs": true,
	"DebugContext": true, "InfoContext": true, "WarnContext": true, "ErrorContext": true,
	"With": true,
}

// guardVerifyFields are the fields that ask for a checked certificate.
var guardVerifyFields = map[string]bool{"Verify": true, "VerifyServerCert": true, "VerifyIdentity": true}

// guardName is the name an expression ends with: x, or the y of x.y.
func guardName(x ast.Expr) string {
	switch x := x.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return x.Sel.Name
	}
	return ""
}

// guardString is the string a literal or a concatenation spells; a part that
// is not a literal reads as a space.
func guardString(x ast.Expr) (s string, has bool) {
	switch x := x.(type) {
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			v, err := strconv.Unquote(x.Value)
			return v, err == nil
		}
	case *ast.ParenExpr:
		return guardString(x.X)
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			a, ok1 := guardString(x.X)
			b, ok2 := guardString(x.Y)
			return a + b, ok1 || ok2
		}
	}
	return " ", false
}

// guardLogCall reports whether c writes a log line or an audit record.
func guardLogCall(c *ast.CallExpr) bool {
	name := guardName(c.Fun)
	if guardLogCalls[name] {
		return true
	}
	sel, ok := c.Fun.(*ast.SelectorExpr)
	if !ok || !guardSlogMethods[name] {
		return false
	}
	recv := strings.ToLower(guardName(sel.X))
	return strings.HasSuffix(recv, "log") || strings.HasSuffix(recv, "logger")
}

// guardSecretName is the first name among args that says it is a password,
// "" when none does. Text inside a string literal is not a name.
func guardSecretName(args []ast.Expr) string {
	found := ""
	for _, a := range args {
		var see func(ast.Node) bool
		see = func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok && guardScrubbers[guardName(c.Fun)] && len(c.Args) > 0 {
				ast.Inspect(c.Args[0], see)
				return false
			}
			if id, ok := n.(*ast.Ident); ok && found == "" &&
				(strings.Contains(id.Name, "Password") || strings.Contains(id.Name, "password")) {
				found = id.Name
			}
			return true
		}
		ast.Inspect(a, see)
	}
	return found
}

// guardScan is what of f breaks the rules, as "file:line: name: rule"; name
// is f's path below internal/. logCalls counts the log and audit calls seen.
func guardScan(fset *token.FileSet, name string, f *ast.File) (found []string, logCalls int) {
	report := func(n ast.Node, rule string) {
		found = append(found, name+":"+strconv.Itoa(fset.Position(n.Pos()).Line)+": "+rule)
	}
	isFalse := func(x ast.Expr) bool {
		id, ok := x.(*ast.Ident)
		return ok && id.Name == "false"
	}
	var visit func(ast.Node) bool
	visit = func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.KeyValueExpr:
			if guardVerifyFields[guardName(x.Key)] && isFalse(x.Value) {
				report(x, guardNoVerifyOff)
			}
		case *ast.AssignStmt:
			for i, l := range x.Lhs {
				if i < len(x.Rhs) && guardVerifyFields[guardName(l)] && isFalse(x.Rhs[i]) {
					report(x, guardNoVerifyOff)
				}
			}
		case *ast.BasicLit, *ast.BinaryExpr:
			s, has := guardString(x.(ast.Expr))
			if !has {
				return true
			}
			if strings.Contains(s, "skip-verify") {
				report(x, guardNoSkip)
			}
			for range strings.Count(strings.Join(strings.Fields(strings.ToUpper(s)), " "), "REQUIRE NONE") {
				report(x, guardNoneTLS)
			}
			// The whole concatenation was judged; calls inside it are
			// still walked.
			ast.Inspect(x, func(m ast.Node) bool {
				if c, ok := m.(*ast.CallExpr); ok {
					ast.Inspect(c, visit)
					return false
				}
				return true
			})
			return false
		case *ast.CallExpr:
			if guardLogCall(x) {
				logCalls++
				if guardSecretName(x.Args) != "" {
					report(x, guardSecretLog)
				}
			}
		}
		return true
	}
	ast.Inspect(f, visit)
	return found, logCalls
}

func TestSourceGuards5c(t *testing.T) {
	// Each rule fails on its fixture, and only that rule.
	for _, c := range []struct{ name, src, want string }{
		{"literal Verify", `var c = PeerCred{Host: h, Verify: false}`, guardNoVerifyOff},
		{"literal VerifyServerCert", `var c = Source{VerifyServerCert: false}`, guardNoVerifyOff},
		{"literal VerifyIdentity", `var c = &Dump{VerifyIdentity: false}`, guardNoVerifyOff},
		{"assignment", `func f() { p.Source.Verify = false }`, guardNoVerifyOff},
		{"assignment in a list", `func f() { p.Host, p.VerifyIdentity = h, false }`, guardNoVerifyOff},
		{"skip-verify", `var dsn = "tls=" + "skip-verify"`, guardNoSkip},
		{"require none", `var q = "CREATE USER 'dbpanel_r1'@'10.0.0.1' REQUIRE NONE"`, guardNoneTLS},
		{"require none in pieces", `var q = "CREATE USER " + name + " require " + "none"`, guardNoneTLS},
		{"slog", `func f() { slog.Info("made", "password", password) }`, guardSecretLog},
		{"logger", `func f() { r.log.Warn("made", "p", p.Password) }`, guardSecretLog},
		{"slog attribute", `func f() { log.Info("made", slog.String("p", acc.PasswordEnc)) }`, guardSecretLog},
		{"logf", `func f() { jr.logf("info", "account %s", newReplPassword()) }`, guardSecretLog},
		{"agent warn", `func f() { d.warn("x", "p", replPassword) }`, guardSecretLog},
		{"auditAccount", `func f() { r.auditAccount("made", topo.ReplPasswordEnc) }`, guardSecretLog},
		{"AddAuditRecord", `func f() { st.AddAuditRecord(store.AuditRecord{Detail: password}) }`, guardSecretLog},
		{"a scrubbed password itself", `func f() { r.auditAccount("x", shownAddr(password, "")) }`, guardSecretLog},
		{"clean", `func f() { p.Verify = true; slog.Info("password changed", "user", acc.Name); err.Error(); ` +
			`setPassword(password); jr.logf("info", shownAddr(host, password)) }` + "\n" + `var c = PeerCred{Verify: true}` + "\n" + `var q = "REQUIRE SSL"`, ""},
	} {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, c.name+".go", "package x\n"+c.src, 0)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		found, _ := guardScan(fset, "x/x.go", f)
		switch {
		case c.want == "" && len(found) != 0:
			t.Errorf("%s: a clean source is refused: %v", c.name, found)
		case c.want != "" && (len(found) != 1 || !strings.HasSuffix(found[0], c.want)):
			t.Errorf("%s: found %q, want one %q", c.name, found, c.want)
		}
	}

	files, calls := 0, 0
	// What each of the two lists of allowed sites was used, by rule.
	allowances := map[string]map[string]int{guardNoneTLS: guardRequireNoneAllowed, guardNoVerifyOff: guardVerifyOffAllowed}
	used := map[string]map[string]int{guardNoneTLS: {}, guardNoVerifyOff: {}}
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(filepath.ToSlash(path), "../")
		files++
		found, n := guardScan(fset, name, f)
		calls += n
		for _, v := range found {
			rule := v[strings.LastIndex(v, ": ")+2:]
			if used[rule] != nil && used[rule][name] < allowances[rule][name] {
				used[rule][name]++
				continue
			}
			t.Error(v)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// The scan must not lose its way: it reads the tree and sees its calls.
	if files < 100 || calls < 100 {
		t.Errorf("scanned %d files and %d log calls", files, calls)
	}
	for rule, list := range allowances {
		for name, n := range list {
			if used[rule][name] != n {
				t.Errorf("%s: %s is allowed %d times and found %d; correct the list", name, rule, n, used[rule][name])
			}
		}
	}
}
