// Package screens holds screen declarations: the core screens embedded in the
// hub, the panels that modules declare, which join the host screen
// (HostScreen), and the checks every declaration passes before the hub serves
// it, core or module (docs/specs/m1/ui-shell.md). A declaration must match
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
	"elohim/sdk"
	"elohim/sdk/schema"
	"elohim/sdk/strictjson"
)

// maxDeclarationSize caps a declaration, in bytes, before it's parsed: module
// declarations come from agents and are hostile until checked. The schema
// bounds counts and lengths; this bounds the whole, options included. The
// largest M1 screen is a few KiB. Of a module's it's a second bound: the SDK
// refuses panels over sdk.MaximumPanelsSize before they get here.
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
	kindAPI          = "api"
	kindCapability   = "capability"
	kindModuleEvents = "moduleEvents"

	topicFleet        = "fleet"
	topicMachineState = "machineState"
	topicModuleEvents = "moduleEvents"
)

// The panel types with rules or a place of their own.
const (
	// headerActionPanelType is the button in the header of a page.
	headerActionPanelType = "headerAction"
	bannerPanelType       = "banner"
	// moduleOriginPanelType is the panel that the hub puts first in a module's
	// section (originPanel).
	moduleOriginPanelType = "moduleOrigin"
)

// machineRouteParameter is the parameter of a host page's route that has the
// machine's ID.
const machineRouteParameter = "machineId"

// actionPanelTypes are the panel types that run a capability only when
// clicked: every other type runs its binding as the page loads.
var actionPanelTypes = map[string]struct{}{
	"form":                {},
	headerActionPanelType: {},
}

// internalPanelTypes are the catalog types only the core may use (ARCHITECTURE.md
// §8), on its screens and, for moduleOriginPanelType, in a module's section: they
// can change freely, so no module may depend on them.
var internalPanelTypes = map[string]struct{}{
	"hostList":            {},
	"hostHeader":          {},
	"hostBanners":         {},
	"hostEnrollment":      {},
	"hostToken":           {},
	"overview":            {},
	"releaseStatus":       {},
	"developerMode":       {},
	"hubBackup":           {},
	"hubRestore":          {},
	"restoreNotice":       {},
	"zoneList":            {},
	"zoneHeader":          {},
	"zoneChip":            {},
	"groupedTemperatures": {},
	"diskUsage":           {},
	moduleOriginPanelType: {},
	"hostModules":         {},
}

// detailPanelType is the panel type of every chart in a panel's details.
const detailPanelType = "chart"

// Module is what a module says about itself in Describe, which bounds what
// its panels may bind to: its own capabilities, the metrics in its namespace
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
	screenSchema       *jsonschema.Schema
	modulePanelsSchema *jsonschema.Schema
	moduleIDSchema     *jsonschema.Schema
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
	modulePanelsSchema, compilePanelsError := compiler.Compile(screenSchemaURL + "#/$defs/ModulePanels")
	if compilePanelsError != nil {
		return nil, fmt.Errorf("compiling the screen schema's module panels: %w", compilePanelsError)
	}
	moduleIDSchema, compileModuleIDError := compiler.Compile(screenSchemaURL + "#/$defs/ModuleID")
	if compileModuleIDError != nil {
		return nil, fmt.Errorf("compiling the screen schema's module ID: %w", compileModuleIDError)
	}
	return &Validator{screenSchema: screenSchema, modulePanelsSchema: modulePanelsSchema, moduleIDSchema: moduleIDSchema}, nil
}

// ValidateModule checks the panels that a module declares in Describe, before
// the hub serves any of them. The declaration must be JSON with no name twice in
// an object, match the schema's ModulePanels, hold no text with a character that
// sdk.IsForbiddenTextCharacter refuses, and use only public panel types, each
// where it may stand. Its bindings and live topics must stay within the module's
// scope: its own capabilities, series in its own namespace and its own events,
// on the machine of the page. Only a form or header action may bind to a
// capability that isn't read-only. API operations, also those that a form stores
// its values with, machine state, the fleet and links to other pages are the
// core's.
//
// It returns the panels to serve: the checked ones, re-encoded, so the UI never
// gets bytes another parser might read differently, and with the module's ID in
// front of their own. Otherwise the error says why, in words fit for the
// module's state in the API: the first maxReportedProblems problems, cut to at
// most maxReasonSize bytes, without characters that can't be shown. The caller
// rejects the declaration whole rather than serve the valid part of it.
func (validator *Validator) ValidateModule(declaration []byte, module Module) (ModulePanels, error) {
	panels, validateError := validator.validateModule(declaration, module)
	if validateError != nil {
		return ModulePanels{}, shownReason(validateError)
	}
	return panels, nil
}

