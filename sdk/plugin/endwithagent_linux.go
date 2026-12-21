package plugin

import (
	"os/exec"
	"syscall"
)

// endWithTheAgent has Linux end the module's process when the agent's ends,
// even by a kill that leaves it no time to call Kill, so a module is never
// left running without its agent. The signal comes when the thread that
// started the process ends, which in Go is when the process does: the
// runtime only ends a thread that a goroutine locked to itself, and the
// agent locks none.
func endWithTheAgent(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}
