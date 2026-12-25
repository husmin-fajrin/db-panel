-- 1 from the moment Siapkan master makes a topology until the replication
-- account is confirmed made with its stored password. Topologies from before
-- this migration count as confirmed.
ALTER TABLE topologies ADD COLUMN login_unconfirmed INTEGER NOT NULL DEFAULT 0;
