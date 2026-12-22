-- What the command "login allow" stores for the running hub (spec
-- m2/accounts-and-sessions).
-- +goose Up
CREATE TABLE sign_in_allowances (
    -- The one address, as the hub records its callers' addresses.
    address TEXT PRIMARY KEY,
    -- Random, and new each time that the address is allowed.
    id TEXT NOT NULL,
    -- Unix milliseconds.
    created_at INTEGER NOT NULL,
    -- How many sign-ins from the address have failed since, or are under way.
    failure_count INTEGER NOT NULL
) STRICT;
