package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/panel/grants"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// scriptPrepare scripts a master whose preflight passes and whose configure
// needs a restart when restartReasons is not empty.
func scriptPrepare(fa *fakeAgent, restartReasons ...string) {
	fa.reply("mysql.preflight", proto.PreflightResult{Status: masterStatus(), Worst: proto.CheckWarn, ServedCertCheck: true, Checks: []proto.Check{
		{ID: "repl_user", Status: proto.CheckWarn, Title: "User replikasi", Detail: "user dbpanel_cek belum ada; akan dibuat"},
	}})
	fa.reply("mysql.configure", proto.ConfigureResult{Applied: []string{"gtid_mode=ON"}, ServerID: 1,
		NeedsRestart: len(restartReasons) > 0, RestartReasons: restartReasons})
	fa.reply("mysql.ensureCheckAccount", proto.EnsureCheckAccountResult{Created: true, LoginOK: true})
	fa.reply("mysql.restart", proto.RestartResult{TookMs: 3000})
}

func TestPrepareMasterHappyPath(t *testing.T) {
	e := newEnv(t)
	fa := e.connectedMaster("db-master")
	scriptPrepare(fa)

	id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
	if err != nil {
		t.Fatalf("StartPrepareMaster: %v", err)
	}
	j, steps := e.waitJob(id, store.JobSucceeded)
	if j.Kind != KindPrepareMaster || j.ServerID != fa.id {
		t.Fatalf("job = %+v", j)
	}
	if got, want := stepStatuses(steps), []string{store.StepDone, store.StepDone, store.StepDone, store.StepSkipped, store.StepDone}; !slices.Equal(got, want) {
		t.Fatalf("steps = %v, want %v", got, want)
	}
	wantCmds(t, "master", fa.cmds(0), []string{"mysql.preflight", "mysql.configure", "mysql.tlsRequest",
		"mysql.tlsInstall", "mysql.status", "mysql.tlsInstall", "mysql.ensureCheckAccount"})

	var pre proto.PreflightParams
	fa.params("mysql.preflight", &pre)
	if pre.Role != "master" || pre.ReplUser != "dbpanel_cek" {
		t.Fatalf("preflight params = %+v", pre)
	}
	var conf proto.ConfigureParams
	fa.params("mysql.configure", &conf)
	if conf.Role != "master" || conf.ServerID != 0 || !conf.EnableClone || !conf.GTID {
		t.Fatalf("configure params = %+v", conf)
	}
	var ru proto.EnsureCheckAccountParams
	fa.params("mysql.ensureCheckAccount", &ru)
	if !regexp.MustCompile(`^[A-Za-z0-9]{24}$`).MatchString(ru.Password) {
		t.Fatalf("ensureCheckAccount params = %+v", ru)
	}

	topo, err := e.st.GetTopologyByMaster(fa.id)
	if err != nil {
		t.Fatalf("topology: %v", err)
	}
	if strings.Contains(string(topo.ReplPasswordEnc), ru.Password) {
		t.Fatal("replication password stored in clear")
	}
	plain, err := e.box.Open(topo.ReplPasswordEnc)
	if err != nil || string(plain) != ru.Password {
		t.Fatalf("sealed password opens to %q, %v; want the one sent to the agent", plain, err)
	}
	if topo.ReplUser != "dbpanel_cek" || topo.SourceHost != "10.0.0.1" || topo.SourcePort != 3306 {
		t.Fatalf("topology = %+v", topo)
	}
	inv, _ := e.st.GetInventory(fa.id)
	if !inv.MasterReady || inv.PreflightJSON == "" {
		t.Fatalf("inventory = %+v", inv)
	}
	if srv, _ := e.st.GetServer(fa.id); srv.Role != store.RoleMaster {
		t.Fatalf("role = %q", srv.Role)
	}
	if log := e.jobLog(id); strings.Contains(log, ru.Password) {
		t.Fatalf("job log holds the password:\n%s", log)
	}
	if e.published("job_update") == 0 || e.published("job_log") == 0 {
		t.Fatal("no job_update/job_log published")
	}

	// Running it again keeps the topology and its password.
	id2, err := e.r.StartPrepareMaster(context.Background(), fa.id)
	if err != nil {
		t.Fatalf("second StartPrepareMaster: %v", err)
	}
	e.waitJob(id2, store.JobSucceeded)
	fa.params("mysql.ensureCheckAccount", &ru)
	if again, _ := e.st.GetTopologyByMaster(fa.id); again.ID != topo.ID || ru.Password != string(plain) {
		t.Fatalf("second run: topology %d→%d, password changed %v", topo.ID, again.ID, ru.Password != string(plain))
	}
}

// TestPrepareMasterKeepsExistingReplAccount: a pinned master refuses to
// change an existing replication account (SEC-42). Prepared again with the
// topology's password, the account stays as it is; with a new topology
// (a new password) the job fails and says how to clear the old account.
func TestPrepareMasterKeepsExistingReplAccount(t *testing.T) {
	const exists = "akun 'dbpanel_cek'@'%' sudah ada di master yang dipin; agent tidak mengubah akun yang sudah ada (sandi dan haknya tetap)"
	e := newEnv(t)
	fa := e.connectedMaster("db-master")
	scriptPrepare(fa)
	fa.fail("mysql.ensureCheckAccount", exists)
	start := func(want string) store.Job {
		t.Helper()
		id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
		if err != nil {
			t.Fatal(err)
		}
		j, _ := e.waitJob(id, want)
		return j
	}
	dropUser := func(j store.Job) {
		t.Helper()
		wantContains(t, j.Error, "sudah ada di master ini", "DROP USER 'dbpanel_cek'@'%';", "Ulangi")
		if inv, err := e.st.GetInventory(fa.id); err != nil || inv.MasterReady {
			t.Errorf("MasterReady = %v (%v), want false", inv.MasterReady, err)
		}
	}

	dropUser(start(store.JobFailed))
	// The topology exists now, but its password has never made the account:
	// a new job ends the same way.
	dropUser(start(store.JobFailed))

	// The account dropped: the next job makes it.
	fa.reply("mysql.ensureCheckAccount", proto.EnsureCheckAccountResult{Created: true, LoginOK: true})
	start(store.JobSucceeded)
	// From then on the login is this topology's: it stays.
	fa.reply("mysql.ensureCheckAccount", proto.EnsureCheckAccountResult{Created: false, LoginOK: true})
	j := start(store.JobSucceeded)
	if log := e.jobLog(j.ID); !strings.Contains(log, "sudah ada di master; sandinya tidak diubah") {
		t.Errorf("job log lacks the kept-account note:\n%s", log)
	}
}

// A job that fails before the login leaves the topology unconfirmed; a new
// job that makes the login confirms it.
func TestPrepareMasterNewJobAfterFailureSucceeds(t *testing.T) {
	e := newEnv(t)
	fa := e.connectedMaster("db-master")
	scriptPrepare(fa)
	fa.fail("mysql.ensureCheckAccount", "disk penuh")
	for _, want := range []string{store.JobFailed, store.JobSucceeded} {
		if want == store.JobSucceeded {
			fa.reply("mysql.ensureCheckAccount", proto.EnsureCheckAccountResult{Created: true, LoginOK: true})
		}
		id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
		if err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, want)
	}
	if inv, err := e.st.GetInventory(fa.id); err != nil || !inv.MasterReady {
		t.Errorf("MasterReady = %v (%v)", inv.MasterReady, err)
	}
	if topo, err := e.st.GetTopologyByMaster(fa.id); err != nil || topo.LoginUnconfirmed {
		t.Errorf("topology LoginUnconfirmed = %v (%v)", topo.LoginUnconfirmed, err)
	}
}

