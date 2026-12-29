package store

import (
	"errors"
	"testing"
	"time"
)

const (
	uuidOld = "aaaaaaaa-0000-0000-0000-000000000001"
	uuidNew = "bbbbbbbb-0000-0000-0000-000000000002"
)

func mustMasterData(t *testing.T, s *Store, serverID int64) MasterData {
	t.Helper()
	d, err := s.GetMasterData(serverID)
	if err != nil {
		t.Fatalf("GetMasterData: %v", err)
	}
	return d
}

// TestMasterDataBaselineRaiseLatch: the baseline never replaces a record,
// the record only rises, and a latched alarm freezes it until it is
// recorded again.
func TestMasterDataBaselineRaiseLatch(t *testing.T) {
	s := openTemp(t)
	topo, m, _ := mustTopology(t, s)
	if _, err := s.GetMasterData(m.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetMasterData(no record) = %v, want ErrNotFound", err)
	}
	t0 := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	base := MasterData{TopologyID: topo.ID, ServerID: m.ID, ServerUUID: uuidOld, Txn: 5, RecordedAt: t0}
	if err := s.BaselineMasterData(base); err != nil {
		t.Fatal(err)
	}
	other := base
	other.ServerUUID, other.Txn = uuidNew, 1
	if err := s.BaselineMasterData(other); err != nil {
		t.Fatal(err)
	}
	if d := mustMasterData(t, s, m.ID); d.ServerUUID != uuidOld || d.Txn != 5 || d.Alarm != "" || !d.RecordedAt.Equal(t0) {
		t.Fatalf("record = %+v, want the first baseline", d)
	}
	if err := s.RaiseMasterData(topo.ID, m.ID, 4, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.RaiseMasterData(topo.ID, m.ID, 9, t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if d := mustMasterData(t, s, m.ID); d.Txn != 9 || !d.RecordedAt.Equal(t0.Add(2*time.Minute)) {
		t.Fatalf("record = %+v, want 9 raised at +2m", d)
	}
	if err := s.LatchMasterData(topo.ID, m.ID, MasterDataBack, uuidOld, 3, t0.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	// A second latch and a raise change nothing.
	if err := s.LatchMasterData(topo.ID, m.ID, MasterDataIdentity, uuidNew, 1, t0.Add(4*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.RaiseMasterData(topo.ID, m.ID, 20, t0.Add(4*time.Minute)); err != nil {
		t.Fatal(err)
	}
	d := mustMasterData(t, s, m.ID)
	if d.Alarm != MasterDataBack || d.AlarmTxn != 3 || !d.AlarmAt.Equal(t0.Add(3*time.Minute)) || d.Txn != 9 {
		t.Fatalf("latched record = %+v", d)
	}
	again := MasterData{TopologyID: topo.ID, ServerID: m.ID, ServerUUID: uuidNew, Txn: 2,
		RecordedAt: t0.Add(time.Hour), After: t0.Add(time.Hour + time.Minute)}
	if err := s.RecordMasterData(topo.ID, m.ID, &again); err != nil {
		t.Fatal(err)
	}
	if d := mustMasterData(t, s, m.ID); d.Alarm != "" || d.ServerUUID != uuidNew || d.Txn != 2 || !d.After.Equal(again.After) {
		t.Fatalf("recorded again = %+v", d)
	}
	// Nothing readable to record: the old record goes.
	if err := s.RecordMasterData(topo.ID, m.ID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetMasterData(m.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after RecordMasterData(nil) = %v", err)
	}
}

// TestSwapMasterReplacesMasterData: the swap that changes the master drops
// the old master's record in the same transaction, and a repeated swap
// leaves the new master's record alone.
func TestSwapMasterReplacesMasterData(t *testing.T) {
	s := openTemp(t)
	topo, oldM, newM := mustTopology(t, s)
	at := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	if err := s.BaselineMasterData(MasterData{TopologyID: topo.ID, ServerID: oldM.ID, ServerUUID: uuidOld, Txn: 5,
		RecordedAt: at}); err != nil {
		t.Fatal(err)
	}
	// A failed swap keeps it.
	if err := s.SwapMaster(topo.ID, oldM.ID, 9999, "10.0.0.2", 3306, "job:j1", at); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	mustMasterData(t, s, oldM.ID)
	next := MasterData{ServerUUID: uuidNew, Txn: 0, RecordedAt: at, After: at.Add(time.Minute)}
	if err := s.SwapMaster(topo.ID, oldM.ID, newM.ID, "10.0.0.2", 3306, "job:j1", at, &next); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetMasterData(oldM.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old master's record = %v", err)
	}
	if d := mustMasterData(t, s, newM.ID); d.ServerUUID != uuidNew || d.TopologyID != topo.ID || d.ServerID != newM.ID {
		t.Fatalf("new record = %+v", d)
	}
	// The job's step run again, after the record moved on.
	if err := s.RaiseMasterData(topo.ID, newM.ID, 7, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.SwapMaster(topo.ID, oldM.ID, newM.ID, "10.0.0.2", 3306, "job:j1", at, &next); err != nil {
		t.Fatal(err)
	}
	if d := mustMasterData(t, s, newM.ID); d.Txn != 7 {
		t.Fatalf("record after a repeated swap = %+v, want 7", d)
	}
}
