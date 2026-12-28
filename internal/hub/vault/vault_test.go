package vault

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
)

// testStores is a migrated elohim.db and audit.db in a fresh directory, and
// where the master key file goes.
type testStores struct {
	directory     string
	mainDatabase  *sql.DB
	auditDatabase *sql.DB
	auditLog      *audit.Log
	masterKeyFile string
}

func openTestStores(test *testing.T) testStores {
	test.Helper()
	testContext := context.Background()
	directory := test.TempDir()
	mainDatabase := openDatabase(test, filepath.Join(directory, "elohim.db"))
	if migrateError := database.MigrateMain(testContext, mainDatabase, database.MainMigrations(), "v0.1.0", filepath.Join(directory, "snapshots"),
		slog.New(slog.DiscardHandler)); migrateError != nil {
		test.Fatal(migrateError)
	}
	auditDatabase := openDatabase(test, filepath.Join(directory, "audit.db"))
	if migrateError := database.MigrateAudit(testContext, auditDatabase, database.AuditMigrations(), slog.New(slog.DiscardHandler)); migrateError != nil {
		test.Fatal(migrateError)
	}
	return testStores{
		directory: directory, mainDatabase: mainDatabase, auditDatabase: auditDatabase, auditLog: audit.New(auditDatabase),
		masterKeyFile: filepath.Join(directory, "master.key"),
	}
}

func openDatabase(test *testing.T, path string) *sql.DB {
	test.Helper()
	pool, openError := database.Open(context.Background(), path)
	if openError != nil {
		test.Fatal(openError)
	}
	test.Cleanup(func() {
		if closeError := pool.Close(); closeError != nil {
			test.Errorf("closing %s: %v", path, closeError)
		}
	})
	return pool
}

func openTestVault(test *testing.T, stores testStores) *Vault {
	test.Helper()
	keyVault, openError := openVault(stores, slog.New(slog.DiscardHandler))
	if openError != nil {
		test.Fatal(openError)
	}
	return keyVault
}

func openVault(stores testStores, logger *slog.Logger) (*Vault, error) {
	return Open(context.Background(), stores.mainDatabase, stores.masterKeyFile, stores.auditLog, logger)
}

func auditActions(test *testing.T, auditLog *audit.Log) []string {
	test.Helper()
	records, readError := auditLog.Read(context.Background(), 0, 100)
	if readError != nil {
		test.Fatal(readError)
	}
	actions := make([]string, 0, len(records))
	for _, record := range records {
		actions = append(actions, record.Action)
	}
	return actions
}

// AC-2, AC-17: with no key file and no secrets, Open generates the key file,
// warns to back it up (without the key), and audits that once, with the key
// ID and algorithm; reopening loads the same key and audits nothing.
func TestOpenGeneratesAMissingKeyWhenThereAreNoSecrets(test *testing.T) {
	stores := openTestStores(test)
	var logs bytes.Buffer

	keyVault, openError := openVault(stores, slog.New(slog.NewJSONHandler(&logs, nil)))
	if openError != nil {
		test.Fatal(openError)
	}

	content, readError := os.ReadFile(filepath.Clean(stores.masterKeyFile))
	if readError != nil {
		test.Fatalf("no key file written: %v", readError)
	}
	var warning map[string]any
	if decodeError := json.Unmarshal(logs.Bytes(), &warning); decodeError != nil {
		test.Fatalf("logs %q aren't one JSON line: %v", logs.String(), decodeError)
	}
	if warning["msg"] != masterKeyWarning || warning["level"] != "WARN" || warning["path"] != stores.masterKeyFile {
		test.Errorf("log %v, want the backup warning naming the key file", warning)
	}
	encodedKey := strings.TrimSpace(strings.TrimPrefix(string(content), "elohim-master-key-v1:"))
	if strings.Contains(logs.String(), encodedKey) {
		test.Error("the warning contains the key")
	}
	records, readAuditError := stores.auditLog.Read(context.Background(), 0, 10)
	if readAuditError != nil {
		test.Fatal(readAuditError)
	}
	if len(records) != 1 {
		test.Fatalf("%d audit entries, want 1", len(records))
	}
	entry := records[0]
	if entry.Action != "master_key.generated" || entry.ActorType != audit.ActorSystem || entry.Result != audit.ResultSuccess ||
		entry.TargetID != keyVault.MasterKeyID() || entry.Details["algorithm"] != "aes-256-gcm" {
		test.Errorf("audit entry %+v, want a system master_key.generated entry with the key ID and algorithm", entry)
	}

	reopened, reopenError := openVault(stores, slog.New(slog.DiscardHandler))
	if reopenError != nil {
		test.Fatal(reopenError)
	}
	if reopened.MasterKeyID() != keyVault.MasterKeyID() {
		test.Errorf("reopened with key %s, want the same key, %s", reopened.MasterKeyID(), keyVault.MasterKeyID())
	}
	if actions := auditActions(test, stores.auditLog); len(actions) != 1 {
		test.Errorf("audit actions %v after reopening, want only the first", actions)
	}
}

