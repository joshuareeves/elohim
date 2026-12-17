package strictjson

import (
	"strings"
	"testing"
)

// A name repeated in one object, at any depth and however it's escaped, is
// rejected; the same name in different objects is fine.
func TestParseRejectsRepeatedNames(test *testing.T) {
	rejected := []string{
		`{"binding": 1, "binding": 2}`,
		`{"a": {"b": [1, {"c": true, "c": false}]}}`,
		`[{"x": 1}, {"y": {"z": null, "z": null}}]`,
		`{"a": 1, "\u0061": 2}`, // the same name, escaped: equal only once unescaped
		`{"\u0062": [], "b\u0062": 0, "\u0062": null}`,
		`{"a": {}, "b": [], "a": "again"}`,
	}
	for _, document := range rejected {
		_, parseError := Parse([]byte(document))
		if parseError == nil || !strings.Contains(parseError.Error(), "appears twice") {
			test.Errorf("Parse(%s) = %v, want a repeated-name error", document, parseError)
		}
	}

	accepted := []string{
		`{"a": {"a": {"a": 1}}, "b": [{"a": 1}, {"a": 2}]}`,
		`{"a": [], "b": {}, "c": [[], [{}]], "d": "x"}`,
		`[]`, `"text"`, `42`,
	}
	for _, document := range accepted {
		if _, parseError := Parse([]byte(document)); parseError != nil {
			test.Errorf("Parse(%s) = %v, want it accepted", document, parseError)
		}
	}
}

// Invalid JSON and trailing values are rejected too.
func TestParseRejectsInvalidJSON(test *testing.T) {
	for _, document := range []string{``, `{"a": }`, `{"a": 1} {}`, `[1, 2`, `{"a" 1}`} {
		if _, parseError := Parse([]byte(document)); parseError == nil {
			test.Errorf("Parse(%q) accepted invalid JSON", document)
		}
	}
}
