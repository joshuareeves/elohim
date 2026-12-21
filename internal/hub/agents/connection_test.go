package agents

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/machines"
	"elohim/internal/shared/agenthandshake"
	"elohim/internal/shared/agentprotocol"
)

// AC-14: the hub accepts from an enrolled machine's agent only that
// machine's current certificate. Any other fails the handshake, so no RPC
// is made; the machine shows certificate rejected, and one audit entry is
// written, with a fixed reason, the presented certificate's fingerprint and
// the dialed address.
func TestHubRejectsACertificateThatIsNotTheMachinesCurrentOne(test *testing.T) {
	cases := map[string]struct {
		present    func(test *testing.T, hub *testHub, machineID string) *tls.Certificate
		wantReason string
	}{
		"self-signed": {
			present: func(test *testing.T, _ *testHub, _ string) *tls.Certificate {
				return selfSigned(test, newKey(test))
			},
			wantReason: "notFromAgentCA",
		},
		"naming the machine, from another hub's agent CA": {
			present: func(test *testing.T, _ *testHub, machineID string) *tls.Certificate {
				return newTestHub(test).issueFromCA(test, machineID, newKey(test), nil)
			},
			wantReason: "notFromAgentCA",
		},
		"from the agent CA, for another machine": {
			present: func(test *testing.T, hub *testHub, _ string) *tls.Certificate {
				other := hub.enrollRealAgent(test)
				otherState := other.agent.loadState(test)
				return &tls.Certificate{Certificate: [][]byte{otherState.Certificate.Raw}, PrivateKey: otherState.PrivateKey}
			},
			wantReason: "wrongMachine",
		},
		"from the agent CA, naming this machine and another": {
			present: func(test *testing.T, hub *testHub, machineID string) *tls.Certificate {
				return hub.issueFromCA(test, machineID, newKey(test), func(template *x509.Certificate) {
					template.URIs = append(template.URIs, machineName("another"))
				})
			},
			wantReason: "wrongMachine",
		},
		"from the agent CA, naming no machine": {
			present: func(test *testing.T, hub *testHub, machineID string) *tls.Certificate {
				return hub.issueFromCA(test, machineID, newKey(test), func(template *x509.Certificate) {
					template.URIs = nil
					template.DNSNames = []string{"agent.example"}
				})
			},
			wantReason: "wrongMachine",
		},
		"from the agent CA, for this machine, not the current one": {
			present: func(test *testing.T, hub *testHub, machineID string) *tls.Certificate {
				return hub.issueFromCA(test, machineID, newKey(test), nil)
			},
			wantReason: "notCurrent",
		},
	}

	for name, rejected := range cases {
		test.Run(name, func(test *testing.T) {
			hub := startTestHub(test)
			enrolled := hub.enrollRealAgent(test)
			enrolled.agent.stop()
			fake := &fakeAgent{presented: rejected.present(test, hub, enrolled.machineID)}
			listener, _ := listenOn(test, enrolled.port)
			serveFakeAgent(test, fake, listener)

			hub.eventually(test, "the certificate is rejected, and again on redials", func() bool {
				return fake.handshakeCount() >= 4 && hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionCertificateRejected
			})
			if state := hub.state(test, enrolled.machineID); state != machines.StateCertificateRejected {
				test.Errorf("state = %s, want certificateRejected", state)
			}
			if calls := fake.totalCalls(); calls != 0 {
				test.Errorf("%d RPCs reached the agent whose certificate was rejected", calls)
			}
			rejections := hub.auditRecords(test, "machine.certificate_rejected")
			if len(rejections) != 1 {
				test.Fatalf("%d machine.certificate_rejected entries after %d handshakes, want 1", len(rejections), fake.handshakeCount())
			}
			entry := rejections[0]
			if entry.ActorType != audit.ActorSystem || entry.TargetType != "machine" || entry.TargetID != enrolled.machineID ||
				entry.TargetName != "Test machine" || entry.Result != audit.ResultFailure {
				test.Errorf("audit entry %+v, want a system failure on the machine", entry.Entry)
			}
			wantDetails := map[string]any{
				"reason": rejected.wantReason, "fingerprint": fingerprint(fake.presented.Certificate[0]),
				"address": loopbackAddress, "port": float64(enrolled.port),
			}
			if len(entry.Details) != len(wantDetails) {
				test.Errorf("audit details %v, want exactly %v", entry.Details, wantDetails)
			}
			for detail, want := range wantDetails {
				if entry.Details[detail] != want {
					test.Errorf("audit detail %s = %v, want %v", detail, entry.Details[detail], want)
				}
			}
		})
	}
}

