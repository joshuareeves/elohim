package agents

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"elohim/internal/agent"
	"elohim/internal/hub/audit"
	"elohim/internal/hub/machines"
	"elohim/internal/shared/agentprotocol"
)

// Tests for spec m1/agent-enrollment, AC 18 to 21: renewal. They move the
// hub's clock by hand and end its certificate waits themselves.

const renewalFailedMessage = "renewing the agent's certificate failed"

// AC-18, AC-19, AC-21: at two-thirds of the certificate's lifetime, and not
// a second before, the hub has the real agent renew. The agent generates a
// new key and stores it with the new certificate; the hub closes the
// connection and redials at once; the agent presents the new certificate,
// which becomes the machine's current one, and the old one is no longer
// accepted. The issued certificate is audited with the machine's ID and
// name, its serial, its expiry and the reason "renewal".
func TestHubRenewsACertificateAtTwoThirdsOfItsLifetime(test *testing.T) {
	hub := startTestHub(test)
	enrolled := hub.enrollRealAgent(test)
	hub.eventually(test, "the connection waits for its certificate's renewal", func() bool {
		return hub.certificateWaits.startedCount() == 1
	})
	if delay := hub.certificateWaits.lastDelay(); delay != twoThirdsOfLifetime {
		test.Errorf("the hub waits %v to renew a new certificate, want 20 days: two-thirds of 30", delay)
	}
	oldState := enrolled.agent.loadState(test)
	oldRow, _ := hub.currentCertificate(test, enrolled.machineID)

	// A second before it is due, a wait that ends changes nothing.
	hub.clock.advance(twoThirdsOfLifetime - time.Second)
	hub.certificateWaits.endLast()
	hub.eventually(test, "the hub looked at the certificate and waits again", func() bool {
		return hub.certificateWaits.startedCount() == 2
	})
	if delay := hub.certificateWaits.lastDelay(); delay != time.Second {
		test.Errorf("a second before the renewal is due the hub waits %v, want 1 s", delay)
	}
	if rows := hub.certificateRows(test, enrolled.machineID); len(rows) != 1 || len(hub.auditRecords(test, "agent_certificate.issued")) != 1 {
		test.Fatalf("the hub renewed before two-thirds of the lifetime: certificates %d", len(rows))
	}

	dialWaitsBefore := len(hub.waits.all())
	hub.clock.advance(time.Second)
	renewedAt := hub.clock.now()
	hub.certificateWaits.endLast()
	hub.eventually(test, "the agent presented its renewed certificate and the machine is up again", func() bool {
		row, _ := hub.currentCertificate(test, enrolled.machineID)
		return !bytes.Equal(row.certificate, oldRow.certificate) && hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionUp &&
			hub.certificateWaits.startedCount() == 3
	})

	// The agent stored the new key and certificate together, and presents
	// them.
	newState := enrolled.agent.loadState(test)
	rows := hub.certificateRows(test, enrolled.machineID)
	newRow := rows[string(roleCurrent)]
	if len(rows) != 1 || !bytes.Equal(newRow.certificate, newState.Certificate.Raw) {
		test.Errorf("the hub holds %d certificates, want one: the current one the agent now holds", len(rows))
	}
	if newState.PrivateKey.Equal(oldState.PrivateKey) {
		test.Error("the agent renewed with its old key")
	}
	if !bytes.Equal(newState.UsedTokenHash, oldState.UsedTokenHash) || newState.HubPin != oldState.HubPin {
		test.Error("the renewal changed the agent's hub pin or used token's hash")
	}
	if presentedAt := hub.firstPresentedAt(test, enrolled.machineID); !presentedAt.Valid || presentedAt.Int64 != renewedAt.UnixMilli() {
		test.Errorf("the renewed certificate's first presentation is %v, want recorded at the promotion", presentedAt)
	}
	if newRow.notBefore != renewedAt.UnixMilli() || newRow.notAfter != renewedAt.Add(30*24*time.Hour).UnixMilli() {
		test.Errorf("the renewed certificate is valid %d to %d, want 30 days from the renewal", newRow.notBefore, newRow.notAfter)
	}
	if delay := hub.certificateWaits.lastDelay(); delay != twoThirdsOfLifetime {
		test.Errorf("after the renewal the hub waits %v to renew again, want 20 days", delay)
	}

	// The hub closed the connection itself and redialed at once.
	if !hub.loggedWith(enrolled.machineID, "the machine is down", `"cause":"renewed"`) {
		test.Error("the renewal's close wasn't logged with the cause \"renewed\"")
	}
	if dialWaits := len(hub.waits.all()); dialWaits != dialWaitsBefore {
		test.Errorf("the hub waited %d times before redialing after the renewal, want it to redial at once", dialWaits-dialWaitsBefore)
	}
	if !hub.loggedFor(enrolled.machineID, "the agent presented its renewed certificate: it is now the machine's current one") {
		test.Error("the promotion wasn't logged")
	}

	// AC-21: the audit entry.
	issuedEntries := hub.auditRecords(test, "agent_certificate.issued")
	if len(issuedEntries) != 2 {
		test.Fatalf("%d certificates audited as issued, want 2: the enrollment's and the renewal's", len(issuedEntries))
	}
	renewal := issuedEntries[1]
	if renewal.ActorType != audit.ActorSystem || renewal.Result != audit.ResultSuccess || renewal.TargetType != "machine" ||
		renewal.TargetID != enrolled.machineID || renewal.TargetName != "Test machine" {
		test.Errorf("the renewal's audit entry %+v, want the system's success on the machine, by ID and name", renewal.Entry)
	}
	wantDetails := map[string]any{
		"reason": "renewal", "serial": newRow.serial, "expiresAt": float64(newRow.notAfter), "fingerprint": newRow.fingerprint,
		"agentCaId": hub.agentCA.ID, "replacedSerial": oldRow.serial,
	}
	if len(renewal.Details) != len(wantDetails) {
		test.Errorf("the renewal's audit details %+v, want exactly %+v", renewal.Details, wantDetails)
	}
	for name, want := range wantDetails {
		if renewal.Details[name] != want {
			test.Errorf("the renewal's audit detail %s = %v, want %v", name, renewal.Details[name], want)
		}
	}
	if failures := hub.renewalFailures(test); len(failures) != 0 {
		test.Errorf("renewal failures audited: %v, want none", failures)
	}

	// AC-19: the replaced certificate, with its key, is no longer accepted.
	enrolled.agent.stop()
	oldDirectory := test.TempDir()
	if saveError := agent.SaveState(oldDirectory, oldState); saveError != nil {
		test.Fatal(saveError)
	}
	listener, _ := listenOn(test, enrolled.port)
	serveAgent(test, oldDirectory, listener)
	hub.eventually(test, "the replaced certificate is rejected, and that is audited", func() bool {
		rejections := hub.auditRecords(test, "machine.certificate_rejected")
		return hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionCertificateRejected && len(rejections) == 1
	})
	rejection := hub.auditRecords(test, "machine.certificate_rejected")[0]
	if rejection.Details["reason"] != "notCurrent" || rejection.Details["fingerprint"] != oldRow.fingerprint {
		test.Errorf("rejection %+v, want the replaced certificate refused as not current", rejection.Details)
	}
}

// AC-18 (settled: the trigger): a machine that was down when its renewal
// came due renews on its next connection, after its first heartbeat, with
// no wait.
func TestMachineThatWasDownWhenItsRenewalCameDueRenewsOnItsNextConnection(test *testing.T) {
	hub := startTestHub(test)
	enrolled := hub.enrollRealAgent(test)
	oldRow, _ := hub.currentCertificate(test, enrolled.machineID)
	enrolled.agent.stop()
	hub.eventually(test, "the machine is down", func() bool { return hub.state(test, enrolled.machineID) == machines.StateDown })

	hub.clock.advance(25 * 24 * time.Hour)
	waitsBefore := hub.certificateWaits.startedCount()
	listener, _ := listenOn(test, enrolled.port)
	restartedAgent := serveAgent(test, enrolled.agent.stateDirectory, listener)
	hub.eventually(test, "the certificate was renewed on the next connection, and the machine is up", func() bool {
		row, _ := hub.currentCertificate(test, enrolled.machineID)
		return !bytes.Equal(row.certificate, oldRow.certificate) && hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionUp
	})
	if delay := hub.certificateWaits.delayAt(waitsBefore); delay != 0 {
		test.Errorf("the connection waited %v to renew a certificate past two-thirds of its lifetime, want no wait", delay)
	}
	newRow, _ := hub.currentCertificate(test, enrolled.machineID)
	if state := restartedAgent.loadState(test); !bytes.Equal(state.Certificate.Raw, newRow.certificate) {
		test.Error("the agent doesn't hold the machine's renewed certificate")
	}
	issuedEntries := hub.auditRecords(test, "agent_certificate.issued")
	if len(issuedEntries) != 2 || issuedEntries[1].Details["reason"] != "renewal" {
		test.Errorf("issued entries %+v, want a second one, for a renewal", issuedEntries)
	}
	// The renewal came after the connection's first heartbeat.
	if lastSeen := hub.lastSeen(test, enrolled.machineID); lastSeen == nil || !lastSeen.Equal(hub.clock.now()) {
		test.Errorf("last seen is %v, want the reconnection's heartbeat", lastSeen)
	}
}

