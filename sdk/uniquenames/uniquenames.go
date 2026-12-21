// Package uniquenames rejects JSON in which a name appears twice in one
// object. Parsers disagree on duplicates (encoding/json and JSON.parse keep
// the last; a struct decode merges), so a document with them could pass a
// check under one reading and be used under another. The same walk refuses
// numbers an exact parser can't read cheaply (see Check). It imports nothing
// beyond the standard library, so code that has no use for a schema library
// (the release checks among it) needn't link one; sdk/strictjson builds its
// parse on it.
package uniquenames

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
)

// MaximumNumberSize caps a number's literal, in bytes. No Elohim document
// needs a longer one, and exact parsers (big.Rat in the schema library) cost
// more the more digits they read.
const MaximumNumberSize = 64

// maximumExponentDigits caps the digits of a number's exponent: three allow
// every float64, and an exact parser expands a larger exponent (1e-1000000)
// into a huge integer, which costs minutes, or panics on it.
const maximumExponentDigits = 3

// container is an object or array the token walk is inside.
type container struct {
	isObject bool
	// awaitingName is set in an object where the next token is a member
	// name, or the object's end.
	awaitingName bool
	names        map[string]struct{}
}

// Check walks document's tokens and fails at the first name repeated within
// one object, or at the first token that isn't valid JSON. Names are compared
// after unescaping, so "a" and "\u0061" are the same name, as every parser
// reads them. It also fails at the first number that isn't within float64's
// range, has an exponent of more than three digits or is longer than
// MaximumNumberSize: numbers are read as their literals, since decoding them
// as float64 would turn 1e-1000000 into an innocent 0. Call it before
// decoding untrusted JSON with encoding/json, which would silently keep the
// last of two members with one name; call sdk/strictjson's Parse instead when
// the document is to be checked against a schema. It doesn't reject values
// after the first one.
func Check(document []byte) error {
	return CheckWithinDepth(document, math.MaxInt)
}

// CheckWithinDepth is Check, also failing at the first object or array
// nested deeper than maximumDepth levels, the root being level 1. Use it
// where the depth bounds the work later done on the document; it costs no
// second pass.
func CheckWithinDepth(document []byte, maximumDepth int) error {
	decoder := json.NewDecoder(bytes.NewReader(document))
	decoder.UseNumber()
	var open []*container
	for {
		token, tokenError := decoder.Token()
		if errors.Is(tokenError, io.EOF) {
			return nil
		}
		if tokenError != nil {
			return fmt.Errorf("decoding JSON: %w", tokenError)
		}
		depth := len(open)
		if depth > 0 && open[depth-1].awaitingName {
			current := open[depth-1]
			name, isName := token.(string)
			if !isName {
				// Where a name may come, the only other token is the
				// object's end.
				open = open[:depth-1]
				finishValue(open)
				continue
			}
			if _, seen := current.names[name]; seen {
				return fmt.Errorf("the name %.64q appears twice in one object", name)
			}
			current.names[name] = struct{}{}
			current.awaitingName = false
			continue
		}
		switch token {
		case json.Delim('{'), json.Delim('['):
			if depth >= maximumDepth {
				return fmt.Errorf("the JSON is nested deeper than %d levels", maximumDepth)
			}
			if token == json.Delim('{') {
				open = append(open, &container{isObject: true, awaitingName: true, names: map[string]struct{}{}})
			} else {
				open = append(open, &container{})
			}
		case json.Delim(']'):
			open = open[:depth-1]
			finishValue(open)
		default:
			if number, isNumber := token.(json.Number); isNumber {
				if numberError := checkNumber(number); numberError != nil {
					return numberError
				}
			}
			finishValue(open)
		}
	}
}

// checkNumber refuses a number literal that's too long, has too long an
// exponent, or is beyond float64's range: one that overflows to infinity, or
// that has a nonzero digit but underflows to 0.
func checkNumber(literal json.Number) error {
	if len(literal) > MaximumNumberSize {
		return fmt.Errorf("a number is %d bytes, over the %d-byte limit", len(literal), MaximumNumberSize)
	}
	hasNonzeroDigit := false
	exponentDigits := -1 // -1 until the exponent starts
	for index := range len(literal) {
		character := literal[index]
		switch {
		case character == 'e' || character == 'E':
			exponentDigits = 0
		case character < '0' || character > '9':
			// A sign or the decimal point.
		case exponentDigits >= 0:
			exponentDigits++
		case character != '0':
			hasNonzeroDigit = true
		}
	}
	if exponentDigits > maximumExponentDigits {
		return fmt.Errorf("the number %s has an exponent of more than %d digits", literal, maximumExponentDigits)
	}
	value, parseError := strconv.ParseFloat(string(literal), 64)
	if parseError != nil || (value == 0 && hasNonzeroDigit) {
		return fmt.Errorf("the number %s is beyond float64's range", literal)
	}
	return nil
}

// finishValue records that a value just ended inside the innermost open
// container: in an object, a name comes next.
func finishValue(open []*container) {
	if depth := len(open); depth > 0 && open[depth-1].isObject {
		open[depth-1].awaitingName = true
	}
}
