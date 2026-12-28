package httpserver

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"elohim/internal/hub/bundles"
	"elohim/internal/hub/machines"
	"elohim/internal/hub/settings"
	"elohim/sdk/strictjson"
)

// registrationFields are the names a registration body may hold.
var registrationFields = map[string]struct{}{
	string(machines.FieldAddress):     {},
	string(machines.FieldPort):        {},
	string(machines.FieldDisplayName): {},
	string(machines.FieldPlatform):    {},
	string(machines.FieldChipColor):   {},
	string(machines.FieldZoneID):      {},
}

// machineChangeFields are the names a machine change may hold.
var machineChangeFields = map[string]struct{}{
	string(machines.FieldAddress):      {},
	string(machines.FieldPort):         {},
	string(machines.FieldDisplayName):  {},
	string(machines.FieldChipColor):    {},
	string(machines.FieldIconOverride): {},
	string(machines.FieldZoneID):       {},
}

// addressTakenDetail is the text of the 409 problem for an address and port
// that another machine has.
const addressTakenDetail = "A machine with this address and port is already registered."

// tokenRequestFields are the names the body of a token request may hold.
var tokenRequestFields = map[string]struct{}{string(machines.FieldPlatform): {}}

// pointerEscaper escapes a name for use as a JSON Pointer token (RFC 6901).
var pointerEscaper = strings.NewReplacer("~", "~0", "/", "~1")

// RegisterMachine registers a machine and returns its ID, the hub's pin, the
// machine's first enrollment token and its install bundle: the only response
// that ever holds either of the last two.
func (operations operations) RegisterMachine(ctx context.Context, request RegisterMachineRequestObject) (RegisterMachineResponseObject, error) {
	registration, problem := decodeRegistration(*request.Body)
	if problem != nil {
		return RegisterMachine400ApplicationProblemPlusJSONResponse{ProblemApplicationProblemPlusJSONResponse(*problem)}, nil
	}
	// Read before the machine is stored: from then on its token must reach
	// the caller, so whatever can fail comes first.
	currentSettings, settingsError := operations.settings.Get(ctx)
	if settingsError != nil {
		return nil, settingsError
	}
	issued, registerError := operations.machines.Register(ctx, registration, requestCaller(ctx))
	if invalid, isInvalid := errors.AsType[*machines.InvalidInputError](registerError); isInvalid {
		return RegisterMachine400ApplicationProblemPlusJSONResponse{
			ProblemApplicationProblemPlusJSONResponse(newInvalidInputProblem(invalid)),
		}, nil
	}
	if errors.Is(registerError, machines.ErrAddressTaken) {
		return RegisterMachine409ApplicationProblemPlusJSONResponse(newProblem(http.StatusConflict, addressTakenDetail)), nil
	}
	if registerError != nil {
		return nil, registerError
	}
	response, bundleError := operations.enrollmentCredentials(issued, registration.Platform, currentSettings)
	if bundleError != nil {
		return nil, bundleError
	}
	return RegisterMachine201JSONResponse{response}, nil
}

// IssueMachineToken replaces a machine's enrollment token and returns the
// new one with a new install bundle, in the same shape as registration.
func (operations operations) IssueMachineToken(ctx context.Context, request IssueMachineTokenRequestObject) (IssueMachineTokenResponseObject, error) {
	platform, problem := decodeTokenRequest(*request.Body)
	if problem != nil {
		return IssueMachineToken400ApplicationProblemPlusJSONResponse{ProblemApplicationProblemPlusJSONResponse(*problem)}, nil
	}
	// Read first for the same reason as in RegisterMachine.
	currentSettings, settingsError := operations.settings.Get(ctx)
	if settingsError != nil {
		return nil, settingsError
	}
	issued, issueError := operations.machines.IssueToken(ctx, request.Id, platform, requestCaller(ctx))
	if invalid, isInvalid := errors.AsType[*machines.InvalidInputError](issueError); isInvalid {
		return IssueMachineToken400ApplicationProblemPlusJSONResponse{
			ProblemApplicationProblemPlusJSONResponse(newInvalidInputProblem(invalid)),
		}, nil
	}
	if errors.Is(issueError, machines.ErrNotFound) {
		return IssueMachineToken404ApplicationProblemPlusJSONResponse(newProblem(http.StatusNotFound, "No machine has this ID.")), nil
	}
	if issueError != nil {
		return nil, issueError
	}
	response, bundleError := operations.enrollmentCredentials(issued, platform, currentSettings)
	if bundleError != nil {
		return nil, bundleError
	}
	return IssueMachineToken200JSONResponse{response}, nil
}

