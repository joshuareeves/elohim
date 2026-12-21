package schema

import (
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"elohim/sdk"
	"elohim/sdk/strictjson"
)

// mustCompile compiles a schema a test expects to be accepted.
func mustCompile(test *testing.T, document string) *Schema {
	test.Helper()
	compiled, compileError := Compile([]byte(document))
	if compileError != nil {
		test.Fatalf("Compile(%.200s) = %v, want it accepted", document, compileError)
	}
	return compiled
}

// expectRefused fails the test unless Compile refuses document with an error
// that says want.
func expectRefused(test *testing.T, document, want string) {
	test.Helper()
	_, compileError := Compile([]byte(document))
	if compileError == nil || !strings.Contains(compileError.Error(), want) {
		test.Errorf("Compile(%.200s) = %v, want an error saying %q", document, compileError, want)
	}
}

// AC-6: no reference is allowed, remote or local, anywhere in a schema.
func TestCompileRefusesReferences(test *testing.T) {
	for _, document := range []string{
		`{"$ref": "https://example.com/schema.json"}`,
		`{"$ref": "file:///etc/passwd"}`,
		`{"$ref": "other.json"}`,
		`{"$defs": {"a": {"type": "string"}}, "properties": {"b": {"$ref": "#/$defs/a"}}}`,
		`{"type": "object", "properties": {"a": {"$ref": "https://example.com/schema.json"}}}`,
		`{"items": {"$ref": "#"}}`,
		`{"additionalProperties": {"$dynamicRef": "#node"}}`,
	} {
		expectRefused(test, document, "isn't allowed in a module's schema")
	}
}

// AC-6: the compiler's loader refuses every URL, so even a reference that got
// past the allowlist could read neither the disk nor the network.
func TestLoaderRefusesEveryURL(test *testing.T) {
	for _, reference := range []string{"file:///etc/hostname", "https://example.com/schema.json", "other.json"} {
		root := map[string]any{"$ref": reference}
		_, compileError := compileUnchecked(root)
		var loadError *jsonschema.LoadURLError
		if !errors.As(compileError, &loadError) || !errors.Is(loadError.Err, errLoadingRefused) {
			test.Errorf("a $ref to %s: %v, want the loader's refusal", reference, compileError)
		}
	}
}

// AC-6: only the allowlist's keywords pass; every other one is refused, also
// in nested schemas, rather than ignored. Values under enum, const and
// default aren't schemas, so their names aren't keywords.
func TestCompileAllowsOnlyTheSubset(test *testing.T) {
	mustCompile(test, `{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"title": "Settings", "description": "All of them", "type": "object",
		"required": ["name"], "additionalProperties": false,
		"properties": {
			"name": {"type": "string", "minLength": 1, "maxLength": 64, "pattern": "^[a-z]+$", "default": "a"},
			"port": {"type": "integer", "minimum": 1, "maximum": 65535, "exclusiveMinimum": 0, "exclusiveMaximum": 65536},
			"tags": {"type": "array", "minItems": 0, "maxItems": 8, "items": {"enum": ["a", "b"]}},
			"mode": {"const": {"$ref": "not a keyword here"}},
			"extra": {"type": "object", "additionalProperties": {"type": "boolean"}, "default": {"anyOf": 1}}
		}
	}`)
	refused := []string{
		"$id", "$anchor", "$defs", "$comment", "$vocabulary", "allOf", "anyOf", "oneOf", "not", "if",
		"then", "else", "dependentSchemas", "dependentRequired", "patternProperties", "propertyNames",
		"prefixItems", "contains", "minContains", "uniqueItems", "unevaluatedProperties",
		"unevaluatedItems", "minProperties", "maxProperties", "multipleOf", "format",
		"contentEncoding", "deprecated", "examples", "x-unknown",
	}
	for _, keyword := range refused {
		expectRefused(test, fmt.Sprintf(`{%q: {}}`, keyword), fmt.Sprintf("the keyword %q", keyword))
		expectRefused(test, fmt.Sprintf(`{"properties": {"a/b": {"items": {%q: {}}}}}`, keyword), `"#/properties/a~1b/items"`)
		expectRefused(test, fmt.Sprintf(`{"additionalProperties": {%q: {}}}`, keyword), `"#/additionalProperties"`)
	}
}

