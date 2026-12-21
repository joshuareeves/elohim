package agents

import (
	"errors"
	"testing"
)

// Spec m1/settings-screens, found in task f's security review: a result with a
// string that holds a character the SDK forbids in text, other than a newline or
// a tab, is refused as resultInvalid, wherever the string is.
func TestAResultThatCantBeShownIsRefused(test *testing.T) {
	capability := checkDescriptions(test, fakeModule("fake")).reported[0].Contract.Capabilities["echo"]
	refused := map[string]string{
		"a right-to-left override":  `{"text":"evil\u202Etxt.exe"}`,
		"a zero-width space":        `{"text":"a\u200Bb"}`,
		"a carriage return":         `{"text":"over\rwritten"}`,
		"an escape":                 `{"text":"\u001B[2J"}`,
		"a lone surrogate":          `{"text":"\uD800"}`,
		"a line separator":          `{"text":"a\u2028b"}`,
		"one in a name":             `{"text":"plain","na\u200Bme":"plain"}`,
		"one deep in a list":        `{"text":"plain","more":[["fine","a\u00ADb"]]}`,
		"one in a nested object":    `{"text":"plain","more":{"inner":"a\u0000b"}}`,
		"the replacement character": `{"text":"\uFFFD"}`,
	}
	for name, output := range refused {
		if result, checkError := checkCapabilityResult([]byte(output), capability); !errors.Is(checkError, ErrResultInvalid) {
			test.Errorf("%s: %s, %v; want it refused as invalid", name, result, checkError)
		}
	}
	const shown = `{"text":"two\nlines\tand a tab, déjà vu, 日本"}`
	if result, checkError := checkCapabilityResult([]byte(shown), capability); checkError != nil || string(result) != shown {
		test.Errorf("newlines and tabs: %s, %v; want it kept", result, checkError)
	}
}
