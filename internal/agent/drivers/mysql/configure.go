package mysql

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	drv "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const (
	// restartReadyTimeout bounds the wait for MySQL after a restart.
	restartReadyTimeout = 120 * time.Second
	// binlogExpireSeconds keeps binary logs for seven days.
	binlogExpireSeconds = 604800
	// errUDFExists is ER_UDF_EXISTS, INSTALL PLUGIN's answer for an
	// installed plugin.
	errUDFExists = 1125
)

// gtidSteps are the gtid_mode values in the order MySQL allows them to be
// raised online, one step at a time.
var gtidSteps = []string{"OFF", "OFF_PERMISSIVE", "ON_PERMISSIVE", "ON"}

// optionNameRe is a server variable name read from the managed block.
var optionNameRe = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

func (d *Driver) registerConfigure(reg *commands.Registry) {
	reg.Register("mysql.configure", func(ctx context.Context, params json.RawMessage) (any, error) {
		var p proto.ConfigureParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &commands.ParamError{Msg: "parameter tidak valid: " + err.Error()}
		}
		if p.Role = strings.TrimSpace(p.Role); p.Role != roleMaster && p.Role != roleReplica {
			return nil, &commands.ParamError{Msg: "peran harus master atau replica"}
		}
		if err := d.allow("mysql.configure", p); err != nil {
			return nil, err
		}
		h, err := d.host()
		if err != nil {
			return nil, err
		}
		// An unassigned server with evidence of a former replica is not made
		// master by the panel (spec 5.2): checked before anything is written.
		if p.Role == roleMaster {
			// The opener's side of the load rule (load_rule.go): from the
			// re-read of the role and the evidence until the role is
			// claimed, no load rule runs.
			unlock, err := d.lockLoadOpen(ctx)
			if err != nil {
				return nil, err
			}
			defer unlock()
			if err := d.allow("mysql.configure", p); err != nil {
				return nil, err
			}
			if err := d.refuseFormerReplica(ctx, h); err != nil {
				return nil, err
			}
		}
		// A -u marker left over is replaced first, or this is refused (P418).
		if p.Role == roleReplica {
			if err := d.nobodyFirst(ctx, h); err != nil {
				return nil, err
			}
		}
		// A pinned master keeps its server_id (SEC-51a): the panel never
		// asks for one, and another would only confuse the replicas.
		res, err := configure(ctx, h, p, d.pins.RoleIs(roleMaster), d.liftGate(), d.configureMayLift)
		if err != nil {
			return nil, err
		}
		// The first configuration pins the role; a later one never changes it.
		if d.pins != nil {
			if err := d.pins.claimRole(p.Role); err != nil {
				// Evidence that appeared while the config was written: the
				// config is changed, so the answer is P429, not P392's
				// "tidak ada yang diubah".
				var ce *claimEvidenceError
				if errors.As(err, &ce) {
					return nil, d.claimRefused(ctx, h, ce.ev)
				}
				return nil, fmt.Errorf("MySQL sudah dikonfigurasi sebagai %s, tetapi pin peran gagal ditulis: %w", p.Role, err)
			}
			d.pins.GrantRestart(res.NeedsRestart)
		}
		if d.Logger != nil {
			d.Logger.Info("mysql configured", "role", p.Role, "server_id", res.ServerID, "config", res.ConfigPath,
				"applied", res.Applied, "needs_restart", res.NeedsRestart)
		}
		return res, nil
	})

	reg.Register("mysql.restart", func(ctx context.Context, _ json.RawMessage) (any, error) {
		if d.pins != nil {
			if err := d.pins.AllowRestart(); err != nil {
				return nil, err
			}
		}
		h, err := d.host()
		if err != nil {
			return nil, err
		}
		// The release rule (release_rule.go, spec 5.2b): muatBukaMu from
		// here until the flags are read again after the start.
		unlock, err := d.lockLoadOpen(ctx)
		if err != nil {
			return nil, err
		}
		defer unlock()
		// AllowRestart is not asked again: it uses up the one restart a
		// pinned master is granted. The rule reads the role itself.
		lr, err := d.lockBeforeRelease(ctx, h, "mysql.restart")
		if err != nil {
			return nil, err
		}
		var afterReady func(context.Context, time.Time) (string, error)
		switch {
		case lr.Applies:
			afterReady = func(ctx context.Context, readyAt time.Time) (string, error) {
				return d.relockAfterRestart(ctx, h, readyAt)
			}
		case len(lr.Refresh) > 0:
			// Rule R did not cover a writable master with armed entries:
			// their armedAt follows this start (ruling R284 1.5).
			afterReady = func(ctx context.Context, _ time.Time) (string, error) {
				d.refreshArmedAfterRestart(ctx, h, lr.Refresh)
				return "", nil
			}
		}
		res, err := restartWith(ctx, h, afterReady)
		if err != nil {
			return nil, errWithWarning(err, lr.Warning, res.Warning)
		}
		res.Warning = joinWarnings(lr.Warning, res.Warning)
		if d.Logger != nil {
			d.Logger.Info("mysql restarted", "took_ms", res.TookMs)
		}
		return res, nil
	})

	reg.Register("mysql.setReadOnly", func(ctx context.Context, params json.RawMessage) (any, error) {
		var p proto.ReadOnlyParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &commands.ParamError{Msg: "parameter tidak valid: " + err.Error()}
		}
		// A note of a candidate that may have opened (R278, R280): no
		// opening, P462 on a master and P466 elsewhere, on every role. An
		// armed entry with no lock file is noted first (ruling R284 3.1):
		// P471 or P476 when it cannot be.
		if !p.On {
			h, _ := d.host()
			if err := d.refuseArmedOpen(ctx, h); err != nil {
				return nil, err
			}
		}
		allowErr := d.allow("mysql.setReadOnly", p)
		if pe, ok := errors.AsType[*pinError](allowErr); ok && pe.lockStands && !p.On {
			// A promote lock stands on this master: the lock is judged under
			// the lock file's flock (P400, P401, P402), and otherwise the
			// refusal is the one Allow gave (spec 6.4, path 3).
			h, err := d.host()
			if err != nil {
				return nil, allowErr
			}
			if err := d.offRefusalFlocked(ctx, h, allowErr); err != nil {
				return nil, err
			}
			// A nil answer means a file with OpenDone was finished and is
			// gone (m-2): M may still read-only (root turned it on by hand
			// after the crash), so the same request goes on to the ordinary
			// opening the operator asked for.
			allowErr = d.allow("mysql.setReadOnly", p)
		}
		if allowErr != nil {
			return nil, allowErr
		}
		h, err := d.host()
		if err != nil {
			return nil, err
		}
		// The opener's side of the load rule (load_rule.go): from the
		// re-read of the role and the evidence until OpenWrites is done,
		// no load rule runs on this server.
		if !p.On {
			unlock, err := d.lockLoadOpen(ctx)
			if err != nil {
				return nil, err
			}
			defer unlock()
			if err := d.allow("mysql.setReadOnly", p); err != nil {
				return nil, err
			}
			// Read again with the role (a master reads it again under the
			// flock in openMasterWrites).
			if err := d.refuseUnderNote(); err != nil {
				return nil, err
			}
			// A candidate lock that stands on a server that is not pinned
			// master (path 5: set-role unassigned from a locked master) keeps
			// it read-only: P401, P400, P402 or the lock refusal.
			if d.pins != nil && d.pins.Role() != roleMaster {
				if err := d.offRefusalNonMaster(ctx, h); err != nil {
					return nil, err
				}
			}
		}
		// Locking over a -u marker left over: nobody first, or P418.
		if p.On {
			if err := d.nobodyFirst(ctx, h); err != nil {
				return nil, err
			}
		}
		// A pinned master is meant to be writable while replicas read it
		// ("Buka kunci master"); elsewhere refuseOnSource stays.
		checkSource := p.On || d.pins == nil || d.pins.Role() != roleMaster
		// Locking a writable replica that holds a promote record holds it
		// (hold.go, rule 2), before the lock statements are sent.
		var beforeLock func(context.Context, *sql.DB) error
		if p.On && d.pins != nil && d.pins.Role() == roleReplica {
			beforeLock = d.relockHold
		}
		// Opening a master's writes never races the agent's own opening of
		// a promote lock (AG-2): promoteMu, the unlock sign, the lock
		// file's flock, a re-read of the lock, then the opening.
		if !p.On && !checkSource {
			if err := d.openMasterWrites(ctx, h); err != nil {
				return nil, err
			}
			if d.Logger != nil {
				d.Logger.Info("mysql read-only set", "on", p.On)
			}
			return nil, nil
		}
		// Opening an unassigned server reads the evidence of a former replica
		// on the connection that then sends OpenWrites (spec 5.2).
		var beforeOpen func(context.Context, *sql.Conn) error
		if !p.On && d.unassigned() {
			beforeOpen = d.refuseFormerReplicaOn
		}
		warning, err := setReadOnlyWith(ctx, h, p.On, checkSource, beforeLock, beforeOpen)
		if err != nil {
			return nil, err
		}
		if !p.On {
			ClearPutBackRecord(d.liftLockPath())
		}
		if warning != "" {
			if d.Logger != nil {
				d.Logger.Warn("mysql read-only set on; the hold is not fully set", "warning", warning)
			}
			return proto.ReadOnlyResult{Warning: warning}, nil
		}
		if d.Logger != nil {
			d.Logger.Info("mysql read-only set", "on", p.On)
		}
		return nil, nil
	})
}

