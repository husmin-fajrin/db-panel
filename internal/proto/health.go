package proto

// HealthSnapshot is one reading of a server's health: what mysqld answers
// to a few in-memory SHOW commands, plus the host's disk, memory and load.
// When MySQL does not answer, MySQLOK is false, MySQLError says why, and
// only the host fields and AgentVersion are filled.
type HealthSnapshot struct {
	MySQLOK    bool   `json:"mysql_ok"`
	MySQLError string `json:"mysql_error,omitempty"`
	// MySQLRefused: MySQLOK is false because the agent did not log in: the
	// program on the stored address is not known to be MySQL. MySQL itself
	// may be up. false from an agent before this field.
	MySQLRefused bool `json:"mysql_refused,omitempty"`

	Version           string `json:"version"`
	ServerUUID        string `json:"server_uuid"`
	UptimeSec         int64  `json:"uptime_sec"`
	ThreadsConnected  int    `json:"threads_connected"`
	MaxConnections    int    `json:"max_connections"`
	ThreadsRunning    int    `json:"threads_running"`
	ReadOnly          bool   `json:"read_only"`
	SuperReadOnly     bool   `json:"super_read_only"`
	LogBin            bool   `json:"log_bin"`
	GTIDExecuted      string `json:"gtid_executed"`
	BinlogDumpThreads int    `json:"binlog_dump_threads"` // replicas currently reading this server's binlog

	BinlogTotalBytes uint64 `json:"binlog_total_bytes"` // sum of SHOW BINARY LOGS File_size
	// BinlogOldestAgeSec is how long ago the oldest binary log file was
	// last written; nil when the files cannot be read.
	BinlogOldestAgeSec *int64 `json:"binlog_oldest_age_sec,omitempty"`
	BinlogExpireSec    int64  `json:"binlog_expire_sec"` // binlog_expire_logs_seconds

	Replica *ReplicaStatus `json:"replica,omitempty"` // nil when the server is not a replica

	DiskTotal    uint64  `json:"disk_total"` // the data directory's file system, bytes
	DiskFree     uint64  `json:"disk_free"`
	MemTotal     uint64  `json:"mem_total"` // bytes
	MemAvailable uint64  `json:"mem_available"`
	Load1        float64 `json:"load1"`

	AgentVersion string `json:"agent_version"`

	// The agent's pins (spec 5.12), read on every report whatever MySQL
	// answers. RolePin is master, replica, quarantined or unassigned;
	// SourcePin is the pinned replication source as host:port, "" when
	// none. While a pin file cannot be trusted both are "" and PinError
	// says why (without the pin directory). All three are "" from an
	// agent that keeps no pins (or one too old to report them).
	RolePin   string `json:"role_pin,omitempty"`
	SourcePin string `json:"source_pin,omitempty"`
	PinError  string `json:"pin_error,omitempty"`

	// What the agent keeps about the quarantine of this server, read with
	// the pins. QuarantineRecords is QuarantineRecordsOK or
	// QuarantineRecordsUnreadable, "" from an agent before these records
	// (or one that keeps no pins). QuarantinePromotion is the promotion of
	// the last mysql.quarantine this agent took, "" when it knows none.
	// RootRelease is set while root's opening of the server by a local
	// command stands on record: that promotion, or RootReleaseUnknown when
	// the agent knew none then. Under QuarantineRecordsUnreadable the last
	// two are "" and say nothing.
	QuarantineRecords   string `json:"quarantine_records,omitempty"`
	QuarantinePromotion string `json:"quarantine_promotion,omitempty"`
	RootRelease         string `json:"root_release,omitempty"`
	// RootReleaseAt is when RootRelease was recorded, in Unix seconds of the
	// agent's clock (ClockUnixMS); 0 when unknown. It tells a release made
	// before a promotion from one made after it.
	RootReleaseAt int64 `json:"root_release_at,omitempty"`

	// OpenNeedsRoot and OpenNeedsRootKind are MySQLStatus's (spec 5.5),
	// carried by the periodic report too, so that the panel's gate reads
	// them without a call: nil from an agent before this field or while
	// MySQL does not answer, "" when there is no evidence of a former
	// replica.
	OpenNeedsRoot     *string `json:"open_needs_root,omitempty"`
	OpenNeedsRootKind string  `json:"open_needs_root_kind,omitempty"`

	// StartLock is the start lock as the agent last checked it, set while
	// the role pin is quarantined or the agent's init_file line is still
	// in the MySQL config; nil otherwise, and from an older agent.
	StartLock *StartLockState `json:"start_lock,omitempty"`

	// StartResult is set while the role pin is quarantined and a start was judged; nil otherwise and from an older agent.
	StartResult *StartResultState `json:"start_result,omitempty"`

	// StartLogUnread is set while the role pin is quarantined, MySQL does
	// not answer the agent and its error log cannot be read (P932): the
	// agent's sentence with the path and the reason, never a line of the
	// log. A failed start cannot be seen then. "" otherwise, and from an
	// older agent.
	StartLogUnread string `json:"start_log_unread,omitempty"`
	// StartLogChecked: this agent run has judged the log, so an empty
	// StartLogUnread means there is nothing to report; false before that
	// (and from an older agent), where it means nothing.
	StartLogChecked bool `json:"start_log_checked,omitempty"`

	// ProcessCheck is the agent's answer to "is the process that answered my
	// stored login this server's own MySQL?": ProcessSame, ProcessDifferent
	// or ProcessUnknown, with ProcessReason one of the Process reason codes.
	// "" while MySQL does not answer and from an agent before these fields:
	// not checked, never "same". A report only: the agent refuses nothing
	// on it.
	ProcessCheck  string `json:"process_check,omitempty"`
	ProcessReason string `json:"process_reason,omitempty"`

	// ClockUnixMS is the agent's wall clock when the snapshot was taken,
	// in Unix milliseconds; 0 from an agent before this field.
	ClockUnixMS int64 `json:"clock_unix_ms,omitempty"`
	// PerfSchema is @@global.performance_schema; nil while MySQL does
	// not answer and from an agent before this field.
	PerfSchema *bool `json:"performance_schema,omitempty"`
	// Backup is the backup folder's state; nil when no folder is set and
	// from an agent before this field.
	Backup *BackupState `json:"backup,omitempty"`

	// RestartReadOnly: on a server pinned master, with no promote lock and no
	// start lock, and both flags off now, MySQL would start read-only at its
	// next restart. Sent only when true; an agent before this field never sends it.
	RestartReadOnly bool `json:"restart_read_only,omitempty"`

	// HeldSince: replication on this replica is held after a promote that
	// did not finish, since this time (unix seconds); 0 = not held, or the
	// hold record could not be read, and from an agent before this field.
	// An int64, so that the snapshot stays comparable with ==.
	HeldSince int64 `json:"held_since,omitempty"`

	// PutBackPending and LiftEscalated are MySQLStatus's (P425 or P425a
	// while super_read_only is not back after a lift; the last P427); ""
	// when none, and from an agent before these fields.
	PutBackPending string `json:"put_back_pending,omitempty"`
	LiftEscalated  string `json:"lift_escalated,omitempty"`

	// PromoteLockClaimed and PromoteLockClaimedWhy are MySQLStatus's, as the
	// same lock file read gives them: true only for a lock under the claim
	// rule whose lease is gone; false (omitted) when not claimed, and from
	// an agent before these fields.
	PromoteLockClaimed    bool   `json:"promote_lock_claimed,omitempty"`
	PromoteLockClaimedWhy string `json:"promote_lock_claimed_why,omitempty"`

	// ReplicaPorts is how many replica ports the agent has recorded, and
	// ReplicaPortsFullSince (unix seconds) when that list was marked full:
	// while set, mysql.lockForPromote refuses. 0 = not full, or the list
	// could not be read, and from an agent before these fields, so 0 never
	// says "not full". Scalars, so that the snapshot stays comparable with ==.
	ReplicaPorts          int   `json:"replica_ports,omitempty"`
	ReplicaPortsFullSince int64 `json:"replica_ports_full_since,omitempty"`
}

