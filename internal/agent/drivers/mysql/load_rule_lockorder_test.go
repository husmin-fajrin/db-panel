package mysql_test

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The lock order (R235): muatBukaMu, promoteMu, the lift lock, Pins.mu.
// muatBukaMu is never taken while promoteMu is held.

// TestLockOrderMuatBukaThenPromote: the paths that take both do so in the
// order, so that many of them at once under -race neither deadlock nor
// race; the detector (a deadline) shows what the reverse use does.
func TestLockOrderMuatBukaThenPromote(t *testing.T) {
	t.Run("the order, many at once", func(t *testing.T) {
		f := newLdFake(true, true, "ON", "ON")
		r := newLdRig(t, "master", f)
		var wg sync.WaitGroup
		done := make(chan struct{})
		// A promote path: promoteMu alone, as promote and repoint do.
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 50 {
					unlock := r.d.LockPromote()
					time.Sleep(100 * time.Microsecond)
					unlock()
				}
			}()
		}
		// The openers: muatBukaMu, then promoteMu under it (a master's
		// open goes through promoteMu, configure's lift too).
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 50 {
					ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					unlock, err := r.d.LockLoadOpen(ctx)
					if err != nil {
						t.Errorf("lockLoadOpen: %v", err)
						cancel()
						return
					}
					un2 := r.d.LockPromote()
					un2()
					unlock()
					cancel()
				}
			}()
		}
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(60 * time.Second):
			t.Fatal("deadlock: paths in the order did not finish")
		}
		// And the real master open, which takes promoteMu under muatBukaMu.
		_ = r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false})
	})
	t.Run("the reverse use is caught by the detector", func(t *testing.T) {
		f := newLdFake(true, true, "ON", "ON")
		r := newLdRig(t, "unassigned", f)
		bHas := make(chan struct{})
		release := make(chan struct{})
		bDone := make(chan struct{})
		// B: the right order; it holds muatBukaMu and waits for promoteMu.
		unlockA := r.d.LockPromote() // A holds promoteMu first
		go func() {
			defer close(bDone)
			unlock, err := r.d.LockLoadOpen(context.Background())
			if err != nil {
				return
			}
			close(bHas)
			un2 := r.d.LockPromote() // blocks while A holds it
			un2()
			unlock()
		}()
		<-bHas
		// A: the reverse use, muatBukaMu while promoteMu is held. The
		// deadline of its context is the detector.
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		_, err := r.d.LockLoadOpen(ctx)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the reverse use was not caught: %v", err)
		}
		close(release)
		unlockA()
		<-bDone
	})
}

// TestNoPathReachesLockLoadOpenUnderPromoteMu: no function of the agent
// that touches promoteMu (other than the command handlers' own closures,
// which take muatBukaMu first) reaches lockLoadOpen, lockBeforeLoad or lockBeforeRelease, by
// name through any chain of calls: repoint, the promote paths, the guard.
func TestNoPathReachesLockLoadOpenUnderPromoteMu(t *testing.T) {
	fset := token.NewFileSet()
	files, _ := filepath.Glob("*.go")
	calls := map[string]map[string]bool{}
	var roots []string
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range af.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			name := fd.Name.Name
			if calls[name] == nil {
				calls[name] = map[string]bool{}
			}
			touches := false
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.SelectorExpr:
					if x.Sel.Name == "promoteMu" {
						touches = true
					}
					calls[name][x.Sel.Name] = true
				case *ast.Ident:
					calls[name][x.Name] = true
				}
				return true
			})
			// registerXxx hold the handlers: they take muatBukaMu first.
			if touches && !strings.HasPrefix(name, "register") {
				roots = append(roots, name)
			}
		}
	}
	if len(roots) == 0 {
		t.Fatal("no function touches promoteMu: the scan is broken")
	}
	for _, root := range roots {
		seen := map[string]bool{}
		var walk func(fn string, path []string)
		walk = func(fn string, path []string) {
			if seen[fn] {
				return
			}
			seen[fn] = true
			for callee := range calls[fn] {
				if callee == "lockLoadOpen" || callee == "lockBeforeLoad" || callee == "lockBeforeRelease" {
					t.Errorf("%s reaches %s: %s", root, callee, strings.Join(append(path, fn), " -> "))
				}
				if _, ok := calls[callee]; ok {
					walk(callee, append(path, fn))
				}
			}
		}
		walk(root, nil)
	}
	t.Logf("%d functions touch promoteMu outside the handlers", len(roots))
}
