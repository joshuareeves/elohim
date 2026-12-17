package web

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

var (
	scriptElement       = regexp.MustCompile(`(?is)<script\b([^>]*)>(.*?)</script>`)
	styleElement        = regexp.MustCompile(`(?i)<style\b`)
	styleAttribute      = regexp.MustCompile(`(?i)\sstyle\s*=`)
	eventHandler        = regexp.MustCompile(`(?i)\son[a-z]+\s*=`)
	sourceAttribute     = regexp.MustCompile(`(?i)\ssrc\s*=`)
	dataURLInStylesheet = regexp.MustCompile(`(?i)url\(\s*["']?data:`)
)

// AC-14: the built UI can run under the hub's CSP (default-src 'self', no
// 'unsafe-inline'): index.html has no inline scripts, styles or event
// handlers, and no stylesheet pulls in a data: URL.
func TestBuiltUIHasNothingTheContentSecurityPolicyBlocks(test *testing.T) {
	files := BuiltUI()
	index, readError := fs.ReadFile(files, "index.html")
	if readError != nil {
		test.Fatalf("reading the built index.html (run task web-build): %v", readError)
	}
	page := string(index)

	scripts := scriptElement.FindAllStringSubmatch(page, -1)
	if len(scripts) == 0 {
		test.Error("index.html loads no script")
	}
	for _, script := range scripts {
		if !sourceAttribute.MatchString(script[1]) || strings.TrimSpace(script[2]) != "" {
			test.Errorf("inline script in index.html: %s", script[0])
		}
	}
	if styleElement.MatchString(page) || styleAttribute.MatchString(page) {
		test.Error("index.html has inline styles")
	}
	if eventHandler.MatchString(page) {
		test.Error("index.html has inline event handlers")
	}

	stylesheets, globError := fs.Glob(files, "assets/*.css")
	if globError != nil {
		test.Fatal(globError)
	}
	for _, stylesheet := range stylesheets {
		contents, cssReadError := fs.ReadFile(files, stylesheet)
		if cssReadError != nil {
			test.Fatal(cssReadError)
		}
		if dataURLInStylesheet.Match(contents) {
			test.Errorf("%s uses a data: URL, which the CSP blocks", stylesheet)
		}
	}
}
