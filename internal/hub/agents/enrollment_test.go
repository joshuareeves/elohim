package agents

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"elohim/internal/agent"
	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/machines"
	"elohim/internal/shared/agentprotocol"
)

// AC-12, AC-21 (the enrollment entry): the hub dials a registered machine,
// and for an agent started with its pin and token it signs a 30-day
// certificate with the agent CA, naming the machine as the only URI, for
// server authentication, over the key the agent used in the connection. The
// token is consumed, the certificate stored as current and audited, and the
// agent stores it and connects with it. Neither side logs the token.
func TestHubEnrollsAnAgentAwaitingEnrollment(test *testing.T) {
	hub := startTestHub(test)
	enrolled := hub.enrollRealAgent(test)
	now := hub.clock.now()

	agentState := enrolled.agent.loadState(test)
	if !agentState.Enrolled() || len(agentState.Token) != 0 {
		test.Fatalf("the agent's state folder holds %v, want a certificate and no token", agentState)
	}
	if wantHash := sha256Of(tokenBytes(test, enrolled.token.Token)); !bytes.Equal(agentState.UsedTokenHash, wantHash) {
		test.Error("the agent didn't keep the hash of the token it used")
	}
	certificate := agentState.Certificate

	chains, chainError := certificate.Verify(x509.VerifyOptions{
		Roots: hub.dialer.agentCARoots, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	})
	if chainError != nil || len(chains) != 1 {
		test.Errorf("the certificate doesn't chain to the agent CA: %v", chainError)
	}
	wantName := "urn:elohim:machine:" + enrolled.machineID
	if len(certificate.URIs) != 1 || certificate.URIs[0].String() != wantName {
		test.Errorf("URI SANs = %v, want only %s", certificate.URIs, wantName)
	}
	if len(certificate.DNSNames)+len(certificate.IPAddresses)+len(certificate.EmailAddresses) != 0 {
		test.Errorf("the certificate has other SANs: %v %v %v", certificate.DNSNames, certificate.IPAddresses, certificate.EmailAddresses)
	}
	if certificate.Subject.CommonName != enrolled.machineID {
		test.Errorf("subject common name = %q, want the machine ID", certificate.Subject.CommonName)
	}
	if len(certificate.ExtKeyUsage) != 1 || certificate.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth || len(certificate.UnknownExtKeyUsage) != 0 {
		test.Errorf("extended key usage = %v, want server authentication only", certificate.ExtKeyUsage)
	}
	if certificate.KeyUsage != x509.KeyUsageDigitalSignature || certificate.IsCA || !certificate.BasicConstraintsValid {
		test.Errorf("key usage %v, CA %v: want digital signature only and not a CA", certificate.KeyUsage, certificate.IsCA)
	}
	if !certificate.NotBefore.Equal(now) || !certificate.NotAfter.Equal(now.Add(30*24*time.Hour)) {
		test.Errorf("valid %v to %v, want 30 days from the hub's clock, %v", certificate.NotBefore, certificate.NotAfter, now)
	}
	if bits := certificate.SerialNumber.BitLen(); bits < 64 || bits > 128 {
		test.Errorf("the serial number has %d bits, want a random 128-bit number", bits)
	}
	if certificateKey, isEd25519 := certificate.PublicKey.(ed25519.PublicKey); !isEd25519 || !certificateKey.Equal(agentState.PrivateKey.Public()) {
		test.Error("the certificate isn't for the agent's key")
	}

	// The token is consumed, and the certificate is the machine's current
	// one.
	usedAt, rejectedAt := hub.tokenTimes(test, enrolled.machineID)
	if !usedAt.Valid || usedAt.Int64 != now.UnixMilli() || rejectedAt.Valid {
		test.Errorf("token used at %v, rejected at %v: want used now and not rejected", usedAt, rejectedAt)
	}
	stored, found := hub.currentCertificate(test, enrolled.machineID)
	wantStored := storedCertificateRow{
		certificate: certificate.Raw, fingerprint: fingerprint(certificate.Raw), serial: certificate.SerialNumber.Text(16),
		notBefore: certificate.NotBefore.UnixMilli(), notAfter: certificate.NotAfter.UnixMilli(), agentCAID: hub.agentCA.ID,
	}
	if !found || !bytes.Equal(stored.certificate, wantStored.certificate) || stored.fingerprint != wantStored.fingerprint ||
		stored.serial != wantStored.serial || stored.notBefore != wantStored.notBefore || stored.notAfter != wantStored.notAfter ||
		stored.agentCAID != wantStored.agentCAID {
		test.Errorf("stored current certificate = %+v (found %v), want the issued one", stored, found)
	}

	if presentedAt := hub.firstPresentedAt(test, enrolled.machineID); !presentedAt.Valid || presentedAt.Int64 != now.UnixMilli() {
		test.Errorf("first presented at %v, want recorded now: the agent connected with the certificate", presentedAt)
	}

	// AC-21: the audit entry.
	issuedEntries := hub.auditRecords(test, "agent_certificate.issued")
	if len(issuedEntries) != 1 {
		test.Fatalf("%d agent_certificate.issued entries, want 1", len(issuedEntries))
	}
	entry := issuedEntries[0]
	if entry.ActorType != audit.ActorSystem || entry.TargetType != "machine" || entry.TargetID != enrolled.machineID ||
		entry.TargetName != "Test machine" || entry.Result != audit.ResultSuccess {
		test.Errorf("audit entry %+v, want a system success on the machine, by ID and name", entry.Entry)
	}
	wantDetails := map[string]any{
		"serial": wantStored.serial, "expiresAt": float64(wantStored.notAfter), "reason": "enrollment",
		"fingerprint": wantStored.fingerprint, "agentCaId": hub.agentCA.ID,
	}
	if len(entry.Details) != len(wantDetails) {
		test.Errorf("audit details %v, want exactly %v", entry.Details, wantDetails)
	}
	for name, want := range wantDetails {
		if entry.Details[name] != want {
			test.Errorf("audit detail %s = %v, want %v", name, entry.Details[name], want)
		}
	}

	// AC-17: the enrolled agent answers heartbeats, so the machine is up.
	if state := hub.state(test, enrolled.machineID); state != machines.StateUp {
		test.Errorf("state = %s, want up", state)
	}
	if failures := hub.auditRecords(test, "machine.enrollment_failed"); len(failures) != 0 {
		test.Errorf("enrollment failures were audited: %+v", failures)
	}
	wantNoToken(test, "the hub's log", hub.logs.String(), enrolled.token.Token)
	wantNoToken(test, "the agent's log", enrolled.agent.logs.String(), enrolled.token.Token)
	wantNoToken(test, "the audit log", hub.wholeAuditLog(test), enrolled.token.Token)
}

