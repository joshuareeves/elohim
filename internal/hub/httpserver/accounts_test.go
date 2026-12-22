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
	"strings"
	"sync"
	"testing"
	"time"

	"elohim/internal/hub/accounts"
	"elohim/internal/hub/audit"
)

// Tests for spec m2/accounts-and-sessions; AC numbers refer to it.

const (
	setupPath        = "/api/v1/setup"
	sessionPath      = "/api/v1/session"
	fixturePassword  = "correct horse battery"
	wrongTokenDetail = "This setup token is wrong or has expired. Restarting the hub writes a new one to its log."
)

// accountAPI is the hub's handler over an account store in fresh, migrated
// databases, with a clock the test moves.
type accountAPI struct {
	handler      http.Handler
	mainDatabase *sql.DB
	auditLog     *audit.Log
	current      time.Time
	setupToken   string
}

func newAccountAPI(test *testing.T) *accountAPI {
	test.Helper()
	mainDatabase, auditLog := migratedDatabases(test)
	api := &accountAPI{mainDatabase: mainDatabase, auditLog: auditLog, current: time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)}
	logger := slog.New(slog.DiscardHandler)
	accountStore := accounts.NewStore(mainDatabase, auditLog, func() time.Time { return api.current }, logger)
	setupToken, issueError := accountStore.IssueSetupToken(context.Background())
	if issueError != nil {
		test.Fatal(issueError)
	}
	api.setupToken = setupToken
	api.handler = newHandler(logger, operations{accounts: accountStore}, accountStore, fixtureUI, fixtureBoundAddress, nil)
	return api
}

// send serves a request from 192.0.2.44, with sessionToken in its cookie unless
// it's "". isUserPresent sets the header that makes it use of the session.
func (api *accountAPI) send(method, path, body, sessionToken string, isUserPresent bool) *httptest.ResponseRecorder {
	request := newRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.RemoteAddr = "192.0.2.44:51000"
	if sessionToken != "" {
		request.Header.Set("Cookie", fmt.Sprintf("other=1; __Host-elohim-session=%s", sessionToken))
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

// signIn sets the hub up and returns the token in the cookie that this sets.
func (api *accountAPI) signIn(test *testing.T) string {
	test.Helper()
	response := api.send(http.MethodPost, setupPath, setupBody(api.setupToken, "Admin", fixturePassword), "", false)
	cookies := response.Result().Cookies()
	if response.Code != http.StatusCreated || len(cookies) != 1 {
		test.Fatalf("setup answers %d with %d cookies (body %s), want 201 with one", response.Code, len(cookies), response.Body)
	}
	return cookies[0].Value
}

// AC-2 to AC-4: setup is needed until it has created an admin and signed them
// in, with a session whose token is only in a cookie that scripts, other sites
// and plain HTTP don't get, and which outlives the browser.
func TestSetupSignsTheFirstAdminIn(test *testing.T) {
	api := newAccountAPI(test)
	checkSetupNeeded := func(want bool) {
		test.Helper()
		if fields := jsonFields(test, api.send(http.MethodGet, setupPath, "", "", false), http.StatusOK); !reflect.DeepEqual(fields, map[string]any{"isNeeded": want}) {
			test.Errorf("GET setup answers %v, want isNeeded %v", fields, want)
		}
	}
	checkSetupNeeded(true)

	response := api.send(http.MethodPost, setupPath, setupBody(api.setupToken, "Admin", fixturePassword), "", false)
	user := jsonFields(test, response, http.StatusCreated)
	userID, _ := user["id"].(string)
	if want := map[string]any{"id": userID, "username": "Admin", "role": "admin"}; userID == "" || !reflect.DeepEqual(user, want) {
		test.Errorf("setup answers %v, want Admin as an admin", user)
	}
	cookieHeaders := response.Header().Values("Set-Cookie")
	if len(cookieHeaders) != 1 {
		test.Fatalf("setup sets the cookies %q, want one", cookieHeaders)
	}
	cookie, parseError := http.ParseSetCookie(cookieHeaders[0])
	if parseError != nil || !tokenForm.MatchString(cookie.Value) {
		test.Fatalf("setup sets the cookie %q (%v), want a token of 32 bytes in hex", cookieHeaders[0], parseError)
	}
	wantHeader := fmt.Sprintf("__Host-elohim-session=%s; Path=/; Max-Age=1209600; HttpOnly; Secure; SameSite=Strict", cookie.Value)
	if cookieHeaders[0] != wantHeader {
		test.Errorf("setup sets the cookie %q, want %q", cookieHeaders[0], wantHeader)
	}
	if strings.Contains(response.Body.String(), cookie.Value) {
		test.Error("the session's token is in the answer's body too")
	}

	sessionResponse := api.send(http.MethodGet, sessionPath, "", cookie.Value, false)
	if fields := jsonFields(test, sessionResponse, http.StatusOK); !reflect.DeepEqual(fields, user) {
		test.Errorf("GET session answers %v, want %v", fields, user)
	}
	checkSetupNeeded(false)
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
			response := api.send(http.MethodPost, setupPath, testCase.body, "", false)
			checkProblem(test, response, http.StatusBadRequest)
			var problem Problem
			if decodeError := json.Unmarshal(response.Body.Bytes(), &problem); decodeError != nil {
				test.Fatal(decodeError)
			}
			if problem.Errors == nil || !reflect.DeepEqual(*problem.Errors, testCase.want) {
				test.Errorf("the problem's errors are %v, want %v", problem.Errors, testCase.want)
			}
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
	if response.Code != http.StatusCreated {
		test.Errorf("128 letters sent as 256 code points answer %d %s, want 201", response.Code, response.Body)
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
	if statusCounts[http.StatusCreated] != 1 || busyCount == 0 || statusCounts[http.StatusConflict]+busyCount != setupCount-1 {
		test.Errorf("the statuses are %v, want one 201, and 409 and 503 for the rest", statusCounts)
	}
	var userCount int
	scanError := api.mainDatabase.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM users").Scan(&userCount)
	if scanError != nil || userCount != 1 {
		test.Errorf("%d users are stored (%v), want 1", userCount, scanError)
	}
}
