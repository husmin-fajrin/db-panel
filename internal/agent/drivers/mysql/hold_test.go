package mysql_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// heldWithoutMarker is the hold of TestStoppedNoEarlierMarkerNotTrusted:
// replication stopped before the promote, an emergency promote cancelled
// with the old master unreadable and this server's own uuid in its set;
// the run wrote no promote record (it was cancelled before the marker).
func heldWithoutMarker(t *testing.T) *promoteRig {
	t.Helper()
	r, peer := ownTxRigMarked(t, mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true}, false)
	execAll(t, r.rdb, "SET PERSIST super_read_only = ON", "STOP REPLICA")
	t.Cleanup(mysql.SetProbeSpacing(50 * time.Millisecond))
	peer.set(mysql.PeerState{Err: "dial tcp 127.0.0.1:3306: connect: connection refused"})
	probes := 0
	t.Cleanup(mysql.SetProbePeer(func(context.Context, string, int, time.Duration) error {
		if probes++; probes <= 3 {
			return errors.New("dial tcp: connection refused")
		}
		return nil
	}))
	d := r.run(r.params(proto.PromoteEmergency))
	if d.OK || !strings.Contains(d.Error, "gtid_executed server ini memuat UUID server ini sendiri") {
		t.Fatalf("promote = ok %v, %q; want the hold of an unreadable old master", d.OK, d.Error)
	}
	if got := pinFile(t, r.dir, mysql.PromotingFile); got != "" {
		t.Fatalf("promote record after the hold: %s; want none", got)
	}
	time.Sleep(time.Second)
	if got := replState(t, r.rdb); got != "receiver OFF, applier OFF" {
		t.Fatalf("replication after the hold: %s; want stopped", got)
	}
	return r
}

// respText is a response's error message, "" when it has none.
func respText(resp proto.Response) string {
	if resp.Error == nil {
		return ""
	}
	return resp.Error.Message
}

// TestHeldWithoutMarkerStartReplicaRunsToday (D3 Step 1 (a)): on a
// candidate held without a promote record, mysql.startReplica runs
// replication without checking anything. With a promote record on file
// the same command is refused (P107).
func TestHeldWithoutMarkerStartReplicaRunsToday(t *testing.T) {
	r := heldWithoutMarker(t)
	at := time.Now().UTC().Truncate(time.Second)
	if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: r.source, At: at}); err != nil {
		t.Fatal(err)
	}
	resp := r.dispatch("mysql.startReplica", nil)
	want := fmt.Sprintf(p107, r.source, at.Format(time.RFC3339), "mysql.startReplica")
	t.Logf("(a) with a promote record: mysql.startReplica -> ok %v, %q", resp.OK, respText(resp))
	if resp.OK || respText(resp) != want {
		t.Errorf("with a promote record: mysql.startReplica = ok %v, %q; want %q", resp.OK, respText(resp), want)
	}
	if err := r.d.Pins().ClearPromoting(); err != nil {
		t.Fatal(err)
	}
	resp = r.dispatch("mysql.startReplica", nil)
	t.Logf("(a) without a promote record: mysql.startReplica -> ok %v, %q", resp.OK, respText(resp))
	if !resp.OK {
		t.Fatalf("mysql.startReplica on the held candidate = %q; want it run as today", respText(resp))
	}
	waitReplState(t, r.rdb, "receiver ON, applier ON")
	io, s, _ := threads(t, r.rdb)
	t.Logf("(a) after mysql.startReplica: IO %s, SQL %s", io, s)
}

// TestHeldReplicationStartsItselfAfterMysqldRestart (D3 Step 1 (b)): a
// candidate held as today (no promote record, nothing that keeps
// replication stopped across a start) replicates by itself once its
// mysqld restarts.
func TestHeldReplicationStartsItselfAfterMysqldRestart(t *testing.T) {
	r := heldWithoutMarker(t)
	t.Logf("(b) persisted skip before the restart: %q", persistedSkip(t, r.rdb))
	r.replica.Restart(t)
	ran := runningBySelf(t, r.rdb)
	io, s, _ := threads(t, r.rdb)
	t.Logf("(b) after the restart: IO %s, SQL %s, ran by itself %v", io, s, ran)
	if !ran {
		t.Errorf("held candidate after a mysqld restart: IO %s, SQL %s; want replication running by itself (the measured fact)", io, s)
	}
}

