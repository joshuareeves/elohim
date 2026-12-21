package schema

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"elohim/sdk"
	"elohim/sdk/strictjson"
)

// Tests for spec m1/settings-screens, task b: AC numbers refer to it, and
// "settled" to its Decision "Settled before building task b".

// faultsOf returns the faults of payload under a schema that refuses it.
func faultsOf(test *testing.T, document, payload string) []Fault {
	test.Helper()
	validateError := mustCompile(test, document).Validate([]byte(payload), sdk.MaximumOutputSize)
	rejected, isRejected := errors.AsType[*PayloadError](validateError)
	if !isRejected || len(rejected.Faults) == 0 {
		test.Fatalf("Validate(%.80s) = %v, want a *PayloadError with faults", payload, validateError)
	}
	return rejected.Faults
}

func checkFaults(test *testing.T, document, payload string, want ...Fault) {
	test.Helper()
	if faults := faultsOf(test, document, payload); !slices.Equal(faults, want) {
		test.Errorf("the faults of %.80s under %.200s:\n%q\nwant:\n%q", payload, document, faults, want)
	}
}

// AC-8, settled: each keyword that a module's schema may use has a sentence of
// ours, which gives the schema's limit, but neither the value nor the module's
// own text.
func TestEveryKeywordHasItsSentence(test *testing.T) {
	const secret = "secret-value"
	quotedSecret := fmt.Sprintf("%q", secret)
	casesByKeyword := map[string][]struct{ schema, payload, want string }{
		"type": {
			{`{"type":"string"}`, `1`, "Must be a string."},
			{`{"type":"integer"}`, quotedSecret, "Must be a whole number."},
			{`{"type":"integer"}`, `1.5`, "Must be a whole number."},
			{`{"type":"number"}`, quotedSecret, "Must be a number."},
			{`{"type":"boolean"}`, quotedSecret, "Must be true or false."},
			{`{"type":"object"}`, quotedSecret, "Must be an object."},
			{`{"type":"array"}`, quotedSecret, "Must be a list."},
			{`{"type":"null"}`, quotedSecret, "Must be null."},
			{`{"type":["integer","null"]}`, quotedSecret, "Must be null or a whole number."},
			{`{"type":["object","string","null"]}`, `1`, "Must be null, a string or an object."},
			{`{"type":["object","array","string","boolean","null"]}`, `1`, "Must be null, true or false, a string, a list or an object."},
		},
		"required":             {{`{"required":["note"]}`, `{}`, "Required."}},
		"additionalProperties": {{`{"additionalProperties":false}`, `{"note":1}`, "Unknown field."}},
		"properties":           {{`{"properties":{"note":false}}`, `{"note":1}`, "Isn't allowed."}},
		"items":                {{`{"items":false}`, `[1]`, "Isn't allowed."}},
		"enum":                 {{`{"enum":["` + sdk.CoreModuleID + `"]}`, quotedSecret, "Must be one of the values that this field allows."}},
		"const":                {{`{"const":"` + sdk.CoreModuleID + `"}`, quotedSecret, "Must be the one value that this field allows."}},
		"pattern":              {{`{"pattern":"^core$"}`, quotedSecret, "Isn't in the form that this field needs."}},
		"minimum": {
			{`{"minimum":5}`, `4`, "Must be at least 5."},
			{`{"minimum":-0.25}`, `-4`, "Must be at least -0.25."},
			{`{"minimum":0.000001}`, `-4`, "Must be at least 0.000001."},
			{`{"minimum":1e-7}`, `-4`, "Must be at least 1e-07."},
			{`{"minimum":9007199254740993}`, `-4`, "Must be at least 9007199254740993."},
			{`{"minimum":1e20}`, `-4`, "Must be at least 100000000000000000000."},
			{`{"minimum":1e300}`, `-4`, "Must be at least 1e+300."},
		},
		"maximum": {
			{`{"maximum":1e3}`, `1001`, "Must be at most 1000."},
			{`{"maximum":-1e300}`, `1001`, "Must be at most -1e+300."},
		},
		"exclusiveMinimum": {{`{"exclusiveMinimum":0}`, `0`, "Must be more than 0."}},
		"exclusiveMaximum": {{`{"exclusiveMaximum":100}`, `100`, "Must be less than 100."}},
		"minLength": {
			{`{"minLength":1}`, `""`, "Must be at least 1 character."},
			{`{"minLength":20}`, quotedSecret, "Must be at least 20 characters."},
		},
		"maxLength": {{`{"maxLength":8}`, quotedSecret, "Must be at most 8 characters."}},
		"minItems":  {{`{"minItems":1}`, `[]`, "Must have at least 1 item."}},
		"maxItems":  {{`{"maxItems":0}`, `[1]`, "Must have at most 0 items."}},
	}
	annotationKeywords := map[string]struct{}{"title": {}, "description": {}, "default": {}}
	for keyword := range allowedKeywords {
		if _, isAnnotation := annotationKeywords[keyword]; !isAnnotation && len(casesByKeyword[keyword]) == 0 {
			test.Errorf("the keyword %s has no case here", keyword)
		}
	}
	for keyword, cases := range casesByKeyword {
		for _, testCase := range cases {
			faults := faultsOf(test, testCase.schema, testCase.payload)
			if len(faults) != 1 || faults[0].Text != testCase.want {
				test.Errorf("%s: %s under %s has the faults %q, want the text %q", keyword, testCase.payload, testCase.schema, faults, testCase.want)
			}
			if text := fmt.Sprint(faults); strings.Contains(text, secret) || strings.Contains(text, sdk.CoreModuleID) {
				test.Errorf("%s: the faults quote the value or the module's text: %s", keyword, text)
			}
		}
	}
}

