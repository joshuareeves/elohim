// Package strictjson parses untrusted JSON the one way the hub trusts: no
// name may appear twice in an object. Parsers disagree on duplicates
// (encoding/json and JSON.parse keep the last; a struct decode merges), so a
// document with them could pass a check under one reading and be used under
// another. Use Parse for any JSON a check is run on before it's acted on.
package strictjson

import (
	"bytes"
	"fmt"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"elohim/internal/shared/uniquenames"
)

// Parse decodes document as one JSON value, in the form jsonschema validates
// (numbers as json.Number). It returns an error if document isn't valid JSON,
// has anything after the value, or repeats a name within an object.
func Parse(document []byte) (any, error) {
	if duplicateError := uniquenames.Check(document); duplicateError != nil {
		return nil, duplicateError
	}
	value, decodeError := jsonschema.UnmarshalJSON(bytes.NewReader(document))
	if decodeError != nil {
		return nil, fmt.Errorf("decoding JSON: %w", decodeError)
	}
	return value, nil
}
