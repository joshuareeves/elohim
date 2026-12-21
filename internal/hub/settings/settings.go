// Package settings is the hub's settings that are set through the API and
// stored in elohim.db, as opposed to its bootstrap configuration (hub.Config).
// It owns each setting's rules, except those of the two addresses that agents
// check too (package distribution), and audits every change.
package settings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/shared/distribution"
)

// Name is a setting's name, as the API and the audit log spell it.
type Name string

// The settings.
const (
	// NameReleaseFilesURL is the release files URL (spec m1/release-manifest).
	NameReleaseFilesURL Name = "releaseFilesUrl"
	// NameReleaseRedirectServers is the servers that fetching a release may
	// be redirected to (spec m1/agent-update).
	NameReleaseRedirectServers Name = "releaseRedirectServers"
	// NameAgentImageRepository is the agent image repository (spec
	// m1/release-manifest).
	NameAgentImageRepository Name = "agentImageRepository"
	// NameHubAddress is the hub's address as agents see it (spec
	// m1/install-bundles).
	NameHubAddress Name = "hubAddress"
	// NameMetricsRawRetentionHours is how long raw metric samples are kept
	// (spec m1/metrics-store, like the two below).
	NameMetricsRawRetentionHours Name = "metricsRawRetentionHours"
	// NameMetricsOneMinuteRetentionHours is how long the one-minute rollups
	// are kept.
	NameMetricsOneMinuteRetentionHours Name = "metricsOneMinuteRetentionHours"
	// NameMetricsTenMinuteRetentionHours is how long the ten-minute rollups
	// are kept.
	NameMetricsTenMinuteRetentionHours Name = "metricsTenMinuteRetentionHours"
	// NameDeveloperMode is developer mode (spec m1/module-sdk).
	NameDeveloperMode Name = "developerMode"
)

// Values is every setting's current value. An empty string is a setting
// with no value; the redirect servers, the retention hours and developer mode
// always have one.
type Values struct {
	// ReleaseFilesURL is an https:// URL without a trailing slash, under
	// which each release's files are in v<version>/.
	ReleaseFilesURL string
	// ReleaseRedirectServers is the servers, besides that of
	// ReleaseFilesURL, that a redirect of a release's file is followed to
	// (distribution.RedirectPolicy), in stored form. It's never nil: an empty
	// list allows none. It must not be modified.
	ReleaseRedirectServers []string
	// AgentImageRepository is a registry host and repository path, with no
	// tag or digest.
	AgentImageRepository string
	// HubAddress is the hub's IP address as agents see it, in canonical
	// form. It's set by hand because the hub can't reliably tell it from
	// inside a container.
	HubAddress string
	// How long each tier of metric history is kept, each at least as long as
	// the one before.
	MetricsRawRetentionHours       int
	MetricsOneMinuteRetentionHours int
	MetricsTenMinuteRetentionHours int
	// DeveloperMode is whether the hub offers the module that is for diagnosing
	// (package modules).
	DeveloperMode bool
}

// DefaultValues returns the settings of a hub on which none was changed. The
// redirect servers and a retention setting go back to their value here when
// they are cleared.
func DefaultValues() Values {
	return Values{
		// Where GitHub keeps the files of releases.
		ReleaseRedirectServers:         []string{"release-assets.githubusercontent.com"},
		MetricsRawRetentionHours:       24,
		MetricsOneMinuteRetentionHours: 7 * 24,
		MetricsTenMinuteRetentionHours: 30 * 24,
	}
}

// Change is a new value for one setting: Value, or no value if ClearsValue
// is set.
type Change struct {
	ClearsValue bool
	Value       string
}

// ServersChange is a new value for a setting that is a list of servers:
// Servers, or the setting's default if SetsDefault is set.
type ServersChange struct {
	SetsDefault bool
	Servers     []string
}

// HoursChange is a new value for a setting in whole hours: Hours, or the
// setting's default if SetsDefault is set.
type HoursChange struct {
	SetsDefault bool
	Hours       int
}

// Update is a change to some settings. A nil field leaves its setting as it
// is.
type Update struct {
	ReleaseFilesURL                *Change
	ReleaseRedirectServers         *ServersChange
	AgentImageRepository           *Change
	HubAddress                     *Change
	MetricsRawRetentionHours       *HoursChange
	MetricsOneMinuteRetentionHours *HoursChange
	MetricsTenMinuteRetentionHours *HoursChange
	DeveloperMode                  *bool
}

