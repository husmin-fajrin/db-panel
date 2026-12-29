package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/config"
	"github.com/husmin-fajrin/db-panel/internal/agent/probe"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Managed block markers in the main option file.
const (
	blockBegin = "# BEGIN dbpanel"
	blockEnd   = "# END dbpanel"
	// IncludeFile is the file written in Layout.IncludeDir. Files in an
	// included directory are read in name order and later ones win, so the
	// "zz-" prefix keeps it after stock files such as Ubuntu's mysqld.cnf.
	IncludeFile = "zz-dbpanel.cnf"
)

// NewRealHost discovers the host's MySQL layout and returns a Host for it.
// cfg.MySQLSocket overrides the discovered socket; cfg.MySQLRootPassword is
// used for the root fallback when creds holds no account. creds may be nil.
func NewRealHost(cfg config.Config, creds CredentialStore, sys probe.System, logger *slog.Logger) (Host, error) {
	l, err := DiscoverLayout(context.Background(), sys)
	if err != nil {
		return nil, err
	}
	if cfg.MySQLSocket != "" {
		l.Socket = cfg.MySQLSocket
	}
	h := newHost(l, creds, sys, logger)
	h.rootPassword = cfg.MySQLRootPassword
	h.svc = NewServiceController(l, sys, h.ping)
	return h, nil
}

// NewHost returns a Host for an already known layout and service controller.
// testmysql uses it for its instances; creds may be nil.
func NewHost(l Layout, svc ServiceController, creds CredentialStore, sys probe.System, logger *slog.Logger) Host {
	h := newHost(l, creds, sys, logger)
	h.svc = svc
	return h
}

func newHost(l Layout, creds CredentialStore, sys probe.System, logger *slog.Logger) *host {
	if logger == nil {
		logger = slog.Default()
	}
	return &host{l: l, creds: creds, sys: sys, logger: logger}
}

type host struct {
	l            Layout
	svc          ServiceController
	creds        CredentialStore
	rootPassword string
	socketLogin  *proto.ConnectParams // SocketHost: the login over the socket
	sys          probe.System
	logger       *slog.Logger
}

func (h *host) Layout() Layout             { return h.l }
func (h *host) Service() ServiceController { return h.svc }
func (h *host) OSFamily() string           { return probe.OSFamily(h.sys) }

func (h *host) Open(ctx context.Context) (*sql.DB, error) {
	if h.socketLogin != nil {
		return openSocket(ctx, h.l, *h.socketLogin)
	}
	return OpenDB(ctx, h.creds, h.l, h.rootPassword, h.logger)
}

// ping is the readiness check for WaitReady (ReadyCheck).
func (h *host) ping(ctx context.Context) error { return ReadyCheck(h.Open)(ctx) }

// ReadyCheck is a readiness check that logs in with open. A refused login
// (1045, 1698) counts as ready: the server answered. After CLONE or a dump
// of every database the stored account may be the donor's no longer, and
// the restart must not be reported as MySQL failing to start.
func ReadyCheck(open func(ctx context.Context) (*sql.DB, error)) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		db, err := open(ctx)
		if err != nil {
			if LoginRefused(err) {
				return nil
			}
			return err
		}
		return db.Close()
	}
}

func (h *host) WriteConfig(content string) (string, error) {
	if !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	path, block, err := managedConfigPath(h.l)
	if err != nil {
		return "", err
	}
	if !block {
		if err := writeFileAtomic(path, []byte(content), 0o644); err != nil {
			return writtenPath(path, err), err
		}
		return path, nil
	}
	old, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("baca %s: %w", path, err)
	}
	mode := os.FileMode(0o644)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	updated, err := replaceBlock(string(old), content)
	if err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	if err := writeFileAtomic(path, []byte(updated), mode); err != nil {
		return writtenPath(path, err), err
	}
	return path, nil
}

// writtenPath is WriteConfig's path beside a failed write: path when the
// content is in place all the same (ErrUnsynced), so that the caller can
// still validate it and put the old one back.
func writtenPath(path string, err error) string {
	if errors.Is(err, ErrUnsynced) {
		return path
	}
	return ""
}