func (validator *Validator) validateModule(declaration []byte, module Module) (ModulePanels, error) {
	if moduleIDError := validator.moduleIDSchema.Validate(module.ID); moduleIDError != nil {
		return ModulePanels{}, fmt.Errorf("the module ID isn't valid: %w", moduleIDError)
	}
	instance, parseError := parse(declaration, validator.modulePanelsSchema)
	if parseError != nil {
		return ModulePanels{}, parseError
	}
	var parsed modulePanels
	if decodeError := decodeChecked(instance, &parsed); decodeError != nil {
		return ModulePanels{}, decodeError
	}
	problems := append(checkModulePanels(parsed, moduleRules{module: module}), hiddenTextProblems(instance, "")...)
	if len(problems) > 0 {
		return ModulePanels{}, firstProblems(problems)
	}
	return newModulePanels(instance, module.ID)
}

// validateCore checks a core screen declaration: the schema, and bindings
// and live topics that name an operation in operations (each operation of
// api/openapi.yaml, by operation ID) or a known core series. Core screens may use every panel
// type, bind to any API operation and name a fixed machine. Core
// declarations are embedded in the hub, so task check runs this over each
// of them (core_test.go).
func (validator *Validator) validateCore(declaration []byte, operations map[string]apiOperation) error {
	instance, parseError := parse(declaration, validator.screenSchema)
	if parseError != nil {
		return parseError
	}
	var parsed screen
	if decodeError := decodeChecked(instance, &parsed); decodeError != nil {
		return decodeError
	}
	return checkPanels(parsed, coreRules{operations: operations})
}