// pendingFake is a fake agent that presents a self-signed certificate for
// its key and answers BeginEnrollment with token and a signing request for
// that key: what a real pending agent does.
func pendingFake(test *testing.T, token []byte) (*fakeAgent, ed25519.PrivateKey) {
	test.Helper()
	key := newKey(test)
	request := signingRequest(test, key)
	return &fakeAgent{
		presented: selfSigned(test, key),
		begin: func() (*agentprotocol.BeginEnrollmentResponse, error) {
			return &agentprotocol.BeginEnrollmentResponse{Token: token, CertificateSigningRequest: request}, nil
		},
	}, key
}

// AC-13: a wrong, used or expired token, or a certificate signing request
// that is malformed, for another key, badly signed or not for an Ed25519
// key, gets no certificate and writes one audit entry. The machine then
// shows token rejected (token expired for an expired token) and the hub
// stops dialing it until a new token is issued, which enrolls it.
func TestRefusedEnrollmentStopsTheDialingUntilANewToken(test *testing.T) {
	type refusedCase struct {
		// arrange changes what the fake agent, which would otherwise enroll,
		// answers or presents. It may return a function to run inside
		// BeginEnrollment, while the hub waits for the answer.
		arrange    func(test *testing.T, hub *testHub, fake *fakeAgent, issued machines.IssuedToken, response *agentprotocol.BeginEnrollmentResponse) (during func())
		wantReason string
		wantState  machines.State
	}
	cases := map[string]refusedCase{
		"another token": {
			arrange: func(test *testing.T, _ *testHub, _ *fakeAgent, _ machines.IssuedToken, response *agentprotocol.BeginEnrollmentResponse) func() {
				response.Token = tokenBytes(test, "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff")
				return nil
			},
			wantReason: "tokenWrong", wantState: machines.StateTokenRejected,
		},
		"a token one byte short": {
			arrange: func(_ *testing.T, _ *testHub, _ *fakeAgent, _ machines.IssuedToken, response *agentprotocol.BeginEnrollmentResponse) func() {
				response.Token = response.Token[:31]
				return nil
			},
			wantReason: "tokenWrong", wantState: machines.StateTokenRejected,
		},
		"the token followed by a byte": {
			arrange: func(_ *testing.T, _ *testHub, _ *fakeAgent, _ machines.IssuedToken, response *agentprotocol.BeginEnrollmentResponse) func() {
				response.Token = append(response.Token, 0)
				return nil
			},
			wantReason: "tokenWrong", wantState: machines.StateTokenRejected,
		},
		"no token": {
			arrange: func(_ *testing.T, _ *testHub, _ *fakeAgent, _ machines.IssuedToken, response *agentprotocol.BeginEnrollmentResponse) func() {
				response.Token = nil
				return nil
			},
			wantReason: "tokenWrong", wantState: machines.StateTokenRejected,
		},
		// A token can only be found used at the check if it was consumed
		// after the hub dialed: the hub doesn't ask an agent to enroll
		// against a used token.
		"the token, used meanwhile": {
			arrange: func(test *testing.T, hub *testHub, _ *fakeAgent, issued machines.IssuedToken, _ *agentprotocol.BeginEnrollmentResponse) func() {
				return func() { hub.execute(test, "UPDATE machines SET token_used_at = 1 WHERE id = ?", issued.MachineID) }
			},
			wantReason: "tokenUsed", wantState: machines.StateTokenRejected,
		},
		// Expiry is judged at the check, by the hub's clock.
		"the token, expired by the time it is checked": {
			arrange: func(_ *testing.T, hub *testHub, _ *fakeAgent, _ machines.IssuedToken, _ *agentprotocol.BeginEnrollmentResponse) func() {
				return func() { hub.clock.advance(15 * time.Minute) }
			},
			wantReason: "tokenExpired", wantState: machines.StateTokenExpired,
		},
		"a signing request that doesn't parse": {
			arrange: func(_ *testing.T, _ *testHub, _ *fakeAgent, _ machines.IssuedToken, response *agentprotocol.BeginEnrollmentResponse) func() {
				response.CertificateSigningRequest = []byte("not a certificate signing request")
				return nil
			},
			wantReason: "signingRequestMalformed", wantState: machines.StateTokenRejected,
		},
		"no signing request": {
			arrange: func(_ *testing.T, _ *testHub, _ *fakeAgent, _ machines.IssuedToken, response *agentprotocol.BeginEnrollmentResponse) func() {
				response.CertificateSigningRequest = nil
				return nil
			},
			wantReason: "signingRequestMalformed", wantState: machines.StateTokenRejected,
		},
		"a signing request for another key": {
			arrange: func(test *testing.T, _ *testHub, _ *fakeAgent, _ machines.IssuedToken, response *agentprotocol.BeginEnrollmentResponse) func() {
				response.CertificateSigningRequest = signingRequest(test, newKey(test))
				return nil
			},
			wantReason: "signingRequestForAnotherKey", wantState: machines.StateTokenRejected,
		},
		"a signing request with a bad signature": {
			arrange: func(_ *testing.T, _ *testHub, _ *fakeAgent, _ machines.IssuedToken, response *agentprotocol.BeginEnrollmentResponse) func() {
				tampered := bytes.Clone(response.CertificateSigningRequest)
				tampered[len(tampered)-1] ^= 1
				response.CertificateSigningRequest = tampered
				return nil
			},
			wantReason: "signingRequestBadSignature", wantState: machines.StateTokenRejected,
		},
		// The agent holds this key and used it in the connection, but agent
		// keys must be Ed25519.
		"a signing request for the connection's ECDSA key": {
			arrange: func(test *testing.T, _ *testHub, fake *fakeAgent, _ machines.IssuedToken, response *agentprotocol.BeginEnrollmentResponse) func() {
				ellipticKey, generateError := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
				if generateError != nil {
					test.Fatal(generateError)
				}
				fake.presented = selfSigned(test, ellipticKey)
				response.CertificateSigningRequest = signingRequest(test, ellipticKey)
				return nil
			},
			wantReason: "signingRequestKeyNotEd25519", wantState: machines.StateTokenRejected,
		},
	}

	for name, refused := range cases {
		test.Run(name, func(test *testing.T) {
			hub := startTestHub(test)
			listener, port := listenLoopback(test)
			issued := hub.register(test, loopbackAddress, port)
			fake, _ := pendingFake(test, tokenBytes(test, issued.Token))
			response, _ := fake.begin()
			during := refused.arrange(test, hub, fake, issued, response)
			fake.begin = func() (*agentprotocol.BeginEnrollmentResponse, error) {
				if during != nil {
					during()
				}
				return response, nil
			}
			presentedFingerprint := fingerprint(fake.presented.Certificate[0])
			stopFake := serveFakeAgent(test, fake, listener)

			hub.eventually(test, "the hub stops dialing the machine", func() bool {
				return fake.callCount(agentprotocol.Agent_BeginEnrollment_FullMethodName) > 0 &&
					hub.loggedFor(issued.MachineID, "not dialing: the machine has no certificate and no usable token, or isn't registered")
			})
			// Long enough for many redials, if the hub were still dialing.
			time.Sleep(20 * testRedialDelay)
			if handshakes := fake.handshakeCount(); handshakes != 1 {
				test.Errorf("the hub dialed %d times, want once", handshakes)
			}
			if delivered := fake.deliveredCertificates(); len(delivered) != 0 {
				test.Error("the hub delivered a certificate")
			}
			if _, found := hub.currentCertificate(test, issued.MachineID); found {
				test.Error("the hub stored a certificate")
			}
			if issuedEntries := hub.auditRecords(test, "agent_certificate.issued"); len(issuedEntries) != 0 {
				test.Errorf("a certificate was audited as issued: %+v", issuedEntries)
			}
			failures := hub.auditRecords(test, "machine.enrollment_failed")
			if len(failures) != 1 {
				test.Fatalf("%d machine.enrollment_failed entries, want 1: %+v", len(failures), failures)
			}
			failure := failures[0]
			if failure.ActorType != audit.ActorSystem || failure.TargetType != "machine" || failure.TargetID != issued.MachineID ||
				failure.TargetName != "Test machine" || failure.Result != audit.ResultFailure {
				test.Errorf("audit entry %+v, want a system failure on the machine", failure.Entry)
			}
			wantDetails := map[string]any{
				"reason": refused.wantReason, "fingerprint": presentedFingerprint, "address": loopbackAddress, "port": float64(port),
			}
			if len(failure.Details) != len(wantDetails) {
				test.Errorf("audit details %v, want exactly %v", failure.Details, wantDetails)
			}
			for detail, want := range wantDetails {
				if failure.Details[detail] != want {
					test.Errorf("audit detail %s = %v, want %v", detail, failure.Details[detail], want)
				}
			}
			if state := hub.state(test, issued.MachineID); state != refused.wantState {
				test.Errorf("state = %s, want %s", state, refused.wantState)
			}
			wantNoToken(test, "the hub's log", hub.logs.String(), issued.Token)
			wantNoToken(test, "the audit log", hub.wholeAuditLog(test), issued.Token)

			// A new token starts the dialing again, and an agent that has it
			// enrolls.
			stopFake()
			reissued := hub.issueToken(test, issued.MachineID)
			hub.serveNewAgent(test, issued.MachineID, port, reissued.Token)
			if state := hub.state(test, issued.MachineID); state != machines.StateUp {
				test.Errorf("state after enrolling with the new token = %s, want up", state)
			}
			if _, rejectedAt := hub.tokenTimes(test, issued.MachineID); rejectedAt.Valid {
				test.Error("the machine still has a rejected token")
			}
			if failures := hub.auditRecords(test, "machine.enrollment_failed"); len(failures) != 1 {
				test.Errorf("%d machine.enrollment_failed entries after the new token, want still 1", len(failures))
			}
		})
	}
}

