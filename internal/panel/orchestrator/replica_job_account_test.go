package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Commands that change a target; none may be sent before its account is
// proven.
var targetChanges = []string{"mysql.install", "mysql.configure", "mysql.resetReplica", "mysql.dropDatabases",
	"mysql.cloneFrom", "mysql.dumpFrom", "mysql.configureReplication", "mysql.stopReplica"}

func wantUntouched(t *testing.T, r *fakeAgent) {
	t.Helper()
	for _, cmd := range targetChanges {
		if n := r.count(cmd); n != 0 {
			t.Errorf("target received %s %d times", cmd, n)
		}
	}
}

// exec runs query on the store's file.
func (e *env) exec(query string) {
	e.t.Helper()
	db, err := sql.Open("sqlite", "file:"+e.dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		e.t.Error(err)
		return
	}
	defer db.Close()
	if _, err := db.Exec(query); err != nil {
		e.t.Error(err)
	}
}

// accounts is the account rows of server.
func (e *env) accounts(topoID, serverID int64) []store.ReplicaAccount {
	e.t.Helper()
	rows, err := e.st.ReplicaAccounts(topoID)
	if err != nil {
		e.t.Fatal(err)
	}
	return slices.DeleteFunc(rows, func(a store.ReplicaAccount) bool { return a.ServerID != serverID })
}

// oldAccount is an active account of serverID from an earlier job.
func (e *env) oldAccount(topo store.Topology, serverID int64) store.ReplicaAccount {
	e.t.Helper()
	enc, err := e.box.Seal([]byte("OldAccountPassword012345"))
	if err != nil {
		e.t.Fatal(err)
	}
	acc, err := e.st.AddReplicaAccount(store.ReplicaAccount{TopologyID: topo.ID, ServerID: serverID, ServerName: "replica1",
		Name: fmt.Sprintf("dbpanel_r%d_00000000", serverID), Host: "10.0.0.2", PasswordEnc: enc, CreatedAt: time.Now()})
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.st.ActivateReplicaAccount(acc.ID, time.Now()); err != nil {
		e.t.Fatal(err)
	}
	if err := e.st.SetAccountEnsured(acc.ID, topo.MasterServerID, time.Now()); err != nil {
		e.t.Fatal(err)
	}
	return acc
}

func (e *env) startCreate(m, r *fakeAgent, dbs ...string) string {
	e.t.Helper()
	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
		MasterServerID: m.id, TargetServerID: r.id, Databases: dbs, ConfirmWipe: true})
	if err != nil {
		e.t.Fatalf("StartCreateReplica: %v", err)
	}
	return id
}

func (e *env) startResync(r *fakeAgent, wipe ...string) string {
	e.t.Helper()
	id, err := e.r.StartResync(context.Background(), ResyncParams{ServerID: r.id, WipeList: wipe})
	if err != nil {
		e.t.Fatalf("StartResync: %v", err)
	}
	return id
}

func (e *env) retry(id string) {
	e.t.Helper()
	if err := e.r.Retry(id, JobAck{Confirmed: true}); err != nil {
		e.t.Fatalf("Retry: %v", err)
	}
}

// failedIn waits for the job to fail and checks the step it failed in.
func (e *env) failedIn(id, step string) store.Job {
	e.t.Helper()
	j, steps := e.waitJob(id, store.JobFailed)
	if got := steps[j.CurrentStep].Name; got != step {
		e.t.Fatalf("failed in %q (%s), want %q", got, j.Error, step)
	}
	return j
}

func TestCreateReplicaStepNames(t *testing.T) {
	want := []string{"Periksa master", "Periksa server tujuan", "Buat akun replikasi", "Pasang MySQL", "Siapkan replika",
		"Salin data", "Pasang sertifikat MySQL", "Sambungkan replikasi", "Verifikasi"}
	if got := createReplicaStepNames(); !slices.Equal(got, want) {
		t.Errorf("create steps = %q", got)
	}
	want = slices.Delete(slices.Clone(want), 3, 4)
	if got := resyncStepNames(); !slices.Equal(got, want) {
		t.Errorf("resync steps = %q", got)
	}
	jr := &jobRun{}
	for _, c := range []struct {
		steps []step
		names []string
	}{{jr.createReplicaSteps(), createReplicaStepNames()}, {jr.resyncReplicaSteps(), resyncStepNames()}} {
		var titles []string
		for _, s := range c.steps {
			titles = append(titles, s.title)
		}
		if !slices.Equal(titles, c.names) {
			t.Errorf("steps = %q, names %q", titles, c.names)
		}
	}
}

