-- The vault's secrets, and the records of the agent CA and the hub identity
-- (spec m1/vault-pki). Private keys live only in secrets, encrypted; the
-- records hold what's public, plus the key algorithm, so a key is loaded by
-- the algorithm its record names (ARCHITECTURE.md §9.6).
-- +goose Up
CREATE TABLE secrets (
    name TEXT PRIMARY KEY,
    -- How ciphertext and wrapped_data_key were encrypted.
    algorithm TEXT NOT NULL,
    -- Which master key wrapped the data key, so a wrong key file is reported
    -- as such instead of as a decryption failure.
    master_key_id TEXT NOT NULL,
    wrapped_data_key BLOB NOT NULL,
    ciphertext BLOB NOT NULL
) STRICT;

CREATE TABLE agent_cas (
    id TEXT PRIMARY KEY,
    algorithm TEXT NOT NULL,
    -- DER-encoded, self-signed.
    certificate BLOB NOT NULL,
    created_at TEXT NOT NULL
) STRICT;

CREATE TABLE hub_identities (
    id TEXT PRIMARY KEY,
    algorithm TEXT NOT NULL,
    -- DER-encoded SubjectPublicKeyInfo.
    public_key BLOB NOT NULL,
    -- What agents pin: sha256: and the hex SHA-256 of public_key.
    pin TEXT NOT NULL,
    created_at TEXT NOT NULL
) STRICT;
