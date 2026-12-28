// Package databasetest gives tests databases as an older or a newer hub left them. Only
// tests import it.
package databasetest

import (
	"fmt"
	"io/fs"
	"testing"
	"testing/fstest"
)

// MigrationsBefore returns those of migrations whose file names come before name, such
// as "00011", for a database of that older version. migrations is
// database.MainMigrations(), for example.
func MigrationsBefore(test *testing.T, migrations fs.FS, name string) fstest.MapFS {
	test.Helper()
	older := fstest.MapFS{}
	entries, listError := fs.ReadDir(migrations, ".")
	if listError != nil {
		test.Fatal(listError)
	}
	for _, entry := range entries {
		if entry.Name() >= name {
			continue
		}
		content, readError := fs.ReadFile(migrations, entry.Name())
		if readError != nil {
			test.Fatal(readError)
		}
		older[entry.Name()] = &fstest.MapFile{Data: content}
	}
	return older
}

// NewerMainMigrations returns migrations, which are database.MainMigrations(), and made-up ones of
// newer hubs after them, one for each of schemaVersions, which are higher. Each creates a table that
// NewerTable names.
func NewerMainMigrations(test *testing.T, migrations fs.FS, schemaVersions ...int64) fstest.MapFS {
	test.Helper()
	newerMigrations := MigrationsBefore(test, migrations, "99")
	for _, schemaVersion := range schemaVersions {
		statement := fmt.Sprintf("-- +goose Up\nCREATE TABLE %s (id INTEGER PRIMARY KEY);\n", NewerTable(schemaVersion))
		newerMigrations[fmt.Sprintf("%d_newer.sql", schemaVersion)] = &fstest.MapFile{Data: []byte(statement)}
	}
	return newerMigrations
}

// NewerTable returns the name of the table that the migration to schemaVersion creates in what
// NewerMainMigrations returns.
func NewerTable(schemaVersion int64) string {
	return fmt.Sprintf("newer_%d", schemaVersion)
}

// NewerVersion is the schema version that NewerMetricsMigrations leads to.
const NewerVersion = 99999

// NewerMetricsMigrations returns migrations, which are database.MetricsMigrations(), and a
// made-up one of a newer hub after them. It adds one of everything that such a migration may
// add. Use it for a metric history that this hub finds after going back to it.
func NewerMetricsMigrations(test *testing.T, migrations fs.FS) fs.FS {
	test.Helper()
	newerName := fmt.Sprintf("%d_newer.sql", NewerVersion)
	newer := MigrationsBefore(test, migrations, newerName)
	newer[newerName] = &fstest.MapFile{Data: []byte(`-- +goose Up
ALTER TABLE series ADD COLUMN unit TEXT;
ALTER TABLE samples ADD COLUMN quality TEXT NOT NULL DEFAULT 'measured';
ALTER TABLE one_minute_buckets ADD COLUMN median REAL;
ALTER TABLE ten_minute_buckets ADD COLUMN gap_count INTEGER NOT NULL DEFAULT 0;
CREATE INDEX samples_time ON samples (time);
CREATE TABLE one_hour_buckets (
    series_id INTEGER NOT NULL,
    start INTEGER NOT NULL,
    average REAL NOT NULL,
    PRIMARY KEY (series_id, start)
) STRICT, WITHOUT ROWID;
`)}
	return newer
}
