//go:build e2e_browser

package panel

import (
	"bufio"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	healthmon "github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// routerFile is the UI router, whose handle("METHOD /pattern", ...) calls
// are the panel's routes (internal/panel/web/router.go).
const routerFile = "web/router.go"

// routerPatterns reads every pattern the UI router registers: the string
// literal first argument of each handle(...) call in routerFile. Parsing
// the router (not a copied list) makes a route added later part of the
// tour, or a failure of it.
func routerPatterns(t *testing.T) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), routerFile, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		if id, ok := call.Fun.(*ast.Ident); !ok || id.Name != "handle" {
			return true
		}
		lit, ok := call.Args[0].(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			t.Fatalf("%s: a handle call whose pattern is not a string literal", routerFile)
		}
		p, err := strconv.Unquote(lit.Value)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
		return true
	})
	if !slices.Contains(out, "GET /login") || !slices.Contains(out, "GET /{$}") {
		t.Fatalf("%s: the routes read do not look like the router's: %q", routerFile, out)
	}
	return out
}

// tourSkipped are the GET routes the tour does not open as a page, with
// why. Every other GET route of the router must be toured.
var tourSkipped = map[string]string{
	"GET /static/":                      "the stylesheets, scripts, fonts and images every page loads (each page's loads are checked); not a page",
	"GET /events":                       "the event stream each page opens (connect-src); a navigation to it never ends",
	"GET /servers/{id}/salvage/{name}":  "a file download, and no server in this topology holds a salvage file",
	"GET /sertifikat/dbpanel-panel.crt": "a file download (the panel's CA certificate), not a page",
}

// Dialogs and confirmation actions in the templates.
var (
	dialogTagRe     = regexp.MustCompile(`<dialog\b[^>]*>`)
	dialogIDRe      = regexp.MustCompile(`\bid="([^"]+)"`)
	xDataRe         = regexp.MustCompile(`x-data="(\w+)"`)
	confirmActionRe = regexp.MustCompile(`data-confirm-action="([a-z_]+)`)
)

// templateDialogs reads the dialogs of the templates (keyed as the tour
// keys them: the id, or "x-data:" and the component around an unnamed
// one, taken as the last x-data before it in its file) and the names of
// the confirmation actions (data-confirm-action, before any ":").
func templateDialogs(t *testing.T) (dialogs, actions []string) {
	t.Helper()
	files, err := filepath.Glob("../../web/templates/*.html")
	if err != nil || len(files) == 0 {
		t.Fatalf("templates: %v (%d files)", err, len(files))
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		for _, loc := range dialogTagRe.FindAllStringIndex(s, -1) {
			tag := s[loc[0]:loc[1]]
			key := ""
			if m := dialogIDRe.FindStringSubmatch(tag); m != nil {
				key = m[1]
			} else if ms := xDataRe.FindAllStringSubmatch(s[:loc[0]], -1); len(ms) > 0 {
				key = "x-data:" + ms[len(ms)-1][1]
			} else {
				t.Fatalf("%s: a dialog with no id and no component around it: %s", f, tag)
			}
			if !slices.Contains(dialogs, key) {
				dialogs = append(dialogs, key)
			}
		}
		for _, m := range confirmActionRe.FindAllStringSubmatch(s, -1) {
			if !slices.Contains(actions, m[1]) {
				actions = append(actions, m[1])
			}
		}
	}
	slices.Sort(dialogs)
	slices.Sort(actions)
	return dialogs, actions
}

// tourNotOpened are the dialogs and confirmation actions of the templates
// that the tour's states do not offer, with why. Every other one must be
// opened.
var tourNotOpened = map[string]string{
	"salvage_download": "needs a salvage file on a server; none in this topology",
	"salvage_delete":   "needs a salvage file on a server; none in this topology",
	"cert_revert":      "offered only while the panel serves an uploaded certificate; the test panel serves its own",
}

// tourEntry is one page of a round, as scripts/e2e_browser_csp.js takes it.
type tourEntry struct {
	Path    string `json:"path"`
	Pattern string `json:"pattern"`
	Expect  int    `json:"expect,omitempty"`
}

