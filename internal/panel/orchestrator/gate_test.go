package orchestrator

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/hub"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// gateRig is a prepared master db-master (10.0.0.1) with a certificate, a
// backup folder and a ready verified replica db-replica; db-target is a
// server outside the topology with MySQL connected (Buat replika) and
// db-old another (the old master of Bangun ulang). Every agent is online
// at the panel's version, logs in as dbpanel, and reports a healthy
// snapshot taken now; both settings marks are set. Every row of every
// action is then green.
type gateRig struct {
	e                *env
	h                *fakeHealth
	m, rep, tgt, old *fakeAgent
	topo             store.Topology
	clockMu          sync.Mutex
	clock            time.Time
	probeMu          sync.Mutex
	probes           []string // the host:port of each port probe
	probeOpen        bool
	probeWait        chan struct{} // when set, each probe waits for it
}

const gateVersion = "1.4.0"

func newGateRig(t *testing.T) *gateRig {
	t.Helper()
	e := newEnv(t)
	g := &gateRig{e: e, h: &fakeHealth{views: map[int64]monitor.View{}}, clock: time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)}
	e.r.d.Health = g.h
	e.r.d.Version = gateVersion
	e.r.now = g.now
	e.r.d.PortProbe = g.probe
	g.m, g.topo = e.readyMaster("db-master")
	g.rep = e.agent("db-replica", "10.0.0.2")
	g.tgt = e.agent("db-target", "10.0.0.3")
	g.old = e.agent("db-old", "10.0.0.4")
	if _, err := e.st.AddReplica(g.topo.ID, g.rep.id, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetReplicaState(g.rep.id, store.ReplicaReady, ""); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetReplicaTLSVerified(g.rep.id, true); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetServerTLS(store.ServerTLS{ServerID: g.m.id, CertSerial: "01", NotAfter: g.clock.AddDate(1, 0, 0),
		InstalledAt: g.clock}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetServerBackup(g.m.id, "/srv/backup", 0); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{store.SettingAuditForwardedAt, store.SettingPanelKeyBackedUpAt} {
		if err := e.st.SetSetting(k, g.clock.Format(time.RFC3339)); err != nil {
			t.Fatal(err)
		}
	}
	for _, fa := range []*fakeAgent{g.m, g.rep, g.tgt, g.old} {
		if err := e.st.UpdateProbe(fa.id, proto.ProbeResult{Hostname: fa.name}, gateVersion, g.clock); err != nil {
			t.Fatal(err)
		}
		g.setAccount(fa, true, "dbpanel@localhost")
		pin := "replica"
		if fa == g.m {
			pin = "master"
		}
		g.h.set(fa.id, g.goodView(pin))
	}
	return g
}

func (g *gateRig) now() time.Time {
	g.clockMu.Lock()
	defer g.clockMu.Unlock()
	return g.clock
}

func (g *gateRig) advance(d time.Duration) {
	g.clockMu.Lock()
	g.clock = g.clock.Add(d)
	g.clockMu.Unlock()
}

func (g *gateRig) probe(ctx context.Context, hostPort string) bool {
	g.probeMu.Lock()
	g.probes = append(g.probes, hostPort)
	open, wait := g.probeOpen, g.probeWait
	g.probeMu.Unlock()
	if wait != nil {
		select {
		case <-wait:
		case <-ctx.Done():
		}
	}
	return open
}

func (g *gateRig) probed() []string {
	g.probeMu.Lock()
	defer g.probeMu.Unlock()
	return slices.Clone(g.probes)
}

// goodView is a healthy report taken now: role pin, the agent's clock
// equal to the panel's, performance_schema on, the disk half full and a
// backup file an hour old.
func (g *gateRig) goodView(pin string) monitor.View {
	now := g.now()
	perf := true
	return monitor.View{Status: monitor.Status{Code: monitor.StatusHealthy}, ReceivedAt: now,
		Snap: &proto.HealthSnapshot{MySQLOK: true, RolePin: pin, ClockUnixMS: now.UnixMilli(), PerfSchema: &perf,
			DiskTotal: 1000, DiskFree: 500, Backup: &proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 3600, NewestSize: 1024}}}
}

// snap changes the snapshot of fa's last report.
func (g *gateRig) snap(fa *fakeAgent, change func(*proto.HealthSnapshot)) {
	v, _ := g.h.View(fa.id)
	s := *v.Snap
	change(&s)
	v.Snap = &s
	g.h.set(fa.id, v)
}

func (g *gateRig) setAccount(fa *fakeAgent, connected bool, account string) {
	g.e.t.Helper()
	inv, err := g.e.st.GetInventory(fa.id)
	if errors.Is(err, store.ErrNotFound) {
		inv = store.Inventory{ServerID: fa.id, Version: "8.4.3", Series: "8.4", UpdatedAt: g.now()}
	} else if err != nil {
		g.e.t.Fatal(err)
	}
	inv.Connected, inv.Account = connected, account
	if err := g.e.st.SetInventory(inv); err != nil {
		g.e.t.Fatal(err)
	}
}

// input is the rig's usual input for action.
func (g *gateRig) input(action GateAction) GateInput {
	yes := true
	switch action {
	case GatePromotePlanned, GatePromoteEmergency, GateResync, GateAddDatabases, GateRemoveWithDrop:
		return GateInput{Action: action, MasterID: g.m.id, TargetID: g.rep.id}
	case GateCreateReplica:
		return GateInput{Action: action, MasterID: g.m.id, TargetID: g.tgt.id}
	case GateRebuildOldMaster:
		return GateInput{Action: action, MasterID: g.m.id, TargetID: g.old.id, Approval: &yes}
	}
	return GateInput{Action: action, MasterID: g.m.id}
}

func (g *gateRig) gate(in GateInput) GateResult {
	g.e.t.Helper()
	res, err := g.e.r.Gate(in)
	if err != nil {
		g.e.t.Fatalf("Gate(%+v): %v", in, err)
	}
	return res
}

// row is the row key of action's result.
func (g *gateRig) row(action GateAction, key string) GateRow {
	g.e.t.Helper()
	return gateRow(g.e.t, g.gate(g.input(action)), key)
}

func gateRow(t *testing.T, res GateResult, key string) GateRow {
	t.Helper()
	for _, r := range res.Rows {
		if r.Key == key {
			return r
		}
	}
	t.Fatalf("no row %s in %+v", key, res.Rows)
	return GateRow{}
}

func wantRow(t *testing.T, got GateRow, status GateStatus, detail, fix string) {
	t.Helper()
	if got.Status != status || got.Detail != detail || got.Fix != fix {
		t.Fatalf("row %s = {%v %q %q}\nwant {%v %q %q}", got.Key, got.Status, got.Detail, got.Fix, status, detail, fix)
	}
}

func wantGreen(t *testing.T, got GateRow) {
	t.Helper()
	wantRow(t, got, GateGreen, "", "")
}

var allGateActions = []GateAction{GatePromotePlanned, GatePromoteEmergency, GateCreateReplica, GateRebuildOldMaster,
	GateResync, GateAddDatabases, GateRemoveWithDrop, GatePrepareMaster}

func TestGateRowsPerAction(t *testing.T) {
	g := newGateRig(t)
	promote := []string{"agent_version", "master_pin", "clock", "tls", "account", "backup", "master_port", "audit_forward", "panel_key"}
	replica := []string{"agent_version", "master_pin", "disk", "account", "perf_schema"}
	want := map[GateAction][]string{
		GatePromotePlanned:   promote,
		GatePromoteEmergency: promote,
		GateCreateReplica:    replica,
		GateRebuildOldMaster: {"agent_version", "tls", "disk", "account", "perf_schema", "backup", "approval", "master_port",
			"audit_forward", "panel_key"},
		GateResync:         replica,
		GateAddDatabases:   replica,
		GateRemoveWithDrop: {"agent_version", "account"},
		GatePrepareMaster:  {"agent_version", "account", "former_replica"},
	}
	labels := map[string]string{"agent_version": "Versi agent", "master_pin": "Pin master", "clock": "Jam (clock)",
		"tls": "Pemeriksaan sertifikat TLS", "disk": "Ruang disk", "account": "Akun panel", "perf_schema": "performance_schema",
		"backup": "Cadangan (backup)", "approval": "Persetujuan di server", "master_port": "Port MySQL master",
		"audit_forward": "Log audit", "panel_key": "Cadangan panel.key", "former_replica": "Bekas replika"}
	for _, a := range allGateActions {
		res := g.gate(g.input(a))
		var keys []string
		for _, r := range res.Rows {
			keys = append(keys, r.Key)
			if r.Label != labels[r.Key] {
				t.Errorf("%s: row %s label %q, want %q", a, r.Key, r.Label, labels[r.Key])
			}
			if r.Status != GateGreen || r.Detail != "" || r.Fix != "" || r.NeedsAck {
				t.Errorf("%s: row %+v, want green", a, r)
			}
		}
		if !slices.Equal(keys, want[a]) {
			t.Errorf("%s: keys %v, want %v", a, keys, want[a])
		}
	}
	if _, err := g.e.r.Gate(GateInput{Action: "drop_everything", MasterID: g.m.id}); err == nil {
		t.Fatal("Gate accepted an unknown action")
	}
	if _, err := g.e.r.Gate(GateInput{Action: GateResync, MasterID: g.m.id, TargetID: 999}); err == nil {
		t.Fatal("Gate accepted an unknown server")
	}
	if _, err := g.e.r.Gate(GateInput{Action: GatePromotePlanned, MasterID: g.rep.id, TargetID: g.m.id}); err == nil {
		t.Fatal("Gate accepted a promote of a server that masters no topology")
	}
}