// DeveloperModules is what Update needs of the modules that only developer mode
// offers (modules.Registry).
type DeveloperModules interface {
	// DisableDeveloperModules disables them on every machine in transaction,
	// audits that, and returns the machines on which one was enabled.
	DisableDeveloperModules(ctx context.Context, transaction *sql.Tx, sourceIP string) (machineIDs []string, disableError error)
	// SendModules has the machine's agent sent its set of modules again, and
	// publishes on the machine's topic that its modules changed. It never
	// blocks.
	SendModules(machineID string)
}

// InvalidField is one setting in an update that broke its rules. Detail is
// written for the API's client and never quotes the input.
type InvalidField struct {
	Name   Name
	Detail string
}

// InvalidUpdateError is returned by Store.Update for an update with a value
// that breaks its setting's rules. Fields has at least one entry, in the
// order of Update's fields.
type InvalidUpdateError struct {
	Fields []InvalidField
}

func (updateError *InvalidUpdateError) Error() string {
	names := make([]string, 0, len(updateError.Fields))
	for _, field := range updateError.Fields {
		names = append(names, string(field.Name))
	}
	return fmt.Sprintf("invalid settings: %s", strings.Join(names, ", "))
}

// Store reads and changes the settings in elohim.db. It's safe for
// concurrent use: its fields never change, and each update is one
// transaction.
type Store struct {
	mainDatabase *sql.DB
	auditLog     *audit.Log
	// fetchSettingsChanged gets a signal, without blocking, after an update
	// changes the release files URL or the redirect servers.
	fetchSettingsChanged chan<- struct{}
}

// NewStore returns the settings stored in mainDatabase, which must already
// be migrated, auditing changes to auditLog. After a committed update that
// changes the release files URL or the redirect servers, it sends on
// fetchSettingsChanged unless a signal is already waiting there, so give it a
// channel with a buffer of one that the release fetcher reads: a setting made
// after start is then picked up at once instead of after the fetcher's
// backoff.
func NewStore(mainDatabase *sql.DB, auditLog *audit.Log, fetchSettingsChanged chan<- struct{}) *Store {
	return &Store{mainDatabase: mainDatabase, auditLog: auditLog, fetchSettingsChanged: fetchSettingsChanged}
}

// Get returns the current settings. Code that needs a setting reads it here
// each time it's used, rather than keeping a copy, so a change applies
// without a restart. A stored release files URL that the rules don't allow,
// such as one stored when they allowed more, is returned as no value.
func (store *Store) Get(ctx context.Context) (Values, error) {
	values, scanError := scanValues(store.mainDatabase.QueryRowContext(ctx, `
		SELECT release_files_url, release_redirect_servers, agent_image_repository, hub_address,
			metrics_raw_retention_hours, metrics_one_minute_retention_hours, metrics_ten_minute_retention_hours, developer_mode
		FROM settings WHERE id = 1`))
	if scanError != nil {
		return Values{}, fmt.Errorf("reading the settings: %w", scanError)
	}
	return values.withoutRefusedURL(), nil
}

// withoutRefusedURL returns values with no release files URL if the one in
// them breaks the rules.
func (values Values) withoutRefusedURL() Values {
	if _, isValid := distribution.NormalizeReleaseFilesURL(values.ReleaseFilesURL); !isValid {
		values.ReleaseFilesURL = ""
	}
	return values
}

// scanValues reads the settings from a row of all their columns, in the
// order of Values' fields and exactly as stored.
func scanValues(row *sql.Row) (Values, error) {
	var values Values
	var releaseFilesURL, releaseRedirectServers, agentImageRepository, hubAddress sql.NullString
	scanError := row.Scan(&releaseFilesURL, &releaseRedirectServers, &agentImageRepository, &hubAddress,
		&values.MetricsRawRetentionHours, &values.MetricsOneMinuteRetentionHours, &values.MetricsTenMinuteRetentionHours,
		&values.DeveloperMode)
	if scanError != nil {
		return Values{}, scanError
	}
	values.ReleaseFilesURL = releaseFilesURL.String
	values.ReleaseRedirectServers = DefaultValues().ReleaseRedirectServers
	if releaseRedirectServers.Valid {
		if decodeError := json.Unmarshal([]byte(releaseRedirectServers.String), &values.ReleaseRedirectServers); decodeError != nil {
			return Values{}, fmt.Errorf("decoding the redirect servers: %w", decodeError)
		}
	}
	values.AgentImageRepository = agentImageRepository.String
	values.HubAddress = hubAddress.String
	return values, nil
}

