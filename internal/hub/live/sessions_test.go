package live

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"elohim/api"
)

// Tests for spec m2/accounts-and-sessions: a connection ends with its session. AC
// numbers refer to it.

// fakeSessions are sessions that the test ends. A connection's is the one that its
// URL's query names.
type fakeSessions struct {
	// mutex guards endedIDs: connections look their sessions up as they please.
	mutex    sync.Mutex
	endedIDs map[string]bool
	// lookupCount is how many times a session was looked up.
	lookupCount atomic.Int64
}

// end has lookups find that the session has ended. It doesn't tell the channel.
func (sessions *fakeSessions) end(sessionID string) {
	sessions.mutex.Lock()
	defer sessions.mutex.Unlock()
	sessions.endedIDs[sessionID] = true
}

func (sessions *fakeSessions) isOpen(sessionID string) bool {
	sessions.lookupCount.Add(1)
	sessions.mutex.Lock()
	defer sessions.mutex.Unlock()
	return !sessions.endedIDs[sessionID]
}

// startSessionChannel serves channel for sessions, and returns the URL that a
// session's ID completes.
func startSessionChannel(test *testing.T, channel *Channel) (*fakeSessions, string) {
	test.Helper()
	sessions := &fakeSessions{endedIDs: map[string]bool{}}
	url := serveChannelWith(test, channel, func(writer http.ResponseWriter, request *http.Request) {
		sessionID := request.URL.RawQuery
		channel.Serve(writer, request, Session{ID: sessionID, IsOpen: func(context.Context) (bool, error) {
			return sessions.isOpen(sessionID), nil
		}})
	})
	return sessions, url + "/?"
}

// sessionClientCount is how many clients the channel would disconnect if the
// session ended.
func (channel *Channel) sessionClientCount(sessionID string) int {
	channel.mutex.Lock()
	defer channel.mutex.Unlock()
	return len(channel.sessionClients[sessionID])
}

// AC-6: every connection of the sessions that end is closed at once with 4401,
// however many they are, and no other. Nothing published afterwards reaches them.
// They're more than one address may have open at the hub (package hub), whose limit
// isn't in the way here: the channel is served without the hub's listener.
func TestEndingSessionsClosesTheirConnections(test *testing.T) {
	channel := newTestChannel(test, slog.New(slog.DiscardHandler))
	_, url := startSessionChannel(test, channel)
	const connectionsPerSession = 100
	ended := make([]*websocket.Conn, 0, 2*connectionsPerSession)
	for range connectionsPerSession {
		for _, sessionID := range []string{"phone", "tablet"} {
			connection := dial(test, url+sessionID)
			subscribe(test, connection, machineOneState)
			ended = append(ended, connection)
		}
	}
	remaining := dial(test, url+"laptop")
	subscribe(test, remaining, machineOneState)

	channel.EndSessions([]string{"phone", "unknown", "tablet"})
	if publishError := channel.Publish(machineOneState, ChangeData{}); publishError != nil {
		test.Fatal(publishError)
	}
	for _, connection := range ended {
		expectClosed(test, connection, 4401)
	}
	expect(test, remaining, eventType, machineOneState)
	waitFor(test, "the ended sessions to be forgotten", func() bool {
		return channel.sessionClientCount("phone") == 0 && channel.sessionClientCount("tablet") == 0
	})
	if clientCount := channel.sessionClientCount("laptop"); clientCount != 1 {
		test.Errorf("the other session has %d clients, want 1", clientCount)
	}
	channel.EndSessions(nil)
}

// AC-6: a session that ends without a word to the channel, as one that runs out
// does, is found by looking it up again and again.
func TestAConnectionsSessionIsLookedUpWhileItLasts(test *testing.T) {
	channel := newTestChannel(test, slog.New(slog.DiscardHandler))
	if channel.sessionCheckInterval != 30*time.Second {
		test.Errorf("sessions are looked up every %v, want every 30 seconds", channel.sessionCheckInterval)
	}
	channel.sessionCheckInterval = 10 * time.Millisecond
	sessions, url := startSessionChannel(test, channel)
	connection := dial(test, url+"phone")
	subscribe(test, connection, machineOneState)
	lookupsBefore := sessions.lookupCount.Load()
	waitFor(test, "more lookups", func() bool { return sessions.lookupCount.Load() > lookupsBefore+3 })
	if channel.subscriberCount(machineOneState) != 1 {
		test.Error("the connection of an open session ended")
	}
	sessions.end("phone")
	expectClosed(test, connection, 4401)
}

// AC-6: a session that ends between the check of the request and the registration of
// its connection is found by the lookup after that. The client gets nothing: its
// messages aren't read before.
func TestASessionThatEndsBeforeItsConnectionIsRegisteredIsFound(test *testing.T) {
	channel := newTestChannel(test, slog.New(slog.DiscardHandler))
	registered := make(chan bool, 1)
	letLookUp := make(chan struct{})
	url := serveChannelWith(test, channel, func(writer http.ResponseWriter, request *http.Request) {
		channel.Serve(writer, request, Session{ID: "phone", IsOpen: func(ctx context.Context) (bool, error) {
			registered <- channel.sessionClientCount("phone") == 1
			select {
			case <-letLookUp:
			case <-ctx.Done():
			}
			return false, nil
		}})
	})
	connection := dial(test, url)
	send(test, connection, subscribeMessage(subscribeType, machineOneState))
	if !<-registered {
		test.Error("the session was looked up before EndSessions would find its connection")
	}
	time.Sleep(quietPeriod)
	if channel.subscriberCount(machineOneState) != 0 {
		test.Error("a message was read before the session was looked up")
	}
	close(letLookUp)
	expectClosed(test, connection, 4401)
}

// A session that can't be looked up ends the connection as a failure of the hub,
// which the log explains and the client doesn't hear.
func TestAConnectionEndsIfItsSessionCannotBeLookedUp(test *testing.T) {
	recorder := &logRecorder{}
	channel := newTestChannel(test, slog.New(slog.NewTextHandler(recorder, nil)))
	url := serveChannelWith(test, channel, func(writer http.ResponseWriter, request *http.Request) {
		channel.Serve(writer, request, Session{ID: "phone", IsOpen: func(context.Context) (bool, error) {
			return false, errors.New("the disk is gone")
		}})
	})
	expectClosed(test, dial(test, url), websocket.StatusInternalError)
	waitFor(test, "the log line", func() bool {
		return strings.Contains(strings.Join(recorder.lines(), "\n"), "the disk is gone")
	})
}

// AC-6: a client that doesn't take the close message can't keep its connection.
func TestAnEndedSessionsConnectionIsCut(test *testing.T) {
	channel := newTestChannel(test, slog.New(slog.DiscardHandler))
	channel.slowCloseTimeout = 100 * time.Millisecond
	client, held := dialHeld(test, channel, closeFrame)
	subscribe(test, client, machineOneState)
	channel.EndSessions([]string{openSession.ID})
	held.awaitHeld(test)
	select {
	case <-held.closeSignal:
	case <-time.After(3 * time.Second): // before the library gives up by itself
		test.Error("the connection of an ended session is still open")
	}
}

// The code that clients go by is the one in the contract.
func TestTheSchemaHasTheCodeOfAnEndedSession(test *testing.T) {
	if want := fmt.Sprintf("closes the connection with code %d", sessionEndedStatus); !strings.Contains(string(api.LiveSchema()), want) {
		test.Errorf("live.schema.json doesn't say %q", want)
	}
}
