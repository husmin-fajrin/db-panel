package orchestrator

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/backupdir"
	"github.com/husmin-fajrin/db-panel/internal/panel/grants"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The precondition gate (spec 5.7-5.10): before an action changes a
// server, Gate judges a list of rows from what the panel already holds
// (the store, the Monitor's last reports, the hub's connections). It calls
// no agent and writes nothing; the only thing it reaches outside the panel
// is the probe of the master's MySQL port (gate_port.go). A red row holds
// the action (Task 10, GateError); a yellow one is shown and the action
// may go on; nothing passes a red row.

// GateStatus is a row's colour.
type GateStatus int

const (
	GateGreen GateStatus = iota
	GateYellow
	GateRed
)

// GateAction is the action a gate is judged for.
type GateAction string

const (
	GatePromotePlanned   GateAction = "promote_planned"
	GatePromoteEmergency GateAction = "promote_emergency" // rows shown, never refused
	GateCreateReplica    GateAction = "create_replica"
	GateRebuildOldMaster GateAction = "rebuild_old_master"
	GateResync           GateAction = "resync"
	GateAddDatabases     GateAction = "add_databases"
	GateRemoveWithDrop   GateAction = "remove_databases_drop"
	GatePrepareMaster    GateAction = "prepare_master"
)

// GateRow is one precondition as the operator reads it.
type GateRow struct {
	Key    string // agent_version, master_pin, clock, tls, disk, account, perf_schema, backup, approval, master_port, audit_forward, panel_key, replica_ports
	Label  string
	Status GateStatus
	Detail string // "" when green
	Fix    string // "" when green
	// NeedsAck: the backup row with no backup folder set, or a folder
	// whose state is not known yet (T8), on a planned promote and a
	// rebuild: the operator ticks that the master is backed up.
	NeedsAck bool
	// AckClears: a red row that the backup tick passes, as it passes T8
	// (Ruling R83): the backup row of a stored folder under a system
	// folder (T22b) on a planned promote and a rebuild. It always comes
	// with NeedsAck, so the action still asks for the tick; Held leaves it
	// out and the tick check refuses without it.
	AckClears bool
}

// GateInput names the action and its servers.
type GateInput struct {
	Action   GateAction
	MasterID int64 // topology master; for prepare_master the server itself
	TargetID int64 // candidate, target or replica; 0 for prepare_master
	Approval *bool // rebuild only: nil = not asked yet, else the agent's answer
	// ContinueSent is set only for the continuation of a planned promote job
	// recorded but not sent (ContinueUnsent, "Teruskan promote"; the job's
	// mysql.promote was not sent and its lock record stands): the master pin
	// row then reads a live pin quarantined as green (the old master was
	// quarantined by its own guard, which this continuation finishes). The
	// name is older than that reading. Read for GatePromotePlanned only; a
	// fresh promote gets the strict row.
	ContinueSent bool
}

// GateResult is the rows of one action, in the order they are shown.
type GateResult struct{ Rows []GateRow }

// Red is the red rows.
func (g GateResult) Red() []GateRow {
	var out []GateRow
	for _, r := range g.Rows {
		if r.Status == GateRed {
			out = append(out, r)
		}
	}
	return out
}

// Held is the red rows that refuse the action: every red row but one the
// backup tick passes (AckClears), which refuses through the tick check
// (NeedsBackupAck, ErrBackupAck) instead.
func (g GateResult) Held() []GateRow {
	var out []GateRow
	for _, r := range g.Red() {
		if !r.AckClears {
			out = append(out, r)
		}
	}
	return out
}

// RedKeys is the keys of the red rows.
func (g GateResult) RedKeys() []string {
	var out []string
	for _, r := range g.Red() {
		out = append(out, r.Key)
	}
	return out
}

// NeedsBackupAck reports whether a row asks for the backup tick.
func (g GateResult) NeedsBackupAck() bool {
	for _, r := range g.Rows {
		if r.NeedsAck {
			return true
		}
	}
	return false
}

// ErrGateRed: a precondition row is red. ErrBackupAck: the backup tick a
// row asks for was not given.
var (
	ErrGateRed   = errors.New("prasyarat belum terpenuhi")
	ErrBackupAck = errors.New("centang cadangan belum diisi")
)

// GateError is returned by Start*, Retry and Approve; Unwrap gives
// ErrGateRed.
type GateError struct{ Rows []GateRow }

// textG0 names the red rows of a refused action.
const textG0 = "prasyarat belum terpenuhi: %s"

func (e *GateError) Error() string {
	var labels []string
	for _, r := range (GateResult{Rows: e.Rows}).Red() {
		labels = append(labels, r.Label)
	}
	return fmt.Sprintf(textG0, strings.Join(labels, ", "))
}

func (e *GateError) Unwrap() error { return ErrGateRed }

// ReplicaUnverified reports whether rep is set up and running (ready or
// attention) while its replication does not verify the master's
// certificate. A replica being created, resynced or failed is set when its
// replication is connected, so it is not counted.
func ReplicaUnverified(rep store.Replica) bool {
	return !rep.TLSVerified && (rep.State == store.ReplicaReady || rep.State == store.ReplicaAttention)
}

