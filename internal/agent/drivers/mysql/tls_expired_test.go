package mysql_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	drv "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// shortCert runs mysql.tlsRequest on inst and signs the CSR with ca for
// 127.0.0.1, valid from notBefore to notAfter (the panel's CA cannot issue a
// certificate that expires soon). It returns the certificate and its serial.
func shortCert(t *testing.T, inst *testmysql.Instance, ca *am2CA, notBefore, notAfter time.Time) (certPEM []byte, serial string) {
	t.Helper()
	req := decode[proto.TLSRequestResult](t, dispatch(t, inst.Host(), "mysql.tlsRequest", struct{}{}))
	block, _ := pem.Decode([]byte(req.CSRPEM))
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	ca.n++
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(ca.n + 1000),
		Subject: pkix.Name{CommonName: "short"}, NotBefore: notBefore, NotAfter: notAfter,
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}, ca.cert, csr.PublicKey.(*ecdsa.PublicKey), ca.key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), strconv.FormatInt(ca.n+1000, 16)
}

func installParams(certPEM []byte, ca *am2CA, verifyHost string) proto.TLSInstallParams {
	return proto.TLSInstallParams{CertPEM: string(certPEM), CAPEM: string(ca.pem), VerifyHost: verifyHost}
}

// servedNow is the serial a new TCP connection to inst is shown, without
// verification (the certificate may have expired).
func servedNow(t *testing.T, inst *testmysql.Instance) string {
	t.Helper()
	var serial string
	c := drv.NewConfig()
	c.User, c.Passwd = "tlscheck", "pw-tls"
	c.Net, c.Addr = "tcp", "127.0.0.1:"+strconv.Itoa(inst.Port)
	c.Timeout = 5 * time.Second
	c.TLS = &tls.Config{InsecureSkipVerify: true, VerifyConnection: func(cs tls.ConnectionState) error {
		serial = cs.PeerCertificates[0].SerialNumber.Text(16)
		return nil
	}}
	conn, err := drv.NewConnector(c)
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(conn)
	defer db.Close()
	if err := db.Ping(); err != nil {
		t.Fatalf("unverified TLS connection: %v", err)
	}
	return serial
}

// fileSerial is the serial of the installed server.crt.
func fileSerial(t *testing.T, inst *testmysql.Instance) string {
	t.Helper()
	block, _ := pem.Decode(readFile(t, filepath.Join(mysql.TLSDir(inst.Layout()), "server.crt")))
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return cert.SerialNumber.Text(16)
}

func restartTLS(t *testing.T, inst *testmysql.Instance, db *sql.DB) {
	t.Helper()
	db.SetMaxIdleConns(0) // close the pool's connections while the server is up
	inst.Restart(t)
}

// expiredInstalled installs a certificate that runs out, waits until it has,
// and returns its serial.
func expiredInstalled(t *testing.T, inst *testmysql.Instance, ca *am2CA) string {
	t.Helper()
	end := time.Now().Add(15 * time.Second).Truncate(time.Second)
	certPEM, serial := shortCert(t, inst, ca, time.Now().Add(-time.Hour), end)
	decode[proto.TLSInstallResult](t, dispatch(t, inst.Host(), "mysql.tlsInstall", installParams(certPEM, ca, "127.0.0.1")))
	time.Sleep(time.Until(end.Add(2 * time.Second)))
	return serial
}

