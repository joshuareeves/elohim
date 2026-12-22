package hubkeys

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/big"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"modernc.org/sqlite"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/vault"
)

// Tests for spec m2/hub-tls; AC numbers refer to it.

// testCertificates is a TLSCertificateStore with a clock and host name the
// test sets, and its log.
type testCertificates struct {
	*TLSCertificateStore
	stores testStores
	logs   *bytes.Buffer
}

func newTestCertificates(stores testStores, now time.Time) testCertificates {
	logs := &bytes.Buffer{}
	return testCertificates{
		TLSCertificateStore: &TLSCertificateStore{
			MainDatabase: stores.mainDatabase, KeyVault: stores.keyVault, AuditLog: stores.auditLog,
			HostName: func() (string, error) { return "homelab-1.example", nil },
			Now:      func() time.Time { return now },
			Logger:   slog.New(slog.NewJSONHandler(logs, nil)),
		},
		stores: stores, logs: logs,
	}
}

func (certificates testCertificates) mustLoadOrCreate(test *testing.T) *TLSCertificate {
	test.Helper()
	certificate, loadError := certificates.LoadOrCreate(context.Background())
	if loadError != nil {
		test.Fatal(loadError)
	}
	return certificate
}

// wantLogged fails the test unless the log is one line of level whose fields
// include want.
func (certificates testCertificates) wantLogged(test *testing.T, level string, want map[string]any) {
	test.Helper()
	var line map[string]any
	if decodeError := json.Unmarshal(certificates.logs.Bytes(), &line); decodeError != nil {
		test.Fatalf("the log isn't one line: %v\n%s", decodeError, certificates.logs)
	}
	if line["level"] != level {
		test.Errorf("logged at %v, want %s", line["level"], level)
	}
	for field, value := range want {
		if line[field] != value {
			test.Errorf("logged %s %v, want %v", field, line[field], value)
		}
	}
}

// storedKeys is everything a replacement changes, as stored: the record of
// the certificate and every row of the vault, by name.
func storedKeys(test *testing.T, mainDatabase *sql.DB) map[string]string {
	test.Helper()
	rows, queryError := mainDatabase.QueryContext(context.Background(), `
		SELECT name, algorithm || master_key_id || hex(wrapped_data_key) || hex(ciphertext) FROM secrets
		UNION ALL SELECT 'record ' || key_id, algorithm || hex(certificate) FROM tls_certificates`)
	if queryError != nil {
		test.Fatal(queryError)
	}
	defer func() {
		if closeError := rows.Close(); closeError != nil {
			test.Error(closeError)
		}
	}()
	stored := map[string]string{}
	for rows.Next() {
		var name, content string
		if scanError := rows.Scan(&name, &content); scanError != nil {
			test.Fatal(scanError)
		}
		stored[name] = content
	}
	if rowsError := rows.Err(); rowsError != nil {
		test.Fatal(rowsError)
	}
	return stored
}

// wantOnlyCurrent fails the test unless the database holds the record and
// private key of current, and no other of either.
func wantOnlyCurrent(test *testing.T, mainDatabase *sql.DB, current *TLSCertificate) {
	test.Helper()
	names := slices.Sorted(maps.Keys(storedKeys(test, mainDatabase)))
	if want := []string{"record " + current.KeyID, "signing-key:" + current.KeyID}; !slices.Equal(names, want) {
		test.Errorf("stored %v, want only %v", names, want)
	}
}

// AC-1, AC-10: the first certificate has a P-256 key, is signed by itself, is
// for localhost and the host name, is valid for 730 days from 5 minutes ago,
// and can identify a server and nothing else. Making it is audited.
func TestLoadOrCreateMakesARestrictedTwoYearTLSCertificate(test *testing.T) {
	stores := openTestStores(test)
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

	created := newTestCertificates(stores, now).mustLoadOrCreate(test)

	certificate := created.Certificate
	publicKey, isElliptic := certificate.PublicKey.(*ecdsa.PublicKey)
	if !isElliptic || publicKey.Curve != elliptic.P256() || created.Algorithm != "ecdsa-p256" {
		test.Errorf("key %T, algorithm %s; want ECDSA on P-256", certificate.PublicKey, created.Algorithm)
	}
	if signatureError := certificate.CheckSignature(certificate.SignatureAlgorithm, certificate.RawTBSCertificate, certificate.Signature); signatureError != nil {
		test.Errorf("not self-signed: %v", signatureError)
	}
	if !slices.Equal(certificate.DNSNames, []string{"localhost", "homelab-1.example"}) || len(certificate.IPAddresses) != 0 {
		test.Errorf("for %v and %v, want localhost, the host name and no addresses", certificate.DNSNames, certificate.IPAddresses)
	}
	if want := now.Add(-5 * time.Minute); !certificate.NotBefore.Equal(want) {
		test.Errorf("valid from %v, want %v", certificate.NotBefore, want)
	}
	if lifetime := certificate.NotAfter.Sub(certificate.NotBefore); lifetime != 730*24*time.Hour {
		test.Errorf("valid for %v, want 730 days", lifetime)
	}
	if certificate.IsCA || !certificate.BasicConstraintsValid {
		test.Errorf("IsCA %v, basic constraints %v; want them present and not a CA", certificate.IsCA, certificate.BasicConstraintsValid)
	}
	if certificate.KeyUsage != x509.KeyUsageDigitalSignature || !slices.Equal(certificate.ExtKeyUsage, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}) {
		test.Errorf("key usage %v, extended %v; want digital signature and server authentication only", certificate.KeyUsage, certificate.ExtKeyUsage)
	}

	wantOnlyCurrent(test, stores.mainDatabase, created)
	if columns := tableColumns(test, stores.mainDatabase, "tls_certificates"); !slices.Equal(columns, []string{"id", "key_id", "algorithm", "certificate"}) {
		test.Errorf("tls_certificates columns %v, want only the public record", columns)
	}
	records := auditRecords(test, stores.auditLog)
	if len(records) != 1 {
		test.Fatalf("%d audit entries, want 1", len(records))
	}
	wantAudited(test, records[0], "tls_certificate.created", created, nil)
}

