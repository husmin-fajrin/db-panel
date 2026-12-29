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
var raisers = []string{"raise", "raiseIfNone", "raiseLocked", "raiseOpenLocked", "notice"}

// kindsInSource reads the panel's non-test code: the values of the monitor
// package's Kind constants, and the places that name a kind some other way
// (a literal, or a constant without the Kind prefix), which no constant of
// the registry, and so no test, would know. A kind is named where a raiser
// or a store.Alert takes it and in the alert rules; a variable there got it
// from one of those.
func kindsInSource(t *testing.T) (kinds map[string]string, unknown []string) {
	t.Helper()
	kinds = map[string]string{} // value -> constant
	fset := token.NewFileSet()
	consts := map[string]bool{} // every constant of the panel
	var sites []ast.Expr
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
			case *ast.GenDecl:
				if n.Tok != token.CONST {
					return true
				}
				for _, spec := range n.Specs {
					v := spec.(*ast.ValueSpec)
					for i, name := range v.Names {
						consts[name.Name] = true
						if !inMonitor || !strings.HasPrefix(name.Name, "Kind") || i >= len(v.Values) {
							continue
						}
						if l, ok := v.Values[i].(*ast.BasicLit); ok && l.Kind == token.STRING {
							s, err := strconv.Unquote(l.Value)
							if err != nil {
								t.Fatal(err)
							}
							kinds[s] = name.Name
						}
					}
				}
			case *ast.CompositeLit:
				// store.Alert{Kind: …}, and alertRule{kind: …}, whose type is
				// left out inside alertRules.
				for _, el := range n.Elts {
					if kv, ok := el.(*ast.KeyValueExpr); ok {
						if k, ok := kv.Key.(*ast.Ident); ok && (k.Name == "Kind" && isAlert(n.Type) || inMonitor && k.Name == "kind") {
							sites = append(sites, kv.Value)
						}
					}
				}
			case *ast.CallExpr:
				if sel, ok := n.Fun.(*ast.SelectorExpr); ok && slices.Contains(raisers, sel.Sel.Name) && len(n.Args) > 1 {
					sites = append(sites, n.Args[1])
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range sites {
		name := ""
		switch e := e.(type) {
		case *ast.Ident:
			name = e.Name
		case *ast.SelectorExpr:
			name = e.Sel.Name
		case *ast.BasicLit:
			unknown = append(unknown, fset.Position(e.Pos()).String())
			continue
		}
		if consts[name] && !strings.HasPrefix(name, "Kind") {
			unknown = append(unknown, fset.Position(e.Pos()).String())
		}
	}
	return kinds, unknown
}

// isAlert reports whether a composite literal's type is store.Alert.
func isAlert(e ast.Expr) bool {
	sel, ok := e.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Alert"
}

func TestEveryAlertKindClassified(t *testing.T) {
	kinds, unknown := kindsInSource(t)
	for _, want := range []string{monitor.KindMasterDown, monitor.KindQuarantineGrants} {
		if kinds[want] == "" {
			t.Fatalf("the source scan did not find %q: the scan is stale", want)
		}
	}
	for _, at := range unknown {
		t.Errorf("%s names an alert kind that is no monitor.Kind constant", at)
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
