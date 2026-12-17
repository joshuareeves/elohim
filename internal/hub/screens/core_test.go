package screens

import (
	"encoding/json"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"
	"testing"
)

// openAPIContract is the contract API bindings must name operations from.
const openAPIContract = "../../../api/openapi.yaml"

// operationIDLine matches an operation's operationId key. The contract is
// YAML, but its operationIds are always plain scalars on a line of their
// own, which this reads without a YAML parser (and without one more
// dependency).
var operationIDLine = regexp.MustCompile(`(?m)^\s+operationId:\s*["']?([A-Za-z][A-Za-z0-9_]*)["']?\s*$`)

// openAPIOperations returns the operationIds api/openapi.yaml defines.
func openAPIOperations(test *testing.T) map[string]struct{} {
	test.Helper()
	contract, readError := os.ReadFile(openAPIContract)
	if readError != nil {
		test.Fatalf("reading the OpenAPI contract: %v", readError)
	}
	operations := map[string]struct{}{}
	for _, match := range operationIDLine.FindAllStringSubmatch(string(contract), -1) {
		operations[match[1]] = struct{}{}
	}
	// Guards the line match itself: both operations exist at this commit.
	for _, known := range []string{"getVersion", "getScreen"} {
		if _, found := operations[known]; !found {
			test.Fatalf("found operations %v in the OpenAPI contract, which lack %q", operations, known)
		}
	}
	return operations
}

// AC-7: task check validates every embedded core declaration against the
// schema, and checks that its API bindings name OpenAPI operations and its
// metrics bindings core series. Each file is named after its screen's ID.
func TestEveryEmbeddedCoreScreenIsValid(test *testing.T) {
	validator := newTestValidator(test)
	operations := openAPIOperations(test)

	entries, listError := fs.ReadDir(coreFiles, coreDirectory)
	if listError != nil {
		test.Fatal(listError)
	}
	if len(entries) == 0 {
		test.Fatal("no core screens are embedded")
	}
	for _, entry := range entries {
		test.Run(entry.Name(), func(test *testing.T) {
			declaration, readError := fs.ReadFile(coreFiles, path.Join(coreDirectory, entry.Name()))
			if readError != nil {
				test.Fatal(readError)
			}
			if validateError := validator.validateCore(declaration, operations); validateError != nil {
				test.Fatalf("invalid core screen:\n%v", validateError)
			}
			var identified struct {
				ID string `json:"id"`
			}
			if decodeError := json.Unmarshal(declaration, &identified); decodeError != nil {
				test.Fatal(decodeError)
			}
			if wantName := identified.ID + ".json"; entry.Name() != wantName {
				test.Errorf("the file for screen %q is %s, want %s", identified.ID, entry.Name(), wantName)
			}
		})
	}
}

// AC-6: core screens are served from the embedded defaults, by ID.
func TestCoreScreenReturnsTheEmbeddedDeclaration(test *testing.T) {
	declaration, found := CoreScreen("fixture")
	if !found {
		test.Fatal("the fixture core screen isn't found")
	}
	var decoded struct {
		ID string `json:"id"`
	}
	if decodeError := json.Unmarshal(declaration, &decoded); decodeError != nil || decoded.ID != "fixture" {
		test.Fatalf("declaration %s decodes to ID %q (%v), want fixture", declaration, decoded.ID, decodeError)
	}

	for _, unknownID := range []string{"", "nothing-here", "../core/fixture", "fixture.json", "FIXTURE"} {
		if _, unknownFound := CoreScreen(unknownID); unknownFound {
			test.Errorf("CoreScreen(%q) found a screen, want none", unknownID)
		}
	}
}

// CoreScreen hands out copies, so a caller can't change what the next
// request is served.
func TestCoreScreenReturnsACopy(test *testing.T) {
	first, _ := CoreScreen("fixture")
	original := string(first)
	first[0] = 'X'
	second, _ := CoreScreen("fixture")
	if string(second) != original || strings.HasPrefix(string(second), "X") {
		test.Error("changing a returned declaration changed the embedded one")
	}
}
