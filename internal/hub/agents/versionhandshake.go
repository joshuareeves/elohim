package agents

import (
	"context"
	"crypto/x509"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/machines"
	"elohim/internal/shared/agenthandshake"
	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/version"
)

// versionCallTimeout is how long the agent has to answer the version
// handshake.
const versionCallTimeout = 10 * time.Second

// incompatibleAuditInterval is how long after an audit entry about a
// machine's incompatible agent no other is written. The agent chooses its
// answers, and the audit log is kept for good: without a limit, one that
// changes its answer every time would get an entry at every redial.
const incompatibleAuditInterval = 24 * time.Hour

// incompatibleReason is the fixed code, in an audit entry and the log, of
// why an agent is incompatible.
type incompatibleReason string

const (
	// incompatibleMajor: the agent speaks a major version of the protocol
	// that the hub doesn't.
	incompatibleMajor incompatibleReason = "unsupportedProtocolMajor"
	// incompatibleNoHandshake: the agent doesn't serve the version
	// handshake, so it was built before there was one.
	incompatibleNoHandshake incompatibleReason = "noVersionHandshake"
)

// incompatibleAnswer is what an incompatible agent answered, and what its
// audit entry holds of it. It identifies the answer for deduplication, as
// the fingerprint does a rejected certificate.
type incompatibleAnswer struct {
	reason incompatibleReason
	// protocolMajor is 0 also when the agent doesn't serve the handshake.
	protocolMajor uint32
	// agentVersion is the version the agent gave, if it is acceptable text,
	// and otherwise empty.
	agentVersion string
}

// incompatibleMemory is what the dialer remembers of one machine's
// incompatible answers, so that each is audited and logged once.
type incompatibleMemory struct {
	// auditedAnswer is the answer last audited, and loggedAnswer the last one
	// since then that was logged because it came too early to be audited.
	// Either is the zero value when there is none; a compatible answer clears
	// both.
	auditedAnswer incompatibleAnswer
	loggedAnswer  incompatibleAnswer
	// auditedAt is when, by the hub's clock, the last entry was written; the
	// zero time when there was none. Nothing clears it, not even a compatible
	// answer: an agent that alternates would otherwise lift the limit.
	auditedAt time.Time
}

// incompatibleMemoryOf returns what is remembered of a machine's incompatible
// answers, for its goroutine to use and change. It is the same each time, so
// the limit on audit entries also holds across a goroutine that stopped, as
// when the machine's token expired, and the one a new token starts.
func (dialer *Dialer) incompatibleMemoryOf(machineID string) *incompatibleMemory {
	dialer.mutex.Lock()
	defer dialer.mutex.Unlock()
	memory, found := dialer.incompatibleMemories[machineID]
	if !found {
		memory = &incompatibleMemory{}
		dialer.incompatibleMemories[machineID] = memory
	}
	return memory
}

// speaksProtocolMajor reports whether the hub speaks a major version of the
// agent protocol. It speaks the current one and the one before it; 1 is the
// first, so until there is a 2 there is none before it, and 0 is never one.
func speaksProtocolMajor(protocolMajor uint32) bool {
	return protocolMajor == version.AgentProtocolMajor
}

// agreeOnProtocol makes the version handshake, the first call on every
// connection whose agent's certificate was accepted, and reports whether the
// agent speaks a protocol version the hub does. Call it once the facts the
// TLS handshake proved are recorded, and before anything that the protocol
// defines. When it returns false the connection must be closed with nothing
// else called on it, and the machine redialed with backoff: the machine's
// connection status is already set.
//
// An agent of another version, or one that doesn't serve the handshake, makes
// the machine incompatible, and is audited (recordIncompatible) before the
// status is set. The major it speaks is stored before that too. Any other
// failure of the call is an agent that wasn't reached: it
// is logged and the machine is down. When ctx is cancelled, as the hub is
// stopping or the machine has another address, it returns false and does
// nothing more, and so it does for an answer from an address the machine has
// left.
//
// memory is what the machine's goroutine remembers between attempts.
func (dialer *Dialer) agreeOnProtocol(
	ctx context.Context, connection *grpc.ClientConn, machine machineFacts, peerCertificate *x509.Certificate, memory *machineMemory,
	logger *slog.Logger,
) (isCompatible bool) {
	callContext, cancelCall := context.WithTimeout(ctx, dialer.versionCallTimeout)
	defer cancelCall()
	response, callError := agenthandshake.NewVersionHandshakeClient(connection).
		GetProtocolVersion(callContext, &agenthandshake.GetProtocolVersionRequest{})
	if ctx.Err() != nil {
		return false
	}
	var answer incompatibleAnswer
	switch {
	case status.Code(callError) == codes.Unimplemented:
		answer.reason = incompatibleNoHandshake
	case callError != nil:
		// Only the status code: the status text is the agent's.
		logger.Warn("the version handshake with the agent failed", "code", status.Code(callError).String())
		dialer.setConnection(machine, machines.ConnectionNone)
		return false
	case speaksProtocolMajor(response.GetProtocolMajor()):
		if isObsolete := dialer.storeProtocolMajor(ctx, machine, response, logger); isObsolete {
			return false
		}
		memory.incompatible.auditedAnswer, memory.incompatible.loggedAnswer = incompatibleAnswer{}, incompatibleAnswer{}
		return true
	default:
		answer = incompatibleAnswer{
			reason: incompatibleMajor, protocolMajor: response.GetProtocolMajor(), agentVersion: acceptableVersion(response.GetAgentVersion()),
		}
	}
	if isObsolete := dialer.storeProtocolMajor(ctx, machine, response, logger); isObsolete {
		return false
	}
	dialer.recordIncompatible(ctx, machine, peerCertificate, answer, memory.incompatible, logger)
	dialer.setConnection(machine, machines.ConnectionIncompatible)
	return false
}

