package main

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/accounts/accountstest"
	"elohim/internal/hub/database"
)

// What recordHub does with second factors and temporary passwords (m2/second-factor
// AC-15). secrets_test.go has the rest.

// newCode returns the code that an authenticator with this key shows at a time.
func (recording *hubRecording) newCode(key string, shownAt time.Time) string {
	recording.test.Helper()
	code := accountstest.AuthenticatorCode(recording.test, key, shownAt)
	recording.secrets = append(recording.secrets, authenticatorCodeSecrets(code)...)
	return code
}

// firstCode returns the code that an authenticator with this key shows now.
func (recording *hubRecording) firstCode(key string) string {
	recording.test.Helper()
	return recording.newCode(key, time.Now())
}

// secondCode returns the code that comes after the one of now. The hub accepts it already,
// for clocks that are slightly off, and also once it has accepted firstCode.
func (recording *hubRecording) secondCode(key string) string {
	recording.test.Helper()
	return recording.newCode(key, time.Now().Add(30*time.Second))
}

// wrongCode returns a random code that isn't one of the authenticator with this key.
func (recording *hubRecording) wrongCode(key string) string {
	recording.test.Helper()
	code := accountstest.WrongAuthenticatorCode(recording.test, key, time.Now())
	recording.secrets = append(recording.secrets, authenticatorCodeSecrets(code)...)
	return code
}

// wrongRecoveryCode returns a random recovery code that no user has. The hub doesn't store
// a hash of it either.
func (recording *hubRecording) wrongRecoveryCode() string {
	recording.test.Helper()
	const codeLength = 16
	recoveryCode := rand.Text()[:codeLength]
	recording.secrets = append(recording.secrets,
		groupedSecrets(recording.test, recoveryCodeSecret, recoveryCodeDigestSecret, recoveryCode, "-")...)
	return recoveryCode
}

func codeBody(code string) string { return jsonBody(map[string]any{"code": code}) }

func recoveryCodeBody(recoveryCode string) string {
	return jsonBody(map[string]any{"recoveryCode": recoveryCode})
}

func newPasswordBody(password string) string {
	return jsonBody(map[string]any{"newPassword": password})
}

func currentPasswordBody(password string) string {
	return jsonBody(map[string]any{"currentPassword": password})
}

// sendMalformedCodes sends bodies that hold a code but can't be read, or have something
// else in its place.
func (recording *hubRecording) sendMalformedCodes(from caller, path, key string) {
	recording.test.Helper()
	code, recoveryCode := recording.wrongCode(key), recording.wrongRecoveryCode()
	for _, body := range []string{
		code,
		strings.TrimSuffix(codeBody(code), `"}`), // cut off
		`{"code": ` + code + `, "recoveryCode": ` + code + `}`,
		`{"code": ` + recoveryCode + `}`,
		codeBody(recoveryCode),
		recoveryCodeBody(code),
		jsonBody(map[string]any{"code": code, "recoveryCode": recoveryCode}),
		jsonBody(map[string]any{"code": []string{code, recoveryCode, key}}),
		codeBody(key),
	} {
		recording.call(from, http.MethodPost, path, body, http.StatusBadRequest)
	}
}

// beginSignIn gives the right password of a user whom a step then keeps from a session, and
// returns the caller with the unfinished sign-in.
func (recording *hubRecording) beginSignIn(nobody caller, username, password string) (unfinished caller) {
	recording.test.Helper()
	_, unfinished = recording.call(nobody, http.MethodPost, sessionPath, signInBody(username, password), http.StatusOK)
	return unfinished
}

// signInWithRecoveryCode signs the user in with the password and the recovery code.
func (recording *hubRecording) signInWithRecoveryCode(nobody caller, username, password, recoveryCode string) (signedIn caller) {
	recording.test.Helper()
	unfinished := recording.beginSignIn(nobody, username, password)
	_, signedIn = recording.call(unfinished, http.MethodPost, stepCodePath, recoveryCodeBody(recoveryCode), http.StatusCreated)
	return signedIn
}

