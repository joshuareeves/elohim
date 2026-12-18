package agent

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"elohim/internal/shared/agentprotocol"
)

// BeginRenewal generates a new key and returns a certificate signing
// request for it. The key lives in memory only, until CompleteRenewal
// delivers its certificate: each call replaces the key of the one before,
// and a restart loses it, after which the hub begins again. Nothing the
// agent presents or stores changes here.
//
// It is refused while a certificate is being stored. The hub begins a
// renewal only after it has given up on the delivery before it, so a
// delivery still storing is one the hub no longer counts on: the new key
// must come after it, not replace the key it is storing.
func (server *Server) BeginRenewal(context.Context, *agentprotocol.BeginRenewalRequest) (*agentprotocol.BeginRenewalResponse, error) {
	if !server.completing.CompareAndSwap(false, true) {
		return nil, status.Error(codes.Aborted, "a certificate is being stored")
	}
	defer server.completing.Store(false)
	_, renewalKey, generateError := ed25519.GenerateKey(rand.Reader)
	if generateError != nil {
		server.logger.Error("generating the renewal key failed", "error", generateError)
		return nil, status.Error(codes.Internal, "generating the renewal key failed")
	}
	// The hub takes only the key from the request, so it names nothing.
	signingRequest, createError := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, renewalKey)
	if createError != nil {
		server.logger.Error("creating the certificate signing request failed", "error", createError)
		return nil, status.Error(codes.Internal, "creating the certificate signing request failed")
	}
	server.renewalKey.Store(&renewalKey)
	return &agentprotocol.BeginRenewalResponse{CertificateSigningRequest: signingRequest}, nil
}

// CompleteRenewal takes the certificate the hub signed for the key of the
// last BeginRenewal. The agent checks only that it parses and is for that
// key; the hub is the one that decides what it accepts. The new key and
// certificate then replace the old ones in one atomic write of the state
// file, which keeps the hash of the token the agent enrolled with. From the
// next handshake on the agent presents the new certificate.
//
// It fails, and changes nothing, when no BeginRenewal came before it since
// the agent started or last renewed, when the state file can't be written,
// and when the hub has given up on the call (ctx is cancelled) by the time
// the certificate would be stored: the hub then treats it as not delivered,
// so the agent must too. The agent then keeps presenting its old
// certificate.
func (server *Server) CompleteRenewal(
	ctx context.Context, request *agentprotocol.CompleteRenewalRequest,
) (*agentprotocol.CompleteRenewalResponse, error) {
	if !server.completing.CompareAndSwap(false, true) {
		return nil, status.Error(codes.Aborted, "another certificate is being stored")
	}
	defer server.completing.Store(false)
	currentState := *server.state.Load()
	if !currentState.Enrolled() {
		// Unreachable through the allowlist, which serves a pending agent
		// only the enrollment pair; a nil certificate must not be renewed.
		return nil, status.Error(codes.FailedPrecondition, "the agent isn't enrolled")
	}
	renewalKey := server.renewalKey.Load()
	if renewalKey == nil {
		return nil, status.Error(codes.FailedPrecondition, "no renewal was begun")
	}
	certificate, parseError := x509.ParseCertificate(request.GetCertificate())
	if parseError != nil {
		return nil, status.Error(codes.InvalidArgument, "the certificate doesn't parse")
	}
	certificateKey, isEd25519 := certificate.PublicKey.(ed25519.PublicKey)
	if !isEd25519 || !certificateKey.Equal(renewalKey.Public()) {
		return nil, status.Error(codes.InvalidArgument, "the certificate isn't for the renewal key")
	}

	renewedState := State{
		HubPin: currentState.HubPin, PrivateKey: *renewalKey, Certificate: certificate, UsedTokenHash: currentState.UsedTokenHash,
	}
	tlsCertificate, presentedError := presentedCertificate(renewedState, time.Now())
	if presentedError != nil {
		server.logger.Error("preparing the delivered certificate failed", "error", presentedError)
		return nil, status.Error(codes.Internal, "storing the certificate failed")
	}
	// The last moment to notice that the hub timed out or closed the
	// connection: a certificate stored after that would be one the hub
	// thinks the agent doesn't hold.
	if ctx.Err() != nil {
		return nil, status.Error(codes.Canceled, "the hub gave up on the delivery")
	}
	if saveError := SaveState(server.stateDirectory, renewedState); saveError != nil {
		// The error names local paths; the hub gets a fixed text.
		server.logger.Error("storing the renewed certificate failed", "error", saveError)
		return nil, status.Error(codes.Internal, "storing the certificate failed")
	}
	server.state.Store(&renewedState)
	server.presented.Store(tlsCertificate)
	// Only this key is spent: one a BeginRenewal stored meanwhile stays.
	server.renewalKey.CompareAndSwap(renewalKey, nil)
	server.logger.Info("renewed: the new key and certificate are stored and presented from the next connection",
		"notAfter", certificate.NotAfter)
	return &agentprotocol.CompleteRenewalResponse{}, nil
}
