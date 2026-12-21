package schema

import (
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"

	"elohim/sdk"
)

// maximumPointerSize caps a Fault's pointer, in bytes. Names are the
// payload's or the schema's, and may be as long as those are.
const maximumPointerSize = 256

// The texts of the faults that quote nothing of the schema.
const (
	requiredText     = "Required."
	unknownFieldText = "Unknown field."
	enumText         = "Must be one of the values that this field allows."
	constText        = "Must be the one value that this field allows."
	patternText      = "Isn't in the form that this field needs."
	notAllowedText   = "Isn't allowed."
)

// unreadableText is the text of the fault of a payload that sdk/strictjson
// refuses, whose own reason quotes the payload.
var unreadableText = fmt.Sprintf(
	"Must be one JSON value, nested at most %d levels deep, with no name twice in an object and no number out of range.",
	sdk.MaximumSchemaDepth)

// typeNames are JSON Schema's types as a fault's text names them.
var typeNames = map[string]string{
	"null":    "null",
	"boolean": "true or false",
	"number":  "a number",
	"integer": "a whole number",
	"string":  "a string",
	"array":   "a list",
	"object":  "an object",
}

// pointerEscaper escapes a name for use as a JSON Pointer token (RFC 6901).
var pointerEscaper = strings.NewReplacer("~", "~0", "/", "~1")

// Fault is one thing wrong with a payload that Schema.Validate rejected, for a
// form to show at the field it's about.
type Fault struct {
	// Pointer is the JSON Pointer (RFC 6901) to the value at fault, which for a
	// missing one is where it would be, and "" is the whole payload. It's at
	// most 256 bytes: one that would be longer is that of the nearest parent
	// that fits. It holds the payload's names or the schema's.
	Pointer string
	// Text is a sentence for the user. It may give a limit that the schema
	// sets, but never the value, which may be a secret, nor any text of the
	// module's.
	Text string
}

// PayloadError is what Schema.Validate rejects a payload with. Show its Faults
// to a user who can correct the payload, each at its field; its text is one
// message, for a module's author.
type PayloadError struct {
	// Faults are the payload's first faults, at least one and at most 8,
	// ordered by pointer and then by text, and no two the same.
	Faults []Fault
	reason string
}

// Error says why the payload was rejected, in at most 4 KiB. It may quote the
// payload, which may hold a secret: never log or audit it.
func (payloadError *PayloadError) Error() string {
	return payloadError.reason
}

// wholePayloadError returns the rejection of a payload that wasn't checked
// against its schema, with one fault for all of it.
func wholePayloadError(rejection error, text string) *PayloadError {
	return &PayloadError{Faults: []Fault{{Text: text}}, reason: boundedError(rejection).Error()}
}

// faultCollection keeps the first maximumReportedFaults of the faults added to
// it.
type faultCollection struct {
	// kept are ordered by compareFaults, without duplicates.
	kept []Fault
}

// firstOrderedFaults returns the first faults of a validation error's tree, as
// PayloadError.Faults has them. The library lists an object's faults in a
// random order and names every missing or unknown one in a single fault, so all
// are looked at, but little is done for those that aren't kept: a fault past
// the last kept one costs no more than its pointer, however many names it has.
func firstOrderedFaults(validation *jsonschema.ValidationError) []Fault {
	collection := faultCollection{kept: make([]Fault, 0, maximumReportedFaults)}
	collection.addTree(validation)
	return collection.kept
}

// addTree adds every fault (leaf) of validation's tree, whose depth
// sdk.MaximumSchemaDepth bounds.
func (collection *faultCollection) addTree(validation *jsonschema.ValidationError) {
	if len(validation.Causes) == 0 {
		collection.addLeaf(validation)
		return
	}
	for _, cause := range validation.Causes {
		collection.addTree(cause)
	}
}

// addLeaf adds the fault that validation is, or one for each name in it.
func (collection *faultCollection) addLeaf(validation *jsonschema.ValidationError) {
	location, isWhole := boundedPointer(validation.InstanceLocation)
	// The pointers to an object's fields come after its own.
	if len(collection.kept) == maximumReportedFaults && location > collection.kept[maximumReportedFaults-1].Pointer {
		return
	}
	switch faultKind := validation.ErrorKind.(type) {
	case *kind.Required:
		collection.addNames(location, isWhole, faultKind.Missing, requiredText)
	case *kind.AdditionalProperties:
		collection.addNames(location, isWhole, faultKind.Properties, unknownFieldText)
	default:
		collection.add(Fault{Pointer: location, Text: faultText(validation.ErrorKind)})
	}
}

