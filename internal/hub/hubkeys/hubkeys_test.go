package hubkeys

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/hex"
	"errors"
	"log/slog"
	"math/big"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/vault"
	"elohim/internal/shared/agentprotocol"
)

type testStores struct {
	directory    string
	mainDatabase *sql.DB
	auditLog     *audit.Log
	keyVault     *vault.Vault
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
	auditLog := audit.New(auditDatabase)
	keyVault, openError := vault.Open(testContext, mainDatabase, filepath.Join(directory, "master.key"), auditLog, slog.New(slog.DiscardHandler))
	if openError != nil {
		test.Fatal(openError)
	}
	return testStores{directory: directory, mainDatabase: mainDatabase, auditLog: auditLog, keyVault: keyVault}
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

// auditRecords returns the entries after the master key's.
func auditRecords(test *testing.T, auditLog *audit.Log) []audit.Record {
	test.Helper()
	records, readError := auditLog.Read(context.Background(), 0, 100)
	if readError != nil {
		test.Fatal(readError)
	}
	keyRecords := make([]audit.Record, 0, len(records))
	for _, record := range records {
		if record.Action != "master_key.generated" {
			keyRecords = append(keyRecords, record)
		}
	}
	return keyRecords
}

func tableColumns(test *testing.T, mainDatabase *sql.DB, table string) []string {
	test.Helper()
	rows, queryError := mainDatabase.QueryContext(context.Background(), "SELECT name FROM pragma_table_info(?) ORDER BY cid", table)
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
		var column string
		if scanError := rows.Scan(&column); scanError != nil {
			test.Fatal(scanError)
		}
		columns = append(columns, column)
	}
	if rowsError := rows.Err(); rowsError != nil {
		test.Fatal(rowsError)
	}
	return columns
}

// AC-8, AC-9: the agent CA is an Ed25519 self-signed CA valid for 10 years
// from its creation, with NotBefore backdated 5 minutes, path length 0 and
// certificate signing as its only key usage. Its record holds the ID,
// algorithm, certificate and creation time, and no private key. Its
// fingerprint is sha256: and the lowercase hex SHA-256 of the certificate.
func TestLoadOrCreateAgentCACreatesARestrictedTenYearCA(test *testing.T) {
	stores := openTestStores(test)

	agentCA, createError := LoadOrCreateAgentCA(context.Background(), stores.mainDatabase, stores.keyVault, stores.auditLog)
	if createError != nil {
		test.Fatal(createError)
	}

	certificate := agentCA.Certificate
	digest := sha256.Sum256(certificate.Raw)
	if want := "sha256:" + hex.EncodeToString(digest[:]); agentCA.Fingerprint() != want {
		test.Errorf("fingerprint %s, want %s (lowercase hex SHA-256 of the certificate)", agentCA.Fingerprint(), want)
	}
	if _, isEd25519 := certificate.PublicKey.(ed25519.PublicKey); !isEd25519 || certificate.SignatureAlgorithm != x509.PureEd25519 {
		test.Errorf("key %T signed with %v, want Ed25519", certificate.PublicKey, certificate.SignatureAlgorithm)
	}
	if signatureError := certificate.CheckSignatureFrom(certificate); signatureError != nil {
		test.Errorf("not self-signed: %v", signatureError)
	}
	if !certificate.IsCA || !certificate.BasicConstraintsValid || certificate.MaxPathLen != 0 || !certificate.MaxPathLenZero {
		test.Errorf("IsCA %v, basic constraints %v, path length %d (zero %v); want a CA with path length 0",
			certificate.IsCA, certificate.BasicConstraintsValid, certificate.MaxPathLen, certificate.MaxPathLenZero)
	}
	if certificate.KeyUsage != x509.KeyUsageCertSign || len(certificate.ExtKeyUsage) != 0 {
		test.Errorf("key usage %v, extended %v; want certificate signing only", certificate.KeyUsage, certificate.ExtKeyUsage)
	}
	// The certificate's times have second precision; CreatedAt is exact.
	createdAt := agentCA.CreatedAt.Truncate(time.Second)
	if !certificate.NotBefore.Equal(createdAt.Add(-5*time.Minute)) || !certificate.NotAfter.Equal(createdAt.AddDate(10, 0, 0)) {
		test.Errorf("valid %v to %v, want 5 minutes before %v to 10 years after it", certificate.NotBefore, certificate.NotAfter, createdAt)
	}
	if agentCA.Algorithm != vault.Ed25519 || agentCA.ID == "" || time.Since(agentCA.CreatedAt) > time.Minute {
		test.Errorf("record %s/%s created %v, want an ID, ed25519 and now", agentCA.ID, agentCA.Algorithm, agentCA.CreatedAt)
	}
	if columns := tableColumns(test, stores.mainDatabase, "agent_cas"); !slices.Equal(columns, []string{"id", "algorithm", "certificate", "created_at"}) {
		test.Errorf("agent_cas columns %v, want only the public record", columns)
	}
}

