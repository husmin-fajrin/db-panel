-- A confirmation token works only in the session that got it: the SHA-256 of
-- that session's ID. Tokens stored before have none and are refused.
ALTER TABLE confirmations ADD COLUMN session_hash TEXT NOT NULL DEFAULT '';
