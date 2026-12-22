package hub

import (
	"fmt"
	"net/http"
	"sync"
	"testing"

	"elohim/internal/hub/accounts/accountstest"
)

// sessionCookie is the name of the cookie with a session's token.
const sessionCookie = "__Host-elohim-session"

// sessionTokens has the token of an admin's session for each hub that a test is
// signed in to, by the hub's port: a test may call a hub by several names.
var sessionTokens sync.Map

// signIn has the requests of this package's helpers to hub come from an admin.
func signIn(test *testing.T, hub runningHub, dataDirectory string) {
	test.Helper()
	sessionTokens.Store(portOf(test, hub.address), accountstest.AddAdminSession(test, mainDatabasePath(dataDirectory)))
}

// setSession gives request the cookie of the session that the test has with its hub,
// if any.
func setSession(request *http.Request) {
	if sessionToken, isSignedIn := sessionTokens.Load(request.URL.Port()); isSignedIn {
		request.Header.Set("Cookie", fmt.Sprintf("%s=%s", sessionCookie, sessionToken))
	}
}