// Update validates every change in update and applies them together, or,
// if any is invalid, none of them. It returns the settings after the update,
// as Get would.
// sourceIP is the caller's address, for the audit entries ("" if unknown).
// Turning developer mode off disables developerModules on every machine in the
// same transaction, and then has their agents told and the change published on
// the machines' topics. developerModules is used for nothing else and may be nil:
// an update that would turn developer mode off then returns an error and changes
// and audits nothing.
//
// Each setting whose value changes gets a setting.changed audit entry with
// its old and new values, appended before the update commits; a change to
// the value a setting already has writes nothing. It returns an
// *InvalidUpdateError naming each invalid value. The order of the retention
// settings is judged as it would be after the update, once each value is
// acceptable by itself.
func (store *Store) Update(ctx context.Context, update Update, developerModules DeveloperModules, sourceIP string) (Values, error) {
	normalized, invalidError := update.normalize()
	if invalidError != nil {
		return Values{}, invalidError
	}

	var updated Values
	var hasFetchSettingsChange bool
	var changedMachineIDs []string
	updateError := database.InTransaction(ctx, store.mainDatabase, func(transaction *sql.Tx) error {
		// The transaction's first statement is a write, so it holds the write
		// lock from the start: reading first and writing after would fail
		// (SQLITE_BUSY) whenever another connection wrote in between. This
		// one changes nothing and returns the current values.
		current, scanError := scanValues(transaction.QueryRowContext(ctx, `
			UPDATE settings SET id = id WHERE id = 1
			RETURNING release_files_url, release_redirect_servers, agent_image_repository, hub_address,
				metrics_raw_retention_hours, metrics_one_minute_retention_hours, metrics_ten_minute_retention_hours, developer_mode`))
		if scanError != nil {
			return fmt.Errorf("reading the settings: %w", scanError)
		}
		updated = normalized.applyTo(current)
		if invalidFields := normalized.checkRetentionOrder(updated); len(invalidFields) > 0 {
			return &InvalidUpdateError{Fields: invalidFields}
		}
		changes := changesBetween(current, updated)
		if len(changes) == 0 {
			return nil
		}
		isDeveloperModeEnding := current.DeveloperMode && !updated.DeveloperMode
		if isDeveloperModeEnding && developerModules == nil {
			return errors.New("developer mode can't be turned off without the modules to disable")
		}

		storedRedirectServers, encodeError := encodeRedirectServers(updated.ReleaseRedirectServers)
		if encodeError != nil {
			return encodeError
		}
		_, writeError := transaction.ExecContext(ctx, `
			UPDATE settings SET release_files_url = ?, release_redirect_servers = ?, agent_image_repository = ?, hub_address = ?,
				metrics_raw_retention_hours = ?, metrics_one_minute_retention_hours = ?, metrics_ten_minute_retention_hours = ?,
				developer_mode = ?
			WHERE id = 1`,
			nullUnlessSet(updated.ReleaseFilesURL), storedRedirectServers,
			nullUnlessSet(updated.AgentImageRepository), nullUnlessSet(updated.HubAddress),
			updated.MetricsRawRetentionHours, updated.MetricsOneMinuteRetentionHours, updated.MetricsTenMinuteRetentionHours,
			updated.DeveloperMode)
		if writeError != nil {
			return fmt.Errorf("storing the settings: %w", writeError)
		}
		for _, change := range changes {
			if auditError := store.auditChange(ctx, change, sourceIP); auditError != nil {
				return auditError
			}
		}
		if isDeveloperModeEnding {
			var disableError error
			if changedMachineIDs, disableError = developerModules.DisableDeveloperModules(ctx, transaction, sourceIP); disableError != nil {
				return disableError
			}
		}
		hasFetchSettingsChange = updated.ReleaseFilesURL != current.ReleaseFilesURL ||
			!slices.Equal(updated.ReleaseRedirectServers, current.ReleaseRedirectServers)
		return nil
	})
	if updateError != nil {
		return Values{}, fmt.Errorf("updating the settings: %w", updateError)
	}
	if hasFetchSettingsChange {
		select {
		case store.fetchSettingsChanged <- struct{}{}:
		default:
			// A signal is already waiting; the fetcher reads the settings
			// afresh when it wakes, so one is enough.
		}
	}
	for _, machineID := range changedMachineIDs {
		developerModules.SendModules(machineID)
	}
	return updated.withoutRefusedURL(), nil
}