// showSetup returns the key of the authenticator that the caller is setting up, which path
// shows. It asks twice, as after a reload.
func (recording *hubRecording) showSetup(from caller, path string) (key string) {
	recording.test.Helper()
	type authenticatorSetup struct {
		Key    string
		QRCode []string
	}
	for range 2 {
		content, _ := recording.call(from, http.MethodGet, path, "", http.StatusOK)
		shown := decodeAnswer[struct {
			authenticatorSetup
			Current authenticatorSetup // on the account page
		}](recording.test, content)
		setup := shown.authenticatorSetup
		if setup.Key == "" {
			setup = shown.Current
		}
		if setup.Key == "" {
			recording.test.Fatalf("GET %s shows no authenticator", path)
		}
		if len(setup.QRCode) == 0 {
			recording.test.Fatalf("GET %s shows an authenticator without a QR code", path)
		}
		key = setup.Key
		recording.addGiven(key, authenticatorKeySecrets(recording.test, key, setup.QRCode))
	}
	return key
}

// shownRecoveryCodes returns the ten recovery codes that an answer shows.
func (recording *hubRecording) shownRecoveryCodes(content []byte) []string {
	recording.test.Helper()
	recoveryCodes := decodeAnswer[struct{ RecoveryCodes []string }](recording.test, content).RecoveryCodes
	if len(recoveryCodes) != 10 {
		recording.test.Fatalf("the hub shows %d recovery codes, want ten", len(recoveryCodes))
	}
	for _, recoveryCode := range recoveryCodes {
		recording.addGiven(recoveryCode, recoveryCodeSecrets(recording.test, recoveryCode))
	}
	return recoveryCodes
}

// setUpWhileSigningIn sets the second factor up that the caller's unfinished sign-in asks
// for, after attempts that fail. It returns the caller with the session that this begins,
// the authenticator's key, whose firstCode is used, and the recovery codes.
func (recording *hubRecording) setUpWhileSigningIn(unfinished caller) (signedIn caller, key string, recoveryCodes []string) {
	recording.test.Helper()
	key = recording.showSetup(unfinished, signInSetupPath)
	recording.sendMalformedCodes(unfinished, firstCodePath, key)
	recording.call(unfinished, http.MethodPost, firstCodePath, codeBody(recording.wrongCode(key)), http.StatusBadRequest)
	recording.call(unfinished, http.MethodPost, stepCodePath, codeBody(recording.wrongCode(key)), http.StatusConflict)
	recording.call(unfinished, http.MethodPost, stepCodePath, recoveryCodeBody(recording.wrongRecoveryCode()), http.StatusConflict)
	recording.call(unfinished, http.MethodPost, stepChangePath, newPasswordBody(recording.newPassword()), http.StatusConflict)
	firstCodeBody := codeBody(recording.firstCode(key))
	content, signedIn := recording.call(unfinished, http.MethodPost, firstCodePath, firstCodeBody, http.StatusCreated)
	// The sign-in has ended.
	recording.call(unfinished, http.MethodPost, firstCodePath, firstCodeBody, http.StatusUnauthorized)
	recording.call(unfinished, http.MethodGet, signInSetupPath, "", http.StatusUnauthorized)
	return signedIn, key, recording.shownRecoveryCodes(content)
}

// signInWithBothCodes signs the admin in with a code of the authenticator with this key,
// whose firstCode is used, and again with the recovery code, after attempts that fail. It
// returns the caller with the second session.
func (recording *hubRecording) signInWithBothCodes(nobody caller, password, key, recoveryCode string) (signedIn caller) {
	recording.test.Helper()
	unfinished := recording.beginSignIn(nobody, "ADMIN", password)
	recording.sendMalformedCodes(unfinished, stepCodePath, key)
	recording.call(unfinished, http.MethodGet, signInSetupPath, "", http.StatusConflict)
	recording.call(unfinished, http.MethodPost, firstCodePath, codeBody(recording.wrongCode(key)), http.StatusConflict)
	recording.call(unfinished, http.MethodPost, stepCodePath, codeBody(recording.wrongCode(key)), http.StatusBadRequest)
	recording.call(unfinished, http.MethodPost, stepCodePath, recoveryCodeBody(recording.wrongRecoveryCode()), http.StatusBadRequest)

	// What can't be audited is the hub's own error, which its log quotes.
	auditPath := filepath.Join(recording.dataDirectory, "audit.db")
	executeOn(recording.test, auditPath, "ALTER TABLE audit_entries RENAME TO moved_entries")
	recording.call(unfinished, http.MethodPost, stepCodePath, codeBody(recording.wrongCode(key)), http.StatusInternalServerError)
	recording.call(unfinished, http.MethodPost, stepCodePath, recoveryCodeBody(recoveryCode), http.StatusInternalServerError)
	executeOn(recording.test, auditPath, "ALTER TABLE moved_entries RENAME TO audit_entries")

	secondCodeBody := codeBody(recording.secondCode(key))
	recording.call(unfinished, http.MethodPost, stepCodePath, secondCodeBody, http.StatusCreated)
	unfinished = recording.beginSignIn(nobody, "admin", password)
	recording.call(unfinished, http.MethodPost, stepCodePath, secondCodeBody, http.StatusBadRequest) // it's used
	typedCode := strings.ToLower(strings.ReplaceAll(recoveryCode, "-", ""))
	_, signedIn = recording.call(unfinished, http.MethodPost, stepCodePath, recoveryCodeBody(typedCode), http.StatusCreated)
	return signedIn
}

