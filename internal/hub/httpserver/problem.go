package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"

	"elohim/internal/hub/history"
)

// problemContentType is the RFC 9457 media type every error response uses.
const problemContentType = "application/problem+json"

// internalErrorDetail is the whole of what a client learns about a server
// error; the error itself goes to the log.
const internalErrorDetail = "The hub hit an internal error. Details are in its log."

// noSessionDetail is what a request hears that needs a session, or an unfinished
// sign-in, and has none.
const noSessionDetail = "Nobody is signed in, or the session has ended."

// statusClientClosedRequest is what the request log shows for a request whose
// client gave up on it, as nginx does: no standard status says that. Nobody
// receives it.
const statusClientClosedRequest = 499

// newProblem returns RFC 9457 problem details for status, for an operation
// to return as its error response. detail is shown to API clients, so it
// must never carry internal error text.
func newProblem(status int, detail string) Problem {
	return Problem{
		Type:   "about:blank",
		Title:  http.StatusText(status),
		Status: status,
		Detail: &detail,
	}
}

// newFieldsProblem returns the 400 problem for a request body with wrong
// fields: fieldErrors points at each one. Their details are shown to API
// clients and must not quote secrets.
func newFieldsProblem(fieldErrors []FieldError) Problem {
	problem := newProblem(http.StatusBadRequest, "The request body has invalid fields.")
	problem.Errors = &fieldErrors
	return problem
}

// writeNoSessionProblem sends the 401 for a request that needs a session and has none.
func writeNoSessionProblem(writer http.ResponseWriter) {
	writeProblem(writer, http.StatusUnauthorized, noSessionDetail)
}

// writeProblem sends an RFC 9457 problem details response. detail is shown to
// API clients, so it must never carry internal error text.
func writeProblem(writer http.ResponseWriter, status int, detail string) {
	body, marshalError := json.Marshal(newProblem(status, detail))
	if marshalError != nil {
		// Problem holds only strings and an int, which always marshal.
		panic(fmt.Sprintf("marshaling a problem: %v", marshalError))
	}
	writer.Header().Set("Content-Type", problemContentType)
	writer.WriteHeader(status)
	// A failed write means the client has gone; there's no one left to tell.
	_, _ = writer.Write(body)
}

// problemErrorHandlers turn errors from the generated API code into problem
// details, in place of its defaults, which echo error text as text/plain.
type problemErrorHandlers struct {
	logger *slog.Logger
}

// respondToParameterError answers 400 to a request whose path or query the
// generated code couldn't bind. The log has a text of the hub's own in place of the
// error, which quotes the parameter's value.
func (handlers problemErrorHandlers) respondToParameterError(writer http.ResponseWriter, request *http.Request, parameterError error) {
	handlers.refuseMalformedRequest(writer, request, parameterErrorText(parameterError))
}

// respondToBodyError handles a request whose body the generated code couldn't
// decode: 413 when it hit the size limit, 400 otherwise. The log has a fixed text
// in place of the error, which quotes the body: it may hold a password.
func (handlers problemErrorHandlers) respondToBodyError(writer http.ResponseWriter, request *http.Request, bodyError error) {
	if tooLargeError, isTooLarge := errors.AsType[*http.MaxBytesError](bodyError); isTooLarge {
		writeProblem(writer, http.StatusRequestEntityTooLarge, tooLargeDetail(tooLargeError.Limit))
		return
	}
	handlers.refuseMalformedRequest(writer, request, bodyErrorText(bodyError))
}

func (handlers problemErrorHandlers) refuseMalformedRequest(writer http.ResponseWriter, request *http.Request, errorText string) {
	withRequest(handlers.logger, request).Info("rejected a malformed API request", "error", errorText)
	writeProblem(writer, http.StatusBadRequest, "The request is malformed.")
}

