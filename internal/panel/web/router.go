package web

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/auth"
	"github.com/husmin-fajrin/db-panel/internal/panel/hub"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/notify"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	webfs "github.com/husmin-fajrin/db-panel/web"
)

const msgInternal = "Terjadi kesalahan pada panel. Lihat log panel untuk detailnya."

// defaultLoginConcurrency caps how many password checks (bcrypt, ~0.3 s of
// CPU each) run at once: half the CPUs, at least 1 and at most 4. Further
// login attempts get 429 straight away.
var defaultLoginConcurrency = min(4, max(1, runtime.NumCPU()/2))

// Default per-username limit when Deps.UserLimiter is nil.
const (
	defaultUserMaxFailures = 20
	defaultUserWindow      = 15 * time.Minute
)

// Deps are the panel services the UI uses. All fields except Now, Version,
// Logger, CheckPassword, LoginConcurrency, the limiters other than Limiter,
// DeviceKey and IssuedValid are required.
// Sessions and the limiters are configured (TTL, limits) by the caller.
type Deps struct {
	Store    *store.Store
	Hub      *hub.Hub
	Sessions *auth.Sessions
	// Limiter counts every login attempt without a valid device cookie
	// per client address (ipKey).
	Limiter *auth.RateLimiter
	// UserLimiter counts failed logins (wrong password) per username, so
	// rotating source addresses does not buy more guesses for one account;
	// nil means 20 per 15 minutes.
	UserLimiter *auth.RateLimiter
	PublicURL   func() string // e.g. "https://192.168.1.10:8080", used in the pairing command
	Events      *Broker
	Now         func() time.Time // nil means time.Now
	Version     string
	// InitialPasswordFile is the absolute path of the file the panel wrote
	// the initial admin password to; "" turns the reminder off.
	InitialPasswordFile string
	Logger              *slog.Logger // nil means slog.Default()
	// ConfirmLimiter counts POST /confirm attempts per session key
	// (sessionKey); nil means 5 per minute.
	ConfirmLimiter *auth.RateLimiter
	// ConfirmLongLimiter counts them per session key too; nil means 20 per
	// 15 minutes.
	ConfirmLongLimiter *auth.RateLimiter
	// DevicePairLimiter counts logins with a valid device cookie per
	// device ID and address (ID + "|" + ipKey); nil means 5 per 15
	// minutes.
	DevicePairLimiter *auth.RateLimiter
	// DeviceTotalLimiter counts wrong passwords with a valid device
	// cookie per device ID, whatever the address; nil means 20 per 15
	// minutes.
	DeviceTotalLimiter *auth.RateLimiter
	// DeviceKey signs the device cookies; nil means no device cookie is
	// set or read.
	DeviceKey []byte
	// IssuedValid reports whether a device cookie issued at issued is
	// still valid (issued after the last password reset); nil means
	// always.
	IssuedValid func(issued time.Time) bool
	// CheckPassword compares a password with a stored hash; nil means
	// auth.CheckPassword. Tests replace it with a slow fake.
	CheckPassword func(hash, password string) bool
	// LoginConcurrency is the number of password checks allowed to run at
	// once; 0 means min(4, max(1, NumCPU/2)).
	LoginConcurrency int
	// InstallScriptSHA256 returns the sha256 (hex) of the install script
	// GET /agent/install serves for token. It goes into the pairing command,
	// so the operator's shell refuses a script changed on the way.
	InstallScriptSHA256 func(token string) (string, error)
	// Orchestrator connects MySQL and runs the prepare-master and
	// create-replica jobs.
	Orchestrator Orchestrator
	// Monitor holds the servers' health and answers Periksa sekarang and
	// Jangan ganggu.
	Monitor MonitorView
	// Settings loads and saves the monitoring settings (Pengaturan).
	Settings SettingsStore
	// Telegram reads the Telegram settings, stores the bot token sealed and
	// sends the test message.
	Telegram TelegramAdmin
	// CertInfo describes the panel's HTTPS certificate in use; nil means
	// none (tests).
	CertInfo func() CertInfo
	// Certs changes the panel's HTTPS certificate; nil refuses (tests).
	Certs CertAdmin
	// LocalServerID is the panel host's own server (0: none): it cannot be
	// deleted, and its agent is paired by install.sh, not from the UI.
	LocalServerID int64
}

