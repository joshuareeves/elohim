package restore

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"elohim/internal/hub/backup"
	"elohim/internal/hub/vault"
)

// errDamaged is for a document that isn't what a swap has written. Its text completes a message:
// the file is damaged.
var errDamaged = errors.New("damaged")

// document is the content of a file that a swap leaves for a later one or for a later start: a
// plan or a replacedNote. Another version of the hub may read it, an older one too. So the JSON only
// ever gets additions, which a version that doesn't know them ignores, and which can be missing.
type document interface {
	// check returns an error if this isn't what a swap writes. It checks everything that gets
	// into a path, a message or the hub's log. The error repeats nothing of the content.
	check() error
}

// writeDocument writes content as JSON to a new file at path. It refuses what readDocument would
// call damaged.
func (data *HubData) writeDocument(path string, content document) error {
	if checkError := content.check(); checkError != nil {
		return fmt.Errorf("checking %s: %w", filepath.Base(path), checkError)
	}
	encoded, encodeError := json.Marshal(content)
	if encodeError != nil {
		return fmt.Errorf("encoding %s: %w", filepath.Base(path), encodeError)
	}
	return data.files.writeFile(path, encoded)
}

// readDocument reads the file at path into content. An error of the file system comes without
// the path. Every other one wraps errDamaged, and repeats nothing of the file.
func readDocument(path string, content document) error {
	encoded, readError := os.ReadFile(filepath.Clean(path))
	if readError != nil {
		return backup.WithoutPath(readError)
	}
	if decodeError := json.Unmarshal(encoded, content); decodeError != nil {
		return fmt.Errorf("%w: %w", errDamaged, &decodingError{cause: decodeError})
	}
	if checkError := content.check(); checkError != nil {
		return fmt.Errorf("%w: %w", errDamaged, checkError)
	}
	return nil
}

// decodingError is an error of the JSON decoder without its text, which can quote the file.
type decodingError struct {
	cause error
}

// Error implements error.
func (decodingError *decodingError) Error() string {
	var syntaxError *json.SyntaxError
	if errors.As(decodingError.cause, &syntaxError) {
		return fmt.Sprintf("it isn't valid JSON at byte %d", syntaxError.Offset)
	}
	return "a value in it has the wrong form"
}

// Unwrap returns the error of the decoder. Its text belongs into no message.
func (decodingError *decodingError) Unwrap() error { return decodingError.cause }

// check implements document. It leaves out who has ordered the restore, which gets into nothing but
// columns of the audit log, and RestoredRecord, which is only compared.
func (plan *plan) check() error {
	switch {
	case !idPattern.MatchString(plan.ID):
		return errors.New("it has no valid ID")
	case !vault.IsMasterKeyID(plan.MasterKeyID):
		return errors.New("it has no valid ID of a master key")
	case plan.Content.BackupName != ReplacedDataName && !backup.IsFileName(plan.Content.BackupName) && !IsUpdateSnapshotName(plan.Content.BackupName):
		return errors.New("it has no valid name of a backup or a snapshot")
	case !backup.IsHubVersion(plan.Content.HubVersion):
		return errors.New("it has no valid version of a hub")
	}
	return nil
}

// check implements document. The hub may have had no master key.
func (note *replacedNote) check() error {
	if note.MasterKeyID != "" && !vault.IsMasterKeyID(note.MasterKeyID) {
		return errors.New("it has no valid ID of a master key")
	}
	if !backup.IsHubVersion(note.HubVersion) {
		return errors.New("it has no valid version of a hub")
	}
	return nil
}
