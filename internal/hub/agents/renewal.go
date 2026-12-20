package agents

import (
	"bytes"
	"context"
	"crypto/x509"
	"database/sql"
	"fmt"
	"log/slog"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/status"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/shared/agentprotocol"
)

const (
	// renewalCallTimeout is how long each of the two renewal RPCs may take.
	renewalCallTimeout = 10 * time.Second
	// A certificate's renewal is due once renewalDueNumerator parts in
	// renewalDueDenominator of its lifetime have passed: two-thirds.
	renewalDueNumerator   = 2
	renewalDueDenominator = 3
)

// renewalFailureReason is the fixed code, in an audit entry and the log, of
// why a renewal failed. A signing request's faults have the codes they have
// in an enrollment (refusalRequestMalformed and the two after it).
type renewalFailureReason string

const (
	// renewalBeginFailed: the agent didn't answer BeginRenewal with a
	// signing request.
	renewalBeginFailed renewalFailureReason = "beginFailed"
	// renewalKeyAlreadyCertified: the signing request is for the key of a
	// certificate the hub holds for the machine. Every renewal needs a new
	// key.
	renewalKeyAlreadyCertified renewalFailureReason = "keyAlreadyCertified"
	// renewalIssuingFailed: the hub couldn't sign, store or audit the
	// certificate, so there is none.
	renewalIssuingFailed renewalFailureReason = "issuingFailed"
	// renewalDeliveryFailed: the certificate was issued and stored as
	// pending, and CompleteRenewal failed. The agent may hold it or not.
	renewalDeliveryFailed renewalFailureReason = "deliveryFailed"
)

// renewalMemory is what a machine's goroutine remembers about renewals from
// one connection to the next. A promotion, the agent presenting a renewed
// certificate, clears it.
type renewalMemory struct {
	// backoff is the wait the last renewal put before the next one: from
	// one second doubling to a minute. Zero when no renewal is waiting for
	// its promotion.
	backoff time.Duration
	// nextRenewalAt is when, by the hub's clock, the next renewal may begin:
	// the backoff after the moment the last one ended. Every renewal sets
	// it, delivered or not, so an agent that never presents what it was
	// sent isn't issued certificates without pause.
	nextRenewalAt time.Time
	// lastAuditedFailure is the reason of the last failed renewal that was
	// audited: one entry is written when renewals start to fail and another
	// only when the reason changes. A delivered renewal clears it.
	lastAuditedFailure renewalFailureReason
}

// renewalDueAt returns when certificate's renewal is due: at two-thirds of
// its lifetime.
func renewalDueAt(certificate *x509.Certificate) time.Time {
	lifetime := certificate.NotAfter.Sub(certificate.NotBefore)
	// Divided first: twice a long lifetime could overflow.
	return certificate.NotBefore.Add(lifetime / renewalDueDenominator * renewalDueNumerator)
}

// renewalTurn returns when the next renewal of certificate may begin: when
// it is due, or when the wait after the last renewal ends, whichever is
// later.
func renewalTurn(certificate *x509.Certificate, memory *renewalMemory) time.Time {
	dueAt := renewalDueAt(certificate)
	if memory.nextRenewalAt.After(dueAt) {
		return memory.nextRenewalAt
	}
	return dueAt
}

