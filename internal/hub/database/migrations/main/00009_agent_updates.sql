-- What updating agents needs (spec m1/agent-update).
-- +goose Up
-- The major version of the agent protocol that whatever answers for the
-- machine last gave in the version handshake; NULL until then, and for an
-- agent without that handshake.
ALTER TABLE machines ADD COLUMN agent_protocol_major INTEGER;

-- The machine's last requested update; all NULL until there is one. The ID is
-- the hub's, and the version a release's without its "v".
ALTER TABLE machines ADD COLUMN update_id TEXT;
ALTER TABLE machines ADD COLUMN update_target_version TEXT;
ALTER TABLE machines ADD COLUMN update_requested_at INTEGER;
-- When its outcome was recorded; NULL while it goes on.
ALTER TABLE machines ADD COLUMN update_ended_at INTEGER;
-- Why it failed, as a fixed code. NULL if it didn't, and from when the agent
-- reports the target version after all.
ALTER TABLE machines ADD COLUMN update_failure TEXT;
