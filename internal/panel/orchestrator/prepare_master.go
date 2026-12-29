package orchestrator

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/grants"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/redact"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const (
	replPasswordLen = 24 // MySQL takes at most 32 characters in SOURCE_PASSWORD
	replAlphabet    = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
)

// missingGrantsError refuses a job whose admin account lacks grants (inv
// has MissingGrants): it names only the statements the panel builds from a
// strict parse of the agent's items (grants.Advise), each once, and, when
// any item was dropped, T28 once (new texts P69, P122), never the dropped
// items. An account whose name the panel will not quote gets P72 alone
// (ruling R87), with the privileges by the panel's own names.
func missingGrantsError(inv store.Inventory) error {
	adv := grants.Advise(inv.MissingGrants, inv.Account)
	list := strings.Join(adv.Statements, "; ")
	switch {
	case adv.Unquotable:
		return errors.New("akun MySQL admin kurang hak. " + grants.TextUnquotableAccount("server ini", "server ini", adv))
	case !adv.Unknown:
		return fmt.Errorf("akun MySQL admin kurang hak; jalankan GRANT berikut di server ini lalu Segarkan: %s", list)
	case len(adv.Statements) == 0:
		return errors.New(textGrantsUnknown) // P69
	default:
		// P122 (was P70): the statements first, then T28.
		return fmt.Errorf("akun MySQL admin kurang hak; jalankan GRANT berikut di server ini: %s. %s", list, grants.TextUnknownGrants)
	}
}

// textGrantsUnknown is P69 (not in the spec): the refusal when no item of
// the agent's MissingGrants parses, T28 after the reason.
const textGrantsUnknown = "akun MySQL admin kurang hak. " + grants.TextUnknownGrants

func prepareMasterStepNames() []string {
	return []string{"Periksa master", "Terapkan pengaturan", stepInstallCert, "Mulai ulang MySQL", "Verifikasi"}
}

// ErrPrepareQuarantined refuses preparing a quarantined old master as a
// master: with a topology of its own it would be a second writable master.
var ErrPrepareQuarantined = errors.New("server ini master lama yang dikarantina; bangun ulang sebagai replika atau hapus")

