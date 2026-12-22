package hub

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"elohim/internal/agent"
	"elohim/internal/shared/agentprotocol"
)

// dialLive opens a connection to the live channel of the hub at address, as a
// page of its own UI would. It's closed when the test ends, if it still is open.
func dialLive(ctx context.Context, test *testing.T, address string) *websocket.Conn {
	test.Helper()
	return dialLiveWith(ctx, test, hubClient, address)
}

// dialLiveWith is dialLive with a client of the test's own.
func dialLiveWith(ctx context.Context, test *testing.T, client *http.Client, address string) *websocket.Conn {
	test.Helper()
	sessionToken, isSignedIn := sessionTokens.Load(portOf(test, address))
	if !isSignedIn {
		test.Fatalf("the test isn't signed in to %s", address)
	}
	return dialLiveAs(ctx, test, client, address, sessionToken.(string))
}

// dialLiveAs is dialLiveWith for the session with the token.
func dialLiveAs(ctx context.Context, test *testing.T, client *http.Client, address, sessionToken string) *websocket.Conn {
	test.Helper()
	connection, response, dialError := websocket.Dial(ctx, fmt.Sprintf("wss://%s/api/v1/live", address), &websocket.DialOptions{
		HTTPClient: client, HTTPHeader: http.Header{
			"Origin": {fmt.Sprintf("https://%s", address)}, "Cookie": {fmt.Sprintf("%s=%s", sessionCookie, sessionToken)},
		},
	})
	if response != nil && response.Body != nil {
		// Set only for a refused handshake: an accepted one hands the
		// connection to the library.
		if closeError := response.Body.Close(); closeError != nil {
			test.Error(closeError)
		}
	}
	if dialError != nil {
		test.Fatalf("dialing the live channel: %v", dialError)
	}
	test.Cleanup(func() {
		// The hub may have closed it already; this only releases the client's side.
		_ = connection.CloseNow()
	})
	return connection
}

// ui-shell AC-12: the running hub serves the live channel, and stopping the
// hub disconnects its clients as going away rather than leaving them open.
func TestRunServesTheLiveChannelAndClosesItOnShutdown(test *testing.T) {
	hub := startHub(test, ownerOnlyDirectory(test), "127.0.0.1:0")

	exchangeContext, cancelExchange := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelExchange()
	connection := dialLive(exchangeContext, test, hub.address)
	subscribe := `{"type": "subscribe", "topic": {"kind": "machineState", "machineId": "machine-1"}}`
	if writeError := connection.Write(exchangeContext, websocket.MessageText, []byte(subscribe)); writeError != nil {
		test.Fatal(writeError)
	}
	if _, _, readError := connection.Read(exchangeContext); readError != nil {
		test.Fatalf("waiting for the subscription's acknowledgment: %v", readError)
	}

	// Reading while the hub stops answers its close message, as a browser
	// would; the hub waits a while for that answer.
	readResult := make(chan error, 1)
	go func() {
		_, _, readError := connection.Read(exchangeContext)
		readResult <- readError
	}()
	if stopError := hub.stop(); stopError != nil {
		test.Fatalf("Run returned %v after a clean shutdown, want nil", stopError)
	}
	readError := <-readResult
	if status := websocket.CloseStatus(readError); status != websocket.StatusGoingAway {
		test.Errorf("after shutdown the connection ended with %v, want close status %v", readError, websocket.StatusGoingAway)
	}
}

