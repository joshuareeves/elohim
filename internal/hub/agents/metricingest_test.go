package agents

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"elohim/internal/hub/history"
	"elohim/internal/hub/machines"
	"elohim/internal/hub/settings"
	"elohim/internal/shared/agentprotocol"
)

// Tests for spec m1/metrics-store; AC numbers refer to it. They run ingest as
// a part of the whole: the connections it runs beside, the store, and the
// real agent.

// openMetricsStore returns the real store, on the clock now, in a metrics.db
// of its own, and the path of that. It is closed when the test ends.
func (hub *testHub) openMetricsStore(test *testing.T, now func() time.Time) (store *history.SQLiteStore, path string) {
	test.Helper()
	path = filepath.Join(test.TempDir(), "metrics.db")
	store, openError := history.Open(context.Background(), history.Config{
		Path: path, IsFirstStart: true, Settings: settings.NewStore(hub.mainDatabase, hub.auditLog, settings.Addresses{}, make(chan struct{}, 1)),
		Now: now, Logger: hub.dialer.logger,
	})
	if openError != nil {
		test.Fatal(openError)
	}
	test.Cleanup(func() {
		if closeError := store.Close(); closeError != nil {
			test.Error(closeError)
		}
	})
	return store, path
}

// queryNumber returns the single number that query gives on pool.
func queryNumber(test *testing.T, pool *sql.DB, query string, arguments ...any) int {
	test.Helper()
	var number int
	if scanError := pool.QueryRowContext(context.Background(), query, arguments...).Scan(&number); scanError != nil {
		test.Fatal(scanError)
	}
	return number
}

// AC-2: the hub opens the metric stream once the machine is up, with the
// first answered heartbeat and not before, one per connection, and again on
// the next connection.
func TestMetricStreamOpensWhenTheMachineComesUp(test *testing.T) {
	hub := startTestHub(test)
	enrolled := hub.enrollRealAgent(test)
	answers := &heartbeatAnswers{}
	answers.failing.Store(true)
	var openStreamCount atomic.Int32
	fake := hub.takeOver(test, enrolled)
	fake.heartbeat = answers.answer
	fake.streamMetrics = func(stream agentMetricStream) error {
		openStreamCount.Add(1)
		defer openStreamCount.Add(-1)
		return untilHubEnds(stream)
	}
	plainListener, _ := listenOn(test, enrolled.port)
	listener := &droppingListener{Listener: plainListener}
	streamCount := func() int { return fake.callCount(agentprotocol.Agent_StreamMetrics_FullMethodName) }
	missedCount := func() int { return hub.loggedTimes(enrolled.machineID, "a heartbeat was missed") }

	missedCountBefore := missedCount()
	serveFakeAgent(test, fake, listener)
	hub.heartbeats.tick(test)
	hub.eventually(test, "the connection's first two heartbeats are missed", func() bool { return missedCount() == missedCountBefore+2 })
	if streamCount() != 0 {
		test.Error("the hub opened a metric stream before a heartbeat was answered")
	}
	answers.failing.Store(false)
	hub.heartbeats.tick(test)
	hub.eventually(test, "the metric stream is open", func() bool { return openStreamCount.Load() == 1 })
	for range 3 {
		hub.heartbeats.tick(test)
	}
	if streamCount() != 1 {
		test.Errorf("%d metric streams were opened on one connection, want 1", streamCount())
	}

	listener.dropConnections()
	hub.eventually(test, "the next connection has a metric stream", func() bool { return streamCount() == 2 && openStreamCount.Load() == 1 })
}

