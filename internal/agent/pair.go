// Package agent is the server-side role of dbpanel: it pairs with a panel
// once, then keeps an outbound mTLS WebSocket to it and runs the panel's
// requests through the command registry.
package agent

import (
	"bytes"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/husmin-fajrin/db-panel/internal/agent/config"
	"github.com/husmin-fajrin/db-panel/internal/pki"
	"github.com/husmin-fajrin/db-panel/internal/proto"
	"github.com/husmin-fajrin/db-panel/internal/version"
)

const (
	pairTimeout      = 30 * time.Second
	pairResponseSize = 1 << 20
	// maxPanelText is the panel's own limit for an agent's reason text
	// (maxAgentReason in the panel's monitor package), here applied to the
	// panel's words.
	maxPanelText = 300
)

// maxPairErr bounds a pairing error line (a wrapped library error may be
// longer than a panel reason).
const maxPairErr = 600

// P346 (not in the spec): the pairing answer carried an agent address that
// is not a plain host:port. It never echoes the value. By then the panel has
// spent the token and, on a re-pair, cut the old agent, so the exit is a new
// command from the panel: the server's page action "Pasang ulang agent"
// (the card with "Buat token baru" is not shown for a server that is paired
// with no active token), and for the panel host's own server (which has
// neither) "dbpanel panel reset-local-agent".
const (
	textBadAddrBase = "alamat agent dari panel tidak valid; tidak ada yang disimpan di server ini. " +
		"Token pairing ini sudah terpakai, jadi perintah yang sama akan ditolak. Bila server ini sudah pernah terpasang, " +
		"agent lamanya sudah diputus dari panel dan sertifikatnya tidak diterima lagi."
	textBadAddrRemote = "Buka halaman server ini di panel, klik Pasang ulang agent (dengan kata sandi panel), " +
		"lalu jalankan perintah pemasangan yang ditampilkan di server ini."
	// The panel host's page has no "Pasang ulang agent". A panel restart
	// writes a new token only after reset-local-agent, and into its own
	// folder; the agent's local-pair-token still holds the spent token
	// (pairFromFile deletes it only on success). install.sh run again does
	// every step: stop the panel, reset-local-agent, start it, copy the new
	// token over the spent one, start dbpanel-agent.
	textBadAddrLocal = "Server ini adalah host panel: jalankan ulang install.sh di host panel " +
		"(perintah yang sama dengan bagian Pasang panel di README). Memulai ulang dbpanel-agent saja tidak cukup: " +
		"berkas tokennya masih berisi token yang sudah terpakai."
)

// Texts of a pairing that failed after the panel answered 200
// (PairSpentError, M3). By then a genuine panel has spent the token
// (ConsumePairToken) and paired the server (MarkPaired), cutting an agent
// paired before: running the same command again is refused, and a paired
// server's page has no "Buat token baru" unless a re-pairing token is active.
const (
	// textPairSpentSure is P356 (not in the spec): the answer came from
	// the panel whose key is pinned (--web-pin).
	textPairSpentSure = "Panel sudah menerima token pairing ini, jadi token itu sudah terpakai dan perintah yang sama akan " +
		"ditolak. Bila server ini sudah pernah terpasang, agent lamanya sudah diputus dari panel dan sertifikatnya tidak " +
		"diterima lagi."
	// textPairSpentMaybe is P357 (not in the spec): without a web pin the
	// answer may come from something else (a wrong address, another panel
	// with a CA other than the pinned one, a host on the path), which spent
	// nothing.
	textPairSpentMaybe = "Bila jawaban itu datang dari panel Anda, token pairing ini sudah terpakai dan perintah yang sama akan " +
		"ditolak; bila server ini juga sudah pernah terpasang, agent lamanya sudah diputus dari panel dan sertifikatnya " +
		"tidak diterima lagi."
	// textPairSpentRemote is P358 (not in the spec): the exit from the
	// server's page, true for a server paired now ("Pasang ulang agent";
	// "Buat token baru" while a re-pairing token is active) and for one that
	// is not ("Buat token baru" on its pairing card).
	textPairSpentRemote = "Buka halaman server ini di panel: bila ada tombol Buat token baru, klik itu; bila tidak, klik Pasang " +
		"ulang agent. Lalu jalankan perintah pemasangan yang ditampilkan di server ini."
	// textTokenRefusedLocal is P359 (not in the spec): the exit for a
	// pairing from the panel host's local-pair-token that the panel refused
	// (403). The file still holds the refused token, and install.sh (run
	// with no agent.yaml, which the local route needs) releases the local
	// server, lets the panel write a new token and hands it over.
	textTokenRefusedLocal = "Server ini adalah host panel: jalankan ulang install.sh di host panel (perintah yang sama dengan " +
		"bagian Pasang panel di README). Memulai ulang dbpanel-agent saja tidak cukup: berkas tokennya masih berisi token " +
		"yang ditolak itu."
	// textPairServerError is P375 (not in the spec): the token sentence
	// after a 5xx answer, which may come before or after the panel consumed
	// the token; it never cut off an old agent (that follows the pairing's
	// write). The exit (P358, or P377 on the panel host) follows.
	textPairServerError = "Panel gagal menyelesaikan pairing; token pairing ini mungkin sudah terpakai, jadi perintah yang " +
		"sama bisa ditolak. Agent lama server ini, bila ada, tidak diputus oleh pairing ini."
	// textPairServerErrorLocal is P377 (not in the spec): the panel host's
	// exit after a 5xx answer: install.sh, as P359, with the token only
	// maybe spent.
	textPairServerErrorLocal = "Server ini adalah host panel: jalankan ulang install.sh di host panel (perintah yang sama " +
		"dengan bagian Pasang panel di README). Memulai ulang dbpanel-agent saja mungkin tidak cukup: berkas tokennya masih " +
		"berisi token yang mungkin sudah terpakai."
)