// An agent that cannot check the served certificate (it would take the
// check for an install, and answer a PEM error) is refused before anything
// changes.
func TestPrepareMasterRequiresServedCertCheck(t *testing.T) {
	const want = "Agent di db-master versi lama dan belum bisa memeriksa sertifikat yang disajikan MySQL. " +
		"Belum ada data yang diubah. Klik Pasang ulang agent di halaman server itu, jalankan perintahnya, lalu tekan Ulangi."
	e := newEnv(t)
	fa := e.connectedMaster("db-master")
	scriptPrepare(fa)
	fa.reply("mysql.preflight", proto.PreflightResult{Status: masterStatus(), Worst: proto.CheckOK})
	fa.fail("mysql.tlsInstall", "sertifikat MySQL bukan PEM CERTIFICATE")
	id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
	if err != nil {
		t.Fatal(err)
	}
	j, _ := e.waitJob(id, store.JobFailed)
	if j.CurrentStep != 0 || j.Error != want {
		t.Errorf("step %d error\n%q\nwant\n%q", j.CurrentStep, j.Error, want)
	}
	wantCmds(t, "master", fa.cmds(0), []string{"mysql.preflight"})
	if got := e.alerts.needsUpgrade(); len(got) != 1 || got[0] != fa.id {
		t.Errorf("AgentNeedsUpgrade = %v", got)
	}
}

// On a server that already is a ready master a refused certificate leaves it
// one: the text says so.
func TestPrepareMasterCertFailureOnReadyMaster(t *testing.T) {
	const label = "Pesan dari agent db-master (bukan dari panel): "
	rolledBack := "pasang sertifikat MySQL gagal, sertifikat lama dipakai lagi: MySQL menolak"
	notBack := "pasang sertifikat MySQL gagal: MySQL menolak; " + proto.PhraseOldCertNotBack + " (kembalikan berkas: x)"
	want := func(cause, third string) string {
		return "Sertifikat MySQL tidak bisa dipasang di master db-master. Sebab: " + cause + ". " + third +
			" Perbaiki sebabnya, lalu tekan Ulangi."
	}
	newKept := "pasang sertifikat MySQL gagal; MySQL tidak mau memuat sertifikat lama lagi, jadi " + proto.PhraseNewCertKept + ". Sebab: x"
	unsaved := "pasang sertifikat MySQL gagal; " + proto.PhraseNewCertKept + "; " + proto.PhraseNewCertUnsaved + ". Sebab: x"
	unknown := "agent tidak bisa memeriksa, jadi " + proto.PhraseCertSaveUnknown + ". Sebab: x"
	const unknownThird = "Agent tidak bisa memeriksa apakah pengaturan sertifikat MySQL di server itu sudah tersimpan, " +
		"jadi apa yang terjadi bila MySQL dimulai ulang belum diketahui: jangan mulai ulang MySQL di server itu " +
		"sebelum Ulangi berhasil."
	unasked := proto.PhraseMySQLUnasked + ", jadi belum diketahui. Sebab: dial tcp 127.0.0.1:3306: connect: connection refused"
	const unaskedThird = "Agent tidak berhasil bertanya ke MySQL di server itu, jadi apakah pengaturan sertifikatnya sudah " +
		"tersimpan belum diketahui. Bila MySQL itu masih berjalan dan tidak macet, jangan mulai ulang sebelum Ulangi " +
		"berhasil. Bila mati, nyalakan; bila macet, mulai ulang; bila sambungannya penuh, tunggu; bila login admin ditolak, " +
		"klik Hubungkan MySQL di halaman server itu."
	const keptThird = "Sertifikat lama tidak bisa dimuat kembali oleh MySQL, jadi MySQL di server itu sekarang memakai " +
		"sertifikat baru, yang belum tercatat di panel."
	const unsavedThird = "MySQL di server itu sekarang memakai sertifikat dari panel yang pengaturannya belum tersimpan: " +
		"jangan mulai ulang MySQL di server itu sebelum Ulangi berhasil, karena sertifikat lama (bisa yang sudah habis " +
		"masa berlakunya) bisa dipakai lagi."
	for name, c := range map[string]struct{ agent, want string }{
		"refused": {rolledBack, want(label+rolledBack,
			"Data dan sertifikat lama tidak berubah, dan master tetap dipakai seperti sebelumnya.")},
		"rollback failed": {notBack, want(label+notBack,
			"Sertifikat lama juga tidak berhasil dimuat kembali; periksa TLS MySQL di server itu.")},
		"new certificate kept":    {newKept, want(label+newKept, keptThird)},
		"new certificate unsaved": {unsaved, want(label+unsaved, unsavedThird)},
		"saved state unknown":     {unknown, want(label+unknown, unknownThird)},
		"MySQL not answering":     {unasked, want(label+unasked, unaskedThird)},
		"unsaved and not back":    {unsaved + "; " + notBack, want(label+unsaved+"; "+notBack, unsavedThird)},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			fa, _ := e.readyMaster("db-master")
			scriptPrepare(fa)
			if name == "refused" {
				fa.failUnchanged("mysql.tlsInstall", c.agent)
			} else {
				fa.fail("mysql.tlsInstall", c.agent)
			}
			id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
			if err != nil {
				t.Fatal(err)
			}
			j, _ := e.waitJob(id, store.JobFailed)
			exactly(c.want)(t, j.Error)
			if inv, err := e.st.GetInventory(fa.id); err != nil || !inv.MasterReady {
				t.Errorf("MasterReady = %v (%v)", inv.MasterReady, err)
			}
		})
	}
}

// MasterReady is never cleared when a master is replaced, so a former master
// still carries it: a certificate failure of its Siapkan master is P530, and
// Buat replika stays refused.
func TestPrepareMasterFormerMasterWithStaleReady(t *testing.T) {
	const rolledBack = "pasang sertifikat MySQL gagal, sertifikat lama dipakai lagi: MySQL menolak"
	want := wantP530("Pesan dari agent db-master (bukan dari panel): "+rolledBack,
		"Data dan sertifikat lama tidak berubah.")
	e := newEnv(t)
	fa := e.connectedMaster("db-master")
	inv, err := e.st.GetInventory(fa.id)
	if err != nil {
		t.Fatal(err)
	}
	inv.MasterReady = true
	if err := e.st.SetInventory(inv); err != nil {
		t.Fatal(err)
	}
	scriptPrepare(fa)
	fa.failUnchanged("mysql.tlsInstall", rolledBack)
	// The first job makes the topology; the second finds it, its login
	// still never made.
	for _, job := range []string{"new topology", "topology from the failed job"} {
		id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
		if err != nil {
			t.Fatal(err)
		}
		j, _ := e.waitJob(id, store.JobFailed)
		if j.Error != want {
			t.Errorf("%s: error\n%q\nwant\n%q", job, j.Error, want)
		}
	}
	if inv, err := e.st.GetInventory(fa.id); err != nil || inv.MasterReady {
		t.Errorf("MasterReady = %v (%v), want false", inv.MasterReady, err)
	}
	r := e.replicaAgent("replica1", "dump")
	_, err = e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
		MasterServerID: fa.id, TargetServerID: r.id, Databases: []string{"a"}, ConfirmWipe: true})
	if err == nil || err.Error() != "master belum disiapkan; jalankan Siapkan master dulu" {
		t.Errorf("Buat replika: %v", err)
	}
}

// A ready flag beside a topology whose login was never made does not make a
// ready master.
func TestPrepareMasterUnconfirmedLoginIsNotReady(t *testing.T) {
	e := newEnv(t)
	fa := e.connectedMaster("db-master")
	scriptPrepare(fa)
	fa.fail("mysql.tlsInstall", "MySQL menolak")
	start := func() store.Job {
		t.Helper()
		id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
		if err != nil {
			t.Fatal(err)
		}
		j, _ := e.waitJob(id, store.JobFailed)
		return j
	}
	start()
	inv, err := e.st.GetInventory(fa.id)
	if err != nil {
		t.Fatal(err)
	}
	inv.MasterReady = true
	if err := e.st.SetInventory(inv); err != nil {
		t.Fatal(err)
	}
	wantContains(t, start().Error, "jadi master belum siap dipakai untuk replikasi")
}