// AC-18: a failed renewal is retried with backoff, from 1 second doubling
// to a minute with jitter, on the connection it failed on, which stays up.
// Each failure is logged; it is audited when renewals start to fail and
// again only when the reason changes. Nothing the agent says reaches the
// log or the audit entry. A promotion starts the backoff and the
// deduplication over.
func TestFailedRenewalIsRetriedWithBackoffLoggedAndAudited(test *testing.T) {
	hub := startTestHub(test)
	enrolled, renewer := hub.enrollRenewingAgent(test)
	oldRow, _ := hub.currentCertificate(test, enrolled.machineID)
	renewer.change(func(renewer *renewingAgent) { renewer.beginError = status.Error(codes.Unavailable, reportSecret) })
	handshakesBefore := renewer.fake.handshakeCount()

	// failRenewal ends the connection's wait, waits for the renewal to have
	// failed and returns how long the hub then waits before the next.
	failures := 0
	failRenewal := func() time.Duration {
		test.Helper()
		failures++
		waitsBefore := hub.certificateWaits.startedCount()
		hub.certificateWaits.endLast()
		hub.eventually(test, "the renewal failed and the hub waits to retry", func() bool {
			return hub.loggedTimes(enrolled.machineID, renewalFailedMessage) == failures && hub.certificateWaits.startedCount() == waitsBefore+1
		})
		return hub.certificateWaits.lastDelay()
	}
	wantBackoff := func(delay, nominal time.Duration) {
		test.Helper()
		if delay > nominal || delay < nominal*8/10 {
			test.Errorf("after %d failed renewals the hub waits %v, want %v less at most 20%% jitter", failures, delay, nominal)
		}
	}

	hub.clock.advance(twoThirdsOfLifetime)
	delay := failRenewal()
	wantBackoff(delay, time.Second)

	// Before the backoff has passed, a wait that ends renews nothing.
	waitsBeforeEarlyLook := hub.certificateWaits.startedCount()
	hub.certificateWaits.endLast()
	hub.eventually(test, "the hub waits again", func() bool { return hub.certificateWaits.startedCount() == waitsBeforeEarlyLook+1 })
	if calls := renewer.fake.callCount(agentprotocol.Agent_BeginRenewal_FullMethodName); calls != 1 {
		test.Fatalf("the hub began %d renewals before the backoff had passed, want 1", calls)
	}

	for _, nominal := range []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, time.Minute, time.Minute} {
		hub.clock.advance(delay)
		delay = failRenewal()
		wantBackoff(delay, nominal)
	}

	if handshakes := renewer.fake.handshakeCount(); handshakes != handshakesBefore {
		test.Errorf("the hub redialed %d times over failed renewals, want the connection kept", handshakes-handshakesBefore)
	}
	if state := hub.state(test, enrolled.machineID); state != machines.StateUp {
		test.Errorf("state = %s while renewals fail, want up", state)
	}
	if calls := renewer.fake.callCount(agentprotocol.Agent_CompleteRenewal_FullMethodName); calls != 0 {
		test.Errorf("the hub delivered %d certificates, want none", calls)
	}
	failureEntries := hub.auditRecords(test, "machine.renewal_failed")
	if len(failureEntries) != 1 {
		test.Fatalf("%d renewal failures audited after %d failures for one reason, want 1", len(failureEntries), failures)
	}
	entry := failureEntries[0]
	if entry.ActorType != audit.ActorSystem || entry.Result != audit.ResultFailure || entry.TargetType != "machine" ||
		entry.TargetID != enrolled.machineID || entry.TargetName != "Test machine" {
		test.Errorf("the failure's audit entry %+v, want the system's failure on the machine", entry.Entry)
	}
	wantDetails := map[string]any{
		"reason": "beginFailed", "fingerprint": oldRow.fingerprint, "address": loopbackAddress, "port": float64(enrolled.port),
	}
	if len(entry.Details) != len(wantDetails) {
		test.Errorf("the failure's audit details %+v, want exactly %+v", entry.Details, wantDetails)
	}
	for name, want := range wantDetails {
		if entry.Details[name] != want {
			test.Errorf("the failure's audit detail %s = %v, want %v", name, entry.Details[name], want)
		}
	}
	if !hub.loggedWith(enrolled.machineID, renewalFailedMessage, `"reason":"beginFailed","code":"Unavailable"`) {
		test.Error("the failure wasn't logged with its reason and gRPC code")
	}

	// Another reason is audited once more.
	renewer.change(func(renewer *renewingAgent) {
		renewer.beginError = nil
		renewer.makeSigningRequest = func(ed25519.PrivateKey) []byte { return []byte(reportSecret) }
	})
	for range 2 {
		hub.clock.advance(delay)
		delay = failRenewal()
	}
	if reasons := hub.renewalFailures(test); len(reasons) != 2 || reasons[1] != "signingRequestMalformed" {
		test.Errorf("audited failures %v, want a second entry when the reason changed, and one only", reasons)
	}
	if strings.Contains(hub.logs.String(), reportSecret) || strings.Contains(hub.wholeAuditLog(test), reportSecret) {
		test.Error("the agent's status text or signing request reached the hub's log or the audit log")
	}

	// The next one succeeds: the agent presents the new certificate.
	renewer.change(func(renewer *renewingAgent) { renewer.makeSigningRequest = nil })
	hub.clock.advance(delay)
	waitsBefore := hub.certificateWaits.startedCount()
	hub.certificateWaits.endLast()
	hub.eventually(test, "the retried renewal succeeded and its certificate is current", func() bool {
		row, _ := hub.currentCertificate(test, enrolled.machineID)
		return bytes.Equal(row.certificate, renewer.certificate()) && !bytes.Equal(row.certificate, oldRow.certificate)
	})
	hub.awaitHeldConnection(test, enrolled.machineID, waitsBefore)
	if reasons := hub.renewalFailures(test); len(reasons) != 2 {
		test.Errorf("audited failures %v after a success, want the two from before", reasons)
	}
	hub.wantNotEnrolledAgain(test, renewer.fake)

	// The promotion started both over: the first failure of the next
	// certificate's renewal is audited, and retried after 1 second.
	renewer.change(func(renewer *renewingAgent) {
		renewer.makeSigningRequest = func(ed25519.PrivateKey) []byte { return []byte(reportSecret) }
	})
	hub.clock.advance(twoThirdsOfLifetime)
	delay = failRenewal()
	wantBackoff(delay, time.Second)
	if reasons := hub.renewalFailures(test); len(reasons) != 3 || reasons[2] != "signingRequestMalformed" {
		test.Errorf("audited failures %v, want a third: the same reason, after a success", reasons)
	}
}

// AC-18 (settled: the renewal's signing request): the request must parse,
// be for an Ed25519 key, carry a valid signature, and hold a key the hub
// has certified for the machine in no stored certificate. A bad one is a
// failed renewal with its own reason: no certificate is issued, nothing is
// delivered, and the machine keeps its certificate and stays up.
func TestRenewalRefusesABadSigningRequest(test *testing.T) {
	validRequest := func(test *testing.T, signer any) []byte {
		test.Helper()
		encodedRequest, createError := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, signer)
		if createError != nil {
			test.Fatal(createError)
		}
		return encodedRequest
	}
	cases := map[string]struct {
		// makeRequest returns the agent's answer; heldKey is the key of the
		// certificate it presents.
		makeRequest func(test *testing.T, heldKey ed25519.PrivateKey) []byte
		wantReason  string
	}{
		"not a signing request": {
			makeRequest: func(*testing.T, ed25519.PrivateKey) []byte { return []byte("not a signing request") },
			wantReason:  "signingRequestMalformed",
		},
		"nothing": {
			makeRequest: func(*testing.T, ed25519.PrivateKey) []byte { return nil },
			wantReason:  "signingRequestMalformed",
		},
		"for a key that isn't Ed25519": {
			makeRequest: func(test *testing.T, _ ed25519.PrivateKey) []byte {
				otherKey, generateError := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
				if generateError != nil {
					test.Fatal(generateError)
				}
				return validRequest(test, otherKey)
			},
			wantReason: "signingRequestKeyNotEd25519",
		},
		"with a signature that doesn't verify": {
			makeRequest: func(test *testing.T, _ ed25519.PrivateKey) []byte {
				encodedRequest := validRequest(test, newKey(test))
				// The signature is the request's last field.
				encodedRequest[len(encodedRequest)-1] ^= 0x01
				return encodedRequest
			},
			wantReason: "signingRequestBadSignature",
		},
		"for the key of the current certificate": {
			makeRequest: func(test *testing.T, heldKey ed25519.PrivateKey) []byte { return validRequest(test, heldKey) },
			wantReason:  "keyAlreadyCertified",
		},
	}
	for name, badRequest := range cases {
		test.Run(name, func(test *testing.T) {
			hub := startTestHub(test)
			enrolled, renewer := hub.enrollRenewingAgent(test)
			oldRow, _ := hub.currentCertificate(test, enrolled.machineID)
			encodedRequest := badRequest.makeRequest(test, renewer.heldKey)
			renewer.change(func(renewer *renewingAgent) {
				renewer.makeSigningRequest = func(ed25519.PrivateKey) []byte { return encodedRequest }
			})

			hub.makeRenewalDue(test, enrolled.machineID)
			hub.eventually(test, "the renewal's failure is audited", func() bool { return len(hub.renewalFailures(test)) == 1 })
			if reasons := hub.renewalFailures(test); reasons[0] != badRequest.wantReason {
				test.Errorf("the failure's reason is %s, want %s", reasons[0], badRequest.wantReason)
			}
			rows := hub.certificateRows(test, enrolled.machineID)
			if len(rows) != 1 || !bytes.Equal(rows[string(roleCurrent)].certificate, oldRow.certificate) {
				test.Errorf("the hub holds %d certificates after a refused request, want the current one only, unchanged", len(rows))
			}
			if issuedEntries := hub.auditRecords(test, "agent_certificate.issued"); len(issuedEntries) != 1 {
				test.Errorf("%d certificates audited as issued, want the enrollment's only", len(issuedEntries))
			}
			if calls := renewer.fake.callCount(agentprotocol.Agent_CompleteRenewal_FullMethodName); calls != 0 {
				test.Errorf("the hub delivered %d certificates, want none", calls)
			}
			if state := hub.state(test, enrolled.machineID); state != machines.StateUp {
				test.Errorf("state = %s, want up still", state)
			}
		})
	}
}

