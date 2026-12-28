package orchestrator

// The link of an existing replica to its topology's current master: its
// address as that master sees it, its account there, and what follows when
// the address changed (the server's address in the panel and the replica's
// own certificate). Used by promote's repoint, "Arahkan sekarang" and the
// repoint on reconnect.

import (
	"context"
	"errors"
	"fmt"

	"github.com/husmin-fajrin/db-panel/internal/panel/hub"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// auditAddressChange is the audit action of an address the panel followed
// (label in web/handlers_audit.go).
const auditAddressChange = "server_address_change"

// linkLogf is where the lines of by's work on serverID go: the job log, or,
// without a job, the next page of the server (warnings and errors) and the
// panel's log (the rest).
func (r *Runner) linkLogf(by actor, serverID int64) func(level, format string, args ...any) {
	if by.logf != nil {
		return by.logf
	}
	return func(level, format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		if level == "info" {
			r.log.Info("replica link", "server_id", serverID, "line", msg)
			return
		}
		r.notePanelControlWarning(serverID, msg)
	}
}

// prepareReplicaLink makes rep ready to be pointed at topo's current
// master: it finds the address that master sees rep from, ensures rep's
// account there and proves the login. When the address differs from the
// recorded account's, or none is recorded, a new account is made, proven and
// made "aktif" before it returns, so that nothing may drop it once a command
// hands it to the replica. An address change is followed first: a failed
// certificate then leaves the old account, and the next attempt sees the
// change again.
func (r *Runner) prepareReplicaLink(ctx context.Context, call agentCall, topo store.Topology, rep store.Replica,
	why accountReason, by actor) (store.ReplicaAccount, error) {
	var none store.ReplicaAccount
	logf := r.linkLogf(by, rep.ServerID)
	v, err := r.findSourceView(ctx, call, topo, rep.ServerID)
	if err != nil {
		return none, err
	}
	acc, err := r.d.Store.ActiveReplicaAccount(rep.ServerID)
	switch {
	case errors.Is(err, store.ErrNotFound) || (err == nil && acc.TopologyID != topo.ID):
	case err != nil:
		return none, r.accountCause(err)
	case acc.Host == v.IP:
		if err := r.ensureReplicaAccount(ctx, call, topo, acc, logf); err != nil {
			return none, err
		}
		return acc, nil
	default:
		if err := r.followReplicaAddress(ctx, rep.ServerID, acc.Host, v.IP, by, logf); err != nil {
			return none, err
		}
	}
	acc, release, err := r.makeReplicaAccount(ctx, call, topo, rep.ServerID, v, why, by, logf)
	if err != nil {
		// The account it was making is marked for dropping: drop it now.
		if ctx.Err() == nil {
			r.payAccountDebts(ctx, topo.ID)
		}
		return none, err
	}
	defer release()
	if err := r.d.Store.ActivateReplicaAccount(acc.ID, r.now()); err != nil {
		r.abandonAccount(acc.ID) // no replica was given it
		return none, r.accountCause(err)
	}
	acc.State = store.AccountActive
	return acc, nil
}

// followReplicaAddress follows the change of serverID's address from oldIP
// to newIP, both as a master saw it. The panel's address is replaced only
// when it is oldIP, and the replica's certificate is then issued again (its
// names come from the address); a failure puts oldIP back. A name, or
// another address, is left as it is (P557). An address that is newIP
// already needs only a certificate that names it.
func (r *Runner) followReplicaAddress(ctx context.Context, serverID int64, oldIP, newIP string, by actor,
	logf func(level, format string, args ...any)) error {
	srv, err := r.d.Store.GetServer(serverID)
	if err != nil {
		return err
	}
	current, _ := proto.UsableAccountIP(srv.Address)
	switch current {
	case newIP:
		rec, err := r.d.Store.GetServerTLS(serverID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err == nil && CertNamesHost(rec.Hosts, newIP) {
			return nil
		}
		return r.installReplicaCert(ctx, serverID)
	case oldIP:
	default:
		logf("warn", textAddressKept, srv.Address, srv.Name)
		return nil
	}
	if err := r.d.Store.SetServerAddress(serverID, newIP); err != nil {
		return err
	}
	if err := r.installReplicaCert(ctx, serverID); err != nil {
		if rerr := r.d.Store.SetServerAddress(serverID, srv.Address); rerr != nil {
			logf("error", textAddressNotRestored, srv.Name, newIP, rerr.Error())
		}
		return err
	}
	r.auditAccount(auditAddressChange, serverID,
		map[string]any{"replica": srv.Name, "old_address": srv.Address, "new_address": newIP}, "ok", by)
	return nil
}

// installReplicaCert gives serverID a new MySQL certificate without a job:
// mysql.tlsRequest, the panel's signature, mysql.tlsInstall, with the checks
// of the job's steps. server_tls records only what the agent saw served.
func (r *Runner) installReplicaCert(ctx context.Context, serverID int64) error {
	if r.d.MySQLCA == nil {
		return errors.New("penerbit sertifikat MySQL panel tidak tersedia")
	}
	answered := false // the last call's failure was answered, or never sent
	call := func(cmd string, params, result any) error {
		err := r.directCallInto(ctx, serverID, cmd, params, result)
		answered = err != nil && (promoteStartRefused(err) || hub.NotSent(err))
		if old := r.oldAccountAgent(serverID, err); old != nil {
			return old
		}
		if err != nil {
			return r.accountCause(err)
		}
		return nil
	}
	var req proto.TLSRequestResult
	if err := call("mysql.tlsRequest", nil, &req); err != nil {
		return err
	}
	hosts, err := r.certHosts(serverID)
	if err != nil {
		return err
	}
	certPEM, _, _, err := r.d.MySQLCA.IssueMySQLCert([]byte(req.CSRPEM), serverID, hosts)
	if err != nil {
		return err
	}
	srv, err := r.d.Store.GetServer(serverID)
	if err != nil {
		return err
	}
	unproven, err := r.beginCertInstall(serverID)
	if err != nil {
		return err
	}
	var res proto.TLSInstallResult
	if err := call("mysql.tlsInstall", proto.TLSInstallParams{CertPEM: string(certPEM),
		CAPEM: string(r.d.MySQLCA.CAPEM()), VerifyHost: srv.Address}, &res); err != nil {
		r.certInstallFailed(serverID, unproven, answered, err)
		return err
	}
	if err := matchIssuedSerial(string(certPEM), res.Serial); err != nil {
		return err
	}
	if err := r.d.Store.SetServerTLS(store.ServerTLS{ServerID: serverID, CertSerial: res.Serial, NotAfter: res.NotAfter,
		InstalledAt: r.now(), Hosts: certNames(string(certPEM))}); err != nil {
		return err
	}
	r.certInstallRecorded(serverID)
	return nil
}
