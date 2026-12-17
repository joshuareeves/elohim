// Package strictjson parses untrusted JSON the one way the hub trusts: no
// name may appear twice in an object. Parsers disagree on duplicates
// (encoding/json and JSON.parse keep the last; a struct decode merges), so a
// document with them could pass a check under one reading and be used under
// another. Use Parse for any JSON a check is run on before it's acted on.
package strictjson

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// Parse decodes document as one JSON value, in the form jsonschema validates
// (numbers as json.Number). It returns an error if document isn't valid JSON,
// has anything after the value, or repeats a name within an object.
func Parse(document []byte) (any, error) {
	if duplicateError := checkUniqueNames(document); duplicateError != nil {
		return nil, duplicateError
	}
	value, decodeError := jsonschema.UnmarshalJSON(bytes.NewReader(document))
	if decodeError != nil {
		return nil, fmt.Errorf("decoding JSON: %w", decodeError)
	}
	return value, nil
}

// container is an object or array the token walk is inside.
type container struct {
	isObject bool
	// awaitingName is set in an object where the next token is a member
	// name, or the object's end.
	awaitingName bool
	names        map[string]struct{}
}

// checkUniqueNames walks document's tokens and fails at the first name
// repeated within one object. Names are compared after unescaping, so "a"
// and "\u0061" are the same name, as every parser reads them.
func checkUniqueNames(document []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(document))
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
		case json.Delim('{'):
			open = append(open, &container{isObject: true, awaitingName: true, names: map[string]struct{}{}})
		case json.Delim('['):
			open = append(open, &container{})
		case json.Delim(']'):
			open = open[:depth-1]
			finishValue(open)
		default:
			finishValue(open)
		}
	}
}

// finishValue records that a value just ended inside the innermost open
// container: in an object, a name comes next.
func finishValue(open []*container) {
	if depth := len(open); depth > 0 && open[depth-1].isObject {
		open[depth-1].awaitingName = true
	}
}
