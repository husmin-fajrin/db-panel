package mysql

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// caPEMForTest is a self-signed certificate in PEM.
func caPEMForTest(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// withTimeout runs f and fails the test when it does not return in d.
func withTimeout(t *testing.T, d time.Duration, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatal("call blocked")
	}
}

// TestReadCAFileRefusals: AG2-3. A panel-chosen CA path is opened without
// following a symlink and without blocking, must be a regular file, and is
// read to at most 64 KiB.
func TestReadCAFileRefusals(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "mysql-ca.crt")
	want := caPEMForTest(t)
	if err := os.WriteFile(good, want, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.crt")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "fifo.crt")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	big := filepath.Join(dir, "big.crt")
	if err := os.WriteFile(big, make([]byte, maxCAFileLen+1), 0o600); err != nil {
		t.Fatal(err)
	}
	exact := filepath.Join(dir, "exact.crt")
	if err := os.WriteFile(exact, make([]byte, maxCAFileLen), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name, path string
		want       string // "" = accepted
	}{
		{"regular file", good, ""},
		{"exactly the cap", exact, ""},
		{"symlink", link, textCANotRegular},
		{"fifo", fifo, textCANotRegular},
		{"/dev/zero", "/dev/zero", textCANotRegular},
		{"directory", dir, textCANotRegular},
		{"oversized", big, textCATooBig},
		{"missing", filepath.Join(dir, "none.crt"), textCAUnreadable},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var got []byte
			var err error
			withTimeout(t, 3*time.Second, func() { got, err = readCAFile(c.path) })
			if c.want == "" {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				if c.path == good && string(got) != string(want) {
					t.Errorf("read %d bytes, want the file", len(got))
				}
				return
			}
			if err == nil || err.Error() != c.want {
				t.Fatalf("error = %v, want %q", err, c.want)
			}
			if strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), c.path) {
				t.Errorf("the error echoes the path: %v", err)
			}
		})
	}
}

// TestOpenPeerConnRefusesBadCA: the peer read stops at the CA file, before
// any connection, for every kind of file readCAFile refuses.
func TestOpenPeerConnRefusesBadCA(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "fifo.crt")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{fifo, "/dev/zero", dir} {
		c := proto.PeerCred{Host: "127.0.0.1", Port: 1, User: "u", Password: "p", Verify: true, SSLCA: path}
		withTimeout(t, 3*time.Second, func() {
			st := ReadPeer(context.Background(), c, 2*time.Second)
			if st.Err == "" || !strings.Contains(st.Err, textCANotRegular) {
				t.Errorf("%s: Err = %q, want %q", path, st.Err, textCANotRegular)
			}
		})
	}
}

// TestCheckCAInTLSDir: the CA of a verified connection must be in the
// agent's own certificate directory, the one mysql.tlsTrust writes to.
func TestCheckCAInTLSDir(t *testing.T) {
	data := t.TempDir()
	l := Layout{DataDir: data}
	tlsDir := TLSDir(l)
	if err := os.Mkdir(tlsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	in := filepath.Join(tlsDir, tlsCAFile)
	if err := os.WriteFile(in, caPEMForTest(t), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(outside, caPEMForTest(t), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkCAInLayout(l, in); err != nil {
		t.Errorf("the agent's own CA file refused: %v", err)
	}
	for _, path := range []string{outside, filepath.Join(data, "mysql-ca.crt"), "/dev/zero"} {
		err := checkCAInLayout(l, path)
		if err == nil || err.Error() != textCAOutside {
			t.Errorf("%s: error = %v, want %q", path, err, textCAOutside)
		}
	}
	if err := checkCAInLayout(Layout{}, in); err == nil || err.Error() != textCAOutside {
		t.Errorf("unknown data directory: error = %v, want %q", err, textCAOutside)
	}
	// Inside the directory is still a regular-file check.
	fifo := filepath.Join(tlsDir, "x.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	withTimeout(t, 3*time.Second, func() {
		if err := checkCAInLayout(l, fifo); err == nil || err.Error() != textCANotRegular {
			t.Errorf("fifo in the directory: error = %v, want %q", err, textCANotRegular)
		}
	})
}

// TestDriverCheckCA: the handlers' check (every consumer of a panel CA path:
// peer credentials, replication source, dump, clone) refuses a path outside
// the certificate directory with a ParamError, and does not look at a path
// that is not verified.
func TestDriverCheckCA(t *testing.T) {
	data := t.TempDir()
	d := &Driver{Host: newHost(Layout{DataDir: data}, nil, &fakeSystem{}, nil)}
	if err := d.checkCA(false, "/dev/zero"); err != nil {
		t.Errorf("unverified path checked: %v", err)
	}
	err := d.checkCA(true, "/dev/zero")
	var pe *commands.ParamError
	if !errors.As(err, &pe) || pe.Msg != textCAOutside {
		t.Errorf("error = %v, want a ParamError with %q", err, textCAOutside)
	}
}
