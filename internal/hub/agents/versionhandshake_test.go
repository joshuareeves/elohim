package agents

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"maps"
	"math"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/machines"
	"elohim/internal/shared/agenthandshake"
	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/version"
)

// Tests for spec m1/agent-update AC-1: the version handshake.

// versionMethod is the version handshake's one RPC, by full method name.
const versionMethod = agenthandshake.VersionHandshake_GetProtocolVersion_FullMethodName

const incompatibleMessage = "the agent is incompatible: it speaks no protocol version the hub does, and needs a reinstall"

const unauditedMessage = "the agent is incompatible, with another answer too soon after the last audit entry to be audited"

// servedMethods returns the full names of every RPC an agent serves: the
// version handshake's and the Agent service's.
func servedMethods() []string {
	handshakeService, agentService := agenthandshake.VersionHandshake_ServiceDesc, agentprotocol.Agent_ServiceDesc
	methods := make([]string, 0, len(handshakeService.Methods)+len(agentService.Methods)+len(agentService.Streams))
	for _, method := range handshakeService.Methods {
		methods = append(methods, fmt.Sprintf("/%s/%s", handshakeService.ServiceName, method.MethodName))
	}
	for _, method := range agentService.Methods {
		methods = append(methods, fmt.Sprintf("/%s/%s", agentService.ServiceName, method.MethodName))
	}
	for _, stream := range agentService.Streams {
		methods = append(methods, fmt.Sprintf("/%s/%s", agentService.ServiceName, stream.StreamName))
	}
	return methods
}

// versionAnswer is how a fake agent answers the version handshake; the test
// can change it while the agent serves.
type versionAnswer struct {
	answer atomic.Pointer[func(ctx context.Context) (*agenthandshake.GetProtocolVersionResponse, error)]
}

func (versionAnswer *versionAnswer) set(answer func(ctx context.Context) (*agenthandshake.GetProtocolVersionResponse, error)) {
	versionAnswer.answer.Store(&answer)
}

// setVersion has the agent say that it speaks protocolMajor and is of
// agentVersion.
func (versionAnswer *versionAnswer) setVersion(protocolMajor uint32, agentVersion string) {
	versionAnswer.set(func(context.Context) (*agenthandshake.GetProtocolVersionResponse, error) {
		return &agenthandshake.GetProtocolVersionResponse{ProtocolMajor: protocolMajor, AgentVersion: agentVersion}, nil
	})
}

// answerOn has fake answer the version handshake from versionAnswer.
func (versionAnswer *versionAnswer) answerOn(fake *fakeAgent) {
	fake.protocolVersion = func(ctx context.Context) (*agenthandshake.GetProtocolVersionResponse, error) {
		return (*versionAnswer.answer.Load())(ctx)
	}
}

// reachableMachine is a registered machine with a fake agent the hub would
// work with, which isn't serving yet.
type reachableMachine struct {
	id       string
	port     int
	fake     *fakeAgent
	listener net.Listener
}

// connectionsOfEveryKind registers a machine, by the kind of connection its
// agent's certificate gets from the hub: enrollment pending, its current
// certificate, and its current certificate after it expired.
var connectionsOfEveryKind = map[string]func(test *testing.T, hub *testHub) reachableMachine{
	"enrollment pending": func(test *testing.T, hub *testHub) reachableMachine {
		listener, port := listenLoopback(test)
		issued := hub.register(test, loopbackAddress, port)
		fake, _ := pendingFake(test, tokenBytes(test, issued.Token))
		return reachableMachine{id: issued.MachineID, port: port, fake: fake, listener: listener}
	},
	"current certificate": func(test *testing.T, hub *testHub) reachableMachine { return hub.leaveEnrolled(test) },
	"expired certificate": func(test *testing.T, hub *testHub) reachableMachine {
		machine := hub.leaveEnrolled(test)
		hub.clock.advance(agentCertificateLifetime + time.Second)
		return machine
	},
}

// leaveEnrolled enrolls a machine with the real agent and stops that agent.
// The returned one holds its certificate, and answers heartbeats.
func (hub *testHub) leaveEnrolled(test *testing.T) reachableMachine {
	test.Helper()
	enrolled := hub.enrollRealAgent(test)
	fake := hub.takeOver(test, enrolled)
	fake.heartbeat = (&heartbeatAnswers{}).answer
	hub.eventually(test, "the machine is down", func() bool { return hub.state(test, enrolled.machineID) == machines.StateDown })
	listener, _ := listenOn(test, enrolled.port)
	return reachableMachine{id: enrolled.machineID, port: enrolled.port, fake: fake, listener: listener}
}

// incompatibleEntries returns the audit entries of incompatible agents,
// oldest first.
func (hub *testHub) incompatibleEntries(test *testing.T) []audit.Record {
	test.Helper()
	return hub.auditRecords(test, "machine.agent_incompatible")
}

