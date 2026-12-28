package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"elohim/internal/hub/accounts"
	"elohim/internal/hub/restore"
)

// The names that the body of an operation that takes a code may hold: one of them.
const (
	codeField         = "code"
	recoveryCodeField = "recoveryCode"
)

// codeFields has the field for each kind of code.
var codeFields = map[accounts.CodeKind]string{
	accounts.CodeFromAuthenticator: codeField,
	accounts.CodeFromRecovery:      recoveryCodeField,
}

// GetSignInStep says which step the request's unfinished sign-in is at, and to which time the
// hub's data was restored. Anyone may ask: without an unfinished sign-in, there is just no step
// in the answer. The name of the backup isn't in it either, since that has the hub's version.
func (operations operations) GetSignInStep(ctx context.Context, _ GetSignInStepRequestObject) (GetSignInStepResponseObject, error) {
	var answer GetSignInStep200JSONResponse
	restored, readError := operations.backups.LastRestore(ctx)
	if readError != nil {
		return nil, readError
	}
	if restored != nil {
		answer.Restored = &RestoredTime{DataFrom: restored.CreatedAt, IsReplacedData: restored.BackupName == restore.ReplacedDataName}
	}
	signIn, lookupError := operations.accounts.UnfinishedSignIn(ctx, signInToken(ctx))
	if errors.Is(lookupError, accounts.ErrNoUnfinishedSignIn) {
		return answer, nil
	}
	if lookupError != nil {
		return nil, lookupError
	}
	step, stepError := operations.signInStep(ctx, signIn)
	if stepError != nil {
		return nil, stepError
	}
	answer.Current = &step
	return answer, nil
}

// signInStep returns the step that the sign-in is at, with the wait that the caller
// would run into there.
func (operations operations) signInStep(ctx context.Context, signIn accounts.UnfinishedSignIn) (SignInStep, error) {
	callerAddress := sourceIP(ctx)
	step, stepError := operations.accounts.Step(ctx, signIn, callerAddress)
	if stepError != nil {
		return SignInStep{}, stepError
	}
	answer := SignInStep{Step: SignInStepStep(step.Name), Username: step.User.Username, RemainingSeconds: wholeSecondsLeft(step.Remaining)}
	if step.PasswordKind != "" {
		passwordKind := SignInStepPasswordKind(step.PasswordKind)
		answer.PasswordKind = &passwordKind
	}
	if step.Wait.Remaining > 0 {
		answer.Wait = &StepWait{RetryAfterSeconds: step.Wait.Seconds(), IsForCodes: step.Wait.IsForCodes}
		if callerAddress != "" {
			answer.Wait.Address = &callerAddress
		}
	}
	return answer, nil
}

// wholeSecondsLeft returns how much time there still is in seconds, rounded down, so
// that nobody counts on time that is over.
func wholeSecondsLeft(remaining time.Duration) int { return int(remaining / time.Second) }

// StartSignInOver answers 204 once the request's unfinished sign-in has ended.
func (operations operations) StartSignInOver(ctx context.Context, _ StartSignInOverRequestObject) (StartSignInOverResponseObject, error) {
	if endError := operations.accounts.StartOver(ctx, requestSignIn(ctx)); endError != nil {
		return nil, endError
	}
	return StartSignInOver204Response{}, nil
}

