// Package trustfile holds the one trust check the agent applies to a file it
// reads back from its own directory: a regular file (not a symlink or
// directory), not writable by group or others, owned by root (or by the user
// the agent runs as). The pin and safety files of the MySQL driver and the
// pairing staging of the config package share it.
package trustfile

import (
	"fmt"
	"os"
	"syscall"
)

// OwnerUID reports the owner of fi. A variable only so tests can stand in a
// foreign owner; ok is false when the platform does not say.
var OwnerUID = func(fi os.FileInfo) (uid int, ok bool) {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return int(st.Uid), true
	}
	return 0, false
}

// Check judges fi, the result of os.Lstat(path). It returns nil when the file
// may be trusted. The checks run in this order: regular file, mode, owner.
func Check(path string, fi os.FileInfo) error {
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s harus berkas biasa (bukan symlink atau direktori)", path)
	}
	return checkModeOwner(path, fi)
}

// CheckDir is Check for a directory (the pairing staging directory): it must
// be a real directory, not a symlink, with the same mode and owner rule.
func CheckDir(path string, fi os.FileInfo) error {
	if !fi.IsDir() {
		return fmt.Errorf("%s harus direktori biasa (bukan symlink atau berkas)", path)
	}
	return checkModeOwner(path, fi)
}

func checkModeOwner(path string, fi os.FileInfo) error {
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s bisa ditulis grup atau pengguna lain (mode %04o); jalankan: chmod 0644 %s", path, fi.Mode().Perm(), path)
	}
	if uid, ok := OwnerUID(fi); ok && uid != 0 && uid != os.Geteuid() {
		return fmt.Errorf("%s harus milik root; jalankan: chown root:root %s", path, path)
	}
	return nil
}