// wantAudited fails the test unless record says that the hub stored
// certificate, with further beside its algorithm, fingerprint and expiry.
func wantAudited(test *testing.T, record audit.Record, action string, certificate *TLSCertificate, further map[string]any) {
	test.Helper()
	details := map[string]any{
		"algorithm": "ecdsa-p256", "fingerprint": certificate.Fingerprint(), "expiresAt": float64(certificate.Certificate.NotAfter.UnixMilli()),
	}
	maps.Copy(details, further)
	if record.Action != action || record.ActorType != audit.ActorSystem || record.Result != audit.ResultSuccess ||
		record.TargetType != "tls_certificate" || record.TargetID != certificate.KeyID || !maps.Equal(record.Details, details) {
		test.Errorf("audit entry %+v, want system %s for %s with %v", record, action, certificate.KeyID, details)
	}
}

// AC-1: the fingerprint is the SHA-256 of the DER certificate, in uppercase
// hex with colons.
func TestTLSCertificateFingerprintIsWhatBrowsersShow(test *testing.T) {
	created := newTestCertificates(openTestStores(test), time.Now()).mustLoadOrCreate(test)

	digest := sha256.Sum256(created.Certificate.Raw)
	pairs := make([]string, 0, len(digest))
	for _, value := range digest {
		pairs = append(pairs, strings.ToUpper(hex.EncodeToString([]byte{value})))
	}
	if want := strings.Join(pairs, ":"); created.Fingerprint() != want {
		test.Errorf("fingerprint %s, want %s", created.Fingerprint(), want)
	}
}

// AC-1: later starts use the same key and certificate, whatever the host
// name is by then, and audit and log nothing.
func TestLoadOrCreateLoadsTheSameTLSCertificateOnLaterCalls(test *testing.T) {
	stores := openTestStores(test)
	first := newTestCertificates(stores, time.Now()).mustLoadOrCreate(test)
	later := newTestCertificates(stores, time.Now())
	later.HostName = func() (string, error) { return "renamed", nil }

	second := later.mustLoadOrCreate(test)

	if second.Fingerprint() != first.Fingerprint() || second.KeyID != first.KeyID {
		test.Errorf("second certificate %s, want the first, %s", second.Fingerprint(), first.Fingerprint())
	}
	if !first.Signer.Public().(*ecdsa.PublicKey).Equal(second.Signer.Public()) {
		test.Error("the loaded key differs from the created one")
	}
	if records := auditRecords(test, stores.auditLog); len(records) != 1 {
		test.Errorf("%d audit entries, want only the creation's", len(records))
	}
	if later.logs.Len() != 0 {
		test.Errorf("logged %s, want nothing", later.logs)
	}
}

// AC-1: a host name that is missing or can't stand in a certificate leaves
// localhost alone, with a warning.
func TestTLSCertificateNames(test *testing.T) {
	longLabel := strings.Repeat("a", 63)
	cases := []struct {
		name          string
		hostName      string
		hostNameError error
		want          []string
		wantWarning   bool
	}{
		{"simple", "Docker2", nil, []string{"localhost", "Docker2"}, false},
		{"with domain, hyphen and underscore", "my_nas-1.home.example", nil, []string{"localhost", "my_nas-1.home.example"}, false},
		{"localhost itself", "LOCALHOST", nil, []string{"localhost"}, false},
		{"longest label", longLabel, nil, []string{"localhost", longLabel}, false},
		{"unknown", "", errors.New("no host name"), []string{"localhost"}, true},
		{"empty", "", nil, []string{"localhost"}, true},
		{"IPv4 address", "192.0.2.7", nil, []string{"localhost"}, true},
		{"IPv6 address", "2001:db8::7", nil, []string{"localhost"}, true},
		{"not ASCII", "küche", nil, []string{"localhost"}, true},
		{"wildcard", "*.example", nil, []string{"localhost"}, true},
		{"space", "my nas", nil, []string{"localhost"}, true},
		{"line break", "nas\n", nil, []string{"localhost"}, true},
		{"empty label", "nas..example", nil, []string{"localhost"}, true},
		{"label too long", longLabel + "a", nil, []string{"localhost"}, true},
		{"name too long", strings.Repeat(longLabel+".", 3) + longLabel, nil, []string{"localhost"}, true},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			certificates := newTestCertificates(openTestStores(test), time.Now())
			certificates.HostName = func() (string, error) { return testCase.hostName, testCase.hostNameError }

			created := certificates.mustLoadOrCreate(test)

			if !slices.Equal(created.Certificate.DNSNames, testCase.want) || len(created.Certificate.IPAddresses) != 0 {
				test.Errorf("for %q and %v, want %q", created.Certificate.DNSNames, created.Certificate.IPAddresses, testCase.want)
			}
			if testCase.wantWarning {
				certificates.wantLogged(test, "WARN", nil)
			} else if certificates.logs.Len() != 0 {
				test.Errorf("logged %s, want nothing", certificates.logs)
			}
		})
	}
}

