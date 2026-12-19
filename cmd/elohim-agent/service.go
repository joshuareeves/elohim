package main

import "context"

// Values of winsvc.h that the service needs. golang.org/x/sys/windows/svc has
// them too, but only builds on Windows, and this file is tested on Linux. The
// Windows build fails if they differ (service_windows.go).
const (
	stopControl     uint32 = 1
	shutdownControl uint32 = 5

	startPendingState uint32 = 2
	stopPendingState  uint32 = 3
	runningState      uint32 = 4

	acceptStop     uint32 = 1
	acceptShutdown uint32 = 4
)

// pendingWaitHintMilliseconds is how long the service manager should expect
// a start or a stop to take. A stop gives the calls in flight 5 seconds; the
// rest is slack.
const pendingWaitHintMilliseconds uint32 = 10_000

// serviceStatus is what the service tells the service manager about itself.
type serviceStatus struct {
	// state is one of the states above.
	state uint32
	// acceptedControls are the controls the service manager may send, as a
	// sum of the accept values above; 0 for none.
	acceptedControls uint32
	// waitHintMilliseconds is how long a pending state may take; 0 in any
	// other state.
	waitHintMilliseconds uint32
}

// runService runs the agent as a Windows service. It reports start pending
// before anything else, running once the agent listens, and stop pending from
// a stop request until the agent has ended. A request to stop and the
// system's shutdown both stop the agent. controlOf returns a request's control
// code; runAgent is the run command, which returns its exit code.
//
// It returns that exit code only when a stop was requested: the caller then
// reports "stopped". When the agent ends by itself, also before it was
// running, it calls exitProcess, which must not return, with the agent's exit
// code, or 1 in place of 0. A process that ends without having reported
// "stopped" is what Windows counts as a failed service and restarts.
func runService[TRequest any](
	requests <-chan TRequest, controlOf func(TRequest) uint32, report func(serviceStatus), exitProcess func(exitCode int),
	runAgent func(ctx context.Context, notifyListening func()) int,
) int {
	// No control is accepted yet, as Microsoft asks of a service that starts.
	report(serviceStatus{state: startPendingState, waitHintMilliseconds: pendingWaitHintMilliseconds})
	agentContext, stopAgent := context.WithCancel(context.Background())
	defer stopAgent()
	listeningSignal := make(chan struct{}, 1)
	agentExitCodes := make(chan int, 1)
	go func() { agentExitCodes <- runAgent(agentContext, func() { listeningSignal <- struct{}{} }) }()

	stopRequested := false
	for {
		select {
		case <-listeningSignal:
			if !stopRequested {
				report(serviceStatus{state: runningState, acceptedControls: acceptStop | acceptShutdown})
			}
		case request := <-requests:
			// Every request is received, also while stopping: the service
			// manager waits until it is. Others, such as a question for the
			// state it already knows, need no answer.
			control := controlOf(request)
			if !stopRequested && (control == stopControl || control == shutdownControl) {
				stopRequested = true
				report(serviceStatus{state: stopPendingState, waitHintMilliseconds: pendingWaitHintMilliseconds})
				stopAgent()
			}
		case exitCode := <-agentExitCodes:
			if !stopRequested {
				exitProcess(max(exitCode, 1))
			}
			return exitCode
		}
	}
}
