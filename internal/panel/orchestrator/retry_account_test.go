package orchestrator

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// addressWorld is a master that binds each account to the host it was made
// for, and a replica whose address (as the master sees it) can change.
type addressWorld struct {
	mu      sync.Mutex
	seen    string            // the replica's address as the master sees it
	hosts   map[string]string // account -> host
	user    string            // the replica's channel account
	differs string            // an account the master holds in another shape
	refuse  bool              // every login of a new account is refused
}

func scriptAddressWorld(m, r *fakeAgent) *addressWorld {
	w := &addressWorld{seen: "10.0.0.2", hosts: map[string]string{}}
	ok := func() bool { return w.hosts[w.user] == w.seen }
	status := func() proto.ReplicaStatus {
		if ok() {
			return proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes", SSLVerifyServerCert: true}
		}
		return proto.ReplicaStatus{IORunning: "Connecting", SQLRunning: "Yes", SSLVerifyServerCert: true,
			LastIOErrno: 1045, LastIOError: "Access denied"}
	}
	m.on("mysql.ensureReplicaAccount", func(raw json.RawMessage) (any, error) {
		var p proto.EnsureReplicaAccountParams
		json.Unmarshal(raw, &p)
		w.mu.Lock()
		defer w.mu.Unlock()
		if p.Name == w.differs {
			return nil, &proto.Error{Code: proto.CodeInternal, Message: proto.PhraseAccountDiffers}
		}
		w.hosts[p.Name] = p.Host
		return proto.EnsureReplicaAccountResult{Created: true}, nil
	})
	m.on("mysql.dropReplicaAccount", func(raw json.RawMessage) (any, error) {
		var p proto.DropReplicaAccountParams
		json.Unmarshal(raw, &p)
		w.mu.Lock()
		defer w.mu.Unlock()
		delete(w.hosts, p.Name)
		return proto.DropReplicaAccountResult{}, nil
	})
	r.on("mysql.testSourceLogin", func(raw json.RawMessage) (any, error) {
		var p proto.TestSourceLoginParams
		json.Unmarshal(raw, &p)
		w.mu.Lock()
		defer w.mu.Unlock()
		res := proto.TestSourceLoginResult{SeenHost: w.seen, LocalAddr: w.seen, ServerUUID: masterUUID}
		switch {
		case p.TestUser == "":
		case w.hosts[p.TestUser] == w.seen && !w.refuse:
			res.TestOK = true
		default:
			res.TestErrno, res.TestError = 1045, "Access denied"
		}
		return res, nil
	})
	r.on("mysql.status", func(json.RawMessage) (any, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		st := proto.MySQLStatus{Version: "8.4.3", Series: "8.4", ServerID: 77, ServerUUID: targetUUID}
		if w.user != "" {
			rs := status()
			st.Replica = &rs
		}
		return st, nil
	})
	r.on("mysql.configureReplication", func(raw json.RawMessage) (any, error) {
		var p proto.ReplicationSourceParams
		json.Unmarshal(raw, &p)
		w.mu.Lock()
		defer w.mu.Unlock()
		w.user = p.User
		return proto.ReplicaStatus{IORunning: "No", SQLRunning: "No"}, nil
	})
	r.on("mysql.setReplicationAccount", func(raw json.RawMessage) (any, error) {
		var p proto.SetReplicationAccountParams
		json.Unmarshal(raw, &p)
		w.mu.Lock()
		defer w.mu.Unlock()
		w.user = p.User
		return status(), nil
	})
	// As the agent: START REPLICA with a refused login answers an error.
	r.on("mysql.startReplica", func(json.RawMessage) (any, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		if !ok() {
			return nil, &proto.Error{Code: proto.CodeInternal, Message: "user replikasi ditolak master (1045)"}
		}
		return status(), nil
	})
	return w
}

func (w *addressWorld) set(f func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	f()
}

func (e *env) activeAccount(serverID int64) store.ReplicaAccount {
	e.t.Helper()
	acc, err := e.st.ActiveReplicaAccount(serverID)
	if err != nil {
		e.t.Fatal(err)
	}
	return acc
}

