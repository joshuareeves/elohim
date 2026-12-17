package httpserver

import (
	"io/fs"
	"net/http"
	"path"
	"strings"
)

const (
	// hashedAssetsDirectory is where Vite writes files whose names contain a
	// content hash, so they can be cached forever.
	hashedAssetsDirectory = "assets/"
	immutableCache        = "public, max-age=31536000, immutable"
	// revalidateCache makes browsers check for a new index.html on every
	// load, so an upgraded hub's UI is picked up straight away.
	revalidateCache = "no-cache"
)

// serveUI serves the single-page app in files. A path naming a file serves
// it; any other path serves index.html, so links into the app's own routes
// work on reload.
func serveUI(files fs.FS) http.Handler {
	fileServer := http.FileServerFS(files)
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet && request.Method != http.MethodHead {
			writer.Header().Set("Allow", "GET, HEAD")
			writeProblem(writer, http.StatusMethodNotAllowed, "The UI is read-only: use GET.")
			return
		}
		name := strings.TrimPrefix(path.Clean(request.URL.Path), "/")
		if name != "index.html" && isFile(files, name) {
			if strings.HasPrefix(name, hashedAssetsDirectory) {
				writer.Header().Set("Cache-Control", immutableCache)
			} else {
				writer.Header().Set("Cache-Control", revalidateCache)
			}
			// The file server resolves the same cleaned path inside files.
			fileServer.ServeHTTP(writer, request)
			return
		}
		writer.Header().Set("Cache-Control", revalidateCache)
		http.ServeFileFS(writer, request, files, "index.html")
	})
}

// isFile reports whether name is a regular file in files. Directories count
// as not found, so they serve index.html instead of a listing.
func isFile(files fs.FS, name string) bool {
	fileInformation, inspectError := fs.Stat(files, name)
	return inspectError == nil && fileInformation.Mode().IsRegular()
}