// rebootState logs, on inst's MySQL, what TestRebootStateOfMarkerHolder
// records: both flags, the replication threads, skip_replica_start, and
// where the flags come from (persisted_variables, the option file,
// init_file). It returns both flags and both threads.
func rebootState(t *testing.T, label string, inst *testmysql.Instance) (ro, sro bool, io, sqlRunning string) {
	t.Helper()
	db := rootDB(t, inst)
	var skip, initFile sql.NullString
	if err := db.QueryRow("SELECT @@global.read_only, @@global.super_read_only, @@global.skip_replica_start, @@global.init_file").
		Scan(&ro, &sro, &skip, &initFile); err != nil {
		t.Fatal(err)
	}
	io, sqlRunning, src := threads(t, db)
	rows, err := db.Query(`SELECT VARIABLE_NAME, VARIABLE_VALUE FROM performance_schema.persisted_variables
		WHERE VARIABLE_NAME IN ('read_only', 'super_read_only', 'skip_replica_start', 'skip_slave_start') ORDER BY VARIABLE_NAME`)
	if err != nil {
		t.Fatal(err)
	}
	var persisted []string
	for rows.Next() {
		var n, v string
		if err := rows.Scan(&n, &v); err != nil {
			t.Fatal(err)
		}
		persisted = append(persisted, n+"="+v)
	}
	rows.Close()
	cnf, err := os.ReadFile(inst.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	var cnfLines []string
	for _, l := range strings.Split(string(cnf), "\n") {
		if strings.Contains(l, "read_only") || strings.Contains(l, "init_file") || strings.Contains(l, "init-file") ||
			strings.Contains(l, "skip_replica_start") || strings.Contains(l, "skip-replica-start") {
			cnfLines = append(cnfLines, strings.TrimSpace(l))
		}
	}
	t.Logf("%s: read_only=%v super_read_only=%v; Replica_IO_Running=%q Replica_SQL_Running=%q Source_Host=%q; "+
		"@@global.skip_replica_start=%s; persisted_variables %q; option file lines %q; init_file %q",
		label, ro, sro, io, sqlRunning, src, skip.String, persisted, cnfLines, initFile.String)
	return ro, sro, io, sqlRunning
}

// agentAgain is a fresh agent over the rig's pin directory (the earlier
// one stands stopped): Register, then the settling of a write-opening
// connection its promote record names, then one guard round.
func (r *promoteRig) agentAgain() *mysql.Driver {
	r.t.Helper()
	runner := jobs.NewRunner(&jobEvents{done: make(chan proto.JobDone, 4)}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	d := &mysql.Driver{Host: r.replica.Host(), PinDir: r.dir, Jobs: runner}
	d.Register(commands.NewRegistry())
	for end := time.Now().Add(2 * time.Minute); d.PromoteRequestPending(); {
		if time.Now().After(end) {
			r.t.Fatal("the settling of the promote record's connection did not end")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := d.GuardTick(context.Background(), time.Now()); err != nil {
		r.t.Logf("guard round: %v", err)
	}
	return d
}

// TestRebootStateOfMarkerHolder (D3 Step 1 (c)) records, after mysqld
// starts by itself and before an agent touches it, and again after a
// fresh agent's start routine and one guard round, the state of a
// candidate holding a promote record.
func TestRebootStateOfMarkerHolder(t *testing.T) {
	// (i) the record written, the opening not sent (a crash at
	// "before-open"), mysqld restarted.
	t.Run("i", func(t *testing.T) {
		r := newPromoteRig(t)
		execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
		stop := crashAt(t, "before-open")
		if d := r.run(r.params(proto.PromotePlanned)); d.OK || !strings.Contains(d.Error, "crash at before-open") {
			t.Fatalf("crashed promote = ok %v, %q", d.OK, d.Error)
		}
		stop()
		rebootState(t, "(i) before the restart", r.replica)
		r.replica.Restart(t)
		time.Sleep(3 * time.Second)
		ro, sro, _, _ := rebootState(t, "(i) after mysqld started, before the agent", r.replica)
		if !ro || !sro {
			t.Errorf("STOP RULE (i): read_only=%v super_read_only=%v; want both ON", ro, sro)
		}
		r.agentAgain()
		rebootState(t, "(i) after the agent's start and one guard round", r.replica)
		t.Logf("(i) files: promoting %q", pinFile(t, r.dir, mysql.PromotingFile))
	})

	// (ii) the agent ended between the record's write and STOP REPLICA
	// (step 3 had stopped the receiver); mysqld not stopped.
	t.Run("ii", func(t *testing.T) {
		r := newPromoteRig(t)
		execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
		execAll(t, r.rdb, "STOP REPLICA IO_THREAD")
		c, err := r.rdb.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		m := mysql.Promoting{Mode: proto.PromotePlanned, OldSource: r.source, At: time.Now().UTC().Truncate(time.Second)}
		if err := c.QueryRowContext(context.Background(), "SELECT CONNECTION_ID()").Scan(&m.ConnID); err != nil {
			t.Fatal(err)
		}
		if err := c.QueryRowContext(context.Background(), "SELECT UNIX_TIMESTAMP() - CAST(VARIABLE_VALUE AS SIGNED) "+
			"FROM performance_schema.global_status WHERE VARIABLE_NAME = 'Uptime'").Scan(&m.Boot); err != nil {
			t.Fatal(err)
		}
		if err := r.d.Pins().WritePromoting(m); err != nil {
			t.Fatal(err)
		}
		// The agent process ends: its connection goes with it.
		c.Close()
		execAll(t, rootDB(t, r.replica), fmt.Sprintf("KILL %d", m.ConnID))
		ro, sro, _, _ := rebootState(t, "(ii) after the agent ended, mysqld running", r.replica)
		if !ro || !sro {
			t.Errorf("STOP RULE (ii): read_only=%v super_read_only=%v; want both ON", ro, sro)
		}
		r.agentAgain()
		rebootState(t, "(ii) after the agent's start and one guard round", r.replica)
	})

	// (iii) writes opened (both statements answered OK), cut before RESET
	// REPLICA ALL, mysqld restarted.
	t.Run("iii", func(t *testing.T) {
		r := openedCandidate(t)
		rebootState(t, "(iii) before the restart", r.replica)
		r.replica.Restart(t)
		time.Sleep(3 * time.Second)
		ro, sro, io, s := rebootState(t, "(iii) after mysqld started, before the agent", r.replica)
		if ro && !sro {
			t.Errorf("STOP RULE (iii): half locked (read_only ON, super_read_only OFF)")
		}
		if io != "No" || s != "No" {
			t.Errorf("STOP RULE (iii): IO %q, SQL %q; want both No", io, s)
		}
		r.agentAgain()
		ro2, sro2, io2, s2 := rebootState(t, "(iii) after the agent's start and one guard round", r.replica)
		if ro2 != ro || sro2 != sro || io2 != io || s2 != s {
			t.Errorf("STOP RULE (iii): the agent changed the opened candidate: before %v/%v %s/%s, after %v/%v %s/%s",
				ro, sro, io, s, ro2, sro2, io2, s2)
		}
	})
}
