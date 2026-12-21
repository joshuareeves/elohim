// Package conformance checks that a module keeps the module contract
// (docs/specs/m1/module-sdk.md, AC 4), the same way in process and out of
// process through sdk/plugin: every first-party module runs it in task check,
// and a third-party module's author can run it the same way. Run it from the
// module's own tests:
//
//	func TestMain(testMain *testing.M) {
//		conformance.Main(testMain, mymodule.New)
//	}
//
//	func TestConformance(test *testing.T) {
//		conformance.Run(test, conformance.Options{
//			Constructor: mymodule.New,
//			Config:      json.RawMessage(`{}`),
//			Inputs:      map[string]json.RawMessage{"status": json.RawMessage(`{}`)},
//		})
//	}
//
// Out of process, Run starts the test binary again as the module's program;
// Main is what serves the module then.
package conformance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"sync"
	"testing"
	"time"

	"elohim/sdk"
	"elohim/sdk/plugin"
	"elohim/sdk/schema"
)

// serveArgument is the one argument Run gives the test binary when it starts
// it again as the module's program.
const serveArgument = "serve-module-for-conformance"

// The deadlines the agent gives each call (internal/agent/modules), which
// the module must meet.
const (
	describeTimeout  = 5 * time.Second
	detectTimeout    = 10 * time.Second
	configureTimeout = 10 * time.Second
	executeTimeout   = 30 * time.Second
	collectTimeout   = 4 * time.Second
	// eventsEndTimeout is how long Events may take to return once its
	// context is cancelled, before the agent abandons it.
	eventsEndTimeout = time.Second
)

// undeclaredCapability is the capability Run asks for to check that the
// module refuses one it doesn't declare.
const undeclaredCapability = "conformance_undeclared"

// Options says which module Run checks, and what to call it with.
type Options struct {
	// Constructor makes the module's instances. Main must serve the same
	// module.
	Constructor sdk.Constructor
	// Config is a config the module accepts, which matches its config
	// schema.
	Config json.RawMessage
	// Inputs are an input for each capability Execute runs, by name, which
	// match their input schemas.
	Inputs map[string]json.RawMessage
	// NotRun are the capabilities Execute doesn't run, by name, each with
	// why: one that changes the host, such as a reboot. Each capability the
	// module declares is in Inputs or here.
	NotRun map[string]string
}

// Main serves constructor's module through sdk/plugin, and ends the process,
// when Run has started this test binary as the module's program; otherwise
// it runs the tests and ends the process with their result. Call it from
// TestMain, with the constructor given to Run.
func Main(testMain *testing.M, constructor sdk.Constructor) {
	if len(os.Args) == 2 && os.Args[1] == serveArgument {
		plugin.Serve(constructor)
		os.Exit(0)
	}
	os.Exit(testMain.Run())
}

// Run checks the module of options in process, then out of process, as
// subtests, and that both give the same results. In each mode: Describe
// passes sdk/schema's CheckDescription and gives the same answer every time;
// Detect answers within its deadline with a reason that can be shown;
// Configure accepts the config, on two fresh instances; with the event
// stream running, Collect returns samples within the limits (sdk.CheckSample)
// and Execute an output that matches each capability's output schema, while
// a capability the module doesn't declare gets sdk.ErrUnknownCapability;
// the events carry declared names only, and the stream ends with its
// context. Every call has the agent's deadline. The same results means the
// same Describe and Detect answers and the same checks passed; outputs and
// samples may differ, as from one call to the next.
func Run(test *testing.T, options Options) {
	test.Helper()
	if os.Getenv(plugin.CookieKey) != "" {
		test.Fatal("this test binary was started to serve the module, but TestMain doesn't call conformance.Main")
	}
	var inProcess, outOfProcess *results
	test.Run("in process", func(test *testing.T) {
		inProcess = check(test, options, func(*testing.T) sdk.Module { return options.Constructor() })
	})
	test.Run("out of process", func(test *testing.T) {
		launcher := newProcessLauncher(test)
		outOfProcess = check(test, options, launcher.start)
	})
	if inProcess == nil || outOfProcess == nil {
		return // A mode couldn't finish; its subtest says why.
	}
	if !reflect.DeepEqual(inProcess.description, outOfProcess.description) {
		test.Errorf("Describe differs: in process %+v, out of process %+v", inProcess.description, outOfProcess.description)
	}
	if inProcess.availability != outOfProcess.availability {
		test.Errorf("Detect differs: in process %+v, out of process %+v", inProcess.availability, outOfProcess.availability)
	}
	if !reflect.DeepEqual(inProcess.passed, outOfProcess.passed) {
		test.Errorf("the checks passed differ: in process %v, out of process %v", inProcess.passed, outOfProcess.passed)
	}
}