// turnOn sets up the first authenticator of a viewer who is signed in, after a wrong first
// code. It returns the authenticator's key, whose firstCode is used, and the recovery codes.
func (recording *hubRecording) turnOn(viewer caller) (key string, recoveryCodes []string) {
	recording.test.Helper()
	recording.call(viewer, http.MethodPost, secondFactorPath+"/turn-on", currentPasswordBody(accountstest.Password), http.StatusNoContent)
	key, content := recording.confirmSetup(viewer)
	return key, recording.shownRecoveryCodes(content)
}

// confirmSetup confirms the authenticator that the viewer's session is setting up, after a
// wrong first code, and returns its key and the answer.
func (recording *hubRecording) confirmSetup(viewer caller) (key string, content []byte) {
	recording.test.Helper()
	key = recording.showSetup(viewer, secondFactorPath+"/setup")
	recording.call(viewer, http.MethodPost, secondFactorPath+"/setup/code", codeBody(recording.wrongCode(key)), http.StatusBadRequest)
	content, _ = recording.call(viewer, http.MethodPost, secondFactorPath+"/setup/code", codeBody(recording.firstCode(key)), http.StatusOK)
	return key, content
}

// useSecondFactor does everything with the second factor of the viewer, who calls from
// sourceAddress: on the account page, and at a sign-in that has to wait. It's off again
// afterwards.
func (recording *hubRecording) useSecondFactor(viewer caller, sourceAddress string) {
	recording.test.Helper()
	const (
		turnOnPath        = secondFactorPath + "/turn-on"
		replacePath       = secondFactorPath + "/replace"
		recoveryCodesPath = secondFactorPath + "/recovery-codes"
		turnOffPath       = secondFactorPath + "/turn-off"
	)
	nobody := caller{client: viewer.client}
	recording.sendMalformedBodies(viewer, http.MethodPost, turnOnPath)
	recording.call(viewer, http.MethodPost, turnOnPath, currentPasswordBody(recording.newPassword()), http.StatusBadRequest)
	recording.call(viewer, http.MethodPost, turnOnPath, currentPasswordBody(accountstest.Password), http.StatusNoContent)
	cancelledKey := recording.showSetup(viewer, secondFactorPath+"/setup")
	recording.sendMalformedCodes(viewer, secondFactorPath+"/setup/code", cancelledKey)
	recording.call(viewer, http.MethodDelete, secondFactorPath+"/setup", "", http.StatusNoContent)
	recording.call(viewer, http.MethodPost, secondFactorPath+"/setup/code", codeBody(recording.firstCode(cancelledKey)), http.StatusConflict)

	replacedKey, replacedCodes := recording.turnOn(viewer)
	recording.call(viewer, http.MethodGet, secondFactorPath, "", http.StatusOK)
	recording.sendMalformedCodes(viewer, replacePath, replacedKey)
	recording.call(viewer, http.MethodPost, replacePath, codeBody(recording.wrongCode(replacedKey)), http.StatusBadRequest)
	recording.call(viewer, http.MethodPost, replacePath, recoveryCodeBody(recording.wrongRecoveryCode()), http.StatusBadRequest)
	recording.call(viewer, http.MethodPost, replacePath, codeBody(recording.secondCode(replacedKey)), http.StatusNoContent)
	key, _ := recording.confirmSetup(viewer)
	recording.call(viewer, http.MethodPost, recoveryCodesPath, codeBody(recording.wrongCode(key)), http.StatusBadRequest)
	content, _ := recording.call(viewer, http.MethodPost, recoveryCodesPath, codeBody(recording.secondCode(key)), http.StatusOK)
	recoveryCodes := recording.shownRecoveryCodes(content)

	givenUp := recording.beginSignIn(nobody, "viewer", accountstest.Password)
	recording.call(givenUp, http.MethodGet, stepPath, "", http.StatusOK)
	recording.call(givenUp, http.MethodDelete, stepPath, "", http.StatusNoContent)
	recording.call(givenUp, http.MethodPost, stepCodePath, recoveryCodeBody(recoveryCodes[0]), http.StatusUnauthorized)
	unfinished := recording.beginSignIn(nobody, "viewer", accountstest.Password)
	// The first of five wrong codes in a row, after which every code has to wait.
	recording.call(viewer, http.MethodPost, turnOffPath, recoveryCodeBody(replacedCodes[0]), http.StatusBadRequest)
	for range 2 {
		recording.call(unfinished, http.MethodPost, stepCodePath, codeBody(recording.wrongCode(key)), http.StatusBadRequest)
		recording.call(unfinished, http.MethodPost, stepCodePath, recoveryCodeBody(recording.wrongRecoveryCode()), http.StatusBadRequest)
	}
	waitingCodeBody := codeBody(recording.secondCode(key))
	recording.call(unfinished, http.MethodPost, stepCodePath, waitingCodeBody, http.StatusTooManyRequests)
	recording.call(unfinished, http.MethodPost, stepCodePath, recoveryCodeBody(recoveryCodes[0]), http.StatusTooManyRequests)
	recording.call(viewer, http.MethodPost, replacePath, waitingCodeBody, http.StatusTooManyRequests)
	recording.runCommand(0, "login", "allow", sourceAddress)
	recording.call(unfinished, http.MethodPost, stepCodePath, recoveryCodeBody(strings.ReplaceAll(recoveryCodes[0], "-", "")), http.StatusCreated)
	recording.call(viewer, http.MethodPost, turnOffPath, recoveryCodeBody(strings.ToLower(recoveryCodes[1])), http.StatusNoContent)
}

