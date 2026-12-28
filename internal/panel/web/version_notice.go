package web

import (
	"fmt"

	"github.com/husmin-fajrin/db-panel/internal/mysqlversion"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
)

// versionWarning is the notice about one server's MySQL version.
type versionWarning struct{ Text string }

// connectNotice is the notice of the Hubungkan MySQL form. Accept is the
// statement to tick (P741), "" when there is nothing to decide.
type connectNotice struct {
	versionWarning
	Accept  string
	Version string // what the tick consents to
}

// versionWarning is the notice a confirmation page shows about srv; nil
// when its version needs none.
func (a *app) versionWarning(srv store.Server) (*versionWarning, error) {
	inv, err := a.inventory(srv.ID)
	if err != nil || inv.Notice() == store.NoticeNone {
		return nil, err
	}
	return &versionWarning{Text: monitor.VersionWarning(srv.Name, inv.Version, inv.Notice())}, nil
}

// connectNotice is what the connect form of srv says before a post: after a
// refused post what the agent answered, else what is stored, else a series
// the probe shows is untested, so that the tick is there before the
// password is typed. The probe's string never says a version is tested.
func (a *app) connectNotice(srv store.Server, p *serverDetailPage, form connectForm) *connectNotice {
	version, notice := "", p.Inventory.Notice()
	probed := ""
	if p.Probe != nil && p.Probe.MySQL.Installed {
		probed = monitor.BoundedVersion(p.Probe.MySQL.Version)
	}
	switch {
	case form.Ask:
		version, notice = form.AskVersion, store.NoticeUntested
	case notice != store.NoticeNone:
		version = p.Inventory.Version
	case p.Inventory.VersionState != store.VersionTested && probed != "" && !mysqlversion.IsTested(probed) &&
		mysqlversion.NeedsNotice(probed, false):
		version, notice = probed, store.NoticeUntested
	default:
		return nil
	}
	n := &connectNotice{versionWarning: versionWarning{Text: monitor.VersionWarning(srv.Name, version, notice)},
		Version: version}
	if notice == store.NoticeUntested {
		n.Accept = fmt.Sprintf(monitor.TextVersionAccept, monitor.ShownVersion(version))
	}
	return n
}
