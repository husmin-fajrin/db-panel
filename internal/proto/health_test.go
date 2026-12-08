package proto_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestSnapshotStaysComparable: HealthSnapshot holds no slice or map
// directly, so == compiles (the agent's monitor compares a snapshot with
// the zero value), and two snapshots differing only in ClockUnixMS are
// not equal.
func TestSnapshotStaysComparable(t *testing.T) {
	var a, b proto.HealthSnapshot
	_ = a == b // compiles only while the struct stays comparable
	if a != b {
		t.Fatal("two zero snapshots are not equal")
	}
	b.ClockUnixMS = 1
	if a == b {
		t.Fatal("snapshots differing in ClockUnixMS compare equal")
	}
}

// TestHealthSnapshotStillComparable: with RestartReadOnly (K29) the
// snapshot still compares with ==; two snapshots of the same values are
// equal, and the field tells two otherwise equal ones apart.
func TestHealthSnapshotStillComparable(t *testing.T) {
	a := proto.HealthSnapshot{MySQLOK: true, RolePin: "master", RestartReadOnly: true}
	b := proto.HealthSnapshot{MySQLOK: true, RolePin: "master", RestartReadOnly: true}
	if a != b {
		t.Fatal("two snapshots of the same values are not equal")
	}
	b.RestartReadOnly = false
	if a == b {
		t.Fatal("snapshots differing in RestartReadOnly compare equal")
	}
}

// TestBackupGenOmittedWhenEmpty (spec 5.12): the folder generation is an
// optional field both ways: left out of the JSON when empty, so a 0.2.0
// panel or agent on the other side reads what it reads today, and kept
// when set. BackupState stays comparable with ==.
func TestBackupGenOmittedWhenEmpty(t *testing.T) {
	for _, c := range []struct {
		v    any
		key  string
		want bool
	}{
		{proto.MonitorConfigureParams{CheckEverySec: 15}, `"backup_gen"`, false},
		{proto.MonitorConfigureParams{CheckEverySec: 15, BackupGen: "3"}, `"backup_gen":"3"`, true},
		{proto.BackupState{Status: proto.BackupOK}, `"gen"`, false},
		{proto.BackupState{Status: proto.BackupOK, Gen: "3"}, `"gen":"3"`, true},
	} {
		b, err := json.Marshal(c.v)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(b), c.key); got != c.want {
			t.Errorf("%s: contains %s = %v, want %v", b, c.key, got, c.want)
		}
	}
	a, b := proto.BackupState{Status: proto.BackupOK, Gen: "1"}, proto.BackupState{Status: proto.BackupOK, Gen: "1"}
	if a != b {
		t.Fatal("two backup states of the same values are not equal")
	}
	b.Gen = "2"
	if a == b {
		t.Fatal("backup states differing in Gen compare equal")
	}
}

// TestSnapshotStillComparable (D3): with HeldSince the snapshot still
// compares with ==, the field tells two otherwise equal ones apart, and
// it is left out of the JSON when 0 (in MySQLStatus too), so an older
// panel or agent reads what it reads today.
func TestSnapshotStillComparable(t *testing.T) {
	a := proto.HealthSnapshot{MySQLOK: true, RolePin: "replica", HeldSince: 1796000000}
	b := a
	if a != b {
		t.Fatal("two snapshots of the same values are not equal")
	}
	b.HeldSince = 0
	if a == b {
		t.Fatal("snapshots differing in HeldSince compare equal")
	}
	for _, v := range []any{b, proto.MySQLStatus{}} {
		j, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(j), "held_since") {
			t.Errorf("held_since sent when 0: %s", j)
		}
	}
	j, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(j), `"held_since":1796000000`) {
		t.Errorf("held_since missing: %s", j)
	}
}