// The values of HealthSnapshot.QuarantineRecords, and of RootRelease when
// the agent knew no promotion.
const (
	QuarantineRecordsOK         = "ok"
	QuarantineRecordsUnreadable = "unreadable"
	RootReleaseUnknown          = "unknown"
)

// The values of HealthSnapshot.ProcessCheck.
const (
	ProcessSame      = "same"
	ProcessDifferent = "different"
	ProcessUnknown   = "unknown"
)

// The values of HealthSnapshot.ProcessReason.
const (
	// same
	ProcessReasonDataDir    = "data_dir"    // its working directory is the data directory
	ProcessReasonServicePID = "service_pid" // its pid is the service's MainPID
	// different
	ProcessReasonOtherDataDir = "other_data_dir" // a mysqld with another directory
	ProcessReasonNotMysqld    = "not_mysqld"     // another program
	// unknown
	ProcessReasonNoConnection = "no_connection"          // no connection to judge, or it closed
	ProcessReasonNoProcess    = "no_process"             // no process found on the other end
	ProcessReasonUnreadable   = "proc_unreadable"        // /proc could not be read
	ProcessReasonGone         = "process_gone"           // the process ended during the check
	ProcessReasonNoDataDir    = "no_data_dir"            // the data directory cannot be determined
	ProcessReasonServiceUnset = "service_pid_unreadable" // the service's pid cannot be read
	ProcessReasonPIDFileOnly  = "pid_file_only"          // only the pid file says it is the service
	ProcessReasonStartOptions = "start_options"          // its start options leave it open
	ProcessReasonTimeout      = "timeout"
	ProcessReasonError        = "error"
)

// BackupState is what the agent read of the backup folder: the age and
// size of its newest regular file, never a file name.
type BackupState struct {
	Status       string `json:"status"`                   // BackupOK | BackupNone | BackupUnreadable | BackupPending
	Reason       string `json:"reason,omitempty"`         // set with BackupUnreadable
	NewestAgeSec int64  `json:"newest_age_sec,omitempty"` // age of the newest regular file when the snapshot was taken
	NewestSize   int64  `json:"newest_size,omitempty"`
	Truncated    bool   `json:"truncated,omitempty"` // the entry limit ended the scan early
	ScanAgoSec   int64  `json:"scan_ago_sec,omitempty"`
	// Gen is the MonitorConfigureParams.BackupGen that came with the
	// folder this state is about (the folder scanned, for a scan's
	// result); "" when the panel sent none and from an agent before this
	// field. The panel compares it with the server's current generation
	// and never trusts it further.
	Gen string `json:"gen,omitempty"`
}