// AC-18 (settled: the renewal's signing request): the key of the machine's
// pending certificate is refused too. A certificate that was issued and
// never delivered is replaced by the next renewal, for another key, and its
// audit entry names the one it replaced.
func TestRenewalRefusesTheKeyOfThePendingCertificate(test *testing.T) {
	hub := startTestHub(test)
	enrolled, renewer := hub.enrollRenewingAgent(test)
	oldRow, _ := hub.currentCertificate(test, enrolled.machineID)
	// The agent answers every BeginRenewal with a request for one key.
	repeatedRequest := signingRequest(test, newKey(test))
	renewer.change(func(renewer *renewingAgent) {
		renewer.completion = completionNeverArrives
		renewer.makeSigningRequest = func(ed25519.PrivateKey) []byte { return repeatedRequest }
	})

	waitsBefore := hub.certificateWaits.startedCount()
	hub.makeRenewalDue(test, enrolled.machineID)
	hub.eventually(test, "the undelivered certificate's failure is audited", func() bool { return len(hub.renewalFailures(test)) == 1 })
	hub.awaitHeldConnection(test, enrolled.machineID, waitsBefore)
	pendingRow, hasPending := hub.certificateRows(test, enrolled.machineID)[string(rolePending)]
	if !hasPending {
		test.Fatal("the hub holds no pending certificate after an undelivered renewal")
	}

	// The agent answers with the same key again.
	hub.clock.advance(time.Second)
	waitsBefore = hub.certificateWaits.startedCount()
	hub.certificateWaits.endLast()
	// The backoff is counted from the renewal's end, after the audit entry.
	hub.eventually(test, "the second renewal's failure is audited and the hub waits to retry", func() bool {
		return len(hub.renewalFailures(test)) == 2 && hub.certificateWaits.startedCount() > waitsBefore
	})
	if reasons := hub.renewalFailures(test); reasons[0] != "deliveryFailed" || reasons[1] != "keyAlreadyCertified" {
		test.Errorf("audited failures %v, want an undelivered certificate and then a key already certified", reasons)
	}
	rows := hub.certificateRows(test, enrolled.machineID)
	if !bytes.Equal(rows[string(rolePending)].certificate, pendingRow.certificate) || !bytes.Equal(rows[string(roleCurrent)].certificate, oldRow.certificate) {
		test.Error("a refused signing request changed the machine's certificates")
	}

	// With a new key, the pending certificate is replaced.
	renewer.change(func(renewer *renewingAgent) {
		renewer.makeSigningRequest = nil
		renewer.completion = completionStores
	})
	hub.clock.advance(2 * time.Second)
	hub.eventuallyEndingWaits(test, "the next renewal's certificate is current", func() bool {
		row, _ := hub.currentCertificate(test, enrolled.machineID)
		return bytes.Equal(row.certificate, renewer.certificate()) && !bytes.Equal(row.certificate, oldRow.certificate) &&
			hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionUp
	})
	issuedEntries := hub.auditRecords(test, "agent_certificate.issued")
	if len(issuedEntries) != 3 {
		test.Fatalf("%d certificates audited as issued, want 3", len(issuedEntries))
	}
	if _, named := issuedEntries[1].Details["replacedPendingSerial"]; named || issuedEntries[1].Details["serial"] != pendingRow.serial {
		test.Errorf("the first renewal's entry %+v, want the pending certificate's, replacing no pending one", issuedEntries[1].Details)
	}
	if lastDetails := issuedEntries[2].Details; lastDetails["replacedPendingSerial"] != pendingRow.serial || lastDetails["replacedSerial"] != oldRow.serial {
		test.Errorf("the last renewal's entry %+v, want it to name the pending certificate %s it replaced", lastDetails, pendingRow.serial)
	}
	if hub.accepts(test, enrolled.machineID, pendingRow.certificate) {
		test.Error("the hub still accepts the pending certificate that was replaced")
	}
}

// AC-18, AC-19 (settled: the renewal backoff): an agent that takes each
// renewed certificate and never presents it isn't issued certificates
// without pause. Each renewal closes the connection once, and the next
// waits out the renewal backoff, which only a promotion ends.
func TestAgentThatNeverPresentsItsRenewedCertificateWaitsOutTheBackoff(test *testing.T) {
	hub := startTestHub(test)
	enrolled, renewer := hub.enrollRenewingAgent(test)
	oldRow, _ := hub.currentCertificate(test, enrolled.machineID)
	renewer.change(func(renewer *renewingAgent) { renewer.completion = completionAcknowledgesOnly })

	issuedCount := func() int { return len(hub.auditRecords(test, "agent_certificate.issued")) }
	wantNominal := time.Second
	for renewalNumber := 1; renewalNumber <= 4; renewalNumber++ {
		waitsBefore := hub.certificateWaits.startedCount()
		if renewalNumber == 1 {
			hub.makeRenewalDue(test, enrolled.machineID)
		} else {
			hub.certificateWaits.endLast()
		}
		hub.eventually(test, "the certificate was delivered and the hub reconnected", func() bool {
			return issuedCount() == 1+renewalNumber && len(renewer.completeCalls()) == renewalNumber
		})
		// The agent presents its old certificate on the new connection,
		// whose wait is the backoff's.
		hub.awaitHeldConnection(test, enrolled.machineID, waitsBefore)
		delay := hub.certificateWaits.lastDelay()
		if delay > wantNominal || delay < wantNominal*8/10 {
			test.Errorf("after renewal %d went unpresented the hub waits %v, want %v less at most 20%% jitter", renewalNumber, delay, wantNominal)
		}

		// Until the backoff has passed, nothing more is issued.
		hub.certificateWaits.endLast()
		hub.eventually(test, "the hub waits again", func() bool { return hub.certificateWaits.startedCount() > waitsBefore+1 })
		if count := issuedCount(); count != 1+renewalNumber {
			test.Fatalf("%d certificates issued before the backoff had passed, want %d", count, 1+renewalNumber)
		}
		hub.clock.advance(delay)
		wantNominal *= 2
	}
	if failures := hub.renewalFailures(test); len(failures) != 0 {
		test.Errorf("audited failures %v, want none: every certificate was delivered", failures)
	}
	rows := hub.certificateRows(test, enrolled.machineID)
	if !bytes.Equal(rows[string(roleCurrent)].certificate, oldRow.certificate) || len(rows) != 2 {
		test.Error("the machine's current certificate changed, or no pending one is kept, though the agent never presented a renewed one")
	}
	if !hub.accepts(test, enrolled.machineID, oldRow.certificate) {
		test.Error("the hub no longer accepts the certificate the agent holds")
	}
}

