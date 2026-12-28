package hub

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/vault"
)

// Tests for spec m1/vault-pki; AC numbers refer to it.

const masterKeyWarning = "generated a new master key: back up the key file off-host now (e.g. in a password manager); without it, the vault and database backups can't be decrypted"

// startAndStop runs the hub until it serves, stops it, and returns its logs.
func startAndStop(test *testing.T, dataDirectory string) string {
	test.Helper()
	hub := startHubWithoutUsers(test, dataDirectory)
	if stopError := hub.stop(); stopError != nil {
		test.Fatalf("Run returned %v, want nil", stopError)
	}
	return hub.logs.String()
}

// loggedField returns field of the log line with message, failing the test
// if there's no such line or the field isn't a string.
func loggedField(test *testing.T, logs, message, field string) string {
	test.Helper()
	entry, found := findLogEntry(test, logs, message)
	if !found {
		test.Fatalf("no %q log line; logs:\n%s", message, logs)
	}
	value, isString := entry[field].(string)
	if !isString {
		test.Fatalf("the %q log line has no string field %s: %v", message, field, entry)
	}
	return value
}

// auditActions reads the actions recorded in the data directory's audit.db.
func auditActions(test *testing.T, dataDirectory string) []string {
	test.Helper()
	auditDatabase, openError := database.Open(context.Background(), auditDatabasePath(dataDirectory))
	if openError != nil {
		test.Fatal(openError)
	}
	records, readError := audit.New(auditDatabase).Read(context.Background(), 0, 100)
	if closeError := auditDatabase.Close(); readError != nil || closeError != nil {
		test.Fatal(errors.Join(readError, closeError))
	}
	actions := make([]string, 0, len(records))
	for _, record := range records {
		actions = append(actions, record.Action)
	}
	return actions
}

// writeRandomKeyFile writes a valid master key file for a fresh random key.
func writeRandomKeyFile(test *testing.T, path string) {
	test.Helper()
	key := make([]byte, 32)
	if _, randomError := rand.Read(key); randomError != nil {
		test.Fatal(randomError)
	}
	line := fmt.Sprintf("elohim-master-key-v1:%s\n", base64.StdEncoding.EncodeToString(key))
	if writeError := os.WriteFile(path, []byte(line), 0o400); writeError != nil {
		test.Fatal(writeError)
	}
}

func runOnce(test *testing.T, dataDirectory string) error {
	test.Helper()
	return Run(context.Background(), testConfig(dataDirectory, "127.0.0.1:0"), slog.New(slog.DiscardHandler))
}

// AC-2, AC-13, AC-17: a first start generates the master key file at the
// default path (mode 0400), warns to back it up without logging it, logs the
// CA fingerprint and hub pin, and audits the key, the CA, the
// identity and (m2/hub-tls AC-10) the TLS certificate.
func TestFirstStartCreatesTheMasterKeyCAAndIdentity(test *testing.T) {
	dataDirectory := ownerOnlyDirectory(test)

	logs := startAndStop(test, dataDirectory)

	keyFile := filepath.Join(dataDirectory, "master.key")
	keyFileDetails, inspectError := os.Stat(keyFile)
	if inspectError != nil {
		test.Fatalf("no master key file at the default path: %v", inspectError)
	}
	if permissions := keyFileDetails.Mode().Perm(); permissions != 0o400 {
		test.Errorf("master key file mode %04o, want 0400", permissions)
	}
	warning, warned := findLogEntry(test, logs, masterKeyWarning)
	if !warned || warning["level"] != "WARN" || warning["path"] != keyFile {
		test.Errorf("warning %v (found: %v), want a WARN naming %s", warning, warned, keyFile)
	}
	content, readError := os.ReadFile(filepath.Clean(keyFile))
	if readError != nil {
		test.Fatal(readError)
	}
	encodedKey := strings.TrimSpace(strings.TrimPrefix(string(content), "elohim-master-key-v1:"))
	if strings.Contains(logs, encodedKey) {
		test.Error("the logs contain the master key")
	}
	if fingerprint := loggedField(test, logs, "agent CA ready", "fingerprint"); !strings.HasPrefix(fingerprint, "sha256:") {
		test.Errorf("agent CA fingerprint %q, want sha256:<hex>", fingerprint)
	}
	if pin := loggedField(test, logs, "hub identity ready", "pin"); !strings.HasPrefix(pin, "sha256:") {
		test.Errorf("hub pin %q, want sha256:<hex>", pin)
	}

	want := []string{"master_key.generated", "agent_ca.created", "hub_identity.created", "tls_certificate.created"}
	if actions := auditActions(test, dataDirectory); !slices.Equal(actions, want) {
		test.Errorf("audit actions %v, want %v", actions, want)
	}
}

