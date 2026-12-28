package accounts

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base32"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/vault/vaulttest"
)

// Tests for spec m2/accounts-and-sessions; AC numbers refer to it.

const (
	testSourceIP = "192.0.2.7"
	testPassword = "correct horse battery"
)

// testStore is a store over a migrated elohim.db and audit.db in a fresh
// directory, with a clock the test moves and everything it logged.
type testStore struct {
	*Store
	current       time.Time
	auditDatabase *sql.DB
	logs          *bytes.Buffer
	// reportedSessionIDs are the sessions that the store has reported as ended. Calls at
	// the same time add to them under reporting.
	reportedSessionIDs []string
	reporting          sync.Mutex
}

func newTestStore(test *testing.T) *testStore {
	test.Helper()
	directory := test.TempDir()
	quietLogger := slog.New(slog.DiscardHandler)
	mainDatabase := openDatabase(test, filepath.Join(directory, "elohim.db"))
	migrateError := database.MigrateMain(context.Background(), mainDatabase, database.MainMigrations(), "v0.1.0", filepath.Join(directory, "snapshots"), quietLogger)
	if migrateError != nil {
		test.Fatal(migrateError)
	}
	auditDatabase := openDatabase(test, filepath.Join(directory, "audit.db"))
	if migrateAuditError := database.MigrateAudit(context.Background(), auditDatabase, database.AuditMigrations(), quietLogger); migrateAuditError != nil {
		test.Fatal(migrateAuditError)
	}
	store := &testStore{current: time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC), auditDatabase: auditDatabase, logs: &bytes.Buffer{}}
	store.Store = NewStore(mainDatabase, vaulttest.Open(test, mainDatabase), audit.New(auditDatabase),
		func() time.Time { return store.current }, slog.New(slog.NewJSONHandler(store.logs, nil)),
		func(sessionIDs []string) { store.recordEnded(test, sessionIDs) })
	return store
}

// recordEnded keeps the IDs of the sessions that the store reports as ended, which
// must be stored by then.
func (store *testStore) recordEnded(test *testing.T, sessionIDs []string) {
	test.Helper()
	// Only so that a report from inside a transaction, which has the connection, fails.
	lookupContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, sessionID := range sessionIDs {
		if isOpen, lookupError := store.IsSessionOpen(lookupContext, sessionID); lookupError != nil || isOpen {
			test.Errorf("the session %s is reported as ended, but is open: %v (%v)", sessionID, isOpen, lookupError)
		}
	}
	store.reporting.Lock()
	defer store.reporting.Unlock()
	store.reportedSessionIDs = append(store.reportedSessionIDs, sessionIDs...)
}

// checkReported checks which sessions the store has reported as ended, in any order.
func (store *testStore) checkReported(test *testing.T, want ...string) {
	test.Helper()
	got := slices.Sorted(slices.Values(store.reportedSessionIDs))
	slices.Sort(want)
	if !slices.Equal(got, want) {
		test.Errorf("reported as ended are %q, want %q", got, want)
	}
}

// openDatabase opens a database with a single connection, so that a store that
// asks for a second one while it holds one never goes on, and the test fails
// (AC-7). A test in which transactions race needs openConnections.
func openDatabase(test *testing.T, path string) *sql.DB {
	test.Helper()
	pool, openError := database.Open(context.Background(), path)
	if openError != nil {
		test.Fatal(openError)
	}
	pool.SetMaxOpenConns(1)
	test.Cleanup(func() {
		if closeError := pool.Close(); closeError != nil {
			test.Error(closeError)
		}
	})
	return pool
}

// openConnections lets elohim.db have count connections, and opens them all, so
// that transactions that start together don't wait for one another to connect.
func (store *testStore) openConnections(test *testing.T, count int) {
	test.Helper()
	store.mainDatabase.SetMaxOpenConns(count)
	store.mainDatabase.SetMaxIdleConns(count)
	connections := make([]*sql.Conn, 0, count)
	for range count {
		connection, connectError := store.mainDatabase.Conn(context.Background())
		if connectError != nil {
			test.Fatal(connectError)
		}
		connections = append(connections, connection)
	}
	for _, connection := range connections {
		if closeError := connection.Close(); closeError != nil {
			test.Fatal(closeError)
		}
	}
}

