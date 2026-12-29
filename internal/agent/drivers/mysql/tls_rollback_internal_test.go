package mysql

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestRollbackProblemKeepsSettingsWarning (T7 R3): a rollback that could not
// put the certificate back still says (P897) that the saved settings are not
// seen to be as they were.
func TestRollbackProblemKeepsSettingsWarning(t *testing.T) {
	db, err := sql.Open("mysql", "u:p@tcp(127.0.0.1:1)/")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	before := tlsSettings{heldErr: errors.New("performance_schema mati")}
	err = rollbackTLS(context.Background(), db, Layout{}, &rotation{d: &tlsFiles{root: root}}, before, tlsVars{}, true,
		errors.New("sebab"))
	var moved certMovedError
	if err == nil || !errors.As(err, &moved) || !strings.Contains(err.Error(), proto.PhraseOldCertNotBack) ||
		!strings.HasPrefix(err.Error(), "pengaturan sertifikat yang disimpan MySQL belum terbukti kembali seperti semula "+
			"(performance_schema mati)") {
		t.Errorf("rollback = %v", err)
	}
}

// TestP897Quoted (T7 R5): the operator can look P897 up.
func TestP897Quoted(t *testing.T) {
	head, tail, _ := strings.Cut(textTLSSettingsNotRestored, "%s")
	for _, file := range []string{"../../../../README.md", "../../../../web/templates/panduan.html"} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		text := strings.Join(strings.Fields(string(b)), " ")
		for _, part := range []string{head, tail} {
			if !strings.Contains(text, strings.Join(strings.Fields(part), " ")) {
				t.Errorf("%s does not quote %q", file, part)
			}
		}
	}
}
