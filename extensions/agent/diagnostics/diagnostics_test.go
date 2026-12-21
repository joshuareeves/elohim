package diagnostics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"elohim/sdk"
	"elohim/sdk/conformance"
	"elohim/sdk/plugin"
	"elohim/sdk/schema"
)

// selfTestArgument makes the test binary serve a module for the self-test,
// in place of the agent's module command: its second argument is the kind
// (serveForSelfTest).
const selfTestArgument = "serve-for-self-test"

func TestMain(testMain *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == selfTestArgument {
		serveForSelfTest(os.Args[2])
		os.Exit(0)
	}
	conformance.Main(testMain, New(testOptions("diagnostics")))
}

// serveForSelfTest serves what the self-test starts: "diagnostics" the
// module, as the agent's module command does; "notaplugin" a program that
// writes something other than a handshake; "silent" one that never writes
// anything; "otherid" a module with another
// ID; "wrongecho" one whose echo answers something else.
func serveForSelfTest(kind string) {
	switch kind {
	case "diagnostics":
		plugin.Serve(New(testOptions("diagnostics")))
	case "notaplugin":
		fmt.Println("hello")
	case "silent":
		// The self-test ends it; it ends by itself if that fails.
		time.Sleep(time.Minute)
	case "otherid":
		plugin.Serve(func() sdk.Module { return &otherModule{Module: New(testOptions("diagnostics"))(), id: "other"} })
	case "wrongecho":
		plugin.Serve(func() sdk.Module {
			return &otherModule{Module: New(testOptions("diagnostics"))(), id: ModuleID, echo: json.RawMessage(`{"text":"something else"}`)}
		})
	}
}

// otherModule is the module with its ID or its echo replaced.
type otherModule struct {
	sdk.Module
	id   string
	echo json.RawMessage
}

func (module *otherModule) Describe(ctx context.Context) (sdk.Description, error) {
	description, describeError := module.Module.Describe(ctx)
	description.ID = module.id
	return description, describeError
}

func (module *otherModule) Execute(ctx context.Context, capability string, input json.RawMessage) (json.RawMessage, error) {
	if module.echo != nil {
		return module.echo, nil
	}
	return module.Module.Execute(ctx, capability, input)
}

// testOptions has the self-test start this test binary serving kind, with
// the socket in the binary's own folder: the plugin process it may run in
// has no environment, and so no temporary folder of its own.
func testOptions(kind string) Options {
	socketFolder := ""
	if executable, executableError := os.Executable(); executableError == nil {
		socketFolder = filepath.Dir(executable)
	}
	return Options{Executable: os.Executable, Arguments: []string{selfTestArgument, kind}, SocketFolder: socketFolder}
}

// configured returns an instance of the module, configured with config.
func configured(test *testing.T, options Options, config string) sdk.Module {
	test.Helper()
	instance := New(options)()
	if configureError := instance.Configure(test.Context(), json.RawMessage(config)); configureError != nil {
		test.Fatal(configureError)
	}
	return instance
}

// AC-4, AC-14: diagnostics keeps the contract, in process and out, every
// capability run, the self-test included.
func TestConformance(test *testing.T) {
	conformance.Run(test, conformance.Options{
		Constructor: New(testOptions("diagnostics")),
		Config:      json.RawMessage(`{"note":"from the conformance suite"}`),
		Inputs: map[string]json.RawMessage{
			CapabilityEcho:          json.RawMessage(`{"text":"hello"}`),
			CapabilityRoundTrip:     json.RawMessage(`{"payloadBytes":16384}`),
			CapabilitySelfTest:      json.RawMessage(`{}`),
			CapabilityEmitTestEvent: json.RawMessage(`{"message":"from the conformance suite"}`),
		},
	})
}

// m1/settings-screens AC-8 (settled: "the note of diagnostics gets a title and
// a description"): the form on a host's Modules shows them, not the field's name.
func TestTheNoteHasATitleAndADescription(test *testing.T) {
	description, describeError := New(testOptions("diagnostics"))().Describe(test.Context())
	if describeError != nil {
		test.Fatal(describeError)
	}
	var config struct {
		Properties map[string]struct {
			Title       string `json:"title"`
			Description string `json:"description"`
		} `json:"properties"`
	}
	if parseError := json.Unmarshal(description.ConfigSchema, &config); parseError != nil {
		test.Fatal(parseError)
	}
	note := config.Properties["note"]
	if note.Title != "Note" || note.Description == "" {
		test.Errorf("the note's title is %q and its description %q", note.Title, note.Description)
	}
}

