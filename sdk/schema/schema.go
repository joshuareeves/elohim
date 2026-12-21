// Package schema holds the checks the agent and the hub share on what a
// module declares and exchanges: a Describe answer (CheckDescription), the
// restricted JSON Schemas in it (Compile), and payloads against those schemas
// (Schema.Validate). A module needn't import it; it's in the SDK so both
// sides apply the same rules, and so a module's author can run them.
//
// Schemas come from modules, so they're hostile. They're JSON Schema draft
// 2020-12, limited to an allowlist of keywords: type, properties, required,
// additionalProperties, items, enum, const, minimum, maximum,
// exclusiveMinimum, exclusiveMaximum, minLength, maxLength, minItems,
// maxItems, pattern, title, description and default, plus $schema at the
// root, absent or exactly the 2020-12 URI. Any other keyword is refused
// rather than ignored. There are no references at all: even local ones let a
// small schema cost exponential work per payload. An enum holds at most
// sdk.MaximumEnumValues strings, required at most sdk.MaximumRequiredNames
// names, and a pattern is at most sdk.MaximumPatternSize bytes and compiles to
// at most sdk.MaximumPatternInstructions instructions, which bounds what each
// value checked against them costs. Patterns run on Go's linear-time regexp,
// and nothing is ever loaded from a URL. Names in properties and required are
// shown to users, so none has a character that sdk.IsForbiddenTextCharacter
// refuses.
package schema

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"regexp/syntax"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"

	"elohim/sdk"
	"elohim/sdk/strictjson"
)

// draft2020SchemaURL is the one $schema a schema may name.
const draft2020SchemaURL = "https://json-schema.org/draft/2020-12/schema"

// resourceURL names a schema inside its compiler; it appears in errors and
// is never fetched. It's hierarchical, so a relative reference resolves to a
// URL the loader is asked for (and refuses) rather than to the schema itself.
const resourceURL = "elohim:///module-schema.json"

// maximumRejectionSize caps the text of a rejection, in bytes. Rejections
// quote what the module or the caller sent and are returned to the caller,
// such as in an API response, so they're bounded however much was sent.
const maximumRejectionSize = 4 << 10

// maximumReportedFaults caps how many of a payload's or a schema's faults a
// rejection describes, and how many a PayloadError lists. The library describes
// every fault, and one fault can quote a whole enum, so describing all of a
// hostile payload's thousands of faults would cost seconds and hundreds of
// megabytes before the text is cut.
const maximumReportedFaults = 8

// allowedKeywords is the subset of JSON Schema a module may use. Adding a
// keyword later is compatible; removing one isn't.
var allowedKeywords = map[string]struct{}{
	"type":                 {},
	"properties":           {},
	"required":             {},
	"additionalProperties": {},
	"items":                {},
	"enum":                 {},
	"const":                {},
	"minimum":              {},
	"maximum":              {},
	"exclusiveMinimum":     {},
	"exclusiveMaximum":     {},
	"minLength":            {},
	"maxLength":            {},
	"minItems":             {},
	"maxItems":             {},
	"pattern":              {},
	"title":                {},
	"description":          {},
	"default":              {},
}

// errLoadingRefused is what the compiler's loader answers for every URL.
var errLoadingRefused = errors.New("schemas are never loaded from a URL")

// refusingLoader is the compiler's loader. The library's default reads files,
// so without it a reference could read the host's disk.
type refusingLoader struct{}

// Load refuses url.
func (refusingLoader) Load(url string) (any, error) {
	return nil, fmt.Errorf("loading %.256q: %w", url, errLoadingRefused)
}

// Schema is a compiled schema from a module, ready to check payloads. It's
// safe for concurrent use: compile once, with Compile or CheckDescription,
// and validate many.
type Schema struct {
	compiled *jsonschema.Schema
}

// Compile checks a schema from a module and compiles it. It refuses a schema
// over sdk.MaximumSchemaSize bytes (before parsing it), nested deeper than
// sdk.MaximumSchemaDepth, with a name twice in an object, whose root isn't
// an object, that uses a keyword outside the subset, with a name in properties
// or required that holds a character sdk.IsForbiddenTextCharacter refuses, or
// that isn't a valid draft 2020-12 schema (a pattern Go's regexp can't compile
// among them). The error says why, in at most 4 KiB. It may quote the schema, so
// it's for the caller only: return it, never log or audit it.
func Compile(document []byte) (*Schema, error) {
	compiled, _, compileError := compile(document)
	if compileError != nil {
		return nil, boundedError(compileError)
	}
	return compiled, nil
}

