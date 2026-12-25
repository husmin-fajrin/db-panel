package mysql_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/pem"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/panel/ca"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const (
	slCheckPass = "sandi-cek-rahasia"
	slTestPass  = "sandi-uji-rahasia"
)

func wantNoSecrets(t *testing.T, what, s string) {
	t.Helper()
	for _, secret := range []string{slCheckPass, slTestPass} {
		if strings.Contains(s, secret) {
			t.Errorf("%s carries a password: %q", what, s)
		}
	}
}

// slSource is a source with a certificate of m for hostIP and 127.0.0.1 and
// the accounts cek (the check login) and uji (the second one). It does not
// look names up, so USER() says an address whatever names this machine has.
func slSource(t *testing.T) (inst *testmysql.Instance, m *ca.MySQLCA, hostIP string) {
	t.Helper()
	hostIP = testmysql.HostIP(t)
	inst = testmysql.Start(t, testmysql.Options{BindHostIP: true, ExtraArgs: []string{"--skip-name-resolve=ON"}})
	m = testMySQLCA(t)
	certPEM, _, _ := requestCert(t, inst, m, hostIP, "127.0.0.1")
	decode[proto.TLSInstallResult](t, dispatch(t, inst.Host(), "mysql.tlsInstall",
		proto.TLSInstallParams{CertPEM: string(certPEM), CAPEM: string(m.CAPEM()), VerifyHost: "127.0.0.1"}))
	execAll(t, rootDB(t, inst),
		"CREATE USER 'cek'@'%' IDENTIFIED BY '"+slCheckPass+"' REQUIRE SSL",
		"CREATE USER 'uji'@'%' IDENTIFIED BY '"+slTestPass+"' REQUIRE SSL",
		"CREATE USER 'lain'@'192.0.2.10' IDENTIFIED BY '"+slTestPass+"' REQUIRE SSL")
	return inst, m, hostIP
}

// slLogin sends mysql.testSourceLogin to a driver that has no MySQL.
func slLogin(t *testing.T, p proto.TestSourceLoginParams) proto.Response {
	t.Helper()
	return newPinRig(t, nil, pinDir(t, "replica", net.JoinHostPort(p.Source.Host, strconv.Itoa(p.Source.Port)))).
		dispatch("mysql.testSourceLogin", p)
}

func slParams(host string, port int, caPEM []byte) proto.TestSourceLoginParams {
	p := loginParams(port, string(caPEM))
	p.Source.Host = host
	return p
}

func slServerUUID(t *testing.T, inst *testmysql.Instance) string {
	t.Helper()
	var u string
	if err := rootDB(t, inst).QueryRow("SELECT @@global.server_uuid").Scan(&u); err != nil {
		t.Fatal(err)
	}
	return u
}

func TestSourceLoginReportsAddresses(t *testing.T) {
	inst, m, hostIP := slSource(t)
	res := decode[proto.TestSourceLoginResult](t, slLogin(t, slParams(hostIP, inst.Port, m.CAPEM())))
	want := proto.TestSourceLoginResult{LocalAddr: hostIP, SeenHost: hostIP, ServerUUID: slServerUUID(t, inst)}
	if res != want {
		t.Errorf("result = %+v, want %+v", res, want)
	}
}

func TestSourceLoginTestsAccount(t *testing.T) {
	inst, m, hostIP := slSource(t)
	p := slParams(hostIP, inst.Port, m.CAPEM())

	p.TestUser, p.TestPassword = "uji", slTestPass
	if res := decode[proto.TestSourceLoginResult](t, slLogin(t, p)); !res.TestOK || res.TestErrno != 0 || res.TestError != "" {
		t.Errorf("right account: %+v, want test_ok", res)
	}

	p.TestUser = "lain"
	res := decode[proto.TestSourceLoginResult](t, slLogin(t, p))
	if res.TestOK || res.TestErrno != 1045 || res.TestError == "" || res.SeenHost != hostIP {
		t.Errorf("account of another address: %+v, want test_ok false with errno 1045", res)
	}
	wantNoSecrets(t, "test_error", res.TestError)

	// The check login failing is the command's error.
	p.Source.Password = slTestPass
	resp := slLogin(t, p)
	wantRefused(t, "wrong check password", resp, net.JoinHostPort(hostIP, strconv.Itoa(inst.Port)), "galat MySQL 1045")
	if resp.Error != nil {
		wantNoSecrets(t, "error", resp.Error.Message)
	}
}

