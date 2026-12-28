package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"unicode/utf8"

	"elohim/internal/hub/settings"
	"elohim/sdk/strictjson"
)

// GetSettings returns the hub's settings, omitting those with no value.
func (operations operations) GetSettings(ctx context.Context, _ GetSettingsRequestObject) (GetSettingsResponseObject, error) {
	values, getError := operations.settings.Get(ctx)
	if getError != nil {
		return nil, getError
	}
	return GetSettings200JSONResponse(settingsResponse(values)), nil
}

// UpdateSettings applies a settings change: all of it, or, if any field is
// wrong, none of it.
func (operations operations) UpdateSettings(ctx context.Context, request UpdateSettingsRequestObject) (UpdateSettingsResponseObject, error) {
	update, problem := decodeSettingsChange(*request.Body)
	if problem != nil {
		return UpdateSettings400ApplicationProblemPlusJSONResponse{ProblemApplicationProblemPlusJSONResponse(*problem)}, nil
	}
	values, updateError := operations.settings.Update(ctx, update, operations.modules, requestCaller(ctx))
	if invalid, isInvalid := errors.AsType[*settings.InvalidUpdateError](updateError); isInvalid {
		fieldErrors := make([]FieldError, 0, len(invalid.Fields))
		for _, field := range invalid.Fields {
			fieldErrors = append(fieldErrors, FieldError{Pointer: "/" + string(field.Name), Detail: field.Detail})
		}
		return UpdateSettings400ApplicationProblemPlusJSONResponse{
			ProblemApplicationProblemPlusJSONResponse(newFieldsProblem(fieldErrors)),
		}, nil
	}
	if updateError != nil {
		return nil, updateError
	}
	return UpdateSettings200JSONResponse(settingsResponse(values)), nil
}

func settingsResponse(values settings.Values) Settings {
	return Settings{
		ReleaseFilesUrl:                unlessEmpty(values.ReleaseFilesURL),
		ReleaseRedirectServers:         values.ReleaseRedirectServers,
		AgentImageRepository:           unlessEmpty(values.AgentImageRepository),
		HubAddress:                     unlessEmpty(values.HubAddress),
		MetricsRawRetentionHours:       values.MetricsRawRetentionHours,
		MetricsOneMinuteRetentionHours: values.MetricsOneMinuteRetentionHours,
		MetricsTenMinuteRetentionHours: values.MetricsTenMinuteRetentionHours,
		DeveloperMode:                  values.DeveloperMode,
		BackupIncludesMetricHistory:    values.BackupIncludesMetricHistory,
	}
}

// knownSettings are the names a settings change may hold.
var knownSettings = map[settings.Name]struct{}{
	settings.NameReleaseFilesURL:                {},
	settings.NameReleaseRedirectServers:         {},
	settings.NameAgentImageRepository:           {},
	settings.NameHubAddress:                     {},
	settings.NameMetricsRawRetentionHours:       {},
	settings.NameMetricsOneMinuteRetentionHours: {},
	settings.NameMetricsTenMinuteRetentionHours: {},
	settings.NameDeveloperMode:                  {},
	settings.NameBackupIncludesMetricHistory:    {},
}

