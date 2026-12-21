package conformance

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"elohim/sdk"
	"elohim/sdk/plugin"
	"elohim/sdk/schema"
)

// runRunVariable makes a test, in the test binary failedRun starts, call Run
// on the faulty module its value names.
const runRunVariable = "ELOHIM_CONFORMANCE_TEST_RUN"

func TestMain(testMain *testing.M) {
	Main(testMain, func() sdk.Module { return &testModule{} })
}

// testModule is a module that keeps the contract, unless a test changes it,
// apart from one thing: its Detect reason says whether it runs out of
// process.
type testModule struct {
	describe func() sdk.Description
	collect  []sdk.Sample
	execute  json.RawMessage
	// configure and executeUndeclared answer Configure and an Execute of an
	// undeclared capability.
	configure         func() error
	executeUndeclared func() (json.RawMessage, error)
	events            func(ctx context.Context, emit func(sdk.Event)) error
}

func testDescription() sdk.Description {
	return sdk.Description{
		ID: "test", Title: "Test", Version: "1", ConfigSchema: json.RawMessage(`{"type":"object"}`),
		Capabilities: []sdk.Capability{{
			Name: "echo", InputSchema: json.RawMessage(`{"type":"object"}`), OutputSchema: json.RawMessage(`{"type":"object","required":["text"]}`),
		}},
		Events: []string{"tick"},
	}
}

func (module *testModule) Describe(context.Context) (sdk.Description, error) {
	if module.describe != nil {
		return module.describe(), nil
	}
	return testDescription(), nil
}

func (module *testModule) Detect(context.Context) (sdk.Availability, error) {
	if os.Getenv(plugin.CookieKey) == plugin.CookieValue {
		return sdk.Availability{Available: true, Reason: "out of process"}, nil
	}
	return sdk.Availability{Available: true, Reason: "in process"}, nil
}

func (module *testModule) Configure(context.Context, json.RawMessage) error {
	if module.configure != nil {
		return module.configure()
	}
	return nil
}

func (module *testModule) Collect(context.Context) ([]sdk.Sample, error) {
	return module.collect, nil
}

func (module *testModule) Execute(_ context.Context, capability string, input json.RawMessage) (json.RawMessage, error) {
	if capability != "echo" && module.executeUndeclared != nil {
		return module.executeUndeclared()
	}
	if capability != "echo" {
		return nil, sdk.ErrUnknownCapability
	}
	if module.execute != nil {
		return module.execute, nil
	}
	return json.RawMessage(`{"text":"hi"}`), nil
}

func (module *testModule) Events(ctx context.Context, emit func(sdk.Event)) error {
	if module.events != nil {
		return module.events(ctx, emit)
	}
	emit(sdk.Event{Name: "tick", Summary: "a tick"})
	<-ctx.Done()
	return nil
}

// AC-4 (settled: equal results): Run fails a module whose answers differ
// between the modes, even when each mode passes its checks.
func TestRunReportsModesThatDiffer(test *testing.T) {
	if os.Getenv(runRunVariable) != "" {
		runOnTestModule(test, func() sdk.Module { return &testModule{} })
		return
	}
	output := failedRun(test, "differs")
	for _, want := range []string{"--- PASS: TestRunReportsModesThatDiffer/in_process", "--- PASS: TestRunReportsModesThatDiffer/out_of_process", "Detect differs"} {
		if !strings.Contains(output, want) {
			test.Errorf("the run doesn't say %q:\n%s", want, output)
		}
	}
}

// AC-4: Run fails a module whose Describe answer doesn't pass
// sdk/schema's CheckDescription, that refuses the config on its second
// instance, or that answers an undeclared capability with a result or an
// error other than sdk.ErrUnknownCapability.
func TestRunReportsAModuleThatBreaksTheContract(test *testing.T) {
	configuredCount := 0
	cases := map[string]struct {
		module testModule
		want   string
	}{
		"an invalid Describe": {
			module: testModule{describe: func() sdk.Description {
				description := testDescription()
				description.ID = "Not An ID"
				return description
			}},
			want: "Describe's answer fails the check: ",
		},
		"a second Configure refused": {
			module: testModule{configure: func() error {
				configuredCount++
				if configuredCount > 1 {
					return errors.New("configured already")
				}
				return nil
			}},
			want: "Configure accepts the config on fresh instances: configured already",
		},
		"an undeclared capability that succeeds": {
			module: testModule{executeUndeclared: func() (json.RawMessage, error) { return json.RawMessage(`{}`), nil }},
			want:   "Execute refuses a capability it doesn't declare: it succeeded",
		},
		"an undeclared capability with another error": {
			module: testModule{executeUndeclared: func() (json.RawMessage, error) { return nil, errors.New("what is that") }},
			want:   "Execute refuses a capability it doesn't declare: got what is that",
		},
	}
	if name := os.Getenv(runRunVariable); name != "" {
		runOnTestModule(test, func() sdk.Module {
			module := cases[name].module
			return &module
		})
		return
	}
	for name, testCase := range cases {
		test.Run(name, func(test *testing.T) {
			if output := failedRun(test, name); !strings.Contains(output, testCase.want) {
				test.Errorf("the run doesn't say %q:\n%s", testCase.want, output)
			}
		})
	}
}

