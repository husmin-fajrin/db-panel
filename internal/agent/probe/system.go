package probe

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"time"
)

// System abstracts the host facilities Collect reads, so tests can fake them.
type System interface {
	ReadFile(path string) ([]byte, error)
	LookPath(file string) (string, error)
	// Exists reports whether path exists (for programs not on PATH).
	Exists(path string) bool
	Output(ctx context.Context, name string, args ...string) ([]byte, error)
	// OutputCleanEnv is Output with the environment CleanEnv(os.Environ(),
	// set...): for mysqld runs whose answer must not depend on the agent's
	// MYSQL_* variables (--print-defaults). Installers and the service's
	// start keep Output (spec 5.6, R-201).
	OutputCleanEnv(ctx context.Context, set []string, name string, args ...string) ([]byte, error)
	// OutputAs is OutputCleanEnv for a mysqld run that touches a data
	// directory: when the agent is root it runs under cred's ids only,
	// never root's, and is refused without them. It returns the program's
	// standard output and the start of its standard error.
	OutputAs(ctx context.Context, cred *syscall.Credential, set []string, name string, args ...string) (stdout, stderr []byte, err error)
	Hostname() (string, error)
	Statfs(path string) (totalBytes, freeBytes uint64, err error)
	Arch() string
}

// RealSystem returns a System backed by the running host.
func RealSystem() System { return realSystem{} }

type realSystem struct{}

func (realSystem) ReadFile(path string) ([]byte, error) { return os.ReadFile(path) }

func (realSystem) LookPath(file string) (string, error) { return exec.LookPath(file) }

func (realSystem) Exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (realSystem) Output(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).Output()
}

func (realSystem) OutputCleanEnv(ctx context.Context, set []string, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = CleanEnv(os.Environ(), set...)
	return cmd.Output()
}

const (
	// maxRunOutput and maxRunErrors bound what OutputAs keeps: the program
	// runs under ids another process may share, which could feed it without
	// end.
	maxRunOutput = 4 << 20
	maxRunErrors = 8 << 10
	// runWaitDelay bounds the wait for the output pipes after the program
	// exited or its context ended.
	runWaitDelay = 2 * time.Second
)

// errRunAsRoot refuses a run under root's ids.
var errRunAsRoot = errors.New("mysqld tidak dijalankan sebagai root")

var errOutputTooLarge = errors.New("output too large")

// limited keeps at most max bytes and drops the rest; over records that.
type limited struct {
	bytes.Buffer
	max  int
	over bool
}

func (l *limited) Write(p []byte) (int, error) {
	n := len(p)
	if room := l.max - l.Len(); n > room {
		p, l.over = p[:room], true
	}
	l.Buffer.Write(p)
	return n, nil
}

func (realSystem) OutputAs(ctx context.Context, cred *syscall.Credential, set []string, name string, args ...string) ([]byte, []byte, error) {
	if os.Geteuid() == 0 && (cred == nil || cred.Uid == 0 || cred.Gid == 0) {
		return nil, nil, errRunAsRoot
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = CleanEnv(os.Environ(), set...)
	cmd.Dir = "/"
	// A session of its own: no controlling terminal of root's to write into.
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: cred, Setsid: true, Pdeathsig: syscall.SIGKILL}
	cmd.WaitDelay = runWaitDelay
	stdout, stderr := &limited{max: maxRunOutput}, &limited{max: maxRunErrors}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := cmd.Run()
	if stdout.over {
		return nil, stderr.Bytes(), errOutputTooLarge
	}
	return stdout.Bytes(), stderr.Bytes(), err
}

func (realSystem) Hostname() (string, error) { return os.Hostname() }

func (realSystem) Statfs(path string) (uint64, uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	bsize := uint64(st.Bsize)
	return uint64(st.Blocks) * bsize, uint64(st.Bavail) * bsize, nil
}

func (realSystem) Arch() string { return runtime.GOARCH }