// compile is Compile, also returning the schema's root for the checks a
// Describe answer adds. Its errors aren't bounded yet.
func compile(document []byte) (*Schema, map[string]any, error) {
	if len(document) > sdk.MaximumSchemaSize {
		return nil, nil, fmt.Errorf("the schema is %d bytes, over the %d-byte limit", len(document), sdk.MaximumSchemaSize)
	}
	parsed, parseError := strictjson.ParseLimitingDepth(document, sdk.MaximumSchemaDepth)
	if parseError != nil {
		return nil, nil, fmt.Errorf("the schema isn't valid JSON: %w", parseError)
	}
	root, isObject := parsed.(map[string]any)
	if !isObject {
		return nil, nil, errors.New("the schema isn't a JSON object")
	}
	if declared, hasSchema := root["$schema"]; hasSchema && declared != draft2020SchemaURL {
		return nil, nil, fmt.Errorf("the schema's $schema isn't %s", draft2020SchemaURL)
	}
	if keywordError := checkKeywords(root, nil); keywordError != nil {
		return nil, nil, keywordError
	}
	compiled, compileError := compileUnchecked(root)
	if compileError != nil {
		return nil, nil, compileError
	}
	return &Schema{compiled: compiled}, root, nil
}

// compileUnchecked compiles a parsed schema with the library, without the
// keyword allowlist: only compile calls it, after the allowlist, and tests of
// the loader, which needs a reference to reach it.
func compileUnchecked(root map[string]any) (*jsonschema.Schema, error) {
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.UseLoader(refusingLoader{})
	if addError := compiler.AddResource(resourceURL, root); addError != nil {
		return nil, fmt.Errorf("loading the schema: %w", addError)
	}
	compiled, compileError := compiler.Compile(resourceURL)
	if invalid, isInvalid := errors.AsType[*jsonschema.SchemaValidationError](compileError); isInvalid {
		compileError = &jsonschema.SchemaValidationError{URL: invalid.URL, Err: FirstFaults(invalid.Err)}
	}
	if compileError != nil {
		return nil, fmt.Errorf("the schema doesn't compile: %w", compileError)
	}
	return compiled, nil
}

// checkKeywords refuses any keyword outside allowedKeywords in node, a schema
// at path (the tokens of a JSON pointer), and in every schema inside it. Only
// the keywords that hold schemas are descended into: enum, const and default
// hold values, whose names aren't keywords. The depth limit bounds the
// recursion. The path is turned into text only for an error: built for every
// node, long property names would make it quadratic.
func checkKeywords(node any, path []string) error {
	if _, isBoolean := node.(bool); isBoolean {
		return nil
	}
	object, isObject := node.(map[string]any)
	if !isObject {
		return fmt.Errorf("the schema at %q isn't an object or a boolean", pointer(path))
	}
	// Sorted, so a schema with several faults is always refused for the
	// same one.
	for _, keyword := range sortedNames(object) {
		if keyword == "$schema" && len(path) == 0 {
			continue
		}
		if _, allowed := allowedKeywords[keyword]; !allowed {
			return fmt.Errorf("the keyword %.64q at %q isn't allowed in a module's schema", keyword, pointer(path))
		}
		value := object[keyword]
		switch keyword {
		case "properties":
			properties, isProperties := value.(map[string]any)
			if !isProperties {
				return fmt.Errorf("properties at %q isn't an object", pointer(path))
			}
			for _, name := range sortedNames(properties) {
				if nameError := checkShownName(name, keyword, path); nameError != nil {
					return nameError
				}
				// Each sibling reuses the slice past path's length; a
				// child's path is only read before it returns.
				if propertyError := checkKeywords(properties[name], append(path, keyword, name)); propertyError != nil {
					return propertyError
				}
			}
		case "enum":
			if enumError := checkEnum(value, path); enumError != nil {
				return enumError
			}
		case "required":
			if requiredError := checkRequired(value, path); requiredError != nil {
				return requiredError
			}
		case "pattern":
			if patternError := checkPattern(value, path); patternError != nil {
				return patternError
			}
		case "additionalProperties", "items":
			if subschemaError := checkKeywords(value, append(path, keyword)); subschemaError != nil {
				return subschemaError
			}
		}
	}
	return nil
}

