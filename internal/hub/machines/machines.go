// Package machines is the hub's record of registered machines (spec
// m1/agent-enrollment): registering one, issuing its one-time enrollment
// token, and listing them with their connection state. It owns the rules for
// a machine's address and display name, and audits what it changes.
package machines

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"elohim/internal/hub/audit"
)

// tokenLifetime is how long an enrollment token can be used: a user installs
// the agent right after registering, and a new token is one request.
const tokenLifetime = 15 * time.Minute

// tokenSize is the token's length in bytes, before hex encoding.
const tokenSize = 32

// idPattern is the form of a machine ID: the vault's key-ID form, a
// lower-cased rand.Text.
var idPattern = regexp.MustCompile(`^[a-z2-7]{26}$`)

// ErrAddressTaken is returned (wrapped) by Register when a machine with the
// same normalised address and port is already registered.
var ErrAddressTaken = errors.New("a machine with this address and port is already registered")

// ErrNotFound is returned (wrapped) for a machine ID that isn't registered.
var ErrNotFound = errors.New("machine not found")

// State is the state of the hub's connection to a machine's agent, with the
// values of the API's MachineState.
type State string

const (
	// StateAwaitingEnrollment is a machine with no certificate and a token
	// that hasn't expired.
	StateAwaitingEnrollment State = "awaitingEnrollment"
	// StateTokenExpired is a machine with no certificate whose token ran out
	// before an agent enrolled with it.
	StateTokenExpired State = "tokenExpired"
)

// Registration is what a caller supplies to register a machine.
type Registration struct {
	// Address is a hostname or an IP literal.
	Address string
	// Port is the agent's port; pass DefaultAgentPort when none was given.
	Port        int
	DisplayName string
}

// IssuedToken is a new enrollment token, in the only place it exists in
// clear: the hub stores its hash. Token must not be logged or stored.
type IssuedToken struct {
	MachineID string
	// Token is 64 lower-case hex characters.
	Token     string
	ExpiresAt time.Time
}

// AgentReport is what a machine's agent reported about itself when it last
// connected. It's agent data: untrusted, to be shown as text only. Version,
// OS, Architecture and Hostname are always set; the others are empty, or 0
// for CPUCoreCount, when the agent couldn't tell.
type AgentReport struct {
	Version       string
	OS            string
	OSVersion     string
	OSID          string
	Architecture  string
	Hostname      string
	HardwareModel string
	CPUModel      string
	CPUCoreCount  int
}

// Machine is a registered machine as List returns it. It never holds the
// token or its hash.
type Machine struct {
	ID          string
	DisplayName string
	// Address is in stored form: a lower-case hostname or a canonical IP.
	Address        string
	Port           int
	State          State
	TokenExpiresAt time.Time
	// LastSeen is nil until the agent has answered the hub.
	LastSeen *time.Time
	// Agent is nil until the agent has reported its details.
	Agent *AgentReport
}

// Registry registers and lists machines in elohim.db. It's safe for
// concurrent use: its fields never change, and each change is one
// transaction.
type Registry struct {
	mainDatabase *sql.DB
	auditLog     *audit.Log
	now          func() time.Time
}

// NewRegistry returns the registry stored in mainDatabase, which must
// already be migrated, auditing to auditLog. now is the clock that token
// expiry and machine state are judged by: time.Now outside tests.
func NewRegistry(mainDatabase *sql.DB, auditLog *audit.Log, now func() time.Time) *Registry {
	return &Registry{mainDatabase: mainDatabase, auditLog: auditLog, now: now}
}

