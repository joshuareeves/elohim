-- The notice on the Hosts page after a restore (spec m2/backup).
-- +goose Up
-- When an Admin dismissed the notice about this restore, for everybody, in Unix milliseconds; NULL
-- until then.
ALTER TABLE last_restore ADD COLUMN notice_dismissed_at INTEGER;
-- 1 from the hub's last restore until the machine's agent has answered a heartbeat; 0 also for a
-- machine that was registered since. Comparing last_seen_at with the time of the restore would go
-- wrong once the hub's clock is changed.
ALTER TABLE machines ADD COLUMN awaited_since_restore INTEGER NOT NULL DEFAULT 0 CHECK (awaited_since_restore IN (0, 1));
