// Package agentapi is the panel's side of the agent link: the plain-HTTP
// pairing endpoint and the mTLS WebSocket endpoint that attaches agents to
// the hub.
package agentapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/husmin-fajrin/db-panel/internal/panel/ca"
	"github.com/husmin-fajrin/db-panel/internal/panel/hub"
	"github.com/husmin-fajrin/db-panel/internal/panel/redact"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// maxPairBody caps the pairing request body.
const maxPairBody = 64 << 10

const (
	// maxHostnameRunes bounds the request's hostname in the audit log and
	// the journal (spec 5.1).
	maxHostnameRunes = 255
	// maxAgentFieldRunes bounds the request's agent_version and arch there.
	maxAgentFieldRunes = 64
)

// boundHostname is a pairing request's hostname as the audit log and the
// journal keep it: the request comes from the machine being paired and is
// untrusted, so it is one line without control characters, cut at 255
// runes.
func boundHostname(s string) string { return boundText(s, maxHostnameRunes) }

// boundText is s as one line of at most n runes: invalid UTF-8, control
// and format characters (bidi overrides among them) and line or paragraph
// separators each become a space.
func boundText(s string, n int) string {
	var b strings.Builder
	for _, r := range strings.ToValidUTF8(s, " ") {
		if n == 0 {
			break
		}
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			r = ' '
		}
		b.WriteRune(r)
		n--
	}
	return b.String()
}

// Deps are the panel services the agent endpoints use.
type Deps struct {
	Store *store.Store
	CA    *ca.CA
	Hub   *hub.Hub
	// AgentAddr returns host:port of the mTLS agent listener as agents reach it.
	AgentAddr    func() string
	AgentVersion string
	Now          func() time.Time // nil means time.Now
	Logger       *slog.Logger     // nil discards
	// WebPin returns the SPKI pin (curl --pinnedpubkey form) of the
	// panel's HTTPS certificate, put into the install script; nil renders
	// it empty.
	WebPin func() string
	// LocalServerID is the panel host's own server; its agent pairs from
	// loopback only (SEC-63g), and the server's address is PublicHost
	// instead.
	LocalServerID int64
	PublicHost    string
	// OnPaired, if set, is called with the server id after each pairing.
	OnPaired func(serverID int64)
	// OnAuthenticated, if set, is called with a request's RemoteAddr once its
	// certificate proved to be the current one of a paired server.
	OnAuthenticated func(remoteAddr string)
	// OnAttach, if set, is called with each connection right after it is
	// attached to the hub (used by tests to reach the connection).
	OnAttach func(serverID int64, c *hub.WSConn)
}

func (d Deps) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

func (d Deps) logger() *slog.Logger {
	if d.Logger != nil {
		return d.Logger
	}
	return slog.New(slog.DiscardHandler)
}

