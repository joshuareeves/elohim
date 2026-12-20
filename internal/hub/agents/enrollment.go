package agents

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"time"

	"google.golang.org/grpc/status"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/shared/agentprotocol"
)

// agentCertificateLifetime is how long an agent certificate is valid.
const agentCertificateLifetime = 30 * 24 * time.Hour

// enrollmentCallTimeout is how long each of the two enrollment RPCs may
// take.
const enrollmentCallTimeout = 10 * time.Second

// tokenSize is the length of an enrollment token in bytes.
const tokenSize = 32

// allowedAgentKeyAlgorithms are the key algorithms an agent certificate may
// be issued for. Agents generate Ed25519 keys (spec m1/agent-enrollment,
// AC 8); this names what agents may hold, and says nothing about the CA's
// own algorithm (ARCHITECTURE.md §9.6).
var allowedAgentKeyAlgorithms = [...]x509.PublicKeyAlgorithm{x509.Ed25519}

// issueReason is why a certificate was issued, as its audit entry records
// it.
type issueReason string

const (
	// issueReasonEnrollment is a certificate issued for a token.
	issueReasonEnrollment issueReason = "enrollment"
	// issueReasonRenewal is a certificate issued to replace the one the
	// agent presented, within its validity, on a normal connection.
	issueReasonRenewal issueReason = "renewal"
	// issueReasonRenewalAfterExpiry is one issued on a renewal-only
	// connection, to replace a certificate that had expired.
	issueReasonRenewalAfterExpiry issueReason = "renewalAfterExpiry"
)

// refusalReason is the fixed code, in an audit entry, of why an enrollment
// was refused.
type refusalReason string

const (
	// refusalTokenWrong is a token that isn't 32 bytes or whose hash is
	// neither the machine's token's nor that of the token before it.
	refusalTokenWrong refusalReason = "tokenWrong"
	// refusalTokenSuperseded is the token the machine's newest one replaced,
	// presented while the newest is live: the agent hasn't been enrolled
	// again yet. Unlike the others it isn't
	// a rejection: nothing is stored or audited, and the hub keeps dialing.
	refusalTokenSuperseded refusalReason = "tokenSuperseded"
	// refusalTokenUsed is the machine's token, presented after it was used
	// or ended.
	refusalTokenUsed refusalReason = "tokenUsed"
	// refusalTokenExpired is the machine's token, presented after it ran
	// out.
	refusalTokenExpired refusalReason = "tokenExpired"
	// refusalRequestMalformed is a certificate signing request that doesn't
	// parse.
	refusalRequestMalformed refusalReason = "signingRequestMalformed"
	// refusalRequestKeyAlgorithm is a request for a key that isn't Ed25519.
	refusalRequestKeyAlgorithm refusalReason = "signingRequestKeyNotEd25519"
	// refusalRequestSignature is a request whose signature doesn't verify.
	refusalRequestSignature refusalReason = "signingRequestBadSignature"
	// refusalRequestOtherKey is a request for a key other than the one the
	// agent used in the connection.
	refusalRequestOtherKey refusalReason = "signingRequestForAnotherKey"
)

