-- The shared replication account is replaced by the privilege-free check
-- login: the agents take only the new name. The sealed password stays; a
-- master that still has the old account is refused by Siapkan master.
UPDATE topologies SET repl_user = 'dbpanel_cek' WHERE repl_user = 'dbpanel_repl';