const (
	wantG1f = "Perbarui agent di server itu (Pasang ulang agent di halaman server), lalu muat ulang halaman ini."
	wantG2f = "Jalankan Siapkan master di halaman server itu. Bila baru saja dijalankan, klik Periksa sekarang di halaman " +
		"server, lalu muat ulang halaman ini."
	wantG3f = "Selaraskan jam server itu dan host panel dengan NTP (di server: timedatectl set-ntp true), klik Periksa " +
		"sekarang di halaman server, lalu muat ulang halaman ini."
	wantG4f = "Pasang sertifikat MySQL di halaman server master, lalu muat ulang halaman ini."
	// wantG4g is P551 for the rig's replica, wantG4gBoth for it and db-b.
	wantG4g     = "Buka halaman replika db-replica dan tekan Perbaiki sambungan replikasi."
	wantG4gBoth = wantG4g + " Buka halaman replika db-b dan tekan Perbaiki sambungan replikasi."
	wantG5f     = "Kosongkan ruang di server itu, klik Periksa sekarang di halaman server, lalu muat ulang halaman ini."
	wantG6f     = "Buat akun MySQL khusus panel lalu hubungkan lagi (Panduan, \"Memperbaiki baris merah\"). Bila akunnya " +
		"sudah diganti di server, klik Segarkan di kartu MySQL halaman server itu."
	wantG7f   = "Hapus performance_schema=OFF dari konfigurasi MySQL master, lalu restart MySQL master di jam sepi."
	wantG8f   = "Jalankan cadangan master, atau betulkan folder cadangan di halaman server master."
	wantG9f   = "Jalankan perintah di kotak Persetujuan di server pada halaman ini, lalu klik Periksa lagi."
	wantG11f  = "Batasi port itu di firewall master hanya untuk alamat replika."
	wantG12f  = "Teruskan journal host panel ke server lain (systemd-journal-upload), lalu tandai di Pengaturan."
	wantG8uf  = "Isi folder cadangan di halaman server master, atau pastikan sendiri ada cadangan terbaru."
	wantG10af = "Pastikan agent di server itu berjalan dan tersambung ke panel, lalu muat ulang halaman ini."
	wantG13f  = "Cadangkan panel.key (README, \"Cadangkan kunci panel\"), lalu tandai di Pengaturan."
	// wantT7 and wantT8 are T7 and T8 of the spec (5.11), word for word.
	wantT7 = "Ambang kritis diatur %d%%; gerbang menilai merah mulai 95%%."
	wantT8 = "Keadaan folder cadangan belum diketahui (folder baru diubah, atau agent master belum melapor). Centang " +
		"bila Anda sudah memastikan sendiri cadangan terbaru ada."
	// wantG10bAccountF is P41: the account row's fix while a connected
	// server's account is not reported (Ruling R40); %s is the names of those
	// servers, joined ", ".
	wantG10bAccountF = "Klik Segarkan di kartu MySQL halaman server %s, lalu muat ulang halaman ini."
)

func TestGateAgentVersion(t *testing.T) {
	g := newGateRig(t)
	if err := g.e.st.UpdateProbe(g.rep.id, proto.ProbeResult{}, "1.3.9", g.now()); err != nil {
		t.Fatal(err)
	}
	wantRow(t, g.row(GateResync, "agent_version"), GateRed, "Agent di db-replica versi 1.3.9, panel versi 1.4.0.", wantG1f)

	// Both servers: one sentence each, the master's first.
	if err := g.e.st.UpdateProbe(g.m.id, proto.ProbeResult{}, "", g.now()); err != nil {
		t.Fatal(err)
	}
	wantRow(t, g.row(GateResync, "agent_version"), GateRed,
		"Versi agent di db-master belum diketahui. Agent di db-replica versi 1.3.9, panel versi 1.4.0.", wantG1f)

	// The agent's version is its own words: one line and cut at 32
	// characters.
	if err := g.e.st.UpdateProbe(g.rep.id, proto.ProbeResult{}, "9.9\nKlik "+strings.Repeat("x", 80), g.now()); err != nil {
		t.Fatal(err)
	}
	wantRow(t, g.row(GateRemoveWithDrop, "agent_version"), GateRed,
		"Agent di db-replica versi 9.9 Klik "+strings.Repeat("x", 25)+"…, panel versi 1.4.0.", wantG1f)

	// A panel without a version skips the check.
	g.e.r.d.Version = ""
	wantGreen(t, g.row(GateResync, "agent_version"))
}

func TestGateMasterPin(t *testing.T) {
	g := newGateRig(t)
	g.h.set(g.m.id, monitor.View{Status: monitor.Status{Code: monitor.StatusAwaitingReport}})
	wantRow(t, g.row(GatePromotePlanned, "master_pin"), GateRed,
		"Agent master db-master tidak melaporkan pin master (yang dilaporkan: tidak ada).", wantG2f)

	g.h.set(g.m.id, g.goodView("replica"))
	wantRow(t, g.row(GateCreateReplica, "master_pin"), GateRed,
		"Agent master db-master tidak melaporkan pin master (yang dilaporkan: replica).", wantG2f)

	g.h.set(g.m.id, g.goodView(""))
	wantRow(t, g.row(GateResync, "master_pin"), GateRed,
		"Agent master db-master tidak melaporkan pin master (yang dilaporkan: tidak ada).", wantG2f)

	g.h.set(g.m.id, g.goodView("quarantined"))
	wantRow(t, g.row(GateAddDatabases, "master_pin"), GateRed,
		"Agent master db-master tidak melaporkan pin master (yang dilaporkan: quarantined).", wantG2f)

	g.h.set(g.m.id, g.goodView("master"))
	wantGreen(t, g.row(GatePromotePlanned, "master_pin"))
}

// TestGateMasterPinContinuePromote: the continuation of a promote already
// sent to its candidate ("Teruskan promote") reads a live pin quarantined
// as green; every other verdict of the row, and every other action or a
// promote not sent yet, stays as it is.
func TestGateMasterPinContinuePromote(t *testing.T) {
	g := newGateRig(t)
	cont := func(action GateAction) GateRow {
		in := g.input(action)
		in.ContinueSent = true
		return gateRow(t, g.gate(in), "master_pin")
	}
	const redQuarantined = "Agent master db-master tidak melaporkan pin master (yang dilaporkan: quarantined)."

	g.h.set(g.m.id, g.goodView("quarantined"))
	wantGreen(t, cont(GatePromotePlanned))
	// Not the continuation: red as before, whatever the action.
	for _, a := range []GateAction{GatePromotePlanned, GatePromoteEmergency, GateResync, GateAddDatabases, GateCreateReplica} {
		wantRow(t, g.row(a, "master_pin"), GateRed, redQuarantined, wantG2f)
	}
	// The flag is read for the planned promote only.
	wantRow(t, cont(GatePromoteEmergency), GateRed, redQuarantined, wantG2f)
	wantRow(t, cont(GateResync), GateRed, redQuarantined, wantG2f)

	// The other verdicts are unchanged with the flag set.
	g.h.set(g.m.id, g.goodView("master"))
	wantGreen(t, cont(GatePromotePlanned))
	g.h.set(g.m.id, g.goodView("replica"))
	wantRow(t, cont(GatePromotePlanned), GateRed,
		"Agent master db-master tidak melaporkan pin master (yang dilaporkan: replica).", wantG2f)
	g.h.set(g.m.id, g.goodView(""))
	wantRow(t, cont(GatePromotePlanned), GateRed,
		"Agent master db-master tidak melaporkan pin master (yang dilaporkan: tidak ada).", wantG2f)
	g.h.set(g.m.id, g.goodView("quarantined\n"))
	wantRow(t, cont(GatePromotePlanned), GateRed,
		"Agent master db-master tidak melaporkan pin master (yang dilaporkan: tidak dikenal).", wantG2f)
	// A report that is not live (old, or young but backlog).
	g.h.set(g.m.id, g.goodView("quarantined"))
	g.advance(time.Hour)
	if got := cont(GatePromotePlanned); got.Status != GateRed || !strings.Contains(got.Detail, "Pin master belum terbaca dari laporan baru") {
		t.Fatalf("an old report with the flag = {%v %q}", got.Status, got.Detail)
	}
	g.h.set(g.m.id, g.goodView("quarantined"))
	v, _ := g.h.View(g.m.id)
	v.Backlog = true
	g.h.set(g.m.id, v)
	if got := cont(GatePromotePlanned); got.Status != GateRed || !strings.Contains(got.Detail, "Pin master belum terbaca dari laporan baru") {
		t.Fatalf("a backlog report with the flag = {%v %q}", got.Status, got.Detail)
	}
	// The agent away.
	g.h.set(g.m.id, g.goodView("quarantined"))
	g.m.detach()
	wantRow(t, cont(GatePromotePlanned), GateRed, "Pin master belum diketahui: agent db-master sedang tidak tersambung.", wantG10af)
}

// TestUnknownPinShownWithoutAgentText (R-192): G2a names a role pin the
// panel does not know "tidak dikenal", with nothing of the agent's value.
func TestUnknownPinShownWithoutAgentText(t *testing.T) {
	g := newGateRig(t)
	for _, pin := range []string{"mas\nter" + strings.Repeat("y", 40), "PINX", "Master", "master\u202e"} {
		g.h.set(g.m.id, g.goodView(pin))
		wantRow(t, g.row(GateAddDatabases, "master_pin"), GateRed,
			"Agent master db-master tidak melaporkan pin master (yang dilaporkan: tidak dikenal).", wantG2f)
	}
}