// results are what one mode's run found, to compare with the other's.
type results struct {
	description  sdk.Description
	availability sdk.Availability
	// passed says, by check, whether it passed.
	passed map[string]bool
}

// record marks the check named passed unless failure is set, in which case
// it fails the test with it.
func (results *results) record(test *testing.T, name string, failure error) {
	test.Helper()
	results.passed[name] = failure == nil
	if failure != nil {
		test.Errorf("%s: %v", name, failure)
	}
}

// check runs every check in one mode, on instances newInstance makes, and
// returns what it found, or nil if the module couldn't be checked further.
func check(test *testing.T, options Options, newInstance func(*testing.T) sdk.Module) *results {
	test.Helper()
	found := &results{passed: map[string]bool{}}

	first := newInstance(test)
	description, describeError := withDeadline(describeTimeout, first.Describe)
	if describeError != nil {
		test.Fatalf("Describe: %v", describeError)
	}
	found.description = normalized(description)
	contract, checkError := schema.CheckDescription(description)
	if checkError != nil {
		test.Fatalf("Describe's answer fails the check: %v", checkError)
	}
	checkOptions(test, options, description, contract)
	second := newInstance(test)
	found.record(test, "Describe is the same every time", describeIsStable(found.description, first, second))

	availability, detectError := withDeadline(detectTimeout, second.Detect)
	found.availability = availability
	found.record(test, "Detect answers in its deadline", checkAvailability(availability, detectError))

	configured := newInstance(test)
	configureErrors := make([]error, 0, 2)
	for _, instance := range []sdk.Module{newInstance(test), configured} {
		_, configureError := withDeadline(configureTimeout, func(ctx context.Context) (struct{}, error) {
			return struct{}{}, instance.Configure(ctx, options.Config)
		})
		configureErrors = append(configureErrors, configureError)
	}
	found.record(test, "Configure accepts the config on fresh instances", errors.Join(configureErrors...))
	if !found.passed["Configure accepts the config on fresh instances"] {
		return found
	}

	stream := startEvents(configured)
	samples, collectError := withDeadline(collectTimeout, configured.Collect)
	found.record(test, "Collect stays within the limits", checkSamples(samples, collectError))
	for _, capability := range description.Capabilities {
		input, isRun := options.Inputs[capability.Name]
		if !isRun {
			continue
		}
		output, executeError := withDeadline(executeTimeout, func(ctx context.Context) (json.RawMessage, error) {
			return configured.Execute(ctx, capability.Name, input)
		})
		found.record(test, "Execute "+capability.Name+" matches its output schema", checkOutput(contract.Capabilities[capability.Name], output, executeError))
	}
	_, unknownError := withDeadline(executeTimeout, func(ctx context.Context) (json.RawMessage, error) {
		return configured.Execute(ctx, undeclaredCapability, json.RawMessage(`{}`))
	})
	var refusalError error
	switch {
	case unknownError == nil:
		refusalError = errors.New("it succeeded, want sdk.ErrUnknownCapability")
	case !errors.Is(unknownError, sdk.ErrUnknownCapability):
		refusalError = fmt.Errorf("got %w, want sdk.ErrUnknownCapability", unknownError)
	}
	found.record(test, "Execute refuses a capability it doesn't declare", refusalError)
	found.record(test, "the event stream ends with its context", stream.stop())
	found.record(test, "events carry declared names", stream.checkEvents(contract))
	return found
}