// AC-8, settled: a fault points at the value that's wrong, or at the one that's
// missing, with names escaped as RFC 6901 says.
func TestFaultsPointAtTheValue(test *testing.T) {
	const document = `{
		"type": "object", "additionalProperties": false, "required": ["name", "a/b~c"],
		"properties": {
			"name": {"type": "string"}, "a/b~c": {},
			"list": {"items": {"type": "object", "required": ["key"], "properties": {"key": {"type": "string", "maxLength": 1, "pattern": "^b"}}}}
		}
	}`
	checkFaults(test, document, `{"list": [{"key": "b"}, {}, {"key": "aa"}, 5], "~/": 1}`,
		Fault{"/a~1b~0c", "Required."},
		Fault{"/list/1/key", "Required."},
		Fault{"/list/2/key", "Isn't in the form that this field needs."},
		Fault{"/list/2/key", "Must be at most 1 character."},
		Fault{"/list/3", "Must be an object."},
		Fault{"/name", "Required."},
		Fault{"/~0~1", "Unknown field."},
	)
	checkFaults(test, document, `[]`, Fault{"", "Must be an object."})
}

// Settled: a list of missing or unknown names is one fault for each, and then
// the first 8 of all are kept, ordered by pointer and then by text: the same
// ones each time, though the library names an object's fields in a random order.
func TestFaultsAreSplitOrderedAndCapped(test *testing.T) {
	unknownFields := make([]string, 0, 100)
	missingNames := make([]string, 0, 100)
	for nameNumber := range 100 {
		unknownFields = append(unknownFields, fmt.Sprintf(`"unknown_%02d":1`, 99-nameNumber))
		missingNames = append(missingNames, fmt.Sprintf(`"missing_%02d"`, 99-nameNumber))
	}
	document := fmt.Sprintf(`{"properties":{"note":{"maxLength":1,"pattern":"^b"}},"additionalProperties":false,"required":[%s]}`, strings.Join(missingNames[96:], ","))
	payload := fmt.Sprintf(`{"note":"aa",%s}`, strings.Join(unknownFields, ","))
	for range 20 {
		checkFaults(test, document, payload,
			Fault{"/missing_00", "Required."},
			Fault{"/missing_01", "Required."},
			Fault{"/missing_02", "Required."},
			Fault{"/missing_03", "Required."},
			Fault{"/note", "Isn't in the form that this field needs."},
			Fault{"/note", "Must be at most 1 character."},
			Fault{"/unknown_00", "Unknown field."},
			Fault{"/unknown_01", "Unknown field."},
		)
	}
}