// AC-10, AC-17: a restart loads the same CA and identity, generates
// nothing, and audits nothing new.
func TestRestartLoadsTheSameKeys(test *testing.T) {
	dataDirectory := ownerOnlyDirectory(test)
	firstLogs := startAndStop(test, dataDirectory)
	firstActions := auditActions(test, dataDirectory)

	secondLogs := startAndStop(test, dataDirectory)

	if loggedField(test, secondLogs, noUsersMessage, "setup_token") == "" {
		test.Error("the hub logged an empty setup token")
	}
	for _, logged := range []struct{ message, field string }{{"agent CA ready", "fingerprint"}, {"hub identity ready", "pin"}, {"agent CA ready", "id"}} {
		firstValue, secondValue := loggedField(test, firstLogs, logged.message, logged.field), loggedField(test, secondLogs, logged.message, logged.field)
		if firstValue != secondValue {
			test.Errorf("%s %s changed across a restart: %s, then %s", logged.message, logged.field, firstValue, secondValue)
		}
	}
	if _, warned := findLogEntry(test, secondLogs, masterKeyWarning); warned {
		test.Error("a restart warned about a newly generated master key")
	}
	if actions := auditActions(test, dataDirectory); !slices.Equal(actions, firstActions) {
		test.Errorf("audit actions after a restart %v, want only the first start's %v", actions, firstActions)
	}
}

// AC-17: with a mounted master key, nothing records a generated key.
func TestFirstStartWithAMountedKeyDoesNotAuditItAsGenerated(test *testing.T) {
	dataDirectory := ownerOnlyDirectory(test)
	writeRandomKeyFile(test, filepath.Join(dataDirectory, "master.key"))

	logs := startAndStop(test, dataDirectory)

	if _, warned := findLogEntry(test, logs, masterKeyWarning); warned {
		test.Error("warned about generating a key that was mounted")
	}
	want := []string{"agent_ca.created", "hub_identity.created", "tls_certificate.created"}
	if actions := auditActions(test, dataDirectory); !slices.Equal(actions, want) {
		test.Errorf("audit actions %v, want %v", actions, want)
	}
}

// AC-3: once secrets exist, a missing key file stops the hub, and none is
// generated.
func TestRunRefusesAMissingMasterKeyOnceSecretsExist(test *testing.T) {
	dataDirectory := ownerOnlyDirectory(test)
	startAndStop(test, dataDirectory)
	keyFile := filepath.Join(dataDirectory, "master.key")
	if removeError := os.Remove(keyFile); removeError != nil {
		test.Fatal(removeError)
	}

	runError := runOnce(test, dataDirectory)

	if !errors.Is(runError, vault.ErrMasterKeyMissing) || !strings.Contains(runError.Error(), keyFile) {
		test.Errorf("Run returned %v, want ErrMasterKeyMissing naming %s", runError, keyFile)
	}
	if _, inspectError := os.Stat(keyFile); !errors.Is(inspectError, os.ErrNotExist) {
		test.Errorf("a master key was generated while secrets exist (stat error: %v)", inspectError)
	}
}

