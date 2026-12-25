package orchestrator

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strings"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/grants"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The agent's createDumpUser warning when it had to give the dump account
// RELOAD (dumpGrantsHere in internal/agent/drivers/mysql/users.go), byte
// for byte: dumpWarnHead, the MySQL version, dumpWarnMid, the admin
// account as the agent quotes it (grants.AgentQuote), dumpWarnTail. The
// panel only compares it, and logs none of it (R90).
const (
	dumpWarnHead = "akun dump sementara mendapat RELOAD (yang juga membolehkan RESET MASTER), bukan FLUSH_TABLES, " +
		"karena akun admin MySQL "
	dumpWarnMid  = " tidak bisa memberikan FLUSH_TABLES. Jalankan di master: GRANT FLUSH_TABLES ON *.* TO "
	dumpWarnTail = " WITH GRANT OPTION"
)

// dumpWarnFor matches, as a whole, the warning that names account: a
// version of 1 to 64 letters, digits or ".+~_-", then account as the agent
// quotes it. Nothing of the warning is cut out or kept.
func dumpWarnFor(account string) *regexp.Regexp {
	return regexp.MustCompile(`\A` + regexp.QuoteMeta(dumpWarnHead) + `[0-9A-Za-z.+~_-]{1,64}` +
		regexp.QuoteMeta(dumpWarnMid+grants.AgentQuote(account)+dumpWarnTail) + `\z`)
}

// Texts of the dump-account line (not in the spec): textDumpReload, the
// panel's own reason, starts it; P73 follows it with the panel's own
// statement; P74 when the warning cannot be matched with the master's
// stored account (another account, a changed form, the store unread).
const (
	textDumpReload = "Akun dump sementara mendapat RELOAD (yang juga membolehkan RESET MASTER), bukan FLUSH_TABLES, " +
		"karena akun admin MySQL master tidak bisa memberikan FLUSH_TABLES."
	// textDumpGrant is P73.
	textDumpGrant = textDumpReload + " Jalankan di master sebagai root: %s"
	// textDumpUnmatched is P121 (was P74, whose "peringatan ini" pointed
	// at a warning no longer shown).
	textDumpUnmatched = "Panel tidak bisa mencocokkan peringatan agent master tentang akun dump ini dengan akun admin MySQL master yang tercatat, " +
		"jadi perintahnya tidak ditampilkan. Buka halaman server master dan klik Segarkan; hak yang kurang lalu tampil di sana."
)

// dumpUserPrefix names the temporary account a replica dumps the master
// with: dbpanel_dump_<8 hex>, one per dump (SEC-27). The replication
// account itself cannot read tables, reset the binary log or lock the
// master; this one can, for the few minutes of a dump, from the replica's
// address only.
const dumpUserPrefix = "dbpanel_dump_"

// cloneUserPrefix names the temporary account a CLONE reads the master
// with: dbpanel_klon_<8 hex>, with the dump account's life.
const cloneUserPrefix = "dbpanel_klon_"

// copyKind is the word for the temporary account user in a log line.
func copyKind(user string) string {
	if strings.HasPrefix(user, cloneUserPrefix) {
		return "salin"
	}
	return "dump"
}

// earlierAgentJob reports whether an agent job of cmd that an earlier
// attempt of this step started on serverID is still running or already
// succeeded: runAgentJob then waits for it, or takes its result, instead of
// starting another. Whatever the step does before its copy (dropping
// leftover databases) must not run under it.
func (jr *jobRun) earlierAgentJob(ctx context.Context, serverID int64, cmd string) bool {
	if jr.st.AgentJobID == "" || jr.st.AgentServerID != serverID || jr.st.AgentCmd != cmd {
		return false
	}
	var s proto.JobStatus
	if err := jr.call(ctx, serverID, "job.status", proto.JobIDParams{JobID: jr.st.AgentJobID}, &s); err != nil {
		return false
	}
	return s.State == "running" || s.State == "succeeded"
}

// copySnapshot runs cmd (mysql.cloneFrom or mysql.dumpFrom) on the target
// with p, which names the master. The copy reads the master with a
// temporary account for host, created for it and dropped when the copy
// ends, on every path; reattach is earlierAgentJob's answer, and the
// earlier attempt's account then stays until its copy ends.
func (jr *jobRun) copySnapshot(ctx context.Context, cmd string, p proto.SnapshotParams, host string, reattach bool, res *proto.SnapshotResult) error {
	err := jr.copySnapshotRun(ctx, cmd, p, host, reattach, res)
	if err == nil {
		jr.logAgentWarning(jr.target(), res.Warning)
	}
	return err
}

