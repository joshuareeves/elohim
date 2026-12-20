// Package dockerapi talks to the machine's Docker daemon over its socket, for
// updating an agent that runs in a container (spec m1/agent-update). It's
// only what that needs. It keeps a container's settings as the JSON that Docker
// answered with, so that settings this build doesn't know can be copied to
// another container; Docker's own SDK would drop them.
package dockerapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// minimumMinorVersion is the oldest API that can do all that an update
	// asks for: 1.41, of Docker 20.10.
	minimumMinorVersion = 41
	// HighestMinorVersion is the newest API these requests were tested with:
	// 1.57. A newer daemon is asked to speak this one.
	HighestMinorVersion = 57
	// requestTimeLimit bounds every request except those that say otherwise.
	// Stopping a container takes the longest: Docker gives it 10 seconds to
	// end.
	requestTimeLimit = time.Minute
	// maximumAnswerBytes bounds what is read of an answer.
	maximumAnswerBytes = 16 << 20
	// maximumMessageCharacters bounds an error message of the daemon, which may
	// hold text of an image registry.
	maximumMessageCharacters = 1000
)

// ErrVersionUnsupported is what Connect's error wraps when the daemon is
// older than Docker 20.10.
var ErrVersionUnsupported = errors.New("the Docker daemon's API is older than 1.41 (Docker 20.10)")

// StatusError is a request that the daemon answered, and refused.
type StatusError struct {
	// StatusCode is the HTTP status, 400 or above.
	StatusCode int
	// Message is the daemon's explanation, cut to a length for a log.
	Message string
}

func (statusError *StatusError) Error() string {
	return fmt.Sprintf("Docker answered with status %d: %s", statusError.StatusCode, statusError.Message)
}

// IsNotFound reports whether requestError is the daemon saying that the
// container or image of a request doesn't exist.
func IsNotFound(requestError error) bool {
	statusError, isStatus := errors.AsType[*StatusError](requestError)
	return isStatus && statusError.StatusCode == http.StatusNotFound
}

// Client is a connection to the Docker daemon behind one socket. Get one from
// Connect and close it. It's safe for concurrent use.
//
// Every request ends when its context does, and after a minute if its method
// doesn't say otherwise. What the daemon refuses is a *StatusError; any other
// error means that it gave no usable answer.
type Client struct {
	httpClient *http.Client
	// versionPath is the API version in every request's path, such as
	// "/v1.41".
	versionPath string
}

// Connect returns a client for the daemon that listens on the Unix socket at
// socketPath, after asking for its version: the client speaks the daemon's, or
// the highest one tested if that is older. A daemon below the minimum gives an
// error that wraps ErrVersionUnsupported, and any other error means that
// nothing usable answers on the socket.
func Connect(ctx context.Context, socketPath string) (*Client, error) {
	client := &Client{httpClient: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
		},
	}}}
	var daemon struct {
		APIVersion string `json:"ApiVersion"`
	}
	if versionError := client.requestJSON(ctx, http.MethodGet, "/version", nil, nil, &daemon); versionError != nil {
		client.Close()
		return nil, fmt.Errorf("asking for Docker's version: %w", versionError)
	}
	// Of another major version the dot is left, which is no number.
	minorVersion, parseError := strconv.Atoi(strings.TrimPrefix(daemon.APIVersion, "1."))
	if parseError != nil || minorVersion < minimumMinorVersion {
		client.Close()
		return nil, fmt.Errorf("%w: it is %.20q", ErrVersionUnsupported, daemon.APIVersion)
	}
	client.versionPath = fmt.Sprintf("/v1.%d", min(minorVersion, HighestMinorVersion))
	return client, nil
}

// Close ends the connections that are kept open for the next request.
func (client *Client) Close() {
	client.httpClient.CloseIdleConnections()
}

// send sends a request and returns the answer to read from, which the caller
// closes. A status of 400 or above is a *StatusError. Nothing but ctx ends it.
func (client *Client) send(ctx context.Context, method, path string, query url.Values, body any) (io.ReadCloser, error) {
	var encodedBody io.Reader
	if body != nil {
		encoded, encodeError := json.Marshal(body)
		if encodeError != nil {
			return nil, fmt.Errorf("encoding the request: %w", encodeError)
		}
		encodedBody = bytes.NewReader(encoded)
	}
	// The host is only there because HTTP needs one.
	address := url.URL{Scheme: "http", Host: "docker", Path: client.versionPath + path, RawQuery: query.Encode()}
	request, requestError := http.NewRequestWithContext(ctx, method, address.String(), encodedBody)
	if requestError != nil {
		return nil, requestError
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, sendError := client.httpClient.Do(request)
	if sendError != nil {
		return nil, sendError
	}
	if response.StatusCode < http.StatusBadRequest {
		return response.Body, nil
	}
	defer closeAnswer(response.Body)
	var refusal struct {
		Message string `json:"message"`
	}
	answer, readError := io.ReadAll(io.LimitReader(response.Body, maximumAnswerBytes))
	if readError != nil || json.Unmarshal(answer, &refusal) != nil {
		refusal.Message = "(no readable explanation)"
	}
	return nil, &StatusError{StatusCode: response.StatusCode, Message: shortened(refusal.Message)}
}

// request sends a request whose answer has nothing to read.
func (client *Client) request(ctx context.Context, method, path string, query url.Values) error {
	return client.requestJSON(ctx, method, path, query, nil, nil)
}

// requestJSON sends body as JSON, unless it's nil, and decodes the answer into
// result, unless that is nil.
func (client *Client) requestJSON(ctx context.Context, method, path string, query url.Values, body, result any) error {
	requestContext, cancelRequest := context.WithTimeout(ctx, requestTimeLimit)
	defer cancelRequest()
	return client.exchangeJSON(requestContext, method, path, query, body, result)
}

// exchangeJSON is requestJSON without the time limit.
func (client *Client) exchangeJSON(ctx context.Context, method, path string, query url.Values, body, result any) error {
	answer, sendError := client.send(ctx, method, path, query, body)
	if sendError != nil {
		return sendError
	}
	defer closeAnswer(answer)
	if result == nil {
		return nil
	}
	if decodeError := json.NewDecoder(io.LimitReader(answer, maximumAnswerBytes)).Decode(result); decodeError != nil {
		return fmt.Errorf("reading Docker's answer: %w", decodeError)
	}
	return nil
}

// closeAnswer closes an answer that was read as far as it's needed.
func closeAnswer(answer io.Closer) {
	// Nothing was written, so nothing can be lost.
	_ = answer.Close()
}

// shortened returns message cut to a length for a log.
func shortened(message string) string {
	return fmt.Sprintf("%.*s", maximumMessageCharacters, message)
}