// AC-1: the version handshake is the first call on every kind of connection.
// While its answer is out the hub calls nothing else; once the agent has
// said it speaks the hub's protocol, the hub goes on with what the
// connection is for.
func TestVersionHandshakeIsTheFirstCallOnEveryConnection(test *testing.T) {
	nextCalls := map[string]string{
		"enrollment pending":  agentprotocol.Agent_BeginEnrollment_FullMethodName,
		"current certificate": agentprotocol.Agent_GetConnectionReport_FullMethodName,
		"expired certificate": agentprotocol.Agent_BeginRenewal_FullMethodName,
	}
	for name, arrange := range connectionsOfEveryKind {
		test.Run(name, func(test *testing.T) {
			hub := newTestHub(test)
			// The test holds the answer back while it looks.
			hub.dialer.versionCallTimeout = 10 * testTimeout
			hub.start(test)
			machine := arrange(test, hub)
			releaseAnswer := make(chan struct{})
			machine.fake.protocolVersion = func(context.Context) (*agenthandshake.GetProtocolVersionResponse, error) {
				<-releaseAnswer
				return &agenthandshake.GetProtocolVersionResponse{ProtocolMajor: 1, AgentVersion: "v0.3.0"}, nil
			}
			serveFakeAgent(test, machine.fake, machine.listener)

			hub.eventually(test, "the hub made the version handshake", func() bool { return machine.fake.callCount(versionMethod) == 1 })
			if calls := machine.fake.callsBesides(versionMethod); calls != 0 {
				test.Errorf("%d other RPCs reached the agent before it answered the version handshake", calls)
			}
			if connection := hub.dialer.Connections()[machine.id].Status; connection != machines.ConnectionNone {
				test.Errorf("connection = %q before the version handshake was answered, want none", connection)
			}
			close(releaseAnswer)
			hub.eventually(test, "the hub goes on with the connection", func() bool { return machine.fake.callCount(nextCalls[name]) >= 1 })
			if entries := hub.incompatibleEntries(test); len(entries) != 0 {
				test.Errorf("a compatible agent was audited as incompatible: %+v", entries)
			}
		})
	}
}

// AC-1: an agent that speaks any major but the hub's, 0 included, or that
// doesn't serve the version handshake, shows as incompatible on every kind of
// connection. One audit entry is written, however often the hub redials, and
// nothing else is ever called on it.
func TestAgentOfAnotherProtocolMajorIsIncompatible(test *testing.T) {
	answers := map[string]struct {
		// version is what the agent answers; nil is an agent without the
		// version handshake.
		version     *agenthandshake.GetProtocolVersionResponse
		wantDetails map[string]any
	}{
		"the next major": {
			version:     &agenthandshake.GetProtocolVersionResponse{ProtocolMajor: 2, AgentVersion: "v1.4.0"},
			wantDetails: map[string]any{"reason": "unsupportedProtocolMajor", "protocolMajor": float64(2), "agentVersion": "v1.4.0"},
		},
		// "The current major and the one before it" doesn't make 0 a major.
		"major 0": {
			version:     &agenthandshake.GetProtocolVersionResponse{ProtocolMajor: 0, AgentVersion: "v0.1.0"},
			wantDetails: map[string]any{"reason": "unsupportedProtocolMajor", "protocolMajor": float64(0), "agentVersion": "v0.1.0"},
		},
		"the largest major, and no version": {
			version:     &agenthandshake.GetProtocolVersionResponse{ProtocolMajor: math.MaxUint32},
			wantDetails: map[string]any{"reason": "unsupportedProtocolMajor", "protocolMajor": float64(math.MaxUint32)},
		},
		"no version handshake": {wantDetails: map[string]any{"reason": "noVersionHandshake"}},
	}
	for kindName, arrange := range connectionsOfEveryKind {
		for answerName, incompatible := range answers {
			test.Run(fmt.Sprintf("%s/%s", kindName, answerName), func(test *testing.T) {
				hub := startTestHub(test)
				machine := arrange(test, hub)
				lastSeenBefore := hub.lastSeen(test, machine.id)
				machine.fake.withoutVersionHandshake = incompatible.version == nil
				machine.fake.protocolVersion = func(context.Context) (*agenthandshake.GetProtocolVersionResponse, error) {
					return incompatible.version, nil
				}
				serveFakeAgent(test, machine.fake, machine.listener)

				hub.eventually(test, "the agent is incompatible, and again on redials", func() bool {
					return machine.fake.handshakeCount() >= 4 && hub.dialer.Connections()[machine.id].Status == machines.ConnectionIncompatible
				})
				if state := hub.state(test, machine.id); state != machines.StateIncompatible {
					test.Errorf("state = %s, want incompatible", state)
				}
				if calls := machine.fake.callsBesides(versionMethod); calls != 0 {
					test.Errorf("%d other RPCs reached the incompatible agent, want none", calls)
				}
				if lastSeen := hub.lastSeen(test, machine.id); (lastSeen == nil) != (lastSeenBefore == nil) ||
					lastSeen != nil && !lastSeen.Equal(*lastSeenBefore) {
					test.Errorf("last seen is %v, want %v still", lastSeen, lastSeenBefore)
				}

				entries := hub.incompatibleEntries(test)
				if len(entries) != 1 {
					test.Fatalf("%d machine.agent_incompatible entries after %d handshakes, want 1", len(entries), machine.fake.handshakeCount())
				}
				entry := entries[0]
				if entry.ActorType != audit.ActorSystem || entry.TargetType != "machine" || entry.TargetID != machine.id ||
					entry.TargetName != "Test machine" || entry.Result != audit.ResultFailure {
					test.Errorf("audit entry %+v, want a system failure on the machine", entry.Entry)
				}
				wantDetails := maps.Clone(incompatible.wantDetails)
				wantDetails["fingerprint"] = fingerprint(machine.fake.presented.Certificate[0])
				wantDetails["address"], wantDetails["port"] = loopbackAddress, float64(machine.port)
				if !maps.Equal(entry.Details, wantDetails) {
					test.Errorf("audit details %v, want %v", entry.Details, wantDetails)
				}
				if logged := hub.loggedTimes(machine.id, incompatibleMessage); logged != 1 {
					test.Errorf("the incompatible agent was logged %d times, want once", logged)
				}
			})
		}
	}
}