// The operator texts of a certificate that stops Siapkan master. Each is
// quoted in README.md and in web/templates/panduan.html.
const (
	// textMasterCertFailed is P530: the master's name, the cause and one of
	// textCertUnchanged and textCertNotBack.
	textMasterCertFailed = "Sertifikat MySQL tidak bisa dipasang di master %s, jadi master belum siap dipakai untuk replikasi. " +
		"Sebab: %s. %s Perbaiki sebabnya, lalu tekan Ulangi."
	// textCertUnchanged is P530's third sentence.
	textCertUnchanged = "Data dan sertifikat lama tidak berubah."
	// textCertNotBack is P530's third sentence when the rollback failed too.
	textCertNotBack = "Sertifikat lama juga tidak berhasil dimuat kembali; periksa TLS MySQL di server itu."
	// textCertNewKept is P830, the third sentence when MySQL would not load
	// the previous certificate again and stays on the new one.
	textCertNewKept = "Sertifikat lama tidak bisa dimuat kembali oleh MySQL, jadi MySQL di server itu sekarang memakai " +
		"sertifikat baru, yang belum tercatat di panel."
	// textCertNewUnsaved is P845, the third sentence while MySQL is set to a
	// certificate of the panel's that a restart would not load.
	textCertNewUnsaved = "MySQL di server itu sekarang memakai sertifikat dari panel yang pengaturannya belum tersimpan: " +
		"jangan mulai ulang MySQL di server itu sebelum Ulangi berhasil, karena sertifikat lama (bisa yang sudah habis " +
		"masa berlakunya) bisa dipakai lagi."
	// textCertSaveUnknown is P857, the third sentence when the agent could
	// not check whether the certificate settings are saved.
	textCertSaveUnknown = "Agent tidak bisa memeriksa apakah pengaturan sertifikat MySQL di server itu sudah tersimpan, " +
		"jadi apa yang terjadi bila MySQL dimulai ulang belum diketahui: jangan mulai ulang MySQL di server itu " +
		"sebelum Ulangi berhasil."
	// textCertMySQLUnasked is P883, the third sentence when MySQL did not
	// answer the agent. It may be running and hold an unsaved certificate
	// (a refused login, no free connection), so a restart is advised against
	// only there: a stopped or hung one has to be started for Ulangi.
	textCertMySQLUnasked = "Agent tidak berhasil bertanya ke MySQL di server itu, jadi apakah pengaturan sertifikatnya " +
		"sudah tersimpan belum diketahui. Bila MySQL itu masih berjalan dan tidak macet, jangan mulai ulang sebelum " +
		"Ulangi berhasil. Bila mati, nyalakan; bila macet, mulai ulang; bila sambungannya penuh, tunggu; bila login admin " +
		"ditolak, klik Hubungkan MySQL di halaman server itu."
	// textCertStateUnknown is P878, the third sentence when an install on
	// this server was never proven and this failure says nothing about it.
	textCertStateUnknown = "Data tidak diubah, tetapi panel belum tahu keadaan sertifikat di server ini, karena sebuah " +
		"pemasangan sertifikat di sana belum dipastikan hasilnya; pemasangan yang berhasil akan memastikannya."
	// textClientCert is P532, after the agent's words naming the accounts.
	textClientCert = "Panel wajib memasang sertifikat MySQL di server ini, dan itu akan memutus akun tersebut. Ubah dulu " +
		"akun itu supaya tidak memakai sertifikat klien (sebagai root MySQL: ALTER USER … REQUIRE SSL;) sesudah aplikasinya " +
		"siap, lalu tekan Ulangi. Bila akun itu harus tetap memakai sertifikat klien, server ini tidak bisa dipakai sebagai " +
		"master atau replika di panel."
	// textReadyMasterCertFailed is P615, P530 on a server that already is a
	// ready master: the master's name, the cause and one of
	// textReadyCertUnchanged and textCertNotBack.
	textReadyMasterCertFailed = "Sertifikat MySQL tidak bisa dipasang di master %s. Sebab: %s. %s Perbaiki sebabnya, lalu tekan Ulangi."
	// textReadyCertUnchanged is P615's third sentence.
	textReadyCertUnchanged = "Data dan sertifikat lama tidak berubah, dan master tetap dipakai seperti sebelumnya."
	// textPrepareOldAgent is P614, an agent that cannot check the served
	// certificate, refused before anything changes: the server's name.
	textPrepareOldAgent = "Agent di %s versi lama dan belum bisa memeriksa sertifikat yang disajikan MySQL. " +
		"Belum ada data yang diubah. Klik Pasang ulang agent di halaman server itu, jalankan perintahnya, lalu tekan Ulangi."
	// textPrepareAgain is P616, after the reason a stored Siapkan master job
	// cannot be run.
	textPrepareAgain = "Mulai lagi Siapkan master di halaman server itu."
	// textMasterCertUnproven is P610, the check in Verifikasi: the master's
	// name and the cause.
	textMasterCertUnproven = "Panel sudah memasang sertifikat MySQL di master %s, tetapi sesudah MySQL menyala sertifikat itu " +
		"belum terbukti disajikan. Sebab: %s. Login pemeriksaan dbpanel_cek tidak disentuh. Perbaiki sebabnya, lalu " +
		"tekan Ulangi; bila tetap sama, mulai lagi Siapkan master di halaman server itu supaya sertifikatnya dipasang ulang."
	// textMasterCertUnsure is P611, an install whose outcome is not known:
	// the master's name and the cause.
	textMasterCertUnsure = "Hasil pemasangan sertifikat MySQL di master %s tidak diketahui, jadi belum pasti " +
		"sertifikat mana yang dipakai MySQL. Sebab: %s. Perbaiki sebabnya, lalu tekan Ulangi; sertifikatnya dipasang lagi."
	// textServedOtherSerial is P612, a cause of P610: the serial served and
	// the one installed.
	textServedOtherSerial = "MySQL menyajikan sertifikat bernomor seri %s, bukan %s yang dicatat panel saat dipasang"
	// textMasterCertNotRecorded is P613, a job stored by an earlier panel
	// whose certificate step was skipped: the master's name.
	textMasterCertNotRecorded = "Sertifikat MySQL panel belum tercatat terpasang di master %s, jadi login pemeriksaan dbpanel_cek tidak " +
		"dibuat. Mulai lagi Siapkan master di halaman server itu."
)