func TestCreateReplicaLoginTestFailsBeforeAnythingDestroyed(t *testing.T) {
	const want = "Master melihat replika ini dari alamat 203.0.113.7, sedangkan replika menyambung dari alamat 10.0.0.5."
	check := func(t *testing.T, e *env, id string, m, r *fakeAgent, topo store.Topology, keep int) {
		t.Helper()
		j := e.failedIn(id, "Buat akun replikasi")
		if !strings.HasPrefix(j.Error, "Replika ") || !strings.Contains(j.Error, want) {
			t.Fatalf("error = %q, want P534", j.Error)
		}
		wantUntouched(t, r)
		rows := e.accounts(topo.ID, r.id)
		if len(rows) != keep+1 {
			t.Fatalf("accounts = %+v", rows)
		}
		if a := rows[keep]; a.State != store.AccountDrop || a.DroppedOn != m.id {
			t.Fatalf("new account = %+v, want dropped", a)
		}
		if m.count("mysql.dropReplicaAccount") != 1 {
			t.Fatalf("dropReplicaAccount sent %d times", m.count("mysql.dropReplicaAccount"))
		}
	}
	t.Run("create", func(t *testing.T) {
		e := newEnv(t)
		m, topo := e.readyMaster("db-master")
		r := e.replicaAgent("replica1", "dump")
		scriptSourceLogin(r, "203.0.113.7", "10.0.0.5", 1045)
		check(t, e, e.startCreate(m, r, "a"), m, r, topo, 0)
	})
	t.Run("resync", func(t *testing.T) {
		e := newEnv(t)
		m, topo := e.readyMaster("db-master")
		r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a"}}, "a")
		old := e.oldAccount(topo, r.id)
		scriptSourceLogin(r, "203.0.113.7", "10.0.0.5", 1045)
		check(t, e, e.startResync(r, "a"), m, r, topo, 1)
		if got := e.accounts(topo.ID, r.id)[0]; got.ID != old.ID || got.State != store.AccountActive {
			t.Fatalf("old account = %+v, want still active", got)
		}
	})
	t.Run("rebuild", func(t *testing.T) {
		g := rebuildRig(t)
		scriptSourceLogin(g.m, "203.0.113.7", "10.0.0.5", 1045)
		id, err := g.startRebuild()
		if err != nil {
			t.Fatal(err)
		}
		topo, err := g.e.st.GetTopology(g.topo.ID)
		if err != nil {
			t.Fatal(err)
		}
		g.c.reply("mysql.dropReplicaAccount", proto.DropReplicaAccountResult{})
		check(t, g.e, id, g.c, g.m, topo, 0)
		// Root's approval is read before the quarantined server is asked
		// to log in.
		cmds := g.m.cmds(0)
		if a, l := slices.Index(cmds, "mysql.rebuildApproval"), slices.Index(cmds, "mysql.testSourceLogin"); a < 0 || l < a {
			t.Fatalf("approval and login test order: %v", cmds)
		}
	})
}

func TestCreateReplicaNeedsMasterCert(t *testing.T) {
	t.Run("no certificate", func(t *testing.T) {
		e := newEnv(t)
		m, _ := e.masterWithoutCert("db-master")
		r := e.replicaAgent("replica1", "dump")
		j := e.failedIn(e.startCreate(m, r), "Periksa master")
		const want = "Master db-master belum punya sertifikat MySQL dari panel, jadi replika tidak bisa dibuat. Belum ada " +
			"data yang diubah. Buka halaman server db-master, jalankan Pasang sertifikat MySQL, lalu tekan Ulangi."
		if j.Error != want {
			t.Fatalf("error = %q", j.Error)
		}
		wantUntouched(t, r)
	})
	t.Run("store error", func(t *testing.T) {
		e := newEnv(t)
		m, _ := e.readyMaster("db-master")
		r := e.replicaAgent("replica1", "dump")
		m.on("mysql.status", func(json.RawMessage) (any, error) {
			e.exec(`DROP TABLE IF EXISTS server_tls`)
			return masterStatus(), nil
		})
		j := e.failedIn(e.startCreate(m, r), "Periksa master")
		if strings.Contains(j.Error, "belum punya sertifikat") || !strings.Contains(j.Error, "server_tls") {
			t.Fatalf("error = %q, want the store's", j.Error)
		}
		wantUntouched(t, r)
	})
}

func TestCreateReplicaOldTargetAgent(t *testing.T) {
	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "dump")
	r.oldAgent("mysql.testSourceLogin")
	j := e.failedIn(e.startCreate(m, r), "Buat akun replikasi")
	const want = "Agent di replica1 versi lama dan belum mengenal akun per replika. Belum ada data yang diubah."
	if !strings.HasPrefix(j.Error, want) {
		t.Fatalf("error = %q", j.Error)
	}
	wantUntouched(t, r)
}