// renew has the agent renew its certificate on this connection: it asks for
// a signing request for a new key, issues the certificate as the machine's
// pending one, and delivers it. certificateSent says CompleteRenewal was
// called, whatever its result: the caller must then close the connection
// and redial at once, never renew on it again, so the agent shows which
// certificate it holds before another is issued over the pending one.
//
// presentedCertificate is what the agent presented in this connection's
// handshake, the machine's current certificate, and reason says whether it
// had expired. The pending certificate and its audit entry are committed
// before it is sent. A failure is logged, audited once per reason, and
// changes nothing else: the agent keeps its certificate and the hub keeps
// accepting it. Every call pushes the next renewal back by the renewal
// backoff, which only a promotion ends. The backoff runs from when the call
// ends, not from when it begins: after a delivery that timed out, the agent
// gets a real pause before the next BeginRenewal replaces its renewal key.
func (dialer *Dialer) renew(
	ctx context.Context, client agentprotocol.AgentClient, machine machineFacts, presentedCertificate *x509.Certificate,
	reason issueReason, memory *renewalMemory, logger *slog.Logger,
) (certificateSent bool) {
	memory.backoff = min(max(2*memory.backoff, initialBackoff), maximumBackoff)
	defer func() { memory.nextRenewalAt = dialer.now().Add(jittered(memory.backoff)) }()
	fail := func(failure renewalFailureReason, logFields ...any) {
		if ctx.Err() != nil {
			// The hub is stopping: that isn't the renewal failing.
			return
		}
		logger.Warn("renewing the agent's certificate failed", append([]any{"reason", string(failure)}, logFields...)...)
		dialer.auditRenewalFailure(ctx, machine, presentedCertificate, failure, memory, logger)
	}

	beginContext, cancelBegin := context.WithTimeout(ctx, dialer.renewalCallTimeout)
	defer cancelBegin()
	response, beginError := client.BeginRenewal(beginContext, &agentprotocol.BeginRenewalRequest{})
	if beginError != nil {
		// Only the status code: the status text is the agent's.
		fail(renewalBeginFailed, "code", status.Code(beginError).String())
		return false
	}
	signingRequest, refusal := parseSigningRequest(response.GetCertificateSigningRequest())
	if refusal != "" {
		fail(renewalFailureReason(refusal))
		return false
	}
	encodedCertificate, isKeyCertified, issueError := dialer.issueRenewal(ctx, machine, presentedCertificate, signingRequest, reason)
	if issueError != nil {
		fail(renewalIssuingFailed, "error", issueError)
		return false
	}
	if isKeyCertified {
		fail(renewalKeyAlreadyCertified)
		return false
	}

	completeContext, cancelComplete := context.WithTimeout(ctx, dialer.renewalCallTimeout)
	defer cancelComplete()
	_, completeError := client.CompleteRenewal(completeContext, &agentprotocol.CompleteRenewalRequest{Certificate: encodedCertificate})
	if completeError != nil {
		fail(renewalDeliveryFailed, "code", status.Code(completeError).String())
		return true
	}
	memory.lastAuditedFailure = ""
	logger.Info("the agent took its renewed certificate", "reason", string(reason))
	return true
}

// auditRenewalFailure writes the audit entry of a failed renewal, unless
// the last one audited for the machine had the same reason. The entry holds
// nothing from the agent but the fingerprint of the certificate it
// presented.
func (dialer *Dialer) auditRenewalFailure(
	ctx context.Context, machine machineFacts, presentedCertificate *x509.Certificate, failure renewalFailureReason,
	memory *renewalMemory, logger *slog.Logger,
) {
	if failure == memory.lastAuditedFailure {
		return
	}
	appendError := dialer.auditLog.Append(ctx, audit.Entry{
		ActorType:  audit.ActorSystem,
		Action:     "machine.renewal_failed",
		TargetType: "machine",
		TargetID:   machine.id,
		TargetName: machine.displayName,
		Result:     audit.ResultFailure,
		Details: map[string]any{
			"reason": string(failure), "fingerprint": fingerprint(presentedCertificate.Raw), "address": machine.address, "port": machine.port,
		},
	})
	if appendError != nil {
		// Not remembered, so the next failure audits it.
		logger.Error("auditing a failed renewal failed", "error", appendError)
		return
	}
	memory.lastAuditedFailure = failure
}

