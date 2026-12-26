package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// linkFake is rep-b's channel as its agent reads it, changed by the
// commands the job sends.
type linkFake struct {
	mu sync.Mutex
	rs proto.ReplicaStatus
}

func (l *linkFake) set(f func(rs *proto.ReplicaStatus)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f(&l.rs)
}

func (l *linkFake) get() proto.ReplicaStatus {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.rs
}

func refusedLink() proto.ReplicaStatus {
	return proto.ReplicaStatus{IORunning: "Connecting", SQLRunning: "Yes", SourceHost: "10.0.0.1", SourcePort: 3306,
		LastIOErrno: 1045, LastIOError: "Access denied", SSLVerifyServerCert: true}
}

func goodLink() proto.ReplicaStatus {
	return proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes", SourceHost: "10.0.0.1", SourcePort: 3306,
		SSLVerifyServerCert: true}
}

// repairRig is the promote rig with rep-b refused by its master (1045), its
// account recorded, and the account change making the link good.
type repairRig struct {
	*promoteRig
	link *linkFake
	old  store.ReplicaAccount
}

func newRepairRig(t *testing.T) *repairRig {
	g := &repairRig{promoteRig: newPromoteRig(t), link: &linkFake{rs: refusedLink()}}
	g.old = g.oldAccount("10.0.0.3", "10.0.0.3")
	scriptAccounts(g.m)
	// The panel knows the master's server_uuid, and the login test from
	// rep-b reaches it.
	mv := healthyView(monitor.StatusHealthy, masterGTID, nil)
	mv.LastServerUUID = masterUUID
	g.h.set(g.m.id, mv)
	scriptSourceLogin(g.b, "10.0.0.3", "10.0.0.3", 0)
	g.e.giveCert(g.b.id)
	g.b.on("mysql.status", func(json.RawMessage) (any, error) {
		rs := g.link.get()
		return proto.MySQLStatus{Version: "8.4.3", Port: 3306, ReadOnly: true, SuperReadOnly: true,
			TLSAvailable: true, Replica: &rs}, nil
	})
	g.b.on("mysql.setReplicationAccount", func(json.RawMessage) (any, error) {
		g.link.set(func(rs *proto.ReplicaStatus) { *rs = goodLink() })
		return goodLink(), nil
	})
	g.b.on("mysql.startReplica", func(json.RawMessage) (any, error) {
		g.link.set(func(rs *proto.ReplicaStatus) { rs.SQLRunning = "Yes" })
		return g.link.get(), nil
	})
	g.report(g.link.get())
	return g
}

