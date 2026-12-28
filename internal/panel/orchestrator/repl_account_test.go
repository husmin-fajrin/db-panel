package orchestrator

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
	"github.com/husmin-fajrin/db-panel/internal/secrets"
)

// seqIndex is the place of the first "<agent> <cmd>" in e.seq, or -1.
func seqIndex(e *env, agent, cmd string) int {
	e.seqMu.Lock()
	defer e.seqMu.Unlock()
	return slices.Index(e.seq, agent+" "+cmd)
}

func wantReplAccount(t *testing.T, fa *fakeAgent) {
	t.Helper()
	var ru proto.EnsureCheckAccountParams
	fa.params("mysql.ensureCheckAccount", &ru)
	if ru.Password != replPW {
		t.Fatalf("%s: ensureCheckAccount params = %+v", fa.name, ru)
	}
}

// A selective replica gets the check login right after it is made read-only
// (and pinned replica); a full replica gets it from the copy of the mysql
// schema. Both are asked again after the copy.
func TestCreateReplicaSelectiveMakesReplAccount(t *testing.T) {
	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "dump")
	r.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Series: "8.4", ServerID: 77, ServerUUID: targetUUID, TLSAvailable: true})
	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
		MasterServerID: m.id, TargetServerID: r.id, Databases: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	wantReplAccount(t, r)
	// Once before the copy and once after it, before the channel.
	if n := r.count("mysql.ensureCheckAccount"); n != 2 {
		t.Fatalf("ensureCheckAccount sent %d times", n)
	}
	cmds := r.cmds(0)
	if a, b := slices.Index(cmds, "mysql.setReadOnly"), slices.Index(cmds, "mysql.ensureCheckAccount"); a < 0 || b < a ||
		b > slices.Index(cmds, "mysql.dumpFrom") {
		t.Fatalf("ensureCheckAccount not between the lock and the copy: %v", cmds)
	}
	if strings.Contains(e.jobLog(id), replPW) {
		t.Fatal("job log holds the replication password")
	}
}

func TestCreateReplicaFullEnsuresCheckLoginOnlyAfterCopy(t *testing.T) {
	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "clone")
	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{MasterServerID: m.id, TargetServerID: r.id, ConfirmWipe: true})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	cmds := r.cmds(0)
	if n := r.count("mysql.ensureCheckAccount"); n != 1 ||
		slices.Index(cmds, "mysql.ensureCheckAccount") < slices.Index(cmds, "mysql.cloneFrom") {
		t.Fatalf("a full replica got ensureCheckAccount %d times: %v", n, cmds)
	}
}

// A selective replica's account is made first, while the agent still pins it
// replica; an ordinary failure does not stop the detach and leaves a warning
// for the page.
func TestDetachSelectiveMakesReplAccountFirst(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	r := e.followingReplica(topo, "a")
	r.reply("mysql.resetReplica", nil)
	r.reply("mysql.releaseRole", nil)
	r.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", TLSAvailable: true, ReadOnly: true, SuperReadOnly: true})
	m.detach()
	if _, err := e.r.DetachReplica(context.Background(), r.id); err != nil {
		t.Fatalf("DetachReplica: %v", err)
	}
	wantCmds(t, "replica", r.cmds(0), []string{"mysql.status", "mysql.ensureCheckAccount",
		"mysql.stopReplica", "mysql.resetReplica", "mysql.releaseRole"})
	wantReplAccount(t, r)
	if w := e.r.TakeControlWarning(r.id); w != "" {
		t.Fatalf("warning after a good account: %q", w)
	}
}

// replicaAddress is the address the master's agent stores for the replica.
func replicaAddress(t *testing.T, e *env, id int64) string {
	t.Helper()
	srv, err := e.st.GetServer(id)
	if err != nil || srv.Address == "" {
		t.Fatalf("server %d address %q: %v", id, srv.Address, err)
	}
	return srv.Address
}