// AC-1: in M1 the hub speaks major 1 and no other.
func TestHubSpeaksOnlyTheFirstProtocolMajor(test *testing.T) {
	for _, protocolMajor := range []uint32{0, 1, 2, 3, math.MaxUint32} {
		if spoken := speaksProtocolMajor(protocolMajor); spoken != (protocolMajor == 1) {
			test.Errorf("speaksProtocolMajor(%d) = %v", protocolMajor, spoken)
		}
	}
	if version.AgentProtocolMajor != 1 {
		test.Error("the protocol has another major: the hub has to speak the one before it too")
	}
}

// wantBackoff fails the test unless waits are the dialer's backoff from its
// start: from 1 second doubling to a minute, each shortened by at most the
// jitter.
func wantBackoff(test *testing.T, waits []time.Duration) {
	test.Helper()
	nominal := time.Second
	for waitIndex, wait := range waits {
		if wait > nominal || wait < nominal*8/10 {
			test.Errorf("wait %d is %v, want %v less at most 20%% jitter", waitIndex+1, wait, nominal)
		}
		nominal = min(2*nominal, time.Minute)
	}
}

// AC-1 (settled): an incompatible agent is redialed with the usual backoff,
// so it isn't dialed faster than one that can't be reached.
func TestIncompatibleAgentIsRedialedWithBackoff(test *testing.T) {
	hub := startTestHub(test)
	listener, port := listenLoopback(test)
	fake, _ := pendingFake(test, make([]byte, tokenSize))
	fake.protocolVersion = func(context.Context) (*agenthandshake.GetProtocolVersionResponse, error) {
		return &agenthandshake.GetProtocolVersionResponse{ProtocolMajor: 2}, nil
	}
	serveFakeAgent(test, fake, listener)
	hub.register(test, loopbackAddress, port)

	const attempts = 8
	hub.eventually(test, "the hub has redialed often enough", func() bool { return len(hub.waits.all()) >= attempts })
	wantBackoff(test, hub.waits.all()[:attempts])
}

// AC-1 (settled): the machine stays incompatible until a later attempt says
// otherwise, also while that attempt is under way. An agent that was replaced
// by one the hub can work with then comes up.
func TestIncompatibleUntilALaterAttemptSaysOtherwise(test *testing.T) {
	hub := newTestHub(test)
	hub.dialer.versionCallTimeout = 10 * testTimeout
	hub.start(test)
	machine := hub.leaveEnrolled(test)
	var answer versionAnswer
	answer.setVersion(2, "v1.4.0")
	answer.answerOn(machine.fake)
	stopServing := serveFakeAgent(test, machine.fake, machine.listener)
	hub.eventually(test, "the agent is incompatible", func() bool { return hub.state(test, machine.id) == machines.StateIncompatible })

	answerHeld := make(chan struct{}, 1)
	releaseAnswer := make(chan struct{})
	answer.set(func(context.Context) (*agenthandshake.GetProtocolVersionResponse, error) {
		select {
		case answerHeld <- struct{}{}:
		default:
		}
		<-releaseAnswer
		return &agenthandshake.GetProtocolVersionResponse{ProtocolMajor: 1, AgentVersion: "v0.3.0"}, nil
	})
	select {
	case <-answerHeld:
	case <-time.After(testTimeout):
		test.Fatalf("the hub didn't redial; the end of its log:\n%s", hub.logTail())
	}
	if state := hub.state(test, machine.id); state != machines.StateIncompatible {
		test.Errorf("state = %s during the next attempt, want incompatible still", state)
	}
	close(releaseAnswer)
	hub.eventually(test, "the machine is up", func() bool { return hub.state(test, machine.id) == machines.StateUp })

	// An agent that isn't reached is down, not incompatible.
	answer.setVersion(2, "v1.4.0")
	stopServing()
	listener, _ := listenOn(test, machine.port)
	stopServing = serveFakeAgent(test, machine.fake, listener)
	hub.eventually(test, "the agent is incompatible again", func() bool { return hub.state(test, machine.id) == machines.StateIncompatible })
	stopServing()
	hub.eventually(test, "the machine is down", func() bool { return hub.state(test, machine.id) == machines.StateDown })
}