// Register validates registration, stores the machine with a new ID and
// returns its first enrollment token, valid for 15 minutes. sourceIP is the
// caller's address, for the audit entry ("" if unknown).
//
// It returns an *InvalidRegistrationError for input that breaks the rules,
// and an error wrapping ErrAddressTaken if the normalised address and port
// are already registered. The audit entry is appended before the machine is
// committed, so a machine is never stored unaudited.
func (registry *Registry) Register(ctx context.Context, registration Registration, sourceIP string) (IssuedToken, error) {
	normalized, invalidError := registration.normalize()
	if invalidError != nil {
		return IssuedToken{}, invalidError
	}
	token, tokenHash, tokenError := newToken()
	if tokenError != nil {
		return IssuedToken{}, tokenError
	}
	issued := IssuedToken{MachineID: strings.ToLower(rand.Text()), Token: token, ExpiresAt: registry.now().Add(tokenLifetime)}

	registerError := registry.inTransaction(ctx, func(transaction *sql.Tx) error {
		// The conflict clause names the address and port only, so any other
		// constraint failure is still an error.
		inserted, insertError := transaction.ExecContext(ctx, `
			INSERT INTO machines (id, display_name, address, port, token_hash, token_expires_at)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (address, port) DO NOTHING`,
			issued.MachineID, normalized.DisplayName, normalized.Address, normalized.Port, tokenHash, issued.ExpiresAt.UnixMilli())
		if insertError != nil {
			return fmt.Errorf("storing the machine: %w", insertError)
		}
		insertedRows, countError := inserted.RowsAffected()
		if countError != nil {
			return fmt.Errorf("storing the machine: %w", countError)
		}
		if insertedRows == 0 {
			return ErrAddressTaken
		}
		return registry.auditLog.Append(ctx, audit.Entry{
			ActorType:  audit.ActorAnonymous,
			Action:     "machine.registered",
			TargetType: "machine",
			TargetID:   issued.MachineID,
			TargetName: normalized.DisplayName,
			Result:     audit.ResultSuccess,
			SourceIP:   sourceIP,
			Details: map[string]any{
				"address": normalized.Address, "port": normalized.Port, "tokenExpiresAt": issued.ExpiresAt.UnixMilli(),
			},
		})
	})
	if registerError != nil {
		return IssuedToken{}, fmt.Errorf("registering a machine: %w", registerError)
	}
	return issued, nil
}

// IssueToken gives the machine a new enrollment token, valid for 15 minutes,
// in place of its old one, which stops working whether or not it was used.
// Nothing else about the machine changes. sourceIP is the caller's address,
// for the audit entry ("" if unknown).
//
// It returns an error wrapping ErrNotFound if no machine has this ID. The
// audit entry, which says whether a still-usable token was replaced, is
// appended before the new token is committed.
func (registry *Registry) IssueToken(ctx context.Context, machineID string, sourceIP string) (IssuedToken, error) {
	if !idPattern.MatchString(machineID) {
		return IssuedToken{}, fmt.Errorf("issuing a token: %w", ErrNotFound)
	}
	token, tokenHash, tokenError := newToken()
	if tokenError != nil {
		return IssuedToken{}, tokenError
	}
	now := registry.now()
	issued := IssuedToken{MachineID: machineID, Token: token, ExpiresAt: now.Add(tokenLifetime)}

	issueError := registry.inTransaction(ctx, func(transaction *sql.Tx) error {
		var displayName, address string
		var port int
		var replacedExpiresAt int64
		var replacedUsedAt sql.NullInt64
		// The transaction's first statement is a write, so it holds the write
		// lock from the start: reading first and writing after would fail
		// (SQLITE_BUSY) whenever another connection wrote in between. This
		// one leaves the expiry and use time as they were, to return them.
		scanError := transaction.QueryRowContext(ctx, `
			UPDATE machines SET token_hash = ? WHERE id = ?
			RETURNING display_name, address, port, token_expires_at, token_used_at`,
			tokenHash, machineID).
			Scan(&displayName, &address, &port, &replacedExpiresAt, &replacedUsedAt)
		if errors.Is(scanError, sql.ErrNoRows) {
			return ErrNotFound
		}
		if scanError != nil {
			return fmt.Errorf("replacing the token: %w", scanError)
		}
		_, updateError := transaction.ExecContext(ctx,
			"UPDATE machines SET token_expires_at = ?, token_used_at = NULL WHERE id = ?", issued.ExpiresAt.UnixMilli(), machineID)
		if updateError != nil {
			return fmt.Errorf("replacing the token: %w", updateError)
		}
		return registry.auditLog.Append(ctx, audit.Entry{
			ActorType:  audit.ActorAnonymous,
			Action:     "machine.token_issued",
			TargetType: "machine",
			TargetID:   machineID,
			TargetName: displayName,
			Result:     audit.ResultSuccess,
			SourceIP:   sourceIP,
			Details: map[string]any{
				"address": address, "port": port, "tokenExpiresAt": issued.ExpiresAt.UnixMilli(),
				"replacedUsableToken": !replacedUsedAt.Valid && replacedExpiresAt > now.UnixMilli(),
			},
		})
	})
	if issueError != nil {
		return IssuedToken{}, fmt.Errorf("issuing a token: %w", issueError)
	}
	return issued, nil
}

