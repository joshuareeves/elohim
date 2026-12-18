package agents

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"elohim/internal/hub/machines"
	"elohim/internal/shared/agentprotocol"
)

// twoThirdsOfLifetime is when, after it was issued, an agent certificate's
// renewal is due.
const twoThirdsOfLifetime = 20 * 24 * time.Hour

// completionMode is what a renewingAgent does with a delivered certificate.
type completionMode int

const (
	// completionStores: it stores the certificate, presents it from the
	// next handshake and answers.
	completionStores completionMode = iota
	// completionLosesReply: it stores and presents the certificate, and the
	// hub is told the call failed.
	completionLosesReply
	// completionNeverArrives: the connection drops before the certificate
	// arrives. The agent keeps what it had, its renewal key included.
	completionNeverArrives
	// completionAfterRestart: as completionNeverArrives, and the agent has
	// restarted: its renewal key is gone.
	completionAfterRestart
	// completionAcknowledgesOnly: it answers without storing anything, and
	// keeps presenting its old certificate.
	completionAcknowledgesOnly
	// completionStoresAfterHubGaveUp: it waits until the hub has given up on
	// the call, and then stores and presents the certificate all the same,
	// as the real agent must not.
	completionStoresAfterHubGaveUp
)

// renewingAgent is a fake agent that holds an enrolled machine's key and
// certificate and renews them as the real agent does, with every step open
// to the test: it can fail, answer with another signing request, lose a
// reply, or stop in the middle. It answers heartbeats and no report.
type renewingAgent struct {
	fake    *fakeAgent
	answers *heartbeatAnswers
	// listener is what the agent is served on; nil until serve.
	listener *droppingListener
	// stop ends the serving and frees the port; nil until serve.
	stop func()

	mutex sync.Mutex // guards the fields below
	// heldCertificate is the certificate the agent presents, in DER.
	heldCertificate []byte
	heldKey         ed25519.PrivateKey
	// renewalKey is the key of the last BeginRenewal; nil when it was used
	// or lost.
	renewalKey ed25519.PrivateKey
	// beginError fails BeginRenewal while it isn't nil.
	beginError error
	// beforeBegin, when it isn't nil, runs before BeginRenewal is answered.
	beforeBegin func()
	// makeSigningRequest, when it isn't nil, makes BeginRenewal's answer in
	// place of a request for the new key.
	makeSigningRequest func(renewalKey ed25519.PrivateKey) []byte
	completion         completionMode
	// beforeComplete, when it isn't nil, runs when CompleteRenewal arrives,
	// before anything else.
	beforeComplete func()
	// onComplete, when it isn't nil, runs inside CompleteRenewal, after the
	// certificate was stored or not, before the hub gets its answer.
	onComplete func()
	// callsAtComplete is how many RPCs had reached the agent each time
	// CompleteRenewal ran, that call included.
	callsAtComplete []int
}

// change changes how the agent renews from now on. apply only sets fields:
// it runs with the agent's fields locked.
func (renewer *renewingAgent) change(apply func(renewer *renewingAgent)) {
	renewer.mutex.Lock()
	defer renewer.mutex.Unlock()
	apply(renewer)
}

// certificate returns the certificate the agent presents, in DER.
func (renewer *renewingAgent) certificate() []byte {
	renewer.mutex.Lock()
	defer renewer.mutex.Unlock()
	return renewer.heldCertificate
}

func (renewer *renewingAgent) completeCalls() []int {
	renewer.mutex.Lock()
	defer renewer.mutex.Unlock()
	return append([]int(nil), renewer.callsAtComplete...)
}

func (renewer *renewingAgent) begin() (*agentprotocol.BeginRenewalResponse, error) {
	renewer.mutex.Lock()
	beforeBegin := renewer.beforeBegin
	renewer.mutex.Unlock()
	if beforeBegin != nil {
		beforeBegin()
	}
	_, renewalKey, generateError := ed25519.GenerateKey(rand.Reader)
	if generateError != nil {
		return nil, status.Error(codes.Internal, "generating a key failed")
	}
	// Only the fields are read and set under the lock: the test's own
	// function runs after it is released.
	renewer.mutex.Lock()
	beginError := renewer.beginError
	makeSigningRequest := renewer.makeSigningRequest
	if beginError == nil {
		renewer.renewalKey = renewalKey
	}
	renewer.mutex.Unlock()
	if beginError != nil {
		return nil, beginError
	}
	if makeSigningRequest != nil {
		return &agentprotocol.BeginRenewalResponse{CertificateSigningRequest: makeSigningRequest(renewalKey)}, nil
	}
	encodedRequest, createError := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, renewalKey)
	if createError != nil {
		return nil, status.Error(codes.Internal, "creating the signing request failed")
	}
	return &agentprotocol.BeginRenewalResponse{CertificateSigningRequest: encodedRequest}, nil
}

