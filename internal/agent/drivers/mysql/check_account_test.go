package mysql

// Plan 5c task 16: the check login dbpanel_cek@'%' and the names the agent
// knows its own accounts by.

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

// TestConnectionsHideServiceAccounts: the four kinds of account the agent
// knows as its own are hidden; the replication account of an older dbpanel
// and any other dbpanel_ name are shown.
func TestConnectionsHideServiceAccounts(t *testing.T) {
	for user, hidden := range map[string]bool{
		"dbpanel_cek":           true,
		"dbpanel_r12_4fa19c03":  true,
		"dbpanel_dump_0123abcd": true,
		"dbpanel_klon_0123abcd": true,
		"dbpanel_repl":          false,
		"dbpanel_x":             false,
	} {
		if got := serviceAccount(user); got != hidden {
			t.Errorf("serviceAccount(%q) = %v, want %v", user, got, hidden)
		}
	}
}

// TestNoOldLoginNameInCode: no string in the product's code names the old
// shared account, except where it is looked for (LegacyAccounts) and where
// the panel tells the operator about it (P550).
func TestNoOldLoginNameInCode(t *testing.T) {
	allowed := map[string]bool{
		"agent/drivers/mysql/preflight.go:legacyLoginName":       true,
		"panel/orchestrator/prepare_master.go:legacyLoginName":   true,
		"panel/orchestrator/prepare_master.go:textLegacyAccount": true,
	}
	root := "../../.."
	fset := token.NewFileSet()
	seen, files := map[string]bool{}, 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		files++
		rel, _ := filepath.Rel(root, path)
		check := func(owner string, n ast.Node) {
			ast.Inspect(n, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				s, err := strconv.Unquote(lit.Value)
				if err != nil || !strings.Contains(strings.ToLower(s), "dbpanel_repl") {
					return true
				}
				key := filepath.ToSlash(rel) + ":" + owner
				if !allowed[key] {
					t.Errorf("%s: a string names the old shared account (%s)", fset.Position(lit.Pos()), key)
				}
				seen[key] = true
				return true
			})
		}
		for _, decl := range f.Decls {
			switch x := decl.(type) {
			case *ast.FuncDecl:
				check(x.Name.Name, x)
			case *ast.GenDecl:
				for _, spec := range x.Specs {
					if vs, ok := spec.(*ast.ValueSpec); ok {
						check(vs.Names[0].Name, vs)
					} else {
						check("decl", spec)
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files < 100 {
		t.Fatalf("only %d files read", files)
	}
	for key := range allowed {
		if !seen[key] {
			t.Errorf("%s no longer names the old account: update the list", key)
		}
	}
}
