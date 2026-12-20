package agents

import (
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"elohim/internal/hub/live"
	"elohim/internal/shared/agentprotocol"
)

// maximumPublishedAge is how old a sample may be to be published. An agent
// that was disconnected sends what it collected meanwhile, oldest first: that
// is for the pages' next refetch, and would only flood them.
const maximumPublishedAge = time.Minute

// samplePublisher publishes the samples that were stored just now and are new,
// so that the charts of an open page grow without a refetch. Make one with
// newSamplePublisher. It is safe for concurrent use.
type samplePublisher struct {
	channel live.Publisher

	mutex sync.Mutex // guards byMachine
	// byMachine has an entry for each machine that answered a heartbeat or had
	// a sample published since the hub started.
	byMachine map[string]publishedMachine
}

// publishedMachine is what is remembered of a machine to tell its new samples
// from others.
type publishedMachine struct {
	// clockOffsetMilliseconds is how far the machine's clock was ahead of the
	// hub's at its last heartbeat, 0 if that isn't known.
	clockOffsetMilliseconds int64
	// newestSampleTime is the time of the newest sample published, in Unix
	// milliseconds by the machine's clock; 0 before the first.
	newestSampleTime int64
}

func newSamplePublisher(channel live.Publisher) *samplePublisher {
	return &samplePublisher{channel: channel, byMachine: map[string]publishedMachine{}}
}

// setClockOffset records how far the machine's clock is ahead of the hub's, in
// milliseconds, or 0 if that isn't known. Call it before the machine's first
// samples are stored, and whenever it was measured again.
func (publisher *samplePublisher) setClockOffset(machineID string, offsetMilliseconds int64) {
	publisher.mutex.Lock()
	defer publisher.mutex.Unlock()
	machine := publisher.byMachine[machineID]
	machine.clockOffsetMilliseconds = offsetMilliseconds
	publisher.byMachine[machineID] = machine
}

// publish publishes what is new in stored, the samples of one batch of the
// machine that were stored just now: those no older than the newest one
// published before the batch, as all samples of a collection have one time, and
// taken in the last maximumPublishedAge by the machine's clock. now is the
// hub's clock.
//
// It never waits for a page. A failure is logged and nothing more: the samples
// are stored, so the next refetch has them.
func (publisher *samplePublisher) publish(machineID string, stored []*agentprotocol.MetricSample, now time.Time, logger *slog.Logger) {
	seriesNames, samplesBySeries := publisher.takeNew(machineID, stored, now)
	for _, series := range seriesNames {
		topic := live.Topic{Kind: live.MetricSamples, MachineID: machineID, Series: series}
		for eventSamples := range slices.Chunk(samplesBySeries[series], live.MaximumSamplesPerEvent) {
			if publishError := publisher.channel.Publish(topic, live.MetricSamplesData{Samples: eventSamples}); publishError != nil {
				logger.Error("publishing new metric samples failed; open pages show them when they refetch", "error", publishError)
				return
			}
		}
	}
}

// takeNew returns the samples of stored to publish, by the name of their
// series as topics have it, and those names in the order they appear in stored.
// They count as published from now on.
func (publisher *samplePublisher) takeNew(
	machineID string, stored []*agentprotocol.MetricSample, now time.Time,
) (seriesNames []string, samplesBySeries map[string][]live.MetricSample) {
	publisher.mutex.Lock()
	defer publisher.mutex.Unlock()
	machine := publisher.byMachine[machineID]
	oldestNewTime := max(
		machine.newestSampleTime,
		now.UnixMilli()+machine.clockOffsetMilliseconds-maximumPublishedAge.Milliseconds(),
	)
	samplesBySeries = map[string][]live.MetricSample{}
	for _, sample := range stored {
		sampleTime := sample.GetTimestampUnixMilliseconds()
		if sampleTime < oldestNewTime {
			continue
		}
		machine.newestSampleTime = max(machine.newestSampleTime, sampleTime)
		series := fmt.Sprintf("%s.%s", sample.GetNamespace(), sample.GetName())
		if _, hasSeries := samplesBySeries[series]; !hasSeries {
			seriesNames = append(seriesNames, series)
		}
		labels := sample.GetLabels()
		if labels == nil {
			labels = map[string]string{}
		}
		samplesBySeries[series] = append(samplesBySeries[series], live.MetricSample{Labels: labels, Time: sampleTime, Value: sample.GetValue()})
	}
	publisher.byMachine[machineID] = machine
	return seriesNames, samplesBySeries
}
