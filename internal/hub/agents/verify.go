package agents

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"net/url"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"elohim/internal/shared/agenthandshake"
	"elohim/internal/shared/agentprotocol"
)

// machineNamePrefix is what a machine's ID follows in the URI that names
// the machine in its agent's certificate: the part after the "urn:" scheme
// of urn:elohim:machine:<id>.
const machineNamePrefix = "elohim:machine:"

// connectionKind is what one connection to an agent may be used for. It is
// decided once, from the certificate the agent presented in that
// connection's handshake, and never changes.
type connectionKind int

const (
	// kindUnverified is a connection whose peer hasn't been accepted. No RPC
	// may be called on it.
	kindUnverified connectionKind = iota
	// kindEnrollment is a connection to an agent that presented a
	// certificate from outside the agent CA while its machine expects an
	// enrollment, or may have had one interrupted. Only the version handshake
	// and the enrollment pair may be called.
	kindEnrollment
	// kindNormal is a connection to an agent that presented, within its
	// validity, its machine's current certificate or the one a renewal issued
	// to replace it. Everything but the enrollment pair may be called.
	kindNormal
	// kindRenewalOnly is a connection to an agent that presented such a
	// certificate after it expired. Only the version handshake and the
	// renewal pair may be called: an expired certificate allows nothing else.
	kindRenewalOnly
)

// allowedMethods lists, by full method name, the RPCs the hub may call on a
// connection of each kind. A kind or a method that isn't listed is refused:
// adding an RPC or a kind means listing it here. The version handshake is
// the first call on every kind: it decides whether the others may be made
// at all (agreeOnProtocol).
var allowedMethods = map[connectionKind]map[string]struct{}{
	kindEnrollment: {
		agenthandshake.VersionHandshake_GetProtocolVersion_FullMethodName: {},

		agentprotocol.Agent_BeginEnrollment_FullMethodName:    {},
		agentprotocol.Agent_CompleteEnrollment_FullMethodName: {},
	},
	kindNormal: {
		agenthandshake.VersionHandshake_GetProtocolVersion_FullMethodName: {},

		agentprotocol.Agent_BeginRenewal_FullMethodName:        {},
		agentprotocol.Agent_CompleteRenewal_FullMethodName:     {},
		agentprotocol.Agent_GetConnectionReport_FullMethodName: {},
		agentprotocol.Agent_Heartbeat_FullMethodName:           {},
		agentprotocol.Agent_StreamMetrics_FullMethodName:       {},
		agentprotocol.Agent_StartUpdate_FullMethodName:         {},
		agentprotocol.Agent_DescribeModules_FullMethodName:     {},
		agentprotocol.Agent_SetModules_FullMethodName:          {},
		agentprotocol.Agent_ExecuteCapability_FullMethodName:   {},
		agentprotocol.Agent_StreamModuleEvents_FullMethodName:  {},
	},
	kindRenewalOnly: {
		agenthandshake.VersionHandshake_GetProtocolVersion_FullMethodName: {},

		agentprotocol.Agent_BeginRenewal_FullMethodName:    {},
		agentprotocol.Agent_CompleteRenewal_FullMethodName: {},
	},
}

// checkMethodAllowed returns nil if method, a full method name, may be
// called on a connection of kind, and a codes.PermissionDenied error
// otherwise. The name must match a listed one exactly.
func checkMethodAllowed(kind connectionKind, method string) error {
	if _, allowed := allowedMethods[kind][method]; !allowed {
		return status.Error(codes.PermissionDenied, "agents: this RPC isn't allowed on this kind of connection")
	}
	return nil
}

// rejectionReason is the fixed code, in an audit entry, of why the hub
// refused the certificate an agent presented.
type rejectionReason string

const (
	// rejectionNotFromAgentCA is a certificate that doesn't chain to the
	// agent CA, presented while the machine expects no enrollment.
	rejectionNotFromAgentCA rejectionReason = "notFromAgentCA"
	// rejectionWrongMachine is a certificate from the agent CA that doesn't
	// name the machine being dialed as its one URI.
	rejectionWrongMachine rejectionReason = "wrongMachine"
	// rejectionNotCurrent is a certificate from the agent CA for this
	// machine that isn't one the hub still accepts from it.
	rejectionNotCurrent rejectionReason = "notCurrent"
)

var errCertificateRejected = errors.New("the agent's certificate isn't accepted for this machine")

// peerVerdict is what the hub made of the certificate an agent presented.
// Exactly one of two things holds: it was accepted (kind says for what), or
// refused (rejection says why).
type peerVerdict struct {
	kind      connectionKind
	rejection rejectionReason
	// matchedRole is the role of the stored certificate that was presented,
	// when one was.
	matchedRole certificateRole
	// isFirstPresentation says the matched certificate hadn't been
	// presented before.
	isFirstPresentation bool
	// certificate is the presented leaf; nil until a handshake got that far.
	certificate *x509.Certificate
}

