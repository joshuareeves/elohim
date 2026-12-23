package accounts

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"elohim/internal/hub/audit"
)

// tokenForm is 32 bytes in hex.
var tokenForm = regexp.MustCompile(`^[0-9a-f]{64}$`)

// AC-1: a setup token has 32 random bytes, each start's replaces the last one,
// and the store keeps only its hash.
func TestEachStartHasItsOwnSetupToken(test *testing.T) {
	store := newTestStore(test)
	firstToken := store.issueSetupToken(test)
	secondToken := store.issueSetupToken(test)

	if !tokenForm.MatchString(firstToken) || !tokenForm.MatchString(secondToken) || firstToken == secondToken {
		test.Errorf("the setup tokens are %q and %q, want two different ones of 32 bytes in hex", firstToken, secondToken)
	}
	if store.setupTokenHash != hashToken(secondToken) {
		test.Error("the store doesn't have the hash of the last token")
	}
	setup := Setup{Token: firstToken, Username: "admin", Password: testPassword}
	if _, setupError := store.CompleteSetup(context.Background(), setup, testSourceIP); !errors.Is(setupError, ErrWrongSetupToken) {
		test.Errorf("setup with the replaced token gives %v, want %v", setupError, ErrWrongSetupToken)
	}
	setup.Token = secondToken
	if _, setupError := store.CompleteSetup(context.Background(), setup, testSourceIP); setupError != nil {
		test.Errorf("setup with the last token gives %v, want success", setupError)
	}
}

// AC-1, AC-2: a setup token works for one hour, and an expired one gives the
// same error as a wrong one, as does any token before one was issued.
func TestSetupTokensExpireLikeWrongOnes(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	setup := Setup{Username: "admin", Password: testPassword}
	checkRefused := func(situation string) {
		test.Helper()
		_, setupError := store.CompleteSetup(testContext, setup, testSourceIP)
		if !errors.Is(setupError, ErrWrongSetupToken) || setupError.Error() != ErrWrongSetupToken.Error() {
			test.Errorf("%s gives %v, want just %v", situation, setupError, ErrWrongSetupToken)
		}
	}
	checkRefused("no token, before one was issued,")

	validToken := store.issueSetupToken(test)
	setup.Token = validToken
	store.current = store.current.Add(time.Hour)
	checkRefused("a token after one hour")
	store.current = store.current.Add(-time.Millisecond)
	for _, wrongToken := range []string{"", newToken(), strings.ToUpper(validToken), validToken + " ", validToken[:63]} {
		setup.Token = wrongToken
		checkRefused(fmt.Sprintf("the token %q", wrongToken))
	}
	setup.Token = validToken
	if _, setupError := store.CompleteSetup(testContext, setup, testSourceIP); setupError != nil {
		test.Errorf("a token just before its hour is over gives %v, want success", setupError)
	}
}

// AC-1, AC-3: once there is a user a start gives no token, and setup is refused
// whether its token is right or wrong, without an audit entry.
func TestSetupIsOverOnceThereIsAUser(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	if isNeeded, readError := store.IsSetupNeeded(testContext); readError != nil || !isNeeded {
		test.Errorf("without users setup is needed: %v (%v), want true", isNeeded, readError)
	}
	setup := Setup{Token: store.issueSetupToken(test), Username: "first", Password: testPassword}
	if _, setupError := store.CompleteSetup(testContext, setup, testSourceIP); setupError != nil {
		test.Fatal(setupError)
	}

	if isNeeded, readError := store.IsSetupNeeded(testContext); readError != nil || isNeeded {
		test.Errorf("with a user setup is needed: %v (%v), want false", isNeeded, readError)
	}
	setup.Username = "second"
	for _, token := range []string{setup.Token, newToken()} {
		setup.Token = token
		if _, setupError := store.CompleteSetup(testContext, setup, testSourceIP); !errors.Is(setupError, ErrAlreadySetUp) {
			test.Errorf("a second setup gives %v, want %v", setupError, ErrAlreadySetUp)
		}
	}
	if token, issueError := store.IssueSetupToken(testContext); token != "" || issueError != nil {
		test.Errorf("with a user a start gives the token %q (%v), want none", token, issueError)
	}
	// The log is kept forever, and anyone can call setup.
	if records := store.auditRecords(test); len(records) != 1 {
		test.Errorf("%d audit entries, want only the successful setup's", len(records))
	}
}