// Configure prepares the server for p.Role: it writes the managed config
// block (validated by mysqld, rolled back otherwise), then makes what can
// change online take effect now with SET PERSIST. Outside a Driver a lift
// (installing the clone plugin) has a gate of its own on DefaultLiftLock.
func Configure(ctx context.Context, h Host, p proto.ConfigureParams) (proto.ConfigureResult, error) {
	return configure(ctx, h, p, false, newLiftGate(DefaultLiftLock), nil)
}

// configure is Configure; keepServerID ignores a requested server_id other
// than the current one (as if none was asked for); g is the driver's lift
// gate; mayLift, when not nil, is asked before read-only is lifted for the
// clone plugin (installClonePlugin).
func configure(ctx context.Context, h Host, p proto.ConfigureParams, keepServerID bool, g *liftGate,
	mayLift func() (release func(), err error)) (proto.ConfigureResult, error) {
	db, err := openAdmin(ctx, h)
	if err != nil {
		return proto.ConfigureResult{}, err
	}
	defer db.Close()
	st, err := Status(ctx, db)
	if err != nil {
		return proto.ConfigureResult{}, err
	}

	if keepServerID && p.ServerID != 0 && p.ServerID != st.ServerID {
		p.ServerID = 0
	}
	res := proto.ConfigureResult{
		Applied:        []string{},
		RestartReasons: restartReasons(p.Role, st),
		ServerID:       chooseServerID(p.ServerID, st.ServerID),
	}
	res.NeedsRestart = len(res.RestartReasons) > 0
	// A master bound to loopback only must listen beyond it; once the block
	// has made it do so, keeping the line keeps it that way.
	prev, err := managedOptions(h.Layout())
	if err != nil {
		return res, err
	}
	bindAll := p.Role == roleMaster && (isLocalBind(st.BindAddress) || prev["bind_address"] == "0.0.0.0")
	bl, err := binlogSettings(ctx, db, st.LogBin, prev)
	if err != nil {
		return res, err
	}
	if res.ConfigPath, err = writeConfigBlock(ctx, h, func() string {
		return renderConfig(p.Role, res.ServerID, bindAll, bl)
	}); err != nil {
		return res, err
	}

	// Values are constants and integers, never text from the request.
	persist := func(name, value string) error {
		if err := boundedDBExec(ctx, db, "SET PERSIST "+name+" = "+value, waitSetting); err != nil {
			return fmt.Errorf("SET PERSIST %s = %s: %w", name, value, err)
		}
		res.Applied = append(res.Applied, name+"="+value)
		return nil
	}
	if st.ServerID != res.ServerID {
		if err := persist("server_id", strconv.FormatUint(uint64(res.ServerID), 10)); err != nil {
			return res, err
		}
	}
	if !strings.EqualFold(st.BinlogFormat, "ROW") {
		if err := persist("binlog_format", "ROW"); err != nil {
			return res, err
		}
	}
	if p.GTID {
		if !st.EnforceGTID {
			if err := persist("enforce_gtid_consistency", "ON"); err != nil {
				return res, err
			}
		}
		if err := raiseGTIDMode(ctx, db, st.GTIDMode, persist); err != nil {
			return res, err
		}
	}
	if p.EnableClone {
		installed, err := installClonePlugin(ctx, db, func(string, string, ...any) {}, g, mayLift)
		if err != nil {
			return res, err
		}
		if installed {
			res.Applied = append(res.Applied, "plugin clone")
		}
	}
	return res, nil
}

