package panel

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/agentapi"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
)

const (
	readHeaderTimeout = 10 * time.Second
	// readTimeout bounds reading a whole request, body included, so a slow
	// body cannot hold a connection; the SSE stream clears it for itself.
	readTimeout = 30 * time.Second
	// idleTimeout closes keep-alive connections idle between requests.
	idleTimeout     = 120 * time.Second
	maxHeaderBytes  = 64 << 10
	shutdownTimeout = 5 * time.Second
	// writeTimeout bounds writing a response; the routes that wait on
	// agents move it past their wait, the long downloads and the SSE stream
	// before each write (web.WriteProgress).
	writeTimeout = 2 * time.Minute
	// maxConnsPerAddr and maxConnsTotal bound the UI connections served
	// at once per client address (IPv6: per /64) and in all.
	maxConnsPerAddr = 64
	maxConnsTotal   = 512
	// The same on the agents' mTLS listener, for connections whose agent is
	// not authenticated yet; maxAgentConnsKnown is per address of a paired
	// agent, which may be a NAT with many servers behind it.
	maxAgentConnsPerAddr = 16
	maxAgentConnsKnown   = 64
	maxAgentConnsTotal   = 256
)

// Run serves the UI and the agent listener and keeps server info fresh
// until ctx is done. It returns once both servers and every background
// probe have stopped; the error is nil after a clean shutdown. If either server fails, Run stops the other and returns the
// failure.
func (p *Panel) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	uiLn, err := net.Listen("tcp", p.opts.HTTPAddr)
	if err != nil {
		return err
	}
	agentLn, err := net.Listen("tcp", p.opts.AgentAddr)
	if err != nil {
		uiLn.Close()
		return err
	}
	tlsCfg, err := p.CA.AgentListenerTLS()
	if err != nil {
		uiLn.Close()
		agentLn.Close()
		return err
	}
	p.addrMu.Lock()
	p.uiAddr, p.agentAddr = uiLn.Addr().String(), agentLn.Addr().String()
	p.addrMu.Unlock()
	p.bgMu.Lock()
	p.runCtx = ctx
	p.bgMu.Unlock()

	var (
		wg    sync.WaitGroup
		errMu sync.Mutex
		errs  []error
	)
	fail := func(err error) {
		if err != nil {
			errMu.Lock()
			errs = append(errs, err)
			errMu.Unlock()
			cancel()
		}
	}
	deps := p.agentDeps()
	wg.Go(func() { fail(p.serveUI(ctx, uiLn, deps)) })
	agentLimit := newAgentConnLimiter(agentLn, p.agentConnsPerAddr, maxAgentConnsKnown, maxAgentConnsTotal, p.agentAddrKeys(), p.log, p.now)
	agentDeps := deps
	agentDeps.OnAuthenticated = agentLimit.authenticated
	wg.Go(func() {
		fail(agentapi.ServeAgents(ctx, agentLimit, tlsCfg, agentHandler(agentDeps), serverErrorLog(p.log, "agent server")))
	})
	p.log.Info("panel listening", "ui", p.UIAddr(), "agents", p.AgentListenAddr(), "public_url", p.PublicURL())

	wg.Go(func() { p.probeLoop(ctx) })
	wg.Go(func() { p.Monitor.Run(ctx) })
	wg.Go(func() { p.Notifier.Run(ctx) })
	wg.Go(func() { p.certs.run(ctx.Done()) })
	wg.Go(func() { p.renewMySQLCerts(ctx) })
	wg.Go(func() { p.retentionLoop(ctx) })

	<-ctx.Done()
	// Stop the jobs before their agents disconnect, so none fails as
	// "agent terputus"; Resume fails them at the next start.
	p.Orchestrator.Close()
	wg.Wait()
	p.stopBackground()
	return errors.Join(errs...)
}

// agentAddrKeys are the address keys of the paired servers whose stored
// address is an IP; the others are learned when their agent connects.
func (p *Panel) agentAddrKeys() []string {
	servers, err := p.Store.ListServers()
	if err != nil {
		p.log.Warn("agent addresses not read; learning them as agents connect", "err", err)
		return nil
	}
	var keys []string
	for _, s := range servers {
		if ip := net.ParseIP(s.Address); s.Paired && ip != nil {
			keys = append(keys, addrKey(&net.TCPAddr{IP: ip}))
		}
	}
	return keys
}

// agentDeps are the dependencies of the agent endpoints on both listeners.
func (p *Panel) agentDeps() agentapi.Deps {
	return agentapi.Deps{
		Store:        p.Store,
		CA:           p.CA,
		Hub:          p.Hub,
		AgentAddr:    p.AgentAddr,
		AgentVersion: p.opts.Version,
		Now:          p.now,
		Logger:       p.log,
		WebPin:       p.certs.pin,
		// The panel host's agent pairs from 127.0.0.1; its server keeps
		// the public host as address.
		LocalServerID: p.localID,
		PublicHost:    p.opts.PublicHost,
		OnPaired:      p.onPaired,
	}
}

