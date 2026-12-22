package httpserver

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// Tests for spec m2/accounts-and-sessions, task i: the limits on what one
// connection can make the hub hold. AC numbers refer to it.

// AC-19: setup and sign-in take a body of 16 KiB and no larger one, declared or
// not, also when the path is written another way.
func TestBodiesOfSetupAndSignInHaveASmallerLimit(test *testing.T) {
	const wantLimit = 16 * 1024
	for _, path := range []string{"/api/v1/setup", "/api/v1/session", "/api/v1/set%75p"} {
		for _, isDeclared := range []bool{true, false} {
			test.Run(fmt.Sprintf("%s, declared: %v", path, isDeclared), func(test *testing.T) {
				send := func(bodyBytes int) *httptest.ResponseRecorder {
					emptyBody := `{"unknown": ""}`
					body := fmt.Sprintf(`{"unknown": "%s"}`, strings.Repeat("a", bodyBytes-len(emptyBody)))
					request := newRequestWithoutSession(http.MethodPost, path, strings.NewReader(body))
					request.Header.Set("Content-Type", "application/json")
					if !isDeclared {
						request.ContentLength = -1
					}
					response, _ := serve(operations{}, request)
					return response
				}

				if detail := checkProblem(test, send(wantLimit+1), http.StatusRequestEntityTooLarge); !strings.Contains(detail, "16 KiB") {
					test.Errorf("the detail is %q, want it to name the limit of 16 KiB", detail)
				}
				// Read as a whole, and then refused for its field.
				if response := send(wantLimit); response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "/unknown") {
					test.Errorf("a body of 16 KiB got %d %s, want a 400 for its field", response.Code, response.Body)
				}
			})
		}
	}
}

// AC-19: with both protocols, a request with 15 KiB of headers is answered and
// one with 24 KiB isn't. The same goes for one with 90 header values and one with
// 110.
func TestHeadersAreLimited(test *testing.T) {
	server := startHTTPSServer(test, func(server *http.Server) {
		server.Handler = newHandler(slog.New(slog.DiscardHandler), setupOperations{}, nil, fixtureUI, fixtureBoundAddress, nil)
	})
	cases := []struct {
		name                   string
		valueCount, valueBytes int
		wantAnswered           bool
	}{
		{"15 KiB", 1, 15 * 1024, true},
		{"24 KiB", 1, 24 * 1024, false},
		{"90 values", 90, 1, true},
		{"110 values", 110, 1, false},
	}
	for _, testCase := range cases {
		for protocolMajor := 1; protocolMajor <= 2; protocolMajor++ {
			test.Run(fmt.Sprintf("%s over HTTP/%d", testCase.name, protocolMajor), func(test *testing.T) {
				transport := &http.Transport{
					TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: server.roots}, ForceAttemptHTTP2: protocolMajor == 2,
				}
				defer transport.CloseIdleConnections()
				client := &http.Client{Transport: transport}
				// The first answer tells an HTTP/2 client the hub's limit.
				if status, sendError := getSetup(test, client, server, http.Header{}); status != http.StatusOK {
					test.Fatalf("without more headers: %d, %v", status, sendError)
				}
				header := http.Header{}
				for valueNumber := range testCase.valueCount {
					header.Set(fmt.Sprintf("Test-%d", valueNumber), strings.Repeat("a", testCase.valueBytes))
				}

				status, sendError := getSetup(test, client, server, header)

				if testCase.wantAnswered && status != http.StatusOK {
					test.Errorf("answered with %d (%v), want 200", status, sendError)
				}
				// An HTTP/2 client that keeps to the limit doesn't send too large ones.
				isRefused := status == http.StatusRequestHeaderFieldsTooLarge ||
					(sendError != nil && strings.Contains(sendError.Error(), "larger than peer's advertised limit"))
				if !testCase.wantAnswered && !isRefused {
					test.Errorf("answered with %d (%v), want it refused", status, sendError)
				}
			})
		}
	}
}

