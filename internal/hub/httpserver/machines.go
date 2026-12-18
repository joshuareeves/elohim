package httpserver

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"elohim/internal/hub/machines"
	"elohim/internal/hub/strictjson"
)

// registrationFields are the names a registration body may hold.
var registrationFields = map[string]struct{}{
	string(machines.FieldAddress):     {},
	string(machines.FieldPort):        {},
	string(machines.FieldDisplayName): {},
}

// pointerEscaper escapes a name for use as a JSON Pointer token (RFC 6901).
var pointerEscaper = strings.NewReplacer("~", "~0", "/", "~1")

// RegisterMachine registers a machine and returns its ID, the hub's pin and
// the machine's first enrollment token: the only response that ever holds it.
func (operations operations) RegisterMachine(ctx context.Context, request RegisterMachineRequestObject) (RegisterMachineResponseObject, error) {
	registration, problem := decodeRegistration(*request.Body)
	if problem != nil {
		return RegisterMachine400ApplicationProblemPlusJSONResponse{ProblemApplicationProblemPlusJSONResponse(*problem)}, nil
	}
	issued, registerError := operations.machines.Register(ctx, registration, sourceIP(ctx))
	if invalid, isInvalid := errors.AsType[*machines.InvalidRegistrationError](registerError); isInvalid {
		fieldErrors := make([]FieldError, 0, len(invalid.Fields))
		for _, field := range invalid.Fields {
			fieldErrors = append(fieldErrors, FieldError{Pointer: "/" + string(field.Field), Detail: field.Detail})
		}
		return RegisterMachine400ApplicationProblemPlusJSONResponse{
			ProblemApplicationProblemPlusJSONResponse(newFieldsProblem(fieldErrors)),
		}, nil
	}
	if errors.Is(registerError, machines.ErrAddressTaken) {
		return RegisterMachine409ApplicationProblemPlusJSONResponse(newProblem(http.StatusConflict,
			"A machine with this address and port is already registered.")), nil
	}
	if registerError != nil {
		return nil, registerError
	}
	return RegisterMachine201JSONResponse{operations.enrollmentCredentials(issued)}, nil
}

// IssueMachineToken replaces a machine's enrollment token and returns the
// new one, in the same shape as registration.
func (operations operations) IssueMachineToken(ctx context.Context, request IssueMachineTokenRequestObject) (IssueMachineTokenResponseObject, error) {
	issued, issueError := operations.machines.IssueToken(ctx, request.Id, sourceIP(ctx))
	if errors.Is(issueError, machines.ErrNotFound) {
		return IssueMachineToken404ApplicationProblemPlusJSONResponse{
			ProblemApplicationProblemPlusJSONResponse(newProblem(http.StatusNotFound, "No machine has this ID.")),
		}, nil
	}
	if issueError != nil {
		return nil, issueError
	}
	return IssueMachineToken200JSONResponse{operations.enrollmentCredentials(issued)}, nil
}