// serveUI serves the UI and the unauthenticated agent endpoints over HTTPS
// on ln, and the certificate page with redirects to HTTPS over plain HTTP on
// the same port (see splitListener), until ctx is done; then it shuts both
// down within 5 s, closing whatever connections are left after that. Open
// SSE streams end with ctx through BaseContext, or with their session.
//
// At most 64 connections per client address (IPv6: per /64) and 512 in
// all are served; loopback connections are not counted in the 512, so an
// SSH tunnel to the panel host always gets in (limitListener; refusals
// are logged at most once a minute per reason; the agents' mTLS listener
// has its own, newAgentConnLimiter). The timeouts bound each step of a connection: 5 s
// for its first byte (peekTimeout), 10 s for the TLS handshake and the
// request header, 30 s for the body, 2 min for the response
// (WriteTimeout, moved by the routes that wait on agents and per write by
// the long downloads and the event stream) and 120 s idle between
// requests. They do not bound a connection as a whole: a client that
// sends a small request before each idle timeout keeps its connection,
// and clients from enough addresses (8 IPv4 addresses, or 8 IPv6 /64s)
// can hold all 512 without logging in; only loopback then gets in.
func (p *Panel) serveUI(ctx context.Context, ln net.Listener, deps agentapi.Deps) error {
	split := newSplitListener(newConnLimiter(ln, p.connsPerAddr, p.connsTotal, p.log, p.now))
	defer split.Close()
	ui := p.uiHandler(deps)
	base := func(net.Listener) context.Context { return ctx }
	srv := p.uiServer(ui, base)
	// Plain HTTP only answers the certificate page and redirects: short
	// timeouts, so a client that sends half a request is soon closed.
	helper := &http.Server{
		Handler:           httpHelperHandler(ui, p.hostAllowed),
		ReadHeaderTimeout: peekTimeout,
		ReadTimeout:       peekTimeout,
		WriteTimeout:      readTimeout,
		IdleTimeout:       peekTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		BaseContext:       base,
		ErrorLog:          serverErrorLog(p.log, "UI server"),
	}
	served := make(chan error, 2)
	go func() { served <- srv.Serve(tls.NewListener(split.tls, p.certs.tlsConfig())) }()
	go func() { served <- helper.Serve(split.plain) }()

	var err error
	select {
	case err = <-served:
		// One server failed: stop the other below and report the failure.
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	var wg sync.WaitGroup
	for _, s := range []*http.Server{srv, helper} {
		wg.Go(func() {
			if errors.Is(s.Shutdown(sctx), context.DeadlineExceeded) {
				p.log.Warn("UI requests still running after the shutdown timeout; closing their connections")
				s.Close()
			}
		})
	}
	wg.Wait()
	remaining := 2
	if err != nil {
		remaining = 1
	}
	for range remaining {
		if serr := <-served; !errors.Is(serr, http.ErrServerClosed) && err == nil {
			err = serr
		}
	}
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return err
}

// uiServer is the HTTPS UI server for handler h. Its WriteTimeout bounds
// every response; the routes that wait on agents move it past their wait,
// and the long downloads and the event stream move it on before each
// write (web.WriteProgress).
func (p *Panel) uiServer(h http.Handler, base func(net.Listener) context.Context) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       p.readTimeout,
		WriteTimeout:      p.writeTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		BaseContext:       base,
		ErrorLog:          serverErrorLog(p.log, "UI server"),
	}
}

// agentHTTPPerMinute is how many requests one address (IPv6: one /64) may
// make to the agent routes of the UI port (POST /agent/pair, GET
// /agent/install, GET /agent/bin/{arch}) per minute, all three together
// (spec 5.8).
const agentHTTPPerMinute = 30

// agentHTTPMaxKeys bounds the addresses the agent routes' limiter tracks.
const agentHTTPMaxKeys = 4096

// P39 (not in the spec): the 429 body.
const textAgentHTTPLimited = "Terlalu banyak permintaan dari alamat ini; coba lagi dalam satu menit."

