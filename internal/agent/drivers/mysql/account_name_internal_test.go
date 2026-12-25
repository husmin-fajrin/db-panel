package mysql

import (
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/panel/redact"
)

// The names the client-certificate refusal lists hold no quote, comma or
// space, so the panel's censor shows the whole sentence.
func TestRefusedAccountName(t *testing.T) {
	for _, c := range []struct{ user, host, want string }{
		{"aplikasi", "%", "aplikasi@%"},
		{"app_1.x-y$", "10.0.0.%", "app_1.x-y$@10.0.0.%"},
		{"o'brien", "%", `o\x27brien@%`},
		{`a"b, c`, "%", `a\x22b\x2c\x20c@%`},
		{"x\ny\u202ez", `h\'`, `x\x0ay\u202ez@h\x5c\x27`},
		{"budi é", "%", `budi\x20é@%`},
	} {
		got := refusedAccountName(c.user, c.host)
		if got != c.want {
			t.Errorf("refusedAccountName(%q, %q) = %s, want %s", c.user, c.host, got, c.want)
		}
		line := "akun " + got + ", lain@% memakai sertifikat klien. Panel wajib memasang sertifikat MySQL"
		if after := redact.Quotes(line); after != line || strings.ContainsAny(got, `'" ,`) {
			t.Errorf("censored: %s", after)
		}
	}
}