// applyTo returns values with the update's changes made.
func (update Update) applyTo(values Values) Values {
	defaults := DefaultValues()
	applyChange(&values.ReleaseFilesURL, update.ReleaseFilesURL)
	if update.ReleaseRedirectServers != nil {
		values.ReleaseRedirectServers = update.ReleaseRedirectServers.Servers
		if update.ReleaseRedirectServers.SetsDefault {
			values.ReleaseRedirectServers = defaults.ReleaseRedirectServers
		}
	}
	applyChange(&values.AgentImageRepository, update.AgentImageRepository)
	applyChange(&values.HubAddress, update.HubAddress)
	applyHoursChange(&values.MetricsRawRetentionHours, update.MetricsRawRetentionHours, defaults.MetricsRawRetentionHours)
	applyHoursChange(&values.MetricsOneMinuteRetentionHours, update.MetricsOneMinuteRetentionHours, defaults.MetricsOneMinuteRetentionHours)
	applyHoursChange(&values.MetricsTenMinuteRetentionHours, update.MetricsTenMinuteRetentionHours, defaults.MetricsTenMinuteRetentionHours)
	if update.DeveloperMode != nil {
		values.DeveloperMode = *update.DeveloperMode
	}
	return values
}

// applyChange applies change, if any, to the value at setting.
func applyChange(setting *string, change *Change) {
	if change == nil {
		return
	}
	*setting = change.Value
	if change.ClearsValue {
		*setting = ""
	}
}

// applyHoursChange applies change, if any, to the hours at setting.
func applyHoursChange(setting *int, change *HoursChange, defaultHours int) {
	if change == nil {
		return
	}
	*setting = change.Hours
	if change.SetsDefault {
		*setting = defaultHours
	}
}

// valueChange is a setting whose value an update changed, with the values as
// the audit log records them: null for a setting with no value.
type valueChange struct {
	name               Name
	oldValue, newValue any
}

// changesBetween returns the settings that differ between currentValues and
// updatedValues, in the order of Values' fields.
func changesBetween(currentValues, updatedValues Values) []valueChange {
	settings := []valueChange{
		{NameReleaseFilesURL, nullUnlessSet(currentValues.ReleaseFilesURL), nullUnlessSet(updatedValues.ReleaseFilesURL)},
		{NameReleaseRedirectServers, currentValues.ReleaseRedirectServers, updatedValues.ReleaseRedirectServers},
		{NameAgentImageRepository, nullUnlessSet(currentValues.AgentImageRepository), nullUnlessSet(updatedValues.AgentImageRepository)},
		{NameHubAddress, nullUnlessSet(currentValues.HubAddress), nullUnlessSet(updatedValues.HubAddress)},
		{NameMetricsRawRetentionHours, currentValues.MetricsRawRetentionHours, updatedValues.MetricsRawRetentionHours},
		{NameMetricsOneMinuteRetentionHours, currentValues.MetricsOneMinuteRetentionHours, updatedValues.MetricsOneMinuteRetentionHours},
		{NameMetricsTenMinuteRetentionHours, currentValues.MetricsTenMinuteRetentionHours, updatedValues.MetricsTenMinuteRetentionHours},
		{NameDeveloperMode, currentValues.DeveloperMode, updatedValues.DeveloperMode},
	}
	changes := make([]valueChange, 0, len(settings))
	for _, setting := range settings {
		// Not with !=, which panics for a list.
		if !reflect.DeepEqual(setting.oldValue, setting.newValue) {
			changes = append(changes, setting)
		}
	}
	return changes
}

