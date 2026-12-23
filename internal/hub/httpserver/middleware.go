package httpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"path"
	"runtime/debug"
	"strings"
	"time"
)

const (
	// maxRequestBodyBytes is the request body limit on every route that isn't
	// public. An endpoint that needs more states it in its spec.
	maxRequestBodyBytes = 1 << 20
	// maximumPublicBodyBytes is the request body limit on the public routes of
	// routePermissions and on the steps of signing in, whose bodies the hub reads from
	// callers who aren't signed in. The longest valid body is well under 2 KiB.
	maximumPublicBodyBytes = 16 << 10
)

// tooLargeDetail returns the detail of the 413 for a body over limitBytes.
func tooLargeDetail(limitBytes int64) string {
	limit := fmt.Sprintf("%d KiB", limitBytes>>10)
	if limitBytes%(1<<20) == 0 {
		limit = fmt.Sprintf("%d MiB", limitBytes>>20)
	}
	return fmt.Sprintf("The request body is over the limit of %s.", limit)
}

// contentSecurityPolicy allows only the hub's own origin, with no inline
// scripts or styles (the built UI has none). base-uri and form-action don't
// fall back to default-src, so they're locked down explicitly.
const contentSecurityPolicy = "default-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// setSecurityHeaders adds the security headers to every response, API and UI,
// errors included, and keeps the API's out of every cache.
func setSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		header := writer.Header()
		header.Set("Content-Security-Policy", contentSecurityPolicy)
		header.Set("X-Content-Type-Options", "nosniff")
		header.Set("Referrer-Policy", "no-referrer")
		if request.URL.Path == "/api" || strings.HasPrefix(request.URL.Path, "/api/") {
			// So that nothing of a user's stays in the browser after they sign out.
			header.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(writer, request)
	})
}

// limitRequestBodies caps every request body, at maximumPublicBodyBytes on the
// routes of apiRoutes that answer without a session and at maxRequestBodyBytes on
// everything else. A declared length over the limit is refused up front; a body that
// turns out longer fails when read, with an *http.MaxBytesError the API maps to 413.
func limitRequestBodies(apiRoutes guardedRoutes, next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		limitBytes := int64(maxRequestBodyBytes)
		if apiRoutes.isBeforeSession(request) {
			limitBytes = maximumPublicBodyBytes
		}
		if request.ContentLength > limitBytes {
			writeProblem(writer, http.StatusRequestEntityTooLarge, tooLargeDetail(limitBytes))
			return
		}
		request.Body = http.MaxBytesReader(writer, request.Body, limitBytes)
		next.ServeHTTP(writer, request)
	})
}

// refuseUncleanPaths refuses requests whose path http.ServeMux would clean, such
// as one with "//" or "/../", with a 404. The mux redirects them, in an answer
// that repeats the query several times over. A client that doesn't read the answers
// could make the hub hold about 140 KiB for each of its requests that way (spec
// m2/accounts-and-sessions, AC 19). Neither the UI nor the agent uses such paths.
func refuseUncleanPaths(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		escapedPath := request.URL.EscapedPath()
		cleanedPath := path.Clean(escapedPath)
		if strings.HasSuffix(escapedPath, "/") && cleanedPath != "/" {
			cleanedPath += "/"
		}
		if escapedPath != cleanedPath {
			writeProblem(writer, http.StatusNotFound, "Nothing has this path: it has an empty part, or one that is \".\" or \"..\".")
			return
		}
		next.ServeHTTP(writer, request)
	})
}

// requireLocalHost refuses requests whose Host header doesn't name the hub,
// when the hub is bound to loopback. Without it, a web page on a domain the
// attacker re-points at 127.0.0.1 (DNS rebinding) could read the API from
// the user's own browser. Only the host part is compared: the port adds
// nothing against rebinding, and differs legitimately (port 443 sends no
// port, an SSH forward sends its own). Network binds skip the check: the hub
// doesn't know every name it's reached by there, and a page under another name
// doesn't get the session's cookie.
func requireLocalHost(boundAddress net.Addr, next http.Handler) http.Handler {
	tcpAddress, isTCP := boundAddress.(*net.TCPAddr)
	if !isTCP || !tcpAddress.IP.IsLoopback() {
		return next
	}
	allowedHosts := map[string]struct{}{
		"localhost":            {},
		"127.0.0.1":            {},
		"::1":                  {},
		tcpAddress.IP.String(): {},
	}
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		// Host names are case-insensitive.
		if _, allowed := allowedHosts[strings.ToLower(hostWithoutPort(request.Host))]; !allowed {
			writeProblem(writer, http.StatusForbidden, "The Host header doesn't name this hub. Use localhost or 127.0.0.1.")
			return
		}
		next.ServeHTTP(writer, request)
	})
}

