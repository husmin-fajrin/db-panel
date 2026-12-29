package agent

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode"

	"github.com/coder/websocket"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/config"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/agent/probe"
	"github.com/husmin-fajrin/db-panel/internal/proto"
	"github.com/husmin-fajrin/db-panel/internal/secrets"
)

// TestPairRefusesPanelConfigDir: "agent pair" into a directory holding the
// panel's CA key would overwrite the panel host's config; it must stop
// before writing anything (and before contacting any panel).
func TestPairRefusesPanelConfigDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ca.key"), []byte("kunci"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := Main([]string{"pair", "--panel", "http://127.0.0.1:1", "--ca-sha256", testCAPin, "--token", "AAAAA-BBBBB-CCCCC", "--dir", dir}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1; stderr: %s", code, stderr.String())
	}
	want := "Direktori ini milik panel (ada ca.key)."
	if !strings.Contains(stderr.String(), want) {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("pair wrote into the panel's directory: %v", entries)
	}
}

func TestClosedByPanel(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{websocket.CloseError{Code: websocket.StatusNormalClosure}, true},
		{websocket.CloseError{Code: websocket.StatusGoingAway, Reason: "panel shutting down"}, true},
		{websocket.CloseError{Code: websocket.StatusPolicyViolation}, false},
		{errors.New("EOF"), false},
	} {
		if got := closedByPanel(tc.err); got != tc.want {
			t.Errorf("closedByPanel(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

// fakePairPanel records the token of each pairing request and refuses it,
// so "agent pair" exits 1 after sending it.
func fakePairPanel(t *testing.T) (url string, tokens <-chan string) {
	t.Helper()
	ch := make(chan string, 4)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req proto.PairRequest
		json.NewDecoder(r.Body).Decode(&req)
		ch <- req.Token
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"error":"token ditolak"}`))
	}))
	t.Cleanup(ts.Close)
	return ts.URL, ch
}

// testCAPin is a well-formed --ca-sha256 value.
var testCAPin = strings.Repeat("ab", 32)

// runPair runs "agent pair" with a CA pin and the given environment and stdin.
func runPair(t *testing.T, env map[string]string, in string, args ...string) (code int, stderr string, token string, sent bool) {
	t.Helper()
	return runPairNoPin(t, env, in, append([]string{"--ca-sha256", testCAPin}, args...)...)
}

// runPairNoPin is runPair without the default --ca-sha256.
func runPairNoPin(t *testing.T, env map[string]string, in string, args ...string) (code int, stderr string, token string, sent bool) {
	t.Helper()
	url, tokens := fakePairPanel(t)
	oldEnv, oldIn := getenv, stdin
	t.Cleanup(func() { getenv, stdin = oldEnv, oldIn })
	getenv = func(k string) string { return env[k] }
	stdin = strings.NewReader(in)
	var out, errb bytes.Buffer
	code = Main(append([]string{"pair", "--panel", url, "--dir", t.TempDir()}, args...), &out, &errb)
	select {
	case token = <-tokens:
		sent = true
	default:
	}
	return code, errb.String(), token, sent
}

const tokenWarning = "Peringatan: --token terlihat di daftar proses; gunakan DBPANEL_TOKEN"

// TestPairTokenFromEnv (SEC-02): the token comes from DBPANEL_TOKEN, not argv.
func TestPairTokenFromEnv(t *testing.T) {
	code, stderr, token, sent := runPair(t, map[string]string{"DBPANEL_TOKEN": "ENVTK-AAAAA-BBBBB"}, "")
	if code != 1 || !sent || token != "ENVTK-AAAAA-BBBBB" {
		t.Fatalf("code %d sent %v token %q stderr %q", code, sent, token, stderr)
	}
	if strings.Contains(stderr, "Peringatan") {
		t.Errorf("warning printed for the env token: %q", stderr)
	}
}

// TestPairTokenFromStdin (SEC-02): --token-stdin reads the first line.
func TestPairTokenFromStdin(t *testing.T) {
	code, stderr, token, sent := runPair(t, map[string]string{"DBPANEL_TOKEN": "IGNOR-EDXXX-XXXXX"},
		"  STDIN-AAAAA-BBBBB \nsisa\n", "--token-stdin")
	if code != 1 || !sent || token != "STDIN-AAAAA-BBBBB" {
		t.Fatalf("code %d sent %v token %q stderr %q", code, sent, token, stderr)
	}
	if code, stderr, _, sent := runPair(t, nil, "\n", "--token-stdin"); code != 2 || sent ||
		!strings.Contains(stderr, "token kosong") {
		t.Fatalf("empty stdin: code %d sent %v stderr %q", code, sent, stderr)
	}
}

// TestPairTokenFlagWarns (SEC-02): --token still works but warns.
func TestPairTokenFlagWarns(t *testing.T) {
	code, stderr, token, sent := runPair(t, nil, "", "--token", "FLAGT-AAAAA-BBBBB")
	if code != 1 || !sent || token != "FLAGT-AAAAA-BBBBB" {
		t.Fatalf("code %d sent %v token %q stderr %q", code, sent, token, stderr)
	}
	if !strings.Contains(stderr, tokenWarning) {
		t.Fatalf("stderr %q lacks %q", stderr, tokenWarning)
	}
}

// TestPairTokenMissingOrConflicting: no source, or two flags, is a usage error.
func TestPairTokenMissingOrConflicting(t *testing.T) {
	if code, stderr, _, sent := runPair(t, nil, ""); code != 2 || sent ||
		!strings.Contains(stderr, "DBPANEL_TOKEN") {
		t.Fatalf("no token: code %d sent %v stderr %q", code, sent, stderr)
	}
	if code, stderr, _, sent := runPair(t, nil, "X\n", "--token", "A", "--token-stdin"); code != 2 || sent {
		t.Fatalf("both flags: code %d sent %v stderr %q", code, sent, stderr)
	}
}

// TestCLIPairRequiresCAPin (SEC-23): without --ca-sha256 an on-path
// attacker could hand the agent its own CA, so "agent pair" refuses to run
// unless the operator explicitly opts out with --insecure-skip-ca-pin.
func TestCLIPairRequiresCAPin(t *testing.T) {
	env := map[string]string{"DBPANEL_TOKEN": "ENVTK-AAAAA-BBBBB"}
	code, stderr, _, sent := runPairNoPin(t, env, "")
	if code != 2 || sent || !strings.Contains(stderr, "--ca-sha256 wajib (lihat perintah pairing di panel)") {
		t.Fatalf("no pin: code %d sent %v stderr %q", code, sent, stderr)
	}
	for _, bad := range []string{"abc", strings.Repeat("zz", 32), strings.Repeat("ab", 33)} {
		if code, stderr, _, sent := runPairNoPin(t, env, "", "--ca-sha256", bad); code != 2 || sent {
			t.Errorf("--ca-sha256 %q: code %d sent %v stderr %q", bad, code, sent, stderr)
		}
	}
	if code, stderr, _, sent := runPairNoPin(t, env, "", "--ca-sha256", testCAPin, "--agent-addr", "tanpa-port"); code != 2 || sent {
		t.Errorf("bad --agent-addr: code %d sent %v stderr %q", code, sent, stderr)
	}

	code, stderr, token, sent := runPairNoPin(t, env, "", "--insecure-skip-ca-pin")
	if code != 1 || !sent || token != "ENVTK-AAAAA-BBBBB" {
		t.Fatalf("skip pin: code %d sent %v token %q stderr %q", code, sent, token, stderr)
	}
	if !strings.Contains(stderr, "Peringatan: verifikasi CA panel dimatikan") {
		t.Fatalf("skip pin: stderr %q lacks the warning", stderr)
	}

	code, stderr, _, sent = runPair(t, env, "", "--agent-addr", "192.0.2.10:8443")
	if code != 1 || !sent || strings.Contains(stderr, "Peringatan") {
		t.Fatalf("with pin: code %d sent %v stderr %q", code, sent, stderr)
	}
}

// noMySQLSystem is a host without any MySQL installation.
type noMySQLSystem struct{}

func (noMySQLSystem) ReadFile(string) ([]byte, error) { return nil, os.ErrNotExist }
func (noMySQLSystem) LookPath(string) (string, error) { return "", errors.New("not found") }
func (noMySQLSystem) Exists(string) bool              { return false }
func (noMySQLSystem) Output(context.Context, string, ...string) ([]byte, error) {
	return nil, errors.New("not found")
}
func (noMySQLSystem) OutputCleanEnv(context.Context, []string, string, ...string) ([]byte, error) {
	return nil, errors.New("not found")
}
func (noMySQLSystem) OutputAs(context.Context, *syscall.Credential, []string, string, ...string) ([]byte, []byte, error) {
	return nil, nil, errors.New("not found")
}
func (noMySQLSystem) Hostname() (string, error)             { return "h", nil }
func (noMySQLSystem) Statfs(string) (uint64, uint64, error) { return 0, 0, errors.New("no") }
func (noMySQLSystem) Arch() string                          { return "amd64" }

// TestRegisterMySQLWithoutMySQL: an agent on a server without MySQL still
// accepts mysql.status and answers that MySQL is missing.
func TestRegisterMySQLWithoutMySQL(t *testing.T) {
	reg := commands.NewRegistry()
	dir := t.TempDir()
	RegisterMySQL(reg, config.Config{}, dir, noMySQLSystem{}, jobs.NewRunner(nil, nil), slog.New(slog.DiscardHandler))
	for _, cmd := range []string{"mysql.status", "mysql.connect", "mysql.inventory"} {
		resp := reg.Dispatch(context.Background(), proto.Request{ID: "1", Cmd: cmd, Params: json.RawMessage(`{"user":"root"}`)})
		if resp.Error == nil || resp.Error.Message != "MySQL tidak ditemukan di server ini" {
			t.Fatalf("%s: response = %+v", cmd, resp)
		}
	}
	// The sealing key is its own file: agent.key is the TLS private key.
	if fi, err := os.Stat(filepath.Join(dir, "secrets.key")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("secrets.key: %v, %v", fi, err)
	}
}

// TestCLISetRoleAndSetSource: "agent set-role" and "agent set-source"
// write the pins (0644) the driver reads, validate their argument, and
// set-role unassigned removes both pins.
func TestCLISetRoleAndSetSource(t *testing.T) {
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return nil, mysql.ErrNoMysqld })
	dir := t.TempDir()
	run := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := Main(args, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if errors.Is(err, os.ErrNotExist) {
			return ""
		}
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	code, out, errOut := run("set-role", "master", "--dir", dir, "--ya")
	if code != 0 || !strings.Contains(out, "peran diperbarui; agent membacanya ulang pada perintah berikutnya") {
		t.Fatalf("set-role master = %d, %q, %q", code, out, errOut)
	}
	if got := read(mysql.RoleFile); got != "master\n" {
		t.Errorf("role file = %q", got)
	}
	if got := read(mysql.SourceFile); got != "" {
		t.Errorf("source file after set-role master = %q, want none", got)
	}
	if fi, err := os.Stat(filepath.Join(dir, mysql.RoleFile)); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("role file: %v, %v; want mode 0644", fi, err)
	}
	// --dir may come first too (master to replica asks: --ya).
	if code, _, errOut := run("set-role", "--dir", dir, "--ya", "replica"); code != 0 || read(mysql.RoleFile) != "replica\n" {
		t.Fatalf("set-role --dir DIR replica = %d, %q; role %q", code, errOut, read(mysql.RoleFile))
	}

	code, out, errOut = run("set-source", "10.0.0.5:3307", "--dir", dir)
	if code != 0 || !strings.Contains(out, "sumber diperbarui; agent membacanya ulang pada perintah berikutnya") {
		t.Fatalf("set-source = %d, %q, %q", code, out, errOut)
	}
	if got := read(mysql.SourceFile); got != "10.0.0.5:3307\n" {
		t.Errorf("source file = %q", got)
	}
	if code, _, errOut := run("set-source", "[fd00::1]:3306", "--dir", dir); code != 0 || read(mysql.SourceFile) != "[fd00::1]:3306\n" {
		t.Errorf("set-source IPv6 = %d, %q; source %q", code, errOut, read(mysql.SourceFile))
	}

	for _, args := range [][]string{
		{"set-role", "raja", "--dir", dir},
		{"set-role", "--dir", dir},
		{"set-role", "master", "replica", "--dir", dir},
		{"set-source", "10.0.0.5", "--dir", dir},
		{"set-source", "10.0.0.5:0", "--dir", dir},
		{"set-source", "10.0.0.5:70000", "--dir", dir},
		{"set-source", "a'b:3306", "--dir", dir},
		{"set-source", "fd00::1:3306", "--dir", dir},
		{"set-source", "--dir", dir},
	} {
		if code, _, errOut := run(args...); code != 2 || errOut == "" {
			t.Errorf("%q = %d, %q; want 2 with a message", args, code, errOut)
		}
	}
	if read(mysql.RoleFile) != "replica\n" || read(mysql.SourceFile) != "[fd00::1]:3306\n" {
		t.Errorf("pins changed by refused calls: %q, %q", read(mysql.RoleFile), read(mysql.SourceFile))
	}

	if code, _, errOut := run("set-role", "unassigned", "--dir", dir); code != 0 {
		t.Fatalf("set-role unassigned = %d, %q", code, errOut)
	}
	for _, name := range []string{mysql.RoleFile, mysql.SourceFile} {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s after set-role unassigned: %v", name, err)
		}
	}
}

// TestCLIPairWebPin: the HTTPS pin comes from DBPANEL_WEB_PIN (as the
// install script passes it) or --web-pin; a malformed one is a usage error
// and a wrong one stops before the token is sent.
func TestCLIPairWebPin(t *testing.T) {
	ch := make(chan string, 4)
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req proto.PairRequest
		json.NewDecoder(r.Body).Decode(&req)
		ch <- req.Token
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(ts.Close)
	pin := pinOf(t, ts)
	oldEnv := getenv
	t.Cleanup(func() { getenv = oldEnv })
	run := func(env map[string]string, args ...string) (int, string, bool) {
		getenv = func(k string) string { return env[k] }
		var out, errb bytes.Buffer
		code := Main(append([]string{"pair", "--panel", ts.URL, "--ca-sha256", testCAPin, "--dir", t.TempDir()}, args...), &out, &errb)
		select {
		case <-ch:
			return code, errb.String(), true
		default:
			return code, errb.String(), false
		}
	}
	tok := map[string]string{"DBPANEL_TOKEN": "ENVTK-AAAAA-BBBBB"}
	withPin := map[string]string{"DBPANEL_TOKEN": "ENVTK-AAAAA-BBBBB", "DBPANEL_WEB_PIN": pin}
	if code, stderr, sent := run(withPin); code != 1 || !sent || !strings.Contains(stderr, "token ditolak oleh panel") {
		t.Fatalf("pin from env: code %d sent %v stderr %q", code, sent, stderr)
	}
	if code, stderr, sent := run(tok, "--web-pin", pin); code != 1 || !sent {
		t.Fatalf("pin from flag: code %d sent %v stderr %q", code, sent, stderr)
	}
	for _, bad := range []string{"abc", "sha256//pendek", strings.Repeat("A", 44)} {
		if code, stderr, sent := run(tok, "--web-pin", bad); code != 2 || sent {
			t.Errorf("--web-pin %q: code %d sent %v stderr %q", bad, code, sent, stderr)
		}
	}
	wrong := map[string]string{"DBPANEL_TOKEN": "ENVTK-AAAAA-BBBBB", "DBPANEL_WEB_PIN": "sha256//" + strings.Repeat("A", 43) + "="}
	if code, stderr, sent := run(wrong); code != 1 || sent || !strings.Contains(stderr, "tidak cocok dengan pin") {
		t.Fatalf("wrong pin: code %d sent %v stderr %q", code, sent, stderr)
	}
}

// writeTokenFile writes a local-pair-token file ("<token>\n<pin>\n").
func writeTokenFile(t *testing.T, dir, content string) string {
	t.Helper()
	path := filepath.Join(dir, "local-pair-token")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestCLIPairTokenFile: "pair --token-file" takes the token and the web pin
// from the file the panel wrote, needs no --ca-sha256 (the pin authenticates
// the panel), keeps the file when pairing fails and refuses a file without
// a valid pin or a second token source.
func TestCLIPairTokenFile(t *testing.T) {
	ch := make(chan string, 4)
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req proto.PairRequest
		json.NewDecoder(r.Body).Decode(&req)
		ch <- req.Token
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(ts.Close)
	pin := pinOf(t, ts)
	run := func(content string, args ...string) (int, string, string) {
		dir := t.TempDir()
		path := writeTokenFile(t, dir, content)
		var out, errb bytes.Buffer
		code := Main(append([]string{"pair", "--panel", ts.URL, "--token-file", path, "--dir", dir}, args...), &out, &errb)
		if _, err := os.Stat(path); err != nil {
			t.Errorf("token file gone after a failed pairing: %v", err)
		}
		select {
		case tok := <-ch:
			return code, errb.String(), tok
		default:
			return code, errb.String(), ""
		}
	}
	if code, stderr, tok := run("FILET-AAAAA-BBBBB\n" + pin + "\n"); code != 1 || tok != "FILET-AAAAA-BBBBB" ||
		!strings.Contains(stderr, "token ditolak oleh panel") || strings.Contains(stderr, "Peringatan") {
		t.Fatalf("token file: code %d token %q stderr %q", code, tok, stderr)
	}
	wrong := "sha256//" + strings.Repeat("A", 43) + "="
	if code, stderr, tok := run("FILET-AAAAA-BBBBB\n" + wrong + "\n"); code != 1 || tok != "" ||
		!strings.Contains(stderr, "tidak cocok dengan pin") {
		t.Fatalf("wrong pin: code %d token %q stderr %q", code, tok, stderr)
	}
	for _, bad := range []string{"", "FILET-AAAAA-BBBBB\n", "FILET-AAAAA-BBBBB\nbukan-pin\n", "\n" + pin + "\n"} {
		if code, stderr, tok := run(bad); code != 2 || tok != "" {
			t.Errorf("file %q: code %d token %q stderr %q", bad, code, tok, stderr)
		}
	}
	if code, stderr, tok := run("FILET-AAAAA-BBBBB\n"+pin+"\n", "--token-stdin"); code != 2 || tok != "" {
		t.Errorf("--token-file with --token-stdin: code %d token %q stderr %q", code, tok, stderr)
	}
	if code, stderr, _ := run("FILET-AAAAA-BBBBB\n"+pin+"\n", "--token-file", "/tidak/ada"); code != 2 ||
		!strings.Contains(stderr, "/tidak/ada") {
		t.Errorf("missing file: code %d stderr %q", code, stderr)
	}
}

// TestRunPairsWithLocalTokenFirst: "dbpanel agent" on the panel host, with
// install.sh's local-pair-token and no agent.yaml yet, pairs first (here the
// panel refuses, so it stops) instead of reporting that it is not paired.
func TestRunPairsWithLocalTokenFirst(t *testing.T) {
	ch := make(chan string, 1)
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req proto.PairRequest
		json.NewDecoder(r.Body).Decode(&req)
		ch <- req.Token
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(ts.Close)
	dir := t.TempDir()
	writeTokenFile(t, dir, "LOCAL-AAAAA-BBBBB\n"+pinOf(t, ts)+"\n")
	var errb bytes.Buffer
	code := Main([]string{"--dir", dir, "--panel", ts.URL}, io.Discard, &errb)
	if code != 1 || !strings.Contains(errb.String(), "token ditolak oleh panel") {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	select {
	case tok := <-ch:
		if tok != "LOCAL-AAAAA-BBBBB" {
			t.Fatalf("token sent = %q", tok)
		}
	default:
		t.Fatal("no pairing request")
	}
}

// TestLockMasterKeepsLockWrittenMeanwhile (FR-14): a promote lock written
// between lock-master's check and its write (lockForPromote of a planned
// promotion) is not replaced by the CLI's lock.
func TestLockMasterKeepsLockWrittenMeanwhile(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	dir := t.TempDir()
	p, err := mysql.LoadPins(dir)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	old := cliMySQLHost
	cliMySQLHost = func(string) (mysql.Host, error) {
		// After lock-master checked for a lock, before it writes one.
		if err := p.WriteLock(mysql.PromoteLock{Candidate: "10.0.0.2:3306", Addr: "10.0.0.2", Deadline: deadline}); err != nil {
			t.Error(err)
		}
		return inst.Host(), nil
	}
	t.Cleanup(func() { cliMySQLHost = old })
	var stdout, stderr bytes.Buffer
	code := Main([]string{"lock-master", "--dir", dir}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "10.0.0.2:3306") {
		t.Errorf("lock-master racing a promote lock = %d, %q, %q; want 1 naming the other lock", code, stdout.String(), stderr.String())
	}
	l, ok, err := p.ReadLock()
	if !ok || err != nil || l.Candidate != "10.0.0.2:3306" || !l.Deadline.Equal(deadline) {
		t.Errorf("lock after the race = %+v, %v, %v; want the promote lock kept", l, ok, err)
	}
}

// TestUnlockMasterSaysWhatItBypasses (SA-11): unlock-master --ya of a
// promote lock with a candidate says that it opens without reading the
// candidate or the replicas the lock lists.
func TestUnlockMasterSaysWhatItBypasses(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	dir := t.TempDir()
	old := cliMySQLHost
	cliMySQLHost = func(string) (mysql.Host, error) { return inst.Host(), nil }
	t.Cleanup(func() { cliMySQLHost = old })
	p, err := mysql.LoadPins(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.SetRole("master"); err != nil {
		t.Fatal(err)
	}
	if err := p.WriteLock(mysql.PromoteLock{Candidate: "10.0.0.2:3306", Addr: "10.0.0.2", Deadline: time.Now().Add(time.Hour),
		Readable: []string{"10.0.0.3:3306"}}); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := Main([]string{"unlock-master", "--ya", "--dir", dir}, &stdout, &stderr); code != 0 {
		t.Fatalf("unlock-master --ya = %d, %q", code, stderr.String())
	}
	for _, want := range []string{"10.0.0.2:3306", "tanpa memeriksa", "10.0.0.3:3306", "dua master"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("unlock-master said %q, want it to name %q", stderr.String(), want)
		}
	}
}

// TestCLILockUnlockMaster: lock-master makes MySQL super_read_only, also
// across a restart (SET PERSIST), and writes the promote lock with no
// candidate ("cli") for 24 hours; a second lock-master is refused;
// unlock-master makes MySQL writable, clears the lock, and is idempotent.
func TestCLILockUnlockMaster(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	dir := t.TempDir()
	var gotDir string
	old := cliMySQLHost
	cliMySQLHost = func(d string) (mysql.Host, error) { gotDir = d; return inst.Host(), nil }
	t.Cleanup(func() { cliMySQLHost = old })
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return inst.Host(), nil })
	run := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := Main(args, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	vars := func() (ro, sro string) {
		t.Helper()
		db, err := sql.Open("mysql", inst.DSN())
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err := db.QueryRow("SELECT @@GLOBAL.read_only, @@GLOBAL.super_read_only").Scan(&ro, &sro); err != nil {
			t.Fatal(err)
		}
		return ro, sro
	}
	pins := func() *mysql.Pins {
		p, err := mysql.LoadPins(dir)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}

	// Only a master (or a server under a lock-master lock) is unlocked.
	for _, role := range []string{"replica", "quarantined", ""} {
		if role != "" {
			if code, _, errOut := run("set-role", role, "--ya", "--dir", dir); code != 0 {
				t.Fatalf("set-role %s = %d, %q", role, code, errOut)
			}
		}
		if code, _, errOut := run("unlock-master", "--dir", dir); code != 1 || !strings.Contains(errOut, "unlock-master tidak mengubah apa pun di sini") {
			t.Errorf("unlock-master on %q = %d, %q; want 1 and the refusal P351", role, code, errOut)
		}
		if role == "" {
			continue
		}
		if code, _, errOut := run("set-role", "unassigned", "--ya", "--dir", dir); code != 0 {
			t.Fatalf("set-role unassigned = %d, %q", code, errOut)
		}
	}
	if ro, sro := vars(); ro != "0" || sro != "0" {
		t.Fatalf("refused unlocks changed MySQL: read_only %s, super_read_only %s", ro, sro)
	}

	// A lock-master lock does not open a replica either: unlock-master
	// only offers to remove the lock file (P347), and with no answer (stdin
	// is empty) it removes nothing.
	if code, _, errOut := run("set-role", "replica", "--dir", dir); code != 0 {
		t.Fatalf("set-role replica = %d, %q", code, errOut)
	}
	if code, _, errOut := run("lock-master", "--dir", dir); code != 0 {
		t.Fatalf("lock-master on replica = %d, %q", code, errOut)
	}
	if code, out, errOut := run("unlock-master", "--dir", dir); code != 1 || !strings.Contains(out, "Server ini dipin sebagai replica dan dikunci dengan lock-master.") {
		t.Errorf("unlock-master on a locked replica = %d, stdout %q, stderr %q; want 1 and the question P347, cancelled", code, out, errOut)
	}
	if l, ok, err := pins().ReadLock(); err != nil || !ok || l.Candidate != mysql.CLILockCandidate {
		t.Errorf("lock after the cancelled question = %+v, %v, %v; want the lock-master lock kept", l, ok, err)
	}
	if _, sro := vars(); sro != "1" {
		t.Errorf("refused unlock on a locked replica: super_read_only %s, want 1", sro)
	}
	if code, _, errOut := run("set-role", "master", "--ya", "--dir", dir); code != 0 {
		t.Fatalf("set-role master = %d, %q", code, errOut)
	}
	if code, _, errOut := run("unlock-master", "--dir", dir); code != 0 {
		t.Fatalf("unlock-master on master = %d, %q", code, errOut)
	}
	if code, _, errOut := run("set-role", "unassigned", "--ya", "--dir", dir); code != 0 {
		t.Fatalf("set-role unassigned = %d, %q", code, errOut)
	}

	// An unpinned server locked with lock-master can be unlocked again.
	if code, _, errOut := run("lock-master", "--dir", dir); code != 0 {
		t.Fatalf("lock-master unpinned = %d, %q", code, errOut)
	}
	if code, _, errOut := run("unlock-master", "--dir", dir); code != 0 {
		t.Fatalf("unlock-master under its own lock = %d, %q", code, errOut)
	}
	if code, _, errOut := run("unlock-master", "--dir", dir); code != 1 {
		t.Errorf("unlock-master unpinned without a lock = %d, %q; want 1", code, errOut)
	}

	if code, _, errOut := run("set-role", "master", "--dir", dir); code != 0 {
		t.Fatalf("set-role master = %d, %q", code, errOut)
	}
	before := time.Now()
	code, out, errOut := run("lock-master", "--dir", dir)
	if code != 0 || !strings.Contains(out, "master dikunci") {
		t.Fatalf("lock-master = %d, %q, %q", code, out, errOut)
	}
	if gotDir != dir {
		t.Errorf("MySQL looked up in %q, want %q", gotDir, dir)
	}
	if ro, sro := vars(); ro != "1" || sro != "1" {
		t.Errorf("after lock-master: read_only %s, super_read_only %s; want 1, 1", ro, sro)
	}
	l, ok, err := pins().ReadLock()
	if err != nil || !ok || l.Candidate != "cli" || l.Deadline.Before(before.Add(24*time.Hour-time.Minute)) || l.Deadline.After(time.Now().Add(24*time.Hour+time.Minute)) {
		t.Errorf("lock after lock-master = %+v, %v, %v; want candidate cli, deadline in 24h", l, ok, err)
	}
	if code, _, errOut := run("lock-master", "--dir", dir); code != 1 || !strings.Contains(errOut, "sudah dikunci") {
		t.Errorf("second lock-master = %d, %q; want 1 and a refusal", code, errOut)
	}
	inst.Restart(t)
	if ro, sro := vars(); ro != "1" || sro != "1" {
		t.Errorf("after a restart: read_only %s, super_read_only %s; want 1, 1", ro, sro)
	}

	code, out, errOut = run("unlock-master", "--dir", dir)
	if code != 0 || !strings.Contains(out, unlockC7) {
		t.Fatalf("unlock-master = %d, %q, %q", code, out, errOut)
	}
	if ro, sro := vars(); ro != "0" || sro != "0" {
		t.Errorf("after unlock-master: read_only %s, super_read_only %s; want 0, 0", ro, sro)
	}
	if _, ok, err := pins().ReadLock(); ok || err != nil {
		t.Errorf("lock after unlock-master: %v, %v", ok, err)
	}
	if code, _, errOut := run("unlock-master", "--dir", dir); code != 0 {
		t.Errorf("second unlock-master = %d, %q; want 0", code, errOut)
	}
	inst.Restart(t)
	if ro, sro := vars(); ro != "0" || sro != "0" {
		t.Errorf("after unlock and a restart: read_only %s, super_read_only %s; want 0, 0", ro, sro)
	}
	if code, _, errOut := run("lock-master", "--dir", dir, "lagi"); code != 2 || errOut == "" {
		t.Errorf("lock-master with an argument = %d, %q; want 2", code, errOut)
	}
}

// unlockC7 is what unlock-master says once MySQL is open (text C7 of the
// 5b-3 spec).
const unlockC7 = "MySQL server ini bisa ditulis lagi, dan tetap begitu sesudah MySQL di-restart."

// TestUnlockMasterPrintsC7: unlock-master of a master locked with
// lock-master prints C7, and only C7, on stdout.
func TestUnlockMasterPrintsC7(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	dir := t.TempDir()
	old := cliMySQLHost
	cliMySQLHost = func(string) (mysql.Host, error) { return inst.Host(), nil }
	t.Cleanup(func() { cliMySQLHost = old })
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return inst.Host(), nil })
	if code, _, errOut := runCLI("set-role", "master", "--dir", dir); code != 0 {
		t.Fatalf("set-role master = %d, %q", code, errOut)
	}
	if code, _, errOut := runCLI("lock-master", "--dir", dir); code != 0 {
		t.Fatalf("lock-master = %d, %q", code, errOut)
	}
	code, out, errOut := runCLI("unlock-master", "--dir", dir)
	if code != 0 || out != unlockC7+"\n" {
		t.Errorf("unlock-master = %d, stdout %q, stderr %q; want 0 and stdout %q", code, out, errOut, unlockC7+"\n")
	}
}

// unlockC9 is the question unlock-master asks under a candidate's promote
// lock (text C9 of the 5b-3 spec), with the candidate and the deadline.
const unlockC9 = "Server ini dikunci untuk promote kandidat %s (tenggat %s). Perintah ini membuka kunci tanpa memeriksa kandidat itu atau replika lain; bila salah satunya sudah menjadi master, Anda akan punya dua master yang bisa ditulis. Ketik ya untuk melanjutkan, atau apa saja untuk membatalkan: "

const (
	unlockCancelledP3 = "Dibatalkan; kunci tidak dibuka."
	unlockChangedP4   = "Kunci promosi di server ini berubah selama Anda membaca; jalankan perintah ini lagi."
)

// unlockFixture is a real mysqld for unlock-master tests, with
// cliMySQLHost pointing at it.
type unlockFixture struct {
	t    *testing.T
	inst *testmysql.Instance
}

func newUnlockFixture(t *testing.T) *unlockFixture {
	t.Helper()
	inst := testmysql.Start(t, testmysql.Options{})
	old := cliMySQLHost
	cliMySQLHost = func(string) (mysql.Host, error) { return inst.Host(), nil }
	t.Cleanup(func() { cliMySQLHost = old })
	return &unlockFixture{t: t, inst: inst}
}

// flags reads read_only and super_read_only.
func (f *unlockFixture) flags() (ro, sro string) {
	f.t.Helper()
	db, err := sql.Open("mysql", f.inst.DSN())
	if err != nil {
		f.t.Fatal(err)
	}
	defer db.Close()
	if err := db.QueryRow("SELECT @@GLOBAL.read_only, @@GLOBAL.super_read_only").Scan(&ro, &sro); err != nil {
		f.t.Fatal(err)
	}
	return ro, sro
}

// server is a new agent directory pinned with role (none when ""), its
// MySQL locked with lock-master, then, when l has a candidate, under the
// promote lock l in place of lock-master's.
func (f *unlockFixture) server(role string, l mysql.PromoteLock) (string, *mysql.Pins) {
	f.t.Helper()
	dir := f.t.TempDir()
	p, err := mysql.LoadPins(dir)
	if err != nil {
		f.t.Fatal(err)
	}
	if role != "" {
		if err := p.SetRole(role); err != nil {
			f.t.Fatal(err)
		}
	}
	if code, _, errOut := runCLI("lock-master", "--dir", dir); code != 0 {
		f.t.Fatalf("lock-master = %d, %q", code, errOut)
	}
	if l.Candidate != "" {
		if err := p.WriteLock(l); err != nil {
			f.t.Fatal(err)
		}
	}
	return dir, p
}

// lockFile is the promote lock file of dir, as written.
func lockFile(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, mysql.LockFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(b)
}

func candidateLock() mysql.PromoteLock {
	return mysql.PromoteLock{Candidate: "10.0.0.2:3306", Addr: "10.0.0.2", Deadline: time.Now().Add(time.Hour).UTC().Truncate(time.Second),
		Readable: []string{"10.0.0.3:3306"}}
}

// wantC9 is what is printed for candidateLock(): P727 with the replica it
// records, then C9.
func wantC9(l mysql.PromoteLock) string {
	return "Replika yang tercatat di kunci ini dan tidak diperiksa perintah ini: 10.0.0.3:3306. Pastikan dulu tidak " +
		"satu pun dari mereka sudah menjadi master.\n" +
		fmt.Sprintf(unlockC9, l.Candidate, l.Deadline.Local().Format(time.RFC3339))
}

// TestUnlockMasterQuestionNamesLockReplicas: the question comes after the
// replicas the lock records, those silent at lock time marked, the list
// bounded; nothing is opened by reading it.
func TestUnlockMasterQuestionNamesLockReplicas(t *testing.T) {
	f := newUnlockFixture(t)
	setVar(t, &cliSeenPath, filepath.Join(t.TempDir(), "replicas-seen"))
	l := candidateLock()
	l.Unanswered = []mysql.UnansweredPeer{{Key: "10.0.0.7:3306", Addrs: []string{"10.0.0.7"}}}
	dir, _ := f.server("master", l)
	code, out, _ := runSetRole("tidak\n", "unlock-master", "--dir", dir)
	want := "Replika yang tercatat di kunci ini dan tidak diperiksa perintah ini: 10.0.0.3:3306, " +
		"10.0.0.7:3306 (tidak menjawab saat master dikunci). Pastikan dulu tidak satu pun dari mereka sudah menjadi master.\n"
	list, ask := strings.Index(out, want), strings.Index(out, "Ketik ya untuk melanjutkan")
	if code != 1 || list < 0 || ask < list {
		t.Errorf("code %d, stdout %q; want %q before the question", code, out, want)
	}
	if ro, sro := f.flags(); ro != "1" || sro != "1" {
		t.Errorf("read_only %s, super_read_only %s; want 1, 1", ro, sro)
	}

	l = candidateLock()
	for i := 4; i < 12; i++ {
		l.Readable = append(l.Readable, fmt.Sprintf("10.0.0.%d:3306", i))
	}
	dir, _ = f.server("master", l)
	_, out, _ = runSetRole("", "unlock-master", "--dir", dir)
	if !strings.Contains(out, "10.0.0.7:3306, dan 4 lainnya.") || strings.Contains(out, "10.0.0.8:3306") {
		t.Errorf("list not bounded: %q", out)
	}

	l = candidateLock()
	l.Readable = nil
	dir, _ = f.server("master", l)
	if _, out, _ = runSetRole("", "unlock-master", "--dir", dir); strings.Contains(out, "Replika yang tercatat") {
		t.Errorf("a lock that records none lists: %q", out)
	}
}

// TestUnlockMasterAsksUnderCandidateLock (spec 5.5, C9): under a
// candidate's promote lock unlock-master asks; only "ya" opens MySQL and
// removes the lock; any other answer, an empty line or no input at all
// cancels with P3 and exit 1, both flags and the lock file unchanged.
func TestUnlockMasterAsksUnderCandidateLock(t *testing.T) {
	f := newUnlockFixture(t)
	l := candidateLock()
	// candidateLock() is a lock of an older agent: P404 comes before the question.
	setVar(t, &cliSeenPath, filepath.Join(t.TempDir(), "replicas-seen"))
	question := wantP404Text("tidak diketahui", wantP404OldAgent, l.Candidate, "tidak ada") + "\n" +
		wantC9(l)

	for _, input := range []string{"y\n", "tidak\n", "\n", "", "ya tentu\n"} {
		dir, _ := f.server("master", l)
		before := lockFile(t, dir)
		code, out, errOut := runSetRole(input, "unlock-master", "--dir", dir)
		if code != 1 || out != question+unlockCancelledP3+"\n" || errOut != "" {
			t.Errorf("answer %q: code %d, stdout %q, stderr %q; want 1, C9 then P3", input, code, out, errOut)
		}
		if ro, sro := f.flags(); ro != "1" || sro != "1" {
			t.Errorf("answer %q: read_only %s, super_read_only %s; want 1, 1", input, ro, sro)
		}
		if after := lockFile(t, dir); after != before || after == "" {
			t.Errorf("answer %q: lock file %q, want %q unchanged", input, after, before)
		}
	}

	for _, input := range []string{"ya\n", "  ya  \n", "ya"} {
		dir, p := f.server("master", l)
		code, out, errOut := runSetRole(input, "unlock-master", "--dir", dir)
		if code != 0 || out != question+unlockC7+"\n" || errOut != "" {
			t.Errorf("answer %q: code %d, stdout %q, stderr %q; want 0, C9 then C7", input, code, out, errOut)
		}
		if ro, sro := f.flags(); ro != "0" || sro != "0" {
			t.Errorf("answer %q: read_only %s, super_read_only %s; want 0, 0", input, ro, sro)
		}
		if _, ok, err := p.ReadLock(); ok || err != nil {
			t.Errorf("answer %q: lock after unlock %v, %v; want none", input, ok, err)
		}
	}
}

// TestUnlockMasterYaFlagSkipsQuestion: --ya, before or after --dir,
// opens without asking (and without input), and still prints the
// Perhatian line naming what it bypasses.
func TestUnlockMasterYaFlagSkipsQuestion(t *testing.T) {
	f := newUnlockFixture(t)
	for _, yaFirst := range []bool{true, false} {
		dir, p := f.server("master", candidateLock())
		args := []string{"unlock-master", "--dir", dir, "--ya"}
		if yaFirst {
			args = []string{"unlock-master", "--ya", "--dir", dir}
		}
		code, out, errOut := runSetRole("", args...)
		if code != 0 || out != unlockC7+"\n" {
			t.Errorf("%v: code %d, stdout %q, stderr %q; want 0 and only C7", args, code, out, errOut)
		}
		for _, want := range []string{"Perhatian: kunci promosi untuk kandidat 10.0.0.2:3306", "10.0.0.3:3306", "dua master"} {
			if !strings.Contains(errOut, want) {
				t.Errorf("%v: stderr %q lacks %q", args, errOut, want)
			}
		}
		if ro, sro := f.flags(); ro != "0" || sro != "0" {
			t.Errorf("%v: read_only %s, super_read_only %s; want 0, 0", args, ro, sro)
		}
		if _, ok, err := p.ReadLock(); ok || err != nil {
			t.Errorf("%v: lock after unlock %v, %v; want none", args, ok, err)
		}
	}
}

// TestUnlockMasterYaNamesUnanswered: the replicas silent at lock time are
// in the sentence that lists what --ya bypasses.
func TestUnlockMasterYaNamesUnanswered(t *testing.T) {
	f := newUnlockFixture(t)
	l := candidateLock()
	l.Unanswered = []mysql.UnansweredPeer{{Key: "10.0.0.7:3306", Addrs: []string{"10.0.0.7"}}}
	dir, _ := f.server("master", l)
	code, _, errOut := runSetRole("", "unlock-master", "--dir", dir, "--ya")
	if want := "atau replika 10.0.0.3:3306, 10.0.0.7:3306"; code != 0 || !strings.Contains(errOut, want) {
		t.Errorf("code %d, stderr %q lacks %q", code, errOut, want)
	}
}

// TestUnlockMasterNoQuestionWithoutCandidateLock: a master without a lock,
// a master or unassigned server under a lock-master lock, open without a
// question and without input.
func TestUnlockMasterNoQuestionWithoutCandidateLock(t *testing.T) {
	f := newUnlockFixture(t)
	for _, role := range []string{"master", ""} {
		dir, p := f.server(role, mysql.PromoteLock{})
		code, out, errOut := runSetRole("", "unlock-master", "--dir", dir)
		if code != 0 || out != unlockC7+"\n" || errOut != "" {
			t.Errorf("lock-master lock, role %q: code %d, stdout %q, stderr %q; want 0 and only C7", role, code, out, errOut)
		}
		if ro, sro := f.flags(); ro != "0" || sro != "0" {
			t.Errorf("lock-master lock, role %q: read_only %s, super_read_only %s; want 0, 0", role, ro, sro)
		}
		if _, ok, err := p.ReadLock(); ok || err != nil {
			t.Errorf("lock-master lock, role %q: lock after unlock %v, %v; want none", role, ok, err)
		}
	}

	// A master without any lock (its MySQL locked by hand).
	dir, p := f.server("master", mysql.PromoteLock{})
	if err := p.ClearLock(); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := runSetRole("", "unlock-master", "--dir", dir); code != 0 || out != unlockC7+"\n" || errOut != "" {
		t.Errorf("no lock: code %d, stdout %q, stderr %q; want 0 and only C7", code, out, errOut)
	}
	if ro, sro := f.flags(); ro != "0" || sro != "0" {
		t.Errorf("no lock: read_only %s, super_read_only %s; want 0, 0", ro, sro)
	}
	// A server pinned otherwise: TestUnlockMasterOnNonMasterRemovesCandidateLockOnly
	// and TestUnlockMasterOnNonMasterOtherLocksAsToday.
}

// TestUnlockMasterLockChangedDuringQuestion (P4): the lock file is read
// again after "ya"; a lock removed, given another candidate or another
// deadline while root read the question opens nothing; nor does a role
// changed meanwhile.
func TestUnlockMasterLockChangedDuringQuestion(t *testing.T) {
	f := newUnlockFixture(t)
	l := candidateLock()
	other := l
	other.Candidate, other.Addr = "10.0.0.4:3306", "10.0.0.4"
	rearmed := l
	rearmed.Deadline = l.Deadline.Add(time.Hour)
	cli := mysql.PromoteLock{Candidate: mysql.CLILockCandidate, Deadline: l.Deadline}
	cases := []struct {
		name   string
		change func(t *testing.T, p *mysql.Pins)
		want   string
	}{
		{"lock removed", func(t *testing.T, p *mysql.Pins) {
			if err := p.ClearLock(); err != nil {
				t.Error(err)
			}
		}, unlockChangedP4},
		{"other candidate", func(t *testing.T, p *mysql.Pins) {
			if err := p.WriteLock(other); err != nil {
				t.Error(err)
			}
		}, unlockChangedP4},
		{"re-armed", func(t *testing.T, p *mysql.Pins) {
			if err := p.WriteLock(rearmed); err != nil {
				t.Error(err)
			}
		}, unlockChangedP4},
		{"lock-master lock", func(t *testing.T, p *mysql.Pins) {
			if err := p.WriteLock(cli); err != nil {
				t.Error(err)
			}
		}, unlockChangedP4},
		{"quarantined", func(t *testing.T, p *mysql.Pins) {
			if err := p.SetQuarantined("10.0.0.2:3306"); err != nil {
				t.Error(err)
			}
		}, "Peran server ini berubah selama Anda membaca; jalankan perintah ini lagi."},
	}
	for _, c := range cases {
		dir, p := f.server("master", l)
		var changed string // the lock file as the change left it
		in := &hookReader{r: strings.NewReader("ya\n"), f: func() { c.change(t, p); changed = lockFile(t, dir) }}
		var stdout, stderr bytes.Buffer
		code := RunCLI([]string{"unlock-master", "--dir", dir}, in, &stdout, &stderr)
		if code != 1 || stderr.String() != c.want+"\n" || strings.Contains(stdout.String(), unlockC7) {
			t.Errorf("%s: code %d, stdout %q, stderr %q; want 1 and %q", c.name, code, stdout.String(), stderr.String(), c.want)
		}
		if ro, sro := f.flags(); ro != "1" || sro != "1" {
			t.Errorf("%s: read_only %s, super_read_only %s; want 1, 1", c.name, ro, sro)
		}
		// The changed lock is left as the change wrote it.
		if after := lockFile(t, dir); after != changed {
			t.Errorf("%s: lock file %q after the refusal, want %q as the change left it", c.name, after, changed)
		}
	}
}

// resetPersistProblems reads every RESET PERSIST of src that is not in a
// whole-line // comment and returns what is wrong with each: no variable
// name follows (a bare RESET PERSIST resets every persisted variable, and
// a name built by concatenation or a format verb cannot be read here, so
// it fails too), or the variable is read_only or super_read_only.
// RESET PERSIST [IF EXISTS] <other name> passes.
func resetPersistProblems(src string) []string {
	var out []string
	for _, loc := range resetPersistRE.FindAllStringIndex(src, -1) {
		at, off := loc[0], loc[1]
		line := src[strings.LastIndex(src[:at], "\n")+1:]
		if strings.HasPrefix(strings.TrimSpace(line), "//") {
			continue
		}
		rest := strings.TrimLeftFunc(src[off:], unicode.IsSpace)
		if m := ifExistsRE.FindString(rest); m != "" {
			rest = strings.TrimLeftFunc(rest[len(m):], unicode.IsSpace)
		}
		end := 0
		for end < len(rest) && (rest[end] == '_' || rest[end] == '.' || rest[end] >= '0' && rest[end] <= '9' ||
			rest[end] >= 'a' && rest[end] <= 'z' || rest[end] >= 'A' && rest[end] <= 'Z') {
			end++
		}
		name := strings.ToLower(rest[:end])
		switch {
		case name == "":
			out = append(out, "no readable variable name after RESET PERSIST")
		case strings.HasSuffix(name, "read_only"):
			out = append(out, "RESET PERSIST of "+name)
		}
	}
	return out
}

// The words of the statement are separated by any white space, and MySQL
// ignores case.
var (
	resetPersistRE = regexp.MustCompile(`(?i)RESET\s+PERSIST`)
	ifExistsRE     = regexp.MustCompile(`(?i)^IF\s+EXISTS`)
)

func TestResetPersistProblems(t *testing.T) {
	for _, c := range []struct {
		src  string
		want int
	}{
		{`db.Exec("RESET PERSIST")`, 1},
		{`db.Exec("RESET PERSIST read_only")`, 1},
		{`db.Exec("RESET PERSIST IF EXISTS super_read_only")`, 1},
		{`db.Exec("reset persist if exists super_read_only")`, 1}, // MySQL ignores case
		{`db.Exec("RESET PERSIST @@persist.read_only")`, 1},
		{`db.Exec("RESET PERSIST IF EXISTS skip_replica_start")`, 0},
		{`db.Exec("RESET PERSIST skip_replica_start")`, 0},
		{`db.Exec("RESET PERSIST IF EXISTS %s")`, 1},
		{`db.Exec("RESET PERSIST " + name)`, 1},
		{"// RESET PERSIST read_only is never sent", 0},
		{"x := \"a\" // RESET PERSIST read_only", 1},
		// Any run of white space between the words is one separator.
		{`db.Exec("RESET PERSIST IF  EXISTS read_only")`, 1},
		{"db.Exec(\"RESET PERSIST IF\tEXISTS read_only\")", 1},
		{"db.Exec(`RESET PERSIST IF\nEXISTS super_read_only`)", 1},
		{"db.Exec(`RESET PERSIST IF \n\t EXISTS super_read_only`)", 1},
		{`db.Exec("RESET  PERSIST read_only")`, 1},
		{"db.Exec(\"RESET\tPERSIST read_only\")", 1},
		{"db.Exec(`RESET\nPERSIST super_read_only`)", 1},
		{"db.Exec(`RESET PERSIST\n\tread_only`)", 1},
		{`db.Exec("RESET PERSIST IF  EXISTS skip_replica_start")`, 0},
		{"db.Exec(`RESET\nPERSIST IF\tEXISTS skip_replica_start`)", 0},
	} {
		if got := len(resetPersistProblems(c.src)); got != c.want {
			t.Errorf("%q: %d problems %v, want %d", c.src, got, resetPersistProblems(c.src), c.want)
		}
	}
}

// TestNoResetPersistOfReadOnlyFlags (spec 5.4 item 2): no agent code
// takes read_only or super_read_only out of the persisted set; every
// path stores both explicitly (mysql.OpenWrites, mysql.LockWrites). The
// guard reads each RESET PERSIST statement, not the file: a statement
// for another variable passes, a bare one or an unreadable one fails.
func TestNoResetPersistOfReadOnlyFlags(t *testing.T) {
	err := filepath.WalkDir(".", func(path string, e os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, p := range resetPersistProblems(string(b)) {
			t.Errorf("%s: %s", path, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// startLockRig is a quarantined agent directory over a running MySQL whose
// start lock the guard has written.
type startLockRig struct {
	t    *testing.T
	inst *testmysql.Instance
	dir  string
	d    *mysql.Driver
	lock string
}

func newStartLockRig(t *testing.T) *startLockRig {
	t.Helper()
	r := &startLockRig{t: t, inst: testmysql.Start(t, testmysql.Options{}), dir: t.TempDir()}
	if code, _, errOut := runCLI("set-role", "quarantined", "--ya", "--dir", r.dir); code != 0 {
		t.Fatalf("set-role quarantined = %d, %q", code, errOut)
	}
	r.d = &mysql.Driver{Host: r.inst.Host(), PinDir: r.dir, SeenPath: filepath.Join(t.TempDir(), "seen"),
		SalvageDir: filepath.Join(t.TempDir(), "salvage")}
	r.d.Register(commands.NewRegistry())
	var err error
	if r.lock, err = mysql.StartLockPath(r.inst.Layout()); err != nil {
		t.Fatal(err)
	}
	r.tick()
	if line, file := r.lineAndFile(); !line || !file {
		t.Fatalf("start lock after the first tick: line=%v file=%v", line, file)
	}
	return r
}

func (r *startLockRig) tick() {
	r.t.Helper()
	if err := r.d.GuardTick(context.Background(), time.Now()); err != nil {
		r.t.Fatalf("GuardTick: %v", err)
	}
}

// lineAndFile reports whether my.cnf holds the agent's init_file line and
// the lock file exists, failing on a line without its file.
func (r *startLockRig) lineAndFile() (line, file bool) {
	r.t.Helper()
	b, err := os.ReadFile(r.inst.ConfigFile)
	if err != nil {
		r.t.Fatal(err)
	}
	line = strings.Contains(string(b), "\ninit_file="+r.lock+"\n")
	_, err = os.Stat(r.lock)
	file = err == nil
	if line && !file {
		r.t.Errorf("init_file line names %s, which does not exist", r.lock)
	}
	return line, file
}

func runCLI(args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := Main(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// nextMasterText is C11, asserted in full on every successful master path.
const nextMasterText = "Langkah berikutnya: bila MySQL di server ini masih baca-saja (read-only) dan server ini memang akan dipakai aplikasi sebagai master, pastikan master lain tidak lagi dipakai, lalu buka dengan: sudo dbpanel agent unlock-master"

// stubLayoutHost replaces cliLayoutHost for the test: without it set-role
// master would look at the MySQL configuration of this machine.
func stubLayoutHost(t *testing.T, fn func(config.Config) (mysql.Host, error)) {
	t.Helper()
	old := cliLayoutHost
	cliLayoutHost = fn
	t.Cleanup(func() { cliLayoutHost = old })
}

// noMysqldHost is a Host with no mysqld whose config sits in tmp.
func noMysqldHost(tmp string) mysql.Host {
	cnf := filepath.Join(tmp, "my.cnf")
	return mysql.NewHost(mysql.Layout{ConfigFile: cnf, ConfigFiles: []string{cnf}}, nil, nil, probe.RealSystem(), nil)
}

// writePinFiles writes pin files (mode 0644) into dir.
func writePinFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, v := range files {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// runSetRole runs the CLI with input on stdin.
func runSetRole(input string, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := RunCLI(args, strings.NewReader(input), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// failingConfigHost refuses every config write.
type failingConfigHost struct{ mysql.Host }

func (failingConfigHost) WriteConfig(string) (string, error) {
	return "", errors.New("disk penuh (test)")
}

// TestSetRoleReplicaWhileDownKeepsStartLock: set-role replica on a
// quarantined server whose MySQL is down only changes the pin; the guard
// keeps the start lock while MySQL cannot show read-only persisted.
func TestSetRoleReplicaWhileDownKeepsStartLock(t *testing.T) {
	r := newStartLockRig(t)
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) {
		t.Error("set-role replica looked up MySQL")
		return nil, errors.New("set-role replica must not look up MySQL")
	})
	r.inst.Stop(t)
	if code, _, errOut := runCLI("set-role", "replica", "--ya", "--dir", r.dir); code != 0 {
		t.Fatalf("set-role replica = %d, %q", code, errOut)
	}
	for range 3 {
		r.tick()
	}
	if line, file := r.lineAndFile(); !line || !file {
		t.Errorf("after three ticks as a replica with MySQL down: line=%v file=%v", line, file)
	}
}

// TestSetRoleMasterReleasesFirst: set-role master releases the start lock
// (line, then file) before it pins master; when the lock cannot be
// released the role stays as it was.
func TestSetRoleMasterReleasesFirst(t *testing.T) {
	r := newStartLockRig(t)
	role := func() string {
		b, _ := os.ReadFile(filepath.Join(r.dir, mysql.RoleFile))
		return strings.TrimSpace(string(b))
	}

	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return failingConfigHost{r.inst.Host()}, nil })
	code, _, errOut := runCLI("set-role", "master", "--ya", "--dir", r.dir)
	if code != 1 || !strings.Contains(errOut, "kunci start tidak bisa dilepas (") || !strings.Contains(errOut, "); peran tidak diubah") {
		t.Errorf("set-role master with the config unwritable = %d, %q; want 1 and the refusal", code, errOut)
	}
	if got := role(); got != "quarantined" {
		t.Errorf("role after the refusal = %q", got)
	}
	if line, file := r.lineAndFile(); !line || !file {
		t.Errorf("after the refusal: line=%v file=%v", line, file)
	}

	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return r.inst.Host(), nil })
	code, out, errOut := runCLI("set-role", "master", "--ya", "--dir", r.dir)
	if code != 0 {
		t.Fatalf("set-role master = %d, %q", code, errOut)
	}
	if !strings.Contains(out, "Kunci start dilepas: baris init_file dan berkas kuncinya dihapus dari konfigurasi MySQL.") ||
		!strings.Contains(out, nextMasterText) {
		t.Errorf("set-role master output = %q; want the release outcome and the next step", out)
	}
	if got := role(); got != "master" {
		t.Errorf("role = %q, want master", got)
	}
	if line, file := r.lineAndFile(); line || file {
		t.Errorf("after set-role master: line=%v file=%v; want released", line, file)
	}
}

// TestSetRoleMasterHalfDoneRelease: when the init_file line was removed
// but the lock file could not be, set-role says exactly that (C16), the
// role stays, and running it again finishes the release.
func TestSetRoleMasterHalfDoneRelease(t *testing.T) {
	r := newStartLockRig(t)
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return r.inst.Host(), nil })
	// A lock "file" that cannot be removed: a directory with an entry.
	if err := os.Remove(r.lock); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(r.lock, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runCLI("set-role", "master", "--ya", "--dir", r.dir)
	prefix := "Baris init_file sudah dihapus dari konfigurasi MySQL, tetapi berkas kunci start tidak bisa dihapus ("
	suffix := "); peran tidak diubah. Jalankan perintah ini lagi.\n"
	if code != 1 || !strings.HasPrefix(errOut, prefix) || !strings.HasSuffix(errOut, suffix) || strings.Count(errOut, "\n") != 1 ||
		!strings.Contains(errOut, r.lock) {
		t.Errorf("set-role master, file not removable = %d, stdout %q, stderr %q; want C16", code, out, errOut)
	}
	if b, _ := os.ReadFile(filepath.Join(r.dir, mysql.RoleFile)); strings.TrimSpace(string(b)) != "quarantined" {
		t.Errorf("role after the half-done release = %q", b)
	}
	if err := os.RemoveAll(r.lock); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runCLI("set-role", "master", "--ya", "--dir", r.dir); code != 0 {
		t.Errorf("set-role master again = %d, %q", code, errOut)
	}
}

// TestSetRoleMasterRefusedWhileConfigLocked: while another process holds
// the managed config's lock (the agent mid-write), set-role master does
// not release around it: it waits, then refuses and leaves the role and
// the start lock as they were.
func TestSetRoleMasterRefusedWhileConfigLocked(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out the config lock (30 s)")
	}
	r := newStartLockRig(t)
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return r.inst.Host(), nil })
	f, err := os.OpenFile(filepath.Join(filepath.Dir(r.inst.ConfigFile), mysql.ConfigLockFile), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := runCLI("set-role", "master", "--ya", "--dir", r.dir)
	if code != 1 || !strings.Contains(errOut, "kunci start tidak bisa dilepas (") || !strings.Contains(errOut, "kunci konfigurasi") ||
		!strings.Contains(errOut, "); peran tidak diubah") {
		t.Errorf("set-role master with the config locked = %d, %q; want 1 and the refusal", code, errOut)
	}
	if b, _ := os.ReadFile(filepath.Join(r.dir, mysql.RoleFile)); strings.TrimSpace(string(b)) != "quarantined" {
		t.Errorf("role after the refusal = %q", b)
	}
	if line, file := r.lineAndFile(); !line || !file {
		t.Errorf("after the refusal: line=%v file=%v", line, file)
	}
}

// TestForgetReplicaCLI: "agent forget-replica HOST" removes the host from
// the replicas-seen file and its entries from the standing promote lock's
// readable replicas, saying how many lock entries went; a host recorded
// nowhere is said so. With MySQL unreadable it says so and goes on, so a
// dead master keeps this exit.
func TestForgetReplicaCLI(t *testing.T) {
	dir := t.TempDir()
	seen := filepath.Join(t.TempDir(), "replicas-seen")
	oldSeen, oldHost := cliSeenPath, cliMySQLHost
	cliSeenPath = seen
	cliMySQLHost = func(string) (mysql.Host, error) { return nil, errors.New("mysqld mati") }
	t.Cleanup(func() { cliSeenPath, cliMySQLHost = oldSeen, oldHost })
	run := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := Main(args, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	if err := mysql.RecordReplicasSeen(seen, []string{"10.0.0.3", "10.0.0.4"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	p, err := mysql.LoadPins(dir)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	if err := p.WriteLock(mysql.PromoteLock{Candidate: "10.0.0.2:3306", Addr: "10.0.0.2", Deadline: deadline,
		Readable:   []string{"10.0.0.3:3306", "10.0.0.3:3307", "10.0.0.4:3306"},
		ReadableAt: map[string]string{"10.0.0.3:3306": "10.0.0.3", "10.0.0.3:3307": "10.0.0.3", "10.0.0.4:3306": "10.0.0.4"}}); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := run("forget-replica", "10.0.0.3", "--dir", dir)
	if code != 0 || !strings.Contains(out, "replika 10.0.0.3 dihapus dari daftar replika (2 entri kunci promosi ikut dihapus)") ||
		!strings.Contains(out, "Penjaga kunci promosi tidak lagi menunggu 10.0.0.3") {
		t.Errorf("forget-replica = %d, %q, %q", code, out, errOut)
	}
	if !strings.Contains(errOut, "Perhatian: MySQL server ini tidak bisa dibaca (mysqld mati), jadi tidak diperiksa apakah 10.0.0.3 masih tersambung ke server ini.") {
		t.Errorf("unreadable MySQL not said: %q", errOut)
	}
	if ok, err := mysql.ReplicaSeen(seen, "10.0.0.3"); ok || err != nil {
		t.Errorf("10.0.0.3 still seen: %v, %v", ok, err)
	}
	if ok, err := mysql.ReplicaSeen(seen, "10.0.0.4"); !ok || err != nil {
		t.Errorf("10.0.0.4 no longer seen: %v, %v", ok, err)
	}
	l, ok, err := p.ReadLock()
	if !ok || err != nil || strings.Join(l.Readable, ",") != "10.0.0.4:3306" || len(l.ReadableAt) != 1 || l.ReadableAt["10.0.0.4:3306"] != "10.0.0.4" ||
		l.Candidate != "10.0.0.2:3306" || !l.Deadline.Equal(deadline) {
		t.Errorf("lock after forget-replica = %+v, %v, %v", l, ok, err)
	}

	code, out, errOut = run("forget-replica", "--dir", dir, "10.0.0.3")
	if code != 1 || !strings.Contains(errOut, "10.0.0.3 tidak ada di daftar replika") {
		t.Errorf("forget-replica again = %d, %q, %q", code, out, errOut)
	}
	if code, _, errOut := run("forget-replica", "--dir", dir); code != 2 || !strings.Contains(errOut, "forget-replica <host>") {
		t.Errorf("forget-replica without a host = %d, %q", code, errOut)
	}
	if _, out, _ := run("help"); !strings.Contains(out, "dbpanel agent forget-replica <host> [--dir DIR]") {
		t.Errorf("usage lacks forget-replica: %s", out)
	}

	// host:port as the master_lock_kept alert names it (FR-9 a).
	code, out, errOut = run("forget-replica", "10.0.0.4:3306", "--dir", dir)
	if code != 0 || !strings.Contains(out, "replika 10.0.0.4 dihapus dari daftar replika (1 entri kunci promosi ikut dihapus)") {
		t.Errorf("forget-replica host:port = %d, %q, %q", code, out, errOut)
	}
	if ok, err := mysql.ReplicaSeen(seen, "10.0.0.4"); ok || err != nil {
		t.Errorf("10.0.0.4 still seen: %v, %v", ok, err)
	}
}

// TestForgetReplicaPortCLI (SA-4): "agent forget-replica-port PORT" removes
// one port from the replica-ports file; "semua" drops the unused ones and
// clears its full mark. It never needs MySQL.
func TestForgetReplicaPortCLI(t *testing.T) {
	dir := t.TempDir()
	ports := filepath.Join(t.TempDir(), "replica-ports-seen")
	// One replica host, on which none of the ports below listens.
	hosts := filepath.Join(t.TempDir(), "replicas-seen")
	if err := mysql.RecordReplicasSeen(hosts, []string{"127.0.0.1"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	oldPorts, oldHost, oldSeen := cliSeenPortsPath, cliMySQLHost, cliSeenPath
	cliSeenPortsPath, cliSeenPath = ports, hosts
	cliMySQLHost = func(string) (mysql.Host, error) {
		t.Error("forget-replica-port opened MySQL")
		return nil, errors.New("no")
	}
	t.Cleanup(func() { cliSeenPortsPath, cliMySQLHost, cliSeenPath = oldPorts, oldHost, oldSeen })
	run := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := Main(args, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	var many []int
	// up is a port on which the host answers as MySQL, so that its refusals
	// of the others prove them unused.
	up := mysqlPort(t)
	many = append(many, up)
	for p := 20000; p < 20019; p++ {
		many = append(many, p)
	}
	if err := mysql.RecordReplicaPortsSeen(ports, many, time.Now()); err == nil {
		t.Fatal("20 ports recorded without the full mark")
	}
	// What forgetting a port loses (R-119): a replica on it that is not
	// connected now is not recorded again by itself.
	const caution = "tidak masuk daftar lagi dengan sendirinya"
	code, out, errOut := run("forget-replica-port", "20000", "--dir", dir)
	if code != 0 || !strings.Contains(out, "port 20000 dihapus") || !strings.Contains(out, caution) {
		t.Errorf("forget-replica-port 20000 = %d, %q, %q", code, out, errOut)
	}
	if code, _, errOut := run("forget-replica-port", "20000", "--dir", dir); code != 1 || !strings.Contains(errOut, "port 20000 tidak ada di daftar port replika") {
		t.Errorf("forget-replica-port again = %d, %q", code, errOut)
	}
	if code, _, errOut := run("forget-replica-port", "bukan", "--dir", dir); code != 2 || !strings.Contains(errOut, "bukan port") {
		t.Errorf("forget-replica-port bukan = %d, %q", code, errOut)
	}
	code, out, errOut = run("forget-replica-port", "semua", "--dir", dir)
	if code != 0 {
		t.Errorf("forget-replica-port semua = %d, %q, %q", code, out, errOut)
	}
	// semua names what it removed: each port (the cap kept up and
	// 20000-20006, 20000 is gone already), the full mark, the file, and the
	// caution.
	for p := 20001; p <= 20006; p++ {
		if !strings.Contains(out, fmt.Sprintf("port %d: dihapus", p)) {
			t.Errorf("forget-replica-port semua does not name removed port %d: %q", p, out)
		}
	}
	for _, want := range []string{ports, "penuh", caution, "promosi terencana berikutnya"} {
		if !strings.Contains(out, want) {
			t.Errorf("forget-replica-port semua lacks %q: %q", want, out)
		}
	}
	if b, err := os.ReadFile(ports); err != nil || !strings.HasPrefix(string(b), fmt.Sprintf("%d ", up)) || strings.Contains(string(b), "2000") {
		t.Errorf("replica-ports-seen after semua = %q, %v; want only %d", b, err, up)
	}
	if code, out, errOut := run("forget-replica-port", fmt.Sprint(up), "--dir", dir); code != 0 {
		t.Fatalf("forget-replica-port %d = %d, %q, %q", up, code, out, errOut)
	}
	// An empty record: nothing removed, said plainly.
	code, out, errOut = run("forget-replica-port", "semua", "--dir", dir)
	if code != 1 || out != "" || !strings.Contains(errOut, "sudah kosong") || !strings.Contains(errOut, "tidak ada yang dihapus") ||
		!strings.Contains(errOut, ports) {
		t.Errorf("forget-replica-port semua on an empty record = %d, %q, %q", code, out, errOut)
	}
	// A file holding more ports than the agent's cap (written by hand or
	// by an older agent): every removed port is named, so the caution can
	// be acted on for each.
	lines := []string{fmt.Sprintf("%d %s", up, time.Now().UTC().Format(time.RFC3339))}
	for p := 30001; p <= 30012; p++ {
		lines = append(lines, fmt.Sprintf("%d %s", p, time.Now().UTC().Format(time.RFC3339)))
	}
	if err := os.WriteFile(ports, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = run("forget-replica-port", "semua", "--dir", dir)
	if code != 0 || !strings.Contains(out, caution) || strings.Contains(out, "daftar masih berisi") {
		t.Errorf("forget-replica-port semua of 12 ports = %d, %q, %q", code, out, errOut)
	}
	for p := 30001; p <= 30012; p++ {
		if !strings.Contains(out, fmt.Sprintf("port %d: dihapus", p)) {
			t.Errorf("forget-replica-port semua of 12 ports does not name %d: %q", p, out)
		}
	}
	// Only the full mark, no port: said plainly, with no caution about
	// ports "listed above" when none is listed.
	if err := os.WriteFile(ports, []byte("penuh "+time.Now().UTC().Format(time.RFC3339)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = run("forget-replica-port", "semua", "--dir", dir)
	if code != 0 || !strings.Contains(out, "tidak ada port di daftar; hanya tanda daftar port penuh yang dihapus") ||
		strings.Contains(out, "di atas") || strings.Contains(out, caution) || !strings.Contains(out, ports) {
		t.Errorf("forget-replica-port semua with only the full mark = %d, %q, %q", code, out, errOut)
	}
	_, out, _ = run("help")
	if !strings.Contains(out, "dbpanel agent forget-replica-port {<port>|semua} [--dir DIR]") {
		t.Errorf("usage lacks forget-replica-port: %s", out)
	}
	if !strings.Contains(strings.Join(strings.Fields(out), " "), "port replika yang tidak tersambung tidak masuk daftar lagi dengan sendirinya") {
		t.Errorf("usage of forget-replica-port lacks the caution: %s", out)
	}
}

// TestCLIApprove: "agent approve <kode>" shows the source and its address,
// asks, and writes the local approval only for "ya"; "approve batal" removes
// the approval and the request.
func TestCLIApprove(t *testing.T) {
	oldHost, oldNow := cliHostname, cliNow
	t.Cleanup(func() { cliHostname, cliNow = oldHost, oldNow })
	cliHostname = func() (string, error) { return "db-lama", nil }

	setup := func(t *testing.T, role string) (dir string, req mysql.RebuildRequest) {
		t.Helper()
		dir = t.TempDir()
		p, _ := mysql.LoadPins(dir)
		if err := p.SetRole(role); err != nil {
			t.Fatal(err)
		}
		if err := p.SetSource("127.0.0.1", 3306); err != nil {
			t.Fatal(err)
		}
		if role == "quarantined" {
			var err error
			if req, err = p.EnsureRebuildRequest(time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		return dir, req
	}
	run := func(in string, args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := RunCLI(args, strings.NewReader(in), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	exists := func(dir, name string) bool {
		_, err := os.Stat(filepath.Join(dir, name))
		return err == nil
	}

	t.Run("approved", func(t *testing.T) {
		dir, req := setup(t, "quarantined")
		code, out, errOut := run("ya\n", "approve", req.Code, "--dir", dir)
		if code != 0 {
			t.Fatalf("code = %d, stdout %q, stderr %q", code, out, errOut)
		}
		last := -1
		for _, want := range []string{"Server ini  : db-lama", "Sumber data : 127.0.0.1:3306", "Alamat IP   : 127.0.0.1",
			"SEMUA data MySQL di server ini dibuang",
			"Data yang dibuang tidak bisa dikembalikan.\nSelama persetujuan berlaku (24 jam), panel juga boleh mengubah " +
				"pengaturan replikasi, akun replikasi, pengaturan dan sertifikat MySQL di server ini, dan memulai ulang MySQL.\n",
			"Periksa data tertinggal", "Ketik ya"} {
			i := strings.Index(out, want)
			if i < 0 || i < last {
				t.Fatalf("stdout lacks %q in order: %q", want, out)
			}
			last = i
		}
		if !strings.Contains(out, "Disetujui sampai ") {
			t.Errorf("stdout = %q, want Disetujui sampai", out)
		}
		a, ok, err := mysqlLoad(t, dir).ReadRebuildApproval()
		if err != nil || !ok {
			t.Fatalf("approval = %v, %v", ok, err)
		}
		if a.Source != "127.0.0.1:3306" || a.Addr != "127.0.0.1" || a.Expires.Sub(a.Approved) != 24*time.Hour {
			t.Errorf("approval = %+v", a)
		}
		if exists(dir, mysql.RebuildRequestFile) {
			t.Error("request file still there")
		}
	})
	for name, in := range map[string]string{"y": "y\n", "empty input": ""} {
		t.Run("declined "+name, func(t *testing.T) {
			dir, req := setup(t, "quarantined")
			code, out, _ := run(in, "approve", req.Code, "--dir", dir)
			if code != 1 || !strings.Contains(out, "Dibatalkan; tidak ada yang disetujui.") {
				t.Errorf("code = %d, stdout %q", code, out)
			}
			if exists(dir, mysql.RebuildApprovalFile) || !exists(dir, mysql.RebuildRequestFile) {
				t.Error("approval written or request removed")
			}
		})
	}
	t.Run("wrong code", func(t *testing.T) {
		dir, req := setup(t, "quarantined")
		wrong := "000000"
		if req.Code == wrong {
			wrong = "000001"
		}
		code, _, errOut := run("ya\n", "approve", wrong, "--dir", dir)
		if code != 1 || !strings.Contains(errOut, "Kode salah.") || exists(dir, mysql.RebuildApprovalFile) {
			t.Errorf("code = %d, stderr %q", code, errOut)
		}
	})
	t.Run("no request", func(t *testing.T) {
		dir, req := setup(t, "quarantined")
		if err := mysqlLoad(t, dir).RemoveRebuildRequest(); err != nil {
			t.Fatal(err)
		}
		code, _, errOut := run("ya\n", "approve", req.Code, "--dir", dir)
		if code != 1 || !strings.Contains(errOut, "Tidak ada permintaan persetujuan yang berlaku") {
			t.Errorf("code = %d, stderr %q", code, errOut)
		}
	})
	t.Run("old request", func(t *testing.T) {
		dir, _ := setup(t, "quarantined")
		old := fmt.Sprintf(`{"code":"123456","source":"127.0.0.1:3306","created":%q}`, time.Now().Add(-31*time.Minute).Format(time.RFC3339))
		path := filepath.Join(dir, mysql.RebuildRequestFile)
		if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
		code, _, errOut := run("ya\n", "approve", "123456", "--dir", dir)
		if code != 1 || !strings.Contains(errOut, "Tidak ada permintaan persetujuan yang berlaku") {
			t.Errorf("code = %d, stderr %q", code, errOut)
		}
	})
	t.Run("replica", func(t *testing.T) {
		dir, _ := setup(t, "replica")
		code, _, errOut := run("ya\n", "approve", "123456", "--dir", dir)
		if code != 1 || !strings.Contains(errOut, "tidak dikarantina (peran: replica)") {
			t.Errorf("code = %d, stderr %q", code, errOut)
		}
	})
	t.Run("batal", func(t *testing.T) {
		dir, _ := setup(t, "quarantined")
		p := mysqlLoad(t, dir)
		if err := p.WriteRebuildApproval(mysql.NewRebuildApproval("127.0.0.1:3306", "127.0.0.1", time.Now())); err != nil {
			t.Fatal(err)
		}
		code, out, errOut := run("", "approve", "batal", "--dir", dir)
		if code != 0 || !strings.Contains(out, "dihapus") {
			t.Fatalf("code = %d, stdout %q, stderr %q", code, out, errOut)
		}
		if exists(dir, mysql.RebuildRequestFile) || exists(dir, mysql.RebuildApprovalFile) {
			t.Error("files still there")
		}
	})
	t.Run("no argument", func(t *testing.T) {
		if code, _, _ := run("", "approve"); code != 2 {
			t.Errorf("code = %d, want 2", code)
		}
	})
}

func mysqlLoad(t *testing.T, dir string) *mysql.Pins {
	t.Helper()
	p, err := mysql.LoadPins(dir)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// hookReader runs f when it is first read, then reads from r.
type hookReader struct {
	r    io.Reader
	f    func()
	done bool
}

func (h *hookReader) Read(p []byte) (int, error) {
	if !h.done {
		h.done = true
		h.f()
	}
	return h.r.Read(p)
}

func approveSetup(t *testing.T, source string) (dir string, req mysql.RebuildRequest) {
	t.Helper()
	dir = t.TempDir()
	p := mysqlLoad(t, dir)
	host, port, err := mysql.ParseSource(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.SetRole("quarantined"); err != nil {
		t.Fatal(err)
	}
	if err := p.SetSource(host, port); err != nil {
		t.Fatal(err)
	}
	if req, err = p.EnsureRebuildRequest(time.Now()); err != nil {
		t.Fatal(err)
	}
	return dir, req
}

func approveRun(in io.Reader, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := RunCLI(args, in, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// TestCLIApproveRecheckAfterYes: a request that changed or went away while
// root read the screen is refused (B8) and nothing is approved.
func TestCLIApproveRecheckAfterYes(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, dir string){
		"new code": func(t *testing.T, dir string) {
			body := fmt.Sprintf(`{"code":"999999","source":"127.0.0.1:3306","created":%q}`, time.Now().Format(time.RFC3339))
			path := filepath.Join(dir, mysql.RebuildRequestFile)
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"removed": func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, mysql.RebuildRequestFile)); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir, req := approveSetup(t, "127.0.0.1:3306")
			if name == "new code" && req.Code == "999999" {
				t.Skip("code collision")
			}
			in := &hookReader{r: strings.NewReader("ya\n"), f: func() { change(t, dir) }}
			code, _, errOut := approveRun(in, "approve", req.Code, "--dir", dir)
			if code != 1 || !strings.Contains(errOut, "Permintaan berubah selama Anda membaca; jalankan perintah ini lagi.") {
				t.Errorf("code = %d, stderr %q", code, errOut)
			}
			if fileExists(filepath.Join(dir, mysql.RebuildApprovalFile)) {
				t.Error("approval written")
			}
		})
	}
}

func TestCLIApproveNoSource(t *testing.T) {
	dir := t.TempDir()
	if err := mysqlLoad(t, dir).SetRole("quarantined"); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := approveRun(strings.NewReader("ya\n"), "approve", "123456", "--dir", dir)
	if code != 1 || !strings.Contains(errOut, "Server ini dikarantina tanpa sumber yang dipin; pin master barunya dulu: sudo dbpanel agent set-source <host:port>") {
		t.Errorf("code = %d, stderr %q", code, errOut)
	}
}

// TestCLIApproveAddressErrors: a failed DNS lookup is B7 with the sentence
// once; any other failure to find the address is B9.
func TestCLIApproveAddressErrors(t *testing.T) {
	t.Run("DNS", func(t *testing.T) {
		dir, req := approveSetup(t, "nama-tidak-ada.invalid:3306")
		code, out, errOut := approveRun(strings.NewReader("ya\n"), "approve", req.Code, "--dir", dir)
		if code != 1 || strings.Count(errOut, "tidak ditemukan") != 1 ||
			!strings.Contains(errOut, "Alamat untuk nama sumber nama-tidak-ada.invalid:3306 tidak ditemukan (DNS: ") ||
			!strings.Contains(errOut, "); persetujuan tidak ditulis.") {
			t.Errorf("code = %d, stdout %q, stderr %q", code, out, errOut)
		}
	})
	t.Run("source address file", func(t *testing.T) {
		dir, req := approveSetup(t, "nama-tidak-ada.invalid:3306")
		path := filepath.Join(dir, mysql.SourceAddrFile)
		if err := os.WriteFile(path, []byte("10.0.0.9\n"), 0o666); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o666); err != nil {
			t.Fatal(err)
		}
		code, _, errOut := approveRun(strings.NewReader("ya\n"), "approve", req.Code, "--dir", dir)
		if code != 1 || strings.Contains(errOut, "(DNS") || !strings.Contains(errOut, "Pin server ini tidak bisa dibaca (") {
			t.Errorf("code = %d, stderr %q", code, errOut)
		}
	})
}

// TestCLIApproveSyslog: approve and approve batal each write one line to
// the system log with the source, address, expiry, request time and the
// invoking user, never the code; a log that cannot be written is a
// warning and changes nothing.
func TestCLIApproveSyslog(t *testing.T) {
	var lines []string
	logErr := error(nil)
	oldLog, oldEnv := cliSyslog, getenv
	t.Cleanup(func() { cliSyslog, getenv = oldLog, oldEnv })
	cliSyslog = func(line string) error {
		lines = append(lines, line)
		return logErr
	}
	getenv = func(k string) string {
		return map[string]string{"SUDO_USER": "budi", "SUDO_UID": "1001"}[k]
	}
	dir, req := approveSetup(t, "127.0.0.1:3306")
	code, out, errOut := approveRun(strings.NewReader("ya\n"), "approve", req.Code, "--dir", dir)
	if code != 0 || len(lines) != 1 {
		t.Fatalf("approve = %d (%q, %q), log lines %q", code, out, errOut, lines)
	}
	for _, want := range []string{"rebuild approval written", "source=127.0.0.1:3306", "addr=127.0.0.1", "expires=",
		"request_created=" + req.Created.UTC().Format(time.RFC3339), `user="budi"`, "sudo_uid=1001"} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("log line %q lacks %q", lines[0], want)
		}
	}
	if strings.Contains(lines[0], req.Code) {
		t.Errorf("log line %q holds the code", lines[0])
	}
	code, _, errOut = approveRun(strings.NewReader(""), "approve", "batal", "--dir", dir)
	if code != 0 || len(lines) != 2 || !strings.Contains(lines[1], "rebuild approval cancelled") ||
		!strings.Contains(lines[1], "source=127.0.0.1:3306") || !strings.Contains(lines[1], `user="budi"`) {
		t.Fatalf("cancel = %d (%q), log lines %q", code, errOut, lines)
	}

	// Without sudo: the uid.
	getenv = func(string) string { return "" }
	logErr = errors.New("no syslog")
	dir, req = approveSetup(t, "127.0.0.1:3306")
	code, out, errOut = approveRun(strings.NewReader("ya\n"), "approve", req.Code, "--dir", dir)
	if code != 0 || !strings.Contains(out, "Disetujui sampai") || !fileExists(filepath.Join(dir, mysql.RebuildApprovalFile)) {
		t.Errorf("approve with a failing log = %d, %q, %q", code, out, errOut)
	}
	if !strings.Contains(errOut, "no syslog") || !strings.Contains(lines[2], "uid="+strconv.Itoa(os.Getuid())) {
		t.Errorf("stderr %q, log line %q; want a warning and the uid", errOut, lines[2])
	}
}

// TestRunCLIWithSeams: RunCLIWith runs the CLI on the MySQL layout and
// with the system-log writer it is given, never the machine's (tests in
// other packages run it on their own MySQL instance).
func TestRunCLIWithSeams(t *testing.T) {
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) {
		t.Error("the machine's MySQL layout was used")
		return nil, errors.New("not here")
	})
	oldLog := cliSyslog
	t.Cleanup(func() { cliSyslog = oldLog })
	cliSyslog = func(string) error {
		t.Error("the machine's system log was written")
		return nil
	}
	var layoutCalls int
	var lines []string
	seams := CLISeams{
		LayoutHost: func(config.Config) (mysql.Host, error) { layoutCalls++; return noMysqldHost(t.TempDir()), nil },
		Syslog:     func(line string) error { lines = append(lines, line); return nil },
	}

	dir := t.TempDir()
	writePinFiles(t, dir, map[string]string{mysql.RoleFile: "quarantined\n", mysql.SourceFile: "10.0.0.1:3306\n"})
	var stdout, stderr bytes.Buffer
	if code := RunCLIWith([]string{"set-role", "master", "--ya", "--dir", dir}, strings.NewReader(""), &stdout, &stderr,
		seams); code != 0 || layoutCalls != 1 {
		t.Fatalf("set-role master = %d (%q, %q), layout calls %d", code, stdout.String(), stderr.String(), layoutCalls)
	}

	dir, req := approveSetup(t, "127.0.0.1:3306")
	stdout.Reset()
	stderr.Reset()
	if code := RunCLIWith([]string{"approve", req.Code, "--dir", dir}, strings.NewReader("ya\n"), &stdout, &stderr,
		seams); code != 0 || len(lines) != 1 || !strings.HasPrefix(lines[0], "rebuild approval written: source=127.0.0.1:3306") {
		t.Fatalf("approve = %d (%q, %q), log lines %q", code, stdout.String(), stderr.String(), lines)
	}
}

// TestCLIApproveNameChecks: approve always looks the source's name up
// before the prompt; a name with more than one address (B16) or one that
// no longer points at the address recorded at quarantine (B15) is refused
// with exit 1 and nothing written.
func TestCLIApproveNameChecks(t *testing.T) {
	answer := []net.IP{}
	old := cliLookupIP
	t.Cleanup(func() { cliLookupIP = old })
	cliLookupIP = func(context.Context, string) ([]net.IP, error) { return answer, nil }
	refused := func(t *testing.T, dir, code, want string) {
		t.Helper()
		rc, out, errOut := approveRun(strings.NewReader("ya\n"), "approve", code, "--dir", dir)
		if rc != 1 || errOut != want+"\n" || strings.Contains(out, "Ketik ya") {
			t.Errorf("code = %d, stdout %q, stderr %q; want B text before any prompt", rc, out, errOut)
		}
		if fileExists(filepath.Join(dir, mysql.RebuildApprovalFile)) {
			t.Error("approval written")
		}
	}
	t.Run("two addresses", func(t *testing.T) {
		dir, req := approveSetup(t, "db-baru.lan:3306")
		answer = []net.IP{net.ParseIP("10.0.0.7"), net.ParseIP("10.0.0.6")}
		refused(t, dir, req.Code, "Nama sumber db-baru.lan:3306 mengarah ke lebih dari satu alamat (10.0.0.6, 10.0.0.7). "+
			"Persetujuan hanya bisa diberikan bila nama itu mengarah ke satu alamat. Tetapkan satu alamat untuk nama itu di "+
			"server ini (misalnya di /etc/hosts), lalu jalankan perintah approve ini lagi. Persetujuan tidak ditulis.")
	})
	t.Run("name moved, then set-source and approve", func(t *testing.T) {
		dir, req := approveSetup(t, "db-baru.lan:3306")
		path := filepath.Join(dir, mysql.SourceAddrFile)
		if err := os.WriteFile(path, []byte("10.0.0.9\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
		answer = []net.IP{net.ParseIP("10.0.0.6")}
		refused(t, dir, req.Code, "Nama sumber db-baru.lan:3306 sekarang mengarah ke 10.0.0.6, bukan ke alamat yang "+
			"dicatat saat karantina (10.0.0.9). Bila alamat baru itu memang master baru, jalankan: sudo dbpanel agent "+
			"set-source db-baru.lan:3306, lalu jalankan perintah approve ini lagi. Persetujuan tidak ditulis.")
		// The way out the text names works: set-source keeps the request
		// and clears the recorded address; approve then succeeds.
		if rc, _, errOut := approveRun(strings.NewReader(""), "set-source", "db-baru.lan:3306", "--dir", dir); rc != 0 {
			t.Fatalf("set-source = %d, %q", rc, errOut)
		}
		rc, out, errOut := approveRun(strings.NewReader("ya\n"), "approve", req.Code, "--dir", dir)
		if rc != 0 || !strings.Contains(out, "Alamat IP   : 10.0.0.6") {
			t.Fatalf("approve after set-source = %d, stdout %q, stderr %q", rc, out, errOut)
		}
	})
	t.Run("recorded address resolved", func(t *testing.T) {
		dir, req := approveSetup(t, "db-baru.lan:3306")
		path := filepath.Join(dir, mysql.SourceAddrFile)
		if err := os.WriteFile(path, []byte("10.0.0.9\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
		answer = []net.IP{net.ParseIP("10.0.0.9")}
		if rc, out, errOut := approveRun(strings.NewReader("ya\n"), "approve", req.Code, "--dir", dir); rc != 0 ||
			!strings.Contains(out, "Alamat IP   : 10.0.0.9") {
			t.Errorf("approve = %d, stdout %q, stderr %q", rc, out, errOut)
		}
	})
}

// TestCLIApproveRollsBack: when a step after the approval write fails, the
// approval file is removed before the failure is reported.
func TestCLIApproveRollsBack(t *testing.T) {
	t.Run("request not removable", func(t *testing.T) {
		dir, req := approveSetup(t, "127.0.0.1:3306")
		path := filepath.Join(dir, mysql.RebuildRequestFile)
		// An immutable request file cannot be removed, even by root.
		if out, err := exec.Command("chattr", "+i", path).CombinedOutput(); err != nil {
			t.Skipf("chattr +i unavailable here: %v %s", err, out)
		}
		t.Cleanup(func() { _ = exec.Command("chattr", "-i", path).Run() })
		code, _, errOut := approveRun(strings.NewReader("ya\n"), "approve", req.Code, "--dir", dir)
		if code != 1 || !strings.Contains(errOut, "Gagal menghapus permintaan: ") ||
			!strings.Contains(errOut, "; persetujuan dibatalkan. Jalankan perintah ini lagi.") {
			t.Errorf("code = %d, stderr %q", code, errOut)
		}
		if fileExists(filepath.Join(dir, mysql.RebuildApprovalFile)) {
			t.Error("approval left on disk")
		}
		if strings.Contains(errOut, "tidak bisa dihapus") {
			t.Errorf("rollback reported as failed: %q", errOut)
		}
	})
	t.Run("write fails and rollback fails", func(t *testing.T) {
		dir, req := approveSetup(t, "127.0.0.1:3306")
		// A non-empty directory where the approval goes: it cannot be
		// replaced and cannot be removed.
		blocker := filepath.Join(dir, mysql.RebuildApprovalFile)
		if err := os.MkdirAll(filepath.Join(blocker, "x"), 0o755); err != nil {
			t.Fatal(err)
		}
		code, _, errOut := approveRun(strings.NewReader("ya\n"), "approve", req.Code, "--dir", dir)
		lines := strings.Split(strings.TrimSpace(errOut), "\n")
		if code != 1 || len(lines) != 2 || !strings.HasPrefix(lines[0], "Gagal menulis persetujuan: ") ||
			!strings.HasPrefix(lines[1], "Berkas persetujuan tidak bisa dihapus (") ||
			!strings.HasSuffix(lines[1], "), jadi persetujuan mungkin tetap berlaku. Batalkan dengan: sudo dbpanel agent approve batal") {
			t.Errorf("code = %d, stderr %q", code, errOut)
		}
	})
}

// TestSetRoleOnQuarantinedAsks: leaving quarantine shows what the operator
// gives up and asks for "ya"; --ya skips the question; a replica gets the
// R-187 question instead.
func TestSetRoleOnQuarantinedAsks(t *testing.T) {
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return noMysqldHost(t.TempDir()), nil })
	role := func(dir string) string {
		b, _ := os.ReadFile(filepath.Join(dir, mysql.RoleFile))
		return strings.TrimSpace(string(b))
	}
	quarantined := func() string {
		dir := t.TempDir()
		writePinFiles(t, dir, map[string]string{mysql.RoleFile: "quarantined\n", mysql.SourceFile: "10.0.0.1:3306\n"})
		return dir
	}

	t.Run("master declined", func(t *testing.T) {
		dir := quarantined()
		code, out, _ := runSetRole("tidak\n", "set-role", "master", "--dir", dir)
		for _, want := range []string{"Server ini dikarantina (quarantined) mengikuti sumber 10.0.0.1:3306.", "dilepas sekarang",
			"dua master yang bisa ditulis", "Ketik ya untuk melanjutkan", "Dibatalkan; peran tidak diubah."} {
			if !strings.Contains(out, want) {
				t.Errorf("stdout lacks %q: %q", want, out)
			}
		}
		if code != 1 || role(dir) != "quarantined" {
			t.Errorf("code %d, role %q; want 1 and quarantined", code, role(dir))
		}
	})
	t.Run("empty input does not hang", func(t *testing.T) {
		dir := quarantined()
		code, out, _ := runSetRole("", "set-role", "master", "--dir", dir)
		if code != 1 || !strings.Contains(out, "Dibatalkan; peran tidak diubah.") || role(dir) != "quarantined" {
			t.Errorf("code %d, out %q, role %q", code, out, role(dir))
		}
	})
	t.Run("no source", func(t *testing.T) {
		dir := t.TempDir()
		writePinFiles(t, dir, map[string]string{mysql.RoleFile: "quarantined\n"})
		_, out, _ := runSetRole("", "set-role", "replica", "--dir", dir)
		if !strings.Contains(out, "Server ini dikarantina (quarantined) tanpa sumber yang dipin.") ||
			!strings.Contains(out, "menyalin ulang dari sumber yang dipin") {
			t.Errorf("stdout = %q", out)
		}
	})
	t.Run("unassigned confirmed", func(t *testing.T) {
		dir := quarantined()
		code, out, errOut := runSetRole("ya\n", "set-role", "unassigned", "--dir", dir)
		if code != 0 || !strings.Contains(out, "membuang semua datanya") || !strings.Contains(out, nextUnassignedText+"\n") {
			t.Errorf("code %d, out %q, err %q", code, out, errOut)
		}
		if _, err := os.Stat(filepath.Join(dir, mysql.RoleFile)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("role file after unassigned: %v", err)
		}
	})
	t.Run("master --ya without input", func(t *testing.T) {
		dir := quarantined()
		code, out, errOut := runSetRole("", "set-role", "master", "--ya", "--dir", dir)
		if code != 0 || strings.Contains(out, "Ketik ya") || role(dir) != "master" || !strings.Contains(out, nextMasterText) {
			t.Errorf("code %d, out %q, err %q, role %q", code, out, errOut, role(dir))
		}
	})
	t.Run("--ya before the role", func(t *testing.T) {
		dir := quarantined()
		code, out, errOut := runSetRole("", "set-role", "--ya", "master", "--dir", dir)
		if code != 0 || strings.Contains(out, "Ketik ya") || role(dir) != "master" {
			t.Errorf("code %d, out %q, err %q, role %q", code, out, errOut, role(dir))
		}
	})
	// A replica asks too, but the new question (P394, its source pin is
	// evidence of a former replica), not this one (TestSetRoleAsks).
	t.Run("replica pin asks P394", func(t *testing.T) {
		dir := t.TempDir()
		writePinFiles(t, dir, map[string]string{mysql.RoleFile: "replica\n", mysql.SourceFile: "10.0.0.1:3306\n"})
		proveReplica(t, dir, "10.0.0.1:3306")
		code, out, errOut := runSetRole("", "set-role", "master", "--dir", dir)
		if code != 1 || !strings.Contains(out, fmt.Sprintf(testP394, "sumber yang dipin 10.0.0.1:3306")) || strings.Contains(out, "dikarantina") || role(dir) != "replica" {
			t.Errorf("code %d, out %q, err %q, role %q", code, out, errOut, role(dir))
		}
	})
}

// TestSetRoleClearsSourceAndApprovalFiles: master drops the source pins,
// every role drops the rebuild request and approval, a replica keeps its
// source.
func TestSetRoleClearsSourceAndApprovalFiles(t *testing.T) {
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return noMysqldHost(t.TempDir()), nil })
	exists := func(dir, name string) bool {
		_, err := os.Stat(filepath.Join(dir, name))
		return err == nil
	}
	setup := func(role string) string {
		dir := t.TempDir()
		writePinFiles(t, dir, map[string]string{
			mysql.RoleFile: role + "\n", mysql.SourceFile: "10.0.0.1:3306\n", mysql.SourceAddrFile: "10.0.0.1\n",
			mysql.RebuildRequestFile: "{}\n", mysql.RebuildApprovalFile: "{}\n",
		})
		return dir
	}
	dir := setup("quarantined")
	if code, out, errOut := runSetRole("", "set-role", "master", "--ya", "--dir", dir); code != 0 {
		t.Fatalf("set-role master = %d, %q, %q", code, out, errOut)
	}
	for _, name := range []string{mysql.SourceFile, mysql.SourceAddrFile, mysql.RebuildRequestFile, mysql.RebuildApprovalFile} {
		if exists(dir, name) {
			t.Errorf("%s left after set-role master", name)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dir, mysql.RoleFile)); strings.TrimSpace(string(b)) != "master" {
		t.Errorf("role = %q", b)
	}

	dir = setup("replica")
	if code, out, errOut := runSetRole("", "set-role", "replica", "--dir", dir); code != 0 {
		t.Fatalf("set-role replica = %d, %q, %q", code, out, errOut)
	}
	if !exists(dir, mysql.SourceFile) {
		t.Error("source pin removed by set-role replica")
	}
	for _, name := range []string{mysql.RebuildRequestFile, mysql.RebuildApprovalFile} {
		if exists(dir, name) {
			t.Errorf("%s left after set-role replica", name)
		}
	}
}

// TestSetRoleMasterNeverTouchesSecrets: releasing the start lock needs no
// agent credentials and survives an unreadable agent.yaml.
func TestSetRoleMasterNeverTouchesSecrets(t *testing.T) {
	var got config.Config
	stubLayoutHost(t, func(cfg config.Config) (mysql.Host, error) { got = cfg; return noMysqldHost(t.TempDir()), nil })
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, config.FileName), []byte("panel_addr: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runSetRole("", "set-role", "master", "--dir", dir, "--ya")
	if code != 0 {
		t.Fatalf("set-role master = %d, %q, %q", code, out, errOut)
	}
	if !reflect.DeepEqual(got, config.Config{}) {
		t.Errorf("stub got %+v, want the zero config", got)
	}
	for _, name := range []string{secretsKeyFile, credFile} {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s after set-role master: %v", name, err)
		}
	}
	if !strings.Contains(out, "Kunci start tidak ditemukan; tidak ada yang dilepas.") || !strings.Contains(out, nextMasterText) {
		t.Errorf("stdout = %q; want the not-found outcome and the next step", out)
	}

	if err := config.Save(dir, config.Config{PanelAddr: "127.0.0.1:1", ServerID: 1, MySQLSocket: "/run/x.sock"}); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runSetRole("", "set-role", "master", "--dir", dir); code != 0 || got.MySQLSocket != "/run/x.sock" {
		t.Errorf("code %d, err %q, socket %q; want 0 and /run/x.sock", code, errOut, got.MySQLSocket)
	}
}

// TestSetRoleMasterOutcomes: no mysqld still pins master; any other error
// from the layout keeps the role and says how to release by hand.
func TestSetRoleMasterOutcomes(t *testing.T) {
	const next = nextMasterText
	role := func(dir string) string {
		b, _ := os.ReadFile(filepath.Join(dir, mysql.RoleFile))
		return strings.TrimSpace(string(b))
	}
	setup := func() string {
		dir := t.TempDir()
		writePinFiles(t, dir, map[string]string{mysql.RoleFile: "quarantined\n"})
		return dir
	}
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return nil, fmt.Errorf("discovery: %w", mysql.ErrNoMysqld) })
	dir := setup()
	code, out, errOut := runSetRole("", "set-role", "master", "--ya", "--dir", dir)
	if code != 0 || !strings.Contains(out, "MySQL tidak ditemukan di server ini; tidak ada kunci start yang perlu dilepas.") ||
		!strings.Contains(out, next) || role(dir) != "master" {
		t.Errorf("no mysqld: code %d, out %q, err %q, role %q", code, out, errOut, role(dir))
	}

	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return nil, errors.New("boom") })
	dir = setup()
	code, out, errOut = runSetRole("", "set-role", "master", "--ya", "--dir", dir)
	if code != 1 || !strings.Contains(errOut, "kunci start tidak bisa diperiksa (") || !strings.Contains(errOut, "boom") ||
		!strings.Contains(errOut, "Melepas kunci start dengan tangan") || role(dir) != "quarantined" || strings.Contains(out, next) {
		t.Errorf("other error: code %d, out %q, err %q, role %q", code, out, errOut, role(dir))
	}
}

// nextUnassignedText (C12) is what leaving a quarantine for unassigned
// says comes next, and that the agent no longer keeps MySQL read-only.
const nextUnassignedText = "Langkah berikutnya: bila server ini sudah dihapus dari panel, tambahkan lagi lewat Tambah server, " +
	"lalu jalankan Buat replika, atau (bila server ini memang akan menjadi master) sudo dbpanel agent set-role master di server ini lalu Siapkan master. Perhatian: server ini tidak lagi dikarantina; agent tidak lagi menjaga " +
	"MySQL-nya tetap baca-saja (read-only)."

// TestSetRoleUnreadablePinsUnassignedSaysNext: leaving pins that cannot be
// read (maybe a quarantine) for unassigned says what comes next as a
// quarantine left does.
func TestSetRoleUnreadablePinsUnassignedSaysNext(t *testing.T) {
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return noMysqldHost(t.TempDir()), nil })
	for _, args := range [][]string{{"set-role", "unassigned"}, {"set-role", "unassigned", "--ya"}} {
		dir := t.TempDir()
		writePinFiles(t, dir, map[string]string{mysql.RoleFile: "quarantined\n", mysql.SourceFile: "garbage\n"})
		code, out, errOut := runSetRole("ya\n", append(args, "--dir", dir)...)
		if code != 0 || !strings.Contains(out, nextUnassignedText+"\n") {
			t.Errorf("%v: code %d, out %q, err %q", args, code, out, errOut)
		}
	}
	// From an unassigned or replica pin nothing is said.
	dir := t.TempDir()
	writePinFiles(t, dir, map[string]string{mysql.RoleFile: "replica\n", mysql.SourceFile: "10.0.0.1:3306\n"})
	if code, out, _ := runSetRole("", "set-role", "unassigned", "--dir", dir); code != 0 || strings.Contains(out, "Langkah berikutnya") {
		t.Errorf("replica -> unassigned: code %d, out %q", code, out)
	}
}

// TestSetRoleUnreadablePinsAsk: pins that cannot be read may hide a
// quarantine, so leaving them asks like a quarantined server does.
func TestSetRoleUnreadablePinsAsk(t *testing.T) {
	called := false
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { called = true; return noMysqldHost(t.TempDir()), nil })
	setup := func() string {
		dir := t.TempDir()
		writePinFiles(t, dir, map[string]string{mysql.RoleFile: "quarantined\n", mysql.SourceFile: "garbage\n"})
		return dir
	}
	roleOf := func(dir string) string {
		b, _ := os.ReadFile(filepath.Join(dir, mysql.RoleFile))
		return strings.TrimSpace(string(b))
	}
	dir := setup()
	code, out, _ := runSetRole("tidak\n", "set-role", "master", "--dir", dir)
	for _, want := range []string{"Pin server ini tidak bisa dibaca (", "); server ini mungkin dikarantina (quarantined).",
		"dilepas sekarang", "Ketik ya untuk melanjutkan", "Dibatalkan; peran tidak diubah."} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q: %q", want, out)
		}
	}
	if code != 1 || roleOf(dir) != "quarantined" || called {
		t.Errorf("declined: code %d, role %q, stub called %v; want 1, quarantined, false", code, roleOf(dir), called)
	}
	if code, out, errOut := runSetRole("ya\n", "set-role", "master", "--dir", dir); code != 0 || roleOf(dir) != "master" {
		t.Errorf("ya: code %d, out %q, err %q, role %q", code, out, errOut, roleOf(dir))
	}
	dir = setup()
	if code, out, errOut := runSetRole("", "set-role", "master", "--ya", "--dir", dir); code != 0 || strings.Contains(out, "Ketik ya") || roleOf(dir) != "master" {
		t.Errorf("--ya: code %d, out %q, err %q, role %q", code, out, errOut, roleOf(dir))
	}
}

// TestSetRoleRoleChangedWhileAsking: when the pinned role changes while the
// operator reads the question, nothing is changed.
func TestSetRoleRoleChangedWhileAsking(t *testing.T) {
	called := false
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { called = true; return noMysqldHost(t.TempDir()), nil })
	dir := t.TempDir()
	writePinFiles(t, dir, map[string]string{mysql.RoleFile: "quarantined\n", mysql.SourceFile: "10.0.0.1:3306\n"})
	in := &hookReader{r: strings.NewReader("ya\n"), f: func() {
		if err := os.WriteFile(filepath.Join(dir, mysql.RoleFile), []byte("replica\n"), 0o644); err != nil {
			t.Error(err)
		}
	}}
	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{"set-role", "master", "--dir", dir}, in, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "Peran server ini berubah selama Anda membaca; jalankan perintah ini lagi.") || called {
		t.Errorf("code %d, stderr %q, stub called %v", code, stderr.String(), called)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, mysql.RoleFile)); strings.TrimSpace(string(b)) != "replica" {
		t.Errorf("role = %q; want the changed role untouched", b)
	}
}

// TestSetRoleMasterLockGoneRoleKept: the start lock is released, then the
// role cannot be written (an approval that cannot be removed): the operator
// is told the lock is gone and the role is not changed.
func TestSetRoleMasterLockGoneRoleKept(t *testing.T) {
	r := newStartLockRig(t)
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return r.inst.Host(), nil })
	if err := os.MkdirAll(filepath.Join(r.dir, mysql.RebuildApprovalFile, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runSetRole("", "set-role", "master", "--ya", "--dir", r.dir)
	if code != 1 || !strings.Contains(out, "Kunci start dilepas:") || !strings.Contains(errOut, "gagal mengubah peran: ") ||
		!strings.Contains(errOut, "Kunci start sudah dilepas, tetapi peran belum diubah. Jalankan perintah ini lagi; sampai itu MySQL tidak dipaksa baca-saja (read-only) saat menyala.") {
		t.Errorf("code %d, out %q, err %q", code, out, errOut)
	}
	if b, _ := os.ReadFile(filepath.Join(r.dir, mysql.RoleFile)); strings.TrimSpace(string(b)) != "quarantined" {
		t.Errorf("role = %q, want quarantined", b)
	}
	if line, file := r.lineAndFile(); line || file {
		t.Errorf("start lock: line=%v file=%v; want released", line, file)
	}
}

// Texts of the set-role question (spec 5b-3, C1 to C6).
const (
	textC1        = "Server ini: %s. Peran sekarang: %s. Peran baru: %s."
	textC2        = "Setelah perintah ini: dalam beberapa detik agent membuat MySQL server ini baca-saja (read-only) dan memasang kunci start; aplikasi tidak bisa menulis ke server ini, juga sesudah MySQL di-restart. Jalankan hanya di master lama, sesudah server lain menjadi master. Untuk membatalkan: sudo dbpanel agent set-role master, lalu sudo dbpanel agent unlock-master."
	textC3        = "Setelah perintah ini: server ini tidak lagi dijaga sebagai master. Panel boleh membuang datanya dan menyalin ulang dari server lain tanpa persetujuan di server ini."
	textC4        = "Setelah perintah ini: server ini tanpa peran. Panel boleh menyiapkannya ulang, termasuk membuang semua datanya, tanpa persetujuan di server ini."
	textC5        = "Setelah perintah ini: server ini dipin sebagai master dan panel boleh membukanya untuk ditulis. Perintah ini tidak menghentikan replikasi: bila server ini masih mengikuti master lain, Anda akan punya dua server yang bisa ditulis."
	textC6        = "Peran diperbarui. Dalam beberapa detik agent membuat MySQL server ini baca-saja dan memasang kunci start."
	askText       = "Ketik ya untuk melanjutkan, atau apa saja untuk membatalkan: "
	cancelledText = "Dibatalkan; peran tidak diubah."
)

// roleDir is a new agent directory pinned with role (unassigned: no pins);
// a replica or quarantined server follows 10.0.0.1:3306.
func roleDir(t *testing.T, role string) string {
	t.Helper()
	dir := t.TempDir()
	switch role {
	case "unassigned":
	case "master":
		writePinFiles(t, dir, map[string]string{mysql.RoleFile: "master\n"})
	default:
		writePinFiles(t, dir, map[string]string{mysql.RoleFile: role + "\n", mysql.SourceFile: "10.0.0.1:3306\n"})
	}
	return dir
}

// pinnedRole is the role pinned in dir; unassigned when there is none.
func pinnedRole(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, mysql.RoleFile))
	if errors.Is(err, os.ErrNotExist) {
		return "unassigned"
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

// stubNoMySQL makes the agent's MySQL unreachable for set-role (an
// unassigned server to master is then asked with P314) and stubs the start lock's
// layout.
func stubNoMySQL(t *testing.T) {
	t.Helper()
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return noMysqldHost(t.TempDir()), nil })
	old := cliMySQLHost
	cliMySQLHost = func(string) (mysql.Host, error) { return nil, errors.New("tidak ada MySQL (test)") }
	t.Cleanup(func() { cliMySQLHost = old })
}

// setRoleScreen is the exact stdout of a set-role question answered with
// anything but ya.
func setRoleScreen(t *testing.T, was, role, consequence string) string {
	t.Helper()
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf(textC1, host, was, role) + "\n" + consequence + "\n\n" + askText + cancelledText + "\n"
}

// TestSetRoleAsks (R-187): set-role asks before it can stop a master or
// open a replicating server; the role changes only on "ya" or with --ya.
// Between replica and unassigned, and to the same role, it does not ask.
func TestSetRoleAsks(t *testing.T) {
	stubNoMySQL(t)
	for _, c := range []struct {
		was, role string
		asks      bool
	}{
		{"master", "replica", true},
		{"master", "unassigned", true},
		{"master", "quarantined", true},
		{"replica", "quarantined", true},
		{"unassigned", "quarantined", true},
		{"replica", "master", true},
		{"replica", "unassigned", false},
		{"unassigned", "replica", false},
		{"master", "master", false},
		{"quarantined", "quarantined", false},
		// This server's MySQL cannot be opened (stubNoMySQL): asked with
		// P314 (TestSetRoleMasterUnreadableMySQLAsksP314).
		{"unassigned", "master", true},
	} {
		for _, a := range []struct {
			name, in string
			yes      bool
		}{{"ya", "ya\n", false}, {"tidak", "tidak\n", false}, {"no input", "", false}, {"--ya", "", true}} {
			t.Run(c.was+"->"+c.role+"/"+a.name, func(t *testing.T) {
				dir := roleDir(t, c.was)
				args := []string{"set-role", c.role, "--dir", dir}
				if a.yes {
					args = append(args, "--ya")
				}
				code, out, errOut := runSetRole(a.in, args...)
				asked := strings.Contains(out, askText)
				if want := c.asks && !a.yes; asked != want {
					t.Errorf("asked %v, want %v; stdout %q", asked, want, out)
				}
				changes := !c.asks || a.yes || a.in == "ya\n"
				switch {
				case changes && (code != 0 || pinnedRole(t, dir) != c.role):
					t.Errorf("code %d, role %q; want 0 and %s (stdout %q, stderr %q)", code, pinnedRole(t, dir), c.role, out, errOut)
				case !changes && (code != 1 || pinnedRole(t, dir) != c.was || !strings.HasSuffix(out, cancelledText+"\n")):
					t.Errorf("code %d, role %q, stdout %q; want 1, %s unchanged and %q", code, pinnedRole(t, dir), out, c.was, cancelledText)
				}
			})
		}
	}
}

// TestSetRoleScreen: the question is C1 (kernel host name, role now, new
// role), then the consequence (C2 to C5), then the existing question.
func TestSetRoleScreen(t *testing.T) {
	stubNoMySQL(t)
	for _, c := range []struct{ was, role, consequence string }{
		{"master", "replica", textC3},
		{"master", "unassigned", textC4},
		{"master", "quarantined", textC2},
		{"replica", "quarantined", fmt.Sprintf(textP57, "replica")},
		{"unassigned", "quarantined", textC2},
		// The replica's source pin is evidence of a former replica: P394.
		{"replica", "master", fmt.Sprintf(testP394, "sumber yang dipin 10.0.0.1:3306")},
	} {
		dir := roleDir(t, c.was)
		if c.was == "replica" && c.role == "master" {
			proveReplica(t, dir, "10.0.0.1:3306")
		}
		code, out, errOut := runSetRole("tidak\n", "set-role", c.role, "--dir", dir)
		if want := setRoleScreen(t, c.was, c.role, c.consequence); code != 1 || out != want || errOut != "" {
			t.Errorf("%s -> %s = %d, stdout %q, stderr %q; want 1 and stdout %q", c.was, c.role, code, out, errOut, want)
		}
	}
}

// TestSetRoleUnassignedToMaster (real mysqld): from unassigned to master
// set-role asks with C5 only when this server's MySQL answers and has a
// replication channel or holds both read-only flags persisted ON; a plain
// new master, or a MySQL that is down, sees no question.
func TestSetRoleUnassignedToMaster(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return noMysqldHost(t.TempDir()), nil })
	old := cliMySQLHost
	cliMySQLHost = func(string) (mysql.Host, error) { return inst.Host(), nil }
	t.Cleanup(func() { cliMySQLHost = old })
	db, err := sql.Open("mysql", inst.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(stmts ...string) {
		t.Helper()
		for _, s := range stmts {
			if _, err := db.Exec(s); err != nil {
				t.Fatalf("%s: %v", s, err)
			}
		}
	}
	asks := func(what, text string) {
		t.Helper()
		dir := roleDir(t, "unassigned")
		code, out, errOut := runSetRole("tidak\n", "set-role", "master", "--dir", dir)
		if want := setRoleScreen(t, "unassigned", "master", text); code != 1 || out != want || pinnedRole(t, dir) != "unassigned" {
			t.Errorf("%s: code %d, stdout %q, stderr %q, role %q; want 1, stdout %q, unassigned", what, code, out, errOut, pinnedRole(t, dir), want)
		}
		code, _, errOut = runSetRole("ya\n", "set-role", "master", "--dir", dir)
		if code != 0 || pinnedRole(t, dir) != "master" {
			t.Errorf("%s, ya: code %d, stderr %q, role %q", what, code, errOut, pinnedRole(t, dir))
		}
	}
	doesNotAsk := func(what string) {
		t.Helper()
		dir := roleDir(t, "unassigned")
		start := time.Now()
		code, out, errOut := runSetRole("", "set-role", "master", "--dir", dir)
		if code != 0 || strings.Contains(out, askText) || pinnedRole(t, dir) != "master" {
			t.Errorf("%s: code %d, stdout %q, stderr %q, role %q; want 0, no question, master", what, code, out, errOut, pinnedRole(t, dir))
		}
		if d := time.Since(start); d > 10*time.Second {
			t.Errorf("%s: set-role took %v", what, d)
		}
	}

	doesNotAsk("plain master")

	exec("CHANGE REPLICATION SOURCE TO SOURCE_HOST='10.0.0.1', SOURCE_PORT=3306, SOURCE_USER='dbpanel_cek'")
	asks("replication channel", testP525+" "+testP412) // nothing proves a copy
	exec("RESET REPLICA ALL")
	doesNotAsk("channel removed")

	exec("SET PERSIST read_only = ON")
	doesNotAsk("only read_only persisted ON")
	exec("SET PERSIST super_read_only = ON")
	asks("both flags persisted ON", textC5)
	exec("SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
	doesNotAsk("both flags persisted OFF")

	// A MySQL that would raise the question, stopped: no question.
	exec("CHANGE REPLICATION SOURCE TO SOURCE_HOST='10.0.0.1', SOURCE_PORT=3306, SOURCE_USER='dbpanel_cek'")
	inst.Stop(t)
	// A stopped MySQL is unreadable evidence: asked (unreadable form).
	dir := roleDir(t, "unassigned")
	if code, out, errOut := runSetRole("tidak\n", "set-role", "master", "--dir", dir); code != 1 || !strings.Contains(out, "\nAgent tidak bisa memastikan server ini bukan bekas replika (MySQL tidak bisa dibuka: ") || pinnedRole(t, dir) != "unassigned" {
		t.Errorf("MySQL stopped: code %d, stdout %q, stderr %q; want 1 and the unreadable question", code, out, errOut)
	}
}

// TestSetRoleQuarantinedPrintsC6: a successful set-role quarantined
// prints C6 in place of "peran diperbarui; …".
func TestSetRoleQuarantinedPrintsC6(t *testing.T) {
	stubNoMySQL(t)
	for _, c := range []struct {
		was, in string
		args    []string
	}{{"replica", "ya\n", nil}, {"master", "", []string{"--ya"}}, {"quarantined", "", nil}} {
		dir := roleDir(t, c.was)
		code, out, errOut := runSetRole(c.in, append([]string{"set-role", "quarantined", "--dir", dir}, c.args...)...)
		if code != 0 || !strings.HasSuffix(out, textC6+"\n") || strings.Contains(out, "peran diperbarui") || pinnedRole(t, dir) != "quarantined" {
			t.Errorf("%s -> quarantined = %d, stdout %q, stderr %q, role %q", c.was, code, out, errOut, pinnedRole(t, dir))
		}
	}
	// Other roles keep their line.
	dir := roleDir(t, "replica")
	if code, out, _ := runSetRole("", "set-role", "unassigned", "--dir", dir); code != 0 || !strings.Contains(out, "peran "+pinsUpdated) || strings.Contains(out, textC6) {
		t.Errorf("replica -> unassigned = %d, %q", code, out)
	}
}

// TestSetRoleChangedDuringQuestion: when the pinned role changes while
// root reads the new question, "ya" changes nothing.
func TestSetRoleChangedDuringQuestion(t *testing.T) {
	stubNoMySQL(t)
	for _, c := range []struct{ was, role, meanwhile string }{
		{"master", "replica", "quarantined"},
		{"replica", "master", "unassigned"},
		{"master", "unassigned", "replica"},
	} {
		dir := roleDir(t, c.was)
		in := &hookReader{r: strings.NewReader("ya\n"), f: func() {
			if c.meanwhile == "unassigned" {
				if err := os.Remove(filepath.Join(dir, mysql.RoleFile)); err != nil {
					t.Error(err)
				}
				return
			}
			if err := os.WriteFile(filepath.Join(dir, mysql.RoleFile), []byte(c.meanwhile+"\n"), 0o644); err != nil {
				t.Error(err)
			}
		}}
		var stdout, stderr bytes.Buffer
		code := RunCLI([]string{"set-role", c.role, "--dir", dir}, in, &stdout, &stderr)
		if code != 1 || !strings.Contains(stderr.String(), "Peran server ini berubah selama Anda membaca; jalankan perintah ini lagi.") ||
			pinnedRole(t, dir) != c.meanwhile {
			t.Errorf("%s -> %s, changed to %s meanwhile: code %d, stderr %q, role %q", c.was, c.role, c.meanwhile, code, stderr.String(), pinnedRole(t, dir))
		}
	}
}

// TestSetRoleUnreadablePinsKeepOldBranch: pins that cannot be read keep
// the question they had (possibly quarantined) when leaving for another
// role, not the new one.
func TestSetRoleUnreadablePinsKeepOldBranch(t *testing.T) {
	stubNoMySQL(t)
	for _, role := range []string{"master", "replica", "unassigned"} {
		dir := unreadablePins(t)
		code, out, _ := runSetRole("tidak\n", "set-role", role, "--dir", dir)
		if code != 1 || !strings.HasPrefix(out, "Pin server ini tidak bisa dibaca (") || strings.Contains(out, "Server ini: ") ||
			strings.Count(out, askText) != 1 || !strings.HasSuffix(out, cancelledText+"\n") {
			t.Errorf("unreadable -> %s = %d, stdout %q", role, code, out)
		}
	}
}

// unreadablePins is an agent directory pinned master whose source pin
// cannot be read: the pins as a whole cannot be read.
func unreadablePins(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writePinFiles(t, dir, map[string]string{mysql.RoleFile: "master\n", mysql.SourceFile: "garbage\n"})
	return dir
}

// TestSetRoleUnreadablePinsToQuarantinedAsks (ruling R46a): pins that
// cannot be read may hide a live master, so set-role quarantined asks: the
// unreadable line in place of C1, then P315 (in place of C2), then the question. Only "ya" or
// --ya pins quarantined; pins that became readable meanwhile change
// nothing.
func TestSetRoleUnreadablePinsToQuarantinedAsks(t *testing.T) {
	stubNoMySQL(t)
	for _, a := range []struct {
		name, in string
		yes      bool
	}{{"ya", "ya\n", false}, {"tidak", "tidak\n", false}, {"no input", "", false}, {"--ya", "", true}} {
		t.Run(a.name, func(t *testing.T) {
			dir := unreadablePins(t)
			args := []string{"set-role", "quarantined", "--dir", dir}
			if a.yes {
				args = append(args, "--ya")
			}
			code, out, errOut := runSetRole(a.in, args...)
			asked := strings.HasPrefix(out, "Pin server ini tidak bisa dibaca (") &&
				strings.Contains(out, "); server ini mungkin dikarantina (quarantined).\n"+textP315+"\n\n"+askText)
			if asked == a.yes || strings.Contains(out, "Server ini: ") {
				t.Errorf("asked %v, want %v; stdout %q", asked, !a.yes, out)
			}
			if a.yes || a.in == "ya\n" {
				if code != 0 || pinnedRole(t, dir) != "quarantined" || !strings.HasSuffix(out, textC6+"\n") {
					t.Errorf("code %d, role %q, stdout %q, stderr %q; want 0, quarantined, C6", code, pinnedRole(t, dir), out, errOut)
				}
				return
			}
			if code != 1 || pinnedRole(t, dir) != "master" || !strings.HasSuffix(out, askText+cancelledText+"\n") {
				t.Errorf("code %d, role %q, stdout %q; want 1, master file untouched, cancelled", code, pinnedRole(t, dir), out)
			}
		})
	}
	t.Run("readable meanwhile", func(t *testing.T) {
		dir := unreadablePins(t)
		in := &hookReader{r: strings.NewReader("ya\n"), f: func() {
			if err := os.Remove(filepath.Join(dir, mysql.SourceFile)); err != nil {
				t.Error(err)
			}
		}}
		var stdout, stderr bytes.Buffer
		code := RunCLI([]string{"set-role", "quarantined", "--dir", dir}, in, &stdout, &stderr)
		if code != 1 || !strings.Contains(stderr.String(), "Peran server ini berubah selama Anda membaca; jalankan perintah ini lagi.") ||
			pinnedRole(t, dir) != "master" {
			t.Errorf("code %d, stderr %q, role %q; want 1, changed, master", code, stderr.String(), pinnedRole(t, dir))
		}
	})
}

// TestSetRoleUnassignedToMasterMySQLRefuses (ruling R46b, real mysqld):
// from unassigned to master, a MySQL that answers with an error (a refused
// login, or a query the account may not run) cannot show that the server
// follows nothing: set-role asks with C5. A MySQL that is not running
// still asks nothing (TestSetRoleUnassignedToMaster).
func TestSetRoleUnassignedToMasterMySQLRefuses(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return noMysqldHost(t.TempDir()), nil })
	db, err := sql.Open("mysql", inst.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE USER 'dbpanel_weak'@'localhost' IDENTIFIED BY 'lemah-123'"); err != nil {
		t.Fatal(err)
	}
	box, err := secrets.LoadOrCreate(filepath.Join(t.TempDir(), "key"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		what string
		acct proto.ConnectParams
	}{
		{"login refused", proto.ConnectParams{User: "dbpanel_admin", Password: "salah", Host: "localhost"}},
		{"query refused", proto.ConnectParams{User: "dbpanel_weak", Password: "lemah-123", Host: "localhost"}},
	} {
		creds := mysql.NewFileCredentialStore(filepath.Join(t.TempDir(), "cred"), box)
		if err := creds.Save(c.acct); err != nil {
			t.Fatal(err)
		}
		old := cliMySQLHost
		cliMySQLHost = func(string) (mysql.Host, error) { return inst.HostWith(creds), nil }
		dir := roleDir(t, "unassigned")
		code, out, errOut := runSetRole("tidak\n", "set-role", "master", "--dir", dir)
		// What MySQL holds cannot be read: P394 with the unreadable sentence.
		if want := "\nAgent tidak bisa memastikan server ini bukan bekas replika ("; code != 1 || !strings.Contains(out, want) || !strings.HasSuffix(out, askText+cancelledText+"\n") || pinnedRole(t, dir) != "unassigned" {
			t.Errorf("%s: code %d, stdout %q, stderr %q, role %q; want 1, a question with %q, unassigned", c.what, code, out, errOut, pinnedRole(t, dir), want)
		}
		if code, _, errOut := runSetRole("", "set-role", "master", "--dir", dir); code != 1 || pinnedRole(t, dir) != "unassigned" {
			t.Errorf("%s, no input: code %d, stderr %q, role %q", c.what, code, errOut, pinnedRole(t, dir))
		}
		if code, _, errOut := runSetRole("ya\n", "set-role", "master", "--dir", dir); code != 0 || pinnedRole(t, dir) != "master" {
			t.Errorf("%s, ya: code %d, stderr %q, role %q", c.what, code, errOut, pinnedRole(t, dir))
		}
		cliMySQLHost = old
	}
}

// TestSetRoleYaHelpIsC8: the help text of set-role's --ya is C8, with
// no restriction to quarantined servers.
func TestSetRoleYaHelpIsC8(t *testing.T) {
	_, _, errOut := runSetRole("", "set-role", "-h")
	line := "  dbpanel agent set-role {master|replica|quarantined|unassigned} [--ya] [--dir DIR]\n" +
		strings.Repeat(" ", 57) + "ubah peran yang dipin; --ya: tanpa pertanyaan\n" +
		"  dbpanel agent set-source "
	if !strings.Contains(errOut, line) {
		t.Errorf("set-role -h = %q; want --ya described as C8:\n%s", errOut, line)
	}
}

// TestCLIPairRateLimited (P64): a panel that answers 429 makes "agent pair"
// print P64 alone, never the panel's body (remote text on a root
// terminal), and exit with exitPairRateLimited, so the install script can
// tell it from a refused token; with --token-file too.
func TestCLIPairRateLimited(t *testing.T) {
	const hostile = "PALSU: periksa token, lalu jalankan rm -rf /"
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
		io.WriteString(w, hostile)
	}))
	t.Cleanup(ts.Close)
	pin := pinOf(t, ts)
	oldEnv := getenv
	t.Cleanup(func() { getenv = oldEnv })
	getenv = func(k string) string {
		return map[string]string{"DBPANEL_TOKEN": "ENVTK-AAAAA-BBBBB", "DBPANEL_WEB_PIN": pin}[k]
	}
	want := "Panel menolak karena terlalu banyak permintaan dari alamat ini. Tunggu satu menit, lalu jalankan lagi perintah ini.\n"
	if textPanelRateLimited+"\n" != want {
		t.Fatalf("textPanelRateLimited = %q, want P64", textPanelRateLimited)
	}
	if exitPairRateLimited == 0 || exitPairRateLimited == 1 || exitPairRateLimited == 2 {
		t.Fatalf("exitPairRateLimited = %d, must differ from 0, 1 and 2", exitPairRateLimited)
	}
	var out, errb bytes.Buffer
	code := Main([]string{"pair", "--panel", ts.URL, "--ca-sha256", testCAPin, "--dir", t.TempDir()}, &out, &errb)
	if code != exitPairRateLimited || errb.String() != want || out.Len() != 0 {
		t.Fatalf("pair against a 429: code %d, stdout %q, stderr %q; want %d and P64 alone", code, out.String(), errb.String(),
			exitPairRateLimited)
	}

	getenv = oldEnv
	dir := t.TempDir()
	path := writeTokenFile(t, dir, "FILET-AAAAA-BBBBB\n"+pin+"\n")
	out.Reset()
	errb.Reset()
	code = Main([]string{"pair", "--panel", ts.URL, "--token-file", path, "--dir", dir}, &out, &errb)
	if code != exitPairRateLimited || errb.String() != want {
		t.Fatalf("pair --token-file against a 429: code %d, stderr %q", code, errb.String())
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("token file gone after a rate-limited pairing: %v", err)
	}
}

// P82 (not in the spec): unlock-master's question on a master whose
// promote lock file cannot be read; %v is the read's error.
const unlockUnreadableP82 = "Kunci promosi di server ini tidak bisa dibaca (%v); kunci itu mungkin dipasang untuk promote ke server lain. Perintah ini membuka MySQL server ini untuk ditulis dan menghapus berkas kunci itu tanpa memeriksa kandidat atau replika mana pun; bila salah satunya sudah menjadi master, Anda akan punya dua master yang bisa ditulis. Ketik ya untuk melanjutkan, atau apa saja untuk membatalkan: "

// P83 (not in the spec): what unlock-master --ya says it bypasses on a
// master whose promote lock file cannot be read.
const unlockUnreadableYaP83 = "Perhatian: kunci promosi di server ini tidak bisa dibaca (%v); MySQL dibuka untuk ditulis tanpa memeriksa kandidat atau replika mana pun. Bila salah satunya sudah menjadi master, kini ada dua master yang bisa ditulis."

// TestUnlockMasterAsksWhenLockFileUnreadable (M-3): on a master whose
// promote lock file cannot be read, unlock-master asks first (P82), as
// under a candidate's lock: any answer but "ya", or no input, cancels with
// P3 and changes nothing; "ya" opens and removes the file (C7); --ya opens
// without asking and says what it bypasses (P83); a file that became
// readable while root read the question opens nothing (P4).
func TestUnlockMasterAsksWhenLockFileUnreadable(t *testing.T) {
	f := newUnlockFixture(t)
	broken := func() (string, *mysql.Pins, error) {
		t.Helper()
		dir, p := f.server("master", mysql.PromoteLock{})
		if err := os.WriteFile(filepath.Join(dir, mysql.LockFile), []byte("{bukan json"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, _, cause := p.ReadLock()
		if cause == nil {
			t.Fatal("the broken lock file reads")
		}
		return dir, p, cause
	}

	for _, input := range []string{"", "\n", "tidak\n", "y\n"} {
		dir, _, cause := broken()
		code, out, errOut := runSetRole(input, "unlock-master", "--dir", dir)
		// The marker names no candidate (this server has no dbpanel_cek): P461
		// first (R268), then the question.
		if want := fmt.Sprintf(wantP461, cause) + "\n" + fmt.Sprintf(unlockUnreadableP82, cause) + unlockCancelledP3 + "\n"; code != 1 || out != want || errOut != "" {
			t.Errorf("answer %q: code %d, stdout %q, stderr %q; want 1, P461, P82 then P3", input, code, out, errOut)
		}
		if ro, sro := f.flags(); ro != "1" || sro != "1" {
			t.Errorf("answer %q: read_only %s, super_read_only %s; want 1, 1", input, ro, sro)
		}
		if got := lockFile(t, dir); got != "{bukan json" {
			t.Errorf("answer %q: lock file %q, want it unchanged", input, got)
		}
	}

	dir, p, cause := broken()
	code, out, errOut := runSetRole("ya\n", "unlock-master", "--dir", dir)
	if want := fmt.Sprintf(wantP461, cause) + "\n" + fmt.Sprintf(unlockUnreadableP82, cause) + unlockC7 + "\n"; code != 0 || out != want || errOut != "" {
		t.Errorf("ya: code %d, stdout %q, stderr %q; want 0, P461, P82 then C7", code, out, errOut)
	}
	if ro, sro := f.flags(); ro != "0" || sro != "0" {
		t.Errorf("ya: read_only %s, super_read_only %s; want 0, 0", ro, sro)
	}
	if _, ok, err := p.ReadLock(); ok || err != nil {
		t.Errorf("ya: lock after unlock %v, %v; want none", ok, err)
	}

	dir, p, cause = broken()
	code, out, errOut = runSetRole("", "unlock-master", "--ya", "--dir", dir)
	if want := fmt.Sprintf(wantP461, cause) + "\n" + fmt.Sprintf(unlockUnreadableYaP83, cause) + "\n"; code != 0 || out != unlockC7+"\n" || errOut != want {
		t.Errorf("--ya: code %d, stdout %q, stderr %q; want 0, C7, and P461 and P83 on stderr", code, out, errOut)
	}
	if ro, sro := f.flags(); ro != "0" || sro != "0" {
		t.Errorf("--ya: read_only %s, super_read_only %s; want 0, 0", ro, sro)
	}
	if _, ok, err := p.ReadLock(); ok || err != nil {
		t.Errorf("--ya: lock after unlock %v, %v; want none", ok, err)
	}

	// A lock file that reads again (or is gone) while root read the
	// question: nothing opens on what was shown.
	for _, c := range []struct {
		name   string
		change func(p *mysql.Pins)
	}{
		{"readable again", func(p *mysql.Pins) {
			if err := p.WriteLock(candidateLock()); err != nil {
				t.Error(err)
			}
		}},
		{"removed", func(p *mysql.Pins) {
			if err := p.ClearLock(); err != nil {
				t.Error(err)
			}
		}},
	} {
		dir, p, _ := broken()
		in := &hookReader{r: strings.NewReader("ya\n"), f: func() { c.change(p) }}
		var stdout, stderr bytes.Buffer
		code := RunCLI([]string{"unlock-master", "--dir", dir}, in, &stdout, &stderr)
		if code != 1 || stderr.String() != unlockChangedP4+"\n" || strings.Contains(stdout.String(), unlockC7) {
			t.Errorf("%s: code %d, stdout %q, stderr %q; want 1 and P4", c.name, code, stdout.String(), stderr.String())
		}
		if ro, sro := f.flags(); ro != "1" || sro != "1" {
			t.Errorf("%s: read_only %s, super_read_only %s; want 1, 1", c.name, ro, sro)
		}
	}
}

// textP40 is P40 (not in the spec): the host name in C1 when the kernel
// gives none.
const textP40 = "(nama host tidak diketahui)"

// TestHostNameUnknownP40: when the kernel gives no host name (an error,
// or an empty name), C1 names the host with P40.
func TestHostNameUnknownP40(t *testing.T) {
	stubNoMySQL(t)
	for _, c := range []struct {
		what string
		name string
		err  error
	}{{"error", "", errors.New("uname gagal (test)")}, {"empty", "", nil}} {
		old := cliHostname
		cliHostname = func() (string, error) { return c.name, c.err }
		dir := roleDir(t, "master")
		code, out, errOut := runSetRole("tidak\n", "set-role", "replica", "--dir", dir)
		cliHostname = old
		want := fmt.Sprintf(textC1, textP40, "master", "replica") + "\n" + textC3 + "\n\n" + askText + cancelledText + "\n"
		if code != 1 || out != want || errOut != "" || pinnedRole(t, dir) != "master" {
			t.Errorf("%s: code %d, stdout %q, stderr %q, role %q; want 1, stdout %q, master", c.what, code, out, errOut, pinnedRole(t, dir), want)
		}
	}
}

// fakeMySQL is a MySQL server on a Unix socket that speaks just enough
// of the protocol to be logged in to as root with no password: an error
// packet in place of the greeting (greetErr), or a greeting after
// greetDelay; then pings are answered, and a query is answered with
// queryErr after queryDelay, or never (queryErr 0). silent accepts
// connections and never writes. statusRow answers SHOW REPLICA STATUS
// with one row (a replication channel); with dropAfterStatus the next
// query closes the connection instead.
type fakeMySQL struct {
	Socket          string
	silent          bool
	statusRow       bool
	dropAfterStatus bool
	greetDelay      time.Duration
	greetErr        uint16
	queryDelay      time.Duration
	queryErr        uint16
	done            chan struct{}
}

func startFakeMySQL(t *testing.T, f fakeMySQL) *fakeMySQL {
	t.Helper()
	dir, err := os.MkdirTemp("", "fm")
	if err != nil {
		t.Fatal(err)
	}
	f.Socket = filepath.Join(dir, "mysql.sock")
	ln, err := net.Listen("unix", f.Socket)
	if err != nil {
		t.Fatal(err)
	}
	f.done = make(chan struct{})
	t.Cleanup(func() {
		close(f.done)
		ln.Close()
		os.RemoveAll(dir)
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return &f
}

// wait sleeps d, or until the test ends; false when the test ended.
func (f *fakeMySQL) wait(d time.Duration) bool {
	select {
	case <-time.After(d):
		return true
	case <-f.done:
		return false
	}
}

func (f *fakeMySQL) serve(c net.Conn) {
	defer c.Close()
	if f.silent {
		<-f.done
		return
	}
	if !f.wait(f.greetDelay) {
		return
	}
	if f.greetErr != 0 {
		fakeWrite(c, 0, fakeErr(f.greetErr))
		return
	}
	fakeWrite(c, 0, fakeGreeting())
	if _, _, err := fakeRead(c); err != nil {
		return
	}
	fakeWrite(c, 2, fakeOK)
	for {
		_, p, err := fakeRead(c)
		if err != nil || len(p) == 0 {
			return
		}
		switch p[0] {
		case 0x0e: // COM_PING
			fakeWrite(c, 1, fakeOK)
		case 0x01: // COM_QUIT
			return
		case 0x03: // COM_QUERY
			if f.statusRow && strings.HasPrefix(string(p[1:]), "SHOW REPLICA STATUS") {
				fakeStatusRow(c)
				continue
			}
			if f.dropAfterStatus {
				return
			}
			fallthrough
		default:
			if f.queryErr == 0 {
				<-f.done
				return
			}
			if !f.wait(f.queryDelay) {
				return
			}
			fakeWrite(c, 1, fakeErr(f.queryErr))
		}
	}
}

var fakeOK = []byte{0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00}

// fakeStatusRow writes a result set of one column, Replica_IO_Running,
// and one row, "Yes" (protocol 4.1 with EOF packets).
func fakeStatusRow(c net.Conn) {
	lenenc := func(b []byte, v string) []byte { return append(append(b, byte(len(v))), v...) }
	var col []byte
	for _, v := range []string{"def", "", "", "", "Replica_IO_Running", ""} {
		col = lenenc(col, v)
	}
	col = append(col, 0x0c, 0x21, 0x00, 0x10, 0x00, 0x00, 0x00, 0xfd, 0x00, 0x00, 0x00, 0x00, 0x00)
	eof := []byte{0xfe, 0x00, 0x00, 0x02, 0x00}
	fakeWrite(c, 1, []byte{1})
	fakeWrite(c, 2, col)
	fakeWrite(c, 3, eof)
	fakeWrite(c, 4, lenenc(nil, "Yes"))
	fakeWrite(c, 5, eof)
}

// fakeGreeting is a protocol 10 greeting: protocol 4.1, secure
// connection and plugin auth with mysql_native_password.
func fakeGreeting() []byte {
	b := []byte{0x0a}
	b = append(b, "8.0.46-fake"...)
	b = append(b, 0, 1, 0, 0, 0)
	b = append(b, "abcdefgh"...)
	b = append(b, 0)
	b = append(b, 0x0d, 0xa2) // long password, long flag, with db, protocol 41, transactions, secure connection
	b = append(b, 0x21, 0x02, 0x00)
	b = append(b, 0x08, 0x00) // plugin auth
	b = append(b, 21)
	b = append(b, make([]byte, 10)...)
	b = append(b, "ijklmnopqrst"...)
	b = append(b, 0)
	b = append(b, "mysql_native_password"...)
	return append(b, 0)
}

// fakeErr is an error packet with code n.
func fakeErr(n uint16) []byte {
	return append([]byte{0xff, byte(n), byte(n >> 8), '#'}, "HY000fake error"...)
}

func fakeWrite(c net.Conn, seq byte, p []byte) {
	c.Write(append([]byte{byte(len(p)), byte(len(p) >> 8), byte(len(p) >> 16), seq}, p...))
}

func fakeRead(c net.Conn) (byte, []byte, error) {
	var h [4]byte
	if _, err := io.ReadFull(c, h[:]); err != nil {
		return 0, nil, err
	}
	p := make([]byte, int(h[0])|int(h[1])<<8|int(h[2])<<16)
	_, err := io.ReadFull(c, p)
	return h[3], p, err
}

// fullBacklogAddr is a TCP address on 127.0.0.1 whose listen queue is
// full and never accepted from: a connect to it hangs.
func fullBacklogAddr(t *testing.T) (string, int) {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Close(fd) })
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Listen(fd, 0); err != nil {
		t.Fatal(err)
	}
	sa, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}
	port := sa.(*syscall.SockaddrInet4).Port
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	// The one connection the queue holds.
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return addr, port
}

// storedAccount is a credential store holding p.
type storedAccount struct{ p proto.ConnectParams }

func (s storedAccount) Load() (proto.ConnectParams, bool, error) { return s.p, true, nil }
func (storedAccount) Save(proto.ConnectParams) error             { return errors.New("read only (test)") }
func (storedAccount) Clear() error                               { return errors.New("read only (test)") }

// socketHost is a Host whose MySQL is logged in to as root over socket.
func socketHost(socket string) mysql.Host {
	return mysql.NewHost(mysql.Layout{Socket: socket}, nil, nil, probe.RealSystem(), slog.New(slog.DiscardHandler))
}

// hungUpperBound is the most a set-role to master on a hung MySQL may take
// in these tests: the question's read is cut by setRoleMySQLWait (5 s), then
// the marker step that every set-role master makes is cut at its login and
// at its marker read by markerStartTimeBudget (10 s each), and a marker that
// cannot be read is written over within markerBudget (60 s): the step ends
// in P343 with the record for the agent, as set-role away from quarantined
// does on the same MySQL (a lift cut half way is worse than the wait). The lower bound (4.5 s) is what shows that
// the MySQL really hung, and a bound that did not cut would hold the command
// for 10 minutes (the DSN read timeout). The rest is slack for a loaded
// machine under -race.
const hungUpperBound = 100 * time.Second

// setRoleToMasterTimed runs set-role master on an unassigned agent whose
// MySQL is h, with input on stdin.
func setRoleToMasterTimed(t *testing.T, h mysql.Host, input string) (code int, out, errOut, role string, took time.Duration) {
	t.Helper()
	old := cliMySQLHost
	cliMySQLHost = func(string) (mysql.Host, error) { return h, nil }
	defer func() { cliMySQLHost = old }()
	dir := roleDir(t, "unassigned")
	start := time.Now()
	code, out, errOut = runSetRole(input, "set-role", "master", "--dir", dir)
	return code, out, errOut, pinnedRole(t, dir), time.Since(start)
}

// TestSetRoleHungMySQLCutAtFiveSeconds (R-187 "MySQL yang mati tidak
// menahan perintah"): from unassigned to master, a MySQL that hangs while
// set-role connects (TCP connect, greeting) or queries holds the command
// about setRoleMySQLWait (5 s) and then asks with the unreadable form of
// P394 (unreadable is never none). Each stage is also
// cut by a 1 s context alone, which no other limit of the DSN (connect
// timeout 5 s, read timeout 10 min) would do: the driver honours the
// context while dialling, during the handshake and during a query.
func TestSetRoleHungMySQLCutAtFiveSeconds(t *testing.T) {
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return noMysqldHost(t.TempDir()), nil })
	for _, c := range []struct {
		stage string
		host  func(t *testing.T) mysql.Host
	}{
		{"dial", func(t *testing.T) mysql.Host {
			_, port := fullBacklogAddr(t)
			return mysql.NewHost(mysql.Layout{}, nil, storedAccount{proto.ConnectParams{User: "root", Host: "127.0.0.1", Port: port}},
				probe.RealSystem(), slog.New(slog.DiscardHandler))
		}},
		{"handshake", func(t *testing.T) mysql.Host { return socketHost(startFakeMySQL(t, fakeMySQL{silent: true}).Socket) }},
		{"query", func(t *testing.T) mysql.Host { return socketHost(startFakeMySQL(t, fakeMySQL{}).Socket) }},
	} {
		t.Run(c.stage, func(t *testing.T) {
			h := c.host(t)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			start := time.Now()
			var err error
			if db, oerr := h.Open(ctx); oerr != nil {
				err = oerr
			} else {
				_, err = mysql.FollowsOrLocked(ctx, db)
				db.Close()
			}
			cancel()
			if took := time.Since(start); err == nil || took > 2500*time.Millisecond || mysql.ServerAnswered(err) {
				t.Errorf("1 s context: err %v after %v; want a non-server error within about 1 s", err, took)
			}
			code, out, errOut, role, took := setRoleToMasterTimed(t, h, "tidak\n")
			// A MySQL that does not answer is unreadable evidence: asked.
			if code != 1 || !strings.Contains(out, "\nAgent tidak bisa memastikan server ini bukan bekas replika (") || !strings.HasSuffix(out, askText+cancelledText+"\n") || role != "unassigned" {
				t.Errorf("code %d, stdout %q, stderr %q, role %q; want 1, the unreadable question, unassigned", code, out, errOut, role)
			}
			t.Logf("set-role took %v", took)
			if took < 4500*time.Millisecond || took > 5500*time.Millisecond {
				t.Errorf("set-role took %v; want the 5 s bound", took)
			}
		})
	}
}

// TestSetRoleFiveSecondEdges (R46b): what counts as MySQL answering
// within setRoleMySQLWait. An error packet is an answer: too many
// connections (1040) or shutting down (1053) at the greeting, also 4 s
// late, and a query refused with 1317 (interrupted) 4 s late: set-role
// asks with P394 (unreadable form). A greeting 6 s late is no answer, which
// is unreadable evidence too: the same question, after about 5 s.
func TestSetRoleFiveSecondEdges(t *testing.T) {
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return noMysqldHost(t.TempDir()), nil })
	for _, c := range []struct {
		what string
		f    fakeMySQL
		asks bool
	}{
		{"1040 at the greeting", fakeMySQL{greetErr: 1040}, true},
		{"1053 at the greeting", fakeMySQL{greetErr: 1053}, true},
		{"1040 at the greeting after 4 s", fakeMySQL{greetErr: 1040, greetDelay: 4 * time.Second}, true},
		{"1317 to the query after 4 s", fakeMySQL{queryErr: 1317, queryDelay: 4 * time.Second}, true},
		{"greeting after 6 s", fakeMySQL{greetErr: 1040, greetDelay: 6 * time.Second}, true},
	} {
		t.Run(c.what, func(t *testing.T) {
			h := socketHost(startFakeMySQL(t, c.f).Socket)
			code, out, errOut, role, took := setRoleToMasterTimed(t, h, "tidak\n")
			if c.asks {
				// MySQL answered with an error: what it holds cannot be read, so
				// the question is P394 with the unreadable sentence.
				if want := "Agent tidak bisa memastikan server ini bukan bekas replika ("; code != 1 || !strings.Contains(out, "\n"+want) || !strings.HasSuffix(out, askText+cancelledText+"\n") || role != "unassigned" {
					t.Errorf("code %d, stdout %q, stderr %q, role %q; want 1, a question starting with %q, unassigned", code, out, errOut, role, want)
				}
				if took > 5500*time.Millisecond {
					t.Errorf("set-role took %v", took)
				}
				return
			}
			if code != 0 || strings.Contains(out, askText) || role != "master" {
				t.Errorf("code %d, stdout %q, stderr %q, role %q; want 0, no question, master", code, out, errOut, role)
			}
			t.Logf("set-role took %v", took)
			if took < 4500*time.Millisecond || took > hungUpperBound {
				t.Errorf("set-role took %v; want 5 s for the question and the marker step's own limits", took)
			}
		})
	}
}

// TestSetRolePinsUnreadableDuringQuestion: pins that cannot be read once
// root answered "ya" count as a changed role: nothing is written.
func TestSetRolePinsUnreadableDuringQuestion(t *testing.T) {
	stubNoMySQL(t)
	for _, c := range []struct{ was, role string }{
		{"master", "replica"},
		{"master", "quarantined"},
		{"replica", "master"},
		{"quarantined", "master"},
	} {
		dir := roleDir(t, c.was)
		in := &hookReader{r: strings.NewReader("ya\n"), f: func() {
			writePinFiles(t, dir, map[string]string{mysql.SourceFile: "garbage\n"})
		}}
		var stdout, stderr bytes.Buffer
		code := RunCLI([]string{"set-role", c.role, "--dir", dir}, in, &stdout, &stderr)
		if code != 1 || !strings.Contains(stderr.String(), "Peran server ini berubah selama Anda membaca; jalankan perintah ini lagi.") ||
			pinnedRole(t, dir) != c.was {
			t.Errorf("%s -> %s, pins unreadable meanwhile: code %d, stdout %q, stderr %q, role %q", c.was, c.role, code,
				stdout.String(), stderr.String(), pinnedRole(t, dir))
		}
	}
}

// TestSetRoleNoKeyFileBeforeQuestion: set-role reads this server's MySQL
// with the agent's own config and stored account (the real cliMySQLHost)
// and writes no file before root answers: an agent with no sealing key
// still has none while the question is open, and none after it.
func TestSetRoleNoKeyFileBeforeQuestion(t *testing.T) {
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return noMysqldHost(t.TempDir()), nil })
	fm := startFakeMySQL(t, fakeMySQL{greetErr: 1045})
	old := cliRealHost
	cliRealHost = func(cfg config.Config, creds mysql.CredentialStore, sys probe.System, logger *slog.Logger) (mysql.Host, error) {
		return mysql.NewHost(mysql.Layout{Socket: cfg.MySQLSocket}, nil, creds, sys, logger), nil
	}
	t.Cleanup(func() { cliRealHost = old })
	for _, answer := range []string{"tidak\n", "ya\n"} {
		dir := roleDir(t, "unassigned")
		if err := config.Save(dir, config.Config{PanelAddr: "127.0.0.1:1", ServerID: 1, MySQLSocket: fm.Socket}); err != nil {
			t.Fatal(err)
		}
		noKey := func(when string) {
			t.Helper()
			for _, name := range []string{secretsKeyFile, credFile} {
				if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s %s: %v; want no file", name, when, err)
				}
			}
		}
		in := &hookReader{r: strings.NewReader(answer), f: func() { noKey("while the question is open") }}
		var stdout, stderr bytes.Buffer
		code := RunCLI([]string{"set-role", "master", "--dir", dir}, in, &stdout, &stderr)
		if !in.done || !strings.Contains(stdout.String(), "Agent tidak bisa memastikan server ini bukan bekas replika (") {
			t.Fatalf("answer %q: no question asked: code %d, stdout %q, stderr %q", answer, code, stdout.String(), stderr.String())
		}
		noKey("after the answer " + strings.TrimSpace(answer))
	}
}

// TestSetRoleFiltersReadFailsAsks (fix round 1, M-2; brief: "galat
// membaca replication_applier_filters → bertanya, tidak pernah diam"):
// from unassigned to master, a MySQL that shows a replication channel in
// SHOW REPLICA STATUS and then hangs, or drops the connection, on the
// next query makes set-role ask with C5 at once: nothing is pinned
// without an answer.
func TestSetRoleFiltersReadFailsAsks(t *testing.T) {
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return noMysqldHost(t.TempDir()), nil })
	for _, c := range []struct {
		what string
		f    fakeMySQL
	}{
		{"next query hangs", fakeMySQL{statusRow: true}},
		{"next query drops the connection", fakeMySQL{statusRow: true, dropAfterStatus: true}},
	} {
		t.Run(c.what, func(t *testing.T) {
			h := socketHost(startFakeMySQL(t, c.f).Socket)
			code, out, errOut, role, took := setRoleToMasterTimed(t, h, "tidak\n")
			// The channel row was read before the failure: E3 with P412; nothing
			// on file proves a copy (P525).
			if want := setRoleScreen(t, "unassigned", "master", testP525+" "+testP412); code != 1 || out != want || role != "unassigned" {
				t.Errorf("code %d, stdout %q, stderr %q, role %q, after %v; want 1, stdout %q, unassigned", code, out, errOut, role, took, want)
			}
		})
	}
}

// textP57 is P57 (not in the spec): set-role quarantined on a replica;
// %s is the role it was (the command that undoes it).
const textP57 = "Setelah perintah ini: dalam beberapa detik agent membuat MySQL server ini baca-saja (read-only) dan memasang kunci start; aplikasi tidak bisa menulis ke server ini, juga sesudah MySQL di-restart. Peran karantina biasanya hanya untuk master lama. Untuk membatalkan: sudo dbpanel agent set-role %s."

// TestSetRoleToQuarantinedTexts (Task 25b TX12): the consequence shown
// before set-role quarantined, whole, for every role it is asked from: a
// master keeps C2; a replica gets P57, whose undo (set-role replica) lets
// the agent release the start lock and leaves a read-only replica as
// before; an unassigned server keeps C2, since set-role unassigned would
// leave it read-only, unlike before (stop rule); pins that cannot be
// read keep C2 after the unreadable line.
func TestSetRoleToQuarantinedTexts(t *testing.T) {
	stubNoMySQL(t)
	for _, c := range []struct{ was, consequence string }{
		{"master", textC2},
		{"replica", fmt.Sprintf(textP57, "replica")},
		{"unassigned", textC2},
	} {
		dir := roleDir(t, c.was)
		code, out, errOut := runSetRole("tidak\n", "set-role", "quarantined", "--dir", dir)
		if want := setRoleScreen(t, c.was, "quarantined", c.consequence); code != 1 || out != want || errOut != "" {
			t.Errorf("%s -> quarantined = %d, stdout %q, stderr %q; want 1 and stdout %q", c.was, code, out, errOut, want)
		}
	}
}

// unlockRelockedP103 is unlock-master's line when MySQL reads locked again
// after the lock file went (read_only, super_read_only).
const unlockRelockedP103 = "Kunci promosi sudah dihapus, tetapi MySQL server ini terkunci lagi sementara itu (read_only=%s, super_read_only=%s); jalankan lagi: sudo dbpanel agent unlock-master"

// TestUnlockMasterNoC7WhenGuardRelocks (Task 20a M1): a guard round
// landing between unlock-master's open and its removal of the lock file
// locks MySQL again; unlock-master then says so (P103, exit 1) instead of
// C7, and running it again opens the master and prints C7.
func TestUnlockMasterNoC7WhenGuardRelocks(t *testing.T) {
	f := newUnlockFixture(t)
	dir, p := f.server("master", candidateLock())
	old := unlockAfterOpen
	t.Cleanup(func() { unlockAfterOpen = old })
	unlockAfterOpen = func() {
		// What the guard's round does while the lock file still stands.
		db, err := sql.Open("mysql", f.inst.DSN())
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := mysql.CLILockWrites(context.Background(), db); err != nil {
			t.Error(err)
		}
	}
	code, out, errOut := runCLI("unlock-master", "--ya", "--dir", dir)
	want := fmt.Sprintf(unlockRelockedP103, "ON", "ON")
	if code != 1 || out != "" || !strings.HasSuffix(errOut, want+"\n") {
		t.Errorf("unlock-master crossed by a relock = %d, stdout %q, stderr %q; want 1, no C7, stderr ending %q", code, out, errOut, want)
	}
	if _, ok, err := p.ReadLock(); ok || err != nil {
		t.Errorf("lock file after unlock-master: %v, %v; want none", ok, err)
	}
	unlockAfterOpen = func() {}
	if code, out, errOut := runCLI("unlock-master", "--dir", dir); code != 0 || out != unlockC7+"\n" {
		t.Errorf("unlock-master again = %d, stdout %q, stderr %q; want 0 and C7", code, out, errOut)
	}
	if ro, sro := f.flags(); ro != "0" || sro != "0" {
		t.Errorf("after the second run: read_only %s, super_read_only %s; want 0, 0", ro, sro)
	}
}

// TestUnlockMasterP83OnlyAfterOpen (Task 20a M3): under an unreadable lock
// file, unlock-master --ya says MySQL was opened (P83) only once it was:
// when the open fails, only the failure is said.
func TestUnlockMasterP83OnlyAfterOpen(t *testing.T) {
	dir := t.TempDir()
	p, err := mysql.LoadPins(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.SetRole("master"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, mysql.LockFile), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := cliMySQLHost
	cliMySQLHost = func(string) (mysql.Host, error) { return nil, errors.New("tidak ada MySQL (test)") }
	t.Cleanup(func() { cliMySQLHost = old })
	code, out, errOut := runCLI("unlock-master", "--ya", "--dir", dir)
	if code != 1 || out != "" || strings.Contains(errOut, "MySQL dibuka untuk ditulis") || !strings.Contains(errOut, "tanda kunci promote di sana tidak bisa dibaca dan tidak ada yang dibuka") {
		// R258: MySQL not reached for the marker is P458, before anything opens.
		t.Errorf("unlock-master --ya with the open failing = %d, stdout %q, stderr %q; want 1, the failure only, no P83", code, out, errOut)
	}
}

// unlock-master on a server pinned replica, quarantined or unassigned that
// holds a candidate's promote lock (R113): P174 is the question (role,
// candidate, deadline), P175 the end, P176 what --ya bypasses (candidate,
// deadline, role).
const (
	unlockP174 = "Server ini dipin sebagai %s dan masih menyimpan kunci promote untuk kandidat %s (tenggat %s) dari saat ia " +
		"menjadi master. Perintah ini hanya menghapus berkas kunci itu; MySQL server ini tidak dibuka dan tidak diubah. Sesudah " +
		"kunci ini dihapus, server ini bisa dibuka tanpa pemeriksaan kandidat itu bila kelak dipin master lagi; bila kandidat " +
		"itu sudah menjadi master, Anda lalu punya dua master yang bisa ditulis. Ketik ya untuk melanjutkan, atau apa saja " +
		"untuk membatalkan: "
	unlockP175 = "Kunci promote lama dihapus. MySQL server ini tidak diubah."
	unlockP176 = "Perhatian: kunci promote untuk kandidat %s (tenggat %s) dihapus dari server yang dipin %s tanpa memeriksa " +
		"kandidat itu; MySQL server ini tidak diubah."
)

// noMySQL makes every MySQL connection of the CLI fail the test.
func noMySQL(t *testing.T) {
	t.Helper()
	old := cliMySQLHost
	cliMySQLHost = func(string) (mysql.Host, error) {
		t.Error("the CLI opened a MySQL connection")
		return nil, errors.New("no MySQL in this test")
	}
	t.Cleanup(func() { cliMySQLHost = old })
}

// pinnedWithLock is a new agent directory pinned role ("unassigned": no
// role pin) holding the promote lock l.
func pinnedWithLock(t *testing.T, role string, l mysql.PromoteLock) (string, *mysql.Pins) {
	t.Helper()
	dir := t.TempDir()
	p, err := mysql.LoadPins(dir)
	if err != nil {
		t.Fatal(err)
	}
	if role != "unassigned" {
		if err := p.SetRole(role); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.WriteLock(l); err != nil {
		t.Fatal(err)
	}
	return dir, p
}

// TestUnlockMasterOnNonMasterRemovesCandidateLockOnly (R113, N-2): on a
// server pinned replica, quarantined or unassigned holding a candidate's
// promote lock, unlock-master asks P174; "ya" removes the lock file under
// its flock and opens no MySQL connection (P175); any other answer cancels
// with P3 and keeps the file; a role or lock changed while root read the
// question is refused and keeps the file; --ya removes it without asking,
// saying P176, then P175.
func TestUnlockMasterOnNonMasterRemovesCandidateLockOnly(t *testing.T) {
	// The strict path reads MySQL (nobody first, the claim): a fake session
	// that finds the lock unclaimed, so the questions are P174 and P175 alone.
	useFakeSession(t)
	l := claimRuleLock()
	deadline := l.Deadline.Local().Format(time.RFC3339)
	for _, role := range []string{"replica", "quarantined", "unassigned"} {
		question := fmt.Sprintf(unlockP174, role, l.Candidate, deadline)

		for _, input := range []string{"ya\n", "  ya  \n", "ya"} {
			dir, _ := pinnedWithLock(t, role, l)
			code, out, errOut := runSetRole(input, "unlock-master", "--dir", dir)
			if code != 0 || out != question+unlockP175+"\n" || errOut != "" {
				t.Errorf("%s, answer %q: code %d, stdout %q, stderr %q; want 0, P174 then P175", role, input, code, out, errOut)
			}
			if got := lockFile(t, dir); got != "" {
				t.Errorf("%s, answer %q: lock file %q, want gone", role, input, got)
			}
		}

		for _, input := range []string{"", "\n", "tidak\n", "y\n"} {
			dir, _ := pinnedWithLock(t, role, l)
			before := lockFile(t, dir)
			code, out, errOut := runSetRole(input, "unlock-master", "--dir", dir)
			if code != 1 || out != question+unlockCancelledP3+"\n" || errOut != "" {
				t.Errorf("%s, answer %q: code %d, stdout %q, stderr %q; want 1, P174 then P3", role, input, code, out, errOut)
			}
			if got := lockFile(t, dir); got != before {
				t.Errorf("%s, answer %q: lock file %q, want %q kept", role, input, got, before)
			}
		}

		other := l
		other.Candidate, other.Addr = "10.0.0.4:3306", "10.0.0.4"
		rearmed := l
		rearmed.Deadline = l.Deadline.Add(time.Hour)
		newRole := "replica"
		if role == "replica" {
			newRole = "quarantined"
		}
		for _, c := range []struct {
			name   string
			change func(p *mysql.Pins) error
			want   string
		}{
			{"lock removed", func(p *mysql.Pins) error { return p.ClearLock() }, unlockChangedP4},
			{"other candidate", func(p *mysql.Pins) error { return p.WriteLock(other) }, unlockChangedP4},
			{"re-armed", func(p *mysql.Pins) error { return p.WriteLock(rearmed) }, unlockChangedP4},
			{"lock-master lock", func(p *mysql.Pins) error {
				return p.WriteLock(mysql.PromoteLock{Candidate: mysql.CLILockCandidate, Deadline: l.Deadline})
			}, unlockChangedP4},
			{"role changed", func(p *mysql.Pins) error { return p.SetRole(newRole) }, "Peran server ini berubah selama Anda membaca; jalankan perintah ini lagi."},
			{"pinned master", func(p *mysql.Pins) error { return p.SetRole("master") }, "Peran server ini berubah selama Anda membaca; jalankan perintah ini lagi."},
		} {
			dir, p := pinnedWithLock(t, role, l)
			var changed string
			in := &hookReader{r: strings.NewReader("ya\n"), f: func() {
				if err := c.change(p); err != nil {
					t.Error(err)
				}
				changed = lockFile(t, dir)
			}}
			var stdout, stderr bytes.Buffer
			code := RunCLI([]string{"unlock-master", "--dir", dir}, in, &stdout, &stderr)
			if code != 1 || stdout.String() != question || stderr.String() != c.want+"\n" {
				t.Errorf("%s, %s: code %d, stdout %q, stderr %q; want 1, P174, then %q", role, c.name, code, stdout.String(), stderr.String(), c.want)
			}
			if got := lockFile(t, dir); got != changed {
				t.Errorf("%s, %s: lock file %q, want %q as the change left it", role, c.name, got, changed)
			}
		}

		dir, _ := pinnedWithLock(t, role, l)
		code, out, errOut := runSetRole("", "unlock-master", "--ya", "--dir", dir)
		if want := fmt.Sprintf(unlockP176, l.Candidate, deadline, role) + "\n"; code != 0 || out != unlockP175+"\n" || errOut != want {
			t.Errorf("%s, --ya: code %d, stdout %q, stderr %q; want 0, P175, and P176 on stderr", role, code, out, errOut)
		}
		if got := lockFile(t, dir); got != "" {
			t.Errorf("%s, --ya: lock file %q, want gone", role, got)
		}
	}
}

// TestUnlockMasterOnNonMasterOtherLocksAsToday: on a server pinned
// replica, quarantined or unassigned, a lock file that cannot be read, or
// no lock at all, is refused without a question and without touching the
// lock file or MySQL: no lock with P351. (A lock-master lock on a replica or
// quarantined server: TestUnlockMasterRemovesCLILockOnReplicaAndQuarantined.)
func TestUnlockMasterOnNonMasterOtherLocksAsToday(t *testing.T) {
	noMySQL(t)
	cli := mysql.PromoteLock{Candidate: mysql.CLILockCandidate, Deadline: time.Now().Add(time.Hour).UTC().Truncate(time.Second)}
	refusal := unlockP351 + "\n"
	for _, role := range []string{"replica", "quarantined", "unassigned"} {
		dir, p := pinnedWithLock(t, role, cli)
		if err := os.WriteFile(filepath.Join(dir, mysql.LockFile), []byte("{bukan json"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, _, cause := p.ReadLock()
		if cause == nil {
			t.Fatal("the broken lock file reads")
		}
		want := fmt.Sprintf("server ini dipin sebagai %s dan kunci promosi tidak bisa dibaca (%v); unlock-master hanya untuk master\n", role, cause)
		code, out, errOut := runSetRole("ya\n", "unlock-master", "--ya", "--dir", dir)
		if code != 1 || out != "" || errOut != want {
			t.Errorf("%s, unreadable lock: code %d, stdout %q, stderr %q; want 1 and %q", role, code, out, errOut, want)
		}
		if got := lockFile(t, dir); got != "{bukan json" {
			t.Errorf("%s, unreadable lock: lock file %q, want it kept", role, got)
		}

		if err := p.ClearLock(); err != nil {
			t.Fatal(err)
		}
		code, out, errOut = runSetRole("ya\n", "unlock-master", "--dir", dir)
		if code != 1 || out != "" || errOut != fmt.Sprintf(refusal, role) {
			t.Errorf("%s, no lock: code %d, stdout %q, stderr %q; want 1 and %q", role, code, out, errOut, fmt.Sprintf(refusal, role))
		}
	}
}

// TestP105Gone (R113): set-role no longer touches the promote lock, so it
// has no "role written, lock left" outcome (P105): with the lock file's
// flock held by another process, set-role replica or quarantined on a
// master holding a candidate's lock writes the role at once and leaves the
// lock file as it was.
func TestP105Gone(t *testing.T) {
	for _, role := range []string{"replica", "quarantined"} {
		dir, _ := pinnedWithLock(t, "master", candidateLock())
		before := lockFile(t, dir)
		f, err := os.OpenFile(filepath.Join(dir, mysql.LockFlockFile), os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		code, out, errOut := runSetRole("", "set-role", role, "--ya", "--dir", dir)
		f.Close()
		if code != 0 || strings.Contains(out+errOut, "sudah ditulis") || strings.Contains(out+errOut, "kunci promosi lama") {
			t.Errorf("set-role %s with the lock's flock held: code %d, stdout %q, stderr %q; want 0 and no word of the lock", role, code, out, errOut)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("set-role %s waited %v for the lock's flock", role, d)
		}
		if got := lockFile(t, dir); got != before {
			t.Errorf("set-role %s: lock file %q, want %q unchanged", role, got, before)
		}
		if p, err := mysql.LoadPins(dir); err != nil || p.Role() != role {
			t.Errorf("set-role %s: role %v (%v)", role, p.Role(), err)
		}
	}
}

// TestSetRoleMasterThenUnlockMasterOpensHeldReplica (Task D5 check-first
// (b), P134k): on a replica pin holding both the promote record and the
// hold record, root's set-role master removes both records, and
// unlock-master then opens MySQL. This is the way out P134k names when the
// master is dead.
func TestSetRoleMasterThenUnlockMasterOpensHeldReplica(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	dir := t.TempDir()
	old := cliMySQLHost
	cliMySQLHost = func(d string) (mysql.Host, error) { return inst.Host(), nil }
	t.Cleanup(func() { cliMySQLHost = old })
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return inst.Host(), nil })
	run := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := Main(args, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	flags := func() (ro, sro string) {
		t.Helper()
		db, err := sql.Open("mysql", inst.DSN())
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err := db.QueryRow("SELECT @@GLOBAL.read_only, @@GLOBAL.super_read_only").Scan(&ro, &sro); err != nil {
			t.Fatal(err)
		}
		return ro, sro
	}
	if code, _, errOut := run("set-role", "replica", "--ya", "--dir", dir); code != 0 {
		t.Fatalf("set-role replica = %d, %q", code, errOut)
	}
	p, err := mysql.LoadPins(dir)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if err := p.WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: "10.0.0.1:3306", At: at}); err != nil {
		t.Fatal(err)
	}
	if err := p.WriteHold(mysql.Hold{OldSource: "10.0.0.1:3306", At: at, Cause: mysql.HoldCauseFound}); err != nil {
		t.Fatal(err)
	}
	// The server is locked, as a held replica is.
	db, err := sql.Open("mysql", inst.DSN())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("SET GLOBAL read_only=ON"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("SET GLOBAL super_read_only=ON"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if code, _, errOut := run("unlock-master", "--dir", dir); code != 1 {
		t.Fatalf("unlock-master on the held replica = %d, %q; want 1", code, errOut)
	}
	if code, _, errOut := run("set-role", "master", "--ya", "--dir", dir); code != 0 {
		t.Fatalf("set-role master = %d, %q", code, errOut)
	}
	q, err := mysql.LoadPins(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := q.ReadPromoting(); ok || err != nil {
		t.Errorf("promote record after set-role master: %v, %v; want none", ok, err)
	}
	if _, ok, err := q.ReadHold(); ok || err != nil {
		t.Errorf("hold record after set-role master: %v, %v; want none", ok, err)
	}
	if code, _, errOut := run("unlock-master", "--dir", dir); code != 0 {
		t.Fatalf("unlock-master after set-role master = %d, %q", code, errOut)
	}
	if ro, sro := flags(); ro != "0" || sro != "0" {
		t.Errorf("after the two commands: read_only %s, super_read_only %s; want 0, 0", ro, sro)
	}
}

// TestSetRoleMasterThenUnlockMasterOpensHeldUnassigned (Task D5 fix round 1,
// measurement (c), P237): the same on a server pinned unassigned (a replica
// released with Lepas replika keeps both records), the way out P237 names
// when the master is dead.
func TestSetRoleMasterThenUnlockMasterOpensHeldUnassigned(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	dir := t.TempDir()
	old := cliMySQLHost
	cliMySQLHost = func(d string) (mysql.Host, error) { return inst.Host(), nil }
	t.Cleanup(func() { cliMySQLHost = old })
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return inst.Host(), nil })
	run := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := Main(args, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	flags := func() (ro, sro string) {
		t.Helper()
		db, err := sql.Open("mysql", inst.DSN())
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err := db.QueryRow("SELECT @@GLOBAL.read_only, @@GLOBAL.super_read_only").Scan(&ro, &sro); err != nil {
			t.Fatal(err)
		}
		return ro, sro
	}
	if code, _, errOut := run("set-role", "unassigned", "--ya", "--dir", dir); code != 0 {
		t.Fatalf("set-role replica = %d, %q", code, errOut)
	}
	p, err := mysql.LoadPins(dir)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if err := p.WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: "10.0.0.1:3306", At: at}); err != nil {
		t.Fatal(err)
	}
	if err := p.WriteHold(mysql.Hold{OldSource: "10.0.0.1:3306", At: at, Cause: mysql.HoldCauseFound}); err != nil {
		t.Fatal(err)
	}
	// The server is locked, as a held server is.
	db, err := sql.Open("mysql", inst.DSN())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("SET GLOBAL read_only=ON"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("SET GLOBAL super_read_only=ON"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if code, _, errOut := run("unlock-master", "--dir", dir); code != 1 {
		t.Fatalf("unlock-master on the held replica = %d, %q; want 1", code, errOut)
	}
	if code, _, errOut := run("set-role", "master", "--ya", "--dir", dir); code != 0 {
		t.Fatalf("set-role master = %d, %q", code, errOut)
	}
	q, err := mysql.LoadPins(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := q.ReadPromoting(); ok || err != nil {
		t.Errorf("promote record after set-role master: %v, %v; want none", ok, err)
	}
	if _, ok, err := q.ReadHold(); ok || err != nil {
		t.Errorf("hold record after set-role master: %v, %v; want none", ok, err)
	}
	if code, _, errOut := run("unlock-master", "--dir", dir); code != 0 {
		t.Fatalf("unlock-master after set-role master = %d, %q", code, errOut)
	}
	if ro, sro := flags(); ro != "0" || sro != "0" {
		t.Errorf("after the two commands: read_only %s, super_read_only %s; want 0, 0", ro, sro)
	}
}

// TestCLISetRoleMasterRecordUnreadable (P329): set-role master on a server
// whose promote record cannot be read writes the role, prints the text alone
// and exits 1; the same command, run again on the pinned master, finishes
// once root moved the file away.
func TestCLISetRoleMasterRecordUnreadable(t *testing.T) {
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return nil, mysql.ErrNoMysqld })
	dir := t.TempDir()
	run := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := Main(args, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	if code, _, errOut := run("set-role", "master", "--dir", dir, "--ya"); code != 0 {
		t.Fatalf("set-role master = %d, %q", code, errOut)
	}
	record := filepath.Join(dir, mysql.PromotingFile)
	if err := os.WriteFile(record, []byte("{rusak"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		code, _, errOut := run("set-role", "master", "--dir", dir)
		if code != 1 || !strings.HasPrefix(errOut, "Peran server ini sudah master, tetapi catatan promote di server ini (berkas "+record+") tidak bisa dibaca (") ||
			!strings.HasSuffix(strings.TrimSpace(errOut), "lalu jalankan lagi: sudo dbpanel agent set-role master") {
			t.Fatalf("run %d: set-role master = %d, %q; want P329 alone and exit 1", i, code, errOut)
		}
	}
	if err := os.Remove(record); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := run("set-role", "master", "--dir", dir); code != 0 {
		t.Errorf("set-role master after the file was moved = %d, %q", code, errOut)
	}
}

// TestCLISetRoleMasterUsedListUnreadable (P335): set-role master writes the
// role, then meets a used-nonce list it cannot read: the output says the
// role is master and gives the list's own text, with neither "gagal mengubah
// peran" nor "peran belum diubah"; the same command finishes once the list is
// repaired.
func TestCLISetRoleMasterUsedListUnreadable(t *testing.T) {
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return nil, mysql.ErrNoMysqld })
	dir := t.TempDir()
	run := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := Main(args, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	if code, _, errOut := run("set-role", "master", "--dir", dir, "--ya"); code != 0 {
		t.Fatalf("set-role master = %d, %q", code, errOut)
	}
	p, _ := mysql.LoadPins(dir)
	if err := p.WritePromoting(mysql.Promoting{Mode: "planned", OldSource: "10.0.0.1:3306", At: time.Now(), Nonce: "0123456789abcdef"}); err != nil {
		t.Fatal(err)
	}
	list := filepath.Join(dir, mysql.UsedNoncesFile)
	if err := os.WriteFile(list, []byte("rusak\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := run("set-role", "master", "--dir", dir)
	if code != 1 || !strings.HasPrefix(errOut, "Peran server ini sudah master, tetapi menghapus catatan promote dan catatan tahan belum selesai: daftar nomor kunci promote") {
		t.Fatalf("set-role master = %d, %q, %q; want P335 then P327, exit 1", code, out, errOut)
	}
	for _, bad := range []string{"gagal mengubah peran", "peran belum diubah"} {
		if strings.Contains(out+errOut, bad) {
			t.Errorf("output holds %q, false once the role is written: %q %q", bad, out, errOut)
		}
	}
	// P327 carries its own repair step: P335's rerun ending is not added.
	if strings.Contains(out+errOut, "jalankan lagi: sudo dbpanel agent set-role master") {
		t.Errorf("output holds P335's rerun ending after P327: %q %q", out, errOut)
	}
	if err := os.Remove(list); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := run("set-role", "master", "--dir", dir); code != 0 {
		t.Errorf("set-role master after the list was repaired = %d, %q", code, errOut)
	}
}

// markerOf is the dbp- schema the replication account holds on inst, read
// with SHOW GRANTS ("" when none).
func markerOf(t *testing.T, db *sql.DB) string {
	t.Helper()
	var host string
	if err := db.QueryRow("SELECT Host FROM mysql.user WHERE User = 'dbpanel_cek'").Scan(&host); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query("SHOW GRANTS FOR 'dbpanel_cek'@'" + host + "'")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := ""
	for rows.Next() {
		var l string
		if err := rows.Scan(&l); err != nil {
			t.Fatal(err)
		}
		if m := regexp.MustCompile("ON `(dbp-[^`]*)`\\.\\*").FindStringSubmatch(l); m != nil {
			out += m[1]
		}
	}
	return out
}

// TestRootSetRoleFromQuarantinedResetsMarker: root's set-role away from
// quarantined makes the marker step first: a lock marker (a copy, or the one
// the quarantine kept) becomes dbp-nobody through the lift lock with
// read_only on throughout; dbp-nobody, or none, costs a read and never
// touches the lift lock. When the marker cannot be read or replaced the role
// still changes (root decides), P343 says so and a record is left for the
// agent's guard; when that record cannot be written the role stays (P344).
func TestRootSetRoleFromQuarantinedResetsMarker(t *testing.T) {
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return noMysqldHost(t.TempDir()), nil })
	lockName := "dbp-99999999888877776666555555555555-0123456789abcdef-6553f100"
	type rig struct {
		inst *testmysql.Instance
		db   *sql.DB
		dir  string
		lift string
	}
	newRig := func(t *testing.T, marker string) *rig {
		t.Helper()
		inst := testmysql.Start(t, testmysql.Options{})
		db, err := sql.Open("mysql", inst.DSN())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		if err := testmysql.CreateReplUser(context.Background(), inst.Host(), testmysql.ReplUserParams{User: "dbpanel_cek", Password: "repl-secret-1"}); err != nil {
			t.Fatal(err)
		}
		if marker != "" {
			conn, err := db.Conn(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			var host string
			if err := db.QueryRow("SELECT Host FROM mysql.user WHERE User = 'dbpanel_cek'").Scan(&host); err != nil {
				t.Fatal(err)
			}
			for _, q := range []string{"SET SESSION sql_log_bin = 0", "GRANT SELECT ON `" + marker + "`.* TO 'dbpanel_cek'@'" + host + "'"} {
				if _, err := conn.ExecContext(context.Background(), q); err != nil {
					t.Fatal(err)
				}
			}
		}
		for _, q := range []string{"SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON"} {
			if _, err := db.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
		dir := t.TempDir()
		writePinFiles(t, dir, map[string]string{mysql.RoleFile: "quarantined\n", mysql.SourceFile: "10.0.0.1:3306\n"})
		lift := filepath.Join(t.TempDir(), "agent", "lift.lock")
		setVar(t, &cliLiftLock, lift)
		setVar(t, &cliMySQLHost, func(string) (mysql.Host, error) { return inst.Host(), nil })
		return &rig{inst: inst, db: db, dir: dir, lift: lift}
	}
	role := func(dir string) string {
		b, _ := os.ReadFile(filepath.Join(dir, mysql.RoleFile))
		return strings.TrimSpace(string(b))
	}
	flagsOn := func(t *testing.T, db *sql.DB) {
		t.Helper()
		var sro, ro bool
		if err := db.QueryRow("SELECT @@global.super_read_only, @@global.read_only").Scan(&sro, &ro); err != nil || !sro || !ro {
			t.Errorf("super_read_only=%v read_only=%v (%v); want both on", sro, ro, err)
		}
	}
	for _, to := range []string{"replica", "master", "unassigned"} {
		t.Run("lock marker to "+to, func(t *testing.T) {
			r := newRig(t, lockName)
			code, out, errOut := runSetRole("ya\n", "set-role", to, "--dir", r.dir)
			if code != 0 || role(r.dir) != to && to != "unassigned" {
				t.Fatalf("code %d, role %q, out %q, err %q", code, role(r.dir), out, errOut)
			}
			if got := markerOf(t, r.db); got != "dbp-nobody" {
				t.Errorf("marker after set-role = %q; want dbp-nobody", got)
			}
			if _, err := os.Stat(r.lift); err != nil {
				t.Errorf("lift lock file: %v; the reset must go through the lift gate", err)
			}
			flagsOn(t, r.db)
			if _, err := os.Stat(filepath.Join(r.dir, mysql.LoadMarkerPendingFile)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("record left after a reset: %v", err)
			}
			if strings.Contains(errOut, "tanda kunci promote") {
				t.Errorf("stderr %q after a reset that worked", errOut)
			}
		})
	}
	t.Run("nobody: a read, no lift", func(t *testing.T) {
		r := newRig(t, "dbp-nobody")
		code, out, errOut := runSetRole("ya\n", "set-role", "replica", "--dir", r.dir)
		if code != 0 || role(r.dir) != "replica" {
			t.Fatalf("code %d, role %q, out %q, err %q", code, role(r.dir), out, errOut)
		}
		if got := markerOf(t, r.db); got != "dbp-nobody" {
			t.Errorf("marker after set-role = %q; want dbp-nobody", got)
		}
		if _, err := os.Stat(r.lift); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("lift lock file touched (%v) for a marker that needed no write", err)
		}
		flagsOn(t, r.db)
	})
	// No marker at all is written over, through the lift gate, for every
	// target role (review W5 I-1): a candidate's live record that is not
	// re-keyed would pass beside it.
	for _, to := range []string{"replica", "master", "unassigned"} {
		t.Run("none to "+to+": dbp-nobody through the lift gate", func(t *testing.T) {
			r := newRig(t, "")
			code, out, errOut := runSetRole("ya\n", "set-role", to, "--dir", r.dir)
			if code != 0 || role(r.dir) != to && to != "unassigned" {
				t.Fatalf("code %d, role %q, out %q, err %q", code, role(r.dir), out, errOut)
			}
			if got := markerOf(t, r.db); got != "dbp-nobody" {
				t.Errorf("marker after set-role = %q; want dbp-nobody", got)
			}
			if _, err := os.Stat(r.lift); err != nil {
				t.Errorf("lift lock file: %v; the write must go through the lift gate", err)
			}
			flagsOn(t, r.db)
			if _, err := os.Stat(filepath.Join(r.dir, mysql.LoadMarkerPendingFile)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("record left after a write: %v", err)
			}
		})
	}
	t.Run("cannot be replaced: role changes, record left, P343", func(t *testing.T) {
		r := newRig(t, lockName)
		setVar(t, &cliMySQLHost, func(string) (mysql.Host, error) { return nil, errors.New("tidak ada akun admin (test)") })
		code, out, errOut := runSetRole("ya\n", "set-role", "replica", "--dir", r.dir)
		if code != 0 || role(r.dir) != "replica" {
			t.Fatalf("code %d, role %q, out %q, err %q", code, role(r.dir), out, errOut)
		}
		for _, want := range []string{"Peran sudah diubah, tetapi tanda kunci promote di MySQL server ini tidak bisa diperiksa atau diganti dengan dbp-nobody",
			"tidak ada akun admin (test)", "belum aman dipakai sebagai master"} {
			if !strings.Contains(errOut, want) {
				t.Errorf("stderr lacks %q: %q", want, errOut)
			}
		}
		if _, err := os.Stat(filepath.Join(r.dir, mysql.LoadMarkerPendingFile)); err != nil {
			t.Errorf("no record for the guard: %v", err)
		}
		// A set-role record (review W6 rr1-1): the guard's retry writes
		// dbp-nobody over an absent marker on this replica too.
		if rp, err := mysql.LoadPins(r.dir); err != nil {
			t.Error(err)
		} else if gen, _, err := rp.LoadMarkerPending(); err != nil || !mysql.IsRoleMarkerRecord(gen) {
			t.Errorf("record %q (%v); want a set-role record", gen, err)
		}
		if got := markerOf(t, r.db); got != lockName {
			t.Errorf("marker = %q; want it untouched", got)
		}
	})
	t.Run("record cannot be written: role stays, P344", func(t *testing.T) {
		r := newRig(t, lockName)
		setVar(t, &cliMySQLHost, func(string) (mysql.Host, error) { return nil, errors.New("tidak ada akun admin (test)") })
		if err := os.Mkdir(filepath.Join(r.dir, mysql.LoadMarkerPendingFile), 0o755); err != nil {
			t.Fatal(err)
		}
		code, _, errOut := runSetRole("ya\n", "set-role", "replica", "--dir", r.dir)
		if code != 1 || role(r.dir) != "quarantined" || !strings.Contains(errOut, "Peran tidak diubah: catatan pemeriksaan tanda kunci promote tidak bisa ditulis") {
			t.Errorf("code %d, role %q, err %q; want 1, quarantined and P344", code, role(r.dir), errOut)
		}
	})
	t.Run("a set-role record that stands is kept; a load record is replaced by one", func(t *testing.T) {
		// Review W6 m-2: a load record that stands (or an unreadable one)
		// is replaced by a set-role record when the step fails; a set-role
		// record is left as it is. With the step ok nothing is touched.
		for _, tc := range []struct {
			name     string
			ok       bool
			rec      string
			wantKept bool
		}{
			{"step ok, load record", true, "0123456789abcdef\n", true},
			{"step ok, set-role record", true, "role-0123456789abcdef\n", true},
			{"step fails, set-role record", false, "role-0123456789abcdef\n", true},
			{"step fails, load record", false, "0123456789abcdef\n", false},
		} {
			r := newRig(t, "dbp-nobody")
			if !tc.ok {
				setVar(t, &cliMySQLHost, func(string) (mysql.Host, error) { return nil, errors.New("tidak ada akun admin (test)") })
			}
			rec := filepath.Join(r.dir, mysql.LoadMarkerPendingFile)
			if err := os.WriteFile(rec, []byte(tc.rec), 0o644); err != nil {
				t.Fatal(err)
			}
			if code, out, errOut := runSetRole("ya\n", "set-role", "replica", "--dir", r.dir); code != 0 || role(r.dir) != "replica" {
				t.Fatalf("%s: code %d, out %q, err %q", tc.name, code, out, errOut)
			}
			b, err := os.ReadFile(rec)
			if err != nil {
				t.Errorf("%s: record: %v", tc.name, err)
			} else if tc.wantKept && string(b) != tc.rec {
				t.Errorf("%s: record = %q; want it kept as it was", tc.name, b)
			} else if !tc.wantKept && (string(b) == tc.rec || !mysql.IsRoleMarkerRecord(strings.TrimSpace(string(b)))) {
				t.Errorf("%s: record = %q; want a set-role record over the load record", tc.name, b)
			}
		}
	})
	t.Run("to quarantined: no step", func(t *testing.T) {
		r := newRig(t, lockName)
		code, _, errOut := runSetRole("ya\n", "set-role", "quarantined", "--dir", r.dir)
		if code != 0 {
			t.Fatalf("code %d, err %q", code, errOut)
		}
		if got := markerOf(t, r.db); got != lockName {
			t.Errorf("marker = %q; want it untouched by a set-role to quarantined", got)
		}
	})
}

const (
	textP314 = "MySQL server ini tidak bisa diperiksa (tidak ada MySQL (test)), jadi tidak diketahui apakah ia masih mengikuti master lain."
	textP315 = "Setelah perintah ini: dalam beberapa detik agent membuat MySQL server ini baca-saja (read-only) dan memasang kunci start; aplikasi tidak bisa menulis ke server ini, juga sesudah MySQL di-restart. Jalankan hanya di master lama, sesudah server lain menjadi master. Untuk membatalkan: kembalikan peran server ini seperti sebelumnya dengan sudo dbpanel agent set-role <peran>; jadikan master hanya bila server ini tidak mengikuti master lain."
)

// TestSetRoleMasterUnreadableMySQLAsksP314 (AG-6): when cliMySQLHost fails,
// unassigned to master asks C5 with P314 before C1.
func TestSetRoleMasterUnreadableMySQLAsksP314(t *testing.T) {
	stubNoMySQL(t)
	dir := roleDir(t, "unassigned")
	code, out, errOut := runSetRole("tidak\n", "set-role", "master", "--dir", dir)
	want := textP314 + "\n" + setRoleScreen(t, "unassigned", "master", textC5)
	if code != 1 || out != want || pinnedRole(t, dir) != "unassigned" {
		t.Errorf("code %d, stdout %q, stderr %q, role %q; want 1, stdout %q, unassigned", code, out, errOut, pinnedRole(t, dir), want)
	}
	if code, _, errOut := runSetRole("ya\n", "set-role", "master", "--dir", dir); code != 0 || pinnedRole(t, dir) != "master" {
		t.Errorf("ya: code %d, stderr %q, role %q; want 0, master", code, errOut, pinnedRole(t, dir))
	}
}

// TestSetRoleMasterYaSkipsP314: --ya skips the question and P314.
func TestSetRoleMasterYaSkipsP314(t *testing.T) {
	stubNoMySQL(t)
	dir := roleDir(t, "unassigned")
	code, out, errOut := runSetRole("", "set-role", "master", "--dir", dir, "--ya")
	if code != 0 || pinnedRole(t, dir) != "master" || strings.Contains(out, "tidak bisa diperiksa") || strings.Contains(out, askText) {
		t.Errorf("code %d, stdout %q, stderr %q, role %q; want 0, master, no P314, no question", code, out, errOut, pinnedRole(t, dir))
	}
}

// TestSetRoleQuarantinedUnreadablePinP315 (AG-7): with pins that cannot be
// read, set-role quarantined shows P315 in place of C2.
func TestSetRoleQuarantinedUnreadablePinP315(t *testing.T) {
	stubNoMySQL(t)
	dir := unreadablePins(t)
	code, out, errOut := runSetRole("tidak\n", "set-role", "quarantined", "--dir", dir)
	if code != 1 || !strings.Contains(out, "); server ini mungkin dikarantina (quarantined).\n"+textP315+"\n\n"+askText) ||
		strings.Contains(out, textC2) || strings.Contains(out, "Server ini: ") {
		t.Errorf("code %d, stdout %q, stderr %q; want P315 in place of C2", code, out, errOut)
	}
}

// TestSetRoleMasterNoMysqldAsksNothing: a paired server with no MySQL
// installed follows nothing, so unassigned to master neither asks nor
// prints P314.
func TestSetRoleMasterNoMysqldAsksNothing(t *testing.T) {
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return nil, mysql.ErrNoMysqld })
	old := cliMySQLHost
	cliMySQLHost = func(string) (mysql.Host, error) { return nil, mysql.ErrNoMysqld }
	t.Cleanup(func() { cliMySQLHost = old })
	dir := roleDir(t, "unassigned")
	code, out, errOut := runSetRole("", "set-role", "master", "--dir", dir)
	if code != 0 || pinnedRole(t, dir) != "master" || strings.Contains(out, "tidak bisa diperiksa") || strings.Contains(out, askText) {
		t.Errorf("code %d, stdout %q, stderr %q, role %q; want 0, master, no P314, no question", code, out, errOut, pinnedRole(t, dir))
	}
}

