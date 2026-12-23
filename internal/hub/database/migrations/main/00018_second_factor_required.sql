-- An Admin or Operator has a session only with a second factor, and sets it up while
-- signing in (spec m2/second-factor).
-- +goose Up
-- Sessions from before may be those of an Admin or Operator without one, so all of them
-- end, this once. Their setups go with them, and with these their secrets.
DELETE FROM sessions;

-- Empty by now. A setup can belong to an unfinished sign-in too.
DROP TABLE authenticator_setups;

-- An authenticator app that has yet to show its first right code. It belongs to the
-- session or the unfinished sign-in that it was made for, and never to the user:
-- otherwise somebody else could see the secret that the user then confirms.
CREATE TABLE authenticator_setups (
    secret_name TEXT PRIMARY KEY REFERENCES secrets (name),
    user_id TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    -- One of these two.
    session_id TEXT UNIQUE REFERENCES sessions (id) ON DELETE CASCADE,
    unfinished_sign_in_id TEXT UNIQUE REFERENCES unfinished_sign_ins (id) ON DELETE CASCADE,
    -- Unix milliseconds. For an unfinished sign-in, when its password was right.
    created_at INTEGER NOT NULL,
    CHECK ((session_id IS NULL) <> (unfinished_sign_in_id IS NULL))
) STRICT;

-- As before: a secret goes with its row, but a confirmed setup leaves its secret to the
-- authenticator.
-- +goose StatementBegin
CREATE TRIGGER authenticator_setup_deleted AFTER DELETE ON authenticator_setups
WHEN NOT EXISTS (SELECT 1 FROM authenticators WHERE secret_name = OLD.secret_name)
BEGIN
    DELETE FROM secrets WHERE name = OLD.secret_name;
END;
-- +goose StatementEnd
