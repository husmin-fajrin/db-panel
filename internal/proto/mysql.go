package proto

import "time"

// DatabaseInfo describes one MySQL database found on a server.
type DatabaseInfo struct {
	Name    string   `json:"name"`
	Bytes   uint64   `json:"bytes"`
	Tables  int      `json:"tables"`
	Engines []string `json:"engines,omitempty"`
}

// ConnectParams is the MySQL admin account the agent uses. Port 0 with Host
// "" or "localhost" means the local socket.
type ConnectParams struct {
	User     string `json:"user"`
	Password string `json:"password"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	// ConsentRequired asks the agent not to store an account whose server
	// runs an untested version unless AcceptUntested is set and
	// AcceptedVersion names that release; the answer then has NotSaved.
	// An older agent ignores the three fields.
	ConsentRequired bool   `json:"consent_required,omitempty"`
	AcceptUntested  bool   `json:"accept_untested,omitempty"`
	AcceptedVersion string `json:"accepted_version,omitempty"`
}

// ConnectResult is the answer to mysql.connect and mysql.inventory.
type ConnectResult struct {
	Status        MySQLStatus    `json:"status"`
	Databases     []DatabaseInfo `json:"databases"`      // without mysql, sys, information_schema, performance_schema
	MissingGrants []string       `json:"missing_grants"` // GRANT statements for what the account lacks; empty = enough
	Account       string         `json:"account"`        // the effective 'user'@'host' (CURRENT_USER())
	// NotSaved: the account was not stored for lack of consent
	// (ConnectParams.ConsentRequired).
	NotSaved bool `json:"not_saved,omitempty"`
}

// MySQLStatus is a snapshot of a MySQL server's replication-relevant state.
type MySQLStatus struct {
	Version           string         `json:"version"`
	Series            string         `json:"series"` // "8.0", "9.7", otherwise "<major>.<minor>"; "" when the version is unsupported
	ServerID          uint32         `json:"server_id"`
	ServerUUID        string         `json:"server_uuid"`
	LogBin            bool           `json:"log_bin"`
	GTIDMode          string         `json:"gtid_mode"`
	EnforceGTID       bool           `json:"enforce_gtid"`
	BinlogFormat      string         `json:"binlog_format"`
	ReadOnly          bool           `json:"read_only"`
	SuperReadOnly     bool           `json:"super_read_only"`
	GTIDExecuted      string         `json:"gtid_executed"`
	DataDir           string         `json:"data_dir"`
	Socket            string         `json:"socket"`
	Port              int            `json:"port"`
	BindAddress       string         `json:"bind_address"`
	Replica           *ReplicaStatus `json:"replica,omitempty"` // nil when the server is not a replica
	UptimeSec         int64          `json:"uptime_sec"`
	ThreadsRunning    int            `json:"threads_running"`
	BinlogDumpThreads int            `json:"binlog_dump_threads"` // replicas currently reading this server's binlog
	// TLSAvailable: the server accepts encrypted connections (have_ssl, or
	// tls_version with a loaded certificate where have_ssl is gone).
	TLSAvailable bool `json:"tls_available"`
	// LowerCaseTableNames is @@lower_case_table_names; it is fixed when the
	// data directory is initialised and must match between master and
	// replica.
	LowerCaseTableNames int `json:"lower_case_table_names"`
	// CloneState and CloneError are performance_schema.clone_status of the
	// last CLONE into this server ("" when none ran or the plugin is off).
	CloneState string `json:"clone_state,omitempty"`
	CloneError string `json:"clone_error,omitempty"`
	// PromoteRequest: this agent has read a mysql.promote request whose job
	// has not ended (true), or none (false); nil from an agent before this field.
	PromoteRequest *bool `json:"promote_request,omitempty"`
	// HeldSince: replication on this replica is held after a promote that
	// did not finish, since this time (unix seconds); 0 = not held, or the
	// hold record could not be read, and from an agent before this field.
	HeldSince int64 `json:"held_since,omitempty"`
	// PromoteOldSource: host:port of the old master in the promoting marker
	// on file; "" when there is none or it cannot be read.
	PromoteOldSource string `json:"promote_old_source,omitempty"`
	// OpenNeedsRoot: why this server may not be made a master or opened for
	// writes without root (spec 5.5): nil from an agent before this field;
	// "" when there is no evidence of a former replica; else the text the
	// agent itself would print, cut to 650 bytes.
	OpenNeedsRoot *string `json:"open_needs_root,omitempty"`
	// OpenNeedsRootKind: "replica", "channel", "claimed", "unreadable",
	// "old_master" or "unclear" (a record that does not say which)
	// ("" when OpenNeedsRoot is "").
	OpenNeedsRootKind string `json:"open_needs_root_kind,omitempty"`
	// OpenProved: whether this agent can prove the promotion from
	// PromoteOldSource opened this server (Promoting.Opened, or a marker
	// younger than an hour; also true once this server is pinned master by
	// a promotion from that old master). nil: not reported.
	OpenProved *bool `json:"open_proved,omitempty"`
	// PromoteLockStanding: whether a promote lock file stands on this
	// server (a candidate's or lock-master's), read BEFORE the flags in the
	// same call. nil: not reported (0.2.0), or the file cannot be read; the
	// panel counts nil as standing.
	PromoteLockStanding *bool `json:"promote_lock_standing,omitempty"`
	// PromoteLockClaimed: whether the lock file under the claim rule says the
	// master no longer holds its lease (a candidate claimed it, the lease
	// session was lost, or the agent restarted). nil: no candidate lock with
	// ClaimRule, or not reported (an older agent).
	PromoteLockClaimed *bool `json:"promote_lock_claimed,omitempty"`
	// PromoteLockClaimedWhy is set with PromoteLockClaimed true: how and when
	// it happened, the second %s of the agent's P400 ("diklaim sambungan <id>
	// <akun> pada <waktu>", "sesi sewa terputus pada <waktu>" or "agent
	// menyala ulang pada <waktu>").
	PromoteLockClaimedWhy string `json:"promote_lock_claimed_why,omitempty"`
	// PutBackPending is P425 or P425a while super_read_only is not back
	// after a lift; "" once it is, and from an agent before this field.
	PutBackPending string `json:"put_back_pending,omitempty"`
	// LiftEscalated is the last P427 (a backup lock holder killed while a
	// put-back waited); "" when none.
	LiftEscalated string `json:"lift_escalated,omitempty"`
	// PromoteMarkerLeft is P418 while a promote lock marker of the -u form
	// stands with no lock file of its nonce on a writable master, and P418a
	// while it stands on a read-only one; "" when none stands, and from an
	// agent before this field.
	PromoteMarkerLeft string `json:"promote_marker_left,omitempty"`
	// BackupLock is who holds the MySQL backup lock (LOCK INSTANCE FOR
	// BACKUP) on this server. nil: not reported (an older agent); a newer
	// agent always sends it.
	BackupLock *BackupLock `json:"backup_lock,omitempty"`
	// VersionTested says whether this is an Oracle MySQL of a tested series;
	// nil from an agent that does not report it. Read it through Tested.
	VersionTested *bool `json:"version_tested,omitempty"`
	// VersionFork: not Oracle's MySQL (the preflight refuses it). false also
	// from an agent that does not report it.
	VersionFork bool `json:"version_fork,omitempty"`
}

// Tested reports whether the server is known to run a tested version;
// unknown is not tested.
func (s MySQLStatus) Tested() bool { return s.VersionTested != nil && *s.VersionTested }

// BackupLock is MySQLStatus.BackupLock. Unread or Unseen not empty means
// the lock could not be checked (never "none"): the other fields say nothing
// then.
type BackupLock struct {
	Held      bool   `json:"held,omitempty"`
	SessionID uint64 `json:"session_id,omitempty"`
	// Account is the holder's user@host; "" when it could not be read.
	Account string `json:"account,omitempty"`
	// Unread says why a read failed, in words for people: asked again it
	// may answer.
	Unread string `json:"unread,omitempty"`
	// Unseen says why the server cannot show the lock at all (it does not
	// record metadata locks).
	Unseen string `json:"unseen,omitempty"`
}

// ReplicaStatus is the default channel's row of SHOW REPLICA STATUS.
type ReplicaStatus struct {
	IORunning     string   `json:"io_running"`  // Yes | No | Connecting
	SQLRunning    string   `json:"sql_running"` // Yes | No
	SourceHost    string   `json:"source_host"`
	SourcePort    int      `json:"source_port"`
	LastIOError   string   `json:"last_io_error"`
	LastSQLError  string   `json:"last_sql_error"`
	LastIOErrno   int      `json:"last_io_errno"`
	LastSQLErrno  int      `json:"last_sql_errno"`
	SecondsBehind *int64   `json:"seconds_behind"` // nil when unknown (threads stopped)
	RetrievedGTID string   `json:"retrieved_gtid"`
	ExecutedGTID  string   `json:"executed_gtid"`
	Filters       []string `json:"filters"` // REPLICATE_WILD_DO_TABLE rules, e.g. "db.%"
	// SSLVerifyServerCert: the source is configured with
	// SOURCE_SSL_VERIFY_SERVER_CERT=1, so a connected receiver (IORunning
	// Yes) verified the master's certificate. False from agents before it.
	SSLVerifyServerCert bool `json:"ssl_verify_server_cert,omitempty"`
	// HoldReleased: in mysql.startReplica's answer only, this start
	// released the hold of a replica held after a promote that did not
	// finish (its proof passed); false from agents before it.
	HoldReleased bool `json:"hold_released,omitempty"`
	// Warning is set in the answer of mysql.configureReplication,
	// mysql.startReplica and mysql.startUntil when the agent locked this
	// server read-only itself before the command (P431, spec 5.2a); an
	// agent without the load rule never sets it.
	Warning string `json:"warning,omitempty"`
}

// PreflightParams are the parameters of mysql.preflight.
type PreflightParams struct {
	Role           string   `json:"role"`             // "master" | "replica"
	PeerHost       string   `json:"peer_host"`        // replica: the master's address as seen from this server
	PeerPort       int      `json:"peer_port"`        // replica: the master's MySQL port
	PeerVersion    string   `json:"peer_version"`     // replica: the master's @@version
	PeerServerUUID string   `json:"peer_server_uuid"` // replica: the master's @@server_uuid; the target must differ
	PeerDataBytes  uint64   `json:"peer_data_bytes"`  // replica: size of the master's selected databases
	PeerDatabases  []string `json:"peer_databases"`   // replica: every user database on the master
	ReplUser       string   `json:"repl_user"`        // master: the replication user the panel uses
	Databases      []string `json:"databases"`        // databases to replicate; empty = all
	ConfirmWipe    bool     `json:"confirm_wipe"`     // replica: the user agreed to drop leftover databases
	// PeerLowerCaseTableNames is the master's lower_case_table_names
	// (replica); nil when unknown.
	PeerLowerCaseTableNames *int `json:"peer_lower_case_table_names,omitempty"`
	// Resync (replica) marks the target as a registered replica of this
	// master being synced again. The target's databases named in WipeList,
	// which the user agreed to drop, are then neither leftovers nor foreign,
	// CLONE may be chosen when every target database is on the list, and
	// ReclaimBytes (the replica's current data size) counts as free space
	// in the disk check. Without Resync, WipeList and ReclaimBytes change
	// no check (WipeList's names are still validated).
	Resync       bool     `json:"resync"`
	WipeList     []string `json:"wipe_list"`
	ReclaimBytes uint64   `json:"reclaim_bytes"`
}

// Preflight check statuses, from least to most severe: ok, warn,
// needs_confirm, needs_restart, fail.
const (
	CheckOK           = "ok"
	CheckWarn         = "warn"
	CheckFail         = "fail"
	CheckNeedsRestart = "needs_restart"
	CheckNeedsConfirm = "needs_confirm"
)

// Check is one preflight finding. FixSQL are statements that would fix it
// online; FixConfig is option-file content ([mysqld] lines) that fixes it
// after a restart.
type Check struct {
	ID        string   `json:"id"`
	Status    string   `json:"status"`
	Title     string   `json:"title"`
	Detail    string   `json:"detail"`
	FixSQL    []string `json:"fix_sql,omitempty"`
	FixConfig string   `json:"fix_config,omitempty"`
}

// PreflightResult is the answer to mysql.preflight.
type PreflightResult struct {
	Status    MySQLStatus `json:"status"`
	Checks    []Check     `json:"checks"`
	DataBytes uint64      `json:"data_bytes"` // master: size of the selected databases
	Worst     string      `json:"worst"`      // the most severe Check.Status; ok when there are none
	Method    string      `json:"method"`     // replica: "clone" | "dump"; "" for a master
	// ServedCertCheck: this agent knows mysql.tlsInstall with check_only, so
	// the panel can have it prove the served certificate. Siapkan master
	// refuses an agent without it.
	ServedCertCheck bool `json:"served_cert_check,omitempty"`
	// ClientCertRefusal (a master preflight) is the agent's sentence naming
	// the accounts that would make mysql.tlsInstall refuse; "" when an
	// install would be accepted.
	ClientCertRefusal string `json:"client_cert_refusal,omitempty"`
	// LegacyAccounts (a master preflight) are the rows of the shared
	// replication account of an older dbpanel, ready-quoted
	// ('dbpanel_repl'@'%'). Siapkan master stops on any.
	LegacyAccounts []string `json:"legacy_accounts,omitempty"`
}

// ConfigureParams are the parameters of mysql.configure.
type ConfigureParams struct {
	Role        string `json:"role"`         // "master" | "replica"
	ServerID    uint32 `json:"server_id"`    // 0 = keep a non-default server_id, else pick a random one
	EnableClone bool   `json:"enable_clone"` // install the clone plugin when it is not active
	GTID        bool   `json:"gtid"`         // raise enforce_gtid_consistency and gtid_mode to ON online
}

// ConfigureResult is the answer to mysql.configure.
type ConfigureResult struct {
	Applied        []string `json:"applied"`         // online changes made, e.g. "gtid_mode=ON_PERMISSIVE"
	NeedsRestart   bool     `json:"needs_restart"`   // the written config takes full effect only after a restart
	RestartReasons []string `json:"restart_reasons"` // why, for the UI
	ConfigPath     string   `json:"config_path"`     // the option file written
	ServerID       uint32   `json:"server_id"`       // the server_id in effect and in the config
}

// EnsureCheckAccountParams are the parameters of mysql.ensureCheckAccount:
// the check login's password. Its name (dbpanel_cek@'%'), TLS rule and
// (absent) privileges are the agent's alone.
type EnsureCheckAccountParams struct {
	Password string `json:"password"`
}

// EnsureCheckAccountResult is the answer to mysql.ensureCheckAccount.
type EnsureCheckAccountResult struct {
	Created bool `json:"created"` // this command made the account
	// LoginOK: Password logs in to it on this server. With CapturedBy set
	// the login from the server itself could not be tried, and LoginOK is
	// read from the stored hash (or true for a login just made).
	LoginOK bool `json:"login_ok"`
	// CapturedBy is another account row, ready-quoted, that takes the
	// server's own connections under this name (''@'localhost').
	CapturedBy string `json:"captured_by,omitempty"`
	// NoTLS: the server offers no TLS yet, so the login was not tried.
	NoTLS bool `json:"no_tls,omitempty"`
	// NativePlugin: the login's row at '%' uses mysql_native_password, which
	// MySQL 9 does not have. PluginMissing: this server refused the login
	// because it has not got the plugin.
	NativePlugin  bool `json:"native_plugin,omitempty"`
	PluginMissing bool `json:"plugin_missing,omitempty"`
	// PluginRefused: the login was refused because the server lacks the
	// plugin of the account it matched, which is not this login's row, and
	// the password of this login's row could not be proven either.
	PluginRefused bool `json:"plugin_refused,omitempty"`
}

// DumpUserParams are the parameters of mysql.createDumpUser: the temporary
// account a replica copies this master with. Purpose "" is a dump (name
// dbpanel_dump_<8 hex>), "clone" the CLONE donor account
// (dbpanel_klon_<8 hex>). RequireSSL must be true and FromHost the
// replica's one non-loopback IP address.
type DumpUserParams struct {
	User       string `json:"user"`
	Password   string `json:"password"`
	FromHost   string `json:"from_host"`
	RequireSSL bool   `json:"require_ssl"`
	Purpose    string `json:"purpose,omitempty"`
}

// DumpUserResult is the answer to mysql.createDumpUser. Warning is set
// when the account got RELOAD instead of FLUSH_TABLES because the admin
// account cannot grant FLUSH_TABLES; it names the GRANT that fixes it. An
// agent older than this field answers null.
type DumpUserResult struct {
	Warning string `json:"warning,omitempty"`
}

// DropUserParams are the parameters of mysql.dropUser. The name must start
// with "dbpanel_".
type DropUserParams struct {
	User     string `json:"user"`
	FromHost string `json:"from_host"`
}

// SweepDumpUsersParams are the parameters of mysql.sweepDumpUsers: drop the
// per-job dump and CLONE accounts (dbpanel_dump_*, dbpanel_klon_*) whose
// password is older than OlderThanSec seconds (at least 60).
type SweepDumpUsersParams struct {
	OlderThanSec int64 `json:"older_than_sec"`
}

// SweepDumpUsersResult is the answer to mysql.sweepDumpUsers: the accounts
// dropped, as 'user'@'host'.
type SweepDumpUsersResult struct {
	Dropped []string `json:"dropped"`
}

// ReadOnlyParams are the parameters of mysql.setReadOnly.
type ReadOnlyParams struct {
	On bool `json:"on"`
}

// ReadOnlyResult is the answer to mysql.setReadOnly when it has something
// to say; without a warning the answer carries no result, as before.
type ReadOnlyResult struct {
	// Warning is set when "on" held the server (a promote record on a
	// replica) and skip_replica_start could not be stored.
	Warning string `json:"warning,omitempty"`
}

// RestartResult is the answer to mysql.restart.
type RestartResult struct {
	TookMs int64 `json:"took_ms"`
	// Warning is set when the agent locked this server read-only itself
	// before the restart (P431, spec 5.2b) or after it came up writable
	// (P433); an agent without the rule never sets it.
	Warning string `json:"warning,omitempty"`
}

// WarningResult is the answer of mysql.resetReplica and mysql.releaseRole
// when the agent locked this server read-only itself first (P431, spec
// 5.2b). Without a warning the answer is empty, as before.
type WarningResult struct {
	Warning string `json:"warning,omitempty"`
}

// SnapshotParams are the parameters of mysql.cloneFrom and mysql.dumpFrom:
// the master to copy from, as seen from this server, and the account to
// copy with.
type SnapshotParams struct {
	Host          string   `json:"host"`
	Port          int      `json:"port"`
	User          string   `json:"user"`
	Password      string   `json:"password"`
	Databases     []string `json:"databases"`      // dump only; empty = every database
	EstimateBytes uint64   `json:"estimate_bytes"` // expected size, for progress
	DropExisting  bool     `json:"drop_existing"`  // refused by mysql.dumpFrom; the panel drops with mysql.dropDatabases
	SSL           bool     `json:"ssl"`            // the master offers TLS: the copy must be encrypted
	// VerifyIdentity: the master's certificate must chain to the CA file
	// SSLCA (a path on this server, normally <datadir>/dbpanel-tls/mysql-ca.crt)
	// and name Host. It implies SSL. CLONE checks the chain only (see
	// mysql.cloneFrom).
	SSLCA          string `json:"ssl_ca,omitempty"`
	VerifyIdentity bool   `json:"verify_identity,omitempty"`
	// CheckPassword is the password of the check login dbpanel_cek, sent for
	// a first copy of some databases only (dump): the replica filters the
	// master's account statements out, so the agent makes the login itself.
	CheckPassword string `json:"check_password,omitempty"`
}

// SnapshotResult is the job.done result of mysql.cloneFrom and mysql.dumpFrom.
type SnapshotResult struct {
	Method string `json:"method"` // "clone" | "dump"
	Bytes  uint64 `json:"bytes"`  // data cloned, or dump bytes loaded
	// GTIDExecuted is the master's GTID set at the snapshot. Clone and a
	// dump in ON mode: this server's @@gtid_executed afterwards (the same
	// set). A dump into a replica that keeps its own history (COMMENTED
	// mode): the set from the dump's header, which this server's
	// gtid_executed does not include yet.
	GTIDExecuted string `json:"gtid_executed"`
	TookMs       int64  `json:"took_ms"`
	// AdminReplaced: the copy brought the master's accounts (CLONE, or a
	// dump of every database) and the stored admin account no longer logs
	// in. The data is in place; the clone_status check (CLONE) and the
	// GTID set are left to the panel once the account is reconnected, and
	// GTIDExecuted may be empty.
	AdminReplaced bool `json:"admin_replaced,omitempty"`
	// Warning is set when the agent locked this server read-only itself
	// before the copy (P431, spec 5.2a); an agent without the load rule
	// never sets it.
	Warning string `json:"warning,omitempty"`
}

// ReplicationSourceParams are the parameters of mysql.configureReplication:
// the master as seen from this server, the replication account, and the
// databases to replicate.
type ReplicationSourceParams struct {
	Host      string   `json:"host"`
	Port      int      `json:"port"`
	User      string   `json:"user"`
	Password  string   `json:"password"`
	SSL       bool     `json:"ssl"`       // connect to the master over SSL
	Databases []string `json:"databases"` // filter; empty = every database
	// VerifyServerCert: the master's certificate must chain to the CA file
	// SSLCA (a path on this server, normally <datadir>/dbpanel-tls/mysql-ca.crt)
	// and name Host. It needs SSL and SSLCA.
	SSLCA            string `json:"ssl_ca,omitempty"`
	VerifyServerCert bool   `json:"verify_server_cert,omitempty"`
}

// ReplicationFilterParams are the parameters of mysql.setReplicationFilter.
type ReplicationFilterParams struct {
	Databases []string `json:"databases"` // empty = every database
}

// DropDatabasesParams are the parameters of mysql.dropDatabases.
type DropDatabasesParams struct {
	Databases []string `json:"databases"`
}

// DropDatabasesResult is the answer to mysql.dropDatabases.
type DropDatabasesResult struct {
	Dropped []string `json:"dropped"` // the databases that existed and were dropped
}

// WaitSyncedParams are the parameters of mysql.waitSynced.
type WaitSyncedParams struct {
	GTIDSet    string `json:"gtid_set"` // usually the master's gtid_executed
	TimeoutSec int    `json:"timeout_sec"`
}

// WaitSyncedResult is the answer to mysql.waitSynced.
type WaitSyncedResult struct {
	Synced   bool          `json:"synced"`   // GTIDSet is executed on this server
	Executed string        `json:"executed"` // this server's @@gtid_executed, as MySQL returns it
	Status   ReplicaStatus `json:"status"`   // zero when no replication source is configured
}

// StartReplicaParams are the parameters of mysql.startReplica (absent
// from a 0.2.0 panel).
type StartReplicaParams struct {
	// Source is the master's account for the hold's proof; nil when the
	// panel sends none.
	Source *PeerCred `json:"source,omitempty"`
}

// StartUntilParams are the parameters of mysql.startUntil.
type StartUntilParams struct {
	GTIDSet    string `json:"gtid_set"` // the applier stops after these transactions
	TimeoutSec int    `json:"timeout_sec"`
}

// InstallParams are the parameters of mysql.install.
type InstallParams struct {
	Series string `json:"series"` // "8.0" | "8.4" | "9.7"; older panels send "9"
	// ExactVersion is the version the panel expects; a different one is
	// only a warning in the job log.
	ExactVersion string `json:"exact_version,omitempty"`
}

// InstallResult is the job.done result of mysql.install.
type InstallResult struct {
	Version string `json:"version"` // @@version of the installed server
	Source  string `json:"source"`  // "distro" | "mysql-repo"
}

// TLSRequestResult is the answer to mysql.tlsRequest: a CSR for the new
// key the agent keeps in <datadir>/dbpanel-tls/server.key.new. Only the
// public key counts; the panel sets the subject and the names.
type TLSRequestResult struct {
	CSRPEM   string `json:"csr_pem"`
	Hostname string `json:"hostname"`
}

// TLSInstallParams are the parameters of mysql.tlsInstall: the server
// certificate the panel signed for the requested key, its CA, and the name
// a fresh connection checks the certificate against (the server's address
// in the panel).
type TLSInstallParams struct {
	CertPEM    string `json:"cert_pem"`
	CAPEM      string `json:"ca_pem"`
	VerifyHost string `json:"verify_host"`
	// CheckOnly: nothing is written and CertPEM and CAPEM are not read; the
	// answer's Serial and NotAfter are those MySQL serves now, proved against
	// the agent's installed files.
	CheckOnly bool `json:"check_only,omitempty"`
}

// PhraseOldCertNotBack is in the failure of a mysql.tlsInstall whose
// rollback to the previous certificate failed too, and
// PhraseClientCertAccounts in its refusal of a server whose accounts log in
// with client certificates. PhraseNewCertKept is in the failure of an install
// after which MySQL stays on the new certificate (it will not load the previous
// one), and PhraseNewCertUnsaved when that is not persisted either.
const (
	PhraseOldCertNotBack     = "pengembalian ke sertifikat lama juga gagal"
	PhraseClientCertAccounts = "memakai sertifikat klien yang diperiksa MySQL"
	PhraseNewCertKept        = "MySQL tetap memakai sertifikat baru"
	PhraseNewCertUnsaved     = "memulai ulang MySQL sebelum pemasangan berhasil bisa membuatnya memakai sertifikat lama lagi"
	// PhraseCertSaveUnknown: whether the certificate settings are saved
	// could not be read.
	PhraseCertSaveUnknown = "apa yang terjadi bila MySQL dimulai ulang belum diketahui"
	// PhraseMySQLUnasked: MySQL did not answer the agent's questions about
	// the certificate (it may be stopped, hung, full or refusing the login).
	PhraseMySQLUnasked = "agent tidak berhasil bertanya ke MySQL"
)

// TLSInstallResult is the answer to mysql.tlsInstall.
type TLSInstallResult struct {
	Serial   string    `json:"serial"` // 32 lowercase hex digits, as the panel's CA prints it
	NotAfter time.Time `json:"not_after"`
	Reloaded bool      `json:"reloaded"` // MySQL serves the certificate now (ALTER INSTANCE RELOAD TLS)
}

// TLSTrustParams are the parameters of mysql.tlsTrust: the CA a replica
// verifies its source's certificate with.
type TLSTrustParams struct {
	CAPEM string `json:"ca_pem"`
}

// TLSTrustResult is the answer to mysql.tlsTrust: where the CA file is,
// for SSLCA.
type TLSTrustResult struct {
	CAPath string `json:"ca_path"`
}

// PeerCred is how an agent logs in to another MySQL server of the
// topology (the replication account) to read its globals during a
// promotion. The agent never stores it.
type PeerCred struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	User     string `json:"user"`
	Password string `json:"password"`
	// SSLCA, with Verify, is the CA file the server's certificate is
	// verified against (chain and host name); without Verify the
	// connection uses TLS when the server offers it, unverified.
	SSLCA  string `json:"ssl_ca,omitempty"`
	Verify bool   `json:"verify,omitempty"`
	// ServerName, set by the agent only (never sent), is the name the
	// certificate is verified against when Host is an address the agent
	// resolved that name to; "" means Host.
	ServerName string `json:"-"`
}

// LockForPromoteParams are the parameters of mysql.lockForPromote: the
// replica about to be promoted and how long the lock lasts before the
// agent's guard checks on it (60 to 3600 seconds).
type LockForPromoteParams struct {
	Candidate  PeerCred `json:"candidate"`
	TimeoutSec int      `json:"timeout_sec"`
}

// LockForPromoteResult is the answer to mysql.lockForPromote: when the
// master was locked, the lock's deadline, and the master's identity and
// final gtid_executed.
type LockForPromoteResult struct {
	LockedAt     time.Time `json:"locked_at"`
	Deadline     time.Time `json:"deadline"`
	ServerUUID   string    `json:"server_uuid"`
	GTIDExecuted string    `json:"gtid_executed"`
	// Unanswered are the replicas (host:port) that did not answer when the
	// lock was set; the master reads them again before it opens itself.
	Unanswered []string `json:"unanswered,omitempty"`
}

// RecordReplicasResult is the answer to mysql.recordReplicas (which takes
// no parameters): how many replica hosts and ports this master's agent
// observed locally.
type RecordReplicasResult struct {
	Hosts int `json:"hosts"`
	Ports int `json:"ports"`
}

// UnlockPromoteParams are the parameters of mysql.unlockPromote: the
// lock's candidate, which must still be a replica.
//
// CandidateGTID, when the field is sent, is the candidate's gtid_executed
// the administrator approved (read from a held candidate, mysql.holdCandidate):
// the master is opened beside a candidate holding transactions of its own
// only while the candidate's set is exactly this one. Sent empty it is a
// parameter error, never "no field".
type UnlockPromoteParams struct {
	Candidate     PeerCred `json:"candidate"`
	CandidateGTID string   `json:"candidate_gtid,omitempty"`
}

// HoldCandidateResult is the answer of mysql.holdCandidate (no
// parameters): the candidate after it was held, the flags and the GTID
// set read on the session that held its open sign, and when the hold
// record began (unix seconds; kept when the server was held already).
type HoldCandidateResult struct {
	ReadOnly      bool   `json:"read_only"`
	SuperReadOnly bool   `json:"super_read_only"`
	GTIDExecuted  string `json:"gtid_executed"`
	HeldSince     int64  `json:"held_since"`
	// Warning is set when the server is held but skip_replica_start could
	// not be stored (an agent without this field never sets it).
	Warning string `json:"warning,omitempty"`
}

// Promotion modes of mysql.promote.
const (
	// PromotePlanned: the old master answers and is locked read-only.
	PromotePlanned = "planned"
	// PromoteEmergency: the old master is down.
	PromoteEmergency = "emergency"
)

// PromoteLockGrace is how long a master's promote lock guard waits, after
// reading the candidate read-only at or past the lock's deadline, before
// reading it again and opening the master. The panel adds it to the
// deadline when it decides whether the lock may still be held.
const PromoteLockGrace = 60 * time.Second

// PromoteParams are the parameters of mysql.promote, run on the replica
// being promoted: the mode, the master it follows (OldSource, which must
// be its pinned source), the deadline of the old master's promote lock
// (planned; nil when unknown) and the replication account this server
// keeps for its own replicas.
type PromoteParams struct {
	Mode         string     `json:"mode"`
	OldSource    PeerCred   `json:"old_source"`
	LockDeadline *time.Time `json:"lock_deadline,omitempty"`
	// LockRemainingSec is how many seconds were left until LockDeadline
	// when the panel sent the request (its clock). The agent measures the
	// lock's margin with it on its own clock; LockDeadline is only logged.
	LockRemainingSec *int   `json:"lock_remaining_sec,omitempty"`
	ReplUser         string `json:"repl_user"`
	ReplPassword     string `json:"repl_password"`
	// NotBefore is when the panel's promotion started. A server already
	// pinned master by a promotion from OldSource recorded at or after it
	// answers with that promotion (Resumed) instead of refusing, so a
	// retry after the agent's own job or resume marker is gone still
	// completes. Zero: never.
	NotBefore time.Time `json:"not_before,omitzero"`
}

// PromoteResult is the result of the mysql.promote job: this server's
// gtid_executed and server_uuid as the new master, how many relay log
// transactions it applied before opening writes (and which it gave up
// on), and whether it resumed a
// promotion that had already opened writes.
type PromoteResult struct {
	GTIDExecuted string `json:"gtid_executed"`
	ServerUUID   string `json:"server_uuid"`
	Applied      int    `json:"applied"`
	// Unapplied are the incomplete transactions of the relay log given
	// up on (a master that died sending one); "" when none.
	Unapplied string `json:"unapplied,omitempty"`
	Resumed   bool   `json:"resumed"`
	// Mode is the promotion's mode as recorded: on a resume, the mode of
	// the run that opened writes (its marker), whatever was asked.
	Mode string `json:"mode"`
}

// QuarantineParams are the parameters of mysql.quarantine, run on the old
// master after a promotion: the new master, which must be writable and
// hold this server's transactions.
type QuarantineParams struct {
	NewMaster PeerCred `json:"new_master"`
	// PromotionID names the promotion that made this server the old master;
	// the agent records it (QuarantineResult.Recorded) and reports it back
	// (HealthSnapshot.QuarantinePromotion). "" from a panel before it.
	PromotionID string `json:"promotion_id,omitempty"`
	// Automatic: the panel sends this by itself, not on a click. The agent
	// then takes it only on a server pinned master with no root release on
	// record and no knowledge of PromotionID.
	Automatic bool `json:"automatic,omitempty"`
	// PromotedAgoSec is how long ago the promotion began, by the panel's
	// clock. With Automatic, a release recorded longer ago than that is from
	// before it and does not count. 0: unknown, every release counts.
	PromotedAgoSec int64 `json:"promoted_ago_sec,omitempty"`
	// HoldReleaseSec, set on a pending quarantine the operator did not ask
	// for: refuse when root released this server within that many seconds,
	// so that the record of it stays. 0: no such check.
	HoldReleaseSec int64 `json:"hold_release_sec,omitempty"`
}

// QuarantineResult is the answer to mysql.quarantine. Applied is false
// when MySQL was down: the pins are written and read-only is put on once
// MySQL answers again (monitor.quarantined then). Already is true when the
// server was quarantined before.
//
// StartLocked says whether the start lock (an init_file in the managed
// config that turns read-only on before any client can log in) will hold
// the next time MySQL starts; StartLockReason says why not, in words for
// the UI. MACConfined: mysqld runs under AppArmor or SELinux.
// OperatorInitFiles are other init_file options read before the agent's
// line, which MySQL does not run while the lock is in place; the agent
// sends at most the first 20, each cut, and cuts StartLockReason to 300
// bytes, so either may be truncated. An older agent sends none of these.
type QuarantineResult struct {
	Applied           bool     `json:"applied"`
	Already           bool     `json:"already"`
	StartLocked       bool     `json:"start_locked"`
	StartLockReason   string   `json:"start_lock_reason,omitempty"`
	MACConfined       bool     `json:"mac_confined,omitempty"`
	OperatorInitFiles []string `json:"operator_init_files,omitempty"`
	// Recorded: the agent recorded PromotionID. false from an agent before
	// the record, or when it could not be written.
	Recorded bool `json:"recorded,omitempty"`
	// GrantsNote says (Indonesian, the agent's words) that the agent's
	// stored MySQL account lacks privileges, or that they could not be
	// read; "" when nothing is lacking, no account is stored, or the agent
	// is older. The quarantine stands either way.
	GrantsNote string `json:"grants_note,omitempty"`
}

// StartLockState is the start lock of a quarantined server (or of one
// whose lock is not released yet) as the agent last checked it. Present: the agent's init_file line is in the managed
// config. Locked: the line, the file, the agent's file being the last
// init_file mysqld reads, the file readable by mysqld's user and, under
// AppArmor or SELinux, in a place mysqld's profile allows. Reason says
// why Locked is false (Indonesian, for the UI), cut to 300 bytes.
// OperatorInitFiles are other init_file options read before the agent's
// line: at most the first 20, each cut, so the list may be truncated.
type StartLockState struct {
	Present           bool     `json:"present"`
	Locked            bool     `json:"locked"`
	Reason            string   `json:"reason,omitempty"`
	MACConfined       bool     `json:"mac_confined,omitempty"`
	File              string   `json:"file,omitempty"`
	OperatorInitFiles []string `json:"operator_init_files,omitempty"`
}

// RepointParams are the parameters of mysql.repoint, run on a replica of
// a master that was replaced: the new master (a promoted replica of the
// pinned source; its account is also used to read the pinned source),
// the account the channel connects with when it is not that one (ReplUser,
// ReplPassword: the replica's own),
// whether the replication channel verifies its certificate, the CA to
// store for that when this server has none (CAPEM), and the databases to
// replicate (none = every database).
type RepointParams struct {
	NewMaster PeerCred `json:"new_master"`
	Verify    bool     `json:"verify"`
	CAPEM     string   `json:"ca_pem,omitempty"`
	Databases []string `json:"databases,omitempty"`
	// ReplUser and ReplPassword are the replica's own account for the
	// channel. Both are required: the agent refuses a repoint without them,
	// as NewMaster's account (the check login) may not replicate.
	ReplUser     string `json:"repl_user,omitempty"`
	ReplPassword string `json:"repl_password,omitempty"`
}

// RepointResult is the answer to mysql.repoint. NeedsRebuild: this
// replica holds transactions the new master lacks (Errant); its source
// pin moved to the new master, replication was left as it was, and it
// must be rebuilt from the new master. Otherwise it replicates from the
// new master and IORunning says whether its receiver connected in time
// (IOError: why not, while MySQL keeps retrying).
type RepointResult struct {
	NeedsRebuild bool   `json:"needs_rebuild"`
	Errant       string `json:"errant,omitempty"`
	IORunning    bool   `json:"io_running"`
	// SSLVerifyServerCert: the receiver connected (IORunning) with
	// SOURCE_SSL_VERIFY_SERVER_CERT=1. False from agents before it.
	SSLVerifyServerCert bool `json:"ssl_verify_server_cert,omitempty"`
	// IOError is the receiver's last error when it was still retrying
	// (network, login) at the end of the wait; "" otherwise.
	IOError string `json:"io_error,omitempty"`
}

// ProbeSourceResult is the answer to mysql.probeSource: whether a MySQL
// server answers at the pinned source (Host:Port), and why not.
type ProbeSourceResult struct {
	Reachable bool   `json:"reachable"`
	Err       string `json:"err,omitempty"`
	Host      string `json:"host"`
	Port      int    `json:"port"`
}

// BinlogTailResult is the answer to mysql.binlogTail: the GTID set this
// server executed, from MySQL when it runs (MySQLRunning) or else from its
// binary log files, and the last binary log file.
type BinlogTailResult struct {
	GTIDExecuted string `json:"gtid_executed"`
	File         string `json:"file"`
	MySQLRunning bool   `json:"mysql_running"`
}

// Events of the promote lock's guard on a master.
const (
	// EventQuarantined: the server quarantined itself under its new
	// master (QuarantinedEvent).
	EventQuarantined = "monitor.quarantined"
	// EventLockExpired: the promote lock reached its deadline
	// (LockExpiredEvent).
	EventLockExpired = "monitor.lockExpired"
)

// QuarantinedEvent is the payload of EventQuarantined.
type QuarantinedEvent struct {
	NewSource string `json:"new_source"` // host:port of the new master
}

// EventQuarantineStart: the guard of a quarantined server saw its MySQL
// start (or the agent start beside it) and reports how it came up
// (QuarantineStartEvent). An older panel ignores it.
const EventQuarantineStart = "monitor.quarantineStart"

// Results of QuarantineStartEvent; late wins over bypassed when both hold.
const (
	// QuarantineStartLate: read_only or super_read_only was off when the
	// guard first read them: the server was writable for a while.
	QuarantineStartLate = "late"
	// QuarantineStartBypassed: MySQL started after the start lock file
	// was written, but not with it (@@init_file is another file or none).
	QuarantineStartBypassed = "bypassed"
	// QuarantineStartOK: neither.
	QuarantineStartOK = "ok"
)

// QuarantineStartFailed is StartResultState.Result when MySQL failed to
// start on the lock file.
const QuarantineStartFailed = "failed"

// What a late entry that is no start of MySQL records (spec 5.2): the
// guard of a quarantined server found it writable while MySQL kept
// running, or could not check it.
const (
	// QuarantineWhileRunning: a flag was read off without a legitimate
	// lift and the guard locked the server again.
	QuarantineWhileRunning = "running"
	// QuarantineWhileUnverified: for three rounds in a row the guard could
	// not log in, read the flags, or set them again.
	QuarantineWhileUnverified = "unverified"
)

// StartResultState is the worst start of MySQL since the quarantine (spec 5.5).
type StartResultState struct {
	Result   string `json:"result"`              // late | failed | bypassed | ok
	AgeSec   int64  `json:"age_sec"`             // since the agent decided it, by the agent's clock
	InitFile string `json:"init_file,omitempty"` // @@init_file at that start; the lock file for failed
	// StartID identifies the start on file: the time the agent decided it,
	// UTC, time.RFC3339Nano. Opaque to the panel, which compares it for
	// equality only; empty from an older agent.
	StartID string `json:"start_id,omitempty"`
	// Kinds is the last start of each bad kind in this quarantine, at most
	// one per kind, in the order late, failed, bypassed. The panel
	// reconciles its start alerts to it; nil from an older agent.
	Kinds []StartKindState `json:"kinds,omitempty"`
}

// StartKindState is the last start of one bad kind (StartResultState.Kinds).
type StartKindState struct {
	Kind     string `json:"kind"`                // late | failed | bypassed
	StartID  string `json:"start_id"`            // the decided time, UTC, time.RFC3339Nano; opaque to the panel
	AgeSec   int64  `json:"age_sec"`             // since the agent decided it, by the agent's clock, >= 0
	InitFile string `json:"init_file,omitempty"` // failed: the lock file; at most 4096 bytes
	// Over: a later start ended it (MySQL came up after a failed start; a
	// start used the lock after a bypassed one). Never set for late.
	Over bool `json:"over,omitempty"`
	// While: late only, and only for an entry that is no start of MySQL:
	// QuarantineWhileRunning or QuarantineWhileUnverified. Empty for a
	// start, and from an older agent.
	While string `json:"while,omitempty"`
}

// QuarantineStartEvent is the payload of EventQuarantineStart. Bypassed:
// @@init_file is not the agent's file although that file is older than
// the running mysqld. InitFile is @@init_file as read.
type QuarantineStartEvent struct {
	Result   string `json:"result"`
	Bypassed bool   `json:"bypassed"`
	InitFile string `json:"init_file"`
	// StartID is the StartID the start has in StartResultState (also for a
	// start that is not kept there: ok, or worse one on file).
	StartID string `json:"start_id,omitempty"`
	// While: for a late result that is no start of MySQL,
	// QuarantineWhileRunning or QuarantineWhileUnverified; empty for a
	// start. An older panel ignores it.
	While string `json:"while,omitempty"`
}

// EventQuarantineStartFailed: MySQL of a quarantined server failed to
// start because it could not open the start lock file
// (QuarantineStartFailedEvent). An older panel ignores it.
const EventQuarantineStartFailed = "monitor.quarantineStartFailed"

// QuarantineStartFailedEvent is the payload of EventQuarantineStartFailed:
// the start lock file and the time of the error log line.
type QuarantineStartFailedEvent struct {
	File string    `json:"file"`
	At   time.Time `json:"at"`
	// StartID is the StartID of this start in StartResultState.
	StartID string `json:"start_id,omitempty"`
}

// LockExpiredEvent is the payload of EventLockExpired.
type LockExpiredEvent struct {
	Action    string `json:"action"`    // "unlocked" | "kept"
	Candidate string `json:"candidate"` // host:port
	Reason    string `json:"reason,omitempty"`
	// Hosts are the replicas (host:port), readable when the lock was set,
	// that the guard cannot read now: the lock stays until each reads
	// read-only again, "dbpanel agent forget-replica" drops it, or
	// "dbpanel agent unlock-master" is run. An older panel ignores it.
	Hosts []string `json:"hosts,omitempty"`
}

// ConnectionsResult is the answer to mysql.connections: the client
// connections to this server grouped by host (without port), user and
// default database, most connections first, read at TakenAt. Left out:
// the agent's own accounts (dbpanel_cek, dbpanel_r<server id>_<8 hex>,
// dbpanel_dump_<8 hex> and dbpanel_klon_<8 hex>), replicas reading the binary log, MySQL's own
// threads, the agent's own connection and the agent's tagged sessions
// (program_name=dbpanel-agent) of its admin account from this server
// itself. Everything else is counted, including sessions the agent cannot
// classify; an older panel reads Rows and ignores the other fields.
type ConnectionsResult struct {
	Rows    []ConnectionRow `json:"rows"`
	TakenAt time.Time       `json:"taken_at"`
	// Typed: the rows carry Kind (agent 5a). False from an older agent; the
	// panel then treats the list as incomplete.
	Typed bool `json:"typed"`
	// Source is what was read: "performance_schema" or "information_schema".
	Source string `json:"source,omitempty"`
	// Unreadable: neither source could be read; the reason. Rows is empty
	// and says nothing about who is connected.
	Unreadable string `json:"unreadable,omitempty"`
	// Incomplete: some threads are not recorded
	// (Performance_schema_thread_instances_lost > 0, or the counter could
	// not be read); the reason.
	Incomplete string `json:"incomplete,omitempty"`
	// LocalAdmin counts the sessions of the agent's account from this
	// server itself that the agent cannot tell from its own.
	LocalAdmin int `json:"local_admin"`
	// AgentIndistinct: performance_schema is off, so the agent's own
	// sessions cannot be told apart and every local session of its account
	// is counted.
	AgentIndistinct bool `json:"agent_indistinct,omitempty"`
}

// ConnectionRow is one group of mysql.connections: Count connections of
// User from Host with DB as default database ("" for none).
type ConnectionRow struct {
	Host  string `json:"host"`
	User  string `json:"user"`
	DB    string `json:"db"`
	Count int    `json:"count"`
	// AdminAccount: User is the account the agent logs in as, or
	// dbpanel_admin, connected from another host.
	AdminAccount bool `json:"admin_account,omitempty"`
	// Kind is the connection type: "sql", "x" (X Protocol) or "lain" (not
	// recognised).
	Kind string `json:"kind"`
	// LocalAdmin: the agent's account from this server itself, without the
	// agent's tag (an admin session on the server, not the agent's).
	LocalAdmin bool `json:"local_admin,omitempty"`
}

// LeftoverParams are the parameters of mysql.leftover, run on a
// quarantined old master: the new master, whose gtid_executed is
// subtracted from this server's.
type LeftoverParams struct {
	NewMaster PeerCred `json:"new_master"`
}

// LeftoverResult is the answer to mysql.leftover: the transactions this
// server executed that the new master lacks (GTIDSet; Transactions 0 when
// none), the tables they touched with their row counts (row events; a
// statement counts 0 rows), when the first and last of them were
// committed, and the binary log files they were read from. Row data never
// leaves the server here.
type LeftoverResult struct {
	GTIDSet      string       `json:"gtid_set"`
	Transactions int          `json:"transactions"`
	Tables       []TableTouch `json:"tables,omitempty"`
	From         *time.Time   `json:"from,omitempty"`
	To           *time.Time   `json:"to,omitempty"`
	Binlogs      []string     `json:"binlogs,omitempty"`
}

// TableTouch is one table a set of transactions changed and how many rows.
type TableTouch struct {
	Schema string `json:"schema"`
	Table  string `json:"table"`
	Rows   int    `json:"rows"`
}

// SalvageParams are the parameters of mysql.salvage: the transactions to
// extract from this server's binary log into a SQL file.
type SalvageParams struct {
	GTIDSet string `json:"gtid_set"`
}

// SalvageFile is one SQL file mysql.salvage wrote; it is removed at
// ExpiresAt (CreatedAt plus 7 days).
type SalvageFile struct {
	Name      string    `json:"name"`
	Size      int64     `json:"size"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// SalvageListResult is the answer to mysql.salvageList, newest first.
type SalvageListResult struct {
	Files []SalvageFile `json:"files"`
}

// SalvageReadParams are the parameters of mysql.salvageRead: a file of
// mysql.salvageList and where to read from.
type SalvageReadParams struct {
	Name   string `json:"name"`
	Offset int64  `json:"offset"`
}

// SalvageReadResult is one chunk of a salvage file (at most 512 KiB,
// base64 in JSON); EOF is true when it reaches the end of the file.
type SalvageReadResult struct {
	Data []byte `json:"data"`
	EOF  bool   `json:"eof"`
	Size int64  `json:"size"`
}

// SalvageDeleteParams are the parameters of mysql.salvageDelete.
type SalvageDeleteParams struct {
	Name string `json:"name"`
}

// RebuildApprovalResult is the answer to mysql.rebuildApproval (no
// parameters): whether root's approval on the server is needed for its
// rebuild, and the approval that holds or the code of the request root
// approves.
type RebuildApprovalResult struct {
	Required     bool   `json:"required"`                // the role pin is quarantined: protected commands need an approval
	Approved     bool   `json:"approved"`                // an approval holds
	RemainingSec int64  `json:"remaining_sec,omitempty"` // approved: until Expires; else until the request's code expires
	AgeSec       int64  `json:"age_sec,omitempty"`       // approved: since Approved
	Code         string `json:"code,omitempty"`          // not approved: the request's code
	Source       string `json:"source,omitempty"`        // host:port the approval is or would be for
	Addr         string `json:"addr,omitempty"`          // approved: the approved address
	Invalid      string `json:"invalid,omitempty"`       // why an approval on file does not hold (agent's words, for older panels)
	// InvalidCode is why, as one of role, source, addr, dns, future,
	// lifetime, expired, file; set with Invalid by newer agents. The panel
	// words the reason from it and never shows Invalid.
	InvalidCode string `json:"invalid_code,omitempty"`
	// ApprovalID names the approval that holds (Approved): its source and
	// when root gave it. The panel keeps it from when an attempt starts to
	// use the approval and names it in mysql.endRebuildApproval. Set by
	// newer agents only.
	ApprovalID string `json:"approval_id,omitempty"`
}

// EndRebuildApprovalParams are mysql.endRebuildApproval's parameters.
// ApprovalID (RebuildApprovalResult.ApprovalID) ends only that approval:
// another approval on file, or none, is left as it is and the answer is
// still ended. Without it (a 0.2.0 panel, or an empty id) the approval on
// file is ended whichever it is. Older agents ignore the parameters.
type EndRebuildApprovalParams struct {
	ApprovalID string `json:"approval_id,omitempty"`
}

// EndRebuildApprovalResult is the answer to mysql.endRebuildApproval
// (EndRebuildApprovalParams), which the panel sends after a rebuild of a
// quarantined old master failed or was canceled: the agent removed root's
// approval and its request, or the approval named is not on file. An agent
// without the command answers unknown_command.
type EndRebuildApprovalResult struct {
	Ended bool `json:"ended"` // true also when there was none
}
