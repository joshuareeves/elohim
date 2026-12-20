package agent

import (
	"errors"
	"os"
	"strconv"
)

// checkRestartable returns why nothing would start this process again after
// it exits, or nil if it's a service of systemd's.
func checkRestartable() error {
	return checkStartedBySystemd(os.Getenv, os.Getpid())
}

// checkStartedBySystemd returns an error unless systemd started the process
// with processID and this environment as a service.
func checkStartedBySystemd(lookupEnvironment func(string) string, processID int) error {
	if lookupEnvironment("INVOCATION_ID") == "" {
		return errors.New("systemd didn't start this agent, so nothing would start it again")
	}
	// What a service starts inherits INVOCATION_ID, such as a shell and an
	// agent started in it. systemd 248 and later also name the process that
	// they started.
	serviceProcessID := lookupEnvironment("SYSTEMD_EXEC_PID")
	if serviceProcessID != "" && serviceProcessID != strconv.Itoa(processID) {
		return errors.New("a service started this agent, but isn't this agent, so nothing would start it again")
	}
	return nil
}