// AC-13: a machine whose token ran out before any agent presented it shows
// token expired, with no audit entry, and the hub stops dialing it. No
// timer is involved: the hub finds the token expired when it next looks. A
// new token starts the dialing again.
func TestHubStopsDialingWhenTheTokenExpiresUnpresented(test *testing.T) {
	hub := startTestHub(test)
	port := closedPort(test)
	issued := hub.register(test, loopbackAddress, port)
	hub.eventually(test, "the hub has dialed the machine", func() bool { return len(hub.waits.all()) >= 2 })
	if state := hub.state(test, issued.MachineID); state != machines.StateAwaitingEnrollment {
		test.Errorf("state before expiry = %s, want awaitingEnrollment", state)
	}

	hub.clock.advance(15 * time.Minute)
	hub.eventually(test, "the hub stops dialing the machine", func() bool {
		return hub.loggedFor(issued.MachineID, "not dialing: the machine has no certificate and no usable token, or isn't registered")
	})
	waitsWhenStopped := len(hub.waits.all())
	time.Sleep(20 * testRedialDelay)
	if waits := len(hub.waits.all()); waits != waitsWhenStopped {
		test.Errorf("the hub made %d more attempts after it stopped dialing", waits-waitsWhenStopped)
	}
	if state := hub.state(test, issued.MachineID); state != machines.StateTokenExpired {
		test.Errorf("state = %s, want tokenExpired", state)
	}
	if failures := hub.auditRecords(test, "machine.enrollment_failed"); len(failures) != 0 {
		test.Errorf("an unpresented token's expiry was audited: %+v", failures)
	}

	reissued := hub.issueToken(test, issued.MachineID)
	listener, _ := listenOn(test, port)
	stateDirectory := test.TempDir()
	enrollAgent(test, stateDirectory, hub.identity.Pin, reissued.Token)
	serveAgent(test, stateDirectory, listener)
	hub.eventually(test, "the hub is connected to the agent enrolled with the new token", func() bool {
		return hub.dialer.Connections()[issued.MachineID].Status == machines.ConnectionUp
	})
}