// AC-14 (settled: deduplication): a rejection is audited once when the
// machine's agent is first refused, again when the certificate or the
// reason changes, and again after the machine's own agent was accepted in
// between, each a day after the one before for the same reason. Redials with
// the same certificate add nothing.
func TestRejectionsAreAuditedOncePerCertificateAndReason(test *testing.T) {
	hub := startTestHub(test)
	enrolled := hub.enrollRealAgent(test)
	enrolled.agent.stop()
	rejectionCount := func() int { return len(hub.auditRecords(test, "machine.certificate_rejected")) }
	serveRejected := func(presented *tls.Certificate, wantRejections int) (stop func()) {
		test.Helper()
		fake := &fakeAgent{presented: presented}
		listener, _ := listenOn(test, enrolled.port)
		stop = serveFakeAgent(test, fake, listener)
		hub.eventually(test, "the certificate was rejected over several redials", func() bool {
			return fake.handshakeCount() >= 4 && rejectionCount() >= wantRejections
		})
		if rejections := rejectionCount(); rejections != wantRejections {
			test.Fatalf("%d rejections audited, want %d", rejections, wantRejections)
		}
		return stop
	}

	first := selfSigned(test, newKey(test))
	stop := serveRejected(first, 1)
	stop()
	hub.clock.advance(rejectionAuditInterval)
	// Another certificate, refused for the same reason.
	stop = serveRejected(selfSigned(test, newKey(test)), 2)
	stop()
	// Another reason.
	stop = serveRejected(hub.issueFromCA(test, enrolled.machineID, newKey(test), nil), 3)
	stop()
	hub.clock.advance(rejectionAuditInterval)
	// Not reaching the agent in between isn't leaving the rejected state.
	hub.eventually(test, "the hub fails to reach the stopped agent", func() bool {
		return hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionNone
	})
	stop = serveRejected(hub.issueFromCA(test, enrolled.machineID, newKey(test), nil), 4)
	stop()

	// The machine's own agent is accepted; the first certificate is then a
	// new rejection.
	listener, _ := listenOn(test, enrolled.port)
	accepted := serveAgent(test, enrolled.agent.stateDirectory, listener)
	hub.eventually(test, "the machine's own agent is connected", func() bool {
		return hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionUp
	})
	accepted.stop()
	serveRejected(first, 5)
}

const unauditedRejectionMessage = "the agent's certificate was rejected, too soon after the last audit entry to be audited"

// rejectionsOf returns the audit entries of the machine's rejected
// certificates, oldest first.
func (hub *testHub) rejectionsOf(test *testing.T, machineID string) []audit.Record {
	test.Helper()
	var rejections []audit.Record
	for _, record := range hub.auditRecords(test, "machine.certificate_rejected") {
		if record.TargetID == machineID {
			rejections = append(rejections, record)
		}
	}
	return rejections
}

// wantRejections waits until the machine's fake agent has presented its
// certificate at several redials, so that the first of them has been dealt
// with, and fails the test unless the machine then shows certificate rejected
// and want rejections have been audited for it.
func (hub *testHub) wantRejections(test *testing.T, machine reachableMachine, when string, want int) {
	test.Helper()
	handshakesBefore := machine.fake.handshakeCount()
	hub.eventually(test, fmt.Sprintf("the certificate was rejected at several redials: %s", when), func() bool {
		return machine.fake.handshakeCount() >= handshakesBefore+4 &&
			hub.dialer.Connections()[machine.id].Status == machines.ConnectionCertificateRejected
	})
	if rejections := hub.rejectionsOf(test, machine.id); len(rejections) != want {
		test.Fatalf("%s: %d rejections audited, want %d", when, len(rejections), want)
	}
}

// changingCertificateListener has the fake agent present another certificate
// at every connection: each of certificates in turn, and then the first again.
type changingCertificateListener struct {
	net.Listener
	fake         *fakeAgent
	certificates []*tls.Certificate
	// acceptedConnections counts them; only Accept uses it.
	acceptedConnections int
}

func (listener *changingCertificateListener) Accept() (net.Conn, error) {
	connection, acceptError := listener.Listener.Accept()
	if acceptError != nil {
		return nil, acceptError
	}
	listener.fake.present(listener.certificates[listener.acceptedConnections%len(listener.certificates)])
	listener.acceptedConnections++
	return connection, nil
}

// AC-14 (settled: at most one entry per machine and reason in 24 hours): an
// agent that presents another certificate at every redial, refused for the same
// reason, gets one audit entry, and the next one when the 24 hours have passed.
func TestNewCertificateAtEveryRedialIsAuditedAtMostOnceADay(test *testing.T) {
	if rejectionAuditInterval != 24*time.Hour {
		test.Errorf("the interval between audit entries is %v, want 24 hours", rejectionAuditInterval)
	}
	hub := startTestHub(test)
	machine := hub.leaveEnrolled(test)
	const certificateCount = 8
	certificates := make([]*tls.Certificate, 0, certificateCount)
	for range certificateCount {
		certificates = append(certificates, selfSigned(test, newKey(test)))
	}
	serveFakeAgent(test, machine.fake, &changingCertificateListener{Listener: machine.listener, fake: machine.fake, certificates: certificates})

	hub.wantRejections(test, machine, "on the first day", 1)
	hub.clock.advance(rejectionAuditInterval - time.Second)
	hub.wantRejections(test, machine, "a second before the day is over", 1)
	hub.clock.advance(time.Second)
	hub.wantRejections(test, machine, "when the day is over", 2)
	hub.wantRejections(test, machine, "on the second day", 2)
}

// AC-14 (settled: at most one entry per machine and reason in 24 hours): a
// rejection that was audited isn't audited again however long it stays. One that
// came too early for an entry is logged once, and audited when the 24 hours have
// passed if it is still the answer then; one that isn't any more never is.
func TestRejectionThatCameTooEarlyIsAuditedAfterTheDay(test *testing.T) {
	hub := startTestHub(test)
	machine := hub.leaveEnrolled(test)
	first, second := selfSigned(test, newKey(test)), selfSigned(test, newKey(test))
	machine.fake.present(first)
	serveFakeAgent(test, machine.fake, machine.listener)
	hub.wantRejections(test, machine, "at first", 1)

	machine.fake.present(second)
	hub.wantRejections(test, machine, "with another certificate on the same day", 1)
	if loggedTimes := hub.loggedTimes(machine.id, unauditedRejectionMessage); loggedTimes != 1 {
		test.Errorf("the rejection that came too early was logged %d times, want once", loggedTimes)
	}
	hub.clock.advance(rejectionAuditInterval - time.Second)
	hub.wantRejections(test, machine, "a second before the day is over", 1)
	hub.clock.advance(time.Second)
	hub.wantRejections(test, machine, "when the day is over", 2)
	if details := hub.rejectionsOf(test, machine.id)[1].Details; details["fingerprint"] != fingerprint(second.Certificate[0]) {
		test.Errorf("the second entry has details %v, want the certificate still presented then", details)
	}

	machine.fake.present(first)
	hub.wantRejections(test, machine, "with a certificate that doesn't stay", 2)
	machine.fake.present(second)
	hub.wantRejections(test, machine, "with the audited certificate again", 2)
	hub.clock.advance(rejectionAuditInterval)
	hub.wantRejections(test, machine, "with the audited certificate still, after the day", 2)
}

