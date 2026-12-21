package httpserver

import (
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"time"

	"elohim/internal/hub/demo"
	"elohim/internal/hub/history"
	"elohim/internal/hub/hubrelease"
	"elohim/internal/hub/live"
	"elohim/internal/hub/machines"
	"elohim/internal/hub/modules"
	"elohim/internal/hub/settings"
	"elohim/internal/hub/zones"
)

const (
	// readHeaderTimeout bounds how long a client may take to send request
	// headers, so slow clients can't hold connections open (Slowloris).
	readHeaderTimeout = 10 * time.Second
	// readTimeout bounds reading a whole request, body included. It stays
	// set on a hijacked connection, so a long-lived one (the WebSocket in
	// m1/ui-shell) must clear its read deadline after hijacking.
	readTimeout = 30 * time.Second
	// idleTimeout closes keep-alive connections nobody is using.
	idleTimeout = 2 * time.Minute
)

// New returns the hub's HTTP server: the API from api/openapi.yaml under
// /api/, liveChannel's WebSocket at /api/v1/live, and the single-page UI in
// uiFiles (the built web/dist) everywhere else. demoSource, when not nil,
// is the demo's fake live source, which GET /api/v1/demo serves (only with
// ELOHIM_DEMO). machineRegistry backs the machine operations, which hand out
// hubPin, the hub identity's pin, with each enrollment token. moduleRegistry
// backs the module operations and zoneRegistry the zone ones. settingsStore
// backs the settings operations, metricsStore the metric operations, and
// releaseFetcher reports the release status; the machine operations make
// install bundles from the settings and the release. boundAddress is the
// listener's address: on loopback, requests must name it (or localhost) as
// their Host, which blocks DNS rebinding.
//
// Every response carries the security headers, every request body is
// size-limited, state-changing cross-origin API requests are refused, a
// panicking handler gets a 500 problem, and every request is logged to
// logger. The caller calls Serve with the listener and owns Shutdown, and
// closes liveChannel after it: Shutdown doesn't wait for live connections.
// Handlers that hijack a connection for long-lived use must clear the read
// deadline readTimeout leaves on it.
func New(
	logger *slog.Logger, uiFiles fs.FS, boundAddress net.Addr, liveChannel *live.Channel, demoSource *demo.Source,
	machineRegistry *machines.Registry, moduleRegistry *modules.Registry, zoneRegistry *zones.Registry, hubPin string, settingsStore *settings.Store, metricsStore history.MetricsStore,
	releaseFetcher *hubrelease.Fetcher,
) *http.Server {
	api := operations{
		demo: demoSource, machines: machineRegistry, modules: moduleRegistry, zones: zoneRegistry, hubPin: hubPin,
		settings: settingsStore, metrics: metricsStore, release: releaseFetcher,
	}
	return &http.Server{
		Handler:           newHandler(logger, api, uiFiles, boundAddress, liveChannel),
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		IdleTimeout:       idleTimeout,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}
}

// newHandler is New's routing and middleware, with the API implementation
// passed in so tests can exercise error paths the real operations never take.
func newHandler(logger *slog.Logger, api StrictServerInterface, uiFiles fs.FS, boundAddress net.Addr, liveChannel *live.Channel) http.Handler {
	errorHandlers := problemErrorHandlers{logger: logger}
	apiRoutes := http.NewServeMux()
	HandlerWithOptions(
		NewStrictHandlerWithOptions(api, []StrictMiddlewareFunc{refuseUnclearQueries}, StrictHTTPServerOptions{
			RequestErrorHandlerFunc:  errorHandlers.respondToRequestError,
			ResponseErrorHandlerFunc: errorHandlers.respondToServerError,
		}),
		StdHTTPServerOptions{BaseRouter: apiRoutes, ErrorHandlerFunc: errorHandlers.respondToRequestError},
	)
	apiRoutes.Handle("GET "+liveChannelPath, serveLiveChannel(liveChannel))

	routes := http.NewServeMux()
	routes.Handle("/api/", refuseCrossOriginRequests(rememberSourceIP(problemsForUnmatchedRoutes(apiRoutes))))
	routes.Handle("/", serveUI(uiFiles))

	return logRequests(logger,
		setSecurityHeaders(
			recoverPanics(logger,
				requireLocalHost(boundAddress,
					limitRequestBodies(routes)))))
}