// AC-4: an unusable key file stops the hub with its own error for each case.
func TestRunRefusesAnUnusableMasterKeyFile(test *testing.T) {
	cases := []struct {
		name      string
		replace   func(test *testing.T, keyFile string)
		wantError error
	}{
		{"readable by group", func(test *testing.T, keyFile string) {
			//nolint:gosec // G302: the loose mode is the point of this case.
			if modeError := os.Chmod(keyFile, 0o440); modeError != nil {
				test.Fatal(modeError)
			}
		}, vault.ErrMasterKeyPermissions},
		{"invalid format", func(test *testing.T, keyFile string) {
			replaceFile(test, keyFile, "this is not a master key\n")
		}, vault.ErrMasterKeyFormat},
		{"unsupported version", func(test *testing.T, keyFile string) {
			replaceFile(test, keyFile, "elohim-master-key-v2:AAAA\n")
		}, vault.ErrMasterKeyVersion},
		{"another key", func(test *testing.T, keyFile string) {
			removeFile(test, keyFile)
			writeRandomKeyFile(test, keyFile)
		}, vault.ErrMasterKeyMismatch},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			dataDirectory := ownerOnlyDirectory(test)
			startAndStop(test, dataDirectory)
			testCase.replace(test, filepath.Join(dataDirectory, "master.key"))

			if runError := runOnce(test, dataDirectory); !errors.Is(runError, testCase.wantError) {
				test.Errorf("Run returned %v, want %v", runError, testCase.wantError)
			}
		})
	}
}

func removeFile(test *testing.T, path string) {
	test.Helper()
	if removeError := os.Remove(path); removeError != nil {
		test.Fatal(removeError)
	}
}

func replaceFile(test *testing.T, path, content string) {
	test.Helper()
	removeFile(test, path)
	if writeError := os.WriteFile(path, []byte(content), 0o400); writeError != nil {
		test.Fatal(writeError)
	}
}

// AC-11: an unknown algorithm in a key's record stops the hub with an error
// naming it.
func TestRunRefusesAnUnknownKeyAlgorithm(test *testing.T) {
	for _, update := range []string{"UPDATE agent_cas SET algorithm = 'ml-dsa-87'", "UPDATE hub_identities SET algorithm = 'ml-dsa-87'"} {
		test.Run(update, func(test *testing.T) {
			dataDirectory := ownerOnlyDirectory(test)
			startAndStop(test, dataDirectory)
			executeOn(test, mainDatabasePath(dataDirectory), update)

			if runError := runOnce(test, dataDirectory); runError == nil || !strings.Contains(runError.Error(), "ml-dsa-87") {
				test.Errorf("Run returned %v, want an error naming ml-dsa-87", runError)
			}
		})
	}
}

func executeOn(test *testing.T, path, statement string) {
	test.Helper()
	pool, openError := database.Open(context.Background(), path)
	if openError != nil {
		test.Fatal(openError)
	}
	_, executeError := pool.ExecContext(context.Background(), statement)
	if closeError := pool.Close(); executeError != nil || closeError != nil {
		test.Fatal(errors.Join(executeError, closeError))
	}
}

// AC-14: the hub opens audit.db in WAL mode, migrated, before recording.
func TestRunOpensTheAuditDatabaseInWriteAheadLogMode(test *testing.T) {
	dataDirectory := ownerOnlyDirectory(test)
	startAndStop(test, dataDirectory)

	// WAL mode is stored in the file, so a plain connection, without the
	// pragmas database.Open sets, shows the mode the hub left it in.
	pool, openError := sql.Open("sqlite", auditDatabasePath(dataDirectory))
	if openError != nil {
		test.Fatal(openError)
	}
	var journalMode string
	scanError := pool.QueryRowContext(context.Background(), "PRAGMA journal_mode").Scan(&journalMode)
	if closeError := pool.Close(); scanError != nil || closeError != nil {
		test.Fatal(errors.Join(scanError, closeError))
	}
	if journalMode != "wal" {
		test.Errorf("audit.db journal mode %s, want wal", journalMode)
	}
	if actions := auditActions(test, dataDirectory); len(actions) != 4 {
		test.Errorf("audit actions %v, want the first start's four", actions)
	}
}