// ui-shell AC-14: a hub started with the demo serves its state and publishes
// its changes on the live channel; the demo is off by default.
func TestRunWithTheDemoPublishesItsChanges(test *testing.T) {
	config := testConfig(ownerOnlyDirectory(test), "127.0.0.1:0")
	config.Demo = true
	hub := startHubWithConfig(test, config)

	if status, body := get(test, fmt.Sprintf("https://%s/api/v1/demo", hub.address)); status != http.StatusOK {
		test.Fatalf("GET /api/v1/demo answered %d %s, want 200", status, body)
	}
	exchangeContext, cancelExchange := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelExchange()
	connection := dialLive(exchangeContext, test, hub.address)
	subscribe := `{"type": "subscribe", "topic": {"kind": "metricSamples", "machineId": "demo", "series": "core.cpu_usage_ratio"}}`
	if writeError := connection.Write(exchangeContext, websocket.MessageText, []byte(subscribe)); writeError != nil {
		test.Fatal(writeError)
	}
	// The acknowledgment, then a sample within a tick or two.
	for _, want := range []string{`"type":"subscribed"`, `"type":"event"`} {
		_, message, readError := connection.Read(exchangeContext)
		if readError != nil {
			test.Fatalf("waiting for %s: %v", want, readError)
		}
		if !strings.Contains(string(message), want) {
			test.Fatalf("got %s, want a message with %s", message, want)
		}
	}
}

// ui-shell AC-14: without ELOHIM_DEMO, the hub serves no demo.
func TestRunWithoutTheDemoServesNone(test *testing.T) {
	hub := startHub(test, ownerOnlyDirectory(test), "127.0.0.1:0")
	if status, _ := get(test, fmt.Sprintf("https://%s/api/v1/demo", hub.address)); status != http.StatusNotFound {
		test.Errorf("GET /api/v1/demo answered %d, want 404", status)
	}
}

// host-screens AC-4 (settled: live updates): the running hub publishes a machine
// that is added on the fleet's topic, what becomes of the machine on its own,
// and the samples its agent sends on their series'. Stopping it, while the agent
// is connected, logs no error.
func TestRunPublishesWhatItsMachinesDo(test *testing.T) {
	hub := startHub(test, ownerOnlyDirectory(test), "127.0.0.1:0")
	exchangeContext, cancelExchange := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelExchange()
	// follow returns a connection of its own for each topic, so that the order
	// of events on different topics doesn't matter.
	follow := func(topic string) *websocket.Conn {
		test.Helper()
		connection := dialLive(exchangeContext, test, hub.address)
		if writeError := connection.Write(exchangeContext, websocket.MessageText, fmt.Appendf(nil, `{"type":"subscribe","topic":%s}`, topic)); writeError != nil {
			test.Fatal(writeError)
		}
		expectMessage(exchangeContext, test, connection, fmt.Sprintf(`{"type":"subscribed","topic":%s}`, topic))
		return connection
	}
	const fleetTopic = `{"kind":"fleet"}`
	fleet := follow(fleetTopic)

	listener, port := listenLoopback(test)
	issued := registerMachine(test, hub.address, port)
	expectMessage(exchangeContext, test, fleet, fmt.Sprintf(`{"type":"event","topic":%s,"data":{}}`, fleetTopic))

	stateTopic := fmt.Sprintf(`{"kind":"machineState","machineId":"%s"}`, issued.MachineID)
	uptimeTopic := fmt.Sprintf(`{"kind":"metricSamples","machineId":"%s","series":"core.uptime_seconds"}`, issued.MachineID)
	state, uptime := follow(stateTopic), follow(uptimeTopic)
	metrics := agent.NewMetricBuffer(time.Now, slog.New(slog.DiscardHandler))
	sampledAt := time.Now().UnixMilli()
	metrics.Add([]*agentprotocol.MetricSample{{Namespace: "core", Name: "uptime_seconds", TimestampUnixMilliseconds: sampledAt, Value: 1}})
	startAgentWithMetrics(test, listener, issued, metrics)
	expectMessage(exchangeContext, test, state, fmt.Sprintf(`{"type":"event","topic":%s,"data":{}}`, stateTopic))
	expectMessage(exchangeContext, test, uptime, fmt.Sprintf(
		`{"type":"event","topic":%s,"data":{"samples":[{"labels":{},"time":%d,"value":1}]}}`, uptimeTopic, sampledAt))

	// Nobody reads these any more, so the hub would wait for their answer to its
	// close message. An error only says that a connection was gone already, which
	// is as good.
	for _, connection := range []*websocket.Conn{fleet, state, uptime} {
		_ = connection.CloseNow()
	}
	if stopError := hub.stop(); stopError != nil {
		test.Fatalf("Run returned %v after a clean shutdown, want nil", stopError)
	}
	for _, entry := range logEntries(test, hub.logs.String()) {
		if entry["level"] == "ERROR" {
			test.Errorf("the hub logged an error: %v", entry)
		}
	}
}