// wantIncompatibleEntries waits until the hub has had the answer the fake
// agent gives now over several attempts, so that the first of them has been
// dealt with, and fails the test unless want incompatible agents have been
// audited.
func (hub *testHub) wantIncompatibleEntries(test *testing.T, fake *fakeAgent, when string, want int) {
	test.Helper()
	callsBefore := fake.callCount(versionMethod)
	hub.eventually(test, fmt.Sprintf("the hub had the answer several times: %s", when), func() bool {
		return fake.callCount(versionMethod) >= callsBefore+4
	})
	if entries := hub.incompatibleEntries(test); len(entries) != want {
		test.Fatalf("%s: %d incompatible agents audited, want %d", when, len(entries), want)
	}
}

// AC-1 (settled: audited once per answer): an incompatible answer is audited
// when it is first given, again when the major or the version changes, and
// again after a compatible one, each a day after the one before. The same
// answer again adds nothing, however much later, nor does one after the agent
// wasn't reached or failed the version handshake.
func TestIncompatibleAnswersAreAuditedOnce(test *testing.T) {
	hub := startTestHub(test)
	machine := hub.leaveEnrolled(test)
	var answer versionAnswer
	answer.answerOn(machine.fake)
	answer.setVersion(2, "v1.4.0")
	stopServing := serveFakeAgent(test, machine.fake, machine.listener)
	wantEntries := func(when string, want int) {
		test.Helper()
		hub.wantIncompatibleEntries(test, machine.fake, when, want)
	}
	wantEntries("at first", 1)
	hub.clock.advance(incompatibleAuditInterval)
	wantEntries("a day later", 1)

	stopServing()
	hub.eventually(test, "the agent isn't reached", func() bool { return hub.dialer.Connections()[machine.id].Status == machines.ConnectionNone })
	plainListener, _ := listenOn(test, machine.port)
	listener := &droppingListener{Listener: plainListener}
	serveFakeAgent(test, machine.fake, listener)
	wantEntries("after the agent wasn't reached", 1)

	answer.set(func(context.Context) (*agenthandshake.GetProtocolVersionResponse, error) {
		return nil, status.Error(codes.Internal, "failed")
	})
	wantEntries("while the version handshake fails", 1)
	answer.setVersion(2, "v1.4.0")
	wantEntries("after the version handshake failed", 1)

	answer.setVersion(3, "v1.4.0")
	wantEntries("with another major", 2)
	hub.clock.advance(incompatibleAuditInterval)
	answer.setVersion(3, "v2.0.0")
	wantEntries("with another version", 3)
	hub.clock.advance(incompatibleAuditInterval)

	answer.setVersion(1, "v0.3.0")
	hub.eventually(test, "the machine is up", func() bool { return hub.state(test, machine.id) == machines.StateUp })
	answer.setVersion(3, "v2.0.0")
	listener.dropConnections()
	wantEntries("after a compatible answer", 4)
}

// AC-1 (settled: at most one entry per machine in 24 hours): an agent that
// answers differently every time gets one audit entry. Its other answers are
// logged, once each, and the one it still gives when the 24 hours have passed
// is audited then; one it no longer gives never is.
func TestIncompatibleAgentIsAuditedAtMostOnceADay(test *testing.T) {
	if incompatibleAuditInterval != 24*time.Hour {
		test.Errorf("the interval between audit entries is %v, want 24 hours", incompatibleAuditInterval)
	}
	hub := startTestHub(test)
	machine := hub.leaveEnrolled(test)
	var answer versionAnswer
	answer.answerOn(machine.fake)
	answer.setVersion(2, "v1.4.0")
	serveFakeAgent(test, machine.fake, machine.listener)
	wantEntries := func(when string, want int) {
		test.Helper()
		hub.wantIncompatibleEntries(test, machine.fake, when, want)
	}
	wantEntries("at first", 1)

	var changes atomic.Uint32
	answer.set(func(context.Context) (*agenthandshake.GetProtocolVersionResponse, error) {
		return &agenthandshake.GetProtocolVersionResponse{ProtocolMajor: 100 + changes.Add(1)}, nil
	})
	wantEntries("while every answer is another", 1)
	answer.setVersion(3, "v2.0.0")
	wantEntries("with an answer that stays", 1)
	if !hub.loggedWith(machine.id, unauditedMessage, `"protocolMajor":101`) {
		test.Error("an answer that came too early for an entry wasn't logged")
	}
	if loggedTimes := hub.loggedTimes(machine.id, unauditedMessage); loggedTimes != int(changes.Load())+1 {
		test.Errorf("%d answers logged as too early, want each of %d once", loggedTimes, changes.Load()+1)
	}

	hub.clock.advance(incompatibleAuditInterval - time.Second)
	wantEntries("a second before the day is over", 1)
	hub.clock.advance(time.Second)
	wantEntries("when the day is over", 2)
	if details := hub.incompatibleEntries(test)[1].Details; details["protocolMajor"] != float64(3) || details["agentVersion"] != "v2.0.0" {
		test.Errorf("the second entry has details %v, want the answer still given then", details)
	}

	// An answer in between that isn't given any more is never audited.
	answer.setVersion(4, "v3.0.0")
	wantEntries("with another answer the next day", 2)
	answer.setVersion(3, "v2.0.0")
	wantEntries("with the audited answer again", 2)
	hub.clock.advance(incompatibleAuditInterval)
	wantEntries("with the audited answer still, after the day", 2)
}