// AC-3: of setups at the same time, which all found no users, exactly one
// succeeds.
func TestOnlyOneOfSimultaneousSetupsSucceeds(test *testing.T) {
	store := newTestStore(test)
	// From where the token was right and the password is hashed, so that no
	// setup is refused before it gets to the others' race.
	hash := passwordHash{key: []byte("key"), salt: []byte("salt"), cost: newHashCost}
	const setupCount = 8
	store.openConnections(test, setupCount)
	setupErrors := make([]error, setupCount)
	var setups sync.WaitGroup
	for setupIndex := range setupCount {
		setups.Go(func() {
			_, setupErrors[setupIndex] = store.createFirstAdmin(context.Background(), fmt.Sprintf("admin%d", setupIndex), hash, testSourceIP)
		})
	}
	setups.Wait()

	successCount := 0
	for _, setupError := range setupErrors {
		if setupError == nil {
			successCount++
		} else if !errors.Is(setupError, ErrAlreadySetUp) {
			test.Errorf("a setup that came too late gives %v, want %v", setupError, ErrAlreadySetUp)
		}
	}
	if successCount != 1 {
		test.Errorf("%d setups succeeded, want 1", successCount)
	}
	for tableName, wantCount := range map[string]int{"users": 1, "unfinished_sign_ins": 1, "authenticator_setups": 1, "secrets": 1, "sessions": 0} {
		if rowCount := store.countRows(test, tableName); rowCount != wantCount {
			test.Errorf("%s has %d rows, want %d", tableName, rowCount, wantCount)
		}
	}
	if records := store.auditRecords(test); len(records) != 1 {
		test.Errorf("%d audit entries, want 1", len(records))
	}
}

// AC-2: with the right token a username or password that breaks the rules is
// refused with what is wrong, uses up nothing and is no failure; with a wrong
// one nothing is said about them.
func TestSetupChecksTheTokenBeforeTheInput(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	setup := Setup{Token: store.issueSetupToken(test), Username: "no spaces", Password: "too short"}

	_, invalidSetupError := store.CompleteSetup(testContext, setup, testSourceIP)
	invalid, isInvalid := errors.AsType[*InvalidInputError](invalidSetupError)
	if !isInvalid || invalid.UsernameDetail == "" || invalid.PasswordDetail == "" {
		test.Errorf("wrong input gives %+v, want an InvalidInputError with both details", invalidSetupError)
	}
	if records := store.auditRecords(test); len(records) != 0 || store.logs.Len() != 0 {
		test.Errorf("wrong input is audited as %v and logged as %s, want neither", records, store.logs)
	}

	wrongSetup := setup
	wrongSetup.Token = newToken()
	if _, setupError := store.CompleteSetup(testContext, wrongSetup, testSourceIP); !errors.Is(setupError, ErrWrongSetupToken) {
		test.Errorf("wrong input with a wrong token gives %v, want %v", setupError, ErrWrongSetupToken)
	}
	setup.Username, setup.Password = "admin", testPassword
	if _, setupError := store.CompleteSetup(testContext, setup, testSourceIP); setupError != nil {
		test.Errorf("the token then gives %v, want success", setupError)
	}
}

// AC-15, m2/second-factor AC-14: a setup is audited with the new user as the target, the
// unfinished sign-in's own ID and the address, and a failed one without them, also when
// its client has gone. Both are anonymous, neither holds a secret, and only the failure
// is logged.
func TestSetupsAreAudited(test *testing.T) {
	store := newTestStore(test)
	setup := Setup{Token: newToken(), Username: "someone", Password: testPassword}
	if _, setupError := store.CompleteSetup(context.Background(), setup, testSourceIP); !errors.Is(setupError, ErrWrongSetupToken) {
		test.Fatalf("a wrong token gives %v, want %v", setupError, ErrWrongSetupToken)
	}
	goneContext, leave := context.WithCancel(context.Background())
	leave()
	attempt := store.beginAttempt(test, store.limits.address(testSourceIP))
	if auditError := store.recordFailedSetup(goneContext, attempt, testSourceIP); auditError != nil {
		test.Errorf("recording a failed setup whose client has gone gives %v", auditError)
	}
	unfinished := store.completeSetup(test)

	failedEntry := audit.Entry{
		ActorType: audit.ActorAnonymous, Action: "setup.failed", Result: audit.ResultFailure, SourceIP: testSourceIP, Details: map[string]any{},
	}
	user := unfinished.User
	wantEntries := []audit.Entry{failedEntry, failedEntry, {
		ActorType: audit.ActorAnonymous, Action: "setup.completed", TargetType: "user", TargetID: user.ID, TargetName: "Admin",
		Result: audit.ResultSuccess, SourceIP: testSourceIP, Details: map[string]any{"role": "admin", "unfinishedSignIn": unfinished.ID},
	}}
	records := store.auditRecords(test)
	entries := make([]audit.Entry, 0, len(records))
	for _, record := range records {
		entries = append(entries, record.Entry)
	}
	if !reflect.DeepEqual(entries, wantEntries) {
		test.Errorf("audited\n%+v\nwant\n%+v", entries, wantEntries)
	}
	logs := store.logs.String()
	for _, unwantedText := range []string{testPassword, setup.Token, unfinished.Token, "someone"} {
		if strings.Contains(logs, unwantedText) {
			test.Errorf("%q is in the log:\n%s", unwantedText, logs)
		}
	}
	if strings.Count(logs, `"level":"WARN"`) != 2 || strings.Count(logs, "\n") != 2 || strings.Count(logs, testSourceIP) != 2 {
		test.Errorf("logged\n%s\nwant one warning with the address for each failed setup", logs)
	}
}

