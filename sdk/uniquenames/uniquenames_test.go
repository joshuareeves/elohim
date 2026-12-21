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

// Numbers are read as their literals and must be within float64's range,
// with an exponent of at most three digits and at most 64 bytes: an exact
// parser reading 1e-1000000 costs minutes, and the schema library panics on
// 1e-1000001.
func TestCheckRefusesNumbersAnExactParserCantRead(test *testing.T) {
	refused := map[string]string{
		`1e-1000001`:                   "more than 3 digits",
		`[1, {"a": 1e-1000000}]`:       "more than 3 digits",
		`0e99999`:                      "more than 3 digits",
		`1E0001`:                       "more than 3 digits",
		`1e400`:                        "beyond float64's range",
		`-1e309`:                       "beyond float64's range",
		`1e-400`:                       "beyond float64's range",
		`0.000001e-399`:                "beyond float64's range",
		"1" + strings.Repeat("0", 64):  "65 bytes, over the 64-byte limit",
		"0." + strings.Repeat("0", 63): "65 bytes, over the 64-byte limit",
	}
	for document, want := range refused {
		checkError := Check([]byte(document))
		if checkError == nil || !strings.Contains(checkError.Error(), want) {
			test.Errorf("Check(%.80s) = %v, want an error saying %q", document, checkError, want)
		}
	}
	for _, document := range []string{
		`0`, `-0.5`, `1.7976931348623157e308`, `-1e-320`, `0e999`, `5e-324`, `123E+045`,
		"1" + strings.Repeat("0", 63), "0." + strings.Repeat("0", 61) + "1",
	} {
		if checkError := Check([]byte(document)); checkError != nil {
			test.Errorf("Check(%.80s) = %v, want it accepted", document, checkError)
		}
	}
}
