package agents

import (
	"context"
	"database/sql"
	"math"
	"testing"
	"time"

	"elohim/internal/hub/machines"
)

// Tests for spec m1/metrics-collection; AC numbers refer to it.

// AC-3: the offset is the agent's time minus the midpoint between the hub
// sending the heartbeat and receiving its answer, positive when the agent is
// ahead. A time of 0, below 0 or past the year 9999 is not measured; any
// other, however wrong, is, and no time an agent can send overflows.
func TestClockOffsetMilliseconds(test *testing.T) {
	sentAt := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	answeredAt := sentAt.Add(4 * time.Second)
	midpointMilliseconds := sentAt.UnixMilli() + 2000
	endOfYear9999 := time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli() - 1
	measured := func(offsetMilliseconds int64) sql.NullInt64 {
		return sql.NullInt64{Int64: offsetMilliseconds, Valid: true}
	}
	cases := map[string]struct {
		agentTimeMilliseconds int64
		want                  sql.NullInt64
	}{
		"exactly right":                {midpointMilliseconds, measured(0)},
		"ahead":                        {midpointMilliseconds + 45_000, measured(45_000)},
		"behind":                       {midpointMilliseconds - 1, measured(-1)},
		"just after 1970":              {1, measured(1 - midpointMilliseconds)},
		"the last moment of 9999":      {endOfYear9999, measured(endOfYear9999 - midpointMilliseconds)},
		"not sent":                     {0, sql.NullInt64{}},
		"before 1970":                  {-1, sql.NullInt64{}},
		"the year 10000":               {endOfYear9999 + 1, sql.NullInt64{}},
		"the largest possible":         {math.MaxInt64, sql.NullInt64{}},
		"the most negative possible":   {math.MinInt64, sql.NullInt64{}},
		"one over the most negative":   {math.MinInt64 + 1, sql.NullInt64{}},
		"one under the largest":        {math.MaxInt64 - 1, sql.NullInt64{}},
		"seconds, not milliseconds":    {sentAt.Unix(), measured(sentAt.Unix() - midpointMilliseconds)},
		"a Pi started without a clock": {60_000, measured(60_000 - midpointMilliseconds)},
	}
	for name, offsetCase := range cases {
		if got := clockOffsetMilliseconds(offsetCase.agentTimeMilliseconds, sentAt, answeredAt); got != offsetCase.want {
			test.Errorf("%s: offset %+v, want %+v", name, got, offsetCase.want)
		}
	}
}

// wantOffset waits until the machine is listed with exactly this clock
// offset and flag.
func (hub *testHub) wantOffset(test *testing.T, machineID string, wantMilliseconds int64, wantSkewed bool) {
	test.Helper()
	var listed machines.Machine
	for deadline := time.Now().Add(testTimeout); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		listed = hub.listed(test, machineID)
		offset := listed.ClockOffsetMilliseconds
		if offset != nil && *offset == wantMilliseconds && listed.ClockSkewed == wantSkewed {
			return
		}
	}
	test.Fatalf("listed with offset %v, skewed %v; want %d, %v; the end of the hub's log:\n%s",
		listed.ClockOffsetMilliseconds, listed.ClockSkewed, wantMilliseconds, wantSkewed, hub.logTail())
}