func TestGateClock(t *testing.T) {
	g := newGateRig(t)
	skew := func(fa *fakeAgent, d time.Duration) {
		g.snap(fa, func(s *proto.HealthSnapshot) { s.ClockUnixMS = g.now().Add(d).UnixMilli() })
	}
	skew(g.rep, 31*time.Second)
	wantRow(t, g.row(GatePromotePlanned, "clock"), GateRed,
		"Jam server db-replica berbeda 31 detik dari jam host panel (batas 30 detik).", wantG3f)
	skew(g.rep, 30*time.Second)
	wantGreen(t, g.row(GatePromotePlanned, "clock"))
	skew(g.rep, -31*time.Second)
	wantRow(t, g.row(GatePromoteEmergency, "clock"), GateRed,
		"Jam server db-replica berbeda 31 detik dari jam host panel (batas 30 detik).", wantG3f)
	skew(g.m, -3*time.Hour-50*time.Minute)
	wantRow(t, g.row(GatePromotePlanned, "clock"), GateRed,
		"Jam server db-master berbeda 3 jam dari jam host panel (batas 30 detik). "+
			"Jam server db-replica berbeda 31 detik dari jam host panel (batas 30 detik).", wantG3f)
}

func TestGateClockDiffWords(t *testing.T) {
	for _, c := range []struct {
		d    time.Duration
		want string
	}{
		{30*time.Second + time.Millisecond, "31 detik"},
		{31 * time.Second, "31 detik"},
		{-31 * time.Second, "31 detik"},
		{119*time.Second + 500*time.Millisecond, "120 detik"},
		{2 * time.Minute, "2 menit"},
		{5*time.Minute + 59*time.Second, "5 menit"},
		{-(119*time.Minute + 59*time.Second), "119 menit"},
		{2 * time.Hour, "2 jam"},
		{3*time.Hour + 59*time.Minute, "3 jam"},
	} {
		if got := clockDiffWords(c.d); got != c.want {
			t.Errorf("clockDiffWords(%v) = %q, want %q", c.d, got, c.want)
		}
	}
}

func TestGateClockIgnoresBacklogReport(t *testing.T) {
	g := newGateRig(t)
	g.snap(g.rep, func(s *proto.HealthSnapshot) { s.ClockUnixMS = g.now().Add(10 * time.Minute).UnixMilli() })
	v, _ := g.h.View(g.rep.id)
	v.Backlog = true
	g.h.set(g.rep.id, v)
	wantRow(t, g.row(GatePromotePlanned, "clock"), GateYellow,
		"Jam (clock) belum diketahui: agent db-replica belum melaporkannya.", "")
}

func TestGateTLS(t *testing.T) {
	g := newGateRig(t)
	// A ready replica that does not verify the master's certificate: red
	// on promote only. Its report shows the channel to the master.
	g.snap(g.rep, func(s *proto.HealthSnapshot) {
		s.Replica = &proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes", SourceHost: "10.0.0.1", SourcePort: 3306}
	})
	if err := g.e.st.SetReplicaTLSVerified(g.rep.id, false); err != nil {
		t.Fatal(err)
	}
	wantRow(t, g.row(GatePromotePlanned, "tls"), GateRed, "Replika db-replica belum memeriksa sertifikat master.", wantG4g)
	wantGreen(t, g.row(GateRebuildOldMaster, "tls"))
	if err := g.e.st.SetReplicaState(g.rep.id, store.ReplicaAttention, ""); err != nil {
		t.Fatal(err)
	}
	b := g.e.agent("db-b", "10.0.0.5")
	if _, err := g.e.st.AddReplica(g.topo.ID, b.id, nil); err != nil {
		t.Fatal(err)
	}
	if err := g.e.st.SetReplicaState(b.id, store.ReplicaReady, ""); err != nil {
		t.Fatal(err)
	}
	wantRow(t, g.row(GatePromoteEmergency, "tls"), GateRed,
		"Replika db-replica, db-b belum memeriksa sertifikat master.", wantG4gBoth)

	// One that needs repointing is not counted.
	for _, id := range []int64{g.rep.id, b.id} {
		if err := g.e.st.SetReplicaState(id, store.ReplicaNeedsRepoint, ""); err != nil {
			t.Fatal(err)
		}
	}
	wantGreen(t, g.row(GatePromotePlanned, "tls"))

	// No certificate on the master.
	db, err := sql.Open("sqlite", "file:"+g.e.dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`DELETE FROM server_tls WHERE server_id = ?`, g.m.id); err != nil {
		t.Fatal(err)
	}
	wantRow(t, g.row(GateRebuildOldMaster, "tls"), GateRed, "Master db-master belum punya sertifikat MySQL dari panel.", wantG4f)
	if err := g.e.st.SetReplicaState(b.id, store.ReplicaReady, ""); err != nil {
		t.Fatal(err)
	}
	wantRow(t, g.row(GatePromotePlanned, "tls"), GateRed,
		"Master db-master belum punya sertifikat MySQL dari panel. Replika db-b belum memeriksa sertifikat master.", wantG4f)
}

func TestReplicaUnverified(t *testing.T) {
	for _, c := range []struct {
		state    string
		verified bool
		want     bool
	}{
		{store.ReplicaReady, false, true},
		{store.ReplicaAttention, false, true},
		{store.ReplicaReady, true, false},
		{store.ReplicaNeedsRepoint, false, false},
		{store.ReplicaNeedsRebuild, false, false},
	} {
		if got := ReplicaUnverified(store.Replica{State: c.state, TLSVerified: c.verified}); got != c.want {
			t.Errorf("ReplicaUnverified(%s, verified %v) = %v", c.state, c.verified, got)
		}
	}
}

func TestGateDisk(t *testing.T) {
	g := newGateRig(t)
	g.snap(g.rep, func(s *proto.HealthSnapshot) { s.DiskFree = 50 })
	wantRow(t, g.row(GateResync, "disk"), GateRed, "Disk db-replica terpakai 95% (ambang kritis 95%).", wantG5f)
	g.snap(g.rep, func(s *proto.HealthSnapshot) { s.DiskFree = 51 })
	wantGreen(t, g.row(GateResync, "disk"))

	if err := g.e.st.SetSetting(store.SettingDiskWarn, "80"); err != nil {
		t.Fatal(err)
	}
	if err := g.e.st.SetSetting(store.SettingDiskCrit, "90"); err != nil {
		t.Fatal(err)
	}
	g.snap(g.m, func(s *proto.HealthSnapshot) { s.DiskFree = 80 })
	wantRow(t, g.row(GateAddDatabases, "disk"), GateRed,
		"Disk db-master terpakai 92% (ambang kritis 90%). Disk db-replica terpakai 94% (ambang kritis 90%).", wantG5f)

	// Rebuild judges the new master and the old one.
	g.snap(g.rep, func(s *proto.HealthSnapshot) { s.DiskFree = 500 })
	g.snap(g.old, func(s *proto.HealthSnapshot) { s.DiskFree = 0 })
	wantRow(t, g.row(GateRebuildOldMaster, "disk"), GateRed,
		"Disk db-master terpakai 92% (ambang kritis 90%). Disk db-old terpakai 100% (ambang kritis 90%).", wantG5f)

	// Red first, then the server not yet known.
	g.snap(g.m, func(s *proto.HealthSnapshot) { s.DiskTotal = 0 })
	wantRow(t, g.row(GateRebuildOldMaster, "disk"), GateRed,
		"Disk db-old terpakai 100% (ambang kritis 90%). Ruang disk belum diketahui: agent db-master belum melaporkannya.", wantG5f)
}

// TestGateDiskCeiling (spec 5.1, T7): the disk row is red from the lower
// of the critical threshold and 95%, so raising the threshold does not
// turn the row off; above 95 the row says so.
func TestGateDiskCeiling(t *testing.T) {
	g := newGateRig(t)
	setCrit := func(warn, crit string) {
		t.Helper()
		for k, v := range map[string]string{store.SettingDiskWarn: warn, store.SettingDiskCrit: crit} {
			if err := g.e.st.SetSetting(k, v); err != nil {
				t.Fatal(err)
			}
		}
	}
	setCrit("90", "99")
	g.snap(g.rep, func(s *proto.HealthSnapshot) { s.DiskFree = 40 })
	wantRow(t, g.row(GateResync, "disk"), GateRed,
		"Disk db-replica terpakai 96% (ambang kritis 99%). "+fmt.Sprintf(wantT7, 99), wantG5f)
	g.snap(g.rep, func(s *proto.HealthSnapshot) { s.DiskFree = 60 })
	wantGreen(t, g.row(GateResync, "disk"))

	setCrit("80", "90")
	g.snap(g.rep, func(s *proto.HealthSnapshot) { s.DiskFree = 80 })
	wantRow(t, g.row(GateResync, "disk"), GateRed, "Disk db-replica terpakai 92% (ambang kritis 90%).", wantG5f)
}

// TestBackupAckOnUnknownFolderState (spec 5.1, T8): a folder set whose
// state the panel does not know yet (pending, or no backup state in a
// connected agent's report) asks for the tick on a planned promote and a
// rebuild.
func TestBackupAckOnUnknownFolderState(t *testing.T) {
	for _, b := range []*proto.BackupState{{Status: proto.BackupPending}, nil} {
		g := newGateRig(t)
		g.snap(g.m, func(s *proto.HealthSnapshot) { s.Backup = b })
		for _, a := range allGateActions {
			res := g.gate(g.input(a))
			want := a == GatePromotePlanned || a == GateRebuildOldMaster
			if res.NeedsBackupAck() != want {
				t.Errorf("backup %+v, %s: NeedsBackupAck = %v, want %v", b, a, res.NeedsBackupAck(), want)
			}
			if want {
				wantRow(t, gateRow(t, res, "backup"), GateYellow, wantT8, "")
			}
		}
		if g.gate(g.input(GateCreateReplica)).NeedsBackupAck() {
			t.Errorf("backup %+v: Buat replika asks for the tick", b)
		}
	}
}