// AC-19: renewal survives interruption at each step. After the
// interruption the hub accepts exactly the certificates it should: the
// current one always, and the newly issued one from the moment it is
// committed. Once the fault is gone the machine is renewed and up again
// without being enrolled a second time, and the replaced certificate is no
// longer accepted.
func TestRenewalSurvivesInterruptionAtEachStep(test *testing.T) {
	const promotionFailedMessage = "making the renewed certificate the machine's current one failed"
	// isRetryAwaited reports whether a renewal has failed and the hub waits on
	// a connection to the agent, the same or a new one, to try again. The
	// failure's audit entry alone comes before the backoff is counted, and
	// before a connection it ends is over.
	isRetryAwaited := func(test *testing.T, hub *testHub, machineID string, waitsBefore int) bool {
		test.Helper()
		return len(hub.renewalFailures(test)) == 1 && hub.certificateWaits.startedCount() > waitsBefore &&
			hub.dialer.Connections()[machineID].Status == machines.ConnectionUp
	}
	hubGaveUp, certificateStored := make(chan struct{}), make(chan struct{})
	cases := map[string]struct {
		// interrupt arranges the interruption before the renewal is due.
		interrupt func(test *testing.T, hub *testHub, renewer *renewingAgent)
		// interrupted reports whether the interruption has happened and the
		// hub is done with the renewal. waitsBefore is how many certificate
		// waits it had started before the renewal.
		interrupted func(test *testing.T, hub *testHub, machineID string, waitsBefore int) bool
		// wantFailures are the reasons audited by then.
		wantFailures []string
		// wantPending says the hub then holds, and accepts, a newly issued
		// certificate beside the current one.
		wantPending bool
		// wantCompleteCalls is how often CompleteRenewal reached the agent.
		wantCompleteCalls int
		// heal removes the fault.
		heal func(test *testing.T, hub *testHub, renewer *renewingAgent)
		// renewalCallTimeout, when it isn't zero, replaces how long the hub
		// waits for each renewal RPC.
		renewalCallTimeout time.Duration
	}{
		"BeginRenewal fails": {
			interrupt: func(_ *testing.T, _ *testHub, renewer *renewingAgent) {
				renewer.change(func(renewer *renewingAgent) { renewer.beginError = status.Error(codes.Unavailable, reportSecret) })
			},
			interrupted:  isRetryAwaited,
			wantFailures: []string{"beginFailed"},
			heal: func(_ *testing.T, _ *testHub, renewer *renewingAgent) {
				renewer.change(func(renewer *renewingAgent) { renewer.beginError = nil })
			},
		},
		"storing the certificate fails after begin": {
			interrupt: func(test *testing.T, hub *testHub, _ *renewingAgent) {
				hub.execute(test, `
					CREATE TRIGGER refuse_certificate BEFORE INSERT ON agent_certificates
					BEGIN SELECT RAISE(ABORT, 'refused by the test'); END`)
			},
			interrupted:  isRetryAwaited,
			wantFailures: []string{"issuingFailed"},
			heal: func(test *testing.T, hub *testHub, _ *renewingAgent) {
				hub.execute(test, "DROP TRIGGER refuse_certificate")
			},
		},
		"auditing the certificate fails after begin": {
			interrupt: func(test *testing.T, hub *testHub, _ *renewingAgent) {
				hub.executeOnAudit(test, `
					CREATE TRIGGER refuse_issued BEFORE INSERT ON audit_entries WHEN NEW.action = 'agent_certificate.issued'
					BEGIN SELECT RAISE(ABORT, 'refused by the test'); END`)
			},
			interrupted:  isRetryAwaited,
			wantFailures: []string{"issuingFailed"},
			heal: func(test *testing.T, hub *testHub, _ *renewingAgent) {
				hub.executeOnAudit(test, "DROP TRIGGER refuse_issued")
			},
		},
		"the certificate is committed and CompleteRenewal never arrives": {
			interrupt: func(_ *testing.T, _ *testHub, renewer *renewingAgent) {
				renewer.change(func(renewer *renewingAgent) { renewer.completion = completionNeverArrives })
			},
			interrupted:  isRetryAwaited,
			wantFailures: []string{"deliveryFailed"}, wantPending: true, wantCompleteCalls: 1,
			heal: func(_ *testing.T, _ *testHub, renewer *renewingAgent) {
				renewer.change(func(renewer *renewingAgent) { renewer.completion = completionStores })
			},
		},
		"the agent stores the certificate and the reply is lost": {
			interrupt: func(_ *testing.T, _ *testHub, renewer *renewingAgent) {
				renewer.change(func(renewer *renewingAgent) {
					renewer.completion = completionLosesReply
					// The agent is gone until the test has looked.
					renewer.onComplete = func() { renewer.fake.refusing.Store(true) }
				})
			},
			interrupted: func(test *testing.T, hub *testHub, machineID string, _ int) bool {
				return len(hub.renewalFailures(test)) == 1 && hub.loggedFor(machineID, "the agent wasn't reached")
			},
			wantFailures: []string{"deliveryFailed"}, wantPending: true, wantCompleteCalls: 1,
			heal: func(_ *testing.T, _ *testHub, renewer *renewingAgent) { renewer.fake.refusing.Store(false) },
		},
		// Settled in review: a delivery the hub gave up on. This agent stores
		// it all the same, as the real agent must not; the hub's pending
		// certificate covers that. It doesn't go by its call's context: the
		// deadline reaches the agent too, which could then answer before the hub
		// has given up.
		"the agent stores the certificate after the hub gave up": {
			// It covers BeginRenewal too: long enough that only the held
			// CompleteRenewal runs into it.
			renewalCallTimeout: time.Second,
			interrupt: func(test *testing.T, _ *testHub, renewer *renewingAgent) {
				renewer.change(func(renewer *renewingAgent) {
					renewer.completion = completionLosesReply
					// The agent is gone until the test has looked.
					renewer.beforeComplete = func() {
						renewer.fake.refusing.Store(true)
						select {
						case <-hubGaveUp:
						case <-test.Context().Done():
						}
					}
					// Once: a second delivery fails the test rather than
					// panicking in the fake's handler.
					renewer.onComplete = sync.OnceFunc(func() { close(certificateStored) })
				})
			},
			interrupted: func(test *testing.T, hub *testHub, machineID string, _ int) bool {
				return len(hub.renewalFailures(test)) == 1 && hub.loggedFor(machineID, "the agent wasn't reached") &&
					hub.loggedWith(machineID, renewalFailedMessage, `"reason":"deliveryFailed","code":"DeadlineExceeded"`)
			},
			wantFailures: []string{"deliveryFailed"}, wantPending: true, wantCompleteCalls: 1,
			heal: func(_ *testing.T, _ *testHub, renewer *renewingAgent) {
				close(hubGaveUp)
				<-certificateStored
				renewer.fake.refusing.Store(false)
			},
		},
		"the agent restarts between begin and complete": {
			interrupt: func(_ *testing.T, _ *testHub, renewer *renewingAgent) {
				renewer.change(func(renewer *renewingAgent) { renewer.completion = completionAfterRestart })
			},
			interrupted:  isRetryAwaited,
			wantFailures: []string{"deliveryFailed"}, wantPending: true, wantCompleteCalls: 1,
			heal: func(_ *testing.T, _ *testHub, renewer *renewingAgent) {
				renewer.change(func(renewer *renewingAgent) { renewer.completion = completionStores })
			},
		},
		"the hub restarts before the promotion": {
			interrupt: func(_ *testing.T, _ *testHub, renewer *renewingAgent) {
				renewer.change(func(renewer *renewingAgent) {
					// The agent is gone until the hub has restarted.
					renewer.onComplete = func() { renewer.fake.refusing.Store(true) }
				})
			},
			interrupted: func(_ *testing.T, hub *testHub, machineID string, _ int) bool {
				return hub.loggedFor(machineID, "the agent took its renewed certificate") && hub.loggedFor(machineID, "the agent wasn't reached")
			},
			wantPending: true, wantCompleteCalls: 1,
			heal: func(test *testing.T, hub *testHub, renewer *renewingAgent) {
				hub.restart(test)
				renewer.fake.refusing.Store(false)
			},
		},
		"the promotion write fails": {
			interrupt: func(test *testing.T, hub *testHub, _ *renewingAgent) {
				hub.execute(test, `
					CREATE TRIGGER refuse_promotion BEFORE DELETE ON agent_certificates
					BEGIN SELECT RAISE(ABORT, 'refused by the test'); END`)
			},
			// Failed, and failed again at a redial.
			interrupted: func(_ *testing.T, hub *testHub, machineID string, _ int) bool {
				return hub.loggedTimes(machineID, promotionFailedMessage) >= 2
			},
			wantPending: true, wantCompleteCalls: 1,
			heal: func(test *testing.T, hub *testHub, _ *renewingAgent) {
				hub.execute(test, "DROP TRIGGER refuse_promotion")
			},
		},
	}

	for name, step := range cases {
		test.Run(name, func(test *testing.T) {
			hub := newTestHub(test)
			if step.renewalCallTimeout != 0 {
				hub.dialer.renewalCallTimeout = step.renewalCallTimeout
			}
			hub.start(test)
			enrolled, renewer := hub.enrollRenewingAgent(test)
			oldRow, _ := hub.currentCertificate(test, enrolled.machineID)
			usedAtBefore, _ := hub.tokenTimes(test, enrolled.machineID)

			step.interrupt(test, hub, renewer)
			waitsBefore := hub.certificateWaits.startedCount()
			hub.makeRenewalDue(test, enrolled.machineID)
			hub.eventually(test, "the renewal is interrupted", func() bool {
				return step.interrupted(test, hub, enrolled.machineID, waitsBefore)
			})

			// Which certificates the hub accepts now.
			rows := hub.certificateRows(test, enrolled.machineID)
			if !bytes.Equal(rows[string(roleCurrent)].certificate, oldRow.certificate) {
				test.Fatal("the machine's current certificate changed before the agent presented a new one")
			}
			if !hub.accepts(test, enrolled.machineID, oldRow.certificate) {
				test.Error("the hub no longer accepts the current certificate")
			}
			pendingRow, hasPending := rows[string(rolePending)]
			if hasPending != step.wantPending || len(rows) > 2 {
				test.Fatalf("the hub holds a pending certificate: %v (%d certificates), want %v", hasPending, len(rows), step.wantPending)
			}
			if hasPending && !hub.accepts(test, enrolled.machineID, pendingRow.certificate) {
				test.Error("the hub doesn't accept the newly issued certificate")
			}
			if hasPending && bytes.Equal(pendingRow.certificate, oldRow.certificate) {
				test.Error("the pending certificate is the current one")
			}
			wantIssued := 1
			if step.wantPending {
				wantIssued = 2
			}
			if issuedEntries := hub.auditRecords(test, "agent_certificate.issued"); len(issuedEntries) != wantIssued {
				test.Errorf("%d certificates audited as issued, want %d", len(issuedEntries), wantIssued)
			}
			if reasons := hub.renewalFailures(test); strings.Join(reasons, ",") != strings.Join(step.wantFailures, ",") {
				test.Errorf("audited failures %v, want %v", reasons, step.wantFailures)
			}
			if calls := renewer.fake.callCount(agentprotocol.Agent_CompleteRenewal_FullMethodName); calls != step.wantCompleteCalls {
				test.Errorf("CompleteRenewal reached the agent %d times, want %d", calls, step.wantCompleteCalls)
			}
			if strings.Contains(hub.logs.String(), reportSecret) || strings.Contains(hub.wholeAuditLog(test), reportSecret) {
				test.Error("the agent's status text reached the hub's log or the audit log")
			}

			// The fault goes, and time passes: more than any backoff.
			step.heal(test, hub, renewer)
			hub.clock.advance(2 * time.Minute)
			hub.eventuallyEndingWaits(test, "the machine is renewed and up", func() bool {
				currentRow, _ := hub.currentCertificate(test, enrolled.machineID)
				return len(hub.certificateRows(test, enrolled.machineID)) == 1 && bytes.Equal(currentRow.certificate, renewer.certificate()) &&
					!bytes.Equal(currentRow.certificate, oldRow.certificate) && hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionUp
			})
			if hub.accepts(test, enrolled.machineID, oldRow.certificate) {
				test.Error("the hub still accepts the replaced certificate")
			}
			if state := hub.state(test, enrolled.machineID); state != machines.StateUp {
				test.Errorf("state = %s, want up", state)
			}
			hub.wantNotEnrolledAgain(test, renewer.fake)
			if usedAt, rejectedAt := hub.tokenTimes(test, enrolled.machineID); usedAt != usedAtBefore || rejectedAt.Valid {
				test.Errorf("the machine's token changed: used at %v, rejected at %v", usedAt, rejectedAt)
			}
		})
	}
}

