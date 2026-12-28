package orchestrator

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// p431For is a warning as the agent words P431 for cmd (spec section 9, the
// first form).
func p431For(cmd string) string {
	return "server ini dikunci baca-saja penuh sebelum " + cmd + " (sebelumnya read_only=OFF, super_read_only=OFF; juga " +
		"sesudah MySQL dinyalakan ulang). Akun MySQL dengan hak SUPER tidak lagi bisa menulis di server ini, seperti " +
		"seharusnya di replika"
}

// p433Warning is P433's OK form after a restart that came up writable.
const p433Warning = "MySQL di server ini menyala bisa ditulis (read_only=OFF, super_read_only=OFF) walau nilai baca-saja " +
	"sudah disimpan, jadi ada pengaturan MySQL yang menimpanya (misalnya read_only=OFF di baris perintah mysqld atau di " +
	"berkas konfigurasi yang dibaca sesudahnya). Agent menguncinya lagi 120 ms sesudah MySQL siap. Hapus pengaturan itu " +
	"agar server ini menyala baca-saja."

// warnLabelled is how the job log and the control notices show an agent's
// warning of server.
func warnLabelled(server, warning string) string {
	return "Pesan dari agent " + server + " (bukan dari panel): " + warning
}

// runCreate runs a Buat replika onto a fresh target whose agent is scripted
// by script, to its end, and returns the job log and the target's agent.
func runCreate(t *testing.T, method string, script func(r *fakeAgent)) (string, *fakeAgent) {
	t.Helper()
	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", method)
	script(r)
	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
		MasterServerID: m.id, TargetServerID: r.id, Databases: []string{"a"}})
	if err != nil {
		t.Fatalf("StartCreateReplica: %v", err)
	}
	if method == "clone" {
		e.waitJob(id, store.JobWaiting)
	}
	if method == "clone" {
		if err := approveShown(e.r, id, JobAck{Confirmed: true}); err != nil {
			t.Fatalf("Approve: %v", err)
		}
	}
	e.waitJob(id, store.JobSucceeded)
	return e.jobLog(id), r
}