// checkOptions fails the test unless options fit the module: the config
// matches its schema, and each capability is run with an input that matches
// its own, or is left out with a reason.
func checkOptions(test *testing.T, options Options, description sdk.Description, contract *schema.Contract) {
	test.Helper()
	if configError := contract.Config.Validate(options.Config, sdk.MaximumConfigSize); configError != nil {
		test.Fatalf("Options.Config doesn't match the config schema: %v", configError)
	}
	for name, input := range options.Inputs {
		capability, isDeclared := contract.Capabilities[name]
		if !isDeclared {
			test.Fatalf("Options.Inputs has %s, which the module doesn't declare", name)
		}
		if inputError := capability.Input.Validate(input, sdk.MaximumInputSize); inputError != nil {
			test.Fatalf("Options.Inputs: the input of %s doesn't match its schema: %v", name, inputError)
		}
	}
	for _, capability := range description.Capabilities {
		_, isRun := options.Inputs[capability.Name]
		_, isNotRun := options.NotRun[capability.Name]
		if isRun == isNotRun {
			test.Fatalf("the capability %s must be in exactly one of Options.Inputs and Options.NotRun", capability.Name)
		}
	}
}

// withDeadline calls call with a context that ends after timeout, and fails
// if it doesn't return by then (and a second more).
func withDeadline[TResult any](timeout time.Duration, call func(context.Context) (TResult, error)) (TResult, error) {
	callContext, cancelCall := context.WithTimeout(context.Background(), timeout)
	defer cancelCall()
	type outcome struct {
		result    TResult
		callError error
	}
	outcomes := make(chan outcome, 1)
	// Ends with the call; a call that doesn't return is a failure this
	// reports, and its goroutine ends with the test binary.
	go func() {
		result, callError := call(callContext)
		outcomes <- outcome{result: result, callError: callError}
	}()
	grace := time.NewTimer(timeout + eventsEndTimeout)
	defer grace.Stop()
	select {
	case ended := <-outcomes:
		if ended.callError == nil && callContext.Err() != nil {
			return ended.result, fmt.Errorf("returned after its deadline of %s", timeout)
		}
		return ended.result, ended.callError
	case <-grace.C:
		var none TResult
		return none, fmt.Errorf("didn't return within its deadline of %s", timeout)
	}
}

// normalized returns description with each empty list nil, as it arrives
// out of process.
func normalized(description sdk.Description) sdk.Description {
	if len(description.Capabilities) == 0 {
		description.Capabilities = nil
	}
	if len(description.Events) == 0 {
		description.Events = nil
	}
	if len(description.Panels) == 0 {
		description.Panels = nil
	}
	return description
}

// describeIsStable returns an error unless both instances' Describe answers
// are want.
func describeIsStable(want sdk.Description, instances ...sdk.Module) error {
	for _, instance := range instances {
		description, describeError := withDeadline(describeTimeout, instance.Describe)
		if describeError != nil {
			return describeError
		}
		if !reflect.DeepEqual(normalized(description), want) {
			return fmt.Errorf("answered %+v, then %+v", want, description)
		}
	}
	return nil
}

// checkAvailability returns an error unless Detect answered, with a reason
// the agent can show.
func checkAvailability(availability sdk.Availability, detectError error) error {
	if detectError != nil {
		return detectError
	}
	if len(availability.Reason) > sdk.MaximumReasonSize {
		return fmt.Errorf("the reason is %d bytes, over the limit of %d", len(availability.Reason), sdk.MaximumReasonSize)
	}
	for _, character := range availability.Reason {
		if sdk.IsForbiddenTextCharacter(character) {
			return fmt.Errorf("the reason holds the character %U, which can't be shown", character)
		}
	}
	return nil
}

// checkSamples returns an error unless Collect answered with samples within
// the limits.
func checkSamples(samples []sdk.Sample, collectError error) error {
	if collectError != nil {
		return collectError
	}
	if len(samples) > sdk.MaximumSamplesPerCollect {
		return fmt.Errorf("%d samples, over the limit of %d", len(samples), sdk.MaximumSamplesPerCollect)
	}
	for _, sample := range samples {
		if sampleError := sdk.CheckSample(sample); sampleError != nil {
			return sampleError
		}
	}
	return nil
}

// checkOutput returns an error unless Execute answered with output that
// matches capability's output schema.
func checkOutput(capability schema.Capability, output json.RawMessage, executeError error) error {
	if executeError != nil {
		return executeError
	}
	return capability.Output.Validate(output, sdk.MaximumOutputSize)
}

// eventStream is an instance's Events, running in a goroutine of its own
// until stop.
type eventStream struct {
	stopEvents context.CancelFunc
	ended      chan error
	// mutex guards events.
	mutex  sync.Mutex
	events []sdk.Event
}