// AC-3: the hub measures the offset of the real agent's clock, an injected
// one, at every answered heartbeat, not smoothed, and lists it. More than 30
// seconds either way is flagged. A machine that goes down keeps its last
// offset and flag.
func TestHubMeasuresTheAgentsClockOffset(test *testing.T) {
	hub := startTestHub(test)
	listener, port := listenLoopback(test)
	issued := hub.register(test, loopbackAddress, port)
	if listed := hub.listed(test, issued.MachineID); listed.ClockOffsetMilliseconds != nil || listed.ClockSkewed {
		test.Errorf("before any heartbeat: offset %v, skewed %v, want neither", listed.ClockOffsetMilliseconds, listed.ClockSkewed)
	}
	agentClock := &testClock{current: hub.clock.now().Add(12 * time.Second)}
	stateDirectory := test.TempDir()
	enrollAgent(test, stateDirectory, hub.identity.Pin, issued.Token)
	running := serveAgentWith(test, stateDirectory, listener, testMachineDetails, agentClock.now)
	hub.wantOffset(test, issued.MachineID, 12_000, false)

	agentClock.advance(19 * time.Second)
	hub.heartbeats.tick(test)
	hub.wantOffset(test, issued.MachineID, 31_000, true)
	agentClock.advance(-71 * time.Second)
	hub.heartbeats.tick(test)
	hub.wantOffset(test, issued.MachineID, -40_000, true)

	lastSeen := hub.lastSeen(test, issued.MachineID)
	running.stop()
	hub.eventually(test, "the machine is down", func() bool { return hub.state(test, issued.MachineID) == machines.StateDown })
	hub.clock.advance(time.Hour)
	hub.wantOffset(test, issued.MachineID, -40_000, true)
	if lastSeenDown := hub.lastSeen(test, issued.MachineID); lastSeenDown == nil || !lastSeenDown.Equal(*lastSeen) {
		test.Errorf("last seen is %v once down, want it kept at %v", lastSeenDown, lastSeen)
	}
	hub.wantOnlySetupAuditEntries(test)
}

// AC-3: the hub takes its own time on both sides of the heartbeat and
// compares the agent's with the middle: an agent whose clock is exactly right
// and that reads it at the start of an 8-second round trip is measured 4
// seconds behind, not 8 and not 0.
func TestClockOffsetIsMeasuredFromTheMiddleOfTheRoundTrip(test *testing.T) {
	hub := startTestHub(test)
	enrolled := hub.enrollRealAgent(test)
	fake := hub.takeOver(test, enrolled)
	fake.heartbeat = func(context.Context) error {
		fake.timeMilliseconds.Store(hub.clock.now().UnixMilli())
		hub.clock.advance(8 * time.Second)
		return nil
	}
	listener, _ := listenOn(test, enrolled.port)
	serveFakeAgent(test, fake, listener)
	hub.wantOffset(test, enrolled.machineID, -4000, false)
}

// AC-3: an agent time that counts as not reported clears the offset, and the
// heartbeat still counts as answered: the machine is up and last seen moves.
func TestUnreportedAgentTimeClearsTheOffset(test *testing.T) {
	hub := startTestHub(test)
	enrolled := hub.enrollRealAgent(test)
	fake := hub.takeOver(test, enrolled)
	fake.heartbeat = func(context.Context) error { return nil }
	fake.timeMilliseconds.Store(1)
	listener, _ := listenOn(test, enrolled.port)
	serveFakeAgent(test, fake, listener)
	hub.wantOffset(test, enrolled.machineID, 1-hub.clock.now().UnixMilli(), true)

	for _, unreported := range []int64{0, -1, math.MinInt64, math.MaxInt64, maximumAgentTimeMilliseconds + 1} {
		fake.timeMilliseconds.Store(hub.clock.now().UnixMilli())
		hub.heartbeats.tick(test)
		hub.wantOffset(test, enrolled.machineID, 0, false)

		fake.timeMilliseconds.Store(unreported)
		hub.clock.advance(15 * time.Second)
		hub.heartbeats.tick(test)
		hub.eventually(test, "the answered heartbeat is recorded", func() bool {
			return hub.lastSeen(test, enrolled.machineID).Equal(hub.clock.now())
		})
		listed := hub.listed(test, enrolled.machineID)
		if listed.ClockOffsetMilliseconds != nil || listed.ClockSkewed || listed.State != machines.StateUp {
			test.Errorf("agent time %d: offset %v, skewed %v, state %s; want no offset and up",
				unreported, listed.ClockOffsetMilliseconds, listed.ClockSkewed, listed.State)
		}
	}
	if hub.loggedFor(enrolled.machineID, "a heartbeat was missed") {
		test.Error("a heartbeat with an unreported time was counted as missed")
	}
}