// oldAccount gives rep-b an "aktif" account for host, made when its agent
// connected from agentIP.
func (g *repairRig) oldAccount(host, agentIP string) store.ReplicaAccount {
	t := g.e.t
	t.Helper()
	enc, err := g.e.box.Seal([]byte("OldAccountPassword012345"))
	if err != nil {
		t.Fatal(err)
	}
	acc, err := g.e.st.AddReplicaAccount(store.ReplicaAccount{TopologyID: g.topo.ID, ServerID: g.b.id, ServerName: g.b.name,
		Name: fmt.Sprintf("dbpanel_r%d_%08d", g.b.id, len(g.accountRows(g.b))), Host: host, AgentIP: agentIP,
		PasswordEnc: enc, CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.e.st.ActivateReplicaAccount(acc.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	return acc
}

// report makes rs rep-b's live report.
func (g *repairRig) report(rs proto.ReplicaStatus) {
	v := replicaView(masterGTID, masterGTID)
	v.Snap.Replica = &rs
	g.h.set(g.b.id, v)
}

func (g *repairRig) offer() RepairOffer {
	g.e.t.Helper()
	o, err := g.e.r.RepairOffer(g.e.replica(g.b.id))
	if err != nil {
		g.e.t.Fatal(err)
	}
	return o
}

func (g *repairRig) start() string {
	g.e.t.Helper()
	id, err := g.e.r.StartRepairLink(context.Background(), g.b.id, "operator")
	if err != nil {
		g.e.t.Fatal(err)
	}
	return id
}

func (g *repairRig) finish(status string) (string, store.Job) {
	g.e.t.Helper()
	id := g.start()
	j, _ := g.e.waitJob(id, status)
	g.e.waitIdle(id)
	return id, j
}

func (g *repairRig) rowState(id int64) string {
	for _, a := range g.accountRows(g.b) {
		if a.ID == id {
			return a.State
		}
	}
	return "gone"
}

func (g *repairRig) dropped() (names []string) {
	for _, raw := range g.m.allParams("mysql.dropReplicaAccount") {
		var p proto.DropReplicaAccountParams
		json.Unmarshal([]byte(raw), &p)
		names = append(names, p.Name)
	}
	return names
}

type offerCase struct {
	name  string
	setup func(g *repairRig)
	want  RepairState
	text  string // the banner when offered
	known bool
}

func offerCases() []offerCase {
	p539 := "Replikasi berhenti karena alamat rep-b berubah dari 10.0.0.3 ke 10.0.0.9. Master hanya menerima replika " +
		"ini dari alamat lamanya. Tekan Perbaiki sambungan replikasi; data tidak disalin ulang."
	p540 := "Replikasi berhenti karena master db-master menolak akun replika ini. Penyebab yang paling umum adalah " +
		"alamat IP replika berubah. Tekan Perbaiki sambungan replikasi; data tidak disalin ulang."
	agentIP := func(ip string) func(g *repairRig) {
		return func(g *repairRig) {
			if err := g.e.st.SetAgentIP(g.b.id, ip); err != nil {
				g.e.t.Fatal(err)
			}
		}
	}
	errno := func(n int) func(g *repairRig) {
		return func(g *repairRig) {
			rs := refusedLink()
			rs.LastIOErrno = n
			g.report(rs)
		}
	}
	fine := func(g *repairRig) { g.report(goodLink()) }
	paused := func(g *repairRig) {
		rs := goodLink()
		rs.IORunning, rs.SQLRunning = "No", "No"
		g.report(rs)
		if err := g.e.st.SetReplicaPaused(g.b.id, true); err != nil {
			g.e.t.Fatal(err)
		}
	}
	state := func(s string) func(g *repairRig) {
		return func(g *repairRig) {
			if err := g.e.st.SetReplicaState(g.b.id, s, ""); err != nil {
				g.e.t.Fatal(err)
			}
		}
	}
	noRow := func(g *repairRig) {
		if _, err := g.e.st.MarkOtherAccountsDrop(g.b.id, 0, time.Now()); err != nil {
			g.e.t.Fatal(err)
		}
	}
	both := func(fs ...func(g *repairRig)) func(g *repairRig) {
		return func(g *repairRig) {
			for _, f := range fs {
				f(g)
			}
		}
	}
	return []offerCase{
		{"1045 address changed", agentIP("10.0.0.9"), RepairOffered, p539, true},
		{"1130 address changed", both(errno(1130), agentIP("10.0.0.9")), RepairOffered, p539, true},
		{"1045 no agent address", agentIP(""), RepairOffered, p540, true},
		{"1130 same agent address", both(errno(1130), agentIP("10.0.0.3")), RepairOffered, p540, true},
		{"1045 account not from the agent's address", func(g *repairRig) {
			noRow(g)
			g.oldAccount("10.0.0.7", "10.0.0.3")
			agentIP("10.0.0.9")(g)
		}, RepairOffered, p540, true},
		{"attention", state(store.ReplicaAttention), RepairOffered, p540, true},
		{"certificate not verified by the link", func(g *repairRig) {
			rs := goodLink()
			rs.SSLVerifyServerCert = false
			g.report(rs)
		}, RepairOffered, "", true},
		{"certificate not verified by the record", both(fine, func(g *repairRig) {
			if err := g.e.st.SetReplicaTLSVerified(g.b.id, false); err != nil {
				g.e.t.Fatal(err)
			}
		}), RepairOffered, "", true},
		{"no account recorded", both(fine, noRow), RepairOffered, "", false},
		{"account the master holds in another shape", both(fine, func(g *repairRig) {
			if err := g.e.st.SetAccountError(g.old.ID,
				textEnsureFailed+proto.PhraseAccountDiffers); err != nil {
				g.e.t.Fatal(err)
			}
		}), RepairOffered, "", true},
		{"stopped by the operator", paused, RepairNotNeeded, "", false},
		{"stopped by the operator, no account", both(paused, noRow), RepairOffered, "", false},
		{"healthy", fine, RepairNotNeeded, "", false},
		{"quarantined", func(g *repairRig) {
			if err := g.e.st.SetServerRole(g.b.id, store.RoleQuarantined); err != nil {
				g.e.t.Fatal(err)
			}
		}, RepairOtherState, "", false},
		{"needs repoint", state(store.ReplicaNeedsRepoint), RepairOtherState, "", false},
		{"needs rebuild", state(store.ReplicaNeedsRebuild), RepairOtherState, "", false},
		{"failed", state(store.ReplicaFailed), RepairOtherState, "", false},
		{"unfinished job", func(g *repairRig) {
			if err := g.e.st.CreateJob(store.Job{ID: "busy", Kind: KindResyncReplica, ServerID: g.b.id,
				TopologyID: g.topo.ID, ParamsJSON: "{}", CreatedAt: time.Now()}, []string{"x"}); err != nil {
				g.e.t.Fatal(err)
			}
		}, RepairBusy, "", false},
		{"held", func(g *repairRig) {
			v := replicaView(masterGTID, masterGTID)
			rs := refusedLink()
			v.Snap.Replica, v.Snap.HeldSince = &rs, time.Now().Unix()
			g.h.set(g.b.id, v)
		}, RepairHeld, "", false},
		{"another source", func(g *repairRig) {
			rs := refusedLink()
			rs.SourceHost = "10.0.0.77"
			g.report(rs)
		}, RepairOtherSource, "", false},
		{"another pin", func(g *repairRig) {
			v := replicaView(masterGTID, masterGTID)
			rs := refusedLink()
			v.Snap.Replica, v.Snap.SourcePin = &rs, "10.0.0.77:3306"
			g.h.set(g.b.id, v)
		}, RepairOtherSource, "", false},
		{"no channel", func(g *repairRig) {
			v := replicaView(masterGTID, masterGTID)
			v.Snap.Replica = nil
			g.h.set(g.b.id, v)
		}, RepairOtherSource, "", false},
		{"no live report", func(g *repairRig) {
			g.h.set(g.b.id, monitor.View{Status: monitor.Status{Code: monitor.StatusAgentOffline}})
		}, RepairNotNeeded, "", false},
		{"2003", errno(2003), RepairNotNeeded, "", false},
		{"2026", errno(2026), RepairNotNeeded, "", false},
		{"1236", errno(1236), RepairNotNeeded, "", false},
	}
}

func TestRepairOffer(t *testing.T) {
	for _, c := range offerCases() {
		t.Run(c.name, func(t *testing.T) {
			g := newRepairRig(t)
			c.setup(g)
			o := g.offer()
			if o.State != c.want {
				t.Fatalf("state = %d, want %d", o.State, c.want)
			}
			if o.State == RepairOffered && (o.Text != c.text || o.OldAccountKnown != c.known) {
				t.Fatalf("offer = %q known %v, want %q known %v", o.Text, o.OldAccountKnown, c.text, c.known)
			}
			if o.State != RepairOffered {
				if _, err := g.e.r.StartRepairLink(context.Background(), g.b.id, "operator"); err == nil ||
					err.Error() != textRepairUnavailable {
					t.Fatalf("start = %v, want P570", err)
				}
			}
		})
	}
}

func TestP568OnlyWithRepairButton(t *testing.T) {
	for _, c := range offerCases() {
		t.Run(c.name, func(t *testing.T) {
			g := newRepairRig(t)
			c.setup(g)
			// The candidate is rep-b.
			v, err := g.e.r.PromoteView(context.Background(), g.m.id)
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(v.Candidates, func(x Candidate) bool { return x.ServerID == g.b.id })
			if i < 0 {
				return
			}
			said := strings.Contains(v.Candidates[i].Reason, "tekan Perbaiki sambungan replikasi")
			if said && g.offer().State != RepairOffered {
				t.Fatalf("P568 without the button: %q", v.Candidates[i].Reason)
			}
			if c.name == "1045 address changed" && !said {
				t.Fatalf("no P568: %q", v.Candidates[i].Reason)
			}
		})
	}
}

func TestRepairLinkHappyPath(t *testing.T) {
	g := newRepairRig(t)
	e := g.e
	from := len(e.seq)
	id, _ := g.finish(store.JobSucceeded)
	var got []string
	e.seqMu.Lock()
	for _, s := range e.seq[from:] {
		switch s {
		case "rep-b mysql.testSourceLogin", "rep-b mysql.tlsRequest", "rep-b mysql.tlsInstall",
			"db-master mysql.ensureReplicaAccount", "rep-b mysql.setReplicationAccount",
			"db-master mysql.dropReplicaAccount", "rep-b mysql.configureReplication", "rep-b mysql.dumpFrom",
			"rep-b mysql.cloneFrom", "rep-b mysql.dropDatabases", "rep-b mysql.stopReplica":
			got = append(got, s)
		}
	}
	e.seqMu.Unlock()
	wantCmds(t, "repair", got, []string{"rep-b mysql.testSourceLogin", "db-master mysql.ensureReplicaAccount",
		"rep-b mysql.testSourceLogin", "rep-b mysql.setReplicationAccount", "db-master mysql.dropReplicaAccount"})
	acc := g.activeAccount(g.b)
	if acc.ID == g.old.ID || acc.Name == g.old.Name || g.rowState(g.old.ID) != store.AccountDrop {
		t.Fatalf("account = %+v, old row %s", acc, g.rowState(g.old.ID))
	}
	if d := g.dropped(); !slices.Equal(d, []string{g.old.Name}) {
		t.Fatalf("dropped = %v", d)
	}
	var p proto.SetReplicationAccountParams
	g.b.params("mysql.setReplicationAccount", &p)
	if p.User != acc.Name || p.Password == "" || p.SSLCA == "" {
		t.Fatalf("params = user %q ca %q", p.User, p.SSLCA)
	}
	log := e.jobLog(id)
	want := "Sambungan replikasi rep-b sudah diperbaiki. Replika mengejar perubahan yang tertinggal."
	if !strings.Contains(log, want) || strings.Contains(log, p.Password) {
		t.Fatalf("log = %s", log)
	}
	if rep := e.replica(g.b.id); rep.State != store.ReplicaReady || !rep.TLSVerified || rep.Paused {
		t.Fatalf("replica = %+v", rep)
	}
	for _, a := range []string{"repair_link_done"} {
		if n := e.audits(a); n != 1 {
			t.Errorf("%s audits = %d", a, n)
		}
	}
}

func TestNewAccountActiveBeforeRepair(t *testing.T) {
	for _, mode := range []string{"failed", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			g := newRepairRig(t)
			e := g.e
			var newState string
			sent := make(chan struct{})
			release := make(chan struct{})
			g.b.on("mysql.setReplicationAccount", func(raw json.RawMessage) (any, error) {
				var p proto.SetReplicationAccountParams
				json.Unmarshal(raw, &p)
				for _, a := range g.accountRows(g.b) {
					if a.Name == p.User {
						newState = a.State
					}
				}
				g.link.set(func(rs *proto.ReplicaStatus) { *rs = goodLink() })
				close(sent)
				if mode == "canceled" {
					<-release
				}
				return nil, errors.New("jawaban hilang")
			})
			id := g.start()
			select {
			case <-sent:
			case <-time.After(10 * time.Second):
				_, j := e.waitJob(id, store.JobSucceeded)
				t.Fatalf("no account change: %+v", j)
			}
			if mode == "canceled" {
				if err := e.r.Cancel(id); err != nil {
					t.Fatal(err)
				}
				close(release)
				e.waitJob(id, store.JobCanceled)
			} else {
				e.waitJob(id, store.JobFailed)
			}
			e.waitIdle(id)
			if newState != store.AccountActive {
				t.Fatalf("row at the command = %q", newState)
			}
			// What a restarted panel runs.
			e.r.Resume(context.Background())
			e.r.payAccountDebts(context.Background(), g.topo.ID)
			if d := g.dropped(); len(d) != 0 {
				t.Fatalf("dropped = %v", d)
			}
			if n := len(g.accountRows(g.b)); n != 2 {
				t.Fatalf("rows = %d, want the old and the new", n)
			}
		})
	}
}

func TestRepairLinkFailureTexts(t *testing.T) {
	t.Run("certificate", func(t *testing.T) {
		g := newRepairRig(t)
		g.moved()
		g.b.fail("mysql.tlsInstall", "disk penuh")
		_, j := g.finish(store.JobFailed)
		if !strings.HasPrefix(j.Error, "Sertifikat MySQL tidak bisa dipasang di replika rep-b, jadi sambungan "+
			"replikasinya belum diperbaiki. Sebab: ") || !strings.HasSuffix(j.Error,
			". Data dan akun replikanya tidak diubah. Perbaiki sebabnya, lalu tekan Ulangi.") {
			t.Fatalf("error = %q", j.Error)
		}
		if n := g.b.count("mysql.setReplicationAccount") + g.m.count("mysql.ensureReplicaAccount"); n != 0 {
			t.Fatalf("account commands = %d", n)
		}
		srv, _ := g.e.st.GetServer(g.b.id)
		if srv.Address != "10.0.0.3" {
			t.Fatalf("address = %s", srv.Address)
		}
	})
	t.Run("link not proven", func(t *testing.T) {
		g := newRepairRig(t)
		g.b.reply("mysql.setReplicationAccount", refusedLink())
		id, j := g.finish(store.JobFailed)
		if !strings.HasPrefix(j.Error, "Akun baru sudah dipasang di replika rep-b, tetapi sambungannya ke master "+
			"db-master belum terbukti dalam 1 menit. Pesan MySQL: ") || !strings.HasSuffix(j.Error,
			"Akun lama, bila ada, belum dihapus. Perbaiki sebabnya, lalu tekan Ulangi. Bila pesan itu menyebut "+
				"error 1236, buka halaman replika itu dan jalankan Resync ulang.") {
			t.Fatalf("error = %q", j.Error)
		}
		if n := g.b.count("mysql.stopReplica"); n != 0 || len(g.dropped()) != 0 || g.rowState(g.old.ID) != store.AccountActive {
			t.Fatalf("stops %d, dropped %v", n, g.dropped())
		}
		if n := g.e.audits("repair_link_failed"); n != 1 {
			t.Errorf("failed audits = %d", n)
		}
		_ = id
	})
	t.Run("account", func(t *testing.T) {
		g := newRepairRig(t)
		g.m.fail("mysql.ensureReplicaAccount", "akses ditolak")
		_, j := g.finish(store.JobFailed)
		if j.Error == "" || g.b.count("mysql.setReplicationAccount") != 0 || g.rowState(g.old.ID) != store.AccountActive ||
			g.b.count("mysql.dropDatabases") != 0 {
			t.Fatalf("error = %q", j.Error)
		}
	})
}

// moved makes rep-b's address change to 10.0.0.9.
func (g *repairRig) moved() { g.movedTo("10.0.0.9") }

func (g *repairRig) movedTo(ip string) {
	g.b.on("mysql.testSourceLogin", func(raw json.RawMessage) (any, error) {
		var p proto.TestSourceLoginParams
		json.Unmarshal(raw, &p)
		return proto.TestSourceLoginResult{SeenHost: ip, LocalAddr: ip, ServerUUID: masterUUID,
			TestOK: p.TestUser != ""}, nil
	})
	if err := g.e.st.SetAgentIP(g.b.id, ip); err != nil {
		g.e.t.Fatal(err)
	}
}

func TestRepairLinkUpdatesAddress(t *testing.T) {
	g := newRepairRig(t)
	e := g.e
	g.moved()
	from := len(e.seq)
	g.finish(store.JobSucceeded)
	srv, _ := e.st.GetServer(g.b.id)
	if srv.Address != "10.0.0.9" {
		t.Fatalf("address = %s", srv.Address)
	}
	if n := e.audits("server_address_change"); n != 1 {
		t.Fatalf("address changes = %d", n)
	}
	if acc := g.activeAccount(g.b); acc.Host != "10.0.0.9" {
		t.Fatalf("account = %+v", acc)
	}
	e.seqMu.Lock()
	seq := slices.Clone(e.seq[from:])
	e.seqMu.Unlock()
	cert, made := slices.Index(seq, "rep-b mysql.tlsInstall"), slices.Index(seq, "db-master mysql.ensureReplicaAccount")
	if cert < 0 || made < cert {
		t.Fatalf("certificate after the account: %v", seq)
	}
}

// P555 names the old address twice.
func TestRepairLinkLogsForgetReplica(t *testing.T) {
	g := newRepairRig(t)
	g.moved()
	id, _ := g.finish(store.JobSucceeded)
	want := "Alamat lama 10.0.0.3 masih ada di daftar replika agent master. Ini tidak mengganggu selama alamat itu " +
		"tidak dipakai server MySQL lain. Bila nanti dipakai server lain dan promote ditolak karena alamat itu, " +
		"jalankan di master: sudo dbpanel agent forget-replica 10.0.0.3"
	if !strings.Contains(g.e.jobLog(id), want) {
		t.Fatalf("log = %s", g.e.jobLog(id))
	}
}

func TestRepairLinkMasterOffline(t *testing.T) {
	t.Run("agent", func(t *testing.T) {
		g := newRepairRig(t)
		g.offline(g.m)
		_, j := g.finish(store.JobFailed)
		want := "Sambungan replikasi rep-b belum bisa diperbaiki karena agent master db-master tidak tersambung ke " +
			"panel. Belum ada yang diubah. Nyalakan kembali agent atau server master, lalu tekan Perbaiki " +
			"sambungan replikasi lagi. Bila master itu tidak bisa dipulihkan, gunakan Promote."
		if j.Error != want || g.b.count("mysql.testSourceLogin")+g.b.count("mysql.setReplicationAccount") != 0 ||
			len(g.accountRows(g.b)) != 1 {
			t.Fatalf("error = %q", j.Error)
		}
	})
	t.Run("mysql", func(t *testing.T) {
		g := newRepairRig(t)
		g.b.fail("mysql.testSourceLogin", "dial tcp 10.0.0.1:3306: connect: connection refused")
		_, j := g.finish(store.JobFailed)
		// P535.
		want := "Server rep-b tidak bisa menghubungi MySQL master db-master di 10.0.0.1:3306. Sebab: "
		if !strings.HasPrefix(j.Error, want) || !strings.HasSuffix(j.Error,
			"Belum ada yang diubah. Periksa jaringan dan firewall ke alamat itu, lalu tekan Ulangi.") ||
			len(g.accountRows(g.b)) != 1 || g.b.count("mysql.setReplicationAccount") != 0 {
			t.Fatalf("error = %q", j.Error)
		}
	})
}

func TestRepairLinkInterrupted(t *testing.T) {
	for _, at := range []string{"login", "certificate", "account", "change", "verify"} {
		t.Run(at, func(t *testing.T) {
			g := newRepairRig(t)
			e := g.e
			if at == "certificate" {
				g.moved()
			}
			var mu sync.Mutex
			broken := true
			isBroken := func() bool { mu.Lock(); defer mu.Unlock(); return broken }
			login := g.b.handlerFor("mysql.testSourceLogin")
			install := g.b.handlerFor("mysql.tlsInstall")
			set := g.b.handlerFor("mysql.setReplicationAccount")
			fail := func(cmd string, ok handler) {
				g.b.on(cmd, func(raw json.RawMessage) (any, error) {
					if isBroken() {
						return nil, errors.New("putus")
					}
					return ok(raw)
				})
			}
			switch at {
			case "login":
				fail("mysql.testSourceLogin", login)
			case "certificate":
				fail("mysql.tlsInstall", install)
			case "account":
				g.m.on("mysql.ensureReplicaAccount", func(json.RawMessage) (any, error) {
					if isBroken() {
						return nil, errors.New("putus")
					}
					return proto.EnsureReplicaAccountResult{Created: true}, nil
				})
			case "change":
				fail("mysql.setReplicationAccount", set)
			case "verify":
				g.b.on("mysql.setReplicationAccount", func(raw json.RawMessage) (any, error) {
					if isBroken() {
						return refusedLink(), nil
					}
					return set(raw)
				})
			}
			id, _ := g.finish(store.JobFailed)
			after := at == "change" || at == "verify"
			kept := "Akun replikasi yang baru tetap ada di master db-master dan akun lama, bila ada, belum dihapus, " +
				"karena sambungan replikasi rep-b belum terbukti."
			if strings.Contains(e.jobLog(id), kept) != after {
				t.Errorf("log = %s", e.jobLog(id))
			}
			if len(g.dropped()) != 0 && after {
				t.Fatalf("dropped before the link was proven: %v", g.dropped())
			}
			if g.rowState(g.old.ID) != store.AccountActive {
				t.Fatalf("old row = %s", g.rowState(g.old.ID))
			}
			mu.Lock()
			broken = false
			mu.Unlock()
			if err := e.r.Retry(id, JobAck{}); err != nil {
				t.Fatal(err)
			}
			e.waitJob(id, store.JobSucceeded)
			e.waitIdle(id)
			var active []store.ReplicaAccount
			for _, a := range g.accountRows(g.b) {
				if a.State == store.AccountActive {
					active = append(active, a)
				} else if a.State != store.AccountDrop || a.DroppedOn == 0 {
					t.Errorf("left over: %s %s", a.Name, a.State)
				}
			}
			if len(active) != 1 || active[0].ID == g.old.ID {
				t.Fatalf("rows = %+v", g.accountRows(g.b))
			}
		})
	}
}

func TestRepairLinkUnknownOldAccount(t *testing.T) {
	g := newRepairRig(t)
	if _, err := g.e.st.MarkOtherAccountsDrop(g.b.id, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	g.e.r.payAccountDebts(context.Background(), g.topo.ID)
	drops := len(g.dropped())
	o := g.offer()
	if o.State != RepairOffered || o.OldAccountKnown {
		t.Fatalf("offer = %+v", o)
	}
	text := RepairDialogText("rep-b", "db-master", o.OldAccountKnown, o.UnknownInUse)
	want := "Panel akan membuat akun replikasi baru untuk rep-b di master db-master, memasangnya di replika, akun " +
		"lamanya tetap ada di master dan disebut di halaman master. Data tidak dihapus dan aplikasi di master tidak terganggu."
	if text != want {
		t.Fatalf("dialog = %q", text)
	}
	g.finish(store.JobSucceeded)
	if n := len(g.dropped()); n != drops {
		t.Fatalf("dropped = %v", g.dropped())
	}
}

// The two accounts that never heal by themselves: the job makes a new one.
func TestRepairLinkNewAccountForStuckAccount(t *testing.T) {
	cases := map[string]func(g *repairRig){
		"grant blocked": func(g *repairRig) {
			g.report(goodLink())
			g.link.set(func(rs *proto.ReplicaStatus) { *rs = goodLink() })
			if err := g.e.st.SetAccountError(g.old.ID, textEnsureFailed+proto.PhraseAccountDiffers); err != nil {
				g.e.t.Fatal(err)
			}
		},
		"account for an old address": func(g *repairRig) { g.moved() },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			g := newRepairRig(t)
			setup(g)
			g.finish(store.JobSucceeded)
			var p proto.EnsureReplicaAccountParams
			g.m.params("mysql.ensureReplicaAccount", &p)
			if acc := g.activeAccount(g.b); acc.Name == g.old.Name || p.Name == g.old.Name {
				t.Fatalf("account %s ensured %s, old %s", acc.Name, p.Name, g.old.Name)
			}
		})
	}
}

