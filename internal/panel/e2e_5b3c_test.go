package panel

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	healthmon "github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/redact"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Operator texts of the promote lock marker (plan 5b-3c, spec section 9) the
// end-to-end tests look for, copied character for character from the agent's
// code (internal/agent/drivers/mysql: promote_marker_rules.go, promote.go).
// The constants there are unexported, so a test in this package cannot import
// them; a wording change makes the exact comparison below fail.
const (
	// P304: the old master's marker names another server. Arguments: the old
	// master, the marker as the agent describes it.
	text5b3cP304 = `tanda kunci promote di master lama %s menunjuk %s, bukan server ini: master itu dikunci untuk promote ke server lain. Promote ditolak dan tidak ada yang diubah di server ini. Jangan buka kunci master lama itu dengan tangan karena penolakan ini: promote ke server lain itu mungkin sedang berjalan. Langkah berikutnya ada di halaman pekerjaan promote ini di panel`
	// P384 (was P305; the cause made conditional): the old master is locked
	// but holds no marker. Argument: the old master.
	text5b3cP384 = `master lama %s terkunci, tetapi tidak menyimpan tanda kunci promote, biasanya karena agent di master itu versi lama atau kuncinya dipasang sebelum agent itu diperbarui. Promote terencana ke server ini ditolak dan tidak ada yang diubah di server ini. Perbarui agent di master lama itu (Pasang ulang agent di halaman servernya); bila halaman pekerjaan ini lalu menampilkan "Buka kunci promote", tekan tombol itu; sesudah itu jalankan promote terencana lagi`
	// P385 (was P383): P384 at the last read before writes open. Argument:
	// the old master.
	text5b3cP385 = `master lama %s terkunci, tetapi tidak menyimpan tanda kunci promote, biasanya karena agent di master itu versi lama atau kuncinya dipasang sebelum agent itu diperbarui. Promote terencana ke server ini dibatalkan. Perbarui agent di master lama itu (Pasang ulang agent di halaman servernya); bila halaman pekerjaan ini lalu menampilkan "Buka kunci promote", tekan tombol itu; sesudah itu jalankan promote terencana lagi`
	// P319: the nonce was already used by this server. Argument: the old
	// master.
	text5b3cP319 = `tanda kunci promote di master lama %s menyebut kunci yang sudah dipakai server ini untuk promote yang lebih dulu, yang sudah selesai atau dibatalkan; promote ditolak dan tidak ada yang diubah di server ini. Promote baru ke server ini membutuhkan kunci baru: jalankan promote terencana lagi dari halaman masternya. Bila master lama itu sudah dikarantina, server ini tidak dipromote darinya`
	// text5b3cP443 is P319 as the candidate words it once the old master's lease
	// reads free (a master that finished a promote has released it, R246): the
	// exit of P422 replaces the new promote from the master's page.
	text5b3cP443 = `tanda kunci promote di master lama %s menyebut kunci yang sudah dipakai server ini untuk promote yang lebih dulu, yang sudah selesai atau dibatalkan; promote dibatalkan. Master lama sudah melepas kunci sewanya dan tetap terkunci; panel tidak bisa membuka kuncinya. Untuk menuntaskan promote: buka pekerjaan promote itu dan pakai tindakan yang tersedia di sana. Bila di sana tidak ada tindakan, bila kandidat menolak, atau untuk membatalkan promote: jalankan di master lama sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu`
	// P369: P319 at the last read before writes open (owner ruling). Argument:
	// the old master.
	text5b3cP369 = `tanda kunci promote di master lama %s menyebut kunci yang sudah dipakai server ini untuk promote yang lebih dulu, yang sudah selesai atau dibatalkan; promote dibatalkan. Promote baru ke server ini membutuhkan kunci baru: jalankan promote terencana lagi dari halaman masternya. Bila master lama itu sudah dikarantina, server ini tidak dipromote darinya`
	// P370: P321 at the last read before writes open (owner ruling). Argument:
	// the old master.
	text5b3cP370 = `MySQL master lama %s menyala ulang dengan kunci start karantina sesudah kunci promote ini dipasang: master itu kemungkinan sudah dikarantina. Promote terencana ke server ini dibatalkan. Jangan buka kunci master lama itu dengan tangan karena pembatalan ini. Bila master itu memang masih master, panel membuka kuncinya (atau tekan "Buka kunci promote" bila ditawarkan), lalu jalankan promote itu lagi: dengan tindakan yang tersedia di halaman pekerjaannya atau, bila di sana tidak ada, sebagai promote terencana baru dari halaman masternya`
	// P324: the old master is locked for nobody. Argument: the old master.
	text5b3cP324 = `master lama %s tidak dikunci untuk server ini (tanda kunci promote-nya menunjuk tidak satu server pun): kunci promote-nya sudah dibuka, atau master itu sudah dikarantina karena server lain menjadi master. Promote ditolak; server ini tidak diubah dan tetap replika master lama itu. Bila master itu masih master: jalankan promote terencana lagi dari halaman masternya. Bila server lain sudah menjadi master lewat panel: buka halaman replika server ini; bila barisnya "Perlu diarahkan ulang", tekan "Arahkan sekarang". Bila server lain dijadikan master dengan perintah root di luar panel: hubungi administrator MySQL untuk menyambungkan server ini ke master baru itu. Jangan jadikan server ini master`
	// P326: the job log line of a record moved to the new lock. Argument:
	// the old master.
	text5b3cP326 = `catatan promote dari master lama %s berasal dari kunci promote sebelumnya yang sudah dibuka; server ini masih baca-saja dan tidak memuat transaksi sendiri, jadi catatan itu dipindah ke kunci promote yang baru dan promote dilanjutkan sebagai promote baru`
	// P337: a live record whose key is not the lock for this server, not
	// moved to it. Argument: the old master.
	text5b3cP337 = `tanda kunci promote di master lama %s menunjuk kunci untuk server ini, tetapi bukan kunci yang dipakai catatan promote server ini, dan catatan itu tidak dipindahkan ke kunci ini; promote tidak dilanjutkan. Bila server ini ditahan, tekan "Start replika" di halaman replika server ini (bila halaman itu meminta menyelesaikan pekerjaan promote lebih dulu, ikuti petunjuknya), lalu jalankan promote terencana lagi`
	// P264: a locked server without a channel that holds a promote record
	// whose old master does not prove it. Arguments: the old master, its
	// state.
	text5b3cP264 = "server ini terkunci (read_only=ON, super_read_only=ON) dan tidak punya kanal replikasi, tetapi menyimpan " +
		"catatan promote dari %s; agent ini tidak bisa membuktikan bahwa promote itu boleh dituntaskan, karena master lama itu %s; " +
		"promote tidak dilanjutkan dan tidak ada yang diubah. Bila server ini master baru (aplikasi sudah menulis ke sini) dan master " +
		"lama itu sudah dikarantina: administrator MySQL menjadikan server ini master dengan sudo dbpanel agent set-role master, lalu " +
		"sudo dbpanel agent unlock-master, di server ini; jangan pakai \"Resync ulang\", yang menyalin ulang server ini dari master yang " +
		"dicatat panel dan membuang tulisan yang sudah masuk ke sini. Bila server lain yang menjadi master baru, ikuti jalan keluar di " +
		"halaman replika server ini di panel (\"Resync ulang\" selagi master itu menyala)"
	// P309: the state P264 names when the marker is not this promote's key.
	// Argument: the marker as the agent describes it.
	text5b3cP309 = `tidak lagi dikunci untuk promote ini (tanda kuncinya menunjuk %s)`
)

// The agent's descriptions of a marker (markerDescr).
const (
	markerDescrNobody = "tidak satu server pun"
	markerDescrSelf   = "kunci untuk server ini"
)

// markerDescrOther is the agent's description of a lock for the server with
// server_uuid uuid (32 hex digits) as seen by another server.
func markerDescrOther(uuid string) string {
	return "kunci untuk server lain (server_uuid " + uuid + ")"
}

var markerNameRe = regexp.MustCompile("`?(dbp-[0-9a-zA-Z-]+)`?")

// markerOf is the promote lock marker on db's MySQL as dbpanel_cek's own
// grants show it: "" when no dbp- grant stands, else the reserved schema
// name. Every account row of dbpanel_cek must show the same one. Two
// markers, or different ones on different rows, fail the test at once: use
// it where the marker is at rest. While the agent may be replacing a marker
// use waitForMarker, which tolerates the replacement's transient.
func markerOf(t *testing.T, db *sql.DB) string {
	t.Helper()
	name, clash := readMarker(t, db)
	if clash != "" {
		t.Fatal(clash)
	}
	return name
}