// The master's agent can be told to forget the replica (its real address in
// the command).
func TestDetachReplAccountFailureWarns(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	r := e.followingReplica(topo, "a")
	r.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", ReadOnly: true, SuperReadOnly: true})
	r.reply("mysql.resetReplica", nil)
	r.reply("mysql.releaseRole", nil)
	r.fail("mysql.ensureCheckAccount", "tidak bisa")
	m.detach()
	if _, err := e.r.DetachReplica(context.Background(), r.id); err != nil {
		t.Fatalf("DetachReplica: %v", err)
	}
	if _, err := e.st.GetReplicaByServer(r.id); err == nil {
		t.Fatal("the row stands after the detach")
	}
	w := e.r.TakeControlWarning(r.id)
	addr := replicaAddress(t, e, r.id)
	if w != textDetachNoReplAccountStopped(addr) || strings.Contains(w, "<") ||
		!strings.Contains(w, "satu menit sesudah pelepasan ini") || !strings.Contains(w, "sudo dbpanel agent forget-replica "+addr) {
		t.Fatalf("warning = %q", w)
	}
	// The address is the panel's; the master's list may hold another.
	if !strings.Contains(w, "pakai alamat replika ini yang tertulis di pesan penolakan promote") {
		t.Fatalf("no way on when the address is not in the master's list: %q", w)
	}
	if e.r.TakeControlWarning(r.id) != "" {
		t.Fatal("the warning is shown twice")
	}
}

// The first status read failing (agent online, MySQL down) cannot have lifted
// anything: the detach goes on with the warning.
func TestDetachReplAccountStatusFailureGoesOn(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	r := e.followingReplica(topo, "a")
	r.fail("mysql.status", "MySQL tidak menjawab")
	r.reply("mysql.resetReplica", nil)
	r.reply("mysql.releaseRole", nil)
	m.detach()
	if _, err := e.r.DetachReplica(context.Background(), r.id); err != nil {
		t.Fatalf("DetachReplica: %v", err)
	}
	if _, err := e.st.GetReplicaByServer(r.id); err == nil {
		t.Fatal("the row stands after the detach")
	}
	wantCmds(t, "replica", r.cmds(0), []string{"mysql.status", "mysql.stopReplica", "mysql.resetReplica", "mysql.releaseRole"})
	if w := e.r.TakeControlWarning(r.id); !strings.Contains(w, "dbpanel_cek") || strings.Contains(w, "<") {
		t.Fatalf("warning = %q", w)
	}
}

// The warning is kept only once the detach has succeeded: a later step that
// refuses leaves the replica registered and no warning behind.
func TestDetachReplAccountWarningNotKeptWhenDetachFails(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	r := e.followingReplica(topo, "a")
	r.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", ReadOnly: true, SuperReadOnly: true})
	r.fail("mysql.ensureCheckAccount", "tidak bisa")
	r.fail("mysql.resetReplica", "RESET REPLICA gagal")
	m.detach()
	if _, err := e.r.DetachReplica(context.Background(), r.id); err == nil {
		t.Fatal("DetachReplica succeeded with a failing reset")
	}
	if _, err := e.st.GetReplicaByServer(r.id); err != nil {
		t.Fatalf("the row went: %v", err)
	}
	if w := e.r.TakeControlWarning(r.id); w != "" {
		t.Fatalf("warning kept for a detach that failed: %q", w)
	}
}

// An agent that is away is sent nothing: no login, and no warning about one.
func TestDetachReplAccountAgentAwaySkipped(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	r := e.followingReplica(topo, "a")
	r.detach()
	m.detach()
	res, err := e.r.DetachReplica(context.Background(), r.id)
	if err != nil {
		t.Fatalf("DetachReplica: %v", err)
	}
	if w := e.r.TakeControlWarning(r.id); w != res.Notice || strings.Contains(w, "dbpanel_cek") {
		t.Fatalf("warning = %q", w)
	}
}