// issueSetupToken is IssueSetupToken for a store that must have no users.
func (store *testStore) issueSetupToken(test *testing.T) string {
	test.Helper()
	token, issueError := store.IssueSetupToken(context.Background())
	if issueError != nil {
		test.Fatal(issueError)
	}
	if token == "" {
		test.Fatal("the store gave no setup token")
	}
	return token
}

// signInFirstAdmin sets the hub up, with the admin's second factor, and returns their
// session.
func (store *testStore) signInFirstAdmin(test *testing.T) SignIn {
	test.Helper()
	signIn, _ := store.confirmSignInSetup(test, store.completeSetup(test))
	return signIn.SignIn
}

// completeSetup creates the first admin and returns their unfinished sign-in.
func (store *testStore) completeSetup(test *testing.T) StartedSignIn {
	test.Helper()
	unfinished, setupError := store.CompleteSetup(context.Background(),
		Setup{Token: store.issueSetupToken(test), Username: "Admin", Password: testPassword}, testSourceIP)
	if setupError != nil {
		test.Fatal(setupError)
	}
	return *unfinished
}

// confirmSignInSetup completes the unfinished sign-in, which must be setting up a second
// factor, and returns the session that this begins and the authenticator's secret.
func (store *testStore) confirmSignInSetup(test *testing.T, unfinished StartedSignIn) (SetupSignIn, []byte) {
	test.Helper()
	secret := store.shownSignInSecret(test, unfinished)
	signIn, confirmError := store.ConfirmSignInSetup(context.Background(), unfinished.UnfinishedSignIn, codeOfSecret(test, secret, store.current), "", testSourceIP)
	if confirmError != nil || len(signIn.RecoveryCodes) != 10 {
		test.Fatalf("the first code gives %d recovery codes (%v), want ten", len(signIn.RecoveryCodes), confirmError)
	}
	return signIn, secret
}

func (store *testStore) auditRecords(test *testing.T) []audit.Record {
	test.Helper()
	records, readError := store.auditLog.Read(context.Background(), 0, audit.MaxPageSize)
	if readError != nil {
		test.Fatal(readError)
	}
	return records
}

// count returns how many users and sessions are stored.
func (store *testStore) count(test *testing.T) (userCount, sessionCount int) {
	test.Helper()
	scanError := store.mainDatabase.QueryRowContext(context.Background(), "SELECT (SELECT COUNT(*) FROM users), (SELECT COUNT(*) FROM sessions)").
		Scan(&userCount, &sessionCount)
	if scanError != nil {
		test.Fatal(scanError)
	}
	return userCount, sessionCount
}

// cheapHashCost keeps tests with many sign-ins fast. Each user's hash is checked
// with the cost stored beside it.
var cheapHashCost = hashCost{memoryKibibytes: 64, passes: 1, lanes: 1}

// addUser stores a user with testPassword, hashed at cheapHashCost.
func (store *testStore) addUser(test *testing.T, username string, role Role) User {
	test.Helper()
	user := User{ID: "id-of-" + username, Username: username, Role: role}
	salt := []byte("salt of " + username)
	_, insertError := store.mainDatabase.ExecContext(context.Background(), `
		INSERT INTO users (id, username, role, password_hash, password_salt, password_memory_kibibytes, password_passes, password_lanes, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0)`,
		user.ID, user.Username, string(user.Role), deriveKey(testPassword, salt, cheapHashCost), salt,
		cheapHashCost.memoryKibibytes, cheapHashCost.passes, cheapHashCost.lanes)
	if insertError != nil {
		test.Fatal(insertError)
	}
	return user
}

// signIn signs in from testSourceIP and returns the error.
func (store *testStore) signIn(username, password string) error {
	return store.signInFrom(testSourceIP, username, password)
}