// SettingsStore is what the settings page uses to read and change the
// monitoring settings.
type SettingsStore interface {
	Load() (monitor.Settings, error)
	// Save validates and stores the settings.
	Save(monitor.Settings) error
	// Reconfigure applies the stored settings to the monitor and the
	// online agents.
	Reconfigure()
}

// TelegramAdmin is what the settings page uses of the Telegram
// notifications; the panel seals the token with its key, which the UI
// never sees.
type TelegramAdmin interface {
	// LoadConfig returns the saved settings, the bot token opened.
	LoadConfig() (notify.Config, error)
	// SaveToken seals and stores the bot token; a malformed one is refused.
	SaveToken(token string) error
	// SendTest sends a test message; at most once per 10 s
	// (notify.ErrTestTooSoon).
	SendTest(ctx context.Context) error
}

// MonitorView is what the UI uses of the health monitor; the panel passes
// its *monitor.Monitor.
type MonitorView interface {
	View(serverID int64) (monitor.View, bool)
	Views() map[int64]monitor.View
	// CheckNow asks the agent for a fresh report; at most once per 10 s
	// per server.
	CheckNow(ctx context.Context, serverID int64) error
	// Snooze mutes the server's alert notifications until until; nil
	// clears it.
	Snooze(serverID int64, until *time.Time) error
	// ConfigureServer sends the server's agent its stored backup folder
	// (with the monitoring settings), in the background; an offline agent
	// gets it when it connects.
	ConfigureServer(ctx context.Context, serverID int64)
}

// The bundled fonts (static/fonts) are served as font/woff2 everywhere: Go's
// own type table lacks .woff2, and the host's mime.types may too.
func init() {
	if err := mime.AddExtensionType(".woff2", "font/woff2"); err != nil {
		panic("web: " + err.Error())
	}
}

// app carries the dependencies into the handlers.
type app struct {
	Deps
	render   *Renderer
	loginSem chan struct{} // one slot per running password check
	// deviceSem holds the password checks of logins with a valid device
	// cookie, apart from loginSem.
	deviceSem   chan struct{}
	devicePairs succeededPairs // device pairs that have logged in
	chain       chainCache     // the audit page's chain status
}

