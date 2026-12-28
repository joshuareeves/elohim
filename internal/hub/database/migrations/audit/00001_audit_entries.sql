-- The audit log (ARCHITECTURE.md §10.1). Migrations of audit.db are additive
-- only, so an older hub can still read and write a newer file: add tables,
-- columns (nullable or with a default) and ordinary indexes; never drop, rename
-- or alter, never change or delete rows, and add no trigger and no unique index.
-- An older hub may have written rows after a newer one, so a newer hub has to
-- cope with what they lack, such as an empty new column. Value lists such as
-- actor types are checked in code, not with CHECK constraints, because changing
-- a constraint means rebuilding the table.
-- References are by value (ID and name at the time), with no foreign keys:
-- an entry outlives what it mentions.
-- +goose Up
CREATE TABLE audit_entries (
    -- AUTOINCREMENT, so IDs are never reused, even after a purge.
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    -- UTC, fixed-width, so text order is time order.
    occurred_at TEXT NOT NULL,
    actor_type TEXT NOT NULL,
    actor_id TEXT NOT NULL DEFAULT '',
    actor_name TEXT NOT NULL DEFAULT '',
    action TEXT NOT NULL,
    target_type TEXT NOT NULL DEFAULT '',
    target_id TEXT NOT NULL DEFAULT '',
    target_name TEXT NOT NULL DEFAULT '',
    result TEXT NOT NULL,
    source_ip TEXT NOT NULL DEFAULT '',
    session_id TEXT NOT NULL DEFAULT '',
    -- Action-specific data, a JSON object.
    details TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(details))
) STRICT;
