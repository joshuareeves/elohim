-- Zones, labels for parts of the network, and which one each machine is in
-- (spec m1/settings-screens).
-- +goose Up
CREATE TABLE zones (
    id TEXT PRIMARY KEY,
    -- As it was typed.
    name TEXT NOT NULL,
    -- The name in lower case, which makes it unique and sorts it. The hub
    -- makes it: SQLite's own functions fold only ASCII letters.
    name_key TEXT NOT NULL UNIQUE,
    -- 1 if the zone faces the internet.
    exposed INTEGER NOT NULL CHECK (exposed IN (0, 1))
) STRICT;

-- NULL for a machine in no zone. Deleting a zone takes its machines out of it
-- first, each with an audit entry, so there is no ON DELETE to do it unseen.
ALTER TABLE machines ADD COLUMN zone_id TEXT REFERENCES zones (id);

CREATE INDEX machines_zone_id ON machines (zone_id);