// AC-15: a setup that can't be audited creates nothing and leaves the token
// valid, and an attempt with a wrong token isn't answered as one.
func TestAnUnauditedSetupFails(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	setup := Setup{Token: store.issueSetupToken(test), Username: "admin", Password: testPassword}
	if _, breakError := store.auditDatabase.ExecContext(testContext, "ALTER TABLE audit_entries RENAME TO moved_entries"); breakError != nil {
		test.Fatal(breakError)
	}

	if _, setupError := store.CompleteSetup(testContext, setup, testSourceIP); setupError == nil {
		test.Error("setup succeeded without its audit entry")
	}
	for _, tableName := range []string{"users", "unfinished_sign_ins", "authenticator_setups", "secrets"} {
		if rowCount := store.countRows(test, tableName); rowCount != 0 {
			test.Errorf("a setup without its audit entry left %d rows in %s, want none", rowCount, tableName)
		}
	}
	wrongSetup := setup
	wrongSetup.Token = newToken()
	if _, setupError := store.CompleteSetup(testContext, wrongSetup, testSourceIP); setupError == nil || errors.Is(setupError, ErrWrongSetupToken) {
		test.Errorf("an unaudited failure gives %v, want the error of the audit log", setupError)
	}

	if _, restoreError := store.auditDatabase.ExecContext(testContext, "ALTER TABLE moved_entries RENAME TO audit_entries"); restoreError != nil {
		test.Fatal(restoreError)
	}
	if _, setupError := store.CompleteSetup(testContext, setup, testSourceIP); setupError != nil {
		test.Errorf("the same setup then gives %v, want success", setupError)
	}
}

// Decisions: usernames are unique, and found, without regard to case, and shown
// as typed at setup.
func TestUsernamesDifferInMoreThanCase(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	admin := store.signInFirstAdmin(test).Session.User

	var foundID, username string
	scanError := store.mainDatabase.QueryRowContext(testContext, "SELECT id, username FROM users WHERE username = 'aDMIN'").Scan(&foundID, &username)
	if scanError != nil || foundID != admin.ID || username != "Admin" {
		test.Errorf("aDMIN finds the user %q (%v), want Admin", username, scanError)
	}
	_, insertError := store.mainDatabase.ExecContext(testContext, `
		INSERT INTO users (id, username, role, password_hash, password_salt, password_memory_kibibytes, password_passes, password_lanes, created_at)
		SELECT 'other', 'aDMIN', role, password_hash, password_salt, password_memory_kibibytes, password_passes, password_lanes, created_at FROM users`)
	if insertError == nil {
		test.Error("a second user has the same username in another case")
	}
}

// AC-2, AC-7: twenty wrong setup tokens from one address make it wait, whatever
// is in the attempts during the wait, which aren't audited. The right token counts
// as no failure, another address doesn't have to wait, and neither username nor
// sign-ins matter.
func TestSetupsAreLimitedPerAddress(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	rightSetup := Setup{Token: store.issueSetupToken(test), Username: "no spaces", Password: testPassword}
	for range 30 {
		if _, setupError := store.CompleteSetup(testContext, rightSetup, testSourceIP); errors.Is(setupError, ErrWrongSetupToken) {
			test.Fatalf("the right token gives %v", setupError)
		}
	}
	rightSetup.Username = "admin"
	wrongSetup := Setup{Token: newToken(), Username: "admin", Password: testPassword}
	const attemptCount = 100
	setupErrors := make([]error, attemptCount)
	var setups sync.WaitGroup
	for setupIndex := range attemptCount {
		setups.Go(func() { _, setupErrors[setupIndex] = store.CompleteSetup(testContext, wrongSetup, testSourceIP) })
	}
	setups.Wait()
	wrongCount := 0
	for _, setupError := range setupErrors {
		if errors.Is(setupError, ErrWrongSetupToken) {
			wrongCount++
		} else {
			checkWait(test, "one wrong token too many", setupError, 15*time.Minute)
		}
	}
	if wrongCount != 20 {
		test.Errorf("%d wrong tokens at once were checked, want 20", wrongCount)
	}
	_, setupError := store.CompleteSetup(testContext, rightSetup, testSourceIP)
	checkWait(test, "the right token during the wait", setupError, 15*time.Minute)

	entries := store.auditEntries(test, 0)
	waitCount := 0
	for _, entry := range entries {
		if entry.Action == "address.wait_started" {
			waitCount++
		}
	}
	if len(entries) != 21 || waitCount != 1 {
		test.Errorf("audited %d entries, %d of them for a wait, want the 20 failures and one wait", len(entries), waitCount)
	}
	if _, setupError := store.CompleteSetup(testContext, rightSetup, "192.0.2.8"); setupError != nil {
		test.Errorf("the right token from another address gives %v, want success", setupError)
	}
	if _, setupError := store.CompleteSetup(testContext, rightSetup, testSourceIP); !errors.Is(setupError, ErrAlreadySetUp) {
		test.Errorf("with a user, setup from the waiting address gives %v, want %v", setupError, ErrAlreadySetUp)
	}
}
