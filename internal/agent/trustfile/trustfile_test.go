package trustfile_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/trustfile"
)

// TestTrustfileCheckSameAsPins pins the verdict and the text of every case
// the pin trust checks (readTrustedFile in the mysql driver) cover: a
// regular file, a symlink, a directory, a group or other writable file and
// a file of another non-root owner.
func TestTrustfileCheckSameAsPins(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good")
	mustWrite(t, good, 0o644)
	writable := filepath.Join(dir, "g")
	mustWrite(t, writable, 0o600)
	if err := os.Chmod(writable, 0o666); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(dir, "foreign")
	mustWrite(t, foreign, 0o644)

	cases := []struct {
		name, path string
		owner      func(os.FileInfo) (int, bool)
		want       string // "" is trusted
	}{
		{"regular", good, nil, ""},
		{"symlink", link, nil, link + " harus berkas biasa (bukan symlink atau direktori)"},
		{"directory", sub, nil, sub + " harus berkas biasa (bukan symlink atau direktori)"},
		{"group and other writable", writable, nil, writable + " bisa ditulis grup atau pengguna lain (mode 0666); jalankan: chmod 0644 " + writable},
		{"foreign owner", foreign, func(os.FileInfo) (int, bool) { return os.Geteuid() + 4242, true }, foreign + " harus milik root; jalankan: chown root:root " + foreign},
		{"root owner", foreign, func(os.FileInfo) (int, bool) { return 0, true }, ""},
		{"owner unknown", foreign, func(os.FileInfo) (int, bool) { return 0, false }, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.owner != nil {
				old := trustfile.OwnerUID
				trustfile.OwnerUID = c.owner
				defer func() { trustfile.OwnerUID = old }()
			}
			fi, err := os.Lstat(c.path)
			if err != nil {
				t.Fatal(err)
			}
			err = trustfile.Check(c.path, fi)
			if c.want == "" {
				if err != nil {
					t.Fatalf("Check = %v, want trusted", err)
				}
				return
			}
			if err == nil || err.Error() != c.want {
				t.Fatalf("Check = %v, want %q", err, c.want)
			}
		})
	}
}

func TestTrustfileCheckOrder(t *testing.T) {
	// A symlink is refused as "not a regular file" before its mode is read.
	dir := t.TempDir()
	target := filepath.Join(dir, "t")
	mustWrite(t, target, 0o600)
	link := filepath.Join(dir, "l")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Lstat(link)
	if err := trustfile.Check(link, fi); err == nil || !strings.Contains(err.Error(), "berkas biasa") {
		t.Fatalf("Check = %v", err)
	}
}

func mustWrite(t *testing.T, p string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(p, []byte("x"), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}

func TestTrustfileCheckDir(t *testing.T) {
	dir := t.TempDir()
	d := filepath.Join(dir, "d")
	if err := os.Mkdir(d, 0o700); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Lstat(d)
	if err := trustfile.CheckDir(d, fi); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(d, 0o770); err != nil {
		t.Fatal(err)
	}
	fi, _ = os.Lstat(d)
	if err := trustfile.CheckDir(d, fi); err == nil {
		t.Fatal("group-writable directory trusted")
	}
	f := filepath.Join(dir, "f")
	mustWrite(t, f, 0o600)
	fi, _ = os.Lstat(f)
	if err := trustfile.CheckDir(f, fi); err == nil {
		t.Fatal("file trusted as directory")
	}
}
