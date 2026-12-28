// Package machines is the hub's record of registered machines (spec
// m1/agent-enrollment): registering one, issuing its one-time enrollment
// token, listing them with their connection state, their health and their
// current values, summing all of them up for the overview, changing how they
// are shown and where they are dialed (these spec m1/host-screens), and
// requesting updates of their agents (spec m1/agent-update). It owns the rules
// for what a user enters about a machine, and audits what it changes.
package machines

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/history"
	"elohim/internal/shared/metrics"
)

// tokenLifetime is how long an enrollment token can be used: a user installs
// the agent right after registering, and a new token is one request.
const tokenLifetime = 15 * time.Minute

// tokenSize is the token's length in bytes, before hex encoding.
const tokenSize = 32

// idPattern is the form of a machine ID: the vault's key-ID form, a
// lower-cased rand.Text.
var idPattern = regexp.MustCompile(`^[a-z2-7]{26}$`)

// maximumClockOffsetMilliseconds is how far an agent's clock may be from the
// hub's, either way, before the machine is flagged. It is half of how far
// ahead the hub still accepts metric samples (60 seconds), so a drifting
// clock is flagged before samples are lost.
const maximumClockOffsetMilliseconds = 30_000

// ErrAddressTaken is returned (wrapped) by Register and Change when another
// machine with the same normalised address and port is already registered.
var ErrAddressTaken = errors.New("a machine with this address and port is already registered")

// ErrNotFound is returned (wrapped) for a machine ID that isn't registered.
var ErrNotFound = errors.New("machine not found")

// State is the state of the hub's connection to a machine's agent, with the
// values of the API's MachineState.
type State string

const (
	// StateAwaitingEnrollment is a machine whose agent hasn't answered yet:
	// it has a token that hasn't expired or been ended, or a certificate that
	// no agent has presented.
	StateAwaitingEnrollment State = "awaitingEnrollment"
	// StateTokenExpired is a machine with no certificate whose token ran out
	// before an agent enrolled with it, or was ended by a restore of the hub.
	StateTokenExpired State = "tokenExpired"
	// StateTokenRejected is a machine with no certificate whose enrollment
	// was refused. The hub doesn't dial it until it gets a new token.
	StateTokenRejected State = "tokenRejected"
	// StateDown is an enrolled machine whose agent isn't answering
	// heartbeats: not connected, connected and not yet heard from, or
	// dropped after three heartbeats in a row went unanswered.
	StateDown State = "down"
	// StateUp is an enrolled machine whose agent answered a heartbeat on the
	// connection the hub holds now, and hasn't missed three in a row since.
	StateUp State = "up"
	// StateCertificateRejected is a machine whose agent presented, at the
	// last attempt, a certificate the hub doesn't accept for it.
	StateCertificateRejected State = "certificateRejected"
	// StateCertificateExpired is a machine whose agent presented, at the
	// last attempt, its current certificate after it had expired.
	StateCertificateExpired State = "certificateExpired"
	// StateIncompatible is a machine whose agent, at the last attempt, spoke
	// no version of the agent protocol that the hub speaks. It needs a
	// reinstall.
	StateIncompatible State = "incompatible"
)

// TokenState is what became of a machine's newest enrollment token, with the
// values of the API's TokenState. A page that showed a token's bundle needs it
// to know when that bundle stopped being of use: an enrolled machine has no
// condition that says so.
type TokenState string

const (
	// TokenUsable is a token that an agent can still enroll with.
	TokenUsable TokenState = "usable"
	// TokenUsed is a token that an agent enrolled with, or that was refused on
	// a machine that was enrolled already, or that a restore of the hub ended
	// (EndRestoredTokens).
	TokenUsed TokenState = "used"
	// TokenExpired is a token that ran out before an agent used it.
	TokenExpired TokenState = "expired"
	// TokenRejected is a token whose enrollment was refused on a machine that
	// isn't enrolled, which stops the hub dialing it.
	TokenRejected TokenState = "rejected"
)

// ConnectionStatus is what the dialer last saw when it dialed a machine. It
// lives in memory only, so nothing stale survives a restart.
type ConnectionStatus string

