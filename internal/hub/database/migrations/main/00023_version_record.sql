-- Which versions of the hub have worked with this database (spec m2/upgrade). An older hub reads this
-- table in the database of a newer one, and a newer hub in the snapshots of an older one. So no later
-- migration may change it, not even by adding a column.
-- +goose Up
CREATE TABLE version_record (
    -- One row at most.
    id INTEGER PRIMARY KEY CHECK (id = 1),
    -- The version of the last start that worked, and the schema version that this database had then.
    -- Both are NULL until a start has worked.
    started_version TEXT,
    started_schema_version INTEGER,
    -- The version that last began to migrate this database, whether or not that came to its end. NULL if
    -- it isn't known.
    migrating_version TEXT
) STRICT;