// A failure that leaves the server writable (here the put-back text, and
// super_read_only reading OFF) fails the detach with the agent's text,
// before anything is stopped and before the row goes.
func TestDetachReplAccountPutBackFailureFailsDetach(t *testing.T) {
	const text = "akun replikasi dibuat, tetapi read_only server ini gagal dipasang kembali (x); jalankan: SET GLOBAL super_read_only = ON"
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	r := e.followingReplica(topo, "a")
	r.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", ReadOnly: true, SuperReadOnly: false})
	r.fail("mysql.ensureCheckAccount", text)
	m.detach()
	_, err := e.r.DetachReplica(context.Background(), r.id)
	if err == nil || !strings.Contains(err.Error(), "SET GLOBAL super_read_only = ON") || !strings.Contains(err.Error(), "Pesan dari agent") {
		t.Fatalf("DetachReplica = %v, want the agent's labelled text", err)
	}
	// The panel names the server and the way on, before the agent's words.
	if want := textDetachMaybeWritable(e.r.nameOf(r.id)); !strings.HasPrefix(err.Error(), want) ||
		!strings.Contains(want, "tekan Lepas replika lagi") {
		t.Fatalf("DetachReplica = %v, want it to start with %q", err, want)
	}
	if _, err := e.st.GetReplicaByServer(r.id); err != nil {
		t.Fatalf("the row went: %v", err)
	}
	wantCmds(t, "replica", r.cmds(0), []string{"mysql.status", "mysql.ensureCheckAccount", "mysql.status"})
}

func TestDetachFullGetsNoReplAccount(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	r := e.followingReplica(topo)
	r.reply("mysql.resetReplica", nil)
	r.reply("mysql.releaseRole", nil)
	m.detach()
	if _, err := e.r.DetachReplica(context.Background(), r.id); err != nil {
		t.Fatalf("DetachReplica: %v", err)
	}
	wantCmds(t, "replica", r.cmds(0), []string{"mysql.stopReplica", "mysql.resetReplica", "mysql.releaseRole"})
}

func startPlanned(t *testing.T, g *promoteRig) string {
	t.Helper()
	id, err := g.e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	return id
}

// Every other selective replica gets the account before the master is
// locked; the candidate (full) and a full replica get none.
func TestPromotePlannedMakesReplAccountOnSelectiveReplicas(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	if err := e.st.SetReplicaDatabases(g.b.id, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	g.b.reply("mysql.ensureCheckAccount", proto.EnsureCheckAccountResult{Created: true, LoginOK: true})
	id := startPlanned(t, g)
	e.waitJob(id, store.JobSucceeded)
	wantReplAccount(t, g.b)
	// A step that sent a command is not shown as skipped.
	if _, steps, err := e.st.GetJob(id); err != nil || steps[0].Status != store.StepDone ||
		steps[0].Message != "login pemeriksaan tersedia di replika lain: rep-b" {
		t.Fatalf("account step = %+v, %v", steps[0], err)
	}
	if g.c.count("mysql.ensureCheckAccount") != 0 || g.d.count("mysql.ensureCheckAccount") != 0 {
		t.Fatal("a full replica got ensureCheckAccount")
	}
	acc, lock := seqIndex(e, "rep-b", "mysql.ensureCheckAccount"), seqIndex(e, "db-master", "mysql.lockForPromote")
	if acc < 0 || lock < 0 || acc > lock {
		t.Fatalf("ensureCheckAccount at %d, lockForPromote at %d: the account must come first", acc, lock)
	}
}

// A partial candidate and another selective replica: both get it, the
// candidate first, and all before the lock.
func TestPromotePlannedPartialCandidateAndOtherSelective(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	for _, id := range []int64{g.c.id, g.b.id} {
		if err := e.st.SetReplicaDatabases(id, []string{"a"}); err != nil {
			t.Fatal(err)
		}
	}
	g.b.reply("mysql.ensureCheckAccount", proto.EnsureCheckAccountResult{Created: true, LoginOK: true})
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id, AcceptPartial: true})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	c, b, lock := seqIndex(e, "cand", "mysql.ensureCheckAccount"), seqIndex(e, "rep-b", "mysql.ensureCheckAccount"),
		seqIndex(e, "db-master", "mysql.lockForPromote")
	if c < 0 || b < c || lock < b {
		t.Fatalf("candidate %d, rep-b %d, lock %d: want candidate, other replica, lock", c, b, lock)
	}
}