// tourRound is what the script answers for one command.
type tourRound struct {
	Visited []struct {
		Path, Pattern, URL, CSP, Type string
		Status                        int
	} `json:"visited"`
	Opened []struct {
		Key, Page, Text string
	} `json:"opened"`
	NotOpened []struct {
		Key, Why, Page string
	} `json:"notOpened"`
	Problems []string `json:"problems"`
}

// cspTour drives scripts/e2e_browser_csp.js.
type cspTour struct {
	t      *testing.T
	in     io.WriteCloser
	out    *bufio.Scanner
	rounds []tourRound
}

// send gives the script one command and returns its answer.
func (c *cspTour) send(name string, cmd any) tourRound {
	c.t.Helper()
	b, err := json.Marshal(cmd)
	if err != nil {
		c.t.Fatal(err)
	}
	if _, err := fmt.Fprintf(c.in, "%s\n", b); err != nil {
		c.t.Fatalf("%s: %v", name, err)
	}
	for c.out.Scan() {
		line := c.out.Text()
		if rest, ok := strings.CutPrefix(line, "SELESAI "); ok {
			var r tourRound
			if err := json.Unmarshal([]byte(rest), &r); err != nil {
				c.t.Fatalf("%s: answer %q: %v", name, rest, err)
			}
			c.rounds = append(c.rounds, r)
			c.t.Logf("round %s: %d pages, %d dialogs opened, %d problems", name, len(r.Visited), len(r.Opened), len(r.Problems))
			for _, o := range r.Opened {
				c.t.Logf("  opened %s on %s %q", o.Key, o.Page, o.Text)
			}
			for _, n := range r.NotOpened {
				c.t.Logf("  not opened %s on %s: %s", n.Key, n.Page, n.Why)
			}
			for _, p := range r.Problems {
				c.t.Errorf("round %s: %s", name, p)
			}
			return r
		}
		c.t.Logf("script: %s", line)
	}
	c.t.Fatalf("%s: the script ended without an answer: %v", name, c.out.Err())
	return tourRound{}
}

