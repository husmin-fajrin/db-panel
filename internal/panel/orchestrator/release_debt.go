package orchestrator

// Lepas replika of a replica that cannot be reached leaves its MySQL pinned
// replica and configured: a release debt (servers.release_debt, the source it
// follows). It is paid with the commands of an ordinary detach, and only while
// the agent's own report shows the server is still that replica.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const (
	// textDetachAccountKept is P545: the replica's name and the master's.
	textDetachAccountKept = "Replika %s sudah dilepas, tetapi akunnya di master %s belum terhapus. Panel menghapusnya " +
		"sendiri begitu agent master tersambung."
	// textDetachDeadDropped is P547 when the account is gone: the server's name.
	textDetachDeadDropped = "MySQL di server %s tidak terjangkau, jadi pengaturan replikasi di dalamnya belum dihapus. " +
		"Akunnya di master sudah dihapus, sehingga server itu tidak bisa mengikuti master lagi. Panel menyelesaikan " +
		"sisanya begitu server itu tersambung."
	// textDetachDeadKept is P547 when the account is not gone: the server's
	// name and the master's.
	textDetachDeadKept = "MySQL di server %s tidak terjangkau, jadi pengaturan replikasi di dalamnya belum dihapus. " +
		"Akunnya di master %s juga belum terhapus, jadi server itu masih bisa mengikuti master bila keduanya menyala " +
		"lagi. Panel menghapus akun itu begitu agent master tersambung, dan menyelesaikan sisanya begitu server itu " +
		"tersambung."
	// textReleaseDebtUnpaid is P562: the server's name and the cause.
	textReleaseDebtUnpaid = "Server %s belum selesai dilepas dari peran replikanya (%s). Belum ada yang diubah. " +
		"Pastikan agent dan MySQL di server itu menyala, lalu ulangi langkah ini. Bila MySQL lama di server itu sudah " +
		"tidak ada, jalankan di server itu: sudo dbpanel agent set-role unassigned, lalu ulangi."
	// textDetachPromoteOpen is P653 (the replica's name and the master's):
	// P545 while the topology's promote is unfinished.
	textDetachPromoteOpen = "Replika %s sudah dilepas, tetapi akunnya di master %s belum terhapus: promote topologi ini " +
		"belum selesai, jadi tidak ada yang dikirim ke master itu. Panel menghapusnya sendiri sesudah promote itu selesai."
	// textDetachDeadPromoteOpen is P654 (the server's name and the
	// master's): P547 while the topology's promote is unfinished.
	textDetachDeadPromoteOpen = "MySQL di server %s tidak terjangkau, jadi pengaturan replikasi di dalamnya belum " +
		"dihapus. Akunnya di master %s juga belum terhapus karena promote topologi ini belum selesai, jadi server itu " +
		"masih bisa mengikuti master bila keduanya menyala lagi. Panel menghapus akun itu sesudah promote itu selesai, " +
		"dan menyelesaikan sisanya begitu server itu tersambung."
	// textDetachDeadNoAccount is P655 (the server's name and the master's):
	// P547 for a replica the panel holds no account of (made by an older
	// panel, or never connected).
	textDetachDeadNoAccount = "MySQL di server %s tidak terjangkau, jadi pengaturan replikasi di dalamnya belum dihapus. " +
		"Panel tidak punya catatan akun khusus untuk replika ini, jadi tidak ada akun yang dihapus di master %s, dan " +
		"server itu mungkin masih bisa mengikuti master bila keduanya menyala lagi. Panel menyelesaikan sisanya begitu " +
		"server itu tersambung."
)

// The reasons of release_debt_closed, and the causes a failed payment names.
const (
	closedRole       = "peran server sekarang %s"
	closedPin        = "sumber yang dipin sekarang %s"
	closedOtherSrc   = "server mengikuti sumber lain: %s"
	causeOffline     = "agent tidak tersambung"
	causeNoReport    = "laporan dari agent belum diterima"
	causeNoRole      = "agent tidak melaporkan peran server"
	causeMySQLSilent = "MySQL tidak menjawab"
)

// DetachResult is how a detach ended: Notice is P545, P547 or their variants,
// "" when everything finished. Unreachable: nothing was sent to the replica.
type DetachResult struct {
	Notice      string
	Unreachable bool
}

