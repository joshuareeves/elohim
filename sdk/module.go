package sdk

import (
	"context"
	"encoding/json"
	"errors"
)

// ErrUnknownCapability is what Execute returns, or wraps, for a capability
// the module's Description doesn't declare. The plugin adapter carries it
// across the process boundary, so a caller tells it apart with errors.Is in
// either mode.
var ErrUnknownCapability = errors.New("the module has no such capability")

// Module is the contract every agent module implements, first- or
// third-party (docs/specs/m1/module-sdk.md). The agent runs it in process or,
// through the plugin adapter, out of process; the module can't tell which.
// Every call but Events gets a context with a deadline; Events' context is
// cancelled on disable or reconfigure. Payloads are raw JSON described by the
// schemas Describe returns.
//
// The call contract:
//   - A Constructor makes each instance, and the agent makes a fresh one on
//     every enable and every reconfigure, so an instance is configured once.
//   - Describe and Detect may be called before Configure, including on an
//     instance that is never configured (a disabled module).
//   - Configure is called at most once per instance, before Collect, Execute
//     and Events. None of those is called if it fails.
//   - Collect, Execute, Detect and Events may run concurrently, so a module
//     must be safe for concurrent use.
//   - All of a module's own goroutines end by the time the context given to
//     Events is cancelled and Events has returned.
//
// Errors are plain errors. Their text doesn't reach the hub, only a fixed
// reason code does; it must still hold no secrets.
type Module interface {
	// Describe returns what the module is and what it offers. It does no
	// I/O and returns the same answer every time: the agent checks it
	// (sdk/schema CheckDescription) and refuses a module whose answer fails.
	Describe(ctx context.Context) (Description, error)

	// Detect reports whether the module can run on this host, such as
	// whether the service it manages is installed. The hub enables only an
	// available module. It reads the host and changes nothing.
	Detect(ctx context.Context) (Availability, error)

	// Configure gives the module its config, which the agent has checked
	// against the config schema. It returns an error if the module can't
	// run with it (an unreachable endpoint, a key the service refuses). It
	// starts no goroutines: background work belongs in Events.
	Configure(ctx context.Context, config json.RawMessage) error

	// Collect returns the module's metric samples, on the agent's 15-second
	// schedule. The agent puts them in the module's namespace and stamps
	// their time.
	Collect(ctx context.Context) ([]Sample, error)

	// Execute runs the named capability with input, which the agent has
	// checked against the capability's input schema. The result must match
	// the output schema and be at most MaximumOutputSize bytes. A capability
	// the module doesn't declare gets ErrUnknownCapability.
	Execute(ctx context.Context, capability string, input json.RawMessage) (json.RawMessage, error)

	// Events runs the module's background work and reports what happens
	// through emit, which is safe to call from any goroutine until Events
	// returns. It blocks until ctx is cancelled (on disable or reconfigure)
	// or the work fails, and returns only once every goroutine it started
	// has ended. A module with no background work waits for ctx and returns
	// nil.
	Events(ctx context.Context, emit func(Event)) error
}

// Constructor makes a new, unconfigured instance of a module. The agent
// calls it on every enable and every reconfigure, and for Describe and
// Detect, so it must be cheap: no I/O and no goroutines.
type Constructor func() Module

// Description is a module's answer to Describe. It comes from a module, so
// whoever receives it checks it with sdk/schema CheckDescription before using
// any of it. The whole answer is at most MaximumDescriptionSize bytes.
type Description struct {
	// ID names the module and is its metrics namespace (CheckModuleID).
	ID string
	// Title is the module's name as the Modules list shows it: 1 to
	// MaximumTitleSize bytes of UTF-8, with no control characters.
	Title string
	// Version is the module's own version: 1 to MaximumVersionSize bytes of
	// printable ASCII without spaces. It needn't be semver.
	Version string
	// ConfigSchema describes Configure's config, in the restricted JSON
	// Schema subset sdk/schema documents, with type "object" at its root
	// (`{"type":"object"}` for a module with no config).
	ConfigSchema json.RawMessage
	// Capabilities are what Execute can run, at most MaximumCapabilities,
	// each name once.
	Capabilities []Capability
	// Events are the names of the events Events emits (CheckName), at most
	// MaximumEvents, each once.
	Events []string
	// Panels are the module's UI panel declarations, from the core's panel
	// catalog: cards, header actions and a section on the page of each host
	// that it's enabled on, in the form of ModulePanels in the hub's
	// api/screen.schema.json. The SDK only checks that they are one JSON value
	// with no name twice in an object and at most MaximumPanelsSize bytes; the
	// hub checks their format, and shows none of them if anything is wrong.
	// Empty for a module with no panels.
	Panels json.RawMessage
}

// Capability is one operation a module offers through Execute.
type Capability struct {
	// Name is what Execute is called with (CheckName).
	Name string
	// InputSchema describes Execute's input, with type "object" at its root
	// (`{"type":"object"}` for none).
	InputSchema json.RawMessage
	// OutputSchema describes Execute's result.
	OutputSchema json.RawMessage
	// ReadOnly says the capability changes nothing, so a screen may run it
	// as the page loads. Any other capability runs only when the user asks.
	ReadOnly bool
}

// Availability is Detect's answer.
type Availability struct {
	// Available says the module can run on this host.
	Available bool
	// Reason says briefly why it can't, or what it found, for the user.
	Reason string
}

// Sample is one metric value from Collect. It has no namespace and no time:
// the agent stamps both, so a module can neither write core series or another
// module's nor backdate a value.
// The agent drops one that fails CheckSample.
type Sample struct {
	// Name is the series' name within the module's namespace.
	Name string
	// Labels tell apart the series of one name, such as one per container.
	Labels map[string]string
	// Value is the sample's value. It must be finite: the agent refuses NaN
	// and infinities.
	Value float64
}

// Event is something that happened in a module, reported through Events'
// emit. The agent stamps the module and the time.
type Event struct {
	// Name is one of the event names in the module's Description.
	Name string
	// Summary describes it in one line of at most MaximumEventSummarySize
	// bytes.
	Summary string
}
