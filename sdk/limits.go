package sdk

import (
	"errors"
	"fmt"
	"math"
	"regexp"
)

// The contract's size limits, in bytes, which a module meets the same way in
// process and out. The agent's module host applies all of them in both
// modes: the config, input and output limits on each call, the event
// summary's on each event, and the Describe limits through sdk/schema
// CheckDescription. Out of process, the plugin adapter (sdk/plugin) also
// applies the config, input and output limits as it carries a call, and
// bounds every message it receives, but leaves the event summary and the
// Describe answer to the host. The hub applies them to what it sends.
const (
	// MaximumConfigSize caps the config given to Configure.
	MaximumConfigSize = 32 << 10
	// MaximumInputSize caps the input given to Execute.
	MaximumInputSize = 32 << 10
	// MaximumOutputSize caps Execute's result, which may be a list such as
	// every container on a host.
	MaximumOutputSize = 256 << 10
	// MaximumEventSummarySize caps an event's summary.
	MaximumEventSummarySize = 256
	// MaximumReasonSize caps Availability.Reason; the agent replaces a
	// longer one with its own.
	MaximumReasonSize = 256
	// MaximumDescriptionSize caps a whole Describe answer: every string and
	// JSON document in it, added up.
	MaximumDescriptionSize = 256 << 10
	// MaximumSchemaSize caps each schema in a Describe answer, as received.
	MaximumSchemaSize = 64 << 10
	// MaximumPatternSize caps a pattern in a schema. Go's regexp runs in
	// time linear in the text but also in the pattern's size, so a long
	// pattern makes every string checked against it slow.
	MaximumPatternSize = 1 << 10
	// MaximumPanelsSize caps a Describe answer's panel declarations.
	MaximumPanelsSize = 64 << 10
	// MaximumTitleSize caps a module's title.
	MaximumTitleSize = 64
	// MaximumVersionSize caps a module's version.
	MaximumVersionSize = 64
	// MaximumModuleIDSize caps a module ID.
	MaximumModuleIDSize = 32
	// MaximumNameSize caps a capability or event name.
	MaximumNameSize = 64
)

// ErrTooLarge is the error of a call whose payload is over one of the size
// limits above, whichever side found it: the agent's module host in process,
// or the plugin adapter out of process. Compare with errors.Is.
var ErrTooLarge = errors.New("the payload is over the module contract's size limit")

// The contract's count and nesting limits.
const (
	// MaximumCapabilities caps the capabilities one module declares.
	MaximumCapabilities = 64
	// MaximumEvents caps the event names one module declares.
	MaximumEvents = 64
	// MaximumEnumValues caps an enum in a schema, whose values must be
	// strings. Each value checked against an enum is compared with every one
	// of its values, and the library compares numbers slowly (about 0.5 µs
	// each), so a long numeric enum made one payload cost over a minute.
	MaximumEnumValues = 64
	// MaximumRequiredNames caps the names in a schema's required. Each object
	// checked against it is looked at once for every name, and the library
	// lists the ones it misses, so a list as long as a schema can hold made
	// one 64 KiB payload of empty objects cost 6 seconds and 7.6 GB of memory.
	MaximumRequiredNames = 64
	// MaximumPatternInstructions caps the program a schema's pattern
	// compiles to in Go's regexp, whose matching costs the text's length
	// times the program's: repetition makes a pattern within
	// MaximumPatternSize a program of a million instructions.
	MaximumPatternInstructions = 500
	// MaximumSchemaDepth caps the nesting of a schema, and of a payload
	// checked against one: objects and arrays both count, the root is level
	// 1, and each level of object property costs two (the properties object
	// and the property's schema).
	MaximumSchemaDepth = 32
)

// The limits on Collect's answer, which the agent applies before a sample
// joins its metrics stream: it drops a sample that breaks one (CheckSample),
// and refuses a whole answer of more than MaximumSamplesPerCollect samples.
// They're the agent protocol's limits on a sample
// (internal/shared/agentprotocol takes its values from these), so within its
// major version they may only be loosened: older agents keep to these.
const (
	// MaximumSamplesPerCollect caps one Collect answer.
	MaximumSamplesPerCollect = 2000
	// MaximumSampleNameSize caps a sample's name.
	MaximumSampleNameSize = 128
	// MaximumSampleLabels caps the labels of one sample.
	MaximumSampleLabels = 8
	// MaximumLabelNameSize caps a label's name.
	MaximumLabelNameSize = 64
	// MaximumLabelValueSize caps a label's value, in bytes of UTF-8. The
	// shortest is one byte.
	MaximumLabelValueSize = 256
)

