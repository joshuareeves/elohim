package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/accounts"
	"elohim/internal/hub/accounts/accountstest"
	"elohim/internal/hub/audit"
)

// Tests for spec m2/second-factor; AC numbers refer to it.

const (
	stepPath               = "/api/v1/session/step"
	stepCodePath           = "/api/v1/session/step/code"
	stepChangePath         = "/api/v1/session/step/password"
	signInSetupPath        = "/api/v1/session/step/setup"
	signInSetupCodePath    = "/api/v1/session/step/setup/code"
	secondFactorPath       = "/api/v1/account/second-factor"
	turnOnPath             = "/api/v1/account/second-factor/turn-on"
	replacePath            = "/api/v1/account/second-factor/replace"
	authenticatorSetupPath = "/api/v1/account/second-factor/setup"
	firstCodePath          = "/api/v1/account/second-factor/setup/code"
	recoveryCodesPath      = "/api/v1/account/second-factor/recovery-codes"
	turnOffPath            = "/api/v1/account/second-factor/turn-off"

	// wrongRecoveryCode is a recovery code that no user has.
	wrongRecoveryCode = "AAAA-AAAA-AAAA-AAAA"

	wrongCodeDetail         = "This code is wrong or was used already. Check that the clocks of your phone and of the hub are right."
	wrongRecoveryCodeDetail = "This recovery code is wrong or was used already."
)

func codeBody(code string) string { return fmt.Sprintf(`{"code": %q}`, code) }

func recoveryCodeBody(recoveryCode string) string {
	return fmt.Sprintf(`{"recoveryCode": %q}`, recoveryCode)
}

func passwordEntryBody(password string) string {
	return fmt.Sprintf(`{"currentPassword": %q}`, password)
}

// cookieValue returns the value of the only cookie that the response sets, which must
// have this name.
func cookieValue(test *testing.T, response *httptest.ResponseRecorder, wantName string) string {
	test.Helper()
	cookies := response.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != wantName {
		test.Fatalf("%d %s sets the cookies %v, want only %s", response.Code, response.Body, cookies, wantName)
	}
	return cookies[0].Value
}

// decodeResponse returns the JSON of a response with the status 200.
func decodeResponse[TAnswer any](test *testing.T, response *httptest.ResponseRecorder) TAnswer {
	test.Helper()
	var answer TAnswer
	if decodeError := json.Unmarshal(response.Body.Bytes(), &answer); decodeError != nil || response.Code != http.StatusOK {
		test.Fatalf("answered %d %s (%v), want 200", response.Code, response.Body, decodeError)
	}
	return answer
}

// shownKey returns the key of the setup that the response shows.
func shownKey(test *testing.T, response *httptest.ResponseRecorder) string {
	test.Helper()
	setup := decodeResponse[CurrentAuthenticatorSetup](test, response).Current
	if setup == nil {
		test.Fatal("the session has no setup")
	}
	return setup.Key
}

// shownRecoveryCodes returns the recovery codes in the response, which must be ten.
func shownRecoveryCodes(test *testing.T, response *httptest.ResponseRecorder) []string {
	test.Helper()
	recoveryCodes := decodeResponse[RecoveryCodes](test, response).RecoveryCodes
	if len(recoveryCodes) != 10 {
		test.Fatalf("the answer has %d recovery codes, want ten", len(recoveryCodes))
	}
	return recoveryCodes
}