func TestRepairLinkSQLStopped(t *testing.T) {
	t.Run("paused", func(t *testing.T) {
		g := newRepairRig(t)
		e := g.e
		if err := e.st.SetReplicaPaused(g.b.id, true); err != nil {
			t.Fatal(err)
		}
		g.link.set(func(rs *proto.ReplicaStatus) { rs.IORunning, rs.SQLRunning = "No", "No" })
		g.report(g.link.get())
		if err := e.st.SetReplicaTLSVerified(g.b.id, false); err != nil {
			t.Fatal(err)
		}
		from := g.b.mark()
		g.finish(store.JobSucceeded)
		cmds := g.b.cmds(from)
		start, change := slices.Index(cmds, "mysql.startReplica"), slices.Index(cmds, "mysql.setReplicationAccount")
		if start < 0 || change < start {
			t.Fatalf("order = %v", cmds)
		}
		if e.replica(g.b.id).Paused {
			t.Fatal("still paused")
		}
	})
	t.Run("stopped by an error", func(t *testing.T) {
		g := newRepairRig(t)
		g.link.set(func(rs *proto.ReplicaStatus) {
			rs.SQLRunning, rs.LastSQLErrno, rs.LastSQLError = "No", 1062, "Duplicate entry"
		})
		_, j := g.finish(store.JobFailed)
		if !strings.HasPrefix(j.Error, "Perbaikan sambungan replikasi rep-b dihentikan karena thread SQL berhenti karena error: ") ||
			!strings.Contains(j.Error, "1062") || !strings.HasSuffix(j.Error, "jalankan Resync ulang.") {
			t.Fatalf("error = %q", j.Error)
		}
		if g.b.count("mysql.setReplicationAccount")+g.b.count("mysql.startReplica") != 0 || len(g.accountRows(g.b)) != 1 {
			t.Fatal("the job went on")
		}
	})
	t.Run("stops on an error after the change", func(t *testing.T) {
		g := newRepairRig(t)
		g.b.on("mysql.setReplicationAccount", func(json.RawMessage) (any, error) {
			g.link.set(func(rs *proto.ReplicaStatus) {
				*rs = goodLink()
				rs.SQLRunning, rs.LastSQLErrno, rs.LastSQLError = "No", 1062, "Duplicate entry"
			})
			return g.link.get(), nil
		})
		id, _ := g.finish(store.JobSucceeded)
		log := g.e.jobLog(id)
		want := "Sambungan replikasi rep-b sudah diperbaiki, tetapi perubahan belum diterapkan karena thread SQL " +
			"berhenti. Lihat sebabnya di halaman replika itu."
		if !strings.Contains(log, want) || strings.Contains(log, "Replika mengejar perubahan") {
			t.Fatalf("log = %s", log)
		}
	})
	t.Run("both stopped after the change", func(t *testing.T) {
		g := newRepairRig(t)
		stopped := goodLink()
		stopped.IORunning, stopped.SQLRunning = "No", "No"
		g.b.on("mysql.setReplicationAccount", func(json.RawMessage) (any, error) {
			g.link.set(func(rs *proto.ReplicaStatus) { *rs = stopped })
			return stopped, nil
		})
		g.b.fail("mysql.startReplica", "START REPLICA: gagal")
		_, j := g.finish(store.JobFailed)
		if !strings.Contains(j.Error, "belum terbukti dalam 1 menit") {
			t.Fatalf("error = %q", j.Error)
		}
	})
}

