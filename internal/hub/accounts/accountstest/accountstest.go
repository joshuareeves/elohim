// Package accountstest puts users of any role into a test's database, and stands in
// for their authenticator app. Only tests import it: until users can be managed (m2/users-and-audit-log), the hub itself
// creates no user but the first admin.
package accountstest

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"
	"golang.org/x/crypto/argon2"

	"elohim/internal/hub/accounts"
	"elohim/internal/hub/database"
)

// Password is the password of every user that AddUser adds.
const Password = "maple birch willow"

// The cost of hashing Password, stored with each user, is as low as argon2id goes,
// so that tests can sign in often.
const (
	hashMemoryKibibytes = 8
	hashPasses          = 1
	hashLanes           = 1
	hashBytes           = 32
)

// AddUser stores a user with the username, the role and Password in mainDatabase,
// which must be migrated, and returns them. An Admin or Operator has a second factor, as
// whoever has a session does. They sign in like any other user, with a code from
// NewRecoveryCode: nothing can read the secret of their authenticator. It audits
// nothing. The test fails if the username is taken.
func AddUser(test testing.TB, mainDatabase *sql.DB, username string, role accounts.Role) accounts.User {
	test.Helper()
	user := accounts.User{ID: "id-of-" + username, Username: username, Role: role}
	salt := []byte("salt of " + username)
	_, insertError := mainDatabase.ExecContext(context.Background(), `
		INSERT INTO users (id, username, role, password_hash, password_salt, password_memory_kibibytes, password_passes, password_lanes, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0)`,
		user.ID, user.Username, string(user.Role), argon2.IDKey([]byte(Password), salt, hashPasses, hashMemoryKibibytes, hashLanes, hashBytes), salt,
		hashMemoryKibibytes, hashPasses, hashLanes)
	if insertError != nil {
		test.Fatalf("adding the user %s: %v", username, insertError)
	}
	if role != accounts.RoleViewer {
		addAuthenticator(test, mainDatabase, user)
	}
	return user
}

// addAuthenticator stores an authenticator of the user. Its secret stands in for one: it
// isn't encrypted with a master key, but names the one of the other secrets, which a hub
// looks at when it starts.
func addAuthenticator(test testing.TB, mainDatabase *sql.DB, user accounts.User) {
	test.Helper()
	secretName := "authenticator-of-" + user.Username
	addError := database.InTransaction(context.Background(), mainDatabase, func(transaction *sql.Tx) error {
		_, secretError := transaction.ExecContext(context.Background(), `
			INSERT INTO secrets (name, algorithm, master_key_id, wrapped_data_key, ciphertext)
			VALUES (?, 'none', coalesce((SELECT master_key_id FROM secrets LIMIT 1), 'none'), x'', x'')`, secretName)
		_, authenticatorError := transaction.ExecContext(context.Background(),
			"INSERT INTO authenticators (user_id, secret_name, last_used_step) VALUES (?, ?, 0)", user.ID, secretName)
		return errors.Join(secretError, authenticatorError)
	})
	if addError != nil {
		test.Fatalf("adding an authenticator of %s: %v", user.Username, addError)
	}
}

// NewRecoveryCode stores one more recovery code of the user, whose second factor must be
// on, and returns it. It signs them in once.
func NewRecoveryCode(test testing.TB, mainDatabase *sql.DB, user accounts.User) string {
	test.Helper()
	const codeLength = 16
	recoveryCode := rand.Text()[:codeLength]
	codeHash := sha256.Sum256([]byte(recoveryCode))
	_, insertError := mainDatabase.ExecContext(context.Background(), "INSERT INTO recovery_codes (user_id, code_hash) VALUES (?, ?)", user.ID, codeHash[:])
	if insertError != nil {
		test.Fatalf("adding a recovery code of %s: %v", user.Username, insertError)
	}
	return recoveryCode
}