// AC-1 (settled: at most one entry per machine in 24 hours): a compatible
// answer doesn't lift the limit. An agent that alternates between the two
// gets one entry a day, however often it is redialed.
func TestAlternatingAgentIsAuditedAtMostOnceADay(test *testing.T) {
	hub := startTestHub(test)
	machine := hub.leaveEnrolled(test)
	listener := &droppingListener{Listener: machine.listener}
	var calls atomic.Uint32
	machine.fake.protocolVersion = func(context.Context) (*agenthandshake.GetProtocolVersionResponse, error) {
		return &agenthandshake.GetProtocolVersionResponse{ProtocolMajor: 1 + calls.Add(1)%2, AgentVersion: "v0.3.0"}, nil
	}
	// The hub's first call after a compatible answer ends the connection, so
	// the hub redials.
	reportMethod := agentprotocol.Agent_GetConnectionReport_FullMethodName
	machine.fake.report = func() (*agentprotocol.GetConnectionReportResponse, error) {
		listener.dropConnections()
		return nil, status.Error(codes.Unavailable, "dropped")
	}
	serveFakeAgent(test, machine.fake, listener)
	wantEntriesAfterMore := func(when string, want int) {
		test.Helper()
		compatibleBefore := machine.fake.callCount(reportMethod)
		hub.eventually(test, "the agent was compatible several times more", func() bool {
			return machine.fake.callCount(reportMethod) >= compatibleBefore+4
		})
		if entries := hub.incompatibleEntries(test); len(entries) != want {
			test.Fatalf("%s: %d incompatible agents audited, want %d", when, len(entries), want)
		}
	}
	wantEntriesAfterMore("on the first day", 1)
	hub.clock.advance(incompatibleAuditInterval - time.Second)
	wantEntriesAfterMore("a second before the day is over", 1)
	hub.clock.advance(time.Second)
	wantEntriesAfterMore("on the second day", 2)
}

// AC-1 (settled: at most one entry per machine in 24 hours): the limit is the
// machine's, not one spell of dialing's. It still holds when the hub stopped
// dialing, because the machine's token expired, and dials again for a new one.
func TestNewTokenDoesNotLiftTheLimitOnIncompatibleEntries(test *testing.T) {
	hub := startTestHub(test)
	machine := connectionsOfEveryKind["enrollment pending"](test, hub)
	var answer versionAnswer
	answer.answerOn(machine.fake)
	answer.setVersion(2, "v1.4.0")
	serveFakeAgent(test, machine.fake, machine.listener)
	hub.wantIncompatibleEntries(test, machine.fake, "with the first token", 1)

	hub.clock.advance(time.Hour)
	hub.eventually(test, "the hub stops dialing", func() bool {
		return hub.loggedFor(machine.id, "not dialing: the machine has no certificate and no usable token, or isn't registered")
	})
	answer.setVersion(3, "v2.0.0")
	hub.issueToken(test, machine.id)
	hub.wantIncompatibleEntries(test, machine.fake, "with a new token", 1)
	if !hub.loggedFor(machine.id, unauditedMessage) {
		test.Error("the answer after the new token wasn't logged as too early to be audited")
	}
}

