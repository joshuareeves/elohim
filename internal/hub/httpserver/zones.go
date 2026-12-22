package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"elohim/internal/hub/zones"
)

// The names that the body of a new zone or a zone change may hold.
const (
	zoneNameField    = "name"
	zoneExposedField = "exposed"
)

var zoneFields = map[string]struct{}{zoneNameField: {}, zoneExposedField: {}}

// The details of the 404 and 409 problems of the zone operations.
const (
	noZoneDetail        = "No zone has this ID."
	zoneNameTakenDetail = "A zone with this name already exists."
)

// ListZones answers with every zone, ordered by name without regard to case, each
// with how many machines are in it. Without zones the list is empty, never null.
func (operations operations) ListZones(ctx context.Context, _ ListZonesRequestObject) (ListZonesResponseObject, error) {
	stored, listError := operations.zones.List(ctx)
	if listError != nil {
		return nil, listError
	}
	listed := make([]Zone, 0, len(stored))
	for _, zone := range stored {
		listed = append(listed, zoneEntry(zone))
	}
	return ListZones200JSONResponse{Zones: listed}, nil
}

// CreateZone answers 201 with the new zone, which is audited. A name that breaks
// the rules is a 400 at /name, and one that a zone has already, in whatever case,
// a plain 409.
func (operations operations) CreateZone(ctx context.Context, request CreateZoneRequestObject) (CreateZoneResponseObject, error) {
	creation, problem := decodeZoneCreation(*request.Body)
	if problem != nil {
		return CreateZone400ApplicationProblemPlusJSONResponse{ProblemApplicationProblemPlusJSONResponse(*problem)}, nil
	}
	created, createError := operations.zones.Create(ctx, creation, requestCaller(ctx))
	if invalid, isInvalid := errors.AsType[*zones.InvalidNameError](createError); isInvalid {
		return CreateZone400ApplicationProblemPlusJSONResponse{
			ProblemApplicationProblemPlusJSONResponse(newFieldsProblem([]FieldError{zoneNameError(invalid.Detail)})),
		}, nil
	}
	if errors.Is(createError, zones.ErrNameTaken) {
		return CreateZone409ApplicationProblemPlusJSONResponse(newProblem(http.StatusConflict, zoneNameTakenDetail)), nil
	}
	if createError != nil {
		return nil, createError
	}
	return CreateZone201JSONResponse(zoneEntry(created)), nil
}

// GetZone answers with one zone as an entry of ListZones, for the page that shows
// or edits it, or 404 for an ID that no zone has, whatever the ID looks like.
func (operations operations) GetZone(ctx context.Context, request GetZoneRequestObject) (GetZoneResponseObject, error) {
	zone, getError := operations.zones.Get(ctx, request.Id)
	if errors.Is(getError, zones.ErrNotFound) {
		return GetZone404ApplicationProblemPlusJSONResponse{
			ProblemApplicationProblemPlusJSONResponse(newProblem(http.StatusNotFound, noZoneDetail)),
		}, nil
	}
	if getError != nil {
		return nil, getError
	}
	return GetZone200JSONResponse(zoneEntry(zone)), nil
}

// ChangeZone makes all of the change or nothing, and answers with the zone as it
// is then. A wrong body or name is a 400, said before the 404 for an ID that no
// zone has, and that before the plain 409 for a name that another zone has.
func (operations operations) ChangeZone(ctx context.Context, request ChangeZoneRequestObject) (ChangeZoneResponseObject, error) {
	change, problem := decodeZoneChange(*request.Body)
	if problem != nil {
		return ChangeZone400ApplicationProblemPlusJSONResponse{ProblemApplicationProblemPlusJSONResponse(*problem)}, nil
	}
	changed, changeError := operations.zones.Change(ctx, request.Id, change, requestCaller(ctx))
	if invalid, isInvalid := errors.AsType[*zones.InvalidNameError](changeError); isInvalid {
		return ChangeZone400ApplicationProblemPlusJSONResponse{
			ProblemApplicationProblemPlusJSONResponse(newFieldsProblem([]FieldError{zoneNameError(invalid.Detail)})),
		}, nil
	}
	if errors.Is(changeError, zones.ErrNotFound) {
		return ChangeZone404ApplicationProblemPlusJSONResponse(newProblem(http.StatusNotFound, noZoneDetail)), nil
	}
	if errors.Is(changeError, zones.ErrNameTaken) {
		return ChangeZone409ApplicationProblemPlusJSONResponse(newProblem(http.StatusConflict, zoneNameTakenDetail)), nil
	}
	if changeError != nil {
		return nil, changeError
	}
	return ChangeZone200JSONResponse(zoneEntry(changed)), nil
}

