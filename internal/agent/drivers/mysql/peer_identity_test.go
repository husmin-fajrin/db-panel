package mysql_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// testCA is a certificate authority of a test (the panel's, or a stranger's).
type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte
	pool *x509.CertPool
}

func newTestCA(t *testing.T, cn string) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &testCA{cert: cert, key: key, pool: pool, pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

// leaf issues a server certificate with the given SANs; expired makes it so.
func (ca *testCA) leaf(t *testing.T, ips []net.IP, dns []string, expired bool) (certPEM, keyPEM []byte, cert *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	notAfter := time.Now().Add(12 * time.Hour)
	if expired {
		notAfter = time.Now().Add(-time.Minute)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "peer"},
		NotBefore: time.Now().Add(-2 * time.Hour), NotAfter: notAfter, IPAddresses: ips, DNSNames: dns,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ = x509.ParseCertificate(der)
	kder, _ := x509.MarshalPKCS8PrivateKey(key)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kder}), cert
}

// resolver is a resolver of names to addresses, for a test.
func resolver(m map[string][]string) (restore func()) {
	return mysql.SetResolver(func(_ context.Context, h string) ([]net.IP, error) {
		var ips []net.IP
		for _, a := range m[h] {
			ips = append(ips, net.ParseIP(a))
		}
		if ips == nil {
			return nil, errors.New("no such host")
		}
		return ips, nil
	}, nil)
}

// TestPeerIdentityRule (R259): a peer is identified by the address dialled.
// The chain must lead to the panel's CA; the certificate must carry the
// dialled IP, or a DNS name that resolves to it. One server's certificate
// never stands in for another's.
func TestPeerIdentityRule(t *testing.T) {
	panelCA, otherCA := newTestCA(t, "panel"), newTestCA(t, "stranger")
	t.Cleanup(resolver(map[string][]string{
		"db-r2.example": {"10.9.9.7"}, // a non-loopback name that resolves to the dialled address
		"db-r3.example": {"10.9.9.8"}, // a name that resolves elsewhere
	}))
	dialled := net.ParseIP("10.9.9.7")
	cases := []struct {
		name    string
		ca      *testCA
		ips     []net.IP
		dns     []string
		expired bool
		ok      bool
	}{
		{"IP SAN equal to the dialled IP", panelCA, []net.IP{dialled}, nil, false, true},
		{"IP SAN among others", panelCA, []net.IP{net.ParseIP("10.1.1.1"), dialled}, nil, false, true},
		{"DNS SAN resolving to the dialled IP", panelCA, nil, []string{"db-r2.example"}, false, true},
		{"DNS SAN not resolving to it", panelCA, nil, []string{"db-r3.example"}, false, false},
		{"DNS SAN that does not resolve at all", panelCA, nil, []string{"gone.example"}, false, false},
		{"panel CA certificate valid for another server's IP only", panelCA, []net.IP{net.ParseIP("10.9.9.8")}, nil, false, false},
		{"wildcard SAN is never resolved", panelCA, nil, []string{"*.example"}, false, false},
		{"right IP, chain not the panel's CA", otherCA, []net.IP{dialled}, nil, false, false},
		{"right IP, expired", panelCA, []net.IP{dialled}, nil, true, false},
	}
	for _, c := range cases {
		certPEM, _, leaf := c.ca.leaf(t, c.ips, c.dns, c.expired)
		_ = certPEM
		err := mysql.PeerIdentityCheck(panelCA.pool, dialled)(tls.ConnectionState{PeerCertificates: []*x509.Certificate{leaf}})
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v, want ok=%v", c.name, err, c.ok)
		}
	}
	if err := mysql.PeerIdentityCheck(panelCA.pool, dialled)(tls.ConnectionState{}); err == nil {
		t.Error("no certificate at all was accepted")
	}
	_, _, leaf := panelCA.leaf(t, []net.IP{dialled}, nil, false)
	if err := mysql.PeerIdentityCheck(panelCA.pool, nil)(tls.ConnectionState{PeerCertificates: []*x509.Certificate{leaf}}); err == nil {
		t.Error("a certificate was accepted with no dialled address known")
	}
}

// TestRefusedSecondAddressOfCandidateName (M1): a name that resolves to the
// candidate's address and to another address: the candidate's own read does
// not hide a live replica that refuses at the other address.
func TestRefusedSecondAddressOfCandidateName(t *testing.T) {
	t.Cleanup(resolver(map[string][]string{"db-n.example": {"10.0.0.2", "10.9.9.7"}}))
	t.Cleanup(mysql.SetReadPeer(func(_ context.Context, c proto.PeerCred, _ time.Duration) mysql.PeerState {
		return mysql.PeerState{Answered: true, Cause: "galat MySQL 1045", Err: "refused"}
	}))
	cand := proto.PeerCred{Host: "10.0.0.2", Port: 3306, User: "dbpanel_cek", Password: replPassword}
	_, refused := mysql.ReadRefusedAtLock(context.Background(), cand, "10.0.0.2", 3306, []string{"db-n.example"}, nil)
	if len(refused) != 1 || refused[0].Addr != "10.9.9.7:3306" || refused[0].Host != "db-n.example" {
		t.Errorf("refused = %+v; want db-n.example refused at 10.9.9.7:3306 (not hidden by the candidate's address)", refused)
	}
}

