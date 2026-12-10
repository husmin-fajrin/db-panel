package panel

import (
	"crypto/tls"
	"strings"
	"testing"
)

// WB-6: the UI listener negotiates only AEAD suites with TLS 1.2 (no CBC,
// no SHA-1 MAC); TLS 1.3 suites are not configurable and stay as they are.
func TestUIListenerTLS12SuitesAreAEADOnly(t *testing.T) {
	cfg := (&webCerts{}).tlsConfig()
	if cfg.MinVersion != tls.VersionTLS12 {
		t.Fatalf("MinVersion = %#x, want TLS 1.2", cfg.MinVersion)
	}
	if len(cfg.CipherSuites) == 0 {
		t.Fatal("CipherSuites is empty: Go's default list, which holds CBC and SHA-1 suites, applies")
	}
	names := map[uint16]string{}
	for _, s := range tls.CipherSuites() {
		names[s.ID] = s.Name
	}
	var rsa, ecdsa bool
	for _, id := range cfg.CipherSuites {
		n, ok := names[id]
		if !ok {
			t.Fatalf("suite %#x is not a secure Go suite", id)
		}
		if !strings.HasPrefix(n, "TLS_ECDHE_") || !(strings.HasSuffix(n, "_GCM_SHA256") || strings.HasSuffix(n, "_GCM_SHA384") ||
			strings.HasSuffix(n, "_CHACHA20_POLY1305_SHA256")) {
			t.Errorf("suite %s is not an ECDHE AEAD suite", n)
		}
		rsa = rsa || strings.Contains(n, "_RSA_WITH_")
		ecdsa = ecdsa || strings.Contains(n, "_ECDSA_WITH_")
	}
	if !rsa || !ecdsa {
		t.Errorf("RSA suites %v, ECDSA suites %v: a certificate of either key type must keep working", rsa, ecdsa)
	}
}