// resetPassword resets the admin's password with the command and signs in with the
// temporary one, after attempts that fail. It returns the new password.
func (recording *hubRecording) resetPassword(nobody caller, recoveryCode, unusedRecoveryCode string) (newPassword string) {
	recording.test.Helper()
	temporaryPassword := printedPassword(recording.test, recording.runCommand(0, "login", "reset-password", "admin"))
	recording.addGiven(temporaryPassword,
		groupedSecrets(recording.test, temporaryPasswordSecret, passwordDigestSecret, temporaryPassword, "-"))
	recording.addStoredHashes()
	recording.refuseResets(temporaryPassword, unusedRecoveryCode, recording.newPlainPassword())
	recording.refuseArguments(temporaryPassword, unusedRecoveryCode)

	for _, credentials := range []string{
		signInBody("admin", strings.ToUpper(temporaryPassword)),
		signInBody("admin", strings.ReplaceAll(temporaryPassword, "-", "")),
		signInBody(temporaryPassword, temporaryPassword),
	} {
		recording.call(nobody, http.MethodPost, sessionPath, credentials, http.StatusBadRequest)
	}
	unfinished := recording.beginSignIn(nobody, "admin", temporaryPassword)
	newPassword = recording.newPassword()
	recording.call(unfinished, http.MethodPost, stepChangePath, newPasswordBody(newPassword), http.StatusConflict)
	recording.call(unfinished, http.MethodPost, stepCodePath, recoveryCodeBody(recoveryCode), http.StatusOK)
	recording.call(unfinished, http.MethodPost, stepCodePath, recoveryCodeBody(unusedRecoveryCode), http.StatusConflict)
	recording.sendMalformedBodies(unfinished, http.MethodPost, stepChangePath)
	recording.call(unfinished, http.MethodPost, stepChangePath, newPasswordBody(temporaryPassword), http.StatusBadRequest)
	recording.call(unfinished, http.MethodPost, stepChangePath, newPasswordBody(newPassword), http.StatusCreated)
	recording.call(unfinished, http.MethodPost, stepChangePath, newPasswordBody(temporaryPassword), http.StatusUnauthorized)
	recording.call(nobody, http.MethodPost, sessionPath, signInBody("admin", temporaryPassword), http.StatusBadRequest)
	recording.addStoredHashes()
	return newPassword
}

