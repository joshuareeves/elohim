package agents

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/machines"
	"elohim/internal/shared/agenthandshake"
	"elohim/internal/shared/agentprotocol"
)

// Tests for spec m1/host-screens, AC-2: the hub's connection follows a
// machine's address and port ("The address change (a2)").

const movedMessage = "the machine isn't at the dialed address any more"

// movedHostname is a name that moveToHostname has the hub resolve to
// loopback.
const movedHostname = "moved.example"

// move changes the machine's address and port, as the API does.
func (hub *testHub) move(test *testing.T, machineID, address string, port int) {
	test.Helper()
	change := machines.Change{Address: &address, Port: &port}
	if changeError := hub.registry.Change(context.Background(), machineID, change, testSourceIP); changeError != nil {
		test.Fatal(changeError)
	}
}

// resolveMovedHostname has the hub resolve movedHostname to loopback, so that an
// agent on a loopback port can be reached at two addresses.
func (hub *testHub) resolveMovedHostname() {
	hub.resolver.mutex.Lock()
	defer hub.resolver.mutex.Unlock()
	hub.resolver.resolve = func(string, int) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr(loopbackAddress)}, nil
	}
}

// moveDuringCall returns what a fake agent runs inside a call: the first time,
// it changes the machine's address to movedHostname, and returns once the hub
// has noticed, with the call still unanswered.
func (hub *testHub) moveDuringCall(test *testing.T, machineID string) func() {
	hub.resolveMovedHostname()
	var moveOnce sync.Once
	return func() {
		moveOnce.Do(func() {
			changeError := hub.registry.Change(context.Background(), machineID, machines.Change{Address: new(movedHostname)}, testSourceIP)
			if changeError != nil {
				test.Error(changeError)
				return
			}
			for deadline := time.Now().Add(testTimeout); !hub.loggedFor(machineID, movedMessage); time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					test.Error("the hub didn't notice the change")
					return
				}
			}
		})
	}
}

// serveCopy serves another fake agent on a free loopback port, which presents
// the same certificate as the machine's and answers heartbeats with heartbeat.
func serveCopy(test *testing.T, machine reachableMachine, heartbeat func(ctx context.Context) error) (*fakeAgent, *countingListener, int) {
	test.Helper()
	plainListener, port := listenLoopback(test)
	listener := &countingListener{Listener: plainListener}
	fake := &fakeAgent{presented: machine.fake.presented, heartbeat: heartbeat}
	serveFakeAgent(test, fake, listener)
	return fake, listener, port
}

// AC-2: with another address or port the hub drops its connection and dials the
// new one at once, without a wait. From the change on the machine is down,
// although the old agent answers still, until the agent at the new address
// has answered a heartbeat. The old connection is closed, and the host keeps
// its certificate, its last seen, its agent's report and its metric counts.
func TestHubFollowsANewAddressAtOnce(test *testing.T) {
	for name, isOtherPort := range map[string]bool{"another port": true, "another address": false} {
		test.Run(name, func(test *testing.T) {
			hub := startTestHub(test)
			machine := hub.leaveEnrolled(test)
			oldListener := &countingListener{Listener: machine.listener}
			// A batch without samples, which is rejected.
			machine.fake.streamMetrics = func(stream agentMetricStream) error {
				if sendError := sendBatch(stream, 1, nil); sendError != nil {
					return sendError
				}
				return untilHubEnds(stream)
			}
			serveFakeAgent(test, machine.fake, oldListener)
			releaseHeartbeat := make(chan struct{})
			newAgent, newListener, newPort := serveCopy(test, machine, func(ctx context.Context) error {
				select {
				case <-releaseHeartbeat:
				case <-ctx.Done():
				}
				return ctx.Err()
			})
			hub.eventually(test, "the machine is up at the old address", func() bool { return hub.state(test, machine.id) == machines.StateUp })
			hub.eventually(test, "a batch was rejected", func() bool { return len(hub.listed(test, machine.id).MetricCounts.RejectedBatches) > 0 })
			before := hub.listed(test, machine.id)
			checkKept := func(when string) {
				test.Helper()
				after := hub.listed(test, machine.id)
				if after.LastSeen == nil || !after.LastSeen.Equal(*before.LastSeen) {
					test.Errorf("%s: last seen is %v, want %v still", when, after.LastSeen, before.LastSeen)
				}
				if after.Agent == nil || *after.Agent != *before.Agent {
					test.Errorf("%s: the agent's report is %+v, want %+v still", when, after.Agent, before.Agent)
				}
				if !reflect.DeepEqual(after.MetricCounts, before.MetricCounts) {
					test.Errorf("%s: the metric counts are %+v, want %+v still", when, after.MetricCounts, before.MetricCounts)
				}
			}
			certificateBefore, _ := hub.currentCertificate(test, machine.id)
			hub.waits.isHeld.Store(true)
			waitsBefore, handshakesBefore := len(hub.waits.all()), machine.fake.handshakeCount()

			newAddress := loopbackAddress
			if !isOtherPort {
				hub.resolveMovedHostname()
				newAddress = movedHostname
			}
			hub.move(test, machine.id, newAddress, newPort)
			if state := hub.state(test, machine.id); state != machines.StateDown {
				test.Errorf("state = %s right after the change, want down", state)
			}
			checkKept("right after the change")
			hub.eventually(test, "the agent at the new address got a heartbeat", func() bool { return newAgent.callCount(heartbeatMethod) == 1 })
			if state := hub.state(test, machine.id); state != machines.StateDown {
				test.Errorf("state = %s before the new address has answered, want down", state)
			}
			checkKept("before the new address has answered")
			close(releaseHeartbeat)
			hub.eventually(test, "the machine is up at the new address", func() bool { return hub.state(test, machine.id) == machines.StateUp })

			hub.eventually(test, "the old connection is closed", func() bool { return oldListener.openConnections.Load() == 0 })
			if openCount := newListener.openConnections.Load(); openCount != 1 {
				test.Errorf("%d connections to the new address, want 1", openCount)
			}
			if waits := len(hub.waits.all()) - waitsBefore; waits != 0 {
				test.Errorf("the hub waited %d times before it dialed the new address, want never", waits)
			}
			if handshakes := machine.fake.handshakeCount(); handshakes != handshakesBefore {
				test.Errorf("the old address was dialed %d times after the change", handshakes-handshakesBefore)
			}
			if !hub.loggedWith(machine.id, "the machine is down", `"cause":"addressChanged"`) {
				test.Errorf("the connection didn't end as one whose address changed:\n%s", hub.logTail())
			}
			if certificate, _ := hub.currentCertificate(test, machine.id); certificate.fingerprint != certificateBefore.fingerprint {
				test.Error("the machine has another certificate")
			}
		})
	}
}

