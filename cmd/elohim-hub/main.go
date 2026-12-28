// Command elohim-hub is the central Elohim server: API, web UI, storage and
// the agent manager. Without a command it runs the hub; its configuration is
// ELOHIM_* environment variables or the matching flags (elohim-hub -help), and
// its logs are JSON lines on stdout. "elohim-hub tls reset" replaces the hub's
// TLS certificate and its key, and "elohim-hub login allow" lets an address sign
// in in spite of too many failed attempts. "elohim-hub login reset-password" and
// "elohim-hub login reset-second-factor" let a user back in who has lost one of these.
// "elohim-hub restore" puts a backup in the place of the hub's data, or goes back to the data from
// before an update, and lists what there is.
// All of them write plain text (elohim-hub tls reset -help, for example).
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
	"runtime/debug"
	"strings"
	"syscall"

	"elohim/internal/hub"
	"elohim/internal/hub/accounts"
)

const (
	// memoryLimitVariable is Go's own variable for the limit that limitMemory sets.
	memoryLimitVariable = "GOMEMLIMIT"
	// memoryLimitBytes is what limitMemory sets. The hub normally uses far less,
	// about 31 MiB when idle.
	memoryLimitBytes = 400 << 20
)

const usage = `Usage:
  elohim-hub --data-dir <folder>
      Run the hub.
  elohim-hub tls reset --data-dir <folder>
      Replace the hub's TLS certificate and its key, for example because the
      key may have leaked. Run it on the hub's machine, with the hub's settings
      for its data folder and its master key file. The hub may be running, but
      uses the new certificate only from its next start.
  elohim-hub login allow <address> --data-dir <folder>
      Let sign-ins from one IP address skip the wait after too many failed ones,
      for a short time. The sign-in page shows the address to allow. Run it on
      the hub's machine, while the hub runs, with the hub's setting for its data
      folder.
  elohim-hub restore <name> --data-dir <folder>
      Put a backup in the place of the hub's data, or the data from before an
      update of the hub, or the data that the last restore replaced, whose name
      is replaced-data. Without a name, list them.
      Run it on the hub's machine, with the hub's settings for its folders and
      its master key file. The hub has to be stopped, but not for the list. If
      the data needs another master key than the hub's, the command asks for
      it and doesn't show it. It can also read the key from a file or a pipe on
      standard input, which with Docker takes "docker compose run --rm -T".
      Don't type the key then: with -T, what you type is shown.
  elohim-hub restore --delete-replaced --data-dir <folder>
      Delete the data that the last restore replaced. The hub has to be stopped.
  elohim-hub login reset-password <username> --data-dir <folder>
      Give a user a temporary password, which is valid for one hour and leads
      to choosing a new one. All their sessions end. Their second factor stays.
  elohim-hub login reset-second-factor <username> --data-dir <folder>
      Remove a user's authenticator and recovery codes. All their sessions end.
      Their password stays.

Run the last two on the hub's machine, with the hub's setting for its data
folder. The hub may be running. Without a username they list the hub's users.

Every flag for a setting is also an ELOHIM_* variable: elohim-hub -help,
elohim-hub tls reset -help, or elohim-hub login allow -help, for example.
`

// resetMessage is what a reset prints, with the new fingerprint for %s.
const resetMessage = `The hub has a new TLS certificate. Its SHA-256 fingerprint is

%s

The hub uses it from its next start. If it is running, restart it.

If the old certificate's key may have leaked, also remove the exception for the
old certificate from every browser that stored one. The reset doesn't revoke
the old certificate: a browser that accepted it goes on trusting it until it
runs out.
`

// allowMessage is what "login allow" prints, with the address for %s, the minutes
// that the allowance lasts and the failures that end it.
const allowMessage = `Sign-ins from %s don't have to wait for the next %d minutes. That
ends early with the first one that succeeds, or after %d that fail.

The username, the password and, for a user with a second factor, a code are
still needed. To start afresh, run this again.
`

func main() {
	os.Exit(runProcess())
}

// runProcess is main without os.Exit, so deferred cleanup runs before the exit.
func runProcess() int {
	signalContext, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stopSignals()
	return run(signalContext, os.Args[1:], os.Getenv, os.Stdout, os.Stderr)
}

// run runs the command in arguments, or the hub if they start with a flag or
// there are none, until it ends or ctx is cancelled, and returns the exit code.
// What isn't a command never starts the hub.
func run(ctx context.Context, arguments []string, lookupEnvironment func(string) string, standardOutput, standardError io.Writer) int {
	if len(arguments) == 0 || strings.HasPrefix(arguments[0], "-") {
		return runHub(ctx, arguments, lookupEnvironment, standardOutput, standardError)
	}
	if len(arguments) >= 2 && arguments[0] == "tls" && arguments[1] == "reset" {
		return resetTLSCertificate(ctx, arguments[2:], lookupEnvironment, standardOutput, standardError)
	}
	if len(arguments) >= 2 && arguments[0] == "login" && arguments[1] == "allow" {
		return allowSignIns(ctx, arguments[2:], lookupEnvironment, standardOutput, standardError)
	}
	if len(arguments) >= 2 && arguments[0] == "login" && arguments[1] == "reset-password" {
		return resetPassword(ctx, arguments[2:], lookupEnvironment, standardOutput, standardError)
	}
	if len(arguments) >= 2 && arguments[0] == "login" && arguments[1] == "reset-second-factor" {
		return resetSecondFactor(ctx, arguments[2:], lookupEnvironment, standardOutput, standardError)
	}
	if arguments[0] == "restore" {
		return runRestore(ctx, arguments[1:], lookupEnvironment, os.Stdin, standardOutput, standardError)
	}
	// It doesn't repeat the arguments: people paste passwords into the wrong place.
	writeStandardError(standardError, "elohim-hub: unknown command: run the hub with flags only, or give one of the commands below\n\n"+usage)
	return 2
}