// AC-20, AC-21: with an expired current certificate the hub connects only
// to renew. Counted on the agent's side, the version handshake and the
// renewal pair are all it calls on that connection: no report, no heartbeat. The machine shows
// certificate expired, is never up, and its last seen isn't touched, until
// the agent reconnects with the new certificate. The audit entry's reason
// is "renewalAfterExpiry".
func TestExpiredCurrentCertificateConnectsOnlyToRenew(test *testing.T) {
	hub := startPatientTestHub(test)
	enrolled := hub.enrollRealAgent(test)
	renewer := hub.takeOverRenewing(test, enrolled)
	hub.eventually(test, "the machine is down", func() bool { return hub.state(test, enrolled.machineID) == machines.StateDown })
	oldRow, _ := hub.currentCertificate(test, enrolled.machineID)
	lastSeenBefore := hub.lastSeen(test, enrolled.machineID)
	// The agent holds BeginRenewal's answer until the test has looked.
	releaseBegin := make(chan struct{})
	renewer.change(func(renewer *renewingAgent) { renewer.beforeBegin = func() { <-releaseBegin } })

	hub.clock.advance(30*24*time.Hour + time.Second)
	heartbeatTickersBefore := len(hub.heartbeats.startedIntervals())
	renewer.serve(test, enrolled.port)
	hub.eventually(test, "the hub asked the agent to renew", func() bool {
		return renewer.fake.callCount(agentprotocol.Agent_BeginRenewal_FullMethodName) == 1
	})
	if connection := hub.dialer.Connections()[enrolled.machineID].Status; connection != machines.ConnectionCertificateExpired {
		test.Errorf("connection = %q on the renewal-only connection, want certificateExpired", connection)
	}
	if state := hub.state(test, enrolled.machineID); state != machines.StateCertificateExpired {
		test.Errorf("state = %s on the renewal-only connection, want certificateExpired", state)
	}
	if !hub.loggedFor(enrolled.machineID, "connected to the agent only to renew: its certificate has expired") {
		test.Error("the renewal-only connection wasn't logged as one")
	}
	if calls := renewer.fake.totalCalls(); calls != 2 || renewer.fake.callCount(versionMethod) != 1 {
		test.Errorf("%d RPCs reached the agent on the renewal-only connection, want the version handshake and BeginRenewal only", calls)
	}
	if lastSeen := hub.lastSeen(test, enrolled.machineID); lastSeen == nil || !lastSeen.Equal(*lastSeenBefore) {
		test.Errorf("last seen is %v on the renewal-only connection, want %v still", lastSeen, lastSeenBefore)
	}
	if tickers := len(hub.heartbeats.startedIntervals()); tickers != heartbeatTickersBefore {
		test.Error("the hub started heartbeats on the renewal-only connection")
	}
	upLogsBefore := hub.loggedTimes(enrolled.machineID, "the machine is up: its agent answered a heartbeat")
	dialWaitsBefore := len(hub.waits.all())

	close(releaseBegin)
	hub.eventually(test, "the agent reconnected with the new certificate and the machine is up", func() bool {
		row, _ := hub.currentCertificate(test, enrolled.machineID)
		return bytes.Equal(row.certificate, renewer.certificate()) && !bytes.Equal(row.certificate, oldRow.certificate) &&
			hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionUp
	})
	// When the certificate arrived, the version handshake and the renewal
	// pair were all the agent had been asked: everything else came on the
	// next connection.
	if calls := renewer.completeCalls(); len(calls) != 1 || calls[0] != 3 {
		test.Errorf("RPCs that had reached the agent at each CompleteRenewal: %v, want one renewal, of 3 calls", calls)
	}
	// The log line comes after the connection is up: wait for it. At least
	// one more, not exactly one: a second line then fails the check below
	// with its own message, instead of timing out here.
	hub.eventually(test, "coming up is logged", func() bool {
		return hub.loggedTimes(enrolled.machineID, "the machine is up: its agent answered a heartbeat") >= upLogsBefore+1
	})
	if upLogs := hub.loggedTimes(enrolled.machineID, "the machine is up: its agent answered a heartbeat"); upLogs != upLogsBefore+1 {
		test.Errorf("the machine came up %d times, want once: on the connection with the new certificate", upLogs-upLogsBefore)
	}
	if dialWaits := len(hub.waits.all()); dialWaits != dialWaitsBefore {
		test.Errorf("the hub waited %d times before redialing after the renewal, want it to redial at once", dialWaits-dialWaitsBefore)
	}
	if lastSeen := hub.lastSeen(test, enrolled.machineID); lastSeen == nil || !lastSeen.Equal(hub.clock.now()) {
		test.Errorf("last seen is %v, want the new connection's heartbeat", lastSeen)
	}
	issuedEntries := hub.auditRecords(test, "agent_certificate.issued")
	if len(issuedEntries) != 2 {
		test.Fatalf("%d certificates audited as issued, want 2", len(issuedEntries))
	}
	newRow, _ := hub.currentCertificate(test, enrolled.machineID)
	renewal := issuedEntries[1]
	if renewal.Details["reason"] != "renewalAfterExpiry" || renewal.Details["replacedSerial"] != oldRow.serial ||
		renewal.Details["serial"] != newRow.serial || renewal.Details["expiresAt"] != float64(newRow.notAfter) ||
		renewal.TargetID != enrolled.machineID || renewal.TargetName != "Test machine" {
		test.Errorf("the renewal's audit entry %+v, want a renewal after expiry of serial %s on the machine", renewal.Entry, oldRow.serial)
	}
	if newRow.notAfter != hub.clock.now().Add(30*24*time.Hour).UnixMilli() {
		test.Error("the certificate renewed after expiry isn't valid for 30 days from the renewal")
	}
	hub.wantNotEnrolledAgain(test, renewer.fake)
}

// AC-20 (§7, a paused host): the real agent, back long after its
// certificate expired, is renewed without re-enrollment. The certificate
// that renewal replaced, expired and no longer current, is then rejected
// like any other.
func TestRealAgentIsRenewedLongAfterItsCertificateExpired(test *testing.T) {
	hub := startTestHub(test)
	enrolled := hub.enrollRealAgent(test)
	oldState := enrolled.agent.loadState(test)
	oldRow, _ := hub.currentCertificate(test, enrolled.machineID)
	enrolled.agent.stop()
	hub.eventually(test, "the machine is down", func() bool { return hub.state(test, enrolled.machineID) == machines.StateDown })

	hub.clock.advance(400 * 24 * time.Hour)
	listener, _ := listenOn(test, enrolled.port)
	restartedAgent := serveAgent(test, enrolled.agent.stateDirectory, listener)
	hub.eventually(test, "the agent was renewed and the machine is up", func() bool {
		row, _ := hub.currentCertificate(test, enrolled.machineID)
		return !bytes.Equal(row.certificate, oldRow.certificate) && hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionUp
	})
	if !hub.loggedFor(enrolled.machineID, "connected to the agent only to renew: its certificate has expired") {
		test.Error("the hub didn't use a renewal-only connection")
	}
	newState := restartedAgent.loadState(test)
	newRow, _ := hub.currentCertificate(test, enrolled.machineID)
	if !bytes.Equal(newState.Certificate.Raw, newRow.certificate) || newState.PrivateKey.Equal(oldState.PrivateKey) {
		test.Error("the agent doesn't hold the renewed certificate with a new key")
	}
	issuedEntries := hub.auditRecords(test, "agent_certificate.issued")
	if len(issuedEntries) != 2 || issuedEntries[1].Details["reason"] != "renewalAfterExpiry" {
		test.Errorf("issued entries %+v, want a second one, for a renewal after expiry", issuedEntries)
	}
	if tokens := hub.auditRecords(test, "machine.token_issued"); len(tokens) != 0 {
		test.Error("the machine was given a new token")
	}

	restartedAgent.stop()
	oldDirectory := test.TempDir()
	if saveError := agent.SaveState(oldDirectory, oldState); saveError != nil {
		test.Fatal(saveError)
	}
	relistener, _ := listenOn(test, enrolled.port)
	serveAgent(test, oldDirectory, relistener)
	hub.eventually(test, "the expired certificate that isn't current is rejected, and that is audited", func() bool {
		return hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionCertificateRejected &&
			len(hub.auditRecords(test, "machine.certificate_rejected")) == 1
	})
	rejection := hub.auditRecords(test, "machine.certificate_rejected")[0]
	if rejection.Details["reason"] != "notCurrent" || rejection.Details["fingerprint"] != oldRow.fingerprint {
		test.Errorf("rejection %+v, want the replaced certificate refused as not current", rejection.Details)
	}
	if state := hub.state(test, enrolled.machineID); state != machines.StateCertificateRejected {
		test.Errorf("state = %s, want certificateRejected", state)
	}
	if issuedEntries := hub.auditRecords(test, "agent_certificate.issued"); len(issuedEntries) != 2 {
		test.Errorf("%d certificates issued, want 2 still: an expired certificate that isn't current renews nothing", len(issuedEntries))
	}
}