// The way out after the cause survives a cause that quotes: one cut inside a
// quoted literal, and one MySQL's parse error censors to the end.
func TestPrepareMasterQuotedCauseKeepsExit(t *testing.T) {
	for name, cause := range map[string]string{
		"cut inside a literal": "MySQL menolak: '" + strings.Repeat("baris ", 300) + "' tidak dikenal",
		"parse error":          "MySQL menolak: Error 1064: near 'SET x' at line 1",
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			fa := e.connectedMaster("db-master")
			scriptPrepare(fa)
			fa.failUnchanged("mysql.tlsInstall", cause)
			id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
			if err != nil {
				t.Fatal(err)
			}
			j, _ := e.waitJob(id, store.JobFailed)
			wantContains(t, j.Error, "Sebab: Pesan dari agent db-master (bukan dari panel): MySQL menolak: ",
				"Data dan sertifikat lama tidak berubah. Perbaiki sebabnya, lalu tekan Ulangi.")
			if strings.Contains(j.Error, "SET x") || strings.Contains(j.Error, "baris baris") {
				t.Errorf("quoted value shown: %q", j.Error)
			}
		})
	}
}

// A call that never left the panel names the step once.
func TestPrepareMasterUnsentStepText(t *testing.T) {
	e := newEnv(t)
	fa := e.connectedMaster("db-master")
	scriptPrepare(fa)
	fa.detach()
	id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
	if err != nil {
		t.Fatal(err)
	}
	j, _ := e.waitJob(id, store.JobFailed)
	exactly("agent db-master terputus saat Periksa master")(t, j.Error)
}

// TestDropUserHintNamesActualHost: the DROP USER the failed job suggests
// names the rows the agent found (its refusal lists them from
// mysql.user), not '%' when the account lives at another host.
func TestDropUserHintNamesActualHost(t *testing.T) {
	cases := []struct{ refusal, want string }{
		{"akun 'dbpanel_cek'@'10.9.9.9' sudah ada di master yang dipin; agent tidak mengubah akun yang sudah ada (sandi dan haknya tetap)",
			"DROP USER 'dbpanel_cek'@'10.9.9.9';"},
		{"akun 'dbpanel_cek'@'%', 'dbpanel_cek'@'10.0.0.%' sudah ada di master yang dipin; agent tidak mengubah akun yang sudah ada (sandi dan haknya tetap)",
			"DROP USER 'dbpanel_cek'@'%', 'dbpanel_cek'@'10.0.0.%';"},
		// An agent that names no row: the account prepare_master makes.
		{"sudah ada di master yang dipin", "DROP USER 'dbpanel_cek'@'%';"},
	}
	for _, c := range cases {
		e := newEnv(t)
		fa := e.connectedMaster("db-master")
		scriptPrepare(fa)
		fa.fail("mysql.ensureCheckAccount", c.refusal)
		id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
		if err != nil {
			t.Fatal(err)
		}
		j, _ := e.waitJob(id, store.JobFailed)
		if !strings.Contains(j.Error, "("+c.want+")") {
			t.Errorf("job error %q lacks %q", j.Error, c.want)
		}
		if strings.Count(j.Error, "DROP USER") != 1 {
			t.Errorf("job error %q: want one DROP USER", j.Error)
		}
	}
}

// scriptNeedsRestart makes the master's status show a loopback bind and
// the binary log off until restarted is set; mysql.restart sets it.
func scriptNeedsRestart(fa *fakeAgent, restarted *atomic.Bool) {
	scriptPrepare(fa, "log_bin masih OFF; butuh restart",
		"bind-address hanya localhost (127.0.0.1); replika tidak bisa terhubung sebelum restart")
	fa.on("mysql.status", func(json.RawMessage) (any, error) {
		st := masterStatus()
		if !restarted.Load() {
			st.LogBin, st.BindAddress = false, "127.0.0.1"
		}
		return st, nil
	})
	fa.on("mysql.restart", func(json.RawMessage) (any, error) {
		restarted.Store(true)
		return proto.RestartResult{TookMs: 3000}, nil
	})
}

func TestPrepareMasterWaitsForRestartApproval(t *testing.T) {
	e := newEnv(t)
	fa := e.connectedMaster("db-master")
	var restarted atomic.Bool
	scriptNeedsRestart(fa, &restarted)

	id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
	if err != nil {
		t.Fatal(err)
	}
	j, steps := e.waitJob(id, store.JobWaiting)
	if j.CurrentStep != 3 || steps[3].Status != store.StepWaiting {
		t.Fatalf("job %+v steps %+v", j, steps)
	}
	msg := steps[3].Message
	for _, want := range []string{"log_bin masih OFF", "bind-address hanya localhost",
		"Aplikasi yang memakai database ini akan terputus beberapa detik; lakukan di jam sepi.",
		"MySQL akan menerima koneksi dari semua alamat jaringan; pastikan firewall membatasi port 3306."} {
		if !strings.Contains(msg, want) {
			t.Errorf("waiting message lacks %q:\n%s", want, msg)
		}
	}
	time.Sleep(50 * time.Millisecond)
	if n := fa.count("mysql.restart"); n != 0 {
		t.Fatalf("mysql.restart called %d times before Approve", n)
	}
	if inv, _ := e.st.GetInventory(fa.id); inv.MasterReady {
		t.Fatal("MasterReady before the restart")
	}

	if err := approveShown(e.r, id, JobAck{}); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	_, steps = e.waitJob(id, store.JobSucceeded)
	if steps[3].Status != store.StepDone {
		t.Fatalf("restart step = %+v", steps[3])
	}
	wantCmds(t, "master", fa.cmds(0), []string{"mysql.preflight", "mysql.configure", "mysql.tlsRequest",
		"mysql.tlsInstall", "mysql.status", "mysql.restart", "mysql.status", "mysql.tlsInstall", "mysql.ensureCheckAccount"})
	if j, _, _ := e.st.GetJob(id); !strings.Contains(j.ParamsJSON, `"wait_reason":"restart"`) {
		t.Errorf("params do not name the restart wait: %s", j.ParamsJSON)
	}
	if inv, _ := e.st.GetInventory(fa.id); !inv.MasterReady {
		t.Fatal("MasterReady not set")
	}
	if err := approveShown(e.r, id, JobAck{}); err == nil {
		t.Fatal("Approve of a finished job succeeded")
	}
}

// TestPrepareMasterRecheckAfterOwnRestart: "Sudah saya restart — periksa
// lagi" (Retry on the waiting restart step) reads the values in effect: not
// restarted yet, it keeps waiting; restarted by the user, it goes on
// without restarting the master again.
func TestPrepareMasterRecheckAfterOwnRestart(t *testing.T) {
	e := newEnv(t)
	fa := e.connectedMaster("db-master")
	var restarted atomic.Bool
	scriptNeedsRestart(fa, &restarted)
	fa.on("mysql.restart", func(json.RawMessage) (any, error) {
		t.Error("the panel restarted the master although the user did")
		return proto.RestartResult{}, nil
	})
	id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobWaiting)
	if _, steps, _ := e.st.GetJob(id); !strings.Contains(steps[3].Message, "Sudah saya restart") {
		t.Errorf("waiting message does not offer the re-check:\n%s", steps[3].Message)
	}

	// Not restarted yet: it waits again and says what is still pending.
	mark := fa.mark()
	if err := e.r.Retry(id, JobAck{}); err != nil {
		t.Fatal(err)
	}
	e.waitFor("second status read", func() bool { return fa.count("mysql.status") >= 2 })
	j, _ := e.waitJob(id, store.JobWaiting)
	if j.CurrentStep != 3 {
		t.Fatalf("job = %+v", j)
	}
	wantCmds(t, "master after the first re-check", fa.cmds(mark), []string{"mysql.status"})
	if log := e.jobLog(id); !strings.Contains(log, "MySQL belum direstart: binary log masih OFF") {
		t.Errorf("job log does not say what is pending:\n%s", log)
	}

	restarted.Store(true) // the user restarts MySQL at 2 am
	if err := e.r.Retry(id, JobAck{}); err != nil {
		t.Fatal(err)
	}
	_, steps := e.waitJob(id, store.JobSucceeded)
	if steps[3].Status != store.StepDone || !strings.Contains(steps[3].Message, "di luar panel") {
		t.Fatalf("restart step = %+v", steps[3])
	}
	if n := fa.count("mysql.restart"); n != 0 {
		t.Fatalf("mysql.restart called %d times", n)
	}
}