// copyAccount checks the temporary account a copy read the master with.
func copyAccount(t *testing.T, m, r *fakeAgent, snapshot, shape, purpose, host string) {
	t.Helper()
	var snap proto.SnapshotParams
	r.params(snapshot, &snap)
	var cu proto.DumpUserParams
	m.params("mysql.createDumpUser", &cu)
	var du proto.DropUserParams
	m.params("mysql.dropUser", &du)
	if !regexp.MustCompile(shape).MatchString(cu.User) || cu.Purpose != purpose || cu.FromHost != host || !cu.RequireSSL {
		t.Fatalf("createDumpUser = %+v", cu)
	}
	if snap.User != cu.User || snap.Password != cu.Password || cu.Password == replPW {
		t.Fatalf("%s account %q, created %q", snapshot, snap.User, cu.User)
	}
	if du.User != cu.User || du.FromHost != host || m.count("mysql.createDumpUser") != m.count("mysql.dropUser") {
		t.Fatalf("dropUser = %+v (%d created, %d dropped)", du, m.count("mysql.createDumpUser"), m.count("mysql.dropUser"))
	}
}

func TestCopyAccountsUseProvenAddress(t *testing.T) {
	const nat = "10.9.0.7"
	for _, c := range []struct{ method, snapshot, shape, purpose string }{
		{"clone", "mysql.cloneFrom", `^dbpanel_klon_[0-9a-f]{8}$`, "clone"},
		{"dump", "mysql.dumpFrom", `^dbpanel_dump_[0-9a-f]{8}$`, ""},
	} {
		for _, end := range []string{"success", "failure", "cancel"} {
			t.Run(c.method+" "+end, func(t *testing.T) {
				e := newEnv(t)
				m, topo := e.readyMaster("db-master")
				r := e.replicaAgent("replica1", c.method)
				scriptSourceLogin(r, nat, "10.0.0.2", 0)
				switch end {
				case "failure":
					r.job(c.snapshot, func(*jobs.Job, json.RawMessage) (any, error) { return nil, errors.New("salin gagal") })
				case "cancel":
					r.blockingJob(c.snapshot)
				}
				id := e.startCreate(m, r)
				switch end {
				case "success":
					e.waitJob(id, store.JobSucceeded)
					if a := e.accounts(topo.ID, r.id); len(a) != 1 || a[0].Host != nat {
						t.Fatalf("accounts = %+v", a)
					}
				case "failure":
					e.failedIn(id, "Salin data")
				case "cancel":
					e.waitFor("copy started", func() bool { return r.startedJobs() == 1 })
					if err := e.r.Cancel(id); err != nil {
						t.Fatal(err)
					}
					e.waitJob(id, store.JobCanceled)
				}
				copyAccount(t, m, r, c.snapshot, c.shape, c.purpose, nat)
			})
		}
	}
}

func TestCopyAndReplicationAlwaysVerified(t *testing.T) {
	check := func(t *testing.T, r *fakeAgent, want ...string) {
		t.Helper()
		for _, cmd := range want {
			all := r.allParams(cmd)
			if len(all) == 0 {
				t.Errorf("no %s", cmd)
			}
			for _, raw := range all {
				if cmd == "mysql.configureReplication" {
					var p proto.ReplicationSourceParams
					json.Unmarshal([]byte(raw), &p)
					if !p.SSL || p.SSLCA != fakeCAPath || !p.VerifyServerCert {
						t.Errorf("%s = %s", cmd, raw)
					}
					continue
				}
				var p proto.SnapshotParams
				json.Unmarshal([]byte(raw), &p)
				if !p.SSL || p.SSLCA != fakeCAPath || !p.VerifyIdentity {
					t.Errorf("%s = %s", cmd, raw)
				}
			}
		}
	}
	noTLS := masterStatus()
	noTLS.TLSAvailable = false
	for _, method := range []string{"clone", "dump"} {
		t.Run("create "+method, func(t *testing.T) {
			e := newEnv(t)
			m, _ := e.readyMaster("db-master")
			m.reply("mysql.status", noTLS)
			r := e.replicaAgent("replica1", method)
			e.waitJob(e.startCreate(m, r), store.JobSucceeded)
			snapshot := map[string]string{"clone": "mysql.cloneFrom", "dump": "mysql.dumpFrom"}[method]
			check(t, r, snapshot, "mysql.configureReplication")
		})
	}
	t.Run("resync", func(t *testing.T) {
		e := newEnv(t)
		_, topo := e.readyMaster("db-master")
		r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a"}}, "a")
		e.waitJob(e.startResync(r, "a"), store.JobSucceeded)
		check(t, r, "mysql.dumpFrom", "mysql.configureReplication")
	})
	t.Run("rebuild", func(t *testing.T) {
		g := rebuildRig(t)
		id, err := g.startRebuild()
		if err != nil {
			t.Fatal(err)
		}
		g.e.waitJob(id, store.JobSucceeded)
		check(t, g.m, "mysql.cloneFrom", "mysql.configureReplication")
	})
	t.Run("add databases", func(t *testing.T) {
		e := newEnv(t)
		_, topo := e.readyMaster("db-master")
		r := e.followingReplica(topo, "a")
		id, err := e.r.StartAddDatabases(context.Background(), r.id, []string{"b"})
		if err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, store.JobSucceeded)
		check(t, r, "mysql.dumpFrom")
	})
}