// newInvalidInputProblem returns the 400 problem for input the registry
// refused.
func newInvalidInputProblem(invalid *machines.InvalidInputError) Problem {
	return newFieldsProblem(appendInvalidFields(make([]FieldError, 0, len(invalid.Fields)), invalid.Fields))
}

// appendInvalidFields adds to fieldErrors each of invalidFields.
func appendInvalidFields(fieldErrors []FieldError, invalidFields []machines.InvalidField) []FieldError {
	for _, field := range invalidFields {
		fieldErrors = append(fieldErrors, FieldError{Pointer: "/" + string(field.Field), Detail: field.Detail})
	}
	return fieldErrors
}

// releaseVersion returns the version of the hub's verified release, without a
// "v", or "" if there is none.
func (operations operations) releaseVersion() string {
	return operations.release.Status().VerifiedVersion()
}

// ListMachines lists the registered machines, and the chip color that the next
// one gets.
func (operations operations) ListMachines(ctx context.Context, _ ListMachinesRequestObject) (ListMachinesResponseObject, error) {
	registered, listError := operations.machines.List(ctx, operations.releaseVersion())
	if listError != nil {
		return nil, listError
	}
	listed := make([]Machine, 0, len(registered))
	chipColorsInUse := make([]machines.ChipColor, 0, len(registered))
	for _, machine := range registered {
		listed = append(listed, machineEntry(machine))
		chipColorsInUse = append(chipColorsInUse, machine.ChipColor)
	}
	return ListMachines200JSONResponse{Machines: listed, NextChipColor: ChipColor(machines.LeastUsedChipColor(chipColorsInUse))}, nil
}

// GetMachine returns one machine as the list has it.
func (operations operations) GetMachine(ctx context.Context, request GetMachineRequestObject) (GetMachineResponseObject, error) {
	machine, getError := operations.machines.Get(ctx, request.Id, operations.releaseVersion())
	if errors.Is(getError, machines.ErrNotFound) {
		return GetMachine404ApplicationProblemPlusJSONResponse{
			ProblemApplicationProblemPlusJSONResponse(newProblem(http.StatusNotFound, "No machine has this ID.")),
		}, nil
	}
	if getError != nil {
		return nil, getError
	}
	return GetMachine200JSONResponse(machineEntry(machine)), nil
}

// ChangeMachine changes how a machine is shown and where it's dialed, all of the
// change or, if any field is wrong, nothing, and returns the machine as it is
// then.
func (operations operations) ChangeMachine(ctx context.Context, request ChangeMachineRequestObject) (ChangeMachineResponseObject, error) {
	change, problem := decodeMachineChange(*request.Body)
	if problem != nil {
		return ChangeMachine400ApplicationProblemPlusJSONResponse{ProblemApplicationProblemPlusJSONResponse(*problem)}, nil
	}
	changeError := operations.machines.Change(ctx, request.Id, change, requestCaller(ctx))
	if invalid, isInvalid := errors.AsType[*machines.InvalidInputError](changeError); isInvalid {
		return ChangeMachine400ApplicationProblemPlusJSONResponse{
			ProblemApplicationProblemPlusJSONResponse(newInvalidInputProblem(invalid)),
		}, nil
	}
	if errors.Is(changeError, machines.ErrNotFound) {
		return ChangeMachine404ApplicationProblemPlusJSONResponse(newProblem(http.StatusNotFound, "No machine has this ID.")), nil
	}
	if errors.Is(changeError, machines.ErrAddressTaken) {
		return ChangeMachine409ApplicationProblemPlusJSONResponse(newProblem(http.StatusConflict, addressTakenDetail)), nil
	}
	if changeError != nil {
		return nil, changeError
	}
	machine, getError := operations.machines.Get(ctx, request.Id, operations.releaseVersion())
	if getError != nil {
		return nil, getError
	}
	return ChangeMachine200JSONResponse(machineEntry(machine)), nil
}

