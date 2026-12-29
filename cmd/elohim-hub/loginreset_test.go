package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/accounts"
	"elohim/internal/hub/accounts/accountstest"
	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
)

// Tests for spec m2/second-factor; AC numbers refer to it. Each but a few that say so runs
// the commands as processes of their own.

// temporaryPasswordPattern finds a temporary password alone on a line.
var temporaryPasswordPattern = regexp.MustCompile(`(?m)^[a-z2-7]{4}(?:-[a-z2-7]{4}){3}$`)

// printedPassword returns the temporary password in what "login reset-password" printed.
func printedPassword(test *testing.T, printedText string) string {
	test.Helper()
	passwords := temporaryPasswordPattern.FindAllString(printedText, -1)
	if len(passwords) != 1 {
		test.Fatalf("the command printed %d passwords, want one", len(passwords))
	}
	return passwords[0]
}

// useMainDatabase opens elohim.db, beside a hub that may be running, for use.
func useMainDatabase(test *testing.T, dataDirectory string, use func(mainDatabase *sql.DB)) {
	test.Helper()
	pool, openError := database.Open(context.Background(), filepath.Join(dataDirectory, "elohim.db"))
	if openError != nil {
		test.Fatal(openError)
	}
	use(pool)
	if closeError := pool.Close(); closeError != nil {
		test.Fatal(closeError)
	}
}

// reset runs one of the two commands for the username, which has to succeed without a
// warning, and returns what it printed, with single spaces.
func reset(test *testing.T, dataDirectory, commandName, username string) (printedText, sentences string) {
	test.Helper()
	command := startProcess(test, []string{"login", commandName, username, "--data-dir", dataDirectory})
	if exitCode := command.wait(test); exitCode != 0 || command.standardError.String() != "" {
		test.Fatalf("the command ended with exit code %d, want 0 and no warning; stderr:\n%s", exitCode, command.standardError)
	}
	printedText = command.standardOutput.String()
	return printedText, strings.Join(strings.Fields(printedText), " ")
}

// AC-12, AC-13, AC-15, AC-3: beside a running hub, without the master key, each command
// takes effect at once: sessions and unfinished sign-ins are over, and the password from
// before is wrong. The part that wasn't reset is still needed. The temporary password is
// in no file of the hub and in no log.
func TestLoginResetsBesideARunningHub(test *testing.T) {
	dataDirectory := startedDataDirectory(test)
	recoveryCode := addAdmin(test, dataDirectory)
	address := freeLoopbackAddress(test)
	process := startHubProcess(test, "ELOHIM_DATA_DIR="+dataDirectory, "ELOHIM_LISTEN="+address, "ELOHIM_LOG_LEVEL=debug")
	waitUntilServing(test, process, address)
	masterKeyFile := filepath.Join(dataDirectory, "master.key")
	if renameError := os.Rename(masterKeyFile, masterKeyFile+".moved"); renameError != nil {
		test.Fatal(renameError)
	}
	const loopbackAddress = "127.0.0.1"
	send := func(path, body string, cookies []*http.Cookie, wantStatus int) []*http.Cookie {
		test.Helper()
		status, answerCookies, answer := sendFrom(test, loopbackAddress, address, path, body, cookies)
		if status != wantStatus {
			test.Fatalf("%s answers %d %s, want %d", path, status, answer, wantStatus)
		}
		return answerCookies
	}
	signIn := func(password string, wantStatus int) []*http.Cookie {
		test.Helper()
		return send(sessionPath, signInBody("admin", password), nil, wantStatus)
	}
	recoveryCodeBody, chosenPassword := jsonBody(map[string]any{"recoveryCode": recoveryCode}), rand.Text()
	atCode := signIn(accountstest.Password, http.StatusOK)

	printedText, _ := reset(test, dataDirectory, "reset-password", "ADMIN")
	temporaryPassword := printedPassword(test, printedText)
	send(stepCodePath, recoveryCodeBody, atCode, http.StatusUnauthorized)
	signIn(accountstest.Password, http.StatusBadRequest)
	unfinished := signIn(temporaryPassword, http.StatusOK)
	chosenBody := jsonBody(map[string]any{"newPassword": chosenPassword})
	send(stepChangePath, chosenBody, unfinished, http.StatusConflict)
	send(stepCodePath, recoveryCodeBody, unfinished, http.StatusOK)
	sessionCookies := send(stepChangePath, chosenBody, unfinished, http.StatusCreated)
	if len(sessionCookies) != 1 {
		test.Fatalf("the new password sets %d cookies, want the session's", len(sessionCookies))
	}
	session := signedInHub{address: address, sessionToken: sessionCookies[0].Value}
	var signedInUser struct{ Username string }
	session.callAPI(test, http.MethodGet, sessionPath, "", http.StatusOK, &signedInUser)

	printedSecondFactorText, _ := reset(test, dataDirectory, "reset-second-factor", "admin")
	var problem struct{ Status int }
	session.callAPI(test, http.MethodGet, sessionPath, "", http.StatusUnauthorized, &problem)
	setupCookies := signIn(chosenPassword, http.StatusOK)
	send(stepCodePath, recoveryCodeBody, setupCookies, http.StatusConflict) // it's at the setup now
	process.stop(test)

	for _, action := range []string{"password.reset", "second_factor.reset"} {
		if resets := auditRecordsOf(test, dataDirectory, action); len(resets) != 1 || resets[0].ActorType != audit.ActorSystem || resets[0].TargetName != "admin" || len(resets[0].Details) != 0 {
			test.Errorf("audited as %s %+v, want one by the system for the admin", action, resets)
		}
	}
	places := map[string][]byte{"the hub's log": process.standardOutput.Bytes(), "its errors": process.standardError.Bytes(), "the other command": []byte(printedSecondFactorText)}
	for _, databaseFile := range []string{"elohim.db", "audit.db", "metrics.db"} {
		places["the values of "+databaseFile] = databaseValues(test, filepath.Join(dataDirectory, databaseFile))
	}
	for name, content := range places {
		if bytes.Contains(content, []byte(temporaryPassword)) {
			test.Errorf("%s has the temporary password", name)
		}
	}
}

