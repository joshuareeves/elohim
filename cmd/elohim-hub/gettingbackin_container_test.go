//go:build integration

package main

import (
	"crypto/rand"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/accounts/accountstest"
)

// Integration test for spec m2/upgrade, AC-10: the commands in docs/getting-back-in.md are read from
// there and used as they are written.

const (
	gettingBackInPath = "../../docs/getting-back-in.md"
	// exampleUsername stands on the page for the user's own.
	exampleUsername = "maple"
)

// gettingBackInGuide is docs/getting-back-in.md.
type gettingBackInGuide struct {
	userPage

	// All its code blocks, in the page's order.
	enterFolder, listUsers, allowAddress        string
	resetPassword, resetSecondFactor, resetBoth string
	showTime                                    string
}

// readGettingBackInGuide reads the page. It fails the test if the page's code blocks aren't exactly the
// ones that the tests know, so that none goes untested.
func readGettingBackInGuide(test *testing.T) gettingBackInGuide {
	test.Helper()
	reader := openUserPage(test, gettingBackInPath, nil)
	next := func(heading string) string { return reader.next(test, heading, "sh") }
	// Go calls next in the order in which the calls are written here.
	guide := gettingBackInGuide{
		userPage:    reader.userPage,
		enterFolder: next("Before you run a command"), listUsers: next("Before you run a command"),
		allowAddress:  next("Get past a wait"),
		resetPassword: next("If you have forgotten your password"), resetSecondFactor: next("With one recovery code or none"),
		resetBoth: next("If you have lost both"),
		showTime:  next("If the app's code is refused"),
	}
	reader.finish(test)
	return guide
}

// lockedOutUser is the first admin of the hub on host, whose second factor is on. They sign in with the
// API and use the page's commands.
type lockedOutUser struct {
	hubHost

	guide gettingBackInGuide
	// visitorAddress is the one that the hub sees them at.
	visitorAddress string
}

// loseSession has the user come with another browser, which has no session and no unfinished sign-in.
func (user lockedOutUser) loseSession(test *testing.T) {
	test.Helper()
	cookies, jarError := cookiejar.New(nil)
	if jarError != nil {
		test.Fatal(jarError)
	}
	user.client.Jar = cookies
	user.send(test, http.MethodGet, sessionPath, "", http.StatusUnauthorized)
}

// checkMustWait fails the test unless the hub refuses the body, of a password or a code, because of a
// wait. It returns the address that the hub names then.
func (user lockedOutUser) checkMustWait(test *testing.T, path, body string, wantForCodes bool) (address string) {
	test.Helper()
	wait := decodeAnswer[struct {
		Address    string
		IsForCodes bool
	}](test, user.send(test, http.MethodPost, path, body, http.StatusTooManyRequests))
	if wait.IsForCodes != wantForCodes {
		test.Errorf("the wait at %s is one for codes: %t, want %t", path, wait.IsForCodes, wantForCodes)
	}
	return wait.Address
}

// allow runs the page's command that gets past a wait.
func (user lockedOutUser) allow(test *testing.T) {
	test.Helper()
	withAddress := func(text string) string { return replaceOnce(test, text, exampleVisitorAddress, user.visitorAddress) }
	user.checkSays(test, withAddress(user.guide.allowAddress), true, withAddress(user.guide.quote(test, allowanceAnswer)))
}

// runForUser runs commands of the page, with the admin's username in the place of the example's, and
// returns what they show.
func (user lockedOutUser) runForUser(test *testing.T, commandLines string) string {
	test.Helper()
	if !strings.Contains(commandLines, " "+exampleUsername) {
		test.Fatalf("these commands don't have the username %s:\n%s", exampleUsername, commandLines)
	}
	return user.mustRun(test, strings.ReplaceAll(commandLines, exampleUsername, "admin"))
}

