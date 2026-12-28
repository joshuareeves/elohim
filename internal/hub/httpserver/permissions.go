package httpserver

import (
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"

	"elohim/internal/hub/accounts"
)

// publicAccess is in routePermissions for a route that answers without a session
// too. It isn't a permission of the API, and no role has it.
const publicAccess Permission = "public"

// signInStepAccess is in routePermissions for a route that is a step of signing in:
// it needs an unfinished sign-in, whether or not there is a session. It isn't a
// permission of the API either.
const signInStepAccess Permission = "signInStep"

// routePermissions has what each route needs of whoever sends the request, by the
// pattern that it's registered with. It's the only place that says so: a route that
// isn't in it refuses everyone, so a new one is added here. A public one and a step of
// signing in also get the small limit on bodies (limitRequestBodies). A HEAD request
// goes by its GET.
var routePermissions = map[string]Permission{
	"GET /api/v1/setup":        publicAccess,
	"POST /api/v1/setup":       publicAccess,
	"POST /api/v1/session":     publicAccess,
	"GET /api/v1/session/step": publicAccess,

	"DELETE /api/v1/session/step":          signInStepAccess,
	"POST /api/v1/session/step/code":       signInStepAccess,
	"POST /api/v1/session/step/password":   signInStepAccess,
	"GET /api/v1/session/step/setup":       signInStepAccess,
	"POST /api/v1/session/step/setup/code": signInStepAccess,

	liveChannelRoute:                                    Read,
	"GET /api/v1/version":                               Read,
	"GET /api/v1/session":                               Read,
	"GET /api/v1/screens/{id}":                          Read,
	"GET /api/v1/machines":                              Read,
	"GET /api/v1/machines/{id}":                         Read,
	"GET /api/v1/machines/{id}/metrics":                 Read,
	"GET /api/v1/machines/{id}/modules":                 Read,
	"GET /api/v1/machines/{id}/events":                  Read,
	"GET /api/v1/modules/{module}":                      Read,
	"GET /api/v1/metrics/latest":                        Read,
	"GET /api/v1/metrics/thresholds":                    Read,
	"GET /api/v1/overview":                              Read,
	"GET /api/v1/zones":                                 Read,
	"GET /api/v1/zones/{id}":                            Read,
	"GET /api/v1/settings":                              Read,
	"GET /api/v1/release":                               Read,
	"GET /api/v1/backups":                               Read,
	"GET /api/v1/restore-notice":                        Read,
	"GET /api/v1/account/second-factor":                 Read,
	"GET /api/v1/account/second-factor/setup":           Read,
	"DELETE /api/v1/session":                            OwnAccount,
	"PUT /api/v1/account/password":                      OwnAccount,
	"POST /api/v1/account/second-factor/turn-on":        OwnAccount,
	"POST /api/v1/account/second-factor/replace":        OwnAccount,
	"DELETE /api/v1/account/second-factor/setup":        OwnAccount,
	"POST /api/v1/account/second-factor/setup/code":     OwnAccount,
	"POST /api/v1/account/second-factor/recovery-codes": OwnAccount,
	// Refused by the operation itself to a user whose role needs a second factor.
	"POST /api/v1/account/second-factor/turn-off": OwnAccount,
	"POST /api/v1/machines/{id}/update":           OperateMachines,
	"POST /api/v1/machines":                       ManageMachines,
	"PATCH /api/v1/machines/{id}":                 ManageMachines,
	"POST /api/v1/machines/{id}/token":            ManageMachines,
	"PUT /api/v1/machines/{id}/modules/{module}":  ManageMachines,
	"POST /api/v1/zones":                          ManageHub,
	"PATCH /api/v1/zones/{id}":                    ManageHub,
	"DELETE /api/v1/zones/{id}":                   ManageHub,
	"PATCH /api/v1/settings":                      ManageHub,
	"POST /api/v1/backups":                        ManageHub,
	"POST /api/v1/backups/restore":                ManageHub,
	"DELETE /api/v1/backups/replaced-data":        ManageHub,
	"DELETE /api/v1/restore-notice/{id}":          ManageHub,

	// Enough for a read-only capability, which panels run by themselves to show
	// data. The module registry refuses any other to a user without OperateMachines.
	"POST /api/v1/machines/{id}/modules/{module}/capabilities/{name}": Read,
}

