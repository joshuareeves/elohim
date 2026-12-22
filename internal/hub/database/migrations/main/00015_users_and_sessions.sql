-- The hub's users and their sessions (spec m2/accounts-and-sessions). Times are
-- Unix milliseconds.
-- +goose Up
CREATE TABLE users (
    id TEXT PRIMARY KEY,
    -- As it was typed, 1 to 64 ASCII characters. NOCASE, which folds only ASCII
    -- letters, makes it unique, and found, without regard to case.
    username TEXT NOT NULL COLLATE NOCASE UNIQUE,
    -- A Role of the API.
    role TEXT NOT NULL,
    -- The argon2id hash of the password in NFC, and what it was made with, so
    -- that the hub can raise the cost for new hashes and still check this one.
    password_hash BLOB NOT NULL,
    password_salt BLOB NOT NULL,
    password_memory_kibibytes INTEGER NOT NULL,
    password_passes INTEGER NOT NULL,
    password_lanes INTEGER NOT NULL,
    created_at INTEGER NOT NULL
) STRICT;

CREATE TABLE sessions (
    -- Random, and no secret: the audit log names it.
    id TEXT PRIMARY KEY,
    -- SHA-256 of the token in the session's cookie, which is never stored.
    token_hash BLOB NOT NULL UNIQUE,
    user_id TEXT NOT NULL REFERENCES users (id),
    -- When its user signed in.
    created_at INTEGER NOT NULL,
    -- Written at most once a minute.
    last_used_at INTEGER NOT NULL
) STRICT;
