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

// mysqlPort is a 127.0.0.1 port that greets as a MySQL server does.
func mysqlPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Write([]byte{0x4a, 0, 0, 0, 0x0a, '8', 0})
			c.Close()
		}
	}()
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

// TestForgetAllKeepsPortsInUse (R-119): "semua" drops a port every host of
// the replicas-seen file refuses while answering as MySQL on another one; a
// port that answers stays, with the by-number command as its exit, and the
// full mark goes.
func TestForgetAllKeepsPortsInUse(t *testing.T) {
	used, unused := mysqlPort(t), closedPort(t)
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

// TestForgetAllKeepsWhenHostIsNotUp: a refused connection proves nothing
// about a host that answers as MySQL on no recorded port: its MySQL may
// only be stopped (and come back writable).
func TestForgetAllKeepsWhenHostIsNotUp(t *testing.T) {
	for _, tc := range []struct {
		name  string
		other func(*testing.T) int // the other recorded port, 0: none
	}{
		{name: "MySQL stopped"},
		{name: "another program answers", other: listeningPort},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stopped := closedPort(t)
			list := []int{stopped}
			if tc.other != nil {
				list = append(list, tc.other(t))
			}
			ports, run := forgetPortsFiles(t, []string{"127.0.0.1"}, list, false)
			code, out, errOut := run("forget-replica-port", "semua")
			for _, want := range []string{
				fmt.Sprintf("port %d: dipertahankan; tidak terbukti tidak dipakai: 127.0.0.1:%d menolak sambungan", stopped, stopped),
				fmt.Sprintf("sudo dbpanel agent forget-replica-port %d", stopped),
			} {
				if code != 0 || !strings.Contains(out, want) {
					t.Errorf("semua = %d, %q; lacks %q:\n%s", code, errOut, want, out)
				}
			}
			if b, _ := os.ReadFile(ports); !strings.Contains(string(b), fmt.Sprintf("%d ", stopped)) {
				t.Errorf("replica-ports-seen = %q; want %d kept", b, stopped)
			}
		})
	}
}

// fullOrder is the order of commands that ends a full list that filled
// again: by number, then "semua", which alone removes the full mark.
const fullOrder = "sudo dbpanel agent forget-replica-port <port>, lalu jalankan lagi sudo dbpanel agent forget-replica-port semua"

// TestFullMarkExits: removing one port keeps the full mark and the output
// says which command removes it; "semua" with eight ports left names the
// order that works.
func TestFullMarkExits(t *testing.T) {
	var list []int
	for range 8 {
		list = append(list, mysqlPort(t))
	}
	ports, run := forgetPortsFiles(t, []string{"127.0.0.1"}, list, true)
	code, out, errOut := run("forget-replica-port", "semua")
	if code != 0 || !strings.Contains(out, fullOrder) {
		t.Errorf("semua with 8 ports in use = %d, %q; lacks the order:\n%s", code, errOut, out)
	}
	b, err := os.ReadFile(ports)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ports, append(b, []byte("\npenuh "+time.Now().UTC().Format(time.RFC3339)+"\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = run("forget-replica-port", fmt.Sprint(list[0]))
	if code != 0 || !strings.Contains(out, "tanda daftar port penuh masih ada") ||
		!strings.Contains(out, "sudo dbpanel agent forget-replica-port semua") || !strings.Contains(out, "masih tersambung") {
		t.Errorf("by number while full = %d, %q:\n%s", code, errOut, out)
	}
	if b, _ := os.ReadFile(ports); !strings.Contains(string(b), "penuh") {
		t.Errorf("by number cleared the mark: %q", b)
	}
	code, out, errOut = run("forget-replica-port", "semua")
	if code != 0 {
		t.Fatalf("semua = %d, %q, %q", code, out, errOut)
	}
	if b, _ := os.ReadFile(ports); strings.Contains(string(b), "penuh") {
		t.Errorf("semua left the mark: %q", b)
	}
}