// errConfigureLocked refuses mysql.configure's lift for the clone plugin
// while a planned promotion's lock stands on this server (rider R45).
var errConfigureLocked = errors.New("server ini sedang dikunci untuk promote; plugin clone tidak dipasang selama itu supaya " +
	"server tetap tidak bisa ditulis. Jalankan lagi sesudah promote selesai atau kuncinya dibuka")

// errConfigureCLILocked (P55, not in the spec) is that refusal under a lock-master lock on
// a server unlock-master opens: one pinned master, or unassigned.
var errConfigureCLILocked = errors.New("server ini dikunci dengan lock-master; plugin clone tidak dipasang selama itu supaya " +
	"server tetap tidak bisa ditulis. Jalankan lagi sesudah kuncinya dibuka di server ini: sudo dbpanel agent unlock-master")

// errConfigureCLILockedElsewhere (P100, not in the spec; changed by M1) is
// that refusal under a lock-master lock on a server pinned replica or
// quarantined, where unlock-master removes the lock file after asking and
// never opens MySQL (Pins.ClearCLILockOf); the panel's work is then
// repeated. It names no pin change: one would let unlock-master open a
// replicating server for writes.
var errConfigureCLILockedElsewhere = errors.New("server ini dikunci dengan lock-master; plugin clone tidak dipasang selama " +
	"itu supaya server tetap tidak bisa ditulis. Hapus kunci itu di server ini dengan sudo dbpanel agent unlock-master (di " +
	"server yang dipin replika atau dikarantina perintah itu bertanya dulu, hanya menghapus berkas kunci, dan tidak membuka " +
	"MySQL), lalu ulangi")

