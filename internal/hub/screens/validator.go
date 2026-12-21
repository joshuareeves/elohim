// Package screens holds screen declarations: the core screens embedded in the
// hub, and the checks every declaration passes before the hub serves it, core
// or module (docs/specs/m1/ui-shell.md). A declaration must match
// api/screen.schema.json, and its bindings and live topics must name things
// that exist and that its author may use.
package screens

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"elohim/api"
	"elohim/internal/shared/metrics"
	"elohim/sdk/schema"
	"elohim/sdk/strictjson"
)

// maxDeclarationSize caps a declaration, in bytes, before it's parsed: module
// declarations come from agents and are hostile until checked. The schema
// bounds counts and lengths; this bounds the whole, options included. The
// largest M1 screen is a few KiB.
const maxDeclarationSize = 256 << 10

// maxReasonSize caps the text of a rejection, in bytes. Reasons quote what
// the module sent and end up in the API (the module's state), so they're
// bounded however much a module sends.
const maxReasonSize = 4 << 10

// maxReportedProblems caps how many problems with a declaration's panels a
// rejection describes. It's as many as schema.FirstFaults describes of those
// with the schema.
const maxReportedProblems = 8

// screenSchemaURL names screen.schema.json inside the compiler; it appears in
// schema errors, and is never fetched.
const screenSchemaURL = "urn:elohim:api:screen.schema.json"

// Binding kinds and live topics, as screen.schema.json spells them.
const (
	kindAPI        = "api"
	kindCapability = "capability"

	topicFleet        = "fleet"
	topicMachineState = "machineState"
	topicModuleEvents = "moduleEvents"
)

// headerActionPanelType is the button in the header of a page.
const headerActionPanelType = "headerAction"

// actionPanelTypes are the panel types that run a capability only when
// clicked: every other type runs its binding as the page loads.
var actionPanelTypes = map[string]struct{}{
	"form":                {},
	headerActionPanelType: {},
}

// internalPanelTypes are the catalog types only core screens may use
// (ARCHITECTURE.md §8): they can change freely, so no module may depend on
// them.
var internalPanelTypes = map[string]struct{}{
	"hostList":            {},
	"hostHeader":          {},
	"hostBanners":         {},
	"hostEnrollment":      {},
	"hostToken":           {},
	"overview":            {},
	"groupedTemperatures": {},
	"diskUsage":           {},
}

// detailPanelType is the panel type of every chart in a panel's details.
const detailPanelType = "chart"

// Module is what a module says about itself in Describe, which bounds what
// its screens may bind to: its own capabilities, the metrics in its namespace
// (its ID) and its own events. It comes from an agent, so its ID is checked
// too.
type Module struct {
	// ID is the module's ID, which is also its metrics namespace.
	ID string
	// Capabilities are the capabilities the module provides, by name.
	Capabilities map[string]Capability
	// Events are the names of the events the module declares it emits.
	Events map[string]struct{}
}

// Capability is what the module declares about one of its capabilities.
type Capability struct {
	// ReadOnly says the capability changes nothing, so a screen may run it
	// as a panel's data source when the page loads. Any other capability
	// runs only from a form or header action, when clicked.
	ReadOnly bool
}

// Validator checks screen declarations against api/screen.schema.json and
// their bindings. It's safe for concurrent use. Create one with NewValidator
// and keep it: compiling the schema is the expensive part.
type Validator struct {
	screenSchema   *jsonschema.Schema
	moduleIDSchema *jsonschema.Schema
}

// NewValidator compiles the embedded screen schema. An error means the
// schema itself is broken, which task check catches before a build ships.
func NewValidator() (*Validator, error) {
	document, parseError := strictjson.Parse(api.ScreenSchema())
	if parseError != nil {
		return nil, fmt.Errorf("decoding the screen schema: %w", parseError)
	}
	compiler := jsonschema.NewCompiler()
	if addError := compiler.AddResource(screenSchemaURL, document); addError != nil {
		return nil, fmt.Errorf("loading the screen schema: %w", addError)
	}
	screenSchema, compileError := compiler.Compile(screenSchemaURL)
	if compileError != nil {
		return nil, fmt.Errorf("compiling the screen schema: %w", compileError)
	}
	moduleIDSchema, compileModuleIDError := compiler.Compile(screenSchemaURL + "#/$defs/ModuleID")
	if compileModuleIDError != nil {
		return nil, fmt.Errorf("compiling the screen schema's module ID: %w", compileModuleIDError)
	}
	return &Validator{screenSchema: screenSchema, moduleIDSchema: moduleIDSchema}, nil
}