// AC-14 (settled: at most one entry per machine and reason in 24 hours): a
// verified handshake doesn't lift the limit. A certificate that is rejected
// after the machine's own agent was accepted shows at once, and is audited when
// the 24 hours have passed.
func TestVerifiedHandshakeDoesNotLiftTheLimitOnRejections(test *testing.T) {
	hub := startTestHub(test)
	machine := hub.leaveEnrolled(test)
	accepted, rejected := machine.fake.presented, selfSigned(test, newKey(test))
	listener := &droppingListener{Listener: machine.listener}
	machine.fake.present(rejected)
	serveFakeAgent(test, machine.fake, listener)
	hub.wantRejections(test, machine, "at first", 1)

	machine.fake.present(accepted)
	hub.eventually(test, "the machine is up", func() bool { return hub.state(test, machine.id) == machines.StateUp })
	machine.fake.present(rejected)
	listener.dropConnections()
	hub.wantRejections(test, machine, "after a verified handshake", 1)
	if state := hub.state(test, machine.id); state != machines.StateCertificateRejected {
		test.Errorf("state = %s, want certificateRejected at once", state)
	}
	hub.clock.advance(rejectionAuditInterval - time.Second)
	hub.wantRejections(test, machine, "a second before the day is over", 1)
	hub.clock.advance(time.Second)
	hub.wantRejections(test, machine, "when the day is over", 2)
}

// AC-14 (settled: at most one entry per machine and reason in 24 hours): the
// limit is the machine's, not one spell of dialing's. It still holds when the hub
// stopped dialing, because the machine's token expired, and dials again for a
// new one.
func TestNewTokenDoesNotLiftTheLimitOnRejections(test *testing.T) {
	hub := startTestHub(test)
	machine := connectionsOfEveryKind["enrollment pending"](test, hub)
	machine.fake.present(hub.issueFromCA(test, machine.id, newKey(test), nil))
	serveFakeAgent(test, machine.fake, machine.listener)
	hub.wantRejections(test, machine, "with the first token", 1)

	hub.clock.advance(time.Hour)
	hub.eventually(test, "the hub stops dialing", func() bool {
		return hub.loggedFor(machine.id, "not dialing: the machine has no certificate and no usable token, or isn't registered")
	})
	machine.fake.present(hub.issueFromCA(test, machine.id, newKey(test), nil))
	hub.issueToken(test, machine.id)
	hub.wantRejections(test, machine, "with a new token", 1)
	if !hub.loggedFor(machine.id, unauditedRejectionMessage) {
		test.Error("the rejection after the new token wasn't logged as too early to be audited")
	}
}

// AC-14 (settled: at most one entry per machine and reason in 24 hours): each
// machine has its own limit, also for the same certificate.
func TestEachMachineHasItsOwnLimitOnRejections(test *testing.T) {
	hub := startTestHub(test)
	first, second := hub.leaveEnrolled(test), hub.leaveEnrolled(test)
	rejected := selfSigned(test, newKey(test))
	first.fake.present(rejected)
	serveFakeAgent(test, first.fake, first.listener)
	hub.wantRejections(test, first, "the first machine", 1)

	second.fake.present(rejected)
	serveFakeAgent(test, second.fake, second.listener)
	hub.wantRejections(test, second, "the second machine", 1)
	second.fake.present(selfSigned(test, newKey(test)))
	hub.wantRejections(test, second, "the second machine, with another certificate", 1)
	hub.wantRejections(test, first, "the first machine still", 1)
}

// AC-14 (settled: at most one entry per machine and reason in 24 hours): a
// throwaway certificate doesn't use up the entry of one issued to another
// machine. A rejection for another reason is audited at once, and lifts the
// limit of neither reason; what came too early is logged once for each, also
// when the two reasons alternate.
func TestEachReasonHasItsOwnLimitOnRejections(test *testing.T) {
	hub := startTestHub(test)
	machine := hub.leaveEnrolled(test)
	issuedToAnother := hub.issueFromCA(test, "another", newKey(test), nil)
	machine.fake.present(selfSigned(test, newKey(test)))
	serveFakeAgent(test, machine.fake, machine.listener)
	hub.wantRejections(test, machine, "a throwaway certificate", 1)

	machine.fake.present(issuedToAnother)
	hub.wantRejections(test, machine, "another machine's certificate on the same day", 2)
	if details := hub.rejectionsOf(test, machine.id)[1].Details; details["reason"] != string(rejectionWrongMachine) ||
		details["fingerprint"] != fingerprint(issuedToAnother.Certificate[0]) {
		test.Errorf("the second entry has details %v, want the other machine's certificate", details)
	}

	certificatesTooEarly := []*tls.Certificate{selfSigned(test, newKey(test)), hub.issueFromCA(test, "another", newKey(test), nil)}
	for range 2 {
		for _, certificate := range certificatesTooEarly {
			machine.fake.present(certificate)
			hub.wantRejections(test, machine, "another certificate for a reason already audited that day", 2)
		}
	}
	if loggedTimes := hub.loggedTimes(machine.id, unauditedRejectionMessage); loggedTimes != len(certificatesTooEarly) {
		test.Errorf("%d rejections logged as too early, want each of %d once", loggedTimes, len(certificatesTooEarly))
	}
}

