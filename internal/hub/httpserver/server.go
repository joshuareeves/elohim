package httpserver

import (
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"time"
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
// /api/, and the single-page UI in uiFiles (the built web/dist) everywhere
// else. boundAddress is the listener's address: on loopback, requests must
// name it (or localhost) as their Host, which blocks DNS rebinding.
//
// Every response carries the security headers, every request body is
// size-limited, state-changing cross-origin API requests are refused, a
// panicking handler gets a 500 problem, and every request is logged to
// logger. The caller calls Serve with the listener and owns Shutdown.
// Handlers that hijack a connection for long-lived use must clear the read
// deadline readTimeout leaves on it.
func New(logger *slog.Logger, uiFiles fs.FS, boundAddress net.Addr) *http.Server {
	return &http.Server{
		Handler:           newHandler(logger, operations{}, uiFiles, boundAddress),
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		IdleTimeout:       idleTimeout,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}
}

// newHandler is New's routing and middleware, with the API implementation
// passed in so tests can exercise error paths the real operations never take.
func newHandler(logger *slog.Logger, api StrictServerInterface, uiFiles fs.FS, boundAddress net.Addr) http.Handler {
	errorHandlers := problemErrorHandlers{logger: logger}
	apiRoutes := http.NewServeMux()
	HandlerWithOptions(
		NewStrictHandlerWithOptions(api, nil, StrictHTTPServerOptions{
			RequestErrorHandlerFunc:  errorHandlers.respondToRequestError,
			ResponseErrorHandlerFunc: errorHandlers.respondToServerError,
		}),
		StdHTTPServerOptions{BaseRouter: apiRoutes, ErrorHandlerFunc: errorHandlers.respondToRequestError},
	)

	routes := http.NewServeMux()
	routes.Handle("/api/", refuseCrossOriginRequests(problemsForUnmatchedRoutes(apiRoutes)))
	routes.Handle("/", serveUI(uiFiles))

	return logRequests(logger,
		setSecurityHeaders(
			recoverPanics(logger,
				requireLocalHost(boundAddress,
					limitRequestBodies(routes)))))
}
