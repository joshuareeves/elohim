package modules

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"time"

	"elohim/sdk"
	"elohim/sdk/plugin"
)

// Program is a module the host runs in a process of its own, through
// sdk/plugin: an executable that serves the module with plugin.Serve, as
// "elohim-agent module <id>" does for a built-in one.
type Program struct {
	// Path is the executable's path.
	Path string
	// Arguments are its command-line arguments, without its name.
	Arguments []string
}

// Programs are the modules a host runs out of process.
type Programs struct {
	// ByID are the modules, by the ID each is registered under.
	ByID map[string]Program
	// SocketFolder is an existing folder that only the agent can write to,
	// in which each module process gets a folder for its socket
	// (plugin.Options.SocketFolder): the agent's state folder. Required
	// with any program.
	SocketFolder string
}

// The restarts of an out-of-process module. A module that fails (a call past
// its deadline, its process exiting, a failed start) is killed and started
// again after a wait: initialRestartDelay, doubling with each failure to at
// most maximumRestartDelay, and back to initialRestartDelay once it has run
// for settledRunDuration. Each wait is shortened by up to restartJitter of
// itself, so modules that fail together don't all restart together. It never
// gives up; disabling or reconfiguring the module stops it, and starts the
// waits over.
const (
	initialRestartDelay = time.Second
	maximumRestartDelay = 60 * time.Second
	settledRunDuration  = 15 * time.Second
	restartJitter       = 0.2
	// startTimeout bounds the start of a module's process and its
	// handshake, as diagnostics' self-test does.
	startTimeout = 10 * time.Second
)

// startProcess starts the module's process, within startTimeout and the
// host's lifetime (lifetime, as callModule takes it), and returns its
// client, or the reason it failed: a module that speaks no protocol version
// the agent does, or any other failure to start. The error is logged, as a
// field: it may quote what the module wrote.
func (host *Host) startProcess(lifetime context.Context, module *module) (*plugin.Client, Reason) {
	startContext, cancelStart := context.WithTimeout(lifetime, startTimeout)
	defer cancelStart()
	client, startError := plugin.Start(startContext, plugin.Options{
		ModuleID: module.id, Program: module.program.Path, Arguments: module.program.Arguments,
		SocketFolder: host.socketFolder, Logger: host.logger,
	})
	switch {
	case startError == nil:
		return client, ""
	case lifetime.Err() != nil:
		// The agent is stopping: not the module's failure, and not news.
	case errors.Is(startError, plugin.ErrVersionMismatch):
		host.logger.Error("a module speaks no module protocol version this agent does: it isn't started again until its settings change",
			"module", module.id, "reason", loggedText(startError))
		return nil, ReasonVersionMismatch
	default:
		host.logger.Error("a module's process couldn't be started or failed its handshake", "module", module.id, "reason", loggedText(startError))
	}
	return nil, ReasonHandshakeFailed
}

// failureOf returns the reason a call that ended so fails the instance's
// module: in process an abandoned or panicked call (ending.failure); out
// of process a late call too, since its process may still be running it and
// is killed and restarted.
func (instance *instance) failureOf(ended ending) Reason {
	if instance.process != nil && ended == callLate {
		return ReasonTimedOut
	}
	return ended.failure()
}

// isOversizedOutput reports whether moduleError, the error of a call to the
// instance, is out of process an answer over its size limit. The
// error then comes from sdk/plugin's client, the agent's own code, which
// builds it from the call's status code, so it may be inspected, unlike a
// module's own error in process.
func (instance *instance) isOversizedOutput(moduleError error) bool {
	return instance.process != nil && errors.Is(moduleError, sdk.ErrTooLarge)
}

// hasExited reports whether the process of a module whose event stream
// broke has ended, waiting for it up to gracePeriod: a broken connection
// arrives before go-plugin has seen the process end.
func hasExited(process *plugin.Client) bool {
	wait := time.NewTimer(gracePeriod)
	defer wait.Stop()
	select {
	case <-process.Exited():
		return true
	case <-wait.C:
		return false
	}
}