// AC-14 (settled: at most one entry per machine and reason in 24 hours): an
// agent that is refused for one reason and another in turn gets one entry for
// each. The same two certificates aren't audited again after the day; when
// every certificate is another, each reason gets its next entry then.
func TestAlternatingReasonsAreAuditedOnceEachADay(test *testing.T) {
	cases := map[string]struct {
		certificatesPerReason int
		wantAfterTheDay       int
	}{
		"the same two certificates":          {certificatesPerReason: 1, wantAfterTheDay: 2},
		"both certificates change each time": {certificatesPerReason: 8, wantAfterTheDay: 4},
	}
	for name, alternating := range cases {
		test.Run(name, func(test *testing.T) {
			hub := startTestHub(test)
			machine := hub.leaveEnrolled(test)
			certificates := make([]*tls.Certificate, 0, 2*alternating.certificatesPerReason)
			for range alternating.certificatesPerReason {
				certificates = append(certificates, selfSigned(test, newKey(test)), hub.issueFromCA(test, "another", newKey(test), nil))
			}
			serveFakeAgent(test, machine.fake, &changingCertificateListener{Listener: machine.listener, fake: machine.fake, certificates: certificates})
			wantEntries := func(when string, want int) {
				test.Helper()
				hub.eventually(test, fmt.Sprintf("the rejections are audited: %s", when), func() bool {
					return len(hub.rejectionsOf(test, machine.id)) >= want
				})
				hub.wantRejections(test, machine, when, want)
				entriesByReason := map[any]int{}
				for _, rejection := range hub.rejectionsOf(test, machine.id) {
					entriesByReason[rejection.Details["reason"]]++
				}
				for _, reason := range []rejectionReason{rejectionNotFromAgentCA, rejectionWrongMachine} {
					if entriesByReason[string(reason)] != want/2 {
						test.Errorf("%s: %d entries for %s, want %d", when, entriesByReason[string(reason)], reason, want/2)
					}
				}
			}
			wantEntries("on the first day", 2)
			hub.clock.advance(rejectionAuditInterval - time.Second)
			wantEntries("a second before the day is over", 2)
			hub.clock.advance(time.Second)
			wantEntries("when the day is over", alternating.wantAfterTheDay)
		})
	}
}

// AC-14: an entry that couldn't be written is written at a later attempt: the
// rejection counts as audited, and the 24 hours begin, only once it is. The
// machine shows certificate rejected all the same.
func TestRejectionIsAuditedOnceTheAuditLogWorks(test *testing.T) {
	hub := startTestHub(test)
	machine := hub.leaveEnrolled(test)
	hub.executeOnAudit(test, `
		CREATE TRIGGER refuse_rejection BEFORE INSERT ON audit_entries WHEN NEW.action = 'machine.certificate_rejected'
		BEGIN SELECT RAISE(ABORT, 'refused by the test'); END`)
	machine.fake.present(selfSigned(test, newKey(test)))
	serveFakeAgent(test, machine.fake, machine.listener)
	hub.eventually(test, "auditing failed, and the machine shows certificate rejected all the same", func() bool {
		return hub.loggedTimes(machine.id, "auditing a rejected certificate failed") >= 2 &&
			hub.state(test, machine.id) == machines.StateCertificateRejected
	})
	hub.executeOnAudit(test, "DROP TRIGGER refuse_rejection")
	hub.wantRejections(test, machine, "once the audit log works", 1)
}

// AC-12, AC-14 (settled: a certificate from the agent CA on a machine
// awaiting enrollment): an agent that presents a certificate from the agent
// CA is held to the certificate checks, also on a machine with no
// certificate yet. It isn't asked to enroll.
func TestAgentCACertificateOnAMachineAwaitingEnrollmentIsRejected(test *testing.T) {
	hub := startTestHub(test)
	listener, port := listenLoopback(test)
	issued := hub.register(test, loopbackAddress, port)
	fake, _ := pendingFake(test, tokenBytes(test, issued.Token))
	fake.presented = hub.issueFromCA(test, issued.MachineID, newKey(test), nil)
	serveFakeAgent(test, fake, listener)

	hub.eventually(test, "the certificate is rejected", func() bool {
		return fake.handshakeCount() >= 3 && hub.dialer.Connections()[issued.MachineID].Status == machines.ConnectionCertificateRejected
	})
	if calls := fake.totalCalls(); calls != 0 {
		test.Errorf("%d RPCs reached the agent, want none", calls)
	}
	if state := hub.state(test, issued.MachineID); state != machines.StateCertificateRejected {
		test.Errorf("state = %s, want certificateRejected", state)
	}
	rejections := hub.auditRecords(test, "machine.certificate_rejected")
	if len(rejections) != 1 || rejections[0].Details["reason"] != "notCurrent" {
		test.Errorf("rejections %+v, want one, as not current", rejections)
	}
	// The token still runs out, and the machine then shows that.
	hub.clock.advance(15 * time.Minute)
	hub.eventually(test, "the hub stops dialing", func() bool {
		return hub.dialer.Connections()[issued.MachineID].Status == machines.ConnectionNone &&
			hub.state(test, issued.MachineID) == machines.StateTokenExpired
	})
}