// AC-2: a call that the old address leaves unanswered doesn't hold the change
// up for the 10 seconds it has, and neither does the metric stream.
func TestUnansweredCallDoesNotDelayTheNewAddress(test *testing.T) {
	for name, arrange := range map[string]func(fake *fakeAgent, hold func(ctx context.Context) error){
		"version handshake": func(fake *fakeAgent, hold func(ctx context.Context) error) {
			fake.protocolVersion = func(ctx context.Context) (*agenthandshake.GetProtocolVersionResponse, error) { return nil, hold(ctx) }
		},
		"report": func(fake *fakeAgent, hold func(ctx context.Context) error) {
			fake.report = func() (*agentprotocol.GetConnectionReportResponse, error) {
				// The hub gives up on the call before this ends.
				holdContext, cancelHold := context.WithTimeout(context.Background(), testTimeout)
				defer cancelHold()
				return nil, hold(holdContext)
			}
		},
		"heartbeat": func(fake *fakeAgent, hold func(ctx context.Context) error) { fake.heartbeat = hold },
	} {
		test.Run(name, func(test *testing.T) {
			hub := startTestHub(test)
			machine := hub.leaveEnrolled(test)
			heldSignal, releaseSignal := make(chan struct{}, 1), make(chan struct{})
			arrange(machine.fake, func(ctx context.Context) error {
				heldSignal <- struct{}{}
				select {
				case <-ctx.Done():
				case <-releaseSignal:
				}
				return status.Error(codes.Unavailable, "not answered")
			})
			serveFakeAgent(test, machine.fake, machine.listener)
			awaitSignal(test, hub, "the agent holds the call", heldSignal)
			_, _, newPort := serveCopy(test, machine, (&heartbeatAnswers{}).answer)
			movedAt := time.Now()
			hub.move(test, machine.id, loopbackAddress, newPort)
			hub.eventually(test, "the machine is up at the new address", func() bool { return hub.state(test, machine.id) == machines.StateUp })
			if elapsed := time.Since(movedAt); elapsed >= heartbeatTimeout {
				test.Errorf("the machine was up at the new address after %v, want the call given up at once", elapsed)
			}
			close(releaseSignal)
		})
	}
}

// AC-2: the metric stream ends with the connection to the old address.
func TestMetricStreamEndsWithTheOldAddress(test *testing.T) {
	hub := startTestHub(test)
	machine := hub.leaveEnrolled(test)
	streamEndSignal := make(chan struct{})
	machine.fake.streamMetrics = func(stream agentMetricStream) error {
		defer close(streamEndSignal)
		<-stream.Context().Done()
		return stream.Context().Err()
	}
	serveFakeAgent(test, machine.fake, machine.listener)
	hub.eventually(test, "the agent's metrics are streamed", func() bool {
		return machine.fake.callCount(agentprotocol.Agent_StreamMetrics_FullMethodName) == 1
	})
	_, _, newPort := serveCopy(test, machine, (&heartbeatAnswers{}).answer)
	hub.move(test, machine.id, loopbackAddress, newPort)
	awaitSignal(test, hub, "the old address's metric stream has ended", streamEndSignal)
	hub.eventually(test, "the machine is up at the new address", func() bool { return hub.state(test, machine.id) == machines.StateUp })
}

// awaitSignal waits for signal, and fails the test if it doesn't come.
func awaitSignal(test *testing.T, hub *testHub, what string, signal <-chan struct{}) {
	test.Helper()
	select {
	case <-signal:
	case <-time.After(testTimeout):
		test.Fatalf("timed out waiting until %s; the end of the hub's log:\n%s", what, hub.logTail())
	}
}

// AC-2: a dial in progress is given up, not waited for, and the backoff starts
// over for the new address.
func TestDialInProgressIsGivenUp(test *testing.T) {
	hub := newTestHub(test)
	const failingLookups = 5
	lookups := 0
	lookupStartSignal := make(chan struct{})
	lookupEndSignal := make(chan struct{})
	// Only the machine's goroutine looks up.
	hub.dialer.lookupIP = func(ctx context.Context, _ string) ([]netip.Addr, error) {
		lookups++
		if lookups <= failingLookups {
			return nil, &net.DNSError{Err: "no such host", IsNotFound: true}
		}
		close(lookupStartSignal)
		<-ctx.Done()
		close(lookupEndSignal)
		return nil, ctx.Err()
	}
	hub.start(test)
	issued := hub.register(test, "old.example", 7475)
	awaitSignal(test, hub, "the hub is dialing again", lookupStartSignal)
	waitsBefore := hub.waits.all()
	if last := waitsBefore[len(waitsBefore)-1]; last <= initialBackoff {
		test.Fatalf("the last wait before the change was %v, want the backoff grown", last)
	}

	movedAt := time.Now()
	hub.move(test, issued.MachineID, loopbackAddress, closedPort(test))
	awaitSignal(test, hub, "the dial in progress has ended", lookupEndSignal)
	if elapsed := time.Since(movedAt); elapsed >= connectTimeout {
		test.Errorf("the dial in progress ended after %v, want it given up at once", elapsed)
	}
	hub.eventually(test, "the hub waits after dialing the new address", func() bool { return len(hub.waits.all()) > len(waitsBefore) })
	if firstWait := hub.waits.all()[len(waitsBefore)]; firstWait != initialBackoff {
		test.Errorf("the first wait at the new address is %v, want the backoff started over at %v", firstWait, initialBackoff)
	}
}

