package agents

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"elohim/internal/hub/live"
	"elohim/internal/shared/agentprotocol"
	"elohim/sdk"
)

const (
	// moduleEventRingSize is how many of a machine's latest module events
	// the hub keeps.
	moduleEventRingSize = 100
	// moduleEventBurst is how many module events of one machine the hub
	// takes at once; after it, moduleEventsPerSecond.
	moduleEventBurst      = 20
	moduleEventsPerSecond = 20
)

// coreModuleEvent is the event the agent itself raises about a module, from
// module core: internal/agent/modules SeriesLimitEvent, which a test keeps
// equal. No module declares it, so it's kept without one.
const coreModuleEvent = "series_limit_reached"

// ModuleEvent is one event of a module on a machine, as the hub keeps it.
// Its text is the agent's: checked, but never to be logged or audited.
type ModuleEvent struct {
	// ID numbers the events the hub kept since it started, of every machine,
	// from 1.
	ID uint64
	// Module is the ID of the module that emitted it, or sdk.CoreModuleID
	// for one the agent raised about a module, which the summary names.
	Module  string
	Event   string
	Summary string
	// Time is when the hub received it, by the hub's clock.
	Time time.Time
}

// ModuleEvents returns the latest module events of the machine, at most 100
// and oldest first, kept since the hub started whatever became of the
// connection or the modules since, and how many of the machine's events the
// hub dropped in that time. The list is the caller's.
func (dialer *Dialer) ModuleEvents(machineID string) (events []ModuleEvent, droppedCount uint64) {
	known := dialer.findMachineModules(machineID)
	if known == nil {
		return nil, 0
	}
	known.mutex.Lock()
	defer known.mutex.Unlock()
	return slices.Clone(known.events), known.droppedEventCount
}

// keepStreamingModuleEvents opens the agent's module event stream, keeps what
// arrives on it (takeModuleEvent), and opens another when it ends, until ctx
// is cancelled or the agent turns out not to offer one. It waits before
// another stream as keepStreamingMetrics does. Nothing of it runs any more
// when it returns.
func (dialer *Dialer) keepStreamingModuleEvents(
	ctx context.Context, client agentprotocol.AgentClient, machineID string, known *machineModules, logger *slog.Logger,
) {
	backoff := initialBackoff
	for {
		openedAt := dialer.now()
		code := dialer.streamModuleEvents(ctx, client, machineID, known, logger)
		if ctx.Err() != nil {
			return
		}
		if code == codes.Unimplemented {
			logger.Info("the agent offers no module event stream; not asking again on this connection")
			return
		}
		// Only the status code: the status text is the agent's.
		logger.Info("the module event stream ended", "code", code.String())
		if dialer.now().Sub(openedAt) >= settledStreamDuration {
			backoff = initialBackoff
		}
		wait := dialer.startEventStreamWait(jittered(backoff))
		select {
		case <-ctx.Done():
			wait.Stop()
			return
		case <-wait.C:
		}
		backoff = min(2*backoff, maximumBackoff)
	}
}

// streamModuleEvents runs one module event stream until it ends, and returns
// its status code.
func (dialer *Dialer) streamModuleEvents(
	ctx context.Context, client agentprotocol.AgentClient, machineID string, known *machineModules, logger *slog.Logger,
) codes.Code {
	stream, openError := client.StreamModuleEvents(ctx, &agentprotocol.StreamModuleEventsRequest{})
	if openError != nil {
		return status.Code(openError)
	}
	for {
		event, receiveError := stream.Recv()
		if errors.Is(receiveError, io.EOF) {
			return codes.OK
		}
		if receiveError != nil {
			return status.Code(receiveError)
		}
		dialer.takeModuleEvent(machineID, known, event, logger)
	}
}

// takeModuleEvent keeps an event from the machine's agent, or drops and
// counts it, never truncating it. It's kept only from a module in the last set
// the hub sent on this connection, with a name the module declares
// (or, from core, coreModuleEvent), a summary of at most
// sdk.MaximumEventSummarySize bytes without a character
// agentprotocol.IsForbiddenTextCharacter refuses, and within the machine's
// limit of moduleEventsPerSecond. A kept one goes in the machine's latest
// moduleEventRingSize and is published on its moduleEvents topic.
func (dialer *Dialer) takeModuleEvent(machineID string, known *machineModules, event *agentprotocol.ModuleEvent, logger *slog.Logger) {
	now := dialer.now()
	known.mutex.Lock()
	isKept := known.isKeptEvent(event) && known.takeEventToken(now)
	droppedCount := 0
	var kept ModuleEvent
	if isKept {
		kept = ModuleEvent{ID: dialer.moduleEventSequence.Add(1), Module: event.GetModule(), Event: event.GetName(), Summary: event.GetSummary(), Time: now}
		if len(known.events) == moduleEventRingSize {
			known.events = slices.Delete(known.events, 0, 1)
		}
		known.events = append(known.events, kept)
	} else {
		droppedCount = 1
		known.droppedEventCount++
	}
	lines := known.droppedEventLog.Record(droppedCount, now)
	known.mutex.Unlock()
	for _, line := range lines {
		if line.IsWarning {
			logger.Warn(line.Message, "count", line.BatchCount)
		} else {
			logger.Info(line.Message, "count", line.BatchCount)
		}
	}
	if !isKept {
		return
	}
	topic := live.Topic{Kind: live.ModuleEvents, MachineID: machineID}
	data := live.ModuleEventData{Module: kept.Module, Event: kept.Event, Time: kept.Time.UnixMilli(), Summary: kept.Summary}
	if publishError := dialer.livePublisher.Publish(topic, data); publishError != nil {
		logger.Error("publishing a module event failed; open pages show it when they refetch", "error", publishError)
	}
}

// isKeptEvent reports whether event passes the checks takeModuleEvent
// describes, besides the rate limit. The mutex must be held.
func (modules *machineModules) isKeptEvent(event *agentprotocol.ModuleEvent) bool {
	if !isShowableText(event.GetSummary(), sdk.MaximumEventSummarySize) {
		return false
	}
	if event.GetModule() == sdk.CoreModuleID {
		return event.GetName() == coreModuleEvent
	}
	if _, wasSent := modules.sent[event.GetModule()]; !wasSent {
		return false
	}
	module, isReported := modules.reported[event.GetModule()]
	if !isReported {
		return false
	}
	_, isDeclared := module.Contract.Events[event.GetName()]
	return isDeclared
}

// takeEventToken takes a token from the machine's bucket, if it has one. The
// bucket holds up to moduleEventBurst and gains moduleEventsPerSecond a
// second; it starts full. The mutex must be held.
func (modules *machineModules) takeEventToken(now time.Time) bool {
	// From the zero time the elapsed time is centuries, which fills it.
	gained := now.Sub(modules.lastEventRefill).Seconds() * moduleEventsPerSecond
	modules.eventTokens = min(moduleEventBurst, modules.eventTokens+gained)
	modules.lastEventRefill = now
	if modules.eventTokens < 1 {
		return false
	}
	modules.eventTokens--
	return true
}
