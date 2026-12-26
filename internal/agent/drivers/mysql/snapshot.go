package mysql

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The snapshot jobs copy the master's data to this server: CLONE (clone.go)
// or mysqldump piped into mysql (dump.go). This file holds what they share.

// sourceHostRe is the master's address as given to CLONE or the MySQL
// clients: an IPv4/IPv6 literal or a host name. It admits no quote,
// backslash, space or comma.
var sourceHostRe = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,255}$`)

// systemDatabases are never dumped, dropped or loaded one by one.
var systemDatabases = map[string]bool{"mysql": true, "sys": true, "information_schema": true, "performance_schema": true}

// errReplicaRunning refuses a snapshot while replication would write to
// the same data.
var errReplicaRunning = errors.New("replikasi masih berjalan; hentikan dulu")

// snapshotFunc runs one snapshot job against h; mark, when not nil, is
// set while its load runs with read-only lifted.
type snapshotFunc func(j *jobs.Job, h Host, p proto.SnapshotParams, mark *loadMark) (proto.SnapshotResult, error)

func (d *Driver) registerSnapshot(reg *commands.Registry) {
	d.registerSnapshotJob(reg, "mysql.cloneFrom", methodClone, func(j *jobs.Job, h Host, p proto.SnapshotParams, mark *loadMark) (proto.SnapshotResult, error) {
		return cloneFrom(j, h, p, mark, d.liftGate())
	})
	d.registerSnapshotJob(reg, "mysql.dumpFrom", methodDump, func(j *jobs.Job, h Host, p proto.SnapshotParams, mark *loadMark) (proto.SnapshotResult, error) {
		return dumpFrom(j, h, d.Creds, p, mark, d.liftGate())
	})
}

// registerSnapshotJob registers cmd: it validates the parameters and starts
// run as a background job, answering with the job id.
func (d *Driver) registerSnapshotJob(reg *commands.Registry, cmd, method string, run snapshotFunc) {
	reg.Register(cmd, func(ctx context.Context, params json.RawMessage) (any, error) {
		var p proto.SnapshotParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &commands.ParamError{Msg: "parameter tidak valid: " + err.Error()}
		}
		if err := validateSnapshot(&p, cmd, method); err != nil {
			return nil, err
		}
		if err := d.allow(cmd, p); err != nil {
			return nil, err
		}
		h, err := d.host()
		if err != nil {
			return nil, err
		}
		if err := d.checkCA(p.SSLCA); err != nil {
			return nil, err
		}
		// A -u marker left over is replaced first, or the copy is refused (P418).
		if err := d.nobodyFirst(ctx, h); err != nil {
			return nil, err
		}
		if d.Jobs == nil {
			return nil, errors.New("agent tidak bisa menjalankan pekerjaan latar")
		}
		// The load rule (load_rule.go): this server is locked read-only
		// here, in the command, so that a refusal answers the panel; the
		// scope of muatBukaMu then passes to the job, which ends it after
		// the source pin is claimed, or when it ends.
		unlock, err := d.lockLoadOpen(ctx)
		if err != nil {
			return nil, err
		}
		started := false
		defer func() {
			if !started {
				unlock()
			}
		}()
		if err := d.allow(cmd, p); err != nil {
			return nil, err
		}
		lr, err := d.lockBeforeLoad(ctx, h, cmd)
		if err != nil {
			return nil, err
		}
		source := net.JoinHostPort(p.Host, strconv.Itoa(p.Port))
		// The approval strict mode let this copy through under: only that
		// one ends with it (M-2).
		approval := d.approvalID()
		id, err := d.Jobs.Start(cmd, func(j *jobs.Job) (any, error) {
			defer unlock()
			// A copy that does not succeed (failed, canceled or panicked)
			// ends root's approval of the rebuild before the job is
			// reported done (R-203), unless root approved another since.
			succeeded := false
			defer func() {
				if !succeeded {
					d.endApprovalAfterFailure(cmd, approval)
				}
			}()
			// A rebuild of a quarantined server from its pinned source
			// marks its load, so the quarantine guard does not lock the
			// server again under it; the mark ends with the job at the
			// latest.
			mark := d.rebuildMark(p.Host, p.Port)
			defer mark.clear()
			// Every load, a rebuild of a quarantined server included, may
			// copy the donor's promote lock marker: the record is written
			// before anything changes and the load is counted, so that a
			// job that dies before its marker step, or root's set-role
			// that ends a quarantine while the copy runs, is repaired by
			// the guard once the copy is over (load_marker.go). Only a step
			// that read the marker after the copy removes the record.
			loadGen := ""
			if d.pins != nil {
				gen, err := d.beginLoad()
				if err != nil {
					return nil, err
				}
				loadGen = gen
				defer d.endLoad()
			}
			res, err := run(j, h, p, mark)
			if d.Logger != nil {
				if err != nil {
					d.Logger.Warn("mysql snapshot failed", "method", method, "job", j.ID(), "source", source, "err", err)
				} else {
					d.Logger.Info("mysql snapshot done", "method", method, "job", j.ID(), "source", source,
						"bytes", res.Bytes, "took_ms", res.TookMs)
				}
			}
			if err != nil {
				return nil, err
			}
			// The load replaced the accounts: the guard's login is refused
			// until it works again, and that is expected.
			if res.AdminReplaced {
				mark.adminReplaced()
			}
			mark.done(method == methodClone, p.Databases)
			// The copy may have brought the donor's lock marker: dbp-nobody
			// or none, through the lift gate, before the job reports
			// success. A login that the copy replaced cannot be used until
			// the reconnect; configureReplication and the guard make the
			// step then, and the record stands until one has.
			if mark == nil && d.pins != nil {
				if res.AdminReplaced {
					j.Logf("warn", "promote lock marker not checked at the end of the load: the stored login is refused; "+
						"configureReplication and the guard check it once the account works again")
				} else if err := d.settleLoadedMarker(j.Context(), loadGen); err != nil {
					return nil, err
				}
			}
			// A copy before any source pin (create_replica copies before
			// it configures replication) pins the master it came from.
			if d.pins != nil {
				if err := d.pins.claimSource(p.Host, p.Port); err != nil {
					return nil, fmt.Errorf("data sudah disalin dari %s, tetapi pin sumber gagal: %w", source, err)
				}
			}
			unlock()
			succeeded = true
			res.Warning = lr.Warning
			return res, nil
		})
		if err != nil {
			return nil, err
		}
		started = true
		if d.Logger != nil {
			d.Logger.Info("mysql snapshot started", "method", method, "job", id, "source", source, "user", p.User,
				"databases", p.Databases)
		}
		return proto.StartedJob{JobID: id}, nil
	})
}

// validateSnapshot checks p for method (clone or dump). Nothing in p
// reaches SQL or a command line without passing here; the password is
// never part of an error.
func validateSnapshot(p *proto.SnapshotParams, cmd, method string) error {
	p.Host, p.User = strings.TrimSpace(p.Host), strings.TrimSpace(p.User)
	bad := func(format string, args ...any) error { return &commands.ParamError{Msg: fmt.Sprintf(format, args...)} }
	switch {
	case !sourceHostRe.MatchString(p.Host):
		return bad("alamat master tidak valid: %q", p.Host)
	case strings.Contains(p.Host, ":") && net.ParseIP(p.Host) == nil:
		return bad("alamat master tidak valid: %q", p.Host)
	case method == methodClone && strings.Contains(p.Host, ":"):
		// clone_valid_donor_list and CLONE INSTANCE take host:port only.
		return bad("CLONE tidak menerima alamat IPv6 (%s); pakai alamat IPv4 atau nama host", p.Host)
	case p.Port < 1 || p.Port > 65535:
		return bad("port master harus antara 1 dan 65535")
	case !userNameRe.MatchString(p.User):
		return bad("nama user master tidak valid: %q", p.User)
	case p.Password == "":
		return bad("password user master wajib diisi")
	case strings.ContainsFunc(p.Password, unicode.IsControl):
		return bad("password user master tidak boleh berisi karakter kontrol")
	case strings.ContainsFunc(p.CheckPassword, unicode.IsControl):
		return bad("password user replikasi tidak boleh berisi karakter kontrol")
	case method == methodClone && len(p.Databases) > 0:
		return bad("CLONE menyalin seluruh server; untuk sebagian database pakai dump")
	case method == methodDump && p.DropExisting:
		// A dump never drops: the panel drops databases with
		// mysql.dropDatabases, after the user approved the list (spec 5.6).
		return bad("drop_existing tidak didukung; panel memakai mysql.dropDatabases")
	}
	if err := refuseUnverified(cmd, p.VerifyIdentity, p.SSLCA); err != nil {
		return err
	}
	if err := validateVerify(p.SSL, &p.SSLCA); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, db := range p.Databases {
		switch {
		case !dbNameRe.MatchString(db):
			return bad("nama database tidak valid: %q", db)
		// Lower-cased: with lower_case_table_names=1, SYS is sys.
		case systemDatabases[strings.ToLower(db)]:
			return bad("database sistem %s tidak bisa disalin sendiri", db)
		case seen[db]:
			return bad("database %s disebut dua kali", db)
		}
		seen[db] = true
	}
	return nil
}

// refuseRunningReplica returns this server's replication state, or
// errReplicaRunning while its IO or SQL thread runs. The state is nil when
// no replication source is configured.
func refuseRunningReplica(ctx context.Context, db *sql.DB) (*proto.ReplicaStatus, error) {
	rs, err := replicaStatus(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("baca status replika: %w", err)
	}
	if rs != nil && (rs.IORunning == "Yes" || rs.IORunning == "Connecting" || rs.SQLRunning == "Yes") {
		return rs, errReplicaRunning
	}
	return rs, nil
}

// refuseOnSource refuses a command that would change or reset this
// server's data or replication while replicas read its binary log: on a
// source (a master) such a command is never part of a dbpanel flow, so it
// can only be a mistake or a compromised panel. The agent checks this
// itself, whatever the panel asked.
func refuseOnSource(ctx context.Context, db *sql.DB) error {
	n, err := binlogDumpThreads(ctx, db)
	if err != nil {
		return err
	}
	if n > 0 {
		return &commands.ParamError{Msg: fmt.Sprintf(
			"%d replika sedang membaca binlog server ini; perintah ini tidak dijalankan di server sumber replikasi", n)}
	}
	return nil
}

// localGTIDExecuted is @@GLOBAL.gtid_executed on one line.
func localGTIDExecuted(ctx context.Context, db *sql.DB) (string, error) {
	var g string
	if err := db.QueryRowContext(ctx, "SELECT @@GLOBAL.gtid_executed").Scan(&g); err != nil {
		return "", fmt.Errorf("baca gtid_executed: %w", err)
	}
	return strings.ReplaceAll(g, "\n", ""), nil
}

// megabytes formats b for progress messages.
func megabytes(b uint64) string { return fmt.Sprintf("%.1f MB", float64(b)/(1<<20)) }

// percentOf is done as a percentage of total, held at 99 until the job ends;
// 0 when total is unknown.
func percentOf(done, total uint64) int {
	if total == 0 {
		return 0
	}
	return int(min(done*100/total, 99))
}

// approvalID names root's rebuild approval on file: its source and when it
// was given (each approval is written anew by "dbpanel agent approve").
// "" when there is none, the pins cannot be read, or the server is not
// quarantined.
func (d *Driver) approvalID() string {
	if d.pins == nil {
		return ""
	}
	if role, err := d.pins.roleErr(); err != nil || role != roleQuarantined {
		return ""
	}
	d.approvalMu.Lock()
	defer d.approvalMu.Unlock()
	a, ok, err := d.pins.ReadRebuildApproval()
	if err != nil || !ok {
		return ""
	}
	return idOfApproval(a)
}

// idOfApproval is the id of approval a: its source and when root gave it,
// in UTC RFC3339Nano. mysql.rebuildApproval answers it, the used mark
// holds it, and a named mysql.endRebuildApproval compares it.
func idOfApproval(a RebuildApproval) string {
	return a.Source + "|" + a.Approved.UTC().Format(time.RFC3339Nano)
}

// endApprovalIfSame ends root's approval and its request on a quarantined
// server, after cmd failed, only while the approval on file is still id (approvalID when the
// attempt began): an approval root gave for a later attempt, after the
// panel ended this one, stays (M-2). No approval when the attempt began
// (id ""), none on file now, a server that is not quarantined, or pins
// that cannot be read change nothing (strict mode then refuses every
// protected command anyway). The error is a failure to remove the files.
// The deferred end of a copy job and a drop that does not succeed use it.
func (d *Driver) endApprovalIfSame(cmd, id string) error {
	if d.pins == nil || id == "" {
		return nil
	}
	if role, err := d.pins.roleErr(); err != nil || role != roleQuarantined {
		return nil
	}
	if ended, err := d.clearRebuildIfSame(id); err != nil || !ended {
		return err
	}
	if d.Logger != nil {
		d.Logger.Warn("rebuild approval ended: the attempt it was given for failed", "cmd", cmd)
	}
	return nil
}

// endApprovalAfterFailure is endApprovalIfSame for cmd, part of a rebuild
// of this quarantined server (a copy job, or a drop of databases), that
// failed, was refused or was canceled (R-203): the approval lives for one
// attempt, whatever the panel sends afterwards. A failure to remove the
// files is logged: the job or the command fails either way.
func (d *Driver) endApprovalAfterFailure(cmd, id string) {
	if err := d.endApprovalIfSame(cmd, id); err != nil && d.Logger != nil {
		d.Logger.Error("rebuild approval not ended after a failed attempt", "cmd", cmd, "err", err)
	}
}