// ValidateModule checks a screen declaration a module returned from Describe,
// before the hub serves any of it. The declaration must be JSON with no name
// twice in an object, match the schema, and use only public panel types. Its
// bindings and live topics must stay within the module's scope: its own
// capabilities, series in its own namespace and its own events, on the
// machine the page's route names (never a fixed one). Only a form or header
// action may bind to a capability that isn't read-only. API operations, also
// those that a form stores its values with, machine state, the fleet, links to
// other pages, the page of an object and groups of sections are the core's.
//
// It returns the declaration to serve: the checked one, re-encoded, so the
// UI never gets bytes another parser might read differently. Otherwise the
// error says why, in words fit for the module's state in the API: the first
// maxReportedProblems problems, cut to at most maxReasonSize bytes. The caller
// rejects the declaration whole rather than serve the valid part of it.
func (validator *Validator) ValidateModule(declaration []byte, module Module) ([]byte, error) {
	validated, validateError := validator.validateModule(declaration, module)
	if validateError != nil {
		return nil, boundedReason(validateError)
	}
	return validated, nil
}

func (validator *Validator) validateModule(declaration []byte, module Module) ([]byte, error) {
	if moduleIDError := validator.moduleIDSchema.Validate(module.ID); moduleIDError != nil {
		return nil, fmt.Errorf("the module ID isn't valid: %w", moduleIDError)
	}
	parsed, canonical, parseError := validator.parse(declaration)
	if parseError != nil {
		return nil, parseError
	}
	if checkError := checkPanels(parsed, moduleRules{module: module}); checkError != nil {
		return nil, checkError
	}
	return canonical, nil
}

// validateCore checks a core screen declaration: the schema, and bindings
// and live topics that name an operation in operations (the HTTP method of each
// operation of api/openapi.yaml, by operation ID) or a known core series. Core screens may use every panel
// type, bind to any API operation and name a fixed machine. Core
// declarations are embedded in the hub, so task check runs this over each
// of them (core_test.go).
func (validator *Validator) validateCore(declaration []byte, operations map[string]string) error {
	parsed, _, parseError := validator.parse(declaration)
	if parseError != nil {
		return parseError
	}
	return checkPanels(parsed, coreRules{operations: operations})
}

// boundedReason cuts a rejection's text to maxReasonSize bytes, on a
// character boundary.
func boundedReason(rejection error) error {
	reason := rejection.Error()
	if len(reason) <= maxReasonSize {
		return rejection
	}
	const marker = " … (cut)"
	cut := maxReasonSize - len(marker)
	for cut > 0 && !utf8.RuneStart(reason[cut]) {
		cut--
	}
	return errors.New(reason[:cut] + marker)
}

// screen is the part of a declaration the binding checks read. The schema
// has already checked the whole.
type screen struct {
	Object   *screenObject `json:"object"`
	Sections []section     `json:"sections"`
}

// screenObject is what makes a screen the page of one object.
type screenObject struct {
	Header  panel   `json:"header"`
	Banners []panel `json:"banners"`
}

type section struct {
	ID             string  `json:"id"`
	Group          string  `json:"group"`
	HasRangePicker bool    `json:"hasRangePicker"`
	Panels         []panel `json:"panels"`
}

type panel struct {
	ID      string        `json:"id"`
	Type    string        `json:"type"`
	Options *panelOptions `json:"options"`
	Binding *binding      `json:"binding"`
	Live    *liveUpdates  `json:"live"`
	// Details are more charts in the panel's card. The schema gives them no
	// type, since each is a detailPanelType, and no details of their own.
	Details []panel `json:"details"`
}

