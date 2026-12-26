package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Health is what the Runner needs of the panel's Monitor.
type Health interface {
	// CheckNow asks the agent for a fresh report (rate limited). Gate never
	// calls it: the gate judges the reports the panel already holds.
	CheckNow(ctx context.Context, serverID int64) error
	// View is the server's last report as the Monitor holds it, with its
	// clock (monitor.ClockSkew), performance_schema and backup state that
	// Gate reads; false when the Monitor knows nothing of the server.
	View(serverID int64) (monitor.View, bool)
}

// Candidate is one replica on the consideration screen (spec 5.2).
type Candidate struct {
	ServerID int64
	Name     string
	Status   string // the Monitor's status code
	LagSec   *int64
	// GapToMaster: transactions of LastMasterGTID the replica neither
	// executed nor received (0 when the master's set is unknown);
	// GapToLastReport the same against the master's last health report.
	GapToMaster     int
	GapToLastReport int
	// ApplyBacklog: received but not executed yet (applied before the
	// promotion opens writes).
	ApplyBacklog int
	// Partial: the replica follows only some databases; MissingDatabases
	// are the master's databases it does not have.
	Partial          bool
	MissingDatabases []string
	Fresh            bool          // its last report is recent enough to judge it
	ReportAgo        time.Duration // age of its last report; 0 when none
	Eligible         bool
	Reason           string // why it cannot be chosen, in Indonesian; "" when Eligible
	// ContinueReason is Reason without the two rules "Teruskan promote"
	// passes ("ditahan atau berhenti" and "memuat transaksi di luar
	// master"); "" when only those two (or nothing) refuse the candidate.
	ContinueReason string
	// LinkErrno: the master refuses the replica's account (1045, or 1130:
	// no account for its address), so it receives nothing: a planned
	// promote refuses it (Reason is P568), an emergency one warns. 0
	// otherwise, also when any other rule refuses the candidate.
	LinkErrno int
	// LinkRepair: "Perbaiki sambungan replikasi" is offered for that
	// replica, so the refusal may name it.
	LinkRepair  bool
	MostCurrent bool // holds every transaction any other eligible replica holds
	// Branched: the replicas are branched (PromoteView.Branched) and this
	// one holds transactions no other eligible replica covers; choosing
	// one of them needs PromoteParams.AcceptBranched.
	Branched bool
	// How the panel knows the replica is read-only (spec 5.7, R-198): from
	// a live read (one mysql.status, PromoteView) or a live report.
	// Writable: read now, or reported live, with super_read_only off; it
	// may already be a master the panel does not know about (T24).
	// WritableSilent: not readable now and its last report says writable
	// (T24b). Unread: not readable now; its last report says read-only,
	// or it has none (T24c on a planned promote, T24d on an emergency).
	Writable       bool
	WritableSilent bool
	Unread         bool
	// WritableReadOnlyOffOnly: Writable, read read_only OFF with
	// super_read_only ON (P97, P96 word it).
	WritableReadOnlyOffOnly bool
	// ProbeOK is whether the master answered the replica's probe of its
	// pinned source (mysql.probeSource); nil when not asked (agent
	// offline) or when the probe itself failed (ProbeErr).
	ProbeOK  *bool
	ProbeErr string
	// Held: its live report carries HeldSince (the agent holds its
	// replication after a promote that did not finish); HeldSince is that
	// time.
	Held      bool
	HeldSince time.Time
	// OwnCount: transactions it holds that the master lacks (in an
	// emergency the master's own uuid is not counted); 0 when unknown.
	OwnCount int
	// OwnUnknown: an emergency view could not count them (no server uuid
	// of the master known, or no set of the master): OwnCount is then 0
	// without meaning it, the rule "Mempunyai transaksi di luar master"
	// cannot refuse, and the screen says so (P333) instead of refusing.
	OwnUnknown bool
	// Others: the names of the other registered replicas that keep a held
	// server from being promoted (otherRegisteredReplicas).
	Others []string
}

