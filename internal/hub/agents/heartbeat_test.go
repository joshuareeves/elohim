package agents

import (
	"context"
	"crypto/tls"
	"maps"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"elohim/internal/hub/machines"
	"elohim/internal/shared/agentprotocol"
)

// heartbeatAnswers is how a fake agent answers heartbeats: it answers
// until the test makes it fail, and counts the heartbeats it got.
type heartbeatAnswers struct {
	failing atomic.Bool
	count   atomic.Int32
}

func (answers *heartbeatAnswers) answer(context.Context) error {
	answers.count.Add(1)
	if answers.failing.Load() {
		return status.Error(codes.Unavailable, reportSecret)
	}
	return nil
}

// takeOver stops the enrolled machine's real agent and returns a fake one
// that presents the machine's current certificate with its key, not yet
// serving: the hub accepts it as the machine's agent.
func (hub *testHub) takeOver(test *testing.T, enrolled enrolledAgent) *fakeAgent {
	test.Helper()
	state := enrolled.agent.loadState(test)
	enrolled.agent.stop()
	return &fakeAgent{presented: &tls.Certificate{Certificate: [][]byte{state.Certificate.Raw}, PrivateKey: state.PrivateKey}}
}

// loggedWith reports whether the hub logged message about the machine in a
// line that also holds fragment.
func (hub *testHub) loggedWith(machineID, message, fragment string) bool {
	for line := range strings.SplitSeq(hub.logs.String(), "\n") {
		if strings.Contains(line, `"msg":"`+message+`"`) && strings.Contains(line, machineID) && strings.Contains(line, fragment) {
			return true
		}
	}
	return false
}

// lastSeen returns the machine's last seen as the API lists it.
func (hub *testHub) lastSeen(test *testing.T, machineID string) *time.Time {
	test.Helper()
	return hub.listed(test, machineID).LastSeen
}

// AC-17: the hub sends a heartbeat right after connecting and then every
// 15 seconds. While the real agent answers, the machine is up, and each
// answer is recorded as its last seen by the hub's clock.
func TestMachineIsUpWhileHeartbeatsAreAnswered(test *testing.T) {
	hub := startTestHub(test)
	listener, port := listenLoopback(test)
	issued := hub.register(test, loopbackAddress, port)
	if lastSeen := hub.lastSeen(test, issued.MachineID); lastSeen != nil {
		test.Errorf("last seen before any connection is %v, want none", lastSeen)
	}
	stateDirectory := test.TempDir()
	enrollAgent(test, stateDirectory, hub.identity.Pin, issued.Token)
	serveAgent(test, stateDirectory, listener)

	// No tick was sent: the first heartbeat needs none.
	// The log line comes after the state changes: wait for both.
	hub.eventually(test, "the machine is up", func() bool { return hub.state(test, issued.MachineID) == machines.StateUp })
	hub.eventually(test, "coming up is logged", func() bool {
		return hub.loggedFor(issued.MachineID, "the machine is up: its agent answered a heartbeat")
	})
	connectedAt := hub.clock.now()
	if lastSeen := hub.lastSeen(test, issued.MachineID); lastSeen == nil || !lastSeen.Equal(connectedAt) {
		test.Errorf("last seen is %v, want %v, when the first heartbeat was answered", lastSeen, connectedAt)
	}

	for range 3 {
		hub.clock.advance(15 * time.Second)
		hub.heartbeats.tick(test)
		answeredAt := hub.clock.now()
		hub.eventually(test, "the heartbeat's answer is recorded as last seen", func() bool {
			lastSeen := hub.lastSeen(test, issued.MachineID)
			return lastSeen != nil && lastSeen.Equal(answeredAt)
		})
		if state := hub.state(test, issued.MachineID); state != machines.StateUp {
			test.Errorf("state = %s, want up", state)
		}
	}
	if lastSeen := hub.lastSeen(test, issued.MachineID); !lastSeen.Equal(connectedAt.Add(45 * time.Second)) {
		test.Errorf("last seen is %v, want 45 s after the connection", lastSeen)
	}
	intervals := hub.heartbeats.startedIntervals()
	if len(intervals) != 1 || intervals[0] != 15*time.Second {
		test.Errorf("heartbeat intervals %v, want one connection's, of 15 s", intervals)
	}
	if upLogCount := hub.loggedTimes(issued.MachineID, "the machine is up: its agent answered a heartbeat"); upLogCount != 1 {
		test.Errorf("coming up was logged %d times, want once", upLogCount)
	}
}