// tlsMySQL starts a mysqld whose certificate is leafPEM/keyPEM issued by ca
// (ssl-ca names it), with the replication account.
func tlsMySQL(t *testing.T, ca *testCA, ips []net.IP, dns []string) *testmysql.Instance {
	t.Helper()
	dir, err := os.MkdirTemp("/var/tmp", "p405tls-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	os.Chmod(dir, 0o755)
	certPEM, keyPEM, _ := ca.leaf(t, ips, dns, false)
	for name, b := range map[string][]byte{"ca.pem": ca.pem, "server-cert.pem": certPEM, "server-key.pem": keyPEM} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	inst := testmysql.Start(t, testmysql.Options{ExtraArgs: []string{"--ssl-ca=" + dir + "/ca.pem", "--ssl-cert=" + dir + "/server-cert.pem", "--ssl-key=" + dir + "/server-key.pem"}})
	replUser(t, inst)
	return inst
}

// TestPeerIdentityBothPathsRealServer: a replica listed only by a name that
// resolves (a non-loopback-style name through the injected resolver) to a
// server whose certificate carries only its IP is read on both paths, the
// lock's read and the opening's readListedSign, with the same rule; a server
// whose certificate is not from the panel's CA is refused on the lock's
// read and unreadable at the opening; a read that does not ask for
// verification is not dialled on either path.
func TestPeerIdentityBothPathsRealServer(t *testing.T) {
	panelCA, otherCA := newTestCA(t, "panel"), newTestCA(t, "stranger")
	good := tlsMySQL(t, panelCA, []net.IP{net.ParseIP("127.0.0.1")}, nil)
	foreign := tlsMySQL(t, otherCA, []net.IP{net.ParseIP("127.0.0.1")}, nil)
	caDir := t.TempDir()
	caFile := filepath.Join(caDir, "panel-ca.pem")
	if err := os.WriteFile(caFile, panelCA.pem, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(resolver(map[string][]string{"db-r2.example": {"127.0.0.1"}}))
	cred := proto.PeerCred{Host: "10.0.0.2", Port: 3306, User: "dbpanel_cek", Password: replPassword, Verify: true, SSLCA: caFile}
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		inst   *testmysql.Instance
		verify bool
		ok     bool
		// refused is how many replicas the lock's read names as
		// answering and refusing.
		refused int
	}{
		{"IP-only certificate of the panel CA, listed by name", good, true, true, 0},
		{"certificate from another CA", foreign, true, false, 1},
		{"verification off", good, false, false, 0},
	} {
		c := cred
		c.Verify = tc.verify
		key := "db-r2.example:" + strconv.Itoa(tc.inst.Port)
		list, refused := mysql.ReadRefusedAtLock(ctx, c, "10.0.0.2", 3306, []string{"db-r2.example"}, []int{tc.inst.Port})
		if tc.ok != (len(list) == 1 && list[0] == key) || len(refused) != tc.refused || (tc.refused == 1 && refused[0].Host != "db-r2.example") {
			t.Errorf("%s: lock read: list = %v, refused = %+v; want ok=%v", tc.name, list, refused, tc.ok)
		}
		unreadable, _, _, _ := mysql.ReadListed(ctx, c, []string{key}, map[string]string{key: "127.0.0.1"}, "", true)
		if tc.ok != (len(unreadable) == 0) {
			t.Errorf("%s: opening read (readListed): unreadable = %v, want ok=%v", tc.name, unreadable, tc.ok)
		}
		_, _, _, _, held := mysql.ReadListedSign(ctx, c, []string{key}, map[string]string{key: "127.0.0.1"}, "", true, "dbp-test-sign")
		if held != nil {
			t.Errorf("%s: sign read: unexpected held %+v", tc.name, held)
		}
		at := c
		at.Host, at.ServerName, at.Port = "127.0.0.1", "db-r2.example", tc.inst.Port
		if st := mysql.ReadPeerSign(ctx, at, 5*time.Second, "dbp-test-sign"); tc.ok != st.Reachable {
			t.Errorf("%s: readPeerSign at the opening: Reachable=%v (%s), want %v", tc.name, st.Reachable, st.Err, tc.ok)
		}
	}
}