// Row keys and labels.
const (
	keyAgentVersion = "agent_version"
	keyMasterPin    = "master_pin"
	keyClock        = "clock"
	keyTLS          = "tls"
	keyDisk         = "disk"
	keyAccount      = "account"
	keyPerfSchema   = "perf_schema"
	keyBackup       = "backup"
	keyApproval     = "approval"
	keyMasterPort   = "master_port"
	keyAuditForward = "audit_forward"
	keyPanelKey     = "panel_key"
	keyReplicaPorts = "replica_ports"

	labelAgentVersion = "Versi agent"
	labelMasterPin    = "Pin master"
	labelClock        = "Jam (clock)"
	labelTLS          = "Pemeriksaan sertifikat TLS"
	labelDisk         = "Ruang disk"
	labelAccount      = "Akun panel"
	labelPerfSchema   = "performance_schema"
	labelBackup       = "Cadangan (backup)"
	labelApproval     = "Persetujuan di server"
	labelMasterPort   = "Port MySQL master"
	labelAuditForward = "Log audit"
	labelPanelKey     = "Cadangan panel.key"
	labelReplicaPorts = "Daftar port replika"
)

// Operator texts of plan 5b-2b (G1-G13), word for word. The first %s is
// a server's name unless said otherwise.
const (
	textG1a = "Agent di %s versi %s, panel versi %s."
	textG1b = "Versi agent di %s belum diketahui."
	textG1f = "Perbarui agent di server itu (Pasang ulang agent di halaman server), lalu muat ulang halaman ini."
	textG2a = "Agent master %s tidak melaporkan pin master (yang dilaporkan: %s)."
	textG2f = "Jalankan Siapkan master di halaman server itu. Bila baru saja dijalankan, klik Periksa sekarang di halaman " +
		"server, lalu muat ulang halaman ini."
	textG3a = "Jam server %s berbeda %s dari jam host panel (batas 30 detik)."
	textG3f = "Selaraskan jam server itu dan host panel dengan NTP (di server: timedatectl set-ntp true), klik Periksa " +
		"sekarang di halaman server, lalu muat ulang halaman ini."
	textG4a = "Master %s belum punya sertifikat MySQL dari panel."
	textG4f = "Pasang sertifikat MySQL di halaman server master, lalu muat ulang halaman ini." // P551, master
	textG4b = "Replika %s belum memeriksa sertifikat master."                                  // the names, joined with ", "
	// The fix of a replica of textG4b, by what RepairOffer answers for it:
	// textG4g is P551, textG4gBusy P551a (the %s names the server the
	// unfinished job is on), textG4gHeld P551b, textG4gSource P551c. For a
	// quarantined server: textG4gQuarantined is P551d (the panel's role),
	// textG4gPinned P716 (only the agent's pin; the server page shows no
	// warning there, so the command is named).
	textG4g     = "Buka halaman replika %s dan tekan Perbaiki sambungan replikasi."
	textG4gBusy = "Pekerjaan di %s belum selesai. Buka halaman Pekerjaan, selesaikan atau tunggu pekerjaan itu, lalu " +
		"muat ulang halaman ini."
	textG4gHeld = "Replikasi di %s sedang ditahan. Buka halaman replika itu dan ikuti langkah yang tertulis di sana, " +
		"lalu muat ulang halaman ini."
	textG4gSource      = "Replikasi di %s tidak mengikuti master ini. Buka halaman replika itu dan jalankan Resync ulang."
	textG4gQuarantined = "Server %s tercatat sebagai master lama (karantina). Buka halaman server itu dan ikuti " +
		"langkah pada kotak \"Master lama\" di sana. Setelah itu baris ini menunjukkan langkah berikutnya bila " +
		"masih ada."
	textG4gPinned = "Server %s dipin karantina di servernya, sedangkan panel mencatatnya sebagai replika. Untuk " +
		"membatalkan karantina itu: sudo dbpanel agent set-role replica di server itu. Sesudahnya muat ulang " +
		"halaman ini; baris ini menunjukkan langkah berikutnya bila masih ada."
	textG5a = "Disk %s terpakai %d%% (ambang kritis %d%%)."
	textG5f = "Kosongkan ruang di server itu, klik Periksa sekarang di halaman server, lalu muat ulang halaman ini."
	textG6a = "Agent di %s masuk ke MySQL sebagai root."
	// textG6f's %s is the label of the button that posts
	// /servers/{id}/mysql/refresh (server_detail.html).
	textG6f = "Buat akun MySQL khusus panel lalu hubungkan lagi (Panduan, \"Memperbaiki baris merah\"). Bila akunnya " +
		"sudah diganti di server, klik %s di kartu MySQL halaman server itu."
	textG7a  = "performance_schema mati di master %s."
	textG7f  = "Hapus performance_schema=OFF dari konfigurasi MySQL master, lalu restart MySQL master di jam sepi."
	textG8f  = "Jalankan cadangan master, atau betulkan folder cadangan di halaman server master."
	textG8u  = "Folder cadangan master %s belum diisi, jadi panel tidak bisa melihat umur cadangan."
	textG9u  = "Persetujuan di server %s belum diperiksa."
	textG9a  = "Belum disetujui di server %s."
	textG9f  = "Jalankan perintah di kotak Persetujuan di server pada halaman ini, lalu klik Periksa lagi."
	textG10a = "%s belum diketahui: agent %s sedang tidak tersambung." // %s: the row's label, then the server
	textG10b = "%s belum diketahui: agent %s belum melaporkannya."     // %s: the row's label, then the server
	// Fixes of two yellow rows (Ruling R28): G8u, and G10a. G10b has none
	// (but see textG10bf).
	textG8uf  = "Isi folder cadangan di halaman server master, atau pastikan sendiri ada cadangan terbaru."
	textG10af = "Pastikan agent di server itu berjalan dan tersambung ke panel, lalu muat ulang halaman ini."
	textG11a  = "Port MySQL master %s bisa dijangkau dari host panel; sebaiknya hanya terbuka untuk replika."
	textG11f  = "Batasi port itu di firewall master hanya untuk alamat replika."
	textG12a  = "Log audit belum ditandai diteruskan ke server lain."
	textG12f  = "Teruskan journal host panel ke server lain (systemd-journal-upload), lalu tandai di Pengaturan."
	textG13a  = "panel.key belum ditandai sudah dicadangkan."
	textG13f  = "Cadangkan panel.key (README, \"Cadangkan kunci panel\"), lalu tandai di Pengaturan."

	// textG10s is P33 (not in the spec): T23 after the row's label and the
	// server's name; the last %s is ReportAgeWords. Shown only for a report
	// older than the Monitor's StaleAfter (R-197).
	textG10s = "%s di %s belum diketahui: laporan terakhir server ini sudah lama (%s)."
	// textG2s is T23b (spec 5.11), word for word: the master pin read from
	// a connected agent's report that is not live; %s is ReportAgeWords.
	// Red; its fix is G10a's when the report is older than StaleAfter
	// (Ruling R80).
	textG2s = "Pin master belum terbaca dari laporan baru (laporan terakhir %s). Muat ulang halaman ini sebentar lagi."

	// textG11w is T6 (spec 5.1): the address changed within the master's
	// ten-minute probe slot; %s is when the slot ends.
	textG11w = "Alamat master baru saja diubah; port diperiksa lagi paling cepat pukul %s."
	// textG5c is T7 (spec 5.1), after a red disk row while the critical
	// threshold is above gateDiskCeiling; %d is the threshold.
	textG5c = "Ambang kritis diatur %d%%; gerbang menilai merah mulai 95%%."
	// textG8k is T8 (spec 5.1): a folder set whose state the panel does
	// not know yet, on an action that asks for the backup tick.
	textG8k = "Keadaan folder cadangan belum diketahui (folder baru diubah, atau agent master belum melapor). Centang " +
		"bila Anda sudah memastikan sendiri cadangan terbaru ada."
	// textG8s is T22b (spec 5.11): the master's stored backup folder is
	// under a system folder the form now refuses (T22, R-200); %s is the
	// folder, bounded by maxGateFolder.
	textG8s = "Folder cadangan %s berada di bawah direktori sistem dan tidak lagi diterima. Pilih folder lain di halaman server."
)

