-- Where fetching a release may be redirected to (spec m1/agent-update).
-- +goose Up
-- A JSON array of hosts with an optional port, in stored form. NULL is the
-- default (settings.DefaultValues), also when the list was set to just that:
-- such a hub gets the new default when a later version changes it.
ALTER TABLE settings ADD COLUMN release_redirect_servers TEXT;
