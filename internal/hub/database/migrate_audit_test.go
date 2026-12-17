package database

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/pressly/goose/v3"
)

// AC-14: the embedded audit migrations apply to a new audit.db, which is in
// WAL mode.
func TestAuditMigrationsApplyToANewDatabase(test *testing.T) {
	testContext := context.Background()
	pool := openForTest(test, filepath.Join(test.TempDir(), "audit.db"))

	if migrateError := MigrateAudit(testContext, pool, AuditMigrations(), discardLogger()); migrateError != nil {
		test.Fatal(migrateError)
	}

	if version := schemaVersion(test, pool); version < 1 {
		test.Errorf("schema version %d, want the audit migrations applied", version)
	}
	var journalMode string
	if scanError := pool.QueryRowContext(testContext, "PRAGMA journal_mode").Scan(&journalMode); scanError != nil {
		test.Fatal(scanError)
	}
	if journalMode != "wal" {
		test.Errorf("journal mode %s, want wal", journalMode)
	}
}

// AC-14: a newer audit schema is used as it is: no error, a warning naming
// both versions, and nothing changed.
func TestMigrateAuditAcceptsANewerSchema(test *testing.T) {
	testContext := context.Background()
	pool := openForTest(test, filepath.Join(test.TempDir(), "audit.db"))
	if migrateError := MigrateAudit(testContext, pool, fixtureMigrations(3), discardLogger()); migrateError != nil {
		test.Fatal(migrateError)
	}
	var logs bytes.Buffer

	migrateError := MigrateAudit(testContext, pool, fixtureMigrations(2), slog.New(slog.NewJSONHandler(&logs, nil)))

	if migrateError != nil {
		test.Fatalf("MigrateAudit refused a newer schema: %v", migrateError)
	}
	if version := schemaVersion(test, pool); version != 3 {
		test.Errorf("schema version %d, want 3 (unchanged)", version)
	}
	var warning map[string]any
	if decodeError := json.Unmarshal(logs.Bytes(), &warning); decodeError != nil {
		test.Fatalf("log %q isn't one JSON line: %v", logs.String(), decodeError)
	}
	if warning["level"] != "WARN" || warning["schema_version"] != float64(3) || warning["newest_known_version"] != float64(2) {
		test.Errorf("log %v, want a warning with both versions", warning)
	}
}

// AC-14: pending audit migrations are applied without a snapshot.
func TestMigrateAuditAppliesPendingMigrations(test *testing.T) {
	pool := openForTest(test, filepath.Join(test.TempDir(), "audit.db"))
	if migrateError := MigrateAudit(context.Background(), pool, fixtureMigrations(1), discardLogger()); migrateError != nil {
		test.Fatal(migrateError)
	}
	if migrateError := MigrateAudit(context.Background(), pool, fixtureMigrations(3), discardLogger()); migrateError != nil {
		test.Fatal(migrateError)
	}
	if version := schemaVersion(test, pool); version != 3 {
		test.Errorf("schema version %d, want 3", version)
	}
}

// AC-15: every audit migration is additive.
func TestAuditMigrationsAreAdditiveOnly(test *testing.T) {
	if problems := nonAdditiveChanges(test, AuditMigrations()); len(problems) != 0 {
		test.Errorf("audit migrations must only add (ARCHITECTURE.md §10.1):\n%s", strings.Join(problems, "\n"))
	}
}