// addNames adds a fault with this text at each of names in the object at
// location. isWhole says that location is the object's, not a parent's: if it
// is a parent's, then so is that of every name.
func (collection *faultCollection) addNames(location string, isWhole bool, names []string, text string) {
	if !isWhole {
		collection.add(Fault{Pointer: location, Text: text})
		return
	}
	for _, name := range names {
		pointer := location
		if token, fits := boundedToken(name, maximumPointerSize-len(location)); fits {
			pointer = location + token
		}
		collection.add(Fault{Pointer: pointer, Text: text})
	}
}

// add keeps fault if it's among the first ones so far.
func (collection *faultCollection) add(fault Fault) {
	faultIndex, isKept := slices.BinarySearchFunc(collection.kept, fault, compareFaults)
	if isKept || faultIndex == maximumReportedFaults {
		return
	}
	if len(collection.kept) == maximumReportedFaults {
		collection.kept = collection.kept[:maximumReportedFaults-1]
	}
	collection.kept = slices.Insert(collection.kept, faultIndex, fault)
}

// compareFaults orders faults by pointer and then by text.
func compareFaults(first, second Fault) int {
	if pointerOrder := strings.Compare(first.Pointer, second.Pointer); pointerOrder != 0 {
		return pointerOrder
	}
	return strings.Compare(first.Text, second.Text)
}

// boundedPointer returns the JSON Pointer to path, or that of its nearest
// parent of at most maximumPointerSize bytes (isWhole is false then).
func boundedPointer(path []string) (pointer string, isWhole bool) {
	var text strings.Builder
	for _, name := range path {
		token, fits := boundedToken(name, maximumPointerSize-text.Len())
		if !fits {
			return text.String(), false
		}
		text.WriteString(token)
	}
	return text.String(), true
}

// boundedToken returns name as the next token of a JSON Pointer, its slash
// included, unless that is over maximumSize bytes. A name that is over it
// already isn't escaped first: it may be as long as the payload, and be in the
// path of each of thousands of faults.
func boundedToken(name string, maximumSize int) (token string, fits bool) {
	if len(name) >= maximumSize {
		return "", false
	}
	token = "/" + pointerEscaper.Replace(name)
	return token, len(token) <= maximumSize
}

// faultText returns the sentence for a fault at one value. It covers the
// keywords that Compile allows, except the two that hold names (addLeaf).
func faultText(errorKind jsonschema.ErrorKind) string {
	switch faultKind := errorKind.(type) {
	case *kind.Type:
		wantedTypes := make([]string, 0, len(faultKind.Want))
		for _, typeName := range faultKind.Want {
			wantedTypes = append(wantedTypes, typeNames[typeName])
		}
		lastTypeIndex := len(wantedTypes) - 1
		if lastTypeIndex == 0 {
			return fmt.Sprintf("Must be %s.", wantedTypes[0])
		}
		return fmt.Sprintf("Must be %s or %s.", strings.Join(wantedTypes[:lastTypeIndex], ", "), wantedTypes[lastTypeIndex])
	case *kind.Enum:
		return enumText
	case *kind.Const:
		return constText
	case *kind.Pattern:
		return patternText
	case *kind.Minimum:
		return fmt.Sprintf("Must be at least %s.", limitText(faultKind.Want))
	case *kind.Maximum:
		return fmt.Sprintf("Must be at most %s.", limitText(faultKind.Want))
	case *kind.ExclusiveMinimum:
		return fmt.Sprintf("Must be more than %s.", limitText(faultKind.Want))
	case *kind.ExclusiveMaximum:
		return fmt.Sprintf("Must be less than %s.", limitText(faultKind.Want))
	case *kind.MinLength:
		return fmt.Sprintf("Must be at least %s.", countText(faultKind.Want, "character"))
	case *kind.MaxLength:
		return fmt.Sprintf("Must be at most %s.", countText(faultKind.Want, "character"))
	case *kind.MinItems:
		return fmt.Sprintf("Must have at least %s.", countText(faultKind.Want, "item"))
	case *kind.MaxItems:
		return fmt.Sprintf("Must have at most %s.", countText(faultKind.Want, "item"))
	default:
		// The one kind left is a field or an item whose schema is false.
		return notAllowedText
	}
}

// limitText writes a schema's numeric limit as people do, in digits, unless
// that takes more than about 20 of them.
func limitText(limit *big.Rat) string {
	if limit.IsInt() && limit.Num().IsInt64() {
		return limit.Num().String()
	}
	limitValue, _ := limit.Float64()
	if magnitude := max(limitValue, -limitValue); magnitude < 1e-6 || magnitude >= 1e21 {
		return strconv.FormatFloat(limitValue, 'g', -1, 64)
	}
	return strconv.FormatFloat(limitValue, 'f', -1, 64)
}

// countText writes a schema's limit on a length, such as "64 characters".
func countText(count int, unit string) string {
	if count == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", count, unit)
}
