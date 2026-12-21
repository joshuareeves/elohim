-- What the hub has set for the modules on each machine, and developer mode
-- (spec m1/module-sdk).
-- +goose Up
-- A row for every module that was ever enabled or configured on the machine.
CREATE TABLE machine_modules (
    machine_id TEXT NOT NULL REFERENCES machines (id) ON DELETE CASCADE,
    module_id TEXT NOT NULL,
    -- 1 while the module is enabled.
    enabled INTEGER NOT NULL CHECK (enabled IN (0, 1)),
    -- The module's config: a JSON object that matched the module's config
    -- schema when it was saved. It holds no secrets.
    config TEXT NOT NULL,
    -- Counts the saves of this row, from 1. The agent reconfigures a module
    -- only when it changes.
    revision INTEGER NOT NULL,
    PRIMARY KEY (machine_id, module_id)
) STRICT;

-- 1 while developer mode is on.
ALTER TABLE settings ADD COLUMN developer_mode INTEGER NOT NULL DEFAULT 0 CHECK (developer_mode IN (0, 1));