// AC-20 (ruled by the owner: live connections too): a held normal
// connection whose certificate reaches its expiry is closed by the hub at
// that moment and redialed at once. The new connection is for renewal only:
// no more heartbeats, and the machine shows certificate expired while its
// renewal fails. Once the agent can renew, it is up again.
func TestHeldConnectionIsClosedWhenItsCertificateExpires(test *testing.T) {
	hub := startPatientTestHub(test)
	enrolled, renewer := hub.enrollRenewingAgent(test)
	oldRow, _ := hub.currentCertificate(test, enrolled.machineID)
	releaseBegin := make(chan struct{})
	renewer.change(func(renewer *renewingAgent) {
		renewer.beginError = status.Error(codes.Unavailable, reportSecret)
		renewer.beforeBegin = func() { <-releaseBegin }
	})
	heartbeatsBefore := renewer.answers.count.Load()
	handshakesBefore := renewer.fake.handshakeCount()
	dialWaitsBefore := len(hub.waits.all())

	// A second past the certificate's last moment. The agent holds its
	// answer to the BeginRenewal that follows until the test has looked.
	hub.clock.advance(time.UnixMilli(oldRow.notAfter).Sub(hub.clock.now()) + time.Second)
	hub.certificateWaits.endLast()
	hub.eventually(test, "the hub closed the connection and asked the agent to renew on a new one", func() bool {
		return renewer.fake.callCount(agentprotocol.Agent_BeginRenewal_FullMethodName) == 1
	})
	if !hub.loggedWith(enrolled.machineID, "the machine is down", `"cause":"certificateExpired"`) {
		test.Error("the close wasn't logged with the cause \"certificateExpired\"")
	}
	if handshakes := renewer.fake.handshakeCount(); handshakes != handshakesBefore+1 {
		test.Errorf("%d handshakes since the expiry, want one: the renewal-only connection", handshakes-handshakesBefore)
	}
	if dialWaits := len(hub.waits.all()); dialWaits != dialWaitsBefore {
		test.Errorf("the hub waited %d times before redialing, want it to redial at once", dialWaits-dialWaitsBefore)
	}
	if state := hub.state(test, enrolled.machineID); state != machines.StateCertificateExpired {
		test.Errorf("state = %s, want certificateExpired", state)
	}
	if heartbeats := renewer.answers.count.Load(); heartbeats != heartbeatsBefore {
		test.Errorf("%d heartbeats were sent after the certificate expired, want none", heartbeats-heartbeatsBefore)
	}

	close(releaseBegin)
	hub.eventually(test, "the failed renewal is audited", func() bool { return len(hub.renewalFailures(test)) == 1 })
	hub.eventually(test, "the hub waits before dialing again", func() bool { return len(hub.waits.all()) > dialWaitsBefore })
	if state := hub.state(test, enrolled.machineID); state != machines.StateCertificateExpired {
		test.Errorf("state = %s while the renewal fails, want certificateExpired", state)
	}
	if heartbeats := renewer.answers.count.Load(); heartbeats != heartbeatsBefore {
		test.Errorf("%d heartbeats were sent to an agent with an expired certificate, want none", heartbeats-heartbeatsBefore)
	}

	renewer.change(func(renewer *renewingAgent) { renewer.beginError = nil })
	hub.clock.advance(2 * time.Minute)
	hub.eventuallyEndingWaits(test, "the agent was renewed and the machine is up", func() bool {
		row, _ := hub.currentCertificate(test, enrolled.machineID)
		return bytes.Equal(row.certificate, renewer.certificate()) && !bytes.Equal(row.certificate, oldRow.certificate) &&
			hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionUp
	})
	issuedEntries := hub.auditRecords(test, "agent_certificate.issued")
	if len(issuedEntries) != 2 || issuedEntries[1].Details["reason"] != "renewalAfterExpiry" {
		test.Errorf("issued entries %+v, want a second one, for a renewal after expiry", issuedEntries)
	}
	if reasons := hub.renewalFailures(test); len(reasons) != 1 || reasons[0] != "beginFailed" {
		test.Errorf("audited failures %v, want one: beginFailed", reasons)
	}
	hub.wantNotEnrolledAgain(test, renewer.fake)
}

// AC-19, AC-20 (ruled by the owner: an expired pending certificate recovers
// by itself): a machine that was renewed and then off past the new
// certificate's expiry reconnects without re-enrollment. The pending
// certificate is promoted although it has expired, on a renewal-only
// connection, which renews it.
func TestExpiredPendingCertificateIsPromotedAndRenewed(test *testing.T) {
	hub := startTestHub(test)
	enrolled, renewer := hub.enrollRenewingAgent(test)
	oldRow, _ := hub.currentCertificate(test, enrolled.machineID)
	renewer.change(func(renewer *renewingAgent) {
		renewer.completion = completionLosesReply
		// Switched off as soon as it has stored the certificate.
		renewer.onComplete = func() { renewer.fake.refusing.Store(true) }
	})
	hub.makeRenewalDue(test, enrolled.machineID)
	hub.eventually(test, "the certificate was issued and the agent is gone", func() bool {
		return len(hub.renewalFailures(test)) == 1 && hub.loggedFor(enrolled.machineID, "the agent wasn't reached")
	})
	pendingRow, hasPending := hub.certificateRows(test, enrolled.machineID)[string(rolePending)]
	if !hasPending || !bytes.Equal(pendingRow.certificate, renewer.certificate()) {
		test.Fatal("the hub's pending certificate isn't the one the agent stored")
	}

	// Past the expiry of both certificates.
	hub.clock.advance(60 * 24 * time.Hour)
	heartbeatsBefore := renewer.answers.count.Load()
	renewer.change(func(renewer *renewingAgent) {
		renewer.completion = completionStores
		renewer.onComplete = nil
	})
	renewer.fake.refusing.Store(false)
	hub.eventually(test, "the agent was renewed again and the machine is up", func() bool {
		row, _ := hub.currentCertificate(test, enrolled.machineID)
		return bytes.Equal(row.certificate, renewer.certificate()) && !bytes.Equal(row.certificate, pendingRow.certificate) &&
			hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionUp
	})
	if !hub.loggedFor(enrolled.machineID, "the agent presented its renewed certificate: it is now the machine's current one") ||
		!hub.loggedFor(enrolled.machineID, "connected to the agent only to renew: its certificate has expired") {
		test.Error("the expired pending certificate wasn't promoted on a renewal-only connection")
	}
	// Nothing but the renewal ran on the connection that presented the
	// expired certificate.
	if heartbeats := renewer.answers.count.Load(); heartbeats != heartbeatsBefore+1 {
		test.Errorf("%d heartbeats since the agent came back, want one: on the connection after the renewal", heartbeats-heartbeatsBefore)
	}
	issuedEntries := hub.auditRecords(test, "agent_certificate.issued")
	if len(issuedEntries) != 3 {
		test.Fatalf("%d certificates audited as issued, want 3", len(issuedEntries))
	}
	if firstDetails := issuedEntries[1].Details; firstDetails["reason"] != "renewal" || firstDetails["replacedSerial"] != oldRow.serial ||
		firstDetails["serial"] != pendingRow.serial {
		test.Errorf("the first renewal's entry %+v, want a renewal of serial %s", firstDetails, oldRow.serial)
	}
	if secondDetails := issuedEntries[2].Details; secondDetails["reason"] != "renewalAfterExpiry" || secondDetails["replacedSerial"] != pendingRow.serial {
		test.Errorf("the second renewal's entry %+v, want a renewal after expiry of the promoted certificate %s", secondDetails, pendingRow.serial)
	}
	if rows := hub.certificateRows(test, enrolled.machineID); len(rows) != 1 {
		test.Errorf("the hub holds %d certificates, want the current one only", len(rows))
	}
	if hub.accepts(test, enrolled.machineID, oldRow.certificate) || hub.accepts(test, enrolled.machineID, pendingRow.certificate) {
		test.Error("the hub still accepts a replaced certificate")
	}
	hub.wantNotEnrolledAgain(test, renewer.fake)
}

