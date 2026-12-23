package agent

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// socketOf listens on a unix socket as uid (0: as the test itself).
func socketOf(t *testing.T, uid int) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sock")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "mysql.sock")
	// The effective uid of this one thread, which the socket's peer then
	// reads as the listener's (SO_PEERCRED).
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if uid != 0 {
		if _, _, e := syscall.RawSyscall(syscall.SYS_SETRESUID, ^uintptr(0), uintptr(uid), ^uintptr(0)); e != 0 {
			t.Skipf("setresuid: %v", e)
		}
		defer syscall.RawSyscall(syscall.SYS_SETRESUID, ^uintptr(0), 0, ^uintptr(0))
	}
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: path}); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Listen(fd, 8); err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(fd), "listener")
	defer f.Close()
	ln, err := net.FileListener(f)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { io.Copy(io.Discard, c); c.Close() }()
		}
	}()
	return path
}

// Before root types a MySQL password the command says so when the socket is
// answered by an account that is not MySQL's; MySQL's own and root's get no
// line.
func TestSocketOwnerWarning(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("needs root")
	}
	if w := socketOwnerWarning(mysql.Layout{Socket: socketOf(t, 0), DataDir: t.TempDir()}); w != "" {
		t.Errorf("a socket of root: %q, want none", w)
	}
	data := t.TempDir()
	if err := os.Chown(data, 54321, 0); err != nil {
		t.Fatal(err)
	}
	path := socketOf(t, 54321)
	if w := socketOwnerWarning(mysql.Layout{Socket: path, DataDir: data}); w != "" {
		t.Errorf("a socket of the data directory's owner: %q, want none", w)
	}
	w := socketOwnerWarning(mysql.Layout{Socket: path, DataDir: t.TempDir()})
	want := "Perhatian: soket MySQL " + path + " dijawab program milik akun sistem uid 54321, bukan akun MySQL. " +
		"Program itu akan menerima kata sandi yang Anda ketik di bawah ini. Bila Anda tidak mengenal akun itu, tekan Ctrl+C dan " +
		"lihat program itu dengan sudo ss -xlp."
	if w != want {
		t.Errorf("warning %q\nwant %q", w, want)
	}
	if w := socketOwnerWarning(mysql.Layout{Socket: filepath.Join(t.TempDir(), "none")}); !strings.Contains(w, "tidak bisa dipastikan") {
		t.Errorf("no socket: %q, want the unknown form", w)
	}
}
