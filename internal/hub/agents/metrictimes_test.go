package agents

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"elohim/internal/hub/history"
	"elohim/internal/hub/machines"
	"elohim/internal/shared/agentprotocol"
)

// Tests for spec m1/host-screens; AC numbers refer to it.

// AC-1: the dialer keeps when a batch last stored a sample: by the hub's
// clock, whatever the sample's own time. A batch that is rejected, or of which
// every sample is dropped, isn't one.
func TestDialerKeepsWhenASampleWasLastStored(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		store := &fakeMetricsStore{}
		startedAt := time.Now()
		storedAt := func(hub *streamingHub) time.Duration {
			times := hub.dialer.MetricTimes()[testMachineID]
			if times.SampleStoredAt.IsZero() {
				return 0
			}
			return times.SampleStoredAt.Sub(startedAt)
		}
		var hub streamingHub
		outcome := make(chan error, 1)
		check := func(want time.Duration) error {
			if got := storedAt(&hub); got != want {
				test.Errorf("a sample was last stored after %v, want %v", got, want)
			}
			return nil
		}
		readySignal := make(chan struct{})
		fake := &fakeAgent{streamMetrics: func(stream agentMetricStream) error {
			<-readySignal
			outcome <- func() error {
				send := func(number uint64, samples []*agentprotocol.MetricSample, want agentprotocol.BatchResult) error {
					time.Sleep(time.Minute)
					return exchange(stream, number, samples, want)
				}
				// Rejected.
				if sendError := errors.Join(send(1, nil, rejectedResult), check(0)); sendError != nil {
					return sendError
				}
				// Two of three stored, with an hour-old time of their own.
				store.drops = history.Drops{RepeatedCount: 1}
				if sendError := errors.Join(send(2, collectionAt(3, startedAt.Add(-time.Hour)), acceptedResult), check(2*time.Minute)); sendError != nil {
					return sendError
				}
				// Every one dropped, for one reason each.
				store.drops = history.Drops{TooOldCount: 1, TooFarAheadCount: 1, OverSeriesLimitCount: 1, RepeatedCount: 1, TooFrequentCount: 1}
				return errors.Join(send(3, collectionAt(5, time.Now()), acceptedResult), check(2*time.Minute))
			}()
			return untilHubEnds(stream)
		}}
		hub = startStreaming(test, fake, store)
		close(readySignal)
		if streamError := <-outcome; streamError != nil {
			test.Fatal(streamError)
		}
	})
}

// AC-1: the dialer keeps when the machine came up on the connection it holds,
// and not after that ended. With both times a machine that is up and stores
// nothing is critical after 2 minutes, until a sample arrives. It stays so
// for another 2 minutes after a restart of the hub.
func TestMachineWithoutMetricsIsCritical(test *testing.T) {
	hub := newTestHub(test)
	// The real store: the restart may cut off the sample's acknowledgement,
	// and the agent then sends it again, which only the real store drops as
	// repeated.
	hub.metricsStore, _ = hub.openMetricsStore(test, hub.clock.now)
	hub.replaceDialer(test)
	hub.start(test)
	listener, port := listenLoopback(test)
	issued := hub.register(test, loopbackAddress, port)
	machineID := issued.MachineID
	stateDirectory := test.TempDir()
	enrollAgent(test, stateDirectory, hub.identity.Pin, issued.Token)
	// On the hub's clock, so that its offset is none of the conditions.
	running := serveAgentWith(test, stateDirectory, listener, testMachineDetails, hub.clock.now)
	isUp := func() bool { return hub.state(test, machineID) == machines.StateUp }
	hub.eventually(test, "the machine is up", isUp)
	upSince := hub.clock.now()
	checkTimes := func(when string, wantUpSince, wantStoredAt time.Time) {
		test.Helper()
		if times := hub.dialer.MetricTimes()[machineID]; !times.UpSince.Equal(wantUpSince) || !times.SampleStoredAt.Equal(wantStoredAt) {
			test.Errorf("%s: the times are %+v, want up since %v and stored at %v", when, times, wantUpSince, wantStoredAt)
		}
	}
	checkHealth := func(when string, want machines.Health, wantCodes ...machines.ConditionCode) {
		test.Helper()
		machine, getError := hub.registry.Get(context.Background(), machineID, "")
		if getError != nil {
			test.Fatal(getError)
		}
		isSame := machine.Health == want && len(machine.Conditions) == len(wantCodes)
		for codeIndex := 0; isSame && codeIndex < len(wantCodes); codeIndex++ {
			isSame = machine.Conditions[codeIndex].Code == wantCodes[codeIndex]
		}
		if !isSame {
			test.Errorf("%s: %s with %+v, want %s with %v", when, machine.Health, machine.Conditions, want, wantCodes)
		}
	}
	checkTimes("up", upSince, time.Time{})
	checkHealth("up", machines.HealthHealthy)

	hub.clock.advance(2 * time.Minute)
	checkHealth("after 2 minutes without metrics", machines.HealthCritical, machines.ConditionNoMetrics)
	storedAt := hub.clock.now()
	running.metrics.Add(collectionAt(1, storedAt))
	hub.eventually(test, "a sample is stored", func() bool { return !hub.dialer.MetricTimes()[machineID].SampleStoredAt.IsZero() })
	checkTimes("with a sample", upSince, storedAt)
	checkHealth("with a sample", machines.HealthHealthy)

	hub.restart(test)
	hub.eventually(test, "the machine is up again", isUp)
	checkTimes("up after a restart", storedAt, time.Time{})
	checkHealth("up after a restart", machines.HealthHealthy)
	hub.clock.advance(2 * time.Minute)
	checkHealth("2 minutes after a restart", machines.HealthCritical, machines.ConditionNoMetrics)

	running.stop()
	hub.eventually(test, "the machine is down", func() bool { return !isUp() })
	checkTimes("down", time.Time{}, time.Time{})
}