// AC-17: a machine is down after 3 consecutive missed heartbeats, not
// before, and an answered one starts the count over. The hub then closes
// the connection and reconnects by itself, with the backoff started over,
// and the machine is up again once a heartbeat is answered. Last seen stays
// at the last answer. Nothing is audited, and the agent's status text isn't
// logged.
func TestThreeMissedHeartbeatsInARowTakeTheMachineDown(test *testing.T) {
	hub := startTestHub(test)
	enrolled := hub.enrollRealAgent(test)
	answers := &heartbeatAnswers{}
	fake := hub.takeOver(test, enrolled)
	fake.heartbeat = answers.answer
	listener, _ := listenOn(test, enrolled.port)
	serveFakeAgent(test, fake, listener)
	isUp := func() bool { return hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionUp }
	hub.eventually(test, "the machine is up on the fake agent's connection", func() bool { return answers.count.Load() >= 1 && isUp() })
	firstConnectionHandshakes := fake.handshakeCount()

	missedCountBefore := hub.loggedTimes(enrolled.machineID, "a heartbeat was missed")
	miss := func(wantMissedCount int) {
		test.Helper()
		hub.heartbeats.tick(test)
		hub.eventually(test, "the missed heartbeat is counted", func() bool {
			return hub.loggedTimes(enrolled.machineID, "a heartbeat was missed") == missedCountBefore+wantMissedCount
		})
	}
	answers.failing.Store(true)
	miss(1)
	miss(2)
	if !isUp() || hub.state(test, enrolled.machineID) != machines.StateUp {
		test.Fatal("the machine is down after 2 missed heartbeats, want up")
	}

	// An answer starts the count over: two more misses change nothing.
	answers.failing.Store(false)
	hub.clock.advance(time.Minute)
	lastAnswerAt := hub.clock.now()
	hub.heartbeats.tick(test)
	hub.eventually(test, "the answered heartbeat is recorded", func() bool {
		lastSeen := hub.lastSeen(test, enrolled.machineID)
		return lastSeen != nil && lastSeen.Equal(lastAnswerAt)
	})
	answers.failing.Store(true)
	hub.clock.advance(time.Minute)
	miss(3)
	miss(4)
	if !isUp() || hub.state(test, enrolled.machineID) != machines.StateUp {
		test.Fatal("the machine is down after 2 misses, an answer and 2 misses, want up")
	}
	// The real agent's connection dropped; nothing since.
	if hub.loggedWith(enrolled.machineID, "the machine is down", `"cause":"heartbeatsMissed"`) {
		test.Fatal("the machine was logged down before 3 heartbeats in a row were missed")
	}
	if handshakes := fake.handshakeCount(); handshakes != firstConnectionHandshakes {
		test.Fatalf("the hub reconnected before the machine was down: %d handshakes", handshakes)
	}

	// The third miss in a row.
	waitsBefore := len(hub.waits.all())
	hub.heartbeats.tick(test)
	hub.eventually(test, "the machine is down", func() bool {
		return hub.loggedWith(enrolled.machineID, "the machine is down", `"cause":"heartbeatsMissed"`)
	})
	hub.eventually(test, "the hub closed the connection and dialed again", func() bool {
		return fake.handshakeCount() > firstConnectionHandshakes
	})
	if state := hub.state(test, enrolled.machineID); state != machines.StateDown {
		test.Errorf("state = %s, want down", state)
	}
	if lastSeen := hub.lastSeen(test, enrolled.machineID); lastSeen == nil || !lastSeen.Equal(lastAnswerAt) {
		test.Errorf("last seen is %v, want the last answer at %v", lastSeen, lastAnswerAt)
	}
	if redialWait := hub.waits.all()[waitsBefore]; redialWait > time.Second {
		test.Errorf("the hub waited %v to redial a machine that had been up, want the backoff started over", redialWait)
	}

	// The new connection's first heartbeat was missed too; the next is
	// answered.
	answers.failing.Store(false)
	hub.heartbeats.tick(test)
	hub.eventually(test, "the machine is up again", func() bool { return hub.state(test, enrolled.machineID) == machines.StateUp })

	hub.wantOnlySetupAuditEntries(test)
	if !hub.loggedWith(enrolled.machineID, "a heartbeat was missed", `"code":"Unavailable"`) {
		test.Error("a missed heartbeat wasn't logged with its gRPC code")
	}
	if strings.Contains(hub.logs.String(), reportSecret) {
		test.Errorf("the hub's log holds the agent's status text:\n%s", hub.logTail())
	}
}

