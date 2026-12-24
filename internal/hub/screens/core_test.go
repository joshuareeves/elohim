package screens

import (
	"encoding/json"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"elohim/internal/hub/settings"
)

// openAPIContract is the contract API bindings must name operations from.
const openAPIContract = "../../../api/openapi.yaml"

// The lines of api/openapi.yaml that say what its operations are. The contract
// is YAML, but it always writes these the same way, which this reads without a
// YAML parser (and without one more dependency): a method under its path, the
// operationId as a plain scalar on the line after it, and an operation's own
// list of parameters under the method, after its operationId.
var (
	methodLine              = regexp.MustCompile(`^    (get|put|post|patch|delete):\s*$`)
	operationIDLine         = regexp.MustCompile(`^      operationId:\s*["']?([A-Za-z][A-Za-z0-9_]*)["']?\s*$`)
	operationParametersLine = regexp.MustCompile(`^      parameters:\s*$`)
	// pathParametersLine would be parameters of all of a path's operations.
	pathParametersLine = regexp.MustCompile(`(?m)^    parameters:\s*$`)
)

// openAPIOperations returns each operation that api/openapi.yaml defines, by
// its operationId.
func openAPIOperations(test *testing.T) map[string]apiOperation {
	test.Helper()
	contract, readError := os.ReadFile(openAPIContract)
	if readError != nil {
		test.Fatalf("reading the OpenAPI contract: %v", readError)
	}
	if pathParametersLine.Match(contract) {
		test.Fatal("the OpenAPI contract has parameters for all of a path's operations, which this doesn't read")
	}
	operations := map[string]apiOperation{}
	method := ""      // that of the line before
	operationID := "" // that of the operation being read
	for _, line := range strings.Split(string(contract), "\n") {
		if match := operationIDLine.FindStringSubmatch(line); match != nil && method != "" {
			operationID = match[1]
			operations[operationID] = apiOperation{method: method}
		} else if operationParametersLine.MatchString(line) && operationID != "" {
			operations[operationID] = apiOperation{method: operations[operationID].method, hasParameters: true}
		}
		method = ""
		if match := methodLine.FindStringSubmatch(line); match != nil {
			method = match[1]
		}
	}
	// Guards the line match itself: these operations exist at this commit.
	knownOperations := []struct {
		operation     string
		method        string
		hasParameters bool
	}{{"getVersion", "get", false}, {"getScreen", "get", true}, {"changeMachine", "patch", true}, {"listZones", "get", false}}
	for _, known := range knownOperations {
		if operations[known.operation] != (apiOperation{method: known.method, hasParameters: known.hasParameters}) {
			test.Fatalf("found operations %v in the OpenAPI contract, which lack %+v", operations, known)
		}
	}
	if operationCount := strings.Count(string(contract), "operationId:"); len(operations) != operationCount {
		test.Fatalf("found %d operations in the OpenAPI contract, which has %d operationIds", len(operations), operationCount)
	}
	return operations
}

// AC-7: task check validates every embedded core declaration against the
// schema, and checks that its API bindings name OpenAPI operations and its
// metrics bindings core series. Each file is named after its screen's ID.
func TestEveryEmbeddedCoreScreenIsValid(test *testing.T) {
	coreScreenFiles, subError := fs.Sub(coreFiles, coreDirectory)
	if subError != nil {
		test.Fatal(subError)
	}
	checkScreenFiles(test, coreScreenFiles)
}

// The screens of the UI's fixture pages, which the hub doesn't have, keep to the
// same rules (m2/hub-image, "Settled before building task a").
func TestEveryFixtureScreenIsValid(test *testing.T) {
	checkScreenFiles(test, os.DirFS("../../../web/src/fixtures/screens"))
}

// checkScreenFiles checks each declaration in screenFiles as
// TestEveryEmbeddedCoreScreenIsValid says, and fails if there is none.
func checkScreenFiles(test *testing.T, screenFiles fs.FS) {
	test.Helper()
	validator := newTestValidator(test)
	operations := openAPIOperations(test)

	entries, listError := fs.ReadDir(screenFiles, ".")
	if listError != nil {
		test.Fatal(listError)
	}
	if len(entries) == 0 {
		test.Fatal("there are no screens")
	}
	for _, entry := range entries {
		test.Run(entry.Name(), func(test *testing.T) {
			declaration, readError := fs.ReadFile(screenFiles, entry.Name())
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

// m2/accounts-and-sessions, AC-18: "Use the default" in Settings fills in the
// redirect servers that the hub has by default.
func TestTheSettingsScreenHasTheHubsDefaultRedirectServers(test *testing.T) {
	declaration, found := CoreScreen("settings")
	if !found {
		test.Fatal("the Settings screen isn't found")
	}
	var settingsScreen struct {
		Sections []struct {
			Panels []struct {
				Options struct {
					Stored struct {
						Lists map[string]struct {
							Default []string `json:"default"`
						} `json:"lists"`
					} `json:"stored"`
				} `json:"options"`
			} `json:"panels"`
		} `json:"sections"`
	}
	if decodeError := json.Unmarshal(declaration, &settingsScreen); decodeError != nil {
		test.Fatal(decodeError)
	}
	var declaredDefaults [][]string
	for _, screenSection := range settingsScreen.Sections {
		for _, sectionPanel := range screenSection.Panels {
			if list, isList := sectionPanel.Options.Stored.Lists[string(settings.NameReleaseRedirectServers)]; isList {
				declaredDefaults = append(declaredDefaults, list.Default)
			}
		}
	}
	want := settings.DefaultValues().ReleaseRedirectServers
	if len(declaredDefaults) != 1 || !slices.Equal(declaredDefaults[0], want) {
		test.Errorf("the screen's default redirect servers are %q, want them once, as the hub's: %q", declaredDefaults, want)
	}
}

// AC-6: core screens are served from the embedded defaults, by ID.
func TestCoreScreenReturnsTheEmbeddedDeclaration(test *testing.T) {
	declaration, found := CoreScreen("hosts")
	if !found {
		test.Fatal("the hosts core screen isn't found")
	}
	var decoded struct {
		ID string `json:"id"`
	}
	if decodeError := json.Unmarshal(declaration, &decoded); decodeError != nil || decoded.ID != "hosts" {
		test.Fatalf("declaration %s decodes to ID %q (%v), want hosts", declaration, decoded.ID, decodeError)
	}

	for _, unknownID := range []string{"", "nothing-here", "../core/hosts", "hosts.json", "HOSTS"} {
		if _, unknownFound := CoreScreen(unknownID); unknownFound {
			test.Errorf("CoreScreen(%q) found a screen, want none", unknownID)
		}
	}
}

// CoreScreen hands out copies, so a caller can't change what the next
// request is served.
func TestCoreScreenReturnsACopy(test *testing.T) {
	first, _ := CoreScreen("hosts")
	original := string(first)
	first[0] = 'X'
	second, _ := CoreScreen("hosts")
	if string(second) != original || strings.HasPrefix(string(second), "X") {
		test.Error("changing a returned declaration changed the embedded one")
	}
}
