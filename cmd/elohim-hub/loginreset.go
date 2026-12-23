package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"elohim/internal/hub"
	"elohim/internal/hub/accounts"
)

// The commands that let a user back in, as they are typed.
const (
	resetPasswordCommand     = "login reset-password"
	resetSecondFactorCommand = "login reset-second-factor"
)

// waitHint is the last thing that both commands print: whoever forgot a password has
// often failed so many times that signing in has to wait, and a reset doesn't end that.
const waitHint = `If signing in has to wait after too many failed attempts, "login allow" gets your address past the wait. The sign-in page shows the address.`

// messageWidth is how many characters a printed line has at most, unless one word is
// longer.
const messageWidth = 78

// roleNames are the roles as the user reads them.
var roleNames = map[accounts.Role]string{accounts.RoleAdmin: "Admin", accounts.RoleOperator: "Operator", accounts.RoleViewer: "Viewer"}

// resetPassword is the command "login reset-password", with arguments after its name.
// It returns the exit code: 0 once the temporary password is printed (or for -help) and 1
// for an error, also if the password is reset but couldn't be printed, which it says on
// standardError. The temporary password goes to standardOutput and nowhere else.
func resetPassword(ctx context.Context, arguments []string, lookupEnvironment func(string) string, standardOutput, standardError io.Writer) int {
	config, exitCode, isLoaded := loadResetConfig(resetPasswordCommand, arguments, lookupEnvironment, standardError)
	if !isLoaded {
		return exitCode
	}
	if isDiscarded(standardOutput) {
		writeStandardError(standardError, "elohim-hub login reset-password: standard output is closed or discarded, so nobody would see the temporary password\nNothing was changed.\n")
		return 1
	}
	// Otherwise a broken pipe ends the program before it can say so.
	signal.Ignore(syscall.SIGPIPE)
	defer signal.Reset(syscall.SIGPIPE)
	reset, resetError := hub.ResetPassword(ctx, config, slog.New(slog.NewTextHandler(standardError, nil)))
	if resetError != nil {
		return reportFailedReset(resetPasswordCommand, config, resetError, standardError)
	}
	if _, printError := io.WriteString(standardOutput, passwordMessage(reset)); printError != nil {
		writeStandardError(standardError, fmt.Sprintf(
			"elohim-hub login reset-password: the old password of %s no longer works, but printing the temporary one failed: %v\nRun the command again for another one.\n",
			reset.User.Username, printError))
		return 1
	}
	return 0
}

// resetSecondFactor is the command "login reset-second-factor", with arguments after its
// name. It returns the exit code: 0 once the second factor is off (or for -help) and 1 for
// an error. What resets nothing writes nothing to standardOutput.
func resetSecondFactor(ctx context.Context, arguments []string, lookupEnvironment func(string) string, standardOutput, standardError io.Writer) int {
	config, exitCode, isLoaded := loadResetConfig(resetSecondFactorCommand, arguments, lookupEnvironment, standardError)
	if !isLoaded {
		return exitCode
	}
	reset, resetError := hub.ResetSecondFactor(ctx, config, slog.New(slog.NewTextHandler(standardError, nil)))
	if resetError != nil {
		return reportFailedReset(resetSecondFactorCommand, config, resetError, standardError)
	}
	if _, printError := io.WriteString(standardOutput, secondFactorMessage(reset)); printError != nil {
		writeStandardError(standardError, fmt.Sprintf("elohim-hub login reset-second-factor: the second factor of %s is off and all sessions have ended, but printing that failed: %v\n",
			reset.User.Username, printError))
		return 1
	}
	return 0
}

// passwordMessage returns what resetPassword prints. The temporary password is on a line of
// its own.
func passwordMessage(reset accounts.PasswordReset) string {
	username := reset.User.Username
	nextSteps := " and then for a new one."
	if reset.IsSecondFactorOn {
		nextSteps = ", then for a code from the authenticator app or a recovery code, as before, and then for a new password."
	} else if reset.User.Role != accounts.RoleViewer {
		nextSteps = ", then for a new one, and then leads to setting up a second factor."
	}
	return inParagraphs(
		fmt.Sprintf("The password of %s (%s) is reset. The temporary password is", username, roleNames[reset.User.Role]),
		reset.TemporaryPassword,
		fmt.Sprintf("It is valid for one hour. The old password no longer works, and all sessions of %s have ended.", username),
		"The next sign-in asks for the temporary password"+nextSteps,
		waitHint,
	)
}