// SignIn signs a user that AddUser added in from sourceIP, through store, whose database
// is mainDatabase, and returns their session. An Admin or Operator gives a new recovery
// code.
func SignIn(test testing.TB, store *accounts.Store, mainDatabase *sql.DB, user accounts.User, sourceIP string) accounts.SignIn {
	test.Helper()
	credentials := accounts.Credentials{Username: user.Username, Password: Password}
	result, signInError := store.SignIn(context.Background(), credentials, accounts.Replaced{}, sourceIP)
	if signInError != nil {
		test.Fatalf("signing %s in: %v", user.Username, signInError)
	}
	if result.UnfinishedSignIn == nil {
		return result.SignIn
	}
	code, detail := accounts.ParseCode(accounts.CodeFromRecovery, NewRecoveryCode(test, mainDatabase, user))
	if detail != "" {
		test.Fatalf("the recovery code of %s: %s", user.Username, detail)
	}
	signIn, codeError := store.EnterCode(context.Background(), result.UnfinishedSignIn.UnfinishedSignIn, code, "", sourceIP)
	if codeError != nil {
		test.Fatalf("signing %s in with a recovery code: %v", user.Username, codeError)
	}
	return signIn.SignIn
}

// AuthenticatorCode returns the code that an authenticator app with this key, as the
// hub shows it, has on its screen at a time.
func AuthenticatorCode(test testing.TB, key string, shownAt time.Time) string {
	test.Helper()
	code, generateError := totp.GenerateCode(key, shownAt)
	if generateError != nil {
		test.Fatalf("making a code: %v", generateError)
	}
	return code
}

// WrongAuthenticatorCode returns a random code that an app with this key doesn't show
// within two minutes of a time.
func WrongAuthenticatorCode(test testing.TB, key string, usedAt time.Time) string {
	test.Helper()
	const codeLifetime = 30 * time.Second
	shownCodes := map[string]struct{}{}
	for distance := -4 * codeLifetime; distance <= 4*codeLifetime; distance += codeLifetime {
		shownCodes[AuthenticatorCode(test, key, usedAt.Add(distance))] = struct{}{}
	}
	for {
		number, randomError := rand.Int(rand.Reader, big.NewInt(1_000_000))
		if randomError != nil {
			test.Fatalf("making a wrong code: %v", randomError)
		}
		code := fmt.Sprintf("%06d", number)
		if _, isShown := shownCodes[code]; !isShown {
			return code
		}
	}
}

// AddAdminSession stores a new admin, as AddUser does, whose username is random, and a session of
// theirs in the elohim.db at databasePath, which must be migrated, and returns the
// session's token. A hub may be running with that database. It's for tests of what
// the API does for whoever is signed in: nothing is hashed slowly or audited.
func AddAdminSession(test testing.TB, databasePath string) (sessionToken string) {
	test.Helper()
	mainDatabase, openError := database.Open(context.Background(), databasePath)
	if openError != nil {
		test.Fatalf("opening the database for a session: %v", openError)
	}
	defer func() {
		if closeError := mainDatabase.Close(); closeError != nil {
			test.Errorf("closing the database after adding a session: %v", closeError)
		}
	}()
	user := AddUser(test, mainDatabase, strings.ToLower(rand.Text()), accounts.RoleAdmin)
	sessionToken = rand.Text()
	tokenHash, now := sha256.Sum256([]byte(sessionToken)), time.Now().UnixMilli()
	_, insertError := mainDatabase.ExecContext(context.Background(),
		"INSERT INTO sessions (id, token_hash, user_id, created_at, last_used_at) VALUES (?, ?, ?, ?, ?)",
		"session-of-"+user.Username, tokenHash[:], user.ID, now, now)
	if insertError != nil {
		test.Fatalf("adding a session: %v", insertError)
	}
	return sessionToken
}

// RemoveUsers deletes every user and session from the elohim.db at databasePath, so
// that a hub that has issued a setup token can be set up after all.
func RemoveUsers(test testing.TB, databasePath string) {
	test.Helper()
	mainDatabase, openError := database.Open(context.Background(), databasePath)
	if openError != nil {
		test.Fatalf("opening the database to remove users: %v", openError)
	}
	defer func() {
		if closeError := mainDatabase.Close(); closeError != nil {
			test.Errorf("closing the database after removing users: %v", closeError)
		}
	}()
	if _, deleteError := mainDatabase.ExecContext(context.Background(), "DELETE FROM sessions; DELETE FROM users"); deleteError != nil {
		test.Fatalf("removing the users: %v", deleteError)
	}
}