// AC-16: after each failed attempt the hub waits, from 1 second doubling to
// 60 seconds, each wait shortened by jitter and never outside those bounds.
// It resolves the machine's hostname again at every attempt. A wake-up (a
// new token) starts the backoff over.
func TestHubRedialsWithBackoffAndResolvesEachTime(test *testing.T) {
	hub := newTestHub(test)
	hub.resolver.resolve = func(string, int) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr(loopbackAddress)}, nil
	}
	issued := hub.register(test, "agent.example", closedPort(test))
	hub.start(test)

	const attempts = 10
	hub.eventually(test, "the hub has waited after ten failed attempts", func() bool { return len(hub.waits.all()) >= attempts })
	waits := hub.waits.all()[:attempts]
	nominal := time.Second
	jitterSeen := false
	for attempt, wait := range waits {
		shortest := max(time.Second, time.Duration(float64(nominal)*(1-backoffJitter)))
		if wait < shortest || wait > nominal {
			test.Errorf("wait %d was %v, want between %v and %v", attempt+1, wait, shortest, nominal)
		}
		if wait != nominal {
			jitterSeen = true
		}
		nominal = min(2*nominal, 60*time.Second)
	}
	if !jitterSeen {
		test.Errorf("waits %v have no jitter", waits)
	}
	if last := waits[attempts-1]; last < 48*time.Second {
		test.Errorf("the tenth wait was %v, want the backoff at its 60 s limit", last)
	}
	if lookups := hub.resolver.lookupCount("agent.example"); lookups < attempts {
		test.Errorf("%d lookups of the hostname in %d attempts, want one per attempt", lookups, attempts)
	}

	// A new token wakes the dialer, and the backoff starts over.
	waitsBeforeWake := len(hub.waits.all())
	hub.issueToken(test, issued.MachineID)
	hub.eventually(test, "the backoff has started over", func() bool {
		for _, wait := range hub.waits.all()[waitsBeforeWake:] {
			if wait <= time.Second {
				return true
			}
		}
		return false
	})
}

// AC-16: the address the hostname resolves to at one attempt isn't kept
// for the next. An agent that moved is found.
func TestHubFindsAnAgentWhoseAddressChanged(test *testing.T) {
	hub := newTestHub(test)
	listener, port := listenLoopback(test)
	// Nothing listens on 127.0.0.2: the first three attempts go there.
	hub.resolver.resolve = func(_ string, lookup int) ([]netip.Addr, error) {
		if lookup <= 3 {
			return []netip.Addr{netip.MustParseAddr("127.0.0.2")}, nil
		}
		return []netip.Addr{netip.MustParseAddr(loopbackAddress)}, nil
	}
	issued := hub.register(test, "agent.example", port)
	stateDirectory := test.TempDir()
	enrollAgent(test, stateDirectory, hub.identity.Pin, issued.Token)
	serveAgent(test, stateDirectory, listener)
	hub.start(test)

	hub.eventually(test, "the hub is connected to the agent at its new address", func() bool {
		return hub.dialer.Connections()[issued.MachineID].Status == machines.ConnectionUp
	})
	// Three attempts at the old address, the enrollment, and the connection.
	if lookups := hub.resolver.lookupCount("agent.example"); lookups != 5 {
		test.Errorf("%d lookups, want 5: one per attempt", lookups)
	}
}

// AC-16: a hostname that doesn't resolve is a failed attempt like any
// other, and is resolved again at the next.
func TestHubRetriesAHostnameThatDoesNotResolve(test *testing.T) {
	hub := newTestHub(test)
	hub.resolver.resolve = func(string, int) ([]netip.Addr, error) { return nil, errors.New("no such host") }
	issued := hub.register(test, "agent.example", 7475)
	hub.start(test)
	hub.eventually(test, "the hub has retried", func() bool { return hub.resolver.lookupCount("agent.example") >= 4 })
	if state := hub.state(test, issued.MachineID); state != machines.StateAwaitingEnrollment {
		test.Errorf("state = %s, want awaitingEnrollment", state)
	}
}

// AC-16: on shutdown the dialer closes its connections and stops, whatever
// its machines are doing: one connected, one waiting an hour to retry, one
// in the middle of a handshake that never completes.
func TestDialerStopsCleanly(test *testing.T) {
	hub := newTestHub(test)
	// Real waits, so the unreachable machine is in a long one.
	hub.dialer.startWait = func(time.Duration) *time.Timer { return time.NewTimer(time.Hour) }
	stop := hub.start(test)
	plainListener, port := listenLoopback(test)
	agentListener := &countingListener{Listener: plainListener}
	connected := hub.register(test, loopbackAddress, port)
	stateDirectory := test.TempDir()
	enrollAgent(test, stateDirectory, hub.identity.Pin, connected.Token)
	serveAgent(test, stateDirectory, agentListener)
	hub.eventually(test, "the hub is connected to the enrolled agent", func() bool {
		return hub.dialer.Connections()[connected.MachineID].Status == machines.ConnectionUp
	})
	// A listener nobody accepts from: the hub's handshake gets no answer.
	silentListener, silentPort := listenLoopback(test)
	defer func() {
		if closeError := silentListener.Close(); closeError != nil {
			test.Error(closeError)
		}
	}()
	hub.register(test, loopbackAddress, silentPort)
	// Taken last: a listener opened after it could be given its port.
	unreachable := hub.register(test, loopbackAddress, closedPort(test))
	hub.eventually(test, "the unreachable machine's first attempt has failed", func() bool {
		return hub.loggedFor(unreachable.MachineID, "the agent wasn't reached")
	})

	if openConnections := agentListener.openConnections.Load(); openConnections != 1 {
		test.Fatalf("the agent has %d open connections before the stop, want the hub's one", openConnections)
	}
	stopping := time.Now()
	stop()
	if stopped := time.Since(stopping); stopped > 5*time.Second {
		test.Errorf("the dialer took %v to stop", stopped)
	}
	if connection := hub.dialer.Connections()[connected.MachineID].Status; connection != machines.ConnectionNone {
		test.Errorf("connection after the stop = %q, want none", connection)
	}
	// The agent sees the hub's connection closed, and closes its end.
	hub.eventually(test, "the agent has no open connection left", func() bool { return agentListener.openConnections.Load() == 0 })
}