// sendWith serves a request from 192.0.2.44 with these cookies, each unless it's "".
func (api *accountAPI) sendWith(sessionToken, signInToken, method, path, body string) *httptest.ResponseRecorder {
	request := newRequestWithoutSession(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.RemoteAddr = "192.0.2.44:51000"
	if sessionToken != "" {
		setSessionToken(request, sessionToken)
	}
	if signInToken != "" {
		addCookie(request, signInCookieName, signInToken)
	}
	response := httptest.NewRecorder()
	api.handler.ServeHTTP(response, request)
	return response
}

// secondFactorUser is the first admin, whose second factor is on.
type secondFactorUser struct {
	sessionToken  string
	key           string
	recoveryCodes []string
}

// completeSetup creates the first admin, and returns the token of the unfinished sign-in
// that this begins.
func (api *accountAPI) completeSetup(test *testing.T) string {
	test.Helper()
	response := api.sendWith("", "", http.MethodPost, setupPath, setupBody(api.setupToken, "Admin", fixturePassword))
	if response.Code != http.StatusOK {
		test.Fatalf("setup answers %d %s, want 200", response.Code, response.Body)
	}
	return cookieValue(test, response, signInCookieName)
}

// protectAdmin sets the hub up, with the admin's second factor, and moves the clock on,
// so that the code used for that isn't the current one any more.
func (api *accountAPI) protectAdmin(test *testing.T) secondFactorUser {
	test.Helper()
	signInToken := api.completeSetup(test)
	user := secondFactorUser{key: decodeResponse[AuthenticatorSetup](test, api.sendWith("", signInToken, http.MethodGet, signInSetupPath, "")).Key}
	response := api.sendWith("", signInToken, http.MethodPost, signInSetupCodePath, api.currentCodeBody(test, user.key))
	var signIn SetupSignIn
	if decodeError := json.Unmarshal(response.Body.Bytes(), &signIn); decodeError != nil || response.Code != http.StatusCreated {
		test.Fatalf("the first code answers %d %s (%v), want 201", response.Code, response.Body, decodeError)
	}
	user.sessionToken, user.recoveryCodes = cookieValue(test, response, sessionCookieName), signIn.RecoveryCodes
	api.current = api.current.Add(time.Minute)
	return user
}

// currentCodeBody is the body with the code that an app with the key shows now.
func (api *accountAPI) currentCodeBody(test *testing.T, key string) string {
	test.Helper()
	return codeBody(accountstest.AuthenticatorCode(test, key, api.current))
}

// beginSignIn gives the admin's password, and returns the token of the unfinished
// sign-in that this begins.
func (api *accountAPI) beginSignIn(test *testing.T) string {
	test.Helper()
	response := api.sendWith("", "", http.MethodPost, sessionPath, signInBody("Admin", fixturePassword))
	if response.Code != http.StatusOK {
		test.Fatalf("the right password answers %d %s, want 200", response.Code, response.Body)
	}
	return cookieValue(test, response, signInCookieName)
}

// AC-1, AC-3: for a user with a second factor the right password answers with the
// step and a cookie as strict as the session's, which isn't in the answer itself. The
// open step can be asked for again, and by anyone. The code answers with the user and
// the session's cookie, and leaves nothing of the sign-in.
func TestSigningInWithASecondFactor(test *testing.T) {
	api := newAccountAPI(test)
	user := api.protectAdmin(test)
	passwordResponse := api.sendWith(user.sessionToken, "", http.MethodPost, sessionPath, signInBody("ADMIN", fixturePassword))
	wantStep := map[string]any{"step": "code", "username": "Admin", "remainingSeconds": float64(300)}
	if fields := jsonFields(test, passwordResponse, http.StatusOK); !reflect.DeepEqual(fields, wantStep) {
		test.Errorf("the right password answers %v, want %v", fields, wantStep)
	}
	signInToken := cookieValue(test, passwordResponse, signInCookieName)
	wantCookie := fmt.Sprintf("__Host-elohim-sign-in=%s; Path=/; Max-Age=1800; HttpOnly; Secure; SameSite=Strict", signInToken)
	if cookieHeader := passwordResponse.Header().Get("Set-Cookie"); cookieHeader != wantCookie || !tokenForm.MatchString(signInToken) {
		test.Errorf("the right password sets the cookie %q, want %q", cookieHeader, wantCookie)
	}
	if strings.Contains(passwordResponse.Body.String(), signInToken) {
		test.Error("the token is in the answer's body too")
	}
	jsonFields(test, api.sendWith(user.sessionToken, "", http.MethodGet, sessionPath, ""), http.StatusOK) // still open

	api.current = api.current.Add(time.Minute)
	wantStep["remainingSeconds"] = float64(240)
	if fields := jsonFields(test, api.sendWith("", signInToken, http.MethodGet, stepPath, ""), http.StatusOK); !reflect.DeepEqual(fields, map[string]any{"current": wantStep}) {
		test.Errorf("a minute later the step is %v, want %v", fields, wantStep)
	}
	for _, wrongToken := range []string{"", strings.Repeat("0", 64), user.sessionToken, "' OR 1=1 --"} {
		if fields := jsonFields(test, api.sendWith("", wrongToken, http.MethodGet, stepPath, ""), http.StatusOK); len(fields) != 0 {
			test.Errorf("without an unfinished sign-in the step is %v, want none", fields)
		}
	}

	wrongResponse := api.sendWith("", signInToken, http.MethodPost, stepCodePath, codeBody(accountstest.WrongAuthenticatorCode(test, user.key, api.current)))
	checkFieldErrors(test, wrongResponse, []FieldError{{Pointer: "/code", Detail: wrongCodeDetail}})
	wrongResponse = api.sendWith("", signInToken, http.MethodPost, stepCodePath, recoveryCodeBody(wrongRecoveryCode))
	checkFieldErrors(test, wrongResponse, []FieldError{{Pointer: "/recoveryCode", Detail: wrongRecoveryCodeDetail}})

	codeResponse := api.sendWith(user.sessionToken, signInToken, http.MethodPost, stepCodePath, api.currentCodeBody(test, user.key))
	fields := jsonFields(test, codeResponse, http.StatusCreated)
	sessionToken := cookieValue(test, codeResponse, sessionCookieName)
	signedIn := jsonFields(test, api.sendWith(sessionToken, "", http.MethodGet, sessionPath, ""), http.StatusOK)
	signedIn["usedCode"], signedIn["recoveryCodesLeft"] = "authenticator", float64(10)
	if !reflect.DeepEqual(fields, signedIn) || signedIn["username"] != "Admin" {
		test.Errorf("the code answers %v, want %v", fields, signedIn)
	}
	checkProblem(test, api.sendWith(user.sessionToken, "", http.MethodGet, sessionPath, ""), http.StatusUnauthorized)
	checkProblem(test, api.sendWith(sessionToken, signInToken, http.MethodPost, stepCodePath, recoveryCodeBody(user.recoveryCodes[0])), http.StatusUnauthorized)

	recoveryResponse := api.sendWith("", api.beginSignIn(test), http.MethodPost, stepCodePath, recoveryCodeBody(strings.ToLower(user.recoveryCodes[0])))
	if recovered := jsonFields(test, recoveryResponse, http.StatusCreated); recovered["usedCode"] != "recoveryCode" || recovered["recoveryCodesLeft"] != float64(9) {
		test.Errorf("a recovery code answers %v, want its kind and that nine are left", recovered)
	}
}

// AC-1, AC-6: with the cookie of an unfinished sign-in, at either step, every operation
// but those of its steps answers as without a session, also if the token is sent as a
// session's.
func TestAnUnfinishedSignInOpensOnlyItsSteps(test *testing.T) {
	for _, testCase := range []struct {
		cookieName    string
		isAtSetupStep bool
	}{{signInCookieName, false}, {sessionCookieName, false}, {signInCookieName, true}, {sessionCookieName, true}} {
		cookieName := testCase.cookieName
		api := newWholeAPI(test)
		accountstest.AddUser(test, api.mainDatabase, "admin", accounts.RoleAdmin)
		if testCase.isAtSetupStep {
			if _, deleteError := api.mainDatabase.ExecContext(context.Background(), "DELETE FROM authenticators"); deleteError != nil {
				test.Fatal(deleteError)
			}
		}
		result, signInError := api.accountStore.SignIn(context.Background(), accounts.Credentials{Username: "admin", Password: accountstest.Password}, accounts.Replaced{}, "192.0.2.1")
		if signInError != nil || result.UnfinishedSignIn == nil {
			test.Fatalf("the right password gives %+v (%v), want an unfinished sign-in", result, signInError)
		}
		for _, row := range expectedResults(test, api) {
			if routePermissions[row.route] == signInStepAccess && cookieName == signInCookieName || row.route == "POST /api/v1/session" {
				continue
			}
			method, _, _ := strings.Cut(row.route, " ")
			request := newRequestWithoutSession(method, row.path, strings.NewReader(row.body))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Origin", "https://"+fixtureBoundAddress.String())
			addCookie(request, cookieName, result.UnfinishedSignIn.Token)
			response := httptest.NewRecorder()
			api.handler.ServeHTTP(response, request)
			if response.Code != row.anonymous {
				test.Errorf("%s with an unfinished sign-in as %s answers %d %s, want %d", row.route, cookieName, response.Code, response.Body, row.anonymous)
			}
		}
	}
}

// Decisions: starting over ends the unfinished sign-in in the hub, too.
func TestStartingOver(test *testing.T) {
	api := newAccountAPI(test)
	user := api.protectAdmin(test)
	signInToken := api.beginSignIn(test)
	if response := api.sendWith("", signInToken, http.MethodDelete, stepPath, ""); response.Code != http.StatusNoContent || len(response.Header().Values("Set-Cookie")) != 0 {
		test.Errorf("starting over answers %d %s with the headers %v, want 204 and no cookie", response.Code, response.Body, response.Header())
	}
	checkProblem(test, api.sendWith("", signInToken, http.MethodPost, stepCodePath, recoveryCodeBody(user.recoveryCodes[0])), http.StatusUnauthorized)
	checkProblem(test, api.sendWith("", signInToken, http.MethodDelete, stepPath, ""), http.StatusUnauthorized)
	if fields := jsonFields(test, api.sendWith("", signInToken, http.MethodGet, stepPath, ""), http.StatusOK); len(fields) != 0 {
		test.Errorf("afterwards the step is %v, want none", fields)
	}
}

// AC-4, decisions: a wait for wrong codes is a 429 that says that somebody else may know
// the password, with the caller's address at the code step and without it on the account
// page. It shows with the step itself, and in the answer to the password.
func TestAWaitForWrongCodes(test *testing.T) {
	api := newAccountAPI(test)
	user := api.protectAdmin(test)
	signInToken := api.beginSignIn(test)
	for range 5 {
		checkFieldErrors(test, api.sendWith("", signInToken, http.MethodPost, stepCodePath, recoveryCodeBody(wrongRecoveryCode)),
			[]FieldError{{Pointer: "/recoveryCode", Detail: wrongRecoveryCodeDetail}})
	}
	api.current = api.current.Add(10 * time.Second)
	for name, testCase := range map[string]struct {
		signInToken, path string
		wantAddress       any
	}{
		"the code step":    {signInToken, stepCodePath, "192.0.2.44"},
		"the account page": {"", replacePath, nil},
	} {
		response := api.sendWith(user.sessionToken, testCase.signInToken, http.MethodPost, testCase.path, api.currentCodeBody(test, user.key))
		want := map[string]any{
			"type": "urn:elohim:problem:too-many-failures", "title": "Too Many Requests", "status": float64(429), "retryAfterSeconds": float64(50), "isForCodes": true,
			"detail": "Too many attempts failed. Try again in 50 seconds. If they weren't yours, somebody else may know your password.",
		}
		if testCase.wantAddress != nil {
			want["address"] = testCase.wantAddress
		}
		var problem map[string]any
		if decodeError := json.Unmarshal(response.Body.Bytes(), &problem); decodeError != nil {
			test.Fatal(decodeError)
		}
		if response.Code != http.StatusTooManyRequests || response.Header().Get("Retry-After") != "50" || !reflect.DeepEqual(problem, want) {
			test.Errorf("%s answers %d %v, want 429 %v", name, response.Code, problem, want)
		}
	}
	wantWait := map[string]any{"retryAfterSeconds": float64(50), "address": "192.0.2.44", "isForCodes": true}
	stepFields := jsonFields(test, api.sendWith("", signInToken, http.MethodGet, stepPath, ""), http.StatusOK)
	step, isStep := stepFields["current"].(map[string]any)
	if !isStep {
		test.Fatalf("the step is %v, want the current one", stepFields)
	}
	passwordStep := jsonFields(test, api.sendWith("", "", http.MethodPost, sessionPath, signInBody("Admin", fixturePassword)), http.StatusOK)
	if !reflect.DeepEqual(step["wait"], wantWait) || !reflect.DeepEqual(passwordStep["wait"], wantWait) {
		test.Errorf("the step has the wait %v, and %v right after the password, want %v", step["wait"], passwordStep["wait"], wantWait)
	}
}

// Decisions: an operation for another step than the open one is a 409, which leaves the
// step as it was. At the setup's step a wait is one of the address only, and doesn't speak
// of the password.
func TestAnOperationForAnotherStepIsAConflict(test *testing.T) {
	const otherStepDetail = "Signing in is at another step."
	api := newAccountAPI(test)
	setupToken := api.completeSetup(test)
	checkStep := func(signInToken, want string) {
		test.Helper()
		step := decodeResponse[CurrentSignInStep](test, api.sendWith("", signInToken, http.MethodGet, stepPath, "")).Current
		if step == nil || string(step.Step) != want {
			test.Errorf("the step is %+v, want %s", step, want)
		}
	}
	for path, body := range map[string]string{stepCodePath: codeBody("123456"), stepChangePath: newPasswordBody("too short")} {
		if detail := checkProblem(test, api.sendWith("", setupToken, http.MethodPost, path, body), http.StatusConflict); detail != otherStepDetail {
			test.Errorf("%s while setting up answers %q, want %q", path, detail, otherStepDetail)
		}
	}
	checkStep(setupToken, "setup")
	key := decodeResponse[AuthenticatorSetup](test, api.sendWith("", setupToken, http.MethodGet, signInSetupPath, "")).Key
	wrongCode := codeBody(accountstest.WrongAuthenticatorCode(test, key, api.current))
	for range 20 {
		checkFieldErrors(test, api.sendWith("", setupToken, http.MethodPost, signInSetupCodePath, wrongCode), []FieldError{{Pointer: "/code", Detail: wrongCodeDetail}})
	}
	checkWaitProblem(test, api.sendWith("", setupToken, http.MethodPost, signInSetupCodePath, api.currentCodeBody(test, key)), 900, "192.0.2.44")
	step := decodeResponse[CurrentSignInStep](test, api.sendWith("", setupToken, http.MethodGet, stepPath, "")).Current
	if step == nil || step.Wait == nil || step.Wait.IsForCodes || step.Wait.RetryAfterSeconds != 900 {
		test.Errorf("the step is %+v, want the wait of the address", step)
	}

	api = newAccountAPI(test)
	user := api.protectAdmin(test)
	codeToken := api.beginSignIn(test)
	auditedCount := len(api.records(test))
	for _, response := range []*httptest.ResponseRecorder{
		api.sendWith("", codeToken, http.MethodGet, signInSetupPath, ""),
		api.sendWith("", codeToken, http.MethodPost, signInSetupCodePath, api.currentCodeBody(test, user.key)),
		api.sendWith("", codeToken, http.MethodPost, stepChangePath, newPasswordBody("another long password")),
	} {
		if detail := checkProblem(test, response, http.StatusConflict); detail != otherStepDetail {
			test.Errorf("another step's operation at the code's step answers %q, want %q", detail, otherStepDetail)
		}
	}
	checkStep(codeToken, "code")
	if records := api.records(test); len(records) != auditedCount {
		test.Errorf("audited %+v, want nothing", records[auditedCount:])
	}

	newPasswordToken := api.beginWithTemporaryPassword(test)
	if response := api.sendWith("", newPasswordToken, http.MethodPost, stepCodePath, api.currentCodeBody(test, user.key)); response.Code != http.StatusOK {
		test.Fatalf("the code answers %d %s, want 200", response.Code, response.Body)
	}
	for _, response := range []*httptest.ResponseRecorder{
		api.sendWith("", newPasswordToken, http.MethodPost, stepCodePath, recoveryCodeBody(user.recoveryCodes[0])),
		api.sendWith("", newPasswordToken, http.MethodGet, signInSetupPath, ""),
		api.sendWith("", newPasswordToken, http.MethodPost, signInSetupCodePath, codeBody("123456")),
	} {
		if detail := checkProblem(test, response, http.StatusConflict); detail != otherStepDetail {
			test.Errorf("another step's operation at the new password answers %q, want %q", detail, otherStepDetail)
		}
	}
	checkStep(newPasswordToken, "newPassword")
}

// AC-14: whatever can't be audited is a 500 and an error in the log, never the ordinary
// answer to what was wrong: otherwise nobody would learn that the audit log fails.
func TestWhatCannotBeAuditedIsAnInternalError(test *testing.T) {
	type unauditedCase struct{ name, path, body string }
	check := func(api *accountAPI, sessionToken, signInToken string, testCases []unauditedCase) {
		test.Helper()
		if _, breakError := api.auditDatabase.ExecContext(context.Background(), "ALTER TABLE audit_entries RENAME TO moved_entries"); breakError != nil {
			test.Fatal(breakError)
		}
		var logs bytes.Buffer
		api.handler = newHandler(slog.New(slog.NewJSONHandler(&logs, nil)), operations{accounts: api.accountStore}, api.accountStore, fixtureUI, fixtureBoundAddress, nil)
		for _, testCase := range testCases {
			// So that none of them has to wait for those before it.
			if _, deleteError := api.mainDatabase.ExecContext(context.Background(), "DELETE FROM code_guesses"); deleteError != nil {
				test.Fatal(deleteError)
			}
			logs.Reset()
			response := api.sendWith(sessionToken, signInToken, http.MethodPost, testCase.path, testCase.body)
			if response.Code != http.StatusInternalServerError || !strings.Contains(response.Body.String(), internalErrorDetail) || len(response.Result().Cookies()) != 0 {
				test.Errorf("%s answers %d %s, want 500 and no cookie", testCase.name, response.Code, response.Body)
			}
			if logged := logs.String(); !strings.Contains(logged, `"level":"ERROR"`) || !strings.Contains(logged, "no such table: audit_entries") {
				test.Errorf("%s logs %s, want the failure of the audit log", testCase.name, logged)
			}
		}
	}

	api := newAccountAPI(test)
	user := api.protectAdmin(test)
	// Only a Viewer can turn it off.
	if _, updateError := api.mainDatabase.ExecContext(context.Background(), "UPDATE users SET role = 'viewer'"); updateError != nil {
		test.Fatal(updateError)
	}
	if response := api.sendWith(user.sessionToken, "", http.MethodPost, replacePath, recoveryCodeBody(user.recoveryCodes[0])); response.Code != http.StatusNoContent {
		test.Fatalf("replacing answers %d %s, want 204", response.Code, response.Body)
	}
	newKey := shownKey(test, api.sendWith(user.sessionToken, "", http.MethodGet, authenticatorSetupPath, ""))
	wrongCode, rightCode := codeBody(accountstest.WrongAuthenticatorCode(test, user.key, api.current)), recoveryCodeBody(user.recoveryCodes[1])
	check(api, user.sessionToken, api.beginSignIn(test), []unauditedCase{
		{"a right password that a step follows", sessionPath, signInBody("Admin", fixturePassword)},
		{"a wrong password", sessionPath, signInBody("Admin", "wrong")},
		{"a wrong code at the step", stepCodePath, wrongCode},
		{"a wrong recovery code at the step", stepCodePath, recoveryCodeBody(wrongRecoveryCode)},
		{"a right code at the step", stepCodePath, rightCode},
		{"replacing with a wrong code", replacePath, wrongCode},
		{"replacing", replacePath, rightCode},
		{"new recovery codes with a wrong code", recoveryCodesPath, wrongCode},
		{"new recovery codes", recoveryCodesPath, rightCode},
		{"turning it off with a wrong code", turnOffPath, wrongCode},
		{"turning it off", turnOffPath, rightCode},
		{"a wrong first code", firstCodePath, codeBody(accountstest.WrongAuthenticatorCode(test, newKey, api.current))},
		{"the first code", firstCodePath, api.currentCodeBody(test, newKey)},
	})

	viewerAPI := newAccountAPI(test)
	viewerAPI.addViewer(test)
	check(viewerAPI, viewerAPI.signInViewer(test), "", []unauditedCase{
		{"turning it on with a wrong password", turnOnPath, passwordEntryBody("wrong")},
		{"turning it on", turnOnPath, passwordEntryBody(accountstest.Password)},
	})

	setupAPI := newAccountAPI(test)
	setupToken := setupAPI.completeSetup(test)
	key := decodeResponse[AuthenticatorSetup](test, setupAPI.sendWith("", setupToken, http.MethodGet, signInSetupPath, "")).Key
	check(setupAPI, "", setupToken, []unauditedCase{
		{"a right password that the setup follows", sessionPath, signInBody("Admin", fixturePassword)},
		{"a wrong first code while signing in", signInSetupCodePath, codeBody(accountstest.WrongAuthenticatorCode(test, key, setupAPI.current))},
		{"the first code while signing in", signInSetupCodePath, setupAPI.currentCodeBody(test, key)},
	})

	resetAPI := newAccountAPI(test)
	resetAPI.addViewer(test)
	temporaryPassword := resetAPI.resetPassword(test, "Vera")
	resetToken := cookieValue(test, resetAPI.sendWith("", "", http.MethodPost, sessionPath, signInBody("Vera", temporaryPassword)), signInCookieName)
	check(resetAPI, "", resetToken, []unauditedCase{
		{"a temporary password", sessionPath, signInBody("Vera", temporaryPassword)},
		{"a new password", stepChangePath, newPasswordBody("another long password")},
	})
}

// Decisions: the answers to a wrong password say nothing of a second factor: they are
// the same, to the byte, as for a username that no user has, also while the user's codes
// have to wait.
func TestAWrongPasswordDoesNotShowTheSecondFactor(test *testing.T) {
	api := newAccountAPI(test)
	api.protectAdmin(test)
	signInToken := api.beginSignIn(test)
	for range 5 {
		api.sendFrom("198.51.100.1", http.MethodPost, sessionPath, signInBody("somebody", "wrong"))
		api.sendWith("", signInToken, http.MethodPost, stepCodePath, recoveryCodeBody(wrongRecoveryCode))
	}
	for failureNumber := range 6 {
		knownResponse := api.sendFrom("198.51.100.2", http.MethodPost, sessionPath, signInBody("Admin", "wrong"))
		unknownResponse := api.sendFrom("198.51.100.2", http.MethodPost, sessionPath, signInBody("nobody", "wrong"))
		if knownResponse.Code != unknownResponse.Code || !reflect.DeepEqual(knownResponse.Header(), unknownResponse.Header()) ||
			knownResponse.Body.String() != unknownResponse.Body.String() {
			test.Errorf("attempt %d: a user with a second factor gets\n%v %s\nand nobody\n%v %s", failureNumber+1,
				knownResponse.Header(), knownResponse.Body, unknownResponse.Header(), unknownResponse.Body)
		}
		if failureNumber == 5 {
			checkWaitProblem(test, knownResponse, 60, "198.51.100.2")
		}
	}
}

// Decisions: what can't be a code is a 400 at its field, for each operation that takes
// one. It neither counts nor is audited, and nothing of it is in the answer.
func TestWhatCannotBeACodeIsAFieldProblem(test *testing.T) {
	api := newAccountAPI(test)
	user := api.protectAdmin(test)
	signInToken := api.beginSignIn(test)
	if response := api.sendWith(user.sessionToken, "", http.MethodPost, replacePath, recoveryCodeBody(user.recoveryCodes[0])); response.Code != http.StatusNoContent {
		test.Fatalf("replacing answers %d %s, want 204", response.Code, response.Body)
	}
	const codeDetail = "Must be 6 digits."
	const recoveryCodeDetail = "Must be 16 characters, with or without dashes: letters, and digits from 2 to 7."
	bodies := []struct {
		body            string
		want            []FieldError
		isForOneKindToo bool
	}{
		{codeBody("123 456"), []FieldError{{Pointer: "/code", Detail: codeDetail}}, true},
		{codeBody("9999999"), []FieldError{{Pointer: "/code", Detail: codeDetail}}, true},
		{`{"code": 123456}`, []FieldError{{Pointer: "/code", Detail: "Must be a string."}}, true},
		{`{"code": null}`, []FieldError{{Pointer: "/code", Detail: "Must be a string."}}, true},
		{`{}`, []FieldError{{Pointer: "/code", Detail: "Required."}}, true},
		{`{"code": "123456", "remember": true}`, []FieldError{{Pointer: "/remember", Detail: "Unknown field."}}, true},
		{recoveryCodeBody("ABCD-1111"), []FieldError{{Pointer: "/recoveryCode", Detail: recoveryCodeDetail}}, false},
		{`{"recoveryCode": ["AAAA"]}`, []FieldError{{Pointer: "/recoveryCode", Detail: "Must be a string."}}, false},
		{`{"code": "123456", "recoveryCode": "AAAA-AAAA-AAAA-AAAA"}`, []FieldError{{Pointer: "/code", Detail: "Give either this or a recovery code."}}, false},
	}
	auditedCount := len(api.records(test))
	// signInSetupCodePath is for another step, which counts only for what can be a code.
	for _, path := range []string{stepCodePath, replacePath, recoveryCodesPath, turnOffPath, firstCodePath, signInSetupCodePath} {
		for range 3 {
			for _, testCase := range bodies {
				if (path == firstCodePath || path == signInSetupCodePath) && !testCase.isForOneKindToo {
					continue
				}
				checkFieldErrors(test, api.sendWith(user.sessionToken, signInToken, http.MethodPost, path, testCase.body), testCase.want)
			}
		}
	}
	checkFieldErrors(test, api.sendWith(user.sessionToken, "", http.MethodPost, firstCodePath, recoveryCodeBody(wrongRecoveryCode)),
		[]FieldError{{Pointer: "/code", Detail: "Required."}, {Pointer: "/recoveryCode", Detail: "Unknown field."}})
	if records := api.records(test); len(records) != auditedCount {
		test.Errorf("audited %+v, want nothing", records[auditedCount:])
	}
	if response := api.sendWith("", signInToken, http.MethodPost, stepCodePath, api.currentCodeBody(test, user.key)); response.Code != http.StatusCreated {
		test.Errorf("the right code then answers %d %s, want 201", response.Code, response.Body)
	}
}

func (api *accountAPI) records(test *testing.T) []audit.Record {
	test.Helper()
	records, readError := api.auditLog.Read(context.Background(), 0, audit.MaxPageSize)
	if readError != nil {
		test.Fatal(readError)
	}
	return records
}

// AC-9, AC-11, AC-7: the account's operations from turning the second factor on to
// replacing it: the answers have what the pages need. Only the session that is setting
// an authenticator up sees its key, again after a reload.
func TestTheAccountsOperations(test *testing.T) {
	api := newAccountAPI(test)
	api.addViewer(test)
	sessionToken, otherToken := api.signInViewer(test), api.signInViewer(test)
	checkSecondFactor := func(want map[string]any) {
		test.Helper()
		if fields := jsonFields(test, api.sendWith(sessionToken, "", http.MethodGet, secondFactorPath, ""), http.StatusOK); !reflect.DeepEqual(fields, want) {
			test.Errorf("the second factor is %v, want %v", fields, want)
		}
	}
	checkSecondFactor(map[string]any{"isOn": false, "isRequired": false, "recoveryCodesLeft": float64(0)})
	for _, path := range []string{replacePath, recoveryCodesPath} {
		if detail := checkProblem(test, api.sendWith(sessionToken, "", http.MethodPost, path, codeBody("123456")), http.StatusConflict); detail != "Your second factor is off." {
			test.Errorf("%s without a second factor answers %q", path, detail)
		}
	}
	checkFieldErrors(test, api.sendWith(sessionToken, "", http.MethodPost, turnOnPath, passwordEntryBody("wrong")),
		[]FieldError{{Pointer: "/currentPassword", Detail: "This isn't the current password."}})
	checkFieldErrors(test, api.sendWith(sessionToken, "", http.MethodPost, turnOnPath, `{"password": "a"}`),
		[]FieldError{{Pointer: "/currentPassword", Detail: "Required."}, {Pointer: "/password", Detail: "Unknown field."}})
	if fields := jsonFields(test, api.sendWith(sessionToken, "", http.MethodGet, authenticatorSetupPath, ""), http.StatusOK); len(fields) != 0 {
		test.Errorf("before it starts the setup is %v, want none", fields)
	}
	if response := api.sendWith(sessionToken, "", http.MethodPost, turnOnPath, passwordEntryBody(accountstest.Password)); response.Code != http.StatusNoContent {
		test.Fatalf("turning it on answers %d %s, want 204", response.Code, response.Body)
	}

	setup := decodeResponse[CurrentAuthenticatorSetup](test, api.sendWith(sessionToken, "", http.MethodGet, authenticatorSetupPath, "")).Current
	reloaded := decodeResponse[CurrentAuthenticatorSetup](test, api.sendWith(sessionToken, "", http.MethodGet, authenticatorSetupPath, "")).Current
	if setup == nil || !reflect.DeepEqual(setup, reloaded) || !regexp.MustCompile("^[A-Z2-7]{32}$").MatchString(setup.Key) || setup.AccountName != "Vera" || setup.RemainingSeconds != 1800 {
		test.Fatalf("the setup is %+v, and %+v after a reload, want the same key, the username and half an hour", setup, reloaded)
	}
	rowForm := regexp.MustCompile(fmt.Sprintf("^[01]{%d}$", len(setup.QrCode)))
	if len(setup.QrCode) < 21 || slices.ContainsFunc(setup.QrCode, func(row string) bool { return !rowForm.MatchString(row) }) {
		test.Errorf("the QR code is %q, want a square of ones and zeros", setup.QrCode)
	}
	if fields := jsonFields(test, api.sendWith(otherToken, "", http.MethodGet, authenticatorSetupPath, ""), http.StatusOK); len(fields) != 0 {
		test.Error("another session of the user sees the setup")
	}
	checkProblem(test, api.sendWith(otherToken, "", http.MethodPost, firstCodePath, api.currentCodeBody(test, setup.Key)), http.StatusConflict)
	checkFieldErrors(test, api.sendWith(sessionToken, "", http.MethodPost, firstCodePath, codeBody(accountstest.WrongAuthenticatorCode(test, setup.Key, api.current))), []FieldError{{Pointer: "/code", Detail: wrongCodeDetail}})
	recoveryCodes := shownRecoveryCodes(test, api.sendWith(sessionToken, "", http.MethodPost, firstCodePath, api.currentCodeBody(test, setup.Key)))
	checkSecondFactor(map[string]any{"isOn": true, "isRequired": false, "recoveryCodesLeft": float64(10)})
	checkProblem(test, api.sendWith(otherToken, "", http.MethodGet, sessionPath, ""), http.StatusUnauthorized)
	if detail := checkProblem(test, api.sendWith(sessionToken, "", http.MethodPost, turnOnPath, passwordEntryBody(accountstest.Password)), http.StatusConflict); detail != "Your second factor is on already." {
		test.Errorf("turning it on again answers %q", detail)
	}

	if response := api.sendWith(sessionToken, "", http.MethodPost, replacePath, recoveryCodeBody(recoveryCodes[0])); response.Code != http.StatusNoContent {
		test.Fatalf("replacing answers %d %s, want 204", response.Code, response.Body)
	}
	replacement := decodeResponse[CurrentAuthenticatorSetup](test, api.sendWith(sessionToken, "", http.MethodGet, authenticatorSetupPath, "")).Current
	if replacement == nil || replacement.AccountName != "Vera 2026-12-22" || replacement.Key == setup.Key {
		test.Fatalf("the replacement is %+v, want a new key and the date in the name", replacement)
	}
	confirmation := api.sendWith(sessionToken, "", http.MethodPost, firstCodePath, api.currentCodeBody(test, replacement.Key))
	if body := strings.TrimSpace(confirmation.Body.String()); confirmation.Code != http.StatusOK || body != `{"recoveryCodes":[]}` {
		test.Errorf("confirming the replacement answers %d %s, want an empty list of recovery codes", confirmation.Code, body)
	}
	checkSecondFactor(map[string]any{"isOn": true, "isRequired": false, "recoveryCodesLeft": float64(9)})
	shownRecoveryCodes(test, api.sendWith(sessionToken, "", http.MethodPost, recoveryCodesPath, recoveryCodeBody(recoveryCodes[1])))
	checkSecondFactor(map[string]any{"isOn": true, "isRequired": false, "recoveryCodesLeft": float64(10)})
	checkFieldErrors(test, api.sendWith(sessionToken, "", http.MethodPost, replacePath, recoveryCodeBody(recoveryCodes[2])),
		[]FieldError{{Pointer: "/recoveryCode", Detail: wrongRecoveryCodeDetail}})
}

// Decisions: after Cancel the setup is gone, also for a tab that still shows it, whose
// first code is refused as if the setup had run out.
func TestCancellingTheSetupOfAnAuthenticator(test *testing.T) {
	api := newAccountAPI(test)
	user := api.protectAdmin(test)
	send := func(method, path, body string) *httptest.ResponseRecorder {
		return api.sendWith(user.sessionToken, "", method, path, body)
	}
	if response := send(http.MethodPost, replacePath, recoveryCodeBody(user.recoveryCodes[0])); response.Code != http.StatusNoContent {
		test.Fatalf("replacing answers %d %s, want 204", response.Code, response.Body)
	}
	key := shownKey(test, send(http.MethodGet, authenticatorSetupPath, ""))
	for _, situation := range []string{"with a setup", "without one"} {
		if response := send(http.MethodDelete, authenticatorSetupPath, ""); response.Code != http.StatusNoContent {
			test.Errorf("cancelling %s answers %d %s, want 204", situation, response.Code, response.Body)
		}
	}
	if fields := jsonFields(test, send(http.MethodGet, authenticatorSetupPath, ""), http.StatusOK); len(fields) != 0 {
		test.Error("the setup is still there")
	}
	detail := checkProblem(test, send(http.MethodPost, firstCodePath, api.currentCodeBody(test, key)), http.StatusConflict)
	if detail != "No authenticator is being set up, or the time for it is over. Start again." {
		test.Errorf("the first code then answers %q", detail)
	}
}

// AC-9: an Admin or Operator can't turn the second factor off, with a right code either,
// and a Viewer can.
func TestOnlyAViewerTurnsTheSecondFactorOff(test *testing.T) {
	for role, wantStatus := range map[accounts.Role]int{accounts.RoleViewer: 204, accounts.RoleOperator: 403, accounts.RoleAdmin: 403} {
		api := newAccountAPI(test)
		user := api.protectAdmin(test)
		if _, updateError := api.mainDatabase.ExecContext(context.Background(), "UPDATE users SET role = ?", role); updateError != nil {
			test.Fatal(updateError)
		}
		response := api.sendWith(user.sessionToken, "", http.MethodPost, turnOffPath, api.currentCodeBody(test, user.key))
		if response.Code != wantStatus {
			test.Errorf("turning it off as %s answers %d %s, want %d", role, response.Code, response.Body, wantStatus)
		}
		fields := jsonFields(test, api.sendWith(user.sessionToken, "", http.MethodGet, secondFactorPath, ""), http.StatusOK)
		if isOn := wantStatus == http.StatusForbidden; fields["isOn"] != isOn || fields["isRequired"] != isOn {
			test.Errorf("afterwards the second factor of %s is %v, want it on and required: %v", role, fields, isOn)
		}
		if wantStatus == http.StatusForbidden && checkProblem(test, response, wantStatus) != "Your role needs a second factor, so you can only replace it." {
			test.Errorf("the refusal is %s", response.Body)
		}
	}
}

// Another site can't use an unfinished sign-in or change a second factor.
func TestSecondFactorOperationsRefuseOtherOrigins(test *testing.T) {
	api := newAccountAPI(test)
	user := api.protectAdmin(test)
	signInToken := api.beginSignIn(test)
	for route, permission := range routePermissions {
		method, path, _ := strings.Cut(route, " ")
		if method == http.MethodGet || permission != signInStepAccess && !strings.HasPrefix(path, secondFactorPath) {
			continue
		}
		request := newRequestWithoutSession(method, path, strings.NewReader(recoveryCodeBody(user.recoveryCodes[0])))
		request.Header.Set("Content-Type", "application/json")
		setSessionToken(request, user.sessionToken)
		addCookie(request, signInCookieName, signInToken)
		request.Header.Set("Sec-Fetch-Site", "cross-site")
		response := httptest.NewRecorder()
		api.handler.ServeHTTP(response, request)
		checkProblem(test, response, http.StatusForbidden)
	}
	if response := api.sendWith("", signInToken, http.MethodPost, stepCodePath, recoveryCodeBody(user.recoveryCodes[0])); response.Code != http.StatusCreated {
		test.Errorf("the recovery code then answers %d %s, want 201", response.Code, response.Body)
	}
}
