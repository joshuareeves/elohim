//go:build faultinjection

// Package faultinjection is a module that misbehaves when asked to: it
// panics, hangs past its deadline, returns oversized or malformed output and
// floods events, so tests can show that the agent contains a module that
// does (docs/specs/m1/module-sdk.md, AC 5). Its config and its capabilities
// choose the faults; with neither asking for one it's an ordinary,
// conformant module.
//
// It's test-only: the build tag faultinjection, which release builds never
// set, keeps it out of every agent. Shipping it would only offer a way to
// break an agent on purpose.
package faultinjection

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"elohim/sdk"
)

// ModuleID is the ID to register the module's constructor under, which its
// Describe answer names, and so its samples' namespace.
const ModuleID = "fault_injection"

// The faults a method can be asked for, by the config's field of its name.
const (
	// FaultNone asks for no fault, the default.
	FaultNone = "none"
	// FaultPanic makes the method panic.
	FaultPanic = "panic"
	// FaultHang makes the method ignore its context and block until the
	// test calls Probe.Release.
	FaultHang = "hang"
	// FaultSlow makes the method return SlowOverrun after its context ends,
	// with the context's error: late, but within the agent's grace.
	FaultSlow = "slow"
	// FaultError makes the method return an error.
	FaultError = "error"
	// FaultEnd makes Events return at once, before its context ends: the
	// in-process form of a stream that breaks.
	FaultEnd = "end"
)

// SlowOverrun is how long a FaultSlow method runs past the end of its
// context: less than the agent's second of grace.
const SlowOverrun = 500 * time.Millisecond

// FloodEvent is the one event name the module declares.
const FloodEvent = "flood"

// The capabilities. Echo is the ordinary one; each other is a fault.
const (
	// CapabilityEcho returns its input's text, and is read-only.
	CapabilityEcho = "echo"
	// CapabilityPanic panics.
	CapabilityPanic = "panic"
	// CapabilityHang ignores its context and blocks until Probe.Release.
	CapabilityHang = "hang"
	// CapabilitySlow returns SlowOverrun after its context ends.
	CapabilitySlow = "slow"
	// CapabilityError returns an error.
	CapabilityError = "error"
	// CapabilityOversizedOutput returns a result that matches the output
	// schema but is over sdk.MaximumOutputSize.
	CapabilityOversizedOutput = "oversized_output"
	// CapabilityMalformedOutput returns a result that isn't JSON when its
	// input's form is "notJson", and otherwise JSON that doesn't match the
	// output schema.
	CapabilityMalformedOutput = "malformed_output"
)

// configSchema allows each method's fault, and sizes Collect's output and
// the event flood Events sends as it starts. The event's name and summary
// aren't checked against the declaration, so a test can send what the agent
// must drop.
const configSchema = `{
	"type": "object",
	"additionalProperties": false,
	"properties": {
		"configure": {"type": "string", "enum": ["none", "panic", "hang", "slow", "error"]},
		"detect": {"type": "string", "enum": ["none", "panic", "hang", "slow", "error"]},
		"collect": {"type": "string", "enum": ["none", "panic", "hang", "slow", "error"]},
		"events": {"type": "string", "enum": ["none", "panic", "hang", "end"]},
		"seriesCount": {"type": "integer", "minimum": 0, "maximum": 10000},
		"eventCount": {"type": "integer", "minimum": 0, "maximum": 10000},
		"eventName": {"type": "string", "maxLength": 64},
		"eventSummaryBytes": {"type": "integer", "minimum": 0, "maximum": 1024}
	}
}`

// textSchema is every capability's output schema, and echo's input schema.
const textSchema = `{"type": "object", "additionalProperties": false, "properties": {"text": {"type": "string", "maxLength": 1024}}}`

// emptySchema is the input schema of the capabilities that take nothing.
const emptySchema = `{"type": "object", "additionalProperties": false}`

// malformedInputSchema is malformed_output's input schema.
const malformedInputSchema = `{"type": "object", "additionalProperties": false, "properties": {"form": {"type": "string", "enum": ["notJson", "wrongType"]}}}`