// AC-2, AC-17 (audit before durable): if the audit entry can't be appended,
// no key file is written; once auditing works, the next Open generates and
// audits the key.
func TestOpenWritesNoKeyFileUnlessTheGenerationIsAudited(test *testing.T) {
	testContext := context.Background()
	stores := openTestStores(test)
	if _, triggerError := stores.auditDatabase.ExecContext(testContext,
		"CREATE TRIGGER refuse_entries BEFORE INSERT ON audit_entries BEGIN SELECT RAISE(ABORT, 'audit log unavailable'); END"); triggerError != nil {
		test.Fatal(triggerError)
	}

	if _, openError := openVault(stores, slog.New(slog.DiscardHandler)); openError == nil {
		test.Fatal("Open succeeded without auditing the generated key")
	}
	if _, inspectError := os.Stat(stores.masterKeyFile); !errors.Is(inspectError, os.ErrNotExist) {
		test.Errorf("a key file was written without its audit entry (stat error: %v)", inspectError)
	}

	if _, dropError := stores.auditDatabase.ExecContext(testContext, "DROP TRIGGER refuse_entries"); dropError != nil {
		test.Fatal(dropError)
	}
	keyVault := openTestVault(test, stores)
	records, readError := stores.auditLog.Read(testContext, 0, 10)
	if readError != nil {
		test.Fatal(readError)
	}
	if len(records) != 1 || records[0].TargetID != keyVault.MasterKeyID() {
		test.Errorf("audit entries %+v, want one for key %s", records, keyVault.MasterKeyID())
	}
}

// AC-17: a mounted key isn't audited as generated.
func TestOpenUsesAMountedKeyWithoutAuditingIt(test *testing.T) {
	stores := openTestStores(test)
	writeKeyFile(test, stores.masterKeyFile, randomKeyLine(test), 0o400)

	if _, openError := openVault(stores, slog.New(slog.DiscardHandler)); openError != nil {
		test.Fatal(openError)
	}
	if actions := auditActions(test, stores.auditLog); len(actions) != 0 {
		test.Errorf("audit actions %v for a mounted key, want none", actions)
	}
}

// AC-3: with no key file while secrets exist, Open refuses with
// ErrMasterKeyMissing and generates nothing.
func TestOpenRefusesAMissingKeyWhenSecretsExist(test *testing.T) {
	stores := openTestStores(test)
	keyVault := openTestVault(test, stores)
	if putError := keyVault.Put(context.Background(), "dns/token", []byte("value")); putError != nil {
		test.Fatal(putError)
	}
	if removeError := os.Remove(stores.masterKeyFile); removeError != nil {
		test.Fatal(removeError)
	}

	_, openError := openVault(stores, slog.New(slog.DiscardHandler))

	if !errors.Is(openError, ErrMasterKeyMissing) {
		test.Errorf("Open error %v, want ErrMasterKeyMissing", openError)
	}
	if openError != nil && !strings.Contains(openError.Error(), stores.masterKeyFile) {
		test.Errorf("error %q doesn't name the key file", openError)
	}
	if _, inspectError := os.Stat(stores.masterKeyFile); !errors.Is(inspectError, os.ErrNotExist) {
		test.Errorf("a key file was generated while secrets exist (stat error: %v)", inspectError)
	}
}

