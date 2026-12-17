package httpserver

import (
	"context"
	"encoding/json"
	"net/http"

	"elohim/internal/hub/screens"
	"elohim/internal/shared/version"
)

// operations implements the API operations of api/openapi.yaml. M1 endpoints
// are unauthenticated (docs/specs/m1/hub-skeleton.md); permission checks
// arrive with users and roles in M2.
type operations struct{}

func (operations) GetVersion(context.Context, GetVersionRequestObject) (GetVersionResponseObject, error) {
	return GetVersion200JSONResponse{Version: version.String()}, nil
}

// GetScreen serves a core screen's embedded default declaration. Module
// screens join in m1/settings-screens.
func (operations) GetScreen(_ context.Context, request GetScreenRequestObject) (GetScreenResponseObject, error) {
	declaration, found := screens.CoreScreen(request.Id)
	if !found {
		return GetScreen404ApplicationProblemPlusJSONResponse{
			ProblemApplicationProblemPlusJSONResponse(newProblem(http.StatusNotFound, "No screen has this ID.")),
		}, nil
	}
	// Served as stored: the embedded declarations pass the schema in task check.
	return GetScreen200JSONResponse{Body: json.RawMessage(declaration)}, nil
}
