package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"elohim/internal/hub/accounts"
)

// The names that the bodies of the operations here may hold.
const (
	setupTokenField      = "token"
	usernameField        = "username"
	passwordField        = "password"
	currentPasswordField = "currentPassword"
	newPasswordField     = "newPassword"
)

// wrongCurrentPasswordDetail is what is said at currentPasswordField.
const wrongCurrentPasswordDetail = "This isn't the current password."

// hashingRetrySeconds is what a client is told to wait when the hub hashes as
// many passwords as it may. Even a small machine works off the whole queue in
// about that time.
const hashingRetrySeconds = 5

// GetSetup says whether the hub still needs its first user. Anyone may ask: the
// UI has to know which page to show before anybody is signed in.
func (operations operations) GetSetup(ctx context.Context, _ GetSetupRequestObject) (GetSetupResponseObject, error) {
	isNeeded, readError := operations.accounts.IsSetupNeeded(ctx)
	if readError != nil {
		return nil, readError
	}
	return GetSetup200JSONResponse{IsNeeded: isNeeded}, nil
}

// CompleteSetup answers 200 with the step that the first user's sign-in is at, for
// which it sets a cookie, once they are created. What is wrong with the username or the
// password is said only to someone who has the setup token.
func (operations operations) CompleteSetup(ctx context.Context, request CompleteSetupRequestObject) (CompleteSetupResponseObject, error) {
	setup, problem := decodeSetup(*request.Body)
	if problem != nil {
		return CompleteSetup400ApplicationProblemPlusJSONResponse{ProblemApplicationProblemPlusJSONResponse(*problem)}, nil
	}
	unfinished, setupError := operations.accounts.CompleteSetup(ctx, setup, sourceIP(ctx))
	if invalid, isInvalid := errors.AsType[*accounts.InvalidInputError](setupError); isInvalid {
		return CompleteSetup400ApplicationProblemPlusJSONResponse{
			ProblemApplicationProblemPlusJSONResponse(newFieldsProblem(accountFieldErrors(invalid))),
		}, nil
	}
	if waitError, isWait := errors.AsType[*accounts.WaitError](setupError); isWait {
		return CompleteSetup429ApplicationProblemPlusJSONResponse{newWaitResponse(waitError, "")}, nil
	}
	switch {
	case errors.Is(setupError, accounts.ErrWrongSetupToken):
		tokenError := FieldError{
			Pointer: "/" + setupTokenField,
			Detail:  "This setup token is wrong or has expired. Restarting the hub writes a new one to its log.",
		}
		return CompleteSetup400ApplicationProblemPlusJSONResponse{
			ProblemApplicationProblemPlusJSONResponse(newFieldsProblem([]FieldError{tokenError})),
		}, nil
	case errors.Is(setupError, accounts.ErrAlreadySetUp):
		return CompleteSetup409ApplicationProblemPlusJSONResponse(newProblem(http.StatusConflict, "This hub is set up already.")), nil
	case errors.Is(setupError, accounts.ErrHashingBusy):
		return CompleteSetup503ApplicationProblemPlusJSONResponse{newHashingBusyResponse()}, nil
	case setupError != nil:
		return nil, setupError
	}
	step, stepError := operations.signInStep(ctx, unfinished.UnfinishedSignIn)
	if stepError != nil {
		return nil, stepError
	}
	return CompleteSetup200JSONResponse{Body: step, Headers: CompleteSetup200ResponseHeaders{SetCookie: signInCookie(unfinished.Token)}}, nil
}

// GetSignedInUser answers with the user of the request's session.
func (operations) GetSignedInUser(ctx context.Context, _ GetSignedInUserRequestObject) (GetSignedInUserResponseObject, error) {
	session, _ := requestSession(ctx) // the route needs one, as do those of the operations below
	return GetSignedInUser200JSONResponse(signedInUser(session.User)), nil
}