// AC-1 (settled): a malformed version doesn't change the result. It is left
// out of the audit entry and the log, and one after another is the same
// answer.
func TestMalformedVersionIsLeftOutOfTheAuditEntry(test *testing.T) {
	hub := startTestHub(test)
	machine := hub.leaveEnrolled(test)
	malformedVersions := []string{
		reportSecret + "\n", " " + reportSecret, reportSecret + "\u202e", reportSecret + strings.Repeat("a", agentprotocol.MaximumReportStringBytes), "",
	}
	var answerIndex atomic.Int32
	machine.fake.protocolVersion = func(context.Context) (*agenthandshake.GetProtocolVersionResponse, error) {
		agentVersion := malformedVersions[int(answerIndex.Add(1)-1)%len(malformedVersions)]
		return &agenthandshake.GetProtocolVersionResponse{ProtocolMajor: 2, AgentVersion: agentVersion}, nil
	}
	serveFakeAgent(test, machine.fake, machine.listener)

	hub.eventually(test, "the hub had every malformed version", func() bool {
		return machine.fake.callCount(versionMethod) > len(malformedVersions)
	})
	hub.eventually(test, "the agent is incompatible", func() bool { return hub.state(test, machine.id) == machines.StateIncompatible })
	entries := hub.incompatibleEntries(test)
	if len(entries) != 1 {
		test.Fatalf("%d incompatible agents audited, want 1", len(entries))
	}
	if agentVersion, included := entries[0].Details["agentVersion"]; included || entries[0].Details["protocolMajor"] != float64(2) {
		test.Errorf("audit details %v (version %q), want major 2 and no version", entries[0].Details, agentVersion)
	}
	if strings.Contains(hub.logs.String(), reportSecret) || strings.Contains(hub.wholeAuditLog(test), reportSecret) {
		test.Error("a malformed version reached the log or the audit log")
	}

	// It doesn't make a compatible agent incompatible either.
	machine.fake.refusing.Store(true)
	other := hub.leaveEnrolled(test)
	other.fake.protocolVersion = func(context.Context) (*agenthandshake.GetProtocolVersionResponse, error) {
		return &agenthandshake.GetProtocolVersionResponse{ProtocolMajor: 1, AgentVersion: reportSecret + "\n"}, nil
	}
	serveFakeAgent(test, other.fake, other.listener)
	hub.eventually(test, "the agent with a malformed version is up", func() bool { return hub.state(test, other.id) == machines.StateUp })
}

// AC-1 (settled: how an answer is judged): a version handshake that ends in
// anything but an answer or Unimplemented is an attempt that failed. The
// machine is down, also when it was incompatible before; the code is logged,
// never the agent's text; nothing is audited, no other call is made, and the
// hub redials with the usual backoff.
func TestFailedVersionHandshakeIsAFailedAttempt(test *testing.T) {
	failWith := func(code codes.Code) func(context.Context, *droppingListener) (*agenthandshake.GetProtocolVersionResponse, error) {
		return func(context.Context, *droppingListener) (*agenthandshake.GetProtocolVersionResponse, error) {
			return nil, status.Error(code, reportSecret)
		}
	}
	cases := map[string]struct {
		answer   func(ctx context.Context, listener *droppingListener) (*agenthandshake.GetProtocolVersionResponse, error)
		timeout  time.Duration
		wantCode codes.Code
	}{
		"no answer in time": {
			answer: func(ctx context.Context, _ *droppingListener) (*agenthandshake.GetProtocolVersionResponse, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			},
			timeout: 200 * time.Millisecond, wantCode: codes.DeadlineExceeded,
		},
		"the connection drops": {
			answer: func(ctx context.Context, listener *droppingListener) (*agenthandshake.GetProtocolVersionResponse, error) {
				listener.dropConnections()
				<-ctx.Done()
				return nil, ctx.Err()
			},
			wantCode: codes.Unavailable,
		},
		"the agent fails it":     {answer: failWith(codes.Internal), wantCode: codes.Internal},
		"the agent refuses it":   {answer: failWith(codes.PermissionDenied), wantCode: codes.PermissionDenied},
		"the agent says aborted": {answer: failWith(codes.Aborted), wantCode: codes.Aborted},
		"an oversized answer": {
			answer: func(context.Context, *droppingListener) (*agenthandshake.GetProtocolVersionResponse, error) {
				return &agenthandshake.GetProtocolVersionResponse{
					ProtocolMajor: 2, AgentVersion: strings.Repeat("a", agentprotocol.MaximumMessageBytes+1),
				}, nil
			},
			wantCode: codes.ResourceExhausted,
		},
		// Protobuf refuses to decode it, so there is no answer to judge.
		"an answer that isn't valid UTF-8": {
			answer: func(context.Context, *droppingListener) (*agenthandshake.GetProtocolVersionResponse, error) {
				response := &agenthandshake.GetProtocolVersionResponse{ProtocolMajor: 2}
				response.ProtoReflect().SetUnknown(protowire.AppendString(protowire.AppendTag(nil, 2, protowire.BytesType), "\xff"))
				return response, nil
			},
			wantCode: codes.Internal,
		},
	}
	for name, failure := range cases {
		test.Run(name, func(test *testing.T) {
			hub := newTestHub(test)
			if failure.timeout != 0 {
				hub.dialer.versionCallTimeout = failure.timeout
			}
			hub.start(test)
			machine := hub.leaveEnrolled(test)
			listener := &droppingListener{Listener: machine.listener}
			var answer versionAnswer
			answer.answerOn(machine.fake)
			answer.setVersion(2, "v1.4.0")
			serveFakeAgent(test, machine.fake, listener)
			hub.eventually(test, "the agent is incompatible", func() bool { return hub.state(test, machine.id) == machines.StateIncompatible })

			answer.set(func(ctx context.Context) (*agenthandshake.GetProtocolVersionResponse, error) {
				return failure.answer(ctx, listener)
			})
			hub.eventually(test, "the version handshake failed several times, and the machine is down", func() bool {
				return hub.loggedTimes(machine.id, "the version handshake with the agent failed") >= 3 &&
					hub.dialer.Connections()[machine.id].Status == machines.ConnectionNone
			})
			if state := hub.state(test, machine.id); state != machines.StateDown {
				test.Errorf("state = %s, want down", state)
			}
			if !hub.loggedWith(machine.id, "the version handshake with the agent failed", fmt.Sprintf(`"code":%q`, failure.wantCode.String())) {
				test.Errorf("the failure wasn't logged with code %s; the end of the hub's log:\n%s", failure.wantCode, hub.logTail())
			}
			if strings.Contains(hub.logs.String(), reportSecret) {
				test.Error("the agent's status text reached the log")
			}
			if calls := machine.fake.callsBesides(versionMethod); calls != 0 {
				test.Errorf("%d other RPCs reached the agent, want none", calls)
			}
			if entries := hub.incompatibleEntries(test); len(entries) != 1 {
				test.Errorf("%d incompatible agents audited, want only the one before the failures", len(entries))
			}

			// A new token wakes the dialer, which starts the backoff over. By
			// now the waits are longer than its first, 1 second.
			waitsBefore := len(hub.waits.all())
			hub.issueToken(test, machine.id)
			const attempts = 5
			var waits []time.Duration
			hub.eventually(test, "the hub has redialed several times since the backoff started over", func() bool {
				waits = hub.waits.all()[waitsBefore:]
				for len(waits) > 0 && waits[0] > time.Second {
					waits = waits[1:]
				}
				return len(waits) >= attempts
			})
			wantBackoff(test, waits[:attempts])
		})
	}
}