// TestSourceLoginWithoutLocalMySQL: the command needs no MySQL on this
// server, and writes nothing to the source.
func TestSourceLoginWithoutLocalMySQL(t *testing.T) {
	inst, m, _ := slSource(t)
	db := rootDB(t, inst)
	gtid := func() (s string) {
		if err := db.QueryRow("SELECT @@global.gtid_executed").Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := gtid()
	res := decode[proto.TestSourceLoginResult](t, slLogin(t, slParams("127.0.0.1", inst.Port, m.CAPEM())))
	if res.LocalAddr != "127.0.0.1" || res.SeenHost != "127.0.0.1" || res.ServerUUID == "" {
		t.Errorf("result = %+v", res)
	}
	if after := gtid(); after != before {
		t.Errorf("gtid_executed went from %q to %q: the command wrote on the source", before, after)
	}
}

func TestSourceLoginNeedsCA(t *testing.T) {
	const p529 = "perintah mysql.testSourceLogin ditolak: sertifikat MySQL server sumber wajib diperiksa, dan permintaan ini tidak memintanya; tidak ada yang diubah. Perbarui panel ke versi yang sama dengan agent ini, lalu ulangi"
	port, dials := dialCounter(t)
	for _, verify := range []bool{false, true} {
		p := loginParams(port, "")
		p.Source.Verify, p.Source.SSLCA = verify, "/etc/dbpanel/ca.pem"
		resp := slLogin(t, p)
		if resp.OK || resp.Error == nil || resp.Error.Code != proto.CodeBadParams || resp.Error.Message != p529 {
			t.Errorf("verify %v: %+v, want %q", verify, resp.Error, p529)
		}
	}
	time.Sleep(200 * time.Millisecond)
	if n := dials.Load(); n != 0 {
		t.Errorf("%d connections before the refusal, want none", n)
	}

	// With the CA in ca_pem, Verify and SSLCA are not read; the connection is
	// verified all the same.
	inst, m, _ := slSource(t)
	other := testMySQLCA(t)
	for _, c := range []struct {
		verify bool
		sslCA  string
	}{{false, ""}, {true, ""}, {false, "tidak/absolut"}, {true, "/tidak/ada.pem"}} {
		p := slParams("127.0.0.1", inst.Port, m.CAPEM())
		p.Source.Verify, p.Source.SSLCA = c.verify, c.sslCA
		decode[proto.TestSourceLoginResult](t, slLogin(t, p))
		p.CAPEM = string(other.CAPEM())
		wantRefused(t, "another CA", slLogin(t, p), "sertifikat TLS ditolak")
	}
}

// slSeen is what one connection through slProxy showed.
type slSeen struct {
	handshake error  // the proxy's TLS handshake with the client
	plain     []byte // what the client sent inside TLS
	raw       []byte // every byte the client sent
}

// slProxy stands between the command and the source: it passes the source's
// greeting on, ends TLS with its own certificate (certs[n] for the n-th
// connection, the last one after that) and passes the plaintext on over its
// own TLS connection to the source. So it sees a login packet whenever the
// client sends one.
type slProxy struct {
	port     int
	upstream string
	certs    []tls.Certificate
	noTLS    bool   // the greeting says the server has no TLS
	echoFrom int    // from this connection on (1-based), answer the login with echo
	echo     string // the text of that error packet
	mu       sync.Mutex
	n        int
	seen     chan slSeen
}

func slStartProxy(t *testing.T, p *slProxy) *slProxy {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	p.port = l.Addr().(*net.TCPAddr).Port
	p.seen = make(chan slSeen, 16)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			p.mu.Lock()
			p.n++
			n := p.n
			p.mu.Unlock()
			go p.serve(c, n)
		}
	}()
	return p
}

type slRecorder struct {
	net.Conn
	mu  sync.Mutex
	raw bytes.Buffer
}

func (r *slRecorder) Read(b []byte) (int, error) {
	n, err := r.Conn.Read(b)
	r.mu.Lock()
	r.raw.Write(b[:n])
	r.mu.Unlock()
	return n, err
}