// refuseResets gives both commands that reset something each of the secrets for the
// username, and all of them beside one: people paste into the wrong place.
func (recording *hubRecording) refuseResets(pastedSecrets ...string) {
	recording.test.Helper()
	pastes := make([][]string, 0, 1+len(pastedSecrets))
	pastes = append(pastes, append([]string{"admin"}, pastedSecrets...))
	for _, pastedSecret := range pastedSecrets {
		recording.sent.WriteString(pastedSecret)
		pastes = append(pastes, []string{pastedSecret})
	}
	for _, commandName := range []string{resetPasswordCommand, resetSecondFactorCommand} {
		for _, usernames := range pastes {
			command := startProcess(recording.test, slices.Concat(strings.Fields(commandName), usernames), "ELOHIM_DATA_DIR="+recording.dataDirectory)
			if exitCode := command.wait(recording.test); exitCode != 1 {
				recording.test.Errorf("%s with a secret for the username: exit code %d, want 1", commandName, exitCode)
			}
			recording.add(commandOutputPlace, commandName, command.standardOutput.Bytes())
			recording.add(errorOutputPlace, commandName, command.standardError.Bytes())
		}
	}
}

// refuseArguments gives the program each of the secrets as an unknown command, and as the
// address of "login allow".
func (recording *hubRecording) refuseArguments(pastedSecrets ...string) {
	recording.test.Helper()
	for _, pastedSecret := range pastedSecrets {
		recording.sent.WriteString(pastedSecret)
		for _, refusal := range []struct {
			name      string
			arguments []string
			exitCode  int
		}{
			{"a secret as the command", []string{pastedSecret}, 2},
			{"a secret as the address of login allow", []string{"login", "allow", pastedSecret}, 1},
		} {
			// The name of a place is shown by a failure, so it doesn't have the secret.
			command := startProcess(recording.test, refusal.arguments, "ELOHIM_DATA_DIR="+recording.dataDirectory)
			if exitCode := command.wait(recording.test); exitCode != refusal.exitCode {
				recording.test.Errorf("%s: exit code %d, want %d", refusal.name, exitCode, refusal.exitCode)
			}
			recording.add(commandOutputPlace, refusal.name, command.standardOutput.Bytes())
			recording.add(errorOutputPlace, refusal.name, command.standardError.Bytes())
		}
	}
}

// resetSecondFactors resets the second factors of both users with the command. At the end
// the admin is setting one up, and the viewer has turned one on.
func (recording *hubRecording) resetSecondFactors(nobodyAsAdmin, nobodyAsViewer caller, adminPassword string) {
	recording.test.Helper()
	for _, username := range []string{"admin", "viewer"} {
		recording.runCommand(0, "login", "reset-second-factor", username)
	}
	setupKey := recording.showSetup(recording.beginSignIn(nobodyAsAdmin, "admin", adminPassword), signInSetupPath)
	_, viewer := recording.call(nobodyAsViewer, http.MethodPost, sessionPath, signInBody("viewer", accountstest.Password), http.StatusCreated)
	key, _ := recording.turnOn(viewer)
	recording.storedKeys = []string{setupKey, key}
}

// storedAuthenticatorKeys returns the keys of the authenticators in the vault of the hub's
// database at path, sorted. It decrypts them independently of the hub's code.
func storedAuthenticatorKeys(test *testing.T, masterKey []byte, path string) []string {
	test.Helper()
	pool, openError := database.Open(context.Background(), path)
	if openError != nil {
		test.Fatal(openError)
	}
	defer func() {
		if closeError := pool.Close(); closeError != nil {
			test.Error(closeError)
		}
	}()
	values := queryValues(test, pool, "SELECT name, wrapped_data_key, ciphertext FROM secrets WHERE name LIKE 'authenticators/%'")
	keys := make([]string, 0, len(values)/3)
	for row := range slices.Chunk(values, 3) {
		name := string(row[0])
		secret := decryptForTest(test, decryptForTest(test, masterKey, row[1], name), row[2], name)
		keys = append(keys, base32.StdEncoding.EncodeToString(secret))
	}
	slices.Sort(keys)
	return keys
}