const (
	// ConnectionNone is a machine that isn't connected: not dialed, not
	// reached, or dropped.
	ConnectionNone ConnectionStatus = ""
	// ConnectionEstablished is a live connection to the machine's agent,
	// which presented the machine's current certificate and hasn't answered
	// a heartbeat on it yet.
	ConnectionEstablished ConnectionStatus = "established"
	// ConnectionUp is such a connection on which the agent has answered a
	// heartbeat. It ends when three heartbeats in a row are missed or the
	// connection drops.
	ConnectionUp ConnectionStatus = "up"
	// ConnectionCertificateRejected means the agent presented a certificate
	// the hub doesn't accept for this machine.
	ConnectionCertificateRejected ConnectionStatus = "certificateRejected"
	// ConnectionCertificateExpired means the agent presented the machine's
	// current certificate after it had expired: the hub connected only to
	// renew it.
	ConnectionCertificateExpired ConnectionStatus = "certificateExpired"
	// ConnectionIncompatible means the agent's certificate was accepted, for
	// whatever kind of connection, and the agent speaks no version of the
	// agent protocol that the hub speaks: the hub closed the connection.
	ConnectionIncompatible ConnectionStatus = "incompatible"
)

// RejectionCause is how it comes that the hub refuses the certificate that an
// agent presented, as far as the certificate shows it. The certificate is
// refused all the same: this only decides what the user is told to do.
type RejectionCause string

const (
	// RejectionUnexplained is any certificate that isn't one of the others.
	RejectionUnexplained RejectionCause = ""
	// RejectionNewerThanRestore means the hub was restored to a time before it
	// issued the certificate, and so doesn't know it any more. The agent needs a
	// new token.
	RejectionNewerThanRestore RejectionCause = "newerThanRestore"
	// RejectionOfOtherMachine means the certificate names another machine that
	// the hub knows: most likely that one has the address now.
	RejectionOfOtherMachine RejectionCause = "otherMachine"
)

// Connection is what the dialer last saw of a machine, and where it dialed.
type Connection struct {
	Status ConnectionStatus
	// RejectionCause means nothing unless Status is ConnectionCertificateRejected.
	RejectionCause RejectionCause
	// Address and Port are the machine's as they were for that attempt.
	Address string
	Port    int
}

// statusAt returns the connection's status for a machine whose address and port
// are these now: ConnectionNone if the dialer saw it at others, as just after a
// change, which then counts for nothing.
func (connection Connection) statusAt(address string, port int) ConnectionStatus {
	if connection.Address != address || connection.Port != port {
		return ConnectionNone
	}
	return connection.Status
}

// Dialer is what the registry needs from the hub's dialer of agents
// (agents.Dialer). Its methods are called from request goroutines and must
// not block.
type Dialer interface {
	// Wake tells the dialer that the machine's record changed in a way that
	// it acts on: the machine was registered, or got a new token or another
	// address or port. The registry calls it after the change is committed.
	Wake(machineID string)
	// Connections returns what the dialer last saw of every machine, all at
	// one moment. A machine missing from it has no connection
	// (ConnectionNone). The map is the caller's: the dialer never changes it.
	Connections() map[string]Connection
	// MetricCounts returns what the hub hasn't stored of every machine's
	// metrics since it started. A machine missing from it has had nothing
	// rejected or dropped. The map and those in it are the caller's.
	MetricCounts() map[string]MetricCounts
	// MetricTimes returns since when every machine is up, and when the hub
	// last stored metrics of it. A machine missing from it isn't up and had
	// none stored. The map is the caller's.
	MetricTimes() map[string]MetricTimes
	// SendUpdate has the dialer tell the machine's agent to update, once, on
	// the connection it holds, and record what becomes of it (EndUpdate). The
	// registry calls it after the update is committed.
	SendUpdate(machineID string, order UpdateOrder)
}

// Registration is what a caller supplies to register a machine.
type Registration struct {
	// Address is a hostname or an IP literal.
	Address string
	// Port is the agent's port; pass DefaultAgentPort when none was given.
	Port        int
	DisplayName string
	Platform    Platform
	// ChipColor is nil for the least-used one (LeastUsedChipColor).
	ChipColor *ChipColor
	// ZoneID is nil for a machine in no zone.
	ZoneID *string
}

