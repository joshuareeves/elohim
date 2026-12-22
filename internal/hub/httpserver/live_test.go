package httpserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"elohim/internal/hub/live"
)

// liveTestTimeout bounds every wait on the network in these tests.
const liveTestTimeout = 10 * time.Second

// liveHub is a hub's full handler stack served over HTTPS on real TCP, as the
// live channel needs a connection to take over.
type liveHub struct {
	channel *live.Channel
	// address is the host and port the hub listens on, e.g. 127.0.0.1:41234.
	address string
	// client trusts the server's certificate.
	client *http.Client
}

// startLiveHub serves the hub's handler with the given read timeout. The
// channel is closed, and the server stopped, when the test ends.
func startLiveHub(test *testing.T, readTimeout time.Duration) liveHub {
	test.Helper()
	logger := slog.New(slog.DiscardHandler)
	channel, newError := live.NewChannel(logger)
	if newError != nil {
		test.Fatal(newError)
	}
	return serveLiveHub(test, newHandler(logger, operations{}, fixtureSessions{}, fixtureUI, fixtureBoundAddress, channel), channel, readTimeout)
}

// serveLiveHub is startLiveHub for a handler that has channel as its live channel.
func serveLiveHub(test *testing.T, handler http.Handler, channel *live.Channel, readTimeout time.Duration) liveHub {
	test.Helper()
	server := httptest.NewUnstartedServer(handler)
	server.Config.ReadTimeout = readTimeout
	// As the hub has it. A WebSocket's handshake needs HTTP/1.1 all the same.
	server.EnableHTTP2 = true
	server.StartTLS()
	test.Cleanup(server.Close)
	// Runs before server.Close, which doesn't wait for taken-over
	// connections.
	test.Cleanup(func() {
		closeContext, cancelClose := context.WithTimeout(context.Background(), liveTestTimeout)
		defer cancelClose()
		channel.Close(closeContext)
	})
	return liveHub{channel: channel, address: server.Listener.Addr().String(), client: server.Client()}
}

// refusal is the hub's answer to a request it didn't take over.
type refusal struct {
	status      int
	contentType string
	body        []byte
}

// readRefusal reads and closes a response's body.
func readRefusal(test *testing.T, response *http.Response) refusal {
	test.Helper()
	body, readError := io.ReadAll(response.Body)
	if closeError := response.Body.Close(); readError != nil || closeError != nil {
		test.Fatalf("reading the response body: %v, closing it: %v", readError, closeError)
	}
	return refusal{status: response.StatusCode, contentType: response.Header.Get("Content-Type"), body: body}
}

// dialLive opens the live channel with the given Origin header ("" for
// none). It returns the connection if the hub accepted it (closed when the
// test ends), or else the hub's answer.
func dialLive(test *testing.T, hub liveHub, origin string) (*websocket.Conn, refusal) {
	test.Helper()
	return dialLiveAs(test, hub, origin, fixtureSessionToken)
}

// dialLiveAs is dialLive with the session's cookie, or none for "".
func dialLiveAs(test *testing.T, hub liveHub, origin, sessionToken string) (*websocket.Conn, refusal) {
	test.Helper()
	dialContext, cancelDial := context.WithTimeout(context.Background(), liveTestTimeout)
	defer cancelDial()
	header := http.Header{}
	if sessionToken != "" {
		header.Set("Cookie", fmt.Sprintf("%s=%s", sessionCookieName, sessionToken))
	}
	if origin != "" {
		header.Set("Origin", origin)
	}
	// On success the library has already closed the response's body.
	connection, response, dialError := websocket.Dial(dialContext, fmt.Sprintf("wss://%s%s", hub.address, liveChannelPath),
		&websocket.DialOptions{HTTPClient: hub.client, HTTPHeader: header})
	if dialError != nil {
		if response == nil {
			test.Fatalf("dialing the live channel: %v", dialError)
		}
		return nil, readRefusal(test, response)
	}
	test.Cleanup(func() {
		// The test may have ended the connection already; either way it's
		// closed after this.
		_ = connection.CloseNow()
	})
	return connection, refusal{}
}

