package orchestrator

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/hub"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// MySQL server certificates from the panel's MySQL CA (spec 5.9). The
// agent makes the key and a CSR (mysql.tlsRequest), the panel signs it for
// the names it knows itself (the server's address and, for a master, the
// address replicas use), and the agent installs it and has MySQL load it
// without a restart (mysql.tlsInstall); server_tls records it.
//
// The mysql_tls job ("Pasang sertifikat MySQL" on the server page, and the
// daily renewal) runs those three steps; "Siapkan master", "Buat replika"
// and "Resync ulang" run them as one step. A replica verifies its master's
// certificate (replication, dump, CLONE) when the master has one
// (server_tls).

// MySQLCA signs the MySQL server certificates; the panel passes its
// *ca.MySQLCA.
type MySQLCA interface {
	IssueMySQLCert(csrPEM []byte, serverID int64, hosts []string) (certPEM []byte, serial string, notAfter time.Time, err error)
	CAPEM() []byte
}

const (
	// tlsRenewBefore: a certificate expiring sooner is renewed by the
	// daily check.
	tlsRenewBefore = 30 * 24 * time.Hour

	stepInstallCert = "Pasang sertifikat MySQL"
)

func mysqlTLSStepNames() []string {
	return []string{"Minta kunci dan permintaan sertifikat", "Terbitkan sertifikat", "Pasang sertifikat di MySQL"}
}

