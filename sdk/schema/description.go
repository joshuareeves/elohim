package schema

import (
	"errors"
	"fmt"
	"unicode/utf8"

	"elohim/sdk"
	"elohim/sdk/strictjson"
)

// Contract is a Describe answer that passed CheckDescription, with its
// schemas compiled: what the agent and the hub check a module's config,
// calls and events against.
type Contract struct {
	// Config checks Configure's config.
	Config *Schema
	// Capabilities are the module's capabilities, by name.
	Capabilities map[string]Capability
	// Events are the event names the module declares.
	Events map[string]struct{}
}

// Capability is one checked capability of a Contract.
type Capability struct {
	// Input checks Execute's input.
	Input *Schema
	// Output checks Execute's result.
	Output *Schema
	// ReadOnly is the capability's sdk.Capability.ReadOnly.
	ReadOnly bool
}

// CheckDescription checks a module's Describe answer, which is hostile like
// anything a module sends, and compiles its schemas. Call it on every answer
// before using any of it: the agent before running the module, the hub
// before storing or showing it. It refuses an answer over
// sdk.MaximumDescriptionSize in all; an invalid ID (sdk.CheckModuleID),
// title or version; a schema that's missing or that Compile refuses; a
// config or input schema without type "object" at its root; more than
// sdk.MaximumCapabilities capabilities or sdk.MaximumEvents event names, an
// invalid name (sdk.CheckName) or one name twice; and panels that aren't one
// JSON value with no name twice in an object, or are over
// sdk.MaximumPanelsSize. The error says why, in at most 4 KiB. It may quote
// the answer, so it's for the caller only: return it or show it as the
// module's state, never log or audit it.
func CheckDescription(description sdk.Description) (*Contract, error) {
	contract, checkError := checkDescription(description)
	if checkError != nil {
		return nil, boundedError(checkError)
	}
	return contract, nil
}

// checkDescription is CheckDescription without the bound on its errors. The
// cheap checks come first, so an oversized answer costs no parsing.
func checkDescription(description sdk.Description) (*Contract, error) {
	if len(description.Capabilities) > sdk.MaximumCapabilities {
		return nil, fmt.Errorf("the module declares %d capabilities, over the limit of %d", len(description.Capabilities), sdk.MaximumCapabilities)
	}
	if len(description.Events) > sdk.MaximumEvents {
		return nil, fmt.Errorf("the module declares %d event names, over the limit of %d", len(description.Events), sdk.MaximumEvents)
	}
	if size := descriptionSize(description); size > sdk.MaximumDescriptionSize {
		return nil, fmt.Errorf("the Describe answer is %d bytes, over the %d-byte limit", size, sdk.MaximumDescriptionSize)
	}
	if idError := sdk.CheckModuleID(description.ID); idError != nil {
		return nil, idError
	}
	if titleError := checkTitle(description.Title); titleError != nil {
		return nil, titleError
	}
	if versionError := checkVersion(description.Version); versionError != nil {
		return nil, versionError
	}
	config, configError := compileObjectSchema(description.ConfigSchema)
	if configError != nil {
		return nil, fmt.Errorf("the config schema: %w", configError)
	}
	capabilities, capabilitiesError := checkCapabilities(description.Capabilities)
	if capabilitiesError != nil {
		return nil, capabilitiesError
	}
	events := make(map[string]struct{}, len(description.Events))
	for _, event := range description.Events {
		if nameError := sdk.CheckName(event); nameError != nil {
			return nil, fmt.Errorf("an event: %w", nameError)
		}
		if _, seen := events[event]; seen {
			return nil, fmt.Errorf("the event name %q is declared twice", event)
		}
		events[event] = struct{}{}
	}
	if panelsError := checkPanels(description.Panels); panelsError != nil {
		return nil, panelsError
	}
	return &Contract{Config: config, Capabilities: capabilities, Events: events}, nil
}