// AC-13 (the owner's ruling): a rejected token never takes an enrolled
// machine offline. A refused enrollment with a reissued token is audited
// and ends that token only: no rejection is stored, the machine keeps its
// certificate and keeps being dialed, and its agent, still holding that
// certificate, connects again.
func TestRejectedTokenNeverTakesAnEnrolledMachineOffline(test *testing.T) {
	hub := startTestHub(test)
	enrolled := hub.enrollRealAgent(test)
	certificateBefore, _ := hub.currentCertificate(test, enrolled.machineID)
	enrolled.agent.stop()

	reissued := hub.issueTokenWhileDialing(test, enrolled.machineID)
	wrongToken := tokenBytes(test, reissued.Token)
	wrongToken[0] ^= 1
	fake, _ := pendingFake(test, wrongToken)
	listener, _ := listenOn(test, enrolled.port)
	stopFake := serveFakeAgent(test, fake, listener)

	// The hub asks once, refuses, and keeps dialing: the same pending agent
	// is then an agent with a certificate the hub doesn't accept.
	hub.eventually(test, "the hub keeps dialing after refusing the enrollment", func() bool {
		return fake.handshakeCount() >= 4 && hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionCertificateRejected
	})
	if begins := fake.callCount(agentprotocol.Agent_BeginEnrollment_FullMethodName); begins != 1 {
		test.Errorf("the hub asked the agent to enroll %d times, want once: the refusal ended the token", begins)
	}
	failures := hub.auditRecords(test, "machine.enrollment_failed")
	if len(failures) != 1 || failures[0].Details["reason"] != "tokenWrong" {
		test.Errorf("enrollment failures %+v, want one for a wrong token", failures)
	}
	usedAt, rejectedAt := hub.tokenTimes(test, enrolled.machineID)
	if rejectedAt.Valid || !usedAt.Valid {
		test.Errorf("token used at %v, rejected at %v: want the token ended and no rejection stored", usedAt, rejectedAt)
	}
	if certificateAfter, found := hub.currentCertificate(test, enrolled.machineID); !found || !bytes.Equal(certificateAfter.certificate, certificateBefore.certificate) {
		test.Error("the refused enrollment changed the machine's current certificate")
	}
	if state := hub.state(test, enrolled.machineID); state != machines.StateCertificateRejected {
		test.Errorf("state = %s, want certificateRejected while the pending agent answers", state)
	}

	// The machine's own agent, with the certificate it always had, is
	// accepted again.
	stopFake()
	relistener, _ := listenOn(test, enrolled.port)
	serveAgent(test, enrolled.agent.stateDirectory, relistener)
	hub.eventually(test, "the hub is connected to the machine's own agent again", func() bool {
		return hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionUp
	})
	if state := hub.state(test, enrolled.machineID); state != machines.StateUp {
		test.Errorf("state = %s, want up", state)
	}
}

// AC-5 (last clause): a new token can be issued in every enrolled state,
// and enrolling with it replaces the machine's certificate: the new one is
// current, its audit entry names the one it replaced, and the old one is no
// longer accepted.
func TestEnrollingWithAReissuedTokenReplacesTheCertificate(test *testing.T) {
	// Each case brings an enrolled, connected machine into a state and
	// returns after its agent has stopped serving.
	enrolledStates := map[string]struct {
		arrange   func(test *testing.T, hub *testHub, enrolled enrolledAgent)
		wantState machines.State
	}{
		"down, its agent not running": {
			arrange: func(test *testing.T, hub *testHub, enrolled enrolledAgent) {
				enrolled.agent.stop()
				hub.eventually(test, "the connection has ended", func() bool {
					return hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionNone
				})
			},
			wantState: machines.StateDown,
		},
		"up": {
			arrange:   func(*testing.T, *testHub, enrolledAgent) {},
			wantState: machines.StateUp,
		},
		"certificate rejected": {
			arrange: func(test *testing.T, hub *testHub, enrolled enrolledAgent) {
				enrolled.agent.stop()
				listener, _ := listenOn(test, enrolled.port)
				stopFake := serveFakeAgent(test, &fakeAgent{presented: selfSigned(test, newKey(test))}, listener)
				hub.eventually(test, "the other agent's certificate is rejected", func() bool {
					return hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionCertificateRejected
				})
				enrolled.agent.stop = stopFake
			},
			wantState: machines.StateCertificateRejected,
		},
		"certificate expired": {
			arrange: func(test *testing.T, hub *testHub, enrolled enrolledAgent) {
				// An agent that holds the certificate and can't renew it: its
				// BeginRenewal answers Unimplemented.
				fake := hub.takeOver(test, enrolled)
				hub.clock.advance(31 * 24 * time.Hour)
				listener, _ := listenOn(test, enrolled.port)
				stopFake := serveFakeAgent(test, fake, listener)
				hub.eventually(test, "the agent's certificate is found expired", func() bool {
					return hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionCertificateExpired
				})
				enrolled.agent.stop = stopFake
			},
			wantState: machines.StateCertificateExpired,
		},
	}

	for name, enrolledState := range enrolledStates {
		test.Run(name, func(test *testing.T) {
			hub := startTestHub(test)
			enrolled := hub.enrollRealAgent(test)
			oldState := enrolled.agent.loadState(test)
			oldRow, _ := hub.currentCertificate(test, enrolled.machineID)
			enrolledState.arrange(test, hub, enrolled)
			if state := hub.state(test, enrolled.machineID); state != enrolledState.wantState {
				test.Fatalf("state = %s, want %s", state, enrolledState.wantState)
			}

			// Issuing a token changes only the token.
			reissued := hub.issueToken(test, enrolled.machineID)
			if row, _ := hub.currentCertificate(test, enrolled.machineID); !bytes.Equal(row.certificate, oldRow.certificate) {
				test.Error("issuing a token changed the machine's certificate")
			}

			// The agent is enrolled again, which replaces its key, and
			// restarted.
			enrolled.agent.stop()
			enrollAgent(test, enrolled.agent.stateDirectory, hub.identity.Pin, reissued.Token)
			listener, _ := listenOn(test, enrolled.port)
			reenrolled := serveAgent(test, enrolled.agent.stateDirectory, listener)
			hub.eventually(test, "the hub is connected with the replaced certificate", func() bool {
				row, _ := hub.currentCertificate(test, enrolled.machineID)
				return !bytes.Equal(row.certificate, oldRow.certificate) &&
					hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionUp
			})
			newState := reenrolled.loadState(test)
			newRow, _ := hub.currentCertificate(test, enrolled.machineID)
			if !newState.Enrolled() || !bytes.Equal(newRow.certificate, newState.Certificate.Raw) {
				test.Error("the machine's current certificate isn't the one the agent holds")
			}
			if newState.PrivateKey.Equal(oldState.PrivateKey) {
				test.Error("the agent enrolled again with its old key")
			}
			issuedEntries := hub.auditRecords(test, "agent_certificate.issued")
			if len(issuedEntries) != 2 || issuedEntries[1].Details["replacedSerial"] != oldRow.serial ||
				issuedEntries[1].Details["serial"] != newRow.serial || issuedEntries[1].Details["reason"] != "enrollment" {
				test.Errorf("issued entries %+v, want a second one naming the replaced serial %s", issuedEntries, oldRow.serial)
			}

			// The replaced certificate, with its key, is refused.
			reenrolled.stop()
			oldDirectory := test.TempDir()
			if saveError := agent.SaveState(oldDirectory, oldState); saveError != nil {
				test.Fatal(saveError)
			}
			relistener, _ := listenOn(test, enrolled.port)
			serveAgent(test, oldDirectory, relistener)
			// The audit entry is written after the connection status is set.
			hub.eventually(test, "the replaced certificate is rejected, and that is audited", func() bool {
				rejections := hub.auditRecords(test, "machine.certificate_rejected")
				return hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionCertificateRejected &&
					len(rejections) > 0 && rejections[len(rejections)-1].Details["fingerprint"] == oldRow.fingerprint
			})
			rejections := hub.auditRecords(test, "machine.certificate_rejected")
			if last := rejections[len(rejections)-1]; last.Details["reason"] != "notCurrent" {
				test.Errorf("last rejection %+v, want the replaced certificate refused as not current", last.Details)
			}
		})
	}
}