// PromoteView is the consideration screen's data for promoting a replica
// of a master.
type PromoteView struct {
	// Mode is proto.PromotePlanned when the master's agent is online and
	// its MySQL answers, proto.PromoteEmergency otherwise.
	Mode string
	// MasterRefused: the master's agent did not log in to its MySQL
	// (monitor.StatusRefused), so whether the master is up is not known.
	// Mode is then planned, and a promotion is refused (ErrMasterRefused).
	MasterRefused bool
	Master        store.Server
	LastReportAt  *time.Time // the master's last health report
	// LastReportArrivedAt: when the panel received that report, by its
	// own clock (LastReportAt is that less the age the agent states); nil
	// when none arrived since the panel started.
	LastReportArrivedAt *time.Time
	// LastMasterGTID is the master's gtid_executed: from its binary logs
	// when its agent answered mysql.binlogTail (exact), else from its last
	// report ("" when none).
	LastMasterGTID string
	BinlogTail     *proto.BinlogTailResult
	Candidates     []Candidate
	// Branched: no eligible replica holds every transaction the others
	// hold; a promotion is refused (spec 5.3).
	Branched   bool
	WritePause string // what the promotion means for writes, in Indonesian
	// PendingOldMaster is the name of the topology's old master while its
	// quarantine has not ended (pendingOldMaster); "" when there is none.
	PendingOldMaster string
	// Unread are the names of the Unread candidates, in row order (T24d).
	Unread []string
	// Outside are the names of registered servers outside every topology
	// whose live report says pin master and writable and whose executed
	// GTID set holds transactions of this topology's master; an emergency
	// view only (WB-3, N4).
	Outside []string
	// Former is the detached candidate the latest settled promote was sent
	// to, when it reported a hold, a promote record or a quarantine pin.
	Former *FormerCandidate
}

// FormerCandidate is a detached candidate that may hold writes of its own.
type FormerCandidate struct {
	Name, JobID, Text string
	// Refusal, when set, refuses a new promote whatever is ticked: its
	// status answers writable now.
	Refusal string
	// NeedsAck: its status does not prove it holds nothing of its own; a new
	// promote needs PromoteParams.AcceptBranched.
	NeedsAck                 bool
	Ack, AckLabel, BothLabel string

	serverID int64
	// elsewhere: the panel records it as another topology's master.
	elsewhere bool
}

// Reasons a replica cannot be chosen.
const (
	reasonAgentOffline  = "Agent offline"
	reasonAgentOutdated = "Agent perlu dimutakhirkan"
	// reasonQuarantined (T24): a quarantined old master with a replica row
	// (its rebuild runs, waits or failed); only its rebuild's settle makes
	// it a replica (spec 5.1).
	reasonQuarantined = "Master lama yang dikarantina"
	// reasonStartLock: a start lock left by an earlier quarantine is still
	// in place on the candidate; promoting it would leave a master that
	// turns read-only on at its next start.
	// reasonStartLock: the agent releases a replica's start lock once it
	// proves read_only and super_read_only PERSISTed ON
	// (readOnlyProvedNow): from performance_schema.persisted_variables, or
	// its own PERSIST in this agent run (FR-7).
	reasonStartLock = "Kunci start dari karantina lama masih terpasang di server ini; agent-nya belum bisa melepasnya. " +
		"Agent melepasnya sendiri dalam semenit setelah performance_schema menunjukkan read_only dan super_read_only " +
		"tersimpan ON (SET PERSIST); bila performance_schema dimatikan di server ini, nyalakan lalu restart MySQL-nya, " +
		"atau pilih kandidat lain"
)

const (
	viewCheckTimeout = 10 * time.Second
	probeTimeout     = 15 * time.Second
	binlogTailTime   = 30 * time.Second
)