// AC-9: the hub identity is an Ed25519 key whose record holds its ID,
// algorithm, public key, pin (SHA-256 of the SubjectPublicKeyInfo) and
// creation time, and no private key.
func TestLoadOrCreateIdentityCreatesAPinnedEd25519Key(test *testing.T) {
	stores := openTestStores(test)

	identity, createError := LoadOrCreateIdentity(context.Background(), stores.mainDatabase, stores.keyVault, stores.auditLog)
	if createError != nil {
		test.Fatal(createError)
	}

	if _, isEd25519 := identity.Signer.Public().(ed25519.PublicKey); !isEd25519 || identity.Algorithm != vault.Ed25519 {
		test.Errorf("key %T, algorithm %s; want Ed25519", identity.Signer.Public(), identity.Algorithm)
	}
	encodedPublicKey, encodeError := x509.MarshalPKIXPublicKey(identity.Signer.Public())
	if encodeError != nil {
		test.Fatal(encodeError)
	}
	digest := sha256.Sum256(encodedPublicKey)
	if want := "sha256:" + hex.EncodeToString(digest[:]); identity.Pin != want || string(identity.PublicKey) != string(encodedPublicKey) {
		test.Errorf("pin %s, want %s (SHA-256 of the SubjectPublicKeyInfo)", identity.Pin, want)
	}
	if identity.ID == "" || time.Since(identity.CreatedAt) > time.Minute {
		test.Errorf("record ID %q created %v, want an ID and now", identity.ID, identity.CreatedAt)
	}
	if columns := tableColumns(test, stores.mainDatabase, "hub_identities"); !slices.Equal(columns, []string{"id", "algorithm", "public_key", "pin", "created_at"}) {
		test.Errorf("hub_identities columns %v, want only the public record", columns)
	}
}