// AC-10 of m2/upgrade: once the hour of a temporary password is over, the hub says the same as about any
// wrong password. As docs/getting-back-in.md has it, the command gives another one, which leads in.
func TestAnotherTemporaryPasswordAfterTheHour(test *testing.T) {
	dataDirectory := startedDataDirectory(test)
	recoveryCode := addAdmin(test, dataDirectory)
	address := freeLoopbackAddress(test)
	process := startHubProcess(test, "ELOHIM_DATA_DIR="+dataDirectory, "ELOHIM_LISTEN="+address)
	waitUntilServing(test, process, address)
	const loopbackAddress = "127.0.0.1"
	resetPassword := func() (temporaryPassword string) {
		test.Helper()
		printedText, _ := reset(test, dataDirectory, "reset-password", "admin")
		return printedPassword(test, printedText)
	}

	outdatedPassword := resetPassword()
	executeOn(test, filepath.Join(dataDirectory, "elohim.db"), "UPDATE users SET temporary_password_at = temporary_password_at - ?", accounts.TemporaryPasswordLifetime.Milliseconds())
	outdatedStatus, _, outdatedAnswer := signInFrom(test, loopbackAddress, address, outdatedPassword)
	wrongStatus, _, wrongAnswer := signInFrom(test, loopbackAddress, address, rand.Text())
	if outdatedStatus != http.StatusBadRequest || outdatedStatus != wrongStatus || outdatedAnswer != wrongAnswer {
		test.Errorf("after its hour the temporary password gives %d %s, and a wrong one %d %s, want the same refusal", outdatedStatus, outdatedAnswer, wrongStatus, wrongAnswer)
	}

	status, unfinished, answer := signInFrom(test, loopbackAddress, address, resetPassword())
	if status != http.StatusOK {
		test.Fatalf("another temporary password gives %d %s, want 200", status, answer)
	}
	for _, step := range []struct {
		path, body string
		wantStatus int
	}{
		{stepCodePath, jsonBody(map[string]any{"recoveryCode": recoveryCode}), http.StatusOK},
		{stepChangePath, jsonBody(map[string]any{"newPassword": rand.Text()}), http.StatusCreated},
	} {
		if stepStatus, _, stepAnswer := sendFrom(test, loopbackAddress, address, step.path, step.body, unfinished); stepStatus != step.wantStatus {
			test.Fatalf("%s answers %d %s, want %d", step.path, stepStatus, stepAnswer, step.wantStatus)
		}
	}
}

