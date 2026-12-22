//go:build integration

package main

import (
	"strings"
	"testing"

	"elohim/internal/shared/containertest"
)

// AC-9 of m2/accounts-and-sessions: "login allow" run by root leaves every file in
// the data folder to the hub's user, SQLite's -wal and -shm files included, and the
// hub can write as before, whether it ran or was killed. A third user is refused.
func TestLoginAllowByRootLeavesTheHubsUserItsFiles(test *testing.T) {
	hub := newContainedHub(test, containertest.BuildDebianImage(test), buildHub(test))
	allow := func(user string) containertest.Result {
		return hub.container.Run(test, containertest.Command{Arguments: []string{hubProgram, "login", "allow", "192.0.2.7"}, User: user})
	}
	processID := hub.start(test)
	hub.setUp(test)

	if result := allow("root"); result.ExitCode != 0 {
		test.Errorf("beside the running hub: exit code %d, want 0:\n%s", result.ExitCode, result.Output)
	}

	hub.checkOwner(test)
	hub.checkWrites(test, 1)
	if result := allow("nobody"); result.ExitCode == 0 || !strings.Contains(result.Output, "run this as the user that the hub runs as, or as root") {
		test.Errorf("a third user: exit code %d, want a refusal that says who may:\n%s", result.ExitCode, result.Output)
	}
	hub.end(test, processID, "KILL")

	if result := allow("root"); result.ExitCode != 0 {
		test.Errorf("after the hub was killed: exit code %d, want 0:\n%s", result.ExitCode, result.Output)
	}

	hub.checkOwner(test)
	hub.start(test)
	hub.checkWrites(test, 2)
}