// gateDiskCeiling is the disk use, in percent, from which the disk row is
// red whatever the critical threshold (spec 5.1): raising the threshold
// does not turn the row off. The disk alert keeps the threshold.
const gateDiskCeiling = 95

// textG10bf is P41 (not in the spec): the account row's fix while a
// connected server's account is not known yet (Ruling R40): stored before
// the panel read it (an upgrade), it is read on Segarkan. The first %s is
// refreshButton; the last %s is the names of the connected servers without
// account, joined ", " (as textG4b joins its names).
const textG10bf = "Klik %s di kartu MySQL halaman server %s, lalu muat ulang halaman ini."

// refreshButton is the label of the MySQL card's button that posts
// /servers/{id}/mysql/refresh (server_detail.html).
const refreshButton = "Segarkan"

// maxGateValue bounds an agent's value in a row (a version, a role pin).
const maxGateValue = 32

// maxGateFolder bounds a stored backup folder in a row (T22b), as the
// panel's texts bound a file name (up to 1024 bytes are stored).
const maxGateFolder = 300

// maxClockSkew: a clock further than this from the panel host's is red.
const maxClockSkew = 30 * time.Second

// rootUser is the MySQL user the account row refuses.
const rootUser = "root"

// gateRows is the rows of each action, in the order they are shown.
var gateRows = map[GateAction][]string{
	GatePromotePlanned: {keyAgentVersion, keyMasterPin, keyClock, keyTLS, keyAccount, keyReplicaPorts, keyBackup, keyMasterPort,
		keyAuditForward, keyPanelKey},
	GatePromoteEmergency: {keyAgentVersion, keyMasterPin, keyClock, keyTLS, keyAccount, keyBackup, keyMasterPort,
		keyAuditForward, keyPanelKey},
	GateCreateReplica: {keyAgentVersion, keyMasterPin, keyDisk, keyAccount, keyPerfSchema},
	GateRebuildOldMaster: {keyAgentVersion, keyTLS, keyDisk, keyAccount, keyPerfSchema, keyBackup, keyApproval,
		keyMasterPort, keyAuditForward, keyPanelKey},
	GateResync:         {keyAgentVersion, keyMasterPin, keyDisk, keyAccount, keyPerfSchema},
	GateAddDatabases:   {keyAgentVersion, keyMasterPin, keyDisk, keyAccount, keyPerfSchema},
	GateRemoveWithDrop: {keyAgentVersion, keyAccount},
	GatePrepareMaster:  {keyAgentVersion, keyAccount, keyFormerReplica},
}

// gateServer is one judged server: its row, the Monitor's view of it,
// whether its agent is connected now and whether the view's report is
// live (K43).
type gateServer struct {
	srv    store.Server
	view   monitor.View
	online bool
	live   bool          // monitor.Live of view (K43)
	age    time.Duration // of view's report, by the panel's clock
	old    bool          // view's report is older than the Monitor's StaleAfter
}

// gateCtx is what the rules of one Gate call read.
type gateCtx struct {
	r       *Runner
	in      GateInput
	master  *gateServer   // nil for remove_databases_drop
	servers []*gateServer // judged, the master first
	topo    *store.Topology
}