// AC-20 (settled: a current certificate first reached after it expired): an
// enrollment whose certificate the hub never saw presented, reached again
// after that certificate expired, gets the renewal-only connection, and
// that handshake records the first presentation: the machine is enrolled,
// shows certificate expired and isn't asked for a token.
func TestNeverPresentedCurrentCertificateReachedAfterExpiryIsRenewalOnly(test *testing.T) {
	hub := startTestHub(test)
	enrolled := hub.enrollRealAgent(test)
	// Its BeginRenewal answers Unimplemented: it can't renew.
	fake := hub.takeOver(test, enrolled)
	// Stopped, so that no dial that read the record before the change reaches
	// the agent. In real use only the dialing itself changes it.
	hub.stopDialer()
	hub.execute(test, "UPDATE agent_certificates SET first_presented_at = NULL WHERE machine_id = ?", enrolled.machineID)
	if state := hub.state(test, enrolled.machineID); state != machines.StateAwaitingEnrollment {
		test.Fatalf("state = %s with a certificate never seen presented, want awaitingEnrollment", state)
	}

	hub.clock.advance(31 * 24 * time.Hour)
	listener, _ := listenOn(test, enrolled.port)
	serveFakeAgent(test, fake, listener)
	hub.restart(test)
	hub.eventually(test, "the hub asked the agent to renew", func() bool {
		return fake.callCount(agentprotocol.Agent_BeginRenewal_FullMethodName) >= 1
	})
	if presentedAt := hub.firstPresentedAt(test, enrolled.machineID); !presentedAt.Valid || presentedAt.Int64 != hub.clock.now().UnixMilli() {
		test.Errorf("the certificate's first presentation is %v, want recorded at the renewal-only handshake", presentedAt)
	}
	if state := hub.state(test, enrolled.machineID); state != machines.StateCertificateExpired {
		test.Errorf("state = %s, want certificateExpired", state)
	}
	if calls := fake.callsBesides(versionMethod, agentprotocol.Agent_BeginRenewal_FullMethodName); calls != 0 {
		test.Errorf("%d other RPCs reached the agent, want the version handshake and BeginRenewal only", calls)
	}
	if failures := hub.auditRecords(test, "machine.enrollment_failed"); len(failures) != 0 {
		test.Errorf("enrollment failures %+v, want none", failures)
	}
	if _, rejectedAt := hub.tokenTimes(test, enrolled.machineID); rejectedAt.Valid {
		test.Error("the machine's token was rejected")
	}
}

// AC-19 (settled: re-enrollment deletes a pending certificate): enrolling
// with a new token while a renewed certificate is pending deletes it with
// the certificate it was to replace. The enrollment's audit entry names
// both, and neither is accepted afterwards.
func TestReenrollmentDeletesAPendingCertificate(test *testing.T) {
	hub := startTestHub(test)
	enrolled, renewer := hub.enrollRenewingAgent(test)
	oldRow, _ := hub.currentCertificate(test, enrolled.machineID)
	renewer.change(func(renewer *renewingAgent) { renewer.completion = completionNeverArrives })
	hub.makeRenewalDue(test, enrolled.machineID)
	hub.eventually(test, "the undelivered certificate's failure is audited", func() bool { return len(hub.renewalFailures(test)) == 1 })
	pendingRow, hasPending := hub.certificateRows(test, enrolled.machineID)[string(rolePending)]
	if !hasPending {
		test.Fatal("the hub holds no pending certificate after an undelivered renewal")
	}

	// The old agent goes first, and the token is issued while the hub dials it
	// in vain: the old connection's status isn't taken for the new agent's, and
	// no dial that read the old record reaches the new agent.
	renewer.stop()
	reissued := hub.issueTokenWhileDialing(test, enrolled.machineID)
	reenrolledAgent := hub.serveNewAgent(test, enrolled.machineID, enrolled.port, reissued.Token)

	rows := hub.certificateRows(test, enrolled.machineID)
	if len(rows) != 1 || !bytes.Equal(rows[string(roleCurrent)].certificate, reenrolledAgent.loadState(test).Certificate.Raw) {
		test.Errorf("the hub holds %d certificates after the re-enrollment, want only the one the agent enrolled for", len(rows))
	}
	issuedEntries := hub.auditRecords(test, "agent_certificate.issued")
	lastDetails := issuedEntries[len(issuedEntries)-1].Details
	if lastDetails["reason"] != "enrollment" || lastDetails["replacedSerial"] != oldRow.serial || lastDetails["replacedPendingSerial"] != pendingRow.serial {
		test.Errorf("the re-enrollment's entry %+v, want it to name the replaced serial %s and the pending one %s", lastDetails, oldRow.serial, pendingRow.serial)
	}
	if hub.accepts(test, enrolled.machineID, oldRow.certificate) || hub.accepts(test, enrolled.machineID, pendingRow.certificate) {
		test.Error("the hub still accepts a certificate the re-enrollment replaced")
	}
}

// AC-18 (settled: the trigger): how long a held connection waits before it
// acts on its certificate: until two-thirds of the lifetime, or the end of
// a failed renewal's backoff if that is later, and never past the first
// moment the certificate has expired.
func TestCertificateDelay(test *testing.T) {
	hub := newTestHub(test)
	issuedAt := hub.clock.now()
	certificate := leaf(test, hub.issueFromCA(test, "aaaaaaaaaaaaaaaaaaaaaaaaaa", newKey(test), nil))
	cases := map[string]struct {
		at            time.Duration
		nextRenewalAt time.Duration
		want          time.Duration
	}{
		"a new certificate":                              {at: 0, want: twoThirdsOfLifetime},
		"a second before the renewal is due":             {at: twoThirdsOfLifetime - time.Second, want: time.Second},
		"when the renewal is due":                        {at: twoThirdsOfLifetime, want: 0},
		"past the due moment":                            {at: 25 * 24 * time.Hour, want: 0},
		"during a failed renewal's backoff":              {at: twoThirdsOfLifetime, nextRenewalAt: twoThirdsOfLifetime + 40*time.Second, want: 40 * time.Second},
		"a backoff that ended before the renewal is due": {at: time.Hour, nextRenewalAt: time.Minute, want: twoThirdsOfLifetime - time.Hour},
		"a backoff that ends after the expiry": {
			at: 30*24*time.Hour - time.Second, nextRenewalAt: 30*24*time.Hour + 30*time.Second, want: time.Second + time.Nanosecond,
		},
		"at the certificate's last moment": {at: 30 * 24 * time.Hour, nextRenewalAt: 31 * 24 * time.Hour, want: time.Nanosecond},
		"after the expiry":                 {at: 31 * 24 * time.Hour, want: 0},
	}
	for name, timing := range cases {
		test.Run(name, func(test *testing.T) {
			hub.clock.advance(issuedAt.Add(timing.at).Sub(hub.clock.now()))
			var memory renewalMemory
			if timing.nextRenewalAt != 0 {
				memory.nextRenewalAt = issuedAt.Add(timing.nextRenewalAt)
			}
			if delay := hub.dialer.certificateDelay(certificate, &memory); delay != timing.want {
				test.Errorf("the connection waits %v, want %v", delay, timing.want)
			}
		})
	}
	if dueAt := renewalDueAt(certificate); !dueAt.Equal(issuedAt.Add(twoThirdsOfLifetime)) {
		test.Errorf("the renewal of a 30-day certificate is due at %v, want 20 days after %v", dueAt, issuedAt)
	}
}

// AC-18 (settled: the trigger's timer): outside tests the certificate wait
// is a timer of the delay asked for.
func TestDialerWaitsForCertificatesWithATimer(test *testing.T) {
	hub := newTestHub(test)
	dialer, dialerError := NewDialer(Config{
		MainDatabase: hub.mainDatabase, AuditLog: hub.auditLog, AgentCA: hub.agentCA, Identity: hub.identity, Now: hub.clock.now,
		LookupIP: hub.resolver.lookupIP, Logger: hub.dialer.logger,
	})
	if dialerError != nil {
		test.Fatal(dialerError)
	}
	const delay = 20 * time.Millisecond
	startedAt := time.Now()
	wait := dialer.startCertificateWait(delay)
	defer wait.Stop()
	select {
	case <-wait.C:
	case <-time.After(testTimeout):
		test.Fatal("the wait didn't end")
	}
	if elapsedTime := time.Since(startedAt); elapsedTime < delay {
		test.Errorf("the wait ended after %v, want at least %v", elapsedTime, delay)
	}
}

