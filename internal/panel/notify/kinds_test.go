package notify

// R-129: every alert kind the panel can raise is either silenced by a
// snooze or not, by name.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
)

// raisers are the monitor's functions that open an alert of the kind given
// as their second argument.
var raisers = []string{"raise", "raiseIfNone", "raiseLocked", "notice"}

// kindsInSource reads the panel's non-test code: the values of the monitor
// package's Kind constants, and the places that raise an alert with a kind
// written as a literal (which no constant, and so no test, would know).
func kindsInSource(t *testing.T) (kinds map[string]string, literals []string) {
	t.Helper()
	kinds = map[string]string{} // value -> constant
	fset := token.NewFileSet()
	literal := func(e ast.Expr) {
		if l, ok := e.(*ast.BasicLit); ok && l.Kind == token.STRING {
			literals = append(literals, fset.Position(l.Pos()).String())
		}
	}
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		inMonitor := filepath.Base(filepath.Dir(path)) == "monitor"
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.ValueSpec:
				for i, name := range n.Names {
					if !inMonitor || !strings.HasPrefix(name.Name, "Kind") || i >= len(n.Values) {
						continue
					}
					if l, ok := n.Values[i].(*ast.BasicLit); ok && l.Kind == token.STRING {
						v, err := strconv.Unquote(l.Value)
						if err != nil {
							t.Fatal(err)
						}
						kinds[v] = name.Name
					}
				}
			case *ast.CompositeLit:
				sel, ok := n.Type.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Alert" {
					return true
				}
				for _, el := range n.Elts {
					if kv, ok := el.(*ast.KeyValueExpr); ok {
						if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Kind" {
							literal(kv.Value)
						}
					}
				}
			case *ast.CallExpr:
				if sel, ok := n.Fun.(*ast.SelectorExpr); ok && slices.Contains(raisers, sel.Sel.Name) && len(n.Args) > 1 {
					literal(n.Args[1])
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return kinds, literals
}

func TestEveryAlertKindClassified(t *testing.T) {
	kinds, literals := kindsInSource(t)
	for _, want := range []string{monitor.KindMasterDown, monitor.KindQuarantineGrants} {
		if kinds[want] == "" {
			t.Fatalf("the source scan did not find %q: the scan is stale", want)
		}
	}
	for _, at := range literals {
		t.Errorf("%s raises an alert with a literal kind: give it a monitor.Kind constant", at)
	}
	all := monitor.AllKinds()
	for kind, name := range kinds {
		switch {
		case unsnoozableKinds[kind] && snoozableKinds[kind]:
			t.Errorf("%s (%q) is both snoozable and unsnoozable", name, kind)
		case !unsnoozableKinds[kind] && !snoozableKinds[kind]:
			t.Errorf("%s (%q) is in neither snoozableKinds nor unsnoozableKinds", name, kind)
		}
		if !slices.Contains(all, kind) {
			t.Errorf("%s (%q) is not in monitor.AllKinds", name, kind)
		}
	}
	for _, set := range []map[string]bool{snoozableKinds, unsnoozableKinds} {
		for kind := range set {
			if kinds[kind] == "" {
				t.Errorf("classified kind %q has no monitor.Kind constant", kind)
			}
		}
	}
}
