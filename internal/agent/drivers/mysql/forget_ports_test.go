package mysql_test

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// probeRig writes a replicas-seen file of hosts and a replica-ports file of
// ports, and makes the probe answer by dial.
func probeRig(t *testing.T, hosts []string, ports []int, dial func(addr string) error) (seen, path string) {
	t.Helper()
	dir := t.TempDir()
	seen, path = filepath.Join(dir, "replicas-seen"), filepath.Join(dir, "replica-ports-seen")
	now := time.Now()
	if err := mysql.RecordReplicasSeen(seen, hosts, now); err != nil {
		t.Fatal(err)
	}
	if err := mysql.RecordReplicaPortsSeen(path, ports, now); err != nil {
		t.Fatal(err)
	}
	old := *mysql.ProbeDial
	*mysql.ProbeDial = func(_ context.Context, addr string) error { return dial(addr) }
	t.Cleanup(func() { *mysql.ProbeDial = old })
	return seen, path
}

func refusedDial(addr string) error {
	return &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
}

// TestForgetUnusedNeedsEveryHostRefused (R-119): a port goes only when every
// host refused it. A timeout, an unreachable host or a host that answers
// keeps it, with the reason.
func TestForgetUnusedNeedsEveryHostRefused(t *testing.T) {
	seen, path := probeRig(t, []string{"10.0.0.1", "10.0.0.2"}, []int{3306, 3307, 3308, 3309}, func(addr string) error {
		switch addr {
		case "10.0.0.2:3307":
			return nil
		case "10.0.0.2:3308":
			return &net.OpError{Op: "dial", Net: "tcp", Err: context.DeadlineExceeded}
		case "10.0.0.2:3309":
			return &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.EHOSTUNREACH)}
		}
		return refusedDial(addr)
	})
	f, err := mysql.ForgetUnusedReplicaPorts(context.Background(), seen, path)
	if err != nil || len(f.Checks) != 4 || f.Left != 3 || f.Full {
		t.Fatalf("ForgetUnusedReplicaPorts = %+v, %v", f, err)
	}
	for i, want := range []struct {
		dropped bool
		why     string
	}{
		{true, "pada semua 2 host"},
		{false, "ada yang menjawab di 10.0.0.2:3307"},
		{false, "tidak bisa dipastikan apakah ada yang mendengarkan di 10.0.0.2:3308"},
		{false, "tidak bisa dipastikan apakah ada yang mendengarkan di 10.0.0.2:3309"},
	} {
		if c := f.Checks[i]; c.Dropped != want.dropped || !strings.Contains(c.Why, want.why) {
			t.Errorf("port %d: %+v; want dropped %v, %q", c.Port, c, want.dropped, want.why)
		}
	}
	left, err := mysql.ReadSeenPorts(path)
	if err != nil || len(left) != 3 {
		t.Errorf("ports left = %v, %v", left, err)
	}
}

// TestForgetUnusedBounded (R-119): at most MaxLockReads connections; a port
// past them stays.
func TestForgetUnusedBounded(t *testing.T) {
	var hosts []string
	for i := range 10 {
		hosts = append(hosts, "10.0.1."+strconv.Itoa(i+1))
	}
	calls := make(chan string, 1000)
	seen, path := probeRig(t, hosts, []int{3301, 3302, 3303, 3304, 3305, 3306, 3307, 3308}, func(addr string) error {
		calls <- addr
		return refusedDial(addr)
	})
	f, err := mysql.ForgetUnusedReplicaPorts(context.Background(), seen, path)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) > mysql.MaxLockReads {
		t.Errorf("%d connections, want at most %d", len(calls), mysql.MaxLockReads)
	}
	if f.Left != 2 || f.Checks[5].Dropped != true || f.Checks[6].Dropped || !strings.Contains(f.Checks[6].Why, "terlalu banyak") {
		t.Errorf("ForgetUnusedReplicaPorts = %+v; want 6 dropped, 2 kept", f)
	}
}

// TestForgetUnusedKeepsPortRecordedMeanwhile (R-119): a port the agent
// records while it is probed stays.
func TestForgetUnusedKeepsPortRecordedMeanwhile(t *testing.T) {
	var path string
	seen, path := probeRig(t, []string{"10.0.0.1"}, []int{3306}, func(addr string) error {
		if err := mysql.RecordReplicaPortsSeen(path, []int{3306}, time.Now().Add(time.Hour)); err != nil {
			return err
		}
		return refusedDial(addr)
	})
	f, err := mysql.ForgetUnusedReplicaPorts(context.Background(), seen, path)
	if err != nil || f.Left != 1 || f.Checks[0].Dropped {
		t.Fatalf("ForgetUnusedReplicaPorts = %+v, %v", f, err)
	}
}

// TestRecordSeenRewritesForgottenPorts: the agent writes a connected
// replica's port again after root removed it, not only a day later.
func TestRecordSeenRewritesForgottenPorts(t *testing.T) {
	dir := t.TempDir()
	d := &mysql.Driver{SeenPath: filepath.Join(dir, "replicas-seen"), SeenPortsPath: filepath.Join(dir, "ports")}
	now := time.Now()
	record := func() {
		t.Helper()
		if err := d.RecordSeen([]string{"10.0.0.1"}, []int{3306}, now); err != nil && !errors.Is(err, mysql.ErrSeenPortsFull) {
			t.Fatal(err)
		}
		now = now.Add(5 * time.Second)
	}
	record()
	if ok, err := mysql.ForgetReplicaPort(d.SeenPortsPath, 3306); !ok || err != nil {
		t.Fatal(ok, err)
	}
	record()
	if left, err := mysql.ReadSeenPorts(d.SeenPortsPath); err != nil || len(left) != 1 {
		t.Errorf("after the next round: %v, %v; want port 3306 again", left, err)
	}
}

// TestSnapshotReplicaPorts (R-118): the health report carries the number of
// recorded replica ports and since when the list is full, MySQL or not.
func TestSnapshotReplicaPorts(t *testing.T) {
	dir := t.TempDir()
	d := &mysql.Driver{SeenPath: filepath.Join(dir, "replicas-seen")}
	path := filepath.Join(dir, "replica-ports-seen")
	if s := d.Snapshot(context.Background()); s.ReplicaPorts != 0 || s.ReplicaPortsFullSince != 0 {
		t.Errorf("no file: %d ports, full since %d", s.ReplicaPorts, s.ReplicaPortsFullSince)
	}
	at := time.Unix(1800000000, 0)
	var ports []int
	for p := range mysql.MaxSeenPorts {
		ports = append(ports, 4000+p)
	}
	if err := mysql.RecordReplicaPortsSeen(path, ports, at); err != nil {
		t.Fatal(err)
	}
	if s := d.Snapshot(context.Background()); s.ReplicaPorts != mysql.MaxSeenPorts || s.ReplicaPortsFullSince != 0 {
		t.Errorf("not full: %d ports, full since %d", s.ReplicaPorts, s.ReplicaPortsFullSince)
	}
	if err := mysql.RecordReplicaPortsSeen(path, []int{5000}, at); !errors.Is(err, mysql.ErrSeenPortsFull) {
		t.Fatal(err)
	}
	if s := d.Snapshot(context.Background()); s.ReplicaPorts != mysql.MaxSeenPorts || s.ReplicaPortsFullSince != at.Unix() {
		t.Errorf("full: %d ports, full since %d; want %d, %d", s.ReplicaPorts, s.ReplicaPortsFullSince, mysql.MaxSeenPorts, at.Unix())
	}
}
