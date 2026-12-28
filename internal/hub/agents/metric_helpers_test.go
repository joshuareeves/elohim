package agents

import (
	"context"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	"elohim/internal/hub/database"
	"elohim/internal/hub/history"
	"elohim/internal/hub/machines"
	"elohim/internal/shared/agenthandshake"
	"elohim/internal/shared/agentprotocol"
)

// Helpers for the tests of spec m1/metrics-store. Those of a single stream
// run in a synctest bubble, with the hub's clock and timers the bubble's: its
// time passes only once nothing else can happen, so waits take no real time
// and are exact.

const (
	acceptedResult = agentprotocol.BatchResult_BATCH_RESULT_ACCEPTED
	rejectedResult = agentprotocol.BatchResult_BATCH_RESULT_REJECTED
)

const testMachineID = "machine-1"

// agentMetricStream is the agent's side of a metric stream.
type agentMetricStream = grpc.BidiStreamingServer[agentprotocol.BatchAcknowledgement, agentprotocol.MetricBatch]

// metricsWrite is one batch a fakeMetricsStore was given.
type metricsWrite struct {
	machineID string
	samples   []*agentprotocol.MetricSample
}

// fakeMetricsStore is a MetricsStore that remembers what it was given. Set
// its fields before it is used. The dialer reads nothing, and the registry that
// tests list machines with finds nothing.
type fakeMetricsStore struct {
	history.MetricsStore
	// beforeWrite, when it isn't nil, runs first in every Write, which fails
	// with its error and then stores nothing.
	beforeWrite func(ctx context.Context) error
	// drops is what every Write says it dropped: as many samples, the first
	// of the batch.
	drops history.Drops

	mutex  sync.Mutex // guards writes
	writes []metricsWrite
}

func (store *fakeMetricsStore) Write(ctx context.Context, machineID string, samples []*agentprotocol.MetricSample) (
	[]*agentprotocol.MetricSample, history.Drops, error,
) {
	if store.beforeWrite != nil {
		if writeError := store.beforeWrite(ctx); writeError != nil {
			return nil, history.Drops{}, writeError
		}
	}
	store.mutex.Lock()
	defer store.mutex.Unlock()
	store.writes = append(store.writes, metricsWrite{machineID: machineID, samples: samples})
	return samples[min(store.drops.Count(), len(samples)):], store.drops, nil
}

func (*fakeMetricsStore) ReadLatest(context.Context, history.LatestQuery) ([]history.LatestSample, error) {
	return []history.LatestSample{}, nil
}

// recordedWrites returns the batches stored so far.
func (store *fakeMetricsStore) recordedWrites() []metricsWrite {
	store.mutex.Lock()
	defer store.mutex.Unlock()
	return append([]metricsWrite(nil), store.writes...)
}

// sampleCount returns how many samples were stored so far.
func (store *fakeMetricsStore) sampleCount() int {
	count := 0
	for _, write := range store.recordedWrites() {
		count += len(write.samples)
	}
	return count
}

// collectionAt returns one collection of seriesCount series, named and
// labeled as a core collector's are, taken at collectedAt.
func collectionAt(seriesCount int, collectedAt time.Time) []*agentprotocol.MetricSample {
	samples := make([]*agentprotocol.MetricSample, 0, seriesCount)
	for seriesIndex := range seriesCount {
		samples = append(samples, &agentprotocol.MetricSample{
			Namespace: "core", Name: "network_transmit_bytes_per_second",
			Labels:                    map[string]string{"interface": fmt.Sprintf("enp%ds0", seriesIndex)},
			TimestampUnixMilliseconds: collectedAt.UnixMilli(), Value: float64(seriesIndex) + 0.5,
		})
	}
	return samples
}

// sendBatch sends samples as batch number on stream.
func sendBatch(stream agentMetricStream, number uint64, samples []*agentprotocol.MetricSample) error {
	return stream.Send(&agentprotocol.MetricBatch{BatchNumber: number, Samples: samples})
}

// exchange sends samples as batch number and waits for the hub's answer,
// which must be for that batch and say want.
func exchange(stream agentMetricStream, number uint64, samples []*agentprotocol.MetricSample, want agentprotocol.BatchResult) error {
	if sendError := sendBatch(stream, number, samples); sendError != nil {
		return sendError
	}
	return receiveAnswer(stream, number, want)
}

// receiveAnswer waits for the hub's next answer, which must be for batch
// number and say want.
func receiveAnswer(stream agentMetricStream, number uint64, want agentprotocol.BatchResult) error {
	acknowledgement, receiveError := stream.Recv()
	if receiveError != nil {
		return fmt.Errorf("receiving the answer to batch %d: %w", number, receiveError)
	}
	if acknowledgement.GetBatchNumber() != number || acknowledgement.GetResult() != want {
		return fmt.Errorf("the hub answered %v, want batch %d to be %v", acknowledgement, number, want)
	}
	return nil
}

// untilHubEnds receives until the hub has closed its side of the stream or
// cancelled the call, and returns the error that says which.
func untilHubEnds(stream agentMetricStream) error {
	for {
		if _, receiveError := stream.Recv(); receiveError != nil {
			return receiveError
		}
	}
}