// AC-4: a valid key file that isn't the one the secrets were stored with is
// refused with ErrMasterKeyMismatch, naming both key IDs.
func TestOpenRefusesAKeyThatDoesNotMatchTheStoredSecrets(test *testing.T) {
	stores := openTestStores(test)
	keyVault := openTestVault(test, stores)
	if putError := keyVault.Put(context.Background(), "dns/token", []byte("value")); putError != nil {
		test.Fatal(putError)
	}
	if removeError := os.Remove(stores.masterKeyFile); removeError != nil {
		test.Fatal(removeError)
	}
	writeKeyFile(test, stores.masterKeyFile, randomKeyLine(test), 0o400)

	_, openError := openVault(stores, slog.New(slog.DiscardHandler))

	if !errors.Is(openError, ErrMasterKeyMismatch) {
		test.Fatalf("error %v, want ErrMasterKeyMismatch", openError)
	}
	if !strings.Contains(openError.Error(), keyVault.MasterKeyID()) {
		test.Errorf("error %q doesn't name the stored key ID %s", openError, keyVault.MasterKeyID())
	}
}

// AC-4: each way a key file can be unusable gives its own error through
// Open, so the hub reports which one it is.
func TestOpenReportsEachKeyFileProblemDistinctly(test *testing.T) {
	cases := []struct {
		name      string
		content   string
		mode      os.FileMode
		wantError error
	}{
		{"loose permissions", "", 0o640, ErrMasterKeyPermissions},
		{"bad format", "not a key\n", 0o400, ErrMasterKeyFormat},
		{"unknown version", "elohim-master-key-v9:AAAA\n", 0o400, ErrMasterKeyVersion},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			stores := openTestStores(test)
			content := testCase.content
			if content == "" {
				content = randomKeyLine(test)
			}
			writeKeyFile(test, stores.masterKeyFile, content, testCase.mode)

			_, openError := openVault(stores, slog.New(slog.DiscardHandler))

			if !errors.Is(openError, testCase.wantError) {
				test.Errorf("error %v, want %v", openError, testCase.wantError)
			}
		})
	}
}

// AC-5: secrets are stored, read back, replaced and deleted by name.
func TestSecretStoreStoresReplacesReadsAndDeletes(test *testing.T) {
	testContext := context.Background()
	keyVault := openTestVault(test, openTestStores(test))

	if putError := keyVault.Put(testContext, "dns/godaddy.api-key", []byte("first")); putError != nil {
		test.Fatal(putError)
	}
	if value, getError := keyVault.Get(testContext, "dns/godaddy.api-key"); getError != nil || string(value) != "first" {
		test.Fatalf("Get = %q, %v; want first", value, getError)
	}
	if putError := keyVault.Put(testContext, "dns/godaddy.api-key", []byte("second")); putError != nil {
		test.Fatal(putError)
	}
	if value, getError := keyVault.Get(testContext, "dns/godaddy.api-key"); getError != nil || string(value) != "second" {
		test.Fatalf("Get after replacing = %q, %v; want second", value, getError)
	}
	if deleteError := keyVault.Delete(testContext, "dns/godaddy.api-key"); deleteError != nil {
		test.Fatal(deleteError)
	}
	if value, getError := keyVault.Get(testContext, "dns/godaddy.api-key"); !errors.Is(getError, ErrNotFound) || value != nil {
		test.Errorf("Get after deleting = %q, %v; want ErrNotFound", value, getError)
	}
	if deleteError := keyVault.Delete(testContext, "dns/godaddy.api-key"); !errors.Is(deleteError, ErrNotFound) {
		test.Errorf("deleting a missing secret: %v, want ErrNotFound", deleteError)
	}
}