func (store *testStore) signInFrom(sourceIP, username, password string) error {
	_, signInError := store.SignIn(context.Background(), Credentials{Username: username, Password: password}, Replaced{}, sourceIP)
	return signInError
}

// codeOfSecret returns the code that an authenticator app with the secret shows.
func codeOfSecret(test *testing.T, secret []byte, shownAt time.Time) Code {
	test.Helper()
	shownText, generateError := totp.GenerateCode(base32.StdEncoding.EncodeToString(secret), shownAt)
	if generateError != nil {
		test.Fatal(generateError)
	}
	code, detail := ParseCode(CodeFromAuthenticator, shownText)
	if detail != "" {
		test.Fatal(detail)
	}
	return code
}

// recoveryCode returns the recovery code that the hub showed so.
func recoveryCode(test *testing.T, shownText string) Code {
	test.Helper()
	code, detail := ParseCode(CodeFromRecovery, shownText)
	if detail != "" {
		test.Fatal(detail)
	}
	return code
}

// wrongRecoveryCode is a recovery code that no user has.
var wrongRecoveryCode = Code{kind: CodeFromRecovery, text: "AAAAAAAAAAAAAAAA"}

// protectedUser is a user whose second factor is on.
type protectedUser struct {
	User
	// session is the one that turned it on, or began with it.
	session Session
	// secret is that of their authenticator app.
	secret        []byte
	recoveryCodes []string
}

// addProtectedUser adds a user, as addUser does, turns their second factor on, while
// signing in if their role needs one, and moves the clock on, so that the code used for
// that isn't the current one any more.
func (store *testStore) addProtectedUser(test *testing.T, username string, role Role) protectedUser {
	test.Helper()
	user := protectedUser{User: store.addUser(test, username, role)}
	if isSecondFactorRequired(role) {
		var signIn SetupSignIn
		signIn, user.secret = store.confirmSignInSetup(test, store.beginSignIn(test, user))
		user.session, user.recoveryCodes = signIn.Session, signIn.RecoveryCodes
		store.current = store.current.Add(time.Minute)
		return user
	}
	user.session = store.signInAgain(test, user.User).Session
	if startError := store.StartTurningOn(context.Background(), user.session, testPassword, testSourceIP); startError != nil {
		test.Fatal(startError)
	}
	user.secret = store.shownSecret(test, user.session)
	var confirmError error
	user.recoveryCodes, confirmError = store.ConfirmAuthenticator(context.Background(), user.session, codeOfSecret(test, user.secret, store.current), testSourceIP)
	if confirmError != nil || len(user.recoveryCodes) != 10 {
		test.Fatalf("turning the second factor on gives %d recovery codes (%v), want ten", len(user.recoveryCodes), confirmError)
	}
	store.current = store.current.Add(time.Minute)
	return user
}

// shownSecret returns the secret of the session's setup as an app takes it over.
func (store *testStore) shownSecret(test *testing.T, session Session) []byte {
	test.Helper()
	setup, readError := store.AuthenticatorSetup(context.Background(), session)
	if readError != nil {
		test.Fatal(readError)
	}
	return secretOfKey(test, setup.Key)
}

// shownSignInSecret returns the secret of the unfinished sign-in's setup as an app takes
// it over.
func (store *testStore) shownSignInSecret(test *testing.T, unfinished StartedSignIn) []byte {
	test.Helper()
	setup, readError := store.SignInSetup(context.Background(), unfinished.UnfinishedSignIn)
	if readError != nil {
		test.Fatal(readError)
	}
	return secretOfKey(test, setup.Key)
}

// secretOfKey returns the secret that the hub shows as this key.
func secretOfKey(test *testing.T, key string) []byte {
	test.Helper()
	secret, decodeError := base32.StdEncoding.DecodeString(key)
	if decodeError != nil {
		test.Fatal(decodeError)
	}
	return secret
}

