// Command elohim-hub is the central Elohim server: API, web UI, storage and
// the agent manager. Without a command it runs the hub; its configuration is
// ELOHIM_* environment variables or the matching flags (elohim-hub -help), and
// its logs are JSON lines on stdout. "elohim-hub tls reset" replaces the hub's
// TLS certificate and its key, and writes plain text (elohim-hub tls reset
// -help).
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
)

const usage = `Usage:
  elohim-hub --data-dir <folder>
      Run the hub.
  elohim-hub tls reset --data-dir <folder>
      Replace the hub's TLS certificate and its key, for example because the
      key may have leaked. Run it on the hub's machine, with the hub's settings
      for its data folder and its master key file. The hub may be running, but
      uses the new certificate only from its next start.

Every flag is also an ELOHIM_* variable: elohim-hub -help, or
elohim-hub tls reset -help.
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
	writeStandardError(standardError, fmt.Sprintf("elohim-hub: unknown command %q\n\n%s", strings.Join(arguments, " "), usage))
	return 2
}

// runHub runs the hub with the flags in arguments, and returns the exit code:
// 0 after a requested stop (or -help) and 1 for an error.
func runHub(ctx context.Context, arguments []string, lookupEnvironment func(string) string, standardOutput, standardError io.Writer) int {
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

func writeStandardError(standardError io.Writer, text string) {
	// Nothing can be done about a failed write to standard error.
	_, _ = io.WriteString(standardError, text)
}
