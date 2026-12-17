package screens

import (
	"bytes"
	"embed"
	"fmt"
	"io/fs"
	"path"
	"strings"
)

// coreDirectory holds the core screens' default declarations, one file per
// screen, named after its ID. task check validates each (core_test.go).
const coreDirectory = "core"

//go:embed core/*.json
var coreFiles embed.FS

// coreScreens maps each core screen's ID to its declaration. It's built once
// from the embedded files, so a request's ID never becomes a file path.
var coreScreens = loadCoreScreens()

// CoreScreen returns the default declaration of the core screen with this
// ID, as the JSON the hub serves, and whether there is one. The ID may come
// straight from a request: it's only ever a map key.
func CoreScreen(id string) ([]byte, bool) {
	declaration, found := coreScreens[id]
	if !found {
		return nil, false
	}
	return bytes.Clone(declaration), true
}

// loadCoreScreens reads every embedded core declaration. The files are
// compiled into the binary, so failing to read one is a bug.
func loadCoreScreens() map[string][]byte {
	entries, listError := fs.ReadDir(coreFiles, coreDirectory)
	if listError != nil {
		panic(fmt.Sprintf("listing the embedded core screens: %v", listError))
	}
	declarations := make(map[string][]byte, len(entries))
	for _, entry := range entries {
		declaration, readError := fs.ReadFile(coreFiles, path.Join(coreDirectory, entry.Name()))
		if readError != nil {
			panic(fmt.Sprintf("reading the embedded core screen %s: %v", entry.Name(), readError))
		}
		declarations[strings.TrimSuffix(entry.Name(), ".json")] = declaration
	}
	return declarations
}