// machineEntry returns machine as the API has it. The registry's Machine holds
// no token or hash, so none can reach a response.
func machineEntry(machine machines.Machine) Machine {
	entry := Machine{
		Id:                      machine.ID,
		DisplayName:             machine.DisplayName,
		Address:                 machine.Address,
		Port:                    machine.Port,
		State:                   MachineState(machine.State),
		TokenExpiresAt:          machine.TokenExpiresAt.UnixMilli(),
		TokenState:              TokenState(machine.TokenState),
		IsAwaitedSinceRestore:   machine.IsAwaitedSinceRestore,
		ClockOffsetMilliseconds: machine.ClockOffsetMilliseconds,
		ClockSkewed:             machine.ClockSkewed,
		AgentProtocolMajor:      machine.AgentProtocolMajor,
		Update:                  machineUpdate(machine.Update),
		RejectedBatches:         rejectedBatchCounts(machine.MetricCounts.RejectedBatches),
		DroppedSamples:          droppedSampleCounts(machine.MetricCounts.DroppedSamples),
		ChipColor:               ChipColor(machine.ChipColor),
		Icon:                    MachineIcon(machine.Icon),
		GuessedIcon:             MachineIcon(machine.GuessedIcon),
		Health:                  MachineHealth(machine.Health),
		Conditions:              machineConditions(machine.Conditions),
		Meters:                  machineMeters(machine.Meters),
		UptimeSeconds:           machine.UptimeSeconds,
		TotalMemoryBytes:        machine.TotalMemoryBytes,
		MetricsUnavailable:      machine.MetricsUnavailable,
	}
	if machine.HealthCause != nil {
		entry.HealthCause = new(machineCondition(*machine.HealthCause))
	}
	if machine.IconOverride != "" {
		iconOverride := MachineIcon(machine.IconOverride)
		entry.IconOverride = &iconOverride
	}
	if machine.Zone != nil {
		entry.ZoneId, entry.Zone = &machine.Zone.ID, &MachineZone{Name: machine.Zone.Name, Exposed: machine.Zone.IsExposed}
	}
	if machine.Platform != "" {
		platform := Platform(machine.Platform)
		entry.Platform = &platform
	}
	if machine.LastSeen != nil {
		lastSeenAt := machine.LastSeen.UnixMilli()
		entry.LastSeenAt = &lastSeenAt
	}
	if machine.Agent != nil {
		entry.Agent = &AgentReport{
			Version:       machine.Agent.Version,
			Os:            machine.Agent.OS,
			OsVersion:     unlessEmpty(machine.Agent.OSVersion),
			OsId:          unlessEmpty(machine.Agent.OSID),
			Architecture:  machine.Agent.Architecture,
			Hostname:      machine.Agent.Hostname,
			HardwareModel: unlessEmpty(machine.Agent.HardwareModel),
			CpuModel:      unlessEmpty(machine.Agent.CPUModel),
		}
		if machine.Agent.CPUCoreCount != 0 {
			entry.Agent.CpuCoreCount = &machine.Agent.CPUCoreCount
		}
	}
	return entry
}

// machineConditions returns conditions as the API lists them, in their order.
func machineConditions(conditions []machines.Condition) []MachineCondition {
	entries := make([]MachineCondition, 0, len(conditions))
	for _, condition := range conditions {
		entries = append(entries, machineCondition(condition))
	}
	return entries
}

