package httpserver

import (
	"crypto/tls"
	"io/fs"
	"log"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"elohim/internal/hub/accounts"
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
	// readHeaderTimeout bounds how long a client may take for the TLS
	// handshake and, over HTTP/1.1, to send request headers, so slow clients
	// can't hold connections open (Slowloris). Over HTTP/2, idleTimeout ends
	// the connection of a client that sends no request.
	readHeaderTimeout = 10 * time.Second
	// readTimeout bounds reading a whole request, body included. It stays
	// set on a hijacked connection, so a long-lived one (the WebSocket in
	// m1/ui-shell) must clear its read deadline after hijacking.
	readTimeout = 30 * time.Second
	// idleTimeout closes keep-alive connections nobody is using.
	idleTimeout = 2 * time.Minute

	// maxErrorLogTextBytes is enough for net/http's own words, and for the
	// top of the stack when it reports a panic.
	maxErrorLogTextBytes = 1024
)

// errorLogWriter is the output of the server's ErrorLog, to which net/http
// writes each error as one finished text. That text can hold what a client sent
// before anything about it was checked, such as the protocol names of a failed
// TLS handshake. So it's logged as a field, never as the message, and cut after
// maxErrorLogTextBytes: a client can make it tens of kilobytes long.
type errorLogWriter struct {
	logger *slog.Logger
}

func (writer errorLogWriter) Write(line []byte) (int, error) {
	text := strings.TrimSuffix(string(line), "\n")
	if len(text) > maxErrorLogTextBytes {
		text = text[:maxErrorLogTextBytes] + " … (cut)"
	}
	writer.logger.Warn("the HTTPS server reported an error", "error", text)
	return len(line), nil
}

// New returns the hub's HTTPS server, for HTTP/1.1 and HTTP/2: the API from
// api/openapi.yaml under /api/, liveChannel's WebSocket at /api/v1/live, and
// the single-page UI in uiFiles (the built web/dist) everywhere else.
// demoSource, when not nil, is the demo's fake live source, which GET
// /api/v1/demo serves (only with ELOHIM_DEMO). machineRegistry backs the
// machine operations, which hand out hubPin, the hub identity's pin, with each
// enrollment token. moduleRegistry backs the module operations and
// zoneRegistry the zone ones. accountStore backs setup, signing in and out, and
// changing a password, and finds the session of each API request.
// settingsStore backs the settings operations, metricsStore the metric
// operations, and releaseFetcher reports the release status; the machine
// operations make install bundles from the settings and the release.
// boundAddress is the listener's address: on loopback, requests must name it (or
// localhost) as their Host, which blocks DNS rebinding.
//
// getCertificate is asked for the TLS certificate at each handshake, so it can
// return another one while the server runs. A client without TLS 1.2 or later
// is refused; the rest of the TLS settings are Go's defaults, which prefer
// TLS 1.3 and post-quantum key exchange.
//
// Every response carries the security headers, every request body is
// size-limited, state-changing cross-origin API requests are refused, a
// panicking handler gets a 500 problem, and every request is logged to logger.
// The caller calls ServeTLS with the listener, without certificate files, and
// owns Shutdown, and closes liveChannel after it: Shutdown doesn't wait for
// live connections. Handlers that hijack a connection for long-lived use must
// clear the read deadline readTimeout leaves on it.
func New(
	logger *slog.Logger, getCertificate func(*tls.ClientHelloInfo) (*tls.Certificate, error),
	uiFiles fs.FS, boundAddress net.Addr, liveChannel *live.Channel, demoSource *demo.Source,
	accountStore *accounts.Store,
	machineRegistry *machines.Registry, moduleRegistry *modules.Registry, zoneRegistry *zones.Registry, hubPin string, settingsStore *settings.Store, metricsStore history.MetricsStore,
	releaseFetcher *hubrelease.Fetcher,
) *http.Server {
	api := operations{
		accounts: accountStore, demo: demoSource, machines: machineRegistry, modules: moduleRegistry, zones: zoneRegistry, hubPin: hubPin,
		settings: settingsStore, metrics: metricsStore, release: releaseFetcher,
	}
	return &http.Server{
		Handler:           newHandler(logger, api, accountStore, uiFiles, boundAddress, liveChannel),
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: getCertificate},
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		IdleTimeout:       idleTimeout,
		ErrorLog:          log.New(errorLogWriter{logger: logger}, "", 0),
	}
}

// newHandler is New's routing and middleware, with the API implementation
// passed in so tests can exercise error paths the real operations never take.
func newHandler(
	logger *slog.Logger, api StrictServerInterface, accountStore *accounts.Store, uiFiles fs.FS, boundAddress net.Addr, liveChannel *live.Channel,
) http.Handler {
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
	routes.Handle("/api/", refuseCrossOriginRequests(rememberSourceIP(rememberSession(accountStore, errorHandlers, problemsForUnmatchedRoutes(apiRoutes)))))
	routes.Handle("/", serveUI(uiFiles))

	return logRequests(logger,
		setSecurityHeaders(
			recoverPanics(logger,
				requireLocalHost(boundAddress,
					limitRequestBodies(routes)))))
}