func (renewer *renewingAgent) complete(ctx context.Context, encodedCertificate []byte) error {
	// Nothing below calls out, to the test, the fake or the network, while
	// the agent's fields are locked: what is needed is copied out first.
	callsSoFar := renewer.fake.totalCalls()
	renewer.mutex.Lock()
	renewer.callsAtComplete = append(renewer.callsAtComplete, callsSoFar)
	mode := renewer.completion
	beforeComplete, onComplete := renewer.beforeComplete, renewer.onComplete
	renewer.mutex.Unlock()
	if beforeComplete != nil {
		beforeComplete()
	}
	if mode == completionStoresAfterHubGaveUp {
		<-ctx.Done()
	}

	storing := mode == completionStores || mode == completionLosesReply || mode == completionStoresAfterHubGaveUp
	var newlyHeld *tls.Certificate
	renewer.mutex.Lock()
	if storing && renewer.renewalKey != nil {
		renewer.heldCertificate, renewer.heldKey = encodedCertificate, renewer.renewalKey
		newlyHeld = &tls.Certificate{Certificate: [][]byte{encodedCertificate}, PrivateKey: renewer.heldKey}
	}
	if storing || mode == completionAfterRestart {
		renewer.renewalKey = nil
	}
	renewer.mutex.Unlock()

	if newlyHeld != nil {
		renewer.fake.present(newlyHeld)
	}
	if mode == completionNeverArrives || mode == completionAfterRestart {
		renewer.listener.dropConnections()
	}
	if onComplete != nil {
		onComplete()
	}
	if mode == completionStores || mode == completionAcknowledgesOnly {
		return nil
	}
	// The status text is the agent's: it must reach no log or audit entry.
	return status.Error(codes.Unavailable, reportSecret)
}

// startPatientTestHub is startTestHub for a test that holds a renewal RPC
// open while it looks: the hub waits for each renewal RPC longer than the
// test can run, so a slow machine can't turn the held call into a timeout.
func startPatientTestHub(test *testing.T) *testHub {
	test.Helper()
	hub := newTestHub(test)
	hub.dialer.renewalCallTimeout = 10 * testTimeout
	hub.start(test)
	return hub
}

// takeOverRenewing stops the enrolled machine's real agent and returns a
// renewingAgent that holds its key and certificate, not yet serving.
func (hub *testHub) takeOverRenewing(test *testing.T, enrolled enrolledAgent) *renewingAgent {
	test.Helper()
	state := enrolled.agent.loadState(test)
	enrolled.agent.stop()
	renewer := &renewingAgent{answers: &heartbeatAnswers{}, heldCertificate: state.Certificate.Raw, heldKey: state.PrivateKey}
	renewer.fake = &fakeAgent{
		presented: &tls.Certificate{Certificate: [][]byte{state.Certificate.Raw}, PrivateKey: state.PrivateKey},
		heartbeat: renewer.answers.answer, beginRenewal: renewer.begin, completeRenewal: renewer.complete,
	}
	return renewer
}

// serve serves the agent on the loopback port its machine is registered at,
// which the real agent has left, until the test ends.
func (renewer *renewingAgent) serve(test *testing.T, port int) {
	test.Helper()
	plainListener, _ := listenOn(test, port)
	renewer.listener = &droppingListener{Listener: plainListener}
	renewer.stop = serveFakeAgent(test, renewer.fake, renewer.listener)
}

// enrollRenewingAgent enrolls a machine with the real agent, replaces the
// agent with a renewingAgent holding its key and certificate, and waits
// until the hub holds a connection to that one, with the machine up and
// the wait for its certificate's renewal started.
func (hub *testHub) enrollRenewingAgent(test *testing.T) (enrolledAgent, *renewingAgent) {
	test.Helper()
	enrolled := hub.enrollRealAgent(test)
	// The real agent's connection starts its certificate wait after the
	// machine is up. Counted here, it can't be taken for the renewing
	// agent's, which is waited for below.
	hub.eventually(test, "the real agent's connection started its certificate wait", func() bool {
		return hub.certificateWaits.startedCount() > 0
	})
	renewer := hub.takeOverRenewing(test, enrolled)
	waitsBefore := hub.certificateWaits.startedCount()
	renewer.serve(test, enrolled.port)
	hub.awaitHeldConnection(test, enrolled.machineID, waitsBefore)
	return enrolled, renewer
}

