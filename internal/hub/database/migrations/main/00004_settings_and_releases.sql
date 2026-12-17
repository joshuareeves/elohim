-- The hub's settings and its verified release manifests (spec
-- m1/release-manifest).
-- +goose Up
-- One row of typed columns, one per setting; NULL means the setting has no
-- value. Later specs add their settings as columns.
CREATE TABLE settings (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    -- An https:// URL without a trailing slash.
    release_files_url TEXT,
    -- A registry host and repository path, with no tag or digest.
    agent_image_repository TEXT
) STRICT;

INSERT INTO settings (id) VALUES (1);

-- Each release's manifest and minisign signature, stored only after they
-- verified, exactly as fetched, and verified again whenever they're loaded.
-- Rows of older versions are kept, so a rolled-back hub finds its own.
CREATE TABLE releases (
    -- The bare release version, e.g. 0.3.0.
    version TEXT PRIMARY KEY,
    manifest BLOB NOT NULL,
    signature BLOB NOT NULL,
    -- The signing key's minisign key ID, as minisign prints it.
    key_id TEXT NOT NULL,
    -- Unix milliseconds.
    fetched_at INTEGER NOT NULL
) STRICT;
