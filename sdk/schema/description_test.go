package schema

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"elohim/sdk"
)

// echoModule is the smallest module there is: one capability that returns
// its input, and one event. Tests use it to show the interface is complete
// enough to implement, and that its answer passes the check.
type echoModule struct{}

// newEchoModule is echoModule's sdk.Constructor.
var newEchoModule sdk.Constructor = func() sdk.Module { return echoModule{} }

func (echoModule) Describe(context.Context) (sdk.Description, error) {
	return validDescription(), nil
}

func (echoModule) Detect(context.Context) (sdk.Availability, error) {
	return sdk.Availability{Available: true, Reason: "always"}, nil
}

func (echoModule) Configure(context.Context, json.RawMessage) error { return nil }

func (echoModule) Collect(context.Context) ([]sdk.Sample, error) {
	return []sdk.Sample{{Name: "calls_total", Labels: map[string]string{"capability": "echo"}, Value: 1}}, nil
}

func (echoModule) Execute(_ context.Context, _ string, input json.RawMessage) (json.RawMessage, error) {
	return input, nil
}

func (echoModule) Events(ctx context.Context, emit func(sdk.Event)) error {
	emit(sdk.Event{Name: "started", Summary: "The echo module started"})
	<-ctx.Done()
	return nil
}

// validDescription is a Describe answer that passes; tests change one thing
// in it at a time.
func validDescription() sdk.Description {
	return sdk.Description{
		ID:           "echo",
		Title:        "Echo · test",
		Version:      "1.0.0-beta+build.7",
		ConfigSchema: json.RawMessage(`{"type": "object", "properties": {"prefix": {"type": "string", "maxLength": 16}}}`),
		Capabilities: []sdk.Capability{
			{
				Name:         "echo",
				InputSchema:  json.RawMessage(`{"type": "object", "required": ["text"], "properties": {"text": {"type": "string"}}}`),
				OutputSchema: json.RawMessage(`{"type": "object"}`),
				ReadOnly:     true,
			},
			{
				Name:         "reset",
				InputSchema:  json.RawMessage(`{"type": "object"}`),
				OutputSchema: json.RawMessage(`{"type": "array", "items": {"type": "string"}}`),
			},
		},
		Events: []string{"started", "reset"},
		Panels: json.RawMessage(`{"panels": [{"type": "form"}]}`),
	}
}

// expectDescriptionRefused fails the test unless CheckDescription refuses
// the answer change makes of a valid one, saying want.
func expectDescriptionRefused(test *testing.T, change func(*sdk.Description), want string) {
	test.Helper()
	description := validDescription()
	change(&description)
	_, checkError := CheckDescription(description)
	if checkError == nil || !strings.Contains(checkError.Error(), want) {
		test.Errorf("CheckDescription = %v, want an error saying %q", checkError, want)
	}
}

// AC-1: a module's Describe answer, from the interface, passes the check,
// which compiles what the agent and the hub check payloads against.
func TestCheckDescriptionAcceptsAValidAnswer(test *testing.T) {
	module := newEchoModule()
	description, describeError := module.Describe(context.Background())
	if describeError != nil {
		test.Fatal(describeError)
	}
	contract, checkError := CheckDescription(description)
	if checkError != nil {
		test.Fatalf("CheckDescription = %v, want it accepted", checkError)
	}
	if validateError := contract.Config.Validate([]byte(`{"prefix": "> "}`), sdk.MaximumConfigSize); validateError != nil {
		test.Errorf("the config schema rejected valid config: %v", validateError)
	}
	echo, found := contract.Capabilities["echo"]
	if !found || !echo.ReadOnly || contract.Capabilities["reset"].ReadOnly {
		test.Fatalf("capabilities = %+v, want echo read-only and reset not", contract.Capabilities)
	}
	if validateError := echo.Input.Validate([]byte(`{}`), sdk.MaximumInputSize); validateError == nil {
		test.Error("echo's input schema accepted input without its required text")
	}
	if validateError := contract.Capabilities["reset"].Output.Validate([]byte(`["a"]`), sdk.MaximumOutputSize); validateError != nil {
		test.Errorf("reset's output schema rejected valid output: %v", validateError)
	}
	if _, found := contract.Events["reset"]; !found || len(contract.Events) != 2 {
		test.Errorf("events = %v, want started and reset", contract.Events)
	}
	// No panels is valid too.
	description.Panels = nil
	if _, checkError := CheckDescription(description); checkError != nil {
		test.Errorf("an answer without panels: %v", checkError)
	}
}

