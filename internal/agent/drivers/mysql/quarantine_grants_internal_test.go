package mysql

import (
	"strings"
	"testing"
)

// TestMissingGrantsReadsRevokeRows (R-138): a partial revoke takes the
// privilege away: it counts as missing, also under ALL PRIVILEGES.
func TestMissingGrantsReadsRevokeRows(t *testing.T) {
	req := grantSet{static: []string{"SELECT", "RELOAD", "SHOW DATABASES"}}
	for name, rows := range map[string][]string{
		"listed": {"GRANT SELECT, RELOAD, SHOW DATABASES ON *.* TO `u`@`h` WITH GRANT OPTION",
			"REVOKE SELECT, SHOW DATABASES ON `lama`.* FROM `u`@`h`"},
		"all": {"GRANT ALL PRIVILEGES ON *.* TO `u`@`h` WITH GRANT OPTION",
			"REVOKE SELECT, SHOW DATABASES ON `a ON b`.* FROM `u v`@`h`"},
	} {
		if got := missingGrants(rows, "u@h", req); len(got) != 0 {
			t.Errorf("%s: missingGrants = %q, want revokes not counted", name, got)
		}
		got := missingGrantsRevoked(rows, "u@h", req)
		if len(got) != 1 || !strings.HasPrefix(got[0], "GRANT SELECT, SHOW DATABASES ON *.* TO ") {
			t.Errorf("%s: missingGrants = %q, want SELECT and SHOW DATABASES missing", name, got)
		}
	}
}