// A promote that was sent and is not finished keeps the master from getting
// anything attached to it, also by the repair and its Ulangi.
func TestRepairLinkRefusedWhileMasterReplaced(t *testing.T) {
	g := newRepairRig(t)
	e := g.e
	g.m.fail("mysql.ensureReplicaAccount", "akses ditolak")
	id, _ := g.finish(store.JobFailed)
	g.plantPlanned(`{"master_server_id":%d,"candidate_server_id":%d,"promotion_id":%d,"promote_sent":true}`, nil)
	if o := g.offer(); o.State != RepairBusy {
		t.Fatalf("offer = %+v", o)
	}
	_, err := e.r.StartRepairLink(context.Background(), g.b.id, "operator")
	if err == nil || !strings.Contains(err.Error(), "Perbaiki sambungan replikasi") || err.Error() == textRepairUnavailable {
		t.Fatalf("start = %v", err)
	}
	if rerr := e.r.Retry(id, JobAck{}); rerr == nil || rerr.Error() != err.Error() {
		t.Fatalf("retry = %v, want %v", rerr, err)
	}
}

// wantAddress: the panel's record and rep-b's certificate both hold ip.
func (g *repairRig) wantAddress(ip string) {
	t := g.e.t
	t.Helper()
	srv, err := g.e.st.GetServer(g.b.id)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := g.e.st.GetServerTLS(g.b.id)
	if err != nil {
		t.Fatal(err)
	}
	if srv.Address != ip || !CertNamesHost(cert.Hosts, ip) {
		t.Fatalf("address %s, certificate %v, want %s", srv.Address, cert.Hosts, ip)
	}
}

