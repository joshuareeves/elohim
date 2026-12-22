package audit

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"elohim/internal/hub/database"
)

func openTestLog(test *testing.T) (*Log, *sql.DB) {
	test.Helper()
	auditDatabase, openError := database.Open(context.Background(), filepath.Join(test.TempDir(), "audit.db"))
	if openError != nil {
		test.Fatal(openError)
	}
	test.Cleanup(func() {
		if closeError := auditDatabase.Close(); closeError != nil {
			test.Error(closeError)
		}
	})
	if migrateError := database.MigrateAudit(context.Background(), auditDatabase, database.AuditMigrations(), slog.New(slog.DiscardHandler)); migrateError != nil {
		test.Fatal(migrateError)
	}
	return New(auditDatabase), auditDatabase
}

// AC-16: every typed field round-trips, the time is UTC and set on append,
// and details are stored as JSON.
func TestAppendThenReadRoundTripsEveryField(test *testing.T) {
	testContext := context.Background()
	auditLog, _ := openTestLog(test)
	entry := Entry{
		ActorType:  ActorUser,
		ActorID:    "user-7",
		ActorName:  "josh",
		Action:     "machine.registered",
		TargetType: "machine",
		TargetID:   "machine-3",
		TargetName: "nas",
		Result:     ResultFailure,
		SourceIP:   "192.168.1.20",
		SessionID:  "session-9",
		Details:    map[string]any{"port": float64(7475), "reason": "duplicate"},
	}
	before := time.Now().UTC()

	if appendError := auditLog.Append(testContext, entry); appendError != nil {
		test.Fatal(appendError)
	}
	records, readError := auditLog.Read(testContext, 0, 10)
	if readError != nil {
		test.Fatal(readError)
	}

	if len(records) != 1 {
		test.Fatalf("%d records, want 1", len(records))
	}
	record := records[0]
	if !reflect.DeepEqual(record.Entry, entry) {
		test.Errorf("read back %+v, want %+v", record.Entry, entry)
	}
	if record.Time.Location() != time.UTC || record.Time.Before(before) || record.Time.After(time.Now().UTC()) {
		test.Errorf("time %v, want the UTC time of the append", record.Time)
	}
	if record.ID < 1 {
		test.Errorf("ID %d, want a positive ID", record.ID)
	}
}

// AC-15 (accounts-and-sessions): entries that belong together are all recorded,
// in order, or none is.
func TestAppendAllRecordsAllEntriesOrNone(test *testing.T) {
	testContext := context.Background()
	auditLog, _ := openTestLog(test)
	firstEntry := Entry{ActorType: ActorSystem, Action: "first.done", Result: ResultSuccess, Details: map[string]any{}}
	secondEntry := Entry{ActorType: ActorSystem, Action: "second.done", Result: ResultSuccess, Details: map[string]any{}}
	if appendError := auditLog.AppendAll(testContext, []Entry{firstEntry, {Action: "unknown.actor"}}); appendError == nil {
		test.Error("an entry without an actor type is accepted")
	}
	if appendError := auditLog.AppendAll(testContext, []Entry{firstEntry, secondEntry}); appendError != nil {
		test.Error(appendError)
	}
	records, readError := auditLog.Read(testContext, 0, 10)
	if readError != nil {
		test.Fatal(readError)
	}
	if len(records) != 2 || !reflect.DeepEqual(records[0].Entry, firstEntry) || !reflect.DeepEqual(records[1].Entry, secondEntry) {
		test.Errorf("recorded %+v, want the two entries of the second call", records)
	}
}

// AC-16: entries without details read back with empty, non-nil details.
func TestAppendWithoutDetailsStoresAnEmptyObject(test *testing.T) {
	testContext := context.Background()
	auditLog, auditDatabase := openTestLog(test)
	if appendError := auditLog.Append(testContext, Entry{ActorType: ActorSystem, Action: "hub.started", Result: ResultSuccess}); appendError != nil {
		test.Fatal(appendError)
	}
	var details string
	if scanError := auditDatabase.QueryRowContext(testContext, "SELECT details FROM audit_entries").Scan(&details); scanError != nil {
		test.Fatal(scanError)
	}
	records, readError := auditLog.Read(testContext, 0, 10)
	if readError != nil {
		test.Fatal(readError)
	}
	if details != "{}" || records[0].Details == nil || len(records[0].Details) != 0 {
		test.Errorf("stored details %q, read %v; want {} and an empty map", details, records[0].Details)
	}
}

// AC-16: an unknown actor type or result, or a missing action, is refused.
func TestAppendRefusesInvalidEntries(test *testing.T) {
	auditLog, _ := openTestLog(test)
	cases := map[string]Entry{
		"unknown actor type":         {ActorType: "robot", Action: "x.done", Result: ResultSuccess},
		"unknown result":             {ActorType: ActorSystem, Action: "x.done", Result: "maybe"},
		"missing action":             {ActorType: ActorSystem, Result: ResultSuccess},
		"a user without an ID":       {ActorType: ActorUser, SessionID: "session-9", Action: "x.done", Result: ResultSuccess},
		"a user without a session":   {ActorType: ActorUser, ActorID: "user-7", Action: "x.done", Result: ResultSuccess},
		"the entry of a zero caller": Entry{Action: "x.done", Result: ResultSuccess}.By(Caller{}),
		"unencodable detail":         {ActorType: ActorSystem, Action: "x.done", Result: ResultSuccess, Details: map[string]any{"channel": make(chan int)}},
	}
	for name, entry := range cases {
		test.Run(name, func(test *testing.T) {
			if appendError := auditLog.Append(context.Background(), entry); appendError == nil {
				test.Error("Append accepted an invalid entry")
			}
		})
	}
	if records, readError := auditLog.Read(context.Background(), 0, 10); readError != nil || len(records) != 0 {
		test.Errorf("%d records after refused appends (%v), want none", len(records), readError)
	}
}

