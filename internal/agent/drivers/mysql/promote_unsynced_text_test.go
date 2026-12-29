package mysql

import (
	"strings"
	"testing"
)

// TestPromotedUnsyncedText (E12): P769 is reachable in every build and its
// flow test runs only with legacy62test. It names no command (ruled): the
// server's page gives one only when the panel knows it is safe.
func TestPromotedUnsyncedText(t *testing.T) {
	const want = "server ini sudah master dan bisa ditulis, tetapi penulisan pin baru atau penghapusan kunci atau pin lama " +
		"belum tentu tersimpan ke disk. Periksa disk server ini. Bila listrik padam, kunci atau pin lama bisa muncul lagi " +
		"dan server ini bisa menjadi baca-saja. Bila tombol \"Ulangi dari tahap ini\" ada, tekan untuk menyelesaikan promote. " +
		"Bila kunci atau pin lama muncul lagi, ikuti petunjuk di halaman server ini di panel. Sebab: %w"
	if textPromotedUnsynced != want {
		t.Errorf("P769 = %q", textPromotedUnsynced)
	}
	for _, command := range []string{"sudo ", "dbpanel agent", "unlock-master", "set-role"} {
		if strings.Contains(textPromotedUnsynced, command) {
			t.Errorf("P769 names a command: %q", command)
		}
	}
}
