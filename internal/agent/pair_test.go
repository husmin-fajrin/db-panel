package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/husmin-fajrin/db-panel/internal/pki"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestPairRefusesRedirect (SEC-23): the pairing request carries the token,
// so a redirect (e.g. from an on-path attacker to its own host) is not
// followed, whatever client the caller passes.
func TestPairRefusesRedirect(t *testing.T) {
	var reached atomic.Bool
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Store(true)
	}))
	t.Cleanup(elsewhere.Close)
	redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+"/agent/pair", http.StatusFound)
	}))
	t.Cleanup(redirecting.Close)

	for name, client := range map[string]*http.Client{"default": nil, "caller's": {}} {
		_, err := Pair(context.Background(), redirecting.URL, "AAAAA-BBBBB-CCCCC", t.TempDir(), client, PairOptions{})
		if err == nil || !strings.Contains(err.Error(), "panel mengalihkan permintaan pairing; ditolak") {
			t.Errorf("%s client: err = %v", name, err)
		}
	}
	if reached.Load() {
		t.Fatal("the redirect was followed")
	}
}

// pinOf is the SPKI pin of the TLS test server's certificate.
func pinOf(t *testing.T, ts *httptest.Server) string {
	t.Helper()
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw})
	pin, err := pki.SPKIPin(certPEM)
	if err != nil {
		t.Fatal(err)
	}
	return pin
}