// panelOptions holds the options that name somewhere else, which are scoped
// like bindings (docs/specs/m1/ui-shell.md: options hold presentation and
// JSON pointers only, except these). The schema checks each type's options
// in full.
type panelOptions struct {
	// Action is a link to another page, as a header action or a banner's
	// fix.
	Action *linkAction `json:"action"`
	// ThresholdsOf is the meter whose thresholds a chart gets from the hub.
	ThresholdsOf string `json:"thresholdsOf"`
	// TotalSeries is the one of a chart's bound series that the others are
	// shown as ratios of.
	TotalSeries string `json:"totalSeries"`
	// Stored makes a form one that changes what the hub stores.
	Stored *storedForm `json:"stored"`
	// Schema has a form's fields.
	Schema formSchema `json:"schema"`
}

// storedForm names the operation that stores a form's values, and has the
// choices of its fields, by the field's name.
type storedForm struct {
	Operation string                     `json:"operation"`
	Conflict  *storedConflict            `json:"conflict"`
	Choices   map[string]json.RawMessage `json:"choices"`
}

// storedConflict names the field that a form's message for a conflict shows at.
type storedConflict struct {
	Field string `json:"field"`
}

type formSchema struct {
	Properties map[string]json.RawMessage `json:"properties"`
}

type linkAction struct {
	To string `json:"to"`
}

// binding holds the fields of every binding kind; the schema allows each
// kind only its own.
type binding struct {
	Kind       string         `json:"kind"`
	Operation  string         `json:"operation"`
	Module     string         `json:"module"`
	Capability string         `json:"capability"`
	Series     []string       `json:"series"`
	Range      string         `json:"range"`
	Machine    *machineSource `json:"machine"`
}

// liveUpdates holds the fields of every live topic; the schema allows each
// topic only its own.
type liveUpdates struct {
	Topic   string         `json:"topic"`
	Series  []string       `json:"series"`
	Module  string         `json:"module"`
	Event   string         `json:"event"`
	Machine *machineSource `json:"machine"`
}

// machineSource says where a machine comes from. Only a fixed machine
// matters to the checks: the schema allows a route parameter or a value.
type machineSource struct {
	Value *string `json:"value"`
}

// isFixed reports whether source names a fixed machine rather than the
// route's. A binding without a machine has none to fix.
func (source *machineSource) isFixed() bool {
	return source != nil && source.Value != nil
}

// parse checks a declaration's size, its names, and its match with the
// schema. It returns what the binding checks need, and the declaration
// re-encoded from the checked document.
func (validator *Validator) parse(declaration []byte) (screen, []byte, error) {
	if len(declaration) > maxDeclarationSize {
		return screen{}, nil, fmt.Errorf("the declaration is %d bytes, over the %d-byte limit", len(declaration), maxDeclarationSize)
	}
	instance, parseError := strictjson.Parse(declaration)
	if parseError != nil {
		return screen{}, nil, fmt.Errorf("the declaration isn't valid JSON: %w", parseError)
	}
	if schemaError := validator.screenSchema.Validate(instance); schemaError != nil {
		return screen{}, nil, fmt.Errorf("the declaration doesn't match the screen schema: %w", schema.FirstFaults(schemaError))
	}
	canonical, marshalError := json.Marshal(instance)
	if marshalError != nil {
		// instance holds only what JSON decoding produces, which encodes.
		return screen{}, nil, fmt.Errorf("re-encoding a checked declaration: %w", marshalError)
	}
	var parsed screen
	if unmarshalError := json.Unmarshal(canonical, &parsed); unmarshalError != nil {
		// canonical was just encoded from a document that matched the
		// schema, so this is a bug.
		return screen{}, nil, fmt.Errorf("decoding a checked declaration: %w", unmarshalError)
	}
	return parsed, canonical, nil
}

// bindingRules decide which panel types, bindings and live topics a
// declaration's author may use: the core, or one module.
type bindingRules interface {
	// checkObject returns why a screen can't be the page of an object, or nil.
	checkObject() error
	// checkGroup returns why a section can't stand under a group, or nil.
	checkGroup() error
	// checkPanelType returns why panelType isn't allowed, or nil.
	checkPanelType(panelType string) error
	// checkBinding returns why the binding isn't allowed on a panel of
	// panelType, or nil.
	checkBinding(panelType string, panelBinding binding) error
	// checkLive returns why the live topic isn't allowed, or nil.
	checkLive(updates liveUpdates) error
	// checkOptions returns why the options that name somewhere else (links,
	// the hub's thresholds, where a form stores its values) aren't allowed, or
	// nil.
	checkOptions(options panelOptions) error
}