// AC-12 (settled: which machines are dialed): at start the dialer dials the
// machines registered before, by the same path as a wake-up, and doesn't
// dial one whose token has expired.
func TestWakeAllDialsTheMachinesRegisteredBefore(test *testing.T) {
	hub := newTestHub(test)
	listener, port := listenLoopback(test)
	issued := hub.register(test, loopbackAddress, port)
	expired := hub.register(test, loopbackAddress, closedPort(test))
	hub.execute(test, "UPDATE machines SET token_expires_at = 0 WHERE id = ?", expired.MachineID)
	stateDirectory := test.TempDir()
	enrollAgent(test, stateDirectory, hub.identity.Pin, issued.Token)
	serveAgent(test, stateDirectory, listener)

	// A second dialer over the same database, as after a restart: nothing
	// woke it for these machines.
	restarted, dialerError := NewDialer(Config{
		MainDatabase: hub.mainDatabase, AuditLog: hub.auditLog, AgentCA: hub.agentCA, Identity: hub.identity, Now: hub.clock.now,
		LookupIP: hub.resolver.lookupIP, ModuleSettings: hub.moduleSettings, ScreenValidator: screenValidator(test), Logger: hub.dialer.logger,
	})
	if dialerError != nil {
		test.Fatal(dialerError)
	}
	restarted.startWait = hub.waits.start
	hub.dialer = restarted
	if wakeError := restarted.WakeAll(context.Background()); wakeError != nil {
		test.Fatal(wakeError)
	}
	hub.start(test)

	hub.eventually(test, "the machine registered before is enrolled and connected", func() bool {
		return restarted.Connections()[issued.MachineID].Status == machines.ConnectionUp
	})
	hub.eventually(test, "the machine with the expired token isn't dialed", func() bool {
		return hub.loggedFor(expired.MachineID, "not dialing: the machine has no certificate and no usable token, or isn't registered")
	})
	if hub.loggedFor(expired.MachineID, "the agent wasn't reached") {
		test.Error("the hub dialed a machine whose token had expired")
	}
}

// AC-3 (settled in review of task a): the real dialer's connections carry
// the protocol's size limits. A BeginEnrollment response over the limit
// fails the call and isn't processed: without the limit the hub would read
// its signing request, find it malformed and reject the token.
func TestDialerRefusesAnOversizedMessage(test *testing.T) {
	hub := startTestHub(test)
	listener, port := listenLoopback(test)
	issued := hub.register(test, loopbackAddress, port)
	fake, _ := pendingFake(test, tokenBytes(test, issued.Token))
	oversized := &agentprotocol.BeginEnrollmentResponse{
		Token: tokenBytes(test, issued.Token), CertificateSigningRequest: make([]byte, agentprotocol.MaximumMessageBytes+1),
	}
	fake.begin = func() (*agentprotocol.BeginEnrollmentResponse, error) { return oversized, nil }
	serveFakeAgent(test, fake, listener)

	hub.eventually(test, "the hub has asked the agent to enroll three times", func() bool {
		return fake.callCount(agentprotocol.Agent_BeginEnrollment_FullMethodName) >= 3
	})
	if !strings.Contains(hub.logs.String(), `"msg":"asking the agent to enroll failed","machine":"`+issued.MachineID+`","code":"ResourceExhausted"`) {
		test.Errorf("the hub didn't log the refused message as ResourceExhausted; the end of its log:\n%s", hub.logTail())
	}
	if failures := hub.auditRecords(test, "machine.enrollment_failed"); len(failures) != 0 {
		test.Errorf("the hub processed the oversized response: %+v", failures)
	}
	if state := hub.state(test, issued.MachineID); state != machines.StateAwaitingEnrollment {
		test.Errorf("state = %s, want awaitingEnrollment still", state)
	}
	wantNoToken(test, "the hub's log", hub.logs.String(), issued.Token)
}

// connectTo makes the dialer's own connection to machine, as attempt does,
// and waits until it is ready.
func (hub *testHub) connectTo(test *testing.T, machineID string) (agentprotocol.AgentClient, *grpc.ClientConn) {
	test.Helper()
	machine, found, loadError := loadMachine(context.Background(), hub.mainDatabase, machineID)
	if loadError != nil || !found {
		test.Fatalf("loading machine %s: found %v, %v", machineID, found, loadError)
	}
	attempt := &connectionAttempt{dialer: hub.dialer, machine: machine}
	connection, clientError := attempt.newConnection()
	if clientError != nil {
		test.Fatal(clientError)
	}
	test.Cleanup(func() {
		if closeError := connection.Close(); closeError != nil {
			test.Errorf("closing the connection: %v", closeError)
		}
	})
	if !waitUntilReady(context.Background(), connection) {
		test.Fatalf("the connection to machine %s didn't become ready", machineID)
	}
	return agentprotocol.NewAgentClient(connection), connection
}