// TestPrepareMasterMixedBinlogFormat: a master with binlog_format MIXED and
// server_id 0 only warns at the checks; configure sets both, and the log
// says open connections keep the old format until they reconnect.
func TestPrepareMasterMixedBinlogFormat(t *testing.T) {
	e := newEnv(t)
	fa := e.connectedMaster("db-master")
	scriptPrepare(fa)
	st := masterStatus()
	st.BinlogFormat, st.ServerID = "MIXED", 0
	fa.reply("mysql.preflight", proto.PreflightResult{Status: st, Worst: proto.CheckWarn, ServedCertCheck: true, Checks: []proto.Check{
		{ID: "server_id", Status: proto.CheckWarn, Title: "server_id", Detail: "server_id masih 0"},
		{ID: "binlog_format", Status: proto.CheckWarn, Title: "Format binlog", Detail: "binlog_format = MIXED; replikasi butuh ROW"},
	}})
	fa.reply("mysql.configure", proto.ConfigureResult{Applied: []string{"server_id=4242", "binlog_format=ROW"}, ServerID: 4242})
	id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	log := e.jobLog(id)
	for _, want := range []string{"Format binlog [warn]", "Diterapkan: binlog_format=ROW",
		"Koneksi aplikasi yang sudah terbuka tetap memakai format lama sampai tersambung ulang"} {
		if !strings.Contains(log, want) {
			t.Errorf("job log lacks %q:\n%s", want, log)
		}
	}
}

func TestPrepareMasterRefusesMissingGrants(t *testing.T) {
	e := newEnv(t)
	fa := e.connectedMaster("db-master")
	inv, _ := e.st.GetInventory(fa.id)
	inv.Account, inv.MissingGrants = "adm@%", []string{"GRANT RELOAD ON *.* TO 'adm'@'%'"}
	if err := e.st.SetInventory(inv); err != nil {
		t.Fatal(err)
	}
	if _, err := e.r.StartPrepareMaster(context.Background(), fa.id); err == nil || !strings.Contains(err.Error(), "GRANT") {
		t.Fatalf("err = %v, want a refusal naming GRANT", err)
	}

	other := e.agent("db-unconnected", "10.0.0.3")
	if _, err := e.r.StartPrepareMaster(context.Background(), other.id); err == nil {
		t.Fatal("unconnected MySQL accepted")
	}
	if jobs, _ := e.st.ListJobs(0); len(jobs) != 0 {
		t.Fatalf("jobs created: %+v", jobs)
	}
	if len(fa.cmds(0)) != 0 {
		t.Fatalf("agent called: %v", fa.cmds(0))
	}
}

// TestPrepareMasterFailsOnPreflight: a failing check stops the job at step
// 0 with the check's words; the failure is the step's and the job's error.
func TestPrepareMasterFailsOnPreflight(t *testing.T) {
	e := newEnv(t)
	fa := e.connectedMaster("db-master")
	fa.reply("mysql.preflight", proto.PreflightResult{Worst: proto.CheckFail, Checks: []proto.Check{
		{ID: "non_innodb", Status: proto.CheckFail, Title: "Tabel non-InnoDB", Detail: "a.t (MyISAM)"},
	}})
	id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
	if err != nil {
		t.Fatal(err)
	}
	j, steps := e.waitJob(id, store.JobFailed)
	if j.CurrentStep != 0 || steps[0].Status != store.StepFailed || !strings.Contains(j.Error, "a.t (MyISAM)") ||
		!strings.Contains(j.Error, "Periksa master") {
		t.Fatalf("job %+v steps %+v", j, steps)
	}
	if err := approveShown(e.r, id, JobAck{}); err == nil {
		t.Fatal("Approve of a failed job succeeded")
	}
	// Retry runs the step again with the same params.
	scriptPrepare(fa)
	if err := e.r.Retry(id, JobAck{}); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
	if err := e.r.Retry(id, JobAck{}); !errors.Is(err, store.ErrJobFinished) {
		t.Fatalf("Retry of a succeeded job: err = %v", err)
	}
}

// TestConnectStoresInventory: Connect and RefreshInventory store what the
// agent answers and keep what the panel learned itself (MasterReady).
func TestConnectStoresInventory(t *testing.T) {
	e := newEnv(t)
	fa, _ := e.readyMaster("db-master")
	res := proto.ConnectResult{Status: proto.MySQLStatus{Version: "8.4.4", Series: "8.4"},
		Databases: []proto.DatabaseInfo{{Name: "c", Bytes: 5}}, MissingGrants: []string{"GRANT RELOAD ON *.* TO `u`@`%`"}}
	fa.reply("mysql.connect", res)
	got, err := e.r.Connect(context.Background(), fa.id, proto.ConnectParams{User: "adm", Password: "pw"})
	if err != nil || got.Status.Version != "8.4.4" {
		t.Fatalf("Connect = %+v, %v", got, err)
	}
	var cp proto.ConnectParams
	fa.params("mysql.connect", &cp)
	if cp.User != "adm" || cp.Password != "pw" {
		t.Fatalf("connect params = %+v", cp)
	}
	inv, _ := e.st.GetInventory(fa.id)
	if !inv.Connected || inv.Version != "8.4.4" || len(inv.Databases) != 1 || len(inv.MissingGrants) != 1 || !inv.MasterReady {
		t.Fatalf("inventory = %+v", inv)
	}

	fa.fail("mysql.inventory", "login MySQL gagal: 1045 Access denied")
	if _, err := e.r.RefreshInventory(context.Background(), fa.id); err == nil || !strings.Contains(err.Error(), "1045") {
		t.Fatalf("RefreshInventory err = %v", err)
	}
	if again, _ := e.st.GetInventory(fa.id); again.Version != "8.4.4" {
		t.Fatalf("failed refresh changed the inventory: %+v", again)
	}
	if e.published("mysql_inventory") != 1 {
		t.Fatalf("mysql_inventory published %d times", e.published("mysql_inventory"))
	}
}

// TestMasterVerifyUsesStoredSource (Plan 2 residual 6): running Siapkan
// master again keeps the source address stored for the topology (set on
// the master page, e.g. a NAT address and port), host and port, instead of
// the server's own address or the port MySQL listens on; the log names the
// stored address and where to change it.
func TestMasterVerifyUsesStoredSource(t *testing.T) {
	e := newEnv(t)
	fa, topo := e.readyMaster("db-master")
	scriptPrepare(fa)
	if err := e.st.SetTopologySource(topo.ID, "198.51.100.9", 13306, "admin", time.Now()); err != nil {
		t.Fatal(err)
	}
	id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	got, err := e.st.GetTopologyByMaster(fa.id)
	if err != nil {
		t.Fatal(err)
	}
	if got.SourceHost != "198.51.100.9" || got.SourcePort != 13306 {
		t.Fatalf("topology source = %s:%d, want the stored 198.51.100.9:13306", got.SourceHost, got.SourcePort)
	}
	log := e.jobLog(id)
	if !strings.Contains(log, "replika menghubungi 198.51.100.9:13306") || !strings.Contains(log, "halaman master") {
		t.Fatalf("job log does not name the stored address and the master page:\n%s", log)
	}

	// A topology without an address yet takes the server's and MySQL's.
	if err := e.st.SetTopologySource(topo.ID, "", 0, "", time.Time{}); err != nil {
		t.Fatal(err)
	}
	id, err = e.r.StartPrepareMaster(context.Background(), fa.id)
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	// The panel took the address itself: no one is named as its author.
	if got, _ := e.st.GetTopologyByMaster(fa.id); got.SourceHost != "10.0.0.1" || got.SourcePort != 3306 ||
		got.SourceChangedBy != "" || got.SourceChangedAt != nil {
		t.Fatalf("topology source = %s:%d (by %q at %v), want 10.0.0.1:3306 by no one", got.SourceHost, got.SourcePort,
			got.SourceChangedBy, got.SourceChangedAt)
	}
}

