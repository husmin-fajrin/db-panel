package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

func TestStopStartSetsPaused(t *testing.T) {
	e := newEnv(t)
	m, topo := e.masterWithoutCert("db-master")
	r := e.followingReplica(topo, "a")
	ctx := context.Background()

	// Paused is written before STOP REPLICA runs, so no health report
	// taken in between reads as a stop outside the panel.
	var pausedAtStop bool
	r.on("mysql.stopReplica", func(json.RawMessage) (any, error) {
		pausedAtStop = e.replica(r.id).Paused
		return nil, nil
	})
	if err := e.r.StopReplica(ctx, r.id); err != nil {
		t.Fatalf("StopReplica: %v", err)
	}
	if !e.replica(r.id).Paused || !pausedAtStop {
		t.Fatalf("paused after StopReplica = %v, when STOP REPLICA ran = %v; want both set", e.replica(r.id).Paused, pausedAtStop)
	}
	if n := e.alerts.changes(r.id); n != 1 {
		t.Fatalf("ReplicaChanged after StopReplica called %d times, want 1", n)
	}
	if released, err := e.r.StartReplica(ctx, r.id); err != nil || released {
		t.Fatalf("StartReplica = %v, %v; want no release and no error", released, err)
	}
	if e.replica(r.id).Paused {
		t.Fatal("paused still set after StartReplica")
	}
	if n := e.alerts.changes(r.id); n != 2 {
		t.Fatalf("ReplicaChanged after StartReplica called %d times in all, want 2", n)
	}
	wantCmds(t, "replica", r.cmds(0), []string{"mysql.stopReplica", "mysql.startReplica"})
	wantCmds(t, "master", m.cmds(0), nil)

	// A failing command leaves the flag as it was.
	r.fail("mysql.stopReplica", "STOP REPLICA gagal")
	if err := e.r.StopReplica(ctx, r.id); err == nil || !strings.Contains(err.Error(), "STOP REPLICA gagal") {
		t.Fatalf("StopReplica with a failing agent: %v", err)
	}
	if e.replica(r.id).Paused {
		t.Fatal("paused set although the stop failed")
	}

	// Only a ready (or attention) replica is controlled.
	if err := e.st.SetReplicaState(r.id, store.ReplicaCreating, ""); err != nil {
		t.Fatal(err)
	}
	mark := r.mark()
	if _, err := e.r.StartReplica(ctx, r.id); err == nil {
		t.Fatal("StartReplica on a replica being created succeeded")
	}
	if err := e.r.StopReplica(ctx, m.id); err == nil || !strings.Contains(err.Error(), "bukan replika") {
		t.Fatalf("StopReplica on a master: %v", err)
	}
	wantCmds(t, "replica", r.cmds(mark), nil)
}

func TestRelockAndUnlockCallCorrectCommands(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	m.reply("mysql.setReadOnly", nil)
	r := e.followingReplica(topo, "a")
	ctx := context.Background()

	if err := e.r.Relock(ctx, r.id); err != nil {
		t.Fatalf("Relock: %v", err)
	}
	var ro proto.ReadOnlyParams
	r.params("mysql.setReadOnly", &ro)
	if !ro.On {
		t.Fatal("Relock sent setReadOnly off")
	}
	if err := e.r.UnlockMaster(ctx, m.id); err != nil {
		t.Fatalf("UnlockMaster: %v", err)
	}
	ro = proto.ReadOnlyParams{On: true}
	m.params("mysql.setReadOnly", &ro)
	if ro.On {
		t.Fatal("UnlockMaster sent setReadOnly on")
	}
	wantCmds(t, "replica", r.cmds(0), []string{"mysql.setReadOnly"})
	wantCmds(t, "master", m.cmds(0), []string{"mysql.setReadOnly"})

	// Each fits only its role.
	if err := e.r.Relock(ctx, m.id); err == nil {
		t.Fatal("Relock on the master succeeded")
	}
	if err := e.r.UnlockMaster(ctx, r.id); err == nil || !strings.Contains(err.Error(), "bukan master") {
		t.Fatalf("UnlockMaster on a replica: %v", err)
	}
	wantCmds(t, "replica", r.cmds(0), []string{"mysql.setReadOnly"})
	wantCmds(t, "master", m.cmds(0), []string{"mysql.setReadOnly"})
}