// EnterSignInCode answers 200 with the next step if one follows, and otherwise 201 with
// the user, whom the cookie it sets signs in.
func (operations operations) EnterSignInCode(ctx context.Context, request EnterSignInCodeRequestObject) (EnterSignInCodeResponseObject, error) {
	code, problem := decodeCode(*request.Body)
	if problem != nil {
		return EnterSignInCode400ApplicationProblemPlusJSONResponse{ProblemApplicationProblemPlusJSONResponse(*problem)}, nil
	}
	replacedSession, _ := requestSession(ctx) // without a session its ID is ""
	callerAddress := sourceIP(ctx)
	result, signInError := operations.accounts.EnterCode(ctx, requestSignIn(ctx), code, replacedSession.ID, callerAddress)
	if waitError, isWait := errors.AsType[*accounts.WaitError](signInError); isWait {
		return EnterSignInCode429ApplicationProblemPlusJSONResponse{newWaitResponse(waitError, callerAddress)}, nil
	}
	switch {
	case errors.Is(signInError, accounts.ErrWrongCode):
		return EnterSignInCode400ApplicationProblemPlusJSONResponse{newWrongCodeResponse(code)}, nil
	case errors.Is(signInError, accounts.ErrNoUnfinishedSignIn): // since the check of the route
		return EnterSignInCode401ApplicationProblemPlusJSONResponse{newNotSignedInResponse()}, nil
	case errors.Is(signInError, accounts.ErrOtherStep):
		return EnterSignInCode409ApplicationProblemPlusJSONResponse(newOtherStepProblem()), nil
	case signInError != nil:
		return nil, signInError
	}
	if result.Next != nil {
		step, stepError := operations.signInStep(ctx, *result.Next)
		if stepError != nil {
			return nil, stepError
		}
		return EnterSignInCode200JSONResponse(step), nil
	}
	return EnterSignInCode201JSONResponse{
		Body: newStepSignIn(result), Headers: EnterSignInCode201ResponseHeaders{SetCookie: sessionCookie(result.Token)},
	}, nil
}

// newStepSignIn returns the answer for a session that a step has begun, with what the app
// says after a sign-in with a recovery code.
func newStepSignIn(result accounts.StepResult) StepSignIn {
	user := signedInUser(result.Session.User)
	answer := StepSignIn{
		Id: user.Id, Username: user.Username, Role: user.Role, Permissions: user.Permissions, RecoveryCodesLeft: result.RecoveryCodesLeft,
	}
	if result.UsedKind != "" {
		usedCode := StepSignInUsedCode(result.UsedKind)
		answer.UsedCode = &usedCode
	}
	return answer
}

// ChooseNewPassword answers 200 with the next step if one follows, and otherwise 201 with
// the user, whom the cookie it sets signs in, once the new password is stored.
func (operations operations) ChooseNewPassword(ctx context.Context, request ChooseNewPasswordRequestObject) (ChooseNewPasswordResponseObject, error) {
	texts, problem := decodeTexts(*request.Body, newPasswordField)
	if problem != nil {
		return ChooseNewPassword400ApplicationProblemPlusJSONResponse{ProblemApplicationProblemPlusJSONResponse(*problem)}, nil
	}
	replacedSession, _ := requestSession(ctx) // without a session its ID is ""
	result, chooseError := operations.accounts.ChooseNewPassword(ctx, requestSignIn(ctx), texts[newPasswordField], replacedSession.ID, sourceIP(ctx))
	if invalid, isInvalid := errors.AsType[*accounts.InvalidInputError](chooseError); isInvalid {
		return ChooseNewPassword400ApplicationProblemPlusJSONResponse{newFieldResponse(newPasswordField, invalid.PasswordDetail)}, nil
	}
	switch {
	case errors.Is(chooseError, accounts.ErrNoUnfinishedSignIn): // since the check of the route
		return ChooseNewPassword401ApplicationProblemPlusJSONResponse{newNotSignedInResponse()}, nil
	case errors.Is(chooseError, accounts.ErrOtherStep):
		return ChooseNewPassword409ApplicationProblemPlusJSONResponse(newOtherStepProblem()), nil
	case errors.Is(chooseError, accounts.ErrHashingBusy):
		return ChooseNewPassword503ApplicationProblemPlusJSONResponse{newHashingBusyResponse()}, nil
	case chooseError != nil:
		return nil, chooseError
	}
	if result.Next != nil {
		step, stepError := operations.signInStep(ctx, *result.Next)
		if stepError != nil {
			return nil, stepError
		}
		return ChooseNewPassword200JSONResponse(step), nil
	}
	return ChooseNewPassword201JSONResponse{
		Body: newStepSignIn(result), Headers: ChooseNewPassword201ResponseHeaders{SetCookie: sessionCookie(result.Token)},
	}, nil
}