// awaitHeldConnection waits until the machine is up on a connection that
// started its certificate wait after waitsBefore waits had been started.
func (hub *testHub) awaitHeldConnection(test *testing.T, machineID string, waitsBefore int) {
	test.Helper()
	hub.eventually(test, "the hub holds a connection and waits for its certificate's renewal", func() bool {
		return hub.dialer.Connections()[machineID] == machines.ConnectionUp && hub.certificateWaits.startedCount() > waitsBefore
	})
}

// makeRenewalDue moves the hub's clock to two-thirds of the lifetime of the
// machine's current certificate and ends the held connection's certificate
// wait, so the hub renews now.
func (hub *testHub) makeRenewalDue(test *testing.T, machineID string) {
	test.Helper()
	row, found := hub.currentCertificate(test, machineID)
	if !found {
		test.Fatalf("machine %s has no current certificate", machineID)
	}
	dueAt := time.UnixMilli(row.notBefore).Add(twoThirdsOfLifetime)
	hub.clock.advance(dueAt.Sub(hub.clock.now()))
	hub.certificateWaits.endLast()
}

// eventuallyEndingWaits is eventually, with the newest certificate wait
// ended at every look: whatever the hub's clock has made due happens,
// whichever connection is waiting for it.
func (hub *testHub) eventuallyEndingWaits(test *testing.T, what string, condition func() bool) {
	test.Helper()
	hub.eventually(test, what, func() bool {
		if condition() {
			return true
		}
		if hub.certificateWaits.startedCount() > 0 {
			hub.certificateWaits.endLast()
		}
		return false
	})
}

// certificateRows reads the machine's stored certificates by role.
func (hub *testHub) certificateRows(test *testing.T, machineID string) map[string]storedCertificateRow {
	test.Helper()
	rows, queryError := hub.mainDatabase.QueryContext(context.Background(), `
		SELECT role, certificate, fingerprint, serial, not_before, not_after, agent_ca_id
		FROM agent_certificates WHERE machine_id = ?`, machineID)
	if queryError != nil {
		test.Fatal(queryError)
	}
	defer func() {
		if closeError := rows.Close(); closeError != nil {
			test.Error(closeError)
		}
	}()
	byRole := map[string]storedCertificateRow{}
	for rows.Next() {
		var role string
		var row storedCertificateRow
		if scanError := rows.Scan(&role, &row.certificate, &row.fingerprint, &row.serial, &row.notBefore, &row.notAfter, &row.agentCAID); scanError != nil {
			test.Fatal(scanError)
		}
		byRole[role] = row
	}
	if rowsError := rows.Err(); rowsError != nil {
		test.Fatal(rowsError)
	}
	return byRole
}

// accepts reports whether the hub would now complete a handshake with an
// agent of the machine that presents the certificate, given in DER: the
// hub's own check, on the machine's record as the dialer reads it.
func (hub *testHub) accepts(test *testing.T, machineID string, encodedCertificate []byte) bool {
	test.Helper()
	machine, found, loadError := loadMachine(context.Background(), hub.mainDatabase, machineID)
	if loadError != nil || !found {
		test.Fatalf("loading machine %s: found %v, %v", machineID, found, loadError)
	}
	certificate, parseError := x509.ParseCertificate(encodedCertificate)
	if parseError != nil {
		test.Fatal(parseError)
	}
	return classifyPeer(machine, hub.dialer.agentCARoots, hub.clock.now(), certificate).failure() == nil
}

// renewalFailures returns the reasons of the audited renewal failures,
// oldest first.
func (hub *testHub) renewalFailures(test *testing.T) []string {
	test.Helper()
	records := hub.auditRecords(test, "machine.renewal_failed")
	reasons := make([]string, 0, len(records))
	for _, record := range records {
		reason, _ := record.Details["reason"].(string)
		reasons = append(reasons, reason)
	}
	return reasons
}

// wantNotEnrolledAgain fails the test if the machine was enrolled a second
// time: a token issued, an enrollment asked of the agent, or a second
// certificate issued for a token.
func (hub *testHub) wantNotEnrolledAgain(test *testing.T, fake *fakeAgent) {
	test.Helper()
	if tokens := hub.auditRecords(test, "machine.token_issued"); len(tokens) != 0 {
		test.Errorf("%d tokens were issued, want none: the machine reconnects without re-enrollment", len(tokens))
	}
	if calls := fake.callCount(agentprotocol.Agent_BeginEnrollment_FullMethodName); calls != 0 {
		test.Errorf("the hub asked the agent to enroll %d times, want never", calls)
	}
	enrollments := 0
	for _, issuedEntry := range hub.auditRecords(test, "agent_certificate.issued") {
		if issuedEntry.Details["reason"] == "enrollment" {
			enrollments++
		}
	}
	if enrollments != 1 {
		test.Errorf("%d certificates were issued for a token, want only the first", enrollments)
	}
}