// PromoteView gathers the consideration data of masterServerID's
// topology: it asks the Monitor for fresh reports of the master and every
// replica, each live replica to probe its pinned source, and the master's
// agent (when online) for its binary log's GTID set; the mode follows the
// master's status.
func (r *Runner) PromoteView(ctx context.Context, masterServerID int64) (PromoteView, error) {
	master, err := r.d.Store.GetServer(masterServerID)
	if err != nil {
		return PromoteView{}, err
	}
	topo, err := r.d.Store.GetTopologyByMaster(masterServerID)
	if errors.Is(err, store.ErrNotFound) {
		return PromoteView{}, errors.New("server ini bukan master")
	}
	if err != nil {
		return PromoteView{}, err
	}
	reps, srvs, oldMasters, err := r.promoteReplicas(topo.ID)
	if err != nil {
		return PromoteView{}, err
	}
	v := PromoteView{Master: master}
	if old, ok, err := r.pendingOldMaster(topo); err != nil {
		return PromoteView{}, err
	} else if ok {
		v.PendingOldMaster = old.Name
	}

	// Fresh reports first (the Monitor's rate limit applies).
	if r.d.Health != nil {
		var wg sync.WaitGroup
		for _, id := range append([]int64{masterServerID}, replicaIDs(reps)...) {
			if !r.d.Hub.IsOnline(id) {
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				cctx, cancel := context.WithTimeout(ctx, viewCheckTimeout)
				defer cancel()
				if err := r.d.Health.CheckNow(cctx, id); err != nil {
					r.log.Debug("check now for promote", "server_id", id, "err", logErr(err))
				}
			}()
		}
		wg.Wait()
	}

	mv, _ := r.view(masterServerID)
	masterOnline := r.d.Hub.IsOnline(masterServerID)
	v.Mode, v.MasterRefused = promoteMode(mv, masterOnline), masterRefused(mv, masterOnline)
	if v.Mode == proto.PromoteEmergency {
		if v.Outside, err = r.outsideMasters(r.topologyMasterUUIDs(masterServerID)...); err != nil {
			return PromoteView{}, err
		}
	}
	if !mv.ReceivedAt.IsZero() {
		t := mv.ReceivedAt
		v.LastReportAt = &t
	}
	if !mv.ArrivedAt.IsZero() {
		t := mv.ArrivedAt
		v.LastReportArrivedAt = &t
	}
	reportGTID := ""
	if mv.Snap != nil {
		reportGTID = mv.Snap.GTIDExecuted
	}
	// The master's uuid for errantCount (N11): the one the Monitor kept,
	// else its last report's. The replicas' retrieved sets (the outside
	// check's fallback) are not used here: a uuid skipped wrongly would
	// hide a replica's own writes.
	masterUUID := keptServerUUID(mv)
	v.LastMasterGTID = reportGTID
	if masterOnline {
		cctx, cancel := context.WithTimeout(ctx, binlogTailTime)
		var bt proto.BinlogTailResult
		err := r.d.Hub.Call(cctx, masterServerID, "mysql.binlogTail", nil, &bt)
		cancel()
		if err == nil {
			v.BinlogTail = &bt
			if bt.GTIDExecuted != "" {
				v.LastMasterGTID = bt.GTIDExecuted
			}
		} else {
			r.log.Debug("binlog tail for promote", "server_id", masterServerID, "err", logErr(err))
		}
	}
	if v.Former, err = r.formerCandidate(topo); err != nil {
		return PromoteView{}, err
	}
	if v.Former != nil {
		if !v.Former.elsewhere {
			r.readFormer(ctx, v.Former, v.LastMasterGTID)
		}
		if v.Former.Refusal != "" && v.Mode == proto.PromotePlanned {
			v.Former.Refusal += " " + fmt.Sprintf(textFormerWritablePlanned, r.nameOf(masterServerID), v.Former.Name)
		}
	}
	var masterDBs []string
	if inv, err := r.d.Store.GetInventory(masterServerID); err == nil {
		for _, d := range inv.Databases {
			masterDBs = append(masterDBs, d.Name)
		}
	}
	fresh := r.freshBound()

	// The probes of the live replicas, in parallel.
	type probe struct {
		ok  *bool
		err string
	}
	probes := make([]probe, len(reps))
	var wg sync.WaitGroup
	// The live reads of the replicas (R-198), alongside the probes.
	reads := r.readReplicas(ctx, &wg, reps, v.Mode)
	for i, rep := range reps {
		if !r.d.Hub.IsOnline(rep.ServerID) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, probeTimeout)
			defer cancel()
			var res proto.ProbeSourceResult
			if err := r.d.Hub.Call(cctx, rep.ServerID, "mysql.probeSource", nil, &res); err != nil {
				probes[i].err = truncate(r.agentErrText(err), maxLogLine)
				return
			}
			ok := res.Reachable
			probes[i].ok = &ok
		}()
	}
	wg.Wait()

	lastMaster, lastMasterOK := parseGTIDSet(v.LastMasterGTID)
	lastMasterOK = lastMasterOK && v.LastMasterGTID != ""
	report, reportOK := parseGTIDSet(reportGTID)
	reportOK = reportOK && reportGTID != ""
	now := r.now()
	sets := make([]gtidSet, len(reps)) // what each replica will hold once it applied its relay log
	for i, rep := range reps {
		srv := srvs[i]
		c := Candidate{ServerID: rep.ServerID, Name: srv.Name, ProbeOK: probes[i].ok, ProbeErr: probes[i].err}
		rv, ok := r.view(rep.ServerID)
		if ok {
			c.Status, c.LagSec = rv.Status.Code, rv.Status.LagSec
			if !rv.ReceivedAt.IsZero() {
				c.ReportAgo = max(now.Sub(rv.ReceivedAt), 0)
				c.Fresh = c.ReportAgo <= fresh
			}
		}
		var executed, held gtidSet
		setsOK := false
		if rv.Snap != nil && rv.Snap.MySQLOK {
			exec, retr := rv.Snap.GTIDExecuted, ""
			if rv.Snap.Replica != nil {
				retr = rv.Snap.Replica.RetrievedGTID
				if rv.Snap.Replica.ExecutedGTID != "" {
					exec = rv.Snap.Replica.ExecutedGTID
				}
			}
			e, ok1 := parseGTIDSet(exec)
			rs, ok2 := parseGTIDSet(retr)
			if ok1 && ok2 && exec != "" {
				executed, held, setsOK = e, e.union(rs), true
				c.ApplyBacklog = rs.minusCount(e, "")
				if lastMasterOK {
					c.GapToMaster = lastMaster.minusCount(held, "")
				}
				if reportOK {
					c.GapToLastReport = report.minusCount(held, "")
				}
			}
		}
		if !rv.Status.HeldSince.IsZero() {
			c.Held, c.HeldSince = true, rv.Status.HeldSince
			c.Others = otherRegisteredReplicas(reps, srvs, oldMasters, rep.ServerID)
		}
		if setsOK && lastMasterOK {
			c.OwnCount = errantCount(executed, lastMaster, masterUUID, v.Mode)
		}
		c.OwnUnknown = setsOK && v.Mode == proto.PromoteEmergency && (!lastMasterOK || masterUUID == "")
		c.Writable, c.WritableSilent, c.Unread = reads[i].judge(rv)
		c.WritableReadOnlyOffOnly = c.Writable && reads[i].readOnlyOffOnly()
		if c.Unread {
			v.Unread = append(v.Unread, c.Name)
		}
		if len(rep.Databases) > 0 {
			c.Partial = true
			for _, d := range masterDBs {
				if !slices.Contains(rep.Databases, d) {
					c.MissingDatabases = append(c.MissingDatabases, d)
				}
			}
		}
		online := r.d.Hub.IsOnline(rep.ServerID)
		if !online && c.Status == "" {
			c.Status = monitor.StatusAgentOffline
		}
		// reasonOf is the rule that refuses the candidate. With cont (only
		// "Teruskan promote" asks for it, Candidate.ContinueReason) the two
		// rules that action passes are left out: "ditahan atau berhenti"
		// (held, paused, stopped with or outside the panel) and "memuat
		// transaksi di luar master"; every other rule stays as it is.
		reasonOf := func(cont bool) string {
			switch {
			case !online:
				return reasonAgentOffline
			case r.agentOutdated(srv):
				return reasonAgentOutdated
			case rv.Snap != nil && rv.Snap.StartLock != nil && rv.Snap.StartLock.Present:
				return reasonStartLock
			case rep.State != store.ReplicaReady && rep.State != store.ReplicaAttention:
				return "Replika " + replicaStateText(rep.State)
			case !cont && (rep.Paused || c.Status == monitor.StatusPaused) &&
				!(v.Mode == proto.PromoteEmergency && c.Held && len(c.Others) == 0):
				// A held server that is the only replica, in an emergency, is
				// judged by the held rule below, not refused as stopped
				// through the panel: Start replika on it needs the master.
				return "Dihentikan"
			case !cont && c.Status == monitor.StatusHeld && v.Mode == proto.PromotePlanned:
				// P135 names "Start replika": only the exit Start has it as a
				// way out (review M1); another exit is said on the replica's page.
				if hv, err := r.HeldView(rep.ServerID); err == nil && hv.Held && hv.Exit == HeldExitStart {
					return reasonHeldPlanned
				}
				return reasonHeldOther
			case !cont && c.Held && v.Mode == proto.PromoteEmergency && len(c.Others) > 0:
				// A held server is promoted in an emergency only when no other
				// replica is registered (D6); the rules that follow stay.
				return heldOthersReason(c.Others)
			case !cont && c.Status == monitor.StatusHeld:
				// Held, no other replica registered, and the report reads held
				// (stopped): in an emergency the rules "stopped" and "holds
				// transactions the master lacks" do not apply, the rest do.
				if !ok || rv.ReceivedAt.IsZero() {
					return "Belum ada laporan kesehatan"
				} else if !c.Fresh {
					return fmt.Sprintf("Data tidak segar (laporan terakhir %s lalu)", c.ReportAgo.Round(time.Second))
				} else if !setsOK {
					return "MySQL replika tidak menjawab"
				}
				return ""
			case !cont && c.Status == monitor.StatusStopped:
				return "Berhenti dengan error"
			case !cont && (c.Status == monitor.StatusStoppedOutside || receiverStopped(rv)):
				return "Dihentikan di luar panel"
			case !ok || rv.ReceivedAt.IsZero():
				return "Belum ada laporan kesehatan"
			case !c.Fresh:
				return fmt.Sprintf("Data tidak segar (laporan terakhir %s lalu)", c.ReportAgo.Round(time.Second))
			case !setsOK:
				return "MySQL replika tidak menjawab"
			case !cont && lastMasterOK && c.OwnCount > 0 && !(c.Held && v.Mode == proto.PromoteEmergency):
				return "Mempunyai transaksi di luar master"
			}
			return ""
		}
		c.Reason = reasonOf(false)
		c.ContinueReason = reasonOf(true)
		if c.Reason == "" {
			if c.LinkErrno, c.LinkRepair, err = r.refusedAccountErrno(topo, rep, c.Held); err != nil {
				return PromoteView{}, err
			}
			// "Teruskan promote" (ContinueReason) is never held back by it:
			// its lock is taken already.
			if c.LinkErrno != 0 && v.Mode == proto.PromotePlanned {
				c.Reason = c.LinkRefusal()
			}
		}
		c.Eligible = c.Reason == ""
		if c.Eligible {
			sets[i] = held
		}
		v.Candidates = append(v.Candidates, c)
	}

	// Most current: eligible replicas holding everything the other
	// eligible ones hold; none while two or more are eligible = branched.
	var eligible []int
	for i := range v.Candidates {
		if v.Candidates[i].Eligible {
			eligible = append(eligible, i)
		}
	}
	found := false
	for _, i := range eligible {
		superset := true
		for _, j := range eligible {
			if i != j && sets[j].minusCount(sets[i], "") > 0 {
				superset = false
				break
			}
		}
		v.Candidates[i].MostCurrent = superset
		found = found || superset
	}
	v.Branched = !found && len(eligible) > 1
	if v.Branched {
		// The maximal ones: no other eligible replica holds all of theirs.
		for _, i := range eligible {
			maximal := true
			for _, j := range eligible {
				if i != j && sets[i].minusCount(sets[j], "") == 0 && sets[j].minusCount(sets[i], "") > 0 {
					maximal = false
					break
				}
			}
			v.Candidates[i].Branched = maximal
		}
	}

	// The quarantined old masters are listed, not judged (T24).
	for _, srv := range oldMasters {
		c := Candidate{ServerID: srv.ID, Name: srv.Name, Reason: reasonQuarantined}
		if rv, ok := r.view(srv.ID); ok {
			c.Status = rv.Status.Code
			if !rv.ReceivedAt.IsZero() {
				c.ReportAgo = max(now.Sub(rv.ReceivedAt), 0)
				c.Fresh = c.ReportAgo <= fresh
			}
		}
		v.Candidates = append(v.Candidates, c)
	}

	v.WritePause = r.writePause(v)
	return v, nil
}

