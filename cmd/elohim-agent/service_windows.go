package main

import (
	"context"
	"log/slog"
	"os"
	"sync/atomic"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/eventlog"
)

// Only the installation on GitHub's Windows machine tests this file
// (internal/hub/bundles/installation_windows_test.go), and only as a whole: it
// takes a real service. Keep it to what only Windows can do, and the rest in
// service.go and eventlog.go.

// serviceName names the service and its source in the Event Log, as the
// installer registers both.
const serviceName = "elohim-agent"

// This doesn't compile if a value copied into service.go isn't Windows' own:
// the index is then not 0.
var _ = [1]struct{}{}[(stopControl^uint32(svc.Stop))|(shutdownControl^uint32(svc.Shutdown))|
	(startPendingState^uint32(svc.StartPending))|(stopPendingState^uint32(svc.StopPending))|(runningState^uint32(svc.Running))|
	(acceptStop^uint32(svc.AcceptStop))|(acceptShutdown^uint32(svc.AcceptShutdown))]

// runAsWindowsService runs the run command, with arguments after its name,
// as a Windows service if the service manager started this process, and
// returns the exit code once the service has stopped. isService is false, and
// nothing has run, in any other process.
func runAsWindowsService(arguments []string) (exitCode int, isService bool) {
	// For what can't go to the Event Log. Windows drops it when this is a
	// service.
	fallbackLogger := slog.New(newJSONHandler(os.Stdout))
	isService, detectError := svc.IsWindowsService()
	if detectError != nil {
		fallbackLogger.Warn("can't tell whether this is a Windows service; running as a command", "error", detectError)
	}
	if !isService {
		return 0, false
	}

	logger := fallbackLogger
	// Windows also opens a source that isn't registered.
	eventLog, openError := eventlog.Open(serviceName)
	if openError != nil {
		fallbackLogger.Error("opening the Event Log failed; running without a log", "error", openError)
	} else {
		// The process ends here, so a failed close loses nothing.
		defer func() { _ = eventLog.Close() }()
		logger = slog.New(newEventHandler(eventLog.Info, eventLog.Warning, eventLog.Error))
	}

	handler := &serviceHandler{runAgent: func(ctx context.Context, notifyListening func()) int {
		return runAgent(ctx, arguments, os.Getenv, logger, os.Stderr, builtInModules, notifyListening)
	}}
	handler.exitCode.Store(1)
	if serviceError := svc.Run(serviceName, handler); serviceError != nil {
		logger.Error("running as a Windows service failed", "error", serviceError)
	}
	return int(handler.exitCode.Load()), true
}

// serviceHandler is the agent's svc.Handler.
type serviceHandler struct {
	// runAgent is the run command with everything but what runService gives
	// it.
	runAgent func(ctx context.Context, notifyListening func()) int
	// exitCode is 1 until the agent has ended after a requested stop, since
	// svc.Run also returns when Windows refuses a status.
	exitCode atomic.Uint32
}

// Execute runs the agent until the service manager asks it to stop. When it
// returns, svc reports "stopped", so an agent that ended by itself exits the
// process in runService instead.
func (handler *serviceHandler) Execute(_ []string, requests <-chan svc.ChangeRequest, statuses chan<- svc.Status) (bool, uint32) {
	//nolint:gosec // G115: an exit code, 0 or a small positive number.
	exitCode := uint32(runService(requests,
		func(request svc.ChangeRequest) uint32 { return uint32(request.Cmd) },
		func(status serviceStatus) {
			statuses <- svc.Status{
				State: svc.State(status.state), Accepts: svc.Accepted(status.acceptedControls), WaitHint: status.waitHintMilliseconds,
			}
		},
		os.Exit, handler.runAgent))
	handler.exitCode.Store(exitCode)
	return true, exitCode
}