func TestGateAccountSplitsAtLastAt(t *testing.T) {
	g := newGateRig(t)
	for _, c := range []struct {
		account string
		red     bool
	}{
		{"root@localhost", true},
		{"root@%", true},
		{"a@b@localhost", false},
		{"root@b@localhost", false},
		{"rooter@localhost", false},
		{"Root@localhost", false},
		{"root", true},
	} {
		g.setAccount(g.m, true, c.account)
		got := g.row(GatePrepareMaster, "account")
		if c.red {
			wantRow(t, got, GateRed, "Agent di db-master masuk ke MySQL sebagai root.", wantG6f)
		} else {
			wantGreen(t, got)
		}
	}
	if got := gateAccountUser("a@b@localhost"); got != "a@b" {
		t.Fatalf("gateAccountUser = %q", got)
	}

	// Both servers judged; a connected inventory without the account is not
	// known yet.
	g.setAccount(g.m, true, "")
	g.setAccount(g.rep, true, "root@localhost")
	wantRow(t, g.row(GateResync, "account"), GateRed,
		"Agent di db-replica masuk ke MySQL sebagai root. Akun panel belum diketahui: agent db-master belum melaporkannya.", wantG6f)
	g.setAccount(g.rep, true, "dbpanel@localhost")
	wantRow(t, g.row(GateResync, "account"), GateYellow, "Akun panel belum diketahui: agent db-master belum melaporkannya.",
		fmt.Sprintf(wantG10bAccountF, "db-master"))
	wantRow(t, g.row(GatePrepareMaster, "account"), GateYellow, "Akun panel belum diketahui: agent db-master belum melaporkannya.",
		fmt.Sprintf(wantG10bAccountF, "db-master"))
}

// P41: the account row's fix names the connected servers whose account is
// not known yet, so on a row of two servers the operator knows which page
// to open; a server without a connected inventory is not named (Segarkan
// there does not read the account).
func TestAccountRowFixNamesServers(t *testing.T) {
	g := newGateRig(t)
	g.setAccount(g.m, true, "")
	g.setAccount(g.rep, true, "")
	wantRow(t, g.row(GateResync, "account"), GateYellow,
		"Akun panel belum diketahui: agent db-master belum melaporkannya. "+
			"Akun panel belum diketahui: agent db-replica belum melaporkannya.",
		"Klik Segarkan di kartu MySQL halaman server db-master, db-replica, lalu muat ulang halaman ini.")

	g.setAccount(g.m, false, "")
	wantRow(t, g.row(GateResync, "account"), GateYellow,
		"Akun panel belum diketahui: agent db-master belum melaporkannya. "+
			"Akun panel belum diketahui: agent db-replica belum melaporkannya.",
		"Klik Segarkan di kartu MySQL halaman server db-replica, lalu muat ulang halaman ini.")
}

// Ruling R30: only the target of Buat replika, whose MySQL may not be
// connected yet, is skipped without a connected inventory; for every other
// server a missing or unconnected inventory is not known yet (G10b).
func TestGateAccountSkippedForTargetWithoutMySQL(t *testing.T) {
	g := newGateRig(t)
	g.setAccount(g.tgt, false, "root@localhost")
	wantGreen(t, g.row(GateCreateReplica, "account"))

	bare := g.e.agent("db-bare", "10.0.0.6")
	if err := g.e.st.UpdateProbe(bare.id, proto.ProbeResult{}, gateVersion, g.now()); err != nil {
		t.Fatal(err)
	}
	res := g.gate(GateInput{Action: GateCreateReplica, MasterID: g.m.id, TargetID: bare.id})
	wantGreen(t, gateRow(t, res, "account"))
}

func TestGateAccountUnknownWithoutInventory(t *testing.T) {
	g := newGateRig(t)
	unknownOf := func(name string) string { return "Akun panel belum diketahui: agent " + name + " belum melaporkannya." }

	// The master of Buat replika, unconnected (its old account is not read).
	g.setAccount(g.m, false, "root@localhost")
	wantRow(t, g.row(GateCreateReplica, "account"), GateYellow, unknownOf("db-master"), "")
	wantRow(t, g.row(GatePrepareMaster, "account"), GateYellow, unknownOf("db-master"), "")
	wantRow(t, g.row(GatePromotePlanned, "account"), GateYellow, unknownOf("db-master"), "")
	g.setAccount(g.m, true, "dbpanel@localhost")

	// The target of the other actions, unconnected or without inventory.
	g.setAccount(g.rep, false, "dbpanel@localhost")
	for _, a := range []GateAction{GatePromotePlanned, GatePromoteEmergency, GateResync, GateAddDatabases, GateRemoveWithDrop} {
		wantRow(t, g.row(a, "account"), GateYellow, unknownOf("db-replica"), "")
	}
	bare := g.e.agent("db-bare", "10.0.0.6")
	if err := g.e.st.UpdateProbe(bare.id, proto.ProbeResult{}, gateVersion, g.now()); err != nil {
		t.Fatal(err)
	}
	g.h.set(bare.id, g.goodView("replica"))
	res := g.gate(GateInput{Action: GateRebuildOldMaster, MasterID: g.m.id, TargetID: bare.id, Approval: new(true)})
	wantRow(t, gateRow(t, res, "account"), GateYellow, unknownOf("db-bare"), "")
	res = g.gate(GateInput{Action: GateRemoveWithDrop, TargetID: bare.id})
	wantRow(t, gateRow(t, res, "account"), GateYellow, unknownOf("db-bare"), "")

	// A master without inventory, with a red target: red first.
	g.setAccount(g.rep, true, "root@localhost")
	res = g.gate(GateInput{Action: GateResync, MasterID: bare.id, TargetID: g.rep.id})
	wantRow(t, gateRow(t, res, "account"), GateRed,
		"Agent di db-replica masuk ke MySQL sebagai root. "+unknownOf("db-bare"), wantG6f)
}

func TestGatePerfSchema(t *testing.T) {
	g := newGateRig(t)
	off := false
	g.snap(g.m, func(s *proto.HealthSnapshot) { s.PerfSchema = &off })
	for _, a := range []GateAction{GateCreateReplica, GateRebuildOldMaster, GateResync, GateAddDatabases} {
		wantRow(t, g.row(a, "perf_schema"), GateRed, "performance_schema mati di master db-master.", wantG7f)
	}
	// Only the master's counts.
	g.snap(g.m, func(s *proto.HealthSnapshot) { s.PerfSchema = nil })
	g.snap(g.tgt, func(s *proto.HealthSnapshot) { s.PerfSchema = &off })
	wantRow(t, g.row(GateCreateReplica, "perf_schema"), GateYellow,
		"performance_schema belum diketahui: agent db-master belum melaporkannya.", "")
}

func TestGateBackup(t *testing.T) {
	g := newGateRig(t)
	backup := func(b *proto.BackupState) { g.snap(g.m, func(s *proto.HealthSnapshot) { s.Backup = b }) }

	backup(&proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 48*3600 + 1800, NewestSize: 10})
	wantRow(t, g.row(GatePromotePlanned, "backup"), GateRed,
		"Berkas terbaru di folder cadangan master db-master berumur lebih dari 48 jam (batas 48 jam).", wantG8f)
	// The row's own limit.
	if err := g.e.st.SetServerBackup(g.m.id, "/srv/backup", 24); err != nil {
		t.Fatal(err)
	}
	backup(&proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 24*3600 + 60, NewestSize: 10})
	wantRow(t, g.row(GatePromotePlanned, "backup"), GateRed,
		"Berkas terbaru di folder cadangan master db-master berumur lebih dari 24 jam (batas 24 jam).", wantG8f)
	backup(&proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 60, NewestSize: 0})
	wantRow(t, g.row(GatePromoteEmergency, "backup"), GateRed,
		"Berkas terbaru di folder cadangan master db-master kosong (0 byte).", wantG8f)
	backup(&proto.BackupState{Status: proto.BackupNone})
	wantRow(t, g.row(GatePromotePlanned, "backup"), GateRed, "Folder cadangan master db-master tidak berisi berkas.", wantG8f)
	backup(&proto.BackupState{Status: proto.BackupUnreadable, Reason: proto.BackupReasonDenied})
	wantRow(t, g.row(GatePromotePlanned, "backup"), GateRed,
		"Folder cadangan master db-master tidak bisa dibaca agent: izin ditolak.", wantG8f)
	backup(&proto.BackupState{Status: proto.BackupPending})
	wantRow(t, g.row(GatePromotePlanned, "backup"), GateYellow, wantT8, "")
	backup(nil)
	wantRow(t, g.row(GatePromotePlanned, "backup"), GateYellow, wantT8, "")
	// An emergency asks for no tick: its row keeps G10b.
	wantRow(t, g.row(GatePromoteEmergency, "backup"), GateYellow,
		"Cadangan (backup) belum diketahui: agent db-master belum melaporkannya.", "")
	backup(&proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 60, NewestSize: 10})
	wantGreen(t, g.row(GatePromotePlanned, "backup"))
	// A scan the entry limit cut short keeps its judgement; the red row's
	// detail says why it may be wrong (Ruling R39).
	backup(&proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 30 * 3600, NewestSize: 10, Truncated: true})
	wantRow(t, g.row(GatePromotePlanned, "backup"), GateRed,
		"Berkas terbaru di folder cadangan master db-master berumur 30 jam (batas 24 jam). "+monitor.BackupTruncatedText, wantG8f)
	backup(&proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 60, NewestSize: 10, Truncated: true})
	wantGreen(t, g.row(GatePromotePlanned, "backup"))

	// An offline master's last report is not judged (Ruling R25): its age
	// would grow by extrapolation alone.
	g.m.detach()
	wantRow(t, g.row(GatePromotePlanned, "backup"), GateYellow,
		"Cadangan (backup) belum diketahui: agent db-master sedang tidak tersambung.", wantG10af)
	g.m.attach()

	// Unset.
	if err := g.e.st.SetServerBackup(g.m.id, "", 0); err != nil {
		t.Fatal(err)
	}
	got := g.row(GatePromotePlanned, "backup")
	wantRow(t, got, GateYellow,
		"Folder cadangan master db-master belum diisi, jadi panel tidak bisa melihat umur cadangan.", wantG8uf)
	if !got.NeedsAck {
		t.Fatal("unset backup folder on a planned promote needs no ack")
	}

	// Rebuild judges the new master (the topology's), not the old one.
	if err := g.e.st.SetServerBackup(g.m.id, "/srv/backup", 0); err != nil {
		t.Fatal(err)
	}
	backup(&proto.BackupState{Status: proto.BackupNone})
	if err := g.e.st.SetServerBackup(g.old.id, "/srv/old", 0); err != nil {
		t.Fatal(err)
	}
	wantRow(t, g.row(GateRebuildOldMaster, "backup"), GateRed, "Folder cadangan master db-master tidak berisi berkas.", wantG8f)
	backup(&proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 60, NewestSize: 10})
	g.snap(g.old, func(s *proto.HealthSnapshot) { s.Backup = &proto.BackupState{Status: proto.BackupNone} })
	wantGreen(t, g.row(GateRebuildOldMaster, "backup"))
}

