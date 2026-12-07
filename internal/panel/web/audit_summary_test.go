package web_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/panel/web"
)

// TestAuditLabelsComplete (design spec 5.6): what the audit page shows
// is words, not the code's names. Every action the panel's code writes
// to the audit log has a label (the scan of TestAuditActionLabelsComplete);
// every confirmation action, which confirm_issued and its kin record as
// their "action" detail, reads as words; and every detail key the code
// writes has a label in the summary. The detail keys are found by reading
// the code (auditDetailKeysInCode), not from a list kept by hand.
func TestAuditLabelsComplete(t *testing.T) {
	for a := range auditActionsInCode(t) {
		if got := web.AuditActionLabel(a); got == a || got == "" {
			t.Errorf("audit action %q has no label (shows %q)", a, got)
		}
	}
	for _, a := range web.ConfirmActions() {
		got := web.AuditDetailSummary("confirm_issued", `{"action":"`+a+`"}`)
		if got == "" || strings.Contains(got, a) {
			t.Errorf("confirmation action %q has no label: the summary is %q", a, got)
		}
	}
	keys := auditDetailKeysInCode(t)
	for _, want := range []string{"window", "candidate", "local_approval", "databases", "hostname", "drop_data",
		"backup_ack", "telegram_chat_id"} {
		if !keys[want] {
			t.Errorf("the source scan did not find the detail key %q: the scan is stale", want)
		}
	}
	for k := range keys {
		if !web.AuditDetailKeyLabeled(k) {
			t.Errorf("audit detail key %q has no label in the audit summary", k)
		}
	}
}

// TestAuditWindowLabelP35: a token issued through the password window
// says so in words.
func TestAuditWindowLabelP35(t *testing.T) {
	got := web.AuditDetailSummary("confirm_issued", `{"action":"stop_replica","target_kind":"replica","target_id":2,"window":true}`)
	if want := "aksi: Stop replika; lewat jendela kata sandi: ya"; got != want {
		t.Errorf("summary = %q, want %q", got, want)
	}
	// An action issued for one job or one salvage file.
	for detail, want := range map[string]string{
		`{"action":"job_retry:0123456789abcdef"}`:       "aksi: Ulangi pekerjaan 01234567…",
		`{"action":"salvage_delete:sisa-20261101.sql"}`: "aksi: Hapus berkas data tertinggal sisa-20261101.sql",
	} {
		if got := web.AuditDetailSummary("confirm_issued", detail); got != want {
			t.Errorf("summary of %s = %q, want %q", detail, got, want)
		}
	}
}

// auditSource is the panel's non-test Go code, parsed: each package
// directory's functions by name and its string constants.
type auditSource struct {
	funcs  map[string]map[string]*ast.FuncDecl // dir base -> name -> declaration
	consts map[string]map[string]string        // dir base -> name -> value
}

