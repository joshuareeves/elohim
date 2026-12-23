package httpserver

import (
	"context"
	"fmt"
	"io"
	"net/http"

	"elohim/internal/hub/accounts"
	"elohim/internal/hub/audit"
)

// fixtureSessionToken is the token of fixtureSession.
const fixtureSessionToken = "token-of-maple"

// fixtureSession is the session of an admin, for tests of what the operations do.
// permissions_test.go has who may call them.
var fixtureSession = accounts.Session{
	ID: "maplesessionid", User: accounts.User{ID: "mapleid", Username: "maple", Role: accounts.RoleAdmin},
}

// fixtureSessions is a session store that has only fixtureSession.
type fixtureSessions struct{}

func (fixtureSessions) Session(_ context.Context, token string, _ bool) (accounts.Session, error) {
	if token != fixtureSessionToken {
		return accounts.Session{}, accounts.ErrNoSession
	}
	return fixtureSession, nil
}

func (fixtureSessions) IsSessionOpen(_ context.Context, sessionID string) (bool, error) {
	return sessionID == fixtureSession.ID, nil
}

func (fixtureSessions) UnfinishedSignIn(context.Context, string) (accounts.UnfinishedSignIn, error) {
	return accounts.UnfinishedSignIn{}, accounts.ErrNoUnfinishedSignIn
}

// newRequest is newRequestWithoutSession with fixtureSession's cookie.
func newRequest(method, target string, body io.Reader) *http.Request {
	request := newRequestWithoutSession(method, target, body)
	setSessionToken(request, fixtureSessionToken)
	return request
}

// setSessionToken gives request the session's cookie, beside another one.
func setSessionToken(request *http.Request, sessionToken string) {
	request.Header.Set("Cookie", fmt.Sprintf("other=1; %s=%s", sessionCookieName, sessionToken))
}

// addCookie adds a cookie to those that request has.
func addCookie(request *http.Request, name, value string) {
	request.Header.Add("Cookie", fmt.Sprintf("%s=%s", name, value))
}

// isByFixtureUser says whether the entry has fixtureSession's user as its actor, from
// the address.
func isByFixtureUser(entry audit.Entry, sourceIP string) bool {
	return entry.ActorType == audit.ActorUser && entry.ActorID == fixtureSession.User.ID && entry.ActorName == fixtureSession.User.Username &&
		entry.SessionID == fixtureSession.ID && entry.SourceIP == sourceIP
}
