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
var queueableStmt = regexp.MustCompile(`^(SET GLOBAL (super_)?read_only\s*=|SET PERSIST (super_)?read_only\s*=|GRANT SELECT ON |REVOKE ALL PRIVILEGES ON )`)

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