func TestReplicaCertFailureFailsJob(t *testing.T) {
	const tail = " Perbaiki sebabnya, lalu tekan Ulangi; data yang sudah tersalin tidak disalin ulang."
	for _, c := range []struct{ name, agent, after string }{
		{"install refused", "gagal memuat sertifikat", ""},
		{"client certificates", "akun x@% " + proto.PhraseClientCertAccounts + " dengan ssl_ca lain",
			" Panel wajib memasang sertifikat MySQL di server ini"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			m, _ := e.readyMaster("db-master")
			r := e.replicaAgent("replica1", "dump")
			r.fail("mysql.tlsInstall", c.agent)
			id := e.startCreate(m, r)
			j := e.failedIn(id, "Pasang sertifikat MySQL")
			if !strings.HasPrefix(j.Error, "Sertifikat MySQL tidak bisa dipasang di replika replica1. Replikasi belum "+
				"disambungkan. Sebab: ") || !strings.Contains(j.Error, tail+c.after) || !strings.Contains(j.Error, c.agent[:10]) {
				t.Fatalf("error = %q", j.Error)
			}
			if c.after == "" && !strings.HasSuffix(j.Error, tail) {
				t.Fatalf("error = %q", j.Error)
			}
			if r.count("mysql.configureReplication") != 0 {
				t.Fatal("replication connected without the certificate")
			}
			r.scriptTLS()
			e.retry(id)
			e.waitJob(id, store.JobSucceeded)
			if n := r.count("mysql.dumpFrom"); n != 1 {
				t.Fatalf("dumpFrom sent %d times", n)
			}
		})
	}
}

func TestConnectEnsuresAccountFirst(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "dump")
	var mu sync.Mutex
	var rows []store.ReplicaAccount
	var src proto.ReplicationSourceParams
	var before []string
	r.on("mysql.configureReplication", func(raw json.RawMessage) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		json.Unmarshal(raw, &src)
		rows, _ = e.st.ReplicaAccounts(topo.ID)
		e.seqMu.Lock()
		before = slices.Clone(e.seq)
		e.seqMu.Unlock()
		return proto.ReplicaStatus{IORunning: "No", SQLRunning: "No"}, nil
	})
	r.reply("mysql.startReplica", proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes", SSLVerifyServerCert: true})
	e.waitJob(e.startCreate(m, r), store.JobSucceeded)
	mu.Lock()
	defer mu.Unlock()
	if len(rows) != 1 || rows[0].State != store.AccountActive {
		t.Fatalf("rows when configureReplication arrived = %+v", rows)
	}
	var ens proto.EnsureReplicaAccountParams
	m.params("mysql.ensureReplicaAccount", &ens)
	if src.User != rows[0].Name || src.User != ens.Name || src.Password != ens.Password || src.User == topo.ReplUser ||
		src.Password == replPW {
		t.Fatalf("source %q, account %q", src.User, ens.Name)
	}
	// Ensured once by "Buat akun replikasi" and again right before the
	// replica is pointed at the master.
	last := -1
	n := 0
	for i, c := range before {
		if c == "db-master mysql.ensureReplicaAccount" {
			last, n = i, n+1
		}
	}
	if n != 2 || last < slices.Index(before, "replica1 mysql.tlsInstall") {
		t.Fatalf("commands before configureReplication: %v", before)
	}
}