func slPacket(r io.Reader) ([]byte, error) {
	h := make([]byte, 4)
	if _, err := io.ReadFull(r, h); err != nil {
		return nil, err
	}
	body := make([]byte, int(h[0])|int(h[1])<<8|int(h[2])<<16)
	_, err := io.ReadFull(r, body)
	return append(h, body...), err
}

func (p *slProxy) serve(client net.Conn, n int) {
	defer client.Close()
	client.SetDeadline(time.Now().Add(30 * time.Second))
	rec := &slRecorder{Conn: client}
	var seen slSeen
	defer func() {
		rec.mu.Lock()
		seen.raw = append([]byte(nil), rec.raw.Bytes()...)
		rec.mu.Unlock()
		p.seen <- seen
	}()
	up, err := net.Dial("tcp", p.upstream)
	if err != nil {
		return
	}
	defer up.Close()
	up.SetDeadline(time.Now().Add(30 * time.Second))
	greet, err := slPacket(up)
	if err != nil {
		return
	}
	if p.noTLS {
		// header, protocol, version NUL, thread id, 8 bytes of auth data,
		// filler, then the low capability flags.
		i := 5 + bytes.IndexByte(greet[5:], 0) + 1 + 4 + 8 + 1
		binary.LittleEndian.PutUint16(greet[i:], binary.LittleEndian.Uint16(greet[i:])&^0x0800)
		client.Write(greet)
		io.Copy(io.Discard, rec)
		return
	}
	client.Write(greet)
	sslRequest, err := slPacket(rec)
	if err != nil {
		return
	}
	cert := p.certs[min(n, len(p.certs))-1]
	server := tls.Server(rec, &tls.Config{Certificates: []tls.Certificate{cert}})
	if seen.handshake = server.Handshake(); seen.handshake != nil {
		io.Copy(io.Discard, rec)
		return
	}
	login, err := slPacket(server)
	seen.plain = login
	if err != nil {
		return
	}
	if p.echoFrom > 0 && n >= p.echoFrom {
		body := append([]byte{0xff, 0x15, 0x04}, "#28000"+p.echo...)
		server.Write(append([]byte{byte(len(body)), byte(len(body) >> 8), byte(len(body) >> 16), login[3] + 1}, body...))
		return
	}
	up.Write(sslRequest)
	upTLS := tls.Client(up, &tls.Config{InsecureSkipVerify: true})
	if _, err := upTLS.Write(login); err != nil {
		return
	}
	go func() {
		io.Copy(server, upTLS)
		client.Close()
	}()
	io.Copy(upTLS, server)
}

func (p *slProxy) next(t *testing.T) slSeen {
	t.Helper()
	select {
	case s := <-p.seen:
		return s
	case <-time.After(40 * time.Second):
		t.Fatal("the proxy saw no connection end")
		return slSeen{}
	}
}

// wantNoLogin fails when the client sent anything that could hold a login:
// after the SSL request (36 bytes, no account in it) only TLS records, none
// of encrypted data larger than an alert, and a handshake that failed.
func wantNoLogin(t *testing.T, what string, s slSeen) {
	t.Helper()
	if s.handshake == nil {
		t.Errorf("%s: the TLS handshake succeeded", what)
	}
	if len(s.plain) != 0 {
		t.Errorf("%s: %d bytes of login sent", what, len(s.plain))
	}
	if len(s.raw) < 36 {
		t.Errorf("%s: the client sent %d bytes, not even an SSL request", what, len(s.raw))
		return
	}
	for rest := s.raw[36:]; len(rest) > 0; {
		if len(rest) < 5 || rest[0] < 20 || rest[0] > 23 || rest[1] != 3 {
			t.Errorf("%s: bytes outside TLS after the SSL request: %x", what, rest)
			return
		}
		size := int(rest[3])<<8 | int(rest[4])
		// A TLS 1.3 alert is 19 bytes of encrypted data; the client's
		// Finished, without which no data can follow, is over 50.
		if rest[0] == 23 && size > 24 {
			t.Errorf("%s: %d bytes of encrypted data sent", what, size)
		}
		rest = rest[min(5+size, len(rest)):]
	}
}

