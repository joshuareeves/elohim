-- The second step of signing in (spec m2/second-factor). Times are Unix
-- milliseconds.
-- +goose Up
-- A user's authenticator app. The row is what says that their second factor is on,
-- so that a program without the master key can see that, and turn it off by deleting
-- the row.
CREATE TABLE authenticators (
    user_id TEXT PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    -- Where the vault has the secret that the app makes its codes from.
    secret_name TEXT NOT NULL UNIQUE REFERENCES secrets (name),
    -- The time step of the last code that was used: only a later one is accepted.
    last_used_step INTEGER NOT NULL
) STRICT;

-- An authenticator app that has yet to show its first right code. It belongs to the
-- session that asked for it and never to the user: otherwise somebody else could see
-- the secret that the user then confirms.
CREATE TABLE authenticator_setups (
    session_id TEXT PRIMARY KEY REFERENCES sessions (id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    secret_name TEXT NOT NULL UNIQUE REFERENCES secrets (name),
    created_at INTEGER NOT NULL
) STRICT;

-- A secret goes with its row, also where the row goes with a session or a user.
-- +goose StatementBegin
CREATE TRIGGER authenticator_deleted AFTER DELETE ON authenticators
BEGIN
    DELETE FROM secrets WHERE name = OLD.secret_name;
END;
-- +goose StatementEnd

-- A confirmed setup leaves its secret to the authenticator.
-- +goose StatementBegin
CREATE TRIGGER authenticator_setup_deleted AFTER DELETE ON authenticator_setups
WHEN NOT EXISTS (SELECT 1 FROM authenticators WHERE secret_name = OLD.secret_name)
BEGIN
    DELETE FROM secrets WHERE name = OLD.secret_name;
END;
-- +goose StatementEnd

-- The recovery codes that are left: a used one is deleted.
CREATE TABLE recovery_codes (
    user_id TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    -- SHA-256 of the code in capitals, without its dashes.
    code_hash BLOB NOT NULL,
    PRIMARY KEY (user_id, code_hash)
) STRICT;

-- The guesses at a user's codes, of both kinds, since the last right one.
CREATE TABLE code_guesses (
    user_id TEXT PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    guess_count INTEGER NOT NULL,
    last_guess_at INTEGER NOT NULL,
    -- How long the next guess has to wait after the last one.
    wait_milliseconds INTEGER NOT NULL
) STRICT;

-- What the right password gives while a step of signing in is still missing.
CREATE TABLE unfinished_sign_ins (
    -- Random, and no secret: the audit log names it.
    id TEXT PRIMARY KEY,
    -- SHA-256 of the token in its cookie, which is never stored.
    token_hash BLOB NOT NULL UNIQUE,
    user_id TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    -- When the password was right.
    created_at INTEGER NOT NULL
) STRICT;
