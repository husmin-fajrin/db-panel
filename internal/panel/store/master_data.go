package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Values of MasterData.Alarm.
const (
	MasterDataIdentity = "identity" // the master reported another server_uuid
	MasterDataBack     = "back"     // the same uuid with a lower number
)

// MasterData is what the panel last saw of a topology master's data.
type MasterData struct {
	TopologyID, ServerID int64
	ServerUUID           string
	// Txn is the highest transaction number of ServerUUID in the master's
	// gtid_executed; 0 when it has none.
	Txn        uint64
	RecordedAt time.Time // when Txn was recorded or last raised
	// After: a report taken before it is not judged; zero judges every one.
	After time.Time

	// Alarm is "" or MasterData*; AlarmUUID, AlarmTxn and AlarmAt are what
	// the report that set it said, and when it was taken.
	Alarm     string
	AlarmUUID string
	AlarmTxn  uint64
	AlarmAt   time.Time
}

// GetMasterData returns the record of the topology whose master is
// serverID, or ErrNotFound.
func (s *Store) GetMasterData(serverID int64) (MasterData, error) {
	var (
		d                            MasterData
		txn, alarmTxn                int64
		recorded, after, alarmAtText string
	)
	err := s.db.QueryRow(`SELECT d.topology_id, d.server_id, d.server_uuid, d.txn, d.recorded_at, d.reports_after,
		d.alarm, d.alarm_uuid, d.alarm_txn, d.alarm_at
		FROM master_data d JOIN topologies t ON t.id = d.topology_id AND t.master_server_id = d.server_id
		WHERE d.server_id = ?`, serverID).
		Scan(&d.TopologyID, &d.ServerID, &d.ServerUUID, &txn, &recorded, &after,
			&d.Alarm, &d.AlarmUUID, &alarmTxn, &alarmAtText)
	if errors.Is(err, sql.ErrNoRows) {
		return MasterData{}, ErrNotFound
	}
	if err != nil {
		return MasterData{}, fmt.Errorf("get master data: %w", err)
	}
	d.Txn, d.AlarmTxn = uint64(txn), uint64(alarmTxn)
	if d.RecordedAt, err = parseTime(recorded); err != nil {
		return MasterData{}, err
	}
	for _, p := range []struct {
		text string
		to   *time.Time
	}{{after, &d.After}, {alarmAtText, &d.AlarmAt}} {
		if p.text == "" {
			continue
		}
		if *p.to, err = parseTime(p.text); err != nil {
			return MasterData{}, err
		}
	}
	return d, nil
}

// BaselineMasterData stores d when its topology has no record, or one of a
// server that is not the master, and d.ServerID is the topology's master.
// A record of the master is never replaced.
func (s *Store) BaselineMasterData(d MasterData) error {
	_, err := s.db.Exec(`INSERT INTO master_data (topology_id, server_id, server_uuid, txn, recorded_at)
		SELECT id, master_server_id, ?, ?, ? FROM topologies WHERE id = ? AND master_server_id = ?
		ON CONFLICT(topology_id) DO UPDATE SET server_id = excluded.server_id, server_uuid = excluded.server_uuid,
			txn = excluded.txn, recorded_at = excluded.recorded_at, reports_after = '',
			alarm = '', alarm_uuid = '', alarm_txn = 0, alarm_at = ''
		WHERE master_data.server_id <> excluded.server_id`,
		d.ServerUUID, int64(d.Txn), formatTime(d.RecordedAt), d.TopologyID, d.ServerID)
	if err != nil {
		return fmt.Errorf("baseline master data: %w", err)
	}
	return nil
}

// RaiseMasterData raises the record's number to txn. A lower number, or a
// record with an alarm, is left as it is.
func (s *Store) RaiseMasterData(topologyID, serverID int64, txn uint64, at time.Time) error {
	_, err := s.db.Exec(`UPDATE master_data SET txn = ?, recorded_at = ?
		WHERE topology_id = ? AND server_id = ? AND alarm = '' AND txn < ?`,
		int64(txn), formatTime(at), topologyID, serverID, int64(txn))
	if err != nil {
		return fmt.Errorf("raise master data: %w", err)
	}
	return nil
}

// LatchMasterData sets the record's alarm with what the report said. An
// alarm already set stays as it is.
func (s *Store) LatchMasterData(topologyID, serverID int64, alarm, uuid string, txn uint64, at time.Time) error {
	_, err := s.db.Exec(`UPDATE master_data SET alarm = ?, alarm_uuid = ?, alarm_txn = ?, alarm_at = ?
		WHERE topology_id = ? AND server_id = ? AND alarm = ''`,
		alarm, uuid, int64(txn), formatTime(at), topologyID, serverID)
	if err != nil {
		return fmt.Errorf("latch master data: %w", err)
	}
	return nil
}

// RecordMasterData replaces the topology's record with d, clearing any
// alarm; nil d only removes it. It writes nothing when serverID is not the
// topology's master.
func (s *Store) RecordMasterData(topologyID, serverID int64, d *MasterData) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM topologies WHERE id = ? AND master_server_id = ?`,
		topologyID, serverID).Scan(&n); err != nil {
		return fmt.Errorf("record master data: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	if err := replaceMasterDataTx(tx, topologyID, serverID, d); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// replaceMasterDataTx removes the topology's record and, when d is given,
// stores it as serverID's.
func replaceMasterDataTx(tx *sql.Tx, topologyID, serverID int64, d *MasterData) error {
	if _, err := tx.Exec(`DELETE FROM master_data WHERE topology_id = ?`, topologyID); err != nil {
		return fmt.Errorf("remove master data: %w", err)
	}
	if d == nil {
		return nil
	}
	after := ""
	if !d.After.IsZero() {
		after = formatTime(d.After)
	}
	if _, err := tx.Exec(`INSERT INTO master_data (topology_id, server_id, server_uuid, txn, recorded_at, reports_after)
		VALUES (?, ?, ?, ?, ?, ?)`,
		topologyID, serverID, d.ServerUUID, int64(d.Txn), formatTime(d.RecordedAt), after); err != nil {
		return fmt.Errorf("store master data: %w", err)
	}
	return nil
}