// machineCondition returns condition as the API has it.
func machineCondition(condition machines.Condition) MachineCondition {
	entry := MachineCondition{
		Code: MachineConditionCode(condition.Code), Severity: MachineConditionSeverity(condition.Severity), Reason: condition.Reason,
	}
	if !condition.Since.IsZero() {
		since := condition.Since.UnixMilli()
		entry.Since = &since
	}
	return entry
}

// machineUpdate returns status as the API lists it: versions have their "v",
// and what a state doesn't have is absent.
func machineUpdate(status *machines.UpdateStatus) *MachineUpdate {
	if status == nil {
		return nil
	}
	update := MachineUpdate{State: MachineUpdateState(status.State), TargetVersion: fmt.Sprintf("v%s", status.TargetVersion)}
	if status.State != machines.UpdateAvailable {
		startedAt := status.RequestedAt.UnixMilli()
		update.StartedAt = &startedAt
	}
	if status.State == machines.UpdateFailed {
		reason := UpdateFailureReason(status.Failure)
		update.FailureReason = &reason
	}
	return &update
}

// updateRefusalDetails are the texts for the reasons not to update a machine
// now.
var updateRefusalDetails = map[machines.UpdateRefusal]string{
	machines.RefusalNoVerifiedRelease: "The hub has no verified release to update to.",
	machines.RefusalNotUp:             "The machine isn't up.",
	machines.RefusalVersionUnknown:    "The version of the machine's agent isn't known yet.",
	machines.RefusalAlreadyOnRelease:  "The machine's agent already runs the hub's release.",
	machines.RefusalUpdateInProgress:  "An update of this machine is already in progress.",
}

// RequestMachineUpdate records that a machine's agent is to be updated to the
// hub's current release. How it goes shows in the machine list.
func (operations operations) RequestMachineUpdate(ctx context.Context, request RequestMachineUpdateRequestObject) (RequestMachineUpdateResponseObject, error) {
	currentSettings, settingsError := operations.settings.Get(ctx)
	if settingsError != nil {
		return nil, settingsError
	}
	var offer *machines.UpdateOffer
	if verified := operations.release.Status().Verified; verified != nil {
		offer = &machines.UpdateOffer{
			Version: verified.Manifest.Version, Manifest: verified.ManifestFile, ManifestSignature: verified.SignatureFile,
			ReleaseFilesURL: currentSettings.ReleaseFilesURL, AgentImageRepository: currentSettings.AgentImageRepository,
			ReleaseRedirectServers: currentSettings.ReleaseRedirectServers,
		}
	}
	requestError := operations.machines.RequestUpdate(ctx, request.Id, offer, requestCaller(ctx))
	if errors.Is(requestError, machines.ErrNotFound) {
		return RequestMachineUpdate404ApplicationProblemPlusJSONResponse{
			ProblemApplicationProblemPlusJSONResponse(newProblem(http.StatusNotFound, "No machine has this ID.")),
		}, nil
	}
	if refused, isRefused := errors.AsType[*machines.UpdateRefusedError](requestError); isRefused {
		return RequestMachineUpdate409ApplicationProblemPlusJSONResponse(newProblem(http.StatusConflict, updateRefusalDetails[refused.Refusal])), nil
	}
	if requestError != nil {
		return nil, requestError
	}
	return RequestMachineUpdate202Response{}, nil
}

// rejectedBatchCounts returns counts as the API lists them, ordered by
// reason: map order is random, the response shouldn't be.
func rejectedBatchCounts(counts map[machines.MetricRejectionReason]machines.MetricCount) []RejectedBatchCount {
	entries := make([]RejectedBatchCount, 0, len(counts))
	for reason, metricCount := range counts {
		entries = append(entries, RejectedBatchCount{
			Reason: MetricRejectionReason(reason), Count: metricCount.Count, LastAt: metricCount.LastAt.UnixMilli(),
		})
	}
	slices.SortFunc(entries, func(first, second RejectedBatchCount) int { return cmp.Compare(first.Reason, second.Reason) })
	return entries
}