// runHub runs the hub with the flags in arguments, and returns the exit code:
// 0 after a requested stop (or -help) and 1 for an error.
func runHub(ctx context.Context, arguments []string, lookupEnvironment func(string) string, standardOutput, standardError io.Writer) int {
	limitMemory(lookupEnvironment)
	config, configError := hub.LoadConfig(arguments, lookupEnvironment, standardError)
	if errors.Is(configError, flag.ErrHelp) {
		writeStandardError(standardError, "\n"+usage)
		return 0
	}
	if configError != nil {
		slog.New(slog.NewJSONHandler(standardOutput, nil)).Error("invalid configuration", "error", configError)
		return 1
	}

	logger := slog.New(slog.NewJSONHandler(standardOutput, &slog.HandlerOptions{Level: config.LogLevel}))
	if runError := hub.Run(ctx, config, logger); runError != nil {
		logger.Error("hub stopped with an error", "error", runError)
		return 1
	}
	logger.Info("hub stopped")
	return 0
}

// limitMemory has Go's garbage collector keep the program below
// memoryLimitBytes if it can, unless memoryLimitVariable already sets a limit.
//
// By default the collector lets as much garbage pile up as there is memory in
// use, so clients that keep replacing their requests would take the hub far above
// what it uses. ARCHITECTURE §9.7 has the peak with this limit. A hub that really
// needs more still gets it, but spends processor time on collecting.
func limitMemory(lookupEnvironment func(string) string) {
	if lookupEnvironment(memoryLimitVariable) == "" {
		debug.SetMemoryLimit(memoryLimitBytes)
	}
}

// resetTLSCertificate is the command "tls reset", with arguments after its
// name. It returns the exit code: 0 after a reset (or -help) and 1 for an
// error. What isn't a reset writes nothing to standardOutput.
func resetTLSCertificate(ctx context.Context, arguments []string, lookupEnvironment func(string) string, standardOutput, standardError io.Writer) int {
	config, configError := hub.LoadTLSResetConfig(arguments, lookupEnvironment, standardError)
	if errors.Is(configError, flag.ErrHelp) {
		return 0
	}
	if configError != nil {
		writeStandardError(standardError, fmt.Sprintf("elohim-hub tls reset: %v\n", configError))
		return 1
	}
	fingerprint, resetError := hub.ResetTLSCertificate(ctx, config, slog.New(slog.NewTextHandler(standardError, nil)))
	if resetError != nil {
		writeStandardError(standardError, fmt.Sprintf("elohim-hub tls reset: %v\nThe hub's certificate wasn't changed.\n", resetError))
		return 1
	}
	if _, printError := fmt.Fprintf(standardOutput, resetMessage, fingerprint); printError != nil {
		writeStandardError(standardError, fmt.Sprintf("elohim-hub tls reset: the hub has a new TLS certificate, with the fingerprint %s, but printing that failed: %v\n",
			fingerprint, printError))
		return 1
	}
	return 0
}

// allowSignIns is the command "login allow", with arguments after its name. It
// returns the exit code: 0 once sign-ins from the address are allowed (or -help)
// and 1 for an error. What allows nothing writes nothing to standardOutput.
func allowSignIns(ctx context.Context, arguments []string, lookupEnvironment func(string) string, standardOutput, standardError io.Writer) int {
	config, configError := hub.LoadLoginAllowConfig(arguments, lookupEnvironment, standardError)
	if errors.Is(configError, flag.ErrHelp) {
		return 0
	}
	if configError != nil {
		writeStandardError(standardError, fmt.Sprintf("elohim-hub login allow: %v\n", configError))
		return 1
	}
	if allowError := hub.AllowSignIns(ctx, config, slog.New(slog.NewTextHandler(standardError, nil))); allowError != nil {
		writeStandardError(standardError, fmt.Sprintf("elohim-hub login allow: %v\nNo address was allowed.\n", allowError))
		return 1
	}
	_, printError := fmt.Fprintf(standardOutput, allowMessage, config.Address, int(accounts.AllowanceLifetime.Minutes()), accounts.MaximumAllowanceFailures)
	if printError != nil {
		writeStandardError(standardError, fmt.Sprintf("elohim-hub login allow: sign-ins from %s are allowed, but printing that failed: %v\n", config.Address, printError))
		return 1
	}
	return 0
}

func writeStandardError(standardError io.Writer, text string) {
	// Nothing can be done about a failed write to standard error.
	_, _ = io.WriteString(standardError, text)
}