// enroll runs an enrollment on a connection of that kind: it asks the agent
// for its token and certificate signing request, decides, and delivers the
// certificate if one was issued. peerCertificate is what the agent presented
// in this connection's handshake.
//
// The certificate is committed as the machine's current one, and its token
// consumed, before it is sent. If it then doesn't arrive the agent is left
// pending with a used token: the hub redials at once, the agent presents
// that token, is refused, and the machine shows token rejected until it gets
// a new one.
//
// For the same reason an enrollment that has begun is finished when the
// machine gets another address meanwhile: ctx is the hub's, not the attempt's.
// None begins once attemptContext is cancelled, as the new address would wait
// for it.
//
// memory is what the machine's goroutine remembers between attempts.
func (dialer *Dialer) enroll(
	ctx, attemptContext context.Context, client agentprotocol.AgentClient, machine machineFacts, peerCertificate *x509.Certificate,
	memory *machineMemory,
) attemptResult {
	if attemptContext.Err() != nil {
		return attemptFailed
	}
	logger := dialer.logger.With("machine", machine.id)
	beginContext, cancelBegin := context.WithTimeout(ctx, enrollmentCallTimeout)
	defer cancelBegin()
	// The response holds the token: it is never logged or formatted, and
	// neither are the two fields taken from it.
	response, beginError := client.BeginEnrollment(beginContext, &agentprotocol.BeginEnrollmentRequest{})
	if beginError != nil {
		// Only the status code: the status text is the agent's.
		logger.Warn("asking the agent to enroll failed", "code", status.Code(beginError).String())
		return attemptFailed
	}

	encodedCertificate, refusal, decideError := dialer.decideEnrollment(
		ctx, machine, response.GetToken(), response.GetCertificateSigningRequest(), peerCertificate)
	if decideError != nil {
		logger.Error("deciding an enrollment failed", "error", decideError)
		return attemptFailed
	}
	if refusal == refusalTokenSuperseded {
		// Logged when it starts, not at every redial.
		if !memory.supersededLogged {
			logger.Info("the agent still holds the token before the newest: it hasn't been enrolled again yet")
			memory.supersededLogged = true
		}
		return attemptFailed
	}
	memory.supersededLogged = false
	if refusal != "" {
		logger.Warn("enrollment refused", "reason", string(refusal))
		return attemptFailed
	}

	completeContext, cancelComplete := context.WithTimeout(ctx, enrollmentCallTimeout)
	defer cancelComplete()
	_, completeError := client.CompleteEnrollment(completeContext, &agentprotocol.CompleteEnrollmentRequest{Certificate: encodedCertificate})
	if completeError != nil {
		logger.Warn("a certificate was issued but its delivery failed: redialing to see whether the agent holds it",
			"code", status.Code(completeError).String())
		return attemptUndelivered
	}
	logger.Info("agent enrolled")
	return attemptEnrolled
}