// findings is everything an attempt may store about a machine, as text to
// compare: its row but for the address, its certificates, how many audit entries
// and metric batches there are, and what was published of its samples and is
// remembered for that.
func (hub *testHub) findings(machineID string) (string, error) {
	var row string
	scanError := hub.mainDatabase.QueryRowContext(context.Background(), `
		SELECT json_array(last_seen_at, clock_offset_milliseconds, agent_version, agent_os, agent_protocol_major, token_used_at, token_rejected_at,
			update_id, update_ended_at, update_failure,
			(SELECT json_group_array(json_array(role, serial, first_presented_at)) FROM agent_certificates WHERE machine_id = machines.id))
		FROM machines WHERE id = ?`, machineID).Scan(&row)
	if scanError != nil {
		return "", scanError
	}
	records, readError := hub.auditLog.Read(context.Background(), 0, audit.MaxPageSize)
	if readError != nil {
		return "", readError
	}
	publisher := hub.dialer.samplePublisher
	publisher.mutex.Lock()
	published := publisher.byMachine[machineID]
	publisher.mutex.Unlock()
	return fmt.Sprintf("%s, %d audit entries, %d batches, %+v, %d published events, %+v", row, len(records),
		len(hub.metricsStore.(*fakeMetricsStore).recordedWrites()), hub.dialer.MetricCounts()[machineID],
		len(hub.livePublisher.recorded()), published), nil
}

// hookedListener runs onAccept for each connection before the agent gets it.
type hookedListener struct {
	net.Listener
	onAccept func()
}

func (listener *hookedListener) Accept() (net.Conn, error) {
	connection, acceptError := listener.Listener.Accept()
	if acceptError == nil {
		listener.onAccept()
	}
	return connection, acceptError
}

// silentMove is a change of a machine's port that no wake-up follows, made while
// the agent at the old one is about to let the hub find something out.
type silentMove struct {
	once    sync.Once
	hasRun  atomic.Bool
	newPort int
	// findings is what was stored at the change.
	findings string
}

// run makes the change, the first time it's called.
func (silentMove *silentMove) run(test *testing.T, hub *testHub, machineID string) {
	silentMove.once.Do(func() {
		_, updateError := hub.mainDatabase.ExecContext(context.Background(), "UPDATE machines SET port = ? WHERE id = ?", silentMove.newPort, machineID)
		if updateError != nil {
			test.Error(updateError)
			return
		}
		findings, readError := hub.findings(machineID)
		if readError != nil {
			test.Error(readError)
			return
		}
		silentMove.findings = findings
		silentMove.hasRun.Store(true)
	})
}