// LinkRefusal is P568 for c, or P682 while the repair is not offered; ""
// when its account is not refused.
func (c Candidate) LinkRefusal() string {
	switch {
	case c.LinkErrno == 0:
		return ""
	case c.LinkRepair:
		return fmt.Sprintf(textAccountRefused, c.LinkErrno)
	}
	return fmt.Sprintf(textAccountRefusedNoButton, c.LinkErrno)
}

// refusedAccountErrno is 1045 or 1130 when rep's live report shows its
// master refusing its account: the receiver not connected with that error,
// the replica ready or attention, not held, following topo's source, with no
// unfinished job. 0 otherwise. repair: "Perbaiki sambungan replikasi" is
// offered too (RepairOffer), which decides the words only, never the refusal.
func (r *Runner) refusedAccountErrno(topo store.Topology, rep store.Replica, held bool) (errno int, repair bool, err error) {
	if held || !canChangeState(rep.State) {
		return 0, false, nil
	}
	v, live := r.liveView(rep.ServerID)
	if !live || v.Snap == nil || !v.Snap.MySQLOK || v.Snap.Replica == nil {
		return 0, false, nil
	}
	rs := v.Snap.Replica
	if (rs.LastIOErrno != 1045 && rs.LastIOErrno != 1130) || rs.IORunning == "Yes" ||
		!strings.EqualFold(rs.SourceHost, topo.SourceHost) || rs.SourcePort != topo.SourcePort {
		return 0, false, nil
	}
	if _, busy, err := r.d.Store.ActiveJobForServer(rep.ServerID); err != nil || busy {
		return 0, false, err
	}
	offer, err := r.RepairOffer(rep)
	if err != nil {
		return 0, false, err
	}
	return rs.LastIOErrno, offer.State == RepairOffered, nil
}

