package httpserver

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"elohim/internal/hub/live"
)

// liveChannelPath is where the live channel's WebSocket is served. It isn't
// in api/openapi.yaml: its messages are api/live.schema.json.
const liveChannelPath = "/api/v1/live"

// liveChannelRoute is the live channel's route in routePermissions.
const liveChannelRoute = "GET " + liveChannelPath

// handleLiveChannel registers handler for the live channel, behind the check of its
// route, and before that accepts requests only from a page of the hub's own origin.
// http.CrossOriginProtection lets every GET through, the WebSocket handshake
// included, so without this check any site the user visits could open the channel
// from the user's browser, with the user's cookie (cross-site WebSocket hijacking).
// requireLocalHost runs first: on loopback, the Host the Origin is compared with
// already names the hub.
func (routes guardedRoutes) handleLiveChannel(handler http.Handler) {
	guarded := routes.guard(liveChannelRoute, handler)
	routes.mux.HandleFunc(liveChannelRoute, func(writer http.ResponseWriter, request *http.Request) {
		if !isOwnOrigin(request) {
			writeProblem(writer, http.StatusForbidden, "The live channel accepts connections only from the hub's own pages.")
			return
		}
		guarded.ServeHTTP(writer, request)
	})
}

// serveLiveChannel serves the live channel's WebSocket, tied to the request's
// session. Which role its user has isn't looked at again while it lasts: every role
// may read.
func serveLiveChannel(channel *live.Channel, sessions sessionStore) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		session, _ := requestSession(request.Context()) // guard has seen to it that there is one
		channel.Serve(&handshakeProblemWriter{ResponseWriter: writer}, request, live.Session{
			ID:     session.ID,
			IsOpen: func(ctx context.Context) (bool, error) { return sessions.IsSessionOpen(ctx, session.ID) },
		})
	})
}

// isOwnOrigin reports whether the request's Origin is the origin the request
// was sent to: its scheme is https, the only one the hub serves, and its host
// and port are the Host header's. Browsers always send Origin with a WebSocket
// handshake; a request without one isn't from a browser page, and is refused
// too, since only the UI uses the channel.
func isOwnOrigin(request *http.Request) bool {
	origin, parseError := url.Parse(request.Header.Get("Origin"))
	if parseError != nil || origin.Host == "" {
		return false
	}
	// Schemes and host names are case-insensitive.
	return strings.EqualFold(origin.Scheme, "https") && strings.EqualFold(origin.Host, request.Host)
}

// handshakeProblemWriter turns the plain-text errors the live channel and
// the WebSocket library write for a handshake they refuse into problem
// details, like every other API error. The status and headers (such as
// Upgrade on a 426) are kept; the text, which can echo request headers back
// or describe internals, isn't.
type handshakeProblemWriter struct {
	http.ResponseWriter
	replaced bool
}

func (writer *handshakeProblemWriter) WriteHeader(status int) {
	switch {
	case status == http.StatusServiceUnavailable:
		writer.replaced = true
		writeProblem(writer.ResponseWriter, status,
			"The live channel isn't taking connections now: the hub is shutting down, or is serving as many as it may. Try again later.")
	case status >= http.StatusInternalServerError:
		writer.replaced = true
		writeProblem(writer.ResponseWriter, status, internalErrorDetail)
	case status >= http.StatusBadRequest:
		writer.replaced = true
		writeProblem(writer.ResponseWriter, status, "This path takes a WebSocket handshake, and the request isn't a valid one.")
	default:
		writer.ResponseWriter.WriteHeader(status)
	}
}

func (writer *handshakeProblemWriter) Write(body []byte) (int, error) {
	if writer.replaced {
		// The library's text; the problem has already been written.
		return len(body), nil
	}
	return writer.ResponseWriter.Write(body)
}

// Unwrap lets the WebSocket library reach the connection underneath to take
// it over.
func (writer *handshakeProblemWriter) Unwrap() http.ResponseWriter {
	return writer.ResponseWriter
}
