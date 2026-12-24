package agent

import (
	"errors"
	"fmt"

	"golang.org/x/sys/windows/svc"
)

// No test covers the Windows service: that takes a real one.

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
