package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/ca"
	"github.com/husmin-fajrin/db-panel/internal/pki"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The texts of a pairing that failed after the panel answered 200 (M3,
// C13-cf1), written out in full.
const (
	// wantP356: the answer came from the pinned panel (web pin): the token
	// is spent and the server paired.
	wantP356 = "Panel sudah menerima token pairing ini, jadi token itu sudah terpakai dan perintah yang sama akan ditolak. " +
		"Bila server ini sudah pernah terpasang, agent lamanya sudah diputus dari panel dan sertifikatnya tidak diterima lagi."
	// wantP357: the answer may not be the panel's (no web pin).
	wantP357 = "Bila jawaban itu datang dari panel Anda, token pairing ini sudah terpakai dan perintah yang sama akan ditolak; " +
		"bila server ini juga sudah pernah terpasang, agent lamanya sudah diputus dari panel dan sertifikatnya tidak diterima lagi."
	// wantP358: the exit from the server's page, true whether the server is
	// paired now or not.
	wantP358 = "Buka halaman server ini di panel: bila ada tombol Buat token baru, klik itu; bila tidak, klik Pasang ulang agent. " +
		"Lalu jalankan perintah pemasangan yang ditampilkan di server ini."
	// wantP359: a local pairing the panel refused (403).
	wantP359 = "Server ini adalah host panel: jalankan ulang install.sh di host panel (perintah yang sama dengan bagian " +
		"Pasang panel di README). Memulai ulang dbpanel-agent saja tidak cukup: berkas tokennya masih berisi token yang " +
		"ditolak itu."
)

// signingPanel answers every pairing with 200 and a certificate the CA
// signs for the request's CSR; answer may change the response first.
func signingPanel(t *testing.T, tls bool, answer func(*proto.PairResponse) []byte) (*httptest.Server, string) {
	t.Helper()
	authority, err := ca.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req proto.PairRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		cert, _, err := authority.IssueAgentCert([]byte(req.CSRPEM), 7)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		pr := proto.PairResponse{ServerID: 7, AgentAddr: "panel.example:8443", CAPEM: string(authority.CAPEM()), CertPEM: string(cert)}
		body, _ := json.Marshal(pr)
		if answer != nil {
			body = answer(&pr)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(body)
	})
	var ts *httptest.Server
	if tls {
		ts = httptest.NewTLSServer(h)
	} else {
		ts = httptest.NewServer(h)
	}
	t.Cleanup(ts.Close)
	fp, err := pki.Fingerprint(authority.CAPEM())
	if err != nil {
		t.Fatal(err)
	}
	return ts, fp
}

func marshal(v proto.PairResponse) []byte {
	b, _ := json.Marshal(v)
	return b
}