// AC-12, AC-14, AC-20 (settled: RPC allowlists), AC-1 of
// m1/metrics-collection for StreamMetrics, ACs 1 and 4 of m1/agent-update
// for the version handshake and StartUpdate, and m1/module-sdk (settled
// before tasks e and f) for the module RPCs: the connections the dialer
// makes refuse, before anything is sent, every RPC their kind doesn't allow.
// The version handshake can be called on every kind. Beside it, on an
// enrollment connection only the enrollment pair can be called; on a
// normal one, everything but that pair; on a renewal-only one, to an agent
// that presented the machine's current certificate after its expiry, only
// the renewal pair.
func TestDialerConnectionsAllowOnlyTheirKindsCalls(test *testing.T) {
	callAll := func(connection *grpc.ClientConn) map[string]error {
		client := agentprotocol.NewAgentClient(connection)
		timeoutContext, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()
		callErrors := map[string]error{}
		_, callErrors[versionMethod] = agenthandshake.NewVersionHandshakeClient(connection).
			GetProtocolVersion(timeoutContext, &agenthandshake.GetProtocolVersionRequest{})
		_, callErrors[agentprotocol.Agent_BeginEnrollment_FullMethodName] = client.BeginEnrollment(timeoutContext, &agentprotocol.BeginEnrollmentRequest{})
		_, callErrors[agentprotocol.Agent_CompleteEnrollment_FullMethodName] = client.CompleteEnrollment(timeoutContext, &agentprotocol.CompleteEnrollmentRequest{})
		_, callErrors[agentprotocol.Agent_BeginRenewal_FullMethodName] = client.BeginRenewal(timeoutContext, &agentprotocol.BeginRenewalRequest{})
		_, callErrors[agentprotocol.Agent_CompleteRenewal_FullMethodName] = client.CompleteRenewal(timeoutContext, &agentprotocol.CompleteRenewalRequest{})
		_, callErrors[agentprotocol.Agent_GetConnectionReport_FullMethodName] = client.GetConnectionReport(timeoutContext, &agentprotocol.GetConnectionReportRequest{})
		_, callErrors[agentprotocol.Agent_Heartbeat_FullMethodName] = client.Heartbeat(timeoutContext, &agentprotocol.HeartbeatRequest{})
		_, callErrors[agentprotocol.Agent_StartUpdate_FullMethodName] = client.StartUpdate(timeoutContext, &agentprotocol.StartUpdateRequest{})
		stream, streamError := client.StreamMetrics(timeoutContext)
		if streamError == nil {
			// What the agent answered arrives with the first receive.
			_, streamError = stream.Recv()
		}
		callErrors[agentprotocol.Agent_StreamMetrics_FullMethodName] = streamError
		descriptions, descriptionsError := client.DescribeModules(timeoutContext, &agentprotocol.DescribeModulesRequest{})
		if descriptionsError == nil {
			_, descriptionsError = descriptions.Recv()
		}
		callErrors[agentprotocol.Agent_DescribeModules_FullMethodName] = descriptionsError
		_, callErrors[agentprotocol.Agent_SetModules_FullMethodName] = client.SetModules(timeoutContext, &agentprotocol.SetModulesRequest{})
		_, callErrors[agentprotocol.Agent_ExecuteCapability_FullMethodName] = client.ExecuteCapability(timeoutContext, &agentprotocol.ExecuteCapabilityRequest{})
		events, eventsError := client.StreamModuleEvents(timeoutContext, &agentprotocol.StreamModuleEventsRequest{})
		if eventsError == nil {
			_, eventsError = events.Recv()
		}
		callErrors[agentprotocol.Agent_StreamModuleEvents_FullMethodName] = eventsError
		return callErrors
	}
	enrollmentCalls := map[string]struct{}{
		versionMethod: {},
		agentprotocol.Agent_BeginEnrollment_FullMethodName: {}, agentprotocol.Agent_CompleteEnrollment_FullMethodName: {},
	}
	renewalOnlyCalls := map[string]struct{}{
		versionMethod: {},
		agentprotocol.Agent_BeginRenewal_FullMethodName: {}, agentprotocol.Agent_CompleteRenewal_FullMethodName: {},
	}
	normalCalls := map[string]struct{}{
		versionMethod: {},
		agentprotocol.Agent_BeginRenewal_FullMethodName: {}, agentprotocol.Agent_CompleteRenewal_FullMethodName: {},
		agentprotocol.Agent_GetConnectionReport_FullMethodName: {}, agentprotocol.Agent_Heartbeat_FullMethodName: {},
		agentprotocol.Agent_StreamMetrics_FullMethodName: {}, agentprotocol.Agent_StartUpdate_FullMethodName: {},
		agentprotocol.Agent_DescribeModules_FullMethodName: {}, agentprotocol.Agent_SetModules_FullMethodName: {},
		agentprotocol.Agent_ExecuteCapability_FullMethodName: {}, agentprotocol.Agent_StreamModuleEvents_FullMethodName: {},
	}
	check := func(test *testing.T, fake *fakeAgent, callErrors map[string]error, allowedCalls map[string]struct{}) {
		test.Helper()
		if methodCount := len(servedMethods()); len(callErrors) != methodCount {
			test.Fatalf("%d RPCs called, but the services have %d: add the new one to this test", len(callErrors), methodCount)
		}
		for method, callError := range callErrors {
			_, wantAllowed := allowedCalls[method]
			denied := status.Code(callError) == codes.PermissionDenied
			reached := fake.callCount(method)
			if wantAllowed && (denied || reached != 1) {
				test.Errorf("%s: error %v, reached the agent %d times; want it allowed", method, callError, reached)
			}
			if !wantAllowed && (!denied || reached != 0) {
				test.Errorf("%s: error %v, reached the agent %d times; want it refused before it was sent", method, callError, reached)
			}
		}
	}

	// The dialers aren't running: the test makes their connections itself. Each
	// kind has a hub of its own: an agent can get the port of one before it,
	// whose machine a hub would still have.
	test.Run("enrollment", func(test *testing.T) {
		hub := newTestHub(test)
		listener, port := listenLoopback(test)
		issued := hub.register(test, loopbackAddress, port)
		fake, _ := pendingFake(test, tokenBytes(test, issued.Token))
		serveFakeAgent(test, fake, listener)
		_, connection := hub.connectTo(test, issued.MachineID)
		check(test, fake, callAll(connection), enrollmentCalls)
	})

	test.Run("normal", func(test *testing.T) {
		hub := newTestHub(test)
		listener, port := listenLoopback(test)
		issued := hub.register(test, loopbackAddress, port)
		key := newKey(test)
		current := hub.issueFromCA(test, issued.MachineID, key, nil)
		hub.execute(test, `
			INSERT INTO agent_certificates (machine_id, role, certificate, fingerprint, serial, not_before, not_after, agent_ca_id)
			VALUES (?, 'current', ?, '', '', 0, 0, ?)`, issued.MachineID, current.Certificate[0], hub.agentCA.ID)
		fake := &fakeAgent{presented: current}
		serveFakeAgent(test, fake, listener)
		_, connection := hub.connectTo(test, issued.MachineID)
		check(test, fake, callAll(connection), normalCalls)
	})

	test.Run("renewal only", func(test *testing.T) {
		hub := newTestHub(test)
		listener, port := listenLoopback(test)
		issued := hub.register(test, loopbackAddress, port)
		expiredCertificate := hub.issueFromCA(test, issued.MachineID, newKey(test), nil)
		hub.execute(test, `
			INSERT INTO agent_certificates (machine_id, role, certificate, fingerprint, serial, not_before, not_after, agent_ca_id)
			VALUES (?, 'current', ?, '', '', 0, 0, ?)`, issued.MachineID, expiredCertificate.Certificate[0], hub.agentCA.ID)
		hub.clock.advance(agentCertificateLifetime + time.Second)
		fake := &fakeAgent{presented: expiredCertificate}
		serveFakeAgent(test, fake, listener)
		_, connection := hub.connectTo(test, issued.MachineID)
		check(test, fake, callAll(connection), renewalOnlyCalls)
	})

	// A method name that only resembles an allowed one is refused too, and a
	// streaming call is held to the same list.
	test.Run("other names and streams", func(test *testing.T) {
		hub := newTestHub(test)
		listener, port := listenLoopback(test)
		issued := hub.register(test, loopbackAddress, port)
		fake, _ := pendingFake(test, tokenBytes(test, issued.Token))
		serveFakeAgent(test, fake, listener)
		_, connection := hub.connectTo(test, issued.MachineID)
		timeoutContext, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()
		for _, method := range lookalikeMethods(agentprotocol.Agent_BeginEnrollment_FullMethodName) {
			invokeError := connection.Invoke(timeoutContext, method, &agentprotocol.BeginEnrollmentRequest{}, &agentprotocol.BeginEnrollmentResponse{})
			if status.Code(invokeError) != codes.PermissionDenied {
				test.Errorf("calling %q: error %v, want PermissionDenied", method, invokeError)
			}
		}
		_, streamError := connection.NewStream(timeoutContext, &grpc.StreamDesc{ServerStreams: true}, agentprotocol.Agent_Heartbeat_FullMethodName)
		if status.Code(streamError) != codes.PermissionDenied {
			test.Errorf("a stream of a call the kind doesn't allow: error %v, want PermissionDenied", streamError)
		}
		if calls := fake.totalCalls(); calls != 0 {
			test.Errorf("%d calls reached the agent, want none", calls)
		}
	})
}

