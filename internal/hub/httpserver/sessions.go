package httpserver

import (
	"context"
	"errors"
	"net/http"
	"time"

	"elohim/internal/hub/accounts"
	"elohim/internal/hub/audit"
)

const (
	// sessionCookieName has the prefix with which browsers take the cookie only
	// from the hub's own name, over HTTPS and for every path. They share cookies
	// between the ports of one name, so it also says whose session it is.
	sessionCookieName = "__Host-elohim-session"
	// signInCookieName is the cookie of an unfinished sign-in, as strict as the
	// session's.
	signInCookieName = "__Host-elohim-sign-in"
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
	return strictCookie(sessionCookieName, token, accounts.SessionMaximumAge)
}

// signInCookie returns the Set-Cookie header that gives a browser the unfinished
// sign-in with this token. Nothing deletes the cookie: once the sign-in has ended, it
// leads to nothing.
func signInCookie(token string) string {
	return strictCookie(signInCookieName, token, accounts.UnfinishedSignInMaximumAge)
}

// strictCookie returns the Set-Cookie header of a cookie that proves who sends a
// request: it's sent only to the hub, over HTTPS, by its own pages, and no script can
// read it.
func strictCookie(name, token string, lifetime time.Duration) string {
	cookie := http.Cookie{
		Name: name, Value: token, Path: "/", MaxAge: int(lifetime.Seconds()),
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

// sessionStore is what the handler needs of the users' sessions (accounts.Store).
type sessionStore interface {
	// Session returns the session with this token, or accounts.ErrNoSession. isUse
	// says that the request counts as use of it.
	Session(ctx context.Context, token string, isUse bool) (accounts.Session, error)
	// IsSessionOpen says whether the session with this ID hasn't ended yet, without
	// counting as use of it.
	IsSessionOpen(ctx context.Context, sessionID string) (bool, error)
	// UnfinishedSignIn returns the unfinished sign-in with this token, or
	// accounts.ErrNoUnfinishedSignIn.
	UnfinishedSignIn(ctx context.Context, token string) (accounts.UnfinishedSignIn, error)
}

// sessionKey is the context key of the request's session.
type sessionKey struct{}

// rememberSession puts the session that the request's cookie belongs to in its
// context, for operations (requestSession). A request without a cookie, or with
// one whose session has ended, goes on without a session, and keeps its cookie:
// a late answer to an old session must not delete a new one's.
func rememberSession(sessions sessionStore, errorHandlers problemErrorHandlers, next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		cookie, cookieError := request.Cookie(sessionCookieName)
		if cookieError != nil { // always http.ErrNoCookie
			next.ServeHTTP(writer, request)
			return
		}
		isUse := request.Header.Get(userPresentHeader) == userPresentValue
		session, sessionError := sessions.Session(request.Context(), cookie.Value, isUse)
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

// requestCaller is the user of the request behind ctx, for the audit entries of what
// an operation does for them. Without a session it's a Caller that the audit log
// refuses, so the operation fails.
func requestCaller(ctx context.Context) audit.Caller {
	session, _ := requestSession(ctx)
	return audit.Caller{
		UserID: session.User.ID, Username: session.User.Username, SessionID: session.ID, SourceIP: sourceIP(ctx),
	}
}

// requestSession is the session of the request behind ctx, if it has one.
func requestSession(ctx context.Context) (session accounts.Session, isSignedIn bool) {
	session, isSignedIn = ctx.Value(sessionKey{}).(accounts.Session)
	return session, isSignedIn
}

// signInTokenKey is the context key of the token in the request's sign-in cookie.
type signInTokenKey struct{}

// rememberSignInToken puts the token of the request's unfinished sign-in in its
// context (signInToken), without looking it up: only the steps of signing in need
// that, and the cookie outlives the sign-in.
func rememberSignInToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		cookie, cookieError := request.Cookie(signInCookieName)
		if cookieError != nil { // always http.ErrNoCookie
			next.ServeHTTP(writer, request)
			return
		}
		next.ServeHTTP(writer, request.WithContext(context.WithValue(request.Context(), signInTokenKey{}, cookie.Value)))
	})
}

// signInToken is the token that the request behind ctx has for its unfinished
// sign-in, or "". It may be any text, and its sign-in may have ended.
func signInToken(ctx context.Context) string {
	token, _ := ctx.Value(signInTokenKey{}).(string)
	return token
}

// unfinishedSignInKey is the context key of the request's unfinished sign-in.
type unfinishedSignInKey struct{}

// requireUnfinishedSignIn lets only requests with an unfinished sign-in through, and
// puts it in their context (requestSignIn). Others get the 401 of a request without a
// session, before anything of their body is read.
func requireUnfinishedSignIn(sessions sessionStore, errorHandlers problemErrorHandlers, next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		signIn, lookupError := sessions.UnfinishedSignIn(request.Context(), signInToken(request.Context()))
		if errors.Is(lookupError, accounts.ErrNoUnfinishedSignIn) {
			writeNoSessionProblem(writer)
			return
		}
		if lookupError != nil {
			errorHandlers.respondToServerError(writer, request, lookupError)
			return
		}
		next.ServeHTTP(writer, request.WithContext(context.WithValue(request.Context(), unfinishedSignInKey{}, signIn)))
	})
}

// requestSignIn is the unfinished sign-in of the request behind ctx, for the
// operations whose route needs one.
func requestSignIn(ctx context.Context) accounts.UnfinishedSignIn {
	signIn, _ := ctx.Value(unfinishedSignInKey{}).(accounts.UnfinishedSignIn)
	return signIn
}