// AC-19 (settled in review: a delivery the hub gave up on): the renewal
// backoff runs from when a renewal ends, not from when it begins, so a
// renewal that took long is still followed by a real wait.
func TestRenewalBackoffRunsFromWhenTheRenewalEnds(test *testing.T) {
	hub := startTestHub(test)
	enrolled, renewer := hub.enrollRenewingAgent(test)
	const renewalTook = 30 * time.Second
	renewer.change(func(renewer *renewingAgent) {
		renewer.beginError = status.Error(codes.Unavailable, reportSecret)
		// The call takes half a minute by the hub's clock.
		renewer.beforeBegin = func() { hub.clock.advance(renewalTook) }
	})

	waitsBefore := hub.certificateWaits.startedCount()
	hub.makeRenewalDue(test, enrolled.machineID)
	hub.eventually(test, "the renewal failed and the hub waits to retry", func() bool {
		return hub.loggedTimes(enrolled.machineID, renewalFailedMessage) == 1 && hub.certificateWaits.startedCount() == waitsBefore+1
	})
	if delay := hub.certificateWaits.delayAt(waitsBefore); delay > time.Second || delay < 800*time.Millisecond {
		test.Errorf("after a renewal that took %v the hub waits %v, want 1 s less at most 20%% jitter, from its end", renewalTook, delay)
	}
	if calls := renewer.fake.callCount(agentprotocol.Agent_BeginRenewal_FullMethodName); calls != 1 {
		test.Errorf("the hub began %d renewals, want 1 until the backoff has passed", calls)
	}
}

// AC-18, AC-20 (settled in review: the timer isn't the only check): before
// each heartbeat the hub checks the certificate by its clock. If the clock
// was stepped past the expiry, or past the renewal's turn, while the
// certificate wait is still pending, the next tick closes the connection
// without a heartbeat, or renews.
func TestHeartbeatTickChecksTheCertificateByTheHubsClock(test *testing.T) {
	cases := map[string]struct {
		// step is how far the clock jumps from the certificate's issue.
		step       time.Duration
		wantCause  string
		wantReason string
	}{
		"past the expiry":         {step: 30*24*time.Hour + time.Second, wantCause: "certificateExpired", wantReason: "renewalAfterExpiry"},
		"past the renewal's turn": {step: twoThirdsOfLifetime, wantCause: "renewed", wantReason: "renewal"},
	}
	for name, stepped := range cases {
		test.Run(name, func(test *testing.T) {
			hub := startTestHub(test)
			enrolled, renewer := hub.enrollRenewingAgent(test)
			oldRow, _ := hub.currentCertificate(test, enrolled.machineID)
			heartbeatsBefore := renewer.answers.count.Load()
			waitsBefore := hub.certificateWaits.startedCount()

			hub.clock.advance(stepped.step)
			hub.heartbeats.tick(test)
			hub.eventually(test, "the agent was renewed and the machine is up", func() bool {
				row, _ := hub.currentCertificate(test, enrolled.machineID)
				return bytes.Equal(row.certificate, renewer.certificate()) && !bytes.Equal(row.certificate, oldRow.certificate) &&
					hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionUp
			})
			if !hub.loggedWith(enrolled.machineID, "the machine is down", `"cause":"`+stepped.wantCause+`"`) {
				test.Errorf("the connection wasn't closed with the cause %q", stepped.wantCause)
			}
			// The tick sent none: the one heartbeat since is the new
			// connection's first.
			if heartbeats := renewer.answers.count.Load(); heartbeats != heartbeatsBefore+1 {
				test.Errorf("%d heartbeats since the clock was stepped, want 1: none on the connection the tick closed", heartbeats-heartbeatsBefore)
			}
			issuedEntries := hub.auditRecords(test, "agent_certificate.issued")
			if len(issuedEntries) != 2 || issuedEntries[1].Details["reason"] != stepped.wantReason {
				test.Errorf("issued entries %+v, want a second one, with the reason %s", issuedEntries, stepped.wantReason)
			}
			// The old connection's wait was never ended: only the new
			// connection started one since. It starts after the machine is
			// up: wait for it.
			hub.eventually(test, "the new connection started its certificate wait", func() bool {
				return hub.certificateWaits.startedCount() > waitsBefore
			})
			if started := hub.certificateWaits.startedCount(); started != waitsBefore+1 {
				test.Errorf("%d certificate waits started since, want 1: the new connection's", started-waitsBefore)
			}
		})
	}
}

// AC-16, AC-18 (settled in review: the dial backoff after a renewal): a
// connection the hub closed for a renewal or at its certificate's expiry
// starts the dial backoff over if it had stayed up for a heartbeat
// interval, and leaves it as it was if it hadn't. Either way the hub
// redials at once.
func TestClosingForACertificateResetsTheDialBackoffOnlyAfterStayingUp(test *testing.T) {
	cases := map[string]struct {
		// downFor is how long the agent stays away before it connects.
		downFor time.Duration
		// upFor is how long the connection is then held before the hub's
		// clock makes it close; zero closes it at once.
		upFor time.Duration
		// wantReset says the backoff starts over.
		wantReset bool
	}{
		"renewed after staying up":                      {upFor: twoThirdsOfLifetime, wantReset: true},
		"closed at the expiry after staying up":         {upFor: 30*24*time.Hour + time.Second, wantReset: true},
		"renewed on a connection that had just come up": {downFor: 25 * 24 * time.Hour, wantReset: false},
	}
	for name, closing := range cases {
		test.Run(name, func(test *testing.T) {
			hub := startTestHub(test)
			enrolled := hub.enrollRealAgent(test)
			renewer := hub.takeOverRenewing(test, enrolled)
			oldRow, _ := hub.currentCertificate(test, enrolled.machineID)
			// The agent is away until the backoff has grown to its limit.
			hub.eventually(test, "the dial backoff is at a minute", func() bool {
				dialWaits := hub.waits.all()
				return len(dialWaits) > 0 && dialWaits[len(dialWaits)-1] >= 48*time.Second
			})
			hub.clock.advance(closing.downFor)
			waitsBefore := hub.certificateWaits.startedCount()
			renewer.serve(test, enrolled.port)
			if closing.upFor != 0 {
				hub.awaitHeldConnection(test, enrolled.machineID, waitsBefore)
				hub.clock.advance(closing.upFor)
				hub.certificateWaits.endLast()
			}
			hub.eventually(test, "the agent was renewed and the machine is up", func() bool {
				row, _ := hub.currentCertificate(test, enrolled.machineID)
				return bytes.Equal(row.certificate, renewer.certificate()) && !bytes.Equal(row.certificate, oldRow.certificate) &&
					hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionUp
			})

			// The new connection drops at once: a failed attempt, whose wait
			// shows the backoff.
			dialWaitsBefore := len(hub.waits.all())
			renewer.listener.dropConnections()
			hub.eventually(test, "the hub waits to redial", func() bool { return len(hub.waits.all()) > dialWaitsBefore })
			redialWait := hub.waits.all()[dialWaitsBefore]
			if closing.wantReset && redialWait > time.Second {
				test.Errorf("the hub waits %v to redial, want the backoff started over: at most 1 s", redialWait)
			}
			if !closing.wantReset && redialWait < 48*time.Second {
				test.Errorf("the hub waits %v to redial, want the backoff kept at a minute", redialWait)
			}
		})
	}
}

// AC-17, AC-18 (settled: heartbeats pause during the renewal calls): while
// a slow BeginRenewal is held past a heartbeat interval, no heartbeat is
// sent and none is counted as missed: the machine stays up, and the
// heartbeats go on afterwards.
func TestHeartbeatsPauseDuringASlowRenewal(test *testing.T) {
	hub := startPatientTestHub(test)
	enrolled, renewer := hub.enrollRenewingAgent(test)
	releaseBegin := make(chan struct{})
	renewer.change(func(renewer *renewingAgent) {
		// It fails in the end, so the connection is kept.
		renewer.beginError = status.Error(codes.Unavailable, reportSecret)
		renewer.beforeBegin = func() { <-releaseBegin }
	})
	heartbeatsBefore := renewer.answers.count.Load()

	hub.makeRenewalDue(test, enrolled.machineID)
	hub.eventually(test, "the hub asked the agent to renew", func() bool {
		return renewer.fake.callCount(agentprotocol.Agent_BeginRenewal_FullMethodName) == 1
	})
	hub.clock.advance(2 * heartbeatInterval)
	// A tick that comes during the renewal isn't taken, as a ticker's isn't.
	select {
	case hub.heartbeats.ticks <- time.Now():
		test.Error("the hub took a heartbeat tick during the renewal")
	default:
	}
	if state := hub.state(test, enrolled.machineID); state != machines.StateUp {
		test.Errorf("state = %s during the renewal, want up", state)
	}

	close(releaseBegin)
	hub.eventually(test, "the renewal failed", func() bool { return hub.loggedTimes(enrolled.machineID, renewalFailedMessage) == 1 })
	if heartbeats := renewer.answers.count.Load(); heartbeats != heartbeatsBefore {
		test.Errorf("%d heartbeats were sent during the renewal, want none", heartbeats-heartbeatsBefore)
	}
	hub.heartbeats.tick(test)
	hub.eventually(test, "the next heartbeat is answered", func() bool { return renewer.answers.count.Load() == heartbeatsBefore+1 })
	hub.eventually(test, "the answer is recorded as last seen", func() bool {
		lastSeen := hub.lastSeen(test, enrolled.machineID)
		return lastSeen != nil && lastSeen.Equal(hub.clock.now())
	})
	if hub.loggedFor(enrolled.machineID, "a heartbeat was missed") {
		test.Error("a heartbeat was counted as missed over a slow renewal")
	}
	if state := hub.state(test, enrolled.machineID); state != machines.StateUp {
		test.Errorf("state = %s after the renewal, want up", state)
	}
}
