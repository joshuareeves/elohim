package bundles

import (
	_ "embed" // for the removal blocks
	"fmt"
	"os"
	"strings"
	"testing"
)

// Tests for spec m1/install-bundles, AC-14 and AC-15, of the two blocks that
// remove an agent, as text. What they do is tested in containers
// (internal/hub, the integration tests), in remove.Tests.ps1, and on a real
// Windows in installation_windows_test.go.

//go:embed remove.sh
var shellRemoval string

//go:embed remove.ps1
var powerShellRemoval string

// AC-14, AC-15: the blocks can be pasted into a terminal as the install
// bundles can. The Linux one has another heredoc delimiter than the installer,
// or it would end an installer that was pasted only halfway, and run it.
func TestRemovalBlocksArePasteable(test *testing.T) {
	checkPasteableShell(test, shellRemoval, "ElohimRemoval", "elohimRemove")
	checkPasteablePowerShell(test, powerShellRemoval)
}

// AC-14, AC-15: the documentation shows the blocks exactly as they are tested.
func TestDocumentationShowsTheRemovalBlocks(test *testing.T) {
	documentation, readError := os.ReadFile("../../../docs/removing-the-agent.md")
	if readError != nil {
		test.Fatal(readError)
	}
	for language, block := range map[string]string{"sh": shellRemoval, "powershell": powerShellRemoval} {
		if want := fmt.Sprintf("\n```%s\n%s```\n", language, block); strings.Count(string(documentation), want) != 1 {
			test.Errorf("docs/removing-the-agent.md doesn't show the %s block once, as it is in internal/hub/bundles", language)
		}
	}
}