// otherTLSCertificate returns a valid self-signed certificate of a key that
// isn't in the vault.
func otherTLSCertificate(test *testing.T) []byte {
	test.Helper()
	key, generateError := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if generateError != nil {
		test.Fatal(generateError)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "impostor"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(1, 0, 0),
	}
	encodedCertificate, createError := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if createError != nil {
		test.Fatal(createError)
	}
	return encodedCertificate
}

// recordEd25519Certificate records a certificate that is sound in itself, with
// a key of its own in the vault, but of an algorithm browsers don't accept.
func recordEd25519Certificate(test *testing.T, stores testStores, _ *TLSCertificate) {
	test.Helper()
	testContext := context.Background()
	recordError := database.InTransaction(testContext, stores.mainDatabase, func(transaction *sql.Tx) error {
		signer, signerError := stores.keyVault.CreateSigner(testContext, transaction, vault.Ed25519)
		if signerError != nil {
			return signerError
		}
		certificate, certificateError := selfSignedTLSCertificate(signer, []string{"localhost"}, time.Now())
		if certificateError != nil {
			return certificateError
		}
		_, updateError := transaction.ExecContext(testContext,
			"UPDATE tls_certificates SET key_id = ?, algorithm = 'ed25519', certificate = ?", signer.ID(), certificate.Raw)
		return updateError
	})
	if recordError != nil {
		test.Fatal(recordError)
	}
}

