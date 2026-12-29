-- R-135: what the panel last saw of each topology's master data, so that a
-- changed MySQL identity or data gone back is noticed: the master's
-- server_uuid and the highest transaction number of that uuid in its
-- gtid_executed. A topology has no row until its master is recorded.
-- reports_after: reports taken before it are not judged ('' = all are).
-- alarm, once set, stays until the master is recorded again.
CREATE TABLE master_data (
	topology_id   INTEGER PRIMARY KEY REFERENCES topologies(id) ON DELETE CASCADE,
	server_id     INTEGER NOT NULL,
	server_uuid   TEXT NOT NULL,
	txn           INTEGER NOT NULL,
	recorded_at   TEXT NOT NULL,
	reports_after TEXT NOT NULL DEFAULT '',
	alarm         TEXT NOT NULL DEFAULT '',
	alarm_uuid    TEXT NOT NULL DEFAULT '',
	alarm_txn     INTEGER NOT NULL DEFAULT 0,
	alarm_at      TEXT NOT NULL DEFAULT ''
);