// TestJobLogShowsP431 (spec 5.2a step 4, R240): the agent's OK answer of each
// of the eight commands that carry P431 reaches the job log, with the agent
// label, once for every time the command was sent; an empty warning writes
// nothing. No flow sends a command more or fewer for it.
func TestJobLogShowsP431(t *testing.T) {
	status := func(w string) any {
		return proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes", SSLVerifyServerCert: true, Warning: w}
	}
	replicaWith := func(cmd string, answer func(warning string) any) func(string) func(*fakeAgent) {
		return func(warning string) func(*fakeAgent) {
			return func(r *fakeAgent) {
				r.reply(cmd, answer(warning))
				if cmd == "mysql.configureReplication" {
					r.reply("mysql.startReplica", status(""))
				}
			}
		}
	}
	cases := []struct {
		cmd    string
		method string
		script func(warning string) func(*fakeAgent)
	}{
		{"mysql.configureReplication", "dump", replicaWith("mysql.configureReplication", func(w string) any {
			return proto.ReplicaStatus{IORunning: "No", SQLRunning: "No", Warning: w}
		})},
		{"mysql.startReplica", "dump", replicaWith("mysql.startReplica", status)},
		{"mysql.restart", "dump", replicaWith("mysql.restart", func(w string) any {
			return proto.RestartResult{TookMs: 5, Warning: w}
		})},
		{"mysql.resetReplica", "dump", func(w string) func(*fakeAgent) {
			return func(r *fakeAgent) {
				// A target that kept a source from an earlier attempt.
				r.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Series: "8.4", ServerID: 77, ServerUUID: targetUUID,
					Replica: &proto.ReplicaStatus{SourceHost: "10.0.0.1"}})
				r.reply("mysql.resetReplica", proto.WarningResult{Warning: w})
			}
		}},
		{"mysql.dumpFrom", "dump", func(w string) func(*fakeAgent) {
			return func(r *fakeAgent) {
				r.job("mysql.dumpFrom", func(j *jobs.Job, _ json.RawMessage) (any, error) {
					return proto.SnapshotResult{Method: "dump", Bytes: 300, GTIDExecuted: masterGTID, Warning: w}, nil
				})
			}
		}},
		{"mysql.cloneFrom", "clone", func(w string) func(*fakeAgent) {
			return func(r *fakeAgent) {
				r.job("mysql.cloneFrom", func(j *jobs.Job, _ json.RawMessage) (any, error) {
					return proto.SnapshotResult{Method: "clone", Bytes: 300, GTIDExecuted: masterGTID, Warning: w}, nil
				})
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.cmd, func(t *testing.T) {
			warning := p431For(strings.TrimPrefix(c.cmd, "mysql."))
			log, r := runCreate(t, c.method, c.script(warning))
			sent := r.count(c.cmd)
			if sent == 0 {
				t.Fatalf("the flow never sent %s; commands %v", c.cmd, r.cmds(0))
			}
			if got := strings.Count(log, warnLabelled("replica1", warning)); got != sent {
				t.Errorf("the job log shows the warning of %s %d times, want %d (once for each send):\n%s", c.cmd, got, sent, log)
			}
			log, _ = runCreate(t, c.method, c.script(""))
			if strings.Contains(log, "bukan dari panel") {
				t.Errorf("an empty warning of %s wrote a line:\n%s", c.cmd, log)
			}
		})
	}

	t.Run("mysql.startUntil", func(t *testing.T) {
		warning := p431For("startUntil")
		for _, w := range []string{warning, ""} {
			e := newEnv(t)
			_, topo := e.readyMaster("db-master")
			r := e.followingReplica(topo, "a")
			r.reply("mysql.startUntil", proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "No", Warning: w})
			id, err := e.r.StartAddDatabases(context.Background(), r.id, []string{"b"})
			if err != nil {
				t.Fatalf("StartAddDatabases: %v", err)
			}
			e.waitJob(id, store.JobSucceeded)
			log := e.jobLog(id)
			if got, want := strings.Count(log, warnLabelled("replica1", warning)), map[bool]int{true: 1, false: 0}[w != ""]; got != want {
				t.Errorf("warning %q: the job log shows it %d times, want %d:\n%s", w, got, want, log)
			}
		}
	})

	t.Run("mysql.releaseRole", func(t *testing.T) {
		// A canceled Buat replika releases the role it pinned.
		warning := p431For("releaseRole")
		for _, w := range []string{warning, ""} {
			e := newEnv(t)
			m, _ := e.readyMaster("db-master")
			r := e.replicaAgent("replica1", "clone")
			r.reply("mysql.releaseRole", proto.WarningResult{Warning: w})
			id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{MasterServerID: m.id, TargetServerID: r.id})
			if err != nil {
				t.Fatal(err)
			}
			e.waitJob(id, store.JobWaiting)
			if err := e.r.Cancel(id); err != nil {
				t.Fatalf("Cancel: %v", err)
			}
			e.waitJob(id, store.JobCanceled)
			log := e.jobLog(id)
			if r.count("mysql.releaseRole") != 1 {
				t.Fatalf("a canceled job sent releaseRole %d times; commands %v", r.count("mysql.releaseRole"), r.cmds(0))
			}
			if got, want := strings.Count(log, warnLabelled("replica1", warning)), map[bool]int{true: 1, false: 0}[w != ""]; got != want {
				t.Errorf("warning %q: the job log shows it %d times, want %d:\n%s", w, got, want, log)
			}
		}
	})
}

// TestJobLogShowsP433 (spec 5.2b step 4, R240): mysql.restart's OK answer
// with P433's warning reaches the job log of both flows that restart MySQL
// (Buat replika, Siapkan master), labelled as the agent's words.
func TestJobLogShowsP433(t *testing.T) {
	t.Run("create replica", func(t *testing.T) {
		log, _ := runCreate(t, "dump", func(r *fakeAgent) {
			r.reply("mysql.restart", proto.RestartResult{TookMs: 120, Warning: p433Warning})
		})
		if got := strings.Count(log, warnLabelled("replica1", p433Warning)); got != 1 {
			t.Errorf("the job log shows P433 %d times, want 1:\n%s", got, log)
		}
	})
	t.Run("prepare master", func(t *testing.T) {
		e := newEnv(t)
		fa := e.connectedMaster("db-master")
		var restarted atomic.Bool
		scriptNeedsRestart(fa, &restarted)
		fa.on("mysql.restart", func(json.RawMessage) (any, error) {
			restarted.Store(true)
			return proto.RestartResult{TookMs: 120, Warning: p433Warning}, nil
		})
		id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
		if err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, store.JobWaiting)
		if err := approveShown(e.r, id, JobAck{Confirmed: true}); err != nil {
			t.Fatalf("Approve: %v", err)
		}
		e.waitJob(id, store.JobSucceeded)
		if got := strings.Count(e.jobLog(id), warnLabelled("db-master", p433Warning)); got != 1 {
			t.Errorf("the job log shows P433 %d times, want 1:\n%s", got, e.jobLog(id))
		}
	})
}

