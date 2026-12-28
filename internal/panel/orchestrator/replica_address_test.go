package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// accountAt gives fa an "aktif" account of the rig's topology at host, as an
// earlier job made it.
func (g *promoteRig) accountAt(fa *fakeAgent, host string) store.ReplicaAccount {
	t := g.e.t
	t.Helper()
	enc, err := g.e.box.Seal([]byte("OldAccountPassword012345"))
	if err != nil {
		t.Fatal(err)
	}
	acc, err := g.e.st.AddReplicaAccount(store.ReplicaAccount{TopologyID: g.topo.ID, ServerID: fa.id, ServerName: fa.name,
		Name: fmt.Sprintf("dbpanel_r%d_%08d", fa.id, len(g.accountRows(fa))), Host: host, PasswordEnc: enc, CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.e.st.ActivateReplicaAccount(acc.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	return acc
}

func (g *promoteRig) accountRows(fa *fakeAgent) []store.ReplicaAccount {
	return g.e.accounts(g.topo.ID, fa.id)
}

func (g *promoteRig) activeAccount(fa *fakeAgent) store.ReplicaAccount {
	g.e.t.Helper()
	acc, err := g.e.st.ActiveReplicaAccount(fa.id)
	if err != nil {
		g.e.t.Fatal(err)
	}
	return acc
}

// swapped makes c the master in the panel's data and b a replica waiting to
// be repointed to it.
func (g *promoteRig) swapped() store.Topology {
	t := g.e.t
	t.Helper()
	if err := g.e.st.SwapMaster(g.topo.ID, g.m.id, g.c.id, "10.0.0.2", 3306, "job:test", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := g.e.st.SetReplicaState(g.b.id, store.ReplicaNeedsRepoint, ""); err != nil {
		t.Fatal(err)
	}
	topo, err := g.e.st.GetTopology(g.topo.ID)
	if err != nil {
		t.Fatal(err)
	}
	return topo
}

func (g *promoteRig) promoteParams() PromoteParams {
	return PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id}
}

// emergency takes the master away, so that a promote of c is an emergency one.
func (g *promoteRig) emergency() PromoteParams {
	g.offline(g.m)
	for _, fa := range []*fakeAgent{g.c, g.b, g.d} {
		fa.reply("mysql.probeSource", proto.ProbeSourceResult{Reachable: false, Err: "connection refused", Host: "10.0.0.1", Port: 3306})
	}
	p := g.promoteParams()
	p.OldMasterDeadAck = true
	return p
}

var accountCommands = []string{"mysql.ensureReplicaAccount", "mysql.dropReplicaAccount", "mysql.testSourceLogin",
	"mysql.setReplicationAccount"}

func TestPromoteOpensBeforeAnyAccountWork(t *testing.T) {
	for _, mode := range []string{proto.PromotePlanned, proto.PromoteEmergency} {
		t.Run(mode, func(t *testing.T) {
			g := newPromoteRig(t)
			e := g.e
			g.c.fail("mysql.ensureReplicaAccount", "akses ditolak")
			g.c.fail("mysql.dropReplicaAccount", "akses ditolak")
			p := g.promoteParams()
			if mode == proto.PromoteEmergency {
				p = g.emergency()
			}
			id, err := e.r.StartPromote(context.Background(), p)
			if err != nil {
				t.Fatal(err)
			}
			e.waitJob(id, store.JobPartial)
			e.waitIdle(id)
			e.seqMu.Lock()
			seq := slices.Clone(e.seq)
			e.seqMu.Unlock()
			promoted := slices.Index(seq, "cand mysql.promote")
			if promoted < 0 {
				t.Fatalf("no promote: %v", seq)
			}
			for _, s := range seq[:promoted] {
				_, cmd, _ := strings.Cut(s, " ")
				if slices.Contains(accountCommands, cmd) {
					t.Errorf("%s before the new master was opened", s)
				}
			}
			topo, err := e.st.GetTopology(g.topo.ID)
			if err != nil || topo.MasterServerID != g.c.id {
				t.Fatalf("master = %+v, %v, want the candidate", topo, err)
			}
			for _, fa := range []*fakeAgent{g.b, g.d} {
				rep := e.replica(fa.id)
				want := fmt.Sprintf("Replika %s belum mengikuti master baru cand: akun replikasinya belum bisa dipakai (", fa.name)
				if rep.State != store.ReplicaNeedsRepoint || !strings.HasPrefix(rep.LastError, want) ||
					!strings.HasSuffix(rep.LastError, "Master baru sudah berjalan. Buka halaman replika itu dan tekan Arahkan sekarang.") {
					t.Errorf("%s = %s %q", fa.name, rep.State, rep.LastError)
				}
				if n := fa.count("mysql.repoint"); n != 0 {
					t.Errorf("%s repointed %d times without an account", fa.name, n)
				}
			}
		})
	}
}

func TestRepointOrderPerReplica(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	// b fails: d is still repointed.
	g.b.fail("mysql.repoint", "gagal")
	id, err := e.r.StartPromote(context.Background(), g.promoteParams())
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobPartial)
	e.waitIdle(id)
	e.seqMu.Lock()
	seq := slices.Clone(e.seq)
	e.seqMu.Unlock()
	for _, fa := range []*fakeAgent{g.b, g.d} {
		acc := g.activeAccount(fa)
		from := slices.Index(seq, fa.name+" mysql.testSourceLogin")
		if from < 0 {
			t.Fatalf("no login test of %s: %v", fa.name, seq)
		}
		var got []string
		for _, s := range seq[from:] {
			who, cmd, _ := strings.Cut(s, " ")
			if (who == fa.name && (cmd == "mysql.testSourceLogin" || cmd == "mysql.repoint")) || s == "cand mysql.ensureReplicaAccount" {
				got = append(got, cmd)
			}
			if who == fa.name && cmd == "mysql.repoint" {
				break
			}
		}
		wantCmds(t, fa.name, got, []string{"mysql.testSourceLogin", "mysql.ensureReplicaAccount", "mysql.testSourceLogin", "mysql.repoint"})
		var rp proto.RepointParams
		fa.params("mysql.repoint", &rp)
		if rp.NewMaster.User != replUser || rp.ReplUser != acc.Name || rp.ReplPassword == "" || !rp.Verify || !rp.NewMaster.Verify {
			t.Fatalf("%s repoint params = %+v, account %s", fa.name, rp, acc.Name)
		}
	}
	if st := e.replica(g.d.id); st.State != store.ReplicaReady || !st.TLSVerified {
		t.Fatalf("d = %+v", st)
	}
}

func TestRepointCreatesMissingAccountsOnPartialMaster(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id, err := e.r.StartPromote(context.Background(), g.promoteParams())
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	for _, fa := range []*fakeAgent{g.b, g.d} {
		if rep := e.replica(fa.id); rep.State != store.ReplicaReady {
			t.Fatalf("%s = %+v", fa.name, rep)
		}
		if acc := g.activeAccount(fa); acc.EnsuredOn != g.c.id {
			t.Fatalf("%s account = %+v", fa.name, acc)
		}
	}
}

func TestRepointAfterAddressChangeMakesNewAccountOnNewMaster(t *testing.T) {
	for _, path := range []string{"promote", "RepointNow", "OnOnline"} {
		t.Run(path, func(t *testing.T) {
			g := newPromoteRig(t)
			e := g.e
			old := g.accountAt(g.b, "10.0.0.5")
			if err := e.st.SetServerAddress(g.b.id, "10.0.0.5"); err != nil {
				t.Fatal(err)
			}
			scriptLink(g.b, "10.0.0.9", targetUUID)
			e.seqMu.Lock()
			e.seq = nil
			e.seqMu.Unlock()
			switch path {
			case "promote":
				id, err := e.r.StartPromote(context.Background(), g.promoteParams())
				if err != nil {
					t.Fatal(err)
				}
				e.waitJob(id, store.JobSucceeded)
			case "RepointNow":
				g.swapped()
				if err := e.r.RepointNow(context.Background(), g.b.id); err != nil {
					t.Fatal(err)
				}
			case "OnOnline":
				// b is away when the promote repoints, and comes back.
				g.offlineAtLock(g.b)
				p := g.promoteParams()
				p.AcceptUnreachable = []int64{g.b.id}
				id, err := e.r.StartPromote(context.Background(), p)
				if err != nil {
					t.Fatal(err)
				}
				e.waitJob(id, store.JobSucceeded)
				g.b.attach()
				e.r.OnOnline(g.b.id)
			}
			e.waitFor("old account dropped", func() bool {
				rows := g.accountRows(g.b)
				i := slices.IndexFunc(rows, func(a store.ReplicaAccount) bool { return a.ID == old.ID })
				return i >= 0 && rows[i].State == store.AccountDrop
			})
			acc := g.activeAccount(g.b)
			if acc.ID == old.ID || acc.Host != "10.0.0.9" || acc.EnsuredOn != g.c.id {
				t.Fatalf("new account = %+v", acc)
			}
			if srv, err := e.st.GetServer(g.b.id); err != nil || srv.Address != "10.0.0.9" {
				t.Fatalf("address = %q, %v", srv.Address, err)
			}
			e.seqMu.Lock()
			defer e.seqMu.Unlock()
			install := slices.Index(e.seq, "rep-b mysql.tlsInstall")
			login := slices.Index(e.seq, "rep-b mysql.testSourceLogin")
			ensure := -1
			if login >= 0 {
				ensure = slices.Index(e.seq[login:], "cand mysql.ensureReplicaAccount") + login
			}
			if install < 0 || ensure < login || install > ensure {
				t.Fatalf("certificate (%d) not before the new account (%d): %v", install, ensure, e.seq)
			}
		})
	}
}

func TestNewAccountActiveBeforeRepoint(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	var seen []string
	g.b.on("mysql.repoint", func(raw json.RawMessage) (any, error) {
		var p proto.RepointParams
		json.Unmarshal(raw, &p)
		for _, a := range g.accountRows(g.b) {
			if a.Name == p.ReplUser {
				seen = append(seen, a.State)
			}
		}
		return proto.RepointResult{IORunning: true, SSLVerifyServerCert: true}, nil
	})
	// The repoint takes effect, its answer is lost.
	g.b.mu.Lock()
	g.b.dropReply = map[string]bool{"mysql.repoint": true}
	g.b.mu.Unlock()
	id, err := e.r.StartPromote(context.Background(), g.promoteParams())
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobPartial)
	e.waitIdle(id)
	if !slices.Equal(seen, []string{store.AccountActive}) {
		t.Fatalf("account state when the repoint arrived = %v", seen)
	}
	name := g.activeAccount(g.b).Name
	// A restarted panel pays what is owed.
	e.r.Resume(context.Background())
	e.r.payAccountDebts(context.Background(), g.topo.ID)
	for _, p := range g.c.allParams("mysql.dropReplicaAccount") {
		if strings.Contains(p, name) {
			t.Fatalf("the account a replica may use was dropped: %s", p)
		}
	}
	g.b.mu.Lock()
	g.b.dropReply = nil
	g.b.mu.Unlock()
	if err := e.r.Retry(id, JobAck{}); err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	var rp proto.RepointParams
	g.b.params("mysql.repoint", &rp)
	if rp.ReplUser != name || g.activeAccount(g.b).Name != name {
		t.Fatalf("next attempt used %s, want %s", rp.ReplUser, name)
	}
}

// TestNewAccountActiveBeforeSetAccount: the same for the account change
// that finishes a lost repoint, and for a cancel while it is in flight.
func TestNewAccountActiveBeforeSetAccount(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	var id string
	var states []string
	var canceled error
	g.b.fail("mysql.repoint", "master baru 10.0.0.2:3306 adalah sumber yang sudah dipin; tidak ada yang diarahkan ulang")
	g.b.on("mysql.setReplicationAccount", func(raw json.RawMessage) (any, error) {
		var p proto.SetReplicationAccountParams
		json.Unmarshal(raw, &p)
		for _, a := range g.accountRows(g.b) {
			if a.Name == p.User {
				states = append(states, a.State)
			}
		}
		if len(states) == 1 {
			canceled = e.r.Cancel(id)
		}
		return proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes", SSLVerifyServerCert: true}, nil
	})
	g.b.mu.Lock()
	g.b.dropReply = map[string]bool{"mysql.setReplicationAccount": true}
	g.b.mu.Unlock()
	started := make(chan struct{})
	g.d.on("mysql.repoint", func(json.RawMessage) (any, error) { return proto.RepointResult{IORunning: true}, nil })
	g.c.on("mysql.waitSynced", func(json.RawMessage) (any, error) {
		<-started
		return proto.WaitSyncedResult{Synced: true, Executed: masterGTID,
			Status: proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes"}}, nil
	})
	var err error
	id, err = e.r.StartPromote(context.Background(), g.promoteParams())
	close(started)
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobPartial)
	e.waitIdle(id)
	if !slices.Equal(states, []string{store.AccountActive}) {
		t.Fatalf("account state when the change arrived = %v", states)
	}
	if canceled == nil {
		t.Fatal("a promote past the point was canceled")
	}
	name := g.activeAccount(g.b).Name
	// What a failed or canceled job runs on its account, and a pass.
	j, _, err := e.st.GetJob(id)
	if err != nil {
		t.Fatal(err)
	}
	e.r.dropStoredJobAccount(j)
	e.r.payAccountDebts(context.Background(), g.topo.ID)
	for _, p := range g.c.allParams("mysql.dropReplicaAccount") {
		if strings.Contains(p, name) {
			t.Fatalf("the account a replica may use was dropped: %s", p)
		}
	}
	if g.activeAccount(g.b).Name != name {
		t.Fatal("another account is active")
	}
}

func TestFollowReplicaAddress(t *testing.T) {
	const oldIP, newIP = "10.0.0.5", "10.0.0.9"
	type got struct {
		address string
		certs   int
		audit   string
		lines   string
		err     error
	}
	run := func(t *testing.T, address string, setup func(g *promoteRig)) (got, *promoteRig) {
		g := newPromoteRig(t)
		if err := g.e.st.SetServerAddress(g.b.id, address); err != nil {
			t.Fatal(err)
		}
		if setup != nil {
			setup(g)
		}
		var o got
		o.err = g.e.r.followReplicaAddress(context.Background(), g.b.id, oldIP, newIP, actor{User: "admin"},
			func(_, format string, args ...any) { o.lines += fmt.Sprintf(format, args...) + "\n" })
		srv, err := g.e.st.GetServer(g.b.id)
		if err != nil {
			t.Fatal(err)
		}
		o.address, o.certs = srv.Address, g.b.count("mysql.tlsInstall")
		entries, err := g.e.st.ListAudit(g.b.id, time.Time{}, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range entries {
			if a.Action == "server_address_change" {
				o.audit += a.Username + " " + a.DetailJSON
			}
		}
		return o, g
	}
	t.Run("old address is followed", func(t *testing.T) {
		o, g := run(t, oldIP, nil)
		if o.err != nil || o.address != newIP || o.certs != 1 {
			t.Fatalf("got %+v", o)
		}
		if !strings.Contains(o.audit, oldIP) || !strings.Contains(o.audit, newIP) || !strings.HasPrefix(o.audit, "admin ") {
			t.Fatalf("audit = %q", o.audit)
		}
		rec, err := g.e.st.GetServerTLS(g.b.id)
		if err != nil || !CertNamesHost(rec.Hosts, newIP) {
			t.Fatalf("certificate names %v, %v", rec.Hosts, err)
		}
		// Again: nothing is owed.
		if err := g.e.r.followReplicaAddress(context.Background(), g.b.id, oldIP, newIP, actor{}, func(string, string, ...any) {}); err != nil ||
			g.b.count("mysql.tlsInstall") != 1 {
			t.Fatalf("second time: %v, %d installs", err, g.b.count("mysql.tlsInstall"))
		}
	})
	for _, address := range []string{"db-b.rs.local", "192.168.1.7"} {
		t.Run("kept "+address, func(t *testing.T) {
			o, _ := run(t, address, nil)
			want := "Alamat " + address + " yang tercatat di panel untuk server rep-b tidak diubah karena berupa nama atau berbeda " +
				"dari alamat yang dilihat master. Pastikan alamat itu masih menuju server ini; bila tidak, klik Pasang ulang agent " +
				"supaya panel membaca alamatnya lagi, lalu jalankan Pasang sertifikat MySQL di halaman server itu.\n"
			if o.err != nil || o.address != address || o.certs != 0 || o.lines != want || o.audit != "" {
				t.Fatalf("got %+v", o)
			}
		})
	}
	t.Run("certificate fails", func(t *testing.T) {
		o, g := run(t, oldIP, func(g *promoteRig) { g.b.fail("mysql.tlsInstall", "disk penuh") })
		if o.err == nil || o.address != oldIP || o.audit != "" {
			t.Fatalf("got %+v", o)
		}
		g.accountAt(g.b, oldIP)
		scriptLink(g.b, newIP, targetUUID)
		topo := g.swapped()
		if _, err := g.e.r.prepareReplicaLink(context.Background(), g.e.r.directCallInto, topo, g.e.replica(g.b.id),
			reasonPromote, actor{}); err == nil {
			t.Fatal("linked without its certificate")
		}
		if n := g.c.count("mysql.ensureReplicaAccount"); n != 0 || len(g.accountRows(g.b)) != 1 {
			t.Fatalf("an account was made: %d, %+v", n, g.accountRows(g.b))
		}
		// The next attempt does everything again.
		installs := g.b.count("mysql.tlsInstall")
		g.b.scriptTLS()
		acc, err := g.e.r.prepareReplicaLink(context.Background(), g.e.r.directCallInto, topo, g.e.replica(g.b.id),
			reasonPromote, actor{})
		if err != nil || acc.Host != newIP || acc.State != store.AccountActive || g.b.count("mysql.tlsInstall") != installs+1 {
			t.Fatalf("next attempt: %+v, %v", acc, err)
		}
	})
	t.Run("store error", func(t *testing.T) {
		g := newPromoteRig(t)
		err := g.e.r.followReplicaAddress(context.Background(), 9999, oldIP, newIP, actor{}, func(string, string, ...any) {})
		if err == nil || g.b.count("mysql.tlsRequest") != 0 {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestRepointAnswerLost(t *testing.T) {
	const pinned = "master baru 10.0.0.2:3306 adalah sumber yang sudah dipin; tidak ada yang diarahkan ulang"
	setup := func(t *testing.T) *promoteRig {
		g := newPromoteRig(t)
		g.swapped()
		g.b.mu.Lock()
		g.b.dropReply = map[string]bool{"mysql.repoint": true}
		g.b.mu.Unlock()
		if err := g.e.r.RepointNow(context.Background(), g.b.id); err == nil {
			t.Fatal("lost answer reported as success")
		}
		if rep := g.e.replica(g.b.id); rep.State != store.ReplicaNeedsRepoint {
			t.Fatalf("after the lost answer: %+v", rep)
		}
		g.b.mu.Lock()
		g.b.dropReply = nil
		g.b.mu.Unlock()
		g.b.fail("mysql.repoint", pinned)
		return g
	}
	// channel answers as the agent does for a replica pinned to the new
	// master whose channel follows source ("" for no channel).
	channel := func(g *promoteRig, source string) {
		st := proto.MySQLStatus{}
		if source != "" {
			st.Replica = &proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes", SourceHost: source, SourcePort: 3306,
				SSLVerifyServerCert: true}
		}
		g.b.reply("mysql.status", st)
		g.b.on("mysql.setReplicationAccount", func(json.RawMessage) (any, error) {
			switch source {
			case "":
				return nil, &commands.ParamError{Msg: proto.PhraseNoChannel +
					", jadi akunnya tidak bisa diganti; tidak ada yang diubah. Dari panel, jalankan Resync ulang"}
			case "10.0.0.2":
				return *st.Replica, nil
			}
			return nil, &commands.ParamError{Msg: "replikasi di server ini mengikuti " + source + ":3306, " +
				proto.PhraseOtherSource + " (10.0.0.2:3306); akunnya tidak diganti dan tidak ada yang diubah. Dari panel, " +
				"jalankan Resync ulang"}
		})
	}
	t.Run("finishes with the account", func(t *testing.T) {
		g := setup(t)
		channel(g, "10.0.0.2")
		name := g.activeAccount(g.b).Name
		if err := g.e.r.RepointNow(context.Background(), g.b.id); err != nil {
			t.Fatal(err)
		}
		var p proto.SetReplicationAccountParams
		g.b.params("mysql.setReplicationAccount", &p)
		if p.User != name || p.Password == "" || p.SSLCA != fakeCAPath {
			t.Fatalf("setReplicationAccount = %+v", p)
		}
		if rep := g.e.replica(g.b.id); rep.State != store.ReplicaReady || !rep.TLSVerified {
			t.Fatalf("replica = %+v", rep)
		}
	})
	// A repoint that answered NeedsRebuild and was lost: the pin moved, the
	// channel is on the old source (or gone).
	for source, phrase := range map[string]string{"": proto.PhraseNoChannel, "10.0.0.1": proto.PhraseOtherSource} {
		t.Run("only the pin moved: "+phrase, func(t *testing.T) {
			g := setup(t)
			channel(g, source)
			err := g.e.r.RepointNow(context.Background(), g.b.id)
			shown, ok := errors.AsType[*RepointShown](err)
			if !ok || !strings.HasPrefix(shown.Msg, "Replika rep-b tidak bisa diarahkan ulang dan ditandai Gagal. ") ||
				!strings.Contains(shown.Msg, phrase) {
				t.Fatalf("err = %v", err)
			}
			if rep := g.e.replica(g.b.id); rep.State != store.ReplicaFailed || !strings.Contains(rep.LastError, phrase) {
				t.Fatalf("replica = %+v", rep)
			}
			// Resync ulang takes the row (b's agent is taken away so that no
			// job starts: the refusal is then not about the row's state).
			g.b.detach()
			if _, err := g.e.r.StartResync(context.Background(), ResyncParams{ServerID: g.b.id}); err != nil &&
				strings.Contains(err.Error(), "Resync ulang hanya bisa") {
				t.Fatalf("StartResync: %v", err)
			}
		})
	}
}

// promotedWithout promotes c while away is gone at its repoint.
func (g *promoteRig) promotedWithout(away *fakeAgent) {
	t := g.e.t
	t.Helper()
	g.offlineAtLock(away)
	p := g.promoteParams()
	p.AcceptUnreachable = []int64{away.id}
	id, err := g.e.r.StartPromote(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	g.e.waitJob(id, store.JobSucceeded)
	g.e.waitIdle(id)
}

// TestRepointMasterAgentOffline: the replica is online, the new master's
// agent is not. The row names the master's agent, and the repoint is tried
// again when that agent connects.
func TestRepointMasterAgentOffline(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	g.promotedWithout(g.b)
	g.c.detach()
	g.b.attach()
	want := "Replika rep-b belum mengikuti master baru cand: akun replikasinya belum bisa dipakai (agent di master cand " +
		"tidak tersambung; panel mencobanya lagi saat agent itu tersambung). Master baru sudah berjalan. Buka halaman " +
		"replika itu dan tekan Arahkan sekarang."
	err := e.r.RepointNow(context.Background(), g.b.id)
	if shown, ok := errors.AsType[*RepointShown](err); !ok || shown.Msg != want {
		t.Fatalf("RepointNow = %v", err)
	}
	if rep := e.replica(g.b.id); rep.State != store.ReplicaNeedsRepoint || rep.LastError != want {
		t.Fatalf("replica = %s %q", rep.State, rep.LastError)
	}
	if n := g.b.count("mysql.repoint"); n != 0 {
		t.Fatalf("repointed %d times without the master", n)
	}
	g.c.attach()
	e.r.OnOnline(g.c.id)
	e.waitFor("b repointed when the master's agent connects", func() bool {
		return e.replica(g.b.id).State == store.ReplicaReady
	})
}

func TestPromoteDropsCandidateAccountAndOldDebts(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	cand := g.accountAt(g.c, "10.0.0.2")
	gone := g.accountAt(g.d, "10.0.0.4")
	if _, err := e.st.MarkOtherAccountsDrop(g.d.id, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	id, err := e.r.StartPromote(context.Background(), g.promoteParams())
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	if rows := g.accountRows(g.c); len(rows) != 1 || rows[0].State != store.AccountDrop || rows[0].DroppedOn != g.c.id {
		t.Fatalf("candidate's account = %+v", rows)
	}
	drops := strings.Join(g.c.allParams("mysql.dropReplicaAccount"), "\n")
	for _, name := range []string{cand.Name, gone.Name} {
		if !strings.Contains(drops, name) {
			t.Errorf("%s not dropped on the new master:\n%s", name, drops)
		}
	}
	for _, cmd := range accountCommands {
		if n := g.m.count(cmd); n != 0 {
			t.Errorf("old master got %s %d times", cmd, n)
		}
	}
}

// TestPromoteDropsDebtsWithNoReplicaRepointed: the new master is paid also
// when no replica reaches a verified link.
func TestPromoteDropsDebtsWithNoReplicaRepointed(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	cand := g.accountAt(g.c, "10.0.0.2")
	g.b.fail("mysql.repoint", "gagal")
	g.d.fail("mysql.repoint", "gagal")
	id, err := e.r.StartPromote(context.Background(), g.promoteParams())
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobPartial)
	e.waitIdle(id)
	if drops := strings.Join(g.c.allParams("mysql.dropReplicaAccount"), "\n"); !strings.Contains(drops, cand.Name) {
		t.Fatalf("candidate's account not dropped:\n%s", drops)
	}
}

// TestDebtPassSkipsUnfinishedPromote: a debt pass sends nothing to the old
// master between mysql.promote and the swap, nor to the new master of a
// promote left unfinished; it comes back by itself.
func TestDebtPassSkipsUnfinishedPromote(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	scriptAccounts(g.m)
	var mu sync.Mutex
	var later []func()
	e.r.accountAfter = func(_ time.Duration, f func()) {
		mu.Lock()
		defer mu.Unlock()
		later = append(later, f)
	}
	g.accountAt(g.b, "10.0.0.3")
	g.accountAt(g.d, "10.0.0.4")
	if _, err := e.st.MarkOtherAccountsDrop(g.d.id, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	passes := func() {
		e.r.PayDebts(context.Background())
		e.r.payAccountDebtsOfMaster(context.Background(), g.m.id)
	}
	sentTo := func(fa *fakeAgent) int {
		return fa.count("mysql.ensureReplicaAccount") + fa.count("mysql.dropReplicaAccount")
	}
	g.m.on("mysql.quarantine", func(json.RawMessage) (any, error) {
		passes() // the topology still names the old master
		return proto.QuarantineResult{Applied: true}, nil
	})
	g.b.fail("mysql.repoint", "gagal")
	id, err := e.r.StartPromote(context.Background(), g.promoteParams())
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobPartial)
	e.waitIdle(id)
	if n := sentTo(g.m); n != 0 {
		t.Fatalf("old master got %d account commands during the promote", n)
	}
	// d's repoint ran the job's own account work after the swap.
	if sentTo(g.c) == 0 {
		t.Fatal("the job's own account work was held back")
	}
	g.accountAt(g.d, "10.0.0.4")
	if _, err := e.st.MarkOtherAccountsDrop(g.d.id, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	before := sentTo(g.c)
	e.r.PayDebts(context.Background())
	e.r.payAccountDebtsOfMaster(context.Background(), g.c.id)
	if n := sentTo(g.c) - before; n != 0 {
		t.Fatalf("%d account commands to the master of an unfinished promote", n)
	}
	mu.Lock()
	scheduled := slices.Clone(later)
	mu.Unlock()
	if len(scheduled) != 1 {
		t.Fatalf("%d passes scheduled, want 1 however often it is held", len(scheduled))
	}
	g.b.reply("mysql.repoint", proto.RepointResult{IORunning: true})
	if err := e.r.Retry(id, JobAck{}); err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	e.waitIdle(id)
	g.accountAt(g.d, "10.0.0.4")
	if _, err := e.st.MarkOtherAccountsDrop(g.d.id, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	before = sentTo(g.c)
	scheduled[0]()
	if sentTo(g.c) == before {
		t.Fatal("the scheduled pass did not pay after the promote finished")
	}
}

// refusedView is a replica whose master refuses its account.
func refusedView(errno int) monitor.View {
	v := replicaView(masterGTID, masterGTID)
	v.Snap.Replica = &proto.ReplicaStatus{IORunning: "Connecting", SQLRunning: "Yes", SourceHost: "10.0.0.1",
		SourcePort: 3306, LastIOErrno: errno, LastIOError: "Access denied"}
	return v
}

func TestReplicaWith1045IsNotAHealthyCandidate(t *testing.T) {
	candidate := func(g *promoteRig) Candidate {
		v, err := g.e.r.PromoteView(context.Background(), g.m.id)
		if err != nil {
			g.e.t.Fatal(err)
		}
		i := slices.IndexFunc(v.Candidates, func(c Candidate) bool { return c.ServerID == g.c.id })
		return v.Candidates[i]
	}
	for _, errno := range []int{1045, 1130} {
		t.Run(fmt.Sprintf("planned %d", errno), func(t *testing.T) {
			g := newPromoteRig(t)
			g.h.set(g.c.id, refusedView(errno))
			want := fmt.Sprintf("Master menolak akun replikasi replika ini (error %d), jadi ia tidak lagi menerima perubahan. "+
				"Buka halaman replika ini dan tekan Perbaiki sambungan replikasi sebelum promote terencana.", errno)
			if c := candidate(g); c.Eligible || c.Reason != want || c.LinkErrno != errno || c.ContinueReason == want {
				t.Fatalf("candidate = %+v", c)
			}
			_, err := g.e.r.StartPromote(context.Background(), g.promoteParams())
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("StartPromote: %v", err)
			}
			if n := g.m.count("mysql.lockForPromote"); n != 0 {
				t.Fatalf("locked %d times", n)
			}
		})
	}
	t.Run("emergency warns", func(t *testing.T) {
		g := newPromoteRig(t)
		g.emergency()
		g.h.set(g.c.id, refusedView(1045))
		if c := candidate(g); !c.Eligible || c.LinkErrno != 1045 || !strings.Contains(c.LinkRefusal(), "(error 1045)") {
			t.Fatalf("candidate = %+v", c)
		}
	})
	t.Run("connected receiver", func(t *testing.T) {
		g := newPromoteRig(t)
		v := refusedView(1045)
		v.Snap.Replica.IORunning = "Yes"
		g.h.set(g.c.id, v)
		if c := candidate(g); !c.Eligible || c.LinkErrno != 0 {
			t.Fatalf("candidate = %+v", c)
		}
	})
}

func TestPeerCredFailsClosed(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	db, err := sql.Open("sqlite", "file:"+e.dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`DELETE FROM server_tls WHERE server_id = ?`, g.c.id); err != nil {
		t.Fatal(err)
	}
	cred, err := e.r.peerCred(context.Background(), g.b.id, g.c.id, "10.0.0.2", 3306, replUser, replPW)
	if err == nil || cred != (proto.PeerCred{}) || !strings.Contains(err.Error(), "Server cand belum punya sertifikat MySQL dari panel") {
		t.Fatalf("no certificate: %+v, %v", cred, err)
	}
	// The quarantine of the old master stays pending, and says why.
	_, qerr := e.r.sendQuarantine(context.Background(), 0, g.m.id, g.c.id, "10.0.0.2", 3306, replUser, replPW, false)
	if qerr == nil || g.m.count("mysql.quarantine") != 0 {
		t.Fatalf("quarantine: %v, sent %d times", qerr, g.m.count("mysql.quarantine"))
	}
	if _, err := db.Exec(`ALTER TABLE server_tls RENAME TO server_tls_gone`); err != nil {
		t.Fatal(err)
	}
	cred, err = e.r.peerCred(context.Background(), g.b.id, g.m.id, "10.0.0.1", 3306, replUser, replPW)
	if err == nil || cred != (proto.PeerCred{}) {
		t.Fatalf("store error: %+v, %v", cred, err)
	}
}

// TestPeerCredCauseOnPage: the quarantine a missing certificate holds back
// says why, in the job's step and on the promotion.
func TestPeerCredCauseOnPage(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	db, err := sql.Open("sqlite", "file:"+e.dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	g.c.job("mysql.promote", func(*jobs.Job, json.RawMessage) (any, error) {
		if _, err := db.Exec(`DELETE FROM server_tls WHERE server_id = ?`, g.c.id); err != nil {
			t.Error(err)
		}
		return proto.PromoteResult{GTIDExecuted: masterGTID, ServerUUID: targetUUID, Mode: proto.PromotePlanned}, nil
	})
	id, err := e.r.StartPromote(context.Background(), g.promoteParams())
	if err != nil {
		t.Fatal(err)
	}
	_, steps := e.waitJob(id, store.JobPartial)
	e.waitIdle(id)
	cause := "Server cand belum punya sertifikat MySQL dari panel"
	if m := steps[4].Message; !strings.HasPrefix(m, "karantina tertunda: ") || !strings.Contains(m, cause) {
		t.Fatalf("quarantine step = %q", m)
	}
	if d := promotionDetails(t, g)[g.m.id]; !strings.Contains(d, cause) {
		t.Fatalf("promotion detail = %q", d)
	}
}

func TestRepointOldAgent(t *testing.T) {
	for _, cmd := range []string{"mysql.testSourceLogin", "mysql.repoint"} {
		t.Run(cmd, func(t *testing.T) {
			g := newPromoteRig(t)
			g.swapped()
			g.b.oldAgent(cmd)
			if err := g.e.r.RepointNow(context.Background(), g.b.id); err == nil {
				t.Fatal("accepted")
			}
			want := "Replika rep-b belum mengikuti master baru cand: akun replikasinya belum bisa dipakai (agent di replika itu " +
				"versi lama; klik Pasang ulang agent di halaman server itu). Master baru sudah berjalan. Buka halaman replika itu " +
				"dan tekan Arahkan sekarang."
			if rep := g.e.replica(g.b.id); rep.State != store.ReplicaNeedsRepoint || rep.LastError != want {
				t.Fatalf("replica = %s %q", rep.State, rep.LastError)
			}
		})
	}
}

// repointTriggers are the three ways a waiting replica is repointed without
// a promote step: the master's agent connects, the replica's own agent
// connects, and "Arahkan sekarang".
var repointTriggers = map[string]func(g *promoteRig) error{
	"master connects":  func(g *promoteRig) error { g.e.r.retryRepointsOn(g.m.id); return nil },
	"replica connects": func(g *promoteRig) error { g.e.r.onOnline(g.b.id); return nil },
	"Arahkan sekarang": func(g *promoteRig) error { return g.e.r.RepointNow(context.Background(), g.b.id) },
}

// waitingDuringSentPromote leaves rep-b waiting for a repoint of an earlier
// promote while an emergency promote to cand is sent and unanswered: the
// topology still names the old master, and its agent is back.
func waitingDuringSentPromote(t *testing.T) (*promoteRig, string) {
	t.Helper()
	g := newPromoteRig(t)
	id, _, release := g.sentUnanswered(t, true)
	close(release)
	if err := g.e.st.SetReplicaState(g.b.id, store.ReplicaNeedsRepoint, "menunggu"); err != nil {
		t.Fatal(err)
	}
	g.m.mu.Lock()
	g.m.silent, g.m.statusUUID = nil, masterUUID
	g.m.mu.Unlock()
	g.m.attach()
	g.h.set(g.m.id, replicaView(masterGTID, masterGTID))
	scriptLink(g.b, "10.0.0.3", masterUUID)
	return g, id
}

// linkCommands are what a repoint of rep-b toward db-master would send.
func (g *promoteRig) linkCounts() [4]int {
	return [4]int{g.m.count("mysql.ensureReplicaAccount"), g.m.count("mysql.testSourceLogin"),
		g.b.count("mysql.testSourceLogin"), g.b.count("mysql.repoint")}
}

func TestNoRepointTowardAMasterBeingReplaced(t *testing.T) {
	for name, trigger := range repointTriggers {
		t.Run(name, func(t *testing.T) {
			g, id := waitingDuringSentPromote(t)
			before := g.linkCounts()
			err := trigger(g)
			if after := g.linkCounts(); after != before {
				t.Errorf("commands (ensure, master login, replica login, repoint) %v -> %v", before, after)
			}
			if rep := g.e.replica(g.b.id); rep.State != store.ReplicaNeedsRepoint || rep.LastError != "menunggu" {
				t.Errorf("replica = %s %q", rep.State, rep.LastError)
			}
			if name != "Arahkan sekarang" {
				return
			}
			want := "Replika rep-b belum diarahkan: promote " + id + " belum selesai dan master topologi ini masih db-master, " +
				"master lama yang sedang digantikannya, jadi tidak ada yang dikirim ke master itu maupun ke replika ini. " +
				"Selesaikan dulu promote itu di halaman pekerjaannya (\"Ulangi dari tahap ini\", lalu ikuti pilihan yang " +
				"ditampilkan halaman itu). Bila sesudahnya replika ini masih perlu diarahkan ulang, tekan \"Arahkan sekarang\" lagi."
			if shown, ok := errors.AsType[*RepointShown](err); !ok || shown.Msg != want {
				t.Errorf("RepointNow = %v", err)
			}
		})
	}
}

// TestNoRepointWhenPromoteRecordUnread: a promotion record that cannot be
// read is not "no promotion".
func TestNoRepointWhenPromoteRecordUnread(t *testing.T) {
	for name, trigger := range repointTriggers {
		t.Run(name, func(t *testing.T) {
			g := newPromoteRig(t)
			g.promotedWithout(g.b)
			g.b.attach()
			db, err := sql.Open("sqlite", "file:"+g.e.dbPath+"?_pragma=busy_timeout(5000)")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(`ALTER TABLE promotions RENAME TO promotions_gone`); err != nil {
				t.Fatal(err)
			}
			before := g.b.count("mysql.repoint")
			// The master of this topology is cand since the promote.
			if name == "master connects" {
				g.e.r.retryRepointsOn(g.c.id)
			} else {
				err = trigger(g)
			}
			if n := g.b.count("mysql.repoint"); n != before {
				t.Errorf("repointed %d times", n-before)
			}
			if rep := g.e.replica(g.b.id); rep.State != store.ReplicaNeedsRepoint {
				t.Errorf("replica = %s", rep.State)
			}
			if name != "Arahkan sekarang" {
				return
			}
			want := "Replika rep-b belum diarahkan: panel tidak bisa membaca catatan promote topologi ini, jadi belum pasti " +
				"master yang tercatat masih boleh diikuti; tidak ada yang dikirim. Tekan \"Arahkan sekarang\" lagi; bila " +
				"tetap begitu, penyebabnya tercatat di log layanan panel dan perlu ditangani administrator panel."
			if shown, ok := errors.AsType[*RepointShown](err); !ok || shown.Msg != want {
				t.Errorf("RepointNow = %v", err)
			}
		})
	}
}

// TestRepointRetriedAfterSwapOfUnfinishedPromote: a promote partial after the
// swap holds no repoint back, by any trigger.
func TestRepointRetriedAfterSwapOfUnfinishedPromote(t *testing.T) {
	for name, trigger := range repointTriggers {
		t.Run(name, func(t *testing.T) {
			g := newPromoteRig(t)
			e := g.e
			g.b.fail("mysql.repoint", "gagal")
			id, err := e.r.StartPromote(context.Background(), g.promoteParams())
			if err != nil {
				t.Fatal(err)
			}
			e.waitJob(id, store.JobPartial)
			e.waitIdle(id)
			if !e.r.promoteUnfinished(g.topoNow()) {
				t.Fatal("the promote reads finished")
			}
			g.b.reply("mysql.repoint", proto.RepointResult{IORunning: true, SSLVerifyServerCert: true})
			if name == "master connects" {
				e.r.retryRepointsOn(g.c.id)
			} else if err := trigger(g); err != nil {
				t.Fatal(err)
			}
			if rep := e.replica(g.b.id); rep.State != store.ReplicaReady {
				t.Fatalf("replica = %s %q", rep.State, rep.LastError)
			}
		})
	}
}

// TestRepointMasterAndReplicaConnectTogether: one repoint, one account.
func TestRepointMasterAndReplicaConnectTogether(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	g.promotedWithout(g.b)
	g.b.attach()
	ensured, repointed := g.c.count("mysql.ensureReplicaAccount"), g.b.count("mysql.repoint")
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(2)
		go func() { defer wg.Done(); e.r.retryRepointsOn(g.c.id) }()
		go func() { defer wg.Done(); e.r.onOnline(g.b.id) }()
	}
	wg.Wait()
	if rep := e.replica(g.b.id); rep.State != store.ReplicaReady {
		t.Fatalf("replica = %s %q", rep.State, rep.LastError)
	}
	if n, m := g.b.count("mysql.repoint")-repointed, g.c.count("mysql.ensureReplicaAccount")-ensured; n != 1 || m != 1 {
		t.Fatalf("repointed %d times, account ensured %d times", n, m)
	}
	if rows := g.accountRows(g.b); len(rows) != 1 {
		t.Fatalf("accounts of rep-b = %+v", rows)
	}
}

// heldPinnedReplica is rep-b waiting for its repoint, held by its agent,
// with its source pin already the new master. status scripts what it reports
// after it refused the account change: nil means it cannot be read.
func heldPinnedReplica(t *testing.T, status func(topo store.Topology) *proto.MySQLStatus) *promoteRig {
	t.Helper()
	g := newPromoteRig(t)
	g.promotedWithout(g.b)
	g.b.attach()
	topo := g.topoNow()
	g.b.fail("mysql.repoint", "master baru 10.0.0.2:3306 adalah sumber yang sudah dipin; tidak ada yang diarahkan ulang")
	refused := false
	var mu sync.Mutex
	g.b.on("mysql.setReplicationAccount", func(json.RawMessage) (any, error) {
		mu.Lock()
		refused = true
		mu.Unlock()
		return nil, &commands.ParamError{Msg: "replikasi server ini ditahan sesudah promote yang dibatalkan; perintah " +
			"mysql.setReplicationAccount tidak dijalankan. Jalan keluarnya ada di halaman replika ini di panel"}
	})
	g.b.on("mysql.status", func(json.RawMessage) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		st := proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID, ServerUUID: targetUUID,
			SuperReadOnly: true, ReadOnly: true, TLSAvailable: true, HeldSince: 1796000000,
			Replica: &proto.ReplicaStatus{SourceHost: topo.SourceHost, SourcePort: topo.SourcePort}}
		if !refused {
			return st, nil
		}
		s := status(topo)
		if s == nil {
			return nil, &commands.ParamError{Msg: "MySQL mati"}
		}
		return *s, nil
	})
	return g
}

func TestRepointHeldReplicaWithoutItsChannel(t *testing.T) {
	held := func(rs *proto.ReplicaStatus) func(store.Topology) *proto.MySQLStatus {
		return func(store.Topology) *proto.MySQLStatus {
			return &proto.MySQLStatus{HeldSince: 1796000000, Replica: rs}
		}
	}
	for name, status := range map[string]func(store.Topology) *proto.MySQLStatus{
		"no channel":     held(nil),
		"another source": held(&proto.ReplicaStatus{SourceHost: "10.0.0.1", SourcePort: 3306}),
		"another port": func(topo store.Topology) *proto.MySQLStatus {
			return held(&proto.ReplicaStatus{SourceHost: topo.SourceHost, SourcePort: topo.SourcePort + 1})(topo)
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := heldPinnedReplica(t, status)
			err := g.e.r.RepointNow(context.Background(), g.b.id)
			words := "Server rep-b ditahan sesudah promote yang dibatalkan dan tidak punya kanal replikasi ke master cand, jadi " +
				"tidak bisa diarahkan ulang. Salin ulang isinya dengan Resync ulang di halaman replika server itu, selagi " +
				"master tersambung. Bila Resync ulang ditolak agent dengan pesan yang menyuruh menjalankan sudo dbpanel agent " +
				"set-role quarantined, jalankan perintah itu di server rep-b, lalu tekan Resync ulang lagi dan setujui " +
				"di server itu dengan perintah sudo dbpanel agent approve yang ditampilkan panel."
			want := "Replika rep-b tidak bisa diarahkan ulang dan ditandai Gagal. " + words
			if shown, ok := errors.AsType[*RepointShown](err); !ok || shown.Msg != want {
				t.Fatalf("RepointNow = %v", err)
			}
			if rep := g.e.replica(g.b.id); rep.State != store.ReplicaFailed || rep.LastError != "Arahkan ulang gagal: "+words {
				t.Fatalf("replica = %s %q", rep.State, rep.LastError)
			}
		})
	}
	for name, status := range map[string]func(store.Topology) *proto.MySQLStatus{
		"report unreadable": func(store.Topology) *proto.MySQLStatus { return nil },
		"the right channel": func(topo store.Topology) *proto.MySQLStatus {
			return held(&proto.ReplicaStatus{SourceHost: topo.SourceHost, SourcePort: topo.SourcePort})(topo)
		},
		"not held": func(store.Topology) *proto.MySQLStatus { return &proto.MySQLStatus{} },
	} {
		t.Run("stays: "+name, func(t *testing.T) {
			g := heldPinnedReplica(t, status)
			if err := g.e.r.RepointNow(context.Background(), g.b.id); err == nil {
				t.Fatal("accepted")
			}
			rep := g.e.replica(g.b.id)
			if rep.State != store.ReplicaNeedsRepoint || !strings.Contains(rep.LastError, "ditahan sesudah promote yang dibatalkan; perintah") {
				t.Fatalf("replica = %s %q", rep.State, rep.LastError)
			}
		})
	}
}

func (g *promoteRig) topoNow() store.Topology {
	g.e.t.Helper()
	topo, err := g.e.st.GetTopology(g.topo.ID)
	if err != nil {
		g.e.t.Fatal(err)
	}
	return topo
}