// GetSignInSetup answers with the authenticator that the request's unfinished sign-in is
// setting up.
func (operations operations) GetSignInSetup(ctx context.Context, _ GetSignInSetupRequestObject) (GetSignInSetupResponseObject, error) {
	setup, readError := operations.accounts.SignInSetup(ctx, requestSignIn(ctx))
	switch {
	case errors.Is(readError, accounts.ErrNoUnfinishedSignIn): // since the check of the route
		return GetSignInSetup401ApplicationProblemPlusJSONResponse{newNotSignedInResponse()}, nil
	case errors.Is(readError, accounts.ErrOtherStep):
		return GetSignInSetup409ApplicationProblemPlusJSONResponse{ProblemApplicationProblemPlusJSONResponse(newOtherStepProblem())}, nil
	case readError != nil:
		return nil, readError
	}
	return GetSignInSetup200JSONResponse(newAuthenticatorSetup(setup)), nil
}

// ConfirmSignInSetup answers 201 with the user, whom the cookie it sets signs in, and
// with their recovery codes.
func (operations operations) ConfirmSignInSetup(ctx context.Context, request ConfirmSignInSetupRequestObject) (ConfirmSignInSetupResponseObject, error) {
	code, problem := decodeFirstCode(*request.Body)
	if problem != nil {
		return ConfirmSignInSetup400ApplicationProblemPlusJSONResponse{ProblemApplicationProblemPlusJSONResponse(*problem)}, nil
	}
	replacedSession, _ := requestSession(ctx) // without a session its ID is ""
	callerAddress := sourceIP(ctx)
	signIn, signInError := operations.accounts.ConfirmSignInSetup(ctx, requestSignIn(ctx), code, replacedSession.ID, callerAddress)
	if waitError, isWait := errors.AsType[*accounts.WaitError](signInError); isWait {
		return ConfirmSignInSetup429ApplicationProblemPlusJSONResponse{newWaitResponse(waitError, callerAddress)}, nil
	}
	switch {
	case errors.Is(signInError, accounts.ErrWrongCode):
		return ConfirmSignInSetup400ApplicationProblemPlusJSONResponse{newWrongCodeResponse(code)}, nil
	case errors.Is(signInError, accounts.ErrNoUnfinishedSignIn): // since the check of the route
		return ConfirmSignInSetup401ApplicationProblemPlusJSONResponse{newNotSignedInResponse()}, nil
	case errors.Is(signInError, accounts.ErrOtherStep):
		return ConfirmSignInSetup409ApplicationProblemPlusJSONResponse(newOtherStepProblem()), nil
	case signInError != nil:
		return nil, signInError
	}
	user := signedInUser(signIn.Session.User)
	return ConfirmSignInSetup201JSONResponse{
		Body:    SetupSignIn{Id: user.Id, Username: user.Username, Role: user.Role, Permissions: user.Permissions, RecoveryCodes: signIn.RecoveryCodes},
		Headers: ConfirmSignInSetup201ResponseHeaders{SetCookie: sessionCookie(signIn.Token)},
	}, nil
}

// GetSecondFactor answers with how the second factor of the session's user stands.
func (operations operations) GetSecondFactor(ctx context.Context, _ GetSecondFactorRequestObject) (GetSecondFactorResponseObject, error) {
	session, _ := requestSession(ctx)
	secondFactor, readError := operations.accounts.SecondFactor(ctx, session.User)
	if readError != nil {
		return nil, readError
	}
	return GetSecondFactor200JSONResponse(secondFactor), nil
}

// TurnOnSecondFactor answers 204 once the session has a setup of the user's first
// authenticator. A wrong password is a 400 at its field, as in ChangePassword.
func (operations operations) TurnOnSecondFactor(ctx context.Context, request TurnOnSecondFactorRequestObject) (TurnOnSecondFactorResponseObject, error) {
	session, _ := requestSession(ctx)
	texts, problem := decodeTexts(*request.Body, currentPasswordField)
	if problem != nil {
		return TurnOnSecondFactor400ApplicationProblemPlusJSONResponse{ProblemApplicationProblemPlusJSONResponse(*problem)}, nil
	}
	startError := operations.accounts.StartTurningOn(ctx, session, texts[currentPasswordField], sourceIP(ctx))
	if waitError, isWait := errors.AsType[*accounts.WaitError](startError); isWait {
		return TurnOnSecondFactor429ApplicationProblemPlusJSONResponse{newWaitResponse(waitError, "")}, nil
	}
	switch {
	case errors.Is(startError, accounts.ErrWrongPassword):
		return TurnOnSecondFactor400ApplicationProblemPlusJSONResponse{newFieldResponse(currentPasswordField, wrongCurrentPasswordDetail)}, nil
	case errors.Is(startError, accounts.ErrSecondFactorOn):
		return TurnOnSecondFactor409ApplicationProblemPlusJSONResponse(newProblem(http.StatusConflict, "Your second factor is on already.")), nil
	case errors.Is(startError, accounts.ErrHashingBusy):
		return TurnOnSecondFactor503ApplicationProblemPlusJSONResponse{newHashingBusyResponse()}, nil
	case errors.Is(startError, accounts.ErrNoSession): // since the check of the route
		return TurnOnSecondFactor401ApplicationProblemPlusJSONResponse{newNotSignedInResponse()}, nil
	case startError != nil:
		return nil, startError
	}
	return TurnOnSecondFactor204Response{}, nil
}