// NewRouter returns the UI handler. It does not serve the agent endpoints
// (/agent/...), which the panel mounts next to it. It panics if the embedded
// templates do not parse, which is a build defect caught by the tests.
func NewRouter(d Deps) http.Handler {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.CheckPassword == nil {
		d.CheckPassword = auth.CheckPassword
	}
	if d.LoginConcurrency <= 0 {
		d.LoginConcurrency = defaultLoginConcurrency
	}
	if d.UserLimiter == nil {
		d.UserLimiter = auth.NewRateLimiter(defaultUserMaxFailures, defaultUserWindow, d.Now)
	}
	if d.ConfirmLimiter == nil {
		d.ConfirmLimiter = auth.NewRateLimiter(defaultConfirmMax, defaultConfirmWindow, d.Now)
	}
	if d.ConfirmLongLimiter == nil {
		d.ConfirmLongLimiter = auth.NewRateLimiter(defaultConfirmLongMax, defaultConfirmLongWindow, d.Now)
	}
	if d.DevicePairLimiter == nil {
		d.DevicePairLimiter = auth.NewRateLimiter(defaultDevicePairMax, defaultDeviceWindow, d.Now)
	}
	if d.DeviceTotalLimiter == nil {
		d.DeviceTotalLimiter = auth.NewRateLimiter(defaultDeviceTotalMax, defaultDeviceWindow, d.Now)
	}
	if d.IssuedValid == nil {
		d.IssuedValid = func(time.Time) bool { return true }
	}
	if d.CertInfo == nil {
		d.CertInfo = func() CertInfo { return CertInfo{} }
	}
	if d.Certs == nil {
		d.Certs = noCerts{}
	}
	render, err := NewRenderer()
	if err != nil {
		panic("web: " + err.Error())
	}
	render.logger = d.Logger
	a := &app{Deps: d, render: render, loginSem: make(chan struct{}, d.LoginConcurrency),
		deviceSem: make(chan struct{}, deviceLoginConcurrency)}

	static, err := fs.Sub(webfs.FS, "static")
	if err != nil {
		panic("web: " + err.Error())
	}
	login := auth.RequireLogin(d.Sessions, "/login")
	authed := func(h http.HandlerFunc) http.Handler { return login(h) }
	post := func(h http.Handler) http.Handler { return sameOrigin(limitForm(h)) }
	authedPost := func(h http.HandlerFunc) http.Handler { return login(post(h)) }

	mux := http.NewServeMux()
	mux.Handle("GET /static/", cacheFor(time.Hour, http.StripPrefix("/static/", http.FileServerFS(noDirFS{static}))))
	mux.HandleFunc("GET /login", a.loginForm)
	mux.Handle("POST /login", post(http.HandlerFunc(a.login)))
	mux.Handle("POST /logout", post(http.HandlerFunc(a.logout)))
	mux.Handle("GET /{$}", authed(a.dashboard))
	mux.Handle("POST /confirm", authedPost(a.issueConfirm))
	mux.Handle("GET /servers", authed(a.listServers))
	mux.Handle("GET /servers/new", authed(a.newServerForm))
	mux.Handle("POST /servers", authedPost(a.createServer))
	mux.Handle("GET /servers/{id}", authed(a.serverDetail))
	mux.Handle("POST /servers/{id}/token", authedPost(a.newToken))
	mux.Handle("POST /servers/{id}/delete", authedPost(a.deleteServer))
	mux.Handle("POST /servers/{id}/mysql/connect", authedPost(a.connectMySQL))
	mux.Handle("POST /servers/{id}/mysql/refresh", authedPost(a.refreshMySQL))
	mux.Handle("POST /servers/{id}/prepare-master", authedPost(a.prepareMaster))
	mux.Handle("POST /servers/{id}/mysql-tls", authedPost(a.installMySQLTLS))
	mux.Handle("POST /servers/{id}/check", authedPost(a.checkServer))
	mux.Handle("POST /servers/{id}/snooze", authedPost(a.snoozeServer))
	mux.Handle("POST /servers/{id}/backup", authedPost(a.saveServerBackup))
	mux.Handle("GET /servers/{id}/status-fragment", authed(a.statusFragment))
	mux.Handle("GET /servers/{id}/connections-fragment", authed(a.connectionsFragment))
	mux.Handle("POST /servers/{id}/leftover", authedPost(a.startLeftover))
	mux.Handle("POST /servers/{id}/salvage", authedPost(a.startSalvage))
	mux.Handle("GET /servers/{id}/salvage/{name}", authed(a.salvageDownload))
	mux.Handle("POST /servers/{id}/salvage/{name}/delete", authedPost(a.salvageDelete))
	mux.Handle("GET /replikasi", authed(a.replication))
	mux.Handle("GET /masters/{id}", authed(a.masterDetail))
	mux.Handle("POST /masters/{id}/source", authedPost(a.setMasterSource))
	mux.Handle("POST /masters/{id}/unlock", authedPost(a.unlockMaster))
	mux.Handle("POST /masters/{id}/tighten-tls", authedPost(a.tightenTLS))
	mux.Handle("GET /masters/{id}/promote", authed(a.promoteForm))
	mux.Handle("POST /masters/{id}/promote", authedPost(a.startPromote))
	mux.Handle("GET /masters/{id}/cutover", authed(a.cutoverPage))
	mux.Handle("POST /masters/{id}/cutover/done", authedPost(a.cutoverDone))
	mux.Handle("GET /masters/{id}/replicas/new", authed(a.newReplicaForm))
	mux.Handle("POST /masters/{id}/replicas", authedPost(a.createReplica))
	mux.Handle("GET /replicas/{id}", authed(a.replicaDetail))
	mux.Handle("GET /replicas/{id}/databases", authed(a.replicaDatabases))
	mux.Handle("POST /replicas/{id}/databases/add", authedPost(a.addReplicaDatabases))
	mux.Handle("POST /replicas/{id}/databases/remove", authedPost(a.removeReplicaDatabases))
	mux.Handle("POST /replicas/{id}/stop", authedPost(a.stopReplica))
	mux.Handle("POST /replicas/{id}/start", authedPost(a.startReplica))
	mux.Handle("POST /replicas/{id}/relock", authedPost(a.relockReplica))
	mux.Handle("POST /replicas/{id}/resync/prepare", authedPost(a.prepareResync))
	mux.Handle("POST /replicas/{id}/resync", authedPost(a.resyncReplica))
	mux.Handle("POST /replicas/{id}/detach", authedPost(a.detachReplica))
	mux.Handle("POST /replicas/{id}/repoint", authedPost(a.repointReplica))
	mux.Handle("GET /jobs", authed(a.listJobs))
	mux.Handle("GET /jobs/{id}", authed(a.jobDetail))
	mux.Handle("GET /jobs/{id}/log", authed(a.jobLog))
	mux.Handle("POST /jobs/{id}/approve", authedPost(a.approveJob))
	mux.Handle("POST /jobs/{id}/retry", authedPost(a.retryJob))
	mux.Handle("POST /jobs/{id}/retry/prepare", authedPost(a.prepareRetry))
	mux.Handle("POST /jobs/{id}/cancel", authedPost(a.cancelJob))
	// "Buka kunci promote" (K11): no confirmation token, no gate.
	mux.Handle("POST /jobs/{id}/unlock-lock", authedPost(a.unlockPromoteLock))
	mux.Handle("GET /alerts", authed(a.alertsPage))
	mux.Handle("GET /alerts/count", authed(a.alertCount))
	mux.Handle("GET /settings", authed(a.showSettings))
	mux.Handle("POST /settings", authedPost(a.saveSettings))
	mux.Handle("POST /settings/telegram-test", authedPost(a.testTelegram))
	mux.Handle("POST /settings/panel-key-backed-up", authedPost(a.markPanelKeyBackedUp))
	mux.Handle("POST /settings/audit-forwarded", authedPost(a.markAuditForwarded))
	mux.Handle("POST /settings/cert", authedPost(a.uploadCert))
	mux.Handle("POST /settings/cert-panel", authedPost(a.usePanelCert))
	mux.Handle("POST /settings/cert-names", authedPost(a.saveCertNames))
	mux.Handle("POST /settings/cert-notice-close", authedPost(a.closeCertNotice))
	mux.Handle("POST /settings/base-url-https", authedPost(a.baseURLToHTTPS))
	// The certificate page and its download need no login: they are what
	// a browser that does not trust the panel yet must reach, also over
	// plain HTTP.
	mux.HandleFunc("GET /sertifikat", a.certPage)
	mux.HandleFunc("GET /sertifikat/dbpanel-panel.crt", a.certDownload)
	mux.Handle("GET /audit", authed(a.auditLog))
	mux.Handle("GET /panduan", authed(a.guidePage))
	mux.Handle("GET /events", login(d.Events.forSessions(d.Sessions)))
	return SecurityHeaders(mux)
}

