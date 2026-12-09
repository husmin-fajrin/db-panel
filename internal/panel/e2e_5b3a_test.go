package panel

import (
	"context"
	"database/sql"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	healthmon "github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Operator texts of Plan 5b-3 part A the end-to-end tests look for (spec
// 5.11), copied from the code.
const (
	// T10: "Buka kunci promote" opened the lock; %s is the master.
	text5b3T10 = "Kunci promote di master %s dibuka; aplikasi bisa menulis lagi."
	// T12b: "Ulangi" of a planned promote not sent while its lock stands.
	text5b3T12b = `Master %s mungkin masih terkunci oleh promote ini. Tekan "Buka kunci promote" dulu; sesudah ` +
		`kuncinya terbuka, "Ulangi dari tahap ini" tersedia lagi.`
	// T15b, its parts around the action's name and the job.
	text5b3T15bHead = "Master %s mungkin masih terkunci oleh promote terencana sebelumnya."
	text5b3T15bBody = "tidak dijalankan selama itu: memuat data membuat replika bisa ditulis sebentar, dan penjaga kunci " +
		`master bisa mengkarantina master.`
	// P256: the ending of T15b while the panel does not know whether the
	// job's page shows the decision box (here its read of the candidate
	// failed: the candidate's MySQL is down); %s is the job, which the page
	// shows as a link (its words are split by spaces on the page).
	text5b3P256 = "Buka pekerjaan promote %s : tindakan yang tersedia ada di sana."
	// The start of T17, the job log line of a lock the panel could not
	// open.
	text5b3T17 = "Kunci master tidak bisa dibuka ("
	// T19: the master status with read_only ON and super_read_only OFF.
	text5b3T19 = "Master dikunci (read_only aktif, super_read_only mati): akun aplikasi tanpa hak SUPER tidak bisa menulis"
	// T21: the job log line of a failed rebuild whose approval the agent
	// ended; %s is the old master.
	text5b3T21 = `Persetujuan root di server %s untuk bangun ulang ini sudah diakhiri. Untuk mengulang: tekan "Ulangi ` +
		`dari tahap ini", lalu jalankan di server itu perintah approve dengan kode yang ditampilkan.`
)

// pageText is a page's text without tags and with its entities decoded.
func pageText(page string) string { return html.UnescapeString(textOf(page)) }

// persistedFlags is what performance_schema.persisted_variables stores
// for read_only and super_read_only on db ("-" when not stored).
func persistedFlags(t *testing.T, db *sql.DB) (readOnly, superReadOnly string) {
	t.Helper()
	readOnly, superReadOnly = "-", "-"
	rows, err := db.Query("SELECT VARIABLE_NAME, VARIABLE_VALUE FROM performance_schema.persisted_variables " +
		"WHERE VARIABLE_NAME IN ('read_only', 'super_read_only')")
	if err != nil {
		t.Fatalf("persisted_variables: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			t.Fatal(err)
		}
		if name == "read_only" {
			readOnly = value
		} else {
			superReadOnly = value
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return readOnly, superReadOnly
}

// wantMasterOpen checks that db's MySQL runs and stores both read-only
// flags OFF.
func wantMasterOpen(t *testing.T, name string, db *sql.DB) {
	t.Helper()
	waitVar(t, db, "super_read_only", "OFF")
	waitVar(t, db, "read_only", "OFF")
	if ro, sro := persistedFlags(t, db); ro != "OFF" || sro != "OFF" {
		t.Fatalf("%s stores read_only %s, super_read_only %s; want both OFF", name, ro, sro)
	}
}

// resyncPost posts "Resync ulang" of the replica serverID as the dialog
// does (the listed databases, the typed name, a resync token) and returns
// the answer.
func resyncPost(t *testing.T, ui *uiClient, serverID int64, name string) (int, string) {
	t.Helper()
	path := "/replicas/" + strconv.FormatInt(serverID, 10)
	var wipe []string
	for _, m := range wipeListRe.FindAllStringSubmatch(ui.get(path+"?buka=resync"), -1) {
		wipe = append(wipe, m[1])
	}
	return ui.post(path+"/resync", url.Values{"confirm_name": {name}, "wipe_list[]": wipe,
		"confirm_token": {ui.confirmToken(web.ActResync, "replica", serverID)}})
}

// TestE2EKeptPromoteLockThenUnlockLock (spec 5.2, 5.13): a planned promote
// fails while the candidate catches up, because the candidate's host goes
// down (its MySQL, then its agent); the master's agent cannot read the
// candidate, so it keeps the promote lock: the job fails with T17 and the
// master stays read-only (both flags). While the lock record stands,
// Resync ulang of the other replica is refused with T15b and "Ulangi" of
// the promote with T12b. The candidate comes back; "Buka kunci promote"
// (no token) opens the master through the agent's own checks: T10, both
// flags OFF now and stored OFF, and Resync ulang runs again.
func TestE2EKeptPromoteLockThenUnlockLock(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	p, ui, m, ra, rb := e.p, e.ui, e.master, e.ra, e.rb
	start := time.Now()
	e.waitReplicasSeen(t)

	// replika-a falls behind: a session on its MySQL holds a.t's table
	// lock, so its applier waits on the row the master writes next.
	ctx := context.Background()
	hold, err := ra.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hold.Close() })
	if _, err := hold.ExecContext(ctx, "LOCK TABLES a.t READ"); err != nil {
		t.Fatalf("LOCK TABLES on %s: %v", ra.name, err)
	}
	execSQL(t, m.db, "INSERT INTO a.t VALUES (10, 'mengejar')")

	id, _ := e.startPromote(t, ra, proto.PromotePlanned, nil)
	waitForWithin(t, e2eWait, "the promote job at Replika mengejar", func() bool {
		j, steps, err := p.Store.GetJob(id)
		if err != nil {
			t.Fatal(err)
		}
		if j.Status != store.JobRunning && j.Status != store.JobQueued {
			t.Fatalf("promote job %s before the catch-up: %s\n%s", j.Status, j.Error, jobLogText(t, p, id))
		}
		return j.CurrentStep < len(steps) && steps[j.CurrentStep].Name == "Replika mengejar"
	})
	waitVar(t, m.db, "super_read_only", "ON")

	// The candidate's host goes down: its MySQL first, so the master's
	// agent cannot read it when the panel asks it to unlock, then its
	// agent.
	killMySQL(t, ra.inst)
	ra.agent.stop(t)
	job := waitJob(t, p, id, e2ePromoteTimeout, nil)
	if job.Status != store.JobFailed {
		t.Fatalf("promote with the candidate down ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, p, id))
	}
	if log := jobLogText(t, p, id); !strings.Contains(log, text5b3T17) {
		t.Fatalf("job log lacks T17 (%q):\n%s", text5b3T17, log)
	}
	t.Logf("promote failed with the lock kept: %s", job.Error)
	for _, v := range []string{"read_only", "super_read_only"} {
		if got := globalVar(t, m.db, v); got != "ON" {
			t.Fatalf("%s on the master after the failed promote = %s, want ON", v, got)
		}
	}
	jobPage := ui.get("/jobs/" + id)
	if !strings.Contains(jobPage, `action="/jobs/`+id+`/unlock-lock"`) {
		t.Fatalf("job page of the failed promote offers no Buka kunci promote:\n%s", pageText(jobPage))
	}

	// Resync ulang of replika-b is refused with T15b.
	status, body := resyncPost(t, ui, rb.srv(), rb.name)
	text := strings.Join(strings.Fields(pageText(body)), " ")
	// The master's agent refused the unlock and the candidate's MySQL is
	// down, so the panel could not read the box state: P256 ends T15b, and
	// the old ending (which names a button) is not there.
	if status != http.StatusBadRequest ||
		!strings.Contains(text, fmt.Sprintf(text5b3T15bHead+" Resync ulang "+text5b3T15bBody+" "+text5b3P256, m.name, id)) ||
		strings.Contains(text, `Tekan "Buka kunci promote" pada pekerjaan promote`) {
		t.Fatalf("Resync ulang while the lock record stands = %d:\n%s", status, text)
	}
	if j, busy, err := p.Store.ActiveJobForServer(rb.srv()); err != nil || busy {
		t.Fatalf("a refused resync started job %+v (%v)", j, err)
	}
	// "Ulangi dari tahap ini" of the promote is refused with T12b.
	status, body = ui.post("/jobs/"+id+"/retry", url.Values{"backup_ack": {"1"},
		"confirm_token": {ui.confirmToken(web.ActJobRetry+":"+id, "job", job.ServerID)}})
	if text := pageText(body); status != http.StatusConflict || !strings.Contains(text, fmt.Sprintf(text5b3T12b, m.name)) {
		t.Fatalf("Ulangi of the promote while its lock stands = %d:\n%s", status, text)
	}
	if j, _, err := p.Store.GetJob(id); err != nil || j.Status != store.JobFailed {
		t.Fatalf("promote job after the refused Ulangi = %+v, %v; want failed", j, err)
	}

	// The candidate comes back; Buka kunci promote, without a token.
	restartMySQL(t, ra.inst)
	ra.agent.start(t)
	loc := ui.postRedirect("/jobs/"+id+"/unlock-lock", nil)
	if !strings.HasPrefix(loc, "/jobs/"+id) {
		t.Fatalf("unlock-lock redirected to %q", loc)
	}
	if text := pageText(ui.get(loc)); !strings.Contains(text, fmt.Sprintf(text5b3T10, m.name)) {
		t.Fatalf("page after Buka kunci promote lacks T10:\n%s", text)
	}
	wantMasterOpen(t, m.name, m.db)
	execSQL(t, m.db, "INSERT INTO a.t VALUES (11, 'sesudah-buka-kunci')")

	// Resync ulang runs again.
	resyncThroughUI(t, p, ui, rb.srv(), rb.name)
	waitRow(t, rb.db, "a", 11, "sesudah-buka-kunci")
	t.Logf("kept lock flow took %s after the topology was ready", time.Since(start).Round(time.Second))
}

// TestE2EMasterWithPersistedReadOnly (spec 5.4, R-188): a master whose
// MySQL stores read_only ON (as after a restart with R-188's values) reads
// "Terkunci" with T19 and raises master_locked; "Buka kunci master" opens
// it and stores both flags OFF. The same with both flags stored ON.
func TestE2EMasterWithPersistedReadOnly(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2ETopology(t)
	p, ui := e.p, e.ui
	for _, c := range []struct {
		name   string
		stmts  []string
		detail string // the status detail that must show; "" for any
	}{
		{"read_only", []string{"SET PERSIST read_only = ON"}, text5b3T19},
		{"both flags", []string{"SET PERSIST super_read_only = ON", "SET PERSIST read_only = ON"}, ""},
	} {
		execSQL(t, e.masterDB, c.stmts...)
		v := waitStatus(t, p, e.masterSrv, healthmon.StatusLocked)
		if c.detail != "" && v.Status.Detail != c.detail {
			t.Fatalf("%s: master status detail = %q, want %q", c.name, v.Status.Detail, c.detail)
		}
		waitForWithin(t, e2eWait, c.name+": master_locked open", func() bool {
			_, open := openAlert(t, p, healthmon.KindMasterLocked, e.masterSrv)
			return open
		})
		path := fmt.Sprintf("/masters/%d", e.masterSrv)
		page := ui.get(path)
		if !strings.Contains(page, `data-open-modal="modal-unlock"`) ||
			(c.detail != "" && !strings.Contains(pageText(page), c.detail)) {
			t.Fatalf("%s: master page lacks Buka kunci master or the detail:\n%s", c.name, pageText(page))
		}
		loc := ui.postRedirect(path+"/unlock", url.Values{"confirm_name": {e.masterName},
			"confirm_token": {ui.confirmToken(web.ActUnlockMaster, "master", e.masterSrv)}})
		if loc != path+"?pesan=kunci-dibuka" {
			t.Fatalf("%s: Buka kunci master redirected to %q", c.name, loc)
		}
		wantMasterOpen(t, e.masterName, e.masterDB)
		waitStatus(t, p, e.masterSrv, healthmon.StatusHealthy)
		waitForWithin(t, e2eWait, c.name+": master_locked closed", func() bool {
			_, open := openAlert(t, p, healthmon.KindMasterLocked, e.masterSrv)
			return !open
		})
		t.Logf("%s stored ON: Terkunci, then opened by Buka kunci master", c.name)
	}
}

// approveCodeOf is the code of the approve command in text, "" for none.
func approveCodeOf(text string) string {
	if m := approveCodeRe.FindStringSubmatch(text); m != nil {
		return m[1]
	}
	return ""
}

// approveOn runs "dbpanel agent approve <code>" as root on n, answering
// "ya".
func approveOn(t *testing.T, n *e2eNode, code string) {
	t.Helper()
	var out, errOut strings.Builder
	seams, _ := nodeCLISeams(n)
	if rc := agent.RunCLIWith([]string{"approve", code, "--dir", n.agent.dir}, strings.NewReader("ya\n"), &out, &errOut,
		seams); rc != 0 {
		t.Fatalf("approve %s on %s exited %d\nstdout:\n%s\nstderr:\n%s", code, n.name, rc, out.String(), errOut.String())
	}
}

// TestE2ERebuildFailedThenRetryWaitsForApproval (spec 5.5, R-203): the
// rebuild of the old master fails at "Salin data": a row on the new master
// is larger than the old master's max_allowed_packet, so loading the dump
// there is refused. The job log
// says T21, the approval file on the old master's agent is gone, and
// "Ulangi dari tahap ini" stops at the approval again with a new code;
// once root approves it, the rebuild ends.
func TestE2ERebuildFailedThenRetryWaitsForApproval(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	p, ui, m, ra := e.p, e.ui, e.master, e.ra
	start := time.Now()
	e.promotePlannedTo(t, ra)

	// A 64 KiB row on the new master, and a 16 KiB packet limit on the old
	// master: the dump's INSERT of that row is refused where it is loaded.
	// The limit is PERSISTed: "Siapkan replika" restarts the old master's
	// MySQL before the copy, which would drop a SET GLOBAL value.
	execSQL(t, ra.db, "CREATE TABLE a.big (id INT PRIMARY KEY, b LONGBLOB)",
		"INSERT INTO a.big VALUES (1, REPEAT('x', 65536))")
	var packet string
	if err := m.db.QueryRow("SELECT @@GLOBAL.max_allowed_packet").Scan(&packet); err != nil {
		t.Fatal(err)
	}
	execSQL(t, m.db, "SET PERSIST max_allowed_packet = 16384")

	formPath := fmt.Sprintf("/masters/%d/replicas/new?bangun-ulang=%d", ra.srv(), m.srv())
	firstCode := approveCodeOf(ui.get(formPath))
	id := e.startRebuild(t, ra, m)
	job := waitJob(t, p, id, e2eCreateTimeout, func(j store.Job) bool {
		// Before the copy: Setujui asks the backup tick (task 24).
		ui.approveJobAck(j, true, rebuildApproveTick(t, j))
		return true
	})
	_, steps, err := p.Store.GetJob(id)
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != store.JobFailed || steps[job.CurrentStep].Name != "Salin data" {
		t.Fatalf("rebuild with a row over the target's packet limit ended %s at %q: %s\n%s", job.Status,
			steps[job.CurrentStep].Name, job.Error, jobLogText(t, p, id))
	}
	t.Logf("rebuild failed at %q: %s", steps[job.CurrentStep].Name, job.Error)
	if log := jobLogText(t, p, id); !strings.Contains(log, fmt.Sprintf(text5b3T21, m.name)) {
		t.Fatalf("job log lacks T21:\n%s", log)
	}
	if _, err := os.Stat(filepath.Join(m.agent.dir, mysql.RebuildApprovalFile)); !os.IsNotExist(err) {
		t.Fatalf("approval file on the old master after the failed copy: %v; want gone", err)
	}
	// The cause goes before the retry: the persisted limit and its running value.
	execSQL(t, m.db, "RESET PERSIST max_allowed_packet", "SET GLOBAL max_allowed_packet = "+packet)

	// Ulangi dari tahap ini is refused for the approval, with a new code;
	// the job stays failed.
	jobPath := "/jobs/" + id
	// The failed attempt dropped the confirmed leftover a before its copy
	// failed: data is destroyed, so its Ulangi asks no backup tick (task
	// 24).
	retry := func() (int, string) {
		t.Helper()
		return ui.post(jobPath+"/retry", ui.retryForm(id, m.srv(), false))
	}
	status, body := retry()
	refusal := pageText(body)
	code := approveCodeOf(refusal)
	if status != http.StatusConflict || !strings.Contains(refusal, "butuh persetujuan di server itu") || code == "" {
		t.Fatalf("Ulangi without a new approval = %d, want 409 with the approval refusal and a code:\n%s", status, refusal)
	}
	if code == firstCode {
		t.Fatalf("Ulangi names the first code %s again", code)
	}
	if j, _, err := p.Store.GetJob(id); err != nil || j.Status != store.JobFailed {
		t.Fatalf("job after the refused Ulangi = %s, %v; want failed", j.Status, err)
	}
	t.Logf("Ulangi refused for the approval with code %s (first %s)", code, firstCode)

	// Root approves the new code; Ulangi runs to the end.
	approveOn(t, m, code)
	if status, body := retry(); status != http.StatusSeeOther {
		t.Fatalf("Ulangi after the new approval = %d:\n%s", status, pageText(body))
	}
	job = waitJob(t, p, id, e2eCreateTimeout, func(j store.Job) bool {
		// The attempt that dropped a destroyed data: no wait of the
		// retried rebuild asks the backup tick.
		ui.approveJobAck(j, true, false)
		return true
	})
	if job.Status != store.JobSucceeded {
		t.Fatalf("rebuild after the new approval ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, p, id))
	}
	if srv, err := p.Store.GetServer(m.srv()); err != nil || srv.Role != store.RoleReplica {
		t.Fatalf("old master after the rebuild = %+v, %v; want a replica", srv, err)
	}
	execSQL(t, ra.db, "INSERT INTO a.t VALUES (400, 'sesudah-setuju-lagi')")
	waitRow(t, m.db, "a", 400, "sesudah-setuju-lagi")
	t.Logf("failed copy flow took %s after the topology was ready", time.Since(start).Round(time.Second))
}