// TestPrepareMasterRefusesQuarantined: an old master in quarantine is
// never prepared as a master (a second writable master); no job starts.
func TestPrepareMasterRefusesQuarantined(t *testing.T) {
	e := newEnv(t)
	fa := e.connectedMaster("db-lama")
	if err := e.st.SetServerRole(fa.id, store.RoleQuarantined); err != nil {
		t.Fatal(err)
	}
	if _, err := e.r.StartPrepareMaster(context.Background(), fa.id); !errors.Is(err, ErrPrepareQuarantined) {
		t.Fatalf("StartPrepareMaster on a quarantined server: %v", err)
	}
	if jobs, _ := e.st.ListJobs(0); len(jobs) != 0 {
		t.Errorf("jobs after the refusal = %d, want 0", len(jobs))
	}
}

// TestPrepareMasterErrorUsesPanelStatement (R-192, T28): Siapkan master and
// Pasang sertifikat MySQL refuse missing grants naming only the statements
// the panel builds from a strict parse, quoted from the inventory account,
// each once; any other item is dropped and named by T28 once, never shown.
func TestPrepareMasterErrorUsesPanelStatement(t *testing.T) {
	const good = "GRANT RELOAD ON *.* TO 'adm'@'%'"
	const goodGO = "GRANT USAGE ON *.* TO 'adm'@'%' WITH GRANT OPTION"
	evil := []string{
		good + "; DROP DATABASE shop",
		good + "\n\\! sh -c id",
		"GRANT RELOAD‮ ON *.* TO 'adm'@'%'",
		"GRANT RELOAD ON *.* TO 'other'@'%'",
		"GRANT SUPER ON *.* TO 'adm'@'%'",
	}
	const allOK = "akun MySQL admin kurang hak; jalankan GRANT berikut di server ini lalu Segarkan: " + good + "; " + goodGO
	// P122 (Task 14 M5, was P70): the statements first, then T28, so
	// nothing reads as coming "before" an unclear step.
	const some = "akun MySQL admin kurang hak; jalankan GRANT berikut di server ini: " + good + "; " + goodGO +
		". Agent melaporkan hak yang kurang dalam bentuk yang tidak dikenal panel, jadi perintahnya tidak ditampilkan. " +
		"Klik Segarkan; bila tetap begini, perbarui agent server ini."
	const none = "akun MySQL admin kurang hak. " + grants.TextUnknownGrants
	cases := []struct {
		name, account string
		items         []string
		want          string
	}{
		{"all panel statements", "adm@%", []string{good, goodGO, good}, allOK},
		{"some dropped", "adm@%", append([]string{good, evil[0], goodGO, evil[1], good}, evil[2:]...), some},
		{"all dropped", "adm@%", evil, none},
		// R87: an account the panel will not quote gets P72, with the
		// privileges by the panel's own names, never T28 (also when some
		// items do not parse).
		{"account the panel cannot quote", "o'brien@%", []string{"GRANT RELOAD ON *.* TO 'o''brien'@'%'", "\\! sh"},
			"akun MySQL admin kurang hak. " + grants.TextUnquotableAccount("server ini", "server ini", grants.Advice{Privileges: []string{"RELOAD"}})},
		{"unquotable, nothing readable", "o'brien@%", []string{"\\! sh"},
			"akun MySQL admin kurang hak. " + grants.TextUnquotableAccount("server ini", "server ini", grants.Advice{})},
		{"no account", "", []string{good}, none},
	}
	for _, c := range cases {
		e := newEnv(t)
		fa := e.connectedMaster("db-master")
		inv, _ := e.st.GetInventory(fa.id)
		inv.Account, inv.MissingGrants = c.account, c.items
		if err := e.st.SetInventory(inv); err != nil {
			t.Fatal(err)
		}
		for what, start := range map[string]func(context.Context, int64) (string, error){
			"prepare master": e.r.StartPrepareMaster, "mysql tls": e.r.StartMySQLTLS,
		} {
			_, err := start(context.Background(), fa.id)
			if err == nil || err.Error() != c.want {
				t.Errorf("%s, %s: err = %v\nwant %q", c.name, what, err, c.want)
			}
		}
		if jobs, _ := e.st.ListJobs(0); len(jobs) != 0 {
			t.Fatalf("%s: jobs created: %+v", c.name, jobs)
		}
	}
}

// P393 of spec section 9 as the agent words it, and the sentence the panel
// adds after it while the server is still recorded as a replica (M3).
const (
	wantP393Agent = "replikasi masih dikonfigurasi di server ini, jadi panel tidak boleh menjadikannya master atau membukanya " +
		"untuk ditulis; tidak ada yang diubah. Bila server ini memang akan menjadi master dan master lamanya tidak lagi " +
		"dipakai aplikasi: hentikan dan hapus replikasinya sebagai root MySQL (STOP REPLICA; RESET REPLICA ALL;), lalu " +
		"jalankan di server ini sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel"
	wantP393Panel = `Atau dari panel: Lepas replika, lalu jalankan perintah root di atas.`
)

