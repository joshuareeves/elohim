package httpserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"elohim/internal/hub/accounts"
	"elohim/internal/hub/accounts/accountstest"
	"elohim/internal/hub/audit"
	"elohim/internal/hub/backupruns"
	"elohim/internal/hub/vault/vaulttest"
)

// Tests for spec m2/accounts-and-sessions; AC numbers refer to it.

const (
	setupPath         = "/api/v1/setup"
	sessionPath       = "/api/v1/session"
	accountChangePath = "/api/v1/account/password"
	fixturePassword   = "correct horse battery"
	wrongTokenDetail  = "This setup token is wrong or has expired. Restarting the hub writes a new one to its log."
)

// accountAPI is the hub's handler over an account store in fresh, migrated
// databases, with a clock the test moves.
type accountAPI struct {
	handler       http.Handler
	mainDatabase  *sql.DB
	auditDatabase *sql.DB
	auditLog      *audit.Log
	accountStore  *accounts.Store
	current       time.Time
	setupToken    string
}

func newAccountAPI(test *testing.T) *accountAPI {
	test.Helper()
	mainDatabase, auditDatabase := migratedDatabases(test)
	api := &accountAPI{
		mainDatabase: mainDatabase, auditDatabase: auditDatabase, auditLog: audit.New(auditDatabase),
		current: time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC),
	}
	logger := slog.New(slog.DiscardHandler)
	accountStore := accounts.NewStore(api.mainDatabase, vaulttest.Open(test, mainDatabase), api.auditLog,
		func() time.Time { return api.current }, logger, func([]string) {})
	setupToken, issueError := accountStore.IssueSetupToken(context.Background())
	if issueError != nil {
		test.Fatal(issueError)
	}
	api.setupToken = setupToken
	api.accountStore = accountStore
	api.handler = newHandler(logger, operations{accounts: accountStore, backups: backupruns.NewRunner(test.Context(), backupruns.Config{MainDatabase: mainDatabase})}, accountStore, fixtureUI, fixtureBoundAddress, nil)
	return api
}

