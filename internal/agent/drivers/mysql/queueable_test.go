package mysql_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// queueableStmt is a statement that can queue behind a MySQL lock and that
// only the helpers send (spec 6.10): a lift or put-back of super_read_only,
// the LockWrites/OpenWrites statements and the marker GRANT/REVOKE.
// It is matched at the start of any line of a literal, after blanks and in
// any case, so that a statement inside a stream the agent writes (the load
// trailer) is caught as well.
var queueableStmt = regexp.MustCompile(`(?im)^\s*(SET\s+GLOBAL\s+(super_)?read_only\s*=|SET\s+PERSIST\s+(super_)?read_only\s*=|` +
	`GRANT\s+SELECT\s+ON\s|REVOKE\s+ALL\s+PRIVILEGES\s+ON\s)`)

// boundedStream is the bound a statement inside a load stream must carry
// (S1): its session's lock_wait_timeout, set in the same stream.
var boundedStream = regexp.MustCompile(`(?im)^\s*SET\s+SESSION\s+lock_wait_timeout\s*=\s*\d+`)

// accountStmt is an account statement: it queues behind a backup lock and
// lands after a client that only gave up (U-8).
var accountStmt = regexp.MustCompile(`(?im)^\s*(CREATE\s+USER\s|ALTER\s+USER\s|DROP\s+USER\s|GRANT\s|REVOKE\s|SET\s+PASSWORD\b)`)

// accountHelpers send an account statement with its bound (rule S).
var accountHelpers = []string{"accountExec", "boundedExec", "boundedDBExec"}

// knownAccountSites are the functions that hold an account statement and do
// not send it through a helper. Each is either a sender that predates rule S
// for account statements (to be decided on), or no sender at all.
var knownAccountSites = map[string]string{
	// Senders that predate rule S for account statements.
	"drivers/mysql/install.go:secureRoot": "root's own account at mysql.install",
	"drivers/mysql/install.go:ResetAdmin": "root's reset-admin of the agent's account",
	// Not product code: the login the test rigs replicate with.
	"drivers/mysql/testmysql/login.go:CreateReplUser": "test rigs only",
	// No sender: text for the operator, a privilege's name, or a row
	// compared or parsed.
	"cli_admin.go:decl":                               "operator text",
	"drivers/mysql/connect.go:decl":                   "privilege name",
	"drivers/mysql/connect.go:MissingAdminGrants":     "operator SQL",
	"drivers/mysql/connect.go:missingGrants":          "operator SQL",
	"drivers/mysql/rebuild_load.go:listingProof":      "parsed rows",
	"drivers/mysql/replica_account.go:accountShapeOK": "compared row",
}

// TestAccountStatementsOnlyThroughHelpers: a function of the agent that holds
// an account statement sends it through a helper, and sends nothing but
// fixed statements directly.
func TestAccountStatementsOnlyThroughHelpers(t *testing.T) {
	root := "../.."
	fset := token.NewFileSet()
	seen := map[string]bool{}
	found := 0
	// firstLiteral is the literal a statement expression starts with.
	var firstLiteral func(e ast.Expr) (string, bool)
	firstLiteral = func(e ast.Expr) (string, bool) {
		switch x := e.(type) {
		case *ast.BasicLit:
			s, err := strconv.Unquote(x.Value)
			return s, err == nil
		case *ast.BinaryExpr:
			return firstLiteral(x.X)
		}
		return "", false
	}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if rel == "drivers/mysql/bounded.go" || rel == "drivers/mysql/lifted.go" {
			return nil
		}
		af, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range af.Decls {
			name := "decl"
			if fd, ok := decl.(*ast.FuncDecl); ok {
				name = fd.Name.Name
			}
			holds, helper, direct := "", false, ""
			ast.Inspect(decl, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.BasicLit:
					if s, ok := firstLiteral(x); ok && x.Kind == token.STRING && accountStmt.MatchString(s) {
						holds = s
					}
				case *ast.CallExpr:
					fn := ""
					switch f := x.Fun.(type) {
					case *ast.Ident:
						fn = f.Name
					case *ast.SelectorExpr:
						fn = f.Sel.Name
					}
					helper = helper || slices.Contains(accountHelpers, fn)
					if (fn == "ExecContext" || fn == "Exec") && len(x.Args) >= 2 {
						if s, ok := firstLiteral(x.Args[1]); !ok || accountStmt.MatchString(s) {
							direct = fset.Position(x.Pos()).String()
						}
					}
				}
				return true
			})
			if holds == "" {
				continue
			}
			found++
			key := rel + ":" + name
			if _, known := knownAccountSites[key]; known {
				seen[key] = true
				continue
			}
			if !helper || direct != "" {
				t.Errorf("%s holds %q and does not send it through a helper only (helper call: %v, direct send: %s)",
					key, holds, helper, direct)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if found == 0 {
		t.Fatal("no statement found: the scan reads nothing")
	}
	for key := range knownAccountSites {
		if !seen[key] {
			t.Errorf("known site %s holds no account statement any more: update the list", key)
		}
	}
}

