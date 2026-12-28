package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// VersionRecord is what a main database says about the versions of the hub that have worked with it.
// Its texts are as they were stored: check them before they are shown or logged. A restore stores it as
// JSON, so the names there stay as they are.
type VersionRecord struct {
	// SchemaVersion is the version of the database's last migration, or 0 if it has none.
	SchemaVersion int64 `json:"schemaVersion"`
	// StartedVersion is the version of the last start of a hub that worked, and StartedSchemaVersion
	// the schema version at that start. They are empty and 0 if none has, or for a database that no
	// version since 0.1.0-beta.1 has worked with.
	StartedVersion       string `json:"startedVersion"`
	StartedSchemaVersion int64  `json:"startedSchemaVersion"`
	// MigratingVersion is the version that last began to migrate the database, or empty if that isn't
	// known.
	MigratingVersion string `json:"migratingVersion"`
}

// HasWorked reports whether a hub has worked with the database as it is. It's false for one from the
// middle of an update, or from an update after which the hub never started: no version can be told that
// would start with it.
func (record VersionRecord) HasWorked() bool {
	return record.StartedVersion != "" && record.SchemaVersion == record.StartedSchemaVersion
}

// DataVersion returns the version of the hub that left the database as it is, or "" if that isn't
// known. Unlike StartedVersion, it's right for a failed update too.
func (record VersionRecord) DataVersion() string {
	if record.HasWorked() {
		return record.StartedVersion
	}
	return record.MigratingVersion
}

// ReadVersionRecord reads the record of mainDatabase, which can be of any version, older or newer than
// this hub. It changes nothing.
func ReadVersionRecord(ctx context.Context, mainDatabase *sql.DB) (VersionRecord, error) {
	schemaVersion, versionError := readSchemaVersion(ctx, mainDatabase)
	if versionError != nil {
		return VersionRecord{}, fmt.Errorf("reading the schema version: %w", versionError)
	}
	record := VersionRecord{SchemaVersion: schemaVersion}
	hasTable, tableError := hasVersionRecord(ctx, mainDatabase)
	if tableError != nil || !hasTable {
		return record, tableError
	}
	var startedVersion, migratingVersion sql.NullString
	var startedSchemaVersion sql.NullInt64
	readError := mainDatabase.QueryRowContext(ctx, "SELECT started_version, started_schema_version, migrating_version FROM version_record").
		Scan(&startedVersion, &startedSchemaVersion, &migratingVersion)
	if readError != nil && !errors.Is(readError, sql.ErrNoRows) {
		return VersionRecord{}, fmt.Errorf("reading which versions have worked with the database: %w", readError)
	}
	record.StartedVersion, record.StartedSchemaVersion, record.MigratingVersion = startedVersion.String, startedSchemaVersion.Int64, migratingVersion.String
	return record, nil
}

func hasVersionRecord(ctx context.Context, mainDatabase *sql.DB) (hasTable bool, tableError error) {
	tableError = mainDatabase.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE type = 'table' AND name = 'version_record')").Scan(&hasTable)
	if tableError != nil {
		return false, fmt.Errorf("looking for the record of versions: %w", tableError)
	}
	return hasTable, nil
}

// RecordStart stores that a hub of hubVersion works with mainDatabase, which it has migrated. Call it
// at each start, once nothing of that can fail any more, and don't go on without it: a snapshot of a
// database without the right record is no way back (Snapshot).
func RecordStart(ctx context.Context, mainDatabase *sql.DB, hubVersion string) error {
	_, storeError := mainDatabase.ExecContext(ctx, `
		INSERT INTO version_record (id, started_version, started_schema_version) SELECT 1, ?, MAX(version_id) FROM goose_db_version WHERE TRUE
		ON CONFLICT (id) DO UPDATE SET started_version = excluded.started_version, started_schema_version = excluded.started_schema_version`, hubVersion)
	if storeError != nil {
		return fmt.Errorf("storing which version works with the main database: %w", storeError)
	}
	return nil
}

// recordMigration stores that a hub of hubVersion migrates mainDatabase, and reports whether it could:
// a database from before there was a record has no table for it.
func recordMigration(ctx context.Context, mainDatabase *sql.DB, hubVersion string) (isRecorded bool, recordError error) {
	hasTable, tableError := hasVersionRecord(ctx, mainDatabase)
	if tableError != nil || !hasTable {
		return false, tableError
	}
	_, storeError := mainDatabase.ExecContext(ctx, `
		INSERT INTO version_record (id, migrating_version) VALUES (1, ?)
		ON CONFLICT (id) DO UPDATE SET migrating_version = excluded.migrating_version`, hubVersion)
	if storeError != nil {
		return false, fmt.Errorf("storing which version migrates the main database: %w", storeError)
	}
	return true, nil
}
