-- Enrollment (spec m1/agent-enrollment): a rejected token, the token before
-- the newest, and the certificates the hub issued to each machine's agent.
-- +goose Up
-- When an enrollment attempt with the machine's token was refused, in Unix
-- milliseconds; NULL otherwise. The hub doesn't dial a machine without a
-- certificate while this is set, and a new token clears it. The reason is in
-- the audit log.
ALTER TABLE machines ADD COLUMN token_rejected_at INTEGER;

-- The hash of the token that the newest one replaced; NULL until a token
-- has been reissued. An agent still answering with that token hasn't been
-- enrolled again yet, which isn't a rejection of the new one.
ALTER TABLE machines ADD COLUMN previous_token_hash BLOB;

-- The certificates the hub accepts from a machine's agent: one row per
-- machine and role, replaced in place. There is no history here; audit.db
-- has every certificate issued.
CREATE TABLE agent_certificates (
    machine_id TEXT NOT NULL REFERENCES machines (id),
    -- 'current': the only certificate accepted. Renewal adds a second role.
    role TEXT NOT NULL,
    -- DER-encoded. A presented certificate must equal it byte for byte.
    certificate BLOB NOT NULL,
    -- sha256: and the hex SHA-256 of certificate.
    fingerprint TEXT NOT NULL,
    -- The serial number in lower-case hex.
    serial TEXT NOT NULL,
    -- Unix milliseconds.
    not_before INTEGER NOT NULL,
    not_after INTEGER NOT NULL,
    agent_ca_id TEXT NOT NULL REFERENCES agent_cas (id),
    -- When the agent first presented this certificate in a verified
    -- handshake, in Unix milliseconds; NULL until then. Until then the hub
    -- doesn't know that the certificate reached the agent, and the machine
    -- doesn't count as enrolled.
    first_presented_at INTEGER,
    PRIMARY KEY (machine_id, role)
) STRICT;