// AC-12, decisions: what the commands print, for each role, with and without a second
// factor, and with a temporary password already, while no hub runs.
func TestWhatTheLoginResetsPrint(test *testing.T) {
	startedDirectory := startedDataDirectory(test)
	const (
		waitSentences  = `If signing in has to wait after too many failed attempts, "login allow" gets your address past the wait. The sign-in page shows the address.`
		setupSentences = `Until you have set up a new one, the password alone is enough to do that, so sign in now. If somebody else may know the password, run "login reset-password" first.`
	)
	for _, testCase := range []struct {
		role                accounts.Role
		isOn                bool
		wantAfterPassword   string
		wantOutcome         string
		wantAfterSecond     string
		wantAfterTemporary  string
		wantPrintedRoleName string
	}{
		{
			accounts.RoleAdmin, true, "The next sign-in asks for the temporary password, then for a code from the authenticator app or a recovery code, as before, and then for a new password.",
			"is removed, with its recovery codes.", "The next sign-in asks for the password and then leads to setting up a new second factor. " + setupSentences,
			"The next sign-in asks for the temporary password, within its hour, then for a new one, and then leads to setting up a new second factor.", "Admin",
		},
		{
			accounts.RoleOperator, false, "The next sign-in asks for the temporary password, then for a new one, and then leads to setting up a second factor.",
			"was off already.", "The next sign-in asks for the password and then leads to setting up a new second factor. " + setupSentences,
			"The next sign-in asks for the temporary password, within its hour, then for a new one, and then leads to setting up a new second factor.", "Operator",
		},
		{
			accounts.RoleViewer, false, "The next sign-in asks for the temporary password and then for a new one.", "was off already.", "The password alone signs Maple in now.",
			"The next sign-in asks for the temporary password, within its hour, and then for a new one.", "Viewer",
		},
	} {
		test.Run(testCase.wantPrintedRoleName, func(test *testing.T) {
			dataDirectory := copyDataDirectory(test, startedDirectory)
			useMainDatabase(test, dataDirectory, func(mainDatabase *sql.DB) {
				accountstest.AddUser(test, mainDatabase, "Maple", testCase.role)
			})
			if !testCase.isOn {
				executeOn(test, filepath.Join(dataDirectory, "elohim.db"), "DELETE FROM authenticators")
			}
			_, secondSentences := reset(test, dataDirectory, "reset-second-factor", "maple")
			want := fmt.Sprintf("The second factor of Maple (%s) %s All sessions of Maple have ended. %s %s",
				testCase.wantPrintedRoleName, testCase.wantOutcome, testCase.wantAfterSecond, waitSentences)
			if secondSentences != want {
				test.Errorf("reset-second-factor printed\n%s\nwant\n%s", secondSentences, want)
			}
			if testCase.isOn {
				useMainDatabase(test, dataDirectory, func(mainDatabase *sql.DB) {
					if _, insertError := mainDatabase.ExecContext(context.Background(), `
						INSERT INTO authenticators (user_id, secret_name, last_used_step) SELECT users.id, secrets.name, 0 FROM users, secrets LIMIT 1`); insertError != nil {
						test.Fatal(insertError)
					}
				})
			}
			printedText, sentences := reset(test, dataDirectory, "reset-password", "mapLE")
			want = fmt.Sprintf("The password of Maple (%s) is reset. The temporary password is %s It is valid for one hour. "+
				"The old password no longer works, and all sessions of Maple have ended. %s %s",
				testCase.wantPrintedRoleName, printedPassword(test, printedText), testCase.wantAfterPassword, waitSentences)
			if sentences != want {
				test.Errorf("reset-password printed\n%s\nwant\n%s", sentences, want)
			}
			for line := range strings.Lines(printedText) {
				if len(strings.TrimSpace(line)) > 78 {
					test.Errorf("the line %q is longer than 78 characters", line)
				}
			}
			_, secondSentences = reset(test, dataDirectory, "reset-second-factor", "maple")
			want = fmt.Sprintf("The second factor of Maple (%s) %s All sessions of Maple have ended. %s %s",
				testCase.wantPrintedRoleName, testCase.wantOutcome, testCase.wantAfterTemporary, waitSentences)
			if secondSentences != want {
				test.Errorf("after a reset of the password reset-second-factor printed\n%s\nwant\n%s", secondSentences, want)
			}
		})
	}
}