// configureLockedErr is configureMayLift's refusal under lock l: a
// lock-master lock names what unlock-master does with it on this role
// (opens it on a master or unassigned server, removes only the lock file on
// a replica or quarantined one).
func (d *Driver) configureLockedErr(l PromoteLock) error {
	role := d.pins.Role()
	if l.Candidate != CLILockCandidate {
		// A candidate's lock on a server pinned replica, quarantined or
		// unassigned is left from when it was a master: unlock-master
		// removes it there after asking, without opening MySQL (P177).
		switch role {
		case roleReplica, roleQuarantined, roleUnassigned:
			return fmt.Errorf(textConfigureStaleLock, role)
		}
		return errConfigureLocked
	}
	// unlock-master refuses on pins that cannot be read: P55 would name a
	// command that refuses there.
	if _, perr := d.pins.RoleErr(); perr != nil {
		return fmt.Errorf(textConfigureCLILockedPinsUnread, perr)
	}
	switch role {
	case roleReplica, roleQuarantined:
		return errConfigureCLILockedElsewhere
	}
	return errConfigureCLILocked
}

// textConfigureCLILockedPinsUnread is P379 (not in the spec): the refusal
// under a lock-master lock when the pins cannot be read (%v, the read's
// error, which names set-role or set-source for a file whose content is
// not valid). unlock-master refuses until the pins read, so they come
// first.
const textConfigureCLILockedPinsUnread = "server ini dikunci dengan lock-master, tetapi pin peran server ini tidak bisa " +
	"dibaca (%v); plugin clone tidak dipasang selama itu supaya server tetap tidak bisa ditulis. sudo dbpanel agent " +
	"unlock-master menolak kunci ini sampai pin itu bisa dibaca lagi. Perbaiki dulu berkas pin itu (untuk isi yang " +
	"tidak valid, keterangan di dalam kurung menyebut perintahnya), lalu jalankan sudo dbpanel agent unlock-master di " +
	"server ini, dan ulangi"

// textConfigureStaleLock is P177 (replaces P106; R113, N-6):
// configureMayLift's refusal under a candidate's promote lock on a server
// pinned replica, quarantined or unassigned (%s, the role), a lock left
// from when it was a master. unlock-master removes it there after asking
// (P174), without opening MySQL; the panel's work is then repeated.
const textConfigureStaleLock = "server ini dipin sebagai %s dan masih menyimpan kunci promote dari saat ia menjadi " +
	"master; plugin clone tidak dipasang selama itu supaya server tetap tidak bisa ditulis. Hapus kunci lama itu di " +
	"server ini dengan sudo dbpanel agent unlock-master (di server yang bukan master perintah itu bertanya dulu, hanya " +
	"menghapus kunci, dan tidak membuka MySQL), lalu ulangi"

// P42 (not in the spec): configureMayLift when the promote lock file
// cannot be read; %v is the cause.
const textConfigureLockUnreadable = "kunci promosi tidak bisa dibaca (%v); plugin clone tidak dipasang dan keadaan baca-saja server ini tidak diubah. Bila tidak ada promote yang sedang berjalan, buka di server ini: sudo dbpanel agent unlock-master"

// configureMayLift is mysql.configure's mayLift: while a promote lock
// stands on this server (a planned promotion's or lock-master's), or its
// file cannot be read, read-only is not lifted for the clone plugin, so
// that accounts with SUPER-class rights cannot write to a server a
// promotion relies on being closed. Otherwise it holds promoteMu until
// release, so that mysql.lockForPromote cannot lock the master while the
// lift is open. A lock set by "dbpanel agent lock-master" meanwhile does
// not take promoteMu.
func (d *Driver) configureMayLift() (release func(), err error) {
	d.promoteMu.Lock()
	if d.pins != nil {
		l, locked, err := d.pins.ReadLock()
		if err != nil {
			d.promoteMu.Unlock()
			// P42 names unlock-master, which opens only a pinned master
			// (and asks first on an unreadable lock file); on a server
			// pinned otherwise the refusal names no command.
			if d.pins.RoleIs(roleMaster) {
				return nil, fmt.Errorf(textConfigureLockUnreadable, err)
			}
			return nil, fmt.Errorf("kunci promosi tidak bisa dibaca (%w); plugin clone tidak dipasang supaya server tetap tidak bisa ditulis", err)
		}
		if locked {
			d.promoteMu.Unlock()
			return nil, d.configureLockedErr(l)
		}
	}
	return d.promoteMu.Unlock, nil
}