// hostWithoutPort returns the host part of a Host header, which may or may
// not carry a port, with an IPv6 literal's brackets removed.
func hostWithoutPort(hostHeader string) string {
	if host, _, splitError := net.SplitHostPort(hostHeader); splitError == nil {
		return host
	}
	// No port: a bare name, or a bracketed IPv6 literal such as "[::1]".
	return strings.TrimSuffix(strings.TrimPrefix(hostHeader, "["), "]")
}

// sourceIPKey is the context key of the request's source IP.
type sourceIPKey struct{}

// rememberSourceIP puts the address the request came from in its context,
// for operations to record in audit entries (sourceIP). It's the
// connection's remote address and never a forwarded header, which any
// client can set.
func rememberSourceIP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		// A remote address that doesn't parse (net/http always sets an
		// IP and port for TCP) leaves the source unknown: the entry is
		// still written, with an empty source IP.
		var source string
		if remoteAddress, parseError := netip.ParseAddrPort(request.RemoteAddr); parseError == nil {
			source = remoteAddress.Addr().Unmap().WithZone("").String()
		}
		next.ServeHTTP(writer, request.WithContext(context.WithValue(request.Context(), sourceIPKey{}, source)))
	})
}

// sourceIP is the address the request behind ctx came from, or "" if it
// isn't known.
func sourceIP(ctx context.Context) string {
	source, _ := ctx.Value(sourceIPKey{}).(string)
	return source
}

// refuseCrossOriginRequests refuses state-changing (non-GET/HEAD/OPTIONS)
// requests that a browser marks as coming from another origin, so another
// site can't make the user's browser act on the API (CSRF).
func refuseCrossOriginRequests(next http.Handler) http.Handler {
	protection := http.NewCrossOriginProtection()
	protection.SetDenyHandler(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writeProblem(writer, http.StatusForbidden, "Cross-origin requests that change state are refused.")
	}))
	return protection.Handler(next)
}

// recoverPanics turns a panicking handler into a 500 problem with the generic
// detail, and logs the panic with its stack. A panic is a bug, but one bad
// request shouldn't drop the connection without an answer. If the response
// had already started, there's nothing sound to send, so the connection is
// aborted as net/http would do.
func recoverPanics(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		recorder := &statusRecorder{ResponseWriter: writer}
		defer func() {
			recovered := recover()
			if recovered == nil {
				return
			}
			if abortError, isError := recovered.(error); isError && errors.Is(abortError, http.ErrAbortHandler) {
				panic(recovered) // net/http's own way to abort a response; it logs nothing
			}
			logger.Error("HTTP handler panicked",
				"method", request.Method, "path", request.URL.Path,
				"panic", fmt.Sprint(recovered), "stack", string(debug.Stack()))
			if recorder.writtenStatus != 0 {
				panic(http.ErrAbortHandler)
			}
			writeProblem(writer, http.StatusInternalServerError, internalErrorDetail)
		}()
		next.ServeHTTP(recorder, request)
	})
}

// logRequests logs one line per request, with its details as structured
// fields: the path is client input and must not be formatted into the
// message (log injection).
func logRequests(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		started := time.Now()
		recorder := &statusRecorder{ResponseWriter: writer}
		next.ServeHTTP(recorder, request)
		logger.Info("http request",
			slog.String("method", request.Method),
			slog.String("path", request.URL.Path),
			slog.Int("status", recorder.status()),
			slog.Duration("duration", time.Since(started)),
		)
	})
}

// statusRecorder remembers the status code a handler sent.
type statusRecorder struct {
	http.ResponseWriter
	writtenStatus int
}

func (recorder *statusRecorder) WriteHeader(status int) {
	if recorder.writtenStatus == 0 {
		recorder.writtenStatus = status
	}
	recorder.ResponseWriter.WriteHeader(status)
}

func (recorder *statusRecorder) Write(body []byte) (int, error) {
	if recorder.writtenStatus == 0 {
		recorder.writtenStatus = http.StatusOK
	}
	return recorder.ResponseWriter.Write(body)
}

// Unwrap lets http.ResponseController reach the underlying writer (to flush
// or hijack) through the recorder.
func (recorder *statusRecorder) Unwrap() http.ResponseWriter {
	return recorder.ResponseWriter
}

// status is what the client received: a handler that writes nothing gets 200.
func (recorder *statusRecorder) status() int {
	if recorder.writtenStatus == 0 {
		return http.StatusOK
	}
	return recorder.writtenStatus
}
