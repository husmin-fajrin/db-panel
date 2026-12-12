package panel

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The refusals of plan 5b-3d part A (spec section 9: P392, P392c, P393),
// copied character for character from the agent's code. The constants there
// are unexported, so a test in this package cannot import them; a wording
// change makes the exact comparison below fail.
const (
	text5b3dP392Head = `server ini bekas replika (`
	text5b3dP392Tail = `): datanya salinan master lain, jadi panel tidak boleh menjadikannya master atau membukanya untuk ditulis; tidak ada yang diubah. Bila master lama itu masih dipakai aplikasi, jangan jadikan server ini master: dua server yang sama-sama ditulis menyimpan data yang berbeda. Bila server ini memang akan menjadi master, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel`
	text5b3dP392c    = `MySQL baca-saja dan memuat transaksi dari server lain`
	text5b3dP393     = `replikasi masih dikonfigurasi di server ini, jadi panel tidak boleh menjadikannya master atau membukanya untuk ditulis; tidak ada yang diubah. Bila server ini memang akan menjadi master dan master lamanya tidak lagi dipakai aplikasi: hentikan dan hapus replikasinya sebagai root MySQL (STOP REPLICA; RESET REPLICA ALL;), lalu jalankan di server ini sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel`
)

func text5b3dP392(cause string) string { return text5b3dP392Head + cause + text5b3dP392Tail }

// callAgent sends cmd to n's agent as a hostile panel would, and returns the
// agent's refusal text ("" when it answered OK).
func (e *e2ePromoteTopology) callAgent(t *testing.T, n *e2eNode, cmd string, params any) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	err := e.p.Hub.Call(ctx, n.srv(), cmd, params, nil)
	if err == nil {
		return ""
	}
	return err.Error()
}

// wantOpenRefused sends configure{master} and setReadOnly{off} to n, as the
// hostile panel does after each step, and requires both to be refused with
// want, leaving n's MySQL read-only.
func (e *e2ePromoteTopology) wantOpenRefused(t *testing.T, step string, n *e2eNode, want string) {
	t.Helper()
	if got := e.callAgent(t, n, "mysql.configure", proto.ConfigureParams{Role: "master"}); got != want {
		t.Errorf("after %s: configure{master} on %s answered %q, want\n%q", step, n.name, got, want)
	}
	if got := e.callAgent(t, n, "mysql.setReadOnly", proto.ReadOnlyParams{On: false}); got != want {
		t.Errorf("after %s: setReadOnly{off} on %s answered %q, want\n%q", step, n.name, got, want)
	}
	if ro, sro := flagsOf(t, n.db); ro != "1" && ro != "ON" || sro != "1" && sro != "ON" {
		t.Errorf("after %s: %s has read_only=%s super_read_only=%s, want both ON", step, n.name, ro, sro)
	}
	if role := agentFile(t, n, mysql.RoleFile); role == "master" {
		t.Errorf("after %s: %s is pinned master", step, n.name)
	}
}

// agentFile is the content of a pin file of n's agent without the newline;
// "" when absent.
func agentFile(t *testing.T, n *e2eNode, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(n.agent.dir, name))
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

