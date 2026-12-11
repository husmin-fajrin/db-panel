package agent

import (
	"bytes"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/config"
)

// The refusals of "agent pair --token-file" next to agent.yaml: P372 in
// install.sh's directory (config.DefaultDir), P373 in any other.
const (
	textP372 = "agent di %s sudah dipasangkan (berkas %s ada); token tidak dikirim ke panel. Untuk memasangkan ulang agent host panel: pindahkan %s ke tempat lain, lalu jalankan ulang install.sh di host panel (perintah yang sama dengan bagian Pasang panel di README)."
	textP373 = "agent di %s sudah dipasangkan (berkas %s ada); token tidak dikirim ke panel. install.sh hanya memasangkan agent di %s. Untuk memasangkan ulang agent di %s dengan token ini: pindahkan %s ke tempat lain, lalu jalankan lagi perintah ini."
)

// TestCLIPairTokenFileRefusesWhenPaired (C13-r4, review m1): with
// agent.yaml in the agent's directory the token is not sent: the panel sees
// no connection, the token file stays, and the refusal names the real
// agent.yaml: in install.sh's directory with install.sh's route (P372), in
// another with the route that works there (P373).
func TestCLIPairTokenFileRefusesWhenPaired(t *testing.T) {
	for _, inDefault := range []bool{true, false} {
		t.Run(map[bool]string{true: "install.sh's directory", false: "another directory"}[inDefault], func(t *testing.T) {
			tokenFileRefusesWhenPaired(t, inDefault)
		})
	}
}

func tokenFileRefusesWhenPaired(t *testing.T, inDefault bool) {
	var conns atomic.Int32
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	ts.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	ts.StartTLS()
	t.Cleanup(ts.Close)
	pin := pinOf(t, ts)
	dir := t.TempDir()
	old := config.DefaultDir
	t.Cleanup(func() { config.DefaultDir = old })
	if inDefault {
		config.DefaultDir = dir
	} else {
		config.DefaultDir = t.TempDir()
	}
	yaml := filepath.Join(dir, "agent.yaml")
	if err := os.WriteFile(yaml, []byte("server_id: 3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := writeTokenFile(t, dir, "FILET-AAAAA-BBBBB\n"+pin+"\n")
	var out, errb bytes.Buffer
	code := Main([]string{"pair", "--panel", ts.URL, "--token-file", path, "--dir", dir}, &out, &errb)
	want := fmt.Sprintf(textP372, dir, yaml, yaml) + "\n"
	if !inDefault {
		want = fmt.Sprintf(textP373, dir, yaml, config.DefaultDir, dir, yaml) + "\n"
	}
	if code != 1 || errb.String() != want || out.Len() != 0 {
		t.Errorf("code %d, stdout %q, stderr %q; want 1, stderr %q", code, out.String(), errb.String(), want)
	}
	if n := conns.Load(); n != 0 {
		t.Errorf("panel saw %d connections; want none", n)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("token file gone: %v", err)
	}
}
