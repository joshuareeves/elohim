// Package hubkeys holds the hub's own keys and certificate authorities
// (ARCHITECTURE.md §9.3): the agent CA, the hub identity key that agents pin,
// and the TLS certificate the hub serves HTTPS with. Private keys live in the vault and are used only through
// vault.Signer; this package keeps their public records in elohim.db.
package hubkeys

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/vault"
	"elohim/internal/shared/agentprotocol"
)

// creationAlgorithm is the algorithm of a new agent CA and hub identity. Existing keys are
// loaded by the algorithm in their record, whatever this says.
const creationAlgorithm = vault.Ed25519

// agentCALifetimeYears is how long the agent CA's certificate is valid.
const agentCALifetimeYears = 10

// clockSkewAllowance backdates the NotBefore of the agent CA and of the TLS
// certificate, so an agent or a browser whose clock is a little behind the
// hub's still accepts a brand-new one.
const clockSkewAllowance = 5 * time.Minute

// timeLayout is a fixed-width UTC timestamp, so stored text sorts in time
// order.
const timeLayout = "2006-01-02T15:04:05.000000000Z"

// AgentCA is the certificate authority that signs agent certificates. Its
// certificate is self-signed and can sign only end-entity certificates.
type AgentCA struct {
	ID          string
	Algorithm   vault.KeyAlgorithm
	Certificate *x509.Certificate
	CreatedAt   time.Time
	// Signer signs with the CA's private key, which stays in the vault.
	// Callers audit every certificate they sign with it.
	Signer vault.Signer
}

// Fingerprint is "sha256:" and the lowercase hex SHA-256 of the CA
// certificate, for logs and for comparing CAs by eye.
func (agentCA *AgentCA) Fingerprint() string {
	return fingerprintText(agentCA.Certificate.Raw)
}

// Identity is the hub's own key. Agents pin its public key, and the hub
// proves itself with it before any token is sent (ARCHITECTURE.md §7).
type Identity struct {
	ID        string
	Algorithm vault.KeyAlgorithm
	// PublicKey is the DER-encoded SubjectPublicKeyInfo.
	PublicKey []byte
	// Pin is agentprotocol.HubPin of PublicKey: what agents pin.
	Pin       string
	CreatedAt time.Time
	// Signer signs with the identity's private key, which stays in the
	// vault.
	Signer vault.Signer
}

// LoadOrCreateAgentCA returns the agent CA. On first start (no CA recorded)
// it creates one: an Ed25519 key in keyVault, a self-signed certificate valid
// for 10 years, and the CA's record, committed together after an audit entry
// is appended. On later starts it loads the recorded CA by the algorithm in
// its record, and stops with an error if the vault's key doesn't match the
// certificate or the certificate's self-signature doesn't verify.
func LoadOrCreateAgentCA(ctx context.Context, mainDatabase *sql.DB, keyVault *vault.Vault, auditLog *audit.Log) (*AgentCA, error) {
	var id, algorithm, createdAt string
	var encodedCertificate []byte
	// The newest CA is the one in use. Only one exists until CA rotation
	// (M6) adds an overlap window.
	scanError := mainDatabase.QueryRowContext(ctx,
		"SELECT id, algorithm, certificate, created_at FROM agent_cas ORDER BY created_at DESC LIMIT 1").
		Scan(&id, &algorithm, &encodedCertificate, &createdAt)
	if errors.Is(scanError, sql.ErrNoRows) {
		return createAgentCA(ctx, mainDatabase, keyVault, auditLog)
	}
	if scanError != nil {
		return nil, fmt.Errorf("reading the agent CA: %w", scanError)
	}

	signer, loadError := keyVault.LoadSigner(ctx, id, vault.KeyAlgorithm(algorithm))
	if loadError != nil {
		return nil, fmt.Errorf("loading the agent CA: %w", loadError)
	}
	certificate, parseError := x509.ParseCertificate(encodedCertificate)
	if parseError != nil {
		return nil, fmt.Errorf("loading the agent CA %s: its certificate: %w", id, parseError)
	}
	if signatureError := certificate.CheckSignatureFrom(certificate); signatureError != nil {
		return nil, fmt.Errorf("loading the agent CA %s: its certificate's self-signature doesn't verify: %w", id, signatureError)
	}
	if matchError := checkSignerMatches(signer, certificate.RawSubjectPublicKeyInfo); matchError != nil {
		return nil, fmt.Errorf("loading the agent CA %s: %w", id, matchError)
	}
	created, timeError := time.Parse(timeLayout, createdAt)
	if timeError != nil {
		return nil, fmt.Errorf("loading the agent CA %s: its creation time: %w", id, timeError)
	}
	return &AgentCA{ID: id, Algorithm: signer.Algorithm(), Certificate: certificate, CreatedAt: created, Signer: signer}, nil
}

