package httpserver

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"testing"

	"github.com/coder/websocket"

	"elohim/internal/hub/accounts"
	"elohim/internal/hub/accounts/accountstest"
	"elohim/internal/hub/live"
)

// Tests for spec m2/accounts-and-sessions, AC-6 and AC-11: the live channel's
// connections belong to a session.

// serveLive serves the API over HTTPS, for live connections. Their requests end when
// they do, so it logs nothing to api.logs, which only one goroutine may use.
func (api wholeAPI) serveLive(test *testing.T) liveHub {
	test.Helper()
	handler := newHandler(slog.New(slog.DiscardHandler), api.operations, api.accountStore, fixtureUI, fixtureBoundAddress, api.liveChannel)
	return serveLiveHub(test, handler, api.liveChannel, readTimeout)
}

// checkLiveEnd reads what was sent before, and checks that the hub then closes the
// connection for the end of its session.
func checkLiveEnd(test *testing.T, connection *websocket.Conn) {
	test.Helper()
	readContext, cancel := context.WithTimeout(context.Background(), liveTestTimeout)
	defer cancel()
	for {
		_, _, readError := connection.Read(readContext)
		if readError == nil {
			continue
		}
		if status := websocket.CloseStatus(readError); status != 4401 {
			test.Errorf("the connection ended with %v, want 4401", readError)
		}
		return
	}
}

// checkStaysOpen checks that the hub still answers on the connection, and then drops
// it.
func checkStaysOpen(test *testing.T, connection *websocket.Conn) {
	test.Helper()
	pingContext, cancel := context.WithTimeout(context.Background(), liveTestTimeout)
	defer cancel()
	var reading sync.WaitGroup
	reading.Go(func() {
		// The answer to a ping is found only while something reads.
		for {
			if _, _, readError := connection.Read(pingContext); readError != nil {
				return
			}
		}
	})
	if pingError := connection.Ping(pingContext); pingError != nil {
		test.Errorf("the connection of another session ended: %v", pingError)
	}
	_ = connection.CloseNow() // the hub may have closed it, which was reported
	reading.Wait()
}

// AC-6: signing out, signing in again and changing the password close the live
// channels of the sessions that they end at once, each of them, and no others.
func TestLiveConnectionsEndWithTheirSession(test *testing.T) {
	const newPassword = "another long password"
	for name, end := range map[string]struct {
		method, path, body string
		// endsOwn says whether the request's own session ends, or else the user's
		// others.
		endsOwn bool
	}{
		"signing out":           {http.MethodDelete, sessionPath, "", true},
		"signing in again":      {http.MethodPost, sessionPath, signInBody("viewer", accountstest.Password), true},
		"changing the password": {http.MethodPut, accountChangePath, passwordChangeBody(accountstest.Password, newPassword), false},
	} {
		test.Run(name, func(test *testing.T) {
			api := newWholeAPI(test)
			hub := api.serveLive(test)
			viewer := accountstest.AddUser(test, api.mainDatabase, "viewer", accounts.RoleViewer)
			operator := accountstest.AddUser(test, api.mainDatabase, "operator", accounts.RoleOperator)
			ownToken, otherToken := api.signInAs(test, viewer).Token, api.signInAs(test, viewer).Token
			dialTwice := func(sessionToken string) []*websocket.Conn {
				connections := make([]*websocket.Conn, 0, 2)
				for range cap(connections) {
					connection, answer := dialLiveAs(test, hub, "https://"+hub.address, sessionToken)
					if connection == nil {
						test.Fatalf("the live channel answers %d %s", answer.status, answer.body)
					}
					// Its session has been looked up once more by the time this is answered.
					checkLiveRoundTrip(test, hub, connection)
					connections = append(connections, connection)
				}
				return connections
			}
			ending, remaining := dialTwice(ownToken), dialTwice(otherToken)
			if !end.endsOwn {
				ending, remaining = remaining, ending
			}
			remaining = append(remaining, dialTwice(api.signInAs(test, operator).Token)...)

			if response, _ := api.serveWatched(end.method, end.path, end.body, ownToken); response.Code >= 300 {
				test.Fatalf("%s answers %d %s", name, response.Code, response.Body)
			}
			for _, connection := range ending {
				checkLiveEnd(test, connection)
			}
			for _, connection := range remaining {
				checkStaysOpen(test, connection)
			}
		})
	}
}

// AC-11: without a session the live channel refuses the handshake with a 401.
func TestTheLiveChannelNeedsASession(test *testing.T) {
	hub := startLiveHub(test, readTimeout)
	for _, sessionToken := range []string{"", "wrong"} {
		connection, answer := dialLiveAs(test, hub, "https://"+hub.address, sessionToken)
		if connection != nil {
			test.Fatalf("the token %q was accepted", sessionToken)
		}
		checkLiveProblem(test, answer, http.StatusUnauthorized)
	}
	// Another site hears nothing about whether somebody is signed in.
	_, answer := dialLiveAs(test, hub, "https://attacker.example", "")
	checkLiveProblem(test, answer, http.StatusForbidden)
}

// endingSessions has a session for the request, which has ended when the live
// channel looks it up.
type endingSessions struct{ fixtureSessions }

func (endingSessions) IsSessionOpen(_ context.Context, sessionID string) (bool, error) {
	return sessionID != fixtureSession.ID, nil
}

// AC-6: a session that ends while the live channel connects ends the connection.
func TestASessionThatEndsDuringTheHandshake(test *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	channel, newError := live.NewChannel(logger)
	if newError != nil {
		test.Fatal(newError)
	}
	handler := newHandler(logger, operations{}, endingSessions{}, fixtureUI, fixtureBoundAddress, channel)
	hub := serveLiveHub(test, handler, channel, readTimeout)
	connection, answer := dialLive(test, hub, "https://"+hub.address)
	if connection == nil {
		test.Fatalf("the live channel answers %d %s", answer.status, answer.body)
	}
	checkLiveEnd(test, connection)
}