// claimProcessSlot waits until no process of the module lives and fills its
// slot (module.processSlot), which the caller empties once the process it
// starts has ended. It reports false, with the slot left alone, when waiting
// ends first or the module's generation is no longer generation. The old
// process's end is bounded: a call it's in has its deadline, and so has Kill.
func (host *Host) claimProcessSlot(waiting context.Context, module *module, generation uint64) bool {
	select {
	case module.processSlot <- struct{}{}:
	case <-waiting.Done():
		return false
	}
	host.mutex.Lock()
	isCurrent := module.generation == generation
	host.mutex.Unlock()
	if !isCurrent {
		<-module.processSlot
	}
	return isCurrent
}

// startDetectProcess starts a process for one Detect of a module that isn't
// enabled, once its old one has ended, for at most detectTimeout. It returns
// the process and the function that ends it, or the reason to report the
// module unavailable for.
func (host *Host) startDetectProcess(lifetime context.Context, module *module, generation uint64) (process *plugin.Client, end func(), failedReason string) {
	waiting, stopWaiting := context.WithTimeout(lifetime, detectTimeout)
	defer stopWaiting()
	if !host.claimProcessSlot(waiting, module, generation) {
		return nil, nil, detectTimedOutReason
	}
	process, startFailure := host.startProcess(lifetime, module)
	if startFailure != "" {
		<-module.processSlot
		return nil, nil, detectFailedReason
	}
	return process, func() {
		process.Kill()
		<-module.processSlot
	}, ""
}

// killInBackground ends a module's process in a goroutine of its own, which
// Close waits for, and then lets the next one start: Kill takes up to seconds
// for a module that doesn't stop.
// Call it only where Close can't be waiting already: with the host's mutex
// held, in an Apply, or in a goroutine Close waits for.
func (host *Host) killInBackground(module *module, process *plugin.Client) {
	host.background.Go(func() {
		process.Kill()
		<-module.processSlot
	})
}

// scheduleRestartLocked starts the wait before the failed module's next
// start, after the reason it just failed for, and returns the wait, or false
// when it isn't restarted: an in-process module, a version mismatch, or a
// host that is closing. The host's mutex must be held.
func (host *Host) scheduleRestartLocked(module *module) (time.Duration, bool) {
	if module.program == nil || module.reason == ReasonVersionMismatch || host.lifetime.Err() != nil {
		return 0, false
	}
	if !module.runningSince.IsZero() && host.now().Sub(module.runningSince) >= settledRunDuration {
		module.restartDelay = initialRestartDelay
	}
	module.runningSince = time.Time{}
	delay := jittered(module.restartDelay)
	module.restartDelay = min(2*module.restartDelay, maximumRestartDelay)
	stopRestart := make(chan struct{})
	module.stopRestart = stopRestart
	generation := module.generation
	// Started here, not in the goroutine, so the wait is under way when the
	// failure is recorded.
	wait := host.startRestartWait(delay)
	host.background.Go(func() {
		select {
		case <-stopRestart:
			wait.Stop()
			return
		case <-host.lifetime.Done():
			wait.Stop()
			return
		case <-wait.C:
		}
		host.restart(module, generation)
	})
	return delay, true
}

// restart starts the module again, as configuring with the config the host
// holds, unless it changed since it failed in generation (disabled,
// reconfigured) or the host is closing. It counts as running only once
// Configure has succeeded and its event stream is open again.
func (host *Host) restart(module *module, generation uint64) {
	host.mutex.Lock()
	if module.generation != generation || host.lifetime.Err() != nil {
		host.mutex.Unlock()
		return
	}
	module.stopRestart = nil
	module.state = StateConfiguring
	module.reason = ""
	module.generation++
	pending := configuration{module: module, generation: module.generation, config: module.config}
	host.mutex.Unlock()
	host.configure(pending)
}

// jittered returns delay shortened by up to restartJitter of itself, but
// never below initialRestartDelay.
func jittered(delay time.Duration) time.Duration {
	var randomBytes [8]byte
	// crypto/rand.Read never returns an error: it crashes the program
	// instead (Go 1.24 and later).
	_, _ = rand.Read(randomBytes[:])
	// The top 53 bits make a float64 in [0, 1) with every value equally
	// likely.
	fraction := float64(binary.LittleEndian.Uint64(randomBytes[:])>>11) / (1 << 53)
	return max(initialRestartDelay, time.Duration(float64(delay)*(1-restartJitter*fraction)))
}