// droppedSampleCounts is rejectedBatchCounts for the dropped samples.
func droppedSampleCounts(counts map[machines.MetricDropReason]machines.MetricCount) []DroppedSampleCount {
	entries := make([]DroppedSampleCount, 0, len(counts))
	for reason, metricCount := range counts {
		entries = append(entries, DroppedSampleCount{
			Reason: MetricDropReason(reason), Count: metricCount.Count, LastAt: metricCount.LastAt.UnixMilli(),
		})
	}
	slices.SortFunc(entries, func(first, second DroppedSampleCount) int { return cmp.Compare(first.Reason, second.Reason) })
	return entries
}

// enrollmentCredentials is the response that carries a new token, with the
// install bundle for it or the problem that kept one from being made. It's
// marked no-store, so no cache keeps the token. It returns an error only if a
// value of the hub's own can't be written into a bundle, which is a defect.
func (operations operations) enrollmentCredentials(
	issued machines.IssuedToken, platform machines.Platform, currentSettings settings.Values,
) (EnrollmentCredentialsJSONResponse, error) {
	body := EnrollmentCredentials{
		MachineId:      issued.MachineID,
		Pin:            operations.hubPin,
		Token:          issued.Token,
		TokenExpiresAt: issued.ExpiresAt.UnixMilli(),
	}
	releaseStatus := operations.release.Status()
	bundleRequest := bundles.Request{
		Platform: platform, HubPin: operations.hubPin, Token: issued.Token, AgentPort: issued.Port, Settings: currentSettings,
		NoReleaseReason: releaseStatus.Reason,
	}
	if releaseStatus.Verified != nil {
		bundleRequest.Release = &releaseStatus.Verified.Manifest
	}
	bundle, bundleError := bundles.Generate(bundleRequest)
	unavailable, isUnavailable := errors.AsType[*bundles.UnavailableError](bundleError)
	if bundleError != nil && !isUnavailable {
		return EnrollmentCredentialsJSONResponse{}, bundleError
	}
	if isUnavailable {
		problem := newBundleProblem(unavailable)
		body.BundleProblem = &problem
	} else {
		body.Bundle = &bundle
	}
	return EnrollmentCredentialsJSONResponse{Body: body, Headers: EnrollmentCredentialsResponseHeaders{CacheControl: "no-store"}}, nil
}

// newBundleProblem returns the problem details for a bundle that can't be
// made.
func newBundleProblem(unavailable *bundles.UnavailableError) BundleProblem {
	problem := BundleProblem{
		Type:   "about:blank",
		Title:  http.StatusText(http.StatusConflict),
		Status: http.StatusConflict,
		Code:   BundleProblemCode(unavailable.Code),
	}
	switch unavailable.Code {
	case bundles.ProblemSettingMissing:
		missingSettings := make([]string, 0, len(unavailable.MissingSettings))
		for _, name := range unavailable.MissingSettings {
			missingSettings = append(missingSettings, string(name))
		}
		problem.MissingSettings = &missingSettings
		problem.Detail = fmt.Sprintf("The install bundle needs settings that have no value: %s.", strings.Join(missingSettings, ", "))
	case bundles.ProblemNoVerifiedRelease:
		if unavailable.ReleaseReason != "" {
			reason := ReleaseReason(unavailable.ReleaseReason)
			problem.ReleaseReason = &reason
		}
		problem.Detail = "The hub has no verified release to install the agent from."
	case bundles.ProblemArtifactMissing:
		problem.Detail = "The hub's release has no agent for this platform."
	}
	return problem
}

// unlessEmpty returns nil for "", so the API omits a detail the agent
// didn't report.
func unlessEmpty(text string) *string {
	if text == "" {
		return nil
	}
	return &text
}