// fitCause is err's text, censored and then cut so that the whole of format
// with it fits a step's message (stepErrText censors, then cuts at
// maxLogLine): the sentences after the cause, which name the way out, are
// never lost to a cut or to the censoring of a quote the cause left open.
// args are format's other fills, with "" where the cause goes.
func fitCause(err error, format string, args ...any) string {
	room := maxLogLine - len(fmt.Sprintf(format, args...))
	cause := strings.TrimRight(truncate(redact.Quotes(err.Error()), room), ". ")
	// A cut inside a kept quote, or a quote after which MySQL's text is
	// censored to the end, would censor what follows the cause: then the
	// cause, already censored, goes without its quotes.
	if after := cause + ". x y z"; redact.Quotes(after) != after {
		cause = strings.NewReplacer("'", "", `"`, "").Replace(cause)
	}
	return cause
}

// clientCertError is the agent's words naming the client-certificate
// accounts, then P532.
func clientCertError(agent error) error {
	return stepError(fitCause(agent, ". %s", textClientCert) + ". " + textClientCert)
}

// masterCertError words why the certificate of Siapkan master was not
// installed: P532 for client-certificate accounts, P611 when the outcome is
// not known, else P530.
func (jr *jobRun) masterCertError(cause error) error {
	name := jr.serverName(jr.job.ServerID)
	said := ""
	if te, ok := errors.AsType[agentTextError](cause); ok {
		said = te.text
	}
	if strings.Contains(said, proto.PhraseClientCertAccounts) {
		return clientCertError(cause)
	}
	if _, ok := errors.AsType[certUnsureError](cause); ok {
		return stepError(fmt.Sprintf(textMasterCertUnsure, name, fitCause(cause, textMasterCertUnsure, name, "")))
	}
	format, third := textMasterCertFailed, textCertUnchanged
	if jr.readyMaster() {
		format, third = textReadyMasterCertFailed, textReadyCertUnchanged
	}
	switch {
	// The restart warning first: it is what must not be lost.
	case strings.Contains(said, proto.PhraseNewCertUnsaved):
		third = textCertNewUnsaved
	case strings.Contains(said, proto.PhraseMySQLUnasked):
		third = textCertMySQLUnasked
	case strings.Contains(said, proto.PhraseCertSaveUnknown):
		third = textCertSaveUnknown
	case strings.Contains(said, proto.PhraseOldCertNotBack):
		third = textCertNotBack
	case strings.Contains(said, proto.PhraseNewCertKept):
		third = textCertNewKept
	// "Tidak berubah" only where no install on this server is left open.
	case jr.r.certUnproven(jr.job.ServerID):
		third = textCertStateUnknown
	}
	return stepError(fmt.Sprintf(format, name, fitCause(cause, format, name, "", third), third))
}

// readyMaster reports whether the job's server already is a master ready
// for replicas (Siapkan ulang): this job sets MasterReady only at its end.
// The flag alone outlives a replaced master, so the topology's login must
// have been made too.
func (jr *jobRun) readyMaster() bool {
	srv, err := jr.r.d.Store.GetServer(jr.job.ServerID)
	if err != nil || srv.Role != store.RoleMaster {
		return false
	}
	inv, err := jr.r.d.Store.GetInventory(jr.job.ServerID)
	if err != nil || !inv.MasterReady {
		return false
	}
	topo, err := jr.r.d.Store.GetTopologyByMaster(jr.job.ServerID)
	return err == nil && !topo.LoginUnconfirmed
}