// AC-6 (settled: the rate is kept per machine), AC-3: a new connection gives
// an agent neither a fresh allowance nor a fresh log of its rejected batches.
// The hub's clock stands still, so what the first connection used up stays
// used up.
func TestNewConnectionKeepsTheRateAndTheRejectionLog(test *testing.T) {
	hub := startTestHub(test)
	enrolled := hub.enrollRealAgent(test)
	outcomes := make(chan error, 1)
	var streamCount atomic.Int32
	fake := hub.takeOver(test, enrolled)
	fake.heartbeat = func(context.Context) error { return nil }
	fake.streamMetrics = func(stream agentMetricStream) error {
		outcome := func() error {
			if streamCount.Add(1) == 1 {
				// A whole second's worth, and a batch to reject.
				if exchangeError := exchange(stream, 1, collectionAt(maximumSamplesPerSecond, hub.clock.now()), acceptedResult); exchangeError != nil {
					return exchangeError
				}
				return exchange(stream, 2, nil, rejectedResult)
			}
			sentAt := time.Now()
			if exchangeError := exchange(stream, 1, collectionAt(maximumSamplesPerSecond/4, hub.clock.now()), acceptedResult); exchangeError != nil {
				return exchangeError
			}
			if answeredAfter := time.Since(sentAt); answeredAfter < time.Second/4 {
				return fmt.Errorf("a quarter of a second's worth of samples was answered after %v", answeredAfter)
			}
			// The hub logs a batch before it handles the next one.
			if exchangeError := exchange(stream, 2, nil, rejectedResult); exchangeError != nil {
				return exchangeError
			}
			return exchange(stream, 3, nil, rejectedResult)
		}()
		select {
		case outcomes <- outcome:
		case <-stream.Context().Done():
		}
		return untilHubEnds(stream)
	}
	plainListener, _ := listenOn(test, enrolled.port)
	listener := &droppingListener{Listener: plainListener}
	serveFakeAgent(test, fake, listener)

	for range 2 {
		select {
		case outcome := <-outcomes:
			if outcome != nil {
				test.Fatal(outcome)
			}
		case <-time.After(testTimeout):
			test.Fatalf("the hub didn't answer every batch:\n%s", hub.logTail())
		}
		listener.dropConnections()
	}
	if lineCount := hub.loggedTimes(enrolled.machineID, "rejecting metric batches"); lineCount != 1 {
		test.Errorf("%d lines say that the rejections started, want 1:\n%s", lineCount, hub.logTail())
	}
}

// AC-2: samples belong to the machine whose certificate the connection
// presented. Two enrolled agents send the same series, each with a label
// naming the other's machine, and each is stored as its own.
func TestSamplesBelongToTheConnectionsMachine(test *testing.T) {
	hub := newTestHub(test)
	store := &fakeMetricsStore{}
	hub.metricsStore = store
	hub.replaceDialer(test)
	hub.start(test)
	first, second := hub.enrollRealAgent(test), hub.enrollRealAgent(test)
	claimedMachines := map[string]string{first.machineID: second.machineID, second.machineID: first.machineID}
	for _, sender := range []enrolledAgent{first, second} {
		sender.agent.metrics.Add([]*agentprotocol.MetricSample{{
			Namespace: "core", Name: "load_average", Labels: map[string]string{"machine_id": claimedMachines[sender.machineID]},
			TimestampUnixMilliseconds: time.Now().UnixMilli(), Value: 1,
		}})
	}
	hub.eventually(test, "both batches are stored", func() bool { return len(store.recordedWrites()) == 2 })
	storedClaims := map[string]string{}
	for _, write := range store.recordedWrites() {
		storedClaims[write.machineID] = write.samples[0].GetLabels()["machine_id"]
	}
	if !maps.Equal(storedClaims, claimedMachines) {
		test.Errorf("stored, by machine, the samples that name %v, want %v", storedClaims, claimedMachines)
	}
}