// m2/second-factor: a secret that is put in a transaction is stored with it, and only
// then, encrypted as any other, and replaces an earlier one.
func TestASecretIsStoredWithItsTransaction(test *testing.T) {
	testContext := context.Background()
	stores := openTestStores(test)
	keyVault := openTestVault(test, stores)
	secret := []byte("a secret in a transaction")
	givenUpError := errors.New("given up")
	for _, returnedError := range []error{givenUpError, nil} {
		transactionError := database.InTransaction(testContext, stores.mainDatabase, func(transaction *sql.Tx) error {
			if putError := keyVault.PutInTransaction(testContext, transaction, "authenticators/one", secret); putError != nil {
				return putError
			}
			return returnedError
		})
		stored, getError := keyVault.Get(testContext, "authenticators/one")
		if returnedError != nil {
			if !errors.Is(transactionError, givenUpError) || !errors.Is(getError, ErrNotFound) {
				test.Errorf("a transaction that is given up gives %v and leaves %q (%v), want no secret", transactionError, stored, getError)
			}
			continue
		}
		if transactionError != nil || getError != nil || !bytes.Equal(stored, secret) {
			test.Errorf("the transaction gives %v and stores %q (%v), want the secret", transactionError, stored, getError)
		}
	}
	if row := readRow(test, stores.mainDatabase, "authenticators/one"); bytes.Contains(row.ciphertext, secret) {
		test.Error("the secret is stored as it is")
	}
	nameError := database.InTransaction(testContext, stores.mainDatabase, func(transaction *sql.Tx) error {
		return keyVault.PutInTransaction(testContext, transaction, "signing-key:one", secret)
	})
	if !errors.Is(nameError, ErrInvalidName) {
		test.Errorf("a name of the hub's own keys gives %v, want %v", nameError, ErrInvalidName)
	}
}

// AC-5: names are limited to the allowed characters and 128 characters.
func TestSecretStoreValidatesNames(test *testing.T) {
	testContext := context.Background()
	keyVault := openTestVault(test, openTestStores(test))
	cases := []struct {
		name  string
		valid bool
	}{
		{"a", true},
		{"dns/godaddy.api-key_2", true},
		{strings.Repeat("a", 128), true},
		{strings.Repeat("a", 129), false},
		{"", false},
		{"Upper", false},
		{"-leading-dash", false},
		{"/leading-slash", false},
		{"has space", false},
		{"semi;colon", false},
		{"signing-key:abc", false},
		{"new\nline", false},
		{"ünïcode", false},
	}
	for _, testCase := range cases {
		test.Run(fmt.Sprintf("%q", testCase.name), func(test *testing.T) {
			putError := keyVault.Put(testContext, testCase.name, []byte("value"))
			_, getError := keyVault.Get(testContext, testCase.name)
			deleteError := keyVault.Delete(testContext, testCase.name)
			if testCase.valid && (putError != nil || getError != nil || deleteError != nil) {
				test.Errorf("valid name refused: %v", errors.Join(putError, getError, deleteError))
			}
			if !testCase.valid && (putError == nil || getError == nil || deleteError == nil) {
				test.Errorf("invalid name accepted: put %v, get %v, delete %v", putError, getError, deleteError)
			}
		})
	}
}

// storedRow is a secrets row as stored.
type storedRow struct {
	algorithm      string
	masterKeyID    string
	wrappedDataKey []byte
	ciphertext     []byte
}

func readRow(test *testing.T, mainDatabase *sql.DB, name string) storedRow {
	test.Helper()
	var row storedRow
	scanError := mainDatabase.QueryRowContext(context.Background(),
		"SELECT algorithm, master_key_id, wrapped_data_key, ciphertext FROM secrets WHERE name = ?", name).
		Scan(&row.algorithm, &row.masterKeyID, &row.wrappedDataKey, &row.ciphertext)
	if scanError != nil {
		test.Fatal(scanError)
	}
	return row
}