// List returns every registered machine with its state now, ordered by
// display name without regard to case, then by ID. The result is never nil.
func (registry *Registry) List(ctx context.Context) (_ []Machine, listError error) {
	rows, queryError := registry.mainDatabase.QueryContext(ctx, `
		SELECT id, display_name, address, port, token_expires_at, last_seen_at,
			agent_version, agent_os, agent_os_version, agent_os_id, agent_architecture,
			agent_hostname, agent_hardware_model, agent_cpu_model, agent_cpu_core_count
		FROM machines`)
	if queryError != nil {
		return nil, fmt.Errorf("listing machines: %w", queryError)
	}
	defer func() {
		if closeError := rows.Close(); closeError != nil {
			listError = errors.Join(listError, fmt.Errorf("listing machines: %w", closeError))
		}
	}()

	now := registry.now()
	listed := []Machine{}
	for rows.Next() {
		machine, scanError := scanMachine(rows, now)
		if scanError != nil {
			return nil, scanError
		}
		listed = append(listed, machine)
	}
	if rowsError := rows.Err(); rowsError != nil {
		return nil, fmt.Errorf("listing machines: %w", rowsError)
	}
	// Sorted here, not in SQL: SQLite's NOCASE folds only ASCII letters.
	slices.SortFunc(listed, func(first, second Machine) int {
		if byName := strings.Compare(strings.ToLower(first.DisplayName), strings.ToLower(second.DisplayName)); byName != 0 {
			return byName
		}
		return strings.Compare(first.ID, second.ID)
	})
	return listed, nil
}

func scanMachine(rows *sql.Rows, now time.Time) (Machine, error) {
	var machine Machine
	var tokenExpiresAt int64
	var lastSeenAt, cpuCoreCount sql.NullInt64
	var version, operatingSystem, osVersion, osID, architecture, hostname, hardwareModel, cpuModel sql.NullString
	scanError := rows.Scan(&machine.ID, &machine.DisplayName, &machine.Address, &machine.Port, &tokenExpiresAt, &lastSeenAt,
		&version, &operatingSystem, &osVersion, &osID, &architecture, &hostname, &hardwareModel, &cpuModel, &cpuCoreCount)
	if scanError != nil {
		return Machine{}, fmt.Errorf("listing machines: %w", scanError)
	}
	machine.TokenExpiresAt = time.UnixMilli(tokenExpiresAt)
	machine.State = stateOf(machine.TokenExpiresAt, now)
	if lastSeenAt.Valid {
		lastSeen := time.UnixMilli(lastSeenAt.Int64)
		machine.LastSeen = &lastSeen
	}
	// A stored report always has a version; the other columns that are NULL
	// read as empty.
	if version.Valid {
		machine.Agent = &AgentReport{
			Version: version.String, OS: operatingSystem.String, OSVersion: osVersion.String, OSID: osID.String,
			Architecture: architecture.String, Hostname: hostname.String, HardwareModel: hardwareModel.String,
			CPUModel: cpuModel.String, CPUCoreCount: int(cpuCoreCount.Int64),
		}
	}
	return machine, nil
}

// stateOf is the one place a machine's state is decided, from stored facts
// and the time, so nothing stale is ever stored. Until enrollment exists no
// machine has a certificate, which leaves the token's expiry as the only
// fact; the enrollment and connection tasks add the certificate and the
// dialer's connection status here.
func stateOf(tokenExpiresAt time.Time, now time.Time) State {
	if now.Before(tokenExpiresAt) {
		return StateAwaitingEnrollment
	}
	return StateTokenExpired
}

// newToken returns a new enrollment token as text (64 lower-case hex
// characters) and the hash the hub stores in its place: the SHA-256 of the
// token's 32 raw bytes.
func newToken() (token string, tokenHash []byte, tokenError error) {
	rawToken := make([]byte, tokenSize)
	if _, randomError := rand.Read(rawToken); randomError != nil {
		return "", nil, fmt.Errorf("generating a token: %w", randomError)
	}
	digest := sha256.Sum256(rawToken)
	return hex.EncodeToString(rawToken), digest[:], nil
}

// inTransaction runs change in a transaction on the main database and
// commits it only if change succeeds. change appends its audit entry last,
// so the entry is written before what it describes becomes durable: a
// failure in between over-reports, never under-reports.
func (registry *Registry) inTransaction(ctx context.Context, change func(transaction *sql.Tx) error) (transactionError error) {
	transaction, beginError := registry.mainDatabase.BeginTx(ctx, nil)
	if beginError != nil {
		return fmt.Errorf("starting a transaction: %w", beginError)
	}
	// Deferred, so a panic in change (which the HTTP server recovers from)
	// can't leave the transaction open, holding the write lock. After a
	// commit there's nothing to roll back, which ErrTxDone says.
	defer func() {
		if rollbackError := transaction.Rollback(); rollbackError != nil && !errors.Is(rollbackError, sql.ErrTxDone) {
			transactionError = errors.Join(transactionError, fmt.Errorf("rolling back: %w", rollbackError))
		}
	}()
	if changeError := change(transaction); changeError != nil {
		return changeError
	}
	if commitError := transaction.Commit(); commitError != nil {
		return fmt.Errorf("committing: %w", commitError)
	}
	return nil
}
