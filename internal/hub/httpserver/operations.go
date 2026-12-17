package httpserver

import (
	"context"

	"elohim/internal/shared/version"
)

// operations implements the API operations of api/openapi.yaml. M1 endpoints
// are unauthenticated (docs/specs/m1/hub-skeleton.md); permission checks
// arrive with users and roles in M2.
type operations struct{}

func (operations) GetVersion(context.Context, GetVersionRequestObject) (GetVersionResponseObject, error) {
	return GetVersion200JSONResponse{Version: version.String()}, nil
}