// AC-5: the row records the ciphertext, the wrapped data key, the master key
// ID and the algorithm; every write uses a fresh data key and nonce, so the
// same value never encrypts the same way twice.
func TestSecretStoreUsesAFreshDataKeyAndNonceForEveryWrite(test *testing.T) {
	testContext := context.Background()
	stores := openTestStores(test)
	keyVault := openTestVault(test, stores)
	value := []byte("the same value every time")

	if putError := keyVault.Put(testContext, "first", value); putError != nil {
		test.Fatal(putError)
	}
	firstWrite := readRow(test, stores.mainDatabase, "first")
	if putError := keyVault.Put(testContext, "first", value); putError != nil {
		test.Fatal(putError)
	}
	secondWrite := readRow(test, stores.mainDatabase, "first")
	if putError := keyVault.Put(testContext, "other", value); putError != nil {
		test.Fatal(putError)
	}
	otherName := readRow(test, stores.mainDatabase, "other")

	if firstWrite.algorithm != "aes-256-gcm" || firstWrite.masterKeyID != keyVault.MasterKeyID() {
		test.Errorf("row records algorithm %q and master key %q, want aes-256-gcm and %s", firstWrite.algorithm, firstWrite.masterKeyID, keyVault.MasterKeyID())
	}
	if bytes.Contains(firstWrite.ciphertext, value) {
		test.Error("the ciphertext contains the plaintext")
	}
	for _, other := range []storedRow{secondWrite, otherName} {
		if bytes.Equal(firstWrite.ciphertext, other.ciphertext) || bytes.Equal(firstWrite.wrappedDataKey, other.wrappedDataKey) {
			test.Error("two writes of the same value share a ciphertext or wrapped data key")
		}
		// The first 12 bytes of each are the GCM nonce.
		if bytes.Equal(firstWrite.ciphertext[:12], other.ciphertext[:12]) || bytes.Equal(firstWrite.wrappedDataKey[:12], other.wrappedDataKey[:12]) {
			test.Error("two writes share a nonce")
		}
	}
}

// writeRow overwrites the stored row for name.
func writeRow(test *testing.T, mainDatabase *sql.DB, name string, row storedRow) {
	test.Helper()
	_, updateError := mainDatabase.ExecContext(context.Background(),
		"UPDATE secrets SET algorithm = ?, master_key_id = ?, wrapped_data_key = ?, ciphertext = ? WHERE name = ?",
		row.algorithm, row.masterKeyID, row.wrappedDataKey, row.ciphertext, name)
	if updateError != nil {
		test.Fatal(updateError)
	}
}

// flipped returns a copy of data with the byte at position XOR-ed with 1.
func flipped(data []byte, position int) []byte {
	changed := bytes.Clone(data)
	changed[position] ^= 1
	return changed
}

// AC-6: a ciphertext moved from another row, any changed byte, and a renamed
// row each give an error and no data.
func TestSecretStoreRefusesTamperedOrMovedSecrets(test *testing.T) {
	cases := []struct {
		name string
		// tamper changes the target row, given it and the other row.
		tamper func(target, other storedRow) storedRow
	}{
		{"ciphertext moved from another row", func(target, other storedRow) storedRow {
			target.ciphertext = other.ciphertext
			return target
		}},
		{"ciphertext and data key moved from another row", func(target, other storedRow) storedRow {
			target.ciphertext, target.wrappedDataKey = other.ciphertext, other.wrappedDataKey
			return target
		}},
		{"ciphertext nonce byte changed", func(target, _ storedRow) storedRow {
			target.ciphertext = flipped(target.ciphertext, 0)
			return target
		}},
		{"ciphertext body byte changed", func(target, _ storedRow) storedRow {
			target.ciphertext = flipped(target.ciphertext, 14)
			return target
		}},
		{"ciphertext tag byte changed", func(target, _ storedRow) storedRow {
			target.ciphertext = flipped(target.ciphertext, len(target.ciphertext)-1)
			return target
		}},
		{"ciphertext truncated", func(target, _ storedRow) storedRow {
			target.ciphertext = target.ciphertext[:10]
			return target
		}},
		{"wrapped data key nonce byte changed", func(target, _ storedRow) storedRow {
			target.wrappedDataKey = flipped(target.wrappedDataKey, 0)
			return target
		}},
		{"wrapped data key body byte changed", func(target, _ storedRow) storedRow {
			target.wrappedDataKey = flipped(target.wrappedDataKey, 14)
			return target
		}},
		{"master key ID changed", func(target, _ storedRow) storedRow {
			target.masterKeyID = "0000000000000000"
			return target
		}},
		{"algorithm changed", func(target, _ storedRow) storedRow {
			target.algorithm = "aes-128-gcm"
			return target
		}},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			testContext := context.Background()
			stores := openTestStores(test)
			keyVault := openTestVault(test, stores)
			for _, name := range []string{"target", "other"} {
				if putError := keyVault.Put(testContext, name, []byte("value of "+name)); putError != nil {
					test.Fatal(putError)
				}
			}
			target, other := readRow(test, stores.mainDatabase, "target"), readRow(test, stores.mainDatabase, "other")
			writeRow(test, stores.mainDatabase, "target", testCase.tamper(target, other))

			if value, getError := keyVault.Get(testContext, "target"); getError == nil || value != nil {
				test.Errorf("Get = %q, %v; want an error and no data", value, getError)
			}
		})
	}
}