// checkPanels checks section and panel IDs for uniqueness, and the object that
// the screen is the page of, every section's group and every panel against
// rules. On an object's page it rejects header actions too: the object's header
// has no place for them, so they'd never show. On any other it rejects forms for
// stored values, which need the Save bar of an object's page; on an object's
// page it rejects a second one, since the page has one Save bar. It reports the
// first maxReportedProblems problems, not just one, so a module author can fix
// them together.
func checkPanels(parsed screen, rules bindingRules) error {
	var problems []error
	sectionIDs := make(map[string]struct{}, len(parsed.Sections))
	panelIDs := map[string]struct{}{}
	storedFormID := ""
	checkAll := func(panels []panel, hasRangePicker bool) {
		for _, checked := range panels {
			problems = append(problems, checkPanel(checked, hasRangePicker, panelIDs, rules)...)
			if parsed.Object != nil && checked.Type == headerActionPanelType {
				problems = append(problems, fmt.Errorf("panel %q: is a header action, which an object's page doesn't show", checked.ID))
			}
			if checked.Options != nil && checked.Options.Stored != nil {
				switch {
				case parsed.Object == nil:
					problems = append(problems, fmt.Errorf("panel %q: is a form for stored values, which only an object's page can save", checked.ID))
				case storedFormID != "":
					problems = append(problems, fmt.Errorf("panel %q: is a second form for stored values beside %q, and an object's page saves one", checked.ID, storedFormID))
				default:
					storedFormID = checked.ID
				}
			}
			for _, detail := range checked.Details {
				detail.Type = detailPanelType
				problems = append(problems, checkPanel(detail, hasRangePicker, panelIDs, rules)...)
			}
		}
	}
	if parsed.Object != nil {
		if objectError := rules.checkObject(); objectError != nil {
			problems = append(problems, objectError)
		}
		checkAll([]panel{parsed.Object.Header}, false)
		checkAll(parsed.Object.Banners, false)
	}
	for _, screenSection := range parsed.Sections {
		if _, duplicate := sectionIDs[screenSection.ID]; duplicate {
			problems = append(problems, fmt.Errorf("section %q: another section has the same ID", screenSection.ID))
		}
		sectionIDs[screenSection.ID] = struct{}{}
		if screenSection.Group != "" {
			if groupError := rules.checkGroup(); groupError != nil {
				problems = append(problems, fmt.Errorf("section %q: %w", screenSection.ID, groupError))
			}
		}
		checkAll(screenSection.Panels, screenSection.HasRangePicker)
	}
	return errors.Join(problems[:min(len(problems), maxReportedProblems)]...)
}

// joinedError is what errors.Join returns.
type joinedError interface {
	error
	Unwrap() []error
}

// checkPanel returns every problem of one panel, but not those of its
// details. It adds the panel's ID to panelIDs, which holds those of the
// screen's panels so far.
func checkPanel(checked panel, hasRangePicker bool, panelIDs map[string]struct{}, rules bindingRules) []error {
	var problems []error
	report := func(problem error) {
		if problem == nil {
			return
		}
		singleProblems := []error{problem}
		// The rules join the problems of one binding, topic or set of options.
		if joinedProblem, isJoined := errors.AsType[joinedError](problem); isJoined {
			singleProblems = joinedProblem.Unwrap()
		}
		for _, singleProblem := range singleProblems {
			problems = append(problems, fmt.Errorf("panel %q: %w", checked.ID, singleProblem))
		}
	}
	if _, duplicate := panelIDs[checked.ID]; duplicate {
		report(errors.New("another panel has the same ID"))
	}
	panelIDs[checked.ID] = struct{}{}
	report(rules.checkPanelType(checked.Type))
	if checked.Binding != nil {
		report(rules.checkBinding(checked.Type, *checked.Binding))
		if hasRangePicker && checked.Binding.Range != "" {
			report(errors.New("has a range of its own, in a section whose range picker decides it"))
		}
	}
	if checked.Live != nil {
		report(rules.checkLive(*checked.Live))
	}
	if checked.Options != nil {
		report(rules.checkOptions(*checked.Options))
		report(checkTotal(checked.Options.TotalSeries, checked.Binding))
	}
	return problems
}