// setupOperations answers only whether setup is needed, which anyone may ask.
type setupOperations struct {
	StrictServerInterface // nil: no other operation may be called
}

func (setupOperations) GetSetup(context.Context, GetSetupRequestObject) (GetSetupResponseObject, error) {
	return GetSetup200JSONResponse{IsNeeded: true}, nil
}

// getSetup asks with these headers alone, so without a session, whether setup is
// needed, and returns the answer's status.
func getSetup(test *testing.T, client *http.Client, server httpsServer, header http.Header) (int, error) {
	test.Helper()
	timeoutContext, cancel := context.WithTimeout(context.Background(), liveTestTimeout)
	defer cancel()
	request := server.newRequest(timeoutContext, test, http.MethodGet, "/api/v1/setup", nil)
	request.Header = header
	response, sendError := client.Do(request)
	if sendError != nil {
		return 0, sendError
	}
	return readRefusal(test, response).status, nil
}

// AC-19: over HTTP/2 a connection has at most 8 requests at a time. A client
// with more of them opens other connections for the rest, and gets them all
// answered.
func TestAConnectionHasALimitedNumberOfRequestsAtATime(test *testing.T) {
	const wantLimit, requestCount = 8, 40
	const wantBody = "the end of the answer"
	clientAddresses := make(chan string, requestCount)
	endSignal := make(chan struct{})
	server := startHTTPSServer(test, func(server *http.Server) {
		server.Handler = http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			clientAddresses <- request.RemoteAddr
			_ = http.NewResponseController(writer).Flush() // if it fails, the client's request does too
			select {
			case <-endSignal:
				_, _ = io.WriteString(writer, wantBody) // the client checks what it gets
			case <-request.Context().Done(): // the test has failed
			}
		})
	})
	transport := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: server.roots}, ForceAttemptHTTP2: true}
	defer transport.CloseIdleConnections()
	timeoutContext, cancel := context.WithTimeout(context.Background(), liveTestTimeout)
	defer cancel()

	// Every request goes out once the answer to the one before has begun, and none
	// of them ends. So the client knows the limit of each connection, which comes
	// before the first answer. Until then net/http's client assumes 100, and a
	// request above the limit can fail with a PROTOCOL_ERROR.
	requestCounts := map[string]int{}
	sendResults := make(chan error)
	answerResults := make(chan error, requestCount)
	for openCount := range requestCount {
		request := server.newRequest(timeoutContext, test, http.MethodGet, "/", nil)
		go func() {
			response, sendError := transport.RoundTrip(request)
			sendResults <- sendError
			if sendError != nil {
				return
			}
			body, readError := io.ReadAll(response.Body)
			var answerError error
			if response.ProtoMajor != 2 || string(body) != wantBody {
				answerError = fmt.Errorf("answered over HTTP/%d with %q, want HTTP/2 with %q", response.ProtoMajor, body, wantBody)
			}
			answerResults <- errors.Join(readError, answerError, response.Body.Close())
		}()
		if sendError := <-sendResults; sendError != nil {
			test.Fatalf("with %d requests open: %v", openCount, sendError)
		}
		requestCounts[<-clientAddresses]++
	}
	for clientAddress, openCount := range requestCounts {
		if openCount > wantLimit {
			test.Errorf("the connection from %s had %d requests at a time, want at most %d", clientAddress, openCount, wantLimit)
		}
	}

	close(endSignal)
	for range requestCount {
		if answerError := <-answerResults; answerError != nil {
			test.Error(answerError)
		}
	}
}

// http2Setting is the number of a setting that a server tells its client (RFC
// 9113, section 6.5.2).
type http2Setting uint16