func TestGateNeedsBackupAck(t *testing.T) {
	g := newGateRig(t)
	if err := g.e.st.SetServerBackup(g.m.id, "", 0); err != nil {
		t.Fatal(err)
	}
	for _, a := range allGateActions {
		res := g.gate(g.input(a))
		want := a == GatePromotePlanned || a == GateRebuildOldMaster
		if res.NeedsBackupAck() != want {
			t.Errorf("%s: NeedsBackupAck = %v, want %v", a, res.NeedsBackupAck(), want)
		}
	}
	wantRow(t, g.row(GatePromoteEmergency, "backup"), GateYellow,
		"Folder cadangan master db-master belum diisi, jadi panel tidak bisa melihat umur cadangan.", wantG8uf)
}

func TestGateApproval(t *testing.T) {
	g := newGateRig(t)
	in := g.input(GateRebuildOldMaster)
	in.Approval = nil
	wantRow(t, gateRow(t, g.gate(in), "approval"), GateYellow, "Persetujuan di server db-old belum diperiksa.", wantG9f)
	no := false
	in.Approval = &no
	wantRow(t, gateRow(t, g.gate(in), "approval"), GateRed, "Belum disetujui di server db-old.", wantG9f)
	yes := true
	in.Approval = &yes
	wantGreen(t, gateRow(t, g.gate(in), "approval"))
}

func TestGateMarks(t *testing.T) {
	g := newGateRig(t)
	for _, k := range []string{store.SettingAuditForwardedAt, store.SettingPanelKeyBackedUpAt} {
		if err := g.e.st.SetSetting(k, ""); err != nil {
			t.Fatal(err)
		}
	}
	for _, a := range []GateAction{GatePromotePlanned, GatePromoteEmergency, GateRebuildOldMaster} {
		res := g.gate(g.input(a))
		wantRow(t, gateRow(t, res, "audit_forward"), GateYellow, "Log audit belum ditandai diteruskan ke server lain.", wantG12f)
		wantRow(t, gateRow(t, res, "panel_key"), GateYellow, "panel.key belum ditandai sudah dicadangkan.", wantG13f)
		if len(res.Red()) != 0 {
			t.Fatalf("%s: red rows %v", a, res.RedKeys())
		}
	}
}

func TestGateUnknownIsYellow(t *testing.T) {
	g := newGateRig(t)
	// The target's agent is away: its live rows are not known.
	g.tgt.detach()
	wantRow(t, g.row(GateCreateReplica, "disk"), GateYellow, "Ruang disk belum diketahui: agent db-target sedang tidak tersambung.", wantG10af)
	g.rep.detach()
	wantRow(t, g.row(GatePromotePlanned, "clock"), GateYellow,
		"Jam (clock) belum diketahui: agent db-replica sedang tidak tersambung.", wantG10af)
	// Connected, but its report lacks the value.
	g.snap(g.m, func(s *proto.HealthSnapshot) { s.PerfSchema = nil; s.ClockUnixMS = 0 })
	wantRow(t, g.row(GateResync, "perf_schema"), GateYellow,
		"performance_schema belum diketahui: agent db-master belum melaporkannya.", "")
	wantRow(t, g.row(GatePromotePlanned, "clock"), GateYellow,
		"Jam (clock) belum diketahui: agent db-master belum melaporkannya. "+
			"Jam (clock) belum diketahui: agent db-replica sedang tidak tersambung.", wantG10af)

	// Nothing known of any server at all: only the version and the pin are
	// red.
	for _, fa := range []*fakeAgent{g.m, g.rep, g.tgt, g.old} {
		fa.detach()
		g.h.set(fa.id, monitor.View{Status: monitor.Status{Code: monitor.StatusAgentOffline}})
	}
	for _, a := range allGateActions {
		in := g.input(a)
		in.Approval = nil
		res := g.gate(in)
		for _, r := range res.Red() {
			if r.Key != "agent_version" && r.Key != "master_pin" {
				t.Errorf("%s: row %s red: %q", a, r.Key, r.Detail)
			}
		}
		// The live rows are yellow, not merely not red.
		for _, r := range res.Rows {
			switch r.Key {
			case "clock", "disk", "perf_schema", "backup":
				if r.Status != GateYellow {
					t.Errorf("%s: row %s = %v %q, want yellow", a, r.Key, r.Status, r.Detail)
				}
			}
		}
	}
	wantRow(t, g.row(GateRebuildOldMaster, "disk"), GateYellow,
		"Ruang disk belum diketahui: agent db-master sedang tidak tersambung. "+
			"Ruang disk belum diketahui: agent db-old sedang tidak tersambung.", wantG10af)
}

func TestGateResultAndError(t *testing.T) {
	res := GateResult{Rows: []GateRow{
		{Key: "agent_version", Label: "Versi agent", Status: GateRed},
		{Key: "clock", Label: "Jam (clock)", Status: GateYellow},
		{Key: "master_pin", Label: "Pin master", Status: GateRed},
		{Key: "backup", Label: "Cadangan (backup)", Status: GateYellow, NeedsAck: true},
	}}
	if got := res.RedKeys(); !slices.Equal(got, []string{"agent_version", "master_pin"}) {
		t.Fatalf("RedKeys = %v", got)
	}
	if len(res.Red()) != 2 || !res.NeedsBackupAck() {
		t.Fatalf("Red = %v, NeedsBackupAck = %v", res.Red(), res.NeedsBackupAck())
	}
	if (GateResult{Rows: res.Rows[:3]}).NeedsBackupAck() {
		t.Fatal("NeedsBackupAck without a row that needs it")
	}
	var err error = &GateError{Rows: res.Rows}
	if err.Error() != "prasyarat belum terpenuhi: Versi agent, Pin master" {
		t.Fatalf("GateError = %q", err.Error())
	}
	if !errors.Is(err, ErrGateRed) || errors.Is(err, ErrBackupAck) {
		t.Fatal("GateError does not unwrap to ErrGateRed alone")
	}
	if ErrGateRed.Error() != "prasyarat belum terpenuhi" || ErrBackupAck.Error() != "centang cadangan belum diisi" {
		t.Fatalf("errors %q, %q", ErrGateRed, ErrBackupAck)
	}
}

// failConn is an agent connection that fails the test on any command.
type failConn struct{ t *testing.T }

func (c failConn) Call(_ context.Context, cmd string, _, _ any) error {
	c.t.Errorf("Gate called the agent: %s", cmd)
	return errors.New("no agent call expected")
}
func (c failConn) Close() error { return nil }

var _ hub.Conn = failConn{}

func TestGateMakesNoAgentCall(t *testing.T) {
	g := newGateRig(t)
	for _, fa := range []*fakeAgent{g.m, g.rep, g.tgt, g.old} {
		fa.detach()
		g.e.hub.Attach(fa.id, failConn{t})
	}
	jobs, err := g.e.st.ListJobs(100)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range allGateActions {
		g.gate(g.input(a))
	}
	if n := len(g.h.checked()); n != 0 {
		t.Fatalf("Gate asked the monitor for %d fresh reports", n)
	}
	after, err := g.e.st.ListJobs(100)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(jobs) {
		t.Fatalf("Gate created jobs: %d, was %d", len(after), len(jobs))
	}
}

// Ruling R26: no folder set is judged from the store first, whether or not
// the master's agent is connected; R25 (G10a) only when a folder is set.
func TestGateBackupUnsetWhileMasterOffline(t *testing.T) {
	g := newGateRig(t)
	if err := g.e.st.SetServerBackup(g.m.id, "", 0); err != nil {
		t.Fatal(err)
	}
	g.m.detach()
	for _, a := range allGateActions {
		res := g.gate(g.input(a))
		want := a == GatePromotePlanned || a == GateRebuildOldMaster
		if res.NeedsBackupAck() != want {
			t.Errorf("%s: NeedsBackupAck = %v, want %v", a, res.NeedsBackupAck(), want)
		}
	}
	for _, a := range []GateAction{GatePromotePlanned, GatePromoteEmergency, GateRebuildOldMaster} {
		wantRow(t, g.row(a, "backup"), GateYellow,
			"Folder cadangan master db-master belum diisi, jadi panel tidak bisa melihat umur cadangan.", wantG8uf)
	}

	if err := g.e.st.SetServerBackup(g.m.id, "/srv/backup", 0); err != nil {
		t.Fatal(err)
	}
	got := g.row(GatePromotePlanned, "backup")
	wantRow(t, got, GateYellow, "Cadangan (backup) belum diketahui: agent db-master sedang tidak tersambung.", wantG10af)
	if got.NeedsAck {
		t.Fatal("a set folder on an offline master asks for the tick")
	}
}