// PairSpentError is Pair's error for a failure after the panel answered
// 200: the answer could not be read, did not parse or was incomplete, its CA
// was not the pinned one, its certificate was invalid, or the files could
// not be written. Cause is why; Sure is whether the answer came from the
// panel whose key is pinned (PairOptions.WebPin), so that the token is
// certainly spent.
//
// Server marks a 5xx answer instead: the panel's handler answers 500 both
// before it consumes the token and after (a certificate, server read or
// pairing write that failed), so the token may be spent; the old agent is
// never cut off then (that comes after the pairing is written).
type PairSpentError struct {
	Cause  error
	Sure   bool
	Server bool
}

func (e *PairSpentError) Error() string {
	return e.Cause.Error() + ". " + e.tokenText() + " " + textPairSpentRemote
}

func (e *PairSpentError) Unwrap() error { return e.Cause }

// tokenText is P356, P357, or P375 for a 5xx answer.
func (e *PairSpentError) tokenText() string {
	if e.Server {
		return textPairServerError
	}
	if e.Sure {
		return textPairSpentSure
	}
	return textPairSpentMaybe
}

// localExit is the panel host's exit after e: P377 for a 5xx answer
// (the token may still be good), textBadAddrLocal otherwise.
func (e *PairSpentError) localExit() string {
	if e.Server {
		return textPairServerErrorLocal
	}
	return textBadAddrLocal
}

// errTokenRefused is Pair's error when the panel refused the token (403).
var errTokenRefused = errors.New("token ditolak oleh panel")

// ErrBadAgentAddr is P346 as "agent pair" prints it for a token from the
// server page. Pairing from the panel host's local-pair-token (mainRun and
// "agent pair --token-file") prints textBadAddrBase and textBadAddrLocal
// instead (badAddrLocal).
var ErrBadAgentAddr = errors.New(textBadAddrBase + " " + textBadAddrRemote)

// plainHostPort reports whether s is host:port with a host of letters,
// digits and . - _ : % (names, IPv4, bracketed IPv6 with a zone) and a
// numeric port, short enough to be an address.
func plainHostPort(s string) bool {
	if len(s) > 300 {
		return false
	}
	host, port, err := net.SplitHostPort(s)
	if err != nil || host == "" || port == "" {
		return false
	}
	for _, r := range host {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune(".-_:%", r)) {
			return false
		}
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535 && strconv.Itoa(n) == port
}

