package panel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/panel/hub"
	healthmon "github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/proto"
	"github.com/husmin-fajrin/db-panel/internal/version"
)

// Operator texts of Plan 5b-3 part B the end-to-end tests look for (spec
// 5.11 and the plan's P ids), copied from the code.
const (
	// P45: Ulangi of a sent promote whose candidate reads read_only ON,
	// super_read_only OFF; %s is the candidate.
	text5b3P45 = `Kandidat %s terbaca terkunci hanya untuk aplikasi (read_only ON, super_read_only OFF), jadi panel ` +
		`belum tahu apakah promote sudah membukanya. Tidak ada yang diubah. Bila tidak ada yang menulis ke kandidat itu, ` +
		`tekan "Kunci kembali" di halaman replika kandidat (bila tombol itu belum ada, tunggu pekerjaan lain di kandidat ` +
		`itu selesai atau laporan berikutnya masuk), lalu tekan "Ulangi dari tahap ini" lagi.`
	// T14t: the tail of P45 for a planned promote whose lock record
	// stands; %s is the master.
	text5b3T14t = "Master %s tetap baca-saja selama itu. Bila kandidat tidak akan kembali, buka master di " +
		"servernya: sudo dbpanel agent unlock-master. Jalankan itu hanya sesudah Anda memastikan kandidat bukan master dan " +
		"tidak akan menjadi master: MySQL-nya terbaca baca-saja di server kandidat itu sendiri, atau host-nya mati."
	// T13b: Ulangi of a planned promote the candidate proves changed
	// nothing; %s is the candidate.
	text5b3T13b = `Promote ini belum mengganti master: kandidat %s masih baca-saja. Pekerjaan ini digagalkan. Bila ` +
		`master masih terkunci, tekan "Buka kunci promote". Sesudah itu: "Ulangi dari tahap ini" bila konfirmasi ` +
		`terakhirnya belum lewat 24 jam, atau promote baru.`
	// P92: the job log line of a promote that failed with its candidate
	// half-locked.
	text5b3P92 = "Kandidat terbaca terkunci hanya untuk aplikasi (read_only ON, super_read_only OFF), jadi panel " +
		"belum tahu apakah promote sudah membukanya; kunci master tidak dibuka. Tekan Ulangi untuk melanjutkan promote."
	// A2: the agent's answer when every command slot is taken.
	text5b3A2 = "agent sedang sibuk (terlalu banyak perintah berjalan); coba lagi sebentar"
	// The label before an agent's words on a page (spec 5.6); %s the
	// server, %s its words.
	text5b3AgentLabel = "Pesan dari agent %s (bukan dari panel): %s"
)

// e2eAgentSlots is the agent's limit of panel commands running at once
// (spec 5.6; maxRequests in internal/agent/runtime.go, which this package
// cannot read). TestE2EAgentBusy measures it: that many commands run, the
// next is refused.
const e2eAgentSlots = 64