// checkTotal returns why a chart can't show its series as ratios of
// totalSeries, or nil: the total has to be bound, beside something that it's
// the total of.
func checkTotal(totalSeries string, chartBinding *binding) error {
	if totalSeries == "" {
		return nil
	}
	// The schema allows no series twice.
	if chartBinding == nil || len(chartBinding.Series) < 2 || !slices.Contains(chartBinding.Series, totalSeries) {
		return fmt.Errorf("shows its series as ratios of %q, so it has to bind to that and at least one other", totalSeries)
	}
	return nil
}

// coreRules allow every panel type, any API operation and fixed machines,
// and check that each binding names something that exists.
type coreRules struct {
	// operations has the HTTP method of each, by operationId.
	operations map[string]string
}

func (coreRules) checkObject() error {
	return nil
}

func (coreRules) checkGroup() error {
	return nil
}

func (coreRules) checkPanelType(string) error {
	return nil
}

func (rules coreRules) checkBinding(_ string, panelBinding binding) error {
	var problems []error
	switch panelBinding.Kind {
	case kindAPI:
		if _, found := rules.operations[panelBinding.Operation]; !found {
			problems = append(problems, fmt.Errorf("binds to API operation %q, which api/openapi.yaml doesn't define", panelBinding.Operation))
		}
	case kindCapability:
		problems = append(problems, errors.New("binds to a module capability: core screens bind to API operations instead"))
	}
	problems = append(problems, checkCoreSeries("binds to", panelBinding.Series)...)
	return errors.Join(problems...)
}

func (coreRules) checkLive(updates liveUpdates) error {
	return errors.Join(checkCoreSeries("follows", updates.Series)...)
}

// checkOptions allows the core's links and the hub's thresholds: the schema
// keeps the links to paths in the UI, never another site. A form that stores
// its values has to name a PATCH operation, which the UI saves with, and its
// choices and its conflict's message have to be at fields of its own.
func (rules coreRules) checkOptions(options panelOptions) error {
	stored := options.Stored
	if stored == nil {
		return nil
	}
	var problems []error
	method, found := rules.operations[stored.Operation]
	switch {
	case !found:
		problems = append(problems, fmt.Errorf("stores its values with API operation %q, which api/openapi.yaml doesn't define", stored.Operation))
	case method != "patch":
		problems = append(problems, fmt.Errorf("stores its values with API operation %q, which is a %s, not a patch", stored.Operation, method))
	}
	for fieldName := range stored.Choices {
		if _, isField := options.Schema.Properties[fieldName]; !isField {
			problems = append(problems, fmt.Errorf("has choices for %q, which isn't one of its fields", fieldName))
		}
	}
	if stored.Conflict != nil {
		if _, isField := options.Schema.Properties[stored.Conflict.Field]; !isField {
			problems = append(problems, fmt.Errorf("says a conflict at %q, which isn't one of its fields", stored.Conflict.Field))
		}
	}
	return errors.Join(problems...)
}

// checkCoreSeries returns a problem for each of series that isn't a known
// core series. verb says what the panel does with it.
func checkCoreSeries(verb string, series []string) []error {
	var problems []error
	for _, seriesName := range series {
		namespace, name, _ := strings.Cut(seriesName, ".") // the schema requires the dot
		if namespace != metrics.CoreNamespace || !metrics.IsCoreSeries(name) {
			problems = append(problems, fmt.Errorf("%s series %q, which isn't a core series", verb, seriesName))
		}
	}
	return problems
}

// moduleRules confine a module's screens to public panel types, and to the
// module's own capabilities, metrics namespace and events on the route's
// machine.
type moduleRules struct {
	module Module
}

// checkObject rejects the page of an object: its header and the object it's
// about are the core's, and it links to a list, which is another page.
func (moduleRules) checkObject() error {
	return errors.New("the screen is the page of an object, which only core screens may be")
}

// checkGroup rejects a group: allowing modules one later is compatible, taking
// it away again isn't.
func (moduleRules) checkGroup() error {
	return errors.New("stands under a group, which only core screens may use")
}

func (moduleRules) checkPanelType(panelType string) error {
	if _, isInternal := internalPanelTypes[panelType]; isInternal {
		return fmt.Errorf("uses panel type %q, which only core screens may use", panelType)
	}
	return nil
}

