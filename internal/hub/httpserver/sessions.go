package httpserver

import (
	"context"
	"errors"
	"net/http"

	"elohim/internal/hub/accounts"
)

const (
	// sessionCookieName has the prefix with which browsers take the cookie only
	// from the hub's own name, over HTTPS and for every path. They share cookies
	// between the ports of one name, so it also says whose session it is.
	sessionCookieName = "__Host-elohim-session"
	// userPresentHeader is on a request, as userPresentValue, when the client's
	// user did something within the last minute. Without it the request doesn't
	// count as use of the session: open pages send requests by themselves.
	userPresentHeader = "Elohim-User-Present"
	userPresentValue  = "true"
)

// sessionCookie returns the Set-Cookie header that gives a browser the session
// with this token. The browser keeps it as long as a session can last, also when
// it is closed (decided by the owner). When the session ends is for the hub to
// decide, by its own two times.
func sessionCookie(token string) string {
	cookie := http.Cookie{
		Name: sessionCookieName, Value: token, Path: "/", MaxAge: int(accounts.SessionMaximumAge.Seconds()),
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	}
	return cookie.String()
}

// deletedSessionCookie returns the Set-Cookie header with which a browser deletes
// the session's cookie. Only signing out may send it: a late answer to an old
// session must not delete a new one's.
func deletedSessionCookie() string {
	cookie := http.Cookie{
		Name: sessionCookieName, Path: "/", MaxAge: -1, // which is sent as 0
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	}
	return cookie.String()
}

// sessionKey is the context key of the request's session.
type sessionKey struct{}

// rememberSession puts the session that the request's cookie belongs to in its
// context, for operations (requestSession). A request without a cookie, or with
// one whose session has ended, goes on without a session, and keeps its cookie:
// a late answer to an old session must not delete a new one's.
func rememberSession(accountStore *accounts.Store, errorHandlers problemErrorHandlers, next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		cookie, cookieError := request.Cookie(sessionCookieName)
		if cookieError != nil { // always http.ErrNoCookie
			next.ServeHTTP(writer, request)
			return
		}
		isUse := request.Header.Get(userPresentHeader) == userPresentValue
		session, sessionError := accountStore.Session(request.Context(), cookie.Value, isUse)
		if errors.Is(sessionError, accounts.ErrNoSession) {
			next.ServeHTTP(writer, request)
			return
		}
		if sessionError != nil {
			errorHandlers.respondToServerError(writer, request, sessionError)
			return
		}
		next.ServeHTTP(writer, request.WithContext(context.WithValue(request.Context(), sessionKey{}, session)))
	})
}

// requestSession is the session of the request behind ctx, if it has one.
func requestSession(ctx context.Context) (session accounts.Session, isSignedIn bool) {
	session, isSignedIn = ctx.Value(sessionKey{}).(accounts.Session)
	return session, isSignedIn
}
