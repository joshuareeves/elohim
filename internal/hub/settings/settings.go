// Package settings is the hub's settings that are set through the API and
// stored in elohim.db, as opposed to its bootstrap configuration (hub.Config).
// It owns each setting's rules, except those of the two addresses that agents
// check too (package distribution), and audits every change.
package settings

import (
	"context"
	"database/sql"
	"fmt"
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
)

// Values is every setting's current value. An empty string is a setting
// with no value; the retention hours always have one.
type Values struct {
	// ReleaseFilesURL is an https:// URL without a trailing slash, under
	// which each release's files are in v<version>/.
	ReleaseFilesURL string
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
}

// DefaultValues returns the settings of a hub on which none was changed. A
// retention setting that is cleared goes back to its value here.
func DefaultValues() Values {
	return Values{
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
	AgentImageRepository           *Change
	HubAddress                     *Change
	MetricsRawRetentionHours       *HoursChange
	MetricsOneMinuteRetentionHours *HoursChange
	MetricsTenMinuteRetentionHours *HoursChange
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
	// releaseFilesURLChanged gets a signal, without blocking, after an
	// update changes the release files URL.
	releaseFilesURLChanged chan<- struct{}
}

// NewStore returns the settings stored in mainDatabase, which must already
// be migrated, auditing changes to auditLog. After a committed update that
// changes the release files URL, it sends on releaseFilesURLChanged unless a
// signal is already waiting there, so give it a channel with a buffer of one
// that the release fetcher reads: a setting made after start is then picked
// up at once instead of after the fetcher's backoff.
func NewStore(mainDatabase *sql.DB, auditLog *audit.Log, releaseFilesURLChanged chan<- struct{}) *Store {
	return &Store{mainDatabase: mainDatabase, auditLog: auditLog, releaseFilesURLChanged: releaseFilesURLChanged}
}

// Get returns the current settings. Code that needs a setting reads it here
// each time it's used, rather than keeping a copy, so a change applies
// without a restart. A stored release files URL that the rules don't allow,
// such as one stored when they allowed more, is returned as no value.
func (store *Store) Get(ctx context.Context) (Values, error) {
	values, scanError := scanValues(store.mainDatabase.QueryRowContext(ctx, `
		SELECT release_files_url, agent_image_repository, hub_address,
			metrics_raw_retention_hours, metrics_one_minute_retention_hours, metrics_ten_minute_retention_hours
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
	var releaseFilesURL, agentImageRepository, hubAddress sql.NullString
	scanError := row.Scan(&releaseFilesURL, &agentImageRepository, &hubAddress,
		&values.MetricsRawRetentionHours, &values.MetricsOneMinuteRetentionHours, &values.MetricsTenMinuteRetentionHours)
	if scanError != nil {
		return Values{}, scanError
	}
	values.ReleaseFilesURL = releaseFilesURL.String
	values.AgentImageRepository = agentImageRepository.String
	values.HubAddress = hubAddress.String
	return values, nil
}

// Update validates every change in update and applies them together, or,
// if any is invalid, none of them. It returns the settings after the update,
// as Get would.
// sourceIP is the caller's address, for the audit entries ("" if unknown).
//
// Each setting whose value changes gets a setting.changed audit entry with
// its old and new values, appended before the update commits; a change to
// the value a setting already has writes nothing. It returns an
// *InvalidUpdateError naming each invalid value. The order of the retention
// settings is judged as it would be after the update, once each value is
// acceptable by itself.
func (store *Store) Update(ctx context.Context, update Update, sourceIP string) (Values, error) {
	normalized, invalidError := update.normalize()
	if invalidError != nil {
		return Values{}, invalidError
	}

	var updated Values
	var releaseFilesURLChanged bool
	updateError := database.InTransaction(ctx, store.mainDatabase, func(transaction *sql.Tx) error {
		// The transaction's first statement is a write, so it holds the write
		// lock from the start: reading first and writing after would fail
		// (SQLITE_BUSY) whenever another connection wrote in between. This
		// one changes nothing and returns the current values.
		current, scanError := scanValues(transaction.QueryRowContext(ctx, `
			UPDATE settings SET id = id WHERE id = 1
			RETURNING release_files_url, agent_image_repository, hub_address,
				metrics_raw_retention_hours, metrics_one_minute_retention_hours, metrics_ten_minute_retention_hours`))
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

		_, writeError := transaction.ExecContext(ctx, `
			UPDATE settings SET release_files_url = ?, agent_image_repository = ?, hub_address = ?,
				metrics_raw_retention_hours = ?, metrics_one_minute_retention_hours = ?, metrics_ten_minute_retention_hours = ?
			WHERE id = 1`,
			nullUnlessSet(updated.ReleaseFilesURL), nullUnlessSet(updated.AgentImageRepository), nullUnlessSet(updated.HubAddress),
			updated.MetricsRawRetentionHours, updated.MetricsOneMinuteRetentionHours, updated.MetricsTenMinuteRetentionHours)
		if writeError != nil {
			return fmt.Errorf("storing the settings: %w", writeError)
		}
		for _, change := range changes {
			if auditError := store.auditChange(ctx, change, sourceIP); auditError != nil {
				return auditError
			}
		}
		releaseFilesURLChanged = updated.ReleaseFilesURL != current.ReleaseFilesURL
		return nil
	})
	if updateError != nil {
		return Values{}, fmt.Errorf("updating the settings: %w", updateError)
	}
	if releaseFilesURLChanged {
		select {
		case store.releaseFilesURLChanged <- struct{}{}:
		default:
			// A signal is already waiting; the fetcher reads the setting
			// afresh when it wakes, so one is enough.
		}
	}
	return updated.withoutRefusedURL(), nil
}

// applyTo returns values with the update's changes made.
func (update Update) applyTo(values Values) Values {
	defaults := DefaultValues()
	applyChange(&values.ReleaseFilesURL, update.ReleaseFilesURL)
	applyChange(&values.AgentImageRepository, update.AgentImageRepository)
	applyChange(&values.HubAddress, update.HubAddress)
	applyHoursChange(&values.MetricsRawRetentionHours, update.MetricsRawRetentionHours, defaults.MetricsRawRetentionHours)
	applyHoursChange(&values.MetricsOneMinuteRetentionHours, update.MetricsOneMinuteRetentionHours, defaults.MetricsOneMinuteRetentionHours)
	applyHoursChange(&values.MetricsTenMinuteRetentionHours, update.MetricsTenMinuteRetentionHours, defaults.MetricsTenMinuteRetentionHours)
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
		{NameAgentImageRepository, nullUnlessSet(currentValues.AgentImageRepository), nullUnlessSet(updatedValues.AgentImageRepository)},
		{NameHubAddress, nullUnlessSet(currentValues.HubAddress), nullUnlessSet(updatedValues.HubAddress)},
		{NameMetricsRawRetentionHours, currentValues.MetricsRawRetentionHours, updatedValues.MetricsRawRetentionHours},
		{NameMetricsOneMinuteRetentionHours, currentValues.MetricsOneMinuteRetentionHours, updatedValues.MetricsOneMinuteRetentionHours},
		{NameMetricsTenMinuteRetentionHours, currentValues.MetricsTenMinuteRetentionHours, updatedValues.MetricsTenMinuteRetentionHours},
	}
	changes := make([]valueChange, 0, len(settings))
	for _, setting := range settings {
		if setting.oldValue != setting.newValue {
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
	invalidFields = append(invalidFields, update.checkRetentionBounds()...)
	if len(invalidFields) > 0 {
		return Update{}, &InvalidUpdateError{Fields: invalidFields}
	}
	return normalized, nil
}