// AC-6: a row moved to another name (here, over a deleted secret) gives an
// error and no data, since each ciphertext is bound to its name.
func TestSecretStoreRefusesARenamedRow(test *testing.T) {
	testContext := context.Background()
	stores := openTestStores(test)
	keyVault := openTestVault(test, stores)
	if putError := keyVault.Put(testContext, "target", []byte("value")); putError != nil {
		test.Fatal(putError)
	}
	if _, renameError := stores.mainDatabase.ExecContext(testContext, "UPDATE secrets SET name = 'renamed' WHERE name = 'target'"); renameError != nil {
		test.Fatal(renameError)
	}

	if value, getError := keyVault.Get(testContext, "renamed"); getError == nil || value != nil {
		test.Errorf("Get = %q, %v; want an error and no data", value, getError)
	}
}

// AC-6: a vault with the wrong master key gets an error and no data, both
// when the stored key ID gives it away and when the ID was forged to match.
func TestSecretStoreRefusesTheWrongMasterKey(test *testing.T) {
	testContext := context.Background()
	stores := openTestStores(test)
	keyVault := openTestVault(test, stores)
	if putError := keyVault.Put(testContext, "target", []byte("value")); putError != nil {
		test.Fatal(putError)
	}
	otherKey, otherKeyError := generateMasterKey()
	if otherKeyError != nil {
		test.Fatal(otherKeyError)
	}
	wrongVault := &Vault{mainDatabase: stores.mainDatabase, masterKey: otherKey}

	value, getError := wrongVault.Get(testContext, "target")
	if !errors.Is(getError, ErrMasterKeyMismatch) || value != nil {
		test.Errorf("Get with the wrong key = %q, %v; want ErrMasterKeyMismatch and no data", value, getError)
	}

	if _, forgeError := stores.mainDatabase.ExecContext(testContext, "UPDATE secrets SET master_key_id = ? WHERE name = 'target'", otherKey.id); forgeError != nil {
		test.Fatal(forgeError)
	}
	value, getError = wrongVault.Get(testContext, "target")
	if getError == nil || value != nil {
		test.Errorf("Get with the wrong key and a forged key ID = %q, %v; want an error and no data", value, getError)
	}
}

// AC-7: concurrent writes, reads and deletes are safe (run with -race).
func TestSecretStoreIsSafeForConcurrentUse(test *testing.T) {
	testContext := context.Background()
	keyVault := openTestVault(test, openTestStores(test))
	const workers = 8
	const rounds = 20

	failures := make(chan error, workers*rounds)
	var group sync.WaitGroup
	for worker := range workers {
		group.Go(func() {
			// Two workers share each name, so writes to one row interleave.
			name := fmt.Sprintf("shared-%d", worker%4)
			for round := range rounds {
				value := fmt.Appendf(nil, "worker %d round %d", worker, round)
				if putError := keyVault.Put(testContext, name, value); putError != nil {
					failures <- putError
					continue
				}
				if _, getError := keyVault.Get(testContext, name); getError != nil && !errors.Is(getError, ErrNotFound) {
					failures <- getError
				}
				if round%5 == 4 {
					if deleteError := keyVault.Delete(testContext, name); deleteError != nil && !errors.Is(deleteError, ErrNotFound) {
						failures <- deleteError
					}
				}
			}
		})
	}
	finished := make(chan struct{})
	go func() {
		group.Wait()
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(30 * time.Second):
		test.Fatal("concurrent vault use didn't finish within 30s")
	}
	close(failures)
	for failure := range failures {
		test.Error(failure)
	}
}

