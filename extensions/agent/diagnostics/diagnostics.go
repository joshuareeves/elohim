// Package diagnostics is the diagnostics module (spec m1/module-sdk, AC 14):
// it shows, on a real host, whether the module path works end to end. Echo
// and round_trip show that calls make the round trip, with a config value
// and payloads of a chosen size; self_test shows whether this host can run a
// module out of process at all, by starting the agent itself in plugin mode;
// heartbeat_count shows that module metrics reach the store, and a gap or a
// reset in it a missed collection or a restart; emit_test_event shows that
// events reach the hub.
//
// It ships in release agents, so it uses only the SDK, like any module, and
// is a worked example of one. The hub offers it only in developer mode.
//
// Its panels (panels.json) are a section of the host page, Diagnostics (spec
// m1/settings-screens, AC 10): a form for each capability, the heartbeat as a
// chart and the test events as a list.
package diagnostics

import (
	"context"
	_ "embed" // for panels
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"elohim/sdk"
	"elohim/sdk/plugin"
)

// ModuleID is the ID to register the module under, which its Describe answer
// names.
const ModuleID = "diagnostics"

// The capabilities.
const (
	// CapabilityEcho returns its text with the configured note.
	CapabilityEcho = "echo"
	// CapabilityRoundTrip returns a payload of the size asked for.
	CapabilityRoundTrip = "round_trip"
	// CapabilitySelfTest starts the agent in plugin mode and reports
	// whether it answered.
	CapabilitySelfTest = "self_test"
	// CapabilityEmitTestEvent sends TestEvent with the message given.
	CapabilityEmitTestEvent = "emit_test_event"
)

// TestEvent is the one event the module sends, only when asked: its summary
// is the message given to emit_test_event.
const TestEvent = "test"

// HeartbeatSeries is the module's one series: the number of Collect calls
// since it was last configured.
const HeartbeatSeries = "heartbeat_count"

// The limits of the module's text, in bytes. The schemas bound characters,
// which can be up to 4 bytes each, so the module checks bytes itself.
const (
	maximumNoteSize    = 64
	maximumTextSize    = 1024
	maximumMessageSize = 200
	maximumPayloadSize = 16 << 10
	maximumReasonSize  = sdk.MaximumReasonSize
)

// The self-test's stages, in order: the one it failed at, or the last when
// it succeeded.
const (
	stageLocateExecutable = "locateExecutable"
	stageStart            = "start"
	stageHandshake        = "handshake"
	stageDescribe         = "describe"
	stageEcho             = "echo"
)

// The self-test's deadlines: the start as an out-of-process module's in the
// agent, and a few seconds for each call, so the whole test, with the kill,
// stays within the agent's 30 seconds for a capability.
const (
	selfTestStartTimeout = 10 * time.Second
	selfTestCallTimeout  = 5 * time.Second
)

// selfTestText is what the self-test's echo sends, and expects back.
const selfTestText = "self-test"

// testEventQueueSize is how many test events wait to be sent; past it,
// emit_test_event is refused. It's the agent's burst of events per module.
const testEventQueueSize = 10

// messagePattern refuses what can't be shown on one line: control and
// format characters and line and paragraph separators, as the agent and the
// hub refuse in an event's summary (sdk.IsForbiddenTextCharacter).
const messagePattern = `^[^\\p{Cc}\\p{Cf}\\p{Zl}\\p{Zp}\\x{FFFD}]*$`

const (
	// The note's title and description are what the form on the host's
	// Modules shows (m1/settings-screens, "A schema that the form can't render").
	configSchema = `{"type":"object","additionalProperties":false,"properties":{"note":{"type":"string","maxLength":64,` +
		`"title":"Note","description":"Sent back with every echo, which shows that settings saved here reach the module."}}}`

	echoInputSchema  = `{"type":"object","additionalProperties":false,"required":["text"],"properties":{"text":{"type":"string","maxLength":1024}}}`
	echoOutputSchema = `{"type":"object","additionalProperties":false,"required":["text","note"],` +
		`"properties":{"text":{"type":"string","maxLength":1024},"note":{"type":"string","maxLength":64}}}`

	roundTripInputSchema = `{"type":"object","additionalProperties":false,"required":["payloadBytes"],` +
		`"properties":{"payloadBytes":{"type":"integer","minimum":0,"maximum":16384}}}`
	roundTripOutputSchema = `{"type":"object","additionalProperties":false,"required":["payload"],` +
		`"properties":{"payload":{"type":"string","maxLength":16384}}}`

	emptySchema          = `{"type":"object","additionalProperties":false}`
	selfTestOutputSchema = `{"type":"object","additionalProperties":false,"required":["succeeded","stage","reason","durationMilliseconds"],"properties":{` +
		`"succeeded":{"type":"boolean"},` +
		`"stage":{"type":"string","enum":["locateExecutable","start","handshake","describe","echo"]},` +
		`"reason":{"type":"string","maxLength":256},` +
		`"durationMilliseconds":{"type":"integer","minimum":0}}}`
	emitTestEventInputSchema = `{"type":"object","additionalProperties":false,"required":["message"],` +
		`"properties":{"message":{"type":"string","maxLength":200,"pattern":"` + messagePattern + `"}}}`
)