// TestSetRoleMasterMySQLNotRunningAsksUnreadable (C14-M3, changed by the
// fix of review I-1): MySQL installed but not running (a host whose socket
// answers nothing) is unreadable evidence, so unassigned to master asks with
// the unreadable form of P394 and no P314; --ya skips. No mysqld is started.
func TestSetRoleMasterMySQLNotRunningAsksUnreadable(t *testing.T) {
	tmp := t.TempDir()
	// A socket path of its own, so that no real mysqld on this machine
	// answers in its place.
	cnf := filepath.Join(tmp, "my.cnf")
	h := mysql.NewHost(mysql.Layout{ConfigFile: cnf, ConfigFiles: []string{cnf}, Socket: filepath.Join(tmp, "mysql.sock")}, nil, nil, probe.RealSystem(), nil)
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return h, nil })
	old := cliMySQLHost
	cliMySQLHost = func(string) (mysql.Host, error) { return h, nil }
	t.Cleanup(func() { cliMySQLHost = old })
	dir := roleDir(t, "unassigned")
	start := time.Now()
	code, out, errOut := runSetRole("tidak\n", "set-role", "master", "--dir", dir)
	if code != 1 || pinnedRole(t, dir) != "unassigned" || strings.Contains(out, "tidak bisa diperiksa") ||
		!strings.Contains(out, "\nAgent tidak bisa memastikan server ini bukan bekas replika (MySQL tidak bisa dibuka: ") || !strings.HasSuffix(out, askText+cancelledText+"\n") {
		t.Errorf("code %d, stdout %q, stderr %q, role %q; want 1, the unreadable question, unassigned", code, out, errOut, pinnedRole(t, dir))
	}
	if d := time.Since(start); d > 6*time.Second {
		t.Errorf("set-role took %v", d)
	}
	code, out, errOut = runSetRole("", "set-role", "master", "--dir", dir, "--ya")
	if code != 0 || pinnedRole(t, dir) != "master" || strings.Contains(out, askText) {
		t.Errorf("--ya: code %d, stdout %q, stderr %q, role %q; want 0, master, no question", code, out, errOut, pinnedRole(t, dir))
	}
}

// TestForgetReplicaTakesP405Host (AG2-5): P405 tells root to type
// "forget-replica <host>" with the host as the agent's list stores it; the
// CLI takes that string as typed, an IPv6 address included.
func TestForgetReplicaTakesP405Host(t *testing.T) {
	for _, host := range []string{"10.9.9.7", "db-r2.example.net", "fd00::7", "::1"} {
		dir := t.TempDir()
		seen := filepath.Join(t.TempDir(), "replicas-seen")
		oldSeen := cliSeenPath
		cliSeenPath = seen
		t.Cleanup(func() { cliSeenPath = oldSeen })
		if err := mysql.RecordReplicasSeen(seen, []string{host}, time.Now()); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		if code := Main([]string{"forget-replica", host, "--dir", dir}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "replika "+host+" dihapus") {
			t.Errorf("forget-replica %q = %d, %q, %q", host, code, stdout.String(), stderr.String())
		}
		if ok, err := mysql.ReplicaSeen(seen, host); ok || err != nil {
			t.Errorf("%q still seen: %v, %v", host, ok, err)
		}
	}
}