// AC-19: what the hub tells an HTTP/2 client about its limits. net/http holds a
// client that ignores them to them as well.
func TestHTTP2ClientsAreToldTheLimits(test *testing.T) {
	server := startHTTPSServer(test, func(*http.Server) {})
	dialer := tls.Dialer{Config: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: server.roots, NextProtos: []string{"h2"}}}
	timeoutContext, cancel := context.WithTimeout(context.Background(), liveTestTimeout)
	defer cancel()
	connection, dialError := dialer.DialContext(timeoutContext, "tcp", server.address)
	if dialError != nil {
		test.Fatal(dialError)
	}
	defer func() { _ = connection.Close() }() // nothing was written that could be lost
	if deadlineError := connection.SetDeadline(time.Now().Add(liveTestTimeout)); deadlineError != nil {
		test.Fatal(deadlineError)
	}

	// The preface, an empty SETTINGS frame and a PING, whose answer comes after
	// all that the hub says by itself.
	greeting := "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n" + "\x00\x00\x00\x04\x00\x00\x00\x00\x00" +
		"\x00\x00\x08\x06\x00\x00\x00\x00\x00" + "12345678"
	if _, writeError := io.WriteString(connection, greeting); writeError != nil {
		test.Fatal(writeError)
	}

	settingsType, settingsPayload := readHTTP2Frame(test, connection)
	if settingsType != 4 {
		test.Fatalf("the first frame has type %d, want 4 (SETTINGS)", settingsType)
	}
	settings := map[http2Setting]uint32{}
	for ; len(settingsPayload) >= 6; settingsPayload = settingsPayload[6:] {
		settings[http2Setting(binary.BigEndian.Uint16(settingsPayload))] = binary.BigEndian.Uint32(settingsPayload[2:])
	}
	for _, limit := range []struct {
		name    string
		setting http2Setting
		want    uint32
	}{
		{"requests at a time", 3, 8},
		{"bytes of a frame", 5, 16 * 1024},
		{"bytes of a request's headers", 6, 16*1024 + 320}, // net/http adds 32 for each of ten headers
	} {
		if settings[limit.setting] != limit.want {
			test.Errorf("%s: %d, want %d", limit.name, settings[limit.setting], limit.want)
		}
	}

	// A connection starts with 65,535 bytes, to which the hub may add.
	unreadBytes := 65535
	for {
		frameType, payload := readHTTP2Frame(test, connection)
		if frameType == 6 { // PING
			break
		}
		if frameType == 8 { // WINDOW_UPDATE
			unreadBytes += int(binary.BigEndian.Uint32(payload))
		}
	}
	if unreadBytes > 64*1024 {
		test.Errorf("unread bytes of all bodies of a connection: %d, want at most %d", unreadBytes, 64*1024)
	}
}

// readHTTP2Frame reads the next frame from connection.
func readHTTP2Frame(test *testing.T, connection net.Conn) (frameType byte, payload []byte) {
	test.Helper()
	frameHeader := make([]byte, 9)
	if _, headerError := io.ReadFull(connection, frameHeader); headerError != nil {
		test.Fatal(headerError)
	}
	payload = make([]byte, binary.BigEndian.Uint32(append([]byte{0}, frameHeader[:3]...)))
	if _, payloadError := io.ReadFull(connection, payload); payloadError != nil {
		test.Fatal(payloadError)
	}
	return frameHeader[3], payload
}

// largestWriteRecorder records the size of the largest write to it.
type largestWriteRecorder struct {
	*httptest.ResponseRecorder
	largestWriteBytes int
}

func (recorder *largestWriteRecorder) Write(data []byte) (int, error) {
	recorder.largestWriteBytes = max(recorder.largestWriteBytes, len(data))
	return recorder.ResponseRecorder.Write(data)
}

