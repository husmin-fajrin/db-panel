package testmysql

// The agent refuses a connection whose server certificate it does not
// verify, so a test server that is logged in to with a password needs a
// certificate and the connecting agent needs the CA file. Both come from one
// CA per test process, standing in for the panel's MySQL CA.

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/pem"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/panel/ca"
)

// panelCAFile is the CA file in an agent's certificate directory. It is not
// the name mysql.tlsTrust and mysql.repoint write, so their tests still
// start without it.
const panelCAFile = "panel-test-ca.pem"

var panel struct {
	sync.Mutex
	ca *ca.MySQLCA
	// byPort are the running instances that can be given a certificate.
	byPort map[int]*Instance
}

func panelCA(t testing.TB) *ca.MySQLCA {
	t.Helper()
	panel.Lock()
	defer panel.Unlock()
	if panel.ca == nil {
		dir, err := os.MkdirTemp("", "testmysql-ca")
		if err != nil {
			t.Fatalf("testmysql: %v", err)
		}
		defer os.RemoveAll(dir)
		if panel.ca, err = ca.LoadOrCreateMySQLCA(dir); err != nil {
			t.Fatalf("testmysql: %v", err)
		}
	}
	return panel.ca
}

// register records a started instance until the test that started it ends.
func register(t testing.TB, i *Instance) {
	panel.Lock()
	defer panel.Unlock()
	if panel.byPort == nil {
		panel.byPort = map[int]*Instance{}
	}
	panel.byPort[i.Port] = i
	t.Cleanup(func() {
		panel.Lock()
		defer panel.Unlock()
		if panel.byPort[i.Port] == i {
			delete(panel.byPort, i.Port)
		}
	})
}

// ByPort is the running instance that listens on port, or nil.
func ByPort(port int) *Instance {
	panel.Lock()
	defer panel.Unlock()
	return panel.byPort[port]
}

// PanelCAPEM is the certificate of the test processes' panel CA.
func PanelCAPEM(t testing.TB) []byte {
	t.Helper()
	return panelCA(t).CAPEM()
}

// PanelCAFile writes the panel CA into the certificate directory of the
// agent whose layout is l, as mysql.tlsTrust does, and returns its path.
// A layout without a data directory has none: "".
func PanelCAFile(t testing.TB, l mysql.Layout) string {
	t.Helper()
	if l.DataDir == "" {
		return ""
	}
	dir := mysql.TLSDir(l)
	path := filepath.Join(dir, panelCAFile)
	if _, err := os.Stat(path); err == nil {
		return path
	}
	fi, err := os.Stat(l.DataDir)
	if err != nil {
		t.Fatalf("testmysql: %v", err)
	}
	owner := fi.Sys().(*syscall.Stat_t)
	err = os.Mkdir(dir, 0o700)
	if err == nil {
		err = os.Chown(dir, int(owner.Uid), int(owner.Gid))
	} else if os.IsExist(err) {
		err = nil
	}
	if err != nil {
		t.Fatalf("testmysql: %v", err)
	}
	writeOwned(t, path, PanelCAPEM(t), int(owner.Uid), int(owner.Gid))
	return path
}

func writeOwned(t testing.TB, path string, b []byte, uid, gid int) {
	t.Helper()
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatalf("testmysql: %v", err)
	}
	if uid >= 0 {
		if err := os.Chown(path, uid, gid); err != nil {
			t.Fatalf("testmysql: %v", err)
		}
	}
}

// panelCert is the certificate state of an instance.
type panelCert struct {
	sync.Mutex
	hosts []string
}

// WithPanelCert makes inst serve a certificate of the panel CA that names
// host (and 127.0.0.1, with every name given before), from its next
// connection and after a restart, and returns the path of the CA file in
// inst's certificate directory, for the requests its agent gets.
func WithPanelCert(t testing.TB, inst *Instance, host string) (caPath string) {
	t.Helper()
	caPath = PanelCAFile(t, inst.Layout())
	inst.cert.Lock()
	defer inst.cert.Unlock()
	hosts := inst.cert.hosts
	for _, h := range []string{"127.0.0.1", host} {
		if h != "" && !slices.Contains(hosts, h) {
			hosts = append(hosts, h)
		}
	}
	if len(hosts) == len(inst.cert.hosts) {
		return caPath
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("testmysql: %v", err)
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "testmysql"}}, key)
	if err != nil {
		t.Fatalf("testmysql: %v", err)
	}
	certPEM, _, _, err := panelCA(t).IssueMySQLCert(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csr}), 1, hosts)
	if err != nil {
		t.Fatalf("testmysql: %v", err)
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("testmysql: %v", err)
	}
	dir := filepath.Join(inst.Dir, "panel-cert")
	if err := os.Mkdir(dir, 0o700); err != nil && !os.IsExist(err) {
		t.Fatalf("testmysql: %v", err)
	}
	if inst.uid >= 0 {
		if err := os.Chown(dir, inst.uid, inst.gid); err != nil {
			t.Fatalf("testmysql: %v", err)
		}
	}
	files := map[string][]byte{
		"ssl_ca":   PanelCAPEM(t),
		"ssl_cert": certPEM,
		"ssl_key":  pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}),
	}
	first := inst.cert.hosts == nil
	var set, cnf string
	for name, b := range files {
		path := filepath.Join(dir, name+".pem")
		writeOwned(t, path, b, inst.uid, inst.gid)
		if set != "" {
			set += ", "
		}
		set += "GLOBAL " + name + " = '" + path + "'"
		cnf += name + "=" + path + "\n"
	}
	inst.cert.hosts = hosts
	if first {
		f, err := os.OpenFile(inst.ConfigFile, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatalf("testmysql: %v", err)
		}
		_, err = f.WriteString("[mysqld]\n" + cnf)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			t.Fatalf("testmysql: %v", err)
		}
	}

	// A server that is down takes the files when it starts.
	db, err := sql.Open("mysql", inst.DSN())
	if err != nil {
		t.Fatalf("testmysql: %v", err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), stateWait)
	defer cancel()
	if db.PingContext(ctx) != nil {
		return caPath
	}
	for _, q := range []string{"SET " + set, "ALTER INSTANCE RELOAD TLS"} {
		// A server that offers no TLS (tls-version=) stays that way.
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Logf("testmysql: %s: %v", q, err)
		}
	}
	return caPath
}
