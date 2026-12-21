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

// nested returns levels arrays, one inside the next, with the innermost
// holding an object member: levels+1 containers in all.
func nested(levels int) string {
	return strings.Repeat("[", levels) + `{"a": 1}` + strings.Repeat("]", levels)
}

// AC-6: depth counts objects and arrays both, the root as level 1, and a
// document one level past the limit is rejected before it's decoded.
func TestParseLimitingDepthCountsObjectsAndArrays(test *testing.T) {
	const maximumDepth = 32
	atLimit := nested(maximumDepth - 1)
	if _, parseError := ParseLimitingDepth([]byte(atLimit), maximumDepth); parseError != nil {
		test.Errorf("a document %d levels deep was rejected: %v", maximumDepth, parseError)
	}
	pastLimit := nested(maximumDepth)
	_, parseError := ParseLimitingDepth([]byte(pastLimit), maximumDepth)
	if parseError == nil || !strings.Contains(parseError.Error(), "nested deeper than 32 levels") {
		test.Errorf("a document %d levels deep: %v, want a depth error", maximumDepth+1, parseError)
	}
	// Objects alone count the same way: each property's value is a level.
	objects := strings.Repeat(`{"a": `, maximumDepth+1) + "1" + strings.Repeat("}", maximumDepth+1)
	if _, objectsError := ParseLimitingDepth([]byte(objects), maximumDepth); objectsError == nil {
		test.Errorf("objects %d levels deep were accepted", maximumDepth+1)
	}
	// Parse has no limit of its own.
	if _, unlimitedError := Parse([]byte(pastLimit)); unlimitedError != nil {
		test.Errorf("Parse rejected a deep document: %v", unlimitedError)
	}
}

// The hub's screen validator and live channel parse with Parse, so it refuses
// numbers the schema library can't read cheaply too.
func TestParseRefusesHugeExponents(test *testing.T) {
	for _, document := range []string{`1e-1000001`, `{"a": [1e-1000000]}`, `1e400`} {
		if _, parseError := Parse([]byte(document)); parseError == nil {
			test.Errorf("Parse(%s) accepted it", document)
		}
	}
}