func TestDetachSelectiveWhileMasterAway(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	r := e.followingReplica(topo, "a")
	for _, cmd := range detachCmds {
		r.reply(cmd, nil)
	}
	m.detach() // an offline master does not block

	if _, err := e.r.DetachReplica(context.Background(), r.id); err != nil {
		t.Fatalf("DetachReplica: %v", err)
	}
	// A selective replica gets the check login, then is detached.
	wantCmds(t, "replica", r.cmds(0), append([]string{"mysql.status", "mysql.ensureCheckAccount"}, detachCmds...))
	wantCmds(t, "master", m.cmds(0), nil)
	if _, err := e.st.GetReplicaByServer(r.id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("replica row after detach: %v", err)
	}
	if srv, _ := e.st.GetServer(r.id); srv.Role != store.RoleUnassigned {
		t.Fatalf("role after detach = %q", srv.Role)
	}
	if _, err := e.r.DetachReplica(context.Background(), r.id); err == nil {
		t.Fatal("second DetachReplica succeeded")
	}
}

func TestDetachAndStopCallsReleaseRole(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	r := e.followingReplica(topo, "a")
	r.reply("mysql.resetReplica", nil)
	m.detach()
	ctx := context.Background()

	// A failing reset keeps the replica registered.
	r.fail("mysql.resetReplica", "RESET REPLICA gagal")
	if _, err := e.r.DetachReplica(ctx, r.id); err == nil || !strings.Contains(err.Error(), "RESET REPLICA gagal") {
		t.Fatalf("DetachReplica with a failing reset: %v", err)
	}
	if _, err := e.st.GetReplicaByServer(r.id); err != nil {
		t.Fatalf("replica row after a failed detach: %v", err)
	}
	wantCmds(t, "replica", r.cmds(0), []string{"mysql.status", "mysql.ensureCheckAccount", "mysql.stopReplica", "mysql.resetReplica"})

	// A refused releaseRole keeps the row too.
	r.reply("mysql.resetReplica", nil)
	r.fail("mysql.releaseRole", "replikasi masih dikonfigurasi")
	if _, err := e.r.DetachReplica(ctx, r.id); err == nil || !strings.Contains(err.Error(), "replikasi masih dikonfigurasi") {
		t.Fatalf("DetachReplica with a refused release: %v", err)
	}
	if _, err := e.st.GetReplicaByServer(r.id); err != nil {
		t.Fatalf("replica row after a failed detach: %v", err)
	}
	r.reply("mysql.releaseRole", nil)
	mark := r.mark()
	if _, err := e.r.DetachReplica(ctx, r.id); err != nil {
		t.Fatalf("DetachReplica: %v", err)
	}
	wantCmds(t, "replica", r.cmds(mark), []string{"mysql.status", "mysql.ensureCheckAccount", "mysql.stopReplica", "mysql.resetReplica",
		"mysql.releaseRole"})
	wantCmds(t, "master", m.cmds(0), nil)
	if _, err := e.st.GetReplicaByServer(r.id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("replica row after detach: %v", err)
	}
	if srv, _ := e.st.GetServer(r.id); srv.Role != store.RoleUnassigned {
		t.Fatalf("role after detach = %q", srv.Role)
	}
}