// StartMySQLTLS starts the mysql_tls job: a new key and certificate for the
// server's MySQL. It refuses a server whose MySQL is not connected, whose
// admin account lacks grants (ALTER INSTANCE RELOAD TLS needs
// CONNECTION_ADMIN), or that has an unfinished job.
func (r *Runner) StartMySQLTLS(ctx context.Context, serverID int64) (string, error) {
	r.startMu.Lock()
	defer r.startMu.Unlock()
	srv, err := r.d.Store.GetServer(serverID)
	if err != nil {
		return "", err
	}
	if r.quarantinedForTLS(srv) {
		return "", errMySQLTLSQuarantined
	}
	if srv.Address == "" {
		return "", errors.New("server ini belum terhubung ke panel")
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
	return r.createJob(KindMySQLTLS, serverID, 0, jobState{}, mysqlTLSStepNames())
}

// errMySQLTLSQuarantined refuses a new certificate for a quarantined old
// master: its agent needs root's approval for it, and its rebuild installs
// one.
var errMySQLTLSQuarantined = errors.New("Server ini dikarantina (quarantined); sertifikat MySQL-nya dipasang lagi saat dibangun ulang sebagai replika.")

// RenewMySQLTLS is the daily check: it starts mysql_tls for every server
// whose certificate expires within tlsRenewBefore, whose agent is online,
// that has no unfinished job and is not quarantined, and returns the jobs
// it started. A server it skips is tried again the next day.
func (r *Runner) RenewMySQLTLS(ctx context.Context) []string {
	recs, err := r.d.Store.ListServerTLSExpiring(r.now().Add(tlsRenewBefore))
	if err != nil {
		r.log.Warn("list expiring mysql certificates", "err", err)
		return nil
	}
	var ids []string
	for _, rec := range recs {
		if ctx.Err() != nil {
			break
		}
		if srv, err := r.d.Store.GetServer(rec.ServerID); err == nil && r.quarantinedForTLS(srv) {
			r.log.Info("mysql certificate renewal skipped: quarantined", "server_id", rec.ServerID, "not_after", rec.NotAfter)
			continue
		}
		if !r.d.Hub.IsOnline(rec.ServerID) {
			r.log.Info("mysql certificate renewal postponed: agent offline", "server_id", rec.ServerID, "not_after", rec.NotAfter)
			continue
		}
		if _, busy, err := r.d.Store.ActiveJobForServer(rec.ServerID); err != nil || busy {
			r.log.Info("mysql certificate renewal postponed: server busy", "server_id", rec.ServerID, "err", err)
			continue
		}
		id, err := r.StartMySQLTLS(ctx, rec.ServerID)
		if err != nil {
			r.log.Warn("mysql certificate renewal refused", "server_id", rec.ServerID, "err", logErr(err))
			continue
		}
		r.log.Info("mysql certificate renewal started", "server_id", rec.ServerID, "job", id, "not_after", rec.NotAfter)
		ids = append(ids, id)
	}
	return ids
}

// mysqlTLSSteps are the steps of mysql_tls for the job's server.
func (jr *jobRun) mysqlTLSSteps() []step {
	return jr.tlsSteps(jr.job.ServerID)
}

// tlsSteps request, issue and install serverID's certificate.
func (jr *jobRun) tlsSteps(serverID int64) []step {
	n := mysqlTLSStepNames()
	return []step{
		{n[0], func(ctx context.Context, _ bool) (outcome, error) { return jr.tlsRequest(ctx, serverID) }},
		{n[1], func(context.Context, bool) (outcome, error) { return jr.tlsIssue(serverID) }},
		{n[2], func(ctx context.Context, _ bool) (outcome, error) { return jr.tlsInstall(ctx, serverID) }},
	}
}

// installCert is one step that runs tlsSteps for serverID: "Pasang
// sertifikat MySQL" in Siapkan master and Buat replika.
func (jr *jobRun) installCert(serverID int64) func(ctx context.Context, approved bool) (outcome, error) {
	return func(ctx context.Context, approved bool) (outcome, error) {
		var out outcome
		for _, s := range jr.tlsSteps(serverID) {
			o, err := s.fn(ctx, approved)
			if err != nil {
				return outcome{}, err
			}
			out = o
		}
		return out, nil
	}
}

// mustInstallCert is installCert for a step that fails without the
// certificate; wrap words the failure. A canceled job keeps its own error.
func (jr *jobRun) mustInstallCert(serverID int64, wrap func(cause error) error) func(context.Context, bool) (outcome, error) {
	install := jr.installCert(serverID)
	return func(ctx context.Context, approved bool) (outcome, error) {
		out, err := install(ctx, approved)
		if err != nil && ctx.Err() == nil {
			return outcome{}, wrap(err)
		}
		return out, err
	}
}

// certUnsureError is the failure of an install after which the panel does
// not know which certificate MySQL serves: the answer was lost, or it was
// not the issued one or could not be recorded. Its text is err's.
type certUnsureError struct{ err error }

func (e certUnsureError) Error() string { return e.err.Error() }
func (e certUnsureError) Unwrap() error { return e.err }

// oldAgentError is a TLS command the server's agent does not know: it is
// from before the panel's MySQL certificates (Plan 4a). Its text tells the
// user what to do; it unwraps to a stepError, so it is shown as it is.
type oldAgentError struct{ stepError }

func (e oldAgentError) Unwrap() error { return e.stepError }

// tlsCall is jr.call for a TLS command: an agent that does not know cmd
// is marked as needing an update and the error says how to update it.
func (jr *jobRun) tlsCall(ctx context.Context, serverID int64, cmd string, params, result any) error {
	err := jr.call(ctx, serverID, cmd, params, result)
	if !errors.Is(err, &proto.Error{Code: proto.CodeUnknownCommand}) {
		return err
	}
	if jr.r.d.Alerts != nil {
		jr.r.d.Alerts.AgentNeedsUpgrade(serverID)
	}
	return oldAgentError{stepError(fmt.Sprintf("Agent di %s versi lama dan belum mengenal sertifikat MySQL. "+
		"Klik Pasang ulang agent di halaman server itu, jalankan perintahnya, lalu Ulangi.", jr.serverName(serverID)))}
}

// isOldAgent reports whether err is an oldAgentError.
func isOldAgent(err error) bool {
	var oe oldAgentError
	return errors.As(err, &oe)
}

func (jr *jobRun) tlsRequest(ctx context.Context, serverID int64) (outcome, error) {
	if jr.r.d.MySQLCA == nil {
		return outcome{}, errors.New("penerbit sertifikat MySQL panel tidak tersedia")
	}
	var res proto.TLSRequestResult
	if err := jr.tlsCall(ctx, serverID, "mysql.tlsRequest", nil, &res); err != nil {
		return outcome{}, err
	}
	jr.st.TLSCSR, jr.st.TLSCert = res.CSRPEM, ""
	jr.save()
	return done("kunci baru dibuat di %s", jr.serverName(serverID)), nil
}

func (jr *jobRun) tlsIssue(serverID int64) (outcome, error) {
	if jr.r.d.MySQLCA == nil {
		return outcome{}, errors.New("penerbit sertifikat MySQL panel tidak tersedia")
	}
	if jr.st.TLSCSR == "" {
		return outcome{}, errors.New("permintaan sertifikat belum ada; mulai lagi dari tahap pertama")
	}
	hosts, err := jr.r.certHosts(serverID)
	if err != nil {
		return outcome{}, err
	}
	certPEM, serial, notAfter, err := jr.r.d.MySQLCA.IssueMySQLCert([]byte(jr.st.TLSCSR), serverID, hosts)
	if err != nil {
		return outcome{}, err
	}
	jr.st.TLSCert = string(certPEM)
	jr.save()
	jr.logf("info", "Sertifikat MySQL %s untuk %s diterbitkan (nomor seri %s, berlaku sampai %s).",
		jr.serverName(serverID), strings.Join(hosts, ", "), serial, notAfter.Format(time.DateOnly))
	return done("berlaku sampai %s", notAfter.Format(time.DateOnly)), nil
}

func (jr *jobRun) tlsInstall(ctx context.Context, serverID int64) (outcome, error) {
	if jr.st.TLSCert == "" {
		return outcome{}, errors.New("sertifikat belum diterbitkan; mulai lagi dari tahap pertama")
	}
	srv, err := jr.r.d.Store.GetServer(serverID)
	if err != nil {
		return outcome{}, err
	}
	unproven, err := jr.r.beginCertInstall(serverID)
	if err != nil {
		return outcome{}, err
	}
	var res proto.TLSInstallResult
	jr.lastRaw = nil
	if err := jr.tlsCall(ctx, serverID, "mysql.tlsInstall", proto.TLSInstallParams{
		CertPEM: jr.st.TLSCert, CAPEM: string(jr.r.d.MySQLCA.CAPEM()), VerifyHost: srv.Address,
	}, &res); err != nil {
		jr.r.certInstallFailed(serverID, unproven, jr.lastRaw)
		if !jr.lastRefused && !jr.lastNotSent {
			return outcome{}, certUnsureError{err}
		}
		return outcome{}, err
	}
	// SEC-63c: the serial the agent saw MySQL serve must be the one the
	// panel issued; server_tls records nothing else.
	if err := matchIssuedSerial(jr.st.TLSCert, res.Serial); err != nil {
		return outcome{}, certUnsureError{err}
	}
	if err := jr.r.d.Store.SetServerTLS(store.ServerTLS{ServerID: serverID, CertSerial: res.Serial, NotAfter: res.NotAfter,
		InstalledAt: jr.r.now(), Hosts: certNames(jr.st.TLSCert)}); err != nil {
		return outcome{}, certUnsureError{err}
	}
	jr.r.certInstallRecorded(serverID)
	jr.st.TLSCSR, jr.st.TLSCert = "", ""
	jr.save()
	jr.logf("info", "Sertifikat MySQL terpasang di %s dan langsung dipakai, tanpa restart MySQL.", srv.Name)
	return done("terpasang; berlaku sampai %s", res.NotAfter.Format(time.DateOnly)), nil
}

// settingCertUnproven, followed by a server's id, is set while the panel
// does not know what certificate that server holds: from the moment an
// install is sent until one is recorded, or until the agent answers that
// this one left things as they were and none before it was open. It is kept
// per server, as the next job must know it too.
const settingCertUnproven = "mysql_cert_unproven:"

// certUnproven reports whether settingCertUnproven is set; a setting that
// cannot be read is set.
func (r *Runner) certUnproven(serverID int64) bool {
	v, err := r.d.Store.GetSetting(settingCertUnproven + strconv.FormatInt(serverID, 10))
	return err != nil || v != ""
}

// beginCertInstall records that an install is about to be sent to serverID
// and returns whether an earlier one was still open.
func (r *Runner) beginCertInstall(serverID int64) (unproven bool, err error) {
	unproven = r.certUnproven(serverID)
	if err := r.d.Store.SetSetting(settingCertUnproven+strconv.FormatInt(serverID, 10), "1"); err != nil {
		return unproven, fmt.Errorf("catat pemasangan sertifikat MySQL: %w", err)
	}
	return unproven, nil
}

// certInstallFailed closes the install that failed with err when nothing is
// left open: none was open before, and this one is known to have changed
// nothing, as it never left the panel, the agent does not know the command,
// or the agent answered so (proto.Error.Unchanged). The words of a failure
// are not read: they may be cut.
func (r *Runner) certInstallFailed(serverID int64, unproven bool, err error) {
	var pe *proto.Error
	if unproven || !(hub.NotSent(err) || errors.As(err, &pe) && (pe.Unchanged || pe.Code == proto.CodeUnknownCommand)) {
		return
	}
	r.certInstallRecorded(serverID)
}

// certInstallRecorded clears settingCertUnproven. A write that fails leaves
// it set, which only makes a later failure say less.
func (r *Runner) certInstallRecorded(serverID int64) {
	if err := r.d.Store.SetSetting(settingCertUnproven+strconv.FormatInt(serverID, 10), ""); err != nil {
		slog.Warn("clear mysql certificate mark", "server", serverID, "err", err)
	}
}

// certSerial is the serial of the PEM certificate certPEM as agents
// report it (32 hex digits); "" when it does not parse.
func certSerial(certPEM string) string {
	block, _ := pem.Decode([]byte(certPEM))
	if block == nil {
		return ""
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%032x", cert.SerialNumber)
}

// matchIssuedSerial refuses got, the serial an agent reports installed,
// unless it is the serial of certPEM, the certificate the panel issued
// (SEC-63c); an issued certificate that does not parse matches nothing.
func matchIssuedSerial(certPEM, got string) error {
	want := certSerial(certPEM)
	if want == "" {
		return stepError("sertifikat yang diterbitkan panel tidak terbaca; sertifikat tidak dicatat. Mulai lagi dari tahap pertama")
	}
	if got != want {
		return stepError(fmt.Sprintf("agent melaporkan sertifikat terpasang dengan nomor seri %s, bukan %s yang "+
			"diterbitkan panel; sertifikat tidak dicatat. Periksa server itu lalu Ulangi", agentPart(got, 64), want))
	}
	return nil
}

// verifiedLink reports whether rs shows the receiver connected (IO Yes,
// no error) with SOURCE_SSL_VERIFY_SERVER_CERT=1.
func verifiedLink(rs *proto.ReplicaStatus) bool {
	return rs != nil && rs.IORunning == "Yes" && rs.LastIOErrno == 0 && rs.SSLVerifyServerCert
}

// awaitVerifiedLink waits, up to verifyIOWait, until the replica on
// serverID reports its receiver connected with verification
// (verifiedLink), starting from rs, the status START REPLICA answered.
// tls_verified is set only on true (SEC-63c). A receiver connected
// without verification, or an agent that does not report it, is false at
// once: waiting does not change it. last is the status last seen.
func (jr *jobRun) awaitVerifiedLink(ctx context.Context, serverID int64, rs *proto.ReplicaStatus) (last *proto.ReplicaStatus, ok bool, err error) {
	return jr.r.awaitVerifiedLink(ctx, jr.call, serverID, rs)
}

// awaitVerifiedLink is jobRun.awaitVerifiedLink reading the replica's status
// through call.
func (r *Runner) awaitVerifiedLink(ctx context.Context, call agentCall, serverID int64, rs *proto.ReplicaStatus) (last *proto.ReplicaStatus, ok bool, err error) {
	// The deadline is on the runner's clock; the pause between two
	// polls is pollEvery (at most a second).
	deadline := r.now().Add(r.verifyIOWait)
	every := min(r.pollEvery, time.Second)
	for {
		switch {
		case verifiedLink(rs):
			return rs, true, nil
		case rs != nil && rs.IORunning == "Yes" && rs.LastIOErrno == 0, ioRefused(rs):
			return rs, false, nil
		case !r.now().Before(deadline):
			return rs, false, nil
		}
		pause := time.NewTimer(every)
		select {
		case <-ctx.Done():
			pause.Stop()
			return rs, false, ctx.Err()
		case <-pause.C:
		}
		var st proto.MySQLStatus
		if err := call(ctx, serverID, "mysql.status", nil, &st); err != nil {
			return rs, false, err
		}
		rs = st.Replica
	}
}

// retryableIOErrnos are receiver errors MySQL keeps retrying (the agent's
// list in repoint.go): the master not reachable yet, the connection lost,
// a login refused.
var retryableIOErrnos = map[int]bool{1045: true, 2003: true, 2005: true, 2013: true}

// ioRefused reports whether rs shows a receiver error MySQL does not
// retry, such as 2026 (the master's certificate refused): waiting does
// not help (fix round 1).
func ioRefused(rs *proto.ReplicaStatus) bool {
	return rs != nil && rs.LastIOErrno != 0 && !retryableIOErrnos[rs.LastIOErrno]
}

// unverifiedText says why awaitVerifiedLink's last status is not a
// verified link.
func unverifiedText(server string, rs *proto.ReplicaStatus) string {
	switch {
	case rs == nil:
		return "status replika tidak terbaca"
	case rs.IORunning == "Yes" && rs.LastIOErrno == 0:
		return "thread IO tersambung, tetapi agent tidak melaporkan SOURCE_SSL_VERIFY_SERVER_CERT=1 (agent versi lama?)"
	case rs.LastIOErrno != 0:
		// The receiver's error is the agent's (MySQL's) words (spec 5.6).
		return fmt.Sprintf("thread IO %s, error %d: %s", agentPart(rs.IORunning, 32), rs.LastIOErrno,
			AgentQuoteN(server, rs.LastIOError, maxLogLine))
	default:
		return "thread IO " + agentPart(rs.IORunning, 32)
	}
}

// certHosts are the names a server's certificate holds: its address and,
// for a master, the address replicas reach it at. Nothing an agent reports
// goes in.
func (r *Runner) certHosts(serverID int64) ([]string, error) {
	srv, err := r.d.Store.GetServer(serverID)
	if err != nil {
		return nil, err
	}
	if srv.Address == "" {
		return nil, errors.New("alamat server belum diketahui")
	}
	hosts := []string{srv.Address}
	topo, err := r.d.Store.GetTopologyByMaster(serverID)
	switch {
	case err == nil:
		if h := topo.SourceHost; h != "" && !slices.ContainsFunc(hosts, func(x string) bool { return strings.EqualFold(x, h) }) {
			hosts = append(hosts, h)
		}
	case !errors.Is(err, store.ErrNotFound):
		return nil, err
	}
	return hosts, nil
}

// certNames are the DNS and IP names of the certificate in certPEM, nil
// when it does not parse.
func certNames(certPEM string) []string {
	block, _ := pem.Decode([]byte(certPEM))
	if block == nil {
		return nil
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil
	}
	out := slices.Clone(cert.DNSNames)
	for _, ip := range cert.IPAddresses {
		out = append(out, ip.String())
	}
	return out
}

// CertNamesHost reports whether host (a name or IP) is one of names, a
// MySQL certificate's names: IPs compare as addresses, names without case.
func CertNamesHost(names []string, host string) bool {
	ip := net.ParseIP(host)
	return slices.ContainsFunc(names, func(n string) bool {
		if nip := net.ParseIP(n); ip != nil || nip != nil {
			return ip != nil && nip != nil && ip.Equal(nip)
		}
		return strings.EqualFold(n, host)
	})
}

// checkMasterCertHost refuses a replica job on a master whose certificate
// (known names) does not hold the address replicas reach it at: the copy
// and replication verify that name and would fail mid-job (I8).
func (jr *jobRun) checkMasterCertHost(sourceHost string) error {
	rec, err := jr.r.d.Store.GetServerTLS(jr.master())
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if rec.Hosts == nil || CertNamesHost(rec.Hosts, sourceHost) {
		return nil
	}
	return stepError(fmt.Sprintf("Alamat master berubah ke %s, tetapi sertifikat MySQL master hanya memuat %s; "+
		"klik Pasang sertifikat MySQL di halaman server master, lalu Ulangi.", sourceHost, strings.Join(rec.Hosts, ", ")))
}

// masterHasCert reports whether the master has a certificate from the
// panel (server_tls): replicas then verify it.
func (r *Runner) masterHasCert(masterID int64) (bool, error) {
	_, err := r.d.Store.GetServerTLS(masterID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// trustCA stores the panel's MySQL CA on serverID (mysql.tlsTrust, which
// may run any number of times) and returns the file's path there, for
// SSLCA.
func (jr *jobRun) trustCA(ctx context.Context, serverID int64) (string, error) {
	if jr.r.d.MySQLCA == nil {
		return "", errors.New("penerbit sertifikat MySQL panel tidak tersedia")
	}
	var res proto.TLSTrustResult
	if err := jr.tlsCall(ctx, serverID, "mysql.tlsTrust", proto.TLSTrustParams{CAPEM: string(jr.r.d.MySQLCA.CAPEM())}, &res); err != nil {
		return "", err
	}
	if res.CAPath == "" {
		return "", errors.New("agent tidak menyebut letak berkas CA MySQL")
	}
	return res.CAPath, nil
}

// verifySnapshot makes p, a copy from the master to the job's target,
// verify the master's certificate.
func (jr *jobRun) verifySnapshot(ctx context.Context, p *proto.SnapshotParams) error {
	path, err := jr.trustCA(ctx, jr.target())
	if err != nil {
		return err
	}
	p.SSL, p.SSLCA, p.VerifyIdentity = true, path, true
	return nil
}

// refuseQuarantinedTLS refuses running a mysql_tls job again on a server
// that is quarantined now (P15).
func (r *Runner) refuseQuarantinedTLS(j store.Job) error {
	if j.Kind != KindMySQLTLS {
		return nil
	}
	srv, err := r.d.Store.GetServer(j.ServerID)
	if err != nil {
		return err
	}
	if r.quarantinedForTLS(srv) {
		return errMySQLTLSQuarantined
	}
	return nil
}

// quarantinedForTLS reports whether srv's agent is quarantined for the
// certificate jobs: a quarantined old master, or one left by a failed
// rebuild (AwaitingRebuild, G-5). A store error counts as quarantined:
// no certificate job is started on a guess.
func (r *Runner) quarantinedForTLS(srv store.Server) bool {
	awaiting, err := AwaitingRebuild(r.d.Store, srv)
	if err != nil {
		r.log.Warn("old master check for a certificate job", "server_id", srv.ID, "err", err)
		return true
	}
	return awaiting
}