// Settled: a pointer is at most 256 bytes. One that's too long, also once it's
// escaped, becomes that of the nearest parent that fits, where the same fault
// is there once.
func TestLongPointersBecomeTheirParents(test *testing.T) {
	const document = `{"additionalProperties": {"additionalProperties": false, "required": ["key"]}}`
	nameThatFits := strings.Repeat("a", 251)
	checkFaults(test, document, fmt.Sprintf(`{%q: {}}`, nameThatFits), Fault{"/" + nameThatFits + "/key", "Required."})
	nameOverLimit := strings.Repeat("a", 252)
	checkFaults(test, document, fmt.Sprintf(`{%q: {"b": 1}}`, nameOverLimit),
		Fault{"/" + nameOverLimit, "Required."}, Fault{"/" + nameOverLimit + "/b", "Unknown field."})
	escapedNameThatFits, escapedNameOverLimit := strings.Repeat("~", 127)+"a", strings.Repeat("~", 128)
	checkFaults(test, `{"additionalProperties": false}`, fmt.Sprintf(`{%q: 1, %q: 2, %q: 3}`, escapedNameThatFits, escapedNameOverLimit, escapedNameOverLimit+"b"),
		Fault{"", "Unknown field."}, Fault{"/" + strings.Repeat("~0", 127) + "a", "Unknown field."})
	// The object itself is past the limit, and so is everything in it.
	checkFaults(test, document, fmt.Sprintf(`{%q: {"b": 1, "c": 2}}`, escapedNameOverLimit), Fault{"", "Required."}, Fault{"", "Unknown field."})
}

// Settled: what is refused before the schema check is one fault of the whole
// payload, which quotes nothing of it either.
func TestARejectionOfTheWholePayloadIsOneFault(test *testing.T) {
	compiled := mustCompile(test, `{"type":"object"}`)
	const unreadableMessage = "Must be one JSON value, nested at most 32 levels deep, with no name twice in an object and no number out of range."
	for name, testCase := range map[string]struct{ payload, want string }{
		"too large":     {`{"secret":"` + strings.Repeat("x", 100) + `"}`, "Must be at most 100 bytes of JSON."},
		"not JSON":      {`{"secret"`, unreadableMessage},
		"a name twice":  {`{"secret":1,"secret":2}`, unreadableMessage},
		"too deep":      {strings.Repeat("[", 33) + strings.Repeat("]", 33), unreadableMessage},
		"a huge number": {`{"secret":1e999}`, unreadableMessage},
	} {
		validateError := compiled.Validate([]byte(testCase.payload), 100)
		rejected, isRejected := errors.AsType[*PayloadError](validateError)
		if !isRejected || !reflect.DeepEqual(rejected.Faults, []Fault{{Pointer: "", Text: testCase.want}}) {
			test.Errorf("%s: %v, want a *PayloadError with one fault of the whole, %q", name, validateError, testCase.want)
		}
	}
	if validateError := compiled.Validate([]byte(`{}`), 100); validateError != nil {
		test.Errorf("a payload that matches: %v, want nil", validateError)
	}
}

// validationOf returns the library's error for payload, with all its faults.
func validationOf(test *testing.T, document, payload string) *jsonschema.ValidationError {
	test.Helper()
	instance, parseError := strictjson.Parse([]byte(payload))
	if parseError != nil {
		test.Fatal(parseError)
	}
	validation, isValidation := errors.AsType[*jsonschema.ValidationError](mustCompile(test, document).compiled.Validate(instance))
	if !isValidation {
		test.Fatalf("%.80s matched %.80s", payload, document)
	}
	return validation
}