// decodeRegistration reads a registration body strictly (decodeObject), with
// each field of its type. An omitted port is the default agent port, and null
// is no zone, as an absent one is. It returns a 400 problem, with an entry per wrong field, for a body that
// fails; whether the values are acceptable is for machines.Register to say.
func decodeRegistration(body json.RawMessage) (machines.Registration, *Problem) {
	fields, problem := decodeObject(body)
	if problem != nil {
		return machines.Registration{}, problem
	}
	registration := machines.Registration{Port: machines.DefaultAgentPort}
	var fieldErrors []FieldError
	registration.Address, fieldErrors = requiredText(fields, machines.FieldAddress, fieldErrors)
	port, fieldErrors := optionalPort(fields, fieldErrors)
	if port != nil {
		registration.Port = *port
	}
	registration.DisplayName, fieldErrors = requiredText(fields, machines.FieldDisplayName, fieldErrors)
	platform, fieldErrors := requiredText(fields, machines.FieldPlatform, fieldErrors)
	registration.Platform = machines.Platform(platform)
	registration.ChipColor, fieldErrors = optionalText[machines.ChipColor](fields, machines.FieldChipColor, fieldErrors)
	zone, fieldErrors := optionalZone(fields, fieldErrors)
	if zone != nil && !zone.ClearsZone {
		registration.ZoneID = &zone.ID
	}
	fieldErrors = refuseUnknownFields(fields, registrationFields, fieldErrors)
	if len(fieldErrors) > 0 {
		fieldsProblem := newFieldsProblem(fieldErrors)
		return machines.Registration{}, &fieldsProblem
	}
	return registration, nil
}

// decodeMachineChange reads a machine change as strictly as
// decodeRegistration does a registration, except that null is the icon
// override's way to say none. Its problem names every wrong field, also those
// of the right type whose value machines.Registry.Change would refuse, but for
// a zone that doesn't exist.
func decodeMachineChange(body json.RawMessage) (machines.Change, *Problem) {
	fields, problem := decodeObject(body)
	if problem != nil {
		return machines.Change{}, problem
	}
	var change machines.Change
	var fieldErrors []FieldError
	change.Address, fieldErrors = optionalText[string](fields, machines.FieldAddress, fieldErrors)
	change.Port, fieldErrors = optionalPort(fields, fieldErrors)
	change.DisplayName, fieldErrors = optionalText[string](fields, machines.FieldDisplayName, fieldErrors)
	change.ChipColor, fieldErrors = optionalText[machines.ChipColor](fields, machines.FieldChipColor, fieldErrors)
	if value, isPresent := fields[string(machines.FieldIconOverride)]; isPresent {
		icon, isText := value.(string)
		if !isText && value != nil {
			fieldErrors = append(fieldErrors, FieldError{Pointer: "/" + string(machines.FieldIconOverride), Detail: "Must be a string or null."})
		} else {
			change.IconOverride = &machines.IconChange{ClearsOverride: value == nil, Icon: machines.Icon(icon)}
		}
	}
	change.Zone, fieldErrors = optionalZone(fields, fieldErrors)
	fieldErrors = refuseUnknownFields(fields, machineChangeFields, fieldErrors)
	if len(fieldErrors) > 0 {
		fieldsProblem := newFieldsProblem(appendInvalidFields(fieldErrors, change.InvalidFields()))
		return machines.Change{}, &fieldsProblem
	}
	return change, nil
}

// decodeTokenRequest reads the body of a token request as strictly as
// decodeRegistration does its own. Whether the platform is one the hub knows
// is for machines.IssueToken to say.
func decodeTokenRequest(body json.RawMessage) (machines.Platform, *Problem) {
	fields, problem := decodeObject(body)
	if problem != nil {
		return "", problem
	}
	platform, fieldErrors := requiredText(fields, machines.FieldPlatform, nil)
	fieldErrors = refuseUnknownFields(fields, tokenRequestFields, fieldErrors)
	if len(fieldErrors) > 0 {
		fieldsProblem := newFieldsProblem(fieldErrors)
		return "", &fieldsProblem
	}
	return machines.Platform(platform), nil
}

