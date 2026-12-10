-- Audit N8: the last well-formed server uuid a server's agent reported. A
-- report sent while MySQL does not answer carries none; the row keeps the
-- one it had (SetHealth), so the emergency promote's check of a master made
-- outside the panel still knows the dead master's uuid, also after a panel
-- restart.
ALTER TABLE server_health ADD COLUMN server_uuid TEXT NOT NULL DEFAULT '';
