package panel

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/panel/web"
)

// Honest flows under the load rule (spec 5.2a, R223): the panel's own
// flows find their target locked already, so the agent sends no lock, adds
// no step and refuses nothing. Each flow's agent command sequence must
// equal the one recorded at the commit before the rule (golden below).

// agentCommands are the commands the agent called name received in logs
// since offset, with polling and monitoring left out and repeats of one
// command in a row collapsed.
func agentCommands(logs string, offset int, name string) []string {
	var out []string
	for _, line := range strings.Split(logs[offset:], "\n") {
		if !strings.Contains(line, "msg=command ") || !strings.Contains(line, "agent="+name+" ") && !strings.HasSuffix(line, "agent="+name) {
			continue
		}
		i := strings.Index(line, "cmd=")
		if i < 0 {
			continue
		}
		cmd := strings.Fields(line[i+4:])[0]
		switch {
		case cmd == "job.status", cmd == "job.logs", cmd == "job.cancel", strings.HasPrefix(cmd, "monitor."),
			strings.HasPrefix(cmd, "probe."), cmd == "mysql.status", cmd == "mysql.health", cmd == "mysql.waitSynced":
			continue
		}
		if len(out) > 0 && out[len(out)-1] == cmd {
			continue
		}
		out = append(out, cmd)
	}
	return out
}

// goldenCommands are the sequences recorded at 7cc4b58.
var goldenCommands = map[string][]string{
	"resync":         {"mysql.inventory", "probe", "mysql.preflight", "mysql.configure", "mysql.restart", "mysql.setReadOnly", "mysql.resetReplica", "mysql.tlsTrust", "mysql.cloneFrom", "mysql.setReadOnly", "mysql.tlsRequest", "mysql.tlsInstall", "mysql.tlsTrust", "mysql.configureReplication", "mysql.tlsTrust", "mysql.startReplica", "mysql.tlsTrust", "mysql.startReplica"},
	"create replica": {"probe", "mysql.preflight", "mysql.inventory", "probe", "mysql.preflight", "mysql.inventory", "mysql.preflight", "mysql.configure", "mysql.restart", "mysql.setReadOnly", "mysql.tlsTrust", "mysql.dropDatabases", "mysql.dumpFrom", "mysql.tlsRequest", "mysql.tlsInstall", "mysql.tlsTrust", "mysql.configureReplication", "mysql.tlsTrust", "mysql.startReplica", "mysql.tlsTrust", "mysql.startReplica"},
}

func (e *e2ePromoteTopology) wantGolden(t *testing.T, flow string, offset int, n *e2eNode) {
	t.Helper()
	logs := e.logs.String()
	got := agentCommands(logs, offset, n.name)
	t.Logf("GOLDEN %s: %q", flow, got)
	if want, ok := goldenCommands[flow]; ok && !slices.Equal(got, want) {
		t.Errorf("%s: agent commands\n%q\nwant (recorded before the rule)\n%q", flow, got, want)
	}
	for _, bad := range []string{"tidak bisa dipastikan baca-saja", "dikunci baca-saja penuh sebelum", "nilai baca-saja yang tersimpan di server ini dikunci"} {
		if strings.Contains(logs[offset:], bad) {
			t.Errorf("%s: the log holds %q (P430/P431) in an honest flow", flow, bad)
		}
	}
}

// TestE2EHonestFlowsNoNewRefusal: resync of a replica, and a create of a
// replica on a released server, each as the panel does them.
func TestE2EHonestFlowsNoNewRefusal(t *testing.T) {
	e := startE2EPromoteTopology(t)

	t.Run("resync", func(t *testing.T) {
		off := len(e.logs.String())
		resyncThroughUI(t, e.p, e.ui, e.ra.srv(), e.ra.name)
		e.wantGolden(t, "resync", off, e.ra)
	})

	t.Run("create replica on a released server", func(t *testing.T) {
		rb := e.rb
		if status, body := e.ui.post("/replicas/"+strconv.FormatInt(rb.srv(), 10)+"/detach", url.Values{"confirm_name": {rb.name},
			"mode": {"stop"}, "confirm_token": {e.ui.confirmToken(web.ActDetach, "replica", rb.srv())}}); status != http.StatusSeeOther {
			t.Fatalf("Lepas replika of %s = %d:\n%s", rb.name, status, pageText(body))
		}
		off := len(e.logs.String())
		e.createReplica(t, e.master, rb, false, false)
		e.wantGolden(t, "create replica", off, rb)
	})
}