// The address changes again after an attempt that already recorded the new
// one and then failed: the next run, "Ulangi" or a new job, follows it.
func TestRepairLinkAddressChangesBetweenAttempts(t *testing.T) {
	for _, then := range []string{"10.0.0.3", "10.0.0.12"} {
		for _, how := range []string{"Ulangi", "new job"} {
			t.Run(how+" "+then, func(t *testing.T) {
				g := newRepairRig(t)
				e := g.e
				g.moved()
				g.m.fail("mysql.ensureReplicaAccount", "cadangan sedang berjalan")
				id, _ := g.finish(store.JobFailed)
				g.wantAddress("10.0.0.9")
				g.movedTo(then)
				g.m.reply("mysql.ensureReplicaAccount", proto.EnsureReplicaAccountResult{Created: true})
				if how == "Ulangi" {
					if err := e.r.Retry(id, JobAck{}); err != nil {
						t.Fatal(err)
					}
					e.waitJob(id, store.JobSucceeded)
					e.waitIdle(id)
				} else {
					g.finish(store.JobSucceeded)
				}
				g.wantAddress(then)
				if acc := g.activeAccount(g.b); acc.Host != then {
					t.Fatalf("account = %+v", acc)
				}
			})
		}
	}
}

// The address is right but the certificate names another: it is reinstalled.
func TestRepairLinkReinstallsStaleCertificate(t *testing.T) {
	g := newRepairRig(t)
	g.moved()
	g.finish(store.JobSucceeded)
	if err := g.e.st.SetServerAddress(g.b.id, "10.0.0.3"); err != nil {
		t.Fatal(err)
	}
	g.movedTo("10.0.0.3")
	g.link.set(func(rs *proto.ReplicaStatus) { *rs = refusedLink() })
	g.report(refusedLink())
	g.b.on("mysql.setReplicationAccount", func(json.RawMessage) (any, error) {
		g.link.set(func(rs *proto.ReplicaStatus) { *rs = goodLink() })
		return goodLink(), nil
	})
	g.finish(store.JobSucceeded)
	g.wantAddress("10.0.0.3")
}

