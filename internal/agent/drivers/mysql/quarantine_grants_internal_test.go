package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"

	drv "github.com/go-sql-driver/mysql"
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

// TestRemedyTextsFixTheAccountOnly: no text added to a failed quarantine
// tells anyone to lock the server, set its role or set its source.
func TestRemedyTextsFixTheAccountOnly(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "quarantine_grants.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	ast.Inspect(f, func(n ast.Node) bool {
		v, ok := n.(*ast.ValueSpec)
		if !ok || len(v.Names) != 1 || len(v.Values) != 1 {
			return true
		}
		name := v.Names[0].Name
		if !strings.HasPrefix(name, "textRemedy") && !strings.HasPrefix(name, "textRefused") {
			return true
		}
		seen++
		var text strings.Builder
		ast.Inspect(v.Values[0], func(n ast.Node) bool {
			if l, ok := n.(*ast.BasicLit); ok {
				s, err := strconv.Unquote(l.Value)
				if err != nil {
					t.Fatal(err)
				}
				text.WriteString(s)
			}
			return true
		})
		for _, word := range []string{"super_read_only", "set-role", "set-source", "read_only"} {
			if strings.Contains(text.String(), word) {
				t.Errorf("%s says %q: %q", name, word, text.String())
			}
		}
		return true
	})
	if seen < 8 {
		t.Errorf("only %d remedy texts found", seen)
	}
}

// openFails is a Host whose stored login fails with err.
type openFails struct {
	Host
	err error
}

func (h openFails) Open(context.Context) (*sql.DB, error) { return nil, &LoginError{Err: h.err} }

// TestOnlyAccountErrorNumbersGetARemedy: by MySQL error number, never "any
// error": a refused login and a missing privilege, not a busy server, a
// locked-out host or a lost connection.
func TestOnlyAccountErrorNumbersGetARemedy(t *testing.T) {
	marked := func(err error) bool { var a *accountFailure; return errors.As(err, &a) }
	for number, want := range map[uint16]bool{1045: true, 1698: true, 1040: false, 1129: false, 1205: false, 3118: false} {
		_, err := openForQuarantine(context.Background(), openFails{err: &drv.MySQLError{Number: number, Message: "x"}})
		if err == nil || marked(err) != want {
			t.Errorf("login error %d: %v, marked %v", number, err, marked(err))
		}
	}
	if _, err := openForQuarantine(context.Background(), openFails{err: context.DeadlineExceeded}); err == nil || marked(err) {
		t.Errorf("login timeout: %v", err)
	}
	for number, want := range map[uint16]bool{1227: true, 1142: true, 1044: true, 1040: false, 1290: false, 1205: false} {
		err := accountError(fmt.Errorf("karantina: %w", &drv.MySQLError{Number: number, Message: "x"}))
		if marked(err) != want {
			t.Errorf("statement error %d: marked %v", number, !want)
		}
	}
	if marked(accountError(context.DeadlineExceeded)) {
		t.Error("a timeout marked")
	}
}
