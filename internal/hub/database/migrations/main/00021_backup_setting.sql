-- What a backup has in it (spec m2/backup).
-- +goose Up
-- 1 if a backup has the metric history in it.
ALTER TABLE settings ADD COLUMN backup_includes_metric_history INTEGER NOT NULL DEFAULT 1 CHECK (backup_includes_metric_history IN (0, 1));