// checkLiveRoundTrip subscribes over connection, publishes through the
// channel, and checks the event arrives.
func checkLiveRoundTrip(test *testing.T, hub liveHub, connection *websocket.Conn) {
	test.Helper()
	exchangeContext, cancelExchange := context.WithTimeout(context.Background(), liveTestTimeout)
	defer cancelExchange()
	topic := live.Topic{Kind: live.MachineState, MachineID: "machine-1"}
	subscribe := `{"type": "subscribe", "topic": {"kind": "machineState", "machineId": "machine-1"}}`
	if writeError := connection.Write(exchangeContext, websocket.MessageText, []byte(subscribe)); writeError != nil {
		test.Fatalf("subscribing: %v", writeError)
	}
	for _, wantType := range []string{"subscribed", "event"} {
		_, message, readError := connection.Read(exchangeContext)
		if readError != nil {
			test.Fatalf("waiting for %q: %v", wantType, readError)
		}
		var received struct {
			Type string `json:"type"`
		}
		if decodeError := json.Unmarshal(message, &received); decodeError != nil || received.Type != wantType {
			test.Fatalf("got %s, want a %q message", message, wantType)
		}
		if wantType == "subscribed" {
			if publishError := hub.channel.Publish(topic, map[string]string{"state": "up"}); publishError != nil {
				test.Fatal(publishError)
			}
		}
	}
}

// checkLiveProblem asserts a refusal is a problem with wantStatus.
func checkLiveProblem(test *testing.T, answer refusal, wantStatus int) {
	test.Helper()
	if answer.status != wantStatus || answer.contentType != problemContentType {
		test.Fatalf("status %d, Content-Type %q, body %s; want %d %s",
			answer.status, answer.contentType, answer.body, wantStatus, problemContentType)
	}
	var problem Problem
	if decodeError := json.Unmarshal(answer.body, &problem); decodeError != nil || problem.Status != wantStatus {
		test.Errorf("body %s isn't a %d problem", answer.body, wantStatus)
	}
}

// AC-12 (ui-shell), m2/hub-tls AC-6: the live channel accepts a WebSocket from
// the hub's own origin over HTTPS, and the subscribe and publish round trip works through the hub's
// full handler stack.
func TestLiveChannelAcceptsTheHubsOwnOrigin(test *testing.T) {
	hub := startLiveHub(test, readTimeout)
	connection, answer := dialLive(test, hub, "https://"+hub.address)
	if connection == nil {
		test.Fatalf("the hub's own origin was refused with %d", answer.status)
	}
	checkLiveRoundTrip(test, hub, connection)
}

// AC-12 (ui-shell): a WebSocket from any other origin, or with no Origin at
// all, is refused with a 403 problem (cross-site WebSocket hijacking).
// m2/hub-tls AC-8: so is one over HTTP from the hub's own host and port.
func TestLiveChannelRefusesOtherOrigins(test *testing.T) {
	hub := startLiveHub(test, readTimeout)
	port := hub.address[strings.LastIndex(hub.address, ":")+1:]
	origins := []string{
		"",
		"null",
		"https://attacker.example",
		fmt.Sprintf("https://attacker.example:%s", port),
		fmt.Sprintf("https://localhost:%s", port), // the hub's, under another name: a different origin
		"https://127.0.0.1:1",                     // another port on the same machine
		fmt.Sprintf("https://127.0.0.1.attacker.example:%s", port),
		fmt.Sprintf("file://127.0.0.1:%s", port),
		fmt.Sprintf("https://%s.attacker.example", hub.address),
		fmt.Sprintf("http://%s", hub.address), // the hub's host and port, another scheme
	}
	for _, origin := range origins {
		test.Run(origin, func(test *testing.T) {
			connection, answer := dialLive(test, hub, origin)
			if connection != nil {
				test.Fatal("the connection was accepted")
			}
			checkLiveProblem(test, answer, http.StatusForbidden)
		})
	}
}