// AC-17: a machine is down as soon as its connection drops, without
// waiting for heartbeats to be missed, and the hub reconnects by itself
// when the agent is back.
func TestDroppedConnectionTakesTheMachineDown(test *testing.T) {
	hub := startTestHub(test)
	enrolled := hub.enrollRealAgent(test)
	lastSeenBefore := hub.lastSeen(test, enrolled.machineID)

	enrolled.agent.stop()
	hub.eventually(test, "the machine is down", func() bool { return hub.state(test, enrolled.machineID) == machines.StateDown })
	hub.eventually(test, "going down is logged with its cause", func() bool {
		return hub.loggedWith(enrolled.machineID, "the machine is down", `"cause":"connectionDropped"`)
	})
	if lastSeen := hub.lastSeen(test, enrolled.machineID); lastSeen == nil || !lastSeen.Equal(*lastSeenBefore) {
		test.Errorf("last seen is %v after the drop, want it kept at %v", lastSeen, lastSeenBefore)
	}

	hub.clock.advance(time.Hour)
	listener, _ := listenOn(test, enrolled.port)
	serveAgent(test, enrolled.agent.stateDirectory, listener)
	hub.eventually(test, "the hub reconnected and the machine is up", func() bool {
		return hub.state(test, enrolled.machineID) == machines.StateUp
	})
	if lastSeen := hub.lastSeen(test, enrolled.machineID); lastSeen == nil || !lastSeen.Equal(hub.clock.now()) {
		test.Errorf("last seen is %v after reconnecting, want %v", lastSeen, hub.clock.now())
	}
}