// An address the operator set, which the panel never wrote, stays.
func TestRepairLinkKeepsOperatorAddress(t *testing.T) {
	g := newRepairRig(t)
	if err := g.e.st.SetServerAddress(g.b.id, "10.0.0.50"); err != nil {
		t.Fatal(err)
	}
	g.moved()
	g.finish(store.JobSucceeded)
	if srv, _ := g.e.st.GetServer(g.b.id); srv.Address != "10.0.0.50" {
		t.Fatalf("address = %s", srv.Address)
	}
}

// Once the job started replication, no later text says nothing was changed.
func TestRepairLinkNoNothingChangedAfterStart(t *testing.T) {
	g := newRepairRig(t)
	if err := g.e.st.SetReplicaPaused(g.b.id, true); err != nil {
		t.Fatal(err)
	}
	g.link.set(func(rs *proto.ReplicaStatus) { rs.IORunning, rs.SQLRunning = "No", "No" })
	g.report(g.link.get())
	g.b.on("mysql.startReplica", func(json.RawMessage) (any, error) {
		// The replica follows another source by the next read.
		g.link.set(func(rs *proto.ReplicaStatus) { rs.SQLRunning, rs.SourceHost = "Yes", "10.0.0.77" })
		return g.link.get(), nil
	})
	id, j := g.finish(store.JobFailed)
	if strings.Contains(j.Error, "Belum ada") || strings.Contains(g.e.jobLog(id), "Belum ada") {
		t.Fatalf("error = %q", j.Error)
	}
}

