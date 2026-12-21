package plugin

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

// AC-5 (settled: plugins left behind): on Linux, a module whose agent is
// killed, with no time to call Kill, ends with it.
func TestModuleEndsWhenItsAgentIsKilled(test *testing.T) {
	executable, executableError := os.Executable()
	if executableError != nil {
		test.Fatal(executableError)
	}
	//nolint:gosec // G204: the program is this test binary, run as an agent (see TestMain).
	agent := exec.CommandContext(test.Context(), executable, serveArgument, "agent")
	agent.Stderr = os.Stderr
	output, pipeError := agent.StdoutPipe()
	if pipeError != nil {
		test.Fatal(pipeError)
	}
	if startError := agent.Start(); startError != nil {
		test.Fatal(startError)
	}
	test.Cleanup(func() {
		// An error means the agent has ended already, as the test wants.
		_ = agent.Process.Kill()
		_ = agent.Wait() // its exit status is the kill's
	})
	line, readError := bufio.NewReader(output).ReadString('\n')
	if readError != nil {
		test.Fatalf("the agent wrote no module process ID: %v", readError)
	}
	moduleProcessID, parseError := strconv.Atoi(strings.TrimSpace(line))
	if parseError != nil {
		test.Fatal(parseError)
	}
	if !isProcessRunning(test, moduleProcessID) {
		test.Fatal("the module isn't running before its agent is killed")
	}
	if killError := agent.Process.Kill(); killError != nil {
		test.Fatal(killError)
	}
	for deadline := time.Now().Add(10 * time.Second); isProcessRunning(test, moduleProcessID); {
		if time.Now().After(deadline) {
			test.Fatalf("the module, process %d, still runs 10s after its agent was killed", moduleProcessID)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// isProcessRunning reports whether the process runs: it exists and isn't a
// zombie, which has ended but hasn't been reaped yet.
func isProcessRunning(test *testing.T, processID int) bool {
	test.Helper()
	status, readError := os.ReadFile("/proc/" + strconv.Itoa(processID) + "/stat")
	if errors.Is(readError, os.ErrNotExist) {
		return false
	}
	if readError != nil {
		test.Fatal(readError)
	}
	// The state follows the program's name, in parentheses, which may hold
	// any character.
	fields := strings.Fields(string(status[strings.LastIndexByte(string(status), ')')+1:]))
	return len(fields) > 0 && fields[0] != "Z"
}