func canChangeState(state string) bool {
	return state == store.ReplicaReady || state == store.ReplicaAttention
}

// promoteReplicas is the one decision of which replica rows of topology
// topoID take part in a promotion: reps, each with its server in srvs, are
// the replicas; oldMasters are the quarantined servers with a row (an old
// master whose rebuild runs, waits or failed before its settle), which are
// no replica for a promotion (spec 5.1). The consideration screen lists
// them with T24; nothing judges them (writable, branched, unreachable,
// gaps, most current), no report or probe is asked of them, and the
// promotion's steps send them nothing and leave their rows as they are.
func (r *Runner) promoteReplicas(topoID int64) (reps []store.Replica, srvs, oldMasters []store.Server, err error) {
	rows, err := r.d.Store.ListReplicas(topoID)
	if err != nil {
		return nil, nil, nil, err
	}
	for _, rep := range rows {
		srv, err := r.d.Store.GetServer(rep.ServerID)
		if err != nil {
			return nil, nil, nil, err
		}
		if srv.Role == store.RoleQuarantined {
			oldMasters = append(oldMasters, srv)
			continue
		}
		reps, srvs = append(reps, rep), append(srvs, srv)
	}
	return reps, srvs, oldMasters, nil
}

// pendingOldMaster is the server topo's old-master marker names while its
// quarantine has not ended: it still exists and its role is quarantined,
// with no replica row, with the row of a rebuild that runs or waits, or
// with a failed one (spec 5.1). ok is false otherwise.
func (r *Runner) pendingOldMaster(topo store.Topology) (srv store.Server, ok bool, err error) {
	if topo.OldMasterServerID == 0 {
		return store.Server{}, false, nil
	}
	srv, err = r.d.Store.GetServer(topo.OldMasterServerID)
	if errors.Is(err, store.ErrNotFound) {
		return store.Server{}, false, nil
	}
	if err != nil {
		return store.Server{}, false, err
	}
	return srv, srv.Role == store.RoleQuarantined, nil
}