// TestE2EBrowserCSPTour (spec 5.8, 5.13) tours every page of the panel in
// Chromium under its Content-Security-Policy, with scripts/e2e_browser_csp.js:
// the public pages, then, logged in, every GET route of the UI router
// (routerPatterns) but the few in tourSkipped, in the states that offer
// every dialog: a master, two replicas and a fourth server (connected,
// then a replica of two of three databases, then detached); replika-b
// stopped, unlocked and with a repair token out; the master with read_only
// stored, then locked; replika-a's link recorded unverified; after a
// planned promote with the cutover pending; the old master's rebuild form
// approved by root, the rebuild waiting for Setujui, then failed at its
// copy. Early in the tour, a promote of replika-b
// that went silent shows its box (Batalkan promote, Teruskan promote) and is
// canceled; the planned promote is canceled with a transaction of the
// candidate's own, shows its box (Buka master, Teruskan promote) and is
// continued. A securitypolicyviolation, a console error, a script error or an
// unexpected error answer on any page fails it, as does a page without
// the CSP header or under another one. On each page it opens every
// dialog and every password confirmation dialog once: each dialog and
// confirmation action of the templates (templateDialogs) must be opened,
// or be listed in tourNotOpened. Not part of go test:
//
//	go test -tags e2e_browser -run TestE2EBrowserCSPTour ./internal/panel/
//
// It needs mysqld, Node with the playwright package and its Chromium.
func TestE2EBrowserCSPTour(t *testing.T) {
	skipWithoutE2E(t)
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	if err := exec.Command("node", "-e", `require("playwright")`).Run(); err != nil {
		t.Skip("the playwright package is not installed for node")
	}
	patterns := routerPatterns(t)
	tmplDialogs, tmplActions := templateDialogs(t)
	// The stage hook of the "sent box" stage below: armed there, it kills
	// replika-b's mysqld the moment a promote opens its writes.
	var e *e2ePromoteTopology
	hook := installStageHook(t, "after-open", func() {
		if err := killMySQLNow(e.rb.inst); err != nil {
			t.Errorf("kill the candidate's mysqld: %v", err)
		}
	})
	e = startE2EPromoteTopology(t)
	p, ui, m, ra, rb := e.p, e.ui, e.master, e.ra, e.rb
	start := time.Now()

	cmd := exec.Command("node", "../../scripts/e2e_browser_csp.js")
	cmd.Env = append(noProxyEnv(), "BASE="+ui.base, "PASSWORD="+ui.password)
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := false
	t.Cleanup(func() {
		if !ended {
			stdin.Close()
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	c := &cspTour{t: t, in: stdin, out: bufio.NewScanner(stdout)}
	c.out.Buffer(make([]byte, 1<<20), 16<<20)
	if !c.out.Scan() || c.out.Text() != "SIAP" {
		t.Fatalf("the script did not start: %q %v", c.out.Text(), c.out.Err())
	}

	id := func(n int64) string { return strconv.FormatInt(n, 10) }
	entry := func(pattern, path string) tourEntry { return tourEntry{Path: path, Pattern: pattern} }
	// serverPages are the pages of server n; the connections fragment
	// only for a server the cutover screen shows (cutoverMember).
	serverPages := func(n int64, cutoverMember bool) []tourEntry {
		out := []tourEntry{
			entry("GET /servers/{id}", "/servers/"+id(n)),
			entry("GET /servers/{id}/status-fragment", "/servers/"+id(n)+"/status-fragment"),
		}
		if cutoverMember {
			out = append(out, entry("GET /servers/{id}/connections-fragment", "/servers/"+id(n)+"/connections-fragment"))
		}
		return out
	}
	masterPages := func(n int64) []tourEntry {
		return []tourEntry{
			entry("GET /masters/{id}", "/masters/"+id(n)),
			entry("GET /masters/{id}/promote", "/masters/"+id(n)+"/promote"),
			entry("GET /masters/{id}/replicas/new", "/masters/"+id(n)+"/replicas/new"),
		}
	}
	jobPages := func(ids ...string) []tourEntry {
		var out []tourEntry
		for _, j := range ids {
			// The log's poll asks for the lines after an id.
			out = append(out, entry("GET /jobs/{id}", "/jobs/"+j), entry("GET /jobs/{id}/log", "/jobs/"+j+"/log?after=0"),
				entry("GET /jobs/{id}/state", "/jobs/"+j+"/state"))
		}
		return out
	}
	generalPages := []tourEntry{
		entry("GET /{$}", "/"),
		entry("GET /servers", "/servers"),
		entry("GET /servers/new", "/servers/new"),
		entry("GET /replikasi", "/replikasi"),
		entry("GET /jobs", "/jobs"),
		entry("GET /alerts", "/alerts"),
		entry("GET /alerts/count", "/alerts/count"),
		entry("GET /settings", "/settings"),
		entry("GET /audit", "/audit"),
		entry("GET /panduan", "/panduan"),
		// The error page, under the same header.
		{Path: "/servers/999999", Pattern: "GET /servers/{id}", Expect: http.StatusNotFound},
	}
	allJobs := func() []string {
		jobs, err := p.Store.ListJobs(100)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, j := range jobs {
			out = append(out, j.ID)
		}
		return out
	}

	// Public pages, before the login.
	c.send("public", map[string]any{"tour": []tourEntry{
		entry("GET /login", "/login"),
		entry("GET /sertifikat", "/sertifikat"),
	}})
	c.send("login", map[string]any{"login": true})

	// Stage "sent box" (Batalkan promote, Teruskan promote): a planned
	// promote of replika-b opens it, its mysqld dies, the job ends partial;
	// root opens the old master, replika-b's mysqld comes back writable and
	// Ulangi shows the box (as TestE2ESilentContinuationStopsAndAsks). The
	// tour sees the box, then Batalkan promote ends it and Start replika
	// brings replika-b back as a replica of the master.
	e.waitReplicasSeen(t)
	hook.armed.Store(true)
	sentID, _ := e.startPromote(t, rb, proto.PromotePlanned, nil)
	sentJob := waitEnded(t, p, sentID)
	hook.armed.Store(false)
	if !hook.fired.Load() || sentJob.Status != store.JobPartial {
		t.Fatalf("promote ended %s: %s (hook fired %v)\n%s", sentJob.Status, sentJob.Error, hook.fired.Load(), jobLogText(t, p, sentID))
	}
	runCLI(t, m, 0, "unlock-master", "--ya")
	execSQL(t, m.db, "INSERT INTO a.t VALUES (20, 'tulis-master')")
	restartMySQL(t, rb.inst)
	waitForWithin(t, e2eWait, "the candidate reads writable", func() bool {
		var ro string
		return rb.db.QueryRow(globalVarQuery, "read_only").Scan(&ro) == nil && ro == "OFF"
	})
	time.Sleep(sentBoxFresh)
	if status, body := ui.post("/jobs/"+sentID+"/retry", url.Values{"backup_ack": {"1"},
		"confirm_token": {ui.confirmToken(web.ActJobRetry+":"+sentID, "job", sentJob.ServerID)}}); status != http.StatusConflict {
		t.Fatalf("Ulangi with both servers writable = %d, want 409 and the box:\n%s", status, pageText(body))
	}
	if got := offeredButtons(ui.get("/jobs/" + sentID)); !slices.Contains(got, "Batalkan promote") || !slices.Contains(got, "Teruskan promote") {
		t.Fatalf("the box offers %q, want Batalkan promote and Teruskan promote", got)
	}
	c.send("sent box", map[string]any{"tour": jobPages(sentID)})
	if status, body := e.postCancelSent(t, sentJob, sentID); status != http.StatusSeeOther {
		t.Fatalf("Batalkan promote = %d:\n%s", status, pageText(body))
	}
	waitStatus(t, p, rb.srv(), healthmon.StatusHeld)
	rbStartPath := "/replicas/" + strconv.FormatInt(rb.srv(), 10)
	if loc := ui.postRedirect(rbStartPath+"/start", nil); loc != rbStartPath+"?pesan=tahan-dilepas" {
		t.Fatalf("Start replika of %s redirected to %q", rb.name, loc)
	}
	waitStatus(t, p, rb.srv(), healthmon.StatusSynced)

	// A fourth server, connected and nothing yet (Siapkan sebagai master).
	cad := &e2eNode{name: "cadangan", host: testmysql.HostIP(t),
		inst: testmysql.Start(t, testmysql.Options{BindHostIP: true})}
	cad.db = openInstance(t, cad.inst)
	cad.agent = pairE2EAgent(t, p, cad.name, cad.inst, e.logs)
	cad.agent.start(t)
	e.connectRoot(t, cad)

	// Round "fresh": the healthy topology (Promote), the new server.
	c.send("fresh", map[string]any{"tour": append([]tourEntry{
		entry("GET /masters/{id}/promote", "/masters/"+id(m.srv())+"/promote")},
		serverPages(cad.srv(), false)...)})

	// Round "servers": the fourth server a replica of databases a and b
	// of a, b and c (Lepas database); replika-b stopped, unlocked
	// (Start replika, Kunci kembali) and with a repair token out (Buat
	// token baru); the master with read_only stored (Perbaiki pengaturan
	// tersimpan).
	execSQL(t, m.db, "CREATE DATABASE b", "CREATE TABLE b.t (id INT PRIMARY KEY)",
		"CREATE DATABASE c", "CREATE TABLE c.t (id INT PRIMARY KEY)")
	// Segarkan: the master's inventory lists them.
	if loc := ui.postRedirect(serverPath(m.srv())+"/mysql/refresh", nil); !strings.HasPrefix(loc, serverPath(m.srv())) {
		t.Fatalf("Segarkan of %s redirected to %q", m.name, loc)
	}
	takeHealthReports(t, p, m.srv(), 1)
	createID := ui.createReplica(m.srv(), url.Values{
		"target": {id(cad.srv())}, "databases": {"a", "b"}, "confirm_wipe": {"1"}})
	if job := waitJob(t, p, createID, e2eCreateTimeout, nil); job.Status != store.JobSucceeded {
		t.Fatalf("create_replica of %s ended %s: %s\n%s", cad.name, job.Status, job.Error, jobLogText(t, p, createID))
	}
	rbPath := "/replicas/" + id(rb.srv())
	if loc := ui.postRedirect(rbPath+"/stop", url.Values{
		"confirm_token": {ui.confirmToken(web.ActStopReplica, "replica", rb.srv())}}); loc != rbPath+"?pesan=dihentikan" {
		t.Fatalf("stop of %s redirected to %q", rb.name, loc)
	}
	if status, body := ui.post(serverPath(rb.srv())+"/token", url.Values{
		"confirm_token": {ui.confirmToken(web.ActRepairToken, "server", rb.srv())}}); status != http.StatusOK {
		t.Fatalf("Pasang ulang agent of %s = %d:\n%s", rb.name, status, pageText(body))
	}
	execSQL(t, rb.db, "SET GLOBAL super_read_only = OFF")
	execSQL(t, m.db, "SET PERSIST_ONLY read_only = ON")
	waitForWithin(t, e2eWait, rb.name+" shown unlocked and the master's stored read_only", func() bool {
		vb, okb := p.Monitor.View(rb.srv())
		vm, okm := p.Monitor.View(m.srv())
		return okb && vb.Status.LockLost && okm && vm.Snap != nil && vm.Snap.RestartReadOnly
	})
	var round1 []tourEntry
	round1 = append(round1, generalPages...)
	round1 = append(round1, serverPages(m.srv(), true)...)
	for _, n := range []*e2eNode{ra, rb, cad} {
		round1 = append(round1, serverPages(n.srv(), false)...)
	}
	round1 = append(round1, masterPages(m.srv())...)
	round1 = append(round1, entry("GET /masters/{id}/cutover", "/masters/"+id(m.srv())+"/cutover"))
	for _, n := range []*e2eNode{ra, rb, cad} {
		round1 = append(round1, entry("GET /replicas/{id}", "/replicas/"+id(n.srv())))
	}
	round1 = append(round1, entry("GET /replicas/{id}/databases", "/replicas/"+id(cad.srv())+"/databases"))
	round1 = append(round1, jobPages(allJobs()...)...)
	c.send("servers", map[string]any{"tour": round1})

	// Round "unverified": replika-a's link without certificate
	// verification, as a panel before TLS verification left it: the master
	// page marks it and the replica page offers the repair. A round of its own: while it lasts the
	// gate refuses what the other rounds open (Resync ulang, Tambah
	// database).
	// The link itself, not only the panel's record of it: the record follows
	// every live report (tls_verified), so a forced one is soon undone.
	setVerify := func(on int) {
		execSQL(t, ra.db, "STOP REPLICA",
			fmt.Sprintf("CHANGE REPLICATION SOURCE TO SOURCE_SSL_VERIFY_SERVER_CERT = %d", on), "START REPLICA")
	}
	verified := func() bool {
		rep, err := p.Store.GetReplicaByServer(ra.srv())
		if err != nil {
			t.Fatal(err)
		}
		return rep.TLSVerified
	}
	setVerify(0)
	waitForWithin(t, e2eWait, ra.name+" unverified", func() bool { return !verified() })
	c.send("unverified", map[string]any{"tour": []tourEntry{entry("GET /masters/{id}", "/masters/"+id(m.srv())),
		entry("GET /replicas/{id}", "/replicas/"+id(ra.srv()))}})
	setVerify(1)
	waitForWithin(t, e2eWait, ra.name+" verified again", verified)

	// Round "master locked" (Buka kunci master).
	execSQL(t, m.db, "SET GLOBAL read_only = ON")
	waitStatus(t, p, m.srv(), healthmon.StatusLocked)
	c.send("master locked", map[string]any{"tour": []tourEntry{
		entry("GET /masters/{id}", "/masters/"+id(m.srv())),
		entry("GET /servers/{id}", "/servers/"+id(m.srv())),
		entry("GET /{$}", "/"),
	}})

	// Back to a topology a planned promote takes: the master open,
	// replika-b locked and running, replika-a verified, the fourth server
	// detached.
	mPath := "/masters/" + id(m.srv())
	if loc := ui.postRedirect(mPath+"/unlock", url.Values{"confirm_name": {m.name},
		"confirm_token": {ui.confirmToken(web.ActUnlockMaster, "master", m.srv())}}); loc != mPath+"?pesan=kunci-dibuka" {
		t.Fatalf("Buka kunci master redirected to %q", loc)
	}
	wantMasterOpen(t, m.name, m.db)
	if loc := ui.postRedirect(rbPath+"/relock", nil); loc != rbPath+"?pesan=dikunci" {
		t.Fatalf("relock of %s redirected to %q", rb.name, loc)
	}
	if loc := ui.postRedirect(rbPath+"/start", nil); loc != rbPath+"?pesan=dijalankan" {
		t.Fatalf("start of %s redirected to %q", rb.name, loc)
	}
	cadPath := "/replicas/" + id(cad.srv())
	if status, body := ui.post(cadPath+"/detach", url.Values{"confirm_name": {cad.name},
		"confirm_token": {ui.confirmToken(web.ActDetach, "replica", cad.srv())}}); status != http.StatusSeeOther {
		t.Fatalf("Lepas replika of %s = %d:\n%s", cad.name, status, pageText(body))
	}
	waitStatus(t, p, m.srv(), healthmon.StatusHealthy)
	waitStatus(t, p, rb.srv(), healthmon.StatusSynced)

	// Round "promoted": after a planned promote to replika-a, its cutover
	// pending (Sudah saya alihkan), the old master quarantined.
	// The promote takes the road of TestE2EContinuePromoteWithCandidateWrites:
	// it is canceled while the candidate holds a transaction of its own, the
	// job page shows the box (Buka master, Teruskan promote: the tour opens
	// both), and Teruskan promote finishes it.
	promoteJob, promoteID := reachUnsentBox(t, e)
	c.send("unsent box", map[string]any{"tour": jobPages(promoteID)})
	if loc := continuePromote(t, e, promoteJob, promoteID); !strings.HasPrefix(loc, "/jobs/"+promoteID) {
		t.Fatalf("continue-promote redirected to %q", loc)
	}
	if job := waitJob(t, p, promoteID, e2ePromoteTimeout, nil); job.Status != store.JobSucceeded {
		t.Fatalf("promote ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, p, promoteID))
	}
	e.wantQuarantined(t, m)
	// The new master's Buat replika form is judged from its report: until
	// the first one after the promote it still says pinned replica.
	waitForWithin(t, e2eWait, ra.name+" reported pinned master", func() bool {
		v, ok := p.Monitor.View(ra.srv())
		return ok && v.Snap != nil && v.Snap.RolePin == store.RoleMaster
	})
	var round3 []tourEntry
	round3 = append(round3, generalPages...)
	for _, n := range []*e2eNode{m, ra, rb} {
		round3 = append(round3, serverPages(n.srv(), true)...)
	}
	round3 = append(round3, masterPages(ra.srv())...)
	round3 = append(round3, entry("GET /masters/{id}/cutover", "/masters/"+id(ra.srv())+"/cutover"))
	round3 = append(round3, entry("GET /replicas/{id}", "/replicas/"+id(rb.srv())))
	round3 = append(round3, jobPages(promoteID)...)
	c.send("promoted", map[string]any{"tour": round3})
	e.confirmCutover(t, ra)

	// Round "rebuild form": root approved the rebuild of the old master
	// (Bangun ulang sebagai replika). A 64 KiB row on the new master and
	// a 16 KiB packet limit stored on the old one make its copy fail
	// later (as in TestE2ERebuildFailedThenRetryWaitsForApproval).
	execSQL(t, ra.db, "CREATE TABLE a.big (id INT PRIMARY KEY, b LONGBLOB)",
		"INSERT INTO a.big VALUES (1, REPEAT('x', 65536))")
	execSQL(t, m.db, "SET PERSIST max_allowed_packet = 16384")
	waitNoBinlogReaders(t, m)
	e.approveRebuild(t, ra, m)
	c.send("rebuild form", map[string]any{"tour": []tourEntry{entry("GET /masters/{id}/replicas/new",
		fmt.Sprintf("/masters/%d/replicas/new?bangun-ulang=%d", ra.srv(), m.srv()))}})

	// Round "rebuild waiting": the rebuild waits for Setujui (its dialog,
	// the drop list and the backup tick).
	_, vals := e.replicaForm(t, ra, m, true)
	rebuildID := ui.postJob(fmt.Sprintf("/masters/%d/replicas", ra.srv()), vals)
	waitForWithin(t, e2eCreateTimeout, "the rebuild waiting for Setujui", func() bool {
		j, _, err := p.Store.GetJob(rebuildID)
		if err != nil {
			t.Fatal(err)
		}
		if j.Status == store.JobFailed || j.Status == store.JobSucceeded || j.Status == store.JobCanceled {
			t.Fatalf("rebuild ended %s before its Setujui: %s\n%s", j.Status, j.Error, jobLogText(t, p, rebuildID))
		}
		return j.Status == store.JobWaiting
	})
	c.send("rebuild waiting", map[string]any{"tour": append(jobPages(rebuildID),
		entry("GET /servers/{id}", "/servers/"+id(m.srv())), entry("GET /{$}", "/"))})

	// Round "rebuild failed": Setujui; the copy fails at Salin data (a job
	// that drops data: Ulangi opens its dialog after retry/prepare).
	approve := func(j store.Job) bool {
		ui.approveJobAck(j, true, rebuildApproveTick(t, j))
		return true
	}
	if job := waitJob(t, p, rebuildID, e2eCreateTimeout, approve); job.Status != store.JobFailed {
		t.Fatalf("rebuild with a row over the packet limit ended %s: %s\n%s", job.Status, job.Error,
			jobLogText(t, p, rebuildID))
	}
	c.send("rebuild failed", map[string]any{"tour": append(jobPages(rebuildID),
		entry("GET /servers/{id}", "/servers/"+id(m.srv())), entry("GET /jobs", "/jobs"))})

	if _, err := fmt.Fprintf(stdin, "%s\n", `{"end": true}`); err != nil {
		t.Fatal(err)
	}
	stdin.Close()
	for c.out.Scan() {
		t.Logf("script: %s", c.out.Text())
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("browser tour: %v", err)
	}
	ended = true

	// Every GET route toured (or skipped with a reason), every page under
	// the same CSP header.
	visited := map[string]bool{}
	var header string
	for _, r := range c.rounds {
		for _, v := range r.Visited {
			if v.Status < http.StatusBadRequest {
				visited[v.Pattern] = true
			}
			if v.CSP == "(after a post)" {
				continue
			}
			if header == "" {
				header = v.CSP
			} else if v.CSP != header {
				t.Errorf("%s served CSP %q, other pages %q", v.Path, v.CSP, header)
			}
		}
	}
	if !strings.HasPrefix(header, "default-src 'none';") {
		t.Errorf("the pages' CSP is %q, want default-src 'none' first", header)
	}
	var posts []string
	for _, pat := range patterns {
		method, _, _ := strings.Cut(pat, " ")
		if method != http.MethodGet {
			posts = append(posts, pat)
			continue
		}
		if why, ok := tourSkipped[pat]; ok {
			t.Logf("route %s not toured: %s", pat, why)
			continue
		}
		if !visited[pat] {
			t.Errorf("route %s was not toured (add it to the tour, or to tourSkipped with why)", pat)
		}
	}
	t.Logf("%d routes; %d POST routes are not pages (their dialogs are opened instead): %s", len(patterns), len(posts),
		strings.Join(posts, ", "))
	for pat := range tourSkipped {
		if !slices.Contains(patterns, pat) {
			t.Errorf("tourSkipped names %s, which the router does not register", pat)
		}
	}

	// Every dialog and confirmation action of the templates opened.
	opened := map[string]bool{}
	for _, r := range c.rounds {
		for _, o := range r.Opened {
			opened[o.Key] = true
			if action, _, ok := strings.Cut(o.Key, "@"); ok {
				opened[action] = true
			}
		}
	}
	for _, k := range append(slices.Clone(tmplDialogs), tmplActions...) {
		why, skip := tourNotOpened[k]
		switch {
		case skip && opened[k]:
			t.Errorf("%s is in tourNotOpened (%s) but the tour opened it", k, why)
		case skip:
			t.Logf("not opened: %s: %s", k, why)
		case !opened[k]:
			var seen []string
			for _, r := range c.rounds {
				for _, n := range r.NotOpened {
					if n.Key == k || strings.HasPrefix(n.Key, k+"@") {
						seen = append(seen, fmt.Sprintf("%s on %s (%s)", n.Key, n.Page, n.Why))
					}
				}
			}
			t.Errorf("dialog or confirmation %s was never opened; seen: %q", k, seen)
		}
	}
	var keys []string
	for k := range opened {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	t.Logf("opened: %s", strings.Join(keys, ", "))
	t.Logf("tour took %s after the topology was ready", time.Since(start).Round(time.Second))
}