// lookalikeMethods returns names that resemble method, a full method name,
// without being it.
func lookalikeMethods(method string) []string {
	lastSlash := strings.LastIndex(method, "/")
	return []string{
		strings.TrimPrefix(method, "/"),
		method + "/",
		method + "Extra",
		"/" + method,
		strings.ToLower(method),
		method[:len(method)-1],
		fmt.Sprintf("%s/%s", method[:lastSlash], method[lastSlash:]),
		"/other.Service" + method,
		url.PathEscape(method),
		"",
	}
}

// AC-12 (settled: one gRPC connection per attempt): an attempt's connection
// is never replaced. When it drops, gRPC doesn't reconnect, so a call can't
// reach whatever answers at the address next: both enrollment calls see the
// peer whose certificate was checked.
func TestAttemptNeverConnectsASecondTime(test *testing.T) {
	hub := newTestHub(test)
	listener, port := listenLoopback(test)
	issued := hub.register(test, loopbackAddress, port)
	first, _ := pendingFake(test, tokenBytes(test, issued.Token))
	stopFirst := serveFakeAgent(test, first, listener)
	client, _ := hub.connectTo(test, issued.MachineID)
	timeoutContext, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if _, beginError := client.BeginEnrollment(timeoutContext, &agentprotocol.BeginEnrollmentRequest{}); beginError != nil {
		test.Fatal(beginError)
	}

	stopFirst()
	second, _ := pendingFake(test, tokenBytes(test, issued.Token))
	relistener, _ := listenOn(test, port)
	serveFakeAgent(test, second, relistener)
	// Long enough for gRPC to have reconnected, if it could.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, completeError := client.CompleteEnrollment(timeoutContext, &agentprotocol.CompleteEnrollmentRequest{}); completeError == nil {
			test.Fatal("a call on the dropped connection succeeded")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if handshakes, calls := second.handshakeCount(), second.totalCalls(); handshakes != 0 || calls != 0 {
		test.Errorf("the attempt connected again: %d handshakes and %d calls at the second agent", handshakes, calls)
	}
}
