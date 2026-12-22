// Package audit is the hub's audit log in audit.db (ARCHITECTURE.md §10.1,
// §10.3): an append-only record of security-relevant actions. It can append
// entries and read them back, nothing else; purging arrives in M2.
package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"elohim/internal/hub/database"
)

// timeLayout is a fixed-width UTC timestamp, so the stored text sorts in time
// order.
const timeLayout = "2006-01-02T15:04:05.000000000Z"

// ActorType says who performed an action.
type ActorType string

const (
	// ActorUser is a signed-in user; the entry's actor ID and name are theirs.
	ActorUser ActorType = "user"
	// ActorSystem is the hub acting on its own, e.g. at first start.
	ActorSystem ActorType = "system"
	// ActorAnonymous is whoever fails to sign in or to set the hub up, and in
	// entries from M1, which had no users, whoever called the API: the entry has
	// no actor ID or name, only the source IP.
	ActorAnonymous ActorType = "anonymous"
)

// actorTypes are the accepted actor types. They're checked here rather than
// with a CHECK constraint, because adding one to a constraint would mean
// rebuilding the table, which the additive-only audit schema doesn't allow.
var actorTypes = map[ActorType]struct{}{ActorUser: {}, ActorSystem: {}, ActorAnonymous: {}}

// Result is the outcome of an audited action.
type Result string

const (
	// ResultSuccess means the action was carried out.
	ResultSuccess Result = "success"
	// ResultFailure means it was attempted and refused or failed.
	ResultFailure Result = "failure"
)

var results = map[Result]struct{}{ResultSuccess: {}, ResultFailure: {}}

// Entry is what a caller records. References to users, machines and other
// objects are by value (ID and name at the time), since an entry outlives
// what it mentions. Empty strings mean "not applicable" (a system action has
// no source IP or session). Details holds action-specific data and must never
// contain secrets or key material.
type Entry struct {
	ActorType  ActorType
	ActorID    string
	ActorName  string
	Action     string
	TargetType string
	TargetID   string
	TargetName string
	Result     Result
	SourceIP   string
	SessionID  string
	Details    map[string]any
}

// Caller is the user whose request an operation carries out. Whatever audits what
// it does for a request takes one as a parameter of its own, so that nobody can
// forget to say whose request it is.
type Caller struct {
	UserID    string
	Username  string
	SessionID string
	// SourceIP is the address that the request came from, or "" if it isn't known.
	SourceIP string
}

// Check returns an error for a Caller without a user or a session, such as the
// zero one. By's entries are checked by Append, so only an operation that does
// something before it appends its entry calls this itself.
func (caller Caller) Check() error {
	if caller.UserID == "" || caller.SessionID == "" {
		return errors.New("the caller has no user or no session")
	}
	return nil
}

// By returns entry with caller as its actor: what a user's request changes
// directly. What follows from it later is the hub's own doing (ActorSystem).
func (entry Entry) By(caller Caller) Entry {
	entry.ActorType, entry.ActorID, entry.ActorName = ActorUser, caller.UserID, caller.Username
	entry.SessionID, entry.SourceIP = caller.SessionID, caller.SourceIP
	return entry
}

// Record is an entry as stored: its ID, the time it was appended (UTC), and
// the entry itself. Details is never nil.
type Record struct {
	ID   int64
	Time time.Time
	Entry
}

// MaxPageSize is the most records one Read returns, so a page is bounded
// however large a limit the caller passes.
const MaxPageSize = 1000

// Log appends to and reads the audit log. It's safe for concurrent use.
type Log struct {
	auditDatabase *sql.DB
}

// New returns the audit log stored in auditDatabase, which must already be
// migrated (database.MigrateAudit). The caller keeps ownership of the pool.
func New(auditDatabase *sql.DB) *Log {
	return &Log{auditDatabase: auditDatabase}
}

// Append records entry, stamped with the current UTC time. An action that
// creates something durable is audited before it becomes durable (e.g.
// before its transaction commits), and fails if Append does: a failure in
// between then over-reports, never under-reports. It returns an error for an
// unknown actor type or result, a user as the actor without their ID or session,
// a missing action, details that can't be encoded as JSON, or a failed write.
func (log *Log) Append(ctx context.Context, entry Entry) error {
	return appendEntry(ctx, log.auditDatabase, entry)
}

// AppendAll is Append for entries that belong together: it records all of them
// or, if one fails, none. They become durable in one write, so how many there are
// hardly shows in the time it takes.
func (log *Log) AppendAll(ctx context.Context, entries []Entry) error {
	transactionError := database.InTransaction(ctx, log.auditDatabase, func(transaction *sql.Tx) error {
		for _, entry := range entries {
			if appendError := appendEntry(ctx, transaction, entry); appendError != nil {
				return appendError
			}
		}
		return nil
	})
	if transactionError != nil {
		return fmt.Errorf("appending %d audit entries: %w", len(entries), transactionError)
	}
	return nil
}