// AC-2 (settled: during a renewal the stream keeps running): a batch that
// arrives while the agent's certificate is being renewed is stored and
// answered before the renewal is done.
func TestMetricStreamRunsDuringARenewal(test *testing.T) {
	hub := newTestHub(test)
	store := &fakeMetricsStore{}
	hub.metricsStore = store
	hub.replaceDialer(test)
	hub.dialer.renewalCallTimeout = 10 * testTimeout
	hub.start(test)
	enrolled := hub.enrollRealAgent(test)
	hub.eventually(test, "the real agent's connection started its certificate wait", func() bool {
		return hub.certificateWaits.startedCount() > 0
	})
	renewer := hub.takeOverRenewing(test, enrolled)
	renewalSignal := make(chan struct{})
	answerOutcome := make(chan error, 1)
	var firstRenewal sync.Once
	renewer.change(func(agent *renewingAgent) {
		agent.beforeComplete = func() {
			firstRenewal.Do(func() {
				close(renewalSignal)
				select {
				case exchangeError := <-answerOutcome:
					if exchangeError != nil {
						test.Error(exchangeError)
					}
				case <-time.After(testTimeout):
					test.Error("a batch sent during the renewal wasn't answered")
				}
			})
		}
	})
	renewer.fake.streamMetrics = func(stream agentMetricStream) error {
		select {
		case <-renewalSignal:
			select {
			case answerOutcome <- exchange(stream, 1, collectionAt(1, hub.clock.now()), acceptedResult):
			default:
				// Another stream after the renewal: only the first is asked about.
			}
		case <-stream.Context().Done():
			return stream.Context().Err()
		}
		return untilHubEnds(stream)
	}
	waitsBefore := hub.certificateWaits.startedCount()
	renewer.serve(test, enrolled.port)
	hub.awaitHeldConnection(test, enrolled.machineID, waitsBefore)
	hub.makeRenewalDue(test, enrolled.machineID)
	hub.eventually(test, "the renewal is done", func() bool {
		return hub.loggedWith(enrolled.machineID, "the machine is down", `"cause":"renewed"`)
	})
}

// AC-2, AC-6 (settled: order in the hub): stopping the dialer while the store
// is busy ends the write, and the dialer is done with the connection only
// once the write has returned: after that the hub closes the store.
func TestStoppingTheDialerEndsItsWrites(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		hub := newTestHub(test)
		var activeWrites atomic.Int32
		dialer := hub.dialer
		dialer.startHeartbeats, dialer.startCertificateWait = startTicker, time.NewTimer
		dialer.metricsStore = &fakeMetricsStore{beforeWrite: func(ctx context.Context) error {
			activeWrites.Add(1)
			defer activeWrites.Add(-1)
			<-ctx.Done()
			time.Sleep(time.Second) // a write doesn't end at once
			return ctx.Err()
		}}
		machine := storeMachine(test, hub.mainDatabase, testMachineID)
		connection := connectInBubble(test, &fakeAgent{
			heartbeat: func(context.Context) error { return nil },
			streamMetrics: func(stream agentMetricStream) error {
				if sendError := sendBatch(stream, 1, collectionAt(1, time.Now())); sendError != nil {
					return sendError
				}
				return untilHubEnds(stream)
			},
		})
		runContext, stop := context.WithCancel(context.Background())
		defer stop()
		if !waitUntilReady(runContext, connection) {
			test.Fatal("no connection to the agent")
		}
		memory := machineMemory{metrics: newMetricMemory()}
		doneSignal := make(chan struct{})
		go func() {
			defer close(doneSignal)
			dialer.keepConnection(runContext, runContext, connection, machine, longLivedCertificate(), &memory, dialer.logger)
		}()
		synctest.Wait()
		if activeWrites.Load() != 1 {
			test.Error("the store isn't busy")
		}
		stop()
		<-doneSignal
		if activeWrites.Load() != 0 {
			test.Error("the dialer has stopped and still writes metrics")
		}
		if strings.Contains(hub.logs.String(), storeFailedMessage) {
			test.Errorf("the write that the stop ended is logged as a failure:\n%s", hub.logTail())
		}
	})
}

