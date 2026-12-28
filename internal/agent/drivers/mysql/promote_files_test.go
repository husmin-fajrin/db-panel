package mysql_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestReplicasSeenPrune: RecordReplicasSeen keeps one line per host with
// its newest time, drops entries older than a year, and ReplicaSeen
// matches a host exactly.
func TestReplicasSeenPrune(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lib", "replicas-seen")
	now := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	if ok, err := mysql.ReplicaSeen(path, "10.0.0.2"); ok || err != nil {
		t.Fatalf("ReplicaSeen without a file = %v, %v; want false, nil", ok, err)
	}
	old := now.AddDate(-1, 0, -1)
	if err := mysql.RecordReplicasSeen(path, []string{"10.0.0.2", "10.0.0.9"}, old); err != nil {
		t.Fatal(err)
	}
	if err := mysql.RecordReplicasSeen(path, []string{"10.0.0.3", "fd00::2"}, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	// An older reading never moves a host's time back.
	if err := mysql.RecordReplicasSeen(path, []string{"10.0.0.3"}, now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := mysql.RecordReplicasSeen(path, []string{"10.0.0.2", "10.0.0.2"}, now); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "10.0.0.2 2026-11-06T10:00:00Z\n10.0.0.3 2026-11-06T09:00:00Z\nfd00::2 2026-11-06T09:00:00Z\n"
	if string(b) != want {
		t.Errorf("replicas-seen =\n%s\nwant\n%s", b, want)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("replicas-seen: %v, %v; want mode 0644", fi, err)
	}
	for host, want := range map[string]bool{"10.0.0.2": true, "fd00::2": true, "10.0.0.9": false, "10.0.0.": false, "10.0.0.22": false, "": false} {
		if ok, err := mysql.ReplicaSeen(path, host); ok != want || err != nil {
			t.Errorf("ReplicaSeen(%q) = %v, %v; want %v", host, ok, err, want)
		}
	}
	// A file others can write is not trusted.
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := mysql.ReplicaSeen(path, "10.0.0.2"); err == nil {
		t.Error("ReplicaSeen trusted a world-writable file")
	}
	if err := mysql.RecordReplicasSeen(path, []string{"10.0.0.4"}, now); err == nil {
		t.Error("RecordReplicasSeen merged a world-writable file")
	}
}

// TestPromoteLockAndRecordFiles: the promote lock and the promotion record
// round-trip through their JSON files (0644, the pins' atomic writer and
// safe reader); a missing file is not an error, a broken one is.
func TestPromoteLockAndRecordFiles(t *testing.T) {
	dir := pinDir(t, "master", "")
	p := mustPins(t, dir)
	if _, ok, err := p.ReadLock(); ok || err != nil {
		t.Fatalf("ReadLock without a file = %v, %v", ok, err)
	}
	deadline := time.Date(2026, 11, 6, 11, 0, 0, 0, time.UTC)
	if err := p.WriteLock(mysql.PromoteLock{Candidate: "srv-2", Deadline: deadline}); err != nil {
		t.Fatal(err)
	}
	l, ok, err := p.ReadLock()
	if err != nil || !ok || l.Candidate != "srv-2" || !l.Deadline.Equal(deadline) {
		t.Errorf("ReadLock = %+v, %v, %v", l, ok, err)
	}
	if got := pinFile(t, dir, mysql.LockFile); got != `{"candidate":"srv-2","deadline":"2026-11-06T11:00:00Z"}` {
		t.Errorf("lock file = %s", got)
	}
	if fi, err := os.Stat(filepath.Join(dir, mysql.LockFile)); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("lock file: %v, %v; want mode 0644", fi, err)
	}
	if err := p.ClearLock(); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := p.ReadLock(); ok || err != nil {
		t.Errorf("ReadLock after ClearLock = %v, %v", ok, err)
	}
	for _, bad := range []string{"{", `{"candidate":"","deadline":"2026-11-06T11:00:00Z"}`, `{"candidate":"x","deadline":"besok"}`} {
		if err := os.WriteFile(filepath.Join(dir, mysql.LockFile), []byte(bad), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := p.ReadLock(); err == nil {
			t.Errorf("ReadLock accepted %q", bad)
		}
	}

	if _, ok, err := p.ReadPromoted(); ok || err != nil {
		t.Fatalf("ReadPromoted without a file = %v, %v", ok, err)
	}
	at := time.Date(2026, 11, 6, 10, 30, 0, 0, time.UTC)
	gtid := strings.Repeat("3e11fa47-71ca-11e1-9e33-c80aa9429562:1-5,", 20) + "3e11fa47-71ca-11e1-9e33-c80aa9429563:1"
	pr := mysql.Promoted{At: at, Mode: "planned", OldSource: "10.0.0.1:3306", GTIDExecuted: gtid}
	if err := p.WritePromoted(pr); err != nil {
		t.Fatal(err)
	}
	got, ok, err := p.ReadPromoted()
	if err != nil || !ok || !got.At.Equal(at) || got.Mode != "planned" || got.OldSource != "10.0.0.1:3306" || got.GTIDExecuted != gtid {
		t.Errorf("ReadPromoted = %+v, %v, %v", got, ok, err)
	}
	if !strings.Contains(pinFile(t, dir, mysql.PromotedFile), `"old_source":"10.0.0.1:3306"`) {
		t.Errorf("promoted file = %s", pinFile(t, dir, mysql.PromotedFile))
	}
	if fi, err := os.Stat(filepath.Join(dir, mysql.PromotedFile)); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("promoted file: %v, %v; want mode 0644", fi, err)
	}
}

// TestPromotedRecordHoldsLargeGTIDSet: the promotion record, written after
// the new master is open, takes a gtid_executed far over the 64 KiB of the
// other records.
func TestPromotedRecordHoldsLargeGTIDSet(t *testing.T) {
	dir := t.TempDir()
	p := mustPins(t, dir)
	gtid := strings.Repeat("3e11fa47-71ca-11e1-9e33-c80aa9429562:1-5,", 30000) // about 1.2 MB
	if err := p.WritePromoted(mysql.Promoted{At: time.Now(), Mode: "planned", OldSource: "10.0.0.1:3306", GTIDExecuted: gtid}); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := p.ReadPromoted(); err != nil || !ok || got.GTIDExecuted != gtid {
		t.Errorf("ReadPromoted = %d bytes of set, %v, %v; want %d", len(got.GTIDExecuted), ok, err, len(gtid))
	}
}

// TestBinlogDumpHostsWithoutPort: the host of a processlist row loses its
// port, IPv6 included; a socket's "localhost" stays.
func TestBinlogDumpHostsWithoutPort(t *testing.T) {
	for in, want := range map[string]string{
		"127.0.0.1:51234":  "127.0.0.1",
		"fd00::2:41234":    "fd00::2",
		"replika.lan:3306": "replika.lan",
		"localhost":        "localhost",
	} {
		if got := mysql.HostWithoutPort(in); got != want {
			t.Errorf("HostWithoutPort(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestDriverRecordsReplicasSeen: the driver records the host of each
// replica reading its binary log (monitor.ReplicaRecorder) in SeenPath.
func TestDriverRecordsReplicasSeen(t *testing.T) {
	master, _ := sourceWithReplica(t)
	path := filepath.Join(t.TempDir(), "replicas-seen")
	d := &mysql.Driver{Host: master.Host(), SeenPath: path}
	now := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	if err := d.RecordReplicas(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	// The replica connects from 127.0.0.1, which MySQL shows resolved
	// ("localhost") unless skip_name_resolve is on: the processlist's
	// host, without the port, is what is recorded.
	var host string
	if err := rootDB(t, master).QueryRow(`SELECT HOST FROM information_schema.PROCESSLIST
		WHERE COMMAND LIKE 'Binlog Dump%'`).Scan(&host); err != nil {
		t.Fatal(err)
	}
	host = mysql.HostWithoutPort(host)
	b, _ := os.ReadFile(path)
	if want := host + " 2026-11-06T10:00:00Z\n"; string(b) != want {
		t.Errorf("replicas-seen = %q, want %q", b, want)
	}
	if ok, err := mysql.ReplicaSeen(path, host); !ok || err != nil {
		t.Errorf("ReplicaSeen(%q) = %v, %v", host, ok, err)
	}
	// The same replicas a check later: nothing is rewritten; a day later
	// the times are refreshed.
	if err := d.RecordReplicas(context.Background(), now.Add(15*time.Second)); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); string(b) != host+" 2026-11-06T10:00:00Z\n" {
		t.Errorf("replicas-seen rewritten for the same hosts: %q", b)
	}
	if err := d.RecordReplicas(context.Background(), now.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); string(b) != host+" 2026-11-07T10:00:00Z\n" {
		t.Errorf("replicas-seen after a day = %q, want refreshed", b)
	}
	// Without MySQL there is nothing to record and nothing fails.
	if err := (&mysql.Driver{SeenPath: path}).RecordReplicas(context.Background(), now); err != nil {
		t.Errorf("RecordReplicas without MySQL = %v", err)
	}
	// A server nobody replicates from writes nothing.
	lone := testmysql.Start(t, testmysql.Options{})
	lonePath := filepath.Join(t.TempDir(), "replicas-seen")
	if err := (&mysql.Driver{Host: lone.Host(), SeenPath: lonePath}).RecordReplicas(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(lonePath); !os.IsNotExist(err) {
		t.Errorf("replicas-seen written without replicas: %v", err)
	}
}

// TestSeenPortsFileFormatAndPrune: the port file has one "<port> <RFC3339>"
// line per port, sorted, an entry older than a year is dropped, a line that
// is not a port is skipped, and the file is 0644.
func TestSeenPortsFileFormatAndPrune(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lib", "replica-ports-seen")
	now := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	if m, err := mysql.ReadSeenPorts(path); err != nil || len(m) != 0 {
		t.Fatalf("ReadSeenPorts without a file = %v, %v; want empty, nil", m, err)
	}
	if err := mysql.RecordReplicaPortsSeen(path, []int{3307}, now.AddDate(-1, 0, -1)); err != nil {
		t.Fatal(err)
	}
	if err := mysql.RecordReplicaPortsSeen(path, []int{3310, 3308}, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	// An older reading never moves a port's time back; out-of-range ports
	// are ignored.
	if err := mysql.RecordReplicaPortsSeen(path, []int{3308, 0, 65536, -1}, now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := "3308 2026-11-06T09:00:00Z\n3310 2026-11-06T09:00:00Z\n"; string(b) != want {
		t.Errorf("replica-ports-seen =\n%s\nwant\n%s", b, want)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("replica-ports-seen: %v, %v; want mode 0644", fi, err)
	}
	// A broken line is skipped; the next write drops it.
	junk := "abc x\n0 2026-11-06T09:00:00Z\n70000 2026-11-06T09:00:00Z\n3309 not-a-time\n3308 2026-11-06T09:00:00Z\n"
	if err := os.WriteFile(path, []byte(junk), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := mysql.ReadSeenPorts(path)
	if err != nil || len(m) != 1 || !m[3308].Equal(now.Add(-time.Hour)) {
		t.Fatalf("ReadSeenPorts = %v, %v; want only 3308", m, err)
	}
	if err := mysql.RecordReplicaPortsSeen(path, []int{3311}, now); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); string(b) != "3308 2026-11-06T09:00:00Z\n3311 2026-11-06T10:00:00Z\n" {
		t.Errorf("replica-ports-seen after a write = %q", b)
	}
	// A file others can write is not trusted.
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := mysql.ReadSeenPorts(path); err == nil {
		t.Error("ReadSeenPorts trusted a world-writable file")
	}
}

// TestOldSeenFileReadUnchanged: a replicas-seen file in the old format is
// read as before and merged in place; with the same replicas connected the
// host file and the (new) port file are not rewritten again, however often
// the guard loop records.
func TestOldSeenFileReadUnchanged(t *testing.T) {
	master, replica := sourceWithReplica(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "replicas-seen")
	now := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	old := "10.9.9.9 2026-10-01T08:00:00Z\n"
	if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	if ok, err := mysql.ReplicaSeen(path, "10.9.9.9"); !ok || err != nil {
		t.Fatalf("ReplicaSeen on an old-format file = %v, %v", ok, err)
	}
	d := &mysql.Driver{Host: master.Host(), SeenPath: path}
	if err := d.RecordReplicas(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	var host string
	if err := rootDB(t, master).QueryRow(`SELECT HOST FROM information_schema.PROCESSLIST
		WHERE COMMAND LIKE 'Binlog Dump%'`).Scan(&host); err != nil {
		t.Fatal(err)
	}
	host = mysql.HostWithoutPort(host)
	if b, _ := os.ReadFile(path); string(b) != old+host+" 2026-11-06T10:00:00Z\n" && string(b) != host+" 2026-11-06T10:00:00Z\n10.9.9.9 2026-10-01T08:00:00Z\n" {
		t.Errorf("replicas-seen after merging = %q", b)
	}
	portsPath := filepath.Join(dir, "replica-ports-seen")
	ports, err := mysql.ReadSeenPorts(portsPath)
	if err != nil || ports[replica.Port].IsZero() {
		t.Fatalf("ports = %v, %v; want the replica's port %d", ports, err, replica.Port)
	}
	// Mark both files with an old mtime; a round with the same set must
	// leave them alone.
	mark := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, p := range []string{path, portsPath} {
		if err := os.Chtimes(p, mark, mark); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 3; i++ {
		if err := d.RecordReplicas(context.Background(), now.Add(time.Duration(i*5)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{path, portsPath} {
		if fi, err := os.Stat(p); err != nil || !fi.ModTime().Equal(mark) {
			t.Errorf("%s rewritten for the same replicas: %v, %v", filepath.Base(p), fi, err)
		}
	}
}

// TestRecordReplicasStoresPortsFromShowReplicas: the port of a connected
// replica (SHOW REPLICAS) is recorded beside its host; an account that can
// list processes but not SHOW REPLICAS still gets the host recorded.
func TestRecordReplicasStoresPortsFromShowReplicas(t *testing.T) {
	master, replica := sourceWithReplica(t)
	dir := t.TempDir()
	d := &mysql.Driver{Host: master.Host(), SeenPath: filepath.Join(dir, "replicas-seen"), SeenPortsPath: filepath.Join(dir, "ports")}
	now := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	if err := d.RecordReplicas(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(d.SeenPortsPath); string(b) != strconv.Itoa(replica.Port)+" 2026-11-06T10:00:00Z\n" {
		t.Errorf("replica-ports-seen = %q, want port %d", b, replica.Port)
	}
	ports, err := mysql.ReplicaPorts(context.Background(), rootDB(t, master))
	if err != nil || len(ports) != 1 || ports[0] != replica.Port {
		t.Errorf("ReplicaPorts = %v, %v; want [%d]", ports, err, replica.Port)
	}

	// PROCESS alone: SHOW REPLICAS is refused, the hosts are recorded all
	// the same and nothing fails.
	execAll(t, rootDB(t, master), "CREATE USER 'adm'@'localhost' IDENTIFIED BY 'Adm-pw-1'", "GRANT PROCESS ON *.* TO 'adm'@'localhost'")
	weak := &mysql.Driver{Host: master.HostWith(&memCreds{p: proto.ConnectParams{User: "adm", Password: "Adm-pw-1"}}),
		SeenPath: filepath.Join(dir, "weak-seen"), SeenPortsPath: filepath.Join(dir, "weak-ports")}
	if err := weak.RecordReplicas(context.Background(), now); err != nil {
		t.Fatalf("RecordReplicas without the right to SHOW REPLICAS = %v", err)
	}
	if b, _ := os.ReadFile(weak.SeenPath); len(b) == 0 {
		t.Error("hosts not recorded when SHOW REPLICAS fails")
	}
	if _, err := os.Stat(weak.SeenPortsPath); !os.IsNotExist(err) {
		t.Errorf("port file written without ports: %v", err)
	}
}

// TestRecordReplicasCommandTakesNoData: mysql.recordReplicas runs the
// observation now and accepts no parameter; a host sent by the panel is
// refused and never reaches the file.
func TestRecordReplicasCommandTakesNoData(t *testing.T) {
	master, replica := sourceWithReplica(t)
	r := newPinRig(t, master.Host(), pinDir(t, "master", ""))
	for _, bad := range []string{`{"hosts":["10.0.0.9"]}`, `{"ports":[3306]}`, `["10.0.0.9"]`, `"x"`, `1`} {
		resp := r.reg.Dispatch(context.Background(), proto.Request{ID: "1", Cmd: "mysql.recordReplicas", Params: []byte(bad)})
		if resp.OK || resp.Error == nil || resp.Error.Code != proto.CodeBadParams {
			t.Errorf("mysql.recordReplicas %s = %+v, want a parameter error", bad, resp)
		}
	}
	if _, err := os.Stat(r.d.SeenPath); !os.IsNotExist(err) {
		t.Fatalf("a refused command wrote the host file: %v", err)
	}
	for _, ok := range []string{``, `null`, `{}`, ` { } `} {
		resp := r.reg.Dispatch(context.Background(), proto.Request{ID: "1", Cmd: "mysql.recordReplicas", Params: []byte(ok)})
		res := decode[proto.RecordReplicasResult](t, resp)
		if res.Hosts != 1 || res.Ports != 1 {
			t.Errorf("mysql.recordReplicas %q = %+v, want 1 host and 1 port", ok, res)
		}
	}
	if b, _ := os.ReadFile(r.d.SeenPath); strings.Contains(string(b), "10.0.0.9") || len(b) == 0 {
		t.Errorf("replicas-seen = %q; want the replica's host only", b)
	}
	if ports, err := mysql.ReadSeenPorts(filepath.Join(filepath.Dir(r.d.SeenPath), "replica-ports-seen")); err != nil || ports[replica.Port].IsZero() {
		t.Errorf("ports = %v, %v; want %d", ports, err, replica.Port)
	}
	// Without MySQL the command answers an empty result.
	lone := newPinRig(t, nil, pinDir(t, "master", ""))
	if res := decode[proto.RecordReplicasResult](t, lone.dispatch("mysql.recordReplicas", nil)); res.Hosts != 0 || res.Ports != 0 {
		t.Errorf("mysql.recordReplicas without MySQL = %+v", res)
	}
}

// TestLockReadableFile: the lock keeps the replicas readable when it was
// set under "readable"; a lock without them (an older agent's) reads as
// an empty list, and ForgetLockHost removes one host's entries, at every
// port, leaving the rest of the lock as it was.
func TestLockReadableFile(t *testing.T) {
	dir := pinDir(t, "master", "")
	p := mustPins(t, dir)
	deadline := time.Date(2026, 11, 6, 11, 0, 0, 0, time.UTC)
	if n, err := p.ForgetLockHost("10.0.0.3"); n != 0 || err != nil {
		t.Errorf("ForgetLockHost without a lock = %d, %v", n, err)
	}
	if err := p.WriteLock(mysql.PromoteLock{Candidate: "10.0.0.2:3306", Addr: "10.0.0.2", Deadline: deadline}); err != nil {
		t.Fatal(err)
	}
	if got := pinFile(t, dir, mysql.LockFile); strings.Contains(got, "readable") {
		t.Errorf("lock without readable replicas = %s", got)
	}
	if l, ok, err := p.ReadLock(); !ok || err != nil || len(l.Readable) != 0 {
		t.Errorf("ReadLock = %+v, %v, %v; want no readable replicas", l, ok, err)
	}
	list := []string{"10.0.0.3:3306", "10.0.0.3:3307", "DB-4.example:3306", "[::1]:3306"}
	if err := p.WriteLock(mysql.PromoteLock{Candidate: "10.0.0.2:3306", Addr: "10.0.0.2", Deadline: deadline, Readable: list}); err != nil {
		t.Fatal(err)
	}
	if got := pinFile(t, dir, mysql.LockFile); !strings.Contains(got, `"readable":["10.0.0.3:3306","10.0.0.3:3307","DB-4.example:3306","[::1]:3306"]`) {
		t.Errorf("lock file = %s", got)
	}
	l, ok, err := p.ReadLock()
	if !ok || err != nil || strings.Join(l.Readable, ",") != strings.Join(list, ",") {
		t.Fatalf("ReadLock = %+v, %v, %v", l, ok, err)
	}
	for _, c := range []struct {
		host string
		n    int
		left string
	}{
		{"10.0.0.3", 2, "DB-4.example:3306,[::1]:3306"},
		{"10.0.0.9", 0, "DB-4.example:3306,[::1]:3306"},
		{"db-4.EXAMPLE", 1, "[::1]:3306"},
		{"::1", 1, ""},
	} {
		if n, err := p.ForgetLockHost(c.host); n != c.n || err != nil {
			t.Errorf("ForgetLockHost(%q) = %d, %v; want %d", c.host, n, err, c.n)
		}
		l, ok, err := p.ReadLock()
		if !ok || err != nil || strings.Join(l.Readable, ",") != c.left || l.Candidate != "10.0.0.2:3306" || l.Addr != "10.0.0.2" || !l.Deadline.Equal(deadline) {
			t.Errorf("after ForgetLockHost(%q): %+v, %v, %v; want readable %q, the rest unchanged", c.host, l, ok, err, c.left)
		}
	}
}

// TestLockFileRoundTripKeepsReadableAt (R-202): the address each listed
// replica answered at when the lock was set is kept under "readable_at",
// as key and addr pairs sorted by key, and read back as it was. A lock
// without it writes no field, byte for byte an older agent's file. An
// older agent reading a file with the field (a downgrade) keeps the
// candidate, deadline and list, and reads the replicas by name. A pair
// whose address is not an IP address makes the file invalid: the master
// stays locked.
func TestLockFileRoundTripKeepsReadableAt(t *testing.T) {
	dir := pinDir(t, "master", "")
	p := mustPins(t, dir)
	deadline := time.Date(2026, 11, 6, 11, 0, 0, 0, time.UTC)
	list := []string{"10.0.0.3:3306", "db-4.example:3306", "[::1]:3307"}
	at := map[string]string{"db-4.example:3306": "10.0.0.4", "10.0.0.3:3306": "10.0.0.3", "[::1]:3307": "::1"}
	if err := p.WriteLock(mysql.PromoteLock{Candidate: "10.0.0.2:3306", Addr: "10.0.0.2", Deadline: deadline, Readable: list, ReadableAt: at}); err != nil {
		t.Fatal(err)
	}
	file := pinFile(t, dir, mysql.LockFile)
	if want := `"readable_at":[{"key":"10.0.0.3:3306","addr":"10.0.0.3"},{"key":"[::1]:3307","addr":"::1"},{"key":"db-4.example:3306","addr":"10.0.0.4"}]`; !strings.Contains(file, want) {
		t.Errorf("lock file = %s, want it to hold %s", file, want)
	}
	l, ok, err := p.ReadLock()
	if !ok || err != nil || strings.Join(l.Readable, ",") != strings.Join(list, ",") || !maps.Equal(l.ReadableAt, at) ||
		l.Candidate != "10.0.0.2:3306" || l.Addr != "10.0.0.2" || !l.Deadline.Equal(deadline) {
		t.Fatalf("ReadLock = %+v, %v, %v; want readable %v at %v", l, ok, err, list, at)
	}

	// An older agent's reading of the same file: unknown fields are
	// skipped, the rest is the lock it knows.
	var old struct {
		Candidate string   `json:"candidate"`
		Addr      string   `json:"addr,omitempty"`
		Deadline  string   `json:"deadline"`
		Readable  []string `json:"readable,omitempty"`
	}
	if err := json.Unmarshal([]byte(file), &old); err != nil || old.Candidate != "10.0.0.2:3306" || old.Deadline != "2026-11-06T11:00:00Z" ||
		strings.Join(old.Readable, ",") != strings.Join(list, ",") {
		t.Errorf("older agent's reading = %+v, %v", old, err)
	}

	// Without addresses: no field, and none read back.
	if err := p.WriteLock(mysql.PromoteLock{Candidate: "10.0.0.2:3306", Addr: "10.0.0.2", Deadline: deadline, Readable: list}); err != nil {
		t.Fatal(err)
	}
	if got, want := pinFile(t, dir, mysql.LockFile),
		`{"candidate":"10.0.0.2:3306","addr":"10.0.0.2","deadline":"2026-11-06T11:00:00Z","readable":["10.0.0.3:3306","db-4.example:3306","[::1]:3307"]}`; got != want {
		t.Errorf("lock file without addresses = %s, want %s", got, want)
	}
	if l, ok, err := p.ReadLock(); !ok || err != nil || l.ReadableAt != nil {
		t.Errorf("ReadLock without addresses = %+v, %v, %v; want no ReadableAt", l, ok, err)
	}

	for _, bad := range []string{
		`{"candidate":"10.0.0.2:3306","deadline":"2026-11-06T11:00:00Z","readable":["db-4.example:3306"],"readable_at":[{"key":"db-4.example:3306","addr":"db-5.example"}]}`,
		`{"candidate":"10.0.0.2:3306","deadline":"2026-11-06T11:00:00Z","readable":["db-4.example:3306"],"readable_at":[{"key":"","addr":"10.0.0.4"}]}`,
		`{"candidate":"10.0.0.2:3306","deadline":"2026-11-06T11:00:00Z","readable":["db-4.example:3306"],"readable_at":[{"key":"db-4.example:3306","addr":""}]}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, mysql.LockFile), []byte(bad), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := p.ReadLock(); err == nil || !strings.Contains(err.Error(), "master tetap dikunci") {
			t.Errorf("ReadLock(%s) = %v; want the invalid lock file error", bad, err)
		}
	}
}

// TestForgetReplicaRemovesAddressPair (R-202): ForgetLockHost removes the
// recorded address of every entry it removes, in the same write, and
// keeps the others' pairs.
func TestForgetReplicaRemovesAddressPair(t *testing.T) {
	dir := pinDir(t, "master", "")
	p := mustPins(t, dir)
	deadline := time.Date(2026, 11, 6, 11, 0, 0, 0, time.UTC)
	writes := 0
	t.Cleanup(mysql.SetAfterForgetRead(func() { writes++ }))
	if err := p.WriteLock(mysql.PromoteLock{Candidate: "10.0.0.2:3306", Addr: "10.0.0.2", Deadline: deadline,
		Readable:   []string{"10.0.0.3:3306", "db-4.example:3306", "db-4.example:3307"},
		ReadableAt: map[string]string{"10.0.0.3:3306": "10.0.0.3", "db-4.example:3306": "10.0.0.4", "db-4.example:3307": "10.0.0.4"}}); err != nil {
		t.Fatal(err)
	}
	if n, err := p.ForgetLockHost("DB-4.example"); n != 2 || err != nil {
		t.Fatalf("ForgetLockHost = %d, %v; want 2", n, err)
	}
	l, ok, err := p.ReadLock()
	if !ok || err != nil || strings.Join(l.Readable, ",") != "10.0.0.3:3306" || !maps.Equal(l.ReadableAt, map[string]string{"10.0.0.3:3306": "10.0.0.3"}) {
		t.Errorf("after ForgetLockHost: %+v, %v, %v; want 10.0.0.3:3306 at 10.0.0.3 only", l, ok, err)
	}
	if strings.Contains(pinFile(t, dir, mysql.LockFile), "db-4") {
		t.Errorf("lock file still names db-4: %s", pinFile(t, dir, mysql.LockFile))
	}
	if n, err := p.ForgetLockHost("10.0.0.3"); n != 1 || err != nil {
		t.Fatalf("ForgetLockHost(10.0.0.3) = %d, %v; want 1", n, err)
	}
	if got := pinFile(t, dir, mysql.LockFile); strings.Contains(got, "readable") {
		t.Errorf("lock file with no entry left = %s", got)
	}
	if writes != 2 {
		t.Errorf("%d read-then-write rounds, want 2 (one per host)", writes)
	}
}

// TestForgetReplica: ForgetReplica removes one host (any case) from the
// replicas-seen file and keeps the others with their times; a host that is
// not there, or no file, changes nothing.
func TestForgetReplica(t *testing.T) {
	path := filepath.Join(t.TempDir(), "replicas-seen")
	if ok, err := mysql.ForgetReplica(path, "10.0.0.3"); ok || err != nil {
		t.Errorf("ForgetReplica without a file = %v, %v", ok, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("ForgetReplica without a file created it: %v", err)
	}
	t1 := time.Date(2026, 10, 1, 8, 0, 0, 0, time.UTC)
	if err := mysql.RecordReplicasSeen(path, []string{"10.0.0.3", "db-4.example", "10.0.0.5"}, t1); err != nil {
		t.Fatal(err)
	}
	if ok, err := mysql.ForgetReplica(path, "10.0.0.3"); !ok || err != nil {
		t.Errorf("ForgetReplica(10.0.0.3) = %v, %v; want true", ok, err)
	}
	if ok, err := mysql.ForgetReplica(path, "DB-4.example"); !ok || err != nil {
		t.Errorf("ForgetReplica(DB-4.example) = %v, %v; want true", ok, err)
	}
	if ok, err := mysql.ForgetReplica(path, "10.0.0.3"); ok || err != nil {
		t.Errorf("ForgetReplica again = %v, %v; want false", ok, err)
	}
	if got, want := pinFile(t, filepath.Dir(path), "replicas-seen"), "10.0.0.5 2026-10-01T08:00:00Z"; got != want {
		t.Errorf("replicas-seen = %q, want %q", got, want)
	}
}

// TestObserveReplicasRecordsSeenWhenProcesslistFails (ruling 10): the
// candidate's matched address given to observeReplicas is recorded even
// when the processlist cannot be read; the error is still returned.
func TestObserveReplicasRecordsSeenWhenProcesslistFails(t *testing.T) {
	db, err := sql.Open("mysql", "root@unix(/nonexistent/mysql.sock)/")
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	seen := filepath.Join(t.TempDir(), "replicas-seen")
	d := &mysql.Driver{SeenPath: seen}
	hosts, _, err := mysql.ObserveReplicas(d, context.Background(), db, time.Now(), "10.0.0.8")
	if err == nil {
		t.Error("ObserveReplicas on a closed connection: no error")
	}
	if len(hosts) != 1 || hosts[0] != "10.0.0.8" {
		t.Errorf("hosts = %v, want [10.0.0.8]", hosts)
	}
	if ok, err := mysql.ReplicaSeen(seen, "10.0.0.8"); !ok || err != nil {
		t.Errorf("ReplicaSeen(10.0.0.8) = %v, %v; want true", ok, err)
	}
}

// TestForgetLockHostKeepsLockReplacedMeanwhile: a new lock written (by
// another process: another Pins over the same directory) while
// ForgetLockHost is between its read and its write survives unchanged:
// the new candidate, deadline and list are never overwritten with the old
// lock's.
func TestForgetLockHostKeepsLockReplacedMeanwhile(t *testing.T) {
	dir := pinDir(t, "master", "")
	cli, agent := mustPins(t, dir), mustPins(t, dir)
	old := mysql.PromoteLock{Candidate: "10.0.0.2:3306", Addr: "10.0.0.2", Deadline: time.Date(2026, 11, 6, 11, 0, 0, 0, time.UTC),
		Readable: []string{"10.0.0.3:3306", "10.0.0.4:3306"}}
	if err := agent.WriteLock(old); err != nil {
		t.Fatal(err)
	}
	repl := mysql.PromoteLock{Candidate: "10.0.0.5:3306", Addr: "10.0.0.5", Deadline: time.Date(2026, 11, 6, 13, 0, 0, 0, time.UTC),
		Readable: []string{"10.0.0.3:3306", "10.0.0.6:3306"}}
	done := make(chan error, 1)
	t.Cleanup(mysql.SetAfterForgetRead(func() {
		go func() { done <- agent.WriteLock(repl) }()
		time.Sleep(300 * time.Millisecond)
	}))
	if _, err := cli.ForgetLockHost("10.0.0.3"); err != nil {
		t.Fatalf("ForgetLockHost: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("WriteLock of the new lock: %v", err)
	}
	l, ok, err := agent.ReadLock()
	if !ok || err != nil || l.Candidate != repl.Candidate || l.Addr != repl.Addr || !l.Deadline.Equal(repl.Deadline) ||
		strings.Join(l.Readable, ",") != strings.Join(repl.Readable, ",") {
		t.Errorf("lock = %+v, %v, %v; want the new lock unchanged %+v", l, ok, err, repl)
	}
}

// TestPromoteLockFlockExcludesAcrossOpens: while one holder (another open
// of LockFlockFile, as another process has) holds the flock, WriteLock,
// ClearLock and ForgetLockHost of another Pins wait and change nothing;
// past the wait they fail and leave the lock file as it was. The flock
// file is 0600 and stays.
func TestPromoteLockFlockExcludesAcrossOpens(t *testing.T) {
	dir := pinDir(t, "master", "")
	holder, other := mustPins(t, dir), mustPins(t, dir)
	l0 := mysql.PromoteLock{Candidate: "10.0.0.2:3306", Deadline: time.Date(2026, 11, 6, 11, 0, 0, 0, time.UTC), Readable: []string{"10.0.0.3:3306"}}
	if err := other.WriteLock(l0); err != nil {
		t.Fatal(err)
	}
	before := pinFile(t, dir, mysql.LockFile)
	release, err := mysql.HoldLockFlock(holder)
	if err != nil {
		t.Fatal(err)
	}
	flock := filepath.Join(dir, mysql.LockFlockFile)
	if fi, err := os.Lstat(flock); err != nil || fi.Mode().Perm() != 0o600 || !fi.Mode().IsRegular() {
		t.Errorf("flock file: %v, %v; want a regular file, mode 0600", fi, err)
	}

	// Past the wait: each write fails and the file is as it was.
	restore := mysql.SetLockFlockWait(200 * time.Millisecond)
	if err := other.WriteLock(mysql.PromoteLock{Candidate: "10.0.0.9:3306", Deadline: l0.Deadline}); err == nil {
		t.Error("WriteLock succeeded while another holder had the flock")
	}
	if err := other.ClearLock(); err == nil {
		t.Error("ClearLock succeeded while another holder had the flock")
	}
	if _, err := other.ForgetLockHost("10.0.0.3"); err == nil {
		t.Error("ForgetLockHost succeeded while another holder had the flock")
	}
	if got := pinFile(t, dir, mysql.LockFile); got != before {
		t.Errorf("lock file after refused writes = %s, want %s", got, before)
	}
	restore()

	// Within the wait: the write waits for the holder, then happens.
	done := make(chan error, 1)
	go func() { done <- other.ClearLock() }()
	time.Sleep(300 * time.Millisecond)
	if got := pinFile(t, dir, mysql.LockFile); got != before {
		t.Errorf("lock file while ClearLock waits = %q", got)
	}
	release()
	if err := <-done; err != nil {
		t.Fatalf("ClearLock once the flock is free: %v", err)
	}
	if got := pinFile(t, dir, mysql.LockFile); got != "" {
		t.Errorf("lock file after ClearLock = %q", got)
	}
	if _, err := os.Lstat(flock); err != nil {
		t.Errorf("flock file removed: %v", err)
	}
}

const (
	nonceA = "0123456789abcdef"
	nonceB = "fedcba9876543210"
)

func writeRaw(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestPromotingWithoutNonceReads: an older agent's record has no nonce and
// reads with Nonce == ""; a nonce round-trips; a nonce that is not 16 hex
// is an unreadable record.
func TestPromotingWithoutNonceReads(t *testing.T) {
	dir := pinDir(t, "replica", "10.0.0.1:3306")
	p := mustPins(t, dir)
	writeRaw(t, dir, mysql.PromotingFile, `{"mode":"planned","old_source":"10.0.0.1:3306","at":"2026-12-10T10:00:00Z"}`)
	m, ok, err := p.ReadPromoting()
	if err != nil || !ok || m.Nonce != "" || m.OldSource != "10.0.0.1:3306" {
		t.Fatalf("ReadPromoting old record = %+v, %v, %v", m, ok, err)
	}
	at := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	if err := p.WritePromoting(mysql.Promoting{Mode: "planned", OldSource: "10.0.0.1:3306", At: at, Nonce: nonceA}); err != nil {
		t.Fatal(err)
	}
	if got := pinFile(t, dir, mysql.PromotingFile); !strings.Contains(got, `"nonce":"`+nonceA+`"`) {
		t.Errorf("record = %s; want the nonce", got)
	}
	m, ok, err = p.ReadPromoting()
	if err != nil || !ok || m.Nonce != nonceA {
		t.Errorf("ReadPromoting = %+v, %v, %v", m, ok, err)
	}
	writeRaw(t, dir, mysql.PromotingFile, `{"mode":"planned","old_source":"10.0.0.1:3306","at":"2026-12-10T10:00:00Z","nonce":"zz"}`)
	if _, _, err := p.ReadPromoting(); err == nil {
		t.Error("ReadPromoting accepted a nonce that is not 16 hex")
	}
}

// TestNonceUsedFromRecordAndList: a nonce is used when the record on file
// carries it or the list holds it.
func TestNonceUsedFromRecordAndList(t *testing.T) {
	dir := pinDir(t, "replica", "10.0.0.1:3306")
	p := mustPins(t, dir)
	if used, err := p.NonceUsed(nonceA); err != nil || used {
		t.Fatalf("NonceUsed on a fresh agent = %v, %v", used, err)
	}
	if err := p.WritePromoting(mysql.Promoting{Mode: "planned", OldSource: "10.0.0.1:3306", At: time.Now(), Nonce: nonceA}); err != nil {
		t.Fatal(err)
	}
	if used, err := p.NonceUsed(nonceA); err != nil || !used {
		t.Errorf("NonceUsed(record's nonce) = %v, %v", used, err)
	}
	if used, err := p.NonceUsed(nonceB); err != nil || used {
		t.Errorf("NonceUsed(other) = %v, %v", used, err)
	}
	writeRaw(t, dir, mysql.UsedNoncesFile, nonceB+"\n")
	if used, err := p.NonceUsed(nonceB); err != nil || !used {
		t.Errorf("NonceUsed(listed nonce) = %v, %v", used, err)
	}
}

// TestUsedNoncesMissingIsEmpty: no list file is an empty list.
func TestUsedNoncesMissingIsEmpty(t *testing.T) {
	p := mustPins(t, pinDir(t, "replica", "10.0.0.1:3306"))
	if used, err := p.NonceUsed(nonceA); err != nil || used {
		t.Errorf("NonceUsed without a list = %v, %v", used, err)
	}
}

// TestUsedNoncesCorruptIsError: a list that exists but is not a plain list
// of nonces, or a path that cannot be read, is an error, never empty.
func TestUsedNoncesCorruptIsError(t *testing.T) {
	for name, content := range map[string]string{
		"junk line":      nonceB + "\nbukan-nomor\n",
		"short nonce":    "abc\n",
		"upper case":     strings.ToUpper(nonceB) + "\n",
		"two on a line":  nonceA + " " + nonceB + "\n",
		"binary garbage": "\x00\xff\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := pinDir(t, "replica", "10.0.0.1:3306")
			p := mustPins(t, dir)
			writeRaw(t, dir, mysql.UsedNoncesFile, content)
			if used, err := p.NonceUsed(nonceA); err == nil || used {
				t.Errorf("NonceUsed = %v, %v; want an error", used, err)
			}
			// The nonce listed before the bad line must not be taken as the answer either.
			if _, err := p.NonceUsed(nonceB); err == nil {
				t.Error("NonceUsed(nonce before the bad line) gave no error")
			}
		})
	}
	t.Run("directory", func(t *testing.T) {
		dir := pinDir(t, "replica", "10.0.0.1:3306")
		p := mustPins(t, dir)
		if err := os.Mkdir(filepath.Join(dir, mysql.UsedNoncesFile), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := p.NonceUsed(nonceA); err == nil {
			t.Error("NonceUsed accepted a directory")
		}
	})
	t.Run("record unreadable", func(t *testing.T) {
		dir := pinDir(t, "replica", "10.0.0.1:3306")
		p := mustPins(t, dir)
		writeRaw(t, dir, mysql.PromotingFile, "{")
		if used, err := p.NonceUsed(nonceA); err == nil || used {
			t.Errorf("NonceUsed with a corrupt record = %v, %v; want an error", used, err)
		}
	})
}

// TestLiveRecordCases: the live record of an old master.
func TestLiveRecordCases(t *testing.T) {
	const old = "10.0.0.1:3306"
	t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	rec := mysql.Promoting{Mode: "planned", OldSource: old, At: t0, Nonce: nonceA}
	cases := []struct {
		name     string
		role     string
		record   *mysql.Promoting
		rawRec   string
		promoted *mysql.Promoted
		rawProm  string
		ask      string
		want     bool
		wantErr  bool
	}{
		{name: "no record", role: "replica", ask: old},
		{name: "record", role: "replica", record: &rec, ask: old, want: true},
		{name: "case insensitive", role: "replica", record: &mysql.Promoting{Mode: "planned", OldSource: "DB-1.example:3306", At: t0}, ask: "db-1.EXAMPLE:3306", want: true},
		{name: "other old source", role: "replica", record: &rec, ask: "10.0.0.2:3306"},
		{name: "role master", role: "master", record: &rec, ask: old},
		{name: "promoted same source newer", role: "replica", record: &rec, promoted: &mysql.Promoted{At: t0.Add(time.Minute), OldSource: old}, ask: old},
		{name: "promoted same source equal", role: "replica", record: &rec, promoted: &mysql.Promoted{At: t0, OldSource: old}, ask: old},
		{name: "promoted older", role: "replica", record: &rec, promoted: &mysql.Promoted{At: t0.Add(-time.Minute), OldSource: old}, ask: old, want: true},
		{name: "promoted other source", role: "replica", record: &rec, promoted: &mysql.Promoted{At: t0.Add(time.Hour), OldSource: "10.0.0.2:3306"}, ask: old, want: true},
		{name: "record unreadable", role: "replica", rawRec: "{", ask: old, wantErr: true},
		{name: "promoted unreadable", role: "replica", record: &rec, rawProm: "{", ask: old, wantErr: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := pinDir(t, c.role, old)
			p := mustPins(t, dir)
			if c.record != nil {
				if err := p.WritePromoting(*c.record); err != nil {
					t.Fatal(err)
				}
			}
			if c.rawRec != "" {
				writeRaw(t, dir, mysql.PromotingFile, c.rawRec)
			}
			if c.promoted != nil {
				if err := p.WritePromoted(*c.promoted); err != nil {
					t.Fatal(err)
				}
			}
			if c.rawProm != "" {
				writeRaw(t, dir, mysql.PromotedFile, c.rawProm)
			}
			m, ok, err := p.LiveRecord(c.ask)
			if (err != nil) != c.wantErr || ok != c.want {
				t.Fatalf("LiveRecord = %+v, %v, %v; want ok=%v err=%v", m, ok, err, c.want, c.wantErr)
			}
			if ok && m.OldSource == "" {
				t.Errorf("LiveRecord true without the record: %+v", m)
			}
		})
	}
}

// noncesList is n distinct nonces, one per line.
func noncesList(n int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "%016x\n", i)
	}
	return b.String()
}

// TestUsedNoncesAtCap: the list is at the soft cap when one more entry would
// pass 1 MiB; a list that cannot be read is an error, never "not at cap".
func TestUsedNoncesAtCap(t *testing.T) {
	const entry = 17
	soft := mysql.MaxUsedNoncesSize
	dir := pinDir(t, "replica", "10.0.0.1:3306")
	p := mustPins(t, dir)
	if at, err := p.UsedNoncesAtCap(); err != nil || at {
		t.Fatalf("no list: UsedNoncesAtCap = %v, %v", at, err)
	}
	below := soft/entry - 1
	writeRaw(t, dir, mysql.UsedNoncesFile, noncesList(below))
	if at, err := p.UsedNoncesAtCap(); err != nil || at {
		t.Errorf("%d entries (one more still fits): UsedNoncesAtCap = %v, %v", below, at, err)
	}
	writeRaw(t, dir, mysql.UsedNoncesFile, noncesList(below+1))
	if at, err := p.UsedNoncesAtCap(); err != nil || !at {
		t.Errorf("%d entries (one more passes the cap): UsedNoncesAtCap = %v, %v", below+1, at, err)
	}
	// Past the soft cap but under the hard cap still answers.
	writeRaw(t, dir, mysql.UsedNoncesFile, noncesList(3<<20/entry))
	if at, err := p.UsedNoncesAtCap(); err != nil || !at {
		t.Errorf("3 MiB list: UsedNoncesAtCap = %v, %v", at, err)
	}
	for name, content := range map[string]string{
		"garbage":   "bukan-nomor\n",
		"over hard": noncesList(mysql.MaxUsedNoncesHard/entry + 2),
	} {
		writeRaw(t, dir, mysql.UsedNoncesFile, content)
		if at, err := p.UsedNoncesAtCap(); err == nil || at {
			t.Errorf("%s: UsedNoncesAtCap = %v, %v; want an error", name, at, err)
		}
	}
}

// TestUsedNoncesReadUpToHardCap: a 3 MiB list reads (and answers for its
// nonces); a list over 8 MiB is an error, never "not used".
func TestUsedNoncesReadUpToHardCap(t *testing.T) {
	const entry = 17
	dir := pinDir(t, "replica", "10.0.0.1:3306")
	p := mustPins(t, dir)
	n := 3 << 20 / entry
	writeRaw(t, dir, mysql.UsedNoncesFile, noncesList(n))
	if used, err := p.NonceUsed(fmt.Sprintf("%016x", n)); err != nil || !used {
		t.Errorf("last nonce of a 3 MiB list: NonceUsed = %v, %v", used, err)
	}
	if used, err := p.NonceUsed(fmt.Sprintf("%016x", n+1)); err != nil || used {
		t.Errorf("unlisted nonce with a 3 MiB list: NonceUsed = %v, %v", used, err)
	}
	over := mysql.MaxUsedNoncesHard/entry + 2
	writeRaw(t, dir, mysql.UsedNoncesFile, noncesList(over))
	if used, err := p.NonceUsed(fmt.Sprintf("%016x", over+1)); err == nil || used {
		t.Errorf("list over 8 MiB: NonceUsed = %v, %v; want an error", used, err)
	}
	if used, err := p.NonceUsed(fmt.Sprintf("%016x", 1)); err == nil || used {
		t.Errorf("list over 8 MiB, listed nonce: NonceUsed = %v, %v; want an error", used, err)
	}
}

// TestUsedNoncesNeverPruned: adding past the soft cap (cleanup) keeps every
// earlier entry; the soft-cap add (rekey) refuses and writes nothing.
func TestUsedNoncesNeverPruned(t *testing.T) {
	const entry = 17
	dir := pinDir(t, "replica", "10.0.0.1:3306")
	p := mustPins(t, dir)
	n := mysql.MaxUsedNoncesSize / entry
	list := noncesList(n)
	writeRaw(t, dir, mysql.UsedNoncesFile, list)
	fresh := fmt.Sprintf("%016x", n+1000)
	if err := mysql.AddUsedNonce(p, fresh); err == nil {
		t.Fatal("soft-cap add past 1 MiB succeeded")
	}
	if got := pinFile(t, dir, mysql.UsedNoncesFile); got+"\n" != list {
		t.Error("a refused add changed the list")
	}
	if err := p.WritePromoting(mysql.Promoting{Mode: "planned", OldSource: "10.0.0.1:3306", At: time.Now(), Nonce: fresh}); err != nil {
		t.Fatal(err)
	}
	if err := p.ClearHoldAndPromoting(); err != nil {
		t.Fatal(err)
	}
	got := strings.Fields(pinFile(t, dir, mysql.UsedNoncesFile))
	if len(got) != n+1 {
		t.Fatalf("list has %d entries after cleanup; want %d (nothing pruned)", len(got), n+1)
	}
	if got[0] != fmt.Sprintf("%016x", 1) || got[n-1] != fmt.Sprintf("%016x", n) || got[n] != fresh {
		t.Errorf("entries moved or lost: first %s, last old %s, new %s", got[0], got[n-1], got[n])
	}
}

// A host with a direction mark or another format character is not recorded:
// it would be shown to root as another host than it is.
func TestReplicasSeenRefusesFormatCharacters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "replicas-seen")
	now := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	if err := mysql.RecordReplicasSeen(path, []string{"10.0.0.2", "db\u202e1.example", "db\u200b1.example"}, now); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "10.0.0.2 2026-11-06T10:00:00Z\n" {
		t.Errorf("replicas-seen = %q, %v; want the plain host only", b, err)
	}
}
