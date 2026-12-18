// Command elohim-agent runs on each managed machine and serves the hub.
// "elohim-agent enroll" stores a new key with the hub's pin and a one-time
// token; "elohim-agent run" listens for the hub. Settings are
// ELOHIM_AGENT_* environment variables or the matching flags
// (elohim-agent <command> -help); logs are JSON lines on stdout.
package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"elohim/internal/agent"
)

const usage = `Usage:
  elohim-agent enroll --state-dir <folder> --hub-pin <pin> --token <token>
      Store a new key, the hub's pin and the one-time token, replacing any
      earlier enrollment.
  elohim-agent run --state-dir <folder> [--listen <host:port>] [--host-root <folder>]
      Collect the machine's metrics and listen for the hub.

Every setting is also an ELOHIM_AGENT_* variable: elohim-agent <command> -help.
`

func main() {
	signalContext, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	exitCode := run(signalContext, os.Args[1:], os.Getenv, os.Stdout, os.Stderr)
	stopSignals()
	os.Exit(exitCode)
}

// run is main without the process: it runs the command in arguments until
// it ends or ctx is cancelled, and returns the exit code.
func run(ctx context.Context, arguments []string, lookupEnvironment func(string) string, standardOutput, standardError io.Writer) int {
	if len(arguments) == 0 {
		writeUsage(standardError)
		return 2
	}
	logger := slog.New(slog.NewJSONHandler(standardOutput, &slog.HandlerOptions{Level: slog.LevelInfo}))
	switch arguments[0] {
	case "enroll":
		config, configError := agent.LoadEnrollConfig(arguments[1:], lookupEnvironment, standardError)
		if errors.Is(configError, flag.ErrHelp) {
			return 0
		}
		if configError != nil {
			logger.Error("invalid configuration", "error", configError)
			return 1
		}
		if enrollError := agent.Enroll(config); enrollError != nil {
			logger.Error("enrolling failed", "error", enrollError)
			return 1
		}
		logger.Info("enrollment stored; start or restart the agent to use it", "stateDirectory", config.StateDirectory, "hubPin", config.HubPin)
		return 0
	case "run":
		config, configError := agent.LoadRunConfig(arguments[1:], lookupEnvironment, standardError)
		if errors.Is(configError, flag.ErrHelp) {
			return 0
		}
		if configError != nil {
			logger.Error("invalid configuration", "error", configError)
			return 1
		}
		if runError := agent.Run(ctx, config, logger); runError != nil {
			logger.Error("agent stopped with an error", "error", runError)
			return 1
		}
		logger.Info("agent stopped")
		return 0
	default:
		writeUsage(standardError)
		return 2
	}
}

func writeUsage(standardError io.Writer) {
	// Nothing can be done about a failed write to standard error.
	_, _ = io.WriteString(standardError, usage)
}