// chooseServerID is the server_id to use: the requested one, else the
// current one unless it is 0 or the default 1, else a new random one.
func chooseServerID(requested, current uint32) uint32 {
	switch {
	case requested != 0:
		return requested
	case current > 1:
		return current
	}
	for {
		if id := newServerID(); id != current {
			return id
		}
	}
}

// restartReasons says why the config written for role needs a restart, in
// words for the UI; empty when everything takes effect online.
func restartReasons(role string, st proto.MySQLStatus) []string {
	reasons := []string{}
	if role == roleReplica {
		// read_only, super_read_only, relay_log, log_replica_updates and
		// log_bin come from the config block at startup.
		return append(reasons, "pengaturan replika (read_only, super_read_only, relay_log, log_replica_updates, log_bin) berlaku setelah restart")
	}
	if !st.LogBin {
		reasons = append(reasons, "log_bin masih OFF; butuh restart")
	}
	if isLocalBind(st.BindAddress) {
		reasons = append(reasons, fmt.Sprintf("bind-address hanya localhost (%s); replika tidak bisa terhubung sebelum restart", st.BindAddress))
	}
	return reasons
}

// binlogBlock is what the managed block says about the binary log.
type binlogBlock struct {
	// LogBin is the log_bin value: "binlog" for a server whose binary log
	// is off, else its current base name, so the next restart neither
	// renames the logs (stranding the old files and breaking replicas that
	// still need them) nor turns them off.
	LogBin string
	// ExpireSeconds is binlog_expire_logs_seconds, "" to leave retention as
	// the server has it. Only a server that never expires its logs gets
	// dbpanel's seven days; a value the block wrote before is kept.
	ExpireSeconds string
}

// binlogBaseRe is a binary log base name dbpanel writes back into the
// config: an absolute or relative path without spaces, quotes or #.
var binlogBaseRe = regexp.MustCompile(`^[A-Za-z0-9_./+-]{1,512}$`)

// binlogSettings reads the binary log's base name and retention and decides
// the block's lines; prev is the managed block written before.
func binlogSettings(ctx context.Context, db *sql.DB, logBin bool, prev map[string]string) (binlogBlock, error) {
	b := binlogBlock{LogBin: "binlog"}
	if logBin {
		var base sql.NullString
		if err := db.QueryRowContext(ctx, "SELECT @@GLOBAL.log_bin_basename").Scan(&base); err != nil {
			return b, fmt.Errorf("baca log_bin_basename: %w", err)
		}
		if !binlogBaseRe.MatchString(base.String) {
			return b, fmt.Errorf("nama berkas binary log %q tidak didukung panel; ubah log_bin di konfigurasi MySQL ke nama tanpa spasi atau tanda kutip", base.String)
		}
		b.LogBin = base.String
	}
	vars, err := nameValues(ctx, db, `SHOW GLOBAL VARIABLES WHERE Variable_name IN ('binlog_expire_logs_seconds', 'expire_logs_days')`)
	if err != nil {
		return b, fmt.Errorf("baca variabel MySQL: %w", err)
	}
	switch v := prev["binlog_expire_logs_seconds"]; {
	case v != "" && isDigits(v):
		b.ExpireSeconds = v
	case (vars["binlog_expire_logs_seconds"] == "0" || vars["binlog_expire_logs_seconds"] == "") &&
		(vars["expire_logs_days"] == "0" || vars["expire_logs_days"] == ""):
		b.ExpireSeconds = strconv.Itoa(binlogExpireSeconds)
	}
	return b, nil
}

func isDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// renderConfig is the managed [mysqld] block for role. bindAll makes a
// master listen on every address (its bind-address is loopback only).
func renderConfig(role string, serverID uint32, bindAll bool, bl binlogBlock) string {
	lines := []string{"[mysqld]", "log_bin=" + bl.LogBin}
	if bl.ExpireSeconds != "" {
		lines = append(lines, "binlog_expire_logs_seconds="+bl.ExpireSeconds)
	}
	lines = append(lines,
		"gtid_mode=ON",
		"enforce_gtid_consistency=ON",
		"server_id="+strconv.FormatUint(uint64(serverID), 10),
		"binlog_format=ROW",
	)
	if bindAll {
		lines = append(lines, "bind_address=0.0.0.0")
	}
	if role == roleReplica {
		lines = append(lines, "read_only=ON", "super_read_only=ON", "relay_log=relay", "log_replica_updates=ON")
	}
	return strings.Join(lines, "\n") + "\n"
}