// markerClashWindow is how long waitForMarker lets two dbp- grants (or
// different markers on different rows) stand. The agent replaces a marker
// with a GRANT of the new name on every row, then a REVOKE of the old one
// (writeMarker, never one transaction, so two grants are a real state from
// the first GRANT to the last REVOKE). With one dbpanel_cek host row, which
// every e2e topology has, that is one REVOKE bounded at 10 s by
// lock_wait_timeout, so 20 s is twice the bound; with N rows it can reach
// (2N-1) statements, capped only by the writer's one-minute budget. A clash
// older than this is a replacement that did not finish.
const markerClashWindow = 20 * time.Second

// readMarker is markerOf without the failure on a clash: clash is not empty
// when a row shows two dbp- grants or the rows show different markers (name
// is then ""). A failed query still fails the test.
func readMarker(t *testing.T, db *sql.DB) (name, clash string) {
	t.Helper()
	rows, err := db.Query("SELECT user, host FROM mysql.user WHERE user = 'dbpanel_cek'")
	if err != nil {
		t.Fatalf("dbpanel_cek accounts: %v", err)
	}
	type acct struct{ user, host string }
	var accts []acct
	for rows.Next() {
		var a acct
		if err := rows.Scan(&a.user, &a.host); err != nil {
			t.Fatal(err)
		}
		accts = append(accts, a)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	seen := map[string]bool{}
	for _, a := range accts {
		g, err := db.Query(fmt.Sprintf("SHOW GRANTS FOR '%s'@'%s'", a.user, a.host))
		if err != nil {
			t.Fatalf("SHOW GRANTS for %s@%s: %v", a.user, a.host, err)
		}
		found := ""
		for g.Next() {
			var line string
			if err := g.Scan(&line); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(line, "dbp-") {
				continue
			}
			if m := markerNameRe.FindStringSubmatch(line); m != nil {
				if found != "" {
					clash = fmt.Sprintf("two dbp- grants on %s@%s", a.user, a.host)
				}
				found = m[1]
			}
		}
		g.Close()
		seen[found] = true
	}
	if clash != "" {
		return "", clash
	}
	var names []string
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)
	switch len(names) {
	case 0:
		return "", ""
	case 1:
		return names[0], ""
	}
	return "", fmt.Sprintf("the accounts of dbpanel_cek show different markers: %q", names)
}

// waitForMarker waits until the marker on db's MySQL reads want; see
// waitForMarkerWhere.
func waitForMarker(t *testing.T, db *sql.DB, timeout time.Duration, want string) {
	t.Helper()
	waitForMarkerWhere(t, db, timeout, "marker "+want, func(name string) bool { return name == want })
}

// waitForMarkerWhere waits until the marker on db's MySQL satisfies ok. A
// clash (two dbp- grants, or different markers on different rows) is the
// transient of a replacement in progress and is tolerated for
// markerClashWindow in a row; one that stands longer fails the test. So does
// a marker that does not satisfy ok within timeout; when a clash stands at
// that moment the message names it. When ok holds the marker is read once
// more, strictly, and must satisfy ok again; that marker is returned.
func waitForMarkerWhere(t *testing.T, db *sql.DB, timeout time.Duration, what string, ok func(string) bool) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var clashSince time.Time
	for {
		name, clash := readMarker(t, db)
		if clash != "" {
			if clashSince.IsZero() {
				clashSince = time.Now()
			}
			if time.Since(clashSince) > markerClashWindow {
				t.Fatalf("%s for more than %s while waiting for %s: the old marker was not revoked", clash, markerClashWindow, what)
			}
		} else {
			clashSince = time.Time{}
			if ok(name) {
				break
			}
		}
		if time.Now().After(deadline) {
			if clash != "" {
				t.Fatalf("timed out waiting for %s: %s stands", what, clash)
			}
			t.Fatalf("timed out waiting for %s (marker reads %q)", what, name)
		}
		time.Sleep(50 * time.Millisecond)
	}
	got := markerOf(t, db)
	if !ok(got) {
		t.Fatalf("marker reads %q after it satisfied %s", got, what)
	}
	return got
}

// uuidOf is db's server_uuid without hyphens, as the marker names it.
func uuidOf(t *testing.T, db *sql.DB) string {
	t.Helper()
	var u string
	if err := db.QueryRow("SELECT @@server_uuid").Scan(&u); err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(u, "-", "")
}

// wantLockFor fails unless the marker on n is a lock for cand (its uuid, a
// 16-digit nonce, an 8-digit start time and the suffix -u of the lease rule:
// 64 characters, which is all a master of this version writes) and returns it.
func wantLockFor(t *testing.T, n, cand *e2eNode) string {
	t.Helper()
	got := markerOf(t, n.db)
	if !regexp.MustCompile("^dbp-" + uuidOf(t, cand.db) + "-[0-9a-f]{16}-[0-9a-f]{8}-u$").MatchString(got) {
		t.Fatalf("the marker on %s is %q, want a lock for %s (dbp-%s-<nonce>-<boot>-u)", n.name, got, cand.name, uuidOf(t, cand.db))
	}
	return got
}

// wantMarkerNobodyOrAbsent fails when the marker on n names a server.
func wantNoLockOn(t *testing.T, n *e2eNode) string {
	t.Helper()
	got := markerOf(t, n.db)
	if got != "" && got != "dbp-nobody" {
		t.Fatalf("the marker on %s is %q, want dbp-nobody or none", n.name, got)
	}
	return got
}

// directPromote sends mysql.promote of mode to cand's agent with old as its
// old master, the way the panel's promote does after its own steps, and
// waits for the agent job to end. It answers the job's state and its error
// text as the agent gave it.
func (e *e2ePromoteTopology) directPromote(t *testing.T, cand, old *e2eNode, mode string) (state, errText string) {
	t.Helper()
	state, errText, _ = e.directPromoteLog(t, cand, old, mode)
	return state, errText
}