// newBubbleDialer returns a dialer that can do what a held connection needs
// without keys, on the bubble's clock and timers. It has no database until
// storeBubbleMachine gives it one.
func newBubbleDialer(store history.MetricsStore, logs *lockedBuffer) *Dialer {
	return &Dialer{
		now: time.Now, metricsStore: store, logger: slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		startHeartbeats: startTicker, heartbeatTimeout: heartbeatTimeout,
		startCertificateWait: time.NewTimer, startStreamWait: time.NewTimer,
		metricCounters: newMetricCounters(), samplePublisher: newSamplePublisher(&recordingPublisher{}), metricTimes: map[string]machines.MetricTimes{}, updateMailboxes: map[string]*updateMailbox{},
		startDescribeTicks: startTicker, startEventStreamWait: time.NewTimer, moduleSettings: &testModuleSettings{},
		livePublisher: &recordingPublisher{}, machineModules: map[string]*machineModules{},
	}
}

// storeBubbleMachine gives dialer an elohim.db with the machine testMachineID,
// and returns that machine as dialed.
func storeBubbleMachine(test *testing.T, dialer *Dialer) machineFacts {
	test.Helper()
	directory := test.TempDir()
	dialer.mainDatabase = openDatabase(test, filepath.Join(directory, "elohim.db"))
	migrateError := database.MigrateMain(context.Background(), dialer.mainDatabase, database.MainMigrations(), "v0.1.0",
		filepath.Join(directory, "snapshots"), slog.New(slog.DiscardHandler))
	if migrateError != nil {
		test.Fatal(migrateError)
	}
	return storeMachine(test, dialer.mainDatabase, testMachineID)
}

// storeMachine stores a machine with this ID, which is also its address, and
// returns it as dialed. Use it where no real agent is connected.
func storeMachine(test *testing.T, mainDatabase *sql.DB, machineID string) machineFacts {
	test.Helper()
	_, insertError := mainDatabase.ExecContext(context.Background(), `
		INSERT INTO machines (id, display_name, address, port, platform, chip_color, token_hash, token_expires_at)
		VALUES (?1, ?1, ?1, 7475, 'linux', 'aqua', x'00', 0)`, machineID)
	if insertError != nil {
		test.Fatal(insertError)
	}
	return machineFacts{id: machineID, address: machineID, port: 7475}
}

// connectInBubble serves fake in memory until the test ends, and returns a
// connection to it with the protocol's limits but without TLS.
func connectInBubble(test *testing.T, fake *fakeAgent) *grpc.ClientConn {
	test.Helper()
	listener := bufconn.Listen(1024 * 1024)
	// Stopping waits for the calls that still run: a bubble must not end
	// before its goroutines.
	server := grpc.NewServer(append(agentprotocol.AgentServerOptions(),
		grpc.MaxSendMsgSize(2*agentprotocol.MaximumMetricBatchBytes), grpc.WaitForHandlers(true))...)
	agentprotocol.RegisterAgentServer(server, fake)
	agenthandshake.RegisterVersionHandshakeServer(server, fake)
	serveOutcome := make(chan error, 1)
	go func() { serveOutcome <- server.Serve(listener) }()
	connection, dialError := grpc.NewClient("passthrough:///agent", append(agentprotocol.HubDialOptions(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }))...)
	if dialError != nil {
		test.Fatal(dialError)
	}
	test.Cleanup(func() {
		closeError := connection.Close()
		server.Stop()
		if failure := errors.Join(closeError, <-serveOutcome); failure != nil {
			test.Error(failure)
		}
	})
	return connection
}

// streamingHub is a dialer that keeps streaming one agent's metrics in a
// bubble.
type streamingHub struct {
	dialer *Dialer
	logs   *lockedBuffer
	// stop ends the streaming and returns once nothing of it runs.
	stop func()
}

// startStreaming has a hub stream fake's metrics into store until stop or
// the end of the test.
func startStreaming(test *testing.T, fake *fakeAgent, store history.MetricsStore) streamingHub {
	test.Helper()
	logs := &lockedBuffer{}
	dialer := newBubbleDialer(store, logs)
	machine := storeBubbleMachine(test, dialer)
	client := agentprotocol.NewAgentClient(connectInBubble(test, fake))
	streamContext, cancelStream := context.WithCancel(context.Background())
	memory := newMetricMemory()
	var streamer sync.WaitGroup
	streamer.Go(func() {
		dialer.keepStreamingMetrics(streamContext, client, machine, &memory, dialer.logger.With("machine", testMachineID))
	})
	stop := func() {
		cancelStream()
		streamer.Wait()
	}
	test.Cleanup(stop)
	return streamingHub{dialer: dialer, logs: logs, stop: stop}
}

// longLivedCertificate stands for an agent's certificate that comes due for
// nothing during a test.
func longLivedCertificate() *x509.Certificate {
	return &x509.Certificate{NotBefore: time.Now(), NotAfter: time.Now().Add(agentCertificateLifetime)}
}

// wantCounts checks that counts holds exactly these.
func wantCounts(
	test *testing.T, counts machines.MetricCounts, wantRejections map[machines.MetricRejectionReason]machines.MetricCount,
	wantDrops map[machines.MetricDropReason]machines.MetricCount,
) {
	test.Helper()
	if !maps.Equal(counts.RejectedBatches, wantRejections) {
		test.Errorf("rejected batches %v, want %v", counts.RejectedBatches, wantRejections)
	}
	if !maps.Equal(counts.DroppedSamples, wantDrops) {
		test.Errorf("dropped samples %v, want %v", counts.DroppedSamples, wantDrops)
	}
}