// startEvents starts instance's Events, keeping what it emits.
func startEvents(instance sdk.Module) *eventStream {
	eventsContext, stopEvents := context.WithCancel(context.Background())
	stream := &eventStream{stopEvents: stopEvents, ended: make(chan error, 1)}
	// Ends once stop has cancelled its context, or with the test binary if
	// the module never returns, which stop reports.
	go func() {
		stream.ended <- instance.Events(eventsContext, func(event sdk.Event) {
			stream.mutex.Lock()
			defer stream.mutex.Unlock()
			stream.events = append(stream.events, event)
		})
	}()
	return stream
}

// stop returns an error if Events had already returned, and otherwise
// cancels its context and returns an error unless it returns nil within
// eventsEndTimeout.
func (stream *eventStream) stop() error {
	select {
	case eventsError := <-stream.ended:
		stream.stopEvents()
		return errors.Join(errors.New("Events returned before its context ended"), eventsError)
	default:
	}
	stream.stopEvents()
	wait := time.NewTimer(eventsEndTimeout)
	defer wait.Stop()
	select {
	case eventsError := <-stream.ended:
		return eventsError
	case <-wait.C:
		return fmt.Errorf("Events didn't return within %s of its context ending", eventsEndTimeout)
	}
}

// checkEvents returns an error unless every event emitted has a name the
// module declares and a summary within the limit.
func (stream *eventStream) checkEvents(contract *schema.Contract) error {
	stream.mutex.Lock()
	defer stream.mutex.Unlock()
	for _, event := range stream.events {
		if _, isDeclared := contract.Events[event.Name]; !isDeclared {
			return fmt.Errorf("the event %q isn't declared", event.Name)
		}
		if len(event.Summary) > sdk.MaximumEventSummarySize {
			return fmt.Errorf("the event %s's summary is %d bytes, over the limit of %d", event.Name, len(event.Summary), sdk.MaximumEventSummarySize)
		}
	}
	return nil
}

// processLauncher starts instances out of process: this test binary, which
// Main serves the module from, in a process each.
type processLauncher struct {
	executable   string
	socketFolder string
	// moduleLog is what the module processes write to their standard
	// error, shown if the test fails.
	moduleLog *lockedBuffer
}

// newProcessLauncher prepares the processes' socket folder, which goes with
// the test.
func newProcessLauncher(test *testing.T) *processLauncher {
	test.Helper()
	executable, executableError := os.Executable()
	if executableError != nil {
		test.Fatal(executableError)
	}
	// Not test.TempDir, whose path, named after the test, can make a socket's
	// path longer than the 100 or so bytes allowed.
	folder, folderError := os.MkdirTemp("", "conformance")
	if folderError != nil {
		test.Fatal(folderError)
	}
	launcher := &processLauncher{executable: executable, socketFolder: folder, moduleLog: &lockedBuffer{}}
	test.Cleanup(func() {
		if test.Failed() {
			test.Logf("the module processes' standard error:\n%s", launcher.moduleLog)
		}
		if removeError := os.RemoveAll(folder); removeError != nil {
			test.Error(removeError)
		}
	})
	return launcher
}

// start starts a new instance in a process of its own, killed as the test
// ends.
func (launcher *processLauncher) start(test *testing.T) sdk.Module {
	test.Helper()
	client, startError := plugin.Start(context.Background(), plugin.Options{
		ModuleID: "conformance", Program: launcher.executable, Arguments: []string{serveArgument},
		SocketFolder: launcher.socketFolder, Logger: slog.New(slog.NewJSONHandler(launcher.moduleLog, nil)),
	})
	if startError != nil {
		test.Fatalf("starting the module out of process: %v", startError)
	}
	test.Cleanup(client.Kill)
	return client
}

// lockedBuffer collects what go-plugin's goroutines log.
type lockedBuffer struct {
	// mutex guards content.
	mutex   sync.Mutex
	content bytes.Buffer
}

func (buffer *lockedBuffer) Write(text []byte) (int, error) {
	buffer.mutex.Lock()
	defer buffer.mutex.Unlock()
	return buffer.content.Write(text)
}

func (buffer *lockedBuffer) String() string {
	buffer.mutex.Lock()
	defer buffer.mutex.Unlock()
	return buffer.content.String()
}
