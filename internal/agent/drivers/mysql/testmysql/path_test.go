package testmysql

import (
	"os"
	"path/filepath"
	"testing"
)

func TestToolPath(t *testing.T) {
	for _, c := range []struct{ extra, path, want string }{
		{"", "/usr/bin", "/usr/bin"},
		{"/a/sbin:/a/bin", "/usr/bin", "/a/sbin:/a/bin:/usr/bin"},
		{"/a/sbin:", "/usr/bin", "/a/sbin:/usr/bin"},
		{"/a/sbin", "", "/a/sbin"},
	} {
		if got := toolPath(c.extra, c.path); got != c.want {
			t.Errorf("toolPath(%q, %q) = %q, want %q", c.extra, c.path, got, c.want)
		}
	}
}

func TestHasMysqld(t *testing.T) {
	dir := t.TempDir()
	if hasMysqld(dir) {
		t.Error("an empty directory has a mysqld")
	}
	if err := os.WriteFile(filepath.Join(dir, "mysqld"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if !hasMysqld("/nonexistent:" + dir) {
		t.Error("the mysqld in the second directory is not found")
	}
}
