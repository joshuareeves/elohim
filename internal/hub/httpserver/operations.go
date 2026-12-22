package httpserver

import (
	"context"
	"encoding/json"
	"net/http"

	"elohim/internal/hub/accounts"
	"elohim/internal/hub/demo"
	"elohim/internal/hub/history"
	"elohim/internal/hub/hubrelease"
	"elohim/internal/hub/machines"
	"elohim/internal/hub/modules"
	"elohim/internal/hub/screens"
	"elohim/internal/hub/settings"
	"elohim/internal/hub/zones"
	"elohim/internal/shared/version"
)

// releaseReporter is what the operations need of the release fetcher
// (hubrelease.Fetcher).
type releaseReporter interface {
	// Status returns the release status as it is at one moment. It may
	// change between two calls, so an operation calls it once.
	Status() hubrelease.Status
	// BuildVersion returns the hub version whose release it is.
	BuildVersion() string
}

// operations implements the API operations of api/openapi.yaml. M1 endpoints
// are unauthenticated (docs/specs/m1/hub-skeleton.md); permission checks
// arrive with users and roles in M2.
type operations struct {
	// accounts is the store behind setup, sessions and passwords.
	accounts *accounts.Store
	// demo is the demo's fake live source, or nil unless the hub was started
	// with ELOHIM_DEMO.
	demo *demo.Source
	// machines is the registry behind the machine operations.
	machines *machines.Registry
	// modules is the registry behind the module operations, and what turning
	// developer mode off goes to.
	modules *modules.Registry
	// zones is the registry behind the zone operations.
	zones *zones.Registry
	// hubPin is the hub identity's pin, which agents are started with.
	hubPin string
	// settings is the store behind the settings operations, which install
	// bundles are made with too.
	settings *settings.Store
	// metrics is the store behind the metric operations.
	metrics history.MetricsStore
	// release is the fetcher that reports the hub's release status, and has
	// the release that install bundles are made from.
	release releaseReporter
}

func (operations) GetVersion(context.Context, GetVersionRequestObject) (GetVersionResponseObject, error) {
	return GetVersion200JSONResponse{Version: version.String()}, nil
}

// GetScreen serves a core screen's embedded default declaration. The host
// screen for a machine also has the panels of the modules enabled on it, if there
// is such a machine: the screen itself says when there isn't. Another screen for
// a machine is a 400 problem.
func (operations operations) GetScreen(ctx context.Context, request GetScreenRequestObject) (GetScreenResponseObject, error) {
	declaration, found := screens.CoreScreen(request.Id)
	if !found {
		return GetScreen404ApplicationProblemPlusJSONResponse(newProblem(http.StatusNotFound, "No screen has this ID.")), nil
	}
	if request.Params.Machine != nil {
		if request.Id != screens.HostScreenID {
			return GetScreen400ApplicationProblemPlusJSONResponse{
				ProblemApplicationProblemPlusJSONResponse(newProblem(http.StatusBadRequest, "Only the screen host is for a machine.")),
			}, nil
		}
		machineModules, panelsError := operations.modules.Panels(ctx, *request.Params.Machine)
		if panelsError != nil {
			return nil, panelsError
		}
		declaration = screens.HostScreen(machineModules)
	}
	// Served as stored: the embedded declarations pass the schema in task check,
	// and modules' panels when their agent declares them.
	return GetScreen200JSONResponse{Body: json.RawMessage(declaration)}, nil
}

// GetDemo serves the demo's fake live source as it is now, when the hub runs
// one (ELOHIM_DEMO); it's development-only, like the fixture pages.
func (operations operations) GetDemo(context.Context, GetDemoRequestObject) (GetDemoResponseObject, error) {
	if operations.demo == nil {
		return GetDemo404ApplicationProblemPlusJSONResponse{
			ProblemApplicationProblemPlusJSONResponse(newProblem(http.StatusNotFound,
				"The demo is off: start the hub with ELOHIM_DEMO=1 to serve it.")),
		}, nil
	}
	return GetDemo200JSONResponse(operations.demo.State()), nil
}
