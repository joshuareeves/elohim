//go:build integration

package main

import (
	"strings"
	"testing"

	"elohim/internal/shared/containertest"
)

// AC-12 of m2/second-factor: "login reset-password" and "login reset-second-factor" run by
// root leave every file in the data folder to the hub's user, SQLite's -wal and -shm files
// included, whether the hub ran or was killed. A third user is refused. The temporary
// password isn't in the hub's log.
func TestLoginResetsByRootLeaveTheHubsUserItsFiles(test *testing.T) {
	hub := newContainedHub(test, containertest.BuildDebianImage(test), buildHub(test))
	reset := func(user, commandName string) containertest.Result {
		return hub.container.Run(test, containertest.Command{Arguments: []string{hubProgram, "login", commandName, "admin"}, User: user})
	}
	processID := hub.start(test)
	hub.setUp(test)

	for _, commandName := range []string{"reset-password", "reset-second-factor"} {
		if result := reset("nobody", commandName); result.ExitCode != 1 || !strings.Contains(result.Output, "run this as the user that the hub runs as, or as root") {
			test.Errorf("%s by a third user: exit code %d, want a refusal that says who may:\n%s", commandName, result.ExitCode, result.Output)
		}
		result := reset("root", commandName)
		if result.ExitCode != 0 {
			test.Errorf("%s beside the running hub: exit code %d, want 0:\n%s", commandName, result.ExitCode, result.Output)
		}
		hub.checkOwner(test)
		if commandName == "reset-password" && strings.Contains(hub.container.MustRun(test, "cat", "/tmp/hub.log"), printedPassword(test, result.Output)) {
			test.Error("the hub's log has the temporary password")
		}
	}
	hub.end(test, processID, "KILL")
	for _, commandName := range []string{"reset-password", "reset-second-factor"} {
		if result := reset("root", commandName); result.ExitCode != 0 {
			test.Errorf("%s after the hub was killed: exit code %d, want 0:\n%s", commandName, result.ExitCode, result.Output)
		}
	}
	hub.checkOwner(test)
	hub.start(test)
}