// panels are the module's panels, in the form of ModulePanels in the hub's
// api/screen.schema.json. The fields of its forms repeat what the capabilities'
// input schemas ask for, but for messagePattern, which only the hub could check;
// a test of the hub's keeps them equal, and checks the whole as the hub does.
//
//go:embed panels.json
var panels string

// Options are what the self-test needs from the agent: how to start the
// agent itself in plugin mode, and where its socket goes.
type Options struct {
	// Executable returns the path of the agent's installed executable:
	// os.Executable.
	Executable func() (string, error)
	// Arguments make the agent serve this module in plugin mode: the module
	// command with ModuleID.
	Arguments []string
	// SocketFolder is the folder an out-of-process module's socket goes in,
	// as the agent would use for a real one, or "" if there is none.
	SocketFolder string
}

// New returns the module's constructor, whose self-test starts the agent as
// options say.
func New(options Options) sdk.Constructor {
	return func() sdk.Module {
		return &module{options: options, startTimeout: selfTestStartTimeout, testEvents: make(chan string, testEventQueueSize)}
	}
}

// module is one instance. Its note is set once, by Configure, before any
// call that reads it (the call contract), so it needs no lock.
type module struct {
	options Options
	// startTimeout is selfTestStartTimeout, which a test shortens.
	startTimeout time.Duration
	note         string
	// collections counts the Collect calls on this instance, which is
	// configured once.
	collections atomic.Int64
	// testEvents are the messages emit_test_event queued, which Events
	// sends.
	testEvents chan string
}

// Describe declares the module.
func (*module) Describe(context.Context) (sdk.Description, error) {
	capability := func(name, inputSchema, outputSchema string, isReadOnly bool) sdk.Capability {
		return sdk.Capability{Name: name, InputSchema: json.RawMessage(inputSchema), OutputSchema: json.RawMessage(outputSchema), ReadOnly: isReadOnly}
	}
	return sdk.Description{
		ID:           ModuleID,
		Title:        "Diagnostics",
		Version:      "1",
		ConfigSchema: json.RawMessage(configSchema),
		Capabilities: []sdk.Capability{
			capability(CapabilityEcho, echoInputSchema, echoOutputSchema, true),
			capability(CapabilityRoundTrip, roundTripInputSchema, roundTripOutputSchema, true),
			// Not read-only: it starts a process.
			capability(CapabilitySelfTest, emptySchema, selfTestOutputSchema, false),
			capability(CapabilityEmitTestEvent, emitTestEventInputSchema, emptySchema, false),
		},
		Events: []string{TestEvent},
		Panels: json.RawMessage(panels),
	}, nil
}

// Detect says the module is available: it needs nothing of the host.
func (*module) Detect(context.Context) (sdk.Availability, error) {
	return sdk.Availability{Available: true, Reason: "runs on every host"}, nil
}

// Configure keeps the note. The agent has checked the config against its
// schema; the note's size in bytes is checked here.
func (module *module) Configure(_ context.Context, rawConfig json.RawMessage) error {
	var config struct {
		Note string `json:"note"`
	}
	if parseError := json.Unmarshal(rawConfig, &config); parseError != nil {
		return fmt.Errorf("reading the config: %w", parseError)
	}
	if len(config.Note) > maximumNoteSize {
		return fmt.Errorf("the note is %d bytes, over the limit of %d", len(config.Note), maximumNoteSize)
	}
	module.note = config.Note
	return nil
}

// Collect returns the heartbeat: the number of Collect calls since the
// module was configured, this one included.
func (module *module) Collect(context.Context) ([]sdk.Sample, error) {
	return []sdk.Sample{{Name: HeartbeatSeries, Value: float64(module.collections.Add(1))}}, nil
}

// Execute runs a capability. The agent has checked input against the
// capability's schema; sizes in bytes are checked here.
func (module *module) Execute(ctx context.Context, capability string, input json.RawMessage) (json.RawMessage, error) {
	switch capability {
	case CapabilityEcho:
		var request struct {
			Text string `json:"text"`
		}
		if parseError := json.Unmarshal(input, &request); parseError != nil {
			return nil, fmt.Errorf("reading the input: %w", parseError)
		}
		if len(request.Text) > maximumTextSize {
			return nil, fmt.Errorf("the text is %d bytes, over the limit of %d", len(request.Text), maximumTextSize)
		}
		return json.Marshal(map[string]string{"text": request.Text, "note": module.note})
	case CapabilityRoundTrip:
		var request struct {
			PayloadBytes int `json:"payloadBytes"`
		}
		if parseError := json.Unmarshal(input, &request); parseError != nil {
			return nil, fmt.Errorf("reading the input: %w", parseError)
		}
		if request.PayloadBytes < 0 || request.PayloadBytes > maximumPayloadSize {
			return nil, fmt.Errorf("payloadBytes is %d, outside 0 to %d", request.PayloadBytes, maximumPayloadSize)
		}
		return json.Marshal(map[string]string{"payload": strings.Repeat("x", request.PayloadBytes)})
	case CapabilitySelfTest:
		return json.Marshal(module.selfTest(ctx))
	case CapabilityEmitTestEvent:
		return module.emitTestEvent(input)
	}
	return nil, fmt.Errorf("the module has no capability %.64q: %w", capability, sdk.ErrUnknownCapability)
}