// OldMasterRefusal is the refusal (T4) a planned promotion of this view
// meets while PendingOldMaster is set; "" otherwise. The consideration
// screen shows it in place of the choice.
func (v PromoteView) OldMasterRefusal() string {
	if v.Mode != proto.PromotePlanned || v.PendingOldMaster == "" {
		return ""
	}
	return oldMasterPendingError{v.PendingOldMaster}.Error()
}

// errantCount counts the replica's executed transactions the master
// lacks. In an emergency the master's set is from its last report, older
// than what the replica may have received from it since: the master's own
// transactions are left out then.
func errantCount(executed, master gtidSet, masterUUID, mode string) int {
	skip := ""
	if mode == proto.PromoteEmergency {
		if masterUUID == "" {
			return 0
		}
		skip = masterUUID
	}
	return executed.minusCount(master, skip)
}

// otherRegisteredReplicas names every replica row of the topology but self,
// whatever its agent, report or replication state, except rows in state
// "Perlu dibangun ulang" (its data is no better than a rebuild's) and an old
// master still quarantined. srvs[i] is the server of reps[i]. A held server
// is promoted only when this is empty (design D6): a replica the panel still
// registers may hold data the held server does not.
func otherRegisteredReplicas(reps []store.Replica, srvs []store.Server, oldMasters []store.Server, self int64) []string {
	var names []string
	for i, rep := range reps {
		if rep.ServerID == self || rep.State == store.ReplicaNeedsRebuild ||
			slices.ContainsFunc(oldMasters, func(o store.Server) bool { return o.ID == rep.ServerID }) {
			continue
		}
		names = append(names, srvs[i].Name)
	}
	return names
}