// TestPrepareMasterP393PanelSentence (spec 9, P393; built because
// TestE2EDetachUnassignedCompletes passes): when the agent refuses
// configure{master} while the panel still records the server as a replica,
// the panel adds its sentence after the agent's words, outside the agent's
// label's text; for a server the panel does not record as a replica the
// agent's words stand alone.
func TestPrepareMasterP393PanelSentence(t *testing.T) {
	for _, recorded := range []bool{true, false} {
		e := newEnv(t)
		_, topo := e.readyMaster("db-lama")
		fa := e.agent("db-baru", "10.0.0.5")
		if err := e.st.SetInventory(store.Inventory{ServerID: fa.id, Connected: true, Version: "8.4.3", Series: "8.4",
			Databases: masterDBs, UpdatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		scriptPrepare(fa)
		fa.fail("mysql.configure", wantP393Agent)
		if recorded {
			// The panel comes to record the server as a replica after the
			// job started (Start refuses a replica).
			fa.on("mysql.preflight", func(json.RawMessage) (any, error) {
				if _, err := e.st.AddReplica(topo.ID, fa.id, nil); err != nil {
					t.Error(err)
				}
				return proto.PreflightResult{Status: masterStatus(), Worst: proto.CheckOK, ServedCertCheck: true}, nil
			})
		}
		id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
		if err != nil {
			t.Fatalf("recorded=%v: StartPrepareMaster: %v", recorded, err)
		}
		j, _ := e.waitJob(id, store.JobFailed)
		agentWords := "Pesan dari agent db-baru (bukan dari panel): " + wantP393Agent
		if !strings.Contains(j.Error, agentWords) {
			t.Fatalf("recorded=%v: job error lacks the agent's words:\n%s", recorded, j.Error)
		}
		if recorded && !strings.HasSuffix(j.Error, agentWords+" "+wantP393Panel) {
			t.Errorf("recorded: the job error does not end with the agent's words and then the panel's sentence:\n%s", j.Error)
		}
		if !recorded && strings.Contains(j.Error, "Atau dari panel") {
			t.Errorf("not recorded: the panel's sentence is there:\n%s", j.Error)
		}
	}
}

// TestPrepareMasterRefusalKeepsExitSentence (N1): the agent's refusal with a
// quote left open in its cause (P392e's MySQL error text) is censored in the
// job's error and log without losing its exit sentence.
func TestPrepareMasterRefusalKeepsExitSentence(t *testing.T) {
	e := newEnv(t)
	e.readyMaster("db-lama")
	fa := e.agent("db-baru", "10.0.0.5")
	if err := e.st.SetInventory(store.Inventory{ServerID: fa.id, Connected: true, Version: "8.4.3", Series: "8.4",
		Databases: masterDBs, UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	scriptPrepare(fa)
	const exit = "Bila server ini memang akan menjadi master, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel"
	fa.fail("mysql.configure", "agent tidak bisa memastikan server ini bukan bekas replika (Access denied for 'rahasia-9), jadi panel tidak boleh menjadikannya master. "+exit)
	id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
	if err != nil {
		t.Fatal(err)
	}
	j, _ := e.waitJob(id, store.JobFailed)
	if !strings.Contains(j.Error, exit) || strings.Contains(j.Error, "rahasia-9") {
		t.Errorf("job error:\n%s", j.Error)
	}
	if log := e.jobLog(id); strings.Contains(log, "rahasia-9") {
		t.Errorf("job log shows the value:\n%s", log)
	}
}

// Accounts with client certificates stop the job before anything changes
// (P532).
func TestPrepareMasterStopsBeforeAnyChangeOnClientCertAccounts(t *testing.T) {
	e := newEnv(t)
	fa := e.connectedMaster("db-master")
	scriptPrepare(fa)
	const refusal = "akun aplikasi@% memakai sertifikat klien yang diperiksa MySQL dengan ssl_ca saat ini (ca.pem)"
	fa.reply("mysql.preflight", proto.PreflightResult{Status: masterStatus(), Worst: proto.CheckOK, ServedCertCheck: true,
		ClientCertRefusal: refusal})
	id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
	if err != nil {
		t.Fatal(err)
	}
	j, _ := e.waitJob(id, store.JobFailed)
	want := "Pesan dari agent db-master (bukan dari panel): " + refusal + ". " + wantP532
	if j.CurrentStep != 0 || j.Error != want {
		t.Errorf("step %d error\n%q\nwant\n%q", j.CurrentStep, j.Error, want)
	}
	wantCmds(t, "master", fa.cmds(0), []string{"mysql.preflight"})
}

const wantP532 = "Panel wajib memasang sertifikat MySQL di server ini, dan itu akan memutus akun tersebut. Ubah dulu akun itu " +
	"supaya tidak memakai sertifikat klien (sebagai root MySQL: ALTER USER … REQUIRE SSL;) sesudah aplikasinya siap, lalu " +
	"tekan Ulangi. Bila akun itu harus tetap memakai sertifikat klien, server ini tidak bisa dipakai sebagai master atau " +
	"replika di panel."

func wantP530(cause, third string) string {
	return "Sertifikat MySQL tidak bisa dipasang di master db-master, jadi master belum siap dipakai untuk replikasi. " +
		"Sebab: " + cause + ". " + third + " Perbaiki sebabnya, lalu tekan Ulangi."
}

// The certificate is part of the job: whatever stops it fails the job, and
// each failure says only what holds.
func TestPrepareMasterCertFailureFailsJob(t *testing.T) {
	const label = "Pesan dari agent db-master (bukan dari panel): "
	const kept = "Data dan sertifikat lama tidak berubah."
	refusal := "akun aplikasi@% " + proto.PhraseClientCertAccounts + " dengan ssl_ca saat ini (ca.pem)"
	longRefusal := "akun " + strings.Repeat("pengguna@10.0.0.9, ", 80) + "x " + proto.PhraseClientCertAccounts
	rolledBack := "pasang sertifikat MySQL gagal, sertifikat lama dipakai lagi: MySQL menolak"
	notBack := "pasang sertifikat MySQL gagal: MySQL menolak; " + proto.PhraseOldCertNotBack + " (kembalikan berkas: x)"
	newKept := "pasang sertifikat MySQL gagal; MySQL tidak mau memuat sertifikat lama lagi, jadi " + proto.PhraseNewCertKept + ". Sebab: x"
	unsaved := "pasang sertifikat MySQL gagal; " + proto.PhraseNewCertKept + "; " + proto.PhraseNewCertUnsaved + ". Sebab: x"
	unknown := "agent tidak bisa memeriksa, jadi " + proto.PhraseCertSaveUnknown + ". Sebab: x"
	const unknownThird = "Agent tidak bisa memeriksa apakah pengaturan sertifikat MySQL di server itu sudah tersimpan, " +
		"jadi apa yang terjadi bila MySQL dimulai ulang belum diketahui: jangan mulai ulang MySQL di server itu " +
		"sebelum Ulangi berhasil."
	unasked := proto.PhraseMySQLUnasked + ", jadi belum diketahui. Sebab: dial tcp 127.0.0.1:3306: connect: connection refused"
	const unaskedThird = "Agent tidak berhasil bertanya ke MySQL di server itu, jadi apakah pengaturan sertifikatnya sudah " +
		"tersimpan belum diketahui. Bila MySQL itu masih berjalan dan tidak macet, jangan mulai ulang sebelum Ulangi " +
		"berhasil. Bila mati, nyalakan; bila macet, mulai ulang; bila sambungannya penuh, tunggu; bila login admin ditolak, " +
		"klik Hubungkan MySQL di halaman server itu."
	const keptThird = "Sertifikat lama tidak bisa dimuat kembali oleh MySQL, jadi MySQL di server itu sekarang memakai " +
		"sertifikat baru, yang belum tercatat di panel."
	const unsavedThird = "MySQL di server itu sekarang memakai sertifikat dari panel yang pengaturannya belum tersimpan: " +
		"jangan mulai ulang MySQL di server itu sebelum Ulangi berhasil, karena sertifikat lama (bisa yang sudah habis " +
		"masa berlakunya) bisa dipakai lagi."
	for name, c := range map[string]struct {
		script func(fa *fakeAgent)
		check  func(t *testing.T, got string)
	}{
		"refused": {func(fa *fakeAgent) { fa.failUnchanged("mysql.tlsInstall", rolledBack+".") }, exactly(wantP530(label+rolledBack, kept))},
		"rollback failed": {func(fa *fakeAgent) { fa.fail("mysql.tlsInstall", notBack) },
			exactly(wantP530(label+notBack, "Sertifikat lama juga tidak berhasil dimuat kembali; periksa TLS MySQL di server itu."))},
		"new certificate kept": {func(fa *fakeAgent) { fa.fail("mysql.tlsInstall", newKept) },
			exactly(wantP530(label+newKept, keptThird))},
		"new certificate unsaved": {func(fa *fakeAgent) { fa.fail("mysql.tlsInstall", unsaved) },
			exactly(wantP530(label+unsaved, unsavedThird))},
		"saved state unknown": {func(fa *fakeAgent) { fa.fail("mysql.tlsInstall", unknown) },
			exactly(wantP530(label+unknown, unknownThird))},
		"MySQL not answering": {func(fa *fakeAgent) { fa.fail("mysql.tlsInstall", unasked) },
			exactly(wantP530(label+unasked, unaskedThird))},
		"client certificates": {func(fa *fakeAgent) { fa.fail("mysql.tlsInstall", refusal) }, exactly(label + refusal + ". " + wantP532)},
		"many accounts": {func(fa *fakeAgent) { fa.fail("mysql.tlsInstall", longRefusal) },
			func(t *testing.T, got string) { wantContains(t, got, "pengguna@10.0.0.9", wantP532) }},
		"request refused": {func(fa *fakeAgent) { fa.fail("mysql.tlsRequest", "disk penuh") }, exactly(wantP530(label+"disk penuh", kept))},
		"old agent": {func(fa *fakeAgent) { fa.oldAgent("mysql.tlsRequest", "mysql.tlsInstall") },
			func(t *testing.T, got string) { wantContains(t, got, "Sebab: Agent di db-master "+msgOldAgent, kept) }},
		"answer lost": {func(fa *fakeAgent) {
			fa.mu.Lock()
			fa.dropReply = map[string]bool{"mysql.tlsInstall": true}
			fa.mu.Unlock()
		}, unsure},
		"other serial": {func(fa *fakeAgent) {
			fa.reply("mysql.tlsInstall", proto.TLSInstallResult{Serial: strings.Repeat("0f", 16), Reloaded: true})
		}, unsure},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			fa := e.connectedMaster("db-master")
			scriptPrepare(fa)
			c.script(fa)
			id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
			if err != nil {
				t.Fatal(err)
			}
			j, steps := e.waitJob(id, store.JobFailed)
			if j.CurrentStep != 2 || steps[2].Status != store.StepFailed {
				t.Fatalf("job %+v steps %+v", j, steps)
			}
			c.check(t, j.Error)
			if n := fa.count("mysql.ensureCheckAccount"); n != 0 {
				t.Errorf("login created %d times", n)
			}
		})
	}
}

func exactly(want string) func(*testing.T, string) {
	return func(t *testing.T, got string) {
		t.Helper()
		if got != want {
			t.Errorf("error\n%q\nwant\n%q", got, want)
		}
	}
}

// unsure is P611: the outcome of the install is not known.
func unsure(t *testing.T, got string) {
	t.Helper()
	wantContains(t, got, "Hasil pemasangan sertifikat MySQL di master db-master tidak diketahui",
		"lalu tekan Ulangi; sertifikatnya dipasang lagi.")
	if strings.Contains(got, "tidak berubah") {
		t.Errorf("%q claims nothing changed", got)
	}
}

// The login is made last, after the certificate is seen served again.
func TestPrepareMasterCreatesLoginLast(t *testing.T) {
	e := newEnv(t)
	fa := e.connectedMaster("db-master")
	var restarted atomic.Bool
	scriptNeedsRestart(fa, &restarted)
	id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobWaiting)
	if err := approveShown(e.r, id, JobAck{}); err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	var order []string
	for _, c := range fa.cmds(0) {
		if c != "mysql.status" && c != "mysql.preflight" {
			order = append(order, c)
		}
	}
	if want := []string{"mysql.configure", "mysql.tlsRequest", "mysql.tlsInstall", "mysql.restart", "mysql.tlsInstall",
		"mysql.ensureCheckAccount"}; !slices.Equal(order, want) {
		t.Errorf("order %v, want %v", order, want)
	}
	var check proto.TLSInstallParams
	fa.params("mysql.tlsInstall", &check)
	if !check.CheckOnly || check.VerifyHost != "10.0.0.1" || check.CertPEM != "" {
		t.Errorf("check params %+v", check)
	}
	if fa.count("mysql.ensureCheckAccount") != 1 {
		t.Error("no login after the certificate was proven")
	}

	// Another certificate served: no login.
	e2 := newEnv(t)
	fa = e2.connectedMaster("db-master")
	scriptPrepare(fa)
	install := fa.handlerFor("mysql.tlsInstall")
	fa.on("mysql.tlsInstall", func(raw json.RawMessage) (any, error) {
		var p proto.TLSInstallParams
		json.Unmarshal(raw, &p)
		if p.CheckOnly {
			return proto.TLSInstallResult{Serial: strings.Repeat("0f", 16)}, nil
		}
		return install(raw)
	})
	id, err = e2.r.StartPrepareMaster(context.Background(), fa.id)
	if err != nil {
		t.Fatal(err)
	}
	j, _ := e2.waitJob(id, store.JobFailed)
	wantContains(t, j.Error, "Panel sudah memasang sertifikat MySQL di master db-master, tetapi sesudah MySQL menyala",
		strings.Repeat("0f", 16), "Login pemeriksaan dbpanel_cek tidak disentuh.", "mulai lagi Siapkan master")
	if j.CurrentStep != 4 || fa.count("mysql.ensureCheckAccount") != 0 {
		t.Errorf("step %d, %d logins", j.CurrentStep, fa.count("mysql.ensureCheckAccount"))
	}
	if inv, _ := e2.st.GetInventory(fa.id); inv.MasterReady {
		t.Error("master ready without a proven certificate")
	}
}

// A failure in any step before the login is made leaves a job Ulangi
// finishes, with one topology and one password.
func TestPrepareMasterRetryEveryStep(t *testing.T) {
	for name, c := range map[string]struct {
		cmd  string
		nth  int // the call of cmd that fails
		step int
	}{
		"preflight": {"mysql.preflight", 1, 0},
		"configure": {"mysql.configure", 1, 1},
		"request":   {"mysql.tlsRequest", 1, 2},
		"install":   {"mysql.tlsInstall", 1, 2},
		"restart":   {"mysql.restart", 1, 3},
		"status":    {"mysql.status", 2, 4},
		"check":     {"mysql.tlsInstall", 2, 4},
		"login":     {"mysql.ensureCheckAccount", 1, 4},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			fa := e.connectedMaster("db-master")
			var restarted atomic.Bool
			scriptNeedsRestart(fa, &restarted)
			ok := fa.handlerFor(c.cmd)
			var n atomic.Int32
			var passwords []string
			fa.on(c.cmd, func(raw json.RawMessage) (any, error) {
				if int(n.Add(1)) == c.nth {
					return nil, &commands.ParamError{Msg: "gagal sekali"}
				}
				return ok(raw)
			})
			id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
			if err != nil {
				t.Fatal(err)
			}
			// run goes on to the job's end, approving the restart.
			run := func() store.Job {
				t.Helper()
				var j store.Job
				e.waitFor("job stops", func() bool {
					j, _, _ = e.st.GetJob(id)
					return j.Status == store.JobWaiting || j.Status == store.JobFailed || j.Status == store.JobSucceeded
				})
				if j.Status == store.JobWaiting {
					if err := approveShown(e.r, id, JobAck{}); err != nil {
						t.Fatal(err)
					}
					e.waitFor("job ends", func() bool {
						j, _, _ = e.st.GetJob(id)
						return j.Status == store.JobFailed || j.Status == store.JobSucceeded
					})
				}
				return j
			}
			j := run()
			if j.Status != store.JobFailed || j.CurrentStep != c.step {
				t.Fatalf("first run: %+v", j)
			}
			if err := e.r.Retry(id, JobAck{}); err != nil {
				t.Fatal(err)
			}
			if j = run(); j.Status != store.JobSucceeded {
				t.Fatalf("after Ulangi: %+v", j)
			}
			for _, raw := range fa.allParams("mysql.ensureCheckAccount") {
				var p proto.EnsureCheckAccountParams
				json.Unmarshal([]byte(raw), &p)
				passwords = append(passwords, p.Password)
			}
			topos, err := e.st.ListTopologies()
			if err != nil || len(topos) != 1 {
				t.Fatalf("topologies %v %v", topos, err)
			}
			plain, err := e.box.Open(topos[0].ReplPasswordEnc)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range passwords {
				if p != string(plain) {
					t.Error("another password was sent")
				}
			}
			if len(passwords) == 0 {
				t.Error("no login made")
			}
		})
	}
}