// AC-14: a newer audit schema doesn't stop the hub, which still audits.
func TestRunStartsWithANewerAuditSchema(test *testing.T) {
	dataDirectory := ownerOnlyDirectory(test)
	startAndStop(test, dataDirectory)
	// What a newer hub might have done: an extra nullable column, and a
	// schema version this hub doesn't know.
	executeOn(test, auditDatabasePath(dataDirectory), `
		ALTER TABLE audit_entries ADD COLUMN request_id TEXT;
		INSERT INTO goose_db_version (version_id, is_applied) VALUES (99999, 1);`)
	// Forgetting the identity makes the restart create one, so it has
	// something to audit.
	executeOn(test, mainDatabasePath(dataDirectory), "DELETE FROM hub_identities")

	logs := startAndStop(test, dataDirectory)

	if _, warned := findLogEntry(test, logs, "the audit database has a newer schema than this hub knows; using it, since audit migrations only ever add"); !warned {
		test.Errorf("no newer-schema warning; logs:\n%s", logs)
	}
	actions := auditActions(test, dataDirectory)
	if len(actions) != 5 || actions[4] != "hub_identity.created" {
		test.Errorf("audit actions %v, want a new hub_identity.created appended", actions)
	}
}

// AC-17 (audit before durable): if an audit entry can't be appended on first
// start, the hub stops and what that entry describes isn't stored (no key
// file, no record, no private key); the next start creates it and audits it.
func TestFirstStartStoresNothingItCouldNotAudit(test *testing.T) {
	cases := []struct {
		name string
		// trigger refuses some audit entries.
		trigger     string
		wantKeyFile bool
		// wantStoredKeys is how many of the agent CA, the hub identity and the
		// TLS certificate are stored, in that order.
		wantStoredKeys int
	}{
		{"master key entry refused",
			"CREATE TRIGGER refuse BEFORE INSERT ON audit_entries BEGIN SELECT RAISE(ABORT, 'audit log unavailable'); END", false, 0},
		{"agent CA entry refused",
			"CREATE TRIGGER refuse BEFORE INSERT ON audit_entries WHEN NEW.action = 'agent_ca.created' BEGIN SELECT RAISE(ABORT, 'audit log unavailable'); END",
			true, 0},
		{"hub identity entry refused",
			"CREATE TRIGGER refuse BEFORE INSERT ON audit_entries WHEN NEW.action = 'hub_identity.created' BEGIN SELECT RAISE(ABORT, 'audit log unavailable'); END",
			true, 1},
		{"TLS certificate entry refused",
			"CREATE TRIGGER refuse BEFORE INSERT ON audit_entries WHEN NEW.action = 'tls_certificate.created' BEGIN SELECT RAISE(ABORT, 'audit log unavailable'); END",
			true, 2},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			dataDirectory := ownerOnlyDirectory(test)
			migrateAuditDatabase(test, dataDirectory)
			executeOn(test, auditDatabasePath(dataDirectory), testCase.trigger)

			if runError := runOnce(test, dataDirectory); runError == nil {
				test.Fatal("the hub started although an audit entry was refused")
			}

			_, inspectError := os.Stat(filepath.Join(dataDirectory, "master.key"))
			if keyFileExists := inspectError == nil; keyFileExists != testCase.wantKeyFile {
				test.Errorf("master key file exists: %v, want %v", keyFileExists, testCase.wantKeyFile)
			}
			records, secrets := countRows(test, mainDatabasePath(dataDirectory))
			if records != testCase.wantStoredKeys || secrets != testCase.wantStoredKeys {
				test.Errorf("stored %d records and %d private keys after a refused entry, want %d of each", records, secrets, testCase.wantStoredKeys)
			}

			executeOn(test, auditDatabasePath(dataDirectory), "DROP TRIGGER refuse")
			startAndStop(test, dataDirectory)
			want := []string{"master_key.generated", "agent_ca.created", "hub_identity.created", "tls_certificate.created"}
			if actions := auditActions(test, dataDirectory); !slices.Equal(actions, want) {
				test.Errorf("audit actions after the next start %v, want %v", actions, want)
			}
		})
	}
}