// SampleNamePattern is the form of a sample's name and of its labels' names.
const SampleNamePattern = `^[a-z_][a-z0-9_]*$`

// ModuleIDPattern is the form of a module ID. api/screen.schema.json's
// ModuleID repeats it, and a hub test keeps the two equal.
const ModuleIDPattern = `^[a-z][a-z0-9_]{0,31}$`

// NamePattern is the form of a capability or event name.
// api/screen.schema.json's Name repeats it, and a hub test keeps the two
// equal.
const NamePattern = `^[a-z][a-z0-9_]{0,63}$`

// CoreModuleID is reserved: it's the core collector's metrics namespace, and
// the module the agent's own events about modules come from. No module may
// use it.
const CoreModuleID = "core"

var (
	moduleIDExpression   = regexp.MustCompile(ModuleIDPattern)
	nameExpression       = regexp.MustCompile(NamePattern)
	sampleNameExpression = regexp.MustCompile(SampleNamePattern)
)

// CheckModuleID returns why id can't be a module's ID, or nil: it must match
// ModuleIDPattern and not be CoreModuleID. Use it on any module ID from
// outside the process (a Describe answer, an API path) before it's used as a
// key or a namespace.
func CheckModuleID(id string) error {
	if id == CoreModuleID {
		return fmt.Errorf("the module ID %q is reserved for the agent's core", id)
	}
	return checkIdentifier("module ID", id, MaximumModuleIDSize, moduleIDExpression)
}

// CheckName returns why name can't be a capability's or an event's name, or
// nil: it must match NamePattern.
func CheckName(name string) error {
	return checkIdentifier("name", name, MaximumNameSize, nameExpression)
}

// checkIdentifier checks value's length before its pattern, so a hostile
// value is neither matched nor quoted whole in the error.
func checkIdentifier(kind, value string, maximumSize int, pattern *regexp.Regexp) error {
	if len(value) > maximumSize {
		return fmt.Errorf("the %s is %d bytes, over the %d-byte limit", kind, len(value), maximumSize)
	}
	if !pattern.MatchString(value) {
		return fmt.Errorf("the %s %q doesn't match %s", kind, value, pattern.String())
	}
	return nil
}

// CheckSample returns why sample can't be in a Collect answer, or nil: its
// name and each label's name must match SampleNamePattern, it has at most
// MaximumSampleLabels labels, each value is 1 to MaximumLabelValueSize bytes
// with no character IsForbiddenTextCharacter refuses, and its value is
// finite. The agent drops a sample that fails; a module's author, or its
// tests (sdk/conformance), can check one before.
func CheckSample(sample Sample) error {
	if checkError := checkIdentifier("sample name", sample.Name, MaximumSampleNameSize, sampleNameExpression); checkError != nil {
		return checkError
	}
	if len(sample.Labels) > MaximumSampleLabels {
		return fmt.Errorf("the sample %s has %d labels, over the limit of %d", sample.Name, len(sample.Labels), MaximumSampleLabels)
	}
	for labelName, labelValue := range sample.Labels {
		if checkError := checkIdentifier("label name", labelName, MaximumLabelNameSize, sampleNameExpression); checkError != nil {
			return fmt.Errorf("the sample %s: %w", sample.Name, checkError)
		}
		if checkError := checkLabelValue(labelValue); checkError != nil {
			return fmt.Errorf("the sample %s, label %s: %w", sample.Name, labelName, checkError)
		}
	}
	if math.IsNaN(sample.Value) || math.IsInf(sample.Value, 0) {
		return fmt.Errorf("the sample %s has the value %v, which isn't finite", sample.Name, sample.Value)
	}
	return nil
}

// checkLabelValue returns why value can't be a label's value, or nil. It
// doesn't quote the value.
func checkLabelValue(value string) error {
	if value == "" {
		return errors.New("the value is empty")
	}
	if len(value) > MaximumLabelValueSize {
		return fmt.Errorf("the value is %d bytes, over the %d-byte limit", len(value), MaximumLabelValueSize)
	}
	for _, character := range value {
		if IsForbiddenTextCharacter(character) {
			return fmt.Errorf("the value holds the character %U, which isn't allowed", character)
		}
	}
	return nil
}