// heldMetricsStore is a store whose writes, while it is held, don't return
// once the batch is stored: not when the connection ends either, so the
// dialer can't connect again before the store is released.
type heldMetricsStore struct {
	history.MetricsStore
	mutex sync.Mutex // guards the fields below
	// releaseSignal is closed to release the store; nil while it isn't held.
	releaseSignal chan struct{}
	// activeCount is how many writes haven't returned.
	activeCount int
	// waitingCount is how many of them have stored their batch and wait.
	waitingCount int
}

func (store *heldMetricsStore) Write(ctx context.Context, machineID string, samples []*agentprotocol.MetricSample) (
	[]*agentprotocol.MetricSample, history.Drops, error,
) {
	store.mutex.Lock()
	store.activeCount++
	store.mutex.Unlock()
	stored, drops, writeError := store.MetricsStore.Write(ctx, machineID, samples)
	store.mutex.Lock()
	releaseSignal := store.releaseSignal
	if releaseSignal != nil {
		store.waitingCount++
	}
	store.mutex.Unlock()
	if releaseSignal != nil {
		<-releaseSignal
	}
	store.mutex.Lock()
	store.activeCount--
	store.mutex.Unlock()
	return stored, drops, writeError
}

// isIdle reports whether every write has returned.
func (store *heldMetricsStore) isIdle() bool {
	store.mutex.Lock()
	defer store.mutex.Unlock()
	return store.activeCount == 0
}

// hold has every write from now on wait after it has stored its batch. Call
// it while the store is idle: a write under way would wait too, and be taken
// for the next batch's.
func (store *heldMetricsStore) hold() {
	store.mutex.Lock()
	defer store.mutex.Unlock()
	store.releaseSignal = make(chan struct{})
	store.waitingCount = 0
}

// isWaiting reports whether a write has stored its batch and waits.
func (store *heldMetricsStore) isWaiting() bool {
	store.mutex.Lock()
	defer store.mutex.Unlock()
	return store.waitingCount > 0
}

// letGo has the writes that wait return, and holds no more of them.
func (store *heldMetricsStore) letGo() {
	store.mutex.Lock()
	releaseSignal := store.releaseSignal
	store.releaseSignal = nil
	store.mutex.Unlock()
	close(releaseSignal)
}

