-- What install bundles need (spec m1/install-bundles).
-- +goose Up
-- The hub's IP address as agents see it, in canonical form; NULL until set.
ALTER TABLE settings ADD COLUMN hub_address TEXT;

-- What the machine's agent is installed on, as its newest token was issued
-- for (a Platform of the API). NULL for a machine whose newest token is older
-- than this column.
ALTER TABLE machines ADD COLUMN platform TEXT;