// oversizedOutputSchema is oversized_output's, which allows any length, so
// only the size limit refuses what it returns.
const oversizedOutputSchema = `{"type": "object", "properties": {"text": {"type": "string"}}}`

// config is what Configure accepts.
type config struct {
	Configure         string `json:"configure"`
	Detect            string `json:"detect"`
	Collect           string `json:"collect"`
	Events            string `json:"events"`
	SeriesCount       *int   `json:"seriesCount"`
	EventCount        int    `json:"eventCount"`
	EventName         string `json:"eventName"`
	EventSummaryBytes int    `json:"eventSummaryBytes"`
}

// Counts are how often a Probe's instances were called, by method, and how
// many of their event streams run now.
type Counts struct {
	Describe, Detect, Configure, Collect, Execute, Events int64
	// ActiveStreams counts the calls of Events that haven't returned.
	ActiveStreams int64
}

// Probe is what a test keeps of every instance its Constructor makes: their
// call counts, read without calling any of them, and the release of their
// hung calls. It's safe for concurrent use. In a testing/synctest bubble,
// make it inside the bubble, so a hung call counts as durably blocked.
type Probe struct {
	describe, detect, configure, collect, execute, events, activeStreams atomic.Int64
	// released is closed by Release, which ends every hung call.
	released    chan struct{}
	releaseOnce sync.Once
}

// NewProbe returns a probe with no calls counted.
func NewProbe() *Probe {
	return &Probe{released: make(chan struct{})}
}

// Constructor returns the module's constructor, whose instances count their
// calls on probe.
func (probe *Probe) Constructor() sdk.Constructor {
	return func() sdk.Module { return &module{probe: probe} }
}

// Counts returns the calls counted so far.
func (probe *Probe) Counts() Counts {
	return Counts{
		Describe: probe.describe.Load(), Detect: probe.detect.Load(), Configure: probe.configure.Load(),
		Collect: probe.collect.Load(), Execute: probe.execute.Load(), Events: probe.events.Load(),
		ActiveStreams: probe.activeStreams.Load(),
	}
}

// Release ends every hung call, those to come included, so a test can end
// with no goroutine left behind. Call it once the test no longer needs a call
// to hang, usually deferred.
func (probe *Probe) Release() {
	probe.releaseOnce.Do(func() { close(probe.released) })
}

// module is one instance. Its config is set once, by Configure, before any
// call that reads it (the call contract), so it needs no lock.
type module struct {
	probe  *Probe
	config config
}

// Describe declares the module.
func (module *module) Describe(context.Context) (sdk.Description, error) {
	module.probe.describe.Add(1)
	capability := func(name, inputSchema, outputSchema string, isReadOnly bool) sdk.Capability {
		return sdk.Capability{
			Name: name, InputSchema: json.RawMessage(inputSchema), OutputSchema: json.RawMessage(outputSchema), ReadOnly: isReadOnly,
		}
	}
	return sdk.Description{
		ID:           ModuleID,
		Title:        "Fault injection",
		Version:      "1",
		ConfigSchema: json.RawMessage(configSchema),
		Capabilities: []sdk.Capability{
			capability(CapabilityEcho, textSchema, textSchema, true),
			capability(CapabilityPanic, emptySchema, textSchema, false),
			capability(CapabilityHang, emptySchema, textSchema, false),
			capability(CapabilitySlow, emptySchema, textSchema, false),
			capability(CapabilityError, emptySchema, textSchema, false),
			capability(CapabilityOversizedOutput, emptySchema, oversizedOutputSchema, false),
			capability(CapabilityMalformedOutput, malformedInputSchema, textSchema, false),
		},
		Events: []string{FloodEvent},
	}, nil
}

// Detect says the module is available, unless the config asks for a fault.
// An unconfigured instance has none.
func (module *module) Detect(ctx context.Context) (sdk.Availability, error) {
	module.probe.detect.Add(1)
	if faultError := module.fault(ctx, module.config.Detect); faultError != nil {
		return sdk.Availability{}, faultError
	}
	return sdk.Availability{Available: true, Reason: "always available"}, nil
}

