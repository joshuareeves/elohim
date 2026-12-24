package httpserver

import (
	"io"
	"io/fs"
	"net/http"
	"net/url"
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

	// fileCopyBytes is how much of a file is in memory for each request for it.
	fileCopyBytes = 4 << 10
)

// serveUI serves the single-page app in files. A path naming a file serves
// it; any other path serves index.html, so links into the app's own routes
// work on reload.
func serveUI(files fs.FS) http.Handler {
	fileServer := http.FileServerFS(files)
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if !isUIMethod(request.Method) {
			writer.Header().Set("Allow", "GET, HEAD")
			writeProblem(writer, http.StatusMethodNotAllowed, "The UI is read-only: use GET.")
			return
		}
		// net/http's file server and ServeFileFS redirect some paths (a request for
		// a path ending in /index.html, or a file's path with a slash after it) and
		// copy the query into the Location. Serve from a request without the query:
		// these static files never use one, and the app routes on the path. Dropping
		// Range and If-Range stops net/http copying the file in pieces of its own
		// size, past fileWriter; no browser asks for parts of these files.
		request = request.Clone(request.Context())
		request.URL.RawQuery = ""
		request.Header.Del("Range")
		request.Header.Del("If-Range")
		writer = fileWriter{writer}
		name := uiFileName(request.URL)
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

// isUIMethod says whether the UI answers requests with this method.
func isUIMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead
}

// uiFileName returns the name that a file of the UI must have for a request to get it.
func uiFileName(requestURL *url.URL) string {
	return strings.TrimPrefix(path.Clean(requestURL.Path), "/")
}

// fileWriter makes net/http copy a file in pieces of fileCopyBytes. Its own are
// 32 KiB, which a client that doesn't read the answers would make the hub hold
// for each of its requests.
type fileWriter struct {
	http.ResponseWriter
}

// ReadFrom is what io.Copy calls instead of copying itself.
func (writer fileWriter) ReadFrom(file io.Reader) (int64, error) {
	// Without the wrapper, CopyBuffer would call ReadFrom again.
	return io.CopyBuffer(struct{ io.Writer }{writer.ResponseWriter}, file, make([]byte, fileCopyBytes))
}

// isFile reports whether name is a regular file in files. Directories count
// as not found, so they serve index.html instead of a listing.
func isFile(files fs.FS, name string) bool {
	fileInformation, inspectError := fs.Stat(files, name)
	return inspectError == nil && fileInformation.Mode().IsRegular()
}
