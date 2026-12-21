package screens

import (
	"bytes"
	"flag"
	"os"
	"testing"
)

// hostWithModulesPath is the host screen with the panels of two modules, as the
// hub serves it: the UI's tests and the end-to-end tests render it in the hub's
// place, so it has to be what the hub makes.
const hostWithModulesPath = "testdata/host-with-modules.json"

var updateHostWithModules = flag.Bool("update", false, "rewrite "+hostWithModulesPath)

// exampleModule is what the example module of testdata/example-module.json
// declares in Describe: a read-only status for its card, and a run that
// changes something, for its header action.
var exampleModule = Module{
	ID:           "backup",
	Capabilities: map[string]Capability{"status": {ReadOnly: true}, "run": {}},
}

// m1/settings-screens AC-9 and AC-10: the host screen that the UI's tests render
// is the one that the hub serves with the example module, which has a card and
// a header action, and with diagnostics as it declares itself, which has a
// section. Run go test ./internal/hub/screens -run TestTheHostScreenWithModulesIsCurrent -update
// after a change to any of them.
func TestTheHostScreenWithModulesIsCurrent(test *testing.T) {
	declaration, readError := os.ReadFile("testdata/example-module.json")
	if readError != nil {
		test.Fatal(readError)
	}
	example, validateError := newTestValidator(test).ValidateModule(declaration, exampleModule)
	if validateError != nil {
		test.Fatalf("the example module's declaration was rejected:\n%v", validateError)
	}
	diagnosticsServed, _ := diagnosticsPanels(test)
	served := HostScreen([]ModulePanels{example, diagnosticsServed})
	if *updateHostWithModules {
		if writeError := os.WriteFile(hostWithModulesPath, served, 0o600); writeError != nil {
			test.Fatal(writeError)
		}
		return
	}
	committed, readError := os.ReadFile(hostWithModulesPath)
	if readError != nil {
		test.Fatal(readError)
	}
	if !bytes.Equal(committed, served) {
		test.Errorf("%s isn't the screen that the hub serves; run this test with -update", hostWithModulesPath)
	}
}