// AC-17, AC-16 (settled: when the backoff resets): a connection on which
// no heartbeat was answered never makes the machine up, and counts as a
// failed attempt like one that answered and dropped too soon
// (TestAgentThatAnswersOnceAndDropsDoesNotResetTheBackoff): the hub closes it after 3 misses and waits longer before
// each redial, so an agent that only completes handshakes isn't dialed
// faster than one that can't be reached.
func TestConnectionThatAnswersNoHeartbeatIsAFailedAttempt(test *testing.T) {
	hub := startTestHub(test)
	enrolled := hub.enrollRealAgent(test)
	// Its Heartbeat answers Unimplemented.
	fake := hub.takeOver(test, enrolled)
	listener, _ := listenOn(test, enrolled.port)
	serveFakeAgent(test, fake, listener)

	const endedMessage = "the connection to the agent ended before a heartbeat was answered"
	const connections = 4
	redialWaits := make([]time.Duration, 0, connections)
	for connectionNumber := 1; connectionNumber <= connections; connectionNumber++ {
		hub.eventually(test, "the connection's first heartbeat was missed", func() bool {
			return fake.callCount(agentprotocol.Agent_Heartbeat_FullMethodName) == 3*(connectionNumber-1)+1
		})
		if connection := hub.dialer.Connections()[enrolled.machineID].Status; connection != machines.ConnectionEstablished {
			test.Errorf("connection %d is %q before its heartbeats ran out, want established", connectionNumber, connection)
		}
		if state := hub.state(test, enrolled.machineID); state != machines.StateDown {
			test.Errorf("state = %s on a connection with no answered heartbeat, want down", state)
		}
		waitsBefore := len(hub.waits.all())
		hub.heartbeats.tick(test)
		hub.heartbeats.tick(test)
		hub.eventually(test, "the hub closed the connection after 3 misses", func() bool {
			return hub.loggedTimes(enrolled.machineID, endedMessage) == connectionNumber && len(hub.waits.all()) > waitsBefore
		})
		redialWaits = append(redialWaits, hub.waits.all()[waitsBefore])
	}
	// The wait after the real agent's connection ended was the first, of
	// 1 s; every one since is longer, and they grow.
	for waitIndex, redialWait := range redialWaits {
		if redialWait <= time.Second {
			test.Errorf("redial waits %v: wait %d started the backoff over", redialWaits, waitIndex+1)
		}
		if waitIndex > 0 && redialWait < redialWaits[waitIndex-1] && redialWaits[waitIndex-1] < 48*time.Second {
			test.Errorf("redial waits %v: wait %d is shorter than the one before", redialWaits, waitIndex+1)
		}
	}
	if !hub.loggedWith(enrolled.machineID, endedMessage, `"cause":"heartbeatsMissed"`) {
		test.Error("the connection's end wasn't logged with its cause")
	}
	if hub.loggedTimes(enrolled.machineID, "the machine is up: its agent answered a heartbeat") != 1 {
		test.Error("the machine came up on a connection that answered no heartbeat")
	}
	if lastSeen := hub.lastSeen(test, enrolled.machineID); lastSeen == nil || !lastSeen.Equal(hub.clock.now()) {
		test.Errorf("last seen is %v, want the real agent's answer kept", lastSeen)
	}
}

// AC-17 (settled: each heartbeat has a timeout): a heartbeat the agent
// doesn't answer in time is a miss.
func TestHeartbeatThatIsNotAnsweredInTimeIsAMiss(test *testing.T) {
	hub := newTestHub(test)
	if hub.dialer.heartbeatTimeout != 10*time.Second {
		test.Errorf("the dialer's heartbeat timeout is %v, want 10 s", hub.dialer.heartbeatTimeout)
	}
	hub.dialer.heartbeatTimeout = 50 * time.Millisecond
	hub.start(test)
	enrolled := hub.enrollRealAgent(test)
	fake := hub.takeOver(test, enrolled)
	fake.heartbeat = func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}
	listener, _ := listenOn(test, enrolled.port)
	serveFakeAgent(test, fake, listener)

	hub.eventually(test, "the unanswered heartbeat is a miss", func() bool {
		return hub.loggedWith(enrolled.machineID, "a heartbeat was missed", `"code":"DeadlineExceeded"`)
	})
	if state := hub.state(test, enrolled.machineID); state != machines.StateDown {
		test.Errorf("state = %s, want down", state)
	}
}