// shownReason makes a rejection's text one that can be shown: a space in the
// place of each character that sdk.IsForbiddenTextCharacter refuses, but for the
// line breaks between its problems, and cut to maxReasonSize bytes on a character
// boundary.
func shownReason(rejection error) error {
	reason := strings.Map(func(character rune) rune {
		if character != '\n' && sdk.IsForbiddenTextCharacter(character) {
			return ' '
		}
		return character
	}, rejection.Error())
	if len(reason) <= maxReasonSize {
		return errors.New(reason)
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
	Header        panel   `json:"header"`
	Banners       []panel `json:"banners"`
	HeaderActions []panel `json:"headerActions"`
}

type section struct {
	ID             string  `json:"id"`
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
// choices of its fields, by the field's name: those it lists itself, and those
// that an operation answers with. Lists has the fields that hold a list, by name.
type storedForm struct {
	Operation      string                     `json:"operation"`
	Conflict       *storedConflict            `json:"conflict"`
	Choices        map[string]json.RawMessage `json:"choices"`
	FetchedChoices map[string]fetchedChoices  `json:"fetchedChoices"`
	Lists          map[string]json.RawMessage `json:"lists"`
}

// fetchedChoices names the operation that answers with a field's choices.
type fetchedChoices struct {
	Operation string `json:"operation"`
}

// storedConflict names the field that a form's message for a conflict shows at.
type storedConflict struct {
	Field string `json:"field"`
}

type formSchema struct {
	Properties map[string]formField `json:"properties"`
	Required   []string             `json:"required"`
}

// formField has the options of one of a form's fields, by name.
type formField map[string]any

// listFieldOptions are the options that a field which holds a list may have. The
// others are for a single value: the UI would pick another control for them,
// apply them to the text of all the lines, or ignore them.
var listFieldOptions = map[string]struct{}{"type": {}, "title": {}, "description": {}}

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
	Event      string         `json:"event"`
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

// machineSource says where a machine comes from: the schema allows either a
// parameter of the page's route or a fixed value.
type machineSource struct {
	Route string  `json:"route"`
	Value *string `json:"value"`
}

// parse checks a declaration's size, its names, and its match with
// declarationSchema, and returns it as the one parse of it that counts.
func parse(declaration []byte, declarationSchema *jsonschema.Schema) (any, error) {
	if len(declaration) > maxDeclarationSize {
		return nil, fmt.Errorf("the declaration is %d bytes, over the %d-byte limit", len(declaration), maxDeclarationSize)
	}
	instance, parseError := strictjson.Parse(declaration)
	if parseError != nil {
		return nil, fmt.Errorf("the declaration isn't valid JSON: %w", parseError)
	}
	if schemaError := declarationSchema.Validate(instance); schemaError != nil {
		return nil, fmt.Errorf("the declaration doesn't match the screen schema: %w", schema.FirstFaults(schemaError))
	}
	return instance, nil
}

// decodeChecked reads what the checks after the schema's need of a parsed
// declaration into target. It fails only on a bug: the schema has checked what
// target has.
func decodeChecked(instance, target any) error {
	canonical, marshalError := json.Marshal(instance)
	if marshalError != nil {
		return fmt.Errorf("re-encoding a checked declaration: %w", marshalError)
	}
	if unmarshalError := json.Unmarshal(canonical, target); unmarshalError != nil {
		return fmt.Errorf("decoding a checked declaration: %w", unmarshalError)
	}
	return nil
}

// bindingRules decide which panel types, bindings and live topics a
// declaration's author may use: the core, or one module.
type bindingRules interface {
	// checkID returns why a section or panel can't have the ID, or nil.
	checkID(id string) error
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

// checkPanels checks a screen's section and panel IDs for uniqueness, and every
// panel against rules. On an object's page it rejects header actions outside the
// object's headerActions too: nothing else there shows them. It rejects a second
// form for stored values beside another, since the page has one Save bar: those
// of one section, and one among an object's banners, which show in every
// section. It reports the first maxReportedProblems problems, not just one, so
// they can be fixed together.
func checkPanels(parsed screen, rules bindingRules) error {
	var problems []error
	sectionIDs := make(map[string]struct{}, len(parsed.Sections))
	panelIDs := map[string]struct{}{}
	storedFormID := "" // that of the panels which show together with the next
	checkAll := func(panels []panel, hasRangePicker bool) {
		for _, checked := range panels {
			problems = append(problems, checkPanelAndDetails(checked, hasRangePicker, panelIDs, rules)...)
			if parsed.Object != nil && checked.Type == headerActionPanelType {
				problems = append(problems, fmt.Errorf("panel %q: is a header action, which an object's page shows only from headerActions", checked.ID))
			}
			if checked.Options != nil && checked.Options.Stored != nil {
				if storedFormID == "" {
					storedFormID = checked.ID
				} else {
					problems = append(problems, fmt.Errorf("panel %q: is a second form for stored values beside %q, and a page saves one at a time", checked.ID, storedFormID))
				}
			}
		}
	}
	if parsed.Object != nil {
		checkAll([]panel{parsed.Object.Header}, false)
		checkAll(parsed.Object.Banners, false)
		for _, action := range parsed.Object.HeaderActions {
			problems = append(problems, checkPanel(action, false, panelIDs, rules)...)
			if placeError := checkHeaderActionPlace(action.Type); placeError != nil {
				problems = append(problems, fmt.Errorf("panel %q: %w", action.ID, placeError))
			}
		}
	}
	bannersFormID := storedFormID
	for _, screenSection := range parsed.Sections {
		storedFormID = bannersFormID
		if _, duplicate := sectionIDs[screenSection.ID]; duplicate {
			problems = append(problems, fmt.Errorf("section %q: another section has the same ID", screenSection.ID))
		}
		sectionIDs[screenSection.ID] = struct{}{}
		if idError := rules.checkID(screenSection.ID); idError != nil {
			problems = append(problems, fmt.Errorf("section %q: %w", screenSection.ID, idError))
		}
		checkAll(screenSection.Panels, screenSection.HasRangePicker)
	}
	return firstProblems(problems)
}

// firstProblems joins the first maxReportedProblems of problems, and returns nil
// for none.
func firstProblems(problems []error) error {
	return errors.Join(problems[:min(len(problems), maxReportedProblems)]...)
}

// checkHeaderActionPlace returns why a panel of panelType can't be in a list of
// header actions, or nil.
func checkHeaderActionPlace(panelType string) error {
	if panelType != headerActionPanelType {
		return fmt.Errorf("is of type %q, and headerActions holds header actions only", panelType)
	}
	return nil
}

// joinedError is what errors.Join returns.
type joinedError interface {
	error
	Unwrap() []error
}

// checkPanelAndDetails is checkPanel for a panel and the charts in its details.
func checkPanelAndDetails(checked panel, hasRangePicker bool, panelIDs map[string]struct{}, rules bindingRules) []error {
	problems := checkPanel(checked, hasRangePicker, panelIDs, rules)
	for _, detail := range checked.Details {
		detail.Type = detailPanelType
		problems = append(problems, checkPanel(detail, hasRangePicker, panelIDs, rules)...)
	}
	return problems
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
	report(rules.checkID(checked.ID))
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

// apiOperation is what the core rules know of an operation of api/openapi.yaml.
type apiOperation struct {
	// method is its HTTP method, in lower case.
	method string
	// hasParameters is whether it takes any, in its path or its query.
	hasParameters bool
}

// coreRules allow every panel type, any API operation and fixed machines,
// and check that each binding names something that exists.
type coreRules struct {
	// operations has each operation, by operationId.
	operations map[string]apiOperation
}

// checkID keeps the IDs that the hub gives a module's panels (servedID) for them.
func (coreRules) checkID(id string) error {
	if strings.Contains(id, servedIDSeparator) {
		return fmt.Errorf("has %q in its ID, which only the panels of modules do", servedIDSeparator)
	}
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
	case kindModuleEvents:
		problems = append(problems, errors.New("binds to a module's events: core screens bind to API operations instead"))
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
// choices, its lists and its conflict's message have to be at fields of its own.
// Choices that the UI fetches come from a GET operation without parameters.
func (rules coreRules) checkOptions(options panelOptions) error {
	stored := options.Stored
	if stored == nil {
		return nil
	}
	var problems []error
	operation, found := rules.operations[stored.Operation]
	switch {
	case !found:
		problems = append(problems, fmt.Errorf("stores its values with API operation %q, which api/openapi.yaml doesn't define", stored.Operation))
	case operation.method != "patch":
		problems = append(problems, fmt.Errorf("stores its values with API operation %q, which is a %s, not a patch", stored.Operation, operation.method))
	}
	for fieldName := range stored.Choices {
		if _, isField := options.Schema.Properties[fieldName]; !isField {
			problems = append(problems, fmt.Errorf("has choices for %q, which isn't one of its fields", fieldName))
		}
	}
	for fieldName, fetched := range stored.FetchedChoices {
		problems = append(problems, rules.checkFetchedChoices(fieldName, fetched, options)...)
	}
	requiredNames := make(map[string]struct{}, len(options.Schema.Required))
	for _, requiredName := range options.Schema.Required {
		requiredNames[requiredName] = struct{}{}
	}
	for fieldName := range stored.Lists {
		problems = append(problems, checkListField(fieldName, options, requiredNames)...)
	}
	if stored.Conflict != nil {
		if _, isField := options.Schema.Properties[stored.Conflict.Field]; !isField {
			problems = append(problems, fmt.Errorf("says a conflict at %q, which isn't one of its fields", stored.Conflict.Field))
		}
	}
	return errors.Join(problems...)
}

// checkFetchedChoices returns what is wrong with the choices that a form, whose
// options are given, fetches for the field named fieldName.
func (rules coreRules) checkFetchedChoices(fieldName string, fetched fetchedChoices, options panelOptions) []error {
	var problems []error
	if _, isField := options.Schema.Properties[fieldName]; !isField {
		problems = append(problems, fmt.Errorf("fetches choices for %q, which isn't one of its fields", fieldName))
	}
	if _, hasChoices := options.Stored.Choices[fieldName]; hasChoices {
		problems = append(problems, fmt.Errorf("fetches choices for %q, which has choices already", fieldName))
	}
	// The UI reads them with no parameters at all.
	operation, found := rules.operations[fetched.Operation]
	switch {
	case !found:
		problems = append(problems, fmt.Errorf("fetches choices with API operation %q, which api/openapi.yaml doesn't define", fetched.Operation))
	case operation.method != "get":
		problems = append(problems, fmt.Errorf("fetches choices with API operation %q, which is a %s, not a get", fetched.Operation, operation.method))
	case operation.hasParameters:
		problems = append(problems, fmt.Errorf("fetches choices with API operation %q, which takes parameters", fetched.Operation))
	}
	return problems
}

// checkListField returns what is wrong with holding a list in the field named
// fieldName of a form whose options are given: it has to be an optional text
// field of the form, with neither choices nor options for a single value.
// requiredNames are the names of the form's required fields.
func checkListField(fieldName string, options panelOptions, requiredNames map[string]struct{}) []error {
	field, isField := options.Schema.Properties[fieldName]
	if !isField {
		return []error{fmt.Errorf("holds a list in %q, which isn't one of its fields", fieldName)}
	}
	var problems []error
	if field["type"] != "string" {
		problems = append(problems, fmt.Errorf("holds a list in %q, which is of type %q, not a string", fieldName, field["type"]))
	}
	for optionName := range field {
		if _, isAllowed := listFieldOptions[optionName]; !isAllowed {
			problems = append(problems, fmt.Errorf("holds a list in %q, whose %q is for a single value", fieldName, optionName))
		}
	}
	// The UI doesn't save a required field that is empty.
	if _, isRequired := requiredNames[fieldName]; isRequired {
		problems = append(problems, fmt.Errorf("holds a list in %q, which is required, while an empty list is a value", fieldName))
	}
	_, hasChoices := options.Stored.Choices[fieldName]
	_, fetchesChoices := options.Stored.FetchedChoices[fieldName]
	if hasChoices || fetchesChoices {
		problems = append(problems, fmt.Errorf("holds a list in %q, which has choices already", fieldName))
	}
	return problems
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

// moduleRules confine a module's panels to public panel types, and to the
// module's own capabilities, metrics namespace and events on the machine of the
// page.
type moduleRules struct {
	module Module
}

// checkID leaves room for the module's ID in front of its own.
func (moduleRules) checkID(id string) error {
	if len(id) > maxOwnIDLength {
		return fmt.Errorf("has an ID of %d characters, over the limit of %d: the hub puts the module's ID in front of it", len(id), maxOwnIDLength)
	}
	return nil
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
	case kindModuleEvents:
		problems = append(problems, rules.checkOwnEvents("binds to", panelBinding.Module, panelBinding.Event)...)
	}
	problems = append(problems, rules.checkOwnSeries("binds to", panelBinding.Series)...)
	if machineError := checkPageMachine("binds to", panelBinding.Machine); machineError != nil {
		problems = append(problems, machineError)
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
		problems = append(problems, rules.checkOwnEvents("follows", updates.Module, updates.Event)...)
	}
	if machineError := checkPageMachine("follows", updates.Machine); machineError != nil {
		problems = append(problems, machineError)
	}
	return errors.Join(problems...)
}

// checkPageMachine returns why a module's panel can't take its machine from
// source, or nil: it may be about the machine of the page only. verb says what
// the panel does with it. A source that isn't there names no machine.
func checkPageMachine(verb string, source *machineSource) error {
	switch {
	case source == nil:
		return nil
	case source.Value != nil:
		return fmt.Errorf("%s a fixed machine: a module's panels take the machine from the page's route", verb)
	case source.Route != machineRouteParameter:
		return fmt.Errorf("%s the machine of the route parameter %q: a module's panels are about the machine of the page, which is %q",
			verb, source.Route, machineRouteParameter)
	}
	return nil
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

// checkOwnEvents returns why a panel can't have the events of module, or only
// those named event if it isn't "": they must be the module's own, and one that
// it declares. verb says what the panel does with them.
func (rules moduleRules) checkOwnEvents(verb, module, event string) []error {
	if module == "" {
		return []error{fmt.Errorf("%s the events of every module: a module has only its own, so it names itself as the module", verb)}
	}
	if module != rules.module.ID {
		return []error{fmt.Errorf("%s the events of module %q, not its own", verb, module)}
	}
	if event == "" {
		return nil
	}
	if _, declared := rules.module.Events[event]; !declared {
		return []error{fmt.Errorf("%s event %q, which the module doesn't declare", verb, event)}
	}
	return nil
}
