-- Metric samples and their rollups (spec m1/metrics-store). Times are Unix
-- milliseconds.
--
-- The data tables are keyed by (series, time) and stored in that order
-- (WITHOUT ROWID): a chart reads one range of one table per series, the
-- newest sample of a series is the last of its rows, and retention finds
-- expired rows at the start of each series without reading the others.
-- +goose Up
CREATE TABLE series (
    -- AUTOINCREMENT, so IDs are never reused.
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    -- A machine in elohim.db, which no foreign key can reach from here.
    machine_id TEXT NOT NULL,
    namespace TEXT NOT NULL,
    name TEXT NOT NULL,
    -- A JSON object of the labels with its names sorted, {} for none: one
    -- text per label set, which the constraint below compares byte for byte.
    labels TEXT NOT NULL,
    -- In this order for both queries: a metric of one machine, and a metric
    -- of all machines.
    UNIQUE (namespace, name, machine_id, labels)
) STRICT;

-- For counting a machine's series.
CREATE INDEX series_machine_id ON series (machine_id);

CREATE TABLE samples (
    series_id INTEGER NOT NULL REFERENCES series (id),
    time INTEGER NOT NULL,
    value REAL NOT NULL,
    PRIMARY KEY (series_id, time)
) STRICT, WITHOUT ROWID;

-- A bucket covers the samples from its start, a multiple of its length since
-- the Unix epoch, up to the next bucket's. The average is sum / count.
CREATE TABLE one_minute_buckets (
    series_id INTEGER NOT NULL REFERENCES series (id),
    start INTEGER NOT NULL,
    minimum REAL NOT NULL,
    maximum REAL NOT NULL,
    sum REAL NOT NULL,
    count INTEGER NOT NULL,
    PRIMARY KEY (series_id, start)
) STRICT, WITHOUT ROWID;

CREATE TABLE ten_minute_buckets (
    series_id INTEGER NOT NULL REFERENCES series (id),
    start INTEGER NOT NULL,
    minimum REAL NOT NULL,
    maximum REAL NOT NULL,
    sum REAL NOT NULL,
    count INTEGER NOT NULL,
    PRIMARY KEY (series_id, start)
) STRICT, WITHOUT ROWID;