// currentCode returns the code that the user's app shows now.
func (store *testStore) currentCode(test *testing.T, user protectedUser) Code {
	test.Helper()
	return codeOfSecret(test, user.secret, store.current)
}

// wrongCode returns a code of the user's app that isn't accepted now: one from an
// hour ago.
func (store *testStore) wrongCode(test *testing.T, user protectedUser) Code {
	test.Helper()
	for hoursAgo := time.Hour; ; hoursAgo += time.Hour {
		code := codeOfSecret(test, user.secret, store.current.Add(-hoursAgo))
		if _, isFound, matchError := matchingStep(user.secret, code, 0, store.current); matchError != nil {
			test.Fatal(matchError)
		} else if !isFound {
			return code
		}
	}
}

// beginSignIn gives the user's password from testSourceIP, which a step must follow,
// and returns the unfinished sign-in.
func (store *testStore) beginSignIn(test *testing.T, user protectedUser) StartedSignIn {
	test.Helper()
	result, signInError := store.SignIn(context.Background(), Credentials{Username: user.Username, Password: testPassword}, Replaced{}, testSourceIP)
	if signInError != nil {
		test.Fatal(signInError)
	}
	if result.UnfinishedSignIn == nil || result.Token != "" || result.Session != (Session{}) {
		test.Fatalf("the right password gives %+v, want an unfinished sign-in and no session", result)
	}
	return *result.UnfinishedSignIn
}

// enterCode enters the code from testSourceIP and returns the error.
func (store *testStore) enterCode(unfinished StartedSignIn, code Code) error {
	return store.enterCodeFrom(testSourceIP, unfinished, code)
}

func (store *testStore) enterCodeFrom(sourceIP string, unfinished StartedSignIn, code Code) error {
	_, signInError := store.EnterCode(context.Background(), unfinished.UnfinishedSignIn, code, "", sourceIP)
	return signInError
}

// failCodes enters this many wrong codes of the user, each from another address, and
// checks that they are only wrong. It needs no unfinished sign-in of the user.
func (store *testStore) failCodes(test *testing.T, user protectedUser, failureCount int) {
	test.Helper()
	unfinished := store.beginSignIn(test, user)
	for failureNumber := range failureCount {
		codeError := store.enterCodeFrom(fmt.Sprintf("198.51.100.%d", failureNumber), unfinished, wrongRecoveryCode)
		if !errors.Is(codeError, ErrWrongCode) {
			test.Fatalf("wrong code %d gives %v, want %v", failureNumber+1, codeError, ErrWrongCode)
		}
	}
}

// checkCodeWait checks that waitError is a *WaitError for wrong codes with this much
// left.
func checkCodeWait(test *testing.T, situation string, waitError error, want time.Duration) {
	test.Helper()
	checkWait(test, situation, waitError, want)
	if wait, isWait := errors.AsType[*WaitError](waitError); isWait && !wait.IsForCodes {
		test.Errorf("%s: the wait doesn't say that it's for wrong codes", situation)
	}
}

// countRows returns how many rows the table has.
func (store *testStore) countRows(test *testing.T, tableName string) int {
	test.Helper()
	var rowCount int
	//nolint:gosec // G202: the table's name is the test's own, and a statement can't take it as a parameter.
	scanError := store.mainDatabase.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM "+tableName).Scan(&rowCount)
	if scanError != nil {
		test.Fatal(scanError)
	}
	return rowCount
}

// runOnMainDatabase runs a statement on elohim.db.
func (store *testStore) runOnMainDatabase(test *testing.T, statement string) {
	test.Helper()
	if _, statementError := store.mainDatabase.ExecContext(context.Background(), statement); statementError != nil {
		test.Fatal(statementError)
	}
}

// allow gives the address an allowance.
func (store *testStore) allow(test *testing.T, address string) {
	test.Helper()
	if allowError := store.AllowSignIns(context.Background(), address); allowError != nil {
		test.Fatal(allowError)
	}
}

