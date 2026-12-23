package httpserver

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/accounts/accountstest"
)

// Tests for spec m2/second-factor; AC numbers refer to it.

func newPasswordBody(newPassword string) string {
	return fmt.Sprintf(`{"newPassword": %q}`, newPassword)
}

// resetPassword resets the user's password as the command does, and returns the temporary
// one.
func (api *accountAPI) resetPassword(test *testing.T, username string) string {
	test.Helper()
	reset, resetError := api.accountStore.ResetPassword(context.Background(), username)
	if resetError != nil {
		test.Fatal(resetError)
	}
	return reset.TemporaryPassword
}

// beginWithTemporaryPassword resets the admin's password, gives the temporary one, and
// returns the token of the unfinished sign-in that this begins.
func (api *accountAPI) beginWithTemporaryPassword(test *testing.T) string {
	test.Helper()
	response := api.sendWith("", "", http.MethodPost, sessionPath, signInBody("Admin", api.resetPassword(test, "Admin")))
	if response.Code != http.StatusOK {
		test.Fatalf("the temporary password answers %d %s, want 200", response.Code, response.Body)
	}
	return cookieValue(test, response, signInCookieName)
}

// AC-13, AC-11: after a temporary password come the code, with the next step and no
// session's cookie in its answer, and the new password, whose answer has the session's
// cookie and the kind of the code from before. Each step says that the password is a
// temporary one, and how long there is time.
func TestChoosingANewPasswordWhileSigningIn(test *testing.T) {
	api := newAccountAPI(test)
	user := api.protectAdmin(test)
	temporaryPassword := api.resetPassword(test, "admin")
	checkProblem(test, api.sendWith(user.sessionToken, "", http.MethodGet, sessionPath, ""), http.StatusUnauthorized)
	passwordResponse := api.sendWith("", "", http.MethodPost, sessionPath, signInBody("admin", temporaryPassword))
	wantStep := map[string]any{"step": "code", "username": "Admin", "remainingSeconds": float64(300), "passwordKind": "temporary"}
	if step := jsonFields(test, passwordResponse, http.StatusOK); !reflect.DeepEqual(step, wantStep) {
		test.Errorf("the temporary password answers %v, want %v", step, wantStep)
	}
	signInToken := cookieValue(test, passwordResponse, signInCookieName)
	codeResponse := api.sendWith("", signInToken, http.MethodPost, stepCodePath, recoveryCodeBody(user.recoveryCodes[0]))
	wantStep["step"], wantStep["remainingSeconds"] = "newPassword", float64(1800)
	if step := jsonFields(test, codeResponse, http.StatusOK); !reflect.DeepEqual(step, wantStep) || len(codeResponse.Result().Cookies()) != 0 {
		test.Errorf("the code answers %v with the headers %v, want %v and no cookie", step, codeResponse.Header(), wantStep)
	}
	api.current = api.current.Add(10 * time.Minute)
	wantStep["remainingSeconds"] = float64(1200)
	if fields := jsonFields(test, api.sendWith("", signInToken, http.MethodGet, stepPath, ""), http.StatusOK); !reflect.DeepEqual(fields, map[string]any{"current": wantStep}) {
		test.Errorf("ten minutes later the step is %v, want %v", fields, wantStep)
	}

	for body, want := range map[string][]FieldError{
		newPasswordBody("too short"):       {{Pointer: "/newPassword", Detail: "Must be at least 15 characters."}},
		newPasswordBody(temporaryPassword): {{Pointer: "/newPassword", Detail: "Must be different from the temporary password."}},
		`{}`:                               {{Pointer: "/newPassword", Detail: "Required."}},
		`{"newPassword": 1}`:               {{Pointer: "/newPassword", Detail: "Must be a string."}},
		`{"newPassword": "another long password", "extra": 1}`: {{Pointer: "/extra", Detail: "Unknown field."}},
	} {
		response := api.sendWith("", signInToken, http.MethodPost, stepChangePath, body)
		checkFieldErrors(test, response, want)
		if strings.Contains(response.Body.String(), temporaryPassword) {
			test.Error("the answer holds the temporary password")
		}
	}

	response := api.sendWith("", signInToken, http.MethodPost, stepChangePath, newPasswordBody("another long password"))
	fields, sessionToken := jsonFields(test, response, http.StatusCreated), cookieValue(test, response, sessionCookieName)
	signedIn := jsonFields(test, api.sendWith(sessionToken, "", http.MethodGet, sessionPath, ""), http.StatusOK)
	signedIn["usedCode"], signedIn["recoveryCodesLeft"] = "recoveryCode", float64(9)
	if !reflect.DeepEqual(fields, signedIn) || signedIn["username"] != "Admin" {
		test.Errorf("the new password answers %v, want %v", fields, signedIn)
	}
	checkProblem(test, api.sendWith("", signInToken, http.MethodPost, stepChangePath, newPasswordBody("a third long password")), http.StatusUnauthorized)
}