// AC-6: an enum holds at most 64 values, all strings, wherever it is: a long
// numeric enum made one 32 KiB payload cost over a minute to check.
func TestCompileLimitsEnums(test *testing.T) {
	values := make([]string, 0, sdk.MaximumEnumValues+1)
	for valueIndex := range sdk.MaximumEnumValues {
		values = append(values, fmt.Sprintf(`"value_%d"`, valueIndex))
	}
	mustCompile(test, `{"enum": [`+strings.Join(values, ",")+`]}`)
	values = append(values, `"one_more"`)
	expectRefused(test, `{"enum": [`+strings.Join(values, ",")+`]}`, `the enum at "#" has 65 values, over the limit of 64`)
	for _, notString := range []string{`1`, `1.5`, `true`, `null`, `[1]`, `{"a": 1}`} {
		expectRefused(test, `{"enum": ["a", `+notString+`]}`, `the enum at "#" has a value that isn't a string`)
	}
	expectRefused(test, `{"items": {"enum": [1, 2, 3]}}`, `the enum at "#/items" has a value`)
	expectRefused(test, `{"properties": {"a": {"enum": "a"}}}`, `the enum at "#/properties/a" isn't a list`)
}

// Settled in m1/settings-screens, before its task b: required holds at most 64
// names in each object of a schema, wherever it is, since 11,500 of them made
// one 64 KiB payload cost 6 seconds and 7.6 GB. Each object has its own 64.
func TestCompileLimitsRequiredNames(test *testing.T) {
	namesAtLimit, namesOverLimit := requiredNames(sdk.MaximumRequiredNames), requiredNames(sdk.MaximumRequiredNames+1)
	mustCompile(test, `{"required": [`+namesAtLimit+`], "additionalProperties": {"required": [`+namesAtLimit+`]}, "items": {"required": [`+namesAtLimit+`]},
		"properties": {"a": {"required": [`+namesAtLimit+`]}, "required": {"required": [`+namesAtLimit+`]}}}`)
	for path, document := range map[string]string{
		"#":                       `{"required": [%s]}`,
		"#/items":                 `{"items": {"required": [%s]}}`,
		"#/additionalProperties":  `{"additionalProperties": {"required": [%s]}}`,
		"#/properties/a":          `{"properties": {"a": {"required": [%s]}}}`,
		"#/properties/required":   `{"properties": {"required": {"required": [%s]}}}`,
		"#/items/properties/a~1b": `{"items": {"properties": {"a/b": {"type": "object", "required": [%s]}}}}`,
		"#/properties/a/items":    `{"required": ["a"], "properties": {"a": {"items": {"required": [%s]}}}}`,
	} {
		expectRefused(test, fmt.Sprintf(document, namesOverLimit), fmt.Sprintf("the required at %q has 65 names, over the limit of 64", path))
	}
	for _, notNames := range []string{`"a"`, `[1]`, `{"a": 1}`, `["a", "a"]`} {
		expectRefused(test, `{"required": `+notNames+`}`, "required")
	}
	// A value named required isn't the keyword.
	mustCompile(test, `{"const": {"required": [`+namesOverLimit+`]}, "default": {"required": [`+namesOverLimit+`]}}`)
}