// decideEnrollment checks an agent's token and certificate signing request
// against the machine's record and, if both hold, issues its certificate.
// It returns the certificate in DER, or the reason the enrollment was
// refused.
//
// Everything happens in one transaction, with its audit entry appended
// before the commit. Issuing consumes the token and stores the certificate
// as the machine's current one, not yet presented, replacing any earlier
// one and deleting a pending one a renewal left. A refusal ends the token: on a machine that isn't enrolled it is
// stored as rejected, which stops the dialing until a new token is issued;
// on an enrolled machine only the token is spent, and the machine stays as
// it was. An expired token needs neither, except on a machine whose
// certificate was issued and never presented: there every refusal is final,
// or the hub would dial and refuse it forever. A machine is enrolled once
// its agent has presented its current certificate: one that was issued and
// never seen, as after an interrupted enrollment, doesn't count.
//
// A token that the machine's newest one replaced is neither: it returns
// refusalTokenSuperseded and changes nothing.
//
// If the machine has got another address since it was dialed, a refusal is only
// audited and the token stays: whatever answered at the old address may be
// another machine's agent, and the one at the new address still needs it.
//
// presentedToken is a secret: it is hashed and compared here, and goes
// nowhere else.
func (dialer *Dialer) decideEnrollment(
	ctx context.Context, machine machineFacts, presentedToken []byte, encodedSigningRequest []byte, peerCertificate *x509.Certificate,
) (encodedCertificate []byte, refusal refusalReason, decideError error) {
	decideError = database.InTransaction(ctx, dialer.mainDatabase, func(transaction *sql.Tx) error {
		var displayName string
		var hasMoved bool
		var tokenHash, previousTokenHash []byte
		var tokenExpiresAt int64
		var tokenUsedAt sql.NullInt64
		// A write that changes nothing, so the transaction holds the write
		// lock before it reads what it decides from (database.InTransaction).
		scanError := transaction.QueryRowContext(ctx, `
			UPDATE machines SET token_used_at = token_used_at WHERE id = ?
			RETURNING display_name, NOT (address = ? AND port = ?), token_hash, previous_token_hash, token_expires_at, token_used_at`,
			machine.id, machine.address, machine.port).
			Scan(&displayName, &hasMoved, &tokenHash, &previousTokenHash, &tokenExpiresAt, &tokenUsedAt)
		if scanError != nil {
			return fmt.Errorf("reading the machine's token: %w", scanError)
		}
		var replacedSerial sql.NullString
		var replacedFirstPresentedAt sql.NullInt64
		replacedError := transaction.QueryRowContext(ctx,
			"SELECT serial, first_presented_at FROM agent_certificates WHERE machine_id = ? AND role = ?", machine.id, string(roleCurrent)).
			Scan(&replacedSerial, &replacedFirstPresentedAt)
		if replacedError != nil && !errors.Is(replacedError, sql.ErrNoRows) {
			return fmt.Errorf("reading the machine's current certificate: %w", replacedError)
		}
		var replacedPendingSerial sql.NullString
		pendingError := transaction.QueryRowContext(ctx,
			"SELECT serial FROM agent_certificates WHERE machine_id = ? AND role = ?", machine.id, string(rolePending)).
			Scan(&replacedPendingSerial)
		if pendingError != nil && !errors.Is(pendingError, sql.ErrNoRows) {
			return fmt.Errorf("reading the machine's pending certificate: %w", pendingError)
		}

		now := dialer.now()
		// The order is fixed: the token first, and the request only for a
		// peer that holds the token.
		refusal = checkToken(presentedToken, tokenHash, previousTokenHash, tokenUsedAt.Valid, time.UnixMilli(tokenExpiresAt), now)
		if refusal == refusalTokenSuperseded {
			return nil
		}
		var publicKey crypto.PublicKey
		if refusal == "" {
			publicKey, refusal = checkSigningRequest(encodedSigningRequest, peerCertificate)
		}
		if refusal != "" {
			standing := machineStanding{
				enrolled:           replacedFirstPresentedAt.Valid,
				awaitsConfirmation: replacedSerial.Valid && !replacedFirstPresentedAt.Valid,
			}
			if !hasMoved {
				if endError := endToken(ctx, transaction, machine.id, standing, refusal, now); endError != nil {
					return endError
				}
			}
			return dialer.auditLog.Append(ctx, audit.Entry{
				ActorType:  audit.ActorSystem,
				Action:     "machine.enrollment_failed",
				TargetType: "machine",
				TargetID:   machine.id,
				TargetName: displayName,
				Result:     audit.ResultFailure,
				Details: map[string]any{
					"reason": string(refusal), "fingerprint": fingerprint(peerCertificate.Raw),
					"address": machine.address, "port": machine.port,
				},
			})
		}

		certificate, issueError := dialer.issueCertificate(machine.id, publicKey, now)
		if issueError != nil {
			return issueError
		}
		if storeError := dialer.storeIssued(ctx, transaction, machine.id, certificate, now); storeError != nil {
			return storeError
		}
		details := map[string]any{
			"serial": serialText(certificate), "expiresAt": certificate.NotAfter.UnixMilli(), "reason": string(issueReasonEnrollment),
			"fingerprint": fingerprint(certificate.Raw), "agentCaId": dialer.agentCA.ID,
		}
		if replacedSerial.Valid {
			details["replacedSerial"] = replacedSerial.String
		}
		if replacedPendingSerial.Valid {
			details["replacedPendingSerial"] = replacedPendingSerial.String
		}
		encodedCertificate = certificate.Raw
		return dialer.auditLog.Append(ctx, audit.Entry{
			ActorType:  audit.ActorSystem,
			Action:     "agent_certificate.issued",
			TargetType: "machine",
			TargetID:   machine.id,
			TargetName: displayName,
			Result:     audit.ResultSuccess,
			Details:    details,
		})
	})
	if decideError != nil {
		return nil, "", fmt.Errorf("enrolling machine %s: %w", machine.id, decideError)
	}
	return encodedCertificate, refusal, nil
}

