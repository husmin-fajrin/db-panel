-- What a release debt carries beside its source. release_debt_master: the
-- old master of a sent promote when the released server was its candidate
-- and the promote was not proven over (0: it was not). release_debt_error:
-- the cause of the last payment that failed ('' none).
ALTER TABLE servers ADD COLUMN release_debt_master INTEGER NOT NULL DEFAULT 0;
ALTER TABLE servers ADD COLUMN release_debt_error TEXT NOT NULL DEFAULT '';
