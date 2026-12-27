-- What the hub's data was last restored from (spec m2/backup), for as long as somebody has to
-- know. Times are Unix milliseconds.
-- +goose Up
CREATE TABLE last_restore (
    -- One row at most.
    id INTEGER PRIMARY KEY CHECK (id = 1),
    -- Random. It tells a start of the hub whether an earlier one has completed this restore.
    restore_id TEXT NOT NULL,
    -- When the restored data took the place of the hub's.
    restored_at INTEGER NOT NULL,
    -- The name of the backup, or replaced-data for the data that an earlier restore had replaced.
    backup_name TEXT NOT NULL,
    -- The time of the restored data. What happened after it is gone.
    backup_created_at INTEGER NOT NULL,
    backup_hub_version TEXT NOT NULL
) STRICT;