func createAgentCA(ctx context.Context, mainDatabase *sql.DB, keyVault *vault.Vault, auditLog *audit.Log) (*AgentCA, error) {
	var agentCA *AgentCA
	createError := inTransaction(ctx, mainDatabase, func(transaction *sql.Tx) error {
		signer, signerError := keyVault.CreateSigner(ctx, transaction, creationAlgorithm)
		if signerError != nil {
			return fmt.Errorf("creating the agent CA key: %w", signerError)
		}
		createdAt := time.Now().UTC()
		certificate, certificateError := selfSignedCA(signer, createdAt)
		if certificateError != nil {
			return certificateError
		}
		_, insertError := transaction.ExecContext(ctx,
			"INSERT INTO agent_cas (id, algorithm, certificate, created_at) VALUES (?, ?, ?, ?)",
			signer.ID(), string(signer.Algorithm()), certificate.Raw, createdAt.Format(timeLayout))
		if insertError != nil {
			return fmt.Errorf("recording the agent CA: %w", insertError)
		}
		agentCA = &AgentCA{ID: signer.ID(), Algorithm: signer.Algorithm(), Certificate: certificate, CreatedAt: createdAt, Signer: signer}
		return auditLog.Append(ctx, audit.Entry{
			ActorType:  audit.ActorSystem,
			Action:     "agent_ca.created",
			TargetType: "agent_ca",
			TargetID:   agentCA.ID,
			TargetName: "agent CA",
			Result:     audit.ResultSuccess,
			Details:    map[string]any{"algorithm": string(agentCA.Algorithm), "fingerprint": agentCA.Fingerprint()},
		})
	})
	if createError != nil {
		return nil, fmt.Errorf("creating the agent CA: %w", createError)
	}
	return agentCA, nil
}