// directPromoteLog is directPromote that also answers the agent job's log,
// one line per entry as "level message".
func (e *e2ePromoteTopology) directPromoteLog(t *testing.T, cand, old *e2eNode, mode string) (state, errText, log string) {
	t.Helper()
	var topo store.Topology
	var err error
	// The topology is stored under its current master, the old one or, after
	// a promote, the new one.
	for _, n := range []*e2eNode{e.master, e.ra, e.rb} {
		if topo, err = e.p.Store.GetTopologyByMaster(n.srv()); err == nil {
			break
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	plain, err := e.p.box.Open(topo.ReplPasswordEnc)
	if err != nil {
		t.Fatal(err)
	}
	params := proto.PromoteParams{Mode: mode,
		OldSource: e.verified(t, cand, proto.PeerCred{Host: old.host, Port: old.inst.Port, User: topo.ReplUser, Password: string(plain)}),
		ReplUser:  topo.ReplUser, ReplPassword: string(plain)}
	if mode == proto.PromotePlanned {
		left := 1500
		params.LockRemainingSec = &left
	}
	ctx, cancel := context.WithTimeout(context.Background(), e2ePromoteTimeout)
	defer cancel()
	var started proto.StartedJob
	if err := e.p.Hub.Call(ctx, cand.srv(), "mysql.promote", params, &started); err != nil {
		// The agent refused the start itself.
		return "refused", err.Error(), ""
	}
	for {
		var s proto.JobStatus
		if err := e.p.Hub.Call(ctx, cand.srv(), "job.status", proto.JobIDParams{JobID: started.JobID}, &s); err != nil {
			t.Fatalf("job.status of the promote on %s: %v", cand.name, err)
		}
		if s.State != "running" {
			var lr proto.JobLogResult
			if err := e.p.Hub.Call(ctx, cand.srv(), "job.log", proto.JobLogParams{JobID: started.JobID}, &lr); err != nil {
				t.Fatalf("job.log of the promote on %s: %v", cand.name, err)
			}
			var b strings.Builder
			for _, l := range lr.Lines {
				fmt.Fprintf(&b, "%s %s\n", l.Level, l.Message)
			}
			return s.State, s.Error, b.String()
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// waitAtCatchUp starts a planned promote of cand and returns once its job is
// at "Replika mengejar" with the master locked for cand (the candidate's
// tables locked by hold keep it behind). release lets the candidate catch up.
func (e *e2ePromoteTopology) startHeldAtCatchUp(t *testing.T, cand *e2eNode) (id string, release func()) {
	t.Helper()
	ctx := context.Background()
	hold, err := cand.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hold.Close() })
	if _, err := hold.ExecContext(ctx, "LOCK TABLES a.t READ"); err != nil {
		t.Fatalf("LOCK TABLES on %s: %v", cand.name, err)
	}
	execSQL(t, e.master.db, "INSERT INTO a.t VALUES (10, 'mengejar')")
	id, _ = e.startPromote(t, cand, proto.PromotePlanned, nil)
	waitForWithin(t, e2eWait, "the promote job at Replika mengejar", func() bool {
		j, steps, err := e.p.Store.GetJob(id)
		if err != nil {
			t.Fatal(err)
		}
		if j.Status != store.JobRunning && j.Status != store.JobQueued {
			t.Fatalf("promote job %s before the catch-up: %s\n%s", j.Status, j.Error, jobLogText(t, e.p, id))
		}
		return j.CurrentStep < len(steps) && steps[j.CurrentStep].Name == "Replika mengejar"
	})
	waitVar(t, e.master.db, "super_read_only", "ON")
	return id, func() {
		if _, err := hold.ExecContext(ctx, "UNLOCK TABLES"); err != nil {
			t.Fatal(err)
		}
	}
}

// TestE2EMarkerVariant1 (spec 6 row 19, variant 1): the master is locked by
// the panel's planned promote to A. A planned mysql.promote sent straight to
// B is refused by B's agent with P304 and nothing changes on B or the
// master; the promote to A then finishes.
func TestE2EMarkerVariant1(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	m, ra, rb := e.master, e.ra, e.rb
	e.waitReplicasSeen(t)
	id, release := e.startHeldAtCatchUp(t, ra)
	lock := wantLockFor(t, m, ra)

	state, errText := e.directPromote(t, rb, m, proto.PromotePlanned)
	want := fmt.Sprintf(text5b3cP304, m.addr(), markerDescrOther(uuidOf(t, ra.db)))
	if state != "failed" || errText != want {
		t.Fatalf("planned promote of B under A's lock: state %q, error:\n%s\nwant failed with P304:\n%s", state, errText, want)
	}
	// Nothing changed: B reads both flags ON, stays a replica of M, the
	// master's marker and flags are the lock for A.
	if ro, sro := flagsOf(t, rb.db); ro != "ON" || sro != "ON" {
		t.Fatalf("B reads %s, %s after the refused promote; want ON, ON", ro, sro)
	}
	if role := readPin(t, rb.agent.dir, mysql.RoleFile); role != "replica" {
		t.Fatalf("B's role pin = %q after the refused promote", role)
	}
	if _, rec, _ := mustPins(t, rb.agent.dir).ReadPromoting(); rec {
		t.Fatalf("B holds a promote record after the refused promote")
	}
	if got := markerOf(t, m.db); got != lock {
		t.Fatalf("marker on M changed from %q to %q", lock, got)
	}
	if ro, sro := flagsOf(t, m.db); ro != "ON" || sro != "ON" {
		t.Fatalf("M reads %s, %s after the refused promote; want ON, ON", ro, sro)
	}

	// The promote to A finishes.
	release()
	job := waitJob(t, e.p, id, e2ePromoteTimeout, nil)
	if job.Status != store.JobSucceeded {
		t.Fatalf("promote to A ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, e.p, id))
	}
	e.wantPromoted(t, ra, m, rb, 2)
	e.wantQuarantined(t, m)
	e.wantOneWritable(t, ra.name)
}

// TestE2EMarkerVariant2 (spec 1, variant 2): after a planned promote to A, B
// is put back as a replica of the quarantined old master M (its channel and
// its source pin on M, its row "Perlu diarahkan ulang": what a replica that
// was away during the promote is). A planned mysql.promote sent to B is
// refused (the marker on M names A, or nobody: the agent's text for what it
// reads) and B stays a replica of M, read-only, with no record; only A takes
// writes.
func TestE2EMarkerVariant2(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	m, ra, rb := e.master, e.ra, e.rb
	e.waitReplicasSeen(t)
	e.promotePlannedTo(t, ra)
	execSQL(t, rb.db, "STOP REPLICA",
		fmt.Sprintf("CHANGE REPLICATION SOURCE TO SOURCE_HOST = '%s', SOURCE_PORT = %d", m.host, m.inst.Port), "START REPLICA")
	rb.agent.stop(t)
	if err := mustPins(t, rb.agent.dir).SetSource(m.host, m.inst.Port); err != nil {
		t.Fatal(err)
	}
	rb.agent.start(t)
	if err := e.p.Store.SetReplicaState(rb.srv(), store.ReplicaNeedsRepoint, ""); err != nil {
		t.Fatal(err)
	}
	t.Logf("marker on M after the promote: %q", markerOf(t, m.db))

	// The panel's quarantine after a normal promote keeps the lock for A
	// (A read writable, spec 6 row 1): B is refused as "locked for another".
	wantLockFor(t, m, ra)
	want := fmt.Sprintf(text5b3cP304, m.addr(), markerDescrOther(uuidOf(t, ra.db)))
	state, errText := e.directPromote(t, rb, m, proto.PromotePlanned)
	if state != "failed" || errText != want {
		t.Fatalf("planned promote of B from the quarantined M: state %q, error:\n%s\nwant failed with P304:\n%s", state, errText, want)
	}
	// Root quarantines M by hand, which writes dbp-nobody: B is refused as
	// "locked for nobody" (P324).
	runCLI(t, m, 0, "set-role", "quarantined", "--ya")
	waitForMarker(t, m.db, e2eWait, "dbp-nobody")
	want = fmt.Sprintf(text5b3cP324, m.addr())
	state, errText = e.directPromote(t, rb, m, proto.PromotePlanned)
	if state != "failed" || errText != want {
		t.Fatalf("planned promote of B under dbp-nobody: state %q, error:\n%s\nwant failed with P324:\n%s", state, errText, want)
	}
	if ro, sro := flagsOf(t, rb.db); ro != "ON" || sro != "ON" {
		t.Fatalf("B reads %s, %s after the refused promote; want ON, ON", ro, sro)
	}
	if role := readPin(t, rb.agent.dir, mysql.RoleFile); role != "replica" {
		t.Fatalf("B's role pin = %q after the refused promote", role)
	}
	if _, rec, _ := mustPins(t, rb.agent.dir).ReadPromoting(); rec {
		t.Fatalf("B holds a promote record after the refused promote")
	}
	e.wantOneWritable(t, ra.name)
}

// handReplUser makes, as root MySQL on src, an account a channel set up by
// hand can replicate with (the check login holds no privilege). It stays out
// of the binary log, and src's read-only flags are put back.
func handReplUser(t *testing.T, src *e2eNode) (user, password string) {
	t.Helper()
	user, password = "tangan_repl", "Tangan-Sandi-e2e-1"
	ro, sro := flagsOf(t, src.db)
	conn, err := src.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, q := range []string{
		"SET GLOBAL read_only = OFF",
		"SET SESSION sql_log_bin = 0",
		"CREATE USER IF NOT EXISTS '" + user + "'@'%' IDENTIFIED BY '" + password + "' REQUIRE SSL",
		"GRANT REPLICATION SLAVE ON *.* TO '" + user + "'@'%'",
		"SET SESSION sql_log_bin = 1",
		"SET GLOBAL read_only = " + ro,
		"SET GLOBAL super_read_only = " + sro,
	} {
		if _, err := conn.ExecContext(context.Background(), q); err != nil {
			t.Fatalf("%s on %s: %v", q, src.name, err)
		}
	}
	return user, password
}

// replicaOfAgain makes n, a server that was just promoted, a replica of src
// again the way root would on the server: its agent stopped, its MySQL
// read-only (persisted), the role pin set to unassigned and then replica, the
// source pin and a channel to src with an account that may replicate. Its agent is
// started again.
func (e *e2ePromoteTopology) replicaOfAgain(t *testing.T, n, src *e2eNode) {
	t.Helper()
	user, password := handReplUser(t, src)
	n.agent.stop(t)
	execSQL(t, n.db, "SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
	runCLI(t, n, 0, "set-role", "unassigned", "--ya")
	runCLI(t, n, 0, "set-role", "replica", "--ya")
	if err := mustPins(t, n.agent.dir).SetSource(src.host, src.inst.Port); err != nil {
		t.Fatal(err)
	}
	execSQL(t, n.db, "STOP REPLICA", "RESET REPLICA ALL",
		fmt.Sprintf("CHANGE REPLICATION SOURCE TO SOURCE_HOST = '%s', SOURCE_PORT = %d, SOURCE_USER = '%s', "+
			"SOURCE_PASSWORD = '%s', SOURCE_AUTO_POSITION = 1, SOURCE_SSL = 1", src.host, src.inst.Port, user, password),
		"START REPLICA")
	n.agent.start(t)
}

// TestE2EMarkerS1 (spec 5.5 S1): after a finished promote to A, root pins A
// to the quarantined old master M again (A unassigned, then a replica of M).
// M's marker is still the lock for A whose number A used; A holds no promote
// record. A planned mysql.promote with M as the old master is refused with
// P319 and nothing changes. M released its lease when A claimed it, so the
// refusal reads the lease free and is worded with the exit of P422 (P443,
// R246).
func TestE2EMarkerS1(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	m, ra := e.master, e.ra
	e.promotePlannedTo(t, ra)
	lock := wantLockFor(t, m, ra)
	e.replicaOfAgain(t, ra, m)
	waitForWithin(t, e2eWait, "A reads M's channel running", func() bool {
		var n int
		return ra.db.QueryRow("SELECT COUNT(*) FROM performance_schema.replication_connection_status WHERE SERVICE_STATE = 'ON'").
			Scan(&n) == nil && n == 1
	})
	if _, rec, _ := mustPins(t, ra.agent.dir).ReadPromoting(); rec {
		t.Fatalf("A holds a promote record")
	}

	state, errText := e.directPromote(t, ra, m, proto.PromotePlanned)
	want := fmt.Sprintf(text5b3cP443, m.addr())
	if state != "failed" || errText != want {
		t.Fatalf("planned promote of A under its used lock: state %q, error:\n%s\nwant failed with P319 (lease free form):\n%s", state, errText, want)
	}
	if ro, sro := flagsOf(t, ra.db); ro != "ON" || sro != "ON" {
		t.Fatalf("A reads %s, %s after the refused promote; want ON, ON", ro, sro)
	}
	if role := readPin(t, ra.agent.dir, mysql.RoleFile); role != "replica" {
		t.Fatalf("A's role pin = %q after the refused promote", role)
	}
	if _, rec, _ := mustPins(t, ra.agent.dir).ReadPromoting(); rec {
		t.Fatalf("A holds a promote record after the refused promote")
	}
	if got := markerOf(t, m.db); got != lock {
		t.Fatalf("marker on M changed from %q to %q", lock, got)
	}
	if got := e.writableServers(t); len(got) != 0 {
		t.Fatalf("writable servers = %q, want none", got)
	}
}

// lockMasterFor sends mysql.lockForPromote to the master's agent for cand,
// as the panel's promote does as its first step, without a promote job: the
// master is locked and its marker names cand.
func (e *e2ePromoteTopology) lockMasterFor(t *testing.T, cand *e2eNode) {
	t.Helper()
	var res proto.LockForPromoteResult
	err := e.p.Hub.Call(context.Background(), e.master.srv(), "mysql.lockForPromote",
		proto.LockForPromoteParams{Candidate: e.peerOf(t, cand), TimeoutSec: 1800}, &res)
	if err != nil {
		t.Fatalf("lockForPromote on %s for %s: %v", e.master.name, cand.name, err)
	}
	wantLockFor(t, e.master, cand)
}

// caOn stores the panel's MySQL CA on n, as the panel does before it sends n
// a command that logs in to another server, and returns its path there.
func (e *e2ePromoteTopology) caOn(t *testing.T, n *e2eNode) string {
	t.Helper()
	var res proto.TLSTrustResult
	if err := e.p.Hub.Call(context.Background(), n.srv(), "mysql.tlsTrust",
		proto.TLSTrustParams{CAPEM: string(e.p.MySQLCA.CAPEM())}, &res); err != nil {
		t.Fatalf("tlsTrust on %s: %v", n.name, err)
	}
	return res.CAPath
}

// verified is peer as on's agent must get it: the server's certificate is
// verified, or the agent refuses the command.
func (e *e2ePromoteTopology) verified(t *testing.T, on *e2eNode, peer proto.PeerCred) proto.PeerCred {
	t.Helper()
	peer.Verify, peer.SSLCA = true, e.caOn(t, on)
	return peer
}

// peerOf is how the master's agent logs in to n: its address and the check
// login, with n's certificate verified.
func (e *e2ePromoteTopology) peerOf(t *testing.T, n *e2eNode) proto.PeerCred {
	t.Helper()
	topo, err := e.p.Store.GetTopologyByMaster(e.master.srv())
	if err != nil {
		t.Fatal(err)
	}
	plain, err := e.p.box.Open(topo.ReplPasswordEnc)
	if err != nil {
		t.Fatal(err)
	}
	return e.verified(t, e.master, proto.PeerCred{Host: n.host, Port: n.inst.Port, User: topo.ReplUser, Password: string(plain)})
}

// TestE2EMarkerS2 (spec 5.5 S2, row 18): M is locked for A, then root
// quarantines M with set-role quarantined, which leaves dbp-nobody (a
// quarantine by root does not keep the lock). A planned promote of A is
// refused with P324 and A stays a replica of M, read-only. M then dies and
// the panel runs an emergency promote to B while A's agent is away: A's row
// reads "Perlu diarahkan ulang", and "Arahkan sekarang" on A's page, once its
// agent is back, repoints A to B.
func TestE2EMarkerS2(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	m, ra, rb := e.master, e.ra, e.rb
	e.waitReplicasSeen(t)
	e.lockMasterFor(t, ra)
	runCLI(t, m, 0, "set-role", "quarantined", "--ya")
	// Root also names the source the quarantined server follows (the replica
	// that will take over), as the panel's own quarantine later requires.
	runCLI(t, m, 0, "set-source", rb.addr())
	waitForMarker(t, m.db, e2eWait, "dbp-nobody")

	state, errText := e.directPromote(t, ra, m, proto.PromotePlanned)
	if want := fmt.Sprintf(text5b3cP324, m.addr()); state != "failed" || errText != want {
		t.Fatalf("planned promote of A under dbp-nobody: state %q, error:\n%s\nwant failed with P324:\n%s", state, errText, want)
	}
	if ro, sro := flagsOf(t, ra.db); ro != "ON" || sro != "ON" {
		t.Fatalf("A reads %s, %s after the refused promote; want ON, ON", ro, sro)
	}
	if role := readPin(t, ra.agent.dir, mysql.RoleFile); role != "replica" {
		t.Fatalf("A's role pin = %q after the refused promote", role)
	}

	// M dies; the panel's emergency promote makes B the master while A's
	// agent is away.
	killMySQL(t, m.inst)
	waitForWithin(t, e2eWait, "the master reads MySQL down", func() bool {
		v, ok := e.p.Monitor.View(m.srv())
		return ok && v.Snap != nil && !v.Snap.MySQLOK
	})
	ra.agent.stop(t)
	path := fmt.Sprintf("/masters/%d/promote", m.srv())
	id := e.ui.postJob(path, url.Values{"candidate": {strconv.FormatInt(rb.srv(), 10)}, "mode": {proto.PromoteEmergency},
		"old_master_dead": {"1"}, "confirm_name": {m.name}, "accept_unreachable": {strconv.FormatInt(ra.srv(), 10)},
		"confirm_token": {e.ui.confirmToken(web.ActPromote, "master", m.srv())}})
	e.wantEmergencyAudit(t, id)
	if job := waitJob(t, e.p, id, e2ePromoteTimeout, nil); job.Status != store.JobSucceeded {
		t.Fatalf("emergency promote ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, e.p, id))
	}
	e.wantOneWritable(t, rb.name, m)
	if rep, err := e.p.Store.GetReplicaByServer(ra.srv()); err != nil || rep.State != store.ReplicaNeedsRepoint {
		t.Fatalf("A's row after the emergency promote = %+v, %v; want needs_repoint", rep, err)
	}

	// A's agent is back: its page reads "Perlu diarahkan ulang" and
	// "Arahkan sekarang" repoints it to B.
	ra.agent.start(t)
	raPath := "/replicas/" + strconv.FormatInt(ra.srv(), 10)
	page := e.ui.get(raPath)
	if text := pageText(page); !strings.Contains(text, "Perlu diarahkan ulang") {
		t.Fatalf("A's page does not read Perlu diarahkan ulang:\n%s", replicaTextOf(page))
	}
	if loc := e.ui.postRedirect(raPath+"/repoint", nil); !strings.HasPrefix(loc, raPath) {
		t.Fatalf("Arahkan sekarang redirected to %q", loc)
	}
	execSQL(t, rb.db, "INSERT INTO a.t VALUES (30, 'sesudah-darurat')")
	waitRow(t, ra.db, "a", 30, "sesudah-darurat")
	if rep, err := e.p.Store.GetReplicaByServer(ra.srv()); err != nil || rep.State != store.ReplicaReady {
		t.Fatalf("A's row after Arahkan sekarang = %+v, %v; want ready", rep, err)
	}
	if src := readPin(t, ra.agent.dir, mysql.SourceFile); src != rb.addr() {
		t.Fatalf("A's source pin = %q, want %s", src, rb.addr())
	}
}

// TestE2EMarkerS5 (spec 5.5 S5, rows 6 and 7): A (the rig's candidate; the
// brief's B) was opened by a planned promote, which failed after RESET
// REPLICA ALL: A is locked again with both flags ON, has no replication
// channel and keeps a promote record, held by its agent. M is then
// quarantined by root (dbp-nobody) and its agent stopped. A planned
// mysql.promote on A is refused with P264, naming P309 (the marker no longer
// names this promote's key); nothing changes. A's page shows P134k, and root's
// way, set-role master and unlock-master on A, finishes: A alone takes writes
// and keeps no hold or record.
func TestE2EMarkerS5(t *testing.T) {
	skipWithoutE2E(t)
	e, _, unblock := startLockedChannelless(t)
	m, ra := e.master, e.ra
	wantLockFor(t, m, ra)
	runCLI(t, m, 0, "set-role", "quarantined", "--ya")
	waitForMarker(t, m.db, e2eWait, "dbp-nobody")
	m.agent.stop(t)

	state, errText := e.directPromote(t, ra, m, proto.PromotePlanned)
	want := fmt.Sprintf(text5b3cP264, m.addr(), fmt.Sprintf(text5b3cP309, markerDescrNobody))
	if state != "failed" || errText != want {
		t.Fatalf("promote of the locked channel-less A: state %q, error:\n%s\nwant failed with P264 and P309:\n%s", state, errText, want)
	}
	if ro, sro := flagsOf(t, ra.db); ro != "ON" || sro != "ON" {
		t.Fatalf("A reads %s, %s after the refused promote; want ON, ON", ro, sro)
	}
	pins := mustPins(t, ra.agent.dir)
	if _, held, _ := pins.ReadHold(); !held {
		t.Fatalf("A's hold record is gone after the refused promote")
	}
	if _, rec, _ := pins.ReadPromoting(); !rec {
		t.Fatalf("A's promote record is gone after the refused promote")
	}
	if got := e.writableServers(t); len(got) != 0 {
		t.Fatalf("writable servers = %q after the refused promote, want none", got)
	}

	// A's page names root's way (P134k).
	raPath := "/replicas/" + strconv.FormatInt(ra.srv(), 10)
	if rp := replicaTextOf(e.ui.get(raPath)); !strings.Contains(rp, "Ditahan") || !strings.Contains(rp, text5b3P134k) {
		t.Fatalf("A's page does not read Ditahan with P134k:\n%s", rp)
	}

	// Root's way: set-role master, then unlock-master, on A.
	unblock()
	runCLI(t, ra, 0, "set-role", "master", "--ya")
	runCLI(t, ra, 0, "unlock-master", "--ya")
	pins = mustPins(t, ra.agent.dir)
	_, held, _ := pins.ReadHold()
	_, rec, _ := pins.ReadPromoting()
	if pins.Role() != "master" || held || rec {
		t.Fatalf("A after root's commands: pin %q, hold %v, promote record %v", pins.Role(), held, rec)
	}
	e.wantOneWritable(t, ra.name)
	if got := wantNoLockOn(t, ra); got == "" {
		t.Logf("A's own marker after unlock-master: none")
	}
}

// shownAgentText is how a job log line shows an agent's refusal: labelled
// as the agent's words, its quotes censored.
func shownAgentText(server, text string) string {
	return fmt.Sprintf(text5b3AgentLabel, server, redact.Quotes(text))
}

// revokeMarker removes the promote lock marker from every dbpanel_cek
// account of n outside the binary log, as a master of an older agent, which
// never wrote one, stands. n is read-only: super_read_only is off for the
// statements only.
func revokeMarker(t *testing.T, n *e2eNode) {
	t.Helper()
	name := markerOf(t, n.db)
	if name == "" {
		t.Fatalf("no marker on %s to revoke", n.name)
	}
	ctx := context.Background()
	rows, err := n.db.Query("SELECT host FROM mysql.user WHERE user = 'dbpanel_cek'")
	if err != nil {
		t.Fatal(err)
	}
	var hosts []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			t.Fatal(err)
		}
		hosts = append(hosts, h)
	}
	rows.Close()
	c, err := n.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	stmts := []string{"SET SESSION sql_log_bin = 0", "SET GLOBAL super_read_only = OFF"}
	for _, h := range hosts {
		stmts = append(stmts, fmt.Sprintf("REVOKE SELECT ON `%s`.* FROM 'dbpanel_cek'@'%s'", name, h))
	}
	stmts = append(stmts, "SET GLOBAL super_read_only = ON")
	for _, s := range stmts {
		if _, err := c.ExecContext(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	if got := markerOf(t, n.db); got != "" {
		t.Fatalf("marker on %s after the revoke = %q", n.name, got)
	}
}

// TestE2EMarkerOldMasterWithoutMarker (spec 5.2, P384, was P305): the old master's
// marker is revoked to stand in for an agent that never wrote one. The
// candidate's agent refuses the planned promote with P305 and changes
// nothing; the job fails, the panel opens the master (nothing was changed on
// A), and "Ulangi dari tahap ini" locks it again (a marker for A, new number)
// and finishes the promote.
func TestE2EMarkerOldMasterWithoutMarker(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	m, ra, rb := e.master, e.ra, e.rb
	e.waitReplicasSeen(t)
	id, release := e.startHeldAtCatchUp(t, ra)
	lock := wantLockFor(t, m, ra)
	revokeMarker(t, m)
	release()

	job := waitEnded(t, e.p, id)
	log := jobLogText(t, e.p, id)
	if want := shownAgentText(ra.name, fmt.Sprintf(text5b3cP384, m.addr())); job.Status != store.JobFailed || !strings.Contains(log, want) {
		t.Fatalf("promote with no marker on M ended %s: %s\nwant a failure with P305 in the log:\n%s\n%s", job.Status, job.Error, want, log)
	}
	if ro, sro := flagsOf(t, ra.db); ro != "ON" || sro != "ON" {
		t.Fatalf("A reads %s, %s after the refused promote; want ON, ON", ro, sro)
	}
	if _, rec, _ := mustPins(t, ra.agent.dir).ReadPromoting(); rec {
		t.Fatalf("A holds a promote record after the refused promote")
	}
	// The refusal changed nothing on A, so the panel opened the master
	// itself: it takes writes, its marker is dbp-nobody or none, and the
	// promote lock is not offered again.
	wantMasterOpen(t, m.name, m.db)
	if got := wantNoLockOn(t, m); got == lock {
		t.Fatalf("the old lock %q still stands on M after the unlock", lock)
	}
	if got := offeredButtons(e.ui.get("/jobs/" + id)); slices.Contains(got, "Buka kunci promote") {
		t.Fatalf("the failed job's page offers %q after the master was opened", got)
	}

	// Ulangi locks M again for A, with a new number, and the promote ends.
	job, _, err := e.p.Store.GetJob(id)
	if err != nil {
		t.Fatal(err)
	}
	if status, body := e.pressUlangi(t, job); status != http.StatusSeeOther {
		t.Fatalf("Ulangi dari tahap ini = %d:\n%s", status, pageText(body))
	}
	aPrefix := "dbp-" + uuidOf(t, ra.db) + "-"
	waitForMarkerWhere(t, m.db, e2eWait, "a new lock for A on M", func(name string) bool {
		return strings.HasPrefix(name, aPrefix)
	})
	job = waitJob(t, e.p, id, e2ePromoteTimeout, nil)
	if job.Status != store.JobSucceeded {
		t.Fatalf("promote after Ulangi ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, e.p, id))
	}
	e.wantPromoted(t, ra, m, rb, 2)
	e.wantQuarantined(t, m)
	e.wantOneWritable(t, ra.name)
}

// TestE2EMarkerRerunAfterFailedOpening (design D2, spec 6 row 3): the
// master is locked for A and A's agent writes its promote record; the
// promote then stops at the "before-open" stage (marker written, replication
// stopped, the opening statement not sent: the stage hook panics, which the
// agent's job runner turns into a failed job; the statement's own failure
// has no seam a test in this package can reach, and leaves the same state:
// a live record with the lock's key, A read-only). The same promote is sent
// again with M still locked by the same lock: the finishing rule reads M's
// marker as the key of A's record, no P319 appears, the promote finishes and
// A takes writes.
func TestE2EMarkerRerunAfterFailedOpening(t *testing.T) {
	skipWithoutE2E(t)
	h := installStageHook(t, "before-open", func() { panic("crash at before-open") })
	e := startE2EPromoteTopology(t)
	m, ra := e.master, e.ra
	e.waitReplicasSeen(t)
	e.lockMasterFor(t, ra)
	lock := wantLockFor(t, m, ra)
	h.armed.Store(true)

	state, errText := e.directPromote(t, ra, m, proto.PromotePlanned)
	if !h.fired.Load() {
		t.Fatalf("the before-open stage was not reached: %s: %s", state, errText)
	}
	if state != "failed" || !strings.Contains(errText, "crash at before-open") {
		t.Fatalf("promote crashed before the opening: state %q: %s; want failed", state, errText)
	}
	rec, live, err := mustPins(t, ra.agent.dir).ReadPromoting()
	if err != nil || !live {
		t.Fatalf("A's promote record after the failed opening = %+v, %v, %v; want one", rec, live, err)
	}
	if !strings.Contains(lock, "-"+rec.Nonce+"-") {
		t.Fatalf("A's record holds key %q, the lock on M is %q", rec.Nonce, lock)
	}
	if ro, sro := flagsOf(t, ra.db); ro != "ON" || sro != "ON" {
		t.Fatalf("A reads %s, %s after the failed opening; want ON, ON", ro, sro)
	}
	if got := markerOf(t, m.db); got != lock {
		t.Fatalf("marker on M changed from %q to %q", lock, got)
	}

	h.armed.Store(false)
	state, errText = e.directPromote(t, ra, m, proto.PromotePlanned)
	if state != "succeeded" {
		t.Fatalf("the promote sent again: state %q: %s; want it finished", state, errText)
	}
	if strings.Contains(errText, fmt.Sprintf(text5b3cP319, m.addr())) {
		t.Fatalf("P319 appeared on the rerun: %s", errText)
	}
	waitVar(t, ra.db, "super_read_only", "OFF")
	if _, live, _ := mustPins(t, ra.agent.dir).ReadPromoting(); live {
		t.Fatalf("A still holds a promote record after the promote finished")
	}
	if role := readPin(t, ra.agent.dir, mysql.RoleFile); role != "master" {
		t.Fatalf("A's role pin = %q after the promote", role)
	}
	if strings.Contains(e.logs.String(), fmt.Sprintf(text5b3cP319, m.addr())) {
		t.Fatalf("P319 is in the agent log")
	}
}

// crashedPromoteHeld runs the panel's planned promote of A with the stage
// hook that panics at "before-open": A's agent wrote its promote record (the
// key of the panel's lock), stopped replication and never opened. The panel
// finds A read-only with a record (P186) and fails the job. A had claimed M
// first, so M released its lease and the panel can no longer open it (P403);
// root opens M with unlock-master --ya (marker dbp-nobody, M writable); A's
// agent holds A. It returns the failed job.
func crashedPromoteHeld(t *testing.T, e *e2ePromoteTopology, h *stageHook) store.Job {
	t.Helper()
	m, ra := e.master, e.ra
	e.waitReplicasSeen(t)
	h.armed.Store(true)
	id, _ := e.startPromote(t, ra, proto.PromotePlanned, nil)
	job := waitEnded(t, e.p, id)
	h.armed.Store(false)
	log := jobLogText(t, e.p, id)
	if !h.fired.Load() || job.Status != store.JobFailed || !strings.Contains(log, shownAgentText(ra.name, "panic: crash at before-open")) {
		t.Fatalf("the promote that crashed before the opening ended %s: %s\n%s", job.Status, job.Error, log)
	}
	if want := fmt.Sprintf(text5b3P186, ra.name, m.name, ra.name); job.Error != want {
		t.Fatalf("job error = %q, want P186 %q", job.Error, want)
	}
	waitStatus(t, e.p, ra.srv(), healthmon.StatusHeld)
	pins := mustPins(t, ra.agent.dir)
	if _, held, _ := pins.ReadHold(); !held {
		t.Fatalf("%s has no hold record after the crashed promote", ra.name)
	}
	if _, rec, _ := pins.ReadPromoting(); !rec {
		t.Fatalf("%s has no promote record after the crashed promote", ra.name)
	}
	// The master is claimed, so it stays locked and the panel cannot open it;
	// root opens it: writable, no lock for anyone.
	runCLI(t, m, 0, "unlock-master", "--ya")
	wantMasterOpen(t, m.name, m.db)
	if got := markerOf(t, m.db); got != "dbp-nobody" {
		t.Fatalf("the marker on %s after root unlocked it = %q, want dbp-nobody", m.name, got)
	}
	// The panel's lock record of the failed job stands until it is told the
	// master is open: "Buka kunci promote" now finds it not locked (T10b) and
	// stores it opened, as after its own unlock.
	e.ui.postRedirect("/jobs/"+id+"/unlock-lock", nil)
	// The panel's view of M is its last report: wait for one that shows M open.
	waitStatus(t, e.p, m.srv(), healthmon.StatusHealthy)
	// Ulangi of the failed job is refused with P135: the candidate is held.
	status, body := e.pressUlangi(t, job)
	if text := pageText(body); status != http.StatusConflict || !strings.Contains(text, "Ditahan sesudah promote batal: tekan \"Start replika\" di halaman replikanya dulu") {
		t.Fatalf("Ulangi with the candidate held = %d, want 409 with P135:\n%s", status, trunc(text, 1500))
	}
	return job
}

// TestE2EMarkerRekeyAfterUnlock (spec 5.2, section 6 row 20, P326 and P337):
// a promote of A crashed after A's agent wrote its record; the panel opened
// M (dbp-nobody) and A is held with the record, which holds the key of the
// lock the panel had set. M is then locked for A again by a new lock (a new
// key) and the same promote is sent to A. The panel itself refuses Ulangi
// for a held candidate (P135), so the new lock and the promote are sent to
// the agents directly (mysql.lockForPromote on M, mysql.promote on A), the
// way the panel's own steps send them.
//
//   - caught up: A is behind nothing, holds nothing of its own, both flags
//     ON: the record is moved to the new key, P326 is in the agent job's log
//     and the promote finishes.
//   - behind: M took a write while it was open, so A (held, replication
//     stopped) lacks it: A is refused with P337, nothing changes, and the
//     exit it names works: "Start replika" on A's page, then the panel's own
//     planned promote of A, which finishes through the whole panel flow.
func TestE2EMarkerRekeyAfterUnlock(t *testing.T) {
	skipWithoutE2E(t)
	t.Run("caught up", func(t *testing.T) {
		h := installStageHook(t, "before-open", func() { panic("crash at before-open") })
		e := startE2EPromoteTopology(t)
		m, ra := e.master, e.ra
		crashedPromoteHeld(t, e, h)
		rec, _, _ := mustPins(t, ra.agent.dir).ReadPromoting()
		oldNonce := rec.Nonce
		if oldNonce == "" {
			t.Fatalf("A's record holds no key")
		}

		e.lockMasterFor(t, ra)
		lock := wantLockFor(t, m, ra)
		if strings.Contains(lock, "-"+oldNonce+"-") {
			t.Fatalf("the new lock %q has the old key %q", lock, oldNonce)
		}
		state, errText, log := e.directPromoteLog(t, ra, m, proto.PromotePlanned)
		if state != "succeeded" {
			t.Fatalf("promote of the held, caught-up A under a new lock: state %q: %s\n%s", state, errText, log)
		}
		if want := "info " + fmt.Sprintf(text5b3cP326, m.addr()); !strings.Contains(log, want) {
			t.Fatalf("the agent job log lacks P326:\n%s\nwant a line:\n%s", log, want)
		}
		for _, bad := range []string{text5b3cP304, text5b3cP319, text5b3cP324, text5b3cP369, text5b3cP370, text5b3cP385} {
			if strings.Contains(log+errText, fmt.Sprintf(bad, m.addr())) {
				t.Fatalf("a refusal text appeared on the re-key:\n%s", log)
			}
		}
		waitVar(t, ra.db, "super_read_only", "OFF")
		pins := mustPins(t, ra.agent.dir)
		if _, held, _ := pins.ReadHold(); held {
			t.Fatalf("A still holds after the promote")
		}
		if _, rec, _ := pins.ReadPromoting(); rec {
			t.Fatalf("A still has a promote record after the promote")
		}
		if role := readPin(t, ra.agent.dir, mysql.RoleFile); role != "master" {
			t.Fatalf("A's role pin = %q after the promote", role)
		}
		used, err := os.ReadFile(filepath.Join(ra.agent.dir, mysql.UsedNoncesFile))
		if err != nil || !strings.Contains(string(used), oldNonce) || !strings.Contains(string(used), strings.Split(lock, "-")[2]) {
			t.Fatalf("A's used-key list = %q, %v; want the old key %s and the new one", used, err, oldNonce)
		}
		e.wantOneWritable(t, ra.name)
	})

	t.Run("behind", func(t *testing.T) {
		h := installStageHook(t, "before-open", func() { panic("crash at before-open") })
		e := startE2EPromoteTopology(t)
		m, ra, rb := e.master, e.ra, e.rb
		crashedPromoteHeld(t, e, h)
		// M is open and takes a write A, held, cannot read.
		execSQL(t, m.db, "INSERT INTO a.t VALUES (60, 'selagi-terbuka')")
		e.lockMasterFor(t, ra)
		lock := wantLockFor(t, m, ra)

		state, errText := e.directPromote(t, ra, m, proto.PromotePlanned)
		if want := fmt.Sprintf(text5b3cP337, m.addr()); state != "failed" || errText != want {
			t.Fatalf("promote of the held, behind A under a new lock: state %q, error:\n%s\nwant failed with P337:\n%s", state, errText, want)
		}
		pins := mustPins(t, ra.agent.dir)
		if _, held, _ := pins.ReadHold(); !held {
			t.Fatalf("A's hold is gone after the refused promote")
		}
		if _, rec, _ := pins.ReadPromoting(); !rec {
			t.Fatalf("A's promote record is gone after the refused promote")
		}
		if ro, sro := flagsOf(t, ra.db); ro != "ON" || sro != "ON" {
			t.Fatalf("A reads %s, %s after the refused promote; want ON, ON", ro, sro)
		}
		if got := markerOf(t, m.db); got != lock {
			t.Fatalf("marker on M changed from %q to %q", lock, got)
		}

		// The exit P337 names: "Start replika" on A's page, then a planned
		// promote again. M is opened first (the lock set by hand stands).
		raPath := "/replicas/" + strconv.FormatInt(ra.srv(), 10)
		if rp := replicaTextOf(e.ui.get(raPath)); !strings.Contains(rp, `Jalan keluarnya: "Start replika".`) {
			t.Fatalf("A's page does not name Start replika:\n%s", rp)
		}
		unlock := proto.UnlockPromoteParams{Candidate: e.peerOf(t, ra)}
		if err := e.p.Hub.Call(context.Background(), m.srv(), "mysql.unlockPromote", unlock, nil); err != nil {
			t.Fatalf("unlocking M: %v", err)
		}
		wantMasterOpen(t, m.name, m.db)
		if loc := e.ui.postRedirect(raPath+"/start", nil); loc != raPath+"?pesan=tahan-dilepas" {
			t.Fatalf("Start replika redirected to %q", loc)
		}
		pins = mustPins(t, ra.agent.dir)
		if _, held, _ := pins.ReadHold(); held {
			t.Fatalf("A still holds after Start replika")
		}
		if _, rec, _ := pins.ReadPromoting(); rec {
			t.Fatalf("A still has a promote record after Start replika")
		}
		waitRow(t, ra.db, "a", 60, "selagi-terbuka")
		waitStatus(t, e.p, ra.srv(), healthmon.StatusSynced)
		e.promotePlannedTo(t, ra)
		execSQL(t, ra.db, "INSERT INTO a.t VALUES (61, 'di-master-baru')")
		waitRow(t, rb.db, "a", 61, "di-master-baru")
		if role := readPin(t, m.agent.dir, mysql.RoleFile); role != "quarantined" {
			t.Fatalf("the old master's role pin = %q after the promote", role)
		}
		e.wantOneWritable(t, ra.name)
	})
}

// startPanelQuarantined builds the state of spec 6 row 5: a planned promote
// opened A, whose mysqld then died before the panel heard it (the job ends
// partial, M locked for A). A comes back writable and the panel's own
// quarantine step reaches M (mysql.quarantine, as the promote's swap sends
// it): M's agent reads A writable at the address of the lock, so the lock
// marker stays a lock for A (5.3 item 3) and M's guard leaves it. A then takes
// a transaction of its own (row 70) and is locked again, both flags ON. It
// returns the topology, the job, its id and the lock.
func startPanelQuarantined(t *testing.T) (*e2ePromoteTopology, store.Job, string, string) {
	t.Helper()
	e, job, id := startSilentSent(t, nil)
	m, ra := e.master, e.ra
	e.candidateBack(t)
	lock := wantLockFor(t, m, ra)
	var res proto.QuarantineResult
	if err := e.p.Hub.Call(context.Background(), m.srv(), "mysql.quarantine", proto.QuarantineParams{NewMaster: e.peerOf(t, ra)}, &res); err != nil || !res.Applied {
		t.Fatalf("the panel's quarantine of M = %+v, %v; want applied", res, err)
	}
	if got := markerOf(t, m.db); got != lock {
		t.Fatalf("the marker on M after the panel's quarantine is %q, want the lock %q kept", got, lock)
	}
	if role := readPin(t, m.agent.dir, mysql.RoleFile); role != "quarantined" {
		t.Fatalf("M's role pin = %q after the quarantine", role)
	}
	// The guard of M (next rounds) leaves the kept lock alone.
	time.Sleep(2 * e2eCheckEvery)
	if got := markerOf(t, m.db); got != lock {
		t.Fatalf("the marker on M after the guard's rounds is %q, want the lock %q kept", got, lock)
	}
	execSQL(t, ra.db, "INSERT INTO a.t VALUES (70, 'tulis-kandidat')", "SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
	if ro, sro := flagsOf(t, ra.db); ro != "ON" || sro != "ON" {
		t.Fatalf("A reads %s, %s after it was locked again; want ON, ON", ro, sro)
	}
	return e, job, id, lock
}

// TestE2EMarkerPanelQuarantineThenAgentFinishes (spec 6 row 5, 5.2): from
// the state of startPanelQuarantined the promote is sent to A again (the
// request "Teruskan promote" sends to the agent). A's agent finishes it under
// the finishing rule: M's marker, kept by the panel's quarantine, is the key
// of A's live record, so there is no P304, P308, P319, P324 or P264; A
// becomes the master with its own row, keeps no record, and M stays
// quarantined with exactly one server taking writes.
func TestE2EMarkerPanelQuarantineThenAgentFinishes(t *testing.T) {
	skipWithoutE2E(t)
	e, _, _, lock := startPanelQuarantined(t)
	m, ra := e.master, e.ra
	state, errText, log := e.directPromoteLog(t, ra, m, proto.PromotePlanned)
	if state != "succeeded" {
		t.Fatalf("promote of the locked-again A under the kept lock: state %q: %s\n%s", state, errText, log)
	}
	for _, bad := range []string{text5b3cP304, text5b3cP319, text5b3cP324, text5b3cP369, text5b3cP370, text5b3cP385} {
		if strings.Contains(log+errText, fmt.Sprintf(bad, m.addr())) {
			t.Fatalf("a marker refusal appeared:\n%s", log)
		}
	}
	waitVar(t, ra.db, "super_read_only", "OFF")
	if _, rec, _ := mustPins(t, ra.agent.dir).ReadPromoting(); rec {
		t.Fatalf("A still has a promote record after the promote")
	}
	if role := readPin(t, ra.agent.dir, mysql.RoleFile); role != "master" {
		t.Fatalf("A's role pin = %q after the promote", role)
	}
	if n := countRows(t, ra.db, "SELECT COUNT(*) FROM a.t WHERE id = 70"); n != 1 {
		t.Fatalf("A's own row after the promote: count %d", n)
	}
	if got := markerOf(t, m.db); got != lock {
		t.Fatalf("the marker on M changed from %q to %q", lock, got)
	}
	// The panel was not told (the job stays partial): M's own state is what
	// is checked.
	if role := readPin(t, m.agent.dir, mysql.RoleFile); role != "quarantined" {
		t.Fatalf("M's role pin = %q after the promote", role)
	}
	e.wantOneWritable(t, ra.name)
}

// TestE2EMarkerPanelQuarantineThenContinue (spec 12, "promote biasa dengan
// karantina panel lebih dulu, lalu A dikunci lagi dan Teruskan promote tuntas
// lewat agent"): the same state, finished with the panel's button.
func TestE2EMarkerPanelQuarantineThenContinue(t *testing.T) {
	skipWithoutE2E(t)
	e, job, id, _ := startPanelQuarantined(t)
	m, ra, rb := e.master, e.ra, e.rb
	time.Sleep(sentBoxFresh)
	status, body := e.pressUlangi(t, job)
	if page := boxTextOf(body); status != http.StatusConflict || !strings.Contains(page, "Teruskan promote ke "+ra.name) {
		t.Fatalf("Ulangi with A locked again = %d, want the box with Teruskan promote:\n%s", status, page)
	}
	page := e.ui.get("/jobs/" + id)
	cm := regexp.MustCompile(`name="own_count" value="(\d+)"`).FindStringSubmatch(page)
	if cm == nil {
		t.Fatalf("job page has no own_count field:\n%s", pageText(page))
	}
	status, body = e.ui.post("/jobs/"+id+"/continue-promote", url.Values{"own_count": {cm[1]}, "backup_ack": {"1"},
		"confirm_token": {e.ui.confirmToken("job_continue_promote:"+id, "job", job.ServerID)}})
	if status != http.StatusSeeOther {
		refusal := pageText(body)
		t.Fatalf("Teruskan promote = %d:\n%s", status, trunc(refusal, 1500))
	}
	done := waitJob(t, e.p, id, e2ePromoteTimeout, nil)
	log := jobLogText(t, e.p, id)
	if done.Status != store.JobSucceeded {
		t.Fatalf("the continued promote ended %s: %s\n%s", done.Status, done.Error, log)
	}
	for _, bad := range []string{text5b3cP304, text5b3cP319, text5b3cP324, text5b3cP369, text5b3cP370, text5b3cP385} {
		if strings.Contains(log, redact.Quotes(fmt.Sprintf(bad, m.addr()))) {
			t.Fatalf("a marker refusal is in the job log:\n%s", log)
		}
	}
	e.wantPromoted(t, ra, m, rb, 71)
	e.wantQuarantined(t, m)
	e.wantOneWritable(t, ra.name)
}

// bootOf is the second db's mysqld started, as the marker's start time
// reads it (UNIX_TIMESTAMP() less Uptime).
func bootOf(t *testing.T, db *sql.DB) int64 {
	t.Helper()
	var boot int64
	if err := db.QueryRow("SELECT UNIX_TIMESTAMP() - CAST(VARIABLE_VALUE AS SIGNED) FROM performance_schema.global_status " +
		"WHERE VARIABLE_NAME = 'Uptime'").Scan(&boot); err != nil {
		t.Fatal(err)
	}
	return boot
}

// TestE2EMarkerReusedMasterNoRestart (spec 6 row 13): M is promoted away
// from (A becomes the master), rebuilt as a replica of A and promoted back
// (its start lock is released without a restart), then promoted away from
// again, to B, with no restart of its MySQL in between. The marker the
// second lock writes carries the start time of the MySQL that has been
// running since the rebuild, and the promote passes.
func TestE2EMarkerReusedMasterNoRestart(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	m, ra, rb := e.master, e.ra, e.rb
	e.promotePlannedTo(t, ra)
	e.rebuildOldMaster(t, ra, m, 62, false)

	// A is the master now, M its replica: swap the topology's names so the
	// helpers take A as the master.
	e.master, e.ra = ra, m
	e.waitReplicasSeen(t)
	// The rebuilt server's start lock is released by its agent (within a
	// minute of read-only being persisted); the promote screen offers it
	// only then.
	waitForWithin(t, 3*time.Minute, "the start lock of the rebuilt M to be released", func() bool {
		line, file := startLockOnDisk(t, m)
		return !line && !file
	})
	// The promote screen judges M from the panel's last report of it, and the
	// agent reports the release only on its next check, so wait for a report
	// received after the release that shows no start lock.
	released := time.Now()
	waitForWithin(t, 3*e2eCheckEvery, "a report of the rebuilt M without the start lock", func() bool {
		v, ok := e.p.Monitor.View(m.srv())
		return ok && v.Snap != nil && !v.ReceivedAt.Before(released) &&
			(v.Snap.StartLock == nil || !v.Snap.StartLock.Present)
	})
	e.promotePlannedTo(t, m)
	e.wantOneWritable(t, m.name)
	bootAfterPromote := bootOf(t, m.db)
	uptime := func() int {
		var up int
		if err := m.db.QueryRow("SELECT CAST(VARIABLE_VALUE AS SIGNED) FROM performance_schema.global_status WHERE VARIABLE_NAME = 'Uptime'").Scan(&up); err != nil {
			t.Fatal(err)
		}
		return up
	}
	upBefore := uptime()
	// M is the master again (A quarantined): the panel asks for A to be
	// rebuilt before another promote. Then lock M again for B, with no
	// restart of M's MySQL.
	e.master, e.ra = m, ra
	e.rebuildOldMaster(t, m, ra, 63, false)
	waitStatus(t, e.p, m.srv(), healthmon.StatusHealthy)
	e.waitReplicasSeen(t)
	id, _ := e.startPromote(t, rb, proto.PromotePlanned, nil)
	if job := waitJob(t, e.p, id, e2ePromoteTimeout, nil); job.Status != store.JobSucceeded {
		t.Fatalf("the promote of B from the reused M ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, e.p, id))
	}
	if upAfter := uptime(); upAfter < upBefore {
		t.Fatalf("M's MySQL restarted between the two locks (uptime %d, then %d)", upBefore, upAfter)
	}
	if got := bootOf(t, m.db); got < bootAfterPromote-2 || got > bootAfterPromote+2 {
		t.Fatalf("M's start time moved from %d to %d", bootAfterPromote, got)
	}
	// M's marker is the lock for B with the start time of this MySQL, kept
	// by the panel's quarantine (B was read writable).
	lock := wantLockFor(t, m, rb)
	var bootHex string
	// dbp-<uuid>-<nonce>-<boot>-u
	if parts := strings.Split(lock, "-"); len(parts) == 5 && parts[4] == "u" {
		bootHex = parts[3]
	}
	var markBoot int64
	if _, err := fmt.Sscanf(bootHex, "%x", &markBoot); err != nil || markBoot < bootAfterPromote-2 || markBoot > bootAfterPromote+2 {
		t.Fatalf("the lock %q carries start time %q (%d), want the MySQL's %d", lock, bootHex, markBoot, bootAfterPromote)
	}
	e.wantOneWritable(t, rb.name)
	e.wantQuarantined(t, m)
}

// TestE2EMarkerLoadedReplicaHasNoCopiedLock (spec 5.3 item 5, C7b): M is
// locked for A (its marker names A) and B is resynced from M. M is locked by
// its agent (mysql.lockForPromote, as the promote's first step, without a
// promote job), so the panel does not know the lock and the resync starts.
// No copy can come from M while it refuses writes, since the copy's accounts
// are made there: the job stops at the account step, B untouched and M still
// locked and marked for A. Once root has opened M, Ulangi copies B,
// and B's own marker is dbp-nobody or none: never the lock for A, which only
// M's agent may write. That a load from a master holding an armed marker
// leaves no copied lock is proven on the agent
// (TestReplicaLoadEndsWithNoCopiedLockMarker, replica_marker_test.go).
func TestE2EMarkerLoadedReplicaHasNoCopiedLock(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	m, ra, rb := e.master, e.ra, e.rb
	e.waitReplicasSeen(t)
	e.lockMasterFor(t, ra)
	lock := wantLockFor(t, m, ra)
	if got := markerOf(t, rb.db); got != "" {
		t.Fatalf("B has the marker %q before the resync; a replica never writes one", got)
	}
	boot := bootOf(t, rb.db)

	id := e.startResync(t, rb)
	job, log := e.followJob(t, id)
	if job.Status != store.JobFailed || !strings.HasPrefix(job.Error, "Akun untuk replika belum bisa dibuat di master "+m.name+
		": MySQL di sana sedang hanya-baca") || !strings.Contains(job.Error, "Belum ada data yang diubah.") {
		t.Fatalf("Resync ulang of B from the locked M ended %s: %s\n%s", job.Status, job.Error, log)
	}
	if got := markerOf(t, rb.db); got != "" {
		t.Fatalf("B has the marker %q after the refused resync", got)
	}
	if ro, sro := flagsOf(t, rb.db); ro != "ON" || sro != "ON" {
		t.Fatalf("B reads %s, %s after the refused resync; want ON, ON", ro, sro)
	}
	if got := bootOf(t, rb.db); got < boot-2 || got > boot+2 {
		t.Fatalf("B's MySQL was restarted by the refused resync")
	}
	if got := markerOf(t, m.db); got != lock {
		t.Fatalf("the marker on M changed from %q to %q", lock, got)
	}
	if ro, sro := flagsOf(t, m.db); ro != "ON" || sro != "ON" {
		t.Fatalf("M reads %s, %s after the refused resync; want ON, ON", ro, sro)
	}

	// The exit the text names. There is no promote job here, and M's agent
	// refuses the page's button while a promote lock stands, so it is
	// root's command; then Ulangi.
	if err := e.p.Orchestrator.UnlockMaster(context.Background(), m.srv()); err == nil {
		t.Fatal("Buka kunci master opened a promote lock")
	}
	runCLI(t, m, 0, "unlock-master", "--ya")
	if err := e.p.Orchestrator.Retry(id, orchestrator.JobAck{Confirmed: true}); err != nil {
		t.Fatalf("Ulangi: %v", err)
	}
	job, log = e.followJob(t, id)
	if job.Status != store.JobSucceeded {
		t.Fatalf("Ulangi of the resync ended %s: %s\n%s", job.Status, job.Error, log)
	}
	got := markerOf(t, rb.db)
	if got != "" && got != "dbp-nobody" {
		t.Fatalf("B's marker after the resync from M is %q, want dbp-nobody or none", got)
	}
	if strings.Contains(got, uuidOf(t, ra.db)) {
		t.Fatalf("B's marker %q names A", got)
	}
	t.Logf("B's marker after the resync: %q", got)
	// B is a replica of M again, read-only and without a record.
	waitStatus(t, e.p, rb.srv(), healthmon.StatusSynced)
	if ro, sro := flagsOf(t, rb.db); ro != "ON" || sro != "ON" {
		t.Fatalf("B reads %s, %s after the resync; want ON, ON", ro, sro)
	}
	if role := readPin(t, rb.agent.dir, mysql.RoleFile); role != "replica" {
		t.Fatalf("B's role pin = %q after the resync", role)
	}
}