// AC-1 (settled: it comes after the certificate bookkeeping): what the TLS
// handshake proved about the agent's certificate is recorded, whatever
// protocol the agent speaks: a first presentation, and a renewed certificate
// that becomes the current one.
func TestIncompatibleAgentsCertificateIsStillRecorded(test *testing.T) {
	test.Run("first presentation", func(test *testing.T) {
		hub := startTestHub(test)
		machine := hub.leaveEnrolled(test)
		// Stopped, so that no dial that read the record before the change
		// reaches the agent. In real use only the dialing itself changes it.
		hub.stopDialer()
		hub.execute(test, "UPDATE agent_certificates SET first_presented_at = NULL WHERE machine_id = ?", machine.id)
		hub.restart(test)
		machine.fake.withoutVersionHandshake = true
		serveFakeAgent(test, machine.fake, machine.listener)
		hub.eventually(test, "the agent is incompatible", func() bool { return hub.state(test, machine.id) == machines.StateIncompatible })
		if presentedAt := hub.firstPresentedAt(test, machine.id); !presentedAt.Valid {
			test.Error("the certificate's first presentation wasn't recorded")
		}
	})
	test.Run("renewed certificate", func(test *testing.T) {
		hub := startTestHub(test)
		machine := hub.leaveEnrolled(test)
		renewed := hub.issueFromCA(test, machine.id, newKey(test), nil)
		// Stopped for the change, as above.
		hub.stopDialer()
		hub.execute(test, `
			INSERT INTO agent_certificates (machine_id, role, certificate, fingerprint, serial, not_before, not_after, agent_ca_id)
			VALUES (?, 'pending', ?, '', '', 0, 0, ?)`, machine.id, renewed.Certificate[0], hub.agentCA.ID)
		hub.restart(test)
		machine.fake.present(renewed)
		machine.fake.withoutVersionHandshake = true
		serveFakeAgent(test, machine.fake, machine.listener)
		hub.eventually(test, "the agent is incompatible", func() bool { return hub.state(test, machine.id) == machines.StateIncompatible })
		if row, _ := hub.currentCertificate(test, machine.id); !bytes.Equal(row.certificate, renewed.Certificate[0]) {
			test.Error("the renewed certificate didn't become the machine's current one")
		}
	})
}