// Ruling R28: a yellow multi-server row names the G10a fix when one of its
// servers is away, and none when every unknown is only unreported (G10b).
func TestGateUnknownFix(t *testing.T) {
	g := newGateRig(t)
	g.snap(g.m, func(s *proto.HealthSnapshot) { s.DiskTotal = 0 })
	wantRow(t, g.row(GateResync, "disk"), GateYellow, "Ruang disk belum diketahui: agent db-master belum melaporkannya.", "")
	g.rep.detach()
	wantRow(t, g.row(GateResync, "disk"), GateYellow,
		"Ruang disk belum diketahui: agent db-master belum melaporkannya. "+
			"Ruang disk belum diketahui: agent db-replica sedang tidak tersambung.", wantG10af)
	// A red server keeps the red fix.
	g.snap(g.m, func(s *proto.HealthSnapshot) { s.DiskTotal, s.DiskFree = 100, 0 })
	wantRow(t, g.row(GateResync, "disk"), GateRed,
		"Disk db-master terpakai 100% (ambang kritis 95%). "+
			"Ruang disk belum diketahui: agent db-replica sedang tidak tersambung.", wantG5f)
	// Single-server rows too.
	g.m.detach()
	wantRow(t, g.row(GateResync, "perf_schema"), GateYellow,
		"performance_schema belum diketahui: agent db-master sedang tidak tersambung.", wantG10af)
}

// badView is a report taken at, by the panel's clock, whose clock, disk
// and performance_schema are all red when judged: the agent's clock five
// minutes ahead, the disk full and performance_schema off.
func (g *gateRig) badView(pin string, at time.Time) monitor.View {
	off := false
	return monitor.View{Status: monitor.Status{Code: monitor.StatusHealthy}, ReceivedAt: at,
		Snap: &proto.HealthSnapshot{MySQLOK: true, RolePin: pin, ClockUnixMS: at.Add(5 * time.Minute).UnixMilli(),
			PerfSchema: &off, DiskTotal: 100, DiskFree: 0,
			Backup: &proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 3600, NewestSize: 1024}}}
}

// TestGateRowsStaleReport (R-197, K43): the clock, disk and
// performance_schema rows judge the master only from a live report. An
// agent away is G10a, no report G10b, a report that is not live the
// yellow P33 with its age; a live report is judged.
func TestGateRowsStaleReport(t *testing.T) {
	rows := []struct {
		action GateAction
		key    string
		red    string
		fix    string
	}{
		{GatePromotePlanned, keyClock, "Jam server db-master berbeda 5 menit dari jam host panel (batas 30 detik).", wantG3f},
		{GateCreateReplica, keyDisk, "Disk db-master terpakai 100% (ambang kritis 95%).", wantG5f},
		{GateCreateReplica, keyPerfSchema, "performance_schema mati di master db-master.", wantG7f},
	}
	labels := map[string]string{keyClock: "Jam (clock)", keyDisk: "Ruang disk", keyPerfSchema: "performance_schema"}
	for _, row := range rows {
		label := labels[row.key]
		states := []struct {
			name   string
			set    func(g *gateRig)
			status GateStatus
			detail string
			fix    string
		}{
			{"offline", func(g *gateRig) { g.h.set(g.m.id, g.badView("master", g.now())); g.m.detach() }, GateYellow,
				label + " belum diketahui: agent db-master sedang tidak tersambung.", wantG10af},
			{"no report", func(g *gateRig) {
				g.h.set(g.m.id, monitor.View{Status: monitor.Status{Code: monitor.StatusHealthy}, ReceivedAt: g.now()})
			}, GateYellow, label + " belum diketahui: agent db-master belum melaporkannya.", ""},
			{"stale", func(g *gateRig) { g.h.set(g.m.id, g.badView("master", g.now().Add(-12*time.Minute))) }, GateYellow,
				label + " di db-master belum diketahui: laporan terakhir server ini sudah lama (12 menit lalu).", ""},
			{"live", func(g *gateRig) { g.h.set(g.m.id, g.badView("master", g.now())) }, GateRed, row.red, row.fix},
		}
		for _, s := range states {
			t.Run(row.key+"/"+s.name, func(t *testing.T) {
				g := newGateRig(t)
				s.set(g)
				wantRow(t, g.row(row.action, row.key), s.status, s.detail, s.fix)
			})
		}
	}
	// P33, word for word.
	g := newGateRig(t)
	g.h.set(g.m.id, g.badView("master", g.now().Add(-12*time.Minute)))
	wantRow(t, g.row(GateCreateReplica, keyDisk), GateYellow,
		"Ruang disk di db-master belum diketahui: laporan terakhir server ini sudah lama (12 menit lalu).", "")
	// The report comes in again: judged at once.
	g.h.set(g.m.id, g.badView("master", g.now()))
	wantRow(t, g.row(GateCreateReplica, keyDisk), GateRed, "Disk db-master terpakai 100% (ambang kritis 95%).", wantG5f)
}

// TestGateMasterPinStaleIsRedT23b (R-197, Ruling R80): a pin read from a
// report that is not live does not pass a planned promote: the row is
// red until a live report shows the pin again.
func TestGateMasterPinStaleIsRedT23b(t *testing.T) {
	g := newGateRig(t)
	stale := g.goodView("master")
	stale.ReceivedAt = g.now().Add(-12 * time.Minute)
	stale.Snap.ClockUnixMS = stale.ReceivedAt.UnixMilli()
	g.h.set(g.m.id, stale)
	want := "Pin master belum terbaca dari laporan baru (laporan terakhir 12 menit lalu). Muat ulang halaman ini sebentar lagi."
	for _, action := range []GateAction{GatePromotePlanned, GateCreateReplica, GateResync, GateAddDatabases} {
		wantRow(t, g.row(action, keyMasterPin), GateRed, want, wantG10af)
	}
	if _, err := g.e.r.refuseRedGate(g.input(GatePromotePlanned)); !errors.Is(err, ErrGateRed) {
		t.Fatalf("planned promote on a stale pin = %v, want ErrGateRed", err)
	}
	// Away with the same report: G10a, with its fix.
	g.m.detach()
	wantRow(t, g.row(GatePromotePlanned, keyMasterPin), GateRed,
		"Pin master belum diketahui: agent db-master sedang tidak tersambung.", wantG10af)
	g.m.attach()
	// A live report again: green.
	g.h.set(g.m.id, g.goodView("master"))
	wantGreen(t, g.row(GatePromotePlanned, keyMasterPin))
	if _, err := g.e.r.refuseRedGate(g.input(GatePromotePlanned)); err != nil {
		t.Fatalf("planned promote on a live pin = %v", err)
	}
}

// TestGateMasterPinNotLive (Ruling R80): the pin row on a master report
// that is not live, in its three states: (a) the agent away, G10a with
// its fix; (b) connected and the report older than StaleAfter, T23b with
// the G10a fix; (c) connected and the report young but not live (backlog,
// restored, dated ahead of the panel's clock), T23b without a fix. All
// red. No report at all stays G2a.
func TestGateMasterPinNotLive(t *testing.T) {
	const t23b = "Pin master belum terbaca dari laporan baru (laporan terakhir %s). Muat ulang halaman ini sebentar lagi."
	cases := []struct {
		name   string
		set    func(g *gateRig)
		detail string
		fix    string
	}{
		{"a/away", func(g *gateRig) {
			v := g.goodView("master")
			v.ReceivedAt = g.now().Add(-30 * time.Second)
			g.h.set(g.m.id, v)
			g.m.detach()
		}, "Pin master belum diketahui: agent db-master sedang tidak tersambung.", wantG10af},
		{"a/away and old", func(g *gateRig) {
			v := g.goodView("master")
			v.ReceivedAt = g.now().Add(-2 * time.Hour)
			g.h.set(g.m.id, v)
			g.m.detach()
		}, "Pin master belum diketahui: agent db-master sedang tidak tersambung.", wantG10af},
		{"b/old", func(g *gateRig) {
			v := g.goodView("master")
			v.ReceivedAt = g.now().Add(-12 * time.Minute)
			g.h.set(g.m.id, v)
		}, fmt.Sprintf(t23b, "12 menit lalu"), wantG10af},
		{"b/old restored", func(g *gateRig) {
			v := g.goodView("master")
			v.ReceivedAt, v.Restored = g.now().Add(-3*time.Hour), true
			g.h.set(g.m.id, v)
		}, fmt.Sprintf(t23b, "3 jam lalu"), wantG10af},
		{"c/backlog", func(g *gateRig) {
			v := g.goodView("master")
			v.ReceivedAt, v.Backlog = g.now().Add(-40*time.Second), true
			g.h.set(g.m.id, v)
		}, fmt.Sprintf(t23b, "40 detik lalu"), ""},
		{"c/restored", func(g *gateRig) {
			v := g.goodView("master")
			v.ReceivedAt, v.Restored = g.now().Add(-30*time.Second), true
			g.h.set(g.m.id, v)
		}, fmt.Sprintf(t23b, "30 detik lalu"), ""},
		{"c/ahead of the clock", func(g *gateRig) {
			v := g.goodView("master")
			v.ReceivedAt = g.now().Add(time.Minute)
			g.h.set(g.m.id, v)
		}, fmt.Sprintf(t23b, "0 detik lalu"), ""},
		{"no report", func(g *gateRig) {
			g.h.set(g.m.id, monitor.View{Status: monitor.Status{Code: monitor.StatusHealthy}, ReceivedAt: g.now()})
		}, "Agent master db-master tidak melaporkan pin master (yang dilaporkan: tidak ada).", wantG2f},
		// The agent away and no report at all: G10a with its fix, not
		// G2a, whose fix (re-pair the agent) is not the way out.
		{"a/away, no report", func(g *gateRig) {
			g.h.set(g.m.id, monitor.View{Status: monitor.Status{Code: monitor.StatusAwaitingReport}})
			g.m.detach()
		}, "Pin master belum diketahui: agent db-master sedang tidak tersambung.", wantG10af},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := newGateRig(t)
			tc.set(g)
			for _, action := range []GateAction{GatePromotePlanned, GateResync} {
				wantRow(t, g.row(action, keyMasterPin), GateRed, tc.detail, tc.fix)
			}
		})
	}
}