// descriptionSize adds up the bytes of every string and JSON document in
// description: the size of the answer, whatever carried it.
func descriptionSize(description sdk.Description) int {
	size := len(description.ID) + len(description.Title) + len(description.Version) +
		len(description.ConfigSchema) + len(description.Panels)
	for _, capability := range description.Capabilities {
		size += len(capability.Name) + len(capability.InputSchema) + len(capability.OutputSchema)
	}
	for _, event := range description.Events {
		size += len(event)
	}
	return size
}

// checkTitle returns why title can't be a module's title, or nil. The
// Modules list shows it as text, but it's still bounded, kept to one line,
// and free of characters that could hide or reorder it.
func checkTitle(title string) error {
	if title == "" || len(title) > sdk.MaximumTitleSize {
		return fmt.Errorf("the title is %d bytes, not between 1 and %d", len(title), sdk.MaximumTitleSize)
	}
	if !utf8.ValidString(title) {
		return errors.New("the title isn't valid UTF-8")
	}
	for _, character := range title {
		if sdk.IsForbiddenTextCharacter(character) {
			return fmt.Errorf("the title %q has a control or format character or a line or paragraph separator", title)
		}
	}
	return nil
}

// checkVersion returns why version can't be a module's version, or nil.
func checkVersion(version string) error {
	if version == "" || len(version) > sdk.MaximumVersionSize {
		return fmt.Errorf("the version is %d bytes, not between 1 and %d", len(version), sdk.MaximumVersionSize)
	}
	for index := range len(version) {
		// Printable ASCII without the space: '!' to '~'.
		if version[index] < '!' || version[index] > '~' {
			return fmt.Errorf("the version %q isn't printable ASCII without spaces", version)
		}
	}
	return nil
}

// checkCapabilities checks each capability's name and schemas, and that no
// name comes twice.
func checkCapabilities(declared []sdk.Capability) (map[string]Capability, error) {
	capabilities := make(map[string]Capability, len(declared))
	for _, capability := range declared {
		if nameError := sdk.CheckName(capability.Name); nameError != nil {
			return nil, fmt.Errorf("a capability: %w", nameError)
		}
		if _, seen := capabilities[capability.Name]; seen {
			return nil, fmt.Errorf("the capability %q is declared twice", capability.Name)
		}
		input, inputError := compileObjectSchema(capability.InputSchema)
		if inputError != nil {
			return nil, fmt.Errorf("the capability %q's input schema: %w", capability.Name, inputError)
		}
		output, outputError := compileRequired(capability.OutputSchema)
		if outputError != nil {
			return nil, fmt.Errorf("the capability %q's output schema: %w", capability.Name, outputError)
		}
		capabilities[capability.Name] = Capability{Input: input, Output: output, ReadOnly: capability.ReadOnly}
	}
	return capabilities, nil
}

// compileObjectSchema compiles a schema for an object payload (config and
// input), which must say so at its root.
func compileObjectSchema(document []byte) (*Schema, error) {
	if len(document) == 0 {
		return nil, errors.New(`it's missing; {"type":"object"} declares none`)
	}
	compiled, root, compileError := compile(document)
	if compileError != nil {
		return nil, compileError
	}
	if root["type"] != "object" {
		return nil, errors.New(`its root doesn't have "type": "object"`)
	}
	return compiled, nil
}

// compileRequired compiles a schema that must be present.
func compileRequired(document []byte) (*Schema, error) {
	if len(document) == 0 {
		return nil, errors.New("it's missing")
	}
	compiled, _, compileError := compile(document)
	if compileError != nil {
		return nil, compileError
	}
	return compiled, nil
}

// checkPanels checks only what the SDK owns of the panel declarations: their
// size, and that they're one JSON value with no name twice in an object. The
// hub's screen validator checks their format.
func checkPanels(panels []byte) error {
	if len(panels) == 0 {
		return nil
	}
	if len(panels) > sdk.MaximumPanelsSize {
		return fmt.Errorf("the panels are %d bytes, over the %d-byte limit", len(panels), sdk.MaximumPanelsSize)
	}
	if _, parseError := strictjson.Parse(panels); parseError != nil {
		return fmt.Errorf("the panels aren't valid JSON: %w", parseError)
	}
	return nil
}