func TestDeleteServerRefusesMasterAndReplica(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	r := e.followingReplica(topo, "a")
	for _, cmd := range detachCmds {
		r.reply(cmd, nil)
	}
	ctx := context.Background()

	err := e.r.DeleteServer(ctx, m.id)
	if !errors.Is(err, ErrServerIsMaster) || err.Error() != "server ini masih menjadi master; lepas atau hapus semua replikanya dulu" {
		t.Fatalf("DeleteServer(master) = %v", err)
	}
	err = e.r.DeleteServer(ctx, r.id)
	if !errors.Is(err, ErrServerIsReplica) || err.Error() != "server ini masih terdaftar sebagai replika; lepas replika dulu" {
		t.Fatalf("DeleteServer(replica) = %v", err)
	}
	wantCmds(t, "replica", r.cmds(0), nil)
	wantCmds(t, "master", m.cmds(0), nil)
	if _, err := e.st.GetServer(m.id); err != nil {
		t.Fatalf("master gone: %v", err)
	}

	// Once detached, the server is deleted: its role is released on the
	// agent and its connection dropped.
	if _, err := e.r.DetachReplica(ctx, r.id); err != nil {
		t.Fatal(err)
	}
	if err := e.r.DeleteServer(ctx, r.id); err != nil {
		t.Fatalf("DeleteServer(detached replica): %v", err)
	}
	wantCmds(t, "replica", r.cmds(0), append(append([]string{"mysql.status", "mysql.ensureCheckAccount"}, detachCmds...), "mysql.releaseRole"))
	if _, err := e.st.GetServer(r.id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("server after delete: %v", err)
	}
	if e.hub.IsOnline(r.id) {
		t.Fatal("deleted server still connected")
	}

	// A master whose replicas are all gone is deleted with its topology;
	// its agent refuses to release the master role, which does not block.
	m.fail("mysql.releaseRole", "peran master tidak bisa dilepas dari panel")
	if err := e.r.DeleteServer(ctx, m.id); err != nil {
		t.Fatalf("DeleteServer(master without replicas): %v", err)
	}
	if _, err := e.st.GetTopology(topo.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("topology after deleting its master: %v", err)
	}

	// The panel's own server is never deleted.
	local := e.agent("panel-host", "127.0.0.1")
	e.r.d.LocalServerID = local.id
	if err := e.r.DeleteServer(ctx, local.id); !errors.Is(err, ErrLocalServer) || err.Error() != "server panel sendiri tidak bisa dihapus" {
		t.Fatalf("DeleteServer(local) = %v", err)
	}
	wantCmds(t, "panel host", local.cmds(0), nil)
	if _, err := e.st.GetServer(local.id); err != nil {
		t.Fatalf("local server gone: %v", err)
	}

	// Detach and delete tell the Monitor (no job_failed left behind).
	if _, ended := e.alerts.lists(); !slices.Contains(ended, fmt.Sprintf("%d ", r.id)) {
		t.Fatalf("JobEnded not reported for the detached/deleted replica: %v", ended)
	}

	// An offline agent does not block the delete.
	spare := e.agent("spare", "10.0.0.9")
	spare.detach()
	if err := e.r.DeleteServer(ctx, spare.id); err != nil {
		t.Fatalf("DeleteServer(offline): %v", err)
	}
	if err := e.r.DeleteServer(ctx, spare.id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("DeleteServer(gone) = %v, want ErrNotFound", err)
	}
}