// IssuedToken is a new enrollment token, in the only place it exists in
// clear: the hub stores its hash. Token must not be logged or stored.
type IssuedToken struct {
	MachineID string
	// Port is the machine's agent port, which its install bundle needs.
	Port int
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
	Address string
	Port    int
	// Platform is what the newest token was issued for; "" if that was
	// before the hub kept it.
	Platform  Platform
	ChipColor ChipColor
	// Icon is the one to show: IconOverride, or GuessedIcon if that is "".
	Icon         Icon
	IconOverride Icon
	// GuessedIcon is the hub's guess, also while an override is shown.
	GuessedIcon Icon
	// Zone is nil for a machine in none.
	Zone  *Zone
	State State
	// Health is the severity of HealthCause, the first of Conditions; that is
	// nil for a healthy machine, whose conditions are informational. Conditions
	// come worst first and are never nil (healthOf).
	Health         Health
	HealthCause    *Condition
	Conditions     []Condition
	TokenExpiresAt time.Time
	// TokenState is what became of the newest token, at the time of the read.
	TokenState TokenState
	// LastSeen is when the agent last answered a heartbeat, by the hub's
	// clock; nil until it has answered one.
	LastSeen *time.Time
	// IsAwaitedSinceRestore says the hub was restored, and the machine, which
	// was in the restored data, hasn't answered a heartbeat since.
	IsAwaitedSinceRestore bool
	// ClockOffsetMilliseconds is how far the agent's clock was ahead of the
	// hub's (negative: behind) when it last answered a heartbeat; nil until
	// it has answered one with its time, and when the last answer held none.
	ClockOffsetMilliseconds *int64
	// ClockSkewed says that offset is more than 30 seconds, either way; false
	// when there is none.
	ClockSkewed bool
	// Agent is nil until the agent has reported its details.
	Agent *AgentReport
	// AgentProtocolMajor is the major version of the agent protocol that the
	// agent last said it speaks; nil until it has.
	AgentProtocolMajor *int64
	// Update is where the agent stands against the hub's release; nil when
	// there is nothing to say.
	Update *UpdateStatus
	// MetricCounts is what the hub hasn't stored of the machine's metrics
	// since it started. Its maps are empty, never nil, if that is nothing.
	MetricCounts MetricCounts
	// Meters are the current values of a machine that is up and sends metrics;
	// all nil for any other.
	Meters Meters
	// UptimeSeconds is how long the machine had been running at its newest
	// sample; nil without a current value, as in Meters.
	UptimeSeconds *int64
	// TotalMemoryBytes is the machine's memory as it last reported it, however
	// long ago; nil once the hub no longer has that sample.
	TotalMemoryBytes *int64
	// MetricsUnavailable says that the hub's metrics couldn't be read in time,
	// so Meters, UptimeSeconds and TotalMemoryBytes say nothing.
	MetricsUnavailable bool
}

// Registry registers and lists machines in elohim.db. It's safe for
// concurrent use: its fields never change, but for the two atomic ones, and
// each change is one transaction.
type Registry struct {
	mainDatabase *sql.DB
	auditLog     *audit.Log
	now          func() time.Time
	dialer       Dialer
	metricsStore history.MetricsStore
	// metricsTimeout is the constant, but for tests of it.
	metricsTimeout time.Duration
	logger         *slog.Logger
	// isLatestReadFailing and isAveragesReadFailing say how the last read of
	// the newest samples and that of the CPU averages went, for logReadChange.
	isLatestReadFailing, isAveragesReadFailing atomic.Bool
}

// NewRegistry returns the registry stored in mainDatabase, which must
// already be migrated, auditing to auditLog. now is the clock that token
// expiry and machine state are judged by: time.Now outside tests. dialer is
// woken for every machine that is registered, gets a new token or moves, and
// supplies the connection status that List turns into a state. metricsStore is
// where the machines' current values come from. When reading it starts to fail,
// and when it works again, goes to logger. A failure never keeps the machines
// from being listed.
func NewRegistry(
	mainDatabase *sql.DB, auditLog *audit.Log, now func() time.Time, dialer Dialer, metricsStore history.MetricsStore, logger *slog.Logger,
) *Registry {
	return &Registry{
		mainDatabase: mainDatabase, auditLog: auditLog, now: now, dialer: dialer,
		metricsStore: metricsStore, metricsTimeout: metricsTimeout, logger: logger,
	}
}

