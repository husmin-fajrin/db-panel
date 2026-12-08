package panel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/panel/hub"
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