// ReplaceAuthenticator answers 204 once the session has a setup of another
// authenticator.
func (operations operations) ReplaceAuthenticator(ctx context.Context, request ReplaceAuthenticatorRequestObject) (ReplaceAuthenticatorResponseObject, error) {
	session, _ := requestSession(ctx)
	code, problem := decodeCode(*request.Body)
	if problem != nil {
		return ReplaceAuthenticator400ApplicationProblemPlusJSONResponse{ProblemApplicationProblemPlusJSONResponse(*problem)}, nil
	}
	startError := operations.accounts.StartReplacing(ctx, session, code, sourceIP(ctx))
	if waitError, isWait := errors.AsType[*accounts.WaitError](startError); isWait {
		return ReplaceAuthenticator429ApplicationProblemPlusJSONResponse{newWaitResponse(waitError, "")}, nil
	}
	switch {
	case errors.Is(startError, accounts.ErrWrongCode):
		return ReplaceAuthenticator400ApplicationProblemPlusJSONResponse{newWrongCodeResponse(code)}, nil
	case errors.Is(startError, accounts.ErrSecondFactorOff):
		return ReplaceAuthenticator409ApplicationProblemPlusJSONResponse(newSecondFactorOffProblem()), nil
	case errors.Is(startError, accounts.ErrNoSession):
		return ReplaceAuthenticator401ApplicationProblemPlusJSONResponse{newNotSignedInResponse()}, nil
	case startError != nil:
		return nil, startError
	}
	return ReplaceAuthenticator204Response{}, nil
}

// GetAuthenticatorSetup answers with the setup of the session, if it has one. Only this
// operation and GetSignInSetup give out an authenticator's secret.
func (operations operations) GetAuthenticatorSetup(ctx context.Context, _ GetAuthenticatorSetupRequestObject) (GetAuthenticatorSetupResponseObject, error) {
	session, _ := requestSession(ctx)
	setup, readError := operations.accounts.AuthenticatorSetup(ctx, session)
	if errors.Is(readError, accounts.ErrNoAuthenticatorSetup) {
		return GetAuthenticatorSetup200JSONResponse{}, nil
	}
	if readError != nil {
		return nil, readError
	}
	current := newAuthenticatorSetup(setup)
	return GetAuthenticatorSetup200JSONResponse{Current: &current}, nil
}

func newAuthenticatorSetup(setup accounts.AuthenticatorSetup) AuthenticatorSetup {
	return AuthenticatorSetup{
		Key: setup.Key, QrCode: setup.QRCode, AccountName: setup.AccountName, RemainingSeconds: wholeSecondsLeft(setup.Remaining),
	}
}

// CancelAuthenticatorSetup answers 204 once the session has no setup, also if it had
// none.
func (operations operations) CancelAuthenticatorSetup(ctx context.Context, _ CancelAuthenticatorSetupRequestObject) (CancelAuthenticatorSetupResponseObject, error) {
	session, _ := requestSession(ctx)
	if cancelError := operations.accounts.CancelSetup(ctx, session, sourceIP(ctx)); cancelError != nil {
		return nil, cancelError
	}
	return CancelAuthenticatorSetup204Response{}, nil
}

