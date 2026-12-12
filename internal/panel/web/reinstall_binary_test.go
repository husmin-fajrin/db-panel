package web_test

import (
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/panel/agentapi"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
)

// TestReinstallScriptReplacesAgentBinary is the exit check of spec 14 item
// 16 (D16) for P408: "Pasang ulang agent" on an already paired server must
// make the panel's script download the agent binary and install it over the
// existing agent program, not only when that file is missing. The test
// takes the command the confirmed re-pairing shows, renders the script that
// command's token is served with, and checks that the script downloads
// /agent/bin/<arch> unconditionally and moves it over the path the agent's
// systemd unit runs.
func TestReinstallScriptReplacesAgentBinary(t *testing.T) {
	e, _, clock, srv := repairEnv(t)
	c := e.cookie()
	form := url.Values{"confirm_token": {windowToken(t, e, web.ActRepairToken, "server", srv.ID, c)}}
	rec := e.do("POST", "/servers/1/token", form, c)
	wantCode(t, rec, 200)
	token := shownToken(t, rec)
	if _, err := e.st.PeekPairToken(token, clock.Now()); err != nil {
		t.Fatalf("the shown token is not an active pairing token: %v", err)
	}
	// The command fetches the script served for that token and runs it.
	wantBody(t, rec, "/agent/install?token="+token, "sudo bash")

	script, err := agentapi.RenderInstallScript(agentapi.InstallScriptParams{
		PanelURL: testPublicURL, Token: token, AgentAddr: "192.168.1.10:8443", CASHA256: strings.Repeat("ab", 32),
		WebPin: testWebPin, BinSHA256: map[string]string{"amd64": strings.Repeat("cd", 32), "arm64": strings.Repeat("ef", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	s := string(script)

	// The program path: the one the unit starts.
	m := regexp.MustCompile(`(?m)^BIN=(\S+)$`).FindStringSubmatch(s)
	if m == nil {
		t.Fatal("no BIN= in the script")
	}
	bin := m[1]
	if !strings.Contains(s, "ExecStart="+bin+" agent\n") {
		t.Errorf("the unit does not start %s agent", bin)
	}
	// It downloads /agent/bin/<arch> ...
	if !strings.Contains(s, `"$PANEL_URL/agent/bin/$arch?token=$TOKEN"`) {
		t.Error("the script does not download /agent/bin/<arch>")
	}
	// ... and installs it over BIN.
	if !strings.Contains(s, `mv -f "$BIN.new" "$BIN"`) {
		t.Error(`the script does not move the download over "$BIN"`)
	}
	// Not only when the file is missing: nothing in the script tests for an
	// existing program, and main calls download_agent without a condition.
	for _, guard := range regexp.MustCompile(`(?m)^.*\[ +(!? *-[a-z]) +"?\$BIN"? *\].*$`).FindAllString(s, -1) {
		t.Errorf("the script tests for an existing agent program: %s", guard)
	}
	if !regexp.MustCompile(`(?m)^\tdownload_agent$`).MatchString(s) {
		t.Error("main does not call download_agent unconditionally (at the top level of main)")
	}
}
