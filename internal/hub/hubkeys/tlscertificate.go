package hubkeys

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net/netip"
	"regexp"
	"strings"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/vault"
)

// tlsCertificateLifetime is how long a TLS certificate is valid. Apple's
// systems reject one that is valid for more than 825 days.
const tlsCertificateLifetime = 730 * 24 * time.Hour

// tlsCertificateRenewalWindow is how long before its end a TLS certificate is
// replaced.
const tlsCertificateRenewalWindow = 30 * 24 * time.Hour

// maximumHostNameLength is DNS's limit for a whole name.
const maximumHostNameLength = 253

// hostNamePattern is what a certificate can hold as a DNS name: labels of
// letters, digits, '-' and '_' (which machines do have in their names),
// separated by dots.
var hostNamePattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]{0,62}(\.[A-Za-z0-9_][A-Za-z0-9_-]{0,62})*$`)

// tlsCertificateAction is the audit action of storing a TLS certificate.
type tlsCertificateAction string

const (
	// tlsCertificateKept stores and audits nothing.
	tlsCertificateKept     tlsCertificateAction = ""
	tlsCertificateCreated  tlsCertificateAction = "tls_certificate.created"
	tlsCertificateReplaced tlsCertificateAction = "tls_certificate.replaced"
	tlsCertificateReset    tlsCertificateAction = "tls_certificate.reset"
)

// TLSCertificateReason says in the audit log why a certificate was replaced.
type TLSCertificateReason string

const (
	// TLSKeyUnusable means the private key is missing, can't be loaded or isn't
	// one for a TLS certificate.
	TLSKeyUnusable TLSCertificateReason = "key_unusable"
	// TLSCertificateUnusable means the certificate doesn't parse, isn't its
	// key's or isn't validly signed.
	TLSCertificateUnusable TLSCertificateReason = "certificate_unusable"
	// TLSCertificateExpired means it has run out.
	TLSCertificateExpired TLSCertificateReason = "expired"
	// TLSCertificateExpiring means it has 30 days or less left.
	TLSCertificateExpiring TLSCertificateReason = "expiring"
	// TLSCertificateRequested means the administrator asked for it.
	TLSCertificateRequested TLSCertificateReason = "requested"
)

// TLSCertificate is the self-signed certificate the hub serves HTTPS with. It
// has nothing to do with the hub identity: agents never see it.
type TLSCertificate struct {
	KeyID       string
	Algorithm   vault.KeyAlgorithm
	Certificate *x509.Certificate
	// Signer signs with the certificate's private key, which stays in the
	// vault.
	Signer vault.Signer
}

// Fingerprint is the SHA-256 of the certificate the way browsers show it, in
// uppercase hex with colons, for comparing the two by eye. Every place that
// shows or records the fingerprint takes it from here.
func (certificate *TLSCertificate) Fingerprint() string {
	return tlsFingerprint(certificate.Certificate)
}

func tlsFingerprint(certificate *x509.Certificate) string {
	digest := sha256.Sum256(certificate.Raw)
	return strings.ReplaceAll(fmt.Sprintf("% X", digest[:]), " ", ":")
}

// ReplacementDue reports whether the certificate has to be replaced because
// of its age, from 30 days before its end, and why. Ask it about the
// certificate in use while the hub runs, and call Renew when it is due.
func (certificate *TLSCertificate) ReplacementDue(now time.Time) (TLSCertificateReason, bool) {
	if now.After(certificate.Certificate.NotAfter) {
		return TLSCertificateExpired, true
	}
	if certificate.Certificate.NotAfter.Sub(now) <= tlsCertificateRenewalWindow {
		return TLSCertificateExpiring, true
	}
	return "", false
}

// TLSCertificateStore keeps the hub's one current TLS certificate: its record
// in the main database, its private key in the vault. All fields are
// required. It's safe for concurrent use, also by several processes on the
// same database.
type TLSCertificateStore struct {
	MainDatabase *sql.DB
	KeyVault     *vault.Vault
	AuditLog     *audit.Log
	// HostName gives the machine's host name (os.Hostname), which new
	// certificates are for, beside localhost.
	HostName func() (string, error)
	Now      func() time.Time
	Logger   *slog.Logger
}

// unusableTLSCertificateError says why the recorded certificate can't be
// used, whatever the date is.
type unusableTLSCertificateError struct {
	reason TLSCertificateReason
	cause  error
}

func (certificateError *unusableTLSCertificateError) Error() string {
	return certificateError.cause.Error()
}

// LoadOrCreate returns the certificate to serve with; call it once, at the
// hub's start, and Renew while the hub runs. It makes one if there is none,
// and replaces one that can't be used or has 30 days or less left, logging a
// warning that says why.
//
// Only what is known to be wrong with the certificate or its key costs it: a
// database error, a master key that doesn't fit and a stopped ctx are
// returned as errors and leave everything as it was. If replacing fails, a
// certificate that is only too old is returned all the same, with an error in
// the log; without a usable one the failure is returned.
func (store *TLSCertificateStore) LoadOrCreate(ctx context.Context) (*TLSCertificate, error) {
	var certificate *TLSCertificate
	// It only reads, so a start with a good certificate waits for no lock.
	loadError := database.InTransaction(ctx, store.MainDatabase, func(transaction *sql.Tx) error {
		var storedError error
		certificate, storedError = store.load(ctx, transaction)
		return storedError
	})
	now := store.Now()
	action, _, judgeError := judgeTLSCertificate(certificate, loadError, now)
	if judgeError != nil {
		return nil, judgeError
	}
	if action != tlsCertificateKept {
		renewed, renewError := store.Renew(ctx)
		switch {
		case renewError == nil:
			certificate = renewed
		case ctx.Err() != nil || loadError != nil:
			// The hub was asked to stop, or has nothing to serve with.
			return nil, renewError
		default:
			store.Logger.Error("replacing the TLS certificate failed; going on with the old one", "error", renewError)
		}
	}
	if now.Before(certificate.Certificate.NotBefore) {
		store.Logger.Warn("the TLS certificate isn't valid yet; using it all the same, since the usual cause is a clock that is behind",
			"valid_from", certificate.Certificate.NotBefore, "hub_time", now.UTC())
	}
	return certificate, nil
}

// Renew is how the hub replaces its certificate by itself: call it when the
// one in use is due (ReplacementDue), and serve with what it returns. For a
// replacement that must happen whatever is stored, use Reset instead.
//
// It judges the stored certificate, not the one in use. If that is another
// one, usable and with more than 30 days left, from a Reset by another
// process, Renew changes nothing and returns it, so a fingerprint that was
// shown to someone isn't skipped. Otherwise it makes a new one and logs a
// warning that says why. Judging and replacing are one transaction that
// begins with a write, so no other process can store one in between. If it
// fails, everything stored stays as it was.
func (store *TLSCertificateStore) Renew(ctx context.Context) (*TLSCertificate, error) {
	var current *TLSCertificate
	renewError := database.InTransaction(ctx, store.MainDatabase, func(transaction *sql.Tx) error {
		// Changes nothing, but takes the write lock, also without a row.
		if _, lockError := transaction.ExecContext(ctx, "UPDATE tls_certificates SET id = id"); lockError != nil {
			return fmt.Errorf("locking its record: %w", lockError)
		}
		stored, loadError := store.load(ctx, transaction)
		action, reason, judgeError := judgeTLSCertificate(stored, loadError, store.Now())
		if judgeError != nil {
			return judgeError
		}
		if action == tlsCertificateKept {
			current = stored
			return nil
		}
		if action == tlsCertificateReplaced {
			if loadError != nil {
				store.Logger.Warn("the TLS certificate can't be used; making a new one", "reason", string(reason), "error", loadError)
			} else {
				store.Logger.Warn("the TLS certificate has run out or soon will; making a new one",
					"reason", string(reason), "expires_at", stored.Certificate.NotAfter)
			}
		}
		var replaceError error
		current, replaceError = store.replace(ctx, transaction, action, reason)
		return replaceError
	})
	if renewError != nil {
		return nil, fmt.Errorf("renewing the TLS certificate: %w", renewError)
	}
	return current, nil
}

// Reset replaces the stored key and certificate whatever they are, also a
// good one or one another process has just stored. It's for an administrator
// who asks for it, e.g. because the key may have leaked; the hub itself uses
// LoadOrCreate and Renew. A hub that is running goes on with the certificate
// it has loaded until its next start or Renew. If Reset fails, everything
// stored stays as it was.
func (store *TLSCertificateStore) Reset(ctx context.Context) (*TLSCertificate, error) {
	var replacement *TLSCertificate
	resetError := database.InTransaction(ctx, store.MainDatabase, func(transaction *sql.Tx) error {
		var replaceError error
		replacement, replaceError = store.replace(ctx, transaction, tlsCertificateReset, TLSCertificateRequested)
		return replaceError
	})
	if resetError != nil {
		return nil, fmt.Errorf("resetting the TLS certificate: %w", resetError)
	}
	return replacement, nil
}

// judgeTLSCertificate says what the hub has to do about its certificate,
// given what load returned: keep it, create one or replace it, and why. An
// error that says nothing about the certificate is returned.
func judgeTLSCertificate(certificate *TLSCertificate, loadError error, now time.Time) (tlsCertificateAction, TLSCertificateReason, error) {
	if errors.Is(loadError, sql.ErrNoRows) {
		return tlsCertificateCreated, "", nil
	}
	if unusableError, isUnusable := errors.AsType[*unusableTLSCertificateError](loadError); isUnusable {
		return tlsCertificateReplaced, unusableError.reason, nil
	}
	if loadError != nil {
		return tlsCertificateKept, "", fmt.Errorf("loading the TLS certificate: %w", loadError)
	}
	if reason, isDue := certificate.ReplacementDue(now); isDue {
		return tlsCertificateReplaced, reason, nil
	}
	return tlsCertificateKept, "", nil
}

// load reads the recorded certificate and its key, both in transaction, so
// that they belong together. The error wraps sql.ErrNoRows if none is
// recorded and is an unusableTLSCertificateError if what is recorded can't be
// used. The dates aren't checked.
func (store *TLSCertificateStore) load(ctx context.Context, transaction *sql.Tx) (*TLSCertificate, error) {
	var keyID, algorithm string
	var encodedCertificate []byte
	scanError := transaction.QueryRowContext(ctx, "SELECT key_id, algorithm, certificate FROM tls_certificates").
		Scan(&keyID, &algorithm, &encodedCertificate)
	if scanError != nil {
		return nil, fmt.Errorf("reading its record: %w", scanError)
	}
	if algorithm != string(vault.P256) {
		return nil, &unusableTLSCertificateError{reason: TLSKeyUnusable, cause: fmt.Errorf("its algorithm is %q, not %s", algorithm, vault.P256)}
	}
	belongsToAnother, ownerError := isAnotherRecordsKey(ctx, transaction, keyID)
	if ownerError != nil {
		return nil, ownerError
	}
	if belongsToAnother {
		return nil, &unusableTLSCertificateError{
			reason: TLSKeyUnusable, cause: fmt.Errorf("its key %s belongs to the agent CA or the hub identity", keyID),
		}
	}
	signer, signerError := store.KeyVault.LoadSignerInTransaction(ctx, transaction, keyID, vault.P256)
	if errors.Is(signerError, vault.ErrUnusable) {
		return nil, &unusableTLSCertificateError{reason: TLSKeyUnusable, cause: signerError}
	}
	if signerError != nil {
		return nil, signerError
	}
	certificate, parseError := x509.ParseCertificate(encodedCertificate)
	if parseError != nil {
		return nil, &unusableTLSCertificateError{reason: TLSCertificateUnusable, cause: parseError}
	}
	if matchError := checkSignerMatches(signer, certificate.RawSubjectPublicKeyInfo); matchError != nil {
		return nil, &unusableTLSCertificateError{reason: TLSCertificateUnusable, cause: matchError}
	}
	// Not CheckSignatureFrom, which refuses every signer that isn't a CA.
	signatureError := certificate.CheckSignature(certificate.SignatureAlgorithm, certificate.RawTBSCertificate, certificate.Signature)
	if signatureError != nil {
		return nil, &unusableTLSCertificateError{
			reason: TLSCertificateUnusable, cause: fmt.Errorf("its self-signature doesn't verify: %w", signatureError),
		}
	}
	return &TLSCertificate{KeyID: keyID, Algorithm: signer.Algorithm(), Certificate: certificate, Signer: signer}, nil
}

// isAnotherRecordsKey reports whether keyID is the key of the agent CA or the
// hub identity, which a damaged record of the TLS certificate may name. The
// hub must neither serve with such a key nor delete it: every agent depends
// on it. A new table with keys of its own belongs in here.
func isAnotherRecordsKey(ctx context.Context, transaction *sql.Tx, keyID string) (bool, error) {
	var belongsToAnother bool
	scanError := transaction.QueryRowContext(ctx,
		"SELECT EXISTS (SELECT 1 FROM agent_cas WHERE id = ?1) OR EXISTS (SELECT 1 FROM hub_identities WHERE id = ?1)", keyID).
		Scan(&belongsToAnother)
	if scanError != nil {
		return false, fmt.Errorf("checking what else uses its key: %w", scanError)
	}
	return belongsToAnother, nil
}

// replace makes a new key and certificate and stores them in transaction in
// place of the recorded ones, whose key it deletes. The audit entry comes
// last, so that it's written before the caller's transaction commits. reason
// is empty for tlsCertificateCreated.
func (store *TLSCertificateStore) replace(
	ctx context.Context, transaction *sql.Tx, action tlsCertificateAction, reason TLSCertificateReason,
) (*TLSCertificate, error) {
	previousFingerprint, removeError := store.removeRecorded(ctx, transaction)
	if removeError != nil {
		return nil, removeError
	}
	signer, signerError := store.KeyVault.CreateSigner(ctx, transaction, vault.P256)
	if signerError != nil {
		return nil, fmt.Errorf("creating its key: %w", signerError)
	}
	certificate, certificateError := selfSignedTLSCertificate(signer, store.certificateNames(), store.Now())
	if certificateError != nil {
		return nil, certificateError
	}
	_, insertError := transaction.ExecContext(ctx,
		"INSERT INTO tls_certificates (id, key_id, algorithm, certificate) VALUES (1, ?, ?, ?)",
		signer.ID(), string(signer.Algorithm()), certificate.Raw)
	if insertError != nil {
		return nil, fmt.Errorf("recording it: %w", insertError)
	}
	replacement := &TLSCertificate{KeyID: signer.ID(), Algorithm: signer.Algorithm(), Certificate: certificate, Signer: signer}
	details := map[string]any{
		"algorithm": string(replacement.Algorithm), "fingerprint": replacement.Fingerprint(), "expiresAt": certificate.NotAfter.UnixMilli(),
	}
	if reason != "" {
		details["reason"] = string(reason)
	}
	if previousFingerprint != "" {
		details["previousFingerprint"] = previousFingerprint
	}
	auditError := store.AuditLog.Append(ctx, audit.Entry{
		ActorType:  audit.ActorSystem,
		Action:     string(action),
		TargetType: "tls_certificate",
		TargetID:   replacement.KeyID,
		TargetName: "TLS certificate",
		Result:     audit.ResultSuccess,
		Details:    details,
	})
	if auditError != nil {
		return nil, auditError
	}
	return replacement, nil
}

// removeRecorded deletes the recorded certificate, if any, and its private
// key, and returns its fingerprint, or "" if it can't be read. It begins with
// the write, so that two processes replacing at once wait for each other.
func (store *TLSCertificateStore) removeRecorded(ctx context.Context, transaction *sql.Tx) (string, error) {
	var keyID string
	var encodedCertificate []byte
	deleteError := transaction.QueryRowContext(ctx, "DELETE FROM tls_certificates RETURNING key_id, certificate").Scan(&keyID, &encodedCertificate)
	if errors.Is(deleteError, sql.ErrNoRows) {
		return "", nil
	}
	if deleteError != nil {
		return "", fmt.Errorf("removing the previous record: %w", deleteError)
	}
	belongsToAnother, ownerError := isAnotherRecordsKey(ctx, transaction, keyID)
	if ownerError != nil {
		return "", ownerError
	}
	if !belongsToAnother {
		if deleteKeyError := store.KeyVault.DeleteSigner(ctx, transaction, keyID); deleteKeyError != nil {
			return "", deleteKeyError
		}
	}
	previous, parseError := x509.ParseCertificate(encodedCertificate)
	if parseError != nil {
		// Not a failure: that it doesn't parse may be why it's replaced.
		return "", nil
	}
	return tlsFingerprint(previous), nil
}

// certificateNames are the DNS names of a new certificate: localhost and the
// machine's host name, which is left out, with a warning, if there's none or
// a certificate can't hold it as a DNS name.
func (store *TLSCertificateStore) certificateNames() []string {
	hostName, hostNameError := store.HostName()
	if hostNameError != nil {
		store.Logger.Warn("the machine's host name can't be read; the TLS certificate is for localhost only", "error", hostNameError)
		return []string{"localhost"}
	}
	_, addressError := netip.ParseAddr(hostName)
	isAddress := addressError == nil
	if isAddress || len(hostName) > maximumHostNameLength || !hostNamePattern.MatchString(hostName) {
		store.Logger.Warn("the machine's host name can't stand in a certificate; the TLS certificate is for localhost only", "host_name", hostName)
		return []string{"localhost"}
	}
	if strings.EqualFold(hostName, "localhost") {
		return []string{"localhost"}
	}
	return []string{"localhost", hostName}
}

// selfSignedTLSCertificate creates a certificate for names, valid from
// shortly before now, that can identify a server and nothing else: it can't
// sign other certificates, so a browser told to trust it trusts only this.
func selfSignedTLSCertificate(signer vault.Signer, names []string, now time.Time) (*x509.Certificate, error) {
	serialNumber, serialError := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if serialError != nil {
		return nil, fmt.Errorf("creating its serial number: %w", serialError)
	}
	validFrom := now.UTC().Add(-clockSkewAllowance)
	template := &x509.Certificate{
		SerialNumber:          serialNumber,
		Subject:               pkix.Name{CommonName: "Elohim TLS certificate " + signer.ID()},
		DNSNames:              names,
		NotBefore:             validFrom,
		NotAfter:              validFrom.Add(tlsCertificateLifetime),
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	encodedCertificate, createError := x509.CreateCertificate(rand.Reader, template, template, signer.Public(), signer)
	if createError != nil {
		return nil, fmt.Errorf("signing it: %w", createError)
	}
	certificate, parseError := x509.ParseCertificate(encodedCertificate)
	if parseError != nil {
		return nil, fmt.Errorf("reading it back: %w", parseError)
	}
	return certificate, nil
}