// uiHandler mounts the agent pairing and install endpoints next to the web UI.
// Agent binaries are served from <data dir>/bin, falling back to the panel's
// own executable for its architecture.
//
// Every request must name the panel in its Host header (see hostAllowed),
// and every response, the agent endpoints included, gets the security
// headers of web.SecurityHeaders.
func (p *Panel) uiHandler(deps agentapi.Deps) http.Handler {
	binDir := filepath.Join(p.opts.DataDir, "bin")
	hashes := agentapi.NewBinHashes(binDir)
	mux := http.NewServeMux()
	// The three routes agents use share one limit per address
	// (limitAgentHTTP), checked before anything else they do.
	mux.Handle("POST /agent/pair", p.limitAgentHTTP(agentapi.PairHandler(deps)))
	// A slow link may take longer than the WriteTimeout for these: each
	// write may take that long instead. The moving deadline applies before
	// the token is checked, to anyone; only a valid token gets a large
	// body, and a refusal is small enough to be written at once.
	mux.Handle("GET /agent/install", p.limitAgentHTTP(web.WriteProgress(p.writeTimeout, agentapi.InstallScriptHandler(deps, p.PublicURL, hashes))))
	mux.Handle("GET /agent/bin/{arch}", p.limitAgentHTTP(web.WriteProgress(p.writeTimeout, agentapi.BinaryHandler(deps, binDir))))
	deviceKey := p.box.DeriveKey(deviceKeyLabel)
	mux.Handle("/", web.NewRouter(web.Deps{
		Store:              p.Store,
		Hub:                p.Hub,
		Sessions:           p.Sessions,
		Limiter:            p.Limiter,
		UserLimiter:        p.UserLimiter,
		ConfirmLimiter:     p.ConfirmLimiter,
		ConfirmLongLimiter: p.ConfirmLongLimiter,
		DevicePairLimiter:  p.DevicePairLimiter,
		DeviceTotalLimiter: p.DeviceTotalLimiter,
		DeviceKey:          deviceKey[:],
		// A device cookie issued before the last reset-password is void.
		IssuedValid:         p.epoch.valid,
		PublicURL:           p.PublicURL,
		Events:              p.Broker,
		Now:                 p.now,
		Version:             p.opts.Version,
		InitialPasswordFile: p.initialPasswordPath(),
		WriteTimeout:        p.writeTimeout,
		Logger:              p.log,
		Orchestrator:        p.Orchestrator,
		Monitor:             p.Monitor,
		Settings:            settingsAdmin{st: p.Store, mon: p.Monitor},
		Telegram:            telegramAdmin{st: p.Store, box: p.box, n: p.Notifier},
		CertInfo:            p.certInfo,
		Certs:               p.certs,
		LocalServerID:       p.localID,
		// The same parameters as GET /agent/install, so the hash in the
		// pairing command is that of the script the endpoint serves.
		InstallScriptSHA256: func(token string) (string, error) {
			script, err := agentapi.RenderInstallScript(agentapi.NewInstallScriptParams(deps, p.PublicURL(), token, hashes))
			if err != nil {
				return "", err
			}
			sum := sha256.Sum256(script)
			return hex.EncodeToString(sum[:]), nil
		},
	}))
	// Headers outermost, so the 421 of a refused Host carries them too.
	return web.SecurityHeaders(web.RequireHost(p.hostAllowed)(mux))
}

// limitAgentHTTP lets at most agentHTTPPerMinute requests a minute from
// one address (the connection limit's key, addrKey: IPv6 per /64) through
// to next, over the three agent routes together. It runs before next
// reads the request: a refused request never reaches the pairing token
// (it is neither looked up nor used up) nor the moving write deadline of
// the downloads, and is answered at once, 429 with P39 as plain text and
// Retry-After: 60. Neither reads Retry-After: the install script prints
// the body of a refused download, the agent prints its own line for a 429
// (P64), and the pairing command's curl -f shows only the status (P65 in
// README and the guide explains it); the header is for any other client,
// and 60 is the most a client may have to wait (less late in a window). Every
// request let through counts, whatever next answers; a refused one does
// not. Loopback has the same limit. While 4096 addresses are counted in
// the current minute, a new address is refused too (SetMaxKeys).
func (p *Panel) limitAgentHTTP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !p.agentLimiter.Allow(remoteAddrKey(r.RemoteAddr)) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, textAgentHTTPLimited)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// localAddrsTTL is how long the list of local interface addresses is kept
// before it is read again (addresses can change, e.g. through DHCP).
const localAddrsTTL = 30 * time.Second

// hostAllowed reports whether host (from the Host header, port removed) names
// this panel: the public host, localhost, a loopback address, an address
// of one of the host's interfaces, or a name the HTTPS certificate is valid
// for (the extra names in Settings, the machine's host name, an uploaded
// certificate's names). Anything else is most likely a DNS name rebound to
// the panel's address by another site.
func (p *Panel) hostAllowed(host string) bool {
	if strings.EqualFold(host, p.opts.PublicHost) || strings.EqualFold(host, "localhost") {
		return true
	}
	if p.certs.coversHost(host) {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.Equal(net.ParseIP(p.opts.PublicHost)) {
		return true
	}
	p.addrMu.Lock()
	defer p.addrMu.Unlock()
	if p.now().Sub(p.localAddrsAt) >= localAddrsTTL {
		p.localAddrs, p.localAddrsAt = interfaceIPs(), p.now()
	}
	for _, a := range p.localAddrs {
		if a.Equal(ip) {
			return true
		}
	}
	return false
}

// interfaceIPs returns the addresses of the host's network interfaces.
func interfaceIPs() []net.IP {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	ips := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok {
			ips = append(ips, ipn.IP)
		}
	}
	return ips
}

// agentHandler serves the mTLS agent listener.
func agentHandler(deps agentapi.Deps) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /agent/ws", agentapi.WSHandler(deps))
	return mux
}