// AC-10, AC-17: a second call loads the same CA and identity, creates
// nothing, and audits nothing; the first call audited each once, with its
// key ID and algorithm.
func TestLoadOrCreateLoadsTheSameKeysOnLaterCalls(test *testing.T) {
	testContext := context.Background()
	stores := openTestStores(test)
	firstCA, firstCAError := LoadOrCreateAgentCA(testContext, stores.mainDatabase, stores.keyVault, stores.auditLog)
	firstIdentity, firstIdentityError := LoadOrCreateIdentity(testContext, stores.mainDatabase, stores.keyVault, stores.auditLog)
	if firstCAError != nil || firstIdentityError != nil {
		test.Fatal(errors.Join(firstCAError, firstIdentityError))
	}

	secondCA, secondCAError := LoadOrCreateAgentCA(testContext, stores.mainDatabase, stores.keyVault, stores.auditLog)
	secondIdentity, secondIdentityError := LoadOrCreateIdentity(testContext, stores.mainDatabase, stores.keyVault, stores.auditLog)
	if secondCAError != nil || secondIdentityError != nil {
		test.Fatal(errors.Join(secondCAError, secondIdentityError))
	}

	if secondCA.Fingerprint() != firstCA.Fingerprint() || secondCA.ID != firstCA.ID || !secondCA.CreatedAt.Equal(firstCA.CreatedAt) {
		test.Errorf("second CA %s (%s), want the first, %s (%s)", secondCA.ID, secondCA.Fingerprint(), firstCA.ID, firstCA.Fingerprint())
	}
	if secondIdentity.Pin != firstIdentity.Pin || secondIdentity.ID != firstIdentity.ID {
		test.Errorf("second identity %s (%s), want the first, %s (%s)", secondIdentity.ID, secondIdentity.Pin, firstIdentity.ID, firstIdentity.Pin)
	}
	if !firstCA.Signer.Public().(ed25519.PublicKey).Equal(secondCA.Signer.Public()) {
		test.Error("the loaded CA key differs from the created one")
	}

	records := auditRecords(test, stores.auditLog)
	if len(records) != 2 {
		test.Fatalf("%d key audit entries, want 2 (CA and identity, once each)", len(records))
	}
	wantEntries := []struct{ action, id string }{{"agent_ca.created", firstCA.ID}, {"hub_identity.created", firstIdentity.ID}}
	for entryIndex, want := range wantEntries {
		record := records[entryIndex]
		if record.Action != want.action || record.ActorType != audit.ActorSystem || record.TargetID != want.id ||
			record.Details["algorithm"] != "ed25519" || record.Result != audit.ResultSuccess {
			test.Errorf("audit entry %+v, want system %s for %s with its algorithm", record, want.action, want.id)
		}
	}
}

// AC-11: keys are loaded by the algorithm in their record: an unknown one
// stops loading with an error naming it.
func TestLoadOrCreateRefusesAnUnknownRecordedAlgorithm(test *testing.T) {
	cases := []struct {
		table  string
		update string
		load   func(ctx context.Context, stores testStores) error
	}{
		{"agent_cas", "UPDATE agent_cas SET algorithm = 'ml-dsa-87'", func(ctx context.Context, stores testStores) error {
			_, loadError := LoadOrCreateAgentCA(ctx, stores.mainDatabase, stores.keyVault, stores.auditLog)
			return loadError
		}},
		{"hub_identities", "UPDATE hub_identities SET algorithm = 'ml-dsa-87'", func(ctx context.Context, stores testStores) error {
			_, loadError := LoadOrCreateIdentity(ctx, stores.mainDatabase, stores.keyVault, stores.auditLog)
			return loadError
		}},
	}
	for _, testCase := range cases {
		test.Run(testCase.table, func(test *testing.T) {
			stores := openTestStores(test)
			testContext := context.Background()
			if createError := testCase.load(testContext, stores); createError != nil {
				test.Fatal(createError)
			}
			if _, updateError := stores.mainDatabase.ExecContext(testContext, testCase.update); updateError != nil {
				test.Fatal(updateError)
			}

			loadError := testCase.load(testContext, stores)

			if !errors.Is(loadError, vault.ErrUnknownKeyAlgorithm) || !strings.Contains(loadError.Error(), "ml-dsa-87") {
				test.Errorf("error %v, want an unknown algorithm error naming ml-dsa-87", loadError)
			}
		})
	}
}

// otherPublicKey is the encoded public key of a key that isn't in the vault.
func otherPublicKey(test *testing.T) []byte {
	test.Helper()
	publicKey, _, generateError := ed25519.GenerateKey(rand.Reader)
	if generateError != nil {
		test.Fatal(generateError)
	}
	encodedPublicKey, encodeError := x509.MarshalPKIXPublicKey(publicKey)
	if encodeError != nil {
		test.Fatal(encodeError)
	}
	return encodedPublicKey
}

