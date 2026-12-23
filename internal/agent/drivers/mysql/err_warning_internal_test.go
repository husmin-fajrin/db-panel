package mysql

import (
	"errors"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
)

// TestErrWithWarningOneFullStop: the warning follows a failure that ends
// its own sentence without a second full stop, and the error keeps its kind
// and its chain.
func TestErrWithWarningOneFullStop(t *testing.T) {
	for _, c := range []struct{ msg, want string }{
		{"gagal", "gagal. dikunci"},
		{"gagal.", "gagal. dikunci"},
	} {
		plain := errors.New(c.msg)
		got := errWithWarning(plain, "dikunci")
		if got.Error() != c.want || !errors.Is(got, plain) {
			t.Errorf("errWithWarning(%q) = %q, want %q wrapping it", c.msg, got, c.want)
		}
		got = errWithWarning(&commands.ParamError{Msg: c.msg}, "dikunci")
		if _, ok := errors.AsType[*commands.ParamError](got); !ok || got.Error() != c.want {
			t.Errorf("errWithWarning(ParamError %q) = %q (%T), want ParamError %q", c.msg, got, got, c.want)
		}
	}
}