// The login was made but its answer was lost: Ulangi finds it, its password
// logs in, and the job succeeds.
func TestPrepareMasterLostLoginAnswer(t *testing.T) {
	e := newEnv(t)
	fa := e.connectedMaster("db-master")
	scriptPrepare(fa)
	fa.mu.Lock()
	fa.dropReply = map[string]bool{"mysql.ensureCheckAccount": true}
	fa.mu.Unlock()
	id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobFailed)
	fa.mu.Lock()
	fa.dropReply = nil
	fa.mu.Unlock()
	fa.attach()
	fa.reply("mysql.ensureCheckAccount", proto.EnsureCheckAccountResult{Created: false, LoginOK: true})
	if err := e.r.Retry(id, JobAck{}); err != nil {
		t.Fatal(err)
	}
	e.waitFor("success", func() bool {
		j, _, _ := e.st.GetJob(id)
		return j.Status == store.JobSucceeded
	})
}

// An account of an older dbpanel stops Siapkan master in its first step,
// before anything is changed (P550).
func TestPrepareMasterStopsOnLegacyAccount(t *testing.T) {
	const want = "Di server db-master masih ada akun dbpanel_repl dari pemasangan lama. Akun itu bisa menyalin data dari " +
		"alamat mana pun, jadi Siapkan master berhenti sebelum mengubah apa pun. Bila tidak ada server lain yang " +
		"memakainya, jalankan sebagai root MySQL di server itu: DROP USER 'dbpanel_repl'@'%'; Lalu tekan Ulangi."
	e := newEnv(t)
	fa := e.connectedMaster("db-master")
	scriptPrepare(fa)
	fa.reply("mysql.preflight", proto.PreflightResult{Status: masterStatus(), Worst: proto.CheckOK, ServedCertCheck: true,
		LegacyAccounts: []string{"'dbpanel_repl'@'%'"}})
	id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
	if err != nil {
		t.Fatal(err)
	}
	j, _ := e.waitJob(id, store.JobFailed)
	if j.CurrentStep != 0 || j.Error != want {
		t.Errorf("step %d, error %q\nwant %q", j.CurrentStep, j.Error, want)
	}
	wantCmds(t, "master", fa.cmds(0), []string{"mysql.preflight"})
}