// AC-3, AC-10: each kind of damage to the certificate, its record or its key
// gives a new certificate, a warning that says why and an audit entry. The
// old record is gone, and the hub's other keys are untouched, even if the
// damaged record names one of them. A key that can't be decoded or is of
// another type or curve is covered in the vault's tests of ErrUnusable.
func TestLoadOrCreateReplacesATLSCertificateThatCannotBeUsed(test *testing.T) {
	cases := []struct {
		name       string
		damage     func(test *testing.T, stores testStores, stored *TLSCertificate)
		wantReason string
		// wantPrevious is whether the old certificate, and so its
		// fingerprint, could still be read.
		wantPrevious bool
	}{
		{"key missing", func(test *testing.T, stores testStores, stored *TLSCertificate) {
			executeForTest(test, stores.mainDatabase, "DELETE FROM secrets WHERE name = ?", "signing-key:"+stored.KeyID)
		}, "key_unusable", true},
		{"unknown algorithm", func(test *testing.T, stores testStores, _ *TLSCertificate) {
			executeForTest(test, stores.mainDatabase, "UPDATE tls_certificates SET algorithm = 'ml-dsa-87'")
		}, "key_unusable", true},
		{"key that doesn't decrypt", func(test *testing.T, stores testStores, stored *TLSCertificate) {
			executeForTest(test, stores.mainDatabase, "UPDATE secrets SET ciphertext = zeroblob(64) WHERE name = ?", "signing-key:"+stored.KeyID)
		}, "key_unusable", true},
		{"record naming the hub identity's key", func(test *testing.T, stores testStores, _ *TLSCertificate) {
			executeForTest(test, stores.mainDatabase, "UPDATE tls_certificates SET key_id = (SELECT id FROM hub_identities)")
		}, "key_unusable", true},
		{"record naming the agent CA's key", func(test *testing.T, stores testStores, _ *TLSCertificate) {
			executeForTest(test, stores.mainDatabase, "UPDATE tls_certificates SET key_id = (SELECT id FROM agent_cas)")
		}, "key_unusable", true},
		{"record with the agent CA's key, algorithm and certificate", func(test *testing.T, stores testStores, _ *TLSCertificate) {
			executeForTest(test, stores.mainDatabase,
				"UPDATE tls_certificates SET (key_id, algorithm, certificate) = (SELECT id, algorithm, certificate FROM agent_cas)")
		}, "key_unusable", true},
		{"key that a record of an agent CA names too", func(test *testing.T, stores testStores, stored *TLSCertificate) {
			executeForTest(test, stores.mainDatabase,
				"INSERT INTO agent_cas (id, algorithm, certificate, created_at) VALUES (?, 'ecdsa-p256', x'00', '')", stored.KeyID)
		}, "key_unusable", true},
		{"key that a record of a hub identity names too", func(test *testing.T, stores testStores, stored *TLSCertificate) {
			executeForTest(test, stores.mainDatabase,
				"INSERT INTO hub_identities (id, algorithm, public_key, pin, created_at) VALUES (?, 'ecdsa-p256', x'00', '', '')", stored.KeyID)
		}, "key_unusable", true},
		{"sound certificate of another algorithm", recordEd25519Certificate, "key_unusable", true},
		{"record naming no possible key", func(test *testing.T, stores testStores, _ *TLSCertificate) {
			executeForTest(test, stores.mainDatabase, "UPDATE tls_certificates SET key_id = 'Not an ID'")
		}, "key_unusable", true},
		{"certificate that doesn't parse", func(test *testing.T, stores testStores, _ *TLSCertificate) {
			executeForTest(test, stores.mainDatabase, "UPDATE tls_certificates SET certificate = x'3000'")
		}, "certificate_unusable", false},
		{"certificate of another key", func(test *testing.T, stores testStores, _ *TLSCertificate) {
			executeForTest(test, stores.mainDatabase, "UPDATE tls_certificates SET certificate = ?", otherTLSCertificate(test))
		}, "certificate_unusable", true},
		{"bad self-signature", func(test *testing.T, stores testStores, stored *TLSCertificate) {
			// The signature is the certificate's last field, so flipping the
			// last byte breaks it while the certificate still parses.
			damaged := bytes.Clone(stored.Certificate.Raw)
			damaged[len(damaged)-1] ^= 1
			executeForTest(test, stores.mainDatabase, "UPDATE tls_certificates SET certificate = ?", damaged)
		}, "certificate_unusable", true},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			stores := openTestStores(test)
			testContext := context.Background()
			if createError := errors.Join(loadAgentCA(testContext, stores), loadIdentity(testContext, stores)); createError != nil {
				test.Fatal(createError)
			}
			certificates := newTestCertificates(stores, time.Now())
			old := certificates.mustLoadOrCreate(test)
			testCase.damage(test, stores, old)
			wantDetails := map[string]any{"reason": testCase.wantReason}
			if testCase.wantPrevious {
				var encodedCertificate []byte
				if scanError := stores.mainDatabase.QueryRowContext(testContext, "SELECT certificate FROM tls_certificates").Scan(&encodedCertificate); scanError != nil {
					test.Fatal(scanError)
				}
				previous, parseError := x509.ParseCertificate(encodedCertificate)
				if parseError != nil {
					test.Fatal(parseError)
				}
				wantDetails["previousFingerprint"] = (&TLSCertificate{Certificate: previous}).Fingerprint()
			}

			replacement := certificates.mustLoadOrCreate(test)

			if replacement.Fingerprint() == old.Fingerprint() || replacement.KeyID == old.KeyID {
				test.Error("the damaged certificate or its key is still used")
			}
			certificates.wantLogged(test, "WARN", map[string]any{"reason": testCase.wantReason})
			records := auditRecords(test, stores.auditLog)
			if len(records) != 4 {
				test.Fatalf("%d audit entries, want the three creations and the replacement", len(records))
			}
			wantAudited(test, records[3], "tls_certificate.replaced", replacement, wantDetails)
			if loadError := errors.Join(loadAgentCA(testContext, stores), loadIdentity(testContext, stores)); loadError != nil {
				test.Errorf("the hub's other keys don't load any more: %v", loadError)
			}
			if again := certificates.mustLoadOrCreate(test); again.Fingerprint() != replacement.Fingerprint() {
				test.Error("the replacement was itself replaced at the next start")
			}
		})
	}
}

// AC-3, AC-4: a certificate that has run out or has 30 days or less left is
// replaced at the start, and its private key is deleted. One with more left
// stays, and so does one that isn't valid yet, with a warning.
func TestLoadOrCreateReplacesATLSCertificateByItsAge(test *testing.T) {
	const day = 24 * time.Hour
	validFrom := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	validUntil := validFrom.Add(730 * day)
	cases := []struct {
		name string
		now  time.Time
		// wantReason is empty if the certificate is to be kept.
		wantReason string
		wantLog    map[string]any
	}{
		{"new", validFrom.Add(day), "", nil},
		{"not valid yet", validFrom.Add(-day), "", map[string]any{"valid_from": "2027-01-01T00:00:00Z", "hub_time": "2026-12-31T00:00:00Z"}},
		{"a second more than 30 days left", validUntil.Add(-30*day - time.Second), "", nil},
		{"exactly 30 days left", validUntil.Add(-30 * day), "expiring", map[string]any{"reason": "expiring"}},
		{"last second", validUntil, "expiring", map[string]any{"reason": "expiring"}},
		{"run out", validUntil.Add(time.Second), "expired", map[string]any{"reason": "expired"}},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			stores := openTestStores(test)
			old := newTestCertificates(stores, validFrom.Add(5*time.Minute)).mustLoadOrCreate(test)
			certificates := newTestCertificates(stores, testCase.now)

			current := certificates.mustLoadOrCreate(test)

			if wasReplaced := current.Fingerprint() != old.Fingerprint(); wasReplaced != (testCase.wantReason != "") {
				test.Fatalf("replaced: %v, want %v", wasReplaced, testCase.wantReason != "")
			}
			wantOnlyCurrent(test, stores.mainDatabase, current)
			if testCase.wantLog != nil {
				certificates.wantLogged(test, "WARN", testCase.wantLog)
			} else if certificates.logs.Len() != 0 {
				test.Errorf("logged %s, want nothing", certificates.logs)
			}
			if testCase.wantReason != "" {
				records := auditRecords(test, stores.auditLog)
				wantAudited(test, records[len(records)-1], "tls_certificate.replaced", current,
					map[string]any{"reason": testCase.wantReason, "previousFingerprint": old.Fingerprint()})
			}
		})
	}
}