// AC-2: nothing that an attempt at the old address finds out once the change is
// committed is stored or shown, even before the hub's dialer has heard of the
// change. If its wake-up is lost, the first thing it finds out and may not store
// makes it look, so it still goes on to the new address.
func TestNothingFromTheOldAddressIsKept(test *testing.T) {
	answerMajor := func(protocolMajor uint32, move func()) func(context.Context) (*agenthandshake.GetProtocolVersionResponse, error) {
		return func(context.Context) (*agenthandshake.GetProtocolVersionResponse, error) {
			move()
			return &agenthandshake.GetProtocolVersionResponse{ProtocolMajor: protocolMajor, AgentVersion: "v9.9.9"}, nil
		}
	}
	startUpdate := func(test *testing.T, hub *testHub, machine reachableMachine) {
		hub.execute(test, "UPDATE machines SET update_id = 'update1', update_target_version = '9.9.9', update_requested_at = ? WHERE id = ?",
			hub.clock.now().UnixMilli(), machine.id)
	}
	for name, finding := range map[string]struct {
		// prepare, when it isn't nil, changes what is stored while the hub is
		// stopped.
		prepare func(test *testing.T, hub *testHub, machine reachableMachine)
		// arrange has the agent call move, and then let the hub find
		// something out. Without it the move comes right before the dial.
		arrange func(fake *fakeAgent, move func())
		// wantState is the machine's after the change; down if it's "".
		wantState machines.State
	}{
		"protocol version": {
			prepare: func(test *testing.T, hub *testHub, machine reachableMachine) {
				hub.execute(test, "UPDATE machines SET agent_protocol_major = NULL WHERE id = ?", machine.id)
			},
			arrange: func(fake *fakeAgent, move func()) { fake.protocolVersion = answerMajor(1, move) },
		},
		"incompatible version": {arrange: func(fake *fakeAgent, move func()) { fake.protocolVersion = answerMajor(2, move) }},
		"report": {arrange: func(fake *fakeAgent, move func()) {
			fake.report = func() (*agentprotocol.GetConnectionReportResponse, error) {
				move()
				return &agentprotocol.GetConnectionReportResponse{ConnectionReport: &agentprotocol.ConnectionReport{
					AgentVersion: "v9.9.9", Os: "linux", Architecture: "amd64", Hostname: "another-machine",
				}}, nil
			}
		}},
		"report that ends an update": {
			prepare: startUpdate,
			arrange: func(fake *fakeAgent, move func()) {
				fake.report = func() (*agentprotocol.GetConnectionReportResponse, error) {
					move()
					return &agentprotocol.GetConnectionReportResponse{ConnectionReport: &agentprotocol.ConnectionReport{
						AgentVersion: "v9.9.9", Os: "linux", Architecture: "amd64", Hostname: "test-machine",
					}}, nil
				}
			},
		},
		"heartbeat": {arrange: func(fake *fakeAgent, move func()) {
			// Far from the hub's clock, or its offset would be like none.
			fake.timeMilliseconds.Store(1)
			fake.heartbeat = func(context.Context) error {
				move()
				return nil
			}
		}},
		"heartbeat that ends an update": {
			prepare: startUpdate,
			arrange: func(fake *fakeAgent, move func()) {
				fake.updateStatus.Store(&agentprotocol.UpdateStatus{
					State: agentprotocol.UpdateState_UPDATE_STATE_FAILED, UpdateId: "update1", Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_INTERNAL_ERROR,
				})
				fake.heartbeat = func(context.Context) error {
					move()
					return nil
				}
			},
		},
		"metrics": {arrange: func(fake *fakeAgent, move func()) {
			fake.streamMetrics = func(stream agentMetricStream) error {
				move()
				// Late enough by the test's clock, which is ahead, to be published
				// if it counted.
				if sendError := sendBatch(stream, 1, collectionAt(1, time.Now().Add(time.Hour))); sendError != nil {
					return sendError
				}
				return untilHubEnds(stream)
			}
		}},
		"rejected metrics": {arrange: func(fake *fakeAgent, move func()) {
			fake.streamMetrics = func(stream agentMetricStream) error {
				move()
				if sendError := sendBatch(stream, 1, nil); sendError != nil {
					return sendError
				}
				return untilHubEnds(stream)
			}
		}},
		"first presentation": {
			prepare: func(test *testing.T, hub *testHub, machine reachableMachine) {
				hub.execute(test, "UPDATE agent_certificates SET first_presented_at = NULL WHERE machine_id = ?", machine.id)
			},
			wantState: machines.StateAwaitingEnrollment,
		},
		"renewed certificate": {prepare: func(test *testing.T, hub *testHub, machine reachableMachine) {
			key := newKey(test)
			renewedCertificate := hub.issueFromCA(test, machine.id, key, nil)
			hub.execute(test, `
				INSERT INTO agent_certificates (machine_id, role, certificate, fingerprint, serial, not_before, not_after, agent_ca_id)
				SELECT machine_id, 'pending', ?, 'renewed', 'renewed', not_before, not_after, agent_ca_id FROM agent_certificates WHERE machine_id = ?`,
				renewedCertificate.Certificate[0], machine.id)
			machine.fake.present(renewedCertificate)
		}},
		"rejected certificate": {prepare: func(test *testing.T, _ *testHub, machine reachableMachine) {
			machine.fake.present(selfSigned(test, newKey(test)))
		}},
	} {
		test.Run(name, func(test *testing.T) {
			hub := startTestHub(test)
			machine := hub.leaveEnrolled(test)
			hub.stopDialer()
			if finding.prepare != nil {
				finding.prepare(test, hub, machine)
			}
			// Nothing there ever completes a handshake. It listens until the test
			// ends, so that no agent of another test process gets the port and
			// answers the hub's next dials.
			newListener, newPort := listenLoopback(test)
			move := &silentMove{newPort: newPort}
			dialedSignal := make(chan struct{})
			signalDialed := sync.OnceFunc(func() { close(dialedSignal) })
			var accepting sync.WaitGroup
			accepting.Go(func() {
				for {
					connection, acceptError := newListener.Accept()
					if acceptError != nil {
						return // the test has ended
					}
					if closeError := connection.Close(); closeError != nil {
						test.Error(closeError)
					}
					// Before the move it isn't this hub, but another test
					// process's, dialing a port that was once its own agent's.
					if move.hasRun.Load() {
						signalDialed()
					}
				}
			})
			test.Cleanup(func() {
				if closeError := newListener.Close(); closeError != nil {
					test.Error(closeError)
				}
				accepting.Wait()
			})

			runMove := func() { move.run(test, hub, machine.id) }
			if finding.arrange != nil {
				finding.arrange(machine.fake, runMove)
			} else {
				// When the restarted hub looks the address up. Not when the agent
				// accepts a connection: the stopped dialer's last one may still
				// wait there, and would make the move before the restart.
				hub.execute(test, "UPDATE machines SET address = 'old.example' WHERE id = ?", machine.id)
				hub.resolver.mutex.Lock()
				hub.resolver.resolve = func(string, int) ([]netip.Addr, error) {
					runMove()
					return []netip.Addr{netip.MustParseAddr(loopbackAddress)}, nil
				}
				hub.resolver.mutex.Unlock()
			}
			serveFakeAgent(test, machine.fake, machine.listener)
			hub.clock.advance(time.Minute)
			hub.restart(test)

			wantState := finding.wantState
			if wantState == "" {
				wantState = machines.StateDown
			}
			checkState := func() {
				if state := hub.state(test, machine.id); state != wantState {
					test.Errorf("state = %s after the change, want %s", state, wantState)
				}
			}
			hub.eventually(test, "the hub dials the new address", func() bool {
				if move.hasRun.Load() {
					checkState()
				}
				select {
				case <-dialedSignal:
					return true
				default:
					return test.Failed()
				}
			})
			checkState()
			findings, readError := hub.findings(machine.id)
			if readError != nil {
				test.Fatal(readError)
			}
			if findings != move.findings {
				test.Errorf("stored after the change:\n%s\nwant what was there at the change:\n%s", findings, move.findings)
			}
		})
	}
}

// AC-2: an enrollment that goes on when the machine gets another address is
// finished, so its token isn't lost: the agent, then reached at the new address,
// presents the certificate.
func TestEnrollmentIsFinishedBeforeTheMove(test *testing.T) {
	for name, movesAtCompletion := range map[string]bool{"while the agent is asked": false, "while the certificate is delivered": true} {
		test.Run(name, func(test *testing.T) {
			hub := startTestHub(test)
			listener, port := listenLoopback(test)
			issued := hub.register(test, loopbackAddress, port)
			fake, key := pendingFake(test, tokenBytes(test, issued.Token))
			fake.heartbeat = (&heartbeatAnswers{}).answer
			moveNow := hub.moveDuringCall(test, issued.MachineID)
			answerBegin := fake.begin
			fake.begin = func() (*agentprotocol.BeginEnrollmentResponse, error) {
				if !movesAtCompletion {
					moveNow()
				}
				return answerBegin()
			}
			fake.onComplete = func() {
				moveNow()
				row, hasCertificate := hub.currentCertificate(test, issued.MachineID)
				if !hasCertificate {
					test.Error("a certificate is delivered that isn't stored")
					return
				}
				fake.present(&tls.Certificate{Certificate: [][]byte{row.certificate}, PrivateKey: key})
			}
			serveFakeAgent(test, fake, listener)
			hub.eventually(test, "the machine is up at its new address", func() bool { return hub.state(test, issued.MachineID) == machines.StateUp })
			if deliveryCount := len(fake.deliveredCertificates()); deliveryCount != 1 || hub.resolver.lookupCount(movedHostname) == 0 {
				test.Errorf("%d certificates were delivered, want 1, and then the new address dialed", deliveryCount)
			}
			if usedAt, rejectedAt := hub.tokenTimes(test, issued.MachineID); !usedAt.Valid || rejectedAt.Valid {
				test.Errorf("the token was used at %v and rejected at %v, want it used once", usedAt, rejectedAt)
			}
		})
	}
}