// StartPrepareMaster starts the prepare_master job: check the server, make
// it a master (binary log, GTID, clone plugin), give its MySQL the panel's
// certificate (no restart needed; the job fails without it), restart when
// needed, and verify: the certificate seen served, then the replication
// account. It refuses a server whose MySQL is not connected or whose admin
// account lacks grants.
func (r *Runner) StartPrepareMaster(ctx context.Context, serverID int64) (string, error) {
	r.startMu.Lock()
	defer r.startMu.Unlock()
	srv, err := r.d.Store.GetServer(serverID)
	if err != nil {
		return "", err
	}
	if srv.Role == store.RoleReplica {
		return "", errors.New("server ini sudah menjadi replika; tidak bisa disiapkan sebagai master")
	}
	// An old master in quarantine with a topology of its own would be a
	// second writable master.
	if srv.Role == store.RoleQuarantined {
		return "", ErrPrepareQuarantined
	}
	inv, err := r.d.Store.GetInventory(serverID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && !inv.Connected) {
		return "", errors.New("MySQL di server ini belum dihubungkan; jalankan Hubungkan MySQL dulu")
	}
	if err != nil {
		return "", err
	}
	if len(inv.MissingGrants) > 0 {
		return "", missingGrantsError(inv)
	}
	if err := r.refuseBusy(serverID, "server ini"); err != nil {
		return "", err
	}
	if _, err := r.refuseRedGate(GateInput{Action: GatePrepareMaster, MasterID: serverID}); err != nil {
		return "", err
	}
	return r.createJob(KindPrepareMaster, serverID, 0, jobState{}, prepareMasterStepNames())
}

func (jr *jobRun) prepareMasterSteps() []step {
	names := prepareMasterStepNames()
	return []step{
		{names[0], jr.masterPreflight},
		{names[1], jr.masterConfigure},
		{names[2], jr.mustInstallCert(jr.job.ServerID, jr.masterCertError)},
		{names[3], jr.masterRestart},
		{names[4], jr.masterVerify},
	}
}

func (jr *jobRun) masterPreflight(ctx context.Context, _ bool) (outcome, error) {
	if err := jr.releaseDebtStep(ctx); err != nil {
		return outcome{}, err
	}
	var res proto.PreflightResult
	if err := jr.call(ctx, jr.job.ServerID, "mysql.preflight",
		proto.PreflightParams{Role: "master", ReplUser: replUser}, &res); err != nil {
		return outcome{}, err
	}
	if err := jr.r.storePreflight(jr.job.ServerID, res); err != nil {
		jr.r.log.Warn("store preflight", "job", jr.job.ID, "err", err)
	}
	jr.logChecks(res.Checks)
	if res.Worst == proto.CheckFail {
		return outcome{}, agentTextError{server: jr.serverName(jr.job.ServerID), text: failedChecks(res.Checks, proto.CheckFail)}
	}
	if !res.ServedCertCheck {
		// Such an agent would take Verifikasi's check for an install and
		// fail it after the certificate was put in place.
		if jr.r.d.Alerts != nil {
			jr.r.d.Alerts.AgentNeedsUpgrade(jr.job.ServerID)
		}
		return outcome{}, stepError(fmt.Sprintf(textPrepareOldAgent, jr.serverName(jr.job.ServerID)))
	}
	if len(res.LegacyAccounts) > 0 {
		return outcome{}, stepError(fmt.Sprintf(textLegacyAccount, jr.serverName(jr.job.ServerID),
			dropLegacyHint(res.LegacyAccounts)))
	}
	if res.ClientCertRefusal != "" {
		// Before anything is changed; the install would refuse (step 3).
		return outcome{}, clientCertError(agentTextError{server: jr.serverName(jr.job.ServerID), text: res.ClientCertRefusal})
	}
	jr.st.MasterPort = res.Status.Port
	jr.save()
	return done("MySQL %s; pemeriksaan terburuk: %s", agentPart(res.Status.Version, maxShownValue), agentPart(res.Worst, maxShownValue)), nil
}

func (jr *jobRun) masterConfigure(ctx context.Context, _ bool) (outcome, error) {
	var res proto.ConfigureResult
	if err := jr.call(ctx, jr.job.ServerID, "mysql.configure",
		proto.ConfigureParams{Role: "master", EnableClone: true, GTID: true}, &res); err != nil {
		return outcome{}, jr.withP393Panel(err)
	}
	for i, a := range res.Applied {
		if i == maxAgentList {
			jr.logf("info", "Diterapkan: … dan %d lagi", len(res.Applied)-maxAgentList)
			break
		}
		jr.logf("info", "Diterapkan: %s", a) // one line (logf)
		if a == "binlog_format=ROW" {
			jr.logf("warn", "Format binlog sekarang ROW untuk koneksi baru. Koneksi aplikasi yang sudah terbuka tetap memakai "+
				"format lama sampai tersambung ulang; restart aplikasi (atau MySQL) di jam sepi sebelum membuat replika.")
		}
	}
	if res.ConfigPath != "" {
		jr.logf("info", "Pengaturan ditulis ke %s (server_id %d).", res.ConfigPath, res.ServerID)
	}
	// Here, not with the login: the certificate must hold the topology's
	// source address.
	if _, err := jr.ensureTopology(); err != nil {
		return outcome{}, err
	}
	jr.st.NeedsRestart, jr.st.RestartReasons = res.NeedsRestart, res.RestartReasons
	jr.save()
	if res.NeedsRestart {
		const head = "perlu restart: "
		return done(head+"%s", panelText(jr.r.agentListQuote(jr.job.ServerID, res.RestartReasons, maxStepMessage-len(head)))), nil
	}
	return done("diterapkan tanpa restart"), nil
}