// BackupState statuses and the reasons of BackupUnreadable.
const (
	BackupOK         = "ok"
	BackupNone       = "none"
	BackupUnreadable = "unreadable"
	BackupPending    = "pending"

	BackupReasonMissing = "missing"
	BackupReasonNotDir  = "not_dir"
	BackupReasonDenied  = "denied"
	BackupReasonHidden  = "hidden"
	BackupReasonInvalid = "invalid"
	BackupReasonTimeout = "timeout"
	BackupReasonLimit   = "limit"
	BackupReasonError   = "error"
)

// EventHealth is the event an agent's monitor sends with a HealthEvent
// payload. The monitor.configure and monitor.snapshot commands answer with
// a HealthEvent too.
const EventHealth = "monitor.snapshot"

// HealthEvent is one health report of an agent's monitor.
type HealthEvent struct {
	Seq uint64 `json:"seq"` // rises by one per report within one agent process
	// TakenAgoMS is how long before sending the snapshot was taken, by the
	// agent's clock; the panel places the report at its own now minus this.
	TakenAgoMS int64 `json:"taken_ago_ms"`
	// Backlog marks a report kept while the panel was unreachable and sent
	// once it was back.
	Backlog  bool           `json:"backlog"`
	Snapshot HealthSnapshot `json:"snapshot"`
}

// MaxHealthPayload is the largest periodic health report a panel takes:
// the payload (one HealthEvent's JSON) of an EventHealth event. The panel
// drops a larger one unread; an agent sends EventReportTooLarge in its
// place instead (spec 5.8, R-194). It does not apply to the HealthEvent
// that answers monitor.configure or monitor.snapshot: that answer is
// bounded only by MaxMessageBytes, the panel's read limit for one message
// (Ruling R95).
const MaxHealthPayload = 64 << 10

// EventReportTooLarge is the event an agent's monitor sends, with a
// ReportTooLargeEvent payload, in place of a health report whose JSON is
// over MaxHealthPayload. It carries no part of the report: the panel keeps
// the last report it took, which ages as usual. A panel before this event
// ignores it like any event type it does not know.
const EventReportTooLarge = "monitor.reportTooLarge"

// ReportTooLargeEvent stands in for one health report not sent.
type ReportTooLargeEvent struct {
	Bytes int64 `json:"bytes"` // the size of the report's JSON
	// Backlog: the report was kept while the panel was unreachable, as
	// HealthEvent.Backlog; the panel's report rate limit reads it.
	Backlog bool `json:"backlog,omitempty"`
}

// EventSample is the light event an agent's monitor sends with a
// SampleEvent payload on every scheduled check (spec 8.1), whether or not
// a health report goes out. The panel only stores it for the lag chart:
// it never changes a status, an alert or a Telegram message. A sample the
// panel cannot take at once is dropped, never kept for later.
const EventSample = "monitor.sample"

// SampleEvent is one check's lag sample: at most 200 bytes of JSON.
type SampleEvent struct {
	// TakenAgoMS is how long before sending the reading was taken, by the
	// agent's clock, as in HealthEvent.
	TakenAgoMS int64 `json:"taken_ago_ms"`
	// LagSec is the replica's Seconds_Behind_Source; nil when unknown or
	// the server is not a replica.
	LagSec     *int64 `json:"lag_sec"`
	IORunning  string `json:"io_running,omitempty"`  // as reported: Yes | No | Connecting; "" when not a replica
	SQLRunning string `json:"sql_running,omitempty"` // Yes | No; "" when not a replica
	MySQLOK    bool   `json:"mysql_ok"`
}

// MonitorConfigureParams are the parameters of monitor.configure. Each
// interval is 10..3600 seconds; LagThresholdSec 0 keeps the current one.
type MonitorConfigureParams struct {
	CheckEverySec   int `json:"check_every_sec"`
	SummaryEverySec int `json:"summary_every_sec"`
	LagThresholdSec int `json:"lag_threshold_sec"`
	// RoleHint is the role the panel records for the server: "master",
	// "replica" or "" when it has none; an agent takes "quarantined" as "".
	RoleHint string `json:"role_hint,omitempty"`
	// BackupFolder is the folder whose newest file the agent reports;
	// "" turns the scan off. An agent before this field ignores it.
	BackupFolder string `json:"backup_folder,omitempty"`
	// BackupGen is the panel's generation of the backup folder setting
	// (servers.backup_gen, in decimal), new at every save of the folder.
	// The agent keeps it with the folder and reports it back as
	// BackupState.Gen; it is opaque to the agent. A panel before this field
	// sends none and an agent before it ignores it.
	BackupGen string `json:"backup_gen,omitempty"`
}