// The start was accepted but the applier does not run and names no error.
func TestRepairLinkApplierNotRunningAfterStart(t *testing.T) {
	g := newRepairRig(t)
	if err := g.e.st.SetReplicaPaused(g.b.id, true); err != nil {
		t.Fatal(err)
	}
	g.link.set(func(rs *proto.ReplicaStatus) { rs.IORunning, rs.SQLRunning = "No", "No" })
	g.report(g.link.get())
	g.b.on("mysql.startReplica", func(json.RawMessage) (any, error) { return g.link.get(), nil })
	_, j := g.finish(store.JobFailed)
	want := "Perbaikan sambungan replikasi rep-b dihentikan: Start replika sudah dikirim, tetapi thread SQL belum " +
		"berjalan dan MySQL tidak menyebut sebabnya. Akun replikanya tidak diganti pada percobaan ini. Buka halaman " +
		"replika itu untuk melihat keadaannya, lalu tekan Ulangi di pekerjaan perbaikan ini; bila tetap begitu, " +
		"jalankan Resync ulang."
	if j.Error != want || g.b.count("mysql.setReplicationAccount") != 0 {
		t.Fatalf("error = %q", j.Error)
	}
}

// A refused account keeps refusing a planned promote when the button is not
// offered; only the button's name leaves the text.
func TestPlannedPromoteRefusedWithoutRepairButton(t *testing.T) {
	g := newRepairRig(t)
	v := replicaView(masterGTID, masterGTID)
	rs := refusedLink()
	v.Snap.Replica, v.Snap.SourcePin = &rs, "10.0.0.77:3306"
	g.h.set(g.b.id, v)
	if o := g.offer(); o.State != RepairOtherSource {
		t.Fatalf("offer = %+v", o)
	}
	view, err := g.e.r.PromoteView(context.Background(), g.m.id)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(view.Candidates, func(x Candidate) bool { return x.ServerID == g.b.id })
	want := "Master menolak akun replikasi replika ini (error 1045), jadi ia tidak lagi menerima perubahan. " +
		"Buka halaman replika ini dan perbaiki sambungan replikasinya sebelum promote terencana."
	if c := view.Candidates[i]; c.Eligible || c.Reason != want {
		t.Fatalf("candidate = %v %q", c.Eligible, c.Reason)
	}
	if _, err := g.e.r.StartPromote(context.Background(),
		PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.b.id}); err == nil ||
		!strings.Contains(err.Error(), want) {
		t.Fatalf("start = %v", err)
	}
}