// TestPairFailureAfterAnswerSaysTokenSpent (M3): every failure after the
// panel answered 200 is a *PairSpentError that keeps its cause; "agent pair"
// prints the cause, the token sentences (P356 for an answer from the pinned
// panel, P357 otherwise) and the exit from the server's page (P358), and
// exits with exitPairSpent. No text says to run the same command again.
func TestPairFailureAfterAnswerSaysTokenSpent(t *testing.T) {
	for _, c := range []struct {
		name   string
		tls    bool // the panel's key is pinned (--web-pin)
		pinCA  bool
		answer func(*proto.PairResponse) []byte
		dirBad bool // the agent directory cannot be written
		cause  string
	}{
		{name: "invalid json", answer: func(*proto.PairResponse) []byte { return []byte("{") }, cause: "jawaban panel tidak valid"},
		{name: "incomplete", answer: func(pr *proto.PairResponse) []byte { pr.ServerID = 0; return marshal(*pr) }, cause: "jawaban panel tidak lengkap"},
		{name: "other CA", pinCA: true, answer: func(pr *proto.PairResponse) []byte { pr.CAPEM = "x"; return marshal(*pr) }, cause: "CA panel tidak cocok"},
		{name: "invalid certificate", pinCA: true, answer: func(pr *proto.PairResponse) []byte { pr.CertPEM = "x"; return marshal(*pr) }, cause: "sertifikat dari panel tidak valid"},
		{name: "write fails", dirBad: true, cause: "buat direktori"},
		{name: "pinned panel, invalid json", tls: true, answer: func(*proto.PairResponse) []byte { return []byte("{") }, cause: "jawaban panel tidak valid"},
		{name: "pinned panel, write fails", tls: true, dirBad: true, cause: "buat direktori"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ts, fp := signingPanel(t, c.tls, c.answer)
			dir := t.TempDir()
			if c.dirBad {
				// A file where the directory should be: nothing can be written.
				dir = filepath.Join(dir, "file")
				if err := os.WriteFile(dir, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			opts := PairOptions{}
			if c.pinCA {
				opts.CASHA256 = fp
			}
			if c.tls {
				opts.WebPin = pinOf(t, ts)
			}
			_, err := Pair(context.Background(), ts.URL, "AAAAA-BBBBB-CCCCC", dir, nil, opts)
			var spent *PairSpentError
			if !errors.As(err, &spent) {
				t.Fatalf("err = %v (%T); want a *PairSpentError", err, err)
			}
			if !strings.Contains(spent.Cause.Error(), c.cause) || spent.Sure != c.tls {
				t.Errorf("cause %q, sure %v; want %q, %v", spent.Cause, spent.Sure, c.cause, c.tls)
			}
			if c.name == "other CA" && !errors.Is(err, ErrCAMismatch) {
				t.Errorf("err %v does not wrap ErrCAMismatch", err)
			}
			var out bytes.Buffer
			code := pairFailed(err, &out)
			tokenText := wantP357
			if c.tls {
				tokenText = wantP356
			}
			want := "pemasangan gagal: " + panelText(spent.Cause.Error(), maxPairErr) + ". " + tokenText + " " + wantP358 + "\n"
			if code != exitPairSpent || out.String() != want {
				t.Errorf("pairFailed = %d, %q\nwant %d, %q", code, out.String(), exitPairSpent, want)
			}
			if strings.Contains(strings.ToLower(out.String()), "ulangi") {
				t.Errorf("the text says to run it again: %q", out.String())
			}
		})
	}
}

// TestPairBodyReadFailureAfterOKIsSpent: a 200 whose body breaks off is
// read after the panel spent the token: a *PairSpentError too.
func TestPairBodyReadFailureAfterOKIsSpent(t *testing.T) {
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
		_, _ = c.Write([]byte("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 1000\r\n\r\n{\"server_id\":"))
	}()
	_, err = Pair(context.Background(), "http://"+ln.Addr().String(), "AAAAA-BBBBB-CCCCC", t.TempDir(), nil, PairOptions{})
	var spent *PairSpentError
	if !errors.As(err, &spent) || !strings.Contains(spent.Cause.Error(), "baca jawaban panel") {
		t.Fatalf("err = %v; want a *PairSpentError with the read's cause", err)
	}
}

// TestPairFailureBeforeAnswerIsNotSpent: a refusal (403) or a failure
// before any answer is no *PairSpentError and keeps exit status 1.
func TestPairFailureBeforeAnswerIsNotSpent(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(ts.Close)
	_, err := Pair(context.Background(), ts.URL, "AAAAA-BBBBB-CCCCC", t.TempDir(), nil, PairOptions{})
	var spent *PairSpentError
	if errors.As(err, &spent) || !errors.Is(err, errTokenRefused) {
		t.Fatalf("err = %v; want the panel's refusal, not spent", err)
	}
	if code := pairFailed(err, io.Discard); code != 1 {
		t.Errorf("pairFailed = %d; want 1", code)
	}
}

// TestPairBadAgentAddrExitsSpent: P346 is a failure after the answer too:
// its exit status tells the install script not to add its "ulangi" line.
func TestPairBadAgentAddrExitsSpent(t *testing.T) {
	var out bytes.Buffer
	if code := pairFailed(ErrBadAgentAddr, &out); code != exitPairSpent || out.String() != "pemasangan gagal: "+ErrBadAgentAddr.Error()+"\n" {
		t.Errorf("pairFailed = %d, %q", code, out.String())
	}
}

// TestLocalPairFailureAfterAnswerNamesInstaller (M3): on the panel host's
// routes ("dbpanel agent" with local-pair-token, "agent pair --token-file"),
// a failure after the pinned panel answered prints the cause, P356 and the
// local exit (install.sh again); the token file stays and no agent.yaml is
// written.
func TestLocalPairFailureAfterAnswerNamesInstaller(t *testing.T) {
	ts, _ := signingPanel(t, true, func(*proto.PairResponse) []byte { return []byte("{") })
	for _, route := range []string{"run", "token-file"} {
		t.Run(route, func(t *testing.T) {
			dir := t.TempDir()
			path := writeTokenFile(t, dir, "LOCAL-AAAAA-BBBBB\n"+pinOf(t, ts)+"\n")
			args := []string{"--dir", dir, "--panel", ts.URL}
			if route == "token-file" {
				args = []string{"pair", "--panel", ts.URL, "--token-file", path, "--dir", dir}
			}
			var errb bytes.Buffer
			code := Main(args, io.Discard, &errb)
			head, rest, _ := strings.Cut(errb.String(), ". "+wantP356+" ")
			if code != 1 || !strings.HasPrefix(head, "pemasangan gagal: jawaban panel tidak valid") || rest != textBadAddrLocal+"\n" {
				t.Errorf("exit %d, stderr %q; want 1, the cause, P356 and the local exit", code, errb.String())
			}
			if _, err := os.Stat(path); err != nil {
				t.Errorf("token file: %v; want it kept", err)
			}
			if _, err := os.Stat(filepath.Join(dir, "agent.yaml")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("agent.yaml: %v; want none", err)
			}
		})
	}
}