// TestTLSInstallOverExpiredCert: an install that fails over an installed
// certificate that has expired leaves what MySQL serves, the files and the
// persisted settings in step. MySQL 8.0 reloads the expired one, so the
// rollback is complete there; 9.x refuses (3888), so a new certificate that
// was loaded is kept, and the same install then succeeds.
func TestTLSInstallOverExpiredCert(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	tlsCheckUser(t, db)
	ca := am2NewCA(t)
	_, series := instanceVersion(t, inst)
	old := expiredInstalled(t, inst, ca)

	// mysqld starts with a persisted expired certificate and serves it; a
	// client that does not verify gets in, one that verifies does not.
	restartTLS(t, inst, db)
	if got := servedNow(t, inst); got != old {
		t.Fatalf("after a restart with an expired certificate MySQL serves %s, want %s", got, old)
	}
	if _, err := verifiedConn(t, inst, ca.pem); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("verified connection to the expired certificate: %v", err)
	}

	// A certificate not yet valid: 9.x refuses to load it, so nothing was
	// ever unloaded and the answer must not say the return failed.
	early, _ := shortCert(t, inst, ca, time.Now().Add(time.Hour), time.Now().Add(2*time.Hour))
	r := dispatch(t, inst.Host(), "mysql.tlsInstall", installParams(early, ca, "127.0.0.1"))
	if r.OK {
		t.Fatal("install of a certificate not yet valid succeeded")
	}
	t.Logf("%s: not yet valid: %s", series, r.Error.Message)
	if strings.Contains(r.Error.Message, proto.PhraseOldCertNotBack) || strings.Contains(r.Error.Message, proto.PhraseNewCertKept) {
		t.Errorf("a certificate never loaded: %s", r.Error.Message)
	}
	if served, file := servedNow(t, inst), fileSerial(t, inst); served != old || file != old {
		t.Errorf("after it: served %s, file %s, want the old %s", served, file, old)
	}

	// A new certificate that fails the check after the reload.
	certPEM, want := shortCert(t, inst, ca, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	r = dispatch(t, inst.Host(), "mysql.tlsInstall", installParams(certPEM, ca, "db9.example"))
	if r.OK {
		t.Fatal("install with a name the certificate lacks succeeded")
	}
	t.Logf("%s: failed install: %s", series, r.Error.Message)
	served, file := servedNow(t, inst), fileSerial(t, inst)
	t.Logf("%s: old %s new %s; served %s, server.crt %s", series, old, want, served, file)
	kept := series != "8.0"
	if !kept {
		want = old
	}
	if served != want || file != want {
		t.Errorf("served %s, server.crt %s, want both %s", served, file, want)
	}
	if got := strings.Contains(r.Error.Message, proto.PhraseNewCertKept); got != kept {
		t.Errorf("says the new certificate is kept = %v, want %v: %s", got, kept, r.Error.Message)
	}
	if strings.Contains(r.Error.Message, proto.PhraseOldCertNotBack) || strings.Contains(r.Error.Message, proto.PhraseNewCertUnsaved) {
		t.Errorf("error = %s", r.Error.Message)
	}
	for name, f := range map[string]string{"ssl_ca": "mysql-ca.crt", "ssl_cert": "server.crt", "ssl_key": "server.key"} {
		var v string
		if err := db.QueryRow("SELECT VARIABLE_VALUE FROM performance_schema.persisted_variables WHERE VARIABLE_NAME = ?", name).Scan(&v); err != nil {
			t.Fatalf("persisted %s: %v", name, err)
		}
		if v != filepath.Join(mysql.TLSDir(inst.Layout()), f) {
			t.Errorf("persisted %s = %q", name, v)
		}
	}
	restartTLS(t, inst, db)
	if got := servedNow(t, inst); got != served {
		t.Errorf("a restart changed the served certificate from %s to %s", served, got)
	}

	// Ulangi: the same install again, with the key the failed one used.
	res := decode[proto.TLSInstallResult](t, dispatch(t, inst.Host(), "mysql.tlsInstall", installParams(certPEM, ca, "127.0.0.1")))
	restartTLS(t, inst, db)
	if got := servedNow(t, inst); got != strings.TrimLeft(res.Serial, "0") || got != fileSerial(t, inst) {
		t.Errorf("after the retry MySQL serves %s, want %s", got, res.Serial)
	}
	if got, err := verifiedConn(t, inst, ca.pem); err != nil {
		t.Errorf("verified connection after the retry: %s, %v", got, err)
	}
}