// TestGateRedOnlyPinNamesExit (Ruling R80, finding I-1): pages that list
// red rows only (the Resync dialog, Tambah database, a job's Ulangi and
// Setujui) show, with the master's agent away or silent past StaleAfter,
// the pin row alone, and it carries the fix that is the way out (the
// yellow G10a rows, which hold it too, are not shown there).
func TestGateRedOnlyPinNamesExit(t *testing.T) {
	for name, set := range map[string]func(g *gateRig){
		"away": func(g *gateRig) { g.m.detach() },
		"silent": func(g *gateRig) {
			v := g.goodView("master")
			v.ReceivedAt = g.now().Add(-12 * time.Minute)
			g.h.set(g.m.id, v)
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGateRig(t)
			set(g)
			for _, action := range []GateAction{GateResync, GateAddDatabases, GateCreateReplica} {
				red := g.gate(g.input(action)).Red()
				if len(red) != 1 || red[0].Key != keyMasterPin || red[0].Fix != wantG10af {
					t.Fatalf("%s: red rows = %+v, want the pin row alone with the G10a fix", action, red)
				}
			}
		})
	}
}

// TestGateRestoredViewNotLive (R-197): a report restored from the store
// at the panel's start is never live, however young: its rows are yellow
// and the pin red until the first report taken since.
func TestGateRestoredViewNotLive(t *testing.T) {
	g := newGateRig(t)
	v := g.badView("master", g.now().Add(-30*time.Second))
	v.Restored = true
	g.h.set(g.m.id, v)
	wantRow(t, g.row(GateCreateReplica, keyDisk), GateYellow, "Ruang disk belum diketahui: agent db-master belum melaporkannya.", "")
	wantRow(t, g.row(GateCreateReplica, keyPerfSchema), GateYellow,
		"performance_schema belum diketahui: agent db-master belum melaporkannya.", "")
	wantRow(t, g.row(GatePromotePlanned, keyClock), GateYellow, "Jam (clock) belum diketahui: agent db-master belum melaporkannya.", "")
	wantRow(t, g.row(GatePromotePlanned, keyMasterPin), GateRed,
		"Pin master belum terbaca dari laporan baru (laporan terakhir 30 detik lalu). Muat ulang halaman ini sebentar lagi.", "")
	// Restored and old: P33.
	v = g.badView("master", g.now().Add(-3*time.Hour))
	v.Restored = true
	g.h.set(g.m.id, v)
	wantRow(t, g.row(GateCreateReplica, keyDisk), GateYellow,
		"Ruang disk di db-master belum diketahui: laporan terakhir server ini sudah lama (3 jam lalu).", "")
	// The first report taken since: judged.
	g.h.set(g.m.id, g.badView("master", g.now()))
	wantRow(t, g.row(GateCreateReplica, keyDisk), GateRed, "Disk db-master terpakai 100% (ambang kritis 95%).", wantG5f)
}

// TestReportAgeWords pins reportAgeWords to the words of the promote
// page's ages.
func TestReportAgeWords(t *testing.T) {
	for d, want := range map[time.Duration]string{
		-time.Second:                          "0 detik lalu",
		0:                                     "0 detik lalu",
		12 * time.Second:                      "12 detik lalu",
		59*time.Second + 999*time.Millisecond: "59 detik lalu",
		time.Minute:                           "1 menit lalu",
		12 * time.Minute:                      "12 menit lalu",
		59*time.Minute + 59*time.Second:       "59 menit lalu",
		2 * time.Hour:                         "2 jam lalu",
		23*time.Hour + 59*time.Minute:         "23 jam lalu",
		4 * 24 * time.Hour:                    "4 hari lalu",
	} {
		if got := ReportAgeWords(d); got != want {
			t.Errorf("ReportAgeWords(%v) = %q, want %q", d, got, want)
		}
	}
}

// backupGenNow is the master's current folder generation, as sent to its
// agent.
func (g *gateRig) backupGenNow() string {
	g.e.t.Helper()
	srv, err := g.e.st.GetServer(g.m.id)
	if err != nil {
		g.e.t.Fatal(err)
	}
	return strconv.FormatInt(srv.BackupGen, 10)
}

// setBackup replaces the backup state of the master's last report, taken
// now (live while its agent is connected).
func (g *gateRig) setBackup(b *proto.BackupState) {
	v := g.goodView("master")
	v.Snap.Backup = b
	g.h.set(g.m.id, v)
}

// TestOldGenReportIsUnknown (spec 5.10): a live report under another
// folder generation is about an earlier folder setting: not judged, so
// neither the old folder's fresh file (green) nor its emptiness (red)
// stands for the folder set now. A planned promote and a rebuild ask for
// the tick (T8); an emergency keeps G10b. The same report under the
// current generation is judged.
func TestOldGenReportIsUnknown(t *testing.T) {
	g := newGateRig(t)
	was := g.backupGenNow()
	if err := g.e.st.SetServerBackup(g.m.id, "/srv/backup-baru", 0); err != nil {
		t.Fatal(err)
	}
	cur := g.backupGenNow()
	if cur == was || cur == "0" {
		t.Fatalf("generation after a save of another folder = %s (was %s), want a new one", cur, was)
	}
	for _, b := range []proto.BackupState{
		{Status: proto.BackupOK, NewestAgeSec: 60, NewestSize: 10},
		{Status: proto.BackupNone},
	} {
		b.Gen = "1"
		g.setBackup(&b)
		for _, a := range []GateAction{GatePromotePlanned, GateRebuildOldMaster} {
			got := g.row(a, "backup")
			wantRow(t, got, GateYellow, wantT8, "")
			if !got.NeedsAck || got.AckClears {
				t.Errorf("%+v, %s: NeedsAck %v AckClears %v, want true false", b, a, got.NeedsAck, got.AckClears)
			}
		}
		got := g.row(GatePromoteEmergency, "backup")
		wantRow(t, got, GateYellow, "Cadangan (backup) belum diketahui: agent db-master belum melaporkannya.", "")
		if got.NeedsAck {
			t.Errorf("%+v: an emergency asks for the tick", b)
		}
	}
	g.setBackup(&proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 60, NewestSize: 10, Gen: cur})
	wantGreen(t, g.row(GatePromotePlanned, "backup"))
	g.setBackup(&proto.BackupState{Status: proto.BackupNone, Gen: cur})
	wantRow(t, g.row(GatePromotePlanned, "backup"), GateRed, "Folder cadangan master db-master tidak berisi berkas.", wantG8f)
	// A generation that is no decimal number, or one that would parse to
	// the current one, is another generation all the same.
	for _, gen := range []string{"0" + cur, "+" + cur, " " + cur, cur + " ", "x"} {
		g.setBackup(&proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 60, NewestSize: 10, Gen: gen})
		if got := g.row(GatePromotePlanned, "backup"); got.Status == GateGreen || !got.NeedsAck {
			t.Errorf("gen %q: row %+v, want T8 with the tick", gen, got)
		}
	}
}

// TestFolderChangedWhileMasterOfflineAsksTick (K42): with the master's
// agent away, a last report under another generation, or no backup state
// at all (the panel forgets it when the folder is saved), asks a planned
// promote and a rebuild for the tick with T8 (without a fix, as T8
// always is), not G10a alone; an
// emergency keeps G10a. A last report under the current generation keeps
// G10a without the tick, as before.
func TestFolderChangedWhileMasterOfflineAsksTick(t *testing.T) {
	g := newGateRig(t)
	g.setBackup(&proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 60, NewestSize: 10, Gen: g.backupGenNow()})
	g.m.detach()
	g10a := "Cadangan (backup) belum diketahui: agent db-master sedang tidak tersambung."
	for _, a := range []GateAction{GatePromotePlanned, GateRebuildOldMaster, GatePromoteEmergency} {
		got := g.row(a, "backup")
		wantRow(t, got, GateYellow, g10a, wantG10af)
		if got.NeedsAck {
			t.Errorf("current generation, %s: asks for the tick", a)
		}
	}
	// The folder is saved again while the agent is away.
	was := g.backupGenNow()
	if err := g.e.st.SetServerBackup(g.m.id, "/srv/backup-baru", 0); err != nil {
		t.Fatal(err)
	}
	for _, b := range []*proto.BackupState{
		{Status: proto.BackupOK, NewestAgeSec: 60, NewestSize: 10, Gen: was},
		nil,
	} {
		v := g.goodView("master")
		v.Snap.Backup = b
		g.h.set(g.m.id, v)
		for _, a := range []GateAction{GatePromotePlanned, GateRebuildOldMaster} {
			got := g.row(a, "backup")
			wantRow(t, got, GateYellow, wantT8, "")
			if !got.NeedsAck || got.AckClears {
				t.Errorf("%+v, %s: NeedsAck %v AckClears %v, want true false", b, a, got.NeedsAck, got.AckClears)
			}
		}
		got := g.row(GatePromoteEmergency, "backup")
		wantRow(t, got, GateYellow, g10a, wantG10af)
		if got.NeedsAck {
			t.Errorf("%+v: an emergency asks for the tick", b)
		}
	}
	// No report at all is not known either.
	g.h.set(g.m.id, monitor.View{})
	if got := g.row(GatePromotePlanned, "backup"); !got.NeedsAck || got.Detail != wantT8 {
		t.Errorf("no report: row %+v, want T8 with the tick", got)
	}
}