// Gate judges the preconditions of in.Action from the panel's own data.
// It calls no agent and writes nothing. Its error is for an unknown
// action, server or topology, or a store failure; a red row is not an
// error (GateError is the Start functions').
func (r *Runner) Gate(in GateInput) (GateResult, error) {
	keys, ok := gateRows[in.Action]
	if !ok {
		return GateResult{}, fmt.Errorf("prasyarat: tindakan %q tidak dikenal", in.Action)
	}
	if r.gateFault != nil {
		if err := r.gateFault(in); err != nil {
			return GateResult{}, err
		}
	}
	c := &gateCtx{r: r, in: in}
	if in.Action != GateRemoveWithDrop {
		m, err := r.gateServer(in.MasterID)
		if err != nil {
			return GateResult{}, err
		}
		c.master = m
		c.servers = append(c.servers, m)
	}
	if in.Action != GatePrepareMaster {
		t, err := r.gateServer(in.TargetID)
		if err != nil {
			return GateResult{}, err
		}
		c.servers = append(c.servers, t)
	}
	if in.Action == GatePromotePlanned || in.Action == GatePromoteEmergency || in.Action == GateRebuildOldMaster {
		topo, err := r.d.Store.GetTopologyByMaster(in.MasterID)
		if err != nil {
			return GateResult{}, fmt.Errorf("prasyarat: topologi master #%d: %w", in.MasterID, err)
		}
		c.topo = &topo
	}
	rules := map[string]func() (GateRow, error){
		keyAgentVersion:  c.agentVersionRow,
		keyMasterPin:     c.masterPinRow,
		keyClock:         c.clockRow,
		keyTLS:           c.tlsRow,
		keyDisk:          c.diskRow,
		keyAccount:       c.accountRow,
		keyFormerReplica: c.formerReplicaRow,
		keyPerfSchema:    c.perfSchemaRow,
		keyBackup:        c.backupRow,
		keyApproval:      c.approvalRow,
		keyMasterPort:    c.masterPortRow,
		keyReplicaPorts:  c.replicaPortsRow,
		keyAuditForward: func() (GateRow, error) {
			return c.markRow(keyAuditForward, labelAuditForward, store.SettingAuditForwardedAt, textG12a, textG12f)
		},
		keyPanelKey: func() (GateRow, error) {
			return c.markRow(keyPanelKey, labelPanelKey, store.SettingPanelKeyBackedUpAt, textG13a, textG13f)
		},
	}
	res := GateResult{Rows: make([]GateRow, 0, len(keys))}
	for _, k := range keys {
		row, err := rules[k]()
		if err != nil {
			return GateResult{}, err
		}
		if row.Key == "" { // a row shown only when it says something
			continue
		}
		res.Rows = append(res.Rows, row)
	}
	return res, nil
}

// gateServer reads server id with the Monitor's view of it and whether
// its agent is connected (the hub's map, no call).
func (r *Runner) gateServer(id int64) (*gateServer, error) {
	srv, err := r.d.Store.GetServer(id)
	if err != nil {
		return nil, fmt.Errorf("prasyarat: server #%d: %w", id, err)
	}
	v, _ := r.view(id)
	s := &gateServer{srv: srv, view: v, online: r.d.Hub != nil && r.d.Hub.IsOnline(id)}
	if v.Snap == nil || v.ReceivedAt.IsZero() {
		return s, nil
	}
	now := r.now()
	s.age = now.Sub(v.ReceivedAt)
	// Settings that cannot be read make no report live (liveView) and none
	// old: the rows then say only that the value is not known.
	set, err := monitor.LoadSettings(r.d.Store)
	if err != nil {
		r.log.Warn("monitor settings", "err", err)
		return s, nil
	}
	s.live = monitor.Live(v, s.online, now, set.StaleAfter)
	s.old = s.age > set.StaleAfter
	return s, nil
}

// verdict is one server's sentence in a row ("" when green).
type verdict struct {
	status GateStatus
	text   string
	away   bool // G10a: the server's agent is not connected
}

func red(format string, args ...any) verdict {
	return verdict{status: GateRed, text: fmt.Sprintf(format, args...)}
}
func yellow(format string, args ...any) verdict {
	return verdict{status: GateYellow, text: fmt.Sprintf(format, args...)}
}

// unknown is G10a for a server whose agent is away, else G10b.
func unknown(label string, s *gateServer) verdict {
	if !s.online {
		v := yellow(textG10a, label, s.srv.Name)
		v.away = true
		return v
	}
	return yellow(textG10b, label, s.srv.Name)
}

// unjudged is why a row that reads the last report does not judge s: G10a
// while its agent is away, P33 for a report older than the Monitor's
// StaleAfter, else G10b (no report, or one that is not live yet: from the
// agent's backlog, restored at the panel's start, or dated ahead of the
// panel's clock). K43: only a live report is judged.
func unjudged(label string, s *gateServer) verdict {
	if s.online && s.view.Snap != nil && s.old {
		return yellow(textG10s, label, s.srv.Name, ReportAgeWords(s.age))
	}
	return unknown(label, s)
}

// ReportAgeWords is an age in words, as on the promote page: "12 detik
// lalu", "3 menit lalu", "2 jam lalu", "4 hari lalu"; below zero is zero.
func ReportAgeWords(d time.Duration) string {
	sec := int64(max(d, 0) / time.Second)
	switch {
	case sec >= 86400:
		return fmt.Sprintf("%d hari lalu", sec/86400)
	case sec >= 3600:
		return fmt.Sprintf("%d jam lalu", sec/3600)
	case sec >= 60:
		return fmt.Sprintf("%d menit lalu", sec/60)
	}
	return fmt.Sprintf("%d detik lalu", sec)
}

