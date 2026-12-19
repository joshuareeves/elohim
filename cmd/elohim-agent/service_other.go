//go:build !windows

package main

// runAsWindowsService runs the run command as a Windows service if that's
// how this process was started, which it never is here.
func runAsWindowsService([]string) (exitCode int, isService bool) {
	return 0, false
}