func TestVerifyUnprovenLinkStopsReplication(t *testing.T) {
	unproven := func(t *testing.T, set func(r *fakeAgent), said string) {
		e := newEnv(t)
		_, topo := e.readyMaster("db-master")
		e.r.verifyIOWait = 100 * time.Millisecond
		r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a"}}, "a")
		old := e.oldAccount(topo, r.id)
		set(r)
		j := e.failedIn(e.startResync(r, "a"), "Verifikasi")
		want := "Replikasi di replica1 dihentikan: sambungan ke master db-master belum terbukti memakai sertifikat yang " +
			"benar dalam 1 menit. Pesan MySQL: "
		const tail = ". Pastikan jam kedua server benar, lalu buka halaman server db-master dan jalankan Pasang " +
			"sertifikat MySQL bila masa berlakunya habis atau alamatnya salah. Sesudah itu tekan Ulangi."
		if !strings.HasPrefix(j.Error, want) || !strings.HasSuffix(j.Error, tail) || !strings.Contains(j.Error, said) {
			t.Fatalf("error = %q", j.Error)
		}
		if r.count("mysql.stopReplica") == 0 {
			t.Fatal("replication not stopped")
		}
		if a := e.accounts(topo.ID, r.id); len(a) != 2 || a[0].ID != old.ID || a[0].State != store.AccountActive ||
			a[1].State != store.AccountActive {
			t.Fatalf("accounts = %+v", a)
		}
		if e.replica(r.id).TLSVerified {
			t.Fatal("marked verified")
		}
	}
	t.Run("still connecting", func(t *testing.T) {
		unproven(t, func(r *fakeAgent) {
			st := proto.ReplicaStatus{SourceHost: "10.0.0.1", SourcePort: 3306, IORunning: "Connecting", SQLRunning: "Yes",
				SSLVerifyServerCert: true}
			r.reply("mysql.startReplica", st)
			r.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", ServerID: 77, ServerUUID: targetUUID, Replica: &st})
		}, "thread IO Connecting")
	})
	t.Run("certificate refused", func(t *testing.T) {
		unproven(t, func(r *fakeAgent) {
			r.fail("mysql.startReplica", "replikasi gagal membaca dari master (error IO 2026: SSL connection error)")
			r.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", ServerID: 77, ServerUUID: targetUUID,
				Replica: &proto.ReplicaStatus{SourceHost: "10.0.0.1", SourcePort: 3306, IORunning: "Connecting",
					SQLRunning: "Yes", LastIOErrno: 2026, LastIOError: "SSL connection error", SSLVerifyServerCert: true}})
		}, "error 2026")
	})
	t.Run("proven", func(t *testing.T) {
		e := newEnv(t)
		m, topo := e.readyMaster("db-master")
		r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a"}}, "a")
		old := e.oldAccount(topo, r.id)
		e.waitJob(e.startResync(r, "a"), store.JobSucceeded)
		a := e.accounts(topo.ID, r.id)
		if len(a) != 2 || a[0].ID != old.ID || a[0].State != store.AccountDrop || a[0].DroppedOn != m.id ||
			a[1].State != store.AccountActive {
			t.Fatalf("accounts = %+v", a)
		}
		var drop proto.DropReplicaAccountParams
		m.params("mysql.dropReplicaAccount", &drop)
		if drop.Name != old.Name {
			t.Fatalf("dropped %q", drop.Name)
		}
		if !e.replica(r.id).TLSVerified {
			t.Fatal("not marked verified")
		}
	})
}

// failConnectOnce makes the replica's next "Sambungkan replikasi" fail
// after the copy and before the account is used: the CA file of that step
// (the second tlsTrust of a job) cannot be stored.
func failConnectOnce(r *fakeAgent) {
	var mu sync.Mutex
	n := 0
	r.on("mysql.tlsTrust", func(json.RawMessage) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		if n++; n == 2 {
			return nil, &commands.ParamError{Msg: "disk penuh"}
		}
		return proto.TLSTrustResult{CAPath: fakeCAPath}, nil
	})
}

func TestRetryMakesAccountAgain(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "dump")
	failConnectOnce(r)
	id := e.startCreate(m, r)
	e.failedIn(id, "Sambungkan replikasi")
	a := e.accounts(topo.ID, r.id)
	if len(a) != 1 || a[0].State != store.AccountDrop {
		t.Fatalf("accounts after the failure = %+v", a)
	}
	e.retry(id)
	e.waitJob(id, store.JobSucceeded)
	b := e.accounts(topo.ID, r.id)
	if len(b) != 2 || b[1].State != store.AccountActive || b[1].Name == a[0].Name {
		t.Fatalf("accounts after Ulangi = %+v", b)
	}
	var src proto.ReplicationSourceParams
	r.params("mysql.configureReplication", &src)
	if src.User != b[1].Name || r.count("mysql.dumpFrom") != 1 {
		t.Fatalf("source %q, %d dumps", src.User, r.count("mysql.dumpFrom"))
	}
}

func TestAccountFailureAfterCopyClaimsNothing(t *testing.T) {
	for _, c := range []struct {
		name  string
		set   func(m, r *fakeAgent)
		cause string
	}{
		{"P534", func(_, r *fakeAgent) { scriptSourceLogin(r, "203.0.113.7", "10.0.0.5", 1045) }, "master menolak akun baru"},
		{"P535", func(_, r *fakeAgent) { r.fail("mysql.testSourceLogin", "koneksi ditolak") }, "koneksi ditolak"},
		{"P536", func(_, r *fakeAgent) { scriptSourceLogin(r, "localhost", "127.0.0.1", 0) }, "tidak bisa dipastikan"},
		{"P538", func(m, _ *fakeAgent) { m.fail("mysql.ensureReplicaAccount", proto.PhraseAccountBlocked) },
			"menahan perubahan akun"},
		{"P556", func(m, _ *fakeAgent) { m.oldAgent("mysql.ensureReplicaAccount") }, "agent di db-master versi lama"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			m, _ := e.readyMaster("db-master")
			r := e.replicaAgent("replica1", "dump")
			failConnectOnce(r)
			id := e.startCreate(m, r)
			e.failedIn(id, "Sambungkan replikasi")
			c.set(m, r)
			e.retry(id)
			j := e.failedIn(id, "Sambungkan replikasi")
			const head = "Pekerjaan di replica1 berhenti karena akun replikasi atau alamatnya belum bisa dipakai di master " +
				"db-master. Sebab: "
			if !strings.HasPrefix(j.Error, head) || !strings.HasSuffix(j.Error, ". Perbaiki sebabnya, lalu tekan Ulangi.") ||
				!strings.Contains(j.Error, c.cause) {
				t.Fatalf("error = %q", j.Error)
			}
			if strings.Contains(j.Error, "Belum ada") || strings.Contains(j.Error, "tidak ada yang diubah") {
				t.Fatalf("error claims nothing happened: %q", j.Error)
			}
			if r.count("mysql.configureReplication") != 0 {
				t.Fatal("replication connected")
			}
		})
	}
}