// A replica that cannot get the account fails the promote at the first
// step, naming it, with nothing locked.
func TestPromotePlannedReplAccountFailureFailsBeforeLock(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	if err := e.st.SetReplicaDatabases(g.b.id, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	g.b.fail("mysql.ensureCheckAccount", "akun tidak bisa dibuat")
	id := startPlanned(t, g)
	j, _ := e.waitJob(id, store.JobFailed)
	e.waitIdle(id)
	if j.CurrentStep != 0 || !strings.Contains(j.Error, "rep-b") {
		t.Fatalf("job = step %d, error %q; want step 0 naming rep-b", j.CurrentStep, j.Error)
	}
	if g.m.count("mysql.lockForPromote") != 0 {
		t.Fatal("the master was locked")
	}
}

// An account that is already there is used as it is.
func TestPromotePlannedExistingReplAccountIsKept(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	if err := e.st.SetReplicaDatabases(g.b.id, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	g.b.fail("mysql.ensureCheckAccount", "akun 'dbpanel_cek'@'%' sudah ada di master yang dipin; agent tidak mengubah akun yang sudah ada")
	e.waitJob(startPlanned(t, g), store.JobSucceeded)
}

// A selective replica the user accepted as unreachable is skipped (nothing is
// sent to it) with a line in the job log; the promote goes on.
func TestPromotePlannedAcceptedUnreachableSelectiveSkipped(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	if err := e.st.SetReplicaDatabases(g.d.id, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	g.d.fail("mysql.probeSource", "tidak terjangkau")
	g.d.fail("mysql.ensureCheckAccount", "MySQL mati")
	g.offlineAtLock(g.d)
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id,
		AcceptUnreachable: []int64{g.d.id}})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	if n := g.d.count("mysql.ensureCheckAccount"); n != 0 {
		t.Fatalf("ensureCheckAccount sent %d times to the accepted unreachable replica", n)
	}
	if log := e.jobLog(id); !strings.Contains(log, "rep-d") || !strings.Contains(log, "tidak terjangkau") {
		t.Fatalf("job log does not name the skipped replica:\n%s", log)
	}
}

// A stored password the panel cannot open stops the account step before the
// agent is asked anything, so nothing can have been lifted: the detach goes
// on with the warning, whatever the server's flags read.
func TestDetachReplAccountPasswordUnreadableGoesOn(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	r := e.followingReplica(topo, "a")
	r.fail("mysql.status", "MySQL tidak menjawab")
	for _, cmd := range detachCmds {
		r.reply(cmd, nil)
	}
	m.detach()
	box, err := secrets.LoadOrCreate(filepath.Join(t.TempDir(), "other.key"))
	if err != nil {
		t.Fatal(err)
	}
	e.r.d.Secrets = box // another key: the stored password does not open
	if _, err := e.r.DetachReplica(context.Background(), r.id); err != nil {
		t.Fatalf("DetachReplica: %v", err)
	}
	wantCmds(t, "replica", r.cmds(0), detachCmds)
	if w := e.r.TakeControlWarning(r.id); !strings.Contains(w, "dbpanel_cek") {
		t.Fatalf("warning = %q", w)
	}
}

// The request's write deadline covers every call a detach can wait on.
func TestWaitDetachStopCoversAccountStep(t *testing.T) {
	if want := 2*sentStatusRead + 9*callTimeout; WaitDetachStop != want {
		t.Fatalf("WaitDetachStop = %v, want %v", WaitDetachStop, want)
	}
}

// A login that is there with another password does not stop the detach of a
// partial replica: nothing was changed, so the stopped detach's warning is
// shown and never P490.
func TestDetachLoginNotOK(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	r := e.followingReplica(topo, "a")
	// super_read_only OFF: P490 would be the answer to a failed command.
	r.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", ReadOnly: true})
	r.reply("mysql.resetReplica", nil)
	r.reply("mysql.releaseRole", nil)
	r.reply("mysql.ensureCheckAccount", proto.EnsureCheckAccountResult{Created: false, LoginOK: false})
	m.detach()
	if _, err := e.r.DetachReplica(context.Background(), r.id); err != nil {
		t.Fatalf("DetachReplica: %v", err)
	}
	if _, err := e.st.GetReplicaByServer(r.id); err == nil {
		t.Fatal("the row stands after the detach")
	}
	w := e.r.TakeControlWarning(r.id)
	if w != textDetachNoReplAccountStopped(replicaAddress(t, e, r.id)) ||
		!strings.HasPrefix(w, "Login pemeriksaan dbpanel_cek belum bisa dipakai di replika ini. ") {
		t.Fatalf("warning = %q", w)
	}
}

// Every way of copying ensures the check login on the replica before the
// channel is configured; a login that cannot be used stops the job there
// (P560), and the replica is not ready.
func TestConnectEnsuresCheckLoginForEveryCopy(t *testing.T) {
	for _, c := range []struct {
		name, method string
		dbs          []string
	}{
		{"clone", "clone", nil},
		{"full", "dump", nil},
		{"partial", "dump", []string{"a"}},
	} {
		for _, outcome := range []string{"ok", "login_ok=false", "error"} {
			t.Run(c.name+"/"+outcome, func(t *testing.T) {
				e := newEnv(t)
				m, _ := e.readyMaster("db-master")
				r := e.replicaAgent("replica1", c.method)
				r.on("mysql.ensureCheckAccount", func(json.RawMessage) (any, error) {
					// Only the call after the copy is the connect's.
					if r.count("mysql.dumpFrom")+r.count("mysql.cloneFrom") == 0 || outcome == "ok" {
						return proto.EnsureCheckAccountResult{Created: true, LoginOK: true}, nil
					}
					if outcome == "error" {
						return nil, &commands.ParamError{Msg: "MySQL menolak"}
					}
					return proto.EnsureCheckAccountResult{}, nil
				})
				id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
					MasterServerID: m.id, TargetServerID: r.id, Databases: c.dbs, ConfirmWipe: true})
				if err != nil {
					t.Fatal(err)
				}
				want := store.JobSucceeded
				if outcome != "ok" {
					want = store.JobFailed
				}
				j, _ := e.waitJob(id, want)
				cmds := r.cmds(0)
				copied := max(slices.Index(cmds, "mysql.dumpFrom"), slices.Index(cmds, "mysql.cloneFrom"))
				after := slices.Index(cmds[copied+1:], "mysql.ensureCheckAccount")
				connect := slices.Index(cmds[copied+1:], "mysql.configureReplication")
				if after < 0 || (outcome == "ok" && (connect < 0 || connect < after)) {
					t.Fatalf("after the copy: %v", cmds[copied+1:])
				}
				if outcome == "ok" {
					return
				}
				if connect >= 0 {
					t.Errorf("configureReplication sent: %v", cmds)
				}
				wantContains(t, j.Error, "Login pemeriksaan di replika replica1 belum bisa dipakai (",
					"), jadi replikasi belum disambungkan: tanpa login itu promote berikutnya akan ditolak. Tekan Ulangi.")
				if outcome == "error" {
					wantContains(t, j.Error, "MySQL menolak")
				}
				if rep, err := e.st.GetReplicaByServer(r.id); err == nil && rep.State == store.ReplicaReady {
					t.Error("the replica is ready")
				}
			})
		}
	}
}

