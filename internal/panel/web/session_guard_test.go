package web_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestEveryPasswordProofRenewsTheSession: whoever checks the panel password
// must give the session a new token. A function that calls a password check
// must also call a.Sessions.Rotate or a.loginSucceeded (which starts a new
// session); a new way of checking has to be added here on purpose.
func TestEveryPasswordProofRenewsTheSession(t *testing.T) {
	// checks verify the panel password; wrappers only pass the result on,
	// and their callers are covered through checks.
	checks := []string{"CheckPassword", "checkLogin", "CompareHashAndPassword"}
	wrappers := []string{"internal/panel/auth/password.go:CheckPassword", "internal/panel/web/handlers_auth.go:checkLogin"}
	renews := []string{"Rotate", "loginSucceeded"}

	root := filepath.Join("..", "..", "..")
	fset := token.NewFileSet()
	calls := map[string][]string{} // file:func -> names it calls
	for _, top := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, top), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			f, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			// The orchestrator's CheckPassword is the MySQL password of a
			// copy check, not the panel's.
			panelCode := strings.HasPrefix(rel, "internal/panel/") && !strings.HasPrefix(rel, "internal/panel/orchestrator/")
			for _, decl := range f.Decls {
				name := rel + ":"
				if fn, ok := decl.(*ast.FuncDecl); ok {
					name += fn.Name.Name
				}
				called := map[ast.Expr]bool{}
				ast.Inspect(decl, func(n ast.Node) bool {
					switch n := n.(type) {
					case *ast.CallExpr:
						called[n.Fun] = true
						switch fun := n.Fun.(type) {
						case *ast.SelectorExpr:
							calls[name] = append(calls[name], fun.Sel.Name)
						case *ast.Ident:
							calls[name] = append(calls[name], fun.Name)
						}
					case *ast.SelectorExpr:
						// A check passed around as a value would escape the
						// rule above; the router's default is the only one.
						if panelCode && !called[n] && slices.Contains(checks, n.Sel.Name) &&
							name != "internal/panel/web/router.go:NewRouter" && name != "internal/panel/web/router.go:newRouter" {
							t.Errorf("%s takes %s as a value", name, n.Sel.Name)
						}
					}
					return true
				})
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	var checked []string
	for name, names := range calls {
		has := func(set []string) bool {
			return slices.ContainsFunc(names, func(n string) bool { return slices.Contains(set, n) })
		}
		if !has(checks) || slices.Contains(wrappers, name) {
			continue
		}
		// The agent compares MySQL passwords, not the panel's.
		if !strings.HasPrefix(name, "internal/panel/") && !strings.HasPrefix(name, "cmd/") {
			continue
		}
		checked = append(checked, name)
		if !has(renews) {
			t.Errorf("%s checks the panel password without renewing the session (%v)", name, renews)
		}
	}
	slices.Sort(checked)
	want := []string{"internal/panel/web/handlers_auth.go:deviceLogin", "internal/panel/web/handlers_auth.go:login",
		"internal/panel/web/handlers_confirm.go:issueConfirm"}
	for _, w := range want {
		if !slices.Contains(checked, w) {
			t.Errorf("%s not found: the scan no longer sees the password checks (found %v)", w, checked)
		}
	}
	login := calls["internal/panel/web/handlers_auth.go:loginSucceeded"]
	for _, n := range []string{"Create", "Delete", "SetSessionCookie"} {
		if !slices.Contains(login, n) {
			t.Errorf("loginSucceeded does not call %s", n)
		}
	}
	if !slices.Contains(calls["internal/panel/web/handlers_confirm.go:issueConfirm"], "SetSessionCookie") {
		t.Error("issueConfirm does not set the renewed cookie")
	}
}