// TestQueueableStatementsOnlyThroughHelpers scans the agent's non-test
// sources: such a statement stands only in bounded.go and lifted.go, or as
// a definition (a top-level const or var) in the statement files, or in
// the operator's own SQL the preflight prints (never sent by the agent).
func TestQueueableStatementsOnlyThroughHelpers(t *testing.T) {
	helpers := map[string]bool{"drivers/mysql/bounded.go": true, "drivers/mysql/lifted.go": true}
	definitions := map[string]bool{
		"drivers/mysql/readonly.go":     true, // OpenWrites/LockWrites statements
		"drivers/mysql/promote_open.go": true, // a promotion's own write-opening
		"drivers/mysql/startlock.go":    true, // the init_file content of the start lock
	}
	operatorSQL := map[string]bool{"drivers/mysql/preflight.go:lockedGrantSession": true}
	// No SQL stream carries a flag statement: the full load's put-back is
	// the agent's, in the S5 order, before its FLUSH PRIVILEGES (N1).
	streams := map[string]bool{}
	root := "../.."
	fset := token.NewFileSet()
	found := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		af, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range af.Decls {
			name, isDef := "", false
			switch dd := decl.(type) {
			case *ast.FuncDecl:
				name = dd.Name.Name
			case *ast.GenDecl:
				isDef = dd.Tok == token.CONST || dd.Tok == token.VAR
				name = "decl"
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				s, err := strconv.Unquote(lit.Value)
				if err != nil || !queueableStmt.MatchString(s) {
					return true
				}
				found++
				switch {
				case helpers[rel]:
				case definitions[rel] && isDef:
				case operatorSQL[rel+":"+name]:
				case streams[rel+":"+name] && boundedStream.MatchString(s):
				default:
					t.Errorf("%s (%s): %q is sent outside the helpers", rel, fset.Position(lit.Pos()), s)
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if found == 0 {
		t.Fatal("no statement found: the scan reads nothing")
	}
}

// liftSites is spec 6.10's Files table: each lift site and the helper it
// must call (liftedWrite, or liftReadOnly/beginKind, whose hold ends in the
// S5 put-back), and the guards' put-backs (S5 order).
var liftSites = map[string][]string{
	"drivers/mysql/promote_marker.go:markPromoteOpt":         {"liftedWrite"},
	"drivers/mysql/promote_marker.go:clearOrphanMarkerRows":  {"liftedWriteHold"},
	"drivers/mysql/dump.go:dumpFrom":                         {"liftReadOnly", "putBackNow", "markNobodyAtRebuildEnd"},
	"drivers/mysql/lift.go:putBackNow":                       {"finish"},
	"drivers/mysql/clone.go:cloneFrom":                       {"liftReadOnly", "putBackS5", "markNobodyAtRebuildEnd"},
	"drivers/mysql/databases.go:dropLocalDatabases":          {"liftedWrite"},
	"drivers/mysql/check_account.go:makeCheckLoginLocal":     {"liftReadOnly"},
	"drivers/mysql/configure.go:installClonePlugin":          {"liftReadOnly"},
	"drivers/mysql/startlock_guard.go:releaseForPromote":     {"putBackS5"},
	"drivers/mysql/quarantine.go:guardQuarantined":           {"relockS5"},
	"drivers/mysql/promote_lock.go:ensureLocked":             {"relockWritesOn"},
	"drivers/mysql/dump.go:liftReadOnly":                     {"beginKind"},
	"drivers/mysql/lift.go:beginKind":                        {"beginEnv"},
	"drivers/mysql/lift.go:finish":                           {"putBack"},
	"drivers/mysql/lifted.go:liftedWriteHold":                {"beginEnv"},
	"drivers/mysql/lifted.go:putBackS5":                      {"putBackRound"},
	"drivers/mysql/lifted.go:LiftedCLI":                      {"liftedWrite"},
	"cli_rootsql.go:runLifted":                               {"LiftedCLI"},
	"drivers/mysql/dump.go:markNobodyRebuildOnce":            {"BackupLockHolder", "markPromoteFn"},
	"drivers/mysql/quarantine.go:guardQuarantineMarker":      {"markNobodyQuarantined"},
	"drivers/mysql/promote_lock.go:markNobodyUnderFlock":     {"markNobodyUnderFlockMode"},
	"drivers/mysql/promote_lock.go:markNobodyUnderFlockMode": {"markPromoteFn"},
}

// TestEveryLiftSiteUsesLiftedWrite: every lift site of the Files table,
// releaseForPromote and the clone end call the helper (the helper's own
// step order is TestLiftedWriteEveryBranch's; the statements only it may
// send are TestQueueableStatementsOnlyThroughHelpers').
func TestEveryLiftSiteUsesLiftedWrite(t *testing.T) {
	root := "../.."
	fset := token.NewFileSet()
	calls := map[string]map[string]bool{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		af, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range af.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			key := rel + ":" + fd.Name.Name
			set := map[string]bool{}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if c, ok := n.(*ast.CallExpr); ok {
					switch f := c.Fun.(type) {
					case *ast.Ident:
						set[f.Name] = true
					case *ast.SelectorExpr:
						set[f.Sel.Name] = true
					}
				}
				return true
			})
			calls[key] = set
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for site, want := range liftSites {
		if want == nil {
			continue
		}
		got, ok := calls[site]
		if !ok {
			t.Errorf("lift site %s is gone: update the table", site)
			continue
		}
		for _, w := range want {
			if !got[w] {
				t.Errorf("%s does not call %s", site, w)
			}
		}
	}
}