// AC-2: no enrollment begins at the old address once the change is committed,
// even before the hub's dialer has heard of it, so the token is left for the
// agent at the new address.
func TestNoEnrollmentBeginsAtTheOldAddress(test *testing.T) {
	hub := startTestHub(test)
	machine := connectionsOfEveryKind["enrollment pending"](test, hub)
	move := &silentMove{newPort: closedPort(test)}
	runMove := func() { move.run(test, hub, machine.id) }
	machine.fake.protocolVersion = func(context.Context) (*agenthandshake.GetProtocolVersionResponse, error) {
		runMove()
		return &agenthandshake.GetProtocolVersionResponse{ProtocolMajor: 1, AgentVersion: "v0.3.0"}, nil
	}
	serveFakeAgent(test, machine.fake, machine.listener)
	hub.eventually(test, "the hub has dialed the new address", func() bool {
		return move.hasRun.Load() && hub.loggedFor(machine.id, "the agent wasn't reached")
	})
	if calls := machine.fake.callsBesides(versionMethod); calls != 0 {
		test.Errorf("%d RPCs besides the version handshake reached the old address, want none", calls)
	}
	if usedAt, rejectedAt := hub.tokenTimes(test, machine.id); usedAt.Valid || rejectedAt.Valid {
		test.Errorf("the token was used at %v and rejected at %v, want neither", usedAt, rejectedAt)
	}
}

// hookedHandler runs onRecord for each line that is logged.
type hookedHandler struct {
	slog.Handler
	onRecord func()
}

func (handler hookedHandler) Handle(ctx context.Context, record slog.Record) error {
	handler.onRecord()
	return handler.Handler.Handle(ctx, record)
}

// AC-2: an agent's protocol version counts for nothing, whichever it is, if the
// hub notices the change while it stores that, so that nothing else begins at
// the old address.
func TestVersionHandshakeEndsWithTheAttempt(test *testing.T) {
	for name, protocolMajor := range map[string]uint32{"spoken": 1, "not spoken": 2} {
		test.Run(name, func(test *testing.T) {
			hub := newTestHub(test)
			machine := storeMachine(test, hub.mainDatabase, testMachineID)
			connection := connectInBubble(test, &fakeAgent{
				protocolVersion: func(context.Context) (*agenthandshake.GetProtocolVersionResponse, error) {
					return &agenthandshake.GetProtocolVersionResponse{ProtocolMajor: protocolMajor, AgentVersion: "v0.3.0"}, nil
				},
			})
			// Storing the version fails, and the log line about it is the
			// moment at which the change is noticed.
			hub.execute(test, "ALTER TABLE machines RENAME TO hidden_machines")
			movedContext, cancelMoved := context.WithCancel(context.Background())
			defer cancelMoved()
			logger := slog.New(hookedHandler{Handler: slog.NewTextHandler(io.Discard, nil), onRecord: cancelMoved})

			memory := &machineMemory{incompatible: &incompatibleMemory{}}
			if isCompatible := hub.dialer.agreeOnProtocol(movedContext, connection, machine, &x509.Certificate{}, memory, logger); isCompatible {
				test.Error("the attempt goes on after the change was noticed")
			}
			if movedContext.Err() == nil {
				test.Fatal("the change wasn't noticed while the version was stored")
			}
			if connection := hub.dialer.Connections()[machine.id].Status; connection != machines.ConnectionNone {
				test.Errorf("the connection is %s, want nothing known of it", connection)
			}
		})
	}
}

// AC-2: no enrollment begins once the hub knows that the machine has another
// address, which would wait for it.
func TestNoEnrollmentBeginsOnceTheChangeIsNoticed(test *testing.T) {
	hub := newTestHub(test)
	machine := storeMachine(test, hub.mainDatabase, testMachineID)
	connection := connectInBubble(test, &fakeAgent{begin: func() (*agentprotocol.BeginEnrollmentResponse, error) {
		test.Error("an enrollment began")
		return nil, status.Error(codes.Unavailable, "no enrollment")
	}})
	movedContext, cancelMoved := context.WithCancel(context.Background())
	cancelMoved()
	result := hub.dialer.enroll(
		context.Background(), movedContext, agentprotocol.NewAgentClient(connection), machine, &x509.Certificate{}, &machineMemory{})
	if result != attemptFailed {
		test.Errorf("the enrollment ended with %d, want attemptFailed", result)
	}
}

// AC-2: an agent at the old address whose enrollment is refused after the change
// doesn't cost the machine its token, which the agent at the new address enrolls
// with. The refusal is audited with the address it happened at.
func TestRefusalAtTheOldAddressLeavesTheToken(test *testing.T) {
	hub := startTestHub(test)
	listener, port := listenLoopback(test)
	issued := hub.register(test, loopbackAddress, port)
	newListener, newPort := listenLoopback(test)
	stateDirectory := test.TempDir()
	enrollAgent(test, stateDirectory, hub.identity.Pin, issued.Token)
	serveAgent(test, stateDirectory, newListener)

	wrongAgent, _ := pendingFake(test, make([]byte, tokenSize))
	answerBegin := wrongAgent.begin
	var moveOnce sync.Once
	wrongAgent.begin = func() (*agentprotocol.BeginEnrollmentResponse, error) {
		moveOnce.Do(func() {
			changeError := hub.registry.Change(context.Background(), issued.MachineID, machines.Change{Port: &newPort}, testSourceIP)
			if changeError != nil {
				test.Error(changeError)
			}
		})
		return answerBegin()
	}
	serveFakeAgent(test, wrongAgent, listener)

	hub.eventually(test, "the machine is up at its new address", func() bool { return hub.state(test, issued.MachineID) == machines.StateUp })
	refusals := hub.auditRecords(test, "machine.enrollment_failed")
	if len(refusals) != 1 || refusals[0].Details["reason"] != string(refusalTokenWrong) || refusals[0].Details["port"] != float64(port) {
		test.Errorf("the refusals audited are %+v, want one, of a wrong token on port %d", refusals, port)
	}
}

