package httpserver

import (
	"context"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"
)

// What the log has as the route of a request that isn't for one of the API's routes.
const (
	// uiPageRoute is a page of the UI: the app decides by itself what a path means, so
	// the hub can't tell its pages from addresses that don't exist.
	uiPageRoute = "page of the UI"
	// unknownRoute is anything else. What was asked for isn't logged.
	unknownRoute = "unknown path"
)

// otherMethod is what the log has for a method that isn't in standardMethods.
const otherMethod = "other"

// standardMethods are the methods that are logged as they are. A client can make up
// others, which are any text without spaces.
var standardMethods = map[string]struct{}{
	http.MethodGet: {}, http.MethodHead: {}, http.MethodPost: {}, http.MethodPut: {}, http.MethodPatch: {},
	http.MethodDelete: {}, http.MethodConnect: {}, http.MethodOptions: {}, http.MethodTrace: {},
}

// hubIDPattern is the form of the IDs that the hub gives machines and zones: a
// lower-cased rand.Text.
var hubIDPattern = regexp.MustCompile(`^[a-z2-7]{26}$`)

// loggedRequest is what the hub's log says of a request. All of it is the hub's own
// words, but for the IDs: whatever the client wrote could be a username or a password, or
// text that is meant for whoever reads the log (spec m2/hub-image, AC 4).
type loggedRequest struct {
	// method is one of standardMethods, or otherMethod.
	method string
	// route is the path of the API's route as it's registered, the path of a file that is
	// built into the UI, uiPageRoute or unknownRoute.
	route string
	// machineID and zoneID are the ID in the path of a route that has one, or "". Only
	// rememberID sets them.
	machineID, zoneID string
}

// loggedRequestKey is the context key of the request's *loggedRequest.
type loggedRequestKey struct{}

// logRequests logs one line per request, once it's answered. The handlers within it
// describe the request with the same fields, by withRequest: nothing else about it may be
// logged.
func logRequests(logger *slog.Logger, apiRoutes guardedRoutes, uiFiles fs.FS, next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		started := time.Now()
		logged := &loggedRequest{method: loggedMethod(request.Method), route: loggedRoute(apiRoutes, uiFiles, request)}
		request = request.WithContext(context.WithValue(request.Context(), loggedRequestKey{}, logged))
		recorder := &statusRecorder{ResponseWriter: writer}
		next.ServeHTTP(recorder, request)
		withRequest(logger, request).Info("http request", "status", recorder.status(), "duration", time.Since(started))
	})
}

// loggedRequestOf returns what logRequests knows of the request. The handlers of one
// request share it, and run one after the other.
func loggedRequestOf(request *http.Request) *loggedRequest {
	return request.Context().Value(loggedRequestKey{}).(*loggedRequest)
}

// withRequest returns logger with the fields that say which request a line is about.
func withRequest(logger *slog.Logger, request *http.Request) *slog.Logger {
	logged := loggedRequestOf(request)
	logger = logger.With("method", logged.method, "route", logged.route)
	if logged.machineID != "" {
		logger = logger.With("machine", logged.machineID)
	}
	if logged.zoneID != "" {
		logger = logger.With("zone", logged.zoneID)
	}
	return logger
}

// rememberID has the log name the machine or the zone whose ID is in the request's path.
// It's for requests with a session, and must be called by a handler of the route, which
// is the first to have the path's values. An ID in another form than the hub's own isn't
// taken: it could be any text.
func (loggedRequest *loggedRequest) rememberID(request *http.Request) {
	id := request.PathValue("id")
	if !hubIDPattern.MatchString(id) {
		return
	}
	switch {
	case strings.HasPrefix(loggedRequest.route, "/api/v1/machines/"):
		loggedRequest.machineID = id
	case strings.HasPrefix(loggedRequest.route, "/api/v1/zones/"):
		loggedRequest.zoneID = id
	}
}

func loggedMethod(method string) string {
	if _, isStandard := standardMethods[method]; isStandard {
		return method
	}
	return otherMethod
}

// loggedRoute returns what the log has in place of the request's path. It looks the route
// up itself, so that a request that never gets to the routing has one too. (The outer
// handlers couldn't read request.Pattern anyway: the inner ones pass on copies.)
func loggedRoute(apiRoutes guardedRoutes, uiFiles fs.FS, request *http.Request) string {
	if !isPlainPath(request.URL) {
		return unknownRoute
	}
	if isAPIPath(request.URL.Path) {
		_, pattern := apiRoutes.mux.Handler(request) // "" if no route matches
		if _, route, isRoute := strings.Cut(pattern, " "); isRoute {
			return route
		}
		return unknownRoute
	}
	if !isUIMethod(request.Method) {
		return unknownRoute
	}
	if name := uiFileName(request.URL); isFile(uiFiles, name) {
		return path.Join("/", name)
	}
	// None of the app's own addresses has a dot, and most probing asks for files, such as
	// /wp-login.php or /.env.
	if strings.Contains(request.URL.Path, ".") {
		return unknownRoute
	}
	return uiPageRoute
}