// combine makes one row of the verdicts of its servers: the worst status,
// the sentences of the red ones and then of the yellow ones joined by a
// space; fix when red, and when yellow the G10a fix if one of its servers'
// agent is away, else none (Ruling R28).
func combine(key, label string, vs []verdict, fix string) GateRow {
	row := GateRow{Key: key, Label: label}
	var texts []string
	away := false
	for _, want := range []GateStatus{GateRed, GateYellow} {
		for _, v := range vs {
			if v.status == want {
				row.Status = max(row.Status, want)
				texts = append(texts, v.text)
				away = away || v.away
			}
		}
	}
	row.Detail = strings.Join(texts, " ")
	switch {
	case row.Status == GateRed:
		row.Fix = fix
	case row.Status == GateYellow && away:
		row.Fix = textG10af
	}
	return row
}

// perServer judges each server with judge and makes one row of it.
func (c *gateCtx) perServer(key, label, fix string, judge func(*gateServer) verdict) GateRow {
	var vs []verdict
	for _, s := range c.servers {
		vs = append(vs, judge(s))
	}
	return combine(key, label, vs, fix)
}

// agentVersionRow: each server's agent at the panel's version (G1); red
// when unknown. A panel without a version skips it.
func (c *gateCtx) agentVersionRow() (GateRow, error) {
	return c.perServer(keyAgentVersion, labelAgentVersion, textG1f, func(s *gateServer) verdict {
		switch v := s.srv.AgentVersion; {
		case c.r.d.Version == "" || v == c.r.d.Version:
			return verdict{}
		case v == "":
			return red(textG1b, s.srv.Name)
		default:
			return red(textG1a, s.srv.Name, agentPart(v, maxGateValue), c.r.d.Version)
		}
	}), nil
}

// masterPinRow: the master's live report carries its role pin "master"
// (G2); red when there is no report. A report that is not live is red too
// (R-197: a pin not known must not pass a planned promote), with the way
// out as its fix, since pages that list red rows only show no other row
// (Ruling R80): the agent away, G10a with its fix, with or without a
// report; connected and the
// report older than StaleAfter, T23b with the G10a fix; connected and the
// report young but not live (backlog, restored, dated ahead of the
// panel's clock), T23b alone: the next report makes it live. A live
// report's pin is shown in G2a only when the panel knows it
// (grants.KnownPin); any other is "tidak dikenal", without the agent's
// value.
func (c *gateCtx) masterPinRow() (GateRow, error) {
	m := c.master
	pin := ""
	// The agent away comes first, report or not: re-pairing (G2f) is not
	// the way out of an agent that is not connected.
	if !m.online {
		return combine(keyMasterPin, labelMasterPin, []verdict{red(textG10a, labelMasterPin, m.srv.Name)}, textG10af), nil
	}
	if m.view.Snap != nil {
		switch {
		case !m.live && m.old:
			return combine(keyMasterPin, labelMasterPin, []verdict{red(textG2s, ReportAgeWords(m.age))}, textG10af), nil
		case !m.live:
			return combine(keyMasterPin, labelMasterPin, []verdict{red(textG2s, ReportAgeWords(m.age))}, ""), nil
		}
		pin = m.view.Snap.RolePin
	}
	if pin == pinMaster {
		return combine(keyMasterPin, labelMasterPin, nil, ""), nil
	}
	// The continuation of a promote job recorded but not sent
	// (ContinueSent): the old master read live and quarantined is where
	// the promote leaves it, and the candidate's agent judges the rest.
	if pin == pinQuarantined && c.in.ContinueSent && c.in.Action == GatePromotePlanned {
		return combine(keyMasterPin, labelMasterPin, nil, ""), nil
	}
	// A pin the panel does not know is named so, with nothing of the
	// agent's value (R-192).
	shown := pin
	switch {
	case pin == "":
		shown = "tidak ada"
	case !grants.KnownPin(pin):
		shown = "tidak dikenal"
	}
	return combine(keyMasterPin, labelMasterPin, []verdict{red(textG2a, m.srv.Name, shown)}, textG2f), nil
}

// pinMaster is the role pin of a master's agent.
const pinMaster = "master"

// pinQuarantined is the role pin of a quarantined old master's agent.
const pinQuarantined = "quarantined"

// clockRow: each server's clock within 30 seconds of the panel host's
// (G3).
func (c *gateCtx) clockRow() (GateRow, error) {
	return c.perServer(keyClock, labelClock, textG3f, func(s *gateServer) verdict {
		skew, ok := monitor.ClockSkew(s.view)
		switch {
		case !s.live:
			return unjudged(labelClock, s)
		case !ok:
			return unknown(labelClock, s)
		case skew.Abs() > maxClockSkew:
			return red(textG3a, s.srv.Name, clockDiffWords(skew))
		}
		return verdict{}
	}), nil
}

// clockDiffWords is a clock difference in G3a, without its direction
// (Ruling R24): whole seconds rounded up below 2 minutes, whole minutes
// rounded down below 2 hours, then whole hours rounded down.
func clockDiffWords(d time.Duration) string {
	d = d.Abs()
	switch {
	case d < 2*time.Minute:
		return fmt.Sprintf("%d detik", int64(math.Ceil(d.Seconds())))
	case d < 2*time.Hour:
		return fmt.Sprintf("%d menit", int64(d/time.Minute))
	}
	return fmt.Sprintf("%d jam", int64(d/time.Hour))
}

