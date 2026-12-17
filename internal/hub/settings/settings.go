// Package settings is the hub's settings that are set through the API and
// stored in elohim.db, as opposed to its bootstrap configuration (hub.Config).
// It owns each setting's rules, and audits every change.
package settings

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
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
)

// Values is every setting's current value. An empty string is a setting
// with no value.
type Values struct {
	// ReleaseFilesURL is an https:// URL without a trailing slash, under
	// which each release's files are in v<version>/.
	ReleaseFilesURL string
	// AgentImageRepository is a registry host and repository path, with no
	// tag or digest.
	AgentImageRepository string
}

// Change is a new value for one setting: Value, or no value if ClearsValue
// is set.
type Change struct {
	ClearsValue bool
	Value       string
}

// Update is a change to some settings. A nil field leaves its setting as it
// is.
type Update struct {
	ReleaseFilesURL      *Change
	AgentImageRepository *Change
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
// without a restart.
func (store *Store) Get(ctx context.Context) (Values, error) {
	var releaseFilesURL, agentImageRepository sql.NullString
	scanError := store.mainDatabase.QueryRowContext(ctx,
		"SELECT release_files_url, agent_image_repository FROM settings WHERE id = 1").
		Scan(&releaseFilesURL, &agentImageRepository)
	if scanError != nil {
		return Values{}, fmt.Errorf("reading the settings: %w", scanError)
	}
	return Values{ReleaseFilesURL: releaseFilesURL.String, AgentImageRepository: agentImageRepository.String}, nil
}

// Update validates every change in update and applies them together, or,
// if any is invalid, none of them. It returns the settings after the update.
// sourceIP is the caller's address, for the audit entries ("" if unknown).
//
// Each setting whose value changes gets a setting.changed audit entry with
// its old and new values, appended before the update commits; a change to
// the value a setting already has writes nothing. It returns an
// *InvalidUpdateError naming each invalid value.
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
		var currentReleaseFilesURL, currentAgentImageRepository sql.NullString
		scanError := transaction.QueryRowContext(ctx, `
			UPDATE settings SET id = id WHERE id = 1
			RETURNING release_files_url, agent_image_repository`).
			Scan(&currentReleaseFilesURL, &currentAgentImageRepository)
		if scanError != nil {
			return fmt.Errorf("reading the settings: %w", scanError)
		}
		updated = Values{ReleaseFilesURL: currentReleaseFilesURL.String, AgentImageRepository: currentAgentImageRepository.String}
		changedReleaseFilesURL := applyChange(&updated.ReleaseFilesURL, normalized.ReleaseFilesURL)
		changedAgentImageRepository := applyChange(&updated.AgentImageRepository, normalized.AgentImageRepository)
		if !changedReleaseFilesURL && !changedAgentImageRepository {
			return nil
		}

		_, writeError := transaction.ExecContext(ctx,
			"UPDATE settings SET release_files_url = ?, agent_image_repository = ? WHERE id = 1",
			nullUnlessSet(updated.ReleaseFilesURL), nullUnlessSet(updated.AgentImageRepository))
		if writeError != nil {
			return fmt.Errorf("storing the settings: %w", writeError)
		}
		if changedReleaseFilesURL {
			if auditError := store.auditChange(ctx, NameReleaseFilesURL, currentReleaseFilesURL.String, updated.ReleaseFilesURL, sourceIP); auditError != nil {
				return auditError
			}
		}
		if changedAgentImageRepository {
			if auditError := store.auditChange(ctx, NameAgentImageRepository, currentAgentImageRepository.String, updated.AgentImageRepository, sourceIP); auditError != nil {
				return auditError
			}
		}
		releaseFilesURLChanged = changedReleaseFilesURL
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
	return updated, nil
}

// applyChange applies change, if any, to the value at setting and reports
// whether that changed it.
func applyChange(setting *string, change *Change) (changed bool) {
	if change == nil {
		return false
	}
	newValue := change.Value
	if change.ClearsValue {
		newValue = ""
	}
	if newValue == *setting {
		return false
	}
	*setting = newValue
	return true
}

// auditChange appends the setting.changed entry for name. A setting with no
// value is recorded as null.
func (store *Store) auditChange(ctx context.Context, name Name, oldValue, newValue string, sourceIP string) error {
	return store.auditLog.Append(ctx, audit.Entry{
		ActorType:  audit.ActorAnonymous,
		Action:     "setting.changed",
		TargetType: "setting",
		TargetID:   string(name),
		TargetName: string(name),
		Result:     audit.ResultSuccess,
		SourceIP:   sourceIP,
		Details:    map[string]any{"old": nullUnlessSet(oldValue), "new": nullUnlessSet(newValue)},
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
			releaseFilesURL, detail := normalizeReleaseFilesURL(update.ReleaseFilesURL.Value)
			if detail != "" {
				invalidFields = append(invalidFields, InvalidField{Name: NameReleaseFilesURL, Detail: detail})
			}
			normalized.ReleaseFilesURL.Value = releaseFilesURL
		}
	}
	if update.AgentImageRepository != nil {
		normalized.AgentImageRepository = &Change{ClearsValue: update.AgentImageRepository.ClearsValue}
		if !update.AgentImageRepository.ClearsValue {
			if detail := checkAgentImageRepository(update.AgentImageRepository.Value); detail != "" {
				invalidFields = append(invalidFields, InvalidField{Name: NameAgentImageRepository, Detail: detail})
			}
			normalized.AgentImageRepository.Value = update.AgentImageRepository.Value
		}
	}
	if len(invalidFields) > 0 {
		return Update{}, &InvalidUpdateError{Fields: invalidFields}
	}
	return normalized, nil
}