// ConfirmAuthenticator answers with the recovery codes, if the second factor was off,
// once the new authenticator is the user's.
func (operations operations) ConfirmAuthenticator(ctx context.Context, request ConfirmAuthenticatorRequestObject) (ConfirmAuthenticatorResponseObject, error) {
	session, _ := requestSession(ctx)
	code, problem := decodeFirstCode(*request.Body)
	if problem != nil {
		return ConfirmAuthenticator400ApplicationProblemPlusJSONResponse{ProblemApplicationProblemPlusJSONResponse(*problem)}, nil
	}
	recoveryCodes, confirmError := operations.accounts.ConfirmAuthenticator(ctx, session, code, sourceIP(ctx))
	if waitError, isWait := errors.AsType[*accounts.WaitError](confirmError); isWait {
		return ConfirmAuthenticator429ApplicationProblemPlusJSONResponse{newWaitResponse(waitError, "")}, nil
	}
	switch {
	case errors.Is(confirmError, accounts.ErrWrongCode):
		return ConfirmAuthenticator400ApplicationProblemPlusJSONResponse{newWrongCodeResponse(code)}, nil
	case errors.Is(confirmError, accounts.ErrNoAuthenticatorSetup):
		return ConfirmAuthenticator409ApplicationProblemPlusJSONResponse(
			newProblem(http.StatusConflict, "No authenticator is being set up, or the time for it is over. Start again.")), nil
	case confirmError != nil:
		return nil, confirmError
	}
	if recoveryCodes == nil {
		recoveryCodes = []string{} // nil would be null in the answer
	}
	return ConfirmAuthenticator200JSONResponse{RecoveryCodes: recoveryCodes}, nil
}

// RenewRecoveryCodes answers with the user's new recovery codes.
func (operations operations) RenewRecoveryCodes(ctx context.Context, request RenewRecoveryCodesRequestObject) (RenewRecoveryCodesResponseObject, error) {
	session, _ := requestSession(ctx)
	code, problem := decodeCode(*request.Body)
	if problem != nil {
		return RenewRecoveryCodes400ApplicationProblemPlusJSONResponse{ProblemApplicationProblemPlusJSONResponse(*problem)}, nil
	}
	recoveryCodes, renewError := operations.accounts.RenewRecoveryCodes(ctx, session, code, sourceIP(ctx))
	if waitError, isWait := errors.AsType[*accounts.WaitError](renewError); isWait {
		return RenewRecoveryCodes429ApplicationProblemPlusJSONResponse{newWaitResponse(waitError, "")}, nil
	}
	switch {
	case errors.Is(renewError, accounts.ErrWrongCode):
		return RenewRecoveryCodes400ApplicationProblemPlusJSONResponse{newWrongCodeResponse(code)}, nil
	case errors.Is(renewError, accounts.ErrSecondFactorOff):
		return RenewRecoveryCodes409ApplicationProblemPlusJSONResponse(newSecondFactorOffProblem()), nil
	case errors.Is(renewError, accounts.ErrNoSession):
		return RenewRecoveryCodes401ApplicationProblemPlusJSONResponse{newNotSignedInResponse()}, nil
	case renewError != nil:
		return nil, renewError
	}
	return RenewRecoveryCodes200JSONResponse{RecoveryCodes: recoveryCodes}, nil
}

// TurnOffSecondFactor answers 204 once the user's second factor is off, and 403 if
// their role needs one.
func (operations operations) TurnOffSecondFactor(ctx context.Context, request TurnOffSecondFactorRequestObject) (TurnOffSecondFactorResponseObject, error) {
	session, _ := requestSession(ctx)
	code, problem := decodeCode(*request.Body)
	if problem != nil {
		return TurnOffSecondFactor400ApplicationProblemPlusJSONResponse{ProblemApplicationProblemPlusJSONResponse(*problem)}, nil
	}
	turnOffError := operations.accounts.TurnOffSecondFactor(ctx, session, code, sourceIP(ctx))
	if waitError, isWait := errors.AsType[*accounts.WaitError](turnOffError); isWait {
		return TurnOffSecondFactor429ApplicationProblemPlusJSONResponse{newWaitResponse(waitError, "")}, nil
	}
	switch {
	case errors.Is(turnOffError, accounts.ErrSecondFactorRequired):
		return TurnOffSecondFactor403ApplicationProblemPlusJSONResponse{NotPermittedApplicationProblemPlusJSONResponse(
			newProblem(http.StatusForbidden, "Your role needs a second factor, so you can only replace it."))}, nil
	case errors.Is(turnOffError, accounts.ErrWrongCode):
		return TurnOffSecondFactor400ApplicationProblemPlusJSONResponse{newWrongCodeResponse(code)}, nil
	case errors.Is(turnOffError, accounts.ErrSecondFactorOff):
		return TurnOffSecondFactor409ApplicationProblemPlusJSONResponse(newSecondFactorOffProblem()), nil
	case errors.Is(turnOffError, accounts.ErrNoSession):
		return TurnOffSecondFactor401ApplicationProblemPlusJSONResponse{newNotSignedInResponse()}, nil
	case turnOffError != nil:
		return nil, turnOffError
	}
	return TurnOffSecondFactor204Response{}, nil
}