// AC-14, AC-2, AC-7: the real dialer, ingest and store against the real agent
// server and buffer over mTLS, on one injected clock. Samples reach the
// store; then the connection is cut, and later the certificate renewed, each
// time with one batch stored but not acknowledged, and with more collected
// while there is no connection. In the end every sample is stored once, in
// the raw tier and in both rollups. The batches that were sent twice are
// counted as repeated, and the machine is up.
func TestEverySampleIsStoredOnceAcrossACutAndARenewal(test *testing.T) {
	const seriesCount = 3
	hub := newTestHub(test)
	realStore, metricsPath := hub.openMetricsStore(test, hub.clock.now)
	store := &heldMetricsStore{MetricsStore: realStore}
	hub.metricsStore = store
	hub.replaceDialer(test)
	hub.start(test)
	metricsDatabase := openDatabase(test, metricsPath)

	plainListener, port := listenLoopback(test)
	listener := &droppingListener{Listener: plainListener}
	issued := hub.register(test, loopbackAddress, port)
	stateDirectory := test.TempDir()
	enrollAgent(test, stateDirectory, hub.identity.Pin, issued.Token)
	agent := serveAgentWith(test, stateDirectory, listener, testMachineDetails, hub.clock.now)

	collectedCount := 0
	collect := func() {
		agent.metrics.Add(collectionAt(seriesCount, hub.clock.now()))
		collectedCount++
		hub.clock.advance(15 * time.Second)
	}
	storedCount := func() int { return queryNumber(test, metricsDatabase, "SELECT COUNT(*) FROM samples") }
	// Samples can be read before the write that stored them has returned.
	allStored := func() bool { return storedCount() == collectedCount*seriesCount && store.isIdle() }
	repeatedCount := func() int {
		return int(hub.listed(test, issued.MachineID).MetricCounts.DroppedSamples[machines.DropRepeated].Count)
	}
	collect() // before the machine is enrolled
	collect()
	hub.eventually(test, "the first samples are stored", allStored)
	collect()
	hub.eventually(test, "a live sample is stored", allStored)

	store.hold()
	collect()
	hub.eventually(test, "a batch is stored and not acknowledged", store.isWaiting)
	collect() // sent, and neither stored nor acknowledged
	listener.dropConnections()
	hub.eventually(test, "the machine is down", func() bool {
		return hub.loggedWith(issued.MachineID, "the machine is down", `"cause":"connectionDropped"`)
	})
	for range 20 {
		collect()
	}
	store.letGo()
	// At least that one: an acknowledgement sent shortly before the cut may
	// not have reached the agent either.
	hub.eventually(test, "everything is stored after the cut, and the batch came twice", func() bool {
		return allStored() && repeatedCount() >= seriesCount
	})

	// Up to a minute before the renewal is due, so that the samples around
	// it aren't too old once it is.
	hub.eventually(test, "the connection waits for its certificate's renewal", func() bool {
		return hub.dialer.Connections()[issued.MachineID].Status == machines.ConnectionUp && hub.certificateWaits.startedCount() >= 2
	})
	row, _ := hub.currentCertificate(test, issued.MachineID)
	hub.clock.advance(time.UnixMilli(row.notBefore).Add(twoThirdsOfLifetime - time.Minute).Sub(hub.clock.now()))
	repeatedCountBefore := repeatedCount()
	store.hold()
	collect()
	hub.eventually(test, "a batch is stored and not acknowledged", store.isWaiting)
	collect()
	hub.makeRenewalDue(test, issued.MachineID)
	// The hub logs the renewal a moment before it cancels the stream. Until
	// then an acknowledgement would still arrive.
	hub.eventually(test, "the certificate is renewed and the agent's second stream has ended", func() bool {
		return hub.loggedWith(issued.MachineID, "the machine is down", `"cause":"renewed"`) &&
			strings.Count(agent.logs.String(), `"msg":"metric stream ended"`) == 2
	})
	for range 20 {
		collect()
	}
	store.letGo()
	hub.eventually(test, "everything is stored after the renewal, and another batch came twice", func() bool {
		return allStored() && repeatedCount() >= repeatedCountBefore+seriesCount
	})

	wantSampleCount := collectedCount * seriesCount
	for _, query := range []string{
		"SELECT COALESCE(SUM(count), 0) FROM one_minute_buckets", "SELECT COALESCE(SUM(count), 0) FROM ten_minute_buckets",
	} {
		if countedSamples := queryNumber(test, metricsDatabase, query); countedSamples != wantSampleCount {
			test.Errorf("%s: %d samples, want %d: each counted once", query, countedSamples, wantSampleCount)
		}
	}
	if foreignCount := queryNumber(test, metricsDatabase, "SELECT COUNT(*) FROM series WHERE machine_id <> ?", issued.MachineID); foreignCount != 0 {
		test.Errorf("%d series belong to another machine", foreignCount)
	}
	listed := hub.listed(test, issued.MachineID)
	if listed.State != machines.StateUp || len(listed.MetricCounts.RejectedBatches) != 0 || len(listed.MetricCounts.DroppedSamples) != 1 {
		test.Errorf("the machine is %s with counts %+v, want it up and nothing but repeats", listed.State, listed.MetricCounts)
	}
}

// heldMachine is a machine whose connection a bubble's dialer keeps.
type heldMachine struct {
	machineID string
	fake      *fakeAgent
}

