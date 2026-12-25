CREATE TABLE replica_accounts (
  id            INTEGER PRIMARY KEY,
  topology_id   INTEGER NOT NULL REFERENCES topologies(id) ON DELETE CASCADE,
  server_id     INTEGER NOT NULL,            -- stays after the server is deleted
  server_name   TEXT    NOT NULL,
  name          TEXT    NOT NULL UNIQUE,
  host          TEXT    NOT NULL,            -- one literal IP
  password_enc  BLOB,                        -- NULL once 'hapus'
  state         TEXT    NOT NULL CHECK (state IN ('membuat','aktif','hapus')),
  ensured_on    INTEGER NOT NULL DEFAULT 0,  -- master server that holds it
  dropped_on    INTEGER NOT NULL DEFAULT 0,  -- master server that is clean of it
  last_error    TEXT    NOT NULL DEFAULT '',
  agent_ip      TEXT    NOT NULL DEFAULT '', -- agent address the panel saw when it was made
  created_at    TEXT    NOT NULL,
  changed_at    TEXT    NOT NULL
);
CREATE INDEX replica_accounts_server ON replica_accounts(server_id, state);
ALTER TABLE servers ADD COLUMN agent_ip TEXT NOT NULL DEFAULT '';      -- last agent address
ALTER TABLE servers ADD COLUMN release_debt TEXT NOT NULL DEFAULT '';  -- old source (host:port)