// AC-2: a renewal that goes on when the machine gets another address is
// finished, on a normal connection and on one for renewal only, and the renewed
// certificate is then the one presented at the new address.
func TestRenewalIsFinishedBeforeTheMove(test *testing.T) {
	for name, testCase := range map[string]struct{ isExpired, movesAtCompletion bool }{
		"normal, beginning":        {false, false},
		"normal, completing":       {false, true},
		"renewal-only, beginning":  {true, false},
		"renewal-only, completing": {true, true},
	} {
		test.Run(name, func(test *testing.T) {
			hub := startPatientTestHub(test)
			enrolled := hub.enrollRealAgent(test)
			renewer := hub.takeOverRenewing(test, enrolled)
			moveNow := hub.moveDuringCall(test, enrolled.machineID)
			renewer.change(func(renewer *renewingAgent) {
				if testCase.movesAtCompletion {
					renewer.beforeComplete = moveNow
				} else {
					renewer.beforeBegin = moveNow
				}
			})
			oldRow, _ := hub.currentCertificate(test, enrolled.machineID)
			if testCase.isExpired {
				hub.eventually(test, "the machine is down", func() bool { return hub.state(test, enrolled.machineID) == machines.StateDown })
				hub.clock.advance(agentCertificateLifetime + time.Second)
			}
			waitsBefore := hub.certificateWaits.startedCount()
			renewer.serve(test, enrolled.port)
			if !testCase.isExpired {
				hub.awaitHeldConnection(test, enrolled.machineID, waitsBefore)
				hub.makeRenewalDue(test, enrolled.machineID)
			}
			hub.eventually(test, "the machine is up at its new address with the renewed certificate", func() bool {
				row, _ := hub.currentCertificate(test, enrolled.machineID)
				return row.fingerprint != oldRow.fingerprint && hub.state(test, enrolled.machineID) == machines.StateUp
			})
			if renewals := len(renewer.completeCalls()); renewals != 1 || hub.resolver.lookupCount(movedHostname) == 0 {
				test.Errorf("%d renewed certificates were delivered, want 1, and then the new address dialed", renewals)
			}
			if failures := hub.renewalFailures(test); len(failures) != 0 {
				test.Errorf("renewal failures %v are audited, want none", failures)
			}
		})
	}
}

// AC-2: while a renewal is finished the rest of the old address's connection has
// ended already: its metric stream, and the machine being up.
func TestOnlyTheRenewalOutlivesTheChange(test *testing.T) {
	hub := startPatientTestHub(test)
	enrolled, renewer := hub.enrollRenewingAgent(test)
	renewer.stop()
	hub.eventually(test, "the machine is down", func() bool { return hub.state(test, enrolled.machineID) == machines.StateDown })
	streamOpenSignal, streamEndSignal := make(chan struct{}), make(chan struct{})
	var streamOnce sync.Once
	renewer.fake.streamMetrics = func(stream agentMetricStream) error {
		streamOnce.Do(func() {
			close(streamOpenSignal)
			<-stream.Context().Done()
			close(streamEndSignal)
		})
		return status.Error(codes.Unimplemented, "no more streams")
	}
	heldSignal, releaseSignal := make(chan struct{}), make(chan struct{})
	renewer.change(func(renewer *renewingAgent) {
		renewer.beforeComplete = func() {
			close(heldSignal)
			<-releaseSignal
		}
	})
	waitsBefore := hub.certificateWaits.startedCount()
	renewer.serve(test, enrolled.port)
	release := sync.OnceFunc(func() { close(releaseSignal) })
	test.Cleanup(release)
	hub.awaitHeldConnection(test, enrolled.machineID, waitsBefore)
	awaitSignal(test, hub, "the agent's metrics are streamed", streamOpenSignal)
	hub.makeRenewalDue(test, enrolled.machineID)
	awaitSignal(test, hub, "the agent holds the renewal", heldSignal)

	hub.resolveMovedHostname()
	hub.move(test, enrolled.machineID, movedHostname, enrolled.port)
	awaitSignal(test, hub, "the metric stream has ended", streamEndSignal)
	if state := hub.state(test, enrolled.machineID); state != machines.StateDown {
		test.Errorf("state = %s while the renewal is finished, want down", state)
	}
	if lookups := hub.resolver.lookupCount(movedHostname); lookups != 0 {
		test.Errorf("the new address was dialed %d times before the renewal was finished", lookups)
	}
	release()
	hub.eventually(test, "the machine is up at the new address", func() bool { return hub.state(test, enrolled.machineID) == machines.StateUp })
}

// AC-2: a machine that returns to an address is down until that has answered
// again: what it last said before the change doesn't come back.
func TestReturnToAnAddressStartsAnew(test *testing.T) {
	hub := startTestHub(test)
	machine := hub.leaveEnrolled(test)
	acceptedCertificate := machine.fake.presented
	machine.fake.present(selfSigned(test, newKey(test)))
	var isHolding atomic.Bool
	releaseSignal := make(chan struct{})
	serveFakeAgent(test, machine.fake, &hookedListener{Listener: machine.listener, onAccept: func() {
		if isHolding.Load() {
			<-releaseSignal
		}
	}})
	release := sync.OnceFunc(func() { close(releaseSignal) })
	test.Cleanup(release)
	hub.wantRejections(test, machine, "at the first address", 1)

	// The second address takes the dial and then says nothing, so that nothing
	// is known of it either.
	silentListener, silentPort := listenLoopback(test)
	silentDialSignal := make(chan struct{})
	var accepting sync.WaitGroup
	accepting.Go(func() {
		connection, acceptError := silentListener.Accept()
		if acceptError != nil {
			return // the test has ended
		}
		close(silentDialSignal)
		<-releaseSignal
		if closeError := connection.Close(); closeError != nil {
			test.Error(closeError)
		}
	})
	test.Cleanup(func() {
		if closeError := silentListener.Close(); closeError != nil {
			test.Error(closeError)
		}
		release()
		accepting.Wait()
	})
	hub.move(test, machine.id, loopbackAddress, silentPort)
	awaitSignal(test, hub, "the second address is dialed", silentDialSignal)
	isHolding.Store(true)
	hub.move(test, machine.id, loopbackAddress, machine.port)
	if state := hub.state(test, machine.id); state != machines.StateDown {
		test.Errorf("state = %s back at the first address before it has answered, want down", state)
	}
	machine.fake.present(acceptedCertificate)
	release()
	hub.eventually(test, "the machine is up", func() bool { return hub.state(test, machine.id) == machines.StateUp })
}