// Rows the agent reports that are not the old account's are never put into
// the command the operator is told to run.
func TestPrepareMasterLegacyAccountRows(t *testing.T) {
	for _, c := range []struct {
		rows []string
		want string
	}{
		{[]string{"'dbpanel_repl'@'10.0.0.%'", "'dbpanel_repl'@'%'"},
			"DROP USER 'dbpanel_repl'@'10.0.0.%', 'dbpanel_repl'@'%';"},
		{[]string{"'root'@'localhost'"}, "DROP USER 'dbpanel_repl'@'%';"},
		{[]string{"'dbpanel_repl'@'%'; DROP DATABASE x; --'"}, "DROP USER 'dbpanel_repl'@'%';"},
	} {
		e := newEnv(t)
		fa := e.connectedMaster("db-master")
		scriptPrepare(fa)
		fa.reply("mysql.preflight", proto.PreflightResult{Status: masterStatus(), Worst: proto.CheckOK,
			ServedCertCheck: true, LegacyAccounts: c.rows})
		id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
		if err != nil {
			t.Fatal(err)
		}
		j, _ := e.waitJob(id, store.JobFailed)
		if !strings.Contains(j.Error, ": "+c.want+" Lalu") || strings.Contains(j.Error, "DATABASE") || strings.Contains(j.Error, "root'@") {
			t.Errorf("rows %q: error %q lacks %q", c.rows, j.Error, c.want)
		}
	}
}

// A check login whose password is not the topology's stops Verifikasi with
// the DROP USER that clears it, on a first run and again on the next job.
func TestPrepareMasterForeignCheckLogin(t *testing.T) {
	e := newEnv(t)
	fa := e.connectedMaster("db-master")
	scriptPrepare(fa)
	fa.reply("mysql.ensureCheckAccount", proto.EnsureCheckAccountResult{Created: false, LoginOK: false})
	for range 2 {
		id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
		if err != nil {
			t.Fatal(err)
		}
		j, _ := e.waitJob(id, store.JobFailed)
		if j.CurrentStep != 4 {
			t.Errorf("failed in step %d", j.CurrentStep)
		}
		wantContains(t, j.Error, "login pemeriksaan dbpanel_cek sudah ada di master ini dari persiapan sebelumnya",
			"DROP USER 'dbpanel_cek'@'%';", "Ulangi")
		if inv, err := e.st.GetInventory(fa.id); err != nil || inv.MasterReady {
			t.Errorf("MasterReady = %v (%v), want false", inv.MasterReady, err)
		}
	}
}

// TestPrepareMasterCertStateNotKnown: after an install whose outcome was
// never proven, a later failure the agent says nothing about (or that never
// reaches it) must not call the old certificate unchanged. A recorded
// install ends that.
func TestPrepareMasterCertStateNotKnown(t *testing.T) {
	const label = "Pesan dari agent db-master (bukan dari panel): "
	const third = "Data tidak diubah, tetapi panel belum tahu keadaan sertifikat di server ini, karena sebuah " +
		"pemasangan sertifikat di sana belum dipastikan hasilnya; pemasangan yang berhasil akan memastikannya."
	e := newEnv(t)
	fa := e.connectedMaster("db-master")
	scriptPrepare(fa)
	lost := func(on bool) {
		fa.mu.Lock()
		fa.dropReply = map[string]bool{"mysql.tlsInstall": on}
		fa.mu.Unlock()
	}
	lost(true)
	id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
	if err != nil {
		t.Fatal(err)
	}
	j, _ := e.waitJob(id, store.JobFailed)
	unsure(t, j.Error)
	lost(false)

	// Ulangi fails before the install is sent.
	fa.mu.Lock()
	request := fa.script["mysql.tlsRequest"]
	fa.mu.Unlock()
	fa.fail("mysql.tlsRequest", "disk penuh")
	e.retry(id)
	j, _ = e.waitJob(id, store.JobFailed)
	exactly(wantP530(label+"disk penuh", third))(t, j.Error)
	// A new job knows it too.
	id2, err := e.r.StartPrepareMaster(context.Background(), fa.id)
	if err != nil {
		t.Fatal(err)
	}
	j, _ = e.waitJob(id2, store.JobFailed)
	exactly(wantP530(label+"disk penuh", third))(t, j.Error)

	// An install that is recorded settles it.
	fa.mu.Lock()
	if request == nil {
		delete(fa.script, "mysql.tlsRequest")
	} else {
		fa.script["mysql.tlsRequest"] = request
	}
	fa.mu.Unlock()
	e.retry(id2)
	e.waitJob(id2, store.JobSucceeded)
	fa.fail("mysql.tlsRequest", "disk penuh")
	id3, err := e.r.StartPrepareMaster(context.Background(), fa.id)
	if err != nil {
		t.Fatal(err)
	}
	j, _ = e.waitJob(id3, store.JobFailed)
	if strings.Contains(j.Error, third) || !strings.Contains(j.Error, "tidak berubah") {
		t.Errorf("after a recorded install: %q", j.Error)
	}
}

// TestCertMarkNeedsAPositiveAnswer: the mark is cleared by the agent saying
// that the install changed nothing, never by words missing from a message
// that may have been cut.
func TestCertMarkNeedsAPositiveAnswer(t *testing.T) {
	long := "pasang sertifikat MySQL gagal: " + strings.Repeat("x", 2000) + "; " + proto.PhraseOldCertNotBack + " (y)"
	for name, c := range map[string]struct {
		agent     string
		unchanged bool
	}{"cut before the phrase": {long, false}, "says nothing": {"disk penuh", false}, "answers unchanged": {long, true}} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			fa := e.connectedMaster("db-master")
			scriptPrepare(fa)
			if c.unchanged {
				fa.failUnchanged("mysql.tlsInstall", c.agent)
			} else {
				fa.fail("mysql.tlsInstall", c.agent)
			}
			id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
			if err != nil {
				t.Fatal(err)
			}
			e.waitJob(id, store.JobFailed)
			v, err := e.st.GetSetting("mysql_cert_unproven:" + strconv.FormatInt(fa.id, 10))
			if err != nil || (v == "") != c.unchanged {
				t.Errorf("mark = %q, %v; want cleared %v", v, err, c.unchanged)
			}
		})
	}
}

// dropAfterIssue is the MySQL CA with an agent that drops once the panel has
// its request: the install is never sent.
type dropAfterIssue struct {
	MySQLCA
	drop func()
}

func (c dropAfterIssue) IssueMySQLCert(csr []byte, serverID int64, hosts []string) ([]byte, string, time.Time, error) {
	defer c.drop()
	return c.MySQLCA.IssueMySQLCert(csr, serverID, hosts)
}

// TestCertInstallNeverSent: an install that never left the panel is not one
// whose outcome is unknown: no mark stays, and the job says nothing changed.
func TestCertInstallNeverSent(t *testing.T) {
	e := newEnv(t)
	fa := e.connectedMaster("db-master")
	scriptPrepare(fa)
	e.r.d.MySQLCA = dropAfterIssue{MySQLCA: e.r.d.MySQLCA, drop: fa.detach}
	id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
	if err != nil {
		t.Fatal(err)
	}
	j, _ := e.waitJob(id, store.JobFailed)
	if n := fa.count("mysql.tlsInstall"); n != 0 {
		t.Fatalf("install reached the agent %d times", n)
	}
	wantContains(t, j.Error, "Data dan sertifikat lama tidak berubah.")
	v, err := e.st.GetSetting("mysql_cert_unproven:" + strconv.FormatInt(fa.id, 10))
	if err != nil || v != "" {
		t.Errorf("mark = %q, %v; want cleared", v, err)
	}
}