// AC-14 (settled: the table): echo returns its text and the configured note;
// round_trip a payload of the size asked for. Text past its size in bytes is
// refused, though the schema counts characters.
func TestEchoAndRoundTrip(test *testing.T) {
	instance := configured(test, testOptions("diagnostics"), `{"note":"a note"}`)
	output, echoError := instance.Execute(test.Context(), CapabilityEcho, json.RawMessage(`{"text":"hello"}`))
	if echoError != nil || string(output) != `{"note":"a note","text":"hello"}` {
		test.Errorf("echo = %s, %v", output, echoError)
	}
	for _, size := range []int{0, 1, maximumPayloadSize} {
		output, roundTripError := instance.Execute(test.Context(), CapabilityRoundTrip, json.RawMessage(fmt.Sprintf(`{"payloadBytes":%d}`, size)))
		var answer struct {
			Payload string `json:"payload"`
		}
		if roundTripError != nil || json.Unmarshal(output, &answer) != nil || len(answer.Payload) != size {
			test.Errorf("round_trip of %d bytes = %.100s, %v", size, output, roundTripError)
		}
	}
	// 1,024 characters of 2 bytes each: within maxLength, over the bytes.
	tooLong := fmt.Sprintf(`{"text":%q}`, strings.Repeat("é", maximumTextSize))
	if _, echoError := instance.Execute(test.Context(), CapabilityEcho, json.RawMessage(tooLong)); echoError == nil {
		test.Error("echo accepted 2,048 bytes of text")
	}
	if configureError := New(testOptions("diagnostics"))().Configure(test.Context(), json.RawMessage(fmt.Sprintf(`{"note":%q}`, strings.Repeat("é", 33)))); configureError == nil {
		test.Error("Configure accepted a 66-byte note")
	}
	if _, unknownError := instance.Execute(test.Context(), "undeclared", json.RawMessage(`{}`)); !errors.Is(unknownError, sdk.ErrUnknownCapability) {
		test.Errorf("an undeclared capability returned %v", unknownError)
	}
}

// AC-14 (settled: the heartbeat series): heartbeat_count counts the Collect
// calls since the module was configured; a newly configured instance starts
// over.
func TestHeartbeatCountsCollectsSinceConfigure(test *testing.T) {
	instance := configured(test, testOptions("diagnostics"), `{}`)
	for want := 1.0; want <= 3; want++ {
		samples, collectError := instance.Collect(test.Context())
		if collectError != nil || len(samples) != 1 || samples[0].Name != HeartbeatSeries || samples[0].Value != want {
			test.Errorf("Collect = %+v, %v; want %s at %v", samples, collectError, HeartbeatSeries, want)
		}
	}
	samples, _ := configured(test, testOptions("diagnostics"), `{}`).Collect(test.Context()) // it never fails
	if samples[0].Value != 1 {
		test.Errorf("a newly configured instance's heartbeat is %v, want 1", samples[0].Value)
	}
}

// AC-14 (settled: the test event): emit_test_event sends one event, test,
// whose summary is the message, through the event stream; only when asked;
// past 10 waiting, it's refused. A message over 200 bytes is refused, and
// one with a line break doesn't match the schema.
func TestEmitTestEventSendsOneEvent(test *testing.T) {
	instance := configured(test, testOptions("diagnostics"), `{}`)
	for messageIndex := range testEventQueueSize {
		if _, emitError := instance.Execute(test.Context(), CapabilityEmitTestEvent, json.RawMessage(fmt.Sprintf(`{"message":"message %d"}`, messageIndex))); emitError != nil {
			test.Fatal(emitError)
		}
	}
	if _, emitError := instance.Execute(test.Context(), CapabilityEmitTestEvent, json.RawMessage(`{"message":"one too many"}`)); emitError == nil {
		test.Error("an 11th waiting event was accepted")
	}
	eventsContext, stopEvents := context.WithCancel(test.Context())
	var events []sdk.Event
	eventsError := instance.Events(eventsContext, func(event sdk.Event) {
		events = append(events, event)
		if len(events) == testEventQueueSize {
			stopEvents()
		}
	})
	if eventsError != nil || len(events) != testEventQueueSize || events[3] != (sdk.Event{Name: TestEvent, Summary: "message 3"}) {
		test.Errorf("Events = %v, with %+v", eventsError, events)
	}
	tooLong := fmt.Sprintf(`{"message":%q}`, strings.Repeat("é", 101))
	if _, emitError := instance.Execute(test.Context(), CapabilityEmitTestEvent, json.RawMessage(tooLong)); emitError == nil {
		test.Error("a 202-byte message was accepted")
	}
	description, _ := instance.Describe(test.Context()) // it never fails
	contract, checkError := schema.CheckDescription(description)
	if checkError != nil {
		test.Fatal(checkError)
	}
	input := contract.Capabilities[CapabilityEmitTestEvent].Input
	for _, message := range []string{"a\nb", "a\u202eb", "a\u2028b"} {
		if inputError := input.Validate(json.RawMessage(fmt.Sprintf(`{"message":%q}`, message)), sdk.MaximumInputSize); inputError == nil {
			test.Errorf("the schema accepts the message %q", message)
		}
	}
	if inputError := input.Validate(json.RawMessage(`{"message":"Büro, 5 °C"}`), sdk.MaximumInputSize); inputError != nil {
		test.Errorf("the schema refuses a plain message: %v", inputError)
	}
}

