-- The offset of each agent's clock (spec m1/metrics-collection).
-- +goose Up
-- How far the agent's clock was ahead of the hub's, in milliseconds and
-- negative when behind, when it last answered a heartbeat: written in the
-- same update as last_seen_at. NULL until an answer carried the agent's
-- time, and when the last one didn't.
ALTER TABLE machines ADD COLUMN clock_offset_milliseconds INTEGER;