// A login this command made and MySQL refused is never reported as an older
// one; a captured login that could not be checked names the account to drop;
// a login tried before TLS is there says so.
func TestCheckLoginCauses(t *testing.T) {
	const anonymous = "''@'localhost'"
	for _, c := range []struct {
		name string
		res  proto.EnsureCheckAccountResult
		want string
		// replica: the cause on a replica, where it differs from want.
		replica string
	}{
		{"just made", proto.EnsureCheckAccountResult{Created: true},
			"login itu baru saja dibuat tetapi ditolak MySQL di sana; periksa log MySQL di server itu", ""},
		{"captured", proto.EnsureCheckAccountResult{CapturedBy: anonymous},
			"akun ``@`localhost` di sana menangkap login dari server itu sendiri, jadi sandinya tidak bisa diperiksa; " +
				"jalankan sebagai root MySQL di server itu: DROP USER ``@`localhost`;",
			"akun ``@`localhost` di sana menangkap login dari server itu sendiri, dan login pemeriksaan yang ada tidak bisa " +
				"diperiksa; jangan mengubah akun di replika, jalankan Buat replika dari awal untuk server ini (salinannya " +
				"membuat login itu lagi). Bila tetap sama, login itu berasal dari master: sebagai root MySQL di server master " +
				"jalankan DROP USER 'dbpanel_cek'@'%'; lalu Siapkan master di sana, lalu Buat replika dari awal"},
		{"no TLS", proto.EnsureCheckAccountResult{NoTLS: true}, "MySQL di sana belum menawarkan TLS", ""},
		{"plugin MySQL 9 has not got", proto.EnsureCheckAccountResult{NativePlugin: true, PluginMissing: true},
			"login itu memakai plugin mysql_native_password, yang tidak ada di MySQL 9, dan panel tidak mengubah akun yang " +
				"sudah ada; di master ini sebagai root MySQL jalankan DROP USER IF EXISTS 'dbpanel_cek'@'%'; supaya login itu " +
				"dibuat lagi dengan caching_sha2_password",
			"login itu memakai plugin mysql_native_password, yang tidak ada di MySQL 9, dan panel tidak mengubah akun yang " +
				"sudah ada; jangan mengubah akun di replika. Di server master sebagai root MySQL jalankan DROP USER IF EXISTS " +
				"'dbpanel_cek'@'%'; lalu Siapkan ulang di halaman server master (tombol Siapkan sebagai master, di Tindakan " +
				"lanjutan), lalu jalankan Buat replika dari awal untuk server ini"},
		{"another account's plugin", proto.EnsureCheckAccountResult{PluginRefused: true},
			"MySQL di sana menolak login itu dengan error 1524 karena plugin suatu akun tidak ada, padahal akun " +
				"'dbpanel_cek'@'%' sendiri tidak memakai plugin yang hilang, dan akun mana yang dicocokkan MySQL tidak " +
				"diketahui; sebagai root MySQL di server itu jalankan SELECT user, host, plugin FROM mysql.user; lalu DROP USER " +
				"akun lain yang namanya kosong atau dbpanel_cek dan memakai mysql_native_password",
			"MySQL di sana menolak login itu dengan error 1524 karena plugin suatu akun tidak ada, padahal akun " +
				"'dbpanel_cek'@'%' sendiri tidak memakai plugin yang hilang, dan akun mana yang dicocokkan MySQL tidak " +
				"diketahui; jangan mengubah akun di replika, jalankan Buat replika dari awal untuk server ini. Bila tetap sama, " +
				"di server master sebagai root MySQL jalankan SELECT user, host, plugin FROM mysql.user; lalu DROP USER akun " +
				"lain yang namanya kosong atau dbpanel_cek dan memakai mysql_native_password, lalu Buat replika dari awal"},
	} {
		t.Run(c.name+"/master", func(t *testing.T) {
			e := newEnv(t)
			fa := e.connectedMaster("db-master")
			scriptPrepare(fa)
			fa.reply("mysql.ensureCheckAccount", c.res)
			id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
			if err != nil {
				t.Fatal(err)
			}
			j, _ := e.waitJob(id, store.JobFailed)
			wantContains(t, j.Error, "login pemeriksaan dbpanel_cek belum bisa dipakai di master ini (", c.want)
			if strings.Contains(j.Error, "persiapan sebelumnya") {
				t.Errorf("error %q speaks of an earlier preparation", j.Error)
			}
		})
		t.Run(c.name+"/replica", func(t *testing.T) {
			e := newEnv(t)
			m, _ := e.readyMaster("db-master")
			r := e.replicaAgent("replica1", "clone")
			r.reply("mysql.ensureCheckAccount", c.res)
			id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
				MasterServerID: m.id, TargetServerID: r.id, ConfirmWipe: true})
			if err != nil {
				t.Fatal(err)
			}
			j, _ := e.waitJob(id, store.JobFailed)
			want := c.want
			if c.replica != "" {
				want = c.replica
				// No command a read-only server refuses, and nothing is cut.
				if strings.Contains(j.Error, "DROP USER ``") || !strings.HasSuffix(j.Error, "jalankan Buat replika dari awal untuk server ini.") {
					t.Errorf("error = %q", j.Error)
				}
			}
			wantContains(t, j.Error, "Login pemeriksaan di replika replica1 belum bisa dipakai (", want)
			if strings.Contains(j.Error, "sandi lain") {
				t.Errorf("error %q speaks of another password", j.Error)
			}
		})
	}
}