// replicaUnreachable reports whether Lepas replika skips the commands on
// serverID: its agent is away, or its report says MySQL is down and a status
// read confirms it. A MySQL that is up and refuses the login is not
// unreachable: the agent's error refuses the detach.
func (r *Runner) replicaUnreachable(ctx context.Context, serverID int64) (bool, error) {
	if !r.d.Hub.IsOnline(serverID) {
		return true, nil
	}
	v, live := r.liveView(serverID)
	if !live || v.Snap == nil || v.Snap.MySQLOK || v.Snap.MySQLRefused {
		return false, nil
	}
	var st proto.MySQLStatus
	err := r.directCallInto(ctx, serverID, "mysql.status", nil, &st)
	switch {
	case err == nil:
		return false, nil
	case loginRefused(err):
		return false, err
	}
	return true, nil
}

// dropDetached drops, on topo's master, the accounts of the detached server
// and words what is left ("" nothing). Nothing is sent while the topology's
// promote is unfinished; the debt passes pay what stays.
func (r *Runner) dropDetached(ctx context.Context, topo store.Topology, serverID int64, unreachable bool) string {
	name, master := r.nameOf(serverID), r.nameOf(topo.MasterServerID)
	rows, err := r.d.Store.ReplicaAccounts(topo.ID)
	mine, pending, open := 0, 0, false
	if err != nil {
		r.log.Warn("replica accounts not read", "topology_id", topo.ID, "err", err)
		mine, pending = 1, 1
	}
	for _, a := range rows {
		if a.ServerID != serverID {
			continue
		}
		mine++
		if a.State == store.AccountDrop && a.DroppedOn == topo.MasterServerID {
			continue
		}
		if r.promoteUnfinished(topo) {
			open = true
			pending++
			r.scheduleAccountPass(topo.ID, r.now().Add(agentRequestLimit+accountSettleMargin))
			continue
		}
		if paid, _ := r.dropReplicaAccount(ctx, topo, a); !paid {
			pending++
		}
	}
	switch {
	case !unreachable && pending == 0:
		return ""
	case !unreachable && open:
		return fmt.Sprintf(textDetachPromoteOpen, name, master)
	case !unreachable:
		return fmt.Sprintf(textDetachAccountKept, name, master)
	case mine == 0:
		return fmt.Sprintf(textDetachDeadNoAccount, name, master)
	case pending == 0:
		return fmt.Sprintf(textDetachDeadDropped, name)
	case open:
		return fmt.Sprintf(textDetachDeadPromoteOpen, name, master)
	}
	return fmt.Sprintf(textDetachDeadKept, name, master)
}

// PayReleaseDebt pays serverID's release debt in the background: a server with
// an unfinished job is left to that job.
func (r *Runner) PayReleaseDebt(ctx context.Context, serverID int64) error {
	_, err := r.payReleaseDebtIdle(ctx, serverID)
	return err
}

// payReleaseDebtIdle is PayReleaseDebt; skipped: a job of the server is
// unfinished.
func (r *Runner) payReleaseDebtIdle(ctx context.Context, serverID int64) (skipped bool, err error) {
	// Nothing owed: no lock is taken.
	if srv, err := r.d.Store.GetServer(serverID); errors.Is(err, store.ErrNotFound) || err == nil && srv.ReleaseDebt == "" {
		return false, nil
	}
	unlock := r.lockTarget(serverID)
	defer unlock()
	if _, busy, err := r.d.Store.ActiveJobForServer(serverID); err != nil || busy {
		return true, err
	}
	return false, r.releaseDebtLocked(ctx, serverID)
}

// payReleaseDebt pays the debt for a job of the server itself. nil: paid,
// closed or none.
func (r *Runner) payReleaseDebt(ctx context.Context, serverID int64) error {
	unlock := r.lockTarget(serverID)
	defer unlock()
	return r.releaseDebtLocked(ctx, serverID)
}