// unknownListed makes the panel read, on the master, an account of serverID
// it does not record.
func (g *repairRig) unknownListed(serverID int64, sessions int) {
	g.e.t.Helper()
	listed(g.m, proto.ReplicaAccount{Name: fmt.Sprintf("dbpanel_r%d_0000abcd", serverID), Host: "10.0.0.3",
		Sessions: sessions})
	if err := g.e.r.ReadMasterAccounts(context.Background(), g.m.id); err != nil {
		g.e.t.Fatal(err)
	}
}

// A panel restored from a backup older than a repair records an account the
// replica no longer uses: the one it does use is unknown to it (ruling R338).
func TestRepairOfferedForUnknownAccountInUse(t *testing.T) {
	g := newRepairRig(t)
	g.report(goodLink())
	if o := g.offer(); o.State != RepairNotNeeded {
		t.Fatalf("healthy: %+v", o)
	}
	g.unknownListed(g.b.id, 0)
	if o := g.offer(); o.State != RepairNotNeeded {
		t.Errorf("unknown account without sessions: %+v", o)
	}
	g.unknownListed(g.b.id+1000, 1)
	if o := g.offer(); o.State != RepairNotNeeded {
		t.Errorf("unknown account of another server: %+v", o)
	}
	g.unknownListed(g.b.id, 1)
	o := g.offer()
	if o.State != RepairOffered || !o.OldAccountKnown || !o.UnknownInUse || o.Text != "" {
		t.Fatalf("offer = %+v", o)
	}
	want := "Panel akan membuat akun replikasi baru untuk rep-b di master db-master, memasangnya di replika, lalu " +
		"menghapus akun lama yang tercatat di panel; akun yang tidak tercatat tetap ada di master dan disebut di halaman " +
		"master. Data tidak dihapus dan aplikasi di master tidak terganggu."
	if text := RepairDialogText("rep-b", "db-master", o.OldAccountKnown, o.UnknownInUse); text != want {
		t.Errorf("dialog = %q", text)
	}
	// Without a recorded account the dialog keeps its own words.
	if text := RepairDialogText("rep-b", "db-master", false, true); text != RepairDialogText("rep-b", "db-master", false, false) {
		t.Errorf("dialog without a recorded account = %q", text)
	}
	g.finish(store.JobSucceeded)
	if d := g.dropped(); !slices.Equal(d, []string{g.old.Name}) {
		t.Errorf("dropped = %v", d)
	}
}

// Every refusal keeps priority over the unknown account.
func TestUnknownAccountKeepsRefusals(t *testing.T) {
	n := 0
	for _, c := range offerCases() {
		if c.want == RepairOffered || c.want == RepairNotNeeded {
			continue
		}
		n++
		t.Run(c.name, func(t *testing.T) {
			g := newRepairRig(t)
			g.unknownListed(g.b.id, 1)
			c.setup(g)
			if o := g.offer(); o.State != c.want {
				t.Fatalf("state = %d, want %d", o.State, c.want)
			}
		})
	}
	if n == 0 {
		t.Fatal("no refusal case")
	}
	// The promote window.
	g := newRepairRig(t)
	g.unknownListed(g.b.id, 1)
	if err := g.e.st.CreateJob(store.Job{ID: "p1", Kind: KindPromotePlanned, ServerID: g.m.id, TopologyID: g.topo.ID,
		ParamsJSON: "{}", CreatedAt: time.Now()}, []string{"x"}); err != nil {
		t.Fatal(err)
	}
	if o := g.offer(); o.State != RepairBusy {
		t.Fatalf("promote open: state = %d", o.State)
	}
}