// AC-12: a username that no user has, none at all, what a command doesn't take, and data
// that isn't that of a hub of this version make both commands fail with a message that
// says what to do. They change nothing, and don't repeat what may be a password.
func TestLoginResetRefusals(test *testing.T) {
	startedDirectory := startedDataDirectory(test)
	setUpDirectory := copyDataDirectory(test, startedDirectory)
	useMainDatabase(test, setUpDirectory, func(mainDatabase *sql.DB) {
		for _, username := range []string{"willow", "Maple"} {
			accountstest.AddUser(test, mainDatabase, username, accounts.RoleViewer)
		}
	})
	const unknownText, usersText = "no user has this username. The hub's users are:\n  Maple\n  willow\n", "\n  Maple\n  willow\n"
	const argumentText = "unexpected flag or argument: give one username"
	pastedPassword := rand.Text()
	nothing := func(*testing.T, string) {}
	execute := func(statement string) func(*testing.T, string) {
		return func(test *testing.T, dataDirectory string) {
			executeOn(test, filepath.Join(dataDirectory, "elohim.db"), statement)
		}
	}
	for _, testCase := range []struct {
		name, startDirectory string
		// prepare changes the copy of startDirectory that the command is given.
		prepare   func(test *testing.T, dataDirectory string)
		arguments []string
		wantTexts []string
	}{
		{"an unknown username", setUpDirectory, nothing, []string{pastedPassword}, []string{unknownText, "Nothing was changed."}},
		{"no username", setUpDirectory, nothing, nil, []string{"name one of the hub's users:" + usersText}},
		{"an empty username", setUpDirectory, nothing, []string{""}, []string{"name one of the hub's users:" + usersText}},
		{"a hub without users", startedDirectory, nothing, []string{"maple"}, []string{"the hub isn't set up yet"}},
		{"a hub without users and no username", startedDirectory, nothing, nil, []string{"the hub isn't set up yet"}},
		{"two usernames", setUpDirectory, nothing, []string{"maple", pastedPassword}, []string{argumentText}},
		{"another flag", setUpDirectory, nothing, []string{"maple", "--password=" + pastedPassword}, []string{argumentText}},
		{"a password that looks like a flag", setUpDirectory, nothing, []string{"-" + pastedPassword}, []string{argumentText}},
		{"a username like a flag that no user has", setUpDirectory, nothing, []string{"--", "-maple"}, []string{unknownText}},
		{"a mistyped folder", setUpDirectory, nothing, []string{"maple", "--data-dir", filepath.Join(startedDirectory, "mistyped", "data")}, []string{"mistyped/data doesn't exist"}},
		{"an older main database", setUpDirectory, execute(forgetNewestVersion), []string{"maple"}, []string{"older than this program's", "start this version of the hub once first"}},
		{"a newer main database", setUpDirectory, execute(addNewerVersion), []string{"maple"}, []string{"newer than this program's"}},
	} {
		for _, commandName := range []string{"reset-password", "reset-second-factor"} {
			test.Run(testCase.name+" "+commandName, func(test *testing.T) {
				dataDirectory := copyDataDirectory(test, testCase.startDirectory)
				testCase.prepare(test, dataDirectory)
				wantTexts := append([]string{"elohim-hub login " + commandName + ": "}, testCase.wantTexts...)
				message := checkRefusal(test, dataDirectory, []string{filepath.Dir(dataDirectory), filepath.Dir(startedDirectory)},
					append([]string{"login", commandName}, testCase.arguments...), wantTexts)
				if strings.Contains(message, pastedPassword) {
					test.Errorf("standard error %q repeats what was typed", message)
				}
			})
		}
	}
}

// Decisions: a username that begins with a hyphen can be given after "--", and the help
// says so without doing anything.
func TestLoginResetTakesEveryUsername(test *testing.T) {
	dataDirectory := startedDataDirectory(test)
	useMainDatabase(test, dataDirectory, func(mainDatabase *sql.DB) {
		accountstest.AddUser(test, mainDatabase, "-maple", accounts.RoleViewer)
	})
	for _, commandName := range []string{"reset-password", "reset-second-factor"} {
		help := startProcess(test, []string{"login", commandName, "-help"})
		if exitCode := help.wait(test); exitCode != 0 || !strings.Contains(help.standardError.String(), "Put -- before a username that begins with a hyphen.") {
			test.Errorf("%s -help: exit code %d, want 0 and how to give every username; stderr:\n%s", commandName, exitCode, help.standardError)
		}
		command := startProcess(test, []string{"login", commandName, "--", "-maple", "--data-dir", dataDirectory})
		if exitCode := command.wait(test); exitCode != 0 || !strings.Contains(command.standardOutput.String(), "-maple (Viewer)") {
			test.Errorf("%s: exit code %d, want 0; stderr:\n%s", commandName, exitCode, command.standardError)
		}
	}
}

