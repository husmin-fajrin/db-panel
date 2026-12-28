-- Whether the server's MySQL version is a tested one, as the server's agent
-- last reported. version_state: 'tested', 'untested', 'unknown' (the agent
-- did not say) or '' (stored before the panel recorded it). version_alert:
-- the version of a connected server changed from a tested one to an
-- untested one and has not changed back.
ALTER TABLE mysql_inventory ADD COLUMN version_state TEXT NOT NULL DEFAULT '';
ALTER TABLE mysql_inventory ADD COLUMN version_alert INTEGER NOT NULL DEFAULT 0;