// migrateAuditDatabase creates the data directory's audit.db as the hub
// would, so a test can add to it before the first start.
func migrateAuditDatabase(test *testing.T, dataDirectory string) {
	test.Helper()
	pool, openError := database.Open(context.Background(), auditDatabasePath(dataDirectory))
	if openError != nil {
		test.Fatal(openError)
	}
	migrateError := database.MigrateAudit(context.Background(), pool, database.AuditMigrations(), slog.New(slog.DiscardHandler))
	if closeError := pool.Close(); migrateError != nil || closeError != nil {
		test.Fatal(errors.Join(migrateError, closeError))
	}
}

// countRows counts the records of keys (agent CAs, hub identities and TLS
// certificates) and the secrets in elohim.db.
func countRows(test *testing.T, path string) (records, secrets int) {
	test.Helper()
	pool, openError := database.Open(context.Background(), path)
	if openError != nil {
		test.Fatal(openError)
	}
	scanError := pool.QueryRowContext(context.Background(), `
		SELECT (SELECT COUNT(*) FROM agent_cas) + (SELECT COUNT(*) FROM hub_identities) + (SELECT COUNT(*) FROM tls_certificates),
			(SELECT COUNT(*) FROM secrets)`).
		Scan(&records, &secrets)
	if closeError := pool.Close(); scanError != nil || closeError != nil {
		test.Fatal(errors.Join(scanError, closeError))
	}
	return records, secrets
}

// storedTLSCertificate returns the DER certificate in elohim.db.
func storedTLSCertificate(test *testing.T, dataDirectory string) []byte {
	test.Helper()
	pool, openError := database.Open(context.Background(), mainDatabasePath(dataDirectory))
	if openError != nil {
		test.Fatal(openError)
	}
	var certificate []byte
	scanError := pool.QueryRowContext(context.Background(), "SELECT certificate FROM tls_certificates").Scan(&certificate)
	if closeError := pool.Close(); scanError != nil || closeError != nil {
		test.Fatal(errors.Join(scanError, closeError))
	}
	return certificate
}

// wantCertificateNames returns the names that the hub's TLS certificate must be
// for: localhost and this machine's host name. logs are those of the start that
// made the certificate.
func wantCertificateNames(test *testing.T, logs string) []string {
	test.Helper()
	hostName, hostNameError := os.Hostname()
	if hostNameError != nil {
		test.Fatal(hostNameError)
	}
	// This machine's name may be one that a certificate can't hold. Then the
	// hub says so, naming it, which shows that it was given the right one.
	warning, isLeftOut := findLogEntry(test, logs, "the machine's host name can't stand in a certificate; the TLS certificate is for localhost only")
	if strings.EqualFold(hostName, "localhost") || (isLeftOut && warning["host_name"] == hostName) {
		return []string{"localhost"}
	}
	return []string{"localhost", hostName}
}

// m2/hub-tls AC-1: the hub makes its TLS certificate, for localhost and the
// machine's host name, at its first start and uses the same one at the next.
func TestRestartKeepsTheTLSCertificate(test *testing.T) {
	dataDirectory := ownerOnlyDirectory(test)
	firstLogs := startAndStop(test, dataDirectory)
	firstCertificate := storedTLSCertificate(test, dataDirectory)

	startAndStop(test, dataDirectory)

	if !bytes.Equal(storedTLSCertificate(test, dataDirectory), firstCertificate) {
		test.Error("a restart replaced the TLS certificate")
	}
	certificate, parseError := x509.ParseCertificate(firstCertificate)
	if parseError != nil {
		test.Fatal(parseError)
	}
	if want := wantCertificateNames(test, firstLogs); !slices.Equal(certificate.DNSNames, want) {
		test.Errorf("the certificate is for %v, want %v", certificate.DNSNames, want)
	}
}

