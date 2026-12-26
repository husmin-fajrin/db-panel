package mysql

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"strings"
	"sync"
)

// errPeerIdentity is the certificate failing the identity rule of
// peerIdentity. Its text is fixed: nothing a peer chose.
var errPeerIdentity = errors.New("sertifikat server tidak berlaku untuk alamat yang dihubungi")

// peerWire is what one peer connection showed on the wire: the address that
// was dialled and the first payload byte of the first packet the server sent
// (the greeting's protocol byte, or 0xff for the error packet a MySQL server
// sends instead). A packet that starts otherwise is not MySQL.
type peerWire struct {
	mu     sync.Mutex
	remote net.IP
	dialed bool   // a connection was attempted
	local  net.IP // this end of it
	seen   int    // bytes seen so far, up to the 5 that hold the header and the first payload byte
	first  byte   // the byte at offset 4, once seen
}

func (w *peerWire) setDialed() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.dialed = true
}

func (w *peerWire) wasDialed() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.dialed
}

func (w *peerWire) setRemote(a net.Addr) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if t, ok := a.(*net.TCPAddr); ok {
		w.remote = t.IP
	}
}

func (w *peerWire) remoteIP() net.IP {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.remote
}

func (w *peerWire) setLocal(a net.Addr) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if t, ok := a.(*net.TCPAddr); ok {
		w.local = t.IP
	}
}

func (w *peerWire) localIP() net.IP {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.local
}

// note records the start of what the server sent.
func (w *peerWire) note(p []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, b := range p {
		if w.seen >= 5 {
			return
		}
		if w.seen == 4 {
			w.first = b
		}
		w.seen++
	}
}

// greeted: the server sent a MySQL greeting or error packet.
func (w *peerWire) greeted() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.seen >= 5 && (w.first == mysqlProtocolV10 || w.first == mysqlErrPacket)
}

// notMySQL: the server sent a first packet that is neither.
func (w *peerWire) notMySQL() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.seen >= 5 && w.first != mysqlProtocolV10 && w.first != mysqlErrPacket
}

// peerIdentity is the one rule by which the agent verifies the certificate
// of another server it reads, for every such read (openPeerConn: the lock's
// reads, the guard's, the opening's, the quarantine's, the claim's). The
// peer is identified by the address that was dialled, not by the name it is
// listed under (spec R259): the chain must lead to the panel's CA (pool),
// and the certificate must carry the dialled IP in its IP SANs, or a DNS SAN
// that resolves forward to the dialled IP. Nothing else is accepted; in
// particular a certificate the panel issued for another server never stands
// in for this one. The returned function is a tls.Config.VerifyConnection
// for a config with InsecureSkipVerify set only because this function does
// the verification; its error fails the handshake.
func peerIdentity(pool *x509.CertPool, wire *peerWire) func(tls.ConnectionState) error {
	return func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) == 0 {
			return errPeerIdentity
		}
		inter := x509.NewCertPool()
		for _, c := range cs.PeerCertificates[1:] {
			inter.AddCert(c)
		}
		leaf := cs.PeerCertificates[0]
		// No DNSName: the name check is replaced by the address rule below.
		if _, err := leaf.Verify(x509.VerifyOptions{Roots: pool, Intermediates: inter,
			KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
			return err
		}
		ip := wire.remoteIP()
		if ip == nil {
			return errPeerIdentity
		}
		for _, a := range leaf.IPAddresses {
			if a.Equal(ip) {
				return nil
			}
		}
		for _, name := range leaf.DNSNames {
			if name == "" || strings.Contains(name, "*") {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), peerTimeout)
			ips, _ := lookupIP(ctx, name)
			cancel()
			for _, a := range ips {
				if a != nil && a.Equal(ip) {
					return nil
				}
			}
		}
		return errPeerIdentity
	}
}

// isCertError: err is a certificate or TLS failure, whose text may carry
// what the peer's certificate says (not printed in P405).
func isCertError(err error) (cert, tlsFail bool) {
	var ua x509.UnknownAuthorityError
	var he x509.HostnameError
	var ci x509.CertificateInvalidError
	var cv *tls.CertificateVerificationError
	var rh tls.RecordHeaderError
	switch {
	case errors.Is(err, errPeerIdentity), errors.As(err, &ua), errors.As(err, &he), errors.As(err, &ci), errors.As(err, &cv):
		return true, true
	case errors.As(err, &rh):
		return false, true
	}
	return false, false
}