// AC-1 of m1/host-screens (settled): a new machine is never down between its
// enrollment and its first heartbeat, also not while the version handshake of
// its first connection takes its time. If that fails, the machine is down.
func TestNewMachineIsNotDownDuringItsFirstVersionHandshake(test *testing.T) {
	hub := newTestHub(test)
	hub.dialer.versionCallTimeout = 10 * testTimeout
	hub.start(test)
	listener, port := listenLoopback(test)
	issued := hub.register(test, loopbackAddress, port)
	fake, key := pendingFake(test, tokenBytes(test, issued.Token))
	// Enrolled, the agent presents its certificate on the hub's next
	// connection, which follows at once.
	var hasEnrolled atomic.Bool
	fake.onComplete = func() {
		row, _ := hub.currentCertificate(test, issued.MachineID)
		fake.present(&tls.Certificate{Certificate: [][]byte{row.certificate}, PrivateKey: key})
		hasEnrolled.Store(true)
	}
	answerHeld, failSignal := make(chan struct{}, 1), make(chan struct{})
	fake.protocolVersion = func(ctx context.Context) (*agenthandshake.GetProtocolVersionResponse, error) {
		if !hasEnrolled.Load() {
			return &agenthandshake.GetProtocolVersionResponse{ProtocolMajor: 1, AgentVersion: "v0.3.0"}, nil
		}
		select {
		case answerHeld <- struct{}{}:
		default:
		}
		select {
		case <-failSignal:
		case <-ctx.Done():
		}
		return nil, status.Error(codes.Internal, "refused by the test")
	}
	wantOnly := func(when string, wantHealth machines.Health, wantCode machines.ConditionCode) {
		test.Helper()
		listed := hub.listed(test, issued.MachineID)
		if listed.Health != wantHealth || len(listed.Conditions) != 1 || listed.Conditions[0].Code != wantCode {
			test.Errorf("%s: %s with %+v, want %s with only %s", when, listed.Health, listed.Conditions, wantHealth, wantCode)
		}
	}

	serveFakeAgent(test, fake, listener)
	select {
	case <-answerHeld:
	case <-time.After(testTimeout):
		test.Fatalf("the enrolled agent wasn't asked for its protocol version; the end of the hub's log:\n%s", hub.logTail())
	}
	if presentedAt := hub.firstPresentedAt(test, issued.MachineID); !presentedAt.Valid {
		test.Error("the certificate's first presentation wasn't recorded before the version handshake")
	}
	wantOnly("while the agent holds back its answer", machines.HealthInformational, machines.ConditionEnrolled)

	close(failSignal)
	hub.eventually(test, "the version handshake failed", func() bool {
		return hub.loggedFor(issued.MachineID, "the version handshake with the agent failed") &&
			hub.dialer.Connections()[issued.MachineID].Status == machines.ConnectionNone
	})
	wantOnly("after the version handshake failed", machines.HealthDown, machines.ConditionDown)
}

// AC-1 (settled): the audit entry is written before the machine shows
// incompatible. While another connection holds audit.db's write lock the
// entry can't be written, and the machine mustn't be incompatible yet.
func TestIncompatibleAgentIsAuditedBeforeItShows(test *testing.T) {
	hub := startTestHub(test)
	machine := hub.leaveEnrolled(test)
	hub.auditDatabase.SetMaxOpenConns(2)
	lockConnection, connectionError := hub.auditDatabase.Conn(context.Background())
	if connectionError != nil {
		test.Fatal(connectionError)
	}
	defer func() {
		if closeError := lockConnection.Close(); closeError != nil {
			test.Error(closeError)
		}
	}()
	if _, beginError := lockConnection.ExecContext(context.Background(), "BEGIN IMMEDIATE"); beginError != nil {
		test.Fatal(beginError)
	}
	// A connection back in the pool must not hold the lock.
	lockHeld := true
	releaseLock := func() {
		if !lockHeld {
			return
		}
		lockHeld = false
		if _, rollbackError := lockConnection.ExecContext(context.Background(), "ROLLBACK"); rollbackError != nil {
			test.Error(rollbackError)
		}
	}
	defer releaseLock()
	machine.fake.protocolVersion = func(context.Context) (*agenthandshake.GetProtocolVersionResponse, error) {
		return &agenthandshake.GetProtocolVersionResponse{ProtocolMajor: 2}, nil
	}
	serveFakeAgent(test, machine.fake, machine.listener)
	hub.eventually(test, "the hub had the answer", func() bool { return machine.fake.callCount(versionMethod) == 1 })
	// Well within audit.db's busy timeout, so the entry is still waiting for
	// the lock throughout.
	for deadline := time.Now().Add(300 * time.Millisecond); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if hub.dialer.Connections()[machine.id].Status == machines.ConnectionIncompatible {
			test.Fatal("the machine shows incompatible before its audit entry is written")
		}
	}
	releaseLock()
	hub.eventually(test, "the machine is incompatible", func() bool { return hub.state(test, machine.id) == machines.StateIncompatible })
	if entries := hub.incompatibleEntries(test); len(entries) != 1 {
		test.Errorf("%d incompatible agents audited, want 1", len(entries))
	}
}

// AC-1: an entry that couldn't be written is written at a later attempt: the
// answer counts as audited only once it is.
func TestIncompatibleAgentIsAuditedOnceTheAuditLogWorks(test *testing.T) {
	hub := startTestHub(test)
	machine := hub.leaveEnrolled(test)
	hub.executeOnAudit(test, `
		CREATE TRIGGER refuse_incompatible BEFORE INSERT ON audit_entries WHEN NEW.action = 'machine.agent_incompatible'
		BEGIN SELECT RAISE(ABORT, 'refused by the test'); END`)
	machine.fake.withoutVersionHandshake = true
	serveFakeAgent(test, machine.fake, machine.listener)
	hub.eventually(test, "auditing failed, and the machine is incompatible all the same", func() bool {
		return hub.loggedTimes(machine.id, "auditing an incompatible agent failed") >= 2 && hub.state(test, machine.id) == machines.StateIncompatible
	})
	hub.executeOnAudit(test, "DROP TRIGGER refuse_incompatible")
	hub.eventually(test, "the incompatible agent is audited", func() bool { return len(hub.incompatibleEntries(test)) == 1 })
}
