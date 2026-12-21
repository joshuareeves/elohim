package modules

import (
	"fmt"
	"time"

	"elohim/internal/shared/agentprotocol"
	"elohim/sdk"
)

// emit is the emit function of running's event stream. It accepts an event
// only from the module's running instance, with a declared name, a summary
// within sdk.MaximumEventSummarySize and a token from the module's bucket,
// and drops and counts any other; those from an instance no longer running
// are dropped without a count. It never blocks.
func (host *Host) emit(module *module, running *instance, event sdk.Event) {
	now := host.now()
	host.mutex.Lock()
	if module.running != running {
		host.mutex.Unlock()
		return
	}
	_, isDeclared := running.contract.Events[event.Name]
	// The token last, so a dropped event doesn't use one.
	isAccepted := isDeclared && len(event.Summary) <= sdk.MaximumEventSummarySize && module.takeEventToken(now)
	droppedCount := 0
	if !isAccepted {
		droppedCount = 1
		module.droppedEvents++
	}
	lines := module.droppedEventLog.Record(droppedCount, now)
	host.mutex.Unlock()
	host.writeLines(module.id, lines)
	if isAccepted {
		host.queue(module, Event{Module: module.id, Name: event.Name, Summary: event.Summary, Time: now})
	}
}

// takeEventToken takes a token from the module's bucket, if it has one. The
// bucket holds up to eventBurst and gains one every eventInterval; it starts
// full. The host's mutex must be held.
func (module *module) takeEventToken(now time.Time) bool {
	// From the zero time the elapsed time is centuries, which fills it.
	gained := float64(now.Sub(module.lastRefill)) / float64(eventInterval)
	module.eventTokens = min(eventBurst, module.eventTokens+gained)
	module.lastRefill = now
	if module.eventTokens < 1 {
		return false
	}
	module.eventTokens--
	return true
}

// queue hands event to Events' reader, or drops it if the queue is full,
// counting it for from (nil for the host's own events), and reports whether
// it was queued.
func (host *Host) queue(from *module, event Event) bool {
	select {
	case host.events <- event:
		return true
	default:
	}
	if from == nil {
		host.logger.Warn("dropping one of the agent's own module events: the queue is full", "event", event.Name)
		return false
	}
	host.mutex.Lock()
	from.droppedEvents++
	lines := from.droppedEventLog.Record(1, event.Time)
	host.mutex.Unlock()
	host.writeLines(from.id, lines)
	return false
}

// SeriesOverLimit raises SeriesLimitEvent for each running module in
// overLimit, the series each namespace lost to the limit on their number in
// one collection, unless it was raised since the module was last configured.
// The event comes from module core, outside any rate limit; one dropped
// because the queue is full is raised again at the next collection that
// loses series. The collector calls it after each collection that lost
// series.
func (host *Host) SeriesOverLimit(overLimit map[string]int) {
	type raisedEvent struct {
		running *instance
		event   Event
	}
	now := host.now()
	raised := make([]raisedEvent, 0, len(overLimit))
	host.mutex.Lock()
	// In the order of the IDs, so the events are too.
	for _, id := range host.order {
		module := host.modules[id]
		droppedCount, hasDropped := overLimit[id]
		if !hasDropped || module.running == nil || module.running.isSeriesLimitReported {
			continue
		}
		raised = append(raised, raisedEvent{running: module.running, event: Event{
			Module: sdk.CoreModuleID,
			Name:   SeriesLimitEvent,
			Summary: fmt.Sprintf("The module %s has more series than fit: %d dropped, over the limit of %d per machine.",
				id, droppedCount, agentprotocol.MaximumSeriesPerAgent),
			Time: now,
		}})
	}
	host.mutex.Unlock()
	for _, pending := range raised {
		if !host.queue(nil, pending.event) {
			continue
		}
		// Calls never overlap (collector.Modules), so nothing raised it
		// meanwhile.
		host.mutex.Lock()
		pending.running.isSeriesLimitReported = true
		host.mutex.Unlock()
	}
}