// AC-17 (settled: last seen): failing to store an answered heartbeat is
// logged and isn't a miss: the machine stays up. The clock offset is written
// in the same update (AC-3 of m1/metrics-collection), so it isn't stored
// either, and stays the one measured at the listed last seen.
func TestFailedLastSeenWriteIsNotAMiss(test *testing.T) {
	hub := startTestHub(test)
	enrolled := hub.enrollRealAgent(test)
	lastSeenBefore := hub.lastSeen(test, enrolled.machineID)
	offsetBefore := hub.listed(test, enrolled.machineID).ClockOffsetMilliseconds
	hub.execute(test, `
		CREATE TRIGGER refuse_last_seen BEFORE UPDATE OF last_seen_at ON machines
		BEGIN SELECT RAISE(ABORT, 'refused by the test'); END`)

	const heartbeats = 5
	for heartbeat := 1; heartbeat <= heartbeats; heartbeat++ {
		hub.clock.advance(15 * time.Second)
		hub.heartbeats.tick(test)
		hub.eventually(test, "the failed write is logged", func() bool {
			return hub.loggedTimes(enrolled.machineID, "recording the answered heartbeat failed") == heartbeat
		})
	}
	if state := hub.state(test, enrolled.machineID); state != machines.StateUp {
		test.Errorf("state = %s after %d heartbeats whose last seen couldn't be stored, want up", state, heartbeats)
	}
	if hub.loggedFor(enrolled.machineID, "a heartbeat was missed") {
		test.Error("a failed write was counted as a missed heartbeat")
	}
	if lastSeen := hub.lastSeen(test, enrolled.machineID); lastSeen == nil || !lastSeen.Equal(*lastSeenBefore) {
		test.Errorf("last seen is %v, want %v still", lastSeen, lastSeenBefore)
	}
	// The test moved the hub's clock on and not the agent's, so a new offset
	// would differ.
	if offset := hub.listed(test, enrolled.machineID).ClockOffsetMilliseconds; offsetBefore == nil || offset == nil || *offset != *offsetBefore {
		test.Errorf("the clock offset is %v, want %v still", offset, offsetBefore)
	}
}

// AC-15, AC-17 (settled for the machine-list fix): the hub stores the
// agent's report and an answered heartbeat's last seen before it makes the
// machine up, so a listing, which takes the statuses before the rows, never
// shows the machine up without them. The fake agent takes elohim.db's write
// lock before it answers the call whose result is being checked: until the
// lock is released that result can't be stored, and the machine mustn't be
// up.
func TestMachineIsUpOnlyOnceItsReportAndLastSeenAreStored(test *testing.T) {
	cases := map[string]struct {
		takesLockInReport bool
		// clearStatement forgets what the real agent left of the result, so
		// only the fake agent's answer can store it.
		clearStatement string
	}{
		"the report":    {takesLockInReport: true, clearStatement: "UPDATE machines SET agent_version = NULL WHERE id = ?"},
		"the last seen": {takesLockInReport: false, clearStatement: "UPDATE machines SET last_seen_at = NULL WHERE id = ?"},
	}
	for name, lockCase := range cases {
		test.Run(name, func(test *testing.T) {
			hub := startTestHub(test)
			enrolled := hub.enrollRealAgent(test)
			fake := hub.takeOver(test, enrolled)
			hub.mainDatabase.SetMaxOpenConns(2)
			lockConnection, connectionError := hub.mainDatabase.Conn(context.Background())
			if connectionError != nil {
				test.Fatal(connectionError)
			}
			// Set once the fake agent has taken the lock, and cleared once
			// the test releases it: a connection back in the pool must not
			// hold it.
			lockHeld := false
			defer func() {
				if lockHeld {
					if _, rollbackError := lockConnection.ExecContext(context.Background(), "ROLLBACK"); rollbackError != nil {
						test.Error(rollbackError)
					}
				}
				if closeError := lockConnection.Close(); closeError != nil {
					test.Error(closeError)
				}
			}()
			lockTakenSignal := make(chan struct{})
			var takeLockOnce sync.Once
			takeLock := func() {
				takeLockOnce.Do(func() {
					defer close(lockTakenSignal)
					if _, clearError := lockConnection.ExecContext(context.Background(), lockCase.clearStatement, enrolled.machineID); clearError != nil {
						test.Error(clearError)
					}
					if _, beginError := lockConnection.ExecContext(context.Background(), "BEGIN IMMEDIATE"); beginError != nil {
						test.Error(beginError)
					}
				})
			}
			fake.report = func() (*agentprotocol.GetConnectionReportResponse, error) {
				if lockCase.takesLockInReport {
					takeLock()
				}
				return &agentprotocol.GetConnectionReportResponse{ConnectionReport: validReport()}, nil
			}
			fake.heartbeat = func(context.Context) error {
				if !lockCase.takesLockInReport {
					takeLock()
				}
				return nil
			}
			listener, _ := listenOn(test, enrolled.port)
			serveFakeAgent(test, fake, listener)

			select {
			case <-lockTakenSignal:
				lockHeld = true
			case <-time.After(testTimeout):
				test.Fatalf("the fake agent wasn't called; the end of the hub's log:\n%s", hub.logTail())
			}
			// Well within elohim.db's busy timeout, so the hub's write is
			// still waiting for the lock throughout.
			for deadline := time.Now().Add(300 * time.Millisecond); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
				if hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionUp {
					test.Fatalf("the machine is up before %s was stored", name)
				}
			}
			lockHeld = false
			if _, rollbackError := lockConnection.ExecContext(context.Background(), "ROLLBACK"); rollbackError != nil {
				test.Fatal(rollbackError)
			}
			hub.eventually(test, "the machine is up", func() bool {
				return hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionUp
			})
			if listed := hub.listed(test, enrolled.machineID); listed.LastSeen == nil || listed.Agent == nil {
				test.Errorf("the machine is up with last seen %v and report %+v, want both", listed.LastSeen, listed.Agent)
			}
		})
	}
}

