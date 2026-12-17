// Command elohim-hub is the central Elohim server: API, web UI, storage and
// the agent manager. Configuration is ELOHIM_* environment variables or the
// matching flags (elohim-hub -help); logs are JSON lines on stdout.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"elohim/internal/hub"
)

func main() {
	os.Exit(run())
}

// run is main without os.Exit, so deferred cleanup runs before the exit.
func run() int {
	signalContext, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stopSignals()

	config, configError := hub.LoadConfig(os.Args[1:], os.Getenv, os.Stderr)
	if errors.Is(configError, flag.ErrHelp) {
		return 0
	}
	if configError != nil {
		slog.New(slog.NewJSONHandler(os.Stdout, nil)).Error("invalid configuration", "error", configError)
		return 1
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: config.LogLevel}))
	if runError := hub.Run(signalContext, config, logger); runError != nil {
		logger.Error("hub stopped with an error", "error", runError)
		return 1
	}
	logger.Info("hub stopped")
	return 0
}