// AC-6: while one machine floods the hub without waiting for answers, its
// batches are stored no faster than 25 a second, 2,000 samples or as good as,
// and it stays up. Another machine's live batches go to the same real store,
// and each is stored within 5 seconds.
func TestFloodingMachineHoldsUpNoOther(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		const floodSeconds = 46
		hub := newTestHub(test)
		store, metricsPath := hub.openMetricsStore(test, time.Now)
		dialer := hub.dialer
		dialer.now, dialer.startHeartbeats, dialer.metricsStore = time.Now, startTicker, store
		dialer.startCertificateWait, dialer.startStreamWait = time.NewTimer, time.NewTimer

		// Every batch is a second older than the one before, so all are new.
		// The first hold 80 samples; after that one will do, which counts for
		// as much and takes the test less time.
		var sentCount atomic.Uint64
		sampledAt := time.Now()
		largeBatchesLeft := 50
		floodingMachine := heldMachine{"flooding", &fakeAgent{streamMetrics: func(stream agentMetricStream) error {
			return floodStream(stream, func() []*agentprotocol.MetricSample {
				sampledAt = sampledAt.Add(-time.Second)
				if largeBatchesLeft == 0 {
					return collectionAt(1, sampledAt)
				}
				largeBatchesLeft--
				return collectionAt(80, sampledAt)
			}, &sentCount)
		}}}
		liveErrors := make(chan error, 1)
		liveMachine := heldMachine{"live", &fakeAgent{streamMetrics: func(stream agentMetricStream) error {
			liveErrors <- func() error {
				for number := uint64(1); number <= floodSeconds/15; number++ {
					time.Sleep(15 * time.Second)
					sentAt := time.Now()
					if exchangeError := exchange(stream, number, collectionAt(80, sentAt), acceptedResult); exchangeError != nil {
						return exchangeError
					}
					if storedAfter := time.Since(sentAt); storedAfter > 5*time.Second {
						return fmt.Errorf("live batch %d was stored after %v", number, storedAfter)
					}
				}
				return nil
			}()
			return untilHubEnds(stream)
		}}}

		// Not a deadline: the agents would see it too, and could end their
		// streams before the hub has.
		runContext, cancelRun := context.WithCancel(context.Background())
		defer cancelRun()
		var connections sync.WaitGroup
		for _, machine := range []heldMachine{floodingMachine, liveMachine} {
			machine.fake.heartbeat = func(context.Context) error { return nil }
			connection := connectInBubble(test, machine.fake)
			if !waitUntilReady(runContext, connection) {
				test.Fatalf("no connection to the %s machine", machine.machineID)
			}
			dialed := storeMachine(test, hub.mainDatabase, machine.machineID)
			memory := machineMemory{metrics: newMetricMemory()}
			connections.Go(func() {
				dialer.keepConnection(runContext, runContext, connection, dialed, longLivedCertificate(), &memory,
					dialer.logger.With("machine", machine.machineID))
			})
		}
		time.Sleep((floodSeconds - 1) * time.Second)
		if statuses := dialer.Connections(); statuses["flooding"].Status != machines.ConnectionUp || statuses["live"].Status != machines.ConnectionUp {
			test.Errorf("the machines are %v, want both up", statuses)
		}
		time.Sleep(time.Second)
		cancelRun()
		connections.Wait()
		select {
		case liveError := <-liveErrors:
			if liveError != nil {
				test.Error(liveError)
			}
		default:
			test.Error("the live batches weren't all stored")
		}
		if hub.loggedFor("flooding", endedMessage) || hub.loggedFor("flooding", "a heartbeat was missed") {
			test.Errorf("the flooding machine's connection was disturbed:\n%s", hub.logTail())
		}

		metricsDatabase := openDatabase(test, metricsPath)
		const storedQuery = "SELECT COUNT(DISTINCT time) FROM samples JOIN series ON series.id = series_id WHERE machine_id = ?"
		if storedCount := queryNumber(test, metricsDatabase, storedQuery, "flooding"); storedCount > 25*(floodSeconds+1) || storedCount < 25*(floodSeconds-1) {
			test.Errorf("%d batches of the flood are stored, want 25 for each of %d seconds", storedCount, floodSeconds)
		}
		if storedCount := queryNumber(test, metricsDatabase, storedQuery, "live"); storedCount != floodSeconds/15 {
			test.Errorf("%d live batches are stored, want %d", storedCount, floodSeconds/15)
		}
	})
}