// requiredNames returns the JSON of count names, separated by commas, for a
// schema's required.
func requiredNames(count int) string {
	names := make([]string, 0, count)
	for nameNumber := range count {
		names = append(names, fmt.Sprintf(`"%x"`, nameNumber))
	}
	return strings.Join(names, ",")
}

// Settled: the work is bounded before the names are split. Thousands of objects
// that each miss as many names as a schema may require cost about one look at each object, and not
// one at each name, also when every pointer is too long to tell them apart.
func TestThousandsOfNamesCostNoMoreThanAFew(test *testing.T) {
	const objectCount, nameCount = 2000, sdk.MaximumRequiredNames
	emptyObjects := "[" + strings.Repeat("{},", objectCount-1) + "{}]"
	document := fmt.Sprintf(`{"items":{"required":[%s]}}`, requiredNames(nameCount))
	longDocument := fmt.Sprintf(`{"additionalProperties":%s}`, document)
	for name, validation := range map[string]*jsonschema.ValidationError{
		"short pointers": validationOf(test, document, emptyObjects),
		"long pointers":  validationOf(test, longDocument, fmt.Sprintf(`{%q:%s}`, strings.Repeat("a", 300), emptyObjects)),
	} {
		// A few allocations for each object's own pointer.
		if allocations := testing.AllocsPerRun(1, func() { firstOrderedFaults(validation) }); allocations > 5*objectCount {
			test.Errorf("%s: %.0f allocations for the faults of %d objects missing %d names each", name, allocations, objectCount, nameCount)
		}
	}
}

// Settled: a rejection's text stays as it was, but names past what fits in it
// aren't described first.
func TestDescribingManyNamesIsBoundedAndTheSame(test *testing.T) {
	const document, nameCount = `{"items":{"additionalProperties":false}}`, 8000
	unknownFields := strings.ReplaceAll(requiredNames(nameCount), ",", ":0,") + ":0"
	oneObjectValidation := validationOf(test, document, `[{`+unknownFields+`}]`)
	want := boundedError(oneObjectValidation).Error()
	if got := boundedError(FirstFaults(oneObjectValidation)).Error(); got != want {
		test.Errorf("the text of a rejection:\n%.300s\nwant:\n%.300s", got, want)
	}
	eightObjectsValidation := validationOf(test, document, `[`+strings.Repeat(`{`+unknownFields+`},`, 7)+`{`+unknownFields+`}]`)
	if allocations := testing.AllocsPerRun(1, func() { _ = FirstFaults(eightObjectsValidation).Error() }); allocations > 8*nameCount {
		test.Errorf("%.0f allocations to describe 8 lists of %d names", allocations, nameCount)
	}
}

// Settled: a schema that isn't one is a module's too, and may have thousands of
// faults of its own, of which its rejection describes the first 8.
func TestASchemasRejectionDescribesTheFirstEightFaults(test *testing.T) {
	properties := make(map[string]any, 1000)
	for propertyNumber := range 1000 {
		properties[fmt.Sprintf("field_%d", propertyNumber)] = map[string]any{"title": true}
	}
	_, compileError := compileUnchecked(map[string]any{"properties": properties})
	if compileError == nil {
		test.Fatal("a schema with booleans for titles compiled")
	}
	if describedCount := strings.Count(compileError.Error(), "got boolean, want string"); describedCount != maximumReportedFaults {
		test.Errorf("the rejection describes %d faults, want %d:\n%.1000s", describedCount, maximumReportedFaults, compileError)
	}
}

// FirstFaults leaves an error that isn't the schema library's as it is.
func TestFirstFaultsOfAnotherError(test *testing.T) {
	otherError := errors.New("another error")
	if describedError := FirstFaults(otherError); !errors.Is(describedError, otherError) {
		test.Errorf("FirstFaults(%v) = %v, want it unchanged", otherError, describedError)
	}
}