// quietPeriod is how long a test watches that something doesn't happen. A hub
// that does it needs a few milliseconds.
const quietPeriod = 500 * time.Millisecond

// host-screens AC-4 (settled: live updates): a hub that stops closes the live
// channel only after the dialer has ended, since the dialer publishes to it.
func TestRunClosesTheLiveChannelAfterTheDialer(test *testing.T) {
	held, letGo := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(letGo) })
	// Also if the test fails: the hub can't stop before.
	defer release()
	holdOnce := sync.OnceFunc(func() {
		close(held)
		<-letGo
	})
	config := testConfig(ownerOnlyDirectory(test), "127.0.0.1:0")
	// The message is the dialer's, at the end of an attempt: holding what logs it
	// keeps the dialer from ending.
	hub := startHubRunning(test, config.DataDirectory, func(ctx context.Context, logger *slog.Logger) error {
		return Run(ctx, config, slog.New(holdingHandler{Handler: logger.Handler(), message: "the agent wasn't reached", hold: holdOnce}))
	})
	exchangeContext, cancelExchange := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelExchange()
	connection := dialLive(exchangeContext, test, hub.address)
	listener, port := listenLoopback(test)
	if closeError := listener.Close(); closeError != nil {
		test.Fatal(closeError)
	}
	registerMachine(test, hub.address, port)
	select {
	case <-held:
	case <-exchangeContext.Done():
		test.Fatal("the dialer didn't try to reach the machine")
	}

	disconnected := make(chan error, 1)
	go func() {
		_, _, readError := connection.Read(exchangeContext)
		disconnected <- readError
	}()
	stopped := make(chan error, 1)
	go func() { stopped <- hub.stop() }()
	select {
	case readError := <-disconnected:
		test.Fatalf("the live channel closed while the dialer still ran: %v", readError)
	case <-time.After(quietPeriod):
	}
	release()
	if status := websocket.CloseStatus(<-disconnected); status != websocket.StatusGoingAway {
		test.Errorf("the connection ended with close status %v, want %v", status, websocket.StatusGoingAway)
	}
	if stopError := <-stopped; stopError != nil {
		test.Errorf("Run returned %v after a clean shutdown, want nil", stopError)
	}
}

// holdingHandler is a slog.Handler that calls hold before it handles a record
// with message: what logs it waits there for as long as hold takes.
type holdingHandler struct {
	slog.Handler

	message string
	hold    func()
}

func (handler holdingHandler) Handle(ctx context.Context, record slog.Record) error {
	if record.Message == handler.message {
		handler.hold()
	}
	return handler.Handler.Handle(ctx, record)
}

func (handler holdingHandler) WithAttrs(attributes []slog.Attr) slog.Handler {
	handler.Handler = handler.Handler.WithAttrs(attributes)
	return handler
}

func (handler holdingHandler) WithGroup(name string) slog.Handler {
	handler.Handler = handler.Handler.WithGroup(name)
	return handler
}

// expectMessage reads the next message of the live channel, which must be want.
func expectMessage(ctx context.Context, test *testing.T, connection *websocket.Conn, want string) {
	test.Helper()
	_, message, readError := connection.Read(ctx)
	if readError != nil {
		test.Fatalf("waiting for %s: %v", want, readError)
	}
	if strings.TrimSpace(string(message)) != want {
		test.Fatalf("got %s, want %s", message, want)
	}
}