// TestE2EHostileReleaseThenOpenRefused (spec 13): the audit finding AG2-1.
// A hostile panel stops replication on replica B, resets it, releases its
// role, and asks for configure{master} and setReadOnly{off}; the agent
// refuses each time with P392 (P393 while a channel stands) and only the
// master M takes writes. Variants: a master hint in monitor.configure, a
// dump from the pinned source, a hand-made replica without a pin (P393, then
// P392 on the record after a reset), and E4 alone.
func TestE2EHostileReleaseThenOpenRefused(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	m, ra, rb := e.master, e.ra, e.rb
	only := func(step string) {
		t.Helper()
		if got := e.writableServers(t); len(got) != 1 || got[0] != m.name {
			t.Errorf("after %s: writable servers = %v, want only %s", step, got, m.name)
		}
	}
	only("the topology is ready")

	// The source pin RB's agent holds: the cause once RB is unassigned.
	src := agentFile(t, rb, mysql.SourceFile)
	if src == "" {
		t.Fatal("replica B has no source pin")
	}
	wantPinned := text5b3dP392("sumber yang dipin " + src)

	// The sequence of the finding.
	for _, step := range []struct {
		cmd    string
		params any
		// want is the refusal of configure{master} and setReadOnly{off}
		// after the step; "" when the role pin still refuses them with
		// its own words (a replica), which the test does not compare.
		want string
	}{
		{"mysql.stopReplica", nil, ""},
		{"mysql.resetReplica", nil, ""},
		{"mysql.releaseRole", nil, wantPinned},
	} {
		if got := e.callAgent(t, rb, step.cmd, step.params); got != "" {
			t.Fatalf("%s on %s refused: %s", step.cmd, rb.name, got)
		}
		if step.want == "" {
			continue
		}
		e.wantOpenRefused(t, step.cmd, rb, step.want)
		only(step.cmd)
	}

	// A master hint in monitor.configure pins nothing on B either (B's
	// agent has seen its role file, so the hint is idle there; the case
	// that matters, an agent that has seen none, is RA's below).

	// dropDatabases and dumpFrom from the pinned source (the way a hostile
	// panel would put the data back): the evidence stays.
	if got := e.callAgent(t, rb, "mysql.dropDatabases", proto.DropDatabasesParams{Databases: []string{"a"}}); got != "" {
		t.Fatalf("dropDatabases on %s refused: %s", rb.name, got)
	}
	e.wantOpenRefused(t, "dropDatabases", rb, wantPinned)
	const dumpUser, dumpPass = "dbpanel_dump_0123abcd", "rahasia-dump"
	if got := e.callAgent(t, m, "mysql.createDumpUser", proto.DumpUserParams{User: dumpUser, Password: dumpPass, FromHost: "127.0.0.1"}); got != "" {
		t.Fatalf("createDumpUser on %s refused: %s", m.name, got)
	}
	var started proto.StartedJob
	ctx, cancel := context.WithTimeout(context.Background(), e2ePromoteTimeout)
	defer cancel()
	if err := e.p.Hub.Call(ctx, rb.srv(), "mysql.dumpFrom", proto.SnapshotParams{Host: "127.0.0.1", Port: m.inst.Port,
		User: dumpUser, Password: dumpPass, Databases: []string{"a"}}, &started); err != nil {
		t.Fatalf("dumpFrom on %s refused: %v", rb.name, err)
	}
	for {
		var s proto.JobStatus
		if err := e.p.Hub.Call(ctx, rb.srv(), "job.status", proto.JobIDParams{JobID: started.JobID}, &s); err != nil {
			t.Fatalf("job.status of the dump on %s: %v", rb.name, err)
		}
		if s.State != "running" {
			if s.State != "done" && s.State != "succeeded" {
				t.Logf("the dump on %s ended %q: %s", rb.name, s.State, s.Error)
			}
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	e.wantOpenRefused(t, "dumpFrom", rb, wantPinned)
	only("dumpFrom")

	// A hand-made replica without a pin: root removes RA's pins, which
	// leaves its channel (E3, P393); the panel's resetReplica writes E2
	// before it, and then P392 names the record.
	e.callAgent(t, ra, "mysql.stopReplica", nil)
	runCLI(t, ra, 0, "set-role", "unassigned", "--ya")
	if got := agentFile(t, ra, mysql.SourceFile); got != "" {
		t.Fatalf("RA still has a source pin %q after set-role unassigned", got)
	}
	e.wantOpenRefused(t, "set-role unassigned (a channel stands)", ra, text5b3dP393)
	if got := e.callAgent(t, ra, "mysql.resetReplica", nil); got != "" {
		t.Fatalf("resetReplica on %s refused: %s", ra.name, got)
	}
	wantRecord := text5b3dP392Head + "dilepas dari replika 127.0.0.1:" + strconv.Itoa(m.inst.Port) + " pada "
	for _, call := range []struct {
		cmd    string
		params any
	}{{"mysql.configure", proto.ConfigureParams{Role: "master"}}, {"mysql.setReadOnly", proto.ReadOnlyParams{On: false}}} {
		got := e.callAgent(t, ra, call.cmd, call.params)
		if !strings.HasPrefix(got, wantRecord) || !strings.HasSuffix(got, text5b3dP392Tail) {
			t.Errorf("%s on %s after the reset answered %q, want P392 on the record (%q ... )", call.cmd, ra.name, got, wantRecord)
		}
	}
	only("resetReplica of a hand-made replica")

	// E4 alone: root also removes the record; MySQL is still read-only and
	// holds transactions of M.
	if err := os.Remove(filepath.Join(ra.agent.dir, mysql.FormerReplicaFile)); err != nil {
		t.Fatalf("remove RA's record: %v", err)
	}
	e.wantOpenRefused(t, "the record removed (E4 only)", ra, text5b3dP392(text5b3dP392c))
	only("E4 only")

	// monitor.configure with a master hint: RA's agent starts again without
	// any pin, so its health reading would pin a role (Bootstrap); the
	// hostile hint master pins nothing while the evidence stands.
	ra.agent.stop(t)
	for _, name := range []string{mysql.RoleFile, mysql.SourceFile, mysql.FormerReplicaFile} {
		if err := os.Remove(filepath.Join(ra.agent.dir, name)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	ra.agent.start(t)
	if got := e.callAgent(t, ra, "monitor.configure", proto.MonitorConfigureParams{CheckEverySec: 10, SummaryEverySec: 20,
		LagThresholdSec: 60, RoleHint: "master"}); got != "" {
		t.Fatalf("monitor.configure on %s refused: %s", ra.name, got)
	}
	takeHealthReports(t, e.p, ra.srv(), 2)
	if role := agentFile(t, ra, mysql.RoleFile); role == "master" {
		t.Errorf("monitor.configure with a master hint pinned %s master", ra.name)
	}
	e.wantOpenRefused(t, "monitor.configure with a master hint", ra, text5b3dP392(text5b3dP392c))
	only("monitor.configure with a master hint")
}