func (jr *jobRun) copySnapshotRun(ctx context.Context, cmd string, p proto.SnapshotParams, host string, reattach bool, res *proto.SnapshotResult) error {
	defer jr.dropDumpAccount(ctx)
	// The copy accounts only log in over TLS.
	p.SSL = true
	if reattach {
		p.User = jr.st.DumpUser
		if err := jr.markCopySent(); err != nil {
			return err
		}
		return jr.runAgentJob(ctx, jr.target(), cmd, p, res)
	}
	prefix, purpose := dumpUserPrefix, ""
	if cmd == "mysql.cloneFrom" {
		prefix, purpose = cloneUserPrefix, "clone"
	}
	kind := copyKind(prefix)
	// One a cut-off attempt left behind.
	if err := jr.dropDumpAccount(ctx); errors.Is(err, proto.ErrOffline) {
		return fmt.Errorf("master %s tidak terhubung; hubungkan lagi agent-nya lalu Ulangi", jr.serverName(jr.master()))
	} else if err != nil && refusesWrites(err) {
		return jr.changedAccountError(ctx, jr.r.masterReadOnly(jr.master()))
	} else if err != nil {
		return fmt.Errorf("akun %s sementara dari percobaan sebelumnya belum bisa dihapus dari master", kind)
	}
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return err
	}
	user := prefix + hex.EncodeToString(b[:])
	password, err := newReplPassword()
	if err != nil {
		return err
	}
	// Recorded before it is created: a call cut off (timeout, Cancel, panel
	// stop) or failing halfway may still leave it on the master, and the
	// defer, a retry or Cancel then drop it (DROP USER IF EXISTS).
	jr.st.DumpUser, jr.st.DumpHost = user, host
	jr.save()
	var created proto.DumpUserResult
	if err := jr.call(ctx, jr.master(), "mysql.createDumpUser",
		proto.DumpUserParams{User: user, Password: password, FromHost: host, RequireSSL: true, Purpose: purpose}, &created); err != nil {
		if refusesWrites(err) {
			// The master was locked after the account step.
			return jr.changedAccountError(ctx, jr.r.masterReadOnly(jr.master()))
		}
		return fmt.Errorf("buat akun %s sementara di master: %w", kind, err)
	}
	jr.logf("info", textCopyAccountMade, kind, user, host)
	if created.Warning != "" {
		jr.logDumpGrantWarning(created.Warning)
	}
	p.User, p.Password = user, password
	if err := jr.markCopySent(); err != nil {
		return err
	}
	return jr.runAgentJob(ctx, jr.target(), cmd, p, res)
}

// logDumpGrantWarning logs the master agent's createDumpUser warning
// (I1, R-192, ruling R90). A warning of the agent's RELOAD shape
// (dumpWarnHead) gets panel words only: P73 with the panel's own
// FLUSH_TABLES statement for the master's stored account when the warning
// names that account, P72 when the panel will not quote it, P74 for
// anything else. Any other warning takes the path of every agent warning
// (logf: labelled, one line, quoted values censored, bounded).
func (jr *jobRun) logDumpGrantWarning(warning string) {
	if !strings.HasPrefix(warning, dumpWarnHead) {
		jr.logf("warn", agentLogPrefix+"%s", warning)
		return
	}
	line := textDumpReload + " " + textDumpUnmatched
	inv, err := jr.r.d.Store.GetInventory(jr.master())
	if err == nil && inv.Account != "" && dumpWarnFor(inv.Account).MatchString(warning) {
		if stmt, ok := grants.FlushTablesStatement(inv.Account); ok {
			line = fmt.Sprintf(textDumpGrant, stmt)
		} else {
			line = textDumpReload + " " + grants.TextUnquotableAccount("master", "server master",
				grants.Advice{Grantable: []string{"FLUSH_TABLES"}})
		}
	}
	jr.logLine("warn", line)
}

// lookupIP resolves a host name; tests replace it.
var lookupIP = net.DefaultResolver.LookupIP