// releaseDebtLocked is the payment under the server's target lock. Commands
// go only to a server whose live report shows it pinned replica of the
// recorded source and following that source or nobody; any other role or
// source closes the debt unsent, so a debt never touches another role. What
// cannot be read keeps the debt.
func (r *Runner) releaseDebtLocked(ctx context.Context, serverID int64) error {
	srv, err := r.d.Store.GetServer(serverID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	debt := srv.ReleaseDebt
	if debt == "" {
		return nil
	}
	if !r.d.Hub.IsOnline(serverID) {
		return errors.New(causeOffline)
	}
	v, live := r.liveView(serverID)
	if !live || v.Snap == nil {
		return errors.New(causeNoReport)
	}
	s := v.Snap
	switch {
	case s.PinError != "":
		return errors.New(AgentQuoteN(srv.Name, s.PinError, maxLogLine))
	case s.RolePin == "":
		return errors.New(causeNoRole)
	case s.RolePin != store.RoleReplica:
		return r.closeReleaseDebt(srv, debt, fmt.Sprintf(closedRole, shownAddr(s.RolePin)))
	case !strings.EqualFold(s.SourcePin, debt):
		return r.closeReleaseDebt(srv, debt, fmt.Sprintf(closedPin, shownAddr(s.SourcePin)))
	case !s.MySQLOK:
		return errors.New(causeMySQLSilent)
	}
	if rs := s.Replica; rs != nil {
		if at := net.JoinHostPort(rs.SourceHost, strconv.Itoa(rs.SourcePort)); !strings.EqualFold(at, debt) {
			return r.closeReleaseDebt(srv, debt, fmt.Sprintf(closedOtherSrc, shownAddr(at)))
		}
		if err := r.directCall(ctx, serverID, "mysql.stopReplica", nil); err != nil {
			return fmt.Errorf("hentikan replikasi: %w", err)
		}
		if err := r.directCallWarn(ctx, serverID, "mysql.resetReplica", nil, nil); err != nil {
			return fmt.Errorf("hapus pengaturan replikasi: %w", err)
		}
	}
	if err := r.directCallWarn(ctx, serverID, "mysql.releaseRole", nil, nil); err != nil {
		return fmt.Errorf("lepas peran replika: %w", err)
	}
	if err := r.d.Store.SetReleaseDebt(serverID, ""); err != nil {
		return err
	}
	r.auditAccount("release_debt_paid", serverID, map[string]any{"replica": srv.Name, "source": debt}, "ok", actor{})
	return nil
}

func (r *Runner) closeReleaseDebt(srv store.Server, debt, reason string) error {
	if err := r.d.Store.SetReleaseDebt(srv.ID, ""); err != nil {
		return err
	}
	r.log.Warn("release debt closed without sending", "server_id", srv.ID, "reason", reason)
	r.auditAccount("release_debt_closed", srv.ID, map[string]any{"replica": srv.Name, "source": debt, "reason": reason},
		"ok", actor{})
	return nil
}

// releaseDebtStep is the debt's payment as a job's step runs it, before the
// job sends anything else (P562).
func (jr *jobRun) releaseDebtStep(ctx context.Context) error {
	id := jr.job.ServerID
	if err := jr.r.payReleaseDebt(ctx, id); err != nil {
		if ctx.Err() != nil {
			return err
		}
		return stepError(fmt.Sprintf(textReleaseDebtUnpaid, jr.serverName(id), jr.r.causeText(err)))
	}
	return nil
}

// debtsState is which servers the health reports are not to try again.
type debtsState struct {
	debtMu sync.Mutex
	// debtTried: a payment is running, or failed since the agent connected
	// or MySQL came back.
	debtTried map[int64]bool
}

// forgetDebtTry lets the next healthy report try serverID's debt again.
func (r *Runner) forgetDebtTry(serverID int64) {
	r.debtMu.Lock()
	defer r.debtMu.Unlock()
	delete(r.debtTried, serverID)
}

// OnHealth pays serverID's release debt on the first report with MySQL up,
// on a goroutine of its own.
func (r *Runner) OnHealth(serverID int64, h proto.HealthSnapshot) {
	if !h.MySQLOK {
		r.forgetDebtTry(serverID)
		return
	}
	srv, err := r.d.Store.GetServer(serverID)
	if err != nil || srv.ReleaseDebt == "" {
		return
	}
	r.debtMu.Lock()
	defer r.debtMu.Unlock()
	if r.debtTried[serverID] {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	if r.debtTried == nil {
		r.debtTried = map[int64]bool{}
	}
	r.debtTried[serverID] = true
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		skipped, err := r.payReleaseDebtIdle(r.base, serverID)
		if err != nil {
			r.log.Warn("release debt not paid", "server_id", serverID, "err", logErr(err))
		}
		if skipped {
			// Not tried: a later report does, once the job has ended.
			r.forgetDebtTry(serverID)
		}
	}()
}

// payReleaseDebts tries every server's release debt (the daily pass).
func (r *Runner) payReleaseDebts(ctx context.Context) {
	servers, err := r.d.Store.ListServers()
	if err != nil {
		r.log.Warn("release debts not read", "err", err)
		return
	}
	for _, srv := range servers {
		if srv.ReleaseDebt == "" || !r.d.Hub.IsOnline(srv.ID) {
			continue
		}
		if err := r.PayReleaseDebt(ctx, srv.ID); err != nil {
			r.log.Warn("release debt not paid", "server_id", srv.ID, "err", logErr(err))
		}
	}
}