// failedCreateRig is a Buat replika that failed with its account "aktif":
// at Sambungkan replikasi (configure) or at Verifikasi.
func failedCreateRig(t *testing.T, atVerify bool) (*env, *fakeAgent, *addressWorld, string, store.ReplicaAccount) {
	e := newEnv(t)
	e.r.verifyIOWait = 100 * time.Millisecond // a refused receiver is waited for
	m, _ := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "dump")
	w := scriptAddressWorld(m, r)
	step := 7
	if atVerify {
		step = 8
		r.reply("mysql.waitSynced", proto.WaitSyncedResult{Status: proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "No",
			LastSQLErrno: 1146, LastSQLError: "Table 'a.x' doesn't exist"}})
	}
	broken := !atVerify
	configure := r.handlerFor("mysql.configureReplication")
	r.on("mysql.configureReplication", func(raw json.RawMessage) (any, error) {
		if broken {
			broken = false
			return nil, &proto.Error{Code: proto.CodeInternal, Message: "gagal sekali"}
		}
		return configure(raw)
	})
	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
		MasterServerID: m.id, TargetServerID: r.id, Databases: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	j, _ := e.waitJob(id, store.JobFailed)
	e.waitIdle(id)
	if j.CurrentStep != step {
		t.Fatalf("failed at step %d (%s), want %d", j.CurrentStep, j.Error, step)
	}
	r.reply("mysql.waitSynced", proto.WaitSyncedResult{Synced: true, Executed: masterGTID,
		Status: proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes"}})
	return e, r, w, id, e.activeAccount(r.id)
}

// TestRetryRenewsARefusedActiveAccount: Ulangi of a job whose account is
// already "aktif" makes a new proven account when the master refuses the
// stored one, whichever step it starts at; the old one goes only after that.
func TestRetryRenewsARefusedActiveAccount(t *testing.T) {
	cases := []struct {
		name     string
		atVerify bool
		differs  bool
		host     string
	}{
		{"address changed, from Sambungkan replikasi", false, false, "10.0.0.9"},
		{"address changed, from Verifikasi", true, false, "10.0.0.9"},
		{"account in another shape, from Sambungkan replikasi", false, true, "10.0.0.2"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, r, w, id, old := failedCreateRig(t, c.atVerify)
			w.set(func() {
				w.seen = c.host
				if c.differs {
					w.differs = old.Name
				}
			})
			copies := r.count("mysql.dumpFrom")
			if err := e.r.Retry(id, JobAck{}); err != nil {
				t.Fatal(err)
			}
			e.waitJob(id, store.JobSucceeded)
			acc := e.activeAccount(r.id)
			if acc.Name == old.Name || acc.Host != c.host {
				t.Fatalf("account = %+v, old %+v", acc, old)
			}
			w.set(func() {
				if w.user != acc.Name {
					t.Errorf("replica uses %s, want %s", w.user, acc.Name)
				}
				if _, there := w.hosts[old.Name]; there {
					t.Error("old account left on the master")
				}
			})
			if n := r.count("mysql.dumpFrom"); n != copies {
				t.Errorf("copied again: %d dumpFrom, had %d", n, copies)
			}
			if srv, err := e.st.GetServer(r.id); err != nil || srv.Address != c.host {
				t.Errorf("address = %q, %v", srv.Address, err)
			}
		})
	}
}

// TestRetryKeepsTheOldAccountUntilTheNewIsProven: when the new account
// cannot log in either, the old one stays and the job says P572.
func TestRetryKeepsTheOldAccountUntilTheNewIsProven(t *testing.T) {
	for _, atVerify := range []bool{false, true} {
		e, r, w, id, old := failedCreateRig(t, atVerify)
		w.set(func() { w.seen, w.refuse = "10.0.0.9", true })
		if err := e.r.Retry(id, JobAck{}); err != nil {
			t.Fatal(err)
		}
		e.waitFor("the retry to fail", func() bool {
			j, _, err := e.st.GetJob(id)
			return err == nil && j.Status == store.JobFailed && strings.Contains(j.Error, "belum bisa dipakai di master")
		})
		e.waitIdle(id)
		if acc := e.activeAccount(r.id); acc.Name != old.Name {
			t.Fatalf("atVerify %v: active account = %+v, want the old one", atVerify, acc)
		}
		w.set(func() {
			if _, there := w.hosts[old.Name]; !there {
				t.Errorf("atVerify %v: old account dropped before the new one was proven", atVerify)
			}
		})
	}
}
