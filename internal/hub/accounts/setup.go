package accounts

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
)

// SetupTokenLifetime is how long after its issue a setup token can be used.
const SetupTokenLifetime = time.Hour

// The actions of a setup's audit entries. A failed one is a setup with a wrong
// or expired setup token.
const (
	setupCompletedAction = "setup.completed"
	setupFailedAction    = "setup.failed"
)

// ErrAlreadySetUp is returned by CompleteSetup once the hub has a user.
var ErrAlreadySetUp = errors.New("the hub has a user already")

// ErrWrongSetupToken is returned by CompleteSetup for a setup token that is
// wrong, was replaced or has expired. Which of them isn't said.
var ErrWrongSetupToken = errors.New("the setup token is wrong or has expired")

// InvalidInputError is returned for a username or a password that breaks the
// rules for new ones.
type InvalidInputError struct {
	// UsernameDetail and PasswordDetail say what is wrong with each, or are "".
	// They're written for the API's client and never quote what was given.
	UsernameDetail string
	PasswordDetail string
}

func (inputError *InvalidInputError) Error() string { return "invalid username or password" }

// Setup is what the first user's creation needs: the setup token from the hub's
// log, and the username and password that the user chose.
type Setup struct {
	Token    string
	Username string
	Password string
}

// IssueSetupToken returns a new setup token if the hub has no users, and
// otherwise "". Call it once at each start, before anything else uses the
// store, and show the token to whoever can read the hub's log: the store keeps
// only its hash, in memory.
func (store *Store) IssueSetupToken(ctx context.Context) (string, error) {
	isNeeded, readError := store.IsSetupNeeded(ctx)
	if readError != nil || !isNeeded {
		return "", readError
	}
	token := newToken()
	store.setupTokenHash = hashToken(token)
	store.setupTokenExpiresAt = store.now().Add(SetupTokenLifetime)
	return token, nil
}

// isSetupToken says whether token is the setup token of this run and hasn't
// expired.
func (store *Store) isSetupToken(token string) bool {
	givenHash := hashToken(token)
	isEqual := subtle.ConstantTimeCompare(givenHash[:], store.setupTokenHash[:]) == 1
	return isEqual && store.now().Before(store.setupTokenExpiresAt)
}

// CompleteSetup creates the hub's first user, an admin, and begins their first sign-in,
// as SignIn does with the right password: they have a session once they have set up
// their second factor (ConfirmSignInSetup). If they never do, they can sign in with the
// password and set it up then. sourceIP is the caller's address, for the audit entry (""
// if unknown). Of calls at the same time only one succeeds.
//
// It returns ErrAlreadySetUp if there is a user, a *WaitError if the address has
// to wait, and ErrWrongSetupToken, which is audited and counts towards the limit
// of the address, before it looks at anything else. An *InvalidInputError and
// ErrHashingBusy leave the token as it was, for another try.
func (store *Store) CompleteSetup(ctx context.Context, setup Setup, sourceIP string) (*StartedSignIn, error) {
	isNeeded, readError := store.IsSetupNeeded(ctx)
	if readError != nil {
		return nil, readError
	}
	if !isNeeded {
		return nil, ErrAlreadySetUp
	}
	attempt, waitError := store.limits.begin([]limitedKey{store.limits.address(sourceIP)})
	if waitError != nil {
		return nil, waitError
	}
	if !store.isSetupToken(setup.Token) {
		if auditError := store.recordFailedSetup(ctx, attempt, sourceIP); auditError != nil {
			return nil, auditError
		}
		return nil, ErrWrongSetupToken
	}
	attempt.takeBack()
	usernameDetail, passwordDetail := checkUsername(setup.Username), checkPassword(setup.Password)
	if usernameDetail != "" || passwordDetail != "" {
		return nil, &InvalidInputError{UsernameDetail: usernameDetail, PasswordDetail: passwordDetail}
	}
	hash, hashError := store.hashNewPassword(ctx, setup.Password)
	if hashError != nil {
		return nil, hashError
	}
	return store.createFirstAdmin(ctx, setup.Username, hash, sourceIP)
}

// recordFailedSetup audits and logs a setup with a wrong setup token.
func (store *Store) recordFailedSetup(ctx context.Context, attempt *countedAttempt, sourceIP string) error {
	store.logger.Warn("a setup was refused: its setup token is wrong or has expired", "source_ip", sourceIP)
	return store.recordStartedWaits(ctx, attempt, User{}, sourceIP, audit.Entry{
		ActorType: audit.ActorAnonymous, Action: setupFailedAction, Result: audit.ResultFailure, SourceIP: sourceIP,
	})
}

// createFirstAdmin stores the first user and their first unfinished sign-in, unless
// there is a user by now: then it returns ErrAlreadySetUp.
func (store *Store) createFirstAdmin(ctx context.Context, username string, hash passwordHash, sourceIP string) (*StartedSignIn, error) {
	// The form of a machine's ID.
	admin := User{ID: strings.ToLower(rand.Text()), Username: username, Role: RoleAdmin}
	var signIn *StartedSignIn
	createError := database.InTransaction(ctx, store.mainDatabase, func(transaction *sql.Tx) error {
		// One statement looks for users and writes, so of two setups at the
		// same time the second one finds the first one's user.
		inserted, insertError := transaction.ExecContext(ctx, `
			INSERT INTO users (id, username, role, password_hash, password_salt,
				password_memory_kibibytes, password_passes, password_lanes, created_at)
			SELECT ?, ?, ?, ?, ?, ?, ?, ?, ? WHERE NOT EXISTS (SELECT 1 FROM users)`,
			admin.ID, admin.Username, string(admin.Role), hash.key, hash.salt,
			hash.cost.memoryKibibytes, hash.cost.passes, hash.cost.lanes, store.now().UnixMilli())
		if insertError != nil {
			return fmt.Errorf("storing the user: %w", insertError)
		}
		insertedRows, countError := inserted.RowsAffected()
		if countError != nil {
			return fmt.Errorf("storing the user: %w", countError)
		}
		if insertedRows == 0 {
			return ErrAlreadySetUp
		}
		var beginError error
		if signIn, beginError = store.beginUnfinishedSignIn(ctx, transaction, admin, StepSetup); beginError != nil {
			return beginError
		}
		// It stands for the password's entry too, which other sign-ins have.
		entry := signIn.auditEntry(setupCompletedAction, audit.ResultSuccess, sourceIP)
		entry.Details["role"] = string(admin.Role)
		return store.auditLog.Append(ctx, entry)
	})
	if createError != nil {
		return nil, fmt.Errorf("creating the first admin: %w", createError)
	}
	return signIn, nil
}