// API errors are problem details on the live path too: a plain GET (no
// WebSocket handshake) and a malformed handshake get problems, not the
// WebSocket library's plain text, and other methods a 405 problem.
func TestLiveChannelHandshakeErrorsAreProblems(test *testing.T) {
	hub := startLiveHub(test, readTimeout)
	liveURL := fmt.Sprintf("https://%s%s", hub.address, liveChannelPath)
	origin := "https://" + hub.address
	// A well-formed handshake key (any 16 bytes, base64), so only the
	// version is wrong.
	handshakeKey := base64.StdEncoding.EncodeToString(make([]byte, 16))
	cases := []struct {
		name, method string
		header       map[string]string
		wantStatus   int
	}{
		{"plain GET", http.MethodGet, nil, http.StatusUpgradeRequired},
		{
			"unsupported WebSocket version", http.MethodGet,
			map[string]string{"Connection": "Upgrade", "Upgrade": "websocket", "Sec-WebSocket-Version": "8", "Sec-WebSocket-Key": handshakeKey},
			http.StatusBadRequest,
		},
		{"POST", http.MethodPost, nil, http.StatusMethodNotAllowed},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			requestContext, cancelRequest := context.WithTimeout(context.Background(), liveTestTimeout)
			defer cancelRequest()
			request, requestError := http.NewRequestWithContext(requestContext, testCase.method, liveURL, nil)
			if requestError != nil {
				test.Fatal(requestError)
			}
			request.Header.Set("Origin", origin)
			setSessionToken(request, fixtureSessionToken)
			for name, value := range testCase.header {
				request.Header.Set(name, value)
			}
			response, sendError := hub.client.Do(request)
			if sendError != nil {
				test.Fatal(sendError)
			}
			checkLiveProblem(test, readRefusal(test, response), testCase.wantStatus)
		})
	}
}

// A handshake the channel refuses because it's closed, or full, is a 503
// problem.
func TestLiveChannelRefusalsAreProblems(test *testing.T) {
	hub := startLiveHub(test, readTimeout)
	closeContext, cancelClose := context.WithTimeout(context.Background(), liveTestTimeout)
	defer cancelClose()
	hub.channel.Close(closeContext)

	connection, answer := dialLive(test, hub, "https://"+hub.address)
	if connection != nil {
		test.Fatal("a closed channel accepted a connection")
	}
	checkLiveProblem(test, answer, http.StatusServiceUnavailable)
}

// A server error written during the handshake becomes the generic
// internal-error problem: its text may describe internals.
func TestHandshakeServerErrorsAreInternalErrorProblems(test *testing.T) {
	for _, status := range []int{http.StatusInternalServerError, http.StatusBadGateway} {
		recorder := httptest.NewRecorder()
		http.Error(&handshakeProblemWriter{ResponseWriter: recorder}, "dial tcp 10.0.0.5:5432: refused", status)
		answer := readRefusal(test, recorder.Result())
		checkLiveProblem(test, answer, status)
		var problem Problem
		if decodeError := json.Unmarshal(answer.body, &problem); decodeError != nil || problem.Detail == nil || *problem.Detail != internalErrorDetail {
			test.Errorf("status %d gave %s, want the internal-error problem", status, answer.body)
		}
	}
}

// AC-12 (ui-shell), hub-skeleton AC 12: a live connection outlives the
// server's ReadTimeout. The takeover that clears the deadline is tested on
// its own in internal/hub/live: Go's net/http currently clears it as well,
// though http.Hijacker's contract leaves it to the caller.
func TestLiveConnectionsOutliveTheReadTimeout(test *testing.T) {
	const shortReadTimeout = 200 * time.Millisecond
	hub := startLiveHub(test, shortReadTimeout)
	connection, answer := dialLive(test, hub, "https://"+hub.address)
	if connection == nil {
		test.Fatalf("the connection was refused with %d", answer.status)
	}
	time.Sleep(3 * shortReadTimeout)
	checkLiveRoundTrip(test, hub, connection)
}