// selfTest runs self_test with options and returns its output.
func selfTest(test *testing.T, options Options) selfTestResult {
	test.Helper()
	output, selfTestError := configured(test, options, `{}`).Execute(test.Context(), CapabilitySelfTest, json.RawMessage(`{}`))
	if selfTestError != nil {
		test.Fatal(selfTestError)
	}
	var result selfTestResult
	if parseError := json.Unmarshal(output, &result); parseError != nil {
		test.Fatal(parseError)
	}
	return result
}

// AC-14 (settled: self_test): the self-test starts the executable in plugin
// mode, through the handshake, and calls Describe and echo: it succeeds, and
// says how long that took.
func TestSelfTestSucceeds(test *testing.T) {
	started := time.Now()
	result := selfTest(test, testOptions("diagnostics"))
	if !result.Succeeded || result.Stage != stageEcho || result.Reason != "" {
		test.Errorf("self_test = %+v, want success at %s", result, stageEcho)
	}
	if result.DurationMilliseconds < 0 || time.Duration(result.DurationMilliseconds)*time.Millisecond > time.Since(started) {
		test.Errorf("self_test took %d ms, which isn't within the call", result.DurationMilliseconds)
	}
}

// AC-14 (settled: self_test's stages): a failure names the stage it came at
// and why, in a reason that can be shown.
func TestSelfTestReportsTheStageThatFailed(test *testing.T) {
	missingFolder := filepath.Join(test.TempDir(), "missing")
	cases := map[string]struct {
		change func(options *Options)
		stage  string
	}{
		"no executable": {stage: stageLocateExecutable, change: func(options *Options) {
			options.Executable = func() (string, error) { return "", errors.New("the executable is gone\nfor good") }
		}},
		"a missing program": {stage: stageStart, change: func(options *Options) {
			options.Executable = func() (string, error) { return filepath.Join(missingFolder, "elohim-agent"), nil }
		}},
		"an unusable socket folder": {stage: stageStart, change: func(options *Options) {
			options.SocketFolder = missingFolder
		}},
		"no socket folder": {stage: stageStart, change: func(options *Options) { options.SocketFolder = "" }},
		"no handshake":     {stage: stageHandshake, change: func(options *Options) { options.Arguments = []string{selfTestArgument, "notaplugin"} }},
		"another module":   {stage: stageDescribe, change: func(options *Options) { options.Arguments = []string{selfTestArgument, "otherid"} }},
		"a wrong echo":     {stage: stageEcho, change: func(options *Options) { options.Arguments = []string{selfTestArgument, "wrongecho"} }},
	}
	for name, testCase := range cases {
		test.Run(name, func(test *testing.T) {
			options := testOptions("diagnostics")
			testCase.change(&options)
			result := selfTest(test, options)
			if result.Succeeded || result.Stage != testCase.stage || result.Reason == "" {
				test.Errorf("self_test = %+v, want a failure at %s with a reason", result, testCase.stage)
			}
			if len(result.Reason) > maximumReasonSize || strings.ContainsAny(result.Reason, "\n\r\t") {
				test.Errorf("the reason %q can't be shown", result.Reason)
			}
		})
	}
}

// AC-14 (settled: self_test's start timeout): a program that never answers
// the handshake fails the self-test at that stage once the start's timeout
// is over: 10 seconds, shortened here.
func TestSelfTestGivesUpOnASilentProgram(test *testing.T) {
	instance := New(testOptions("silent"))().(*module)
	if instance.startTimeout != 10*time.Second {
		test.Errorf("the start's timeout is %s, want 10s", instance.startTimeout)
	}
	instance.startTimeout = 200 * time.Millisecond
	started := time.Now()
	result := instance.selfTest(test.Context())
	if result.Succeeded || result.Stage != stageHandshake || result.Reason == "" {
		test.Errorf("self_test = %+v, want a failure at %s with a reason", result, stageHandshake)
	}
	if elapsed := time.Since(started); elapsed > 8*time.Second {
		test.Errorf("self_test took %s with a start timeout of %s", elapsed, instance.startTimeout)
	}
}

// AC-14 (settled: self_test's reason): a reason is cut to 256 bytes on a
// character boundary, each character that can't be shown on one line a
// space.
func TestShownReason(test *testing.T) {
	if reason := shownReason("line one\nline\u202etwo"); reason != "line one line two" {
		test.Errorf("shownReason = %q", reason)
	}
	reason := shownReason(strings.Repeat("é", 200))
	if len(reason) != 256 || !strings.HasSuffix(reason, "é") {
		test.Errorf("a long reason is %d bytes: %q", len(reason), reason)
	}
}
