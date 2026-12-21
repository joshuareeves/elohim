package sdk

import (
	"errors"
	"fmt"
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
	moduleIDExpression = regexp.MustCompile(ModuleIDPattern)
	nameExpression     = regexp.MustCompile(NamePattern)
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