// Before the certificate step a target may offer no TLS: the step before the
// copy goes on, and the check after the certificate decides.
func TestCreateReplicaSelectiveTargetWithoutTLSYet(t *testing.T) {
	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "dump")
	var n atomic.Int32
	r.on("mysql.ensureCheckAccount", func(json.RawMessage) (any, error) {
		if n.Add(1) == 1 {
			return proto.EnsureCheckAccountResult{Created: true, NoTLS: true}, nil
		}
		return proto.EnsureCheckAccountResult{LoginOK: true}, nil
	})
	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
		MasterServerID: m.id, TargetServerID: r.id, Databases: []string{"a"}, ConfirmWipe: true})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
}

// A replica whose login cannot be used is not listed as having it.
func TestPromoteUnusableCheckLoginNotListed(t *testing.T) {
	for _, c := range []struct {
		res  proto.EnsureCheckAccountResult
		line string
	}{
		{proto.EnsureCheckAccountResult{},
			"Login pemeriksaan dbpanel_cek di rep-b sudah ada tetapi belum bisa dipakai; agent tidak mengubahnya."},
		{proto.EnsureCheckAccountResult{Created: true},
			"Login pemeriksaan dbpanel_cek di rep-b baru dibuat tetapi belum bisa dipakai."},
	} {
		g := newPromoteRig(t)
		e := g.e
		if err := e.st.SetReplicaDatabases(g.b.id, []string{"a"}); err != nil {
			t.Fatal(err)
		}
		g.b.reply("mysql.ensureCheckAccount", c.res)
		id := startPlanned(t, g)
		_, steps := e.waitJob(id, store.JobSucceeded)
		if strings.Contains(steps[0].Message, "rep-b") {
			t.Errorf("step message %q lists rep-b", steps[0].Message)
		}
		if log := e.jobLog(id); !strings.Contains(log, c.line) {
			t.Errorf("job log lacks %q:\n%s", c.line, log)
		}
	}
}

