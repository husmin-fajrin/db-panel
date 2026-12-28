package mysql_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/pem"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	drv "github.com/go-sql-driver/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/commands"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/panel/ca"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// testMySQLCA is a panel MySQL CA in a temporary directory.
func testMySQLCA(t *testing.T) *ca.MySQLCA {
	t.Helper()
	m, err := ca.LoadOrCreateMySQLCA(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// requestCert runs mysql.tlsRequest on inst and has m sign the CSR for hosts.
func requestCert(t *testing.T, inst *testmysql.Instance, m *ca.MySQLCA, hosts ...string) (certPEM []byte, serial string, notAfter time.Time) {
	t.Helper()
	req := decode[proto.TLSRequestResult](t, dispatch(t, inst.Host(), "mysql.tlsRequest", struct{}{}))
	certPEM, serial, notAfter, err := m.IssueMySQLCert([]byte(req.CSRPEM), 7, hosts)
	if err != nil {
		t.Fatal(err)
	}
	return certPEM, serial, notAfter
}

// installCert gives inst a certificate from m naming 127.0.0.1.
func installCert(t *testing.T, inst *testmysql.Instance, m *ca.MySQLCA) proto.TLSInstallResult {
	t.Helper()
	certPEM, _, _ := requestCert(t, inst, m, "127.0.0.1")
	return decode[proto.TLSInstallResult](t, dispatch(t, inst.Host(), "mysql.tlsInstall",
		proto.TLSInstallParams{CertPEM: string(certPEM), CAPEM: string(m.CAPEM()), VerifyHost: "127.0.0.1"}))
}

func statusValue(t *testing.T, db *sql.DB, name string) string {
	t.Helper()
	var v string
	if err := db.QueryRow("SELECT VARIABLE_VALUE FROM performance_schema.global_status WHERE VARIABLE_NAME = ?", name).Scan(&v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return v
}

// verifiedConn connects to inst over TCP as a password account, verifying
// the server's certificate against caPEM and the name 127.0.0.1, and returns
// the serial of the certificate the server presented.
func verifiedConn(t *testing.T, inst *testmysql.Instance, caPEM []byte) (string, error) {
	t.Helper()
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		t.Fatal("bad CA PEM")
	}
	var serial string
	c := drv.NewConfig()
	c.User, c.Passwd = "tlscheck", "pw-tls"
	c.Net, c.Addr = "tcp", "127.0.0.1:"+strconv.Itoa(inst.Port)
	c.Timeout = 5 * time.Second
	c.TLS = &tls.Config{RootCAs: pool, ServerName: "127.0.0.1", MinVersion: tls.VersionTLS12,
		VerifyConnection: func(cs tls.ConnectionState) error {
			serial = cs.PeerCertificates[0].SerialNumber.Text(16)
			return nil
		}}
	conn, err := drv.NewConnector(c)
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(conn)
	defer db.Close()
	var name, cipher string
	if err := db.QueryRow("SHOW SESSION STATUS LIKE 'Ssl_cipher'").Scan(&name, &cipher); err != nil {
		return "", err
	}
	if cipher == "" {
		t.Fatal("verified connection is not encrypted")
	}
	return serial, nil
}

func tlsCheckUser(t *testing.T, db *sql.DB) {
	t.Helper()
	execAll(t, db, "CREATE USER tlscheck@'%' IDENTIFIED BY 'pw-tls'")
}

func wantMode(t *testing.T, path string, mode os.FileMode, owner os.FileInfo) {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != mode {
		t.Errorf("%s mode = %v, want %v", path, fi.Mode().Perm(), mode)
	}
	got, want := fi.Sys().(*syscall.Stat_t), owner.Sys().(*syscall.Stat_t)
	if got.Uid != want.Uid || got.Gid != want.Gid {
		t.Errorf("%s owner = %d:%d, want the data directory's %d:%d", path, got.Uid, got.Gid, want.Uid, want.Gid)
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func TestTLSRequestInstallReload(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	tlsCheckUser(t, db)
	m := testMySQLCA(t)
	dir := mysql.TLSDir(inst.Layout())
	if dir != filepath.Join(inst.DataDir, "dbpanel-tls") {
		t.Fatalf("TLSDir = %s", dir)
	}
	dataDir, err := os.Stat(inst.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	before := statusValue(t, db, "Ssl_server_not_after")

	req := decode[proto.TLSRequestResult](t, dispatch(t, inst.Host(), "mysql.tlsRequest", struct{}{}))
	block, _ := pem.Decode([]byte(req.CSRPEM))
	if block == nil || block.Type != "CERTIFICATE REQUEST" {
		t.Fatalf("CSR = %q", req.CSRPEM)
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if pub, ok := csr.PublicKey.(*ecdsa.PublicKey); !ok || pub.Curve != elliptic.P256() {
		t.Errorf("CSR key = %T, want P-256", csr.PublicKey)
	}
	if len(csr.DNSNames)+len(csr.IPAddresses) != 0 {
		t.Errorf("CSR names = %v %v, want none", csr.DNSNames, csr.IPAddresses)
	}
	if host, _ := os.Hostname(); req.Hostname != host {
		t.Errorf("Hostname = %q, want %q", req.Hostname, host)
	}
	if strings.Contains(req.CSRPEM, "PRIVATE") {
		t.Error("result carries key material")
	}
	wantMode(t, dir, 0o700, dataDir)
	wantMode(t, filepath.Join(dir, "server.key.new"), 0o600, dataDir)
	if exists(filepath.Join(dir, "server.key")) {
		t.Error("server.key exists before tlsInstall")
	}

	certPEM, serial, notAfter, err := m.IssueMySQLCert([]byte(req.CSRPEM), 7, []string{"127.0.0.1", "db1.example"})
	if err != nil {
		t.Fatal(err)
	}
	res := decode[proto.TLSInstallResult](t, dispatch(t, inst.Host(), "mysql.tlsInstall",
		proto.TLSInstallParams{CertPEM: string(certPEM), CAPEM: string(m.CAPEM()), VerifyHost: "127.0.0.1"}))
	if res.Serial != serial || !res.NotAfter.Equal(notAfter) || !res.Reloaded {
		t.Errorf("result = %+v, want serial %s, not after %v", res, serial, notAfter)
	}
	for name, want := range map[string][]byte{"server.crt": certPEM, "mysql-ca.crt": m.CAPEM()} {
		if got := readFile(t, filepath.Join(dir, name)); !bytes.Equal(got, want) {
			t.Errorf("%s = %q", name, got)
		}
	}
	for _, name := range []string{"server.crt", "server.key", "mysql-ca.crt"} {
		wantMode(t, filepath.Join(dir, name), 0o600, dataDir)
	}
	for _, name := range []string{"server.key.new", "server.crt.new", "mysql-ca.crt.new"} {
		if exists(filepath.Join(dir, name)) {
			t.Errorf("%s left behind", name)
		}
	}

	after := statusValue(t, db, "Ssl_server_not_after")
	if after == before || !strings.Contains(after, strconv.Itoa(notAfter.Year())) {
		t.Errorf("Ssl_server_not_after = %q (before %q), want the new certificate's %v", after, before, notAfter)
	}
	got, err := verifiedConn(t, inst, m.CAPEM())
	if err != nil {
		t.Fatalf("VERIFY_IDENTITY connection to 127.0.0.1: %v", err)
	}
	if strings.TrimLeft(serial, "0") != got {
		t.Errorf("server presented serial %s, want %s", got, serial)
	}
	// The settings survive a restart.
	for name, want := range map[string]string{"ssl_ca": "mysql-ca.crt", "ssl_cert": "server.crt", "ssl_key": "server.key"} {
		var v string
		if err := db.QueryRow("SELECT VARIABLE_VALUE FROM performance_schema.persisted_variables WHERE VARIABLE_NAME = ?", name).Scan(&v); err != nil {
			t.Fatalf("persisted %s: %v", name, err)
		}
		if v != filepath.Join(dir, want) {
			t.Errorf("persisted %s = %q", name, v)
		}
	}
	db.SetMaxIdleConns(0) // close the pool's connections while the server is up
	inst.Restart(t)
	if _, err := verifiedConn(t, inst, m.CAPEM()); err != nil {
		t.Errorf("verified connection after restart: %v", err)
	}

	// A renewal with a new key: the old files become *.prev.
	oldKey := readFile(t, filepath.Join(dir, "server.key"))
	res2 := installCert(t, inst, m)
	if res2.Serial == res.Serial {
		t.Error("renewal kept the serial")
	}
	if got := readFile(t, filepath.Join(dir, "server.key.prev")); !bytes.Equal(got, oldKey) {
		t.Error("server.key.prev is not the previous key")
	}
	if got := readFile(t, filepath.Join(dir, "server.crt.prev")); !bytes.Equal(got, certPEM) {
		t.Error("server.crt.prev is not the previous certificate")
	}
	if got, err := verifiedConn(t, inst, m.CAPEM()); err != nil || strings.TrimLeft(res2.Serial, "0") != got {
		t.Errorf("after renewal: serial %s, %v; want %s", got, err, res2.Serial)
	}
}

// otherKeyCert is a certificate from m for a key nobody requested.
func otherKeyCert(t *testing.T, m *ca.MySQLCA) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "x"}}, key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM, _, _, err := m.IssueMySQLCert(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}), 7, []string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	return certPEM
}

func TestTLSInstallRollbackOnBadCert(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	tlsCheckUser(t, db)
	m := testMySQLCA(t)
	dir := mysql.TLSDir(inst.Layout())

	// On a server still serving its own automatic certificate, a failed
	// install puts the original settings back.
	autoNotAfter := statusValue(t, db, "Ssl_server_not_after")
	certPEM, _, _ := requestCert(t, inst, m, "127.0.0.1")
	r := dispatch(t, inst.Host(), "mysql.tlsInstall",
		proto.TLSInstallParams{CertPEM: string(certPEM), CAPEM: string(m.CAPEM()), VerifyHost: "db9.example"})
	if r.OK || !strings.Contains(r.Error.Message, "db9.example") {
		t.Fatalf("install with a name the certificate lacks = %+v", r)
	}
	if !r.Error.Unchanged {
		t.Errorf("a full rollback is not reported as unchanged: %+v", r.Error)
	}
	if got := statusValue(t, db, "Ssl_server_not_after"); got != autoNotAfter {
		t.Errorf("Ssl_server_not_after = %q, want the automatic certificate's %q", got, autoNotAfter)
	}
	if v := variable(t, db, "ssl_cert"); v != "server-cert.pem" {
		t.Errorf("ssl_cert = %q after the rollback", v)
	}
	if n := count(t, db, "SELECT COUNT(*) FROM performance_schema.persisted_variables WHERE VARIABLE_NAME LIKE 'ssl\\_%'"); n != 0 {
		t.Errorf("%d ssl_* settings persisted by a failed install", n)
	}
	if exists(filepath.Join(dir, "server.crt")) || exists(filepath.Join(dir, "server.key")) {
		t.Error("files of the failed install left in place")
	}
	// The requested key is kept for another try.
	if !exists(filepath.Join(dir, "server.key.new")) {
		t.Error("server.key.new removed by the rollback")
	}

	good := installCert(t, inst, m)
	goodCert := readFile(t, filepath.Join(dir, "server.crt"))
	goodKey := readFile(t, filepath.Join(dir, "server.key"))
	notAfter := statusValue(t, db, "Ssl_server_not_after")

	// A certificate for another key is refused before anything changes.
	decode[proto.TLSRequestResult](t, dispatch(t, inst.Host(), "mysql.tlsRequest", struct{}{}))
	r = dispatch(t, inst.Host(), "mysql.tlsInstall",
		proto.TLSInstallParams{CertPEM: string(otherKeyCert(t, m)), CAPEM: string(m.CAPEM()), VerifyHost: "127.0.0.1"})
	if r.OK || !strings.Contains(r.Error.Message, "kunci") {
		t.Errorf("install of a certificate for another key = %+v", r)
	} else if !r.Error.Unchanged {
		t.Errorf("a refusal before anything is written = %+v", r.Error)
	}

	// A certificate that fails the check after the reload is rolled back:
	// the old files return and MySQL serves the old certificate again.
	certPEM, _, _ = requestCert(t, inst, m, "127.0.0.1")
	r = dispatch(t, inst.Host(), "mysql.tlsInstall",
		proto.TLSInstallParams{CertPEM: string(certPEM), CAPEM: string(m.CAPEM()), VerifyHost: "db9.example"})
	if r.OK {
		t.Fatal("install with a name the certificate lacks succeeded")
	}
	if strings.Contains(r.Error.Message, "PRIVATE") {
		t.Errorf("error carries key material: %s", r.Error.Message)
	}
	if !bytes.Equal(readFile(t, filepath.Join(dir, "server.crt")), goodCert) ||
		!bytes.Equal(readFile(t, filepath.Join(dir, "server.key")), goodKey) {
		t.Error("previous certificate or key not restored")
	}
	if got := statusValue(t, db, "Ssl_server_not_after"); got != notAfter {
		t.Errorf("Ssl_server_not_after = %q, want the previous %q", got, notAfter)
	}
	if got, err := verifiedConn(t, inst, m.CAPEM()); err != nil || got != strings.TrimLeft(good.Serial, "0") {
		t.Errorf("after the rollback the server presents %s (%v), want %s", got, err, good.Serial)
	}
}

// TestTLSInstallRefusesClientCertAccounts (I7): accounts that log in with
// client certificates are checked against ssl_ca; an install that would
// replace it is refused, naming them, before anything changes. With the
// panel's CA already in place (an earlier install) a renewal goes on.
func TestTLSInstallRefusesClientCertAccounts(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	tlsCheckUser(t, db)
	m := testMySQLCA(t)
	if _, err := db.Exec("CREATE USER 'aplikasi'@'%' IDENTIFIED BY 'Rahasia-123' REQUIRE X509"); err != nil {
		t.Fatal(err)
	}
	execAll(t, db, "CREATE USER 'o''brien'@'%' IDENTIFIED BY 'Rahasia-123' REQUIRE ISSUER '/CN=lama'")
	before := variable(t, db, "ssl_ca")
	certPEM, _, _ := requestCert(t, inst, m, "127.0.0.1")
	r := dispatch(t, inst.Host(), "mysql.tlsInstall",
		proto.TLSInstallParams{CertPEM: string(certPEM), CAPEM: string(m.CAPEM()), VerifyHost: "127.0.0.1"})
	if r.OK || !strings.Contains(r.Error.Message, `akun aplikasi@%, o\x27brien@% memakai sertifikat klien`) {
		t.Fatalf("install with a REQUIRE X509 account = %+v", r)
	}
	if got := variable(t, db, "ssl_ca"); got != before {
		t.Fatalf("ssl_ca = %q after the refusal, want %q", got, before)
	}
	if exists(filepath.Join(mysql.TLSDir(inst.Layout()), "server.crt")) {
		t.Fatal("certificate installed despite the refusal")
	}
	// Without the account the install goes on; with the panel's CA as
	// ssl_ca an account with REQUIRE SUBJECT no longer stops a renewal.
	execAll(t, db, "DROP USER 'aplikasi'@'%', 'o''brien'@'%'")
	r = dispatch(t, inst.Host(), "mysql.tlsInstall",
		proto.TLSInstallParams{CertPEM: string(certPEM), CAPEM: string(m.CAPEM()), VerifyHost: "127.0.0.1"})
	if !r.OK {
		t.Fatalf("install = %+v", r.Error)
	}
	if _, err := db.Exec("CREATE USER 'aplikasi'@'%' IDENTIFIED BY 'Rahasia-123' REQUIRE SUBJECT '/CN=aplikasi'"); err != nil {
		t.Fatal(err)
	}
	installCert(t, inst, m)
}

func TestTLSInstallRejectsBadParams(t *testing.T) {
	m := testMySQLCA(t)
	certPEM := otherKeyCert(t, m)
	ok := proto.TLSInstallParams{CertPEM: string(certPEM), CAPEM: string(m.CAPEM()), VerifyHost: "db1.example"}
	with := func(f func(p *proto.TLSInstallParams)) proto.TLSInstallParams { p := ok; f(&p); return p }
	for name, p := range map[string]proto.TLSInstallParams{
		"no cert":        with(func(p *proto.TLSInstallParams) { p.CertPEM = "" }),
		"cert not PEM":   with(func(p *proto.TLSInstallParams) { p.CertPEM = "x" }),
		"two certs":      with(func(p *proto.TLSInstallParams) { p.CertPEM += string(certPEM) }),
		"CA as cert":     with(func(p *proto.TLSInstallParams) { p.CertPEM = string(m.CAPEM()) }),
		"leaf as CA":     with(func(p *proto.TLSInstallParams) { p.CAPEM = string(certPEM) }),
		"other CA":       with(func(p *proto.TLSInstallParams) { p.CAPEM = string(testMySQLCA(t).CAPEM()) }),
		"no verify host": with(func(p *proto.TLSInstallParams) { p.VerifyHost = "" }),
		"bad host":       with(func(p *proto.TLSInstallParams) { p.VerifyHost = "db1'x" }),
	} {
		r := dispatch(t, nil, "mysql.tlsInstall", p)
		if r.OK || r.Error.Code != proto.CodeBadParams {
			t.Errorf("%s: %+v, want bad_params", name, r)
		}
	}
	for name, p := range map[string]proto.TLSTrustParams{
		"empty":   {},
		"leaf":    {CAPEM: string(certPEM)},
		"garbage": {CAPEM: "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"},
	} {
		r := dispatch(t, nil, "mysql.tlsTrust", p)
		if r.OK || r.Error.Code != proto.CodeBadParams {
			t.Errorf("tlsTrust %s: %+v, want bad_params", name, r)
		}
	}
}

func TestTLSTrustWritesOnlyCA(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	m := testMySQLCA(t)
	dir := mysql.TLSDir(inst.Layout())
	dataDir, err := os.Stat(inst.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // idempotent
		res := decode[proto.TLSTrustResult](t, dispatch(t, inst.Host(), "mysql.tlsTrust", proto.TLSTrustParams{CAPEM: string(m.CAPEM())}))
		if res.CAPath != filepath.Join(dir, "mysql-ca.crt") {
			t.Errorf("CAPath = %s", res.CAPath)
		}
		if got := readFile(t, res.CAPath); !bytes.Equal(got, m.CAPEM()) {
			t.Errorf("mysql-ca.crt = %q", got)
		}
		wantMode(t, dir, 0o700, dataDir)
		wantMode(t, res.CAPath, 0o600, dataDir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("dbpanel-tls holds %d entries, want only mysql-ca.crt", len(entries))
	}
	if v := variable(t, rootDB(t, inst), "ssl_ca"); v == filepath.Join(dir, "mysql-ca.crt") {
		t.Error("tlsTrust changed ssl_ca")
	}
}

// TestTLSCommandsAllowedForEveryRole: the TLS commands pass the pins of
// every role.
func TestTLSCommandsAllowedForEveryRole(t *testing.T) {
	m := testMySQLCA(t)
	install := proto.TLSInstallParams{CertPEM: string(otherKeyCert(t, m)), CAPEM: string(m.CAPEM()), VerifyHost: "127.0.0.1"}
	for _, role := range []string{"master", "replica", "unassigned"} {
		source := ""
		if role == "replica" {
			source = "10.0.0.5:3306"
		}
		rig := newPinRig(t, nil, pinDir(t, role, source))
		wantPastPins(t, role+" tlsRequest", rig.dispatch("mysql.tlsRequest", struct{}{}))
		wantPastPins(t, role+" tlsInstall", rig.dispatch("mysql.tlsInstall", install))
		wantPastPins(t, role+" tlsTrust", rig.dispatch("mysql.tlsTrust", proto.TLSTrustParams{CAPEM: string(m.CAPEM())}))
	}
}

// TestTLSInstallRefusesSerialMismatch (SEC-63c): the install reports
// success, and the serial the panel records, only when the certificate
// MySQL serves on a fresh connection has the serial of the certificate the
// panel sent; another serial, or other bytes under the same serial, fail
// the install with a message naming both serials.
func TestTLSInstallRefusesSerialMismatch(t *testing.T) {
	m := testMySQLCA(t)
	parse := func(certPEM []byte) *x509.Certificate {
		t.Helper()
		block, _ := pem.Decode(certPEM)
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	sent, other := parse(otherKeyCert(t, m)), parse(otherKeyCert(t, m))
	if serial, err := mysql.MatchServedCert([]*x509.Certificate{sent}, sent); err != nil || serial != fmt.Sprintf("%032x", sent.SerialNumber) {
		t.Fatalf("the sent certificate served: %q, %v", serial, err)
	}
	_, err := mysql.MatchServedCert([]*x509.Certificate{other}, sent)
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%032x", other.SerialNumber)) ||
		!strings.Contains(err.Error(), fmt.Sprintf("%032x", sent.SerialNumber)) {
		t.Fatalf("another serial served: %v", err)
	}
	// The same serial on other bytes (a forged certificate) is no match.
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: sent.SerialNumber,
		Subject: sent.Subject, NotBefore: sent.NotBefore, NotAfter: sent.NotAfter}, &x509.Certificate{SerialNumber: sent.SerialNumber,
		Subject: sent.Subject, NotBefore: sent.NotBefore, NotAfter: sent.NotAfter}, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	forged, _ := x509.ParseCertificate(der)
	if _, err := mysql.MatchServedCert([]*x509.Certificate{forged}, sent); err == nil {
		t.Fatal("a certificate with the same serial but other bytes was accepted")
	}
	if _, err := mysql.MatchServedCert(nil, sent); err == nil {
		t.Fatal("no certificate served was accepted")
	}
}

// snapshotTLS is every file of the TLS directory (name, content, mtime) and
// MySQL's three TLS variables.
func snapshotTLS(t *testing.T, inst *testmysql.Instance, db *sql.DB) string {
	t.Helper()
	dir := mysql.TLSDir(inst.Layout())
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, e := range entries {
		fi, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "%s %v %v %x\n", e.Name(), fi.Mode(), fi.ModTime().UnixNano(), readFile(t, filepath.Join(dir, e.Name())))
	}
	for _, v := range []string{"ssl_ca", "ssl_cert", "ssl_key"} {
		fmt.Fprintf(&b, "%s=%s\n", v, variable(t, db, v))
	}
	return b.String()
}

// TestTLSInstallCheckOnly: check_only writes nothing and answers the serial
// MySQL serves, proved against the installed files; anything else in place
// is an error.
func TestTLSInstallCheckOnly(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	m := testMySQLCA(t)
	check := func() proto.Response {
		return dispatch(t, inst.Host(), "mysql.tlsInstall", proto.TLSInstallParams{CheckOnly: true, VerifyHost: "127.0.0.1"})
	}
	if r := check(); r.OK {
		t.Fatal("check_only with no certificate installed answered OK")
	}
	if exists(mysql.TLSDir(inst.Layout())) {
		t.Fatal("check_only created the TLS directory")
	}
	installed := installCert(t, inst, m)
	inst.Restart(t)
	db = rootDB(t, inst)
	before := snapshotTLS(t, inst, db)
	got := decode[proto.TLSInstallResult](t, check())
	if got.Serial != installed.Serial || !got.NotAfter.Equal(installed.NotAfter) {
		t.Errorf("check = %+v, want serial %s", got, installed.Serial)
	}
	if after := snapshotTLS(t, inst, db); after != before {
		t.Errorf("check_only changed something:\n%s\nwas\n%s", after, before)
	}

	dir := mysql.TLSDir(inst.Layout())
	wantRefused := func(what, words string) {
		t.Helper()
		before := snapshotTLS(t, inst, db)
		if r := check(); r.OK {
			t.Errorf("%s: check_only answered %s", what, r.Result)
		} else if !strings.Contains(r.Error.Message, words) {
			t.Errorf("%s: %q lacks %q", what, r.Error.Message, words)
		}
		if after := snapshotTLS(t, inst, db); after != before {
			t.Errorf("%s: check_only changed something", what)
		}
	}
	// Another certificate in the installed file than MySQL serves.
	cert, key := readFile(t, filepath.Join(dir, "server.crt")), readFile(t, filepath.Join(dir, "server.key"))
	if err := os.WriteFile(filepath.Join(dir, "server.crt"), otherKeyCert(t, m), 0o600); err != nil {
		t.Fatal(err)
	}
	wantRefused("another server.crt", "tidak cocok dengan sertifikat terpasang")
	// Another key in place.
	if err := os.WriteFile(filepath.Join(dir, "server.crt"), cert, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "server.key"), []byte("bukan kunci"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantRefused("another server.key", "tidak cocok dengan sertifikat terpasang")
	if err := os.WriteFile(filepath.Join(dir, "server.key"), key, 0o600); err != nil {
		t.Fatal(err)
	}
	// MySQL's settings point elsewhere (the same certificate).
	other := filepath.Join(inst.DataDir, "salinan.crt")
	if err := os.WriteFile(other, cert, 0o644); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(inst.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	st := fi.Sys().(*syscall.Stat_t)
	if err := os.Chown(other, int(st.Uid), int(st.Gid)); err != nil {
		t.Fatal(err)
	}
	execAll(t, db, "SET GLOBAL ssl_cert = '"+other+"'")
	wantRefused("ssl_cert elsewhere", "tidak menunjuk ke berkas di "+dir)
	execAll(t, db, "SET GLOBAL ssl_cert = '"+filepath.Join(dir, "server.crt")+"'")
	// A newer certificate and its key in the files, the old one still served:
	// the words are about the installed file, nothing having been sent.
	newer, _, _ := requestCert(t, inst, m, "127.0.0.1")
	newKey := readFile(t, filepath.Join(dir, "server.key.new"))
	for name, data := range map[string][]byte{"server.crt": newer, "server.key": newKey} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(filepath.Join(dir, name), int(st.Uid), int(st.Gid)); err != nil {
			t.Fatal(err)
		}
	}
	wantRefused("another certificate served", "yang terpasang di server ini")
}

// REQUIRE CIPHER alone still asks for a client certificate, checked against
// ssl_ca (U-15): the panel's CA cuts such an account off, so the install
// lists it like REQUIRE X509, ISSUER and SUBJECT.
func TestRequireCipherAccountsAcrossInstall(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	// MySQL's own client certificate, signed by the ssl_ca in place now.
	cert, err := tls.X509KeyPair(readFile(t, filepath.Join(inst.DataDir, "client-cert.pem")),
		readFile(t, filepath.Join(inst.DataDir, "client-key.pem")))
	if err != nil {
		t.Fatal(err)
	}
	// login connects over TLS, with or without that certificate, and
	// returns the cipher used.
	login := func(user string, withCert bool) (string, error) {
		t.Helper()
		c := drv.NewConfig()
		c.User, c.Passwd = user, "Rahasia-123"
		c.Net, c.Addr = "tcp", "127.0.0.1:"+strconv.Itoa(inst.Port)
		c.Timeout = 5 * time.Second
		c.TLS = &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13}
		if withCert {
			c.TLS.Certificates = []tls.Certificate{cert}
		}
		conn, err := drv.NewConnector(c)
		if err != nil {
			t.Fatal(err)
		}
		udb := sql.OpenDB(conn)
		defer udb.Close()
		var name, cipher string
		err = udb.QueryRow("SHOW SESSION STATUS LIKE 'Ssl_cipher'").Scan(&name, &cipher)
		return cipher, err
	}
	execAll(t, db, "CREATE USER 'probe'@'%' IDENTIFIED BY 'Rahasia-123' REQUIRE SSL")
	cipher, err := login("probe", false)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	execAll(t, db, "CREATE USER 'sandi'@'%' IDENTIFIED BY 'Rahasia-123' REQUIRE CIPHER '"+cipher+"'")
	var sslType, issuer, subject string
	if err := db.QueryRow("SELECT ssl_type, x509_issuer, x509_subject FROM mysql.user WHERE user = 'sandi'").
		Scan(&sslType, &issuer, &subject); err != nil {
		t.Fatal(err)
	}
	t.Logf("cipher %s: ssl_type %s issuer %q subject %q", cipher, sslType, issuer, subject)
	measure := func(when string) (without, with error) {
		_, without = login("sandi", false)
		_, with = login("sandi", true)
		_, probe := login("probe", false)
		t.Logf("%s the panel's CA: without a certificate %v; with the old CA's certificate %v; REQUIRE SSL account %v",
			when, without, with, probe)
		if probe != nil {
			t.Errorf("%s: REQUIRE SSL account: %v", when, probe)
		}
		return without, with
	}
	if without, with := measure("before"); without == nil || with != nil {
		t.Fatalf("before: without = %v, with = %v", without, with)
	}
	if got := callPreflight(t, inst.Host(), proto.PreflightParams{Role: "master"}).ClientCertRefusal; !strings.Contains(got, "akun sandi@% "+proto.PhraseClientCertAccounts) {
		t.Errorf("refusal = %q, want the cipher account listed", got)
	}
	// The install would refuse; with the account out of the way it goes in,
	// and the account is put back to see what it does under the panel's CA.
	execAll(t, db, "ALTER USER 'sandi'@'%' REQUIRE SSL")
	installCert(t, inst, testMySQLCA(t))
	execAll(t, db, "ALTER USER 'sandi'@'%' REQUIRE CIPHER '"+cipher+"'")
	if without, with := measure("after"); without == nil || with == nil {
		t.Errorf("after: without = %v, with = %v; want both refused", without, with)
	}
}

type dataDirHost struct {
	mysql.Host
	l mysql.Layout
}

func (h dataDirHost) Layout() mysql.Layout { return h.l }

// A failed check_only is logged on the agent, as a failed install is.
func TestTLSCheckOnlyFailureLogged(t *testing.T) {
	var log bytes.Buffer
	reg := commands.NewRegistry()
	(&mysql.Driver{Host: dataDirHost{l: mysql.Layout{DataDir: t.TempDir()}},
		Logger: slog.New(slog.NewTextHandler(&log, nil))}).Register(reg)
	r := reg.Dispatch(context.Background(), proto.Request{ID: "1", Cmd: "mysql.tlsInstall",
		Params: []byte(`{"check_only":true,"verify_host":"127.0.0.1"}`)})
	const absent = "berkas sertifikat MySQL panel tidak ada di server ini"
	if r.OK || r.Error.Message != absent {
		t.Errorf("check_only = %+v", r)
	}
	if got := log.String(); !strings.Contains(got, "mysql tls check failed") || !strings.Contains(got, absent) {
		t.Errorf("agent log = %q", got)
	}
}
