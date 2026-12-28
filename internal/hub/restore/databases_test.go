package restore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"elohim/internal/hub/database"
)

// databaseStart is what every database of SQLite begins with.
const databaseStart = "SQLite format 3\x00"

// databaseWords has the word in each database that testDatabase has made or databaseText has read, by
// the content of the file: a copy that SQLite makes has the same word in another file.
var databaseWords sync.Map

// testDatabase returns the content of a database with word in it, and with what a hub's main database
// says about itself: the master key that it needs, its schema version, and the hub that started with it.
func testDatabase(test *testing.T, word, keyID string, schemaVersion int64, startedVersion string, startedSchemaVersion int64) string {
	test.Helper()
	path := filepath.Join(test.TempDir(), "test.db")
	if createError := os.WriteFile(path, nil, 0o600); createError != nil {
		test.Fatal(createError)
	}
	pool, openError := database.OpenExisting(context.Background(), path)
	if openError != nil {
		test.Fatal(openError)
	}
	pool.SetMaxOpenConns(1) // the size of a page is set for the connection that creates the tables
	_, writeError := pool.ExecContext(context.Background(), `
		PRAGMA page_size = 512;
		CREATE TABLE words (word TEXT);
		INSERT INTO words VALUES (?1);
		CREATE TABLE secrets (master_key_id TEXT);
		INSERT INTO secrets VALUES (?2);
		CREATE TABLE goose_db_version (version_id INTEGER);
		INSERT INTO goose_db_version VALUES (?3);
		CREATE TABLE version_record (started_version TEXT, started_schema_version INTEGER, migrating_version TEXT);
		INSERT INTO version_record VALUES (?4, ?5, 'v0.9.9');`, word, keyID, schemaVersion, startedVersion, startedSchemaVersion)
	if closeError := errors.Join(writeError, pool.Close()); closeError != nil {
		test.Fatal(closeError)
	}
	content, readError := os.ReadFile(filepath.Clean(path))
	if readError != nil {
		test.Fatal(readError)
	}
	databaseWords.Store(string(content), word)
	return string(content)
}

// databaseText returns which word is in the database whose file has content, or content if that is no
// database.
func databaseText(content string) string {
	if !strings.HasPrefix(content, databaseStart) {
		return content
	}
	word, isKnown := databaseWords.Load(content)
	if !isKnown {
		word = readDatabaseWord(content)
		databaseWords.Store(content, word)
	}
	return fmt.Sprintf("a database with %v", word)
}

func readDatabaseWord(content string) (word string) {
	folder, createError := os.MkdirTemp("", "elohim-test-database-")
	if createError != nil {
		return createError.Error()
	}
	defer func() { _ = os.RemoveAll(folder) }() // the system clears its folder for these too
	path := filepath.Join(folder, "read.db")
	if writeError := os.WriteFile(path, []byte(content), 0o600); writeError != nil {
		return writeError.Error()
	}
	pool, openError := database.OpenForReading(context.Background(), path)
	if openError != nil {
		return openError.Error()
	}
	queryError := pool.QueryRowContext(context.Background(), "SELECT word FROM words").Scan(&word)
	if closeError := errors.Join(queryError, pool.Close()); closeError != nil {
		return closeError.Error()
	}
	return word
}