// ListMachines lists the registered machines. The registry's Machine holds
// no token or hash, so none can reach the response.
func (operations operations) ListMachines(ctx context.Context, _ ListMachinesRequestObject) (ListMachinesResponseObject, error) {
	registered, listError := operations.machines.List(ctx)
	if listError != nil {
		return nil, listError
	}
	listed := make([]Machine, 0, len(registered))
	for _, machine := range registered {
		entry := Machine{
			Id:                      machine.ID,
			DisplayName:             machine.DisplayName,
			Address:                 machine.Address,
			Port:                    machine.Port,
			State:                   MachineState(machine.State),
			TokenExpiresAt:          machine.TokenExpiresAt.UnixMilli(),
			ClockOffsetMilliseconds: machine.ClockOffsetMilliseconds,
			ClockSkewed:             machine.ClockSkewed,
			RejectedBatches:         rejectedBatchCounts(machine.MetricCounts.RejectedBatches),
			DroppedSamples:          droppedSampleCounts(machine.MetricCounts.DroppedSamples),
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
		listed = append(listed, entry)
	}
	return ListMachines200JSONResponse{Machines: listed}, nil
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

// enrollmentCredentials is the response that carries a new token. It's
// marked no-store, so no cache keeps the token.
func (operations operations) enrollmentCredentials(issued machines.IssuedToken) EnrollmentCredentialsJSONResponse {
	return EnrollmentCredentialsJSONResponse{
		Body: EnrollmentCredentials{
			MachineId:      issued.MachineID,
			Pin:            operations.hubPin,
			Token:          issued.Token,
			TokenExpiresAt: issued.ExpiresAt.UnixMilli(),
		},
		Headers: EnrollmentCredentialsResponseHeaders{CacheControl: "no-store"},
	}
}

// unlessEmpty returns nil for "", so the API omits a detail the agent
// didn't report.
func unlessEmpty(text string) *string {
	if text == "" {
		return nil
	}
	return &text
}

// decodeRegistration reads a registration body strictly: valid UTF-8, one
// JSON object, no name twice, no unknown name, and each field of its type.
// An omitted port is the default agent port. It returns a 400 problem, with
// an entry per wrong field, for a body that fails; whether the values are
// acceptable is for machines.Register to say.
//
// The generated decoder has already checked that body is one JSON value; it
// would also accept unknown and repeated names, and turn invalid UTF-8 into
// replacement characters.
func decodeRegistration(body json.RawMessage) (machines.Registration, *Problem) {
	if !utf8.Valid(body) {
		problem := newProblem(http.StatusBadRequest, "The request body isn't valid UTF-8.")
		return machines.Registration{}, &problem
	}
	document, parseError := strictjson.Parse(body)
	if parseError != nil {
		// The error's text may quote the body, so it isn't passed on.
		problem := newProblem(http.StatusBadRequest, "The request body isn't valid JSON, or repeats a name within an object.")
		return machines.Registration{}, &problem
	}
	fields, isObject := document.(map[string]any)
	if !isObject {
		problem := newProblem(http.StatusBadRequest, "The request body must be a JSON object.")
		return machines.Registration{}, &problem
	}

	registration := machines.Registration{Port: machines.DefaultAgentPort}
	var fieldErrors []FieldError
	registration.Address, fieldErrors = requiredText(fields, machines.FieldAddress, fieldErrors)
	if port, hasPort := fields[string(machines.FieldPort)]; hasPort {
		// strictjson keeps numbers as their text, so a fraction, an exponent
		// or a number too large for an int fails here instead of rounding.
		number, isNumber := port.(json.Number)
		wholeNumber, convertError := strconv.Atoi(number.String())
		if isNumber && convertError == nil {
			registration.Port = wholeNumber
		} else {
			fieldErrors = append(fieldErrors, FieldError{Pointer: "/" + string(machines.FieldPort), Detail: "Must be a whole number."})
		}
	}
	registration.DisplayName, fieldErrors = requiredText(fields, machines.FieldDisplayName, fieldErrors)

	unknownNames := make([]string, 0, len(fields))
	for name := range fields {
		if _, known := registrationFields[name]; !known {
			unknownNames = append(unknownNames, name)
		}
	}
	// Map order is random; the response shouldn't be.
	slices.Sort(unknownNames)
	for _, name := range unknownNames {
		fieldErrors = append(fieldErrors, FieldError{Pointer: "/" + pointerEscaper.Replace(name), Detail: "Unknown field."})
	}
	if len(fieldErrors) > 0 {
		problem := newFieldsProblem(fieldErrors)
		return machines.Registration{}, &problem
	}
	return registration, nil
}

// requiredText returns the string in fields under field, adding to
// fieldErrors if it's missing or not a string (null included).
func requiredText(fields map[string]any, field machines.Field, fieldErrors []FieldError) (string, []FieldError) {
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