func parseAuditSource(t *testing.T) *auditSource {
	t.Helper()
	src := &auditSource{funcs: map[string]map[string]*ast.FuncDecl{}, consts: map[string]map[string]string{}}
	fset := token.NewFileSet()
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		pkg := filepath.Base(filepath.Dir(path))
		if src.funcs[pkg] == nil {
			src.funcs[pkg], src.consts[pkg] = map[string]*ast.FuncDecl{}, map[string]string{}
		}
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				// Methods by their name alone: the panel has no two
				// audit helpers of one name in a package.
				src.funcs[pkg][d.Name.Name] = d
			case *ast.GenDecl:
				if d.Tok != token.CONST {
					continue
				}
				for _, spec := range d.Specs {
					vs := spec.(*ast.ValueSpec)
					for i, name := range vs.Names {
						if i < len(vs.Values) {
							if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
								if s, err := strconv.Unquote(lit.Value); err == nil {
									src.consts[pkg][name.Name] = s
								}
							}
						}
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return src
}

// calledName is the name of the function a call calls: f(...) or x.f(...).
func calledName(c *ast.CallExpr) string {
	switch fn := c.Fun.(type) {
	case *ast.Ident:
		return fn.Name
	case *ast.SelectorExpr:
		return fn.Sel.Name
	}
	return ""
}

// isDetailMap reports whether a parameter's type is map[string]any.
func isDetailMap(e ast.Expr) bool {
	m, ok := e.(*ast.MapType)
	if !ok {
		return false
	}
	k, ok1 := m.Key.(*ast.Ident)
	v, ok2 := m.Value.(*ast.Ident)
	return ok1 && ok2 && k.Name == "string" && (v.Name == "any")
}

// mapParams are fn's map[string]any parameters by position.
func mapParams(fn *ast.FuncDecl) map[int]string {
	out := map[int]string{}
	i := 0
	for _, f := range fn.Type.Params.List {
		n := max(1, len(f.Names))
		for j := range n {
			if isDetailMap(f.Type) && j < len(f.Names) {
				out[i] = f.Names[j].Name
			}
			i++
		}
	}
	return out
}

// auditDetailKeysInCode reads the panel's code for the detail keys it
// writes to the audit log. The sinks are audit (detail is its 5th
// argument) and auditAs (6th), and every function that builds an
// AuditEntry from a map[string]any parameter (agentapi's auditPair); a
// function that passes one of its map[string]any parameters on to a sink
// is a sink too (jobActionDetail, changeReplicaDatabases, ...). Each
// detail given to a sink is followed back: a map literal's keys, the keys
// assigned into its variable (detail["window"] = true), the keys a
// function it is passed to assigns (localApprovalDetail), and the maps a
// function it comes from returns (retryAuditDetail). A key that is not a
// string literal or a string constant, or a detail the reading cannot
// follow, fails the test, so nothing is skipped quietly.
func auditDetailKeysInCode(t *testing.T) map[string]bool {
	t.Helper()
	src := parseAuditSource(t)
	type sink struct{ pkg, name string }
	sinks := map[sink]int{{"web", "audit"}: 4, {"web", "auditAs"}: 5}
	for pkg, funcs := range src.funcs {
		for name, fn := range funcs {
			if fn.Body == nil {
				continue
			}
			builds := false
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if cl, ok := n.(*ast.CompositeLit); ok {
					if sel, ok := cl.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "AuditEntry" {
						builds = true
					}
				}
				return true
			})
			if params := mapParams(fn); builds && len(params) == 1 {
				for i := range params {
					sinks[sink{pkg, name}] = i
				}
			}
		}
	}
	// Functions passing a map parameter on to a sink, to a fixed point.
	for changed := true; changed; {
		changed = false
		for pkg, funcs := range src.funcs {
			for name, fn := range funcs {
				if _, ok := sinks[sink{pkg, name}]; ok || fn.Body == nil {
					continue
				}
				params := mapParams(fn)
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					c, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					i, ok := sinks[sink{pkg, calledName(c)}]
					if !ok || i >= len(c.Args) {
						return true
					}
					if id, ok := c.Args[i].(*ast.Ident); ok {
						for p, pname := range params {
							if pname == id.Name {
								sinks[sink{pkg, name}] = p
								changed = true
							}
						}
					}
					return true
				})
			}
		}
	}

	keys := map[string]bool{}
	type visit struct{ pkg, fn, v string }
	seen := map[visit]bool{}
	var ofExpr func(pkg string, fn *ast.FuncDecl, e ast.Expr)
	var ofVar func(pkg string, fn *ast.FuncDecl, v string)
	key := func(pkg, where string, e ast.Expr) {
		switch k := e.(type) {
		case *ast.BasicLit:
			if s, err := strconv.Unquote(k.Value); err == nil && k.Kind == token.STRING {
				keys[s] = true
				return
			}
		case *ast.Ident:
			if s, ok := src.consts[pkg][k.Name]; ok {
				keys[s] = true
				return
			}
		case *ast.SelectorExpr:
			if x, ok := k.X.(*ast.Ident); ok {
				if s, ok := src.consts[x.Name][k.Sel.Name]; ok {
					keys[s] = true
					return
				}
			}
		}
		t.Errorf("%s.%s: an audit detail key the scan cannot read: %T", pkg, where, e)
	}
	ofExpr = func(pkg string, fn *ast.FuncDecl, e ast.Expr) {
		switch x := e.(type) {
		case *ast.ParenExpr:
			ofExpr(pkg, fn, x.X)
		case *ast.CompositeLit:
			for _, el := range x.Elts {
				if kv, ok := el.(*ast.KeyValueExpr); ok {
					key(pkg, fn.Name.Name, kv.Key)
				}
			}
		case *ast.Ident:
			if x.Name != "nil" {
				ofVar(pkg, fn, x.Name)
			}
		case *ast.CallExpr:
			name := calledName(x)
			if name == "make" {
				return
			}
			g, ok := src.funcs[pkg][name]
			if !ok || g.Body == nil {
				t.Errorf("%s.%s: an audit detail from %s, which the scan cannot follow", pkg, fn.Name.Name, name)
				return
			}
			ast.Inspect(g.Body, func(n ast.Node) bool {
				if _, ok := n.(*ast.FuncLit); ok {
					return false
				}
				if r, ok := n.(*ast.ReturnStmt); ok && len(r.Results) == 1 {
					ofExpr(pkg, g, r.Results[0])
				}
				return true
			})
		default:
			t.Errorf("%s.%s: an audit detail the scan cannot follow: %T", pkg, fn.Name.Name, e)
		}
	}
	ofVar = func(pkg string, fn *ast.FuncDecl, v string) {
		if seen[visit{pkg, fn.Name.Name, v}] {
			return
		}
		seen[visit{pkg, fn.Name.Name, v}] = true
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch s := n.(type) {
			case *ast.AssignStmt:
				for i, l := range s.Lhs {
					switch lx := l.(type) {
					case *ast.Ident:
						if lx.Name == v && len(s.Rhs) == len(s.Lhs) {
							if id, ok := s.Rhs[i].(*ast.Ident); !ok || id.Name != v {
								ofExpr(pkg, fn, s.Rhs[i])
							}
						}
					case *ast.IndexExpr:
						if id, ok := lx.X.(*ast.Ident); ok && id.Name == v {
							key(pkg, fn.Name.Name, lx.Index)
						}
					}
				}
			case *ast.ValueSpec:
				for i, name := range s.Names {
					if name.Name == v && i < len(s.Values) {
						ofExpr(pkg, fn, s.Values[i])
					}
				}
			case *ast.CallExpr:
				g, ok := src.funcs[pkg][calledName(s)]
				if !ok || g.Body == nil {
					return true
				}
				for p, pname := range mapParams(g) {
					if p < len(s.Args) {
						if id, ok := s.Args[p].(*ast.Ident); ok && id.Name == v {
							ofVar(pkg, g, pname)
						}
					}
				}
			}
			return true
		})
	}
	for pkg, funcs := range src.funcs {
		for _, fn := range funcs {
			if fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				c, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if i, ok := sinks[sink{pkg, calledName(c)}]; ok && i < len(c.Args) {
					ofExpr(pkg, fn, c.Args[i])
				}
				return true
			})
		}
	}
	return keys
}