// emitTestEvent queues the message of input for Events to send, or refuses
// it when testEventQueueSize are waiting.
func (module *module) emitTestEvent(input json.RawMessage) (json.RawMessage, error) {
	var request struct {
		Message string `json:"message"`
	}
	if parseError := json.Unmarshal(input, &request); parseError != nil {
		return nil, fmt.Errorf("reading the input: %w", parseError)
	}
	if len(request.Message) > maximumMessageSize {
		return nil, fmt.Errorf("the message is %d bytes, over the limit of %d", len(request.Message), maximumMessageSize)
	}
	select {
	case module.testEvents <- request.Message:
		return json.RawMessage(`{}`), nil
	default:
		return nil, fmt.Errorf("%d test events are waiting to be sent already", testEventQueueSize)
	}
}

// Events sends a TestEvent for each message emit_test_event queues, until
// ctx ends.
func (module *module) Events(ctx context.Context, emit func(sdk.Event)) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case message := <-module.testEvents:
			emit(sdk.Event{Name: TestEvent, Summary: message})
		}
	}
}

// selfTestResult is self_test's output.
type selfTestResult struct {
	Succeeded bool `json:"succeeded"`
	// Stage is the stage the test failed at, or the last when it
	// succeeded.
	Stage string `json:"stage"`
	// Reason says why it failed, in at most maximumReasonSize bytes; empty
	// when it succeeded.
	Reason               string `json:"reason"`
	DurationMilliseconds int64  `json:"durationMilliseconds"`
}

// selfTest starts the agent's executable in plugin mode, where it serves
// this module, as the agent starts an out-of-process module: through
// sdk/plugin, with its socket where a real module's would be. It calls only
// Describe and one echo, which needs no config, then kills it. It reports
// the stage it failed at and why, or success, and how long it took until the
// echo's answer. It shows whether this host lets the agent start a child
// process, complete the handshake and use the socket folder; it runs no file
// from a temporary folder, so it says nothing about those.
func (module *module) selfTest(ctx context.Context) selfTestResult {
	started := time.Now()
	ended := func(stage string, failure error) selfTestResult {
		result := selfTestResult{Succeeded: failure == nil, Stage: stage, DurationMilliseconds: time.Since(started).Milliseconds()}
		if failure != nil {
			result.Reason = shownReason(failure.Error())
		}
		return result
	}
	executable, locateError := module.options.Executable()
	if locateError != nil {
		return ended(stageLocateExecutable, locateError)
	}
	startContext, cancelStart := context.WithTimeout(ctx, module.startTimeout)
	defer cancelStart()
	client, startError := plugin.Start(startContext, plugin.Options{
		ModuleID: ModuleID, Program: executable, Arguments: module.options.Arguments,
		SocketFolder: module.options.SocketFolder,
		// What the agent's module command writes to its standard error, its
		// own log, adds nothing a user could act on to the reason.
		Logger: slog.New(slog.DiscardHandler),
	})
	if startError != nil {
		if errors.Is(startError, plugin.ErrProcessNotStarted) {
			return ended(stageStart, startError)
		}
		return ended(stageHandshake, startError)
	}
	defer client.Kill()

	describeContext, cancelDescribe := context.WithTimeout(ctx, selfTestCallTimeout)
	defer cancelDescribe()
	description, describeError := client.Describe(describeContext)
	if describeError != nil {
		return ended(stageDescribe, describeError)
	}
	if description.ID != ModuleID {
		return ended(stageDescribe, fmt.Errorf("the module started is %.64q, not %s", description.ID, ModuleID))
	}

	echoContext, cancelEcho := context.WithTimeout(ctx, selfTestCallTimeout)
	defer cancelEcho()
	output, echoError := client.Execute(echoContext, CapabilityEcho, json.RawMessage(`{"text":"`+selfTestText+`"}`))
	if echoError != nil {
		return ended(stageEcho, echoError)
	}
	var answer struct {
		Text string `json:"text"`
	}
	if parseError := json.Unmarshal(output, &answer); parseError != nil || answer.Text != selfTestText {
		return ended(stageEcho, fmt.Errorf("the echo answered %.64q, not %q", output, selfTestText))
	}
	return ended(stageEcho, nil)
}

// shownReason returns text as a reason the hub can show: each character
// that can't be shown on one line a space, cut to maximumReasonSize bytes on
// a character boundary.
func shownReason(text string) string {
	var reason strings.Builder
	for _, character := range text {
		if sdk.IsForbiddenTextCharacter(character) {
			character = ' '
		}
		if reason.Len()+utf8.RuneLen(character) > maximumReasonSize {
			break
		}
		reason.WriteRune(character)
	}
	return reason.String()
}