// checkToken judges the token an agent presented against the machine's
// record, in the order wrong, used, expired. Only the hash of the right
// token gets as far as the second question, so nothing about the stored
// token's state is revealed to a peer that doesn't hold it.
//
// A token whose hash is previousHash, the hash of the token the newest one
// replaced (nil if there was none), is superseded rather than wrong, but
// only while the newest token is live: once that has expired, waiting for
// the agent to be enrolled with it is over, and the answer is refused as
// expired like any other. Both hashes are compared in constant time, and
// both always.
func checkToken(presentedToken, storedHash, previousHash []byte, used bool, expiresAt time.Time, now time.Time) refusalReason {
	if len(presentedToken) != tokenSize {
		return refusalTokenWrong
	}
	presentedHash := sha256.Sum256(presentedToken)
	isCurrent := subtle.ConstantTimeCompare(presentedHash[:], storedHash) == 1
	// A machine with no previous token has a nil hash, which no SHA-256
	// equals: ConstantTimeCompare is 0 for slices of different lengths.
	isPrevious := subtle.ConstantTimeCompare(presentedHash[:], previousHash) == 1
	if !isCurrent {
		if !isPrevious {
			return refusalTokenWrong
		}
		if !now.Before(expiresAt) {
			return refusalTokenExpired
		}
		return refusalTokenSuperseded
	}
	if used {
		return refusalTokenUsed
	}
	if !now.Before(expiresAt) {
		return refusalTokenExpired
	}
	return ""
}

// checkSigningRequest judges an enrolling agent's certificate signing
// request and returns the public key to certify. The request must be well
// formed (parseSigningRequest), and its key must be the one the agent proved
// it holds in this connection's handshake (peerCertificate's). Nothing else
// in the request is used.
func checkSigningRequest(encodedSigningRequest []byte, peerCertificate *x509.Certificate) (crypto.PublicKey, refusalReason) {
	signingRequest, refusal := parseSigningRequest(encodedSigningRequest)
	if refusal != "" {
		return nil, refusal
	}
	if !bytes.Equal(signingRequest.RawSubjectPublicKeyInfo, peerCertificate.RawSubjectPublicKeyInfo) {
		return nil, refusalRequestOtherKey
	}
	return signingRequest.PublicKey, ""
}

// parseSigningRequest returns an agent's certificate signing request if it
// parses, is for an allowed key algorithm and carries a valid signature by
// its own key, and otherwise which of those it failed. Which key it may be
// for is the caller's to decide: enrollment and renewal differ.
func parseSigningRequest(encodedSigningRequest []byte) (*x509.CertificateRequest, refusalReason) {
	signingRequest, parseError := x509.ParseCertificateRequest(encodedSigningRequest)
	if parseError != nil {
		return nil, refusalRequestMalformed
	}
	algorithmAllowed := false
	for _, allowedAlgorithm := range allowedAgentKeyAlgorithms {
		if signingRequest.PublicKeyAlgorithm == allowedAlgorithm {
			algorithmAllowed = true
		}
	}
	if !algorithmAllowed {
		return nil, refusalRequestKeyAlgorithm
	}
	if signatureError := signingRequest.CheckSignature(); signatureError != nil {
		return nil, refusalRequestSignature
	}
	return signingRequest, ""
}

// machineStanding is what the machine's current certificate says about it
// when an enrollment is refused.
type machineStanding struct {
	// enrolled: its agent has presented its current certificate.
	enrolled bool
	// awaitsConfirmation: it was issued a certificate no agent has
	// presented.
	awaitsConfirmation bool
}

// endToken makes a refused token unusable. A machine that isn't enrolled
// gets the rejection stored, which stops the dialing; an enrolled one only
// has the token marked spent, so it is still dialed and nothing else about
// it changes. An expired token is already unusable, and needs nothing,
// unless the machine awaits confirmation: it is dialed whatever its token's
// expiry, so only a stored rejection stops the hub from refusing it again
// at every redial.
func endToken(ctx context.Context, transaction *sql.Tx, machineID string, standing machineStanding, refusal refusalReason, now time.Time) error {
	if refusal == refusalTokenExpired && !standing.awaitsConfirmation {
		return nil
	}
	statement := "UPDATE machines SET token_rejected_at = ? WHERE id = ?"
	if standing.enrolled {
		statement = "UPDATE machines SET token_used_at = ? WHERE id = ? AND token_used_at IS NULL"
	}
	if _, updateError := transaction.ExecContext(ctx, statement, now.UnixMilli(), machineID); updateError != nil {
		return fmt.Errorf("ending the refused token: %w", updateError)
	}
	return nil
}