// secondFactorMessage returns what resetSecondFactor prints.
func secondFactorMessage(reset accounts.SecondFactorReset) string {
	username := reset.User.Username
	outcome := "is removed, with its recovery codes"
	if reset.WasOffAlready {
		outcome = "was off already"
	}
	nextSteps := fmt.Sprintf("The password alone signs %s in now.", username)
	isRequired := reset.User.Role != accounts.RoleViewer
	switch {
	case isRequired && reset.IsPasswordTemporary:
		nextSteps = "The next sign-in asks for the temporary password, within its hour, then for a new one, and then leads to setting up a new second factor."
	case isRequired:
		// The warning is only for here: with a temporary password, the one that somebody
		// else may know no longer works.
		nextSteps = "The next sign-in asks for the password and then leads to setting up a new second factor." +
			` Until you have set up a new one, the password alone is enough to do that, so sign in now. If somebody else may know the password, run "login reset-password" first.`
	case reset.IsPasswordTemporary:
		nextSteps = "The next sign-in asks for the temporary password, within its hour, and then for a new one."
	}
	return inParagraphs(
		fmt.Sprintf("The second factor of %s (%s) %s. All sessions of %s have ended.", username, roleNames[reset.User.Role], outcome, username),
		nextSteps,
		waitHint,
	)
}

// inParagraphs returns the texts with an empty line between them, in lines of up to
// messageWidth characters.
func inParagraphs(texts ...string) string {
	var message strings.Builder
	for textIndex, text := range texts {
		if textIndex > 0 {
			message.WriteString("\n\n")
		}
		lineWidth := 0
		for _, word := range strings.Fields(text) {
			switch {
			case lineWidth > 0 && lineWidth+1+len(word) > messageWidth:
				message.WriteString("\n")
				lineWidth = 0
			case lineWidth > 0:
				message.WriteString(" ")
				lineWidth++
			}
			message.WriteString(word)
			lineWidth += len(word)
		}
	}
	message.WriteString("\n")
	return message.String()
}

// loadResetConfig returns the configuration of the command. If there is none, isLoaded is
// false and exitCode is the command's, which has said why on standardError.
func loadResetConfig(
	commandName string, arguments []string, lookupEnvironment func(string) string, standardError io.Writer,
) (config hub.LoginResetConfig, exitCode int, isLoaded bool) {
	config, configError := hub.LoadLoginResetConfig(commandName, arguments, lookupEnvironment, standardError)
	if errors.Is(configError, flag.ErrHelp) {
		return hub.LoginResetConfig{}, 0, false
	}
	if configError != nil {
		writeStandardError(standardError, fmt.Sprintf("elohim-hub %s: %v\n", commandName, configError))
		return hub.LoginResetConfig{}, 1, false
	}
	return config, 0, true
}

// reportFailedReset says on standardError why the command reset nothing, and returns the
// exit code. It doesn't repeat what was given as the username, which may be a password.
func reportFailedReset(commandName string, config hub.LoginResetConfig, resetError error, standardError io.Writer) int {
	reason := resetError.Error()
	if unknownUserError, isUnknown := errors.AsType[*accounts.UnknownUserError](resetError); isUnknown {
		switch {
		case len(unknownUserError.Usernames) == 0:
			reason = "the hub isn't set up yet, so it has no users"
		case config.Username == "":
			reason = "name one of the hub's users:\n  " + strings.Join(unknownUserError.Usernames, "\n  ")
		default:
			reason = "no user has this username. The hub's users are:\n  " + strings.Join(unknownUserError.Usernames, "\n  ")
		}
	}
	writeStandardError(standardError, fmt.Sprintf("elohim-hub %s: %s\nNothing was changed.\n", commandName, reason))
	return 1
}

// isDiscarded says whether what is written to output goes nowhere without an error: it's
// the null device, which Go's runtime also opens in place of a closed standard output.
func isDiscarded(output io.Writer) bool {
	file, isFile := output.(*os.File)
	if !isFile {
		return false
	}
	outputDetails, outputError := file.Stat()
	nullDetails, nullError := os.Stat(os.DevNull)
	// If one can't be looked at, writing says whether it works.
	return outputError == nil && nullError == nil && os.SameFile(outputDetails, nullDetails)
}