// tlsRow: the master holds the panel's MySQL certificate (G4a) and, on a
// promote, every running replica verifies it (G4b). The fix names each red
// replica's way out; without the master's certificate no way out of a replica
// works, so only the certificate's is named.
func (c *gateCtx) tlsRow() (GateRow, error) {
	var vs []verdict
	var fixes []string
	noCert := false
	if _, err := c.r.d.Store.GetServerTLS(c.master.srv.ID); errors.Is(err, store.ErrNotFound) {
		vs = append(vs, red(textG4a, c.master.srv.Name))
		noCert = true
	} else if err != nil {
		return GateRow{}, fmt.Errorf("prasyarat: sertifikat master: %w", err)
	}
	if c.in.Action == GatePromotePlanned || c.in.Action == GatePromoteEmergency {
		reps, err := c.r.d.Store.ListReplicas(c.topo.ID)
		if err != nil {
			return GateRow{}, fmt.Errorf("prasyarat: replika: %w", err)
		}
		var names []string
		for _, rep := range reps {
			if !ReplicaUnverified(rep) {
				continue
			}
			srv, err := c.r.d.Store.GetServer(rep.ServerID)
			if err != nil {
				return GateRow{}, fmt.Errorf("prasyarat: server #%d: %w", rep.ServerID, err)
			}
			names = append(names, srv.Name)
			fix, err := c.unverifiedFix(rep, srv.Name)
			if err != nil {
				return GateRow{}, fmt.Errorf("prasyarat: perbaikan replika %s: %w", srv.Name, err)
			}
			if fix.text != "" && !slices.Contains(fixes, fix.text) {
				fixes = append(fixes, fix.text)
			}
		}
		if len(names) > 0 {
			vs = append(vs, red(textG4b, strings.Join(names, ", ")))
		}
	}
	fix := strings.Join(fixes, " ")
	if noCert {
		fix = textG4f
	}
	return combine(keyTLS, labelTLS, vs, fix), nil
}

// unverifiedFix is the way out of the replica rep, on the server named name,
// that does not verify the master's certificate. A quarantined server
// (RepairOtherState) has two: the panel's role sends to its server page, an
// agent pinned quarantined to the command. The text is the fix.
func (c *gateCtx) unverifiedFix(rep store.Replica, name string) (verdict, error) {
	offer, err := c.r.RepairOffer(rep)
	if err != nil {
		return verdict{}, err
	}
	switch offer.State {
	case RepairOffered:
		return verdict{text: fmt.Sprintf(textG4g, name)}, nil
	case RepairBusy:
		id, busy, err := c.r.repairBlocker(*c.topo, rep.ServerID)
		if err != nil {
			return verdict{}, err
		}
		if busy && id != rep.ServerID {
			name = c.r.nameOf(id)
		}
		return verdict{text: fmt.Sprintf(textG4gBusy, name)}, nil
	case RepairHeld:
		return verdict{text: fmt.Sprintf(textG4gHeld, name)}, nil
	case RepairOtherSource:
		return verdict{text: fmt.Sprintf(textG4gSource, name)}, nil
	case RepairOtherState:
		srv, err := c.r.d.Store.GetServer(rep.ServerID)
		if err != nil {
			return verdict{}, err
		}
		if srv.Role == store.RoleQuarantined {
			return verdict{text: fmt.Sprintf(textG4gQuarantined, name)}, nil
		}
		return verdict{text: fmt.Sprintf(textG4gPinned, name)}, nil
	}
	return verdict{}, nil
}

// diskRow: each server's data directory under the critical threshold or
// gateDiskCeiling, whichever is lower (G5); a red row under a threshold
// above the ceiling says so (T7).
func (c *gateCtx) diskRow() (GateRow, error) {
	set, err := monitor.LoadSettings(c.r.d.Store)
	if err != nil {
		return GateRow{}, fmt.Errorf("prasyarat: pengaturan: %w", err)
	}
	crit := set.Thresholds.DiskCrit
	limit := min(crit, gateDiskCeiling)
	row := c.perServer(keyDisk, labelDisk, textG5f, func(s *gateServer) verdict {
		pct, ok := monitor.DiskPercent(s.view.Snap)
		switch {
		case !s.live:
			return unjudged(labelDisk, s)
		case !ok:
			return unknown(labelDisk, s)
		case pct >= limit:
			return red(textG5a, s.srv.Name, pct, crit)
		}
		return verdict{}
	})
	if row.Status == GateRed && crit > gateDiskCeiling {
		row.Detail += " " + fmt.Sprintf(textG5c, crit)
	}
	return row, nil
}