// decodeObject reads a request body strictly: valid UTF-8, one JSON object,
// no name twice. It returns a 400 problem for any other body.
//
// The generated decoder has already checked that body is one JSON value; it
// would also accept unknown and repeated names, and turn invalid UTF-8 into
// replacement characters.
func decodeObject(body json.RawMessage) (map[string]any, *Problem) {
	if !utf8.Valid(body) {
		problem := newProblem(http.StatusBadRequest, "The request body isn't valid UTF-8.")
		return nil, &problem
	}
	document, parseError := strictjson.Parse(body)
	if parseError != nil {
		// The error's text may quote the body, so it isn't passed on.
		problem := newProblem(http.StatusBadRequest, "The request body isn't valid JSON, or repeats a name within an object.")
		return nil, &problem
	}
	fields, isObject := document.(map[string]any)
	if !isObject {
		problem := newProblem(http.StatusBadRequest, "The request body must be a JSON object.")
		return nil, &problem
	}
	return fields, nil
}

// refuseUnknownFields adds to fieldErrors each name in fields that isn't in
// knownFields, in alphabetical order.
func refuseUnknownFields(fields map[string]any, knownFields map[string]struct{}, fieldErrors []FieldError) []FieldError {
	unknownNames := make([]string, 0, len(fields))
	for name := range fields {
		if _, known := knownFields[name]; !known {
			unknownNames = append(unknownNames, name)
		}
	}
	// Map order is random; the response shouldn't be.
	slices.Sort(unknownNames)
	for _, name := range unknownNames {
		fieldErrors = append(fieldErrors, FieldError{Pointer: "/" + pointerEscaper.Replace(name), Detail: "Unknown field."})
	}
	return fieldErrors
}

// requiredText returns the string in fields under field, adding to
// fieldErrors if it's missing or not a string (null included).
func requiredText[TField ~string](fields map[string]any, field TField, fieldErrors []FieldError) (string, []FieldError) {
	value, present := fields[string(field)]
	if !present {
		return "", append(fieldErrors, FieldError{Pointer: "/" + string(field), Detail: "Required."})
	}
	text, isText := value.(string)
	if !isText {
		return "", append(fieldErrors, FieldError{Pointer: "/" + string(field), Detail: "Must be a string."})
	}
	return text, fieldErrors
}

// optionalPort returns the port in fields, or nil if it's absent, adding to
// fieldErrors if it isn't a whole number.
func optionalPort(fields map[string]any, fieldErrors []FieldError) (*int, []FieldError) {
	value, isPresent := fields[string(machines.FieldPort)]
	if !isPresent {
		return nil, fieldErrors
	}
	// strictjson keeps numbers as their text, so a fraction, an exponent or a
	// number too large for an int fails here instead of rounding.
	number, isNumber := value.(json.Number)
	wholeNumber, convertError := strconv.Atoi(number.String())
	if !isNumber || convertError != nil {
		return nil, append(fieldErrors, FieldError{Pointer: "/" + string(machines.FieldPort), Detail: "Must be a whole number."})
	}
	return &wholeNumber, fieldErrors
}

// optionalText returns the string in fields under field, or nil if it's
// absent, adding to fieldErrors if it isn't a string (null included).
func optionalText[TText, TField ~string](fields map[string]any, field TField, fieldErrors []FieldError) (*TText, []FieldError) {
	value, present := fields[string(field)]
	if !present {
		return nil, fieldErrors
	}
	text, isText := value.(string)
	if !isText {
		return nil, append(fieldErrors, FieldError{Pointer: "/" + string(field), Detail: "Must be a string."})
	}
	return new(TText(text)), fieldErrors
}

// optionalZone returns the machine's zone in fields, or nil if it's absent,
// adding to fieldErrors if it's neither a string nor null, which is none.
// Whether there is such a zone is for package machines to say.
func optionalZone(fields map[string]any, fieldErrors []FieldError) (*machines.ZoneChange, []FieldError) {
	value, isPresent := fields[string(machines.FieldZoneID)]
	if !isPresent {
		return nil, fieldErrors
	}
	zoneID, isText := value.(string)
	if !isText && value != nil {
		return nil, append(fieldErrors, FieldError{Pointer: "/" + string(machines.FieldZoneID), Detail: "Must be a string or null."})
	}
	return &machines.ZoneChange{ClearsZone: value == nil, ID: zoneID}, fieldErrors
}
