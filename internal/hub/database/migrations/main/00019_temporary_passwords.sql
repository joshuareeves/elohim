-- The way back in, and the step at which a temporary password is replaced (spec
-- m2/second-factor).
-- +goose Up
-- When the command "login reset-password" stored the password, in Unix milliseconds. The
-- password is a temporary one then, which leads only to choosing a new one. NULL for a
-- password that the user chose.
ALTER TABLE users ADD COLUMN temporary_password_at INTEGER;

-- What the sign-in has behind it, since one step can lead to another.
-- The kind of code that was given (a CodeKind), or '' while none was.
ALTER TABLE unfinished_sign_ins ADD COLUMN code_kind TEXT NOT NULL DEFAULT '';
-- 1 once a new password was chosen in place of a temporary one.
ALTER TABLE unfinished_sign_ins ADD COLUMN has_new_password INTEGER NOT NULL DEFAULT 0;
