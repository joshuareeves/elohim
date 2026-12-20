package database

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"testing"
	"testing/fstest"
)

// AC-2 of m1/host-screens: machines from before chip colors get the color they
// would have had, in the order they were stored whatever their IDs, and no
// icon override.
func TestMigrationGivesMachinesTheirChipColors(test *testing.T) {
	testContext := context.Background()
	migrations := MainMigrations()
	older := fstest.MapFS{}
	entries, listError := fs.ReadDir(migrations, ".")
	if listError != nil {
		test.Fatal(listError)
	}
	for _, entry := range entries {
		if entry.Name() >= "00011" {
			continue
		}
		content, readError := fs.ReadFile(migrations, entry.Name())
		if readError != nil {
			test.Fatal(readError)
		}
		older[entry.Name()] = &fstest.MapFile{Data: content}
	}
	pool := openForTest(test, filepath.Join(test.TempDir(), "elohim.db"))
	if migrateError := MigrateMain(testContext, pool, older, test.TempDir(), discardLogger()); migrateError != nil {
		test.Fatal(migrateError)
	}
	const machineCount = 10
	for place := range machineCount {
		_, insertError := pool.ExecContext(testContext,
			"INSERT INTO machines (id, display_name, address, port, token_hash, token_expires_at) VALUES (?, 'host', 'host.example', ?, x'00', 0)",
			fmt.Sprintf("id%02d", machineCount-place), 7000+place)
		if insertError != nil {
			test.Fatal(insertError)
		}
	}

	if migrateError := MigrateMain(testContext, pool, migrations, test.TempDir(), discardLogger()); migrateError != nil {
		test.Fatal(migrateError)
	}

	wantColors := []string{"aqua", "violet", "pink", "teal", "orchid", "mint", "magenta", "periwinkle", "aqua", "violet"}
	for place, want := range wantColors {
		var chipColor string
		var hasOverride bool
		scanError := pool.QueryRowContext(testContext, "SELECT chip_color, icon_override IS NOT NULL FROM machines WHERE port = ?", 7000+place).
			Scan(&chipColor, &hasOverride)
		if scanError != nil {
			test.Fatal(scanError)
		}
		if chipColor != want || hasOverride {
			test.Errorf("the machine stored at place %d has the color %s (icon override: %v), want %s and no override", place, chipColor, hasOverride, want)
		}
	}
}