func (rules moduleRules) checkBinding(panelType string, panelBinding binding) error {
	var problems []error
	switch panelBinding.Kind {
	case kindAPI:
		problems = append(problems, fmt.Errorf("binds to API operation %q: a module binds only to its own capabilities, metrics and events", panelBinding.Operation))
	case kindCapability:
		if capabilityError := rules.checkCapability(panelType, panelBinding); capabilityError != nil {
			problems = append(problems, capabilityError)
		}
	}
	problems = append(problems, rules.checkOwnSeries("binds to", panelBinding.Series)...)
	if panelBinding.Machine.isFixed() {
		problems = append(problems, errors.New("binds to a fixed machine: a module's screen takes the machine from the page's route"))
	}
	return errors.Join(problems...)
}

func (rules moduleRules) checkLive(updates liveUpdates) error {
	problems := rules.checkOwnSeries("follows", updates.Series)
	switch updates.Topic {
	case topicFleet:
		problems = append(problems, errors.New("follows the fleet, which only core screens may"))
	case topicMachineState:
		problems = append(problems, errors.New("follows machine state, which only core screens may"))
	case topicModuleEvents:
		problems = append(problems, rules.checkOwnEvents(updates)...)
	}
	if updates.Machine.isFixed() {
		problems = append(problems, errors.New("follows a fixed machine: a module's screen takes the machine from the page's route"))
	}
	return errors.Join(problems...)
}

// checkCapability allows a binding to one of the module's own declared
// capabilities, and a data panel only to a read-only one: a data panel runs
// its binding whenever the page loads, so it mustn't change anything.
func (rules moduleRules) checkCapability(panelType string, panelBinding binding) error {
	if panelBinding.Module != rules.module.ID {
		return fmt.Errorf("binds to a capability of module %q, not its own", panelBinding.Module)
	}
	capability, declared := rules.module.Capabilities[panelBinding.Capability]
	if !declared {
		return fmt.Errorf("binds to capability %q, which the module doesn't declare", panelBinding.Capability)
	}
	if _, isAction := actionPanelTypes[panelType]; !isAction && !capability.ReadOnly {
		return fmt.Errorf("shows capability %q as data, which runs it on every load, but it isn't read-only: only a form or header action may run it, when clicked", panelBinding.Capability)
	}
	return nil
}

// checkOptions rejects links, the hub's thresholds and forms that store their
// values in the hub: a module's panels reach only its own capabilities, metrics
// and events, and neither a link to another page of the UI nor the core's
// meters or operations is one of those. Allowing them later is backward
// compatible; taking them away from the module contract wouldn't be.
func (moduleRules) checkOptions(options panelOptions) error {
	var problems []error
	if options.Action != nil {
		problems = append(problems, fmt.Errorf("links to %q: only core screens link to other pages", options.Action.To))
	}
	if options.ThresholdsOf != "" {
		problems = append(problems, fmt.Errorf("draws the hub's thresholds of %q: a module's chart declares its own", options.ThresholdsOf))
	}
	if options.Stored != nil {
		problems = append(problems, fmt.Errorf("stores its values with API operation %q, which only core screens may", options.Stored.Operation))
	}
	return errors.Join(problems...)
}

// checkOwnSeries returns a problem for each of series outside the module's
// namespace. verb says what the panel does with it.
func (rules moduleRules) checkOwnSeries(verb string, series []string) []error {
	var problems []error
	for _, seriesName := range series {
		if namespace, _, _ := strings.Cut(seriesName, "."); namespace != rules.module.ID {
			problems = append(problems, fmt.Errorf("%s series %q, outside the module's own namespace %q", verb, seriesName, rules.module.ID))
		}
	}
	return problems
}

// checkOwnEvents confines a module-events topic to the module's own events,
// and to events it declares.
func (rules moduleRules) checkOwnEvents(updates liveUpdates) []error {
	if updates.Module == "" {
		return []error{errors.New("follows the events of every module: a module follows only its own, so it names itself as the module")}
	}
	if updates.Module != rules.module.ID {
		return []error{fmt.Errorf("follows the events of module %q, not its own", updates.Module)}
	}
	if updates.Event == "" {
		return nil
	}
	if _, declared := rules.module.Events[updates.Event]; !declared {
		return []error{fmt.Errorf("follows event %q, which the module doesn't declare", updates.Event)}
	}
	return nil
}
