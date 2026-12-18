-- How long metric history is kept (spec m1/metrics-store).
-- +goose Up
-- Whole hours per tier. These settings always have a value, so there is no
-- NULL: one that nobody changed, or that was cleared, holds its default. The
-- defaults are also settings.DefaultValues. The limits and the order of the
-- three (each at least the one before) are checked in code.
ALTER TABLE settings ADD COLUMN metrics_raw_retention_hours INTEGER NOT NULL DEFAULT 24;
ALTER TABLE settings ADD COLUMN metrics_one_minute_retention_hours INTEGER NOT NULL DEFAULT 168;
ALTER TABLE settings ADD COLUMN metrics_ten_minute_retention_hours INTEGER NOT NULL DEFAULT 720;
