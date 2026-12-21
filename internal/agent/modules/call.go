package modules

import (
	"context"
	"log/slog"
	"time"
)

// ending is how a call to a module ended, as the host saw it. The module's
// own error is beside it, opaque: the host never inspects it with errors.Is
// or errors.As, nor formats it, since its methods are the module's code and
// would run outside the call's deadline and recovery.
type ending int

const (
	// callReturned is a call that returned in time, its error the module's.
	callReturned ending = iota
	// callLate is a call that returned within the grace after its
	// deadline: it fails with a timeout, and its module goes on.
	callLate
	// callAbandoned is a call that didn't return within the grace: its
	// module is failed (ReasonTimedOut).
	callAbandoned
	// callPanicked is a call that panicked: its module is failed
	// (ReasonPanicked).
	callPanicked
)

// failure returns the reason a call that ended so fails its module, or ""
// when it doesn't.
func (ending ending) failure() Reason {
	switch ending {
	case callAbandoned:
		return ReasonTimedOut
	case callPanicked:
		return ReasonPanicked
	}
	return ""
}

// outcome is how a call to a module ended.
type outcome[TResult any] struct {
	result    TResult
	callError error
	// hasPanicked says the call panicked, with panicText its value as
	// logged.
	hasPanicked bool
	panicText   string
}

// startCall runs function in a goroutine of its own, recovering a panic, and
// returns where its outcome arrives. The channel holds it, so the goroutine
// ends without anyone receiving. The panic value is formatted there too: its
// String or Error method is the module's code, so the call's deadline covers
// it like the rest.
//
// The owner of the goroutine is whoever waits for the outcome with
// awaitCall. When awaitCall abandons the call, nobody waits for it any more:
// Go can't stop a goroutine, so a module call that ignores its context runs
// on, its outcome discarded. This is the one written exception to
// quality.md §7 (spec m1/module-sdk, "an abandoned call"); the module is
// failed, so a new one only comes with a new revision of its settings.
func startCall[TResult any](ctx context.Context, function func(context.Context) (TResult, error)) <-chan outcome[TResult] {
	outcomes := make(chan outcome[TResult], 1)
	go func() {
		var ended outcome[TResult]
		defer func() {
			if recovered := recover(); recovered != nil {
				ended.hasPanicked = true
				ended.panicText = loggedText(recovered)
			}
			outcomes <- ended
		}()
		ended.result, ended.callError = function(ctx)
	}()
	return outcomes
}

// awaitCall waits for a call's outcome until ctx ends, then for gracePeriod
// more. isLate says the outcome came only after ctx had ended; isAbandoned
// that it didn't come at all.
func awaitCall[TResult any](ctx context.Context, outcomes <-chan outcome[TResult]) (ended outcome[TResult], isLate, isAbandoned bool) {
	select {
	case ended = <-outcomes:
		// One that came as ctx ended is late too: out of process, a call
		// returns as its context ends, whether or not the module would have.
		return ended, hasEnded(ctx), false
	case <-ctx.Done():
	}
	grace := time.NewTimer(gracePeriod)
	defer grace.Stop()
	select {
	case ended = <-outcomes:
		return ended, true, false
	case <-grace.C:
		return ended, true, true
	}
}

// hasEnded reports whether ctx has ended, or its deadline has passed: its Err
// says so only once its timer has run, and out of process gRPC in the module's
// process, which has the same deadline, can end a hung call just before that.
func hasEnded(ctx context.Context) bool {
	deadline, hasDeadline := ctx.Deadline()
	return ctx.Err() != nil || (hasDeadline && !time.Now().Before(deadline))
}

// callModule calls function, a call to the module moduleID's method, with a
// deadline of timeout, and contains what it does wrong. The call's context
// comes from lifetime, the host's, which ends as the agent shuts down; no
// caller's context reaches it, so a caller that gives up never fails a
// module, which gets its whole deadline.
//
// ending says how the call ended; a panic or an abandoned call is logged.
// moduleError is the module's own error, set only for callReturned: treat it
// as opaque (compare it with nil, nothing more), and don't log it or pass it
// on, since it may quote the config.
func callModule[TResult any](
	lifetime context.Context, logger *slog.Logger, moduleID, method string, timeout time.Duration,
	function func(context.Context) (TResult, error),
) (result TResult, ended ending, moduleError error) {
	callContext, cancelCall := context.WithTimeout(lifetime, timeout)
	defer cancelCall()
	finished, isLate, isAbandoned := awaitCall(callContext, startCall(callContext, function))
	switch {
	case isAbandoned:
		logger.Error("a module's call didn't return within a second of its deadline: abandoned, and the module failed",
			"module", moduleID, "method", method)
		return result, callAbandoned, nil
	case finished.hasPanicked:
		logPanic(logger, moduleID, method, finished.panicText)
		return result, callPanicked, nil
	case isLate:
		return result, callLate, nil
	}
	return finished.result, callReturned, finished.callError
}

// logPanic logs a module's panic, with its value, already cut to
// maximumLoggedTextBytes, as a structured field: the module chooses it.
func logPanic(logger *slog.Logger, moduleID, method, panicText string) {
	logger.Error("a module panicked: the module failed", "module", moduleID, "method", method, "panic", panicText)
}