// checkPattern refuses a pattern over sdk.MaximumPatternSize bytes, one Go's
// regexp can't parse, and one that compiles to more than
// sdk.MaximumPatternInstructions instructions: matching costs the text's
// length times the program's, and repetition makes a short pattern a long
// program ((?:.?){1000} is 2,000 instructions). The program's size is
// estimated on the parsed pattern first, since compiling a refused one could
// take hundreds of megabytes. A value that isn't a string is left to the
// compiler's metaschema check.
func checkPattern(value any, path []string) error {
	pattern, isString := value.(string)
	if !isString {
		return nil
	}
	if len(pattern) > sdk.MaximumPatternSize {
		return fmt.Errorf("the pattern at %q is %d bytes, over the %d-byte limit", pointer(path), len(pattern), sdk.MaximumPatternSize)
	}
	// The flags regexp.Compile uses, which is what the library calls.
	parsed, parseError := syntax.Parse(pattern, syntax.Perl)
	if parseError != nil {
		return fmt.Errorf("the pattern at %q isn't a Go regular expression: %w", pointer(path), parseError)
	}
	// Every program also has a fail and a match instruction.
	if programSize(parsed, sdk.MaximumPatternInstructions)+2 > sdk.MaximumPatternInstructions {
		return fmt.Errorf("the pattern at %q compiles to more than %d instructions, the limit", pointer(path), sdk.MaximumPatternInstructions)
	}
	program, compileError := syntax.Compile(parsed.Simplify())
	if compileError != nil {
		return fmt.Errorf("the pattern at %q doesn't compile: %w", pointer(path), compileError)
	}
	// The estimate matches the compiler on the operators a pattern uses, but
	// it's a copy of the compiler's rules; the program, now known to be
	// small, is counted too.
	if instructions := len(program.Inst); instructions > sdk.MaximumPatternInstructions {
		return fmt.Errorf("the pattern at %q compiles to %d instructions, over the limit of %d", pointer(path), instructions, sdk.MaximumPatternInstructions)
	}
	return nil
}

// programSize estimates the instructions expression compiles to, counting
// as Go's compiler does after simplifying (a repeat becomes that many
// copies). It stops once the count passes limit and returns a count over it,
// so a hostile pattern costs no more than the walk to that point.
func programSize(expression *syntax.Regexp, limit int) int {
	switch expression.Op {
	case syntax.OpLiteral:
		return len(expression.Rune)
	case syntax.OpCapture:
		return 2 + programSize(expression.Sub[0], limit)
	case syntax.OpStar, syntax.OpPlus, syntax.OpQuest:
		return 1 + programSize(expression.Sub[0], limit)
	case syntax.OpConcat, syntax.OpAlternate:
		// An alternation adds one instruction per choice past the first.
		size := 0
		for subexpressionIndex, subexpression := range expression.Sub {
			size += programSize(subexpression, limit)
			if expression.Op == syntax.OpAlternate && subexpressionIndex > 0 {
				size++
			}
			if size > limit {
				return size
			}
		}
		return size
	case syntax.OpRepeat:
		copies, optionalCopies := expression.Max, expression.Max-expression.Min
		if expression.Max == -1 {
			// x{n,} is n copies, the last one repeated.
			copies, optionalCopies = max(expression.Min, 1), 1
		}
		subexpressionSize := programSize(expression.Sub[0], limit)
		if subexpressionSize > limit || (copies > 0 && subexpressionSize > limit/copies) {
			return limit + 1
		}
		return copies*subexpressionSize + optionalCopies
	default:
		// A character class, an empty-width assertion, an empty match or no
		// match: one instruction each.
		return 1
	}
}

// checkEnum refuses an enum that isn't a list of at most
// sdk.MaximumEnumValues strings. Strings compare fast; numbers, and arrays
// and objects holding them, don't, and every value checked is compared with
// each of the enum's.
func checkEnum(value any, path []string) error {
	values, isList := value.([]any)
	if !isList {
		return fmt.Errorf("the enum at %q isn't a list", pointer(path))
	}
	if len(values) > sdk.MaximumEnumValues {
		return fmt.Errorf("the enum at %q has %d values, over the limit of %d", pointer(path), len(values), sdk.MaximumEnumValues)
	}
	for _, enumValue := range values {
		if _, isString := enumValue.(string); !isString {
			return fmt.Errorf("the enum at %q has a value that isn't a string", pointer(path))
		}
	}
	return nil
}

// checkRequired refuses a required of more than sdk.MaximumRequiredNames
// names, since every object checked costs a look for each, and one with a name
// that checkShownName refuses. A value that isn't a list of names is left to the
// compiler's metaschema check.
func checkRequired(value any, path []string) error {
	names, isList := value.([]any)
	if !isList {
		return nil
	}
	if len(names) > sdk.MaximumRequiredNames {
		return fmt.Errorf("the required at %q has %d names, over the limit of %d", pointer(path), len(names), sdk.MaximumRequiredNames)
	}
	for _, requiredName := range names {
		name, isString := requiredName.(string)
		if !isString {
			return nil
		}
		if nameError := checkShownName(name, "required", path); nameError != nil {
			return nameError
		}
	}
	return nil
}

// checkShownName refuses a name in the keyword (properties or required) of the
// schema at path that holds a character sdk.IsForbiddenTextCharacter refuses:
// what is wrong with a payload is said by the names of the schema. The error
// gives the character's code, and the name in ASCII: %q alone would leave
// U+FFFD as it is.
func checkShownName(name, keyword string, path []string) error {
	for _, character := range name {
		if sdk.IsForbiddenTextCharacter(character) {
			return fmt.Errorf("the name %+.64q in %s at %q has the character %U, which can't be shown", name, keyword, pointer(path), character)
		}
	}
	return nil
}