func TestDeleteQuarantinedRefusedWhileCutoverPending(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	m.reply("mysql.releaseRole", nil)
	c := e.agent("cand", "10.0.0.2")
	if _, err := e.st.AddReplica(topo.ID, c.id, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SwapMaster(topo.ID, m.id, c.id, "10.0.0.2", 3306, "job:test", time.Now()); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := e.r.DeleteServer(ctx, m.id); !errors.Is(err, ErrCutoverPending) {
		t.Fatalf("DeleteServer of the quarantined old master while cutover is pending: %v", err)
	}
	wantCmds(t, "old master", m.cmds(0), nil)
	if warn, err := e.r.ConfirmCutover(topo.ID); err != nil || warn != "" {
		t.Fatalf("ConfirmCutover = %q, %v", warn, err)
	}
	if _, err := e.r.ConfirmCutover(topo.ID); err == nil {
		t.Fatal("ConfirmCutover with nothing pending accepted")
	}
	if err := e.r.DeleteServer(ctx, m.id); err != nil {
		t.Fatalf("DeleteServer of the quarantined old master after cutover: %v", err)
	}
	// The panel records it as quarantined: no agent call at all.
	wantCmds(t, "old master", m.cmds(0), nil)
	if _, err := e.st.GetServer(m.id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("old master still stored: %v", err)
	}
}

// Deleting a quarantined old master never asks its agent to release the
// role, even an old agent that would answer success: the panel decides
// from its own record.
func TestDeleteQuarantinedNeverReleasesRole(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	m.reply("mysql.releaseRole", nil)
	c := e.agent("cand", "10.0.0.2")
	if _, err := e.st.AddReplica(topo.ID, c.id, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SwapMaster(topo.ID, m.id, c.id, "10.0.0.2", 3306, "job:test", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.r.ConfirmCutover(topo.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.r.DeleteServer(context.Background(), m.id); err != nil {
		t.Fatalf("DeleteServer: %v", err)
	}
	wantCmds(t, "old master", m.cmds(0), nil)
	if _, err := e.st.GetServer(m.id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("old master still stored: %v", err)
	}
}

func TestDeleteOldMasterWhileQuarantinePending(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	m.reply("mysql.releaseRole", nil)
	c := e.agent("cand", "10.0.0.2")
	if _, err := e.st.AddReplica(topo.ID, c.id, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SwapMaster(topo.ID, m.id, c.id, "10.0.0.2", 3306, "job:test", time.Now()); err != nil {
		t.Fatal(err)
	}
	// An emergency promotion whose quarantine never reached the old master.
	if _, err := e.st.AddPromotion(store.Promotion{TopologyID: topo.ID, Mode: proto.PromoteEmergency, OldMasterServerID: m.id,
		NewMasterServerID: c.id, StartedAt: time.Now(), Status: "done",
		ReplicasJSON: `[{"server_id":` + fmt.Sprint(m.id) + `,"role":"old_master","state":"quarantine_pending"}]`}); err != nil {
		t.Fatal(err)
	}
	// The cutover may be confirmed, with a warning.
	warn, err := e.r.ConfirmCutover(topo.ID)
	if err != nil || !strings.Contains(warn, "belum dikarantina") || !strings.Contains(warn, "db-master") {
		t.Fatalf("ConfirmCutover = %q, %v", warn, err)
	}
	ctx := context.Background()
	if err := e.r.DeleteServer(ctx, m.id); !errors.Is(err, ErrQuarantinePending) {
		t.Fatalf("DeleteServer of an unquarantined old master: %v", err)
	}
	wantCmds(t, "old master", m.cmds(0), nil)
	if err := e.r.DeleteUnquarantined(ctx, m.id); err != nil {
		t.Fatalf("DeleteUnquarantined: %v", err)
	}
	if _, err := e.st.GetServer(m.id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("old master still stored: %v", err)
	}
}

// DeleteUnquarantined refuses a server whose quarantine is not pending: a
// plain server, and a quarantined old master whose quarantine reached it.
// Nothing is sent to the agent and the server stays.
func TestDeleteUnquarantinedRefusedWhenQuarantineNotPending(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	m.reply("mysql.releaseRole", nil)
	c := e.agent("cand", "10.0.0.2")
	if _, err := e.st.AddReplica(topo.ID, c.id, nil); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := e.r.DeleteUnquarantined(ctx, c.id); !errors.Is(err, ErrNotQuarantinePending) {
		t.Fatalf("DeleteUnquarantined of a replica: %v", err)
	}
	if err := e.st.SwapMaster(topo.ID, m.id, c.id, "10.0.0.2", 3306, "job:test", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.AddPromotion(store.Promotion{TopologyID: topo.ID, Mode: proto.PromotePlanned, OldMasterServerID: m.id,
		NewMasterServerID: c.id, StartedAt: time.Now(), Status: "done",
		ReplicasJSON: `[{"server_id":` + fmt.Sprint(m.id) + `,"role":"old_master","state":"quarantined"}]`}); err != nil {
		t.Fatal(err)
	}
	if warn, err := e.r.ConfirmCutover(topo.ID); err != nil || warn != "" {
		t.Fatalf("ConfirmCutover = %q, %v", warn, err)
	}
	err := e.r.DeleteUnquarantined(ctx, m.id)
	if !errors.Is(err, ErrNotQuarantinePending) || err.Error() != "karantina tidak tertunda; gunakan Hapus biasa" {
		t.Fatalf("DeleteUnquarantined of a quarantined old master: %v", err)
	}
	wantCmds(t, "old master", m.cmds(0), nil)
	if _, err := e.st.GetServer(m.id); err != nil {
		t.Fatalf("old master deleted: %v", err)
	}
	if err := e.r.DeleteServer(ctx, m.id); err != nil {
		t.Fatalf("DeleteServer of the quarantined old master: %v", err)
	}
}

// TestQuarantinedWithRowRefusesResyncDetachCreate: an old master whose
// rebuild failed before the settle, or runs, is refused Resync ulang, Lepas
// replika (both modes) and a plain Buat replika with ErrAwaitingRebuild:
// no agent command, no store change.
func TestQuarantinedWithRowRefusesResyncDetachCreate(t *testing.T) {
	for _, running := range []bool{false, true} {
		t.Run(fmt.Sprintf("rebuild running %v", running), func(t *testing.T) {
			g := rebuildRig(t)
			e := g.e
			ctx := context.Background()
			wantState := store.ReplicaFailed
			if running {
				gate := make(chan struct{})
				defer close(gate)
				g.m.before("mysql.preflight", func() { <-gate })
				if _, err := g.startRebuild(); err != nil {
					t.Fatal(err)
				}
				e.waitFor("rebuild at its preflight", func() bool { return g.m.count("mysql.preflight") == 1 })
				wantState = store.ReplicaCreating
			} else {
				failedRebuild(t, g, "mysql.preflight")
			}
			jobs, err := e.st.ListJobsForServer(g.m.id, 0)
			if err != nil {
				t.Fatal(err)
			}
			unchanged := func(what string) {
				t.Helper()
				if rep, err := e.st.GetReplicaByServer(g.m.id); err != nil || rep.State != wantState {
					t.Fatalf("%s: row = %+v, %v; want %s", what, rep, err, wantState)
				}
				if got := roleNow(e, g.m.id); got != store.RoleQuarantined {
					t.Fatalf("%s: role = %s", what, got)
				}
				if _, err := e.st.GetTopologyByOldMaster(g.m.id); err != nil {
					t.Fatalf("%s: marker: %v", what, err)
				}
				if now, err := e.st.ListJobsForServer(g.m.id, 0); err != nil || len(now) != len(jobs) {
					t.Fatalf("%s: jobs %d -> %d, %v", what, len(jobs), len(now), err)
				}
			}
			mark := g.m.mark()
			if _, err := e.r.StartResync(ctx, ResyncParams{ServerID: g.m.id}); !errors.Is(err, ErrAwaitingRebuild) {
				t.Fatalf("StartResync = %v, want ErrAwaitingRebuild", err)
			}
			unchanged("resync")
			if _, err := e.r.DetachReplica(ctx, g.m.id); !errors.Is(err, ErrAwaitingRebuild) {
				t.Fatalf("DetachReplica = %v, want ErrAwaitingRebuild", err)
			}
			unchanged("detach")
			if _, err := e.r.StartCreateReplica(ctx, CreateReplicaParams{MasterServerID: g.c.id, TargetServerID: g.m.id,
				ConfirmWipe: true}); !errors.Is(err, ErrAwaitingRebuild) {
				t.Fatalf("StartCreateReplica (not a rebuild) = %v, want ErrAwaitingRebuild", err)
			}
			unchanged("create replica")
			if cmds := g.m.cmds(mark); len(cmds) != 0 {
				t.Fatalf("refusals sent %v to the old master", cmds)
			}
		})
	}
}

// f8 is the refusal to delete a master whose only replica rows are its
// quarantined old master's (F8).
const f8 = "server ini masih menjadi master dan master lamanya masih tercatat di topologi ini; selesaikan bangun ulang " +
	"master lama itu atau hapus master lama itu dari panel dulu"

// TestDeleteNewMasterRefusedNamesOldMasterRow (P-M4): a master whose only
// replica row is a quarantined old master's is refused in its own words
// (F8), and nothing changes: the master, its topology, the old master's
// role and row stay. With an ordinary replica row too, the refusal is the
// old one.
func TestDeleteNewMasterRefusedNamesOldMasterRow(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-new")
	q := e.agent("db-old", "10.0.0.9")
	if _, err := e.st.AddReplica(topo.ID, q.id, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetReplicaState(q.id, store.ReplicaFailed, "gagal"); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetServerRole(q.id, store.RoleQuarantined); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := e.r.DeleteServer(ctx, m.id); err == nil || err.Error() != f8 {
		t.Fatalf("DeleteServer with only the old master's row = %v, want F8", err)
	}
	if _, err := e.st.GetServer(m.id); err != nil {
		t.Fatalf("master after the refusal: %v", err)
	}
	if _, err := e.st.GetTopology(topo.ID); err != nil {
		t.Fatalf("topology after the refusal: %v", err)
	}
	if got := roleNow(e, q.id); got != store.RoleQuarantined {
		t.Fatalf("old master role = %s, want quarantined", got)
	}
	if _, err := e.st.GetReplicaByServer(q.id); err != nil {
		t.Fatalf("old master row after the refusal: %v", err)
	}

	e.followingReplica(topo, "a")
	if err := e.r.DeleteServer(ctx, m.id); !errors.Is(err, ErrServerIsMaster) ||
		err.Error() != "server ini masih menjadi master; lepas atau hapus semua replikanya dulu" {
		t.Fatalf("DeleteServer with an ordinary replica too = %v, want ErrServerIsMaster", err)
	}
}

// TestForgetOnServerDelete: a deleted server is forgotten by the Monitor
// (Alerts.Forget) once its row is gone; a refused delete forgets nothing.
func TestForgetOnServerDelete(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	r := e.followingReplica(topo, "a")
	for _, cmd := range detachCmds {
		r.reply(cmd, nil)
	}
	ctx := context.Background()
	if err := e.r.DeleteServer(ctx, m.id); !errors.Is(err, ErrServerIsMaster) {
		t.Fatalf("DeleteServer(master) = %v", err)
	}
	if got := e.alerts.forgot(); len(got) != 0 {
		t.Fatalf("a refused delete forgot %v", got)
	}
	if _, err := e.r.DetachReplica(ctx, r.id); err != nil {
		t.Fatal(err)
	}
	if err := e.r.DeleteServer(ctx, r.id); err != nil {
		t.Fatal(err)
	}
	if got := e.alerts.forgot(); !slices.Equal(got, []int64{r.id}) {
		t.Fatalf("forgotten after the delete = %v, want [%d]", got, r.id)
	}
}

// flood presses press 80 times at once while the agent's handler of cmd
// holds every call until release: it returns the most calls the agent ever
// had in flight and how many presses were answered errBusy.
func flood(t *testing.T, fa *fakeAgent, cmd string, press func() error) (peak, busy int) {
	t.Helper()
	var cur, max atomic.Int32
	entered := make(chan struct{}, 200)
	release := make(chan struct{})
	h := func(json.RawMessage) (any, error) {
		n := cur.Add(1)
		for {
			m := max.Load()
			if n <= m || max.CompareAndSwap(m, n) {
				break
			}
		}
		entered <- struct{}{}
		<-release
		cur.Add(-1)
		return proto.ReadOnlyResult{}, nil
	}
	fa.on(cmd, h)
	var wg sync.WaitGroup
	var nbusy atomic.Int32
	for i := 0; i < 80; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := press(); errors.Is(err, errBusy) {
				nbusy.Add(1)
			}
		}()
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("no press reached the agent")
	}
	// Hold the first call until the other presses have been answered (or
	// the wait ends), so none of them arrives after it has finished.
	for end := time.Now().Add(5 * time.Second); nbusy.Load() < 79 && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond) // a press that would reach the agent has done so
	close(release)
	wg.Wait()
	return int(max.Load()), int(nbusy.Load())
}

// PC-2: 80 passwordless presses of "Kunci kembali" or "Start replika" on one
// server make one live agent call; the others get the busy answer; a press
// afterwards works.
func TestRelockAndStartFloodIsOneCall(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cmd   string
		press func(e *env, id int64) error
	}{
		{"relock", "mysql.setReadOnly", func(e *env, id int64) error { return e.r.Relock(context.Background(), id) }},
		{"start", "mysql.startReplica", func(e *env, id int64) error {
			_, err := e.r.StartReplica(context.Background(), id)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			_, topo := e.readyMaster("db-master")
			r := e.followingReplica(topo, "a")
			peak, busy := flood(t, r, tc.cmd, func() error { return tc.press(e, r.id) })
			if peak != 1 || busy != 79 {
				t.Fatalf("peak calls in flight = %d, busy answers = %d; want 1 and 79", peak, busy)
			}
			r.reply(tc.cmd, proto.ReadOnlyResult{})
			if err := tc.press(e, r.id); err != nil {
				t.Fatalf("a single press after the flood: %v", err)
			}
		})
	}
}

// PC-2 rest: a press whose client hangs up 50 ms later keeps its claim until
// the agent's call ends, so 80 such presses one after the other never have
// more than one call in flight at the agent. The three inventory readers
// (Refresh, resync/prepare and retry/prepare read through RefreshInventory)
// are covered by the one claim.
func TestHangUpDoesNotReleaseTheClaim(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cmd   string
		press func(ctx context.Context, e *env, id int64) error
	}{
		{"relock", "mysql.setReadOnly", func(ctx context.Context, e *env, id int64) error { return e.r.Relock(ctx, id) }},
		{"start", "mysql.startReplica", func(ctx context.Context, e *env, id int64) error {
			_, err := e.r.StartReplica(ctx, id)
			return err
		}},
		{"inventory", "mysql.inventory", func(ctx context.Context, e *env, id int64) error {
			_, err := e.r.RefreshInventory(ctx, id)
			return err
		}},
		{"connections", "mysql.connections", func(ctx context.Context, e *env, id int64) error {
			_, err := e.r.Connections(ctx, id)
			return err
		}},
		{"salvage list", "mysql.salvageList", func(ctx context.Context, e *env, id int64) error {
			_, err := e.r.SalvageList(ctx, id)
			return err
		}},
		{"salvage read", "mysql.salvageRead", func(ctx context.Context, e *env, id int64) error {
			_, err := e.r.SalvageRead(ctx, id, "20260101T000000Z-1.sql", 0)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			_, topo := e.readyMaster("db-master")
			r := e.followingReplica(topo, "a")
			r.mu.Lock()
			r.abandonOnCancel = true
			r.mu.Unlock()
			var cur, peak atomic.Int32
			r.on(tc.cmd, func(json.RawMessage) (any, error) {
				n := cur.Add(1)
				for {
					m := peak.Load()
					if n <= m || peak.CompareAndSwap(m, n) {
						break
					}
				}
				time.Sleep(120 * time.Millisecond)
				cur.Add(-1)
				return proto.ReadOnlyResult{}, nil
			})
			var wg sync.WaitGroup
			for i := 0; i < 80; i++ {
				ctx, cancel := context.WithCancel(context.Background())
				wg.Add(1)
				go func() {
					defer wg.Done()
					tc.press(ctx, e, r.id)
				}()
				time.Sleep(50 * time.Millisecond)
				cancel()
			}
			wg.Wait()
			time.Sleep(200 * time.Millisecond)
			if peak.Load() > 1 {
				t.Fatalf("calls in flight at the agent peaked at %d, want at most 1", peak.Load())
			}
			if peak.Load() == 0 {
				t.Fatal("no press reached the agent")
			}
		})
	}
}