// Settled in m1/settings-screens, in task g's security review: a name in
// properties or required, at any depth, has no character that can't be shown,
// since what is wrong with a payload is said by those names. The error doesn't
// repeat the character.
func TestCompileRefusesNamesThatCannotBeShown(test *testing.T) {
	for escaped, code := range map[string]string{
		`\u202e`: "U+202E", `\u0000`: "U+0000", `\n`: "U+000A", `\u200b`: "U+200B",
		`\u2028`: "U+2028", `\u2029`: "U+2029", `\ufffd`: "U+FFFD", `\ud800`: "U+FFFD",
	} {
		name := `"Sign in` + escaped + ` again"`
		for document, place := range map[string]string{
			`{"properties": {%s: true}}`:                                     `properties at "#"`,
			`{"required": [%s]}`:                                             `required at "#"`,
			`{"required": ["a", %s]}`:                                        `required at "#"`,
			`{"items": {"properties": {%s: {"type": "string"}}}}`:            `properties at "#/items"`,
			`{"additionalProperties": {"required": [%s]}}`:                   `required at "#/additionalProperties"`,
			`{"properties": {"a": {"properties": {"b": {}, %s: {}}}}}`:       `properties at "#/properties/a"`,
			`{"properties": {"a": {"items": {"required": [%s]}}}}`:           `required at "#/properties/a/items"`,
			`{"properties": {%s: {"properties": {"a": {"minLength": -1}}}}}`: `properties at "#"`,
		} {
			_, compileError := Compile(fmt.Appendf(nil, document, name))
			if compileError == nil {
				test.Errorf("a schema with %s in %s was accepted", name, place)
				continue
			}
			text := compileError.Error()
			if !strings.Contains(text, " in "+place+" has the character "+code) {
				test.Errorf("the error for %s in %s is %q", name, place, text)
			}
			if strings.ContainsFunc(text, sdk.IsForbiddenTextCharacter) {
				test.Errorf("the error for %s repeats the character: %q", name, text)
			}
		}
	}
	// Any other name is a name, and a value isn't one.
	mustCompile(test, `{"required": ["Größe (mm)"], "properties": {"Größe (mm)": true, "a/b~c": true, "": true}}`)
	mustCompile(test, `{"const": {"a\u202e": 1}, "default": {"required": ["a\u202e"]}, "enum": ["a\u202e"]}`)
}

// AC-6: a pattern is at most 1 KiB, wherever it is: Go's regexp is linear in
// the text but also in the pattern, so a 60 KB pattern took seconds on one
// string.
func TestCompileLimitsPatterns(test *testing.T) {
	// A character class: long text, a short program.
	pattern := func(size int) string {
		return fmt.Sprintf(`{"type": "string", "pattern": "[%s]"}`, strings.Repeat("a", size-2))
	}
	mustCompile(test, pattern(sdk.MaximumPatternSize))
	expectRefused(test, pattern(sdk.MaximumPatternSize+1), `the pattern at "#" is 1025 bytes, over the 1024-byte limit`)
	// The size is the pattern's, after JSON unescaping: \u0061 is one byte.
	escaped := fmt.Sprintf(`{"pattern": "[%s]"}`, strings.Repeat(`\u0061`, sdk.MaximumPatternSize-2))
	mustCompile(test, escaped)
	expectRefused(test, `{"additionalProperties": {"pattern": "[`+strings.Repeat("b", sdk.MaximumPatternSize)+`]"}}`, `the pattern at "#/additionalProperties"`)
}

