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
	"time"

	"github.com/hashicorp/go-plugin/runner"
)

// moduleProcess runs a module's process for go-plugin, as go-plugin's own
// runner for an exec.Cmd does, and keeps the first line of its standard
// output: the handshake, which says the protocol version the module chose.
// That is how Start tells a version mismatch apart, since go-plugin's error
// for one is only text. It can also be ended while go-plugin waits for the
// handshake (abort), which go-plugin's own Kill can't do. And it stops
// reading a process's output once the process has ended (watch), which a
// child of its own may otherwise hold open, and go-plugin with it.
type moduleProcess struct {
	command *exec.Cmd
	// standardOutput and standardError, the agent's ends of the pipes, and
	// moduleEnds, the module's, are set by connectPipes, and processID by
	// Start, which go-plugin calls before anything that reads them.
	standardOutput io.ReadCloser
	standardError  io.ReadCloser
	moduleEnds     []*os.File
	processID      int
	// handshake is what the module's process wrote before its first line
	// break, or its first maximumHandshakeSize bytes.
	handshake *firstLineRecorder
	// exited is closed once the process has ended, with waitError set.
	exited    chan struct{}
	waitError error
	// outputRead is closed once go-plugin has read all of the output.
	outputRead chan struct{}
	// lock guards startedProcess and aborted: Start sets the one, and
	// abort, from the goroutine that watches Start's context, the other.
	lock           sync.Mutex
	startedProcess *os.Process
	aborted        bool
}

// maximumHandshakeSize is more than a go-plugin handshake line needs, with
// the module's certificate in it.
const maximumHandshakeSize = 16 << 10

// outputGrace is how long the agent still reads the output of a process that
// has ended: enough for the last lines it wrote, while a child it left
// behind may hold the output open for good.
const outputGrace = time.Second

// newModuleProcess returns the runner of command, which isn't started yet.
func newModuleProcess(command *exec.Cmd) *moduleProcess {
	return &moduleProcess{command: command, handshake: &firstLineRecorder{}, exited: make(chan struct{}), outputRead: make(chan struct{})}
}

// connectPipes connects the process's standard output and standard error,
// once go-plugin has given command the handshake's environment. The pipes
// are its own, not command's StdoutPipe and StderrPipe, which command.Wait
// would close with output still unread.
func (process *moduleProcess) connectPipes() error {
	standardOutput, moduleOutput, outputPipeError := os.Pipe()
	if outputPipeError != nil {
		return outputPipeError
	}
	standardError, moduleError, errorPipeError := os.Pipe()
	if errorPipeError != nil {
		return errors.Join(errorPipeError, standardOutput.Close(), moduleOutput.Close())
	}
	process.command.Stdout = moduleOutput
	process.command.Stderr = moduleError
	process.moduleEnds = []*os.File{moduleOutput, moduleError}
	process.standardOutput = readCloser{Reader: io.TeeReader(standardOutput, process.handshake), Closer: standardOutput}
	process.standardError = standardError
	return nil
}

// Start starts the process, and ends it at once if abort came first.
// go-plugin waits for the handshake itself.
func (process *moduleProcess) Start(context.Context) error {
	startError := process.command.Start()
	// The process has its own copies; with the agent's closed, the output
	// ends when the last of those is.
	for _, moduleEnd := range process.moduleEnds {
		// Nothing was written to it, so a failed close loses nothing.
		_ = moduleEnd.Close()
	}
	if startError != nil {
		process.closeOutput()
		return startError
	}
	go process.watch()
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

// watch waits for the process to end, closes exited, and closes the output
// once go-plugin has read it, or outputGrace later: go-plugin's Kill waits
// for the end of the output, which a child the process left behind may hold
// open. Start runs it in a goroutine, which ends with the process.
func (process *moduleProcess) watch() {
	process.waitError = process.command.Wait()
	close(process.exited)
	grace := time.NewTimer(outputGrace)
	defer grace.Stop()
	select {
	case <-process.outputRead:
	case <-grace.C:
	}
	process.closeOutput()
}

// closeOutput closes the agent's ends of the pipes, which ends any read.
func (process *moduleProcess) closeOutput() {
	// Only read from, so a failed close loses nothing.
	_ = process.standardOutput.Close()
	_ = process.standardError.Close()
}

// Wait waits for the process to end. go-plugin calls it once, when it has
// read all of the output.
func (process *moduleProcess) Wait(context.Context) error {
	close(process.outputRead)
	<-process.exited
	return process.waitError
}

// hasStarted reports whether the process was started, even if it has ended
// since.
func (process *moduleProcess) hasStarted() bool {
	process.lock.Lock()
	defer process.lock.Unlock()
	return process.startedProcess != nil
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