// AC-12, AC-13 (the owner's ruling on an interrupted enrollment): the
// certificate is committed as current and the token consumed before the
// certificate is sent. An agent that never gets it stays pending and, at the
// next attempt, presents its used token: that is refused with one audit
// entry, the machine shows token rejected, and the hub stops dialing, even
// though it holds a certificate for the machine. A certificate no agent has
// presented doesn't make a machine enrolled. A new token recovers it. This
// holds for a first enrollment and for one with a reissued token, whose old
// certificate is already replaced.
func TestInterruptedEnrollmentShowsTokenRejectedAndStopsTheDialing(test *testing.T) {
	notDialing := "not dialing: the machine has no certificate and no usable token, or isn't registered"
	// Each case returns a machine with a live token and a free port for its
	// agent.
	cases := map[string]func(test *testing.T, hub *testHub) (machineID string, port int, tokenText string){
		"a first enrollment": func(test *testing.T, hub *testHub) (string, int, string) {
			port := closedPort(test)
			issued := hub.register(test, loopbackAddress, port)
			return issued.MachineID, port, issued.Token
		},
		"an enrollment with a reissued token": func(test *testing.T, hub *testHub) (string, int, string) {
			enrolled := hub.enrollRealAgent(test)
			enrolled.agent.stop()
			return enrolled.machineID, enrolled.port, hub.issueTokenWhileDialing(test, enrolled.machineID).Token
		},
	}
	for name, arrange := range cases {
		test.Run(name, func(test *testing.T) {
			hub := startTestHub(test)
			machineID, port, tokenText := arrange(test, hub)
			issuedBefore := len(hub.auditRecords(test, "agent_certificate.issued"))
			stoppedBefore := hub.loggedTimes(machineID, notDialing)
			fake, _ := pendingFake(test, tokenBytes(test, tokenText))
			// The certificate doesn't arrive: the agent fails the call that
			// delivers it, and stays pending.
			fake.completeError = status.Error(codes.Unavailable, "interrupted")
			// The waits the dialer had taken when the delivery failed, and
			// when it next asked the agent to enroll.
			var waitsAtFailure, waitsAtNextBegin atomic.Int64
			fake.onComplete = func() { waitsAtFailure.Store(int64(len(hub.waits.all()))) }
			answer := fake.begin
			var timesAsked atomic.Int64
			fake.begin = func() (*agentprotocol.BeginEnrollmentResponse, error) {
				if timesAsked.Add(1) == 2 {
					waitsAtNextBegin.Store(int64(len(hub.waits.all())))
				}
				return answer()
			}
			listener, _ := listenOn(test, port)
			stopFake := serveFakeAgent(test, fake, listener)

			hub.eventually(test, "the hub stops dialing the machine", func() bool {
				return hub.loggedTimes(machineID, notDialing) > stoppedBefore
			})
			time.Sleep(20 * testRedialDelay)
			// Ruled: after a failed delivery the hub redials at once, without
			// waiting.
			if atFailure, atNextBegin := waitsAtFailure.Load(), waitsAtNextBegin.Load(); atFailure != atNextBegin {
				test.Errorf("the dialer took %d waits between the failed delivery and its next attempt, want none", atNextBegin-atFailure)
			}
			// Once to enroll, once to hear the used token.
			if handshakes, asked := fake.handshakeCount(), timesAsked.Load(); handshakes != 2 || asked != 2 {
				test.Errorf("the hub dialed %d times and asked the agent to enroll %d times, want 2 and 2", handshakes, asked)
			}
			issuedEntries := hub.auditRecords(test, "agent_certificate.issued")
			unseenRow, found := hub.currentCertificate(test, machineID)
			if len(issuedEntries) != issuedBefore+1 || !found || issuedEntries[issuedBefore].Details["serial"] != unseenRow.serial {
				test.Fatalf("issued entries %+v and stored certificate (found %v): want the one new certificate audited and current", issuedEntries, found)
			}
			if presentedAt := hub.firstPresentedAt(test, machineID); presentedAt.Valid {
				test.Error("the undelivered certificate is recorded as presented")
			}
			failures := hub.auditRecords(test, "machine.enrollment_failed")
			if len(failures) != 1 || failures[0].Details["reason"] != "tokenUsed" {
				test.Errorf("enrollment failures %+v, want one, for a used token", failures)
			}
			if rejections := hub.auditRecords(test, "machine.certificate_rejected"); len(rejections) != 0 {
				test.Errorf("the pending agent's certificate was audited as rejected: %+v", rejections)
			}
			if usedAt, rejectedAt := hub.tokenTimes(test, machineID); !usedAt.Valid || !rejectedAt.Valid {
				test.Errorf("token used at %v, rejected at %v: want consumed and rejected", usedAt, rejectedAt)
			}
			if state := hub.state(test, machineID); state != machines.StateTokenRejected {
				test.Errorf("state = %s, want tokenRejected", state)
			}

			// A new token starts the dialing again. The old agent, still
			// running with its used token, isn't a rejection of the new one
			// (ruled: a superseded token): nothing more is audited or stored,
			// and the hub keeps dialing.
			reissued := hub.issueToken(test, machineID)
			hub.eventually(test, "the hub keeps asking the old agent", func() bool {
				return fake.callCount(agentprotocol.Agent_BeginEnrollment_FullMethodName) >= 5
			})
			if failures := hub.auditRecords(test, "machine.enrollment_failed"); len(failures) != 1 {
				test.Errorf("%d enrollment failures while the old agent answers, want still 1", len(failures))
			}
			if usedAt, rejectedAt := hub.tokenTimes(test, machineID); usedAt.Valid || rejectedAt.Valid {
				test.Errorf("new token used at %v, rejected at %v: want neither", usedAt, rejectedAt)
			}
			// An agent enrolled with the new token recovers the machine.
			stopFake()
			recovered := hub.serveNewAgent(test, machineID, port, reissued.Token)
			issuedEntries = hub.auditRecords(test, "agent_certificate.issued")
			if len(issuedEntries) != issuedBefore+2 || issuedEntries[issuedBefore+1].Details["replacedSerial"] != unseenRow.serial {
				test.Errorf("issued entries %+v, want one more, replacing serial %s", issuedEntries, unseenRow.serial)
			}
			if row, _ := hub.currentCertificate(test, machineID); !bytes.Equal(row.certificate, recovered.loadState(test).Certificate.Raw) {
				test.Error("the machine's current certificate isn't the one the recovered agent holds")
			}
			if state := hub.state(test, machineID); state != machines.StateUp {
				test.Errorf("state after the new token = %s, want up", state)
			}
		})
	}
}