// PairHandler serves POST /agent/pair: it peeks the one-time token, signs
// the agent's CSR, then spends the token and marks the server paired with
// the new certificate's serial and the caller's IP in one transaction (the public host for the panel host's own
// server).
func PairHandler(d Deps) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log := d.logger()
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeError(w, http.StatusMethodNotAllowed, "metode tidak diizinkan")
			return
		}
		var req proto.PairRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxPairBody)).Decode(&req); err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				writeError(w, http.StatusRequestEntityTooLarge, "permintaan terlalu besar")
				return
			}
			writeError(w, http.StatusBadRequest, "permintaan tidak valid")
			return
		}
		// Check the CSR before consuming the token, so a malformed request
		// does not burn it.
		if _, err := ca.ParseAgentCSR([]byte(req.CSRPEM)); err != nil {
			msg := "csr tidak valid"
			if errors.Is(err, ca.ErrCSRKey) {
				msg = err.Error()
			}
			writeError(w, http.StatusBadRequest, msg)
			return
		}
		ip, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			ip = r.RemoteAddr
		}
		// What the request says of the machine is untrusted: bounded
		// before it reaches a log line or an audit row.
		hostname := boundHostname(req.Hostname)
		arch := boundText(req.Arch, maxAgentFieldRunes)
		agentVersion := boundText(req.AgentVersion, maxAgentFieldRunes)
		// SEC-63g: the panel host's own server pairs with the token the
		// panel writes to local-pair-token for its local agent, which
		// connects over loopback. From anywhere else that token is
		// refused before it is used, so the local agent can still pair.
		remoteLocal := d.LocalServerID != 0 && !isLoopback(ip)
		refuseLocal := func(serverID int64) {
			log.Warn("pairing rejected: the panel host's token used from another address", "server_id", serverID,
				"remote", ip, "hostname", hostname)
			d.auditPairRefused(serverID, ip, hostname, outcomeLocalNotLoopback)
			writeError(w, http.StatusForbidden, msgLocalNotLoopback)
		}
		// Peek the token without spending it: it is spent only together
		// with the recorded certificate (PC2-1), so every failure before
		// that leaves it usable for a retry.
		pt, err := peekPairToken(d.Store, req.Token, d.now())
		if errors.Is(err, store.ErrTokenInvalid) {
			log.Warn("pairing rejected: invalid token", "remote", ip, "hostname", hostname)
			writeError(w, http.StatusForbidden, "token ditolak")
			return
		}
		if err != nil {
			// Not knowing whose token it is must not let it through.
			log.Error("pairing: peek token", "err", err)
			writeError(w, http.StatusInternalServerError, "kesalahan internal")
			return
		}
		if remoteLocal && pt.ServerID == d.LocalServerID {
			refuseLocal(pt.ServerID)
			return
		}
		// From here the token is valid: every failure is audited (P410)
		// and answered as it was before, with the stage it happened in.
		fail := func(stage string, cause error, status int, msg string) {
			log.Error("pairing failed", "server_id", pt.ServerID, "stage", stage, "err", cause)
			d.auditPairFailed(pt.ServerID, ip, hostname, stage, req.Token, cause)
			writeError(w, status, msg)
		}
		certPEM, serial, err := issueAgentCert(d.CA, []byte(req.CSRPEM), pt.ServerID)
		if err != nil {
			fail(stageIssue, err, http.StatusInternalServerError, "kesalahan internal")
			return
		}
		address := ip
		if d.LocalServerID != 0 && pt.ServerID == d.LocalServerID && d.PublicHost != "" {
			address = d.PublicHost
		}
		// Whether this pairing replaces an agent, read before the pairing
		// is recorded.
		before, err := pairGetServer(d.Store, pt.ServerID)
		if errors.Is(err, store.ErrNotFound) {
			fail(stageReadServer, err, http.StatusForbidden, "token ditolak")
			return
		}
		if err != nil {
			fail(stageReadServer, err, http.StatusInternalServerError, "kesalahan internal")
			return
		}
		// One transaction spends the token and records the certificate. A
		// request that lost the race for the token gets 0 rows: its
		// certificate is signed but never recorded nor returned.
		if _, err := pairRecord(d.Store, req.Token, d.now(), pt.ServerID, serial, address); err != nil {
			switch {
			case errors.Is(err, store.ErrTokenInvalid), errors.Is(err, store.ErrNotFound):
				fail(stageRecord, err, http.StatusForbidden, "token ditolak")
			default:
				fail(stageRecord, err, http.StatusInternalServerError, "kesalahan internal")
			}
			return
		}
		// The old certificate is refused from now on, but a connection made
		// with it is already past that check: cut it, so re-pairing revokes
		// a leaked agent key at once rather than when the new agent connects.
		if d.Hub.IsOnline(pt.ServerID) {
			d.Hub.Disconnect(pt.ServerID)
			log.Info("previous agent connection closed after re-pairing", "server_id", pt.ServerID)
		}
		if d.OnPaired != nil {
			d.OnPaired(pt.ServerID)
		}
		d.auditPaired(pt.ServerID, ip, map[string]any{"address": address, "replaced": before.Paired,
			"cert_serial": serial, "agent_version": agentVersion, "arch": arch, "hostname": hostname})
		log.Info("agent paired", "server_id", pt.ServerID, "remote", ip, "hostname", hostname,
			"arch", arch, "agent_version", agentVersion, "cert_serial", serial)
		writeJSON(w, http.StatusOK, proto.PairResponse{
			ServerID:  pt.ServerID,
			CertPEM:   string(certPEM),
			CAPEM:     string(d.CA.CAPEM()),
			AgentAddr: d.AgentAddr(),
		})
	})
}