// m2/accounts-and-sessions AC-10: the entry of a caller has the user, the session
// and the address, and keeps the rest.
func TestTheCallerIsTheActorOfAnEntry(test *testing.T) {
	caller := Caller{UserID: "user-7", Username: "maple", SessionID: "session-9", SourceIP: "192.0.2.7"}
	entry := Entry{Action: "x.done", TargetID: "x-1", Result: ResultSuccess}.By(caller)
	want := Entry{
		ActorType: ActorUser, ActorID: "user-7", ActorName: "maple", Action: "x.done", TargetID: "x-1",
		Result: ResultSuccess, SourceIP: "192.0.2.7", SessionID: "session-9",
	}
	if !reflect.DeepEqual(entry, want) {
		test.Errorf("the entry is %+v, want %+v", entry, want)
	}
}

// AC-16: Read pages oldest first after a given ID, up to a limit.
func TestReadPagesInOrder(test *testing.T) {
	testContext := context.Background()
	auditLog, _ := openTestLog(test)
	actions := []string{"first.done", "second.done", "third.done"}
	for _, action := range actions {
		if appendError := auditLog.Append(testContext, Entry{ActorType: ActorSystem, Action: action, Result: ResultSuccess}); appendError != nil {
			test.Fatal(appendError)
		}
	}

	firstPage, firstError := auditLog.Read(testContext, 0, 2)
	if firstError != nil || len(firstPage) != 2 || firstPage[0].Action != "first.done" || firstPage[1].Action != "second.done" {
		test.Fatalf("first page %+v (%v), want the first two entries", firstPage, firstError)
	}
	secondPage, secondError := auditLog.Read(testContext, firstPage[1].ID, 2)
	if secondError != nil || len(secondPage) != 1 || secondPage[0].Action != "third.done" {
		test.Errorf("second page %+v (%v), want the third entry", secondPage, secondError)
	}
	if _, limitError := auditLog.Read(testContext, 0, 0); limitError == nil {
		test.Error("Read accepted a limit of 0")
	}
}

// AC-16: the table has the fixed typed columns and no foreign keys.
func TestAuditTableHasFixedTypedColumnsAndNoForeignKeys(test *testing.T) {
	testContext := context.Background()
	_, auditDatabase := openTestLog(test)

	rows, queryError := auditDatabase.QueryContext(testContext, "SELECT name, type FROM pragma_table_info('audit_entries') ORDER BY cid")
	if queryError != nil {
		test.Fatal(queryError)
	}
	defer func() {
		if closeError := rows.Close(); closeError != nil {
			test.Error(closeError)
		}
	}()
	var columns []string
	for rows.Next() {
		var name, columnType string
		if scanError := rows.Scan(&name, &columnType); scanError != nil {
			test.Fatal(scanError)
		}
		columns = append(columns, fmt.Sprintf("%s %s", name, columnType))
	}
	if rowsError := rows.Err(); rowsError != nil {
		test.Fatal(rowsError)
	}
	want := []string{
		"id INTEGER", "occurred_at TEXT", "actor_type TEXT", "actor_id TEXT", "actor_name TEXT", "action TEXT",
		"target_type TEXT", "target_id TEXT", "target_name TEXT", "result TEXT", "source_ip TEXT", "session_id TEXT", "details TEXT",
	}
	if !slices.Equal(columns, want) {
		test.Errorf("columns %v, want %v", columns, want)
	}

	var foreignKeys int
	if scanError := auditDatabase.QueryRowContext(testContext, "SELECT COUNT(*) FROM pragma_foreign_key_list('audit_entries')").Scan(&foreignKeys); scanError != nil {
		test.Fatal(scanError)
	}
	if foreignKeys != 0 {
		test.Errorf("%d foreign keys, want none (references are by value)", foreignKeys)
	}
}

// AC-16: the log can only append and read; nothing updates or deletes.
func TestLogExposesOnlyAppendAndRead(test *testing.T) {
	logType := reflect.TypeFor[*Log]()
	methods := make([]string, 0, logType.NumMethod())
	for methodIndex := range logType.NumMethod() {
		methods = append(methods, logType.Method(methodIndex).Name)
	}
	if want := []string{"Append", "AppendAll", "Read"}; !slices.Equal(methods, want) {
		test.Errorf("Log methods %v, want only %v", methods, want)
	}
}

// AC-16: one Read returns at most MaxPageSize records, whatever limit the
// caller passes, so a page is always bounded.
func TestReadCapsThePageSize(test *testing.T) {
	testContext := context.Background()
	auditLog, auditDatabase := openTestLog(test)
	// One statement inserts more than a page of entries.
	_, insertError := auditDatabase.ExecContext(testContext, `
		WITH RECURSIVE counter (number) AS (SELECT 1 UNION ALL SELECT number + 1 FROM counter WHERE number < ?)
		INSERT INTO audit_entries (occurred_at, actor_type, action, result)
		SELECT '2026-12-17T00:00:00.000000000Z', 'system', 'test.done', 'success' FROM counter`, MaxPageSize+5)
	if insertError != nil {
		test.Fatal(insertError)
	}

	records, readError := auditLog.Read(testContext, 0, MaxPageSize*10)

	if readError != nil || len(records) != MaxPageSize {
		test.Errorf("Read returned %d records (%v), want the cap, %d", len(records), readError, MaxPageSize)
	}
}
