-- The certificate the hub serves HTTPS with, which it makes itself (spec
-- m2/hub-tls).
-- +goose Up
-- The one current certificate: a replacement takes the row's place. There is
-- no row until the hub has made its first one. The private key is only in
-- secrets, encrypted.
CREATE TABLE tls_certificates (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    -- The vault's ID of the private key.
    key_id TEXT NOT NULL,
    -- The key's algorithm, by which it is loaded.
    algorithm TEXT NOT NULL,
    -- DER-encoded, self-signed.
    certificate BLOB NOT NULL
) STRICT;
