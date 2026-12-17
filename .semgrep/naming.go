// Test cases for naming.yml. Run with: semgrep --test .semgrep
// The go tool ignores directories starting with ".", so this file is never built.
package naming

import (
	"context"
	"os"
	"time"
)

func examples(ctx context.Context, values map[string]int) {
	// ruleid: elohim-descriptive-error-and-boolean-names
	file, err := os.Open("x")
	_, _ = file, err

	// ok: elohim-descriptive-error-and-boolean-names
	settingsFile, openError := os.Open("x")
	_, _ = settingsFile, openError

	// ruleid: elohim-descriptive-error-and-boolean-names
	value, ok := values["x"]
	_, _ = value, ok

	// ok: elohim-descriptive-error-and-boolean-names
	count, found := values["x"]
	_, _ = count, found

	// ruleid: elohim-descriptive-error-and-boolean-names
	if err := os.Remove("x"); err != nil {
		return
	}

	// ok: elohim-descriptive-error-and-boolean-names
	if removeError := os.Remove("x"); removeError != nil {
		return
	}

	// ruleid: elohim-descriptive-error-and-boolean-names
	var error error
	_ = error

	// ruleid: elohim-ctx-only-as-parameter
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()

	// ok: elohim-ctx-only-as-parameter
	timeoutContext, cancelTimeout := context.WithTimeout(ctx, time.Second)
	defer cancelTimeout()
	_ = timeoutContext
}

// Abbreviation rule: declaration kinds.

// ruleid: elohim-no-abbreviations
const tmp = 1

// ruleid: elohim-no-abbreviations
const defaultCfg string = "x"

// ruleid: elohim-no-abbreviations
type reqState struct{}

// ruleid: elohim-no-abbreviations
type respAlias = reqState

// ruleid: elohim-no-abbreviations
var buf []byte

// ruleid: elohim-no-abbreviations
var defaultMsg = "x"

// ruleid: elohim-no-abbreviations
func parseArgs() {}

// ruleid: elohim-no-abbreviations
func resolveAddr() error { return nil }

// ruleid: elohim-no-abbreviations
type fields struct {
	stdout         string
	standardOutput string
}

// ok: elohim-no-abbreviations
type okFields struct {
	standardOutput string
	hubURL         string
}

type holder struct{}

// ruleid: elohim-no-abbreviations
func (holder) statError() {}

// ruleid: elohim-no-abbreviations
func (holder) Info() string { return "" }

// ruleid: elohim-no-abbreviations
func (holder) describe(args []string) {}

// ruleid: elohim-no-abbreviations
func withParameter(count int, pkg string, other int) {}

// Known gap: Semgrep cannot bind the names of named results, so these are
// not checked (a "todoruleid" would document it, but Semgrep reports it as a
// miss in CI). Review catches them.

// ruleid: elohim-no-abbreviations
func (holder) withMethodParameter(dir string) string { return dir }

// ok: elohim-no-abbreviations
func (holder) clean(directory string, ctx context.Context) (count int, openError error) {
	return 0, nil
}

func locals(items []string) {
	// ruleid: elohim-no-abbreviations
	idx := 0
	_ = idx

	// ruleid: elohim-no-abbreviations
	first, str := 1, "x"
	_, _ = first, str

	// ruleid: elohim-no-abbreviations
	for idx := range items {
		_ = idx
	}

	// ruleid: elohim-no-abbreviations
	for position, val := range items {
		_, _ = position, val
	}

	// ruleid: elohim-no-abbreviations
	callback := func(cb func()) { cb() }
	_ = callback

	// ruleid: elohim-no-abbreviations
	_ = func(buf []byte) {}

	// ruleid: elohim-no-abbreviations
	if tx := 1; tx > 0 {
		return
	}
}

// Abbreviation rule: camelCase boundaries.
func boundaries() {
	// ruleid: elohim-no-abbreviations
	args := 1
	// ruleid: elohim-no-abbreviations
	parsedArgs := 1
	// ruleid: elohim-no-abbreviations
	ArgsFor := 1
	// ruleid: elohim-no-abbreviations
	hubCert2 := 1
	// ruleid: elohim-no-abbreviations
	getenv := 1
	_, _, _, _, _ = args, parsedArgs, ArgsFor, hubCert2, getenv
	// ruleid: elohim-no-abbreviations
	navItems := 1
	// ruleid: elohim-no-abbreviations
	hexDigest := 1
	// ruleid: elohim-no-abbreviations
	crumbs := 1
	_, _, _ = navItems, hexDigest, crumbs

	// ok: elohim-no-abbreviations
	Argument := 1
	// ok: elohim-no-abbreviations
	information := 1
	// ok: elohim-no-abbreviations
	status := 1
	// ok: elohim-no-abbreviations
	Statement := 1
	// ok: elohim-no-abbreviations
	request := 1
	// ok: elohim-no-abbreviations
	response, certificate := 1, 2
	// ok: elohim-no-abbreviations
	directory := 1
	// ok: elohim-no-abbreviations
	hubDB, RESTful, database := 1, 2, 3
	// ok: elohim-no-abbreviations
	config, id, hubURL := 1, 2, 3
	_, _, _, _, _, _, _, _, _, _ = Argument, information, status, Statement, request, response, certificate, directory, hubDB, RESTful
	_, _, _, _ = database, config, id, hubURL
	// ok: elohim-no-abbreviations
	breadcrumbs, navigation, hexadecimal := 1, 2, 3
	_, _, _ = breadcrumbs, navigation, hexadecimal
}

// Go requires this name; the rule must not flag it.
// ok: elohim-no-abbreviations
func init() {}