// managedConfigPath is the file WriteConfig writes for l: IncludeDir/IncludeFile
// (block false), or ConfigFile, through symlinks, holding the managed block.
func managedConfigPath(l Layout) (path string, block bool, err error) {
	if l.IncludeDir != "" {
		return filepath.Join(l.IncludeDir, IncludeFile), false, nil
	}
	if l.ConfigFile == "" {
		return "", false, errors.New("file konfigurasi MySQL tidak diketahui")
	}
	path = l.ConfigFile
	// Write through symlinks (e.g. Debian alternatives) instead of replacing them.
	if p, err := filepath.EvalSymlinks(path); err == nil {
		path = p
	}
	return path, true, nil
}

// replaceBlock replaces the managed block in file with content, or appends
// a new block when there is none.
func replaceBlock(file, content string) (string, error) {
	block := blockBegin + "\n" + content + blockEnd + "\n"
	lines := strings.SplitAfter(file, "\n")
	begin, end := -1, -1
	for i, ln := range lines {
		switch strings.TrimSpace(ln) {
		case blockBegin:
			if begin >= 0 {
				return "", errors.New("blok dbpanel ganda; perbaiki file secara manual")
			}
			begin = i
		case blockEnd:
			if begin >= 0 && end < 0 {
				end = i
			}
		}
	}
	switch {
	case begin >= 0 && end < 0:
		return "", errors.New("blok dbpanel tidak ditutup (" + blockEnd + "); perbaiki file secara manual")
	case begin >= 0:
		return strings.Join(lines[:begin], "") + block + strings.Join(lines[end+1:], ""), nil
	}
	if file != "" && !strings.HasSuffix(file, "\n") {
		file += "\n"
	}
	if file != "" {
		file += "\n"
	}
	return file + block, nil
}

