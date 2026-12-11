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
)

// textP363 is the refusal of "agent pair --token-file" next to agent.yaml.
const textP363 = "agent di %s sudah dipasangkan (berkas %s ada); token tidak dikirim ke panel. Untuk memasangkan ulang agent host panel: pindahkan /etc/dbpanel/agent.yaml ke tempat lain, lalu jalankan ulang install.sh di host panel (perintah yang sama dengan bagian Pasang panel di README)."

// TestCLIPairTokenFileRefusesWhenPaired (C13-r4): with agent.yaml in the
// agent's directory the token is not sent: the panel sees no connection,
// the token file stays, and P363 names the install.sh route.
func TestCLIPairTokenFileRefusesWhenPaired(t *testing.T) {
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
	yaml := filepath.Join(dir, "agent.yaml")
	if err := os.WriteFile(yaml, []byte("server_id: 3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := writeTokenFile(t, dir, "FILET-AAAAA-BBBBB\n"+pin+"\n")
	var out, errb bytes.Buffer
	code := Main([]string{"pair", "--panel", ts.URL, "--token-file", path, "--dir", dir}, &out, &errb)
	want := fmt.Sprintf(textP363, dir, yaml) + "\n"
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
