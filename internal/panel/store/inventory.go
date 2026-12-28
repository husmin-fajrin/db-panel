package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/mysqlversion"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Inventory is the latest MySQL inventory of a server, as last reported by
// its agent.
type Inventory struct {
	ServerID      int64
	Connected     bool
	Version       string
	Series        string
	Databases     []proto.DatabaseInfo
	MissingGrants []string
	MasterReady   bool
	PreflightJSON string // opaque JSON, "" if none
	UpdatedAt     time.Time
	// Account is the MySQL account the agent works with, user@host as its
	// last connect or inventory answered (one bounded line); "" if none.
	Account string
	// VersionState is what the server's agent last said about Version:
	// one of the Version* constants below.
	VersionState string
	// VersionAlert: the version changed from a tested one to an untested
	// one and has not changed back (the version_untested alert).
	VersionAlert bool
}

// The values of Inventory.VersionState.
const (
	VersionNotRecorded = ""         // stored before the panel recorded it
	VersionTested      = "tested"   // the agent reports a tested version
	VersionUntested    = "untested" // the agent reports an untested one
	VersionUnknown     = "unknown"  // the agent does not report it
	VersionForked      = "fork"     // the agent reports a fork
)

// Untested reports whether the server's page and list carry a mark.
func (inv Inventory) Untested() bool { return inv.Notice() != NoticeNone }

// VersionAlert is one server whose version changed to an untested one.
type VersionAlert struct {
	Server, Version string
	Fork            bool
}

// VersionAlerts returns, per server whose version_untested alert is due,
// its name and version.
func (s *Store) VersionAlerts() (map[int64]VersionAlert, error) {
	rows, err := s.db.Query(`SELECT i.server_id, s.name, i.version, i.version_state FROM mysql_inventory i
		JOIN servers s ON s.id = i.server_id WHERE i.version_alert != 0 AND i.connected != 0`)
	if err != nil {
		return nil, fmt.Errorf("version alerts: %w", err)
	}
	defer rows.Close()
	out := map[int64]VersionAlert{}
	for rows.Next() {
		var id int64
		var a VersionAlert
		var state string
		if err := rows.Scan(&id, &a.Server, &a.Version, &state); err != nil {
			return nil, fmt.Errorf("version alerts: %w", err)
		}
		a.Fork = state == VersionForked
		out[id] = a
	}
	return out, rows.Err()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// SetInventory stores inv as the server's inventory, replacing any earlier
// one.
func (s *Store) SetInventory(inv Inventory) error {
	dbs, err := json.Marshal(inv.Databases)
	if err != nil {
		return fmt.Errorf("marshal databases: %w", err)
	}
	if inv.Databases == nil {
		dbs = []byte("[]")
	}
	grants, err := json.Marshal(inv.MissingGrants)
	if err != nil {
		return fmt.Errorf("marshal grants: %w", err)
	}
	if inv.MissingGrants == nil {
		grants = []byte("[]")
	}
	_, err = s.db.Exec(`INSERT INTO mysql_inventory
		(server_id, connected, version, series, databases_json, missing_grants_json, master_ready, preflight_json, updated_at,
			account, version_state, version_alert)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(server_id) DO UPDATE SET
			connected = excluded.connected,
			version = excluded.version,
			series = excluded.series,
			databases_json = excluded.databases_json,
			missing_grants_json = excluded.missing_grants_json,
			master_ready = excluded.master_ready,
			preflight_json = excluded.preflight_json,
			updated_at = excluded.updated_at,
			account = excluded.account,
			version_state = excluded.version_state,
			version_alert = excluded.version_alert`,
		inv.ServerID, boolInt(inv.Connected), inv.Version, inv.Series, string(dbs), string(grants),
		boolInt(inv.MasterReady), inv.PreflightJSON, formatTime(inv.UpdatedAt), inv.Account,
		inv.VersionState, boolInt(inv.VersionAlert))
	if err != nil {
		return fmt.Errorf("set inventory: %w", err)
	}
	return nil
}

// GetInventory returns the server's inventory, or ErrNotFound if none was
// stored yet.
func (s *Store) GetInventory(serverID int64) (Inventory, error) {
	var (
		inv                 Inventory
		connected, ready    int
		alert               int
		dbsJSON, grantsJSON string
		updated             string
	)
	err := s.db.QueryRow(`SELECT server_id, connected, version, series, databases_json, missing_grants_json,
		master_ready, preflight_json, updated_at, account,
		version_state, version_alert FROM mysql_inventory WHERE server_id = ?`, serverID).
		Scan(&inv.ServerID, &connected, &inv.Version, &inv.Series, &dbsJSON, &grantsJSON, &ready, &inv.PreflightJSON, &updated,
			&inv.Account, &inv.VersionState, &alert)
	if errors.Is(err, sql.ErrNoRows) {
		return Inventory{}, ErrNotFound
	}
	if err != nil {
		return Inventory{}, fmt.Errorf("get inventory: %w", err)
	}
	inv.Connected = connected != 0
	inv.MasterReady = ready != 0
	inv.VersionAlert = alert != 0
	if err := json.Unmarshal([]byte(dbsJSON), &inv.Databases); err != nil {
		return Inventory{}, fmt.Errorf("parse databases: %w", err)
	}
	if err := json.Unmarshal([]byte(grantsJSON), &inv.MissingGrants); err != nil {
		return Inventory{}, fmt.Errorf("parse grants: %w", err)
	}
	if inv.UpdatedAt, err = parseTime(updated); err != nil {
		return Inventory{}, err
	}
	return inv, nil
}

// What a page says about a connected server's version (Inventory.Notice).
const (
	NoticeNone        = ""
	NoticeUntested    = "untested"    // Oracle MySQL the panel is not tested with
	NoticeFork        = "fork"        // not Oracle's MySQL: refused by the preflight
	NoticeUnconfirmed = "unconfirmed" // the agent cannot say
)

// Notice is what is to be said about the server's version. Only the agent's
// answer calls a version tested; without one, the version string can only
// show that a series is untested.
func (inv Inventory) Notice() string {
	if !inv.Connected || !mysqlversion.NeedsNotice(inv.Version, false) {
		return NoticeNone
	}
	switch inv.VersionState {
	case VersionUntested:
		return NoticeUntested
	case VersionForked:
		return NoticeFork
	case VersionUnknown:
		if inv.Version != "" && !mysqlversion.IsTested(inv.Version) {
			return NoticeUntested
		}
		return NoticeUnconfirmed
	}
	return NoticeNone
}