// runOnTestModule calls Run on constructor's modules, in the test binary
// failedRun started.
func runOnTestModule(test *testing.T, constructor sdk.Constructor) {
	test.Helper()
	Run(test, Options{
		Constructor: constructor,
		Config:      json.RawMessage(`{}`),
		Inputs:      map[string]json.RawMessage{"echo": json.RawMessage(`{}`)},
	})
}

// failedRun runs the calling test, on its own, in a test binary of its own
// with runRunVariable set to value, since the Run it calls there must fail,
// and returns its output.
func failedRun(test *testing.T, value string) string {
	test.Helper()
	executable, executableError := os.Executable()
	if executableError != nil {
		test.Fatal(executableError)
	}
	testName, _, _ := strings.Cut(test.Name(), "/")
	//nolint:gosec // G204: the program is this test binary, running the calling test (see above).
	command := exec.CommandContext(test.Context(), executable, "-test.run=^"+testName+"$", "-test.v")
	command.Env = append(os.Environ(), runRunVariable+"="+value)
	output, runError := command.CombinedOutput()
	if runError == nil {
		test.Fatalf("Run passed the module:\n%s", output)
	}
	return string(output)
}

// AC-4: a Describe answer that changes from one call or instance to the next
// fails.
func TestDescribeMustBeStable(test *testing.T) {
	calls := 0
	changing := &testModule{describe: func() sdk.Description {
		calls++
		description := testDescription()
		description.Version = strings.Repeat("1", calls)
		return description
	}}
	if stableError := describeIsStable(normalized(testDescription()), &testModule{}, &testModule{}); stableError != nil {
		test.Errorf("a stable module: %v", stableError)
	}
	if stableError := describeIsStable(normalized(testDescription()), changing, changing); stableError == nil {
		test.Error("a changing answer passed")
	}
}

// AC-4: Detect fails with an error, or a reason that's too long or can't be
// shown.
func TestDetectMustAnswerWithAShowableReason(test *testing.T) {
	cases := map[string]struct {
		availability sdk.Availability
		detectError  error
	}{
		"an error":         {detectError: errors.New("no")},
		"a long reason":    {availability: sdk.Availability{Reason: strings.Repeat("r", sdk.MaximumReasonSize+1)}},
		"a line break":     {availability: sdk.Availability{Reason: "a\nb"}},
		"invalid encoding": {availability: sdk.Availability{Reason: "a\xff"}},
	}
	for name, testCase := range cases {
		if checkError := checkAvailability(testCase.availability, testCase.detectError); checkError == nil {
			test.Errorf("%s passed", name)
		}
	}
	if checkError := checkAvailability(sdk.Availability{Reason: strings.Repeat("r", sdk.MaximumReasonSize)}, nil); checkError != nil {
		test.Errorf("a reason at the limit: %v", checkError)
	}
}

// AC-4: Collect fails with an error, too many samples, or one that breaks
// the limits or isn't finite.
func TestCollectMustStayWithinTheLimits(test *testing.T) {
	cases := map[string]struct {
		samples      []sdk.Sample
		collectError error
	}{
		"an error":           {collectError: errors.New("no")},
		"too many samples":   {samples: make([]sdk.Sample, sdk.MaximumSamplesPerCollect+1)},
		"not a number":       {samples: []sdk.Sample{{Name: "value", Value: math.NaN()}}},
		"an infinity":        {samples: []sdk.Sample{{Name: "value", Value: math.Inf(1)}}},
		"an invalid name":    {samples: []sdk.Sample{{Name: "Value"}}},
		"too many labels":    {samples: []sdk.Sample{{Name: "value", Labels: labels(sdk.MaximumSampleLabels + 1)}}},
		"an empty label":     {samples: []sdk.Sample{{Name: "value", Labels: map[string]string{"label": ""}}}},
		"a long label value": {samples: []sdk.Sample{{Name: "value", Labels: map[string]string{"label": strings.Repeat("v", sdk.MaximumLabelValueSize+1)}}}},
	}
	for name, testCase := range cases {
		if checkError := checkSamples(testCase.samples, testCase.collectError); checkError == nil {
			test.Errorf("%s passed", name)
		}
	}
	valid := []sdk.Sample{{Name: "value", Labels: labels(sdk.MaximumSampleLabels), Value: -1.5}}
	if checkError := checkSamples(valid, nil); checkError != nil {
		test.Errorf("valid samples: %v", checkError)
	}
}