// AC-10: loading checks the records against the vault: a public key that
// isn't the vault key's, a pin that isn't the public key's, and a CA
// certificate whose self-signature doesn't verify each stop loading.
func TestLoadOrCreateRefusesRecordsThatDoNotMatchTheVault(test *testing.T) {
	cases := []struct {
		name   string
		tamper func(test *testing.T, mainDatabase *sql.DB)
		load   func(ctx context.Context, stores testStores) error
	}{
		{"identity public key of another key", func(test *testing.T, mainDatabase *sql.DB) {
			executeForTest(test, mainDatabase, "UPDATE hub_identities SET public_key = ?", otherPublicKey(test))
		}, loadIdentity},
		{"identity pin of another key", func(test *testing.T, mainDatabase *sql.DB) {
			executeForTest(test, mainDatabase, "UPDATE hub_identities SET pin = ?", fingerprintText(otherPublicKey(test)))
		}, loadIdentity},
		{"identity pin in another form", func(test *testing.T, mainDatabase *sql.DB) {
			executeForTest(test, mainDatabase, "UPDATE hub_identities SET pin = upper(pin)")
		}, loadIdentity},
		{"CA certificate with a broken self-signature", func(test *testing.T, mainDatabase *sql.DB) {
			var encodedCertificate []byte
			if scanError := mainDatabase.QueryRowContext(context.Background(), "SELECT certificate FROM agent_cas").Scan(&encodedCertificate); scanError != nil {
				test.Fatal(scanError)
			}
			// The signature is the certificate's last field, so flipping the
			// last byte breaks it while the certificate still parses.
			encodedCertificate[len(encodedCertificate)-1] ^= 1
			executeForTest(test, mainDatabase, "UPDATE agent_cas SET certificate = ?", encodedCertificate)
		}, loadAgentCA},
		{"CA certificate validly self-signed by another key", func(test *testing.T, mainDatabase *sql.DB) {
			executeForTest(test, mainDatabase, "UPDATE agent_cas SET certificate = ?", otherSelfSignedCA(test))
		}, loadAgentCA},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			stores := openTestStores(test)
			testContext := context.Background()
			if createError := testCase.load(testContext, stores); createError != nil {
				test.Fatal(createError)
			}
			testCase.tamper(test, stores.mainDatabase)

			if loadError := testCase.load(testContext, stores); loadError == nil {
				test.Error("loaded a record that doesn't match the vault")
			}
		})
	}
}

// AC-10, and the same rule as for the TLS certificate (m2/hub-tls): a hub
// identity whose whole record was changed to the agent CA's key stops
// loading, though key, public key and pin fit each other.
func TestLoadOrCreateIdentityRefusesTheAgentCAsKey(test *testing.T) {
	stores := openTestStores(test)
	testContext := context.Background()
	agentCA, createError := LoadOrCreateAgentCA(testContext, stores.mainDatabase, stores.keyVault, stores.auditLog)
	if createError != nil {
		test.Fatal(createError)
	}
	if identityError := loadIdentity(testContext, stores); identityError != nil {
		test.Fatal(identityError)
	}
	publicKey := agentCA.Certificate.RawSubjectPublicKeyInfo
	executeForTest(test, stores.mainDatabase, "UPDATE hub_identities SET id = ?, public_key = ?, pin = ?",
		agentCA.ID, publicKey, agentprotocol.HubPin(publicKey))

	if loadError := loadIdentity(testContext, stores); loadError == nil {
		test.Error("loaded the agent CA's key as the hub identity")
	}
}