// Register validates registration, stores the machine with a new ID and
// returns its first enrollment token, valid for 15 minutes. caller is whose
// request it is, for the audit entry.
//
// It returns an *InvalidInputError for input that breaks the rules, an error
// wrapping one if no zone has the zone's ID, and one wrapping ErrAddressTaken
// if the normalised address and port are already registered. The audit entry
// is appended before the machine is committed, so a machine is never stored
// unaudited. Once it is committed the dialer is woken, and starts dialing the
// machine.
func (registry *Registry) Register(ctx context.Context, registration Registration, caller audit.Caller) (IssuedToken, error) {
	normalized, invalidError := registration.normalize()
	if invalidError != nil {
		return IssuedToken{}, invalidError
	}
	token, tokenHash, tokenError := newToken()
	if tokenError != nil {
		return IssuedToken{}, tokenError
	}
	issued := IssuedToken{
		MachineID: strings.ToLower(rand.Text()), Port: normalized.Port, Token: token, ExpiresAt: registry.now().Add(tokenLifetime),
	}

	registerError := database.InTransaction(ctx, registry.mainDatabase, func(transaction *sql.Tx) error {
		chipColor := normalized.ChipColor
		if chipColor == nil {
			leastUsed, colorError := leastUsedStoredChipColor(ctx, transaction)
			if colorError != nil {
				return colorError
			}
			chipColor = &leastUsed
		}
		var zone namedZone
		if normalized.ZoneID != nil {
			chosenZone, zoneError := readChosenZone(ctx, transaction, *normalized.ZoneID)
			if zoneError != nil {
				return zoneError
			}
			zone = chosenZone
		}
		// The conflict clause names the address and port only, so any other
		// constraint failure is still an error.
		inserted, insertError := transaction.ExecContext(ctx, `
			INSERT INTO machines (id, display_name, address, port, platform, chip_color, zone_id, token_hash, token_expires_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (address, port) DO NOTHING`,
			issued.MachineID, normalized.DisplayName, normalized.Address, normalized.Port, string(normalized.Platform), string(*chipColor),
			sql.NullString{String: zone.ID, Valid: zone.ID != ""}, tokenHash, issued.ExpiresAt.UnixMilli())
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
			Action:     "machine.registered",
			TargetType: "machine",
			TargetID:   issued.MachineID,
			TargetName: normalized.DisplayName,
			Result:     audit.ResultSuccess,
			Details: map[string]any{
				"address": normalized.Address, "port": normalized.Port, "platform": string(normalized.Platform),
				auditedZone: zone.orNull(), "tokenExpiresAt": issued.ExpiresAt.UnixMilli(),
			},
		}.By(caller))
	})
	if registerError != nil {
		return IssuedToken{}, fmt.Errorf("registering a machine: %w", registerError)
	}
	registry.dialer.Wake(issued.MachineID)
	return issued, nil
}

