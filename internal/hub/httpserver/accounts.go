package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"elohim/internal/hub/accounts"
)

// The names that the body of a setup may hold.
const (
	setupTokenField = "token"
	usernameField   = "username"
	passwordField   = "password"
)

var setupFields = map[string]struct{}{setupTokenField: {}, usernameField: {}, passwordField: {}}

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

// CompleteSetup answers 201 with the first user, whom the cookie it sets signs
// in. What is wrong with the username or the password is said only to someone
// who has the setup token.
func (operations operations) CompleteSetup(ctx context.Context, request CompleteSetupRequestObject) (CompleteSetupResponseObject, error) {
	setup, problem := decodeSetup(*request.Body)
	if problem != nil {
		return CompleteSetup400ApplicationProblemPlusJSONResponse{ProblemApplicationProblemPlusJSONResponse(*problem)}, nil
	}
	signIn, setupError := operations.accounts.CompleteSetup(ctx, setup, sourceIP(ctx))
	if invalid, isInvalid := errors.AsType[*accounts.InvalidInputError](setupError); isInvalid {
		return CompleteSetup400ApplicationProblemPlusJSONResponse{
			ProblemApplicationProblemPlusJSONResponse(newFieldsProblem(accountFieldErrors(invalid))),
		}, nil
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
	return CompleteSetup201JSONResponse{
		Body:    signedInUser(signIn.Session.User),
		Headers: CompleteSetup201ResponseHeaders{SetCookie: sessionCookie(signIn.Token)},
	}, nil
}

// GetSignedInUser answers with the user of the request's session, or 401 if it
// has none, or one that has ended.
func (operations) GetSignedInUser(ctx context.Context, _ GetSignedInUserRequestObject) (GetSignedInUserResponseObject, error) {
	session, isSignedIn := requestSession(ctx)
	if !isSignedIn {
		return GetSignedInUser401ApplicationProblemPlusJSONResponse{
			ProblemApplicationProblemPlusJSONResponse(newProblem(http.StatusUnauthorized, "Nobody is signed in, or the session has ended.")),
		}, nil
	}
	return GetSignedInUser200JSONResponse(signedInUser(session.User)), nil
}

func signedInUser(user accounts.User) SignedInUser {
	return SignedInUser{Id: user.ID, Username: user.Username, Role: Role(user.Role)}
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

// decodeSetup reads the body of a setup as strictly as decodeRegistration does
// a registration. What it refuses says nothing about whether the token is right.
func decodeSetup(body json.RawMessage) (accounts.Setup, *Problem) {
	fields, problem := decodeObject(body)
	if problem != nil {
		return accounts.Setup{}, problem
	}
	var setup accounts.Setup
	var fieldErrors []FieldError
	setup.Token, fieldErrors = requiredText(fields, setupTokenField, fieldErrors)
	setup.Username, fieldErrors = requiredText(fields, usernameField, fieldErrors)
	setup.Password, fieldErrors = requiredText(fields, passwordField, fieldErrors)
	fieldErrors = refuseUnknownFields(fields, setupFields, fieldErrors)
	if len(fieldErrors) > 0 {
		fieldsProblem := newFieldsProblem(fieldErrors)
		return accounts.Setup{}, &fieldsProblem
	}
	return setup, nil
}
