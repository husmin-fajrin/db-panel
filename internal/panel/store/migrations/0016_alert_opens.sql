-- Plan 5b-3b (spec 5.8, K48): an alert of the same kind for the same server
-- and topology that opens again less than ten minutes after it closed
-- reopens its row instead of adding one. alert_opens keeps the opens of a
-- reopened alert for the notifier's flap control: when each open came and
-- when the alert had closed before it (NULL for the first open). Only the
-- opens of the last ten minutes before the newest are kept, and the rows
-- go with their alert. An alert never reopened has no rows here.
CREATE TABLE alert_opens (
    alert_id       INTEGER NOT NULL REFERENCES alerts(id) ON DELETE CASCADE,
    opened_at      TEXT    NOT NULL,
    prev_closed_at TEXT
);

CREATE INDEX alert_opens_alert ON alert_opens(alert_id, opened_at);
