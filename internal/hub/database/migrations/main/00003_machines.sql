-- Registered machines (spec m1/agent-enrollment). A machine has one
-- enrollment token at a time, kept as its hash; the agent's reported details
-- and last seen stay NULL until its agent has connected. Times are Unix
-- milliseconds, the unit the API returns them in.
-- +goose Up
CREATE TABLE machines (
    id TEXT PRIMARY KEY,
    display_name TEXT NOT NULL,
    -- Normalised: a lower-case hostname, or an IP in canonical form.
    address TEXT NOT NULL,
    port INTEGER NOT NULL,
    -- SHA-256 of the token's 32 raw bytes. The token itself is never stored.
    token_hash BLOB NOT NULL,
    token_expires_at INTEGER NOT NULL,
    token_used_at INTEGER,
    last_seen_at INTEGER,
    agent_version TEXT,
    agent_os TEXT,
    agent_os_version TEXT,
    agent_os_id TEXT,
    agent_architecture TEXT,
    agent_hostname TEXT,
    agent_hardware_model TEXT,
    agent_cpu_model TEXT,
    agent_cpu_core_count INTEGER,
    UNIQUE (address, port)
) STRICT;