// AC-12 (settled: the certificate's first presentation): an agent that did
// store its certificate, although the hub never heard so, is enrolled when
// it next presents it. Until then the machine isn't listed as down, and it
// is still dialed after its token has run out.
func TestUnconfirmedCertificateIsConfirmedWhenTheAgentPresentsIt(test *testing.T) {
	hub := startTestHub(test)
	listener, port := listenLoopback(test)
	issued := hub.register(test, loopbackAddress, port)
	key := newKey(test)
	fake, _ := pendingFake(test, tokenBytes(test, issued.Token))
	fake.presented = selfSigned(test, key)
	request := signingRequest(test, key)
	fake.begin = func() (*agentprotocol.BeginEnrollmentResponse, error) {
		return &agentprotocol.BeginEnrollmentResponse{Token: tokenBytes(test, issued.Token), CertificateSigningRequest: request}, nil
	}
	// The agent takes the certificate, but the hub is told the call failed,
	// and the agent is gone from then on: the hub's immediate redial finds
	// nobody.
	fake.completeError = status.Error(codes.Unavailable, "the answer was lost")
	fake.onComplete = func() { fake.refusing.Store(true) }
	stopFake := serveFakeAgent(test, fake, listener)
	hub.eventually(test, "the hub fails to reach the agent after issuing its certificate", func() bool {
		_, found := hub.currentCertificate(test, issued.MachineID)
		return found && hub.loggedFor(issued.MachineID, "the agent wasn't reached")
	})
	stopFake()
	row, _ := hub.currentCertificate(test, issued.MachineID)

	hub.clock.advance(time.Hour)
	waitsBefore := len(hub.waits.all())
	hub.eventually(test, "the hub keeps dialing after the token's expiry", func() bool { return len(hub.waits.all()) >= waitsBefore+3 })
	if state := hub.state(test, issued.MachineID); state != machines.StateAwaitingEnrollment {
		test.Errorf("state = %s, want awaitingEnrollment until the certificate is seen", state)
	}

	holder := &fakeAgent{presented: &tls.Certificate{Certificate: [][]byte{row.certificate}, PrivateKey: key}}
	relistener, _ := listenOn(test, port)
	serveFakeAgent(test, holder, relistener)
	// This agent answers no heartbeat, so the connection is established and
	// the machine stays down.
	hub.eventually(test, "the hub is connected to the agent holding the certificate, and has recorded its first presentation", func() bool {
		return hub.dialer.Connections()[issued.MachineID].Status == machines.ConnectionEstablished &&
			hub.firstPresentedAt(test, issued.MachineID).Valid
	})
	if state := hub.state(test, issued.MachineID); state != machines.StateDown {
		test.Errorf("state = %s, want down", state)
	}
	if failures := hub.auditRecords(test, "machine.enrollment_failed"); len(failures) != 0 {
		test.Errorf("enrollment failures %+v, want none", failures)
	}
}