// sortedNames returns an object's names in order.
func sortedNames(object map[string]any) []string {
	names := make([]string, 0, len(object))
	for name := range object {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// pointer writes path as a JSON pointer (RFC 6901) in a URI fragment, the
// root being "#".
func pointer(path []string) string {
	var text strings.Builder
	text.WriteString("#")
	for _, token := range path {
		text.WriteString("/")
		text.WriteString(strings.ReplaceAll(strings.ReplaceAll(token, "~", "~0"), "/", "~1"))
	}
	return text.String()
}

// Validate checks payload against the schema: at most maximumSize bytes
// (checked before parsing; the caller picks the sdk limit for what it
// holds), JSON with no name twice in an object, nested no deeper than
// sdk.MaximumSchemaDepth, and matching the schema. Call it on every payload
// that crosses between the hub, the agent and a module, on each side. The
// error is always a *PayloadError, which says why in one text of at most 4 KiB
// and as a list of faults. Both are for the caller only, since they may quote
// the payload, which may hold a secret: return them, never log or audit them.
func (schema *Schema) Validate(payload []byte, maximumSize int) error {
	if len(payload) > maximumSize {
		return wholePayloadError(
			fmt.Errorf("the payload is %d bytes, over the %d-byte limit", len(payload), maximumSize),
			fmt.Sprintf("Must be at most %d bytes of JSON.", maximumSize))
	}
	instance, parseError := strictjson.ParseLimitingDepth(payload, sdk.MaximumSchemaDepth)
	if parseError != nil {
		return wholePayloadError(fmt.Errorf("the payload isn't valid JSON: %w", parseError), unreadableText)
	}
	validateError := schema.compiled.Validate(instance)
	if validateError == nil {
		return nil
	}
	validation, isValidation := errors.AsType[*jsonschema.ValidationError](validateError)
	if !isValidation {
		// The library's Validate returns no other error.
		panic(fmt.Sprintf("checking a payload returned a %T", validateError))
	}
	describedError := boundedError(fmt.Errorf("the payload doesn't match its schema: %w", FirstFaults(validateError)))
	return &PayloadError{Faults: firstOrderedFaults(validation), reason: describedError.Error()}
}

// FirstFaults returns an error that describes at most the first 8 of the
// faults that validateError does, which the schema library's Validate
// returned; any other error comes back as it is. Use it before turning the
// result of checking a hostile document into text: the library describes
// every fault, which can take seconds. Of a list of missing or unknown names it
// has only as many as fit in 4 KiB. The text may still be longer: cut it.
func FirstFaults(validateError error) error {
	validation, isValidation := errors.AsType[*jsonschema.ValidationError](validateError)
	if !isValidation {
		return validateError
	}
	remaining := maximumReportedFaults
	return firstFaults(validation, &remaining)
}

// firstFaults copies a validation error's tree with only its first faults
// (the leaves), as many as remaining allows, counting them off it.
func firstFaults(validation *jsonschema.ValidationError, remaining *int) *jsonschema.ValidationError {
	pruned := *validation
	if len(validation.Causes) == 0 {
		*remaining--
		switch faultKind := validation.ErrorKind.(type) {
		case *kind.Required:
			pruned.ErrorKind = &kind.Required{Missing: describedNames(faultKind.Missing)}
		case *kind.AdditionalProperties:
			pruned.ErrorKind = &kind.AdditionalProperties{Properties: describedNames(faultKind.Properties)}
		}
		return &pruned
	}
	pruned.Causes = make([]*jsonschema.ValidationError, 0, min(len(validation.Causes), *remaining))
	for _, cause := range validation.Causes {
		if *remaining <= 0 {
			break
		}
		pruned.Causes = append(pruned.Causes, firstFaults(cause, remaining))
	}
	return &pruned
}

// describedNames returns as many of names as can be in a rejection's text
// before it's cut: each takes at least four bytes there, two quotes, a comma
// and a space.
func describedNames(names []string) []string {
	const maximumDescribedNames = maximumRejectionSize/4 + 1
	return names[:min(len(names), maximumDescribedNames)]
}

// boundedError cuts a rejection's text to maximumRejectionSize bytes, on a
// character boundary.
func boundedError(rejection error) error {
	reason := rejection.Error()
	if len(reason) <= maximumRejectionSize {
		return rejection
	}
	const marker = " … (cut)"
	cut := maximumRejectionSize - len(marker)
	for cut > 0 && !utf8.RuneStart(reason[cut]) {
		cut--
	}
	return errors.New(reason[:cut] + marker)
}