// decodeSettingsChange reads a settings change strictly: valid UTF-8, one
// JSON object, no name twice, no unknown name, and each field of its
// setting's type or null (which clears it, or sets its default). It returns a 400 problem, with an
// entry per wrong field, for a body that fails; whether the values are
// acceptable is for settings.Store.Update to say.
//
// The generated decoder has already checked that body is one JSON value; it
// would also accept unknown and repeated names, turn invalid UTF-8 into
// replacement characters, and couldn't tell an absent field from a null one.
func decodeSettingsChange(body json.RawMessage) (settings.Update, *Problem) {
	if !utf8.Valid(body) {
		problem := newProblem(http.StatusBadRequest, "The request body isn't valid UTF-8.")
		return settings.Update{}, &problem
	}
	document, parseError := strictjson.Parse(body)
	if parseError != nil {
		// The error's text may quote the body, so it isn't passed on.
		problem := newProblem(http.StatusBadRequest, "The request body isn't valid JSON, or repeats a name within an object.")
		return settings.Update{}, &problem
	}
	fields, isObject := document.(map[string]any)
	if !isObject {
		problem := newProblem(http.StatusBadRequest, "The request body must be a JSON object.")
		return settings.Update{}, &problem
	}

	var update settings.Update
	var fieldErrors []FieldError
	update.ReleaseFilesURL, fieldErrors = optionalChange(fields, settings.NameReleaseFilesURL, fieldErrors)
	update.ReleaseRedirectServers, fieldErrors = optionalServersChange(fields, settings.NameReleaseRedirectServers, fieldErrors)
	update.AgentImageRepository, fieldErrors = optionalChange(fields, settings.NameAgentImageRepository, fieldErrors)
	update.HubAddress, fieldErrors = optionalChange(fields, settings.NameHubAddress, fieldErrors)
	update.MetricsRawRetentionHours, fieldErrors = optionalHoursChange(fields, settings.NameMetricsRawRetentionHours, fieldErrors)
	update.MetricsOneMinuteRetentionHours, fieldErrors = optionalHoursChange(fields, settings.NameMetricsOneMinuteRetentionHours, fieldErrors)
	update.MetricsTenMinuteRetentionHours, fieldErrors = optionalHoursChange(fields, settings.NameMetricsTenMinuteRetentionHours, fieldErrors)
	defaults := settings.DefaultValues()
	update.DeveloperMode, fieldErrors = optionalSwitch(fields, settings.NameDeveloperMode, defaults.DeveloperMode, fieldErrors)
	update.BackupIncludesMetricHistory, fieldErrors = optionalSwitch(fields, settings.NameBackupIncludesMetricHistory, defaults.BackupIncludesMetricHistory, fieldErrors)

	unknownNames := make([]string, 0, len(fields))
	for name := range fields {
		if _, isKnown := knownSettings[settings.Name(name)]; !isKnown {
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
		return settings.Update{}, &problem
	}
	return update, nil
}

// optionalChange returns the change to name in fields: nil if it's absent,
// a clear for null, the value for a string. Anything else adds to
// fieldErrors.
func optionalChange(fields map[string]any, name settings.Name, fieldErrors []FieldError) (*settings.Change, []FieldError) {
	value, present := fields[string(name)]
	if !present {
		return nil, fieldErrors
	}
	if value == nil {
		return &settings.Change{ClearsValue: true}, fieldErrors
	}
	text, isText := value.(string)
	if !isText {
		return nil, append(fieldErrors, FieldError{Pointer: "/" + string(name), Detail: "Must be a string or null."})
	}
	return &settings.Change{Value: text}, fieldErrors
}

// optionalSwitch is optionalChange for a setting that is true or false, for which null
// stands for defaultValue.
func optionalSwitch(fields map[string]any, name settings.Name, defaultValue bool, fieldErrors []FieldError) (*bool, []FieldError) {
	value, isPresent := fields[string(name)]
	if !isPresent {
		return nil, fieldErrors
	}
	if value == nil {
		return &defaultValue, fieldErrors
	}
	isOn, isBoolean := value.(bool)
	if !isBoolean {
		return nil, append(fieldErrors, FieldError{Pointer: "/" + string(name), Detail: "Must be true, false or null."})
	}
	return &isOn, fieldErrors
}

// optionalServersChange is optionalChange for a setting that is a list of
// servers, for which null sets the default.
func optionalServersChange(fields map[string]any, name settings.Name, fieldErrors []FieldError) (*settings.ServersChange, []FieldError) {
	value, present := fields[string(name)]
	if !present {
		return nil, fieldErrors
	}
	if value == nil {
		return &settings.ServersChange{SetsDefault: true}, fieldErrors
	}
	listError := FieldError{Pointer: "/" + string(name), Detail: "Must be a list of strings or null."}
	entries, isList := value.([]any)
	if !isList {
		return nil, append(fieldErrors, listError)
	}
	servers := make([]string, 0, len(entries))
	for _, entry := range entries {
		server, isText := entry.(string)
		if !isText {
			return nil, append(fieldErrors, listError)
		}
		servers = append(servers, server)
	}
	return &settings.ServersChange{Servers: servers}, fieldErrors
}

// optionalHoursChange is optionalChange for a setting in whole hours. Only a
// number written as an integer is one: 24.0 and 2.4e1 are refused, as is an
// integer too large to be an int.
func optionalHoursChange(fields map[string]any, name settings.Name, fieldErrors []FieldError) (*settings.HoursChange, []FieldError) {
	value, present := fields[string(name)]
	if !present {
		return nil, fieldErrors
	}
	if value == nil {
		return &settings.HoursChange{SetsDefault: true}, fieldErrors
	}
	hoursError := FieldError{
		Pointer: "/" + string(name), Detail: "Must be null or a whole number of hours, as a JSON number within the setting's bounds.",
	}
	number, isNumber := value.(json.Number)
	if !isNumber {
		return nil, append(fieldErrors, hoursError)
	}
	hours, parseError := strconv.Atoi(number.String())
	if parseError != nil {
		return nil, append(fieldErrors, hoursError)
	}
	return &settings.HoursChange{Hours: hours}, fieldErrors
}