// AC-17 (settled for the machine-list fix): the dialer's statuses are one
// snapshot, the caller's to keep: what the dialer sees afterwards doesn't
// change it, and a machine it doesn't dial isn't in it.
func TestConnectionsIsASnapshot(test *testing.T) {
	dialer := newTestHub(test).dialer
	first := machineFacts{id: "first", address: "first.example", port: 1}
	second := machineFacts{id: "second", address: "second.example", port: 2}
	third := machineFacts{id: "third", address: "third.example", port: 3}
	dialer.setConnection(first, machines.ConnectionUp)
	dialer.setConnection(second, machines.ConnectionCertificateRejected)
	snapshot := dialer.Connections()
	dialer.setConnection(first, machines.ConnectionNone)
	dialer.setConnection(second, machines.ConnectionUp)
	dialer.setConnection(third, machines.ConnectionEstablished)

	want := map[string]machines.Connection{
		"first":  {Status: machines.ConnectionUp, Address: "first.example", Port: 1},
		"second": {Status: machines.ConnectionCertificateRejected, Address: "second.example", Port: 2},
	}
	if !maps.Equal(snapshot, want) {
		test.Errorf("snapshot is %v after later changes, want %v", snapshot, want)
	}
	if laterSnapshot := dialer.Connections(); !maps.Equal(laterSnapshot, map[string]machines.Connection{
		"second": {Status: machines.ConnectionUp, Address: "second.example", Port: 2},
		"third":  {Status: machines.ConnectionEstablished, Address: "third.example", Port: 3},
	}) {
		test.Errorf("a later snapshot is %v, want second up and third established, and first not dialed", laterSnapshot)
	}
}

// AC-17: on shutdown a machine that is up isn't logged as down, and the
// dialer forgets its connection.
func TestStoppingTheHubIsNotTheMachineGoingDown(test *testing.T) {
	hub := newTestHub(test)
	stop := hub.start(test)
	enrolled := hub.enrollRealAgent(test)
	stop()
	if hub.loggedFor(enrolled.machineID, "the machine is down") {
		test.Error("stopping the hub logged the machine as down")
	}
	if connection := hub.dialer.Connections()[enrolled.machineID].Status; connection != machines.ConnectionNone {
		test.Errorf("connection after the stop = %q, want none", connection)
	}
}

// AC-17: outside tests the heartbeats' ticks come from a ticker of the
// interval asked for.
func TestStartTickerTicksAtTheInterval(test *testing.T) {
	const interval = 20 * time.Millisecond
	startedAt := time.Now()
	ticks, stop := startTicker(interval)
	defer stop()
	for range 2 {
		select {
		case <-ticks:
		case <-time.After(testTimeout):
			test.Fatal("the ticker didn't tick")
		}
	}
	if elapsedTime := time.Since(startedAt); elapsedTime < 2*interval {
		test.Errorf("two ticks came in %v, want at least %v", elapsedTime, 2*interval)
	}
}