// AC-13 (ruled in review of task d): on a machine whose certificate was
// issued and never presented, a refusal is final whatever its reason. Such a
// machine is dialed past its token's expiry, so a later token that runs out
// unused and is then presented is refused once: the rejection is stored and
// the hub stops dialing, instead of refusing and auditing at every redial.
func TestRefusalOnAnUnconfirmedMachineIsFinalEvenForAnExpiredToken(test *testing.T) {
	hub := startTestHub(test)
	listener, port := listenLoopback(test)
	issued := hub.register(test, loopbackAddress, port)
	interrupted, _ := pendingFake(test, tokenBytes(test, issued.Token))
	interrupted.completeError = status.Error(codes.Unavailable, "interrupted")
	interrupted.onComplete = func() { interrupted.refusing.Store(true) }
	stopInterrupted := serveFakeAgent(test, interrupted, listener)
	hub.eventually(test, "the hub fails to reach the agent after issuing its certificate", func() bool {
		_, found := hub.currentCertificate(test, issued.MachineID)
		return found && hub.loggedFor(issued.MachineID, "the agent wasn't reached")
	})
	stopInterrupted()

	// A new token, which runs out before the agent that holds it answers.
	reissued := hub.issueTokenWhileDialing(test, issued.MachineID)
	hub.clock.advance(15 * time.Minute)
	late, _ := pendingFake(test, tokenBytes(test, reissued.Token))
	relistener, _ := listenOn(test, port)
	serveFakeAgent(test, late, relistener)

	hub.eventually(test, "the hub stops dialing the machine", func() bool {
		return hub.loggedFor(issued.MachineID, "not dialing: the machine has no certificate and no usable token, or isn't registered")
	})
	time.Sleep(20 * testRedialDelay)
	if handshakes := late.handshakeCount(); handshakes != 1 {
		test.Errorf("the hub dialed the agent with the expired token %d times, want once", handshakes)
	}
	failures := hub.auditRecords(test, "machine.enrollment_failed")
	if len(failures) != 1 || failures[0].Details["reason"] != "tokenExpired" {
		test.Errorf("enrollment failures %+v, want one, for an expired token", failures)
	}
	if _, rejectedAt := hub.tokenTimes(test, issued.MachineID); !rejectedAt.Valid {
		test.Error("the rejection wasn't stored")
	}
	if state := hub.state(test, issued.MachineID); state != machines.StateTokenRejected {
		test.Errorf("state = %s, want tokenRejected", state)
	}
}

// AC-13 (ruled by the owner: a superseded token isn't a rejection): an agent
// still running with the token that a new one replaced hasn't been enrolled
// again yet. The hub writes no rejection and no audit entry and doesn't
// spend the new token; it keeps dialing with backoff and says so in its log
// once, not at every redial. Enrolling the agent with the new token and
// restarting it then enrolls. A token that is neither is wrong, as before.
func TestSupersededTokenDoesNotBurnTheNewOne(test *testing.T) {
	hub := startTestHub(test)
	listener, port := listenLoopback(test)
	first := hub.register(test, loopbackAddress, port)
	// The first token runs out before the agent is started with it.
	hub.clock.advance(15 * time.Minute)
	stateDirectory := test.TempDir()
	enrollAgent(test, stateDirectory, hub.identity.Pin, first.Token)
	oldAgent := serveAgent(test, stateDirectory, listener)

	second := hub.issueToken(test, first.MachineID)
	superseded := "the agent still holds the token before the newest: it hasn't been enrolled again yet"
	waitsBefore := len(hub.waits.all())
	hub.eventually(test, "the hub keeps dialing the agent that holds the old token", func() bool {
		return hub.loggedFor(first.MachineID, superseded) && len(hub.waits.all()) >= waitsBefore+4
	})
	if logged := hub.loggedTimes(first.MachineID, superseded); logged != 1 {
		test.Errorf("the hub logged the superseded token %d times over several redials, want once", logged)
	}
	if failures := hub.auditRecords(test, "machine.enrollment_failed"); len(failures) != 0 {
		test.Errorf("the superseded token was audited as a failure: %+v", failures)
	}
	if usedAt, rejectedAt := hub.tokenTimes(test, first.MachineID); usedAt.Valid || rejectedAt.Valid {
		test.Errorf("new token used at %v, rejected at %v: want neither", usedAt, rejectedAt)
	}
	if _, found := hub.currentCertificate(test, first.MachineID); found {
		test.Error("a certificate was issued for the superseded token")
	}
	if state := hub.state(test, first.MachineID); state != machines.StateAwaitingEnrollment {
		test.Errorf("state = %s, want awaitingEnrollment", state)
	}
	// The backoff advances while it waits: the waits aren't all the first.
	if waits := hub.waits.all(); waits[len(waits)-1] <= time.Second {
		test.Errorf("the last wait was %v, want the backoff advanced", waits[len(waits)-1])
	}
	wantNoToken(test, "the hub's log", hub.logs.String(), first.Token)

	// enroll with the new token, and a restart.
	oldAgent.stop()
	enrollAgent(test, stateDirectory, hub.identity.Pin, second.Token)
	relistener, _ := listenOn(test, port)
	serveAgent(test, stateDirectory, relistener)
	hub.eventually(test, "the hub is connected to the agent enrolled with the new token", func() bool {
		return hub.dialer.Connections()[first.MachineID].Status == machines.ConnectionUp
	})

	// The token before the previous one is simply wrong.
	third := hub.issueToken(test, first.MachineID)
	_ = hub.issueToken(test, first.MachineID)
	for name, token := range map[string]string{"the token before the previous one": second.Token, "the previous token": third.Token} {
		refusal := checkTokenOf(test, hub, first.MachineID, tokenBytes(test, token))
		want := refusalTokenWrong
		if name == "the previous token" {
			want = refusalTokenSuperseded
		}
		if refusal != want {
			test.Errorf("%s: %q, want %q", name, refusal, want)
		}
	}
}

// m2/backup, "After the swap": a token that a restore has ended stays so if the hub's clock is set
// back afterwards, also one that had run out by the clock at the restore. An agent that still
// presents it doesn't burn the new token of its machine.
func TestTokensEndedByARestoreStayEndedWhenTheClockIsSetBack(test *testing.T) {
	hub := newTestHub(test)
	expired := hub.register(test, "expired.example.com", 7475)
	hub.clock.advance(time.Hour)
	unused := hub.register(test, "unused.example.com", 7475)
	endError := database.InTransaction(context.Background(), hub.mainDatabase, func(transaction *sql.Tx) error {
		return machines.EndRestoredTokens(context.Background(), transaction, hub.clock.now())
	})
	if endError != nil {
		test.Fatal(endError)
	}

	hub.clock.advance(-2 * time.Hour)

	for _, ended := range []machines.IssuedToken{expired, unused} {
		if refusal := checkTokenOf(test, hub, ended.MachineID, tokenBytes(test, ended.Token)); refusal != refusalTokenUsed {
			test.Errorf("the token that was valid until %v gives %q, want %q", ended.ExpiresAt, refusal, refusalTokenUsed)
		}
		_ = hub.issueToken(test, ended.MachineID) // only the old one is presented
		if refusal := checkTokenOf(test, hub, ended.MachineID, tokenBytes(test, ended.Token)); refusal != refusalTokenSuperseded {
			test.Errorf("after a new token, the one that was valid until %v gives %q, want %q", ended.ExpiresAt, refusal, refusalTokenSuperseded)
		}
	}
}