// AC-1: the module ID is [a-z][a-z0-9_]*, at most 32 bytes, never core.
func TestCheckDescriptionChecksTheID(test *testing.T) {
	for id, want := range map[string]string{
		"core":                  "reserved",
		"":                      "doesn't match",
		"Echo":                  "doesn't match",
		"1echo":                 "doesn't match",
		"echo-module":           "doesn't match",
		strings.Repeat("a", 33): "33 bytes, over the 32-byte limit",
	} {
		expectDescriptionRefused(test, func(description *sdk.Description) { description.ID = id }, want)
	}
	description := validDescription()
	description.ID = "a" + strings.Repeat("_9", 15) + "z"
	if _, checkError := CheckDescription(description); checkError != nil {
		test.Errorf("a 32-byte ID was refused: %v", checkError)
	}
}

// AC-1: capability and event names are [a-z][a-z0-9_]{0,63}, each declared
// once, at most 64 of each.
func TestCheckDescriptionChecksNames(test *testing.T) {
	for _, name := range []string{"", "Echo", "_echo", "echo.all", strings.Repeat("a", 65)} {
		expectDescriptionRefused(test, func(description *sdk.Description) { description.Capabilities[0].Name = name }, "a capability: the name")
		expectDescriptionRefused(test, func(description *sdk.Description) { description.Events[0] = name }, "an event: the name")
	}
	expectDescriptionRefused(test, func(description *sdk.Description) { description.Capabilities[1].Name = "echo" }, `the capability "echo" is declared twice`)
	expectDescriptionRefused(test, func(description *sdk.Description) { description.Events[1] = "started" }, `the event name "started" is declared twice`)

	description := validDescription()
	longest := "a" + strings.Repeat("b", 63)
	description.Capabilities[0].Name = longest
	description.Events[0] = longest
	for eventIndex := len(description.Events); eventIndex < sdk.MaximumEvents; eventIndex++ {
		description.Events = append(description.Events, fmt.Sprintf("event_%d", eventIndex))
	}
	for capabilityIndex := len(description.Capabilities); capabilityIndex < sdk.MaximumCapabilities; capabilityIndex++ {
		capability := description.Capabilities[1]
		capability.Name = fmt.Sprintf("capability_%d", capabilityIndex)
		description.Capabilities = append(description.Capabilities, capability)
	}
	if _, checkError := CheckDescription(description); checkError != nil {
		test.Errorf("64 capabilities and 64 events with 64-byte names were refused: %v", checkError)
	}
	expectDescriptionRefused(test, func(changed *sdk.Description) {
		*changed = description
		changed.Events = append(changed.Events, "one_more")
	}, "65 event names, over the limit of 64")
	expectDescriptionRefused(test, func(changed *sdk.Description) {
		*changed = description
		changed.Capabilities = append(changed.Capabilities, sdk.Capability{Name: "one_more"})
	}, "65 capabilities, over the limit of 64")
}

// The title is 1 to 64 bytes of one-line UTF-8, the version 1 to 64 bytes of
// printable ASCII.
func TestCheckDescriptionChecksTitleAndVersion(test *testing.T) {
	for title, want := range map[string]string{
		"":                      "not between 1 and 64",
		strings.Repeat("é", 33): "66 bytes, not between 1 and 64",
		"Two\nlines":            "control or format character",
		"Bell\a":                "control or format character",
		"Echo\u202eohce":        "control or format character",
		"Line\u2028separator":   "control or format character",
		"Para\u2029separator":   "control or format character",
		"Zero\u200bwidth":       "control or format character",
		"Replaced \ufffd":       "control or format character",
		"Bad \xff UTF-8":        "isn't valid UTF-8",
	} {
		expectDescriptionRefused(test, func(description *sdk.Description) { description.Title = title }, want)
	}
	for version, want := range map[string]string{
		"":                      "not between 1 and 64",
		strings.Repeat("1", 65): "65 bytes, not between 1 and 64",
		"1.0 beta":              "printable ASCII",
		"1.0\t":                 "printable ASCII",
		"1.0-é":                 "printable ASCII",
	} {
		expectDescriptionRefused(test, func(description *sdk.Description) { description.Version = version }, want)
	}
	// At the limits: 64 bytes each.
	description := validDescription()
	description.Title = strings.Repeat("Ü", 32)
	description.Version = "1.0.0+" + strings.Repeat("x", 58)
	if len(description.Title) != sdk.MaximumTitleSize || len(description.Version) != sdk.MaximumVersionSize {
		test.Fatalf("the title is %d bytes and the version %d", len(description.Title), len(description.Version))
	}
	if _, checkError := CheckDescription(description); checkError != nil {
		test.Errorf("a 64-byte title and version were refused: %v", checkError)
	}
}