// writeConfigBlock writes render's block with writeValidConfigLocked,
// keeping the start lock: every agent init_file line of the managed
// config (agentStartLockLine, whatever its path) is kept at the end of the
// block, byte for byte, whatever the role, so no other write of the block
// drops a lock not yet released (only releaseStartLock removes it). Each
// such line stays only with its file: the file is written again first,
// and when it cannot be, nothing is written. Reading and writing happen
// under lockManagedConfig.
func writeConfigBlock(ctx context.Context, h Host, render func() string) (string, error) {
	l := h.Layout()
	unlock, err := lockManagedConfig(ctx, l)
	if err != nil {
		return "", err
	}
	defer unlock()
	content, _, err := readManagedContent(l)
	if err != nil {
		return "", err
	}
	block := render()
	for _, ln := range strings.SplitAfter(content, "\n") {
		path, ok := agentStartLockLine(ln)
		if !ok {
			continue
		}
		if !filepath.IsAbs(path) || (l.DataDir != "" && insideDir(filepath.Dir(path), l.DataDir)) {
			return "", fmt.Errorf("baris init_file kunci start %s tidak bisa dipertahankan: berkasnya tidak bisa ditulis ulang di sana", path)
		}
		if err := writeStartLockFile(path); err != nil {
			return "", fmt.Errorf("berkas kunci start: %w", err)
		}
		block += strings.TrimSuffix(ln, "\n") + "\n"
	}
	return writeValidConfigLocked(ctx, h, block)
}

// writeConfigHook, when set, is called with every content about to be
// written to the managed config; its error stops the write. Tests set it.
var writeConfigHook func(content string) error

// writeValidConfigLocked writes content with Host.WriteConfig and has
// mysqld validate the result. When validation fails the file is put back
// as it was, so MySQL never starts from a config it refuses. The caller
// holds lockManagedConfig.
func writeValidConfigLocked(ctx context.Context, h Host, content string) (string, error) {
	path, _, err := managedConfigPath(h.Layout())
	if err != nil {
		return "", err
	}
	old, readErr := os.ReadFile(path)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return "", fmt.Errorf("baca %s: %w", path, readErr)
	}
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	if writeConfigHook != nil {
		if err := writeConfigHook(content); err != nil {
			return "", err
		}
	}
	written, err := h.WriteConfig(content)
	// A content that is in place but not yet durable is validated like any
	// other before the error is returned.
	if err != nil && (written == "" || !errors.Is(err, ErrUnsynced)) {
		return "", err
	}
	if verr := h.ValidateConfig(ctx); verr != nil {
		var rerr error
		if readErr == nil {
			rerr = writeFileAtomic(written, old, mode)
		} else {
			rerr = removeFile(written)
		}
		if rerr != nil {
			return "", fmt.Errorf("%w; mengembalikan %s juga gagal: %v", verr, written, rerr)
		}
		return "", verr
	}
	return written, err
}

// raiseGTIDMode steps gtid_mode from current up to ON, one value at a time.
// Before the last step it waits, as long as ctx allows, for transactions
// without a GTID to finish.
func raiseGTIDMode(ctx context.Context, db *sql.DB, current string, persist func(name, value string) error) error {
	from := -1
	for i, m := range gtidSteps {
		if strings.EqualFold(current, m) {
			from = i
		}
	}
	if from < 0 {
		return fmt.Errorf("gtid_mode %q tidak dikenal", current)
	}
	for _, mode := range gtidSteps[from+1:] {
		if mode == "ON" {
			if err := waitAnonymousDone(ctx, db); err != nil {
				return err
			}
		}
		if err := persist("gtid_mode", mode); err != nil {
			return err
		}
	}
	return nil
}

// waitAnonymousDone polls until no transaction without a GTID is running.
func waitAnonymousDone(ctx context.Context, db *sql.DB) error {
	for {
		vals, err := nameValues(ctx, db, `SHOW GLOBAL STATUS WHERE Variable_name = 'Ongoing_anonymous_transaction_count'`)
		if err != nil {
			return fmt.Errorf("baca transaksi anonim: %w", err)
		}
		n := vals["Ongoing_anonymous_transaction_count"]
		if n == "0" {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("masih ada %s transaksi tanpa GTID yang berjalan; gtid_mode belum bisa ON: %w", n, ctx.Err())
		case <-time.After(ReadyPollInterval):
		}
	}
}

// installClonePlugin installs the clone plugin unless it is active and
// reports whether it did. A plugin that is installed but not ACTIVE (for
// example disabled with clone=OFF) is an error: CLONE would not work.
// INSTALL PLUGIN writes mysql.plugin, which super_read_only refuses (a
// target an earlier attempt left read-only): read-only is lifted around it
// and put back. mayLift, when not nil, is asked first: an error refuses
// the lift (nothing is sent), and release runs once read-only is back.
func installClonePlugin(ctx context.Context, db *sql.DB, logf func(level, format string, args ...any), g *liftGate,
	mayLift func() (release func(), err error)) (installed bool, err error) {
	status, err := clonePluginStatus(ctx, db)
	if err != nil || status == "ACTIVE" {
		return false, err
	}
	if mayLift != nil {
		release, err := mayLift()
		if err != nil {
			return false, err
		}
		defer release()
	}
	hold, err := liftReadOnly(ctx, logf, db, nil, g, liftConfigure)
	if err != nil {
		return false, err
	}
	defer func() {
		if eerr := hold.end(); eerr != nil {
			err = errors.Join(err, eerr) // S6, Mn-4
		}
	}()
	installed = true
	if _, err := db.ExecContext(ctx, "INSTALL PLUGIN clone SONAME 'mysql_clone.so'"); err != nil {
		var me *drv.MySQLError
		if !errors.As(err, &me) || me.Number != errUDFExists {
			return false, fmt.Errorf("pasang plugin clone: %w", err)
		}
		installed = false
	}
	if status, err = clonePluginStatus(ctx, db); err != nil {
		return false, err
	}
	if status != "ACTIVE" {
		if status == "" {
			status = "tidak ada"
		}
		return false, fmt.Errorf("plugin clone terpasang tetapi tidak aktif (status %s); periksa opsi clone di konfigurasi MySQL", status)
	}
	return installed, nil
}