// AC-2: a renewal-only connection that waits out the backoff of the last
// renewal is given up for the new address.
func TestWaitingRenewalDoesNotDelayTheNewAddress(test *testing.T) {
	hub := startTestHub(test)
	enrolled := hub.enrollRealAgent(test)
	renewer := hub.takeOverRenewing(test, enrolled)
	// It keeps presenting the expired certificate, so the next renewal waits.
	renewer.change(func(renewer *renewingAgent) { renewer.completion = completionAcknowledgesOnly })
	hub.eventually(test, "the machine is down", func() bool { return hub.state(test, enrolled.machineID) == machines.StateDown })
	hub.clock.advance(agentCertificateLifetime + time.Second)
	waitsBefore := hub.certificateWaits.startedCount()
	renewer.serve(test, enrolled.port)
	// The test's clock stands still and so do the waits: this one never ends.
	hub.eventually(test, "a renewal-only connection waits", func() bool {
		return len(renewer.completeCalls()) == 1 && hub.certificateWaits.startedCount() > waitsBefore
	})
	hub.resolveMovedHostname()
	hub.move(test, enrolled.machineID, movedHostname, enrolled.port)
	hub.eventually(test, "the hub dials the new address", func() bool { return hub.resolver.lookupCount(movedHostname) > 0 })
	if renewals := len(renewer.completeCalls()); renewals != 1 {
		test.Errorf("%d renewals, want the second to wait still", renewals)
	}
}

// AC-2: no renewal begins once the hub knows that the machine has another
// address, whichever of the two it looks at first.
func TestNoRenewalBeginsAtTheOldAddress(test *testing.T) {
	hub := newTestHub(test)
	machine := storeMachine(test, hub.mainDatabase, testMachineID)
	fake := &fakeAgent{beginRenewal: func() (*agentprotocol.BeginRenewalResponse, error) {
		test.Error("a renewal began")
		return nil, status.Error(codes.Unavailable, "no renewal")
	}}
	connection := connectInBubble(test, fake)
	expiredCertificate := &x509.Certificate{NotBefore: hub.clock.now().Add(-2 * time.Hour), NotAfter: hub.clock.now().Add(-time.Hour)}
	dueCertificate := &x509.Certificate{NotBefore: hub.clock.now().Add(-2 * time.Hour), NotAfter: hub.clock.now().Add(time.Minute)}
	movedContext, cancelMoved := context.WithCancel(context.Background())
	cancelMoved()

	client := agentprotocol.NewAgentClient(connection)
	cause := hub.dialer.actOnCertificate(context.Background(), movedContext, client, machine, dueCertificate, &renewalMemory{}, hub.dialer.logger)
	if cause != downAddressChanged {
		test.Errorf("the connection goes on or ends with cause %q, want %q", cause, downAddressChanged)
	}
	result := hub.dialer.renewExpired(context.Background(), movedContext, connection, machine, expiredCertificate, &renewalMemory{}, hub.dialer.logger)
	if result != attemptFailed {
		test.Errorf("the renewal-only connection ended with %d, want attemptFailed", result)
	}
}

// AC-2: the agent's answer to an update is waited for when the machine gets
// another address, and the update goes on there.
func TestUpdateGoesOnAtTheNewAddress(test *testing.T) {
	hub := startTestHub(test)
	var moveNow func()
	var agent *updatableAgent
	agent = hub.serveUpdatable(test, func(context.Context) (*agentprotocol.StartUpdateResponse, error) {
		moveNow()
		// Before it answers, as the real agent does: once the hub has the answer
		// it goes on at the new address, and judges the update by what the
		// agent says there.
		request := <-agent.requests
		agent.reportUpdate(agentprotocol.UpdateState_UPDATE_STATE_RUNNING, request.GetUpdateId(), 0)
		agent.setVersion("v" + testRelease)
		return &agentprotocol.StartUpdateResponse{}, nil
	})
	moveNow = hub.moveDuringCall(test, agent.id)
	updateID := hub.requestUpdate(test, agent.id, testUpdateOffer())
	hub.eventually(test, "the agent accepted the update", func() bool {
		return hub.loggedWith(agent.id, "the agent accepted the update", updateID)
	})
	hub.eventually(test, "the update has succeeded", func() bool { return len(hub.outcomes(test)) > 0 })
	if outcomes := hub.outcomes(test); outcomes[0].Action != "machine.update_succeeded" || hub.resolver.lookupCount(movedHostname) == 0 {
		test.Errorf("the update's outcome is %+v, want it succeeded at the new address", outcomes[0])
	}
}