// selfSignedCA creates the agent CA's certificate: valid from shortly before
// createdAt until 10 years after it, a CA with path length 0 (it signs agent
// certificates, never another CA), usable only for signing certificates.
func selfSignedCA(signer vault.Signer, createdAt time.Time) (*x509.Certificate, error) {
	serialNumber, serialError := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if serialError != nil {
		return nil, fmt.Errorf("creating the agent CA serial number: %w", serialError)
	}
	template := &x509.Certificate{
		SerialNumber:          serialNumber,
		Subject:               pkix.Name{CommonName: "Elohim agent CA " + signer.ID()},
		NotBefore:             createdAt.Add(-clockSkewAllowance),
		NotAfter:              createdAt.AddDate(agentCALifetimeYears, 0, 0),
		IsCA:                  true,
		BasicConstraintsValid: true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	encodedCertificate, createError := x509.CreateCertificate(rand.Reader, template, template, signer.Public(), signer)
	if createError != nil {
		return nil, fmt.Errorf("creating the agent CA certificate: %w", createError)
	}
	certificate, parseError := x509.ParseCertificate(encodedCertificate)
	if parseError != nil {
		return nil, fmt.Errorf("reading back the agent CA certificate: %w", parseError)
	}
	return certificate, nil
}

// LoadOrCreateIdentity returns the hub identity. On first start (no identity
// recorded) it creates an Ed25519 key in keyVault and its record, committed
// together after an audit entry is appended. On later starts it loads the
// recorded key by the algorithm in its record, and stops with an error if
// the key doesn't match the recorded public key or the recorded pin isn't
// that public key's, or if the record names the agent CA's key.
func LoadOrCreateIdentity(ctx context.Context, mainDatabase *sql.DB, keyVault *vault.Vault, auditLog *audit.Log) (*Identity, error) {
	var id, algorithm, pin, createdAt string
	var publicKey []byte
	var isAgentCAKey bool
	// The newest identity is the one in use; only one exists in M1.
	scanError := mainDatabase.QueryRowContext(ctx,
		"SELECT id, algorithm, public_key, pin, created_at, id IN (SELECT id FROM agent_cas) FROM hub_identities ORDER BY created_at DESC LIMIT 1").
		Scan(&id, &algorithm, &publicKey, &pin, &createdAt, &isAgentCAKey)
	if errors.Is(scanError, sql.ErrNoRows) {
		return createIdentity(ctx, mainDatabase, keyVault, auditLog)
	}
	if scanError != nil {
		return nil, fmt.Errorf("reading the hub identity: %w", scanError)
	}
	// The checks below don't notice it if the whole record was changed.
	if isAgentCAKey {
		return nil, fmt.Errorf("loading the hub identity %s: its record names the agent CA's key", id)
	}

	signer, loadError := keyVault.LoadSigner(ctx, id, vault.KeyAlgorithm(algorithm))
	if loadError != nil {
		return nil, fmt.Errorf("loading the hub identity: %w", loadError)
	}
	if matchError := checkSignerMatches(signer, publicKey); matchError != nil {
		return nil, fmt.Errorf("loading the hub identity %s: %w", id, matchError)
	}
	// Agents pin this value, so it's derived again rather than trusted.
	if subtle.ConstantTimeCompare([]byte(pin), []byte(agentprotocol.HubPin(publicKey))) != 1 {
		return nil, fmt.Errorf("loading the hub identity %s: the recorded pin %q isn't its public key's", id, pin)
	}
	created, timeError := time.Parse(timeLayout, createdAt)
	if timeError != nil {
		return nil, fmt.Errorf("loading the hub identity %s: its creation time: %w", id, timeError)
	}
	return &Identity{ID: id, Algorithm: signer.Algorithm(), PublicKey: publicKey, Pin: pin, CreatedAt: created, Signer: signer}, nil
}

func createIdentity(ctx context.Context, mainDatabase *sql.DB, keyVault *vault.Vault, auditLog *audit.Log) (*Identity, error) {
	var identity *Identity
	createError := inTransaction(ctx, mainDatabase, func(transaction *sql.Tx) error {
		signer, signerError := keyVault.CreateSigner(ctx, transaction, creationAlgorithm)
		if signerError != nil {
			return fmt.Errorf("creating the hub identity key: %w", signerError)
		}
		publicKey, encodeError := x509.MarshalPKIXPublicKey(signer.Public())
		if encodeError != nil {
			return fmt.Errorf("encoding the hub identity's public key: %w", encodeError)
		}
		createdAt := time.Now().UTC()
		identity = &Identity{
			ID: signer.ID(), Algorithm: signer.Algorithm(), PublicKey: publicKey, Pin: agentprotocol.HubPin(publicKey), CreatedAt: createdAt, Signer: signer,
		}
		_, insertError := transaction.ExecContext(ctx,
			"INSERT INTO hub_identities (id, algorithm, public_key, pin, created_at) VALUES (?, ?, ?, ?, ?)",
			identity.ID, string(identity.Algorithm), identity.PublicKey, identity.Pin, createdAt.Format(timeLayout))
		if insertError != nil {
			return fmt.Errorf("recording the hub identity: %w", insertError)
		}
		return auditLog.Append(ctx, audit.Entry{
			ActorType:  audit.ActorSystem,
			Action:     "hub_identity.created",
			TargetType: "hub_identity",
			TargetID:   identity.ID,
			TargetName: "hub identity",
			Result:     audit.ResultSuccess,
			Details:    map[string]any{"algorithm": string(identity.Algorithm), "pin": identity.Pin},
		})
	})
	if createError != nil {
		return nil, fmt.Errorf("creating the hub identity: %w", createError)
	}
	return identity, nil
}

// inTransaction runs create in a transaction on mainDatabase and commits it
// only if create succeeds. create appends its audit entry last, so the entry
// is written before anything it describes becomes durable (audit before
// durable): a failure in between over-reports, never under-reports. On any
// failure, nothing create stored remains.
func inTransaction(ctx context.Context, mainDatabase *sql.DB, create func(transaction *sql.Tx) error) error {
	transaction, beginError := mainDatabase.BeginTx(ctx, nil)
	if beginError != nil {
		return fmt.Errorf("starting a transaction: %w", beginError)
	}
	if createError := create(transaction); createError != nil {
		if rollbackError := transaction.Rollback(); rollbackError != nil {
			return errors.Join(createError, fmt.Errorf("rolling back: %w", rollbackError))
		}
		return createError
	}
	// A commit that fails stores nothing: the driver (modernc.org/sqlite's
	// tx.Commit) rolls the transaction back when COMMIT fails.
	// TestCreationThatFailsToCommitLeavesTheEntryAndNoRecord covers it.
	if commitError := transaction.Commit(); commitError != nil {
		return fmt.Errorf("committing: %w", commitError)
	}
	return nil
}

// checkSignerMatches makes sure the vault's key is the one the record
// describes, so a swapped or mismatched key is caught at startup rather than
// when an agent fails to verify a signature.
func checkSignerMatches(signer vault.Signer, recordedPublicKey []byte) error {
	signerPublicKey, encodeError := x509.MarshalPKIXPublicKey(signer.Public())
	if encodeError != nil {
		return fmt.Errorf("encoding the vault key's public key: %w", encodeError)
	}
	if !bytes.Equal(signerPublicKey, recordedPublicKey) {
		return fmt.Errorf("the vault's key %s doesn't match the recorded public key", signer.ID())
	}
	return nil
}

// fingerprintText is the form of the CA fingerprint: "sha256:" and the
// lowercase hex SHA-256 of data. The hub pin is agentprotocol.HubPin.
func fingerprintText(data []byte) string {
	digest := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(digest[:])
}