// Configure keeps config, then runs the fault it asks Configure for.
func (module *module) Configure(ctx context.Context, rawConfig json.RawMessage) error {
	module.probe.configure.Add(1)
	if parseError := json.Unmarshal(rawConfig, &module.config); parseError != nil {
		return fmt.Errorf("reading the config: %w", parseError)
	}
	return module.fault(ctx, module.config.Configure)
}

// Collect returns seriesCount series (1 unless configured), each a sample
// of the series "series" with its number as the label "index".
func (module *module) Collect(ctx context.Context) ([]sdk.Sample, error) {
	module.probe.collect.Add(1)
	if faultError := module.fault(ctx, module.config.Collect); faultError != nil {
		return nil, faultError
	}
	seriesCount := 1
	if module.config.SeriesCount != nil {
		seriesCount = *module.config.SeriesCount
	}
	samples := make([]sdk.Sample, 0, seriesCount)
	for index := range seriesCount {
		samples = append(samples, sdk.Sample{Name: "series", Labels: map[string]string{"index": strconv.Itoa(index)}, Value: 1})
	}
	return samples, nil
}

// Execute runs a capability: echo, or the fault it names.
func (module *module) Execute(ctx context.Context, capability string, input json.RawMessage) (json.RawMessage, error) {
	module.probe.execute.Add(1)
	switch capability {
	case CapabilityEcho:
		return input, nil
	case CapabilityPanic:
		return nil, module.fault(ctx, FaultPanic)
	case CapabilityHang:
		return nil, module.fault(ctx, FaultHang)
	case CapabilitySlow:
		return nil, module.fault(ctx, FaultSlow)
	case CapabilityError:
		return nil, module.fault(ctx, FaultError)
	case CapabilityOversizedOutput:
		return json.RawMessage(fmt.Sprintf(`{"text":%q}`, strings.Repeat("x", sdk.MaximumOutputSize))), nil
	case CapabilityMalformedOutput:
		var request struct {
			Form string `json:"form"`
		}
		if parseError := json.Unmarshal(input, &request); parseError != nil {
			return nil, fmt.Errorf("reading the input: %w", parseError)
		}
		if request.Form == "notJson" {
			return json.RawMessage(`{"text":`), nil
		}
		return json.RawMessage(`{"text":5}`), nil
	default:
		return nil, fmt.Errorf("the module has no capability %.64q: %w", capability, sdk.ErrUnknownCapability)
	}
}

// Events sends the configured flood at once, then runs the fault the config
// asks Events for, or waits for ctx.
func (module *module) Events(ctx context.Context, emit func(sdk.Event)) error {
	module.probe.events.Add(1)
	module.probe.activeStreams.Add(1)
	defer module.probe.activeStreams.Add(-1)
	name := module.config.EventName
	if name == "" {
		name = FloodEvent
	}
	summary := strings.Repeat("x", module.config.EventSummaryBytes)
	for range module.config.EventCount {
		emit(sdk.Event{Name: name, Summary: summary})
	}
	switch module.config.Events {
	case FaultPanic:
		panic("fault injection: Events panics, as asked")
	case FaultHang:
		<-module.probe.released
		return nil
	case FaultEnd:
		return nil
	}
	<-ctx.Done()
	return nil
}

// errInjected is what FaultError returns.
var errInjected = errors.New("fault injection: an error, as asked")

// fault runs the fault named, if any: it returns nil for none.
func (module *module) fault(ctx context.Context, fault string) error {
	switch fault {
	case FaultPanic:
		panic("fault injection: a panic, as asked")
	case FaultHang:
		<-module.probe.released
		return errors.New("fault injection: released from a hang")
	case FaultSlow:
		<-ctx.Done()
		time.Sleep(SlowOverrun)
		return ctx.Err()
	case FaultError:
		return errInjected
	}
	return nil
}