// AC-3: what says nothing about the certificate never costs it: a locked or
// failing database, a stopped start and a master key that doesn't fit are
// errors, and everything stored stays as it was.
func TestLoadOrCreateKeepsTheTLSCertificateWhenItCannotBeRead(test *testing.T) {
	cases := []struct {
		name string
		// hinder makes loading fail, and returns the context to load with
		// and what undoes it.
		hinder func(test *testing.T, stores testStores) (context.Context, func())
	}{
		{"locked database", func(test *testing.T, stores testStores) (context.Context, func()) {
			// Another connection gets an exclusive lock, which also keeps
			// readers out in WAL mode, only while there's none beside it.
			stores.mainDatabase.SetMaxIdleConns(0)
			locker := openDatabase(test, filepath.Join(stores.directory, "elohim.db"))
			locker.SetMaxOpenConns(1)
			executeForTest(test, locker, "PRAGMA locking_mode = EXCLUSIVE")
			executeForTest(test, locker, "CREATE TABLE lock_holder (id INTEGER)")
			return context.Background(), func() {
				if closeError := locker.Close(); closeError != nil {
					test.Fatal(closeError)
				}
			}
		}},
		{"failing read of the key", func(test *testing.T, stores testStores) (context.Context, func()) {
			executeForTest(test, stores.mainDatabase, "ALTER TABLE secrets RENAME TO misplaced")
			return context.Background(), func() { executeForTest(test, stores.mainDatabase, "ALTER TABLE misplaced RENAME TO secrets") }
		}},
		{"stopped start", func(*testing.T, testStores) (context.Context, func()) {
			cancelledContext, cancel := context.WithCancel(context.Background())
			cancel()
			return cancelledContext, func() {}
		}},
		{"key stored under another master key", func(test *testing.T, stores testStores) (context.Context, func()) {
			executeForTest(test, stores.mainDatabase, "UPDATE secrets SET master_key_id = 'other ' || master_key_id")
			return context.Background(), func() {
				executeForTest(test, stores.mainDatabase, "UPDATE secrets SET master_key_id = substr(master_key_id, 7)")
			}
		}},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			stores := openTestStores(test)
			certificates := newTestCertificates(stores, time.Now())
			certificates.mustLoadOrCreate(test)
			before := storedKeys(test, stores.mainDatabase)
			// Even an attempt that fails for the same cause is one too many: a
			// lock may be gone a moment later.
			certificates.HostName = func() (string, error) {
				test.Error("a replacement was attempted")
				return "homelab-1", nil
			}
			loadContext, undo := testCase.hinder(test, stores)

			loaded, loadError := certificates.LoadOrCreate(loadContext)

			if loadError == nil {
				test.Errorf("loaded %s, want an error", loaded.Fingerprint())
			}
			undo()
			if after := storedKeys(test, stores.mainDatabase); !maps.Equal(after, before) {
				test.Error("what is stored changed")
			}
			if records := auditRecords(test, stores.auditLog); len(records) != 1 {
				test.Errorf("%d audit entries, want only the creation's", len(records))
			}
		})
	}
}

// refuseAuditEntries makes the audit log refuse every new entry.
func refuseAuditEntries(test *testing.T, stores testStores) {
	test.Helper()
	auditDatabase := openDatabase(test, filepath.Join(stores.directory, "audit.db"))
	executeForTest(test, auditDatabase,
		"CREATE TRIGGER refuse BEFORE INSERT ON audit_entries BEGIN SELECT RAISE(ABORT, 'audit log unavailable'); END")
}