// TestE2EUnlockOfferedOnOneZeroCandidate (spec 5.2 row 5, P45): a planned
// promote's candidate reads read_only ON, super_read_only OFF ("1 0")
// when mysql.promote reaches it: someone switched super_read_only off
// while the candidate caught up. Its agent refuses to open it, and the
// panel cannot tell whether the promote opened it: the job ends partial
// with P92 and the master's lock kept. "Ulangi dari tahap ini" is refused
// with P45 (and T14t), which sends the operator to "Kunci kembali" on the
// candidate's page: that page offers it, and pressing it relocks the
// candidate (super_read_only ON in its MySQL). The next Ulangi reads both
// flags ON: the job fails with T13b and the master is open again.
func TestE2EUnlockOfferedOnOneZeroCandidate(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	p, ui, m, ra := e.p, e.ui, e.master, e.ra
	start := time.Now()
	e.waitReplicasSeen(t)

	// replika-a falls behind, so the promote waits at "Replika mengejar".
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

	// The candidate turns "1 0", then catches up.
	execSQL(t, ra.db, "SET GLOBAL super_read_only = OFF")
	if _, err := hold.ExecContext(ctx, "UNLOCK TABLES"); err != nil {
		t.Fatal(err)
	}
	var job store.Job
	waitForWithin(t, e2ePromoteTimeout, "the promote job to end", func() bool {
		j, _, err := p.Store.GetJob(id)
		if err != nil {
			t.Fatal(err)
		}
		job = j
		return j.Status != store.JobRunning && j.Status != store.JobQueued
	})
	log := jobLogText(t, p, id)
	if job.Status != store.JobPartial || !strings.Contains(log, text5b3P92) {
		t.Fatalf("promote with a 1 0 candidate ended %s (%s), want partial with P92:\n%s", job.Status, job.Error, log)
	}
	for _, v := range []string{"read_only", "super_read_only"} {
		if got := globalVar(t, m.db, v); got != "ON" {
			t.Fatalf("%s on the master after the partial promote = %s, want ON", v, got)
		}
	}
	if ro, sro := globalVar(t, ra.db, "read_only"), globalVar(t, ra.db, "super_read_only"); ro != "ON" || sro != "OFF" {
		t.Fatalf("candidate after the partial promote reads read_only %s, super_read_only %s; want ON, OFF", ro, sro)
	}

	// Ulangi is refused with P45 and its tail, whole.
	retry := func() (int, string) {
		t.Helper()
		return ui.post("/jobs/"+id+"/retry", url.Values{"backup_ack": {"1"},
			"confirm_token": {ui.confirmToken(web.ActJobRetry+":"+id, "job", job.ServerID)}})
	}
	status, body := retry()
	want := fmt.Sprintf(text5b3P45, ra.name) + " " + fmt.Sprintf(text5b3T14t, m.name)
	if text := pageText(body); status != http.StatusConflict || !strings.Contains(text, want) {
		t.Fatalf("Ulangi with a 1 0 candidate = %d, want 409 with P45 and T14t %q:\n%s", status, want, text)
	}
	if j, _, err := p.Store.GetJob(id); err != nil || j.Status != store.JobPartial {
		t.Fatalf("promote job after the refused Ulangi = %+v, %v; want partial", j, err)
	}

	// The candidate's page offers Kunci kembali, and it relocks.
	waitForWithin(t, e2eWait, "the candidate shown unlocked", func() bool {
		v, ok := p.Monitor.View(ra.srv())
		return ok && v.Status.LockLost
	})
	raPath := "/replicas/" + strconv.FormatInt(ra.srv(), 10)
	page := ui.get(raPath)
	if !strings.Contains(page, `data-open-modal="modal-relock">Kunci kembali</button>`) ||
		!strings.Contains(page, `action="`+raPath+`/relock"`) {
		t.Fatalf("the candidate's page does not offer Kunci kembali:\n%s", pageText(page))
	}
	if loc := ui.postRedirect(raPath+"/relock", nil); loc != raPath+"?pesan=dikunci" {
		t.Fatalf("Kunci kembali redirected to %q", loc)
	}
	if ro, sro := globalVar(t, ra.db, "read_only"), globalVar(t, ra.db, "super_read_only"); ro != "ON" || sro != "ON" {
		t.Fatalf("candidate after Kunci kembali reads read_only %s, super_read_only %s; want ON, ON", ro, sro)
	}

	// Ulangi again: the candidate's evidence is read anew. Both flags ON
	// and its agent's job proven ended: the promote changed nothing, so
	// the job fails with T13b and the master's lock is lifted.
	status, body = retry()
	text := pageText(body)
	if want := fmt.Sprintf(text5b3T13b, ra.name); status != http.StatusConflict || !strings.Contains(text, want) ||
		strings.Contains(text, fmt.Sprintf(text5b3P45, ra.name)) {
		t.Fatalf("Ulangi after Kunci kembali = %d, want 409 with T13b %q and no P45:\n%s", status, want, text)
	}
	if j, _, err := p.Store.GetJob(id); err != nil || j.Status != store.JobFailed {
		t.Fatalf("promote job after the second Ulangi = %+v, %v; want failed", j, err)
	}
	wantMasterOpen(t, m.name, m.db)
	t.Logf("1 0 candidate flow took %s after the topology was ready", time.Since(start).Round(time.Second))
}

