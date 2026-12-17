-- The empty starting schema. It gives a new elohim.db a schema version, so
-- the first migration that adds tables is pending (and snapshotted) like any
-- later one. Product tables arrive with the specs that need them.
-- +goose Up
SELECT 1;