// AC-3, AC-10: a replacement that fails, here because its audit entry is
// refused, stores nothing. A certificate that is only too old goes on being
// used, with an error in the log; without a usable one the hub stops, and it
// also does if the replacement failed because the hub was asked to stop.
func TestAFailedReplacementLeavesTheOldTLSCertificate(test *testing.T) {
	created := time.Now()
	expired := created.AddDate(3, 0, 0)

	test.Run("run out, entry refused", func(test *testing.T) {
		stores := openTestStores(test)
		old := newTestCertificates(stores, created).mustLoadOrCreate(test)
		before := storedKeys(test, stores.mainDatabase)
		refuseAuditEntries(test, stores)
		certificates := newTestCertificates(stores, expired)

		current := certificates.mustLoadOrCreate(test)

		if current.Fingerprint() != old.Fingerprint() {
			test.Error("not the old certificate")
		}
		if !strings.Contains(certificates.logs.String(), `"level":"ERROR"`) {
			test.Errorf("no error logged:\n%s", certificates.logs)
		}
		if after := storedKeys(test, stores.mainDatabase); !maps.Equal(after, before) {
			test.Error("what is stored changed")
		}
	})

	test.Run("unusable, entry refused", func(test *testing.T) {
		stores := openTestStores(test)
		newTestCertificates(stores, created).mustLoadOrCreate(test)
		executeForTest(test, stores.mainDatabase, "UPDATE tls_certificates SET certificate = x'3000'")
		before := storedKeys(test, stores.mainDatabase)
		refuseAuditEntries(test, stores)

		if _, loadError := newTestCertificates(stores, created).LoadOrCreate(context.Background()); loadError == nil {
			test.Error("no error without a usable certificate")
		}
		if after := storedKeys(test, stores.mainDatabase); !maps.Equal(after, before) {
			test.Error("what is stored changed")
		}
	})

	test.Run("run out, hub asked to stop", func(test *testing.T) {
		stores := openTestStores(test)
		newTestCertificates(stores, created).mustLoadOrCreate(test)
		before := storedKeys(test, stores.mainDatabase)
		certificates := newTestCertificates(stores, expired)
		startContext, cancel := context.WithCancel(context.Background())
		defer cancel()
		// The host name is first read while the certificate is replaced.
		certificates.HostName = func() (string, error) {
			cancel()
			return "homelab-1", nil
		}

		if _, loadError := certificates.LoadOrCreate(startContext); !errors.Is(loadError, context.Canceled) {
			test.Errorf("error %v, want context.Canceled", loadError)
		}
		if after := storedKeys(test, stores.mainDatabase); !maps.Equal(after, before) {
			test.Error("what is stored changed")
		}
	})
}

// AC-10 (audit before durable): if the commit fails after the entry was
// written, the entry stays and nothing is stored.
func TestATLSCertificateThatFailsToCommitLeavesTheEntryAndNoRecord(test *testing.T) {
	stores := openTestStores(test)
	executeForTest(test, stores.mainDatabase, `
		CREATE TABLE blocker_parents (id INTEGER PRIMARY KEY);
		CREATE TABLE blocker_children (parent_id INTEGER REFERENCES blocker_parents (id) DEFERRABLE INITIALLY DEFERRED);
		CREATE TRIGGER block_commit AFTER INSERT ON tls_certificates BEGIN INSERT INTO blocker_children VALUES (1); END;`)

	if _, createError := newTestCertificates(stores, time.Now()).LoadOrCreate(context.Background()); createError == nil {
		test.Fatal("creation succeeded despite a failing commit")
	}

	if records := auditRecords(test, stores.auditLog); len(records) != 1 || records[0].Action != "tls_certificate.created" {
		test.Errorf("audit entries %+v, want one tls_certificate.created", records)
	}
	if stored := storedKeys(test, stores.mainDatabase); len(stored) != 0 {
		test.Errorf("stored %v, want nothing", stored)
	}
}

// otherProcess is a certificate store on the same database with connections of
// its own, as another process has.
func otherProcess(test *testing.T, stores testStores, now time.Time) testCertificates {
	test.Helper()
	stores.mainDatabase = openDatabase(test, filepath.Join(stores.directory, "elohim.db"))
	return newTestCertificates(stores, now)
}

func (certificates testCertificates) mustReset(test *testing.T) *TLSCertificate {
	test.Helper()
	replacement, resetError := certificates.Reset(context.Background())
	if resetError != nil {
		test.Fatal(resetError)
	}
	return replacement
}

// wantLastAudited fails the test unless the newest audit entry has action and
// reason and is about certificate, and is entry number count.
func wantLastAudited(test *testing.T, stores testStores, count int, action, reason string, certificate *TLSCertificate) {
	test.Helper()
	records := auditRecords(test, stores.auditLog)
	last := records[len(records)-1]
	if len(records) != count || last.Action != action || last.Details["reason"] != reason || last.TargetID != certificate.KeyID {
		test.Errorf("%d audit entries, the last %+v; want %d, the last a %s for %s because %s",
			len(records), last, count, action, certificate.KeyID, reason)
	}
}

