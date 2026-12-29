package mysql

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// ownedDir is a new directory of uid and gid.
func ownedDir(t *testing.T, uid, gid int) string {
	t.Helper()
	dir := t.TempDir()
	if os.Geteuid() == 0 {
		if err := os.Chown(dir, uid, gid); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestValidateConfigAsDataDirOwner: run by root, mysqld --validate-config
// runs as the owner of the data directory, a symlink to it followed. A data
// directory that is root's or cannot be read refuses the validation, and
// nothing runs.
func TestValidateConfigAsDataDirOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	const key = "/usr/sbin/mysqld --defaults-file=/etc/my.cnf --validate-config"
	link := filepath.Join(t.TempDir(), "mysql")
	if err := os.Symlink(ownedDir(t, 1234, 4321), link); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, dir string
		want      *syscall.Credential
	}{
		{"owner", ownedDir(t, 1234, 4321), &syscall.Credential{Uid: 1234, Gid: 4321}},
		{"symlink", link, &syscall.Credential{Uid: 1234, Gid: 4321}},
		{"root's", t.TempDir(), nil},
		{"missing", filepath.Join(t.TempDir(), "x"), nil},
		{"not set", "", nil},
	} {
		sys := &fakeSystem{outputs: map[string]string{key: ""}}
		h := newHost(Layout{MysqldPath: "/usr/sbin/mysqld", ConfigFile: "/etc/my.cnf", DataDir: c.dir}, nil, sys, nil)
		err := h.ValidateConfig(context.Background())
		if c.want == nil {
			if err == nil || !strings.Contains(err.Error(), "tidak menjalankan mysqld sebagai root") || len(sys.creds) != 0 {
				t.Errorf("%s: err %v, %d runs", c.name, err, len(sys.creds))
			}
			continue
		}
		if err != nil || len(sys.creds) != 1 || sys.creds[0].Uid != c.want.Uid || sys.creds[0].Gid != c.want.Gid || len(sys.creds[0].Groups) != 0 {
			t.Errorf("%s: err %v, ids %+v", c.name, err, sys.creds)
		}
	}
}

// TestValidateConfigSkippedFile: mysqld exits 0 when it gives up on an
// option file it cannot read; that validation is not accepted.
func TestValidateConfigSkippedFile(t *testing.T) {
	const key = "/usr/sbin/mysqld --defaults-file=/etc/my.cnf --validate-config"
	sys := &fakeSystem{outputs: map[string]string{key: ""},
		stderr: "mysqld: [ERROR] Stopped processing the 'include' directive in file /etc/my.cnf at line 2.\n"}
	h := newHost(Layout{MysqldPath: "/usr/sbin/mysqld", ConfigFile: "/etc/my.cnf", DataDir: ownedDir(t, 1234, 1234)}, nil, sys, nil)
	err := h.ValidateConfig(context.Background())
	if err == nil || !strings.Contains(err.Error(), "tidak bisa divalidasi penuh") || !strings.Contains(err.Error(), "at line 2") {
		t.Errorf("err = %v", err)
	}
}

// TestDiscoverLayoutRefusedRun: a help run that cannot be made is no layout.
func TestDiscoverLayoutRefusedRun(t *testing.T) {
	sys := &fakeSystem{bins: map[string]string{"mysqld": "/usr/sbin/mysqld"}, outputs: map[string]string{}}
	_, err := DiscoverLayout(context.Background(), sys)
	if err == nil || errors.Is(err, ErrNoMysqld) || !strings.Contains(err.Error(), "gagal membaca konfigurasi bawaan mysqld") {
		t.Errorf("err = %v", err)
	}
}