// IssueToken gives the machine a new enrollment token, valid for 15 minutes,
// in place of its old one, which stops working whether or not it was used.
// A rejection of the old token is cleared with it. The old token's hash is
// kept until the next issue, so the dialer can tell an agent that still
// holds the old token from one that holds a wrong one. Nothing else about the
// machine changes: an enrolled machine keeps its certificate until an agent
// enrolls with the new token. platform is what that agent will be installed
// on, and replaces the one the machine had. caller is whose request it is, for
// the audit entry. Once the token is committed the dialer is woken, so a machine
// it had stopped dialing is dialed again.
//
// It returns an *InvalidInputError for an unknown platform, and an error
// wrapping ErrNotFound if no machine has this ID. The audit entry, which says
// whether a still-usable token was replaced, is appended before the new token
// is committed.
func (registry *Registry) IssueToken(ctx context.Context, machineID string, platform Platform, caller audit.Caller) (IssuedToken, error) {
	if detail := checkPlatform(platform); detail != "" {
		return IssuedToken{}, &InvalidInputError{Fields: []InvalidField{{Field: FieldPlatform, Detail: detail}}}
	}
	if !idPattern.MatchString(machineID) {
		return IssuedToken{}, fmt.Errorf("issuing a token: %w", ErrNotFound)
	}
	token, tokenHash, tokenError := newToken()
	if tokenError != nil {
		return IssuedToken{}, tokenError
	}
	now := registry.now()
	issued := IssuedToken{MachineID: machineID, Token: token, ExpiresAt: now.Add(tokenLifetime)}

	issueError := database.InTransaction(ctx, registry.mainDatabase, func(transaction *sql.Tx) error {
		var displayName, address string
		var replacedExpiresAt int64
		var replacedUsedAt sql.NullInt64
		// The transaction's first statement is a write, so it holds the write
		// lock from the start: reading first and writing after would fail
		// (SQLITE_BUSY) whenever another connection wrote in between. This
		// one leaves the expiry and use time as they were, to return them.
		scanError := transaction.QueryRowContext(ctx, `
			UPDATE machines SET previous_token_hash = token_hash, token_hash = ? WHERE id = ?
			RETURNING display_name, address, port, token_expires_at, token_used_at`,
			tokenHash, machineID).
			Scan(&displayName, &address, &issued.Port, &replacedExpiresAt, &replacedUsedAt)
		if errors.Is(scanError, sql.ErrNoRows) {
			return ErrNotFound
		}
		if scanError != nil {
			return fmt.Errorf("replacing the token: %w", scanError)
		}
		_, updateError := transaction.ExecContext(ctx,
			"UPDATE machines SET platform = ?, token_expires_at = ?, token_used_at = NULL, token_rejected_at = NULL WHERE id = ?",
			string(platform), issued.ExpiresAt.UnixMilli(), machineID)
		if updateError != nil {
			return fmt.Errorf("replacing the token: %w", updateError)
		}
		return registry.auditLog.Append(ctx, audit.Entry{
			Action:     "machine.token_issued",
			TargetType: "machine",
			TargetID:   machineID,
			TargetName: displayName,
			Result:     audit.ResultSuccess,
			Details: map[string]any{
				"address": address, "port": issued.Port, "platform": string(platform), "tokenExpiresAt": issued.ExpiresAt.UnixMilli(),
				"replacedUsableToken": !replacedUsedAt.Valid && replacedExpiresAt > now.UnixMilli(),
			},
		}.By(caller))
	})
	if issueError != nil {
		return IssuedToken{}, fmt.Errorf("issuing a token: %w", issueError)
	}
	registry.dialer.Wake(machineID)
	return issued, nil
}

// Exists reports whether a machine is registered under machineID, which may
// be any text. Use it before an operation that only needs the ID; List gives
// the machines themselves.
func (registry *Registry) Exists(ctx context.Context, machineID string) (bool, error) {
	var exists bool
	scanError := registry.mainDatabase.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM machines WHERE id = ?)", machineID).Scan(&exists)
	if scanError != nil {
		return false, fmt.Errorf("looking for a machine: %w", scanError)
	}
	return exists, nil
}