// DeleteZone answers 204 however many machines were in the zone: they have none
// then. An ID that no zone has, or has any more, is a 404.
func (operations operations) DeleteZone(ctx context.Context, request DeleteZoneRequestObject) (DeleteZoneResponseObject, error) {
	deleteError := operations.zones.Delete(ctx, request.Id, requestCaller(ctx))
	if errors.Is(deleteError, zones.ErrNotFound) {
		return DeleteZone404ApplicationProblemPlusJSONResponse{
			ProblemApplicationProblemPlusJSONResponse(newProblem(http.StatusNotFound, noZoneDetail)),
		}, nil
	}
	if deleteError != nil {
		return nil, deleteError
	}
	return DeleteZone204Response{}, nil
}

// zoneEntry returns zone as every answer with a zone has it, so that they all
// have the same fields.
func zoneEntry(zone zones.Zone) Zone {
	return Zone{Id: zone.ID, Name: zone.Name, Exposed: zone.IsExposed, MachineCount: zone.MachineCount}
}

// zoneNameError returns the entry of a 400 problem that has detail, the reason
// that package zones gives, shown at the form's name field.
func zoneNameError(detail string) FieldError {
	return FieldError{Pointer: "/" + zoneNameField, Detail: detail}
}

// decodeZoneCreation reads the body of a new zone as strictly as
// decodeRegistration does a registration. Without exposed it isn't exposed.
// Whether the name is acceptable is for zones.Registry.Create to say.
func decodeZoneCreation(body json.RawMessage) (zones.Creation, *Problem) {
	fields, problem := decodeObject(body)
	if problem != nil {
		return zones.Creation{}, problem
	}
	name, fieldErrors := requiredText(fields, zoneNameField, nil)
	isExposed, fieldErrors := optionalExposed(fields, fieldErrors)
	fieldErrors = refuseUnknownFields(fields, zoneFields, fieldErrors)
	if len(fieldErrors) > 0 {
		fieldsProblem := newFieldsProblem(fieldErrors)
		return zones.Creation{}, &fieldsProblem
	}
	return zones.Creation{Name: name, IsExposed: isExposed != nil && *isExposed}, nil
}

// decodeZoneChange reads a zone change as strictly as decodeZoneCreation does a
// new zone. Its problem names every wrong field, also a name of the right type
// that zones.Registry.Change would refuse.
func decodeZoneChange(body json.RawMessage) (zones.Change, *Problem) {
	fields, problem := decodeObject(body)
	if problem != nil {
		return zones.Change{}, problem
	}
	var change zones.Change
	var fieldErrors []FieldError
	change.Name, fieldErrors = optionalText[string](fields, zoneNameField, fieldErrors)
	change.IsExposed, fieldErrors = optionalExposed(fields, fieldErrors)
	fieldErrors = refuseUnknownFields(fields, zoneFields, fieldErrors)
	if len(fieldErrors) > 0 {
		if change.Name != nil {
			if detail := zones.CheckName(*change.Name); detail != "" {
				fieldErrors = append(fieldErrors, zoneNameError(detail))
			}
		}
		fieldsProblem := newFieldsProblem(fieldErrors)
		return zones.Change{}, &fieldsProblem
	}
	return change, nil
}

// optionalExposed returns the exposed flag in fields, or nil if it's absent,
// adding to fieldErrors if it isn't a boolean (null included).
func optionalExposed(fields map[string]any, fieldErrors []FieldError) (*bool, []FieldError) {
	value, isPresent := fields[zoneExposedField]
	if !isPresent {
		return nil, fieldErrors
	}
	isExposed, isBoolean := value.(bool)
	if !isBoolean {
		return nil, append(fieldErrors, FieldError{Pointer: "/" + zoneExposedField, Detail: "Must be true or false."})
	}
	return &isExposed, fieldErrors
}