// slCert is a server certificate signed by m for host.
func slCert(t *testing.T, m *ca.MySQLCA, host string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "proxy"}}, key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM, _, _, err := m.IssueMySQLCert(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csr}), 9, []string{host})
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(certPEM)
	return tls.Certificate{Certificate: [][]byte{block.Bytes}, PrivateKey: key}
}

func TestSourceLoginRefusesWrongCertificate(t *testing.T) {
	inst, m, _ := slSource(t)
	upstream := "127.0.0.1:" + strconv.Itoa(inst.Port)
	good := slCert(t, m, "127.0.0.1")
	otherCA := slCert(t, testMySQLCA(t), "127.0.0.1")
	otherHost := slCert(t, m, "db-lain.invalid")
	start := func(p *slProxy) *slProxy {
		p.upstream = upstream
		return slStartProxy(t, p)
	}

	// The control: with a good certificate the proxy does see a login.
	p := start(&slProxy{certs: []tls.Certificate{good}})
	decode[proto.TestSourceLoginResult](t, slLogin(t, slParams("127.0.0.1", p.port, m.CAPEM())))
	if s := p.next(t); s.handshake != nil || !bytes.Contains(s.plain, []byte("cek")) {
		t.Fatalf("control: handshake %v, %d bytes of login: the proxy cannot see a login", s.handshake, len(s.plain))
	}

	for name, cert := range map[string]tls.Certificate{"another CA": otherCA, "another host name": otherHost} {
		p := start(&slProxy{certs: []tls.Certificate{cert}})
		params := slParams("127.0.0.1", p.port, m.CAPEM())
		params.TestUser, params.TestPassword = "uji", slTestPass
		resp := slLogin(t, params)
		wantRefused(t, name, resp, "127.0.0.1:"+strconv.Itoa(p.port), "sertifikat TLS ditolak")
		if resp.Error != nil {
			wantNoSecrets(t, name, resp.Error.Message)
		}
		wantNoLogin(t, name, p.next(t))

		// The second connection is verified on its own.
		p = start(&slProxy{certs: []tls.Certificate{good, cert}})
		params.Source.Port = p.port
		res := decode[proto.TestSourceLoginResult](t, slLogin(t, params))
		if res.TestOK || res.TestErrno != 0 || !strings.Contains(res.TestError, "sertifikat TLS ditolak") {
			t.Errorf("%s on the second login: %+v", name, res)
		}
		if s := p.next(t); s.handshake == nil { // either order
			wantNoLogin(t, name+" (second)", p.next(t))
		} else {
			wantNoLogin(t, name+" (second)", s)
			p.next(t)
		}
	}

	// A server that offers no TLS gets nothing at all.
	p = start(&slProxy{noTLS: true})
	wantRefused(t, "no TLS", slLogin(t, slParams("127.0.0.1", p.port, m.CAPEM())), "127.0.0.1:"+strconv.Itoa(p.port))
	if s := p.next(t); len(s.raw) != 0 {
		t.Errorf("no TLS: the client sent %d bytes: %x", len(s.raw), s.raw)
	}

	// A source that says the passwords back in its error text.
	echo := "Access denied " + slCheckPass + " " + slTestPass + " " + strings.Repeat("x", 100) + slTestPass + strings.Repeat("y", 150)
	p = start(&slProxy{certs: []tls.Certificate{good}, echoFrom: 2, echo: echo})
	params := slParams("127.0.0.1", p.port, m.CAPEM())
	params.TestUser, params.TestPassword = "uji", slTestPass
	res := decode[proto.TestSourceLoginResult](t, slLogin(t, params))
	if res.TestOK || res.TestErrno != 1045 || !strings.Contains(res.TestError, "Access denied") || len(res.TestError) > 300 {
		t.Errorf("echoing source: %+v", res)
	}
	wantNoSecrets(t, "test_error", res.TestError)
	p = start(&slProxy{certs: []tls.Certificate{good}, echoFrom: 1, echo: echo})
	resp := slLogin(t, slParams("127.0.0.1", p.port, m.CAPEM()))
	wantRefused(t, "echoing source, check login", resp, "galat MySQL 1045")
	if resp.Error != nil {
		wantNoSecrets(t, "error", resp.Error.Message)
	}
}
