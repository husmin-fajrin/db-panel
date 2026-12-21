package agent

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var planIDInText = regexp.MustCompile(`\bP[0-9]{3}[a-z]?\b`)

// TestNoPlanIDInOperatorTexts: no operator text of the agent or the panel
// names a plan id (P417, P418, ...): an operator cannot look one up. Only
// string literals of two or more words are texts; box identifiers such as
// "P143k" are single words and stay.
func TestNoPlanIDInOperatorTexts(t *testing.T) {
	for _, dir := range []string{".", "drivers/mysql", "../panel/orchestrator", "../panel/monitor", "../panel/web", "../panel/agentapi"} {
		fset := token.NewFileSet()
		pkgs, err := parser.ParseDir(fset, dir, func(fi os.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, pkg := range pkgs {
			for name, f := range pkg.Files {
				ast.Inspect(f, func(n ast.Node) bool {
					lit, ok := n.(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						return true
					}
					s, err := strconv.Unquote(lit.Value)
					if err == nil && len(strings.Fields(s)) >= 2 && planIDInText.MatchString(s) {
						t.Errorf("%s:%d: operator text names a plan id %q", filepath.Base(name), fset.Position(lit.Pos()).Line, planIDInText.FindString(s))
					}
					return true
				})
			}
		}
	}
}
