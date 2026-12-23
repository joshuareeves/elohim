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

	// The limits on what one connection can make the hub hold, besides those on
	// bodies (spec m2/accounts-and-sessions, AC 19). Package hub limits how many
	// connections there are.
	//
	// maximumHeaderBytes is for the headers of one request, its path included.
	// net/http lets a little more through. Over HTTP/2 it allows as much again for
	// the names of the trailers in a request's headers, and again for the trailers
	// themselves, and has no setting against that.
	maximumHeaderBytes = 16 << 10
	// maximumHeaderValues is for one request too: many short headers take
	// several times their size in memory. A browser sends about 20, and over
	// HTTP/2 one more for each cookie, those of other apps on the hub's machine
	// included.
	maximumHeaderValues = 100
	// maximumConcurrentRequests is for HTTP/2. Over HTTP/1.1 a connection has one
	// request at a time.
	maximumConcurrentRequests = 8
	// maximumFrameBytes and maximumUnreadBodyBytes are the least that HTTP/2
	// allows. Go's defaults, 1 MiB each, are for fast uploads, which the hub
	// doesn't have, and a client could make the hub hold both beside its requests.
	// The second is for all requests of a connection together: a client may send
	// more only once the hub has read some.
	maximumFrameBytes      = 16 << 10
	maximumUnreadBodyBytes = 64 << 10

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
// changing a password or a second factor, and finds the session of each API request.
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
// Under /api/, whoever has no session gets a 401 for everything that
// routePermissions doesn't have as public, but for the steps of an unfinished sign-in,
// and whoever's role doesn't have a route's permission a 403. Before that, state-changing cross-origin API requests are
// refused, and so is a path that isn't in its plain form, the UI's too. The number
// of a connection's requests, their headers and their bodies are limited. Every
// response carries the security headers, a panicking handler gets a 500 problem, and
// every request is logged to logger.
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
		MaxHeaderBytes:    maximumHeaderBytes, MaxHeaderValueCount: maximumHeaderValues,
		HTTP2: &http.HTTP2Config{
			MaxConcurrentStreams: maximumConcurrentRequests, MaxReadFrameSize: maximumFrameBytes,
			MaxReceiveBufferPerConnection: maximumUnreadBodyBytes,
		},
		ErrorLog: log.New(errorLogWriter{logger: logger}, "", 0),
	}
}

// newHandler is New's routing and middleware, with the API implementation
// passed in so tests can exercise error paths the real operations never take.
func newHandler(
	logger *slog.Logger, api StrictServerInterface, sessions sessionStore, uiFiles fs.FS, boundAddress net.Addr, liveChannel *live.Channel,
) http.Handler {
	errorHandlers := problemErrorHandlers{logger: logger}
	apiRoutes := guardedRoutes{mux: http.NewServeMux(), sessions: sessions, logger: logger}
	HandlerWithOptions(
		NewStrictHandlerWithOptions(api, []StrictMiddlewareFunc{refuseUnclearQueries}, StrictHTTPServerOptions{
			RequestErrorHandlerFunc:  errorHandlers.respondToBodyError,
			ResponseErrorHandlerFunc: errorHandlers.respondToServerError,
		}),
		StdHTTPServerOptions{BaseRouter: apiRoutes, ErrorHandlerFunc: errorHandlers.respondToParameterError},
	)
	apiRoutes.handleLiveChannel(serveLiveChannel(liveChannel, sessions))

	apiHandler := refuseCrossOriginRequests(rememberSourceIP(rememberSignInToken(
		rememberSession(sessions, errorHandlers, problemsForUnmatchedRoutes(apiRoutes.mux)))))
	routes := http.NewServeMux()
	routes.Handle("/api/", apiHandler)
	// Without this one, the mux redirects to /api/: see refuseUncleanPaths.
	routes.Handle("/api", apiHandler)
	routes.Handle("/", serveUI(uiFiles))

	return logRequests(logger,
		setSecurityHeaders(
			recoverPanics(logger,
				requireLocalHost(boundAddress,
					limitRequestBodies(apiRoutes, refuseUncleanPaths(routes))))))
}