func replicaIDs(reps []store.Replica) []int64 {
	out := make([]int64, len(reps))
	for i, rep := range reps {
		out[i] = rep.ServerID
	}
	return out
}

// view is the Monitor's view of id; the zero View when unknown.
func (r *Runner) view(id int64) (monitor.View, bool) {
	if r.d.Health == nil {
		return monitor.View{}, false
	}
	return r.d.Health.View(id)
}

// liveView is the Monitor's view of serverID, and whether its report is
// live (monitor.Live: the agent online, the report neither from its
// backlog nor restored at startup, and no older than the Monitor's
// StaleAfter). Settings that cannot be read make no report live.
func (r *Runner) liveView(serverID int64) (monitor.View, bool) {
	v, ok := r.view(serverID)
	if !ok {
		return v, false
	}
	set, err := monitor.LoadSettings(r.d.Store)
	if err != nil {
		r.log.Warn("monitor settings", "err", err)
		return v, false
	}
	return v, monitor.Live(v, r.d.Hub.IsOnline(serverID), r.now(), set.StaleAfter)
}

// freshBound is how old a report may be to judge a replica: twice the
// check interval (spec 5.2).
func (r *Runner) freshBound() time.Duration {
	set, err := monitor.LoadSettings(r.d.Store)
	if err != nil {
		set = monitor.DefaultSettings()
	}
	return 2 * set.CheckEvery
}

