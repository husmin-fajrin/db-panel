package mysql_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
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
	// The full load's put-back goes in the load stream (X7: no agent
	// session may set the flag after the master's accounts are loaded),
	// bounded in that stream; when it does not land the agent's S5 rounds
	// take over (dumpFrom). Allowed only with its bound.
	streams := map[string]bool{"drivers/mysql/dump.go:loadTrailer": true}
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
	"drivers/mysql/promote_marker.go:markPromoteOpt":        {"liftedWrite"},
	"drivers/mysql/promote_marker.go:clearOrphanMarkerRows": {"liftedWriteHold"},
	"drivers/mysql/dump.go:dumpFrom":                        {"liftReadOnly", "putBackNow", "markNobodyAtRebuildEnd"},
	"drivers/mysql/lift.go:putBackNow":                      {"finish"},
	"drivers/mysql/clone.go:cloneFrom":                      {"liftReadOnly", "putBackS5", "markNobodyAtRebuildEnd"},
	"drivers/mysql/databases.go:dropLocalDatabases":         {"liftedWrite"},
	"drivers/mysql/users.go:createAccount":                  {"liftReadOnly"},
	"drivers/mysql/configure.go:installClonePlugin":         {"liftReadOnly"},
	"drivers/mysql/startlock_guard.go:releaseForPromote":    {"putBackS5"},
	"drivers/mysql/quarantine.go:guardQuarantined":          {"relockS5"},
	"drivers/mysql/promote_lock.go:ensureLocked":            {"relockWritesOn"},
	"drivers/mysql/dump.go:liftReadOnly":                    {"beginKind"},
	"drivers/mysql/lift.go:beginKind":                       {"beginEnv"},
	"drivers/mysql/lift.go:finish":                          {"putBack"},
	"drivers/mysql/lifted.go:liftedWriteHold":               {"beginEnv"},
	"drivers/mysql/lifted.go:putBackS5":                     {"putBackRound"},
	"drivers/mysql/lifted.go:LiftedCLI":                     {"liftedWrite"},
	"cli_rootsql.go:runLifted":                              {"LiftedCLI"},
	"drivers/mysql/dump.go:markNobodyRebuildOnce":           {"BackupLockHolder", "markPromoteFn"},
	"drivers/mysql/quarantine.go:guardQuarantineMarker":     {"markNobodyQuarantined"},
	"drivers/mysql/promote_lock.go:markNobodyUnderFlock":    {"markPromoteFn"},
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
