package panel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent"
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
	text5b3T13b = `Promote ini belum mengganti master: kandidat %s masih baca-saja. Pekerjaan ini digagalkan. Muat ` +
		`ulang halaman pekerjaan ini: langkah berikutnya, juga untuk membuka master bila masih terkunci, ada di sana.`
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
	inst := testmysql.Start(t, testmysql.Options{BindHostIP: true})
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

	t.Run("claimed", func(t *testing.T) {
		e := startE2EPromoteTopology(t)
		m, ra := e.master, e.ra
		job, id := reachUnsentBox(t, e)
		// The session that holds the lease dies: the lock file reads
		// claimed, so the panel can no longer open the master.
		execSQL(t, m.db, fmt.Sprintf("KILL %d", leaseHolder(t, m, claimedLockOf(t, m).Nonce)))
		waitForWithin(t, e2eWait, "the master reports its lock claimed", func() bool {
			v, ok := e.p.Monitor.View(m.srv())
			return ok && v.Snap != nil && v.Snap.PromoteLockClaimed
		})
		page := e.ui.get("/jobs/" + id)
		text := pageText(page)
		if want := `"Teruskan promote" menuntaskan promote ini tanpa meninggalkan data.`; !strings.Contains(text, want) {
			t.Fatalf("job page lacks %q:\n%s", want, text)
		}
		for _, refused := range []string{"/open-master", "/unlock-lock", `/retry"`} {
			if strings.Contains(page, `action="/jobs/`+id+refused) {
				t.Fatalf("job page offers %s while the lock is claimed:\n%s", refused, text)
			}
		}
		continuePromote(t, e, job, id)
		done := waitJob(t, e.p, id, e2ePromoteTimeout, nil)
		if done.Status != store.JobSucceeded {
			t.Fatalf("continued promote ended %s: %s\n%s", done.Status, done.Error, jobLogText(t, e.p, id))
		}
		e.wantPromoted(t, ra, m, e.rb, 2)
		e.wantQuarantined(t, m)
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

// killMySQLNow kills inst's mysqld with SIGKILL from a goroutine that is not
// the test's (an agent's stage hook), so it reports an error instead of
// failing the test.
func killMySQLNow(inst *testmysql.Instance) error {
	b, err := os.ReadFile(inst.PIDFile)
	if err != nil {
		return err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return fmt.Errorf("pid file %q", b)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		return err
	}
	deadline := time.Now().Add(e2eWait)
	for time.Now().Before(deadline) {
		cmdline, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
		if err != nil || !strings.Contains(string(cmdline), "--defaults-file="+inst.ConfigFile+"\x00") {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("mysqld %d still there", pid)
}

// stageHook is the agents' promote stage hook of a test: at stage, once
// armed, it runs act in the agent's job goroutine (the "crash" the test
// stands for). It is installed before the agents start.
type stageHook struct {
	stage string
	armed atomic.Bool
	fired atomic.Bool
	act   func()
}

func installStageHook(t *testing.T, stage string, act func()) *stageHook {
	t.Helper()
	h := &stageHook{stage: stage, act: act}
	t.Cleanup(mysql.SetPromoteStageHook(func(s string) {
		if s == h.stage && h.armed.Load() && h.fired.CompareAndSwap(false, true) {
			h.act()
		}
	}))
	return h
}

// Operator texts of Task D17 the end-to-end tests look for, copied from the
// code.
const (
	// P143 (D14): the master, the candidate.
	text5b3P143 = "Dua server sekarang bisa ditulis: %s (master, dibuka lagi sesudah promote ini dikirim) dan %s " +
		"(kandidat, dibuka oleh promote ini)."
	// P143a: only the master holds transactions the other lacks; the master.
	text5b3P143a = `Hanya %s yang memuat transaksi yang tidak ada di server satunya: "Batalkan promote" tidak ` +
		"meninggalkan data."
	// P143w: the promote lock standing; the master.
	text5b3P143w = `"Batalkan promote" belum ditawarkan: agent master %s melaporkan kunci promote masih ` +
		"berdiri di server itu, dan penjaganya mengunci lagi master itu dalam beberapa detik. Buka halaman ini lagi."
	// P144: the button of "Batalkan promote"; the candidate.
	text5b3P144Button = "Batalkan promote: kunci lagi %s"
	// P146: the job's log line after "Batalkan promote": the operator, the
	// candidate, the master, the candidate.
	text5b3P146 = "Promote ini dibatalkan atas pilihan %s: kandidat %s dikunci lagi dan ditahan. Master tetap %s. " +
		"Langkah berikutnya untuk %s ada di halaman replikanya."
	// P278: "Ulangi" met a box and sent nothing.
	text5b3P278 = `Promote ini tidak dikirim lagi: panel tidak memilih sendiri. Kotak di halaman pekerjaan ini ` +
		"menjelaskan keadaan dan tindakan yang tersedia. Tidak ada yang dikirim dan tidak ada yang diubah."
	// The job's log line when the panel could not read the candidate after
	// the promote command failed.
	text5b3CandidateUnreadable = "Keadaan kandidat tidak bisa dibaca; kandidat mungkin sudah menerima tulisan, jadi kunci master " +
		"tidak dibuka. Tekan Ulangi untuk melanjutkan promote."
)

// waitEnded waits until the job is no longer queued or running (a partial
// or waiting job counts as ended) and returns it.
func waitEnded(t *testing.T, p *Panel, id string) store.Job {
	t.Helper()
	var job store.Job
	waitForWithin(t, e2ePromoteTimeout, "the job to end", func() bool {
		j, _, err := p.Store.GetJob(id)
		if err != nil {
			t.Fatal(err)
		}
		job = j
		return j.Status != store.JobRunning && j.Status != store.JobQueued
	})
	return job
}

// nodeCLISeamsWithMySQL is nodeCLISeams with n's MySQL also standing for the
// agent's own in the commands that open a connection to it (unlock-master).
func nodeCLISeamsWithMySQL(n *e2eNode) (agent.CLISeams, *cliSeamCalls) {
	seams, calls := nodeCLISeams(n)
	seams.MySQLHost = func(string) (mysql.Host, error) { return n.inst.Host(), nil }
	return seams, calls
}

// runCLI runs the agent's CLI on n as root would and returns what it
// printed; the test fails unless it exits with want.
func runCLI(t *testing.T, n *e2eNode, want int, args ...string) string {
	t.Helper()
	var out, errOut strings.Builder
	seams, _ := nodeCLISeamsWithMySQL(n)
	rc := agent.RunCLIWith(append(args, "--dir", n.agent.dir), strings.NewReader(""), &out, &errOut, seams)
	if rc != want {
		t.Fatalf("dbpanel agent %s on %s exited %d, want %d\nstdout:\n%s\nstderr:\n%s", args[0], n.name, rc, want, out.String(), errOut.String())
	}
	return out.String() + errOut.String()
}

// flagsOf reads read_only and super_read_only of db.
func flagsOf(t *testing.T, db *sql.DB) (readOnly, superReadOnly string) {
	t.Helper()
	return globalVar(t, db, "read_only"), globalVar(t, db, "super_read_only")
}

// writableServers names the servers of e whose MySQL takes writes from an
// application account (read_only OFF).
func (e *e2ePromoteTopology) writableServers(t *testing.T, stopped ...*e2eNode) []string {
	t.Helper()
	var names []string
	for _, n := range []*e2eNode{e.master, e.ra, e.rb} {
		var ro string
		err := n.db.QueryRow(globalVarQuery, "read_only").Scan(&ro)
		switch {
		case err != nil && slices.Contains(stopped, n):
			// The test itself stopped this server's MySQL: it takes no writes.
		case err != nil:
			t.Fatalf("read_only of %s: %v", n.name, err)
		case ro == "OFF":
			names = append(names, n.name)
		}
	}
	return names
}

// wantOneWritable checks that name is the only server taking writes;
// stopped names the servers whose MySQL the test stopped (their read may
// fail).
func (e *e2ePromoteTopology) wantOneWritable(t *testing.T, name string, stopped ...*e2eNode) {
	t.Helper()
	if got := e.writableServers(t, stopped...); len(got) != 1 || got[0] != name {
		t.Fatalf("writable servers = %q, want only %q", got, name)
	}
}

// offeredButtons names which of the job page's actions a page offers.
func offeredButtons(page string) []string {
	var got []string
	for _, b := range []struct{ name, marker string }{
		{"Batalkan promote", `data-cancel-promote`},
		{"Teruskan promote", `data-continue-sent`},
		{"Ulangi dari tahap ini", `/retry"`},
		{"Buka kunci promote", `/unlock-lock"`},
	} {
		if strings.Contains(page, b.marker) {
			got = append(got, b.name)
		}
	}
	return got
}

// startSilentSent starts the topology with the stage hook that kills the
// candidate's mysqld the moment its writes are open, runs a planned promote
// of replika-a and returns when the job ended partial: the promote opened
// the candidate, which then went silent (task D17, "keadaan bermasalah 2").
// With offset set, the master's agent runs on a clock that is that much
// ahead of the real one (it reads it at every use), so a test can pass the
// promote lock's deadline.
func startSilentSent(t *testing.T, offset *atomic.Int64) (*e2ePromoteTopology, store.Job, string) {
	t.Helper()
	var e *e2ePromoteTopology
	h := installStageHook(t, "after-open", func() {
		if err := killMySQLNow(e.ra.inst); err != nil {
			t.Errorf("kill the candidate's mysqld: %v", err)
		}
	})
	e = startE2EPromoteTopology(t)
	m, ra := e.master, e.ra
	if offset != nil {
		m.agent.stop(t)
		m.agent.now = func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
		m.agent.start(t)
	}
	e.waitReplicasSeen(t)
	h.armed.Store(true)
	id, _ := e.startPromote(t, ra, proto.PromotePlanned, nil)
	job := waitEnded(t, e.p, id)
	if !h.fired.Load() || job.Status != store.JobPartial {
		t.Fatalf("promote ended %s: %s (hook fired %v)\n%s", job.Status, job.Error, h.fired.Load(), jobLogText(t, e.p, id))
	}
	if log := jobLogText(t, e.p, id); !strings.Contains(log, text5b3CandidateUnreadable) {
		t.Fatalf("job log lacks the unreadable-candidate line:\n%s", log)
	}
	// The master is locked by the promote, its lock file standing.
	if ro, sro := flagsOf(t, m.db); ro != "ON" || sro != "ON" {
		t.Fatalf("master after the silent promote reads read_only %s, super_read_only %s; want ON, ON", ro, sro)
	}
	if _, locked, err := mustPins(t, m.agent.dir).ReadLock(); err != nil || !locked {
		t.Fatalf("master's promote lock file: locked %v, %v; want standing", locked, err)
	}
	return e, job, id
}

// candidateBack starts the candidate's mysqld again and waits until it
// reads writable (its opening was stored).
func (e *e2ePromoteTopology) candidateBack(t *testing.T) {
	t.Helper()
	restartMySQL(t, e.ra.inst)
	waitForWithin(t, e2eWait, "the candidate reads writable", func() bool {
		var ro string
		return e.ra.db.QueryRow(globalVarQuery, "read_only").Scan(&ro) == nil && ro == "OFF"
	})
}

// postCancelSent presses "Batalkan promote" of job id with a password token,
// as the browser posts it; it answers the status and the page.
func (e *e2ePromoteTopology) postCancelSent(t *testing.T, job store.Job, id string) (int, string) {
	t.Helper()
	return e.ui.post("/jobs/"+id+"/cancel-sent", url.Values{
		"confirm_token": {e.ui.confirmToken("job_cancel_promote:"+id, "job", job.ServerID)}})
}

// TestE2ESilentContinuationStopsAndAsks (Task D17, "keadaan bermasalah 2"):
// a planned promote opens its candidate, whose mysqld then dies before the
// job could go on; the job ends partial with the old master locked. Root
// opens the old master with unlock-master and the application writes to it;
// the candidate's mysqld starts again, writable. "Ulangi" is refused with
// P278 and the page shows the box P143, which offers "Batalkan promote"
// before the lock's deadline could matter: it locks the candidate again and
// holds it (P146), the master stays the master, exactly one server takes
// writes. The other subtests: the old master opened by hand while its lock
// file stands (P143w, before and past the lock's deadline) and "Teruskan
// promote" completing the promote.
func TestE2ESilentContinuationStopsAndAsks(t *testing.T) {
	skipWithoutE2E(t)

	t.Run("cancel", func(t *testing.T) {
		e, job, id := startSilentSent(t, nil)
		m, ra := e.master, e.ra
		page := e.ui.get("/jobs/" + id)
		t.Logf("job page while the candidate is down offers %q", offeredButtons(page))
		if got := offeredButtons(page); slices.Contains(got, "Batalkan promote") || slices.Contains(got, "Teruskan promote") {
			t.Fatalf("the page offers %q before the master is opened", got)
		}

		// Root opens the old master and the application writes to it; the
		// candidate's mysqld starts again.
		out := runCLI(t, m, 0, "unlock-master", "--ya")
		t.Logf("unlock-master: %s", strings.TrimSpace(out))
		execSQL(t, m.db, "INSERT INTO a.t VALUES (20, 'tulis-master')")
		e.candidateBack(t)

		// Ulangi sends nothing and shows the box.
		time.Sleep(sentBoxFresh)
		status, body := e.ui.post("/jobs/"+id+"/retry", url.Values{"backup_ack": {"1"},
			"confirm_token": {e.ui.confirmToken(web.ActJobRetry+":"+id, "job", job.ServerID)}})
		text := pageText(body)
		t.Logf("Ulangi = %d; the page offers %q", status, offeredButtons(body))
		wantP143 := fmt.Sprintf(text5b3P143, m.name, ra.name) + " " + fmt.Sprintf(text5b3P143a, m.name)
		for _, want := range []string{text5b3P278, wantP143, fmt.Sprintf(text5b3P144Button, ra.name)} {
			if status != http.StatusConflict || !strings.Contains(text, want) {
				t.Fatalf("Ulangi with both servers writable = %d, want 409 with %q:\n%s", status, want, text)
			}
		}
		if got := offeredButtons(body); !slices.Contains(got, "Batalkan promote") || !slices.Contains(got, "Teruskan promote") {
			t.Fatalf("the box offers %q, want Batalkan promote and Teruskan promote", got)
		}
		if j, _, err := e.p.Store.GetJob(id); err != nil || j.Status != store.JobPartial {
			t.Fatalf("job after Ulangi = %+v, %v; want partial, nothing sent", j, err)
		}

		// Batalkan promote.
		if got := e.writableServers(t); len(got) != 2 {
			t.Fatalf("before Batalkan promote the writable servers are %q, want the master and the candidate", got)
		}
		if status, body := e.ui.post("/jobs/"+id+"/cancel-sent", url.Values{}); status == http.StatusSeeOther {
			t.Fatalf("Batalkan promote without a password token was accepted:\n%s", pageText(body))
		}
		if status, body := e.postCancelSent(t, job, id); status != http.StatusSeeOther {
			t.Fatalf("Batalkan promote = %d:\n%s", status, pageText(body))
		}
		done, _, err := e.p.Store.GetJob(id)
		if err != nil || done.Status != store.JobFailed {
			t.Fatalf("job after Batalkan promote = %+v, %v; want failed", done, err)
		}
		wantLog := fmt.Sprintf(text5b3P146, "admin", ra.name, m.name, ra.name)
		if log := jobLogText(t, e.p, id); !strings.Contains(log, wantLog) {
			t.Fatalf("job log lacks P146 %q:\n%s", wantLog, log)
		}
		if ro, sro := flagsOf(t, ra.db); ro != "ON" || sro != "ON" {
			t.Fatalf("candidate after Batalkan promote reads read_only %s, super_read_only %s; want ON, ON", ro, sro)
		}
		e.wantOneWritable(t, m.name)
		if _, held, _ := mustPins(t, ra.agent.dir).ReadHold(); !held {
			t.Fatalf("%s has no hold record after Batalkan promote", ra.name)
		}
		waitStatus(t, e.p, ra.srv(), healthmon.StatusHeld)
		execSQL(t, m.db, "INSERT INTO a.t VALUES (21, 'sesudah-batal')")
		e.wantOneWritable(t, m.name)
		// The cancel settled the job's lock record: the master reported no
		// lock, so neither page says the master is still locked by it.
		jp := e.ui.get("/jobs/" + id)
		if recs, err := e.p.Orchestrator.LockRecords(m.srv()); err != nil || len(recs) != 0 {
			t.Fatalf("lock records after the cancel = %+v, %v; want none", recs, err)
		}
		if got := offeredButtons(jp); slices.Contains(got, "Buka kunci promote") || slices.Contains(got, "Batalkan promote") ||
			slices.Contains(got, "Teruskan promote") || strings.Contains(pageText(jp), "mungkin masih terkunci") {
			t.Fatalf("the cancelled job's page offers %q:\n%s", got, pageText(jp))
		}
		rp := pageText(e.ui.get("/replicas/" + strconv.FormatInt(ra.srv(), 10)))
		if strings.Contains(rp, "Master masih terkunci oleh promote itu") || !strings.Contains(rp, `Jalan keluarnya: "Start replika".`) {
			t.Fatalf("the candidate's page after the cancel:\n%s", rp)
		}
		if !strings.Contains(rp, "Ditahan sesudah promote batal") {
			t.Fatalf("the candidate's page does not read Ditahan:\n%s", rp)
		}
	})

	t.Run("continue", func(t *testing.T) {
		e, job, id := startSilentSent(t, nil)
		m, ra := e.master, e.ra
		runCLI(t, m, 0, "unlock-master", "--ya")
		execSQL(t, m.db, "INSERT INTO a.t VALUES (20, 'tulis-master')")
		e.candidateBack(t)
		time.Sleep(sentBoxFresh)
		page := e.ui.get("/jobs/" + id)
		if got := offeredButtons(page); !slices.Contains(got, "Teruskan promote") {
			t.Fatalf("the box offers %q, want Teruskan promote:\n%s", got, boxTextOf(page))
		}
		// Without the tick nothing is sent.
		if status, _ := e.ui.post("/jobs/"+id+"/continue-sent", url.Values{"box": {"P143"},
			"confirm_token": {e.ui.confirmToken("job_continue_promote:"+id, "job", job.ServerID)}}); status != http.StatusBadRequest {
			t.Fatalf("Teruskan promote without the tick = %d, want 400", status)
		}
		if j, _, err := e.p.Store.GetJob(id); err != nil || j.Status != store.JobPartial {
			t.Fatalf("job after the refused press = %+v, %v; want partial", j, err)
		}
		loc := e.ui.postRedirect("/jobs/"+id+"/continue-sent", url.Values{"box": {"P143"}, "ack_sent": {"1"},
			"confirm_token": {e.ui.confirmToken("job_continue_promote:"+id, "job", job.ServerID)}})
		if !strings.HasPrefix(loc, "/jobs/"+id) {
			t.Fatalf("Teruskan promote redirected to %q", loc)
		}
		done := waitJob(t, e.p, id, e2ePromoteTimeout, nil)
		if done.Status != store.JobSucceeded {
			t.Fatalf("the continued promote ended %s: %s\n%s", done.Status, done.Error, jobLogText(t, e.p, id))
		}
		// The candidate is the master and the old master is quarantined.
		// The transaction the application wrote to the old master (row 20)
		// reached replika-b before the old master was locked again: the new
		// master lacks it, so replika-b needs a rebuild, as P145's tick
		// says ("tidak ada di master baru").
		topo, err := e.p.Store.GetTopologyByMaster(ra.srv())
		if err != nil || topo.OldMasterServerID != m.srv() {
			t.Fatalf("topology after the continued promote = %+v, %v; want %s as master", topo, err, ra.name)
		}
		if got := globalVar(t, ra.db, "read_only"); got != "OFF" {
			t.Fatalf("read_only on the new master = %s", got)
		}
		e.wantQuarantined(t, m)
		e.wantOneWritable(t, ra.name)
		waitForWithin(t, e2eWait, "replika-b to read needs_rebuild", func() bool {
			rep, err := e.p.Store.GetReplicaByServer(e.rb.srv())
			return err == nil && rep.State == store.ReplicaNeedsRebuild
		})
	})

	// The old master is opened by hand (SQL) while its promote lock file
	// stands: P143w says its guard locks it again within seconds. Measured
	// with the clock before the lock's deadline, and with the master's
	// agent clock past it (the lock file then stands past its deadline).
	for _, c := range []struct {
		name string
		past bool
	}{{"lock file standing before its deadline", false}, {"lock file standing past its deadline", true}} {
		t.Run(c.name, func(t *testing.T) {
			var offset atomic.Int64
			var e *e2ePromoteTopology
			var id string
			if c.past {
				e, _, id = startSilentSent(t, &offset)
			} else {
				e, _, id = startSilentSent(t, nil)
			}
			m, ra := e.master, e.ra
			if c.past {
				// Two hours on the master agent's clock: past the lock's
				// deadline of 30 minutes. Its guard reads the candidate
				// (down) in its next round and keeps the lock.
				offset.Store(int64(2 * time.Hour))
				time.Sleep(2 * e2eCheckEvery)
			}
			pin := func() string { return readPin(t, m.agent.dir, mysql.RoleFile) }
			lockFile := func() bool { _, locked, err := mustPins(t, m.agent.dir).ReadLock(); return err == nil && locked }
			masterFlags := func() []string {
				return []string{globalVar(t, m.db, "read_only"), globalVar(t, m.db, "super_read_only")}
			}
			t.Logf("before: master pin %s, lock file %v, flags %v", pin(), lockFile(), masterFlags())

			e.candidateBack(t)
			if !c.past {
				time.Sleep(sentBoxFresh)
				page := e.ui.get("/jobs/" + id)
				t.Logf("master locked, candidate writable: page offers %q; text: %s", offeredButtons(page), boxTextOf(page))
				time.Sleep(sentBoxFresh)
			}
			// Opened by hand with the lock file standing; the page is read
			// at once (a fresh read), and the guard's relock is waited for.
			execSQL(t, m.db, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF")
			openedAt := time.Now()
			page := e.ui.get("/jobs/" + id)
			t.Logf("master opened by hand, %s later: page offers %q; text: %s", time.Since(openedAt).Round(time.Millisecond),
				offeredButtons(page), boxTextOf(page))
			if want := fmt.Sprintf(text5b3P143w, m.name); !strings.Contains(pageText(page), want) {
				t.Fatalf("the page does not say P143w %q:\n%s", want, boxTextOf(page))
			}
			if got := offeredButtons(page); slices.Contains(got, "Batalkan promote") {
				t.Fatalf("Batalkan promote is offered while the master's lock file stands: %q", got)
			}
			waitForWithin(t, e2eWait, "the guard to lock the master again", func() bool {
				ro, sro := flagsOf(t, m.db)
				return ro == "ON" && sro == "ON"
			})
			t.Logf("the guard locked the master again %s after it was opened by hand (pin %s, lock file %v)",
				time.Since(openedAt).Round(100*time.Millisecond), pin(), lockFile())

			if c.past {
				// The candidate is writable and holds the master's
				// transactions: the guard past the deadline decides.
				start := time.Now()
				for time.Since(start) < 100*time.Second && pin() != "quarantined" {
					time.Sleep(time.Second)
				}
				t.Logf("%s after the hand opening: master pin %s, lock file %v, flags %v", time.Since(openedAt).Round(time.Second),
					pin(), lockFile(), masterFlags())
				time.Sleep(sentBoxFresh)
				page := e.ui.get("/jobs/" + id)
				t.Logf("page offers %q; text: %s", offeredButtons(page), boxTextOf(page))
				for _, l := range strings.Split(e.logs.String(), "\n") {
					if strings.Contains(l, "agent="+m.name) && (strings.Contains(l, "promote lock") || strings.Contains(l, "quarantin")) {
						t.Logf("agent log: %s", l)
					}
				}
				e.wantOneWritable(t, ra.name)
			}
		})
	}
}

// boxTextOf is the text of the page's decision box (or notice) and nothing
// else of the page: the part between the stage list and the buttons.
func boxTextOf(page string) string {
	text := strings.Join(strings.Fields(pageText(page)), " ")
	if i := strings.Index(text, "Selesai Antre"); i >= 0 {
		text = text[i+len("Selesai Antre"):]
	}
	if i := strings.Index(text, "Rincian"); i >= 0 {
		text = text[:i]
	}
	return strings.TrimSpace(text)
}

// sentBoxFresh is longer than the time a page view reuses its last read of
// the two servers (sentBoxReuse in the orchestrator): a read after it is a
// new one.
const sentBoxFresh = 6 * time.Second

// Operator texts the exit check of the locked candidate without a channel
// looks for, copied from the code.
const (
	// P186 (D15): "Ulangi" of a sent promote whose candidate reads
	// read-only and reports a hold or a promote record; the candidate, the
	// master, the candidate.
	text5b3P186 = "Promote ini tidak dituntaskan: kandidat %s sekarang baca-saja, tetapi agent-nya melaporkan server itu " +
		"ditahan atau menyimpan catatan promote, jadi ia mungkin memuat tulisan sendiri. Pekerjaan ini digagalkan. Master " +
		"yang terdaftar tetap %s. Langkah berikutnya untuk %s ada di halaman replikanya."
	// P134k: the exit of a held server without a replication channel.
	text5b3P134k = "Pengaturan replikasi server ini sudah tidak ada. Selagi master menyala: \"Resync ulang\". Bila master " +
		"memang mati: buka Promote darurat dari halaman master; halaman itu menunjukkan server mana yang bisa " +
		"dipromosikan. Jalan terakhir, bila itu tidak bisa dipakai: hubungi administrator MySQL; server ini " +
		"dijadikan master di servernya dengan sudo dbpanel agent set-role master, lalu sudo dbpanel agent " +
		"unlock-master. Lewat jalan itu panel tidak tahu server ini sudah menjadi master dan tidak " +
		"mengarantina master lama, dan halaman ini tidak punya langkah untuk menyamakan topologinya. Sesudah " +
		"jalan itu jangan jalankan \"Promote darurat\" dari halaman master lama: panel tidak tahu server ini " +
		"sudah menjadi master. Master lama jangan dipakai lagi sebagai master. Bila server master lama itu " +
		"masih menyala, administrator itu menjalankan lebih dulu di server master lama, segera dan juga " +
		"selagi MySQL-nya mati, sudo dbpanel agent set-role quarantined, dan baru sesudahnya di server ini " +
		"perintah set-role master dan unlock-master di atas; bila urutannya dibalik dan MySQL di master lama " +
		"menyala sendiri di antara dua langkah itu, dua server bisa ditulis sekaligus. Bila server master " +
		"lama menyala tetapi perintah itu tidak bisa dijalankan di sana (jaringan terputus, server macet, " +
		"atau agent-nya tidak menjawab): matikan server itu atau putuskan dari jaringan yang dipakai " +
		"aplikasi, lalu ikuti kalimat berikut untuk server yang mati. Bila server master lama itu sendiri " +
		"mati: jangan nyalakan dulu, dan jangan sambungkan ke jaringan yang dipakai aplikasi, sebelum Anda " +
		"siap menjalankan perintah karantina itu saat itu juga, karena MySQL-nya bisa menyala sendiri dan " +
		"bisa ditulis sebelum perintah itu sempat dijalankan. Bila MySQL di master lama sudah menyala, " +
		"hentikan MySQL itu dulu, jalankan perintahnya, dan jauhkan aplikasi dari server itu. Hanya bila " +
		"perintah karantina itu sudah dijalankan sebelum MySQL menyala, dan agent sudah memasang kunci start " +
		"(dalam beberapa detik), MySQL itu baca-saja begitu hidup."
	// The agent's refusal of a load onto a held server that keeps a promote
	// record (P183): its root path.
	text5b3P183Path = "jalankan di server ini: sudo dbpanel agent set-role quarantined, lalu ulangi pemuatan dari panel dan " +
		"setujui di server ini dengan perintah sudo dbpanel agent approve yang ditampilkan panel"
)

// startLockedChannelless builds the state of carried item 4: a planned
// promote opens the candidate, which runs RESET REPLICA ALL and then fails
// (its pin write is blocked, as TestPromoteFailedAfterChannelGoneThenKunciKembali
// blocks it); the candidate is then locked again with both flags ON (by SQL:
// "Kunci kembali" of the panel refuses a writable candidate of a sent
// promote, P167) and holds a promote record, which its agent's guard turns
// into a hold. It returns the topology, the job and the function that
// removes the block (the cause of the failure, mended).
func startLockedChannelless(t *testing.T) (*e2ePromoteTopology, store.Job, func()) {
	t.Helper()
	e := startE2EPromoteTopology(t)
	ra := e.ra
	e.waitReplicasSeen(t)
	block := filepath.Join(ra.agent.dir, mysql.QuarantineIDFile)
	if err := os.MkdirAll(block, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(block, "x"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	id, _ := e.startPromote(t, ra, proto.PromotePlanned, nil)
	job := waitEnded(t, e.p, id)
	if job.Status != store.JobPartial || !strings.Contains(job.Error, "pin master gagal ditulis") {
		t.Fatalf("promote ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, e.p, id))
	}
	if ro, sro := flagsOf(t, ra.db); ro != "OFF" || sro != "OFF" {
		t.Fatalf("candidate after the failed promote reads %s, %s; want OFF, OFF", ro, sro)
	}
	var channels int
	if err := ra.db.QueryRow("SELECT COUNT(*) FROM performance_schema.replication_connection_configuration").Scan(&channels); err != nil || channels != 0 {
		t.Fatalf("channels on the candidate = %d, %v; want none", channels, err)
	}
	execSQL(t, ra.db, "SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
	waitStatus(t, e.p, ra.srv(), healthmon.StatusHeld)
	pins := mustPins(t, ra.agent.dir)
	if _, held, _ := pins.ReadHold(); !held {
		t.Fatalf("%s has no hold record", ra.name)
	}
	if _, rec, _ := pins.ReadPromoting(); !rec {
		t.Fatalf("%s has no promote record", ra.name)
	}
	return e, job, func() { os.RemoveAll(block) }
}

// pressUlangi posts "Ulangi dari tahap ini" of job id the way the page does
// and answers the status and the page.
func (e *e2ePromoteTopology) pressUlangi(t *testing.T, job store.Job) (int, string) {
	t.Helper()
	return e.ui.post("/jobs/"+job.ID+"/retry", url.Values{"backup_ack": {"1"},
		"confirm_token": {e.ui.confirmToken(web.ActJobRetry+":"+job.ID, "job", job.ServerID)}})
}

// followJob waits for job id, approving every wait the way the page asks
// (the drop list of a resync, its backup tick when the page asks one), and
// returns it with its log.
func (e *e2ePromoteTopology) followJob(t *testing.T, id string) (store.Job, string) {
	t.Helper()
	job := waitJob(t, e.p, id, e2eCreateTimeout, func(j store.Job) bool {
		asks, _ := backupTick(e.ui.get("/jobs/" + j.ID))
		e.ui.approveJobAck(j, false, asks)
		return true
	})
	return job, jobLogText(t, e.p, id)
}

// startResync presses "Resync ulang" of the replica n with the list its
// dialog shows and answers the job's id.
func (e *e2ePromoteTopology) startResync(t *testing.T, n *e2eNode) string {
	t.Helper()
	path := "/replicas/" + strconv.FormatInt(n.srv(), 10)
	var wipe []string
	for _, m := range wipeListRe.FindAllStringSubmatch(e.ui.get(path+"?buka=resync"), -1) {
		wipe = append(wipe, m[1])
	}
	return e.ui.postJob(path+"/resync", url.Values{"confirm_name": {n.name}, "wipe_list[]": wipe,
		"confirm_token": {e.ui.confirmToken(web.ActResync, "replica", n.srv())}})
}

// replicaTextOf is the part of a replica page between its title and its
// summary: the status, the hold and its way out.
func replicaTextOf(page string) string {
	text := strings.Join(strings.Fields(pageText(page)), " ")
	if i := strings.Index(text, "Halaman server"); i >= 0 {
		text = text[i+len("Halaman server"):]
	}
	if i := strings.Index(text, "Ringkasan"); i >= 0 {
		text = text[:i]
	}
	return strings.TrimSpace(text)
}

// TestE2ELockedCandidateWithoutChannelHasAnExit (task D17, carried item 4):
// a planned promote opened its candidate, which ran RESET REPLICA ALL and
// then failed; the candidate is locked again (both flags ON), has no
// replication channel and keeps a promote record, held by its agent. The
// test follows the panel only, pressing what its pages offer and the root
// commands its texts name, in two cells: (a) the old master up and locked
// by the promote, (b) the old master's mysqld stopped. Each must end with
// exactly one server taking writes and no promote record left, or with the
// candidate rebuilt; the steps and the texts seen are logged.
func TestE2ELockedCandidateWithoutChannelHasAnExit(t *testing.T) {
	skipWithoutE2E(t)

	t.Run("old master up", func(t *testing.T) {
		e, job, unblock := startLockedChannelless(t)
		m, ra := e.master, e.ra
		raPath := "/replicas/" + strconv.FormatInt(ra.srv(), 10)
		jp := e.ui.get("/jobs/" + job.ID)
		t.Logf("step 1: the job page (partial) offers %q", offeredButtons(jp))
		t.Logf("step 1: the candidate's page: %s", replicaTextOf(e.ui.get(raPath)))
		if got := offeredButtons(jp); !slices.Equal(got, []string{"Ulangi dari tahap ini"}) {
			t.Fatalf("the job page offers %q, want only Ulangi", got)
		}

		// Ulangi: the agent reports a hold and a promote record (P186); the
		// job fails as not sent and the master's lock is lifted.
		status, body := e.pressUlangi(t, job)
		text := pageText(body)
		if want := fmt.Sprintf(text5b3P186, ra.name, m.name, ra.name); status != http.StatusConflict || !strings.Contains(text, want) {
			t.Fatalf("Ulangi = %d, want 409 with P186 %q:\n%s", status, want, text)
		}
		t.Logf("step 2: pressed Ulangi, saw P186; job page now offers %q", offeredButtons(e.ui.get("/jobs/"+job.ID)))
		// The candidate had claimed the master, so the master released its lease
		// and the panel cannot lift the lock any more (P403): root opens it.
		runCLI(t, m, 0, "unlock-master", "--ya")
		wantMasterOpen(t, m.name, m.db)
		// The panel still holds the job's lock record: its page says to press
		// "Buka kunci promote" (the agent answers that the master is not locked
		// and the record is stored opened); the report of M then shows it open.
		t.Logf("step 2b: after root's unlock-master the job page offers %q", offeredButtons(e.ui.get("/jobs/"+job.ID)))
		e.ui.postRedirect("/jobs/"+job.ID+"/unlock-lock", nil)
		waitStatus(t, e.p, m.srv(), healthmon.StatusHealthy)
		if ro, sro := flagsOf(t, ra.db); ro != "ON" || sro != "ON" {
			t.Fatalf("candidate reads %s, %s; want ON, ON", ro, sro)
		}
		e.wantOneWritable(t, m.name)
		rp := replicaTextOf(e.ui.get(raPath))
		t.Logf("step 2: the candidate's page: %s", rp)
		if !strings.Contains(rp, "Ditahan sesudah promote batal") || !strings.Contains(rp, text5b3P134k) {
			t.Fatalf("the candidate's page does not read Ditahan with P134k:\n%s", rp)
		}

		// The page's way out: Resync ulang. Its drop list is approved; the
		// agent refuses the load and names root's path (P183).
		id := e.startResync(t, ra)
		rj, log := e.followJob(t, id)
		t.Logf("step 3: pressed Resync ulang and Setujui: the job ended %s: %s", rj.Status, rj.Error)
		if rj.Status != store.JobFailed || !strings.Contains(rj.Error, text5b3P183Path) {
			t.Fatalf("Resync ulang ended %s: %s\n%s", rj.Status, rj.Error, log)
		}
		if n := countRows(t, ra.db, "SELECT COUNT(*) FROM a.t"); n != 1 {
			t.Fatalf("the candidate's data after the refused resync: %d rows, want 1", n)
		}

		// Root's path, word for word from the refusal: set-role quarantined,
		// the load again, approve, Ulangi.
		unblock()
		t.Logf("step 4: root runs set-role quarantined on %s: %s", ra.name, strings.TrimSpace(runCLI(t, ra, 0, "set-role", "quarantined", "--ya")))
		id = e.startResync(t, ra)
		rj, log = e.followJob(t, id)
		for i := 0; rj.Status == store.JobFailed && approveCodeOf(rj.Error+log) != "" && i < 3; i++ {
			t.Logf("step 5: Resync ulang ended failed: %s", rj.Error)
			approveOn(t, ra, approveCodeOf(rj.Error+log))
			asks, _ := backupTick(e.ui.get("/jobs/" + rj.ID))
			if status, body := e.ui.post("/jobs/"+rj.ID+"/retry", e.ui.retryForm(rj.ID, ra.srv(), asks)); status != http.StatusSeeOther {
				t.Fatalf("Ulangi of the resync = %d:\n%s", status, pageText(body))
			}
			rj, log = e.followJob(t, rj.ID)
		}
		if rj.Status != store.JobSucceeded {
			t.Fatalf("the resync after root's approval ended %s: %s\n%s", rj.Status, rj.Error, log)
		}
		t.Logf("step 6: root approved with the code the job showed, pressed Ulangi: the resync succeeded")

		// The candidate is rebuilt: a replica of the master, no records.
		pins := mustPins(t, ra.agent.dir)
		_, held, _ := pins.ReadHold()
		_, rec, _ := pins.ReadPromoting()
		if pins.Role() != "replica" || held || rec {
			t.Fatalf("candidate after the rebuild: pin %q, hold %v, promote record %v", pins.Role(), held, rec)
		}
		execSQL(t, m.db, "INSERT INTO a.t VALUES (40, 'sesudah-bangun-ulang')")
		waitRow(t, ra.db, "a", 40, "sesudah-bangun-ulang")
		e.wantOneWritable(t, m.name)
		waitStatus(t, e.p, ra.srv(), healthmon.StatusSynced)
	})

	t.Run("old master stopped", func(t *testing.T) {
		e, job, unblock := startLockedChannelless(t)
		m, ra, rb := e.master, e.ra, e.rb
		raPath := "/replicas/" + strconv.FormatInt(ra.srv(), 10)
		killMySQL(t, m.inst)
		waitForWithin(t, e2eWait, "the master reads MySQL down", func() bool {
			v, ok := e.p.Monitor.View(m.srv())
			return ok && v.Snap != nil && !v.Snap.MySQLOK
		})

		// Ulangi: P186 again; the master's lock cannot be lifted while its
		// MySQL is down, so its page offers "Buka kunci promote".
		status, body := e.pressUlangi(t, job)
		text := pageText(body)
		if want := fmt.Sprintf(text5b3P186, ra.name, m.name, ra.name); status != http.StatusConflict || !strings.Contains(text, want) {
			t.Fatalf("Ulangi = %d, want 409 with P186 %q:\n%s", status, want, text)
		}
		jp := e.ui.get("/jobs/" + job.ID)
		t.Logf("step 1: pressed Ulangi, saw P186; the job page offers %q: %s", offeredButtons(jp), boxTextOf(jp))
		if got := offeredButtons(jp); !slices.Equal(got, []string{"Buka kunci promote"}) {
			t.Fatalf("the failed job's page offers %q, want only Buka kunci promote", got)
		}

		// Buka kunci promote: the master's agent cannot log in to its MySQL.
		status, body = e.ui.post("/jobs/"+job.ID+"/unlock-lock", nil)
		t.Logf("step 2: pressed Buka kunci promote = %d: %s", status, boxTextOf(body))
		if status != http.StatusConflict {
			t.Fatalf("Buka kunci promote with the master's MySQL down = %d:\n%s", status, pageText(body))
		}

		// The master's page: Promote. The candidate cannot be chosen (the
		// other replica is registered); the other replica can, but the
		// promote lock of the failed job stands until its time.
		promotePath := fmt.Sprintf("/masters/%d/promote", m.srv())
		screen := boxTextOf(e.ui.get(promotePath))
		t.Logf("step 3: the promote screen: %s", trunc(screen, 1800))
		status, body = e.ui.post(promotePath, url.Values{"candidate": {strconv.FormatInt(rb.srv(), 10)}, "mode": {proto.PromoteEmergency},
			"old_master_dead": {"1"}, "confirm_name": {m.name},
			"confirm_token": {e.ui.confirmToken(web.ActPromote, "master", m.srv())}})
		t.Logf("step 3: pressed Promote on %s = %d: %s", rb.name, status, trunc(emergencyRefusal(body), 900))
		if status == http.StatusSeeOther {
			t.Fatalf("an emergency promote was started while the lock record stands")
		}
		// The master's MySQL is down: the refusal names the time and not
		// "Buka kunci promote", which cannot work (task D17 fix round 1, M2).
		if refusal := emergencyRefusal(body); status != http.StatusBadRequest || !strings.Contains(refusal, "baru bisa dijalankan mulai") ||
			strings.Contains(refusal, "Buka kunci promote") {
			t.Fatalf("emergency promote refusal = %d: %s", status, refusal)
		}

		// The candidate's page: root's commands, word for word.
		rp := replicaTextOf(e.ui.get(raPath))
		t.Logf("step 4: the candidate's page: %s", rp)
		if !strings.Contains(rp, text5b3P134k) {
			t.Fatalf("the candidate's page lacks P134k:\n%s", rp)
		}
		unblock()
		t.Logf("step 4: root runs set-role master on %s: %s", ra.name, strings.TrimSpace(runCLI(t, ra, 0, "set-role", "master", "--ya")))
		t.Logf("step 4: root runs unlock-master on %s: %s", ra.name, strings.TrimSpace(runCLI(t, ra, 0, "unlock-master", "--ya")))

		pins := mustPins(t, ra.agent.dir)
		_, held, _ := pins.ReadHold()
		_, rec, _ := pins.ReadPromoting()
		if pins.Role() != "master" || held || rec {
			t.Fatalf("candidate after root's commands: pin %q, hold %v, promote record %v", pins.Role(), held, rec)
		}
		if got := e.writableServers(t, m); !slices.Equal(got, []string{ra.name}) {
			t.Fatalf("writable servers = %q, want only %q", got, ra.name)
		}
		t.Logf("step 5: %s takes writes, no hold, no promote record; the master's MySQL stays down", ra.name)
		time.Sleep(sentBoxFresh)
		takeHealthReports(t, e.p, ra.srv(), 1)
		t.Logf("step 5: the candidate's page now: %s", replicaTextOf(e.ui.get(raPath)))
		t.Logf("step 5: the master's page now: %s", trunc(boxTextOf(e.ui.get(fmt.Sprintf("/masters/%d", m.srv()))), 1200))
	})
}

// emergencyRefusal is the refusal the promote screen shows after a refused
// post: the flash line above the page.
func emergencyRefusal(page string) string {
	text := strings.Join(strings.Fields(pageText(page)), " ")
	if i := strings.Index(text, "Keluar (admin)"); i >= 0 {
		text = text[i+len("Keluar (admin)"):]
	}
	if i := strings.Index(text, "Berkas kata sandi awal"); i >= 0 {
		text = text[:i]
	}
	return strings.TrimSpace(text)
}

// countRows is the one number the query answers.
func countRows(t *testing.T, db *sql.DB, query string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func trunc(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// resyncAfterApproval follows a resync job that waits for root's approval
// on the quarantined candidate: it runs the approve command the job shows,
// presses Ulangi and answers the job when it ended.
func (e *e2ePromoteTopology) resyncAfterApproval(t *testing.T, n *e2eNode, id string) (store.Job, string) {
	t.Helper()
	job, log := e.followJob(t, id)
	for i := 0; job.Status == store.JobFailed && approveCodeOf(job.Error+log) != "" && i < 3; i++ {
		t.Logf("the resync waits for root: %s", job.Error)
		approveOn(t, n, approveCodeOf(job.Error+log))
		asks, _ := backupTick(e.ui.get("/jobs/" + job.ID))
		if status, body := e.ui.post("/jobs/"+job.ID+"/retry", e.ui.retryForm(job.ID, n.srv(), asks)); status != http.StatusSeeOther {
			t.Fatalf("Ulangi of the resync = %d:\n%s", status, pageText(body))
		}
		job, log = e.followJob(t, job.ID)
	}
	return job, log
}

// TestE2ECancelThenDiscardUnderRootApproval (task D17, "Batalkan promote"
// then the way out): the cancelled candidate holds its own write. "Resync
// ulang" is refused by its agent (P183); root's set-role quarantined turns
// the row into P188 and set-role replica back into "Ditahan"; while held
// the agent refuses "Lepas replika" with the stop option too. Quarantined
// again, the load waits for approval on the server, finishes, and the
// candidate is an ordinary replica without its own write, which a new
// planned promote accepts.
func TestE2ECancelThenDiscardUnderRootApproval(t *testing.T) {
	skipWithoutE2E(t)
	e, job, id := startSilentSent(t, nil)
	m, ra := e.master, e.ra
	raPath := "/replicas/" + strconv.FormatInt(ra.srv(), 10)
	runCLI(t, m, 0, "unlock-master", "--ya")
	execSQL(t, m.db, "INSERT INTO a.t VALUES (20, 'tulis-master')")
	e.candidateBack(t)
	execSQL(t, ra.db, "INSERT INTO a.t VALUES (50, 'tulis-kandidat')")
	time.Sleep(sentBoxFresh)
	if status, body := e.postCancelSent(t, job, id); status != http.StatusSeeOther {
		t.Fatalf("Batalkan promote = %d:\n%s", status, pageText(body))
	}
	waitStatus(t, e.p, ra.srv(), healthmon.StatusHeld)
	t.Logf("step 1: Batalkan promote done; the candidate's page: %s", replicaTextOf(e.ui.get(raPath)))

	// Resync ulang: the agent refuses the load (P183).
	rj, log := e.followJob(t, e.startResync(t, ra))
	t.Logf("step 2: Resync ulang ended %s: %s", rj.Status, trunc(rj.Error, 700))
	if rj.Status != store.JobFailed || !strings.Contains(rj.Error, text5b3P183Path) {
		t.Fatalf("Resync ulang of the held candidate ended %s: %s\n%s", rj.Status, rj.Error, log)
	}
	if n := countRows(t, ra.db, "SELECT COUNT(*) FROM a.t WHERE id = 50"); n != 1 {
		t.Fatalf("the candidate's own row after the refused load: %d, want 1", n)
	}
	// The refusal came before any drop: the log never says "dibuang" (M4).
	if strings.Contains(log, "Database replika lama yang dibuang") || !strings.Contains(log, "yang akan dibuang") {
		t.Fatalf("log of the refused Resync ulang:\n%s", log)
	}

	// set-role quarantined: the row reads P188 and no longer Ditahan.
	t.Logf("step 3: root: %s", strings.TrimSpace(runCLI(t, ra, 0, "set-role", "quarantined", "--ya")))
	waitForWithin(t, e2eWait, "the candidate's page reads P188", func() bool {
		return strings.Contains(replicaTextOf(e.ui.get(raPath)), "server ini sekarang dipin karantina di servernya")
	})
	rp := replicaTextOf(e.ui.get(raPath))
	t.Logf("step 3: the candidate's page: %s", rp)
	if strings.Contains(rp, "Status Ditahan") {
		t.Fatalf("the quarantined candidate's status still reads Ditahan:\n%s", rp)
	}

	// Cancel the quarantine: both records stay and the row reads Ditahan.
	t.Logf("step 4: root: %s", strings.TrimSpace(runCLI(t, ra, 0, "set-role", "replica", "--ya")))
	// The row follows with the agent's next report; the refused Resync
	// marked it failed, and it reads Ditahan again all the same (P188).
	waitForWithin(t, 3*e2eWait, "the candidate reads Ditahan again", func() bool {
		return strings.Contains(replicaTextOf(e.ui.get(raPath)), "Status Ditahan sesudah promote batal")
	})
	t.Logf("step 4: after set-role replica the candidate's page reads: %s", replicaTextOf(e.ui.get(raPath)))
	pins := mustPins(t, ra.agent.dir)
	_, held, _ := pins.ReadHold()
	_, rec, _ := pins.ReadPromoting()
	if !held || !rec {
		t.Fatalf("after set-role replica: hold %v, promote record %v; want both", held, rec)
	}
	rj, log = e.followJob(t, e.startResync(t, ra))
	t.Logf("step 4: Resync ulang again ended %s: %s", rj.Status, trunc(rj.Error, 400))
	if rj.Status != store.JobFailed || !strings.Contains(rj.Error, text5b3P183Path) {
		t.Fatalf("Resync ulang after set-role replica ended %s: %s\n%s", rj.Status, rj.Error, log)
	}

	// Lepas replika with the stop option: the agent refuses mysql.resetReplica.
	status, body := e.ui.post(raPath+"/detach", url.Values{"confirm_name": {ra.name}, "mode": {"stop"},
		"confirm_token": {e.ui.confirmToken(web.ActDetach, "replica", ra.srv())}})
	text := pageText(body)
	t.Logf("step 5: Lepas replika (stop) = %d: %s", status, trunc(emergencyRefusal(body), 700))
	if status == http.StatusSeeOther || !strings.Contains(text, "mysql.resetReplica") || !strings.Contains(text, "ditolak") {
		t.Fatalf("Lepas replika of the held candidate = %d, want a refusal naming mysql.resetReplica:\n%s", status, text)
	}
	if _, err := e.p.Store.GetReplicaByServer(ra.srv()); err != nil {
		t.Fatalf("the candidate's replica row after the refused detach: %v; want it kept", err)
	}

	// Quarantined again: the load waits for approval, then copies.
	t.Logf("step 6: root: %s", strings.TrimSpace(runCLI(t, ra, 0, "set-role", "quarantined", "--ya")))
	rj, log = e.resyncAfterApproval(t, ra, e.startResync(t, ra))
	if rj.Status != store.JobSucceeded {
		t.Fatalf("the resync after root's approval ended %s: %s\n%s", rj.Status, rj.Error, log)
	}
	pins = mustPins(t, ra.agent.dir)
	_, held, _ = pins.ReadHold()
	_, rec, _ = pins.ReadPromoting()
	if pins.Role() != "replica" || held || rec {
		t.Fatalf("candidate after the load: pin %q, hold %v, promote record %v", pins.Role(), held, rec)
	}
	if n := countRows(t, ra.db, "SELECT COUNT(*) FROM a.t WHERE id = 50"); n != 0 {
		t.Fatalf("the candidate's own row survived the load")
	}
	e.wantOneWritable(t, m.name)
	waitStatus(t, e.p, ra.srv(), healthmon.StatusSynced)
	t.Logf("step 6: the load succeeded; the candidate is a replica again, its own row gone")

	// A new planned promote to this candidate is accepted and completes.
	// The quarantine's start lock is lifted by the agent within a minute of
	// the load; the screen offers the candidate from then on.
	offered := fmt.Sprintf(`name="candidate" value="%d"`, ra.srv())
	waitForWithin(t, 3*e2eWait, "the promote screen offers the rebuilt candidate", func() bool {
		return strings.Contains(e.ui.get(fmt.Sprintf("/masters/%d/promote", m.srv())), offered)
	})
	pid, _ := e.startPromote(t, ra, proto.PromotePlanned, nil)
	if pj := waitJob(t, e.p, pid, e2eCreateTimeout, nil); pj.Status != store.JobSucceeded {
		t.Fatalf("the new planned promote ended %s: %s\n%s", pj.Status, pj.Error, jobLogText(t, e.p, pid))
	}
	t.Logf("step 7: a new planned promote to %s succeeded", ra.name)
}

// Operator texts of the quarantine form of P186 and of the notice P181,
// copied from the code.
const (
	// P181: the old master (five times, its agent last: m, ra, m, m, m).
	text5b3P181 = `Master lama %s hidup lagi dan bisa ditulis. "Ulangi dari tahap ini" menuntaskan promote ke %s, ` +
		"lalu mengkarantina %s: tulisan yang masuk ke %s sejak ia hidup lagi tidak ada di master baru, dan " +
		`sesudahnya hanya bisa diambil lewat kotak "Master lama". Bila agent %s menolak karantina itu, pekerjaan ini ` +
		`berhenti "selesai sebagian" dan kedua server tetap bisa ditulis sampai karantina itu berhasil; panel ` +
		`mengirimnya lagi saat agent itu tersambung ulang, atau tekan "Ulangi dari tahap ini".`
	// P186, quarantine form: the candidate, the master, the candidate.
	text5b3P186Quarantined = `Promote ini tidak dituntaskan: kandidat %s sekarang baca-saja dan dipin karantina di servernya, ` +
		`jadi ia mungkin memuat tulisan sendiri. Pekerjaan ini digagalkan. Master yang terdaftar tetap %s. Untuk membuang ` +
		`isi %s dan menyalinnya ulang dari master: "Resync ulang" di halaman replikanya, disetujui di server itu dengan ` +
		`perintah sudo dbpanel agent approve yang ditampilkan panel. Bila agent server itu menolak karena server itu dipin ` +
		`karantina tanpa sumber, jalankan di server itu perintah sudo dbpanel agent set-source yang disebut penolakan itu, ` +
		`dengan alamat master sekarang, lalu ulangi. Untuk membatalkan karantina itu: sudo dbpanel agent ` +
		`set-role replica di server itu, lalu lihat halaman replikanya.`
)

// startOpenedQuarantined (task D17): an emergency promote
// opens its candidate, whose agent stops before the panel hears it. The old
// master's mysqld starts again, writable, and the candidate's agent comes
// back. The job page says P181. Root quarantines the opened candidate
// (set-role quarantined): "Ulangi" sends nothing, answers P186 in its
// quarantine form and fails the job as not sent; "Resync ulang" with root's
// approval rebuilds the candidate from the master. It returns after the
// failed job, with exactly one server taking writes.
func startOpenedQuarantined(t *testing.T) (*e2ePromoteTopology, store.Job) {
	t.Helper()
	var e *e2ePromoteTopology
	h := installStageHook(t, "after-open", func() { e.ra.agent.stopFn() })
	e = startE2EPromoteTopology(t)
	m, ra := e.master, e.ra
	e.waitReplicasSeen(t)

	killMySQL(t, m.inst)
	waitForWithin(t, e2eWait, "the master reads MySQL down", func() bool {
		v, ok := e.p.Monitor.View(m.srv())
		return ok && v.Snap != nil && !v.Snap.MySQLOK
	})
	h.armed.Store(true)
	id, _ := e.startPromote(t, ra, proto.PromoteEmergency, url.Values{"confirm_name": {m.name}})
	job := waitEnded(t, e.p, id)
	if !h.fired.Load() {
		t.Fatalf("the stage hook did not fire:\n%s", jobLogText(t, e.p, id))
	}
	t.Logf("step 1: the emergency promote ended %s: %s", job.Status, job.Error)

	// The old master lives again, writable; the candidate's agent returns.
	restartMySQL(t, m.inst)
	waitForForWithinWritable := func(n *e2eNode) {
		waitForWithin(t, e2eWait, n.name+" reads writable", func() bool {
			var ro string
			return n.db.QueryRow(globalVarQuery, "read_only").Scan(&ro) == nil && ro == "OFF"
		})
	}
	waitForForWithinWritable(m)
	ra.agent.start(t)
	waitForForWithinWritable(ra)
	if got := e.writableServers(t); !slices.Contains(got, m.name) || !slices.Contains(got, ra.name) {
		t.Fatalf("writable servers = %q, want the old master and the candidate", got)
	}
	time.Sleep(sentBoxFresh)
	jp := e.ui.get("/jobs/" + id)
	wantP181 := fmt.Sprintf(text5b3P181, m.name, ra.name, m.name, m.name, m.name)
	t.Logf("step 2: the job page offers %q; notice: %s", offeredButtons(jp), trunc(boxTextOf(jp), 900))
	if !strings.Contains(strings.Join(strings.Fields(pageText(jp)), " "), wantP181) {
		t.Fatalf("the job page lacks P181 %q:\n%s", wantP181, pageText(jp))
	}

	// Root quarantines the opened candidate.
	t.Logf("step 3: root: %s", strings.TrimSpace(runCLI(t, ra, 0, "set-role", "quarantined", "--ya")))
	waitForWithin(t, e2eWait, "the candidate reads read-only", func() bool {
		var ro string
		return ra.db.QueryRow(globalVarQuery, "read_only").Scan(&ro) == nil && ro == "ON"
	})
	e.wantOneWritable(t, m.name)
	waitForWithin(t, 3*e2eWait, "the monitor sees the candidate quarantined", func() bool {
		v, ok := e.p.Monitor.View(ra.srv())
		return ok && v.Snap != nil && v.Snap.RolePin == "quarantined"
	})
	time.Sleep(sentBoxFresh)

	// Ulangi sends nothing: P186, quarantine form; the job fails.
	status, body := e.pressUlangi(t, job)
	text := pageText(body)
	want := fmt.Sprintf(text5b3P186Quarantined, ra.name, m.name, ra.name)
	t.Logf("step 4: Ulangi = %d: %s", status, trunc(strings.Join(strings.Fields(text), " "), 700))
	if status != http.StatusConflict || !strings.Contains(strings.Join(strings.Fields(text), " "), want) {
		t.Fatalf("Ulangi over the quarantined candidate = %d, want 409 with %q:\n%s", status, want, text)
	}
	done, _, err := e.p.Store.GetJob(id)
	if err != nil || done.Status != store.JobFailed {
		t.Fatalf("job after Ulangi = %+v, %v; want failed", done, err)
	}
	t.Logf("step 4: the failed job: error %q; log:\n%s", done.Error, jobLogText(t, e.p, id))
	e.wantOneWritable(t, m.name)
	return e, job
}

// TestE2ERootQuarantinesOpenedCandidate walks P186's quarantine exit word
// for word (task D17 fix round 1, I1): the opened emergency candidate has no
// source pin, so "Resync ulang" is refused with the agent's sentence naming
// set-source (shown as the agent's words); root runs set-source with the
// master's address, "Resync ulang" again waits for approval, root approves,
// "Ulangi", and the candidate is rebuilt, with exactly one writable server.
func TestE2ERootQuarantinesOpenedCandidate(t *testing.T) {
	skipWithoutE2E(t)
	e, _ := startOpenedQuarantined(t)
	m, ra := e.master, e.ra
	raPath := "/replicas/" + strconv.FormatInt(ra.srv(), 10)

	rj, log := e.followJob(t, e.startResync(t, ra))
	t.Logf("step 5: Resync ulang ended %s: %s", rj.Status, rj.Error)
	if rj.Status != store.JobFailed || !strings.Contains(rj.Error, "sudo dbpanel agent set-source") ||
		!strings.Contains(rj.Error, "Pesan dari agent "+ra.name+" (bukan dari panel): ") ||
		strings.Contains(rj.Error, "Bangun ulang sebagai replika") {
		t.Fatalf("Resync ulang of the unsourced quarantined candidate ended %s: %s\n%s", rj.Status, rj.Error, log)
	}
	e.wantOneWritable(t, m.name)
	t.Logf("step 5: the candidate's page: %s", replicaTextOf(e.ui.get(raPath)))

	t.Logf("step 6: root: %s", strings.TrimSpace(runCLI(t, ra, 0, "set-source", m.addr())))
	rj, log = e.resyncAfterApproval(t, ra, e.startResync(t, ra))
	t.Logf("step 7: Resync ulang after set-source and approve ended %s: %s", rj.Status, rj.Error)
	if rj.Status != store.JobSucceeded {
		t.Fatalf("Resync ulang after set-source ended %s: %s\n%s", rj.Status, rj.Error, log)
	}
	e.wantOneWritable(t, m.name)
	execSQL(t, m.db, "INSERT INTO a.t VALUES (60, 'sesudah-karantina')")
	waitRow(t, ra.db, "a", 60, "sesudah-karantina")
	pins := mustPins(t, ra.agent.dir)
	_, held, _ := pins.ReadHold()
	_, rec, _ := pins.ReadPromoting()
	if pins.Role() != "replica" || held || rec {
		t.Fatalf("candidate after the load: pin %q, hold %v, promote record %v", pins.Role(), held, rec)
	}
	waitStatus(t, e.p, ra.srv(), healthmon.StatusSynced)
	t.Logf("step 8: the candidate is rebuilt; its page: %s", trunc(replicaTextOf(e.ui.get(raPath)), 500))
}

// TestE2ERootQuarantinesOpenedCandidateCancelsQuarantine keeps the other
// exit P186 names: root cancels the quarantine (set-role replica), after
// which "Resync ulang" loads the server as an ordinary replica.
func TestE2ERootQuarantinesOpenedCandidateCancelsQuarantine(t *testing.T) {
	skipWithoutE2E(t)
	e, _ := startOpenedQuarantined(t)
	m, ra := e.master, e.ra
	raPath := "/replicas/" + strconv.FormatInt(ra.srv(), 10)
	t.Logf("step 5: root: %s", strings.TrimSpace(runCLI(t, ra, 0, "set-role", "replica", "--ya")))
	rj, log := e.followJob(t, e.startResync(t, ra))
	t.Logf("step 5: Resync ulang after set-role replica ended %s: %s", rj.Status, rj.Error)
	if rj.Status != store.JobSucceeded {
		t.Fatalf("Resync ulang after set-role replica ended %s: %s\n%s", rj.Status, rj.Error, log)
	}
	e.wantOneWritable(t, m.name)
	execSQL(t, m.db, "INSERT INTO a.t VALUES (61, 'sesudah-batal-karantina')")
	waitRow(t, ra.db, "a", 61, "sesudah-batal-karantina")
	pins := mustPins(t, ra.agent.dir)
	_, held, _ := pins.ReadHold()
	_, rec, _ := pins.ReadPromoting()
	if pins.Role() != "replica" || held || rec {
		t.Fatalf("candidate after the load: pin %q, hold %v, promote record %v", pins.Role(), held, rec)
	}
	t.Logf("step 6: the candidate is rebuilt; its page: %s", trunc(replicaTextOf(e.ui.get(raPath)), 500))
}

// getAnyStatus answers the status and body of a GET, whatever the status.
func getAnyStatus(t *testing.T, u *uiClient, path string) (int, string) {
	t.Helper()
	resp, err := u.c.Get(u.base + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

// startUnprovedOpening builds the state of an opening nobody proved: a
// planned promote of replika-a whose agent stops after the opening
// statement was answered and before the "opened" mark was written (the
// stage hook leaves the job's goroutine there). Both agents run on a clock
// that offset moves. It returns when the job ended partial with the
// candidate's agent offline and its mysqld writable.
func startUnprovedOpening(t *testing.T, offset *atomic.Int64) (*e2ePromoteTopology, store.Job) {
	t.Helper()
	var e *e2ePromoteTopology
	h := installStageHook(t, "before-opened-mark", func() {
		e.ra.agent.stopFn()
		runtime.Goexit()
	})
	e = startE2EPromoteTopology(t)
	m, ra := e.master, e.ra
	for _, n := range []*e2eNode{m, ra} {
		n.agent.stop(t)
		n.agent.now = func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
		n.agent.start(t)
	}
	e.waitReplicasSeen(t)
	h.armed.Store(true)
	id, _ := e.startPromote(t, ra, proto.PromotePlanned, nil)
	job := waitEnded(t, e.p, id)
	if !h.fired.Load() || job.Status != store.JobPartial {
		t.Fatalf("promote ended %s: %s (hook fired %v)\n%s", job.Status, job.Error, h.fired.Load(), jobLogText(t, e.p, id))
	}
	waitForWithin(t, e2eWait, "the candidate's agent offline", func() bool { return !e.p.Hub.IsOnline(ra.srv()) })
	if ro := globalVar(t, ra.db, "read_only"); ro != "OFF" {
		t.Fatalf("candidate reads read_only %s after the opening statement, want OFF", ro)
	}
	if _, rec, _ := mustPins(t, ra.agent.dir).ReadPromoting(); !rec {
		t.Fatalf("candidate has no promote record")
	}
	t.Logf("the promote ended %s: %s", job.Status, job.Error)
	return e, job
}

// TestE2EUnprovedOpeningFinishes (task D17): the candidate's agent stopped
// between the opening statement and the "opened" mark, so nobody proved the
// opening. Two hours pass (both agents' clocks); the candidate's agent
// starts again and the old master's guard, past its lock's deadline and
// seeing a writable candidate holding its transactions, quarantines its own
// server. "Ulangi" then shows no box and the promote completes, with
// exactly one server taking writes. The second subtest stops the master's
// agent before "Ulangi" and records what the panel does then.
func TestE2EUnprovedOpeningFinishes(t *testing.T) {
	skipWithoutE2E(t)

	t.Run("master agent up", func(t *testing.T) {
		var offset atomic.Int64
		e, job := startUnprovedOpening(t, &offset)
		m, ra := e.master, e.ra
		offset.Store(int64(2 * time.Hour))
		ra.agent.start(t)
		waitForWithin(t, 3*e2eWait, "the old master's guard quarantines its server", func() bool {
			return mustPins(t, m.agent.dir).Role() == "quarantined"
		})
		t.Logf("step 1: the master's guard pinned %s quarantined; flags %v", m.name, e.writableServers(t))
		if got := e.writableServers(t); !slices.Equal(got, []string{ra.name}) {
			t.Fatalf("writable servers = %q, want only %q", got, ra.name)
		}
		time.Sleep(sentBoxFresh)
		jp := e.ui.get("/jobs/" + job.ID)
		t.Logf("step 2: the job page offers %q", offeredButtons(jp))
		status, body := e.pressUlangi(t, job)
		t.Logf("step 3: Ulangi = %d: %s", status, trunc(emergencyRefusal(body), 500))
		if status != http.StatusSeeOther {
			t.Fatalf("Ulangi = %d, want 303:\n%s", status, pageText(body))
		}
		done := waitJob(t, e.p, job.ID, e2ePromoteTimeout, nil)
		if done.Status != store.JobSucceeded {
			t.Fatalf("the promote ended %s: %s\n%s", done.Status, done.Error, jobLogText(t, e.p, job.ID))
		}
		e.wantOneWritable(t, ra.name)
		pins := mustPins(t, ra.agent.dir)
		_, rec, _ := pins.ReadPromoting()
		if pins.Role() != "master" || rec {
			t.Fatalf("candidate after the promote: pin %q, promote record %v", pins.Role(), rec)
		}
		t.Logf("step 4: the promote succeeded; %s is the one writable server", ra.name)
	})

	t.Run("master agent stopped", func(t *testing.T) {
		var offset atomic.Int64
		e, job := startUnprovedOpening(t, &offset)
		m, ra := e.master, e.ra
		m.agent.stop(t)
		offset.Store(int64(2 * time.Hour))
		ra.agent.start(t)
		time.Sleep(sentBoxFresh)
		jp := e.ui.get("/jobs/" + job.ID)
		t.Logf("step 1: the master's agent is stopped; the job page offers %q: %s", offeredButtons(jp), trunc(boxTextOf(jp), 600))
		status, body := e.pressUlangi(t, job)
		t.Logf("step 2: Ulangi = %d: %s", status, trunc(emergencyRefusal(body), 700))
		cur, _, err := e.p.Store.GetJob(job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if cur.Status == store.JobRunning || cur.Status == store.JobQueued {
			cur = waitJob(t, e.p, job.ID, e2ePromoteTimeout, nil)
		}
		t.Logf("step 3: the job is %s: %s\n%s", cur.Status, cur.Error, jobLogText(t, e.p, job.ID))
		t.Logf("step 3: writable servers: %q", e.writableServers(t))
		// The candidate's agent proves what it can read itself; the
		// stopped master's agent changes nothing: it stays locked.
		if cur.Status != store.JobSucceeded {
			t.Fatalf("the promote ended %s: %s\n%s", cur.Status, cur.Error, jobLogText(t, e.p, job.ID))
		}
		e.wantOneWritable(t, ra.name)
		if ro, sro := flagsOf(t, m.db); ro != "ON" || sro != "ON" {
			t.Fatalf("the old master reads %s, %s; want it still locked ON, ON", ro, sro)
		}
	})
}