// SignIn answers 201 with the user, whom the cookie it sets signs in, or 200 with the
// step that is still missing, for which it sets another cookie. Wrong credentials are
// a 400, without saying which of the two was wrong.
func (operations operations) SignIn(ctx context.Context, request SignInRequestObject) (SignInResponseObject, error) {
	texts, problem := decodeTexts(*request.Body, usernameField, passwordField)
	if problem != nil {
		return SignIn400ApplicationProblemPlusJSONResponse{ProblemApplicationProblemPlusJSONResponse(*problem)}, nil
	}
	// Without a session its ID is "".
	replacedSession, _ := requestSession(ctx)
	callerAddress := sourceIP(ctx)
	result, signInError := operations.accounts.SignIn(ctx, accounts.Credentials{Username: texts[usernameField], Password: texts[passwordField]},
		accounts.Replaced{SessionID: replacedSession.ID, SignInToken: signInToken(ctx)}, callerAddress)
	if waitError, isWait := errors.AsType[*accounts.WaitError](signInError); isWait {
		return SignIn429ApplicationProblemPlusJSONResponse{newWaitResponse(waitError, callerAddress)}, nil
	}
	switch {
	case errors.Is(signInError, accounts.ErrWrongPassword):
		return SignIn400ApplicationProblemPlusJSONResponse{
			ProblemApplicationProblemPlusJSONResponse(newProblem(http.StatusBadRequest, "The username or the password is wrong.")),
		}, nil
	case errors.Is(signInError, accounts.ErrHashingBusy):
		return SignIn503ApplicationProblemPlusJSONResponse{newHashingBusyResponse()}, nil
	case signInError != nil:
		return nil, signInError
	}
	if unfinished := result.UnfinishedSignIn; unfinished != nil {
		step, stepError := operations.signInStep(ctx, unfinished.UnfinishedSignIn)
		if stepError != nil {
			return nil, stepError
		}
		return SignIn200JSONResponse{Body: step, Headers: SignIn200ResponseHeaders{SetCookie: signInCookie(unfinished.Token)}}, nil
	}
	return SignIn201JSONResponse{
		Body:    signedInUser(result.Session.User),
		Headers: SignIn201ResponseHeaders{SetCookie: sessionCookie(result.Token)},
	}, nil
}

// SignOut ends the request's session and answers 204, which deletes the cookie.
func (operations operations) SignOut(ctx context.Context, _ SignOutRequestObject) (SignOutResponseObject, error) {
	session, _ := requestSession(ctx)
	if signOutError := operations.accounts.SignOut(ctx, session, sourceIP(ctx)); signOutError != nil {
		return nil, signOutError
	}
	return SignOut204Response{Headers: SignOut204ResponseHeaders{SetCookie: deletedSessionCookie()}}, nil
}

// ChangePassword answers 204 once the user of the request's session has the new
// password. A wrong current one is a 400 at its field, never a 401, which would
// mean that the session is over.
func (operations operations) ChangePassword(ctx context.Context, request ChangePasswordRequestObject) (ChangePasswordResponseObject, error) {
	session, _ := requestSession(ctx)
	texts, problem := decodeTexts(*request.Body, currentPasswordField, newPasswordField)
	if problem != nil {
		return ChangePassword400ApplicationProblemPlusJSONResponse{ProblemApplicationProblemPlusJSONResponse(*problem)}, nil
	}
	changeError := operations.accounts.ChangePassword(ctx, session,
		accounts.PasswordChange{CurrentPassword: texts[currentPasswordField], NewPassword: texts[newPasswordField]}, sourceIP(ctx))
	if waitError, isWait := errors.AsType[*accounts.WaitError](changeError); isWait {
		return ChangePassword429ApplicationProblemPlusJSONResponse{newWaitResponse(waitError, "")}, nil
	}
	if invalid, isInvalid := errors.AsType[*accounts.InvalidInputError](changeError); isInvalid {
		return refusePasswordChange(newPasswordField, invalid.PasswordDetail), nil
	}
	switch {
	case errors.Is(changeError, accounts.ErrWrongPassword):
		return refusePasswordChange(currentPasswordField, wrongCurrentPasswordDetail), nil
	case errors.Is(changeError, accounts.ErrNoSession): // since the check of the route
		return ChangePassword401ApplicationProblemPlusJSONResponse{newNotSignedInResponse()}, nil
	case errors.Is(changeError, accounts.ErrHashingBusy):
		return ChangePassword503ApplicationProblemPlusJSONResponse{newHashingBusyResponse()}, nil
	case changeError != nil:
		return nil, changeError
	}
	return ChangePassword204Response{}, nil
}

