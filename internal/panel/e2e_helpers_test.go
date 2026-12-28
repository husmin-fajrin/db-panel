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
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/husmin-fajrin/db-panel/internal/agent"
	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/config"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	agentmon "github.com/husmin-fajrin/db-panel/internal/agent/monitor"
	"github.com/husmin-fajrin/db-panel/internal/agent/probe"
	healthmon "github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/notify"
	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/proto"
	"github.com/husmin-fajrin/db-panel/internal/secrets"
	"github.com/husmin-fajrin/db-panel/internal/version"
)

// e2eWait bounds each monitoring step of the end-to-end tests: with the
// intervals of e2eMonitorSettings a change reaches the panel, the alerts
// and Telegram well within it (spec 5.1: under a minute with the defaults).
const e2eWait = 30 * time.Second

// e2eRecoveryWait bounds the wait for a "pulih" message: the notifier
// holds a recovery until the alert stayed closed a minute (flap control).
const e2eRecoveryWait = e2eWait + time.Minute

// Known defects of Plan 3 the end-to-end tests stepped around until the
// final fix wave, which fixed both: the checks are strict.
const (
	// e2eCloneResyncFixed: defect F1, "Resync ulang" through CLONE failed
	// at "Salin data" with 1290 (--super-read-only) on a registered replica.
	e2eCloneResyncFixed = true
	// e2eResyncQuietFixed: defect F2, a successful resync raised a false
	// replica_stopped alert and Telegram message (the Monitor judged the
	// last report, taken mid-job, once the replica was ready again).
	e2eResyncQuietFixed = true
)

// skipWithoutE2E skips the test in -short mode and without mysqld.
func skipWithoutE2E(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("end-to-end test skipped in -short mode")
	}
	if _, err := mysql.FindMysqld(probe.RealSystem()); err != nil {
		t.Skip("mysqld not installed: " + err.Error())
	}
}

// e2eTopology is a running panel with a master of databases a and b and
// one replica following a (copied with a dump) made through the UI,
// Telegram pointed at a fake Bot API, and short monitoring intervals.
type e2eTopology struct {
	p                       *Panel
	ui                      *uiClient
	tg                      *fakeTelegram
	masterSrv, replicaSrv   int64
	masterName, replicaName string
	masterDB, replicaDB     *sql.DB
	masterPins              string // the master agent's pin directory
}

// startE2ETopology starts two mysqld instances, the panel and two agents,
// then runs "Siapkan master" and "Buat replika" (database a of a and b,
// so a dump) over the UI. Each agent reports every 10 s (summary 20 s)
// once online.
func startE2ETopology(t *testing.T) *e2eTopology {
	t.Helper()
	return startE2ETopologyWith(t, nil)
}