// TestE2EAgentBusy (spec 5.6, R-186): an agent with e2eAgentSlots commands
// hanging answers the next one at once with A2, and a panel action that
// needs it ("Segarkan" of the server's inventory) shows A2 labelled as the
// agent's words, with nothing saying the command may have been sent. Once
// the commands end, the same action works.
func TestE2EAgentBusy(t *testing.T) {
	skipWithoutE2E(t)
	inst := testmysql.Start(t, testmysql.Options{})
	openInstance(t, inst) // the agents' account
	var logs syncBuffer
	o := testOptions(t)
	o.Version = version.Version
	o.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("panel and agent log:\n%s", tail(logs.String(), 200))
		}
	})
	p := newPanel(t, o)
	uiAddr, _ := startPanel(t, p)
	const name = "sibuk-e2e"
	ag := pairE2EAgent(t, p, name, inst, &logs)
	// e2e.hang runs until released (or its request ends).
	entered := make(chan struct{}, 4*e2eAgentSlots)
	release := make(chan struct{})
	var releaseOnce sync.Once
	free := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(free)
	ag.commands = func(reg *commands.Registry) {
		reg.Register("e2e.hang", func(ctx context.Context, _ json.RawMessage) (any, error) {
			entered <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
			return struct{}{}, nil
		})
	}
	ag.start(t)
	ui := newUIClient(t, "https://"+uiAddr)
	ui.login(readInitialPassword(t, o))
	if loc := ui.connectMySQL(ag.srv, e2eAdminForm()); loc != serverPath(ag.srv)+"?pesan=terhubung" {
		t.Fatalf("connect MySQL redirected to %q", loc)
	}
	refresh := serverPath(ag.srv) + "/mysql/refresh"

	// Fill the agent's slots: one e2e.hang at a time, each running before
	// the next goes. A panel command of its own may hold a slot for a
	// moment: a hang refused then is sent again.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	results := make(chan error, 4*e2eAgentSlots)
	hang := func() { go func() { results <- p.Hub.Call(ctx, ag.srv, "e2e.hang", nil, nil) }() }
	busy := func(err error) bool {
		_, ok := errors.AsType[*hub.AgentError](err)
		return ok && err.Error() == text5b3A2
	}
	running := 0
	deadline := time.Now().Add(e2eWait)
	for running < e2eAgentSlots {
		hang()
		select {
		case <-entered:
			running++
		case err := <-results:
			if !busy(err) {
				t.Fatalf("e2e.hang %d answered %v", running+1, err)
			}
			if time.Now().After(deadline) {
				t.Fatalf("the agent stays busy with %d commands running", running)
			}
			time.Sleep(100 * time.Millisecond)
		case <-time.After(30 * time.Second):
			t.Fatalf("e2e.hang %d neither ran nor was answered", running+1)
		}
	}
	// The next command is refused at once with A2, and none ran.
	hang()
	select {
	case err := <-results:
		if !busy(err) {
			t.Fatalf("command %d answered %v, want A2", e2eAgentSlots+1, err)
		}
	case <-entered:
		t.Fatalf("command %d ran: the agent runs more than %d commands at once", e2eAgentSlots+1, e2eAgentSlots)
	case <-time.After(10 * time.Second):
		t.Fatalf("command %d was not answered at once", e2eAgentSlots+1)
	}
	t.Logf("%d commands running, the next one refused with A2", e2eAgentSlots)

	// Segarkan shows A2 under the agent's label, and no "maybe sent".
	status, body := ui.post(refresh, nil)
	text := pageText(body)
	if want := fmt.Sprintf(text5b3AgentLabel, name, text5b3A2); status != http.StatusBadRequest || !strings.Contains(text, want) {
		t.Fatalf("Segarkan while the agent is busy = %d, want 400 with %q:\n%s", status, want, text)
	}
	for _, not := range []string{"terkirim", proto.ErrOffline.Message, "batas waktu perintah habis"} {
		if strings.Contains(text, not) {
			t.Fatalf("the busy refusal's page says %q:\n%s", not, text)
		}
	}

	// The commands end; the slots are free again.
	free()
	for range e2eAgentSlots {
		select {
		case err := <-results:
			if err != nil {
				t.Fatalf("a released e2e.hang answered %v", err)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("a released e2e.hang did not answer")
		}
	}
	if loc := ui.postRedirect(refresh, nil); !strings.HasPrefix(loc, serverPath(ag.srv)+"?pesan=") {
		t.Fatalf("Segarkan after the commands ended redirected to %q", loc)
	}
}

// Operator texts of Task D19 the end-to-end test looks for.
const (
	// P147: the job log line of a rebuild a panel restart cut off; %s is the
	// old master.
	text5b3P147 = "Panel dimulai ulang selagi bangun ulang ini berjalan. Panel meminta agent server %s mengakhiri " +
		"persetujuan root begitu agent itu tersambung."
	// The job's error after a restart.
	text5b3ResumeError = "panel dimulai ulang saat job berjalan"
)