// Stages of a pairing that failed after its token was found valid, as the
// P410 audit row names them.
const (
	stageIssue      = "penerbitan sertifikat"
	stageReadServer = "pembacaan server"
	stageRecord     = "pencatatan"
)

// textPairFailedAt is P410: the outcome of an audit row, never shown to the
// agent that paired.
const textPairFailedAt = "pemasangan agent gagal di tahap %s: %s"

// maxCauseRunes bounds the cause in a P410 row.
const maxCauseRunes = 200

// Seams the tests replace to fail one step or to hold two requests apart.
var (
	issueAgentCert = func(c *ca.CA, csrPEM []byte, serverID int64) ([]byte, string, error) {
		return c.IssueAgentCert(csrPEM, serverID)
	}
	pairGetServer = func(st *store.Store, id int64) (store.Server, error) { return st.GetServer(id) }
	pairRecord    = func(st *store.Store, token string, now time.Time, serverID int64, serial, address string) (store.PairToken, error) {
		return st.ConsumePairTokenAndMarkPaired(token, now, serverID, serial, address)
	}
)

const (
	msgLocalNotLoopback     = "token ditolak: token server panel hanya berlaku dari host panel itu sendiri (127.0.0.1 atau ::1)"
	outcomeLocalNotLoopback = "ditolak: token server panel dipakai bukan dari alamat loopback"
)

// peekPairToken is Store.PeekPairToken; tests replace it to make the
// peek fail.
var peekPairToken = func(st *store.Store, token string, now time.Time) (store.PairToken, error) {
	return st.PeekPairToken(token, now)
}

// isLoopback reports whether ip (a RemoteAddr host) is 127.0.0.0/8 or ::1.
func isLoopback(ip string) bool {
	a := net.ParseIP(ip)
	return a != nil && a.IsLoopback()
}

// outcomePaired is the audit outcome of a pairing that succeeded.
const outcomePaired = "ok"

// auditPairRefused writes a refused pairing to the audit log; hostname is
// already bounded (boundHostname).
func (d Deps) auditPairRefused(serverID int64, ip, hostname, outcome string) {
	d.auditPair(serverID, ip, map[string]any{"hostname": hostname}, outcome)
}

// auditPairFailed writes P410 for a pairing that failed at stage after its
// token was valid. The cause is one bounded line: the token's text, if it
// is in there, and every quoted literal are cut out first, so neither the
// token nor key material can reach the row.
func (d Deps) auditPairFailed(serverID int64, ip, hostname, stage, token string, cause error) {
	text := cause.Error()
	if token != "" {
		text = strings.ReplaceAll(text, token, "…")
	}
	if strings.Contains(text, "PRIVATE KEY") || strings.Contains(text, "-----") {
		text = "(disembunyikan)" // key material must never be written down
	}
	text = boundText(redact.Quotes(text), maxCauseRunes)
	d.auditPair(serverID, ip, map[string]any{"hostname": hostname, "stage": stage, "cause": text},
		fmt.Sprintf(textPairFailedAt, stage, text))
}

// auditPaired writes a successful pairing to the audit log (spec 5.1):
// detail holds the address, whether it replaced an agent, the new
// certificate's serial and the agent's bounded version, arch and
// hostname.
func (d Deps) auditPaired(serverID int64, ip string, detail map[string]any) {
	d.auditPair(serverID, ip, detail, outcomePaired)
}

// auditPair writes an agent_pair entry to the audit log and its journald
// copy (the agent has no panel user: the username is store.AuditUserAgent).
func (d Deps) auditPair(serverID int64, ip string, detailMap map[string]any, outcome string) {
	detail, _ := json.Marshal(detailMap)
	e := store.AuditEntry{TS: d.now(), Username: store.AuditUserAgent, IP: ip, Action: "agent_pair",
		TargetKind: "server", TargetID: serverID, DetailJSON: string(detail), Outcome: outcome}
	rec, err := d.Store.AddAuditRecord(e)
	if err != nil {
		d.logger().Error("write audit log", "action", "agent_pair", "server_id", serverID, "err", err)
	}
	// The journald copy (SEC-45, SEC-77), as for the web's entries.
	store.LogAudit(d.logger(), e, rec, err)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
