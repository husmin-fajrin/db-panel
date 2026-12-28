package web

import (
	"fmt"

	"github.com/husmin-fajrin/db-panel/internal/mysqlversion"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
)

// versionWarning is the notice about one server's untested MySQL version.
type versionWarning struct {
	Text string // P740
	// AgentOld is P742 when the agent could not say whether the version is
	// tested; "" otherwise.
	AgentOld string
}

// connectNotice is the warning of the Hubungkan MySQL form with its tick.
type connectNotice struct {
	versionWarning
	Accept  string // P741
	Version string // what the tick consents to
}

func newVersionWarning(server, version string, agentOld bool) versionWarning {
	w := versionWarning{Text: monitor.VersionWarning(server, version)}
	if agentOld {
		w.AgentOld = fmt.Sprintf(monitor.TextVersionAgentOld, server)
	}
	return w
}

// versionWarning is the notice a confirmation page shows about srv; nil
// when its version needs none.
func (a *app) versionWarning(srv store.Server) (*versionWarning, error) {
	inv, err := a.inventory(srv.ID)
	if err != nil || !inv.Untested() {
		return nil, err
	}
	w := newVersionWarning(srv.Name, inv.Version, inv.VersionState == store.VersionUnknown)
	return &w, nil
}

// connectNotice is what the connect form of srv asks the operator to tick:
// after a refused post what the agent answered, else what is stored, else
// (an agent of another version, which cannot say) what the probe found.
func (a *app) connectNotice(srv store.Server, p *serverDetailPage, form connectForm) *connectNotice {
	var version string
	var agentOld bool
	probed := ""
	if p.Probe != nil && p.Probe.MySQL.Installed {
		probed = monitor.BoundedVersion(p.Probe.MySQL.Version)
	}
	switch {
	case form.Ask:
		version, agentOld = form.AskVersion, form.AskAgentOld
	case p.Inventory.Untested():
		version, agentOld = p.Inventory.Version, p.Inventory.VersionState == store.VersionUnknown
	case srv.AgentVersion != "" && a.Version != "" && srv.AgentVersion != a.Version && probed != "" &&
		mysqlversion.NeedsNotice(probed, false):
		version, agentOld = probed, true
	default:
		return nil
	}
	return &connectNotice{versionWarning: newVersionWarning(srv.Name, version, agentOld),
		Accept: fmt.Sprintf(monitor.TextVersionAccept, monitor.ShownVersion(version)), Version: version}
}