// failure returns the error that fails the handshake, or nil for an
// accepted peer.
func (verdict peerVerdict) failure() error {
	if verdict.rejection != "" {
		return errCertificateRejected
	}
	return nil
}

// classifyPeer decides what a connection to machine's agent is, from the
// leaf certificate the agent presented. It reads nothing but its
// parameters, so it can run inside the handshake.
//
// A leaf that chains to the agent CA must name the machine as its only URI
// and be, byte for byte, a certificate the hub still accepts from it: its
// current one, or the pending one a renewal issued. It is then a normal
// connection, unless it has expired by now, the hub's clock: then the
// connection is for renewal only, however long ago that was. The chain is
// checked at a time inside the leaf's own validity, so an expired
// certificate still counts as the agent CA's. An expired certificate that
// isn't one of the two stored ones is refused like any other.
//
// Any other leaf is a pending agent's self-signed certificate, accepted for
// enrollment only while the machine expects one or may have had one
// interrupted. Whether the peer is entitled to enroll is then decided by
// its token.
func classifyPeer(machine machineFacts, agentCARoots *x509.CertPool, now time.Time, leaf *x509.Certificate) peerVerdict {
	verdict := peerVerdict{certificate: leaf}
	_, chainError := leaf.Verify(x509.VerifyOptions{
		Roots:       agentCARoots,
		CurrentTime: leaf.NotBefore,
		KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	})
	if chainError != nil {
		if machine.asksPendingAgent(now) {
			verdict.kind = kindEnrollment
		} else {
			verdict.rejection = rejectionNotFromAgentCA
		}
		return verdict
	}
	if len(leaf.URIs) != 1 || leaf.URIs[0].String() != machineName(machine.id).String() {
		verdict.rejection = rejectionWrongMachine
		return verdict
	}
	for _, stored := range machine.certificates {
		if !bytes.Equal(stored.certificate.Raw, leaf.Raw) {
			continue
		}
		verdict.matchedRole = stored.role
		verdict.isFirstPresentation = !stored.presented
		verdict.kind = kindNormal
		if hasExpired(leaf, now) {
			verdict.kind = kindRenewalOnly
		}
		return verdict
	}
	verdict.rejection = rejectionNotCurrent
	return verdict
}

// machineNamedBy returns the ID of the machine that a certificate of the agent CA
// names, or "" if it doesn't name one in the hub's form.
func machineNamedBy(certificate *x509.Certificate) string {
	if len(certificate.URIs) != 1 {
		return ""
	}
	machineID, isMachineName := strings.CutPrefix(certificate.URIs[0].String(), machineName("").String())
	if !isMachineName {
		return ""
	}
	return machineID
}

// hasExpired reports whether certificate is past its validity at now. It is
// valid up to and including its last moment.
func hasExpired(certificate *x509.Certificate, now time.Time) bool {
	return now.After(certificate.NotAfter)
}

// machineName returns the URI that names a machine in its agent's
// certificate: urn:elohim:machine:<id>.
func machineName(machineID string) *url.URL {
	return &url.URL{Scheme: "urn", Opaque: machineNamePrefix + machineID}
}

// fingerprint is "sha256:" and the lower-case hex SHA-256 of a DER-encoded
// certificate: how audit entries and the certificate table identify one.
func fingerprint(encodedCertificate []byte) string {
	digest := sha256.Sum256(encodedCertificate)
	return "sha256:" + hex.EncodeToString(digest[:])
}

// allowUnaryCall is the grpc.UnaryClientInterceptor that refuses, before
// anything is sent, a call the connection's kind doesn't allow.
func (attempt *connectionAttempt) allowUnaryCall(
	ctx context.Context,
	method string,
	request, reply any,
	connection *grpc.ClientConn,
	invoker grpc.UnaryInvoker,
	callOptions ...grpc.CallOption,
) error {
	if allowError := checkMethodAllowed(attempt.currentVerdict().kind, method); allowError != nil {
		return allowError
	}
	return invoker(ctx, method, request, reply, connection, callOptions...)
}

// allowStream is the grpc.StreamClientInterceptor that does the same for a
// streaming call, so StreamMetrics can't skip the allowlist.
func (attempt *connectionAttempt) allowStream(
	ctx context.Context,
	description *grpc.StreamDesc,
	connection *grpc.ClientConn,
	method string,
	streamer grpc.Streamer,
	callOptions ...grpc.CallOption,
) (grpc.ClientStream, error) {
	if allowError := checkMethodAllowed(attempt.currentVerdict().kind, method); allowError != nil {
		return nil, allowError
	}
	return streamer(ctx, description, connection, method, callOptions...)
}
