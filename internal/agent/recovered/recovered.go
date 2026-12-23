// Package recovered runs a piece of the agent's background work so that a
// panic in it ends that piece only.
package recovered

import (
	"fmt"
	"log/slog"
	"runtime"
	"runtime/debug"
)

// maxStack bounds the stack in one log line.
const maxStack = 4096

// Run calls fn and reports whether it panicked. A panic is passed to report
// as slog arguments: its type, its text only when it is the runtime's own (a
// wrong index, a wrong type; another panic's text may hold anything, a
// password too), and the stack, which names functions and lines and holds no
// text of the program's data.
func Run(report func(args ...any), fn func()) (panicked bool) {
	defer func() {
		p := recover()
		if p == nil {
			return
		}
		panicked = true
		what := fmt.Sprintf("%T", p)
		if e, ok := p.(runtime.Error); ok {
			what = e.Error()
		}
		stack := debug.Stack()
		if len(stack) > maxStack {
			stack = stack[:maxStack]
		}
		report(slog.String("panic", what), slog.String("stack", string(stack)))
	}()
	fn()
	return false
}