// clonePluginStatus is the clone plugin's PLUGIN_STATUS; "" when it is not
// installed.
func clonePluginStatus(ctx context.Context, db *sql.DB) (string, error) {
	var status string
	err := db.QueryRowContext(ctx, `SELECT PLUGIN_STATUS FROM information_schema.PLUGINS WHERE PLUGIN_NAME = 'clone'`).Scan(&status)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("baca status plugin clone: %w", err)
	}
	return status, nil
}

// Restart restarts MySQL after checking its config, waits until it accepts
// connections, and fails when a value the managed block sets is not in
// effect (a persisted value or a later option file overrides it).
func Restart(ctx context.Context, h Host) (proto.RestartResult, error) {
	return restartWith(ctx, h, nil)
}

// joinWarnings joins the warnings that are not empty.
func joinWarnings(ws ...string) string {
	out := ""
	for _, w := range ws {
		switch {
		case w == "":
		case out == "":
			out = w
		default:
			out += ". " + w
		}
	}
	return out
}

// errWithWarning is err with the warnings of what the command had already done
// (P431, P433) after it: a failed command's answer carries no result, so the
// lock they tell of would be told to nobody. An error whose own message is
// the answer (ParamError) keeps its kind. A message that ends its own
// sentence gets no second full stop.
func errWithWarning(err error, ws ...string) error {
	w := joinWarnings(ws...)
	if err == nil || w == "" {
		return err
	}
	sep := ". "
	if strings.HasSuffix(err.Error(), ".") {
		sep = " "
	}
	if pe, ok := errors.AsType[*commands.ParamError](err); ok {
		return &commands.ParamError{Msg: pe.Msg + sep + w}
	}
	return fmt.Errorf("%w%s%s", err, sep, w)
}

// restartWith is Restart; afterReady, when not nil, runs once MySQL is
// ready, before the managed options are compared, with the time it became
// ready (the release rule's step 4). Its warning goes to the result; its
// error is the answer.
func restartWith(ctx context.Context, h Host, afterReady func(ctx context.Context, readyAt time.Time) (string, error)) (proto.RestartResult, error) {
	want, err := managedOptions(h.Layout())
	if err != nil {
		return proto.RestartResult{}, err
	}
	if err := h.ValidateConfig(ctx); err != nil {
		return proto.RestartResult{}, err
	}
	start := time.Now()
	if err := h.Service().Restart(ctx); err != nil {
		return proto.RestartResult{}, fmt.Errorf("restart MySQL: %w", err)
	}
	if err := h.Service().WaitReady(ctx, restartReadyTimeout); err != nil {
		return proto.RestartResult{}, err
	}
	readyAt := time.Now()
	res := proto.RestartResult{TookMs: readyAt.Sub(start).Milliseconds()}
	if afterReady != nil {
		warning, err := afterReady(ctx, readyAt)
		if err != nil {
			return res, err
		}
		res.Warning = warning
	}
	if len(want) == 0 {
		return res, nil
	}

	db, err := openAdmin(ctx, h)
	if err != nil {
		return res, err
	}
	defer db.Close()
	names := make([]string, 0, len(want))
	for k := range want {
		if optionNameRe.MatchString(k) {
			names = append(names, quoteString(k))
		}
	}
	if len(names) == 0 {
		return res, nil
	}
	have, err := nameValues(ctx, db, "SHOW GLOBAL VARIABLES WHERE Variable_name IN ("+strings.Join(names, ", ")+")")
	if err != nil {
		return res, fmt.Errorf("baca variabel MySQL: %w", err)
	}
	if bad := notInEffect(want, have); len(bad) > 0 {
		return res, fmt.Errorf("MySQL sudah direstart tetapi pengaturan dbpanel belum berlaku: %s; periksa nilai yang di-PERSIST (mysqld-auto.cnf) atau file konfigurasi yang dibaca sesudahnya",
			strings.Join(bad, "; "))
	}
	return res, nil
}

