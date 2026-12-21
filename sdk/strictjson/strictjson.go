// Package strictjson parses untrusted JSON the one way Elohim trusts: no name
// may appear twice in an object, and no number may be one an exact parser
// can't read cheaply. Parsers disagree on duplicates (encoding/json and
// JSON.parse keep the last; a struct decode merges), so a document with them
// could pass a check under one reading and be used under another; and the
// schema library reads numbers exactly, so 1e-1000000 would cost it minutes.
// Use Parse for any JSON a check is run on before it's acted on. The hub, the
// agent and modules share this one copy, which is why it's in the SDK. The
// checks themselves are sdk/uniquenames's Check, which needs no schema
// library.
package strictjson

import (
	"bytes"
	"fmt"
	"math"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"elohim/sdk/uniquenames"
)

// Parse decodes document as one JSON value, in the form jsonschema validates
// (numbers as json.Number). It returns an error if document isn't valid JSON,
// has anything after the value, repeats a name within an object, or has a
// number beyond float64's range, with an exponent of more than three digits
// or longer than uniquenames.MaximumNumberSize (uniquenames.Check).
func Parse(document []byte) (any, error) {
	return ParseLimitingDepth(document, math.MaxInt)
}

// ParseLimitingDepth is Parse, also failing on an object or array nested
// deeper than maximumDepth levels, the root being level 1. Use it for JSON
// whose depth bounds the work done on it, such as a schema from a module and
// the payloads checked against it; the depth is checked in the same walk as
// the names, before anything is decoded.
func ParseLimitingDepth(document []byte, maximumDepth int) (any, error) {
	if checkError := uniquenames.CheckWithinDepth(document, maximumDepth); checkError != nil {
		return nil, checkError
	}
	value, decodeError := jsonschema.UnmarshalJSON(bytes.NewReader(document))
	if decodeError != nil {
		return nil, fmt.Errorf("decoding JSON: %w", decodeError)
	}
	return value, nil
}
