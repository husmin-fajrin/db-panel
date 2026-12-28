package agent

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// closedPort is a 127.0.0.1 port nothing listens on.
func closedPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := l.Addr().(*net.TCPAddr).Port
	l.Close()
	return p
}

func listeningPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l.Addr().(*net.TCPAddr).Port
}

// forgetPortsFiles points forget-replica-port at its own files, holding
// hosts and ports (and the full mark when full).
func forgetPortsFiles(t *testing.T, hosts []string, ports []int, full bool) (portsPath string, run func(args ...string) (int, string, string)) {
	t.Helper()
	dir := t.TempDir()
	seen, portsPath := filepath.Join(dir, "replicas-seen"), filepath.Join(dir, "replica-ports-seen")
	now := time.Now().UTC().Format(time.RFC3339)
	var h, p []string
	for _, x := range hosts {
		h = append(h, x+" "+now)
	}
	for _, x := range ports {
		p = append(p, fmt.Sprintf("%d %s", x, now))
	}
	if full {
		p = append(p, "penuh "+now)
	}
	for path, lines := range map[string][]string{seen: h, portsPath: p} {
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	oldSeen, oldPorts := cliSeenPath, cliSeenPortsPath
	cliSeenPath, cliSeenPortsPath = seen, portsPath
	t.Cleanup(func() { cliSeenPath, cliSeenPortsPath = oldSeen, oldPorts })
	return portsPath, func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := Main(append(args, "--dir", dir), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
}

// TestForgetAllKeepsPortsInUse (R-119): "semua" drops only a port no host of
// the replicas-seen file listens on; a port that answers stays, with the
// by-number command as its exit, and the full mark goes.
func TestForgetAllKeepsPortsInUse(t *testing.T) {
	used, unused := listeningPort(t), closedPort(t)
	ports, run := forgetPortsFiles(t, []string{"127.0.0.1"}, []int{used, unused}, true)
	code, out, errOut := run("forget-replica-port", "semua")
	if code != 0 {
		t.Fatalf("semua = %d, %q, %q", code, out, errOut)
	}
	b, err := os.ReadFile(ports)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(b), fmt.Sprintf("%d ", used)) || strings.Contains(string(b), fmt.Sprint(unused)) || strings.Contains(string(b), "penuh") {
		t.Errorf("replica-ports-seen after semua = %q; want only %d, no full mark", b, used)
	}
	for _, want := range []string{
		fmt.Sprintf("port %d: dipertahankan; ada yang menjawab di 127.0.0.1:%d", used, used),
		fmt.Sprintf("port %d: dihapus", unused),
		fmt.Sprintf("sudo dbpanel agent forget-replica-port %d", used),
		"tanda daftar port penuh dihapus",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("semua lacks %q:\n%s", want, out)
		}
	}
}

// TestForgetAllKeepsWhenNothingCanBeProved (R-119): with no host to ask, a
// host name that does not resolve, or a replicas-seen file that cannot be
// read, every port stays.
func TestForgetAllKeepsWhenNothingCanBeProved(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		hosts      []string
		break_     bool
	}{
		{name: "no host", want: "tidak ada host di daftar replika"},
		{name: "unresolvable", hosts: []string{"tidak-ada.invalid"}, want: "tidak-ada.invalid tidak bisa diterjemahkan"},
		{name: "unreadable", hosts: []string{"127.0.0.1"}, break_: true, want: "tidak terbaca"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			port := closedPort(t)
			ports, run := forgetPortsFiles(t, tc.hosts, []int{port}, false)
			if tc.break_ {
				os.Remove(cliSeenPath)
				if err := os.Mkdir(cliSeenPath, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			code, out, errOut := run("forget-replica-port", "semua")
			if code != 0 || !strings.Contains(out, fmt.Sprintf("port %d: dipertahankan", port)) || !strings.Contains(out, tc.want) ||
				!strings.Contains(out, fmt.Sprintf("sudo dbpanel agent forget-replica-port %d", port)) {
				t.Errorf("semua = %d, %q, %q", code, out, errOut)
			}
			if b, err := os.ReadFile(ports); err != nil || !strings.HasPrefix(string(b), fmt.Sprintf("%d ", port)) {
				t.Errorf("replica-ports-seen = %q, %v; want port %d kept", b, err, port)
			}
		})
	}
}
