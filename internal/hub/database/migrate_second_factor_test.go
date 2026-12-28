package database

import (
	"context"
	"path/filepath"
	"testing"

	"elohim/internal/hub/database/databasetest"
)

// AC-8 of m2/second-factor: the update ends every session, also a Viewer's, and with them
// the setups of authenticators and their secrets. Users, authenticators that are in use
// and unfinished sign-ins stay. It happens once: sessions from after it outlast the next
// start.
func TestTheUpdateEndsAllSessionsOnce(test *testing.T) {
	testContext := context.Background()
	pool := openForTest(test, filepath.Join(test.TempDir(), "elohim.db"))
	if migrateError := MigrateMain(testContext, pool, databasetest.MigrationsBefore(test, MainMigrations(), "00018"), "v0.1.0", test.TempDir(), discardLogger()); migrateError != nil {
		test.Fatal(migrateError)
	}
	execute := func(statement string) {
		test.Helper()
		if _, executeError := pool.ExecContext(testContext, statement); executeError != nil {
			test.Fatal(executeError)
		}
	}
	execute(`
		INSERT INTO users (id, username, role, password_hash, password_salt, password_memory_kibibytes, password_passes, password_lanes, created_at)
		VALUES ('maple', 'maple', 'admin', x'00', x'00', 8, 1, 1, 0), ('birch', 'birch', 'viewer', x'00', x'00', 8, 1, 1, 0);
		INSERT INTO sessions (id, token_hash, user_id, created_at, last_used_at) VALUES ('one', x'01', 'maple', 0, 0), ('two', x'02', 'birch', 0, 0);
		INSERT INTO secrets (name, algorithm, master_key_id, wrapped_data_key, ciphertext)
		VALUES ('in-use', 'none', 'none', x'', x''), ('setting-up', 'none', 'none', x'', x''), ('of-the-hub', 'none', 'none', x'', x'');
		INSERT INTO authenticators (user_id, secret_name, last_used_step) VALUES ('birch', 'in-use', 0);
		INSERT INTO authenticator_setups (session_id, user_id, secret_name, created_at) VALUES ('one', 'maple', 'setting-up', 0);
		INSERT INTO unfinished_sign_ins (id, token_hash, user_id, created_at) VALUES ('three', x'03', 'birch', 0)`)
	migrate := func() {
		test.Helper()
		if migrateError := MigrateMain(testContext, pool, MainMigrations(), "v0.1.0", test.TempDir(), discardLogger()); migrateError != nil {
			test.Fatal(migrateError)
		}
	}
	checkRowCounts := func(situation string, wantCounts map[string]int) {
		test.Helper()
		for tableName, wantCount := range wantCounts {
			var rowCount int
			if scanError := pool.QueryRowContext(testContext, "SELECT COUNT(*) FROM "+tableName).Scan(&rowCount); scanError != nil || rowCount != wantCount {
				test.Errorf("%s %s has %d rows (%v), want %d", situation, tableName, rowCount, scanError, wantCount)
			}
		}
	}
	migrate()
	checkRowCounts("after the update", map[string]int{
		"sessions": 0, "authenticator_setups": 0, "secrets": 2, "users": 2, "authenticators": 1, "unfinished_sign_ins": 1,
	})

	execute("INSERT INTO sessions (id, token_hash, user_id, created_at, last_used_at) VALUES ('four', x'04', 'maple', 0, 0)")
	migrate()
	checkRowCounts("after the next start", map[string]int{"sessions": 1})

	// A setup belongs to a session or to an unfinished sign-in, and its secret goes with it.
	execute("INSERT INTO authenticator_setups (secret_name, user_id, unfinished_sign_in_id, created_at) VALUES ('of-the-hub', 'birch', 'three', 0)")
	for _, sessionAndSignIn := range [][2]any{{nil, nil}, {"four", "three"}} {
		_, insertError := pool.ExecContext(testContext, `
			INSERT INTO authenticator_setups (secret_name, user_id, session_id, unfinished_sign_in_id, created_at) VALUES ('in-use', 'birch', ?, ?, 0)`, sessionAndSignIn[:]...)
		if insertError == nil {
			test.Errorf("a setup of %v was stored, want one owner", sessionAndSignIn)
		}
	}
	execute("DELETE FROM unfinished_sign_ins")
	checkRowCounts("after the sign-in has ended", map[string]int{"authenticator_setups": 0, "secrets": 1})
}