// otherSelfSignedCA returns a CA certificate that verifies on its own but
// belongs to a fresh key, not the one in the vault.
func otherSelfSignedCA(test *testing.T) []byte {
	test.Helper()
	publicKey, privateKey, generateError := ed25519.GenerateKey(rand.Reader)
	if generateError != nil {
		test.Fatal(generateError)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Elohim agent CA impostor"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().AddDate(1, 0, 0),
		IsCA:                  true,
		BasicConstraintsValid: true,
		MaxPathLenZero:        true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	encodedCertificate, createError := x509.CreateCertificate(rand.Reader, template, template, publicKey, privateKey)
	if createError != nil {
		test.Fatal(createError)
	}
	return encodedCertificate
}

func loadIdentity(ctx context.Context, stores testStores) error {
	_, loadError := LoadOrCreateIdentity(ctx, stores.mainDatabase, stores.keyVault, stores.auditLog)
	return loadError
}

func loadAgentCA(ctx context.Context, stores testStores) error {
	_, loadError := LoadOrCreateAgentCA(ctx, stores.mainDatabase, stores.keyVault, stores.auditLog)
	return loadError
}

func executeForTest(test *testing.T, mainDatabase *sql.DB, statement string, arguments ...any) {
	test.Helper()
	if _, executeError := mainDatabase.ExecContext(context.Background(), statement, arguments...); executeError != nil {
		test.Fatal(executeError)
	}
}

// commitBlocker makes the next commit after an insert into a key table fail:
// the trigger adds a row that breaks a deferred foreign key, which SQLite
// checks only at COMMIT.
const commitBlocker = `
	CREATE TABLE blocker_parents (id INTEGER PRIMARY KEY);
	CREATE TABLE blocker_children (parent_id INTEGER REFERENCES blocker_parents (id) DEFERRABLE INITIALLY DEFERRED);
	CREATE TRIGGER block_agent_ca_commit AFTER INSERT ON agent_cas BEGIN INSERT INTO blocker_children VALUES (1); END;
	CREATE TRIGGER block_identity_commit AFTER INSERT ON hub_identities BEGIN INSERT INTO blocker_children VALUES (1); END;`

// AC-17 (audit before durable): when the commit fails after the audit entry
// was appended, the entry stays (over-reporting) and neither the record nor
// its private key is stored.
func TestCreationThatFailsToCommitLeavesTheEntryAndNoRecord(test *testing.T) {
	cases := []struct {
		action string
		table  string
		count  string
		load   func(ctx context.Context, stores testStores) error
	}{
		{"agent_ca.created", "agent_cas", "SELECT COUNT(*) FROM agent_cas", loadAgentCA},
		{"hub_identity.created", "hub_identities", "SELECT COUNT(*) FROM hub_identities", loadIdentity},
	}
	for _, testCase := range cases {
		test.Run(testCase.table, func(test *testing.T) {
			stores := openTestStores(test)
			testContext := context.Background()
			executeForTest(test, stores.mainDatabase, commitBlocker)

			if loadError := testCase.load(testContext, stores); loadError == nil {
				test.Fatal("creation succeeded despite a failing commit")
			}

			entries := auditRecords(test, stores.auditLog)
			if len(entries) != 1 || entries[0].Action != testCase.action {
				test.Errorf("audit entries %+v, want one %s", entries, testCase.action)
			}
			var storedRecords, storedSecrets int
			if scanError := stores.mainDatabase.QueryRowContext(testContext, testCase.count).Scan(&storedRecords); scanError != nil {
				test.Fatal(scanError)
			}
			if scanError := stores.mainDatabase.QueryRowContext(testContext, "SELECT COUNT(*) FROM secrets").Scan(&storedSecrets); scanError != nil {
				test.Fatal(scanError)
			}
			if storedRecords != 0 || storedSecrets != 0 {
				test.Errorf("%d records and %d secrets stored after a failed commit, want none", storedRecords, storedSecrets)
			}
		})
	}
}

// m2/accounts-and-sessions, leftovers: a creation that panics rolls its transaction
// back, so that it can't go on holding elohim.db's write lock.
func TestCreationThatPanicsEndsItsTransaction(test *testing.T) {
	for name, load := range map[string]func(ctx context.Context, stores testStores) error{
		"agent CA": loadAgentCA, "hub identity": loadIdentity,
	} {
		test.Run(name, func(test *testing.T) {
			stores := openTestStores(test)
			withoutAuditLog := stores
			withoutAuditLog.auditLog = nil
			func() {
				defer func() {
					if recover() == nil {
						test.Error("creating a key without an audit log didn't panic")
					}
				}()
				_ = load(context.Background(), withoutAuditLog) // it panics
			}()
			if heldConnections := stores.mainDatabase.Stats().InUse; heldConnections != 0 {
				test.Fatalf("%d connections are still in use after the panic, want none", heldConnections)
			}
			if loadError := load(context.Background(), stores); loadError != nil {
				test.Errorf("creating the key afterwards: %v", loadError)
			}
		})
	}
}
