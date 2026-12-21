package plugin

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"sync"

	"github.com/hashicorp/go-plugin/runner"
)

// moduleProcess runs a module's process for go-plugin, as go-plugin's own
// runner for an exec.Cmd does, and keeps the first line of its standard
// output: the handshake, which says the protocol version the module chose.
// That is how Start tells a version mismatch apart, since go-plugin's error
// for one is only text. It can also be ended while go-plugin waits for the
// handshake (abort), which go-plugin's own Kill can't do.
type moduleProcess struct {
	command *exec.Cmd
	// standardOutput and standardError are set by connectPipes, and
	// processID by Start, which go-plugin calls before anything that reads
	// them.
	standardOutput io.ReadCloser
	standardError  io.ReadCloser
	processID      int
	// handshake is what the module's process wrote before its first line
	// break, or its first maximumHandshakeSize bytes.
	handshake *firstLineRecorder
	// lock guards startedProcess and aborted: Start sets the one, and
	// abort, from the goroutine that watches Start's context, the other.
	lock           sync.Mutex
	startedProcess *os.Process
	aborted        bool
}

// maximumHandshakeSize is more than a go-plugin handshake line needs, with
// the module's certificate in it.
const maximumHandshakeSize = 16 << 10

// newModuleProcess returns the runner of command, which isn't started yet.
func newModuleProcess(command *exec.Cmd) *moduleProcess {
	return &moduleProcess{command: command, handshake: &firstLineRecorder{}}
}

// connectPipes connects the process's standard output and standard error,
// once go-plugin has given command the handshake's environment.
func (process *moduleProcess) connectPipes() error {
	standardOutput, outputPipeError := process.command.StdoutPipe()
	if outputPipeError != nil {
		return outputPipeError
	}
	standardError, errorPipeError := process.command.StderrPipe()
	if errorPipeError != nil {
		return errorPipeError
	}
	process.standardOutput = readCloser{Reader: io.TeeReader(standardOutput, process.handshake), Closer: standardOutput}
	process.standardError = standardError
	return nil
}

// Start starts the process, and ends it at once if abort came first.
// go-plugin waits for the handshake itself.
func (process *moduleProcess) Start(context.Context) error {
	if startError := process.command.Start(); startError != nil {
		return startError
	}
	process.processID = process.command.Process.Pid
	process.lock.Lock()
	process.startedProcess = process.command.Process
	aborted := process.aborted
	process.lock.Unlock()
	if aborted {
		process.abort()
	}
	return nil
}

// abort ends the process, now or as soon as it starts, so that go-plugin's
// wait for the handshake ends. Safe to call from any goroutine.
func (process *moduleProcess) abort() {
	process.lock.Lock()
	process.aborted = true
	startedProcess := process.startedProcess
	process.lock.Unlock()
	if startedProcess != nil {
		// An error means the process has ended already.
		_ = startedProcess.Kill()
	}
}

// Wait waits for the process to end.
func (process *moduleProcess) Wait(context.Context) error {
	return process.command.Wait()
}

// Kill ends the process at once; it may be called again after that.
func (process *moduleProcess) Kill(context.Context) error {
	if process.command.Process == nil {
		return nil
	}
	if killError := process.command.Process.Kill(); !errors.Is(killError, os.ErrProcessDone) {
		return killError
	}
	return nil
}

// Stdout is the process's standard output, where go-plugin reads the
// handshake.
func (process *moduleProcess) Stdout() io.ReadCloser { // nosemgrep: elohim-no-abbreviations -- go-plugin's runner.Runner names it
	return process.standardOutput
}

// Stderr is the process's standard error, which go-plugin passes on line by
// line.
func (process *moduleProcess) Stderr() io.ReadCloser { // nosemgrep: elohim-no-abbreviations -- go-plugin's runner.Runner names it
	return process.standardError
}

// Name is the program's path, for go-plugin's messages.
func (process *moduleProcess) Name() string {
	return process.command.Path
}

// ID is the process ID. It's never empty, even before Start, or go-plugin's
// Kill would skip its cleanup.
func (process *moduleProcess) ID() string {
	return strconv.Itoa(process.processID)
}

// Diagnose adds nothing to go-plugin's message about a failed handshake.
func (process *moduleProcess) Diagnose(context.Context) string {
	return ""
}

// PluginToHost returns the module's address as it is: the module runs on the
// agent's own host.
func (process *moduleProcess) PluginToHost(network, address string) (hostNetwork, hostAddress string, translateError error) {
	return network, address, nil
}

// HostToPlugin returns the agent's address as it is: the module runs on the
// agent's own host.
func (process *moduleProcess) HostToPlugin(network, address string) (pluginNetwork, pluginAddress string, translateError error) {
	return network, address, nil
}

// protocolVersion returns the protocol version the module's handshake names,
// and whether it names one: the second of its fields, separated by "|".
func (process *moduleProcess) protocolVersion() (int, bool) {
	fields := bytes.SplitN(process.handshake.line(), []byte("|"), 3)
	if len(fields) < 3 {
		return 0, false
	}
	version, parseError := strconv.Atoi(string(fields[1]))
	return version, parseError == nil
}

// firstLineRecorder keeps what is written to it before the first line break,
// up to maximumHandshakeSize bytes, and drops the rest.
type firstLineRecorder struct {
	// lock guards text and complete: go-plugin writes from the goroutine
	// that reads the module's output, and Start reads.
	lock     sync.Mutex
	text     []byte
	complete bool
}

// Write keeps text up to the first line break; it never fails.
func (recorder *firstLineRecorder) Write(text []byte) (int, error) {
	recorder.lock.Lock()
	defer recorder.lock.Unlock()
	if recorder.complete {
		return len(text), nil
	}
	kept := text
	if lineEnd := bytes.IndexByte(text, '\n'); lineEnd >= 0 {
		kept = text[:lineEnd]
		recorder.complete = true
	}
	if room := maximumHandshakeSize - len(recorder.text); len(kept) > room {
		kept = kept[:room]
		recorder.complete = true
	}
	recorder.text = append(recorder.text, kept...)
	return len(text), nil
}

// line returns what was kept, without the line break.
func (recorder *firstLineRecorder) line() []byte {
	recorder.lock.Lock()
	defer recorder.lock.Unlock()
	return bytes.TrimSpace(recorder.text)
}

// readCloser reads from one reader and closes another: the recorded
// standard output reads through the recorder and closes the pipe.
type readCloser struct {
	io.Reader
	io.Closer
}

// Compile-time check that moduleProcess is a go-plugin runner.
var _ runner.Runner = (*moduleProcess)(nil)