// Routes returns the pattern of each of the API's routes, as routePermissions has
// them. It's for tests outside this package that go through all of them.
func Routes() []string {
	return slices.Sorted(maps.Keys(routePermissions))
}

// rolePermissions has the permissions of each role, in the order in which the API
// lists them. A role that isn't in it has none.
var rolePermissions = map[accounts.Role][]Permission{
	accounts.RoleViewer:   {Read, OwnAccount},
	accounts.RoleOperator: {Read, OwnAccount, OperateMachines},
	accounts.RoleAdmin:    {Read, OwnAccount, OperateMachines, ManageMachines, ManageHub},
}

// mayUse says whether the user has the permission.
func mayUse(user accounts.User, permission Permission) bool {
	return slices.Contains(rolePermissions[user.Role], permission)
}

// guardedRoutes are the API's routes. A handler gets among them only through guard,
// so none is reached by a request that hasn't passed the check of its route.
type guardedRoutes struct {
	mux *http.ServeMux
	// sessions has the unfinished sign-ins that the steps of signing in need.
	sessions sessionStore
	logger   *slog.Logger
}

// HandleFunc registers handler for the pattern, behind the check of that route. The
// generated code registers the operations with it.
func (routes guardedRoutes) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	routes.mux.Handle(pattern, routes.guard(pattern, http.HandlerFunc(handler)))
}

func (routes guardedRoutes) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	routes.mux.ServeHTTP(writer, request)
}

// isBeforeSession says whether the request is for a route that answers without a
// session: a public one or a step of signing in.
func (routes guardedRoutes) isBeforeSession(request *http.Request) bool {
	_, route := routes.mux.Handler(request) // "" if no route matches
	permission := routePermissions[route]
	return permission == publicAccess || permission == signInStepAccess
}

// guard returns handler behind the check of the route in routePermissions: a request
// without a session gets a 401, and one whose user doesn't have the route's
// permission a 403. A step of signing in needs an unfinished sign-in instead, and gives
// the same 401 without one. None of these reaches handler, so nothing of its body is
// read.
func (routes guardedRoutes) guard(route string, handler http.Handler) http.Handler {
	permission, isListed := routePermissions[route]
	switch permission {
	case publicAccess:
		return handler
	case signInStepAccess:
		return requireUnfinishedSignIn(routes.sessions, problemErrorHandlers{logger: routes.logger}, handler)
	}
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		session, isSignedIn := requestSession(request.Context())
		if isSignedIn {
			loggedRequestOf(request).rememberID(request)
		}
		switch {
		case !isSignedIn:
			writeNoSessionProblem(writer)
		case !isListed:
			routes.logger.Error("a route isn't in the table of permissions, so it refuses everyone", "route", route)
			writeProblem(writer, http.StatusForbidden, "Nobody may do this: the hub doesn't know which permission it needs.")
		case !mayUse(session.User, permission):
			refuseWithoutPermission(routes.logger, writer, request, permission)
		default:
			handler.ServeHTTP(writer, request)
		}
	})
}

// missingPermissionError is what an operation returns if its user turns out not to
// have the permission that this request needs beyond that of its route. The answer is
// the 403 that the route's own check gives.
type missingPermissionError struct {
	permission Permission
}

func (permissionError *missingPermissionError) Error() string {
	return fmt.Sprintf("the user doesn't have the permission %s", permissionError.permission)
}

// refuseWithoutPermission answers with a 403 for a user without the permission, and
// logs who tried what. It isn't audited: nothing happened.
func refuseWithoutPermission(logger *slog.Logger, writer http.ResponseWriter, request *http.Request, permission Permission) {
	session, _ := requestSession(request.Context()) // there is one, or the answer would be a 401
	withRequest(logger, request).Warn("refused a request: its user doesn't have the permission",
		"user_id", session.User.ID, "session_id", session.ID, "source_ip", sourceIP(request.Context()), "permission", string(permission))
	writeProblem(writer, http.StatusForbidden, "Your role doesn't allow this.")
}
