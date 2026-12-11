package mysql

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
)

// A CA file named by the panel is read (peer reads) or handed to a client
// program or to mysqld (dump, clone, replication) by the agent, which runs as
// root: AG2-3. The path is the panel's, so the file is never trusted to be a
// CA file: it is opened without following a symlink and without opening a
// device, must be a regular file, and is read to at most maxCAFileLen bytes.
// The honest panel only ever sends the file mysql.tlsTrust wrote, in
// TLSDir(layout); checkCAInLayout requires that.

// maxCAFileLen is the most of a CA file the agent reads; more is refused. A
// CA bundle is a few KiB; it matches maxPEMLen, what mysql.tlsTrust takes.
const maxCAFileLen = 64 << 10

// Operator texts of the CA file refusal (not in the spec; review AG2-3).
// Each states the cause only and never the path.
const (
	// P388: the path is a symlink, a directory, a pipe or a device.
	textCANotRegular = "berkas CA ditolak: bukan berkas biasa (tautan, folder, pipa atau perangkat tidak dipakai)"
	// P389: the file is larger than maxCAFileLen.
	textCATooBig = "berkas CA ditolak: lebih besar dari 64 KiB"
	// P390: the file could not be opened or read.
	textCAUnreadable = "berkas CA ditolak: tidak bisa dibuka atau dibaca"
	// P391: the path is not in the agent's own certificate directory.
	textCAOutside = "berkas CA ditolak: harus berkas di folder sertifikat MySQL milik agent (dbpanel-tls di direktori data)"
)

// readCAFile is the content of the CA file at path. The path is resolved
// once with O_PATH|O_NOFOLLOW (a symlink as the last part is refused and no
// device's open runs: a watchdog arms on open); only a regular file is then
// opened for reading, through that descriptor, without blocking, and read to
// maxCAFileLen bytes. The errors are the P388 to P390 texts, with no path.
func readCAFile(path string) ([]byte, error) {
	fd, err := syscall.Open(path, oPath|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, errors.New(textCANotRegular)
		}
		return nil, errors.New(textCAUnreadable)
	}
	pf := os.NewFile(uintptr(fd), "ca")
	defer pf.Close()
	checked, err := pf.Stat()
	if err != nil {
		return nil, errors.New(textCAUnreadable)
	}
	if !checked.Mode().IsRegular() {
		return nil, errors.New(textCANotRegular)
	}
	if checked.Size() > maxCAFileLen {
		return nil, errors.New(textCATooBig)
	}
	f, err := os.OpenFile("/proc/self/fd/"+strconv.Itoa(fd), os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, errors.New(textCAUnreadable)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, errors.New(textCAUnreadable)
	}
	if !fi.Mode().IsRegular() || !os.SameFile(checked, fi) {
		return nil, errors.New(textCANotRegular)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxCAFileLen+1))
	switch {
	case err != nil:
		return nil, errors.New(textCAUnreadable)
	case len(b) > maxCAFileLen:
		return nil, errors.New(textCATooBig)
	}
	return b, nil
}

// checkCAInLayout refuses a CA path that is not a regular file of at most
// maxCAFileLen bytes directly in TLSDir(l), the one directory the agent
// writes a CA to (mysql.tlsTrust, repoint). It is for every consumer that
// hands the path on (dump, clone, replication source, peer credentials)
// rather than reading it.
func checkCAInLayout(l Layout, ca string) error {
	if l.DataDir == "" || filepath.Dir(ca) != TLSDir(l) {
		return errors.New(textCAOutside)
	}
	_, err := readCAFile(ca)
	return err
}

// checkCA is checkCAInLayout on this server's layout, for a verified
// connection's CA path. A path that is not verified (verify false) was
// dropped by validateVerify and needs no check.
func (d *Driver) checkCA(verify bool, ca string) error {
	if !verify {
		return nil
	}
	h, err := d.host()
	if err != nil {
		return err
	}
	if err := checkCAInLayout(h.Layout(), ca); err != nil {
		return &commands.ParamError{Msg: err.Error()}
	}
	return nil
}
