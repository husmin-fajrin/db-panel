package agent

import (
	"strings"
	"testing"
)

// TestUsageUnlockMasterSaysBothRoles (review M5): the usage line of
// unlock-master names what it does on a master and on any other server
// (it only removes an old promote lock there, after asking).
func TestUsageUnlockMasterSaysBothRoles(t *testing.T) {
	flat := strings.Join(strings.Fields(usage), " ")
	for _, want := range []string{
		"pada master: buka kunci master dan hapus kunci promosi",
		"pada server lain: hanya hapus kunci promosi lama, sesudah bertanya",
	} {
		if !strings.Contains(flat, want) {
			t.Errorf("usage lacks %q", want)
		}
	}
}