// freeLoopbackAddr is a loopback address with a port nothing listens on.
func freeLoopbackAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// restartPanel stops the panel and starts a new one on the same data, at
// the same addresses (the agents reconnect to them), and logs in again.
func (e *e2ePromoteTopology) restartPanel(t *testing.T) {
	t.Helper()
	e.stopPanel()
	if err := e.p.Close(); err != nil {
		t.Fatalf("close the panel: %v", err)
	}
	p, err := New(e.opts)
	if err != nil {
		t.Fatalf("start the panel again: %v", err)
	}
	t.Cleanup(func() { p.Close() })
	trustPanel(p)
	configureE2EMonitoring(t, p, e.tg)
	uiAddr, stop := startPanel(t, p)
	e.p, e.stopPanel = p, stop
	e.ui = newUIClient(t, "https://"+uiAddr)
	e.ui.login(readInitialPassword(t, e.opts))
}

// TestE2EPanelRestartMidCopyNeedsNewApproval (Task D19): the panel is
// stopped while the copy of a rebuild runs on the old master, root's
// approval already used by it. The panel started again fails the job, owes
// the agent the end of that approval (P147) and sends it when the agent
// connects (T21); "Ulangi" then stops at the approval with a new code,
// not the one the copy used.
func TestE2EPanelRestartMidCopyNeedsNewApproval(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopologyWith(t, func(o *Options) {
		o.HTTPAddr, o.AgentAddr = freeLoopbackAddr(t), freeLoopbackAddr(t)
	})
	m, ra := e.master, e.ra
	e.promotePlannedTo(t, ra)
	formPath := fmt.Sprintf("/masters/%d/replicas/new?bangun-ulang=%d", ra.srv(), m.srv())
	firstCode := approveCodeOf(e.ui.get(formPath))
	if firstCode == "" {
		t.Fatal("the rebuild form shows no code")
	}
	id := e.startRebuild(t, ra, m)

	// The panel is stopped as soon as the copy command is sent.
	approvedAt := -1
	waitForWithin(t, e2eCreateTimeout, "the copy of the rebuild to be sent", func() bool {
		j, _, err := e.p.Store.GetJob(id)
		if err != nil {
			t.Fatal(err)
		}
		switch j.Status {
		case store.JobWaiting:
			if approvedAt != j.CurrentStep {
				e.ui.approveJobAck(j, false, rebuildApproveTick(t, j))
				approvedAt = j.CurrentStep
			}
		case store.JobRunning:
			return strings.Contains(j.ParamsJSON, `"copy_sent":true`)
		default:
			t.Fatalf("rebuild ended %s before its copy was sent: %s\n%s", j.Status, j.Error, jobLogText(t, e.p, id))
		}
		return false
	})
	e.restartPanel(t)

	// The restart fails the job, which owes the end of the approval; the
	// agent reconnects and is sent it.
	waitForWithin(t, e2eWait, "the agent to connect to the new panel", func() bool { return e.p.Hub.IsOnline(m.srv()) })
	job := waitJob(t, e.p, id, e2eWait, nil)
	if job.Status != store.JobFailed || job.Error != text5b3ResumeError {
		t.Fatalf("rebuild after the restart ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, e.p, id))
	}
	waitForWithin(t, e2eWait, "the owed end of the approval to be paid", func() bool {
		j, _, err := e.p.Store.GetJob(id)
		return err == nil && !strings.Contains(j.ParamsJSON, `"approval_end_debt":true`)
	})
	log := jobLogText(t, e.p, id)
	for _, want := range []string{fmt.Sprintf(text5b3P147, m.name), fmt.Sprintf(text5b3T21, m.name)} {
		if !strings.Contains(log, want) {
			t.Fatalf("job log lacks %q:\n%s", want, log)
		}
	}

	// Ulangi stops at the approval, with a code root has not used.
	jobPath := "/jobs/" + id
	j, _, err := e.p.Store.GetJob(id)
	if err != nil {
		t.Fatal(err)
	}
	form := e.ui.retryForm(id, m.srv(), orchestrator.RebuildAsksBackupTick(j))
	status, body := e.ui.post(jobPath+"/retry", form)
	refusal := pageText(body)
	code := approveCodeOf(refusal)
	if status != http.StatusConflict || !strings.Contains(refusal, "butuh persetujuan di server itu") || code == "" ||
		code == firstCode {
		t.Fatalf("Ulangi after the restart = %d (code the copy used %s):\n%s", status, firstCode, refusal)
	}
	if j, _, _ := e.p.Store.GetJob(id); j.Status != store.JobFailed {
		t.Fatalf("job after the refused Ulangi = %+v", j)
	}
}

// TestE2EOpenMasterLeavingCandidateWrites (Task D11, design item 5): a
// planned promote is canceled at "Replika mengejar" while its candidate
// holds one transaction of its own (a row inserted on it, with
// super_read_only switched off for a moment). The master's agent keeps the
// lock (it will not open beside such a candidate) and the job page shows
// the decision box instead of "Buka kunci promote". "Buka master" (with the
// tick and a password token) holds the candidate, opens the master with
// the set the hold answered, and the master takes writes. The candidate
// reads "Ditahan" with P155 in its Resync dialog; Resync ulang from the
// panel runs to the end, drops that row and leaves no hold record.
func TestE2EOpenMasterLeavingCandidateWrites(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	p, ui, m, ra := e.p, e.ui, e.master, e.ra
	// A table both servers have, for the candidate's own row.
	execSQL(t, m.db, "CREATE DATABASE ownwrites", "CREATE TABLE ownwrites.t (id INT PRIMARY KEY)")
	waitForWithin(t, e2eWait, "ownwrites.t on the candidate", func() bool {
		var n int
		return ra.db.QueryRow("SELECT COUNT(*) FROM ownwrites.t").Scan(&n) == nil
	})
	e.waitReplicasSeen(t)

	// replika-a falls behind, so the promote waits at "Replika mengejar".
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

	// The candidate takes a transaction of its own (a row in a table both
	// servers have) while super_read_only is OFF; the operator cancels the
	// promote. The master's agent will not open beside that candidate: it
	// keeps its lock.
	execSQL(t, ra.db, "SET GLOBAL super_read_only = OFF", "INSERT INTO ownwrites.t VALUES (1)")
	if status, body := ui.post("/jobs/"+id+"/cancel", url.Values{}); status != http.StatusSeeOther {
		t.Fatalf("cancel = %d:\n%s", status, pageText(body))
	}
	job := waitJob(t, p, id, e2ePromoteTimeout, nil)
	if job.Status != store.JobCanceled {
		t.Fatalf("promote ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, p, id))
	}
	// The candidate reads both flags ON again (the table lock goes first:
	// setting a flag waits for it) and catches up.
	if _, err := hold.ExecContext(ctx, "UNLOCK TABLES"); err != nil {
		t.Fatal(err)
	}
	execSQL(t, ra.db, "SET GLOBAL super_read_only = ON")
	waitRow(t, ra.db, "a", 10, "mengejar")
	if ro, sro := globalVar(t, ra.db, "read_only"), globalVar(t, ra.db, "super_read_only"); ro != "ON" || sro != "ON" {
		t.Fatalf("candidate reads read_only %s, super_read_only %s; want ON, ON", ro, sro)
	}
	// "Buka kunci promote" (the master page's button) is refused by the
	// master's agent; the panel's own reads show why, and the job log says P156.
	if status, body := ui.post("/jobs/"+id+"/unlock-lock", url.Values{}); status != http.StatusConflict {
		t.Fatalf("Buka kunci promote beside the candidate's own rows = %d:\n%s", status, pageText(body))
	}
	if log := jobLogText(t, p, id); !strings.Contains(log, fmt.Sprintf(
		"Kunci master tidak dibuka: kandidat %s memuat transaksi yang tidak ada di master. ", ra.name)) {
		t.Fatalf("job log lacks P156:\n%s", log)
	}
	for _, v := range []string{"read_only", "super_read_only"} {
		if got := globalVar(t, m.db, v); got != "ON" {
			t.Fatalf("%s on the master after the canceled promote = %s, want ON", v, got)
		}
	}

	// The box is on the job page; "Buka kunci promote" is not.
	page := ui.get("/jobs/" + id)
	text := pageText(page)
	for _, want := range []string{
		fmt.Sprintf("Master %s tetap terkunci: kandidat %s memuat 1 transaksi yang tidak ada di master. ", m.name, ra.name),
		fmt.Sprintf(`%s sudah memuat semua isi master: "Teruskan promote" tidak meninggalkan data; "Buka master" meninggalkan transaksi itu di %s.`, ra.name, ra.name),
		fmt.Sprintf("Buka master %s; tinggalkan transaksi %s", m.name, ra.name),
		"Saya mengerti 1 transaksi itu tidak ada di master.",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("job page lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(page, `action="/jobs/`+id+`/unlock-lock"`) {
		t.Fatalf("job page offers Buka kunci promote beside the box:\n%s", text)
	}

	// Without the tick: refused, nothing changes.
	token := func() string { return ui.confirmToken("job_open_master:"+id, "job", job.ServerID) }
	if status, body := ui.post("/jobs/"+id+"/open-master", url.Values{"confirm_token": {token()}}); status != http.StatusBadRequest {
		t.Fatalf("Buka master without the tick = %d:\n%s", status, pageText(body))
	}
	if got := globalVar(t, m.db, "super_read_only"); got != "ON" {
		t.Fatalf("master super_read_only = %s after a refused Buka master, want ON", got)
	}
	// With the tick and a password token: the master opens.
	// The count travels in the page's hidden field, as the browser posts it.
	cm := regexp.MustCompile(`name="own_count" value="(\d+)"`).FindStringSubmatch(page)
	if cm == nil {
		t.Fatalf("job page has no own_count field:\n%s", text)
	}
	loc := ui.postRedirect("/jobs/"+id+"/open-master", url.Values{"ack_own": {"1"}, "own_count": {cm[1]}, "confirm_token": {token()}})
	if !strings.HasPrefix(loc, "/jobs/"+id) {
		t.Fatalf("open-master redirected to %q", loc)
	}
	wantMasterOpen(t, m.name, m.db)
	execSQL(t, m.db, "INSERT INTO a.t VALUES (11, 'sesudah-buka-master')")
	log := jobLogText(t, p, id)
	if want := fmt.Sprintf("Kunci master %s dibuka atas pilihan admin. 1 transaksi yang hanya ada di %s tidak ikut ke master "+
		"dan tetap tersimpan di sana; replikasi %s ditahan. Langkah berikutnya untuk %s ada di halaman replikanya.",
		m.name, ra.name, ra.name, ra.name); !strings.Contains(log, want) {
		t.Fatalf("job log lacks P152:\n%s", log)
	}
	if pins, err := mysql.LoadPins(ra.agent.dir); err != nil {
		t.Fatal(err)
	} else if _, held, _ := pins.ReadHold(); !held {
		t.Fatalf("%s has no hold record after Buka master", ra.name)
	}

	// The candidate reads Ditahan; its Resync dialog says P155.
	waitStatus(t, p, ra.srv(), healthmon.StatusHeld)
	takeHealthReports(t, p, m.srv(), 1)
	takeHealthReports(t, p, ra.srv(), 1)
	raPath := "/replicas/" + strconv.FormatInt(ra.srv(), 10)
	if text := pageText(ui.get(raPath)); !strings.Contains(text, "Server ini memuat 1 transaksi yang tidak ada di master; Resync menghapusnya.") {
		t.Fatalf("the candidate's page lacks P155:\n%s", text)
	}

	// Resync ulang runs from the panel, to the end.
	resyncThroughUI(t, p, ui, ra.srv(), ra.name)
	waitRow(t, ra.db, "a", 11, "sesudah-buka-master")
	var n int
	if err := ra.db.QueryRow("SELECT COUNT(*) FROM ownwrites.t").Scan(&n); err != nil || n != 0 {
		t.Fatalf("rows of ownwrites.t on %s after the resync: count %d, err %v", ra.name, n, err)
	}
	takeHealthReports(t, p, ra.srv(), 1)
	if v, ok := p.Monitor.View(ra.srv()); !ok || v.Snap == nil || v.Snap.HeldSince != 0 || !v.Status.HeldSince.IsZero() {
		t.Errorf("report of %s after the resync: %+v, want no HeldSince", ra.name, v.Snap)
	}
	pins, _ := mysql.LoadPins(ra.agent.dir)
	if _, held, _ := pins.ReadHold(); held {
		t.Errorf("%s has a hold record after the resync", ra.name)
	}
}

// reachUnsentBox brings e to the state of Task D11's decision box: a planned
// promote of replika-a was canceled at "Replika mengejar" while the candidate
// holds one transaction of its own (a row of ownwrites.t), the master's
// agent keeps its lock and the job page shows the box. It returns the job
// and its id.
func reachUnsentBox(t *testing.T, e *e2ePromoteTopology) (store.Job, string) {
	t.Helper()
	p, ui, m, ra := e.p, e.ui, e.master, e.ra
	execSQL(t, m.db, "CREATE DATABASE ownwrites", "CREATE TABLE ownwrites.t (id INT PRIMARY KEY)")
	waitForWithin(t, e2eWait, "ownwrites.t on the candidate", func() bool {
		var n int
		return ra.db.QueryRow("SELECT COUNT(*) FROM ownwrites.t").Scan(&n) == nil
	})
	e.waitReplicasSeen(t)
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
	execSQL(t, ra.db, "SET GLOBAL super_read_only = OFF", "INSERT INTO ownwrites.t VALUES (1)")
	if status, body := ui.post("/jobs/"+id+"/cancel", url.Values{}); status != http.StatusSeeOther {
		t.Fatalf("cancel = %d:\n%s", status, pageText(body))
	}
	job := waitJob(t, p, id, e2ePromoteTimeout, nil)
	if job.Status != store.JobCanceled {
		t.Fatalf("promote ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, p, id))
	}
	if _, err := hold.ExecContext(ctx, "UNLOCK TABLES"); err != nil {
		t.Fatal(err)
	}
	execSQL(t, ra.db, "SET GLOBAL super_read_only = ON")
	waitRow(t, ra.db, "a", 10, "mengejar")
	// The refusal of "Buka kunci promote" (P156) is what makes the panel
	// show the box.
	if status, body := ui.post("/jobs/"+id+"/unlock-lock", url.Values{}); status != http.StatusConflict {
		t.Fatalf("Buka kunci promote beside the candidate's own rows = %d:\n%s", status, pageText(body))
	}
	return job, id
}

// continuePromote presses "Teruskan promote" the way the browser posts it:
// the count of the page's hidden field, the backup tick and a password
// token. It returns the redirect.
func continuePromote(t *testing.T, e *e2ePromoteTopology, job store.Job, id string) string {
	t.Helper()
	page := e.ui.get("/jobs/" + id)
	if !strings.Contains(page, `action="/jobs/`+id+`/continue-promote"`) {
		t.Fatalf("job page offers no Teruskan promote:\n%s", pageText(page))
	}
	cm := regexp.MustCompile(`action="/jobs/` + id + `/continue-promote"[^>]*>\s*(?:<[^>]*>\s*)*?<input[^>]*name="own_count" value="(\d+)"`).
		FindStringSubmatch(page)
	if cm == nil {
		cm = regexp.MustCompile(`name="own_count" value="(\d+)"`).FindStringSubmatch(page)
	}
	if cm == nil {
		t.Fatalf("job page has no own_count field:\n%s", pageText(page))
	}
	form := url.Values{"own_count": {cm[1]}, "backup_ack": {"1"},
		"confirm_token": {e.ui.confirmToken("job_continue_promote:"+id, "job", job.ServerID)}}
	return e.ui.postRedirect("/jobs/"+id+"/continue-promote", form)
}

// TestE2EContinuePromoteWithCandidateWrites (Task D12): "Teruskan promote"
// in the decision box of a planned promote whose candidate holds a
// transaction of its own. The candidate becomes master with that transaction
// in it and the old master is quarantined; nothing is left behind. The
// second part presses "Buka master" first: the candidate's set changes
// before the master opens, the master's agent refuses (P153) and the
// candidate stays held, and "Teruskan promote" on that held candidate also
// completes the promote.
func TestE2EContinuePromoteWithCandidateWrites(t *testing.T) {
	skipWithoutE2E(t)
	t.Run("box", func(t *testing.T) {
		e := startE2EPromoteTopology(t)
		m, ra := e.master, e.ra
		job, id := reachUnsentBox(t, e)
		text := pageText(e.ui.get("/jobs/" + id))
		for _, want := range []string{
			fmt.Sprintf("Teruskan promote ke %s", ra.name),
			fmt.Sprintf("%s sudah memuat semua isi master", ra.name),
		} {
			if !strings.Contains(text, want) {
				t.Fatalf("job page lacks %q:\n%s", want, text)
			}
		}
		// Without a password token (nothing posted) nothing is sent.
		if status, _ := e.ui.post("/jobs/"+id+"/continue-promote", url.Values{"own_count": {"1"}, "backup_ack": {"1"}}); status == http.StatusSeeOther {
			t.Fatalf("Teruskan promote without a token was accepted")
		}
		if got := globalVar(t, m.db, "super_read_only"); got != "ON" {
			t.Fatalf("master super_read_only = %s after a refused press, want ON", got)
		}
		if loc := continuePromote(t, e, job, id); !strings.HasPrefix(loc, "/jobs/"+id) {
			t.Fatalf("continue-promote redirected to %q", loc)
		}
		done := waitJob(t, e.p, id, e2ePromoteTimeout, nil)
		if done.Status != store.JobSucceeded {
			t.Fatalf("continued promote ended %s: %s\n%s", done.Status, done.Error, jobLogText(t, e.p, id))
		}
		e.wantPromoted(t, ra, m, e.rb, 2)
		e.wantQuarantined(t, m)
		var n int
		if err := ra.db.QueryRow("SELECT COUNT(*) FROM ownwrites.t WHERE id = 1").Scan(&n); err != nil || n != 1 {
			t.Fatalf("the candidate's own row after the promote: count %d, err %v", n, err)
		}
		if log := jobLogText(t, e.p, id); !strings.Contains(log, fmt.Sprintf("Promote diteruskan atas pilihan admin: %s menjadi master beserta 1 transaksinya sendiri", ra.name)) {
			t.Fatalf("job log lacks P260:\n%s", log)
		}
	})

	t.Run("held after P153", func(t *testing.T) {
		e := startE2EPromoteTopology(t)
		m, ra := e.master, e.ra
		// The master's agent lets one more transaction land on the
		// candidate between the hold and the open: the set the master
		// compares is not the one the hold answered (P153).
		var once sync.Once
		var armed atomic.Bool
		m.agent.stop(t)
		m.agent.commands = func(reg *commands.Registry) {
			reg.SetGate(func(_ context.Context, cmd string) error {
				if cmd == "mysql.unlockPromote" && armed.Load() {
					once.Do(func() {
						execSQL(t, ra.db, "SET GLOBAL super_read_only = OFF", "INSERT INTO ownwrites.t VALUES (2)",
							"SET GLOBAL super_read_only = ON")
					})
				}
				return nil
			})
		}
		m.agent.start(t)
		job, id := reachUnsentBox(t, e)
		armed.Store(true)
		page := e.ui.get("/jobs/" + id)
		cm := regexp.MustCompile(`name="own_count" value="(\d+)"`).FindStringSubmatch(page)
		if cm == nil {
			t.Fatalf("job page has no own_count field:\n%s", pageText(page))
		}
		form := url.Values{"ack_own": {"1"}, "own_count": {cm[1]},
			"confirm_token": {e.ui.confirmToken("job_open_master:"+id, "job", job.ServerID)}}
		status, body := e.ui.post("/jobs/"+id+"/open-master", form)
		if status == http.StatusSeeOther || !strings.Contains(pageText(body), "berubah sejak tindakan ini disetujui") {
			t.Fatalf("Buka master with a changed candidate = %d, want P153:\n%s", status, pageText(body))
		}
		if got := globalVar(t, m.db, "super_read_only"); got != "ON" {
			t.Fatalf("master super_read_only = %s after the refused open, want ON", got)
		}
		if pins, err := mysql.LoadPins(ra.agent.dir); err != nil {
			t.Fatal(err)
		} else if _, held, _ := pins.ReadHold(); !held {
			t.Fatalf("%s has no hold record after the refused Buka master", ra.name)
		}
		// The candidate is held and the box stays; Teruskan promote
		// completes the promote with both transactions.
		if loc := continuePromote(t, e, job, id); !strings.HasPrefix(loc, "/jobs/"+id) {
			t.Fatalf("continue-promote redirected to %q", loc)
		}
		done := waitJob(t, e.p, id, e2ePromoteTimeout, nil)
		if done.Status != store.JobSucceeded {
			t.Fatalf("continued promote ended %s: %s\n%s", done.Status, done.Error, jobLogText(t, e.p, id))
		}
		e.wantPromoted(t, ra, m, e.rb, 2)
		e.wantQuarantined(t, m)
		var n int
		if err := ra.db.QueryRow("SELECT COUNT(*) FROM ownwrites.t").Scan(&n); err != nil || n != 2 {
			t.Fatalf("the candidate's own rows after the promote: count %d, err %v", n, err)
		}
		if _, held, _ := mustPins(t, ra.agent.dir).ReadHold(); held {
			t.Fatalf("%s still has a hold record after the promote", ra.name)
		}
	})
}

func mustPins(t *testing.T, dir string) *mysql.Pins {
	t.Helper()
	pins, err := mysql.LoadPins(dir)
	if err != nil {
		t.Fatal(err)
	}
	return pins
}