// panelText is text from the panel as data for a message to the operator.
// Invalid UTF-8 is dropped; control, space and format characters (escape
// sequences, newlines, bidi overrides) become single spaces; it is cut at
// limit characters. Same rule as the panel's agentText; kept local because
// the agent does not import the panel.
func panelText(s string, limit int) string {
	var b strings.Builder
	n, gap := 0, false
	for _, r := range strings.ToValidUTF8(s, "") {
		if unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			gap = b.Len() > 0
			continue
		}
		if n == limit {
			b.WriteString("…")
			break
		}
		if gap {
			b.WriteByte(' ')
			gap = false
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// PairOptions pin the panel and what its pairing answer may not choose by
// itself. All come from the install script, whose hash the operator checked
// against the panel UI.
type PairOptions struct {
	// WebPin is the SPKI pin ("sha256//<base64>", curl --pinnedpubkey form)
	// of the panel's HTTPS certificate. When set, the panel URL must be
	// https and the panel is trusted by its key alone: its certificate
	// chain is not checked (the panel's own web CA is unknown to this
	// machine), and a key other than the pinned one ends the handshake
	// before the request, with the token, is sent.
	WebPin string
	// CASHA256 is the sha256 (hex) of the panel CA certificate's DER. When
	// set, a pairing answer carrying any other CA is refused before
	// anything is written.
	CASHA256 string
	// AgentAddr, when set, is the host:port the agent dials, replacing the
	// one in the pairing answer.
	AgentAddr string
}

// errRedirect is Pair's error when the panel answers the pairing request
// with a redirect.
var errRedirect = errors.New("panel mengalihkan permintaan pairing; ditolak")

// ErrWebPinMismatch is Pair's error when the panel's HTTPS certificate key
// is not the pinned one.
var ErrWebPinMismatch = errors.New("kunci sertifikat panel tidak cocok dengan pin dari perintah pasang; " +
	"kemungkinan ada yang menyusup di jaringan")

// ErrCAMismatch is Pair's error when the panel's CA is not the pinned one.
var ErrCAMismatch = errors.New("CA panel tidak cocok dengan yang diharapkan")

// textPanelRateLimited is P64 (not in the spec): what "agent pair" says
// when the panel answers 429. The panel's own body is not shown: it is
// remote text on a root terminal.
const textPanelRateLimited = "Panel menolak karena terlalu banyak permintaan dari alamat ini. Tunggu satu menit, lalu jalankan lagi perintah ini."

// ErrPanelRateLimited is Pair's error when the panel refused the request
// for too many requests from this address (429); the token was not used.
var ErrPanelRateLimited = errors.New(textPanelRateLimited)

// Pair exchanges a one-time token for a client certificate. It generates the
// agent's key locally, sends only a CSR, and on success writes agent.key,
// agent.crt, ca.crt and finally agent.yaml into dir. A nil client uses one
// with a 30 s timeout.
func Pair(ctx context.Context, panelURL, token, dir string, client *http.Client, opts PairOptions) (config.Config, error) {
	if client == nil {
		client = &http.Client{Timeout: pairTimeout}
	}
	// The request carries the token: never follow a redirect (to another
	// host, e.g. an on-path attacker's). A copy, so the caller's client is
	// left as it was.
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return errRedirect }
	client = &noRedirect
	https := strings.HasPrefix(strings.ToLower(panelURL), "https://")
	if opts.WebPin != "" {
		if !https {
			return config.Config{}, errors.New("pin sertifikat panel hanya berlaku untuk alamat panel https://")
		}
		client.Transport = pinnedTransport(opts.WebPin)
	}
	hostname, err := os.Hostname()
	if err != nil {
		return config.Config{}, fmt.Errorf("baca hostname: %w", err)
	}
	keyPEM, csrPEM, err := pki.NewAgentKeyAndCSR(hostname)
	if err != nil {
		return config.Config{}, err
	}
	body, err := json.Marshal(proto.PairRequest{
		Token:        strings.TrimSpace(token),
		Hostname:     hostname,
		Arch:         runtime.GOARCH,
		CSRPEM:       string(csrPEM),
		AgentVersion: version.Version,
	})
	if err != nil {
		return config.Config{}, err
	}

	url := strings.TrimRight(panelURL, "/") + "/agent/pair"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return config.Config{}, fmt.Errorf("alamat panel tidak valid: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if errors.Is(err, errRedirect) {
		return config.Config{}, errRedirect
	}
	if errors.Is(err, ErrWebPinMismatch) {
		return config.Config{}, ErrWebPinMismatch
	}
	if _, ok := errors.AsType[x509.UnknownAuthorityError](err); ok && https {
		return config.Config{}, errors.New("sertifikat panel tidak dikenal mesin ini; jalankan pairing dengan " +
			"--web-pin (atau " + webPinEnv + ") dari perintah pasang di panel")
	}
	if err != nil {
		return config.Config{}, fmt.Errorf("hubungi panel: %s", panelText(err.Error(), maxPairErr))
	}
	defer resp.Body.Close()
	// From a 200 on, a genuine panel has spent the token and paired this
	// server: every failure says so (PairSpentError).
	spent := func(cause error) error { return &PairSpentError{Cause: cause, Sure: opts.WebPin != ""} }
	raw, err := io.ReadAll(io.LimitReader(resp.Body, pairResponseSize))
	if err != nil {
		err = fmt.Errorf("baca jawaban panel: %w", err)
		if resp.StatusCode == http.StatusOK {
			return config.Config{}, spent(err)
		}
		return config.Config{}, err
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusForbidden:
		return config.Config{}, errTokenRefused
	case http.StatusTooManyRequests:
		return config.Config{}, ErrPanelRateLimited
	default:
		var e struct {
			Error string `json:"error"`
		}
		err := fmt.Errorf("panel menjawab %s", panelText(resp.Status, maxPanelText))
		if json.Unmarshal(raw, &e) == nil && e.Error != "" {
			err = fmt.Errorf("panel menjawab %s: %s", panelText(resp.Status, maxPanelText), panelText(e.Error, maxPanelText))
		}
		if resp.StatusCode >= 500 {
			// The token may be spent (see PairSpentError.Server).
			return config.Config{}, &PairSpentError{Cause: err, Server: true}
		}
		return config.Config{}, err
	}

	var pr proto.PairResponse
	if err := json.Unmarshal(raw, &pr); err != nil {
		return config.Config{}, spent(fmt.Errorf("jawaban panel tidak valid: %w", err))
	}
	if pr.ServerID <= 0 || pr.AgentAddr == "" {
		return config.Config{}, spent(errors.New("jawaban panel tidak lengkap"))
	}
	if opts.CASHA256 != "" {
		fp, err := pki.Fingerprint([]byte(pr.CAPEM))
		if err != nil || !strings.EqualFold(fp, opts.CASHA256) {
			return config.Config{}, spent(ErrCAMismatch)
		}
	}
	// After the CA check, so that with a pin set a panel other than the pinned
	// one is a CA mismatch, not an address problem.
	if !plainHostPort(pr.AgentAddr) {
		return config.Config{}, ErrBadAgentAddr
	}
	panelAddr := pr.AgentAddr
	if opts.AgentAddr != "" {
		if opts.AgentAddr != pr.AgentAddr {
			slog.Info("using the pinned agent address, not the one in the pairing answer",
				"pinned", opts.AgentAddr, "answer", pr.AgentAddr)
		}
		panelAddr = opts.AgentAddr
	}
	// Reject a certificate that does not match our key or a CA that does not
	// parse before anything is written.
	if _, err := pki.AgentClientTLS([]byte(pr.CertPEM), keyPEM, []byte(pr.CAPEM)); err != nil {
		return config.Config{}, spent(fmt.Errorf("sertifikat dari panel tidak valid: %s", panelText(err.Error(), maxPairErr)))
	}

	cfg := config.Config{
		PanelAddr: panelAddr,
		ServerID:  pr.ServerID,
		CertFile:  filepath.Join(dir, "agent.crt"),
		KeyFile:   filepath.Join(dir, "agent.key"),
		CAFile:    filepath.Join(dir, "ca.crt"),
	}
	// A previous configuration's settings that pairing does not own survive
	// a re-pair.
	if old, err := config.Load(dir); err == nil {
		cfg.MySQLRootPassword = old.MySQLRootPassword
	}
	// Every pairing file is written whole or not at all: a crash never
	// leaves a new key beside an old certificate (AG2-6).
	files := map[string][]byte{
		filepath.Base(cfg.KeyFile):  keyPEM,
		filepath.Base(cfg.CertFile): []byte(pr.CertPEM),
		filepath.Base(cfg.CAFile):   []byte(pr.CAPEM),
	}
	if err := config.WriteStaged(dir, files, cfg); err != nil {
		return config.Config{}, spent(err)
	}
	return cfg, nil
}

// pinnedTransport trusts an HTTPS server by the SPKI pin of its leaf
// certificate only. InsecureSkipVerify turns off the chain and host name
// checks (the panel's web CA is not installed here); VerifyPeerCertificate
// then runs inside the handshake, so a mismatch fails it before any request
// byte is written.
func pinnedTransport(pin string) *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true,
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) == 0 {
				return ErrWebPinMismatch
			}
			got, err := pki.SPKIPin(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: rawCerts[0]}))
			if err != nil || subtle.ConstantTimeCompare([]byte(got), []byte(pin)) != 1 {
				return ErrWebPinMismatch
			}
			return nil
		},
	}
	return tr
}