// AC-13, AC-6: without a second factor a Viewer's new password begins the session, whose
// answer has no kind of code, and an Admin's leads on to the setup.
func TestWhatFollowsANewPassword(test *testing.T) {
	api := newAccountAPI(test)
	api.addViewer(test)
	passwordResponse := api.sendWith("", "", http.MethodPost, sessionPath, signInBody("Vera", api.resetPassword(test, "Vera")))
	viewerToken := cookieValue(test, passwordResponse, signInCookieName)
	fields := jsonFields(test, api.sendWith("", viewerToken, http.MethodPost, stepChangePath, newPasswordBody("another long password")), http.StatusCreated)
	if usedCode, isUsed := fields["usedCode"]; isUsed || fields["recoveryCodesLeft"] != float64(0) || fields["username"] != "Vera" {
		test.Errorf("a Viewer's new password answers %v with the code %v, want the user without a code", fields, usedCode)
	}

	api = newAccountAPI(test)
	api.completeSetup(test)
	adminToken := api.beginWithTemporaryPassword(test)
	step := jsonFields(test, api.sendWith("", adminToken, http.MethodPost, stepChangePath, newPasswordBody("another long password")), http.StatusOK)
	if want := (map[string]any{"step": "setup", "username": "Admin", "remainingSeconds": float64(1800), "passwordKind": "new"}); !reflect.DeepEqual(step, want) {
		test.Errorf("an Admin's new password answers %v, want %v", step, want)
	}
	if key := decodeResponse[AuthenticatorSetup](test, api.sendWith("", adminToken, http.MethodGet, signInSetupPath, "")).Key; key == "" {
		test.Error("the setup after the new password has no key")
	}
}

// AC-13: the answer to a temporary password that has run out is, to the byte, the one to
// any wrong password.
func TestATemporaryPasswordThatHasRunOutLooksWrong(test *testing.T) {
	api := newAccountAPI(test)
	api.addViewer(test)
	temporaryPassword := api.resetPassword(test, "Vera")
	api.current = api.current.Add(time.Hour)
	ranOutResponse := api.sendWith("", "", http.MethodPost, sessionPath, signInBody("Vera", temporaryPassword))
	wrongResponse := api.sendWith("", "", http.MethodPost, sessionPath, signInBody("Vera", "wrong"))
	if ranOutResponse.Code != http.StatusBadRequest || ranOutResponse.Body.String() != wrongResponse.Body.String() || !reflect.DeepEqual(ranOutResponse.Header(), wrongResponse.Header()) {
		test.Errorf("a temporary password after its hour answers %d %v %s, want the answer to a wrong one, %d %v %s",
			ranOutResponse.Code, ranOutResponse.Header(), ranOutResponse.Body, wrongResponse.Code, wrongResponse.Header(), wrongResponse.Body)
	}
}

// interruptingBody is a request's body that calls interrupt before it's read, which the
// hub does once it has found the session or the sign-in of the request.
type interruptingBody struct {
	io.Reader
	interrupt func()
}

func (body *interruptingBody) Read(buffer []byte) (int, error) {
	if body.interrupt != nil {
		body.interrupt()
		body.interrupt = nil
	}
	return body.Reader.Read(buffer)
}

// AC-3, AC-12: a reset that comes while a request is under way ends it with a 401, and
// the password that it brought isn't stored.
func TestAResetEndsARequestUnderWay(test *testing.T) {
	for name, testCase := range map[string]struct{ method, path, body string }{
		"a change on the account page":    {http.MethodPut, accountChangePath, passwordChangeBody(accountstest.Password, "another long password")},
		"a new password while signing in": {http.MethodPost, stepChangePath, newPasswordBody("another long password")},
	} {
		test.Run(name, func(test *testing.T) {
			api := newAccountAPI(test)
			api.addViewer(test)
			var temporaryPassword string
			validPassword := accountstest.Password
			body := &interruptingBody{Reader: strings.NewReader(testCase.body), interrupt: func() {
				if _, resetError := api.accountStore.ResetSecondFactor(context.Background(), "Vera"); resetError != nil {
					test.Error(resetError)
				}
			}}
			request := newRequestWithoutSession(testCase.method, testCase.path, body)
			request.Header.Set("Content-Type", "application/json")
			if testCase.path == accountChangePath {
				setSessionToken(request, api.signInViewer(test))
			} else {
				temporaryPassword = api.resetPassword(test, "Vera")
				validPassword = temporaryPassword
				addCookie(request, signInCookieName, cookieValue(test, api.sendWith("", "", http.MethodPost, sessionPath, signInBody("Vera", temporaryPassword)), signInCookieName))
			}
			response := httptest.NewRecorder()
			api.handler.ServeHTTP(response, request)
			checkProblem(test, response, http.StatusUnauthorized)
			if signInResponse := api.sendWith("", "", http.MethodPost, sessionPath, signInBody("Vera", validPassword)); signInResponse.Code >= 300 {
				test.Errorf("the password from before answers %d %s, want it to be right", signInResponse.Code, signInResponse.Body)
			}
		})
	}
}

// Decisions: when the hashing queue is full, a new password is a 503 with when to try
// again, and leaves the sign-in at its step.
func TestANewPasswordFindsTheQueueFull(test *testing.T) {
	api := newAccountAPI(test)
	api.addViewer(test)
	signInToken := cookieValue(test, api.sendWith("", "", http.MethodPost, sessionPath, signInBody("Vera", api.resetPassword(test, "Vera"))), signInCookieName)
	release := api.fillHashingQueue(test)
	response := api.sendWith("", signInToken, http.MethodPost, stepChangePath, newPasswordBody("another long password"))
	checkProblem(test, response, http.StatusServiceUnavailable)
	if retryAfter := response.Header().Get("Retry-After"); retryAfter != "5" {
		test.Errorf("Retry-After %q, want 5", retryAfter)
	}
	release()
	if response := api.sendWith("", signInToken, http.MethodPost, stepChangePath, newPasswordBody("another long password")); response.Code != http.StatusCreated {
		test.Errorf("the new password then answers %d %s, want 201", response.Code, response.Body)
	}
}
