package hub

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// ui-shell AC-12: the running hub serves the live channel, and stopping the
// hub disconnects its clients as going away rather than leaving them open.
func TestRunServesTheLiveChannelAndClosesItOnShutdown(test *testing.T) {
	hub := startHub(test, ownerOnlyDirectory(test), "127.0.0.1:0")

	exchangeContext, cancelExchange := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelExchange()
	connection, response, dialError := websocket.Dial(exchangeContext, fmt.Sprintf("ws://%s/api/v1/live", hub.address),
		&websocket.DialOptions{HTTPHeader: map[string][]string{"Origin": {"http://" + hub.address}}})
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
	defer func() {
		// Closed by the hub already; this only releases the client's side.
		_ = connection.CloseNow()
	}()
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

	if status, body := get(test, fmt.Sprintf("http://%s/api/v1/demo", hub.address)); status != http.StatusOK {
		test.Fatalf("GET /api/v1/demo answered %d %s, want 200", status, body)
	}
	exchangeContext, cancelExchange := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelExchange()
	connection, response, dialError := websocket.Dial(exchangeContext, fmt.Sprintf("ws://%s/api/v1/live", hub.address),
		&websocket.DialOptions{HTTPHeader: map[string][]string{"Origin": {"http://" + hub.address}}})
	if response != nil && response.Body != nil {
		if closeError := response.Body.Close(); closeError != nil {
			test.Error(closeError)
		}
	}
	if dialError != nil {
		test.Fatalf("dialing the live channel: %v", dialError)
	}
	defer func() {
		_ = connection.CloseNow() // the test is over; there's no one to tell
	}()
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
	if status, _ := get(test, fmt.Sprintf("http://%s/api/v1/demo", hub.address)); status != http.StatusNotFound {
		test.Errorf("GET /api/v1/demo answered %d, want 404", status)
	}
}
