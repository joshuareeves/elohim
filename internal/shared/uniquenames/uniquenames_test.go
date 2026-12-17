package uniquenames

import (
	"strings"
	"testing"
)

// A name repeated in one object, at any depth and however it's escaped, is
// rejected; the same name in different objects is fine.
func TestCheckRejectsRepeatedNames(test *testing.T) {
	rejected := []string{
		`{"version": "1.0.0", "version": "2.0.0"}`,
		`{"artifacts": [{"kind": "binary", "kind": "image"}]}`,
		`{"a": 1, "\u0061": 2}`, // the same name, escaped: equal only once unescaped
	}
	for _, document := range rejected {
		checkError := Check([]byte(document))
		if checkError == nil || !strings.Contains(checkError.Error(), "appears twice") {
			test.Errorf("Check(%s) = %v, want a repeated-name error", document, checkError)
		}
	}

	accepted := []string{
		`{"a": {"a": {"a": 1}}, "b": [{"a": 1}, {"a": 2}]}`,
		`[]`, `"text"`, `42`,
	}
	for _, document := range accepted {
		if checkError := Check([]byte(document)); checkError != nil {
			test.Errorf("Check(%s) = %v, want it accepted", document, checkError)
		}
	}
}

// A token that isn't valid JSON stops the walk with an error.
func TestCheckRejectsInvalidTokens(test *testing.T) {
	for _, document := range []string{`{"a": }`, `{"a" 1}`, `{"a": tru}`} {
		if checkError := Check([]byte(document)); checkError == nil {
			test.Errorf("Check(%q) accepted invalid JSON", document)
		}
	}
}
