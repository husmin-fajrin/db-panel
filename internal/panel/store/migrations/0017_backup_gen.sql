-- Plan 5b-3b (spec 5.10, K42): the generation of a server's backup folder
-- setting. A save that changes the folder raises it, in the same UPDATE, so
-- two such saves within one second differ and a panel restart keeps it; a
-- save of the same folder keeps it. The panel sends it with the folder in
-- monitor.configure and the agent reports it back with the folder's state:
-- a report under another generation is about an earlier folder setting and
-- is not read as the current folder's state.
ALTER TABLE servers ADD COLUMN backup_gen INTEGER NOT NULL DEFAULT 0;