// checkTokenOf judges token against the machine's stored hashes, as the
// enrollment transaction does.
func checkTokenOf(test *testing.T, hub *testHub, machineID string, token []byte) refusalReason {
	test.Helper()
	var tokenHash, previousHash []byte
	var expiresAt int64
	var isUsed bool
	scanError := hub.mainDatabase.QueryRowContext(context.Background(),
		"SELECT token_hash, previous_token_hash, token_expires_at, token_used_at IS NOT NULL FROM machines WHERE id = ?", machineID).
		Scan(&tokenHash, &previousHash, &expiresAt, &isUsed)
	if scanError != nil {
		test.Fatal(scanError)
	}
	return checkToken(token, tokenHash, previousHash, isUsed, time.UnixMilli(expiresAt), hub.clock.now())
}

// AC-12 (ruled: a failed first presentation fails the attempt): if the hub
// can't record that the agent presented its certificate, it doesn't keep
// the connection, and the machine isn't listed as enrolled. It records it
// at a later attempt.
func TestConnectionIsNotKeptUnlessTheFirstPresentationIsRecorded(test *testing.T) {
	hub := startTestHub(test)
	hub.execute(test, `
		CREATE TRIGGER refuse_presentation BEFORE UPDATE OF first_presented_at ON agent_certificates
		BEGIN SELECT RAISE(FAIL, 'refused by the test'); END`)
	listener, port := listenLoopback(test)
	issued := hub.register(test, loopbackAddress, port)
	stateDirectory := test.TempDir()
	enrollAgent(test, stateDirectory, hub.identity.Pin, issued.Token)
	serveAgent(test, stateDirectory, listener)

	failed := "recording the certificate's first presentation failed"
	hub.eventually(test, "recording the first presentation has failed at three attempts", func() bool {
		return hub.loggedTimes(issued.MachineID, failed) >= 3
	})
	// Each attempt has a connection until its write has failed.
	hub.eventually(test, "the hub has let go of a connection whose certificate it couldn't record as presented", func() bool {
		return hub.dialer.Connections()[issued.MachineID].Status == machines.ConnectionNone
	})
	if hub.loggedFor(issued.MachineID, "connected to the agent") {
		test.Error("the hub used a connection whose certificate it couldn't record as presented")
	}
	if state := hub.state(test, issued.MachineID); state != machines.StateAwaitingEnrollment {
		test.Errorf("state = %s, want awaitingEnrollment", state)
	}

	hub.execute(test, "DROP TRIGGER refuse_presentation")
	hub.eventually(test, "the hub is connected once it can record the presentation", func() bool {
		return hub.dialer.Connections()[issued.MachineID].Status == machines.ConnectionUp
	})
	if state := hub.state(test, issued.MachineID); state != machines.StateUp {
		test.Errorf("state = %s, want up", state)
	}
}

// AC-13 (ruled: a superseded answer only waits while the current token is
// live): after an interrupted enrollment and a new token, the old agent
// keeps answering with the previous token. Until the new token expires
// nothing is stored. Once it has, the answer is refused as an expired
// token like any other: one audit entry, the rejection stored, and the
// dialing stops rather than going on forever.
func TestSupersededAnswerIsRefusedOnceTheNewTokenHasExpired(test *testing.T) {
	hub := startTestHub(test)
	listener, port := listenLoopback(test)
	issued := hub.register(test, loopbackAddress, port)
	notDialing := "not dialing: the machine has no certificate and no usable token, or isn't registered"
	oldAgent, _ := pendingFake(test, tokenBytes(test, issued.Token))
	oldAgent.completeError = status.Error(codes.Unavailable, "interrupted")
	serveFakeAgent(test, oldAgent, listener)
	hub.eventually(test, "the interrupted enrollment ends with the token rejected", func() bool {
		return hub.loggedTimes(issued.MachineID, notDialing) == 1
	})

	hub.issueToken(test, issued.MachineID)
	beginMethod := agentprotocol.Agent_BeginEnrollment_FullMethodName
	askedBefore := oldAgent.callCount(beginMethod)
	hub.eventually(test, "the hub keeps asking the old agent while the new token is live", func() bool {
		return oldAgent.callCount(beginMethod) >= askedBefore+3
	})
	if failures := hub.auditRecords(test, "machine.enrollment_failed"); len(failures) != 1 {
		test.Fatalf("enrollment failures %+v while the new token is live, want only the interrupted one", failures)
	}
	if usedAt, rejectedAt := hub.tokenTimes(test, issued.MachineID); usedAt.Valid || rejectedAt.Valid {
		test.Fatalf("new token used at %v, rejected at %v while live: want neither", usedAt, rejectedAt)
	}

	hub.clock.advance(15 * time.Minute)
	hub.eventually(test, "the hub stops dialing the machine", func() bool {
		return hub.loggedTimes(issued.MachineID, notDialing) == 2
	})
	askedAtStop := oldAgent.callCount(beginMethod)
	time.Sleep(20 * testRedialDelay)
	if askedAfter := oldAgent.callCount(beginMethod); askedAfter != askedAtStop {
		test.Errorf("the hub asked the old agent %d more times after the rejection", askedAfter-askedAtStop)
	}
	failures := hub.auditRecords(test, "machine.enrollment_failed")
	if len(failures) != 2 || failures[1].Details["reason"] != "tokenExpired" {
		test.Errorf("enrollment failures %+v, want one more, for an expired token", failures)
	}
	if _, rejectedAt := hub.tokenTimes(test, issued.MachineID); !rejectedAt.Valid {
		test.Error("the rejection wasn't stored")
	}
	if state := hub.state(test, issued.MachineID); state != machines.StateTokenRejected {
		test.Errorf("state = %s, want tokenRejected", state)
	}
}