// failUntilWait counts the failures that make the username wait for a minute, none
// of them from an address.
func (store *testStore) failUntilWait(test *testing.T, username string) {
	test.Helper()
	for range failuresUntilUsernameWait {
		store.beginAttempt(test, store.limits.username(username))
	}
}

// failFrom counts this many failures from the address, for no username.
func (store *testStore) failFrom(test *testing.T, address string, failureCount int) {
	test.Helper()
	for range failureCount {
		store.beginAttempt(test, store.limits.address(address))
	}
}

// beginAttempt counts an attempt for the keys, which mustn't have to wait.
func (store *testStore) beginAttempt(test *testing.T, keys ...limitedKey) *countedAttempt {
	test.Helper()
	attempt, waitError := store.limits.begin(keys)
	if waitError != nil {
		test.Fatal(waitError)
	}
	return attempt
}

// auditEntries returns everything audited after the first skippedCount entries.
func (store *testStore) auditEntries(test *testing.T, skippedCount int) []audit.Entry {
	test.Helper()
	records := store.auditRecords(test)
	entries := make([]audit.Entry, 0, len(records))
	for _, record := range records {
		entries = append(entries, record.Entry)
	}
	return entries[skippedCount:]
}

// breakAuditLog makes every write to the audit log fail.
func (store *testStore) breakAuditLog(test *testing.T) {
	test.Helper()
	if _, breakError := store.auditDatabase.ExecContext(context.Background(), "ALTER TABLE audit_entries RENAME TO moved_entries"); breakError != nil {
		test.Fatal(breakError)
	}
}

// fillHashingTurns has both turns of the hashing queue taken until the returned
// function is called.
func (store *testStore) fillHashingTurns() (freeTurns func()) {
	for range maximumHashings {
		store.hashing.places <- struct{}{}
		store.hashing.turns <- struct{}{}
	}
	return func() {
		for range maximumHashings {
			<-store.hashing.turns
			<-store.hashing.places
		}
	}
}

// checkWait checks that waitError is a *WaitError with this much left.
func checkWait(test *testing.T, situation string, waitError error, want time.Duration) {
	test.Helper()
	wait, isWait := errors.AsType[*WaitError](waitError)
	if !isWait || wait.Remaining != want {
		test.Errorf("%s: %v, want a wait of %s", situation, waitError, want)
	}
}

// allValues returns what every table of elohim.db and audit.db holds, one after the
// other.
func (store *testStore) allValues(test *testing.T) string {
	test.Helper()
	var values strings.Builder
	for _, pool := range []*sql.DB{store.mainDatabase, store.auditDatabase} {
		var tableNames []string
		eachValue(test, pool, "SELECT name FROM sqlite_master WHERE type = 'table' AND sql IS NOT NULL", func(value string) { tableNames = append(tableNames, value) })
		for _, tableName := range tableNames {
			eachValue(test, pool, fmt.Sprintf("SELECT * FROM %q", tableName), func(value string) { fmt.Fprintln(&values, value) })
		}
	}
	return values.String()
}

// eachValue calls use with each value of the rows that the query gives.
func eachValue(test *testing.T, pool *sql.DB, query string, use func(value string)) {
	test.Helper()
	rows, queryError := pool.QueryContext(context.Background(), query)
	if queryError != nil {
		test.Fatal(queryError)
	}
	defer func() {
		if closeError := rows.Close(); closeError != nil {
			test.Error(closeError)
		}
	}()
	columnNames, columnsError := rows.Columns()
	if columnsError != nil {
		test.Fatal(columnsError)
	}
	for rows.Next() {
		values, targets := make([]sql.NullString, len(columnNames)), make([]any, len(columnNames))
		for columnIndex := range values {
			targets[columnIndex] = &values[columnIndex]
		}
		if scanError := rows.Scan(targets...); scanError != nil {
			test.Fatal(scanError)
		}
		for _, value := range values {
			use(value.String)
		}
	}
	if rowsError := rows.Err(); rowsError != nil {
		test.Fatal(rowsError)
	}
}