// writePause says what the promotion means for the applications' writes.
func (r *Runner) writePause(v PromoteView) string {
	if v.Mode == proto.PromoteEmergency {
		return "Aplikasi sudah tidak bisa menulis sejak master hilang; penulisan berjalan lagi setelah alamat di tiap aplikasi " +
			"diganti ke master baru."
	}
	s := "Aplikasi tidak bisa menulis sejak langkah \"Kunci master\"; master baru menerima tulisan setelah langkah " +
		"\"Jadikan master baru\", dan aplikasi menulis lagi setelah alamat di tiap aplikasi diganti ke master baru."
	for _, c := range v.Candidates {
		if c.MostCurrent && c.LagSec != nil {
			s += fmt.Sprintf(" Kandidat paling mutakhir tertinggal sekitar %d detik.", *c.LagSec)
			break
		}
	}
	return s
}

// PromoteMode is the mode a promotion of master masterServerID has now,
// from the panel's last report of it and its agent's connection (no agent
// call): planned while its agent is connected and its MySQL answers,
// emergency otherwise; a master whose agent does not log in to its MySQL is
// never an emergency (masterRefused). PromoteView answers the same after asking for
// fresh reports.
func (r *Runner) PromoteMode(masterServerID int64) string {
	mv, _ := r.view(masterServerID)
	return promoteMode(mv, r.d.Hub.IsOnline(masterServerID))
}

// masterRefused reports whether the master's connected agent does not log in
// to the program on MySQL's port: MySQL may be alive.
func masterRefused(mv monitor.View, online bool) bool {
	return online && mv.Status.Code == monitor.StatusRefused
}

func promoteMode(mv monitor.View, online bool) string {
	if masterRefused(mv, online) {
		return proto.PromotePlanned
	}
	if online && mv.Snap != nil && mv.Snap.MySQLOK {
		switch mv.Status.Code {
		// Menunggu laporan pertama: the last report predates a reconnect.
		case monitor.StatusDown, monitor.StatusUnreachable, monitor.StatusAgentOffline, monitor.StatusAwaitingReport:
		default:
			return proto.PromotePlanned
		}
	}
	return proto.PromoteEmergency
}

// reasonHeldPlanned is P135 (design D6): the reason a held replica is not a
// candidate of a planned promote.
const reasonHeldPlanned = "Ditahan sesudah promote batal: tekan \"Start replika\" di halaman replikanya dulu"

// reasonHeldOthers is P168 (design D47): the reason a held server is not a
// candidate of an emergency promote while other replicas are registered; the
// %s is their names, in row order.
const reasonHeldOthers = "Ditahan sesudah promote batal, dan replika %s masih terdaftar di panel dan bisa memuat data yang lebih baru. " +
	"Promosikan replika itu; bila belum bisa, alasannya ada di barisnya. Bila server itu sudah tidak ada atau tidak bisa " +
	"diperbaiki, lepaskan dulu dari panel dengan \"Lepas replika\" di halamannya, lalu buka halaman ini lagi."

func heldOthersReason(names []string) string {
	return fmt.Sprintf(reasonHeldOthers, strings.Join(names, ", "))
}

// receiverStopped reports whether the replica's own report reads its
// receiver (IO thread) as No while the monitor's status is still Terputus:
// the monitor holds that reading as a transient for its first minute (and
// again after a panel restart, when it has no earlier report). A promote
// takes no candidate on that status: the raw reading decides, not the
// window. Held and paused replicas never read Terputus, and Connecting (a
// real disconnect) is not No.
func receiverStopped(rv monitor.View) bool {
	return rv.Status.Code == monitor.StatusDisconnected && rv.Snap != nil && rv.Snap.MySQLOK &&
		rv.Snap.Replica != nil && rv.Snap.Replica.IORunning == "No"
}