// startE2ETopologyWith is startE2ETopology with beforeRun, when set,
// called on the panel after it is assembled and before it serves (a test
// replaces a part of it there, such as the sessions' clock).
func startE2ETopologyWith(t *testing.T, beforeRun func(*Panel)) *e2eTopology {
	t.Helper()
	start := time.Now()
	// The instances first, so their cleanup (stop mysqld) runs last.
	masterInst := testmysql.Start(t, testmysql.Options{BindHostIP: true})
	replicaInst := testmysql.Start(t, testmysql.Options{BindHostIP: true})
	e := &e2eTopology{
		masterName: "master-e2e", replicaName: "replika-e2e",
		masterDB: openInstance(t, masterInst), replicaDB: openInstance(t, replicaInst),
	}
	// This topology follows a subset (a of a and b), so its resync uses
	// the dump path; TestE2ECreateReplica resyncs through CLONE (defect F1,
	// e2eCloneResyncFixed).
	execSQL(t, e.masterDB,
		"CREATE DATABASE a", "CREATE TABLE a.t (id INT PRIMARY KEY, v VARCHAR(64))", "INSERT INTO a.t VALUES (1, 'awal')",
		"CREATE DATABASE b", "CREATE TABLE b.t (id INT PRIMARY KEY, v VARCHAR(64))", "INSERT INTO b.t VALUES (1, 'awal')",
	)

	var logs syncBuffer
	o := testOptions(t)
	// The panel at the agents' version (version.Version), as after an
	// update of both: the gate refuses an agent of another version.
	o.Version = version.Version
	o.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("panel and agent log:\n%s", tail(logs.String(), 200))
		}
	})
	e.p = newPanel(t, o)
	if beforeRun != nil {
		beforeRun(e.p)
	}
	e.tg = newFakeTelegram(t)
	configureE2EMonitoring(t, e.p, e.tg)
	uiAddr, _ := startPanel(t, e.p)
	base := "https://" + uiAddr

	e.masterSrv, e.masterPins = startE2EAgent(t, e.p, e.masterName, masterInst, &logs)
	e.replicaSrv, _ = startE2EAgent(t, e.p, e.replicaName, replicaInst, &logs)

	e.ui = newUIClient(t, base)
	e.ui.login(readInitialPassword(t, o))
	for _, id := range []int64{e.masterSrv, e.replicaSrv} {
		loc := e.ui.connectMySQL(id, e2eAdminForm())
		if want := serverPath(id) + "?pesan=terhubung"; loc != want {
			t.Fatalf("connect MySQL on server %d redirected to %q, want %q", id, loc, want)
		}
	}

	prepareID := e.ui.prepareMaster(e.masterSrv)
	job := waitJob(t, e.p, prepareID, e2ePrepareTimeout, func(j store.Job) bool {
		// Approve a restart, if the preflight asks for one (its light
		// token, spec 5.1).
		e.ui.approveJob(j)
		return true
	})
	if job.Status != store.JobSucceeded {
		t.Fatalf("prepare_master ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, e.p, prepareID))
	}
	// A report taken after Siapkan master carries the master's role pin,
	// which the gate of Buat replika reads ("Periksa sekarang").
	takeHealthReports(t, e.p, e.masterSrv, 1)
	createID := e.ui.createReplica(e.masterSrv, url.Values{
		"target":       {strconv.FormatInt(e.replicaSrv, 10)},
		"databases":    {"a"},
		"confirm_wipe": {"1"},
	})
	job = waitJob(t, e.p, createID, e2eCreateTimeout, nil)
	if job.Status != store.JobSucceeded {
		t.Fatalf("create_replica ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, e.p, createID))
	}
	waitRow(t, e.replicaDB, "a", 1, "awal")
	t.Logf("topology ready after %s", time.Since(start).Round(time.Second))
	return e
}

// e2eCheckEvery is the agents' check interval in these tests: one health
// report (and lag sample) per agent every e2eCheckEvery.
const e2eCheckEvery = 10 * time.Second

// configureE2EMonitoring sets the shortest intervals the settings accept
// (check 10 s, summary 20 s, master down after 10 s), disk thresholds no
// test host reaches, no weekly summary, and Telegram (token, chat id) sent
// to tg. Call it before the panel runs: agents get the intervals with
// monitor.configure when they come online.
func configureE2EMonitoring(t *testing.T, p *Panel, tg *fakeTelegram) {
	t.Helper()
	set, err := healthmon.LoadSettings(p.Store)
	if err != nil {
		t.Fatal(err)
	}
	set.CheckEvery, set.SummaryEvery, set.DownAfter = e2eCheckEvery, 20*time.Second, 10*time.Second
	// A nearly full disk on the test host must not add alerts (and
	// Telegram messages) the counts below would see.
	set.DiskWarn, set.DiskCrit = 99, 100
	set.WeeklySummary = false
	if err := healthmon.SaveSettings(p.Store, set); err != nil {
		t.Fatal(err)
	}
	p.Monitor.Reconfigure()
	p.telegram.BaseURL = tg.srv.URL
	if err := notify.SaveToken(p.Store, p.box, fakeBotToken); err != nil {
		t.Fatal(err)
	}
	if err := p.Store.SetSetting(store.SettingTelegramChatID, "-100200300"); err != nil {
		t.Fatal(err)
	}
}

const fakeBotToken = "123456:e2e-bot-token"

// fakeTelegram is a Bot API that records the text of every sendMessage.
type fakeTelegram struct {
	srv *httptest.Server

	mu    sync.Mutex
	texts []string
}

func newFakeTelegram(t *testing.T) *fakeTelegram {
	f := &fakeTelegram{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bot"+fakeBotToken+"/sendMessage" {
			t.Errorf("Telegram request to %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		var m struct {
			ChatID string `json:"chat_id"`
			Text   string `json:"text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil || m.ChatID != "-100200300" {
			t.Errorf("Telegram message %+v, %v", m, err)
		}
		f.mu.Lock()
		f.texts = append(f.texts, m.Text)
		f.mu.Unlock()
		w.Write([]byte(`{"ok":true,"result":{}}`))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// messages returns the texts received so far, in order.
func (f *fakeTelegram) messages() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.texts...)
}

// since returns the texts received after the first n.
func (f *fakeTelegram) since(n int) []string { return f.messages()[n:] }

// containing returns the texts of msgs that contain sub.
func containing(msgs []string, sub string) []string {
	var out []string
	for _, m := range msgs {
		if strings.Contains(m, sub) {
			out = append(out, m)
		}
	}
	return out
}

// waitStatus waits up to e2eWait for the server's monitored status to be
// code and returns its view.
func waitStatus(t *testing.T, p *Panel, serverID int64, code string) healthmon.View {
	t.Helper()
	return waitStatusUntil(t, p, serverID, code, time.Now().Add(e2eWait))
}

// waitStatusUntil is waitStatus with a deadline shared with other waits.
func waitStatusUntil(t *testing.T, p *Panel, serverID int64, code string, deadline time.Time) healthmon.View {
	t.Helper()
	var last healthmon.View
	for {
		v, ok := p.Monitor.View(serverID)
		if ok && v.Status.Code == code {
			return v
		}
		last = v
		if time.Now().After(deadline) {
			t.Fatalf("server %d did not reach status %q by %s (last: %q, %q)",
				serverID, code, deadline.Format("15:04:05.000"), last.Status.Code, last.Status.Detail)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// resyncThroughUI runs "Resync ulang" on the replica on serverID as a user
// does: it opens the dialog (a fresh inventory), posts the listed databases
// with the typed name, and requires the resync_replica job to succeed
// without a waiting step, leaving the replica ready and not paused. It
// returns the wipe list the dialog showed and the job's id.
func resyncThroughUI(t *testing.T, p *Panel, ui *uiClient, serverID int64, name string) ([]string, string) {
	t.Helper()
	path := "/replicas/" + strconv.FormatInt(serverID, 10)
	loc := ui.postRedirect(path+"/resync/prepare", nil)
	if loc != path+"?buka=resync" {
		t.Fatalf("resync/prepare redirected to %q", loc)
	}
	var wipe []string
	for _, m := range wipeListRe.FindAllStringSubmatch(ui.get(loc), -1) {
		wipe = append(wipe, m[1])
	}
	id := ui.postJob(path+"/resync", url.Values{"confirm_name": {name}, "wipe_list[]": wipe,
		"confirm_token": {ui.confirmToken(web.ActResync, "replica", serverID)}})
	job := waitJob(t, p, id, e2eCreateTimeout, nil) // nil: a waiting step fails the test
	if job.Kind != "resync_replica" || job.Status != store.JobSucceeded {
		t.Fatalf("resync job %s ended %s: %s\n%s", job.Kind, job.Status, job.Error, jobLogText(t, p, id))
	}
	if r, err := p.Store.GetReplicaByServer(serverID); err != nil || r.State != store.ReplicaReady || r.Paused {
		t.Fatalf("replica after resync = %+v, %v; want ready, not paused", r, err)
	}
	return wipe, id
}

// wipeListRe finds the databases the Resync ulang dialog lists for wiping.
var wipeListRe = regexp.MustCompile(`name="wipe_list\[\]" value="([^"]*)"`)

// openAlert reports whether an alert of kind is open on the server.
func openAlert(t *testing.T, p *Panel, kind string, serverID int64) (store.Alert, bool) {
	t.Helper()
	a, err := p.Store.GetOpenAlert(kind, serverID)
	if errors.Is(err, store.ErrNotFound) {
		return store.Alert{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return a, true
}

// countAlerts counts the alerts of kind on the server opened at or after
// since, open or closed.
func countAlerts(t *testing.T, p *Panel, kind string, serverID int64, since time.Time) int {
	t.Helper()
	alerts, err := p.Store.ListAlerts(since, 1000)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, a := range alerts {
		if a.Kind == kind && a.ServerID == serverID {
			n++
		}
	}
	return n
}

// takeHealthReports has the panel take n fresh health reports of the
// server, one after another, through the path of its "check now" (a
// monitor.snapshot answer taken as a report, at most one per 10 s): the
// test does not wait for the agent's summary interval.
func takeHealthReports(t *testing.T, p *Panel, serverID int64, n int) {
	t.Helper()
	for i := range n {
		waitForWithin(t, e2eWait, fmt.Sprintf("health report %d of %d of server %d", i+1, n, serverID), func() bool {
			err := p.Monitor.CheckNow(context.Background(), serverID)
			if errors.Is(err, healthmon.ErrCheckTooSoon) {
				return false
			}
			if err != nil {
				t.Fatalf("check now of server %d: %v", serverID, err)
			}
			return true
		})
	}
}

// openKinds lists the kinds of the alerts open on the server.
func openKinds(t *testing.T, p *Panel, serverID int64) []string {
	t.Helper()
	alerts, err := p.Store.ListOpenAlerts()
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, a := range alerts {
		if a.ServerID == serverID {
			kinds = append(kinds, a.Kind)
		}
	}
	return kinds
}

// holdFor fails the test unless cond stays true for d.
func holdFor(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if !cond() {
			t.Fatalf("%s no longer holds", what)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// post posts form to path and returns the status and body of the answer
// (a redirect is not followed).
func (u *uiClient) post(path string, form url.Values) (int, string) {
	u.t.Helper()
	req, err := http.NewRequest("POST", u.base+path, strings.NewReader(form.Encode()))
	if err != nil {
		u.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", u.base)
	resp, err := u.c.Do(req)
	if err != nil {
		u.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		u.t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

// confirmToken asks POST /confirm for a token for action on the target,
// with the password the client logged in with, as the confirmation
// dialog does.
func (u *uiClient) confirmToken(action, kind string, id int64) string {
	u.t.Helper()
	status, body := u.post("/confirm", url.Values{"action": {action}, "target_kind": {kind},
		"target_id": {strconv.FormatInt(id, 10)}, "password": {u.password}})
	var out struct {
		Token string `json:"token"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(body), &out) != nil || out.Token == "" {
		u.t.Fatalf("POST /confirm %s %s/%d = %d: %s", action, kind, id, status, body)
	}
	return out.Token
}

// approveJob is "Setujui" of the waiting job j as the user gives it on the
// job page: when the button asks for a confirmation (a job that drops
// data, spec 5.6), the password dialog's job_approve token for j and its
// server goes with it. It is for jobs whose Setujui never asks the backup
// tick (prepare_master's restart, a create_replica that is no rebuild,
// add_databases): a page that asks for it fails the test.
func (u *uiClient) approveJob(j store.Job) {
	u.t.Helper()
	u.approveJobAck(j, false, false)
}

// approveJobAck is approveJob that, with accept, also ticks the
// acknowledgement of the old master's connections when the approve dialog
// of its rebuild asks for it (it reads them again, SP-1); without accept a
// dialog that asks for it fails the test. tick is whether the page must
// ask the backup tick (approveForm), which then goes with it.
func (u *uiClient) approveJobAck(j store.Job, accept, tick bool) {
	u.t.Helper()
	form, page := u.approveForm(j, tick)
	if strings.Contains(page, `name="accept_connections" value="1" form="form-setujui"`) {
		if !accept {
			u.t.Fatalf("the approval of job %s asks to acknowledge connections:\n%s", j.ID, textOf(page))
		}
		form.Set("accept_connections", "1")
	}
	u.postRedirect("/jobs/"+j.ID+"/approve", form)
}

// e2eBackupTickBanner is G15, the refusal of a post that lacks the backup
// tick its page asks for.
const e2eBackupTickBanner = `Centang "Saya sudah memastikan ada cadangan (backup) terbaru" untuk melanjutkan.`

// inputRe is one <input> element.
var inputRe = regexp.MustCompile(`<input\b[^>]*>`)

// backupTick reports whether page holds the backup tick (an input named
// backup_ack) at all, and whether one is tied to the approve form
// (form-setujui), whatever the order of the attributes.
func backupTick(page string) (asks, setujui bool) {
	for _, in := range inputRe.FindAllString(page, -1) {
		if !strings.Contains(in, `name="backup_ack"`) {
			continue
		}
		asks = true
		if strings.Contains(in, `form="form-setujui"`) {
			setujui = true
		}
	}
	// Any other spelling of the field still counts as asking, so a "not
	// asked" check cannot pass on markup the regexp misses.
	return asks || strings.Contains(page, "backup_ack"), setujui
}

// rebuildApproveTick is whether Setujui of the waiting first attempt of a
// rebuild j asks the backup tick, by what it waits for (task 24; in these
// tests no backup folder is set, so the gate's backup row always asks):
// a wait before the copy (the drop list, a foreign source, CLONE) comes
// before anything on the old master is destroyed and asks; the wait for
// the admin account to be reconnected comes after the copy and does not.
func rebuildApproveTick(t *testing.T, j store.Job) bool {
	t.Helper()
	for _, w := range []string{orchestrator.WaitWipe, orchestrator.WaitForeignSource, orchestrator.WaitClone} {
		if strings.Contains(j.ParamsJSON, `"wait_reason":"`+w+`"`) {
			return true
		}
	}
	if strings.Contains(j.ParamsJSON, `"wait_reason":"`+orchestrator.WaitReconnect+`"`) {
		return false
	}
	t.Fatalf("rebuild %s waits for something this test has no backup-tick expectation for: %s", j.ID, j.ParamsJSON)
	return false
}

// approveForm is the Setujui form of the waiting job j as the user posts
// it from the job page: the job_approve token when the button asks for a
// confirmation, and the backup tick, which the page must show exactly
// when tick (tied to the approve form). It answers the form and the page
// it read.
func (u *uiClient) approveForm(j store.Job, tick bool) (url.Values, string) {
	u.t.Helper()
	page := u.get("/jobs/" + j.ID)
	form := u.shown(page, url.Values{})
	if strings.Contains(page, `data-confirm-action="job_approve:`+j.ID+`"`) {
		form.Set("confirm_token", u.confirmToken("job_approve:"+j.ID, "job", j.ServerID))
	}
	asks, setujui := backupTick(page)
	if tick && !setujui || !tick && asks {
		u.t.Fatalf("Setujui of job %s (%s): page asks the backup tick = %v (tied to the approve form %v), want %v:\n%s",
			j.ID, j.ParamsJSON, asks, setujui, tick, textOf(page))
	}
	if tick {
		form.Set("backup_ack", "1")
	}
	return form, page
}

// retryForm is the "Ya, ulangi" form of job id on server srv as the user
// posts it: it opens the retry dialog (retry/prepare), takes the
// job_retry token, and ticks the backup acknowledgement, which the dialog
// must show exactly when tick.
func (u *uiClient) retryForm(id string, srv int64, tick bool) url.Values {
	u.t.Helper()
	jobPath := "/jobs/" + id
	if loc := u.postRedirect(jobPath+"/retry/prepare", nil); loc != jobPath+"?buka=ulangi" {
		u.t.Fatalf("retry/prepare redirected to %q", loc)
	}
	dialog := u.get(jobPath + "?buka=ulangi")
	if !strings.Contains(dialog, "Ya, ulangi") {
		u.t.Fatalf("job %s offers no retry dialog:\n%s", id, textOf(dialog))
	}
	if asks, _ := backupTick(dialog); asks != tick {
		u.t.Fatalf("Ulangi of job %s: dialog asks the backup tick = %v, want %v:\n%s", id, asks, tick, textOf(dialog))
	}
	form := url.Values{"confirm_token": {u.confirmToken("job_retry:"+id, "job", srv)}}
	if tick {
		form.Set("backup_ack", "1")
	}
	return form
}

// connectMySQL is "Hubungkan MySQL" on server id with form, as the user
// gives it on the server page: when the button asks for a confirmation
// (the server's account is stored, spec 5.1), its connect_mysql token for
// the server goes with it. It answers the redirect's location.
func (u *uiClient) connectMySQL(id int64, form url.Values) string {
	u.t.Helper()
	post := url.Values{}
	for k, v := range form {
		post[k] = v
	}
	if strings.Contains(u.get(serverPath(id)), `data-confirm-action="`+web.ActConnectMySQL+`"`) {
		post.Set("confirm_token", u.confirmToken(web.ActConnectMySQL, "server", id))
	}
	return u.postRedirect(serverPath(id)+"/mysql/connect", post)
}

// prepareMaster is the first "Siapkan sebagai master" of server id, with
// its prepare_master token (spec 5.1); it answers the job's id.
func (u *uiClient) prepareMaster(id int64) string {
	u.t.Helper()
	return u.postJob(serverPath(id)+"/prepare-master",
		url.Values{"confirm_token": {u.confirmToken(web.ActPrepareMaster, "server", id)}})
}

// tail is the last n lines of s.
func tail(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// e2eAgent is an in-process agent paired with the panel whose MySQL driver
// manages inst. Unlike a plain startE2EAgent it can be stopped and started
// again with the same directory (its certificate, pins, promote lock and
// salvage files), as "systemctl stop/start dbpanel-agent" would.
type e2eAgent struct {
	p    *Panel
	name string
	inst *testmysql.Instance
	logs io.Writer
	srv  int64
	dir  string
	cfg  config.Config

	// dropStartEvents: the next start's driver loses its start lock
	// reports (proto.EventQuarantineStart, EventQuarantineStartFailed) as
	// if they never reached the panel; the snapshot's start state is all
	// the panel gets.
	dropStartEvents bool

	// now, when set, is the agent's driver clock (the promote lock's time) at
	// its next start.
	now func() time.Time

	// commands, when set, registers more commands with the agent's own
	// (a test's stand-in for a command that hangs).
	commands func(*commands.Registry)

	// omit are commands left out of the agent's registry at its next start,
	// as an agent of an older release that does not know them.
	omit []string

	stopFn func() // nil while stopped
}

// dropStartEmitter passes every event to the agent except the start lock
// reports, which it drops as sent.
type dropStartEmitter struct{ a mysql.Emitter }

func (e dropStartEmitter) Emit(ev proto.Event) error {
	if ev.Type == proto.EventQuarantineStart || ev.Type == proto.EventQuarantineStartFailed {
		return nil
	}
	return e.a.Emit(ev)
}

// pairE2EAgent creates a server called name on p and pairs an agent
// directory with it; start runs the agent. The agent, if running, stops
// when the test ends, before inst does. The panel records the server's
// address as testmysql.HostIP, so inst must be started with BindHostIP,
// or be made to listen there before anything dials it (the master of
// TestE2ECreateReplica: Siapkan master restarts it on 0.0.0.0).
func pairE2EAgent(t *testing.T, p *Panel, name string, inst *testmysql.Instance, logs io.Writer) *e2eAgent {
	t.Helper()
	srv, err := p.Store.CreateServer(name)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := p.Store.CreatePairToken(srv.ID, time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cfg, err := agent.Pair(context.Background(), p.PublicURL(), tok.Token, dir, nil, agent.PairOptions{WebPin: p.certInfo().Pin})
	if err != nil {
		t.Fatalf("Pair %s: %v", name, err)
	}
	// Pairing over loopback recorded 127.0.0.1; record the machine's own
	// address instead, under the same certificate.
	paired, err := p.Store.GetServer(srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Store.MarkPaired(srv.ID, paired.CertSerial, testmysql.HostIP(t)); err != nil {
		t.Fatal(err)
	}
	ag := &e2eAgent{p: p, name: name, inst: inst, logs: logs, srv: srv.ID, dir: dir, cfg: cfg}
	t.Cleanup(func() {
		if ag.stopFn != nil {
			ag.stopFn()
		}
		// Ruling R284: an honest flow leaves no armed entry and no note;
		// what is left is logged for the run's report.
		for _, f := range []string{mysql.ArmedMarkerFile, mysql.LeftoverNoteFile} {
			if b, err := os.ReadFile(filepath.Join(dir, f)); err == nil {
				t.Logf("agent %s: %s left at the end: %q", name, f, b)
			}
		}
	})
	return ag
}

// start runs the agent and its health monitor, wired as "dbpanel agent"
// wires them (the promote guard's events go to the panel), with the
// replicas-seen file and the salvage directory in the agent's own
// directory so the test's agents do not share them (dropStartEvents: its
// start lock reports are dropped), and waits until the panel sees it
// online with its probe.
func (ag *e2eAgent) start(t *testing.T) {
	t.Helper()
	if ag.stopFn != nil {
		t.Fatalf("agent %s already running", ag.name)
	}
	box, err := secrets.LoadOrCreate(filepath.Join(ag.dir, "secrets.key"))
	if err != nil {
		t.Fatal(err)
	}
	creds := mysql.NewFileCredentialStore(filepath.Join(ag.dir, "mysql.cred"), box)
	logger := slog.New(slog.NewTextHandler(ag.logs, &slog.HandlerOptions{Level: slog.LevelDebug})).With("agent", ag.name)
	sys := probe.RealSystem()
	reg := commands.NewRegistry()
	// Every command the agent receives is logged (the honest-flow tests
	// read the sequence from it).
	reg.SetLogger(logger)
	// The panel's own version, as an up-to-date agent reports it: the
	// promotion refuses agents of another version (agentOutdated).
	probe.Register(reg, sys, version.Version)
	a := agent.New(ag.cfg, reg, logger)
	runner := jobs.NewRunner(a, logger)
	runner.Register(reg)
	var events mysql.Emitter = a
	if ag.dropStartEvents {
		events = dropStartEmitter{a}
	}
	d := &mysql.Driver{Host: ag.inst.HostWith(creds), Creds: creds, Jobs: runner, Logger: logger, Sys: sys, Cfg: ag.cfg,
		PinDir: ag.dir, SeenPath: filepath.Join(ag.dir, "replicas-seen"), SalvageDir: filepath.Join(ag.dir, "salvage"),
		LiftLock: filepath.Join(ag.dir, "agent", "lift.lock"), Events: events, Now: ag.now}
	d.Register(reg)
	// The health monitor, as "dbpanel agent" runs it; the panel sends its
	// intervals with monitor.configure once the agent is online.
	mon := agentmon.New(d, a, logger, agentmon.Options{Pins: d.Pins(), Now: ag.now})
	mon.Register(reg)
	if ag.commands != nil {
		ag.commands(reg)
	}
	omitCommands(t, reg, ag.omit)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	monDone := make(chan struct{})
	go func() { done <- a.Run(ctx) }()
	go func() {
		defer close(monDone)
		mon.Run(ctx)
	}()
	ag.stopFn = func() {
		ag.stopFn = nil
		cancel()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Errorf("agent %s did not stop", ag.name)
		}
		select {
		case <-monDone:
		case <-time.After(30 * time.Second):
			t.Errorf("health monitor of agent %s did not stop", ag.name)
		}
	}
	waitForWithin(t, 30*time.Second, "agent "+ag.name+" online", func() bool {
		got, err := ag.p.Store.GetServer(ag.srv)
		if err != nil {
			t.Fatal(err)
		}
		return ag.p.Hub.IsOnline(ag.srv) && got.ProbeJSON != ""
	})
}

// omitCommands takes names out of reg, so that it answers them with
// unknown_command. The registry has no way to do this itself (no release
// needs it), so the test reaches into it.
func omitCommands(t *testing.T, reg *commands.Registry, names []string) {
	t.Helper()
	handlers := registryHandlers(reg)
	for _, name := range names {
		if _, ok := handlers[name]; !ok {
			t.Fatalf("omit %s: the agent registers no such command", name)
		}
		delete(handlers, name)
	}
}

// registryHandlers is reg's table of handlers, for a test to change before
// the agent runs.
func registryHandlers(reg *commands.Registry) map[string]commands.Handler {
	f := reflect.ValueOf(reg).Elem().FieldByName("handlers")
	return *(*map[string]commands.Handler)(unsafe.Pointer(f.UnsafeAddr()))
}

// stop stops the agent process (its MySQL keeps running) and waits until
// the panel sees it offline.
func (ag *e2eAgent) stop(t *testing.T) {
	t.Helper()
	if ag.stopFn == nil {
		t.Fatalf("agent %s is not running", ag.name)
	}
	ag.stopFn()
	waitForWithin(t, e2eWait, "agent "+ag.name+" offline", func() bool { return !ag.p.Hub.IsOnline(ag.srv) })
}

// killMySQL kills inst's mysqld with SIGKILL, a crash without a clean
// shutdown, and waits until it is gone. restartMySQL starts it again.
func killMySQL(t *testing.T, inst *testmysql.Instance) {
	t.Helper()
	b, err := os.ReadFile(inst.PIDFile)
	if err != nil {
		t.Fatalf("killMySQL: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		t.Fatalf("killMySQL: pid file %q", b)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatalf("killMySQL %d: %v", pid, err)
	}
	// A zombie (nobody reaps the daemonised server) has an empty cmdline.
	waitForWithin(t, e2eWait, "mysqld "+strconv.Itoa(pid)+" gone", func() bool {
		cmdline, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
		return err != nil || !strings.Contains(string(cmdline), "--defaults-file="+inst.ConfigFile+"\x00")
	})
}

// restartMySQL starts inst's mysqld after killMySQL (or restarts a running
// one) and waits until it accepts connections.
func restartMySQL(t *testing.T, inst *testmysql.Instance) {
	t.Helper()
	inst.Restart(t)
}

// e2eNode is one server of e2ePromoteTopology.
type e2eNode struct {
	name  string
	host  string // testmysql.HostIP: the address the panel records
	inst  *testmysql.Instance
	db    *sql.DB
	agent *e2eAgent
}

func (n *e2eNode) srv() int64 { return n.agent.srv }

// addr is the node's MySQL address as the topology knows it.
func (n *e2eNode) addr() string { return net.JoinHostPort(n.host, strconv.Itoa(n.inst.Port)) }

// waitReplicasSeen waits until both replicas read the master's binary log
// (two Binlog Dump threads in its processlist) and the master agent's
// monitor has recorded each of their processlist hosts in its
// replicas-seen file: the old master's quarantine refuses a new master
// whose host it never saw as a replica (fail-closed), so a promotion must
// not start before the file lists them.
func (e *e2ePromoteTopology) waitReplicasSeen(t *testing.T) {
	t.Helper()
	path := filepath.Join(e.master.agent.dir, "replicas-seen")
	var hosts []string
	var missing string
	what := func() string {
		content, _ := os.ReadFile(path)
		return fmt.Sprintf("%s: dump threads' hosts %q, missing %q; file: %q", path, hosts, missing, content)
	}
	cond := func() bool {
		hosts, missing = nil, ""
		rows, err := e.master.db.Query("SELECT HOST FROM information_schema.PROCESSLIST " +
			"WHERE COMMAND IN ('Binlog Dump GTID', 'Binlog Dump')")
		if err != nil {
			return false
		}
		defer rows.Close()
		for rows.Next() {
			var h string
			if rows.Scan(&h) != nil {
				return false
			}
			if host, _, err := net.SplitHostPort(h); err == nil {
				h = host
			}
			hosts = append(hosts, h)
		}
		if rows.Err() != nil || len(hosts) < 2 {
			return false
		}
		for _, h := range hosts {
			if ok, err := mysql.ReplicaSeen(path, h); err != nil || !ok {
				missing = h
				return false
			}
		}
		return true
	}
	done := false
	defer func() {
		if !done {
			t.Logf("last seen: %s", what())
		}
	}()
	waitForWithin(t, e2eWait, "the master agent's replicas-seen file to list the hosts of both replicas", cond)
	done = true
}

// e2ePromoteTopology is a running panel with a master of database a and two
// replicas (A and B) following every database, made through the UI, with
// Telegram pointed at a fake Bot API and short monitoring intervals.
type e2ePromoteTopology struct {
	p              *Panel
	ui             *uiClient
	tg             *fakeTelegram
	logs           *syncBuffer
	master, ra, rb *e2eNode
	// nodes are every server newE2ERig started, in its order.
	nodes []*e2eNode
	// opts are the panel's options and stopPanel ends its Run; restartPanel
	// uses them.
	opts      Options
	stopPanel func()
	// onlyDBs, by server name, are the databases a replica form posts instead
	// of every database it offers (a selective replica).
	onlyDBs map[string][]string
}

// startE2EPromoteTopology starts three mysqld instances (the baseline
// settings of testmysql, so three fit next to each other), the panel and
// three agents, then runs "Siapkan master" and "Buat replika" of every
// database twice over the UI. Replica B's create starts once A is ready.
func startE2EPromoteTopology(t *testing.T) *e2ePromoteTopology {
	t.Helper()
	return startE2EPromoteTopologyWith(t, nil)
}

// startE2EPromoteTopologyWith is startE2EPromoteTopology with tune
// applied to the panel's options before it starts.
func startE2EPromoteTopologyWith(t *testing.T, tune func(*Options)) *e2ePromoteTopology {
	t.Helper()
	return startE2EPromoteTopologyOnly(t, tune, nil)
}

// startE2EPromoteTopologyOnly is startE2EPromoteTopologyWith where the master
// also has the database b and every replica named in only is created with
// just the databases listed for it (a selective replica).
func startE2EPromoteTopologyOnly(t *testing.T, tune func(*Options), only map[string][]string) *e2ePromoteTopology {
	t.Helper()
	start := time.Now()
	e := newE2ERig(t, tune, func(master *e2eNode) {
		execSQL(t, master.db,
			"CREATE DATABASE a", "CREATE TABLE a.t (id INT PRIMARY KEY, v VARCHAR(64))", "INSERT INTO a.t VALUES (1, 'awal')")
		if only != nil {
			execSQL(t, master.db, "CREATE DATABASE b", "CREATE TABLE b.t (id INT PRIMARY KEY)")
		}
	}, "master-e2e", "replika-a", "replika-b")
	e.onlyDBs = only
	e.master, e.ra, e.rb = e.nodes[0], e.nodes[1], e.nodes[2]
	prepareID := e.ui.prepareMaster(e.master.srv())
	job := waitJob(t, e.p, prepareID, e2ePrepareTimeout, func(j store.Job) bool {
		// Approve a restart, if the preflight asks for one (its light
		// token, spec 5.1).
		e.ui.approveJob(j)
		return true
	})
	if job.Status != store.JobSucceeded {
		t.Fatalf("prepare_master ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, e.p, prepareID))
	}
	// A report taken after Siapkan master carries the master's role pin,
	// which the gate of Buat replika reads ("Periksa sekarang").
	takeHealthReports(t, e.p, e.master.srv(), 1)
	for _, n := range []*e2eNode{e.ra, e.rb} {
		e.createReplica(t, e.master, n, false, false)
	}
	for _, n := range []*e2eNode{e.ra, e.rb} {
		waitRow(t, n.db, "a", 1, "awal")
	}
	waitStatus(t, e.p, e.master.srv(), healthmon.StatusHealthy)
	for _, n := range []*e2eNode{e.ra, e.rb} {
		waitStatus(t, e.p, n.srv(), healthmon.StatusSynced)
	}
	t.Logf("three-server topology ready after %s", time.Since(start).Round(time.Second))
	return e
}

// newE2ERig starts one mysqld per name, then the panel (tune applied to its
// options) and an agent per server, and connects each to MySQL over the UI.
// seed, when set, fills the first server's MySQL before the panel first
// reads it. No master is prepared; the nodes are e.nodes in the order of
// names.
func newE2ERig(t *testing.T, tune func(*Options), seed func(*e2eNode), names ...string) *e2ePromoteTopology {
	t.Helper()
	// The instances first, so their cleanup (stop mysqld) runs last.
	var insts []*testmysql.Instance
	for range names {
		insts = append(insts, testmysql.Start(t, testmysql.Options{BindHostIP: true}))
	}
	e := &e2ePromoteTopology{logs: &syncBuffer{}}
	for i, name := range names {
		e.nodes = append(e.nodes, &e2eNode{name: name, host: testmysql.HostIP(t), inst: insts[i], db: openInstance(t, insts[i])})
	}

	if seed != nil {
		seed(e.nodes[0])
	}

	o := testOptions(t)
	o.Logger = slog.New(slog.NewTextHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	// The agents' version (version.Version), as after an update of both:
	// a promotion refuses agents of another version than the panel's.
	o.Version = version.Version
	if tune != nil {
		tune(&o)
	}
	e.opts = o
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("panel and agent log:\n%s", tail(e.logs.String(), 300))
		}
	})
	e.p = newPanel(t, o)
	e.tg = newFakeTelegram(t)
	configureE2EMonitoring(t, e.p, e.tg)
	uiAddr, stop := startPanel(t, e.p)
	e.stopPanel = stop
	for _, n := range e.nodes {
		n.agent = pairE2EAgent(t, e.p, n.name, n.inst, e.logs)
		n.agent.start(t)
	}

	e.ui = newUIClient(t, "https://"+uiAddr)
	e.ui.login(readInitialPassword(t, o))
	for _, n := range e.nodes {
		e.connectRoot(t, n)
	}
	return e
}

// prepare runs "Siapkan sebagai master" on e.master, approving a restart if
// the preflight asks for one, and waits for the job to succeed.
func (e *e2ePromoteTopology) prepare(t *testing.T) {
	t.Helper()
	id := e.ui.prepareMaster(e.master.srv())
	job := waitJob(t, e.p, id, e2ePrepareTimeout, func(j store.Job) bool {
		e.ui.approveJob(j)
		return true
	})
	if job.Status != store.JobSucceeded {
		t.Fatalf("prepare_master ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, e.p, id))
	}
	// A report taken after Siapkan master carries the master's role pin,
	// which the gate of Buat replika reads ("Periksa sekarang").
	takeHealthReports(t, e.p, e.master.srv(), 1)
}

// connectRoot is "Hubungkan MySQL" on n as the agents' account
// (e2eAdminForm) over the socket.
func (e *e2ePromoteTopology) connectRoot(t *testing.T, n *e2eNode) {
	t.Helper()
	loc := e.ui.connectMySQL(n.srv(), e2eAdminForm())
	if want := serverPath(n.srv()) + "?pesan=terhubung"; loc != want {
		t.Fatalf("connect MySQL on %s redirected to %q, want %q", n.name, loc, want)
	}
}

// replicaFormDBs are the databases the replica form offers.
var replicaFormDBs = regexp.MustCompile(`name="databases" value="([^"]*)"`)

// createReplica runs "Buat replika" of every database the form of master
// offers onto target over the UI; with rebuild, it is "Bangun ulang sebagai
// replika" of the quarantined old master target (token and typed name)
// whose form must ask for the acknowledgement of the connections that
// remain on it exactly when accept is true (spec 5.5), and which ticks it
// then; root on target approves the rebuild, with the code its form
// shows, before it is posted (approveRebuild). A job that waits for the admin account to be
// reconnected (CLONE replaced it) gets root reconnected and approved; any
// other wait is approved. The job must succeed.
func (e *e2ePromoteTopology) createReplica(t *testing.T, master, target *e2eNode, rebuild, accept bool) string {
	t.Helper()
	if rebuild {
		e.approveRebuild(t, master, target)
	}
	form, vals := e.replicaForm(t, master, target, rebuild)
	if rebuild {
		if asks := strings.Contains(form, `name="accept_connections"`); asks != accept {
			t.Fatalf("rebuild form of %s asks for accept_connections = %v, want %v:\n%s", target.name, asks, accept, textOf(form))
		}
		if accept {
			vals.Set("accept_connections", "1")
		}
	}
	id := e.ui.postJob(fmt.Sprintf("/masters/%d/replicas", master.srv()), vals)
	job := waitJob(t, e.p, id, e2eCreateTimeout, func(j store.Job) bool {
		if strings.Contains(j.ParamsJSON, `"wait_reason":"reconnect"`) {
			e.connectRoot(t, target)
		}
		// A rebuild's wait asks the backup tick by what it waits for; a
		// create_replica that is no rebuild never asks.
		e.ui.approveJobAck(j, rebuild && accept, rebuild && rebuildApproveTick(t, j))
		return true
	})
	if job.Status != store.JobSucceeded {
		t.Fatalf("create_replica of %s (rebuild %v) ended %s: %s\n%s", target.name, rebuild, job.Status, job.Error,
			jobLogText(t, e.p, id))
	}
	if rep, err := e.p.Store.GetReplicaByServer(target.srv()); err != nil || rep.State != store.ReplicaReady {
		t.Fatalf("replica %s after create = %+v, %v; want ready", target.name, rep, err)
	}
	t.Logf("create_replica of %s (rebuild %v) succeeded", target.name, rebuild)
	return id
}

// rebuildButtonRe is the rebuild form's submit button, whatever the order
// of its other attributes.
var rebuildButtonRe = regexp.MustCompile(`<button type="submit" class="btn btn-error"[^>]*data-confirm-action="rebuild_old_master"[^>]*>`)

// rebuildButtonDisabled reports whether form has the rebuild button and
// it is disabled.
func rebuildButtonDisabled(form string) bool {
	b := rebuildButtonRe.FindString(form)
	return b != "" && strings.Contains(b, " disabled")
}

// approveCodeRe finds the command the rebuild form's box "Persetujuan di
// server" tells root to run, and its code.
var approveCodeRe = regexp.MustCompile(`sudo dbpanel agent approve ([0-9]{6})`)

// approveRebuild is what an operator does with the rebuild form of the
// quarantined old master old: reads the command and code in its box
// "Persetujuan di server", runs it as root on old ("dbpanel agent approve
// <kode>" answered "ya"), and clicks Periksa lagi, which must then say the
// rebuild is approved.
func (e *e2ePromoteTopology) approveRebuild(t *testing.T, master, old *e2eNode) {
	t.Helper()
	formPath := fmt.Sprintf("/masters/%d/replicas/new?bangun-ulang=%d", master.srv(), old.srv())
	form := e.ui.get(formPath)
	m := approveCodeRe.FindStringSubmatch(form)
	if m == nil {
		t.Fatalf("rebuild form of %s shows no approve command:\n%s", old.name, textOf(form))
	}
	var out, errOut strings.Builder
	seams, calls := nodeCLISeams(old)
	if code := agent.RunCLIWith([]string{"approve", m[1], "--dir", old.agent.dir}, strings.NewReader("ya\n"), &out, &errOut,
		seams); code != 0 {
		t.Fatalf("approve on %s exited %d\nstdout:\n%s\nstderr:\n%s", old.name, code, out.String(), errOut.String())
	}
	// The line the CLI logs for root's approval, written to the test's
	// writer instead of this machine's system log.
	if len(calls.syslog) != 1 || !strings.HasPrefix(calls.syslog[0], "rebuild approval written: source=") ||
		strings.Contains(calls.syslog[0], m[1]) || calls.layout != 0 {
		t.Fatalf("approve on %s logged %q (layout used %d times)", old.name, calls.syslog, calls.layout)
	}
	if form := e.ui.get(formPath); !strings.Contains(form, "Sudah disetujui di ") {
		t.Fatalf("rebuild form of %s after the approval:\n%s", old.name, textOf(form))
	}
	t.Logf("root on %s approved the rebuild with code %s from its form", old.name, m[1])
}

// replicaForm opens the "Buat replika" form of master (with rebuild, the
// "Bangun ulang sebagai replika" form of target) and returns it with the
// values a user posts from it: target, every database it offers, the wipe
// confirmation and, with rebuild, the typed name and a fresh token.
func (e *e2ePromoteTopology) replicaForm(t *testing.T, master, target *e2eNode, rebuild bool) (string, url.Values) {
	t.Helper()
	formPath := fmt.Sprintf("/masters/%d/replicas/new", master.srv())
	if rebuild {
		formPath += "?bangun-ulang=" + strconv.FormatInt(target.srv(), 10)
	}
	form := e.ui.get(formPath)
	var dbs []string
	for _, m := range replicaFormDBs.FindAllStringSubmatch(form, -1) {
		dbs = append(dbs, m[1])
	}
	if len(dbs) == 0 {
		t.Fatalf("replica form %s offers no database:\n%s", formPath, form)
	}
	if only, ok := e.onlyDBs[target.name]; ok {
		dbs = only
	}
	vals := url.Values{"target": {strconv.FormatInt(target.srv(), 10)}, "databases": dbs, "confirm_wipe": {"1"}}
	if rebuild {
		vals.Set("rebuild", "1")
		vals.Set("confirm_name", target.name)
		vals.Set("confirm_token", e.ui.confirmToken(web.ActRebuildOldMaster, "server", target.srv()))
		// No backup folder is set: the user ticks that the new master is
		// backed up.
		vals.Set("backup_ack", "1")
	} else {
		vals.Set("confirm_token", e.ui.confirmToken(web.ActCreateReplica, "master", master.srv()))
	}
	return form, vals
}

// cliSeamCalls records what a CLI run reached through nodeCLISeams.
type cliSeamCalls struct {
	layout int      // times the MySQL layout was asked for
	syslog []string // lines written to the system log
}

// nodeCLISeams makes the agent's CLI run on n's MySQL instance and log to
// the returned record, never on this machine's MySQL configuration or
// system log.
func nodeCLISeams(n *e2eNode) (agent.CLISeams, *cliSeamCalls) {
	calls := &cliSeamCalls{}
	return agent.CLISeams{
		LayoutHost: func(config.Config) (mysql.Host, error) { calls.layout++; return n.inst.Host(), nil },
		Syslog:     func(line string) error { calls.syslog = append(calls.syslog, line); return nil },
		// The node's own replica lists, as its agent keeps them.
		SeenPath:      filepath.Join(n.agent.dir, "replicas-seen"),
		SeenPortsPath: filepath.Join(n.agent.dir, "replica-ports-seen"),
	}, calls
}

// startLockOnDisk reports whether n's managed config (the dbpanel block
// in the instance's my.cnf) holds the agent's init_file line and whether
// the start lock file exists, failing on a line without its file.
func startLockOnDisk(t *testing.T, n *e2eNode) (line, file bool) {
	t.Helper()
	lock, err := mysql.StartLockPath(n.inst.Layout())
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(n.inst.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	line = strings.Contains(string(b), "\ninit_file="+lock+"\n")
	_, err = os.Stat(lock)
	file = err == nil
	if line && !file {
		t.Fatalf("%s: init_file line names %s, which does not exist", n.name, lock)
	}
	return line, file
}

const globalVarQuery = "SELECT VARIABLE_VALUE FROM performance_schema.global_variables WHERE VARIABLE_NAME = ?"

// globalVar reads a global system variable of the MySQL behind db.
func globalVar(t *testing.T, db *sql.DB, name string) string {
	t.Helper()
	var v string
	if err := db.QueryRow(globalVarQuery, name).Scan(&v); err != nil {
		t.Fatalf("global variable %s: %v", name, err)
	}
	return v
}

// waitVar waits up to e2eWait for a global variable to read want.
func waitVar(t *testing.T, db *sql.DB, name, want string) {
	t.Helper()
	waitForWithin(t, e2eWait, name+" = "+want, func() bool {
		var v string
		return db.QueryRow(globalVarQuery, name).Scan(&v) == nil && v == want
	})
}

// e2ePromoteTimeout bounds a promote job (planned: lock, catch-up, promote,
// quarantine, repoint; emergency: about 30 s of probes first).
const e2ePromoteTimeout = 5 * time.Minute

// startPromote opens the consideration screen of the master, checks it
// offers candidate in mode, and posts the promotion with a confirmation
// token and the typed names; it returns the job's id and the screen.
func (e *e2ePromoteTopology) startPromote(t *testing.T, candidate *e2eNode, mode string, extra url.Values) (string, string) {
	t.Helper()
	path := fmt.Sprintf("/masters/%d/promote", e.master.srv())
	page := e.ui.get(path)
	for _, want := range []string{`name="mode" value="` + mode + `"`,
		`name="candidate" value="` + strconv.FormatInt(candidate.srv(), 10) + `"`} {
		if !strings.Contains(page, want) {
			t.Fatalf("promote screen lacks %s:\n%s", want, page)
		}
	}
	form := url.Values{"candidate": {strconv.FormatInt(candidate.srv(), 10)}, "mode": {mode},
		"confirm_token": {e.ui.confirmToken(web.ActPromote, "master", e.master.srv())}}
	if mode == proto.PromotePlanned {
		// No backup folder is set: the user ticks that the master is
		// backed up.
		form.Set("backup_ack", "1")
	}
	if mode == proto.PromoteEmergency {
		// The user ticks that the old master is dead or cut off (D5).
		if !strings.Contains(page, `name="old_master_dead" value="1" required>`) {
			t.Fatalf("emergency screen lacks the dead-master tick:\n%s", page)
		}
		form.Set("old_master_dead", "1")
	}
	for k, v := range extra {
		form[k] = v
	}
	id := e.ui.postJob(path, form)
	if mode == proto.PromoteEmergency {
		e.wantEmergencyAudit(t, id)
	}
	return id, page
}

// wantEmergencyAudit checks the audit entry of the emergency promote that
// started job id: the tick, the time the panel received the master's last
// report and the red rows it skipped (keys only).
func (e *e2ePromoteTopology) wantEmergencyAudit(t *testing.T, id string) {
	t.Helper()
	entries, err := e.p.Store.ListAudit(0, time.Time{}, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range entries {
		if a.Action != "promote" || !strings.Contains(a.DetailJSON, id) {
			continue
		}
		var d struct {
			OldMasterDead    bool      `json:"old_master_dead"`
			MasterLastReport *string   `json:"master_last_report"`
			ReportReceived   *string   `json:"master_report_received"`
			SkippedRed       *[]string `json:"skipped_red"`
		}
		if err := json.Unmarshal([]byte(a.DetailJSON), &d); err != nil {
			t.Fatal(err)
		}
		if !d.OldMasterDead || d.MasterLastReport == nil || d.ReportReceived == nil || d.SkippedRed == nil {
			t.Fatalf("emergency promote audit = %s", a.DetailJSON)
		}
		for name, v := range map[string]string{"master_last_report": *d.MasterLastReport,
			"master_report_received": *d.ReportReceived} {
			if v != "" {
				if _, err := time.Parse(time.RFC3339, v); err != nil {
					t.Fatalf("%s %q: %v", name, v, err)
				}
			}
		}
		return
	}
	t.Fatalf("no audit entry of the emergency promote %s", id)
}

// leftoverCheck runs "Periksa data tertinggal" on the quarantined old
// master over the UI and returns the stored result and the server page.
func (e *e2ePromoteTopology) leftoverCheck(t *testing.T, old *e2eNode) (orchestrator.LeftoverCheck, string) {
	t.Helper()
	id := e.ui.postJob(serverPath(old.srv())+"/leftover", nil)
	if job := waitJob(t, e.p, id, e2eWait, nil); job.Status != store.JobSucceeded {
		t.Fatalf("leftover check ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, e.p, id))
	}
	prom, err := e.p.Store.PromotionByOldMaster(old.srv())
	if err != nil {
		t.Fatal(err)
	}
	c, ok := orchestrator.LeftoverOf(prom)
	if !ok {
		t.Fatalf("no leftover check stored after the job: %+v", prom)
	}
	return c, e.ui.get(serverPath(old.srv()))
}

// confirmCutover presses "Sudah saya alihkan" on the new master's cutover
// screen; the cutover is no longer pending.
func (e *e2ePromoteTopology) confirmCutover(t *testing.T, newMaster *e2eNode) {
	t.Helper()
	path := fmt.Sprintf("/masters/%d", newMaster.srv())
	if loc := e.ui.postRedirect(path+"/cutover/done", nil); loc != path+"?pesan=dialihkan" {
		t.Fatalf("cutover/done redirected to %q", loc)
	}
	if topo, err := e.p.Store.GetTopologyByMaster(newMaster.srv()); err != nil || topo.CutoverPending {
		t.Fatalf("topology after Sudah saya alihkan = %+v, %v; want no cutover pending", topo, err)
	}
}

// rebuildOldMaster runs "Bangun ulang sebagai replika" of old right after
// the promote, with no "Segarkan": the promote's swap step re-read the new
// master's inventory, so the form offers its databases. old then follows
// the new master as a replica. The load runs with read-only lifted (the
// quarantine guard defers to it) and old is read-only again afterwards.
// accept: connections remain on old, the form asks for their
// acknowledgement and the user ticks it.
func (e *e2ePromoteTopology) rebuildOldMaster(t *testing.T, newMaster, old *e2eNode, row int, accept bool) {
	t.Helper()
	// The old master refuses to become a replica while replicas read its
	// binlog. After a planned promote the old replicas' dump threads on it
	// end only at their next heartbeat (nothing is written to a quarantined
	// server), a moment a user taking the screens at a human pace never
	// sees; the test waits for them like that user.
	start := time.Now()
	waitForWithin(t, 2*time.Minute, "no replica reading the old master's binlog", func() bool {
		var n int
		return old.db.QueryRow("SELECT COUNT(*) FROM performance_schema.threads WHERE PROCESSLIST_COMMAND LIKE 'Binlog Dump%'").
			Scan(&n) == nil && n == 0
	})
	if d := time.Since(start); d > time.Second {
		t.Logf("waited %s for the old replicas' dump threads on %s to end", d.Round(time.Second), old.name)
	}
	e.createReplica(t, newMaster, old, true, accept)
	if srv, err := e.p.Store.GetServer(old.srv()); err != nil || srv.Role != store.RoleReplica {
		t.Fatalf("old master after the rebuild = %+v, %v; want a replica", srv, err)
	}
	if role, src := readPin(t, old.agent.dir, mysql.RoleFile), readPin(t, old.agent.dir, mysql.SourceFile); role != "replica" ||
		src != newMaster.addr() {
		t.Fatalf("old master's pins after the rebuild = %q, %q; want replica, %s", role, src, newMaster.addr())
	}
	if v := globalVar(t, old.db, "super_read_only"); v != "ON" {
		t.Fatalf("super_read_only on the rebuilt old master = %s", v)
	}
	if want := fmt.Sprintf(`msg="role pinned" agent=%s role=replica`, old.agent.name); !strings.Contains(e.logs.String(), want) {
		t.Fatalf("the agent log of %s does not show %s", old.name, want)
	}
	execSQL(t, newMaster.db, fmt.Sprintf("INSERT INTO a.t VALUES (%d, 'setelah-bangun-ulang')", row))
	waitRow(t, old.db, "a", row, "setelah-bangun-ulang")
	// The load was observable: read-only lifted for it on old (D3), and
	// back on above. The guard's deferral shows only when one of its ticks
	// lands inside the load.
	logs := e.logs.String()
	if want := fmt.Sprintf(`msg="read_only lifted for the load" agent=%s`, old.agent.name); !strings.Contains(logs, want) {
		t.Fatalf("the agent log of %s does not show %s", old.name, want)
	}
	if strings.Contains(logs, fmt.Sprintf(`msg="quarantine guard deferring: a rebuild load from the pinned source is running" agent=%s`, old.agent.name)) {
		t.Logf("the quarantine guard of %s deferred to the load", old.name)
	}
	t.Logf("old master rebuilt as a replica of %s in %s", newMaster.name, time.Since(start).Round(time.Second))
}

// wantPromoted checks the swap after a promotion of newMaster: it is the
// topology's master at its address, writable and pinned master, with old
// as the topology's old master, quarantined in the panel and pinned
// quarantined (the old master's MySQL may be down: wantQuarantined checks
// it); other follows newMaster.
func (e *e2ePromoteTopology) wantPromoted(t *testing.T, newMaster, old, other *e2eNode, row int) {
	t.Helper()
	topo, err := e.p.Store.GetTopologyByMaster(newMaster.srv())
	if err != nil {
		t.Fatalf("topology of the new master: %v", err)
	}
	if topo.SourceHost != newMaster.host || topo.SourcePort != newMaster.inst.Port || topo.OldMasterServerID != old.srv() ||
		!topo.CutoverPending {
		t.Fatalf("topology after promote = %+v; want source %s, old master %d, cutover pending", topo, newMaster.addr(), old.srv())
	}
	for _, v := range []string{"super_read_only", "read_only"} {
		if got := globalVar(t, newMaster.db, v); got != "OFF" {
			t.Fatalf("%s on the new master = %s, want OFF", v, got)
		}
	}
	if role := readPin(t, newMaster.agent.dir, mysql.RoleFile); role != "master" {
		t.Fatalf("new master's role pin = %q", role)
	}
	if role, src := readPin(t, old.agent.dir, mysql.RoleFile), readPin(t, old.agent.dir, mysql.SourceFile); role != "quarantined" ||
		src != newMaster.addr() {
		t.Fatalf("old master's pins = %q, %q; want quarantined, %s", role, src, newMaster.addr())
	}
	if srv, err := e.p.Store.GetServer(old.srv()); err != nil || srv.Role != store.RoleQuarantined {
		t.Fatalf("old master in the panel = %+v, %v; want quarantined", srv, err)
	}
	// The other replica follows the new master.
	execSQL(t, newMaster.db, fmt.Sprintf("INSERT INTO a.t VALUES (%d, 'di-master-baru')", row))
	waitRow(t, other.db, "a", row, "di-master-baru")
	if rep, err := e.p.Store.GetReplicaByServer(other.srv()); err != nil || rep.State != store.ReplicaReady {
		t.Fatalf("other replica after promote = %+v, %v; want ready", rep, err)
	}
	if src := readPin(t, other.agent.dir, mysql.SourceFile); src != newMaster.addr() {
		t.Fatalf("other replica's source pin = %q, want %s", src, newMaster.addr())
	}
	if _, err := e.p.Store.GetReplicaByServer(newMaster.srv()); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the new master still has a replica row: %v", err)
	}
}

// wantQuarantined checks the running old master: super_read_only on, a
// write refused, and the monitored status of a quarantined old master.
func (e *e2ePromoteTopology) wantQuarantined(t *testing.T, old *e2eNode) {
	t.Helper()
	waitVar(t, old.db, "super_read_only", "ON")
	waitStatus(t, e.p, old.srv(), healthmon.StatusQuarantined)
	if _, err := old.db.Exec("INSERT INTO a.t VALUES (999, 'tidak-boleh')"); err == nil || !strings.Contains(err.Error(), "1290") {
		t.Fatalf("a write to the quarantined old master = %v, want refused (1290, super-read-only)", err)
	}
}

// wantPromoteMessage waits for the Telegram summary of the promotion
// naming the new master's address.
func (e *e2ePromoteTopology) wantPromoteMessage(t *testing.T, since int, newMaster *e2eNode) string {
	t.Helper()
	want := "Alamat master baru: " + newMaster.addr() + "."
	var msg string
	waitForWithin(t, e2eWait, "the Telegram promote summary with "+newMaster.addr(), func() bool {
		got := containing(e.tg.since(since), want)
		if len(got) > 0 {
			msg = got[0]
		}
		return msg != ""
	})
	if !strings.Contains(msg, newMaster.name+" kini master") {
		t.Fatalf("promote message does not name the new master:\n%s", msg)
	}
	return msg
}

var tagRe = regexp.MustCompile(`<[^>]*>|\s+`)

// textOf is an HTML fragment as one line of text.
func textOf(html string) string { return strings.TrimSpace(tagRe.ReplaceAllString(html, " ")) }

// jobTook is how long a finished job ran.
func jobTook(j store.Job) time.Duration {
	if j.StartedAt == nil || j.FinishedAt == nil {
		return 0
	}
	return j.FinishedAt.Sub(*j.StartedAt).Round(time.Millisecond)
}

// shown is form plus the approval field of the job page's approve form
// (what the page shows), as a browser posts it.
func (u *uiClient) shown(page string, form url.Values) url.Values {
	u.t.Helper()
	const field = `name="approval" value="`
	_, rest, ok := strings.Cut(page, field)
	value, _, closed := strings.Cut(rest, `"`)
	if !ok || !closed {
		u.t.Fatalf("job page has no approval field:\n%s", textOf(page))
	}
	form.Set("approval", value)
	return form
}
