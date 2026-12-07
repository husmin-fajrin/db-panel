//go:build e2e_browser

package panel

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/auth"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
)

// TestE2EBrowserConfirm runs scripts/e2e_browser_confirm.js against a
// panel with a master and a replica: in Chromium, "Resync ulang" goes
// through the password confirmation dialog and posts the form with a
// confirmation token, and the resync job succeeds. Not part of go test:
//
//	go test -tags e2e_browser -run TestE2EBrowserConfirm ./internal/panel/
//
// It needs mysqld, Node with the playwright package (require("playwright"))
// and its Chromium.
func TestE2EBrowserConfirm(t *testing.T) {
	skipWithoutE2E(t)
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	if err := exec.Command("node", "-e", `require("playwright")`).Run(); err != nil {
		t.Skip("the playwright package is not installed for node")
	}
	e := startE2ETopology(t)
	cmd := exec.Command("node", "../../scripts/e2e_browser_confirm.js")
	cmd.Env = append(noProxyEnv(),
		"BASE="+e.ui.base,
		"PASSWORD="+e.ui.password,
		"REPLICA_ID="+strconv.FormatInt(e.replicaSrv, 10),
		"REPLICA_NAME="+e.replicaName,
	)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("browser check: %v", err)
	}
	id, ok := strings.CutPrefix(strings.TrimSpace(string(out)), "/jobs/")
	if !ok {
		t.Fatalf("browser check ended on %q, want a job page", out)
	}
	job := waitJob(t, e.p, id, e2eCreateTimeout, nil)
	if job.Kind != "resync_replica" || job.Status != store.JobSucceeded {
		t.Fatalf("job %s ended %s: %s\n%s", job.Kind, job.Status, job.Error, jobLogText(t, e.p, id))
	}
}

// Texts of the light confirmation (spec 5.11), copied from the code.
const (
	// T30: the Stop replika dialog; %s is the replica.
	browserT30 = "Hentikan replikasi di %s? Lag membesar sampai replikasi dijalankan lagi; data yang masuk ke master " +
		"sesudah ini tidak ada di replika ini."
	// T2: the password dialog of a light action.
	browserT2 = "Kata sandi panel diminta sekali; selama 10 menit sesudahnya tindakan seperti ini tidak memintanya lagi."
	// P34 (not in the spec): the dialog's heading while it asks no
	// password; browserHeadingPassword once it asks for one.
	browserHeadingWindow   = "Konfirmasi tindakan"
	browserHeadingPassword = "Konfirmasi dengan kata sandi"
)

// TestE2EBrowserLightConfirm runs scripts/e2e_browser_light_confirm.js
// against a panel with a master and a replica whose sessions read a clock
// the test moves: in Chromium, inside the password window the Stop replika
// dialog shows T30 and the heading P34 with no password field and posts
// the form; once the clock is 10 minutes on, the same dialog asks for the
// password with T2 under the heading "Konfirmasi dengan kata sandi".
// Not part of go test:
//
//	go test -tags e2e_browser -run TestE2EBrowserLightConfirm ./internal/panel/
//
// It needs mysqld, Node with the playwright package and its Chromium.
func TestE2EBrowserLightConfirm(t *testing.T) {
	skipWithoutE2E(t)
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	if err := exec.Command("node", "-e", `require("playwright")`).Run(); err != nil {
		t.Skip("the playwright package is not installed for node")
	}
	// The sessions' clock: the real one plus offset, which the test moves
	// when the script asks.
	var offset atomic.Int64
	clock := func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
	e := startE2ETopologyWith(t, func(p *Panel) {
		p.Sessions = auth.NewSessions(sessionTTL, clock, auth.WithMaxAge(sessionMaxAge), auth.WithValidator(p.epoch.valid))
	})
	cmd := exec.Command("node", "../../scripts/e2e_browser_light_confirm.js")
	cmd.Env = append(noProxyEnv(),
		"BASE="+e.ui.base,
		"PASSWORD="+e.ui.password,
		"REPLICA_ID="+strconv.FormatInt(e.replicaSrv, 10),
		"T30="+fmt.Sprintf(browserT30, e.replicaName),
		"T2="+browserT2,
		"HEADING_WINDOW="+browserHeadingWindow,
		"HEADING_PASSWORD="+browserHeadingPassword,
	)
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var lines []string
	sc := bufio.NewScanner(stdout)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		lines = append(lines, line)
		if line == "MAJUKAN" {
			// Past the window: 10 minutes after the browser's login.
			offset.Add(int64(10*time.Minute + time.Second))
			if _, err := io.WriteString(stdin, "ok\n"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("browser check: %v (output %q)", err, lines)
	}
	if len(lines) == 0 || lines[len(lines)-1] != "selesai" {
		t.Fatalf("browser check ended with %q, want selesai", lines)
	}
	if r, err := e.p.Store.GetReplicaByServer(e.replicaSrv); err != nil || !r.Paused {
		t.Fatalf("replica after the second Stop replika = %+v, %v; want stopped", r, err)
	}
}
