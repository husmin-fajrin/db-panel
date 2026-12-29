package mysql_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/panel/redact"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestPromoteUnsyncedPinSaysUlangi: the master pin written but not synced
// fails the finished promote with P769, which names the consequence and the
// way out, and that way, Ulangi, finishes it.
func TestPromoteUnsyncedPinSaysUlangi(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	failed := false
	t.Cleanup(mysql.SetSyncDirErr(func(string) error {
		if b, err := os.ReadFile(filepath.Join(r.dir, mysql.RoleFile)); err == nil && strings.TrimSpace(string(b)) == "master" && !failed {
			failed = true
			return errors.New("sync gagal (test)")
		}
		return nil
	}))
	p := r.params(proto.PromotePlanned)
	p.NotBefore = time.Now().Add(-time.Hour)
	d := r.run(p)
	const want = "server ini sudah master dan bisa ditulis, tetapi penulisan pin baru atau penghapusan kunci atau pin lama " +
		"belum tentu tersimpan ke disk. Periksa disk server ini. Bila listrik padam, kunci atau pin lama bisa muncul lagi " +
		"dan server ini bisa menjadi baca-saja. Bila tombol \"Ulangi dari tahap ini\" ada, tekan untuk menyelesaikan promote. " +
		"Bila kunci atau pin lama muncul lagi, ikuti petunjuk di halaman server ini di panel. Sebab: "
	// It names no command (ruled): the server's page gives one only when the
	// panel knows it is safe.
	if strings.Contains(d.Error, "dbpanel agent") {
		t.Errorf("P769 names a command: %q", d.Error)
	}
	if d.OK || !strings.HasPrefix(d.Error, want) || !strings.Contains(d.Error, "sync gagal (test)") {
		t.Errorf("promote = ok %v, %q\nwant %s<sebab>", d.OK, d.Error, want)
	}
	// The panel shows the whole of it: nothing in it is censored.
	if got := redact.Quotes(d.Error); got != d.Error {
		t.Errorf("censored: %q", got)
	}
	res := promoteResult(t, r.run(p))
	if !res.Resumed {
		t.Errorf("Ulangi = %+v; want resumed", res)
	}
	r.wantPromoted(res, proto.PromotePlanned)
}