// m2/hub-tls AC-1: a hub from M1, whose database has no TLS certificate yet,
// gets one and keeps its CA and identity. AC-1 of m2/accounts-and-sessions: it
// has no users either, so it logs a setup token.
func TestAHubFromM1GetsATLSCertificateAndKeepsItsKeys(test *testing.T) {
	dataDirectory := ownerOnlyDirectory(test)
	firstLogs := startAndStop(test, dataDirectory)
	// The database as M1 left it, before migration 14.
	executeOn(test, mainDatabasePath(dataDirectory), `
		DELETE FROM secrets WHERE name = 'signing-key:' || (SELECT key_id FROM tls_certificates);
		DROP TABLE tls_certificates;
		DROP TABLE authenticators;
		DROP TABLE authenticator_setups;
		DROP TABLE recovery_codes;
		DROP TABLE code_guesses;
		DROP TABLE unfinished_sign_ins;
		DROP TABLE sessions;
		DROP TABLE users;
		DROP TABLE sign_in_allowances;
		DROP TABLE last_restore;
		DROP TABLE version_record;
		ALTER TABLE settings DROP COLUMN backup_includes_metric_history;
		ALTER TABLE machines DROP COLUMN awaited_since_restore;
		DELETE FROM goose_db_version WHERE version_id >= 14;`)

	secondLogs := startAndStop(test, dataDirectory)

	if loggedField(test, secondLogs, noUsersMessage, "setup_token") == "" {
		test.Error("the hub logged an empty setup token")
	}
	for _, logged := range []struct{ message, field string }{{"agent CA ready", "fingerprint"}, {"hub identity ready", "pin"}} {
		firstValue, secondValue := loggedField(test, firstLogs, logged.message, logged.field), loggedField(test, secondLogs, logged.message, logged.field)
		if firstValue != secondValue {
			test.Errorf("%s %s changed: %s, then %s", logged.message, logged.field, firstValue, secondValue)
		}
	}
	if records, secrets := countRows(test, mainDatabasePath(dataDirectory)); records != 3 || secrets != 3 {
		test.Errorf("%d records and %d private keys, want the CA, the identity and the TLS certificate", records, secrets)
	}
	if actions := auditActions(test, dataDirectory); len(actions) != 5 || actions[4] != "tls_certificate.created" {
		test.Errorf("audit actions %v, want a tls_certificate.created appended", actions)
	}
}

// m2/hub-tls AC-3, AC-10: the hub starts with a damaged TLS certificate: it
// makes a new one, warns and audits that. With a master key that doesn't fit
// it stops instead, and the certificate stays.
func TestRunReplacesADamagedTLSCertificateOnlyWithTheRightMasterKey(test *testing.T) {
	dataDirectory := ownerOnlyDirectory(test)
	startAndStop(test, dataDirectory)
	executeOn(test, mainDatabasePath(dataDirectory), "UPDATE tls_certificates SET certificate = x'3000'")
	keyFile := filepath.Join(dataDirectory, "master.key")
	savedKeyFile := filepath.Join(dataDirectory, "saved.key")
	if renameError := os.Rename(keyFile, savedKeyFile); renameError != nil {
		test.Fatal(renameError)
	}
	writeRandomKeyFile(test, keyFile)

	if runError := runOnce(test, dataDirectory); !errors.Is(runError, vault.ErrMasterKeyMismatch) {
		test.Errorf("Run with another master key returned %v, want ErrMasterKeyMismatch", runError)
	}
	if certificate := storedTLSCertificate(test, dataDirectory); !bytes.Equal(certificate, []byte{0x30, 0}) {
		test.Error("a start with another master key replaced the certificate")
	}

	if renameError := os.Rename(savedKeyFile, keyFile); renameError != nil {
		test.Fatal(renameError)
	}
	logs := startAndStop(test, dataDirectory)
	if reason := loggedField(test, logs, "the TLS certificate can't be used; making a new one", "reason"); reason != "certificate_unusable" {
		test.Errorf("the warning gives the reason %s, want certificate_unusable", reason)
	}
	if actions := auditActions(test, dataDirectory); actions[len(actions)-1] != "tls_certificate.replaced" {
		test.Errorf("audit actions %v, want a tls_certificate.replaced appended", actions)
	}
	if _, parseError := x509.ParseCertificate(storedTLSCertificate(test, dataDirectory)); parseError != nil {
		test.Errorf("the certificate wasn't replaced: %v", parseError)
	}
}