func TestAddDatabasesNeedsMasterCert(t *testing.T) {
	start := func(e *env, r *fakeAgent) string {
		e.t.Helper()
		id, err := e.r.StartAddDatabases(context.Background(), r.id, []string{"b"})
		if err != nil {
			e.t.Fatalf("StartAddDatabases: %v", err)
		}
		return id
	}
	untouched := func(t *testing.T, r *fakeAgent) {
		t.Helper()
		wantUntouched(t, r)
		if r.count("mysql.setReplicationFilter")+r.count("mysql.startUntil") != 0 {
			t.Errorf("replica changed: %v", r.cmds(0))
		}
	}
	t.Run("no certificate", func(t *testing.T) {
		e := newEnv(t)
		_, topo := e.masterWithoutCert("db-master")
		r := e.followingReplica(topo, "a")
		j := e.failedIn(start(e, r), "Menunggu replika menyusul")
		const want = "Master db-master belum punya sertifikat MySQL dari panel, jadi database tidak bisa ditambahkan ke " +
			"replika replica1. Belum ada data yang diubah. Buka halaman server db-master, jalankan Pasang sertifikat " +
			"MySQL, lalu tekan Ulangi."
		if j.Error != want {
			t.Fatalf("error = %q", j.Error)
		}
		untouched(t, r)
	})
	for _, c := range []struct{ name, seen, local, want string }{
		{"address unsure", "localhost", "127.0.0.1", "Alamat IP replika replica1 menurut master tidak bisa dipastikan"},
		{"master unreachable", "", "", "Server replica1 tidak bisa menghubungi MySQL master db-master"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			_, topo := e.readyMaster("db-master")
			r := e.followingReplica(topo, "a")
			if c.seen == "" {
				r.fail("mysql.testSourceLogin", "koneksi ditolak")
			} else {
				scriptSourceLogin(r, c.seen, c.local, 0)
			}
			j := e.failedIn(start(e, r), "Menunggu replika menyusul")
			if !strings.HasPrefix(j.Error, c.want) {
				t.Fatalf("error = %q", j.Error)
			}
			untouched(t, r)
		})
	}
	t.Run("retry after the drop", func(t *testing.T) {
		e := newEnv(t)
		m, topo := e.readyMaster("db-master")
		r := e.followingReplica(topo, "a")
		replicaHas(r, "a", "b")
		r.job("mysql.dumpFrom", func(*jobs.Job, json.RawMessage) (any, error) { return nil, errors.New("salin gagal") })
		id := start(e, r)
		e.waitJob(id, store.JobWaiting)
		if err := approveShown(e.r, id, JobAck{Confirmed: true, TypedDatabases: []string{"b"}}); err != nil {
			t.Fatal(err)
		}
		e.failedIn(id, "Salin database baru")
		if r.count("mysql.dropDatabases") != 1 {
			t.Fatal("nothing dropped")
		}
		var cu proto.DumpUserParams
		m.params("mysql.createDumpUser", &cu)
		if cu.FromHost != "10.0.0.2" {
			t.Fatalf("dump account = %+v", cu)
		}
		scriptSourceLogin(r, "localhost", "127.0.0.1", 0)
		replicaHas(r, "a")
		e.retry(id)
		j := e.failedIn(id, "Salin database baru")
		if !strings.HasPrefix(j.Error, "Pekerjaan di replica1 berhenti karena akun replikasi atau alamatnya") ||
			!strings.Contains(j.Error, "tidak bisa dipastikan") || strings.Contains(j.Error, "Belum ada") {
			t.Fatalf("error = %q", j.Error)
		}
	})
}