// A check login with mysql_native_password that works today is used as it
// is: the job succeeds and its log says what to do before MySQL 9.
func TestCheckLoginNativeWarns(t *testing.T) {
	const replicaTail = " Replika yang tersambung menerima perubahan itu lewat replikasi; bila replikasi server ini belum " +
		"tersambung, jalankan Buat replika dari awal untuk server ini sesudahnya."
	const want = " memakai plugin mysql_native_password, yang tidak ada di MySQL 9: sesudah MySQL dinaikkan ke 9 login " +
		"itu tidak bisa dipakai, dan panel tidak mengubah akun yang sudah ada. Sebelum menaikkan, di master sebagai root " +
		"MySQL jalankan DROP USER IF EXISTS 'dbpanel_cek'@'%'; lalu langsung Siapkan ulang di halaman server master " +
		"(tombol Siapkan sebagai master, di Tindakan lanjutan)."
	res := proto.EnsureCheckAccountResult{LoginOK: true, NativePlugin: true}
	t.Run("master", func(t *testing.T) {
		e := newEnv(t)
		fa := e.connectedMaster("db-master")
		scriptPrepare(fa)
		fa.reply("mysql.ensureCheckAccount", res)
		id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
		if err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, store.JobSucceeded)
		wantContains(t, e.jobLog(id), "Login pemeriksaan dbpanel_cek di db-master"+want)
	})
	t.Run("replica", func(t *testing.T) {
		e := newEnv(t)
		m, _ := e.readyMaster("db-master")
		r := e.replicaAgent("replica1", "clone")
		r.reply("mysql.ensureCheckAccount", res)
		id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
			MasterServerID: m.id, TargetServerID: r.id, ConfirmWipe: true})
		if err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, store.JobSucceeded)
		wantContains(t, e.jobLog(id), "Login pemeriksaan dbpanel_cek di replika replica1"+want+replicaTail)
	})
}
