package accounts

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	// sessionIdleTime is how long after its last use a session ends.
	sessionIdleTime = 24 * time.Hour
	// SessionMaximumAge is how long after sign-in a session ends, however much
	// it is used. It's also how long a browser needs to keep the token.
	SessionMaximumAge = 14 * 24 * time.Hour
	// lastUseInterval is how old the stored time of last use gets before
	// another use replaces it, so that not every request writes. A session may
	// then end that much less than sessionIdleTime after its last use.
	lastUseInterval = time.Minute
)

// ErrNoSession is returned by Session for a token that no session has, or one
// whose session has ended.
var ErrNoSession = errors.New("no session has this token")

// Session is a session that hasn't ended.
type Session struct {
	// ID names the session in the audit log. It is no secret, unlike the token.
	ID   string
	User User
}

// SignIn is a session that has just begun.
type SignIn struct {
	Session Session
	// Token is what the session's requests prove themselves with. Give it to the
	// client and to nobody else, the log included: the store has only its hash.
	Token string
}

// Session returns the session with this token, which may be any text from a
// client. isUse says that the session's user is there, which is all that
// keeps it from going idle. It returns ErrNoSession if there is no session
// with the token any more.
func (store *Store) Session(ctx context.Context, token string, isUse bool) (Session, error) {
	now := store.now()
	hash := hashToken(token)
	var session Session
	var lastUsedAt int64
	// How long the index takes to compare hashes gives nothing away: a client
	// can't choose a hash that begins like a stored one.
	readError := store.mainDatabase.QueryRowContext(ctx, `
		SELECT sessions.id, sessions.last_used_at, users.id, users.username, users.role
		FROM sessions JOIN users ON users.id = sessions.user_id
		WHERE sessions.token_hash = ? AND sessions.last_used_at > ? AND sessions.created_at > ?`,
		hash[:], now.Add(-sessionIdleTime).UnixMilli(), now.Add(-SessionMaximumAge).UnixMilli()).
		Scan(&session.ID, &lastUsedAt, &session.User.ID, &session.User.Username, &session.User.Role)
	if errors.Is(readError, sql.ErrNoRows) {
		return Session{}, ErrNoSession
	}
	if readError != nil {
		return Session{}, fmt.Errorf("reading a session: %w", readError)
	}
	if isUse && now.Sub(time.UnixMilli(lastUsedAt)) >= lastUseInterval {
		// Of requests at the same time only the first one writes.
		_, updateError := store.mainDatabase.ExecContext(ctx, "UPDATE sessions SET last_used_at = ? WHERE id = ? AND last_used_at = ?",
			now.UnixMilli(), session.ID, lastUsedAt)
		if updateError != nil {
			return Session{}, fmt.Errorf("recording the use of a session: %w", updateError)
		}
	}
	return session, nil
}

// IsSessionOpen says whether the session with this ID, the ID of a Session, still
// hasn't ended. Use it for what outlives a request, such as a live channel, which
// has no reason to keep the token. It never counts as use of the session.
func (store *Store) IsSessionOpen(ctx context.Context, sessionID string) (bool, error) {
	now := store.now()
	var isOpen bool
	readError := store.mainDatabase.QueryRowContext(ctx,
		"SELECT EXISTS (SELECT 1 FROM sessions WHERE id = ? AND last_used_at > ? AND created_at > ?)",
		sessionID, now.Add(-sessionIdleTime).UnixMilli(), now.Add(-SessionMaximumAge).UnixMilli()).Scan(&isOpen)
	if readError != nil {
		return false, fmt.Errorf("looking a session up: %w", readError)
	}
	return isOpen, nil
}

// startSession stores a new session of the user, in the transaction that has
// verified them, and deletes every session and every authenticator's setup that has
// run out: this is where they would otherwise add up.
func (store *Store) startSession(ctx context.Context, transaction *sql.Tx, user User) (SignIn, error) {
	now := store.now()
	_, deleteError := transaction.ExecContext(ctx, "DELETE FROM sessions WHERE last_used_at <= ? OR created_at <= ?",
		now.Add(-sessionIdleTime).UnixMilli(), now.Add(-SessionMaximumAge).UnixMilli())
	if deleteError != nil {
		return SignIn{}, fmt.Errorf("deleting the sessions that have run out: %w", deleteError)
	}
	if setupsError := store.deleteEndedSetups(ctx, transaction); setupsError != nil {
		return SignIn{}, setupsError
	}
	signIn := SignIn{Session: Session{ID: strings.ToLower(rand.Text()), User: user}, Token: newToken()}
	hash := hashToken(signIn.Token)
	_, insertError := transaction.ExecContext(ctx,
		"INSERT INTO sessions (id, token_hash, user_id, created_at, last_used_at) VALUES (?, ?, ?, ?, ?)",
		signIn.Session.ID, hash[:], user.ID, now.UnixMilli(), now.UnixMilli())
	if insertError != nil {
		return SignIn{}, fmt.Errorf("storing a session: %w", insertError)
	}
	return signIn, nil
}
