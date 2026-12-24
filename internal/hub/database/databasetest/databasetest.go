// Package databasetest gives tests databases as an older hub left them. Only tests
// import it.
package databasetest

import (
	"io/fs"
	"testing"
	"testing/fstest"
)

// MigrationsBefore returns those of migrations whose file names come before name, such
// as "00011", for a database of that older version. migrations is
// database.MainMigrations(), for example.
func MigrationsBefore(test *testing.T, migrations fs.FS, name string) fs.FS {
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