// issueCertificate signs an agent certificate for publicKey with the agent
// CA: valid from now for 30 days, naming the machine as its subject and as
// its only URI, for server authentication, and not a CA. Only the key comes
// from the agent. The caller audits it.
func (dialer *Dialer) issueCertificate(machineID string, publicKey crypto.PublicKey, now time.Time) (*x509.Certificate, error) {
	serialNumber, serialError := newSerialNumber()
	if serialError != nil {
		return nil, fmt.Errorf("creating the certificate's serial number: %w", serialError)
	}
	template := &x509.Certificate{
		SerialNumber:          serialNumber,
		Subject:               pkix.Name{CommonName: machineID},
		URIs:                  []*url.URL{machineName(machineID)},
		NotBefore:             now,
		NotAfter:              now.Add(agentCertificateLifetime),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	encodedCertificate, createError := x509.CreateCertificate(rand.Reader, template, dialer.agentCA.Certificate, publicKey, dialer.agentCA.Signer)
	if createError != nil {
		return nil, fmt.Errorf("signing the agent certificate: %w", createError)
	}
	certificate, parseError := x509.ParseCertificate(encodedCertificate)
	if parseError != nil {
		return nil, fmt.Errorf("reading back the agent certificate: %w", parseError)
	}
	return certificate, nil
}

// storeIssued consumes the machine's token and makes certificate its current
// one, not yet presented, in transaction. The token is consumed only if it is still unused, and
// the enrollment fails otherwise. A pending certificate is deleted: it was
// issued to replace the certificate this enrollment replaces.
func (dialer *Dialer) storeIssued(ctx context.Context, transaction *sql.Tx, machineID string, certificate *x509.Certificate, now time.Time) error {
	consumed, consumeError := transaction.ExecContext(ctx,
		"UPDATE machines SET token_used_at = ? WHERE id = ? AND token_used_at IS NULL", now.UnixMilli(), machineID)
	if consumeError != nil {
		return fmt.Errorf("consuming the token: %w", consumeError)
	}
	consumedRows, countError := consumed.RowsAffected()
	if countError != nil {
		return fmt.Errorf("consuming the token: %w", countError)
	}
	if consumedRows != 1 {
		return errors.New("consuming the token: it was already used")
	}
	_, deleteError := transaction.ExecContext(ctx,
		"DELETE FROM agent_certificates WHERE machine_id = ? AND role = ?", machineID, string(rolePending))
	if deleteError != nil {
		return fmt.Errorf("deleting the pending certificate: %w", deleteError)
	}
	return dialer.storeCertificate(ctx, transaction, machineID, roleCurrent, certificate)
}

// storeCertificate stores certificate as the machine's certificate of role,
// not yet presented, in transaction, replacing the one that had the role.
func (dialer *Dialer) storeCertificate(
	ctx context.Context, transaction *sql.Tx, machineID string, role certificateRole, certificate *x509.Certificate,
) error {
	_, storeError := transaction.ExecContext(ctx, `
		INSERT INTO agent_certificates (machine_id, role, certificate, fingerprint, serial, not_before, not_after, agent_ca_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (machine_id, role) DO UPDATE SET
			certificate = excluded.certificate, fingerprint = excluded.fingerprint, serial = excluded.serial,
			not_before = excluded.not_before, not_after = excluded.not_after, agent_ca_id = excluded.agent_ca_id,
			first_presented_at = NULL`,
		machineID, string(role), certificate.Raw, fingerprint(certificate.Raw), serialText(certificate),
		certificate.NotBefore.UnixMilli(), certificate.NotAfter.UnixMilli(), dialer.agentCA.ID)
	if storeError != nil {
		return fmt.Errorf("storing the certificate: %w", storeError)
	}
	return nil
}

// serialText is a certificate's serial number in lower-case hex, as the
// certificate table and audit entries hold it.
func serialText(certificate *x509.Certificate) string {
	return certificate.SerialNumber.Text(16)
}