// refusePasswordChange returns the 400 for a change of a password with one wrong
// field.
func refusePasswordChange(fieldName, detail string) ChangePasswordResponseObject {
	return ChangePassword400ApplicationProblemPlusJSONResponse{newFieldResponse(fieldName, detail)}
}

// newWaitResponse returns the 429 for an attempt that came during a wait.
// callerAddress is the address to name in it, or "" for none.
func newWaitResponse(waitError *accounts.WaitError, callerAddress string) TooManyFailuresApplicationProblemPlusJSONResponse {
	seconds := waitError.Seconds()
	problem := WaitProblem{
		Type: UrnElohimProblemTooManyFailures, Title: http.StatusText(http.StatusTooManyRequests), Status: http.StatusTooManyRequests,
		Detail: fmt.Sprintf("Too many attempts failed. Try again in %d seconds.", seconds), RetryAfterSeconds: seconds,
	}
	if waitError.IsForCodes {
		// Whoever types codes has got past the password.
		problem.Detail += " If they weren't yours, somebody else may know your password."
		problem.IsForCodes = &waitError.IsForCodes
	}
	if callerAddress != "" {
		problem.Address = &callerAddress
	}
	return TooManyFailuresApplicationProblemPlusJSONResponse{Body: problem, Headers: TooManyFailuresResponseHeaders{RetryAfter: seconds}}
}

func signedInUser(user accounts.User) SignedInUser {
	permissions := rolePermissions[user.Role]
	if permissions == nil {
		permissions = []Permission{} // a role that the hub doesn't know; nil would be null in the answer
	}
	return SignedInUser{Id: user.ID, Username: user.Username, Role: Role(user.Role), Permissions: permissions}
}

// newHashingBusyResponse returns the 503 for a password that the hub had no
// place to hash (accounts.ErrHashingBusy).
func newHashingBusyResponse() HashingBusyApplicationProblemPlusJSONResponse {
	return HashingBusyApplicationProblemPlusJSONResponse{
		Body:    newProblem(http.StatusServiceUnavailable, "The hub is checking as many passwords as it can. Try again in a few seconds."),
		Headers: HashingBusyResponseHeaders{RetryAfter: hashingRetrySeconds},
	}
}

// accountFieldErrors returns the entries of a 400 problem for a new username
// and password.
func accountFieldErrors(invalid *accounts.InvalidInputError) []FieldError {
	var fieldErrors []FieldError
	if invalid.UsernameDetail != "" {
		fieldErrors = append(fieldErrors, FieldError{Pointer: "/" + usernameField, Detail: invalid.UsernameDetail})
	}
	if invalid.PasswordDetail != "" {
		fieldErrors = append(fieldErrors, FieldError{Pointer: "/" + passwordField, Detail: invalid.PasswordDetail})
	}
	return fieldErrors
}

// decodeSetup reads the body of a setup. What it refuses says nothing about
// whether the token is right.
func decodeSetup(body json.RawMessage) (accounts.Setup, *Problem) {
	texts, problem := decodeTexts(body, setupTokenField, usernameField, passwordField)
	if problem != nil {
		return accounts.Setup{}, problem
	}
	return accounts.Setup{Token: texts[setupTokenField], Username: texts[usernameField], Password: texts[passwordField]}, nil
}

// decodeTexts reads a body that has exactly these fields, each of them a string,
// as strictly as decodeRegistration does a registration.
func decodeTexts(body json.RawMessage, fieldNames ...string) (map[string]string, *Problem) {
	fields, problem := decodeObject(body)
	if problem != nil {
		return nil, problem
	}
	texts := make(map[string]string, len(fieldNames))
	knownFields := make(map[string]struct{}, len(fieldNames))
	var fieldErrors []FieldError
	for _, fieldName := range fieldNames {
		texts[fieldName], fieldErrors = requiredText(fields, fieldName, fieldErrors)
		knownFields[fieldName] = struct{}{}
	}
	fieldErrors = refuseUnknownFields(fields, knownFields, fieldErrors)
	if len(fieldErrors) > 0 {
		fieldsProblem := newFieldsProblem(fieldErrors)
		return nil, &fieldsProblem
	}
	return texts, nil
}