// managedOptions reads the options in the managed config block (or file);
// none when it was never written.
func managedOptions(l Layout) (map[string]string, error) {
	content, _, err := readManagedContent(l)
	if err != nil {
		return nil, err
	}
	return parseOptions(content), nil
}

// parseOptions maps the options in option-file content to their values,
// with names in server variable form (underscores, lower case). A bare
// option is "ON".
func parseOptions(content string) map[string]string {
	opts := map[string]string{}
	for _, ln := range strings.Split(content, "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" || strings.HasPrefix(ln, "#") || strings.HasPrefix(ln, ";") || strings.HasPrefix(ln, "[") || strings.HasPrefix(ln, "!") {
			continue
		}
		k, v, ok := strings.Cut(ln, "=")
		if !ok {
			v = "ON"
		}
		k = strings.ReplaceAll(strings.ToLower(strings.TrimSpace(k)), "-", "_")
		opts[k] = strings.TrimSpace(v)
	}
	return opts
}

// notInEffect lists, sorted, the options in want whose server variable in
// have holds another value. Options that are not server variables (such as
// skip_log_bin) are not checked. log_bin is a file name in the config and
// ON in the variable.
func notInEffect(want, have map[string]string) []string {
	var bad []string
	for k, w := range want {
		h, ok := have[k]
		if !ok {
			continue
		}
		if k == "log_bin" {
			w = "ON"
		}
		if !strings.EqualFold(normBool(w), normBool(h)) {
			bad = append(bad, fmt.Sprintf("%s=%s (diminta %s)", k, h, w))
		}
	}
	sort.Strings(bad)
	return bad
}

// normBool spells the boolean forms of a variable value as ON or OFF.
func normBool(v string) string {
	switch strings.ToUpper(strings.TrimSpace(v)) {
	case "ON", "1", "TRUE", "YES":
		return "ON"
	case "OFF", "0", "FALSE", "NO":
		return "OFF"
	}
	return strings.TrimSpace(v)
}

// SetReadOnly turns read_only and super_read_only on or off together and
// persists them. read_only goes on first and comes off last.
//
// Turning it off is refused on a server replicas read from: a master is
// never made read-only by dbpanel, so only a mistake would ask that there.
// (mysql.setReadOnly lifts that refusal on a server pinned as master.)
func SetReadOnly(ctx context.Context, h Host, on bool) error {
	return setReadOnly(ctx, h, on, true)
}

// setReadOnly is SetReadOnly; checkSource false skips refuseOnSource.
func setReadOnly(ctx context.Context, h Host, on, checkSource bool) error {
	_, err := setReadOnlyWith(ctx, h, on, checkSource, nil, nil)
	return err
}

// setReadOnlyWith is setReadOnly; beforeLock, when set, runs on the same
// connection pool before the lock statements of on; beforeOpen, when set,
// runs on the one connection that then runs OpenWrites (off), and its error
// ends the call before OpenWrites sends anything.
func setReadOnlyWith(ctx context.Context, h Host, on, checkSource bool, beforeLock func(context.Context, *sql.DB) error,
	beforeOpen func(context.Context, *sql.Conn) error) (warning string, err error) {
	db, err := openAdmin(ctx, h)
	if err != nil {
		return "", err
	}
	defer db.Close()
	if !on {
		if checkSource {
			if err := refuseOnSource(ctx, db); err != nil {
				return "", err
			}
		}
		conn, err := db.Conn(ctx)
		if err != nil {
			return "", err
		}
		defer discardConn(conn)
		if beforeOpen != nil {
			if err := beforeOpen(ctx, conn); err != nil {
				return "", err
			}
		}
		admin := dbAdminOrNil(ctx, db)
		defer admin.Close()
		return "", OpenWrites(ctx, conn, admin, waitOpenWrites)
	}
	// A failure of beforeLock (the hold's skip_replica_start) is a warning
	// in the OK answer, given after the lock statements ran (R181).
	var holdErr error
	if beforeLock != nil {
		holdErr = beforeLock(ctx, db)
	}
	// Each statement can queue behind a MySQL lock: both go through
	// boundedExec (spec 6.10), read_only first as before.
	conn, err := db.Conn(ctx)
	if err != nil {
		return "", err
	}
	defer discardConn(conn)
	admin := dbAdminOrNil(ctx, db)
	defer admin.Close()
	for _, s := range []struct{ q, name string }{{lockROStmt, "read_only"}, {lockSuperStmt, "super_read_only"}} {
		if err := boundedExec(ctx, conn, admin, s.q, waitLockWrites, flagSettle(admin, s.name, true)); err != nil {
			return "", fmt.Errorf("%s: %w", s.q, err)
		}
	}
	if holdErr != nil {
		return skipWarning(textRelockSkipWarning, holdErr), nil
	}
	return "", nil
}