// parameterErrorText returns which parameter the generated code couldn't bind and why,
// without its value. The names are those of api/openapi.yaml.
func parameterErrorText(parameterError error) string {
	if missing, isMissing := errors.AsType[*RequiredParamError](parameterError); isMissing {
		return fmt.Sprintf("the parameter %s is missing", missing.ParamName)
	}
	if malformed, isMalformed := errors.AsType[*InvalidParamFormatError](parameterError); isMalformed {
		return fmt.Sprintf("the parameter %s isn't in its format", malformed.ParamName)
	}
	return "a parameter couldn't be read"
}

// bodyErrorText returns what kind of error decoding a body gave, without anything
// of the body.
func bodyErrorText(bodyError error) string {
	if _, isSyntaxError := errors.AsType[*json.SyntaxError](bodyError); isSyntaxError {
		return "the body isn't valid JSON"
	}
	switch {
	case errors.Is(bodyError, io.EOF):
		return "the body is empty"
	case errors.Is(bodyError, io.ErrUnexpectedEOF):
		return "the body ends too early"
	default:
		return "the body couldn't be read"
	}
}

// respondToServerError logs an operation's error and sends a generic 500:
// internal error text stays in the log, never in the response. So an operation must
// not return an error that quotes what the client sent. Two errors
// aren't failures of the hub: a client that gave up on its request, as charts
// do whenever their range changes, and a metric that took too long to read,
// which is a 503. Nor is a *missingPermissionError, which is a 403.
func (handlers problemErrorHandlers) respondToServerError(writer http.ResponseWriter, request *http.Request, serverError error) {
	if missing, isMissing := errors.AsType[*missingPermissionError](serverError); isMissing {
		refuseWithoutPermission(handlers.logger, writer, request, missing.permission)
		return
	}
	logger := withRequest(handlers.logger, request).With("error", serverError)
	switch {
	// The request's own context decides, not the error: an operation can
	// also fail because something else was canceled.
	case errors.Is(request.Context().Err(), context.Canceled):
		logger.Info("the client gave up on an API request")
		writer.WriteHeader(statusClientClosedRequest)
	case errors.Is(serverError, history.ErrReadTimeout):
		logger.Warn("reading a metric took too long")
		writeProblem(writer, http.StatusServiceUnavailable, "Reading this metric took too long.")
	default:
		logger.Error("API operation failed")
		writeProblem(writer, http.StatusInternalServerError, internalErrorDetail)
	}
}

// problemsForUnmatchedRoutes serves routes, replacing the plain-text 404 and
// 405 that http.ServeMux sends when no route matches with problem details, or with
// a 401 for a request without a session: which routes there are is for users only.
// Responses from matched routes pass through untouched.
func problemsForUnmatchedRoutes(routes *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if _, pattern := routes.Handler(request); pattern != "" {
			routes.ServeHTTP(writer, request)
			return
		}
		if _, isSignedIn := requestSession(request.Context()); !isSignedIn {
			writeNoSessionProblem(writer)
			return
		}
		routes.ServeHTTP(&unmatchedRouteWriter{ResponseWriter: writer}, request)
	})
}

// unmatchedRouteWriter rewrites http.ServeMux's own 404 and 405 responses as
// problem details. The Allow header the mux sets for a 405 is kept. Anything
// else passes through.
type unmatchedRouteWriter struct {
	http.ResponseWriter
	replaced bool
}

func (writer *unmatchedRouteWriter) WriteHeader(status int) {
	switch status {
	case http.StatusNotFound:
		writer.replaced = true
		writeProblem(writer.ResponseWriter, status, "No API operation matches this path.")
	case http.StatusMethodNotAllowed:
		writer.replaced = true
		writeProblem(writer.ResponseWriter, status, "This API path doesn't accept the request method.")
	default:
		writer.ResponseWriter.WriteHeader(status)
	}
}

func (writer *unmatchedRouteWriter) Write(body []byte) (int, error) {
	if writer.replaced {
		// The mux's plain-text body; the problem has already been written.
		return len(body), nil
	}
	return writer.ResponseWriter.Write(body)
}