// A job an older panel stored with fewer steps is never run. It fails with
// the step counts and the exit of its kind, its row leaves the running
// state, and that exit is not refused.
func TestStoredJobWithoutAccountStep(t *testing.T) {
	const old = ". Pekerjaan ini dibuat panel versi lama dan tidak bisa dilanjutkan. "
	const login = "; bila panel tidak bisa masuk ke MySQL server ini, klik Hubungkan MySQL di halaman server itu dulu."
	createSteps := []string{"Periksa master", "Periksa server tujuan", "Pasang MySQL", "Siapkan replika", "Salin data",
		"Pasang sertifikat MySQL", "Sambungkan replikasi", "Verifikasi"}
	resyncSteps := slices.Delete(slices.Clone(createSteps), 2, 3)
	// settle, when set, stores the end of the old master's quarantine as the
	// stored job had.
	var settle bool
	// run approves or retries the stored job and returns it once failed.
	run := func(t *testing.T, e *env, how, kind string, r *fakeAgent, topo store.Topology, st jobState, names []string,
		count string) store.Job {
		t.Helper()
		var err error
		mark := r.mark()
		status := store.JobRunning
		if how == "Setujui" {
			status = store.JobWaiting
		}
		e.storeOldJob("old", kind, r.id, topo.ID, names, st, 1, status)
		if settle {
			b, _ := json.Marshal(st)
			if err := e.st.SettleRebuild("old", string(b), r.id); err != nil {
				t.Fatal(err)
			}
		}
		if how == "Setujui" {
			err = approveShown(e.r, "old", JobAck{Confirmed: true})
		} else {
			e.r.Resume(context.Background())
			e.waitJob("old", store.JobFailed)
			err = e.r.Retry("old", JobAck{Confirmed: true})
		}
		if err != nil {
			t.Fatal(err)
		}
		var j store.Job
		e.waitFor("unrunnable", func() bool {
			j, _, err = e.st.GetJob("old")
			return err == nil && j.Status == store.JobFailed && strings.Contains(j.Error, count)
		})
		e.waitIdle("old")
		if got := r.cmds(mark); slices.ContainsFunc(got, func(c string) bool { return slices.Contains(targetChanges, c) }) {
			t.Fatalf("target received %v", got)
		}
		return j
	}
	for _, how := range []string{"Setujui", "Ulangi"} {
		t.Run("create "+how, func(t *testing.T) {
			e := newEnv(t)
			m, topo := e.readyMaster("db-master")
			r := e.replicaAgent("replica1", "dump")
			if _, err := e.st.AddReplica(topo.ID, r.id, nil); err != nil {
				t.Fatal(err)
			}
			st := jobState{MasterServerID: m.id, Method: "dump", WaitReason: WaitForeignSource}
			j := run(t, e, how, KindCreateReplica, r, topo, st, createSteps, "pekerjaan punya 8 tahap, diharapkan 9")
			want := old + "Mulai lagi Buat replika untuk server ini di halaman master" + login
			if !strings.HasSuffix(j.Error, want) {
				t.Errorf("error = %q", j.Error)
			}
			if rep := e.replica(r.id); rep.State != store.ReplicaFailed || rep.LastError != j.Error {
				t.Errorf("replica = %+v", rep)
			}
			e.waitJob(e.startCreate(m, r), store.JobSucceeded)
		})
		t.Run("resync "+how, func(t *testing.T) {
			e := newEnv(t)
			m, topo := e.readyMaster("db-master")
			r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a"}}, "a")
			if err := e.st.SetReplicaState(r.id, store.ReplicaResyncing, ""); err != nil {
				t.Fatal(err)
			}
			st := jobState{MasterServerID: m.id, Databases: []string{"a"}, Method: "dump", Resync: true,
				WaitReason: WaitForeignSource, WipeList: []string{"a"}}
			j := run(t, e, how, KindResyncReplica, r, topo, st, resyncSteps, "pekerjaan punya 7 tahap, diharapkan 8")
			want := old + "Tekan Resync ulang di halaman replika server ini" + login
			if !strings.HasSuffix(j.Error, want) {
				t.Errorf("error = %q", j.Error)
			}
			if rep := e.replica(r.id); rep.State != store.ReplicaFailed || rep.LastError != j.Error {
				t.Errorf("replica = %+v", rep)
			}
			e.waitJob(e.startResync(r, "a"), store.JobSucceeded)
		})
		for _, settled := range []bool{false, true} {
			t.Run(fmt.Sprintf("rebuild settled=%v %s", settled, how), func(t *testing.T) {
				g := rebuildRig(t)
				e := g.e
				if _, err := e.st.AddReplica(g.topo.ID, g.m.id, nil); err != nil {
					t.Fatal(err)
				}
				settle = settled
				t.Cleanup(func() { settle = false })
				prom, err := e.st.PromotionByOldMaster(g.m.id)
				if !settled && err != nil {
					t.Fatal(err)
				}
				topo, err := e.st.GetTopology(g.topo.ID)
				if err != nil {
					t.Fatal(err)
				}
				st := jobState{MasterServerID: g.c.id, Method: "clone", RebuildOldMaster: true, QuarantineEnded: settled,
					RebuildPromotionID: prom.ID, WaitReason: WaitForeignSource, AcceptConnections: true}
				j := run(t, e, how, KindCreateReplica, g.m, topo, st, createSteps, "pekerjaan punya 8 tahap, diharapkan 9")
				want := old + "Mulai lagi Bangun ulang sebagai replika di halaman server ini" + login
				if settled {
					want = old + "Tekan Resync ulang di halaman replika server ini" + login
				}
				if !strings.HasSuffix(j.Error, want) {
					t.Errorf("error = %q", j.Error)
				}
				if rep := e.replica(g.m.id); rep.State != store.ReplicaFailed {
					t.Errorf("replica = %+v", rep)
				}
				var id string
				if settled {
					id, err = e.r.StartResync(context.Background(), ResyncParams{ServerID: g.m.id})
				} else {
					id, err = g.startRebuild()
				}
				if err != nil {
					t.Fatalf("the named exit is refused: %v", err)
				}
				e.waitIdle(id)
			})
		}
	}
	// The change jobs' step lists never changed; a shorter one stands in.
	t.Run("add databases", func(t *testing.T) {
		e := newEnv(t)
		m, topo := e.readyMaster("db-master")
		r := e.followingReplica(topo, "a")
		if err := e.st.SetReplicaState(r.id, store.ReplicaChanging, ""); err != nil {
			t.Fatal(err)
		}
		st := jobState{MasterServerID: m.id, Databases: []string{"a"}, Change: []string{"b"}, WaitReason: WaitAddExisting}
		names := addDatabasesStepNames()[:5]
		e.storeOldJob("old", KindAddDatabases, r.id, topo.ID, names, st, 0, store.JobRunning)
		e.r.Resume(context.Background())
		e.waitJob("old", store.JobFailed)
		e.retry("old")
		var j store.Job
		e.waitFor("unrunnable", func() bool {
			var err error
			j, _, err = e.st.GetJob("old")
			return err == nil && j.Status == store.JobFailed && strings.Contains(j.Error, "pekerjaan punya 5 tahap, diharapkan 6")
		})
		e.waitIdle("old")
		want := old + "Buka halaman database replika ini dan tambahkan lagi database yang belum tercantum."
		if !strings.HasSuffix(j.Error, want) {
			t.Errorf("error = %q", j.Error)
		}
		if rep := e.replica(r.id); rep.State != store.ReplicaAttention {
			t.Errorf("replica = %+v", rep)
		}
		id, err := e.r.StartAddDatabases(context.Background(), r.id, []string{"b"})
		if err != nil {
			t.Fatalf("the named exit is refused: %v", err)
		}
		e.waitJob(id, store.JobSucceeded)
	})
	t.Run("remove databases", func(t *testing.T) {
		e := newEnv(t)
		m, topo := e.readyMaster("db-master")
		r := e.followingReplica(topo, "a", "b")
		if err := e.st.SetReplicaState(r.id, store.ReplicaChanging, ""); err != nil {
			t.Fatal(err)
		}
		st := jobState{MasterServerID: m.id, Databases: []string{"a", "b"}, Change: []string{"b"}}
		e.storeOldJob("old", KindRemoveDatabases, r.id, topo.ID, removeDatabasesStepNames()[:2], st, 0, store.JobRunning)
		e.r.Resume(context.Background())
		e.waitJob("old", store.JobFailed)
		e.retry("old")
		var j store.Job
		e.waitFor("unrunnable", func() bool {
			var err error
			j, _, err = e.st.GetJob("old")
			return err == nil && j.Status == store.JobFailed && strings.Contains(j.Error, "pekerjaan punya 2 tahap, diharapkan 3")
		})
		e.waitIdle("old")
		want := old + "Buka halaman database replika ini dan ulangi Lepas database untuk database yang masih tercantum."
		if !strings.HasSuffix(j.Error, want) {
			t.Errorf("error = %q", j.Error)
		}
		id, err := e.r.StartRemoveDatabases(context.Background(), r.id, []string{"b"}, false)
		if err != nil {
			t.Fatalf("the named exit is refused: %v", err)
		}
		e.waitJob(id, store.JobSucceeded)
	})
}