// List returns every registered machine with its state now, ordered by
// display name without regard to case, then by ID. The result is never nil.
// releaseVersion is the version of the hub's verified release, without a "v",
// which each agent's version is compared with, or "" if there is none.
func (registry *Registry) List(ctx context.Context, releaseVersion string) ([]Machine, error) {
	listed, readError := registry.read(ctx, releaseVersion, selectMachines)
	if readError != nil {
		return nil, readError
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

// Get returns the one machine with machineID, which may be any text, as List
// has it. It returns an error wrapping ErrNotFound if there is none.
func (registry *Registry) Get(ctx context.Context, machineID, releaseVersion string) (Machine, error) {
	matching, readError := registry.read(ctx, releaseVersion, selectMachines+" WHERE machines.id = ?", machineID)
	if readError != nil {
		return Machine{}, readError
	}
	if len(matching) == 0 {
		return Machine{}, fmt.Errorf("reading a machine: %w", ErrNotFound)
	}
	return matching[0], nil
}

// selectMachines reads the columns that scanMachine scans, of every machine.
const selectMachines = `
	SELECT machines.id, display_name, address, port, platform, chip_color, icon_override,
		zones.id, zones.name, zones.exposed, token_expires_at, token_used_at, token_rejected_at, last_seen_at, awaited_since_restore, clock_offset_milliseconds,
		agent_version, agent_os, agent_os_version, agent_os_id, agent_architecture,
		agent_hostname, agent_hardware_model, agent_cpu_model, agent_cpu_core_count,
		agent_protocol_major, update_id, update_target_version, update_requested_at, update_ended_at, update_failure,
		current_certificate.not_after, current_certificate.first_presented_at
	FROM machines LEFT JOIN zones ON zones.id = machines.zone_id LEFT JOIN agent_certificates AS current_certificate
		ON current_certificate.machine_id = machines.id AND current_certificate.role = 'current'`

// read returns the machines that query selects, which is selectMachines with
// or without a condition, each as it is now. The result is never nil. If the
// metrics can't be read in time it returns the machines without them.
func (registry *Registry) read(ctx context.Context, releaseVersion, query string, arguments ...any) ([]Machine, error) {
	selected, storedFacts, now, factsError := registry.readFacts(ctx, query, arguments...)
	if factsError != nil {
		return nil, factsError
	}
	if len(selected) == 0 {
		return selected, nil
	}
	onlyMachineID := ""
	if len(selected) == 1 {
		onlyMachineID = selected[0].ID
	}
	// After the times too: a machine that they say has metrics must not get
	// its meters from before those were stored.
	latestSamples, metricsError := registry.readLatestSamples(ctx, onlyMachineID)
	if metricsError != nil && ctx.Err() != nil {
		return nil, fmt.Errorf("reading the machines' metrics: %w", metricsError)
	}
	registry.logReadChange(&registry.isLatestReadFailing, "the machines' current metrics", metricsError)

	for machineIndex := range selected {
		machine, stored := &selected[machineIndex], storedFacts[machineIndex]
		machine.MetricsUnavailable = metricsError != nil
		latest, current := metricValuesOf(latestSamples[machine.ID])
		machine.TotalMemoryBytes = latest.wholeNumber(metrics.MemoryTotalBytes, 1)
		if machine.State == StateUp && stored.metricTimes.hasMetrics(now) {
			stored.meters = current.meters()
			machine.Meters, machine.UptimeSeconds = chooseMeters(stored.meters), current.wholeNumber(metrics.UptimeSeconds, 0)
		}
		machine.Update = updateStatusOf(stored.lastUpdate, stored.agentVersion, releaseVersion, now)
		machine.Health, machine.HealthCause, machine.Conditions = healthOf(stored, releaseVersion, now)
	}
	return selected, nil
}

// readFacts returns the machines that query selects, as read is given it, each
// with its state and metric counts but without what comes from its metrics, its
// health and its update; and the facts that those are decided from, as they are
// at now. It doesn't read the metrics. The machines are never nil.
func (registry *Registry) readFacts(
	ctx context.Context, query string, arguments ...any,
) (selected []Machine, storedFacts []facts, now time.Time, readError error) {
	// The statuses first, then the time, then the rows. This is about write
	// order: the hub writes a machine's rows before it sets the connection
	// status they lead to, so every status in the snapshot already has its
	// rows stored, and a machine listed up has its last seen and its agent's
	// report, unless that report or last seen wasn't stored (logged): the
	// machine still comes up without it. The reverse order could pair rows
	// read before a heartbeat was answered with the up it led to. Rows newer
	// than a status, such as a last seen written just before the machine
	// went down, are only a moment's lag. A machine registered after the
	// snapshot isn't in it, and has no connection yet. The one status set
	// before its row is ConnectionEstablished at a certificate's first
	// presentation (agents.Dialer.attempt), which counts for nothing without it.
	connections := registry.dialer.Connections()
	metricCounts := registry.dialer.MetricCounts()
	metricTimes := registry.dialer.MetricTimes()
	now = registry.now()
	selected, storedFacts, readError = registry.readRows(ctx, query, arguments...)
	if readError != nil {
		return nil, nil, time.Time{}, readError
	}
	for machineIndex := range selected {
		machine, stored := &selected[machineIndex], &storedFacts[machineIndex]
		counts, hasCounts := metricCounts[machine.ID]
		if !hasCounts {
			counts = MetricCounts{RejectedBatches: map[MetricRejectionReason]MetricCount{}, DroppedSamples: map[MetricDropReason]MetricCount{}}
		}
		machine.MetricCounts = counts
		connection := connections[machine.ID]
		stored.connection, stored.rejectionCause = connection.statusAt(machine.Address, machine.Port), connection.RejectionCause
		stored.metricCounts, stored.metricTimes = counts, metricTimes[machine.ID]
		machine.State = stateOf(*stored, now)
		machine.TokenState = stored.tokenState(now)
	}
	return selected, storedFacts, now, nil
}

// logReadChange logs when the reads of some metrics start to fail, and when
// they work again. It logs no failure in between, since the UI repeats its
// requests every few seconds. metricsDescription says which metrics they are,
// for the log, such as "the machines' current metrics". readError is how the
// last read ended, and isFailing has how the one before it did.
func (registry *Registry) logReadChange(isFailing *atomic.Bool, metricsDescription string, readError error) {
	wasFailing := isFailing.Swap(readError != nil)
	switch {
	case readError != nil && !wasFailing:
		registry.logger.Warn("metrics can't be read; until they can, hosts are shown without them", "metrics", metricsDescription, "error", readError)
	case readError == nil && wasFailing:
		registry.logger.Info("metrics can be read again", "metrics", metricsDescription)
	}
}

// readRows returns the machines that query selects as scanMachine reads them,
// and the facts stored about each. The machines are never nil.
func (registry *Registry) readRows(ctx context.Context, query string, arguments ...any) (_ []Machine, _ []facts, readError error) {
	rows, queryError := registry.mainDatabase.QueryContext(ctx, query, arguments...)
	if queryError != nil {
		return nil, nil, fmt.Errorf("reading machines: %w", queryError)
	}
	defer func() {
		if closeError := rows.Close(); closeError != nil {
			readError = errors.Join(readError, fmt.Errorf("reading machines: %w", closeError))
		}
	}()

	selected := []Machine{}
	var storedFacts []facts
	for rows.Next() {
		machine, stored, scanError := scanMachine(rows)
		if scanError != nil {
			return nil, nil, scanError
		}
		selected, storedFacts = append(selected, machine), append(storedFacts, stored)
	}
	if rowsError := rows.Err(); rowsError != nil {
		return nil, nil, fmt.Errorf("reading machines: %w", rowsError)
	}
	return selected, storedFacts, nil
}

// scanMachine reads one row of selectMachines: the machine without its state
// and health, and the stored facts that those and its update's are decided from.
func scanMachine(rows *sql.Rows) (Machine, facts, error) {
	var machine Machine
	var stored facts
	var tokenExpiresAt int64
	var tokenUsedAt, tokenRejectedAt, lastSeenAt, clockOffset, cpuCoreCount, protocolMajor sql.NullInt64
	var certificateExpiresAt, certificatePresentedAt sql.NullInt64
	var chipColor string
	lastUpdate := &stored.lastUpdate
	var zoneExposed sql.NullBool
	var platform, iconOverride, zoneID, zoneName, version, operatingSystem, osVersion, osID, architecture, hostname, hardwareModel, cpuModel sql.NullString
	scanError := rows.Scan(&machine.ID, &machine.DisplayName, &machine.Address, &machine.Port, &platform, &chipColor, &iconOverride,
		&zoneID, &zoneName, &zoneExposed, &tokenExpiresAt, &tokenUsedAt, &tokenRejectedAt, &lastSeenAt, &machine.IsAwaitedSinceRestore, &clockOffset,
		&version, &operatingSystem, &osVersion, &osID, &architecture, &hostname, &hardwareModel, &cpuModel, &cpuCoreCount,
		&protocolMajor, &lastUpdate.id, &lastUpdate.targetVersion, &lastUpdate.requestedAt, &lastUpdate.endedAt, &lastUpdate.failure,
		&certificateExpiresAt, &certificatePresentedAt)
	if scanError != nil {
		return Machine{}, facts{}, fmt.Errorf("reading machines: %w", scanError)
	}
	machine.Platform = Platform(platform.String)
	machine.TokenExpiresAt = time.UnixMilli(tokenExpiresAt)
	stored.tokenExpiresAt = machine.TokenExpiresAt
	stored.tokenUsed = tokenUsedAt.Valid
	stored.tokenRejected, stored.tokenRejectedAt = tokenRejectedAt.Valid, time.UnixMilli(tokenRejectedAt.Int64)
	stored.hasCertificate, stored.certificateExpiresAt = certificateExpiresAt.Valid, time.UnixMilli(certificateExpiresAt.Int64)
	stored.certificatePresented = certificatePresentedAt.Valid
	stored.hasBeenSeen = lastSeenAt.Valid
	stored.agentVersion = version.String
	if lastSeenAt.Valid {
		lastSeen := time.UnixMilli(lastSeenAt.Int64)
		machine.LastSeen = &lastSeen
	}
	if clockOffset.Valid {
		machine.ClockOffsetMilliseconds = &clockOffset.Int64
		machine.ClockSkewed = clockOffset.Int64 > maximumClockOffsetMilliseconds || clockOffset.Int64 < -maximumClockOffsetMilliseconds
		stored.clockSkewed = machine.ClockSkewed
	}
	if protocolMajor.Valid {
		machine.AgentProtocolMajor = &protocolMajor.Int64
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
	machine.ChipColor, machine.IconOverride = ChipColor(chipColor), Icon(iconOverride.String)
	machine.GuessedIcon = guessIcon(machine.Agent, machine.Platform)
	machine.Icon = machine.IconOverride
	if machine.Icon == "" {
		machine.Icon = machine.GuessedIcon
	}
	if zoneID.Valid {
		machine.Zone = &Zone{ID: zoneID.String, Name: zoneName.String, IsExposed: zoneExposed.Bool}
	}
	return machine, stored, nil
}

// facts are what a machine's state (stateOf) and health (healthOf) are decided
// from: what is stored about it, and what the dialer last saw.
type facts struct {
	// hasCertificate says the hub has issued the machine a certificate.
	hasCertificate bool
	// certificatePresented says the agent has presented that certificate in
	// a verified handshake: the machine is enrolled, whatever became of its
	// tokens since. Until then the certificate may not have arrived, as
	// after an interrupted enrollment, and the machine is judged by its
	// token.
	certificatePresented bool
	// certificateExpiresAt means nothing without a certificate.
	certificateExpiresAt time.Time
	tokenExpiresAt       time.Time
	// tokenUsed says an agent enrolled with the machine's token, or was
	// refused on a machine that was enrolled already, or a restore of the hub
	// ended the token (EndRestoredTokens). Only then is it used on a machine
	// with no certificate: an enrollment stores both together.
	tokenUsed bool
	// tokenRejected says an enrollment with the machine's token was refused
	// and no new token was issued since. It is only ever stored for a
	// machine that isn't enrolled.
	tokenRejected bool
	// tokenRejectedAt means nothing unless tokenRejected.
	tokenRejectedAt time.Time
	connection      ConnectionStatus

	// The rest doesn't count for the state, only for the health and, the next
	// two, the state of the machine's update (updateStatusOf).

	// lastUpdate is the machine's last requested update.
	lastUpdate storedUpdate
	// agentVersion is the one in the agent's report; "" without one.
	agentVersion string
	// rejectionCause means nothing unless connection is
	// ConnectionCertificateRejected.
	rejectionCause RejectionCause
	// hasBeenSeen says the agent has answered a heartbeat, ever.
	hasBeenSeen bool
	// clockSkewed is Machine.ClockSkewed.
	clockSkewed  bool
	metricCounts MetricCounts
	metricTimes  MetricTimes
	// meters are all the machine's current ones, none unless it's up and has
	// metrics.
	meters []Meter
}

// stateOf is the one place a machine's state is decided, from stored facts,
// the dialer's connection status and the time, so nothing stale is ever
// stored.
//
// An enrolled machine's token doesn't count: used, expired or rejected, the
// machine keeps its certificate and is down unless the dialer saw its agent
// present a certificate it refused or speak a protocol version the hub
// doesn't, or holds a connection on which the agent answers heartbeats,
// which makes it up. A live connection with no answered heartbeat is still
// down.
func stateOf(stored facts, now time.Time) State {
	if stored.certificatePresented {
		switch stored.connection {
		case ConnectionCertificateRejected:
			return StateCertificateRejected
		case ConnectionCertificateExpired:
			return StateCertificateExpired
		case ConnectionIncompatible:
			return StateIncompatible
		case ConnectionUp:
			return StateUp
		case ConnectionNone, ConnectionEstablished:
		}
		return StateDown
	}
	if stored.tokenRejected {
		return StateTokenRejected
	}
	// A certificate was issued and not seen since: the hub is still dialing
	// to find out whether it arrived, whatever the token's expiry. Without
	// one, a used token was ended by a restore, whatever the clock says now.
	if !stored.hasCertificate && (stored.tokenUsed || !now.Before(stored.tokenExpiresAt)) {
		return StateTokenExpired
	}
	// Only a machine being dialed can have a certificate refused or an
	// incompatible agent; the dialer forgets what it saw of one it has
	// stopped dialing.
	if stored.connection == ConnectionCertificateRejected {
		return StateCertificateRejected
	}
	if stored.connection == ConnectionIncompatible {
		return StateIncompatible
	}
	return StateAwaitingEnrollment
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
