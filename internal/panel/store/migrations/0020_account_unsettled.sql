-- Until this time a command that creates the account, sent to a master and
-- not answered, may still be running there, so a drop answered before it is
-- not yet proof that the account is gone. '' when no such command is open.
ALTER TABLE replica_accounts ADD COLUMN unsettled_until TEXT NOT NULL DEFAULT '';