// P633: replication that could not be stopped is not claimed stopped.
func TestVerifyUnprovenLinkStopFails(t *testing.T) {
	e := newEnv(t)
	_, topo := e.readyMaster("db-master")
	e.r.verifyIOWait = 100 * time.Millisecond
	r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a"}}, "a")
	st := proto.ReplicaStatus{SourceHost: "10.0.0.1", SourcePort: 3306, IORunning: "Connecting", SQLRunning: "Yes",
		SSLVerifyServerCert: true}
	r.reply("mysql.startReplica", st)
	r.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", ServerID: 77, ServerUUID: targetUUID, Replica: &st})
	r.fail("mysql.stopReplica", "STOP REPLICA gagal")
	j := e.failedIn(e.startResync(r, "a"), "Verifikasi")
	const head = "Sambungan di replica1 ke master db-master belum terbukti memakai sertifikat yang benar dalam 1 menit, " +
		"dan perintah menghentikan replikasi gagal ("
	if !strings.HasPrefix(j.Error, head) || !strings.Contains(j.Error, "STOP REPLICA gagal") ||
		!strings.Contains(j.Error, "), jadi replikasi mungkin masih berjalan. Pesan MySQL: thread IO Connecting") ||
		!strings.HasSuffix(j.Error, "Sesudah itu tekan Ulangi.") || strings.Contains(j.Error, "dihentikan:") {
		t.Fatalf("error = %q", j.Error)
	}
}