// accountRow: no agent logs in to MySQL as root (G6). The target of Buat
// replika without a connected inventory (its MySQL not connected yet) is
// not judged; any other server without one is not known yet (G10b, Ruling
// R30), and so is a connected inventory without the account; a yellow row
// with such an inventory gets textG10bf as its fix (Ruling R40), naming
// the servers with such an inventory (P41).
func (c *gateCtx) accountRow() (GateRow, error) {
	var vs []verdict
	var refresh []string // connected servers whose account is not known yet
	for _, s := range c.servers {
		skip := c.in.Action == GateCreateReplica && s.srv.ID == c.in.TargetID
		inv, err := c.r.d.Store.GetInventory(s.srv.ID)
		if errors.Is(err, store.ErrNotFound) {
			if !skip {
				vs = append(vs, yellow(textG10b, labelAccount, s.srv.Name))
			}
			continue
		}
		if err != nil {
			return GateRow{}, fmt.Errorf("prasyarat: inventaris %s: %w", s.srv.Name, err)
		}
		switch {
		case !inv.Connected && skip:
		case !inv.Connected:
			vs = append(vs, yellow(textG10b, labelAccount, s.srv.Name))
		case inv.Account == "":
			vs = append(vs, yellow(textG10b, labelAccount, s.srv.Name))
			refresh = append(refresh, s.srv.Name)
		case gateAccountUser(inv.Account) == rootUser:
			vs = append(vs, red(textG6a, s.srv.Name))
		}
	}
	row := combine(keyAccount, labelAccount, vs, fmt.Sprintf(textG6f, refreshButton))
	if row.Status == GateYellow && len(refresh) > 0 {
		row.Fix = fmt.Sprintf(textG10bf, refreshButton, strings.Join(refresh, ", "))
	}
	return row, nil
}

// gateAccountUser is the user of a MySQL account user@host: the part
// before the last @ (a user name may hold @, a host may not).
func gateAccountUser(account string) string {
	if i := strings.LastIndex(account, "@"); i >= 0 {
		return account[:i]
	}
	return account
}

// perfSchemaRow: performance_schema on at the master (G7).
func (c *gateCtx) perfSchemaRow() (GateRow, error) {
	m := c.master
	var v verdict
	switch {
	case !m.live:
		v = unjudged(labelPerfSchema, m)
	case m.view.Snap.PerfSchema == nil:
		v = unknown(labelPerfSchema, m)
	case !*m.view.Snap.PerfSchema:
		v = red(textG7a, m.srv.Name)
	}
	return combine(keyPerfSchema, labelPerfSchema, []verdict{v}, textG7f), nil
}

// backupRow: the topology master's backup folder holds a fresh file (G8,
// monitor.JudgeBackup). No folder set is judged first, from the store,
// whether or not the agent is connected (Ruling R26): yellow, with its own
// fix, and it asks for the operator's tick on a planned promote and a
// rebuild. A stored folder under a system folder the form now refuses
// (backupdir.SystemBackupRoot, R-200) is judged next, from the store too:
// red T22b with the G8 fix; on a planned promote and a rebuild it asks
// for the tick and the tick passes it, as it passes T8 (AckClears, Ruling
// R83); an emergency is never refused by a row. With a folder set and
// the agent away, the last report is not judged (Ruling R25). With a
// folder set, the agent connected and the folder's state not known
// (pending, not in the report, or a report that is not live, which the
// backup alert does not judge either: spec 5.10, K43), a planned promote
// and a rebuild ask for the tick too (T8, spec 5.1); an emergency asks for
// none and keeps G10b, or P33 for a report older than StaleAfter. A
// report under another folder generation is about an earlier folder
// setting and is not judged either (spec 5.10): connected, it is the
// unknown state above; with the agent away, a planned promote and a
// rebuild ask for the tick with T8, without a fix as T8 always is (K42;
// the master's other rows name the G10a fix), when the last
// report is under another generation or has no backup state (the panel
// forgets it when the folder is saved), and G10a stays without the tick
// otherwise.
func (c *gateCtx) backupRow() (GateRow, error) {
	m := c.master
	if m.srv.BackupDir == "" {
		row := combine(keyBackup, labelBackup, []verdict{yellow(textG8u, m.srv.Name)}, textG8f)
		row.Fix = textG8uf
		row.NeedsAck = c.ackAction()
		return row, nil
	}
	if backupdir.SystemBackupRoot(m.srv.BackupDir) != "" {
		row := combine(keyBackup, labelBackup, []verdict{red(textG8s, agentPart(m.srv.BackupDir, maxGateFolder))}, textG8f)
		row.NeedsAck, row.AckClears = c.ackAction(), c.ackAction()
		return row, nil
	}
	var last *proto.BackupState
	if m.view.Snap != nil {
		last = m.view.Snap.Backup
	}
	if !m.online {
		if c.ackAction() && !backupReportCurrent(last, m.srv) {
			row := combine(keyBackup, labelBackup, []verdict{yellow(textG8k)}, textG8f)
			row.NeedsAck = true
			return row, nil
		}
		return combine(keyBackup, labelBackup, []verdict{unknown(labelBackup, m)}, textG8f), nil
	}
	b := monitor.BackupVerdict{Status: monitor.BackupStatusUnknown}
	if m.live && backupReportCurrent(last, m.srv) {
		b = monitor.JudgeBackup(m.view, m.srv, c.r.now())
	}
	switch b.Status {
	case monitor.BackupStatusOK:
		return combine(keyBackup, labelBackup, nil, ""), nil
	case monitor.BackupStatusStale, monitor.BackupStatusEmptyFile, monitor.BackupStatusNone, monitor.BackupStatusUnreadable:
		maxAge := m.srv.BackupMaxAgeHours
		if maxAge <= 0 {
			maxAge = monitor.DefaultBackupMaxAgeHours
		}
		return combine(keyBackup, labelBackup, []verdict{{status: GateRed, text: monitor.BackupMessage(b, m.srv.Name, maxAge)}}, textG8f), nil
	}
	if c.ackAction() {
		row := combine(keyBackup, labelBackup, []verdict{yellow(textG8k)}, textG8f)
		row.NeedsAck = true
		return row, nil
	}
	return combine(keyBackup, labelBackup, []verdict{unjudged(labelBackup, m)}, textG8f), nil
}