// contentSecurityPolicy allows nothing by default and then each kind of
// resource the UI loads, from the panel itself only: scripts, styles,
// images, fonts and connections (fetch, the /events stream). No inline
// script or style, no eval (the UI uses the CSP build of Alpine.js), no
// framing, no workers. img-src data: is for daisyUI's inline SVG icons in
// app.css. TestCSPCoversEveryResourceType checks the templates, the CSS
// and the JS against it.
const contentSecurityPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; " +
	"font-src 'self'; connect-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; " +
	"form-action 'self'; worker-src 'none'; manifest-src 'self'"

// permissionsPolicy turns off browser features the panel never uses
// (app.js and Alpine.js use none of them: no full screen, media, sensors,
// credentials or fonts API). clipboard-write stays allowed: the copy
// buttons need it.
const permissionsPolicy = "camera=(), microphone=(), geolocation=(), payment=(), usb=(), serial=(), hid=(), " +
	"bluetooth=(), display-capture=(), clipboard-read=(), accelerometer=(), gyroscope=(), magnetometer=(), " +
	"midi=(), fullscreen=(), picture-in-picture=(), publickey-credentials-get=(), screen-wake-lock=(), " +
	"xr-spatial-tracking=(), autoplay=(), encrypted-media=(), idle-detection=(), local-fonts=(), " +
	"window-management=(), browsing-topics=()"

