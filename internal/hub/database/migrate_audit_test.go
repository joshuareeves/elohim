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

	"elohim/internal/hub/database/databasetest"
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
	checkNewerSchemaWarning(test, logs.Bytes())
}

// checkNewerSchemaWarning fails the test unless logs is one warning that a database has version 3
// and the hub knows version 2.
func checkNewerSchemaWarning(test *testing.T, logs []byte) {
	test.Helper()
	var warning map[string]any
	if decodeError := json.Unmarshal(logs, &warning); decodeError != nil {
		test.Fatalf("log %q isn't one JSON line: %v", logs, decodeError)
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

// AC-15, and AC-1 of m2/upgrade: every migration of audit.db and metrics.db is additive. So is the
// made-up one that other tests take for a newer hub's.
func TestAuditAndMetricsMigrationsAreAdditiveOnly(test *testing.T) {
	for name, migrations := range map[string]fs.FS{
		"audit": AuditMigrations(), "metrics": MetricsMigrations(), "made-up metrics": databasetest.NewerMetricsMigrations(test, MetricsMigrations()),
	} {
		if problems := nonAdditiveChanges(test, migrations); len(problems) != 0 {
			test.Errorf("%s migrations must only add (ARCHITECTURE.md §10.1):\n%s", name, strings.Join(problems, "\n"))
		}
	}
}

// AC-15, and AC-1 of m2/upgrade: the additive check itself catches every
// forbidden change, and accepts the allowed ones.
func TestNonAdditiveChangesCatchesForbiddenMigrations(test *testing.T) {
	baseline := "-- +goose Up\nCREATE TABLE entries (id INTEGER PRIMARY KEY, action TEXT NOT NULL, note TEXT);\nCREATE TABLE Owners (id INTEGER PRIMARY KEY);\n"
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

		{"add columns with numbers as defaults", "ALTER TABLE entries ADD COLUMN size INTEGER NOT NULL DEFAULT -1; ALTER TABLE entries ADD COLUMN share REAL DEFAULT 0.5;", false},
		{"add an index of two columns", "CREATE INDEX entries_action ON entries(action, note DESC);", false},
		{"add a table with a unique column", "CREATE TABLE certificates (serial TEXT NOT NULL UNIQUE) STRICT;", false},
		{"add a table that refers to another new one",
			"CREATE TABLE certificates (id INTEGER PRIMARY KEY); CREATE TABLE renewals (certificate_id INTEGER REFERENCES certificates (id)) STRICT;", false},

		// These change old data.
		{"change rows", "UPDATE entries SET note = '' WHERE note IS NULL;", true},
		{"change rows after a WITH", "WITH empty AS (SELECT id FROM entries) UPDATE entries SET note = '' WHERE id IN empty;", true},
		{"delete rows", "DELETE FROM entries WHERE note IS NULL;", true},
		{"replace rows", "REPLACE INTO entries (id, action) VALUES (1, 'replaced');", true},
		{"add rows", "INSERT INTO entries (action) VALUES ('added');", true},
		{"add rows to a new table", "CREATE TABLE notes (note TEXT); INSERT INTO notes SELECT note FROM entries;", true},

		// These can make an older hub's writes fail, or change what they do.
		{"add a unique index", "CREATE UNIQUE INDEX entries_action ON entries (action);", true},
		{"add an index of what a function returns", "CREATE INDEX entries_source ON entries (json_extract(note, '$.source'));", true},
		{"add an index with a condition", "CREATE INDEX entries_note ON entries (note) WHERE json_extract(note, '$.source') = 1;", true},
		{"add a trigger", "CREATE TRIGGER entries_added AFTER INSERT ON entries BEGIN SELECT RAISE(ABORT, 'refused'); END;", true},
		{"add a NOT NULL column with NULL as its default", "ALTER TABLE entries ADD COLUMN source TEXT NOT NULL DEFAULT NULL;", true},
		{"add a column with a default of another type", "ALTER TABLE entries ADD COLUMN size INTEGER NOT NULL DEFAULT 'none';", true},
		{"add a column with a calculated default", "ALTER TABLE entries ADD COLUMN source TEXT DEFAULT (json('{'));", true},
		{"add a column with a CHECK", "ALTER TABLE entries ADD COLUMN source TEXT CHECK (length(note) < 9);", true},
		{"add a generated column", "ALTER TABLE entries ADD COLUMN source TEXT NOT NULL AS (nullif(action, note));", true},
		{"add a unique column", "ALTER TABLE entries ADD COLUMN source TEXT UNIQUE;", true},
		{"add a column that refers to a table", "ALTER TABLE entries ADD COLUMN parent_id INTEGER REFERENCES entries (id);", true},
		{"add a table that refers to an old one", "CREATE TABLE notes (entry_id INTEGER REFERENCES entries (id));", true},
		{"add a table that refers to an old one in capitals", "CREATE TABLE notes (entry_id INTEGER, FOREIGN KEY (entry_id) references\n ENTRIES (id));", true},
		{"add a table that refers to an old one with a capital", "CREATE TABLE notes (owner_id INTEGER REFERENCES owners (id));", true},
		{"add a table that refers to an old one in quotes", `CREATE TABLE notes (entry_id INTEGER REFERENCES "entries" (id));`, true},
		{"add a table that refers to an old one in single quotes", "CREATE TABLE notes (entry_id INTEGER REFERENCES 'entries' (id));", true},
		{"add a table that refers to an old one in brackets", "CREATE TABLE notes (entry_id INTEGER REFERENCES [entries] (id));", true},
		{"add a table that refers to an old one in backticks", "CREATE TABLE notes (entry_id INTEGER REFERENCES `entries` (id));", true},
		{"add a table that refers to an old one after a comment", "CREATE TABLE notes (entry_id INTEGER REFERENCES /* the entry */ entries (id));", true},
		{"add a table that only mentions a reference", "CREATE TABLE notes (note TEXT DEFAULT 'references entries');", false},
		{"change a setting of the file", "PRAGMA user_version = 2;", true},

		// What looks like a comment or the end of a statement isn't one in a text or a name.
		{"change rows between comment signs in texts",
			"CREATE TABLE notes (note TEXT DEFAULT '/*'); UPDATE entries SET note = ''; CREATE TABLE marks (mark TEXT DEFAULT '*/');", true},
		{"change rows between comment signs in quoted names",
			`CREATE TABLE notes ("/*" TEXT); UPDATE entries SET note = ''; CREATE TABLE marks ("*/" TEXT);`, true},
		{"change rows between comment signs in names in brackets",
			"CREATE TABLE notes ([/*] TEXT); UPDATE entries SET note = ''; CREATE TABLE marks ([*/] TEXT);", true},
		{"change rows between comment signs in names in backticks",
			"CREATE TABLE notes (`/*` TEXT); UPDATE entries SET note = ''; CREATE TABLE marks (`*/` TEXT);", true},
		{"change rows after a comment with an apostrophe", "-- the hub's own\nUPDATE entries SET note = '';", true},
		{"add a column with signs in its default", "ALTER TABLE entries ADD COLUMN source TEXT NOT NULL DEFAULT 'it''s; -- /*';", false},

		// Nothing older would notice, but it isn't among what may be added.
		{"add a view", "CREATE VIEW notes AS SELECT note FROM entries;", true},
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

// AC-15: a table's stored definition may only gain columns after its last one,
// as ALTER TABLE ADD COLUMN writes them; anything else is a rebuild.
func TestDefinitionOnlyAppendsColumns(test *testing.T) {
	const (
		plain          = "CREATE TABLE entries (\n    id INTEGER PRIMARY KEY,\n    note TEXT\n) STRICT"
		withConstraint = "CREATE TABLE entries (\n    id INTEGER,\n    note TEXT CHECK (note IN ('a', 'b')),\n    PRIMARY KEY (id)\n) STRICT, WITHOUT ROWID"
		withComment    = "CREATE TABLE entries (\n    id INTEGER, -- a) the key\n    note TEXT\n)"
		withSigns      = "CREATE TABLE entries (note TEXT CHECK (note IN ('))', 'b')))"
	)
	cases := []struct {
		name          string
		before, after string
		appends       bool
	}{
		{"unchanged", plain, plain, true},
		{"one column added", plain, "CREATE TABLE entries (\n    id INTEGER PRIMARY KEY,\n    note TEXT\n, source TEXT) STRICT", true},
		{"one column added before a constraint", withConstraint,
			"CREATE TABLE entries (\n    id INTEGER,\n    note TEXT CHECK (note IN ('a', 'b')), source TEXT,\n    PRIMARY KEY (id)\n) STRICT, WITHOUT ROWID", true},
		{"one column added after a comment with a parenthesis", withComment, "CREATE TABLE entries (\n    id INTEGER, -- a) the key\n    note TEXT\n, source TEXT)", true},
		{"a CHECK that allows more after parentheses in a text", withSigns, "CREATE TABLE entries (note TEXT CHECK (note IN ('))', 'b', 'c')))", false},
		{"a CHECK added", plain, "CREATE TABLE entries (\n    id INTEGER PRIMARY KEY,\n    note TEXT CHECK (note != '')\n) STRICT", false},
		{"a CHECK that allows more", withConstraint,
			"CREATE TABLE entries (\n    id INTEGER,\n    note TEXT CHECK (note IN ('a', 'b', 'c')),\n    PRIMARY KEY (id)\n) STRICT, WITHOUT ROWID", false},
		{"rebuilt and renamed", plain, "CREATE TABLE \"entries\" (\n    id INTEGER PRIMARY KEY,\n    note TEXT\n) STRICT", false},
		{"STRICT dropped", plain, "CREATE TABLE entries (\n    id INTEGER PRIMARY KEY,\n    note TEXT\n)", false},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			if appends := definitionOnlyAppends(testCase.before, testCase.after); appends != testCase.appends {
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

// tableShape is a table's stored definition (sqlite_schema.sql), its columns,
// and the tables that its foreign keys refer to, in lower case.
type tableShape struct {
	definition       string
	columns          map[string]columnShape
	referencedTables []string
}

// tableShapes maps each table name, in lower case since SQLite ignores the case
// too, to its shape.
type tableShapes map[string]tableShape

// nonAdditiveChanges checks migrations two ways and returns every problem:
//
//   - each file's statements: only those of additiveStatements, which catches
//     changed rows, and a table or column dropped and recreated exactly as it
//     was;
//   - the schema before and after applying each migration to a new database:
//     every table and column must remain unchanged, an existing table's
//     stored definition may only gain columns after its last, an added column
//     must be nullable or have a default, and an added table must not refer to
//     one from before.
func nonAdditiveChanges(test *testing.T, migrations fs.FS) []string {
	test.Helper()
	problems := forbiddenStatements(test, migrations)

	testContext := context.Background()
	pool := openForTest(test, filepath.Join(test.TempDir(), "migrated.db"))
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

// textsAndComments matches what SQLite takes as a whole, whatever signs are in it:
// texts in single quotes, names in double quotes, backticks or brackets, --
// comments (to the end of the line, including goose's annotations) and /* */
// comments, which may span lines.
var textsAndComments = regexp.MustCompile("'[^']*'|\"[^\"]*\"|`[^`]*`|\\[[^\\]]*\\]|--[^\\n]*|/\\*[\\s\\S]*?\\*/")

// withoutTextsAndComments returns script with a space for each comment, and with
// texts and quoted names emptied.
func withoutTextsAndComments(script string) string {
	return textsAndComments.ReplaceAllStringFunc(script, func(match string) string {
		if match[0] == '-' || match[0] == '/' {
			return " "
		}
		return match[:1] + match[len(match)-1:]
	})
}

// additiveStatements matches the only statements an additive migration may run,
// as forbiddenStatements normalizes them: without comments and what is in quotes,
// in upper case and with single spaces. A harmless one written in another way is
// flagged too; such a migration gets a second look rather than slipping through.
//
//   - A new table.
//   - An index of whole columns, for all rows. A unique one can refuse what an
//     older hub writes, and so can a function in it that fails.
//   - A column without a default, which is empty in the rows that an older hub
//     writes, or with a constant that fits its type. Any constraint but NOT NULL
//     can refuse those rows.
var additiveStatements = regexp.MustCompile(`^(` + strings.Join([]string{
	`CREATE TABLE \w+ ?\(.+\)[\w, ]*`,
	`CREATE INDEX \w+ ON \w+ ?\([\w, ]+\)`,
	`ALTER TABLE \w+ ADD (COLUMN )?\w+ (TEXT|INTEGER|REAL|BLOB)`,
	`ALTER TABLE \w+ ADD (COLUMN )?\w+ TEXT (NOT NULL )?DEFAULT ('')+`,
	`ALTER TABLE \w+ ADD (COLUMN )?\w+ INTEGER (NOT NULL )?DEFAULT -?\d+`,
	`ALTER TABLE \w+ ADD (COLUMN )?\w+ REAL (NOT NULL )?DEFAULT -?\d+(\.\d+)?`,
}, "|") + `)$`)

// forbiddenStatements returns each statement, in every .sql file of
// migrations, that isn't one of additiveStatements.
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
		for _, statement := range strings.Split(withoutTextsAndComments(string(content)), ";") {
			normalized := strings.ToUpper(strings.Join(strings.Fields(statement), " "))
			if normalized != "" && !additiveStatements.MatchString(normalized) {
				problems = append(problems, fmt.Sprintf("%s runs %q, which isn't additive", name, normalized))
			}
		}
	}
	return problems
}

func compareShapes(migration string, before, after tableShapes) []string {
	var problems []string
	for table, shapeAfter := range after {
		if _, existed := before[table]; existed {
			continue
		}
		for _, referencedTable := range shapeAfter.referencedTables {
			if _, existed := before[referencedTable]; existed {
				problems = append(problems, fmt.Sprintf("%s adds table %s with a foreign key to %s, whose rows an older hub then can't delete", migration, table, referencedTable))
			}
		}
	}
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

// definitionOnlyAppends reports whether after is before, or before with columns
// inserted in one place in its list of columns, which is how SQLite rewrites a
// table's stored definition for ALTER TABLE ADD COLUMN: after the last column,
// and ahead of the constraints of the table if it has any.
func definitionOnlyAppends(before, after string) bool {
	if after == before {
		return true
	}
	if len(after) <= len(before) {
		return false
	}
	// Of the same length, so that only the parentheses that count are left.
	signs := textsAndComments.ReplaceAllStringFunc(before, func(match string) string { return strings.Repeat(" ", len(match)) })
	depth := 0 // of parentheses; the list of columns is at 1
	for position := range len(before) {
		if depth == 1 && after[position] == ',' && strings.HasSuffix(after, before[position:]) {
			return true
		}
		if after[position] != before[position] {
			return false
		}
		switch signs[position] {
		case '(':
			depth++
		case ')':
			depth--
		}
	}
	return false
}

// readTableShapes reads the shape of every table except SQLite's and goose's own.
func readTableShapes(test *testing.T, pool *sql.DB) tableShapes {
	test.Helper()
	rows, queryError := pool.QueryContext(context.Background(), `
		SELECT lower(tables.name), tables.sql, (SELECT json_group_array(lower("table")) FROM pragma_foreign_key_list(tables.name)),
			columns.name, columns.type, columns."notnull", columns.dflt_value, columns.pk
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
		var table, definition, referencedTables, column string
		var shape columnShape
		if scanError := rows.Scan(&table, &definition, &referencedTables, &column, &shape.columnType, &shape.notNull, &shape.defaultValue, &shape.primaryKey); scanError != nil {
			test.Fatal(scanError)
		}
		existing, found := shapes[table]
		if !found {
			existing = tableShape{definition: definition, columns: map[string]columnShape{}}
			if decodeError := json.Unmarshal([]byte(referencedTables), &existing.referencedTables); decodeError != nil {
				test.Fatal(decodeError)
			}
			shapes[table] = existing
		}
		existing.columns[column] = shape
	}
	if rowsError := rows.Err(); rowsError != nil {
		test.Fatal(rowsError)
	}
	return shapes
}
