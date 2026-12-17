// Package web embeds the built UI (web/dist) into the hub binary
// (ARCHITECTURE.md §12). The build must exist before Go code that imports
// this package compiles: task check builds it first, and task web-build
// builds it on its own.
package web

import (
	"embed"
	"fmt"
	"io/fs"
)

// The all: prefix keeps files starting with "_" or ".", which Vite may emit
// as chunk names.
//
//go:embed all:dist
var distribution embed.FS

// BuiltUI returns the built single-page app, rooted where index.html is.
func BuiltUI() fs.FS {
	files, subError := fs.Sub(distribution, "dist")
	if subError != nil {
		// fs.Sub only fails on an invalid path, and the path is a constant.
		panic(fmt.Sprintf("embedded UI: %v", subError))
	}
	return files
}