// noWriteDeadline clears w's write deadline for a long download.
// net/http sets it from the server's WriteTimeout when it reads each
// request, so this only affects the response being written.
func noWriteDeadline(w http.ResponseWriter) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
}

// NoWriteDeadline serves h with the write deadline cleared (see
// noWriteDeadline): for responses that may take longer than the UI
// server's WriteTimeout over a slow link.
func NoWriteDeadline(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		noWriteDeadline(w)
		h.ServeHTTP(w, r)
	})
}

// SecurityHeaders sets the baseline security headers on every UI and
// agent-bootstrap response. Cache-Control defaults to no-store (pages
// behind the login and anything carrying a pairing token); static assets
// replace it.
func SecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		// Not no-referrer: under it browsers send "Origin: null" on
		// same-origin form posts (Fetch spec), which sameOrigin must reject,
		// so nobody could log in. same-origin never sends a Referer (with a
		// pairing token in it) to another site either.
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Permissions-Policy", permissionsPolicy)
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Cross-Origin-Embedder-Policy", "require-corp")
		h.Set("Cache-Control", "no-store")
		h.Del("Server")
		if r.TLS != nil {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

const (
	msgMisdirected = "Alamat host tidak dikenal panel. Buka panel lewat alamat IP-nya atau nama host yang diatur dengan --public-host."
	msgTooLarge    = "Permintaan terlalu besar"
)

// RequireHost answers 421 Misdirected Request when allow rejects the
// request's Host header (without port), so a page on another site that
// rebinds its DNS name to the panel's address cannot use the browser to
// reach the panel (DNS rebinding).
func RequireHost(allow func(host string) bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			host := r.Host
			if h, _, err := net.SplitHostPort(host); err == nil {
				host = h
			}
			host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
			if host == "" || !allow(host) {
				http.Error(w, msgMisdirected, http.StatusMisdirectedRequest)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

const (
	maxFormBody     = 64 << 10
	formReadTimeout = 30 * time.Second
)

// limitForm caps a form post at 64 KiB read within 30 s, and parses it so
// that an oversized body is answered with 413 instead of being silently
// dropped by PostFormValue.
func limitForm(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Not every ResponseWriter supports deadlines (httptest); the size
		// cap still applies.
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(formReadTimeout))
		r.Body = http.MaxBytesReader(w, r.Body, maxFormBody)
		if err := r.ParseForm(); err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				http.Error(w, msgTooLarge, http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "permintaan tidak valid", http.StatusBadRequest)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// noDirFS hides directories, so the static file server answers 404 for
// them instead of listing their contents.
type noDirFS struct{ fs.FS }

func (f noDirFS) Open(name string) (fs.File, error) {
	file, err := f.FS.Open(name)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || info.IsDir() {
		file.Close()
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return file, nil
}

// initialPasswordFileIfExists returns the initial password file's path while
// the file exists, else "". A stat error other than "does not exist" (say
// permission denied) cannot show that the file is there, and the banner says
// it is, so it shows nothing; the error is logged.
func (a *app) initialPasswordFileIfExists() string {
	if _, err := os.Stat(a.InitialPasswordFile); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			a.Logger.Warn("check initial password file", "err", err)
		}
		return ""
	}
	return a.InitialPasswordFile
}

// page returns the layout fields for the current request.
func (a *app) page(r *http.Request) Page {
	p := Page{Username: auth.UsernameFrom(r.Context()), ThemeDefault: temaSistem,
		Active: activeMenu(r.URL.Path)}
	// The version is for logged-in admins (the sidebar); the pages without
	// login do not tell a visitor which release, and so which known
	// flaws, the panel has.
	if p.Username != "" {
		p.Version = a.Version
	}
	// The reminder to delete the initial password file is for logged-in
	// admins. The file is checked on every render and nothing is kept, so
	// the reminder is gone as soon as the file is.
	if p.Username != "" && a.InitialPasswordFile != "" {
		p.InitialPasswordFile = a.initialPasswordFileIfExists()
	}
	// The look applies to the pages without login too; a page still
	// renders without it.
	if kv, err := a.Store.GetSettings(store.SettingNamaInstansi, store.SettingTemaBawaan); err != nil {
		a.Logger.Warn("read look settings", "err", err)
	} else {
		if t := kv[store.SettingTemaBawaan]; validTema(t) {
			p.ThemeDefault = t
		}
		if p.Username != "" {
			p.Instansi = kv[store.SettingNamaInstansi]
		}
	}
	if p.Username != "" {
		ci := a.CertInfo()
		p.CertNotice, p.CertFallback = ci.CANeedsReinstall, ci.CustomFallback
		if p.CertNotice {
			p.CertIPURL = certIPURL(r, ci)
		}
		// The sidebar's alert badge; a page still renders without it.
		if open, err := a.Store.ListOpenAlerts(); err != nil {
			a.Logger.Warn("count open alerts", "err", err)
		} else {
			p.AlertCount = len(open)
		}
		// The sidebar's status box: every registered server, and those
		// whose agent is paired, connected and, for a monitored server,
		// not judged away by the monitor (agent offline, presumed down for
		// it, awaiting its first report). An unpaired server has no agent
		// and so counts as not connected.
		if servers, err := a.Store.ListServers(); err != nil {
			a.Logger.Warn("count servers", "err", err)
		} else {
			views := a.Monitor.Views()
			for _, s := range servers {
				p.ServersTotal++
				if !s.Paired || !a.Hub.IsOnline(s.ID) {
					continue
				}
				if v, ok := views[s.ID]; ok && v.Role != "" && v.AgentAway() {
					continue
				}
				p.ServersConnected++
			}
		}
	}
	return p
}

// internalError logs err and answers 500 without exposing details.
func (a *app) internalError(w http.ResponseWriter, what string, err error) {
	a.Logger.Error(what, "err", err)
	http.Error(w, msgInternal, http.StatusInternalServerError)
}

// cacheFor lets h's successful answers be cached for d. An error answer
// (a file the panel does not have) is no-store: Go's file server drops
// Cache-Control on its errors, and none must be left without one (WB-8).
func cacheFor(d time.Duration, h http.Handler) http.Handler {
	v := "public, max-age=" + strconv.Itoa(int(d.Seconds()))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", v)
		h.ServeHTTP(noStoreOnError{w}, r)
	})
}

// noStoreOnError sets Cache-Control: no-store on an answer of status 400
// or above, as its header is written.
type noStoreOnError struct{ http.ResponseWriter }

func (w noStoreOnError) WriteHeader(code int) {
	if code >= http.StatusBadRequest {
		w.Header().Set("Cache-Control", "no-store")
	}
	w.ResponseWriter.WriteHeader(code)
}