// givePassword begins to sign in with the right password, and fails the test unless the hub goes on with
// wantStep.
func (user lockedOutUser) givePassword(test *testing.T, password, wantStep string) {
	test.Helper()
	answer := decodeAnswer[struct{ Step string }](test, user.send(test, http.MethodPost, sessionPath, signInBody("admin", password), http.StatusOK))
	if answer.Step != wantStep {
		test.Fatalf("after the password, the hub asks for the step %q, want %q", answer.Step, wantStep)
	}
}

// AC-10: by the page, a user gets back in who has to wait, has forgotten the password, has lost the phone,
// with two recovery codes and with none, and has lost both. Each time they sign in completely and use the
// session. While they have to wait, the right password and the right code are refused, and a reset doesn't
// change that.
func checkGettingBackInGuide(test *testing.T, releases hubReleases) {
	guide := readGettingBackInGuide(test)
	host := startByGuide(test, releases, guide.enterFolder, readInstallationGuide(test), releases.composeFile(test, olderVersion))
	host.up(test)
	appKey, recoveryCodes := host.setUp(test, host.logs(test))
	user := lockedOutUser{hubHost: host, guide: guide}
	chosenPassword, lastPassword := rand.Text(), rand.Text()
	// The user has forgotten the password, and tries this one.
	wrongPasswordBody := signInBody("admin", rand.Text())

	// A wait after wrong passwords, and then one after wrong codes. The first of these is from a phone
	// whose clock is wrong.
	user.loseSession(test)
	for range 5 {
		user.send(test, http.MethodPost, sessionPath, wrongPasswordBody, http.StatusBadRequest)
	}
	user.visitorAddress = user.checkMustWait(test, sessionPath, signInBody("admin", accountstest.Password), false)
	user.allow(test)
	user.givePassword(test, accountstest.Password, "code")
	earlyCode := accountstest.AuthenticatorCode(test, appKey, time.Now().Add(time.Hour))
	refusal := user.send(test, http.MethodPost, stepCodePath, codeBody(earlyCode), http.StatusBadRequest)
	if want := guide.quote(test, "This code is wrong or was used already."); !strings.Contains(string(refusal), want) {
		test.Errorf("a code from a phone with a wrong clock is refused with %s, want %q", refusal, want)
	}
	for range 4 {
		wrongCode := accountstest.WrongAuthenticatorCode(test, appKey, time.Now())
		user.send(test, http.MethodPost, stepCodePath, codeBody(wrongCode), http.StatusBadRequest)
	}
	// Being wrong five times has ended what the command allowed.
	user.checkMustWait(test, stepCodePath, recoveryCodeBody(recoveryCodes[0]), true)
	user.allow(test)
	user.send(test, http.MethodPost, stepCodePath, recoveryCodeBody(recoveryCodes[0]), http.StatusCreated)
	user.machines(test)

	// A forgotten password. These five end what the command allows, and with the ones from before they make
	// the username wait for a quarter of an hour, which no slow machine gets past.
	user.loseSession(test)
	user.allow(test)
	for range 5 {
		user.send(test, http.MethodPost, sessionPath, wrongPasswordBody, http.StatusBadRequest)
	}
	user.checkSays(test, guide.listUsers, false, "name one of the hub's users: admin Nothing was changed.")
	temporaryPassword := printedPassword(test, user.runForUser(test, guide.resetPassword))
	user.checkMustWait(test, sessionPath, signInBody("admin", temporaryPassword), false)
	user.allow(test)
	user.send(test, http.MethodPost, sessionPath, signInBody("admin", accountstest.Password), http.StatusBadRequest)
	user.givePassword(test, temporaryPassword, "code")
	// setUp has used the code of its time, so the one after that of now is a later one in any case.
	user.send(test, http.MethodPost, stepCodePath, codeBody(accountstest.AuthenticatorCode(test, appKey, time.Now().Add(30*time.Second))), http.StatusOK)
	user.send(test, http.MethodPost, stepChangePath, newPasswordBody(chosenPassword), http.StatusCreated)
	user.machines(test)

	// A lost phone, with two recovery codes. The failures from before still make the username wait.
	user.loseSession(test)
	user.allow(test)
	user.givePassword(test, chosenPassword, "code")
	user.send(test, http.MethodPost, stepCodePath, recoveryCodeBody(recoveryCodes[1]), http.StatusCreated)
	user.send(test, http.MethodPost, secondFactorPath+"/replace", recoveryCodeBody(recoveryCodes[2]), http.StatusNoContent)
	setup := decodeAnswer[struct{ Current struct{ Key string } }](test, user.send(test, http.MethodGet, secondFactorPath+"/setup", "", http.StatusOK))
	setUpAt := time.Now()
	user.send(test, http.MethodPost, secondFactorPath+"/setup/code", codeBody(accountstest.AuthenticatorCode(test, setup.Current.Key, setUpAt)), http.StatusOK)
	nextCode := accountstest.AuthenticatorCode(test, setup.Current.Key, setUpAt.Add(30*time.Second))
	renewed := user.send(test, http.MethodPost, secondFactorPath+"/recovery-codes", codeBody(nextCode), http.StatusOK)
	newRecoveryCodes := decodeAnswer[struct{ RecoveryCodes []string }](test, renewed).RecoveryCodes
	user.loseSession(test)
	user.allow(test)
	user.givePassword(test, chosenPassword, "code")
	user.send(test, http.MethodPost, stepCodePath, recoveryCodeBody(recoveryCodes[3]), http.StatusBadRequest)
	user.send(test, http.MethodPost, stepCodePath, recoveryCodeBody(newRecoveryCodes[0]), http.StatusCreated)
	user.machines(test)

	// A wait after wrong codes on the account page, where the command doesn't help. Before the last of them,
	// it has just allowed the address.
	guide.quote(test, "On **Your account**, only waiting helps.")
	renewWithOldCode := func() {
		test.Helper()
		user.send(test, http.MethodPost, secondFactorPath+"/recovery-codes", recoveryCodeBody(recoveryCodes[3]), http.StatusBadRequest)
	}
	for range 4 {
		renewWithOldCode()
	}
	user.allow(test)
	renewWithOldCode()
	if namedAddress := user.checkMustWait(test, secondFactorPath+"/recovery-codes", recoveryCodeBody(newRecoveryCodes[1]), true); namedAddress != "" {
		test.Errorf("on the account page, the wait names the address %s, want none", namedAddress)
	}

	// A lost phone, without recovery codes. The command ends the session too.
	user.runForUser(test, guide.resetSecondFactor)
	user.send(test, http.MethodGet, sessionPath, "", http.StatusUnauthorized)
	user.allow(test)
	user.givePassword(test, chosenPassword, "setup")
	user.setUpSecondFactor(test)
	user.machines(test)

	// Both lost. The user stops at the QR code and comes back: the new password alone leads there again.
	user.loseSession(test)
	temporaryPassword = printedPassword(test, user.runForUser(test, guide.resetBoth))
	user.allow(test)
	user.send(test, http.MethodPost, sessionPath, signInBody("admin", chosenPassword), http.StatusBadRequest)
	user.givePassword(test, temporaryPassword, "newPassword")
	user.send(test, http.MethodPost, stepChangePath, newPasswordBody(lastPassword), http.StatusOK)
	guide.quote(test, "**Until you have set up a new authenticator, the password alone is enough to get in:** first the temporary one, and then your new one")
	user.loseSession(test)
	user.allow(test)
	user.givePassword(test, lastPassword, "setup")
	user.setUpSecondFactor(test)
	user.machines(test)

	host.mustRun(test, guide.showTime)
	host.mustRun(test, "docker compose stop")
	host.checkSays(test, guide.listUsers, false, guide.quote(test, dockerNotRunning))
}