// storeProtocolMajor stores the major version that the agent answered the
// version handshake with, or that it has none if response is nil: it doesn't
// serve the handshake. It's only for the machine list, so a failure is logged
// and changes nothing else. isObsolete says that the answer counts for nothing:
// the machine isn't at the dialed address any more, or ctx is cancelled by now.
func (dialer *Dialer) storeProtocolMajor(
	ctx context.Context, machine machineFacts, response *agenthandshake.GetProtocolVersionResponse, logger *slog.Logger,
) (isObsolete bool) {
	protocolMajor := sql.NullInt64{Int64: int64(response.GetProtocolMajor()), Valid: response != nil}
	storeError := dialer.storeFinding(ctx, machine, func(transaction *sql.Tx) error {
		_, updateError := transaction.ExecContext(ctx, "UPDATE machines SET agent_protocol_major = ? WHERE id = ?", protocolMajor, machine.id)
		return updateError
	})
	if errors.Is(storeError, errAddressChanged) {
		return true
	}
	if storeError != nil && ctx.Err() == nil {
		logger.Error("storing the agent's protocol version failed", "error", storeError)
	}
	return ctx.Err() != nil
}

// acceptableVersion returns the version an agent gave in the version
// handshake if it passes the checks of the one in a connection report, and
// otherwise "": it is only ever shown to people, so a malformed one changes
// nothing else.
func acceptableVersion(agentVersion string) string {
	rule := reportTextRule{
		field: "agent_version", value: agentVersion, maximumBytes: agentprotocol.MaximumReportStringBytes, isRequired: true,
	}
	if rule.check() != nil {
		return ""
	}
	return agentVersion
}

// recordIncompatible logs and audits an incompatible agent's answer, unless
// it is the one last audited for the machine. An answer within
// incompatibleAuditInterval of the machine's last entry is only logged, and
// audited at the first attempt after that if it is still the answer.
func (dialer *Dialer) recordIncompatible(
	ctx context.Context, machine machineFacts, peerCertificate *x509.Certificate, answer incompatibleAnswer,
	memory *incompatibleMemory, logger *slog.Logger,
) {
	now := dialer.now()
	isTooEarly := !memory.auditedAt.IsZero() && now.Sub(memory.auditedAt) < incompatibleAuditInterval
	if answer == memory.auditedAnswer || isTooEarly && answer == memory.loggedAnswer {
		logger.Debug("the agent is still incompatible", "reason", string(answer.reason))
		return
	}
	answerFields := []any{"reason", string(answer.reason), "protocolMajor", answer.protocolMajor, "agentVersion", answer.agentVersion}
	if isTooEarly {
		memory.loggedAnswer = answer
		logger.Warn("the agent is incompatible, with another answer too soon after the last audit entry to be audited", answerFields...)
		return
	}
	details := map[string]any{
		"reason": string(answer.reason), "fingerprint": fingerprint(peerCertificate.Raw), "address": machine.address, "port": machine.port,
	}
	if answer.reason == incompatibleMajor {
		details["protocolMajor"] = answer.protocolMajor
	}
	if answer.agentVersion != "" {
		details["agentVersion"] = answer.agentVersion
	}
	appendError := dialer.storeFinding(ctx, machine, func(*sql.Tx) error {
		return dialer.auditLog.Append(ctx, audit.Entry{
			ActorType:  audit.ActorSystem,
			Action:     "machine.agent_incompatible",
			TargetType: "machine",
			TargetID:   machine.id,
			TargetName: machine.displayName,
			Result:     audit.ResultFailure,
			Details:    details,
		})
	})
	if errors.Is(appendError, errAddressChanged) || ctx.Err() != nil {
		return
	}
	if appendError != nil {
		// Not remembered, so the next attempt audits it.
		logger.Error("auditing an incompatible agent failed", "error", appendError)
		return
	}
	memory.auditedAnswer, memory.loggedAnswer, memory.auditedAt = answer, incompatibleAnswer{}, now
	logger.Warn("the agent is incompatible: it speaks no protocol version the hub does, and needs a reinstall", answerFields...)
}
