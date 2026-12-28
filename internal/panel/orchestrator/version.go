package orchestrator

import (
	"context"
	"encoding/json"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/mysqlversion"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// versionRetry holds back the next read of a version after a failed one.
const versionRetry = time.Minute

// versionAsk is the last version read of a server: what made the panel ask,
// and when it failed (zero: it did not).
type versionAsk struct {
	key    string
	failed time.Time
}

// UntestedVersionError: a connect needs the operator's consent to an
// untested MySQL version and did not have it; the panel stored nothing.
type UntestedVersionError struct {
	Version  string // the release the consent has to name
	AgentOld bool   // the agent is not at the panel's version
}

func (e *UntestedVersionError) Error() string { return monitor.TextVersionNotSaved }

// olderAgent reports whether the server's agent is not at the panel's
// version, and the MySQL version its probe found.
func (r *Runner) olderAgent(serverID int64) (old bool, probed string, err error) {
	srv, err := r.d.Store.GetServer(serverID)
	if err != nil {
		return false, "", err
	}
	old = r.d.Version != "" && srv.AgentVersion != "" && srv.AgentVersion != r.d.Version
	var probe proto.ProbeResult
	if srv.ProbeJSON != "" && json.Unmarshal([]byte(srv.ProbeJSON), &probe) == nil {
		probed = monitor.BoundedVersion(probe.MySQL.Version)
	}
	return old, probed, nil
}

// recordVersion puts the version an agent answered into inv, which still
// holds the earlier answer. Whether it is tested is only what the agent
// says. The alert is raised when a connected server's release changes from
// tested to untested, and cleared when it is tested again.
func recordVersion(inv *store.Inventory, st proto.MySQLStatus) {
	v := monitor.BoundedVersion(st.Version)
	state := store.VersionUnknown
	switch {
	case st.Tested():
		state = store.VersionTested
	case st.VersionTested != nil:
		state = store.VersionUntested
	}
	switch {
	case state == store.VersionTested:
		inv.VersionAlert = false
	case state == store.VersionUntested && !mysqlversion.NeedsNotice(v, false):
		inv.VersionAlert = false // one the panel cannot use: refused elsewhere
	case state == store.VersionUntested && inv.Connected && inv.VersionState == store.VersionTested &&
		v != "" && !mysqlversion.SameRelease(inv.Version, v):
		inv.VersionAlert = true
	}
	inv.Version, inv.Series, inv.VersionState = v, st.Series, state
}

// noteVersion asks the agent about MySQL's version when a health report of
// a connected server names another one than the stored answer, or the
// stored answer says nothing about it being tested. It asks once per
// version and agent version; a failed call is tried again later.
func (r *Runner) noteVersion(serverID int64, h proto.HealthSnapshot) {
	if h.Version == "" {
		return
	}
	inv, err := r.d.Store.GetInventory(serverID)
	if err != nil || !inv.Connected {
		return
	}
	v := monitor.BoundedVersion(h.Version)
	decided := inv.VersionState == store.VersionTested || inv.VersionState == store.VersionUntested
	if v == inv.Version && decided {
		return
	}
	key := v + "|" + h.AgentVersion
	r.versionMu.Lock()
	defer r.versionMu.Unlock()
	if last, ok := r.versionAsked[serverID]; ok && last.key == key &&
		(last.failed.IsZero() || r.now().Sub(last.failed) < versionRetry) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	if r.versionAsked == nil {
		r.versionAsked = map[int64]versionAsk{}
	}
	r.versionAsked[serverID] = versionAsk{key: key}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		if err := r.readVersion(r.base, serverID); err != nil {
			r.log.Warn("read MySQL version", "server_id", serverID, "err", logErr(err))
			r.versionMu.Lock()
			defer r.versionMu.Unlock()
			r.versionAsked[serverID] = versionAsk{key: key, failed: r.now()}
		}
	}()
}

// readVersion stores what the agent says about MySQL's version. The
// database list and its time stay: they were not read.
func (r *Runner) readVersion(ctx context.Context, serverID int64) error {
	var st proto.MySQLStatus
	if err := r.directCallInto(ctx, serverID, "mysql.status", nil, &st); err != nil {
		return err
	}
	if st.Version == "" {
		return nil
	}
	r.invMu.Lock()
	defer r.invMu.Unlock()
	inv, err := r.d.Store.GetInventory(serverID)
	if err != nil {
		return err
	}
	if !inv.Connected {
		return nil
	}
	recordVersion(&inv, st)
	if err := r.d.Store.SetInventory(inv); err != nil {
		return err
	}
	r.d.Publish("mysql_inventory", map[string]any{"id": serverID})
	return nil
}