// AC-1: every schema is required, config and input schemas are objects at
// the root, and each schema gets the restricted compile.
func TestCheckDescriptionChecksSchemas(test *testing.T) {
	expectDescriptionRefused(test, func(description *sdk.Description) { description.ConfigSchema = nil }, "the config schema: it's missing")
	expectDescriptionRefused(test, func(description *sdk.Description) { description.Capabilities[0].InputSchema = nil }, `"echo"'s input schema: it's missing`)
	expectDescriptionRefused(test, func(description *sdk.Description) { description.Capabilities[0].OutputSchema = nil }, `"echo"'s output schema: it's missing`)
	for _, notObject := range []string{`{}`, `{"type": "array"}`, `{"type": ["object"]}`, `{"properties": {}}`} {
		expectDescriptionRefused(test, func(description *sdk.Description) { description.ConfigSchema = json.RawMessage(notObject) }, `doesn't have "type": "object"`)
		expectDescriptionRefused(test, func(description *sdk.Description) {
			description.Capabilities[1].InputSchema = json.RawMessage(notObject)
		}, `doesn't have "type": "object"`)
	}
	// AC-6: the restricted compile applies to each schema: a remote $ref, a
	// pattern Go's regexp refuses, and too much nesting.
	expectDescriptionRefused(test, func(description *sdk.Description) {
		description.Capabilities[0].OutputSchema = json.RawMessage(`{"$ref": "https://example.com/schema.json"}`)
	}, `the keyword "$ref"`)
	expectDescriptionRefused(test, func(description *sdk.Description) {
		description.ConfigSchema = json.RawMessage(`{"type": "object", "properties": {"a": {"type": "string", "pattern": "(x)\\1"}}}`)
	}, "isn't a Go regular expression")
	expectDescriptionRefused(test, func(description *sdk.Description) {
		description.Capabilities[1].InputSchema = json.RawMessage(`{"type": "object", "default": ` + strings.Repeat("[", 32) + strings.Repeat("]", 32) + `}`)
	}, "nested deeper than 32 levels")
}

// Panels are opaque to the SDK: one JSON value, no name twice, at most
// 64 KiB.
func TestCheckDescriptionChecksPanels(test *testing.T) {
	expectDescriptionRefused(test, func(description *sdk.Description) { description.Panels = json.RawMessage(`{"panels": [`) }, "the panels aren't valid JSON")
	expectDescriptionRefused(test, func(description *sdk.Description) { description.Panels = json.RawMessage(`{} {}`) }, "the panels aren't valid JSON")
	expectDescriptionRefused(test, func(description *sdk.Description) {
		description.Panels = json.RawMessage(`{"panels": [{"type": "form", "type": "table"}]}`)
	}, "appears twice")
	expectDescriptionRefused(test, func(description *sdk.Description) {
		description.Panels = json.RawMessage(`"` + strings.Repeat("x", sdk.MaximumPanelsSize-1) + `"`)
	}, "65537 bytes, over the 65536-byte limit")
}

// paddedSchema is an object schema of exactly size bytes.
func paddedSchema(size int) json.RawMessage {
	frame := `{"type": "object", "description": ""}`
	return json.RawMessage(`{"type": "object", "description": "` + strings.Repeat("x", size-len(frame)) + `"}`)
}

// AC-1: a whole answer is at most 256 KiB, checked before anything in it is
// parsed.
func TestCheckDescriptionLimitsTheWholeAnswer(test *testing.T) {
	// Exactly 256 KiB passes: three schemas at their own limit, and panels
	// making up the rest.
	atLimit := validDescription()
	atLimit.ConfigSchema = paddedSchema(sdk.MaximumSchemaSize)
	atLimit.Capabilities[0].InputSchema = paddedSchema(sdk.MaximumSchemaSize)
	atLimit.Capabilities[0].OutputSchema = paddedSchema(sdk.MaximumSchemaSize)
	atLimit.Panels = nil
	remaining := sdk.MaximumDescriptionSize - descriptionSize(atLimit)
	atLimit.Panels = json.RawMessage(`"` + strings.Repeat("p", remaining-2) + `"`)
	if size := descriptionSize(atLimit); size != sdk.MaximumDescriptionSize {
		test.Fatalf("the answer is %d bytes", size)
	}
	if _, checkError := CheckDescription(atLimit); checkError != nil {
		test.Errorf("an answer of exactly 256 KiB was refused: %v", checkError)
	}
	atLimit.Version += "1"
	if _, checkError := CheckDescription(atLimit); checkError == nil || !strings.Contains(checkError.Error(), "262145 bytes, over the 262144-byte limit") {
		test.Errorf("an answer one byte over: %v, want the size error", checkError)
	}

	description := validDescription()
	// Five schemas just under 64 KiB each: each would pass alone, together
	// they're over the limit. They aren't valid JSON, which shows they're
	// never parsed.
	nearLimit := json.RawMessage(strings.Repeat("[", sdk.MaximumSchemaSize-1))
	description.ConfigSchema = nearLimit
	description.Capabilities[0].InputSchema = nearLimit
	description.Capabilities[0].OutputSchema = nearLimit
	description.Capabilities[1].InputSchema = nearLimit
	description.Capabilities[1].OutputSchema = nearLimit
	_, checkError := CheckDescription(description)
	if checkError == nil || !strings.Contains(checkError.Error(), "over the 262144-byte limit") {
		test.Errorf("CheckDescription = %v, want the whole answer's size error", checkError)
	}
}