// AC-12: with a database that another program keeps locked, the commands give up after a
// few seconds, say so and change nothing.
func TestLoginResetsGiveUpOnALockedDatabase(test *testing.T) {
	dataDirectory := startedDataDirectory(test)
	addAdmin(test, dataDirectory)
	useMainDatabase(test, dataDirectory, func(mainDatabase *sql.DB) {
		mainDatabase.SetMaxOpenConns(1) // it holds the lock until it's closed
		if _, lockError := mainDatabase.ExecContext(context.Background(), "BEGIN IMMEDIATE"); lockError != nil {
			test.Fatal(lockError)
		}
		for _, commandName := range []string{"reset-password", "reset-second-factor"} {
			checkRefusal(test, dataDirectory, []string{dataDirectory}, []string{"login", commandName, "admin"}, []string{"databases locked", "try again", "stop the hub first"})
		}
	})
}

// checkUnprinted checks that a reset of the admin's password that couldn't be printed says
// so on standard error, without the password, and that the one from before is replaced.
func checkUnprinted(test *testing.T, dataDirectory string, exitCode int, message string) {
	test.Helper()
	if exitCode != 1 || !strings.Contains(message, "the old password of admin no longer works") || !strings.Contains(message, "Run the command again") {
		test.Errorf("exit code %d and standard error %q, want 1, and that the old password no longer works", exitCode, message)
	}
	if regexp.MustCompile(`[a-z2-7]{4}(-[a-z2-7]{4}){3}`).MatchString(message) {
		test.Error("standard error has the temporary password")
	}
	if resets := auditRecordsOf(test, dataDirectory, "password.reset"); len(resets) != 1 {
		test.Errorf("audited resets %+v, want one", resets)
	}
}

// Decisions: a temporary password that can't be printed, on a full disk or into a pipe
// that nobody reads any more, is stored all the same. The command fails and says so. The
// first case runs it in the test's process.
func TestATemporaryPasswordThatCannotBePrinted(test *testing.T) {
	startedDirectory := startedDataDirectory(test)
	addAdmin(test, startedDirectory)

	test.Run("a full disk", func(test *testing.T) {
		dataDirectory := copyDataDirectory(test, startedDirectory)
		var standardError bytes.Buffer
		exitCode := run(context.Background(), []string{"login", "reset-password", "admin", "--data-dir", dataDirectory}, func(string) string { return "" }, failingWriter{}, &standardError)
		checkUnprinted(test, dataDirectory, exitCode, standardError.String())
	})
	test.Run("a broken pipe", func(test *testing.T) {
		dataDirectory := copyDataDirectory(test, startedDirectory)
		reader, writer, pipeError := os.Pipe()
		if pipeError != nil {
			test.Fatal(pipeError)
		}
		if closeError := reader.Close(); closeError != nil {
			test.Fatal(closeError)
		}
		exitCode, message := runWithOutput(test, dataDirectory, writer)
		if closeError := writer.Close(); closeError != nil {
			test.Fatal(closeError)
		}
		checkUnprinted(test, dataDirectory, exitCode, message)
	})
	// Nothing would fail there, and nobody would see it, so nothing is changed.
	test.Run("a discarded output", func(test *testing.T) {
		dataDirectory := copyDataDirectory(test, startedDirectory)
		exitCode, message := runWithOutput(test, dataDirectory, nil)
		if exitCode != 1 || !strings.Contains(message, "nobody would see the temporary password\nNothing was changed.") {
			test.Errorf("exit code %d and standard error %q, want 1 and that nothing was changed", exitCode, message)
		}
		if resets := auditRecordsOf(test, dataDirectory, "password.reset"); len(resets) != 0 {
			test.Errorf("audited resets %+v, want none", resets)
		}
	})
}

// runWithOutput resets the admin's password with standardOutput as the command's, or the
// null device if it's nil, and returns the exit code and what is on standard error.
func runWithOutput(test *testing.T, dataDirectory string, standardOutput io.Writer) (exitCode int, message string) {
	test.Helper()
	executable, executableError := os.Executable()
	if executableError != nil {
		test.Fatal(executableError)
	}
	commandContext, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	//nolint:gosec // G204: the "variable" is this test binary, re-run as the hub (see TestMain), and the arguments are the test's own.
	command := exec.CommandContext(commandContext, executable, "login", "reset-password", "admin", "--data-dir", dataDirectory)
	command.Env = []string{runMainVariable + "=1"}
	var standardError bytes.Buffer
	command.Stdout, command.Stderr = standardOutput, &standardError
	runError := command.Run()
	if _, isExitError := errors.AsType[*exec.ExitError](runError); runError != nil && !isExitError {
		test.Fatal(runError)
	}
	return command.ProcessState.ExitCode(), standardError.String()
}