// backupReportCurrent reports whether the backup state b of a report is
// about the folder setting stored now (monitor.BackupGenCurrent, which the
// backup_stale alert and the backup card read too): its generation is ""
// (spec 5.12) or the server's current one, compared as a string.
func backupReportCurrent(b *proto.BackupState, srv store.Server) bool {
	return monitor.BackupGenCurrent(b, srv)
}

// ackAction reports whether the action asks for the backup tick when the
// backup row cannot be judged: a planned promote and a rebuild.
func (c *gateCtx) ackAction() bool {
	return c.in.Action == GatePromotePlanned || c.in.Action == GateRebuildOldMaster
}

// approvalRow: root on the old master approved its rebuild (G9).
func (c *gateCtx) approvalRow() (GateRow, error) {
	name := c.servers[len(c.servers)-1].srv.Name
	row := GateRow{Key: keyApproval, Label: labelApproval}
	switch {
	case c.in.Approval == nil:
		row.Status, row.Detail, row.Fix = GateYellow, fmt.Sprintf(textG9u, name), textG9f
	case !*c.in.Approval:
		row.Status, row.Detail, row.Fix = GateRed, fmt.Sprintf(textG9a, name), textG9f
	}
	return row, nil
}

// markRow is a yellow-only row for a settings mark (Pengaturan) not set.
func (c *gateCtx) markRow(key, label, setting, detail, fix string) (GateRow, error) {
	v, err := c.r.d.Store.GetSetting(setting)
	if err != nil {
		return GateRow{}, fmt.Errorf("prasyarat: pengaturan: %w", err)
	}
	row := GateRow{Key: key, Label: label}
	if v == "" {
		row.Status, row.Detail, row.Fix = GateYellow, detail, fix
	}
	return row, nil
}

// The replica port list row (R-118).
const (
	// textReplicaPortsFull is P874.
	textReplicaPortsFull = "Daftar port replika di master %s penuh sejak %s (%d port), jadi agent menolak mengunci master ini untuk promote terencana."
	// textReplicaPortsFullFix is P875.
	textReplicaPortsFullFix = "Di server master jalankan sudo dbpanel agent forget-replica-port semua (tanda penuh dihapus, dan hanya port " +
		"yang terbukti tidak dipakai yang dibuang). Lalu klik Periksa sekarang di halaman server itu dan muat ulang halaman ini. " +
		"Bila daftarnya penuh lagi: pilih port yang boleh dibuang; bila port itu dipakai replika yang masih tersambung, lepas dulu replika itu (Lepas replika di panel; untuk replika di luar panel, hentikan replikasinya di server itu), karena port replika yang tersambung masuk daftar lagi; hapus port itu dengan sudo dbpanel agent forget-replica-port <port>, lalu jalankan lagi sudo dbpanel agent forget-replica-port semua (menghapus satu port saja tidak menghapus tanda penuh)."
)

// replicaPortsRow: red while the master's live report says its replica port
// list is full, as mysql.lockForPromote refuses then (R-118). Otherwise
// there is no row: a report without the field (an older agent, a list not
// read) does not say the list is not full. None for the continuation of a
// recorded promote (ContinueSent): its master is locked already, and the row
// must not keep it from being finished.
func (c *gateCtx) replicaPortsRow() (GateRow, error) {
	m := c.master
	if c.in.ContinueSent || !m.live || m.view.Snap.ReplicaPortsFullSince <= 0 {
		return GateRow{}, nil
	}
	since := time.Unix(m.view.Snap.ReplicaPortsFullSince, 0).Local().Format("02-01-2006 15:04")
	v := red(textReplicaPortsFull, m.srv.Name, since, m.view.Snap.ReplicaPorts)
	return combine(keyReplicaPorts, labelReplicaPorts, []verdict{v}, textReplicaPortsFullFix), nil
}

// masterPortRow (yellow only, never red): the master's MySQL port answers
// the panel host, which is neither the master, the action's target nor one
// of its replicas (G11); or the address changed and waits for the master's
// next probe slot (T6).
func (c *gateCtx) masterPortRow() (GateRow, error) {
	row := GateRow{Key: keyMasterPort, Label: labelMasterPort}
	if c.topo.SourceHost == "" || c.topo.SourcePort == 0 {
		return row, nil
	}
	local := c.r.d.LocalServerID
	if local != 0 {
		// The master, or the action's target (Ruling R27: the old master of
		// a rebuild is about to become a replica).
		if local == c.master.srv.ID || local == c.in.TargetID {
			return row, nil
		}
		reps, err := c.r.d.Store.ListReplicas(c.topo.ID)
		if err != nil {
			return GateRow{}, fmt.Errorf("prasyarat: replika: %w", err)
		}
		for _, rep := range reps {
			if rep.ServerID == local {
				return row, nil
			}
		}
	}
	open, waitUntil := c.r.masterPortOpen(c.master.srv.ID, masterSourceAddr(*c.topo))
	switch {
	case !waitUntil.IsZero():
		// The address changed within the master's slot: not dialled until
		// it ends (spec 5.1). Yellow, and nothing for the user to fix.
		row.Status, row.Detail = GateYellow, fmt.Sprintf(textG11w, waitUntil.Local().Format("15:04"))
	case open:
		row.Status, row.Detail, row.Fix = GateYellow, fmt.Sprintf(textG11a, c.master.srv.Name), textG11f
	}
	return row, nil
}