// AC-19: a file of the UI is sent whole, but in small pieces, so that a client
// that doesn't read its answers makes the hub hold only one of them for each. A
// request for parts of it gets all of it: net/http sends several parts in larger
// pieces.
func TestFilesAreSentInSmallPieces(test *testing.T) {
	content := strings.Repeat("0123456789", 20_000)
	for _, ranges := range []string{"", "bytes=0-99999", "bytes=0-99999,100000-199999"} {
		test.Run(fmt.Sprintf("Range %q", ranges), func(test *testing.T) {
			recorder := &largestWriteRecorder{ResponseRecorder: httptest.NewRecorder()}
			request := newRequest(http.MethodGet, "/assets/large.js", nil)
			if ranges != "" {
				request.Header.Set("Range", ranges)
			}
			serveUI(fstest.MapFS{"assets/large.js": {Data: []byte(content)}}).ServeHTTP(recorder, request)
			if recorder.Code != http.StatusOK || recorder.Body.String() != content {
				test.Errorf("got %d with %d bytes, want 200 with the file's %d", recorder.Code, recorder.Body.Len(), len(content))
			}
			if recorder.largestWriteBytes > 4*1024 {
				test.Errorf("a piece has %d bytes, want at most 4 KiB", recorder.largestWriteBytes)
			}
		})
	}
}

// AC-19: an answer doesn't repeat the query, which would make it several times as
// long. http.ServeMux would redirect some paths to a cleaned one, and net/http's
// file server redirects others (a path ending in /index.html, or a file's with a
// slash after it); both copy the query into the Location.
func TestAnswersDoNotRepeatTheQuery(test *testing.T) {
	query := strings.Repeat("&", 10_000)
	// The mux's paths get a refusal instead of a redirect, whoever asks.
	for _, testCase := range []struct {
		path                            string
		wantStatus, wantAnonymousStatus int
	}{
		{"/api", 404, 401},
		{"//hosts", 404, 404},
		{"/hosts/../assets", 404, 404},
		{"/hosts/./", 404, 404},
		{"/api/v1//setup", 404, 404},
		{"/api/v1/../v1/setup", 404, 404},
	} {
		test.Run(testCase.path, func(test *testing.T) {
			target := "https://127.0.0.1" + testCase.path + "?" + query
			check := func(request *http.Request, wantStatus int) {
				test.Helper()
				response, _ := serve(operations{}, request)
				checkProblem(test, response, wantStatus)
				if location := response.Header().Get("Location"); location != "" || response.Body.Len() > 1024 {
					test.Errorf("the answer has a location of %d bytes and a body of %d, want none and at most 1 KiB", len(location), response.Body.Len())
				}
			}
			check(newRequest(http.MethodGet, target, nil), testCase.wantStatus)
			check(newRequestWithoutSession(http.MethodGet, target, nil), testCase.wantAnonymousStatus)
		})
	}
	// The file server still redirects these, but without the query.
	for _, path := range []string{"/index.html", "/assets/index-abc123.js/", "/favicon.ico/"} {
		test.Run(path, func(test *testing.T) {
			response, _ := serve(operations{}, newRequest(http.MethodGet, "https://127.0.0.1"+path+"?"+query, nil))
			if response.Code != http.StatusMovedPermanently {
				test.Errorf("status %d, want %d", response.Code, http.StatusMovedPermanently)
			}
			location := response.Header().Get("Location")
			if len(location) > 1024 || response.Body.Len() > 1024 {
				test.Errorf("the redirect to %q has a location of %d bytes and a body of %d, want both under 1 KiB (no copied query)", location, len(location), response.Body.Len())
			}
		})
	}
}

// AC-19: refusing such paths leaves the others alone, those with a slash at the
// end or an escaped one included.
func TestPathsWithoutEmptyPartsAreServed(test *testing.T) {
	for _, path := range []string{"/", "/hosts", "/hosts/", "/hosts/a%2F%2Fb", "/hosts/a..b"} {
		response, _ := serve(operations{}, newRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusOK || response.Body.String() != fixtureIndex {
			test.Errorf("%s: %d %q, want 200 with the UI", path, response.Code, response.Body)
		}
	}
}