// AC-3, AC-4: whatever the hub's start found wrong, a certificate that another
// process stores right after that is used, not replaced.
func TestLoadOrCreateUsesACertificateStoredAfterItJudgedTheOldOne(test *testing.T) {
	created := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		now  time.Time
		// prepare changes what is stored before the start.
		prepare string
	}{
		{"none", created, "DELETE FROM tls_certificates"},
		{"unusable certificate", created, "UPDATE tls_certificates SET certificate = x'3000'"},
		{"unusable key", created, "UPDATE tls_certificates SET algorithm = 'ml-dsa-87'"},
		{"expiring", created.AddDate(0, 0, 710), ""},
		{"run out", created.AddDate(3, 0, 0), ""},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			stores := openTestStores(test)
			newTestCertificates(stores, created).mustLoadOrCreate(test)
			if testCase.prepare != "" {
				executeForTest(test, stores.mainDatabase, testCase.prepare)
			}
			resetting := otherProcess(test, stores, testCase.now)
			certificates := newTestCertificates(stores, testCase.now)
			var stored *TLSCertificate
			// The clock is first read right after the certificate is loaded.
			certificates.Now = func() time.Time {
				if stored == nil {
					stored = resetting.mustReset(test)
				}
				return testCase.now
			}

			current := certificates.mustLoadOrCreate(test)

			if current.Fingerprint() != stored.Fingerprint() {
				test.Error("the certificate the other process stored isn't used")
			}
			if storedNames := storedKeys(test, stores.mainDatabase); storedNames["record "+stored.KeyID] == "" {
				test.Error("the certificate the other process stored was replaced")
			}
			wantLastAudited(test, stores, 2, "tls_certificate.reset", "requested", stored)
			if certificates.logs.Len() != 0 {
				test.Errorf("logged %s, want nothing", certificates.logs)
			}
		})
	}
}

// AC-3: a certificate that another process stored in the meantime is judged
// afresh: if it can't be used either, it's replaced, for its own reason.
func TestLoadOrCreateJudgesACertificateStoredInTheMeantimeAfresh(test *testing.T) {
	stores := openTestStores(test)
	created := time.Now()
	newTestCertificates(stores, created).mustLoadOrCreate(test)
	expired := created.AddDate(3, 0, 0)
	resetting := otherProcess(test, stores, expired)
	certificates := newTestCertificates(stores, expired)
	hasReset := false
	certificates.Now = func() time.Time {
		if !hasReset {
			hasReset = true
			resetting.mustReset(test)
			executeForTest(test, resetting.MainDatabase, "UPDATE tls_certificates SET certificate = x'3000'")
		}
		return expired
	}

	current := certificates.mustLoadOrCreate(test)

	wantOnlyCurrent(test, stores.mainDatabase, current)
	wantLastAudited(test, stores, 3, "tls_certificate.replaced", "certificate_unusable", current)
}

// betweenReads is called by the SQL function between_reads, which returns its
// argument: a view that uses it runs Go code in the middle of a query.
var betweenReads = func() {}

func init() {
	sqlite.MustRegisterScalarFunction("between_reads", 1, func(_ *sqlite.FunctionContext, arguments []driver.Value) (driver.Value, error) {
		betweenReads()
		return arguments[0], nil
	})
}

// AC-3: a certificate that another process replaces after its record was read
// and before its key is doesn't look like one without a key: the hub starts
// with the one it was reading, and the new one stays.
func TestLoadOrCreateReadsRecordAndKeyAsOne(test *testing.T) {
	stores := openTestStores(test)
	old := newTestCertificates(stores, time.Now()).mustLoadOrCreate(test)
	resetting := otherProcess(test, stores, time.Now())
	hub := otherProcess(test, stores, time.Now())
	// The view hides the table from this one connection only.
	hub.MainDatabase.SetMaxOpenConns(1)
	executeForTest(test, hub.MainDatabase,
		"CREATE TEMP VIEW tls_certificates AS SELECT id, key_id, algorithm, between_reads(certificate) AS certificate FROM main.tls_certificates")
	var stored *TLSCertificate
	betweenReads = func() {
		if stored == nil {
			stored = resetting.mustReset(test)
		}
	}
	defer func() { betweenReads = func() {} }()
	timeoutContext, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	current, loadError := hub.LoadOrCreate(timeoutContext)

	if loadError != nil {
		test.Fatal(loadError)
	}
	if stored == nil {
		test.Fatal("nothing was replaced in between")
	}
	if current.Fingerprint() != old.Fingerprint() || hub.logs.Len() != 0 {
		test.Errorf("not the certificate that was being read; logs:\n%s", hub.logs)
	}
	wantOnlyCurrent(test, stores.mainDatabase, stored)
	wantLastAudited(test, stores, 2, "tls_certificate.reset", "requested", stored)
}

// AC-4: while the hub judges and replaces the stored certificate, another
// process can't store one: it waits, and what it stores then stays.
func TestRenewKeepsOtherProcessesOutWhileItReplaces(test *testing.T) {
	stores := openTestStores(test)
	created := time.Now()
	newTestCertificates(stores, created).mustLoadOrCreate(test)
	expired := created.AddDate(3, 0, 0)
	resetting := otherProcess(test, stores, expired)
	type resetResult struct {
		certificate *TLSCertificate
		resetError  error
	}
	results := make(chan resetResult, 1)
	certificates := newTestCertificates(stores, expired)
	hasBegun := false
	// The clock is read first when the stored certificate has been loaded.
	certificates.Now = func() time.Time {
		if hasBegun {
			return expired
		}
		hasBegun = true
		go func() {
			certificate, resetError := resetting.Reset(context.Background())
			results <- resetResult{certificate, resetError}
		}()
		select {
		case result := <-results:
			test.Error("another process replaced the certificate while it was being judged")
			results <- result
		case <-time.After(200 * time.Millisecond):
		}
		return expired
	}

	renewed, renewError := certificates.Renew(context.Background())

	if renewError != nil {
		test.Fatal(renewError)
	}
	result := <-results
	if result.resetError != nil {
		test.Fatal(result.resetError)
	}
	wantOnlyCurrent(test, stores.mainDatabase, result.certificate)
	records := auditRecords(test, stores.auditLog)
	last := records[len(records)-1]
	if len(records) != 3 || last.Action != "tls_certificate.reset" || last.Details["previousFingerprint"] != renewed.Fingerprint() {
		test.Errorf("%d audit entries, the last %+v; want 3, the last a reset of the renewed certificate", len(records), last)
	}
}