// TestRunLocalTokenRefusedNamesInstaller (C13-cf2): "dbpanel agent" on the
// panel host whose token the panel refused (403) names the exit that works
// there (install.sh again, P359), with the token file kept.
func TestRunLocalTokenRefusedNamesInstaller(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(ts.Close)
	dir := t.TempDir()
	path := writeTokenFile(t, dir, "LOCAL-AAAAA-BBBBB\n"+pinOf(t, ts)+"\n")
	var errb bytes.Buffer
	code := Main([]string{"--dir", dir, "--panel", ts.URL}, io.Discard, &errb)
	if want := "pemasangan gagal: token ditolak oleh panel. " + wantP359 + "\n"; code != 1 || errb.String() != want {
		t.Errorf("exit %d, stderr %q; want 1, %q", code, errb.String(), want)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("token file: %v; want it kept", err)
	}
}

const (
	// wantP375 is the token sentence after a 5xx answer: the panel's
	// handler answers 500 both before it consumes the token and after.
	wantP375 = "Panel gagal menyelesaikan pairing; token pairing ini mungkin sudah terpakai, jadi perintah yang sama bisa ditolak. Agent lama server ini, bila ada, tidak diputus oleh pairing ini."
	// wantP377 is the panel host's exit after a 5xx answer.
	wantP377 = "Server ini adalah host panel: jalankan ulang install.sh di host panel (perintah yang sama dengan bagian Pasang panel di README). Memulai ulang dbpanel-agent saja mungkin tidak cukup: berkas tokennya masih berisi token yang mungkin sudah terpakai."
)

// TestPairServerErrorMaySpendToken (review o1): a 5xx answer may come after
// the panel consumed the token, so it is said as "may be spent" with the
// exit from the server's page, exit 4; a 4xx answer is not.
func TestPairServerErrorMaySpendToken(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
		cause  string
	}{
		{500, `{"error":"kesalahan internal"}`, "panel menjawab 500 Internal Server Error: kesalahan internal"},
		{502, "", "panel menjawab 502 Bad Gateway"},
	} {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(c.status)
			io.WriteString(w, c.body)
		}))
		_, err := Pair(context.Background(), ts.URL, "AAAAA-BBBBB-CCCCC", t.TempDir(), nil, PairOptions{})
		ts.Close()
		var spent *PairSpentError
		if !errors.As(err, &spent) {
			t.Errorf("%d: err = %v; want PairSpentError", c.status, err)
			continue
		}
		var errb bytes.Buffer
		want := "pemasangan gagal: " + c.cause + ". " + wantP375 + " " + textPairSpentRemote + "\n"
		if code := pairFailed(err, &errb); code != 4 || errb.String() != want {
			t.Errorf("%d: pairFailed = %d, %q; want 4, %q", c.status, code, errb.String(), want)
		}
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer ts.Close()
	_, err := Pair(context.Background(), ts.URL, "AAAAA-BBBBB-CCCCC", t.TempDir(), nil, PairOptions{})
	var spent *PairSpentError
	if errors.As(err, &spent) || pairFailed(err, io.Discard) != 1 {
		t.Errorf("400: err = %v; want not spent, exit 1", err)
	}
}

// TestRunLocalServerErrorNamesInstaller (review o1): on the panel host a
// 5xx answer names install.sh with "may be spent", and the token file stays.
func TestRunLocalServerErrorNamesInstaller(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(ts.Close)
	dir := t.TempDir()
	path := writeTokenFile(t, dir, "LOCAL-AAAAA-BBBBB\n"+pinOf(t, ts)+"\n")
	var errb bytes.Buffer
	code := Main([]string{"--dir", dir, "--panel", ts.URL}, io.Discard, &errb)
	if want := "pemasangan gagal: panel menjawab 500 Internal Server Error. " + wantP375 + " " + wantP377 + "\n"; code != 1 || errb.String() != want {
		t.Errorf("exit %d, stderr %q; want 1, %q", code, errb.String(), want)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("token file: %v; want it kept", err)
	}
}
