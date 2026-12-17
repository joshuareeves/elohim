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