// textP393Panel is the sentence the panel adds after the agent's refusal of
// configure{master} (P393, spec 9, M3) while the panel still records the
// server as a replica. It names Lepas replika, which finishes on a server the
// agent has released (TestE2EDetachUnassignedCompletes), and "perintah root
// di atas", which is the one P393 gives.
const textP393Panel = "Atau dari panel: Lepas replika, lalu jalankan perintah root di atas."

// withP393Panel adds textP393Panel after the agent's words in err when the
// agent refused configure{master} and the panel records the job's server as
// a replica. It reads no word of the agent's: the sentence follows from the
// panel's own record. Any other error, and a record that cannot be read, is
// returned as it is.
func (jr *jobRun) withP393Panel(err error) error {
	if _, ok := errors.AsType[agentTextError](err); !ok {
		return err
	}
	if _, gerr := jr.r.d.Store.GetReplicaByServer(jr.job.ServerID); gerr != nil {
		return err
	}
	return fmt.Errorf("%w %s", err, textP393Panel)
}

// replRowRe finds the replication account's rows the agent's refusal
// names ('dbpanel_cek'@'host', read from mysql.user).
var replRowRe = regexp.MustCompile(`'` + regexp.QuoteMeta(replUser) + `'@'[^'\\]*'`)

// legacyLoginName is the replication account every replica of an older
// dbpanel shared; Siapkan master stops while the master has it.
const legacyLoginName = "dbpanel_repl"

// textLegacyAccount is P550: the master's name and the DROP USER.
const textLegacyAccount = "Di server %s masih ada akun dbpanel_repl dari pemasangan lama. Akun itu bisa menyalin data dari " +
	"alamat mana pun, jadi Siapkan master berhenti sebelum mengubah apa pun. Bila tidak ada server lain yang " +
	"memakainya, jalankan sebagai root MySQL di server itu: %s Lalu tekan Ulangi."

var legacyRowRe = regexp.MustCompile("^'" + legacyLoginName + `'@'[^'\\]*'$`)

// dropLegacyHint is the DROP USER of the old account's rows as the agent
// reports them; a row that is not one of that account never enters the
// command.
func dropLegacyHint(reported []string) string {
	var rows []string
	for _, r := range reported {
		if len(rows) < maxAgentList && legacyRowRe.MatchString(r) && !slices.Contains(rows, r) {
			rows = append(rows, r)
		}
	}
	if len(rows) == 0 {
		rows = []string{"'" + legacyLoginName + "'@'%'"}
	}
	return "DROP USER " + strings.Join(rows, ", ") + ";"
}

// dropReplUserHint is the DROP USER that clears the rows of the check login
// named in refusal, the agent's words; the login prepare_master makes ('%')
// when it names none.
func dropReplUserHint(refusal string) string {
	var rows []string
	for _, r := range replRowRe.FindAllString(refusal, -1) {
		if !slices.Contains(rows, r) {
			rows = append(rows, r)
		}
	}
	if len(rows) == 0 {
		rows = []string{"'" + replUser + "'@'%'"}
	}
	return "DROP USER " + strings.Join(rows, ", ") + ";"
}

// textForeignCheckLogin stops Siapkan master on a check login the panel
// cannot use: its name and the DROP USER.
const textForeignCheckLogin = "login pemeriksaan %s sudah ada di master ini dari persiapan sebelumnya, dan master yang " +
	"dipin tidak mengizinkan panel mengganti sandinya. Bila tidak ada replika lain yang memakainya, hapus akun itu di " +
	"server ini (%s) lalu klik Ulangi."

