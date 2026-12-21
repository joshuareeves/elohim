package agent

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"elohim/internal/shared/agenthandshake"
	"elohim/internal/shared/agentprotocol"
)

// The RPCs each state of the agent serves, by full method name. Both serve
// the version handshake, which the hub makes before any other call. Beside
// it a pending agent serves only the enrollment pair, and an enrolled one
// everything else: it never again produces a message that holds a token. A
// method that isn't listed is refused, so adding an RPC means listing it
// here.
var (
	pendingMethods = map[string]struct{}{
		agenthandshake.VersionHandshake_GetProtocolVersion_FullMethodName: {},

		agentprotocol.Agent_BeginEnrollment_FullMethodName:    {},
		agentprotocol.Agent_CompleteEnrollment_FullMethodName: {},
	}
	enrolledMethods = map[string]struct{}{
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
	}
)

// checkMethodAllowed returns nil if the agent, as it is now, serves method,
// a full method name, and a codes.PermissionDenied error otherwise. The
// name must match a listed one exactly.
func (server *Server) checkMethodAllowed(method string) error {
	allowedMethods := pendingMethods
	if server.state.Load().Enrolled() {
		allowedMethods = enrolledMethods
	}
	if _, allowed := allowedMethods[method]; !allowed {
		return status.Error(codes.PermissionDenied, "this RPC isn't served in the agent's current state")
	}
	return nil
}

// allowUnaryCall is the grpc.UnaryServerInterceptor that refuses, before its
// handler runs, a call the agent's state doesn't serve.
func (server *Server) allowUnaryCall(ctx context.Context, request any, call *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	if allowError := server.checkMethodAllowed(call.FullMethod); allowError != nil {
		return nil, allowError
	}
	return handler(ctx, request)
}

// allowStream is the grpc.StreamServerInterceptor that does the same for a
// streaming call, so StreamMetrics can't skip the allowlist.
func (server *Server) allowStream(service any, stream grpc.ServerStream, call *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	if allowError := server.checkMethodAllowed(call.FullMethod); allowError != nil {
		return allowError
	}
	return handler(service, stream)
}

// BeginEnrollment returns the pending agent's token and a certificate
// signing request for its key, the key of the certificate it presents. The
// peer is the pinned hub: no one else completes a handshake. The response
// holds the token and is never logged.
func (server *Server) BeginEnrollment(context.Context, *agentprotocol.BeginEnrollmentRequest) (*agentprotocol.BeginEnrollmentResponse, error) {
	pending := *server.state.Load()
	if pending.Enrolled() {
		// The agent enrolled between the allowlist and here.
		return nil, status.Error(codes.FailedPrecondition, "the agent is already enrolled")
	}
	// The hub takes only the key from the request, so it names nothing.
	signingRequest, createError := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, pending.PrivateKey)
	if createError != nil {
		server.logger.Error("creating the certificate signing request failed", "error", createError)
		return nil, status.Error(codes.Internal, "creating the certificate signing request failed")
	}
	return &agentprotocol.BeginEnrollmentResponse{Token: pending.Token, CertificateSigningRequest: signingRequest}, nil
}

// CompleteEnrollment takes the certificate the hub signed. The agent checks
// only that it parses and is for its pending key; the hub is the one that
// decides what it accepts. The certificate is then stored with the key and
// the hash of the used token, and the token dropped, in one atomic write of
// the state file. From the next handshake on the agent presents the
// certificate, and it serves the RPCs of an enrolled agent at once.
//
// If the state file can't be written the agent stays pending and the call
// fails; nothing is half-stored.
func (server *Server) CompleteEnrollment(
	_ context.Context, request *agentprotocol.CompleteEnrollmentRequest,
) (*agentprotocol.CompleteEnrollmentResponse, error) {
	if !server.completing.CompareAndSwap(false, true) {
		return nil, status.Error(codes.Aborted, "another enrollment is being completed")
	}
	defer server.completing.Store(false)
	pending := *server.state.Load()
	if pending.Enrolled() {
		return nil, status.Error(codes.FailedPrecondition, "the agent is already enrolled")
	}
	certificate, parseError := x509.ParseCertificate(request.GetCertificate())
	if parseError != nil {
		return nil, status.Error(codes.InvalidArgument, "the certificate doesn't parse")
	}
	certificateKey, isEd25519 := certificate.PublicKey.(ed25519.PublicKey)
	if !isEd25519 || !certificateKey.Equal(pending.PrivateKey.Public()) {
		return nil, status.Error(codes.InvalidArgument, "the certificate isn't for the agent's key")
	}

	usedTokenHash := sha256.Sum256(pending.Token)
	enrolled := State{HubPin: pending.HubPin, PrivateKey: pending.PrivateKey, Certificate: certificate, UsedTokenHash: usedTokenHash[:]}
	presented, presentedError := presentedCertificate(enrolled, server.now())
	if presentedError != nil {
		server.logger.Error("preparing the delivered certificate failed", "error", presentedError)
		return nil, status.Error(codes.Internal, "storing the certificate failed")
	}
	if saveError := SaveState(server.stateDirectory, enrolled); saveError != nil {
		// The error names local paths; the hub gets a fixed text.
		server.logger.Error("storing the delivered certificate failed", "error", saveError)
		return nil, status.Error(codes.Internal, "storing the certificate failed")
	}
	server.state.Store(&enrolled)
	server.presented.Store(presented)
	server.logger.Info("enrolled: the hub's certificate is stored and presented from the next connection",
		"notAfter", certificate.NotAfter)
	return &agentprotocol.CompleteEnrollmentResponse{}, nil
}