// AC-2: the hub accepts only the machine's own agent at the new address too. A
// rejected certificate there is audited although the old address used up the
// day's entry, also if the machine moved while the hub didn't dial it, and from
// then on the limit holds again.
func TestRejectionAtTheNewAddressIsAudited(test *testing.T) {
	hub := startTestHub(test)
	machine := connectionsOfEveryKind["enrollment pending"](test, hub)
	// For another machine, so that it's rejected whether or not the hub
	// expects an enrollment.
	machine.fake.present(hub.issueFromCA(test, strings.Repeat("a", 26), newKey(test), nil))
	serveFakeAgent(test, machine.fake, machine.listener)
	hub.wantRejections(test, machine, "at the first address", 1)
	rejectingAt := func() reachableMachine {
		fake, _, port := serveCopy(test, machine, nil)
		return reachableMachine{id: machine.id, port: port, fake: fake}
	}
	checkPort := func(want int) {
		test.Helper()
		rejections := hub.rejectionsOf(test, machine.id)
		if got := rejections[len(rejections)-1].Details["port"]; got != float64(want) {
			test.Errorf("the last rejection was audited at port %v, want %d", got, want)
		}
	}

	second := rejectingAt()
	hub.move(test, machine.id, loopbackAddress, second.port)
	hub.wantRejections(test, second, "at the second address", 2)
	checkPort(second.port)
	second.fake.present(hub.issueFromCA(test, strings.Repeat("b", 26), newKey(test), nil))
	hub.wantRejections(test, second, "with another certificate at the second address", 2)

	hub.clock.advance(time.Hour)
	const stoppedMessage = "not dialing: the machine has no certificate and no usable token, or isn't registered"
	hub.eventually(test, "the hub stops dialing", func() bool { return hub.loggedFor(machine.id, stoppedMessage) })
	third := rejectingAt()
	stopsBefore := hub.loggedTimes(machine.id, stoppedMessage)
	hub.move(test, machine.id, loopbackAddress, third.port)
	hub.eventually(test, "the hub has looked at the machine", func() bool { return hub.loggedTimes(machine.id, stoppedMessage) > stopsBefore })
	if handshakes := third.fake.handshakeCount(); handshakes != 0 {
		test.Errorf("a machine with no usable token was dialed %d times", handshakes)
	}
	hub.issueToken(test, machine.id)
	hub.wantRejections(test, third, "at the third address", 3)
	checkPort(third.port)
}

// AC-2: a wake-up for anything but another address leaves the connection as it
// is, and still ends the wait after it, as before there was a change of address.
func TestOtherWakeUpsLeaveTheConnection(test *testing.T) {
	hub := startTestHub(test)
	machine := hub.leaveEnrolled(test)
	listener := &droppingListener{Listener: machine.listener}
	serveFakeAgent(test, machine.fake, listener)
	isUp := func() bool { return hub.dialer.Connections()[machine.id].Status == machines.ConnectionUp }
	hub.eventually(test, "the machine is up", isUp)
	handshakesBefore := machine.fake.handshakeCount()
	hub.waits.isHeld.Store(true)
	hub.issueToken(test, machine.id)
	for range 3 {
		hub.heartbeats.tick(test)
	}
	if handshakes := machine.fake.handshakeCount(); handshakes != handshakesBefore || !isUp() {
		test.Errorf("%d connections after a new token, want none and the machine up still", handshakes-handshakesBefore)
	}
	listener.dropConnections()
	hub.eventually(test, "the hub redials at once", func() bool { return machine.fake.handshakeCount() > handshakesBefore })
}

// AC-2: if the hub can't tell whether the address changed it ends the
// connection, and dials once it can read the record again. The log doesn't say
// that the address changed.
func TestUnreadableRecordEndsTheConnection(test *testing.T) {
	hub := startTestHub(test)
	enrolled := hub.enrollRealAgent(test)
	hub.execute(test, "ALTER TABLE machines RENAME TO hidden_machines")
	hub.dialer.Wake(enrolled.machineID)
	hub.eventually(test, "the connection has ended and the record is asked for again", func() bool {
		return hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionNone &&
			hub.loggedFor(enrolled.machineID, "reading the machine to dial failed")
	})
	if !hub.loggedWith(enrolled.machineID, "the machine is down", `"cause":"addressUnknown"`) || hub.loggedFor(enrolled.machineID, movedMessage) {
		test.Errorf("the connection didn't end as one whose address can't be read:\n%s", hub.logTail())
	}
	hub.execute(test, "ALTER TABLE hidden_machines RENAME TO machines")
	hub.eventually(test, "the machine is up again", func() bool { return hub.state(test, enrolled.machineID) == machines.StateUp })
}

// AC-2: however quickly changes and other wake-ups follow each other, the hub
// ends up connected to the last address and to no other, and no read ever shows
// the machine up at an address that didn't answer.
func TestChangesInQuickSuccessionEndAtTheLastAddress(test *testing.T) {
	const agentCount, changeCount = 3, 30
	hub := startTestHub(test)
	machine := hub.leaveEnrolled(test)
	serveFakeAgent(test, machine.fake, machine.listener)
	listeners := make([]*countingListener, 0, agentCount)
	ports := make([]int, 0, agentCount)
	for range agentCount {
		_, listener, port := serveCopy(test, machine, (&heartbeatAnswers{}).answer)
		listeners, ports = append(listeners, listener), append(ports, port)
	}
	silentPort := closedPort(test)

	var readers sync.WaitGroup
	stopReading := make(chan struct{})
	readers.Go(func() {
		for {
			select {
			case <-stopReading:
				return
			default:
			}
			listed, getError := hub.registry.Get(context.Background(), machine.id, "")
			if getError != nil {
				test.Error(getError)
				return
			}
			if listed.Port == silentPort && listed.State != machines.StateDown {
				test.Errorf("the machine is %s at an address nothing answers at", listed.State)
				return
			}
		}
	})
	endReading := sync.OnceFunc(func() {
		close(stopReading)
		readers.Wait()
	})
	test.Cleanup(endReading)
	for changeIndex := range changeCount {
		hub.move(test, machine.id, loopbackAddress, ports[changeIndex%agentCount])
		if changeIndex%4 == 0 {
			hub.dialer.Wake(machine.id)
		}
		if changeIndex%5 == 0 {
			hub.eventually(test, "the machine is up", func() bool { return hub.state(test, machine.id) == machines.StateUp })
		}
		if changeIndex%3 == 0 {
			hub.move(test, machine.id, loopbackAddress, silentPort)
		}
	}
	const lastAgent = 1
	hub.move(test, machine.id, loopbackAddress, ports[lastAgent])
	hub.eventually(test, "only the last address is connected, and the machine is up", func() bool {
		for listenerIndex, listener := range listeners {
			wantOpen := int32(0)
			if listenerIndex == lastAgent {
				wantOpen = 1
			}
			if listener.openConnections.Load() != wantOpen {
				return false
			}
		}
		return hub.state(test, machine.id) == machines.StateUp
	})
	endReading()
}
