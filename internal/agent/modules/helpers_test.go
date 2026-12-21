//go:build faultinjection

package modules

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"elohim/sdk"
	"elohim/sdk/conformance/faultinjection"
)

// testLogs is a log that the host's goroutines write and a test reads.
type testLogs struct {
	// mutex guards buffer.
	mutex  sync.Mutex
	buffer bytes.Buffer
}

func (logs *testLogs) Write(written []byte) (int, error) {
	logs.mutex.Lock()
	defer logs.mutex.Unlock()
	return logs.buffer.Write(written)
}

func (logs *testLogs) String() string {
	logs.mutex.Lock()
	defer logs.mutex.Unlock()
	return logs.buffer.String()
}

// count returns how many lines of the log hold text.
func (logs *testLogs) count(text string) int {
	return strings.Count(logs.String(), text)
}

// fixture is a host with the fault-injection module registered, and
// whatever else a test adds.
type fixture struct {
	host  *Host
	probe *faultinjection.Probe
	logs  *testLogs
}

// newFixture makes the host. Call it inside a synctest bubble: it closes the
// host and releases hung calls as the test ends, so no goroutine outlives the
// bubble.
func newFixture(test *testing.T, others map[string]sdk.Constructor) *fixture {
	test.Helper()
	return newFixtureOf(test, (*faultinjection.Probe).Constructor, others)
}

// newFixtureOf is newFixture with the fault-injection module's constructor
// made by constructorOf, for a variant of it.
func newFixtureOf(
	test *testing.T, constructorOf func(*faultinjection.Probe) sdk.Constructor, others map[string]sdk.Constructor,
) *fixture {
	test.Helper()
	probe := faultinjection.NewProbe()
	registry := map[string]sdk.Constructor{faultinjection.ModuleID: constructorOf(probe)}
	for id, constructor := range others {
		registry[id] = constructor
	}
	logs := &testLogs{}
	host := New(context.Background(), registry, time.Now, slog.New(slog.NewJSONHandler(logs, nil)))
	test.Cleanup(func() {
		host.Close()
		probe.Release()
	})
	return &fixture{host: host, probe: probe, logs: logs}
}

// enable returns the setting that enables the fault-injection module with
// config at revision.
func enable(config string, revision uint64) Setting {
	return Setting{ID: faultinjection.ModuleID, Config: json.RawMessage(config), Revision: revision}
}

// apply applies settings and returns the statuses.
func (fixture *fixture) apply(test *testing.T, settings ...Setting) []Status {
	test.Helper()
	statuses, applyError := fixture.host.Apply(context.Background(), settings)
	if applyError != nil {
		test.Fatal(applyError)
	}
	return statuses
}

// status returns the module id's status.
func (fixture *fixture) status(test *testing.T, id string) Status {
	test.Helper()
	for _, status := range fixture.host.States() {
		if status.ID == id {
			return status
		}
	}
	test.Fatalf("no status for %s", id)
	return Status{}
}

// wantState fails the test unless the module id is in state, for reason.
func (fixture *fixture) wantState(test *testing.T, id string, state State, reason Reason) {
	test.Helper()
	if status := fixture.status(test, id); status.State != state || status.Reason != reason {
		test.Errorf("%s is %s (%q), want %s (%q)", id, status.State, status.Reason, state, reason)
	}
}

// execute runs a capability of the fault-injection module.
func (fixture *fixture) execute(capability, input string) (json.RawMessage, error) {
	return fixture.host.Execute(context.Background(), faultinjection.ModuleID, capability, json.RawMessage(input))
}

// receivedEvents returns the events waiting in the host's queue.
func (fixture *fixture) receivedEvents() []Event {
	var received []Event
	for {
		select {
		case event := <-fixture.host.Events():
			received = append(received, event)
		default:
			return received
		}
	}
}

// variant is a fault-injection instance with some of its methods replaced,
// for what its config can't ask for: a fault before Configure, or another
// ID.
type variant struct {
	sdk.Module
	describe  func(ctx context.Context) (sdk.Description, error)
	detect    func(ctx context.Context) (sdk.Availability, error)
	configure func(ctx context.Context, config json.RawMessage) error
	collect   func(ctx context.Context) ([]sdk.Sample, error)
	execute   func(ctx context.Context, capability string, input json.RawMessage) (json.RawMessage, error)
	events    func(ctx context.Context, emit func(sdk.Event)) error
}

func (variant *variant) Configure(ctx context.Context, config json.RawMessage) error {
	if variant.configure != nil {
		return variant.configure(ctx, config)
	}
	return variant.Module.Configure(ctx, config)
}

func (variant *variant) Execute(ctx context.Context, capability string, input json.RawMessage) (json.RawMessage, error) {
	if variant.execute != nil {
		return variant.execute(ctx, capability, input)
	}
	return variant.Module.Execute(ctx, capability, input)
}

func (variant *variant) Events(ctx context.Context, emit func(sdk.Event)) error {
	if variant.events != nil {
		return variant.events(ctx, emit)
	}
	return variant.Module.Events(ctx, emit)
}

func (variant *variant) Describe(ctx context.Context) (sdk.Description, error) {
	if variant.describe != nil {
		return variant.describe(ctx)
	}
	return variant.Module.Describe(ctx)
}

func (variant *variant) Detect(ctx context.Context) (sdk.Availability, error) {
	if variant.detect != nil {
		return variant.detect(ctx)
	}
	return variant.Module.Detect(ctx)
}

func (variant *variant) Collect(ctx context.Context) ([]sdk.Sample, error) {
	if variant.collect != nil {
		return variant.collect(ctx)
	}
	return variant.Module.Collect(ctx)
}

// renamed returns the constructor of a fault-injection module on probe that
// describes itself as id, so a host can hold two.
func renamed(probe *faultinjection.Probe, id string) sdk.Constructor {
	return func() sdk.Module {
		implementation := probe.Constructor()()
		return &variant{Module: implementation, describe: func(ctx context.Context) (sdk.Description, error) {
			description, describeError := implementation.Describe(ctx)
			description.ID = id
			return description, describeError
		}}
	}
}