// issueRenewal issues the machine a certificate for the key of
// signingRequest, which parseSigningRequest accepted, and stores it as the
// machine's pending certificate, not yet presented, replacing a pending one
// that was never presented. It returns the certificate in DER.
//
// The key must be new: isKeyCertified is true, and nothing is issued, when
// it is the key of a certificate the hub holds for the machine, current or
// pending. Everything happens in one transaction, with the audit entry
// appended before the commit, so a certificate that couldn't be audited
// doesn't exist.
func (dialer *Dialer) issueRenewal(
	ctx context.Context, machine machineFacts, presentedCertificate *x509.Certificate, signingRequest *x509.CertificateRequest,
	reason issueReason,
) (encodedCertificate []byte, isKeyCertified bool, issueError error) {
	issueError = database.InTransaction(ctx, dialer.mainDatabase, func(transaction *sql.Tx) error {
		var displayName string
		// A write that changes nothing, so the transaction holds the write
		// lock before it reads what it decides from (database.InTransaction).
		scanError := transaction.QueryRowContext(ctx,
			"UPDATE machines SET token_used_at = token_used_at WHERE id = ? RETURNING display_name", machine.id).Scan(&displayName)
		if scanError != nil {
			return fmt.Errorf("reading the machine: %w", scanError)
		}
		acceptedCertificates, loadError := loadCertificates(ctx, transaction, machine.id)
		if loadError != nil {
			return loadError
		}
		details := map[string]any{"reason": string(reason), "replacedSerial": serialText(presentedCertificate), "agentCaId": dialer.agentCA.ID}
		for _, acceptedCertificate := range acceptedCertificates {
			if bytes.Equal(acceptedCertificate.certificate.RawSubjectPublicKeyInfo, signingRequest.RawSubjectPublicKeyInfo) {
				isKeyCertified = true
				return nil
			}
			if acceptedCertificate.role == rolePending {
				details["replacedPendingSerial"] = serialText(acceptedCertificate.certificate)
			}
		}

		certificate, signError := dialer.issueCertificate(machine.id, signingRequest.PublicKey, dialer.now())
		if signError != nil {
			return signError
		}
		if storeError := dialer.storeCertificate(ctx, transaction, machine.id, rolePending, certificate); storeError != nil {
			return storeError
		}
		details["serial"] = serialText(certificate)
		details["expiresAt"] = certificate.NotAfter.UnixMilli()
		details["fingerprint"] = fingerprint(certificate.Raw)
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
	if issueError != nil {
		return nil, false, fmt.Errorf("renewing the certificate of machine %s: %w", machine.id, issueError)
	}
	return encodedCertificate, isKeyCertified, nil
}

// renewExpired uses a renewal-only connection, one to an agent that
// presented its machine's certificate after it expired, for the one thing
// it allows: a renewal. No report is asked for and no heartbeat sent, so
// the machine is never up on it. It returns when the renewal was tried, the
// connection dropped, or attemptContext was cancelled before the renewal began;
// the caller then closes the connection.
//
// If the last renewal is still waiting out its backoff, the connection is
// held, unused, until that ends. A renewal that has begun is finished even if
// the machine gets another address meanwhile: it runs on ctx, the hub's.
//
// A renewal that fails here isn't retried on the connection, as one on a
// normal connection is: the spec's exception for the renewal-only
// connection (m1/agent-enrollment, "Settled while building task f"). The
// machine can't be up on it anyway, so it is closed, attemptFailed, and the
// dial backoff applies.
func (dialer *Dialer) renewExpired(
	ctx, attemptContext context.Context, connection *grpc.ClientConn, machine machineFacts, presentedCertificate *x509.Certificate,
	memory *renewalMemory, logger *slog.Logger,
) attemptResult {
	connectionEndSignal, stopWatching := watchConnection(attemptContext, connection)
	defer stopWatching()
	for {
		delay := memory.nextRenewalAt.Sub(dialer.now())
		if delay <= 0 {
			break
		}
		certificateWait := dialer.startCertificateWait(delay)
		select {
		case <-attemptContext.Done():
			certificateWait.Stop()
			return attemptFailed
		case <-connectionEndSignal:
			certificateWait.Stop()
			logger.Debug("the renewal-only connection dropped before the renewal could begin")
			return attemptFailed
		case <-certificateWait.C:
		}
	}
	if attemptContext.Err() != nil {
		return attemptFailed
	}
	client := agentprotocol.NewAgentClient(connection)
	if certificateSent := dialer.renew(ctx, client, machine, presentedCertificate, issueReasonRenewalAfterExpiry, memory, logger); !certificateSent {
		// The exception above: closed, not retried here.
		return attemptFailed
	}
	return attemptRenewed
}
