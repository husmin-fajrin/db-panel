package agent

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/config"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

const (
	// textP361 is config.ErrNotPaired: the exits are the server's page
	// in the panel and, on the panel host, install.sh.
	textP361 = "agent belum dipasangkan. Buka halaman server ini di panel (Tambah server bila belum ada) dan jalankan perintah pemasangan yang ditampilkan; bila tidak ada perintah, klik Buat token baru, atau Pasang ulang agent bila server ini pernah terpasang. Di host panel: jalankan ulang install.sh."
	// textP314Unpaired is P314 with the cause only (P362).
	textP314Unpaired = "MySQL server ini tidak bisa diperiksa (agent belum dipasangkan), jadi tidak diketahui apakah ia masih mengikuti master lain."
)

// TestErrNotPairedNamesWorkingExit: the text names the panel page and the
// panel host's installer, not "dbpanel agent pair" without its flags.
func TestErrNotPairedNamesWorkingExit(t *testing.T) {
	if got := config.ErrNotPaired.Error(); got != textP361 {
		t.Errorf("ErrNotPaired = %q, want %q", got, textP361)
	}
}

// TestSetRoleUnpairedP314 (C14-M1): on a server with no agent.yaml the
// real host lookup fails with ErrNotPaired; P314 names only that cause,
// with no nested parentheses and no "dbpanel agent pair".
func TestSetRoleUnpairedP314(t *testing.T) {
	dir := roleDir(t, "unassigned")
	code, out, errOut := runSetRole("tidak\n", "set-role", "master", "--dir", dir)
	want := textP314Unpaired + "\n" + setRoleScreen(t, "unassigned", "master", textC5)
	if code != 1 || out != want || pinnedRole(t, dir) != "unassigned" {
		t.Errorf("code %d, stdout %q, stderr %q, role %q; want 1, stdout %q, unassigned", code, out, errOut, pinnedRole(t, dir), want)
	}
	if strings.Contains(out+errOut, "dbpanel agent pair") || strings.Contains(out+errOut, "((") {
		t.Errorf("output names dbpanel agent pair or nests parentheses: %q %q", out, errOut)
	}
}

// TestRunUnpairedNamesWorkingExit: run without agent.yaml and without a
// local token file prints P361 and exits 2.
func TestRunUnpairedNamesWorkingExit(t *testing.T) {
	var stderr bytes.Buffer
	code := mainRun([]string{"--dir", t.TempDir()}, &stderr)
	if code != 2 || stderr.String() != textP361+"\n" {
		t.Errorf("code %d, stderr %q; want 2, %q", code, stderr.String(), textP361+"\n")
	}
}

// TestCLIConfigLoadNotPairedIsCauseOnly: the CLI texts that put a config
// error in parentheses (P314, textNoLayout, P316, P317, P343) get only
// the cause; errors.Is still finds ErrNotPaired.
func TestCLIConfigLoadNotPairedIsCauseOnly(t *testing.T) {
	_, err := cliConfigLoad(t.TempDir())
	if err == nil || err.Error() != "agent belum dipasangkan" || !errors.Is(err, config.ErrNotPaired) {
		t.Errorf("cliConfigLoad: %v; want the cause only, Is ErrNotPaired", err)
	}
	_, err = cliMySQLHost(t.TempDir())
	if err == nil || err.Error() != "agent belum dipasangkan" || !errors.Is(err, config.ErrNotPaired) {
		t.Errorf("cliMySQLHost: %v; want the cause only, Is ErrNotPaired", err)
	}
}

// textP378 is P343's form for an agent that is not paired: no agent runs
// to retry, so it names pairing first (review o2).
const textP378 = "Peran sudah diubah, tetapi tanda kunci promote di MySQL server ini belum diperiksa atau diganti dengan dbp-nobody, karena agent belum dipasangkan. Agent memeriksanya sendiri sesudah dipasangkan dan berjalan, begitu MySQL bisa dihubungi dengan akun adminnya. Untuk memasangkan: buka halaman server ini di panel (Tambah server bila belum ada) dan jalankan perintah pemasangan yang ditampilkan; bila tidak ada perintah, klik Buat token baru, atau Pasang ulang agent bila server ini pernah terpasang. Di host panel: jalankan ulang install.sh. Sampai itu beres, anggap server ini belum aman dipakai sebagai master"

// TestSetRoleUnpairedP343NamesPairing (review o2): leaving quarantined on a
// server whose agent is not paired (no agent.yaml) changes the role, keeps
// the record for the agent, and says P378, not "Agent mencoba lagi sendiri".
func TestSetRoleUnpairedP343NamesPairing(t *testing.T) {
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return nil, mysql.ErrNoMysqld })
	dir := roleDir(t, "quarantined")
	code, _, errOut := runSetRole("", "set-role", "replica", "--ya", "--dir", dir)
	if code != 0 || errOut != textP378+"\n" || strings.Contains(errOut, "mencoba lagi sendiri") {
		t.Errorf("set-role = %d, stderr %q; want 0 and %q", code, errOut, textP378+"\n")
	}
	if got := pinnedRole(t, dir); got != "replica" {
		t.Errorf("role %q, want replica", got)
	}
	p, err := mysql.LoadPins(dir)
	if err != nil {
		t.Fatal(err)
	}
	gen, pending, err := p.LoadMarkerPending()
	if err != nil || !pending {
		t.Errorf("load marker record: pending %v, err %v; want it written", pending, err)
	}
	// The record is set-role's (review W6 rr1-1): the agent's retry then
	// writes over an absent marker on this replica too.
	if !mysql.IsRoleMarkerRecord(gen) {
		t.Errorf("record %q is not a set-role record", gen)
	}
}