// AC-6: a pattern's size is estimated before it's compiled, so one near Go's
// own limit (a million instructions, which take over 200 MB to compile) is
// refused for the cost of parsing it.
func TestCheckPatternRefusesBeforeCompiling(test *testing.T) {
	pattern := "(?:" + strings.Repeat(".?", 505) + "){1000}"
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	patternError := checkPattern(pattern, nil)
	runtime.ReadMemStats(&after)
	if patternError == nil {
		test.Fatal("the pattern was accepted")
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 4<<20 {
		test.Errorf("refusing the pattern allocated %d bytes, want under 4 MiB", allocated)
	}
}

// patternSchema is a string schema with pattern, encoded as JSON.
func patternSchema(test *testing.T, pattern string) string {
	test.Helper()
	document, marshalError := json.Marshal(map[string]any{"type": "string", "pattern": pattern})
	if marshalError != nil {
		test.Fatal(marshalError)
	}
	return string(document)
}

// AC-6: a pattern compiles to at most 500 instructions: repetition makes a
// pattern within 1 KiB a program of a million, which took minutes per
// payload.
func TestCompileLimitsPatternPrograms(test *testing.T) {
	hostile := map[string]string{
		"nested repetition": "(?:" + strings.Repeat(".?", 505) + "){1000}",
		"repeated ranges":   strings.Repeat(".{0,1000}", 100),
		"one range":         ".{0,1000}",
	}
	for name, pattern := range hostile {
		if len(pattern) > sdk.MaximumPatternSize {
			test.Fatalf("the %s pattern is %d bytes, over the text limit", name, len(pattern))
		}
		expectRefused(test, patternSchema(test, pattern), "compiles to more than 500 instructions")
	}
	// The limit is exact: .{0,249} is 500 instructions with the program's own
	// two, .{0,250} is 502.
	mustCompile(test, patternSchema(test, ".{0,249}"))
	expectRefused(test, patternSchema(test, ".{0,250}"), "compiles to more than 500 instructions")
	// Patterns a module would really use stay well under the limit.
	for _, pattern := range []string{sdk.NamePattern, `^\d{4}-\d{2}-\d{2}$`, `^[^@\s]+@[^@\s]+\.[a-z]{2,}$`, `.{0,200}`} {
		mustCompile(test, patternSchema(test, pattern))
	}
}

// The keyword check writes a node's location only for an error. Written for
// every node, a schema of long nested property names over many small leaves
// cost about 50 MB to check.
func TestCheckKeywordsWritesLocationsOnlyForErrors(test *testing.T) {
	const chainLevels = 12
	chainName := strings.Repeat("n", 4000)
	leaves := make([]string, 0, 1000)
	for leafIndex := range 1000 {
		leaves = append(leaves, fmt.Sprintf(`"%d": true`, leafIndex))
	}
	document := strings.Repeat(`{"properties": {"`+chainName+`": `, chainLevels) +
		`{"properties": {` + strings.Join(leaves, ",") + `}}` + strings.Repeat("}}", chainLevels)
	if len(document) > sdk.MaximumSchemaSize {
		test.Fatalf("the schema is %d bytes", len(document))
	}
	parsed, parseError := strictjson.ParseLimitingDepth([]byte(document), sdk.MaximumSchemaDepth)
	if parseError != nil {
		test.Fatal(parseError)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if keywordError := checkKeywords(parsed, nil); keywordError != nil {
		test.Fatal(keywordError)
	}
	runtime.ReadMemStats(&after)
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 4<<20 {
		test.Errorf("checking the keywords allocated %d bytes, want under 4 MiB", allocated)
	}
}

// AC-6: $schema is absent or exactly the 2020-12 URI, and only at the root.
func TestCompileChecksTheDraft(test *testing.T) {
	mustCompile(test, `{"type": "object"}`)
	mustCompile(test, `{"$schema": "https://json-schema.org/draft/2020-12/schema"}`)
	for _, declared := range []string{
		"http://json-schema.org/draft-07/schema#",
		"https://json-schema.org/draft/2020-12/schema#",
		"https://example.com/my-meta-schema",
	} {
		expectRefused(test, fmt.Sprintf(`{"$schema": %q}`, declared), "$schema isn't")
	}
	expectRefused(test, `{"$schema": 1}`, "$schema isn't")
	expectRefused(test, `{"items": {"$schema": "https://json-schema.org/draft/2020-12/schema"}}`, `the keyword "$schema"`)
}

// AC-6: 64 KiB is the raw length as received, checked before parsing.
func TestCompileLimitsTheSize(test *testing.T) {
	padded := func(size int) string {
		frame := `{"description": ""}`
		return `{"description": "` + strings.Repeat("x", size-len(frame)) + `"}`
	}
	atLimit := padded(sdk.MaximumSchemaSize)
	if len(atLimit) != 65536 {
		test.Fatalf("the schema at the limit is %d bytes", len(atLimit))
	}
	mustCompile(test, atLimit)
	expectRefused(test, padded(sdk.MaximumSchemaSize+1), "65537 bytes, over the 65536-byte limit")
	// Not even parsed: invalid JSON past the limit gets the size error.
	expectRefused(test, strings.Repeat("[", sdk.MaximumSchemaSize+1), "over the 65536-byte limit")
}

// AC-6: depth is JSON nesting, the root as level 1, so level 33 is refused,
// and each level of object property costs two.
func TestCompileLimitsTheDepth(test *testing.T) {
	items := func(levels int) string {
		return strings.Repeat(`{"items": `, levels-1) + "{}" + strings.Repeat("}", levels-1)
	}
	mustCompile(test, items(32))
	expectRefused(test, items(33), "nested deeper than 32 levels")

	properties := func(propertyLevels int) string {
		return strings.Repeat(`{"properties": {"a": `, propertyLevels) + "{}" + strings.Repeat("}}", propertyLevels)
	}
	mustCompile(test, properties(15))                                   // 31 levels
	expectRefused(test, properties(16), "nested deeper than 32 levels") // 33 levels
	// Arrays count as well as objects, also inside a value that isn't a
	// schema.
	expectRefused(test, `{"enum": [`+strings.Repeat("[", 31)+strings.Repeat("]", 31)+`]}`, "nested deeper than 32 levels")
}

// AC-6: what isn't a single JSON object with unique names is refused before
// it's compiled.
func TestCompileRefusesHostileShapes(test *testing.T) {
	expectRefused(test, `[]`, "isn't a JSON object")
	expectRefused(test, `true`, "isn't a JSON object")
	expectRefused(test, ``, "isn't valid JSON")
	expectRefused(test, `{"type": "object"} {}`, "isn't valid JSON")
	expectRefused(test, `{"type": "object", "type": "string"}`, "appears twice")
	expectRefused(test, `{"properties": {"a": {}, "\u0061": {"type": "string"}}}`, "appears twice")
	expectRefused(test, `{"properties": []}`, "properties at")
	expectRefused(test, `{"items": 5}`, `the schema at "#/items"`)
	// Keyword values the metaschema refuses.
	expectRefused(test, `{"type": "nothing"}`, "doesn't compile")
	expectRefused(test, `{"minLength": -1}`, "doesn't compile")
	expectRefused(test, `{"required": "a"}`, "doesn't compile")
}

// AC-6: patterns run on Go's regexp: its syntax works ((?i) isn't
// ECMAScript), and what it can't compile (a backreference, which needs
// backtracking) is refused.
func TestPatternsRunOnGoRegexp(test *testing.T) {
	caseless := mustCompile(test, `{"type": "string", "pattern": "^(?i)abc$"}`)
	if validateError := caseless.Validate([]byte(`"ABC"`), 64); validateError != nil {
		test.Errorf("Go's (?i) didn't apply: %v", validateError)
	}
	expectRefused(test, `{"type": "string", "pattern": "^(a+)\\1$"}`, "isn't a Go regular expression")
}

// The payload check: the caller's size limit before parsing, unique names,
// the depth limit and the schema.
func TestValidateChecksPayloads(test *testing.T) {
	compiled := mustCompile(test, `{
		"type": "object", "required": ["name"], "additionalProperties": false,
		"properties": {"name": {"type": "string"}, "nested": {}}
	}`)
	if validateError := compiled.Validate([]byte(`{"name": "a"}`), 13); validateError != nil {
		test.Errorf("a payload at the limit was rejected: %v", validateError)
	}
	tooDeep := `{"name": "a", "nested": ` + strings.Repeat("[", 32) + strings.Repeat("]", 32) + `}`
	rejected := []struct {
		payload     string
		maximumSize int
		want        string
	}{
		{`{"name": "ab"}`, 13, "14 bytes, over the 13-byte limit"},
		{`{"name": "a", "name": "b"}`, 1024, "appears twice"},
		{`{"name": 1}`, 1024, "doesn't match its schema"},
		{`{}`, 1024, "doesn't match its schema"},
		{`{"name": "a", "other": true}`, 1024, "doesn't match its schema"},
		{`{"name": "a"} []`, 1024, "isn't valid JSON"},
		{tooDeep, 1024, "nested deeper than 32 levels"},
	}
	for _, rejection := range rejected {
		validateError := compiled.Validate([]byte(rejection.payload), rejection.maximumSize)
		if validateError == nil || !strings.Contains(validateError.Error(), rejection.want) {
			test.Errorf("Validate(%.80s) = %v, want an error saying %q", rejection.payload, validateError, rejection.want)
		}
	}
	atDepth := `{"name": "a", "nested": ` + strings.Repeat("[", 31) + strings.Repeat("]", 31) + `}`
	if validateError := compiled.Validate([]byte(atDepth), 1024); validateError != nil {
		test.Errorf("a payload 32 levels deep was rejected: %v", validateError)
	}
}

// Numbers an exact parser can't read cheaply are refused before the library
// sees them: it panics on 1e-1000001 under minimum, and spends minutes on an
// array of 1e-1000000 under type integer. Schemas get the same rule, so a
// bound can't silently become nothing.
func TestHugeExponentsAreRefused(test *testing.T) {
	minimum := mustCompile(test, `{"minimum": 0}`)
	if validateError := minimum.Validate([]byte(`1e-1000001`), 64); validateError == nil || !strings.Contains(validateError.Error(), "exponent of more than 3 digits") {
		test.Errorf("1e-1000001 under minimum: %v, want the number refused", validateError)
	}
	integers := mustCompile(test, `{"items": {"type": "integer"}}`)
	numbers := "[" + strings.Repeat("1e-1000000,", 1000) + "1]"
	if validateError := integers.Validate([]byte(numbers), sdk.MaximumOutputSize); validateError == nil || !strings.Contains(validateError.Error(), "exponent of more than 3 digits") {
		test.Errorf("an array of 1e-1000000 under type integer: %v, want the number refused", validateError)
	}
	expectRefused(test, `{"minimum": 1e-1000001}`, "exponent of more than 3 digits")
	expectRefused(test, `{"maximum": 1e400}`, "beyond float64's range")
}

// Rejections are bounded at 4 KiB, however much the schema and the payload
// give the library to say.
func TestRejectionsAreBounded(test *testing.T) {
	values := make([]string, 0, sdk.MaximumEnumValues)
	for valueIndex := range sdk.MaximumEnumValues {
		values = append(values, fmt.Sprintf(`"%02d%s"`, valueIndex, strings.Repeat("é", 50)))
	}
	compiled := mustCompile(test, `{"enum": [`+strings.Join(values, ",")+`]}`)
	validateError := compiled.Validate([]byte(`"none"`), 64)
	if validateError == nil {
		test.Fatal("a value outside the enum was accepted")
	}
	if reason := validateError.Error(); len(reason) > maximumRejectionSize || !strings.HasSuffix(reason, "(cut)") || !utf8.ValidString(reason) {
		test.Errorf("the rejection is %d bytes, want at most %d, valid UTF-8 and marked as cut", len(reason), maximumRejectionSize)
	}
	_, compileError := Compile([]byte(`{"enum": [` + strings.Join(values, ",") + `], "type": "nothing"}`))
	if compileError == nil || len(compileError.Error()) > maximumRejectionSize {
		test.Errorf("a compile error isn't bounded: %d bytes", len(fmt.Sprint(compileError)))
	}
}

// A rejection describes only the payload's first faults, so a payload with
// thousands of them costs no more to describe than one with a few.
func TestRejectionsDescribeTheFirstFaults(test *testing.T) {
	compiled := mustCompile(test, `{"type": "array", "items": {"type": "string"}}`)
	numbers := make([]string, 0, 1000)
	for number := range 1000 {
		numbers = append(numbers, fmt.Sprint(number))
	}
	validateError := compiled.Validate([]byte("["+strings.Join(numbers, ",")+"]"), sdk.MaximumOutputSize)
	if validateError == nil {
		test.Fatal("an array of numbers matched an array of strings")
	}
	if described := strings.Count(validateError.Error(), "got number, want string"); described != maximumReportedFaults {
		test.Errorf("the rejection describes %d faults, want %d:\n%s", described, maximumReportedFaults, validateError)
	}
}

// One compiled schema checks payloads from many goroutines at once (run with
// the race detector).
func TestValidateIsSafeForConcurrentUse(test *testing.T) {
	compiled := mustCompile(test, `{"type": "object", "properties": {"count": {"type": "integer", "maximum": 10}}}`)
	var group sync.WaitGroup
	for workerIndex := range 8 {
		group.Go(func() {
			payload := fmt.Sprintf(`{"count": %d}`, workerIndex*2)
			validateError := compiled.Validate([]byte(payload), 64)
			if (validateError == nil) != (workerIndex*2 <= 10) {
				test.Errorf("Validate(%s) = %v", payload, validateError)
			}
		})
	}
	group.Wait()
}