// sendFrom serves a request without a cookie from the address.
func (api *accountAPI) sendFrom(address, method, path, body string) *httptest.ResponseRecorder {
	request := newRequestWithoutSession(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.RemoteAddr = address + ":51000"
	response := httptest.NewRecorder()
	api.handler.ServeHTTP(response, request)
	return response
}

// send serves a request from 192.0.2.44, with sessionToken in its cookie unless
// it's "". isUserPresent sets the header that makes it use of the session.
func (api *accountAPI) send(method, path, body, sessionToken string, isUserPresent bool) *httptest.ResponseRecorder {
	request := newRequestWithoutSession(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.RemoteAddr = "192.0.2.44:51000"
	if sessionToken != "" {
		setSessionToken(request, sessionToken)
	}
	if isUserPresent {
		request.Header.Set("Elohim-User-Present", "true")
	}
	response := httptest.NewRecorder()
	api.handler.ServeHTTP(response, request)
	return response
}

func setupBody(setupToken, username, password string) string {
	return fmt.Sprintf(`{"token": %q, "username": %q, "password": %q}`, setupToken, username, password)
}

// signIn sets the hub up, with the admin's second factor, and returns the token of the
// admin's session.
func (api *accountAPI) signIn(test *testing.T) string {
	test.Helper()
	return api.protectAdmin(test).sessionToken
}

// addViewer adds the user Vera, who signs in with accountstest.Password alone.
func (api *accountAPI) addViewer(test *testing.T) {
	test.Helper()
	accountstest.AddUser(test, api.mainDatabase, "Vera", accounts.RoleViewer)
}

// signInViewer signs Vera in and returns the token of the session.
func (api *accountAPI) signInViewer(test *testing.T) string {
	test.Helper()
	response := api.send(http.MethodPost, sessionPath, signInBody("Vera", accountstest.Password), "", false)
	if response.Code != http.StatusCreated {
		test.Fatalf("signing in answers %d %s, want 201", response.Code, response.Body)
	}
	return cookieValue(test, response, sessionCookieName)
}

// AC-2 to AC-4, m2/second-factor AC-6 and AC-7: setup is needed until it has created an
// admin. Its answer is the step that sets their second factor up, and no session. The
// step shows the same authenticator each time, and its first code signs them in, with a
// session whose token is only in a cookie that scripts, other sites and plain HTTP don't
// get, and which outlives the browser.
func TestSetupLeadsTheFirstAdminToASession(test *testing.T) {
	api := newAccountAPI(test)
	checkSetupNeeded := func(want bool) {
		test.Helper()
		if fields := jsonFields(test, api.send(http.MethodGet, setupPath, "", "", false), http.StatusOK); !reflect.DeepEqual(fields, map[string]any{"isNeeded": want}) {
			test.Errorf("GET setup answers %v, want isNeeded %v", fields, want)
		}
	}
	checkSetupNeeded(true)

	setupResponse := api.send(http.MethodPost, setupPath, setupBody(api.setupToken, "Admin", fixturePassword), "", false)
	wantStep := map[string]any{"step": "setup", "username": "Admin", "remainingSeconds": float64(1800)}
	if fields := jsonFields(test, setupResponse, http.StatusOK); !reflect.DeepEqual(fields, wantStep) {
		test.Errorf("setup answers %v, want %v", fields, wantStep)
	}
	signInToken := cookieValue(test, setupResponse, signInCookieName)
	wantSignInCookie := fmt.Sprintf("__Host-elohim-sign-in=%s; Path=/; Max-Age=1800; HttpOnly; Secure; SameSite=Strict", signInToken)
	if cookieHeader := setupResponse.Header().Get("Set-Cookie"); cookieHeader != wantSignInCookie || !tokenForm.MatchString(signInToken) {
		test.Errorf("setup sets the cookie %q, want %q", cookieHeader, wantSignInCookie)
	}
	checkSetupNeeded(false)
	for _, path := range []string{sessionPath, secondFactorPath} {
		checkProblem(test, api.send(http.MethodGet, path, "", signInToken, false), http.StatusUnauthorized)
	}

	api.current = api.current.Add(time.Minute)
	wantStep["remainingSeconds"] = float64(1740)
	if fields := jsonFields(test, api.sendWith("", signInToken, http.MethodGet, stepPath, ""), http.StatusOK); !reflect.DeepEqual(fields, map[string]any{"current": wantStep}) {
		test.Errorf("a minute later the step is %v, want %v", fields, wantStep)
	}
	setup := decodeResponse[AuthenticatorSetup](test, api.sendWith("", signInToken, http.MethodGet, signInSetupPath, ""))
	reloaded := decodeResponse[AuthenticatorSetup](test, api.sendWith("", signInToken, http.MethodGet, signInSetupPath, ""))
	if !reflect.DeepEqual(setup, reloaded) || len(setup.Key) != 32 || len(setup.QrCode) < 21 || setup.AccountName != "Admin" || setup.RemainingSeconds != 1740 {
		test.Errorf("the authenticator is %+v, and %+v after a reload, want the same key, a QR code, the username and 29 minutes", setup, reloaded)
	}
	wrongCode := codeBody(accountstest.WrongAuthenticatorCode(test, setup.Key, api.current))
	checkFieldErrors(test, api.sendWith("", signInToken, http.MethodPost, signInSetupCodePath, wrongCode), []FieldError{{Pointer: "/code", Detail: wrongCodeDetail}})

	response := api.sendWith("", signInToken, http.MethodPost, signInSetupCodePath, api.currentCodeBody(test, setup.Key))
	user := jsonFields(test, response, http.StatusCreated)
	if recoveryCodes, _ := user["recoveryCodes"].([]any); len(recoveryCodes) != 10 {
		test.Errorf("the first code answers with %d recovery codes, want ten", len(recoveryCodes))
	}
	delete(user, "recoveryCodes")
	userID, _ := user["id"].(string)
	want := map[string]any{
		"id": userID, "username": "Admin", "role": "admin",
		"permissions": []any{"read", "ownAccount", "operateMachines", "manageMachines", "manageHub"},
	}
	if userID == "" || !reflect.DeepEqual(user, want) {
		test.Errorf("the first code answers %v, want Admin as an admin", user)
	}
	cookieHeaders := response.Header().Values("Set-Cookie")
	if len(cookieHeaders) != 1 {
		test.Fatalf("the first code sets the cookies %q, want one", cookieHeaders)
	}
	cookie, parseError := http.ParseSetCookie(cookieHeaders[0])
	if parseError != nil || !tokenForm.MatchString(cookie.Value) {
		test.Fatalf("the first code sets the cookie %q (%v), want a token of 32 bytes in hex", cookieHeaders[0], parseError)
	}
	wantHeader := fmt.Sprintf("__Host-elohim-session=%s; Path=/; Max-Age=1209600; HttpOnly; Secure; SameSite=Strict", cookie.Value)
	if cookieHeaders[0] != wantHeader {
		test.Errorf("the first code sets the cookie %q, want %q", cookieHeaders[0], wantHeader)
	}
	if strings.Contains(response.Body.String(), cookie.Value) {
		test.Error("the session's token is in the answer's body too")
	}

	sessionResponse := api.send(http.MethodGet, sessionPath, "", cookie.Value, false)
	if fields := jsonFields(test, sessionResponse, http.StatusOK); !reflect.DeepEqual(fields, user) {
		test.Errorf("GET session answers %v, want %v", fields, user)
	}
	for _, path := range []string{signInSetupPath, stepPath} {
		method := map[string]string{signInSetupPath: http.MethodGet, stepPath: http.MethodDelete}[path]
		checkProblem(test, api.sendWith(cookie.Value, signInToken, method, path, ""), http.StatusUnauthorized)
	}
	secondResponse := api.send(http.MethodPost, setupPath, setupBody(api.setupToken, "second", fixturePassword), "", false)
	if detail := checkProblem(test, secondResponse, http.StatusConflict); detail != "This hub is set up already." || secondResponse.Header().Get("Set-Cookie") != "" {
		test.Errorf("a second setup answers %q with the cookie %q", detail, secondResponse.Header().Get("Set-Cookie"))
	}
}

// Decisions: without a valid session, who is signed in is a 401, which leaves
// the browser's cookie alone.
func TestWithoutASessionNobodyIsSignedIn(test *testing.T) {
	api := newAccountAPI(test)
	sessionToken := api.signIn(test)
	for name, wrongToken := range map[string]string{
		"no cookie": "", "another token": strings.Repeat("0", 64), "a longer token": sessionToken + "0", "text": "' OR 1=1 --",
	} {
		test.Run(name, func(test *testing.T) {
			response := api.send(http.MethodGet, sessionPath, "", wrongToken, true)
			checkProblem(test, response, http.StatusUnauthorized)
			if cookies := response.Header().Values("Set-Cookie"); len(cookies) != 0 {
				test.Errorf("the 401 sets the cookies %q, want none", cookies)
			}
		})
	}
}

// AC-6: any API request with the header is use of its session, and one without
// it isn't. When the session has ended, it is refused from the next request on.
func TestOnlyRequestsOfAPresentUserExtendTheSession(test *testing.T) {
	api := newAccountAPI(test)
	sessionToken := api.signIn(test)
	const unmatchedPath = "/api/v1/nothing-here"

	api.current = api.current.Add(23 * time.Hour)
	api.send(http.MethodGet, unmatchedPath, "", sessionToken, true)
	api.current = api.current.Add(23 * time.Hour)
	api.send(http.MethodGet, unmatchedPath, "", sessionToken, false)
	jsonFields(test, api.send(http.MethodGet, sessionPath, "", sessionToken, false), http.StatusOK)
	api.current = api.current.Add(time.Hour)
	checkProblem(test, api.send(http.MethodGet, sessionPath, "", sessionToken, true), http.StatusUnauthorized)
}

// A session that can't be read is an internal error, not a missing one: that
// would sign the user out.
func TestAnUnreadableSessionIsAnInternalError(test *testing.T) {
	api := newAccountAPI(test)
	sessionToken := api.signIn(test)
	if _, breakError := api.mainDatabase.ExecContext(context.Background(), "ALTER TABLE sessions RENAME TO moved_sessions"); breakError != nil {
		test.Fatal(breakError)
	}
	checkProblem(test, api.send(http.MethodGet, sessionPath, "", sessionToken, false), http.StatusInternalServerError)
}

// AC-2: what is wrong with a setup is said at its fields, never quoting them,
// and about the username and password only to someone with the right token. A
// wrong token is audited with the caller's address.
func TestWrongSetupsAreFieldProblems(test *testing.T) {
	api := newAccountAPI(test)
	const usernameDetail = "Must be 1 to 64 characters: letters from a to z, digits, dots, underscores and hyphens."
	wrongTokenError := []FieldError{{Pointer: "/token", Detail: wrongTokenDetail}}
	for name, testCase := range map[string]struct {
		body string
		want []FieldError
	}{
		"wrong token":                 {setupBody("wrong", "admin", fixturePassword), wrongTokenError},
		"wrong token and other input": {setupBody("wrong", "", ""), wrongTokenError},
		"wrong input": {setupBody(api.setupToken, "a b", "short"), []FieldError{
			{Pointer: "/username", Detail: usernameDetail}, {Pointer: "/password", Detail: "Must be at least 15 characters."},
		}},
		"long password": {setupBody(api.setupToken, "admin", strings.Repeat("a", 129)), []FieldError{
			{Pointer: "/password", Detail: "Must be at most 128 characters."},
		}},
		"wrong types": {`{"username": 5, "password": null, "role": "admin"}`, []FieldError{
			{Pointer: "/token", Detail: "Required."}, {Pointer: "/username", Detail: "Must be a string."},
			{Pointer: "/password", Detail: "Must be a string."}, {Pointer: "/role", Detail: "Unknown field."},
		}},
	} {
		test.Run(name, func(test *testing.T) {
			checkFieldErrors(test, api.send(http.MethodPost, setupPath, testCase.body, "", false), testCase.want)
		})
	}
	records, readError := api.auditLog.Read(context.Background(), 0, 10)
	if readError != nil {
		test.Fatal(readError)
	}
	if len(records) != 2 || records[0].SourceIP != "192.0.2.44" || records[0].Result != audit.ResultFailure {
		test.Errorf("audited %+v, want a failure from 192.0.2.44 for each wrong token", records)
	}
}

// Decisions: a password's length counts after normalization, so setup accepts one
// that is longer as it's sent, and the contract sets no length for what is sent.
func TestSetupCountsAPasswordAfterNormalization(test *testing.T) {
	api := newAccountAPI(test)
	const decomposedLetter = "e\u0301" // é as two code points
	response := api.send(http.MethodPost, setupPath, setupBody(api.setupToken, "admin", strings.Repeat(decomposedLetter, 128)), "", false)
	if response.Code != http.StatusOK {
		test.Errorf("128 letters sent as 256 code points answer %d %s, want 200", response.Code, response.Body)
	}

	contract, readError := os.ReadFile("../../../api/openapi.yaml")
	if readError != nil {
		test.Fatal(readError)
	}
	_, setupRequest, isFound := strings.Cut(string(contract), "\n    SetupRequest:\n")
	setupRequest, _, isFollowed := strings.Cut(setupRequest, "\n    SignedInUser:\n")
	if !isFound || !isFollowed {
		test.Fatal("the contract doesn't have SetupRequest and then SignedInUser")
	}
	if strings.Contains(setupRequest, "minLength:") || strings.Contains(setupRequest, "maxLength:") {
		test.Errorf("the contract limits the length of what is sent:\n%s", setupRequest)
	}
}

// AC-3, AC-7: of many setups at once with the right token exactly one succeeds.
// The others come too late, or find the queue for hashing full, which a 503 says
// with when to try again.
func TestManySetupsAtOnce(test *testing.T) {
	api := newAccountAPI(test)
	const setupCount = 60
	responses := make([]*httptest.ResponseRecorder, setupCount)
	startSignal := make(chan struct{})
	var setups sync.WaitGroup
	for setupIndex := range setupCount {
		setups.Go(func() {
			<-startSignal
			responses[setupIndex] = api.send(http.MethodPost, setupPath,
				setupBody(api.setupToken, fmt.Sprintf("admin%d", setupIndex), fixturePassword), "", false)
		})
	}
	close(startSignal)
	setups.Wait()

	statusCounts := map[int]int{}
	for _, response := range responses {
		statusCounts[response.Code]++
		if response.Code == http.StatusServiceUnavailable {
			checkProblem(test, response, http.StatusServiceUnavailable)
			if retryAfter := response.Header().Get("Retry-After"); retryAfter != "5" {
				test.Errorf("Retry-After %q, want 5", retryAfter)
			}
		}
	}
	busyCount := statusCounts[http.StatusServiceUnavailable]
	if statusCounts[http.StatusOK] != 1 || busyCount == 0 || statusCounts[http.StatusConflict]+busyCount != setupCount-1 {
		test.Errorf("the statuses are %v, want one 200, and 409 and 503 for the rest", statusCounts)
	}
	var userCount int
	scanError := api.mainDatabase.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM users").Scan(&userCount)
	if scanError != nil || userCount != 1 {
		test.Errorf("%d users are stored (%v), want 1", userCount, scanError)
	}
}

func signInBody(username, password string) string {
	return fmt.Sprintf(`{"username": %q, "password": %q}`, username, password)
}

func passwordChangeBody(currentPassword, newPassword string) string {
	return fmt.Sprintf(`{"currentPassword": %q, "newPassword": %q}`, currentPassword, newPassword)
}

// checkFieldErrors checks that the response is a 400 with exactly these errors.
func checkFieldErrors(test *testing.T, response *httptest.ResponseRecorder, want []FieldError) {
	test.Helper()
	checkProblem(test, response, http.StatusBadRequest)
	var problem Problem
	if decodeError := json.Unmarshal(response.Body.Bytes(), &problem); decodeError != nil {
		test.Fatal(decodeError)
	}
	if problem.Errors == nil || !reflect.DeepEqual(*problem.Errors, want) {
		test.Errorf("the problem's errors are %v, want %v", problem.Errors, want)
	}
}

// checkWaitProblem checks that the response is a 429 of its own problem type for
// a wait of this many seconds. wantAddress is the address in it, or "" for none.
func checkWaitProblem(test *testing.T, response *httptest.ResponseRecorder, wantSeconds int, wantAddress string) {
	test.Helper()
	want := map[string]any{
		"type": "urn:elohim:problem:too-many-failures", "title": "Too Many Requests", "status": float64(http.StatusTooManyRequests),
		"detail": fmt.Sprintf("Too many attempts failed. Try again in %d seconds.", wantSeconds), "retryAfterSeconds": float64(wantSeconds),
	}
	if wantAddress != "" {
		want["address"] = wantAddress
	}
	var problem map[string]any
	if decodeError := json.Unmarshal(response.Body.Bytes(), &problem); decodeError != nil {
		test.Fatal(decodeError)
	}
	if response.Code != http.StatusTooManyRequests || !reflect.DeepEqual(problem, want) {
		test.Errorf("answers %d %v, want 429 %v", response.Code, problem, want)
	}
	if header := response.Header(); header.Get("Retry-After") != fmt.Sprint(wantSeconds) || header.Get("Content-Type") != "application/problem+json" {
		test.Errorf("Retry-After %q and Content-Type %q, want %d and a problem", header.Get("Retry-After"), header.Get("Content-Type"), wantSeconds)
	}
}

// checkAudited checks the actions that were audited, in order, and that each entry
// has the caller's address. It returns the entries' session IDs.
func (api *accountAPI) checkAudited(test *testing.T, wantActions ...string) (sessionIDs []string) {
	test.Helper()
	records, readError := api.auditLog.Read(context.Background(), 0, audit.MaxPageSize)
	if readError != nil {
		test.Fatal(readError)
	}
	actions := make([]string, 0, len(records))
	sessionIDs = make([]string, 0, len(records))
	for _, record := range records {
		actions = append(actions, record.Action)
		sessionIDs = append(sessionIDs, record.SessionID)
		if record.SourceIP != "192.0.2.44" {
			test.Errorf("%s is audited with the address %q, want 192.0.2.44", record.Action, record.SourceIP)
		}
	}
	if !slices.Equal(actions, wantActions) {
		test.Fatalf("audited %v, want %v", actions, wantActions)
	}
	return sessionIDs
}

// AC-4, AC-6, AC-15: signing in answers with the user, sets the new session's
// cookie and ends the session that the request came with. Signing out ends it and
// deletes the cookie. Both are audited with the session and the caller's address.
func TestSigningInAndOut(test *testing.T) {
	api := newAccountAPI(test)
	api.addViewer(test)
	firstToken := api.signInViewer(test)
	user := jsonFields(test, api.send(http.MethodGet, sessionPath, "", firstToken, false), http.StatusOK)

	signInResponse := api.send(http.MethodPost, sessionPath, signInBody("VERA", accountstest.Password), firstToken, false)
	if fields := jsonFields(test, signInResponse, http.StatusCreated); !reflect.DeepEqual(fields, user) {
		test.Errorf("signing in answers %v, want %v", fields, user)
	}
	cookie, parseError := http.ParseSetCookie(signInResponse.Header().Get("Set-Cookie"))
	if parseError != nil || !tokenForm.MatchString(cookie.Value) || cookie.Value == firstToken {
		test.Fatalf("signing in sets the cookie %q (%v), want a new token", signInResponse.Header().Get("Set-Cookie"), parseError)
	}
	wantHeader := fmt.Sprintf("__Host-elohim-session=%s; Path=/; Max-Age=1209600; HttpOnly; Secure; SameSite=Strict", cookie.Value)
	if cookieHeaders := signInResponse.Header().Values("Set-Cookie"); len(cookieHeaders) != 1 || cookieHeaders[0] != wantHeader {
		test.Errorf("signing in sets the cookies %q, want %q", cookieHeaders, wantHeader)
	}
	if strings.Contains(signInResponse.Body.String(), cookie.Value) {
		test.Error("the session's token is in the answer's body too")
	}
	checkProblem(test, api.send(http.MethodGet, sessionPath, "", firstToken, false), http.StatusUnauthorized)
	jsonFields(test, api.send(http.MethodGet, sessionPath, "", cookie.Value, false), http.StatusOK)

	signOutResponse := api.send(http.MethodDelete, sessionPath, "", cookie.Value, false)
	cookieHeaders := signOutResponse.Header().Values("Set-Cookie")
	if want := "__Host-elohim-session=; Path=/; Max-Age=0; HttpOnly; Secure; SameSite=Strict"; signOutResponse.Code != http.StatusNoContent ||
		len(cookieHeaders) != 1 || cookieHeaders[0] != want {
		test.Errorf("signing out answers %d with the cookies %q, want 204 with %q", signOutResponse.Code, cookieHeaders, want)
	}
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		response := api.send(method, sessionPath, "", cookie.Value, true)
		checkProblem(test, response, http.StatusUnauthorized)
		if lateCookies := response.Header().Values("Set-Cookie"); len(lateCookies) != 0 {
			test.Errorf("a late %s sets the cookies %q, want none", method, lateCookies)
		}
	}
	sessionIDs := api.checkAudited(test, "sign_in.completed", "sign_in.completed", "sign_out.completed")
	if sessionIDs[1] == "" || sessionIDs[1] == sessionIDs[0] || sessionIDs[2] != sessionIDs[1] {
		test.Errorf("audited the sessions %q, want one for the first sign-in and another one for the second and signing out", sessionIDs)
	}
}

// AC-5: the answers for a wrong password and an unknown username are the same to
// the byte: a 400, never a 401, that points at no field and sets no cookie. Once
// they have to wait the answers are the same too, with the caller's address.
func TestAnswersDoNotShowWhetherAUsernameExists(test *testing.T) {
	api := newAccountAPI(test)
	api.signIn(test)
	for failureNumber := range 6 {
		wrongPasswordResponse := api.send(http.MethodPost, sessionPath, signInBody("Admin", "wrong"), "", false)
		unknownNameResponse := api.send(http.MethodPost, sessionPath, signInBody("nobody", "wrong"), "", false)
		if wrongPasswordResponse.Code != unknownNameResponse.Code || !reflect.DeepEqual(wrongPasswordResponse.Header(), unknownNameResponse.Header()) ||
			wrongPasswordResponse.Body.String() != unknownNameResponse.Body.String() {
			test.Errorf("attempt %d: a wrong password answers\n%v %s\nand an unknown username\n%v %s", failureNumber+1,
				wrongPasswordResponse.Header(), wrongPasswordResponse.Body, unknownNameResponse.Header(), unknownNameResponse.Body)
		}
		if failureNumber == 5 {
			checkWaitProblem(test, wrongPasswordResponse, 60, "192.0.2.44")
			continue
		}
		detail := checkProblem(test, wrongPasswordResponse, http.StatusBadRequest)
		if detail != "The username or the password is wrong." || strings.Contains(wrongPasswordResponse.Body.String(), "errors") {
			test.Errorf("a wrong password answers %s, want no word on which one is wrong", wrongPasswordResponse.Body)
		}
	}
	api.current = api.current.Add(59*time.Second + time.Millisecond)
	checkWaitProblem(test, api.send(http.MethodPost, sessionPath, signInBody("Admin", fixturePassword), "", false), 1, "192.0.2.44")
}

// A body that can't be a sign-in or a change of a password is refused before
// anything is checked or counted.
func TestMalformedAccountBodiesAreFieldProblems(test *testing.T) {
	api := newAccountAPI(test)
	sessionToken := api.signIn(test)
	for range 6 {
		response := api.send(http.MethodPost, sessionPath, `{"username": "Admin", "password": 5, "remember": true}`, "", false)
		checkFieldErrors(test, response, []FieldError{{Pointer: "/password", Detail: "Must be a string."}, {Pointer: "/remember", Detail: "Unknown field."}})
		response = api.send(http.MethodPut, accountChangePath, `{"currentPassword": null}`, sessionToken, false)
		checkFieldErrors(test, response, []FieldError{{Pointer: "/currentPassword", Detail: "Must be a string."}, {Pointer: "/newPassword", Detail: "Required."}})
	}
	if response := api.send(http.MethodPost, sessionPath, signInBody("Admin", fixturePassword), "", false); response.Code != http.StatusOK {
		test.Errorf("the right password then answers %d %s, want 200", response.Code, response.Body)
	}
}

// AC-6, AC-8: only someone who is signed in changes their password. What is wrong
// with a change is said at its field, a wrong current password with a 400 and never
// a 401, and too many of those are a 429 without the caller's address. Changes and
// failures are audited with the session and the address (AC-15).
func TestChangingThePassword(test *testing.T) {
	const newPassword = "another long password"
	api := newAccountAPI(test)
	api.addViewer(test)
	otherToken, sessionToken := api.signInViewer(test), api.signInViewer(test)

	for _, wrongToken := range []string{"", strings.Repeat("0", 64)} {
		checkProblem(test, api.send(http.MethodPut, accountChangePath, passwordChangeBody(accountstest.Password, newPassword), wrongToken, true), http.StatusUnauthorized)
	}
	checkFieldErrors(test, api.send(http.MethodPut, accountChangePath, passwordChangeBody(accountstest.Password, "short"), sessionToken, false),
		[]FieldError{{Pointer: "/newPassword", Detail: "Must be at least 15 characters."}})
	if response := api.send(http.MethodPut, accountChangePath, passwordChangeBody(accountstest.Password, newPassword), sessionToken, false); response.Code != http.StatusNoContent {
		test.Errorf("changing the password answers %d %s, want 204", response.Code, response.Body)
	}
	jsonFields(test, api.send(http.MethodGet, sessionPath, "", sessionToken, false), http.StatusOK)
	checkProblem(test, api.send(http.MethodGet, sessionPath, "", otherToken, false), http.StatusUnauthorized)
	for range 5 {
		checkFieldErrors(test, api.send(http.MethodPut, accountChangePath, passwordChangeBody(accountstest.Password, newPassword), sessionToken, false),
			[]FieldError{{Pointer: "/currentPassword", Detail: "This isn't the current password."}})
	}
	checkWaitProblem(test, api.send(http.MethodPut, accountChangePath, passwordChangeBody(newPassword, fixturePassword), sessionToken, false), 60, "")
	const failedAction = "password.change_failed"
	sessionIDs := api.checkAudited(test, "sign_in.completed", "sign_in.completed", "password.changed",
		failedAction, failedAction, failedAction, failedAction, failedAction, "username.wait_started")
	for _, sessionID := range sessionIDs[2:8] {
		if sessionID != sessionIDs[1] {
			test.Errorf("a change is audited with the session %q, want %q, which signing in began", sessionID, sessionIDs[1])
		}
	}
}

// fillHashingQueue fills the hashing queue until the returned function is called.
func (api *accountAPI) fillHashingQueue(test *testing.T) (release func()) {
	test.Helper()
	// Wrong sign-ins keep their places until they are audited. Ten fill the queue.
	_, giveBack := holdConnections(test, api.auditDatabase, api.auditDatabase.Stats().MaxOpenConnections)
	waitCountBefore := api.auditDatabase.Stats().WaitCount
	const signInCount = 10
	var signIns sync.WaitGroup
	for signInIndex := range signInCount {
		signIns.Go(func() {
			response := api.sendFrom(fmt.Sprintf("198.51.100.%d", signInIndex), http.MethodPost, sessionPath, signInBody(fmt.Sprintf("name%d", signInIndex), "wrong"))
			if response.Code != http.StatusBadRequest {
				test.Errorf("a wrong sign-in answers %d %s, want 400", response.Code, response.Body)
			}
		})
	}
	waitForWaiting(test, api.auditDatabase, waitCountBefore+signInCount)
	return func() {
		giveBack()
		signIns.Wait()
	}
}

// AC-7, decisions: when the hashing queue is full, changing the password is a 503
// with when to try again, and counts as no failure.
func TestAPasswordChangeFindsTheQueueFull(test *testing.T) {
	api := newAccountAPI(test)
	sessionToken := api.signIn(test)
	release := api.fillHashingQueue(test)
	changeBody := passwordChangeBody(fixturePassword, "another long password")
	for range 6 {
		response := api.send(http.MethodPut, accountChangePath, changeBody, sessionToken, false)
		checkProblem(test, response, http.StatusServiceUnavailable)
		if retryAfter := response.Header().Get("Retry-After"); retryAfter != "5" {
			test.Errorf("Retry-After %q, want 5", retryAfter)
		}
	}
	release()
	if response := api.send(http.MethodPut, accountChangePath, changeBody, sessionToken, false); response.Code != http.StatusNoContent {
		test.Errorf("changing the password then answers %d %s, want 204", response.Code, response.Body)
	}
}

// AC-2: too many wrong setup tokens from an address are a 429.
func TestTooManyWrongSetupTokensHaveToWait(test *testing.T) {
	api := newAccountAPI(test)
	for range 20 {
		checkFieldErrors(test, api.send(http.MethodPost, setupPath, setupBody("wrong", "admin", fixturePassword), "", false),
			[]FieldError{{Pointer: "/token", Detail: wrongTokenDetail}})
	}
	checkWaitProblem(test, api.send(http.MethodPost, setupPath, setupBody(api.setupToken, "admin", fixturePassword), "", false), 900, "")
}

// AC-7: when the hashing queue is full, a sign-in is a 503 with when to try again.
func TestManySignInsAtOnce(test *testing.T) {
	api := newAccountAPI(test)
	api.signIn(test)
	const signInCount = 60
	responses := make([]*httptest.ResponseRecorder, signInCount)
	startSignal := make(chan struct{})
	var signIns sync.WaitGroup
	for signInIndex := range signInCount {
		signIns.Go(func() {
			<-startSignal
			responses[signInIndex] = api.sendFrom(fmt.Sprintf("198.51.100.%d", signInIndex), http.MethodPost, sessionPath,
				signInBody(fmt.Sprintf("name%d", signInIndex), "wrong"))
		})
	}
	close(startSignal)
	signIns.Wait()
	statusCounts := map[int]int{}
	for _, response := range responses {
		statusCounts[response.Code]++
		if response.Code == http.StatusServiceUnavailable && response.Header().Get("Retry-After") != "5" {
			test.Errorf("Retry-After %q, want 5", response.Header().Get("Retry-After"))
		}
	}
	busyCount := statusCounts[http.StatusServiceUnavailable]
	if busyCount == 0 || statusCounts[http.StatusBadRequest]+busyCount != signInCount {
		test.Errorf("the statuses are %v, want only 400 and 503", statusCounts)
	}
}

// AC-9: after "login allow" the allowed address signs in during a wait, however its
// connection writes it. The answer to another address is the same, to the byte, as
// without the allowance: nobody there learns of it.
func TestAnAllowedAddressSignsInDuringAWait(test *testing.T) {
	for allowedAddress, remoteHost := range map[string]string{
		"192.0.2.7":   "[::ffff:192.0.2.7]",
		"192.0.2.8":   "192.0.2.8",
		"2001:db8::7": "[2001:db8::7]",
		"fe80::7":     "[fe80::7%eth0]",
	} {
		test.Run(allowedAddress, func(test *testing.T) {
			api := newAccountAPI(test)
			api.addViewer(test)
			for range 5 {
				checkProblem(test, api.sendFrom("198.51.100.1", http.MethodPost, sessionPath, signInBody("Vera", "wrong")), http.StatusBadRequest)
			}
			signInFrom := func(host, password string) *httptest.ResponseRecorder {
				return api.sendFrom(host, http.MethodPost, sessionPath, signInBody("Vera", password))
			}
			checkWaitProblem(test, signInFrom(remoteHost, accountstest.Password), 60, allowedAddress)
			answerBefore := signInFrom("[2001:db8::8]", accountstest.Password)

			if allowError := api.accountStore.AllowSignIns(context.Background(), allowedAddress); allowError != nil {
				test.Fatal(allowError)
			}

			answerAfter := signInFrom("[2001:db8::8]", accountstest.Password)
			checkWaitProblem(test, answerAfter, 60, "2001:db8::8")
			if !reflect.DeepEqual(answerAfter.Header(), answerBefore.Header()) || answerAfter.Body.String() != answerBefore.Body.String() {
				test.Errorf("another address gets\n%v %s\nwith the allowance and\n%v %s\nwithout", answerAfter.Header(), answerAfter.Body, answerBefore.Header(), answerBefore.Body)
			}
			if response := signInFrom(remoteHost, accountstest.Password); response.Code != http.StatusCreated {
				test.Errorf("the allowed address gets %d %s, want 201", response.Code, response.Body)
			}
			checkWaitProblem(test, signInFrom(remoteHost, accountstest.Password), 60, allowedAddress)
		})
	}
}

// Another site can neither sign a browser in nor out, nor change a password.
func TestAccountOperationsRefuseOtherOrigins(test *testing.T) {
	api := newAccountAPI(test)
	sessionToken := api.signIn(test)
	for _, testCase := range []struct{ method, path, body string }{
		{http.MethodPost, sessionPath, signInBody("Admin", fixturePassword)},
		{http.MethodDelete, sessionPath, ""},
		{http.MethodPut, accountChangePath, passwordChangeBody(fixturePassword, "another long password")},
	} {
		request := newRequestWithoutSession(testCase.method, testCase.path, strings.NewReader(testCase.body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Cookie", fmt.Sprintf("__Host-elohim-session=%s", sessionToken))
		request.Header.Set("Sec-Fetch-Site", "cross-site")
		response := httptest.NewRecorder()
		api.handler.ServeHTTP(response, request)
		checkProblem(test, response, http.StatusForbidden)
	}
	jsonFields(test, api.send(http.MethodGet, sessionPath, "", sessionToken, false), http.StatusOK)
}