// m2/hub-tls AC-9: OpenExisting opens a vault with the key it was stored with,
// and refuses a missing key file, also when there are no secrets yet. It never
// makes one.
func TestOpenExistingNeverGeneratesAKey(test *testing.T) {
	stores := openTestStores(test)
	if _, openError := OpenExisting(context.Background(), stores.mainDatabase, stores.masterKeyFile); !errors.Is(openError, ErrMasterKeyMissing) {
		test.Errorf("without a key file and secrets: error %v, want ErrMasterKeyMissing", openError)
	}
	if _, inspectError := os.Stat(stores.masterKeyFile); !errors.Is(inspectError, os.ErrNotExist) {
		test.Fatalf("a key file was generated (stat error: %v)", inspectError)
	}

	keyVault := openTestVault(test, stores)
	if putError := keyVault.Put(context.Background(), "dns/token", []byte("value")); putError != nil {
		test.Fatal(putError)
	}
	existingVault, openError := OpenExisting(context.Background(), stores.mainDatabase, stores.masterKeyFile)
	if openError != nil {
		test.Fatal(openError)
	}
	if value, getError := existingVault.Get(context.Background(), "dns/token"); getError != nil || string(value) != "value" {
		test.Errorf("the secret reads as %q (%v), want \"value\"", value, getError)
	}
}

// The ruling "check first, then change" of m2/hub-image: CheckMasterKey finds what Open
// would fail on, also for a database without a table for secrets and for none at all,
// and changes nothing.
func TestCheckMasterKeyFindsWhatOpenWouldFailOn(test *testing.T) {
	withSecret := openTestStores(test)
	if putError := openTestVault(test, withSecret).Put(context.Background(), "example", []byte("value")); putError != nil {
		test.Fatal(putError)
	}
	olderDatabase := openDatabase(test, filepath.Join(test.TempDir(), "elohim.db"))
	folder := test.TempDir()
	otherKeyFile, looseKeyFile := filepath.Join(folder, "other.key"), filepath.Join(folder, "loose.key")
	createKeyFile(test, otherKeyFile)
	writeKeyFile(test, looseKeyFile, randomKeyLine(test), 0o644)
	missingKeyFile := filepath.Join(folder, "missing.key")
	entriesBefore, listError := os.ReadDir(folder)
	if listError != nil {
		test.Fatal(listError)
	}

	cases := []struct {
		name          string
		mainDatabase  *sql.DB
		masterKeyFile string
		wantError     error
	}{
		{"the right key", withSecret.mainDatabase, withSecret.masterKeyFile, nil},
		{"another key", withSecret.mainDatabase, otherKeyFile, ErrMasterKeyMismatch},
		{"no key for the secrets", withSecret.mainDatabase, missingKeyFile, ErrMasterKeyMissing},
		{"a key that others can read", withSecret.mainDatabase, looseKeyFile, ErrMasterKeyPermissions},
		{"a key and a database without secrets", olderDatabase, otherKeyFile, nil},
		{"no key and a database without secrets", olderDatabase, missingKeyFile, nil},
		{"a bad key and no database", nil, looseKeyFile, ErrMasterKeyPermissions},
		{"neither", nil, missingKeyFile, nil},
		{"neither, and no folder for the key", nil, filepath.Join(folder, "missing", "master.key"), os.ErrNotExist},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			checkError := CheckMasterKey(context.Background(), testCase.mainDatabase, testCase.masterKeyFile)
			if !errors.Is(checkError, testCase.wantError) || (testCase.wantError == nil) != (checkError == nil) {
				test.Errorf("error %v, want %v", checkError, testCase.wantError)
			}
		})
	}
	entriesAfter, listError := os.ReadDir(folder)
	if listError != nil {
		test.Fatal(listError)
	}
	if len(entriesAfter) != len(entriesBefore) {
		test.Errorf("the checks left %d files in the key's folder, want %d", len(entriesAfter), len(entriesBefore))
	}
}