// dumpAccountHost is the address of a server at host, as promote_sentbox.go
// compares it: one IP address. A name (the panel host's --public-host) is resolved to the
// address the panel sees for it, an IPv4 one first.
func dumpAccountHost(ctx context.Context, host string) (string, error) {
	if host == "" {
		return "", errors.New("alamat server tujuan belum diketahui")
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.String(), nil
	}
	ips, err := lookupIP(ctx, "ip", host)
	if err != nil || len(ips) == 0 {
		return "", fmt.Errorf("alamat server tujuan %s tidak bisa diterjemahkan ke alamat IP untuk akun dump: %v", host, err)
	}
	for _, ip := range ips {
		if ip.To4() != nil {
			return ip.String(), nil
		}
	}
	return ips[0].String(), nil
}

// dumpAccountMaxAge is how old a dbpanel_dump_* account's password on the
// master must be before a new dump sweeps the account (spec 5.6): one that
// old was left by an attempt whose drop failed and that was abandoned.
// Dropping an account does not end a session already logged in with it.
const dumpAccountMaxAge = 24 * time.Hour

// sweepDumpAccounts drops leftover dump accounts on the master
// (mysql.sweepDumpUsers). It runs at the start of "Siapkan replika"
// (create_replica, resync_replica, whatever the copy method) and of
// add_databases' first step. Best effort: a failure is only logged.
func (jr *jobRun) sweepDumpAccounts(ctx context.Context) {
	var res proto.SweepDumpUsersResult
	if err := jr.call(ctx, jr.master(), "mysql.sweepDumpUsers",
		proto.SweepDumpUsersParams{OlderThanSec: int64(dumpAccountMaxAge / time.Second)}, &res); err != nil {
		jr.r.log.Warn("sweep leftover dump accounts", "job", jr.job.ID, "err", logErr(err))
		return
	}
	if len(res.Dropped) > 0 {
		jr.r.log.Info("leftover dump accounts dropped", "job", jr.job.ID, "accounts", res.Dropped)
	}
}

// dropDumpAccount drops the temporary copy account the job holds on the
// master, if any (best effort: a failure is logged, kept for the next
// attempt or Cancel, and returned). It runs whatever ctx's state, with its
// own bound.
func (jr *jobRun) dropDumpAccount(ctx context.Context) error {
	if jr.st.DumpUser == "" {
		return nil
	}
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cancelTimeout)
	defer cancel()
	user, host := jr.st.DumpUser, jr.st.DumpHost
	if err := jr.r.d.Hub.Call(dctx, jr.st.MasterServerID, "mysql.dropUser",
		proto.DropUserParams{User: user, FromHost: host}, nil); err != nil {
		jr.r.log.Warn("drop dump account", "job", jr.job.ID, "user", user, "err", logErr(err))
		if errors.Is(err, proto.ErrOffline) {
			// Most likely the account was never created: the master was
			// already unreachable for createDumpUser.
			jr.logf("warn", "Master %s tidak terhubung, jadi akun %s sementara %s@%s (mungkin belum sempat dibuat) "+
				"belum bisa dihapus. Dicoba lagi pada percobaan berikutnya; akun %s tertinggal yang lebih tua dari "+
				"24 jam juga disapu saat replika berikutnya dari master ini disiapkan.", jr.serverName(jr.st.MasterServerID),
				copyKind(user), user, host, copyKind(user))
			return err
		}
		jr.logf("warn", "Akun %s sementara %s@%s belum bisa dihapus dari master: %v. Dicoba lagi pada percobaan "+
			"berikutnya; bila pekerjaan ini ditinggalkan, hapus manual: DROP USER '%s'@'%s';", copyKind(user), user, host, err, user, host)
		return err
	}
	jr.st.DumpUser, jr.st.DumpHost = "", ""
	jr.save()
	jr.logf("info", "Akun %s sementara %s@%s dihapus dari master.", copyKind(user), user, host)
	return nil
}

// markCopySent records, before the copy command of a rebuild of an old
// master is sent, that it is being sent (CopySent, H-1d): a lost answer
// then counts as a copy that may have begun. When that cannot be stored,
// the step fails here, before the command is sent (N-H1): a copy the
// panel has no record of would let it call the old data still there.
func (jr *jobRun) markCopySent() error {
	if !jr.st.RebuildOldMaster || jr.st.CopySent {
		return nil
	}
	jr.st.CopySent = true
	if err := jr.saveState(); err != nil {
		jr.st.CopySent = false // not sent: the step ends here
		return err
	}
	return nil
}