// textMasterCheckLogin is P709, a check login that cannot be used for another
// reason than an older preparation: its name and the cause.
const textMasterCheckLogin = "login pemeriksaan %s belum bisa dipakai di master ini (%s). Sesudah sebabnya " +
	"diperbaiki, tekan Ulangi."

// accountExistsOnPinnedMaster is the words of the agent's refusal to
// change an existing account on a pinned master.
const accountExistsOnPinnedMaster = "sudah ada di master yang dipin"

// masterLogin makes the check login, last in Siapkan master: no new
// login on a master whose certificate is not proven.
func (jr *jobRun) masterLogin(ctx context.Context) error {
	password, err := jr.ensureTopology()
	if err != nil {
		return err
	}
	topo, err := jr.r.d.Store.GetTopologyByMaster(jr.job.ServerID)
	if err != nil {
		return err
	}
	// "%": the replicas' addresses are not known yet when the master is
	// prepared. The login is guarded by its 24-character random password
	// and TLS, and holds no privilege.
	var res proto.EnsureCheckAccountResult
	err = jr.call(ctx, jr.job.ServerID, "mysql.ensureCheckAccount",
		proto.EnsureCheckAccountParams{Password: password}, &res)
	switch {
	case err != nil && !strings.Contains(err.Error(), accountExistsOnPinnedMaster):
		return err
	case err != nil:
		return fmt.Errorf(textForeignCheckLogin+" %w", replUser, dropReplUserHint(err.Error()), err)
	case !res.LoginOK && checkLoginCause(res, false) != "":
		return fmt.Errorf(textMasterCheckLogin, replUser, checkLoginCause(res, false))
	case !res.LoginOK:
		// A login of the name with another password, or a locked one.
		return fmt.Errorf(textForeignCheckLogin, replUser, dropReplUserHint(""))
	case !res.Created:
		// Prepared before with the topology's password: it stays.
		jr.logf("info", "Login pemeriksaan %s sudah ada di master; sandinya tidak diubah.", replUser)
	}
	jr.warnNativeCheckLogin(res, textCheckLoginNativeWarn, jr.job.ServerID)
	if err := jr.r.d.Store.SetLoginConfirmed(topo.ID); err != nil {
		return err
	}
	jr.logf("info", "Login pemeriksaan %s siap (hanya lewat koneksi TLS).", replUser)
	return nil
}

// checkServedCert has the agent prove that MySQL still serves the installed
// certificate (check_only), and that it is the one server_tls records.
func (jr *jobRun) checkServedCert(ctx context.Context, serverID int64) error {
	rec, err := jr.r.d.Store.GetServerTLS(serverID)
	if err != nil {
		return fmt.Errorf("baca catatan sertifikat MySQL: %w", err)
	}
	srv, err := jr.r.d.Store.GetServer(serverID)
	if err != nil {
		return err
	}
	var res proto.TLSInstallResult
	if err := jr.tlsCall(ctx, serverID, "mysql.tlsInstall",
		proto.TLSInstallParams{CheckOnly: true, VerifyHost: srv.Address}, &res); err != nil {
		return err
	}
	if res.Serial != rec.CertSerial {
		return fmt.Errorf(textServedOtherSerial, agentPart(res.Serial, 64), rec.CertSerial)
	}
	return nil
}

