package agent

import (
	"errors"
	"fmt"

	"golang.org/x/sys/windows/svc"
)

// No test covers this in a Windows service: the one that installs the agent as
// one (internal/hub/bundles/installation_windows_test.go) has no hub, and only an
// update from a hub asks for this.

// checkRestartable returns why nothing would start this process again after
// it exits, or nil if it's a Windows service.
func checkRestartable() error {
	isService, detectError := svc.IsWindowsService()
	if detectError != nil {
		return fmt.Errorf("finding out whether this agent is a Windows service: %w", detectError)
	}
	if !isService {
		return errors.New("this agent isn't running as a Windows service, so nothing would start it again")
	}
	return nil
}
