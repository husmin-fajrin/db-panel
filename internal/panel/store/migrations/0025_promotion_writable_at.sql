-- When a promote first made the new master writable. A retry of the job
-- rewrites finished_at, never this. Older rows take finished_at.
ALTER TABLE promotions ADD COLUMN writable_at TEXT;
UPDATE promotions SET writable_at = finished_at;