// ensureTopology returns the replication password of the master's topology,
// creating the topology with a new sealed password when it has none.
func (jr *jobRun) ensureTopology() (password string, err error) {
	r := jr.r
	topo, err := r.d.Store.GetTopologyByMaster(jr.job.ServerID)
	if err == nil {
		plain, err := r.d.Secrets.Open(topo.ReplPasswordEnc)
		if err != nil {
			return "", fmt.Errorf("buka password replikasi tersimpan: %w", err)
		}
		return string(plain), nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	password, err = newReplPassword()
	if err != nil {
		return "", err
	}
	enc, err := r.d.Secrets.Seal([]byte(password))
	if err != nil {
		return "", fmt.Errorf("segel password replikasi: %w", err)
	}
	srv, err := r.d.Store.GetServer(jr.job.ServerID)
	if err != nil {
		return "", err
	}
	port := jr.st.MasterPort
	if port == 0 {
		port = 3306
	}
	if _, err := r.d.Store.CreateTopology(srv.ID, replUser, enc, r.sourceHost(srv), port); err != nil {
		return "", err
	}
	jr.logf("info", "Topologi dibuat; password replikasi dibuat panel dan disimpan tersegel.")
	return password, nil
}

// newReplPassword is replPasswordLen random characters from replAlphabet.
func newReplPassword() (string, error) {
	b := make([]byte, replPasswordLen)
	n := big.NewInt(int64(len(replAlphabet)))
	for i := range b {
		k, err := rand.Int(rand.Reader, n)
		if err != nil {
			return "", err
		}
		b[i] = replAlphabet[k.Int64()]
	}
	return string(b), nil
}

// masterRestart restarts the master when the user approves ("Restart
// MySQL di master sekarang"). Without the approval (the first pass, or
// "Sudah saya restart — periksa lagi") it reads the values in effect: when
// the user restarted MySQL themselves they no longer need a restart and
// the step ends without restarting the production master again.
func (jr *jobRun) masterRestart(ctx context.Context, approved bool) (outcome, error) {
	if !jr.st.NeedsRestart {
		return skipped("tidak perlu restart"), nil
	}
	if !approved {
		var st proto.MySQLStatus
		if err := jr.call(ctx, jr.job.ServerID, "mysql.status", nil, &st); err != nil {
			return outcome{}, err
		}
		if pending := pendingRestart(st); len(pending) == 0 {
			jr.st.NeedsRestart = false
			jr.save()
			jr.logf("info", "MySQL di %s sudah memakai pengaturan baru (binary log aktif, menerima koneksi jaringan); tidak perlu restart dari panel.",
				jr.serverName(jr.job.ServerID))
			return done("sudah direstart di luar panel"), nil
		} else if jr.st.WaitReason == WaitRestart {
			jr.logf("warn", "MySQL belum direstart: %s.", strings.Join(pending, "; "))
		}
		jr.st.WaitReason = WaitRestart
		jr.save()
		return wait(jr.restartMessage()), nil
	}
	var res proto.RestartResult
	if err := jr.callWithin(ctx, restartTimeout, jr.job.ServerID, "mysql.restart", nil, &res); err != nil {
		return outcome{}, err
	}
	jr.logf("info", "MySQL dimulai ulang dalam %d ms.", res.TookMs)
	jr.st.NeedsRestart = false
	jr.save()
	return done("dimulai ulang dalam %d ms", res.TookMs), nil
}

// pendingRestart lists what the master still needs a restart for, read
// from the values in effect: the same reasons mysql.configure gives.
func pendingRestart(st proto.MySQLStatus) []string {
	var out []string
	if !st.LogBin {
		out = append(out, "binary log masih OFF")
	}
	if loopbackOnly(st.BindAddress) {
		out = append(out, "MySQL masih hanya mendengar di "+agentPart(st.BindAddress, maxShownValue))
	}
	return out
}

// loopbackOnly reports whether every address in bind_address is loopback.
func loopbackOnly(bind string) bool {
	if strings.TrimSpace(bind) == "" {
		return false
	}
	for _, a := range strings.Split(bind, ",") {
		a, _, _ = strings.Cut(strings.TrimSpace(a), "/")
		if strings.EqualFold(a, "localhost") {
			continue
		}
		if ip := net.ParseIP(a); ip == nil || !ip.IsLoopback() {
			return false
		}
	}
	return true
}

// restartMessage explains why the master must restart and what it costs:
// the panel's own sentences first, whole, then the agent's reasons,
// labelled as its words and bounded so that the message stays within
// maxStepMessage (ruling D59). The firewall sentence is decided on the
// raw reasons.
func (jr *jobRun) restartMessage() string {
	var b strings.Builder
	fmt.Fprintf(&b, "MySQL di %s perlu dimulai ulang. ", jr.serverName(jr.job.ServerID))
	b.WriteString("Aplikasi yang memakai database ini akan terputus beberapa detik; lakukan di jam sepi. " +
		"Bila Anda merestart MySQL sendiri nanti, klik Sudah saya restart — periksa lagi.")
	for _, reason := range jr.st.RestartReasons {
		if strings.Contains(strings.ToLower(reason), "bind-address") {
			port := jr.st.MasterPort
			if port == 0 {
				port = 3306
			}
			fmt.Fprintf(&b, " MySQL akan menerima koneksi dari semua alamat jaringan; pastikan firewall membatasi port %d.", port)
			break
		}
	}
	if len(jr.st.RestartReasons) > 0 {
		b.WriteString(" ")
		b.WriteString(jr.r.agentListQuote(jr.job.ServerID, jr.st.RestartReasons, maxStepMessage-b.Len()))
	}
	return b.String()
}

func (jr *jobRun) masterVerify(ctx context.Context, _ bool) (outcome, error) {
	r := jr.r
	var st proto.MySQLStatus
	if err := jr.call(ctx, jr.job.ServerID, "mysql.status", nil, &st); err != nil {
		return outcome{}, err
	}
	readAt := r.now()
	if p := masterProblems(st); p != "" {
		return outcome{}, errors.New("master belum siap: " + p)
	}
	srv, err := r.d.Store.GetServer(jr.job.ServerID)
	if err != nil {
		return outcome{}, err
	}
	if err := jr.checkServedCert(ctx, srv.ID); errors.Is(err, store.ErrNotFound) {
		return outcome{}, stepError(fmt.Sprintf(textMasterCertNotRecorded, srv.Name))
	} else if err != nil {
		if ctx.Err() != nil {
			return outcome{}, err
		}
		return outcome{}, stepError(fmt.Sprintf(textMasterCertUnproven, srv.Name,
			fitCause(err, textMasterCertUnproven, srv.Name, "")))
	}
	if err := jr.masterLogin(ctx); err != nil {
		return outcome{}, err
	}
	topo, err := r.d.Store.GetTopologyByMaster(srv.ID)
	if err != nil {
		return outcome{}, err
	}
	// The stored source address (host and port; the user may have set it
	// on the master page, e.g. behind NAT) is what replicas use: a re-run
	// keeps it. Only a topology without one takes the server's address
	// and the port MySQL listens on.
	host, port := topo.SourceHost, topo.SourcePort
	if host == "" || port == 0 {
		host, port = r.sourceHost(srv), st.Port
		// The panel takes the address itself: no one is recorded as
		// having set it (the master page then names no author).
		if err := r.d.Store.SetTopologySource(topo.ID, host, port, "", time.Time{}); err != nil {
			return outcome{}, err
		}
	}
	if err := r.updateInventory(srv.ID, func(inv *store.Inventory) { inv.MasterReady = true }); err != nil {
		return outcome{}, err
	}
	if err := r.d.Store.SetServerRole(srv.ID, store.RoleMaster); err != nil {
		return outcome{}, err
	}
	// What this master holds now is the record its reports are compared
	// with, and ends an alarm of the earlier one (monitor/master_data.go).
	if err := r.d.Store.RecordMasterData(topo.ID, srv.ID, monitor.MasterSeed(st.ServerUUID, st.GTIDExecuted, readAt)); err != nil {
		return outcome{}, err
	}
	jr.logf("info", "Master siap: binary log ON, GTID ON, format ROW; replika menghubungi %s:%d "+
		"(alamat tersimpan; ubah di halaman master bila alamat master berubah).", host, port)
	return done("master siap"), nil
}

// masterProblems lists what keeps st from serving replicas, "" when nothing.
func masterProblems(st proto.MySQLStatus) string {
	var p []string
	if st.ServerID == 0 {
		p = append(p, "server_id 0")
	}
	if !st.LogBin {
		p = append(p, "log_bin OFF")
	}
	if st.GTIDMode != "ON" {
		p = append(p, "gtid_mode "+st.GTIDMode)
	}
	if !st.EnforceGTID {
		p = append(p, "enforce_gtid_consistency OFF")
	}
	if st.BinlogFormat != "ROW" {
		p = append(p, "binlog_format "+st.BinlogFormat)
	}
	return strings.Join(p, ", ")
}

// storePreflight keeps the latest preflight answer in the inventory.
func (r *Runner) storePreflight(serverID int64, res proto.PreflightResult) error {
	b, err := json.Marshal(res)
	if err != nil {
		return err
	}
	return r.updateInventory(serverID, func(inv *store.Inventory) { inv.PreflightJSON = string(b) })
}
