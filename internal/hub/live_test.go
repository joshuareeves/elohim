package hub

import (
	"context"
	"fmt"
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