// AC-15: the additive check itself catches every forbidden change, and
// accepts the allowed ones.
func TestNonAdditiveChangesCatchesForbiddenMigrations(test *testing.T) {
	baseline := "-- +goose Up\nCREATE TABLE entries (id INTEGER PRIMARY KEY, action TEXT NOT NULL, note TEXT);\n"
	cases := []struct {
		name      string
		migration string
		forbidden bool
	}{
		{"add a nullable column", "ALTER TABLE entries ADD COLUMN source TEXT;", false},
		{"add a NOT NULL column with a default", "ALTER TABLE entries ADD COLUMN source TEXT NOT NULL DEFAULT '';", false},
		{"add two columns in two statements", "ALTER TABLE entries ADD COLUMN source TEXT;\nALTER TABLE entries ADD session TEXT;", false},
		{"add a table", "CREATE TABLE certificates (serial TEXT PRIMARY KEY);", false},
		{"add an index", "CREATE INDEX entries_action ON entries (action);", false},
		{"drop a table", "DROP TABLE entries;", true},
		{"rename a table", "ALTER TABLE entries RENAME TO old_entries;", true},
		{"drop a column", "ALTER TABLE entries DROP COLUMN note;", true},
		{"rename a column", "ALTER TABLE entries RENAME COLUMN note TO remark;", true},
		{"alter a column by rebuilding the table",
			"CREATE TABLE rebuilt (id INTEGER PRIMARY KEY, action TEXT NOT NULL, note BLOB); INSERT INTO rebuilt SELECT * FROM entries; DROP TABLE entries; ALTER TABLE rebuilt RENAME TO entries;", true},
		{"add a NOT NULL column without a default by rebuilding the table",
			"CREATE TABLE rebuilt (id INTEGER PRIMARY KEY, action TEXT NOT NULL, note TEXT, source TEXT NOT NULL); DROP TABLE entries; ALTER TABLE rebuilt RENAME TO entries;", true},
		{"drop and recreate the table", "DROP TABLE entries; CREATE TABLE entries (id INTEGER PRIMARY KEY, action TEXT NOT NULL, note TEXT);", true},
		{"drop and re-add a column", "ALTER TABLE entries DROP COLUMN note; ALTER TABLE entries ADD COLUMN note TEXT;", true},
		{"rebuild adding a CHECK with the same columns",
			"CREATE TABLE rebuilt (id INTEGER PRIMARY KEY, action TEXT NOT NULL CHECK (action != ''), note TEXT); INSERT INTO rebuilt SELECT * FROM entries; DROP TABLE entries; ALTER TABLE rebuilt RENAME TO entries;", true},
		{"lower-case drop over several lines", "drop\n  table\n  entries;", true},
		// Recreated exactly, so only the statement check can catch these.
		{"drop and recreate a table behind a block comment",
			"/* tidy up */ DROP TABLE entries; CREATE TABLE entries (id INTEGER PRIMARY KEY, action TEXT NOT NULL, note TEXT);", true},
		{"drop and re-add a column behind a block comment",
			"/* tidy\n up */ ALTER TABLE entries DROP COLUMN note; ALTER TABLE entries ADD COLUMN note TEXT;", true},
		{"a block comment before an allowed change", "/* the source host */ ALTER TABLE entries ADD COLUMN source TEXT;", false},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			migrations := fstest.MapFS{
				"00001_baseline.sql": &fstest.MapFile{Data: []byte(baseline)},
				"00002_change.sql":   &fstest.MapFile{Data: fmt.Appendf(nil, "-- +goose Up\n%s\n", testCase.migration)},
			}
			problems := nonAdditiveChanges(test, migrations)
			if testCase.forbidden && len(problems) == 0 {
				test.Error("a forbidden migration passed the additive check")
			}
			if !testCase.forbidden && len(problems) != 0 {
				test.Errorf("an additive migration was flagged: %v", problems)
			}
		})
	}
}

// AC-15: a table's stored definition may only gain columns at its end, as
// ALTER TABLE ADD COLUMN writes them; anything else is a rebuild.
func TestDefinitionOnlyAppendsColumns(test *testing.T) {
	before := "CREATE TABLE entries (\n    id INTEGER PRIMARY KEY,\n    note TEXT\n) STRICT"
	cases := []struct {
		name    string
		after   string
		appends bool
	}{
		{"unchanged", before, true},
		{"one column added", "CREATE TABLE entries (\n    id INTEGER PRIMARY KEY,\n    note TEXT\n, source TEXT) STRICT", true},
		{"a CHECK added", "CREATE TABLE entries (\n    id INTEGER PRIMARY KEY,\n    note TEXT CHECK (note != '')\n) STRICT", false},
		{"rebuilt and renamed", "CREATE TABLE \"entries\" (\n    id INTEGER PRIMARY KEY,\n    note TEXT\n) STRICT", false},
		{"STRICT dropped", "CREATE TABLE entries (\n    id INTEGER PRIMARY KEY,\n    note TEXT\n)", false},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			if appends := definitionOnlyAppends(before, testCase.after); appends != testCase.appends {
				test.Errorf("definitionOnlyAppends = %v, want %v", appends, testCase.appends)
			}
		})
	}
}

// columnShape is everything about a column that an additive migration must
// leave alone.
type columnShape struct {
	columnType   string
	notNull      bool
	defaultValue sql.NullString
	primaryKey   int
}

// tableShape is a table's stored definition (sqlite_schema.sql) and its
// columns.
type tableShape struct {
	definition string
	columns    map[string]columnShape
}

// tableShapes maps each table name to its shape.
type tableShapes map[string]tableShape

// nonAdditiveChanges checks migrations two ways and returns every problem:
//
//   - each file's statements: no DROP, no RENAME, and no ALTER TABLE other
//     than ADD COLUMN, which catches a table or column dropped and recreated
//     exactly as it was;
//   - the schema before and after applying each migration to a new database:
//     every table and column must remain unchanged, an existing table's
//     stored definition may only gain columns at its end, and an added column
//     must be nullable or have a default.
func nonAdditiveChanges(test *testing.T, migrations fs.FS) []string {
	test.Helper()
	problems := forbiddenStatements(test, migrations)

	testContext := context.Background()
	pool := openForTest(test, filepath.Join(test.TempDir(), "audit.db"))
	provider, providerError := goose.NewProvider(goose.DialectSQLite3, pool, migrations)
	if providerError != nil {
		test.Fatal(providerError)
	}
	before := readTableShapes(test, pool)
	for {
		result, upError := provider.UpByOne(testContext)
		if errors.Is(upError, goose.ErrNoNextVersion) {
			return problems
		}
		if upError != nil {
			return append(problems, fmt.Sprintf("applying a migration failed: %v", upError))
		}
		after := readTableShapes(test, pool)
		problems = append(problems, compareShapes(result.Source.Path, before, after)...)
		before = after
	}
}