// TestBackupGenAbsentKeepsTodayBehaviour (spec 5.12): a report without a
// generation (an agent 0.2.0, or one configured by a panel 0.2.0) is read
// as before, whatever the server's generation.
func TestBackupGenAbsentKeepsTodayBehaviour(t *testing.T) {
	g := newGateRig(t)
	for _, dir := range []string{"/srv/a", "/srv/b", "/srv/backup"} {
		if err := g.e.st.SetServerBackup(g.m.id, dir, 0); err != nil {
			t.Fatal(err)
		}
	}
	g.setBackup(&proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 60, NewestSize: 10})
	wantGreen(t, g.row(GatePromotePlanned, "backup"))
	g.setBackup(&proto.BackupState{Status: proto.BackupNone})
	wantRow(t, g.row(GateRebuildOldMaster, "backup"), GateRed, "Folder cadangan master db-master tidak berisi berkas.", wantG8f)
	g.setBackup(&proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 60, NewestSize: 10})
	g.m.detach()
	got := g.row(GatePromotePlanned, "backup")
	wantRow(t, got, GateYellow, "Cadangan (backup) belum diketahui: agent db-master sedang tidak tersambung.", wantG10af)
	if got.NeedsAck {
		t.Fatal("offline master, report without a generation: asks for the tick")
	}
	if !backupReportCurrent(&proto.BackupState{}, store.Server{BackupGen: 7}) ||
		!backupReportCurrent(&proto.BackupState{Gen: "7"}, store.Server{BackupGen: 7}) ||
		backupReportCurrent(&proto.BackupState{Gen: "6"}, store.Server{BackupGen: 7}) ||
		backupReportCurrent(nil, store.Server{BackupGen: 7}) {
		t.Fatal("backupReportCurrent: want true for \"\" and the current generation, false for another and for none")
	}
}

// TestBackupGenNeverLoosensRow (K42 stop rule, ruling R100): whatever
// the agent's connection, the report's liveness, its status and whether
// the stored folder is under a system folder:
//   - a report under the current generation or none ("") gives the row of
//     the rules before the generation (which read none), and every red
//     row there stays red: T22b, and for a connected agent's live report
//     stale, empty, no files and unreadable;
//   - a report under another generation is never green, keeps T22b, and
//     on a planned promote and a rebuild always asks for the tick.
//
// The one deliberate exception (R100 (a)): a live red report under
// ANOTHER generation becomes T8 with the tick, not red, since its red was
// about a folder that is no longer set (spec 5.10). It is checked
// explicitly below. A same-folder save keeps the generation (store), so
// it never reaches that cell.
func TestBackupGenNeverLoosensRow(t *testing.T) {
	g := newGateRig(t)
	redStates := map[string]bool{"stale": true, "empty": true, "none": true, "unreadable": true}
	states := []struct {
		name string
		st   proto.BackupState
	}{
		{"fresh", proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 60, NewestSize: 10}},
		{"stale", proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 100 * 3600, NewestSize: 10}},
		{"empty", proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 60, NewestSize: 0}},
		{"none", proto.BackupState{Status: proto.BackupNone}},
		{"unreadable", proto.BackupState{Status: proto.BackupUnreadable, Reason: proto.BackupReasonTimeout}},
		{"pending", proto.BackupState{Status: proto.BackupPending}},
	}
	for _, dir := range []string{"/srv/backup", "/etc/backup"} {
		if err := g.e.st.SetServerBackup(g.m.id, dir, 0); err != nil {
			t.Fatal(err)
		}
		cur := g.backupGenNow()
		sysRoot := dir == "/etc/backup"
		for _, online := range []bool{true, false} {
			if online {
				g.m.attach()
			} else {
				g.m.detach()
			}
			for _, live := range []bool{true, false} {
				for _, sc := range states {
					rowFor := func(a GateAction, gen string) GateRow {
						b := sc.st
						b.Gen = gen
						v := g.goodView("master")
						v.Snap.Backup, v.Backlog = &b, !live
						g.h.set(g.m.id, v)
						return g.row(a, "backup")
					}
					for _, a := range []GateAction{GatePromotePlanned, GateRebuildOldMaster, GatePromoteEmergency} {
						what := fmt.Sprintf("%s online=%v live=%v %s %s", dir, online, live, sc.name, a)
						today := rowFor(a, cur)
						if got := rowFor(a, ""); got != today {
							t.Errorf("%s, no gen: %+v, want the current generation's %+v", what, got, today)
						}
						wantRed := sysRoot || (online && live && redStates[sc.name])
						if wantRed && today.Status != GateRed {
							t.Errorf("%s, current gen: %+v, want red", what, today)
						}
						for _, gen := range []string{"0", "x"} {
							got := rowFor(a, gen)
							if got.Status == GateGreen {
								t.Errorf("%s, gen %q: green", what, gen)
							}
							if today.NeedsAck && !got.NeedsAck {
								t.Errorf("%s, gen %q: no tick where the current generation asks for one", what, gen)
							}
							if a != GatePromoteEmergency && !got.NeedsAck {
								t.Errorf("%s, gen %q: no tick", what, gen)
							}
							if sysRoot && (got != today) {
								t.Errorf("%s, gen %q: T22b row %+v, want %+v", what, gen, got, today)
							}
							// Deliberate (R100 (a)): a live red about another
							// folder setting is T8 with the tick, not red.
							if !sysRoot && online && live && redStates[sc.name] && a != GatePromoteEmergency {
								if got.Status != GateYellow || got.Detail != wantT8 || !got.NeedsAck || got.AckClears {
									t.Errorf("%s, gen %q: %+v, want the deliberate T8 with the tick", what, gen, got)
								}
							}
						}
					}
				}
			}
		}
	}
}

// TestBackupGenFolderSetAgain (ruling R100 (c)): folder A, then B, then A
// again: a late report from the first A (its generation) is unknown, and
// only the generation of the last save counts; two quick saves of
// different folders likewise. A save of the same folder, or of the age
// limit alone, keeps a true red row red, with the agent connected or
// away (then G10a without the tick, as before the generation).
func TestBackupGenFolderSetAgain(t *testing.T) {
	g := newGateRig(t) // /srv/backup at gen 1
	first := g.backupGenNow()
	var mid string
	for _, dir := range []string{"/srv/other", "/srv/backup"} {
		if err := g.e.st.SetServerBackup(g.m.id, dir, 0); err != nil {
			t.Fatal(err)
		}
		if mid == "" {
			mid = g.backupGenNow()
		}
	}
	last := g.backupGenNow()
	if first == mid || mid == last || first == last || first == "0" {
		t.Fatalf("generations %s, %s, %s; want three different ones", first, mid, last)
	}
	g.setBackup(&proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 60, NewestSize: 10, Gen: first})
	if got := g.row(GatePromotePlanned, "backup"); got.Detail != wantT8 || !got.NeedsAck {
		t.Fatalf("late report of the first A: %+v, want T8 with the tick", got)
	}
	g.setBackup(&proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 60, NewestSize: 10, Gen: mid})
	if got := g.row(GatePromotePlanned, "backup"); got.Detail != wantT8 || !got.NeedsAck {
		t.Fatalf("report of B: %+v, want T8 with the tick", got)
	}
	g.setBackup(&proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 60, NewestSize: 10, Gen: last})
	wantGreen(t, g.row(GatePromotePlanned, "backup"))

	// A true red about the folder still set: same-folder and age-only
	// saves keep it red.
	g.setBackup(&proto.BackupState{Status: proto.BackupUnreadable, Reason: proto.BackupReasonTimeout, Gen: last})
	red := g.row(GateRebuildOldMaster, "backup")
	if red.Status != GateRed {
		t.Fatalf("timeout under the current generation: %+v, want red", red)
	}
	for _, maxAge := range []int{0, 24} {
		if err := g.e.st.SetServerBackup(g.m.id, "/srv/backup", maxAge); err != nil {
			t.Fatal(err)
		}
		if got := g.backupGenNow(); got != last {
			t.Fatalf("same folder saved (max age %d): gen %s, want %s", maxAge, got, last)
		}
		for _, a := range []GateAction{GatePromotePlanned, GateRebuildOldMaster} {
			if got := g.row(a, "backup"); got != red {
				t.Errorf("same folder saved (max age %d), %s: %+v, want %+v", maxAge, a, got, red)
			}
		}
	}
	g.m.detach()
	got := g.row(GatePromotePlanned, "backup")
	wantRow(t, got, GateYellow, "Cadangan (backup) belum diketahui: agent db-master sedang tidak tersambung.", wantG10af)
	if got.NeedsAck {
		t.Fatal("same folder saved, agent away: asks for the tick")
	}
}