// decodeCode reads a body that has one code, of either kind, and refuses one that
// can't be a code. It never quotes what it was given.
func decodeCode(body json.RawMessage) (accounts.Code, *Problem) {
	fields, problem := decodeObject(body)
	if problem != nil {
		return accounts.Code{}, problem
	}
	kind := accounts.CodeFromAuthenticator
	if _, hasRecoveryCode := fields[recoveryCodeField]; hasRecoveryCode {
		kind = accounts.CodeFromRecovery
	}
	fieldName := codeFields[kind]
	typed, fieldErrors := requiredText(fields, fieldName, nil)
	if _, hasCode := fields[codeField]; hasCode && fieldName != codeField {
		fieldErrors = append(fieldErrors, FieldError{Pointer: "/" + codeField, Detail: "Give either this or a recovery code."})
	}
	fieldErrors = refuseUnknownFields(fields, map[string]struct{}{codeField: {}, recoveryCodeField: {}}, fieldErrors)
	code, detail := accounts.ParseCode(kind, typed)
	if len(fieldErrors) == 0 && detail != "" {
		fieldErrors = []FieldError{{Pointer: "/" + fieldName, Detail: detail}}
	}
	if len(fieldErrors) > 0 {
		fieldsProblem := newFieldsProblem(fieldErrors)
		return accounts.Code{}, &fieldsProblem
	}
	return code, nil
}

// decodeFirstCode is decodeCode for the first code of a new authenticator, which no
// recovery code can stand in for.
func decodeFirstCode(body json.RawMessage) (accounts.Code, *Problem) {
	texts, problem := decodeTexts(body, codeField)
	if problem != nil {
		return accounts.Code{}, problem
	}
	code, detail := accounts.ParseCode(accounts.CodeFromAuthenticator, texts[codeField])
	if detail != "" {
		fieldsProblem := newFieldsProblem([]FieldError{{Pointer: "/" + codeField, Detail: detail}})
		return accounts.Code{}, &fieldsProblem
	}
	return code, nil
}

// newWrongCodeResponse returns the 400 for a code that is wrong or was used already.
func newWrongCodeResponse(code accounts.Code) ProblemApplicationProblemPlusJSONResponse {
	if code.Kind() == accounts.CodeFromRecovery {
		return newFieldResponse(recoveryCodeField, "This recovery code is wrong or was used already.")
	}
	return newFieldResponse(codeField, "This code is wrong or was used already. Check that the clocks of your phone and of the hub are right.")
}

// newSecondFactorOffProblem returns the 409 for what only a second factor that is on
// can do.
func newSecondFactorOffProblem() Problem {
	return newProblem(http.StatusConflict, "Your second factor is off.")
}

// newFieldResponse returns the 400 for a body with one wrong field.
func newFieldResponse(fieldName, detail string) ProblemApplicationProblemPlusJSONResponse {
	return ProblemApplicationProblemPlusJSONResponse(newFieldsProblem([]FieldError{{Pointer: "/" + fieldName, Detail: detail}}))
}

// newOtherStepProblem returns the 409 for a step that the unfinished sign-in isn't at.
func newOtherStepProblem() Problem {
	return newProblem(http.StatusConflict, "Signing in is at another step.")
}

// newNotSignedInResponse returns the 401 for a session or an unfinished sign-in that
// has ended since the check of the route.
func newNotSignedInResponse() NotSignedInApplicationProblemPlusJSONResponse {
	return NotSignedInApplicationProblemPlusJSONResponse(newProblem(http.StatusUnauthorized, noSessionDetail))
}