// auditChange appends the setting.changed entry for change.
func (store *Store) auditChange(ctx context.Context, change valueChange, sourceIP string) error {
	return store.auditLog.Append(ctx, audit.Entry{
		ActorType:  audit.ActorAnonymous,
		Action:     "setting.changed",
		TargetType: "setting",
		TargetID:   string(change.name),
		TargetName: string(change.name),
		Result:     audit.ResultSuccess,
		SourceIP:   sourceIP,
		Details:    map[string]any{"old": change.oldValue, "new": change.newValue},
	})
}

// nullUnlessSet returns value, or nil for a setting with no value, which
// the database stores as NULL and JSON encodes as null.
func nullUnlessSet(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// encodeRedirectServers returns the JSON text that the database stores for
// redirect servers, or nil for the default, which it stores as NULL.
func encodeRedirectServers(redirectServers []string) (any, error) {
	if slices.Equal(redirectServers, DefaultValues().ReleaseRedirectServers) {
		return nil, nil
	}
	encoded, encodeError := json.Marshal(redirectServers)
	if encodeError != nil {
		return nil, fmt.Errorf("encoding the redirect servers: %w", encodeError)
	}
	return string(encoded), nil
}

// normalize checks each change against its setting's rules and returns the
// update with its values in stored form, or an *InvalidUpdateError naming
// each one that failed. Clearing a setting is always valid.
func (update Update) normalize() (Update, error) {
	var invalidFields []InvalidField
	normalized := Update{}
	if update.ReleaseFilesURL != nil {
		normalized.ReleaseFilesURL = &Change{ClearsValue: update.ReleaseFilesURL.ClearsValue}
		if !update.ReleaseFilesURL.ClearsValue {
			releaseFilesURL, isValid := distribution.NormalizeReleaseFilesURL(update.ReleaseFilesURL.Value)
			if !isValid {
				invalidFields = append(invalidFields, InvalidField{Name: NameReleaseFilesURL, Detail: releaseFilesURLDetail})
			}
			normalized.ReleaseFilesURL.Value = releaseFilesURL
		}
	}
	if update.ReleaseRedirectServers != nil {
		normalized.ReleaseRedirectServers = &ServersChange{SetsDefault: update.ReleaseRedirectServers.SetsDefault}
		if !update.ReleaseRedirectServers.SetsDefault {
			redirectServers, isValid := normalizeRedirectServers(update.ReleaseRedirectServers.Servers)
			if !isValid {
				invalidFields = append(invalidFields, InvalidField{Name: NameReleaseRedirectServers, Detail: redirectServersDetail})
			}
			normalized.ReleaseRedirectServers.Servers = redirectServers
		}
	}
	if update.AgentImageRepository != nil {
		normalized.AgentImageRepository = &Change{ClearsValue: update.AgentImageRepository.ClearsValue}
		if !update.AgentImageRepository.ClearsValue {
			if !distribution.IsAgentImageRepository(update.AgentImageRepository.Value) {
				invalidFields = append(invalidFields, InvalidField{Name: NameAgentImageRepository, Detail: agentImageRepositoryDetail})
			}
			normalized.AgentImageRepository.Value = update.AgentImageRepository.Value
		}
	}
	if update.HubAddress != nil {
		normalized.HubAddress = &Change{ClearsValue: update.HubAddress.ClearsValue}
		if !update.HubAddress.ClearsValue {
			hubAddress, detail := normalizeHubAddress(update.HubAddress.Value)
			if detail != "" {
				invalidFields = append(invalidFields, InvalidField{Name: NameHubAddress, Detail: detail})
			}
			normalized.HubAddress.Value = hubAddress
		}
	}
	normalized.MetricsRawRetentionHours = update.MetricsRawRetentionHours
	normalized.MetricsOneMinuteRetentionHours = update.MetricsOneMinuteRetentionHours
	normalized.MetricsTenMinuteRetentionHours = update.MetricsTenMinuteRetentionHours
	normalized.DeveloperMode = update.DeveloperMode
	invalidFields = append(invalidFields, update.checkRetentionBounds()...)
	if len(invalidFields) > 0 {
		return Update{}, &InvalidUpdateError{Fields: invalidFields}
	}
	return normalized, nil
}