// TestPairOverHTTPSWithPin: with a web pin, the panel's certificate is
// accepted only when its key matches the pin, whatever CA signed it, and a
// mismatch stops the handshake before the request (with the token) is sent.
func TestPairOverHTTPSWithPin(t *testing.T) {
	var reached atomic.Int32
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"error":"token ditolak"}`))
	}))
	t.Cleanup(ts.Close)
	pin := pinOf(t, ts)

	// Right pin: the request reaches the panel (which refuses the token).
	_, err := Pair(context.Background(), ts.URL, "AAAAA-BBBBB-CCCCC", t.TempDir(), nil, PairOptions{WebPin: pin})
	if err == nil || !strings.Contains(err.Error(), "token ditolak oleh panel") {
		t.Fatalf("Pair with the right pin: err = %v, want the panel's refusal", err)
	}
	if reached.Load() != 1 {
		t.Fatalf("requests with the right pin = %d, want 1", reached.Load())
	}

	// Wrong pin: refused in the handshake, nothing sent.
	wrong := "sha256//" + strings.Repeat("A", 43) + "="
	_, err = Pair(context.Background(), ts.URL, "AAAAA-BBBBB-CCCCC", t.TempDir(), nil, PairOptions{WebPin: wrong})
	if !errors.Is(err, ErrWebPinMismatch) {
		t.Fatalf("Pair with a wrong pin: err = %v, want ErrWebPinMismatch", err)
	}
	if reached.Load() != 1 {
		t.Fatal("the request was sent despite a wrong pin")
	}

	// No pin, certificate from an unknown CA: a clear error, nothing sent.
	_, err = Pair(context.Background(), ts.URL, "AAAAA-BBBBB-CCCCC", t.TempDir(), nil, PairOptions{})
	if err == nil || !strings.Contains(err.Error(), "sertifikat panel tidak dikenal") {
		t.Fatalf("Pair over https without a pin: err = %v", err)
	}
	if reached.Load() != 1 {
		t.Fatal("the request was sent to an unverified panel")
	}

	// A pin with a plain http URL is refused: the pin would protect nothing.
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached.Add(1) }))
	t.Cleanup(plain.Close)
	_, err = Pair(context.Background(), plain.URL, "AAAAA-BBBBB-CCCCC", t.TempDir(), nil, PairOptions{WebPin: pin})
	if err == nil || !strings.Contains(err.Error(), "https") || reached.Load() != 1 {
		t.Fatalf("Pair with a pin over http: err = %v, requests %d", err, reached.Load())
	}
}

// pairError pairs against a panel answering with the given raw HTTP
// response and returns the error text.
func pairError(t *testing.T, raw string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		buf := make([]byte, 4096)
		_, _ = c.Read(buf)
		_, _ = c.Write([]byte(raw))
	}()
	_, err = Pair(context.Background(), "http://"+ln.Addr().String(), "AAAAA-BBBBB-CCCCC", t.TempDir(), nil, PairOptions{})
	if err == nil {
		t.Fatal("Pair succeeded")
	}
	return err.Error()
}

func rawJSON(status, body string) string {
	return "HTTP/1.1 " + status + "\r\nContent-Type: application/json\r\nConnection: close\r\nContent-Length: " +
		strconv.Itoa(len(body)) + "\r\n\r\n" + body
}

// TestPairStripsControlAndBidi (AG-5): control and bidi characters in the
// panel's error text and status line do not reach the operator's terminal.
func TestPairStripsControlAndBidi(t *testing.T) {
	// Also C1 CSI (U+009B), RLM (U+200F) and bytes that are not UTF-8.
	body, _ := json.Marshal(map[string]string{"error": "buruk\x1b[31m\n‮terbalik⁦ \x07selesai\u009b2Jtamat‏akhir"})
	got := pairError(t, rawJSON("500 Rusak‮\x1b[2J\tstatus\xff\xfeutf\xc3", string(body)))
	for _, r := range got {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			t.Fatalf("error text keeps %U: %q", r, got)
		}
	}
	if !utf8.ValidString(got) || strings.ContainsRune(got, utf8.RuneError) {
		t.Fatalf("error text keeps bytes that are not UTF-8: %q", got)
	}
	for _, want := range []string{"500 Rusak", "status", "utf", "buruk", "terbalik", "selesai", "tamat", "akhir"} {
		if !strings.Contains(got, want) {
			t.Errorf("error text lost %q: %q", want, got)
		}
	}
}

// TestPairCutsLongText (AG-5): the panel's words are cut at the panel's own
// limit for agent text, in the error text and in the status line.
func TestPairCutsLongText(t *testing.T) {
	long := strings.Repeat("a", 5000)
	body, _ := json.Marshal(map[string]string{"error": long})
	got := pairError(t, rawJSON("500 "+long, string(body)))
	// A 5xx error ends with the agent's own sentences (P375, P358): only
	// the panel's words before them are bounded.
	got = strings.TrimSuffix(got, ". "+textPairServerError+" "+textPairSpentRemote)
	if n := len([]rune(got)); n > 2*maxPanelText+200 {
		t.Fatalf("error text has %d characters", n)
	}
	if strings.Contains(got, strings.Repeat("a", maxPanelText+1)) {
		t.Fatal("a panel text was not cut at maxPanelText")
	}
}

// pairingAnswer is a panel answering 200 with the given agent address and
// junk certificates (the address check comes before the certificate check).
func pairingAnswer(t *testing.T, addr, certPEM string) string {
	t.Helper()
	body, _ := json.Marshal(proto.PairResponse{ServerID: 3, AgentAddr: addr, CAPEM: "x", CertPEM: certPEM})
	return rawJSON("200 OK", string(body))
}

// TestPairRefusesHostileAgentAddr (AG-5): an agent address that is not a
// plain host:port is refused before anything is written, and the text of
// the refusal does not echo it.
func TestPairRefusesHostileAgentAddr(t *testing.T) {
	for name, addr := range map[string]string{
		"esc":      "host\x1b[2K:8443",
		"bidi":     "host‮:8443",
		"newline":  "host\n:8443",
		"huge":     strings.Repeat("a", 1<<19) + ":8443",
		"no port":  "host.example",
		"bad port": "host:port\x1b",
		"empty":    ":8443",
		"space":    "ho st:8443",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			go func() {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(10 * time.Second))
				_, _ = c.Read(make([]byte, 4096))
				_, _ = c.Write([]byte(pairingAnswer(t, addr, "x")))
			}()
			_, err = Pair(context.Background(), "http://"+ln.Addr().String(), "AAAAA-BBBBB-CCCCC", dir, nil, PairOptions{})
			if err == nil {
				t.Fatal("Pair succeeded")
			}
			if !errors.Is(err, ErrBadAgentAddr) || len(err.Error()) > 700 || strings.ContainsAny(err.Error(), "\x1b\n‮") {
				t.Fatalf("error text echoes the address: %q", err)
			}
			if ents, _ := os.ReadDir(dir); len(ents) != 0 {
				t.Fatalf("files written: %v", ents)
			}
		})
	}
}

// TestPairCleansCertificateError (AG-5): the certificate parser lists the
// PEM block types it skipped; the panel chooses them.
func TestPairCleansCertificateError(t *testing.T) {
	cert := "-----BEGIN \x1b[2J‮EVIL-----\nAAAA\n-----END \x1b[2J‮EVIL-----\n"
	got := pairError(t, pairingAnswer(t, "panel.example:8443", cert))
	for _, r := range got {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			t.Fatalf("error text keeps %U: %q", r, got)
		}
	}
	if !strings.Contains(got, "sertifikat dari panel tidak valid") {
		t.Fatalf("meaning lost: %q", got)
	}
}

// TestPairFailedCleansError (AG-5): the CLI's failure line carries no
// control or bidi character, whatever wrapped error it is given.
func TestPairFailedCleansError(t *testing.T) {
	var out bytes.Buffer
	pairFailed(fmt.Errorf("hubungi panel: host \x1b[2J‮ names: %w", errors.New("a\nb")), &out)
	if s := strings.TrimSuffix(out.String(), "\n"); strings.ContainsAny(s, "\x1b\n‮") || !strings.Contains(s, "hubungi panel") {
		t.Fatalf("pairFailed wrote %q", out.String())
	}
}

// TestPairChecksCABeforeAgentAddr: an answer from a panel other than the
// pinned one is a CA mismatch, not an agent address problem. With a CA pin,
// P346 only follows an answer from the pinned panel; under
// --insecure-skip-ca-pin there is no CA check, and P346 can follow any
// answer.
func TestPairChecksCABeforeAgentAddr(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		_, _ = c.Read(make([]byte, 4096))
		_, _ = c.Write([]byte(pairingAnswer(t, "bad\x1b addr", "x")))
	}()
	_, err = Pair(context.Background(), "http://"+ln.Addr().String(), "AAAAA-BBBBB-CCCCC", t.TempDir(), nil,
		PairOptions{CASHA256: strings.Repeat("ab", 32)})
	if !errors.Is(err, ErrCAMismatch) {
		t.Fatalf("err = %v, want ErrCAMismatch", err)
	}
}

// TestBadAgentAddrTextNamesRealExit: P346 names the exits that exist: the
// server page's "Pasang ulang agent" for a remote server, and re-running
// install.sh for the panel host (a panel restart alone writes its token into
// its own folder, and the agent's file still holds the spent token).
func TestBadAgentAddrTextNamesRealExit(t *testing.T) {
	remote := ErrBadAgentAddr.Error()
	local := textBadAddrBase + " " + textBadAddrLocal
	for _, w := range []string{"Token pairing ini sudah terpakai", "tidak ada yang disimpan", "Pasang ulang agent (dengan kata sandi panel)"} {
		if !strings.Contains(remote, w) {
			t.Errorf("remote P346 lacks %q", w)
		}
	}
	for _, w := range []string{"Token pairing ini sudah terpakai", "jalankan ulang install.sh di host panel",
		"perintah yang sama dengan bagian Pasang panel di README", "Memulai ulang dbpanel-agent saja tidak cukup"} {
		if !strings.Contains(local, w) {
			t.Errorf("local P346 lacks %q", w)
		}
	}
	for _, s := range []string{remote, local} {
		for _, bad := range []string{"Buat token baru", "pairing lagi", "panel meminta kata sandi", "reset-local-agent", "mulai ulang panel"} {
			if strings.Contains(s, bad) {
				t.Errorf("P346 names %q, an exit that does not work there: %q", bad, s)
			}
		}
	}
	if strings.Contains(local, "Pasang ulang agent") {
		t.Errorf("local P346 names the page action the panel host's page lacks: %q", local)
	}
}

// badAddrPanel is a pinned HTTPS panel answering every pairing with 200 and
// an agent address that is not host:port.
func badAddrPanel(t *testing.T) *httptest.Server {
	t.Helper()
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(proto.PairResponse{ServerID: 1, AgentAddr: "ho st:8443", CAPEM: "x", CertPEM: "x"})
	}))
	t.Cleanup(ts.Close)
	return ts
}

// checkLocalBadAddr checks the failure of a pairing from the panel host's
// token file: the local P346 text, nothing saved, the spent token's file
// kept (which is why a bare agent restart does not help).
func checkLocalBadAddr(t *testing.T, code int, stderr, dir, tokenPath string) {
	t.Helper()
	want := "pemasangan gagal: " + textBadAddrBase + " " + textBadAddrLocal + "\n"
	if code != 1 || stderr != want {
		t.Fatalf("exit %d, stderr %q; want 1, %q", code, stderr, want)
	}
	if _, err := os.Stat(tokenPath); err != nil {
		t.Errorf("token file: %v; want it kept", err)
	}
	if _, err := os.Stat(dir + "/agent.yaml"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("agent.yaml: %v; want none", err)
	}
}

// TestBadAgentAddrLocalRunNamesInstaller: "dbpanel agent" on the panel host
// (install.sh's local-pair-token, no agent.yaml) prints the local P346.
func TestBadAgentAddrLocalRunNamesInstaller(t *testing.T) {
	ts := badAddrPanel(t)
	dir := t.TempDir()
	path := writeTokenFile(t, dir, "LOCAL-AAAAA-BBBBB\n"+pinOf(t, ts)+"\n")
	var errb bytes.Buffer
	code := Main([]string{"--dir", dir, "--panel", ts.URL}, io.Discard, &errb)
	checkLocalBadAddr(t, code, errb.String(), dir, path)
}

// TestBadAgentAddrTokenFileNamesInstaller: "agent pair --token-file" reads
// the file only the panel writes, for its own server, so it prints the
// local P346 too, not the remote one naming a page action that host lacks.
func TestBadAgentAddrTokenFileNamesInstaller(t *testing.T) {
	ts := badAddrPanel(t)
	dir := t.TempDir()
	path := writeTokenFile(t, dir, "LOCAL-AAAAA-BBBBB\n"+pinOf(t, ts)+"\n")
	var out, errb bytes.Buffer
	code := Main([]string{"pair", "--panel", ts.URL, "--token-file", path, "--dir", dir}, &out, &errb)
	checkLocalBadAddr(t, code, errb.String(), dir, path)
}