// statementExecutor runs a statement: the pool for Append, or a transaction for
// AppendAll.
type statementExecutor interface {
	ExecContext(ctx context.Context, query string, arguments ...any) (sql.Result, error)
}

// appendEntry is Append, through executor.
func appendEntry(ctx context.Context, executor statementExecutor, entry Entry) error {
	if _, known := actorTypes[entry.ActorType]; !known {
		return fmt.Errorf("audit entry for %q: unknown actor type %q", entry.Action, entry.ActorType)
	}
	if entry.ActorType == ActorUser {
		if callerError := (Caller{UserID: entry.ActorID, SessionID: entry.SessionID}).Check(); callerError != nil {
			return fmt.Errorf("audit entry for %q: %w", entry.Action, callerError)
		}
	}
	if _, known := results[entry.Result]; !known {
		return fmt.Errorf("audit entry for %q: unknown result %q", entry.Action, entry.Result)
	}
	if entry.Action == "" {
		return errors.New("audit entry without an action")
	}
	details := []byte("{}")
	if entry.Details != nil {
		encoded, encodeError := json.Marshal(entry.Details)
		if encodeError != nil {
			return fmt.Errorf("audit entry for %q: encoding details: %w", entry.Action, encodeError)
		}
		details = encoded
	}

	_, insertError := executor.ExecContext(ctx, `
		INSERT INTO audit_entries (occurred_at, actor_type, actor_id, actor_name, action,
			target_type, target_id, target_name, result, source_ip, session_id, details)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		time.Now().UTC().Format(timeLayout), string(entry.ActorType), entry.ActorID, entry.ActorName, entry.Action,
		entry.TargetType, entry.TargetID, entry.TargetName, string(entry.Result), entry.SourceIP, entry.SessionID, string(details))
	if insertError != nil {
		return fmt.Errorf("appending audit entry for %q: %w", entry.Action, insertError)
	}
	return nil
}

// Read returns up to limit records with an ID greater than afterID, oldest
// first. Pass 0 to start from the beginning, then the last ID seen to page
// through the log without holding it all in memory. limit must be positive;
// a limit above MaxPageSize reads MaxPageSize records.
func (log *Log) Read(ctx context.Context, afterID int64, limit int) (_ []Record, readError error) {
	if limit < 1 {
		// SQLite would read a negative LIMIT as "no limit".
		return nil, fmt.Errorf("reading audit entries: limit %d is not positive", limit)
	}
	limit = min(limit, MaxPageSize)
	rows, queryError := log.auditDatabase.QueryContext(ctx, `
		SELECT id, occurred_at, actor_type, actor_id, actor_name, action,
			target_type, target_id, target_name, result, source_ip, session_id, details
		FROM audit_entries WHERE id > ? ORDER BY id LIMIT ?`, afterID, limit)
	if queryError != nil {
		return nil, fmt.Errorf("reading audit entries: %w", queryError)
	}
	defer func() {
		if closeError := rows.Close(); closeError != nil {
			readError = errors.Join(readError, fmt.Errorf("reading audit entries: %w", closeError))
		}
	}()

	records := make([]Record, 0, limit)
	for rows.Next() {
		record, scanError := scanRecord(rows)
		if scanError != nil {
			return nil, scanError
		}
		records = append(records, record)
	}
	if rowsError := rows.Err(); rowsError != nil {
		return nil, fmt.Errorf("reading audit entries: %w", rowsError)
	}
	return records, nil
}

func scanRecord(rows *sql.Rows) (Record, error) {
	var record Record
	var occurredAt, actorType, result, details string
	scanError := rows.Scan(&record.ID, &occurredAt, &actorType, &record.ActorID, &record.ActorName, &record.Action,
		&record.TargetType, &record.TargetID, &record.TargetName, &result, &record.SourceIP, &record.SessionID, &details)
	if scanError != nil {
		return Record{}, fmt.Errorf("reading audit entries: %w", scanError)
	}
	occurred, parseError := time.Parse(timeLayout, occurredAt)
	if parseError != nil {
		return Record{}, fmt.Errorf("audit entry %d: time %q: %w", record.ID, occurredAt, parseError)
	}
	record.Time = occurred
	record.ActorType = ActorType(actorType)
	record.Result = Result(result)
	record.Details = map[string]any{}
	if decodeError := json.Unmarshal([]byte(details), &record.Details); decodeError != nil {
		return Record{}, fmt.Errorf("audit entry %d: details: %w", record.ID, decodeError)
	}
	return record, nil
}
