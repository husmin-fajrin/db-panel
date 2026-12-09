package mysql_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// TestEverySignHeldTextIsIndonesian: every sign constant names its own
// operator text (a text-id constant), never the English fallback, with
// and without a known holder.
func TestEverySignHeldTextIsIndonesian(t *testing.T) {
	texts := map[string]string{
		mysql.SignPromoteOpen:   mysql.TextSignOpenHeld,
		mysql.SignPromoteUnlock: mysql.TextSignUnlockHeld,
	}
	for _, sign := range []string{mysql.SignPromoteOpen, mysql.SignPromoteUnlock} {
		format, ok := texts[sign]
		if !ok {
			t.Fatalf("sign %s has no text", sign)
		}
		for holder, word := range map[uint64]string{42: "42", 0: "tidak diketahui"} {
			got := mysql.SignHeldError{Sign: sign, Holder: holder}.Error()
			if want := fmt.Sprintf(format, word); got != want {
				t.Errorf("sign %s holder %d: %q, want %q", sign, holder, got, want)
			}
			if strings.Contains(got, "is held by connection") {
				t.Errorf("sign %s shows the English fallback: %q", sign, got)
			}
		}
	}
}