// labels returns count valid labels.
func labels(count int) map[string]string {
	made := make(map[string]string, count)
	for labelIndex := range count {
		made[strings.Repeat("l", labelIndex+1)] = "value"
	}
	return made
}

// AC-4: an Execute output that doesn't match its schema, or an error, fails.
func TestExecuteMustMatchItsOutputSchema(test *testing.T) {
	contract, checkError := schema.CheckDescription(testDescription())
	if checkError != nil {
		test.Fatal(checkError)
	}
	capability := contract.Capabilities["echo"]
	for name, output := range map[string]json.RawMessage{"not JSON": json.RawMessage(`{"text":`), "no text": json.RawMessage(`{}`)} {
		if outputError := checkOutput(capability, output, nil); outputError == nil {
			test.Errorf("%s passed", name)
		}
	}
	if outputError := checkOutput(capability, nil, errors.New("no")); outputError == nil {
		test.Error("an error passed")
	}
	if outputError := checkOutput(capability, json.RawMessage(`{"text":"hi"}`), nil); outputError != nil {
		test.Errorf("a matching output: %v", outputError)
	}
}

// AC-4: an event stream fails if it ends before its context, doesn't end
// with it, ends with an error, or emits an undeclared name or a long
// summary.
func TestEventStreamMustEndWithItsContextAndCarryDeclaredNames(test *testing.T) {
	contract, checkError := schema.CheckDescription(testDescription())
	if checkError != nil {
		test.Fatal(checkError)
	}
	release := make(chan struct{})
	defer close(release)
	streams := map[string]func(ctx context.Context, emit func(sdk.Event)) error{
		"ends early": func(context.Context, func(sdk.Event)) error { return nil },
		"never ends": func(context.Context, func(sdk.Event)) error {
			<-release
			return nil
		},
		"ends with an error": func(ctx context.Context, _ func(sdk.Event)) error {
			<-ctx.Done()
			return errors.New("no")
		},
	}
	for name, events := range streams {
		stream := startEvents(&testModule{events: events})
		time.Sleep(10 * time.Millisecond) // for one that ends early to have ended
		if stopError := stream.stop(); stopError == nil {
			test.Errorf("a stream that %s passed", name)
		}
	}
	emitting := map[string]sdk.Event{
		"an undeclared name": {Name: "tock", Summary: "a tock"},
		"a long summary":     {Name: "tick", Summary: strings.Repeat("s", sdk.MaximumEventSummarySize+1)},
	}
	for name, event := range emitting {
		stream := startEvents(&testModule{events: func(ctx context.Context, emit func(sdk.Event)) error {
			emit(event)
			<-ctx.Done()
			return nil
		}})
		time.Sleep(10 * time.Millisecond) // for the event to have been emitted
		if stopError := stream.stop(); stopError != nil {
			test.Errorf("%s: %v", name, stopError)
		}
		if eventsError := stream.checkEvents(contract); eventsError == nil {
			test.Errorf("%s passed", name)
		}
	}
}

// AC-4: a call that doesn't return within its deadline, and a second more,
// fails, as does one that returns success only after it.
func TestCallsMustAnswerWithinTheirDeadline(test *testing.T) {
	release := make(chan struct{})
	defer close(release)
	if _, callError := withDeadline(10*time.Millisecond, func(context.Context) (struct{}, error) {
		<-release
		return struct{}{}, nil
	}); callError == nil {
		test.Error("a call that hangs passed")
	}
	if _, callError := withDeadline(10*time.Millisecond, func(ctx context.Context) (struct{}, error) {
		<-ctx.Done()
		return struct{}{}, nil
	}); callError == nil {
		test.Error("a call that succeeds after its deadline passed")
	}
}
