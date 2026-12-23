// Package accounts is the hub's record of its users and their sessions (specs
// m2/accounts-and-sessions and m2/second-factor): the setup token and the first
// admin, password hashes, the second factor with its recovery codes, signing in and
// out with the limits on failed attempts and the allowances to skip them, the resets that
// let a user back in, and which user a session's token belongs to. It audits what it changes. What a user may do is
// for its callers to decide, by the user's role.
package accounts

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/vault"
)

// tokenBytes is how long the secret in a setup token, a session's token or an
// unfinished sign-in's token is.
const tokenBytes = 32

// Role is a fixed set of permissions that a user has.
type Role string

// The roles. What each may do is in the API's table of permissions.
const (
	// RoleViewer is for someone who sees everything and changes nothing.
	RoleViewer Role = "viewer"
	// RoleOperator is for someone who works with what is set up.
	RoleOperator Role = "operator"
	// RoleAdmin is the role of the first user, who decides what is set up.
	RoleAdmin Role = "admin"
)

// User is a user as they were when their session was looked up or began.
type User struct {
	ID string
	// Username is as it was typed when the user was created.
	Username string
	Role     Role
}

// Store is the users and sessions in elohim.db, and the setup token of this run
// of the hub. It's safe for concurrent use once IssueSetupToken has returned.
type Store struct {
	mainDatabase *sql.DB
	// keyVault has the secrets of the authenticators.
	keyVault *vault.Vault
	auditLog *audit.Log
	now      func() time.Time
	logger   *slog.Logger
	// reportEnded is told of the sessions that end by an action.
	reportEnded func(sessionIDs []string)
	// hashing is where every password is hashed, whatever for.
	hashing *hashingQueue
	// choosingUserIDs has the users of whom a new password is being hashed while they
	// sign in (ChooseNewPassword). choosingMutex guards it.
	choosingUserIDs map[string]struct{}
	choosingMutex   sync.Mutex
	// limits makes whoever fails too often wait.
	limits *loginLimits
	// setupTokenHash is the hash of the setup token, which is valid until
	// setupTokenExpiresAt. Without a token both are zero: it has expired.
	setupTokenHash      [sha256.Size]byte
	setupTokenExpiresAt time.Time
}

// NewStore returns the users and sessions stored in mainDatabase, which must
// already be migrated, auditing to auditLog. now is the clock that tokens and
// sessions run out by. Setup is refused until IssueSetupToken has been called.
//
// keyVault is the vault of mainDatabase. A command that works without the master key
// passes nil, and must then do nothing that takes or shows an authenticator's codes.
//
// reportEnded is called with the IDs of the sessions that an action has ended, once
// that is stored and before the action returns, so that whatever lives as long as a
// session can end with it. It must not block. It isn't called for sessions that run
// out, nor for those that another process ends: IsSessionOpen finds those.
func NewStore(
	mainDatabase *sql.DB, keyVault *vault.Vault, auditLog *audit.Log, now func() time.Time, logger *slog.Logger,
	reportEnded func(sessionIDs []string),
) *Store {
	return &Store{
		mainDatabase: mainDatabase, keyVault: keyVault, auditLog: auditLog, now: now, logger: logger, reportEnded: reportEnded,
		hashing: newHashingQueue(), limits: newLoginLimits(now), choosingUserIDs: map[string]struct{}{},
	}
}

// newToken returns a new random token as text. Only its hash (hashToken) may be
// kept.
func newToken() string {
	secret := make([]byte, tokenBytes)
	// It never returns an error: without random numbers it ends the program.
	_, _ = rand.Read(secret)
	return hex.EncodeToString(secret)
}

// hashToken returns what the hub keeps of a token. A fast hash is enough: a
// token is random, so nobody can find it by trying likely ones.
func hashToken(token string) [sha256.Size]byte {
	return sha256.Sum256([]byte(token))
}

// IsSetupNeeded says whether the hub has no users yet, which is the only time
// that CompleteSetup can succeed.
func (store *Store) IsSetupNeeded(ctx context.Context) (bool, error) {
	var hasUsers bool
	readError := store.mainDatabase.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM users)").Scan(&hasUsers)
	if readError != nil {
		return false, fmt.Errorf("looking for users: %w", readError)
	}
	return !hasUsers, nil
}