// TestControlWarningsShown: the controls that run no job (Start replika,
// Lepas replika) keep the agent's warning to show it on the page they return
// to, once, labelled; a flow without a warning leaves nothing.
func TestControlWarningsShown(t *testing.T) {
	e := newEnv(t)
	_, topo := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "dump")
	if _, err := e.st.AddReplica(topo.ID, r.id, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetReplicaState(r.id, store.ReplicaReady, ""); err != nil {
		t.Fatal(err)
	}
	startWarn, resetWarn, releaseWarn := p431For("startReplica"), p431For("resetReplica"), p431For("releaseRole")
	r.reply("mysql.startReplica", proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes", SSLVerifyServerCert: true, Warning: startWarn})
	r.reply("mysql.resetReplica", proto.WarningResult{Warning: resetWarn})
	r.reply("mysql.releaseRole", proto.WarningResult{Warning: releaseWarn})

	if got := e.r.TakeControlWarning(r.id); got != "" {
		t.Fatalf("a warning before any control: %q", got)
	}
	if _, err := e.r.StartReplica(context.Background(), r.id); err != nil {
		t.Fatal(err)
	}
	if got, want := e.r.TakeControlWarning(r.id), warnLabelled("replica1", startWarn); got != want {
		t.Errorf("after Start replika: %q, want %q", got, want)
	}
	if got := e.r.TakeControlWarning(r.id); got != "" {
		t.Errorf("a warning is shown twice: %q", got)
	}
	if _, err := e.r.DetachReplica(context.Background(), r.id); err != nil {
		t.Fatal(err)
	}
	want := warnLabelled("replica1", resetWarn) + " " + warnLabelled("replica1", releaseWarn)
	if got := e.r.TakeControlWarning(r.id); got != want {
		t.Errorf("after Lepas replika: %q, want %q", got, want)
	}
	// Without a warning nothing is kept.
	r.reply("mysql.startReplica", proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes", SSLVerifyServerCert: true})
	if _, err := e.r.StartReplica(context.Background(), r.id); err == nil {
		// The server is no replica any more after the detach above.
		t.Fatal("Start replika after Lepas replika succeeded")
	}
	if got := e.r.TakeControlWarning(r.id); got != "" {
		t.Errorf("a refused control left a warning: %q", got)
	}
}

// TestDeleteServerKeepsReleaseWarning (R240): the warning of releaseRole
// before a delete is kept, labelled, for the page the delete returns to; the
// server itself is gone.
func TestDeleteServerKeepsReleaseWarning(t *testing.T) {
	e := newEnv(t)
	fa := e.agent("spare", "10.0.0.9:7000")
	warning := p431For("releaseRole")
	fa.reply("mysql.releaseRole", proto.WarningResult{Warning: warning})
	if err := e.r.DeleteServer(context.Background(), fa.id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.GetServer(fa.id); err == nil {
		t.Fatal("the server is still there")
	}
	if got, want := e.r.TakeControlWarning(fa.id), warnLabelled("spare", warning); got != want {
		t.Errorf("warning after Hapus server = %q, want %q", got, want)
	}
	if got := e.r.TakeControlWarning(fa.id); got != "" {
		t.Errorf("shown twice: %q", got)
	}
}

// TestControlWarningCensorsQuotes (R242): the kept warning goes through the
// same censor as the job log.
func TestControlWarningCensorsQuotes(t *testing.T) {
	e := newEnv(t)
	fa := e.agent("spare", "10.0.0.9:7000")
	fa.reply("mysql.releaseRole", proto.WarningResult{Warning: "gagal karena 'rahasia-123' tidak sah"})
	if err := e.r.DeleteServer(context.Background(), fa.id); err != nil {
		t.Fatal(err)
	}
	if got := e.r.TakeControlWarning(fa.id); strings.Contains(got, "rahasia-123") || !strings.Contains(got, "bukan dari panel") {
		t.Errorf("warning = %q, want the quoted literal censored and the label kept", got)
	}
}