// AC-4: for a running hub whose certificate is due, Renew takes over a good
// certificate that a reset has stored since, and replaces any other.
func TestRenewTakesOverAResetAndReplacesTheRest(test *testing.T) {
	created := time.Now()
	due := created.AddDate(0, 0, 710)
	stores := openTestStores(test)
	inUse := newTestCertificates(stores, created).mustLoadOrCreate(test)
	if reason, isDue := inUse.ReplacementDue(due); !isDue || reason != TLSCertificateExpiring {
		test.Fatalf("due: %v (%s), want it expiring", isDue, reason)
	}
	hub := newTestCertificates(stores, due)

	renewed, renewError := hub.Renew(context.Background())
	if renewError != nil {
		test.Fatal(renewError)
	}
	if renewed.Fingerprint() == inUse.Fingerprint() {
		test.Error("the due certificate wasn't replaced")
	}
	wantOnlyCurrent(test, stores.mainDatabase, renewed)
	wantLastAudited(test, stores, 2, "tls_certificate.replaced", "expiring", renewed)

	reset := otherProcess(test, stores, due).mustReset(test)
	takenOver, takeOverError := hub.Renew(context.Background())
	if takeOverError != nil {
		test.Fatal(takeOverError)
	}
	if takenOver.Fingerprint() != reset.Fingerprint() {
		test.Error("the certificate of the reset isn't taken over")
	}
	wantOnlyCurrent(test, stores.mainDatabase, reset)
	wantLastAudited(test, stores, 3, "tls_certificate.reset", "requested", reset)
}

// AC-4, AC-10: replacements from several processes at the same moment, here
// connection pools of their own, all succeed one after the other: each
// deletes the key that is current by then, so one certificate and key remain,
// and the audit log has an unbroken chain of fingerprints.
func TestResetIsSafeAgainstAnotherProcessReplacing(test *testing.T) {
	const processCount, replacementsEach = 3, 5
	stores := openTestStores(test)
	first := newTestCertificates(stores, time.Now()).mustLoadOrCreate(test)
	replaceErrors := make(chan error, processCount)
	for range processCount {
		ownStores := stores
		ownStores.mainDatabase = openDatabase(test, filepath.Join(stores.directory, "elohim.db"))
		certificates := newTestCertificates(ownStores, time.Now())
		go func() {
			for replacement := range replacementsEach {
				if _, replaceError := certificates.Reset(context.Background()); replaceError != nil {
					replaceErrors <- fmt.Errorf("replacement %d: %w", replacement, replaceError)
					return
				}
			}
			replaceErrors <- nil
		}()
	}
	for range processCount {
		if replaceError := <-replaceErrors; replaceError != nil {
			test.Error(replaceError)
		}
	}

	current := newTestCertificates(stores, time.Now()).mustLoadOrCreate(test)

	wantOnlyCurrent(test, stores.mainDatabase, current)
	records := auditRecords(test, stores.auditLog)
	if len(records) != 1+processCount*replacementsEach {
		test.Fatalf("%d audit entries, want one for each certificate", len(records))
	}
	previous := first.Fingerprint()
	for _, record := range records[1:] {
		if record.Action != "tls_certificate.reset" || record.Details["reason"] != "requested" || record.Details["previousFingerprint"] != previous {
			test.Errorf("audit entry %+v, want a reset, as requested, of %s", record, previous)
		}
		previous, _ = record.Details["fingerprint"].(string)
	}
	if previous != current.Fingerprint() {
		test.Errorf("the last audited certificate is %s, the current one %s", previous, current.Fingerprint())
	}
}

// AC-2: printing a certificate, as an error or a log line might, shows no
// private key: its scalar appears in none of the forms fmt has for it.
func TestTLSCertificatePrintsNoPrivateKey(test *testing.T) {
	created := newTestCertificates(openTestStores(test), time.Now()).mustLoadOrCreate(test)

	for _, verb := range []string{"%v", "%+v", "%#v"} {
		if output := fmt.Sprintf(verb, created.Signer); output != "signing key "+created.KeyID {
			test.Errorf("%s prints %q, want only the key's ID", verb, output)
		}
	}
	if _, isPrivateKey := any(created.Signer).(*ecdsa.PrivateKey); isPrivateKey || created.Signer.Algorithm() != vault.P256 {
		test.Error("the signer is the private key itself")
	}
}