// droppingListener hands the agent its connections and closes them all
// when the test says so: the agent drops off the network without its port
// closing.
type droppingListener struct {
	net.Listener
	mutex               sync.Mutex // guards acceptedConnections
	acceptedConnections []net.Conn
}

func (listener *droppingListener) Accept() (net.Conn, error) {
	connection, acceptError := listener.Listener.Accept()
	if acceptError != nil {
		return nil, acceptError
	}
	listener.mutex.Lock()
	listener.acceptedConnections = append(listener.acceptedConnections, connection)
	listener.mutex.Unlock()
	return connection, nil
}

func (listener *droppingListener) dropConnections() {
	listener.mutex.Lock()
	defer listener.mutex.Unlock()
	for _, connection := range listener.acceptedConnections {
		// The agent's side may have closed it already.
		_ = connection.Close()
	}
	listener.acceptedConnections = nil
}

// AC-16, AC-17 (settled in review of task e): the backoff starts over only
// after a connection that stayed up for at least one heartbeat interval
// after its first answered heartbeat. An agent that answers one heartbeat
// and drops is up for that moment and is still a failed attempt: the hub's
// waits keep doubling, so such an agent can't make it redial every second.
func TestAgentThatAnswersOnceAndDropsDoesNotResetTheBackoff(test *testing.T) {
	hub := startTestHub(test)
	enrolled := hub.enrollRealAgent(test)
	answers := &heartbeatAnswers{}
	fake := hub.takeOver(test, enrolled)
	fake.heartbeat = answers.answer
	plainListener, _ := listenOn(test, enrolled.port)
	listener := &droppingListener{Listener: plainListener}
	serveFakeAgent(test, fake, listener)

	// answerAndDrop waits for the next connection's first heartbeat to be
	// answered and the machine to have come up once for it, lets upDuration pass
	// on the hub's clock, drops the connection and returns how long the hub then
	// chose to wait. Once it's dropped the hub goes on to the next.
	connectionNumber := 0
	answerAndDrop := func(upDuration time.Duration) time.Duration {
		test.Helper()
		connectionNumber++
		hub.eventually(test, "the connection's heartbeat is answered and the machine is up", func() bool {
			// The first time was on the real agent's connection.
			return int(answers.count.Load()) == connectionNumber && hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionUp &&
				hub.loggedTimes(enrolled.machineID, "the machine is up: its agent answered a heartbeat") == connectionNumber+1
		})
		hub.clock.advance(upDuration)
		waitsBefore := len(hub.waits.all())
		listener.dropConnections()
		hub.eventually(test, "the hub noticed the drop and waits to redial", func() bool { return len(hub.waits.all()) > waitsBefore })
		return hub.waits.all()[waitsBefore]
	}

	const drops = 4
	redialWaits := make([]time.Duration, 0, drops)
	for range drops {
		redialWaits = append(redialWaits, answerAndDrop(0))
	}
	for waitIndex, redialWait := range redialWaits {
		if redialWait <= time.Second {
			test.Errorf("redial waits %v: wait %d started the backoff over", redialWaits, waitIndex+1)
		}
		// Each wait is at least 0.8 of its nominal value, which doubles.
		if waitIndex > 0 && redialWait < redialWaits[waitIndex-1] && redialWaits[waitIndex-1] < 48*time.Second {
			test.Errorf("redial waits %v: wait %d is shorter than the one before", redialWaits, waitIndex+1)
		}
	}

	// Just under one interval is still a failed attempt; one interval isn't.
	if redialWait := answerAndDrop(heartbeatInterval - time.Millisecond); redialWait <= time.Second {
		test.Errorf("after staying up just under 15 s the hub waited %v, want the backoff kept", redialWait)
	}
	if redialWait := answerAndDrop(heartbeatInterval); redialWait > time.Second {
		test.Errorf("after staying up 15 s the hub waited %v, want the backoff started over", redialWait)
	}
}