// writeFileAtomic replaces path with data through a temporary file in the
// same directory, keeping the old file's owner, and syncs the directory. An
// ErrUnsynced error means path holds data, but maybe not after a power loss.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	fail := func(err error) error { return fmt.Errorf("tulis %s: %w", path, err) }
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fail(err)
	}
	tmp := f.Name()
	defer os.Remove(tmp) // no-op after a successful rename
	if err := f.Chmod(mode); err != nil {
		f.Close()
		return fail(err)
	}
	if st, err := os.Stat(path); err == nil {
		if sys, ok := st.Sys().(*syscall.Stat_t); ok && (int(sys.Uid) != os.Geteuid() || int(sys.Gid) != os.Getegid()) {
			if err := f.Chown(int(sys.Uid), int(sys.Gid)); err != nil {
				f.Close()
				return fail(err)
			}
		}
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return fail(err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fail(err)
	}
	if err := f.Close(); err != nil {
		return fail(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fail(err)
	}
	if err := syncDirFn(filepath.Dir(path)); err != nil {
		return fail(fmt.Errorf("%w: %w", ErrUnsynced, err))
	}
	return nil
}

// validateTimeout bounds mysqld --validate-config: it runs as the MySQL
// account, which can stop it.
const validateTimeout = time.Minute

const (
	// textValidateOwner is P977.
	textValidateOwner = "konfigurasi MySQL tidak bisa divalidasi: pemilik direktori data %q tidak bisa dipakai (%v), dan agent tidak menjalankan mysqld sebagai root; periksa pemilik direktori data itu di server ini, lalu ulangi"
	// textValidatePartial is P978.
	textValidatePartial = "konfigurasi MySQL tidak bisa divalidasi penuh: akun pemilik direktori data tidak bisa membaca semua berkas opsi; buat berkas yang disebut di sini bisa dibaca akun itu, lalu ulangi: %s"
)

// skippedOptions is in mysqld's words when it gave up on an option file: it
// still exits 0 and validates the rest.
const skippedOptions = "Stopped processing the '"

// ValidateConfig runs mysqld --validate-config, which creates and deletes a
// file in the data directory and reads what was persisted there, as that
// directory's owner: never as root (probe/mysqld.go). Only its verdict is
// used.
func (h *host) ValidateConfig(ctx context.Context) error {
	var cred *syscall.Credential
	if os.Geteuid() == 0 {
		var err error
		if cred, err = dataDirOwner(h.l.DataDir); err != nil {
			return fmt.Errorf(textValidateOwner, h.l.DataDir, err)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, validateTimeout)
	defer cancel()
	// --defaults-file must be the first option.
	_, stderr, err := h.sys.OutputAs(ctx, cred, []string{"HOME=/nonexistent"}, h.l.MysqldPath, "--defaults-file="+h.l.ConfigFile, "--validate-config")
	said := strings.TrimSpace(string(stderr))
	if err != nil {
		if said != "" {
			return fmt.Errorf("konfigurasi MySQL tidak valid: %v: %s", err, said)
		}
		return fmt.Errorf("konfigurasi MySQL tidak valid: %v", err)
	}
	if strings.Contains(said, skippedOptions) {
		return fmt.Errorf(textValidatePartial, said)
	}
	return nil
}

func (h *host) DiskFree(path string) (free, total uint64, err error) {
	total, free, err = h.sys.Statfs(path)
	return free, total, err
}

// stderrTail bounds how much of a command's stderr ends up in its error.
const stderrTail = 4096

// serviceWaitDelay bounds how long ExecEnvAs waits, for a command run with
// cred, for its output and error pipes once its context ended or the
// command exited: a process the account left behind (one it could inject
// with ptrace) may hold them open forever.
const serviceWaitDelay = 2 * time.Second

// ErrNotStarted is wrapped by ExecEnvAs when the program never ran: the
// fork, the change of user or group ids, or the exec failed. The start's
// own error (its errno: EAGAIN when the account is at its process limit)
// is wrapped beside it. A program that ran and exited non-zero, or was
// stopped by its context, is not it.
var ErrNotStarted = errors.New("program tidak bisa dimulai")

func (h *host) Exec(ctx context.Context, stdin io.Reader, stdout io.Writer, name string, args ...string) error {
	return h.ExecEnv(ctx, nil, stdin, stdout, name, args...)
}

func (h *host) ExecEnv(ctx context.Context, env []string, stdin io.Reader, stdout io.Writer, name string, args ...string) error {
	return h.ExecEnvAs(ctx, nil, env, stdin, stdout, name, args...)
}

func (h *host) ExecEnvAs(ctx context.Context, cred *syscall.Credential, env []string, stdin io.Reader, stdout io.Writer, name string, args ...string) error {
	cmd := command(ctx, name, args...)
	if cred != nil {
		if cmd.SysProcAttr == nil {
			cmd.SysProcAttr = &syscall.SysProcAttr{}
		}
		cmd.SysProcAttr.Credential = cred
		cmd.WaitDelay = serviceWaitDelay
	}
	cmd.Stdin, cmd.Stdout = stdin, stdout
	cmd.Env = probe.CleanEnv(os.Environ(), env...)
	var stderr tailBuffer
	cmd.Stderr = &stderr
	err := cmd.Start()
	if err != nil && ctx.Err() == nil {
		return fmt.Errorf("%s gagal: %w: %w", name, ErrNotStarted, err)
	}
	if err == nil {
		err = cmd.Wait()
	}
	if err != nil {
		return fmt.Errorf("%s gagal: %v: %s", name, err, strings.TrimSpace(string(stderr.b)))
	}
	return nil
}

// tailBuffer keeps the last stderrTail bytes written to it.
type tailBuffer struct{ b []byte }

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > stderrTail {
		t.b = append(t.b[:0], t.b[len(t.b)-stderrTail:]...)
	}
	return len(p), nil
}

func (h *host) TCPReachable(ctx context.Context, host string, port int, timeout time.Duration) error {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	d := net.Dialer{Timeout: timeout}
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("tidak bisa terhubung ke %s: %v", addr, err)
	}
	return c.Close()
}

func (h *host) TempFile(pattern string, mode os.FileMode) (*os.File, error) {
	f, err := os.CreateTemp("", pattern)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(mode); err != nil {
		f.Close()
		os.Remove(f.Name())
		return nil, err
	}
	return f, nil
}