// TestTLSInstallOverExpiredCertUnsaved: the same failure over the
// operator's own expired certificate with the settings not savable. 9.x
// keeps the new certificate and says that a restart may bring the old one
// back; the same install again saves it.
func TestTLSInstallOverExpiredCertUnsaved(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	tlsCheckUser(t, db)
	ca := am2NewCA(t)
	_, series := instanceVersion(t, inst)
	// The operator's own certificate, persisted, which then runs out.
	end := time.Now().Add(10 * time.Second)
	own, _, err := ca.load(t, inst, db, end)
	if err != nil {
		t.Fatal(err)
	}
	execAll(t, db, "SET PERSIST ssl_ca = @@GLOBAL.ssl_ca", "SET PERSIST ssl_cert = @@GLOBAL.ssl_cert",
		"SET PERSIST ssl_key = @@GLOBAL.ssl_key")
	time.Sleep(time.Until(end.Add(2 * time.Second)))

	// SET PERSIST cannot write its file.
	block := filepath.Join(inst.DataDir, "mysqld-auto.cnf.backup")
	if err := os.Mkdir(block, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("SET PERSIST ssl_ca = @@GLOBAL.ssl_ca"); err == nil {
		t.Fatal("SET PERSIST still works; the test does not block it")
	}
	saved := savedSSL(t, db)
	certPEM, want := shortCert(t, inst, ca, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	r := dispatch(t, inst.Host(), "mysql.tlsInstall", installParams(certPEM, ca, "127.0.0.1"))
	if r.OK {
		t.Fatal("install succeeded without saving the settings")
	}
	t.Logf("%s: unsaved: %s", series, r.Error.Message)
	kept := series != "8.0"
	if !kept {
		want = own
	}
	if got := servedNow(t, inst); got != want {
		t.Errorf("served %s, want %s", got, want)
	}
	if got := strings.Contains(r.Error.Message, proto.PhraseNewCertUnsaved); got != kept {
		t.Errorf("warns about a restart = %v, want %v: %s", got, kept, r.Error.Message)
	}
	if r.Error.Unchanged == kept {
		t.Errorf("unchanged = %v with the new certificate kept = %v", r.Error.Unchanged, kept)
	}
	// "Unchanged" is what was seen: MySQL holds the operator's values again.
	if got := savedSSL(t, db); r.Error.Unchanged && !slices.Equal(got, saved) {
		t.Errorf("unchanged, but MySQL holds %v, want %v", got, saved)
	}
	if strings.Contains(r.Error.Message, proto.PhraseOldCertNotBack) {
		t.Errorf("error = %s", r.Error.Message)
	}

	// Again with the cause not fixed: a new certificate, the same failure.
	// 9.x now rolls back to the kept certificate, which is not saved either,
	// and has to say so again; so does a request for a new key that fails.
	again, _ := shortCert(t, inst, ca, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	r = dispatch(t, inst.Host(), "mysql.tlsInstall", installParams(again, ca, "127.0.0.1"))
	if r.OK {
		t.Fatal("second install succeeded without saving the settings")
	}
	t.Logf("%s: unsaved again: %s", series, r.Error.Message)
	if got := servedNow(t, inst); got != want {
		t.Errorf("served %s, want %s", got, want)
	}
	says := func(what string, r proto.Response) {
		t.Helper()
		if got := strings.Contains(r.Error.Message, proto.PhraseNewCertUnsaved); got != kept {
			t.Errorf("%s warns about a restart = %v, want %v: %s", what, got, kept, r.Error.Message)
		}
		if strings.Contains(r.Error.Message, "sertifikat lama dipakai lagi") == kept {
			t.Errorf("%s: %s", what, r.Error.Message)
		}
	}
	says("the second install", r)
	if r.Error.Unchanged == kept {
		t.Errorf("the second install: unchanged = %v, kept = %v", r.Error.Unchanged, kept)
	}
	pending := filepath.Join(mysql.TLSDir(inst.Layout()), "server.key.new")
	os.Remove(pending)
	if err := os.MkdirAll(filepath.Join(pending, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	r = dispatch(t, inst.Host(), "mysql.tlsRequest", struct{}{})
	if r.OK {
		t.Fatal("tlsRequest wrote its key over a directory")
	}
	if got := strings.Contains(r.Error.Message, proto.PhraseNewCertUnsaved); got != kept {
		t.Errorf("a failed tlsRequest warns about a restart = %v, want %v: %s", got, kept, r.Error.Message)
	}
	if err := os.RemoveAll(pending); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(block); err != nil {
		t.Fatal(err)
	}
	last, _ := shortCert(t, inst, ca, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	res := decode[proto.TLSInstallResult](t, dispatch(t, inst.Host(), "mysql.tlsInstall", installParams(last, ca, "127.0.0.1")))
	restartTLS(t, inst, db)
	if got := servedNow(t, inst); got != strings.TrimLeft(res.Serial, "0") {
		t.Errorf("after the retry and a restart MySQL serves %s, want %s", got, res.Serial)
	}
	// Saved now: a later failure has nothing to warn about.
	if err := os.Remove(pending); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(pending, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	r = dispatch(t, inst.Host(), "mysql.tlsRequest", struct{}{})
	if r.OK || strings.Contains(r.Error.Message, proto.PhraseNewCertUnsaved) {
		t.Errorf("a failure once the settings are saved = %+v", r)
	}
}

// hostWith is a Host whose admin login fails (openErr), or whose Layout
// names another data directory than the running server's (dataDir).
type hostWith struct {
	mysql.Host
	openErr error
	db      *sql.DB
	dataDir string
}

func (h hostWith) Open(ctx context.Context) (*sql.DB, error) {
	if h.openErr != nil {
		return nil, h.openErr
	}
	if h.db != nil {
		return h.db, nil
	}
	return h.Host.Open(ctx)
}

func (h hostWith) Layout() mysql.Layout {
	l := h.Host.Layout()
	if h.dataDir != "" {
		l.DataDir = h.dataDir
	}
	return l
}

// TestTLSSaveStateUnknown: whether the certificate settings are saved has
// three answers. A state that cannot be read is neither: the failure says
// that what a restart does is not known, and nothing else about it.
func TestTLSSaveStateUnknown(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	tlsCheckUser(t, db)
	ca := am2NewCA(t)
	cert, _ := shortCert(t, inst, ca, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	decode[proto.TLSInstallResult](t, dispatch(t, inst.Host(), "mysql.tlsInstall", installParams(cert, ca, "127.0.0.1")))

	// An install that cannot ask MySQL says nothing about what it holds.
	again, _ := shortCert(t, inst, ca, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	if r := dispatch(t, hostWith{Host: inst.Host(), openErr: mysql.ErrNotConnected}, "mysql.tlsInstall",
		installParams(again, ca, "127.0.0.1")); r.OK || r.Error.Unchanged {
		t.Errorf("install without an admin login = %+v", r)
	}

	// A request for a new key that fails.
	pending := filepath.Join(mysql.TLSDir(inst.Layout()), "server.key.new")
	os.Remove(pending)
	if err := os.MkdirAll(filepath.Join(pending, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	fails := func(what string, h mysql.Host, unsaved, unknown, unasked bool) {
		t.Helper()
		r := dispatch(t, h, "mysql.tlsRequest", struct{}{})
		if r.OK {
			t.Fatalf("%s: tlsRequest wrote its key over a directory", what)
		}
		m := r.Error.Message
		if strings.Contains(m, proto.PhraseNewCertUnsaved) != unsaved || strings.Contains(m, proto.PhraseCertSaveUnknown) != unknown ||
			strings.Contains(m, proto.PhraseMySQLUnasked) != unasked {
			t.Errorf("%s: want unsaved %v, unknown %v, unasked %v: %s", what, unsaved, unknown, unasked, m)
		}
	}
	fails("saved", inst.Host(), false, false, false)
	// The running server's data directory is where mysqld-auto.cnf is.
	real := inst.Layout().DataDir
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Mkdir(alias, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(alias, "dbpanel-tls", "server.key.new", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	execAll(t, db, "SET PERSIST ssl_ca = "+sqlLiteral(filepath.Join(alias, "dbpanel-tls", "mysql-ca.crt")),
		"SET PERSIST ssl_cert = "+sqlLiteral(filepath.Join(alias, "dbpanel-tls", "server.crt")),
		"SET PERSIST ssl_key = "+sqlLiteral(filepath.Join(alias, "dbpanel-tls", "server.key")))
	if _, err := os.Lstat(filepath.Join(alias, "mysqld-auto.cnf")); err == nil {
		t.Fatal("the alias has its own mysqld-auto.cnf")
	}
	pendingAlias := hostWith{Host: inst.Host(), dataDir: alias}
	if r := dispatch(t, pendingAlias, "mysql.tlsRequest", struct{}{}); r.OK ||
		strings.Contains(r.Error.Message, proto.PhraseNewCertUnsaved) || strings.Contains(r.Error.Message, proto.PhraseCertSaveUnknown) {
		t.Errorf("another data directory in the layout: %+v", r)
	}
	execAll(t, db, "SET PERSIST ssl_ca = "+sqlLiteral(filepath.Join(real, "dbpanel-tls", "mysql-ca.crt")),
		"SET PERSIST ssl_cert = "+sqlLiteral(filepath.Join(real, "dbpanel-tls", "server.crt")),
		"SET PERSIST ssl_key = "+sqlLiteral(filepath.Join(real, "dbpanel-tls", "server.key")))

	fails("no admin login", hostWith{Host: inst.Host(), openErr: mysql.ErrNotConnected}, false, false, true)
	// A refused connection: MySQL is not there to be asked.
	gone, err := sql.Open("mysql", "root@tcp(127.0.0.1:1)/")
	if err != nil {
		t.Fatal(err)
	}
	fails("connection refused", hostWith{Host: inst.Host(), db: gone}, false, false, true)

	cnf := filepath.Join(real, "mysqld-auto.cnf")
	b, err := os.ReadFile(cnf)
	if err != nil {
		t.Fatal(err)
	}
	for what, spoil := range map[string]func() error{
		"not JSON": func() error { return os.WriteFile(cnf, []byte("{"), 0o640) },
		"a symlink": func() error {
			os.Remove(cnf)
			return os.Symlink(filepath.Join(alias, "elsewhere"), cnf)
		},
		"over the cap": func() error {
			os.Remove(cnf)
			return os.WriteFile(cnf, make([]byte, 1<<20+1), 0o640)
		},
	} {
		if err := spoil(); err != nil {
			t.Fatal(err)
		}
		fails(what, inst.Host(), false, true, false)
	}
	// No file: nothing is saved.
	if err := os.Remove(cnf); err != nil {
		t.Fatal(err)
	}
	fails("no file", inst.Host(), true, false, false)
	if err := os.WriteFile(cnf, b, 0o640); err != nil {
		t.Fatal(err)
	}
}

// savedSSL are the ssl_* values MySQL holds to write with its next SET
// PERSIST.
func savedSSL(t *testing.T, db *sql.DB) []string {
	t.Helper()
	return amStrings(t, db, "SELECT CONCAT(VARIABLE_NAME, '=', VARIABLE_VALUE) FROM performance_schema.persisted_variables "+
		"WHERE VARIABLE_NAME IN ('ssl_ca', 'ssl_cert', 'ssl_key') ORDER BY VARIABLE_NAME")
}

// TestTLSFailedFirstPersistRestored: a SET PERSIST that cannot write its file
// still leaves the values in MySQL, and the next one of any variable writes
// them (measured on 8.0.46 and 9.7.4): after the rollback of a first install
// that would turn TLS off at a restart. They are taken back, and the answer
// says "unchanged" only when everything is seen to be as before.
func TestTLSFailedFirstPersistRestored(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	tlsCheckUser(t, db)
	ca := am2NewCA(t)
	before := servedNow(t, inst)
	vars := func() string {
		return variable(t, db, "ssl_ca") + " " + variable(t, db, "ssl_cert") + " " + variable(t, db, "ssl_key")
	}
	wantVars := vars()
	cnf := filepath.Join(inst.DataDir, "mysqld-auto.cnf")
	block := cnf + ".backup"
	if err := os.Mkdir(block, 0o700); err != nil {
		t.Fatal(err)
	}
	install := func() proto.Response {
		t.Helper()
		certPEM, _ := shortCert(t, inst, ca, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
		r := dispatch(t, inst.Host(), "mysql.tlsInstall", installParams(certPEM, ca, "127.0.0.1"))
		if r.OK {
			t.Fatal("install succeeded without saving the settings")
		}
		if got := savedSSL(t, db); len(got) != 0 {
			t.Errorf("MySQL still holds %v", got)
		}
		if got := vars(); got != wantVars {
			t.Errorf("ssl_* = %s, want %s", got, wantVars)
		}
		return r
	}
	if r := install(); !r.Error.Unchanged || strings.Contains(r.Error.Message, "belum terbukti kembali") {
		t.Errorf("restored = %+v", r.Error)
	}

	// A file that cannot be read: the values are taken back all the same,
	// but the disk is not seen to be as before.
	if err := os.WriteFile(cnf, []byte("{"), 0o640); err != nil {
		t.Fatal(err)
	}
	if r := install(); r.Error.Unchanged || !strings.Contains(r.Error.Message, "belum terbukti kembali seperti semula") ||
		!strings.Contains(r.Error.Message, "tekan Ulangi") {
		t.Errorf("unverifiable = %+v", r.Error)
	}
	if err := os.Remove(cnf); err != nil {
		t.Fatal(err)
	}

	// What the next SET PERSIST writes, and what a restart then serves.
	if err := os.Remove(block); err != nil {
		t.Fatal(err)
	}
	execAll(t, db, "SET PERSIST max_connections = 99")
	restartTLS(t, inst, db)
	if got := servedNow(t, inst); got != before {
		t.Errorf("after a restart MySQL serves %s, want %s", got, before)
	}
}

// TestTLSPanelPathsHeldBeforeInstall (T7 R1): MySQL already holds the panel's
// paths while others are in force (a failed install under older code left
// them), so a failed install that puts everything back as it found it has
// still not shown what a restart uses: P897, not "unchanged".
func TestTLSPanelPathsHeldBeforeInstall(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	tlsCheckUser(t, db)
	ca := am2NewCA(t)
	panelCA := filepath.Join(mysql.TLSDir(inst.Host().Layout()), "mysql-ca.crt")
	execAll(t, db, "SET PERSIST_ONLY ssl_ca = '"+panelCA+"'")
	if err := os.Mkdir(filepath.Join(inst.DataDir, "mysqld-auto.cnf.backup"), 0o700); err != nil {
		t.Fatal(err)
	}
	certPEM, _ := shortCert(t, inst, ca, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	r := dispatch(t, inst.Host(), "mysql.tlsInstall", installParams(certPEM, ca, "127.0.0.1"))
	if r.OK {
		t.Fatal("install succeeded without saving the settings")
	}
	if r.Error.Unchanged || !strings.Contains(r.Error.Message, "belum terbukti kembali seperti semula") ||
		!strings.Contains(r.Error.Message, "sudah menyimpan berkas sertifikat panel") {
		t.Errorf("error = %+v", r.Error)
	}
}