// migrationComments matches -- comments (to the end of the line, including
// goose's annotations) and /* */ comments, which may span lines.
var migrationComments = regexp.MustCompile(`--[^\n]*|/\*[\s\S]*?\*/`)

// destructiveKeywords are forbidden anywhere in a statement, not only at its
// start. A string literal containing one is flagged too; such a migration
// gets a second look rather than slipping through.
var destructiveKeywords = regexp.MustCompile(`\b(DROP|RENAME)\b`)

// allowedAlter is the only ALTER TABLE an additive migration may run.
var allowedAlter = regexp.MustCompile(`^ALTER TABLE \S+ ADD (COLUMN )?\S`)

// forbiddenStatements returns each statement, in every .sql file of
// migrations, that drops, renames or alters rather than adds.
func forbiddenStatements(test *testing.T, migrations fs.FS) []string {
	test.Helper()
	names, globError := fs.Glob(migrations, "*.sql")
	if globError != nil {
		test.Fatal(globError)
	}
	var problems []string
	for _, name := range names {
		content, readError := fs.ReadFile(migrations, name)
		if readError != nil {
			test.Fatal(readError)
		}
		withoutComments := migrationComments.ReplaceAllString(string(content), " ")
		for _, statement := range strings.Split(withoutComments, ";") {
			normalized := strings.ToUpper(strings.Join(strings.Fields(statement), " "))
			isAlter := strings.HasPrefix(normalized, "ALTER ")
			if destructiveKeywords.MatchString(normalized) || (isAlter && !allowedAlter.MatchString(normalized)) {
				problems = append(problems, fmt.Sprintf("%s runs %q, which isn't additive", name, normalized))
			}
		}
	}
	return problems
}

func compareShapes(migration string, before, after tableShapes) []string {
	var problems []string
	for table, shapeBefore := range before {
		shapeAfter, tableKept := after[table]
		if !tableKept {
			problems = append(problems, fmt.Sprintf("%s drops or renames table %s", migration, table))
			continue
		}
		if !definitionOnlyAppends(shapeBefore.definition, shapeAfter.definition) {
			problems = append(problems, fmt.Sprintf("%s changes the definition of table %s beyond adding columns", migration, table))
		}
		for column, columnBefore := range shapeBefore.columns {
			columnAfter, columnKept := shapeAfter.columns[column]
			if !columnKept {
				problems = append(problems, fmt.Sprintf("%s drops or renames column %s.%s", migration, table, column))
			} else if columnAfter != columnBefore {
				problems = append(problems, fmt.Sprintf("%s alters column %s.%s", migration, table, column))
			}
		}
		for column, columnAfter := range shapeAfter.columns {
			if _, existed := shapeBefore.columns[column]; !existed && columnAfter.notNull && !columnAfter.defaultValue.Valid {
				problems = append(problems, fmt.Sprintf("%s adds column %s.%s as NOT NULL without a default", migration, table, column))
			}
		}
	}
	return problems
}

// definitionOnlyAppends reports whether after is before, or before with
// columns inserted ahead of its last ')', which is exactly how SQLite
// rewrites a table's stored definition for ALTER TABLE ADD COLUMN.
func definitionOnlyAppends(before, after string) bool {
	if after == before {
		return true
	}
	closing := strings.LastIndex(before, ")")
	if closing < 0 {
		return false
	}
	head, tail := before[:closing], before[closing:]
	if len(after) <= len(before) || !strings.HasPrefix(after, head) || !strings.HasSuffix(after, tail) {
		return false
	}
	return strings.HasPrefix(strings.TrimSpace(after[len(head):]), ",")
}

// readTableShapes reads the definition and columns of every table except
// SQLite's and goose's own.
func readTableShapes(test *testing.T, pool *sql.DB) tableShapes {
	test.Helper()
	rows, queryError := pool.QueryContext(context.Background(), `
		SELECT tables.name, tables.sql, columns.name, columns.type, columns."notnull", columns.dflt_value, columns.pk
		FROM sqlite_schema AS tables, pragma_table_info(tables.name) AS columns
		WHERE tables.type = 'table' AND tables.name NOT LIKE 'sqlite_%' AND tables.name != 'goose_db_version'`)
	if queryError != nil {
		test.Fatal(queryError)
	}
	defer func() {
		if closeError := rows.Close(); closeError != nil {
			test.Error(closeError)
		}
	}()
	shapes := tableShapes{}
	for rows.Next() {
		var table, definition, column string
		var shape columnShape
		if scanError := rows.Scan(&table, &definition, &column, &shape.columnType, &shape.notNull, &shape.defaultValue, &shape.primaryKey); scanError != nil {
			test.Fatal(scanError)
		}
		existing, found := shapes[table]
		if !found {
			existing = tableShape{definition: definition, columns: map[string]columnShape{}}
			shapes[table] = existing
		}
		existing.columns[column] = shape
	}
	if rowsError := rows.Err(); rowsError != nil {
		test.Fatal(rowsError)
	}
	return shapes
}
