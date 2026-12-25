package mysql_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// selfSignedCAPEM is a CA certificate that passes parseCA and signed nothing.
func selfSignedCAPEM() string {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test-ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		panic(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// dialCounter is a listener that counts the connections made to it and
// closes each.
func dialCounter(t *testing.T) (port int, dials *atomic.Int32) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	dials = &atomic.Int32{}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			dials.Add(1)
			c.Close()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port, dials
}

func loginParams(port int, caPEM string) proto.TestSourceLoginParams {
	return proto.TestSourceLoginParams{
		Source: proto.PeerCred{Host: "127.0.0.1", Port: port, User: "cek", Password: "sandi-cek-rahasia"},
		CAPEM:  caPEM,
	}
}

func TestSourceLoginOnQuarantinedNeedsApproval(t *testing.T) {
	port, dials := dialCounter(t)
	r := newPinRig(t, nil, pinDir(t, "quarantined", strictSource))
	resp := r.dispatch("mysql.testSourceLogin", loginParams(port, selfSignedCAPEM()))
	wantLocalRefusal(t, "testSourceLogin", resp, "mysql.testSourceLogin butuh persetujuan root di server ini")
	time.Sleep(200 * time.Millisecond)
	if n := dials.Load(); n != 0 {
		t.Errorf("%d connections made to the source, want none", n)
	}
}

// TestSourceLoginRefusesBadParams: nothing is dialed for parameters that do
// not pass, and no password is in the refusal.
func TestSourceLoginRefusesBadParams(t *testing.T) {
	port, dials := dialCounter(t)
	ca := selfSignedCAPEM()
	cases := map[string]func(p *proto.TestSourceLoginParams){
		"host":              func(p *proto.TestSourceLoginParams) { p.Source.Host = "a b" },
		"user":              func(p *proto.TestSourceLoginParams) { p.Source.User = "a'b" },
		"no password":       func(p *proto.TestSourceLoginParams) { p.Source.Password = "" },
		"bad CA":            func(p *proto.TestSourceLoginParams) { p.CAPEM = "bukan pem" },
		"test user":         func(p *proto.TestSourceLoginParams) { p.TestUser, p.TestPassword = "a'b", "sandi-uji-rahasia" },
		"test password":     func(p *proto.TestSourceLoginParams) { p.TestUser = "uji" },
		"test password ctl": func(p *proto.TestSourceLoginParams) { p.TestUser, p.TestPassword = "uji", "sandi-uji-rahasia\n" },
	}
	r := newPinRig(t, nil, pinDir(t, "replica", "127.0.0.1:"+strconv.Itoa(port)))
	for name, change := range cases {
		p := loginParams(port, ca)
		change(&p)
		resp := r.dispatch("mysql.testSourceLogin", p)
		wantRefused(t, name, resp)
		if resp.Error != nil {
			wantNoSecrets(t, name, resp.Error.Message)
		}
	}
	time.Sleep(200 * time.Millisecond)
	if n := dials.Load(); n != 0 {
		t.Errorf("%d connections made to the source, want none", n)
	}
}
